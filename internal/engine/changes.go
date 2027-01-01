package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file joins what programs have written in volumes to the rest of the engine. See docs/design/volumes.md, section 11.

// unsent is what was not sent yet, for the API.
type unsent struct {
	*volume.Unsent
	core *realCore
}

var _ api.Changes = unsent{}

// Changes returns what was not sent yet, for the API.
func (c *realCore) Changes() api.Changes { return unsent{c.volumes.Unsent(), c} }

// Retry implements api.Changes. It asks no server, unless another part of a connection has rules for names that nobody knows yet.
func (u unsent) Retry(ctx context.Context, id string, how wire.RetryChange) (wire.Change, error) {
	refuse := func(format string, args ...any) (wire.Change, error) {
		return wire.Change{}, wire.Errorf(wire.CodeBadRequest, format, args...).WithField("path")
	}
	switch {
	case how.Path != "" && strings.Contains("/"+how.Path+"/", "//"):
		return refuse("the path must not contain empty names, or begin or end with /")
	case isReserved(how.Path):
		return refuse("%s", reservedText(how.Path))
	}
	if err := checkPath("path", how.Path); err != nil {
		return wire.Change{}, err
	}
	change, err := u.Get(ctx, id)
	if err != nil {
		return wire.Change{}, err
	}
	// What was deleted can be put back longer than its connection exists.
	if u.core.files.own.store.State() == store.Ready {
		if _, err := u.core.Get(change.Connection); wire.CodeOf(err) == wire.CodeNotFound {
			return wire.Change{}, wire.Errorf(wire.CodeBadRequest, "the connection to which %q belongs was deleted; save a copy on this computer instead", change.Path)
		}
	}
	at := wire.Location{Connection: change.Connection, Path: cmp.Or(how.Path, change.Path)}
	if err := u.core.files.past("path", at, wire.File); err != nil {
		return wire.Change{}, err // the step that sends it would only say so later
	}
	// And here it would say that the content of the file is gone, or wait for a folder that nobody can make: no part has the first name.
	switch p, err := u.core.files.Below(ctx, at, wire.File); {
	case err != nil && wire.CodeOf(err) == wire.CodePathNotFound:
		return refuse("%s", besideText)
	case err == nil && isFixed(p):
		return refuse(fixedText, at.Path)
	}
	return u.Unsent.Retry(ctx, id, how)
}

// Save implements api.Changes.
func (u unsent) Save(ctx context.Context, id string, folder wire.Location) (wire.Entry, error) {
	folder, err := u.core.mayKeepIn(ctx, folder)
	if err != nil {
		return wire.Entry{}, err
	}
	content, change, err := u.Read(ctx, id)
	if err != nil {
		return wire.Entry{}, err
	}
	defer content.Close()
	if change.IsPrivate {
		content = privateFile{content}
	}
	to := wire.Location{Connection: folder.Connection, Path: below(folder.Path, change.Path[strings.LastIndex(change.Path, "/")+1:])}
	return u.core.files.own.save(ctx, content, folder, to)
}

// mayKeepIn refuses a folder into which nobody can save what a program has written and the server does not have.
func (c *realCore) mayKeepIn(ctx context.Context, folder wire.Location) (wire.Location, error) {
	if err := checkPath("path", folder.Path); err != nil {
		return folder, err
	}
	// The copy goes to the disk as it is, so not through a connection that is built on another one.
	if p, err := c.files.Below(ctx, folder, wire.Folder); err != nil || p.Location != folder || !c.files.IsLocal(folder) {
		return folder, wire.Errorf(wire.CodeBadRequest, "choose a folder of this computer for the copy").WithField("connection")
	}
	if err := c.files.readOnly(folder); err != nil {
		return folder, wire.AboutField(err, "path")
	}
	if err := c.files.past("path", folder, wire.Folder); err != nil {
		return folder, err
	}
	found, err := c.findSoon(ctx, folder.Connection, folder.Path)
	if _, ok := found[folder.Path]; ok || isInVolume(err) {
		return folder, wire.Errorf(wire.CodeBadRequest, "this folder shows the files of a server; choose another one, so that the copy is safe on this computer").WithField("path")
	}
	return folder, err
}

func below(folder, name string) string { return strings.TrimPrefix(folder+"/"+name, "/") }

