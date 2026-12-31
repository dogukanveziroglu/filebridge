package transfer

import (
	"io"
	"sync"
	"time"
)

// ahead reads a source while the target still takes what came before. rclone has such a buffer as well, but it hands out a part only when that
// is full, and each part is larger than the one before, up to 1 MiB. With a limit for the speed, or on a slow line, the target heard nothing
// for minutes then, until its server hung up, and nobody saw how far a copy was. This one hands out what is there.
type ahead struct {
	in    io.ReadCloser
	most  func() int // that a read may bring now
	first int        // how much the first read brings,
	large int        // and how much one brings at most
	parts chan aheadPart
	free  chan []byte // blocks that somebody has taken all of
	stop  chan struct{}
	ended chan struct{}
	close func() error

	part aheadPart // what is left of the last one
}

type aheadPart struct {
	b     []byte
	block []byte // to use again after b, or nil
	err   error  // after b
}

const (
	// smallPart and largePart are how much is asked for at once. A fast source gets larger ones: rclone, which opens a file again after an error,
	// waits until it has all of a part, so a large one takes long on a slow line.
	smallPart, largePart = 32 << 10, 128 << 10
	// largeRequest is largePart for a source that sends one request for each read, and nothing before the answer to the last one. There a small
	// part takes as long as a large one, and with 32 KiB a copy from a server at the other end of a VPN had a twentieth of its speed.
	largeRequest = 1 << 20
	// aheadParts is how many parts are read before somebody wants them, and aheadRequests the same with largeRequest.
	aheadParts, aheadRequests = 64, 16
	// A part grows as long as it takes hardly longer than a small one. If it takes that much longer, it is too large for the line.
	quick, slow = 100 * time.Millisecond, 250 * time.Millisecond
)

// newAhead starts to read. asks says that each read is a request, see largeRequest.
func newAhead(in io.ReadCloser, asks bool, most func() int) *ahead {
	first, large, parts := smallPart, largePart, aheadParts
	if asks {
		first, large, parts = largePart, largeRequest, aheadRequests
	}
	a := &ahead{in: in, most: most, first: first, large: large, parts: make(chan aheadPart, parts), free: make(chan []byte, parts), stop: make(chan struct{}), ended: make(chan struct{})}
	a.close = sync.OnceValue(func() error {
		close(a.stop)
		<-a.ended // nobody else may close it while it is read
		return a.in.Close()
	})
	go a.read()
	return a
}

func (a *ahead) read() {
	defer close(a.ended)
	var rest []byte // of a block that small parts share
	var least time.Duration
	for size := a.first; ; {
		ask := min(size, max(1, a.most()))
		var part aheadPart
		block := rest
		if ask == size || len(rest) < ask {
			select {
			case block = <-a.free:
			default:
				block = nil
			}
			if len(block) < ask {
				block = make([]byte, size)
			}
		}
		begun := time.Now()
		n, err := a.in.Read(block[:ask])
		took := time.Since(begun)
		part.b, part.err = block[:n:n], err
		if ask == size { // without a limit
			part.block = block
		} else {
			rest = block[n:]
		}
		if n == size {
			if size == smallPart {
				least = took
			}
			switch longer := took - least; {
			case longer > slow, longer >= quick && least == 0: // the first part of a source that asks is large: whether that or the way took so long, a small one tells
				size = smallPart
			case longer < quick:
				size = min(2*size, a.large)
			}
		}
		select {
		case a.parts <- part:
		case <-a.stop:
			return
		}
		if err != nil {
			return
		}
	}
}

func (a *ahead) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(a.part.b) == 0 && a.part.err == nil {
		select {
		case <-a.stop:
			return 0, io.ErrClosedPipe
		case a.part = <-a.parts:
		}
		select {
		case <-a.stop: // both can be there
			return 0, io.ErrClosedPipe
		default:
		}
	}
	n := copy(p, a.part.b)
	if a.part.b = a.part.b[n:]; len(a.part.b) > 0 {
		return n, nil
	}
	if a.part.block != nil {
		select {
		case a.free <- a.part.block:
		default:
		}
		a.part.block = nil
	}
	if a.part.err != nil && n > 0 {
		return n, nil // the next call says it
	}
	return n, a.part.err
}

// Close ends the reading. Like that of rclone, it waits for the answer to the last request.
func (a *ahead) Close() error { return a.close() }
