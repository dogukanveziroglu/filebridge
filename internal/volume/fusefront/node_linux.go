package fusefront

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"log/slog"
	"maps"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"weak"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// remembered is how long the kernel keeps names and attributes without asking.
const remembered = time.Second

// remembers is how long the kernel keeps the attributes of something. It gives no program more of a file than the size that it knows. If
// somebody has just added to it through another volume, a program would read the old end, and what it saves then would lose the new one. So
// the kernel asks each time there. That costs no question to the server, but each read of a program waits for the engine.
func (t *tree) remembers(n volume.Node) time.Duration {
	if t.writing != nil && n.Kind == wire.File && t.writing.view.IsShared() {
		return 0
	}
	return remembered
}

// keptFor is how long the kernel keeps the content of one version at most. Tests change it.
var keptFor = time.Hour

// tree is what all files and folders of a mount share.
type tree struct {
	view   volume.View
	volume string
	log    *slog.Logger
	owner  fuse.Owner    // of files
	folder uint32        // the user to whom folders belong
	weak   atomic.Uint32 // how many files with a weak version were looked up
	shown  atomic.Int64  // how many names the kernel was told since the last count of those that it knows, see forget
	isUsed atomic.Bool   // others than the front itself can use the mount

	*writing // nil if programs can only read

	mu   sync.Mutex
	open map[opened]bool
}

// opened is an open file. The kernel does not say that it is closed when the mount has gone. isUnmounted says that somebody has unmounted
// it, and nobody has cut its connection: then it goes when the last program has closed its files.
type opened interface{ mountHasGone(isUnmounted bool) }

func newTree(v volume.View, id string) *tree {
	t := &tree{view: v, volume: id, log: slog.New(slog.DiscardHandler), owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())}, folder: nobody,
		open: map[opened]bool{}}
	if w, ok := v.(volume.Writable); ok {
		t.writing = &writing{view: w, known: map[string]weak.Pointer[inode]{}}
		if !hasNobody() {
			t.folder = t.owner.Uid
		}
	}
	return t
}

// close closes all files, because no program can use them any more.
func (t *tree) close(isUnmounted bool) {
	t.mu.Lock()
	all := maps.Clone(t.open)
	clear(t.open)
	t.mu.Unlock()
	for f := range all {
		f.mountHasGone(isUnmounted)
	}
}

// inode is a file or a folder for go-fuse. What it says of a file never changes: another version is another inode, so the kernel never
// mixes the content of two. That is different where programs can write, see write_linux.go: there a file stays the same one while it changes.
type inode struct {
	fs.Inode
	tree   *tree
	node   atomic.Pointer[volume.Node]
	asked  atomic.Int64            // of a folder: when somebody has asked for something in it, in nanoseconds
	failed atomic.Pointer[failure] // of a folder: why the last look at it was an error, or nil

	// Only where programs can write. From folder on, they belong to the lock of the tree.
	reads       atomic.Int32 // how many are just waiting for something of the content
	changes     atomic.Int64 // of a folder: how often programs here have changed what is in it
	folder      *inode       // in which it is, and under which name; see put
	name        string
	content     chan struct{} // closed when there is another content, or a nearer one; see wake
	cuts        cuts
	later       time.Duration // by how much the kernel is told a later time than it has; see show
	kept        time.Time     // since when the kernel keeps the content that it has, and of which version it is; see cache
	keptVersion string
	appended    time.Time   // when somebody who has appended to it has let go of it for the last time; see isALog
	settled     time.Time   // when the kernel is done with the last answer about its size; see takesTurn
	settledFor  uint32      // the thread that has got it
	waiting     int         // how many wait for that
	isOther     bool        // the kernel can keep something else than the version of which it was told last; see hasOther
	isGone      atomic.Bool // it has lost its name through this mount; see loses
	open        []*open
	empties     int64 // how often programs have emptied it
}

var _ interface {
	fs.InodeEmbedder
	fs.NodeLookuper
	fs.NodeGetattrer
	fs.NodeOpendirHandler
	fs.NodeOpener
	fs.NodeStatfser
} = (*inode)(nil)

