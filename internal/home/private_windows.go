package home

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/vault"

	"golang.org/x/sys/windows"
)

// shut closes a folder for all others. A mode does nothing for that here. What somebody makes has the access list of the folder around it, and only that
// of a home folder is closed: directly on a disk, as in D:\filebridge, every user of the computer can read and change what others put there. That
// would be the key with which a client gets all rights at the engine.
func shut(dir string) error {
	others, isForeign, err := vault.Others(dir)
	if err != nil || len(others) == 0 || isForeign {
		return errOthers(dir, others, isForeign, err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	// The system, the administrators and the user, for the folder and for all that is in it. The P keeps out what the folder around it allows.
	list, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	acl, _, err := list.DACL()
	if err != nil {
		return err
	}
	const only = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	real, err := behindLinks(dir) // or the link gets the list, and the folder on the other disk stays open
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(real, windows.SE_FILE_OBJECT, only, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("%s can be used by others (%s), and cannot be closed for them: %w", dir, strings.Join(others, ", "), err)
	}
	return checkOwner(dir) // a disk can take the list and keep another one, or none
}

// behindLinks returns the path of a folder without links and junctions, as the kernel has it.
func behindLinks(dir string) (string, error) {
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	const all = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, all, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0) // the last one is for a folder
	if err != nil {
		return "", &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer windows.CloseHandle(h)
	path := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &path[0], uint32(len(path)), 0)
	if err != nil {
		return "", &os.PathError{Op: "GetFinalPathNameByHandle", Path: dir, Err: err}
	}
	return windows.UTF16ToString(path[:n]), nil
}

// checkOwner returns an error if anybody but the user of this process, the administrators and the system can use a file or a folder.
func checkOwner(path string) error {
	others, isForeign, err := vault.Others(path)
	return errOthers(path, others, isForeign, err)
}

func isClosed(dir string) bool { return checkOwner(dir) == nil }

// isOpen and keepsNoModes have nothing to say: checkOwner and shut return an error about everybody who can read something.
func isOpen(string) bool { return false }

func keepsNoModes(string, error) bool { return false }

func errOthers(path string, others []string, isForeign bool, err error) error {
	switch {
	case err != nil:
		return err
	case isForeign:
		return fmt.Errorf("%s belongs to another user (%s), so it is not used", path, others[0])
	case len(others) > 0:
		return fmt.Errorf("%s can be used by others (%s), so it is not used", path, strings.Join(others, ", "))
	}
	return nil
}

// closeAround closes the folder that somebody has chosen for all others of the engine. Directly on the disk of Windows, as with C:\filebridge, every
// user of the computer could rename it otherwise as long as no engine runs, and put one of his in its place, with junctions that lead to our closed
// folders until he turns them elsewhere. One that has something else in it stays as it is, because others can need that. Then checkPlace refuses it.
func closeAround(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return makeClosed(dir)
	}
	if err != nil {
		return err
	}
	ours := []string{"config", "state", "cache", "run"}
	isForeign := func(entry fs.DirEntry) bool { return !slices.Contains(ours, entry.Name()) }
	if _, err := os.Lstat(filepath.Join(dir, "config", "engine.lock")); err != nil && slices.ContainsFunc(entries, isForeign) || filepath.Dir(dir) == dir {
		return nil
	}
	return shut(dir)
}

// makeClosed makes a folder and those above it that are missing, all of them closed.
func makeClosed(dir string) error {
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
		return err
	}
	if err := makeClosed(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return shut(dir)
}

// checkPlace returns an error if anybody but the user of this process, the administrators and the system can put something else in the place of a
// part of path. It takes the same way as the system, because the folders that hold a link and those above its target count too. It looks at each link
// itself: whoever has put one there could also turn it elsewhere, and all that it leads to can be ours.
func checkPlace(path string) error {
	disk := filepath.VolumeName(path)
	dir, rest := disk+`\`, namesOf(path)
	for links := 0; links < 100; {
		isRoot := dir == disk+`\`
		who, isLink, err := vault.Movers(dir, isRoot)
		if err != nil {
			return err
		}
		if len(who) > 0 {
			return fmt.Errorf("others (%s) can rename, delete or exchange %s, or what is in it, so filebridge keeps nothing there; choose a folder in your home folder, or take that right away from them", strings.Join(who, ", "), dir)
		}
		target := ""
		switch {
		case isRoot:
			target = standsFor(disk)
		case isLink:
			target, _ = os.Readlink(dir) // without one, it is no link, but for example a folder in a cloud
		}
		if target != "" {
			links++
			rest = append(namesOf(target), rest...)
			if to := filepath.VolumeName(target); to != "" {
				disk = to
			}
			if filepath.VolumeName(target) != "" || os.IsPathSeparator(target[0]) {
				dir = disk + `\`
				continue
			}
			dir = filepath.Dir(dir)
		}
		if len(rest) == 0 {
			return nil
		}
		dir, rest = filepath.Join(dir, rest[0]), rest[1:]
	}
	return fmt.Errorf("%s has too many links in it", path)
}

// standsFor returns the folder that has got a letter of its own, see subst, or "" if disk is a disk.
func standsFor(disk string) string {
	name, err := windows.UTF16PtrFromString(names.Usual(disk))
	if err != nil {
		return ""
	}
	text := make([]uint16, windows.MAX_LONG_PATH)
	if _, err := windows.QueryDosDevice(name, &text[0], uint32(len(text))); err != nil {
		return "" // such as for a shared folder, which has no letter
	}
	folder, isFolder := strings.CutPrefix(windows.UTF16ToString(text), `\??\`)
	if !isFolder {
		return ""
	}
	return names.Usual(`\\?\` + folder)
}

// namesOf returns the names in a path after its disk.
func namesOf(path string) []string {
	return strings.FieldsFunc(path[len(filepath.VolumeName(path)):], func(r rune) bool { return r == '\\' || r == '/' })
}

// isBusy reports whether another program has the file open.
func isBusy(err error) bool { return errors.Is(err, windows.ERROR_SHARING_VIOLATION) }
