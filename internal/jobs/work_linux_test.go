package jobs_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withDisks runs a test once more as a program that may mount disks of its own, and reports whether this is that program.
func withDisks(t *testing.T) bool {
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

// The disk with the original is unmounted: before the work begins, and later in the moment in which somebody asks for the first file that is to be deleted. An
// empty folder is in its place then, and everything looks gone. Nothing is deleted, and the run goes on when the disk is back. The same with a disk below the
// original, on which only a part of the plan is.
func TestWorkWhenADiskGoes(t *testing.T) {
	if !withDisks(t) {
		return
	}
	for _, place := range []string{"", "usb"} {
		t.Run("at "+place, func(t *testing.T) {
			w := newWorld(t)
			at, disk := filepath.Join(w.at["a"], place), t.TempDir()
			mount := func() {
				t.Helper()
				if err := syscall.Mount(disk, at, "", syscall.MS_BIND, ""); err != nil {
					t.Skipf("no disk can be mounted: %v", err)
				}
			}
			unmount := func() {
				if err := syscall.Unmount(at, syscall.MNT_DETACH); err != nil {
					t.Error(err)
				}
			}
			if err := os.MkdirAll(at, 0o700); err != nil {
				t.Fatal(err)
			}
			mount()
			t.Cleanup(func() { _ = syscall.Unmount(at, syscall.MNT_DETACH) })
			for i := range 30 {
				w.write("a", filepath.Join(place, fmt.Sprintf("%d/%02d", i%5, i)))
			}
			w.write("a", "beside")
			job := w.add(wire.ModeMirror)
			w.start(w.look(job.ID))
			for i := range 15 {
				if err := os.Remove(filepath.Join(at, fmt.Sprintf("%d/%02d", i%5, i))); err != nil {
					t.Fatal(err)
				}
			}
			want, _ := w.tree("a")
			has := func(when string, files int) {
				t.Helper()
				if b, trash := w.tree("b"); len(b) != files || len(b)+len(trash) != 31 {
					t.Errorf("%s: the target has %d files, want %d, and %d in the trash", when, len(b), files, len(trash))
				}
			}

			plan := w.look(job.ID)
			unmount()
			if _, err := w.jobs.Start(t.Context(), plan.ID, wire.StartRun{Seen: plan.Seen, Accept: kinds(plan)}); err != nil {
				t.Fatal(err)
			}
			if r := w.until(plan.ID, "stopped", hasEnded); r.Result != wire.ResultStopped || r.Reason == nil || r.Reason.Code != wire.CodeChanged {
				t.Errorf("without its disk, the run has ended as %+v, %+v", r, r.Reason)
			}
			has("before the work", 31)

			mount()
			plan = w.look(job.ID)
			var isGone atomic.Bool
			w.files.asked = func(path string) {
				if strings.HasPrefix(path, w.side("a").Path) && isGone.CompareAndSwap(false, true) {
					unmount()
				}
			}
			if _, err := w.jobs.Start(t.Context(), plan.ID, wire.StartRun{Seen: plan.Seen, Accept: kinds(plan)}); err != nil {
				t.Fatal(err)
			}
			if place != "" { // only what is on that disk is not as in the plan
				if r := w.until(plan.ID, "at its end", hasEnded); r.Result != wire.ResultNeedsYou || r.Steps.Done != 0 || r.Steps.Failed != 15 {
					t.Errorf("without the disk below it, the run has ended as %+v, %+v", r, r.Reason)
				}
				has("with a disk that went", 31)
				mount()
				w.start(w.look(job.ID))
			} else {
				r := w.until(plan.ID, "waiting", func(r wire.Run) bool { return r.Reason != nil })
				if r.Reason.Code != wire.CodePathNotFound || !strings.Contains(r.Reason.Message, "another disk") {
					t.Errorf("it waits for %+v", r.Reason)
				}
				has("while it waits", 31)
				mount()
				if r = w.until(plan.ID, "at its end", hasEnded); r.Result != wire.ResultDone || r.Steps.Done != 15 {
					t.Errorf("with the disk again, the run has ended as %+v, %+v", r, r.Reason)
				}
			}
			has("at the end", 16)
			if b, _ := w.tree("b"); !maps.Equal(b, want) {
				t.Errorf("the target has %q, want %q", slices.Sorted(maps.Keys(b)), slices.Sorted(maps.Keys(want)))
			}
		})
	}
}

// Old disks have names that are no text at all. JSON would change them, and the questions right before a step would be about something else.
func TestWorkWithNamesThatAreNoText(t *testing.T) {
	w := newWorld(t)
	names := []string{"caf\xe9/one", "caf\xe9/two", "caf\xe9/stays\xff", "old\xfe/deep\xe9/x", "file\xe9", "room\xe9/in", "stays", "name\xe9"}
	for _, name := range names {
		w.write("a", name)
	}
	job := w.add(wire.ModeMirror)
	same := func(when string) {
		t.Helper()
		a, _ := w.tree("a")
		if b, _ := w.tree("b"); !maps.Equal(a, b) {
			t.Errorf("%s: the target has %q, want %q", when, b, a)
		}
		if again := w.look(job.ID); len(again.Groups) != 0 {
			t.Errorf("%s: the next look finds %q", when, groups(again))
		}
		w.nothingIsLost(when)
	}
	if r := w.start(w.look(job.ID)); r.Result != wire.ResultDone {
		t.Fatalf("got %+v", r)
	}
	same("after the first run")
	at := func(name string) string { return filepath.Join(w.at["a"], name) }
	if err := errors.Join(os.Remove(at("caf\xe9/one")), os.RemoveAll(at("old\xfe")), os.Remove(at("file\xe9")), os.RemoveAll(at("room\xe9")), os.Rename(at("name\xe9"), at("caf\xe9/new\xe8"))); err != nil {
		t.Fatal(err)
	}
	w.write("a", "caf\xe9/two", "again")
	w.write("a", "file\xe9/in")
	w.write("a", "room\xe9")
	r := w.start(w.look(job.ID))
	if r.Result != wire.ResultDone || r.Steps.Done != r.Steps.Total {
		t.Errorf("got %+v, %+v", r, w.entries(r.ID, jobs.Filter{State: "failed"}))
	}
	if !slices.Contains(groups(r), "moved b 1") {
		t.Errorf("the plan was %q", groups(r))
	}
	same("after the second run")
}
