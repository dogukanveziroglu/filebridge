package fusefront

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"weak"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// This file is for volumes in which programs can write, see docs/design/volumes.md, section 11.

var _ interface {
	fs.NodeCreater
	fs.NodeMkdirer
	fs.NodeUnlinker
	fs.NodeRmdirer
	fs.NodeRenamer
	fs.NodeSetattrer
} = (*inode)(nil)

// writing is what a tree has besides if programs can write in it.
type writing struct {
	view volume.Writable
	// Here a file keeps its number when it changes or gets another name. So everything about it has to be in one place, which go-fuse would
	// not find under another name.
	known map[string]weak.Pointer[inode] // by Node.File
	// mapsAll says that this kernel can also map a file whose content it does not keep.
	mapsAll atomic.Bool
	flags   sync.Map // by request, how a program reads or writes; see raw
}

// hasNobody reports whether the number of nobody is one of a user here. In a container for a single user it is not, and there the system
// lets no program write in a folder that belongs to it.
func hasNobody() bool {
	text, err := os.ReadFile("/proc/self/uid_map")
	for line := range strings.Lines(string(text)) {
		var first, there, many uint64
		if _, err := fmt.Sscan(line, &first, &there, &many); err == nil && first <= nobody && nobody-first < many {
			return true
		}
	}
	return err != nil
}

// raw tells what go-fuse keeps for itself: how a program reads and writes.
type raw struct {
	fuse.RawFileSystem
	*writing
}

// Read implements fuse.RawFileSystem.
func (r raw) Read(request <-chan struct{}, in *fuse.ReadIn, data []byte) (fuse.ReadResult, fuse.Status) {
	r.flags.Store(request, in.ReadFlags)
	defer r.flags.Delete(request)
	return r.RawFileSystem.Read(request, in, data)
}

// Write implements fuse.RawFileSystem.
func (r raw) Write(request <-chan struct{}, in *fuse.WriteIn, data []byte) (uint32, fuse.Status) {
	r.flags.Store(request, in.Flags)
	defer r.flags.Delete(request)
	return r.RawFileSystem.Write(request, in, data)
}

// flagsOf returns the flags of a read, or those that the open file has at this write. A program can change them. There are none for what a
// mapping needs or what comes out of it. The kernel sends that through any open file.
func (w *writing) flagsOf(ctx context.Context) uint32 {
	flags, _ := w.flags.Load(ctx.Done())
	now, _ := flags.(uint32)
	return now
}

// one returns the inode of something in a folder, which is the same one as long as anybody has it.
func (i *inode) one(n volume.Node) *inode {
	t := i.tree
	t.mu.Lock()
	defer t.mu.Unlock()
	child := t.known[n.File].Value()
	if child == nil {
		child = t.inode(n)
		t.known[n.File] = weak.Make(child)
		runtime.AddCleanup(child, func(file string) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.known[file].Value() == nil {
				delete(t.known, file)
			}
		}, n.File)
	}
	child.put(i, path.Base(n.Path), n.Path)
	return child
}

// put notes where something is. If somebody has moved folders through another volume, the kernel can still believe for a moment that one of
// them is in what is in it by now. Then only the whole path counts, or nobody would ever come to its beginning. The caller holds the lock of
// the tree.
func (i *inode) put(folder *inode, name, whole string) {
	for up := folder; up != nil; up = up.folder {
		if up == i {
			folder, name = nil, whole
			break
		}
	}
	i.folder, i.name = folder, name
	i.isGone.Store(false)
}

// loses notes that what had a name in a folder does not have it any more. Programs can still have it open, and what they do with it must not
// happen to something else that gets the name.
func (i *inode) loses(name string) {
	node := i.GetChild(name)
	if node == nil {
		return
	}
	child, ok := node.Operations().(*inode)
	if !ok {
		return
	}
	written := i.written(name)
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	if child.folder == i && (child.name == name || child.name == written) { // or it has another name by now
		child.isGone.Store(true)
	}
}

// written is Writable.Written for a name in this folder, or the name itself.
func (i *inode) written(name string) string {
	if written, ok := i.tree.writing.view.Written(i.now(), name); ok {
		return written
	}
	return name
}

