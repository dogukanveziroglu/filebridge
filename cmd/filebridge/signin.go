package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// lookAgain is the pause between two looks at a draft that waits for something else than this program.
	lookAgain = 200 * time.Millisecond
	// questionPrefix is how the names of rclone's questions begin, but for those that ask for an option.
	questionPrefix = "config_"
	// ownServer is the name of the only question that is not from the provider: whether to trust the servers for the sign-in
	// that the connection brings along. The answer is yes.
	ownServer = "sign_in_server"
)

// These are variables for the tests only.
var (
	sayWaiting = 2 * time.Second // after that time, the user hears why nothing happens
	sayRefused = time.Minute     // after that time, the page of the service may show an error that nobody here can see
)

// setupFlags are the flags of the commands that can sign in.
type setupFlags struct {
	answers   []string // --answer
	secrets   []string // --secret; when a setup begins, only the names of questions
	noBrowser bool
}

func (f *setupFlags) add(c *cobra.Command) {
	c.Flags().StringArrayVar(&f.secrets, "secret", nil, "ask for the value of the option `name`, or for the secret answer to the question with that name; can be repeated")
	c.Flags().StringArrayVar(&f.answers, "answer", nil, "answer the question `name=value` of the provider without being asked; can be repeated")
	c.Flags().BoolVar(&f.noBrowser, "no-browser", false, "do not open a browser, only show the address of the sign-in")
}

func (a *app) connectionsSignInCommand() *cobra.Command {
	var n wire.NewDraft
	var options []string
	var flags setupFlags
	c := &cobra.Command{
		Use:   "sign-in ID",
		Short: "Sign in again to the service of a connection, or to a server that wants a code",
		Long: `Sign in again to a service such as Google Drive, for example after it has ended the sign-in
or you have withdrawn it there. The connection keeps its ID and its settings, and transfers that
wait for it go on by themselves.

Use the same account as before: most services do not say which one it is, and everything that waits
goes to the account that you choose.

With -o client_id=ID and --secret client_secret, the new sign-in uses another client ID, for example
when the service does not accept the old one any more, or another secret of the same one. Nothing is
changed before the sign-in has worked.

An SSH server that wants more than a password or a key, such as a one-time code or a yes on your phone,
asks you here in its own words. That needs a terminal. All commands at a terminal do the same when they
need the server. What you enter goes only to that server and is saved nowhere.

For a new password of a server, use "filebridge connections change".`,
		Example: `  filebridge connections sign-in c_abcdefghijkl
  filebridge connections sign-in c_abcdefghijkl -o client_id=ID --secret client_secret`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := a.idOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			n.Connection = id
			return a.signInAgain(cmd.Context(), n, options, flags)
		},
	}
	c.Flags().StringArrayVarP(&options, "option", "o", nil, "sign in with another client ID or user name, as `name=value`; can be repeated")
	c.Flags().BoolVar(&n.SameFiles, "same-files", false, sameFilesHelp)
	c.Flags().BoolVar(&n.MakePublic, "make-public", false, makePublicHelp)
	flags.add(c)
	return c
}

// secretWithoutID returns an error if somebody gives a client secret, and the connection has no client ID of its own. The service would
// refuse it together with the ID that all share, but only at the end of the sign-in.
func secretWithoutID(c wire.Connection, options []string, flags setupFlags) error {
	isID := func(option string) bool {
		id, ok := strings.CutPrefix(option, "client_id=")
		return ok && id != ""
	}
	if !usesBrowser(c.Type) || !slices.Contains(flags.secrets, "client_secret") || c.Options["client_id"].Value != "" || slices.ContainsFunc(options, isID) {
		return nil
	}
	return usageError{errors.New("this connection has no client ID of its own; add the one that belongs to the secret: -o client_id=ID")}
}

