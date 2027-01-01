package transfer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// settleEvery is how long things may be gone before somebody hears of it. A thing counts as gone only when the
// disk has it so, or a power failure could bring it back. To wait for the disk after each of many small files
// would take longer than all the rest.
const settleEvery = time.Second

// onDisk is run for this computer. The walk itself is in internal/rcl.
func (w *erasing) onDisk(ctx context.Context) error {
	trash, err := w.b.OpenTrash(w.folder, len(w.ways()))
	if err != nil {
		return errNoErase(err)
	}
	defer trash.Close()
	d := &erasingOnDisk{erasing: w, trash: trash, settled: time.Now()}
	for _, t := range w.Things {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := d.erase(ctx, t); err != nil {
			_ = d.settle(ctx)
			return err
		}
		if time.Since(d.settled) >= settleEvery {
			if err := d.settle(ctx); err != nil {
				return err
			}
		}
	}
	return d.settle(ctx)
}

type erasingOnDisk struct {
	*erasing
	trash   *rcl.TrashOnDisk
	gone    []queue.Erased // since the last settle
	settled time.Time
}

// erase deletes one thing. An error ends the call.
func (d *erasingOnDisk) erase(ctx context.Context, t queue.Erased) error {
	path, err := d.place(t)
	if err != nil {
		d.ended(t.Name, false, err)
		return nil
	}
	found, err := d.trash.Look(nameOf(path))
	switch {
	case certainlyGone(err):
		d.gone = append(d.gone, t)
		return nil
	case wire.CodeOf(err) == wire.CodeInUse: // only on Windows, for a file that goes as soon as a program closes it
		if !d.Ask {
			d.ended(t.Name, false, err)
		}
		return nil
	case err != nil, d.Ask:
		return err
	}
	if err := d.check(t, found); err != nil {
		d.ended(t.Name, false, err)
		return nil
	}
	stays, err := d.tellLinks(t, func(inside string) (bool, error) {
		return d.trash.IsLink(strings.TrimSuffix(nameOf(path)+"/"+inside, "/"))
	})
	if stays != nil {
		d.ended(t.Name, false, stays)
	}
	if err != nil || stays != nil {
		return err
	}
	partly, stays, err := d.trash.Erase(ctx, nameOf(path), func() bool { return d.begins(t.Name) }, func(things int64) { d.wentAway(ctx, things) })
	switch {
	case err != nil:
		return err
	case stays != nil:
		d.ended(t.Name, partly, stays)
	default:
		d.gone = append(d.gone, t)
	}
	return nil
}

// settle says that things are gone, once the disk has it so.
func (d *erasingOnDisk) settle(ctx context.Context) error {
	things := d.gone
	d.gone, d.settled = nil, time.Now()
	if len(things) == 0 {
		return nil
	}
	d.wentAway(ctx, 0) // the disk may need a while
	if err := d.trash.Flush(); err != nil {
		return err
	}
	ends := make([]error, len(things))
	for i, t := range things {
		path, err := d.place(t)
		if err == nil {
			_, err = d.trash.Look(nameOf(path))
		}
		switch {
		case err == nil:
			ends[i] = errOther(t.Name) // it has come after the thing was gone
		case !certainlyGone(err):
			return err
		}
	}
	// Without its disk, everything seems to be gone.
	if err := d.trash.Check(); err != nil {
		return err
	}
	for i, t := range things {
		if ends[i] == nil || !d.Ask { // a question names only what is gone
			d.ended(t.Name, ends[i] != nil, ends[i])
		}
	}
	return nil
}

// certainlyGone reports whether an error says that there is nothing.
func certainlyGone(err error) bool { return wire.CodeOf(err) == wire.CodePathNotFound }

// errNoErase is the answer where nobody has looked at how the system tells links and disks from folders.
func errNoErase(err error) error {
	if errors.Is(err, errors.ErrUnsupported) {
		return wire.Errorf(wire.CodeCannotErase, "filebridge cannot delete anything for good on this system yet")
	}
	return err
}
