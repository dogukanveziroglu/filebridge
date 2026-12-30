// Package way leads to servers that can only be reached through another SSH server, as ProxyJump does in SSH. The engine signs
// in to the server in between, and rclone gets a SOCKS server on 127.0.0.1 that ends there. See docs/design/engine.md, section 5.
package way

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// Limits are the times of all ways.
type Limits struct {
	// SignIn is how long one server may take from the first packet to the end of the sign-in, and Dial how long it may take to
	// reach the next one. In a chain, each server has that time for itself.
	SignIn time.Duration
	Dial   time.Duration
	// Agent is how long the SSH agent may take for one sign-in: it can ask a person before each use of a key.
	Agent time.Duration
	// Alive is the time between two signs of life, and how long an answer may take. A server that does not answer is lost.
	Alive time.Duration
	// Refused is how long a refused sign-in counts for everybody. Some servers shut a computer out after a few of them.
	Refused time.Duration
	// Unused is how long a way stays open after its last user.
	Unused time.Duration
	// Greeting is how long a program may take to sign in to the SOCKS server.
	Greeting time.Duration
	// Still is how long a connection may stay on which nothing moves in either direction.
	Still time.Duration
}

// DefaultLimits are those of the engine.
var DefaultLimits = Limits{
	SignIn:   15 * time.Second,
	Dial:     15 * time.Second,
	Agent:    2 * time.Minute, // as long as a server of OpenSSH waits for a sign-in
	Alive:    15 * time.Second,
	Refused:  30 * time.Second,
	Unused:   time.Minute,
	Greeting: 10 * time.Second,
	Still:    6 * time.Minute, // rclone gives a connection up after 5
}

// Server is an SSH server that leads to others.
type Server struct {
	ID      string            // of its connection
	Label   func() string     // its name at the moment, for errors: with another one, it is the same way
	Address string            // as host:port
	Version string            // what we say to be, such as SSH-2.0-rclone
	Options map[string]string // of its connection, with obscured passwords as in rclone
	Before  *Way              // the way to this server, or nil
	// Dial connects to it, over Before if there is one.
	Dial func(ctx context.Context) (net.Conn, error)
	// Key returns the approved key of the server and the algorithms to ask for. It fails if there is none, and then nothing
	// is sent to the server.
	Key func(ctx context.Context) (key ssh.PublicKey, algorithms []string, err error)
	// SignIn calls try with the options to change for a sign-in, and once more if the first one was refused for a reason that
	// others do not have.
	SignIn func(try func(changed map[string]string) error) error
	// Changed looks for the reason of a connection that has ended before the sign-in. It returns nil if it finds none.
	Changed func(ctx context.Context, err error) error
}

// Kind says at which point a way has failed.
type Kind int

// The points at which a way can fail.
const (
	Unreachable Kind = iota // the server between us and the target does not answer, or the connection to it is lost
	NoSignIn                // it has the right key, and the sign-in has failed
	Forbidden               // it does not lead to the target
	NoTarget                // it cannot reach the target
)

// Error is a failure on a way.
type Error struct {
	Server Server // the one between us and the target
	Kind   Kind
	Target string // for Forbidden and NoTarget, as host:port
	// About is the id of the connection whose server has the problem. It is empty if that is the target of Dial.
	About string
	// Refused says that the server has said no to the user, the password or the key.
	Refused bool
	// Asked is a question of the server that has got the password for an answer, and does not look like one for it.
	Asked string
	Err   error
}

