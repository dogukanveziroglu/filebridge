// Package transfer copies files between open backends and proves each copy, and gives things another
// place in their connection. It implements queue.Files. See docs/design/engine.md, section 8.
//
// It never replaces a file at the target and never deletes one at the source. All it ever deletes is
// what its own uploads have written, empty folders that it has made for the trash, and with Erase what is in
// the trash.
package transfer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Files implements queue.Files on the backends of a runtime.
type Files struct {
	runtime *rcl.Runtime

	started time.Time

	mu    sync.Mutex
	items map[string]*item // the uploads and moves that calls work on, and those that isNeeded
}

var _ queue.Files = (*Files)(nil)

// New returns the files of all connections of r.
func New(r *rcl.Runtime) *Files {
	return &Files{runtime: r, started: time.Now(), items: make(map[string]*item)}
}

// item is what this process knows about an upload or a move. For a name (see reserve) it only lets one
// call wait for another.
type item struct {
	turn  chan struct{} // has room for the one call that may work on the upload
	calls int           // those that work or wait; guarded by Files.mu
	// wrote is the path and the stamp of the file that the upload has put under its final
	// name, from then until the upload has succeeded or the file is gone.
	wrote string
	// sure says that no file of somebody else can have the same stamp.
	sure bool
	// suspect says that the file under the final name can be broken, an old version or the last
	// copy. If it is not deleted, somebody has to know.
	suspect bool
	// proven is when the file under the temporary name was last read back.
	proven time.Time
	// unused says that the upload has failed before it wrote anything, so that Discard has nothing
	// to look for. A server cannot always say so.
	unused bool
	// unanswered is when the last request was sent if it has ended without an answer, on a server that may go
	// on with it. isSlow says that it is probably doing that. See renaming.stillAtWork.
	unanswered time.Time
	isSlow     bool
	// lost is for a folder in the trash: when requests to delete files in it have ended without an answer, by the names
	// of the files. See davErasing.
	lost map[string]time.Time
}

// forget is called when nothing is left to do about the file under the final name.
func (i *item) forget() { i.wrote, i.sure, i.suspect = "", false, false }

// isNeeded reports whether a later call has to know what this one has learned.
func (i *item) isNeeded() bool {
	return i.wrote != "" || i.suspect || !i.proven.IsZero() || i.unused || time.Since(i.unanswered) < goesOnFor ||
		i.mayDelete()
}

// mayDelete reports whether the server can still be at work on a request of this engine to delete one of these files,
// or any at all if there is no name. Only the time ends that: the answer to a second request for the same file says
// nothing about the first one, which can still wait behind a gateway.
func (i *item) mayDelete(names ...string) bool {
	for name, since := range i.lost {
		if time.Since(since) < goesOnFor && (len(names) == 0 || slices.Contains(names, name)) {
			return true
		}
	}
	return false
}

// take waits until no other call works on the upload. A call that has ended for its caller
// can still wait for a frozen server, and write at a time when nobody expects it any more.
func (t *Files) take(ctx context.Context, id string) (*item, func(), error) {
	t.mu.Lock()
	i := t.items[id]
	if i == nil {
		i = &item{turn: make(chan struct{}, 1)}
		t.items[id] = i
	}
	i.calls++
	t.mu.Unlock()
	leave := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		i.calls--
		// Nobody else can hold i now, so this needs no turn.
		if i.calls == 0 && !i.isNeeded() {
			delete(t.items, id)
		}
	}
	select {
	case i.turn <- struct{}{}:
		return i, func() { <-i.turn; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, nil, context.Cause(ctx)
	}
}

// isBusy reports whether a call works on an upload or a move now.
func (t *Files) isBusy(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := t.items[id]
	return i != nil && len(i.turn) > 0
}

// reserve waits until no other call gives something a name. All of them look first whether the name is
// free, but most servers replace what has got it since then.
func (t *Files) reserve(ctx context.Context, connection, path string) (leave func(), err error) {
	_, leave, err = t.take(ctx, idOfName(connection, path))
	return leave, err
}

// idOfName is for Files.items. No item has such an id.
func idOfName(connection, path string) string { return connection + "\x00" + folded(path) }

// reserved returns what is known about a name that the caller has reserved.
func (t *Files) reserved(connection, path string) *item {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.items[idOfName(connection, path)]
}

// folded returns the same text for all names that a disk can take for one, because they differ only in
// case or in the form of their characters.
func folded(name string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(name)))
}

func isAlike(a, b string) bool { return folded(a) == folded(b) }

// Stat implements queue.Files.
func (t *Files) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return t.runtime.Stat(ctx, at.Connection, at.Path)
}

// List implements queue.Files.
func (t *Files) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	return t.runtime.List(rcl.Unhurried(ctx), at.Connection, at.Path)
}

