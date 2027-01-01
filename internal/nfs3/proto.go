// Package nfs3 speaks version 3 of NFS (RFC 1813) with the client of the system, so that macOS shows a volume as a folder without a driver and without
// root. It knows the protocol, and nothing of volumes: a Handler answers. The names here are those of the RFC, without the 3 at their end.
package nfs3

import (
	"context"
	"strconv"
	"time"
)

// MostData is how much one call reads or writes at most. The server asks for no more, whatever the client wants, and FSInfo cannot promise
// more either.
const MostData = 1 << 20

// Handle stands for a file or a folder. The client gets it from an answer and sends it back, and knows nothing about it. It has up to 64 bytes.
type Handle string

// Status is the end of a call. Handler returns it as an error, also with a number that has no name here: the client of macOS gives each one below 10001 to
// the program as it is. Every other error is a fault of ours: the client gets ErrServerFault, and the log the text.
type Status uint32

const (
	OK             Status = 0
	ErrPerm        Status = 1
	ErrNoEnt       Status = 2
	ErrIO          Status = 5
	ErrNXIO        Status = 6
	ErrAcces       Status = 13
	ErrExist       Status = 17
	ErrXDev        Status = 18
	ErrNoDev       Status = 19
	ErrNotDir      Status = 20
	ErrIsDir       Status = 21
	ErrInval       Status = 22
	ErrFBig        Status = 27
	ErrNoSpc       Status = 28
	ErrROFS        Status = 30
	ErrMLink       Status = 31
	ErrNameTooLong Status = 63
	ErrNotEmpty    Status = 66
	ErrDQuot       Status = 69
	ErrStale       Status = 70 // the handle means nothing any more, and the client asks for the name once more
	ErrRemote      Status = 71
	ErrBadHandle   Status = 10001
	ErrNotSync     Status = 10002
	ErrBadCookie   Status = 10003
	ErrNotSupp     Status = 10004
	ErrTooSmall    Status = 10005
	ErrServerFault Status = 10006
	ErrBadType     Status = 10007
	ErrJukebox     Status = 10008 // it takes long, and the client asks again after a while
)

type FileType uint32

const (
	Regular   FileType = 1
	Directory FileType = 2
	Symlink   FileType = 5
)

// Attr is what is known of a file or a folder (fattr3). A nil *Attr in an answer says nothing, and then the client asks.
type Attr struct {
	Type                FileType
	Mode                uint32 // only the twelve bits
	Links               uint32
	UID, GID            uint32
	Size, Used          uint64
	FileSystem, FileID  uint64
	ATime, MTime, CTime time.Time
}

// SetAttr is what a program wants to have changed (sattr3). Nil leaves it as it is.
type SetAttr struct {
	Mode, UID, GID *uint32
	Size           *uint64
	ATime, MTime   *time.Time // the zero time is that of the server
}

// Change is what a folder or a file was right before a call, and what it is after it (wcc_data). With both, the client knows whether somebody else was there
// in between. Before counts only its size and its times.
type Change struct{ Before, After *Attr }

// Caller is the user whom the client names (AUTH_SYS). Nothing proves it: everybody on this computer can say so. It is nil for AUTH_NONE.
type Caller struct {
	UID, GID uint32
	Groups   []uint32
}

// Access are the bits of ACCESS.
type Access uint32

const (
	AccessRead    Access = 0x01
	AccessLookup  Access = 0x02
	AccessModify  Access = 0x04
	AccessExtend  Access = 0x08
	AccessDelete  Access = 0x10
	AccessExecute Access = 0x20
)

// Verifier is a mark that stays the same as long as something else does: for a list, that cookies of it still count; for writes, that the server has not
// begun anew and lost what it had only in memory.
type Verifier [8]byte

// Stable says what a program needs of a write.
type Stable uint32

const (
	Unstable Stable = 0 // memory is enough until COMMIT
	DataSync Stable = 1
	FileSync Stable = 2
)

