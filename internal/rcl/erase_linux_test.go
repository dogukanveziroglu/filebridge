package rcl

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/unix"
)

// withOwnDisks runs a test once more as a program that may mount disks of its own, and reports whether this is
// that program.
func withOwnDisks(t *testing.T) bool {
	t.Helper()
	const inside = "FILEBRIDGE_TEST_WITH_DISKS"
	if os.Getenv(inside) != "" {
		return true
	}
	c := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	c.Env = append(os.Environ(), inside+"=1")
	c.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
	}
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		t.Skipf("this system does not allow a program with disks of its own: %v", err)
	}
	if err != nil {
		t.Errorf("%v\n%s", err, out)
	} else if !strings.Contains(string(out), "--- PASS") {
		t.Skipf("%s", out)
	}
	return false
}

func mountAt(t testing.TB, source, at, kind string) {
	t.Helper()
	flags := uintptr(0)
	if kind == "" {
		flags = unix.MS_BIND
	}
	if err := unix.Mount(source, at, kind, flags, ""); err != nil {
		t.Skipf("no disk can be mounted: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(at, unix.MNT_DETACH) })
}

// refuseCalls makes the system answer some calls of this process with an error, as old systems and sandboxes
// do.
func refuseCalls(t testing.TB, number syscall.Errno, calls ...uint32) {
	t.Helper()
	filter := []unix.SockFilter{{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS}} // the number of the call
	for _, call := range calls {
		filter = append(filter,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: call, Jf: 1},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(number)})
	}
	filter = append(filter, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Skip(err)
	}
	if _, _, number := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program))); number != 0 {
		t.Skip(number)
	}
}

// eraseWithDisks deletes a thing in which disks are mounted, without and with the look before. Each of the
// two has to see them by itself.
func eraseWithDisks(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, trash+"/thing/a", trash+"/thing/usb/", trash+"/thing/sub/bind/", trash+"/thing/sub/file", trash+"/thing/z/b", "home/letter", "one file")
	thing := filepath.Join(dir, trash, "thing")
	mountAt(t, "tmpfs", thing+"/usb", "tmpfs")
	mountAt(t, dir+"/home", thing+"/sub/bind", "")
	mountAt(t, dir+"/one file", thing+"/sub/file", "")
	put(t, thing, "usb/film")
	precious := []string{"home/letter", "one file", trash + "/thing/usb/film"}
	wantAll := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if content, err := os.ReadFile(filepath.Join(dir, name)); err != nil || len(content) == 0 {
				t.Errorf("%s: %q, %v", name, content, err)
			}
		}
	}
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		if _, stays, err := open.Erase(t.Context(), "thing", yes, quiet); err != nil || wire.CodeOf(stays) != wire.CodeInUse {
			t.Errorf("%v, %v", stays, err)
		}
		wantAll(append(precious, trash+"/thing/a", trash+"/thing/z/b")...)
		for _, isDry := range []bool{true, false} {
			w := &walk{TrashOnDisk: open, ctx: t.Context(), alive: quiet, isDry: isDry, frames: append([]frame(nil), open.frames...), remains: &Remains{}}
			if err := w.tree("thing"); err != nil || !errors.Is(w.remains.first, ErrDisk) {
				t.Errorf("dry %t: %v, %v", isDry, w.remains.first, err)
			}
			wantAll(precious...)
			if isThere(thing+"/z/b") != isDry {
				t.Errorf("dry %t: the rest is there: %t", isDry, !isDry)
			}
			if !isDry && w.remains.count != 3 {
				t.Errorf("%d things stay", w.remains.count)
			}
		}
	})
}

func TestEraseLeavesDisksAlone(t *testing.T) {
	if withOwnDisks(t) {
		eraseWithDisks(t)
	}
}

// Before Linux 5.8, statx does not say the number of a mount, and old sandboxes do not know the call.
func TestEraseWithoutStatx(t *testing.T) {
	if !withOwnDisks(t) {
		return
	}
	refuseCalls(t, unix.EPERM, unix.SYS_STATX)
	eraseWithDisks(t)
	if !hasNoStatx.Load() {
		t.Error("the call was not refused")
	}
	dir := t.TempDir()
	put(t, dir, trash+"/thing/closed/a", trash+"/thing/b")
	if err := os.Symlink("nowhere", filepath.Join(dir, trash, "thing/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, trash, "thing/closed"), 0); err != nil {
		t.Fatal(err)
	}
	eraseAll(t, dir, "thing")
}

// Without the numbers of the mounts nobody can tell a disk from a folder, so nothing is deleted.
func TestEraseWhereNobodyKnowsTheDisks(t *testing.T) {
	if !withOwnDisks(t) {
		return
	}
	dir := t.TempDir()
	put(t, dir, trash+"/thing/a")
	mountAt(t, "tmpfs", "/proc", "tmpfs")
	refuseCalls(t, unix.ENOSYS, unix.SYS_STATX)
	b := onlyLocal(t)
	if _, err := b.OpenTrash(dir[1:]+"/"+trash, 2); wire.CodeOf(err) != wire.CodeCannotErase {
		t.Errorf("got error %v", err)
	}
}

// Whoever mounts a disk over the trash hides what is in it. A folder with the same name on the disk is
// another one.
func TestEraseBelowADisk(t *testing.T) {
	if !withOwnDisks(t) {
		return
	}
	dir := t.TempDir()
	put(t, dir, trash+"/thing/a", "other/2026-12-25_100000_abc/thing/a")
	b := onlyLocal(t)
	open, err := b.OpenTrash(dir[1:]+"/"+trash, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	mountAt(t, dir+"/other", filepath.Join(dir, ".filebridge-trash"), "")
	if _, err := b.OpenTrash(dir[1:]+"/"+trash, 2); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("got error %v", err)
	}
	if err := open.Check(); wire.CodeOf(err) != wire.CodeRemoteError {
		t.Errorf("got error %v", err)
	}
	if _, stays, err := open.Erase(t.Context(), "thing", yes, quiet); err == nil {
		t.Errorf("it was deleted below the disk: %v", stays)
	}
	if !isThere(dir + "/other/2026-12-25_100000_abc/thing/a") {
		t.Error("the thing on the disk is gone")
	}
}

// The disk may still have what was deleted, and nobody can find out. An error has to say so.
func TestFlushOfATrashWithoutAnAnswer(t *testing.T) {
	if !withOwnDisks(t) {
		return
	}
	dir := t.TempDir()
	put(t, dir, trash+"/a")
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		if err := open.Flush(); err != nil {
			t.Error(err)
		}
		refuseCalls(t, unix.EIO, unix.SYS_FSYNC)
		if err := open.Flush(); err == nil || !strings.Contains(err.Error(), "nobody can tell") {
			t.Errorf("got error %v", err)
		}
	})
}