// save writes a file of the spool to a disk of this computer, and describes the copy, which has got a name that was free. It has a temporary
// one until it is whole, and nothing that is there is replaced. After an error nothing of it stays, or whoever tries again gets one copy
// after the other.
func (o *ownFiles) save(ctx context.Context, content spool.File, folder, to wire.Location) (made wire.Entry, err error) {
	err = o.onDisk(ctx, to.Connection, []string{folder.Path, to.Path}, func(_ context.Context, now *places, names []string) error {
		if err := now.mayUse(names[0]); err != nil {
			return err
		}
		return now.mayUse(names[1])
	})
	if refused, ok := errors.AsType[*wire.Error](err); ok && refused.Code == wire.CodeBadRequest {
		return made, refused.WithField("path")
	} else if err != nil {
		return made, err
	}
	drive, err := o.runtime.OnDrive(folder)
	if err != nil {
		return made, err
	}
	folder = drive.Location
	saved := make(chan wire.Entry, 1) // after an error of Use, the function can still be running
	err = o.runtime.Use(ctx, []string{folder.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		where, err := b[0].OnDisk(folder.Path)
		if err != nil {
			return err
		}
		partial := ".fb-" + strings.ToLower(rand.Text()) + ".partial"
		onDisk := filepath.Join(where, partial)
		size, at, err := write(ctx, onDisk, content)
		if err == nil {
			err = o.flush(b[0], below(folder.Path, partial))
		}
		var ours fs.FileInfo
		if err == nil {
			ours, err = os.Lstat(onDisk)
		}
		if err != nil {
			_ = os.Remove(onDisk)
			return inFolder(err, where)
		}
		name := to.Path[strings.LastIndex(to.Path, "/")+1:]
		free := name
		for number := 2; ; number++ {
			path := below(folder.Path, free)
			err := b[0].RenameOnDisk(below(folder.Path, partial), path)
			if err == nil {
				// Somebody can give the file up as soon as they have the copy. In some folders one can write and not look, and then the file has
				// to do.
				if err = o.flush(b[0], folder.Path); errors.Is(err, fs.ErrPermission) {
					err = o.flush(b[0], path)
				}
				if err != nil {
					if there, nameErr := b[0].OnDisk(path); nameErr == nil {
						if now, lookErr := os.Lstat(there); lookErr == nil && os.SameFile(ours, now) {
							_ = os.Remove(there)
						}
					}
					return inFolder(err, where)
				}
				at = at.UTC()
				saved <- wire.Entry{Name: free, Path: path, Kind: wire.File, Size: &size, MTime: &at}
				return nil
			}
			if !errors.Is(err, fs.ErrExist) || ctx.Err() != nil {
				_ = os.Remove(onDisk)
				return inFolder(err, where)
			}
			free = queue.Numbered(name, true, number)
		}
	})
	if err != nil {
		return made, err
	}
	return drive.Entry(<-saved), nil
}

// inFolder says for people why nothing could be saved in a folder.
func inFolder(err error, folder string) error {
	switch {
	case errors.Is(err, spool.ErrMissing): // also if the reason was a full disk: to make room does not bring it back
		return wire.Errorf(wire.CodeBadRequest, "some of this file is missing, because the disk of this computer has failed while a program was writing it, so there is no whole copy of it; save it once more in the program")
	case errors.Is(err, fs.ErrNotExist):
		return wire.Errorf(wire.CodePathNotFound, "there is no folder %q", folder).WithField("path")
	case errors.Is(err, syscall.ENOTDIR):
		return wire.Errorf(wire.CodeNotAFolder, "%q is not a folder", folder).WithField("path")
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return wire.Errorf(wire.CodeBadRequest, "the disk with %q has not enough room for the copy", folder).WithField("path")
	case errors.Is(err, fs.ErrPermission):
		return wire.Errorf(wire.CodeBadRequest, "you may not write in %q", folder).WithField("path")
	}
	return err
}

// privateFile is a file of the spool that not everybody may read, so a copy of it is only for the user.
type privateFile struct{ spool.File }

// write makes a new file with the content and the time of one of the spool, and returns the size and the time that the new one has: a program
// can go on writing to the other one.
func write(ctx context.Context, name string, content spool.File) (size int64, at time.Time, err error) {
	mode := fs.FileMode(0o666)
	if _, isPrivate := content.(privateFile); isPrivate {
		mode = 0o600
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return 0, at, err
	}
	defer func() {
		err = errors.Join(err, f.Close())
		if err == nil {
			at = content.Time()
			err = os.Chtimes(name, time.Time{}, at)
		}
	}()
	const part = 1 << 20
	size = content.Size()
	from := io.NewSectionReader(content, 0, size)
	for {
		if ctx.Err() != nil {
			return 0, at, ctx.Err()
		}
		_, err := io.CopyN(f, from, part)
		rcl.Progress(ctx)
		if err == io.EOF {
			return size, at, nil
		}
		if err != nil {
			return 0, at, err
		}
	}
}
