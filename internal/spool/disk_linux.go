package spool

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func free(folder string) (int64, error) {
	var is unix.Statfs_t
	if err := unix.Statfs(folder, &is); err != nil {
		return 0, &os.PathError{Op: "statfs", Path: folder, Err: err}
	}
	over, room := bits.Mul64(is.Bavail, uint64(is.Frsize))
	if over != 0 || room > mostFree {
		return mostFree, nil
	}
	return int64(room), nil
}

func room(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Sys().(*syscall.Stat_t).Blocks * 512, nil // of this size on every disk
}

// own asks for the parts of a file on the disk, as filefrag does it (FS_IOC_FIEMAP in linux/fs.h, and linux/fiemap.h). btrfs and XFS say which
// of them other files have too. A disk in memory has no answer.
func own(f *os.File) (sum int64, err error) {
	const (
		call             = 0xC020660B
		isLast, isShared = 1, 0x2000
	)
	var ask struct {
		start, length           uint64
		flags, found, places, _ uint32
		parts                   [100]struct {
			at, onDisk, length uint64
			_                  [2]uint64
			flags              uint32
			_                  [3]uint32
		}
	}
	for range 10 { // or others would wait too long for a file in very many parts
		ask.length, ask.places = math.MaxUint64-ask.start, uint32(len(ask.parts))
		if _, _, failed := unix.Syscall(unix.SYS_IOCTL, f.Fd(), call, uintptr(unsafe.Pointer(&ask))); failed != 0 {
			return 0, &os.PathError{Op: "fiemap", Path: f.Name(), Err: failed}
		}
		if ask.found == 0 {
			return sum, nil
		}
		for _, part := range ask.parts[:ask.found] {
			if part.flags&isShared == 0 {
				sum += int64(part.length)
			}
			if part.flags&isLast != 0 {
				return sum, nil
			}
			ask.start = part.at + part.length
		}
	}
	return 0, errors.ErrUnsupported
}

// setTime works by the open file, because that can have lost its name. It also takes the years that os.Chtimes cannot.
func setTime(f *os.File, at time.Time) error {
	t, err := unix.TimeToTimespec(at)
	if err == nil {
		err = unix.UtimesNanoAt(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", f.Fd()), []unix.Timespec{t, t}, 0)
	}
	if err != nil {
		return &os.PathError{Op: "utimensat", Path: f.Name(), Err: err}
	}
	return nil
}

// clone works on disks that can share blocks, such as btrfs and XFS.
func clone(f, from *os.File) error { return unix.IoctlFileClone(int(f.Fd()), int(from.Fd())) }
