package rcl

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

// The disk of an image is mounted in a folder, and is another one than that of the folder.
func TestDisksOnMacOS(t *testing.T) {
	folder := t.TempDir()
	place := filepath.Join(folder, "Usb Stick")
	if err := os.Mkdir(place, 0o700); err != nil {
		t.Fatal(err)
	}
	of := func(name string) []Disk {
		t.Helper()
		disks, err := disksOf(name)
		if err != nil || len(disks) == 0 || disks[0].Inside != "" {
			t.Fatalf("%s: %+v, %v", name, disks, err)
		}
		return disks
	}
	before := of(place)
	if !regexp.MustCompile(`^[0-9A-F]{8}(-[0-9A-F]{4}){3}-[0-9A-F]{12}$`).MatchString(before[0].ID) {
		t.Errorf("the disk of the user has the id %q", before[0].ID)
	}
	if home, err := os.UserHomeDir(); err == nil && of(home)[0] != of("/Users")[0] {
		t.Errorf("%s is on %+v, and /Users on %+v", home, of(home)[0], of("/Users")[0])
	}
	image := filepath.Join(t.TempDir(), "image.dmg")
	for _, words := range [][]string{{"create", "-size", "20m", "-fs", "HFS+", "-volname", "filebridge", image}, {"attach", "-nobrowse", "-mountpoint", place, image}} {
		if out, err := exec.Command("hdiutil", words...).CombinedOutput(); err != nil {
			t.Skipf("no disk can be mounted: %v: %s", err, out)
		}
	}
	detach := func() error { return exec.Command("hdiutil", "detach", "-force", place).Run() }
	defer func() { _ = detach() }()
	now := of(filepath.Join(place, "not", "there"))
	if now[0] == before[0] {
		t.Errorf("with the disk it is still %+v", now[0])
	}
	if above := of(folder); len(above) != 2 || above[0] != before[0] || above[1] != (Disk{Inside: "Usb Stick", ID: now[0].ID}) {
		t.Errorf("from above: %+v", above)
	}
	if err := detach(); err != nil {
		t.Fatal(err)
	}
	if after := of(place); after[0] != before[0] {
		t.Errorf("without the disk: %+v, want %+v", after[0], before[0])
	}
}
