package winfspfront

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"slices"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// opened is a file or a folder that a program has open.
type opened struct {
	node    volume.Node   // the lock of mounted guards that of a file without a reader
	path    string        // as the folders have it, such as \docs\a.txt
	key     string        // the folded path of a file, for mounted.files
	reader  volume.Reader // of a file whose content somebody may want
	names   *names        // of a folder, as they were at the open
	program uint32
}

// shows are the mounts, by the file system of WinFsp to which they belong. Windows makes only a small number of doors into a Go program, and
// they are never given back, so all mounts share them.
var shows sync.Map // of uintptr and *mounted

func of(fs uintptr) *mounted {
	m, _ := shows.Load(fs)
	is, _ := m.(*mounted)
	return is
}

var doors = sync.OnceValue(func() *operations {
	refuses := windows.NewCallback(refuse)
	return &operations{
		opGetVolumeInfo: windows.NewCallback(getVolumeInfo), opGetSecurityByName: windows.NewCallback(getSecurityByName), opOpen: windows.NewCallback(open),
		opCleanup: windows.NewCallback(cleanup), opClose: windows.NewCallback(closes), opRead: windows.NewCallback(read),
		opGetFileInfo: windows.NewCallback(getFileInfo), opGetSecurity: windows.NewCallback(getSecurity),
		opReadDirectory: windows.NewCallback(readDirectory), opStopped: windows.NewCallback(stopped),
		// Without these, a program that deletes a file hears no error, and the file stays.
		opCreate: refuses, opOverwrite: refuses, opWrite: refuses, opSetBasicInfo: refuses, opSetFileSize: refuses, opCanDelete: refuses, opSetDelete: refuses,
		opRename: refuses, opSetSecurity: refuses,
	}
})

// refuse is for everything that would change something. Whoever calls it takes its own arguments away again, on all processors that filebridge is
// made for, so it needs no more than the first one.
func refuse(uintptr) uintptr { return answers(windows.STATUS_MEDIA_WRITE_PROTECTED) }

// answers turns an error into what WinFsp wants to have. A mount that has ended has no answers any more.
func answers(s windows.NTStatus) uintptr { return uintptr(uint32(s)) }

const gone = windows.STATUS_DEVICE_NOT_CONNECTED

// within is for one call of a program, which nobody can end while it waits: the driver cannot take back what it has given to the front. The core gives
// up after 30 seconds by itself, but a call in a line can wait for longer.
func (m *mounted) within() (context.Context, context.CancelFunc) {
	return context.WithTimeout(m.ctx, waits)
}

func getVolumeInfo(fs uintptr, out *volumeInfo) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	const unknown = 1 << 50 // programs take 0 for a full disk
	ctx, cancel := m.within()
	defer cancel()
	space := m.tree.view.Space(ctx)
	*out = volumeInfo{Total: unknown, Free: unknown}
	if space.Total != nil {
		out.Total = uint64(*space.Total)
		out.Free = min(out.Free, out.Total)
	}
	if space.Free != nil {
		out.Free = uint64(*space.Free)
		out.Total = max(out.Total, out.Free)
	}
	label := windows.StringToUTF16(m.name)
	out.LabelLength = uint16(2 * copy(out.Label[:], label[:len(label)-1]))
	return 0
}

// isItself reports whether the engine asks its own drive, which is an error in the engine. If it was killed while it waits there, only itself could
// answer, so it would never end, and everybody who touches the drive would wait too.
func (m *mounted) isItself() (pid uint32, is bool) {
	id, _, _ := m.library.processID.Call() // of the program that asks
	if is = uint32(id) == m.front.self; is {
		m.front.log.Error("the engine has asked its own drive", "volume", m.volume)
	}
	return uint32(id), is
}

