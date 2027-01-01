package winfspfront

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	unit = 4096 // in which a program without a cache of its own reads
	// threads is how many calls of programs can wait at the same time. Each one keeps a thread as long as the server needs. The core gives up
	// after 30 seconds.
	threads = 64
	// waits is how long one of them has. After stands, the driver gives up those for which there was no thread; less than a minute is not possible.
	waits, stands = 45 * time.Second, time.Minute
	// remembered is for how long Windows keeps the size and the time of a file. It is nothing: all that have one path open share what is kept, and a
	// program that copies the new version of a file would get the size of the old one from it, if another program still has that open. The content is never
	// kept either: Windows does that only if this is for ever.
	remembered = 0 * time.Second
	// leavesFor is how long an open waits for the end of an older version of the file, see makesRoom.
	leavesFor = time.Second
	// oldest is version 2.2 of WinFsp. With older ones, any program of this computer can get the rights of the system (CVE-2026-3006).
	oldest = 2<<16 | 2
)

// Problem implements volume.Front. It only looks, and starts nothing. Everybody who asks gets the answer of this moment, so nobody has to start the
// engine again after WinFsp was installed.
func (f *front) Problem() error {
	_, err := load()
	old, isOld := errors.AsType[tooOld](err)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errNoWinFsp):
		return missing("To show a server as a drive, Windows needs WinFsp. That is a free driver by Bill Zissimopoulos, which filebridge does not install by itself. " +
			"Get it from " + home + ", and let an administrator install it once. filebridge finds it then without a new start.")
	case isOld:
		return missing(fmt.Sprintf("This computer has WinFsp %d.%d. With a version before 2.2, every program could get all rights on this computer, so filebridge does not use it. "+
			"Get the newest one from %s, and let an administrator install it. filebridge finds it then without a new start.", old>>16, old&0xffff, home))
	}
	return missing("WinFsp is installed, but it cannot be used: " + err.Error())
}

// home is where people get WinFsp.
const home = "https://winfsp.dev"

func missing(text string) error {
	return &wire.Error{Code: wire.CodeMountUnavailable, Message: text, Details: &wire.Details{Missing: []string{"winfsp"}}}
}

// mounted implements volume.Mounted.
type mounted struct {
	front        *front
	library      *library
	tree         *tree
	volume, name string
	drive        string // such as S:
	share        string // such as \\filebridge\NAS, which leads to the same volume
	target       string // what the system says about the drive
	number       uint32
	fs           uintptr // of WinFsp

	user                         *windows.SID // who may use the volume
	fileSecurity, folderSecurity []byte
	readFile, readFolder         []byte // for those who want every right that they can get

	ctx    context.Context // ends with the volume, and all calls that wait with it
	cancel func()
	leave  sync.Once
	gone   chan struct{}

	mu    sync.Mutex
	open  map[uintptr]*opened // by the context that WinFsp has for it
	last  uintptr
	files map[string][]*opened // the files among them, by the folded path
	// telling is held during a call of hasChanged.
	telling sync.Mutex
}

var _ volume.Finder = (*mounted)(nil)

