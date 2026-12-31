package acceptance

import (
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// macOS takes the mount of an engine that was killed away by itself, and the folder below it is there again. In an empty folder of the user, "rsync --delete"
// ended with the code 0 and had deleted the whole mirror. So no volume gets such a folder, and in the one that filebridge has made a mirror keeps everything.
func TestVolumeNeedsItsOwnFolder(t *testing.T) {
	t.Parallel()
	e, home := startAtHome(t)
	files := map[string]string{"a": "one", "docs/b": "two", "docs/deep/c": "three"}
	id := e.addTrusted(serverWith(t, files))
	const isThere = "is there already, and on a Mac filebridge has to make this folder itself"
	mine := filepath.Join(home, "mine")
	if err := os.Mkdir(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	mode := func(place string) fs.FileMode {
		info, err := os.Lstat(place)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}

	// A new one, and another place for one that is there.
	if _, errOut, code := e.run("", "mount", id+":", mine); code != 1 || !strings.Contains(errOut, mine+" "+isThere) || !strings.Contains(errOut, "Choose another place, or delete the folder if nothing is in it") {
		t.Errorf("a new one in a folder of the user: code %d, %s", code, errOut)
	}
	if n := len(e.volumes()); n != 0 {
		t.Errorf("there are %d volumes", n)
	}
	v := e.mounted(id, "--name", "NAS", "--at-start")
	if _, errOut, code := e.run("", "unmount", "NAS"); code != 0 {
		t.Fatal(errOut)
	}
	if err := e.do(http.MethodPatch, "/v1/volumes/"+v.ID, wire.VolumeChange{Place: &mine}, nil); err == nil || !strings.Contains(err.Error(), isThere) {
		t.Errorf("another place: %v", err)
	}
	if names, err := os.ReadDir(mine); err != nil || len(names) != 0 || mode(mine) != 0o755 || mode(v.Place) != 0 {
		t.Errorf("the folder of the user has %d names and the mode %o, %v", len(names), mode(mine), err)
	}

	// Somebody puts his own folder there while nothing is mounted. The next engine leaves it alone too, and says why the volume is off.
	if e.stop(os.Interrupt) != 0 {
		t.Fatal("the engine did not end well")
	}
	if err := os.Remove(v.Place); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(v.Place, 0o755); err != nil {
		t.Fatal(err)
	}
	e.launch()
	if now := e.until(v, wire.VolumeOff); now.Reason == nil || !strings.Contains(now.Reason.Message, isThere) || mode(v.Place) != 0o755 {
		t.Errorf("a folder of the user in its place: %+v, and the mode is %o", now.Reason, mode(v.Place))
	}
	if _, errOut, code := e.run("", "mount", id+":"); code != 1 || !strings.Contains(errOut, isThere) {
		t.Errorf("mounted all the same: code %d, %s", code, errOut)
	}
	if err := os.Remove(v.Place); err != nil { // as the error says
		t.Fatal(err)
	}
	if _, errOut, code := e.run("", "mount", id+":"); code != 0 {
		t.Fatalf("without the folder of the user: code %d, %s", code, errOut)
	}

	// The engine is killed, and nobody starts another one. The mirror runs all the time, also when macOS has just taken the mount away.
	mirror := t.TempDir()
	run := func() string { return sh(t, v, `rsync -rt --delete "$M/" "$1/" 2>&1; echo "code $?"`, mirror) }
	if got := run(); !strings.HasSuffix(got, "code 0\n") {
		t.Fatalf("the first run: %s", got)
	}
	want := readTree(t, mirror)
	if len(want) != 5 {
		t.Fatalf("the mirror has %v", want)
	}
	e.process.Process.Kill()
	<-e.done
	begun, wasGone := time.Now(), time.Time{}
	for wasGone.IsZero() || time.Since(wasGone) < 5*time.Second {
		if got := run(); strings.HasSuffix(got, "code 0\n") && !wasGone.IsZero() {
			t.Fatalf("after %v, rsync finds nothing wrong: %s", time.Since(begun), got)
		}
		wantTree(t, mirror, want)
		if t.Failed() {
			t.Fatalf("after %v", time.Since(begun))
		}
		if wasGone.IsZero() && !isMounted(t, v.Place) {
			wasGone = time.Now()
			t.Logf("macOS has taken the mount away after %v", time.Since(begun))
		} else if time.Since(begun) > 2*time.Minute {
			t.Fatal("the mount of the dead engine stays")
		}
		time.Sleep(200 * time.Millisecond)
	}
	wantClosed(t, v)
	e.launch()
	e.until(v, wire.VolumeOn)
	if got := run(); !strings.HasSuffix(got, "code 0\n") {
		t.Errorf("with the next engine: %s", got)
	}
	wantTree(t, mirror, want)
}

// A folder on another disk is as good as one in the home folder, if that disk can close it.
func TestVolumeOnAnotherDisk(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	id := e.addTrusted(serverWith(t, map[string]string{"a": "one"}))
	for _, test := range []struct {
		kind  string
		wants string // in the error, or nothing
	}{{"ExFAT", "its disk cannot close a folder"}, {"MS-DOS", "its disk cannot close a folder"}, {"HFS+", ""}, {"APFS", ""}} {
		t.Run(test.kind, func(t *testing.T) {
			disk := newDisk(t, test.kind)
			if _, errOut, code := e.run("", "mount", id+":", disk); code != 1 || !strings.Contains(errOut, "Something else is mounted at") {
				t.Errorf("at the disk itself: code %d, %s", code, errOut)
			}
			place := filepath.Join(disk, "NAS")
			_, errOut, code := e.run("", "mount", id+":", place, "--name", test.kind)
			if test.wants != "" {
				if code != 1 || !strings.Contains(errOut, test.wants) {
					t.Errorf("code %d, %s", code, errOut)
				}
				if _, err := os.Lstat(place); err == nil || len(e.volumes()) != 0 {
					t.Errorf("something is left: %v, %+v", err, e.volumes())
				}
				return
			}
			if code != 0 {
				t.Fatalf("code %d, %s", code, errOut)
			}
			if got := readFile(t, filepath.Join(place, "a")); got != "one" {
				t.Errorf("a program reads %q", got)
			}
			v := e.volumes()[0]
			for _, args := range [][]string{{"unmount", test.kind}, {"mounts", "rm", test.kind}} {
				if args[0] == "mounts" {
					wantClosed(t, v)
				}
				if _, errOut, code := e.run("", args...); code != 0 {
					t.Fatalf("%v: code %d, %s", args, code, errOut)
				}
			}
			if _, err := os.Lstat(place); err == nil {
				t.Error("the folder stays")
			}
		})
	}
}

// newDisk makes a small disk out of a file, and returns where it is mounted.
func newDisk(t *testing.T, kind string) string {
	t.Helper()
	testssh.NeedMounts(t)
	at, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	image, disk := filepath.Join(at, "disk.dmg"), filepath.Join(at, "disk")
	if err := os.Mkdir(disk, 0o700); err != nil {
		t.Fatal(err)
	}
	hdiutil := func(args ...string) (out []byte, err error) {
		for range 5 { // "Resource busy", as long as something looks into the new disk
			if out, err = exec.Command("hdiutil", args...).CombinedOutput(); err == nil {
				return out, nil
			}
			time.Sleep(time.Second)
		}
		t.Logf("hdiutil %q: %v, %s", args, err, out)
		return nil, err
	}
	if _, err := hdiutil("create", "-quiet", "-size", "40m", "-fs", kind, "-volname", "FILEBRIDGE", image); err != nil {
		t.Fatal("no disk")
	}
	said, err := hdiutil("attach", "-nobrowse", "-mountpoint", disk, image)
	if err != nil {
		t.Fatal("no disk")
	}
	// The whole disk, and not its path: a try can end with "Resource busy" when the volume has gone already, and then nothing has that path any more.
	device := regexp.MustCompile("/dev/disk[0-9]+").FindString(string(said))
	t.Cleanup(func() {
		if _, err := hdiutil("detach", "-force", device); err == nil {
			return
		}
		// An earlier try can have done it after all, and a Mac with much to do needs longer for that.
		for end := time.Now().Add(time.Minute); isMounted(t, disk); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the disk stays")
			}
		}
	})
	return disk
}
