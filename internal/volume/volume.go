// Package volume is for folders of connections that this computer shows as folders of its own. So far it only says what that needs of the
// servers. See docs/design/volumes.md. It imports neither rclone nor the queue.
package volume

import (
	"context"
	"errors"
	"io"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Files is what a volume needs from the servers. internal/rcl/transfer implements it. Errors are wire.Errors.
type Files interface {
	// List and Look are those of queue.Files.
	List(ctx context.Context, at wire.Location) (wire.Listing, error)
	Look(ctx context.Context, at wire.Location) (wire.Entry, error)
	// Open begins to read a file at a position, and returns when its first bytes are there. It asks for 256 KiB, and for the rest only
	// when somebody reads beyond them. seen is what somebody was shown of it, with its size, or the now of an Open before this one, if it is for
	// the same program. now is what the server says about it alone; also with changed, the error if that is another file than seen. ctx is only
	// for Open itself: afterwards the stream lives until Close.
	Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (s Stream, now wire.Entry, err error)
	// Whole reads a file of which nobody knows the size. The error is ErrTooLarge if it has more bytes than most.
	Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error)
	// Space says how much room there is, as far as the server says it.
	Space(ctx context.Context, at wire.Location) (wire.Space, error)
	// Room says over which connection a place is read, and what that allows. It asks nobody.
	Room(at wire.Location) Room
}

// Room is what all volumes share whose files come over one connection.
type Room struct {
	Connection     string // the one that has the files, behind all lenses
	Streams, Lists int    // how many of each at the same time, at least one
	// IsLimited says that an option allows only so many connections. Then a call that hangs keeps one from everybody until it has ended,
	// and Together is how many streams and lists there can be in all, so that one connection is left for the transfers. It becomes less, down
	// to 0, while there are calls that have ended for the volume and still keep their connection.
	IsLimited bool
	Together  int
}

const (
	// FirstPart is what a stream asks for at first. Many programs want no more at one place.
	FirstPart = 256 << 10
	// MostStored is how much a stream reads before somebody wants it.
	MostStored = 1 << 20
)

// Stream is a file that is being read. One call at a time, but Close and Rest can be called at any moment.
type Stream interface {
	// Read waits until a byte is there, for at most 30 seconds. io.EOF comes only after as many bytes as the size says; a file that ends
	// before is remote_error. ErrRests means that nothing is wrong: the next bytes need another Open.
	io.Reader
	// Rest gives the connection back. What was read can still be taken. A stream does that by itself at the end of the file, and when nobody
	// has taken anything for 2 seconds.
	Rest()
	// Rests is closed as soon as no connection is needed any more.
	Rests() <-chan struct{}
	// Close also ends a Read that waits. It does not wait for the server.
	io.Closer
}

// These errors are no wire.Errors, because no client gets them: a front turns them into those of the system.
var (
	ErrRests    = errors.New("the stream has given its connection back")
	ErrTooLarge = errors.New("nobody knows the size of the file, and it is too large to find out")
)