// Mount implements volume.Front. The place is the letter of a drive that nothing has yet. A folder would vanish together with the engine, and
// whoever mirrors the folder above it would delete the copy of everything in it.
func (f *front) Mount(v volume.View, at volume.Mount) (volume.Mounted, error) {
	if err := f.Problem(); err != nil {
		return nil, err
	}
	l, err := load()
	if err != nil {
		return nil, err
	}
	drive := at.Place
	if len(drive) != 2 || drive[1] != ':' || drive[0] < 'A' || drive[0] > 'Z' {
		return nil, wire.Errorf(wire.CodeBadRequest, "%s is not the letter of a drive, such as S:", at.Place)
	}
	if err := f.CleanUp(drive, 0); err != nil { // a letter that no volume had yet can be dead too
		return nil, err
	}
	if is := targetOf(drive); is != "" { // since the service has looked
		return nil, wire.Errorf(wire.CodeInUse, "%s is %s. Choose another letter.", drive, whatIs(is))
	}

	sum := sha256.Sum256([]byte(at.Volume))
	m := &mounted{front: f, library: l, tree: newTree(v), volume: at.Volume, name: at.Name, drive: drive, number: binary.LittleEndian.Uint32(sum[:]) | 1,
		gone: make(chan struct{}), open: map[uintptr]*opened{}, files: map[string][]*opened{}}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	if err = m.securities(); err != nil {
		return nil, wire.Errorf(wire.CodeInternal, "nobody can say who uses this computer: %w", err)
	}
	for _, share := range sharesOf(at.Name, m.number) {
		if err = m.creates(share); !isTaken(err) {
			break
		}
	}
	if err != nil {
		m.cancel()
		return nil, wire.Errorf(wire.CodeMountUnavailable, "WinFsp cannot show a volume: %w (%#x)", err, uint32(errorNumber(err)))
	}
	shows.Store(m.fs, m)
	r, _, _ := l.setMountPoint.Call(m.fs, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(drive))))
	if err = status(r); err == nil {
		r, _, _ = l.start.Call(m.fs, threads)
		err = status(r)
	}
	if err != nil {
		m.ends()
		return nil, wire.Errorf(wire.CodeMountUnavailable, "WinFsp cannot make the drive %s: %w", drive, err)
	}
	m.target = targetOf(drive)
	go m.watch()
	return m, nil
}

