//go:build unix

package volume

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// isOfOthers reports whether something certainly belongs to another user.
func isOfOthers(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid != uint32(os.Geteuid())
}

// isOtherDisk reports whether a disk is mounted at a folder.
func isOtherDisk(place string, info fs.FileInfo) bool {
	above, err := os.Lstat(filepath.Dir(place))
	if err != nil {
		return false
	}
	inside, ok := info.Sys().(*syscall.Stat_t)
	outside, isThere := above.Sys().(*syscall.Stat_t)
	return ok && isThere && inside.Dev != outside.Dev || os.SameFile(info, above) // the root folder is above itself
}
