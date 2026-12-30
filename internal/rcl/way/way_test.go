package way

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"

	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/proxy"
	"golang.org/x/crypto/ssh"
)

// newWays returns ways that end with the test.
func newWays(t *testing.T, change func(*Limits)) *Ways {
	t.Helper()
	limits := DefaultLimits
	if change != nil {
		change(&limits)
	}
	ws := New(limits, func(string) {}, func(text string) { t.Log(text) })
	t.Cleanup(func() { closeAll(t, ws) })
	return ws
}

func closeAll(t *testing.T, ws *Ways) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := ws.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// start runs a server that leads to others, and returns what is needed for a way over it.
func start(t *testing.T, id string, before *Way, config testssh.Config) (*testssh.Server, Server) {
	t.Helper()
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	config.HostKeys = []ssh.Signer{key}
	if config.Forward == nil {
		config.Forward = testssh.Anywhere
	}
	server := testssh.Start(t, config)
	options := server.Options()
	options["pass"] = obscure.MustObscure(options["pass"])
	return server, after(before, Server{
		ID: id, Label: func() string { return id }, Address: server.Addr(), Version: "SSH-2.0-test", Options: options,
		Key: func(context.Context) (ssh.PublicKey, []string, error) {
			return key.PublicKey(), []string{ssh.KeyAlgoED25519}, nil
		},
		SignIn:  func(try func(map[string]string) error) error { return try(nil) },
		Changed: func(context.Context, error) error { return nil },
	})
}

// after returns a server that is reached over another one, or directly.
func after(before *Way, server Server) Server {
	server.Before = before
	server.Dial = func(ctx context.Context) (net.Conn, error) {
		if before != nil {
			return before.Dial(ctx, server.Address)
		}
		return new(net.Dialer).DialContext(ctx, "tcp", server.Address)
	}
	return server
}

func get(t *testing.T, ws *Ways, server Server) *Way {
	t.Helper()
	w, err := ws.Get(server)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// echo starts a server that sends everything back.
func echo(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return l.Addr().String()
}

// talk connects to an address as rclone does, and says something there.
func talk(socks, address string) error {
	c, err := proxy.SOCKS5Dial("tcp", address, socks, nil)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, "hello"); err != nil {
		return err
	}
	_ = c.(interface{ CloseWrite() error }).CloseWrite()
	if got, err := io.ReadAll(c); err != nil || string(got) != "hello" {
		return errors.Join(err, errors.New("the answer is "+string(got)))
	}
	return nil
}

