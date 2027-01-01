package rcl

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"golang.org/x/sys/windows"
)

// This file deletes things of this computer for good on Windows, by the rules of erase_unix.go: the walk goes into a folder only through the open
// folder above it, never through a path and never through a link or a junction, and looks at what is open before it changes anything.
//
// Two things are easier here. A thing is deleted through the file that is open and was looked at, and not by its name. And as long as a folder is
// open without the consent that others delete it, nobody can move it, or a folder around it. So nobody can take a folder out of the trash while
// it is being emptied, and the walk need not look for that.
//
// Two things are different. Windows deletes nothing that a program has open without this consent, and people have that in every other folder. If
// something like that is in a folder, all of the folder stays, and not only this file, so that nobody has half of it. And a name can also be the
// short one of something else (THESIS~1.DOC), so what has the name that somebody has chosen has to say its own one.
//
// The mark "read-only" does not keep anything here, as the mode of a file does not elsewhere: every repository of git is full of such files. It
// belongs to a file and not to a name, so a second name of it outside of the trash must not lose it. See remove.
//
// os.Root is not used here: it takes a short name for the thing, goes through links that stay in its folder, and refuses names such as "aux".

const (
	// batch is how many names are read at once.
	batch = 100
	// aliveEvery is the time between two signs of life.
	aliveEvery = 200 * time.Millisecond
	// A folder is read again until nothing was deleted any more. If it is still not empty, it gets a few more tries.
	mostTries = 5
)

// node is what the system says about one thing. For a link, that is the link itself.
type node struct {
	volume     uint64
	id         [16]byte
	attributes uint32
	tag        uint32 // if the thing stands for something else, or a driver keeps it in a way of its own
	isDisk     bool   // another disk is mounted there
	names      uint32 // how many the file has, also outside of the trash
	size       int64
	mtime      time.Time
}

// surrogate is the bit in a tag that says that the thing stands for another one, as links do. The tags without it are for files that are
// packed, or that are in a cloud and come when somebody reads them.
const surrogate = 0x20000000

// packed is the tag of a file of which the system keeps equal parts only once (IO_REPARSE_TAG_DEDUP). Everybody else sees a usual file.
const packed = 0x80000013

func (n node) standsForAnother() bool {
	return n.attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && n.tag&surrogate != 0
}

// isLink is also true for the place of a mounted disk, which every list shows as a link.
func (n node) isLink() bool {
	return n.standsForAnother() && (n.tag == windows.IO_REPARSE_TAG_SYMLINK || n.tag == windows.IO_REPARSE_TAG_MOUNT_POINT)
}

// isFolder is only true for a folder with names of its own.
func (n node) isFolder() bool {
	return n.attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 && !n.standsForAnother()
}

func (n node) isSame(other node) bool { return n.volume == other.volume && n.id == other.id }

// check returns why something can not be deleted as it is.
func (n node) check() error {
	switch {
	case n.isDisk:
		return ErrDisk
	case n.attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 && n.standsForAnother() && !n.isLink():
		return errStrange
	}
	return nil
}

var errStrange = errors.New("this folder stands for something else, and filebridge does not know what")

// frame is a folder on the way to where the walk is.
type frame struct {
	name  string // on the disk
	dir   *os.File
	node  node
	names []string // read and not looked at
	stays map[string]bool
	went  bool // this pass has deleted something
	tries int  // to remove the folder
}

func (f *frame) handle() windows.Handle { return windows.Handle(f.dir.Fd()) }

func (f *frame) keep(name string) {
	if f.stays == nil {
		f.stays = make(map[string]bool)
	}
	f.stays[name] = true
}

// TrashOnDisk is the folder of one operation in a trash of this computer. It stays open, so nothing else is
// ever deleted, whatever happens to its name.
type TrashOnDisk struct {
	disk  *local.Fs
	path  string // in the connection
	above string // the folder with the trash, on the disk
	// frames are that folder and those of the trash.
	frames []frame
}