// path is where it is. The caller holds the lock of the tree.
func (i *inode) path() string {
	at := i.name
	for up := i.folder; up != nil; up = up.folder {
		if up.name != "" {
			at = up.name + "/" + at
		}
	}
	return at
}

// looks is how something looks at this moment.
func (i *inode) looks() volume.Node {
	_, is := i.current()
	return is
}

// current is what the kernel gets to know of a file, and an open file with that content, if there is one. The kernel has one size and one
// cache for all open files of an inode. It mostly does not say which one it means, and go-fuse names any of them then. Most have the same
// content, but not that of a weak version, which stays as it was opened. If the size were too small, a program that goes to the end would
// write over what is there. So the content counts to which programs can write. That is another file if this one has lost its place to
// something else.
func (i *inode) current() (volume.File, volume.Node) {
	now := i.now()
	i.tree.mu.Lock()
	all := slices.Clone(i.open)
	i.tree.mu.Unlock()
	var other volume.File
	var lost volume.Node
	for _, o := range all {
		is := o.file.Node()
		if is.File == now.File && !is.IsWeak {
			is.Path = now.Path
			return o.file, is
		} else if !is.IsWeak {
			other, lost = o.file, is
		}
	}
	if other != nil {
		return other, lost
	}
	return nil, i.tree.writing.view.Now(now)
}

// hasOther is for what a program has just written: the kernel keeps it. If the program is killed, the file has the version again of which the
// kernel was told before, and then it has to forget the content all the same.
func (i *inode) hasOther() {
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	i.isOther, i.kept = true, time.Time{}
}

// show remembers how a file looks when the kernel hears of it, and returns what the kernel is told. The kernel forgets the content of a
// file before the answer has reached the program, if the size or the time is another one. The clock of a disk can be too slow for that: two
// writes in one of its steps give the same time, and so does a program that sets it. Then the kernel gets one that is a nanosecond later.
//
// It could also be told to forget the content (NotifyContent). But then it does not take the size that somebody is just asking for, and he
// reads the old end of the file.
func (i *inode) show(n volume.Node) volume.Node {
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	old := *i.node.Load()
	if old.File != n.File { // an open file that has lost its place, and got one of its own
		return n
	}
	switch {
	case old.Size != n.Size || !isSameTime(old.MTime, n.MTime):
		i.later = 0
		i.wake()
	case old.Version != n.Version || i.isOther:
		i.later++
		i.wake()
	}
	i.isOther = false
	i.node.Store(&n)
	told := n
	if i.later > 0 && n.MTime != nil {
		told.MTime = new(n.MTime.Add(i.later))
	}
	return told
}

// wake lets everybody ask once more who waits for something of a file, when it has got another content or is opened by somebody who writes.
// All of it is on this computer then, and the first question can still wait for the server. Meanwhile the kernel would keep the page
// for it, and whoever writes to the file or only looks at it would wait for that page, where no signal reaches him. The caller holds the
// lock of the tree.
func (i *inode) wake() {
	if i.content != nil {
		close(i.content)
		i.content = nil
	}
}

func (i *inode) wakes() <-chan struct{} {
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	if i.content == nil {
		i.content = make(chan struct{})
	}
	return i.content
}

// cuts is what the front knows of programs that make a file shorter. The kernel takes the new size a moment after it has the answer. If a
// read ends before the size of which it still knows, it gives the program zeros for the rest.
type cuts struct {
	running int
	from    int64     // the size before
	until   time.Time // then the kernel has taken the new one, see takes
}

// takes is how long the kernel can need for that on a computer with much to do. It does not say when it is done, so this only makes the
// zeros unlikely. They can also come from a disk, if a file is cut and read in the same moment. A program that cuts a file while
// somebody reads it can wait here for so long. Tests change it.
var takes = 100 * time.Millisecond

// isCut is called before a file is made shorter, and what it returns afterwards.
func (i *inode) isCut(from int64) (done func()) {
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	if i.cuts.running == 0 && time.Now().After(i.cuts.until) {
		i.cuts.from = 0
	}
	i.cuts.from = max(i.cuts.from, from)
	i.cuts.running++
	return func() {
		i.tree.mu.Lock()
		defer i.tree.mu.Unlock()
		i.cuts.running--
		i.cuts.until = time.Now().Add(takes)
	}
}

