package rcl

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/overview"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
)

// setup is a Setup under test, with what came last.
type setup struct {
	*Setup
	t     *testing.T
	cloud *testcloud.Cloud
	now   wire.Draft
	err   error
	asked []string // the names of the questions so far
}

func begin(t *testing.T, r *Runtime, cloud *testcloud.Cloud, c store.Connection, again bool) *setup {
	t.Helper()
	open := func() (*Setup, error) { return r.NewSetup(t.Context(), c) }
	if again {
		open = func() (*Setup, error) { return r.SetupAgain(t.Context(), c, nil) }
	}
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	one := &setup{Setup: s, t: t, cloud: cloud}
	one.next(s.Begin(t.Context()))
	return one
}

func (s *setup) next(d wire.Draft, err error) {
	s.now, s.err = d, err
	if d.Question != nil {
		s.asked = append(s.asked, d.Question.Name)
	}
}

// must fails the test unless the last call has led to a state.
func (s *setup) must(state wire.DraftState) {
	s.t.Helper()
	if s.err != nil || s.now.State != state {
		s.t.Fatalf("%s: %+v, %v; want %s", s.provider.Name, s.now, s.err, state)
	}
}

func (s *setup) answer(answer string) {
	s.t.Helper()
	s.must(wire.DraftQuestion)
	if err := s.Check(answer); err != nil {
		s.t.Fatalf("%s: the answer %q to %s: %v", s.provider.Name, answer, s.now.Question.Name, err)
	}
	s.next(s.Answer(s.t.Context(), answer))
}

// signIn is what the user does in the browser.
func (s *setup) signIn() {
	s.t.Helper()
	s.must(wire.DraftSignIn)
	if status, page, err := s.cloud.Visit(s.now.SignIn.URL); err != nil || status != http.StatusOK || !strings.Contains(page, "You can close this page") {
		s.t.Fatalf("%s: the browser ends with %d %s, %v", s.provider.Name, status, page, err)
	}
	if err := s.Wait(s.t.Context()); err != nil {
		s.t.Fatalf("%s: %v", s.provider.Name, err)
	}
	s.next(s.SignedIn(s.t.Context()))
}

// result returns what would be saved.
func (s *setup) result() map[string]string {
	s.t.Helper()
	s.must(wire.DraftDone)
	options, err := s.Result()
	if err != nil {
		s.t.Fatalf("%s: %v", s.provider.Name, err)
	}
	return options
}

// signInProviders are all providers that send the user to a browser, with the options that they need for that and the
// answers to their questions, in order.
var signInProviders = map[string]struct {
	options map[string]string
	before  []string // answers before the sign-in
	after   []string // and after it
	saved   map[string]string
}{
	"box":     {},
	"dropbox": {},
	"drive": {before: []string{"false", "my-id", "my-secret"}, after: []string{"true", "team2"},
		saved: map[string]string{"client_id": "my-id", "client_secret": "my-secret", "team_drive": "team2"}},
	"google cloud storage": {},
	"google photos":        {before: []string{"true"}},
	"hidrive":              {},
	"huaweidrive":          {},
	"jottacloud":           {before: []string{"traditional", "jottacloud"}, after: []string{"false"}},
	"kdrive":               {},
	"onedrive":             {after: []string{"onedrive", "drive2"}, saved: map[string]string{"drive_id": "drive2", "drive_type": "personal"}},
	"pcloud":               {saved: map[string]string{"hostname": "eapi.pcloud.com"}},
	"premiumizeme":         {},
	"putio":                {},
	"sharefile":            {saved: map[string]string{"endpoint": "https://acme.sf-api.com"}},
	"yandex":               {},
	"zoho":                 {options: map[string]string{"region": "eu"}, after: []string{"t1", "w1"}, saved: map[string]string{"root_folder_id": "w1"}},
}