// now is what the core has to know about it. If somebody gives a folder above it another name, it has another path from that moment on.
func (i *inode) now() volume.Node {
	n := *i.node.Load()
	if i.tree.writing != nil {
		i.tree.mu.Lock()
		defer i.tree.mu.Unlock()
		n.Path = i.path()
	}
	return n
}

func (t *tree) inode(n volume.Node) *inode {
	i := &inode{tree: t}
	i.node.Store(&n)
	return i
}

// number says which file this is. A server cannot choose it, because it does not know the id of the volume.
//
// Programs see only the first part. The second one makes sure that a file never gets the cache of another one, and that nothing is kept of
// one whose version is weak: without a sign for that, its pages would be those of the same version when it is no longer weak.
func (t *tree) number(n volume.Node) fs.StableAttr {
	sum := sha256.Sum256([]byte(t.volume + "\x00" + n.File))
	attr := fs.StableAttr{Mode: t.mode(n) & syscall.S_IFMT}
	attr.Ino = binary.LittleEndian.Uint64(sum[:])>>1 | 2 // neither 1, the folder of the volume, nor a number that go-fuse uses
	attr.Gen = uint64(binary.LittleEndian.Uint32(sum[8:])) &^ 1
	if n.IsWeak {
		attr.Gen |= 1
	}
	return attr
}

// nobody is the owner of all folders. git starts programs that the settings of a repository name, and whoever may write at the server can
// put one there. So it refuses a repository of somebody else, and goes by the owner of its folder.
const nobody = 65534

// mode has the right to write, although the kernel refuses every change. Programs that copy a folder give their copy the same rights, and
// nobody could change or delete that. The user reads folders as a member of the group. No file can be started.
//
// Where programs can write, they see who can use a file at the server. Many give a new file the permissions of the one that it replaces, and
// a private file would be open to all after that, or a public one closed. If nobody knows them, others can perhaps read it, and nobody
// must believe that they cannot. For the same reason a folder shows what all others can do.
func (t *tree) mode(n volume.Node) uint32 {
	switch {
	case t.writing == nil && n.Kind == wire.Folder:
		return syscall.S_IFDIR | 0o750
	case t.writing == nil:
		return syscall.S_IFREG | 0o600
	case n.Kind == wire.Folder:
		return syscall.S_IFDIR | 0o770 | uint32(cmp.Or(n.Mode, 0o005)&0o007)
	}
	return syscall.S_IFREG | uint32(cmp.Or(n.Mode, 0o644))
}

func (t *tree) describe(n volume.Node, a *fuse.Attr) {
	a.Mode, a.Nlink, a.Size, a.Owner = t.mode(n), 1, uint64(max(n.Size, 0)), t.owner
	a.Blksize, a.Blocks = 4096, (a.Size+511)/512 // some programs take a file without blocks for one that has only zeros
	if n.Kind == wire.Folder {
		a.Owner.Uid = t.folder
	}
	at := time.Unix(0, 0) // with the current time, every program would believe that the file has changed
	if n.MTime != nil {
		at = *n.MTime
	}
	a.SetTimes(&at, &at, &at)
}

// firstName is in the folder of the volume until the mount is ready, see askFirst.
const firstName = ".filebridge-first"

type firstFile struct{ fs.Inode }

func (*firstFile) Open(context.Context, uint32) (fs.FileHandle, uint32, syscall.Errno) {
	return firstHandle{}, 0, 0
}

type firstHandle struct{}

// Flush implements fs.FileFlusher. go-fuse gives the same answer to the question whether a file can be read without waiting.
func (firstHandle) Flush(context.Context) syscall.Errno { return syscall.ENOSYS }

// firstOfWriting is the first file where programs can write. There the kernel has to go on telling of each close.
type firstOfWriting struct{ fs.Inode }

func (*firstOfWriting) Open(context.Context, uint32) (fs.FileHandle, uint32, syscall.Errno) {
	return nil, fuse.FOPEN_NOFLUSH, 0
}

