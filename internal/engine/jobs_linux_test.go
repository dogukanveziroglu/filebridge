package engine

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What only shows what the system does has files that never end, and names that lead back. A job of the whole computer goes past it.
func TestNoJobOfTheSystem(t *testing.T) {
	d := newDisk(t)
	c := d.compared()
	const system = "only shows what the system does"
	for _, test := range []asSide{
		{at("/proc"), system, system},
		{at("/proc/self"), system, system},
		{at("/sys/class"), system, system},
		{at("/proc/self/root" + d.folder + "/docs"), "", ""}, // which is that folder
		{at("/"), "", "a job cannot change"},
	} {
		test.check(t, c)
	}
	if got := kept(t, c, at("/"), "home", "proc", "sys", "tmp"); !slices.Equal(got, []string{"proc", "sys"}) {
		t.Errorf("of the whole computer are kept out %q", got)
	}
	if got := kept(t, c, at("/proc"), "cpuinfo", "self"); len(got) != 2 {
		t.Errorf("in /proc are kept out %q", got)
	}
}

// In a container, a place of the engine can be at two paths, and nothing at the second one says so.
func TestSidesWithADiskThatIsMountedTwice(t *testing.T) {
	if !withDisks(t) {
		return
	}
	d := newDisk(t)
	apps := filepath.Join(d.folder, "apps")
	state, system := filepath.Join(apps, "state"), filepath.Join(apps, "system")
	if err := errors.Join(os.MkdirAll(state, 0o700), os.Mkdir(system, 0o700), os.MkdirAll(filepath.Join(apps, "other"), 0o700)); err != nil {
		t.Fatal(err)
	}
	for _, m := range [][2]string{{state, d.places[1]}, {"/proc/self", system}} {
		if err := syscall.Mount(m[0], m[1], "", syscall.MS_BIND, ""); err != nil {
			t.Skipf("no disk can be mounted: %v", err)
		}
		t.Cleanup(func() { syscall.Unmount(m[1], syscall.MNT_DETACH) })
	}
	d.files = newOwnFiles(d.passed, d.connections, d.runtime, func() []string { return d.places })
	t.Cleanup(d.files.close)
	c := d.compared()
	for _, test := range []asSide{
		{at(state), "belongs to the engine", "belongs to the engine"},
		{at(apps), "", "a job cannot change"},
		{at(system), "only shows what the system does", "only shows what the system does"},
		{at(filepath.Join(apps, "other")), "", ""},
	} {
		test.check(t, c)
	}
	if got := kept(t, c, wire.Location{Connection: wire.LocalID, Path: inBuiltIn(apps)}, "other", "state", "system"); !slices.Equal(got, []string{"state", "system"}) {
		t.Errorf("kept out: %q", got)
	}
}

// A damaged disk can show a time that no JSON can have, and the metadata of an object can, too. Such a file counts as one without a time: the plan can be
// read, a person says once what is right, and after that its size tells whether it was changed.
func TestJobWithImpossibleTimes(t *testing.T) {
	n := newWorkNAS(t)
	n.had = map[wire.Location]map[string]string{}
	bucket := s3test.Start(t)
	if err := n.store.Add(store.Connection{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: bucket.Options()}); err != nil {
		t.Fatal(err)
	}
	late := func(path string) {
		t.Helper()
		at := unix.Timespec{Sec: 1 << 40}
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, filepath.Join(n.home, path), []unix.Timespec{at, at}, 0); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(filepath.Join(n.home, path)); err != nil || info.ModTime().Unix() != 1<<40 {
			t.Skipf("this disk has no such times: %v, %v", info, err)
		}
	}
	for path, text := range map[string]string{"original/a": "a", "original/b": "b", "original/late": "from the year 36812", "backup/late": "from the year 36812"} {
		n.writes(path, text)
	}
	late("original/late")
	late("backup/late")
	bucket.Put("backup/late", "from the year 36812")
	bucket.Put("backup/a", "a")
	bucket.Change("backup/a", func(v *s3test.Version) { v.Header = http.Header{"X-Amz-Meta-Mtime": {"1099511627776"}} }) // as rclone writes it, and only a question about this one object shows it
	for name, to := range map[string]wire.Location{"here": n.here("backup"), "a bucket": {Connection: "c_s3", Path: "backup"}} {
		job := n.add(name, n.here("original"), to, wire.ModeMirror)
		for round := 0; ; round++ {
			r := n.plans(job)
			page, err := n.jobs.Entries(t.Context(), r.ID, jobs.Filter{})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if _, err := json.Marshal(page); err != nil {
				t.Fatalf("%s: nobody can read the plan: %v", name, err)
			}
			if len(page.Entries) == 0 {
				break
			}
			// Two different times would make one of the two newer. But a time that nobody can have says nothing.
			if first := page.Entries[0]; name == "a bucket" && round == 0 && (first.Path != "a" || first.Group != "unclear") {
				t.Errorf("%s: the plan says of a file with an impossible time: %+v", name, first)
			}
			if round == 2 {
				t.Fatalf("%s: in each round something is to be done: %+v", name, page.Entries)
			}
			if slices.ContainsFunc(r.Groups, func(g wire.GroupCount) bool { return g.Group == "unclear" }) {
				if r, err = n.jobs.Choose(t.Context(), r.ID, wire.Choose{Group: "unclear", Choice: "do"}); err != nil {
					t.Fatal(err)
				}
			}
			if r = n.works(r); r.Result != wire.ResultDone {
				t.Errorf("%s: %+v, %q", name, r, n.tells(r.ID))
			}
		}
		if got, want := n.has(name, to), 3; len(got) != want {
			t.Errorf("%s has %d files, want %d", name, len(got), want)
		}
		n.writes("original/late", "longer than before, and from the year 36812")
		late("original/late")
		n.works(n.plans(job))
		if r := n.plans(job); r.State != wire.RunEnded {
			t.Errorf("%s: after another size: %+v", name, r.Groups)
		}
		n.writes("original/late", "from the year 36812")
		late("original/late")
	}
}
