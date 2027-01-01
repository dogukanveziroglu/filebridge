//go:build unix

package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// browser is an HTTP client that sends what a page of the address sends.
type browser struct {
	t       *testing.T
	address string
	token   string
}

func (b *browser) do(method, path string, headers map[string]string, body, answer any) *http.Response {
	b.t.Helper()
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			b.t.Fatal(err)
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, b.address+path, payload)
	if err != nil {
		b.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	req.Header.Set("Origin", b.address)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for name, value := range headers {
		if req.Header.Set(name, value); value == "" {
			req.Header.Del(name)
		}
	}
	req.Host = headers["Host"]
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	if answer != nil {
		if err := json.Unmarshal(data, answer); err != nil {
			b.t.Fatalf("%s %s: %s: %q", method, path, resp.Status, data)
		}
	}
	return resp
}

// output collects what a command prints while it runs.
type output struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// startUI runs "filebridge ui" and waits for the code that it prints. The variable makes the
// command believe that it runs over SSH, so that it never opens the browser of the user.
func (e *engine) startUI(args ...string) (c *exec.Cmd, printed *output, code string) {
	e.t.Helper()
	c, printed = e.command(append([]string{"ui"}, args...)...), &output{}
	c.Env = append(c.Env, "SSH_CONNECTION=192.0.2.1 50000 192.0.2.2 22")
	c.Stdout, c.Stderr = printed, printed
	if err := c.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() {
		c.Process.Kill()
		c.Wait()
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if m := regexp.MustCompile(`Code, valid for 15 seconds: (\w+)\n`).FindStringSubmatch(printed.String()); m != nil {
			e.secrets = append(e.secrets, m[1])
			return c, printed, m[1]
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("the command prints no code: %s", printed)
		}
	}
}

func TestWebScreensSignIn(t *testing.T) {
	t.Parallel()
	e := start(t)
	page := &browser{t: t, address: e.runtimeFile().URL}
	command, printed, code := e.startUI()

	// Another page gets nothing, and the code stays good.
	for name, test := range map[string]struct {
		headers map[string]string
		code    wire.Code
	}{
		"a foreign origin": {map[string]string{"Origin": "http://evil.example"}, wire.CodeBadOrigin},
		"a file":           {map[string]string{"Origin": "null"}, wire.CodeBadOrigin},
		"another port":     {map[string]string{"Origin": "http://127.0.0.1:1"}, wire.CodeBadOrigin},
		"a foreign host":   {map[string]string{"Host": "evil.example", "Origin": "http://evil.example"}, wire.CodeBadHost},
	} {
		var refused wire.ErrorBody
		page.do(http.MethodPost, "/v1/ui/session", test.headers, wire.NewSession{Ticket: code}, &refused)
		if refused.Error.Code != test.code {
			t.Errorf("%s: %+v", name, refused)
		}
	}

	var session wire.Session
	if resp := page.do(http.MethodPost, "/v1/ui/session", nil, wire.NewSession{Ticket: code}, &session); resp.StatusCode != http.StatusCreated {
		t.Fatalf("the code is refused: %s", resp.Status)
	}
	e.secrets = append(e.secrets, session.Token)
	if err := command.Wait(); err != nil || !strings.Contains(printed.String(), "The web screens are open.\n") {
		t.Errorf("filebridge ui: %v, %s", err, printed)
	}
	if strings.Contains(printed.String(), session.Token) || strings.Contains(printed.String(), "fbk_") {
		t.Errorf("filebridge ui prints a token: %s", printed)
	}
	page.token = session.Token
	var local wire.Listing
	if resp := page.do(http.MethodGet, "/v1/connections/local/files", nil, nil, &local); resp.StatusCode != http.StatusOK || len(local.Entries) == 0 {
		t.Errorf("a listing for the page: %s, %+v", resp.Status, local)
	}

	// A second use ends the session, and the user learns of it.
	if resp := page.do(http.MethodPost, "/v1/ui/session", nil, wire.NewSession{Ticket: code}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the second use: %s", resp.Status)
	}
	if resp := page.do(http.MethodGet, "/v1/engine", nil, nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the session after the second use: %s", resp.Status)
	}
	if out, _, _ := e.run("", "status"); !strings.Contains(out, "Warning: The code that signed a browser in") {
		t.Errorf("filebridge status: %s", out)
	}
}

// signIn signs a browser in.
func (e *engine) signIn() *browser {
	e.t.Helper()
	page := &browser{t: e.t, address: e.runtimeFile().URL}
	command, printed, code := e.startUI()
	var session wire.Session
	if resp := page.do(http.MethodPost, "/v1/ui/session", nil, wire.NewSession{Ticket: code}, &session); resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("the code is refused: %s", resp.Status)
	}
	if err := command.Wait(); err != nil {
		e.t.Fatalf("filebridge ui: %v, %s", err, printed)
	}
	e.secrets = append(e.secrets, session.Token, session.ProofKey)
	page.token = session.Token
	return page
}

