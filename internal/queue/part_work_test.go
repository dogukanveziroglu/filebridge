package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// runBench is a bench with a run between the folder "a" of one server and the folder "b" of another one.
type runBench struct {
	*bench
	a, b *server
	// before and after are what the run says, or nil if it has nothing against a step. asked has all of its questions.
	before func(ctx context.Context, key int64) error
	after  func(ctx context.Context, key int64, place wire.Location) error
	asked  []string
}

const theRun = "r_1"

func newRunBench(t *testing.T) *runBench {
	t.Helper()
	b := &runBench{bench: newBench(t, here, there, other)}
	b.a, b.b = b.files.servers[there], b.files.servers[other]
	b.a.put("a/", "")
	b.b.put("b/", "")
	b.Use(b)
	return b
}

// Before implements Checks.
func (b *runBench) Before(ctx context.Context, key int64) error {
	b.files.set(func() { b.asked = append(b.asked, fmt.Sprint("before ", key)) })
	if b.before == nil {
		return nil
	}
	return b.before(ctx, key)
}

// After implements Checks.
func (b *runBench) After(ctx context.Context, key int64, place wire.Location) error {
	b.files.set(func() { b.asked = append(b.asked, fmt.Sprintf("after %d %s", key, plainPath(place.Path))) })
	if b.after == nil {
		return nil
	}
	return b.after(ctx, key, place)
}

func (b *runBench) questions() (all []string) {
	b.files.set(func() { all = slices.Clone(b.asked) })
	return all
}

// seen is what a list shows of something.
func (b *runBench) seen(at wire.Location) wire.Entry {
	b.t.Helper()
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	at = b.files.real(at)
	e, isThere := b.files.servers[at.Connection].entry(at.Path)
	if !isThere {
		b.t.Fatalf("there is no %v", at)
	}
	return e
}

// copies is a thing for a copy from a to b, as the plan has it now. A path that ends with / is a folder.
func (b *runBench) copies(key int64, path string) Thing {
	b.t.Helper()
	path, isFolder := strings.CutSuffix(path, "/")
	thing := Thing{Key: key, Kind: wire.File, Source: at(there, "a/"+path), Path: "b/" + path}
	if thing.Seen = b.seen(thing.Source); isFolder {
		thing.Kind = wire.Folder
		return thing
	}
	b.files.set(func() {
		if e, isThere := b.b.entry(thing.Path); isThere {
			thing.Old = &e
		}
	})
	return thing
}

// goes is a thing that is deleted in b, or gets the place to there.
func (b *runBench) goes(key int64, path, to string) Thing {
	b.t.Helper()
	thing := Thing{Key: key, Source: at(other, "b/"+path)}
	thing.Seen = b.seen(thing.Source)
	if thing.Kind = thing.Seen.Kind; to != "" {
		thing.Path = "b/" + to
	}
	return thing
}

func partOf(operation wire.Operation, things ...Thing) Part {
	return Part{Run: theRun, Operation: operation, Target: at(other, "b"), Other: at(there, "a"), Things: things}
}

func (b *runBench) tryAdd(p Part) (id string, err error) {
	err = b.db.Write(context.Background(), func(tx *sql.Tx) (err error) {
		id, err = b.AddPart(tx, p)
		return err
	})
	b.Told(id)
	return id, err
}

func (b *runBench) add(p Part) string {
	b.t.Helper()
	id, err := b.tryAdd(p)
	if err != nil {
		b.t.Fatal(err)
	}
	return id
}

func (b *runBench) tryTake(id string) (results []Result, err error) {
	err = b.db.Write(context.Background(), func(tx *sql.Tx) (err error) {
		results, err = b.TakePart(tx, id)
		return err
	})
	b.Told(id)
	return results, err
}

// take waits for the end of a part and takes its results, by their keys.
func (b *runBench) take(id string) map[int64]Result {
	b.t.Helper()
	b.until(id, "at its end", func(t wire.Transfer) bool {
		return t.State == wire.TransferFinished || t.State == wire.TransferCancelled
	})
	results, err := b.tryTake(id)
	if err != nil {
		b.t.Fatal(err)
	}
	all := map[int64]Result{}
	for _, r := range results {
		all[r.Key] = r
	}
	if len(all) != len(results) {
		b.t.Errorf("a key has two results: %+v", results)
	}
	if _, err := b.Get(context.Background(), id); wire.CodeOf(err) != wire.CodeNotFound {
		b.t.Errorf("the part is still there: %v", err)
	}
	for _, table := range []string{"items", "sources", "uploads"} {
		if n := b.count("SELECT count(*) FROM " + table + " WHERE transfer NOT IN (SELECT n FROM transfers)"); n > 0 {
			b.t.Errorf("%d rows are left in %s", n, table)
		}
	}
	return all
}

// do makes a part and returns its results.
func (b *runBench) do(p Part) map[int64]Result {
	b.t.Helper()
	return b.take(b.add(p))
}

// wantB compares everything in b but the trash folders themselves, with the names of the operations left out.
func (b *runBench) wantB(what string, want map[string]string) {
	b.t.Helper()
	b.wantFiles(what, other, want)
}

func (b *runBench) wantFiles(what, connection string, want map[string]string) {
	b.t.Helper()
	got := map[string]string{}
	b.files.set(func() {
		for path, d := range b.files.servers[connection].files {
			got[plainPath(path)] = d.text
		}
	})
	if !maps.Equal(got, want) {
		b.t.Errorf("%s: %s has\n%v, want\n%v", what, connection, got, want)
	}
}

// outsideTrash returns everything in b but the trash folders and what is not complete yet, in the form of put.
func (b *runBench) outsideTrash() (all map[string]string) {
	b.files.set(func() { all = outsideTrash(b.b) })
	return all
}

func outsideTrash(v *server) map[string]string {
	all := v.tree()
	maps.DeleteFunc(all, func(path, _ string) bool {
		return strings.Contains(path, ".partial") || strings.Contains(path, TrashName)
	})
	return all
}

func (b *runBench) wantOutside(want map[string]string) {
	b.t.Helper()
	if got := b.outsideTrash(); !maps.Equal(got, want) {
		b.t.Errorf("got\n%v, want\n%v", got, want)
	}
}