// getSecurityByName comes before each open. WinFsp compares what it says with the user who asks, also if that is somebody else.
func getSecurityByName(fs uintptr, path *uint16, attributes *uint32, descriptor *byte, size *uintptr) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	if _, isItself := m.isItself(); isItself {
		return answers(windows.STATUS_ACCESS_DENIED)
	}
	ctx, cancel := m.within()
	defer cancel()
	n, _, isBelow, err := m.tree.look(ctx, windows.UTF16PtrToString(path))
	if err != nil {
		if who := m.library.asker(); who != nil && !who.Equals(m.user) { // he would find out which names the server has
			return answers(windows.STATUS_ACCESS_DENIED)
		}
		return answers(notFound(err, isBelow))
	}
	if attributes != nil {
		*attributes = attributesOf(n)
	}
	return answers(m.security(n, m.library.wantsAll(), descriptor, size))
}

// notFound tells a missing file from one in a missing folder, because programs that make folders ask for that.
func notFound(err error, isBelow bool) windows.NTStatus {
	if s := statusOf(err); s != windows.STATUS_OBJECT_NAME_NOT_FOUND || !isBelow {
		return s
	}
	return windows.STATUS_OBJECT_PATH_NOT_FOUND
}

func (m *mounted) security(n volume.Node, onlyToRead bool, descriptor *byte, size *uintptr) windows.NTStatus {
	if size == nil {
		return windows.STATUS_SUCCESS
	}
	is, toRead := m.fileSecurity, m.readFile
	if n.Kind == wire.Folder {
		is, toRead = m.folderSecurity, m.readFolder
	}
	if onlyToRead {
		is = toRead
	}
	room := *size
	*size = uintptr(len(is))
	if room < uintptr(len(is)) {
		return windows.STATUS_BUFFER_OVERFLOW
	}
	if descriptor != nil {
		copy(unsafe.Slice(descriptor, room), is)
	}
	return windows.STATUS_SUCCESS
}

// open is for files and folders.
//
// The list of a folder is taken here, and an error of it is one of the open, also if only something in it is missing. What comes later goes to
// programs that have begun with a list, and many of them do not look at the end of it.
func open(fs uintptr, path *uint16, _ uint32, access uint32, file *uintptr, info *openInfo) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	// The driver refuses only what makes a file. A program that writes into its memory of a file would hear nothing later.
	const changes = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.DELETE
	if access&changes != 0 {
		return answers(windows.STATUS_MEDIA_WRITE_PROTECTED)
	}
	at := windows.UTF16PtrToString(path)
	pid, isItself := m.isItself()
	if isItself {
		return answers(windows.STATUS_ACCESS_DENIED)
	}
	o, isBelow, err := m.opens(at, access, pid)
	if err != nil {
		if s := notFound(err, isBelow); s != windows.STATUS_OBJECT_NAME_NOT_FOUND && s != windows.STATUS_OBJECT_PATH_NOT_FOUND {
			m.front.log.Debug("a program could not open something in a volume", "volume", m.volume, "path", at, "error", err)
		}
		return answers(notFound(err, isBelow))
	}
	info.fileInfo = m.infoOf(o.node)
	info.says(o.path)
	*file = m.keep(o)
	if o.reader != nil && !m.makesRoom(o) {
		m.drop(*file)
		o.reader.Close()
		m.front.log.Debug("a program has to wait for another one that has an older version of the file open", "volume", m.volume, "path", at)
		return answers(windows.STATUS_SHARING_VIOLATION)
	}
	return 0
}

func (m *mounted) opens(at string, access, pid uint32) (o *opened, isBelow bool, err error) {
	ctx, cancel := m.within()
	defer cancel()
	for try := 0; ; try++ {
		n, real, isBelow, err := m.tree.look(ctx, at)
		if err != nil {
			return nil, isBelow, err
		}
		o = &opened{node: n, path: real, program: pid}
		if access&windows.FILE_READ_DATA == 0 { // which is the right to list a folder too
			return o, false, nil
		}
		if n.Kind == wire.Folder {
			o.names = m.tree.list(ctx, n)
			return o, false, o.names.err
		}
		o.reader, err = m.tree.view.Open(ctx, n)
		if err == nil {
			if v, isNoter := m.tree.view.(volume.Noter); isNoter {
				v.Opened(ctx, n, o.reader, volume.Program{PID: int(pid)})
			}
			return o, false, nil
		}
		// The file has changed since the list, or it is one of which nobody knew the size. Whoever looks again gets the new one.
		if wire.CodeOf(err) != wire.CodeChanged || try == 2 {
			return nil, false, err
		}
		m.tree.forgets(folderOf(n.Path))
	}
}