func (m *mounted) creates(share string) error {
	p := volumeParams{Version: uint16(unsafe.Sizeof(volumeParams{})), SectorSize: unit, SectorsPerUnit: 1, MaxComponentLength: longest, CreationTime: ticks(time.Now()),
		SerialNumber: m.number, IrpTimeout: uint32(stands.Milliseconds()), FileInfoTimeout: uint32(remembered.Milliseconds()),
		Flags: casePreserved | unicodeOnDisk | persistentACLs | readOnlyVolume | postCleanupModified | purgeOnCleanup | contextIsOfTheOpen}
	copy(p.Prefix[:len(p.Prefix)-1], windows.StringToUTF16(`\filebridge\`+share))
	copy(p.FileSystemName[:len(p.FileSystemName)-1], windows.StringToUTF16("filebridge"))
	r, _, _ := m.library.create.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(netDevice))), uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(doors())),
		uintptr(unsafe.Pointer(&m.fs)))
	if err := status(r); err != nil {
		return err
	}
	m.share = `\\filebridge\` + share
	// Otherwise a program that opens something waits for others that make something. The front has locks of its own.
	m.library.setGuard.Call(m.fs, 0, 0)
	return nil
}

// isTaken reports whether there is a share with this name already. Some of what WinFsp says is a number of Windows in a status.
func isTaken(err error) bool {
	const ofWindows = 0x80070000
	return errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) || errors.Is(err, windows.NTStatus(ofWindows|uint32(windows.ERROR_FILE_EXISTS)))
}

func errorNumber(err error) windows.NTStatus {
	n, _ := errors.AsType[windows.NTStatus](err)
	return n
}

// securities say who may use files and folders: this user, and nobody else. The front refuses each change, so that a program hears why. Nothing
// can be started from a volume, because no file has the right for that. Folders belong to nobody: git starts programs that the settings of a
// repository name, and refuses that only if the folder belongs to somebody else.
//
// A program can ask for every right that it can get. With one to write, it could change its memory of a file, and nobody would tell it that this is lost.
// So it gets the rights to read.
func (m *mounted) securities() error {
	is, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if m.user, err = is.User.Sid.Copy(); err != nil {
		return err
	}
	const all, nobody = 0x1f01ff, "S-1-0-0"
	us := m.user.String()
	text := func(owner string, rights uint32) []byte {
		sd, failed := windows.SecurityDescriptorFromString(fmt.Sprintf("O:%sG:%sD:P(A;;%#x;;;%s)", owner, us, rights, us))
		if failed != nil {
			err = failed
			return nil
		}
		return slices.Clone(unsafe.Slice((*byte)(unsafe.Pointer(sd)), sd.Length()))
	}
	m.fileSecurity, m.folderSecurity = text(us, all&^windows.FILE_EXECUTE), text(nobody, all)
	m.readFile, m.readFolder = text(us, windows.FILE_GENERIC_READ), text(nobody, windows.FILE_GENERIC_READ|windows.FILE_TRAVERSE)
	return err
}

// targetOf says what is behind a drive, or nothing if there is none. It asks no file system.
func targetOf(drive string) string {
	var is [1024]uint16
	n, err := windows.QueryDosDevice(windows.StringToUTF16Ptr(drive), &is[0], uint32(len(is)))
	if err != nil || n == 0 {
		return ""
	}
	return windows.UTF16ToString(is[:n])
}

// watch looks whether somebody else has taken the drive away.
func (m *mounted) watch() {
	each := time.NewTicker(m.front.every)
	defer each.Stop()
	for {
		select {
		case <-m.gone:
			return
		case <-each.C:
		}
		if targetOf(m.drive) != m.target {
			m.isGone()
			return
		}
	}
}

func (m *mounted) isGone() {
	m.leave.Do(func() {
		m.ends()
		close(m.gone)
	})
}

// ends takes the volume away. Programs get an error for what they have open.
func (m *mounted) ends() {
	m.cancel() // WinFsp waits for the calls that are at work
	m.library.removeMountPoint.Call(m.fs)
	m.library.stop.Call(m.fs)
	shows.Delete(m.fs) // the next one can get the same address
	m.library.remove.Call(m.fs)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range m.open {
		if o.reader != nil {
			o.reader.Close()
		}
	}
	clear(m.open)
	clear(m.files)
}

// Places implements volume.Mounted.
func (m *mounted) Places() []string {
	select {
	case <-m.gone:
		return nil
	default:
		return []string{m.drive, m.share}
	}
}

// Unmount implements volume.Mounted.
func (m *mounted) Unmount(force bool) error {
	for end := time.Now().Add(m.front.busyFor); !force; time.Sleep(20 * time.Millisecond) {
		all := m.users()
		if len(all) == 0 {
			break
		}
		if time.Now().After(end) {
			return inUse(all)
		}
	}
	m.isGone()
	<-m.gone
	return nil
}

func inUse(programs []wire.Program) error {
	var names []string
	for _, p := range programs {
		names = append(names, fmt.Sprintf("%s (%d)", p.Name, p.PID))
	}
	e := wire.Errorf(wire.CodeInUse, "These programs use this drive: %s", strings.Join(names, ", "))
	e.Details = &wire.Details{Programs: programs}
	return e
}

// hasEnded reports whether a program is there no more.
func hasEnded(pid uint32) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return errors.Is(err, windows.ERROR_INVALID_PARAMETER) // all other errors are about one that is there
	}
	defer windows.CloseHandle(h)
	r, _ := windows.WaitForSingleObject(h, 0)
	return r == windows.WAIT_OBJECT_0
}

func programOf(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "a program"
	}
	defer windows.CloseHandle(h)
	path := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(path))
	if err := windows.QueryFullProcessImageName(h, 0, &path[0], &n); err != nil {
		return "a program"
	}
	return filepath.Base(windows.UTF16ToString(path[:n]))
}

// Gone implements volume.Mounted.
func (m *mounted) Gone() <-chan struct{} { return m.gone }

// Number implements volume.Mounted.
func (m *mounted) Number() uint32 { return m.number }

// Ended implements volume.Mounted.
func (m *mounted) Ended() <-chan struct{} { return m.gone }

// CleanUp implements volume.Front. The driver takes a volume away together with its engine, so only a letter can be left, see isDead.
func (f *front) CleanUp(place string, _ uint32) error {
	target := targetOf(place) // nothing, if the place is a folder from the list of another computer
	if isDead(target) {
		if err := bury(place, target); err != nil {
			return wire.Errorf(wire.CodeInternal, "Windows does not give %s back, which an engine has left behind: %w", place, err)
		}
		return nil
	}
	if ofOurs(target) {
		return wire.Errorf(wire.CodeInUse, "Another engine of filebridge shows a server at %s", place)
	}
	return nil
}

// Abort implements volume.Front. A thread that waits for a volume of its own process ends with the process.
func (f *front) Abort([]uint32) {}