// wantChanged says that a thing has failed because it was not as in the plan.
func (b *runBench) wantChanged(what string, r Result, text string) {
	b.t.Helper()
	if r.State != wire.ItemFailed || r.Error == nil || r.Error.Code != wire.CodeChanged || !strings.Contains(r.Error.Message, text) {
		b.t.Errorf("%s: got %+v, %+v, want changed and %q", what, r, r.Error, text)
	}
}

// A part of each kind does what the plan says, and its results have all that the memory of the run needs.
func TestPartsOfEachKind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.stampsFiles, b.b.stampsFiles = true, true
		b.a.put("a/docs/new", "new text")
		b.a.put("a/docs/changed", "second version")
		b.b.put("b/docs/changed", "first")
		b.b.put("b/old name", "renamed")
		b.b.put("b/gone", "gone")
		b.b.put("b/folder/sub/x", "x")
		isRead := b.copies(1, "docs/changed")

		copied := b.do(partOf(wire.OperationCopy, b.copies(3, "docs/"), b.copies(2, "docs/new"), isRead))
		trash := b.trash(other)
		if len(copied) != 3 || len(trash) != 1 || copied[1].Trash != trash[0].ID || trash[0].Path != "b/docs/changed" || !trash[0].Replaced {
			t.Fatalf("the results are %+v, and the trash has %+v", copied, trash)
		}
		if r := copied[3]; r.State != wire.ItemDone || r.Source != nil || r.Target != nil || r.Trash != "" {
			t.Errorf("a new folder: %+v", r)
		}
		for key, path := range map[int64]string{1: "docs/changed", 2: "docs/new"} {
			r := copied[key]
			if r.State != wire.ItemDone || r.Source == nil || r.Target == nil {
				t.Fatalf("%s: %+v", path, r)
			}
			for side, at := range map[*wire.Entry]wire.Location{new(r.Source.Entry()): at(there, "a/"+path), new(r.Target.Entry()): at(other, "b/"+path)} {
				if want := b.seen(at); side.Path != at.Path || *side.Size != *want.Size || !side.MTime.Equal(*want.MTime) || side.Stamp != want.Stamp || want.Stamp == "" {
					t.Errorf("%v: the result has %+v, and a list %+v", at, side, want)
				}
			}
			if want := b.files.servers[there].files["a/"+path].text; r.SHA256 != want {
				t.Errorf("%s: the hash is of %q", path, r.SHA256)
			}
		}
		if asked := b.questions(); asked != nil {
			t.Errorf("a copy asks the run: %q", asked)
		}

		// What the database and the clients have of a part. Without a target, nobody takes a deletion for one half of a move.
		b.files.waiting("move")
		id := b.add(partOf(wire.OperationDelete, b.goes(7, "docs/new", "")))
		if n := b.count(`SELECT count(*) FROM transfers JOIN sources ON sources.transfer = transfers.n JOIN items ON items.transfer = transfers.n WHERE origin = 'run:r_1' AND on_conflict = 'exactly' AND list = '[]'
			AND target_connection = '' AND other ->> '$.connection' = ? AND other ->> '$.path' = 'a' AND items.entry = 7 AND items.place = 0 AND items.parent = 0`, there); n != 1 {
			t.Errorf("%d rows are as they have to be", n)
		}
		if tr := b.get(id); tr.Origin != wire.RunOrigin+theRun || tr.Sources == nil || len(tr.Sources) > 0 || tr.Target != nil {
			t.Errorf("got %+v", tr)
		}
		if r := b.take(id)[7]; r.State != wire.ItemDone {
			t.Errorf("got %+v", r)
		}
		b.files.set(func() { b.files.hook, b.asked = nil, nil })

		moved := b.do(partOf(wire.OperationMove, b.goes(4, "old name", "docs/new name")))
		if r := moved[4]; r.State != wire.ItemDone || r.Error != nil || r.Trash != "" {
			t.Errorf("a rename: %+v", r)
		}
		gone := b.do(partOf(wire.OperationDelete, b.goes(5, "gone", ""), b.goes(6, "folder", "")))
		for key, path := range map[int64]string{5: "b/gone", 6: "b/folder"} {
			if r := gone[key]; r.State != wire.ItemDone || r.Trash != b.entryOf(path).ID {
				t.Errorf("%s: %+v", path, r)
			}
		}
		b.wantB("at the end", map[string]string{
			"b/docs/.filebridge-trash/op/new": "new text", "b/docs/changed": "second version", "b/docs/new name": "renamed", "b/docs/.filebridge-trash/op/changed": "first",
			"b/.filebridge-trash/op/gone": "gone", "b/.filebridge-trash/op/folder/sub/x": "x",
		})
		asked := b.questions()
		slices.Sort(asked)
		if want := []string{"after 6 b/.filebridge-trash/op/folder", "before 4", "before 5", "before 6"}; !slices.Equal(asked, want) {
			t.Errorf("the run was asked %q, want %q", asked, want)
		}
		if n := b.files.count("mark"); n > 0 || len(b.files.temporary()) > 0 {
			t.Errorf("%d markers, and %q are left", n, b.files.temporary())
		}
	})
}

// entryOf is the entry in the trash of something that was at a path.
func (b *runBench) entryOf(path string) wire.TrashEntry {
	b.t.Helper()
	var found []wire.TrashEntry
	for _, e := range b.trash(other) {
		if e.Path == path {
			found = append(found, e)
		}
	}
	return one(b.t, found)
}