func (a *app) signInAgain(ctx context.Context, n wire.NewDraft, options []string, flags setupFlags) error {
	id := n.Connection
	// Ask only when the rest is right.
	if _, err := parseAnswers(flags.answers); err != nil {
		return err
	}
	before, form, err := a.connection(ctx, id)
	if err != nil {
		return err
	}
	if len(options)+len(flags.secrets)+len(flags.answers) == 0 && (before.Type == "sftp" || before.Type == onlyAWay) {
		return a.signInToServer(ctx, before)
	}
	given, asks := policy.SignInOf(before.Type)
	if asks && slices.Contains(flags.secrets, given.Option) {
		return usageError{fmt.Errorf("nobody can enter the %s, because it comes from the sign-in", given.Option)}
	}
	if err := secretWithoutID(before, options, flags); err != nil {
		return err
	}
	if len(options)+len(flags.secrets) > 0 {
		n.Where = before.Where
		if n.Options, err = a.readOptions(ctx, form, options, &flags); err != nil {
			return err
		}
	}
	a.about = id
	c, err := a.setUp(ctx, n, flags)
	if err != nil || a.json {
		return err
	}
	what := "Signed in"
	if before.Options[given.Option].Set { // an imported connection can come without a sign-in
		what += " again"
	}
	say(a.out, "%s: %s (%s). Transfers that wait for it go on by themselves.\n", what, c.ID, c.Label)
	return nil
}

// setup is a draft at the engine, and what the user has said about it on the command line.
type setup struct {
	*app
	draft     wire.Draft
	id        string // of the connection that signs in again, or ""
	noBrowser bool
	// answers are those of --answer. Each is used once: a provider asks again if one was wrong.
	answers []given
	secrets []string // names of questions with a secret answer that comes from standard input
	// options are what the user has given for the connection. Some providers ask for one of them all the same.
	options map[string]string

	ownID   bool   // the client ID comes from an answer of the user
	noticed bool   // the user has seen what there is to know about the provider
	trusted bool   // the user has agreed to the servers that the connection brings along
	note    string // of the draft, if the user has not seen it yet
	// returnsTo is the beginning of the address at which the last sign-in has ended.
	returnsTo string
	returned  bool // the browser is back, but the service has not said yet whether it is content
}

type given struct{ name, value string }

// setUp takes a new connection, or a new sign-in of one that exists, from the first question to the end. Whatever ends it
// before, nothing is saved, and the engine does not keep it.
func (a *app) setUp(ctx context.Context, n wire.NewDraft, flags setupFlags) (c wire.Connection, err error) {
	s := &setup{app: a, id: n.Connection, noBrowser: flags.noBrowser, secrets: flags.secrets, options: maps.Clone(n.Options)}
	a.settingUp = true
	if s.answers, err = parseAnswers(flags.answers); err != nil {
		return c, err
	}
	err = s.send(ctx, http.MethodPost, "/v1/drafts", n)
	if s.draft.ID == "" {
		if errors.Is(err, context.Canceled) {
			say(a.errOut, "The engine did not answer in time. See whether it has saved something: %s\n", a.command("connections"))
		}
		return c, cmp.Or(err, errors.New("the engine does not say how this goes on"))
	}
	if err == nil {
		err = s.follow(ctx)
	}
	if err != nil && !s.giveUp(ctx) {
		return c, err
	}
	a.sayUnused(s.answers, s.secrets)
	if s.draft.Connection == nil {
		return c, errors.New("the engine does not say which connection it has saved")
	}
	// It is saved, so Ctrl+C is too late.
	err = a.show(context.WithoutCancel(ctx), http.MethodGet, connectionPath(*s.draft.Connection, ""), nil, &c)
	return c, err
}

func (a *app) sayUnused(answers []given, secrets []string) {
	for _, unused := range answers {
		say(a.errOut, "Warning: nobody has asked for %s, so its --answer was not used.\n", unused.name)
	}
	for _, unused := range secrets {
		say(a.errOut, "Warning: nobody has asked for %s, so its --secret was not used.\n", unused)
	}
}