// Lookup implements fs.NodeLookuper.
func (i *inode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if name == firstName && i.IsRoot() && !i.tree.isUsed.Load() {
		out.Mode, out.Owner = 0o600, i.tree.owner
		if i.tree.writing != nil {
			return i.NewInode(ctx, &firstOfWriting{}, fs.StableAttr{}), 0
		}
		return i.NewInode(ctx, &firstFile{}, fs.StableAttr{}), 0
	}
	i.asked.Store(time.Now().UnixNano())
	var n volume.Node
	e := i.stillFails(ctx) // where programs can only read, the kernel has asked for that already
	if e == 0 {
		var err error
		q := ask(ctx)
		defer q.close()
		if n, err = i.tree.view.Look(q, i.now(), name); err != nil {
			e = i.tree.answer(q, "look", err)
		}
	}
	if e != 0 {
		known := i.GetChild(name)
		if known == nil || !known.IsDir() || e == syscall.EINTR || e == syscall.ENOENT || e == syscall.ENOTDIR {
			return nil, e
		}
		// After this error the kernel would take the folder out of its tree, and a program that stands in it could not say where it is, also when
		// the server is back. So it gets what the folder was, but may not keep that. Then it asks once more before any program can see, open or
		// enter the folder, and the answer to that is the error, see Getattr.
		folder := known.Operations().(*inode)
		folder.failed.Store(&failure{e, time.Now()})
		i.tree.describe(*folder.node.Load(), &out.Attr)
		return known, 0
	}
	child, number := i.entry(ctx, n, out)
	i.tree.shown.Add(1)
	if i.tree.writing != nil {
		return i.NewInode(ctx, child, number), 0
	}
	if n.IsWeak {
		// Each look gives the kernel another file, which has the same number for programs. It may keep nothing of this one, so it empties the
		// cache at each open and each mapping, and waits for the pages that another program is just reading. No signal reaches it there.
		number.Gen |= uint64(i.tree.weak.Add(1)) << 32
		out.SetEntryTimeout(0)
	} else if n.Kind == wire.File {
		// A program can give a new file the time of the old one, and with the same size nobody can tell them apart. So after each hour it is
		// another file for the kernel, with the same number for programs.
		number.Gen |= uint64(time.Now().UnixNano()/int64(keptFor)) << 32
	}
	// go-fuse goes on with the inode that it has for this number. That of a folder has to know the new time.
	if known := i.GetChild(name); n.Kind == wire.Folder && known != nil && known.StableAttr() == number {
		known.Operations().(*inode).is(n)
	}
	return i.NewInode(ctx, child, number), 0
}

// entry describes something for the kernel that has just got to know it.
func (i *inode) entry(ctx context.Context, n volume.Node, out *fuse.EntryOut) (*inode, fs.StableAttr) {
	var child *inode
	number := i.tree.number(n)
	if i.tree.writing != nil {
		child = i.one(n)
		child.failed.Store(nil) // somebody has just seen it, see is
		if n.Kind == wire.File && child.takesTurn(ctx) {
			n = i.tree.writing.view.Now(n)
		}
		n = child.show(n)
	} else {
		child = i.tree.inode(n)
	}
	i.tree.describe(n, &out.Attr)
	out.SetAttrTimeout(i.tree.remembers(n))
	out.SetEntryTimeout(remembered)
	return child, number
}

// failure is the error of a look at a folder.
type failure struct {
	errno syscall.Errno
	at    time.Time
}

// is remembers what a look has said about a folder.
func (i *inode) is(n volume.Node) {
	i.node.Store(&n)
	i.failed.Store(nil)
}

// stillFails returns the error of the last look at a folder, unless another one finds the folder. It comes before everything that is asked
// about something in it: when the server is back, a disk can be missing, and then nothing would be there.
func (i *inode) stillFails(ctx context.Context) syscall.Errno {
	f := i.failed.Load()
	switch {
	case f == nil:
		return 0
	case time.Since(f.at) < remembered:
		return f.errno
	}
	return i.lookAgain(ctx)
}

