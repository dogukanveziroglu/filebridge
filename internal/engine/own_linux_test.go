package engine

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Another program can have the folders of the engine at other paths, as in a container, and /proc leads
// into its world.
func TestPlacesInTheWorldOfAnotherProgram(t *testing.T) {
	d := newDisk(t)
	base := filepath.Dir(d.folder)
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("/bin/sh", "-c", `mount --bind "$1" "$2" && echo ready && cat`, "sh", base, elsewhere)
	c.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: syscall.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: syscall.Getgid(), Size: 1}},
	}
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Skipf("this system does not allow a program with disks of its own: %v", err)
	}
	t.Cleanup(func() { in.Close(); c.Wait() })
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "ready\n" {
		t.Skip("this system does not allow a program with disks of its own")
	}

	world := fmt.Sprintf("/proc/%d/root", c.Process.Pid)
	there := func(path string) string { return world + elsewhere + strings.TrimPrefix(path, base) }
	sealed := there(d.places[0]) + "/connections.sealed"
	for what, call := range map[string]func() error{
		"copy the connections": func() error {
			_, err := d.files.Upload(t.Context(), queue.Upload{Source: at(sealed), Target: at(d.folder + "/docs/x")}, nil)
			return err
		},
		"copy a folder with everything": func() error { _, err := d.files.List(t.Context(), at(there(d.home))); return err },
		"copy to the engine": func() error {
			_, err := d.files.Upload(t.Context(), queue.Upload{Source: at(d.folder + "/docs/a.txt"), Target: at(there(d.places[1]) + "/x")}, nil)
			return err
		},
		"make a folder": func() error { return d.files.MakeFolder(t.Context(), at(there(d.places[3])+"/new")) },
		"take the key away": func() error {
			return d.files.Move(t.Context(), queue.Move{Item: "i", Connection: wire.LocalID, From: there(d.keyFile)[1:], To: d.folder[1:] + "/docs/y"})
		},
		"take the folder away": func() error {
			return d.files.Move(t.Context(), queue.Move{Item: "i", Connection: wire.LocalID, From: there(d.places[1])[1:], To: there(d.home)[1:] + "/other"})
		},
	} {
		if err := call(); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%s: got %v, want a refusal", what, err)
		}
	}
	if calls := d.calls(); len(calls) != 0 {
		t.Errorf("let through: %q", calls)
	}
	// Where a folder has the same path there, nothing is wrong.
	if _, err := d.files.List(t.Context(), at(world+d.folder+"/docs")); err != nil {
		t.Errorf("a folder that has the same path there: %v", err)
	}
	if _, err := d.files.List(t.Context(), at(world+d.places[1])); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("a folder of the engine that has the same path there: %v", err)
	}
}

// withDisks runs a test once more as a program that may mount disks of its own, and reports whether this
// is that program.
func withDisks(t *testing.T) bool {
	t.Helper()
	const inside = "FILEBRIDGE_TEST_WITH_DISKS"
	if os.Getenv(inside) != "" {
		return true
	}
	c := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	c.Env = append(os.Environ(), inside+"=1")
	c.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
	}
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		t.Skipf("this system does not allow a program with disks of its own: %v", err)
	}
	if err != nil {
		t.Errorf("%v\n%s", err, out)
	} else if !strings.Contains(string(out), "--- PASS") {
		t.Skipf("%s", out)
	}
	return false
}

