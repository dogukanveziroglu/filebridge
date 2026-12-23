//go:build unix

package acceptance

import (
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// TestWebScreensInBrowser gives the program to a real browser: ui/e2e/engine.spec.ts has the
// steps. It needs Node.js, the packages of ui/, a Chromium for Playwright and the built
// screens, so it only runs when somebody asks for it, as CI does. Then it is never skipped.
func TestWebScreensInBrowser(t *testing.T) {
	if os.Getenv("FILEBRIDGE_BROWSER") == "" {
		t.Skip("FILEBRIDGE_BROWSER is not set; ui/README.md says what the test needs")
	}
	if _, err := os.Stat(filepath.Join(root, "internal", "webui", "dist", "index.html")); err != nil {
		t.Fatalf("the program has no web screens: %v", err)
	}
	t.Parallel()

	// What "filebridge ui" runs to open the browser. It hands the file over to the test.
	opener, opened := t.TempDir(), filepath.Join(t.TempDir(), "file")
	script := "#!/bin/sh\nprintf %s \"$1\" > '" + opened + ".new' && mv '" + opened + ".new' '" + opened + "'\n"
	for _, name := range []string{"xdg-open", "open"} {
		if err := os.WriteFile(filepath.Join(opener, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e := start(t, "PATH="+opener+":"+os.Getenv("PATH"), "DISPLAY=:0")

	files := t.TempDir()
	for name, content := range map[string]string{
		"Çalışma notları/ığdır gezisi.txt": "notes",
		"links/data.csv": "a,b\n",
	} {
		if err := os.MkdirAll(filepath.Join(files, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(files, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("nowhere", filepath.Join(files, "links", "gone")); err != nil {
		t.Fatal(err)
	}
	key, nextKey := testssh.NewKey(t, ssh.KeyAlgoED25519), testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{Dir: files, HostKeys: []ssh.Signer{key}})

	screens, printed := e.command("ui"), &output{}
	screens.Stdout, screens.Stderr = printed, printed
	describe := func() (any, error) {
		host, port, err := net.SplitHostPort(server.Addr())
		return map[string]any{
			"host": host, "port": port, "user": testssh.User, "password": testssh.Password,
			"fingerprint": ssh.FingerprintSHA256(key.PublicKey()), "logins": server.LoginAttempts(),
		}, err
	}
	var mu sync.Mutex
	mux := http.NewServeMux()
	for path, answer := range map[string]func() (any, error){
		"/ui": func() (any, error) {
			if err := screens.Start(); err != nil {
				return nil, err
			}
			for {
				file, err := os.ReadFile(opened)
				if err == nil || !os.IsNotExist(err) {
					return string(file), err
				}
				time.Sleep(10 * time.Millisecond) // the test has a time limit of its own
			}
		},
		"/server": describe,
		"/new-key": func() (any, error) {
			key = nextKey
			server.SetHostKeys(key)
			server.DropConnections()
			return describe()
		},
	} {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			value, err := answer()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(value)
		})
	}
	control := httptest.NewServer(mux)
	defer control.Close()

	browser := exec.CommandContext(t.Context(), "npx", "--no-install", "playwright", "test")
	browser.Dir = filepath.Join(root, "ui")
	browser.Env = append(os.Environ(), "FILEBRIDGE_E2E="+control.URL)
	if out, err := browser.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s\nfilebridge ui: %s", err, out, printed)
	}
	if err := screens.Wait(); err != nil || !strings.Contains(printed.String(), "The web screens are open.\n") {
		t.Errorf("filebridge ui: %v, %s", err, printed)
	}
	left, err := fs.Glob(os.DirFS(e.dirs.Runtime), "ui-*")
	if err != nil || len(left) != 0 {
		t.Errorf("the file with the ticket is still there: %q, %v", left, err)
	}
}
