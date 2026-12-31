package rcl

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/signin"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/rc"
)

// Setup asks the questions of a provider, one after the other, for a connection that is not saved yet or that signs in again.
// Its options are in a draft of the configuration, which exists only in memory. Only one call at a time is allowed, besides
// Check, Paste and Close.
//
// The calls that ask the provider return what comes next: a wire.Draft with State, Question, SignIn and Note. If State is
// wire.DraftDone, Result has the options to save. After an error, Again goes on.
type Setup struct {
	r        *Runtime
	section  string
	provider *fs.RegInfo
	typed    rc.Params // of a new connection, for the first step
	// saved are the options of a connection that signs in again, and nil for a new one.
	saved map[string]string
	// given are the saved options that the new sign-in gives anew. The draft begins without them.
	given []string
	// entered are the new values of a connection that signs in again. An empty one takes an option away.
	entered map[string]string
	ctx     context.Context // ends with Close
	stop    context.CancelFunc

	asked *fs.ConfigOut // the last question, or nil
	// signInState is the state of rclone from which the last sign-in began, until it is done.
	signInState string
	next        position // where rclone goes on after the last sign-in, until it asks something

	mu     sync.Mutex // guards the rest
	signIn *signin.SignIn
	closed bool
}

// NewSetup begins to set a new connection up, with the options that somebody has entered.
func (r *Runtime) NewSetup(_ context.Context, c store.Connection) (*Setup, error) {
	provider, err := fs.Find(c.Type)
	if err != nil {
		return nil, wire.Errorf(wire.CodeNotFound, "unknown provider %q", c.Type)
	}
	typed, err := r.typedOptions(c)
	if err != nil {
		return nil, err
	}
	s := r.newSetup(provider)
	s.typed = typed
	return s, nil
}

func (r *Runtime) newSetup(provider *fs.RegInfo) *Setup {
	s := &Setup{r: r, provider: provider, section: r.config.addDraft()}
	s.ctx, s.stop = context.WithCancel(context.Background())
	return s
}

