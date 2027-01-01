//go:build unix

package copies

import (
	"os"
	"syscall"
)

// isOneDisk reports whether two folders share their room. Two parts of one disk that say they are two count as two, and then only something stays that could go.
func isOneDisk(one, other string) bool {
	disk := func(folder string) (uint64, bool) {
		info, err := os.Stat(folder)
		if err != nil {
			return 0, false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, false
		}
		return uint64(stat.Dev), true
	}
	a, isA := disk(one)
	b, isB := disk(other)
	return isA && isB && a == b
}