// If anything is not as in the plan, that thing fails at once with changed, and everything stays as it is: there is no other try and no other name.
func TestPartIsNotAsPlanned(t *testing.T) {
	type world struct {
		*runBench
		part Part
	}
	copyNew := func(b *runBench) Part {
		b.a.put("a/x", "new")
		return partOf(wire.OperationCopy, b.copies(1, "x"))
	}
	copyOver := func(b *runBench) Part {
		b.b.put("b/x", "old")
		return copyNew(b)
	}
	inFolder := func(b *runBench) Part {
		b.a.put("a/docs/x", "new")
		b.b.put("b/docs/", "")
		return partOf(wire.OperationCopy, b.copies(1, "docs/x"))
	}
	rename := func(b *runBench) Part {
		b.b.put("b/x", "old")
		b.b.put("b/docs/", "")
		return partOf(wire.OperationMove, b.goes(1, "x", "docs/y"))
	}
	remove := func(b *runBench) Part {
		b.b.put("b/x", "old")
		return partOf(wire.OperationDelete, b.goes(1, "x", ""))
	}
	removeFolder := func(b *runBench) Part {
		b.b.put("b/x/deep", "old")
		return partOf(wire.OperationDelete, b.goes(1, "x", ""))
	}
	// inAFile puts a file in the place of a folder. Windows says so of whatever was in that, before it says anything else.
	inAFile := func(b *runBench, v *server, folder string) {
		maps.DeleteFunc(v.files, func(path string, _ *data) bool { return strings.HasPrefix(path, folder+"/") })
		delete(v.folders, folder)
		v.put(folder, "a file by now")
		hook := b.files.hook
		b.files.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "upload ") {
				return wire.Errorf(wire.CodeNotAFolder, "%q is a file", folder)
			}
			if hook != nil {
				return hook(ctx, call)
			}
			return nil
		}
	}
	for _, test := range []struct {
		name string
		plan func(b *runBench) Part
		call string // what happens comes right before this call, or before the part begins
		do   func(b *runBench)
		text string
	}{
		{"the free name is taken", copyNew, "", func(b *runBench) { b.b.put("b/x", "somebody") }, "something else has the name"},
		{"the free name is taken by a folder", copyNew, "", func(b *runBench) { b.b.put("b/x/", "") }, "something else has the name"},
		{"the free name is taken during the copy", copyNew, "commit", func(b *runBench) { b.b.put("b/x", "somebody") }, "something else has the name"},
		{"the old file is another one", copyOver, "", func(b *runBench) { b.b.put("b/x", "somebody") }, "something else has the name"},
		{"the old file is another one with the same size", copyOver, "", func(b *runBench) { b.b.files["b/x"] = &data{text: "OLD", mtime: time.Unix(99, 1)} }, "something else has the name"},
		{"the old file is another one during the copy", copyOver, "replace", func(b *runBench) { b.b.put("b/x", "somebody") }, "something else has the name"},
		{"the old file is gone", copyOver, "", func(b *runBench) { delete(b.b.files, "b/x") }, "cannot be found any more"},
		{"the old file is a folder", copyOver, "", func(b *runBench) { delete(b.b.files, "b/x"); b.b.put("b/x/", "") }, "something else has the name"},
		{"the source is gone", copyNew, "", func(b *runBench) { delete(b.a.files, "a/x") }, "cannot be found any more"},
		{"the source is a folder", copyNew, "", func(b *runBench) { delete(b.a.files, "a/x"); b.a.put("a/x/", "") }, "was changed since"},
		{"the folder of the source is a file", inFolder, "", func(b *runBench) { inAFile(b, b.a, "a/docs") }, "cannot be found any more"},
		{"the folder of the copy is a file", inFolder, "", func(b *runBench) { inAFile(b, b.b, "b/docs") }, `"b/docs" is not there`},
		{"the folder of the copy is gone", inFolder, "", func(b *runBench) { delete(b.b.folders, "b/docs") }, `"b/docs" is not there`},
		{"the new name is taken", rename, "", func(b *runBench) { b.b.put("b/docs/y", "somebody") }, "something else has the name"},
		{"the new name is taken at the last moment", rename, "move", func(b *runBench) { b.b.put("b/docs/y", "somebody") }, "something else has the name"},
		{"what gets a new name is another file", rename, "", func(b *runBench) { b.b.put("b/x", "somebody") }, "was changed since"},
		{"what gets a new name is a link that leads nowhere", rename, "", func(b *runBench) { delete(b.b.files, "b/x"); b.b.others["b/x"] = "link" }, "was changed since"},
		{"what gets a new name is gone", rename, "", func(b *runBench) { delete(b.b.files, "b/x") }, "cannot be found any more"},
		{"what gets a new name is gone at the last moment", rename, "move", func(b *runBench) { delete(b.b.files, "b/x") }, "cannot be found any more"},
		{"the folder of the new name is gone", rename, "", func(b *runBench) { delete(b.b.folders, "b/docs") }, `"b/docs" is not there`},
		{"what is deleted is another file", remove, "", func(b *runBench) { b.b.put("b/x", "somebody") }, "was changed since"},
		{"what is deleted is gone", remove, "", func(b *runBench) { delete(b.b.files, "b/x") }, "cannot be found any more"},
		{"what is deleted is a folder by now", remove, "", func(b *runBench) { delete(b.b.files, "b/x"); b.b.put("b/x/deep", "somebody") }, "was changed since"},
		{"the folder that is deleted is a file by now", removeFolder, "", func(b *runBench) {
			delete(b.b.files, "b/x/deep")
			delete(b.b.folders, "b/x")
			b.b.put("b/x", "somebody")
		}, "was changed since"},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newRunBench(t)
				p := test.plan(b)
				var want map[string]string
				change := func() {
					b.files.set(func() {
						if want == nil {
							test.do(b)
							want = outsideTrash(b.b)
						}
					})
				}
				if test.call == "" {
					change()
				} else {
					b.files.before(test.call, func() error { change(); return nil })
				}
				began := time.Now()
				id := b.add(p)
				b.until(id, "at its end", func(t wire.Transfer) bool { return t.State == wire.TransferFinished })
				if took := time.Since(began); took >= firstPause {
					t.Errorf("there was another try: it took %v", took)
				}
				b.wantChanged(test.name, b.take(id)[1], test.text)
				time.Sleep(time.Hour)
				b.wantOutside(want)
				if left := b.trash(other); len(left) > 0 {
					t.Errorf("the trash has %+v", left)
				}
			})
		})
	}
}

// What somebody saves while the run looks is not in the plan, and to read a whole folder can take the run minutes.
func TestPartLooksLast(t *testing.T) {
	for _, operation := range []wire.Operation{wire.OperationDelete, wire.OperationMove} {
		synctest.Test(t, func(t *testing.T) {
			b := newRunBench(t)
			b.b.put("b/x", "x")
			b.before = func(context.Context, int64) error {
				time.Sleep(time.Minute)
				b.files.set(func() { b.b.put("b/x", "saved meanwhile") })
				return nil
			}
			to := map[wire.Operation]string{wire.OperationMove: "y"}[operation]
			b.wantChanged(string(operation), b.do(partOf(operation, b.goes(1, "x", to)))[1], "was changed since")
			b.wantB("at the end", map[string]string{"b/x": "saved meanwhile"})
		})
	}
}

