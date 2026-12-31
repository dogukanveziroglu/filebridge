package rcl

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/way"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
)

// gate starts a server that leads to others, with a connection to it.
func gate(t *testing.T, s *fakeStore, id string, config testssh.Config) *testssh.Server {
	t.Helper()
	if config.Forward == nil {
		config.Forward = testssh.Anywhere
	}
	return trustedServer(t, s, id, config)
}

// behind starts a server that is reached through the connection jump, and trusts it there. via are the addresses of the servers on
// the way, from the outside in.
func behind(t *testing.T, s *fakeStore, id, jump string, via ...*testssh.Server) *testssh.Server {
	t.Helper()
	return behindWith(t, s, id, jump, testssh.Config{}, via...)
}

func behindWith(t *testing.T, s *fakeStore, id, jump string, config testssh.Config, via ...*testssh.Server) *testssh.Server {
	t.Helper()
	server := trustedServer(t, s, id, config)
	key, _, _ := s.TrustedKey(server.Addr())
	key.Address = addressBehind(server, via...)
	_ = s.Trust(key)
	_ = s.SetOption(id, jumpOption, jump)
	server.WriteFile("/hello.txt", "hello")
	return server
}

// addressBehind is the address in the store of a server behind others.
func addressBehind(server *testssh.Server, via ...*testssh.Server) string {
	address := server.Addr()
	for _, one := range slices.Backward(via) {
		address += " via " + one.Addr()
	}
	return address
}

func listNames(t *testing.T, r *Runtime, id string) (string, error) {
	t.Helper()
	l, err := r.List(t.Context(), id, "")
	var names []string
	for _, e := range l.Entries {
		names = append(names, e.Name)
	}
	return strings.Join(names, " "), err
}

func wantFile(t *testing.T, r *Runtime, id string) {
	t.Helper()
	if names, err := listNames(t, r, id); err != nil || names != "hello.txt" {
		t.Fatalf("%s: names %q, error %v", id, names, err)
	}
}

// listAgain is listNames for a test in which a server on the way counts as lost after less than a second without an answer. A healthy
// one can need longer on a slow computer, and then this asks again. What it does not take is the time limit of the call. After a failure
// of the test, one answer is enough: without the end of a lost way, each try takes long.
func listAgain(t *testing.T, r *Runtime, id string) (names string, err error) {
	t.Helper()
	for range 20 {
		if names, err = listNames(t, r, id); t.Failed() || wire.CodeOf(err) != wire.CodeRemoteUnreachable {
			break
		}
	}
	return names, err
}

// readAll reads a file as a copy does, and calls halfway in the middle of that, or after the first MiB.
func readAll(r *Runtime, id, path string, halfway func()) (content string, err error) {
	err = r.Use(context.Background(), []string{id}, func(ctx context.Context, b []*Backend) error {
		o, err := b[0].Fs.NewObject(ctx, path)
		if err != nil {
			return err
		}
		in, err := o.Open(ctx)
		if err != nil {
			return err
		}
		defer in.Close()
		var all strings.Builder
		if halfway != nil {
			if _, err := io.CopyN(&all, in, min(o.Size()/2, 1<<20)); err != nil {
				return fmt.Errorf("before the middle: %w", err)
			}
			halfway()
		}
		_, err = io.Copy(&all, in)
		content = all.String()
		return err
	})
	return content, err
}

