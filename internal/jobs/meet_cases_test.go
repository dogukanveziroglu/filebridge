package jobs

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// meetCase is a world in which nothing happens by chance.
func meetCase(t *testing.T, runtime *meetServers, mode wire.Mode, server string) *meetWorld {
	t.Helper()
	w := makeMeetWorld(t, runtime, meetCaseNumber(t), new(sync.Map), [2]string{"", server})
	w.mode = mode
	return w
}

func meetCaseNumber(t *testing.T) (n uint64) {
	for _, c := range t.Name() {
		n = n*31 + uint64(c)
	}
	return n
}

// sets puts files to the sides, with a new content for each path. "a:x" is only at A.
func (w *meetWorld) sets(names ...string) {
	for _, name := range names {
		side, path, isOne := strings.Cut(name, ":")
		f := w.newFile()
		if !isOne {
			side, path = "ab", name
		}
		for _, c := range side {
			w.puts(int(c-'a'), path, f)
		}
	}
}

func (w *meetWorld) deletes(side int, path string) {
	if err := os.RemoveAll(filepath.Join(w.sides[side].full, filepath.FromSlash(path))); err != nil {
		w.Fatal(err)
	}
}

func (w *meetWorld) adds() {
	w.Helper()
	j, err := w.service.Add(w.Context(), wire.NewJob{Name: "Backup", A: w.sides[0].at, B: w.sides[1].at, Mode: w.mode})
	if err != nil {
		w.Fatal(err)
	}
	w.job = j.ID
}

// looks compares the two sides and returns the plan, or the end of the run.
func (w *meetWorld) looks(unseen bool) wire.Run {
	w.Helper()
	if w.job == "" {
		w.adds()
	}
	w.datesFolders()
	r, err := w.service.Compare(w.Context(), w.job, unseen)
	if err != nil {
		w.Fatal(err)
	}
	return w.until(r.ID, map[bool]func(wire.Run) bool{true: meetHasEnded, false: meetIsReady}[unseen])
}

func (w *meetWorld) begins(r wire.Run, c wire.StartRun) wire.Run {
	w.Helper()
	if meetHasEnded(r) { // both sides are the same
		return r
	}
	c.Seen = r.Seen
	if _, err := w.service.Start(w.Context(), r.ID, c); err != nil {
		w.Fatal(err)
	}
	return w.until(r.ID, meetHasEnded)
}

// entries returns the rows of a run by their paths, as "group step choice state".
func (w *meetWorld) entries(r wire.Run) map[string]wire.RunEntry {
	w.Helper()
	page, err := w.service.Entries(w.Context(), r.ID, Filter{})
	if err != nil {
		w.Fatal(err)
	}
	all := map[string]wire.RunEntry{}
	for _, e := range page.Entries {
		all[e.Path] = e
	}
	return all
}

func (w *meetWorld) isShown(r wire.Run, want map[string]string) {
	w.Helper()
	all := w.entries(r)
	for path, text := range want {
		e := all[path]
		if got := strings.Join([]string{e.Group, e.Step, e.Choice, e.State}, " "); got != text {
			w.Errorf("%s is %q, want %q", path, got, text)
		}
	}
}

func (w *meetWorld) chose(r wire.Run, choice string, paths ...string) wire.Run {
	w.Helper()
	all, c := w.entries(r), wire.Choose{Choice: choice}
	for _, path := range paths {
		c.IDs = append(c.IDs, all[path].ID)
	}
	r, err := w.service.Choose(w.Context(), r.ID, c)
	if err != nil {
		w.Fatal(err)
	}
	return r
}

