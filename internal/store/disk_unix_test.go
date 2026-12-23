//go:build unix

package store

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestReadOnlyFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write everywhere")
	}
	s := newStore(t)
	must(t, s.Add(nas()))
	must(t, os.Chmod(s.cfg.Dir, 0o500))
	repair := func() { must(t, os.Chmod(s.cfg.Dir, 0o700)) }
	t.Cleanup(repair)
	wantFailedSaves(t, s, repair)
}

// A limit for the size of files ends a write in the middle, as a full disk does.
func TestFullDisk(t *testing.T) {
	const limited = "FILEBRIDGE_TEST_LIMITED"
	if os.Getenv(limited) == "" {
		// In a process of its own, because "go test" lets this one write a log, and that would
		// fail as well.
		child := exec.Command(os.Args[0], "-test.run=^TestFullDisk$")
		child.Env = append(os.Environ(), limited+"=1")
		if out, err := child.CombinedOutput(); err != nil {
			t.Errorf("%v\n%s", err, out)
		}
		return
	}
	s := newStore(t)
	must(t, s.Add(nas()))
	var before syscall.Rlimit
	must(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &before))
	repair := func() { must(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &before)) }
	t.Cleanup(repair)
	limit := before
	limit.Cur = 100
	must(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit))
	wantFailedSaves(t, s, repair)
}