// One question after the other, from the outside in, and no server gets as much as a user name before its own.
func TestQuestionsOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	config := testssh.Config{Forward: testssh.Anywhere}
	first, second, target := testssh.Start(t, config), testssh.Start(t, config), testssh.Start(t, testssh.Config{})
	target.WriteFile("/hello.txt", "hello")
	s.addSFTP("c_first", first)
	options := second.Options()
	options["pass"], options[jumpOption] = obscure.MustObscure(options["pass"]), "c_first"
	s.add("c_second", onlyAWay, options)
	s.addSFTP("c_target", target)
	_ = s.SetOption("c_target", jumpOption, "c_second")
	firstHop := wire.Hop{Connection: "c_first", Label: "c_first", Address: first.Addr()}
	secondHop := wire.Hop{Connection: "c_second", Label: "c_second", Address: second.Addr()}

	for _, step := range []struct {
		server  *testssh.Server
		address string
		about   string // the connection that the question is about, if it is another one
		via     []wire.Hop
	}{
		{first, first.Addr(), "c_first", nil},
		{second, addressBehind(second, first), "c_second", []wire.Hop{firstHop}},
		{target, addressBehind(target, first, second), "", []wire.Hop{firstHop, secondHop}},
	} {
		_, err := listNames(t, r, "c_target")
		c := wantChallenge(t, err)
		if c.Address != step.address || !slices.Equal(c.Via, step.via) {
			t.Errorf("the question is about %q via %v, want %q via %v", c.Address, c.Via, step.address, step.via)
		}
		if got := wantCode(t, err, wire.CodeTrustRequired).Details.Connection; got != step.about {
			t.Errorf("the question is about the connection %q, want %q", got, step.about)
		}
		if n := step.server.LoginAttempts(); n != 0 {
			t.Errorf("%d login attempts at %s before the answer", n, step.address)
		}
		if err := r.Answer(t.Context(), c.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	wantFile(t, r, "c_target")
	s.add("c_crypt", "crypt", map[string]string{
		"remote": "c_target:", "password": obscure.MustObscure("x"), "filename_encryption": "off", "directory_name_encryption": "false", "suffix": "none",
	})
	if _, err := listNames(t, r, "c_crypt"); err != nil {
		t.Errorf("an encrypted connection over it: %v", err)
	}
	for _, server := range []*testssh.Server{first, second} {
		if n := server.OpenConnections(); n != 1 {
			t.Errorf("%d connections to a server on the way, want one for all", n)
		}
	}
}

// A changed key of a server on the way is a question too, and ends all sign-ins there.
func TestChangedKeyOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	behind(t, s, "c_target", "c_first", first)
	wantFile(t, r, "c_target")

	first.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoED25519))
	first.DropConnections()
	eventually(t, "the old connections to end", func() bool { return first.OpenConnections() == 0 })
	var err error
	eventually(t, "the question", func() bool {
		_, err = listNames(t, r, "c_target")
		return wire.CodeOf(err) == wire.CodeTrustRequired
	})
	c := wantChallenge(t, err)
	if c.Address != first.Addr() || c.OldFingerprint == "" || wantCode(t, err, wire.CodeTrustRequired).Details.Connection != "c_first" {
		t.Errorf("the question is %+v, %+v", c, wantCode(t, err, wire.CodeTrustRequired).Details)
	}
	if n := first.LoginAttemptsWithNewKeys(); n != 0 {
		t.Errorf("%d login attempts at a server with another key", n)
	}
	wantCode(t, r.Answer(t.Context(), c.ID, false), wire.CodeTrustRequired)
	if err := r.Answer(t.Context(), c.ID, true); err != nil {
		t.Fatal(err)
	}
	wantFile(t, r, "c_target")
}

// The same if nothing was open yet: the first use asks.
func TestChangedKeyAtTheFirstUseOfAWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	behind(t, s, "c_target", "c_first", first)
	first.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoED25519))
	_, err := listNames(t, r, "c_target")
	if c := wantChallenge(t, err); c.OldFingerprint == "" || c.Address != first.Addr() || wantCode(t, err, wire.CodeTrustRequired).Details.Connection != "c_first" {
		t.Errorf("the question is %+v", c)
	}
	if n := first.LoginAttempts(); n != 0 {
		t.Errorf("%d login attempts at a server with another key", n)
	}
}

// The first of two servers on the way has another key, and that is found out while the second one is dialled over it. It is a
// question about the first one then too, and not a second server that is away.
func TestQuestionInTheMiddleOfAWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	var first *testssh.Server
	var isNew atomic.Bool
	ended := make(chan struct{})
	first = gate(t, s, "c_first", testssh.Config{Forward: func(address string) (string, error) {
		if isNew.CompareAndSwap(true, false) {
			first.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoED25519))
			go first.DropConnections()
			<-ended // no answer any more
		}
		return address, nil
	}})
	defer close(ended)
	behind(t, s, "c_second", "c_first", first)
	c, _ := s.Connection("c_second")
	s.add("c_way", onlyAWay, c.Options)
	if err := openOnly(r, "c_first"); err != nil {
		t.Fatal(err)
	}
	over, _, err := r.signInOver(t.Context(), &opening{}, "c_first")
	if err != nil {
		t.Fatal(err)
	}
	defer over.Release()
	isNew.Store(true)
	err = openOnly(r, "c_way")
	if c := wantChallenge(t, err); c.OldFingerprint == "" || c.Address != first.Addr() || wantCode(t, err, wire.CodeTrustRequired).Details.Connection != "c_first" {
		t.Errorf("the question is %+v", c)
	}
}

