package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) trustCommand() *cobra.Command {
	var replace bool
	c := &cobra.Command{
		Use:   "trust CHALLENGE",
		Short: "Trust the server key or the certificate of a challenge that another command has shown",
		Args:  usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			decision := wire.DecisionAccept
			if replace {
				decision = wire.DecisionReplace
			}
			err := a.answer(cmd.Context(), args[0], decision)
			if err == nil {
				a.done("The server is trusted now.")
			}
			return err
		},
	}
	c.Flags().BoolVar(&replace, "replace", false, "replace the trusted key or certificate of a server that shows another one now")
	return c
}

func (a *app) answer(ctx context.Context, id, decision string) error {
	_, err := a.call(ctx, http.MethodPost, "/v1/trust/"+url.PathEscape(id), wire.TrustDecision{Decision: decision}, nil)
	return err
}

// challenge returns the question in a trust_required error, or nil.
func challenge(err error) *wire.Challenge {
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeTrustRequired && e.Details != nil {
		return e.Details.Challenge
	}
	return nil
}

// withTrust runs do. When it fails because the key or the certificate of the server is not trusted, or because the server wants something from
// a person at the sign-in, and somebody sits at the terminal, it asks and runs do again.
func (a *app) withTrust(ctx context.Context, do func() error) error {
	for {
		err := do()
		if id := wantsPerson(err); id != "" && !a.json && a.atTerminal() {
			if err := a.answerServer(ctx, id); err != nil {
				return err
			}
			continue
		}
		c := challenge(err)
		if c == nil || a.json || !term.IsTerminal(int(a.in.Fd())) {
			return err
		}
		a.describe(ctx, err)
		decision, word := wire.DecisionAccept, "yes"
		if c.NeedsReplace() {
			decision, word = wire.DecisionReplace, "replace"
		}
		thing := "key"
		if c.Certificate != nil {
			thing = "certificate"
		}
		say(a.errOut, "To trust this %s from now on, type %q: ", thing, word)
		reply, err := a.readLine(ctx)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if strings.TrimSpace(reply) != word {
			if c.Certificate != nil {
				return errors.New("the certificate is not trusted, so nothing was sent there")
			}
			return errors.New("the server is not trusted, so no login was attempted there")
		}
		if err := a.answer(ctx, c.ID, decision); err != nil {
			return err
		}
	}
}

// describe shows the challenge in an error.
func (a *app) describe(ctx context.Context, err error) {
	c := challenge(err)
	sayWhich := func() {
		if id := onTheWay(err); id != "" {
			text := "It is \"%s\", through which the server that you want is reached.\n"
			if c.Certificate != nil {
				text = "It is the server of the connection \"%s\".\n"
			}
			say(a.errOut, text, a.labelOf(ctx, id))
		}
	}
	if c.Certificate != nil {
		a.describeCertificate(c, sayWhich)
		return
	}
	through := "" // the last server on the way could show a key of its own; those before it cannot
	if n := len(c.Via); n > 0 {
		through = c.Via[n-1].Label
	}
	if c.OldFingerprint == "" {
		say(a.errOut, "\nThe server %s is not known yet.\n", c.Address)
		sayWhich()
		say(a.errOut, "  %s key: %s\n", c.KeyType, c.Fingerprint)
		if through == "" {
			say(a.errOut, "Compare this fingerprint with one you got from the owner of the server.\n")
		} else {
			say(a.errOut, "This key came through \"%[1]s\". Compare its fingerprint with one you got from the owner of the server\nitself, and not with what \"%[1]s\" says.\n", through)
		}
		return
	}
	say(a.errOut, "\nWARNING: THE KEY OF THE SERVER %s HAS CHANGED.\n", c.Address)
	sayWhich()
	say(a.errOut, "  old key: %s\n", c.OldFingerprint)
	say(a.errOut, "  new key: %s (%s)\n", c.Fingerprint, c.KeyType)
	say(a.errOut, "The server may have been set up again, or somebody may be reading this connection.\n")
	if through != "" {
		say(a.errOut, "The new key came through \"%s\", which could have sent one of its own.\n", through)
	}
	say(a.errOut, "Ask the owner of the server before you go on.\n")
}

// describeCertificate shows a question about a certificate, in the words of the engine.
func (a *app) describeCertificate(c *wire.Challenge, sayWhich func()) {
	q := c.Certificate.Question
	if q == nil {
		q = &wire.CertificateQuestion{}
	}
	say(a.errOut, "\n%s\n", q.Title)
	sayWhich()
	for _, text := range q.Text {
		say(a.errOut, "%s\n", text)
	}
	say(a.errOut, "\nWhy this computer does not trust it:\n")
	for _, text := range c.Certificate.Why {
		say(a.errOut, "  - %s\n", text)
	}
	say(a.errOut, "\n")
	a.printCertificate(a.errOut, *c.Certificate)
	if c.OldFingerprint != "" {
		say(a.errOut, "  SHA-256 of the one before: %s\n", c.OldFingerprint)
	}
	say(a.errOut, "\n")
	for _, text := range q.Advice {
		say(a.errOut, "%s\n", text)
	}
}