// The run looks once more right before something goes, and has the last word. Two of its answers are about more than this thing: with path_not_found the
// part waits, and an outage shuts the gate of the server that is away. Neither costs an attempt.
func TestPartAsksTheRun(t *testing.T) {
	plans := map[string]func(b *runBench) Part{
		"delete": func(b *runBench) Part { return partOf(wire.OperationDelete, b.goes(1, "x", "")) },
		"folder": func(b *runBench) Part { return partOf(wire.OperationDelete, b.goes(1, "folder", "")) },
		"move":   func(b *runBench) Part { return partOf(wire.OperationMove, b.goes(1, "x", "y")) },
	}
	for name, plan := range plans {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newRunBench(t)
				b.b.put("b/x", "x")
				b.b.put("b/folder/z", "z")
				before := b.outsideTrash()
				for _, code := range []wire.Code{wire.CodeChanged, wire.CodeInUse} {
					b.asked = nil
					b.before = func(context.Context, int64) error { return wire.Errorf(code, "it is there again") }
					r := b.do(plan(b))[1]
					if r.State != wire.ItemFailed || r.Error.Code != code || r.Error.Message != "it is there again" || r.Trash != "" {
						t.Errorf("got %+v, %+v", r, r.Error)
					}
					if asked := b.questions(); !slices.Equal(asked, []string{"before 1"}) {
						t.Errorf("%s: the run was asked %q", code, asked)
					}
					b.wantOutside(before)
				}

				isAway := true
				b.before = func(context.Context, int64) error {
					if isAway {
						return wire.Errorf(wire.CodePathNotFound, "the folder of the original is not there")
					}
					return nil
				}
				id := b.add(plan(b))
				time.Sleep(time.Hour)
				if tr := b.get(id); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodePathNotFound || tr.Reason.Message != "the folder of the original is not there" {
					t.Errorf("without the other root: %+v, %+v", tr, tr.Reason)
				}
				b.wantOutside(before)
				isAway = false
				b.until(id, "at its end", func(t wire.Transfer) bool { return t.State == wire.TransferFinished })
				if r := b.take(id)[1]; r.State != wire.ItemDone {
					t.Errorf("with the root again: %+v, %+v", r, r.Error)
				}
			})
		})
	}
}

// As soon as the root is there again, all goes on side by side, and the part does not say any more that it waits.
func TestPartGoesOnWithItsRoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		var things []Thing
		for i := range 40 {
			b.b.put(fmt.Sprint("b/", i), "x")
			things = append(things, b.goes(int64(i+1), fmt.Sprint(i), ""))
		}
		isAway := true
		b.before = func(context.Context, int64) (err error) {
			time.Sleep(time.Second)
			b.files.set(func() {
				if isAway {
					err = wire.Errorf(wire.CodePathNotFound, "the folder of the original is not there")
				}
			})
			return err
		}
		id := b.add(partOf(wire.OperationDelete, things...))
		time.Sleep(time.Hour)
		b.files.set(func() { isAway, b.asked = false, nil })
		b.until(id, "at work", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		began := time.Now()
		time.Sleep(time.Second)
		if tr := b.get(id); tr.State != wire.TransferActive {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		b.finish(id)
		if took := time.Since(began); took > 10*time.Second || len(b.questions()) != 40 {
			t.Errorf("it took %v, and the run was asked %d times", took, len(b.questions()))
		}
		b.take(id)
	})
}

// If the server of the other side is away, its gate shuts, and that of the server where something was to go stays open.
func TestPartWithoutItsOtherServer(t *testing.T) {
	for _, isNamed := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newRunBench(t)
			b.b.put("b/x", "x")
			b.b.put("beside", "beside")
			b.before = func(ctx context.Context, _ int64) error { // as the run does it
				_, err := b.files.Detail(ctx, at(there, "a/x"))
				if wire.CodeOf(err) == wire.CodePathNotFound {
					return nil
				}
				if isNamed && err != nil {
					err = &ConnectionError{there, err}
				}
				return err
			}
			b.files.set(func() { b.a.down = wire.Errorf(wire.CodeRemoteUnreachable, "no route") })
			id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", "")))
			time.Sleep(time.Minute)
			tr := b.get(id)
			if tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteUnreachable || tr.Reason.Details == nil || tr.Reason.Details.Connection != there {
				t.Errorf("got %+v, %+v", tr, tr.Reason)
			}
			b.finish(b.remove(at(other, "beside")).ID) // the other server is not to blame
			b.files.set(func() { b.a.down = nil })
			b.finish(id)
			if it := one(t, b.items(id, "")); it.Attempts != 0 {
				t.Errorf("it has cost %d attempts", it.Attempts)
			}
			if r := b.take(id)[1]; r.State != wire.ItemDone {
				t.Errorf("got %+v", r)
			}
		})
	}
}

// To read all of a large folder can take the run an hour. If its step is the one that tries the gate of the other side after an outage, that opens as soon
// as the server is there, and not when the run is through.
func TestPartOpensTheGateOfItsOtherSide(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		t.Run(when, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, isReading := newRunBench(t), make(chan bool, 1)
				b.b.put("b/folder/z", "z")
				b.a.put("a/x", "x")
				looks := func(ctx context.Context) error {
					if _, err := b.files.Folder(ctx, at(there, "a")); err != nil {
						return err
					}
					isReading <- true
					time.Sleep(time.Hour)
					return ctx.Err()
				}
				if when == "before" {
					b.a.down = errDown
					b.before = func(ctx context.Context, _ int64) error { return looks(ctx) }
				} else {
					b.after = func(ctx context.Context, _ int64, _ wire.Location) error { return looks(ctx) }
					b.files.before("after move", func() error {
						b.files.set(func() { b.a.down = errDown })
						return nil
					})
				}
				id := b.add(partOf(wire.OperationDelete, b.goes(1, "folder", "")))
				time.Sleep(10 * time.Minute)
				b.files.set(func() { b.files.hook, b.a.down = nil, nil })
				<-isReading
				began := time.Now()
				b.finish(b.create("", at(other, "b"), at(there, "a/x")).ID)
				if waited := time.Since(began); waited > time.Minute {
					t.Errorf("somebody has waited %v for a server that was there", waited)
				}
				if r := b.take(id)[1]; r.State != wire.ItemDone {
					t.Errorf("got %+v, %+v", r, r.Error)
				}
			})
		})
	}
}

