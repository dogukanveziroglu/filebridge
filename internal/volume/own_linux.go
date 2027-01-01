package volume

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// Own is an open folder that the engine has made, see OpenOwn.
type Own struct {
	path string // leads to it, whatever gets its name or is mounted there meanwhile

	mu     sync.Mutex // for Where and Close: the number of a closed file belongs to the next one that somebody opens
	folder int        // -1 if it is closed
}

// OpenOwn opens a folder that the engine has made. What the result does is done to that folder, whatever gets its name or is mounted there
// meanwhile. A link in its place is an error, and so is something that is mounted there already: neither is of the engine, and it must not
// change the rights of it. No right to look into the folder is needed.
func OpenOwn(place string) (*Own, error) {
	const only = unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC
	above, err := unix.Open(filepath.Dir(place), only, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: filepath.Dir(place), Err: err}
	}
	defer unix.Close(above)
	folder, err := unix.Openat(above, filepath.Base(place), only|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: place, Err: err}
	}
	outside, err := mountOf(above)
	if err == nil {
		var inside string
		if inside, err = mountOf(folder); err == nil && inside != outside {
			err = isMountedAt(place)
		}
	}
	if err != nil {
		unix.Close(folder)
		return nil, err
	}
	return &Own{folder: folder, path: fmt.Sprintf("/proc/self/fd/%d", folder)}, nil
}

// Stat describes the folder.
func (o *Own) Stat() (fs.FileInfo, error) { return os.Stat(o.path) }

// Chmod changes who can use it.
func (o *Own) Chmod(mode fs.FileMode) error { return os.Chmod(o.path, mode) }

// Open returns the folder to look into it, for which its mode has to allow that.
func (o *Own) Open() (*os.File, error) { return os.Open(o.path) }

// closesEmpty is for macOS. Here only a look into the folder says whether it is empty.
func (o *Own) closesEmpty() bool { return false }

// Where returns the path of the folder at the moment, also if a folder above it has another name by now. It asks no file system, and can be called at any
// moment, also after Close.
func (o *Own) Where() (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.folder < 0 {
		return "", fs.ErrClosed
	}
	return os.Readlink(o.path)
}

// Close ends the use of it. It can be called more than once.
func (o *Own) Close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.folder >= 0 {
		unix.Close(o.folder)
		o.folder = -1
	}
}

// mountOf returns the id of the mount to which an open file belongs. The device would not tell two folders of one disk apart (mount --bind).
func mountOf(file int) (string, error) {
	about, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", file))
	if err != nil {
		return "", err
	}
	_, id, _ := strings.Cut(string(about), "\nmnt_id:")
	id, _, _ = strings.Cut(id, "\n")
	return strings.TrimSpace(id), nil
}
