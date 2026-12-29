package rcl

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// Every mounted disk of a Mac has a number of the device of its own, and there is no second mount of the same
// one.

const toHold = unix.O_RDONLY

// lookAt describes something in an open folder, and a link as a link.
func lookAt(parent int, name string) (node, error) {
	var s unix.Stat_t
	err := again(func() error { return unix.Fstatat(parent, name, &s, unix.AT_SYMLINK_NOFOLLOW) })
	return newNode(&s), err
}

// nodeOf describes an open folder.
func nodeOf(fd int) (node, error) {
	var s unix.Stat_t
	err := again(func() error { return unix.Fstat(fd, &s) })
	return newNode(&s), err
}

func newNode(s *unix.Stat_t) node {
	return node{
		disk: uint64(s.Dev), dev: uint64(s.Dev), ino: s.Ino, mode: uint32(s.Mode), uid: s.Uid,
		size: s.Size, mtime: time.Unix(s.Mtim.Unix()).UTC(),
	}
}

// chmodItself changes the permissions of something that the user perhaps may not open, and never of what a link leads to.
func chmodItself(name string, mode uint32) error {
	return again(func() error { return unix.Fchmodat(unix.AT_FDCWD, name, mode, unix.AT_SYMLINK_NOFOLLOW) })
}

// allow gives the user the right to read and change a folder of his own. Nobody can hold a folder that he may
// not read, but this call does not follow a link, and the caller looks at the folder that he then opens.
func allow(parent int, name string, disk uint64) error {
	n, err := lookAt(parent, name)
	switch {
	case err != nil:
		return err
	case n.disk != disk:
		return ErrDisk
	case !n.isFolder() || n.uid != uint32(os.Geteuid()):
		return unix.EACCES
	}
	return again(func() error {
		return unix.Fchmodat(parent, name, n.mode&0o7777|0o700, unix.AT_SYMLINK_NOFOLLOW)
	})
}
