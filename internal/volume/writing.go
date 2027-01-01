package volume

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is the contract for writing, see docs/design/volumes.md, section 11.

// Program is one that asks: a process and its start, because the system uses numbers again. The zero value is one that nobody can name.
type Program struct {
	PID   int // of the process, and not of the thread that has asked
	Start time.Time
}

// everybody is no number of a process.
const everybody = -1

// Everybody stands for all programs since the start of this computer. It is for a front whose system does not say which of them asks: what one of them has
// seen of a file, all have. So a program that saves over what somebody else has changed since does not replace that, as if it was known who it is. The price is
// a conflict too many, if it has never read the file and another one had read the version before. Nobody can say what such a program has seen before a crash of
// the engine, so there the version counts with which it comes: otherwise the first save in each file would be a conflict, see pairs.canHaveLost.
func Everybody(booted time.Time) Program { return Program{PID: everybody, Start: booted} }

// Access is how a program opens a file.
type Access struct {
	Write  bool
	Append bool // it only adds to the file, so what it replaces is what the server has, whatever it has read before; see AtEnd
	Empty  bool // the file is empty from the moment on in which it is open, and that counts as a write
	IsNew  bool // for Create: exists if something has the name
	// Mode is for Create: the bits with which the program makes the file, or 0. Whoever may not read it with them never gets to read it at
	// the server either.
	Mode fs.FileMode
	// Size is for a program that only gives a file another size: it has that from the moment on in which it is open, which counts as a write.
	// The kernel locks the file for that, so it has 30 seconds, and only what stays is fetched. 0 is the same as Empty.
	Size *int64
}

// LongestName is how many bytes a name can have on most disks. Those of a server can be longer, but a new one is mostly refused.
const LongestName = 255

// Writable is the View of a volume that is not read-only. The rules of View hold: each call ends soon after ctx.
//
// After nil, what a call says is on the disk of this computer, and for MakeFolder, Remove, RemoveFolder and the Rename of what is at the
// server, it is there. If one of these four ends with an outage or with the end of ctx, it can have happened or still happen, and
// whoever looks again sees what has become of it. After every other error, nothing has happened. in_use is for something with
// which a transfer works.
//
// The kernel locks a folder during Create, MakeFolder, Remove, RemoveFolder and Rename. So all that one of them waits for has 30 seconds
// together, and then the error is remote_timeout.
type Writable interface {
	View
	// OpenFor is Open for a program. Every open file of such a volume comes from here or from Create. To write, it needs the server,
	// unless a change is there already, and fetches the whole file, for as long as something comes. changed as for Open. ErrLink: the file
	// is a link, and nobody could give the new content its name without taking that away.
	OpenFor(ctx context.Context, file Node, how Access, by Program) (File, error)
	// Create makes a file that is only on this computer until it is sent. changed: a file has the name by now, and OpenFor opens that,
	// which can take long. exists: the same with IsNew, and for a folder, or a name that is there in another spelling. ErrName.
	Create(ctx context.Context, folder Node, name string, how Access, by Program) (File, error)
	// MakeFolder makes a folder at the server. exists, ErrName. mode is as Access.Mode. If the server does not close the folder for others,
	// that is an error, and the folder is there all the same, and empty.
	MakeFolder(ctx context.Context, folder Node, name string, mode fs.FileMode, by Program) (Node, error)
	// Lists says that a program is about to read the list of a folder, see ErrLink. It asks nobody.
	Lists(folder Node, by Program)
	// Remove puts a file into the trash. Whoever has it open goes on with a file that has no name. changed: the program has opened or
	// saved another one there. This error comes once, and then whoever insists deletes what is there. A front must not say it with
	// ESTALE, or the kernel insists by itself. ErrLink: the way to the file leads through a link in this volume, and the program has not
	// made the file itself, or has read the list of its folder since. On a disk, whoever deletes a folder deletes only the link.
	Remove(ctx context.Context, folder Node, name string, by Program) error
	// RemoveFolder puts a folder into the trash that has nothing but the trash of filebridge in it. ErrNotEmpty. ErrLink as for Remove. If
	// the folder is a link itself, only that goes.
	RemoveFolder(ctx context.Context, folder Node, name string, by Program) error
	// Rename gives something another name in this volume. A file that has the name goes to the trash. exists: with isNew, or for a folder; ErrElsewhere:
	// the new name stays on this computer, or is at another server; changed: as for Remove, but each time. A file that a program has written
	// keeps its Node.File, and so does a folder. The front has to change the paths of its nodes. ErrLink: it would take something away from
	// behind a link, or replace one.
	Rename(ctx context.Context, folder Node, name string, to Node, newName string, isNew bool, by Program) error
	// SetTime gives a file another time that this program has not open for writing. If it is at the server already, that changes it there, and has 30
	// seconds. It is no change of the content: Node.File and Node.Version stay. errors.ErrUnsupported: the server cannot do it. changed: somebody else has
	// saved the file since, and with this time it would look old, so a front must not say it with ESTALE, see Remove. ErrLink as for SetMode.
	SetTime(ctx context.Context, file Node, at time.Time, by Program) error
	// SetMode changes who can use a file or a folder at the server, to exactly these bits. For what is not there yet, they go along with it.
	// If the server does not change them, that is only an error if somebody can read it who should not. Node.Mode has what is so. ErrLink: it
	// is behind a link, and the program has not made it itself, or has read the list of its folder since. A file that has lost its name has no
	// path here. changed: there is another file or folder by now.
	SetMode(ctx context.Context, what Node, mode fs.FileMode, by Program) error
	// Now is how a file looks at this moment, by its Node.File. It asks nobody. For what no program has written, it returns the node, with the
	// permissions that the server has by now. If its Version has become incomplete or interrupted, Now says how much of it there is.
	Now(file Node) Node
	// IsShared reports whether programs can write to the same files through another volume. Then a front must not go by what it has known of
	// the size of a file a moment ago.
	IsShared() bool
	// Room is how much programs can still save here before something was sent. Space says only what the server has.
	Room() int64
	// MakesRoom is for a front whose system tells programs too late that a new file has no room. If there is none at all, what was deleted goes, the oldest
	// first. ErrFull: that was not enough.
	MakesRoom() error
	// Longest is how many bytes a name can have in a folder on most servers. It asks nobody, and only the server refuses a name.
	Longest(folder Node) int
	// Written is how the server writes a name that programs see in a folder. It asks nobody. false: nobody has seen that yet, but what a step has
	// just brought there or taken away is known.
	Written(folder Node, name string) (written string, ok bool)
	// Here finds a file by its name that programs of this computer have saved and that was not sent yet, or stays here. It asks nobody. It is for names for
	// which a system looks all the time.
	Here(folder Node, name string) (Node, bool)
}

