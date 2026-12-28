package rcl

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// listName is where Linux keeps the access list of a file.
const listName = "system.posix_acl_access"

// accessList returns the access list of a file, or nil if it has none, or if its disk knows no such lists.
func accessList(name string) ([]byte, error) {
	return readList(func(to []byte) (int, error) { return unix.Lgetxattr(name, listName, to) })
}

func accessListOf(f *os.File) ([]byte, error) {
	return readList(func(to []byte) (int, error) { return unix.Fgetxattr(int(f.Fd()), listName, to) })
}

// handleOf returns what name_to_handle_at says about an open file, or "" if its disk has no such handles.
func handleOf(f *os.File) string {
	handle, _, err := unix.NameToHandleAt(int(f.Fd()), "", unix.AT_EMPTY_PATH)
	if err != nil {
		return ""
	}
	return string(handle.Bytes())
}

func readList(read func(to []byte) (int, error)) ([]byte, error) {
	list := make([]byte, 64<<10) // the most that the system allows
	switch n, err := read(list); {
	case errors.Is(err, unix.ENODATA), errors.Is(err, unix.EOPNOTSUPP):
		return nil, nil
	case err != nil:
		return nil, os.NewSyscallError("getxattr", err)
	default:
		return list[:n], nil
	}
}

func setAccessList(f *os.File, list []byte) error {
	if list == nil {
		return os.NewSyscallError("fremovexattr", unix.Fremovexattr(int(f.Fd()), listName))
	}
	return os.NewSyscallError("fsetxattr", unix.Fsetxattr(int(f.Fd()), listName, list, 0))
}
