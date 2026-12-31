// Package transfer copies files between open backends and proves each copy, and gives things another
// place in their connection. It implements queue.Files. See docs/design/engine.md, section 8.
//
// It never replaces a file at the target and never deletes one at the source. All it ever deletes is
// what its own uploads have written, empty folders that it has made for the trash, with Erase what is in
// the trash, and with Relocate the originals in an object store whose copies it has just seen.
package transfer

import (
	"context"
	"errors"
	iofs "io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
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

	mu    sync.Mutex
	items map[string]*item     // the uploads and moves that calls work on, and those that isNeeded
	heard map[string]time.Time // when the server of a connection has first answered this engine, see hear
	// stores has what is known about the buckets of a connection.
	stores map[string]*storeState
	held   map[wire.Location]held // the files that stay open for a moment, see hold
	// timeless are the servers and the folders where nobody can set the time of a file although it seems so, see everywhere.
	timeless map[wire.Location]timeless
	// restsAfter is how long a stream keeps its connection although nobody takes anything, holdsFor how long a file in held stays open, and
	// looksAfter how long Replace waits before its second look, and longer each time. Tests change them.
	restsAfter, holdsFor, looksAfter time.Duration
	// quietFor is how long SaveVersion waits for the next bytes. Tests change it.
	quietFor time.Duration
}

var _ queue.Files = (*Files)(nil)

// New returns the files of all connections of r.
func New(r *rcl.Runtime) *Files {
	return &Files{runtime: r, items: make(map[string]*item), heard: make(map[string]time.Time), stores: make(map[string]*storeState), held: make(map[wire.Location]held), timeless: make(map[wire.Location]timeless), restsAfter: 2 * time.Second, holdsFor: 2 * time.Second, looksAfter: 100 * time.Millisecond, quietFor: silentFor}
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
	// proven is when the file under the temporary name was last read back. file describes that one, on the local disk and on SFTP
	// servers. It comes from the open file and not from a look at the name, because somebody else can give that to another file, except
	// on servers that say nothing about an open file.
	proven time.Time
	file   os.FileInfo
	// unused says that the upload has failed before it wrote anything, so that Discard has nothing
	// to look for. A server cannot always say so.
	unused bool
	// isKnown says that this process has made the upload, so it has sent every request for it. For the folder of an Erase, it
	// says the same about every request to delete something there that can still be at work, and so it does for a Relocate.
	isKnown bool
	// isNamed says that Commit or Replace has sent the rename to the final name, and that no look has shown since that it has come to
	// nothing. So what has that name can be the copy.
	isNamed bool
	// isClear says that no rename of an engine before this one can give the copy its final name any more: a look has shown that none
	// has, the server does one at once or never, and none can be on its way any more.
	isClear bool
	// isUnheard says that nobody has heard how the last call has ended, because its caller had given up. The next one has to
	// know that this process has made the upload, or it would wait for what the engine before this one can have sent.
	isUnheard bool
	// isErasing says that an Erase in the folder has not come to its end, and that nobody knows yet whether the server has.
	isErasing bool
	// lost is for a folder in the trash: the files of which nobody has answered a request to delete them, or "" for all of
	// them. The time is when the server has first answered a look after that, and zero until then. See davErasing and
	// smbErase.mayGoOn.
	lost map[string]time.Time
	// works is for a folder in the trash too: the folders in it in which an earlier Erase has worked, and when the next one has found that.
	// See thingOnSFTP.works.
	works map[string]time.Time
	// late is the last rename that has ended without an answer. isGuessed says that the engine before this one can have
	// sent it, see replacing.guess.
	late      late
	isGuessed bool
	// sentTo is the last place to which Replace has sent an old file, and isSaid says that the server has said yes.
	sentTo string
	isSaid bool
	// hasOld says that an old file has gone to the trash for this upload. So the temporary file keeps the permissions
	// that it has from that one, whatever has the name since then.
	hasOld bool
	// rights are the permissions that the temporary file has from an old one, before are those that it had until then, and warning
	// says what it could not get.
	rights, before *rcl.Rights
	warning        string
	// isRelocating says that a Relocate has not come to its end, so the next call has to know what this one has sent for it.
	isRelocating bool
	// said is when an object store has last said to a Relocate that something is at the new place, and unclear has the copies to
	// which it has not answered, by the names of their objects.
	said    time.Time
	unclear map[string]unclearCopies
	// newMode is what the temporary file needs to get the permissions of a new file, if it replaces none after
	// all. It is 0 if it has them.
	newMode iofs.FileMode
}

