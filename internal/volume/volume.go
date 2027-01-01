// Package volume shows folders of connections as folders of this computer. It knows paths, versions and streams, and nothing of the
// file systems of an operating system: that is the work of a Front. See docs/design/volumes.md.
//
// It imports neither rclone nor the queue. What it needs of them are Files and Gates.
package volume

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Files is what a volume needs from the servers. internal/rcl/transfer implements it, and each layer of internal/engine in front of
// that. Errors are wire.Errors.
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
	Way            string // the connections through whose gates a place goes, one in each line; empty if that is only the one that was asked for
	Streams, Lists int    // how many of each at the same time, at least one
	// IsLimited says that an option allows only so many connections. Then a call that hangs keeps one from everybody until it has ended,
	// and Together is how many streams and lists there can be in all, so that one connection is left for the transfers. It becomes less, down
	// to 0, while there are calls that have ended for the volume and still keep their connection.
	IsLimited bool
	Together  int
	// Most is how many connections that option allows, without those that such calls keep, or 0 if there is no limit.
	Most int
	// Longest is how many bytes a name can have there on most servers, or 0 for LongestName. Only an encrypted folder says that, because it is
	// less there.
	Longest int
}

// isEncrypted reports whether the place is in an encrypted folder. There a file without a size is damaged, and otherwise it can be an online
// document.
func (r Room) isEncrypted() bool { return r.Longest > 0 }

func (r Room) longest() int { return cmp.Or(r.Longest, LongestName) }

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
	ErrRests     = errors.New("the stream has given its connection back")
	ErrLeadsBack = errors.New("the folder has the content of one above it, so it must be a link that leads back")
	ErrTooLarge  = errors.New("nobody knows the size of the file, and it is too large to find out")
)

// Gates are those of the queue. internal/queue implements it.
type Gates interface {
	// Ask makes a call for a place, with the rules of section 4 of the design, and returns after 30 seconds at the latest. The call may
	// only read: it can be made twice, and it can go on when Ask has returned. ctx is that of the program, and does not reach the call.
	Ask(ctx context.Context, at wire.Location, call func(ctx context.Context) error) error
	// Heard tells of what happened outside of Ask, in a stream. nil: something came, so the server works, as after an answer
	// to a call. An outage counts like the end of a call without an answer. It does not wait.
	Heard(at wire.Location, err error)
	// Keep makes the queue try the gate of a place by itself, also without a transfer, until done is called.
	Keep(at wire.Location) (done func())
	// Shut returns why calls for a place are refused at the moment, or nil.
	Shut(at wire.Location) *wire.ErrorPayload
	// Watch calls changed after a gate was shut or opened, one call after the other, until the queue is closed.
	Watch(changed func())
}

// View is a volume as a front sees it. Every call ends soon after ctx, without waiting for the server, and what it has begun goes on for
// the next one who asks.
type View interface {
	Root() Node // asks nobody
	// Look finds something in a folder by the name that programs see. path_not_found: the list does not have it.
	// If nobody can say whether something is gone that an older list had, it is another error.
	Look(ctx context.Context, folder Node, name string) (Node, error)
	// List returns a folder. If something in it is certainly missing, it returns the rest and an error.
	List(ctx context.Context, folder Node) ([]Named, error)
	// Open begins to read a file. changed: it is another one by now, and whoever looks again gets that.
	Open(ctx context.Context, file Node) (Reader, error)
	// Space never waits longer than 2 seconds. What nobody knows is nil.
	Space(ctx context.Context) wire.Space
}

// Noter is a View that wants to hear which program has opened a file with Open.
type Noter interface {
	Opened(ctx context.Context, file Node, r Reader, by Program)
}

// Node is a file or a folder. No other kinds are shown.
type Node struct {
	Path string // as listings write it, relative to the folder of the volume; "" for that itself
	// File is a text for which file this is. Fronts make their numbers and handles from it. For a file that is only read it changes with
	// Version; that of a folder never does. A file that is being written keeps it, see section 11 of the design. No two files have the same one.
	File  string
	Kind  wire.EntryKind
	Size  int64      // 0 if nobody knows it yet, and then the first Open says changed
	MTime *time.Time // nil if nobody knows it
	// Version is a text that says nothing by itself. Two nodes at one path with the same one have the same content, unless one IsWeak:
	// then nobody can tell, and nothing of the content may be kept. That of a folder never changes.
	Version string
	IsWeak  bool
	// IsHere says of an open file that a program has written to it, or can do that. So the content is on this computer, and nobody asks the
	// server for it. Only File.Node says it.
	IsHere bool
	// Mode has the nine bits that say who can use it at the server, or will be able to. 0: nobody knows, because many servers say nothing of
	// that.
	Mode fs.FileMode
}

