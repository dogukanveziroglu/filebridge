package rcl

import (
	"errors"

	"golang.org/x/sys/unix"
)

func renameNoReplace(from, to string) error {
	for {
		err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
		switch err {
		case unix.EINTR:
			continue // as os.Rename does
		case unix.EINVAL: // from a file system that does not know the flag
			return errors.ErrUnsupported
		}
		return err
	}
}