// OpenTrash opens the folder of an operation on the local disk. own is how many of the last names in the path
// belong to the trash, and must not be links. The error is path_not_found if the folder is missing, and changed if
// there is something else.
func (b *Backend) OpenTrash(path string, own int) (*TrashOnDisk, error) {
	disk, ok := b.Fs.(*local.Fs)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	names := strings.Split(path, "/")
	names, above := names[len(names)-own:], strings.Join(names[:len(names)-own], "/")
	t := &TrashOnDisk{disk: disk, path: path, above: pathOnDisk(disk, above)}
	folder, err := openPath(t.above, toHold, false)
	if err == nil {
		if err = t.add(folder, t.above); err == nil {
			err = checkIsHere(folder)
		}
	}
	for _, name := range names {
		if err == nil {
			if folder, err = openAt(t.handle(), t.onDisk(name), toHold, notToMove); err == nil {
				err = t.add(folder, t.onDisk(name))
			}
		}
	}
	if err == nil {
		return t, nil
	}
	t.Close()
	switch {
	case isMissing(err):
		return nil, errMissing(disk, path)
	case errors.Is(err, errNoFolder):
		return nil, wire.Errorf(wire.CodeChanged, "there is something else at the place of the folder %q, or a link leads to it", shown(disk, path))
	case errors.Is(err, ErrDisk):
		return nil, wire.Errorf(wire.CodeChanged, "a disk is mounted over the folder %q", shown(disk, path))
	case errors.Is(err, errElsewhere):
		return nil, wire.Errorf(wire.CodeCannotErase, "%q %w; delete it with another program", shown(disk, path), err)
	}
	return nil, mapError(err)
}

var (
	errNoFolder = errors.New("it is no folder")
	// errElsewhere is for a drive or a link that leads to a server. That can show a link of its own as the folder to which it leads, as Samba
	// does, and then the walk would empty that one.
	errElsewhere = errors.New("is in a shared folder of another computer, and Windows does not say what is a link there, so filebridge deletes nothing for good in it")
)

// add takes the next folder on the way to the trash.
func (t *TrashOnDisk) add(folder windows.Handle, name string) error {
	n, err := nodeOf(folder)
	switch {
	case err != nil:
	case n.isDisk:
		err = ErrDisk
	case !n.isFolder():
		err = errNoFolder
	}
	t.frames = append(t.frames, frame{name: name, dir: os.NewFile(uintptr(folder), name), node: n})
	return err
}

// Close closes the folder.
func (t *TrashOnDisk) Close() {
	for _, f := range t.frames {
		_ = f.dir.Close()
	}
}

func (t *TrashOnDisk) handle() windows.Handle { return t.frames[len(t.frames)-1].handle() }

func (t *TrashOnDisk) onDisk(name string) string {
	_, encoding := onDisk(t.disk)
	return encoding.FromStandardName(name)
}

// Look describes something in the folder, and a link as a link. The error is path_not_found if there is
// nothing.
func (t *TrashOnDisk) Look(name string) (wire.Entry, error) {
	path := t.path + "/" + name
	n, err := t.find(t.onDisk(name))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return wire.Entry{}, errMissing(t.disk, path)
	case errors.Is(err, ErrOpen):
		return wire.Entry{}, wire.Errorf(wire.CodeInUse, "%q: %w", shown(t.disk, path), err)
	case err != nil:
		return wire.Entry{}, mapError(err)
	}
	entry := withRawPath(wire.Entry{Name: name, Path: path, Kind: wire.File, Size: &n.size})
	switch {
	case n.isLink():
		entry.Kind, entry.Size = wire.Link, nil
	case n.isFolder():
		entry.Kind, entry.Size = wire.Folder, nil
	case n.attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && n.tag != packed: // as in lookOnDisk, where Go decides
		entry.Kind, entry.Size = wire.Special, nil
	}
	if n.mtime.Unix() != 0 { // as in modTime
		entry.MTime = &n.mtime
	}
	return entry, nil
}