func (e *Error) Error() string {
	switch e.Kind {
	case NoSignIn:
		return fmt.Sprintf("cannot sign in to %s: %v", e.Server.Address, e.Err)
	case Forbidden:
		return fmt.Sprintf("%s does not allow connections to %s: %v", e.Server.Address, e.Target, e.Err)
	case NoTarget:
		return fmt.Sprintf("%s cannot reach %s: %v", e.Server.Address, e.Target, e.Err)
	}
	return fmt.Sprintf("cannot reach %s: %v", e.Server.Address, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

var (
	errClosed = errors.New("the way is closed")
	errKey    = errors.New("the server has shown another key")
)

// Ways are all ways of the engine. Everybody who goes through the same connection shares one.
type Ways struct {
	limits Limits
	hide   func(secret string)
	log    func(text string)
	ctx    context.Context
	stop   context.CancelFunc
	work   sync.WaitGroup // added to under mu, or by what it counts already

	mu       sync.Mutex
	closed   bool
	listener net.Listener
	pending  []net.Conn // those that have not signed in, oldest first
	made     int
	byID     map[string]*Way // the one that new users get
	byName   map[string]*Way // all that are open, by the user name for the SOCKS server
}

// New returns no ways yet. hide gets every password before its first use, and log what becomes of the connections.
func New(limits Limits, hide, log func(string)) *Ways {
	w := &Ways{limits: limits, hide: hide, log: log, byID: make(map[string]*Way), byName: make(map[string]*Way)}
	w.ctx, w.stop = context.WithCancel(context.Background())
	return w
}

// Way is the connection to a server that leads to others. It is made at the first use, and again after it was lost.
type Way struct {
	Server
	ways           *Ways
	name, password string // for the SOCKS server
	ctx            context.Context
	stop           context.CancelFunc

	users  int         // guarded by Ways.mu
	unused *time.Timer // the same
	asks   atomic.Bool // whether the attempt waits for the SSH agent

	mu       sync.Mutex
	client   *client  // nil if there is no connection
	attempt  *attempt // to connect, or nil
	refused  failure  // the last sign-in, if the server has refused it
	failures map[string]failure
}

// client is a connection to a server that has signed us in.
type client struct {
	*ssh.Client
	conn *heardConn
	// lost ends when nobody may use it any more. The connection itself can end much later: if it leads over another server, that one
	// first has to get rid of what it still holds for this one.
	lost context.Context
	lose context.CancelFunc
}

func (c *client) end() {
	c.lose()
	_ = c.Close()
}

// heardConn remembers when something has last come from the server.
type heardConn struct {
	net.Conn
	last atomic.Int64 // in nanoseconds
}

func (c *heardConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

type attempt struct {
	done   chan struct{} // closed when the rest is set
	client *client
	err    error
}

type failure struct {
	err error
	at  time.Time
}

// Get returns the way over a server. The caller has to call Release when nothing uses it any more.
func (ws *Ways) Get(server Server) (*Way, error) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.closed {
		return nil, errClosed
	}
	w := ws.byID[server.ID]
	// Whoever has read the options before a change must not get the way of those who come later, and the other way round.
	if w == nil || w.Before != server.Before || w.Address != server.Address || !maps.Equal(w.Options, server.Options) {
		ws.forget(server.ID)
		ws.made++
		w = &Way{Server: server, ways: ws, name: fmt.Sprintf("way%d", ws.made), password: rand.Text() + rand.Text(), failures: make(map[string]failure)}
		w.ctx, w.stop = context.WithCancel(ws.ctx)
		w.unused = time.AfterFunc(ws.limits.Unused, func() { ws.closeUnused(w) })
		ws.hide(w.password)
		if w.Before != nil {
			w.Before.hold()
		}
		ws.byID[server.ID], ws.byName[w.name] = w, w
	}
	w.hold()
	return w, nil
}

// hold counts one more user. The caller holds Ways.mu.
func (w *Way) hold() {
	w.users++
	w.unused.Stop()
}

// Release gives a way back.
func (w *Way) Release() {
	w.ways.mu.Lock()
	defer w.ways.mu.Unlock()
	w.release()
}

func (w *Way) release() {
	w.users--
	switch {
	case w.users > 0 || w.ways.closed:
	case w.ways.byID[w.ID] == w:
		w.unused.Reset(w.ways.limits.Unused)
	default:
		w.close()
	}
}

func (ws *Ways) closeUnused(w *Way) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if w.users > 0 || ws.closed || ws.byName[w.name] != w {
		return
	}
	if ws.byID[w.ID] == w {
		if w.isSigningIn() { // perhaps a person is asked for it, and would be asked again; the time begins after that
			return
		}
		delete(ws.byID, w.ID)
	}
	w.close()
}

// beginUnused starts the time again after which a way without users closes.
func (ws *Ways) beginUnused(w *Way) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if w.users == 0 && !ws.closed && ws.byID[w.ID] == w {
		w.unused.Reset(ws.limits.Unused)
	}
}

func (w *Way) isSigningIn() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.attempt != nil
}

// close ends the connection. The caller holds Ways.mu.
func (w *Way) close() {
	delete(w.ways.byName, w.name)
	w.unused.Stop()
	w.stop()
	if w.Before != nil {
		w.Before.release()
	}
}

