package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// lookNoon is the time of most files in the tests of a look. It is no whole second.
var lookNoon = time.Date(2026, 12, 1, 12, 0, 0, 123456700, time.UTC)

// lookFound is everything that a look has written down, by path.
type lookFound struct {
	run     run
	folders map[string]folder
	rows    map[string][]entry
	lines   map[string]compare.Line // of the memory
}

func lookRead(t *testing.T, b *begun) (is lookFound) {
	t.Helper()
	is = lookFound{folders: map[string]folder{}, rows: map[string][]entry{}, lines: map[string]compare.Line{}}
	err := b.DB.Read(t.Context(), func(tx *sql.Tx) (err error) {
		if is.run, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", b.run.n)); err != nil {
			return err
		}
		folders, err := list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ? ORDER BY n", b.run.n)
		if err != nil {
			return err
		}
		paths := map[int64]string{}
		for _, f := range folders {
			paths[f.n] = f.path
			if _, isThere := is.folders[f.path]; isThere {
				t.Errorf("the folder %q is there twice", f.path)
			}
			is.folders[f.path] = f
		}
		rows, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE run = ? ORDER BY n", b.run.n)
		for _, e := range rows {
			path := joined(paths[e.folder], e.key)
			is.rows[path] = append(is.rows[path], e)
		}
		if err != nil {
			return err
		}
		memory, err := list(tx, scanOne[string], "SELECT folder FROM memory WHERE job = ?", b.job.n)
		for _, folder := range memory {
			lines, err := readLines(tx, b.job.n, folder, is.run.key())
			if err != nil {
				return err
			}
			for key, line := range lines {
				is.lines[joined(folder, key)] = line
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// row returns the only row of a path.
func (is lookFound) row(t *testing.T, path string) entry {
	t.Helper()
	if len(is.rows[path]) != 1 {
		t.Fatalf("%q has %d rows, want one; there are %q", path, len(is.rows[path]), slices.Sorted(maps.Keys(is.rows)))
	}
	return is.rows[path][0]
}

// lookAgain ends the run of b, and begins another one of its job.
func lookAgain(t *testing.T, b *begun) {
	t.Helper()
	write(t, b.DB, func(tx *sql.Tx) (err error) {
		if _, err = tx.Exec("UPDATE runs SET stage = ? WHERE n = ?", stageEnded, b.run.n); err != nil {
			return err
		}
		if b.job, err = scanJob(tx.QueryRow("SELECT "+jobColumns+" FROM jobs WHERE n = ?", b.job.n)); err == nil {
			b.run, err = insertRun(tx, b.job, wire.ByPerson, time.Now())
		}
		return err
	})
}

func lookAll(t *testing.T, b *begun) lookFound {
	t.Helper()
	if err := b.look(t.Context(), b.run.n); err != nil {
		t.Fatal(err)
	}
	is := lookRead(t, b)
	for path, f := range is.folders {
		if f.state == folderToRead {
			t.Errorf("after the look, nobody has read %q", path)
		}
	}
	return is
}

// lookBoth puts the same thing to both sides.
func lookBoth(b *begun, path string, size int64, at time.Time) {
	b.a.put(path, size, at)
	b.b.put(path, size, at)
}

func lookStates(t *testing.T, is lookFound, want map[string][2]compare.State) {
	t.Helper()
	for path, states := range want {
		if e := is.row(t, path); e.a.State != states[0] || e.b.State != states[1] {
			t.Errorf("%q is %d at A and %d at B, want %d", path, e.a.State, e.b.State, states)
		}
	}
	for path, all := range is.rows {
		if _, isWanted := want[path]; !isWanted {
			t.Errorf("%q has a row: %+v", path, all[0])
		}
	}
}

// What is certainly the same gets its line at once, everything else a row, and the next look finds only what has changed since.
func TestLookWritesWhatDiffers(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	lookBoth(b, "docs/same.txt", 5, lookNoon)
	b.a.put("docs/empty.txt", 0, lookNoon)
	b.b.put("docs/empty.txt", 0, lookNoon.Add(time.Hour))
	b.a.put("docs/later.txt", 5, lookNoon)
	b.b.put("docs/later.txt", 5, lookNoon.Add(time.Second))
	b.a.put("docs/new.txt", 7, lookNoon)
	b.b.put("only/there.txt", 9, lookNoon)
	b.a.put("hash", 5, lookNoon)
	b.b.put("hash", 5, lookNoon.Add(time.Hour))
	for _, v := range []*fakeServer{b.a, b.b} {
		e := v.entries["hash"]
		e.Hash = "md5:11"
		v.entries["hash"] = e
	}
	is := lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"docs/later.txt": {compare.New, compare.New}, "docs/new.txt": {compare.New, compare.None}, "only": {compare.None, compare.New},
		"only/there.txt": {compare.None, compare.New}})
	if got := slices.Sorted(maps.Keys(is.lines)); !slices.Equal(got, []string{"docs", "docs/empty.txt", "docs/same.txt", "hash"}) {
		t.Errorf("the memory has %q", got)
	}
	if line := is.lines["docs/same.txt"]; *line.A.Size != 5 || !line.B.Time.Equal(lookNoon) || line.A.Rough || line.Left || is.lines["docs"].Kind != wire.Folder {
		t.Errorf("the lines are %+v", is.lines)
	}
	e := is.row(t, "docs/new.txt")
	if e.kind != wire.File || e.size != 7 || e.group != "" || e.step != "" || e.to != "" || e.choice != "" || len(e.choices) != 0 || e.state != entryOpen || e.trace != compare.Trace(printOf(e.a.Entry)) ||
		string(e.a.Entry.Path) != "docs/new.txt" {
		t.Errorf("the row is %+v", e)
	}
	look := is.run.numbers.Look
	if look.Folders != 3 || look.FoldersKnown != 3 || look.FilesA != 5 || look.FilesB != 5 || look.Equal != 3 || !look.NewestB.Equal(lookNoon.Add(time.Hour)) || is.folders["docs"].filesA != 4 {
		t.Errorf("the numbers are %+v", look)
	}
	if is.run.aIs == nil || is.run.numbers.FactsB == nil || !is.run.numbers.FactsB.Proves {
		t.Errorf("the run is %+v", is.run)
	}

	lookAgain(t, b)
	if b.job.aIs == nil || b.job.bIs == nil {
		t.Error("the job has lines, and does not know its sides")
	}
	b.a.put("docs/same.txt", 6, lookNoon)
	b.b.drop("hash")
	b.a.drop("docs/empty.txt")
	b.b.drop("docs/empty.txt")
	is = lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"docs/same.txt": {compare.Changed, compare.Known}, "docs/later.txt": {compare.New, compare.New}, "docs/new.txt": {compare.New, compare.None},
		"only": {compare.None, compare.New}, "only/there.txt": {compare.None, compare.New}, "hash": {compare.Known, compare.Gone}, "docs/empty.txt": {compare.Gone, compare.Gone}})
	if _, isKnown := is.lines["docs/empty.txt"]; !isKnown || is.row(t, "hash").line == nil {
		t.Error("a look has forgotten something")
	}
}

