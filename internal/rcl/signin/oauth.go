package signin

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/fshttp"
	"github.com/rclone/rclone/lib/oauthutil"
	"golang.org/x/net/idna"
	"golang.org/x/oauth2"
)

// Question is the name of the question of rclone whose place a sign-in takes.
const Question = "config_is_local"

// provesItself are the providers besides those of rclone that get a proof (PKCE) that the one who brings the code is the one
// who has asked for it. By the standard, a service that does not know it leaves it alone, but only a real sign-in shows that.
var provesItself = []string{"drive", "google photos", "google cloud storage", "onedrive", "dropbox"}

// Remote is a connection of rclone that is being set up.
type Remote struct {
	Name     string
	Provider *fs.RegInfo
	Options  configmap.Mapper
	// Learn gets every secret before it is used.
	Learn func(secrets ...string)
}

// SignIn is one sign-in that waits for the browser.
type SignIn struct {
	// URL is the page of the service, and Host its server.
	URL, Host string
	// ReturnsTo is how the last address begins.
	ReturnsTo string
	// OwnServers are the servers that get the sign-in, or what it gives, because the options of the connection name them.
	OwnServers []string

	remote   Remote
	next     string // the state of rclone to go on with
	config   *oauthutil.Config
	options  *oauthutil.Options
	verifier string // of PKCE
	state    string
	answers  <-chan url.Values
	answer   url.Values
	answered atomic.Bool // Wait has the answer
	done     func()
	callback *Callback
}

