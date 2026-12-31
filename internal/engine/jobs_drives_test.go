package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// mirrors makes a job and one run of it, and returns the run at its end. The plan has to have these groups.
func (d *onTwoDrives) mirrors(t *testing.T, id string, groups map[string]int64) (r wire.Run) {
	t.Helper()
	all := d.Jobs()
	until := func(state wire.RunState) {
		t.Helper()
		for end := time.Now().Add(time.Minute); r.State != state && r.State != wire.RunEnded; time.Sleep(5 * time.Millisecond) {
			var err error
			if r, err = all.Run(t.Context(), r.ID); err != nil || time.Now().After(end) {
				t.Fatalf("the run is not %s: %+v, %v", state, r, err)
			}
		}
	}
	r, err := all.Compare(t.Context(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	until(wire.RunReady)
	got := map[string]int64{}
	for _, g := range r.Groups {
		got[string(g.Group)] = g.Files
	}
	if len(got) != len(groups) {
		t.Errorf("the plan has %v, want %v; %+v", got, groups, r)
	}
	for group, n := range groups {
		if got[group] != n {
			t.Errorf("the plan has %v, want %v", got, groups)
		}
	}
	if r.State == wire.RunEnded {
		return r
	}
	var yes []string
	for _, b := range r.Brakes {
		yes = append(yes, b.Kind)
	}
	if r, err = all.Start(t.Context(), r.ID, wire.StartRun{Seen: r.Seen, Accept: yes}); err != nil {
		t.Fatal(err)
	}
	until(wire.RunEnded)
	if r.Result != wire.ResultDone || r.Steps.Failed != 0 {
		t.Errorf("the run has ended as %+v", r)
	}
	return r
}

// A folder of one drive is compared with one of another. New and changed files get there, and what is gone goes to the trash of that drive.
func TestJobBetweenDrives(t *testing.T) {
	d := newOnTwoDrives(t)
	for name, content := range map[string]string{"original/a.txt": "a", "original/new/Größe.txt": "with an accent", "original/new/deep/b.txt": "b", "original/changed.txt": "the new version"} {
		d.write(t, 1, name, content)
	}
	for name, content := range map[string]string{"backup/a.txt": "a", "backup/changed.txt": "old", "backup/old/c.txt": "c"} {
		d.write(t, 0, name, content)
	}
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for drive, times := range []map[string]time.Time{{"backup/a.txt": at, "backup/changed.txt": at.Add(-time.Hour)}, {"original/a.txt": at, "original/changed.txt": at}} {
		for name, at := range times {
			if err := os.Chtimes(filepath.Join(d.disk[drive], filepath.FromSlash(name)), at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	job, err := d.Jobs().Add(t.Context(), wire.NewJob{Name: "Drives", A: d.here(1, "original"), B: d.here(0, "backup"), Mode: wire.ModeMirror})
	if err != nil {
		t.Fatal(err)
	}
	d.mirrors(t, job.ID, map[string]int64{"new": 2, "changed": 1, "only_there": 1})
	got := map[string]string{}
	root, trashed := filepath.Join(d.disk[0], "backup"), 0
	err = filepath.WalkDir(root, func(full string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		name, content := own(strings.TrimPrefix(full, root)), []byte(nil)
		if content, err = os.ReadFile(full); names.IsTrash(strings.Split(strings.Trim(name, "/"), "/")[0]) || strings.Contains(name, "filebridge-trash") {
			trashed++
		} else {
			got[strings.Trim(name, "/")] = string(content)
		}
		return err
	})
	if err != nil || len(got) != 4 || got["a.txt"] != "a" || got["new/Größe.txt"] != "with an accent" || got["new/deep/b.txt"] != "b" || got["changed.txt"] != "the new version" {
		t.Errorf("the other drive has %q, %v", got, err)
	}
	if trashed != 2 {
		t.Errorf("%d files are in the trash of that drive, want the old version and the deleted file", trashed)
	}
	if r := d.mirrors(t, job.ID, nil); r.Look.Equal != 4 {
		t.Errorf("the next look finds %+v", r.Look)
	}
	d.write(t, 1, "original/new/deep/again.txt", "one more")
	if err := os.Remove(filepath.Join(d.disk[1], "original", "a.txt")); err != nil {
		t.Fatal(err)
	}
	d.mirrors(t, job.ID, map[string]int64{"new": 1, "gone": 1})
}