// Forget makes the next user of a connection get a new way. Those who have one keep it. Call it after a change of the connection:
// a refused sign-in is forgotten too. The ways that lead through this one are replaced at their next use, because they begin with
// another one then.
func (ws *Ways) Forget(id string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if !ws.closed {
		ws.forget(id)
	}
}

// Forgive forgets that the server of a connection has refused a sign-in. Call it after one that worked.
func (ws *Ways) Forgive(id string) {
	ws.mu.Lock()
	w := ws.byID[id]
	ws.mu.Unlock()
	if w != nil {
		w.forgive()
	}
}

func (w *Way) forgive() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refused = failure{}
}

func (ws *Ways) forget(id string) {
	w := ws.byID[id]
	delete(ws.byID, id)
	if w != nil && w.users == 0 {
		w.close()
	}
}

// Close ends all ways and the SOCKS server, and waits until nothing uses them any more, but not longer than ctx.
func (ws *Ways) Close(ctx context.Context) error {
	ws.mu.Lock()
	ws.closed = true
	ws.stop()
	if ws.listener != nil {
		_ = ws.listener.Close()
	}
	pending := slices.Clone(ws.pending)
	for _, w := range ws.byName {
		w.unused.Stop()
	}
	ws.mu.Unlock()
	for _, c := range pending {
		_ = c.Close()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ws.work.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// goOn runs fn in a goroutine that Close waits for, unless Close has begun already.
func (ws *Ways) goOn(fn func()) bool {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.closed {
		return false
	}
	ws.work.Go(fn)
	return true
}

// Open signs in to the server if that has not been done yet.
func (w *Way) Open(ctx context.Context) error {
	_, _, err := w.open(ctx)
	return err
}

// Check is Open that asks the server for a sign of life if the connection has been there before, and does not take an earlier
// refusal for an answer.
func (w *Way) Check(ctx context.Context) error {
	w.forgive()
	c, isNew, err := w.open(ctx)
	if err != nil || isNew {
		return err
	}
	if w.isAlive(c) {
		return nil
	}
	w.drop(c)
	return w.Open(ctx)
}

// drop ends a connection, and nobody gets it any more.
func (w *Way) drop(c *client) {
	w.mu.Lock()
	if w.client == c {
		w.client = nil
	}
	w.mu.Unlock()
	c.end()
}

// open returns the connection to the server. Calls that arrive together share one sign-in, which does not depend on how long
// each of them waits. isNew says that it was made for this call.
func (w *Way) open(ctx context.Context) (c *client, isNew bool, err error) {
	w.mu.Lock()
	if w.client != nil {
		defer w.mu.Unlock()
		return w.client, false, nil
	}
	if w.refused.err != nil && time.Since(w.refused.at) < w.ways.limits.Refused {
		defer w.mu.Unlock()
		return nil, false, w.refused.err
	}
	a := w.attempt
	isFirst := a == nil
	if isFirst {
		a = &attempt{done: make(chan struct{})}
		w.attempt = a
	}
	w.mu.Unlock()
	if isFirst && !w.ways.goOn(func() { w.connect(a) }) {
		return nil, false, errClosed // for good, so the attempt can stay
	}
	select {
	case <-a.done:
		return a.client, true, a.err
	case <-w.ctx.Done():
		return nil, false, errClosed
	case <-ctx.Done():
		if err := w.WaitsForAgent(); err != nil {
			return nil, false, err
		}
		return nil, false, &Error{Server: w.Server, Kind: Unreachable, About: w.ID, Err: context.Cause(ctx)}
	}
}

// WaitsForAgent returns an error that says so if the sign-in waits for the SSH agent at the moment, for somebody who cannot wait for
// it any longer.
func (w *Way) WaitsForAgent() error {
	if w.asks.Load() {
		return &Error{Server: w.Server, Kind: NoSignIn, About: w.ID, Err: ErrAgent}
	}
	if w.Before != nil {
		return w.Before.WaitsForAgent()
	}
	return nil
}

func (w *Way) connect(a *attempt) {
	defer w.ways.beginUnused(w)
	var refusal error
	a.client, refusal, a.err = w.signIn(w.ctx)
	gone := make(chan struct{})
	if a.err != nil {
		w.ways.log(fmt.Sprintf("the way over %s (%s) does not open: %v", w.Address, w.ID, a.err))
	} else {
		w.ways.log(fmt.Sprintf("the way over %s (%s) is open", w.Address, w.ID))
		unhook := context.AfterFunc(w.ctx, a.client.end)
		w.ways.work.Go(func() {
			err := a.client.Wait()
			w.ways.log(fmt.Sprintf("the way over %s (%s) has ended: %v", w.Address, w.ID, err))
			unhook()
			close(gone)
			w.drop(a.client)
		})
		w.ways.work.Go(func() { w.watch(a.client, gone) })
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.attempt = nil
	w.refused = failure{}
	select {
	case <-gone: // already
	default:
		w.client = a.client
	}
	if a.err != nil && refusal != nil {
		if errors.As(a.err, new(*Error)) {
			// It can know more, such as what is wrong with a certificate. And if the connection was lost before the last try, nobody
			// knows whether that would have been refused too.
			refusal = a.err
		}
		w.refused = failure{refusal, time.Now()}
	}
	close(a.done)
}

// isRefusal reports whether a server has said no to the user, the password or the key.
func isRefusal(err error) bool {
	text := err.Error()
	return strings.Contains(text, "ssh: unable to authenticate") || strings.Contains(strings.ToLower(text), "too many authentication failures")
}

// watch ends a connection whose server does not answer any more. Without that, a copy would hang for minutes.
func (w *Way) watch(c *client, gone <-chan struct{}) {
	for {
		select {
		case <-gone:
			return
		case <-time.After(w.ways.limits.Alive):
		}
		if !w.isAlive(c) {
			w.drop(c)
			return
		}
	}
}

// isAlive asks the server for a sign of life. On a slow line, the question waits behind the data of a copy, so as long as anything
// comes from the server, there is more time for the answer. If the result is false, the caller has to drop the connection.
func (w *Way) isAlive(c *client) bool {
	answer := make(chan error, 1)
	asked := time.Now()
	go func() { // it ends with the connection
		_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
		answer <- err
	}()
	for {
		select {
		case err := <-answer:
			return err == nil
		case <-time.After(w.ways.limits.Alive):
		}
		if c.conn.last.Load() < asked.UnixNano() {
			return false
		}
		asked = time.Now()
	}
}

// signIn connects to the server. refusal is what it has said to one of the tries, also if the last one has ended otherwise.
func (w *Way) signIn(ctx context.Context) (c *client, refusal, err error) {
	if w.Before != nil {
		if err := w.Before.Open(ctx); err != nil {
			return nil, nil, err
		}
	}
	key, algorithms, err := w.Key(ctx)
	if err != nil {
		return nil, nil, err
	}
	err = w.SignIn(func(changed map[string]string) (err error) {
		options := maps.Clone(w.Options)
		maps.Copy(options, changed)
		c, err = w.signInWith(ctx, options, key, algorithms)
		if e := (*Error)(nil); errors.As(err, &e) && e.Refused && e.About == w.ID {
			refusal = err
		}
		return err
	})
	return c, refusal, err
}

// signInWith is one try. It sends nothing before the server has shown the approved key.
func (w *Way) signInWith(ctx context.Context, options map[string]string, key ssh.PublicKey, algorithms []string) (*client, error) {
	t := newTrial(ctx, w.ways.limits, &w.asks)
	defer t.close()
	login, err := newLogin(t, options)
	if err != nil {
		return nil, &Error{Server: w.Server, Kind: NoSignIn, About: w.ID, Err: err}
	}
	dialled, err := w.Server.Dial(t.ctx)
	if err != nil {
		if e := (*Error)(nil); errors.As(err, &e) { // of the way to this server
			if before := *e; before.About == "" {
				before.About = w.ID
				return nil, &before
			}
			return nil, err
		}
		if w.Before != nil { // it has said what is wrong, such as a key of its own that has changed
			return nil, err
		}
		return nil, &Error{Server: w.Server, Kind: Unreachable, About: w.ID, Err: err}
	}
	conn := &heardConn{Conn: dialled}
	unhook := context.AfterFunc(t.ctx, func() { _ = conn.Close() })
	defer unhook()
	isRight := false
	c, channels, requests, err := ssh.NewClientConn(conn, w.Address, &ssh.ClientConfig{
		User:              options["user"],
		Auth:              login.methods,
		AuthCallback:      login.next,
		ClientVersion:     w.Version,
		HostKeyAlgorithms: algorithms,
		HostKeyCallback: func(_ string, _ net.Addr, seen ssh.PublicKey) error {
			if isRight = string(seen.Marshal()) == string(key.Marshal()); !isRight {
				return errKey
			}
			return nil
		},
	})
	switch {
	case err == nil:
		lost, lose := context.WithCancel(context.Background())
		return &client{ssh.NewClient(c, channels, requests), conn, lost, lose}, nil
	case ctx.Err() != nil:
		err = errClosed
	case t.ctx.Err() != nil:
		err = context.Cause(t.ctx)
	}
	_ = conn.Close()
	if !isRight {
		if changed := w.Changed(ctx, err); changed != nil {
			return nil, changed
		}
		return nil, &Error{Server: w.Server, Kind: Unreachable, About: w.ID, Err: err}
	}
	return nil, &Error{Server: w.Server, Kind: NoSignIn, About: w.ID, Refused: isRefusal(err), Asked: login.asked, Err: err}
}

// lostConn is a connection over a server, with what is closed when that server is lost.
type lostConn struct {
	net.Conn
	lost context.Context
}

func (c lostConn) CloseWrite() error { return c.Conn.(interface{ CloseWrite() error }).CloseWrite() }

// Dial connects to a server behind this one. The connection has no deadlines, because the SSH library has none for it.
func (w *Way) Dial(ctx context.Context, target string) (net.Conn, error) {
	c, err := w.dial(ctx, target)
	if err != nil {
		return nil, err // and not a lostConn in the interface
	}
	return c, nil
}

func (w *Way) dial(ctx context.Context, target string) (far lostConn, err error) {
	if err := checkTarget(target); err != nil {
		return far, &Error{Server: w.Server, Kind: NoTarget, Target: target, Err: err}
	}
	for {
		c, isNew, err := w.open(ctx)
		if err != nil {
			return far, err
		}
		limited, cancel := context.WithTimeout(ctx, w.ways.limits.Dial)
		unhook := context.AfterFunc(c.lost, cancel)
		conn, err := c.DialContext(limited, "tcp", target)
		isLate, isLost := limited.Err() != nil, c.lost.Err() != nil
		unhook()
		cancel()
		var refused *ssh.OpenChannelError
		switch {
		case err == nil:
			return lostConn{conn, c.lost}, nil
		case errors.As(err, &refused) && (refused.Reason == ssh.Prohibited || refused.Reason == ssh.UnknownChannelType):
			// The second is the answer of a server that knows no such connections, or has them switched off. Neither goes away by itself.
			return far, &Error{Server: w.Server, Kind: Forbidden, Target: target, About: w.ID, Err: err}
		case refused != nil:
			return far, &Error{Server: w.Server, Kind: NoTarget, Target: target, Err: err}
		case isLate && !isLost:
			return far, &Error{Server: w.Server, Kind: NoTarget, Target: target, Err: errSilent}
		case isNew && isLost:
			return far, &Error{Server: w.Server, Kind: Unreachable, About: w.ID, Err: errSilent}
		case isNew:
			return far, &Error{Server: w.Server, Kind: Unreachable, About: w.ID, Err: err}
		}
		w.drop(c) // it was lost, and nobody had noticed
	}
}

// maxHost is the length of the longest name of a server that fits into a request to a SOCKS server.
const maxHost = 255

// checkTarget returns an error for an address that no server can have. The library refuses some of them itself, without a word to the
// server in between, and that looks like a lost connection. Others make that server end the connection, and everybody uses the same one.
func checkTarget(target string) error {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return err
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("the port %q is no number from 0 to 65535", port)
	}
	if host == "" || len(host) > maxHost || strings.ContainsRune(host, 0) {
		return errors.New("this cannot be the name of a server")
	}
	return nil
}

// Failure returns why the last connection to a server behind this one has failed for rclone, which only gets to know that it
// has. It is nil if that was before since, or if it worked later.
func (w *Way) Failure(target string, since time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if f := w.failures[tidied(target)]; f.at.After(since) {
		return f.err
	}
	return nil
}

func (w *Way) note(target string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	target = tidied(target)
	if delete(w.failures, target); err != nil {
		w.failures[target] = failure{err, time.Now()}
	}
}

// tidied returns an address as the SOCKS server gets it: an IP address can be written in several ways, and one of IPv4 also as one of
// IPv6.
func tidied(target string) string {
	if at, err := netip.ParseAddrPort(target); err == nil {
		return netip.AddrPortFrom(at.Addr().Unmap(), at.Port()).String()
	}
	return target
}
