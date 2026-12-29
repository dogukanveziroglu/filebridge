package way

import (
	"bytes"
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
	server   *time.Timer   // ends the try when the server has used up its limit
	forAgent time.Duration // what is left
	asks     *atomic.Bool  // whether it waits for the agent
}

func newTrial(ctx context.Context, limits Limits, asks *atomic.Bool) *trial {
	t := &trial{limit: limits.SignIn, forAgent: limits.Agent, asks: asks}
	t.ctx, t.end = context.WithCancelCause(ctx)
	t.server = time.AfterFunc(t.limit, func() { t.end(errSilent) })
	return t
}

func (t *trial) close() {
	t.server.Stop()
	t.end(nil)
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
		t.forAgent -= time.Since(began)
	}()
	return wait(t, t.forAgent, ErrAgent, fn)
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

// login is how to sign in to a server.
type login struct {
	methods []ssh.AuthMethod
	// next picks the method after those that the server has seen, or returns nil to go on with methods.
	next  func(*ssh.ClientAuthContext) (ssh.AuthMethod, error)
	asked string // a question of the server that is not about a password
}

// newLogin makes the methods for a sign-in from the options of a connection, as the sftp backend of rclone does it
// (backend/sftp/sftp.go:1392 of rclone 1.76.1), with the same texts for what is wrong. A test compares both.
func newLogin(t *trial, options map[string]string) (*login, error) {
	l := &login{}
	usesAgent, _ := strconv.ParseBool(options["key_use_agent"])
	file, inline, password := env.ShellExpand(options["key_file"]), options["key_pem"], options["pass"]
	if password == "" && file == "" && inline == "" || usesAgent {
		signers, err := fromAgent(t, file)
		if err != nil {
			return nil, err
		}
		l.methods = append(l.methods, ssh.PublicKeys(signers...))
	}
	if file != "" && !usesAgent || inline != "" {
		signer, err := openKey(t, file, inline, options["key_file_pass"])
		if err != nil {
			return nil, err
		}
		if signer, err = withCertificate(t, signer, options); err != nil {
			return nil, err
		}
		l.methods = append(l.methods, ssh.PublicKeys(signer))
	}
	if password != "" {
		plain, err := obscure.Reveal(password)
		if err != nil {
			return nil, err
		}
		l.methods = append(l.methods, ssh.Password(plain), ssh.KeyboardInteractive(
			func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i, question := range questions {
					answers[i] = plain
					l.note(question)
				}
				return answers, nil
			}))
	} else {
		l.next = l.listen
	}
	return l, nil
}

// note keeps a question that a password does not answer, such as "Verification code:" or "One-time password (OATH) for `me':".
func (l *login) note(question string) {
	says := func(word string) bool { return strings.Contains(strings.ToLower(question), word) }
	if !says("password") || says("one-time") || says("one time") || says("otp") || says("code") {
		l.asked = strings.TrimSpace(question)
	}
}

// listen finds out what a server asks that has taken the key and wants more, such as a one-time code. Without that, all that it says
// is that the key alone is not enough. Nobody can answer here, so it gets nothing that could count as a wrong answer.
func (l *login) listen(so *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
	const questions = "keyboard-interactive"
	if len(so.PartialSuccessMethods) == 0 || !slices.Contains(so.AllowedMethods, questions) || slices.Contains(so.TriedMethods, questions) {
		return nil, nil
	}
	return ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
		if len(questions) == 0 {
			return nil, nil // only a text for people
		}
		l.note(questions[0])
		return nil, errors.New("ssh: unable to authenticate, the server wants more than the key")
	}), nil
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