// Ten connections behind a server that refuses the sign-in make one attempt there, until somebody has changed its connection.
func TestRefusedSignInOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	_ = s.SetOption("c_first", "pass", obscure.MustObscure("wrong"))
	server := behind(t, s, "c_target0", "c_first", first)
	c, _ := s.Connection("c_target0")
	ids := []string{"c_target0"}
	for _, n := range "123456789" {
		ids = append(ids, s.add("c_target"+string(n), "sftp", maps.Clone(c.Options)))
	}
	for _, id := range ids {
		_, err := listNames(t, r, id)
		e := wantCode(t, err, wire.CodeRemoteAuthFailed)
		if e.Details == nil || e.Details.Connection != "c_first" || !strings.Contains(e.Message, `the jump server "c_first" refused the sign-in`) {
			t.Errorf("%s: %v, details %+v", id, e, e.Details)
		}
	}
	if n := first.WrongPasswords(); n != 1 {
		t.Errorf("%d wrong passwords at the server on the way, want 1", n)
	}
	if n := server.Connections(); n != 0 {
		t.Errorf("%d connections to the server behind it", n)
	}
	r.Invalidate("c_first") // the same options again, after somebody has let the user in at the server
	_, err := listNames(t, r, "c_target0")
	wantCode(t, err, wire.CodeRemoteAuthFailed)
	if n := first.WrongPasswords(); n != 2 {
		t.Errorf("%d wrong passwords after a new start, want 2", n)
	}
	if err := r.Edit("c_first", nil, withOptions(map[string]string{"pass": obscure.MustObscure(testssh.Password)})); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		wantFile(t, r, id)
	}
	if n := first.OpenConnections(); n != 1 {
		t.Errorf("%d connections to the server on the way, want one for all", n)
	}
}

// Another name is no reason to sign in anew: the server would see the same wrong password again, and some shut a computer out for that.
// Whoever is told about the server reads the name that it has at the moment.
func TestNewNameOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	rename := func(name string) {
		if err := s.Edit("c_first", nil, func(c *store.Connection) error { c.Label = name; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	first := gate(t, s, "c_first", testssh.Config{})
	target := behind(t, s, "c_target", "c_first", first)
	_ = s.SetOption("c_first", "pass", obscure.MustObscure("wrong"))
	for _, name := range []string{"c_first", "Gate", "Cellar"} {
		rename(name)
		_, err := listNames(t, r, "c_target")
		if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, fmt.Sprintf("the jump server %q refused", name)) {
			t.Errorf("%s: %s", name, e.Message)
		}
	}
	if n := first.WrongPasswords(); n != 1 {
		t.Errorf("%d wrong passwords, want 1", n)
	}

	if err := r.Edit("c_first", nil, withOptions(map[string]string{"pass": obscure.MustObscure(testssh.Password)})); err != nil {
		t.Fatal(err)
	}
	wantFile(t, r, "c_target")
	rename("Attic")
	c, _ := s.Connection("c_target")
	s.add("c_other", "sftp", c.Options)
	wantFile(t, r, "c_other")
	if n := first.OpenConnections(); n != 1 {
		t.Errorf("%d connections to the server on the way, want one for all", n)
	}
	// Also a question about a server behind it, from somebody who has been there under the old name.
	target.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoED25519))
	target.DropConnections()
	eventually(t, "the question", func() bool {
		_, err := listNames(t, r, "c_target")
		if wire.CodeOf(err) != wire.CodeTrustRequired {
			return false
		}
		if via := wantChallenge(t, err).Via; !slices.Equal(via, []wire.Hop{{Connection: "c_first", Label: "Attic", Address: first.Addr()}}) {
			t.Errorf("the way in the question is %v", via)
		}
		return true
	})
}

