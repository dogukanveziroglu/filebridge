//go:build unix

package rcl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
