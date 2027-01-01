package transfer

import (
	"context"
	"io"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Info asks for all that a server says about one thing, and reads no file for it. kind is empty if nobody knows it.
func (t *Files) Info(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error) {
	var info wire.Info
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		return b.AskAgain(ctx, func() (err error) {
			info, err = b.Info(ctx, at.Path, kind)
			return err
		})
	})
	if err != nil {
		return wire.Info{}, err // fn may still be running
	}
	return info, nil
}

// Glance is the beginning of an old version, or all of it.
type Glance struct {
	Content []byte
	Size    *int64
	Time    *time.Time
}

// GlanceAt reads an old version that the service has kept, see Saving. It asks for the first part only. If wants says so then, it asks for all of
// it, up to a number of bytes. The error is ErrTooLarge if it has more of them.
func (t *Files) GlanceAt(ctx context.Context, v Saving, first int64, wants func(Glance) (most int64)) (Glance, error) {
	var found Glance
	err := t.useSoon(ctx, v.At.Connection, func(ctx context.Context, b *rcl.Backend) error {
		read := func(most int64) (Glance, error) {
			old, err := t.openOld(ctx, b, v, most, func(bool) {})
			if err != nil {
				return Glance{}, err
			}
			content, err := io.ReadAll(io.LimitReader(alive{ctx, old}, most))
			if err == nil && old.size != nil && int64(len(content)) != min(most, *old.size) {
				err = endedEarly(min(most, *old.size)-int64(len(content)), nil)
			}
			_ = old.end(err)
			return Glance{content, old.size, old.time}, err
		}
		var err error
		if found, err = read(first); err != nil {
			return err
		}
		most := wants(found)
		switch {
		case most <= int64(len(found.Content)), found.Size != nil && *found.Size <= int64(len(found.Content)):
			return nil
		case found.Size == nil || *found.Size > most:
			return volume.ErrTooLarge
		}
		found, err = read(*found.Size)
		return err
	})
	if err != nil {
		return Glance{}, err // fn may still be running
	}
	return found, nil
}
