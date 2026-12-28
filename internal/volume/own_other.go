//go:build !linux

package volume

import (
	"io/fs"
	"os"
	"syscall"
)

// OpenOwn opens a folder that the engine has made. No front shows a volume on this system, so nothing hides the folder.
func OpenOwn(place string) (path string, done func(), err error) {
	info, err := os.Lstat(place)
	if err == nil && !info.IsDir() {
		err = &fs.PathError{Op: "open", Path: place, Err: syscall.ENOTDIR}
	}
	return place, func() {}, err
}