// Begin makes the address of the sign-in page and begins to wait. state is the one of Question. The caller must call Close,
// and must not call Begin or Finish for two sign-ins of one provider at the same time: some providers keep their settings in
// variables of their package.
func (c *Callback) Begin(ctx context.Context, remote Remote, state string) (*SignIn, error) {
	s := &SignIn{remote: remote, callback: c}
	if err := s.recall(ctx, state); err != nil {
		return nil, err
	}
	s.OwnServers = ownServers(remote, s.options.OAuth2Config)
	if s.config.RedirectURL == oauthutil.TitleBarRedirectURL { // the services have switched that way off
		s.config.RedirectURL = oauthutil.RedirectURL
	}
	if s.ReturnsTo = s.config.RedirectURL; s.ReturnsTo == oauthutil.RedirectPublicSecureURL {
		s.ReturnsTo = oauthutil.RedirectURL // a server of rclone sends the browser on
	}

	s.state = rand.Text()
	options := slices.Clone(s.options.OAuth2Opts)
	if !s.options.NoOffline {
		options = append(options, oauth2.AccessTypeOffline)
	}
	if s.config.UsePKCE || slices.Contains(provesItself, remote.Provider.Name) {
		s.verifier = oauth2.GenerateVerifier()
		options = append(options, oauth2.S256ChallengeOption(s.verifier))
	}
	remote.Learn(s.state, s.verifier)
	s.URL = s.config.MakeOauth2Config().AuthCodeURL(s.state, options...)
	// Some services tell rclone only now where their page is.
	if err := policy.CheckSignInServer(config.ConfigAuthURL, s.URL); err != nil {
		return nil, err
	}
	s.Host = hostOf(s.URL)
	var err error
	s.answers, s.done, err = c.expect(s.state)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// harmless are options that name a server and that nobody has to know, by provider.
var harmless = map[string]string{
	// The sign-in sets these anew, whatever they are.
	"jottacloud": "tokenURL",
	"pcloud":     "hostname",
	"sharefile":  "endpoint",
	// policy.CheckTransport takes only the regions that Zoho has.
	"zoho": "region",
}

// ownServers returns the servers besides the usual ones that the options name. Each of them gets the password, the code, the
// token or the files. In settings of somebody else, that can be a server of his. usual is what the provider uses for the
// sign-in by itself.
func ownServers(remote Remote, usual *oauthutil.Config) []string {
	var servers []string
	pages := []string{usual.AuthURL, usual.TokenURL}
	if remote.Provider.Name == "pcloud" { // rclone makes the second one from an option, which can name any server
		pages = []string{usual.AuthURL, "https://api.pcloud.com", "https://eapi.pcloud.com"}
	}
	for _, o := range remote.Provider.Options {
		value, _ := remote.Options.Get(o.Name)
		class := policy.Classify(policy.Option{Provider: remote.Provider.Name, Name: o.Name})
		if value == "" || harmless[remote.Provider.Name] == o.Name || !policy.NamesServer(class, remote.Provider.Name, o.Name) {
			continue
		}
		if (o.Name == config.ConfigAuthURL || o.Name == config.ConfigTokenURL) && isUsual(value, pages) {
			continue
		}
		if host := hostOf(value); host != hostOf(fmt.Sprint(o.Default)) && !slices.Contains(servers, host) {
			servers = append(servers, host)
		}
	}
	return servers
}

// showFiles are the servers of a sign-in on which everybody can show files to others. A page there can be the one of a stranger.
var showFiles = []string{"app.box.com", "my.pcloud.com", "www.dropbox.com"}

// isUsual reports whether an address of a sign-in is on a server that the provider uses for that by itself. The path can be
// another one: at Microsoft, an app for one organisation has it in there. An address that has values in it already is not
// usual. They can name the program and the server of somebody else, and a service can take the first of two values.
func isUsual(address string, usual []string) bool {
	host := hostOf(address)
	return slices.Contains(usual, address) || !strings.ContainsAny(address, "?#") && !slices.Contains(showFiles, host) &&
		slices.ContainsFunc(usual, func(u string) bool { return hostOf(u) == host })
}

// hostOf returns the server in an address, for people. Letters of other alphabets can look like those of a real service, so a
// name with one has the form in which computers ask for it.
func hostOf(address string) string {
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	host, err := idna.Lookup.ToASCII(u.Hostname())
	if err != nil { // such as a name with a _ in it, or an address of IPv6
		host = strings.Trim(strconv.QuoteToASCII(u.Hostname()), `"`)
	}
	if port := u.Port(); port != "" {
		return net.JoinHostPort(host, port)
	}
	return host
}

// recall asks the provider for its settings of the sign-in. rclone has put into the state where the provider has asked for
// it, and where it goes on.
func (s *SignIn) recall(ctx context.Context, state string) error {
	rest, first := fs.StatePop(state)
	if first != "*oauth-islocal" {
		return errors.New("this version of rclone signs in in another way")
	}
	rest, s.next = fs.StatePop(rest)
	rest, from := fs.StatePop(rest)
	_, result := fs.StatePop(rest)

	ask := s.remote.Provider.Config
	// Google Drive and others choose the permissions in their first state, and another sign-in can have been there since.
	if from != "" {
		if _, err := ask(ctx, s.remote.Name, s.remote.Options, fs.ConfigIn{}); err != nil {
			return err
		}
	}
	out, err := ask(ctx, s.remote.Name, s.remote.Options, fs.ConfigIn{State: from, Result: result})
	if err != nil {
		return err
	}
	if out == nil {
		return errors.New("the provider has no sign-in")
	}
	options, ok := out.OAuth.(*oauthutil.Options)
	if !ok || options.OAuth2Config == nil {
		return errors.New("the provider has no sign-in")
	}
	s.options = options
	s.config, _ = oauthutil.OverrideCredentials(s.remote.Name, s.remote.Options, options.OAuth2Config)
	return nil
}

// Paste takes the address at which a browser on another computer has ended.
func (s *SignIn) Paste(address string) error {
	refuse := func(text string) error {
		return wire.Errorf(wire.CodeBadRequest, "%s", text).WithField("address")
	}
	q, ok := answerIn(address)
	switch {
	case !ok:
		return refuse("this is not the last address of the sign-in; it begins with " + s.ReturnsTo + "?")
	case q.Get("code") == "" && q.Get("error") == "":
		if q.Get("state") == s.state {
			return refuse("this is the address of the sign-in page; sign in there first, and copy the address at the end")
		}
		return refuse("this is not the last address of the sign-in; it begins with " + s.ReturnsTo + "?")
	case q.Get("state") != s.state:
		return refuse("this address belongs to another sign-in; open the new sign-in page, and copy the address at the end")
	}
	s.remote.Learn(q.Get("code"))
	// The browser can have been faster.
	if waits, _ := s.callback.deliver(q); !waits && !s.answered.Load() {
		return refuse("nobody waits for this address any more; begin the sign-in again")
	}
	return nil
}

// Wait returns when the service has answered.
func (s *SignIn) Wait(ctx context.Context) error {
	select {
	case s.answer = <-s.answers:
		s.answered.Store(true)
		s.done()
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Finish turns the answer into a token, which it writes into the options, and returns the state of rclone to go on with. It is
// "" if the provider has no more questions.
func (s *SignIn) Finish(ctx context.Context) (next string, err error) {
	code := s.answer.Get("code")
	s.remote.Learn(code)
	if code == "" {
		reason := s.answer.Get("error")
		text := reason
		if says := s.answer.Get("error_description"); says != "" {
			text = says + " (" + reason + ")"
		}
		switch {
		case IsBusy(reason):
			return "", wire.Errorf(wire.CodeRemoteUnreachable, "the service has no time at the moment; try again: %s", text)
		case RefusesClient(reason):
			return "", wire.Errorf(wire.CodeRemoteAuthFailed, "%s: %s", refusedClient, text).WithField(config.ConfigClientID)
		}
		return "", wire.Errorf(wire.CodeRemoteAuthFailed, "the service did not let you in: %s", text)
	}
	if s.options.CheckAuth != nil {
		// It can also change the server that gives out the token.
		if err := s.options.CheckAuth(s.config, &oauthutil.AuthResult{OK: true, Code: code, Form: s.answer}); err != nil {
			return "", err
		}
	}
	if err := policy.CheckSignInServer(config.ConfigTokenURL, s.config.TokenURL); err != nil {
		return "", err
	}
	var options []oauth2.AuthCodeOption
	if s.verifier != "" {
		options = append(options, oauth2.VerifierOption(s.verifier))
	}
	// This client follows no redirect that leads away from encryption.
	token, err := s.config.MakeOauth2Config().Exchange(oauthutil.Context(ctx, fshttp.NewClient(ctx)), code, options...)
	if err != nil {
		return "", exchangeError(err, hostOf(s.config.TokenURL))
	}
	if len(token.AccessToken) > MaxToken || len(token.RefreshToken) > MaxToken {
		return "", wire.Errorf(wire.CodeRemoteError, "%s has sent a token that is far too long", hostOf(s.config.TokenURL))
	}
	s.remote.Learn(token.AccessToken, token.RefreshToken)
	return s.next, oauthutil.PutToken(s.remote.Name, s.remote.Options, token, true)
}

// MaxToken is far more than any service gives out. Every token stays in memory until the engine ends, so that it can be taken
// out of all texts.
const MaxToken = 64 << 10

// refusedClient is what people have to do if the service does not know the program that asks.
const refusedClient = "the service does not accept the client id; use one of your own, and check its secret"

// exchangeError explains why the token server gives no token for a code. What is no clear refusal stays as it is.
func exchangeError(err error, server string) error {
	var refused *oauth2.RetrieveError
	if !errors.As(err, &refused) {
		if strings.HasPrefix(err.Error(), "oauth2: ") { // the library has no type for that
			return wire.Errorf(wire.CodeRemoteUnreachable, "%s has sent an answer that is no token; a page of the network can be in the way, such as the one of a hotel; try again", server)
		}
		return err
	}
	reason, isClear := Refusal(refused)
	if !isClear {
		return err
	}
	text := "the service does not accept the sign-in"
	if RefusesClient(reason) {
		text = refusedClient
	} else if reason == "invalid_grant" {
		text = "the answer of the service was too old or was used already; try again"
	}
	if refused.ErrorDescription != "" {
		text += ": " + refused.ErrorDescription
	}
	if reason != "" {
		text += " (" + reason + ")"
	}
	failed := wire.Errorf(wire.CodeRemoteAuthFailed, "%s", text)
	if RefusesClient(reason) {
		return failed.WithField(config.ConfigClientID) // so that clients ask for another one
	}
	return failed
}

// Verifier returns the secret with which PKCE proves who has asked for the code, or "".
func (s *SignIn) Verifier() string { return s.verifier }

// Close ends the wait. An answer that comes later finds nobody.
func (s *SignIn) Close() { s.done() }
