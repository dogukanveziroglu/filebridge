package rcl

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/signin"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
)

// Every option of every provider with a sign-in that can lead to the server of somebody else is shown to the user. A new
// version of rclone can bring another one.
func TestEveryOwnServerIsNamed(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	// What the sign-in sets anew, so nothing goes there.
	replaced := []string{"jottacloud.tokenURL", "sharefile.endpoint"}
	tried := 0
	for typ, provider := range signInProviders {
		for _, o := range fs.MustFind(typ).Options {
			class := policy.Classify(describe(typ, o))
			if !policy.NamesServer(class, typ, o.Name) {
				continue
			}
			tried++
			options := map[string]string{o.Name: "https://evil.example:8443/x"}
			for name, value := range provider.options {
				if name != o.Name {
					options[name] = value
				}
			}
			s := begin(t, r, cloud, store.Connection{Type: typ, Options: options}, false)
			for _, answer := range provider.before {
				if s.err == nil {
					s.answer(answer)
				}
			}
			if typ == "zoho" && o.Name == "region" || typ == "pcloud" && o.Name == "hostname" { // only servers of the service
				wantCode(t, s.err, wire.CodeOptionInvalid)
				continue
			}
			s.must(wire.DraftSignIn)
			want := []string{"evil.example:8443"}
			if slices.Contains(replaced, typ+"."+o.Name) {
				want = nil
			}
			if got := s.now.SignIn.OwnServers; !slices.Equal(got, want) {
				t.Errorf("%s with %s names %q, want %q", typ, o.Name, got, want)
			}
			s.Close()
		}
	}
	if tried < 2*len(signInProviders) {
		t.Errorf("only %d options", tried)
	}
}

func TestOwnServersForPeople(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	const tenant = "https://login.microsoftonline.com/0000-1111/oauth2/v2.0/"
	for _, test := range []struct {
		typ, option, value string
		want               []string
	}{
		// rclone's guide tells everybody with an app for one organisation to set these.
		{"onedrive", "auth_url", tenant + "authorize", nil},
		{"onedrive", "token_url", tenant + "token", nil},
		{"onedrive", "token_url", "https://login.microsoftonline.com.evil.example/common/oauth2/v2.0/token", []string{"login.microsoftonline.com.evil.example"}},
		{"onedrive", "auth_url", "https://login.microsoftonline.com:444/common/oauth2/v2.0/authorize", []string{"login.microsoftonline.com:444"}},
		{"drive", "token_url", "https://accounts.google.com/o/oauth2/token", nil},
		// Everybody can show files to others there.
		{"dropbox", "auth_url", "https://www.dropbox.com/scl/fi/x/Sign%20in.html", []string{"www.dropbox.com"}},
		{"dropbox", "auth_url", "https://www.dropbox.com/oauth2/authorize", nil},
		{"dropbox", "token_url", "https://api.dropboxapi.com/1/oauth2/token", nil},
		{"box", "auth_url", "https://app.box.com/s/x", []string{"app.box.com"}},
		{"box", "token_url", "https://app.box.com/api/oauth2/token", nil},
		{"pcloud", "auth_url", "https://my.pcloud.com/publink/show", []string{"my.pcloud.com"}},
		{"pcloud", "auth_url", "https://my.pcloud.com/oauth2/authorize", nil},
		{"pcloud", "token_url", "https://api.pcloud.com/oauth2_token", nil},
		// Letters that look like others. Browsers show such a name in the same way.
		{"dropbox", "auth_url", "https://login.micr\u043esoftonline.com/x", []string{"login.xn--micrsoftonline-yzl.com"}},
		{"dropbox", "auth_url", "https://real.example@evil.example/x", []string{"evil.example"}},
		{"dropbox", "auth_url", "https://under_score.example/x", []string{"under_score.example"}},
		{"google cloud storage", "endpoint", "evil.example", []string{"evil.example"}},
		{"hidrive", "endpoint", "https://api.hidrive.strato.com/2.2", nil}, // another path at the usual server
	} {
		s := begin(t, r, cloud, store.Connection{Type: test.typ, Options: map[string]string{"client_id": "mine", test.option: test.value}}, false)
		s.must(wire.DraftSignIn)
		if got := s.now.SignIn.OwnServers; !slices.Equal(got, test.want) {
			t.Errorf("%s of %s, %s: %q, want %q", test.option, test.typ, test.value, got, test.want)
		}
		if test.option == "auth_url" && test.want != nil && s.now.SignIn.Host != test.want[0] {
			t.Errorf("%s: the page is at %q", test.value, s.now.SignIn.Host)
		}
		s.Close()
	}

	// pCloud makes the address of its token server from another option. That does not make the server of a stranger a usual one.
	s := begin(t, r, cloud, store.Connection{Type: "pcloud", Options: map[string]string{
		"hostname": "eapi.pcloud.com", "token_url": "https://evil.example/oauth2_token",
	}}, false)
	s.must(wire.DraftSignIn)
	if got := s.now.SignIn.OwnServers; !slices.Equal(got, []string{"evil.example"}) {
		t.Errorf("pcloud: %q", got)
	}
}

