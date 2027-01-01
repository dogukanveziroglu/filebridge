package spool

import (
	"errors"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// free is what this user can still have there.
func free(folder string) (int64, error) {
	path, err := windows.UTF16PtrFromString(folder)
	if err != nil {
		return 0, err
	}
	var room uint64
	if err := windows.GetDiskFreeSpaceEx(path, &room, nil, nil); err != nil {
		return 0, &os.PathError{Op: "GetDiskFreeSpaceEx", Path: folder, Err: err}
	}
	return int64(min(room, mostFree)), nil
}

// room is the size, because no file of a spool has holes on NTFS.
func room(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func own(*os.File) (int64, error) { return 0, errors.ErrUnsupported }

func clone(f, from *os.File) error { return errors.ErrUnsupported }

func isFull(err error) bool {
	for _, full := range []error{windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL, windows.ERROR_DISK_QUOTA_EXCEEDED, syscall.ENOSPC, syscall.EDQUOT} {
		if errors.Is(err, full) {
			return true
		}
	}
	return false
}

// openFile opens a file so that it can be deleted meanwhile, as on every other system. Go does not do that by itself. Then nothing that was sent could go, and
// all of it would count until the next start.
func openFile(path string, flags int) (diskFile, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	how := uint32(windows.OPEN_EXISTING)
	if flags&os.O_CREATE != 0 {
		how = windows.CREATE_NEW
	}
	const all = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, all, nil, how, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return file{os.NewFile(uintptr(h), path)}, nil
}

// The times that a file can have. Windows begins in 1601, and what Go reads from a disk there ends in 2262: a later time would be one of the 19th century for
// everybody who looks, also at the server. As on every disk, a time before or after that becomes the first or the last one.
var firstTime, lastTime = time.Date(1678, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2262, 1, 1, 0, 0, 0, 0, time.UTC)

func setTime(f *os.File, at time.Time) error {
	if at.Before(firstTime) {
		at = firstTime
	} else if at.After(lastTime) {
		at = lastTime
	}
	if err := os.Chtimes(f.Name(), at, at); !isMissing(err) {
		return err
	}
	return nil // a file that has lost its name goes nowhere, so nobody asks for its time
}