// Getattr implements fs.NodeGetattrer. It says what the last look has said, also when that was an error, see Lookup.
func (i *inode) Getattr(ctx context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	if e := i.stillFails(ctx); e != 0 {
		return e
	}
	n := *i.node.Load()
	if i.tree.writing != nil {
		if n.Kind == wire.File {
			i.takesTurn(ctx)
		}
		if is := i.looks(); n.Kind == wire.File {
			n = i.show(is)
		} else {
			n.Mode = is.Mode // a program can have changed it
		}
	}
	i.tree.describe(n, &out.Attr)
	out.Ino = i.StableAttr().Ino // go-fuse does not write it into the answer to Setattr, and programs would see the number 0
	out.SetTimeout(i.tree.remembers(n))
	return 0
}

// lookAgain is for a folder whose last look has failed. A program that stands in it or has it open does not look at its path, and would
// never hear that the server is back.
func (i *inode) lookAgain(ctx context.Context) syscall.Errno {
	name, above := i.Parent()
	if above == nil {
		return syscall.ENOENT
	}
	q := ask(ctx)
	defer q.close()
	n, err := i.tree.view.Look(q, above.Operations().(*inode).now(), name)
	if err != nil {
		e := i.tree.answer(q, "look", err)
		if e != syscall.EINTR {
			i.failed.Store(&failure{e, time.Now()})
		}
		return e
	}
	if n.Kind != wire.Folder {
		return syscall.ENOENT
	}
	i.is(n)
	return 0
}

// Open implements fs.NodeOpener.
func (i *inode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	q := ask(ctx)
	defer q.close()
	if i.tree.writing != nil {
		return i.openFor(q, flags)
	}
	n := *i.node.Load()
	r, err := i.tree.view.Open(q, n)
	if err != nil {
		return nil, 0, i.tree.answer(q, "open", err)
	}
	if v, ok := i.tree.view.(volume.Noter); ok {
		v.Opened(q, n, r, who(q))
	}
	f := &file{tree: i.tree, reader: r, size: n.Size}
	i.tree.mu.Lock()
	i.tree.open[f] = true
	i.tree.mu.Unlock()
	if n.IsWeak {
		return f, fuse.FOPEN_DIRECT_IO, 0
	}
	// Without this, the kernel empties its cache at each open, and waits for reads that are on their way. No signal reaches it there.
	return f, fuse.FOPEN_KEEP_CACHE, 0
}

// Statfs implements fs.NodeStatfser. For what the server does not say, there is much room.
func (i *inode) Statfs(ctx context.Context, out *fuse.StatfsOut) syscall.Errno {
	q := ask(ctx)
	defer q.close()
	space := i.tree.view.Space(q)
	total := int64(1 << 50)
	if space.Total != nil {
		total = max(*space.Total, 0)
	}
	free := total
	if space.Free != nil {
		free = max(*space.Free, 0)
	}
	if space.Total == nil {
		total = max(total, free)
	}
	const block = 4096
	out.Bsize, out.Frsize, out.NameLen = block, block, 1024
	out.Blocks, out.Bfree = uint64(total/block), uint64(min(free, total)/block)
	out.Bavail = out.Bfree
	if w := i.tree.writing; w != nil {
		out.NameLen = uint32(w.view.Longest(i.now()))
		out.Bavail = min(out.Bfree, uint64(max(w.view.Room(), 0)/block)) // programs that ask before they copy believe this one
	}
	return 0
}

// file is an open file.
type file struct {
	tree   *tree
	reader volume.Reader
	size   int64
}

var _ interface {
	fs.FileReader
	fs.FileReleaser
} = (*file)(nil)

// Read implements fs.FileReader.
func (f *file) Read(ctx context.Context, p []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	return read(ctx, f.tree, f.reader, p, off, func() int64 { return f.size }, nil)
}

// mountHasGone implements opened.
func (f *file) mountHasGone(bool) { f.reader.Close() }