// unclearCopies are requests for a copy of one object that had no answer. Each of them can still make one, also after another
// request has made it and somebody has taken that away again.
type unclearCopies struct {
	count int
	last  time.Time
}

// forget is called when nothing is left to do about the file under the final name.
func (i *item) forget() { i.wrote, i.sure, i.suspect = "", false, false }

// settle is called when nothing is left to find out about the temporary file.
func (i *item) settle() { i.proven, i.isNamed, i.late, i.isGuessed = time.Time{}, false, late{}, false }

// isThere reports whether the server has said that an old file is at a place.
func (i *item) isThere(place string) bool { return i.isSaid && i.sentTo == place }

// isNeeded reports whether a later call has to know what this one has learned.
func (i *item) isNeeded() bool {
	return i.wrote != "" || i.suspect || !i.proven.IsZero() || i.unused || i.isUnheard || i.isErasing ||
		i.late.isOpen() && !i.late.isOver(goesOnFor) || i.mayDelete() || i.isRelocating ||
		slices.ContainsFunc(slices.Collect(maps.Values(i.works)), func(found time.Time) bool { return time.Since(found) < goesOnFor })
}

// mayDelete reports whether the server can still be at work on a request of this engine to delete one of these files,
// or any at all if there is no name. Only the time ends that: the answer to a second request for the same file says
// nothing about the first one, which can still wait behind a gateway.
func (i *item) mayDelete(names ...string) bool {
	for name, since := range i.lost {
		if (since.IsZero() || time.Since(since) < goesOnFor) && (len(names) == 0 || slices.Contains(names, name)) {
			return true
		}
	}
	return false
}

// late is a request without a clear answer that can still happen. The server may have got it, and be waiting for a disk
// that has to start; or it is still on its way, because the system of this computer sends it again as long as the network
// is away, for about 100 seconds, also after the engine has ended.
type late struct {
	what   action // a rename of Commit, Move or Replace: putAway, putNew or takeBack
	isSlow bool   // see isAtWork
	// hasArrived says that somebody has answered, for example that the file is locked. So it is not on its way any more.
	hasArrived bool
	// since is when the server has first answered a look after that, and zero until then. A server that says nothing can have
	// the request before it, however long ago it was sent.
	since time.Time
}

func (l late) isOpen() bool { return l.what != 0 }

// limit is how long the request can still happen after the server has answered something else.
func (l late) limit() time.Duration {
	if l.hasArrived {
		return arrivedFor
	}
	return onItsWayFor
}

// isOver reports whether the server answers again for so long that the request does not happen any more.
func (l late) isOver(limit time.Duration) bool {
	return !l.since.IsZero() && time.Since(l.since) >= limit
}

// hasAnswered notes when a server has first answered this engine. From then on, a request of the engine before it does not
// stay on its way for long.
func (t *Files) hasAnswered(connections ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, connection := range connections {
		if t.heard[connection].IsZero() {
			t.heard[connection] = time.Now()
		}
	}
}

// useSoon is Runtime.UseSoon for work that has asked the server for something if it has no error.
func (t *Files) useSoon(ctx context.Context, connection string, fn func(ctx context.Context, b *rcl.Backend) error) error {
	return t.runtime.UseSoon(ctx, connection, func(ctx context.Context, b *rcl.Backend) error {
		err := fn(ctx, b)
		if err == nil {
			t.hasAnswered(connection)
		}
		return err
	})
}

