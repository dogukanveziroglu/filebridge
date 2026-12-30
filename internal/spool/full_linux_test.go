package spool_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
)

// A real disk that is full in the middle of a write. This needs the right to mount, see scripts/alone.sh.
func TestFullDiskOfTheSystem(t *testing.T) {
	disk := t.TempDir()
	if err := unix.Mount("tmpfs", disk, "tmpfs", 0, "size=1m"); err != nil {
		t.Skipf("cannot mount: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(disk, unix.MNT_DETACH) })
	s := newSpool(t, filepath.Join(disk, "spool"))
	f, err := s.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(make([]byte, 100_000), 0); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(disk, "other")
	if err := os.WriteFile(other, make([]byte, 700_000), 0o600); err != nil { // the spool learns of it only a second later
		t.Fatal(err)
	}
	if _, err := f.Append(make([]byte, 500_000)); !errors.Is(err, spool.ErrFull) || f.Size() != 100_000 {
		t.Fatalf("the write: %v, and the file has %d bytes", err, f.Size())
	}
	if info, err := os.Stat(filepath.Join(disk, "spool", "1")); err != nil || info.Size() != 100_000 {
		t.Errorf("on the disk it has %d bytes: %v", info.Size(), err)
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // then the disk is asked again
	if off, err := f.Append(make([]byte, 500_000)); off != 100_000 || err != nil || f.Sync() != nil {
		t.Errorf("the same write once more, at %d: %v", off, err)
	}
}