// Names implements queue.Files.
func (t *Files) Names(ctx context.Context, connection string) (queue.Names, error) {
	var names queue.Names
	err := t.runtime.Use(ctx, []string{connection}, func(_ context.Context, b []*rcl.Backend) error {
		// See holder for FTP.
		names = queue.Names{
			IgnoreCase:     b[0].Fs.Features().CaseInsensitive || isFTP(b[0]),
			VirtualFolders: hasVirtualFolders(b[0]),
			HidesLinks:     isFTP(b[0]) || b[0].Any(isWebDAV),
			Slash:          b[0].Slash(),
		}
		return nil
	})
	if err != nil {
		return queue.Names{}, err
	}
	return names, nil
}

// MakeFolder implements queue.Files. It does not make the root of a connection, except for
// the bucket of an object store: a missing root can be a disk that is not mounted, and the
// files would go to the disk below it.
func (t *Files) MakeFolder(ctx context.Context, at wire.Location) error {
	return t.runtime.UseSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		if at.Path != "" {
			path, err := b.Path(at.Path)
			if err != nil {
				return err
			}
			at.Path = path
		}
		if hasVirtualFolders(b) {
			return operations.Mkdir(ctx, b.Fs, at.Path)
		}
		if at.Path == "" {
			return b.CheckFolder(ctx, "")
		}
		if isTop(b, at.Path) {
			// rclone says that every share is there and that it can make one, without asking.
			_, err := b.Fs.List(ctx, at.Path)
			if err != nil && b.CodeOf(err) == wire.CodeRemoteError {
				return wire.Errorf(wire.CodeBadRequest, "%q would be a share or another part of the connection itself, and cannot be made here: %w", at.Path, err)
			}
			return err
		}
		switch _, err := b.Fs.NewObject(ctx, at.Path); {
		case err == nil:
			// Some backends, such as webdav, would take it for the folder.
			return wire.Errorf(wire.CodeNotAFolder, "%q is a file", at.Path)
		case errors.Is(err, fs.ErrorIsDir):
			return nil
		}
		// rclone makes all missing folders above it, so one of them has to be there.
		for dir := folderOf(at.Path); ; dir = folderOf(dir) {
			err := b.CheckFolder(ctx, dir)
			if err == nil {
				break
			}
			if code := wire.CodeOf(err); dir == "" || code == wire.CodeNotAFolder || code.Retryable() {
				return err
			}
		}
		if err := operations.Mkdir(ctx, b.Fs, at.Path); err != nil {
			return err
		}
		return b.Flush(folderOf(at.Path))
	})
}

// hasVirtualFolders is true for object stores, where a folder is only a part of the names of
// the files in it.
func hasVirtualFolders(b *rcl.Backend) bool { return !b.Fs.Features().CanHaveEmptyDirectories }

func folderOf(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[:i]
	}
	return ""
}

// lookAt returns the file with a name at the target, or nil if the name is free. If a
// folder has the name, the error is queue.ErrExists.
func lookAt(ctx context.Context, b *rcl.Backend, path string) (fs.Object, error) {
	o, err := b.Fs.NewObject(ctx, path)
	switch {
	case err == nil:
		rcl.Progress(ctx)
		return o, nil
	case errors.Is(err, fs.ErrorObjectNotFound), errors.Is(err, fs.ErrorDirNotFound):
		rcl.Progress(ctx)
		return nil, nil
	case errors.Is(err, fs.ErrorIsDir), errors.Is(err, fs.ErrorNotAFile):
		return nil, queue.ErrExists
	}
	return nil, err
}

// holder is lookAt for a name that a file is about to get. Many FTP servers cannot be asked
// about a name, so rclone looks for exactly this name in the list of the folder. But the disk
// of the server may ignore case, and "a.txt" would replace "A.txt". SFTP and SMB servers say that there is
// nothing if a link leads nowhere. Samba would write the file to where that leads, and OpenSSH refuses to
// give it the name without a reason.
func holder(ctx context.Context, b *rcl.Backend, path string) (fs.Object, error) {
	o, err := lookAt(ctx, b, path)
	if err != nil || o != nil {
		return o, err
	}
	if !isFTP(b) {
		isTaken, err := b.HasDeadLink(ctx, path)
		if err == nil && isTaken {
			err = queue.ErrExists
		}
		return nil, err
	}
	entries, err := b.Fs.List(ctx, folderOf(path))
	if errors.Is(err, fs.ErrorDirNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rcl.Progress(ctx)
	for _, entry := range entries {
		if isAlike(entry.Remote(), path) {
			return nil, queue.ErrExists // also if it is a folder, which lookAt does not see there
		}
	}
	return nil, nil
}

// isFTP reports whether the files are on an FTP server.
func isFTP(b *rcl.Backend) bool {
	return b.Any(func(f fs.Fs) bool { _, ok := f.(*ftp.Fs); return ok })
}

func isSMB(f fs.Fs) bool { _, ok := f.(*smb.Fs); return ok }
