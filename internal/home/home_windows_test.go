package home

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/testaccess"
	"github.com/dogukanveziroglu/filebridge/internal/vault"
)

const users = "*S-1-5-32-545"

// A client can look for the engine while Windows still denies a second open of its runtime file.
func TestReadRuntimeWhileAnotherProgramHasItOpen(t *testing.T) {
	dirs := testDirs(t)
	want := example("token")
	if err := dirs.WriteRuntime(want); err != nil {
		t.Fatal(err)
	}
	path, err := windows.UTF16PtrFromString(dirs.runtimeFile())
	if err != nil {
		t.Fatal(err)
	}
	opens := func(access, share, flags uint32) (windows.Handle, error) {
		return windows.CreateFile(path, access, share, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|flags, 0)
	}
	synctest.Test(t, func(t *testing.T) {
		held, err := opens(windows.GENERIC_READ|windows.GENERIC_WRITE, 0, 0) // and nobody else, as a program that looks for viruses
		if err != nil {
			t.Fatal(err)
		}
		lets := sync.OnceFunc(func() {
			if err := windows.CloseHandle(held); err != nil {
				t.Errorf("somebody else has closed the file that is held: %v", err)
			}
		})
		defer lets()
		const all = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
		for name, flags := range map[string]uint32{"a file": 0, "a file or a folder": windows.FILE_FLAG_BACKUP_SEMANTICS} { // the second is how Go does it
			if h, err := opens(windows.GENERIC_READ, all, flags); err == nil {
				t.Errorf("Windows opens %s that somebody has for himself, closed again with %v", name, windows.CloseHandle(h))
			}
		}

		// If the file stays busy the error must reach the caller. It does not mean that no engine runs.
		start := time.Now()
		if _, err := dirs.ReadRuntime(); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, ErrNoEngine) {
			t.Fatalf("a file that stays busy: %v", err)
		}
		if took := time.Since(start); took <= 0 || took > busyLimit {
			t.Fatalf("waited %v for a file that stays busy", took)
		}

		time.AfterFunc(20*time.Millisecond, lets)
		if got, err := dirs.ReadRuntime(); err != nil || got != want {
			t.Fatalf("after the file was released: %v, got the expected file: %t", err, got == want)
		}
	})
}

