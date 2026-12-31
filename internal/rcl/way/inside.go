package way

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// This file lets everybody use one connection to a server that asks a person at each sign-in. rclone makes a connection for everything that it
// does at the same time. Here each of them ends in this process, at an SSH server that knows only the password of the way, and what is a
// connection for rclone is a channel in the one connection to the real server, as with ControlMaster in ssh. Neither rclone nor the server knows
// of that.

// insidePrefix comes before the name of a way at the SOCKS server for whoever wants a channel in it, and not what is behind it.
const insidePrefix = "in-"

// errFull says that the server allows no more channels at the same time, which is MaxSessions in OpenSSH.
var errFull = errors.New("the server allows no more at the same time over one sign-in")

// Access is how an SSH client in this process gets into the connection of a way.
type Access struct {
	Proxy    string // for the option socks_proxy
	HostKey  string // the key of the server in this process, as in a line of known_hosts
	Password string
}

type inside struct {
	key  ssh.Signer
	line string
}

func newInside() (*inside, error) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	key, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return nil, err
	}
	return &inside{key, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.PublicKey())))}, nil
}

// Inside returns the access to the connection of this way. The address of the server and the user do not matter there.
func (w *Way) Inside() (Access, error) {
	in, err := w.ways.inside()
	if err != nil {
		return Access{}, err
	}
	proxy, err := w.Proxy()
	return Access{Proxy: insidePrefix + proxy, HostKey: in.line, Password: w.password}, err
}

// serveInside is the SSH server for one connection of rclone.
func (w *Way) serveInside(ours net.Conn, c *client) {
	in, err := w.ways.inside()
	if err != nil {
		return
	}
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if subtle.ConstantTimeCompare(password, []byte(w.password)) != 1 {
			return nil, errGreeting
		}
		return nil, nil
	}}
	config.AddHostKey(in.key)
	defer context.AfterFunc(c.lost, func() { _ = ours.Close() })()
	_ = ours.SetDeadline(time.Now().Add(w.ways.limits.Greeting))
	conn, asked, requests, err := ssh.NewServerConn(ours, config)
	if err != nil {
		return
	}
	_ = ours.SetDeadline(time.Time{})
	var work sync.WaitGroup
	defer work.Wait() // after the end of the connection
	defer func() { _ = conn.Close() }()
	work.Go(func() { ssh.DiscardRequests(requests) })
	for one := range asked {
		if one.ChannelType() != "session" {
			_ = one.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		work.Go(func() { c.relay(one, w.ways.limits.Channel, func() { _ = conn.Close() }) })
	}
}

// channels are those in the connection to a server.
type channels struct {
	mu         sync.Mutex
	open, most int             // now, and at the same time so far
	asking     int             // how many the server has not answered yet
	limit      int             // how many the server allows, or 0 as long as it has not refused one more
	relays     map[*relay]bool // those with files, which can give their channel back
	waiting    []*time.Timer   // the limits of those that want one, the first that has come at the front
	freed      chan struct{}   // closed, and replaced, when one has ended, or when somebody does not wait any more
}

