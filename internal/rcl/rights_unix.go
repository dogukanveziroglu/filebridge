//go:build unix

package rcl

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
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

func openOnDisk(name string) (opened, error) {
	// A pipe would wait for somebody who writes.
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	return openedOnDisk{f}, err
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

func (o openedOnDisk) chmod(mode fs.FileMode) error { return o.Chmod(mode) }
func (o openedOnDisk) chown(uid, gid int) error     { return o.Chown(uid, gid) }
func (o openedOnDisk) setList(list []byte) error    { return setAccessList(o.File, list) }
func (o openedOnDisk) close()                       { _ = o.Close() }

// makePrivateOnDisk returns the mode that every new file gets there, and the one that the file has.
func makePrivateOnDisk(name string) (first, now fs.FileMode, err error) {
	make := func(mode fs.FileMode) (fs.FileMode, error) {
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return 0, err
		}
		info, err := f.Stat()
		if err := errors.Join(err, f.Close()); err != nil {
			return 0, err
		}
		return info.Mode().Perm(), nil
	}
	if first, err = make(0o666); err != nil || first&forOthers == 0 {
		return first, first, err
	}
	// Somebody can have opened this one already, and would see what is written into it.
	if err := os.Remove(name); err != nil {
		return 0, 0, err
	}
	now, err = make(private)
	return first, now, err
}
