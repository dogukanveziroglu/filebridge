package rcl

import "golang.org/x/sys/unix"

func renameNoReplace(from, to string) error {
	for {
		err := unix.RenamexNp(from, to, unix.RENAME_EXCL)
		if err != unix.EINTR { // as os.Rename does
			return err
		}
	}
}
