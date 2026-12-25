// Package queue copies files between connections, gives them other places in their own, puts them
// into the trash and back, and deletes for good what is there. Its database is the only truth about
// what has been asked, what is done and what comes next. See docs/design/engine.md, section 8.
package queue

import (
	"context"
	"errors"
	"strings"
	"time"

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

	// Erase deletes things for good that are side by side in one folder that TrashFolder has made. A
	// folder goes with everything in it. Nobody can undo that, so in every doubt a thing stays:
	//
	//   - Nothing on the way from the trash to a thing may be a symbolic link. A link in the place of a
	//     thing or inside of it is deleted itself, never what it leads to. If a server does not say
	//     what is a link, and nobody can find out, the folder stays.
	//   - If a disk is mounted in a folder, all of it stays, with in_use. Where a server does not say so
	//     before, only the folder with the disk stays, and the rest goes.
	//   - What is not the thing of the list, by its kind, or the size and the time of a file, stays,
	//     with changed. A link on a server can have been listed as what it leads to.
	//
	// Erase calls on.Ended for each thing that it is done with. After a call that has ended early it can
	// be called again, and goes on with what is left. Meanwhile the rest of a folder can be scattered over
	// names of the engine in the same place, made from the ID, so nobody can put it back any more. The
	// order of the things is not fixed. The errors:
	//
	//   - path_not_found: the folder itself is not there; perhaps its disk is not mounted. changed: it
	//     is not the one of the operation, or a link leads to it. cannot_erase: this connection cannot
	//     do it. After these, nothing has happened.
	//   - ErrAtWork: an earlier request there has not ended yet.
	//   - Every other error: things without an end can be gone, or a part of them.
	//
	// If ctx ends, Erase sends nothing more, but a server can go on with what it was asked for, also
	// after a restart of the engine. So after every call that has not come to its end, somebody has to
	// call again, at least with Ask, before anything else is done in the folder.
	Erase(ctx context.Context, e Erase, on Erasing) error
}

// Erase says what to delete for good.
type Erase struct {
	// Folder is the one in the trash that belongs to one operation, and Operation the name of that,
	// as TrashFolder has got it. The two have to fit together.
	Folder    wire.Location
	Operation string
	Things    []Erased
	// Whole says that the list of the trash has nothing else in the folder. Some servers can delete
	// a folder only together with everything beside it. But something can be there that no list has: the
	// user has taken it off, or another program has put it there. So whoever deletes the whole folder
	// has to list it before, and if anything is there that is not one of the things, all of them stay, with
	// cannot_erase.
	Whole bool
	// Ask only finds out how the last call has ended, and deletes nothing but empty folders that this one
	// has made for its work. The error is ErrAtWork as long as the server can still be at it, and nil
	// afterwards. Any other error, except for a lost connection or a refused login, says that no request is
	// known to be at work.
	// Ended is called for each thing that is gone, and not for those that are still there. Without things, it
	// is only about the server.
	Ask bool
}

// Erased is one thing in the trash as the list has it.
type Erased struct {
	ID    string // of its entry, unique for ever
	Name  string
	Kind  wire.EntryKind // "" if nobody knows
	Size  *int64         // of a file, if somebody knows
	MTime *time.Time     // the same
	// Holds are the folders inside of it in which other entries of the trash are, as paths from it, such as
	// "a/.filebridge-trash/<operation>". These entries go with it, except for what is behind a link, see
	// Erasing.
	Holds []string
}

// Erasing gets the news of an Erase, one call at a time.
type Erasing struct {
	// Gone is called now and then with the number of files and folders that are gone since the call
	// has begun. That is also the sign that the server still answers.
	Gone func(things int64)
	// Ended is called once for a thing. err is nil only if, after the last request, a look has found
	// nothing at its place, and a look after that has found the folder still there: without its disk,
	// everything seems to be gone. Otherwise err says why the thing is there. partly says that a part of
	// it can be gone.
	//
	// If the call was only interrupted, because ctx has ended, the connection was lost or an earlier call is
	// still at work, Ended is also called with that error for each thing that this call has certainly not
	// touched, and will not touch any more. What an earlier one has begun with is another matter.
	Ended func(name string, partly bool, err error)
	// Link is called for each symbolic link on the way to one of the Holds of a thing, before anything of
	// the thing is deleted or gets another name. path is that of the link from the thing, and "" if the
	// thing itself is one. The link goes, but what is behind it is in the trash of the folder that it leads
	// to, and stays, and so do the entries of that. After an error nothing is done with the thing, and Erase
	// ends with that error.
	Link func(name, path string) error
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