// channel opens a channel at the server. If that allows no more, one that nobody uses at the moment gives its place, or this waits for one.
// The places go in the order in which somebody has asked: copies that open one file after the other would let nobody else in.
func (c *client) channel(limit time.Duration) (ssh.Channel, <-chan *ssh.Request, error) {
	const shortest, longest = 20 * time.Millisecond, time.Second
	late := time.NewTimer(limit)
	defer late.Stop()
	all := &c.channels
	all.mu.Lock()
	all.waiting = append(all.waiting, late)
	all.mu.Unlock()
	defer func() {
		all.mu.Lock()
		defer all.mu.Unlock()
		all.waiting = slices.DeleteFunc(all.waiting, func(other *time.Timer) bool { return other == late })
		all.turn()
	}()
	for pause := shortest; ; pause = min(2*pause, longest) {
		all.mu.Lock()
		if all.freed == nil {
			all.freed = make(chan struct{})
		}
		before := slices.Index(all.waiting, late)
		freed, isFull := all.freed, all.limit > 0 && all.open+before >= all.limit
		// Its limit can have been one for everybody together, so once in a while it is asked all the same.
		mayAsk := !isFull || pause == longest && before == 0
		if mayAsk {
			all.asking++
		}
		all.mu.Unlock()
		if mayAsk {
			channel, requests, err := c.OpenChannel("session", nil)
			all.mu.Lock()
			all.asking--
			if err == nil {
				all.open++
				all.most = max(all.most, all.open)
				if all.limit > 0 {
					all.limit = max(all.limit, all.open)
				}
				all.mu.Unlock()
				return channel, requests, nil
			}
			hasHad := all.most > 0 || all.asking > 0 // one of them can have the first channel already
			all.limit = max(all.most, 1)
			all.mu.Unlock()
			if refused := (*ssh.OpenChannelError)(nil); !errors.As(err, &refused) || !hasHad {
				return nil, nil, err // the connection is lost, or it allows none at all
			}
		}
		c.makeRoom()
		// The server can need a moment until it counts one less.
		again := time.NewTimer(pause)
		select {
		case <-freed:
			pause = shortest / 2
		case <-again.C:
		case <-c.lost.Done():
			again.Stop()
			return nil, nil, errSilent
		case <-late.C:
			again.Stop()
			return nil, nil, errFull
		}
		again.Stop()
	}
}

// quiet is how long nothing has to happen in a channel before somebody else can take it. Between two requests of a copy it is much less, and a
// new channel costs several ways to the server and back.
const quiet = 20 * time.Millisecond

// makeRoom takes the channel from the one that has not used it for the longest time.
func (c *client) makeRoom() {
	c.channels.mu.Lock()
	var first *relay
	var since time.Time
	for r := range c.channels.relays {
		if at, isIdle := r.idleSince(); isIdle && time.Since(at) > quiet && (first == nil || at.Before(since)) {
			first, since = r, at
		}
	}
	c.channels.mu.Unlock()
	if first != nil {
		first.sleep()
	}
}

// takeOver gives a relay the channel of another one in which nothing is open, for its next request. Nothing begins anew at the server for that.
// rclone uses the connections of its pool in turn, so with more of them than channels, the next one is always the one that has lost its channel,
// and each request would start another program at the server. Those who wait already come first.
func (c *client) takeOver(r *relay) bool {
	c.channels.mu.Lock()
	defer c.channels.mu.Unlock()
	if len(c.channels.waiting) > 0 {
		return false
	}
	for other := range c.channels.relays {
		if other == r || !bytes.Equal(other.start(), r.start()) {
			continue
		}
		other.mu.Lock()
		p := other.far
		isIdle := other.isIdle()
		if isIdle {
			other.far = nil
		}
		other.mu.Unlock()
		if isIdle {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.isOver { // meanwhile, so it would never give this back
				_ = p.Close()
				return false
			}
			p.of.Store(r)
			r.far, r.got = p, time.Now()
			r.waiting, r.files = 1, 0
			return true
		}
	}
	return false
}

func (c *client) ended() {
	c.channels.mu.Lock()
	defer c.channels.mu.Unlock()
	c.channels.open--
	c.channels.turn()
}

// turn tells those who wait that it can be their turn. The caller holds mu.
func (all *channels) turn() {
	if all.freed != nil {
		close(all.freed)
	}
	all.freed = make(chan struct{})
}

// place is a channel at the server. One with files can go to another relay as long as nothing is open in it, and no answer is on its way.
type place struct {
	ssh.Channel
	of atomic.Pointer[relay]
}

func newPlace(far ssh.Channel, of *relay) *place {
	p := &place{Channel: far}
	p.of.Store(of)
	return p
}