// connect connects to an address as rclone does, until the test ends.
func connect(t *testing.T, w *Way, address string) net.Conn {
	t.Helper()
	c, err := proxy.SOCKS5Dial("tcp", address, proxyOf(t, w), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// sayHello wants an answer of echo on a connection that stays open.
func sayHello(c net.Conn) error {
	if _, err := io.WriteString(c, "hello"); err != nil {
		return err
	}
	_, err := io.ReadFull(c, make([]byte, 5))
	return err
}

func proxyOf(t *testing.T, w *Way) string {
	t.Helper()
	socks, err := w.Proxy()
	if err != nil {
		t.Fatal(err)
	}
	return socks
}

// Other programs on this computer can connect to the port, and get nowhere. They do not keep ours out either.
func TestOnlyOurBackends(t *testing.T) {
	ws := newWays(t, nil)
	server, over := start(t, "gate", nil, testssh.Config{})
	other, second := start(t, "other", nil, testssh.Config{})
	w, target := get(t, ws, over), echo(t)
	socks := proxyOf(t, w)
	login, port, _ := strings.Cut(socks, "@")
	name, password, _ := strings.Cut(login, ":")
	if len(password) < 52 { // 5 bits each
		t.Errorf("the password has only %d letters", len(password))
	}
	_, otherPassword, _ := strings.Cut(proxyOf(t, get(t, ws, second)), ":")
	otherPassword, _, _ = strings.Cut(otherPassword, "@")
	for _, wrong := range []string{
		port,
		name + ":@" + port,
		name + ":" + password[1:] + "@" + port,
		name + ":" + otherPassword + "@" + port,
		"nobody:" + password + "@" + port,
	} {
		if err := talk(wrong, target); err == nil {
			t.Errorf("a program gets through with %q", wrong)
		}
	}
	c, err := net.Dial("tcp", port)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\n\r\n")
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if got, err := io.ReadAll(c); len(got) > 0 || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the answer to a web browser is %q, %v", got, err)
	}
	if server.Connections()+other.Connections() != 0 {
		t.Error("a foreign program has made a connection")
	}

	for range 3 * maxPending {
		c, err := net.Dial("tcp", port)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = c.Write([]byte{5, 1})
	}
	if err := talk(socks, target); err != nil {
		t.Errorf("with many foreign connections: %v", err)
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if len(ws.pending) > maxPending {
		t.Errorf("%d connections wait for a password", len(ws.pending))
	}
}

// The time for the greeting ends with the greeting. A copy takes longer.
func TestConnectionOutlivesTheGreeting(t *testing.T) {
	_, over := start(t, "gate", nil, testssh.Config{})
	target := echo(t)
	for limit := time.Second; ; limit *= 3 {
		ws := newWays(t, func(l *Limits) { l.Greeting = limit })
		c, err := proxy.SOCKS5Dial("tcp", target, proxyOf(t, get(t, ws, over)), nil)
		if err != nil && limit < 20*time.Second { // a slow computer needs more time for the greeting itself
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		time.Sleep(limit * 5 / 4)
		if err := sayHello(c); err != nil {
			t.Errorf("the connection has ended with the time for the greeting: %v", err)
		}
		return
	}
}

func TestSlowGreeting(t *testing.T) {
	ws := newWays(t, func(l *Limits) { l.Greeting = 50 * time.Millisecond })
	_, over := start(t, "gate", nil, testssh.Config{})
	_, port, _ := strings.Cut(proxyOf(t, get(t, ws, over)), "@")
	c, err := net.Dial("tcp", port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(c); err != nil {
		t.Errorf("a program that says nothing may stay: %v", err)
	}
}

// All who come at the same time share one sign-in, also if the server refuses it. That counts for a while, and not for ever.
func TestOneSignInForAll(t *testing.T) {
	for _, password := range []string{testssh.Password, "wrong"} {
		t.Run(password, func(t *testing.T) {
			ws := newWays(t, nil)
			server, over := start(t, "gate", nil, testssh.Config{})
			over.Options["pass"] = obscure.MustObscure(password)
			target := echo(t)
			var all sync.WaitGroup
			var failed atomic.Int32
			for range 20 {
				all.Go(func() {
					w, err := ws.Get(over)
					if err != nil {
						t.Error(err)
						return
					}
					defer w.Release()
					if err := talk(proxyOf(t, w), target); err != nil {
						failed.Add(1)
						if e := (*Error)(nil); !errors.As(w.Failure(target, time.Time{}), &e) || e.Kind != NoSignIn || !e.Refused {
							t.Errorf("the reason is %v", w.Failure(target, time.Time{}))
						}
					}
				})
			}
			all.Wait()
			if want := map[bool]int32{true: 0, false: 20}[password == testssh.Password]; failed.Load() != want {
				t.Errorf("%d have failed, want %d", failed.Load(), want)
			}
			if n := server.Connections(); n != 1 {
				t.Errorf("%d connections", n)
			}
		})
	}
	t.Run("later", func(t *testing.T) {
		ws := newWays(t, func(l *Limits) { l.Refused = time.Millisecond })
		server, over := start(t, "gate", nil, testssh.Config{})
		over.Options["pass"] = obscure.MustObscure("wrong")
		w := get(t, ws, over)
		for range 2 {
			if err := w.Open(t.Context()); err == nil {
				t.Error("a wrong password works")
			}
			time.Sleep(2 * time.Millisecond)
		}
		if n := server.WrongPasswords(); n != 2 {
			t.Errorf("%d attempts, want 2", n)
		}
	})
}

// A change makes a new way for those who come later, also for a way over the changed one. Whoever has the old one keeps it.
func TestForget(t *testing.T) {
	ws := newWays(t, nil)
	first, one := start(t, "first", nil, testssh.Config{})
	outer := get(t, ws, one)
	second, two := start(t, "second", outer, testssh.Config{})
	inner, target := get(t, ws, two), echo(t)
	if again := get(t, ws, two); again != inner {
		t.Error("two ways over one connection")
	}
	inner.Release()
	socks := proxyOf(t, inner)
	if err := talk(socks, target); err != nil {
		t.Fatal(err)
	}

	ws.Forget("first")
	if err := talk(socks, target); err != nil {
		t.Errorf("the old way has ended: %v", err)
	}
	newOuter := get(t, ws, one)
	two = after(newOuter, two)
	newInner := get(t, ws, two)
	if newOuter == outer || newInner == inner {
		t.Error("an old way for somebody new")
	}
	if err := talk(proxyOf(t, newInner), target); err != nil {
		t.Fatal(err)
	}
	outer.Release()
	if err := talk(socks, target); err != nil {
		t.Errorf("a way has ended while another one leads over it: %v", err)
	}
	inner.Release()
	for _, server := range []*testssh.Server{first, second} {
		waitFor(t, "the old connection to end", func() bool { return server.OpenConnections() == 1 })
	}
	if err := talk(socks, target); err == nil {
		t.Error("the password of an old way still works")
	}
	two.Label = func() string { return "new name" }
	if get(t, ws, two) != newInner {
		t.Error("another name, and another way")
	}
	// Somebody who has read the options before a change gets no way of those who come later.
	two.Options = map[string]string{"user": testssh.User}
	if get(t, ws, two) == newInner {
		t.Error("other options, and the same way")
	}
}

// The failure for one server is not that of another one, and an old one does not count.
func TestFailure(t *testing.T) {
	ws := newWays(t, nil)
	forbidden, ofIPv4 := "[::1]:9", "192.0.2.1:9"
	_, over := start(t, "gate", nil, testssh.Config{Forward: func(address string) (string, error) {
		if address == forbidden || address == ofIPv4 {
			return "", testssh.ErrForbidden
		}
		return address, nil
	}})
	w, target := get(t, ws, over), echo(t)
	socks := proxyOf(t, w)
	before := time.Now()
	if err := talk(socks, forbidden); err == nil || !strings.Contains(err.Error(), "socks connect") {
		t.Errorf("the client gets %v", err)
	}
	var e *Error
	if !errors.As(w.Failure(forbidden, before), &e) || e.Kind != Forbidden || e.Target != forbidden {
		t.Errorf("the reason is %v", w.Failure(forbidden, before))
	}
	if w.Failure("[0:0:0::1]:9", before) == nil {
		t.Error("the same address in other words has no failure")
	}
	// The SOCKS client makes an address of IPv4 of this one.
	if err := talk(socks, "[::ffff:192.0.2.1]:9"); err == nil || w.Failure("[::ffff:192.0.2.1]:9", before) == nil {
		t.Errorf("an address of IPv4 in the form of IPv6 has no failure (%v)", err)
	}
	if err := w.Failure(forbidden, time.Now()); err != nil {
		t.Errorf("an old failure: %v", err)
	}
	if err := talk(socks, target); err != nil {
		t.Fatal(err)
	}
	if err := w.Failure(target, before); err != nil {
		t.Errorf("a failure of another server: %v", err)
	}
}

// One server behind a healthy one takes connections and says nothing. That does not end the connections of the others.
func TestSilentTarget(t *testing.T) {
	ws := newWays(t, nil)
	never := make(chan struct{})
	const silent = "192.0.2.1:22"
	server, over := start(t, "gate", nil, testssh.Config{Forward: func(address string) (string, error) {
		if address == silent {
			<-never
		}
		return address, nil
	}})
	defer close(never)
	w := get(t, ws, over)
	other := connect(t, w, echo(t))
	ws.limits.Dial = 200 * time.Millisecond // only now, because the other one may be slow
	var e *Error
	if _, err := w.Dial(t.Context(), silent); !errors.As(err, &e) || e.Kind != NoTarget || e.Target != silent {
		t.Errorf("the reason is %v", err)
	}
	if err := sayHello(other); err != nil || server.Connections() != 1 {
		t.Errorf("the other connection: %v, and %d connections to the server on the way", err, server.Connections())
	}
}

// An address with a typing error is not sent, and it does not end the connections of the others.
func TestWrongTarget(t *testing.T) {
	ws := newWays(t, nil)
	target := echo(t)
	var asked atomic.Int32
	server, over := start(t, "gate", nil, testssh.Config{Forward: func(address string) (string, error) {
		if asked.Add(1); address != target {
			return "", errors.New("it was asked for " + address)
		}
		return address, nil
	}})
	w := get(t, ws, over)
	other := connect(t, w, target)
	for _, wrong := range []string{
		"127.0.0.1:222222", "127.0.0.1:-5", "127.0.0.1:+22", "127.0.0.1:ssh", "127.0.0.1:", "127.0.0.1", "[::1:22", "::1:22", ":22",
		"a]b:22", "a\x00b:22", strings.Repeat("a", 256) + ":22",
	} {
		var e *Error
		if _, err := w.Dial(t.Context(), wrong); !errors.As(err, &e) || e.Kind != NoTarget || e.Target != wrong || e.About != "" {
			t.Errorf("%.40q: %v", wrong, err)
		}
	}
	if err := talk(proxyOf(t, w), "a]b:22"); err == nil || !strings.Contains(err.Error(), "socks connect") {
		t.Errorf("a wrong name from rclone: %v", err)
	}
	if err := sayHello(other); err != nil || server.Connections() != 1 || asked.Load() != 1 {
		t.Errorf("the other connection: %v; %d connections and %d questions to the server on the way", err, server.Connections(), asked.Load())
	}
}

// fill writes to a connection until that fails, and sends the error.
func fill(c net.Conn) <-chan error {
	failed := make(chan error, 1)
	go func() {
		part := make([]byte, 1<<20)
		for {
			if _, err := c.Write(part); err != nil {
				failed <- err
				return
			}
		}
	}()
	return failed
}

// swallow starts a server that reads nothing.
func swallow(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	return l.Addr().String()
}

// heldConn is a connection over a server of OpenSSH that still holds data for the other end, which takes nothing more: the server
// does not answer when we close it, so nothing that waits for the connection gets to know.
type heldConn struct{ net.Conn }

func (heldConn) Close() error { return nil }

// The second server on the way freezes while a copy sends to it, and somebody else connects over it. When that is noticed, the copy
// ends, and the other one goes on over a new connection. Nobody waits for the connection between the two servers.
func TestFrozenBehindAnother(t *testing.T) {
	ws := newWays(t, func(l *Limits) { l.Alive, l.Dial = 500*time.Millisecond, time.Hour })
	_, one := start(t, "first", nil, testssh.Config{})
	outer := get(t, ws, one)
	second, two := start(t, "second", outer, testssh.Config{})
	dial := two.Dial
	two.Dial = func(ctx context.Context) (net.Conn, error) {
		c, err := dial(ctx)
		if err != nil {
			return nil, err
		}
		return heldConn{c}, nil
	}
	inner := get(t, ws, two)
	failed := fill(connect(t, inner, swallow(t)))
	select {
	case err := <-failed:
		t.Fatalf("the copy has ended before: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	second.StallConnections()
	target, connected := echo(t), make(chan error, 1)
	go func() {
		c, err := inner.Dial(t.Context(), target)
		if err == nil {
			_ = c.Close()
		}
		connected <- err
	}()
	late := time.After(20 * time.Second)
	select {
	case <-failed:
	case <-late:
		t.Fatal("the copy still waits")
	}
	select {
	case err := <-connected:
		if err != nil {
			t.Errorf("whoever has connected at that moment gets %v", err)
		}
	case <-late:
		t.Fatal("the other one still waits")
	}
	if err := talk(proxyOf(t, inner), target); err != nil {
		t.Errorf("the next use: %v", err)
	}
}

// staysOpen reads what comes all the time on a connection, for a while. The result is false if the connection has ended because this
// computer has stood still for longer than the limit: nothing has come then, and the end is right.
func staysOpen(t *testing.T, c net.Conn, long, limit time.Duration) bool {
	t.Helper()
	start := time.Now()
	for before, now := start, start; now.Sub(start) < long; before, now = now, time.Now() {
		if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
			if silent := time.Since(before); silent < limit { // and that has the byte before in it
				t.Fatalf("a connection that is used has ended after %v, and %v after a byte: %v", time.Since(start), silent, err)
			}
			return false
		}
	}
	return true
}

// A connection on which nothing moves ends after a while, also if somebody still wants to write to it: its target may take nothing
// more, and rclone has given it up long ago. As long as anything comes in one direction, it stays.
func TestNothingMoves(t *testing.T) {
	const still = time.Second
	ws := newWays(t, func(l *Limits) { l.Still = still })
	_, over := start(t, "gate", nil, testssh.Config{})
	w := get(t, ws, over)
	talks, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer talks.Close()
	go func() {
		for {
			c, err := talks.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				for err := error(nil); err == nil; {
					time.Sleep(still / 20)
					_, err = io.WriteString(c, ".")
				}
			}()
		}
	}()
	failed := fill(connect(t, w, swallow(t)))
	for tries, isOpen := 1, false; !isOpen; tries++ {
		if tries > 10 {
			t.Fatal("this computer always stands still")
		}
		isOpen = staysOpen(t, connect(t, w, talks.Addr().String()), 2*still, still)
	}
	select {
	case <-failed:
	case <-time.After(20 * time.Second):
		t.Error("the connection is still there")
	}
}

// A connection that was lost is made again at its next use, also if nobody has noticed the end yet. A check finds out when the
// server does not answer any more.
func TestLostConnection(t *testing.T) {
	ws := newWays(t, func(l *Limits) { l.Alive = 200 * time.Millisecond })
	server, over := start(t, "gate", nil, testssh.Config{})
	w, target := get(t, ws, over), echo(t)
	for range 50 {
		c, err := w.Dial(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		server.DropConnections()
	}
	for range 2 {
		if err := w.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	before := server.Connections()
	server.StallConnections()
	if err := w.Check(t.Context()); err != nil || server.Connections() != before+1 {
		t.Errorf("a check after the server has frozen: %v, %d new connections", err, server.Connections()-before)
	}
	server.Close()
	if err := w.Check(t.Context()); err == nil {
		t.Error("a check without a server works")
	}
}

// On a slow line, the answer to our question can take long. The connection stays as long as anything else comes, and ends when
// nothing does.
func TestSlowLine(t *testing.T) {
	const limit = time.Second
	ws := newWays(t, func(l *Limits) { l.Alive = limit })
	_, over := start(t, "gate", nil, testssh.Config{})
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(key)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	silent := make(chan struct{})
	serve := func(nc net.Conn) {
		_, channels, _, err := ssh.NewServerConn(nc, config) // nobody answers the requests
		if err != nil {
			return // which the test hears from Dial
		}
		asked, isOpen := <-channels
		if !isOpen {
			return
		}
		channel, _, err := asked.Accept()
		if err != nil {
			return
		}
		for {
			select {
			case <-silent:
				return
			case <-time.After(limit / 50):
				if _, err := channel.Write([]byte(".")); err != nil {
					return
				}
			}
		}
	}
	go func() {
		for {
			nc, err := l.Accept()
			if err != nil {
				return
			}
			go serve(nc)
		}
	}()
	over.Address = l.Addr().String()
	over.Key = func(context.Context) (ssh.PublicKey, []string, error) {
		return key.PublicKey(), []string{ssh.KeyAlgoED25519}, nil
	}
	w := get(t, ws, after(nil, over))
	var c net.Conn
	for tries, isOpen := 1, false; !isOpen; tries++ {
		if tries > 10 {
			t.Fatal("this computer always stands still")
		}
		if c, err = w.Dial(t.Context(), "nas.example:22"); err != nil {
			t.Fatal(err)
		}
		isOpen = staysOpen(t, c, 4*limit, limit)
	}
	close(silent)
	if _, err := io.ReadAll(c); err != nil && !errors.Is(err, io.EOF) {
		t.Errorf("the end is %v", err)
	}
}

// A server gets nothing from us as long as nobody has approved its key.
func TestNothingWithoutAKey(t *testing.T) {
	ws := newWays(t, nil)
	server, over := start(t, "gate", nil, testssh.Config{})
	unknown := errors.New("not approved")
	over.Key = func(context.Context) (ssh.PublicKey, []string, error) { return nil, nil, unknown }
	if err := get(t, ws, over).Open(t.Context()); !errors.Is(err, unknown) || server.Connections() != 0 {
		t.Errorf("error %v, %d connections", err, server.Connections())
	}
	foreign := testssh.NewKey(t, ssh.KeyAlgoED25519).PublicKey()
	over.ID, over.Key = "another", func(context.Context) (ssh.PublicKey, []string, error) {
		return foreign, []string{ssh.KeyAlgoED25519}, nil
	}
	if err := get(t, ws, over).Open(t.Context()); err == nil || server.LoginAttempts() != 0 {
		t.Errorf("error %v, %d login attempts", err, server.LoginAttempts())
	}
}

// Close ends everything, whatever state it is in, and does not wait for a server.
func TestClose(t *testing.T) {
	ws := newWays(t, nil)
	server, over := start(t, "gate", nil, testssh.Config{})
	w, target := get(t, ws, over), echo(t)
	c, err := proxy.SOCKS5Dial("tcp", target, proxyOf(t, w), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, silent := start(t, "silent", nil, testssh.Config{})
	l, err := net.Listen("tcp", "127.0.0.1:0") // nobody accepts anything here
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	silent.Dial = func(ctx context.Context) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", l.Addr().String())
	}
	waiting := get(t, ws, silent)
	ended := make(chan error, 1)
	go func() { ended <- waiting.Open(context.Background()) }()
	waitFor(t, "the attempt", func() bool { waiting.mu.Lock(); defer waiting.mu.Unlock(); return waiting.attempt != nil })
	server.Freeze()
	defer server.Unfreeze()
	closeAll(t, ws)
	if err := <-ended; err == nil {
		t.Error("the way to a silent server is open")
	}
	if _, err := io.ReadAll(c); errors.Is(err, context.DeadlineExceeded) {
		t.Error("a connection is still open")
	}
	if _, err := ws.Get(over); err == nil {
		t.Error("a new way after the end")
	}
	if err := w.Open(t.Context()); err == nil {
		t.Error("an old way after the end")
	}
	w.Release()
	closeAll(t, ws)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting: %s", what)
		}
	}
}

// A server that is silent from its first use on is said to be silent. Nobody has given up.
func TestSilentFromItsFirstUse(t *testing.T) {
	ws := newWays(t, func(l *Limits) { l.Alive, l.Dial = 300*time.Millisecond, time.Hour })
	var server *testssh.Server
	server, over := start(t, "gate", nil, testssh.Config{Forward: func(address string) (string, error) {
		server.Freeze()
		return address, nil
	}})
	_, err := get(t, ws, over).Dial(t.Context(), echo(t))
	var e *Error
	if !errors.As(err, &e) || e.Kind != Unreachable || e.About != "gate" || !errors.Is(err, errSilent) {
		t.Errorf("got %v", err)
	}
}