// Each error names the server that it is about.
func TestErrorsOnTheWay(t *testing.T) {
	for _, one := range []struct {
		name     string
		forward  func(string) (string, error)
		change   func(s *fakeStore, first, target *testssh.Server)
		code     wire.Code
		about    string
		contains string
	}{
		{"forbidden", func(string) (string, error) { return "", testssh.ErrForbidden }, nil, wire.CodeRemoteDenied, "c_first", `the jump server "c_first" does not allow connections to 127.0.0.1:`},
		{"password-in-the-answer", func(string) (string, error) { return "", errors.New("no way for " + testssh.Password) }, nil, wire.CodeRemoteUnreachable, "", "no way for"},
		{"password-in-the-middle", func(string) (string, error) { return "", errors.New("no way for " + testssh.Password) }, func(s *fakeStore, first, _ *testssh.Server) {
			s.addSFTP("c_second", first)
			_ = s.SetOption("c_second", jumpOption, "c_first")
			_ = s.SetOption("c_target", jumpOption, "c_second")
		}, wire.CodeRemoteUnreachable, "c_second", `the jump server "c_second" cannot be reached: the jump server "c_first" cannot reach 127.0.0.1:`},
		{"target-off", nil, func(_ *fakeStore, _, target *testssh.Server) { target.Close() }, wire.CodeRemoteUnreachable, "", `the jump server "c_first" cannot reach 127.0.0.1:`},
		{"jump-off", nil, func(_ *fakeStore, first, _ *testssh.Server) { first.Close() }, wire.CodeRemoteUnreachable, "c_first", `the jump server "c_first" cannot be reached`},
		{"second-off", nil, func(s *fakeStore, first, _ *testssh.Server) {
			second := behind(t, s, "c_second", "c_first", first)
			_ = s.SetOption("c_target", jumpOption, "c_second")
			second.Close()
		}, wire.CodeRemoteUnreachable, "c_second", `the jump server "c_first" cannot reach 127.0.0.1:`},
		{"key-file", nil, func(s *fakeStore, _, _ *testssh.Server) { _ = s.SetOption("c_first", "key_file", "/gone") }, wire.CodeRemoteAuthFailed, "c_first", `cannot sign in to the jump server "c_first": the key file of "c_first" is not there`},
		{"gone", nil, func(s *fakeStore, _, _ *testssh.Server) { _ = s.Delete("c_first") }, wire.CodeOptionInvalid, "", "does not exist any more"},
		{"circle", nil, func(s *fakeStore, _, _ *testssh.Server) { _ = s.SetOption("c_first", jumpOption, "c_target") }, wire.CodeOptionInvalid, "", "in a circle"},
		{"itself", nil, func(s *fakeStore, _, _ *testssh.Server) { _ = s.SetOption("c_target", jumpOption, "c_target") }, wire.CodeOptionInvalid, "", "in a circle"},
		{"no-server", nil, func(s *fakeStore, _, _ *testssh.Server) { s.add("c_first", "memory", nil) }, wire.CodeOptionInvalid, "", "is no SSH server"},
		{"proxy-too", nil, func(s *fakeStore, _, _ *testssh.Server) {
			_ = s.SetOption("c_target", "socks_proxy", "127.0.0.1:1")
		}, wire.CodeOptionInvalid, "", "and not both"},
		{"proxy-too-on-the-way", nil, func(s *fakeStore, first, _ *testssh.Server) {
			s.addSFTP("c_zero", first)
			_ = s.SetOption("c_first", jumpOption, "c_zero")
			_ = s.SetOption("c_first", "http_proxy", "http://127.0.0.1:1")
		}, wire.CodeOptionInvalid, "c_first", "and not both"},
	} {
		t.Run(one.name, func(t *testing.T) {
			r, s := testRuntime(t, nil)
			first := gate(t, s, "c_first", testssh.Config{Forward: one.forward})
			target := behind(t, s, "c_target", "c_first", first)
			if one.change != nil {
				one.change(s, first, target)
			}
			_, err := listNames(t, r, "c_target")
			e := wantCode(t, err, one.code)
			about := ""
			if e.Details != nil {
				about = e.Details.Connection
			}
			if about != one.about || !strings.Contains(e.Message, one.contains) || strings.Contains(e.Message, testssh.Password) {
				t.Errorf("about %q: %s", about, e.Message)
			}
		})
	}
}

// An opening notes each server on the way, or a change of one would not reach it. If it has no place for that, it asks nobody.
func TestWayWithoutAPlaceInTheOpening(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	behind(t, s, "c_second", "c_first", first)
	for places := range 2 {
		o := &opening{connections: make([]string, maxNested-places)}
		defer o.releaseWays()
		_, _, err := r.signInOver(t.Context(), o, "c_second")
		wantCode(t, err, wire.CodeOptionInvalid)
		if first.Connections() != places || o.refersTo("c_first") != (places == 1) {
			t.Errorf("with %d places, the first server had %d connections", places, first.Connections())
		}
	}
}

// Many servers with files lead nowhere. Some of them do not even know what they are asked for, and no try later changes that.
func TestServerThatLeadsNowhere(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := trustedServer(t, s, "c_first", testssh.Config{})
	behind(t, s, "c_target", "c_first", first)
	_, err := listNames(t, r, "c_target")
	e := wantCode(t, err, wire.CodeRemoteDenied)
	if e.Details == nil || e.Details.Connection != "c_first" || !strings.Contains(e.Message, `the jump server "c_first" does not allow connections to 127.0.0.1:`) {
		t.Errorf("%s, %+v", e.Message, e.Details)
	}
}

