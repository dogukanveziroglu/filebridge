package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The plan and the work are of others, so these tests write by hand what those would have written into the rows.

// memorySet changes the row of a path as settling, a person or the work does.
func memorySet(t *testing.T, b *begun, path string, change func(e *entry)) entry {
	t.Helper()
	e := lookRead(t, b).row(t, path)
	change(&e)
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE entries SET grp = ?, step = ?, side = ?, other = ?, choice = ?, state = ?, result = ? WHERE n = ?", e.group, e.step, e.to, e.other, e.choice, e.state, packNull(e.result), e.n)
		return err
	})
	return e
}

// memoryIs is for a row that got a decision, and perhaps a choice and an end.
func memoryIs(group compare.Group, step compare.Step, choice compare.Choice, state string) func(e *entry) {
	return func(e *entry) { e.group, e.step, e.to, e.choice, e.state = group, step, compare.B, choice, state }
}

func memoryNote(t *testing.T, b *begun) map[string]compare.Line {
	t.Helper()
	if err := b.remember(t.Context(), b.run.n); err != nil {
		t.Fatal(err)
	}
	is := lookRead(t, b)
	for path, all := range is.rows {
		if e := all[0]; e.isNoted == (e.state == entryGiven) {
			t.Errorf("%q is %s, and noted: %v", path, e.state, e.isNoted)
		}
	}
	return is.lines
}

func memoryHas(t *testing.T, lines map[string]compare.Line, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(lines)); !slices.Equal(got, want) {
		t.Errorf("the memory has %q, want %q", got, want)
	}
}

// memoryCopies does what the work does with a new or changed file: the receipt has the times more exactly than any list.
func memoryCopies(b *begun, path string) func(e *entry) {
	return func(e *entry) {
		memoryIs(compare.GroupNew, compare.StepCopy, compare.ChoiceDo, entryDone)(e)
		source := b.a.entries[path]
		b.b.put(path, *source.Size, *source.MTime)
		exact := func(v *fakeServer, stamp string) *compare.Saved {
			s := v.entries[path]
			s.Stamp = stamp
			s.MTime = new(s.MTime.Add(99))
			return compare.Save(s)
		}
		e.result = &queue.Result{State: wire.ItemDone, Source: exact(b.a, ""), Target: exact(b.b, "")}
	}
}

// What was copied is known, also if its receipt has a more exact time than the lists. The memory is the same however often somebody folds it.
func TestRememberCopies(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.a.put("docs/new.txt", 5, lookNoon)
	b.a.put("docs/failed.txt", 5, lookNoon)
	b.a.put("docs/no result.txt", 5, lookNoon)
	b.a.put("given", 5, lookNoon)
	lookAll(t, b)
	memorySet(t, b, "docs", memoryIs(compare.GroupNew, compare.StepCopy, compare.ChoiceDo, entryDone))
	memorySet(t, b, "docs", func(e *entry) { e.result = &queue.Result{State: wire.ItemDone} })
	memorySet(t, b, "docs/new.txt", memoryCopies(b, "docs/new.txt"))
	memorySet(t, b, "docs/failed.txt", memoryIs(compare.GroupNew, compare.StepCopy, compare.ChoiceDo, entryFailed))
	memorySet(t, b, "docs/no result.txt", memoryCopies(b, "docs/no result.txt"))
	memorySet(t, b, "docs/no result.txt", func(e *entry) { e.result.Target = nil }) // nobody has looked at it there
	memorySet(t, b, "given", memoryIs(compare.GroupNew, compare.StepCopy, compare.ChoiceDo, entryGiven))
	lines := memoryNote(t, b)
	memoryHas(t, lines, "docs", "docs/new.txt")
	if line := lines["docs/new.txt"]; !line.A.Rough || !line.B.Rough || lines["docs"].Kind != wire.Folder {
		t.Errorf("the lines are %+v", lines)
	}
	write(t, b.DB, func(tx *sql.Tx) error { // as if the engine had ended before that was on the disk
		_, err := tx.Exec("UPDATE entries SET noted = 0 WHERE run = ?", b.run.n)
		return err
	})
	if again := memoryNote(t, b); pack(again) != pack(lines) {
		t.Errorf("the second time, the memory is\n%s, want\n%s", pack(again), pack(lines))
	}
	lookAgain(t, b)
	if b.job.aIs == nil {
		t.Error("the job does not know its sides")
	}
	is := lookAll(t, b)
	lookStates(t, is, map[string][2]compare.State{"docs/failed.txt": {compare.New, compare.None}, "given": {compare.New, compare.None}})
	if is.run.numbers.Look.Equal != 2 { // the one without a result, too: its time is the same
		t.Errorf("%d files are the same", is.run.numbers.Look.Equal)
	}
}