// makesRoom is for an open that wants to read, and returns whether it can. For Windows, all that have one path open have one file, and it gives them the
// same memory if they map it. As long as somebody has an older version there, a program that maps the new one would find the old content, and no error.
//
// So Windows is asked to give back what no program uses any more. It keeps that long after the program has closed the file. If somebody still has the old
// version then, the new one cannot be opened, as if that program had locked it: nobody can see from here whether it is in his memory.
func (m *mounted) makesRoom(o *opened) bool {
	isHeld := func() (byOther, isWeak bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, other := range m.files[o.key] {
			if other == o || other.reader == nil {
				continue
			}
			byOther = byOther || other.node.File != o.node.File
			isWeak = isWeak || o.node.IsWeak // then nobody can say whether they are the same
		}
		return byOther, isWeak
	}
	byOther, isWeak := isHeld()
	if !byOther && !isWeak {
		return true
	}
	m.telling.Lock()
	m.library.hasChanged(m.fs, o.path)
	m.telling.Unlock()
	for end := time.Now().Add(leavesFor); byOther; byOther, _ = isHeld() {
		if time.Now().After(end) || m.ctx.Err() != nil {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

func cleanup(uintptr, uintptr, *uint16, uint32) uintptr { return 0 } // it is for deletions

func closes(fs, file uintptr) uintptr {
	if m := of(fs); m != nil {
		if o := m.drop(file); o != nil && o.reader != nil {
			o.reader.Close()
		}
	}
	return 0
}

func read(fs, file uintptr, buffer *byte, off uint64, length uint32, done *uint32) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	o := m.get(file)
	if o == nil || o.reader == nil {
		return answers(windows.STATUS_INVALID_DEVICE_REQUEST)
	}
	if off >= uint64(o.node.Size) {
		return answers(windows.STATUS_END_OF_FILE)
	}
	want := int(min(uint64(length), uint64(o.node.Size)-off))
	ctx, cancel := m.within()
	defer cancel()
	n, err := o.reader.ReadAt(ctx, unsafe.Slice(buffer, want), int64(off))
	if n < want && (err == nil || err == io.EOF) { // a program would take it for the end of the file
		err = wire.Errorf(wire.CodeRemoteError, "%s ends too early", o.node.Path)
	}
	if err != nil && n < want {
		m.front.log.Debug("a program could not read a file in a volume", "volume", m.volume, "path", o.node.Path, "error", err)
		return answers(statusOf(err))
	}
	*done = uint32(n)
	return 0
}

func getFileInfo(fs, file uintptr, info *fileInfo) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	n, isThere := m.node(file)
	if !isThere {
		return answers(windows.STATUS_INVALID_DEVICE_REQUEST)
	}
	*info = m.infoOf(n)
	return 0
}

func getSecurity(fs, file uintptr, descriptor *byte, size *uintptr) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	n, isThere := m.node(file)
	if !isThere {
		return answers(windows.STATUS_INVALID_DEVICE_REQUEST)
	}
	return answers(m.security(n, false, descriptor, size))
}

