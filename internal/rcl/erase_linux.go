package rcl

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// Every mount has a number of its own on Linux, also the second one of a disk (mount --bind), for which the
// number of the device is the same. A subvolume of btrfs has another number of the device and is no mount: it
// goes with the folder around it. A mount keeps its number as long as a folder on it is open.

// toHold opens a folder without the right to read it.
const toHold = unix.O_PATH

// hasNoStatx is true once the system has shown that statx does not say the number of a mount: before Linux 5.8,
// or in a sandbox that does not know the call.
var hasNoStatx atomic.Bool

// lookAt describes something in an open folder. A link is a link, and a disk that is mounted when somebody
// needs it is not mounted for this.
func lookAt(parent int, name string) (node, error) {
	return look(parent, name, unix.AT_SYMLINK_NOFOLLOW)
}

// nodeOf describes an open folder.
func nodeOf(fd int) (node, error) { return look(fd, "", unix.AT_EMPTY_PATH) }

func look(fd int, name string, flags int) (node, error) {
	if !hasNoStatx.Load() {
		var s unix.Statx_t
		err := again(func() error {
			return unix.Statx(fd, name, flags|unix.AT_NO_AUTOMOUNT, unix.STATX_BASIC_STATS|unix.STATX_MNT_ID, &s)
		})
		switch {
		case err == nil && s.Mask&unix.STATX_MNT_ID != 0:
			return node{
				disk: s.Mnt_id, dev: unix.Mkdev(s.Dev_major, s.Dev_minor), ino: s.Ino, mode: uint32(s.Mode), uid: s.Uid,
				size: int64(s.Size), mtime: time.Unix(s.Mtime.Sec, int64(s.Mtime.Nsec)).UTC(),
			}, nil
		case err != nil && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EPERM):
			return node{}, err
		}
		// Old sandboxes say EPERM about calls that they do not know. statx itself never does.
		hasNoStatx.Store(true)
	}
	return lookWithoutStatx(fd, name, flags)
}

func lookWithoutStatx(fd int, name string, flags int) (node, error) {
	var s unix.Stat_t
	if err := again(func() error { return unix.Fstatat(fd, name, &s, flags|unix.AT_NO_AUTOMOUNT) }); err != nil {
		return node{}, err
	}
	n := node{
		dev: s.Dev, ino: s.Ino, mode: s.Mode, uid: s.Uid, size: s.Size, mtime: time.Unix(s.Mtim.Unix()).UTC(),
	}
	if name != "" {
		// Opened like this, a pipe does not wait and a link is not followed.
		var at int
		if err := again(func() (err error) {
			at, err = unix.Openat(fd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			return err
		}); err != nil {
			return node{}, err
		}
		defer func() { _ = unix.Close(at) }()
		fd = at
	}
	var err error
	n.disk, err = mountOf(fd)
	return n, err
}

// mountOf reads the number of the mount that something open is on.
func mountOf(fd int) (uint64, error) {
	text, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(fd))
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errUnsure, err) // this file is missing, and not the folder
	}
	for line := range strings.Lines(string(text)) {
		if number, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strconv.ParseUint(strings.TrimSpace(number), 10, 64)
		}
	}
	return 0, errUnsure
}

// chmodItself changes the permissions of something that the user perhaps may not open, and never of what a link leads to.
func chmodItself(name string, mode uint32) error {
	fd := -1
	err := again(func() (err error) {
		fd, err = unix.Openat(unix.AT_FDCWD, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		return err
	})
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	return again(func() error { return unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), mode) })
}

// allow gives the user the right to read and change a folder of his own. The folder is held meanwhile, so
// nothing else can get that right.
func allow(parent int, name string, disk uint64) error {
	fd, err := openAt(parent, name, unix.O_PATH|unix.O_NOFOLLOW)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	n, err := nodeOf(fd)
	switch {
	case err != nil:
		return err
	case n.disk != disk:
		return ErrDisk
	case n.uid != uint32(os.Geteuid()):
		return unix.EACCES
	}
	return again(func() error { return unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), n.mode&0o7777|0o700) })
}