// relay passes on what goes through one channel of rclone.
type relay struct {
	ours    ssh.Channel
	hangUp  func() // ends the connection of rclone, which opens another one then
	limit   time.Duration
	program []*ssh.Request // that have started what runs at the server, to do it again

	mu   sync.Mutex
	far  *place    // at the server, or nil if it has given that back
	got  time.Time // when it has got that
	used time.Time
	// begin is the first packet of a client of SFTP, and isAgain says that the server gets it once more. Its answer is nothing new then.
	begin   []byte
	isAgain bool
	waiting int  // requests without an answer
	files   int  // that are open at the server, and folders that somebody reads
	isOver  bool // rclone sends nothing more
}

// relay connects one channel of rclone with one at the server.
func (c *client) relay(asked ssh.NewChannel, limit time.Duration, hangUp func()) {
	far, answers, err := c.channel(limit)
	if err != nil {
		refused := (*ssh.OpenChannelError)(nil)
		switch {
		case errors.Is(err, errFull):
			_ = asked.Reject(ssh.ResourceShortage, err.Error())
		case errors.As(err, &refused):
			_ = asked.Reject(refused.Reason, refused.Message)
		default:
			hangUp()
		}
		return
	}
	ours, requests, err := asked.Accept()
	if err != nil {
		_ = far.Close()
		drain(far, answers)
		c.ended()
		return
	}
	r := &relay{ours: ours, hangUp: hangUp, limit: limit, got: time.Now(), used: time.Now()}
	r.far = newPlace(far, r)
	first := r.far
	var work sync.WaitGroup
	defer work.Wait()
	isFiles := make(chan bool, 1)
	work.Go(func() {
		if <-isFiles {
			go c.filesDown(first, answers) // it can be longer there than this relay
			return
		}
		defer c.ended()
		r.down(far, answers)
	})
	isStarted := false
	for request := range requests { // until rclone closes the channel
		if isStarted {
			_ = request.Reply(false, nil)
			continue
		}
		ok, err := far.SendRequest(request.Type, true, request.Payload)
		if err != nil {
			ok = false
		}
		r.program = append(r.program, request)
		_ = request.Reply(ok, nil) // before anything that comes from the server: a quick command can have ended already
		switch request.Type {
		case "exec", "shell", "subsystem":
			isStarted = true
			if ok && request.Type == "subsystem" { // the one of SFTP, whatever its name is
				isFiles <- true
				c.keep(r)
				defer c.forget(r)
				work.Go(func() { r.filesUp(c) })
				continue
			}
			isFiles <- false
			work.Go(func() {
				_, _ = io.Copy(far, ours)
				_ = far.CloseWrite()
			})
		}
	}
	if !isStarted {
		isFiles <- false
	}
	r.mu.Lock()
	last := r.far
	r.isOver = true
	r.mu.Unlock()
	if last != nil {
		_ = last.Close()
	}
	_ = ours.Close()
}

func (c *client) keep(r *relay) {
	c.channels.mu.Lock()
	defer c.channels.mu.Unlock()
	if c.channels.relays == nil {
		c.channels.relays = map[*relay]bool{}
	}
	c.channels.relays[r] = true
}

func (c *client) forget(r *relay) {
	c.channels.mu.Lock()
	defer c.channels.mu.Unlock()
	delete(c.channels.relays, r)
}

func drain(channel ssh.Channel, requests <-chan *ssh.Request) {
	go func() { _, _ = io.Copy(io.Discard, channel) }()
	go func() { _, _ = io.Copy(io.Discard, channel.Stderr()) }()
	ssh.DiscardRequests(requests)
}

