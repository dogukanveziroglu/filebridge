package transfer

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// blockSize is that of what a stream keeps after the first part.
	blockSize = 64 << 10
	// silentFor is how long a Read waits for the next byte.
	silentFor = 30 * time.Second
)

var errClosed = wire.Errorf(wire.CodeInternal, "the stream was closed")

// stream implements volume.Stream. A call of Runtime.Use reads from the server and puts into it what it gets.
type stream struct {
	stop       context.CancelCauseFunc // ends the call
	restsAfter time.Duration

	mu     sync.Mutex
	blocks [][]byte // what was read and nobody has taken yet, without empty ones
	kept   int      // the number of bytes in them
	taken  time.Time
	// wants says that somebody has asked for more than there was.
	wants    bool
	isClosed bool
	// err is why nothing more comes, or nil: io.EOF, volume.ErrRests or what has gone wrong.
	err     error
	changed chan struct{} // closed and made anew after each change of all this
	rests   chan struct{}
	begun   chan struct{} // closed when the first bytes are there
	now     wire.Entry    // what the server says about the file
	next    *stream       // that the call fills after this one, see Files.hold
}

func newStream(stop context.CancelCauseFunc, restsAfter time.Duration) *stream {
	return &stream{stop: stop, restsAfter: restsAfter, taken: time.Now(), changed: make(chan struct{}), rests: make(chan struct{}), begun: make(chan struct{})}
}

// tell wakes everybody who waits. The caller holds s.mu.
func (s *stream) tell() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// end says that nothing more comes. Only the first reason counts.
func (s *stream) end(err error) {
	s.mu.Lock()
	s.endLocked(err)
	next := s.next
	s.mu.Unlock()
	if next != nil {
		next.end(err)
	}
}

// passOn says that the call goes on with another stream, which then ends with the call.
func (s *stream) passOn(next *stream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next = next
}

func (s *stream) endLocked(err error) {
	if s.err == nil {
		s.err = err
		close(s.rests)
		s.tell()
	}
}

// Read implements volume.Stream.
func (s *stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	silent := time.NewTimer(silentFor)
	defer silent.Stop()
	for {
		s.mu.Lock()
		switch {
		case s.isClosed:
			s.mu.Unlock()
			return 0, errClosed
		case s.kept > 0:
			n := 0
			for n < len(p) && len(s.blocks) > 0 {
				part := copy(p[n:], s.blocks[0])
				n += part
				if s.blocks[0] = s.blocks[0][part:]; len(s.blocks[0]) == 0 {
					s.blocks = s.blocks[1:]
				}
			}
			s.kept -= n
			s.taken = time.Now()
			s.tell()
			s.mu.Unlock()
			return n, nil
		case s.err != nil:
			s.mu.Unlock()
			return 0, s.err // nobody changes it any more
		case !s.wants:
			s.wants = true
			s.tell()
		}
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-changed:
		case <-silent.C:
			s.end(errNothing)
			s.stop(errNothing)
		}
	}
}

// Rest implements volume.Stream.
func (s *stream) Rest() {
	s.end(volume.ErrRests)
	s.stop(volume.ErrRests)
}

// Rests implements volume.Stream.
func (s *stream) Rests() <-chan struct{} { return s.rests }

// Close implements volume.Stream.
func (s *stream) Close() error {
	s.mu.Lock()
	s.isClosed, s.blocks, s.kept = true, nil, 0
	s.endLocked(errClosed)
	s.tell()
	s.mu.Unlock()
	s.stop(errClosed)
	return nil
}

// learn notes what the server says about the file.
func (s *stream) learn(now wire.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// begin hands out the first bytes, which can be none.
func (s *stream) begin(first []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return
	}
	if len(first) > 0 {
		s.blocks, s.kept = [][]byte{first}, len(first)
	}
	s.taken = time.Now()
	close(s.begun)
	s.tell()
}

// keep puts a copy of p into the blocks. The caller holds s.mu.
func (s *stream) keep(p []byte) {
	s.kept += len(p)
	for len(p) > 0 {
		last := len(s.blocks) - 1
		if last < 0 || len(s.blocks[last]) == cap(s.blocks[last]) {
			s.blocks = append(s.blocks, make([]byte, 0, blockSize))
			last++
		}
		block := s.blocks[last]
		n := min(len(p), cap(block)-len(block))
		s.blocks[last] = append(block, p[:n]...)
		p = p[n:]
	}
}

// waitFor returns nil when isReady, which is asked again after each change. If nobody takes anything for too long, the stream rests.
func (s *stream) waitFor(ctx context.Context, isReady func() bool) error {
	for isFirst := true; ; isFirst = false {
		s.mu.Lock()
		idle := time.Since(s.taken)
		if s.err == nil && !isReady() && idle >= s.restsAfter {
			s.endLocked(volume.ErrRests)
		}
		err, ready, changed := s.err, isReady(), s.changed
		s.mu.Unlock()
		if err != nil || ready {
			return err
		}
		if isFirst {
			defer rcl.Pause(ctx)()
		}
		timer := time.NewTimer(s.restsAfter - idle)
		select {
		case <-changed:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return context.Cause(ctx)
		}
		timer.Stop()
	}
}

// isWanted returns nil as soon as somebody wants more than the first bytes.
func (s *stream) isWanted(ctx context.Context) error {
	return s.waitFor(ctx, func() bool { return s.wants })
}

// inTurn writes to a stream what comes after its first bytes, as fast as somebody takes it.
type inTurn struct {
	*stream
	ctx  context.Context
	left int64 // until the end of the file
}

// Write returns io.ErrShortWrite when the file is complete and there is more.
func (w *inTurn) Write(p []byte) (written int, err error) {
	for len(p) > 0 && w.left > 0 {
		if err := w.waitFor(w.ctx, func() bool { return w.kept < volume.MostStored }); err != nil {
			return written, err
		}
		w.mu.Lock()
		n := min(len(p), volume.MostStored-w.kept, int(min(w.left, volume.MostStored)))
		if w.err == nil {
			w.keep(p[:n])
			w.tell()
		}
		w.mu.Unlock()
		p, written, w.left = p[n:], written+n, w.left-int64(n)
	}
	if len(p) > 0 {
		return written, io.ErrShortWrite
	}
	return written, nil
}
