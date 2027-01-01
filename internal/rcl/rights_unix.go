//go:build unix

package rcl

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// rightsOnDisk returns the permissions of a file that info describes.
func rightsOnDisk(name string, info fs.FileInfo) (*Rights, error) {
	list, err := accessList(name)
	r := bitsOf(info)
	r.list = list
	return &r, err
}

func bitsOf(info fs.FileInfo) Rights {
	r := Rights{mode: info.Mode().Perm()}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		r.uid, r.gid = int(stat.Uid), int(stat.Gid)
	}
	return r
}

// openedOnDisk changes the open file, whatever has its name meanwhile.
type openedOnDisk struct{ *os.File }

func openOnDisk(ctx context.Context, name string, made os.FileInfo, prove func(*os.File) error) (opened, error) {
	f, info, err := openToRead(ctx, name, false)
	if err != nil {
		return nil, err
	}
	if !isStill(made, info) {
		if err = errOther(name); info.Size() == made.Size() && prove != nil {
			err = prove(f)
		}
		if err != nil {
			return nil, errors.Join(err, f.Close())
		}
	}
	return openedOnDisk{f}, nil
}

// openThing opens a file or a folder, so that its permissions can change. A link is an error.
func openThing(ctx context.Context, name string) (changeable, error) {
	f, err := openNow(ctx, name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK)
	if errors.Is(err, fs.ErrPermission) {
		return closedThing(name), nil
	}
	if err != nil {
		return nil, err
	}
	return openedOnDisk{f}, nil
}

// closedThing is the path of something that not even its owner may open. He can change its permissions all the same, or he would never get at it
// again.
type closedThing string

func (c closedThing) chmod(mode fs.FileMode) error {
	bits := uint32(mode.Perm())
	if mode&fs.ModeSetgid != 0 {
		bits |= unix.S_ISGID
	}
	if mode&fs.ModeSticky != 0 {
		bits |= unix.S_ISVTX
	}
	if err := chmodItself(string(c), bits); err != nil {
		return &fs.PathError{Op: "change the permissions of", Path: string(c), Err: err}
	}
	return nil
}

func (closedThing) close() {}

// openToRead opens a file, but nothing else. A link is an error, unless it is followed.
func openToRead(ctx context.Context, name string, follows bool) (*os.File, os.FileInfo, error) {
	return openRegular(ctx, name, os.O_RDONLY, follows)
}

func openRegular(ctx context.Context, name string, mode int, follows bool) (*os.File, os.FileInfo, error) {
	if !follows {
		mode |= syscall.O_NOFOLLOW
	}
	f, err := openNow(ctx, name, mode|syscall.O_NONBLOCK)
	if err != nil {
		return nil, nil, err
	}
	info, err := statOnDisk(f)
	if err == nil && !info.Mode().IsRegular() {
		err = errOther(name)
	}
	if err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	return f, info, nil
}

func (o openedOnDisk) rights() (Rights, error) {
	info, err := o.Stat()
	if err != nil {
		return Rights{}, err
	}
	r := bitsOf(info)
	r.list, err = accessListOf(o.File)
	return r, err
}

func rightsOfOpened(file *os.File) (*Rights, error) {
	r, err := openedOnDisk{file}.rights()
	return &r, err
}

func (o openedOnDisk) chmod(mode fs.FileMode) error { return o.Chmod(mode) }
func (o openedOnDisk) chown(uid, gid int) error     { return o.Chown(uid, gid) }
func (o openedOnDisk) setList(list []byte) error    { return setAccessList(o.File, list) }
func (o openedOnDisk) close()                       { _ = o.Close() }

// makeOnDisk makes an empty file and leaves it open. If it replaces another one, or shuts somebody out, nobody else could ever open it. first is
// the mode that every new file gets there.
func makeOnDisk(name string, replaces, shuts bool) (file *os.File, first fs.FileMode, err error) {
	make := func(mode fs.FileMode) (*os.File, error) {
		return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	}
	if file, err = make(0o666); err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, 0, errors.Join(err, file.Close())
	}
	first = info.Mode().Perm()
	if !replaces && !shuts || first&forOthers == 0 {
		return file, first, nil
	}
	// Somebody can have opened this one already, and would see what is written into it.
	if err := errors.Join(file.Close(), os.Remove(name)); err != nil {
		return nil, 0, err
	}
	file, err = make(private)
	return file, first, err
}

// setTimeOnDisk sets the time of an open file. Only Linux has a name for it that nobody else can give to something else. Elsewhere, a
// link that has its name gets the time itself.
func setTimeOnDisk(file *os.File, t time.Time) error {
	time := unix.NsecToTimespec(t.UnixNano())
	if runtime.GOOS == "linux" {
		err := unix.UtimesNanoAt(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", file.Fd()), []unix.Timespec{time, time}, 0)
		if !errors.Is(err, os.ErrNotExist) { // without /proc
			return os.NewSyscallError("set the time of a file", err)
		}
	}
	return setTimeOfName(file.Name(), t)
}

// setTimeOfName is setTimeOnDisk for a name. A link gets the time itself.
func setTimeOfName(name string, t time.Time) error {
	time := unix.NsecToTimespec(t.UnixNano())
	err := unix.UtimesNanoAt(unix.AT_FDCWD, name, []unix.Timespec{time, time}, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, unix.EINVAL) { // such as some disks on macOS
		return os.Chtimes(name, t, t)
	}
	if err != nil {
		return &os.PathError{Op: "set the time of", Path: name, Err: err}
	}
	return nil
}
