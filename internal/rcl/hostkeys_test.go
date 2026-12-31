package rcl

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"golang.org/x/crypto/ssh"
)

func TestApproveAndReplaceKey(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{first}})
	server.WriteFile("/hello.txt", "hello")
	s.addSFTP("c_open", server)
	s.addSFTP("c_new", server)
	list := func(id string) error {
		t.Helper()
		l, err := r.List(t.Context(), id, "")
		// A request that meets the connection in the moment it breaks may be repeated.
		for range 20 {
			if wire.CodeOf(err) != wire.CodeRemoteUnreachable {
				break
			}
			l, err = r.List(t.Context(), id, "")
		}
		if err == nil && (len(l.Entries) != 1 || l.Entries[0].Name != "hello.txt" || !l.Complete) {
			t.Fatalf("%s: listing = %+v", id, l)
		}
		return err
	}

	// Many requests, one probe.
	c := wantChallenge(t, list("c_open"))
	for range 9 {
		if again := wantChallenge(t, list("c_open")); again.ID != c.ID {
			t.Fatal("a second challenge for the same key")
		}
	}
	if got := server.Connections(); got != 1 {
		t.Errorf("ten requests made %d connections", got)
	}
	wantCode(t, r.Answer(t.Context(), "unknown", false), wire.CodeNotFound)
	if err := r.Answer(t.Context(), c.ID, false); err != nil {
		t.Fatal(err)
	}
	wantCode(t, r.Answer(t.Context(), c.ID, false), wire.CodeNotFound)

	// A second key type that sorts before the trusted one changes nothing.
	server.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoECDSA256), testssh.NewKey(t, ssh.KeyAlgoRSA), first)
	if err := list("c_open"); err != nil {
		t.Fatal(err)
	}

	// A new key: on the open, idle connection and for a new opening. The old key type is
	// gone too, which gives another error text than a different key of the same type.
	for i, second := range []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519), testssh.NewKey(t, ssh.KeyAlgoRSA)} {
		server.SetHostKeys(second)
		server.DropConnections()
		eventually(t, "the old connections to end", func() bool { return server.OpenConnections() == 0 })
		logins, connections := server.LoginAttempts(), server.Connections()

		c = wantChallenge(t, list("c_open"))
		if c.OldFingerprint != ssh.FingerprintSHA256(first.PublicKey()) || c.Fingerprint != ssh.FingerprintSHA256(second.PublicKey()) {
			t.Fatalf("wrong challenge %+v", c)
		}
		for range 9 {
			for _, id := range []string{"c_open", "c_new"} {
				if again := wantChallenge(t, list(id)); again.ID != c.ID {
					t.Fatal("a second challenge for the same key")
				}
			}
		}
		if got := server.LoginAttempts() - logins; got != 0 {
			t.Errorf("%d login attempts at a server with a changed key", got)
		}
		// c_new has an open backend of its own only in the second round.
		if got, want := server.Connections()-connections, 2+i; got != want {
			t.Errorf("%d connections, want %d: one for each open backend and one probe", got, want)
		}
		if refused := wantChallenge(t, r.Answer(t.Context(), c.ID, false)); refused.ID != c.ID {
			t.Error("accept has replaced the challenge")
		}
		wantChallenge(t, list("c_new"))
		if err := r.Answer(t.Context(), c.ID, true); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"c_open", "c_new"} {
			if err := list(id); err != nil {
				t.Errorf("%s after replace: %v", id, err)
			}
		}
		first = second
	}

	// A connection that was open, and that has not shown the question itself.
	next := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server.SetHostKeys(next)
	server.DropConnections()
	eventually(t, "the old connections to end", func() bool { return server.OpenConnections() == 0 })
	if err := r.Answer(t.Context(), wantChallenge(t, list("c_new")).ID, true); err != nil {
		t.Fatal(err)
	}
	if err := list("c_open"); err != nil {
		t.Errorf("the other connection to the same server: %v", err)
	}
	first = next

	// Only a new opening, without an earlier connection that notices it.
	r.Invalidate("c_new")
	r.Invalidate("c_open")
	server.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoED25519))
	logins := server.LoginAttempts()
	if c := wantChallenge(t, list("c_new")); c.OldFingerprint != ssh.FingerprintSHA256(first.PublicKey()) {
		t.Errorf("wrong challenge %+v", c)
	}
	if got := server.LoginAttempts() - logins; got != 0 {
		t.Errorf("%d login attempts at a server with a changed key", got)
	}
}