// Each row of "What a list proves" in the design.
func TestLookWhatAListProves(t *testing.T) {
	for _, test := range []struct {
		name  string
		list  func(l *wire.Listing) error
		facts func(f *queue.Facts)
		// want are the states of a known name that the list lacks, of a new one that only B has, and of one that both have
		known, unknown compare.State
		isUnread       bool
		holds          bool
	}{
		{name: "complete", known: compare.Gone, unknown: compare.None},
		{name: "links that lead nowhere", list: func(l *wire.Listing) error { l.Complete, l.Dead = false, []string{"dead"}; return nil }, known: compare.Gone, unknown: compare.None},
		{name: "nobody says that it is complete", list: func(l *wire.Listing) error { l.Complete = false; return nil }, known: compare.Absent, unknown: compare.Absent},
		{name: "the list of a server that proves nothing", list: func(l *wire.Listing) error { l.Complete = true; return nil }, facts: func(f *queue.Facts) { f.Proves = false }, known: compare.Absent, unknown: compare.Absent},
		{name: "more pages", list: func(l *wire.Listing) error { l.Next = new("2"); return nil }, known: compare.Absent, unknown: compare.Absent},
		{name: "lacks something", list: func(l *wire.Listing) error { l.Complete, l.Lost = false, "2 names cannot be read"; return nil }, known: compare.Unsure, unknown: compare.Unsure, holds: true},
		{name: "cannot be read", list: func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteDenied, "you may not") }, isUnread: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := newBegun(t, asked{Mode: wire.ModeMirror})
			for _, name := range []string{"known", "stays", "dead"} {
				lookBoth(b, "in/"+name, 5, lookNoon)
			}
			lookAll(t, b)
			lookAgain(t, b)
			b.a.drop("in/known")
			b.a.drop("in/dead")
			b.b.put("in/unknown", 6, lookNoon)
			b.a.list["in"] = test.list
			if test.facts != nil {
				test.facts(&b.a.facts)
			}
			is := lookAll(t, b)
			if test.isUnread {
				lookStates(t, is, map[string][2]compare.State{"in": {compare.Unsure, compare.Known}})
				f, e := is.folders["in"], is.row(t, "in")
				if f.state != folderUnread || !strings.Contains(f.why, "you may not") || e.a.Why != f.why || e.a.Entry == nil || e.line == nil || !f.looked.HoldsA || !f.looked.StaysB {
					t.Errorf("the folder is %+v with the row %+v", f, e)
				}
				if len(is.lines) != 4 {
					t.Errorf("the memory has %d lines, want 4", len(is.lines))
				}
				return
			}
			want := map[string][2]compare.State{"in/known": {test.known, compare.Known}, "in/unknown": {test.unknown, compare.New}, "in/dead": {test.known, compare.Known}}
			if strings.HasPrefix(test.name, "links") {
				want["in/dead"] = [2]compare.State{compare.Unsure, compare.Known}
			}
			lookStates(t, is, want)
			if f := is.folders["in"]; f.looked.HoldsA != test.holds || f.looked.StaysA != test.holds || f.looked.HoldsB || (f.why != "") != test.holds {
				t.Errorf("the folder is %+v", f)
			}
		})
	}
	// Nobody can compare anything without the root, and an empty plan would be a lie.
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.a.list[""] = func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteDenied, "you may not") }
	if err := b.look(t.Context(), b.run.n); wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.Contains(err.Error(), "all of a: you may not") {
		t.Errorf("got %v", err)
	}
	b = newBegun(t, asked{Mode: wire.ModeMirror})
	b.b.drop("")
	if err := b.look(t.Context(), b.run.n); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("got %v", err)
	}
}

// Below a folder that is only absent at B, everything is only absent there, too.
func TestLookBelowAnAbsentFolder(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.b.facts.Proves = false
	b.a.put("new/deep/file", 5, lookNoon)
	b.b.put("other/file", 5, lookNoon)
	is := lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"new": {compare.New, compare.Absent}, "new/deep": {compare.New, compare.Absent}, "new/deep/file": {compare.New, compare.Absent},
		"other": {compare.None, compare.New}, "other/file": {compare.None, compare.New}})

	// What A only does not show is not read at B, because nothing happens with it.
	b = newBegun(t, asked{Mode: wire.ModeMirror})
	b.a.facts.Proves = false
	b.b.put("other/file", 5, lookNoon)
	is = lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"other": {compare.Absent, compare.New}})
	if len(is.folders) != 1 {
		t.Errorf("%d folders are written down", len(is.folders))
	}
}

// In one direction nobody reads what stays in B anyway. But a folder in the place of a file can go in the mode copy, too, so all of it is read.
func TestLookReadsOnlyWhatItNeeds(t *testing.T) {
	for mode, want := range map[wire.Mode][]string{
		wire.ModeCopy:   {"", "kind", "kind/deep"},
		wire.ModeMirror: {"", "kind", "kind/deep", "only", "only/deep"},
		wire.ModeMerge:  {"", "kind", "kind/deep", "only", "only/deep"},
	} {
		b := newBegun(t, asked{Mode: mode})
		b.a.put("kind", 5, lookNoon)
		b.b.put("kind/deep/file", 5, lookNoon)
		b.b.put("only/deep/file", 5, lookNoon)
		is := lookAll(t, b)
		if got := slices.Sorted(maps.Keys(is.folders)); !slices.Equal(got, want) {
			t.Errorf("%s reads %q, want %q", mode, got, want)
		}
		if e := is.row(t, "only"); e.b.State != compare.New || e.kind != wire.Folder {
			t.Errorf("%s: %+v", mode, e)
		}
	}
}

// What a rule leaves out has no row, but the folder around it has to know it. Its line goes at the end of a run, so it needs a row that says so.
func TestLookLeavesOut(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	for _, path := range []string{"in/a.tmp", "in/stays", "cache/x", "along/.DS_Store", "along/file", "trash/" + names.Trash + "/x", "part/fb-abcdefghijklmnopqrstuvwxyz.partial"} {
		lookBoth(b, path, 5, lookNoon)
	}
	b.run.jobAs.WithSystemFiles = true
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET job_as = ? WHERE n = ?", pack(b.run.jobAs), b.run.n)
		return err
	})
	before := lookAll(t, b)
	if len(before.rows) != 0 || len(before.lines) != 10 { // without what the trash and the unfinished copy have
		t.Fatalf("the first look has %d rows, and the lines %q", len(before.rows), slices.Sorted(maps.Keys(before.lines)))
	}
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE jobs SET options = ? WHERE n = ?", pack(asked{LeaveOut: []string{"*.TMP", "cache/", "/in/gone"}}), b.job.n)
		return err
	})
	lookAgain(t, b)
	b.b.put("other/cache", 5, lookNoon) // a file, so the rule is not about it
	b.a.put("other/cache/", 0, lookNoon)
	is := lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"in/a.tmp": {compare.None, compare.None}, "cache": {compare.None, compare.None}, "along/.DS_Store": {compare.None, compare.None},
		"other/cache": {compare.Unsure, compare.New}})
	for path, want := range map[string]compare.Inside{"": {StaysA: true, StaysB: true, HoldsA: true, HoldsB: true}, "in": {StaysA: true, StaysB: true, HoldsA: true, HoldsB: true},
		"along": {}, "trash": {}, "part": {StaysA: true, StaysB: true, HoldsA: true, HoldsB: true}, "other": {StaysA: true, HoldsA: true}} {
		if got := is.folders[path].looked; got != want {
			t.Errorf("%q has %+v, want %+v", path, got, want)
		}
	}
	e := is.row(t, "in/a.tmp")
	if d := compare.Decide(wire.ModeMirror, false, e.pair(), compare.Unclear, compare.Times{}); e.line == nil || d.Step != compare.StepForget {
		t.Errorf("the line of what is left out gets %+v", d)
	}
	if len(is.lines) != len(before.lines)+1 || // the new folder
		is.folders["in"].filesA != 1 {
		t.Errorf("the look itself forgets something: %q", slices.Sorted(maps.Keys(is.lines)))
	}
}

