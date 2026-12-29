package volume

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// OpenOwn opens a folder that the engine has made. The path that it returns leads to that folder until done is called, whatever gets its
// name or is mounted there meanwhile. A link in its place is an error, and so is something that is mounted there already: neither is of the
// engine, and it must not change the rights of it. No right to look into the folder is needed.
func OpenOwn(place string) (path string, done func(), err error) {
	const only = unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC
	above, err := unix.Open(filepath.Dir(place), only, 0)
	if err != nil {
		return "", nil, &fs.PathError{Op: "open", Path: filepath.Dir(place), Err: err}
	}
	defer unix.Close(above)
	folder, err := unix.Openat(above, filepath.Base(place), only|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", nil, &fs.PathError{Op: "open", Path: place, Err: err}
	}
	outside, err := mountOf(above)
	if err == nil {
		var inside string
		if inside, err = mountOf(folder); err == nil && inside != outside {
			err = badPlace("Something else is mounted at %s. Unmount that first, or choose another place.", place)
		}
	}
	if err != nil {
		unix.Close(folder)
		return "", nil, err
	}
	return fmt.Sprintf("/proc/self/fd/%d", folder), func() { unix.Close(folder) }, nil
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