func icacls(t *testing.T, path string, args ...string) {
	t.Helper()
	if out, err := exec.Command("icacls", append([]string{path}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("icacls %s %q: %v: %s", path, args, err, out)
	}
}

// likeADisk returns a folder with the access list of a disk: every user can make something in it, and change what others make there.
func likeADisk(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	icacls(t, root, "/grant", users+":(AD)", users+":(OI)(CI)(IO)M")
	return root
}

func junction(t *testing.T, name, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// Directly on a disk, all users can read and change what somebody makes. The engine closes its own folders there, also for what is in them already,
// and the one that it was given for them. A client takes no file that others can change, because they could pose as the engine.
func TestFoldersThatOthersCanUseOnWindows(t *testing.T) {
	root := likeADisk(t)
	dirs, err := Resolve(filepath.Join(root, "home"))
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dirs.Runtime, "engine.json")
	if err := errors.Join(os.MkdirAll(dirs.Runtime, 0o700), os.WriteFile(old, []byte("{}"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := dirs.ReadRuntime(); err == nil || errors.Is(err, ErrNoEngine) || !strings.Contains(err.Error(), "others (") {
		t.Errorf("a runtime file that others can change: %v", err)
	}
	for range 2 { // the second start finds them closed
		if err := dirs.Create(); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{dirs.Root, dirs.Config, dirs.State, dirs.Cache, dirs.Runtime, old} {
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

	// So does the one for files that a page hands over, which can be somewhere else.
	incoming := filepath.Join(root, ".incoming")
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
	if _, err := dirs.ReadRuntime(); err == nil || errors.Is(err, ErrNoEngine) || !strings.Contains(err.Error(), dirs.Runtime) {
		t.Errorf("a runtime file in a folder of somebody else: %v", err)
	}
}

// The engine starts nowhere where somebody else can put a folder of his in the place of one on the way, also if all that this one leads to is ours.
func TestPlacesThatOthersCanExchange(t *testing.T) {
	create := func(home string) error {
		t.Helper()
		dirs, err := Resolve(home)
		if err != nil {
			t.Fatal(err)
		}
		return dirs.Create()
	}
	refused := func(what, home, place string) {
		t.Helper()
		if err := create(home); err == nil || !strings.Contains(err.Error(), " "+place+", or what is in it") {
			t.Errorf("%s: %v, want a refusal because of %s", what, err, place)
		}
	}
	disk := likeADisk(t)
	in := func(names ...string) string { return filepath.Join(append([]string{disk}, names...)...) }

	if err := create(in("new", "deeper", "home")); err != nil {
		t.Errorf("with folders above that are missing: %v", err)
	}
	if others, _, err := vault.Others(in("new")); err != nil || len(others) > 0 {
		t.Errorf("a folder that was made on the way is open to %q, %v", others, err)
	}

	if err := os.MkdirAll(in("data"), 0o700); err != nil {
		t.Fatal(err)
	}
	refused("below a folder that all users can move", in("data", "home"), in("data"))

	// Somebody can need what else is in a folder, so it stays as it is.
	if err := errors.Join(os.MkdirAll(in("shared"), 0o700), os.WriteFile(in("shared", "for all.txt"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	refused("in a folder with something else", in("shared"), in("shared"))
	if others, _, err := vault.Others(in("shared")); err != nil || len(others) == 0 {
		t.Errorf("a folder with something else is open to %q, %v", others, err)
	}

	// All that a link leads to can be closed, and whoever can turn the link has what comes later.
	if err := create(in("home")); err != nil {
		t.Fatal(err)
	}
	junction(t, in("link"), in("home"))
	refused("a link that all users can turn", in("link"), in("link"))

	// The same with one that nobody but another user can turn.
	if out, err := exec.Command("icacls", in("link"), "/setowner", users, "/L").CombinedOutput(); err != nil {
		t.Skipf("%v: %s", err, out)
	}
	icacls(t, in("link"), "/inheritance:r", "/grant:r", testaccess.Me()+":F", "/L")
	refused("a link of somebody else", in("link"), in("link"))
}

// Nobody could use filebridge if the usual place counted as one that others can exchange.
func TestUsualPlaceOnWindows(t *testing.T) {
	dirs, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPlace(filepath.Dir(dirs.Config)); err != nil {
		t.Error(err)
	}
}

// Many people have a junction in place of their home folder, because that has moved to a larger disk. Everything of the engine is below it.
func TestTempBelowAJunction(t *testing.T) {
	base := t.TempDir()
	me, real := filepath.Join(base, "me"), filepath.Join(base, "other disk")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	junction(t, me, real)
	below := func(name string) string { return filepath.Join(me, "AppData", name) }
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

// The folder with what waits to be sent can be a link to one on a larger disk, which is open to everybody at first. That one is closed, and not the link.
func TestCloseBehindALinkOnWindows(t *testing.T) {
	const users = "*S-1-5-32-545"
	base := t.TempDir()
	real := filepath.Join(base, "other disk")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	for what, link := range map[string]func(at string) error{
		"a link":     func(at string) error { return os.Symlink(real, at) },
		"a junction": func(at string) error { return exec.Command("cmd", "/c", "mklink", "/J", at, real).Run() },
	} {
		at := filepath.Join(base, what)
		if err := link(at); err != nil {
			t.Logf("%s: %v", what, err)
			continue
		}
		if out, err := exec.Command("icacls", real, "/grant", users+":(OI)(CI)M").CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if IsClosed(at) {
			t.Errorf("%s: a folder that all users can change counts as closed", what)
		}
		if err := Close(at); err != nil || !IsClosed(at) || !IsClosed(real) {
			t.Errorf("%s: %v, closed %t and %t", what, err, IsClosed(at), IsClosed(real))
		}
	}
}