// hasTaken is for the next request through an open file that has cut its file: the kernel has the new size by then.
func (o *open) hasTaken() {
	if !o.hasCut.Swap(false) {
		return
	}
	i := o.inode
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	if i.cuts.running == 0 {
		i.cuts.until = time.Time{}
	}
}

// waitForCut returns how long a read that has ended at a position has to wait before it asks again, or 0 if it is right.
func (i *inode) waitForCut(end int64) time.Duration {
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	switch {
	case end >= i.cuts.from:
		return 0
	case i.cuts.running > 0:
		return lookAgain
	}
	return max(0, time.Until(i.cuts.until))
}

// settles is how long the kernel can need to go by an answer about a file on a computer with much to do. It does not say when it is done.
// Tests change it.
var settles = 2 * time.Millisecond

// takesTurn waits until the kernel is done with the last answer about a file that grows, and reports whether it can have waited. That is only
// for a file that programs can write to through another volume, while somebody has it open to read it. He can have the cache, from before or
// with a call that always goes through it (splice), and see zeros while the kernel takes the new size for somebody else who looks at the
// file, see cache. So the front answers one after the other then, which only makes the zeros unlikely. Whoever has got the last answer
// himself is done with it, and waits only behind others.
func (i *inode) takesTurn(ctx context.Context) bool {
	if !i.tree.writing.view.IsShared() {
		return false
	}
	i.tree.mu.Lock()
	at := slices.IndexFunc(i.open, func(o *open) bool { return !o.how.Write })
	var reader *open
	if at >= 0 {
		reader = i.open[at]
	}
	i.tree.mu.Unlock()
	if reader == nil || !reader.file.Node().IsHere {
		return false
	}
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	if i.settledFor != threadOf(ctx) || i.waiting > 0 {
		i.waiting++
		for wait := time.Until(i.settled); wait > 0; wait = time.Until(i.settled) {
			i.tree.mu.Unlock()
			time.Sleep(wait)
			i.tree.mu.Lock()
		}
		i.waiting--
	}
	i.settled, i.settledFor = time.Now().Add(settles), threadOf(ctx)
	return true
}

// threadOf is the thread of a program that asks.
func threadOf(ctx context.Context) uint32 {
	if caller, ok := fuse.FromContext(ctx); ok {
		return caller.Pid
	}
	return 0
}

// isALog reports whether a program has the file open to append to it, or has had it a moment ago: many open it anew for each line. The caller
// holds the lock of the tree.
func (i *inode) isALog(now time.Time) bool {
	return now.Sub(i.appended) < time.Minute || slices.ContainsFunc(i.open, func(o *open) bool { return o.how.Append })
}

func isSameTime(a, b *time.Time) bool { return a == b || a != nil && b != nil && a.Equal(*b) }

// cache says what the kernel does with the content that it has when a file is opened.
//
// To forget it, the kernel waits for the pages that others are just reading, and no signal reaches it there. So a file from which somebody
// reads is opened without the cache. So is one at whose end a program writes, if programs can write to it through another volume too: the
// kernel would show the new line at the end that it knows, and that can be the place of a line of somebody else.
//
// And whoever opens a file to read it while it grows gets it without the cache. The last page of a file has zeros behind its end. A read
// takes the page first and then looks at the size, and the kernel takes a new size before it forgets the page. In between, the zeros look
// like a part of the file. Whoever had it open before goes on with the cache. For him, a line that a program appends goes through it too,
// even if somebody is just reading: then it is in that page before the size is another one.
func (i *inode) cache(n volume.Node, how volume.Access) uint32 {
	const without = fuse.FOPEN_DIRECT_IO | fuse.FOPEN_KEEP_CACHE
	isShared := i.tree.writing.view.IsShared() // the core is never asked with the lock of the tree
	i.tree.mu.Lock()
	defer i.tree.mu.Unlock()
	switch now := time.Now(); {
	case how.Append && isShared:
		return without
	case n.IsWeak:
		i.kept = time.Time{} // a mapping can fill the cache all the same, and nobody knows for how long that is right
		return without
	case how.Append:
		return fuse.FOPEN_KEEP_CACHE // what is in it can be too old, but that is for those who open it to read
	case !how.Write && (isShared && n.IsHere || i.isALog(now)) && i.tree.mapsAll.Load():
		return without
	case i.keptVersion == n.Version && now.Sub(i.kept) < keptFor:
		return fuse.FOPEN_KEEP_CACHE
	case i.reads.Load() > 0 && i.tree.mapsAll.Load():
		return without
	default:
		i.kept, i.keptVersion = now, n.Version
		return 0
	}
}

