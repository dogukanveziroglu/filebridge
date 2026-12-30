package home

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/vault"
)

// In a folder such as one directly on a disk, all users can read and change what somebody makes. The engine closes its own ones there, also for what is
// in them already, and leaves the one around them as it is. A client takes no file that others can change, because they could pose as the engine.
func TestFoldersThatOthersCanUseOnWindows(t *testing.T) {
	const users = "*S-1-5-32-545"
	root := t.TempDir()
	if out, err := exec.Command("icacls", root, "/grant", users+":(OI)(CI)M").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	dirs, err := Resolve(filepath.Join(root, "home"))
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dirs.Runtime, "engine.json")
	if err := errors.Join(os.MkdirAll(dirs.Runtime, 0o700), os.WriteFile(old, []byte("{}"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := dirs.ReadRuntime(); err == nil || errors.Is(err, ErrNoEngine) || !strings.Contains(err.Error(), "can be used by others") {
		t.Errorf("a runtime file that others can change: %v", err)
	}
	for range 2 { // the second start finds them closed
		if err := dirs.Create(); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{dirs.Config, dirs.State, dirs.Cache, dirs.Runtime, old} {
		if others, isForeign, err := vault.Others(path); err != nil || isForeign || len(others) > 0 {
			t.Errorf("%s is open to %q, %t, %v", path, others, isForeign, err)
		}
	}
	if others, _, err := vault.Others(root); err != nil || len(others) != 1 {
		t.Errorf("the folder around them, which is not ours, is open to %q, %v", others, err)
	}
	if err := dirs.WriteRuntime(example("token")); err != nil {
		t.Fatal(err)
	}
	if _, err := dirs.ReadRuntime(); err != nil {
		t.Errorf("the runtime file of an engine there: %v", err)
	}

	// So does the one for files that a page hands over, which is beside them.
	incoming := filepath.Join(root, "home", ".incoming")
	if err := os.Mkdir(incoming, 0o700); err != nil || IsClosed(incoming) {
		t.Errorf("a folder with the access list of the one around it: %v, closed %t", err, IsClosed(incoming))
	}
	if err := MakeFolder(incoming); err != nil || !IsClosed(incoming) {
		t.Errorf("the folder for files from a page: %v, closed %t", err, IsClosed(incoming))
	}

	// Whoever owns a folder can open it again at any time.
	if out, err := exec.Command("icacls", dirs.Runtime, "/setowner", users).CombinedOutput(); err != nil {
		t.Skipf("%v: %s", err, out)
	}
	if err := dirs.Create(); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Errorf("a folder of somebody else: %v", err)
	}
	if _, err := dirs.ReadRuntime(); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Errorf("a runtime file in a folder of somebody else: %v", err)
	}
}

// Many people have a junction in place of their home folder, because that has moved to a larger disk. Everything of the engine is below it.
func TestTempBelowAJunction(t *testing.T) {
	base := t.TempDir()
	junction, real := filepath.Join(base, "me"), filepath.Join(base, "other disk")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, real).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	below := func(name string) string { return filepath.Join(junction, "AppData", name) }
	dirs := Dirs{Config: below("config"), State: below("state"), Cache: below("cache"), Runtime: below("run")}
	if err := errors.Join(dirs.Create(), dirs.EmptyTemp()); err != nil {
		t.Error(err)
	}
	dirs.Cache = filepath.Join(real, "AppData", "state", filepath.Base(dirs.Temp()), "cache") // inside of it, by another path
	if err := os.MkdirAll(dirs.Cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := dirs.EmptyTemp(); err == nil {
		t.Error("the folder that is emptied has another one in it")
	}
	if _, err := os.Stat(dirs.Cache); err != nil {
		t.Error(err)
	}
}