// A server can lead one of its users to a place and refuse that to another one. If connections with both of them ask for the key there
// at the same moment, each gets the answer that belongs to its own way.
func TestTwoUsersOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	var asked atomic.Int32
	begun, others := make(chan struct{}), make(chan struct{})
	first := gate(t, s, "c_first", testssh.Config{Forward: func(address string) (string, error) {
		if asked.Add(1) == 1 {
			close(begun)
			<-others
			return "", testssh.ErrForbidden
		}
		return address, nil
	}})
	c, _ := s.Connection("c_first")
	s.add("c_second", c.Type, c.Options)
	target := testssh.Start(t, testssh.Config{})
	for id, jump := range map[string]string{"c_target": "c_first", "c_other": "c_second"} {
		s.addSFTP(id, target)
		_ = s.SetOption(id, jumpOption, jump)
	}
	refused := make(chan error, 1)
	go func() {
		_, err := listNames(t, r, "c_target")
		refused <- err
	}()
	<-begun
	go func() {
		for first.Connections() < 2 && t.Context().Err() == nil {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond) // until the other one waits too; if that takes longer, it asks by itself
		close(others)
	}()
	_, err := listNames(t, r, "c_other")
	wantCode(t, err, wire.CodeTrustRequired)
	if e := wantCode(t, <-refused, wire.CodeRemoteDenied); e.Details == nil || e.Details.Connection != "c_first" {
		t.Errorf("%s, %+v", e.Message, e.Details)
	}
}

// Two sides can have no algorithm in common. The server has answered, so that is no outage, with nobody in between and also on the way.
func TestNothingInCommonOnTheWay(t *testing.T) {
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	certificate := &ssh.Certificate{Key: host.PublicKey(), CertType: ssh.HostCert, ValidPrincipals: []string{"127.0.0.1"}, ValidBefore: ssh.CertTimeInfinity}
	if err := certificate.SignCert(rand.Reader, host); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewCertSigner(certificate, host)
	if err != nil {
		t.Fatal(err)
	}
	for _, approved := range []bool{true, false} {
		r, s := testRuntime(t, nil)
		first := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{signer}, Forward: testssh.Anywhere}) // we ask for no certificates
		if s.addSFTP("c_first", first); approved {
			s.trust(first, host)
		}
		behind(t, s, "c_target", "c_first", first)
		_, err := listNames(t, r, "c_first")
		wantCode(t, err, wire.CodeRemoteError)
		_, err = listNames(t, r, "c_target")
		e := wantCode(t, err, wire.CodeRemoteError)
		if e.Details == nil || e.Details.Connection != "c_first" || !strings.Contains(e.Message, `the jump server "c_first" do not understand each other`) || !strings.Contains(e.Message, "no common algorithm") {
			t.Errorf("approved %v: %s, %+v", approved, e.Message, e.Details)
		}
		_ = r.Close(t.Context())
	}
}

// Many servers end a connection before its first word if too many begin at the same time. That goes away by itself, whether their key is
// known or not.
func TestBusyServerOnTheWay(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	key := testssh.NewKey(t, ssh.KeyAlgoED25519).PublicKey()
	for _, approved := range []bool{true, false} {
		r, s := testRuntime(t, nil)
		s.add("c_first", onlyAWay, map[string]string{"host": host, "port": port, "user": testssh.User, "pass": obscure.MustObscure(testssh.Password)})
		if approved {
			_ = s.Trust(store.TrustedKey{Address: l.Addr().String(), Type: key.Type(), Key: encodeKey(key)})
		}
		s.addSFTP("c_target", testssh.Start(t, testssh.Config{}))
		_ = s.SetOption("c_target", jumpOption, "c_first")
		_, err := listNames(t, r, "c_target")
		if e := wantCode(t, err, wire.CodeRemoteUnreachable); e.Details == nil || e.Details.Connection != "c_first" {
			t.Errorf("approved %v: %s, %+v", approved, e.Message, e.Details)
		}
		_ = r.Close(t.Context())
	}
}

// Somebody adds a second connection through a server, with a typing error in the port. What the first one copies goes on.
func TestWrongPortOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	content := strings.Repeat("0123456789abcdef", 1<<16)
	checked := make(chan struct{})
	target := behindWith(t, s, "c_target", "c_first", testssh.Config{OnRead: func(_ string, offset int64) error {
		if offset >= int64(len(content))*3/4 {
			<-checked
		}
		return nil
	}}, first)
	target.WriteFile("/large", content)
	c, _ := s.Connection("c_target")
	options := maps.Clone(c.Options)
	options["port"] = "222222"
	s.add("c_typo", "sftp", options)
	got, err := readAll(r, "c_target", "large", func() {
		defer close(checked)
		for range 2 {
			_, err := listNames(t, r, "c_typo")
			if e := wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(e.Message, `cannot reach 127.0.0.1:222222: the port "222222" is no number from 0 to 65535`) {
				t.Errorf("the message is %q", e.Message)
			}
		}
	})
	if err != nil || got != content || first.Connections() != 1 {
		t.Errorf("read %d of %d bytes, error %v, %d sign-ins on the way", len(got), len(content), err, first.Connections())
	}
}

