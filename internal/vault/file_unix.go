//go:build unix

package vault

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// checkPrivate returns an error if anybody but the user of this process, and root, can read
// or change the key file f. The error calls it path.
func checkPrivate(f *os.File, path string) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return checkInfo(info, path, os.Geteuid())
}

func checkInfo(info fs.FileInfo, path string, user int) error {
	if owner := info.Sys().(*syscall.Stat_t).Uid; owner != uint32(user) {
		return fmt.Errorf("the key file %s belongs to another user (%d), so it is not used", path, owner)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return fmt.Errorf("the key file %s is open to other users (mode %04o), so it is not used. Only its owner may have access (mode 0600)", path, mode)
	}
	return nil
}