// A link that leads nowhere is in no list as an entry. If a rule leaves its name out, no row says that it is there, so the folder around it has to know it.
func TestLookLeavesOutADeadLink(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror, LeaveOut: []string{"*.tmp"}})
	b.b.put("only/x", 5, lookNoon)
	b.b.list["only"] = func(l *wire.Listing) error {
		l.Complete, l.Dead = false, []string{"dead.tmp"}
		return nil
	}
	is := lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"only": {compare.None, compare.New}, "only/x": {compare.None, compare.New}})
	if got, want := is.folders["only"].looked, (compare.Inside{StaysB: true, HoldsB: true}); got != want {
		t.Errorf("the folder has %+v, want %+v", got, want)
	}
}

// If nothing can be written at the target any more, one sentence says it, and not each file.
func TestLookTargetThatOnlyShows(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.a.put("x", 5, lookNoon)
	b.b.facts.Writes = false
	if err := b.look(t.Context(), b.run.n); wire.CodeOf(err) != wire.CodeCannotWrite || !strings.Contains(err.Error(), "all of b: ") {
		t.Errorf("got %v", err)
	}
	b.a.facts.Writes, b.b.facts.Writes = false, true
	lookStates(t, lookAll(t, b), map[string][2]compare.State{"x": {compare.New, compare.None}})
}

// Names that count as one, that the other side cannot have, or that no run reads stay alone, each with its reason and its trace.
func TestLookNamesThatStay(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.b.names = queue.Names{IgnoreCase: true, Longest: 10, ShortNames: true}
	b.a.put("Foo", 5, lookNoon)
	b.a.put("foo", 6, lookNoon)
	b.a.put("a long name", 7, lookNoon)
	b.a.put("nul.txt", 8, lookNoon)
	b.a.put("engine/state.db", 9, lookNoon)
	b.a.put("fine", 10, lookNoon)
	b.b.put("also a long name", 7, lookNoon)
	b.a.put("also a long name", 7, lookNoon) // it is there, so it can be there
	b.a.out["engine"] = "it belongs to filebridge itself"
	b.a.entries["fine.bin"] = wire.Entry{Name: "fine.bin", Path: "fine.bin", Kind: wire.Foreign} // in an encrypted folder
	b.b.put("fine.bin", 5, lookNoon)
	is := lookAll(t, b)
	if foreign := is.row(t, "\x00FINE.BIN"); foreign.a.State != compare.Unsure || is.row(t, "FINE.BIN").b.State != compare.New {
		t.Errorf("what somebody else has put there is %+v", foreign)
	}
	want := map[string]string{"A LONG NAME": "more than 10 bytes", "NUL.TXT": "a device", "ENGINE": "belongs to filebridge", "FOO": `"Foo" and "foo" count as one name`}
	for path, why := range want {
		for _, e := range is.rows[path] {
			if e.a.State != compare.Unsure || !strings.Contains(e.a.Why, why) || e.kind == wire.File && e.trace != compare.Trace(printOf(e.a.Entry)) {
				t.Errorf("%q has the row %+v", path, e)
			}
		}
	}
	if len(is.rows) != 7 || len(is.rows["FOO"]) != 2 || string(is.rows["FOO"][0].a.Entry.Path) != "Foo" || string(is.rows["FOO"][1].a.Entry.Path) != "foo" || is.rows["FOO"][1].size != 6 ||
		string(is.rows["FOO"][1].a.Others[0].Path) != "Foo" {
		t.Errorf("the rows are %+v", is.rows)
	}
	if _, isRead := is.folders["ENGINE"]; isRead || !is.run.numbers.FactsB.IgnoreCase {
		t.Error("the folder of the engine is read, or the run does not know that case does not matter")
	}
	if look := is.run.numbers.Look; look.FilesA != 6 || look.Equal != 1 {
		t.Errorf("the numbers are %+v", look)
	}
}

// A line that somebody has left like this has no row, but nothing around it may go.
func TestLookLeftLikeThis(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.b.put("in/only", 5, lookNoon)
	b.a.put("in/", 0, lookNoon)
	b.b.put("folder/x", 5, lookNoon)
	print := compare.Print{Size: new(int64(5)), Time: &compare.Moment{Time: lookNoon}}
	write(t, b.DB, func(tx *sql.Tx) error {
		return errors.Join(
			writeLines(tx, b.job.n, "in", map[string]compare.Line{"only": {Kind: wire.File, NameB: []byte("only"), B: print, Left: true, OnlyB: true}}),
			writeLines(tx, b.job.n, "", map[string]compare.Line{"folder": {Kind: wire.Folder, NameB: []byte("folder"), Left: true, OnlyB: true}}),
			writeLines(tx, b.job.n, "folder", map[string]compare.Line{"x": {Kind: wire.File, NameB: []byte("x"), B: print, Left: true, OnlyB: true}}))
	})
	is := lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"folder": {compare.None, compare.Known}}) // it can have to be made
	if f := is.folders["in"].looked; f != (compare.Inside{StaysB: true, HoldsB: true}) || is.folders["folder"].looked != f || is.run.numbers.Look.Equal != 0 {
		t.Errorf("the folder has %+v", f)
	}
	lookAgain(t, b)
	b.a.put("in/only", 5, lookNoon) // somebody has brought it there himself
	lookBoth(b, "folder/more", 5, lookNoon)
	var hasRead atomic.Bool
	b.files.hook = func(call string) error { // while the look reads, somebody wants to be asked about the other one again
		if call == "disks a:" && hasRead.Load() {
			write(t, b.DB, func(tx *sql.Tx) error { return b.forgetLeft(tx, b.job.n, []string{"folder/x"}) })
		}
		if call == "keeps out b:folder" {
			hasRead.Store(true)
		}
		return nil
	}
	if is = lookAll(t, b); is.lines["in/only"].Left || is.run.numbers.Look.Equal != 2 {
		t.Errorf("the line is %+v", is.lines["in/only"])
	}
	if is.lines["folder/more"].Kind != wire.File || is.lines["folder/x"].Kind != "" {
		t.Errorf("the memory has %q", slices.Sorted(maps.Keys(is.lines)))
	}
}