// A server behind another one takes the connection and says nothing. The question for its key has an end there too, although such a
// connection has no deadlines, and the next use asks again.
func TestSilentTargetOnTheWay(t *testing.T) {
	withMoreTime(t, 300*time.Millisecond, func(t *testing.T, limit time.Duration) error { // the way to the target needs a part of it
		r, s := testRuntime(t, func(l *limits) { l.probe, l.call = limit, limit+5*time.Second })
		first := gate(t, s, "c_first", testssh.Config{})
		target := testssh.Start(t, testssh.Config{})
		target.SilenceNext(2)
		s.addSFTP("c_target", target)
		_ = s.SetOption("c_target", jumpOption, "c_first")
		for n := range 2 {
			_, err := listNames(t, r, "c_target")
			if wire.CodeOf(err) != wire.CodeRemoteTimeout {
				return fmt.Errorf("use %d: got %w, want %s", n+1, err, wire.CodeRemoteTimeout)
			}
			if !strings.Contains(err.Error(), "cannot read the key of the server "+addressBehind(target, first)) {
				t.Errorf("the message is %q", err)
			}
			if target.Connections() != n+1 {
				t.Errorf("%d connections after %d uses", target.Connections(), n+1)
			}
		}
		return nil
	})
}

// Whatever a way does, the end has a limit, and what could not be saved before is saved then.
func TestEndHasALimit(t *testing.T) {
	r, s := testRuntime(t, nil)
	gate(t, s, "c_first", testssh.Config{})
	s.failSaves(errors.New("disk full"))
	r.config.SetValue("c_first", "user", "renewed")
	_ = r.config.Save()
	s.failSaves(nil)
	asked, never := make(chan struct{}), make(chan struct{})
	over, err := r.ways.Get(way.Server{ID: "c_first", Key: func(context.Context) (ssh.PublicKey, []string, error) {
		close(asked)
		<-never // whatever the context says
		return nil, nil, io.EOF
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer close(never)
	go func() { _ = over.Open(context.Background()) }()
	<-asked
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := r.Close(ctx); err == nil {
		t.Error("Close says that everything has ended")
	}
	if c, _ := s.Connection("c_first"); c.Options["user"] != "renewed" {
		t.Error("the last save is missing")
	}
}

// A server that leads to others needs no files. Each check asks it.
func TestCheckOfAWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_plain", testssh.Config{OnlyForwards: true})
	c, _ := s.Connection("c_plain")
	s.add("c_first", onlyAWay, c.Options)
	behind(t, s, "c_target", "c_first", first)
	for range 2 {
		if err := openOnly(r, "c_first"); err != nil {
			t.Fatal(err)
		}
	}
	if n := first.Connections(); n != 1 {
		t.Errorf("two checks made %d connections", n)
	}
	_, err := listNames(t, r, "c_first")
	wantCode(t, err, wire.CodeBadRequest)
	wantFile(t, r, "c_target")

	if err := r.Edit("c_first", nil, withOptions(map[string]string{"pass": obscure.MustObscure("wrong")})); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if e := wantCode(t, openOnly(r, "c_first"), wire.CodeRemoteAuthFailed); e.Details != nil {
			t.Errorf("the error names another connection: %+v", e.Details)
		}
	}
	if n := first.WrongPasswords(); n != 2 {
		t.Errorf("%d attempts for two checks", n)
	}
	if err := r.Edit("c_first", nil, withOptions(map[string]string{"pass": obscure.MustObscure(testssh.Password)})); err != nil {
		t.Fatal(err)
	}
	if err := openOnly(r, "c_first"); err != nil {
		t.Fatal(err)
	}
	first.Close()
	wantCode(t, openOnly(r, "c_first"), wire.CodeRemoteUnreachable) // and not what the last check has seen
}

// After the end of a connection on the way, the next use makes a new one.
func TestLostOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	second := behind(t, s, "c_second", "c_first", first)
	_ = second
	target := behind(t, s, "c_target", "c_first", first)
	wantFile(t, r, "c_target")
	for _, server := range []*testssh.Server{first, target} {
		server.DropConnections()
		wantFile(t, r, "c_target")
	}
}

// A server that does not answer any more is found out, and does not hold up the calls until rclone gives up.
func TestFrozenOnTheWay(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.ways.Alive = 200 * time.Millisecond })
	first := gate(t, s, "c_first", testssh.Config{})
	behind(t, s, "c_target", "c_first", first)
	for _, before := range []func(){func() {}, first.StallConnections} {
		before()
		if names, err := listAgain(t, r, "c_target"); err != nil || names != "hello.txt" {
			t.Fatalf("names %q, error %v", names, err)
		}
	}
}

