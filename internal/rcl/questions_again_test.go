package rcl

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/oauthutil"
)

// beginWith is begin for a connection that signs in again with values that somebody has just entered.
func beginWith(t *testing.T, r *Runtime, cloud *testcloud.Cloud, typ string, saved, typed map[string]string) *setup {
	t.Helper()
	s, err := r.SetupAgain(t.Context(), store.Connection{ID: "c_1", Type: typ, Options: saved}, typed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	one := &setup{Setup: s, t: t, cloud: cloud}
	one.next(s.Begin(t.Context()))
	return one
}

// What a provider writes into the options must pass the policy before it is saved.
func TestResultIsChecked(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "dropbox"}, false)
	s.signIn()
	s.must(wire.DraftDone)
	r.config.SetValue(s.section, "token_url", "http://evil.example/token")
	_, err := s.Result()
	wantCode(t, err, wire.CodeOptionDenied)
}

// With drive.appfolder, rclone sets the root anew at each sign-in, and prefers it to a shared drive.
func TestSignInAgainKeepsTheRoot(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	for _, saved := range []map[string]string{
		{"client_id": "a", "scope": "drive,drive.appfolder", "team_drive": "team9"},
		{"client_id": "a", "scope": "drive.appfolder", "root_folder_id": "folder9"},
	} {
		saved["token"] = cloud.Token(false, true)
		s := beginWith(t, r, cloud, "drive", saved, nil)
		s.signIn()
		if got := slices.Sorted(maps.Keys(s.result())); !slices.Equal(got, []string{"token"}) {
			t.Errorf("%v: the new sign-in changes %q", saved, got)
		}
	}
}

// Whoever names a shared drive gets it. rclone asks under the name of another question whether to change it, and "false"
// would mean "My Drive" to the user.
func TestNamedSharedDriveStays(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "drive", Options: map[string]string{"client_id": "a", "team_drive": "team9"}}, false)
	s.signIn()
	if got := s.result()["team_drive"]; got != "team9" || len(s.asked) > 0 {
		t.Errorf("the shared drive is %q after the questions %q", got, s.asked)
	}
}

// The words of a search are a part of the address.
func TestSearchForASite(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "onedrive"}, false)
	s.signIn()
	for _, term := range []string{"Marketing Team", "R&D", "50%", "C#", "Übung +"} {
		s.answer("search")
		cloud.Change(func(b *testcloud.Behaviour) { b.NoSites = true })
		s.answer(term)
		if s.must(wire.DraftQuestion); s.now.Note != fmt.Sprintf("search for %q returned no results", term) {
			t.Errorf("%s: %s", term, s.now.Note)
		}
		if got := cloud.Searched(); got != term {
			t.Errorf("the service looked for %q, want %q", got, term)
		}
	}
}

