package vault

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// icacls changes the access list of a file or a folder.
func icacls(t *testing.T, path string, args ...string) {
	t.Helper()
	if out, err := exec.Command("icacls", append([]string{path}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("icacls %s %q: %v\n%s", path, args, err, out)
	}
}

// ownFolder returns a folder that is closed to all others, as a home folder is. That for temporary files need not be.
func ownFolder(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	icacls(t, dir, "/inheritance:r", "/grant:r", "*"+user.User.Sid.String()+":(OI)(CI)F", "*"+sidSystem+":(OI)(CI)F", "*"+sidAdministrators+":(OI)(CI)F")
	return dir
}

func TestFileOnWindows(t *testing.T) {
	dir := ownFolder(t)
	testSource(t, File{}, filepath.Join(dir, "key"), filepath.Join(dir, "other key"))
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the folder is not empty afterwards: %v, %v", left, err)
	}
}

// What the system says about a folder of the user has to be private, or nobody could use a key file at its usual places.
func TestKeyFileInTheHomeFolder(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, "filebridge-test-")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := (File{}).Put(newContext(t), filepath.Join(dir, "key"), newKey(1)); err != nil {
		t.Error(err)
		out, _ := exec.Command("icacls", dir).CombinedOutput()
		t.Logf("%s", out)
	}
}

func TestFileThatOthersCanUseOnWindows(t *testing.T) {
	for name, test := range map[string]struct {
		args []string
		text string // empty: it is still private
	}{
		"everyone reads":      {[]string{"/grant", "*S-1-1-0:R"}, "open to other users (Everyone)"},
		"the users read":      {[]string{"/grant", "*S-1-5-32-545:R"}, `open to other users (BUILTIN\Users)`},
		"somebody writes":     {[]string{"/grant", "*S-1-5-11:(WD)"}, "open to other users"},
		"somebody deletes":    {[]string{"/grant", "*S-1-5-11:(D)"}, "open to other users"},
		"others see its size": {[]string{"/grant", "*S-1-1-0:(RA,RC,S)"}, ""},
		"others are shut out": {[]string{"/deny", "*S-1-5-7:R"}, ""}, // who has not signed in
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(ownFolder(t), "key")
			if err := (File{}).Put(newContext(t), path, newKey(1)); err != nil {
				t.Fatal(err)
			}
			icacls(t, path, test.args...)
			key, err := (File{}).Get(newContext(t), path)
			switch {
			case test.text == "" && err != nil:
				t.Errorf("got %v, want the key", err)
			case test.text != "" && (err == nil || key != nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), test.text)):
				t.Errorf("got %d bytes, %v; want a refusal with %q", len(key), err, test.text)
			}
			if test.text != "" {
				if err := (File{}).Delete(newContext(t), path); err == nil {
					t.Error("it was deleted")
				}
			}
		})
	}
}

// An account that is gone, or one of another computer, stays in a list with its number. icacls adds none like that.
func TestFileThatAnUnknownAccountCanUse(t *testing.T) {
	const nobody = "S-1-5-21-1111111111-2222222222-3333333333-1001"
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ownFolder(t), "key")
	if err := (File{}).Put(newContext(t), path, newKey(1)); err != nil {
		t.Fatal(err)
	}
	list, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FR;;;" + nobody + ")")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := list.DACL()
	if err != nil {
		t.Fatal(err)
	}
	const only = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, only, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := (File{}).Get(newContext(t), path); err == nil || !strings.Contains(err.Error(), "open to other users ("+nobody+")") {
		t.Errorf("got %v, want a refusal", err)
	}
}

// A file without a list is open to everybody, and one with an empty list to nobody.
func TestFileWithoutAnAccessList(t *testing.T) {
	path := filepath.Join(ownFolder(t), "key")
	if err := (File{}).Put(newContext(t), path, newKey(1)); err != nil {
		t.Fatal(err)
	}
	const only = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, only, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := (File{}).Get(newContext(t), path); err == nil || !strings.Contains(err.Error(), "open to all users") {
		t.Errorf("got %v, want a refusal", err)
	}
}

// The key never gets into a folder whose files others can read, and nothing stays there.
func TestKeyIsNotWrittenWhereOthersReadOnWindows(t *testing.T) {
	dir := ownFolder(t)
	icacls(t, dir, "/grant", "*S-1-5-32-545:(OI)(CI)R")
	err := (File{}).Put(newContext(t), filepath.Join(dir, "key"), newKey(1))
	if err == nil || !strings.Contains(err.Error(), "does not keep a key safe") {
		t.Errorf("Put: %v, want a refusal", err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the folder has %v, %v", left, err)
	}
}

func TestPutNeverReplacesOnWindows(t *testing.T) {
	path := filepath.Join(ownFolder(t), "key")
	if err := os.WriteFile(path, []byte("something of the user"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (File{}).Put(newContext(t), path, newKey(1)); err == nil || !strings.Contains(err.Error(), "not replaced") {
		t.Errorf("Put: %v, want an error that says so", err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "something of the user" {
		t.Errorf("it was changed: %q, %v", content, err)
	}
}
