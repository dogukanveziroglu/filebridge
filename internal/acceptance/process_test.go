//go:build unix

package acceptance

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The number is not one on purpose: rclone ends a program that has not removed the
// variable. engine.finish checks that nothing was written to the empty HOME.
func TestCriterion1Environment(t *testing.T) {
	t.Parallel()
	e := start(t,
		"RCLONE_TRANSFERS=many",
		"RCLONE_NO_CHECK_CERTIFICATE=true",
		"RCLONE_SFTP_HOST=decoy.invalid",
		"RCLONE_CONFIG_X_TYPE=local",
	)

	var requests atomic.Int32
	untrusted := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	untrusted.Config.ErrorLog = discardLog
	untrusted.StartTLS()
	defer untrusted.Close()
	_, err := e.list(e.add("webdav", "", map[string]string{"url": untrusted.URL, "user": "u", "pass": "dav-pass-1"}), "")
	if err == nil || !strings.Contains(err.Error(), "certificate") || requests.Load() != 0 {
		t.Errorf("an untrusted certificate: %v, %d requests", err, requests.Load())
	}

	server := testssh.Start(t, testssh.Config{})
	_, err = e.list(e.add("sftp", "", server.Options()), "")
	if c := wantChallenge(t, err); c.Address != server.Addr() {
		t.Errorf("the engine asked %s, want %s", c.Address, server.Addr())
	}

	_, err = e.list("X", "")
	wantCode(t, err, wire.CodeNotFound)
}

// The next start deletes what a crash has left of files that are needed only for a moment. For every test, finish
// checks that none of them gets into the folder of the system.
func TestTemporaryFilesAfterACrash(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.stop(syscall.SIGKILL)
	put(t, e.dirs.Temp(), map[string]string{"rclone-spool123/a": "a half file"})
	e.launch()
	if left, err := os.ReadDir(e.dirs.Temp()); err != nil || len(left) != 0 {
		t.Errorf("left are %v, %v", left, err)
	}
}

func TestCriterion3OneEngine(t *testing.T) {
	t.Parallel()
	e := start(t)
	needed := filepath.Join(e.dirs.Temp(), "needed at this moment")
	if err := os.WriteFile(needed, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := e.run("", "engine", "run")
	if code != 3 || !strings.Contains(errOut, "process "+strconv.Itoa(e.process.Process.Pid)) {
		t.Errorf("a second engine ended with code %d: %s", code, errOut)
	}
	if err := os.Remove(needed); err != nil {
		t.Errorf("the second engine has deleted a file of the first one: %v", err)
	}
	if err := e.do(http.MethodGet, "/v1/engine", nil, nil); err != nil {
		t.Errorf("the first engine: %v", err)
	}
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Errorf("code %d after SIGTERM", code)
	}
	if _, err := e.dirs.ReadRuntime(); !errors.Is(err, home.ErrNoEngine) {
		t.Errorf("reading the runtime file: %v", err)
	}
	if _, errOut, code := e.run("", "status"); code != 1 || !strings.Contains(errOut, "engine start") {
		t.Errorf("status without an engine: code %d, %s", code, errOut)
	}
}

// A crash leaves the runtime file behind. Clients must not trust it, and the next engine
// starts anyway.
func TestCrash(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.stop(syscall.SIGKILL)
	if left := e.runtimeFile(); left.PID != e.process.Process.Pid {
		t.Fatalf("the crash left %+v, so this test proves nothing", left)
	}
	if _, errOut, code := e.run("", "status"); code != 1 || !strings.Contains(errOut, "no engine is running") {
		t.Errorf("status after a crash: code %d, %s", code, errOut)
	}
	e.launch()
}

