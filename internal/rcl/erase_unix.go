//go:build linux || darwin

package rcl

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"golang.org/x/sys/unix"
)

// This file deletes things of this computer for good. os.RemoveAll also empties the disks that are mounted in
// a folder. The walk here goes into a folder only through the open folder above it, never through a path and
// never through a link, and looks at the open folder itself before it touches what is in it. So neither a link
// nor a disk leads it out of the tree, also if somebody changes the tree meanwhile.

const (
	// mostOpen is how many folders of a deep tree are open at the same time, besides the first alwaysOpen.
	// Somebody who takes a thing out of the trash again takes one of these.
	mostOpen   = 128
	alwaysOpen = 16
	// batch is how many names are read at once. Before that, the walk looks whether its folders are still
	// where they were. So whoever moves a folder out of the trash loses at most so many files.
	batch = 100
	// aliveEvery is the time between two signs of life.
	aliveEvery = 200 * time.Millisecond
	// Some disks skip names if others are deleted while a folder is read, so it is read again until nothing
	// was deleted any more. If it is still not empty, it gets a few more tries. See also IsRest: a folder may
	// have some of these from long ago.
	mostTries = 5
	mostRests = 10_000
)

// node is what the system says about one thing.
type node struct {
	disk     uint64 // differs for each mounted disk, see lookAt
	dev, ino uint64
	mode     uint32
	uid      uint32
	size     int64
	mtime    time.Time
}

func (n node) isFolder() bool { return n.mode&unix.S_IFMT == unix.S_IFDIR }

func (n node) isSame(other node) bool {
	return n.disk == other.disk && n.dev == other.dev && n.ino == other.ino
}

// frame is a folder on the way to where the walk is.
type frame struct {
	name  string // on the disk
	fd    int    // -1 while it is closed, because the walk is far below it
	node  node
	dir   *os.File // reads the names, nil between two passes
	names []string // read and not looked at
	stays map[string]bool
	went  bool // this pass has deleted something
	rests int  // that were deleted, see IsRest
	tries int  // to remove the folder
}

func (f *frame) close() {
	f.rewind()
	if f.fd >= 0 {
		_ = unix.Close(f.fd)
		f.fd = -1
	}
}

// rewind lets the next pass read the folder from the start.
func (f *frame) rewind() {
	if f.dir != nil {
		_ = f.dir.Close()
	}
	f.dir, f.names = nil, nil
}

// notInPlace returns the first folder, from the end, that is not in the one before it any more, and why. The
// walk holds the folders and not their names, so it would follow them to wherever somebody moves them.
func notInPlace(frames []frame) (int, error) {
	for i := len(frames) - 1; i > 0; {
		up := 1
		for frames[i-up].fd < 0 { // closed, but the way up from an open one goes through it all the same
			up++
		}
		if above, err := lookAbove(frames[i].fd, up); err == nil && above.isSame(frames[i-up].node) {
			i -= up
			continue
		}
		for n := range up {
			switch above, err := lookAbove(frames[i].fd, n+1); {
			case err != nil:
				return i - n, err
			case above.disk != frames[i-n-1].node.disk:
				return i - n - 1, ErrDisk // which was mounted over it a moment ago
			case !above.isSame(frames[i-n-1].node):
				return i - n, ErrMoved
			}
		}
		i -= up // somebody has put it back
	}
	return -1, nil
}

// mostAbove is how many folders one path goes up. Longer ones would be too long for the system.
const mostAbove = 256

// lookAbove describes the folder that is so many levels above an open one.
func lookAbove(fd, levels int) (node, error) {
	from := fd
	for ; levels > mostAbove; levels -= mostAbove {
		next, err := openAt(from, strings.Repeat("../", mostAbove), toHold)
		if from != fd {
			_ = unix.Close(from)
		}
		if err != nil {
			return node{}, err
		}
		from = next
	}
	n, err := lookAt(from, strings.Repeat("../", levels-1)+"..")
	if from != fd {
		_ = unix.Close(from)
	}
	return n, err
}

// TrashOnDisk is the folder of one operation in a trash of this computer. It stays open, so nothing else is
// ever deleted, whatever happens to its name.
type TrashOnDisk struct {
	b     *Backend
	disk  *local.Fs
	path  string // in the connection
	above string // the folder with the trash, on the disk
	// frames are that folder and those of the trash.
	frames []frame
}

