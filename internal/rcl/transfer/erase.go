package transfer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
)

// This file deletes for good what is in the trash. Nobody can undo that, and rclone's own ways to delete
// a folder go through links and into mounted disks. What is the same for every connection is here. How to
// tell a link or a disk from a folder is different for each kind of server, and has a file of its own.

// Erase implements queue.Files.
func (t *Files) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) (err error) {
	w := &erasing{Erase: e, files: t, on: on, said: time.Now(), begun: map[string]bool{}}
	defer func() { w.stop(ctx, err) }()
	var waits atomic.Bool
	err = t.useSoon(ctx, e.Folder.Connection, func(ctx context.Context, b *rcl.Backend) error {
		path, err := b.Path(e.Folder.Path)
		if err != nil {
			return err
		}
		if !isFolderOf(path, e.Operation) {
			return wire.Errorf(wire.CodeChanged, "%q is not the folder in the trash that belongs to these things", b.Shown(path))
		}
		waits.Store(true)
		leave, err := t.reserve(ctx, e.Folder.Connection, path)
		if err != nil {
			return err
		}
		waits.Store(false)
		defer leave()
		w.b, w.folder = b, path
		defer w.say()
		return w.run(ctx)
	})
	if waits.Load() && wire.CodeOf(err) == wire.CodeRemoteTimeout {
		return errAtWork
	}
	return err
}

// isFolderOf reports whether a path is that of the folder which TrashFolder has made for an operation. The
// name has the time and the random id of the transfer, so another disk or account does not have it.
func isFolderOf(path, operation string) bool {
	name := nameOf(path)
	if operation == "" || !itemID.MatchString(operation) {
		return false
	}
	if name == operation {
		return queue.IsTrash(nameOf(folderOf(path)))
	}
	trash, isOwn := strings.CutSuffix(name, "-"+operation)
	return isOwn && (trash == queue.TrashName || trash == queue.VisibleTrashName)
}

// erasing is one call of Erase.
type erasing struct {
	queue.Erase
	files  *Files
	b      *rcl.Backend
	folder string // as the connection writes it

	mu     sync.Mutex
	on     queue.Erasing
	gone   int64
	told   int64            // of gone
	isLate bool             // say comes soon
	said   time.Time        // when
	isOver bool             // for the caller; a server can still answer
	begun  map[string]bool  // the things that something can have happened to, or that have ended
	hidden map[string]error // see hides
}

func (w *erasing) run(ctx context.Context) error {
	switch w.b.Fs.(type) {
	case *local.Fs:
		return w.onDisk(ctx)
	case *sftp.Fs:
		return w.onSFTP(ctx)
	case *smb.Fs:
		return w.onSMB(ctx)
	case *webdav.Fs:
		return w.onWebDAV(ctx)
	case *ftp.Fs:
		return w.onFTP(ctx)
	}
	err := w.inStore(ctx, func(path string) (versioned, string, error) { return w.files.bucketOf(ctx, w.b, path) })
	if errors.Is(err, errors.ErrUnsupported) {
		return wire.Errorf(wire.CodeCannotErase, "filebridge cannot delete anything for good over this connection yet")
	}
	return err
}

// begins has to be asked right before the first request that changes a thing. If it is false, the call has ended for
// the caller, who knows that nothing has happened to this thing. Then nothing may happen to it any more.
func (w *erasing) begins(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.isOver {
		w.begun[name] = true
	}
	return !w.isOver
}

// rests takes begins back: the server has refused what it was asked for, so the thing is as it was.
func (w *erasing) rests(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.isOver {
		delete(w.begun, name)
	}
}

// hides notes that a thing is hidden and not gone, unless the last request of the call changes that. No later call could find that
// out. So if somebody ends this one before the answer, the thing ends with err. nil takes that back.
func (w *erasing) hides(name string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err == nil {
		delete(w.hidden, name)
		return
	}
	if w.hidden == nil {
		w.hidden = map[string]error{}
	}
	w.hidden[name] = w.files.runtime.Clean(err)
}

// stop ends the reports. If the call was only interrupted, what it has not begun with ends with the same error.
func (w *erasing) stop(ctx context.Context, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.isOver = true
	for name, why := range w.hidden {
		w.on.Ended(name, true, why)
	}
	if err == nil || w.Ask {
		return
	}
	if code := wire.CodeOf(err); ctx.Err() == nil && code != wire.CodeRemoteUnreachable && code != wire.CodeRemoteTimeout {
		return
	}
	for _, t := range w.Things {
		if !w.begun[t.Name] {
			w.on.Ended(t.Name, false, err)
		}
	}
}

// ways returns the folders on the way to that of the operation that belong to the trash, one or two, from the
// outer one to the folder itself. None of them may be a link.
func (w *erasing) ways() []string {
	if nameOf(w.folder) == w.Operation {
		return []string{folderOf(w.folder), w.folder}
	}
	return []string{w.folder}
}

