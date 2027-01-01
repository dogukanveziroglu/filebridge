package nfs3

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// limits are for a client that has gone mad, and for other programs of this computer. That of the system stays far below them.
type limits struct {
	connections int
	calls       int   // at the same time, over all connections, but for those of strangers
	strange     int   // at the same time, for each stranger
	content     int64 // bytes in memory for what they read and write
	unread      time.Duration
	answers     int
	remembered  time.Duration
	isForOne    bool // nobody is a stranger
}

var usual = limits{
	connections: 32,
	calls:       1024,
	strange:     32,
	content:     128 << 20,
	unread:      time.Minute, // for a client that does not take its answers, but keeps the connection
	answers:     4096,
	remembered:  5 * time.Minute,
}

// Server answers the client of the system, over as many connections as that wants. It has both programs, NFS and MOUNT, at one port.
type Server struct {
	limits
	handler  Handler
	log      *slog.Logger
	listener net.Listener

	ctx   context.Context // until Close
	stop  context.CancelFunc
	slots chan struct{}
	taken atomic.Int64 // of content
	said  *memory

	running sync.WaitGroup
	ended   chan struct{}

	mu    sync.Mutex
	conns []*conn // the oldest one first
}

// Serve answers everybody who comes to a listener with a handler, until Close. The listener belongs to the server afterwards.
//
// Every program of this computer can come, and be any user that it likes. What it needs is a handle, so nobody else may be able to guess one,
// nor a path for which the handler gives one. The server tells nobody which paths there are.
func Serve(l net.Listener, h Handler, logger *slog.Logger) *Server { return serve(l, h, logger, usual) }

// ServeOne is Serve for a handler that knows no handle, such as one that stands in for a server that has gone. So whoever comes counts as the client, and it is for
// the listener that nobody else can.
func ServeOne(l net.Listener, h Handler, logger *slog.Logger) *Server {
	limits := usual
	limits.isForOne = true
	return serve(l, h, logger, limits)
}

func serve(l net.Listener, h Handler, logger *slog.Logger, limits limits) *Server {
	s := &Server{
		limits: limits, handler: h, log: logger, listener: l, slots: make(chan struct{}, limits.calls),
		said: newMemory(limits.answers, limits.remembered), ended: make(chan struct{}),
	}
	s.ctx, s.stop = context.WithCancel(context.Background())
	s.running.Go(s.accept)
	go func() {
		<-s.ctx.Done()
		s.running.Wait()
		close(s.ended)
	}()
	return s
}

// Close ends all connections and the ctx of all calls. It does not wait for the handler, see Ended.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
	_ = s.listener.Close()
	for _, c := range s.conns {
		_ = c.Close()
	}
}

// Ended is closed after Close, as soon as no call of the handler runs any more.
func (s *Server) Ended() <-chan struct{} { return s.ended }

func (s *Server) accept() {
	var pause time.Duration
	for {
		raw, err := s.listener.Accept()
		if s.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
			if err == nil {
				_ = raw.Close()
			}
			return
		}
		if err != nil { // too many open files, for example. The client comes again.
			s.log.Warn("a connection of the system cannot be taken", "error", err)
			pause = min(max(2*pause, 5*time.Millisecond), time.Second)
			select {
			case <-time.After(pause):
			case <-s.ctx.Done():
			}
			continue
		}
		pause = 0
		c := &conn{Conn: raw, s: s, slots: make(chan struct{}, s.strange)}
		c.ctx, c.end = context.WithCancel(s.ctx)
		c.isKnown.Store(s.isForOne)
		if !s.add(c) {
			_ = raw.Close()
			c.end()
			continue
		}
		s.running.Go(c.read)
	}
}

// add takes a connection. If there are too many, the oldest one goes over which nobody has shown a handle that is right: another program must
// not be able to keep the client out by being there first.
func (s *Server) add(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return false
	}
	if len(s.conns) >= s.connections {
		i := slices.IndexFunc(s.conns, func(c *conn) bool { return !c.isKnown.Load() })
		if i < 0 {
			return false
		}
		_ = s.conns[i].Close()
		s.conns = slices.Delete(s.conns, i, i+1)
	}
	s.conns = append(s.conns, c)
	return true
}

func (s *Server) remove(c *conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.conns, c); i >= 0 {
		s.conns = slices.Delete(s.conns, i, i+1)
	}
}