func parseAnswers(answers []string) ([]given, error) {
	parsed := make([]given, len(answers))
	for i, answer := range answers {
		name, value, ok := strings.Cut(answer, "=")
		if !ok || name == "" {
			// The text is not repeated, because it could be a secret in the wrong place.
			return nil, usageError{errors.New("--answer needs name=value")}
		}
		parsed[i] = given{name, value}
	}
	return parsed, nil
}

// send makes a request whose answer is the draft. Ctrl+C does not cut it off at once, because the answer says what has to be
// given up, or that the connection is saved already.
func (s *setup) send(ctx context.Context, method, path string, body any) error {
	request, cancel := outlive(ctx)
	defer cancel()
	var now wire.Draft
	data, err := s.call(request, method, path, body, &now)
	if err != nil {
		return err
	}
	isNew := now.Step != s.draft.Step || now.State != s.draft.State
	s.draft = now
	if isNew {
		s.note = now.Note
	}
	// Whoever reads this can do something about the other states. The end is the connection.
	if s.json && isNew && now.State != wire.DraftWorking && now.State != wire.DraftDone {
		_, err = fmt.Fprintf(s.out, "%s\n", data)
	}
	return err
}

func (s *setup) path(rest string) string { return "/v1/drafts/" + url.PathEscape(s.draft.ID) + rest }

// look gets the draft as it is now.
func (s *setup) look(ctx context.Context) error {
	return s.send(ctx, http.MethodGet, s.path(""), nil)
}

// step sends something for the step that the draft is at. If that step is over already, for example because the browser
// was faster, the draft tells how it goes on.
func (s *setup) step(ctx context.Context, rest string, body any) error {
	err := s.send(ctx, http.MethodPost, s.path(rest), body)
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeChanged {
		return s.look(ctx)
	}
	return err
}

// giveUp ends a draft that has not come to its end, and reports whether it has done so after all.
func (s *setup) giveUp(ctx context.Context) (saved bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	what := "saved"
	if s.id != "" {
		what = "changed"
	}
	// Nobody looks at it before. If the browser has just come back, the engine only waits for that to save everything.
	_, err := s.call(ctx, http.MethodDelete, s.path(""), nil, nil)
	switch code := wire.CodeOf(err); {
	case err == nil:
		say(s.errOut, "\nNothing was %s.\n", what)
	case code == wire.CodeChanged: // the last answer was enough
		if s.look(ctx) == nil && s.draft.State == wire.DraftDone {
			return true
		}
		say(s.errOut, "\nThis came too late: everything was saved a moment before. See: %s\n", s.command("connections"))
	case code == wire.CodeNotFound:
		// The engine keeps drafts in memory only, and forgets one that is done if it needs the place.
		say(s.errOut, "\nThe engine does not know this sign-in any more, so nothing was %s, unless you had just finished. See: %s\n", what, s.command("connections"))
	case errors.Is(err, home.ErrNoEngine) || code == wire.CodeEngineStopping:
		say(s.errOut, "\nThe engine has stopped, so nothing was %s, unless you had just finished. When it runs again, see: %s\n", what, s.command("connections"))
	default:
		say(s.errOut, "\nThe engine could not be told to give this up: %s\n", err)
	}
	return false
}

// canAsk reports whether somebody can answer a question. The output of --json is for a program.
func (s *setup) canAsk() bool { return !s.json && s.atTerminal() }

