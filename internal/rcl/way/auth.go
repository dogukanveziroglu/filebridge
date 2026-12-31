package way

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/env"
	sshagent "github.com/xanzy/ssh-agent"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// ErrAgent is the reason of a sign-in that has ended because nobody has answered at the SSH agent.
var ErrAgent = fmt.Errorf("the SSH agent has not answered: %w", os.ErrDeadlineExceeded)

var (
	errDisk   = fmt.Errorf("the disk does not answer: %w", os.ErrDeadlineExceeded)
	errSilent = fmt.Errorf("it does not answer: %w", os.ErrDeadlineExceeded)
)

// trial is one try to sign in to a server. Each of those that have to answer has a time of its own, so that a person who looks for
// the window of the SSH agent does not take it from the server, and a server that says nothing is found out as fast as without one.
type trial struct {
	ctx      context.Context // ends after the try, or when somebody has taken too long, with that as the cause
	end      context.CancelCauseFunc
	limit    time.Duration
	server   *time.Timer  // ends the try when the server has used up its limit
	forAgent atomic.Int64 // what is left, in nanoseconds; the connections of rclone share one, see Login
	asks     *atomic.Bool // whether it waits for the agent
}

func newTrial(ctx context.Context, limits Limits, asks *atomic.Bool) *trial {
	t := &trial{limit: limits.SignIn, asks: asks}
	t.forAgent.Store(int64(limits.Agent))
	t.ctx, t.end = context.WithCancelCause(ctx)
	t.server = time.AfterFunc(t.limit, func() { t.end(errSilent) })
	return t
}

func (t *trial) close() {
	t.server.Stop()
	t.end(nil)
}

// givesTime starts the clock of the server again, with more time from now on.
func (t *trial) givesTime(limit time.Duration) {
	t.limit = limit
	t.server.Reset(limit)
}

// wait runs fn, which waits for somebody else than the server, and ends the try with late if that takes too long. fn itself can go
// on then: nothing ends the wait for a disk, or on Windows for an agent.
func wait[T any](t *trial, limit time.Duration, late error, fn func() (T, error)) (result T, err error) {
	t.server.Stop()
	defer t.server.Reset(t.limit)
	timer := time.AfterFunc(limit, func() { t.end(late) })
	defer timer.Stop()
	type answer struct {
		result T
		err    error
	}
	answers := make(chan answer, 1)
	go func() {
		result, err := fn()
		answers <- answer{result, err}
	}()
	select {
	case a := <-answers:
		if t.ctx.Err() == nil {
			return a.result, a.err
		}
	case <-t.ctx.Done():
	}
	return result, context.Cause(t.ctx)
}

// ask is wait for the SSH agent.
func ask[T any](t *trial, fn func() (T, error)) (T, error) {
	began := time.Now()
	t.asks.Store(true)
	defer func() {
		t.asks.Store(false)
		t.forAgent.Add(-int64(time.Since(began)))
	}()
	return wait(t, time.Duration(t.forAgent.Load()), ErrAgent, fn)
}

// agentKey is a key in the SSH agent, which can ask a person before each use.
type agentKey struct {
	ssh.AlgorithmSigner
	t *trial
}

func (k agentKey) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	return k.SignWithAlgorithm(rand, data, "")
}

func (k agentKey) SignWithAlgorithm(rand io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	return ask(k.t, func() (*ssh.Signature, error) { return k.AlgorithmSigner.SignWithAlgorithm(rand, data, algorithm) })
}

// conversation is how a login reaches people.
type conversation struct {
	// isKnown says that the server is known to want something of a person, or that one is there. Then the questions of the server come before
	// the password alone, as in ssh: a server that wants a code takes the password for one there.
	isKnown bool
	// hasAsked says that the server has wanted something of a person before.
	hasAsked bool
	// hasPerson reports whether somebody is there who can answer.
	hasPerson func() bool
	// ask returns the answers of a person. asked is the question for everybody else, who hear only that there is one. say shows a text without a question, and waits says that the server waits for something that a person
	// has to do elsewhere.
	ask   func(q Question, asked string) ([]string, error)
	say   func(text string)
	waits func()
	// givesTime gives the server as long as a person needs, if one is there: it can ring a phone and say nothing until somebody has said yes.
	givesTime func()
}

