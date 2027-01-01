package winfspfront

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// shows are the mounts, by the file system of WinFsp to which they belong. Windows makes only a small number of doors into a Go program, and
// they are never given back, so all mounts share them.
var shows sync.Map // of uintptr and *mounted

func of(fs uintptr) *mounted {
	m, _ := shows.Load(fs)
	is, _ := m.(*mounted)
	return is
}

var doors = sync.OnceValue(func() *operations {
	// Without those that change something, a program that deletes a file where it can only read hears no error, and the file stays.
	return &operations{
		opGetVolumeInfo: windows.NewCallback(getVolumeInfo), opGetSecurityByName: windows.NewCallback(getSecurityByName), opOpen: windows.NewCallback(open),
		opCleanup: windows.NewCallback(cleanup), opClose: windows.NewCallback(closes), opRead: windows.NewCallback(read),
		opGetFileInfo: windows.NewCallback(getFileInfo), opGetSecurity: windows.NewCallback(getSecurity),
		opReadDirectory: windows.NewCallback(readDirectory), opStopped: windows.NewCallback(stopped),
		opCreate: windows.NewCallback(create), opOverwrite: windows.NewCallback(overwrite), opWrite: windows.NewCallback(write), opFlush: windows.NewCallback(flush),
		opSetBasicInfo: windows.NewCallback(setBasicInfo), opSetFileSize: windows.NewCallback(setFileSize), opSetDelete: windows.NewCallback(setDelete),
		opRename: windows.NewCallback(rename), opSetSecurity: windows.NewCallback(setSecurity),
	}
})

// answers turns an error into what WinFsp wants to have. A mount that has ended has no answers any more.
func answers(s windows.NTStatus) uintptr { return uintptr(uint32(s)) }

const gone = windows.STATUS_DEVICE_NOT_CONNECTED

// says answers a call, and tells a test of it.
func (m *mounted) says(s windows.NTStatus, call string, about ...any) uintptr {
	if m.front.heard != nil {
		text := "ok"
		if s != windows.STATUS_SUCCESS {
			text = s.Error()
		}
		m.front.heard(fmt.Sprintf(call, about...) + ": " + text)
	}
	return answers(s)
}

// toChange is for a call that changes something with an open file. It returns nil if there is nothing to change, and what to answer then.
func toChange(fs, file uintptr) (*mounted, *opened, windows.NTStatus) {
	m := of(fs)
	if m == nil {
		return nil, nil, gone
	}
	if m.writes == nil {
		return m, nil, windows.STATUS_MEDIA_WRITE_PROTECTED
	}
	o := m.get(file)
	if o == nil {
		return m, nil, windows.STATUS_INVALID_DEVICE_REQUEST
	}
	return m, o, windows.STATUS_SUCCESS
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
	if m.writes != nil { // programs that ask before they copy believe it
		out.Free = min(out.Free, uint64(max(m.writes.Room(), 0)))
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
	n, _, isBelow, err := m.look(ctx, windows.UTF16PtrToString(path))
	if err != nil {
		if who := m.library.asker(); who != nil && !who.Equals(m.user) { // he would find out which names the server has
			return answers(windows.STATUS_ACCESS_DENIED)
		}
		return answers(notFound(err, isBelow))
	}
	if attributes != nil {
		*attributes = attributesOf(n)
	}
	return answers(m.security(n, m.writes == nil && m.library.wantsAll(), descriptor, size))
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

// open is for files and folders that are there. One that a program wants to empty is only emptied by overwrite.
func open(fs uintptr, path *uint16, options uint32, access uint32, file *uintptr, info *openInfo) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	// The driver refuses only what makes a file. A program that writes into its memory of a file would hear nothing later.
	const change = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.DELETE | windows.FILE_WRITE_ATTRIBUTES
	switch isChange := access&change != 0; {
	case m.writes == nil && access&change&^windows.FILE_WRITE_ATTRIBUTES != 0:
		return answers(windows.STATUS_MEDIA_WRITE_PROTECTED)
	case m.writes != nil && isChange && !m.isOurs():
		return answers(windows.STATUS_ACCESS_DENIED)
	}
	return m.gives("open", (*programs).opens, path, options, access, file, info)
}

// create is for new files and folders. Who else may use one at the server is what he may do with every new file there: programs of Windows say nothing of that
// but in lists that mean only people of this computer.
func create(fs uintptr, path *uint16, options, access, _ uint32, _ *byte, _ uint64, file *uintptr, info *openInfo) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	if m.writes == nil {
		return answers(windows.STATUS_MEDIA_WRITE_PROTECTED)
	}
	if !m.isOurs() {
		return answers(windows.STATUS_ACCESS_DENIED)
	}
	return m.gives("create", (*programs).creates, path, options, access, file, info)
}

// isOurs reports whether it is this user who asks. The driver has looked at the access list before, but not for an administrator whose program uses the rights
// for backups: that one can read here, as on every disk of this computer, and may change nothing at the server.
func (m *mounted) isOurs() bool {
	who := m.library.asker()
	return who != nil && who.Equals(m.user)
}