// A file with a new name has its line there, without the stamp that the rename can have changed. The next look finds that.
func TestRememberRenames(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	lookBoth(b, "old/Name.txt", 5, lookNoon)
	lookBoth(b, "new/", 0, lookNoon)
	stamp := func(v *fakeServer, path, stamp string) {
		e := v.entries[path]
		e.Stamp = stamp
		v.entries[path] = e
	}
	stamp(b.a, "old/Name.txt", "a1")
	stamp(b.b, "old/Name.txt", "b1")
	lookAll(t, b)
	lookAgain(t, b)
	b.a.drop("old/Name.txt")
	b.a.put("new/Name.txt", 5, lookNoon)
	stamp(b.a, "new/Name.txt", "a1")
	is := lookAll(t, b)
	old, came := is.row(t, "old/Name.txt"), is.row(t, "new/Name.txt")
	if old.trace == "" || old.trace != came.trace || !strings.Contains(old.trace, "a1") {
		t.Fatalf("the traces are %q and %q", old.trace, came.trace)
	}
	memorySet(t, b, "old/Name.txt", memoryIs("", compare.StepNone, "", entryOpen))
	memorySet(t, b, "new/Name.txt", func(e *entry) {
		memoryIs(compare.GroupMoved, compare.StepMove, compare.ChoiceDo, entryDone)(e)
		e.other, e.result = old.n, &queue.Result{State: wire.ItemDone}
	})
	b.b.drop("old/Name.txt")
	b.b.put("new/Name.txt", 5, lookNoon)
	stamp(b.b, "new/Name.txt", "b2")
	lines := memoryNote(t, b)
	memoryHas(t, lines, "old", "new", "new/Name.txt")
	if line := lines["new/Name.txt"]; line.A.Stamp != "a1" || line.B.Stamp != "" || line.B.Time == nil || line.B.Rough {
		t.Errorf("the line is %+v", line)
	}
	lookAgain(t, b)
	is = lookAll(t, b)
	lookStates(t, is, nil)
	if line := is.lines["new/Name.txt"]; line.B.Stamp != "b2" || is.run.numbers.Look.Equal != 1 {
		t.Errorf("the line is %+v after the next look", line)
	}
}