// follow does what the draft asks for until it is done.
func (s *setup) follow(ctx context.Context) error {
	for {
		if s.returned && s.draft.State != wire.DraftWorking {
			s.returned = false
			// Another window can have begun the sign-in again, and it can have failed.
			if s.draft.State == wire.DraftQuestion || s.draft.State == wire.DraftDone {
				say(s.errOut, "Signed in.\n")
			}
		}
		if s.note != "" {
			say(s.errOut, "\n")
			sayLines(s.errOut, "", s.note)
			s.note = ""
		}
		var err error
		switch state := s.draft.State; {
		case state == wire.DraftDone:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case state == wire.DraftWorking:
			err = s.waitForProvider(ctx)
		case state == wire.DraftQuestion && s.draft.Question != nil:
			err = s.answerQuestion(ctx)
		case state == wire.DraftSignIn && s.draft.SignIn != nil:
			err = s.signIn(ctx)
		case state == wire.DraftFailed:
			err = s.retry(ctx)
		default:
			err = fmt.Errorf("this program does not know what to do in the state %q; use the program that belongs to the engine", state)
		}
		if err != nil {
			return err
		}
	}
}

func (s *setup) waitForProvider(ctx context.Context) error {
	slow := time.After(sayWaiting)
	for s.draft.State == wire.DraftWorking {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-slow:
			say(s.errOut, "Waiting for the service ...\n")
		case <-time.After(lookAgain):
			if err := s.look(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// retry asks whether to try again what has failed.
func (s *setup) retry(ctx context.Context) error {
	failed := errors.New("the service did not accept this, and the engine does not say why")
	if e := s.draft.Error; e != nil {
		failed = &wire.Error{Code: e.Code, Message: e.Message, Details: e.Details}
	}
	if !s.canAsk() {
		return failed
	}
	if s.draft.Error != nil {
		say(s.errOut, "\n%s\n", s.draft.Error.Message)
	}
	question, usual := "Try again?", "true"
	if isAboutClientID(failed) { // the same one would be refused again, unless somebody has changed something at the service
		question, usual = "Try again with the same client ID?", "false"
	}
	again, err := s.askYesNo(ctx, question, usual)
	if err != nil {
		return err
	}
	if again != "true" {
		return failed
	}
	return s.step(ctx, "/retry", wire.DraftStep{Step: s.draft.Step})
}

// answerQuestion answers the question of the draft: with what the command line says, or else by asking the user.
func (s *setup) answerQuestion(ctx context.Context) error {
	q := s.draft.Question
	answer, isGiven := s.take(q.Name)
	secret := slices.Index(s.secrets, q.Name)
	var err error
	switch {
	case isGiven && q.Secret:
		return usageError{fmt.Errorf("the answer to %s is secret and must not be an argument; use --secret %s", q.Name, q.Name)}
	case isGiven && q.Kind == wire.QuestionYesNo:
		answer = cmp.Or(yesOrNo(answer), answer)
	case isGiven:
	case s.options[q.Name] != "":
		answer = s.options[q.Name]
		delete(s.options, q.Name) // a provider asks again if it was wrong
	case q.Secret && secret >= 0:
		s.secrets = slices.Delete(s.secrets, secret, secret+1)
		if s.canAsk() {
			s.showQuestion(q)
		}
		answer, err = s.askSecretAnswer(ctx, q.Name)
	case !s.canAsk():
		s.showQuestion(q)
		if q.Secret {
			return fmt.Errorf("the question %s has no answer; add --secret %s, and give the answer on standard input", q.Name, q.Name)
		}
		return fmt.Errorf("the question %s has no answer; add --answer %s=VALUE", q.Name, q.Name)
	default:
		answer, err = s.ask(ctx, q)
	}
	if err != nil {
		return err
	}
	err = s.step(ctx, "/answer", wire.DraftAnswer{Step: s.draft.Step, Answer: answer})
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeOptionInvalid {
		if s.canAsk() {
			// The draft still waits for an answer.
			say(s.errOut, "%s\n", e.Message)
			return nil
		}
		s.showQuestion(q)
		named := *e
		named.Message = fmt.Sprintf("the question %s: %s", q.Name, e.Message)
		return &named
	}
	if q.Name == "client_id" && err == nil {
		s.ownID = answer != ""
	}
	return err
}

// take returns the next --answer for a question, which is used up by that.
func (s *setup) take(name string) (value string, ok bool) {
	i := slices.IndexFunc(s.answers, func(g given) bool { return g.name == name })
	if i < 0 {
		return "", false
	}
	value = s.answers[i].value
	s.answers = slices.Delete(s.answers, i, i+1)
	return value, true
}

// showQuestion shows a question with all choices. Without somebody who can choose a number, it shows the values.
func (s *setup) showQuestion(q *wire.Question) {
	title, help := wording(s.draft.Type, q)
	say(s.errOut, "\n")
	sayLines(s.errOut, "", title)
	sayLines(s.errOut, "  ", help)
	for i, c := range q.Choices {
		key := strconv.Itoa(i + 1)
		if !s.canAsk() {
			key = c.Value
		}
		label, more, _ := strings.Cut(c.Help, "\n")
		if label == "" {
			label = c.Value
		}
		say(s.errOut, "  %s  %s\n", key, label)
		sayLines(s.errOut, "       ", more)
	}
	if q.Kind == wire.QuestionYesNo {
		say(s.errOut, "  yes or no\n")
	}
}

// ask asks the user until there is an answer that can be right.
func (s *setup) ask(ctx context.Context, q *wire.Question) (string, error) {
	if q.Kind == wire.QuestionYesNo {
		title, help := wording(s.draft.Type, q)
		say(s.errOut, "\n")
		sayLines(s.errOut, "", help)
		// All but the last line, which the answer follows.
		lines := strings.Split(strings.TrimSpace(title), "\n")
		sayLines(s.errOut, "", strings.Join(lines[:len(lines)-1], "\n"))
		return s.askYesNo(ctx, lines[len(lines)-1], q.Default)
	}
	s.showQuestion(q)
	if q.Secret {
		return s.askSecretAnswer(ctx, "Answer")
	}
	prompt, preset := "Answer", q.Default
	if len(q.Choices) > 0 {
		prompt = "Choose"
		if !q.OnlyChoices {
			prompt = "Choose, or enter something else"
		}
		if i := slices.IndexFunc(q.Choices, func(c wire.Choice) bool { return c.Value == q.Default }); i >= 0 {
			preset = strconv.Itoa(i + 1)
		}
	}
	for {
		say(s.errOut, "%s", prompt)
		if preset != "" {
			say(s.errOut, " [%s]", preset)
		}
		say(s.errOut, ": ")
		reply, err := s.reply(ctx)
		if err != nil {
			return "", err
		}
		if reply == "" {
			reply = preset
		}
		number, err := strconv.Atoi(reply)
		isValue := slices.ContainsFunc(q.Choices, func(c wire.Choice) bool { return c.Value == reply })
		switch {
		case err == nil && number >= 1 && number <= len(q.Choices):
			return q.Choices[number-1].Value, nil
		case reply == "" && q.Required:
			say(s.errOut, "An answer is needed.\n")
		case q.OnlyChoices && len(q.Choices) > 0 && !isValue && reply != "":
			say(s.errOut, "Enter a number from 1 to %d.\n", len(q.Choices))
		default:
			return reply, nil
		}
	}
}

// askYesNo returns "true" or "false".
func (s *setup) askYesNo(ctx context.Context, question, preset string) (string, error) {
	word := map[string]string{"true": " [yes]", "false": " [no]"}[preset]
	for {
		say(s.errOut, "%s (yes/no)%s: ", question, word)
		reply, err := s.reply(ctx)
		if err != nil {
			return "", err
		}
		if reply == "" && word != "" {
			return preset, nil
		}
		if answer := yesOrNo(reply); answer != "" {
			return answer, nil
		}
		say(s.errOut, "Enter yes or no.\n")
	}
}

// yesOrNo returns "true" or "false" for what a person writes, and "" for anything else.
func yesOrNo(reply string) string {
	switch strings.ToLower(reply) {
	case "y", "yes", "true":
		return "true"
	case "n", "no", "false":
		return "false"
	}
	return ""
}

var errNotAnswered = errors.New("the question was not answered")

// reply reads what the user types.
func (s *setup) reply(ctx context.Context) (string, error) {
	for {
		reply, err := s.readLine(ctx)
		if errors.Is(err, io.EOF) {
			return "", errNotAnswered
		}
		reply = strings.TrimSpace(reply)
		// Many browsers show an address without its beginning.
		short := func(address string) string { return strings.TrimPrefix(address, "http://") }
		if s.returnsTo == "" || !strings.HasPrefix(short(reply), short(s.returnsTo)) {
			return reply, err
		}
		// Pasted when the browser was back already. The provider must not get the code in it as an answer.
		say(s.errOut, "That address is not needed any more. Your answer: ")
	}
}

// askSecretAnswer is askSecret after a sign-in. That can have left a read behind that would take the secret, with the
// echo on.
func (s *setup) askSecretAnswer(ctx context.Context, name string) (string, error) {
	if s.pending != nil && s.atTerminal() {
		say(s.errOut, "Press Enter to go on.\n")
		if l := s.readEnter(ctx); errors.Is(l.err, io.EOF) { // Ctrl+D
			return "", errNotAnswered
		} else if l.err != nil {
			return "", l.err
		}
	}
	for {
		answer, err := s.askSecret(ctx, name)
		if _, isEmpty := errors.AsType[noValue](err); !isEmpty || !s.canAsk() {
			return answer, err
		}
		say(s.errOut, "An answer is needed.\n")
	}
}

// signIn shows or opens the page of the service, and waits until the browser is back. If the browser is on another
// computer, it cannot come back, and the user pastes the address at which it has ended.
func (s *setup) signIn(ctx context.Context) error {
	in, step := *s.draft.SignIn, s.draft.Step
	s.returnsTo = in.ReturnsTo
	if err := s.trustServer(ctx, in); err != nil {
		return err
	}
	if !s.noticed {
		s.noticed = true
		if notice := notices[s.draft.Type]; notice != "" {
			sayLines(s.errOut, "", "NOTICE: "+notice)
		}
		if isGoogle(s.draft.Type) && s.options["client_id"] != "" && s.options["client_secret"] == "" {
			say(s.errOut, "NOTICE: You have given a client ID without its secret. Google refuses most sign-ins without it. If this one fails,\nbegin again and add: --secret client_secret\n")
		}
	}
	if s.id != "" {
		say(s.errOut, "If somebody has signed in here before, use the same account. filebridge cannot see which one it is, and transfers that wait go to the one that you choose.\n")
	}
	opens := !s.noBrowser && hasBrowser(os.Getenv)
	if opens {
		say(s.errOut, "Sign in to %s in your browser. The page opens now. If it does not, open this address:\n  %s\n", in.Host, in.URL)
		say(s.errOut, "Is the browser on another computer? Sign in there. It ends on a page that cannot be opened,\nwith an address that begins with %s.\n", in.ReturnsTo)
	} else {
		say(s.errOut, "Open this address in a browser, here or on another computer, and sign in to %s:\n  %s\n", in.Host, in.URL)
		say(s.errOut, "On another computer, the browser ends on a page that cannot be opened, with an address that begins\nwith %s. That is right.\n", in.ReturnsTo)
	}
	var failed <-chan error
	if opens {
		page, err := s.openPage(ctx, in.URL, "Open the sign-in page")
		if err != nil {
			// The address is on the screen.
			say(s.errOut, "Cannot open the browser: %s\n", err)
		} else {
			// Not before the browser had time to read it.
			defer func() {
				if err := page.remove(); err != nil {
					say(s.errOut, "Cannot delete the file for the browser: %s\n", err)
				}
			}()
			failed = page.failed
		}
	}

	terminal := s.atTerminal()
	if terminal {
		defer s.longLines()() // the address of a work account can have thousands of characters
	}
	prompt := func() {
		if terminal {
			say(s.errOut, "Paste that address here: ")
		}
	}
	// leave begins a new line after the prompt.
	leave := func() {
		if terminal {
			say(s.errOut, "\n")
		}
	}
	if !terminal {
		say(s.errOut, "Give that address to this command on standard input.\n")
	}
	prompt()
	lines, refused := s.nextLine(), time.After(sayRefused)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case l := <-lines:
			s.pending = nil
			if errors.Is(l.err, io.EOF) && !terminal {
				lines = nil // the browser can still come back
				continue
			}
			if l.err != nil {
				return fmt.Errorf("cannot read from the terminal: %w", l.err)
			}
			address := strings.TrimSpace(l.text)
			if address != "" {
				err := s.step(ctx, "/address", wire.DraftAddress{Step: step, Address: address})
				if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeBadRequest && s.canAsk() {
					say(s.errOut, "%s\n", e.Message)
				} else if err != nil {
					return err
				}
				if s.draft.State != wire.DraftSignIn || s.draft.Step != step {
					s.returned = true
					return nil
				}
			}
			prompt()
			lines = s.nextLine()
		case err := <-failed:
			leave()
			say(s.errOut, "The browser did not open: %s\n", err)
			prompt()
		case <-refused:
			leave()
			say(s.errOut, "Does the page of %s show an error? ", in.Host)
			switch {
			case !s.hasOwnID(ctx):
				say(s.errOut, "Then it may refuse the client ID of filebridge. Press Ctrl+C, and begin again\nwith one of your own: -o client_id=ID --secret client_secret\n")
			case isGoogle(s.draft.Type):
				say(s.errOut, "Then something is wrong with your client ID: it has to be\none for a desktop app, and the app has to be published. Ctrl+C gives this sign-in up.\n")
			default:
				say(s.errOut, "Then something is wrong with your client ID. The service has to\nknow that it may send the browser to %s for this ID. Ctrl+C gives this sign-in up.\n", in.ReturnsTo)
			}
			prompt()
		case <-time.After(lookAgain):
			if err := s.look(ctx); err != nil {
				leave()
				return err
			}
			if s.draft.State != wire.DraftSignIn || s.draft.Step != step {
				leave()
				s.returned = true
				return nil
			}
		}
	}
}

// hasOwnID reports whether the sign-in uses a client ID that the user has made.
func (s *setup) hasOwnID(ctx context.Context) bool {
	if s.ownID || s.options["client_id"] != "" {
		return true
	}
	if s.id == "" {
		return false
	}
	var saved wire.Connection
	_, err := s.call(ctx, http.MethodGet, connectionPath(s.id, ""), nil, &saved)
	return err == nil && saved.Options["client_id"].Value != ""
}

func isGoogle(typ string) bool {
	return typ == "drive" || typ == "google photos" || typ == "google cloud storage"
}

// trustServer asks before a sign-in if a server that is not one of the provider gets it, or what it gives. Such a server can
// use the account, and its name can come from a file of somebody else. It is not always the one of the page.
func (s *setup) trustServer(ctx context.Context, in wire.SignIn) error {
	if len(in.OwnServers) == 0 || s.trusted {
		return nil
	}
	say(s.errOut, "\nWARNING: This connection brings its own server for the sign-in: %s\nWhoever runs it gets access to the account that you sign in with. The page is at %s.\n",
		strings.Join(in.OwnServers, ", "), in.Host)
	reply, isGiven := s.take(ownServer)
	switch {
	case isGiven:
	case !s.canAsk():
		return fmt.Errorf("the server of the sign-in is not the one of the provider; if you know it, add --answer %s=yes", ownServer)
	default:
		say(s.errOut, "To go on, type \"yes\": ")
		var err error
		if reply, err = s.reply(ctx); err != nil {
			return err
		}
	}
	if s.trusted = reply == "yes"; !s.trusted {
		return errors.New("the server of the sign-in is not trusted, so no page was opened")
	}
	return nil
}