// gives answers an open or a new file.
func (m *mounted) gives(what string, how func(*programs, question) (*opened, bool, error), path *uint16, options, access uint32, file *uintptr, info *openInfo) uintptr {
	pid, isItself := m.isItself()
	if isItself {
		return answers(windows.STATUS_ACCESS_DENIED)
	}
	q := question{at: windows.UTF16PtrToString(path), access: access, options: options, by: programFrom(pid)}
	if r := m.library.opening(); r != nil {
		q.shares = r.ShareAccess
	}
	says := func(s windows.NTStatus) uintptr {
		return m.says(s, "%s %s by %d for %#x, options %#x", what, q.at, pid, access, options)
	}
	o, isBelow, err := how(m.programs, q)
	if err != nil {
		q.by.leaves()
		s := notFound(err, isBelow)
		if s != windows.STATUS_OBJECT_NAME_NOT_FOUND && s != windows.STATUS_OBJECT_PATH_NOT_FOUND {
			m.front.log.Debug("a program could not open something in a volume", "volume", m.volume, "path", q.at, "error", err)
		}
		return says(s)
	}
	o.access, o.shares = q.access, q.shares
	key := m.keep(o, q.at)
	if o.wantsContent() && !m.makesRoom(o) {
		m.closes(key)
		m.front.log.Debug("a program has to wait for another one that has an older version of the file open", "volume", m.volume, "path", q.at)
		return says(windows.STATUS_SHARING_VIOLATION)
	}
	if options&windows.FILE_DELETE_ON_CLOSE != 0 && m.writes != nil {
		if err := m.marks(o); err != nil {
			m.closes(key)
			return says(statusOf(err))
		}
	}
	info.fileInfo = m.infoOf(m.now(o))
	info.says(o.path)
	*file = key
	return says(windows.STATUS_SUCCESS)
}

// overwrite empties a file that a program has just opened, as soon as nobody else can have locked it any more. After an error, WinFsp closes it.
func overwrite(fs, file uintptr, _ uint32, _ uint8, _ uint64, info *fileInfo) uintptr {
	m, o, s := toChange(fs, file)
	if o == nil {
		return answers(s)
	}
	if err := m.overwrites(o); err != nil {
		return m.says(statusOf(err), "overwrite %s", o.path)
	}
	*info = m.infoOf(m.now(o))
	return m.says(windows.STATUS_SUCCESS, "overwrite %s", o.path)
}

// cleanup is for the last handle of an open file.
func cleanup(fs, file uintptr, _ *uint16, flags uint32) uintptr {
	const isDeleted = 1
	m := of(fs)
	if m == nil || m.writes == nil {
		return 0
	}
	if o := m.get(file); o != nil {
		if m.front.heard != nil {
			m.says(windows.STATUS_SUCCESS, "cleanup %s, flags %#x, its program %d %v", o.path, flags, o.by.pid, o.by.end())
		}
		m.cleanUp(o, flags&isDeleted != 0)
	}
	return 0
}

func closes(fs, file uintptr) uintptr {
	if m := of(fs); m != nil {
		if o := m.get(file); o != nil && m.front.heard != nil {
			m.says(windows.STATUS_SUCCESS, "close %s, its program %d %v", o.path, o.by.pid, o.by.end())
		}
		m.closes(file)
	}
	return 0
}

func read(fs, file uintptr, buffer *byte, off uint64, length uint32, done *uint32) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	o := m.get(file)
	if o == nil {
		return answers(windows.STATUS_INVALID_DEVICE_REQUEST)
	}
	n, err := m.read(o, unsafe.Slice(buffer, length), int64(off))
	if s := statusOf(err); s != windows.STATUS_SUCCESS {
		if s != windows.STATUS_END_OF_FILE {
			m.front.log.Debug("a program could not read a file in a volume", "volume", m.volume, "path", o.path, "error", err)
		}
		return m.says(s, "read %d of %s at %d", length, o.path, off)
	}
	*done = uint32(n)
	return m.says(windows.STATUS_SUCCESS, "read %d of %s at %d", length, o.path, off)
}

func write(fs, file uintptr, buffer *byte, off uint64, length uint32, isAtEnd, isFromMemory uint8, done *uint32, info *fileInfo) uintptr {
	m, o, s := toChange(fs, file)
	if o == nil {
		return answers(s)
	}
	at := int64(off)
	if isAtEnd != 0 {
		at = volume.AtEnd
	}
	n, err := m.write(o, unsafe.Slice(buffer, length), at, isFromMemory != 0)
	if err != nil {
		m.front.log.Debug("a program could not write a file in a volume", "volume", m.volume, "path", o.path, "error", err)
		return m.says(statusOf(err), "write %d of %s at %d, from memory %d", length, o.path, at, isFromMemory)
	}
	*done = uint32(n)
	*info = m.infoOf(m.now(o))
	return m.says(windows.STATUS_SUCCESS, "write %d of %s at %d, from memory %d", length, o.path, at, isFromMemory)
}

