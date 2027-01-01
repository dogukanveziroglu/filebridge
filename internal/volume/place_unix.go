//go:build unix

package volume

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// differentCaseOnDisk compares two absolute, case-folded matches. The folder
// above a mount and the disk below it can use different rules for names.
func differentCaseOnDisk(a, b string, sensitive func(string) bool) bool {
	above := string(filepath.Separator)
	others := strings.Split(b, "/")
	for i, name := range strings.Split(a, "/") {
		if i >= len(others) || name != others[i] && sensitive(above) {
			return true
		}
		above = filepath.Join(above, name)
	}
	return false
}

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
