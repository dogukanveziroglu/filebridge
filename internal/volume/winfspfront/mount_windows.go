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
	// remembered is for how long Windows keeps the size and the time of a file. The content is never kept: Windows does that only if this is for
	// ever.
	remembered = time.Second
	// oldest is version 2.2 of WinFsp. With older ones, any program of this computer can get the rights of the system (CVE-2026-3006).
	oldest = 2<<16 | 2
)

// Problem implements volume.Front. It only looks, and starts nothing.
func (f *front) Problem() error {
	l, err := load()
	if errors.Is(err, errNoWinFsp) {
		return missing("This computer cannot show servers as drives yet. Install WinFsp from https://winfsp.dev, which needs an administrator once.")
	} else if err != nil {
		return missing("WinFsp is installed, but it cannot be used: " + err.Error())
	}
	var version uint32
	if r, _, _ := l.version.Call(uintptr(unsafe.Pointer(&version))); status(r) != nil || version < oldest {
		return missing("This WinFsp is too old, and other programs could misuse it. Install the newest one from https://winfsp.dev")
	}
	return nil
}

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

	ctx    context.Context // ends with the volume, and all calls that wait with it
	cancel func()
	leave  sync.Once
	gone   chan struct{}

	mu   sync.Mutex
	open map[uintptr]*opened // by the context that WinFsp has for it
	last uintptr
}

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
	drive := strings.ToUpper(strings.TrimSuffix(at.Place, `\`))
	if len(drive) != 2 || drive[1] != ':' || drive[0] < 'A' || drive[0] > 'Z' {
		return nil, wire.Errorf(wire.CodeBadRequest, "%s is not the letter of a drive, such as S:", at.Place)
	}
	if isTaken, err := isDrive(drive); err != nil {
		return nil, wire.Errorf(wire.CodeInternal, "nobody can say which drives there are: %w", err)
	} else if isTaken {
		return nil, wire.Errorf(wire.CodeInUse, "There is a drive %s already. Choose another letter", drive)
	}

	sum := sha256.Sum256([]byte(at.Volume))
	m := &mounted{front: f, library: l, tree: newTree(v), volume: at.Volume, name: at.Name, drive: drive, number: binary.LittleEndian.Uint32(sum[:]) | 1,
		gone: make(chan struct{}), open: map[uintptr]*opened{}}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	if m.user, m.fileSecurity, m.folderSecurity, err = securities(); err != nil {
		return nil, wire.Errorf(wire.CodeInternal, "nobody can say who uses this computer: %w", err)
	}
	name := shareOf(at.Name)
	err = m.creates(name)
	if isTaken(err) { // such as the one of another user
		err = m.creates(fmt.Sprintf("%s %08x", name, m.number))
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
		Flags: casePreserved | unicodeOnDisk | persistentACLs | readOnlyVolume | postCleanupModified | contextIsOfTheOpen}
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

// shareOf is the name of a volume as Windows can have it in \\filebridge\NAS.
func shareOf(name string) string {
	all := []rune(name)
	return strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`\/:*?"<>|`, r) {
			return '-'
		}
		return r
	}, string(all[:min(len(all), 60)]))
}

func errorNumber(err error) windows.NTStatus {
	n, _ := errors.AsType[windows.NTStatus](err)
	return n
}

// securities say who may use files and folders: this user, and nobody else. The front refuses each change, so that a program hears why. Nothing
// can be started from a volume, because no file has the right for that. Folders belong to nobody: git starts programs that the settings of a
// repository name, and refuses that only if the folder belongs to somebody else.
func securities() (user *windows.SID, file, folder []byte, err error) {
	is, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, nil, err
	}
	if user, err = is.User.Sid.Copy(); err != nil {
		return nil, nil, nil, err
	}
	const all, nobody = 0x1f01ff, "S-1-0-0"
	us := user.String()
	text := func(owner string, rights uint32) []byte {
		sd, failed := windows.SecurityDescriptorFromString(fmt.Sprintf("O:%sG:%sD:P(A;;%#x;;;%s)", owner, us, rights, us))
		if failed != nil {
			err = failed
			return nil
		}
		return slices.Clone(unsafe.Slice((*byte)(unsafe.Pointer(sd)), sd.Length()))
	}
	file, folder = text(us, all&^windows.FILE_EXECUTE), text(nobody, all)
	return user, file, folder, err
}

func isDrive(drive string) (bool, error) {
	all, err := windows.GetLogicalDrives()
	return all&(1<<(drive[0]-'A')) != 0, err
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
}

// Places implements volume.Mounted.
func (m *mounted) Places() []string {
	select {
	case <-m.gone:
		return nil
	default:
		return []string{m.drive + `\`, m.share}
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

// CleanUp implements volume.Front. The driver takes a volume away together with its engine, so nothing dead is ever there.
func (f *front) CleanUp(place string, _ uint32) error {
	drive := strings.TrimSuffix(place, `\`)
	if is := targetOf(drive); strings.HasPrefix(is, `\Device\Volume{`) && strings.Contains(is, `}\filebridge\`) {
		return wire.Errorf(wire.CodeInUse, "Another engine of filebridge shows a server at %s", drive)
	}
	return nil
}

// Abort implements volume.Front. A thread that waits for a volume of its own process ends with the process.
func (f *front) Abort([]uint32) {}