func TestCriterion15Strangers(t *testing.T) {
	t.Parallel()
	e := start(t)
	f := e.runtimeFile()
	sendAs := func(method, address, path string, headers map[string]string) (int, string) {
		t.Helper()
		// A stream that a stranger gets has no end.
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, method, address+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		req.Host = headers["Host"]
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	send := func(address, path string, headers map[string]string) (int, string) {
		t.Helper()
		return sendAs(http.MethodGet, address, path, headers)
	}

	good := "Bearer " + f.Token
	type stranger struct {
		name, path string
		headers    map[string]string
		status     int
		code       wire.Code
	}
	strangers := []stranger{
		{"everything right", "", map[string]string{"Authorization": good}, 200, ""},
		{"no token", "", nil, 401, wire.CodeUnauthorized},
		{"a wrong token", "", map[string]string{"Authorization": good + "x"}, 401, wire.CodeUnauthorized},
		{"the proof key as token", "", map[string]string{"Authorization": "Bearer " + f.ProofKey}, 401, wire.CodeUnauthorized},
		{"the token in the URL", "?token=" + f.Token, nil, 401, wire.CodeUnauthorized},
		{"the token in the URL, OAuth style", "?access_token=" + f.Token, nil, 401, wire.CodeUnauthorized},
		{"a foreign host", "", map[string]string{"Authorization": good, "Host": "evil.example"}, 421, wire.CodeBadHost},
		{"a foreign origin", "", map[string]string{"Authorization": good, "Origin": "http://evil.example"}, 403, wire.CodeBadOrigin},
		{"a page on another port", "", map[string]string{"Authorization": good, "Origin": "http://127.0.0.1:1"}, 403, wire.CodeBadOrigin},
		{"a request that another page has caused", "", map[string]string{"Authorization": good, "Sec-Fetch-Site": "cross-site"}, 403, wire.CodeBadOrigin},
	}
	for _, test := range strangers {
		status, body := send(f.URL, "/v1/engine"+test.path, test.headers)
		if status != test.status || !strings.Contains(body, string(test.code)) {
			t.Errorf("%s: %d %s", test.name, status, body)
		}
		if status != http.StatusOK && strings.Contains(body, "engine_version") {
			t.Errorf("%s: the answer tells something: %s", test.name, body)
		}
	}
	// Those of transfers and of the trash change something, and the events tell everything about it.
	// internal/api has a test with the whole table of routes.
	for _, route := range []string{
		"GET /v1/connections", "POST /v1/connections", "PATCH /v1/connections/local", "DELETE /v1/connections/local", "GET /v1/connections/local/files",
		"GET /v1/transfers", "POST /v1/transfers", "POST /v1/transfers/clear", "GET /v1/transfers/x", "DELETE /v1/transfers/x", "GET /v1/transfers/x/items",
		"POST /v1/transfers/x/pause", "POST /v1/transfers/x/resume", "POST /v1/transfers/x/cancel", "POST /v1/transfers/x/retry",
		"POST /v1/transfers/x/restore", "GET /v1/trash", "POST /v1/trash/restore", "POST /v1/trash/erase", "POST /v1/trash/forget",
		"POST /v1/connections/local/folders", "POST /v1/connections/local/files", "POST /v1/connections/local/copies",
		"GET /v1/connections/local/links", "POST /v1/connections/local/links", "GET /v1/links",
		"GET /v1/connections/local/versions", "POST /v1/connections/local/versions/save",
		"GET /v1/events", "POST /v1/engine/stop", "POST /v1/ui/tickets",
	} {
		method, path, _ := strings.Cut(route, " ")
		for _, test := range strangers[1:] {
			if status, body := sendAs(method, f.URL, path+test.path, test.headers); status != test.status || !strings.Contains(body, string(test.code)) {
				t.Errorf("%s, %s: %d %s", route, test.name, status, body)
			}
		}
	}

	// Another program relays the question to the real engine.
	relay := listen(t)
	direct, relayed := strings.TrimPrefix(f.URL, "http://"), relay.Addr().String()
	go func() {
		for {
			in, err := relay.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				out, err := net.Dial("tcp", direct)
				if err != nil {
					return
				}
				defer out.Close()
				go io.Copy(out, in)
				io.Copy(in, out)
			}()
		}
	}()
	key, err := hex.DecodeString(f.ProofKey)
	if err != nil {
		t.Fatal(err)
	}
	nonce := strings.Repeat("0f", 32)
	proof := func(address string) (got string) {
		_, body := send("http://"+address, "/v1/hello?"+url.Values{"client": {f.Client}, "nonce": {nonce}}.Encode(), nil)
		var hello wire.Hello
		if err := json.Unmarshal([]byte(body), &hello); err != nil {
			t.Fatal(err)
		}
		return hello.Proof
	}
	if proof(direct) != api.Proof(key, nonce, direct) {
		t.Error("the engine cannot prove its identity")
	}
	if proof(relayed) == api.Proof(key, nonce, relayed) {
		t.Error("the proof is right for a different port")
	}
	other, err := home.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Create(); err != nil {
		t.Fatal(err)
	}
	f.URL = "http://" + relayed
	if err := other.WriteRuntime(f); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Connect(t.Context(), other); !errors.Is(err, home.ErrNoEngine) {
		t.Errorf("a client believes the relay: %v", err)
	}
}

// rclone's Azure backend crashes on a file without properties. fs.Fatalf ends an rclone
// job in the same way, but no option or server answer leads to it; internal/rcl tests it.
func TestCriterion17FatalError(t *testing.T) {
	t.Parallel()
	e := start(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("comp") != "list" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><EnumerationResults><Blobs><Blob><Name>file</Name></Blob></Blobs><NextMarker/></EnumerationResults>`)
	}))
	defer server.Close()
	id := e.add("azureblob", "", map[string]string{
		"account": "someone", "endpoint": server.URL + "/someone",
		"key": base64.StdEncoding.EncodeToString([]byte("azure-key-1")),
	})
	_, err := e.list(id, "container")
	wantCode(t, err, wire.CodeRemoteError)
	if log, _ := os.ReadFile(e.log); !strings.Contains(string(log), "panic") {
		t.Error("the backend did not crash, so this test proves nothing")
	}
	if _, err := e.list(wire.LocalID, ""); err != nil {
		t.Errorf("the engine after the crash: %v", err)
	}
}