// What is gone at both sides has no line any more, and nothing below it either, whatever has happened to it.
func TestRememberForgets(t *testing.T) {
	all := []string{"file", "folder/x", "folder/deep/y", "stays/x", "out/x", "out/deep/y"}
	prepare := func(t *testing.T) *begun {
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		for _, path := range all {
			lookBoth(b, path, 5, lookNoon)
		}
		lookAll(t, b)
		return b
	}
	forget := memoryIs("", compare.StepForget, "", entryOpen)
	for name, test := range map[string]struct {
		change func(t *testing.T, b *begun) // after which the next look comes
		settle func(t *testing.T, b *begun)
		want   []string
	}{
		"deleted by the run": {
			func(_ *testing.T, b *begun) { b.a.drop("file"); b.a.drop("folder") },
			func(t *testing.T, b *begun) {
				memorySet(t, b, "file", memoryIs(compare.GroupGone, compare.StepDelete, compare.ChoiceDo, entryDone))
				memorySet(t, b, "folder", memoryIs(compare.GroupGone, compare.StepDelete, compare.ChoiceDo, entryDone))
			}, []string{"stays", "stays/x", "out", "out/x", "out/deep", "out/deep/y"},
		},
		"its deletion has failed, and the other one was held": {
			func(_ *testing.T, b *begun) { b.a.drop("file"); b.a.drop("folder") },
			func(t *testing.T, b *begun) {
				memorySet(t, b, "file", memoryIs(compare.GroupGone, compare.StepDelete, compare.ChoiceDo, entryFailed))
				memorySet(t, b, "folder", memoryIs(compare.GroupGone, compare.StepDelete, compare.ChoiceDo, entryLeft))
			}, []string{"file", "folder", "folder/x", "folder/deep", "folder/deep/y", "stays", "stays/x", "out", "out/x", "out/deep", "out/deep/y"},
		},
		"gone at both": {
			func(_ *testing.T, b *begun) {
				for _, v := range []*fakeServer{b.a, b.b} {
					v.drop("file")
					v.drop("folder")
				}
				b.b.facts.Proves = false // one of them is only absent
			},
			func(t *testing.T, b *begun) { memorySet(t, b, "file", forget); memorySet(t, b, "folder", forget) },
			[]string{"stays", "stays/x", "out", "out/x", "out/deep", "out/deep/y"},
		},
		"gone at both, and the plan was never made": {
			func(_ *testing.T, b *begun) { b.a.drop("folder"); b.b.drop("folder") },
			func(*testing.T, *begun) {},
			[]string{"file", "folder", "stays", "stays/x", "out", "out/x", "out/deep", "out/deep/y"},
		},
		"gone at both without a line of its own": {
			func(t *testing.T, b *begun) {
				b.a.drop("folder")
				b.b.drop("folder")
				write(t, b.DB, func(tx *sql.Tx) error {
					lines, err := readLines(tx, b.job.n, "", compare.Key(false))
					delete(lines, "folder")
					return errors.Join(err, writeLines(tx, b.job.n, "", lines))
				})
			},
			func(*testing.T, *begun) {},
			[]string{"file", "stays", "stays/x", "out", "out/x", "out/deep", "out/deep/y"},
		},
		"a file in its place at both": {
			func(_ *testing.T, b *begun) {
				b.a.drop("folder")
				b.b.drop("folder")
				lookBoth(b, "folder", 5, lookNoon)
			},
			func(t *testing.T, b *begun) {
				memorySet(t, b, "folder", memoryIs("", compare.StepRemember, "", entryOpen))
			},
			[]string{"file", "folder", "stays", "stays/x", "out", "out/x", "out/deep", "out/deep/y"},
		},
		"a file has replaced it": {
			func(_ *testing.T, b *begun) { b.a.drop("folder"); b.a.put("folder", 5, lookNoon) },
			func(t *testing.T, b *begun) { b.b.drop("folder"); memorySet(t, b, "folder", memoryCopies(b, "folder")) },
			[]string{"file", "folder", "stays", "stays/x", "out", "out/x", "out/deep", "out/deep/y"},
		},
		"a rule leaves it out": {
			func(t *testing.T, b *begun) {
				write(t, b.DB, func(tx *sql.Tx) error {
					_, err := tx.Exec("UPDATE jobs SET options = ? WHERE n = ?", pack(asked{LeaveOut: []string{"/out"}}), b.job.n)
					return err
				})
			},
			func(t *testing.T, b *begun) { memorySet(t, b, "out", forget) },
			[]string{"file", "folder", "folder/x", "folder/deep", "folder/deep/y", "stays", "stays/x"},
		},
		"nobody can read what is around it": {
			func(_ *testing.T, b *begun) {
				b.a.list["folder"] = func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteDenied, "you may not") }
				b.a.list["out"] = func(l *wire.Listing) error {
					l.Complete, l.Lost, l.Entries = false, "one name", nil
					return nil
				}
				b.b.list["out"] = b.a.list["out"]
			},
			func(t *testing.T, b *begun) {},
			[]string{"file", "folder", "folder/x", "folder/deep", "folder/deep/y", "stays", "stays/x", "out", "out/x", "out/deep", "out/deep/y"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := prepare(t)
			test.change(t, b)
			lookAgain(t, b)
			lookAll(t, b)
			test.settle(t, b)
			memoryHas(t, memoryNote(t, b), test.want...)
		})
	}
}

// The folders of an object store have no lines of their own, so nothing says that one is gone but that nobody has found it.
func TestRememberFoldersOfAStore(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.b.facts.Folders = false
	lookBoth(b, "folder/deep/x", 5, lookNoon)
	lookBoth(b, "folder/y", 5, lookNoon)
	memoryHas(t, lookAll(t, b).lines, "folder/deep/x", "folder/y")
	lookAgain(t, b)
	b.a.drop("folder/deep")
	b.b.drop("folder/deep")
	lacks := func(l *wire.Listing) error {
		l.Entries, l.Complete, l.Lost = nil, false, "a page is missing"
		return nil
	}
	b.a.list["folder"], b.b.list["folder"] = lacks, lacks // a list that says so is not enough
	lookAll(t, b)
	memoryHas(t, memoryNote(t, b), "folder/deep/x", "folder/y")
	clear(b.a.list)
	clear(b.b.list)
	lookAgain(t, b)
	lookStates(t, lookAll(t, b), nil)
	memoryHas(t, memoryNote(t, b), "folder/y")
	lookAgain(t, b)
	b.a.put("folder/deep/x", 5, lookNoon) // from a backup
	lookStates(t, lookAll(t, b), map[string][2]compare.State{"folder/deep": {compare.Known, compare.None}, "folder/deep/x": {compare.New, compare.None}})
	memorySet(t, b, "folder/deep/x", memoryCopies(b, "folder/deep/x"))
	memorySet(t, b, "folder/deep", func(e *entry) {
		memoryIs(compare.GroupNew, compare.StepCopy, compare.ChoiceDo, entryDone)(e)
		e.result = &queue.Result{State: wire.ItemDone}
	})
	memoryHas(t, memoryNote(t, b), "folder/deep/x", "folder/y")
}

