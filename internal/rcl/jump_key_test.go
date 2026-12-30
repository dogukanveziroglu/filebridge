//go:build unix

package rcl

import (
	"context"
	"encoding/pem"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// The sftp backend of rclone and the ways make their methods to sign in from the same options, in two places. Whatever somebody has
// entered, a server that works directly works on the way to another one too, and the other way round.
func TestSameSignInOnTheWay(t *testing.T) {
	key, stranger := newUserKey(t), newUserKey(t)
	cert, _ := key.certificate(t, testssh.User)
	certFile := filepath.Join(t.TempDir(), "id-cert.pub")
	if err := os.WriteFile(certFile, ssh.MarshalAuthorizedKey(cert), 0o600); err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key.private, "")
	if err != nil {
		t.Fatal(err)
	}
	inline := strings.Trim(strconv.Quote(string(pem.EncodeToMemory(block))), `"`)
	open, locked := key.file(t, ""), key.file(t, "open sesame")
	right, wrong := obscure.MustObscure("open sesame"), obscure.MustObscure("open seasme")

	type choice struct {
		name    string
		options map[string]string
	}
	passwords := []choice{
		{"no-password", nil},
		{"password", map[string]string{"pass": obscure.MustObscure(testssh.Password)}},
		{"wrong-password", map[string]string{"pass": wrong}},
	}
	keys := []choice{
		{"no-key", nil},
		{"key", map[string]string{"key_file": open}},
		{"inline", map[string]string{"key_pem": inline}},
		{"locked", map[string]string{"key_file": locked, "key_file_pass": right}},
		{"locked-wrong", map[string]string{"key_file": locked, "key_file_pass": wrong}},
		{"key-in-agent", map[string]string{"key_file": open, "key_use_agent": "true"}},
		{"gone", map[string]string{"key_file": "/gone"}},
	}
	certificates := []choice{
		{"no-certificate", nil},
		{"certificate", map[string]string{"pubkey_file": certFile}},
		{"certificate-gone", map[string]string{"pubkey_file": "/gone"}},
	}
	servers := []struct {
		name   string
		config testssh.Config
	}{
		{"takes-password", testssh.Config{}},
		{"asks", testssh.Config{Asks: "Password: "}},
		{"knows-key", testssh.Config{AuthorizedKey: key.signer.PublicKey(), Asks: "Password: "}},
		{"knows-certificate", testssh.Config{AuthorizedKey: cert}},
	}
	for _, agent := range []struct {
		name string
		keys []userKey // nil for none
	}{{"no-agent", nil}, {"agent", []userKey{stranger, key}}, {"other-agent", []userKey{stranger}}} {
		t.Run(agent.name, func(t *testing.T) {
			t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "nobody"))
			if agent.keys != nil {
				startAgent(t, agent.keys...)
			}
			r, s := testRuntime(t, nil)
			var works atomic.Int32
			var all sync.WaitGroup
			atOnce := make(chan struct{}, 16) // rclone waits a while before it tries again, and tries often
			for _, one := range servers {
				server := trustedServer(t, s, "c_"+one.name, one.config)
				base := server.Options()
				delete(base, "pass")
				for _, password := range passwords {
					for _, key := range keys {
						for _, certificate := range certificates {
							if certificate.options != nil && key.name != "key" && key.name != "inline" {
								continue // the same code, and the guard has a test of its own
							}
							if key.options["key_file_pass"] != "" && agent.keys != nil {
								continue // opening a locked key takes long, and has nothing to do with the agent
							}
							name := strings.Join([]string{one.name, password.name, key.name, certificate.name}, "-")
							options := maps.Clone(base)
							for _, more := range []choice{password, key, certificate} {
								maps.Copy(options, more.options)
							}
							atOnce <- struct{}{}
							all.Go(func() {
								defer func() { <-atOnce }()
								_, direct := r.List(t.Context(), s.add("c_direct-"+name, "sftp", options), "")
								onTheWay := openOnly(r, s.add("c_way-"+name, onlyAWay, options))
								if direct == nil {
									works.Add(1)
								}
								if (direct == nil) != (onTheWay == nil) || direct != nil && wire.CodeOf(direct) != wire.CodeOf(onTheWay) {
									t.Errorf("%s:\n directly:   %v\n on the way: %v", name, direct, onTheWay)
								}
							})
						}
					}
				}
			}
			all.Wait()
			if works.Load() == 0 {
				t.Error("nothing works, so nothing was compared")
			}
		})
	}
}