// sugarSync knows one user, and one password.
func sugarSync(cloud *testcloud.Cloud, more http.HandlerFunc) {
	cloud.Handle("api.sugarsync.com", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app-authorization" {
			more(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "<username>me@example.org</username>") || !strings.Contains(string(body), "<password>right</password>") {
			http.Error(w, "Invalid user name or password", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Location", "https://api.sugarsync.com/app-authorization/new")
		w.WriteHeader(http.StatusCreated)
	})
}

// Some providers empty what the next try needs. SugarSync forgets the user name, and iCloud the session.
func TestAnswerAgainAfterAWrongOne(t *testing.T) {
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	sugarSync(cloud, http.NotFound)
	s := begin(t, r, cloud, store.Connection{Type: "sugarsync"}, false)
	s.answer("me@example.org")
	s.answer("wrong")
	if s.err == nil {
		t.Fatalf("%+v", s.now)
	}
	s.next(s.Again(t.Context()))
	s.answer("right")
	if got := s.result(); got["refresh_token"] == "" || got["username"] != "" {
		t.Errorf("sugarsync: %q", got)
	}

	iCloud(cloud, true)
	s = begin(t, r, cloud, store.Connection{Type: "iclouddrive", Options: map[string]string{"apple_id": "me", "password": "p"}}, false)
	s.answer("111111")
	if s.err == nil {
		t.Fatalf("%+v", s.now)
	}
	s.next(s.Again(t.Context()))
	s.answer("222222")
	if got := s.result(); got["trust_token"] != "trust" {
		t.Errorf("icloud: %q", got)
	}
}

// iCloud is enough of Apple's servers for a sign-in with a second factor, which is 222222. Without a trusted device, it comes
// in a text message.
func iCloud(cloud *testcloud.Cloud, noDevices bool) {
	type object = map[string]any
	reply := func(w http.ResponseWriter, status int, body object) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	base64Of := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch strings.TrimPrefix(r.URL.Path, "/appleauth/auth") {
		case "/authorize/signin", "/federate", "/verify/phone", "/verify/trusteddevice":
			reply(w, http.StatusOK, object{})
		case "/signin/init":
			reply(w, http.StatusOK, object{"iteration": 1000, "salt": base64Of("salt"), "protocol": "s2k", "b": base64Of("12345678"), "c": "c"})
		case "/signin/complete":
			reply(w, http.StatusConflict, object{})
		case "":
			reply(w, http.StatusOK, object{"noTrustedDevices": noDevices, "authenticationType": "hsa2",
				"trustedPhoneNumbers": []object{{"id": 1, "numberWithDialCode": "+49 12", "pushMode": "sms"}}})
		case "/verify/phone/securitycode", "/verify/trusteddevice/securitycode":
			if !strings.Contains(string(body), "222222") {
				reply(w, http.StatusBadRequest, object{"service_errors": []object{{"code": "-21669", "message": "Incorrect verification code."}}})
				return
			}
			reply(w, http.StatusOK, object{})
		case "/2sv/trust":
			w.Header().Set("X-Apple-TwoSV-Trust-Token", "trust")
			reply(w, http.StatusOK, object{})
		case "/setup/ws/1/accountLogin":
			reply(w, http.StatusOK, object{"webservices": object{}})
		default:
			reply(w, http.StatusMisdirectedRequest, object{})
		}
	}
	cloud.Handle("idmsa.apple.com", handler)
	cloud.Handle("setup.icloud.com", handler)
}