// File is an open file of a Writable. All with the same Node.File have the same content at every moment, through each volume.
//
// Its Close is the end of the open file, after which its writer has gone. It can take as long as a copy in the spool, but nobody waits
// for it. It never fails for the caller: what cannot be written down is tried again until it works.
type File interface {
	Reader
	// Node is as Writable.Now. If the version has become incomplete or interrupted, this is another file, and weak: nobody can write to it.
	Node() Node
	// Write says where it has written. off is AtEnd for what a program appends: the end that the caller knows can be an old one. ErrFull.
	// After one error, every later Write, Truncate, Flush and Sync has the same one: this version is incomplete, and is never sent by
	// itself.
	Write(ctx context.Context, p []byte, off int64) (n int, at int64, err error)
	Truncate(ctx context.Context, size int64) error
	// SetTime is for a file that this program has written to. Otherwise the error is errors.ErrUnsupported.
	SetTime(ctx context.Context, at time.Time) error
	// Made is Access.Mode for a front that hears of it only after Create.
	Made(mode fs.FileMode) error
	// Flush is one close of a program, and there can be several. Sync is fsync. They wait for the disk of this computer, and never for
	// a server. If the program ends meanwhile, the work goes on without it. After nil, no crash takes away what was written before. If
	// nothing was written through this open file, Flush does nothing. Sync is for all of the file, because what a program writes into a
	// mapping comes through any open file.
	Flush() error
	Sync() error
	// Rests says that nobody has read for a while. It is for a front that hears of no close, and only for an open file that is not for writing. As long as a program
	// has a file open that another one has written here, nobody else on this computer can save there, also after all was sent. One that rests does not count for
	// that until somebody reads on, and that one gets the same version, whatever has come there since, or changed if programs have needed its room meanwhile.
	Rests()
	// Abandon is Close if the kernel has gone away, or if a program was ended while it wrote. Nobody knows whether it was done, so its version is
	// interrupted. If isLeft is not nil, it is asked last, after the wait for the disk: another program can have gone on with the file by then, and
	// says itself when all of it is whole.
	Abandon(isLeft func() bool)
}

// AtEnd is the position of a Write that goes to the end of the file, wherever that is at this moment.
const AtEnd = -1

// These errors are for a front, beside those of View. in_use is EBUSY there, exists EEXIST, cannot_write EROFS, and errors.ErrUnsupported
// EOPNOTSUPP.
var (
	ErrFull      = spool.ErrFull                                                          // ENOSPC
	ErrMissing   = spool.ErrMissing                                                       // EIO, also if the reason was a full disk: more room brings nothing back
	ErrName      = errors.New("filebridge keeps names like this for itself")              // EPERM
	ErrLink      = errors.New("this is a link at the server, or behind one")              // EPERM
	ErrNotEmpty  = errors.New("the folder is not empty")                                  // ENOTEMPTY
	ErrElsewhere = errors.New("one rename cannot bring it there, so it has to be copied") // EXDEV
)