// A web session cannot make tickets, and it must not get the token of the engine by copying it to
// a server either. The files of the engine do not leave the computer by accident, too, when a user
// copies a folder in which they are.
func TestWebSessionCannotCopyTheKeys(t *testing.T) {
	t.Parallel()
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/planted.txt", "planted")
	remote := e.addTrusted(server)
	page := e.signIn()
	if resp := page.do(http.MethodPost, "/v1/ui/tickets", nil, nil, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a web session gets a ticket: %s", resp.Status)
	}
	root, keys, links := filepath.Dir(e.dirs.Config), filepath.Dir(e.keyFile), t.TempDir()
	if err := errors.Join(
		os.WriteFile(filepath.Join(root, "note.txt"), []byte("note"), 0o600),
		os.WriteFile(filepath.Join(keys, "other.txt"), []byte("other"), 0o600),
		os.Symlink(root, filepath.Join(links, "root")),
	); err != nil {
		t.Fatal(err)
	}
	onDisk := func(path string) wire.Location { return wire.Location{Connection: wire.LocalID, Path: path[1:]} }
	copyFrom := func(target wire.Location, sources ...wire.Location) wire.Transfer {
		t.Helper()
		var begun wire.Transfer
		resp := page.do(http.MethodPost, "/v1/transfers", nil, wire.NewTransfer{Sources: wire.Sources(sources...), Target: &target}, &begun)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("the transfer is refused: %s", resp.Status)
		}
		return e.finished(begun.ID)
	}
	reasons := func(id string, state wire.ItemState, want int) {
		t.Helper()
		items := e.items(id, state)
		for _, item := range items {
			if item.Error == nil || !strings.Contains(item.Error.Message, "belongs to the engine of filebridge") {
				t.Errorf("%s has the reason %+v", item.Source.Path, item.Error)
			}
		}
		if len(items) != want {
			t.Errorf("%d items are %s, want %d: %+v", len(items), state, want, items)
		}
	}

	// One by one, also by another way, and as the root of a connection.
	var other wire.Connection
	page.do(http.MethodPost, "/v1/connections", nil, wire.NewConnection{Label: "other", Type: "local", Root: e.dirs.Config}, &other)
	got := copyFrom(wire.Location{Connection: remote},
		onDisk(filepath.Join(e.dirs.Runtime, "engine.json")), onDisk(e.sealed()), onDisk(e.keyFile),
		onDisk(filepath.Join(e.dirs.State, "state.db")), onDisk(filepath.Join(links, "root", "run", "engine.json")),
		wire.Location{Connection: other.ID, Path: "connections.sealed"}, wire.Location{Connection: other.ID})
	if got.Files.Done != 0 {
		t.Errorf("one by one: %+v", got)
	}
	reasons(got.ID, wire.ItemSkipped, 1) // the key file
	reasons(got.ID, wire.ItemFailed, 6)  // the others are in folders that the queue cannot even list

	// The folders above them. The rest of what is there arrives.
	got = copyFrom(wire.Location{Connection: remote}, onDisk(root), onDisk(keys))
	reasons(got.ID, wire.ItemSkipped, 5) // four folders and the key file
	want := map[string]string{
		"planted.txt": "planted", filepath.Base(root) + "/": "", filepath.Base(root) + "/note.txt": "note",
		filepath.Base(keys) + "/": "", filepath.Base(keys) + "/other.txt": "other",
	}
	if filepath.Base(root) == filepath.Base(keys) {
		t.Fatal("both folders have the same name, so this test needs others")
	}
	compareTrees(t, "the server", server.Tree("/"), want)

	// Nothing gets in either.
	before := readTree(t, e.dirs.Config)
	got = copyFrom(onDisk(e.dirs.Config), wire.Location{Connection: remote, Path: "planted.txt"})
	reasons(got.ID, wire.ItemFailed, 1)
	compareTrees(t, "the config folder", readTree(t, e.dirs.Config), before)
}

func TestWebScreensCodeExpires(t *testing.T) {
	t.Parallel()
	e := start(t)
	page := &browser{t: t, address: e.runtimeFile().URL}
	command, printed, code := e.startUI()
	if err := command.Wait(); err == nil || !strings.Contains(printed.String(), "the code was not used in time") {
		t.Errorf("filebridge ui: %v, %s", err, printed)
	}
	if resp := page.do(http.MethodPost, "/v1/ui/session", nil, wire.NewSession{Ticket: code}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a code that is too old: %s", resp.Status)
	}
}

// The files need no token.
func TestWebScreensFiles(t *testing.T) {
	t.Parallel()
	e := start(t)
	page := &browser{t: t, address: e.runtimeFile().URL}
	// This is how a browser arrives from the file that "filebridge ui" writes.
	arriving := map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}
	for _, path := range []string{"/", "/transfers"} {
		resp := page.do(http.MethodGet, path, arriving, nil, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/html; charset=utf-8" ||
			!strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: %s %v", path, resp.Status, resp.Header)
		}
	}
	for path, status := range map[string]int{
		"/assets/none.js": http.StatusNotFound,
		"/v1/engine":      http.StatusForbidden,
		"/v1":             http.StatusForbidden,
	} {
		if resp := page.do(http.MethodGet, path, arriving, nil, nil); resp.StatusCode != status || strings.Contains(resp.Header.Get("Content-Type"), "html") {
			t.Errorf("%s: %s %v", path, resp.Status, resp.Header)
		}
	}
	foreign := map[string]string{"Host": "evil.example"}
	if resp := page.do(http.MethodGet, "/", foreign, nil, nil); resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("a foreign host: %s", resp.Status)
	}
}
