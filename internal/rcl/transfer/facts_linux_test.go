package transfer

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// A stick with FAT and the share of a NAS are folders of this computer that ignore case, and an SFTP server can have such a disk, too. If a run did not know it,
// a file whose name got another case would be copied over itself, and then deleted under its old name.
func TestFactsOnADiskThatIgnoresCase(t *testing.T) {
	if !withDisks(t) {
		return
	}
	disk := t.TempDir()
	mount(t, "tmpfs", disk, "tmpfs", "casefold")
	for _, name := range []string{"backup", "42", "7/backup"} {
		folder(t, disk, name)
	}
	for _, name := range []string{"backup", "42"} {
		if out, err := exec.Command("chattr", "+F", filepath.Join(disk, name)).CombinedOutput(); err != nil {
			t.Skipf("%v: %s", err, out)
		}
	}
	folder(t, disk, "backup/Photos") // which gets the rule of the folder around it
	folder(t, disk, "42/Photos")
	files := New(runtime)
	for name, make := range map[string]func(root string) *target{
		"local":   func(root string) *target { return onDisk(t, connect(t, "local", root, nil), root) },
		"openssh": func(root string) *target { return openSSHOn(t, root, nil) },
	} {
		to := make(disk)
		for path, want := range map[string]bool{
			"backup/Photos": true, "42/Photos": true, "7/backup": false, "7": false,
			"42": name == "local", // it has no letter in its name, and only on this computer does somebody look for one in it
			"":   false,
			// None of these is there yet, and each is made on the disk of the folder around it.
			"backup/Photos/none": true, "backup/Photos/1/none": true, "7/none": false, "none": false,
		} {
			if facts, err := files.Facts(t.Context(), to.at(path)); err != nil || facts.IgnoreCase != want {
				t.Errorf("%s, %q: ignore_case is %v, want %v; %v", name, path, facts.IgnoreCase, want, err)
			}
		}
	}
	// The connection leads into it, so the folder has no name in that.
	if facts, err := files.Facts(t.Context(), openSSHOn(t, filepath.Join(disk, "backup/Photos"), nil).at("")); err != nil || !facts.IgnoreCase {
		t.Errorf("the root of a connection: %+v, %v", facts, err)
	}
}
