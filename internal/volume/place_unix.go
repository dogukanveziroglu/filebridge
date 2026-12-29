//go:build unix

package volume

import (
	"io/fs"
	"os"
	"syscall"
)

// isOfOthers reports whether something certainly belongs to another user.
func isOfOthers(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid != uint32(os.Geteuid())
}
