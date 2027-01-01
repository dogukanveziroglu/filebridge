//go:build unix

package home

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A share can be mounted with one mode for all that is in it. It says yes to every other one and keeps its own, and a stick refuses it. No key and
// no token may lie there where everybody can read them.
func TestDiskThatKeepsNoModes(t *testing.T) {
	t.Cleanup(func() { chmod = os.Chmod })
	refuses := func(name string, mode os.FileMode) error {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() == mode {
			return err
		}
		return &os.PathError{Op: "chmod", Path: name, Err: syscall.EPERM}
	}
	for name, says := range map[string]func(string, os.FileMode) error{"says yes": func(string, os.FileMode) error { return nil }, "refuses it": refuses} {
		for _, open := range []string{"config", "state", "cache", "run", ""} {
			t.Run(name+", open is "+open, func(t *testing.T) {
				chmod = os.Chmod
				dirs := testDirs(t)
				path := filepath.Join(dirs.Root, open)
				if open != "" {
					if err := os.Chmod(path, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				chmod = says
				for when, err := range map[string]error{"Create": dirs.Create(), "Check": dirs.Check()} {
					switch {
					case open == "" && err != nil:
						t.Errorf("%s, and nothing is open: %v", when, err)
					case open != "" && (err == nil || !strings.Contains(err.Error(), path+", because its disk keeps no permissions") || !strings.Contains(err.Error(), "--home")):
						t.Errorf("%s: %v", when, err)
					}
				}
			})
		}
	}
}

// macOS shows the modes of an external disk, and everybody can use what is on it all the same. TestDiskThatIgnoresOwnership has a real one.
func TestDiskThatIgnoresItsModes(t *testing.T) {
	dirs := testDirs(t)
	if err := dirs.WriteRuntime(example("token")); err != nil {
		t.Fatal(err)
	}
	was := ignoresOwners
	t.Cleanup(func() { ignoresOwners = was })
	ignoresOwners = func(string) bool { return true }
	_, readErr := dirs.ReadRuntime()
	for when, err := range map[string]error{"Create": dirs.Create(), "Check": dirs.Check(), "ReadRuntime": readErr} {
		if err == nil || !strings.Contains(err.Error(), "its disk ignores permissions") || !strings.Contains(err.Error(), "Get Info") || strings.Contains(err.Error(), "umask") {
			t.Errorf("%s: %v", when, err)
		}
	}
	if IsClosed(dirs.State) {
		t.Error("a folder there counts as closed")
	}
}

// A folder of somebody else also refuses a mode, and that says nothing about its disk.
func TestFolderOfSomebodyElse(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can close every folder")
	}
	dirs := Dirs{Config: "/", State: "/", Cache: "/", Runtime: "/"}
	if err := dirs.Check(); err == nil || strings.Contains(err.Error(), "its disk") {
		t.Errorf("got %v", err)
	}
}

// Whoever can read the runtime file knows how the engine proves who it is.
func TestRuntimeFileThatOthersCanRead(t *testing.T) {
	dirs := testDirs(t)
	if err := dirs.WriteRuntime(example("token")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dirs.Runtime, "engine.json")
	for _, test := range []struct {
		folder, file os.FileMode
		isRefused    bool
	}{{0o755, 0o644, true}, {0o711, 0o604, true}, {0o750, 0o640, true}, {0o700, 0o644, false}, {0o755, 0o600, false}} {
		if err := errors.Join(os.Chmod(dirs.Runtime, test.folder), os.Chmod(file, test.file)); err != nil {
			t.Fatal(err)
		}
		if _, err := dirs.ReadRuntime(); (err != nil) != test.isRefused || errors.Is(err, ErrNoEngine) {
			t.Errorf("folder %o, file %o: %v", test.folder, test.file, err)
		}
	}
}
