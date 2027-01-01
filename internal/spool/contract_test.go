package spool_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
)

func newSpool(t *testing.T, folder string) spool.Spool {
	t.Helper()
	s, aside, err := spool.Open(spool.Config{Folder: folder, Database: "one", Most: spool.Most})
	if err != nil || aside != "" {
		t.Fatalf("%q: %v", aside, err)
	}
	return s
}

func text(t *testing.T, f spool.File) string {
	t.Helper()
	all, err := io.ReadAll(io.NewSectionReader(f, 0, 1<<40))
	if err != nil || int64(len(all)) != f.Size() {
		t.Fatalf("read %d of %d bytes: %v", len(all), f.Size(), err)
	}
	return string(all)
}

// What the core and the queue expect of a spool, for the real one and for the one in memory with which they are tested.
func TestContract(t *testing.T) {
	for name, s := range map[string]spool.Spool{"disk": newSpool(t, filepath.Join(t.TempDir(), "spool")), "memory": testspool.New()} {
		t.Run(name, func(t *testing.T) {
			must := func(f spool.File, err error) spool.File {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				return f
			}
			a := must(s.Make(1))
			if _, err := s.Make(1); !errors.Is(err, fs.ErrExist) {
				t.Errorf("a number that is taken: %v", err)
			}
			b := must(s.Open(1))
			for _, err := range []error{
				func() error { _, err := a.WriteAt([]byte("one"), 0); return err }(),
				func() error { off, err := b.Append([]byte("two")); return errors.Join(err, is(off, 3)) }(),
				a.Truncate(5),
				func() error { _, err := b.WriteAt([]byte("!"), 7); return err }(), // with a hole
			} {
				if err != nil {
					t.Fatal(err)
				}
			}
			if got := text(t, a); got != "onetw\x00\x00!" {
				t.Errorf("the file has %q", got)
			}
			at := time.Date(1999, 12, 31, 23, 59, 58, 123456700, time.UTC)
			if err := errors.Join(a.SetTime(at), b.Sync()); err != nil || !b.Time().Equal(at) {
				t.Errorf("the time is %v: %v", b.Time(), err)
			}
			c := must(s.Copy(context.Background(), 2, 1))
			if !c.Time().Equal(at) || text(t, c) != text(t, a) {
				t.Errorf("the copy has %q of %v", text(t, c), c.Time())
			}
			if _, err := c.Append([]byte("more")); err != nil || c.Time().Equal(at) || text(t, a) != "onetw\x00\x00!" {
				t.Errorf("after a write to the copy, the first has %q: %v", text(t, a), err)
			}
			brought := must(testspool.New().Bring(context.Background(), 9, a))
			if !brought.Time().Equal(a.Time()) || text(t, brought) != text(t, a) {
				t.Errorf("a file of this spool in another one has %q of %v", text(t, brought), brought.Time())
			}
			back := must(s.Bring(context.Background(), 4, brought))
			if text(t, back) != text(t, a) || back.Sync() != nil || back.Close() != nil || s.Delete(4) != nil {
				t.Errorf("and back again %q", text(t, back))
			}
			ended, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := s.Copy(ended, 3, 1); !errors.Is(err, context.Canceled) {
				t.Errorf("a copy that nobody wants any more: %v", err)
			}
			if _, err := s.Open(3); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("something is left of it: %v", err)
			}
			if err := errors.Join(s.Delete(1), s.Delete(1), b.Close()); err != nil {
				t.Error(err)
			}
			if _, err := s.Open(1); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a deleted file: %v", err)
			}
			if _, err := a.Append([]byte("?")); err != nil || text(t, a) != "onetw\x00\x00!?" || a.SetTime(at) != nil || a.Sync() != nil {
				t.Errorf("whoever has it open sees %q: %v", text(t, a), err)
			}
			if err := errors.Join(a.Close(), c.Close()); err != nil {
				t.Error(err)
			}
			if aside, err := s.Tidy([]int64{}, 2); aside != "" || err != nil {
				t.Errorf("tidied: %q, %v", aside, err)
			}
			if _, err := s.Open(2); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a file without a row: %v", err)
			}
		})
	}
}

func is(got, want int64) error {
	if got != want {
		return fmt.Errorf("got %d, want %d", got, want)
	}
	return nil
}

