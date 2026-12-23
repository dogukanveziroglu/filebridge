// Package queue copies files between connections, gives them other places in their own, and puts
// them into the trash and back. Its database is the only truth about what has been asked, what is
// done and what comes next. See docs/design/engine.md, section 8.
package queue

import (
	"context"
	"errors"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Files is what the queue needs from the backends. internal/rcl/transfer implements it.
// Every method can be called again after it was interrupted at any point. Errors are
// wire.Errors; the queue decides from the code whether to wait, to try again or to give up.
type Files interface {
	// Stat describes one path. It returns path_not_found only when that is certain.
	Stat(ctx context.Context, at wire.Location) (wire.Entry, error)
	// List returns one folder, with the rules of Runtime.List.
	List(ctx context.Context, at wire.Location) (wire.Listing, error)
	// Folder returns nil only if a path is certainly a folder, and path_not_found only if there
	// is certainly none. It does not have to read the folder. mount is where the disk is mounted
	// that has the path, also if the folder is missing. It tells a disk from the empty folder
	// below its mount point, and is empty where nobody can do that, as on a server.
	Folder(ctx context.Context, at wire.Location) (mount string, err error)
	// Has asks for one file or folder, with one request and without reading a folder. It is
	// false only if the server says that there is no such item. The error is
	// errors.ErrUnsupported, tested with errors.Is, if the backend has no such request: FTP,
	// object stores and all wrappers, for example. That never changes for a connection.
	Has(ctx context.Context, at wire.Location) (bool, error)
	// MakeFolder makes a folder and the folders above it. It is no error if it exists.
	MakeFolder(ctx context.Context, at wire.Location) error
	// Mark writes a small file under the temporary name of an upload, so that Has can tell later
	// whether the folder is still the same. It makes no folder. Discard deletes the file. The error
	// is errors.ErrUnsupported if the target has no temporary names.
	Mark(ctx context.Context, u Upload) error
	// Names says how the target compares names.
	Names(ctx context.Context, connection string) (Names, error)

	// Upload copies a file and verifies it. Afterwards the data is either under the
	// temporary name of the upload or, if the target shows no half-written files, already
	// under its final name; Receipt.Committed says which. It never replaces a file, and
	// returns ErrExists if the final name is taken. Discard comes after every other error. The
	// error is a ConnectionError if it is certain which of the two connections it is about.
	Upload(ctx context.Context, u Upload, progress func(Progress)) (Receipt, error)
	// Commit gives an upload its final name. It returns ErrExists if the name is taken, and
	// nil if an interrupted Commit had already done it. After ErrExists it can be called
	// again for the same upload with another name in the same folder. ErrDamaged means that the
	// temporary file is not what Upload has proven any more, or gone.
	Commit(ctx context.Context, u Upload, r Receipt) error
	// Discard deletes what an interrupted upload has left: the temporary name of exactly
	// this upload, or the final name if the upload went there directly and never finished.
	// It must not delete anything else, whatever has happened to the names meanwhile. A
	// complete file under the final name that may be from this upload stays if that cannot
	// be proven; the next Upload recognises it by its content.
	Discard(ctx context.Context, u Upload) error

	// Look describes one thing without reading the folder that it is in, where the server can say
	// it in another way. A symbolic link of the local disk is a link. Most servers show what a
	// link leads to instead. The error is path_not_found only if there is certainly nothing.
	Look(ctx context.Context, at wire.Location) (wire.Entry, error)
	// Move gives one thing another place in its connection, with one request, and never through the
	// engine. It replaces nothing, makes no folder, and does not follow a symbolic link. nil means
	// that the thing is at its new place and not at the old one any more. The other answers:
	//
	//   - ErrExists: something has the new name. path_not_found: there is nothing at the old place,
	//     or the folder of the new one is missing. ErrCannotMove: the server cannot do it, because the
	//     places are on two disks, for example. After these, nothing has happened.
	//   - A Refused error: nothing has happened either, and the error says why.
	//   - ErrPartly: the thing is at both places, at each of them perhaps only in part.
	//   - ErrNotShown, only with Again: the server shows it at neither place. It can be at its new one,
	//     as a link that leads nowhere from there, or the disk with both is not mounted, or somebody has
	//     taken it away.
	//   - ErrAtWork: the server has not answered an earlier call yet that this one has to wait for, or it
	//     may go on with that without an answer. It can need minutes for a large folder, and before that
	//     nobody can look.
	//   - Every other error: nobody knows. The server may still do it, or have done it. The next call
	//     needs Again.
	Move(ctx context.Context, m Move) error
	// TrashFolder makes the folder for what one operation takes out of a folder, and returns its
	// path. It is <folder>/.filebridge-trash/<operation>, or another one if the server refuses that;
	// IsTrash knows them all. It is no error if it exists. The error is path_not_found if the folder
	// itself is missing, which can be on a disk that is not mounted, and ErrAtWork as for Move.
	TrashFolder(ctx context.Context, folder wire.Location, operation string) (path string, err error)
	// Tidy removes a folder that TrashFolder has made, if nothing is in it any more. Whether that
	// has worked is not important.
	Tidy(ctx context.Context, at wire.Location)
}

// Move is one thing that gets another place in its connection.
type Move struct {
	// Item is unique for ever, like that of an Upload. The next call for the same one waits until
	// the last one has really ended, also if nobody has waited for that any more.
	Item       string
	Connection string
	From, To   string
	Kind       wire.EntryKind // as Look has said
	// Again says that a call for this item has begun before and that nobody knows how it has ended.
	// Move looks at both places before it sends anything.
	Again bool
	// Ask, with Again, only finds out how it has ended. If the thing is still at its old place, the
	// error is ErrNotMoved.
	Ask bool
}

// The answers of Move, see there.
var (
	ErrCannotMove = errors.New("the server cannot give it that place")
	ErrNotMoved   = errors.New("it is still at its old place")
	ErrPartly     = errors.New("the server has moved only a part of it")
	ErrNotShown   = errors.New("the server shows it neither at its old place nor at its new one")
	ErrAtWork     = errors.New("the server has not answered the last request yet")
)

// Refused marks an error of Move after which nothing has happened for certain. If it is lasting, the
// next try gets the same answer, unless the user does something about it.
type Refused struct {
	Err     error
	Lasting bool
}

func (r *Refused) Error() string { return r.Err.Error() }
func (r *Refused) Unwrap() error { return r.Err }

// The names of the folders in which deleted things are, beside their old places.
const (
	TrashName = ".filebridge-trash"
	// VisibleTrashName is for servers that refuse a dot in front, or do not show such names.
	VisibleTrashName = "filebridge-trash"
)

// IsTrash reports whether a folder has the name of a trash. If nobody but its owner can write
// into a TrashName, the others have folders of their own: TrashName, a hyphen and the operation.
func IsTrash(name string) bool {
	name = key(name, true)
	for _, trash := range []string{TrashName, VisibleTrashName} {
		if trash = key(trash, true); name == trash || strings.HasPrefix(name, trash+"-") {
			return true
		}
	}
	return false
}

// ErrExists means that the final name is taken by something else.
var ErrExists = errors.New("the name exists already")

// ConnectionError says which connection an error is about. Without it, the queue has to ask both
// connections of an upload, and that would send a wrong password once more.
type ConnectionError struct {
	Connection string
	Err        error
}

func (e *ConnectionError) Error() string { return e.Err.Error() }
func (e *ConnectionError) Unwrap() error { return e.Err }

// ErrDamaged means that the file has to be copied again, because a verified copy was damaged or
// deleted before it got its final name.
var ErrDamaged = errors.New("the copy was damaged after it was verified")

// Upload is one attempt to copy one file.
type Upload struct {
	// Item is unique for ever, and new for every attempt. The temporary name is fb-<Item>.partial,
	// with a dot in front if the final name has one.
	Item   string
	Source wire.Location
	Target wire.Location
	// Seen is what the listing said about the source. If the source looks different when
	// the copy starts or ends, the upload fails and nothing is committed.
	Seen wire.Entry
}

// Progress is how far an upload has come.
type Progress struct {
	State wire.ItemState // ItemCopying or ItemVerifying
	Bytes int64          // of the file, while copying
}

// Receipt proves an upload.
type Receipt struct {
	Verified  string `json:"verified"` // as in wire.TransferItem
	Committed bool   `json:"committed"`
	Size      int64  `json:"size"`
	// SHA256 is the hash of the content. Commit needs it after an interruption, to tell
	// whether the file with the final name is the one that was uploaded.
	SHA256 string `json:"sha256"`
}

// Names are the rules for names at a target.
type Names struct {
	IgnoreCase bool
	// VirtualFolders is true for object stores, where MakeFolder may do nothing.
	VirtualFolders bool
	// HidesLinks is true if the server may not show a symbolic link that leads nowhere, and says that
	// there is nothing.
	HidesLinks bool
	// Slash is how names at the target write the character ／, or "" if a name stays as it is.
	// In a path, a ／ alone can also stand for a slash in a name, which only some services
	// allow, and with a quote sign, as ‛／, it is always the character itself. One backend
	// writes "AC／DC" in the first way and the next one in the second, and without this the
	// copy would get another name, with a quote sign in it.
	Slash string
}