// "Leave it" holds as long as both sides stay so, for a folder with all that is in it. For something new it holds only once.
func TestRememberWhatSomebodyLeaves(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.b.put("only/x", 5, lookNoon)
	b.b.put("only/deep/y", 5, lookNoon)
	b.a.put("new", 5, lookNoon)
	b.a.put("other", 5, lookNoon)
	b.b.put("other", 6, lookNoon)
	b.a.put("kind", 5, lookNoon)
	b.b.put("kind/x", 5, lookNoon)
	b.a.put("same", 5, lookNoon)
	b.b.put("same", 5, lookNoon.Add(time.Hour))
	lookAll(t, b)
	memorySet(t, b, "only", memoryIs(compare.GroupOnlyThere, compare.StepNone, compare.ChoiceLeave, entryLeft))
	for _, path := range []string{"only/x", "only/deep", "only/deep/y", "kind/x"} {
		memorySet(t, b, path, memoryIs(compare.GroupOnlyThere, compare.StepDelete, compare.ChoiceDo, entryOpen))
	}
	memorySet(t, b, "new", memoryIs(compare.GroupNew, compare.StepCopy, compare.ChoiceLeave, entryLeft))
	memorySet(t, b, "other", memoryIs(compare.GroupChanged, compare.StepCopy, compare.ChoiceLeave, entryLeft))
	memorySet(t, b, "kind", memoryIs(compare.GroupKind, compare.StepCopy, compare.ChoiceLeave, entryLeft))
	memorySet(t, b, "same", memoryIs(compare.GroupUnclear, compare.StepNone, compare.ChoiceSame, entryOpen))
	lines := memoryNote(t, b)
	memoryHas(t, lines, "only", "only/x", "only/deep", "only/deep/y", "other", "kind", "kind/x", "same")
	for path, line := range lines {
		if line.Left != (path != "same") || line.OnlyB != (strings.HasPrefix(path, "only") || path == "kind/x") || line.OnlyA {
			t.Errorf("%q has the line %+v", path, line)
		}
	}
	if line := lines["kind"]; line.Kind != wire.File || line.KindB != wire.Folder || line.OnlyB || len(lines["only/x"].NameA) != 0 || string(lines["only/x"].NameB) != "x" {
		t.Errorf("the lines are %+v", lines)
	}

	lookAgain(t, b)
	is := lookAll(t, b)
	times := compare.Times{Kept: true}
	for path, all := range is.rows { // nothing is asked again but the new file
		d := compare.Decide(wire.ModeMirror, false, all[0].pair(), compare.Unclear, times)
		if all[0].kind == wire.Folder {
			d = compare.DecideFolder(wire.ModeMirror, all[0].pair(), is.folders[path].looked)
		}
		if (d.Group != "") != (path == "new") {
			t.Errorf("%q is asked about again: %+v", path, d)
		}
	}
	if !is.folders["only"].looked.HoldsB || !is.folders["only/deep"].looked.HoldsB || !is.folders["kind"].looked.HoldsB {
		t.Errorf("what somebody has left does not hold its folder")
	}

	forget := func(paths ...string) {
		t.Helper()
		write(t, b.DB, func(tx *sql.Tx) error { return b.forgetLeft(tx, b.job.n, paths) })
	}
	forget("Only/Deep", "none/here")
	memoryHas(t, lookRead(t, b).lines, "only", "only/x", "other", "kind", "kind/x", "same")
	forget("kind")
	memoryHas(t, lookRead(t, b).lines, "only", "only/x", "other", "same")
	forget()
	memoryHas(t, lookRead(t, b).lines, "same")
}