// Another engine finds everything as it was, also strange times. What it does not know of keeps its place.
func TestOpenAgain(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "spool")
	s := newSpool(t, folder)
	first := time.Unix(0, 1).UTC()
	if runtime.GOOS == "windows" { // which has no shorter time
		first = time.Unix(0, 100).UTC()
	}
	times := []time.Time{first, time.Date(2300, 1, 2, 3, 4, 5, 6, time.UTC), time.Date(1890, 1, 1, 0, 0, 0, 0, time.UTC)}
	var want []time.Time
	for i, at := range times {
		f, err := s.Make(int64(i + 1))
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteAt([]byte("x"), int64(i))
		if err := errors.Join(err, f.SetTime(at), f.Sync()); err != nil {
			t.Fatal(err)
		}
		if want = append(want, f.Time()); i == 0 && !want[0].Equal(at) {
			t.Errorf("%v became %v", at, want[0])
		}
		f.Close()
	}
	info, err := os.Stat(filepath.Join(folder, "1"))
	if err != nil || info.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Errorf("others can read it: %v, %v", info.Mode(), err)
	}
	for _, name := range []string{"notes.txt", "007", "-1", "0"} {
		if err := os.WriteFile(filepath.Join(folder, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s = newSpool(t, folder)
	if aside, err := s.Tidy([]int64{1, 2, 3}, 3); aside != "" || err != nil {
		t.Errorf("tidied: %q, %v", aside, err)
	}
	for i := range times {
		f, err := s.Open(int64(i + 1))
		if err != nil {
			t.Fatal(err)
		}
		if f.Size() != int64(i+1) || !f.Time().Equal(want[i]) {
			t.Errorf("file %d has %d bytes of %v, want %v", i+1, f.Size(), f.Time(), want[i])
		}
		f.Close()
	}
	if _, err := os.Stat(filepath.Join(folder, "notes.txt")); err != nil {
		t.Error(err)
	}
}

// The files of another database go to a folder of their own, also if the spool is a link to another disk. A warning can find it later.
func TestAnotherDatabase(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder, link := filepath.Join(base, "disk", "files"), filepath.Join(base, "spool")
	if err := errors.Join(os.Mkdir(filepath.Join(base, "disk"), 0o700), os.Mkdir(folder, 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(folder, link); err != nil {
		t.Skip(err)
	}
	s := newSpool(t, link)
	open := func(database string) (string, error) {
		_, aside, err := spool.Open(spool.Config{Folder: link, Database: database, Most: spool.Most})
		return aside, err
	}
	if aside, err := open("two"); aside != "" || err != nil {
		t.Errorf("a spool without files: %q, %v", aside, err)
	}
	f, err := s.Make(5)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	aside, err := open("six")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(aside, "5")); err != nil {
		t.Error(err)
	}
	if s, _, err = spool.Open(spool.Config{Folder: link, Database: "six", Most: spool.Most}); err != nil {
		t.Fatal(err)
	}
	if f, err = s.Make(7); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if s, _, err = spool.Open(spool.Config{Folder: link, Database: "six", Most: spool.Most}); err != nil {
		t.Fatal(err)
	}
	second, err := s.Tidy(nil, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(folder, "old-20260102-030405"), 0o700); err != nil { // which has nothing for anybody
		t.Fatal(err)
	}
	all, err := spool.Aside(link)
	if want := []string{aside, second}; err != nil || !slices.Equal(all, want) || filepath.Dir(aside) != folder || second == aside {
		t.Errorf("found %q: %v, want %q", all, err, want)
	}
}

// Many programs at once: no line is lost, nobody reads the half of one, and a copy has one moment.
func TestTogether(t *testing.T) {
	s := newSpool(t, filepath.Join(t.TempDir(), "spool"))
	const programs, lines = 8, 200
	line := func(i int) string { return strings.Repeat(string(rune('a'+i)), 99) + "\n" }
	isWhole := func(text string) bool {
		for one := range strings.Lines(text) {
			if one != line(int(one[0]-'a')) {
				return false
			}
		}
		return true
	}
	first, err := s.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	var wait, readers sync.WaitGroup
	done := make(chan struct{})
	for i := range programs {
		wait.Go(func() {
			f, err := s.Open(1)
			if err != nil {
				t.Error(err)
				return
			}
			defer f.Close()
			for n := range lines {
				if _, err := f.Append([]byte(line(i))); err != nil {
					t.Error(err)
				}
				if n%20 == 0 {
					if err := f.Sync(); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	for i := range 2 {
		readers.Go(func() {
			for n := int64(1); ; n++ {
				select {
				case <-done:
					return
				default:
				}
				if i == 0 {
					page := make([]byte, 100*(n%7+1))
					if got, _ := first.ReadAt(page, first.Size()/200*100); got%100 != 0 || !isWhole(string(page[:got])) {
						t.Errorf("a reader sees %q", page[:got])
					}
					continue
				}
				f, err := s.Copy(context.Background(), n+1, 1)
				if err != nil {
					t.Error(err)
					return
				}
				if got := text(t, f); !isWhole(got) {
					t.Errorf("the copy has %q", got)
				}
				f.Close()
				if err := s.Delete(n + 1); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wait.Wait()
	close(done)
	readers.Wait()
	if got := text(t, first); len(got) != programs*lines*100 || !isWhole(got) {
		t.Errorf("%d bytes are there, want %d", len(got), programs*lines*100)
	}
}

// The spool can be a link into a folder that only an administrator can list.
func TestSpoolInAClosedFolder(t *testing.T) {
	base := t.TempDir()
	disk, link := filepath.Join(base, "disk"), filepath.Join(base, "spool")
	if err := errors.Join(os.MkdirAll(filepath.Join(disk, "files"), 0o700), os.Chmod(disk, 0o300)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(disk, 0o700) })
	if err := os.Symlink(filepath.Join(disk, "files"), link); err != nil {
		t.Skip(err)
	}
	f, err := newSpool(t, link).Make(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		t.Error(err)
	}
}