type (
	Lookup struct {
		Handle    Handle
		Attr      *Attr
		Directory *Attr
	}
	Read struct {
		// Data belongs to the server afterwards.
		Data []byte
		// IsEnd says that nothing comes after this. A client that gets fewer bytes than it has asked for, without that, asks for the rest.
		//
		// That of macOS takes no bytes for the end, and fills up with zeros what is missing until the size that it knows. So no Data without IsEnd is a
		// fault, and so is IsEnd without an Attr, or with a Size that is not reached. The program gets an error then.
		IsEnd bool
		Attr  *Attr
	}
	Write struct {
		Count     uint32
		Committed Stable
		Verifier  Verifier
		Change    Change
	}
	// Made is the answer to everything that makes something new. A zero Handle is allowed, and then the client looks for the name.
	Made struct {
		Handle    Handle
		Attr      *Attr
		Directory Change
	}
	// Create says what happens if the name is there: with IsGuarded ErrExist, and with a Verifier the same file again, if it was made with that.
	Create struct {
		IsGuarded bool
		Verifier  *Verifier
		Attr      SetAttr
	}
	// Entry is a line of a folder. Cookie is where a list goes on after it. It is never 0, 1 or 2: those are the beginning, "." and "..", for which
	// nobody asks the Handler, but for their numbers.
	Entry struct {
		FileID uint64
		Name   string
		Cookie uint64
		Attr   *Attr  // only for READDIRPLUS, and also there it can be missing
		Handle Handle // the same
	}
	List struct {
		Directory *Attr
		Parent    uint64 // the FileID of the folder above it, or its own at the top
		Verifier  Verifier
		Entries   []Entry
		IsEnd     bool // of the folder, with the last one of Entries
	}
	FSStat struct {
		Attr                                  *Attr
		TotalBytes, FreeBytes, AvailableBytes uint64
		TotalFiles, FreeFiles, AvailableFiles uint64
		Unchanged                             time.Duration // for so long nothing of this will be another number
	}
	// FSInfo is the same for everything in a volume, and so is PathConf: the client asks once. A size of 0 for reads, writes and lists
	// is the most that the server can do.
	FSInfo struct {
		Attr                                     *Attr
		MostRead, BestRead, MostWrite, BestWrite uint32
		BestList                                 uint32
		MostSize                                 uint64
		TimeStep                                 time.Duration
		CanSetTime                               bool
		HasHardLinks, HasSymlinks                bool
	}
	PathConf struct {
		Attr            *Attr
		MostLinks       uint32
		LongestName     uint32
		IgnoresCase     bool
		KeepsCase       bool
		RefusesLongName bool
	}
)

// Handler answers the calls of the client. Several come at the same time, also for one file, and the client can send one twice if the first
// answer has taken long. An error is a Status, see there; where an answer has attributes in the RFC, they count with an error too.
//
// ctx ends when the connection of the client does. For a call that changes something it ends only with Close: the client sends such a call
// again over a new connection, and gets the answer to the first one, which nobody else hears.
//
// The server has looked at what comes from the wire. A handle has up to 64 bytes, and need not be one that a Handler has given. A name has 1
// to 1024 bytes without "/" and zero bytes. Only Lookup gets "." and "..", the folder itself and the one above it. An offset and what comes
// after it fit into an int64.
type Handler interface {
	// Mount is the call of the program that mounts. The path is what stands behind "127.0.0.1:" there. If the answer is lost, the client asks
	// once more, and the handler too: nobody can tell that from somebody else who has seen the path.
	Mount(ctx context.Context, by *Caller, path string) (Handle, error)
	// Unmounted says that the client has given a path back. It need not come, and everybody can say so.
	Unmounted(path string)

	GetAttr(ctx context.Context, h Handle) (*Attr, error)
	Access(ctx context.Context, by *Caller, h Handle, wants Access) (may Access, attr *Attr, err error)
	Lookup(ctx context.Context, dir Handle, name string) (Lookup, error)
	ReadLink(ctx context.Context, h Handle) (target string, attr *Attr, err error)
	Read(ctx context.Context, h Handle, offset uint64, count uint32) (Read, error)
	// ReadDir returns the entries after a cookie, 0 for all, and then the verifier says nothing. most is how many can fit into the answer at
	// most, with isPlus if each has its Attr and a Handle of 32 bytes: with more the server takes the first ones, and the client comes back
	// with the cookie of the last one. No entry without IsEnd is a fault. ErrBadCookie would say that the list is another one by now, but that
	// of macOS does not begin anew then: it ends the list there without an error (read in its source), and a program that mirrors the folder
	// deletes its copy of the rest.
	ReadDir(ctx context.Context, dir Handle, cookie uint64, verifier Verifier, isPlus bool, most int) (List, error)
	FSStat(ctx context.Context, h Handle) (FSStat, error)
	FSInfo(ctx context.Context, h Handle) (FSInfo, error)
	PathConf(ctx context.Context, h Handle) (PathConf, error)

	// guard, if not nil, is the time that the file has to have, or ErrNotSync.
	SetAttr(ctx context.Context, by *Caller, h Handle, to SetAttr, guard *time.Time) (Change, error)
	Write(ctx context.Context, h Handle, offset uint64, data []byte, stable Stable) (Write, error)
	Commit(ctx context.Context, h Handle, offset uint64, count uint32) (Verifier, Change, error)
	Create(ctx context.Context, by *Caller, dir Handle, name string, how Create) (Made, error)
	MkDir(ctx context.Context, by *Caller, dir Handle, name string, attr SetAttr) (Made, error)
	SymLink(ctx context.Context, by *Caller, dir Handle, name, target string, attr SetAttr) (Made, error)
	Remove(ctx context.Context, dir Handle, name string) (Change, error)
	RmDir(ctx context.Context, dir Handle, name string) (Change, error)
	Rename(ctx context.Context, from Handle, name string, to Handle, newName string) (source, target Change, err error)
	Link(ctx context.Context, h Handle, dir Handle, name string) (attr *Attr, directory Change, err error)
}