// What the run finds in a folder that is in the trash by then makes the entry unproven: an erase of everything leaves it.
func TestPartFindsSomethingInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.b.put("b/folder/z", "z")
		b.b.put("b/other/z", "z")
		b.after = func(_ context.Context, key int64, place wire.Location) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			if b.b.files[place.Path+"/late"] != nil {
				return wire.Errorf(wire.CodeChanged, "%q was new in it", place.Path+"/late")
			}
			return nil
		}
		b.files.before("move c_2:b/folder", func() error {
			b.files.set(func() { b.b.put("b/folder/late", "late") })
			return nil
		})
		results := b.do(partOf(wire.OperationDelete, b.goes(1, "folder", ""), b.goes(2, "other", "")))
		found, fine := b.entryOf("b/folder"), b.entryOf("b/other")
		b.wantChanged("the folder with something new", results[1], "was new in it")
		if results[1].Trash != found.ID || !found.Unproven || found.Problem == nil || found.Problem.Code != wire.CodeChanged || found.Mark == "" {
			t.Errorf("got %+v, and the entry is %+v, %+v", results[1], found, found.Problem)
		}
		if results[2].State != wire.ItemDone || fine.Unproven || fine.Problem != nil {
			t.Errorf("the other folder: %+v, %+v", results[2], fine)
		}
		b.finish(b.empty().ID)
		if left := b.trash(other); len(left) != 1 || left[0].ID != found.ID || !left[0].Unproven {
			t.Fatalf("an erase of everything has left %+v", left)
		}
		// Somebody has tried in vain to put it back. That does not take the reason away.
		b.files.failing("move c_2:b/.filebridge-trash", 9, &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "nobody may"), Lasting: true})
		restored, err := b.RestoreTrash(t.Context(), []string{found.ID})
		if err != nil {
			t.Fatal(err)
		}
		b.finish(restored.ID)
		if left := b.entryOf("b/folder"); !left.Unproven || left.Problem == nil || !strings.Contains(left.Problem.Message, "was new in it") {
			t.Errorf("after a try to put it back: %+v, %+v", left, left.Problem)
		}
		if b.files.set(func() { b.files.hook = nil }); b.eraseOne(found.ID).State != wire.ItemDone { // somebody has looked, and chooses it
			t.Error("nobody can delete it for good")
		}
	})
}

// A server can do a rename long after it was asked, and what somebody has saved until then goes along. Nobody can prevent that, but the result says it.
func TestPartGoesLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.b.put("b/x", "x")
		b.b.put("b/y", "y")
		b.files.late = func(m Move) time.Duration { return 30 * time.Second }
		id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", ""), b.goes(2, "y", "")))
		time.Sleep(10 * time.Second)
		b.files.set(func() { b.b.put("b/x", "saved meanwhile") })
		results := b.take(id)
		e := b.entryOf("b/x")
		if b.wantChanged("another version", results[1], "somebody has saved it"); results[1].Trash != e.ID || !e.Unproven || *e.Size != int64(len("saved meanwhile")) {
			t.Errorf("got %+v, and the entry is %+v", results[1], e)
		}
		if e = b.entryOf("b/y"); results[2].State != wire.ItemDone || e.Unproven {
			t.Errorf("got %+v, and the entry is %+v", results[2], e)
		}
		b.finish(b.empty().ID)
		b.wantB("after an erase of everything", map[string]string{"b/.filebridge-trash/op/x": "saved meanwhile"})
	})
}

// If nobody can look at what a late rename has taken, nobody can say that it is the file of the plan either.
func TestPartGoesLateAndNobodyCanLook(t *testing.T) {
	for name, why := range map[string]error{
		"the server refuses it":            wire.Errorf(wire.CodeRemoteDenied, "nobody may read this"),
		"nobody understands its answer":    wire.Errorf(wire.CodeRemoteError, "what is that"),
		"the server is away for this only": wire.Errorf(wire.CodeRemoteTimeout, "no answer"),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newRunBench(t)
				b.b.put("b/x", "x")
				b.files.late = func(m Move) time.Duration { return 30 * time.Second }
				id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", "")))
				time.Sleep(10 * time.Second)
				b.files.set(func() { b.b.put("b/x", "saved meanwhile") })
				b.files.failing("look c_2:b/.filebridge-trash", 99, why)
				r, e := b.take(id)[1], b.entryOf("b/x")
				b.wantChanged("what nobody has seen", r, "nobody could look at it there")
				if r.Trash != e.ID || !e.Unproven { // so an erase of everything leaves it
					t.Errorf("got %+v, and the entry is %+v", r, e)
				}
			})
		})
	}
}

// A look into the trash can need its server, too. As long as that is away nobody knows more, and after a cancellation nobody waits for it.
func TestPartLooksIntoTheTrashLater(t *testing.T) {
	for _, end := range []string{"it comes back", "crash", "cancel", "it never can"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newRunBench(t)
				b.b.put("b/folder/z", "z")
				isAway := true
				b.after = func(context.Context, int64, wire.Location) (err error) {
					b.files.set(func() {
						switch {
						case end == "it never can":
							err = wire.Errorf(wire.CodeRemoteDenied, "nobody may read this")
						case isAway:
							err = wire.Errorf(wire.CodeRemoteUnreachable, "no route")
							b.a.down = err
						}
					})
					return err
				}
				id := b.add(partOf(wire.OperationDelete, b.goes(1, "folder", "")))
				time.Sleep(time.Minute)
				comesBack := func() { b.files.set(func() { isAway, b.a.down = false, nil }) }
				if end != "it never can" {
					if tr := b.get(id); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteUnreachable {
						t.Errorf("got %+v, %+v", tr, tr.Reason)
					}
				}
				b.files.set(func() { b.b.put("b/folder/anew", "a program has made the folder again") })
				switch end {
				case "it comes back":
					comesBack()
				case "crash":
					b.crash()
					comesBack()
					b.Use(b)
				case "cancel":
					if _, err := b.Cancel(t.Context(), id); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Minute)
				}
				r, e := b.take(id)[1], b.entryOf("b/folder")
				isProven := end == "it comes back" || end == "crash"
				if isProven != (r.State == wire.ItemDone) || r.Trash != e.ID || e.Unproven == isProven {
					t.Errorf("got %+v, %+v, and the entry is %+v, %+v", r, r.Error, e, e.Problem)
				}
				if !isProven && !strings.Contains(r.Error.Message, "nobody could look at it there") {
					t.Errorf("got %+v", r.Error)
				}
				b.wantB("the new folder is not touched", map[string]string{"b/folder/anew": "a program has made the folder again", "b/.filebridge-trash/op/folder/z": "z"})
			})
		})
	}
}

