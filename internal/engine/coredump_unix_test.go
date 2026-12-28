//go:build unix

package engine

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestCoreDumpsAreOff(t *testing.T) {
	start(t, t.Context(), Options{Dirs: tempDirs(t)}, &fakeCore{})
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit != noDump && limit != (syscall.Rlimit{}) { // which the system can have had before
		t.Errorf("core dump limit is %+v", limit)
	}
}

// An administrator can have turned core dumps off for everybody. Nobody has to hear then that this is not possible.
func TestCoreDumpsAreOffAlready(t *testing.T) {
	const child = "FILEBRIDGE_TEST_CORE_LIMIT"
	if os.Getenv(child) != "" {
		if err := disableCoreDumps(); errors.Is(err, syscall.EPERM) {
			t.Error(err)
		}
		return
	}
	run := exec.CommandContext(t.Context(), "/bin/sh", "-c", `ulimit -c 0 && exec "$0" -test.run '^TestCoreDumpsAreOffAlready$'`, os.Args[0])
	run.Env = append(os.Environ(), child+"=1")
	if out, err := run.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}

	if err := checkZeroLimit("core.%p\n"); err != nil {
		t.Error(err)
	}
	if checkZeroLimit("|/usr/lib/systemd/systemd-coredump %P\n") == nil {
		t.Error("nobody hears that a program gets the memory")
	}
}
