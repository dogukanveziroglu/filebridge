// Package spool has the files with what programs have written in volumes, until it is at the server. It knows numbers, and neither
// servers nor programs. The numbers come from the table versions, whose row is written before the file is made, so none is ever used
// again. See docs/design/volumes.md, section 11.
package spool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// ErrMissing is the error of a file if some of its content is missing, because the disk has failed while it was copied. All other parts are
// there, but nobody may take it for a whole one.
var ErrMissing = errors.New("some of the file is missing")

// The usual limits, see Config.
const (
	Most  = 10_000_000_000
	Leave = 1_000_000_000
)

// Limits says them to people, who cannot know why a disk with some room left is full for filebridge.
var Limits = fmt.Sprintf("it keeps %d GB of the disk of this computer free, and at most %d GB can wait. Make room on that disk, or send or give up what waits", Leave/1_000_000_000, Most/1_000_000_000)

// ErrFull means that the spool or its disk has no more room. Errors that are ErrFull are a FullError, which says how much is missing.
var ErrFull = errors.New("filebridge has no room for this file: " + Limits)

// FullError is ErrFull for whoever can make room.
type FullError struct {
	// Missing is how many bytes have to go before the same call can work.
	Missing int64
	// OfDisk says that the disk has refused although it should have the room, as with a limit for the user. Then Missing is all that the
	// call needs, and if it is refused once more after so much has gone, it is of no use to make more room.
	OfDisk bool
	// Disk is how much of that the disk lacks. So much can also come from somebody else who deletes something there, such as the copies that stay
	// on this computer, see Spool.Freed. It is 0 if the spool only has all that it may have: then nothing but its own files helps. Both can lack
	// something, and then the next try says what is still missing.
	Disk int64
}

func (*FullError) Error() string        { return ErrFull.Error() }
func (*FullError) Is(target error) bool { return target == ErrFull }

// Config says where a spool is and how large it can be.
type Config struct {
	Folder string
	// Database is the random name of the database whose numbers these are, see changes.Database.
	Database string
	// Most is how many bytes the spool can have, and Leave how many stay free on the disk.
	Most, Leave int64
	// IsMade says that the folder was made before. If it is missing by now, or belongs to another database, Open returns ErrNotThere and makes
	// and moves nothing: its disk can be missing, and then an empty folder is in its place.
	IsMade bool
}

// ErrNotThere means that the folder of a spool is missing, or that another one is in its place, see Config.IsMade.
var ErrNotThere = errors.New("the folder is not there, or has the files of another list")

// Spool is a folder with files. All calls can come at the same time.
type Spool interface {
	// Make makes an empty file. If there is one with this number already, something is wrong with the database: that is an error, and
	// the file stays as it is.
	Make(n int64) (File, error)
	// Copy makes a file with the content, the size and the time that another one has at this moment. Where the disk can share it, that
	// needs no room. After an error, also that of ctx, nothing is left of the new file.
	//
	// It does not wait for the content of a large file: that comes behind whoever uses the copy. It looks as if all of it was there, only
	// Sync takes as long as the rest needs. If something goes wrong with that, the copy is broken as after a write that has failed.
	Copy(ctx context.Context, n, from int64) (File, error)
	// Bring makes a file with the content, the size and the time of a file of another spool, which nobody may change meanwhile. The two can be on
	// two disks, and nothing that happens to the one changes the other afterwards. It returns when all of the content is there, and only Sync says
	// that it is on the disk. After an error, also that of ctx, nothing is left of the new file.
	Bring(ctx context.Context, n int64, from File) (File, error)
	// Open returns a file that is there. All who have opened one number share it. The error is fs.ErrNotExist if it is gone.
	Open(n int64) (File, error)
	// Delete takes a file away. It is no error if it is gone. Whoever has it open goes on, as on every disk.
	Delete(n int64) error
	// Room is how much the spool can still take. It asks the disk at most once a second.
	Room() int64
	// Frees is how much more room there is after Delete. It is 0 if the file is not there, or as long as somebody has it open.
	Frees(n int64) int64
	// Freed tells the spool that somebody else has deleted so much on the same disk. Otherwise it would hear of that only when it asks the disk
	// again, and some disks say so only much later.
	Freed(room int64)
	// Tidy is for the start, when nobody has a file open. It deletes those that have no row. If a number is above last, the database is
	// older than the spool, and nobody can say what has no row for a good reason: then all of these go to a folder in the spool, which is
	// aside then, and nothing is deleted.
	Tidy(rows []int64, last int64) (aside string, err error)
}

// File is a file of a spool. Several calls can come at the same time, and none sees half of another one.
type File interface {
	io.ReaderAt
	// WriteAt, Append and Truncate return ErrFull if there is no room. The file is as long as before then, and whoever has made room can do
	// the same once more. Otherwise, and after every other error, nobody knows what the file has: whoever writes says that the version is
	// incomplete, and never that it is whole.
	WriteAt(p []byte, off int64) (int, error)
	// Append writes at the end and says where that was.
	Append(p []byte) (off int64, err error)
	Truncate(size int64) error
	Size() int64
	// Time is the one that the copy at the server will have: that of the last write, or what SetTime has said after it.
	Time() time.Time
	SetTime(at time.Time) error // an error takes nothing away
	// Sync returns when the content, the size, the time and the name of the file are on the disk. That can take long, and nobody else has
	// to wait for it. After it has failed once, it always fails: the system says it only once, and a second try would look like a success.
	Sync() error
	// Close has to be called once for each Make, Copy and Open.
	Close() error
}

// Open returns the spool in a folder, and makes that if it is missing. If the files there belong to another database, they go to a folder in
// it, which is aside then, and none is deleted.
func Open(cfg Config) (s Spool, aside string, err error) {
	f, aside, err := open(cfg, system{})
	if err != nil {
		return nil, aside, err // and no spool at all, not even one that is nil
	}
	return f, aside, nil
}