// flush comes without a file for all of the drive.
func flush(fs, file uintptr, info *fileInfo) uintptr {
	m := of(fs)
	if m == nil {
		return answers(gone)
	}
	o := m.get(file)
	switch {
	case o == nil && m.writes == nil:
		return answers(windows.STATUS_SUCCESS)
	case o == nil:
		return m.says(statusOf(m.flushes()), "flush all")
	case m.writes == nil:
		*info = m.infoOf(m.now(o))
		return answers(windows.STATUS_SUCCESS)
	}
	err := m.programs.flush(o)
	*info = m.infoOf(m.now(o))
	return m.says(statusOf(err), "flush %s", o.path)
}

// setBasicInfo sets times and attributes. No server knows any of these but the time of the last change, so the others are accepted and stay as they are:
// otherwise every copy would end with an error.
func setBasicInfo(fs, file uintptr, attributes uint32, created, accessed, written, changed uint64, info *fileInfo) uintptr {
	m, o, s := toChange(fs, file)
	if o == nil {
		return answers(s)
	}
	var err error
	if written != 0 {
		err = m.setTime(o, timeOf(written))
	}
	*info = m.infoOf(m.now(o))
	return m.says(statusOf(err), "set %s: attributes %#x, times %d %d %d %d", o.path, attributes, created, accessed, written, changed)
}

func setFileSize(fs, file uintptr, size uint64, isRoom uint8, info *fileInfo) uintptr {
	m, o, s := toChange(fs, file)
	if o == nil {
		return answers(s)
	}
	err := m.setSize(o, int64(size), isRoom != 0)
	*info = m.infoOf(m.now(o))
	return m.says(statusOf(err), "size of %s: %d, only room %d", o.path, size, isRoom)
}

func setDelete(fs, file uintptr, _ *uint16, isIt uint8) uintptr {
	m, o, s := toChange(fs, file)
	if o == nil {
		return answers(s)
	}
	return m.says(statusOf(m.deletes(o, isIt != 0)), "delete %s: %d", o.path, isIt)
}

func rename(fs, file uintptr, from, to *uint16, isOver uint8) uintptr {
	m, o, s := toChange(fs, file)
	if o == nil {
		return answers(s)
	}
	old, now := windows.UTF16PtrToString(from), windows.UTF16PtrToString(to)
	return m.says(statusOf(m.renames(o, old, now, isOver != 0)), "rename %s to %s, over %d", old, now, isOver)
}

// setSecurity says yes only to what is so already, as when a program gives a new file the rights of the old one. Nobody must believe that something is private at
// the server because of a list that only Windows knows.
func setSecurity(fs, file uintptr, what uint32, descriptor uintptr) uintptr {
	m, o, s := toChange(fs, file)
	if o == nil {
		return answers(s)
	}
	is := m.fileSecurity
	if o.node.Kind == wire.Folder {
		is = m.folderSecurity
	}
	wants := (*windows.SECURITY_DESCRIPTOR)(*(*unsafe.Pointer)(unsafe.Pointer(&descriptor)))
	s = windows.STATUS_NOT_SUPPORTED
	if saysNothingNew(what, wants, (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(&is[0]))) {
		s = windows.STATUS_SUCCESS
	}
	return m.says(s, "security of %s: %#x %s", o.path, what, wants)
}

// saysNothingNew reports whether the parts of a security descriptor that a program sets are the same as those that a file has.
func saysNothingNew(what uint32, wants, has *windows.SECURITY_DESCRIPTOR) bool {
	owner, _, err := wants.Owner()
	theirs, _, _ := has.Owner()
	if what&windows.OWNER_SECURITY_INFORMATION != 0 && (err != nil || owner == nil || !owner.Equals(theirs)) {
		return false
	}
	if what&windows.DACL_SECURITY_INFORMATION == 0 {
		return true
	}
	list, _, err := wants.DACL()
	ours, _, _ := has.DACL()
	return err == nil && list != nil && slices.Equal(entriesOf(list), entriesOf(ours))
}

// entriesOf are those of an access list, without the marks that say where they come from.
func entriesOf(list *windows.ACL) (all []string) {
	for i := range uint32(list.AceCount) {
		var entry *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(list, i, &entry) != nil {
			return []string{"unknown"}
		}
		all = append(all, fmt.Sprint(entry.Header.AceType, entry.Mask, (*windows.SID)(unsafe.Pointer(&entry.SidStart))))
	}
	return all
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
		n := item.Node
		if m.writes != nil && n.Kind == wire.File {
			n = m.writes.Now(n)
		}
		if !adds(item.Name, n) {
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

// users are the programs that have something open, or in their memory. Windows can keep the memory of a file for long after the end of its program, and
// closes comes only after that. So whoever has ended does not count.
func (m *mounted) users() (all []wire.Program) {
	m.mu.Lock()
	defer m.mu.Unlock()
	isKnown := map[int]bool{}
	for _, o := range m.open {
		pid := int(o.by.pid)
		if isKnown[pid] {
			continue
		}
		isKnown[pid] = true
		if !hasEnded(uint32(pid)) {
			all = append(all, wire.Program{PID: pid, Name: programOf(uint32(pid))})
		}
	}
	slices.SortFunc(all, func(a, b wire.Program) int { return cmp.Compare(a.PID, b.PID) })
	return all
}