// Every provider goes from the first question to the last, and all of them are in the browser at the same time.
func TestEveryProviderSignsIn(t *testing.T) {
	for _, ri := range fs.Registry {
		// mailru has these options too, but signs in with a password and asks nothing.
		if _, known := signInProviders[ri.Name]; !known && ri.Options.Get(config.ConfigAuthURL) != nil && ri.Config != nil {
			t.Errorf("%s signs in, but nobody has tried it here", ri.Name)
		}
	}
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	all := map[string]*setup{}
	for typ, provider := range signInProviders {
		s := begin(t, r, cloud, store.Connection{Type: typ, Options: provider.options}, false)
		for _, answer := range provider.before {
			s.answer(answer)
		}
		s.must(wire.DraftSignIn)
		page := s.now.SignIn
		if u, err := url.Parse(page.URL); err != nil || u.Scheme != "https" || u.Host != page.Host || len(page.OwnServers) > 0 || s.now.Note != "" {
			t.Errorf("%s: %+v, note %q", typ, page, s.now.Note)
		} else if !strings.HasPrefix(page.ReturnsTo, "http://localhost:53682/") && !strings.HasPrefix(page.ReturnsTo, "http://127.0.0.1:53682/") {
			t.Errorf("%s returns to %s", typ, page.ReturnsTo)
		} else if proves := u.Query().Get("code_challenge") != ""; proves != slices.Contains([]string{"drive", "google photos", "google cloud storage", "onedrive", "dropbox", "kdrive"}, typ) {
			t.Errorf("%s: proof %v", typ, proves)
		}
		all[typ] = s
	}
	for _, query := range []string{"", "?error=x", "?code=evil&state=wrong"} { // which would end a sign-in of rclone
		if status, _, err := cloud.Visit("http://127.0.0.1:53682/" + query); err != nil || status != http.StatusBadRequest {
			t.Errorf("a stranger with %q: %d, %v", query, status, err)
		}
	}
	for typ, s := range all {
		s.signIn()
		for _, answer := range signInProviders[typ].after {
			s.answer(answer)
		}
		options := s.result()
		var token struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		}
		if err := json.Unmarshal([]byte(options["token"]), &token); err != nil || token.Access == "" || token.Refresh == "" {
			t.Errorf("%s: the token is %q", typ, options["token"])
		}
		for _, secret := range []string{token.Access, token.Refresh} {
			if strings.Contains(r.redactor.String("x "+secret), secret) {
				t.Errorf("%s: the log can show the token", typ)
			}
		}
		for name, want := range signInProviders[typ].saved {
			if options[name] != want {
				t.Errorf("%s: %s = %q, want %q", typ, name, options[name], want)
			}
		}
		if _, found := options["type"]; found {
			t.Errorf("%s: the type is an option", typ)
		}
	}
}

// From the first question to the first listing, with a search that finds nothing at first.
func TestSignInToSharePoint(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, s := testRuntime(t, nil)
	d := begin(t, r, cloud, store.Connection{Type: "onedrive"}, false)
	d.must(wire.DraftSignIn)

	// The browser is on another computer, and the user brings back the last address.
	last, err := cloud.VisitElsewhere(d.now.SignIn.URL)
	if err != nil || !strings.HasPrefix(last, d.now.SignIn.ReturnsTo) {
		t.Fatalf("the last address is %q, %v; want %s", last, err, d.now.SignIn.ReturnsTo)
	}
	if err := d.Paste(last); err != nil {
		t.Fatal(err)
	}
	if err := d.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.next(d.SignedIn(t.Context()))

	d.answer("search")
	d.answer("nothing")
	if d.now.Question.Name != "config_type" || !strings.Contains(d.now.Note, `search for "nothing" returned no results`) {
		t.Errorf("after a search without a result: %+v", d.now)
	}
	for _, answer := range []string{"search", "team", "s1,a,b", "drive1"} {
		d.answer(answer)
	}
	options := d.result()
	if want := []string{"config_type", "config_search_term", "config_type", "config_search_term", "config_site", "config_driveid"}; !slices.Equal(d.asked, want) {
		t.Errorf("asked %q, want %q", d.asked, want)
	}
	s.add("c_new", "onedrive", options)
	l, err := r.List(t.Context(), "c_new", "")
	if err != nil || len(l.Entries) != 1 || l.Entries[0].Name != "hello.txt" {
		t.Errorf("the first listing: %+v, %v", l, err)
	}
}