// In a container, the folder of the engine is often a volume, and the folder with those of all programs is
// another one: -v /srv/apps/filebridge:/config -v /srv:/data. So each place has a second path, and the folders
// above it there are on no way to the places. A home folder can be mounted like that too.
func TestPlacesThatAreMountedTwice(t *testing.T) {
	if !withDisks(t) {
		return
	}
	d := newDisk(t)
	apps, homes := filepath.Join(d.folder, "all apps"), filepath.Join(d.folder, "homes")
	state, me := filepath.Join(apps, "filebridge", "state"), filepath.Join(homes, "me")
	key := filepath.Join(d.folder, "secrets", "key")
	hidden, cover, home := filepath.Join(d.folder, "hidden"), filepath.Join(d.folder, "cover"), filepath.Join(filepath.Dir(d.home), "you")
	for _, folder := range []string{state, me, filepath.Dir(key), filepath.Join(apps, "other"), filepath.Join(hidden, "run"), filepath.Join(cover, "run"), home} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(key, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The last one hides the second path of a place.
	for _, m := range [][2]string{{state, d.places[1]}, {key, d.keyFile}, {me, home}, {filepath.Join(hidden, "run"), d.places[3]}, {cover, hidden}} {
		if err := syscall.Mount(m[0], m[1], "", syscall.MS_BIND, ""); err != nil {
			t.Skipf("no disk can be mounted: %v", err)
		}
		t.Cleanup(func() { syscall.Unmount(m[1], syscall.MNT_DETACH) })
	}
	t.Setenv("HOME", home)
	d.files = newOwnFiles(d.passed, d.connections, d.runtime, func() []string { return d.places })

	const operation = "2026-12-23_140322_x"
	bin := filepath.Join(d.folder, ".filebridge-trash", operation)
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	move := func(path string) error {
		return d.files.Move(t.Context(), queue.Move{Item: "i", Connection: wire.LocalID, From: path[1:], To: d.folder[1:] + "/x"})
	}
	for _, path := range []string{state, filepath.Dir(state), apps, me, homes, key, filepath.Dir(key)} {
		wantRefused(t, path, move(path))
	}
	for _, path := range []string{filepath.Join(apps, "other"), filepath.Join(cover, "run"), filepath.Join(d.folder, "docs")} {
		if err := move(path); err != nil {
			t.Errorf("a folder that nobody needs: %v", err)
		}
	}
	// Another program puts them into the trash, and the engine still works in them.
	things := []string{"all apps", "homes", "secrets", "docs"}
	for _, name := range things {
		if err := os.Rename(filepath.Join(d.folder, name), filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	r := &eraser{}
	ended, err := d.erase(t, r, at(bin), things...)
	if err != nil || len(ended) != len(things) {
		t.Errorf("%v, %v", ended, err)
	}
	for name, err := range ended {
		if isFine := name == "docs"; isFine && err != nil || !isFine && wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(r.erased) != 1 || len(r.erased[0].Things) != 1 {
		t.Errorf("let through: %+v", r.erased)
	}
}

// The user has mounted a disk or a server of his own where the folder of a volume is. Its rights are his, also at the server.
func TestAnotherDiskAtThePlaceOfAVolume(t *testing.T) {
	if !withDisks(t) {
		return
	}
	n := newShownNAS(t)
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	theirs, place := filepath.Join(n.home, "nas"), n.volume.Place
	if err := os.Mkdir(theirs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mount(theirs, place, "", syscall.MS_BIND, ""); err != nil {
		t.Skipf("no disk can be mounted: %v", err)
	}
	t.Cleanup(func() { syscall.Unmount(place, syscall.MNT_DETACH) })
	wants := func(after string) {
		t.Helper()
		if info, err := os.Stat(theirs); err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("after %s, the folder of the user is %v, %v", after, info.Mode(), err)
		}
	}
	for _, isEmpty := range []bool{true, false} {
		if !isEmpty {
			if err := os.WriteFile(filepath.Join(theirs, "a"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(n.realCore.Close(), n.start()); err != nil {
			t.Fatal(err)
		}
		_, err := n.Volumes().Mount(t.Context(), n.volume.ID) // it also waits for what the start does
		if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "Something else is mounted at "+place) {
			t.Errorf("a mount on top of it: %v", err)
		}
		wants("a start and a mount")
	}
	next := filepath.Join(n.home, "next")
	if now, err := n.Volumes().Change(t.Context(), n.volume.ID, wire.VolumeChange{Place: &next}); err != nil || now.Place != next {
		t.Errorf("another place: %+v, %v", now, err)
	}
	wants("a change of the place")
	if now, err := n.Volumes().Mount(t.Context(), n.volume.ID); err != nil || now.State != wire.VolumeOn {
		t.Errorf("mounted at another place: %+v, %v", now, err)
	}
	if err := syscall.Unmount(place, 0); err != nil {
		t.Fatal(err)
	}

	// The same for a volume that is removed.
	other, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas", Name: "other", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(theirs, 0o555), syscall.Mount(theirs, other.Place, "", syscall.MS_BIND, "")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Unmount(other.Place, syscall.MNT_DETACH) })
	if err := n.Volumes().Remove(t.Context(), other.ID); err != nil {
		t.Error(err)
	}
	if info, err := os.Stat(theirs); err != nil || info.Mode().Perm() != 0o555 {
		t.Errorf("after a removal, the folder of the user is %v, %v", info.Mode(), err)
	}
}