// A part and what the run writes with it are in one transaction: they are both there or not at all, and it begins as soon as that has ended.
func TestPartAndItsRows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.put("a/x", "x")
		p := partOf(wire.OperationCopy, b.copies(1, "x"))
		errLate := errors.New("the run cannot write its rows")
		var id string
		err := b.db.Write(t.Context(), func(tx *sql.Tx) (err error) {
			if id, err = b.AddPart(tx, p); err != nil {
				t.Fatal(err)
			}
			return errLate
		})
		if b.Told(id); !errors.Is(err, errLate) || b.count("SELECT count(*) FROM transfers") != 0 || b.count("SELECT count(*) FROM items") != 0 {
			t.Errorf("something is left: %v", err)
		}
		began := time.Time{}
		b.files.before("upload", func() error { began = time.Now(); return nil })
		err = b.db.Write(t.Context(), func(tx *sql.Tx) (err error) {
			id, err = b.AddPart(tx, p)
			time.Sleep(time.Hour) // the scheduler looks meanwhile, and finds nothing
			return err
		})
		ended := time.Now()
		if b.Told(id); err != nil {
			t.Fatal(err)
		}
		b.finish(id)
		if !began.Equal(ended) {
			t.Errorf("it begins %v after the transaction", began.Sub(ended))
		}
		// The same with the results.
		err = b.db.Write(t.Context(), func(tx *sql.Tx) error {
			if results, err := b.TakePart(tx, id); err != nil || len(results) != 1 {
				t.Errorf("got %+v, %v", results, err)
			}
			return errLate
		})
		if !errors.Is(err, errLate) {
			t.Fatal(err)
		}
		b.crash()
		if parts, err := b.Parts(t.Context(), theRun); err != nil || len(parts) != 1 || parts[0].ID != id {
			t.Errorf("after a crash: %+v, %v", parts, err)
		}
		if r := b.take(id)[1]; r.State != wire.ItemDone || r.Source == nil {
			t.Errorf("got %+v", r)
		}
		if _, err := b.tryTake(id); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("twice: %v", err)
		}
	})
}

// Only a part can be taken, and only when it has ended.
func TestTakeTooEarly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.b.put("b/x", "x")
		b.b.put("b/y", "y")
		tr := b.finish(b.remove(at(other, "b/y")).ID)
		if _, err := b.tryTake(tr.ID); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("what a person has done: %v", err)
		}
		b.files.waiting("move")
		id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", "")))
		if _, err := b.tryTake(id); wantCode(t, err, wire.CodeInUse).Details.Transfer != id {
			t.Errorf("before its end: %v", err)
		}
		for _, p := range []Part{{Run: theRun, Operation: wire.OperationCopy}, {Operation: wire.OperationDelete, Things: []Thing{{Key: 1}}}, {Run: theRun, Operation: wire.OperationErase, Things: []Thing{{Key: 1}}}} {
			if _, err := b.tryAdd(p); wire.CodeOf(err) != wire.CodeInternal {
				t.Errorf("%+v: %v", p, err)
			}
		}
		if r := b.take(id)[1]; r.State != wire.ItemDone {
			t.Errorf("got %+v", r)
		}
	})
}

// A cancelled part gives its places back, and says what was done. As long as nobody knows how a rename has ended, nobody can take it.
func TestCancelPart(t *testing.T) {
	for _, happens := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newRunBench(t)
			for _, name := range []string{"x", "y", "z"} {
				b.b.put("b/"+name, name)
			}
			isAway, wasAway := false, false
			b.files.hook = func(_ context.Context, call string) error {
				when := "move c_2:b/x"
				if happens {
					when = "after " + when
				}
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				if call == when && !wasAway {
					isAway, wasAway = true, true
				}
				if isAway && !strings.Contains(call, " c_1:") {
					return wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost")
				}
				return nil
			}
			b.before = func(ctx context.Context, key int64) error {
				if key != 1 {
					time.Sleep(time.Hour)
				}
				return ctx.Err()
			}
			id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", ""), b.goes(2, "y", "")))
			time.Sleep(time.Second)
			if _, err := b.Cancel(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if _, err := b.tryTake(id); wire.CodeOf(err) != wire.CodeInUse {
				t.Fatalf("a step has not ended, and got %v", err)
			}
			time.Sleep(2 * time.Hour)
			if _, err := b.tryTake(id); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "not known yet") {
				t.Fatalf("nobody knows about a rename, and got %v", err)
			}
			if _, err := b.Create(t.Context(), toDelete(at(other, "b/x"))); wire.CodeOf(err) != wire.CodeInUse {
				t.Errorf("somebody else gets the file meanwhile: %v", err)
			}
			b.finish(b.remove(at(there, "a")).ID) // its places are free
			b.files.set(func() { isAway = false })
			time.Sleep(time.Hour)
			results := b.take(id)
			want := wire.ItemCancelled
			if happens {
				want = wire.ItemDone
			}
			if results[1].State != want || (results[1].Trash != "") != happens || results[2].State != wire.ItemCancelled || results[2].Error != nil {
				t.Errorf("happened: %v, got %+v", happens, results)
			}
			b.finish(b.remove(at(other, "b/y")).ID)
		})
	}
}

