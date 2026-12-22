//go:build unix

package engine

import (
	"syscall"
	"testing"
)

func TestCoreDumpsAreOff(t *testing.T) {
	start(t, t.Context(), Options{Dirs: tempDirs(t)}, &fakeCore{})
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit != (syscall.Rlimit{}) {
		t.Errorf("core dump limit is %+v", limit)
	}
}