// OpenTrash opens the folder of an operation on the local disk. own is how many of the last names in the path
// belong to the trash, and must not be links. The error is path_not_found if the folder is missing, changed if
// there is something else, and cannot_erase if nobody can tell one disk from another here.
func (b *Backend) OpenTrash(path string, own int) (*TrashOnDisk, error) {
	disk, ok := b.Fs.(*local.Fs)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	names := strings.Split(path, "/")
	names, above := names[len(names)-own:], strings.Join(names[:len(names)-own], "/")
	t := &TrashOnDisk{b: b, disk: disk, path: path, above: pathOnDisk(disk, above)}
	err := t.add(unix.AT_FDCWD, t.above, 0)
	for _, name := range names {
		if err == nil {
			err = t.add(t.fd(), t.onDisk(name), unix.O_NOFOLLOW)
		}
	}
	if err == nil {
		return t, nil
	}
	t.Close()
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, errMissing(disk, path)
	case errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.ELOOP):
		return nil, wire.Errorf(wire.CodeChanged, "there is something else at the place of the folder %q, or a link leads to it", shown(disk, path))
	case errors.Is(err, ErrDisk):
		return nil, wire.Errorf(wire.CodeChanged, "a disk is mounted over the folder %q", shown(disk, path))
	case errors.Is(err, errUnsure):
		return nil, wire.Errorf(wire.CodeCannotErase, "%w", err)
	}
	return nil, mapError(err)
}

// add opens the next folder on the way to the trash. The right to read it is not needed.
func (t *TrashOnDisk) add(parent int, name string, flags int) error {
	fd, err := openAt(parent, name, toHold|flags)
	if err != nil {
		return err
	}
	n, err := nodeOf(fd)
	if last := len(t.frames) - 1; err == nil && last >= 0 && n.disk != t.frames[last].node.disk {
		err = ErrDisk
	}
	t.frames = append(t.frames, frame{name: name, fd: fd, node: n})
	return err
}

// Close closes the folder.
func (t *TrashOnDisk) Close() {
	for i := range t.frames {
		t.frames[i].close()
	}
}

func (t *TrashOnDisk) fd() int { return t.frames[len(t.frames)-1].fd }

func (t *TrashOnDisk) onDisk(name string) string {
	_, encoding := onDisk(t.disk)
	return encoding.FromStandardName(name)
}

// Look describes something in the folder, and a link as a link. The error is path_not_found if there is
// nothing.
func (t *TrashOnDisk) Look(name string) (wire.Entry, error) {
	path := t.path + "/" + name
	n, err := lookAt(t.fd(), t.onDisk(name))
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, unix.ENAMETOOLONG):
		return wire.Entry{}, errMissing(t.disk, path)
	case err != nil:
		return wire.Entry{}, mapError(err)
	}
	entry := withRawPath(wire.Entry{Name: name, Path: path, Kind: wire.Special})
	switch n.mode & unix.S_IFMT {
	case unix.S_IFREG:
		entry.Kind, entry.Size = wire.File, &n.size
	case unix.S_IFDIR:
		entry.Kind = wire.Folder
	case unix.S_IFLNK:
		entry.Kind = wire.Link
	}
	if n.mtime.Unix() != 0 { // as in modTime
		entry.MTime = &n.mtime
	}
	return entry, nil
}

// IsLink reports whether something at a path from the folder is a symbolic link. All above it have to be none.
// Nothing depends on the answer but the list of the trash, so names are enough here.
func (t *TrashOnDisk) IsLink(path string) (bool, error) {
	info, err := os.Lstat(pathOnDisk(t.disk, t.path+"/"+path))
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, unix.ENOTDIR):
		return false, nil
	case err != nil:
		return false, mapError(err)
	}
	return info.Mode()&os.ModeSymlink != 0, nil
}

// Check returns an error unless this is still the folder that its path leads to.
func (t *TrashOnDisk) Check() error {
	fd, err := openAt(unix.AT_FDCWD, t.above, toHold)
	if err == nil {
		var n node
		if n, err = nodeOf(fd); err == nil && !n.isSame(t.frames[0].node) {
			err = ErrMoved
		}
		_ = unix.Close(fd)
	}
	for i := 1; err == nil && i < len(t.frames); i++ {
		var n node
		// By its name: somebody can have moved it to beside its place, and put another one there.
		if n, err = lookAt(t.frames[i-1].fd, t.frames[i].name); err == nil && !n.isSame(t.frames[i].node) {
			err = ErrMoved
		}
	}
	if err != nil {
		return t.errAway(err)
	}
	return nil
}

