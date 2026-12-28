package signin

import (
	"os"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
)

// Without a free file handle, nobody can listen. That is no computer without IPv6, and the user must not wait for a browser
// that finds nobody.
func TestNoFreeFileHandle(t *testing.T) {
	testcloud.HoldPort(t)
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &old); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 64, Max: old.Max}); err != nil {
		t.Fatal(err)
	}
	var open []*os.File
	defer func() {
		for _, f := range open {
			f.Close()
		}
		_ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &old)
	}()
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			break
		}
		open = append(open, f)
	}
	for _, free := range []int{0, 1} { // with one, the first address gets it
		if free > 0 {
			open[len(open)-1].Close()
			open = open[:len(open)-1]
		}
		c := NewCallback()
		if _, done, err := c.expect("one"); err == nil {
			done()
			t.Errorf("with %d free handles, the sign-in waits with %d listeners", free, len(c.stop))
		}
	}
}
