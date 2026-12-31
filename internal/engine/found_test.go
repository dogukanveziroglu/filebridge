package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
)

// Without systemd, an engine goes on when its user signs out. The system deletes the runtime folder then, and makes it again at the next sign-in.
func TestEngineIsFoundAfterTheNextSignIn(t *testing.T) {
	before := lookForRuntime
	t.Cleanup(func() { lookForRuntime = before }) // after the end of the engine
	lookForRuntime = 10 * time.Millisecond
	dirs := tempDirs(t)
	session := filepath.Join(t.TempDir(), "session")
	dirs.Runtime = filepath.Join(session, "filebridge")
	if err := os.Mkdir(session, 0o700); err != nil {
		t.Fatal(err)
	}
	_, done := start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	first, err := dirs.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	comesBack := func(what string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := client.Connect(t.Context(), dirs); err == nil {
				break
			} else if time.Now().After(deadline) {
				t.Fatalf("%s: nobody finds it: %v", what, err)
			}
		}
		if now, err := dirs.ReadRuntime(); err != nil || now != first {
			t.Errorf("%s: got %+v, %v", what, now, err)
		}
		if _, err := lock(dirs); !errors.Is(err, ErrAlreadyRunning) {
			t.Errorf("%s: another engine can start: %v", what, err)
		}
		other := dirs
		other.Config, other.State = t.TempDir(), t.TempDir()
		if unlock, err := lock(other); !errors.Is(err, ErrAlreadyRunning) {
			t.Errorf("%s: an engine with other settings can have the same runtime folder: %v", what, err)
			unlock()
		}
	}

	if err := os.Remove(filepath.Join(dirs.Runtime, "engine.json")); err != nil {
		t.Fatal(err)
	}
	comesBack("only the file")
	if runtime.GOOS == "windows" {
		return // it has no such folder, and nobody could delete the lock
	}

	// In place of the folder above it, there is something in which nobody can make a folder.
	if err := errors.Join(os.RemoveAll(session), os.WriteFile(session, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("the engine has ended: %v", err)
	default:
	}
	if err := errors.Join(os.Remove(session), os.Mkdir(session, 0o700)); err != nil {
		t.Fatal(err)
	}
	comesBack("the folder")

	if err := os.RemoveAll(session); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirs.Runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	comesBack("a new folder")

	// Another engine has the folder now, and has not come so far that it has a file.
	if err := errors.Join(os.RemoveAll(session), os.Mkdir(session, 0o700)); err != nil {
		t.Fatal(err)
	}
	other := dirs
	other.Config, other.State = t.TempDir(), t.TempDir()
	var unlock func()
	for {
		if err := errors.Join(os.RemoveAll(session), other.Create()); err != nil {
			t.Fatal(err)
		}
		if unlock, err = lock(other); err == nil {
			break // this one was faster
		}
	}
	_ = os.Remove(filepath.Join(dirs.Runtime, "engine.json"))
	time.Sleep(50 * time.Millisecond)
	if f, err := dirs.ReadRuntime(); !errors.Is(err, home.ErrNoEngine) {
		t.Errorf("the file of another engine was replaced: %+v, %v", f, err)
	}
	unlock()
	comesBack("the other one has gone")

	if _, err := connect(t, dirs).Raw(t.Context(), "POST", "/v1/engine/stop", nil); err != nil {
		t.Fatal(err)
	}
	wait(t, done)
	if _, err := dirs.ReadRuntime(); !errors.Is(err, home.ErrNoEngine) {
		t.Errorf("after its end: %v", err)
	}
}

// Somebody takes the disk with the home folder away while an engine runs, or gives the folder another name. An empty one in its place would be the home
// of the next engine, without any connection, and the disk would hide it later.
func TestEngineMakesItsHomeNotAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("nobody can take a folder away there while its engine runs")
	}
	before := lookForRuntime
	t.Cleanup(func() { lookForRuntime = before })
	lookForRuntime = 10 * time.Millisecond
	root := filepath.Join(t.TempDir(), "home")
	dirs, err := home.Resolve(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	_, done := start(t, ctx, Options{Dirs: dirs}, &fakeCore{})
	if err := os.Rename(root, root+" away"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the engine has made its home folder again: %v", err)
	}
	if err := errors.Join(os.RemoveAll(root), os.Rename(root+" away", root)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Connect(t.Context(), dirs); err != nil {
		t.Errorf("when it is back: %v", err)
	}

	// Each folder can have a disk of its own. An empty state would be without the files that wait to be sent.
	for _, folder := range []string{dirs.Config, dirs.State} {
		if err := errors.Join(os.Rename(folder, folder+" away"), dirs.RemoveRuntime()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		if _, err := os.Stat(folder); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the engine has made %s again: %v", folder, err)
		}
		if err := errors.Join(os.RemoveAll(folder), os.Rename(folder+" away", folder)); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	wait(t, done)
}