// A person who gives up a plan has not said that two files are the same.
func TestRememberACancelledRun(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.a.put("same", 5, lookNoon)
	b.b.put("same", 5, lookNoon.Add(time.Hour))
	b.a.put("done", 5, lookNoon)
	b.a.put("open", 5, lookNoon)
	lookAll(t, b)
	memorySet(t, b, "same", memoryIs(compare.GroupUnclear, compare.StepNone, compare.ChoiceSame, entryOpen))
	memorySet(t, b, "done", memoryCopies(b, "done"))
	memorySet(t, b, "open", memoryIs(compare.GroupNew, compare.StepCopy, compare.ChoiceDo, entryOpen))
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET result = ? WHERE n = ?", wire.ResultCancelled, b.run.n)
		return err
	})
	memoryHas(t, memoryNote(t, b), "done")

	// A run that has not even begun to look has nothing to say, and one that was cancelled in the middle forgets nothing that it has not read.
	lookAgain(t, b)
	memoryHas(t, memoryNote(t, b), "done")
	for i := range 40 {
		lookBoth(b, fmt.Sprintf("%02d/x", i), 5, lookNoon)
	}
	lookAll(t, b)
	lookAgain(t, b)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	b.files.hook = func(call string) error {
		if call == "list a:20" {
			stop()
		}
		return nil
	}
	if err := b.look(ctx, b.run.n); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if lines := memoryNote(t, b); len(lines) != 81 {
		t.Errorf("the memory has %d lines, want 81", len(lines))
	}
}

// Lines on another disk stay until somebody says that this is the right one now. Then they go, and the job knows the new one.
func TestRememberAnotherDisk(t *testing.T) {
	for _, isAccepted := range []bool{false, true} {
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		b.a.disks = []queue.Disk{{ID: "one"}, {Inside: "in/usb", ID: "two"}}
		for _, path := range []string{"in/usb/x", "in/usb/deep/y", "in/here", "gone/x"} {
			lookBoth(b, path, 5, lookNoon)
		}
		lookAll(t, b)
		lookAgain(t, b)
		b.a.disks = []queue.Disk{{ID: "one"}, {Inside: "in/usb", ID: "three"}}
		b.a.drop("in/usb")
		b.a.put("in/usb/new", 5, lookNoon)
		b.a.put("in/new", 5, lookNoon)
		b.a.drop("gone")
		b.b.drop("gone")
		lookAll(t, b)
		memorySet(t, b, "in/usb/new", memoryCopies(b, "in/usb/new"))
		memorySet(t, b, "in/new", memoryCopies(b, "in/new"))
		memorySet(t, b, "gone", memoryIs("", compare.StepForget, "", entryOpen))
		answer := map[bool]string{true: "accept", false: "hold"}[isAccepted]
		write(t, b.DB, func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE runs SET brakes = ? WHERE n = ?", pack([]answered{{Brake: wire.Brake{Kind: wire.BrakeOtherSide, Side: "a", Folder: "in/usb"}, Answer: answer}}), b.run.n)
			return err
		})
		lines := memoryNote(t, b)
		lookAgain(t, b)
		if isAccepted {
			memoryHas(t, lines, "in", "in/here", "in/new", "in/usb", "in/usb/new")
		} else {
			memoryHas(t, lines, "in", "in/here", "in/new", "in/usb", "in/usb/x", "in/usb/deep", "in/usb/deep/y")
		}
		if knows := b.job.aIs.Disks[1].ID; (knows == "three") != isAccepted {
			t.Errorf("accepted: %v, and the job knows the disk %q", isAccepted, knows)
		}
	}
}

// memoryWorld plays runs of a mirror or a copy with the real rules: it settles and works in a few lines, as far as nothing goes wrong at a server.
type memoryWorld struct {
	*testing.T
	*begun
	random *rand.Rand
	step   time.Duration // of the times in the lists of B
	now    time.Time
	left   map[string]bool // what somebody has left, as long as nobody has changed it
	// knew are the files that both sides had at some run or look, and since then nobody has seen the path without a file at both sides. A deletion
	// that asks nobody is only for one of these.
	knew map[string]wire.Entry
	ever []wire.Entry // every file that there has ever been, for whoever brings one back from a backup
	// hidden is what the list of B lacks in this run although nobody says so.
	hidden map[string]bool
}

// lies makes some lists of one look wrong: they fail, lack a name and say so, or lack one and say only that they prove nothing.
func (w *memoryWorld) lies() {
	w.hidden = map[string]bool{}
	for i, v := range []*fakeServer{w.a, w.b} {
		for _, path := range slices.Sorted(maps.Keys(v.entries)) {
			if v.entries[path].Kind != wire.Folder || w.random.IntN(6) > 0 {
				continue
			}
			how := w.random.IntN(3)
			v.list[path] = func(l *wire.Listing) error {
				if how == 0 && path != "" {
					return wire.Errorf(wire.CodeRemoteError, "the server has lost its mind")
				}
				if l.Complete = false; how == 1 {
					l.Lost = "one name cannot be read"
				}
				if len(l.Entries) > 0 {
					w.files.mu.Lock()
					defer w.files.mu.Unlock()
					if lacks := l.Entries[0].Path; how != 1 {
						w.hidden[lacks] = w.hidden[lacks] || i == 1
						w.touched(lacks) // what is absent at both sides has no line any more, and then somebody is asked again
					}
					l.Entries = l.Entries[1:]
				}
				return nil
			}
		}
	}
}