// These are what TestMeet has found, each as small as it can be.
func TestMeetCases(t *testing.T) {
	runtime := meetRuntime(t)
	test := func(name string, mode wire.Mode, server string, f func(w *meetWorld)) {
		t.Run(name, func(t *testing.T) { f(meetCase(t, runtime, mode, server)) })
	}

	// In the mode copy, nothing happens with a file and a folder of one name until somebody says so. "Leave it" is for all that is in the folder all the same.
	test("a folder is left beside a file", wire.ModeCopy, "", func(w *meetWorld) {
		w.sets("a:k/one", "a:k/sub/two", "b:k")
		r := w.chose(w.looks(false), "leave", "k")
		w.isShown(r, map[string]string{"k": "kind none leave open", "k/one": "new none leave open", "k/sub/two": "new none leave open"})
		w.isShown(w.chose(r, "do", "k"), map[string]string{"k": "kind copy do open", "k/one": "new copy do open", "k/sub/two": "new copy do open"})
	})

	// With one request for a whole group, what is in a folder is left out with it. So it comes back with the folder.
	test("a group and a folder in it", wire.ModeMirror, "", func(w *meetWorld) {
		w.sets("b:old/one", "b:old/sub/two", "a:x", "a:y")
		r := w.looks(false)
		if _, err := w.service.Choose(w.Context(), r.ID, wire.Choose{Group: "only_there", Choice: "leave"}); err != nil {
			w.Fatal(err)
		}
		r = w.chose(r, "do", "old")
		w.isShown(r, map[string]string{"old": "only_there delete do open", "old/one": "only_there delete do open", "old/sub/two": "only_there delete do open"})
		if r.Steps.Total != 3 {
			w.Errorf("the plan has %+v", r.Steps)
		}
	})

	// A brake that holds deletions holds the file that is in the way of a folder, and then nothing can come into that folder.
	test("a brake holds what a folder needs", wire.ModeMirror, "", func(w *meetWorld) {
		w.sets("k", "stays", "stays too")
		for i := range 8 {
			w.sets(fmt.Sprintf("d/%d", i))
		}
		w.begins(w.looks(false), wire.StartRun{})
		w.deletes(0, "d")
		w.sets("a:k/one", "a:k/sub/two", "a:new")
		r := w.looks(false)
		if len(r.Brakes) != 1 || r.Brakes[0].Kind != wire.BrakeManyDeleted {
			w.Fatalf("the brakes are %+v", r.Brakes)
		}
		r = w.begins(r, wire.StartRun{Hold: []string{wire.BrakeManyDeleted}})
		if r.Steps.Done != 1 || r.Steps.Failed != 0 || r.Result != wire.ResultNeedsYou {
			w.Errorf("the run is %+v", r)
		}
		for _, g := range r.Groups { // the numbers say what the brake has held since somebody has said so
			if want := map[string]int64{"gone": 8, "kind": 1, "new": 2}[g.Group]; g.Undone != want {
				w.Errorf("of the group %s, %d are not done, want %d", g.Group, g.Undone, want)
			}
		}
		w.isShown(r, map[string]string{"new": "new copy do done", "k": "kind copy do left", "k/one": "new copy do left"})
	})

	// A folder that only the store has is not compared, and in the mode copy nobody reads it. The plan says that there is something.
	test("only a store has a folder", wire.ModeCopy, "s3", func(w *meetWorld) {
		w.sets("a:x", "b:extra/one", "b:extra/sub/two", "both/x", "b:both/deep/y")
		w.isShown(w.looks(false), map[string]string{"extra": "only_there none nothing open", "both/deep": "only_there none nothing open", "x": "new copy do open"})
	})

	// Beside a store, empty folders have no step of their own. But they go with a folder that makes room for a file, or that would fail each time.
	test("an empty folder in one that makes room", wire.ModeMirror, "", func(w *meetWorld) {
		w.sides[1].isStore = true
		w.sets("a:k", "b:k/one")
		if err := os.MkdirAll(filepath.Join(w.sides[1].full, "k", "empty", "deep"), 0o700); err != nil {
			w.Fatal(err)
		}
		r := w.looks(false)
		p := w.plan(r.ID)
		for _, path := range []string{"k/one", "k/empty", "k/empty/deep"} {
			if e := p.byKey[w.key(path)][0]; e.whole != p.byKey[w.key("k")][0].n || e.step != "delete" {
				w.Errorf("%s does not go with the folder: %+v", path, e.entry)
			}
		}
	})

	// Between the plan and the copy, a folder has become a file. That is no reason to try it again and again.
	test("a file takes the place of the folder of a source", wire.ModeMirror, "", func(w *meetWorld) {
		w.sets("a:d/one", "a:x")
		r := w.looks(false)
		w.sets("a:d")
		began := time.Now()
		r = w.begins(r, wire.StartRun{})
		if took := time.Since(began); took > 4*time.Second || r.Steps.Failed == 0 {
			w.Errorf("it took %v: %+v", took, r)
		}
		if e := w.entries(r)["d/one"]; e.Error == nil || e.Error.Code != wire.CodeChanged {
			w.Errorf("got %+v", e.Error)
		}
	})

	// Nobody knows what a list lacks, so no row says it. The run says it, and somebody has to look.
	test("a list is not complete", wire.ModeMirror, "", func(w *meetWorld) {
		w.sets("docs/one", "docs/two", "x")
		w.looks(false)
		w.sides[0].lost["docs/two"] = true
		w.sets("a:new")
		r := w.looks(false)
		if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "“docs”") || !strings.Contains(r.Notes[0], "one name cannot be read") {
			w.Errorf("the notes are %q", r.Notes)
		}
		if r = w.begins(r, wire.StartRun{}); r.Result != wire.ResultNeedsYou {
			w.Errorf("the run is %+v", r)
		}
		if j, err := w.service.Job(w.Context(), w.job); err != nil || j.NeedsYou == 0 || j.Needs != needsEntries {
			w.Errorf("the job needs %q, %d, %v", j.Needs, j.NeedsYou, err)
		}
	})

	// The screen shows beside each pattern what it has left out, and what goes with a folder although nobody compares it.
	test("what is left out is counted", wire.ModeMirror, "", func(w *meetWorld) {
		w.sets("x.tmp", "a:d/y.tmp", "b:d/z.tmp", "a:cache/deep/one", "d/x", "b:old/x", "b:old/.DS_Store", "b:old/sub/desktop.ini", "b:old/sub/y", "a:.DS_Store")
		j, err := w.service.Add(w.Context(), wire.NewJob{Name: "Backup", A: w.sides[0].at, B: w.sides[1].at, Mode: w.mode, LeaveOut: []string{"*.tmp", "cache/", "none"}})
		if err != nil {
			w.Fatal(err)
		}
		w.job = j.ID
		r := w.looks(false)
		if want := []wire.LeftOut{{Pattern: "*.tmp", Names: 3}, {Pattern: "cache/", Names: 1}, {Pattern: "none"}}; !slices.Equal(r.Look.LeftOut, want) {
			w.Errorf("the patterns have left out %+v", r.Look.LeftOut)
		}
		if e := w.entries(r)["old"]; e.Files != 2 || e.Along != 2 || e.Step != "delete" {
			w.Errorf("the folder is %+v", e)
		}
		if r = w.begins(r, wire.StartRun{}); r.Result != wire.ResultDone {
			w.Errorf("the run is %+v", r)
		}
	})

	// An original that was empty once is not empty any more. A run without a person does all but the deletions that wait for an answer since then.
	test("the brake for an empty side is held", wire.ModeMirror, "", func(w *meetWorld) {
		for i := range 14 {
			w.sets(fmt.Sprint("f", i))
		}
		w.begins(w.looks(false), wire.StartRun{})
		for i := range 14 {
			w.deletes(0, fmt.Sprint("f", i))
		}
		if r := w.looks(true); r.Result != wire.ResultStopped {
			w.Fatalf("with an empty original, the run is %+v", r)
		}
		for i := range 11 {
			w.sets(fmt.Sprint("a:new", i))
		}
		f, _, _ := w.tree(1)
		for i := range 13 { // most are there again, so only one would go
			w.puts(0, fmt.Sprint("f", i), f[fmt.Sprint("f", i)])
		}
		r := w.looks(true)
		if len(r.Brakes) == 0 || !slices.ContainsFunc(r.Brakes, func(b wire.Brake) bool { return b.Kind == wire.BrakeEmpty && b.Held }) {
			w.Fatalf("the brakes are %+v", r.Brakes)
		}
		if r.Result != wire.ResultNeedsYou || r.Steps.Done != 11 {
			w.Errorf("the run is %+v", r)
		}
		if files, _, _ := w.tree(1); len(files) != 14+11 {
			w.Errorf("the target has %d files", len(files))
		}
	})
}