// open is an open file of a volume in which programs can write.
type open struct {
	inode *inode
	how   volume.Access
	by    volume.Program
	// isLeft says that the last one who has closed it was ended by a signal, so nobody has said that the content is whole.
	isLeft    atomic.Bool
	heirs     map[*open]int64 // the other writers at that moment, see remember; it belongs to the lock of the tree, as the next one does
	emptied   int64           // how often somebody had emptied the file by then
	isWritten atomic.Bool
	writings  atomic.Int64 // how often
	isClosed  atomic.Bool  // somebody has closed it since it was last written to
	hasCut    atomic.Bool  // see hasTaken
	isAdded   atomic.Bool  // all that was written was added at the end
	isDirect  bool         // the kernel keeps nothing of what goes through it
	file      volume.File
}

var _ interface {
	fs.FileReader
	fs.FileWriter
	fs.FileFlusher
	fs.FileFsyncer
	fs.FileReleaser
} = (*open)(nil)

func accessOf(flags uint32) volume.Access {
	how := volume.Access{
		Write: flags&syscall.O_ACCMODE != syscall.O_RDONLY,
		Empty: flags&syscall.O_TRUNC != 0,
		IsNew: flags&syscall.O_EXCL != 0,
	}
	how.Write = how.Write || how.Empty
	how.Append = how.Write && flags&syscall.O_APPEND != 0
	return how
}

// newOpen makes an open file for go-fuse, and says what the kernel does with it.
func (i *inode) newOpen(f volume.File, how volume.Access, by volume.Program) (*open, uint32) {
	o := &open{inode: i, how: how, by: by, file: f}
	o.isWritten.Store(how.Empty)
	o.isAdded.Store(!how.Empty)
	o.hasCut.Store(how.Empty)
	i.tree.mu.Lock()
	i.tree.open[o] = true
	i.open = append(i.open, o)
	if how.Empty {
		i.empties++
	}
	if how.Write {
		i.wake()
	}
	i.tree.mu.Unlock()
	flags := i.cache(f.Node(), how)
	o.isDirect = flags&fuse.FOPEN_DIRECT_IO != 0
	if !how.Write {
		flags |= fuse.FOPEN_NOFLUSH // no signal ends a program that waits for the answer to its close
	}
	return o, flags
}

func (i *inode) openFor(q *question, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	how, by := accessOf(flags), who(q)
	if how.Empty {
		defer i.isCut(i.tree.writing.view.Now(i.now()).Size)()
	}
	f, err := i.tree.writing.view.OpenFor(q, i.now(), how, by)
	if e := i.tree.answer(q, "open", err); err != nil && e == syscall.ENOENT {
		return nil, 0, syscall.ESTALE // it was there a moment ago; the kernel looks again, and makes a new one if the program wants that
	} else if err != nil {
		return nil, 0, e
	}
	o, is := i.newOpen(f, how, by)
	return o, is, 0
}

// Create implements fs.NodeCreater.
func (i *inode) Create(ctx context.Context, name string, flags uint32, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	w := i.tree.writing
	if w == nil {
		return nil, nil, 0, syscall.EROFS
	}
	i.asked.Store(time.Now().UnixNano())
	q := ask(ctx)
	defer q.close()
	how, by := accessOf(flags), who(ctx)
	how.Mode = cmp.Or(os.FileMode(mode).Perm(), 0o600) // 0 would say that nobody knows it
	f, err := w.view.Create(q, i.now(), name, how, by)
	if err != nil {
		return nil, nil, 0, w.forName(i, name, i.tree.answer(q, "create", err)) // after ESTALE the kernel looks again, and opens what is there by now
	}
	i.changes.Add(1)
	child, number := i.entry(ctx, f.Node(), out)
	o, is := child.newOpen(f, how, by)
	return i.NewInode(ctx, child, number), o, is, 0
}

