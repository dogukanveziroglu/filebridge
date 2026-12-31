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
	// aheadParts is how many parts are read before somebody wants them.
	aheadParts = 64
	// smallPart and largePart are how much is asked for at once. A fast source gets larger ones: rclone, which opens a file again after an error,
	// waits until it has all of a part, so a large one takes long on a slow line.
	smallPart, largePart = 32 << 10, 128 << 10
	quick, slow          = 5 * time.Millisecond, 50 * time.Millisecond
)

func newAhead(in io.ReadCloser, most func() int) *ahead {
	a := &ahead{in: in, most: most, parts: make(chan aheadPart, aheadParts), free: make(chan []byte, aheadParts), stop: make(chan struct{}), ended: make(chan struct{})}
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
	for size := smallPart; ; {
		ask := min(size, max(1, a.most()))
		var part aheadPart
		block := rest
		if ask == size || len(rest) < ask {
			select {
			case block = <-a.free:
			default:
				block = make([]byte, largePart)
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
		switch {
		case took > slow:
			size = smallPart
		case n == size && took < quick:
			size = min(2*size, largePart)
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