// login is how to sign in to a server.
type login struct {
	conversation
	methods  []ssh.AuthMethod
	password string // or ""
	user     string // whose password it is
	isKeyRefused,
	showsCertificate bool
	partial  int     // how many methods the server has taken as one of several
	askedFor *string // the question that got the password, or nil
	// hasSent says that the password or an answer has gone out as the answer to a question. Nothing goes out a second time then by another
	// method, unless the server has taken it.
	hasSent bool
	end     error    // why nothing else is tried
	asked   string   // the last question that was not about the password
	given   []string // what a person has answered
	// isAsked says that a person had to do something, and hasAnswered that the server has got an answer of one.
	isAsked, hasAnswered bool
}

const (
	byQuestions = "keyboard-interactive"
	byKey       = "publickey"
)

// errRefused is what the library says when the server has refused all that there is. Here it is not asked any more, because that would be
// the same once more.
var errRefused = errors.New("ssh: unable to authenticate, attempted methods [none " + byQuestions + "], no supported methods remain")

// newLogin makes the methods for a sign-in from the options of a connection, as the sftp backend of rclone does it
// (backend/sftp/sftp.go:1392 of rclone 1.76.1), with the same texts for what is wrong. A test compares both. Only the questions of a server get
// other answers: rclone sends the password to each of them.
func newLogin(t *trial, options map[string]string, c conversation) (*login, error) {
	l := &login{conversation: c, user: options["user"]}
	usesAgent, _ := strconv.ParseBool(options["key_use_agent"])
	file, inline, password := env.ShellExpand(options["key_file"]), options["key_pem"], options["pass"]
	isEmpty := password == "" && file == "" && inline == ""
	if isEmpty || usesAgent {
		signers, err := fromAgent(t, file)
		switch {
		case err == nil:
			l.methods = append(l.methods, ssh.PublicKeys(signers...))
		case !isEmpty || !c.isKnown || errors.Is(err, ErrAgent): // else somebody wants to answer all questions of the server
			return nil, err
		}
	}
	if file != "" && !usesAgent || inline != "" {
		key, err := openKey(t, file, inline, options["key_file_pass"])
		if err != nil {
			return nil, err
		}
		signer, err := withCertificate(t, key, options)
		if err != nil {
			return nil, err
		}
		l.showsCertificate = signer != key
		l.methods = append(l.methods, ssh.PublicKeys(signer))
	}
	if password != "" {
		var err error
		if l.password, err = obscure.Reveal(password); err != nil {
			return nil, err
		}
	}
	alone, questions := ssh.Password(l.password), ssh.KeyboardInteractive(l.answer)
	switch {
	case c.isKnown && password != "":
		l.methods = append(l.methods, questions, alone)
	case c.isKnown:
		l.methods = append(l.methods, questions)
	case password != "":
		l.methods = append(l.methods, alone, questions)
	}
	return l, nil
}

// next follows what the server says, and ends the sign-in as soon as another method can only do harm. It returns nil to go on with methods.
func (l *login) next(so *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
	if l.end != nil {
		return nil, l.end
	}
	l.isKeyRefused = slices.Contains(so.TriedMethods, byKey)
	if taken := len(so.PartialSuccessMethods); taken > l.partial {
		l.partial, l.hasSent, l.askedFor = taken, false, nil
	}
	mayAsk := slices.Contains(so.AllowedMethods, byQuestions) && !slices.Contains(so.TriedMethods, byQuestions)
	if mayAsk {
		l.givesTime() // some ring as soon as their questions could begin
	}
	switch {
	case l.isKnown && l.hasSent && !mayAsk:
		return nil, errRefused // the password alone would be the same one once more
	case l.isKnown || l.password != "":
		return nil, nil
	case mayAsk && (l.partial > 0 || !slices.Contains(so.AllowedMethods, byKey)):
		// It has taken the key and wants more, or it wants no key at all. Without this, all that it says is that there is no other way.
		return ssh.KeyboardInteractive(l.answer), nil
	}
	return nil, nil
}

