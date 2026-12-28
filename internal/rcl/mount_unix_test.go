//go:build unix

package rcl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestMount(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_memory", "memory", nil)
	dir := t.TempDir()
	write(t, dir, "folder/", "file")
	if err := os.Symlink("/proc", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	mount := func(id, path string) string {
		t.Helper()
		var at string
		if err := r.Use(t.Context(), []string{id}, func(_ context.Context, b []*Backend) (err error) {
			at, err = b[0].Mount(path)
			return err
		}); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		return at
	}
	here := mount(wire.LocalID, dir[1:])
	if here == "" || !strings.HasPrefix(dir, strings.TrimSuffix(here, "/")) {
		t.Errorf("%s is on the disk at %q", dir, here)
	}
	for _, path := range []string{"/folder", "/file", "/gone", "/gone/deeper"} {
		if at := mount(wire.LocalID, dir[1:]+path); at != here {
			t.Errorf("%s is on the disk at %q, want %q", path, at, here)
		}
	}
	if at := mount("c_memory", "bucket"); at != "" {
		t.Errorf("an object store is mounted at %q", at)
	}
	if runtime.GOOS == "linux" {
		for _, path := range []string{"proc", "proc/sys/kernel", "proc/gone/x", dir[1:] + "/link"} {
			if at := mount(wire.LocalID, path); at != "/proc" {
				t.Errorf("%s is on the disk at %q", path, at)
			}
		}
	}
}

// A disk that is mounted when somebody needs it comes back only for those who go into its folder.
// No test can have such a disk without being root. But whoever does not go in does not notice a
// folder that is closed either.
func TestMountGoesIntoTheFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed for root")
	}
	dir := filepath.Join(t.TempDir(), "closed")
	if err := os.Mkdir(dir, 0o100); err != nil { // to go in is enough, nobody has to read it
		t.Fatal(err)
	}
	if _, err := deviceOf(dir); err != nil {
		t.Error(err)
	}
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := deviceOf(dir); !errors.Is(err, os.ErrPermission) {
		t.Errorf("got %v for a folder that nobody can go into", err)
	}
}

// A folder goes and comes back all the time, as if its disk was pulled out between two questions. There is always an
// answer: that of the folder, or of the one above.
func TestMountOfAFolderThatGoes(t *testing.T) {
	t.Parallel()
	b := onlyLocal(t)
	base := t.TempDir()
	folder, away := filepath.Join(base, "folder"), filepath.Join(base, "away")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	want, err := b.Mount(PathFromDisk(base[1:]))
	if err != nil || want == "" {
		t.Fatalf("got %q, %v", want, err)
	}
	var stop atomic.Bool
	var other sync.WaitGroup
	other.Go(func() {
		for !stop.Load() {
			if err := errors.Join(os.Rename(folder, away), os.Rename(away, folder)); err != nil {
				t.Error(err)
				return
			}
		}
	})
	for range 5000 {
		if got, err := b.Mount(PathFromDisk(folder[1:])); err != nil || got != want {
			t.Errorf("got %q, %v, want %q", got, err, want)
			break
		}
	}
	stop.Store(true)
	other.Wait()
}

func TestOnOneDisk(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "one/", "two/")
	at := func(name string) string { return filepath.Join(dir, name) }
	if !OnOneDisk(at("one"), at("two")) {
		t.Error("two folders beside each other are on two disks")
	}
	if OnOneDisk(at("one"), at("gone")) || OnOneDisk(at("gone"), at("gone")) {
		t.Error("nobody can say where a folder is that is gone")
	}
	if runtime.GOOS == "linux" && OnOneDisk(at("one"), "/proc") {
		t.Error("/proc is on the disk of the test")
	}
}

func TestRoomOnDisk(t *testing.T) {
	if room, err := RoomOnDisk(t.TempDir()); err != nil || room <= 0 {
		t.Errorf("%d %v", room, err)
	}
	if _, err := RoomOnDisk(filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Error("a folder that is gone has room")
	}
	// It has no size, as a disk in memory without a limit. That says that nothing is free, and takes files all the same.
	if runtime.GOOS == "linux" {
		if room, err := RoomOnDisk("/proc"); err == nil {
			t.Errorf("a disk without a size has room for %d bytes", room)
		}
	}
}