// Nothing goes on after the last use.
func TestEndOfAWay(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.unused, l.ways.Unused = 50*time.Millisecond, 50*time.Millisecond })
	first := gate(t, s, "c_first", testssh.Config{})
	behind(t, s, "c_target", "c_first", first)
	wantFile(t, r, "c_target")
	eventually(t, "the way to close", func() bool { return first.OpenConnections() == 0 })
	wantFile(t, r, "c_target")
}

// A server on the way can lead somewhere else than it was asked to. The key of the target finds that out before any sign-in.
func TestLieOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	wrong := testssh.Start(t, testssh.Config{})
	first := gate(t, s, "c_first", testssh.Config{Forward: func(string) (string, error) { return wrong.Addr(), nil }})
	target := behind(t, s, "c_target", "c_first", first)
	_, err := listNames(t, r, "c_target")
	if c := wantChallenge(t, err); c.Address != addressBehind(target, first) || c.OldFingerprint == "" || len(c.Via) != 1 {
		t.Errorf("the question is %+v", c)
	}
	if n := wrong.LoginAttempts(); n != 0 {
		t.Errorf("%d login attempts at the wrong server", n)
	}
}

// wayTo returns a way over a connection that nobody has opened yet.
func wayTo(t *testing.T, r *Runtime, s *fakeStore, ways *way.Ways, id string) (*way.Way, sshServer) {
	t.Helper()
	c, err := s.Connection(id)
	if err != nil {
		t.Fatal(err)
	}
	server, options, err := r.serverOnTheWay(c)
	if err != nil {
		t.Fatal(err)
	}
	over, err := ways.Get(r.wayOver(t.Context(), server, c, nil, options))
	if err != nil {
		t.Fatal(err)
	}
	return over, server
}

// Each server has its time for itself: a slow sign-in on the way takes nothing from the question for the key behind it.
func TestSlowSignInOnTheWay(t *testing.T) {
	const limit = 2 * time.Second
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{OnLogin: func() { time.Sleep(limit + 100*time.Millisecond) }})
	target := testssh.Start(t, testssh.Config{})
	over, last := wayTo(t, r, s, r.ways, "c_first")
	defer over.Release()
	server, err := newSSHServer(configmap.Simple(target.Options()))
	if err != nil {
		t.Fatal(err)
	}
	server.behind(over, last)
	if _, reached, err := readKey(t.Context(), server, "", limit); err != nil || !reached {
		t.Error(err)
	}
	if first.LoginAttempts() == 0 {
		t.Error("nobody has signed in")
	}
}

// What is open goes on after a change of a connection on the way, and can still connect until it has closed.
func TestChangeOnTheWay(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.ways.Unused = time.Millisecond })
	first := gate(t, s, "c_first", testssh.Config{})
	target := behind(t, s, "c_target", "c_first", first)
	err := r.use(t.Context(), "c_target", func(ctx context.Context, f fs.Fs) error {
		if err := r.Edit("c_first", nil, withOptions(map[string]string{"pass": obscure.MustObscure("wrong")})); err != nil {
			return err
		}
		target.DropConnections()
		eventually(t, "the connection to end", func() bool { return target.OpenConnections() == 0 })
		_, err := f.List(ctx, "")
		if err != nil { // rclone finds out that the connection is gone
			_, err = f.List(ctx, "")
		}
		return err
	})
	if err != nil {
		t.Errorf("a backend has lost its way: %v", err)
	}
	eventually(t, "the way to close", func() bool { return first.OpenConnections() == 0 })
	_, err = listNames(t, r, "c_target")
	wantCode(t, err, wire.CodeRemoteAuthFailed)
}

// A server on the way can have a proxy of its own, and nobody sees the password of our own one.
func TestProxiesOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	outer := gate(t, s, "c_outer", testssh.Config{})
	ways := way.New(way.DefaultLimits, func(string) {}, func(string) {})
	defer ways.Close(t.Context())
	over, _ := wayTo(t, r, s, ways, "c_outer")
	socks, err := over.Proxy()
	if err != nil {
		t.Fatal(err)
	}
	first := gate(t, s, "c_first", testssh.Config{})
	_ = s.SetOption("c_first", "socks_proxy", socks)
	_, port, _ := strings.Cut(socks, "@")
	target := behind(t, s, "c_target", "c_first", first)
	for _, one := range []struct {
		of  *testssh.Server
		new string
	}{{first, first.Addr() + " via " + port}, {target, target.Addr() + " via " + first.Addr() + " via " + port}} {
		key, _, _ := s.TrustedKey(one.of.Addr())
		key.Address = one.new
		_ = s.Trust(key)
	}
	wantFile(t, r, "c_target")
	if outer.OpenConnections() == 0 {
		t.Error("nothing goes through the proxy")
	}
	_ = r.use(t.Context(), "c_target", func(context.Context, fs.Fs) error {
		ours, err := r.generations["c_target"].current.ways[0].Proxy()
		login, _, _ := strings.Cut(ours, "@")
		_, password, _ := strings.Cut(login, ":")
		if hidden := r.redactor.String("it is " + password); err != nil || strings.Contains(hidden, password) {
			t.Errorf("the password of the way can get into the log: %q, %v", hidden, err)
		}
		return nil
	})
}

