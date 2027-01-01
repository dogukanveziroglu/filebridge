package edits

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
)

// hasWriterNow is isWritten for a test that knows all programs.
func hasWriterNow(file string) bool { is, _ := isWritten(file); return is }

func writes(t *testing.T, file, text string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A file that a program has open for writing can have only the first half of what it will have. Where the system says that, nobody takes it at once.
func TestIsWritten(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.txt")
	writes(t, file, "text")
	if hasWriterNow(file) {
		t.Error("nobody has it open")
	}
	r, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if hasWriterNow(file) {
		t.Error("it is only open for reading")
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !hasWriterNow(file) {
		t.Error("the file is open for writing")
	}
	if _, err := f.WriteString(" more"); err != nil { // and nobody was in the way of the program
		t.Error(err)
	}
	f.Close()
	if hasWriterNow(file) || hasWriterNow(file+" gone") {
		t.Error("it is closed")
	}
}

// Where the disk says of every file that somebody writes to it, nobody believes that.
func TestCanSeeWriters(t *testing.T) {
	s := &Service{Config: Config{Folder: t.TempDir()}}
	if !s.canSeeWriters() {
		t.Error("nobody has a new file open")
	}
	if left, err := os.ReadDir(s.Folder); err != nil || len(left) != 0 {
		t.Errorf("something is left: %v, %v", left, err)
	}
	s.seesWriters = func() bool { return false }
	r := row{id: "e_1", name: "a.txt"}
	if err := os.Mkdir(s.folderOf(r), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(s.fileOf(r))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if is, _ := s.hasWriter(s.fileOf(r)); is {
		t.Error("on such a disk, no edit would ever end")
	}
}

// A copy whose content is at the server is deleted at the end. What a program saves at the same moment is not at the server, and stays.
func TestSaveWhileACopyIsDeleted(t *testing.T) {
	const safe, unsafe = "what the server has", "what nobody else has"
	for name, test := range map[string]struct {
		save func(t *testing.T, s *Service, r row, f *os.File) // f is open for writing since before the end
		want map[string]string
	}{
		"nobody": {func(_ *testing.T, _ *Service, _ row, f *os.File) { f.Close() }, map[string]string{}},
		"another file with the name": {func(t *testing.T, s *Service, r row, f *os.File) {
			f.Close()
			writes(t, s.fileOf(r), unsafe)
		}, map[string]string{"a.txt": unsafe}},
		"into the same file": {func(t *testing.T, _ *Service, _ row, f *os.File) {
			if _, err := f.WriteString(unsafe); err != nil {
				t.Error(err)
			}
			f.Close()
		}, map[string]string{"a.txt": safe + unsafe}},
		"in both ways": {func(t *testing.T, s *Service, r row, f *os.File) {
			if _, err := f.WriteString(unsafe); err != nil {
				t.Error(err)
			}
			f.Close()
			writes(t, s.fileOf(r), unsafe)
		}, map[string]string{"a.txt": unsafe, "conflict": safe + unsafe}}, // under a name that people see
	} {
		t.Run(name, func(t *testing.T) {
			s := &Service{Config: Config{Folder: t.TempDir(), Logger: slog.New(slog.DiscardHandler)}}
			s.seesWriters = func() bool { return true }
			r := row{id: "e_1", name: "a.txt"}
			if err := os.Mkdir(s.folderOf(r), 0o700); err != nil {
				t.Fatal(err)
			}
			writes(t, s.fileOf(r), safe)
			if runtime.GOOS == "windows" { // no file that is open gets another name there, unless its program allows that
				if err := os.Rename(s.fileOf(r), s.awayOf(r)); err != nil {
					t.Fatal(err)
				}
			}
			f, err := os.OpenFile(map[bool]string{false: s.fileOf(r), true: s.awayOf(r)}[runtime.GOOS == "windows"], os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" {
				if err := os.Rename(s.fileOf(r), s.awayOf(r)); err != nil {
					t.Fatal(err)
				}
			}
			sum := sha256.Sum256([]byte(safe))
			if runtime.GOOS != "windows" && name != "another file with the name" {
				s.deletes(r, hex.EncodeToString(sum[:])) // while it is open, its content does not count
				if err := os.Rename(s.fileOf(r), s.awayOf(r)); err != nil {
					t.Fatalf("it was deleted while a program had it open: %v", err)
				}
			}
			test.save(t, s, r, f)
			s.deletes(r, hex.EncodeToString(sum[:]))
			got := map[string]string{}
			for _, file := range others(s.folderOf(r), "") {
				text, err := os.ReadFile(file)
				if err != nil {
					t.Error(err)
				}
				name := filepath.Base(file)
				if changes.IsConflict(255, name, r.name) {
					name = "conflict"
				}
				got[name] = string(text)
			}
			if !maps.Equal(got, test.want) {
				t.Errorf("there is %q, want %q", got, test.want)
			}
		})
	}
}

// An editor renames the open file as a backup, then puts a new file in its place. On Windows the first rename needs FILE_SHARE_DELETE.
// Moving the new file directly over an open destination can fail even when the reader shares deletion.
func TestReadHoldsUpNobody(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.txt")
	writes(t, file, "first")
	writes(t, file+".new", "other")
	was, err := look(file)
	if err != nil {
		t.Fatal(err)
	}
	// Even the size and time can be the same after the save.
	if err := os.Chtimes(file+".new", time.Time{}, was.info.ModTime()); err != nil {
		t.Fatal(err)
	}
	sum, err := reads(t.Context(), file, was, func(p []byte) error {
		if string(p) != "first" {
			t.Fatalf("the reader got %q", p)
		}
		if err := os.Rename(file, file+".old"); err != nil {
			return err
		}
		return os.Rename(file+".new", file)
	})
	if !errors.Is(err, errChanging) || sum != "" {
		t.Fatalf("reading across a save gave %q, %v", sum, err)
	}
	for path, want := range map[string]string{file: "other", file + ".old": "first"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s has %q, %v, want %q", path, got, err, want)
		}
	}
}

// Every kind of save is another print, and a read that was not of one file from its beginning to its end is none.
func TestPrintAndRead(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.txt")
	writes(t, file, "first")
	was, err := look(file)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := reads(t.Context(), file, was, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // some disks count in steps of several milliseconds
	for name, save := range map[string]func() error{
		"in place": func() error { return os.WriteFile(file, []byte("other"), 0o600) },
		"by a rename": func() error {
			return errors.Join(os.WriteFile(file+".new", []byte("first"), 0o600), os.Rename(file+".new", file))
		},
		"with its old time": func() error {
			return errors.Join(os.WriteFile(file, []byte("third"), 0o600), os.Chtimes(file, time.Time{}, was.info.ModTime()))
		},
	} {
		if err := save(); err != nil {
			t.Fatal(err)
		}
		now, err := look(file)
		if err != nil || now.is(was) && !(runtime.GOOS == "windows" && name == "with its old time") {
			t.Errorf("%s: the same print: %v", name, err)
		}
		if _, err := reads(t.Context(), file, was, nil); !now.is(was) && !errors.Is(err, errChanging) {
			t.Errorf("%s: a read of the old one: %v", name, err)
		}
		if runtime.GOOS != "windows" {
			was = now
			time.Sleep(20 * time.Millisecond)
		}
	}
	now, _ := look(file)
	isFirst := true
	_, err = reads(t.Context(), file, now, func([]byte) error { // somebody writes while it is read
		if isFirst {
			isFirst = false
			return os.WriteFile(file, []byte("another length"), 0o600)
		}
		return nil
	})
	if !errors.Is(err, errChanging) {
		t.Errorf("a file that was written meanwhile: %v", err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if now, _ = look(file); true {
		if _, err := reads(ended, file, now, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("after the end: %v", err)
		}
	}
	if sum == "" {
		t.Error("no sum")
	}
	for name, make := range map[string]func(string) error{"folder": func(name string) error { return os.Mkdir(name, 0o700) }, "link": func(name string) error { return os.Symlink(file, name) }} {
		other := filepath.Join(t.TempDir(), name)
		if err := make(other); err != nil {
			t.Skip(err) // not everybody may make links on Windows
		}
		if _, err := look(other); !errors.Is(err, errNoFile) || !isGone(err) {
			t.Errorf("a %s: %v", name, err)
		}
	}
}
