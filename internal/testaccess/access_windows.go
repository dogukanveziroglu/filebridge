package testaccess

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"

	"golang.org/x/sys/windows"
)

// A mode closes nothing on Windows. Whoever may delete a file can also take it out of its folder, so the files get a line of the list too.
func shut(folder string) error {
	return errors.Join(LikePeople(), Icacls(folder, "/deny", Me()+":(AD,WD,DC)", Me()+":(OI)(CI)(NP)(IO)(DE)"))
}

func unshut(folder string) error { return Icacls(folder, "/remove:d", Me()) }

// Icacls changes the access list of a file or a folder.
func Icacls(path string, args ...string) error {
	if out, err := exec.Command("icacls", append([]string{path}, args...)...).CombinedOutput(); err != nil {
		return fmt.Errorf("icacls %s %q: %w: %s", path, args, err, out)
	}
	return nil
}

// Me is the user of this process, as icacls wants it.
func Me() string {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		panic(err)
	}
	return "*" + user.User.Sid.String()
}

// LikePeople lets access lists count for this process. They do not for what an administrator starts in Git Bash, because that switches on the
// rights with which programs make backups.
var LikePeople = sync.OnceValue(func() error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	for _, name := range []string{"SeBackupPrivilege", "SeRestorePrivilege"} {
		text, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return err
		}
		off := windows.Tokenprivileges{PrivilegeCount: 1} // with no attribute, so it is off
		if err := windows.LookupPrivilegeValue(nil, text, &off.Privileges[0].Luid); err != nil {
			return err
		}
		if err := windows.AdjustTokenPrivileges(token, false, &off, 0, nil, nil); err != nil {
			return err
		}
	}
	return nil
})
