//go:build unix

package engine

import (
	"os"
	"syscall"
)

// isOfOthers reports whether something certainly belongs to another user, so that the engine cannot give itself
// a right to it.
func isOfOthers(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid != uint32(os.Geteuid())
}
