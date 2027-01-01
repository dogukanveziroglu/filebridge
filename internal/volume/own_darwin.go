package volume

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Own is an open folder that the engine has made, see OpenOwn.
type Own struct{ file *os.File }

// OpenOwn opens a folder that the engine has made. What the result does is done to that folder, whatever gets its name or is mounted there
// meanwhile. A link in its place is an error, and so is something that is mounted there already: neither is of the engine, and it must not
// change the rights of it.
//
// macOS opens no folder without a right to it. So one that is closed can be entered for a moment, as during a mount. It cannot be read: whoever looked just
// then found an empty folder, and a mirror of it would lose everything (tried).
func OpenOwn(place string) (*Own, error) {
	// The table first, because it asks nobody. A look at the place would ask whatever is mounted there, and that can be dead.
	mounts, err := mountPoints()
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(mounts, func(at string) bool { return SamePlace(at, place) }) {
		return nil, isMountedAt(place)
	}
	info, err := os.Lstat(place)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() { // also a link
		return nil, &fs.PathError{Op: "open", Path: place, Err: unix.ENOTDIR}
	}
	return openOwn(place, info, unix.Open, (*Own).Chmod)
}

// openOwn takes the two calls separately so a test can exchange the folders at the moment of the retry.
func openOwn(place string, info fs.FileInfo, open func(string, int, uint32) (int, error), restore func(*Own, fs.FileMode) error) (*Own, error) {
	const how = unix.O_SEARCH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	folder, err := open(place, how, 0)
	changed := err == unix.EACCES
	var failed error
	if changed {
		if now, err := os.Lstat(place); err != nil || !os.SameFile(info, now) {
			return nil, errors.Join(err, badPlace("Another folder has just come to %s. Try again.", place))
		}
		if err := unix.Fchmodat(unix.AT_FDCWD, place, uint32(ToMount), unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return nil, &fs.PathError{Op: "chmod", Path: place, Err: err}
		}
		folder, err = open(place, how, 0)
		if err != nil {
			// One last try only to restore the permissions. The name alone may belong to another folder by now.
			failed = &fs.PathError{Op: "open", Path: place, Err: err}
			folder, err = open(place, how, 0)
		}
	}
	if err != nil {
		if failed != nil {
			return nil, errors.Join(failed, &fs.PathError{Op: "open to restore permissions", Path: place, Err: err})
		}
		return nil, &fs.PathError{Op: "open", Path: place, Err: err}
	}
	own := &Own{os.NewFile(uintptr(folder), place)}
	if now, err := own.file.Stat(); err != nil || !os.SameFile(info, now) {
		own.Close()
		return nil, errors.Join(failed, err, badPlace("Another folder has just come to %s. Try again.", place))
	}
	if changed {
		if err := restore(own, info.Mode().Perm()); err != nil || failed != nil {
			own.Close()
			return nil, errors.Join(failed, err)
		}
	}
	return own, nil
}

// Stat describes the folder.
func (o *Own) Stat() (fs.FileInfo, error) { return o.file.Stat() }

// Chmod changes who can use it.
func (o *Own) Chmod(mode fs.FileMode) error { return o.file.Chmod(mode) }

// Open returns the folder to look into it, for which its mode has to allow that. Something else can have come to its name, and that is an error.
func (o *Own) Open() (*os.File, error) {
	place := o.file.Name()
	again, err := unix.Open(place, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: place, Err: err}
	}
	folder := os.NewFile(uintptr(again), place)
	is, err := o.Stat()
	now, nowErr := folder.Stat()
	if err = errors.Join(err, nowErr); err != nil || !os.SameFile(is, now) {
		folder.Close()
		return nil, errors.Join(err, badPlace("Another folder has just come to %s. Try again.", place))
	}
	return folder, nil
}

// closesEmpty closes the folder and reports whether certainly nothing is in it. The disks of a Mac count what is in a folder as its links, so nobody has to open
// it for that, not even for a moment.
func (o *Own) closesEmpty() bool {
	var on unix.Statfs_t
	var is unix.Stat_t
	file := int(o.file.Fd())
	if o.Chmod(Closed) != nil || unix.Fstatfs(file, &on) != nil || unix.Fstat(file, &is) != nil {
		return false
	}
	kind := unix.ByteSliceToString(on.Fstypename[:])
	return (kind == "apfs" || kind == "hfs") && is.Nlink == 2 // itself and its name
}

// Where returns the path of the folder at the moment, also if a folder above it has another name by now. It asks only the disk on which the
// folder is, and not what is mounted there. It can be called at any moment. After Close it is fs.ErrClosed.
func (o *Own) Where() (string, error) {
	path := make([]byte, unix.PathMax)
	var stays runtime.Pinner // only the system sees where it is
	stays.Pin(&path[0])
	defer stays.Unpin()
	// Not with Fd: the number of a closed file belongs to the next one that somebody opens.
	raw, err := o.file.SyscallConn()
	if err != nil {
		return "", err
	}
	var failed error
	if raw.Control(func(file uintptr) {
		_, failed = unix.FcntlInt(file, unix.F_GETPATH, int(uintptr(unsafe.Pointer(&path[0]))))
	}) != nil {
		failed = fs.ErrClosed // that is its only error, and Control says it with one that nobody can compare (read: os/rawconn.go)
	}
	if failed != nil {
		return "", &fs.PathError{Op: "fcntl", Path: o.file.Name(), Err: failed}
	}
	return filepath.Clean(unix.ByteSliceToString(path)), nil
}

// IsCovered reports whether something is mounted on the folder. It asks nobody else, so it also says that while the system is just unmounting it.
// After Close it is fs.ErrClosed.
func (o *Own) IsCovered() (bool, error) {
	const mountStatus, isMountPoint = 0x4, 0x1 // ATTR_DIR_MOUNTSTATUS, DIR_MNTSTATUS_MNTPOINT
	what := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Dirattr: mountStatus}
	var said struct{ size, status uint32 }
	raw, err := o.file.SyscallConn()
	if err != nil {
		return false, err
	}
	var failed error
	if raw.Control(func(file uintptr) {
		if _, _, e := syscall.Syscall6(unix.SYS_FGETATTRLIST, file, uintptr(unsafe.Pointer(&what)), uintptr(unsafe.Pointer(&said)), unsafe.Sizeof(said), 0, 0); e != 0 {
			failed = e
		}
	}) != nil {
		failed = fs.ErrClosed // as in Where
	}
	if failed != nil {
		return false, &fs.PathError{Op: "fgetattrlist", Path: o.file.Name(), Err: failed}
	}
	return said.status&isMountPoint != 0, nil
}

// Close ends the use of it. It can be called more than once.
func (o *Own) Close() { _ = o.file.Close() }

// mountPoints returns every folder on which something is mounted. It asks no file system.
func mountPoints() ([]string, error) {
	for {
		n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		table := make([]unix.Statfs_t, n+8) // for those that are mounted meanwhile
		if n, err = unix.Getfsstat(table, unix.MNT_NOWAIT); err != nil {
			return nil, err
		}
		if n == len(table) {
			continue // there can be more
		}
		at := make([]string, 0, n)
		for i := range table[:n] {
			at = append(at, unix.ByteSliceToString(table[i].Mntonname[:]))
		}
		return at, nil
	}
}