// Whoever repairs the sign-in at the server itself, and not in the connection, does not wait for the end of the refusal either.
func TestRepairedOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	key := newUserKey(t)
	path := key.file(t, "")
	first := gate(t, s, "c_first", testssh.Config{AuthorizedKey: key.signer.PublicKey()})
	options := first.Options()
	delete(options, "pass")
	options["key_file"] = path
	s.add("c_first", "sftp", options)
	behind(t, s, "c_target", "c_first", first)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	other, err := os.ReadFile(newUserKey(t).file(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, other, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err = listNames(t, r, "c_target")
		wantCode(t, err, wire.CodeRemoteAuthFailed)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := openOnly(r, "c_first"); err != nil {
		t.Fatal(err)
	}
	wantFile(t, r, "c_target")
}

// The same with a certificate that cannot be used: the first try does not get as far as the server, and the second one is refused.
func TestRefusedWithoutItsCertificateOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	for name, value := range map[string]string{"pass": obscure.MustObscure("wrong"), "key_file": newUserKey(t).file(t, ""), "pubkey_file": "/gone"} {
		_ = s.SetOption("c_first", name, value)
	}
	behind(t, s, "c_target", "c_first", first)
	c, _ := s.Connection("c_target")
	for _, id := range []string{"c_target", s.add("c_other", "sftp", c.Options)} {
		_, err := listNames(t, r, id)
		if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "its certificate cannot be used") {
			t.Errorf("%s: %s", id, e.Message)
		}
	}
	if n := first.WrongPasswords(); n != 1 {
		t.Errorf("%d wrong passwords at the server on the way, want 1", n)
	}
}

// If a server on the way refuses the key from now on, that is no reason to doubt the certificate of the server behind it.
func TestRefusedOnTheWayToACertificate(t *testing.T) {
	r, s := testRuntime(t, nil)
	key, other := newUserKey(t), newUserKey(t)
	cert, _ := key.certificate(t, testssh.User)
	certFile := filepath.Join(t.TempDir(), "id-cert.pub")
	if err := os.WriteFile(certFile, ssh.MarshalAuthorizedKey(cert), 0o600); err != nil {
		t.Fatal(err)
	}
	withKey := func(id string, more map[string]string) {
		c, _ := s.Connection(id)
		options := maps.Clone(c.Options)
		delete(options, "pass")
		maps.Copy(options, more)
		s.add(id, "sftp", options)
	}
	first := gate(t, s, "c_first", testssh.Config{AuthorizedKey: other.signer.PublicKey()})
	withKey("c_first", map[string]string{"key_file": other.file(t, "")})
	target := behind(t, s, "c_target", "c_first", first)
	target.SetAuthorizedKey(cert)
	withKey("c_target", map[string]string{"key_file": key.file(t, ""), "pubkey_file": certFile})
	wantFile(t, r, "c_target")

	first.SetAuthorizedKey(nil)
	first.DropConnections()
	eventually(t, "the connections to end", func() bool { return first.OpenConnections() == 0 && target.OpenConnections() == 0 })
	err := r.use(t.Context(), "c_target", func(ctx context.Context, f fs.Fs) error {
		_, err := f.List(ctx, "")
		if err != nil && !strings.Contains(err.Error(), "socks connect") { // rclone finds out that the connection is gone
			_, err = f.List(ctx, "")
		}
		return err
	})
	if e := wantCode(t, err, wire.CodeRemoteAuthFailed); e.Details == nil || e.Details.Connection != "c_first" {
		t.Errorf("%v, %+v", e, e.Details)
	}
}

