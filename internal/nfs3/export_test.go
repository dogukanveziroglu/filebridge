package nfs3

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"time"
)

// Limits are those of a server that a test wants to reach. 0 is the usual one.
type Limits struct {
	Connections, Calls, Answers, Strange int
	Content                              int64
	Unread, Remembered                   time.Duration
}

func ServeWith(l net.Listener, h Handler, logger *slog.Logger, to Limits) *Server {
	limits := usual
	for _, one := range []struct {
		to   *int
		from int
	}{{&limits.connections, to.Connections}, {&limits.calls, to.Calls}, {&limits.answers, to.Answers}, {&limits.strange, to.Strange}} {
		if one.from != 0 {
			*one.to = one.from
		}
	}
	for _, one := range []struct{ to, from *time.Duration }{
		{&limits.unread, &to.Unread}, {&limits.remembered, &to.Remembered},
	} {
		if *one.from != 0 {
			*one.to = *one.from
		}
	}
	if to.Content != 0 {
		limits.content = to.Content
	}
	return serve(l, h, logger, limits)
}

// Taken is the memory of the answers that are still on their way.
func (s *Server) Taken() int64 { return s.taken.Load() }

// inMemory is a connection over which some bytes come, and then its end.
type inMemory struct {
	net.Conn
	in  *bytes.Reader
	out bytes.Buffer
}

func (m *inMemory) Read(b []byte) (int, error)       { return m.in.Read(b) }
func (m *inMemory) Write(b []byte) (int, error)      { return m.out.Write(b) }
func (m *inMemory) Close() error                     { return nil }
func (m *inMemory) SetWriteDeadline(time.Time) error { return nil }

// Answers returns what a server answers to the bytes of a connection.
func (s *Server) Answers(in []byte) []byte {
	m := &inMemory{in: bytes.NewReader(in)}
	c := &conn{Conn: m, s: s, slots: make(chan struct{}, s.strange)}
	c.ctx, c.end = context.WithCancel(s.ctx)
	c.read()
	for _, slots := range []chan struct{}{c.slots, s.slots} { // until no call runs
		for range cap(slots) {
			slots <- struct{}{}
		}
		for range cap(slots) {
			<-slots
		}
	}
	return m.out.Bytes()
}