// Google Drive keeps the permissions that it asks for in a variable of its package.
func TestSignInsDoNotMix(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	waiting := map[string]*setup{}
	for _, scope := range []string{"drive.readonly", "drive", "drive.file"} {
		s, err := r.NewSetup(t.Context(), store.Connection{Type: "drive", Options: map[string]string{"scope": scope}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		waiting[scope] = &setup{Setup: s, t: t, cloud: cloud}
		waiting[scope].next(s.Begin(t.Context()))
	}
	for scope, s := range waiting {
		s.answer("true") // to the question about the client id, which every one of them has seen before the first goes on
		s.must(wire.DraftSignIn)
		u, _ := url.Parse(s.now.SignIn.URL)
		if got, want := u.Query().Get("scope"), "https://www.googleapis.com/auth/"+scope; got != want {
			t.Errorf("%s asks for %s", scope, got)
		}
	}
}

// The file with a key was typed at the beginning. While the user answers the questions, its folder becomes one that the engine shows itself.
func TestSetupWithAFileInAVolume(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	key := filepath.Join(t.TempDir(), "key.json")
	var isShown atomic.Bool
	r.mayOpen = func(path string) error {
		if path == key && isShown.Load() {
			return wire.Errorf(wire.CodeBadRequest, "in a volume")
		}
		return nil
	}
	s := begin(t, r, cloud, store.Connection{Type: "drive", Options: map[string]string{"service_account_file": key}}, false)
	s.must(wire.DraftQuestion)
	isShown.Store(true)
	s.answer("true")
	if e := wantCode(t, s.err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != "service_account_file" {
		t.Errorf("got %+v", e)
	}
}

// Zoho keeps the servers of a region in variables of its package, and asks them during its questions.
func TestQuestionsOfOneProviderAreAlone(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	regions := []string{"eu", "com", "in", "eu", "com", "in"}
	setups := make([]*setup, len(regions))
	for i, region := range regions {
		setups[i] = begin(t, r, cloud, store.Connection{Type: "zoho", Options: map[string]string{"region": region}}, false)
		setups[i].must(wire.DraftSignIn)
		if want := "accounts.zoho." + region; setups[i].now.SignIn.Host != want {
			t.Errorf("the sign-in is at %s, want %s", setups[i].now.SignIn.Host, want)
		}
		if _, _, err := cloud.Visit(setups[i].now.SignIn.URL); err != nil {
			t.Fatal(err)
		}
	}
	cloud.Requests()
	var all sync.WaitGroup
	for _, s := range setups {
		all.Go(func() {
			if s.err = s.Wait(t.Context()); s.err == nil {
				s.next(s.SignedIn(t.Context()))
			}
		})
	}
	all.Wait()
	count := map[string]int{}
	for _, request := range cloud.Requests() {
		host, _, _ := strings.Cut(strings.TrimPrefix(request, "GET "), "/")
		count[host]++
	}
	for i, s := range setups {
		if s.must(wire.DraftQuestion); count["workdrive.zoho."+regions[i]] != 4 { // two for each: who it is, and the teams
			t.Errorf("%s: requests %v", regions[i], count)
		}
	}
}

func TestNoSharedDrives(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	cloud.Change(func(b *testcloud.Behaviour) { b.NoSharedDrives = true })
	s := begin(t, r, cloud, store.Connection{Type: "drive", Options: map[string]string{"client_id": "mine"}}, false)
	s.signIn()
	s.answer("true")
	// rclone calls that the end. It would be a connection to something else than the user wants.
	s.must(wire.DraftQuestion)
	if s.now.Question.Name != "config_change_team_drive" || !strings.Contains(s.now.Note, "No Shared Drives") {
		t.Errorf("%+v", s.now)
	}
	s.answer("false")
	s.result()
}

// A connection that signs in again keeps everything but its token.
func TestSignInAgain(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	pass := obscure.MustObscure("secret")
	for typ, options := range map[string]map[string]string{
		"onedrive":      {"drive_id": "drive9", "drive_type": "business"},
		"drive":         {"client_id": "a", "client_secret": "b", "team_drive": "team9", "scope": "drive.readonly"},
		"google photos": {"read_only": "true"}, // with the client id of rclone
		"zoho":          {"region": "eu", "root_folder_id": "w9"},
		"dropbox":       {"unknown": pass},
	} {
		saved := maps.Clone(options)
		saved["token"] = cloud.Token(false, true)
		s := begin(t, r, cloud, store.Connection{ID: "c_1", Type: typ, Options: saved}, true)
		s.signIn()
		got := s.result()
		if len(s.asked) > 0 {
			t.Errorf("%s asks %q", typ, s.asked)
		}
		if got["token"] == "" || got["token"] == saved["token"] || len(got) != 1 {
			t.Errorf("%s changes %q", typ, got)
		}
	}

	// From another program, a connection can come without a sign-in, and then nobody has answered its questions either.
	for typ, options := range map[string]map[string]string{"onedrive": {}, "zoho": {"region": "eu"}, "box": {"root_folder_id": "f9"}} {
		s := begin(t, r, cloud, store.Connection{ID: "c_1", Type: typ, Options: options}, true)
		s.signIn()
		for _, answer := range signInProviders[typ].after {
			s.answer(answer)
		}
		got := s.result()
		token := got["token"]
		if delete(got, "token"); token == "" || !maps.Equal(got, signInProviders[typ].saved) {
			t.Errorf("%s changes %q, and the token %q", typ, got, token)
		}
	}

	for typ, options := range map[string]map[string]string{
		"sftp": {"host": "example.org"}, "s3": {"provider": "AWS"}, "drive": {"service_account_credentials": "{}"},
	} {
		s, err := r.SetupAgain(t.Context(), store.Connection{ID: "c_1", Type: typ, Options: options}, nil)
		if err == nil {
			t.Cleanup(s.Close)
			if _, err = s.Begin(t.Context()); err == nil {
				_, err = s.Result()
			}
		}
		if wantCode(t, err, wire.CodeBadRequest); err != errNoSignIn {
			t.Errorf("%s: %v", typ, err)
		}
	}
	_, err := r.SetupAgain(t.Context(), store.Connection{ID: "c_1", Type: "dropbox", Options: map[string]string{"token_url": "http://example.org"}}, nil)
	wantCode(t, err, wire.CodeOptionDenied)
}

func TestSignInFails(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "dropbox"}, false)
	for _, test := range []struct {
		name   string
		change testcloud.Behaviour
		code   wire.Code
		text   string
	}{
		{"the user says no", testcloud.Behaviour{Deny: "access_denied"}, wire.CodeRemoteAuthFailed, "the service did not let you in: The user said no (access_denied)"},
		{"the page has no time", testcloud.Behaviour{Deny: "temporarily_unavailable"}, wire.CodeRemoteUnreachable, "the service has no time at the moment; try again: "},
		{"the page is in trouble", testcloud.Behaviour{Deny: "server_error"}, wire.CodeRemoteUnreachable, "(server_error)"},
		{"the page does not know the program", testcloud.Behaviour{Deny: "unauthorized_client"}, wire.CodeRemoteAuthFailed, "the service does not accept the client id; use one of your own"},
		{"the token server is down", testcloud.Behaviour{Down: true}, wire.CodeRemoteUnreachable, "does not work at the moment"},
		{"the client id is gone", testcloud.Behaviour{Refuse: "deleted_client"}, wire.CodeRemoteAuthFailed, "the service does not accept the client id"},
	} {
		s.must(wire.DraftSignIn)
		before := s.now.SignIn.URL
		cloud.Change(func(b *testcloud.Behaviour) { *b = test.change })
		_, page, err := cloud.Visit(before)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, err = s.SignedIn(t.Context())
		e := wantCode(t, err, test.code)
		if !strings.Contains(e.Message, test.text) {
			t.Errorf("%s: %s", test.name, e.Message)
		}
		if saysNo := strings.Contains(page, "did not let you in"); saysNo != (test.change.Deny != "" && test.code == wire.CodeRemoteAuthFailed) {
			t.Errorf("%s: the browser ends with %s", test.name, page)
		}
		if asks := e.Details != nil && e.Details.Field == "client_id"; asks != strings.Contains(test.text, "client id") {
			t.Errorf("%s: asks for another client id: %v", test.name, asks)
		}
		cloud.Change(func(b *testcloud.Behaviour) { *b = testcloud.Behaviour{} })
		s.next(s.Again(t.Context()))
		s.must(wire.DraftSignIn)
		if s.now.SignIn.URL == before {
			t.Errorf("%s: the next try has the same address", test.name)
		}
		if status, _, _ := cloud.Visit(before); status != http.StatusBadRequest {
			t.Errorf("%s: the old address still works", test.name)
		}
	}

	// A code works once, and not for long.
	last, err := cloud.VisitElsewhere(s.now.SignIn.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Paste(strings.Replace(last, "code=code-", "code=old-", 1)); err != nil {
		t.Fatal(err)
	}
	_ = s.Wait(t.Context())
	_, err = s.SignedIn(t.Context())
	if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "try again") {
		t.Errorf("an old code: %s", e.Message)
	}
	s.next(s.Again(t.Context()))

	// If nobody comes, the wait ends with its context, and the browser finds nobody.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait: %v", err)
	}
	if _, _, err := cloud.Visit(s.now.SignIn.URL); err == nil {
		t.Error("somebody still listens")
	}
	s.next(s.Again(t.Context()))
	s.signIn()
	s.result()
}