// Many companies ask for a code too. That is another error than a wrong password, and the server does not get the password as the code.
func TestCodeOnTheWay(t *testing.T) {
	for question, code := range map[string]wire.Code{"Verification code: ": wire.CodeCodeRequired, "me@gate's Password: ": wire.CodeRemoteAuthFailed} {
		r, s := testRuntime(t, nil)
		first := gate(t, s, "c_first", testssh.Config{Asks: question})
		behind(t, s, "c_target", "c_first", first)
		_ = s.SetOption("c_first", "pass", obscure.MustObscure("wrong"))
		_, err := listNames(t, r, "c_target")
		if e := wantCode(t, err, code); e.Details == nil || (e.Details.Asked == "Verification code:") != (code == wire.CodeCodeRequired) {
			t.Errorf("%s: %s, %+v", question, e.Message, e.Details)
		}
		_ = r.Close(t.Context())
	}
}

// A key file on a network disk that is away comes back by itself, so transfers try again. One that is gone needs the user.
func TestDiskThatDoesNotAnswerOnTheWay(t *testing.T) {
	for reason, code := range map[error]wire.Code{os.ErrDeadlineExceeded: wire.CodeRemoteUnreachable, os.ErrNotExist: wire.CodeRemoteAuthFailed} {
		for _, what := range []string{"failed to read private key file", "failed to read public key file", "unable to read cert file"} {
			err := mapError(&way.Error{Server: way.Server{Label: func() string { return "gate" }}, Kind: way.NoSignIn, About: "c_gate", Err: fmt.Errorf("%s: %w", what, reason)})
			if e := wantCode(t, err, code); strings.Contains(e.Message, `the disk with the key file or the certificate of "gate" does not answer`) != (code == wire.CodeRemoteUnreachable) {
				t.Errorf("%s: %v: the message is %q", what, reason, e.Message)
			}
		}
	}
}

// rclone's error can come before the one of the way, if the connection to the target ends in the middle of its beginning. The
// question names the server on the way then too.
func TestLateChangedKeyOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	behind(t, s, "c_target", "c_first", first)
	_, server := wayTo(t, r, s, r.ways, "c_first")
	first.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoED25519))
	o := &opening{id: "c_target"}
	o.addServer(server)
	err := r.explain(t.Context(), fmt.Errorf("NewFs: %w", fmt.Errorf("ssh: handshake failed: %w", io.EOF)), o)
	if e := wantCode(t, err, wire.CodeTrustRequired); e.Details.Connection != "c_first" {
		t.Errorf("the question is about the connection %q", e.Details.Connection)
	}
}

// A server that only leads to others can end a session before it has read anything. Once, that looks like a lost connection.
func TestServerThatEndsSessions(t *testing.T) {
	for _, reason := range []error{ // OpenSSH has all of them
		io.EOF, fmt.Errorf("failed to send packet: %w", io.EOF), errors.New("ssh: subsystem request failed"),
		fmt.Errorf("error receiving version packet from server: server unexpectedly closed connection: %w", io.ErrUnexpectedEOF),
	} {
		err := mapError(fmt.Errorf("NewFs: %w", fmt.Errorf("couldn't initialise SFTP: %w", reason)))
		if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, "gives no files over SFTP") {
			t.Errorf("%v: the message is %q", reason, e.Message)
		}
	}
	for name, test := range map[string]struct {
		ends int32 // so many sessions
		want wire.Code
	}{"each": {1000, wire.CodeRemoteError}, "only the first": {1, ""}} {
		t.Run(name, func(t *testing.T) {
			r, s := testRuntime(t, nil)
			var sessions atomic.Int32
			trustedServer(t, s, "c_1", testssh.Config{EndsSession: func() bool { return sessions.Add(1) <= test.ends }})
			_, err := listNames(t, r, "c_1")
			if test.want == "" {
				if err != nil {
					t.Error(err)
				}
			} else if e := wantCode(t, err, test.want); !strings.HasPrefix(e.Message, "the sign-in has worked, but this server gives no files over SFTP") {
				t.Errorf("the message is %q", e.Message)
			}
			if n := sessions.Load(); n < 2 {
				t.Errorf("%d sessions, so nobody has tried again", n)
			}
		})
	}
}
