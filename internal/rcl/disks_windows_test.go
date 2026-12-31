package rcl

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDisksOnWindows(t *testing.T) {
	folder := t.TempDir()
	disks, err := disksOf(folder)
	if err != nil || len(disks) == 0 || disks[0].Inside != "" || !strings.HasPrefix(disks[0].ID, "Volume{") {
		t.Fatalf("%s: %+v, %v", folder, disks, err)
	}
	for _, name := range []string{filepath.Join(folder, "not", "there"), strings.ToUpper(folder), `\\?\` + folder} {
		if other, err := disksOf(name); err != nil || len(other) == 0 || other[0] != disks[0] {
			t.Errorf("%s: %+v, %v, want %+v", name, other, err, disks[0])
		}
	}
	drives, err := drivesOfSystem().Names()
	if err != nil {
		t.Fatal(err)
	}
	free := ""
	for letter := 'Z'; letter > 'D'; letter-- {
		if drive := string(letter) + ":"; !slices.Contains(drives, drive) {
			free = drive
			break
		}
	}
	if free == "" {
		t.Skip("every letter is a drive")
	}
	if nothing, err := disksOf(free + `\docs`); err != nil || len(nothing) != 1 || nothing[0].ID != "nothing at "+free {
		t.Errorf("a drive that is not there: %+v, %v", nothing, err)
	}
	if out, err := exec.Command("subst", free, folder).CombinedOutput(); err != nil {
		t.Skipf("%v: %s", err, out)
	}
	defer func() { _ = exec.Command("subst", free, "/d").Run() }()
	if same, err := disksOf(free + `\`); err != nil || len(same) == 0 || same[0] != disks[0] {
		t.Errorf("a letter for a folder: %+v, %v, want %+v", same, err, disks[0])
	}
}

func TestFolderBehindADrive(t *testing.T) {
	for target, want := range map[string]string{
		`\Device\LanmanRedirector\;Z:000000000001a2b3\server\Share`:            `network \\server\share`,
		`\Device\LanmanRedirector\;Z:00000000000fffff\Server\share`:            `network \\server\share`,
		`\Device\WebDavRedirector\;Y:0000000000000001\host@SSL\DavWWWRoot\dav`: `network \\host@ssl\davwwwroot\dav`,
		`\Device\RamDisk`: `\Device\RamDisk`,
	} {
		if got := folderIn(target); got != want {
			t.Errorf("%s: %s, want %s", target, got, want)
		}
	}
}