// Two servers have the same address, each behind another one. What one of them says about a certificate is nothing about the other.
func TestCertificateAtTwoServersWithOneAddress(t *testing.T) {
	r, s := testRuntime(t, nil)
	key := newUserKey(t)
	cert, _ := key.certificate(t, testssh.User)
	certFile := filepath.Join(t.TempDir(), "id-cert.pub")
	if err := os.WriteFile(certFile, ssh.MarshalAuthorizedKey(cert), 0o600); err != nil {
		t.Fatal(err)
	}
	options := map[string]string{"host": "gate.example", "user": testssh.User, "key_file": key.file(t, ""), "pubkey_file": certFile}
	var servers []*testssh.Server
	for id, known := range []ssh.PublicKey{key.signer.PublicKey(), cert} {
		server := testssh.Start(t, testssh.Config{AuthorizedKey: known})
		outer := gate(t, s, "c_outer"+strconv.Itoa(id), testssh.Config{Forward: func(string) (string, error) { return server.Addr(), nil }})
		options := maps.Clone(options)
		options[jumpOption] = "c_outer" + strconv.Itoa(id)
		way := s.add("c_way"+strconv.Itoa(id), onlyAWay, options)
		c := wantChallenge(t, openOnly(r, way))
		if c.Address != "gate.example:22 via "+outer.Addr() {
			t.Fatalf("the question is about %s", c.Address)
		}
		if err := r.Answer(t.Context(), c.ID, false); err != nil {
			t.Fatal(err)
		}
		if err := openOnly(r, way); err != nil {
			t.Fatal(err)
		}
		servers = append(servers, server)
	}
	if one, other := servers[0].RefusedKeys(), servers[1].RefusedKeys(); one != 1 || other != 0 {
		t.Errorf("the server with the key has refused %d, want 1, and the one with the certificate %d, want 0", one, other)
	}
}

// A server that has taken the key and asks for a code too. Its question is in the error, and it gets no answer.
func TestCodeAfterTheKeyOnTheWay(t *testing.T) {
	for question, want := range map[string]string{
		"Verification code: ":                     `the jump server "c_first" refused the sign-in; it has asked "Verification code:", which filebridge cannot answer yet`,
		"tester@gate Password: ":                  `the jump server "c_first" refused the sign-in: `, // that can be entered
		"One-time password (OATH) for `tester': ": "it has asked \"One-time password (OATH) for `tester':\", which filebridge cannot answer yet",
	} {
		r, s := testRuntime(t, nil)
		key := newUserKey(t)
		first := gate(t, s, "c_first", testssh.Config{AuthorizedKey: key.signer.PublicKey(), AsksMore: question})
		behind(t, s, "c_target", "c_first", first)
		c, _ := s.Connection("c_first")
		options := maps.Clone(c.Options)
		delete(options, "pass")
		options["key_file"] = key.file(t, "")
		s.add("c_first", onlyAWay, options)
		for range 2 {
			_, err := listNames(t, r, "c_target")
			isCode := !strings.Contains(question, "Password")
			if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, want) || e.Details == nil || e.Details.Connection != "c_first" || (e.Details.Asked != "") != isCode {
				t.Errorf("%s: %s, %+v", question, e.Message, e.Details)
			}
		}
		if n := first.Connections(); n != 1 {
			t.Errorf("%s: %d connections, want 1", question, n)
		}
		if err := r.Edit("c_first", nil, withOptions(map[string]string{"pass": obscure.MustObscure(testssh.Password)})); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(question, "Password") {
			wantFile(t, r, "c_target")
		}
		_ = r.Close(t.Context())
	}
}