// Mkdir implements fs.NodeMkdirer.
func (i *inode) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	w := i.tree.writing
	if w == nil {
		return nil, syscall.EROFS
	}
	i.asked.Store(time.Now().UnixNano())
	q := ask(ctx)
	defer q.close()
	// 0 as in Create, and the number of changes goes up also after an error, as in takeAway.
	n, err := w.view.MakeFolder(q, i.now(), name, cmp.Or(os.FileMode(mode).Perm(), 0o700), who(ctx))
	i.changes.Add(1)
	if err != nil {
		return nil, w.forName(i, name, i.tree.answer(q, "make a folder", err))
	}
	child, number := i.entry(ctx, n, out)
	return i.NewInode(ctx, child, number), 0
}

// Unlink implements fs.NodeUnlinker.
func (i *inode) Unlink(ctx context.Context, name string) syscall.Errno {
	e := i.takeAway(ctx, "remove", func(q *question, w volume.Writable, folder volume.Node) error {
		return w.Remove(q, folder, name, who(ctx))
	})
	if e == 0 {
		i.loses(name)
	}
	return e
}

// Rmdir implements fs.NodeRmdirer.
func (i *inode) Rmdir(ctx context.Context, name string) syscall.Errno {
	e := i.takeAway(ctx, "remove a folder", func(q *question, w volume.Writable, folder volume.Node) error {
		return w.RemoveFolder(q, folder, name, who(ctx))
	})
	if e == 0 {
		i.loses(name)
	}
	return e
}

// takeAway is for whatever takes a name out of a folder.
func (i *inode) takeAway(ctx context.Context, what string, how func(q *question, w volume.Writable, folder volume.Node) error) syscall.Errno {
	w := i.tree.writing
	if w == nil {
		return syscall.EROFS
	}
	i.asked.Store(time.Now().UnixNano())
	q := ask(ctx)
	defer q.close()
	err := how(q, w.view, i.now())
	i.changes.Add(1) // also after an error, because it can have happened
	if e := i.tree.answer(q, what, err); err != nil && e == syscall.ESTALE {
		return syscall.EBUSY // the kernel would insist by itself, and what somebody else has saved would be gone
	} else {
		return e
	}
}

// Rename implements fs.NodeRenamer.
func (i *inode) Rename(ctx context.Context, name string, to fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	folder, ok := to.(*inode)
	if !ok || flags&^unix.RENAME_NOREPLACE != 0 {
		return syscall.EINVAL
	}
	folder.asked.Store(time.Now().UnixNano())
	e := i.takeAway(ctx, "rename", func(q *question, w volume.Writable, from volume.Node) error {
		return w.Rename(q, from, name, folder.now(), newName, flags&unix.RENAME_NOREPLACE != 0, who(ctx))
	})
	folder.changes.Add(1)
	if e == 0 && (i != folder || name != newName) {
		folder.loses(newName)
	}
	if child := i.GetChild(name); e == 0 && child != nil {
		// As the server writes it, or nothing in a folder would be found before the next look of the kernel: in an encrypted folder, each way to write
		// a name is another name.
		written := folder.written(newName)
		i.tree.mu.Lock()
		defer i.tree.mu.Unlock()
		child.Operations().(*inode).put(folder, written, path.Join(folder.path(), written))
	}
	return i.tree.writing.forName(folder, newName, e)
}

// forName is for the error about a new name. Servers say in many ways that it is too long for their disk, and some programs know what to do
// about that. In an encrypted folder it is EACCES, and what the queue has done comes without its cause.
func (w *writing) forName(folder *inode, name string, e syscall.Errno) syscall.Errno {
	if (e == syscall.EIO || e == syscall.EACCES) && len(name) > w.view.Longest(folder.now()) {
		return syscall.ENAMETOOLONG
	}
	return e
}