// On another disk no line counts, and none is written. What the job has known there stays, because the disk can come back.
func TestLookAnotherDisk(t *testing.T) {
	disks := []queue.Disk{{ID: "one"}, {Inside: "Usb", ID: "two"}}
	for _, test := range []struct {
		name   string
		change func(b *begun)
		isAll  bool
	}{
		{"it is not mounted", func(b *begun) { b.a.disks = disks[:1]; b.a.drop("Usb"); b.a.put("Usb/", 0, lookNoon) }, false},
		{"its folder has gone with it", func(b *begun) { b.a.disks = disks[:1]; b.a.drop("Usb") }, false},
		{"another one is there", func(b *begun) { // with a file that the backup has, too
			b.a.disks = []queue.Disk{disks[0], {Inside: "Usb", ID: "three"}}
			b.a.drop("Usb/x")
		}, false},
		{"another user", func(b *begun) { b.b.user = "somebody" }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := newBegun(t, asked{Mode: wire.ModeMirror})
			b.a.disks, b.b.user = disks, "me"
			b.b.facts.IgnoreCase = true // so the key of a path is another text than the path
			for _, path := range []string{"Usb/x", "Usb/deep/y", "here"} {
				lookBoth(b, path, 5, lookNoon)
			}
			if lookAll(t, b); len(lookRead(t, b).lines) != 5 {
				t.Fatal("the first look has not written its lines")
			}
			lookAgain(t, b)
			lookBoth(b, "Usb/more", 5, lookNoon)
			lookBoth(b, "more", 5, lookNoon)
			test.change(b)
			is := lookAll(t, b)
			for path, all := range is.rows {
				if e := all[0]; e.line != nil || e.a.State == compare.Gone || e.b.State == compare.Known {
					t.Errorf("a line counts for %q: %+v", path, e)
				}
			}
			want := 6
			if test.isAll {
				want = 5
			}
			if len(is.lines) != want || is.lines["USB/MORE"].Kind != "" || (is.lines["MORE"].Kind == "") != test.isAll {
				t.Errorf("the memory has %q", slices.Sorted(maps.Keys(is.lines)))
			}
			if got := b.job.aIs.others(is.run.aIs); !test.isAll && !slices.Equal(got, []string{"Usb"}) {
				t.Errorf("the brake would be about %q", got)
			}
			if !test.isAll && (is.run.clocks[""] == nil || is.run.clocks["USB"] == nil && len(is.run.aIs.Disks) > 1) {
				t.Errorf("the clocks are %v", is.run.clocks)
			}
		})
	}
	for _, isLater := range []bool{false, true} { // during the look, or while it does not run
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		b.a.disks = disks
		for i := range 30 {
			lookBoth(b, fmt.Sprintf("Usb/%d/x", i), 5, lookNoon)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		var once sync.Once
		b.files.hook = func(call string) error {
			if call == "list a:Usb/7" {
				once.Do(func() {
					if isLater {
						stop()
					}
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					b.a.disks = disks[:1]
				})
			}
			return nil
		}
		err := b.look(ctx, b.run.n)
		if isLater {
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v", err)
			}
			err = b.look(t.Context(), b.run.n)
		}
		if wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), `"Usb"`) {
			t.Errorf("got %v", err)
		}
		if n := len(lookRead(t, b).rows); n > 0 {
			t.Errorf("%d rows are from another disk", n)
		}
	}
}

// Some disks are only mounted when somebody looks for them, and go again when nobody does. That must not end every look, and no list may be from the empty
// folder below such a disk.
func TestLookDiskThatComesAndGoes(t *testing.T) {
	disks := []queue.Disk{{ID: "one"}, {Inside: "Usb", ID: "two"}}
	for _, isLater := range []bool{false, true} { // at once, or while the look does not run
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		b.a.disks = disks[:1]
		for _, path := range []string{"Usb/x", "Usb/deep/y", "here/x", "last/1/2/3/4/x"} {
			lookBoth(b, path, 5, lookNoon)
		}
		var lists atomic.Int64
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		b.a.list["Usb"] = func(l *wire.Listing) error {
			if lists.Add(1) == 1 { // the mount comes after this list
				l.Entries = nil
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				if b.a.disks = disks; isLater {
					stop()
				}
			}
			return nil
		}
		b.a.list["last/1/2/3/4"] = func(*wire.Listing) error { // once all of the disk is read and written down: on a slow computer, this list comes before that
			for isOpen := true; isOpen; time.Sleep(time.Millisecond) {
				if err := b.DB.Read(t.Context(), func(tx *sql.Tx) (err error) {
					isOpen, err = isThere(tx, "SELECT 1 FROM folders WHERE run = ? AND state = 'to_read' AND "+below("path"), append([]any{b.run.n}, belowArgs("Usb")...)...)
					return err
				}); err != nil {
					return err
				}
			}
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			b.a.disks = disks[:1]
			return nil
		}
		if err := b.look(ctx, b.run.n); isLater != errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		is := lookAll(t, b)
		lookStates(t, is, nil)
		if !slices.Equal(is.run.aIs.Disks, disks) || lists.Load() != 2 || is.run.numbers.Look.Equal != 4 || is.run.clocks["Usb"] == nil {
			t.Errorf("after %d lists, the run knows %+v, and %d files are the same", lists.Load(), is.run.aIs, is.run.numbers.Look.Equal)
		}
	}
}

// In its first run, a job gets to know a disk that comes during the look: nobody could say that it is another one than at the last run. In every later run
// it is one.
func TestLookDiskThatComesInTheFirstRun(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	comes := func(inside, id string) {
		b.a.disks = b.a.disks[:len(b.a.disks):len(b.a.disks)]
		b.a.list[inside] = func(l *wire.Listing) error {
			l.Entries = nil
			b.files.mu.Lock() // other lists are read at the same time
			defer b.files.mu.Unlock()
			delete(b.a.list, inside)
			b.a.disks = append(b.a.disks, queue.Disk{Inside: inside, ID: id})
			return nil
		}
	}
	b.a.disks = []queue.Disk{{ID: "one"}}
	for _, path := range []string{"Usb/x", "Usb/deep/y", "Card/x", "here/x"} {
		lookBoth(b, path, 5, lookNoon)
	}
	comes("Usb", "two")
	is := lookAll(t, b)
	others := func() []string {
		var j job
		write(t, b.DB, func(tx *sql.Tx) (err error) {
			j, err = scanJob(tx.QueryRow("SELECT "+jobColumns+" FROM jobs WHERE n = ?", b.job.n))
			return err
		})
		return j.aIs.others(is.run.aIs)
	}
	if others := others(); len(others) > 0 || is.lines["Usb/x"].Kind == "" || is.lines["Usb/deep/y"].Kind == "" {
		t.Errorf("after the first run, %q are other disks, and the memory has %q", others, slices.Sorted(maps.Keys(is.lines)))
	}
	lookAgain(t, b)
	comes("Card", "three")
	if is = lookAll(t, b); !slices.Equal(others(), []string{"Card"}) {
		t.Errorf("after the second one, %q are other disks", others())
	}
}

// A link that leads back is not read again and again, at whichever side it is, and nothing happens with it.
func TestLookLinkThatLeadsBack(t *testing.T) {
	for _, at := range []string{"a", "b", "ab"} {
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		lookBoth(b, "top/file", 5, lookNoon)
		for side, v := range map[string]*fakeServer{"a": b.a, "b": b.b} {
			if !strings.Contains(at, side) {
				continue
			}
			for path := "top/back"; len(path) < 60; path += "/back" { // as deep as anybody asks
				v.put(path+"/file", 5, lookNoon)
				e := v.entries[path]
				e.MTime = &lookNoon
				v.entries[path] = e
				v.list[path] = func(l *wire.Listing) error { l.FollowsLinks = true; return nil }
			}
		}
		is := lookAll(t, b)
		f, e := is.folders["top/back"], is.row(t, "top/back")
		if f.state != folderUnread || len(is.folders) != 3 || !strings.Contains(f.why, "leads back") {
			t.Errorf("%s: %+v, and %d folders", at, f, len(is.folders))
		}
		if (e.a.State == compare.Unsure) != strings.Contains(at, "a") || (e.b.State == compare.Unsure) != strings.Contains(at, "b") {
			t.Errorf("%s: the row is %+v", at, e)
		}
	}
}