// A server has not answered, and the next look at what it was asked for comes after half a minute. Whoever lets the run go on does not wait for that: by now the
// server can be back.
func TestTryAgainAfterALostAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.b.put("b/x", "x")
		isSilent, looks := true, 0
		b.files.hook = func(_ context.Context, call string) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			if isSilent && call == "after move c_2:b/x" { // it has happened, and nobody hears of it
				looks++
				return wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork)
			}
			if isSilent && looks > 0 && call == "move c_2:b/x" {
				looks++
				return wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork)
			}
			return nil
		}
		id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", "")))
		time.Sleep(time.Second)
		if _, err := b.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Minute)
		seen := func() (n int) {
			b.files.set(func() { n = looks })
			return n
		}
		for before := seen(); seen() == before; {
			time.Sleep(time.Second)
		}
		b.files.set(func() { isSilent = false }) // right after a look
		isOpen := func(what string) {
			t.Helper()
			time.Sleep(time.Second)
			if _, err := b.tryTake(id); wire.CodeOf(err) != wire.CodeInUse {
				t.Fatalf("%s: %v", what, err)
			}
		}
		isOpen("before the next look")
		if err := b.TryAgain(t.Context(), "another run"); err != nil {
			t.Fatal(err)
		}
		isOpen("another run goes on")
		if err := b.TryAgain(t.Context(), partOf(wire.OperationDelete).Run); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if r := b.take(id)[1]; r.State != wire.ItemDone || r.Trash == "" {
			t.Errorf("got %+v", r)
		}
	})
}

// The disk of the target or its server can be gone for good while a file is on its way there. After a cancellation the run waits a while for the rest of that
// file, but not for ever: nobody could compare the two folders again, or delete the job. If the server comes back, the rest goes all the same.
func TestCancelPartWhoseTargetIsLost(t *testing.T) {
	for _, comesBack := range []time.Duration{restStays / 2, 3 * restStays} {
		synctest.Test(t, func(t *testing.T) {
			b := newRunBench(t)
			b.a.put("a/x", "a large file")
			hasBegun, isAway := false, false
			b.files.hook = func(_ context.Context, call string) error {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				isAway = isAway || hasBegun
				hasBegun = hasBegun || strings.HasPrefix(call, "put ")
				if isAway && !strings.Contains(call, " c_1:") {
					return wire.Errorf(wire.CodeRemoteUnreachable, "no route")
				}
				return nil
			}
			id := b.add(partOf(wire.OperationCopy, b.copies(1, "x")))
			time.Sleep(time.Minute)
			if len(b.files.temporary()) != 1 {
				t.Fatalf("the copies are %q", b.files.temporary())
			}
			if _, err := b.Cancel(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			for began := time.Now(); time.Since(began) < min(comesBack, restStays-time.Second); time.Sleep(time.Minute) {
				if _, err := b.tryTake(id); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "unfinished copy") {
					t.Fatalf("after %v: %v", time.Since(began), err)
				}
			}
			if comesBack > restStays {
				time.Sleep(time.Minute)
				if r, err := b.tryTake(id); err != nil || len(r) != 1 || r[0].State != wire.ItemCancelled {
					t.Fatalf("got %+v, %v", r, err)
				}
				time.Sleep(comesBack)
			}
			b.files.set(func() { b.files.hook = nil })
			time.Sleep(time.Hour)
			if left := b.files.temporary(); len(left) > 0 {
				t.Errorf("%q is left", left)
			}
			if comesBack < restStays {
				b.take(id)
			}
			if n := b.count("SELECT count(*) FROM uploads"); n > 0 {
				t.Errorf("the queue still knows of %d uploads", n)
			}
		})
	}
}

// A step of a cancelled part that no row knows can still be at work, too.
func TestTakePartThatMakesAFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.put("a/new/", "")
		b.files.before("after mkdir", func() error { time.Sleep(time.Minute); return nil })
		id := b.add(partOf(wire.OperationCopy, b.copies(1, "new/")))
		time.Sleep(time.Second)
		if _, err := b.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if _, err := b.tryTake(id); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("got %v", err)
		}
		time.Sleep(time.Hour)
		if r := b.take(id)[1]; r.State != wire.ItemCancelled {
			t.Errorf("got %+v", r)
		}
	})
}

// What people, programs and other runs do is in the way of a part, and the part is in their way, but only at its places.
func TestPartInTheWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		for _, name := range []string{"w", "x", "y", "z"} {
			b.a.put("a/"+name, name)
			b.b.put("b/"+name, "old "+name)
		}
		b.a.put("a/new/file", "new")
		b.a.put("a/new/two", "two")
		b.a.put("a/fresh/x", "x")
		b.b.put("b/fresh/", "")
		b.files.waiting("upload")
		b.create("", at(other, "b/fresh"), at(there, "a/new/two"))
		refused := func(what string, err error, id string) {
			t.Helper()
			if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != id {
				t.Errorf("%s: got %v, %+v", what, err, e.Details)
			}
		}
		person := b.create("replace", at(other, "b"), at(there, "a/x"))
		_, err := b.tryAdd(partOf(wire.OperationCopy, b.copies(1, "x")))
		refused("a file that somebody replaces", err, person.ID)
		_, err = b.tryAdd(partOf(wire.OperationDelete, b.goes(1, "x", "")))
		refused("a file that somebody replaces, for a deletion", err, person.ID)

		// Two parts of one run at the same time, also in one folder and with one source.
		first := b.add(partOf(wire.OperationCopy, b.copies(2, "y"), b.copies(3, "new/")))
		second := b.add(partOf(wire.OperationCopy, b.copies(4, "z"), b.copies(5, "new/file"), b.copies(6, "new/")))
		_, err = b.Create(t.Context(), toDelete(at(other, "b/y")))
		refused("somebody deletes what a part replaces", err, first)
		_, err = b.Create(t.Context(), toDelete(at(there, "a/z")))
		refused("somebody deletes what a part reads", err, second)
		_, err = b.Create(t.Context(), toCopy(at(there, "a/copy of y"), at(other, "b/y")))
		refused("somebody copies what a part replaces", err, first)
		ofOther := partOf(wire.OperationCopy, b.copies(7, "y"))
		ofOther.Run = "r_2"
		_, err = b.tryAdd(ofOther)
		refused("another run", err, first)
		err = b.db.Write(t.Context(), func(tx *sql.Tx) error { // only to ask
			if _, err := b.AddPart(tx, partOf(wire.OperationDelete, b.goes(8, "z", ""))); err != nil {
				t.Errorf("another part of the same run: %v", err)
			}
			fresh := partOf(wire.OperationCopy, b.copies(9, "fresh/"), b.copies(10, "fresh/x"))
			if _, err := b.AddPart(tx, fresh); err != nil {
				t.Errorf("a new file in a folder into which somebody copies: %v", err)
			}
			return errStale
		})
		if !errors.Is(err, errStale) {
			t.Error(err)
		}
		// Beside its places everybody can work, and what replaces nothing is in nobody's way.
		b.finish(b.remove(at(other, "b/w"), at(there, "a/w")).ID)
		b.create("", at(other, "b/new"), at(there, "a/new/two"))

		for key, r := range b.take(first) {
			if r.State != wire.ItemDone {
				t.Errorf("%d: %+v, %+v", key, r, r.Error)
			}
		}
		for key, r := range b.take(second) {
			if r.State != wire.ItemDone {
				t.Errorf("%d: %+v, %+v", key, r, r.Error)
			}
		}
		b.finish(person.ID)
		b.finish(b.remove(at(other, "b/y"), at(other, "b/z")).ID) // a part that was taken is in nobody's way any more
	})
}

