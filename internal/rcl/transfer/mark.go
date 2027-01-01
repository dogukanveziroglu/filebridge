package transfer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/object"
)

// markText is for a user who opens the file. It is not empty because some services refuse that.
const markText = "filebridge copies into this folder and knows it again by this file. It deletes the file at the end.\n"

var markSum = fmt.Sprintf("%x", sha256.Sum256([]byte(markText)))

// markTime is the time that a marker gets. What a target makes of it tells whether it keeps the times of
// files, and how exactly: some keep only even seconds, or no fractions. It is long ago, because some FTP servers
// show only the day of an old file, and nothing else can have it by chance.
var markTime = time.Date(2001, 2, 3, 4, 5, 7, 123456789, time.UTC)

// Mark implements queue.Files.
func (t *Files) Mark(ctx context.Context, u queue.Upload) error {
	return t.runtime.Use(ctx, []string{u.Target.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		return t.alone(ctx, b[0], u, func(u queue.Upload, i *item) error {
			to, name := b[0], partial(u)
			if ctx.Err() != nil {
				return context.Cause(ctx) // Discard may have been here already
			}
			if to.IsDirect() {
				return errors.ErrUnsupported
			}
			// Otherwise rclone would make it, also on the disk below one that is not mounted.
			if err := to.CheckFolder(ctx, folderOf(name)); err != nil {
				return err
			}
			// If this is not the first try, others have seen the name and can have given it to something else, and most targets cannot be
			// asked to write only into a new file. So nothing is written over what has the name.
			write := func() error {
				last, err := holder(ctx, to, name)
				isThere := false
				if err == nil && last != nil {
					isThere, err = keepMarker(ctx, to, last)
				}
				if err == nil && !isThere {
					_, err = newFiles(ctx, to, "", 0, i, &source{}).Put(ctx, strings.NewReader(markText), newMarker(name))
				}
				return err
			}
			err := write()
			if errors.Is(err, queue.ErrExists) { // since the look: the request of an earlier try whose answer was lost can come at any moment
				err = write()
			}
			if err != nil {
				return err
			}
			// Without it after a power failure, the queue would take the disk for another one.
			return errors.Join(to.Flush(name), to.Flush(folderOf(name)))
		})
	})
}

// keepMarker reports whether what an earlier try has left is a whole marker by now. Anything else is gone then.
func keepMarker(ctx context.Context, to *rcl.Backend, last fs.Object) (bool, error) {
	isRight := false
	if last.Size() == int64(len(markText)) { // otherwise it is not read, because it can be large
		got, err := readBack(ctx, to, last, nil)
		isRight = err == nil && got.sums[proof] == markSum
	}
	if shown := last.ModTime(ctx); isRight && stepOf(&shown) > 0 {
		return true, nil
	}
	hasGone := func(err error) bool { return errors.Is(err, os.ErrNotExist) || errors.Is(err, fs.ErrorObjectNotFound) }
	err := remove(ctx, to, last)
	if err == nil || hasGone(err) {
		return false, nil
	}
	if !to.HasAnswered(err) {
		return false, err
	}
	// The server lets nobody delete it.
	finishErr := finishMarker(ctx, to, last)
	switch {
	case finishErr == nil:
		return true, nil
	case hasGone(finishErr): // somebody else has deleted it meanwhile
		return false, nil
	case isRight && to.HasAnswered(finishErr) && !errors.Is(finishErr, rcl.ErrOther):
		return true, nil
	}
	return false, err
}

// finishMarker writes a marker to its end, and gives it its time. If it is anything else than the beginning of one, it stays.
func finishMarker(ctx context.Context, to *rcl.Backend, last fs.Object) error {
	switch to.Fs.(type) {
	case *local.Fs, *sftp.Fs:
		return to.GoOn(ctx, last.Remote(), markText, markTime)
	}
	in, err := rcl.OpenBack(ctx, last)
	if err != nil {
		return err
	}
	found, err := io.ReadAll(io.LimitReader(in, int64(len(markText))+1))
	if err := errors.Join(err, in.Close()); err != nil {
		return err
	}
	if !strings.HasPrefix(markText, string(found)) {
		return errNotSame(last.Remote())
	}
	_, err = evenly(to.Fs, false).Put(ctx, strings.NewReader(markText), newMarker(last.Remote()))
	return err
}

func newMarker(name string) fs.ObjectInfo {
	return object.NewStaticObjectInfo(name, markTime, int64(len(markText)), true, nil, nil)
}

// TimeStep implements queue.Files.
func (t *Files) TimeStep(ctx context.Context, marker queue.Upload) (time.Duration, error) {
	at := marker.Target
	at.Path = partial(marker)
	var entry wire.Entry
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		entry, err = b.Look(ctx, at.Path) // and not Look: an update compares the times in the lists, and an FTP server can have one only there
		return err
	})
	if err != nil {
		return 0, err // fn may still be running
	}
	return stepOf(entry.MTime), nil
}

// timeSteps are how exactly targets keep times: FAT, SFTP, exFAT, some services and disks, Windows, and the
// disks of Unix.
var timeSteps = []time.Duration{
	2 * time.Second, time.Second, 10 * time.Millisecond, time.Millisecond, time.Microsecond, 100 * time.Nanosecond, time.Nanosecond,
}

// stepOf returns the step of a target that shows this time for a marker, or 0 if it has not kept markTime.
// The largest one that fits counts, because some targets round up.
func stepOf(shown *time.Time) time.Duration {
	if shown == nil {
		return 0
	}
	for _, step := range timeSteps {
		if shown.Sub(markTime).Abs() < step && shown.UnixNano()%int64(step) == 0 {
			return step
		}
	}
	return 0
}