// Flush returns when the disk has the names that are in the folder now, so that no power failure brings back what was
// deleted. Whoever may delete something need not be allowed to read the folder, but that is needed here. So the
// user gets this right if the folder is his own.
func (t *TrashOnDisk) Flush() error {
	open := func() (int, error) { return openAt(t.fd(), ".", unix.O_RDONLY) }
	fd, err := open()
	if last := len(t.frames) - 1; errors.Is(err, unix.EACCES) && t.Check() == nil {
		if allow(t.frames[last-1].fd, t.frames[last].name, t.frames[last].node.disk) == nil {
			fd, err = open()
		}
	}
	if err == nil {
		err = flushAndClose(os.NewFile(uintptr(fd), t.path))
	}
	if err == nil {
		return nil
	}
	code := errorCode(err)
	if code == wire.CodePathNotFound { // which would say that nothing has happened
		code = wire.CodeRemoteError
	}
	return wire.Errorf(code, "nobody can tell whether the disk has already deleted what was in %q: %w", shown(t.disk, t.path), err)
}

func (t *TrashOnDisk) errAway(err error) error {
	return wire.Errorf(wire.CodeRemoteError, "the folder %q has gone away while things in it were deleted: %w", shown(t.disk, t.path), err)
}

// Erase deletes something in the folder for good, and a folder with everything in it. If another disk is
// mounted anywhere in there, nothing is deleted. Nothing happens if there is nothing with the name.
//
// stays says why something is still there, and partly that a part of it is gone. err ends everything: it is
// about the disk, or the trash itself, or ctx has ended. In all cases the next call goes on. alive gets the
// number of files and folders that are gone since the last time, also if there are none. begins is asked right before
// the first change, and if it is false, nothing happens any more.
func (t *TrashOnDisk) Erase(ctx context.Context, name string, begins func() bool, alive func(things int64)) (partly bool, stays, err error) {
	w := &walk{
		TrashOnDisk: t, ctx: ctx, alive: alive, said: time.Now(),
		frames: slices.Clone(t.frames), remains: &Remains{},
	}
	defer w.close()
	if err := w.areInPlace(); err != nil {
		return false, nil, err
	}
	if n, lookErr := lookAt(t.fd(), t.onDisk(name)); lookErr == nil && n.isFolder() {
		// The system knows its disks also where nobody may look, and the walk those that have another path.
		place, err := t.b.MountIn(t.path + "/" + name)
		if err != nil {
			return false, nil, err
		}
		if place != "" {
			return false, wire.Errorf(wire.CodeInUse, "nothing of %q was deleted, because another disk is mounted at %q; unmount it first", name, place), nil
		}
		w.isDry = true
		if err := w.tree(t.onDisk(name)); err != nil || w.remains.Err() != nil {
			return false, w.remains.Err(), err
		}
		w.isDry = false
	}
	if !begins() {
		return false, nil, cmp.Or(context.Cause(ctx), context.Canceled)
	}
	err = w.tree(t.onDisk(name))
	w.tell()
	return w.gone > 0, w.remains.Err(), err
}

// walk is one call of Erase.
type walk struct {
	*TrashOnDisk
	ctx     context.Context
	alive   func(things int64)
	said    time.Time
	gone    int64
	told    int64
	isDry   bool    // only looks for disks
	frames  []frame // begins with those of TrashOnDisk
	remains *Remains
}

func (w *walk) close() {
	for i := len(w.TrashOnDisk.frames); i < len(w.frames); i++ {
		w.frames[i].close()
	}
}

func (w *walk) tell() {
	w.alive(w.gone - w.told)
	w.told, w.said = w.gone, time.Now()
}

// errStop ends the walk through one thing. What it has to say is in remains.
var errStop = errors.New("stop")

// tree deletes a thing in the trash, or only looks at everything in it.
func (w *walk) tree(name string) error {
	err := w.visit(name)
	for err == nil && len(w.frames) > len(w.TrashOnDisk.frames) {
		err = w.step()
	}
	w.close()
	w.frames = w.frames[:len(w.TrashOnDisk.frames)]
	if err == errStop {
		return nil
	}
	return err
}

func (w *walk) top() *frame { return &w.frames[len(w.frames)-1] }