// hear notes that the server has answered a look for an item. It returns the last rename that can still be on its way:
// the one of the item, or an unknown request of the engine before this one.
func (t *Files) hear(connection string, i *item) late {
	t.hasAnswered(connection)
	t.mu.Lock()
	defer t.mu.Unlock()
	for name, since := range i.lost {
		if since.IsZero() {
			i.lost[name] = time.Now()
		}
	}
	if !i.late.isOpen() {
		return late{since: t.heard[connection]}
	}
	if i.late.since.IsZero() {
		i.late.since = time.Now()
	}
	return i.late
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
	entry, err := t.runtime.Stat(ctx, at.Connection, at.Path)
	if err == nil {
		t.hasAnswered(at.Connection)
	}
	return entry, err
}

// List implements queue.Files.
func (t *Files) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if said := queue.NewsOf(ctx); said != nil {
		ctx = rcl.WithNews(ctx, said)
	}
	listing, err := t.runtime.List(rcl.Unhurried(ctx), at.Connection, at.Path)
	if err == nil {
		t.hasAnswered(at.Connection)
	}
	return listing, err
}

// Names implements queue.Files.
func (t *Files) Names(ctx context.Context, at wire.Location) (queue.Names, error) {
	var names queue.Names
	err := t.runtime.Use(ctx, []string{at.Connection}, func(_ context.Context, b []*rcl.Backend) error {
		// See holder for FTP.
		names = queue.Names{
			IgnoreCase:     b[0].Fs.Features().CaseInsensitive || isFTP(b[0]),
			CaseUnknown:    isFTP(b[0]),
			VirtualFolders: hasVirtualFolders(b[0]),
			HidesLinks:     hidesLinks(b[0]),
			ListsLinks:     b[0].ListsLinks(),
			Slash:          b[0].Slash(),
			ShortNames:     hasShortNames(b[0]),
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
	hasAsked := false
	err := t.runtime.UseSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		if at.Path != "" {
			path, err := b.Path(at.Path)
			if err != nil {
				return err
			}
			at.Path = path
		}
		if hasVirtualFolders(b) {
			return operations.Mkdir(ctx, b.Fs, at.Path) // rclone often says yes without asking the server
		}
		hasAsked = true
		if at.Path == "" {
			return b.CheckFolder(ctx, "")
		}
		if isTop(b, at.Path) {
			// rclone says that every share is there and that it can make one, without asking.
			_, err := b.List(ctx, at.Path)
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
			return b.CheckShort(at.Path)
		}
		if err := mayBeNew(b, at.Path); err != nil {
			return err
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
			if err := mayBeNew(b, dir); err != nil {
				return err
			}
		}
		if err := operations.Mkdir(ctx, b.Fs, at.Path); err != nil {
			// Somebody can have made it since the look, also a request of an earlier call whose answer was lost.
			if b.CodeOf(err).Retryable() || b.CheckFolder(ctx, at.Path) != nil {
				return err
			}
		}
		return b.Flush(folderOf(at.Path))
	})
	if err == nil && hasAsked { // after an error, fn may still be running
		t.hasAnswered(at.Connection)
	}
	return err
}

// SetMode implements queue.Files.
func (t *Files) SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (now iofs.FileMode, err error) {
	has := make(chan iofs.FileMode, 1) // the work can go on without this call
	err = t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		now, err := b.Chmod(ctx, at.Path, func(now iofs.FileMode) iofs.FileMode { return mode.Of(now, true) })
		has <- now
		return err
	})
	if err != nil {
		return 0, err
	}
	return <-has, nil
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
	entries, err := b.List(ctx, folderOf(path))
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

// hidesLinks reports whether a server may not show a link that leads nowhere. See queue.Names. Samba does it with "wide
// links", and before 4.22 always.
func hidesLinks(b *rcl.Backend) bool { return isFTP(b) || b.Any(isWebDAV) || b.Any(isSMB) }

func isSMB(f fs.Fs) bool { _, ok := f.(*smb.Fs); return ok }
