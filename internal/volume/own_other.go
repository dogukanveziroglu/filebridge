//go:build !linux && !darwin

package volume

import (
	"io/fs"
	"os"
	"syscall"
)

// Own is a folder that the engine has made, see OpenOwn.
type Own struct{ path string }

// OpenOwn opens a folder that the engine has made. No front shows a volume on this system, so nothing hides the folder.
func OpenOwn(place string) (*Own, error) {
	info, err := os.Lstat(place)
	if err == nil && !info.IsDir() {
		err = &fs.PathError{Op: "open", Path: place, Err: syscall.ENOTDIR}
	}
	if err != nil {
		return nil, err
	}
	return &Own{place}, nil
}

// Stat describes the folder.
func (o *Own) Stat() (fs.FileInfo, error) { return os.Lstat(o.path) }

// Chmod changes who can use it.
func (o *Own) Chmod(mode fs.FileMode) error { return os.Chmod(o.path, mode) }

// Open returns the folder to look into it.
func (o *Own) Open() (*os.File, error) { return os.Open(o.path) }

// closesEmpty is for macOS.
func (o *Own) closesEmpty() bool { return false }

// Where returns the path of the folder.
func (o *Own) Where() (string, error) { return o.path, nil }

// Close ends the use of it.
func (o *Own) Close() {}
