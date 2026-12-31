//go:build unix

package home

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// closeAround is only for Windows. Elsewhere, checkPlace refuses a folder that every user can change.
func closeAround(string) error { return nil }

// chmod is os.Chmod. Tests have disks that keep no modes.
var chmod = os.Chmod

// shut closes a folder for all others.
func shut(dir string) error { return chmod(dir, 0o700) }

func isClosed(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.Mode().Perm()&0o077 == 0 && !ignoresOwners(dir)
}

// isOpen reports whether others can do anything with a file or a folder that is there.
func isOpen(path string) bool {
	_, err := os.Stat(path)
	return err == nil && !isClosed(path)
}

// keepsNoModes reports whether a folder is still open after shut has returned err. Some disks refuse a mode that they cannot keep, and others say
// yes. A refusal can also mean that the folder belongs to somebody else.
func keepsNoModes(dir string, err error) bool {
	if errors.Is(err, fs.ErrPermission) {
		info, statErr := os.Stat(dir)
		return statErr == nil && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) && isOpen(dir)
	}
	return err == nil && isOpen(dir)
}

// checkOwner returns an error if anybody but the user of this process, and root, can change
// a file or folder.
func checkOwner(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if owner := info.Sys().(*syscall.Stat_t).Uid; owner != uint32(os.Geteuid()) {
		return fmt.Errorf("%s belongs to another user (%d), so it is not used", path, owner)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s can be changed by other users, so it is not used", path)
	}
	return nil
}

// checkPlace returns an error if every user can rename a part of path. It takes the same way
// as the system, because the folders that hold a link and those above its target count too.
// In a folder like /tmp, the sticky bit prevents renaming.
func checkPlace(path string) error {
	dir, rest := "/", strings.Split(path, "/")
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(dir)
			if err != nil {
				return err
			}
			rest = append(strings.Split(target, "/"), rest...)
			if dir = filepath.Dir(dir); filepath.IsAbs(target) {
				dir = "/"
			}
		} else if info.Mode().Perm()&0o002 != 0 && info.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("every user of this computer can change the folder %s", dir)
		}
		if len(rest) == 0 {
			return nil
		}
		dir, rest = filepath.Join(dir, rest[0]), rest[1:]
	}
}

// isBusy is only for Windows. Here, a file can always be deleted.
func isBusy(error) bool { return false }