// Setattr implements fs.NodeSetattrer. Owners and the time of a folder are accepted and stay as they are, because tar and cp would fail
// otherwise. So are permissions where the server knows none.
func (i *inode) Setattr(ctx context.Context, h fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	w := i.tree.writing
	if w == nil {
		return syscall.EROFS
	}
	q := ask(ctx)
	defer q.close()
	var err error
	if size, ok := in.GetSize(); ok {
		err = i.cut(q, h, int64(size))
	}
	if at, ok := in.GetMTime(); ok && err == nil && !i.IsDir() {
		if err = i.setTime(q, at); q.Err() == nil && errno(err) == syscall.ESTALE {
			return syscall.EBUSY // as in takeAway: with this time, what somebody else has saved since would look old
		}
	}
	if mode, ok := in.GetMode(); ok && err == nil {
		n := i.now()
		if i.isGone.Load() {
			if n = i.looks(); n.File == i.node.Load().File {
				n.Path = ""
			}
		}
		err = w.view.SetMode(q, n, i.bits(mode), who(ctx))
	}
	if err != nil {
		return i.tree.answer(q, "change", err)
	}
	return i.Getattr(ctx, h, out)
}

// bits are the permissions that a program wants. The group of a folder can do everything in what programs see, see tree.mode. If a program
// says the same, it can have taken that from there and mean only the others. Then the group keeps what it has at the server, or gets as much
// as all others.
func (i *inode) bits(mode uint32) os.FileMode {
	bits := os.FileMode(mode).Perm()
	if i.IsDir() && bits&0o070 == 0o070 {
		bits = bits&^0o070 | (i.tree.writing.view.Now(i.now()).Mode|bits<<3)&0o070
	}
	return bits
}

func (i *inode) cut(q *question, h fs.FileHandle, size int64) (err error) {
	defer i.isCut(i.looks().Size)()
	defer func() {
		if err == nil && size == 0 {
			i.tree.mu.Lock()
			defer i.tree.mu.Unlock()
			i.empties++
		}
	}()
	if o, ok := h.(*open); ok {
		o.writes(false)
		defer o.hasCut.Store(true)
		return o.file.Truncate(q, size)
	}
	// Whoever cuts a path has it open only for that.
	f, err := i.tree.writing.view.OpenFor(q, i.now(), volume.Access{Write: true, Size: &size}, who(q))
	if err != nil {
		return err
	}
	saved := make(chan error, 1)
	go func() {
		defer f.Close()
		saved <- f.Flush()
	}()
	select {
	case err := <-saved:
		return err
	case <-time.After(cutPatience): // the disk needs long for a large file, and the kernel locks it meanwhile
	case <-q.Done():
	}
	return nil // as on every disk, this does not say that it lasts through a failure of the power
}

// cutPatience is how long somebody who has cut a path waits for the disk.
const cutPatience = time.Second

// setTime looks for the open file of the program itself, because the kernel does not say through which one it asks. Some programs that set
// only the time of the last read say the other one as it is.
func (i *inode) setTime(q *question, at time.Time) error {
	now, by := i.looks(), who(q)
	if now.MTime != nil && now.MTime.Equal(at) {
		return nil
	}
	i.tree.mu.Lock()
	all := slices.Clone(i.open)
	i.tree.mu.Unlock()
	for _, o := range all {
		if o.by != by || !o.how.Write {
			continue
		}
		if err := o.file.SetTime(q, at); !errors.Is(err, errors.ErrUnsupported) {
			return err
		}
	}
	if i.isGone.Load() { // something else can have the name by now, and nobody finds this one any more
		return nil
	}
	return i.tree.writing.view.SetTime(q, i.now(), at, by)
}

func (o *open) writes(isAdded bool) {
	o.writings.Add(1)
	o.isWritten.Store(true)
	o.isClosed.Store(false)
	if !isAdded {
		o.isAdded.Store(false)
	}
}

// Read implements fs.FileReader.
func (o *open) Read(ctx context.Context, p []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	o.inode.reads.Add(1)
	defer o.inode.reads.Add(-1)
	from, is := o.file, o.file.Node()
	if is.IsWeak && is.File != o.inode.node.Load().File { // half a file of a killed program, and the kernel would keep it for the good one
		return nil, syscall.EIO
	}
	if is.IsWeak && o.inode.tree.writing.flagsOf(ctx)&fuse.READ_LOCKOWNER == 0 {
		// No program reads here, but the kernel fills its cache for a mapping, and all others get that too. If it were the older content, they
		// would read a mix of both, and the kernel would take its end for the end of the file.
		if f, now := o.inode.current(); now.Version != is.Version {
			if f == nil {
				return nil, syscall.EIO
			}
			from, is = f, now
		}
	}
	if is.IsHere && !o.isDirect {
		defer func() { // see takesTurn
			o.inode.tree.mu.Lock()
			defer o.inode.tree.mu.Unlock()
			o.inode.settled, o.inode.settledFor = time.Now().Add(settles), threadOf(ctx)
		}()
	}
	size := func() int64 { return min(is.Size, from.Node().Size) } // somebody can just be cutting it
	return read(ctx, o.inode.tree, from, p, off, size, o.inode)
}

