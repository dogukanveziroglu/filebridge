//go:build unix

package spool

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
)

// Somebody else has exchanged a file while the folder was open to all. It is none of ours, and nobody sends it.
func TestFileOfAnotherUser(t *testing.T) {
	cfg := Config{Folder: filepath.Join(t.TempDir(), "spool"), Database: "one", Most: 1000}
	s, _, err := open(cfg, system{})
	if err != nil {
		t.Fatal(err)
	}
	made(t, s, 1, 10).Close()
	if !IsThere(cfg) || IsThere(Config{Folder: cfg.Folder, Database: "two"}) || IsThere(Config{Folder: cfg.Folder + "x", Database: "one"}) {
		t.Error("nobody knows whose spool it is")
	}
	is := euid()
	euid = func() int { return is + 1 }
	defer func() { euid = func() int { return is } }()
	files, err := system{}.Files(cfg.Folder)
	if err != nil || len(files) != 0 {
		t.Errorf("the files of another user are %v: %v", files, err)
	}
	s, _, err = open(cfg, system{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(1); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file of another user: %v", err)
	}
}
