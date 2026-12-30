package home

import (
	"fmt"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/vault"

	"golang.org/x/sys/windows"
)

// shut closes a folder for all others. A mode does nothing for that here. What somebody makes has the access list of the folder around it, and only that
// of a home folder is closed: directly on a disk, as in D:\filebridge, every user of the computer can read and change what others put there. That
// would be the key with which a client gets all rights at the engine.
func shut(dir string) error {
	others, isForeign, err := vault.Others(dir)
	if err != nil || len(others) == 0 || isForeign {
		return errOthers(dir, others, isForeign, err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	// The system, the administrators and the user, for the folder and for all that is in it. The P keeps out what the folder around it allows.
	list, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	acl, _, err := list.DACL()
	if err != nil {
		return err
	}
	const only = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, only, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("%s can be used by others (%s), and cannot be closed for them: %w", dir, strings.Join(others, ", "), err)
	}
	return checkOwner(dir) // a disk can take the list and keep another one, or none
}

// checkOwner returns an error if anybody but the user of this process, the administrators and the system can use a file or a folder.
func checkOwner(path string) error {
	others, isForeign, err := vault.Others(path)
	return errOthers(path, others, isForeign, err)
}

func isClosed(dir string) bool { return checkOwner(dir) == nil }

func errOthers(path string, others []string, isForeign bool, err error) error {
	switch {
	case err != nil:
		return err
	case isForeign:
		return fmt.Errorf("%s belongs to another user (%s), so it is not used", path, others[0])
	case len(others) > 0:
		return fmt.Errorf("%s can be used by others (%s), so it is not used", path, strings.Join(others, ", "))
	}
	return nil
}

// checkPlace has nothing to look at. Whoever puts another folder in the place of ours owns that, and shut refuses it. And nobody can take ours away
// as long as the engine has something in it open.
func checkPlace(string) error { return nil }