// answer answers the questions of a server: the password where it is certainly the right thing, see isForPassword, and a person for the rest.
func (l *login) answer(name, instruction string, questions []string, echos []bool) (answers []string, err error) {
	defer func() { l.end = cmp.Or(l.end, err) }()
	name, instruction = shown(name), shown(instruction)
	around := strings.TrimSpace(name + "\n" + instruction)
	if len(questions) == 0 {
		if around != "" {
			l.say(around)
			if l.hasAsked || has(strings.ToLower(around), phoneWords) { // the first can say that in any language
				l.isAsked = true
				l.waits()
			}
		}
		return nil, nil
	}
	if len(questions) > mostPrompts {
		return nil, fmt.Errorf("the server asks %d questions at once", len(questions))
	}
	answers = make([]string, len(questions))
	q, at := Question{Name: name, Instruction: instruction}, []int{}
	for i, text := range questions {
		p := Prompt{Text: shown(text), Echo: echos[i]}
		if l.password != "" && l.askedFor == nil && isForPassword(p, around, l.user) {
			answers[i], l.askedFor = l.password, &p.Text
			continue
		}
		if l.askedFor != nil && *l.askedFor == p.Text && !l.hasPerson() {
			return nil, errRefused // the same question again is how many servers say that the password is wrong
		}
		if l.password == "" && isForPassword(p, around, l.user) && !l.hasPerson() {
			return nil, errMore // it can be saved with the connection, and then nobody has to be there
		}
		q.Prompts, at = append(q.Prompts, p), append(at, i)
	}
	if len(at) > 0 {
		if l.showsCertificate && l.isKeyRefused {
			return nil, errKeyRefused // the key alone comes next, see Server.SignIn, and nobody has to answer twice
		}
		l.asked = q.Prompts[0].Text
		// A server can repeat an answer in its next question, such as "123456 is wrong". Errors have that question, and get into the database.
		if slices.ContainsFunc(l.given, func(given string) bool { return len(given) > 3 && strings.Contains(l.asked, given) }) {
			l.asked = ""
		}
		got, err := l.ask(q, l.asked)
		if err != nil {
			return nil, err
		}
		l.given = append(l.given, got...)
		for i, answer := range got {
			answers[at[i]] = answer
		}
		l.isAsked, l.hasAnswered = true, true
	} else {
		l.givesTime() // that was the password, and the second step comes after it
	}
	l.hasSent = true
	return answers, nil
}

// errMore is for a server that asks for the password after the key, and the connection has none.
var errMore = errors.New("ssh: unable to authenticate, the server wants a password too")

// errKeyRefused is what the library says when a key was refused and nothing else was tried.
var errKeyRefused = errors.New("ssh: unable to authenticate, attempted methods [none " + byKey + "], no supported methods remain")

// Login returns how to sign in to a server for rclone, which has nobody at hand: with the same methods as newLogin, each of them as often as
// rclone needs a connection. If the server wants something that only a person has, asks gets its question, the server gets no answer, and the
// error is ErrAsks.
func Login(options map[string]string, asks func(question string)) (methods []ssh.AuthMethod, next ssh.ClientAuthCallback, err error) {
	// Nothing ends the SSH agent, as in rclone: the next connection needs its key too.
	const forEver = 1 << 62
	t := newTrial(context.Background(), Limits{SignIn: forEver, Agent: forEver}, new(atomic.Bool))
	nobody := conversation{hasPerson: func() bool { return false }, say: func(string) {}, waits: func() {}, givesTime: func() {}}
	l, err := newLogin(t, options, nobody)
	if err != nil {
		t.close()
		return nil, nil, err
	}
	methods = l.methods
	if l.password != "" {
		methods = methods[:len(methods)-1] // that comes from next, because it has a new memory each time
	}
	return methods, func(so *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
		can := func(method string) bool {
			return slices.Contains(so.AllowedMethods, method) && !slices.Contains(so.TriedMethods, method)
		}
		switch {
		case !can(byQuestions):
			return nil, nil
		case l.password != "":
			if can("password") || len(methods) > 1 && can(byKey) {
				return nil, nil
			}
		case len(so.PartialSuccessMethods) == 0 && slices.Contains(so.AllowedMethods, byKey): // see login.next
			return nil, nil
		}
		return questions(l.password, l.user, asks), nil
	}, nil
}

