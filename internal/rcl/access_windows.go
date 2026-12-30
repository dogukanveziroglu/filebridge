package rcl

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// takeAccess gives a new file the access list of the one that it will replace. It has to come before the content: a new file gets the list of
// its folder, and that can let people read it who may not read the old one. If it still does that afterwards, the error is ErrTooOpen. A disk
// can also make something else of a list, such as one in a network that keeps the permissions of Unix: if fewer people can use the file then,
// that is no error.
func takeAccess(name, old string) error {
	was, list, err := accessTo(old, 0)
	switch {
	case errors.Is(err, os.ErrNotExist): // somebody has just taken it away, so this is a new file like any other
		return nil
	case errors.Is(err, windows.ERROR_NOT_SUPPORTED), errors.Is(err, windows.ERROR_INVALID_FUNCTION): // a disk without such lists
		return nil
	case err != nil:
		return err
	}
	defer func() { _ = windows.CloseHandle(was) }()
	file, now, err := accessTo(name, windows.WRITE_DAC)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(file) }()
	if sameAccess(list.String(), now.String()) {
		return nil
	}
	acl, _, err := list.DACL()
	if err != nil {
		return err
	}
	control, _, err := list.Control()
	if err != nil {
		return err
	}
	// First as the old one has it, which can go on to get what the folder allows. If that opens it for more people, such as for a file that was
	// moved here from somewhere else, the list stands alone.
	kinds := []windows.SECURITY_INFORMATION{windows.UNPROTECTED_DACL_SECURITY_INFORMATION, windows.PROTECTED_DACL_SECURITY_INFORMATION}
	if control&windows.SE_DACL_PROTECTED != 0 {
		kinds = kinds[1:]
	}
	for _, kind := range kinds {
		if err = windows.SetSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|kind, nil, nil, acl, nil); err != nil {
			break
		}
		var now *windows.SECURITY_DESCRIPTOR
		if now, err = windows.GetSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION); err != nil {
			break
		}
		if sameAccess(list.String(), now.String()) {
			return nil
		}
	}
	user, userErr := windows.GetCurrentProcessToken().GetTokenUser()
	now, nowErr := windows.GetSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if userErr == nil && nowErr == nil && isNoWider(list.String(), now.String(), user.User.Sid.String()) {
		return nil
	}
	return errors.Join(ErrTooOpen, err)
}

// finishNew gives a new file its time and brings it to the disk as long as it is open. With the access list of an old one, that can be denied
// to whoever opens it again.
func finishNew(file *os.File, t *time.Time) error {
	if t != nil {
		at := windows.NsecToFiletime(t.UnixNano())
		if err := windows.SetFileTime(windows.Handle(file.Fd()), nil, &at, &at); err != nil {
			return os.NewSyscallError("SetFileTime", err)
		}
	}
	err := file.Sync()
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
		return nil // some file systems have no such call
	}
	return err
}

// hasTime reports whether a file has a time, as exactly as Windows keeps one.
func hasTime(info os.FileInfo, t time.Time) bool {
	return info.ModTime().Equal(t.Truncate(100 * time.Nanosecond))
}

// accessTo opens a file for its access list and not for its content, so it does not matter who else has it open.
func accessTo(name string, more uint32) (windows.Handle, *windows.SECURITY_DESCRIPTOR, error) {
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, nil, err
	}
	const forAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	file, err := windows.CreateFile(path, windows.READ_CONTROL|more, forAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, nil, fmt.Errorf("cannot find out who may read %s: %w", name, err)
	}
	list, err := windows.GetSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return 0, nil, errors.Join(err, windows.CloseHandle(file))
	}
	return file, list, nil
}
