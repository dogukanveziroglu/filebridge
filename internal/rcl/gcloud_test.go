package rcl

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A connection can take the sign-in of gcloud on this computer. After that one has ended, the user signs in there again, and the next try
// has to read what is there then.
func TestNewSignInOfGcloud(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("elsewhere, Go asks the system for its certificates, and the file has another place")
	}
	const inner = "FILEBRIDGE_TEST_GCLOUD"
	if os.Getenv(inner) == "" { // Go reads the variables for a proxy only once in a process
		cloud := testcloud.Start(t)
		var works atomic.Value
		works.Store("first")
		cloud.Handle("oauth2.googleapis.com", func(w http.ResponseWriter, r *http.Request) {
			if token := r.FormValue("refresh_token"); token != works.Load() {
				answerJSON(w, http.StatusBadRequest, `{"error":"invalid_grant"}`)
				return
			}
			answerJSON(w, http.StatusOK, `{"access_token":"a","token_type":"Bearer","expires_in":1}`)
		})
		for _, host := range []string{"www.googleapis.com", "storage.googleapis.com"} {
			cloud.Handle(host, func(w http.ResponseWriter, _ *http.Request) {
				answerJSON(w, http.StatusOK, `{"id":"root","files":[],"items":[]}`)
			})
		}
		cloud.Handle("test.example", func(w http.ResponseWriter, r *http.Request) { works.Store(r.URL.Query().Get("works")) })
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestNewSignInOfGcloud$", "-test.v")
		c.Env = append(append(os.Environ(), cloud.Env()...), inner+"=1", "GOOGLE_APPLICATION_CREDENTIALS=")
		if out, err := c.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS") {
			t.Errorf("%v\n%s", err, out)
		}
		return
	}

	r, s := testRuntime(t, nil)
	login := func(token string) {
		folder := filepath.Join(os.Getenv("HOME"), ".config", "gcloud")
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		text := fmt.Sprintf(`{"type":"authorized_user","client_id":"g","client_secret":"s","refresh_token":%q}`, token)
		if err := os.WriteFile(filepath.Join(folder, "application_default_credentials.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	accept := func(token string) {
		answer, err := http.Get("https://test.example/?works=" + token)
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
	}
	for _, one := range []struct {
		typ     string
		options map[string]string
	}{
		{"drive", map[string]string{"env_auth": "true", "scope": "drive"}},
		{"google cloud storage", map[string]string{"env_auth": "true", "project_number": "1"}},
		{"google cloud storage", map[string]string{"project_number": "1"}}, // rclone looks there if it has nothing else
	} {
		accept("first")
		login("first")
		id := s.add("c_1", one.typ, one.options)
		list := func() error { _, err := r.List(t.Context(), id, ""); return err }
		if err := list(); err != nil {
			t.Fatalf("%s: %v", one.typ, err)
		}
		accept("second")
		wantCode(t, list(), wire.CodeRemoteAuthFailed)
		wantCode(t, list(), wire.CodeRemoteAuthFailed)
		login("second")
		if err := list(); err != nil {
			t.Errorf("%s with %v: the new sign-in: %v", one.typ, one.options, err)
		}
		r.Invalidate(id)
	}
}