// questions answers those of one sign-in without a person.
func questions(password, user string, asks func(question string)) ssh.AuthMethod {
	l := &login{password: password, user: user}
	l.conversation = conversation{
		hasPerson: func() bool { return false },
		say:       func(string) {},
		waits:     func() { l.end = ErrAsks },
		givesTime: func() {},
		ask:       func(Question, string) ([]string, error) { return nil, ErrAsks },
	}
	return ssh.KeyboardInteractive(func(name, instruction string, questions []string, echos []bool) ([]string, error) {
		answers, err := l.answer(name, instruction, questions, echos)
		if errors.Is(l.end, ErrAsks) {
			asks(cmp.Or(l.asked, shown(instruction)))
			return nil, ErrAsks
		}
		return answers, err
	})
}

// fromAgent returns all keys of the SSH agent, or only the one whose public half belongs to file.
func fromAgent(t *trial, file string) ([]ssh.Signer, error) {
	client, err := ask(t, func() (agent.Agent, error) {
		client, conn, err := sshagent.New()
		if conn != nil { // on Windows there is none
			context.AfterFunc(t.ctx, func() { _ = conn.Close() })
		}
		return client, err
	})
	if err != nil {
		return nil, fmt.Errorf("couldn't connect to ssh-agent: %w", err)
	}
	signers, err := ask(t, client.Signers)
	if err != nil {
		return nil, fmt.Errorf("couldn't read ssh agent signers: %w", err)
	}
	for i, signer := range signers {
		if signer, ok := signer.(ssh.AlgorithmSigner); ok { // all of them are
			signers[i] = agentKey{signer, t}
		}
	}
	if file == "" {
		return signers, nil
	}
	public, err := t.readFile(file + ".pub")
	if errors.Is(err, os.ErrNotExist) {
		public, err = t.readFile(file)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read public key file: %w", err)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(public)
	if err != nil {
		return nil, fmt.Errorf("failed to parse public key file: %w", err)
	}
	for _, signer := range signers {
		if bytes.Equal(key.Marshal(), signer.PublicKey().Marshal()) {
			return []ssh.Signer{signer}, nil
		}
	}
	return nil, errors.New("private key not found in the ssh-agent")
}

func openKey(t *trial, file, inline, passphrase string) (signer ssh.Signer, err error) {
	var key []byte
	if inline != "" {
		plain, err := strconv.Unquote(`"` + inline + `"`)
		if err != nil {
			return nil, fmt.Errorf("pem key not formatted properly: %w", err)
		}
		key = []byte(plain)
	} else if key, err = t.readFile(file); err != nil {
		return nil, fmt.Errorf("failed to read private key file: %w", err)
	}
	if passphrase != "" {
		if passphrase, err = obscure.Reveal(passphrase); err != nil {
			return nil, err
		}
	}
	if passphrase == "" {
		signer, err = ssh.ParsePrivateKey(key)
	} else {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(key, []byte(passphrase))
	}
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key file: %w", err)
	}
	return signer, nil
}

// withCertificate returns the key with the certificate in the options, or as it is if there is none.
func withCertificate(t *trial, key ssh.Signer, options map[string]string) (ssh.Signer, error) {
	content, file := []byte(options["pubkey"]), env.ShellExpand(options["pubkey_file"])
	if len(content) == 0 && file == "" {
		return key, nil
	}
	if len(content) == 0 {
		var err error
		if content, err = t.readFile(file); err != nil {
			return nil, fmt.Errorf("unable to read cert file: %w", err)
		}
	}
	public, _, _, _, err := ssh.ParseAuthorizedKey(content)
	if err != nil {
		return nil, fmt.Errorf("unable to parse cert file: %w", err)
	}
	certificate, ok := public.(*ssh.Certificate)
	if !ok {
		return nil, errors.New("public key provided is not a certificate")
	}
	signer, err := ssh.NewCertSigner(certificate, key)
	if err != nil {
		return nil, fmt.Errorf("error generating cert signer: %w", err)
	}
	return signer, nil
}

// readFile reads a file, and gives up if its disk does not answer.
func (t *trial) readFile(path string) ([]byte, error) {
	read := readFile
	return wait(t, t.limit, errDisk, func() ([]byte, error) { return read(path) })
}

// readFile reads a usual file. A pipe or a device could hold up the sign-in for ever. A test replaces it by a disk that does not answer.
var readFile = func(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("this is no usual file")
	}
	return os.ReadFile(path)
}
