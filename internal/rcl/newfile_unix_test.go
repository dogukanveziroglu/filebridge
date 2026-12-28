//go:build unix

package rcl

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Somebody has given the name of an open file to another one. That does not get its time.
func TestSetTimeOnDisk(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the time goes to what has the name")
	}
	name, other := filepath.Join(t.TempDir(), "new"), filepath.Join(t.TempDir(), "other")
	then, now := time.Date(2023, 4, 5, 6, 7, 8, 0, time.UTC), time.Date(2025, 6, 7, 8, 9, 10, 123456789, time.UTC)
	if err := errors.Join(os.WriteFile(name, nil, 0o600), os.WriteFile(other, nil, 0o600), os.Chtimes(other, then, then)); err != nil {
		t.Fatal(err)
	}
	file, _, err := openToRead(t.Context(), name, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err := errors.Join(os.Remove(name), os.Link(other, name), setTimeOnDisk(file, now)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(other); err != nil || !info.ModTime().Equal(then) {
		t.Errorf("the other file: %v, %v", info, err)
	}
	if info, err := file.Stat(); err != nil || !info.ModTime().Equal(now) {
		t.Errorf("the new file: %v, %v", info, err)
	}
}