// Write implements fs.FileWriter.
func (o *open) Write(ctx context.Context, p []byte, off int64) (uint32, syscall.Errno) {
	q := ask(ctx)
	defer q.close()
	o.hasTaken()
	// What comes out of a mapping can come through a file that appends, and belongs to its place all the same.
	flags := o.inode.tree.writing.flagsOf(ctx)
	isAdded := flags&syscall.O_APPEND != 0
	if o.writes(isAdded); isAdded {
		off = volume.AtEnd
	}
	// If it went to another place than the kernel believes, there is nothing to say: before the next read, the kernel asks for the size and
	// the time, which are others then, and forgets the content. To be told that would do harm. It would not take the answer to that question.
	n, _, err := o.file.Write(q, p, off)
	o.inode.hasOther() // and not before, or somebody who only looks at the file meanwhile takes the note away
	if err != nil {
		return 0, o.inode.tree.answer(q, "write", err)
	}
	if o.isDirect && flags&syscall.O_DSYNC != 0 { // for all others, the kernel asks for that after the write, when it has the file no longer locked
		if e := o.saves(ctx, "sync", o.file.Sync, lockedPatience); e != 0 {
			return 0, e
		}
	}
	return uint32(n), 0
}

// Flush implements fs.FileFlusher.
func (o *open) Flush(ctx context.Context) syscall.Errno {
	o.hasTaken()
	isLeft := o.isLeftBy(ctx)
	if isLeft {
		o.remember()
	}
	o.isLeft.Store(isLeft)
	o.isClosed.Store(true)
	if isLeft {
		return 0
	}
	return o.saves(ctx, "close", o.file.Flush, 0)
}

// lockedPatience is how long a program waits for the disk while the kernel locks the file, so that others wait behind it. Tests change it.
var lockedPatience = 30 * time.Second

// saves waits until the disk has a file, but not for longer than the program lives. The work goes on without it. most is how long it waits
// at most, if it is not 0.
func (o *open) saves(ctx context.Context, what string, do func() error, most time.Duration) syscall.Errno {
	saved := make(chan error, 1)
	go func() { saved <- do() }()
	begun := time.Now()
	soon := time.NewTimer(lookAgain)
	defer soon.Stop()
	select {
	case err := <-saved:
		return o.inode.tree.errno(what, err)
	case <-soon.C:
	}
	// A program that ends closes its files, and nobody hears the answer. No signal reaches it there.
	if caller, ok := fuse.FromContext(ctx); ok && isExiting(caller.Pid) {
		return 0
	}
	q := ask(ctx)
	defer q.close()
	q.begun = begun
	var over <-chan time.Time
	if most > 0 {
		timer := time.NewTimer(most)
		defer timer.Stop()
		over = timer.C
	}
	select {
	case err := <-saved:
		return o.inode.tree.errno(what, err)
	case <-q.Done():
		return syscall.EINTR
	case <-over:
		return syscall.ETIMEDOUT
	}
}

// isLeftBy reports whether a program that is ended by a signal closes the file, as the kernel does for it. It has not said that the
// content is whole, and half a file must not take the place of a good one. What was only added at the end leaves the good one in it.
func (o *open) isLeftBy(ctx context.Context) bool {
	caller, ok := fuse.FromContext(ctx)
	return ok && !o.isAdded.Load() && o.isWritten.Load() && isEnded(caller.Pid)
}

// Fsync implements fs.FileFsyncer.
func (o *open) Fsync(ctx context.Context, _ uint32) syscall.Errno {
	return o.saves(ctx, "sync", o.file.Sync, 0)
}