// isHidden reports whether a step at a place of B would find something there that the plan does not know.
func (w *memoryWorld) isHidden(path string) bool {
	for hidden, isInB := range w.hidden {
		if isInB && (hidden == path || strings.HasPrefix(hidden, path+"/")) {
			return true
		}
	}
	return false
}

func (w *memoryWorld) path() string {
	path := ""
	for range w.random.IntN(3) {
		path += string(rune('x'+w.random.IntN(3))) + "/"
	}
	return path + string(rune('a'+w.random.IntN(6)))
}

// put makes a file, if the places of its folders are free or folders.
func (w *memoryWorld) put(v *fakeServer, path string, size int64, at time.Time) {
	for i, c := range path {
		if c == '/' && v.entries[path[:i]].Kind == wire.File {
			v.drop(path[:i])
		}
	}
	v.drop(path)
	v.put(path, size, at)
}

func (w *memoryWorld) touched(path string) {
	maps.DeleteFunc(w.left, func(is string, _ bool) bool {
		return is == path || strings.HasPrefix(is, path+"/") || strings.HasPrefix(path, is+"/")
	})
}

func (w *memoryWorld) edits() {
	for range w.random.IntN(6) {
		w.now = w.now.Add(time.Duration(1+w.random.IntN(1_000_000_000)) * 100)
		v, step := w.a, time.Duration(1)
		if w.random.IntN(3) == 0 {
			v, step = w.b, w.step
		}
		path := w.path()
		w.touched(path)
		switch {
		case w.random.IntN(3) == 0:
			v.drop(path)
			continue
		case w.random.IntN(4) == 0 && len(w.ever) > 0:
			old := w.ever[w.random.IntN(len(w.ever))]
			w.touched(old.Path)
			w.put(v, old.Path, *old.Size, old.MTime.Truncate(step))
			continue
		}
		w.put(v, path, int64(1+w.random.IntN(5)), w.now.Truncate(step))
		w.ever = append(w.ever, v.entries[path])
	}
}

// sees notes what both sides have now.
func (w *memoryWorld) sees() {
	for _, e := range w.a.entries {
		if is := w.b.entries[e.Path]; e.Kind == wire.File && is.Kind == wire.File && *e.Size == *is.Size && e.MTime.Truncate(w.step).Equal(*is.MTime) {
			w.knew[e.Path] = is
		}
	}
	maps.DeleteFunc(w.knew, func(path string, _ wire.Entry) bool {
		return w.a.entries[path].Kind != wire.File && w.b.entries[path].Kind != wire.File
	})
}