// SetupAgain begins a new sign-in of a connection that exists, with its saved options. typed are the values among them that
// somebody has entered anew, such as a password.
func (r *Runtime) SetupAgain(ctx context.Context, c store.Connection, typed map[string]string) (*Setup, error) {
	provider, err := fs.Find(c.Type)
	if err != nil {
		return nil, wire.Errorf(wire.CodeNotFound, "unknown provider %q", c.Type)
	}
	if provider.Config == nil {
		return nil, errNoSignIn
	}
	c.Options = withSwitches(c.Type, c.Options)
	entered, err := r.Obscure(c.Type, typed)
	if err != nil {
		return nil, err
	}
	s := r.newSetup(provider)
	s.saved, s.given = c.Options, givenBySignIn(c)
	if id, isTyped := entered[config.ConfigClientID]; isTyped && id != c.Options[config.ConfigClientID] {
		s.given = append(s.given, config.ConfigClientSecret) // it belongs to the old id, and the new one, or that of rclone, has another or none
	}
	if signIn, _ := policy.SignInOf(c.Type); !signIn.Browser && r.leadsElsewhere(provider, entered) {
		for name := range c.Options {
			if policy.WrittenBack(c.Type, name) == policy.Passing {
				s.given = append(s.given, name) // the session of the old account, with which some would just go on
			}
		}
	}
	r.config.SetValue(s.section, "type", c.Type)
	for name, value := range c.Options {
		if !slices.Contains(s.given, name) {
			r.config.SetValue(s.section, name, value)
		}
	}
	for name, value := range entered {
		if value != "" {
			r.config.SetValue(s.section, name, value)
			continue
		}
		r.config.DeleteKey(s.section, name) // or rclone would read it in place of the default
		s.given = append(s.given, name)
	}
	s.entered = entered
	if err := s.check(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// leadsElsewhere reports whether new options name another server or another user.
func (r *Runtime) leadsElsewhere(provider *fs.RegInfo, entered map[string]string) bool {
	for name := range entered {
		if o := provider.Options.Get(name); o != nil && policy.InPlace(policy.Classify(describe(provider.Name, *o)), provider.Name, name) {
			return true
		}
	}
	return false
}

// givenBySignIn returns the options of a connection that come from the last sign-in and end with it.
func givenBySignIn(c store.Connection) (names []string) {
	if signIn, ok := policy.SignInOf(c.Type); ok {
		names = append(names, signIn.Option)
	}
	if c.Type == "sugarsync" {
		names = append(names, "authorization", "authorization_expiry", "user", "deleted_id")
		if c.Options["deleted_id"] != "" { // rclone writes it only if nobody has chosen a root, together with the one of the account
			names = append(names, "root_id")
		}
	}
	return names
}

var errNoSignIn = wire.Errorf(wire.CodeBadRequest, "this connection has a password or a key and no sign-in; enter a new password or key instead")

// check applies the policy to the options as they are. The guard cannot do it, because providers ask their questions without
// opening a backend. Some also write addresses into the options that they have got from the network. It has the time limit of
// a call, because it can read a key file on a disk that does not answer.
func (s *Setup) check(ctx context.Context) error {
	ctx, cancel := withIdleLimit(ctx, s.r.limits.call)
	defer cancel()
	return s.r.Do(ctx, func(context.Context) error {
		_, err := s.r.checkOptions(s.provider.Name, s.provider.Options, s.options())
		return err
	})
}

func (s *Setup) options() *configmap.Map {
	return fs.ConfigMap(s.provider.Prefix, s.provider.Options, s.section, nil)
}

// Begin asks the provider for its first question.
func (s *Setup) Begin(ctx context.Context) (wire.Draft, error) {
	return s.goOn(ctx, position{begin: true})
}

// Check returns option_invalid if an answer cannot be right. No other answer may reach rclone: for some questions it takes the
// answer as the name of the state to go to, or ends the process.
func (s *Setup) Check(answer string) error {
	invalid := func(text string) error {
		return wire.Errorf(wire.CodeOptionInvalid, "%s", text).WithField("answer")
	}
	if s.asked == nil {
		return invalid("there is no question to answer")
	}
	q := question(s.asked.Option)
	isChoice := slices.ContainsFunc(q.Choices, func(c wire.Choice) bool { return c.Value == answer })
	switch {
	case q.Required && (answer == "" || q.Kind == wire.QuestionText && !s.asked.Option.IsPassword && strings.TrimSpace(answer) == ""):
		return invalid("the answer is empty")
	case q.OnlyChoices && !isChoice:
		return invalid("the answer is not one of the choices")
	case strings.ContainsFunc(answer, unicode.IsControl):
		return invalid("the answer must be a single line without control characters")
	case q.Name == "config_login_token":
		return s.checkLoginToken(answer)
	}
	return nil
}

// checkLoginToken looks at the server in the login token of Jottacloud. rclone sends the secret in it there, also without
// encryption.
func (s *Setup) checkLoginToken(token string) error {
	var content struct {
		Secret string `json:"auth_token"`
		Link   string `json:"well_known_link"`
	}
	text, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil || json.Unmarshal(text, &content) != nil || policy.CheckSignInServer("answer", content.Link) != nil {
		return wire.Errorf(wire.CodeOptionInvalid, "this is not a login token of Jottacloud; copy the whole text").WithField("answer")
	}
	s.r.redactor.Add(content.Secret)
	return nil
}

// Answer answers the question. The caller has called Check.
func (s *Setup) Answer(ctx context.Context, answer string) (wire.Draft, error) {
	o := s.asked.Option
	if !o.IsPassword && len(o.Examples) == 0 { // people copy codes with a space
		answer = strings.TrimSpace(answer)
	}
	if o.IsPassword || o.Sensitive {
		s.r.redactor.Add(answer)
	}
	if o.IsPassword && s.provider.Name != "seafile" { // which does that itself
		var err error
		if answer, err = obscure.Obscure(answer); err != nil {
			return wire.Draft{}, wire.Errorf(wire.CodeInternal, "cannot obscure the password: %w", err)
		}
		s.r.redactor.Add(answer)
	}
	typed := answer
	if s.isSearch() { // rclone puts it into the address as it is
		answer = url.QueryEscape(answer)
	}
	before := s.r.config.section(s.section)
	d, err := s.goOn(ctx, position{state: s.asked.State, answer: answer})
	if err != nil && s.signInState == "" {
		// Some providers empty what they need for the next try. After the beginning of a sign-in, Again goes on from there.
		s.putBack(before)
	}
	d.Note = strings.ReplaceAll(d.Note, strconv.Quote(answer), strconv.Quote(typed))
	return d, err
}

func (s *Setup) isSearch() bool {
	return s.provider.Name == "onedrive" && s.asked.Option.Name == "config_search_term"
}

// putBack gives the draft the options that it had before. The token stays as it is, because it can have been renewed, and the
// old one may not work any more. One that was not there before goes too: the question that has led to it comes again.
func (s *Setup) putBack(before map[string]string) {
	for name := range s.r.config.section(s.section) {
		if _, found := before[name]; !found {
			s.r.config.DeleteKey(s.section, name)
		}
	}
	for name, value := range before {
		if name != config.ConfigToken {
			s.r.config.SetValue(s.section, name, value)
		}
	}
}

// Again asks the last question again, or makes a new address for the sign-in.
func (s *Setup) Again(ctx context.Context) (wire.Draft, error) {
	switch {
	case s.signInState != "":
		return s.beginSignIn(ctx, s.signInState)
	case s.asked != nil:
		return s.ask(""), nil
	case s.next.state != "":
		return s.goOn(ctx, s.next)
	}
	return s.Begin(ctx)
}

// Paste takes the address at which a browser on another computer has ended. It returns bad_request if it is another one.
func (s *Setup) Paste(address string) error { return s.current().Paste(address) }

// Wait returns when the browser has brought an answer. It can last as long as a person needs. If ctx ends before, so does the
// sign-in, and the browser finds nobody any more.
func (s *Setup) Wait(ctx context.Context) error {
	signIn := s.current()
	defer signIn.Close()
	return signIn.Wait(ctx)
}

func (s *Setup) current() *signin.SignIn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signIn
}

// SignedIn turns the answer of the browser into a token and goes on.
func (s *Setup) SignedIn(ctx context.Context) (wire.Draft, error) {
	next, signIn := "", s.current()
	err := s.r.ask(ctx, s.provider, func(ctx context.Context) (err error) {
		next, err = signIn.Finish(ctx)
		return err
	})
	if err != nil {
		return wire.Draft{}, err
	}
	s.signInState, s.asked, s.next = "", nil, position{state: next}
	if next == "" {
		return wire.Draft{State: wire.DraftDone}, nil
	}
	return s.goOn(ctx, s.next)
}

// Result returns the options to save: all of a new connection, and what has changed of one that signs in again.
func (s *Setup) Result() (map[string]string, error) {
	if err := s.check(s.ctx); err != nil {
		return nil, err
	}
	options := s.r.config.section(s.section)
	if s.saved == nil {
		options = newOptions(options)
		s.r.learnAll(s.provider.Name, options)
		return options, nil
	}
	delete(options, "type")
	if _, isNew := s.entered["root_folder_id"]; s.provider.Name == "drive" && !isNew { // which sets it anew for some permissions, and prefers it to a shared drive
		delete(options, "root_folder_id")
	}
	// Some services give the same token again. It is new all the same.
	maps.DeleteFunc(options, func(name, value string) bool { return s.saved[name] == value && !slices.Contains(s.given, name) })
	if len(options) == 0 {
		return nil, errNoSignIn
	}
	for _, name := range s.given {
		if _, found := options[name]; !found && s.saved[name] != "" {
			options[name] = ""
		}
	}
	return options, nil
}

// Close gives the setup up. What a provider still writes is dropped.
func (s *Setup) Close() {
	s.stop()
	s.r.config.takeDraft(s.section)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.signIn != nil {
		s.signIn.Close()
	}
}

// asking has a lock for each provider. Some keep what they ask for, or the servers of a region, in variables of their
// package, and two setups of one provider would mix them up. A person is never waited for with the lock.
var asking sync.Map // chan struct{}, by the name of the provider

// ask is Do with the time limit of an API call, for one setup of a provider at a time. After an error, fn can still be
// running, so nothing that it sets may be read then.
func (r *Runtime) ask(ctx context.Context, provider *fs.RegInfo, fn func(ctx context.Context) error) error {
	ctx, cancel := withIdleLimit(ctx, r.limits.call)
	defer cancel()
	// Go unpacks an answer of a few MiB to gigabytes, and rclone reads all of it.
	ctx, settings := fs.AddConfig(ctx)
	settings.NoGzip = true
	// SugarSync keeps nothing in variables. rclone asks it without an end, and a server that hangs would keep the next one out.
	if provider.Config == nil || provider.Name == "sugarsync" {
		return r.Do(ctx, fn)
	}
	return r.Do(ctx, func(ctx context.Context) error {
		found, _ := asking.LoadOrStore(provider.Name, make(chan struct{}, 1))
		lock := found.(chan struct{})
		select {
		case lock <- struct{}{}:
			defer func() { <-lock }()
			return fn(ctx)
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	})
}

// position is where rclone goes on: a state, and the answer to the question that led to it.
type position struct {
	state, answer string
	begin         bool // from the beginning
}

// maxSteps is how many questions the engine answers by itself before it gives up. No provider comes near it.
const maxSteps = 20

// ownAnswer returns the answer to a question that the engine does not ask, because nobody has to think about it.
func (s *Setup) ownAnswer(question string) (answer string, isOurs bool) {
	again := s.saved != nil
	switch question {
	case "config_refresh_token", "consent_to_authorize", "config_refresh":
		// Whether to replace the sign-in that is there. For a new connection it is the one that the user has just entered.
		return strconv.FormatBool(again), true
	case "config_drive_ok": // it was chosen a moment ago
		return "true", true
	case "config_warning": // about Google Photos; the clients say it before the sign-in
		return "true", true
	case "config_shared_client_id":
		return "true", again // the connection has used that one before
	case "config_change_team_drive":
		// If the options name a shared drive, rclone asks under the same name whether to choose another one.
		drive, _ := s.r.config.GetValue(s.section, "team_drive")
		return "false", drive != ""
	}
	return "", false
}

// goOn asks rclone what comes next, until there is something for the user to do.
func (s *Setup) goOn(ctx context.Context, at position) (wire.Draft, error) {
	note := ""
	for range maxSteps {
		out, err := s.step(ctx, at)
		if err != nil {
			return wire.Draft{}, err
		}
		if out != nil && out.Error != "" {
			note = s.clean(strings.TrimSpace(out.Error))
			// Without a state, or with the one of the last answer, there is no way on but another answer.
			if out.State == "" && s.asked == nil {
				return wire.Draft{}, wire.Errorf(wire.CodeRemoteError, "%s", note)
			}
			if out.State == "" || s.asked != nil && out.State == s.asked.State {
				return s.ask(note), nil
			}
		}
		if out == nil || out.State == "" {
			return wire.Draft{State: wire.DraftDone, Note: note}, nil
		}
		at = position{state: out.State, answer: out.Result}
		if out.Option == nil {
			continue
		}
		name := out.Option.Name
		if name == signin.Question {
			return s.beginSignIn(ctx, out.State)
		}
		if s.isSignedInAgain(name) {
			return wire.Draft{State: wire.DraftDone}, nil
		}
		if answer, isOurs := s.ownAnswer(name); isOurs {
			at.answer = answer
			continue
		}
		s.asked, s.next = out, position{}
		return s.ask(note), nil
	}
	return wire.Draft{}, wire.Errorf(wire.CodeRemoteError, "%s does not come to an end with its questions", s.provider.Name)
}

// asksAfterwards has the option that a provider sets after the sign-in, and without which its connections do not work. One that
// comes from another program can lack it, because nobody has answered the questions there.
var asksAfterwards = map[string]string{"onedrive": "drive_id", "zoho": "root_folder_id"}

// isSignedInAgain is true at the first question after a new sign-in of a connection that exists. All others are about what the
// connection leads to, which stays as it is.
func (s *Setup) isSignedInAgain(question string) bool {
	if name, asks := asksAfterwards[s.provider.Name]; s.saved == nil || asks && s.saved[name] == "" {
		return false
	}
	token, _ := s.r.config.GetValue(s.section, config.ConfigToken)
	return token != "" || question == "config_change_team_drive" // which follows a service account without a sign-in
}

// step runs one step of rclone.
func (s *Setup) step(ctx context.Context, at position) (*fs.ConfigOut, error) {
	var out *fs.ConfigOut
	params, isNew := rc.Params{}, at.begin && s.saved == nil
	if isNew {
		params = maps.Clone(s.typed)
	}
	files := params
	if !isNew { // what was typed at the beginning can be in a folder that is mounted since
		files = rc.Params{}
		for _, option := range s.provider.Options {
			files[option.Name], _ = s.r.config.GetValue(s.section, option.Name)
		}
	}
	err := s.r.ask(ctx, s.provider, func(ctx context.Context) (err error) {
		if err := s.r.mayRead(s.provider, files); err != nil {
			return err
		}
		out, err = config.CreateRemote(ctx, s.section, s.provider.Name, params, config.UpdateRemoteOpt{
			NonInteractive: true,
			Obscure:        true, // as in Prepare
			// Without it, rclone begins with an empty section. With it, the parameters would undo what the questions have set.
			Continue: !isNew,
			State:    at.state,
			Result:   at.answer,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// beginSignIn makes the address of the sign-in page. The one before does not work any more then.
func (s *Setup) beginSignIn(ctx context.Context, state string) (wire.Draft, error) {
	s.signInState = state
	if err := s.check(ctx); err != nil {
		return wire.Draft{}, err
	}
	err := s.r.ask(ctx, s.provider, func(ctx context.Context) error {
		signIn, err := s.r.callback.Begin(ctx, signin.Remote{
			Name: s.section, Provider: s.provider, Options: s.options(), Learn: s.r.redactor.Add,
		}, state)
		if err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || ctx.Err() != nil {
			signIn.Close()
			return errors.New("the sign-in was given up")
		}
		if s.signIn != nil {
			s.signIn.Close()
		}
		s.signIn = signIn
		return nil
	})
	signIn := s.current()
	if err != nil {
		if signIn != nil { // the time was over in the moment in which it began, or it is the one before
			signIn.Close()
		}
		return wire.Draft{}, err
	}
	d := wire.Draft{State: wire.DraftSignIn, SignIn: &wire.SignIn{
		URL: signIn.URL, Host: signIn.Host, ReturnsTo: signIn.ReturnsTo, OwnServers: signIn.OwnServers,
	}}
	return d, nil
}

func (s *Setup) clean(text string) string { return wire.Shorten(s.r.redactor.String(text)) }

func (s *Setup) ask(note string) wire.Draft {
	q := question(s.asked.Option)
	// They can repeat what a server has said.
	q.Title, q.Help = s.clean(q.Title), s.clean(q.Help)
	for i := range q.Choices {
		q.Choices[i].Help = s.clean(q.Choices[i].Help)
	}
	return wire.Draft{State: wire.DraftQuestion, Question: &q, Note: note}
}

// codes are questions for a code that works once. People see better what they type.
var codes = []string{"config_2fa", "config_2fa_sms", "config_auth_code"}

// maxChoices is more than anybody reads. The names of drives and sites come from the service.
const maxChoices = 1000

// question turns a question of rclone into one of ours.
func question(o *fs.Option) wire.Question {
	title, help, _ := strings.Cut(strings.TrimSpace(o.Help), "\n")
	q := wire.Question{
		Name: o.Name, Kind: wire.QuestionText, Title: strings.TrimSpace(title), Help: strings.TrimSpace(help),
		Secret:      o.IsPassword || o.Sensitive && !slices.Contains(codes, o.Name),
		OnlyChoices: o.Exclusive,
	}
	if o.Default != nil && !o.IsPassword && !o.Sensitive { // rclone also puts a saved value there
		q.Default = fmt.Sprint(o.Default)
	}
	for _, e := range o.Examples {
		if o.Name == "config_type" && e.Value == "legacy" {
			continue // of Jottacloud; no service knows it any more
		}
		q.Choices = append(q.Choices, wire.Choice{Value: e.Value, Help: e.Help})
	}
	if len(q.Choices) > maxChoices {
		q.Choices = q.Choices[:maxChoices]
		q.Help = strings.TrimSpace(q.Help + fmt.Sprintf("\nOnly the first %d of %d are shown.", maxChoices, len(o.Examples)))
	}
	switch {
	case o.Exclusive && len(q.Choices) == 2 && q.Choices[0].Value == "true" && q.Choices[1].Value == "false":
		q.Kind = wire.QuestionYesNo
	case len(q.Choices) > 0:
		q.Kind = wire.QuestionChoice
	}
	// rclone calls some passwords optional, and goes on in the wrong place without them.
	q.Required = o.Required || o.Exclusive || q.Kind == wire.QuestionText
	return q
}

// Obscure returns what a person has typed as it is saved: passwords in rclone's obscured form, and
// everything else as it is. The redactor learns both.
func (r *Runtime) Obscure(typ string, typed map[string]string) (map[string]string, error) {
	return r.ObscureFor(typ, typed, r.redactor)
}

// ObscureFor is Obscure with a redactor that learns the secrets in place of the one of the engine: that one never forgets, and most of
// what a file has is perhaps not taken over.
func (r *Runtime) ObscureFor(typ string, typed map[string]string, redactor *redact.Redactor) (map[string]string, error) {
	ri, err := fs.Find(typ)
	if err != nil {
		return nil, wire.Errorf(wire.CodeNotFound, "unknown provider %q", typ)
	}
	other := Runtime{redactor: redactor}
	other.learnAll(typ, typed)
	saved := maps.Clone(typed)
	for name, value := range typed {
		if strings.ContainsAny(value, "\r\n") {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "the value must be a single line").WithField(name)
		}
		if o := ri.Options.Get(name); o != nil && o.IsPassword {
			if saved[name], err = obscure.Obscure(value); err != nil {
				return nil, wire.Errorf(wire.CodeInternal, "cannot obscure a password: %w", err)
			}
		}
	}
	other.learnAll(typ, saved)
	return saved, nil
}
