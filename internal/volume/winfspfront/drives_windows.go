package winfspfront

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// Drives implements volume.Lettered.
func (f *front) Drives() (map[string]volume.Drive, error) {
	letters, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, err
	}
	targets, shared := map[string]string{}, map[string]string{}
	for letter := 'A'; letter <= 'Z'; letter++ {
		drive := string(letter) + ":"
		if target := targetOf(drive); !isDead(target) && (target != "" || letters&(1<<(letter-'A')) != 0) {
			targets[drive] = target
		}
		if to := sharedAt(drive); to != "" {
			shared[drive] = to
		}
	}
	return drivesFrom(targets, shared, seenDisks()), nil
}

// sharedAt returns the shared folder that Windows connects to a drive whenever this user signs in, also if its server is away now.
func sharedAt(drive string) string {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Network\`+drive[:1], registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	to, _, _ := key.GetStringValue("RemotePath")
	return to
}

// seenDisks are the drives that Windows gives again to a disk or a stick when that comes back, and those of the disks that are there.
func seenDisks() map[string]bool {
	seen := map[string]bool{}
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\MountedDevices`, registry.QUERY_VALUE)
	if err != nil {
		return seen
	}
	defer key.Close()
	names, _ := key.ReadValueNames(0)
	for _, name := range names {
		if drive, isDrive := strings.CutPrefix(name, `\DosDevices\`); isDrive {
			seen[drive] = true
		}
	}
	return seen
}

// Leads implements volume.Lettered.
func (f *front) Leads(drive string) string {
	if target := targetOf(drive); !isDead(target) {
		return leadsTo(target)
	}
	return ""
}

var openLink = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtOpenSymbolicLinkObject")

// isDead reports whether a drive was left behind, by its target: WinFsp makes the letter first and ties it to the process of the engine right after
// that, and the engine was killed in between. Then nothing is there, and the letter would stay until the user signs out. An engine makes what is
// behind the letter before the letter, and takes the letter away first.
//
// Nobody asks that engine: this looks for a link of the kernel with the name of what it has made, and a drive that lives is something else. Every
// answer but "not there" counts as alive.
func isDead(target string) bool {
	if !ofOurs(target) {
		return false
	}
	name, err := windows.NewNTUnicodeString(deviceOf(target))
	if err != nil {
		return false
	}
	const query = 1 // SYMBOLIC_LINK_QUERY
	at := windows.OBJECT_ATTRIBUTES{Length: uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})), ObjectName: name}
	var link windows.Handle
	r, _, _ := openLink.Call(uintptr(unsafe.Pointer(&link)), query, uintptr(unsafe.Pointer(&at)))
	runtime.KeepAlive(name)
	if link != 0 {
		_ = windows.CloseHandle(link)
	}
	return windows.NTStatus(r) == windows.STATUS_OBJECT_NAME_NOT_FOUND
}

// bury takes a dead drive away, and no other one: Windows compares the target.
func bury(drive, target string) error {
	const raw, remove, exact = 1, 2, 4 // DDD_RAW_TARGET_PATH and so on
	return windows.DefineDosDevice(raw|remove|exact, windows.StringToUTF16Ptr(drive), windows.StringToUTF16Ptr(target))
}

// Notes implements volume.Lettered.
func (f *front) Notes(drive string) (all []string) {
	if seenDisks()[drive] {
		all = append(all, fmt.Sprintf("Windows keeps %s for a disk or a stick that is not connected now. When it comes back, you see the server there and not the disk. If you still use it, choose another letter.", drive))
	}
	if isRaised() {
		all = append(all, fmt.Sprintf("The engine runs as an administrator, so only programs that do so too see %s. Start it without that, and the Explorer has it too.", drive))
	}
	return all
}

// isRaised reports whether this process has rights that the other programs of the user do not have. Windows keeps two sessions for the user
// then, each with drives of its own.
func isRaised() bool {
	const full = 2 // TokenElevationTypeFull. An administrator who always has all rights has only one session.
	var kind, size uint32
	err := windows.GetTokenInformation(windows.GetCurrentProcessToken(), windows.TokenElevationType, (*byte)(unsafe.Pointer(&kind)), uint32(unsafe.Sizeof(kind)), &size)
	return err == nil && kind == full
}

// OnNetwork implements volume.Lettered.
func (f *front) OnNetwork(m volume.Mounted) string {
	if is, ok := m.(*mounted); ok {
		return is.share
	}
	return ""
}

// Find implements volume.Finder.
func (m *mounted) Find(ctx context.Context, names []string) (string, error) {
	n, _, _, err := m.tree.look(ctx, `\`+strings.Join(names, `\`))
	return n.Path, err
}