// runs plays one run, and returns how many steps it had and how many of them it has not done.
func (w *memoryWorld) runs(mode wire.Mode, mayLeave bool) (steps, notDone int) {
	w.Helper()
	w.sees()
	write(w.T, w.DB, func(tx *sql.Tx) error {
		as := w.run.jobAs
		as.Mode = mode
		_, err := tx.Exec("UPDATE runs SET job_as = ? WHERE n = ?", pack(as), w.run.n)
		return err
	})
	w.hidden = nil
	if mayLeave && w.random.IntN(2) == 0 {
		w.lies()
		notDone++ // the plan cannot know everything
	}
	is := lookAll(w.T, w.begun)
	clear(w.a.list)
	clear(w.b.list)
	times := compare.Times{Kept: true}
	if c := is.run.clocks[""]; c != nil {
		times = c.Between.Times(true)
	}
	inside, isLeft := map[string]compare.Inside{}, map[string]bool{}
	folders := slices.Sorted(maps.Keys(is.folders))
	slices.SortStableFunc(folders, func(a, b string) int { return is.folders[b].depth - is.folders[a].depth })
	plan := map[string]compare.Decision{}
	for _, folder := range folders {
		in := is.folders[folder].looked
		add := func(more compare.Inside) {
			for i, bit := range bits(&more) {
				*bits(&in)[i] = *bits(&in)[i] || *bit
			}
		}
		for _, path := range slices.Sorted(maps.Keys(is.rows)) {
			all := is.rows[path]
			if above, _ := lastOfPath(path); above != folder || all[0].folder != is.folders[folder].n {
				continue
			}
			e := all[0]
			d := compare.Decide(mode, false, e.pair(), memoryAnswer(e, times), times)
			if e.kind == wire.Folder || d.Group == compare.GroupKind {
				d = compare.DecideFolder(mode, e.pair(), inside[path])
			}
			if mayLeave && slices.Contains(d.Choices, compare.ChoiceLeave) && w.random.IntN(6) == 0 {
				isLeft[path] = true
				d.To, d.Step = "", compare.StepNone
			}
			plan[path] = d
			goes := d.Step == compare.StepDelete
			add(compare.Inside{StaysA: e.a.Entry != nil, StaysB: e.b.Entry != nil && !goes, ComesToB: d.Step == compare.StepCopy,
				HoldsA: e.a.State == compare.Unsure, HoldsB: e.b.State == compare.Unsure || isLeft[path]})
		}
		if _, hasRow := is.rows[folder]; !hasRow && folder != "" {
			in.StaysA, in.StaysB = true, true
		}
		inside[folder] = in
		if above, _ := lastOfPath(folder); folder != "" {
			more := inside[above]
			for i, bit := range bits(&in) {
				*bits(&more)[i] = *bits(&more)[i] || *bit
			}
			inside[above] = more
		}
	}
	paths := slices.Sorted(maps.Keys(plan)) // a folder comes before what is in it
	goes := func(path string) bool {        // a folder around it does, or is left
		for above, _ := lastOfPath(path); above != ""; above, _ = lastOfPath(above) {
			if d := plan[above]; isLeft[above] || d.Step == compare.StepDelete || d.Step == compare.StepCopy && is.rows[above][0].kind == wire.File {
				return true
			}
		}
		return false
	}
	for _, path := range paths {
		d, e := plan[path], is.rows[path][0]
		state, result := entryOpen, (*queue.Result)(nil)
		if d.Step == compare.StepCopy || d.Step == compare.StepDelete {
			steps++
		}
		if d.Step == compare.StepDelete && !d.Asks && e.kind == wire.File {
			if then, is := w.knew[path], w.b.entries[path]; then.Size == nil || is.Size == nil || *then.Size != *is.Size || !then.MTime.Equal(*is.MTime) {
				w.Errorf("%q goes and nobody is asked, but the two sides never had it: %s, line %s", path, pack(e.b), pack(e.line))
			}
		}
		if here := w.a.entries[path]; d.Step == compare.StepDelete && here.Kind == e.kind {
			w.Errorf("%q goes at B, and A has it: %s %s", path, pack(e.a), pack(e.b))
		}
		switch {
		case (d.Step == compare.StepCopy || d.Step == compare.StepDelete) && w.isHidden(path):
			state = entryFailed // the look right before a step finds it
			notDone++
		case isLeft[path] || goes(path):
			notDone++
			if (isDeletion(entry{group: d.Group}) || e.a.Entry != nil && e.b.Entry != nil) && (isLeft[path] || !w.isAtOrBelow(path, plan)) {
				w.left[path] = true
			}
		case w.left[path] && d.Step != compare.StepNone && d.Step != compare.StepRemember && d.Step != compare.StepForget && e.kind == wire.File:
			w.Errorf("somebody has left %q, and the plan is %+v: %s %s, line %s", path, d, pack(e.a), pack(e.b), pack(e.line))
		case mayLeave && (d.Step == compare.StepCopy || d.Step == compare.StepDelete) && w.random.IntN(8) == 0:
			state = entryFailed
			notDone++
		case d.Step == compare.StepCopy && w.b.entries[lastFolderOf(path)].Kind != wire.Folder:
			state = entryFailed // the step for its folder has failed
			notDone++
		case d.Step == compare.StepCopy && e.a.Entry.Kind == wire.Folder:
			if w.b.entries[path].Kind == wire.File {
				w.b.drop(path)
			}
			w.b.put(path+"/", 0, w.now)
			state, result = entryDone, &queue.Result{State: wire.ItemDone}
		case d.Step == compare.StepCopy:
			source := w.a.entries[path]
			w.b.drop(path)
			w.b.put(path, *source.Size, source.MTime.Truncate(w.step))
			state, result = entryDone, &queue.Result{State: wire.ItemDone, Source: compare.Save(source), Target: compare.Save(w.b.entries[path])}
		case d.Step == compare.StepDelete:
			w.b.drop(path)
			state, result = entryDone, &queue.Result{State: wire.ItemDone}
		}
		memorySet(w.T, w.begun, path, func(e *entry) {
			e.group, e.step, e.to, e.state, e.result = d.Group, d.Step, d.To, state, result
			if e.choice = ""; isLeft[path] {
				e.choice = compare.ChoiceLeave
			} else if len(d.Choices) > 0 {
				e.choice = d.Choices[0]
			}
		})
	}
	w.sees()
	memoryNote(w.T, w.begun)
	lookAgain(w.T, w.begun)
	return steps, notDone
}