// conn is a connection of the client.
type conn struct {
	net.Conn
	s       *Server
	ctx     context.Context
	end     context.CancelFunc
	isKnown atomic.Bool   // whoever is at the other end has a handle that is right
	slots   chan struct{} // for a stranger
	writes  sync.Mutex
}

// read takes one call after the other from the connection. Each is answered by itself, in any order.
func (c *conn) read() {
	defer c.s.remove(c)
	defer c.Close()
	defer c.end()
	r := bufio.NewReaderSize(c, 64<<10)
	for {
		record, err := readRecord(r)
		if err != nil {
			if errors.Is(err, errGarbage) {
				c.s.log.Debug("a connection has ended", "error", err)
			}
			return
		}
		slots := c.s.slots
		if !c.isKnown.Load() && c.s.knows(record) {
			c.isKnown.Store(true)
		}
		if !c.isKnown.Load() {
			slots = c.slots
		}
		// Never wait here for a call to end. It can itself be waiting for us to notice that the connection has gone.
		select {
		case slots <- struct{}{}:
		default:
			c.serve(record, true)
			continue
		}
		if slots == c.slots && len(record) > 64<<10 {
			// Keep only one large record of a stranger in memory, even if it takes no answers.
			c.serve(record, false)
			<-slots
			continue
		}
		c.s.running.Go(func() {
			defer func() { <-slots }()
			c.serve(record, false)
		})
	}
}

// knows reports whether a call comes from somebody who has a handle that is right, as far as the handler can say it at once.
func (s *Server) knows(record []byte) bool {
	k, ok := s.handler.(Knower)
	if !ok {
		return false
	}
	in := &decoder{left: record}
	q, refused, err := readQuestion(in)
	if err != nil || refused != nil || q.program != programNFS || q.version != 3 || q.number == 0 || q.number >= uint32(len(procedures)) {
		return false
	}
	h := in.handle() // each call but NULL begins with one
	return !in.isBad && k.Knows(h)
}

// serve answers a call. With isTooMuch there are too many already, and it only tells the client to ask again.
func (c *conn) serve(record []byte, isTooMuch bool) {
	in := &decoder{left: record}
	q, refused, err := readQuestion(in)
	if err != nil {
		_ = c.Close()
		return
	}
	if refused != nil {
		c.send(answer{head: seal(refused, nil)})
		return
	}
	ask := &call{question: q, to: c.s.handler, ctx: c.ctx, log: c.s.log, in: in, server: c.s}
	switch q.program {
	case programNFS:
		c.nfs(ask, record, isTooMuch)
	case programMount:
		c.mount(ask, isTooMuch)
	default:
		c.send(ask.none(programUnavailable))
	}
}

func (c *conn) nfs(ask *call, record []byte, isTooMuch bool) {
	if ask.version != 3 {
		c.send(ask.none(versionMismatch, 3, 3))
		return
	}
	if ask.number >= uint32(len(procedures)) {
		c.send(ask.none(procedureUnavailable))
		return
	}
	ask.procedure = &procedures[ask.number]
	if ask.run == nil {
		c.send(ask.none(0))
		return
	}
	if isTooMuch {
		ask.begin()
		ask.fail(ErrJukebox)
		c.send(ask.end())
		return
	}
	if gate, ok := c.s.handler.(Gate); ok && !gate.May(ask.by, ask.name) {
		ask.begin()
		ask.fail(ErrAcces)
		c.send(ask.end())
		return
	}
	defer func() { c.s.taken.Add(-ask.taken) }() // when the answer is out, see keeps
	if ask.changes {
		c.once(ask, record)
	} else {
		c.answer(ask)
	}
}

// answer runs the procedure of a call and sends what it says.
func (c *conn) answer(ask *call) {
	a := ask.answer()
	c.learn(ask)
	c.send(a)
}

// learn marks the connection if a call has gone well: without a handle or a path that is right, none does. Another one can come right after
// the answer, so that is known before.
func (c *conn) learn(ask *call) {
	if ask.isAnswered && ask.status == OK {
		c.isKnown.Store(true)
	}
}

// once answers a call that changes something. If it has come before, that is the same answer. Such a call goes on without its connection,
// because the client asks for the answer over the next one.
func (c *conn) once(ask *call, record []byte) {
	ask.ctx = c.s.ctx
	a, ok := c.s.said.once(c.ctx, ask.question, record, func() (answer, bool) {
		a := ask.answer()
		return a, !ask.hasDoneNothing()
	})
	c.learn(ask)
	if ok {
		c.send(a)
	}
}