// Some servers put their terms of use in front of the question. The queue writes the error down for each transfer that waits, so all of it
// has a limit.
func TestLongQuestionOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	key := newUserKey(t)
	first := gate(t, s, "c_first", testssh.Config{AuthorizedKey: key.signer.PublicKey(), AsksMore: strings.Repeat("Terms of use, please read. ", 1000) + "Code: "})
	behind(t, s, "c_target", "c_first", first)
	c, _ := s.Connection("c_first")
	options := maps.Clone(c.Options)
	delete(options, "pass")
	options["key_file"] = key.file(t, "")
	s.add("c_first", onlyAWay, options)
	_, err := listNames(t, r, "c_target")
	e := wantCode(t, err, wire.CodeRemoteAuthFailed)
	const limit = 2500
	if e.Details == nil || !strings.HasSuffix(e.Details.Asked, "Code:") || len(e.Details.Asked) > limit || len(e.Message) > limit {
		t.Errorf("%d bytes of text: %s, %+v", len(e.Message), e.Message, e.Details)
	}
}

// A server can repeat a password in its question, also so often that a part of it would be left where a long text is cut. Clients show the
// question, and the queue writes it down.
func TestSecretInAQuestionOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	key := newUserKey(t)
	first := gate(t, s, "c_first", testssh.Config{AuthorizedKey: key.signer.PublicKey(), AsksMore: strings.Repeat(testssh.Password+" ", 1000) + "Code: "})
	behind(t, s, "c_target", "c_first", first) // this one has the password
	c, _ := s.Connection("c_first")
	options := maps.Clone(c.Options)
	delete(options, "pass")
	options["key_file"] = key.file(t, "")
	s.add("c_first", onlyAWay, options)
	_, err := listNames(t, r, "c_target")
	e := wantCode(t, err, wire.CodeRemoteAuthFailed)
	if e.Details == nil || !strings.HasSuffix(e.Details.Asked, "[redacted] Code:") {
		t.Fatalf("got %+v", e.Details)
	}
	for _, text := range []string{e.Message, e.Details.Asked} {
		if strings.Contains(text, testssh.Password[:5]) || strings.Contains(text, testssh.Password[len(testssh.Password)-5:]) {
			t.Errorf("the password is in %s", text)
		}
	}
}

// An SSH agent waits for somebody who is not there. Whoever cannot wait any longer gets to know that, also after several others, and
// the engine ends all the same.
func TestAgentThatWaitsOnTheWay(t *testing.T) {
	withMoreTime(t, 300*time.Millisecond, func(t *testing.T, limit time.Duration) error { // to get to the agent needs a part of it
		r, s := testRuntime(t, func(l *limits) { l.call = limit })
		socket := testssh.Socket(t)
		l, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		t.Setenv("SSH_AUTH_SOCK", socket)
		var asked atomic.Int32
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				asked.Add(1)
				defer c.Close()
			}
		}()
		first := gate(t, s, "c_first", testssh.Config{})
		behind(t, s, "c_target", "c_first", first)
		c, _ := s.Connection("c_first")
		options := maps.Clone(c.Options)
		options["key_use_agent"] = "true"
		s.add("c_first", onlyAWay, options)
		for range maxAbandoned + 2 {
			_, err := listNames(t, r, "c_target")
			if asked.Load() == 0 {
				return fmt.Errorf("nobody has asked the agent: %w", err)
			}
			if e := wantCode(t, err, wire.CodeRemoteUnreachable); e.Details == nil || e.Details.Connection != "c_first" || !strings.Contains(e.Message, `cannot sign in to the jump server "c_first": unlock the SSH agent`) {
				t.Errorf("%s, %+v", e.Message, e.Details)
			}
		}
		if e := wantCode(t, openOnly(r, "c_first"), wire.CodeRemoteUnreachable); e.Details != nil || !strings.Contains(e.Message, "unlock the SSH agent") {
			t.Errorf("a check: %s, %+v", e.Message, e.Details)
		}
		if n := asked.Load(); n != 1 {
			t.Errorf("the agent was asked %d times", n)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		if err := r.Close(ctx); err != nil {
			t.Error(err)
		}
		return nil
	})
}

// person is an SSH agent with somebody who answers at once, or, while isAway, only after back is closed.
type person struct {
	agent.Agent
	isAway atomic.Bool
	back   chan struct{}
	asked  atomic.Int32
}