// A request can look at the store before the user approves a key and ask afterwards.
func TestLateQuestionSeesTheApprovedKey(t *testing.T) {
	s := newFakeStore()
	k := newHostKeys(t.Context(), s, defaultLimits)
	first, second := testssh.NewKey(t, ssh.KeyAlgoED25519).PublicKey(), testssh.NewKey(t, ssh.KeyAlgoED25519).PublicKey()
	const address = "server:22"
	if _, err := k.answer(wantChallenge(t, k.ask(sshServer{address: address}, first)).ID, false); err != nil {
		t.Fatal(err)
	}
	if err := k.ask(sshServer{address: address}, first); err != nil {
		t.Errorf("the approved key: %v", err)
	}
	c := wantChallenge(t, k.ask(sshServer{address: address}, second))
	if c.OldFingerprint != ssh.FingerprintSHA256(first) {
		t.Errorf("a changed key passes for a new one: %+v", c)
	}
	_, err := k.answer(c.ID, false)
	wantChallenge(t, err)
}

// importingStore is a store into which an import brings a key right after somebody has looked for one.
type importingStore struct {
	*fakeStore
	brings []store.TrustedKey
}

func (s *importingStore) TrustedKey(address string) (store.TrustedKey, bool, error) {
	key, found, err := s.fakeStore.TrustedKey(address)
	brings := s.brings
	s.brings = nil
	return key, found, errors.Join(err, s.AddAll(nil, brings))
}

// The user has said yes to the key that a server has shown, and not to replacing one of an import.
func TestAnswerDuringAnImport(t *testing.T) {
	const address = "server:22"
	shown, imported := testssh.NewKey(t, ssh.KeyAlgoED25519).PublicKey(), testssh.NewKey(t, ssh.KeyAlgoED25519).PublicKey()
	for _, isSame := range []bool{false, true} {
		brings := imported
		if isSame {
			brings = shown
		}
		s := &importingStore{fakeStore: newFakeStore()}
		k := newHostKeys(t.Context(), s, defaultLimits)
		c := wantChallenge(t, k.ask(sshServer{address: address}, shown))
		s.brings = []store.TrustedKey{{Address: address, Type: brings.Type(), Key: encodeKey(brings)}}
		_, err := k.answer(c.ID, false)
		if isSame != (err == nil) || !isSame && wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("the answer to a question that is over: %v; the import has brought the same key: %v", err, isSame)
		}
		if now, _, _ := s.TrustedKey(address); now.Key != encodeKey(brings) {
			t.Error("the key of the import was replaced")
		}
		if err := k.openChallenge(address); err != nil {
			t.Errorf("the question is still open: %v", err)
		}
	}
}

func TestWrongPasswordIsNotAKeyProblem(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	_ = s.SetOption("c_ssh", "user", "nobody")
	if err := openOnly(r, "c_ssh"); err == nil || wire.CodeOf(err) == wire.CodeTrustRequired {
		t.Errorf("err = %v", err)
	}
	if got := server.Connections(); got != 1 {
		t.Errorf("%d connections, want no probe after a refused login", got)
	}
}

// A handshake can fail for a passing reason. The probe must then ask for the key type that
// the user has approved, or a server with several keys would look changed.
func TestFailedHandshakeWithSeveralKeys(t *testing.T) {
	r, s := testRuntime(t, nil)
	trusted := testssh.NewKey(t, ssh.KeyAlgoRSA)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519), trusted}})
	s.trust(server, trusted)
	s.addSFTP("c_ssh", server)
	if err := openOnly(r, "c_ssh"); err != nil {
		t.Fatal(err)
	}
	err := r.use(t.Context(), "c_ssh", func(context.Context, fs.Fs) error { return errors.New("ssh: handshake failed: EOF") })
	wantCode(t, err, wire.CodeRemoteError)
	if got := server.Connections(); got != 2 {
		t.Fatalf("%d connections: there was no probe, so this test proves nothing", got)
	}
}

func TestChallengeExpires(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.challenge, l.reprobe = 2*time.Second, 0 })
	server := testssh.Start(t, testssh.Config{})
	s.addSFTP("c_ssh", server)
	c := wantChallenge(t, openOnly(r, "c_ssh"))
	eventually(t, "a new challenge", func() bool { return wantChallenge(t, openOnly(r, "c_ssh")).ID != c.ID })
	wantCode(t, r.Answer(t.Context(), c.ID, true), wire.CodeNotFound)
}