// find describes the thing in the folder that has this name itself, and not only as its short one.
func (t *TrashOnDisk) find(name string) (node, error) {
	if !isName(name) {
		return node{}, windows.ERROR_INVALID_NAME
	}
	h, err := openAt(t.handle(), name, windows.FILE_READ_ATTRIBUTES, canBeMoved)
	if err != nil {
		return node{}, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if err := checkName(h, name); err != nil {
		return node{}, err
	}
	return nodeOf(h)
}

// IsLink reports whether something at a path from the folder is a link or a junction. All above it have to be none.
// Nothing depends on the answer but the list of the trash, so names are enough here.
func (t *TrashOnDisk) IsLink(path string) (bool, error) {
	h, err := openPath(pathOnDisk(t.disk, t.path+"/"+path), windows.FILE_READ_ATTRIBUTES, true)
	switch {
	case isMissing(err), errors.Is(err, windows.ERROR_DIRECTORY):
		return false, nil
	case err != nil:
		return false, mapError(err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	n, err := nodeOf(h)
	return err == nil && n.isLink(), mapError(err)
}

// Check returns an error unless this is still the folder that its path leads to.
func (t *TrashOnDisk) Check() error {
	same := func(h windows.Handle, err error, want node) error {
		if err != nil {
			return err
		}
		defer func() { _ = windows.CloseHandle(h) }()
		n, err := nodeOf(h)
		if err == nil && !n.isSame(want) {
			err = ErrMoved
		}
		return err
	}
	h, err := openPath(t.above, windows.FILE_READ_ATTRIBUTES, false)
	err = same(h, err, t.frames[0].node)
	for i := 1; err == nil && i < len(t.frames); i++ {
		h, err = openAt(t.frames[i-1].handle(), t.frames[i].name, windows.FILE_READ_ATTRIBUTES, canBeMoved)
		err = same(h, err, t.frames[i].node)
	}
	if err != nil {
		return wire.Errorf(wire.CodeRemoteError, "the folder %q has gone away while things in it were deleted: %w", shown(t.disk, t.path), err)
	}
	return nil
}

// Flush returns when the disk has the names that are in the folder now, so that no power failure brings back what was
// deleted. Whoever may delete something need not be allowed to make something in the folder, but that is needed here.
func (t *TrashOnDisk) Flush() error {
	h, err := openAt(t.handle(), "", windows.FILE_WRITE_DATA, canBeMoved)
	if err == nil {
		err = windows.FlushFileBuffers(h)
		if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
			err = nil // some file systems, mostly those in a network, have no such call
		}
		err = cmp.Or(err, windows.CloseHandle(h))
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

// Erase deletes something in the folder for good, and a folder with everything in it. If another disk is
// mounted anywhere in there, or if something in there cannot be deleted now, nothing is. Nothing happens if there is nothing with the name.
//
// stays says why something is still there, and partly that a part of it is gone. err ends everything: it is
// about the disk, or the trash itself, or ctx has ended. In all cases the next call goes on. alive gets the
// number of files and folders that are gone since the last time, also if there are none. begins is asked right before
// the first change, and if it is false, nothing happens any more.
func (t *TrashOnDisk) Erase(ctx context.Context, name string, begins func() bool, alive func(things int64)) (partly bool, stays, err error) {
	w := &walk{TrashOnDisk: t, ctx: ctx, alive: alive, said: time.Now(), frames: slices.Clone(t.frames), remains: &Remains{}, isDry: true}
	defer w.close()
	if err := t.Check(); err != nil {
		return false, nil, err
	}
	onDisk := t.onDisk(name)
	switch n, err := t.find(onDisk); {
	case errors.Is(err, os.ErrNotExist):
		return false, nil, nil
	case err != nil:
		return false, nil, err
	default:
		if err := w.tree(onDisk); err != nil {
			return false, nil, err
		}
		if why := w.remains.Err(); why != nil {
			if known := (*wire.Error)(nil); n.isFolder() && errors.As(why, &known) {
				why = wire.Errorf(known.Code, "nothing of %q was deleted: %w", name, reworded{why, known.Message})
			}
			return false, why, nil
		}
	}
	w.isDry = false
	if !begins() {
		return false, nil, cmp.Or(context.Cause(ctx), context.Canceled)
	}
	err = w.tree(onDisk)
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
	isDry   bool    // only looks for what cannot be deleted
	frames  []frame // begins with those of TrashOnDisk
	remains *Remains
}

func (w *walk) close() {
	for _, f := range w.frames[len(w.TrashOnDisk.frames):] {
		_ = f.dir.Close()
	}
	w.frames = w.frames[:len(w.TrashOnDisk.frames)]
}

func (w *walk) tell() {
	w.alive(w.gone - w.told)
	w.told, w.said = w.gone, time.Now()
}

// tree deletes a thing in the trash, or only looks at everything in it.
func (w *walk) tree(name string) error {
	err := w.visit(name)
	for err == nil && len(w.frames) > len(w.TrashOnDisk.frames) {
		err = w.step()
	}
	w.close()
	return err
}

func (w *walk) top() *frame { return &w.frames[len(w.frames)-1] }

// shown is the path of the folder that the walk is in, or of something in it, as people write it.
func (w *walk) shown(name string) string {
	_, encoding := onDisk(w.disk)
	path := w.path
	for _, f := range w.frames[len(w.TrashOnDisk.frames):] {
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
		var err error
		f.names, err = f.dir.Readdirnames(batch)
		if err != nil && !errors.Is(err, io.EOF) {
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

// visit deletes something in the folder that the walk is in, or goes into it.
func (w *walk) visit(name string) error {
	f := w.top()
	if !isName(name) {
		return w.keep(name, windows.ERROR_INVALID_NAME)
	}
	h, err := openAt(f.handle(), name, windows.DELETE|windows.FILE_READ_ATTRIBUTES, canBeMoved)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return w.keep(name, err)
	}
	if len(w.frames) == len(w.TrashOnDisk.frames) { // once more, because somebody can have taken the thing away since find
		err = checkName(h, name)
	}
	var n node
	if err == nil {
		n, err = nodeOf(h)
	}
	if err == nil {
		err = n.check()
	}
	isLate := false
	if err == nil && !n.isFolder() && !w.isDry {
		isLate, err = remove(h, n)
	}
	if err = cmp.Or(err, windows.CloseHandle(h)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	switch {
	case err != nil:
		return w.keep(name, err)
	case n.isFolder():
		return w.enter(name, n)
	case w.isDry:
		return nil
	}
	return w.wentAway(name, isLate)
}

// wentAway counts something that was deleted. isLate says that its name stays until the last program closes it.
func (w *walk) wentAway(name string, isLate bool) error {
	if isLate {
		h, err := openAt(w.top().handle(), name, windows.FILE_READ_ATTRIBUTES, canBeMoved)
		if errors.Is(err, ErrOpen) {
			return w.keep(name, err)
		}
		if err == nil {
			_ = windows.CloseHandle(h) // somebody has made a new one
		}
	}
	w.gone++
	w.top().went = true
	return nil
}

// enter goes into a folder of the one that the walk is in, which was seen a moment ago. From then on, nobody can move it.
func (w *walk) enter(name string, seen node) error {
	h, err := openAt(w.top().handle(), name, toList|windows.DELETE, notToMove)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return w.keep(name, err)
	}
	n, err := nodeOf(h)
	if err == nil && !n.isSame(seen) {
		err = ErrMoved
	}
	if err != nil {
		_ = windows.CloseHandle(h)
		if errors.Is(err, ErrMoved) && len(w.frames) > len(w.TrashOnDisk.frames) {
			w.top().went = true // whatever has the name now is in the way too
			return nil
		}
		return w.keep(name, err)
	}
	w.frames = append(w.frames, frame{name: name, dir: os.NewFile(uintptr(h), name), node: n})
	return nil
}

// leave ends a pass over the folder that the walk is in, and deletes it if it is empty.
func (w *walk) leave() error {
	f := w.top()
	switch {
	case w.isDry:
		return w.up(false)
	case !f.went && len(f.stays) > 0:
		return w.up(true)
	case !f.went:
		isLate, err := remove(f.handle(), f.node)
		if err == nil {
			name := f.name
			_ = f.dir.Close()
			w.frames = w.frames[:len(w.frames)-1]
			return w.wentAway(name, isLate)
		}
		if f.tries++; !errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) {
			return w.giveUp(err)
		} else if f.tries == mostTries {
			return w.giveUp(ErrNotEmpty)
		}
	}
	f.went = false
	if _, err := f.dir.Seek(0, io.SeekStart); err != nil { // so that the next pass reads the folder from the start
		return w.giveUp(err)
	}
	return nil
}

// up goes back to the folder above.
func (w *walk) up(stays bool) error {
	name := w.top().name
	_ = w.top().dir.Close()
	w.frames = w.frames[:len(w.frames)-1]
	if stays {
		w.top().keep(name)
	}
	return nil
}

// giveUp leaves the folder that the walk is in where it is.
func (w *walk) giveUp(err error) error {
	if endsAll(err) {
		return &os.PathError{Op: "delete", Path: w.shown(""), Err: err}
	}
	w.remains.Add(w.shown(""), err)
	return w.up(true)
}

// keep notes that something in the folder that the walk is in cannot be deleted.
func (w *walk) keep(name string, err error) error {
	if endsAll(err) {
		return &os.PathError{Op: "delete", Path: w.shown(name), Err: err}
	}
	w.remains.Add(w.shown(name), err)
	w.top().keep(name)
	return nil
}

// endsAll reports whether an error is about the disk and not about one thing on it.
func endsAll(err error) bool {
	for _, known := range []error{
		windows.ERROR_NOT_READY, windows.ERROR_CRC, windows.ERROR_GEN_FAILURE, windows.ERROR_IO_DEVICE, windows.ERROR_DEVICE_NOT_CONNECTED,
		windows.ERROR_NO_SUCH_DEVICE, windows.ERROR_DEV_NOT_EXIST, windows.ERROR_FILE_INVALID, windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL,
		windows.ERROR_NETNAME_DELETED, windows.ERROR_BAD_NETPATH, windows.ERROR_UNEXP_NET_ERR, windows.ERROR_NETWORK_UNREACHABLE,
		windows.ERROR_SEM_TIMEOUT, windows.ERROR_TOO_MANY_OPEN_FILES, windows.ERROR_NOT_ENOUGH_MEMORY, windows.ERROR_NO_SYSTEM_RESOURCES,
	} {
		if errors.Is(err, known) {
			return true
		}
	}
	return false
}

// isName reports whether a text can only be the name of something in a folder. With a colon it would be a stream of a file.
func isName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\:\x00")
}

const (
	toHold = windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES // the right to read the names is not needed
	toList = toHold | windows.FILE_LIST_DIRECTORY

	// What others may do as long as we have something open. All of them can read and write.
	canBeMoved = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	notToMove  = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
)

// openAt opens something in an open folder, and a link itself. Without a name, it opens the folder once more.
func openAt(parent windows.Handle, name string, access, share uint32) (windows.Handle, error) {
	text, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	attributes := &windows.OBJECT_ATTRIBUTES{RootDirectory: parent, ObjectName: text, Attributes: windows.OBJ_CASE_INSENSITIVE}
	attributes.Length = uint32(unsafe.Sizeof(*attributes))
	var h windows.Handle
	err = windows.NtCreateFile(&h, access|windows.SYNCHRONIZE, attributes, &windows.IO_STATUS_BLOCK{}, nil, 0, share, windows.FILE_OPEN,
		windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return 0, usualError(err)
	}
	return h, nil
}

// openPath is openAt for a full path. Only the last name of it can be a link that is not followed.
func openPath(path string, access uint32, isItself bool) (windows.Handle, error) {
	if len(filepath.VolumeName(path)) == 2 { // or a long path would not do, and a dot at the end would be lost
		path = `\\?\` + path
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	flags := uint32(windows.FILE_FLAG_BACKUP_SEMANTICS)
	if isItself {
		flags |= windows.FILE_FLAG_OPEN_REPARSE_POINT
	}
	return windows.CreateFile(name, access|windows.SYNCHRONIZE, canBeMoved, nil, windows.OPEN_EXISTING, flags, 0)
}

// usualError gives an error of the inner calls of Windows the number that programs know, and a name if people have to know more.
func usualError(err error) error {
	status, ok := err.(windows.NTStatus)
	switch {
	case !ok:
		return err
	case status == windows.STATUS_SHARING_VIOLATION, status == windows.STATUS_DELETE_PENDING, status == windows.STATUS_CANNOT_DELETE:
		return ErrOpen // the last one if it is a program that runs, because what is marked as read-only does not come this far
	}
	return status.Errno()
}

// nodeOf describes something open.
func nodeOf(h windows.Handle) (n node, err error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return node{}, err
	}
	n = node{
		volume: uint64(info.VolumeSerialNumber), attributes: info.FileAttributes, names: info.NumberOfLinks,
		size: int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow), mtime: time.Unix(0, info.LastWriteTime.Nanoseconds()).UTC(),
	}
	binary.LittleEndian.PutUint64(n.id[:], uint64(info.FileIndexHigh)<<32|uint64(info.FileIndexLow))
	var long struct {
		volume uint64
		id     [16]byte
	}
	// ReFS has longer numbers, and FAT has only the short ones.
	if windows.GetFileInformationByHandleEx(h, windows.FileIdInfo, (*byte)(unsafe.Pointer(&long)), uint32(unsafe.Sizeof(long))) == nil {
		n.volume, n.id = long.volume, long.id
	}
	if n.attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		return n, nil
	}
	var tag struct{ attributes, tag uint32 }
	if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag))); err != nil {
		return node{}, err
	}
	if n.tag = tag.tag; n.tag == windows.IO_REPARSE_TAG_MOUNT_POINT {
		n.isDisk, err = leadsToDisk(h)
	}
	return n, err
}

// leadsToDisk reports whether a junction leads to a whole disk and not to a folder. mountvol makes such ones, and the management of the disks.
func leadsToDisk(h windows.Handle) (bool, error) {
	buffer := make([]byte, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	var size uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &buffer[0], uint32(len(buffer)), &size, nil); err != nil {
		return false, err
	}
	return isWholeDisk(targetOfJunction(buffer[:size])), nil
}

// checkName returns an error as if there was nothing, unless what is open has this name itself.
func checkName(h windows.Handle, name string) error {
	path, err := pathOf(h)
	if err == nil && !strings.EqualFold(filepath.Base(path), name) {
		err = windows.ERROR_FILE_NOT_FOUND
	}
	return err
}

// checkIsHere returns errElsewhere if what is open is not on a disk of this computer.
func checkIsHere(h windows.Handle) error {
	path, err := pathOf(h)
	if err == nil && strings.HasPrefix(strings.ToUpper(path), `\\?\UNC\`) {
		err = errElsewhere
	}
	return err
}

// pathOf returns the full path of something open, with its own names and without links.
func pathOf(h windows.Handle) (string, error) {
	text := make([]uint16, windows.MAX_LONG_PATH)
	const withLetter, withNumber = 0, 1 // VOLUME_NAME_DOS, and VOLUME_NAME_GUID for a disk that has no letter
	n, err := windows.GetFinalPathNameByHandle(h, &text[0], uint32(len(text)), withLetter)
	if err != nil {
		n, err = windows.GetFinalPathNameByHandle(h, &text[0], uint32(len(text)), withNumber)
	}
	switch {
	case err != nil:
		return "", err
	case int(n) >= len(text):
		return "", windows.ERROR_FILENAME_EXCED_RANGE
	}
	return windows.UTF16ToString(text[:n]), nil
}

// remove deletes what is open: a file, a link itself or an empty folder. The name is free at once, also if a program has the file open and has
// agreed that others may delete it. isLate says that the disk or an old Windows cannot do that. Then the name stays until the last one closes
// the file.
//
// The system leaves the mark "read-only" out of account if it is told so, and changes nothing about it. Where it does not know that, the mark has
// to go first, and then a file with a second name stays: that can be outside of the trash, and would lose the mark too.
func remove(h windows.Handle, n node) (isLate bool, err error) {
	set := func(class uint32, value *uint32, size uintptr) error {
		return usualError(windows.NtSetInformationFile(h, &windows.IO_STATUS_BLOCK{}, (*byte)(unsafe.Pointer(value)), uint32(size), class))
	}
	flags := uint32(windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS | windows.FILE_DISPOSITION_IGNORE_READONLY_ATTRIBUTE)
	if err = windows.ERROR_NOT_SUPPORTED; !isOldDisk {
		err = set(windows.FileDispositionInformationEx, &flags, unsafe.Sizeof(flags))
	}
	if !errors.Is(err, windows.ERROR_INVALID_PARAMETER) && !errors.Is(err, windows.ERROR_NOT_SUPPORTED) && !errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
		return false, err
	}
	isMarked := n.attributes&windows.FILE_ATTRIBUTE_READONLY != 0
	switch {
	case isMarked && n.names > 1:
		return false, ErrReadOnly
	case isMarked:
		if err := mark(h, n.attributes&^windows.FILE_ATTRIBUTE_READONLY); err != nil {
			return false, err
		}
	}
	yes := uint32(1)
	if err = set(windows.FileDispositionInformation, &yes, 1); err != nil && isMarked {
		_ = mark(h, n.attributes) // it stays, and somebody can put it back
	}
	return true, err
}

// isOldDisk is for tests: every disk is one that knows only the first way to delete, as FAT32 and exFAT are.
var isOldDisk bool

// mark gives what is open these attributes.
func mark(h windows.Handle, attributes uint32) error {
	again, err := openAt(h, "", windows.FILE_WRITE_ATTRIBUTES, canBeMoved)
	if err != nil {
		return err
	}
	basic := struct { // FILE_BASIC_INFO, in which 0 leaves a time as it is, and also the attributes
		times      [4]int64
		attributes uint32
	}{attributes: cmp.Or(attributes, windows.FILE_ATTRIBUTE_NORMAL)}
	err = windows.SetFileInformationByHandle(again, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
	return cmp.Or(err, windows.CloseHandle(again))
}
