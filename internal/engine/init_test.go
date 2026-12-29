package engine

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/vault"
)

// noStore checks that a refused Init has left neither a store nor a key.
func noStore(t *testing.T, config, keyFile string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(config, "connections.sealed")); !os.IsNotExist(err) {
		t.Errorf("there is a store (%v)", err)
	}
	if _, err := os.Lstat(keyFile); !os.IsNotExist(err) {
		t.Errorf("there is a key file (%v)", err)
	}
}

func TestInit(t *testing.T) {
	_, keyFile := withKeyFile(t)
	info, err := os.Stat(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); os.PathSeparator == '/' && mode != 0o600 {
		t.Errorf("the key file has mode %v", mode)
	}
}

func TestInitWhileAnEngineRuns(t *testing.T) {
	dirs, keyFile := tempDirs(t), filepath.Join(t.TempDir(), "key")
	start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	if err := Init(t.Context(), dirs, vault.File{}, keyFile); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("got %v, want ErrAlreadyRunning", err)
	}
	noStore(t, dirs.Config, keyFile)
}

// The key and what it opens must not end up in the same copy of a folder.
func TestInitRefusesAKeyInTheEnginesFolders(t *testing.T) {
	dirs := tempDirs(t)
	links := t.TempDir()
	if err := errors.Join(
		dirs.Create(),
		os.Mkdir(filepath.Join(dirs.State, "below"), 0o700),
		os.Symlink(dirs.Config, filepath.Join(links, "folder")),
		os.Symlink(filepath.Join(dirs.Cache, "file"), filepath.Join(links, "file")),
	); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(dirs.Config, "key"),
		filepath.Join(dirs.State, "below", "key"),
		filepath.Join(dirs.Cache, "key"),
		filepath.Join(dirs.Runtime, "key"),
		filepath.Join(links, "folder", "key"),
		filepath.Join(dirs.Root, "key"),
	} {
		if err := Init(t.Context(), dirs, vault.File{}, path); err == nil || !strings.Contains(err.Error(), "belongs to the engine") {
			t.Errorf("%s: %v", path, err)
		}
		noStore(t, dirs.Config, path)
	}

	// A link to a key in there, with and without the key.
	link := filepath.Join(links, "file")
	if err := Init(t.Context(), dirs, vault.File{}, link); err == nil {
		t.Error("a link to a missing file was accepted")
	}
	if err := (vault.File{}).Put(t.Context(), filepath.Join(dirs.Cache, "file"), make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if err := Init(t.Context(), dirs, vault.File{}, link); err == nil || !strings.Contains(err.Error(), "belongs to the engine") {
		t.Errorf("a link to a key: %v", err)
	}
	noStore(t, dirs.Config, filepath.Join(links, "nothing"))
}

func TestInitRefusesAKeyThatOthersCanRead(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("the mode of a file says nothing here")
	}
	dirs, keyFile := tempDirs(t), filepath.Join(t.TempDir(), "key")
	if err := (vault.File{}).Put(t.Context(), keyFile, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyFile, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := Init(t.Context(), dirs, vault.File{}, keyFile); err == nil {
		t.Error("a key that the group can read was accepted")
	}
	noStore(t, dirs.Config, filepath.Join(t.TempDir(), "nothing"))
}

// What the backup copy keeps of a deleted connection.
func TestWithoutSecrets(t *testing.T) {
	// Only then the forms are complete, as in an engine that somebody asks to delete something.
	runtime, err := rcl.Start(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: store.NewMemory(),
		Logger: slog.New(slog.DiscardHandler), Redactor: redact.New()})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close(context.Background())
	for _, test := range []struct {
		typ           string
		options, want map[string]string
	}{
		{
			"sftp", // without the jump, it would be another server
			map[string]string{"host": "nas.example.com", "user": "me", "key_file": "/keys/id", "pass": "p", "key_pem": "k", "jump": "c_2"},
			map[string]string{"host": "nas.example.com", "user": "me", "key_file": "/keys/id", "jump": "c_2"},
		},
		{
			"http",
			map[string]string{"url": "https://me:password@files.example.com/a", "headers": "X-Key,secret"},
			map[string]string{"url": "https://me@files.example.com/a"},
		},
		// Whatever no form mentions can be a session key.
		{"drive", map[string]string{"token": "t", "something": "s"}, map[string]string{}},
		{"a provider that is gone", map[string]string{"host": "nas.example.com"}, map[string]string{}},
	} {
		if got := withoutSecrets(store.Connection{ID: "c_1", Type: test.typ, Options: test.options}); !maps.Equal(got, test.want) {
			t.Errorf("%s: %v, want %v", test.typ, got, test.want)
		}
	}
}