func (p *person) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	p.asked.Add(1)
	if p.isAway.Load() {
		<-p.back
	}
	return p.Agent.(agent.ExtendedAgent).SignWithFlags(key, data, flags)
}

func (p *person) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return p.SignWithFlags(key, data, 0)
}

func (p *person) Extension(string, []byte) ([]byte, error) { return nil, agent.ErrExtensionUnsupported }

// gateOfPerson starts a person and the server c_first, which signs in with the key of that agent.
func gateOfPerson(t *testing.T, s *fakeStore) (*person, *testssh.Server) {
	t.Helper()
	key := newUserKey(t)
	p := &person{Agent: startAgent(t, key), back: make(chan struct{})}
	socket := testssh.Socket(t)
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	t.Setenv("SSH_AUTH_SOCK", socket)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = agent.ServeAgent(p, c)
			}()
		}
	}()
	first := gate(t, s, "c_first", testssh.Config{AuthorizedKey: key.signer.PublicKey()})
	c, _ := s.Connection("c_first")
	options := maps.Clone(c.Options)
	delete(options, "pass")
	options["key_use_agent"] = "true"
	s.add("c_first", onlyAWay, options)
	return p, first
}

// The way is lost while something behind it is open, and the new sign-in waits for somebody at the SSH agent. Every call says so,
// also the first one, and the engine ends all the same.
func TestAgentThatWaitsForALostWay(t *testing.T) {
	withMoreTime(t, time.Second, func(t *testing.T, limit time.Duration) error { // to get to the agent needs a part of it
		r, s := testRuntime(t, func(l *limits) { l.call = limit })
		p, first := gateOfPerson(t, s)
		behind(t, s, "c_target", "c_first", first)
		openInTime(t, r, "c_target")
		p.isAway.Store(true)
		defer close(p.back)
		before := p.asked.Load()
		first.DropConnections()
		for n := range 3 {
			_, err := listNames(t, r, "c_target")
			if p.asked.Load() == before {
				return fmt.Errorf("nobody has asked the agent: %w", err)
			}
			if e := wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(e.Message, "unlock the SSH agent") {
				t.Errorf("call %d: %s", n+1, e.Message)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		if err := r.Close(ctx); err != nil {
			t.Error(err)
		}
		return nil
	})
}

// Somebody at the SSH agent answers after several calls have given up. The server behind gets its password from the call that still
// waits, and not from each of them: a few wrong ones at once can lock an account.
func TestAgentThatAnswersLate(t *testing.T) {
	withMoreTime(t, time.Second, func(t *testing.T, limit time.Duration) error { // to get to the agent needs a part of it
		r, s := testRuntime(t, func(l *limits) { l.call = limit })
		p, first := gateOfPerson(t, s)
		target := behind(t, s, "c_target", "c_first", first)
		_ = s.SetOption("c_target", "pass", obscure.MustObscure("wrong"))
		p.isAway.Store(true)
		answer := sync.OnceFunc(func() { close(p.back) })
		defer answer()
		for range 2 {
			_, err := listNames(t, r, "c_target")
			if p.asked.Load() == 0 {
				return fmt.Errorf("nobody has asked the agent: %w", err)
			}
			wantCode(t, err, wire.CodeRemoteUnreachable)
		}
		r.limits.call = time.Minute
		ended := make(chan error, 1)
		go func() {
			_, err := listNames(t, r, "c_target")
			ended <- err
		}()
		time.Sleep(100 * time.Millisecond) // the third one waits for the agent too
		answer()
		wantCode(t, <-ended, wire.CodeRemoteAuthFailed)
		eventually(t, "the attempts that nobody waits for to end", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return !slices.ContainsFunc(slices.Collect(maps.Values(r.generations)), func(g *generation) bool { return len(g.abandoned) > 0 })
		})
		if n := target.WrongPasswords(); n != 1 || p.asked.Load() != 1 {
			t.Errorf("the server got the wrong password %d times, and the agent was asked %d times", n, p.asked.Load())
		}
		return nil
	})
}