// printCertificate prints what people can compare.
func (a *app) printCertificate(out io.Writer, c wire.Certificate) {
	names := strings.Join(c.Names, ", ")
	if c.MoreNames > 0 {
		names += fmt.Sprintf(" and %d more", c.MoreNames)
	}
	by := "“" + c.SignedBy + "”"
	if c.SelfSigned {
		by += " (the server itself)"
	}
	say(out, "  For:       %s\n", cmp.Or(names, "it does not say that"))
	say(out, "  Signed by: %s\n", by)
	say(out, "  Valid:     from %s to %s\n", c.ValidFrom.Local().Format(timeFormat), c.ValidUntil.Local().Format(timeFormat))
	say(out, "  SHA-256:   %s\n", c.Fingerprint)
}

// certificatesCommand shows the certificates that the user has accepted for a connection, and takes them back.
func (a *app) certificatesCommand() *cobra.Command {
	var forget bool
	c := &cobra.Command{
		Use:   "certificates ID",
		Short: "Show the certificates that you have accepted for a connection, or take them back",
		Long: `Show the certificates that you have accepted for a connection, or take them back.

A server shows a certificate to say who it is. If this computer does not trust it, filebridge asks you once,
and remembers your yes for this certificate, this connection and this address only. With --forget, the
connection asks again the next time, at all of its addresses. What is on its way goes on until it is done.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := a.idOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			var found wire.Connection
			if _, err := a.call(cmd.Context(), http.MethodGet, connectionPath(id, ""), nil, &found); err != nil {
				return err
			}
			if forget {
				_, err := a.call(cmd.Context(), http.MethodDelete, connectionPath(id, "/certificates"), nil, nil)
				if err == nil {
					a.done(forgotten(found.Certificates))
				}
				return err
			}
			if a.json {
				return a.encode(found.Certificates)
			}
			if len(found.Certificates) == 0 {
				say(a.errOut, "You have accepted no certificate for this connection.\n")
			}
			for _, c := range found.Certificates {
				say(a.out, "%s, accepted on %s\n", c.Address, c.AcceptedAt.Local().Format(timeFormat))
				a.printCertificate(a.out, c)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&forget, "forget", false, "take your yes back")
	return c
}

// forgotten says which certificates were taken back, all of them at once.
func forgotten(all []wire.Certificate) string {
	if len(all) < 2 {
		return "Forgotten. The next use of the connection asks again."
	}
	addresses := make([]string, len(all))
	for i, c := range all {
		addresses[i] = c.Address
	}
	last := len(addresses) - 1
	return fmt.Sprintf("Forgotten, for all %d addresses: %s and %s. The next use of the connection asks again.", len(all), strings.Join(addresses[:last], ", "), addresses[last])
}

// onTheWay returns the id of the connection that an error is about, if it is not the one that the user has asked for.
func onTheWay(err error) string {
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Details != nil {
		return e.Details.Connection
	}
	return ""
}

// labelOf returns the name of a connection, or its id if the engine does not know the name.
func (a *app) labelOf(ctx context.Context, id string) string {
	var c wire.Connection
	_, _ = a.call(ctx, http.MethodGet, connectionPath(id, ""), nil, &c)
	return cmp.Or(c.Label, id)
}

// explain says what the user can do about an error: how to answer the challenge in it, or how to sign in again.
func (a *app) explain(ctx context.Context, err error) {
	id := onTheWay(err)
	switch code := wire.CodeOf(err); {
	case code == wire.CodeRemoteAuthFailed:
		a.sayHowToSignIn(ctx, err)
	case code == wire.CodeCodeRequired && wantsPerson(err) != "":
		a.sayHowToAnswer(wantsPerson(err))
	case id != "" && (code == wire.CodeRemoteUnreachable || code == wire.CodeRemoteTimeout):
		say(a.errOut, "To test \"%s\" alone, use: %s\n", a.labelOf(ctx, id), a.command("connections", "check", id))
	case (code == wire.CodeLocked || code == wire.CodeWrongPassword || code == wire.CodeWrongVault) && fieldOf(err) != password && a.sayHowToUnlock(ctx, cmp.Or(id, a.about)):
	case code == wire.CodeWrongPassword && fieldOf(err) != password && fieldOf(err) != "options": // these are about one that was just typed
		a.sayHowToEnterPassword(ctx, cmp.Or(id, a.about))
	case id != "" && code == wire.CodeBadRequest && fieldOf(err) == "target": // the folder of an encrypted one, see wire.NewTransfer.Unencrypted
		say(a.errOut, "To copy into the encrypted folder, use %s: as the target. To put the files there as they are, so that everybody who can\nread that folder can read them, add: --unencrypted\n", id)
	}
	c := challenge(err)
	if c == nil {
		return
	}
	a.describe(ctx, err)
	args := []string{"trust", c.ID}
	if c.NeedsReplace() {
		args = append(args, "--replace")
	}
	if c.Certificate != nil {
		say(a.errOut, "If it is the right one, trust it with: %s\n", a.command(args...))
		return
	}
	say(a.errOut, "If the fingerprint is right, trust the server with: %s\n", a.command(args...))
}

func fieldOf(err error) string {
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Details != nil {
		return e.Details.Field
	}
	return ""
}

// sayHowToEnterPassword is for an encrypted folder that is a connection already.
func (a *app) sayHowToEnterPassword(ctx context.Context, id string) {
	var c wire.Connection
	if id == "" {
		return
	}
	if _, err := a.call(ctx, http.MethodGet, connectionPath(id, ""), nil, &c); err != nil || c.Type != encrypted {
		return
	}
	change := []string{"connections", "change", id, "--secret", password}
	say(a.errOut, "To enter the password of \"%s\", use: %s\nIf it has a second one, add: --secret %s\n", c.Label, a.command(change...), password2)
}

// sayHowToSignIn names the commands that help after a server or a service has refused a sign-in.
func (a *app) sayHowToSignIn(ctx context.Context, refused error) {
	if e, _ := errors.AsType[*wire.Error](refused); e != nil && e.Details != nil && e.Details.Asked != "" {
		return // the server would take a password for a wrong answer to its question
	}
	var c wire.Connection
	var form wire.Provider
	between := onTheWay(refused)
	if about := cmp.Or(between, a.about); about != "" {
		c, form, _ = a.connection(ctx, about) // without an answer, some general advice has to do
	}
	isKnown := form.Type != ""
	if isAboutClientID(refused) && (!isKnown || usesBrowser(c.Type)) {
		again := a.command("connections", "sign-in", cmp.Or(a.about, "CONNECTION"), "-o", "client_id=ID", "--secret", "client_secret")
		if a.settingUp && a.about == "" { // nothing is saved
			again = "the same command with -o client_id=ID --secret client_secret"
		}
		say(a.errOut, "To sign in with another client ID, use: %s\n", again)
		say(a.errOut, "Leave out --secret client_secret only if the service has given you no secret with the ID.\n")
		if c.Options["client_id"].Value != "" { // or the ID is the one of rclone
			say(a.errOut, "If only the secret is new, leave out -o client_id=ID.\n")
		}
		return
	}
	if !isKnown {
		if !a.settingUp {
			say(a.errOut, "To sign in again to an online service, use: %s\nFor a new password of a server, use: %s\n",
				a.command("connections", "sign-in", "ID"), a.command("connections", "change", "ID", "--secret", "pass"))
		}
		return
	}
	r := a.renewalOf(c, form)
	if r.signIn != "" && !a.settingUp { // or that has just failed
		say(a.errOut, "To sign in, use: %s\n", r.signIn)
	}
	if r.password != "" {
		where := ""
		if between != "" {
			where = " for \"" + c.Label + "\""
		}
		say(a.errOut, "To enter a new password or key%s, use: %s\n", where, r.password)
	}
	if c.Options[keyPassphrase].Set {
		say(a.errOut, "If the key has no passphrase any more, leave %s empty there.\n", keyPassphrase)
	}
	for _, name := range []string{"service_account_file", "box_config_file"} {
		if file := c.Options[name].Value; file != "" {
			say(a.errOut, "This connection signs in with the file %s. If its key is not valid any more, put a new file in its place.\n", file)
		}
	}
	// The user can have given the file a passphrase meanwhile.
	if c.Options["key_file"].Value != "" && !c.Options[keyPassphrase].Set {
		say(a.errOut, "To enter the passphrase of its key file, use: %s\n", a.command("connections", "change", c.ID, "--secret", keyPassphrase))
	}
}

// noValue is the error of askSecret about an empty value.
type noValue struct{ error }

// askSecret reads the value of a secret option: without echo from a terminal,
// otherwise one line from standard input.
func (a *app) askSecret(ctx context.Context, name string) (string, error) {
	value, err := a.readSecret(ctx, name)
	switch {
	case errors.Is(err, io.EOF) || err == nil && value == "" && !a.atTerminal():
		return "", noValue{errors.New("no value for " + name + " on standard input")}
	case err == nil && value == "":
		return "", noValue{errors.New("no value for " + name)}
	}
	return value, err
}

// readSecret is askSecret for a value that can be empty. It returns io.EOF if there is no line any more.
func (a *app) readSecret(ctx context.Context, question string) (string, error) {
	value, err := a.readHidden(ctx, question)
	if err == nil {
		err = checkText(question, value)
	}
	return value, err
}

// checkText refuses a secret that no request can have in it. For people, it says what to do. what names the secret.
func checkText(what, value string) error {
	if utf8.ValidString(value) {
		return nil
	}
	return fmt.Errorf("%s: this is no text in UTF-8, so filebridge cannot take it; if it comes from a file, save that file in UTF-8", what)
}

func (a *app) readHidden(ctx context.Context, question string) (string, error) {
	if !a.atTerminal() {
		return a.readLine(ctx)
	}
	fd := int(a.in.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	say(a.errOut, "%s: ", question)
	value, err := wait(ctx, func() (string, error) {
		b, err := term.ReadPassword(fd)
		return string(b), err
	})
	say(a.errOut, "\n")
	if err != nil {
		// After Ctrl+C the read is still going on and has the echo turned off.
		term.Restore(fd, state)
		return "", err
	}
	return value, nil
}

// line is a line of standard input, or why there is none.
type line struct {
	text string
	// isLate says that only its Enter came after the question that the rest was for. That is not in text, and nobody has answered.
	isLate bool
	err    error
}

// nextLine returns a channel that gets the next line of standard input. A read cannot be interrupted, so
// one that nobody waits for any more goes on and serves the next caller. Whoever takes the line sets
// a.pending to nil.
func (a *app) nextLine() <-chan line {
	if a.pending == nil {
		next := make(chan line, 1)
		a.pending = next
		go func() { next <- a.readTyped() }()
	}
	return a.pending
}

// readLine reads a line of standard input. The last one does not need a line end.
func (a *app) readLine(ctx context.Context) (string, error) {
	for {
		if l := a.readEnter(ctx); !l.isLate {
			return l.text, l.err
		}
	}
}

// readEnter reads a line, and also takes one that is late.
func (a *app) readEnter(ctx context.Context) line {
	select {
	case <-ctx.Done():
		return line{err: ctx.Err()}
	case l := <-a.nextLine():
		a.pending = nil
		return l
	}
}

// longLines lets the user paste a line of any length, until the returned function is called.
func (a *app) longLines() (end func()) {
	restore, err := takeLongLines(int(a.in.Fd()))
	if err != nil {
		return func() {} // most lines are short enough
	}
	a.raw.Add(1)
	return func() {
		a.raw.Add(1)
		restore()
	}
}

// readTyped reads a line, and does the work of the terminal as long as that takes long lines.
func (a *app) readTyped() line {
	question := a.raw.Load()
	isRaw := func() bool { return a.raw.Load()%2 == 1 }
	if !isRaw() {
		text, err := readLine(a.lines)
		return line{text: text, err: err}
	}
	show := func(text string) {
		if isRaw() { // or the terminal shows it again
			_, _ = io.WriteString(a.errOut, text) // say would spell the control characters out
		}
	}
	var typed []rune
	for {
		if a.lines.Buffered() == 0 {
			waitForInput(int(a.in.Fd()))
		}
		key, _, err := a.lines.ReadRune()
		isLate := false
		if now := a.raw.Load(); now != question { // what was typed there without Enter is no part of this answer
			isLate = len(typed) > 0
			typed, question = nil, now
		}
		switch {
		case err != nil:
			return line{text: string(typed), err: err}
		case key == '\n':
			show("\n")
			return line{text: string(typed), isLate: isLate}
		case key == '\x04' && len(typed) == 0: // Ctrl+D
			return line{err: io.EOF}
		case key == '\b' || key == '\x7f': // Backspace
			if len(typed) > 0 {
				typed = typed[:len(typed)-1]
				show("\b \b")
			}
		case !unicode.IsControl(key):
			typed = append(typed, key)
			show(string(key))
		}
	}
}

// readLine reads what somebody has typed, or what another program sends. PowerShell can put a mark for the order of the bytes in front of that, which
// nobody sees and which would be a part of a password.
func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	line = strings.TrimPrefix(line, "\ufeff")
	if errors.Is(err, io.EOF) && line != "" {
		err = nil
	}
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), err
}

// wait runs a read that cannot be interrupted and stops waiting for it when ctx ends.
func wait[T any](ctx context.Context, read func() (T, error)) (T, error) {
	type result struct {
		found T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		found, err := read()
		done <- result{found, err}
	}()
	select {
	case <-ctx.Done():
		return *new(T), ctx.Err()
	case r := <-done:
		return r.found, r.err
	}
}