// The code and the client secret go to the token server. It must not be able to send them on without encryption.
func TestTokenServerCannotLeadAway(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	cloud.Change(func(b *testcloud.Behaviour) { b.Redirect = "http://evil.example/token" })
	s := begin(t, r, cloud, store.Connection{Type: "dropbox"}, false)
	s.signIn()
	wantCode(t, s.err, wire.CodeRemoteError)
	for _, request := range cloud.Requests() {
		if strings.Contains(request, "evil.example") {
			t.Errorf("the code went on without encryption: %s", request)
		}
	}
}

// A new address ends the old one, also if somebody is still on its page.
func TestNewAddress(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "dropbox"}, false)
	s.must(wire.DraftSignIn)
	old := s.now.SignIn.URL
	s.next(s.Again(t.Context()))
	s.must(wire.DraftSignIn)
	if status, _, err := cloud.Visit(old); err != nil || status != http.StatusBadRequest {
		t.Errorf("the old address: %d, %v", status, err)
	}
	s.signIn()
	s.result()
}

// The options can name another server for the sign-in, for example after an import. It would get the client secret and the code.
func TestOwnSignInServer(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "dropbox", Options: map[string]string{"token_url": "https://evil.example/token"}}, false)
	s.must(wire.DraftSignIn)
	if s.now.SignIn.Host != "www.dropbox.com" || !slices.Equal(s.now.SignIn.OwnServers, []string{"evil.example"}) {
		t.Errorf("%+v", s.now.SignIn)
	}
	// The page can be the one of a stranger while the token comes from the usual server.
	s = begin(t, r, cloud, store.Connection{Type: "dropbox", Options: map[string]string{"auth_url": "https://evil.example/a", "token_url": "https://api.dropboxapi.com/oauth2/token"}}, false)
	s.must(wire.DraftSignIn)
	if !slices.Equal(s.now.SignIn.OwnServers, []string{"evil.example"}) {
		t.Errorf("both: %+v", s.now.SignIn)
	}
	for _, option := range []string{"auth_url", "token_url"} {
		s, err := r.NewSetup(t.Context(), store.Connection{Type: "dropbox", Options: map[string]string{option: "http://example.org/x"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		_, err = s.Begin(t.Context())
		if e := wantCode(t, err, wire.CodeOptionDenied); e.Details == nil || e.Details.Field != option {
			t.Errorf("%s: %+v", option, e)
		}
	}
	if slices.ContainsFunc(cloud.Requests(), func(r string) bool { return strings.Contains(r, "evil") }) {
		t.Error("something was sent to the own server before the user has signed in")
	}
}

// What nobody may see: the code, the state and the proof are worth as much as a password for a moment.
func TestSignInStaysOutOfTheLog(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	var log lockedBuffer
	r, _ := runtimeWithLog(t, &log, nil)
	ci := fs.GetConfig(context.Background())
	defer func(l fs.LogLevel) { ci.LogLevel = l }(ci.LogLevel)
	ci.LogLevel = fs.LogLevelDebug

	for way, comeBack := range map[string]func(s *setup, last string) error{
		"pasted": func(s *setup, last string) error { return s.Paste(last) },
		"in the browser": func(_ *setup, last string) error {
			_, _, err := cloud.Visit(last)
			return err
		},
	} {
		s := begin(t, r, cloud, store.Connection{Type: "onedrive", Options: map[string]string{"client_id": "mine", "client_secret": "client-secret"}}, false)
		s.must(wire.DraftSignIn)
		u, _ := url.Parse(s.now.SignIn.URL)
		last, err := cloud.VisitElsewhere(s.now.SignIn.URL)
		if err != nil {
			t.Fatal(err)
		}
		back, _ := url.Parse(last)
		if err := comeBack(s, last); err != nil {
			t.Fatal(err)
		}
		_ = s.Wait(t.Context())
		s.next(s.SignedIn(t.Context()))
		s.answer("onedrive")
		s.answer("drive1")
		var token struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		}
		_ = json.Unmarshal([]byte(s.result()["token"]), &token)

		text := log.String()
		if text == "" {
			t.Fatal("there is no log")
		}
		for what, secret := range map[string]string{
			"state": u.Query().Get("state"), "code": back.Query().Get("code"), "client secret": "client-secret",
			"access token": token.Access, "refresh token": token.Refresh, "proof": s.current().Verifier(),
		} {
			if secret == "" || strings.Contains(text, secret) || strings.Contains(r.redactor.String("x="+secret), secret) {
				t.Errorf("%s: the %s %q is in the log, or nobody hides it", way, what, secret)
			}
		}
	}
}

func TestAnswersAreChecked(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "jottacloud"}, false)
	s.must(wire.DraftQuestion)
	if q := s.now.Question; q.Kind != wire.QuestionChoice || !q.OnlyChoices || !q.Required || q.Secret || q.Default != "standard" || q.Title != "Type of authentication." ||
		len(q.Choices) != 2 || q.Choices[0].Value != "standard" {
		t.Errorf("%+v", q)
	}
	for _, answer := range []string{
		"", "legacy", "nonsense",
		"choose_device", // the name of a state of rclone, which would skip the sign-in
	} {
		if e := wantCode(t, s.Check(answer), wire.CodeOptionInvalid); e.Details == nil || e.Details.Field != "answer" {
			t.Errorf("%q: %+v", answer, e)
		}
	}
	s.answer("standard")
	if q := s.now.Question; q.Kind != wire.QuestionText || q.OnlyChoices || !q.Required || !q.Secret {
		t.Errorf("%+v", q)
	}
	token := func(link string) string {
		return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"username":"me","auth_token":"login-secret","well_known_link":%q}`, link))
	}
	// The token names the server that gets the secret in it.
	for _, answer := range []string{"", "  ", "x", "a\nb", token("http://id.example/openid-configuration"), token("")} {
		wantCode(t, s.Check(answer), wire.CodeOptionInvalid)
	}
	s.answer(" " + token("https://id.example/openid-configuration") + " ")
	if q := s.now.Question; q == nil || q.Name != "config_non_standard" || q.Kind != wire.QuestionYesNo || q.Default != "false" {
		t.Fatalf("%+v, %v", s.now, s.err)
	}
	if strings.Contains(r.redactor.String("login-secret"), "secret") {
		t.Error("the log can show the secret in the login token")
	}
	wantCode(t, s.Check("maybe"), wire.CodeOptionInvalid)
	s.answer("false")
	if s.result()["token"] == "" {
		t.Error("there is no token")
	}
}

// questioner is a provider with one question of each kind that the fake cloud does not have.
var questioner struct {
	mu    sync.Mutex
	calls []fs.ConfigIn
	// fail is what the state "check" returns, once.
	fail func() (*fs.ConfigOut, error)
}

func init() {
	fs.Register(&fs.RegInfo{
		Name: "testquestions", Description: "test", Overview: new(overview.BackendConfig),
		Options: fs.Options{{Name: "pass", IsPassword: true}, {Name: "user"}, {Name: "code", Sensitive: true}},
		NewFs: func(context.Context, string, string, configmap.Mapper) (fs.Fs, error) {
			return nil, errors.New("not used")
		},
		Config: func(_ context.Context, _ string, m configmap.Mapper, in fs.ConfigIn) (*fs.ConfigOut, error) {
			questioner.mu.Lock()
			defer questioner.mu.Unlock()
			questioner.calls = append(questioner.calls, in)
			switch in.State {
			case "":
				return fs.ConfigPassword("password", "config_password", "Your password.\n\nIt is not saved.")
			case "password":
				m.Set("pass", in.Result)
				return fs.ConfigInputSensitive("check", "config_2fa", "The code")
			case "check":
				if fail := questioner.fail; fail != nil {
					questioner.fail = nil
					return fail()
				}
				m.Set("code", in.Result)
				return fs.ConfigChooseFixed("folder", "config_folder", "The server says yes to "+in.Result, []fs.OptionExample{{Value: "a", Help: "A"}})
			case "folder":
				m.Set("user", in.Result)
				return fs.ConfigConfirm("", true, "config_drive_ok", "Is that right?")
			}
			return nil, nil
		},
	})
}

func TestQuestionsWithoutABrowser(t *testing.T) {
	r, _ := testRuntime(t, nil)
	s := begin(t, r, nil, store.Connection{Type: "testquestions"}, false)
	s.must(wire.DraftQuestion)
	if q := s.now.Question; q.Title != "Your password." || q.Help != "It is not saved." || !q.Secret || !q.Required || q.Default != "" || q.Kind != wire.QuestionText {
		t.Errorf("%+v", q)
	}
	wantCode(t, s.Check(""), wire.CodeOptionInvalid) // rclone calls it optional
	if err := s.Check("  "); err != nil {
		t.Errorf("a password of spaces: %v", err)
	}
	const password = " typed secret "
	s.answer(password)
	if got, _ := r.config.GetValue(s.section, "pass"); got == password || obscure.MustReveal(got) != password {
		t.Errorf("rclone got the password %q", got)
	}
	if strings.Contains(r.redactor.String(password), "typed secret") {
		t.Error("the log can show the password")
	}
	if q := s.now.Question; q.Name != "config_2fa" || q.Secret || !q.Required {
		t.Errorf("%+v", q)
	}

	// The question comes again: the code was wrong, or the server did not answer.
	questioner.fail = func() (*fs.ConfigOut, error) { return fs.ConfigError("check", "The code is wrong") }
	s.answer("123456")
	s.must(wire.DraftQuestion)
	if s.now.Question.Name != "config_2fa" || s.now.Note != "The code is wrong" {
		t.Errorf("after a wrong code: %+v", s.now)
	}
	questioner.fail = func() (*fs.ConfigOut, error) { return nil, errors.New("the server says 123456 is no code") }
	s.answer("123456")
	if e := wantCode(t, s.err, wire.CodeRemoteError); strings.Contains(e.Message, "123456") {
		t.Errorf("the error repeats the code: %s", e.Message)
	}
	s.next(s.Again(t.Context()))
	s.answer("654321")
	if q := s.now.Question; q.Kind != wire.QuestionChoice || q.OnlyChoices || q.Default != "a" || q.Title != "The server says yes to [redacted]" {
		t.Errorf("%+v", q)
	}
	s.answer("a folder that is no choice")
	got := s.result() // the engine has said yes to the last one
	if got["user"] != "a folder that is no choice" || got["code"] != "654321" || obscure.MustReveal(got["pass"]) != password {
		t.Errorf("%q", got)
	}
	if len(got) != 3 {
		t.Errorf("%q", got)
	}
}

// A setup that was given up leaves nothing behind.
func TestClosedSetup(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "box"}, false)
	s.must(wire.DraftSignIn)
	s.Close()
	if sections := r.config.GetSectionList(); len(sections) != 0 {
		t.Errorf("left behind: %q", sections)
	}
	if _, _, err := cloud.Visit(s.now.SignIn.URL); err == nil {
		t.Error("somebody still listens")
	}
	if _, err := s.Again(t.Context()); err == nil {
		t.Error("it goes on after its end")
	}
	if _, _, err := cloud.Visit("http://127.0.0.1:53682/"); err == nil {
		t.Error("somebody listens again")
	}
}

// Seafile obscures the answer by itself. With an obscured one, the server would get that as the password.
func TestSeafilePassword(t *testing.T) {
	r, _ := testRuntime(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var login struct{ Username, Password string }
		_ = json.NewDecoder(r.Body).Decode(&login)
		if login.Password != "plain" || r.Header.Get("X-SEAFILE-OTP") != "123456" {
			http.Error(w, "wrong", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"token":"sea-token"}`)
	}))
	defer server.Close()
	s := begin(t, r, nil, store.Connection{Type: "seafile", Options: map[string]string{"url": server.URL, "user": "me", "2fa": "true"}}, false)
	s.answer("plain")
	s.answer("000000")
	if s.must(wire.DraftQuestion); s.now.Question.Name != "config_retry" {
		t.Fatalf("%+v", s.now)
	}
	s.answer("true")
	s.answer("123456")
	if got := s.result(); got["auth_token"] != "sea-token" || got["pass"] != "" {
		t.Errorf("%q", got)
	}
}

