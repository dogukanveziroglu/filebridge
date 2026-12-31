package rcl

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"github.com/rclone/rclone/lib/file"
	"golang.org/x/sys/windows"
)

// makeOnDisk makes an empty file and leaves it open. If it replaces another one, nobody else could ever open it, until takeAccess: a new file has the
// list of its folder, and whoever has opened it before it gets another one would see what is written into it later. All others keep the list of the
// folder, also if a program wants to shut somebody out: that is a mode, which nothing keeps here. first is the mode that every new file gets there.
func makeOnDisk(name string, replaces, _ bool) (out *os.File, first fs.FileMode, err error) {
	if !replaces {
		out, err = file.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666) // others may rename it meanwhile
		return out, 0, err
	}
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, 0, err
	}
	access := uint32(windows.GENERIC_WRITE | windows.READ_CONTROL | windows.WRITE_DAC)
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	var only *windows.SecurityAttributes
	if isInNetwork(name) {
		// Not every server knows what a list for the owner means. But each one keeps others out of what is open.
		share = windows.FILE_SHARE_DELETE
	} else {
		list, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;OW)")
		if err != nil {
			return nil, 0, err
		}
		only = &windows.SecurityAttributes{SecurityDescriptor: list}
		only.Length = uint32(unsafe.Sizeof(*only))
		access |= windows.DELETE // see takeAccess
	}
	h, err := windows.CreateFile(path, access, share, only, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, 0, err
	}
	return os.NewFile(uintptr(h), name), 0, nil
}

// isInNetwork reports whether a full path is on a disk of another computer.
func isInNetwork(name string) bool {
	disk, err := windows.UTF16PtrFromString(filepath.VolumeName(name) + `\`)
	return err == nil && windows.GetDriveType(disk) == windows.DRIVE_REMOTE
}

// takeAccess gives a new file of makeOnDisk the access list of the one that it will replace. It has to come before the content, and never asks for the
// new file by its name, which somebody can have given to another one. took is the file from then on, in every case. If more people can use it than the
// old one, the error is ErrTooOpen. A disk can also make something else of a list, such as one in a network that keeps the permissions of Unix: if fewer
// people can use the file then, that is no error.
func takeAccess(made *os.File, old string) (took *os.File, err error) {
	was, list, err := accessTo(old, 0)
	switch {
	case isMissing(err): // somebody has just taken it away, so this is a new file like any other
		return made, likeEveryFile(made)
	case errors.Is(err, windows.ERROR_NOT_SUPPORTED), errors.Is(err, windows.ERROR_INVALID_FUNCTION): // a disk without such lists
		return made, nil
	case err != nil:
		return made, err
	}
	defer func() { _ = windows.CloseHandle(was) }()
	if now, err := accessOfOpened(made); err != nil || sameAccess(list.String(), now) {
		return made, err
	}
	acl, _, err := list.DACL()
	if err != nil && !errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		return made, err
	}
	if acl == nil { // everybody may do everything with the old one, which is not the same as a list with nobody in it
		return made, setAccess(made, nil, windows.PROTECTED_DACL_SECURITY_INFORMATION)
	}
	control, _, err := list.Control()
	if err != nil {
		return made, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return made, err
	}
	take := func(kind windows.SECURITY_INFORMATION) (isSame, isWider bool, err error) {
		if err := setAccess(made, acl, kind); err != nil {
			return false, true, err
		}
		now, err := accessOfOpened(made)
		return sameAccess(list.String(), now), !isNoWider(list.String(), now, user.User.Sid.String()), err
	}
	// First as the old one has it, which can go on to get what the folder allows.
	if control&windows.SE_DACL_PROTECTED == 0 {
		isSame, isWider, err := take(windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
		if isSame {
			return made, nil
		}
		// That can open it for more people, such as if the old one was moved here from somewhere else. Then the list stands alone, and because
		// somebody can have opened this file meanwhile, there has to be another one.
		if err == nil && isWider && !isInNetwork(made.Name()) {
			if made, err = makeAgain(made); err != nil {
				return made, err
			}
		}
	}
	isSame, isWider, err := take(windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if isSame || err == nil && !isWider {
		return made, nil
	}
	return made, errors.Join(ErrTooOpen, err)
}

// isWiderThan reports whether more people can use a half than the file that it will replace. The old one can have got another list since takeAccess, and to
// give the half that one now would not keep out whoever has it open.
func isWiderThan(half, old string) (bool, error) {
	was, list, err := accessTo(old, 0)
	switch {
	case isMissing(err), errors.Is(err, windows.ERROR_NOT_SUPPORTED), errors.Is(err, windows.ERROR_INVALID_FUNCTION):
		return false, nil
	case err != nil:
		return false, err
	}
	_ = windows.CloseHandle(was)
	if acl, _, err := list.DACL(); err == nil && acl == nil { // everybody may do everything with the old one
		return false, nil
	}
	is, now, err := accessTo(half, 0)
	if err != nil {
		return false, err
	}
	_ = windows.CloseHandle(is)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false, err
	}
	return !isNoWider(list.String(), now.String(), user.User.Sid.String()), nil
}

// makeAgain puts a new file of makeOnDisk in the place of one in which nothing is yet.
func makeAgain(made *os.File) (*os.File, error) {
	n, err := nodeOf(windows.Handle(made.Fd()))
	if err == nil {
		_, err = remove(windows.Handle(made.Fd()), n)
	}
	if err != nil {
		return made, err
	}
	_ = made.Close()
	again, _, err := makeOnDisk(made.Name(), true, false)
	if err != nil {
		return made, err
	}
	return again, nil
}

// setAccess is changed by tests.
var setAccess = func(made *os.File, acl *windows.ACL, kind windows.SECURITY_INFORMATION) error {
	return windows.SetSecurityInfo(windows.Handle(made.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|kind, nil, nil, acl, nil)
}

func accessOfOpened(made *os.File) (string, error) {
	now, err := windows.GetSecurityInfo(windows.Handle(made.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	return now.String(), nil
}

// likeEveryFile gives a new file of makeOnDisk the list that every new file gets in its folder.
func likeEveryFile(made *os.File) error {
	if isInNetwork(made.Name()) {
		return nil // it has that
	}
	list, err := windows.SecurityDescriptorFromString("D:")
	if err != nil {
		return err
	}
	none, _, err := list.DACL()
	if err != nil {
		return err
	}
	return setAccess(made, none, windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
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
	return Sync(file)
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
