package fusefront

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// remembered is how long the kernel keeps names and attributes without asking.
const remembered = time.Second

// keptFor is how long the kernel keeps the content of one version at most. Tests change it.
var keptFor = time.Hour

// tree is what all files and folders of a mount share.
type tree struct {
	view   volume.View
	volume string
	owner  fuse.Owner
	weak   atomic.Uint32 // how many files with a weak version were looked up
	shown  atomic.Int64  // how many names the kernel was told since the last count of those that it knows, see forget
	isUsed atomic.Bool   // others than the front itself can use the mount

	mu   sync.Mutex
	open map[*file]bool // the kernel does not say that a file is closed when the mount has gone
}

func newTree(v volume.View, id string) *tree {
	return &tree{view: v, volume: id, owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())}, open: map[*file]bool{}}
}

// close closes all files, because no program can read them any more.
func (t *tree) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for f := range t.open {
		f.reader.Close()
	}
	clear(t.open)
}

// inode is a file or a folder for go-fuse. What it says of a file never changes: another version is another inode, so the kernel never
// mixes the content of two.
type inode struct {
	fs.Inode
	tree   *tree
	node   atomic.Pointer[volume.Node]
	asked  atomic.Int64            // of a folder: when somebody has asked for something in it, in nanoseconds
	failed atomic.Pointer[failure] // of a folder: why the last look at it was an error, or nil
}

var _ interface {
	fs.InodeEmbedder
	fs.NodeLookuper
	fs.NodeGetattrer
	fs.NodeOpendirHandler
	fs.NodeOpener
	fs.NodeStatfser
} = (*inode)(nil)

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
	attr := fs.StableAttr{Mode: mode(n) & syscall.S_IFMT}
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
func mode(n volume.Node) uint32 {
	if n.Kind == wire.Folder {
		return syscall.S_IFDIR | 0o750
	}
	return syscall.S_IFREG | 0o600
}

func (t *tree) describe(n volume.Node, a *fuse.Attr) {
	a.Mode, a.Nlink, a.Size, a.Owner = mode(n), 1, uint64(max(n.Size, 0)), t.owner
	if n.Kind == wire.Folder {
		a.Owner.Uid = nobody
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

// Lookup implements fs.NodeLookuper.
func (i *inode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if name == firstName && i.IsRoot() && !i.tree.isUsed.Load() {
		out.Mode, out.Owner = 0o600, i.tree.owner
		return i.NewInode(ctx, &firstFile{}, fs.StableAttr{}), 0
	}
	i.asked.Store(time.Now().UnixNano())
	q := ask(ctx)
	defer q.close()
	n, err := i.tree.view.Look(q, *i.node.Load(), name)
	if err != nil {
		e, known := answer(q, err), i.GetChild(name)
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
	i.tree.describe(n, &out.Attr)
	out.SetAttrTimeout(remembered)
	out.SetEntryTimeout(remembered)
	number := i.tree.number(n)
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
	i.tree.shown.Add(1)
	return i.NewInode(ctx, i.tree.inode(n), number), 0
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

// Getattr implements fs.NodeGetattrer. It says what the last look has said, also when that was an error, see Lookup.
func (i *inode) Getattr(ctx context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	if f := i.failed.Load(); f != nil {
		if time.Since(f.at) < remembered {
			return f.errno
		}
		if e := i.lookAgain(ctx); e != 0 {
			return e
		}
	}
	i.tree.describe(*i.node.Load(), &out.Attr)
	out.SetTimeout(remembered)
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
	n, err := i.tree.view.Look(q, *above.Operations().(*inode).node.Load(), name)
	if err != nil {
		e := answer(q, err)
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
func (i *inode) Open(ctx context.Context, _ uint32) (fs.FileHandle, uint32, syscall.Errno) {
	q := ask(ctx)
	defer q.close()
	n := *i.node.Load()
	r, err := i.tree.view.Open(q, n)
	if err != nil {
		return nil, 0, answer(q, err)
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

// Read implements fs.FileReader. Every error is the same one, because the kernel does not pass the reason on when it fills its cache.
func (f *file) Read(ctx context.Context, p []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	q := ask(ctx)
	defer q.close()
	n, err := f.reader.ReadAt(q, p, off)
	switch {
	case err != nil && err != io.EOF && q.Err() != nil:
		return nil, syscall.EINTR
	// The kernel would fill what is missing with zeros.
	case err != nil && err != io.EOF, n < len(p) && off+int64(n) < f.size:
		return nil, syscall.EIO
	}
	return fuse.ReadResultData(p[:n]), 0
}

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

// answer is errno for a call that may have been broken off.
func answer(ctx context.Context, err error) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	return errno(err)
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
}

var _ interface {
	fs.FileReaddirenter
	fs.FileSeekdirer
} = (*list)(nil)

func (l *list) read(ctx context.Context) syscall.Errno {
	l.folder.asked.Store(time.Now().UnixNano())
	q := ask(ctx)
	defer q.close()
	all, err := l.folder.tree.view.List(q, *l.folder.node.Load())
	if err != nil && len(all) == 0 {
		return answer(q, err)
	}
	l.all, l.isLost, l.next, l.since = all, err != nil, 0, time.Now()
	return 0
}

// again reads the list anew for somebody who has the folder open. ENOENT would be the end of the folder for glibc, and no error.
func (l *list) again(ctx context.Context) syscall.Errno {
	if e := l.read(ctx); e != syscall.ENOENT {
		return e
	}
	return syscall.EIO
}

// Readdirent implements fs.FileReaddirenter.
func (l *list) Readdirent(ctx context.Context) (*fuse.DirEntry, syscall.Errno) {
	// Nobody hears of it if a program goes back to the start of an empty folder: it has never left that.
	if len(l.all) == 0 && time.Since(l.since) > remembered {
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
