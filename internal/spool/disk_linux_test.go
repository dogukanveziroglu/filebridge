package spool

import (
	"path/filepath"
	"testing"
)

// The disk of this computer knows how much of a file it really has.
func TestRoomOfAFileWithHoles(t *testing.T) {
	f, err := system{}.Open(filepath.Join(t.TempDir(), "1"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size, some = 1 << 20, 100_000
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if room, err := f.Room(); err != nil || room >= some {
		t.Errorf("with nothing in it, a file takes %d bytes: %v", room, err)
	}
	if _, err := f.WriteAt(make([]byte, some), size/2); err != nil {
		t.Fatal(err)
	}
	room, err := f.Room()
	if err != nil || room < some || room >= size {
		t.Errorf("with %d bytes in it, it takes %d: %v", some, room, err)
	}
	if own, err := f.Own(); err == nil && own != room { // a disk in memory does not say it
		t.Errorf("it takes %d bytes, and has %d for itself", room, own)
	}
}
