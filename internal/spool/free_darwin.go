package spool

import (
	"math/bits"
	"os"

	"golang.org/x/sys/unix"
)

// free is what the disk says that this user can still have. On APFS, all volumes of a disk share it.
func free(folder string) (int64, error) {
	var is unix.Statfs_t
	if err := unix.Statfs(folder, &is); err != nil {
		return 0, &os.PathError{Op: "statfs", Path: folder, Err: err}
	}
	over, room := bits.Mul64(is.Bavail, uint64(is.Bsize))
	if over != 0 || room > mostFree {
		return mostFree, nil
	}
	return int64(room), nil
}