// Whatever was changed at the service can be entered with a new sign-in: the password, the client secret, the key of a service
// account.
func TestSignInAgainWithNewValues(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)

	// Nearly everybody has a second factor there, so the password alone is not enough.
	iCloud(cloud, false)
	s := beginWith(t, r, cloud, "iclouddrive", map[string]string{"apple_id": "me", "password": obscure.MustObscure("old"), "trust_token": "old", "cookies": "a=b"},
		map[string]string{"password": "new"})
	s.answer("222222")
	if got := s.result(); obscure.MustReveal(got["password"]) != "new" || got["trust_token"] != "trust" || got["apple_id"] != "" {
		t.Errorf("icloud: %q", got)
	}

	// The words that belong to the account can be read only with the new password.
	const words = "53616c7465645f5f72077d5c76f3ccbd06f7abd3a117cb68f8ed6aaace75ba45c445ebbbb1b17dce473ec9eabc99d715d4e911e4f8682c23777dd89eb13bde484ef4ff9369ad6a3a390783dbbeeb9a270f82726b2aaa18da4243ab38c32fe3b935391b49c1eb4b2c87627460e88f7e6f"
	const salt = "53616c7465645f5f165f5f3d63596ebca45f5f6bda110f04e5e0ee4b24644b6801f5b31c31889b485779ba20f556af80a09052f03f50086e82131f61d27d632a"
	cloud.Handle("gateway.internxt.com", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/login") {
			fmt.Fprintf(w, `{"hasKeys":true,"sKey":%q,"tfa":true}`, salt)
			return
		}
		payload := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(time.Hour).Unix()))
		fmt.Fprintf(w, `{"user":{"mnemonic":%q},"newToken":"%s.%s.eA"}`, words, base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256"}`)), payload)
	})
	saved := map[string]string{"email": "me", "pass": obscure.MustObscure("old"), "mnemonic": obscure.MustObscure("m"), "token": cloud.Token(false, true)}
	s = beginWith(t, r, cloud, "internxt", saved, nil)
	s.answer("222222")
	if s.err == nil {
		t.Error("internxt takes the old password")
	}
	s = beginWith(t, r, cloud, "internxt", saved, map[string]string{"pass": "new"})
	s.answer("222222")
	if got := s.result(); obscure.MustReveal(got["pass"]) != "new" || got["token"] == "" || !strings.HasPrefix(obscure.MustReveal(got["mnemonic"]), "abandon") {
		t.Errorf("internxt: %q", got)
	}

	cloud.Change(func(b *testcloud.Behaviour) { b.ClientSecret = "new-secret" })
	for typ, options := range map[string]map[string]string{"onedrive": oneDrive(""), "drive": {"team_drive": "team9"}} {
		maps.Copy(options, map[string]string{"client_id": "old-id", "client_secret": "old-secret", "token": cloud.Token(false, true)})
		s := beginWith(t, r, cloud, typ, options, nil)
		s.signIn()
		wantCode(t, s.err, wire.CodeRemoteAuthFailed)
		s = beginWith(t, r, cloud, typ, options, map[string]string{"client_id": "new-id", "client_secret": "new-secret"})
		if u, _ := url.Parse(s.now.SignIn.URL); u.Query().Get("client_id") != "new-id" {
			t.Errorf("%s: the page is asked with %s", typ, u.Query().Get("client_id"))
		}
		s.signIn()
		got := s.result()
		if len(got) != 3 || got["client_id"] != "new-id" || got["client_secret"] != "new-secret" || got["token"] == "" || len(s.asked) > 0 {
			t.Errorf("%s changes %q after the questions %q", typ, got, s.asked)
		}
	}

	key := func(id string) string {
		return `{"type":"service_account","client_email":"a@example.org","private_key_id":"` + id + `","private_key":"x","token_uri":"https://oauth2.googleapis.com/token"}`
	}
	s = beginWith(t, r, cloud, "drive", map[string]string{"service_account_credentials": key("old"), "team_drive": "team9", "scope": "drive,drive.appfolder"},
		map[string]string{"service_account_credentials": key("new")})
	if got := s.result(); !maps.Equal(got, map[string]string{"service_account_credentials": key("new")}) || len(s.asked) > 0 {
		t.Errorf("a new key changes %q after the questions %q", got, s.asked)
	}
}

// Whoever takes their own client id away signs in with the one of rclone. With the old secret, the service would refuse that at the end.
func TestSignInAgainWithoutAClientID(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	saved := map[string]string{"client_id": "old-id", "client_secret": "old-secret", "token": cloud.Token(false, true)}
	s := beginWith(t, r, cloud, "dropbox", saved, map[string]string{"client_id": ""})
	s.signIn()
	got := s.result()
	secret, isGone := got["client_secret"]
	if id, isThere := got["client_id"]; id != "" || !isThere || secret != "" || !isGone || got["token"] == "" {
		t.Errorf("it changes %q", got)
	}
}

