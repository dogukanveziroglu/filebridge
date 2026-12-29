package fusefront

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestProblem(t *testing.T) {
	full, empty := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "fusermount3"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(empty, "fuse")
	for _, test := range []struct {
		name, path, device string
		system             []string
		missing            string
	}{
		{"all is there", empty, full, []string{empty, full}, ""},
		{"only in the PATH", full, full, []string{empty}, ""},
		{"no package", empty, full, []string{empty}, "fuse3"},
		{"no device", full, gone, nil, gone},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("PATH", test.path)
			err := new(front).problem(test.system, test.device)
			if test.missing == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			e, ok := errors.AsType[*wire.Error](err)
			if !ok || e.Code != wire.CodeMountUnavailable || e.Details == nil || len(e.Details.Missing) != 1 || e.Details.Missing[0] != test.missing {
				t.Errorf("got %v", err)
			}
		})
	}
}

// A folder in PATH can be in a volume. If the engine looked there, it would ask its own mount.
func TestTheHelperIsFoundOnce(t *testing.T) {
	first, later := t.TempDir(), t.TempDir()
	f := new(front)
	t.Setenv("PATH", first)
	if _, err := f.helper(nil); err == nil {
		t.Fatal("it was found in an empty folder")
	}
	for _, folder := range []string{first, later} {
		if err := os.WriteFile(filepath.Join(folder, "fusermount3"), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{first, later} {
		t.Setenv("PATH", path)
		if got, err := f.helper(nil); err != nil || got != filepath.Join(first, "fusermount3") {
			t.Errorf("with the PATH %s: got %q, %v", path, got, err)
		}
	}
}

// The runtime of Go has open files of its own, and gets them when the program first needs them. If that were in this thread, nobody else would
// have them. go-fuse opens a file when it is loaded, and this test fails when that is over.
func TestApartIsTheFirstThatAProgramDoes(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(self)
	c.Env = append(os.Environ(), "FRONT_TEST_APART=1")
	if out, err := c.CombinedOutput(); err != nil || string(out) != "fine" {
		t.Errorf("%v, %.300s", err, out)
	}
}

// The thread has a table of open files of its own, and the runtime of Go goes on working in it.
func TestApart(t *testing.T) {
	if err := unix.Unshare(0); err != nil {
		t.Skip(err)
	}
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for range 200 {
		apart(func() {
			if _, err := unix.FcntlInt(file.Fd(), unix.F_GETFD, 0); err != unix.EBADF {
				t.Errorf("the thread has a file of the others: %v", err)
			}
			runtime.GC()
		})
	}
	if to, err := os.Readlink(fmt.Sprint("/proc/self/fd/", file.Fd())); err != nil || to != os.DevNull {
		t.Errorf("the others have lost it: %q, %v", to, err)
	}
}
