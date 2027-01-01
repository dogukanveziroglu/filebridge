package edits

import (
	"errors"
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// changedAt is zero, because the list of a folder does not say it.
func changedAt(fs.FileInfo) time.Time { return time.Time{} }

// isWritten reports whether some program has a file open for writing: then nobody can open it without allowing that.
// isUnsure is for a Mac.
func isWritten(file string) (is, isUnsure bool) {
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return false, false
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err == nil {
		_ = windows.CloseHandle(h)
	}
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION), false
}

// isHeld reports whether nobody can delete a file now, because a program has opened it without allowing that. Many that only show a file do so.
func isHeld(file string) bool {
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(name, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err == nil {
		_ = windows.CloseHandle(h)
	}
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}

// openToRead lets an editor write or rename the open file. Windows can still refuse a MoveFileEx that replaces an open destination.
func openToRead(file string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: file, Err: err}
	}
	return os.NewFile(uintptr(h), file), nil
}
