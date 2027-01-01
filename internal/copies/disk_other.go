//go:build !unix

package copies

import (
	"path/filepath"
	"strings"
)

// isOneDisk reports whether two folders share their room, by the letter of their drive.
func isOneDisk(one, other string) bool {
	disk := func(folder string) string {
		real, err := filepath.EvalSymlinks(folder)
		if err != nil {
			return ""
		}
		return strings.ToLower(filepath.VolumeName(real))
	}
	return disk(one) != "" && disk(one) == disk(other)
}