// A choice for a group settles each of its folders. If SQLite went through the whole plan for each, one with a million rows would hold up the queue for hours.
func TestMeetFoldersByIndex(t *testing.T) {
	db := openDB(t)
	where, args := area{path: "a"}.where(1)
	place, values := inPlaces(1, []string{"a"})
	for statement, args := range map[string][]any{
		"UPDATE entries SET choice = '' WHERE " + where + " AND state = 'open'": args,
		"SELECT count(*) FROM entries WHERE " + place:                           values,
		"SELECT files FROM memory WHERE job = 1 AND " + below("folder"):         belowArgs("a"),
		"SELECT n FROM entries WHERE run = 1 AND " + needsRoom:                  {1, "b"},
	} {
		write(t, db, func(tx *sql.Tx) error {
			plan, err := list(tx, func(row scanner) (step string, err error) {
				var n, above, unused int
				err = row.Scan(&n, &above, &unused, &step)
				return step, err
			}, "EXPLAIN QUERY PLAN "+statement, args...)
			text := strings.Join(plan, "; ")
			if !strings.Contains(text, "path>? AND path<?") && !strings.Contains(text, "folder>? AND folder<?") {
				t.Errorf("for %s\nSQLite does this: %s", statement, text)
			}
			return err
		})
	}
}