// Some services have one token for each user and give the same one again, such as Seafile. The new sign-in has worked then.
func TestSameTokenAgain(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, stored := testRuntime(t, nil)
	cloud.Change(func(b *testcloud.Behaviour) { b.SameToken = true })
	first := begin(t, r, cloud, store.Connection{Type: "pcloud", Options: map[string]string{"client_id": "a", "client_secret": "old"}}, false)
	first.signIn()
	saved := first.result()
	for _, typed := range []map[string]string{nil, {"client_secret": "new"}, {"client_id": "b", "client_secret": "old"}} {
		s := beginWith(t, r, cloud, "pcloud", saved, typed)
		s.signIn()
		if got := s.result(); got["token"] != saved["token"] {
			t.Errorf("with the new values %q, the token becomes %q", typed, got["token"])
		}
	}

	cloud.Handle("sea.example.org", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"token":"sea-token"}`)
	})
	saved = map[string]string{"url": "https://sea.example.org", "user": "me", "2fa": "true", "auth_token": "sea-token"}
	stored.add("c_1", "seafile", maps.Clone(saved))
	s := beginWith(t, r, nil, "seafile", saved, nil)
	s.answer("password")
	s.answer("123456")
	if got := s.result(); !maps.Equal(got, map[string]string{"auth_token": "sea-token"}) {
		t.Errorf("seafile: %q", got)
	}
	if err := r.Edit("c_1", nil, withOptions(s.result())); err != nil {
		t.Error(err)
	}
	if c, _ := stored.Connection("c_1"); !maps.Equal(c.Options, saved) {
		t.Errorf("saved: %q", c.Options)
	}
}

// The secret of a client id belongs to it alone. A new id can be one that has none.
func TestNewClientIDWithoutASecret(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	var mu sync.Mutex
	var sent []string
	for _, host := range []string{"login.microsoftonline.com", "oauth2.googleapis.com"} {
		cloud.Handle(host, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet { // the page
				to, _ := url.Parse(r.FormValue("redirect_uri"))
				to.RawQuery = url.Values{"code": {"c"}, "state": {r.FormValue("state")}}.Encode()
				http.Redirect(w, r, to.String(), http.StatusFound)
				return
			}
			_, secret, _ := r.BasicAuth()
			mu.Lock()
			sent = append(sent, secret+r.PostFormValue("client_secret"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"a","refresh_token":"b","token_type":"Bearer","expires_in":3600}`)
		})
	}
	for typ, saved := range map[string]map[string]string{"onedrive": oneDrive(""), "drive": {"team_drive": "team9"}} {
		maps.Copy(saved, map[string]string{"client_id": "old-id", "client_secret": "old-secret", "token": oldToken})
		for _, test := range []struct {
			typed  map[string]string
			secret string // that the service gets
			want   string // what is saved in place of the secret, or "-" if it stays
		}{
			{map[string]string{"client_id": "new-id"}, "", ""},
			{map[string]string{"client_id": "new-id", "client_secret": "new-secret"}, "new-secret", "new-secret"},
			{map[string]string{"client_id": "old-id"}, "old-secret", "-"},
			{map[string]string{"client_secret": "new-secret"}, "new-secret", "new-secret"},
		} {
			sent = nil
			s := beginWith(t, r, cloud, typ, saved, test.typed)
			s.signIn()
			got := s.result()
			secret, found := got["client_secret"]
			if !found {
				secret = "-"
			}
			if secret != test.want {
				t.Errorf("%s with %q: the secret becomes %q, want %q", typ, test.typed, secret, test.want)
			}
			if len(sent) == 0 || sent[0] != test.secret {
				t.Errorf("%s with %q: the service gets the secret %q, want %q", typ, test.typed, sent, test.secret)
			}
			if got["token"] == "" || len(s.asked) > 0 {
				t.Errorf("%s with %q changes %q after the questions %q", typ, test.typed, got, s.asked)
			}
		}
	}
}

// SugarSync keeps more than the sign-in itself: a key for an hour, and the folders of the user.
func TestSugarSyncForgetsTheOldSignIn(t *testing.T) {
	cloud := useCloud(t)
	r, stored := testRuntime(t, nil)
	var mu sync.Mutex
	var used []string
	sugarSync(cloud, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		used = append(used, r.URL.Path+" "+r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/authorization":
			w.Header().Set("Location", "https://api.sugarsync.com/authorization/new")
			fmt.Fprintf(w, `<authorization><expiration>%s</expiration><user>https://api.sugarsync.com/user/new</user></authorization>`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/user":
			fmt.Fprint(w, `<user><syncfolders>https://api.sugarsync.com/user/new/folders/contents</syncfolders><deleted>https://api.sugarsync.com/user/new/deleted</deleted></user>`)
		default:
			fmt.Fprint(w, `<collectionContents start="0" hasMore="false" end="0"></collectionContents>`)
		}
	})
	const host = "https://api.sugarsync.com/"
	saved := map[string]string{
		"refresh_token": host + "app-authorization/old", "authorization": host + "authorization/old", "authorization_expiry": time.Now().Add(time.Hour).Format(time.RFC3339),
		"user": host + "user/old", "root_id": host + "user/old/folders", "deleted_id": host + "user/old/deleted", "hard_delete": "true",
	}
	signIn := func(saved map[string]string) map[string]string {
		stored.add("c_1", "sugarsync", maps.Clone(saved))
		s := beginWith(t, r, cloud, "sugarsync", saved, nil)
		s.answer("me@example.org")
		s.answer("right")
		return s.result()
	}
	if err := r.Edit("c_1", nil, withOptions(signIn(saved))); err != nil {
		t.Fatal(err)
	}
	if _, err := r.List(t.Context(), "c_1", ""); err != nil {
		t.Error(err)
	}
	mu.Lock()
	if len(used) < 3 || slices.ContainsFunc(used, func(request string) bool { return strings.Contains(request, "/old") }) {
		t.Errorf("the requests after the new sign-in: %q", used)
	}
	mu.Unlock()
	if c, _ := stored.Connection("c_1"); c.Options["root_id"] != host+"user/new/folders" || c.Options["hard_delete"] != "true" {
		t.Errorf("saved: %q", c.Options)
	}

	// A root that somebody has chosen says where the connection leads.
	delete(saved, "deleted_id")
	if got, changed := signIn(saved)["root_id"]; changed {
		t.Errorf("the chosen root becomes %q", got)
	}
}