// shown is the path of the last of some folders, or of something in it, as people write it.
func (w *walk) shown(folders []frame, name string) string {
	_, encoding := onDisk(w.disk)
	path := w.path
	for _, f := range folders[len(w.TrashOnDisk.frames):] {
		path += "/" + encoding.ToStandardName(f.name)
	}
	if name != "" {
		path += "/" + encoding.ToStandardName(name)
	}
	return shown(w.disk, path)
}

// step looks at one name in the folder that the walk is in, or leaves it.
func (w *walk) step() error {
	if w.ctx.Err() != nil {
		return context.Cause(w.ctx)
	}
	if time.Since(w.said) >= aliveEvery {
		w.tell()
	}
	f := w.top()
	if len(f.names) == 0 {
		err := w.areInPlace()
		if err == nil {
			err = f.read()
		}
		if err != nil {
			return w.giveUp(err)
		}
		if len(f.names) == 0 {
			return w.leave()
		}
	}
	name := f.names[0]
	f.names = f.names[1:]
	if f.stays[name] {
		return nil
	}
	return w.visit(name)
}

// areInPlace makes sure that nobody has moved one of the open folders to somewhere else.
func (w *walk) areInPlace() error {
	i, err := notInPlace(w.frames)
	switch {
	case err == nil:
		return nil
	case i < len(w.TrashOnDisk.frames):
		return w.errAway(err)
	case errors.Is(err, ErrMoved), errors.Is(err, ErrDisk):
		w.remains.Add(w.shown(w.frames[:i+1], ""), err)
		return errStop
	}
	return err // nobody may look into the last folder
}

// read reads the next names of a folder.
func (f *frame) read() error {
	if f.dir == nil {
		// Another handle, because to read moves the first one too if it is a copy of it.
		fd, err := openAt(f.fd, ".", unix.O_RDONLY)
		if err != nil {
			return err
		}
		f.dir, f.went = os.NewFile(uintptr(fd), f.name), false
	}
	var err error
	f.names, err = f.dir.Readdirnames(batch)
	if errors.Is(err, io.EOF) || errors.Is(err, os.ErrNotExist) { // somebody else has deleted the folder
		return nil
	}
	return err
}

// visit deletes something in the folder that the walk is in, or goes into it.
func (w *walk) visit(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return w.keep(name, unix.EINVAL)
	}
	f := w.top()
	n, err := lookAt(f.fd, name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return w.keep(name, err)
	case n.disk != f.node.disk:
		return w.keep(name, ErrDisk)
	case n.isFolder():
		if err := w.enter(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return w.keep(name, err)
		}
		return nil
	case w.isDry:
		return nil
	}
	err = unlinkAt(f.fd, name, 0)
	switch {
	case err == nil:
		w.gone++
		if !IsRest(name) {
			f.went = true
		} else if f.rests++; f.rests == mostRests && len(w.frames) > len(w.TrashOnDisk.frames) {
			return w.giveUp(ErrNotEmpty)
		}
		return nil
	case errors.Is(err, os.ErrNotExist):
		return nil
	}
	if n, err := lookAt(f.fd, name); err == nil && n.isFolder() { // since the first look
		f.went = true
		return nil
	}
	return w.keep(name, err)
}

// enter goes into a folder of the one that the walk is in.
func (w *walk) enter(name string) error {
	above := w.top()
	const flags = unix.O_RDONLY | unix.O_NOFOLLOW
	fd, err := openAt(above.fd, name, flags)
	if errors.Is(err, unix.EACCES) && !w.isDry {
		if err := allow(above.fd, name, above.node.disk); err != nil {
			return err
		}
		fd, err = openAt(above.fd, name, flags)
	}
	if err != nil {
		return err
	}
	// Whatever had the name before: this is the folder in which names are deleted.
	n, err := nodeOf(fd)
	if err == nil && n.disk != above.node.disk {
		err = ErrDisk
	}
	if err != nil {
		_ = unix.Close(fd)
		return err
	}
	if !w.isDry && n.mode&0o700 != 0o700 && n.uid == uint32(os.Geteuid()) {
		// The folders of Go modules have the mode 0555, for example. If this fails, the names in it do too.
		_ = again(func() error { return unix.Fchmod(fd, n.mode&0o7777|0o700) })
	}
	if i := len(w.frames) - mostOpen; i >= len(w.TrashOnDisk.frames)+alwaysOpen {
		w.frames[i].close()
	}
	w.frames = append(w.frames, frame{name: name, fd: fd, node: n})
	return nil
}