// Writing is what the volumes of an engine need so that programs can write. Without it, all of them are read-only.
type Writing struct {
	DB    *state.DB // with the tables of internal/changes; a Service takes its own, and so for Listed
	Spool spool.Spool
	Steps Steps
	// MayWrite returns cannot_write, with a reason, if the files of a connection cannot be replaced. It asks no server.
	MayWrite func(at wire.Location) error
	// KnowsModes reports whether the server of a place says and keeps who can use a file. Otherwise nobody sees anything else either. It asks
	// no server.
	KnowsModes func(at wire.Location) bool
	IsKept     func(name string) bool // whether a name stays on this computer; the front knows them
	// Listed is how a server writes a name that programs see, see Config. Without it, both are the same.
	Listed func(name string) string
}

// Steps is what the queue does for programs that write. internal/queue implements it.
//
// MakeFolder, Trash and Move return nil only if the server has done it. They return at once if the gate is shut, and otherwise after 30
// seconds at the latest. If ctx or this time ends before a step has begun, the step is taken back. If it has begun, the error is
// remote_timeout or that of ctx: it is found out later, also by the next engine, and told. After exists, changed, path_not_found and
// in_use, nothing has happened. Nobody may call them with a lock or in a transaction.
type Steps interface {
	// IgnoresCase says whether the server takes two spellings of a name for one. It is also true if nobody can tell. The server is
	// asked at most once.
	IgnoresCase(ctx context.Context, at wire.Location) (bool, error)
	// Slash returns how the server writes the character ／ in a new name: as it is, or with a quote sign in front. "" if nobody knows. The
	// server is asked at most once.
	Slash(ctx context.Context, at wire.Location) (string, error)
	// IsLink reports whether something is a link at the server, as far as that says it. child is the name of something in it, or empty:
	// some servers tell only by that. path_not_found: one of the two is not there.
	IsLink(ctx context.Context, at wire.Location, child string) (bool, error)
	// Busy returns in_use if a transfer or another step works at a place, above or below it. isWrite is for a program that only
	// begins to write a file there: then those do not count that only read, nor the sending of the change at exactly this place. It
	// belongs into the transaction that writes down what the program wants.
	Busy(tx *sql.Tx, at wire.Location, isWrite bool) error
	// Wake says that something can be sent soon. Without it, the queue sees that within a minute.
	Wake()
	// MakeFolder makes one folder. path_not_found: the one above is not there, and is not made. It is no error if the folder exists, so
	// this can be called twice, and whoever wants a new one looks before.
	MakeFolder(ctx context.Context, at wire.Location) error
	// SetMode changes who can use a file or a folder at the server, and returns the bits that it has then. errors.ErrUnsupported: the server
	// knows no permissions. A refusal is only an error if somebody can read it who should not. It can be called twice. As long as something
	// is on its way into a folder, the owner can write there whatever the mode says, and the bits say so too.
	SetMode(ctx context.Context, at wire.Location, kind wire.EntryKind, mode changes.Mode) (now fs.FileMode, err error)
	// SetsTimes returns errors.ErrUnsupported if SetTime cannot work at a place. It asks no server that has answered once.
	SetsTimes(ctx context.Context, at wire.Location) error
	// SetTime gives a file at the server another time. seen is what the core knows of it there, and file its Node.File. The news are those that Tell brings
	// too: if the server does it only when ctx has ended, they come there. The errors are changed, if the server has another file, path_not_found, in_use,
	// if a transfer or a sending is at work there, remote_denied, and errors.ErrUnsupported. After every other error, nobody knows whether the server has
	// done it or still does. HasTime finds that out, and changes nothing there: without news, it has not happened yet.
	SetTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (news changes.News, err error)
	HasTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (news changes.News, err error)
	// Trash deletes a file with its change, only its change, or a folder with nothing in it. A sending is given up before.
	Trash(ctx context.Context, volume string, what changes.Thing) error
	// Move is for everything that the server has. With what.Over, a file gets the name of another one, which goes to the trash with its change. changed
	// is for both of them. The changes at the place and below it go along. So does a version that is just getting its
	// name there, and Move does not say so: whoever has to know that calls Hold and Stop before.
	Move(ctx context.Context, volume string, what changes.Thing, to wire.Location) error
	// Between returns the names in a folder at which such a rename over a file has begun, if nobody knows yet how it has ended, also for the last engine.
	// Until then all counts as before, whatever the server shows. It asks nobody, and can be called with a lock.
	Between(folder wire.Location) map[string]changes.Between
	// Kept is where the file is in the trash that a place had at some time, if the queue has replaced it since then and not after until, which can be zero.
	// It is empty if that has none.
	Kept(ctx context.Context, at wire.Location, since, until time.Time) (wire.Location, error)
	// Stop gives up the sending of a change, unless its copy is proven already: then it waits until that has its name. The queue does
	// not begin again for changes.Settle. in_use after 30 seconds.
	Stop(ctx context.Context, change int64) error
	// Hold keeps the queue from beginning with a change until changes.Settle after free, or for 30 seconds: a program waits for its turn there,
	// or had to wait for the answer to its last step, and its next one belongs to the same file. Several can hold one. What has waited for
	// changes.Longest is sent as soon as nobody holds it.
	Hold(change int64) (free func())
	// Tell calls told after each transaction with which a step has ended, one call after the other, until the queue is closed. Whoever
	// comes later reads the tables.
	Tell(told func(changes.News))
}
