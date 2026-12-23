//go:build unix

package acceptance

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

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
		req.Header.Set(name, value)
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
func (e *engine) startUI() (c *exec.Cmd, printed *output, code string) {
	e.t.Helper()
	c, printed = e.command("ui"), &output{}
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
