package spool

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// What the queue finds on the disk is the time that the last call has given the file, also after the file was closed, and a file that somebody has open can be
// deleted. On Windows, that is not so by itself.
func TestTimesAndDeletionsOnTheRealDisk(t *testing.T) {
	cfg := Config{Folder: filepath.Join(t.TempDir(), "spool"), Database: "database", Most: Most}
	s, _, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	onDisk := func(n int64) time.Time {
		t.Helper()
		info, err := os.Stat(s.(*folder).path(n))
		if err != nil {
			t.Fatal(err)
		}
		return info.ModTime()
	}
	last := time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC)
	if runtime.GOOS == "windows" { // where Go reads no later one
		last = time.Date(2262, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	packed := time.Date(2001, 2, 3, 4, 5, 6, 700, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for n, test := range []struct {
		name string
		does func(f, other File)
		want time.Time // or zero for now
	}{
		{"written", func(f, _ File) {}, time.Time{}},
		{"with a time", func(f, _ File) { must(f.SetTime(packed)) }, packed},
		{"with a time, through another open file", func(_, other File) { must(other.SetTime(packed)) }, packed},
		{"written after that", func(f, other File) {
			must(f.SetTime(packed))
			_, err := other.WriteAt([]byte("x"), 0)
			must(err)
		}, time.Time{}},
		{"cut after that", func(f, _ File) { must(f.SetTime(packed)); must(f.Truncate(1)) }, time.Time{}},
		{"after 2262", func(f, _ File) { must(f.SetTime(time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC))) }, last},
		{"before 1970", func(f, _ File) { must(f.SetTime(time.Date(1950, 1, 1, 0, 0, 0, 0, time.UTC))) }, time.Date(1950, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if test.want.Year() > 2262 && runtime.GOOS == "darwin" {
			continue
		}
		n := int64(n + 1)
		f, err := s.Make(n)
		must(err)
		other, err := s.Open(n)
		must(err)
		_, err = f.WriteAt([]byte("content"), 0)
		must(err)
		test.does(f, other)
		at := f.Time()
		must(f.Sync())
		must(f.Close())
		must(other.Close())
		if got := onDisk(n); !test.want.IsZero() && got.Sub(test.want).Abs() > time.Microsecond || test.want.IsZero() && time.Since(got).Abs() > time.Minute || got.Sub(at).Abs() > time.Second {
			t.Errorf("%s: the disk has %v, and the spool %v", test.name, got, at)
		}
	}

	f, err := s.Open(1)
	must(err)
	used := s.(*folder).used
	must(s.Delete(1))
	if _, err := os.Stat(s.(*folder).path(1)); !os.IsNotExist(err) {
		t.Errorf("a file that was deleted while it was open: %v", err)
	}
	part := make([]byte, 7)
	if _, err := f.ReadAt(part, 0); err != nil || string(part) != "content" {
		t.Errorf("whoever has it open reads %q, %v", part, err)
	}
	must(f.Close())
	if now := s.(*folder).used; now != used-7 {
		t.Errorf("after that %d bytes count, and before %d", now, used)
	}
	// A scanner or a backup reads one, and on Windows nobody can delete it then. It goes with the next one.
	scanned, err := os.Open(s.(*folder).path(2))
	must(err)
	if err := s.Delete(2); (err != nil) != (runtime.GOOS == "windows") {
		t.Errorf("a file that a scanner reads: %v", err)
	}
	must(scanned.Close())
	must(s.Delete(3))
	if _, err := os.Stat(s.(*folder).path(2)); !os.IsNotExist(err) {
		t.Errorf("after the scanner, the file is still there: %v", err)
	}
	if room, err := (system{}).Free(cfg.Folder); err != nil || room <= 0 || room == mostFree && runtime.GOOS != "darwin" {
		t.Errorf("the disk has %d bytes free, %v", room, err)
	}
}
