package acceptance

import (
	"syscall"
	"testing"
	"unsafe"
)

// A limit for the size of files ends a write in the middle, as a full disk does. It also stops
// the log of the engine meanwhile.
func TestCriterion6FullDisk(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.add("webdav", "", map[string]string{"url": "https://storage.example.com"})
	limit := func(set, old *syscall.Rlimit) {
		t.Helper()
		_, _, errno := syscall.Syscall6(syscall.SYS_PRLIMIT64, uintptr(e.process.Process.Pid), syscall.RLIMIT_FSIZE,
			uintptr(unsafe.Pointer(set)), uintptr(unsafe.Pointer(old)), 0, 0)
		if errno != 0 {
			t.Fatal(errno)
		}
	}
	var before syscall.Rlimit
	limit(nil, &before)
	e.checkFailedSave(func() { limit(&syscall.Rlimit{Cur: 100, Max: before.Max}, nil) }, func() { limit(&before, nil) })
}