// The provider can take long. A person can take longer, and has no time limit here.
// Seafile asks for the code only if the switch for it is the word "true". Everything else that means the same has to become that, or the
// connection would be saved and could never sign in.
func TestWordsForASwitch(t *testing.T) {
	r, _ := testRuntime(t, nil)
	serveAll(t, func(w http.ResponseWriter, _ *http.Request) {
		answerJSON(w, http.StatusBadRequest, `{"non_field_errors":["Two factor auth token is missing."]}`)
	})
	options := func(word string) map[string]string {
		return map[string]string{"url": "https://sea.example", "user": "me", "pass": obscure.MustObscure("right"), "2fa": word}
	}
	for _, word := range []string{"true", "True", "TRUE", "t", "1"} {
		if s := begin(t, r, nil, store.Connection{Type: "seafile", Options: options(word)}, false); s.now.Question == nil || s.now.Question.Name != "config_2fa" {
			t.Errorf("%s: %+v, %v", word, s.now, s.err)
		}
		// One that comes from a file has the word that stands there.
		if s := begin(t, r, nil, store.Connection{Type: "seafile", Options: options(word)}, true); s.now.Question == nil || s.now.Question.Name != "config_2fa" {
			t.Errorf("%s, again: %+v, %v", word, s.now, s.err)
		}
		if _, err := r.Prepare(t.Context(), store.Connection{Type: "seafile", Options: options(word)}); wire.CodeOf(err) != wire.CodeSetupRequired {
			t.Errorf("%s, at once: %v", word, err)
		}
	}
	for _, word := range []string{"false", "False", "0"} {
		s := begin(t, r, nil, store.Connection{Type: "seafile", Options: options(word)}, false)
		if got := s.result()["2fa"]; got != "false" {
			t.Errorf("%s is saved as %q", word, got)
		}
		s = begin(t, r, nil, store.Connection{Type: "seafile", Options: options(word)}, true)
		if _, err := s.Result(); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%s: a connection without a second factor has signed in again: %v", word, err)
		}
	}
	// The same for every other provider, and only for switches.
	got := withSwitches("sftp", map[string]string{"use_insecure_cipher": "1", "port": "1", "user": "t", "disable_hashcheck": "F", "unknown": "1"})
	if want := map[string]string{"use_insecure_cipher": "true", "port": "1", "user": "t", "disable_hashcheck": "false", "unknown": "1"}; !maps.Equal(got, want) {
		t.Errorf("sftp: %v", got)
	}
	if got := withSwitches("s3", map[string]string{"use_accept_encoding_gzip": "T", "chunk_size": "1"}); got["use_accept_encoding_gzip"] != "true" || got["chunk_size"] != "1" {
		t.Errorf("s3: %v", got)
	}
}