// A side that is in the other one, through a connection that nobody can compare, would delete its own original. Its folder is found by its list, also if
// somebody works in it meanwhile. A copy of it is no such folder. If the target is in the original, each file that seems to be only there is in the original,
// too, so it is not enough to leave the folder alone: the run is stopped.
func TestLookOtherSideInside(t *testing.T) {
	for _, inside := range []string{"a", "b"} {
		for _, isBusy := range []bool{false, true} {
			b := newBegun(t, asked{Mode: wire.ModeMirror})
			inner, outer := b.a, b.b // the folder with the original is in B
			if inside == "b" {
				inner, outer = b.b, b.a
			}
			folderTime := func(v *fakeServer, path string, at time.Time) {
				e := v.entries[path]
				e.MTime = &at
				v.entries[path] = e
			}
			for i, path := range []string{"docs/one", "docs/two", "three"} {
				inner.put(path, int64(i+5), lookNoon.Truncate(time.Second)) // one of the two shows whole seconds
				outer.put("deep/original/"+path, int64(i+5), lookNoon)
				outer.put("deep/copy/"+path, int64(i+5), lookNoon)
			}
			folderTime(inner, "docs", lookNoon)
			folderTime(outer, "deep/original/docs", lookNoon)
			folderTime(outer, "deep/copy/docs", lookNoon.Add(time.Hour))
			outer.put("newer", 5, lookNoon)
			if isBusy {
				b.files.hook = func(call string) error {
					if strings.HasSuffix(call, "list "+map[string]string{"a": "b", "b": "a"}[inside]+":deep") {
						b.files.mu.Lock()
						defer b.files.mu.Unlock()
						inner.put("three", 1000, lookNoon)
						outer.put("deep/original/three", 1000, lookNoon)
					}
					return nil
				}
			}
			if inside == "b" {
				lookStops(t, b, "deep/original")
				continue
			}
			is := lookAll(t, b)
			f, e := is.folders["deep/original"], is.row(t, "deep/original")
			if f.state != folderUnread || !strings.Contains(f.why, "all of "+inside+" itself") || e.b.State != compare.Unsure {
				t.Errorf("%s is inside, %v: %+v", inside, isBusy, f)
			}
			if d := compare.DecideFolder(wire.ModeMirror, e.pair(), f.looked); d.Group != compare.GroupLeft {
				t.Errorf("%s is inside: %+v", inside, d)
			}
			if is.folders["deep/copy"].state != folderRead || is.folders[""].state != folderRead {
				t.Errorf("a copy counts as the other side: %+v", is.folders["deep/copy"])
			}
		}
	}
}

// lookStops wants a look to end because the target is a folder in the original.
func lookStops(t *testing.T, b *begun, folder string) {
	t.Helper()
	err := b.look(t.Context(), b.run.n)
	if want := "all of b seems to be the folder “" + folder + "” in all of a"; wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), want) {
		t.Errorf("the look has ended with %v, want %q", err, want)
	}
}

// Between the list of the root and that of the folder which is the same one, somebody can add, take away or save something, and a log grows with each list.
// Without a look at both of them at one time, a mirror would delete its own original then. An older copy of it, in which somebody works too, is none.
func TestLookOtherSideWhereSomebodyWorks(t *testing.T) {
	for _, inside := range []string{"a", "b"} {
		for name, changes := range map[string]func(v *fakeServer, root string, lists int){
			"a new file":  func(v *fakeServer, root string, _ int) { v.put(root+"new", 1, lookNoon) },
			"a file less": func(v *fakeServer, root string, _ int) { v.drop(root + "three") },
			"a log": func(v *fakeServer, root string, lists int) {
				v.put(root+"log", int64(lists), lookNoon.Add(time.Duration(lists)*time.Minute))
			},
			"a new file, and a log": func(v *fakeServer, root string, lists int) {
				v.put(root+"new", 1, lookNoon)
				v.put(root+"log", int64(lists), lookNoon.Add(time.Duration(lists)*time.Minute))
			},
		} {
			b := newBegun(t, asked{Mode: wire.ModeMirror})
			inner, outer, outerName := b.a, b.b, "b"
			if inside == "b" {
				inner, outer, outerName = b.b, b.a, "a"
			}
			for i, path := range []string{"one", "two", "three", "four", "log"} {
				inner.put(path, int64(i+5), lookNoon)
				outer.put("deep/original/"+path, int64(i+5), lookNoon)
				outer.put("deep/copy/"+path, int64(i+50), lookNoon.Add(-time.Hour))
			}
			outer.put("deep/copy/two", 6, lookNoon) // nobody has changed it since
			lists := 0
			b.files.hook = func(call string) error {
				if strings.HasPrefix(call, "list ") {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					if lists++; lists > 2 || call == "list "+outerName+":deep" { // both roots are read
						changes(inner, "", lists)
						changes(outer, "deep/original/", lists)
						outer.put("deep/copy/log", int64(lists), lookNoon.Add(time.Duration(lists)*time.Second))
					}
				}
				return nil
			}
			if inside == "b" {
				lookStops(t, b, "deep/original")
				continue
			}
			is := lookAll(t, b)
			if f := is.folders["deep/original"]; f.state != folderUnread || !strings.Contains(f.why, "all of "+inside+" itself") {
				t.Errorf("%s is inside, %s: %+v", inside, name, f)
			}
			if f := is.folders["deep/copy"]; f.state != folderRead {
				t.Errorf("%s is inside, %s: an older copy counts as the other side: %+v", inside, name, f)
			}
		}
	}
}

// Where a server shows no times of folders, and the root has nothing else, the names prove nothing. What is in them does.
func TestLookOtherSideWithoutTimes(t *testing.T) {
	for name, test := range map[string]struct {
		change  func(b *begun)
		isOther bool
	}{
		"it is the other side":              {func(*begun) {}, true},
		"other files in folders with names": {func(b *begun) { b.b.put("deep/2026/jan/x", 6, lookNoon) }, false},
		"another folder":                    {func(b *begun) { b.b.put("deep/2025/feb/", 0, lookNoon) }, false},
		"nobody can read it any more": {func(b *begun) {
			b.b.list["deep/2025"] = func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteDenied, "you may not") }
		}, true},
		"no files at all": {func(b *begun) {
			for _, path := range []string{"2025/jan/x", "2026/jan/x"} {
				b.a.drop(path)
				b.b.drop("deep/" + path)
			}
		}, false},
	} {
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		for _, path := range []string{"2025/jan/x", "2026/jan/x"} {
			b.a.put(path, 5, lookNoon)
			b.b.put("deep/"+path, 5, lookNoon)
		}
		test.change(b)
		if f := lookAll(t, b).folders["deep"]; (f.state == folderUnread) != test.isOther {
			t.Errorf("%s: the folder is %+v", name, f)
		}
	}
}

// The target has nothing but a folder with a name that is also in a folder of the original, and shows no times. If the target does not let anybody read it,
// nobody can tell whether the two are one, but nothing in it is deleted either: that is no reason to stop. If the original does not, a mirror could take away
// there what it does not see here. And whatever else says more counts, whichever comes first.
func TestLookTargetInsideThatNobodyCanRead(t *testing.T) {
	denied := func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteDenied, "you may not") }
	for name, test := range map[string]struct {
		change func(b *begun)
		stops  bool
		state  string
		why    string
	}{
		"the target":   {func(b *begun) { b.b.list["2025"] = denied }, false, folderUnread, "it can be all of b itself, by another way, and nobody can tell"},
		"the original": {func(b *begun) { b.a.list["deep/2025"] = denied }, true, "", ""},
		"the target, and it is that": {func(b *begun) {
			b.b.list["2025"] = denied
			b.a.put("deep/2026/x", 6, lookNoon)
			b.b.put("2026/x", 6, lookNoon)
		}, true, "", ""},
		"the target, and it is another": {func(b *begun) {
			b.b.list["2025"] = denied
			b.a.put("deep/2026/x", 6, lookNoon)
			b.b.put("2026/y", 6, lookNoon)
		}, false, folderRead, ""},
	} {
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		b.a.put("deep/2025/x", 5, lookNoon)
		b.b.put("2025/x", 5, lookNoon)
		if test.change(b); test.stops {
			lookStops(t, b, "deep")
			continue
		}
		if f := lookAll(t, b).folders["deep"]; f.state != test.state || !strings.Contains(f.why, test.why) {
			t.Errorf("%s: the folder is %+v", name, f)
		}
	}
}

