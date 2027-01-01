package rcl

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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

// The sign-in that somebody has given to the programs of Google is for Google. A connection that is saved already is asked at each opening too.
func TestAccountAtGoogleStaysThere(t *testing.T) {
	r, s := testRuntime(t, nil)
	var heard []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/token" {
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, "for "+r.FormValue("grant_type"))
			return
		}
		heard = append(heard, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"items":[{"name":"a.txt","size":"1"}]}`)
	}))
	t.Cleanup(server.Close)
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	program := func(more map[string]string) map[string]string {
		options := map[string]string{"client_credentials": "true", "client_id": "i", "client_secret": "s", "token_url": server.URL + "/token"}
		maps.Copy(options, more)
		return options
	}
	for name, test := range map[string]struct {
		options map[string]string
		code    wire.Code // "" if it is right
		want    string    // what the server hears then
	}{
		"the account of this computer":   {map[string]string{"env_auth": "true"}, wire.CodeOptionInvalid, ""},
		"with a sign-in beside it":       {map[string]string{"env_auth": "true", "token": `{"access_token":"mine"}`}, wire.CodeOptionInvalid, ""},
		"with an empty key beside it":    {map[string]string{"env_auth": "true", "service_account_file": empty}, wire.CodeOptionInvalid, ""},
		"an empty key":                   {map[string]string{"service_account_file": empty}, wire.CodeOptionInvalid, ""},
		"an empty key for anonymous":     {map[string]string{"service_account_file": empty, "anonymous": "true", "env_auth": "true"}, "", ""},
		"an empty key with access token": {map[string]string{"service_account_file": empty, "access_token": "mine"}, "", "Bearer mine"},
		"an empty key with a sign-in":    {map[string]string{"service_account_file": empty, "token": `{"access_token":"mine"}`}, "", "Bearer mine"},
		"an empty key and a bad sign-in": {map[string]string{"service_account_file": empty, "token": `{"access_token":5}`}, wire.CodeOptionInvalid, ""},
		"env_auth before a sign-in":      {map[string]string{"service_account_file": empty, "env_auth": "true", "token": `{"access_token":"mine"}`}, wire.CodeOptionInvalid, ""},
		"env_auth before access token":   {map[string]string{"service_account_file": empty, "env_auth": "true", "access_token": "mine"}, wire.CodeOptionInvalid, ""},
		"no sign-in":                     {map[string]string{}, wire.CodeRemoteAuthFailed, ""},
		"one with nothing in it":         {map[string]string{"token": "{}"}, wire.CodeRemoteAuthFailed, ""},
		"one that rclone cannot read":    {map[string]string{"token": `{"access_token":5}`}, wire.CodeRemoteAuthFailed, ""},
		"a sign-in for this connection":  {map[string]string{"token": `{"access_token":"mine"}`}, "", "Bearer mine"},
		"the old format of a sign-in":    {map[string]string{"token": `{"AccessToken":"mine","RefreshToken":"again"}`}, "", "Bearer mine"},
		"an old damaged sign-in":         {map[string]string{"token": `{"AccessToken":"mine","RefreshToken":5}`}, wire.CodeRemoteAuthFailed, ""},
		"an old sign-in without access":  {map[string]string{"token": `{"RefreshToken":"again"}`}, wire.CodeRemoteAuthFailed, ""},
		"a token for this connection":    {map[string]string{"access_token": "mine"}, "", "Bearer mine"},
		"somebody who does not sign in ": {map[string]string{"anonymous": "true"}, "", ""},
		"a program that signs in itself": {program(nil), "", "Bearer for client_credentials"},
		"with an empty key beside that":  {program(map[string]string{"service_account_file": empty}), "", "Bearer for client_credentials"},
		"with a damaged sign-in too":     {program(map[string]string{"token": `{"access_token":5}`}), "", "Bearer for client_credentials"},
		"with env_auth before all that":  {program(map[string]string{"service_account_file": empty, "env_auth": "true"}), wire.CodeOptionInvalid, ""},
	} {
		test.options["endpoint"], test.options["project_number"] = server.URL, "1"
		id := s.add("c_1", "google cloud storage", test.options)
		heard = nil
		_, err := r.List(t.Context(), id, "bucket")
		if test.code != "" {
			if wantCode(t, err, test.code); len(heard) > 0 {
				t.Errorf("%s: the server has heard %q", name, heard)
			}
		} else if err != nil || len(heard) == 0 || heard[0] != test.want {
			t.Errorf("%s: %v; the server has heard %q", name, err, heard)
		}
		if err := s.Delete(id); err != nil {
			t.Fatal(err)
		}
		r.Invalidate(id)
	}
}