// down passes on what a program at the server says, and last how it has ended.
func (r *relay) down(far ssh.Channel, answers <-chan *ssh.Request) {
	var output sync.WaitGroup
	output.Go(func() { _, _ = io.Copy(r.ours, far) })
	output.Go(func() { _, _ = io.Copy(r.ours.Stderr(), far.Stderr()) })
	for request := range answers {
		_, _ = r.ours.SendRequest(request.Type, false, request.Payload)
		_ = request.Reply(false, nil)
	}
	output.Wait()
	_ = r.ours.Close()
}

// The kinds of packets that matter here (draft-ietf-secsh-filexfer-02).
const (
	packetInit    = 1
	packetVersion = 2
	packetClose   = 4
	packetHandle  = 102
)

// filesDown passes on the answers of an SFTP server to the relay that has the channel, until that ends or is given back.
func (c *client) filesDown(far *place, answers <-chan *ssh.Request) {
	defer c.ended()
	go func() { _, _ = io.Copy(messages{far}, far.Stderr()) }()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		err := copyPackets(far, func(kind byte) io.Writer {
			r := far.of.Load()
			r.mu.Lock()
			defer r.mu.Unlock()
			if kind == packetVersion && r.isAgain {
				r.isAgain = false
				return io.Discard
			}
			return r.ours
		}, func(kind byte) { // not before all of it is here, because the server sends nothing more after the end of the channel
			r := far.of.Load()
			r.mu.Lock()
			r.used = time.Now()
			r.waiting--
			if kind == packetHandle {
				r.files++
			}
			had := time.Since(r.got)
			r.mu.Unlock()
			if c.isTurnOver(had, r.limit) { // rclone can have the next request ready, so nobody else would see that this one is idle
				r.sleep()
			}
		})
		if err != nil { // this is no SFTP any more, and nobody reads the rest: whoever waits for an answer would wait for ever
			if r := far.of.Load(); r.has(far) {
				_ = r.ours.Close()
			}
			_ = far.Close()
		}
	}()
	for request := range answers {
		if r := far.of.Load(); r.has(far) {
			_, _ = r.ours.SendRequest(request.Type, false, request.Payload)
		}
		_ = request.Reply(false, nil)
	}
	<-copied
	// The server has ended it. Whoever takes it over after this gets an error with the first request, and hangs up.
	if r := far.of.Load(); r.has(far) {
		_ = r.ours.Close()
	}
}

// messages are what an SFTP server says besides its answers.
type messages struct{ from *place }

func (m messages) Write(p []byte) (int, error) {
	_, _ = m.from.of.Load().ours.Stderr().Write(p)
	return len(p), nil
}

func (r *relay) has(far *place) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.far == far
}

// filesUp passes on the requests of rclone, and gets another channel for them if this one was given back.
func (r *relay) filesUp(c *client) {
	err := copyPackets(r.ours, func(kind byte) io.Writer {
		r.mu.Lock()
		if r.far != nil {
			r.waiting++
		} else {
			r.mu.Unlock()
			if !c.takeOver(r) && r.wake(c) != nil {
				return nil
			}
			r.mu.Lock()
		}
		defer r.mu.Unlock()
		r.used = time.Now()
		switch kind {
		case packetInit:
			return io.MultiWriter(beginning{r}, r.far) // in this order: with the answer, it has to be complete
		case packetClose:
			r.files--
		}
		return r.far
	}, func(byte) {})
	if err != nil {
		r.hangUp()
		return
	}
	r.mu.Lock()
	far := r.far
	r.isOver = true // so nobody takes the channel now
	r.mu.Unlock()
	if far != nil {
		_ = far.CloseWrite() // the server ends the channel then
		return
	}
	_ = r.ours.Close() // rclone waits for that end, with the lock of its pool, and no server is there
}

// beginning keeps the first packet of a client.
type beginning struct{ r *relay }

func (b beginning) Write(p []byte) (int, error) {
	b.r.mu.Lock()
	defer b.r.mu.Unlock()
	b.r.begin = append(b.r.begin, p...)
	return len(p), nil
}

