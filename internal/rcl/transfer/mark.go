package transfer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/object"
)

// markText is for a user who opens the file. It is not empty because some services refuse that.
const markText = "filebridge copies into this folder and knows it again by this file. It deletes the file at the end.\n"

// markTime is the time that a marker gets. What a target makes of it tells whether it keeps the times of
// files, and how exactly: some keep only even seconds, or no fractions. It is long ago, because some FTP servers
// show only the day of an old file, and nothing else can have it by chance.
var markTime = time.Date(2001, 2, 3, 4, 5, 7, 123456789, time.UTC)

// Mark implements queue.Files.
func (t *Files) Mark(ctx context.Context, u queue.Upload) error {
	return t.runtime.Use(ctx, []string{u.Target.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		return t.alone(ctx, b[0], u, func(u queue.Upload, _ *item) error {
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
			info := object.NewStaticObjectInfo(name, markTime, int64(len(markText)), true, nil, nil)
			if _, err := toFTP(to.Fs).Put(ctx, strings.NewReader(markText), info); err != nil {
				return err
			}
			// Without it after a power failure, the queue would take the disk for another one.
			return errors.Join(to.Flush(name), to.Flush(folderOf(name)))
		})
	})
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
