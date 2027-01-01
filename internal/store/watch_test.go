package store

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/vault"
)

// lockable is a vault of which everybody can see whether it is open.
type lockable struct {
	*fakeSource
	isOpen atomic.Bool
}

func (l *lockable) IsOpen(context.Context) bool { return l.isOpen.Load() }

func init() { lookAgain = time.Millisecond } // for all tests, because one can have several stores at a time

func watch(t *testing.T, s *Sealed) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Watch(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func wantOpened(t *testing.T, s *Sealed) {
	t.Helper()
	select {
	case <-s.Opened():
	case <-time.After(20 * time.Second):
		t.Fatalf("it does not open: %q", s.Warnings())
	}
}

// The user unlocks his keyring for something else, minutes after the engine has started. Nobody asks the engine for anything.
func TestWatchedVaultOpens(t *testing.T) {
	system := &lockable{fakeSource: newSource("secret-service")}
	cfg := Config{Dir: t.TempDir(), Vault: system}
	s := open(t, cfg)
	must(t, s.Add(nas()))
	s.Close()

	for _, problem := range []error{vault.ErrLocked, vault.ErrUnavailable} {
		system.isOpen.Store(false)
		system.set(func() { system.err, system.asked = problem, 0 })
		s = open(t, cfg)
		wantState(t, s, Locked)
		watch(t, s)
		time.Sleep(50 * time.Millisecond)
		if n := system.count(); n != 1 {
			t.Errorf("%v: it was asked %d times while it was closed", problem, n)
		}
		system.set(func() { system.err = nil })
		system.isOpen.Store(true)
		wantOpened(t, s)
	}
}

// A keyring that is open and still says no has asked the user. He is not asked again and again.
func TestWatchedVaultRefuses(t *testing.T) {
	system := &lockable{fakeSource: newSource("secret-service")}
	cfg := Config{Dir: t.TempDir(), Vault: system}
	s := open(t, cfg)
	must(t, s.Add(nas()))
	s.Close()
	system.isOpen.Store(true)
	system.set(func() { system.err, system.asked = vault.ErrLocked, 0 })
	s = open(t, cfg)
	watch(t, s)
	time.Sleep(100 * time.Millisecond)
	if n := system.count(); n > 2 {
		t.Errorf("it was asked %d times", n)
	}
	wantState(t, s, Locked)
	system.isOpen.Store(false)
	time.Sleep(20 * time.Millisecond)
	system.set(func() { system.err = nil })
	system.isOpen.Store(true)
	wantOpened(t, s)
}

// The key file is on a disk that the user mounts later.
func TestWatchedKeyFile(t *testing.T) {
	folder := t.TempDir()
	path, away := filepath.Join(folder, "key"), filepath.Join(folder, "away")
	cfg := Config{Dir: t.TempDir(), KeyFiles: vault.File{}}
	must(t, Create(t.Context(), cfg.Dir, vault.File{}, path))
	must(t, os.Rename(path, away))
	s := open(t, cfg)
	wantState(t, s, Locked)
	watch(t, s)
	time.Sleep(20 * time.Millisecond)
	must(t, os.Rename(away, path))
	wantOpened(t, s)
}

// Without a store, there is one as soon as a vault can keep its key. A store that is damaged is no reason to ask anybody.
func TestWatchWithoutAStore(t *testing.T) {
	system := &lockable{fakeSource: newSource("secret-service")}
	system.err = vault.ErrUnavailable
	cfg := Config{Dir: t.TempDir(), Vault: system}
	s := open(t, cfg)
	wantState(t, s, Uninitialised)
	watch(t, s)
	system.set(func() { system.err = nil })
	system.isOpen.Store(true)
	wantOpened(t, s)
	s.Close()

	write(t, filepath.Join(cfg.Dir, fileName), []byte("nonsense"))
	system.set(func() { system.asked = 0 })
	s = open(t, cfg)
	watch(t, s)
	time.Sleep(50 * time.Millisecond)
	wantState(t, s, Damaged)
	if n := system.count(); n != 0 {
		t.Errorf("it was asked %d times", n)
	}
}