// idleSince returns when the channel was used for the last time, and whether it can be given back without anybody noticing: the server holds
// nothing for it, neither a file nor a request.
func (r *relay) idleSince() (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.used, r.isIdle()
}

// isIdle is that alone. The caller holds mu.
func (r *relay) isIdle() bool {
	return r.far != nil && r.begin != nil && r.waiting == 0 && r.files <= 0 && !r.isOver
}

// start returns all that the server has got before the first request. It is complete before anybody else can see the relay, but for its last part,
// which is there as soon as the relay is idle.
func (r *relay) start() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []byte
	for _, request := range r.program {
		all = append(append(append(all, request.Type...), 0), request.Payload...)
	}
	return append(all, r.begin...)
}

func (r *relay) sleep() {
	r.mu.Lock()
	far := r.far
	if !r.isIdle() {
		r.mu.Unlock()
		return
	}
	r.far = nil
	r.mu.Unlock()
	_ = far.Close()
}

// isTurnOver reports whether somebody who had a channel for some time has to let others have it. A new channel costs several ways to the server
// and back, so nobody loses it after each request. But the more others wait, the sooner it is their turn: all of them within a part of limit.
func (c *client) isTurnOver(had, limit time.Duration) bool {
	const longest = time.Second
	all := &c.channels
	all.mu.Lock()
	defer all.mu.Unlock()
	waiting := len(all.waiting)
	return waiting > 0 && all.limit > 0 && all.open+waiting > all.limit && had > min(longest, limit/4/time.Duration(waiting))
}

// wake opens a channel like the one that was given back, for the next request. Only filesUp calls it, so nobody else does that at the same time.
func (r *relay) wake(c *client) error {
	far, answers, err := c.channel(r.limit)
	if err != nil {
		return err
	}
	for _, request := range r.program {
		var ok bool
		if ok, err = far.SendRequest(request.Type, true, request.Payload); err == nil && !ok && request.Type == "subsystem" {
			err = errors.New("the server gives no files any more")
		}
		if err != nil {
			break
		}
	}
	r.mu.Lock()
	if r.isOver { // while this waited
		err = net.ErrClosed
	}
	at := newPlace(far, r)
	if err == nil {
		r.far, r.got, r.isAgain = at, time.Now(), true
		// The first packet, and the request that comes after it: until then, somebody who needs room could take the channel again.
		r.waiting, r.files = 2, 0
	}
	begin := r.begin
	r.mu.Unlock()
	if err != nil {
		_ = far.Close()
		drain(far, answers)
		c.ended()
		return err
	}
	go c.filesDown(at, answers)
	_, err = far.Write(begin)
	return err
}

// copyPackets copies packets of SFTP. to returns where one of a kind goes, or nil to end that, and passed hears of each one that is there.
func copyPackets(from io.Reader, to func(kind byte) io.Writer, passed func(kind byte)) error {
	head, buffer := make([]byte, 5), make([]byte, 32<<10)
	for {
		if _, err := io.ReadFull(from, head[:4]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		length := int64(binary.BigEndian.Uint32(head)) // of what comes after it
		if length < 1 {
			return errors.New("this is no packet of SFTP") // and perhaps nothing comes after it, so the kind is read only now
		}
		if _, err := io.ReadFull(from, head[4:]); err != nil {
			return err // also io.EOF, because a packet has begun
		}
		w := to(head[4])
		if w == nil {
			return errFull
		}
		if _, err := w.Write(head); err != nil {
			return err
		}
		if n, err := io.CopyBuffer(onlyWriter{w}, onlyReader{io.LimitReader(from, length-1)}, buffer); err != nil {
			return err
		} else if n < length-1 {
			return io.ErrUnexpectedEOF
		}
		passed(head[4])
	}
}

// onlyWriter and onlyReader hide everything else, so that io.CopyBuffer uses its buffer.
type (
	onlyWriter struct{ io.Writer }
	onlyReader struct{ io.Reader }
)
