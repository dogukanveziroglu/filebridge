package transfer

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/fs"
)

// timelessFor is how long nobody asks a server again to set the time of a file that has said yes and done nothing, or that does not know the request. If it
// has only refused it for one file, that counts for the folder of that: it can be one that somebody has shared only to read.
const timelessFor = 10 * time.Minute

// timeless is such a server. A connection that was changed can lead to another one.
type timeless struct {
	fs    fs.Fs
	until time.Time
}

// SetsTimes implements queue.Files.
func (t *Files) SetsTimes(ctx context.Context, at wire.Location) error {
	return t.runtime.UseSoon(ctx, at.Connection, func(_ context.Context, b *rcl.Backend) error { return t.setsTimes(at, b) })
}

// everywhere is the path for a whole connection in timeless. No folder has it.
const everywhere = "/"

func (t *Files) setsTimes(at wire.Location, b *rcl.Backend) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !b.SetsTimes() {
		return errors.ErrUnsupported
	}
	for _, path := range []string{everywhere, folderOf(at.Path)} {
		if last := t.timeless[wire.Location{Connection: at.Connection, Path: path}]; last.fs == b.Fs && time.Now().Before(last.until) {
			return errors.ErrUnsupported
		}
	}
	return nil
}

// SetTime implements queue.Files.
func (t *Files) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	type looks struct{ before, now wire.Entry }
	said := make(chan looks, 1) // the work can go on without this call
	err = t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		if err := t.setsTimes(at, b); err != nil {
			return err
		}
		before, now, err := setTime(ctx, b, at.Path, seen, to)
		if errors.Is(err, errors.ErrUnsupported) && !errors.Is(err, rcl.ErrTime) {
			where := wire.Location{Connection: at.Connection, Path: everywhere}
			if errors.Is(err, rcl.ErrRefused) {
				where.Path = folderOf(at.Path)
			}
			t.mu.Lock()
			maps.DeleteFunc(t.timeless, func(_ wire.Location, is timeless) bool { return time.Now().After(is.until) })
			t.timeless[where] = timeless{b.Fs, time.Now().Add(timelessFor)}
			t.mu.Unlock()
		}
		if err == nil {
			said <- looks{before, now}
		}
		return err
	})
	if err != nil {
		return wire.Entry{}, wire.Entry{}, err
	}
	is := <-said
	return is.before, is.now, nil
}

// isInSteps reports whether a disk of Windows has just the time that was set: NTFS counts in steps of 100 nanoseconds.
func isInSteps(set, kept time.Time) bool {
	return names.HasDrives && kept.Equal(set.Truncate(100*time.Nanosecond))
}

func setTime(ctx context.Context, b *rcl.Backend, path string, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	look := func() (is wire.Entry, err error) {
		if is, err = b.Look(ctx, path); err == nil && is.Kind == wire.File && is.MTime == nil {
			is.MTime, err = b.TimeOnFTP(ctx, path)
		}
		rcl.Progress(ctx)
		return is, err
	}
	for range 2 {
		if before, err = look(); err != nil {
			return before, now, err
		}
		_, isOnDisk := b.Fs.(*local.Fs)
		hasSize := seen.Size == nil || before.Size == nil || *seen.Size == *before.Size
		// A request whose answer was lost can have done it, or do it right now. Then the second look finds that. If the disk has set its first or its last time
		// in place of this one, it does so once more. Whether it has, or whether the file had that before, nobody can see.
		hasIt := before.MTime != nil && (before.MTime.Equal(to) || !isOnDisk && changes.IsExactly(to, *before.MTime) || isOnDisk && isInSteps(to, *before.MTime))
		isAtEnd := before.MTime != nil && changes.IsEnd(to, *before.MTime)
		switch {
		case before.Kind == wire.Link:
			return before, now, b.ErrLinkTime(path)
		case before.Kind != wire.File || !hasSize || !hasIt && !isAtEnd && !isSeen(b, before, seen):
			return before, now, errIsAnother
		case hasIt:
			return before, before, nil
		}
		if err = b.SetTime(ctx, path, before, to); !errors.Is(err, rcl.ErrOther) {
			break
		}
		err, seen = errIsAnother, before // whose time is exact, and not only that of a list
	}
	if err != nil {
		return before, now, err
	}
	now, err = look()
	switch {
	case err != nil:
		return before, now, err
	case now.Kind != wire.File || now.Size != nil && before.Size != nil && *now.Size != *before.Size:
		return before, now, errIsAnother
	case now.MTime != nil && changes.IsKeptAs(to, *now.MTime):
		return before, now, nil
	case now.MTime == nil || before.MTime != nil && now.MTime.Equal(*before.MTime):
		return before, now, errors.ErrUnsupported // it has said yes, and has done nothing
	}
	return before, now, errIsAnother // somebody has saved it since
}