func TestFailedApprovalCanBeRepeated(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := testssh.Start(t, testssh.Config{})
	s.addSFTP("c_ssh", server)
	c := wantChallenge(t, openOnly(r, "c_ssh"))
	s.failSaves(wire.Errorf(wire.CodeStoreSaveFailed, "disk full"))
	wantCode(t, r.Answer(t.Context(), c.ID, false), wire.CodeStoreSaveFailed)
	s.failSaves(nil)
	if err := r.Answer(t.Context(), c.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := openOnly(r, "c_ssh"); err != nil {
		t.Fatal(err)
	}
}

// A server that answers but is no SSH server is not asked again and again.
func TestFailedProbeIsRemembered(t *testing.T) {
	r, s := testRuntime(t, nil)
	l := listen(t)
	var connections atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			_, _ = c.Write([]byte("Not allowed at this time\r\n"))
			_ = c.(*net.TCPConn).CloseWrite()
			_, _ = io.Copy(io.Discard, c)
			_ = c.Close()
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	s.add("c_ssh", "sftp", map[string]string{"host": host, "port": port})
	for range 5 {
		if err := openOnly(r, "c_ssh"); err == nil || wire.CodeOf(err) == wire.CodeTrustRequired {
			t.Fatalf("err = %v", err)
		}
	}
	if got := connections.Load(); got != 1 {
		t.Errorf("%d connections, want 1", got)
	}
}

// The probe must take the same way as the backend.
func TestProbeUsesTheProxy(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := testssh.Start(t, testssh.Config{})
	proxy := listen(t)
	go func() {
		for {
			c, err := proxy.Accept()
			if err != nil {
				return
			}
			go connectProxy(c, server.Addr())
		}
	}()

	s.addSFTP("c_ssh", server)
	_ = s.SetOption("c_ssh", "host", "only.the.proxy.knows.invalid")
	_ = s.SetOption("c_ssh", "http_proxy", "http://"+proxy.Addr().String())
	c := wantChallenge(t, openOnly(r, "c_ssh"))
	if !strings.HasPrefix(c.Address, "only.the.proxy.knows.invalid:") || !strings.HasSuffix(c.Address, " via "+proxy.Addr().String()) {
		t.Errorf("address = %s", c.Address)
	}
	if err := r.Answer(t.Context(), c.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := openOnly(r, "c_ssh"); err != nil {
		t.Fatal(err)
	}
}

// A proxy that is down says nothing about the server behind it, so the next request may ask
// again at once.
func TestProxyThatIsDown(t *testing.T) {
	r, s := testRuntime(t, nil)
	for _, option := range []string{"socks_proxy", "http_proxy"} {
		l := listen(t)
		var connections atomic.Int32
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				connections.Add(1)
				_ = c.Close()
			}
		}()
		address := l.Addr().String()
		if option == "http_proxy" {
			address = "http://" + address
		}
		id := s.add("c_"+option, "sftp", map[string]string{"host": "server.invalid", option: address})
		for range 2 {
			if err := openOnly(r, id); err == nil {
				t.Fatal("no error")
			}
		}
		if got := connections.Load(); got != 2 {
			t.Errorf("%s: %d connections for two requests", option, got)
		}
	}
}

// connectProxy answers one CONNECT request with a connection to target, or if that is "" to where the request says.
func connectProxy(c net.Conn, target string) {
	defer func() { _ = c.Close() }()
	in := bufio.NewReader(c)
	req, err := http.ReadRequest(in)
	if err != nil {
		return
	}
	out, err := net.Dial("tcp", cmp.Or(target, req.Host))
	if err != nil {
		return
	}
	defer func() { _ = out.Close() }()
	_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\n\r\n"))
	go func() { _, _ = io.Copy(out, in) }()
	_, _ = io.Copy(c, out)
}

func TestSSHAddress(t *testing.T) {
	for _, test := range []struct{ host, port, dial, address string }{
		{"Example.COM", "", "Example.COM", "example.com:22"},
		{"::1", "2222", "[::1]", "[::1]:2222"},
		{"[FE80::1%eth0]", "22", "[FE80::1%eth0]", "[fe80::1%eth0]:22"},
	} {
		m := map[string]string{"host": test.host, "port": test.port}
		s, err := newSSHServer(simpleMap(m))
		if err != nil {
			t.Fatal(err)
		}
		if s.Host != test.dial || s.address != test.address {
			t.Errorf("%s: dials %q for the address %q", test.host, s.Host, s.address)
		}
	}
	_, err := newSSHServer(simpleMap(nil))
	wantCode(t, err, wire.CodeOptionInvalid)

	// The same private address behind another proxy is another server. The login for the
	// proxy is not part of the address, which everybody sees.
	for option, proxies := range map[string]map[string]string{
		"socks_proxy": {"Proxy.example:1080": "proxy.example:1080", "me:se@cret/1@proxy.example:1080": "proxy.example:1080"},
		"http_proxy":  {"http://me:secret@proxy.example:3128/": "proxy.example:3128"},
	} {
		for value, want := range proxies {
			s, err := newSSHServer(simpleMap(map[string]string{"host": "10.0.0.5", option: value}))
			if err != nil || s.address != "10.0.0.5:22 via "+want {
				t.Errorf("%s=%s: address %q, %v", option, value, s.address, err)
			}
		}
	}
}
