package home

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// An external disk is so by itself that everybody can use what is on it. As soon as it keeps to its owners, it is as good as any other one.
func TestDiskThatIgnoresOwnership(t *testing.T) {
	for owners, isRefused := range map[string]bool{"off": true, "on": false} {
		t.Run("owners "+owners, func(t *testing.T) {
			disk := attach(t, owners)
			info, err := os.Stat(disk)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("the disk has the mode %s, %+v, and ignores its owners: %t", info.Mode(), info.Sys(), ignoresOwners(disk))
			if err := os.Chmod(disk, 0o755); err != nil { // some begin with a folder for everybody, which is another reason to refuse it
				t.Fatal(err)
			}
			dirs, err := Resolve(filepath.Join(disk, "home"))
			if err != nil {
				t.Fatal(err)
			}
			err = dirs.Create()
			switch {
			case isRefused && (err == nil || !strings.Contains(err.Error(), "Ignore ownership on this volume")):
				t.Errorf("got %v", err)
			case !isRefused && err != nil:
				t.Error(err)
			case !isRefused:
				if err := dirs.WriteRuntime(example("token")); err != nil {
					t.Fatal(err)
				}
				if _, err := dirs.ReadRuntime(); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

var wholeDisk = regexp.MustCompile(`/dev/disk\d+`)

// attach makes a small disk and returns the folder at which it is.
func attach(t *testing.T, owners string) string {
	t.Helper()
	at := t.TempDir()
	image, disk := filepath.Join(at, "disk.dmg"), filepath.Join(at, "disk")
	if err := os.Mkdir(disk, 0o700); err != nil {
		t.Fatal(err)
	}
	hdiutil := func(args ...string) (out string, err error) {
		for range 60 { // "Resource busy", as long as something looks into the new disk. On a slow Mac that has taken longer than five seconds
			text, runErr := exec.Command("hdiutil", args...).CombinedOutput()
			if out, err = string(text), runErr; err == nil {
				return out, nil
			}
			time.Sleep(time.Second)
		}
		t.Logf("hdiutil %q: %v, %s", args, err, out)
		return out, err
	}
	if _, err := hdiutil("create", "-quiet", "-size", "40m", "-fs", "APFS", "-volname", "FILEBRIDGE", image); err != nil {
		t.Fatal("there is no disk")
	}
	out, err := hdiutil("attach", "-nobrowse", "-owners", owners, "-mountpoint", disk, image)
	device := wholeDisk.FindString(out) // the first one is the image. A disk of APFS in it has another number
	if device != "" {
		t.Cleanup(func() {
			if _, err := hdiutil("detach", "-force", device); err != nil {
				t.Error("the disk stays")
			}
		})
	}
	if err != nil || device == "" {
		t.Fatalf("the disk was not attached: %v, %s", err, out)
	}
	return disk
}
