package winfspfront

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// What this file knows of WinFsp 2 is in inc/winfsp/winfsp.h and fsctl.h of its project.

// library are the functions of WinFsp. It is loaded once somebody has installed it, and stays.
type library struct {
	create, remove, setMountPoint, removeMountPoint, start, stop, setGuard, addDirInfo, operation, processID, notifyBegin, notify, notifyEnd, version *windows.Proc
}

var loaded struct {
	sync.Mutex
	*library
}

var errNoWinFsp = errors.New("WinFsp is not installed")

// tooOld is the version of a WinFsp that has a hole, see oldest.
type tooOld uint32

func (v tooOld) Error() string { return fmt.Sprintf("WinFsp %d.%d is too old", v>>16, v&0xffff) }

// load finds WinFsp where its installer says it is. A library that is only somewhere in the PATH could be from anybody. One that cannot be used is
// given back, or its installer could not put a newer one in its place while the engine runs.
func load() (*library, error) {
	loaded.Lock()
	defer loaded.Unlock()
	if loaded.library != nil {
		return loaded.library, nil
	}
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\WinFsp`, registry.QUERY_VALUE|registry.WOW64_32KEY)
	if err != nil {
		return nil, errNoWinFsp
	}
	defer key.Close()
	folder, _, err := key.GetStringValue("InstallDir")
	name := map[string]string{"amd64": "winfsp-x64.dll", "arm64": "winfsp-a64.dll"}[runtime.GOARCH]
	if err != nil || name == "" {
		return nil, errNoWinFsp
	}
	dll, err := windows.LoadDLL(filepath.Join(folder, "bin", name))
	if errors.Is(err, windows.ERROR_MOD_NOT_FOUND) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return nil, errNoWinFsp
	} else if err != nil {
		return nil, err
	}
	isGood := false
	defer func() {
		if !isGood {
			_ = dll.Release()
		}
	}()
	l := &library{}
	for name, to := range map[string]**windows.Proc{
		"FspFileSystemCreate": &l.create, "FspFileSystemDelete": &l.remove, "FspFileSystemSetMountPoint": &l.setMountPoint,
		"FspFileSystemRemoveMountPoint": &l.removeMountPoint, "FspFileSystemStartDispatcher": &l.start, "FspFileSystemStopDispatcher": &l.stop,
		"FspFileSystemSetOperationGuardF": &l.setGuard, "FspFileSystemAddDirInfo": &l.addDirInfo, "FspFileSystemGetOperationContext": &l.operation, "FspFileSystemOperationProcessIdF": &l.processID,
		"FspFileSystemNotifyBegin": &l.notifyBegin, "FspFileSystemNotify": &l.notify, "FspFileSystemNotifyEnd": &l.notifyEnd, "FspVersion": &l.version,
	} {
		if *to, err = dll.FindProc(name); err != nil {
			return nil, err
		}
	}
	var version uint32
	if r, _, _ := l.version.Call(uintptr(unsafe.Pointer(&version))); status(r) != nil || version < oldest {
		return nil, tooOld(version)
	}
	loaded.library, isGood = l, true
	return l, nil
}

// status is what a call of WinFsp has returned, as an error.
func status(r uintptr) error {
	if s := windows.NTStatus(r); int32(s) < 0 {
		return s
	}
	return nil
}

const (
	diskDevice = "WinFsp.Disk"
	netDevice  = "WinFsp.Net" // what is behind it is far away for Windows and its programs
)

// The bits of volumeParams.Flags.
const (
	casePreserved       = 1 << 1
	unicodeOnDisk       = 1 << 2
	persistentACLs      = 1 << 3
	readOnlyVolume      = 1 << 9
	postCleanupModified = 1 << 10
	purgeOnCleanup      = 1 << 14 // Windows keeps nothing of a file that nobody has open or in his memory
	contextIsOfTheOpen  = 1 << 16 // each open has a context of its own
	likePOSIX           = 1 << 29 // what is deleted or replaced loses its name at once, also if other programs have it open, as on NTFS
)

type volumeParams struct {
	Version, SectorSize, SectorsPerUnit, MaxComponentLength   uint16
	CreationTime                                              uint64
	SerialNumber                                              uint32
	TransactTimeout, IrpTimeout, IrpCapacity, FileInfoTimeout uint32
	Flags                                                     uint32
	Prefix                                                    [192]uint16
	FileSystemName                                            [16]uint16
	More                                                      [8]uint32
	Reserved                                                  [2]uint64
}

type volumeInfo struct {
	Total, Free uint64
	LabelLength uint16
	Label       [32]uint16
}

type fileInfo struct {
	Attributes, ReparseTag                                         uint32
	AllocationSize, FileSize                                       uint64
	CreationTime, LastAccessTime, LastWriteTime, ChangeTime, Index uint64
	HardLinks, EaSize                                              uint32
}

// openInfo is what an open really gets in the place of a fileInfo. Without the name, programs that ask for the path of an open file get it in
// capital letters.
type openInfo struct {
	fileInfo
	Name *uint16
	Size uint16 // in bytes: the room for it, and then its length
}

func (i *openInfo) says(path string) {
	if letters := utf16.Encode([]rune(path)); 2*len(letters) <= int(i.Size) {
		copy(unsafe.Slice(i.Name, len(letters)), letters)
		i.Size = uint16(2 * len(letters))
	}
}

const dirInfoSize = 104 // of the C structure, up to the name

type dirInfo struct {
	Size    uint16
	Info    fileInfo
	Padding [24]byte
	Name    [260]uint16
}

// operations is FSP_FILE_SYSTEM_INTERFACE: 64 functions, of which a volume needs these.
type operations [64]uintptr

const (
	opGetVolumeInfo     = 0
	opGetSecurityByName = 2
	opCreate            = 3
	opOpen              = 4
	opOverwrite         = 5
	opCleanup           = 6
	opClose             = 7
	opRead              = 8
	opWrite             = 9
	opFlush             = 10
	opGetFileInfo       = 11
	opSetBasicInfo      = 12
	opSetFileSize       = 13
	opRename            = 15
	opGetSecurity       = 16
	opSetSecurity       = 17
	opReadDirectory     = 18
	opSetDelete         = 26
	opStopped           = 32
)

// request is the beginning of an FSP_FSCTL_TRANSACT_REQ for an open.
type request struct {
	Version, Size                uint16
	Kind                         uint32
	Hint                         uint64
	Options, Attributes          uint32
	Security                     [2]uint16
	AllocationSize, Token        uint64 // the token in the lower half, and in the other one the process that it is from
	DesiredAccess, GrantedAccess uint32
	ShareAccess                  uint32
}

// hasChanged tells the driver that a file at a path such as \docs\a.txt is another one now. It gives back what Windows has of the old one in its memory, as
// far as no program uses that. That happens a moment later. Before that it sends what programs have changed in their memory of the file, and with isNew, those
// that watch the folder hear of it too. It returns false if somebody waits for longer than a second to give anything on the drive another name.
func (l *library) hasChanged(fs uintptr, path string, isNew bool) bool {
	const byWriting, modified, patience = 0x10, 3, 1000 // the last one in milliseconds, for renames
	letters := utf16.Encode([]rune(path))
	about := append([]uint16{uint16(2 * (6 + len(letters))), 0, byWriting, 0, modified, 0}, letters...) // FSP_FSCTL_NOTIFY_INFO
	if !isNew {
		about[2] = 0
	}
	if r, _, _ := l.notifyBegin.Call(fs, patience); status(r) != nil {
		return false
	}
	r, _, _ := l.notify.Call(fs, uintptr(unsafe.Pointer(&about[0])), uintptr(2*len(about)))
	l.notifyEnd.Call(fs)
	return status(r) == nil
}

// opening is the request of the call that is at work, or nil if that is not an open.
func (l *library) opening() *request {
	context, _, _ := l.operation.Call()
	if context == 0 {
		return nil
	}
	const create = 1 // the kind of an open
	if r := **(***request)(unsafe.Pointer(&context)); r.Kind == create {
		return r
	}
	return nil
}

// wantsAll reports whether a program opens something with every right that it can get.
func (l *library) wantsAll() bool {
	r := l.opening()
	return r != nil && r.DesiredAccess&windows.MAXIMUM_ALLOWED != 0
}

// asker returns the user who opens something, or nil if nobody can say that.
func (l *library) asker() *windows.SID {
	r := l.opening()
	if r == nil {
		return nil
	}
	user, err := windows.Token(uint32(r.Token)).GetTokenUser()
	if err != nil {
		return nil
	}
	return user.User.Sid
}

// Each of these is as large as in C, or this does not compile.
var (
	_ [504 - unsafe.Sizeof(volumeParams{})]struct{}
	_ [unsafe.Sizeof(volumeParams{}) - 504]struct{}
	_ [88 - unsafe.Sizeof(volumeInfo{})]struct{}
	_ [unsafe.Sizeof(volumeInfo{}) - 88]struct{}
	_ [72 - unsafe.Sizeof(fileInfo{})]struct{}
	_ [unsafe.Sizeof(fileInfo{}) - 72]struct{}
	_ [72 - unsafe.Offsetof(openInfo{}.Name)]struct{}
	_ [unsafe.Offsetof(openInfo{}.Size) - 80]struct{}
	_ [dirInfoSize - unsafe.Offsetof(dirInfo{}.Name)]struct{}
	_ [unsafe.Offsetof(dirInfo{}.Name) - dirInfoSize]struct{}
)