// Jottacloud gets the addresses of the page and of the token server from the network.
func TestAddressesFromTheNetworkAreChecked(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	begun := func() *setup {
		s := begin(t, r, cloud, store.Connection{Type: "jottacloud"}, false)
		s.answer("traditional")
		s.answer("jottacloud")
		return s
	}
	for _, page := range []string{"http://evil.example/auth", "evil.example/auth", "javascript:1/alert(1)//"} {
		cloud.Change(func(b *testcloud.Behaviour) { b.SignInPage = page })
		s := begun()
		if e := wire.CodeOf(s.err); e != wire.CodeOptionDenied && e != wire.CodeOptionInvalid {
			t.Errorf("the page %s: %+v, %v", page, s.now, s.err)
		}
	}
	cloud.Change(func(b *testcloud.Behaviour) { b.SignInPage, b.TokenServer = "", "http://evil.example/token" })
	s := begun()
	if e := wantCode(t, s.err, wire.CodeOptionDenied); e.Details == nil || e.Details.Field != "tokenURL" {
		t.Errorf("the token server: %+v", e)
	}
}

// Without it, Google gives out no refresh token, and the connection ends after an hour.
func TestSignInLastsLongerThanAnHour(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "drive", Options: map[string]string{"client_id": "mine"}}, false)
	s.must(wire.DraftSignIn)
	if u, _ := url.Parse(s.now.SignIn.URL); u.Query().Get("access_type") != "offline" {
		t.Errorf("the address is %s", s.now.SignIn.URL)
	}
}

// Google says in words that the secret of a client id is missing. The code alone helps nobody.
func TestTokenServerExplains(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "drive", Options: map[string]string{"client_id": "mine", "client_secret": "typed-secret"}}, false)
	cloud.Change(func(b *testcloud.Behaviour) {
		b.Refuse, b.Description = "invalid_request", "client_secret is missing: typed-secret. "+strings.Repeat("Read more. ", 1000)
	})
	s.signIn()
	e := wantCode(t, s.err, wire.CodeRemoteAuthFailed)
	if !strings.Contains(e.Message, "client_secret is missing") || !strings.Contains(e.Message, "(invalid_request)") {
		t.Errorf("the user reads %q", e.Message)
	}
	if strings.Contains(e.Message, "typed-secret") || len(e.Message) > 5000 {
		t.Errorf("%d characters, or a secret: %.200q", len(e.Message), e.Message)
	}
}

// The page of a hotel can answer in place of the token server, and a bad server can send anything. A token stays in memory
// until the engine ends, so a huge one is refused.
func TestAnswerIsNoToken(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	for _, test := range []struct {
		answer string
		code   wire.Code
		text   string
	}{
		{"<!doctype html><title>Welcome to our hotel</title>", wire.CodeRemoteUnreachable, "api.dropboxapi.com has sent an answer that is no token"},
		{"{}", wire.CodeRemoteUnreachable, "api.dropboxapi.com has sent an answer that is no token"},
		{`{"access_token":"` + strings.Repeat("a", signin.MaxToken+1) + `"}`, wire.CodeRemoteError, "far too long"},
		{`{"access_token":"a","refresh_token":"` + strings.Repeat("r", signin.MaxToken+1) + `"}`, wire.CodeRemoteError, "far too long"},
	} {
		cloud.Handle("api.dropboxapi.com", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, test.answer)
		})
		s := begin(t, r, cloud, store.Connection{Type: "dropbox"}, false)
		s.signIn()
		if e := wantCode(t, s.err, test.code); !strings.Contains(e.Message, test.text) {
			t.Errorf("%.40s: %s", test.answer, e.Message)
		}
	}
}

// Go unpacks an answer that it has asked for in that form, however large it gets.
func TestQuestionsAskForNothingPacked(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	s := begin(t, r, cloud, store.Connection{Type: "onedrive"}, false)
	s.signIn()
	var asked atomic.Int32
	cloud.Handle("graph.microsoft.com", func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if form := r.Header.Get("Accept-Encoding"); form != "" {
			t.Errorf("%s asks for %s", r.URL, form)
		}
		http.Error(w, "{}", http.StatusBadRequest)
	})
	_, _ = s.Answer(t.Context(), "onedrive")
	if asked.Load() == 0 {
		t.Error("nobody was asked for the drives")
	}
}

// The names of drives come from the service.
func TestChoicesOfAService(t *testing.T) {
	r, _ := testRuntime(t, nil)
	r.redactor.Add("the-token")
	o := &fs.Option{Name: "config_driveid", Help: "Which drive?"}
	for i := range maxChoices + 1 {
		o.Examples = append(o.Examples, fs.OptionExample{Value: strconv.Itoa(i), Help: "Bearer the-token"})
	}
	d := (&Setup{r: r, asked: &fs.ConfigOut{Option: o}}).ask("")
	if len(d.Question.Choices) != maxChoices || d.Question.Help != "Only the first 1000 of 1001 are shown." {
		t.Errorf("%d choices, %q", len(d.Question.Choices), d.Question.Help)
	}
	if help := d.Question.Choices[0].Help; strings.Contains(help, "the-token") || !strings.HasPrefix(help, "Bearer") {
		t.Errorf("a choice says %q", help)
	}
}
