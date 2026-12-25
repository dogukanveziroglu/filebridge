//go:build unix

package engine

import (
	"os"
	"syscall"
)

// euid says who the engine is. In a test it is somebody else than who has made the files.
var euid = os.Geteuid

// isOfOthers reports whether something certainly belongs to another user, so that the engine cannot give itself
// a right to it.
func isOfOthers(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid != uint32(euid())
}