// Named is a node in the list of its folder.
type Named struct {
	Name string // as programs see it
	Node
}

// Reader is an open file. Several calls can come at the same time.
type Reader interface {
	// ReadAt returns less than len(p) bytes only at the end of the file. changed: the file at the server is another one than at the Open.
	ReadAt(ctx context.Context, p []byte, off int64) (int, error)
	Close() error
}

// Front shows views in the file system.
type Front interface {
	Problem() error // why this computer cannot show any: mount_unavailable with details.missing, or nil
	// Mount shows a view at a place that exists and is empty. It asks no server.
	// If the system may still have the mount after an error, Mount returns it
	// alongside the error. The caller must keep it until Gone just as on success.
	Mount(v View, m Mount) (Mounted, error)
	// CleanUp takes away what a dead engine has left at a place, or wherever the table of mounts has this number, if it is not 0. in_use:
	// another engine is still at work there, and everything dead is away.
	CleanUp(place string, number uint32) error
	// Abort ends the mounts of an engine that was killed and cannot end, by their numbers, as far as somebody waits for them. The caller has
	// made sure of that.
	Abort(numbers []uint32)
}

// Limited is a Front that cannot do all that the one for Linux does.
type Limited interface {
	// MayWrite returns why programs can save in none of its volumes, whatever the server allows, with cannot_write and in words for the user.
	MayWrite() error
	// ClosesFiles says that an unmount with force ends what programs have open there. Otherwise they keep it until they close it.
	ClosesFiles() bool
	// MakesFolders says that the engine has to make the folder of a volume itself, because the system takes the mount of a dead engine away. Then programs
	// see the folder below it again, and one that mirrors it takes a folder of the user for an empty one.
	MakesFolders() bool
}

// Lettered is a Front whose places are drives with a letter, such as S:, as on Windows. Then nothing is made or closed on a disk. None of its
// functions asks a disk or a server.
type Lettered interface {
	// Drives says what has a letter, and what the system keeps one for, by the drive.
	Drives() (map[string]Drive, error)
	// Leads returns the path for which a drive stands, such as S:\docs for T: after "subst T: S:\docs", or "" if it is one of its own.
	Leads(drive string) string
	// Notes are what the user has to know about a drive that was just made, although it works.
	Notes(drive string) []string
	// OnNetwork returns the second path of a mount, such as \\filebridge\NAS, for programs that do not see the letter. It is in Places too.
	OnNetwork(m Mounted) string
}

// Drive is what has the letter of a drive.
type Drive struct {
	What string // for the user, in the middle of a sentence
	// IsAway says that it is only kept for something that is not there now. Nobody gets such a letter unless he asks for it.
	IsAway bool
	// IsKept says that not even then: the system would give it to that at any moment.
	IsKept bool
}

// Finder is a Mounted at which programs can see a file under another name than the one at the server, as on Windows, where two names that
// differ only in case are one.
type Finder interface {
	// Find returns the path of something, relative to the folder of the volume, from the names by which programs find it. It can wait for the
	// server.
	Find(ctx context.Context, names []string) (path string, err error)
}

// Mount says what a front shows and where.
type Mount struct {
	Volume, Name, Place string // Volume is the id
	IsOurs              bool   // the engine has made the folder, so it has the mode Closed while nothing is mounted there
}

// Mounted is a view that is in the file system.
type Mounted interface {
	// Places is where the table of mounts has it now, without links, but not where somebody has bound only a folder of it. It is read anew
	// each time.
	Places() []string
	// Unmount works wherever it is. in_use, only without force, says which programs are in the way, also in details.programs, as far as the
	// system shows them.
	Unmount(force bool) error
	Gone() <-chan struct{}  // closed when the table does not have it any more, whoever has done that
	Number() uint32         // the one that the system has for it, for CleanUp and Abort
	Ended() <-chan struct{} // closed when also the last program has closed its files, and the number means nothing any more
}

// Explained is a Mounted that can know why it has gone.
type Explained interface {
	// WhyGone is for people, and empty if it was somebody else.
	WhyGone() string
}