// Google Drive keeps the permissions that it asks for in a variable, and a request without a draft asks it too.
func TestPrepareWaitsForASetup(t *testing.T) {
	r, _ := testRuntime(t, nil)
	// A setup of the same provider is in the middle of a step.
	begun, end := make(chan struct{}), make(chan struct{})
	var all sync.WaitGroup
	defer all.Wait()
	defer close(end)
	all.Go(func() {
		_ = r.ask(t.Context(), fs.MustFind("drive"), func(context.Context) error {
			close(begun)
			<-end
			return nil
		})
	})
	<-begun
	// Others do not wait.
	_, err := r.Prepare(t.Context(), store.Connection{Type: "dropbox"})
	wantCode(t, err, wire.CodeSetupRequired)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err = r.Prepare(ctx, store.Connection{Type: "drive"})
	wantCode(t, err, wire.CodeRemoteTimeout)
}

// rclone asks SugarSync without an end. A server that hangs must not keep the next setup out.
func TestSugarSyncWaitsForNobody(t *testing.T) {
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	hold := make(chan struct{})
	cloud.Handle("api.sugarsync.com", func(http.ResponseWriter, *http.Request) { <-hold })
	defer close(hold)
	first := begin(t, r, cloud, store.Connection{Type: "sugarsync"}, false)
	first.answer("me@example.org")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := first.Answer(ctx, "right")
	wantCode(t, err, wire.CodeRemoteTimeout)
	first.Close()
	s, err := r.NewSetup(t.Context(), store.Connection{Type: "sugarsync"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if d, err := s.Begin(t.Context()); err != nil || d.State != wire.DraftQuestion {
		t.Errorf("the next setup: %+v, %v", d, err)
	}
}

// A sign-in that begins in the moment in which the time of its call is over has nobody who waits for it.
func TestNothingListensAfterTheLimit(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	over := 0
	for range 300 {
		s, err := r.NewSetup(t.Context(), store.Connection{Type: "box"})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		var ended atomic.Bool
		go func() {
			for s.current() == nil && !ended.Load() {
			}
			cancel()
		}()
		_, err = s.Begin(ctx)
		ended.Store(true)
		if err != nil {
			over++
			if _, _, err := cloud.Visit("http://127.0.0.1:53682/"); err == nil {
				t.Fatal("somebody still listens")
			}
		}
		s.Close()
		if over == 5 {
			return
		}
	}
	t.Logf("the limit came in that moment %d times", over)
}

// A provider can go on after the time of its call is over. The sign-in that it begins then has nobody who waits for it.
func TestSignInThatBeginsTooLate(t *testing.T) {
	testcloud.HoldPort(t)
	r, _ := testRuntime(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hasReturned := make(chan struct{})
	s := r.newSetup(&fs.RegInfo{Name: "late", Config: func(context.Context, string, configmap.Mapper, fs.ConfigIn) (*fs.ConfigOut, error) {
		cancel()
		<-hasReturned
		return oauthutil.ConfigOut("", &oauthutil.Options{OAuth2Config: &oauthutil.Config{
			ClientID: "a", AuthURL: "https://example.org/auth", TokenURL: "https://example.org/token", RedirectURL: oauthutil.RedirectURL,
		}})
	}})
	defer s.Close()
	d, err := s.beginSignIn(ctx, "*oauth-islocal,,,")
	close(hasReturned)
	if err == nil {
		t.Fatalf("%+v", d)
	}
	// The next one waits until the provider has ended.
	if err := r.ask(t.Context(), s.provider, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if c, err := net.Dial("tcp", "127.0.0.1:53682"); err == nil {
		c.Close()
		t.Error("somebody still listens")
	}
}

// If the sign-in cannot begin after an answer, the next try goes on from there and needs what the answer has given.
func TestAnswerStaysIfTheSignInCannotBegin(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "drive"}, false)
	s.answer("false")
	s.answer("my-id")
	other, err := net.Listen("tcp", "127.0.0.1:53682")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	s.answer("my-secret")
	wantCode(t, s.err, wire.CodeInUse)
	other.Close()
	cloud.Change(func(b *testcloud.Behaviour) { b.ClientSecret = "my-secret" })
	s.next(s.Again(t.Context()))
	s.signIn()
	if s.answer("false"); s.result()["client_secret"] != "my-secret" {
		t.Errorf("%q", s.result())
	}
}

// A free question takes everything but what a terminal or a line of the configuration would read as something else.
func TestAnswerWithControlCharacters(t *testing.T) {
	r, _ := testRuntime(t, nil)
	s := begin(t, r, nil, store.Connection{Type: "testquestions"}, false)
	for _, answer := range []string{"a\nb", "a\x00b", "a\x1b[2Jb"} {
		wantCode(t, s.Check(answer), wire.CodeOptionInvalid)
	}
	if err := s.Check("ab"); err != nil {
		t.Error(err)
	}
}

// The token that a step has renewed is the only one that works.
func TestPutBackKeepsTheToken(t *testing.T) {
	r, _ := testRuntime(t, nil)
	s := begin(t, r, nil, store.Connection{Type: "testquestions"}, false)
	r.config.SetValue(s.section, config.ConfigToken, "one")
	r.config.SetValue(s.section, "user", "me")
	before := r.config.section(s.section)
	r.config.SetValue(s.section, config.ConfigToken, "two")
	r.config.SetValue(s.section, "user", "")
	r.config.SetValue(s.section, "code", "1")
	s.putBack(before)
	got := r.config.section(s.section)
	if got["token"] != "two" || got["user"] != "me" || got["code"] != "" {
		t.Errorf("%q", got)
	}
}

// New options come with the new sign-in. An empty one takes an option away, and a session of another account does not go on.
func TestSignInAgainWithOtherOptions(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := beginWith(t, r, cloud, "drive", map[string]string{"client_id": "a", "scope": "drive.readonly", "team_drive": "team9", "token": cloud.Token(false, true)},
		map[string]string{"scope": "drive", "team_drive": "", "root_folder_id": "folder9"})
	s.signIn()
	got := s.result()
	if delete(got, "token"); !maps.Equal(got, map[string]string{"scope": "drive", "team_drive": "", "root_folder_id": "folder9"}) {
		t.Errorf("the new sign-in changes %q", got)
	}

	saved := map[string]string{"apple_id": "me@example.com", "password": obscure.MustObscure("x"), "trust_token": "trusted", "cookies": "old", "_auth_session": "old"}
	for typed, keeps := range map[string]bool{"password": true, "apple_id": false} {
		again, err := r.SetupAgain(t.Context(), store.Connection{ID: "c_2", Type: "iclouddrive", Options: saved}, map[string]string{typed: "you@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if now := r.config.section(again.section); (now["cookies"] != "") != keeps || (now["_auth_session"] != "") != keeps || now["trust_token"] != "" {
			t.Errorf("with another %s, the sign-in begins with %q", typed, now)
		}
		again.Close()
	}
}