// What a program has saved in a mounted folder and what is not at the server yet is in the way of a part, and the other way round.
func TestPartAndPrograms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t, other)
		b := &runBench{bench: p.bench, a: p.files.servers[other], b: p.files.servers[there]}
		b.Use(b)
		b.a.put("a/x", "x")
		b.a.put("a/y", "y")
		b.b.put("b/y", "old")
		thing := func(key int64, path string) Thing {
			return Thing{Key: key, Kind: wire.File, Source: at(other, "a/"+path), Seen: b.seen(at(other, "a/"+path)), Path: "b/" + path}
		}
		part := func(things ...Thing) Part {
			return Part{Run: theRun, Operation: wire.OperationCopy, Target: at(there, "b"), Other: at(other, "a"), Things: things}
		}
		p.files.waiting("upload")
		change := p.save("b/x", "of a program", nil)
		_, err := b.tryAdd(part(thing(1, "x")))
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || len(e.Details.Changes) != 1 {
			t.Errorf("got %v, %+v", err, e.Details)
		}
		id := b.add(part(thing(2, "y"))) // beside it
		p.do(func(tx *sql.Tx) error {
			err := p.steps.Busy(tx, at(there, "b/y"), true)
			if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != id {
				t.Errorf("a program that wants to save: %v", err)
			}
			if err := p.steps.Busy(tx, at(there, "b/z"), true); err != nil {
				t.Errorf("a program beside it: %v", err)
			}
			return nil
		})
		b.wantChanged("the name was not free", b.take(id)[2], "something else has the name")
		p.settled()
		p.closes(change)
		if _, err := b.tryAdd(part(thing(1, "x"))); err != nil {
			t.Errorf("after the file was sent: %v", err)
		}
	})
}

// A program gives a file the name of another one, as many of them save, and a run wants to replace or to delete that other one. One of the two comes first,
// and the other one hears of it: the run takes only the file of its plan, and the program's file never goes to the trash of the run.
func TestPartAndARenameOverAFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t, other)
		b := &runBench{bench: p.bench, a: p.files.servers[other], b: p.files.servers[there]}
		b.Use(b)
		b.a.put("a/x", "of the original")
		b.b.put("b/x", "old")
		b.b.put("b/x.new", "of a program")
		b.b.put("b/gone", "gone")
		b.b.put("b/gone.new", "saved again")
		old, gone := b.seen(at(there, "b/x")), b.seen(at(there, "b/gone"))
		copies := Part{Run: theRun, Operation: wire.OperationCopy, Target: at(there, "b"), Other: at(other, "a"),
			Things: []Thing{{Key: 1, Kind: wire.File, Source: at(other, "a/x"), Seen: b.seen(at(other, "a/x")), Path: "b/x", Old: &old}}}
		deletes := Part{Run: theRun, Operation: wire.OperationDelete, Target: at(there, "b"), Other: at(other, "a"),
			Things: []Thing{{Key: 2, Kind: wire.File, Source: at(there, "b/gone"), Seen: gone}}}

		// In the middle of the two renames of the program.
		isBetween := false
		p.files.before("second c_1:b/x", func() error {
			if isBetween {
				return nil
			}
			isBetween = true
			_, err := b.tryAdd(copies)
			wantCode(t, err, wire.CodeInUse)
			return nil
		})
		if err := p.renamesOver("b/x.new", "b/x"); err != nil || !isBetween {
			t.Fatal(err, isBetween)
		}
		if err := p.renamesOver("b/gone.new", "b/gone"); err != nil {
			t.Fatal(err)
		}
		p.settled()

		// Afterwards, neither of the two files is that of the plan any more.
		b.wantChanged("a file with the name of the old one", b.take(b.add(copies))[1], "since the comparison")
		b.wantChanged("a file that was to go", b.take(b.add(deletes))[2], "since the comparison")
		p.wantServer("the files of the program", map[string]string{"b/": "", "b/x": "of a program", "trash: b/x": "old", "b/gone": "saved again", "trash: b/gone": "gone"})

		// The part is at work, and the program comes too late or waits.
		b.b.put("b/x.new", "of a program once more")
		now := b.seen(at(there, "b/x"))
		copies.Things[0].Old = &now
		var err error
		p.files.before("second c_1:b/x", func() error {
			if err == nil {
				err = p.renamesOver("b/x.new", "b/x")
			}
			return nil
		})
		if r := b.take(b.add(copies))[1]; r.State != wire.ItemDone {
			t.Errorf("the part has ended as %+v", r)
		}
		wantCode(t, err, wire.CodeInUse)
		b.wantOutside(map[string]string{"b/": "", "b/x": "of the original", "b/x.new": "of a program once more", "b/gone": "saved again"})
		texts := map[string]bool{}
		p.files.set(func() {
			for _, d := range b.b.files {
				texts[d.text] = true
			}
		})
		if !texts["old"] || !texts["of a program"] || !texts["gone"] {
			t.Errorf("something is not even in the trash: %v", texts)
		}
	})
}