// Release implements fs.FileReleaser.
func (f *file) Release(context.Context) syscall.Errno {
	f.tree.mu.Lock()
	isOpen := f.tree.open[f]
	delete(f.tree.open, f)
	f.tree.mu.Unlock()
	if isOpen {
		f.reader.Close()
	}
	return 0
}

// answer is errno for a call that may have been broken off. what is the call, for the log.
func (t *tree) answer(ctx context.Context, what string, err error) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	return t.errno(what, err)
}

// errno is the same for a call that has come to its end. EIO is the word for everything that has no better one, so the log says what it was.
func (t *tree) errno(what string, err error) syscall.Errno {
	e := errno(err)
	if e == syscall.EIO {
		t.notes(what, err)
	}
	return e
}

func (t *tree) notes(what string, err error) {
	t.log.Debug("a program has got an input/output error", "volume", t.volume, "operation", what, "code", wire.CodeOf(err), "error", err)
}

// OpendirHandle implements fs.NodeOpendirHandler. The list is read here and not later, because many programs look at the error of an
// open, and take one in the middle for the end of the folder.
func (i *inode) OpendirHandle(ctx context.Context, _ uint32) (fs.FileHandle, uint32, syscall.Errno) {
	l := &list{folder: i}
	if e := l.read(ctx); e != 0 {
		return nil, 0, e
	}
	return l, 0, 0
}

// list is an open folder. go-fuse makes one call at a time.
type list struct {
	folder *inode
	all    []volume.Named
	isLost bool // something is missing
	next   int
	since  time.Time
	change int64 // see inode.changes
}

var _ interface {
	fs.FileReaddirenter
	fs.FileSeekdirer
	fs.FileFsyncdirer
} = (*list)(nil)

func (l *list) read(ctx context.Context) syscall.Errno {
	if e := l.folder.stillFails(ctx); e != 0 {
		return e
	}
	l.folder.asked.Store(time.Now().UnixNano())
	change := l.folder.changes.Load()
	q := ask(ctx)
	defer q.close()
	if w := l.folder.tree.writing; w != nil {
		w.view.Lists(l.folder.now(), who(ctx))
	}
	all, err := l.folder.tree.view.List(q, l.folder.now())
	if err != nil && len(all) == 0 {
		return l.folder.tree.answer(q, "list", err)
	}
	l.all, l.isLost, l.next, l.since, l.change = all, err != nil, 0, time.Now(), change
	return 0
}

// again reads the list anew for somebody who has the folder open. ENOENT would be the end of the folder for glibc, and no error.
func (l *list) again(ctx context.Context) syscall.Errno {
	if e := l.read(ctx); e != syscall.ENOENT {
		return e
	}
	return syscall.EIO
}

// Readdirent implements fs.FileReaddirenter. A program can have opened the folder first, and then have changed it. And nobody hears
// of it if a program goes back to the start of an empty folder: it has never left that.
func (l *list) Readdirent(ctx context.Context) (*fuse.DirEntry, syscall.Errno) {
	if l.next == 0 && l.folder.changes.Load() != l.change || len(l.all) == 0 && time.Since(l.since) > remembered {
		if e := l.again(ctx); e != 0 {
			return nil, e
		}
	}
	if l.next == len(l.all) {
		if l.isLost {
			return nil, syscall.EIO
		}
		return nil, 0
	}
	n := l.all[l.next]
	l.next++
	number := l.folder.tree.number(n.Node)
	return &fuse.DirEntry{Name: n.Name, Mode: number.Mode, Ino: number.Ino, Off: uint64(l.next)}, 0
}

// Fsyncdir implements fs.FileFsyncdirer. Whatever a program was told about a folder has happened already.
func (l *list) Fsyncdir(context.Context, uint32) syscall.Errno { return 0 }

// Seekdir implements fs.FileSeekdirer. Who goes back to the start wants to know what is there now.
func (l *list) Seekdir(ctx context.Context, off uint64) syscall.Errno {
	if off == 0 && time.Since(l.since) > remembered {
		return l.again(ctx)
	}
	if off > uint64(len(l.all)) {
		return syscall.EINVAL
	}
	l.next = int(off)
	return 0
}
