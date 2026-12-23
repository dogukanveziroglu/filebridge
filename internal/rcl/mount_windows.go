package rcl

import "path/filepath"

// mountPoint returns the drive. Without its disk, a drive has no folders at all, so nothing can
// go to another disk. The rare disk that is mounted in a folder is not recognised.
func mountPoint(name string) (string, error) {
	return filepath.VolumeName(name) + `\`, nil
}