// leave ends a pass over the folder that the walk is in, and deletes it if it is empty.
func (w *walk) leave() error {
	f := w.top()
	f.rewind()
	switch {
	case w.isDry:
		return w.up(false)
	case f.went:
		return nil
	case len(f.stays) > 0:
		return w.up(true)
	}
	if err := w.reopen(); err != nil {
		return err
	}
	// Somebody can have given the folder another name in the same place, and something else its own.
	above := &w.frames[len(w.frames)-2]
	n, err := lookAt(above.fd, f.name)
	if err == nil && n.isSame(f.node) {
		if err = unlinkAt(above.fd, f.name, unix.AT_REMOVEDIR); err == nil {
			w.gone++
		}
	}
	switch {
	case err == nil, errors.Is(err, os.ErrNotExist):
		return w.up(false)
	case errors.Is(err, unix.ENOTEMPTY), errors.Is(err, unix.EEXIST):
		if f.tries++; f.tries < mostTries {
			return nil
		}
		err = ErrNotEmpty
	}
	return w.giveUp(err)
}

// up goes back to the folder above.
func (w *walk) up(stays bool) error {
	if err := w.reopen(); err != nil {
		return err
	}
	name := w.top().name
	w.top().close()
	w.frames = w.frames[:len(w.frames)-1]
	if stays || w.isDry { // which is not to look at it again if the names of this folder are read once more
		w.top().keep(name)
	} else {
		w.top().went = true
	}
	return nil
}

// reopen opens the folder above the one that the walk is in, if it was closed.
func (w *walk) reopen() error {
	f, above := w.top(), &w.frames[len(w.frames)-2]
	if above.fd >= 0 {
		return nil
	}
	fd, err := openAt(f.fd, "..", unix.O_RDONLY)
	if err == nil {
		var n node
		if n, err = nodeOf(fd); err == nil && !n.isSame(above.node) {
			err = ErrMoved
		}
		if err != nil {
			_ = unix.Close(fd)
		}
	}
	if err != nil {
		w.remains.Add(w.shown(w.frames, ""), err)
		return errStop
	}
	above.fd = fd
	return nil
}

// giveUp leaves the folder that the walk is in where it is.
func (w *walk) giveUp(err error) error {
	switch {
	case err == errStop, errors.As(err, new(*wire.Error)):
		return err
	case endsAll(err):
		return &os.PathError{Op: "delete", Path: w.shown(w.frames, ""), Err: err}
	case !w.isDry:
		w.remains.Add(w.shown(w.frames, ""), err)
	}
	return w.up(true)
}

// keep notes that something in the folder that the walk is in cannot be deleted.
func (w *walk) keep(name string, err error) error {
	switch {
	case endsAll(err):
		return &os.PathError{Op: "delete", Path: w.shown(w.frames, name), Err: err}
	case !w.isDry:
		w.remains.Add(w.shown(w.frames, name), err)
	case errors.Is(err, ErrDisk):
		w.remains.Add(w.shown(w.frames, name), err)
		return errStop
	}
	w.top().keep(name)
	return nil
}

func (f *frame) keep(name string) {
	if f.stays == nil {
		f.stays = make(map[string]bool)
	}
	f.stays[name] = true
}

// endsAll reports whether an error is about the disk and not about one thing on it. EROFS is not: a snapshot
// that nobody can change is a folder like others.
func endsAll(err error) bool {
	for _, known := range []error{
		unix.EIO, unix.ENXIO, unix.ENODEV, unix.ESTALE, unix.ENOSPC, unix.EDQUOT, unix.EMFILE, unix.ENFILE,
		unix.ENOMEM, unix.ENOTCONN, unix.ETIMEDOUT, unix.ESHUTDOWN, errUnsure,
	} {
		if errors.Is(err, known) {
			return true
		}
	}
	return false
}

// errUnsure means that nobody can tell one disk from another.
var errUnsure = errors.New("the system does not say on which disk a folder is")

// openAt opens a folder in an open one.
func openAt(parent int, name string, flags int) (fd int, err error) {
	err = again(func() (err error) {
		fd, err = unix.Openat(parent, name, flags|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		return err
	})
	return fd, err
}

func unlinkAt(parent int, name string, flags int) error {
	return again(func() error { return unix.Unlinkat(parent, name, flags) })
}

// again calls something as long as a signal interrupts it, as the package os does.
func again(call func() error) error {
	for {
		if err := call(); err != unix.EINTR {
			return err
		}
	}
}
