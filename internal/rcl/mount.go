package rcl

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/rclone/rclone/backend/local"
)

// Mount returns the folder of the local disk on which the disk with a path is mounted. The path
// itself need not exist. For all other backends it is empty.
//
// It tells a disk from the empty folder below its mount point. The numbers of the device and of
// the folder would not do: the first can change each time a disk is connected, and for exfat and
// others the second one can too.
func (b *Backend) Mount(path string) (string, error) {
	disk, ok := b.Fs.(*local.Fs)
	if !ok {
		return "", nil
	}
	path, err := ownPath(disk, path)
	if err != nil {
		return "", err
	}
	name, err := filepath.Abs(pathOnDisk(disk, path))
	if err != nil {
		return "", mapError(err)
	}
	for {
		// A link leads to the disk of its target.
		real, err := filepath.EvalSymlinks(name)
		if err == nil {
			name = real
			break
		}
		above := filepath.Dir(name)
		if !errors.Is(err, os.ErrNotExist) || above == name {
			return "", mapError(err)
		}
		name = above
	}
	mount, err := mountPoint(name)
	return mount, mapError(err)
}