func lastFolderOf(path string) string { folder, _ := lastOfPath(path); return folder }

// isIn reports whether something is in a folder that goes.
func (w *memoryWorld) isAtOrBelow(path string, plan map[string]compare.Decision) bool {
	for above, _ := lastOfPath(path); above != ""; above, _ = lastOfPath(above) {
		if plan[above].Step == compare.StepDelete || plan[above].Step == compare.StepCopy {
			return true
		}
	}
	return false
}

func memoryAnswer(e entry, times compare.Times) compare.Answer {
	if e.a.Entry == nil || e.b.Entry == nil || e.a.Entry.Kind != wire.File || e.b.Entry.Kind != wire.File {
		return compare.Unclear
	}
	return compare.Between(printOf(e.a.Entry), printOf(e.b.Entry), "", "", times)
}

// Many runs with edits at both sides between them, also files that somebody brings back from a backup. After each run in which everything is done, B is as A,
// and the next look finds nothing. FILEBRIDGE_MODEL_RUNS sets the number of worlds, and FILEBRIDGE_MODEL_FIRST the first one.
func TestRememberManyRuns(t *testing.T) {
	steps, whole, runs, first := 0, 0, 15, 0
	if text := os.Getenv("FILEBRIDGE_MODEL_RUNS"); text != "" {
		runs, _ = strconv.Atoi(text)
		first, _ = strconv.Atoi(os.Getenv("FILEBRIDGE_MODEL_FIRST"))
	}
	for seed := uint64(first); seed < uint64(first+runs); seed++ {
		w := &memoryWorld{T: t, begun: newBegun(t, asked{Mode: wire.ModeMirror}), random: rand.New(rand.NewPCG(seed, 5)), now: lookNoon, left: map[string]bool{}, knew: map[string]wire.Entry{}}
		w.step = []time.Duration{100, time.Millisecond, time.Second}[seed%3]
		for round := range 8 {
			w.edits()
			mayLeave := seed%2 == 0 && round < 6
			mode := wire.ModeMirror
			if seed%5 == 4 && round < 4 {
				mode = wire.ModeCopy
			}
			did, notDone := w.runs(mode, mayLeave)
			if steps += did; t.Failed() {
				t.Fatalf("seed %d, round %d", seed, round)
			}
			hasLeft := false // somebody has, and wants it so
			for _, line := range lookRead(t, w.begun).lines {
				hasLeft = hasLeft || line.Left
			}
			if notDone > 0 || hasLeft || mode == wire.ModeCopy {
				continue
			}
			whole++
			for path, e := range w.a.entries {
				if is := w.b.entries[path]; is.Kind != e.Kind || e.Kind == wire.File && *is.Size != *e.Size {
					t.Errorf("seed %d, round %d: %q is %+v at A and %+v at B", seed, round, path, e, is)
				}
			}
			if len(w.a.entries) != len(w.b.entries) {
				t.Errorf("seed %d, round %d: A has %d things and B %d", seed, round, len(w.a.entries), len(w.b.entries))
			}
			is := lookAll(t, w.begun)
			if len(is.rows) > 0 || int(is.run.numbers.Look.Equal) != int(is.run.numbers.Look.FilesA) {
				t.Errorf("seed %d, round %d: the next look finds this, and %d files that are the same:\n%s", seed, round, is.run.numbers.Look.Equal, lookText(is))
			}
			for path, line := range is.lines {
				a, isAtA := w.a.entries[path]
				b, isAtB := w.b.entries[path]
				if !isAtA || !isAtB || a.Kind != line.Kind || b.Kind != cmp.Or(line.KindB, line.Kind) || line.Left {
					t.Errorf("seed %d, round %d: the line of %q is %+v", seed, round, path, line)
				}
			}
			lookAgain(t, w.begun)
			if t.Failed() {
				return
			}
		}
	}
	if steps < 10*runs || whole < 3*runs {
		t.Errorf("there were only %d steps, and %d runs in which everything was done", steps, whole)
	}
}