// remember writes down who else is at work on the file when a program is ended: each other writer, with the number of its writes, or -1 if it
// has not closed the file since the last one. The kernel lets go of the file only some time later, and by then, another program can have
// saved it.
func (o *open) remember() {
	o.inode.tree.mu.Lock()
	defer o.inode.tree.mu.Unlock()
	o.isClosed.Store(true) // before the look at the others, or two that are ended at once would each take the other for one that goes on
	o.heirs, o.emptied = map[*open]int64{}, o.inode.empties
	for _, other := range o.inode.open {
		if other == o || !other.isWritten.Load() {
			continue
		} else if !other.isClosed.Load() {
			o.heirs[other] = -1
		} else {
			o.heirs[other] = other.writings.Load()
		}
	}
}

// isTakenOver reports whether somebody has gone on with what an ended program has left, or has begun anew, and says when that is whole. The
// caller holds the lock of the tree.
func (o *open) isTakenOver() bool {
	for heir, writings := range o.heirs {
		if heir.writings.Load() != writings {
			return true
		}
	}
	return o.inode.empties != o.emptied
}

// Release implements fs.FileReleaser. The kernel does not say who was the last one.
func (o *open) Release(context.Context) syscall.Errno {
	beforeRelease(o)
	t := o.inode.tree
	t.mu.Lock()
	isOpen := t.open[o]
	delete(t.open, o)
	o.inode.open = slices.DeleteFunc(o.inode.open, func(other *open) bool { return other == o })
	if o.how.Append {
		o.inode.appended = time.Now()
	}
	t.mu.Unlock()
	switch {
	case !isOpen:
	case o.isLeft.Load():
		o.file.Abandon(o.isHalf)
	default:
		o.file.Close()
	}
	return 0
}

// isHalf reports whether nobody has gone on with what an ended program has left. The core asks for that when it has waited for the disk, and for whoever
// was just at work on the file.
func (o *open) isHalf() bool {
	o.inode.tree.mu.Lock()
	defer o.inode.tree.mu.Unlock()
	for _, other := range o.inode.open {
		if other.isWritten.Load() && !other.isClosed.Load() {
			return false // that one goes on, and says when it is whole
		}
	}
	return !o.isTakenOver()
}

// mountHasGone implements opened. If the kernel has closed the file, it can have gone before it has said so. Otherwise nobody knows whether
// a writer was done.
func (o *open) mountHasGone(isUnmounted bool) {
	o.inode.tree.mu.Lock()
	isLeft := o.isLeft.Load() && !o.isTakenOver()
	o.inode.tree.mu.Unlock()
	if !isUnmounted || isLeft || o.isWritten.Load() && !o.isClosed.Load() {
		o.file.Abandon(nil)
	} else {
		o.file.Close()
	}
}

// beforeRelease is for tests: the kernel says later that it has let go of a file.
var beforeRelease = func(*open) {}

// read answers a read. Every error is the same one, because the kernel does not pass the reason on when it fills its cache.
//
// Where programs can write, i is the file. Then the question is asked once more if it has no answer and there is another content, or if
// somebody makes the file shorter in this moment.
func read(ctx context.Context, t *tree, r volume.Reader, p []byte, off int64, size func() int64, i *inode) (fuse.ReadResult, syscall.Errno) {
	begun, shorts := time.Now(), 0
	for range 100 {
		q := ask(ctx)
		q.begun = begun
		if i != nil {
			q.again = i.wakes()
		}
		n, err := r.ReadAt(q, p, off)
		isRead, wait := err == nil || err == io.EOF, time.Duration(0)
		if i != nil && isRead && n < len(p) {
			wait = i.waitForCut(off + int64(n))
		}
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-q.Done():
			}
		}
		isOver := q.Err() != nil
		q.close()
		if isRead && wait == 0 && (n == len(p) || off+int64(n) >= size()) {
			return fuse.ReadResultData(p[:n]), 0
		}
		select {
		case <-q.again:
			continue
		default:
		}
		switch {
		case isOver && (!isRead || wait > 0):
			return nil, syscall.EINTR
		case wait > 0:
			continue
		case !isRead:
			t.notes("read", err)
			return nil, syscall.EIO
		}
		// The kernel would fill what is missing with zeros. If the file was just cut and written again, it is there now.
		if shorts++; i == nil || shorts > 3 {
			return nil, syscall.EIO
		}
	}
	return nil, syscall.EIO // somebody makes it shorter all the time
}