// A Gate is a Handler that says who may ask for what. The server asks it before each call of NFS besides NULL, and answers ErrAcces if it says no. So no method
// of the Handler can forget to look who asks, and most of them do not hear it. Procedure is one of Procedures.
type Gate interface {
	May(by *Caller, procedure string) bool
}

// A Knower is a Handler that can say whether a handle is right without asking anybody. Whoever shows one over a new connection is the client, also before there is
// an answer. After a break the client sends everything at once that has none yet, and the first of that can have to wait for long.
type Knower interface {
	Knows(h Handle) bool
}

// ReadOnly answers every call that would change something. A Handler for a volume in which programs can only read has it inside.
type ReadOnly struct{}

func (ReadOnly) SetAttr(context.Context, *Caller, Handle, SetAttr, *time.Time) (Change, error) {
	return Change{}, ErrROFS
}

func (ReadOnly) Write(context.Context, Handle, uint64, []byte, Stable) (Write, error) {
	return Write{}, ErrROFS
}

func (ReadOnly) Commit(context.Context, Handle, uint64, uint32) (Verifier, Change, error) {
	return Verifier{}, Change{}, ErrROFS
}

func (ReadOnly) Create(context.Context, *Caller, Handle, string, Create) (Made, error) {
	return Made{}, ErrROFS
}

func (ReadOnly) MkDir(context.Context, *Caller, Handle, string, SetAttr) (Made, error) {
	return Made{}, ErrROFS
}

func (ReadOnly) SymLink(context.Context, *Caller, Handle, string, string, SetAttr) (Made, error) {
	return Made{}, ErrROFS
}

func (ReadOnly) Remove(context.Context, Handle, string) (Change, error) { return Change{}, ErrROFS }
func (ReadOnly) RmDir(context.Context, Handle, string) (Change, error)  { return Change{}, ErrROFS }

func (ReadOnly) Rename(context.Context, Handle, string, Handle, string) (source, target Change, err error) {
	return Change{}, Change{}, ErrROFS
}

func (ReadOnly) Link(context.Context, Handle, Handle, string) (*Attr, Change, error) {
	return nil, Change{}, ErrROFS
}

func (s Status) Error() string { return "nfs: " + s.text() }

func (s Status) text() string {
	switch s {
	case OK:
		return "no error"
	case ErrNoEnt:
		return "it does not exist"
	case ErrROFS:
		return "programs can only read there"
	case ErrStale:
		return "it is another one by now"
	case ErrJukebox:
		return "it takes long, so ask again"
	default:
		return "status " + strconv.Itoa(int(s))
	}
}