// A server can hide names that another one shows for the same folder, as Samba does with "veto files". A copy of the root in one of its own folders is another
// folder: somebody has made that to have the old state.
func TestLookOtherSideOfWhichAServerHidesSomething(t *testing.T) {
	for _, inside := range []string{"a", "b"} {
		for _, hides := range []string{"a", "b"} {
			b := newBegun(t, asked{Mode: wire.ModeMirror})
			inner, outer := b.a, b.b
			if inside == "b" {
				inner, outer = b.b, b.a
			}
			for i, path := range []string{"one", "two", "three", "four"} {
				inner.put(path, int64(i+5), lookNoon)
				outer.put("deep/original/"+path, int64(i+5), lookNoon)
				outer.put("deep/copy/"+path, int64(i+5), lookNoon)
			}
			outer.put("deep/copy/new", 1, lookNoon)
			if hides == inside {
				outer.put("deep/original/@eaDir/index", 5, lookNoon)
				outer.put("deep/original/.DS_Store", 5, lookNoon)
			} else {
				inner.put("@eaDir/index", 5, lookNoon)
			}
			if inside == "b" {
				lookStops(t, b, "deep/original")
				continue
			}
			is := lookAll(t, b)
			if f := is.folders["deep/original"]; f.state != folderUnread {
				t.Errorf("%s is inside, %s hides something: %+v", inside, hides, f)
			}
			if f := is.folders["deep/copy"]; f.state != folderRead {
				t.Errorf("a copy with more files counts as the other side: %+v", f)
			}
		}
	}
	// What each computer makes by itself says nothing about two folders without anything else.
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.a.put(".DS_Store", 5, lookNoon)
	b.b.put("deep/.DS_Store", 5, lookNoon)
	if f := lookAll(t, b).folders["deep"]; f.state != folderRead {
		t.Errorf("a folder with nothing but .DS_Store counts as the other side: %+v", f)
	}
}

// Many FTP servers show no times in their lists. If the target is one and has the original in it, only names and sizes can say so, and with too few of them
// nothing does.
func TestLookOtherSideWhereOnlyOneShowsTimes(t *testing.T) {
	for _, inside := range []string{"a", "b"} {
		for files, isOther := range map[int]bool{2: false, 3: true} {
			for _, folder := range []string{"", "docs/"} {
				b := newBegun(t, asked{Mode: wire.ModeMirror})
				b.b.facts.Sees, b.b.facts.KeepsTimes = "size", false
				inner, outer := b.a, b.b
				if inside == "b" {
					inner, outer = b.b, b.a
				}
				for i := range files {
					inner.put(fmt.Sprint(folder, i), int64(i+5), lookNoon)
					outer.put(fmt.Sprint("deep/original/", folder, i), int64(i+5), lookNoon)
					outer.put(fmt.Sprint("deep/other/", folder, i), int64(i+6), lookNoon)
				}
				for path, e := range b.b.entries {
					e.MTime = nil
					b.b.entries[path] = e
				}
				if isOther && inside == "b" {
					lookStops(t, b, "deep/original")
					continue
				}
				is := lookAll(t, b)
				if f := is.folders["deep/original"]; (f.state == folderUnread) != isOther {
					t.Errorf("%s is inside, %d files in %q: %+v", inside, files, folder, f)
				}
				if f := is.folders["deep/other"]; f.state != folderRead {
					t.Errorf("another folder counts as the other side: %+v", f)
				}
			}
		}
	}
}

// lookTree fills both sides with a tree of which some files differ.
func lookTree(b *begun, seed uint64, files int) {
	random := rand.New(rand.NewPCG(seed, 1))
	folders := []string{""}
	for i := range files {
		folder := folders[random.IntN(len(folders))]
		if random.IntN(4) == 0 && strings.Count(folder, "/") < 6 {
			folder += fmt.Sprintf("f%d/", i)
			folders = append(folders, folder)
		}
		path, at := fmt.Sprintf("%s%d.txt", folder, i), lookNoon.Add(time.Duration(random.IntN(1_000_000))*time.Second)
		switch size := int64(random.IntN(1000)); random.IntN(8) {
		case 0:
			b.a.put(path, size, at)
		case 1:
			b.b.put(path, size, at)
		case 2:
			b.a.put(path, size, at)
			b.b.put(path, size, at.Add(time.Hour))
		default:
			lookBoth(b, path, size, at)
		}
	}
}