// readDirectory gives out the names from the open. So a list never changes in the middle, and never ends early because the server has gone.
func readDirectory(fs, file uintptr, _ *uint16, marker *uint16, buffer *byte, length uint32, done *uint32) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	o := m.get(file)
	if o == nil || o.names == nil {
		return answers(windows.STATUS_INVALID_DEVICE_REQUEST)
	}
	from := ""
	if marker != nil {
		from = windows.UTF16PtrToString(marker)
	}
	adds := func(name string, n volume.Node) bool {
		var d dirInfo
		text := windows.StringToUTF16(name)
		k := copy(d.Name[:], text[:len(text)-1]) // it fits, see isPossible
		d.Size, d.Info = uint16(dirInfoSize+2*k), m.infoOf(n)
		r, _, _ := m.library.addDirInfo.Call(uintptr(unsafe.Pointer(&d)), uintptr(unsafe.Pointer(buffer)), uintptr(length), uintptr(unsafe.Pointer(done)))
		return byte(r) != 0
	}
	if o.node.Path != "" { // Windows wants them in every folder but the first
		if from == "" && !adds(".", o.node) {
			return 0
		}
		if (from == "" || from == ".") && !adds("..", o.node) {
			return 0
		}
		if from == "." || from == ".." {
			from = ""
		}
	}
	for _, item := range o.names.after(from) {
		if !adds(item.Name, item.Node) {
			return 0
		}
	}
	m.library.addDirInfo.Call(0, uintptr(unsafe.Pointer(buffer)), uintptr(length), uintptr(unsafe.Pointer(done))) // that was all
	return 0
}

func stopped(fs uintptr, _ uintptr) uintptr {
	if m := of(fs); m != nil {
		go m.isGone() // this thread belongs to what has to end
	}
	return 0
}

func attributesOf(n volume.Node) uint32 {
	if n.Kind == wire.Folder {
		return windows.FILE_ATTRIBUTE_DIRECTORY
	}
	return windows.FILE_ATTRIBUTE_NORMAL // read-only would go into every copy
}

// unknownTime is what programs see if the server does not say the time of a file, as on Linux: with the current time, each of them would
// believe that the file has changed.
var unknownTime = time.Unix(0, 0)

func (m *mounted) infoOf(n volume.Node) fileInfo {
	at := ticks(*cmp.Or(n.MTime, &unknownTime))
	sum := sha256.Sum256([]byte(m.volume + "\x00" + n.File))
	return fileInfo{Attributes: attributesOf(n), FileSize: uint64(n.Size), AllocationSize: (uint64(n.Size) + unit - 1) / unit * unit,
		CreationTime: at, LastAccessTime: at, LastWriteTime: at, ChangeTime: at, Index: binary.LittleEndian.Uint64(sum[:])}
}

func (m *mounted) keep(o *opened) uintptr {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o.node.Kind == wire.File {
		o.key = folded(o.path)
		for _, other := range m.files[o.key] { // whoever only asks for the size and the time gets those of the new version
			if other.reader == nil {
				other.node = o.node
			}
		}
		m.files[o.key] = append(m.files[o.key], o)
	}
	m.last++
	m.open[m.last] = o
	return m.last
}

// node is what is open, as far as anybody asks for more than its content.
func (m *mounted) node(file uintptr) (n volume.Node, isThere bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o := m.open[file]; o != nil {
		return o.node, true
	}
	return volume.Node{}, false
}

func (m *mounted) get(file uintptr) *opened {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.open[file]
}

func (m *mounted) drop(file uintptr) *opened {
	m.mu.Lock()
	defer m.mu.Unlock()
	o := m.open[file]
	delete(m.open, file)
	if o != nil && o.key != "" {
		if left := slices.DeleteFunc(m.files[o.key], func(other *opened) bool { return other == o }); len(left) > 0 {
			m.files[o.key] = left
		} else {
			delete(m.files, o.key)
		}
	}
	return o
}

// users are the programs that have something open, or in their memory. Windows can keep the memory of a file for long after the end of its program, and
// closes comes only after that. So whoever has ended does not count.
func (m *mounted) users() (all []wire.Program) {
	m.mu.Lock()
	defer m.mu.Unlock()
	isKnown := map[uint32]bool{}
	for _, o := range m.open {
		if isKnown[o.program] {
			continue
		}
		isKnown[o.program] = true
		if !hasEnded(o.program) {
			all = append(all, wire.Program{PID: int(o.program), Name: programOf(o.program)})
		}
	}
	slices.SortFunc(all, func(a, b wire.Program) int { return cmp.Compare(a.PID, b.PID) })
	return all
}