// answer is a record for the client. data is what a file has, and it is not copied for that.
type answer struct{ head, data []byte }

// seal writes the mark of the record into the place for it.
func seal(head, data []byte) []byte {
	binary.BigEndian.PutUint32(head, lastFragment|uint32(len(head)-4+len(data)+len(padding(len(data)))))
	return head
}

func (c *conn) send(a answer) {
	c.writes.Lock()
	defer c.writes.Unlock()
	parts := net.Buffers{a.head}
	if len(a.data) > 0 {
		parts = append(parts, a.data, padding(len(a.data)))
	}
	_ = c.SetWriteDeadline(time.Now().Add(c.s.unread))
	if _, err := parts.WriteTo(c.Conn); err != nil {
		_ = c.Close() // half of an answer can be out, and nothing makes sense after that
	}
}

// call is a call on its way through a procedure.
type call struct {
	question
	*procedure
	to  Handler
	ctx context.Context
	log *slog.Logger
	in  *decoder

	server *Server
	taken  int64

	out        encoder
	start      int // where the status is in out
	data       []byte
	status     Status
	isAnswered bool // by the procedure, so that status counts
}

// none answers a call that no procedure takes, or that has nothing to say.
func (c *call) none(end uint32, more ...uint32) answer {
	e := ended(c.xid, end)
	for _, v := range more {
		e.uint32(v)
	}
	return answer{head: seal(e.b, nil)}
}

func (c *call) begin() {
	c.out = ended(c.xid, 0)
	c.start = len(c.out.b)
}

func (c *call) end() answer { return answer{head: seal(c.out.b, c.data), data: c.data} }

// answer runs the procedure.
func (c *call) answer() answer {
	c.begin()
	func() {
		defer func() {
			if cause := recover(); cause != nil {
				c.log.Error("a call of the system has failed", "call", c.name, "cause", cause, "stack", string(debug.Stack()))
				c.fail(ErrServerFault)
			}
		}()
		c.run(c)
	}()
	if c.in.isBad {
		return c.none(garbageArguments)
	}
	c.isAnswered = true
	a := c.end()
	c.keeps(int64(len(a.head) + len(a.data)))
	return a
}

// keeps gives back what the call has counted beyond the size of its answer. That can take a minute to go out, and it says next to nothing if the handle
// was wrong: four connections of a stranger who takes no answers would otherwise have all the memory for the reads of the client.
func (c *call) keeps(size int64) {
	if more := c.taken - size; more > 0 {
		c.server.taken.Add(-more)
		c.taken = size
	}
}

// takes counts memory for what the call reads or writes. If there is none left, the call has failed. It does not wait for some: the client of
// macOS gives a server up that says nothing for little more than 3 seconds, and the handler needs that time.
func (c *call) takes(size uint32) bool {
	c.taken = int64(size)
	if c.server.taken.Add(c.taken) > c.server.content {
		c.fail(ErrJukebox)
		return false
	}
	return true
}

// hasDoneNothing says that the call can come once more. These answers also go to those who have no handle, and must not push the others out
// of the memory.
func (c *call) hasDoneNothing() bool {
	return !c.isAnswered || slices.Contains([]Status{ErrStale, ErrBadHandle, ErrROFS, ErrJukebox, ErrNotSupp}, c.status)
}

// ends writes how the call has ended, and says whether it has gone well. What follows depends on that.
func (c *call) ends(err error) bool {
	c.status = c.statusOf(err)
	c.out.uint32(uint32(c.status))
	return c.status == OK
}

func (c *call) statusOf(err error) Status {
	if err == nil {
		return OK
	}
	if s, ok := errors.AsType[Status](err); ok {
		return s
	}
	if c.ctx.Err() == nil { // otherwise nobody hears the answer
		c.log.Error("a call of the system has failed", "call", c.name, "error", err)
	}
	return ErrServerFault
}

// fail ends the call with an error and nothing else, also if a part of another answer is there.
func (c *call) fail(err error) {
	c.out.b, c.data = c.out.b[:c.start], nil
	c.ends(err)
	for range c.empty {
		c.out.uint32(0)
	}
}
