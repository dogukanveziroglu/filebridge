package vault

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// checkPrivate returns an error if anybody but the user of this process, the administrators and the system can read or change the key
// file f. The error calls it path. The mode of a file says nothing about that here, but its access list does.
func checkPrivate(f *os.File, path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("filebridge cannot find out who can read the key file %s: %w", path, err)
	}
	list, err := accessOf(f)
	if err != nil {
		return fmt.Errorf("filebridge cannot find out who can read the key file %s: %w", path, err)
	}
	return list.check(path, user.User.Sid.String(), nameOfSID)
}

// Others returns who can use a folder of this computer, or what is in it, besides the user of this process, the administrators and the system, as
// people call them. isForeign says that the folder belongs to one of them, who can open it for himself at any time. path can also be a file.
func Others(path string) (who []string, isForeign bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, false, err
	}
	list, err := accessOf(f)
	switch {
	case err != nil:
		return nil, false, err
	case list.isOpen:
		return []string{"all users, because its disk does not keep who may use it"}, false, nil
	case !isAllowed(list.owner, user.User.Sid.String()):
		return []string{nameOfSID(list.owner)}, true, nil
	}
	for _, sid := range list.ofFolder().others(user.User.Sid.String()) {
		who = append(who, nameOfSID(sid))
	}
	return who, false, nil
}

// The kinds of lines in an access list that golang.org/x/sys has no names for. See ACE_HEADER in the documentation of Windows.
const (
	deniesObject         = 6
	deniesCallback       = 10
	deniesCallbackObject = 12
)

func accessOf(f *os.File) (accessList, error) {
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return accessList{}, err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return accessList{}, err
	}
	list := accessList{owner: owner.String()}
	acl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || err == nil && acl == nil {
		list.isOpen = true
		return list, nil
	}
	if err != nil {
		return accessList{}, err
	}
	for i := range uint32(acl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return accessList{}, err
		}
		line := accessLine{isForNew: ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0}
		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			line.mask = uint32(ace.Mask)
			line.who = (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		case windows.ACCESS_DENIED_ACE_TYPE, deniesObject, deniesCallback, deniesCallbackObject:
			line.denies = true
		default:
			line.isUnknown = true
		}
		list.lines = append(list.lines, line)
	}
	return list, nil
}

// nameOfSID returns what Windows calls a user or a group, such as BUILTIN\Users, or the SID itself for one that is gone.
func nameOfSID(text string) string {
	sid, err := windows.StringToSid(text)
	if err != nil {
		return text
	}
	account, domain, _, err := sid.LookupAccount("")
	switch {
	case err != nil:
		return text
	case domain == "":
		return account
	}
	return domain + `\` + account
}
