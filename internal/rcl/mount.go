package rcl

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"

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
		mount, err := ourNames.RealPath(name)
		if err == nil {
			mount, err = mountPoint(mount) // where it can have gone since, perhaps with its disk
		}
		if err == nil {
			return mount, nil
		}
		above := filepath.Dir(name)
		if !errors.Is(err, os.ErrNotExist) || above == name {
			return "", mapError(err)
		}
		name = above
	}
}

// MountIn returns a place in a folder of the local disk where another disk is mounted, or the folder
// itself if that is one, or "" if there is none. Who moves or deletes such a folder takes the disk
// along. For all other backends it is empty.
func (b *Backend) MountIn(path string) (string, error) {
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
	// The folder is moved and not what a link leads to, so only the way to it is followed.
	above, err := ourNames.RealPath(filepath.Dir(name))
	if err != nil {
		return "", mapError(err)
	}
	mount, err := mountIn(filepath.Join(above, filepath.Base(name)))
	return mount, mapError(err)
}

// isIn reports whether a path of this computer is a folder or something below it.
func isIn(folder, path string) bool {
	return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}