// lookText is what a look has found, without the numbers of the rows and without the moment at which it was.
func lookText(is lookFound) string {
	var text strings.Builder
	for _, path := range slices.Sorted(maps.Keys(is.folders)) {
		f := is.folders[path]
		fmt.Fprintf(&text, "folder %q %s %q %+v %d %d\n", path, f.state, f.why, f.looked, f.filesA, f.filesB)
	}
	for _, path := range slices.Sorted(maps.Keys(is.rows)) {
		for _, e := range is.rows[path] {
			fmt.Fprintf(&text, "row %q %s %s %s %s %q %d\n", path, e.kind, pack(e.a), pack(e.b), pack(e.line), e.trace, e.size)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(is.lines)) {
		fmt.Fprintf(&text, "line %q %s\n", path, pack(is.lines[path]))
	}
	for _, disk := range slices.Sorted(maps.Keys(is.run.clocks)) { // which times it has as examples depends on the order of the folders
		of := is.run.clocks[disk]
		fmt.Fprintf(&text, "clocks %q %+v %+v %+v\n", disk, of.Between.Times(true), of.A.Times(true), of.B.Times(true))
	}
	fmt.Fprintf(&text, "%s\n", pack(is.run.numbers))
	return text.String()
}

// lookDiffers returns the lines that only one of two texts has.
func lookDiffers(got, want string) string {
	a, b := strings.Split(got, "\n"), strings.Split(want, "\n")
	only := func(these, those []string) string {
		return strings.Join(slices.DeleteFunc(slices.Clone(these), func(line string) bool { return slices.Contains(those, line) }), "\n")
	}
	return "only here:\n" + only(a, b) + "\nmissing here:\n" + only(b, a)
}

// The engine ends at any moment of a look, in good order or not. The next one goes on, and in the end the rows are the same.
func TestLookEndsAnywhere(t *testing.T) {
	whole := newBegun(t, asked{Mode: wire.ModeMirror})
	lookTree(whole, 1, 300)
	want, all := lookText(lookAll(t, whole)), 0
	for seed := range uint64(12) {
		b, random := newBegun(t, asked{Mode: wire.ModeMirror}), rand.New(rand.NewPCG(seed, 2))
		lookTree(b, 1, 300)
		ends, isCrash := 0, seed%2 == 0
		var left atomic.Int64
		var stop context.CancelFunc
		b.files.hook = func(string) error {
			if left.Add(-1) == 0 {
				stop()
			}
			return nil
		}
		for {
			var ctx context.Context
			ctx, stop = context.WithCancel(t.Context())
			left.Store(int64(5 + random.IntN(300))) // what the last second has brought is lost each time
			err := b.look(ctx, b.run.n)
			stop()
			if err == nil {
				break
			}
			if ends++; !errors.Is(err, context.Canceled) || ends > 200 {
				t.Fatalf("got %v after %d ends", err, ends)
			}
			for path, f := range lookRead(t, b).folders {
				if !isCrash && f.state == folderToRead && f.starts != 0 {
					t.Fatalf("after an end in good order, %q counts as begun", path)
				}
			}
			if isCrash { // nobody has written down that it was one in good order
				write(t, b.DB, func(tx *sql.Tx) error {
					_, err := tx.Exec("UPDATE folders SET starts = 1 WHERE n IN (SELECT n FROM folders WHERE run = ? AND state = 'to_read' ORDER BY n LIMIT ?)", b.run.n, random.IntN(5))
					return err
				})
			}
		}
		if got := lookText(lookRead(t, b)); got != want {
			t.Fatalf("after %d ends the look has found something else: %s", ends, lookDiffers(got, want))
		}
		all += ends
	}
	if all < 24 {
		t.Errorf("the looks have ended only %d times", all)
	}
}

// At a slow server, an end costs no more than what the last second has brought.
func TestLookSavesEachSecond(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	for i := range 110 {
		lookBoth(b, fmt.Sprintf("%03d/x", i), 5, lookNoon)
	}
	var saved atomic.Int64
	b.files.hook = func(call string) error {
		if call == "list a:109" {
			var n int64
			err := b.DB.Read(t.Context(), func(tx *sql.Tx) error {
				return tx.QueryRow("SELECT count(*) FROM folders WHERE state = 'read'").Scan(&n)
			})
			saved.Store(n)
			return err
		}
		if strings.HasPrefix(call, "list a:") {
			time.Sleep(50 * time.Millisecond)
		}
		return nil
	}
	if lookAll(t, b); saved.Load() < 20 {
		t.Errorf("after more than a second, %d folders are written down", saved.Load())
	}
}

// A folder in which the engine crashes each time is left alone after the third, and those beside it are read.
func TestLookCrashesInAFolder(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	for i := range 20 {
		lookBoth(b, fmt.Sprintf("%02d/x", i), 5, lookNoon)
	}
	// A crash cannot be tried without the engine, so what it leaves is written down by hand: the folders that count as begun.
	crash := func() {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		var suspects []folder
		b.files.hook = func(call string) error {
			if call == "list a:07" {
				err := b.DB.Read(t.Context(), func(tx *sql.Tx) (err error) {
					suspects, err = list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ? AND state = 'to_read' AND starts > 0", b.run.n)
					return err
				})
				if err != nil {
					t.Error(err)
				}
				stop()
				return errors.New("crash")
			}
			return nil
		}
		if err := b.look(ctx, b.run.n); err == nil {
			t.Fatal("the look has not ended")
		}
		write(t, b.DB, func(tx *sql.Tx) error {
			for _, f := range suspects {
				if _, err := tx.Exec("UPDATE folders SET starts = ? WHERE n = ? AND state = 'to_read'", f.starts, f.n); err != nil {
					return err
				}
			}
			return nil
		})
	}
	for range mostCrashes {
		crash()
	}
	b.files.hook = func(call string) error {
		if strings.HasSuffix(call, ":07") && strings.HasPrefix(call, "list") {
			t.Error("the folder is read again")
		}
		return nil
	}
	is := lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"07": {compare.Unsure, compare.Unsure}})
	if f := is.folders["07"]; f.state != folderUnread || !strings.Contains(f.why, "ended 3 times") || is.run.numbers.Look.Equal != 19 {
		t.Errorf("the folder is %+v, and %d files are the same", f, is.run.numbers.Look.Equal)
	}
}

// lookCount are files that count how many lists are on their way to each server.
type lookCount struct {
	*fakeFiles
	mu        sync.Mutex
	server    func(connection string) (string, int)
	now, most map[string]int
}

func (f *lookCount) Lists(at wire.Location) (string, int) { return f.server(at.Connection) }
func (f *lookCount) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	server, _ := f.server(at.Connection)
	f.mu.Lock()
	f.now[server]++
	f.most[server] = max(f.most[server], f.now[server])
	f.mu.Unlock()
	time.Sleep(time.Millisecond)
	defer func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.now[server]--
	}()
	return f.fakeFiles.List(ctx, at)
}