// place returns the path of a thing as the connection writes it. The things are all directly in the folder.
func (w *erasing) place(t queue.Erased) (string, error) {
	path, err := w.b.Path(below(w.folder, t.Name))
	if err == nil && folderOf(path) != w.folder {
		err = wire.Errorf(wire.CodeInternal, "%q cannot be the name of something in the trash", t.Name)
	}
	return path, err
}

// tellEvery is the time between two reports of how much is gone.
const tellEvery = 200 * time.Millisecond

// wentAway counts files and folders that are gone now. Every answer of the server also starts the time limit of
// the call again, with things as 0 if nothing is gone. A large file can keep the disk of a server busy for a
// while, so the limit is that of a rename.
func (w *erasing) wentAway(ctx context.Context, things int64) {
	rcl.Progress(ctx)
	rcl.Patience(ctx, moveLimit)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.gone += things
	switch since := time.Since(w.said); {
	case since >= tellEvery:
		w.tell()
	case w.gone > w.told && !w.isLate: // the server can be busy with something large now, and nothing else would say it
		w.isLate = true
		time.AfterFunc(tellEvery-since, w.say)
	}
}

// say reports what wentAway has not reported yet.
func (w *erasing) say() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isLate = false; w.told != w.gone {
		w.tell()
	}
}

// tell needs the lock.
func (w *erasing) tell() {
	if w.said = time.Now(); !w.isOver {
		w.told = w.gone
		w.on.Gone(w.gone)
	}
}

// ended says what has become of a thing, see queue.Erasing.
func (w *erasing) ended(name string, partly bool, err error) {
	if err != nil {
		err = w.files.runtime.Clean(err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.isOver {
		w.begun[name] = true
		delete(w.hidden, name)
		w.on.Ended(name, partly, err)
	}
}

// link says that a link is on the way to other entries of the trash. path is that from the thing.
func (w *erasing) link(name, path string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isOver {
		return context.Canceled
	}
	return w.on.Link(name, path)
}

// tellLinks says which links are on the way from a thing to the other entries inside of it, before anything of
// the thing is changed. isLink is asked about one path from the thing after the other, beginning with "" for the
// thing itself, and only about what is in a real folder. If it does not know, stays is the reason, and the thing has
// to stay: the entries would go off the list with it, although they can be somewhere else. err ends the call.
func (w *erasing) tellLinks(t queue.Erased, isLink func(path string) (bool, error)) (stays, err error) {
	known := map[string]bool{}
	for _, holds := range t.Holds {
		path := ""
		for _, name := range append([]string{""}, strings.Split(holds, "/")...) {
			path = strings.TrimPrefix(path+"/"+name, "/")
			isOne, isKnown := known[path]
			if !isKnown {
				if isOne, stays = isLink(path); stays != nil {
					return stays, nil
				}
				if known[path] = isOne; isOne {
					if err := w.link(t.Name, path); err != nil {
						return nil, err
					}
				}
			}
			if isOne {
				break
			}
		}
	}
	return nil, nil
}

// check returns an error if something is not the thing that the list has at its place. Kind is Link only
// if the thing itself is one, and then most listings have shown what it leads to.
func (w *erasing) check(t queue.Erased, found wire.Entry) error {
	saysLess := isFTP(w.b) // than the row has, if the server has no command for the time, see askTimes
	switch {
	case found.Kind == wire.Link && !w.b.ListsLinks():
		return nil
	case t.Kind != "" && t.Kind != found.Kind:
	case found.Kind != wire.File:
		return nil
	case !saysLess && (t.Size != nil && found.Size == nil || t.MTime != nil && found.MTime == nil): // 1970 counts as no time
	case isOther(t.Size, t.MTime, found):
	default:
		return nil
	}
	return errOther(t.Name)
}

// isOther reports whether a file in the trash is not the one that has got there, or has other content since. The time is that of the
// server after the rename.
func isOther(size *int64, mtime *time.Time, now wire.Entry) bool {
	return size != nil && now.Size != nil && *size != *now.Size || mtime != nil && now.MTime != nil && mtime.Sub(*now.MTime).Abs() >= time.Second
}

// afterAChange is wire.Errorf for something that somebody can change, and then another try works.
func afterAChange(code wire.Code, format string, args ...any) error {
	return wire.Errorf(code, "%w", queue.AfterAChange{Err: fmt.Errorf(format, args...)})
}

// errOther is for something that is at the place of a thing and is not the thing.
func errOther(name string) error {
	return wire.Errorf(wire.CodeChanged, "something else is at the place of %q in the trash; put it back and delete it again, or take it off the list", name)
}

// each calls fn for all of them, with at most n at a time.
func each[T any](all []T, n int, fn func(T)) {
	sideBySide(len(all), n, func(i int) { fn(all[i]) })
}

// sideBySide calls fn for the numbers below count, with at most n at a time.
func sideBySide(count, n int, fn func(i int)) {
	var workers sync.WaitGroup
	var next atomic.Int64
	for range min(n, count) {
		workers.Go(func() {
			for i := next.Add(1) - 1; i < int64(count); i = next.Add(1) - 1 {
				fn(int(i))
			}
		})
	}
	workers.Wait()
}