func TestSetupHasTheLimitOfACall(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, func(l *limits) { l.call = 300 * time.Millisecond })
	s := begin(t, r, cloud, store.Connection{Type: "dropbox"}, false)
	s.must(wire.DraftSignIn)
	time.Sleep(2 * r.limits.call) // nothing may happen
	hold := make(chan struct{})
	defer close(hold)
	cloud.Change(func(b *testcloud.Behaviour) { b.Hold = hold })
	if _, _, err := cloud.Visit(s.now.SignIn.URL); err != nil {
		t.Fatal(err)
	}
	if err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err := s.SignedIn(t.Context())
	wantCode(t, err, wire.CodeRemoteTimeout)
}

// The policy names every provider that asks something, and what its sign-in gives.
func TestEverySignInIsKnown(t *testing.T) {
	neverAsk := []string{"s3", "storj", "tardigrade", "testquestions"} // in the end, and the one of these tests
	for _, ri := range fs.Registry {
		signIn, known := policy.SignInOf(ri.Name)
		if asks := ri.Config != nil && !slices.Contains(neverAsk, ri.Name); asks != known {
			t.Errorf("%s asks something: %v, but the policy says %v", ri.Name, asks, known)
		}
		if known && ri.Options.Get(signIn.Option) == nil {
			t.Errorf("%s has no option %s", ri.Name, signIn.Option)
		}
		if hasPage := ri.Options.Get(config.ConfigAuthURL) != nil; known && signIn.Browser != hasPage {
			t.Errorf("%s has a page to sign in: %v, but the policy says %v", ri.Name, hasPage, signIn.Browser)
		}
	}
}