// As many lists at a time as the server takes, for all runs together, also if two connections lead to it.
func TestLookListsAtATime(t *testing.T) {
	for _, isOne := range []bool{false, true} {
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		lookTree(b, 3, 300)
		files := &lookCount{fakeFiles: b.files, now: map[string]int{}, most: map[string]int{}, server: func(connection string) (string, int) {
			if isOne {
				return "one", 3
			}
			return connection, map[string]int{"a": 4, "b": 1}[connection]
		}}
		b.Service.Files = files
		other := job{name: "Other", a: b.job.a, b: b.job.b, asked: b.job.asked, createdAt: time.Now()}
		var second run
		write(t, b.DB, func(tx *sql.Tx) (err error) {
			if err = insertJob(tx, &other); err == nil {
				second, err = insertRun(tx, other, wire.ByPerson, time.Now())
			}
			return err
		})
		var both sync.WaitGroup
		for _, n := range []int64{b.run.n, second.n} {
			both.Go(func() {
				if err := b.look(t.Context(), n); err != nil {
					t.Error(err)
				}
			})
		}
		both.Wait()
		want := map[string]int{"a": 4, "b": 1}
		if isOne {
			want = map[string]int{"one": 3}
		}
		if !maps.Equal(files.most, want) {
			t.Errorf("there were up to %v lists at a time, want %v", files.most, want)
		}
		if len(b.looking.servers) != 0 {
			t.Errorf("servers are left: %v", b.looking.servers)
		}
	}
	// Whoever waits gives up when the look ends, and its turn goes to the next one.
	l := &looking{}
	done, err := l.turn(t.Context(), "x", 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	given := make(chan error)
	go func() { _, err := l.turn(ctx, "x", 1); given <- err }()
	stop()
	if err := <-given; !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	done()
	if done, err = l.turn(t.Context(), "x", 1); err != nil {
		t.Error(err)
	}
	done()
}

// lookMany are two sides with many files, which nobody keeps in memory: a folder with many names, or many folders.
type lookMany struct {
	*fakeFiles
	folders, names int
	later          func(side string, i int) time.Duration
	during         func(ctx context.Context) // while a folder is listed
	full, tooMany  atomic.Int64              // lists with more names than mostNames, and the folders that were begun beside them
	isLong         atomic.Bool               // the longest list has as many by now
}

const longest = "folder 00003" // of the four that begin at once

func (f *lookMany) List(ctx context.Context, at wire.Location) (l wire.Listing, err error) {
	l.Complete = true
	if f.full.Load() > 0 && at.Path >= "folder 00004" { // four of them have begun before anybody could know it
		f.tooMany.Add(1)
	}
	if at.Path == "" && f.folders > 0 {
		for i := range f.folders {
			name := fmt.Sprintf("folder %05d", i)
			l.Entries = append(l.Entries, wire.Entry{Name: name, Path: name, Kind: wire.Folder, MTime: &lookNoon})
		}
		return l, nil
	}
	said := queue.NewsOf(ctx)
	for i := range f.names {
		name := fmt.Sprintf("a file with a name %06d.jpg", i)
		when := lookNoon.Add(time.Duration(i)*time.Second + f.later(at.Connection, i))
		l.Entries = append(l.Entries, wire.Entry{Name: name, Path: joined(at.Path, name), Kind: wire.File, Size: new(int64(i + 1)), MTime: &when})
		if said != nil && i%1000 == 999 {
			if said(int64(i + 1)); int64(i) >= mostNames && int64(i) < mostNames+1000 && at.Path < "folder 00004" { // its own other side is no other folder
				f.full.Add(1)
				defer f.full.Add(-1)
				if at.Path == longest {
					f.isLong.Store(true)
				}
			}
		}
	}
	if f.during != nil {
		f.during(ctx)
		if at.Path == longest {
			time.Sleep(300 * time.Millisecond)
		}
		for at.Path != longest && !f.isLong.Load() && ctx.Err() == nil { // or the next folder begins before anybody knows
			time.Sleep(time.Millisecond)
		}
	}
	return l, nil
}

// lookPeak returns the most memory that was in use while do was at work, in MiB.
func lookPeak(do func()) int64 {
	stop, done := make(chan struct{}), make(chan uint64)
	runtime.GC()
	go func() {
		most, now := uint64(0), runtime.MemStats{}
		for {
			runtime.ReadMemStats(&now)
			most = max(most, now.HeapAlloc)
			select {
			case <-stop:
				done <- most
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	do()
	close(stop)
	return int64(<-done >> 20)
}

// lookFiles is how many files the tests with many of them have. With FILEBRIDGE_FILES=1000000 they are those of the design, and take a minute without the
// race detector. Usually they are fewer, and only the way of the many names is the same.
func lookFiles(t *testing.T) (files, inOne int) {
	files = 6000
	if text := os.Getenv("FILEBRIDGE_FILES"); text != "" {
		files, _ = strconv.Atoi(text)
	} else {
		lookMostNames(t, 2000)
	}
	return files, min(files, 300_000)
}

func lookMostNames(t *testing.T, most int64) {
	usual := mostNames
	mostNames = most
	t.Cleanup(func() { mostNames = usual })
}

// Many files need no more memory than those of the folders that are read at the moment. The second look finds all lines of the first one, and what the
// run remembers of the others.
func TestLookManyFiles(t *testing.T) {
	files, one := lookFiles(t)
	for _, test := range []struct {
		name           string
		folders, names int
		later          func(side string, i int) time.Duration
		rows           int64
		most           int64 // MiB
	}{
		{"one folder, all the same", 0, one, func(string, int) time.Duration { return 0 }, 0, 100 + int64(one)/500},
		{"one folder, all different", 0, one, func(side string, _ int) time.Duration {
			return time.Duration(len(side+side[:strings.Count(side, "b")])) * time.Hour
		}, int64(one), 100 + int64(one)/500},
		{"many folders", files / 50, 50, func(side string, i int) time.Duration {
			return time.Duration(strings.Count(side, "b")*(i%50/49)) * time.Hour
		}, int64(files / 50), 150},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := newBegun(t, asked{Mode: wire.ModeMirror})
			many := &lookMany{fakeFiles: b.files, folders: test.folders, names: test.names, later: test.later}
			b.Service.Files = many
			var rows, equal int64
			finds := func(what string, want int64, do func() error) {
				t.Helper()
				began := time.Now()
				peak := lookPeak(func() {
					if err := do(); err != nil {
						t.Fatal(err)
					}
				})
				err := b.DB.Read(t.Context(), func(tx *sql.Tx) error {
					r, err := scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", b.run.n))
					if equal = r.numbers.Look.Equal; err != nil {
						return err
					}
					return tx.QueryRow("SELECT count(*) FROM entries WHERE run = ?", b.run.n).Scan(&rows)
				})
				t.Logf("%s, %d files in %d folders: %v, up to %d MiB, %d rows", what, max(1, test.folders)*test.names, test.folders, time.Since(began).Round(time.Millisecond), peak, rows)
				if err != nil || rows != want || equal != int64(max(1, test.folders)*test.names)-rows {
					t.Errorf("%s: %d rows, want %d, and %d files are the same, %v", what, rows, want, equal, err)
				}
				if peak > test.most {
					t.Errorf("%s needs %d MiB, want at most %d", what, peak, test.most)
				}
			}
			finds("the first look", test.rows, func() error { return b.look(t.Context(), b.run.n) })
			write(t, b.DB, func(tx *sql.Tx) error { // "they are the same", and so says the engine about most files of a disk that is rough
				_, err := tx.Exec("UPDATE entries SET step = ? WHERE run = ?", compare.StepRemember, b.run.n)
				return err
			})
			finds("remembering", test.rows, func() error { return b.remember(t.Context(), b.run.n) })
			lookAgain(t, b)
			finds("the second look", 0, func() error { return b.look(t.Context(), b.run.n) })
		})
	}
}

// While a folder has too many names, no other one is begun. And the run says which folder takes longest.
func TestLookManyNamesAtATime(t *testing.T) {
	lookMostNames(t, 2000)
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	many := &lookMany{fakeFiles: b.files, folders: 5, names: 4000, later: func(string, int) time.Duration { return 0 }}
	var now atomic.Pointer[reading]
	many.during = func(context.Context) {
		b.mu.Lock()
		defer b.mu.Unlock()
		at := b.at[b.run.n]
		now.Store(&at)
	}
	b.Service.Files = many
	if err := b.look(t.Context(), b.run.n); err != nil {
		t.Fatal(err)
	}
	if n := many.tooMany.Load(); n > 0 {
		t.Errorf("%d folders were begun although one of the others has too many names", n)
	}
	if at := now.Load(); !strings.HasPrefix(at.folder, "folder ") || at.names < 1000 {
		t.Errorf("the run reads %+v", at)
	}
	if len(b.at) != 0 {
		t.Errorf("after the look it reads %+v", b.at)
	}

	lookAgain(t, b)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var said atomic.Pointer[func(int64)]
	many.during = func(ctx context.Context) { // a server can go on although nobody waits any more
		if news := queue.NewsOf(ctx); said.Load() == nil {
			said.Store(&news)
		}
		stop()
	}
	if err := b.look(ctx, b.run.n); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if (*said.Load())(5000); len(b.at) != 0 {
		t.Errorf("after the end it reads %+v", b.at)
	}
}

// Times that no JSON of a client can have, and a rename from one folder into another one.
func TestLookOddTimes(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	late := time.Date(10001, 1, 1, 0, 0, 0, 0, time.UTC)
	b.a.put("late", 5, late)
	b.a.put("old\xff", 5, lookNoon)
	b.b.put("old\xff", 5, lookNoon)
	is := lookAll(t, b)
	if look := is.run.numbers.Look; !look.NewestA.Equal(lookNoon) || is.row(t, "late").a.Entry.Time.Year() != 10001 {
		t.Errorf("the numbers are %+v", look)
	}
	lookAgain(t, b)
	b.a.drop("old\xff")
	b.a.put("new", 5, lookNoon)
	is = lookAll(t, b)
	if gone, came := is.row(t, "old\xff"), is.row(t, "new"); gone.trace == "" || gone.trace != came.trace || gone.a.State != compare.Gone || gone.b.State != compare.Known {
		t.Errorf("the traces are %q and %q", gone.trace, came.trace)
	}
	if !reflect.DeepEqual(is.run.numbers.Look.NewestA, is.run.numbers.Look.NewestB) {
		t.Errorf("the numbers are %+v", is.run.numbers.Look)
	}
}
