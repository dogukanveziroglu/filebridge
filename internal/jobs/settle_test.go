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
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// settleTime is the time of most files in these tests. No disk has it by chance, so it can show that two files are one.
var settleTime = time.Date(2026, 12, 1, 12, 0, 0, 123456700, time.UTC)

// settleBegun is a run whose rows a small look of this file has written, as the comment of look says it: folder by folder, with compare.Pairs.
type settleBegun struct {
	*begun
	*testing.T
	key    func(string) string
	unread map[string]string      // folders that cannot be read, by their keys
	refuse func(name string) bool // names that B cannot have
}

func settleNew(t *testing.T, as asked) *settleBegun {
	return &settleBegun{begun: newBegun(t, as), T: t, key: compare.Key(true), unread: map[string]string{}, refuse: func(string) bool { return false }}
}

// put puts files to one or both sides, each with a size and a time of its own. "a:x" is only at A, and "x" is at both.
func (b *settleBegun) put(names ...string) {
	for _, name := range names {
		side, path, isOne := strings.Cut(name, ":")
		if !isOne {
			side, path = "ab", name
		}
		sum := int64(0)
		for i, c := range path {
			sum = sum*31%9973 + int64(c)*int64(i+1)
		}
		for _, c := range side {
			b.files.servers[string(c)].put(path, 1+sum, settleTime.Add(time.Duration(sum)*time.Second))
		}
	}
}

// edit gives a file at one side another size and a later time, and rename another name.
func (b *settleBegun) edit(side, path string) {
	v := b.files.servers[side]
	e := v.entries[path]
	v.put(path, *e.Size+10_000, e.MTime.Add(time.Hour+time.Duration(*e.Size)*time.Millisecond))
}

func (b *settleBegun) rename(side, from, to string) {
	v := b.files.servers[side]
	e := v.entries[from]
	v.put(to, *e.Size, *e.MTime)
	v.drop(from)
}

// remember writes a line for everything that both sides have.
func (b *settleBegun) remember() {
	b.Helper()
	lines := map[string]map[string]compare.Line{}
	for path, a := range b.a.entries {
		other, isThere := b.b.entries[path]
		if !isThere || path == "" || a.Kind != other.Kind {
			continue
		}
		line := compare.Line{Kind: a.Kind, NameA: []byte(a.Name)}
		if a.Kind == wire.File {
			line.A, line.B = settlePrint(a), settlePrint(other)
		}
		folder := b.key(strings.TrimSuffix(path[:len(path)-len(a.Name)], "/"))
		if lines[folder] == nil {
			lines[folder] = map[string]compare.Line{}
		}
		lines[folder][b.key(a.Name)] = line
	}
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM memory")
		for folder, all := range lines {
			err = errors.Join(err, writeLines(tx, b.job.n, folder, all))
		}
		return err
	})
}

func settlePrint(e wire.Entry) compare.Print {
	s := compare.Save(e)
	return compare.Print{Size: s.Size, Time: s.Time, Stamp: s.Stamp}
}

func (b *settleBegun) write(f func(tx *sql.Tx) error) {
	b.Helper()
	write(b.T, b.DB, f)
}

// begins starts another run, if there was one.
func (b *settleBegun) begins(by wire.RunBy) {
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET stage = 'ended', ended_at = ?", time.Now().UnixMilli())
		if err == nil {
			b.run, err = insertRun(tx, b.job, by, time.Now())
		}
		return err
	})
}

// look writes the rows of a look.
func (b *settleBegun) look() {
	b.Helper()
	leaveOut, err := compare.Patterns(b.job.asked.LeaveOut, b.job.asked.WithSystemFiles)
	if err != nil {
		b.Fatal(err)
	}
	facts := [2]*queue.Facts{&b.a.facts, &b.b.facts}
	n := numbers{FactsA: facts[0], FactsB: facts[1]}
	seen := map[string]*clocks{"": {}}
	b.write(func(tx *sql.Tx) error {
		var walk func(f folder, rel string) error
		walk = func(f folder, rel string) error {
			var listed [2]*compare.Listed
			for i, at := range []*string{f.aPath, f.bPath} {
				if at == nil {
					continue
				}
				l, err := b.files.List(b.Context(), wire.Location{Connection: []string{"a", "b"}[i], Path: *at})
				if err != nil {
					f.why = err.Error()
				}
				listed[i] = &compare.Listed{Entries: l.Entries, Proves: l.Complete, Lost: l.Lost, Unsure: map[string]string{}}
				for _, e := range l.Entries {
					switch out := leaveOut(strings.TrimPrefix(rel+"/"+e.Name, "/"), e.Kind == wire.Folder); {
					case i == 0 && b.refuse(e.Name):
						listed[i].Unsure[e.Name] = "the other side cannot have this name"
					case out == compare.Holds && i == 0:
						f.looked.StaysA, f.looked.HoldsA = true, true
					case out == compare.Holds:
						f.looked.StaysB, f.looked.HoldsB = true, true
					case e.Kind == wire.File && i == 0:
						f.filesA++
					case e.Kind == wire.File:
						f.filesB++
					}
				}
			}
			n.Look.FilesA, n.Look.FilesB = n.Look.FilesA+f.filesA, n.Look.FilesB+f.filesB
			f.run, f.state = b.run.n, folderRead
			if f.why != "" {
				f.state = folderUnread
			}
			var err error
			if f.n, err = insertFolder(tx, f); err != nil || f.why != "" {
				return err
			}
			lines, err := readLines(tx, b.job.n, f.path, b.key)
			if err != nil {
				return err
			}
			c := seen[""]
			for at, one := range seen {
				if at != "" && (f.path == at || strings.HasPrefix(f.path, at+"/")) {
					c, lines = one, nil // it is another disk
				}
			}
			rules := compare.Rules{Key: b.key, LeaveOut: leaveOut, Folders: facts[0].Folders && facts[1].Folders}
			comes := map[string]bool{}
			defer func() {
				for key, line := range lines { // a rule leaves out what only the memory has
					if e := (entry{run: b.run.n, folder: f.n, key: key, kind: line.Kind, line: &line, state: entryOpen}); !comes[key] {
						_, err := tx.Exec(insertEntry, e.values()...)
						settleWant(b.T, "a line", err, nil)
					}
				}
			}()
			for p := range compare.Pairs(compare.Folder{Path: rel, A: listed[0], B: listed[1], Lines: lines, Rules: rules}) {
				comes[p.Key] = true
				e := entry{run: b.run.n, folder: f.n, key: p.Key, kind: wire.File, a: p.A, b: p.B, line: p.Line, state: entryOpen}
				a, other := kindOf(&p.A), kindOf(&p.B)
				if e.kind = cmp.Or(a, other); e.kind == "" {
					e.kind = p.Line.Kind
				}
				if a == wire.File {
					e.size = *p.A.Entry.Size
				} else if other == wire.File {
					e.size = *p.B.Entry.Size
				}
				settleSees(c, p)
				isEqual := a == wire.File && other == wire.File && isPresent(&p.A) && isPresent(&p.B) && *p.A.Entry.Size == *p.B.Entry.Size && p.A.Entry.Time != nil && p.B.Entry.Time != nil &&
					p.A.Entry.Time.Equal(p.B.Entry.Time.Time) && p.A.State != compare.Known && p.B.State != compare.Known
				if p.A.State == compare.Known && p.B.State == compare.Known || isEqual {
					n.Look.Equal++
				} else {
					for i := range 1 + max(len(p.A.Others), len(p.B.Others)) { // one row for each of the names that are one
						if e.a, e.b = p.A, p.B; i > 0 {
							e.a.Entry, e.a.Others = &p.A.Others[i-1], append([]compare.Saved{*p.A.Entry}, slices.Delete(slices.Clone(p.A.Others), i-1, i)...)
						}
						if _, err := tx.Exec(insertEntry, e.values()...); err != nil {
							return err
						}
					}
				}
				if a != wire.Folder && other != wire.Folder || p.A.State == compare.Unsure || p.B.State == compare.Unsure || a == "" && b.job.asked.Mode == wire.ModeCopy && f.aPath != nil {
					continue
				}
				below := folder{above: f.n, depth: f.depth + 1, path: joined(f.path, p.Key)}
				name := ""
				if other == wire.Folder {
					below.bPath, name = new(string(p.B.Entry.Path)), lastName(p.B.Entry)
				}
				if a == wire.Folder {
					below.aPath, name = new(string(p.A.Entry.Path)), lastName(p.A.Entry)
				}
				if err := walk(below, strings.TrimPrefix(rel+"/"+name, "/")); err != nil {
					return err
				}
			}
			return nil
		}
		for _, place := range slices.Concat(b.job.aIs.others(b.run.aIs), b.job.bIs.others(b.run.bIs)) {
			seen[b.key(place)] = &clocks{}
		}
		if err := walk(folder{aPath: new(b.job.a.Path), bPath: new(b.job.b.Path)}, ""); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE runs SET numbers = ?, clocks = ?, a_is = ?, b_is = ? WHERE n = ?", pack(n), pack(seen), packNull(b.run.aIs), packNull(b.run.bIs), b.run.n)
		return err
	})
}

// settleSees notes the times of a pair, as the look does.
func settleSees(c *clocks, p compare.Pair) {
	for i, f := range []compare.Found{p.A, p.B} {
		if f.Entry == nil || f.Entry.Time == nil || f.Entry.Kind != wire.File {
			continue
		}
		c.Between.Seen([]compare.Side{compare.A, compare.B}[i], f.Entry.Time.Time)
		if p.Line != nil {
			then, own := []compare.Print{p.Line.A, p.Line.B}[i], []*compare.Clock{&c.A, &c.B}[i]
			if then.Time != nil {
				own.Seen(compare.A, then.Time.Time)
				own.Seen(compare.B, f.Entry.Time.Time)
				if *then.Size == *f.Entry.Size {
					own.Pair(then, printOf(f.Entry))
				}
			}
		}
	}
	if a, b := p.A.Entry, p.B.Entry; a != nil && b != nil && a.Kind == wire.File && b.Kind == wire.File && *a.Size == *b.Size {
		c.Between.Pair(printOf(p.A.Entry), printOf(p.B.Entry))
	}
}

// settles looks and settles, and returns the run.
func (b *settleBegun) settles() run {
	b.Helper()
	b.look()
	return b.again()
}

func (b *settleBegun) again() run {
	b.Helper()
	if err := b.settle(b.Context(), b.run.n); err != nil {
		b.Fatal(err)
	}
	return b.now()
}

// now returns the run as it is in the database, and checks that the plan agrees with itself.
func (b *settleBegun) now() (r run) {
	b.Helper()
	b.write(func(tx *sql.Tx) (err error) {
		r, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", b.run.n))
		if err == nil {
			b.job, err = scanJob(tx.QueryRow("SELECT "+jobColumns+" FROM jobs WHERE n = ?", b.job.n))
		}
		return err
	})
	b.agrees(r)
	b.write(func(tx *sql.Tx) error {
		all, err := list(tx, func(row scanner) (key string, err error) { return key, row.Scan(&key) }, "SELECT key FROM entries WHERE run = ? AND "+isNotSettled, b.run.n)
		if len(all) > 0 {
			b.Errorf("%q have a choice that does not count", all)
		}
		return err
	})
	return r
}

// settleRow is a row with its path.
type settleRow struct {
	entry
	path string
}

func (b *settleBegun) rows() (all []settleRow) {
	b.Helper()
	b.write(func(tx *sql.Tx) error {
		entries, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE run = ? ORDER BY n", b.run.n)
		if err != nil {
			return err
		}
		folders, err := list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ?", b.run.n)
		paths := map[int64]string{}
		for _, f := range folders {
			paths[f.n] = f.path
		}
		for _, e := range entries {
			all = append(all, settleRow{e, joined(paths[e.folder], e.key)})
		}
		return err
	})
	slices.SortFunc(all, func(x, y settleRow) int { return cmp.Compare(x.path, y.path) })
	return all
}

// plan returns every row of a group or with a step: "path: group, step to side", and the folder that takes it along.
func (b *settleBegun) plan() (all []string) {
	b.Helper()
	rows := b.rows()
	for _, e := range rows {
		if e.group == "" && e.step == compare.StepNone {
			continue
		}
		text := fmt.Sprintf("%s: %s %s %s", strings.ToLower(e.path), e.group, e.step, e.to)
		if e.whole > 0 {
			i := slices.IndexFunc(rows, func(r settleRow) bool { return r.n == e.whole })
			text += " with " + strings.ToLower(rows[i].path)
		}
		all = append(all, strings.Join(strings.Fields(text), " "))
	}
	return all
}

func (b *settleBegun) wants(want ...string) {
	b.Helper()
	if got := b.plan(); !slices.Equal(got, want) {
		b.Errorf("the plan is\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

func (b *settleBegun) row(path string) settleRow {
	b.Helper()
	rows := b.rows()
	i := slices.IndexFunc(rows, func(r settleRow) bool { return strings.EqualFold(r.path, path) })
	if i < 0 {
		b.Fatalf("there is no row for %q", path)
	}
	return rows[i]
}

// chooses is what the service does with a choice for some paths.
func (b *settleBegun) chooses(choice compare.Choice, paths ...string) run {
	b.Helper()
	for _, path := range paths {
		e := b.row(path)
		if !slices.Contains(e.choices, choice) {
			b.Fatalf("nobody can choose %q for %s: %q", choice, path, e.choices)
		}
		b.write(func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE entries SET choice = ? WHERE n = ?", choice, e.n)
			return errors.Join(err, b.resettle(tx, b.run.n, e.folder))
		})
	}
	return b.now()
}

// agrees checks what is true for every plan.
func (b *settleBegun) agrees(r run) {
	b.Helper()
	rows := b.rows()
	byPath, byNumber := map[string]settleRow{}, map[int64]settleRow{}
	for _, e := range rows {
		byPath[e.path], byNumber[e.n] = e, e
	}
	acts := func(e settleRow) bool {
		return e.step == compare.StepCopy || e.step == compare.StepMove || e.step == compare.StepDelete || e.step == compare.StepBoth
	}
	goes := func(e settleRow) bool {
		return e.step == compare.StepDelete && kindOf(e.on(e.to)) == wire.Folder || e.step == compare.StepCopy && kindOf(e.on(e.to)) == wire.Folder
	}
	looked := map[string]folder{}
	b.write(func(tx *sql.Tx) error {
		all, err := list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ?", b.run.n)
		for _, f := range all {
			looked[f.path] = f
		}
		return err
	})
	steps, deleted := int64(0), int64(0)
	for _, e := range rows {
		if (e.whole < 0) != (e.step == compare.StepNone && e.to != "" && e.choice == "") && !r.isUnseen() {
			b.Errorf("%s has the choice %q, the step %s and the folder %d", e.path, e.choice, e.step, e.whole)
		}
		if e.step == "" {
			b.Errorf("%s is not decided", e.path)
		}
		if e.choice != "" && !slices.Contains(e.choices, e.choice) {
			b.Errorf("%s has the choice %q, and nobody can choose it: %q", e.path, e.choice, e.choices)
		}
		if acts(e) && e.whole == 0 {
			steps++
		}
		if e.step == compare.StepDelete && kindOf(e.on(e.to)) == wire.File || e.step == compare.StepCopy && e.isKind() && kindOf(e.on(e.to)) == wire.File {
			deleted++
		}
		if e.step == compare.StepDelete && !isPresent(e.on(e.to)) || e.step == compare.StepCopy && !isPresent(e.on(otherSide(e.to))) {
			b.Errorf("%s: there is nothing for the step %s to %s", e.path, e.step, e.to)
		}
		if b.job.asked.Mode == wire.ModeMirror || b.job.asked.Mode == wire.ModeCopy {
			if acts(e) && e.to != compare.B {
				b.Errorf("%s changes %q", e.path, e.to)
			}
		}
		// The highest folder around it that goes, and what else is around it.
		var top int64
		for path := e.path; strings.Contains(path, "/"); {
			path = path[:strings.LastIndexByte(path, '/')]
			above, hasRow := byPath[path]
			f := looked[path]
			if hasRow && goes(above) {
				if top = above.n; isPresent(e.on(above.to)) && e.step != compare.StepDelete && !(e.group == "" && e.trace != "") {
					b.Errorf("%s goes, and %s in it has the step %q", path, e.path, e.step)
				}
			}
			if hasRow && above.isKind() && !acts(above) && acts(e) {
				b.Errorf("%s stays as it is, and %s in it has the step %s", path, e.path, e.step)
			}
			if (e.step == compare.StepCopy || e.step == compare.StepMove) && f.at(e.to) == nil && (!hasRow || above.step != compare.StepCopy) {
				b.Errorf("%s comes to %s, and nobody makes the folder %s there", e.path, e.to, path)
			}
		}
		if e.step == compare.StepDelete && e.whole != top {
			b.Errorf("%s goes along with %q, want %q", e.path, byNumber[e.whole].path, byNumber[top].path)
		}
		if goes(e) {
			for path, f := range looked {
				if (path == e.path || strings.HasPrefix(path, e.path+"/")) && (f.state != folderRead || holds(f.looked, e.to)) {
					b.Errorf("%s goes, and nobody knows everything in %s", e.path, path)
				}
			}
		}
		if e.step == compare.StepMove && byNumber[e.other].step != compare.StepNone {
			b.Errorf("the old name of %s has the step %s", e.path, byNumber[e.other].step)
		}
		if e.step == compare.StepDelete && e.trace != "" && e.hasLine() && kindOf(e.on(e.to)) == wire.File && len(e.choices) > 0 {
			for _, o := range rows {
				if o.trace == e.trace && o.n != e.n && !o.hasLine() && o.group != "" && o.step != compare.StepCopy && o.step != compare.StepMove && !strings.HasPrefix(e.path, o.path+"/") {
					b.Errorf("%s goes, and %s, which can be the same file, does not come", e.path, o.path)
				}
			}
		}
	}
	if r.numbers.Steps.Total != steps {
		b.Errorf("the plan counts %d steps, and has %d", r.numbers.Steps.Total, steps)
	}
	var sides [2]compare.Numbers
	b.write(func(tx *sql.Tx) error {
		p, err := b.planOf(tx, b.run.n)
		if err == nil {
			sides, err = p.countsGroups(tx)
		}
		return err
	})
	if sides[1].Deleted+sides[0].Deleted != deleted {
		b.Errorf("the plan counts %d deleted files, and has %d", sides[1].Deleted, deleted)
	}
}

func settleGroups(r run) (all []string) {
	for _, g := range r.numbers.Groups {
		all = append(all, strings.Join(strings.Fields(fmt.Sprintf("%s %s %d", g.Group, g.To, g.Files)), " "))
		if g.Undone > 0 {
			all[len(all)-1] += fmt.Sprintf(" without %d", g.Undone)
		}
		if g.Folders > 0 {
			all[len(all)-1] += fmt.Sprintf(" with %d folders", g.Folders)
		}
	}
	return all
}

func settleBrakes(r run) (all []string) {
	for _, b := range r.brakes {
		text := fmt.Sprintf("%s %s %s %d/%d", b.Kind, b.Side, b.Folder, b.Files, b.Of)
		if b.Held {
			text += " held"
		}
		all = append(all, strings.Join(strings.Fields(text), " "))
	}
	slices.Sort(all)
	return all
}

func settleWant[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %+v, want %+v", what, got, want)
	}
}

var settleMirror = asked{Mode: wire.ModeMirror}

// Every row of the table for one direction, in both modes.
func TestSettleOneDirection(t *testing.T) {
	for _, mode := range []wire.Mode{wire.ModeCopy, wire.ModeMirror} {
		b := settleNew(t, asked{Mode: mode})
		b.put("same", "changed", "both", "theirs", "gone", "folder/gone", "returns", "kind/x", "kind/sub/y")
		b.remember()
		b.put("a:new", "b:only", "a:deep/er/new")
		b.edit("a", "changed")
		b.edit("a", "both")
		b.edit("b", "both")
		b.edit("b", "both")
		b.edit("b", "theirs")
		b.a.drop("gone")
		b.a.drop("folder")
		b.b.drop("returns")
		b.a.drop("kind")
		b.put("a:kind")
		r := b.settles()
		if mode == wire.ModeMirror {
			b.wants("both: older copy b", "changed: changed copy b", "deep: new copy b", "deep/er: new copy b", "deep/er/new: new copy b", "folder: gone delete b", "folder/gone: gone delete b with folder",
				"gone: gone delete b", "kind: kind copy b", "kind/sub: gone delete b with kind", "kind/sub/y: gone delete b with kind", "kind/x: gone delete b with kind", "new: new copy b", "only: only_there delete b", "returns: returns copy b", "theirs: older copy b")
			settleWant(t, "the groups", settleGroups(r), []string{"new b 2", "changed b 1", "returns b 1", "kind b 1", "older b 2", "gone b 4", "only_there b 1"})
			settleWant(t, "the steps", r.numbers.Steps.Total, 12)
		} else {
			b.wants("both: older copy b", "changed: changed copy b", "deep: new copy b", "deep/er: new copy b", "deep/er/new: new copy b", "folder: gone none",
				"gone: gone none", "kind: kind none", "kind/sub: gone none", "kind/sub/y: gone none", "kind/x: gone none", "new: new copy b", "only: only_there none", "returns: returns copy b", "theirs: other_changed none")
			settleWant(t, "the groups", settleGroups(r), []string{"new b 2", "changed b 1", "returns b 1", "kind 1", "older b 1", "other_changed 1", "gone 4 with 1 folders", "only_there 1"})
			b.chooses(compare.ChoiceDo, "kind", "theirs")
			for range 2 { // settled for all folders, it is the same
				for _, path := range []string{"kind/x", "kind/sub", "kind/sub/y"} {
					if e := b.row(path); e.step != compare.StepDelete || e.whole != b.row("kind").n || b.row("theirs").step != compare.StepCopy {
						t.Errorf("somebody lets a file take the place of a folder: %+v", e)
					}
				}
				b.write(func(tx *sql.Tx) error { return b.resettle(tx, b.run.n, 0) })
				b.now()
			}
			b.chooses(compare.ChoiceNothing, "kind", "theirs")
			settleWant(t, "the groups after nothing at last", settleGroups(b.now()), settleGroups(r))
		}
		plan := b.plan()
		b.wants(plan...)
		if again := b.again(); !reflect.DeepEqual(plan, b.plan()) || !reflect.DeepEqual(again.numbers, b.now().numbers) {
			t.Errorf("settled once more, the plan is\n%s", strings.Join(b.plan(), "\n"))
		}
	}
}

// Some stores can neither replace nor delete anything so that it can be put back. The check of a job says that only new files are copied there. So the plan
// has no such step, which would fail in every run, and nobody can choose one. That the target does not have the new version stays a question.
func TestSettleTargetWithoutATrash(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.b.facts.Replaces, b.b.facts.Deletes = false, false
	b.put("changed", "gone", "folder/gone", "empty/", "kind/x")
	b.remember()
	b.put("a:new", "b:only", "a:unclear")
	b.edit("a", "changed")
	for _, path := range []string{"gone", "folder", "empty", "kind"} {
		b.a.drop(path)
	}
	b.put("a:kind", "a:room/x", "b:room")
	b.b.entries["unclear"] = wire.Entry{Name: "unclear", Path: "unclear", Kind: wire.File, Size: b.a.entries["unclear"].Size}
	r := b.settles()
	b.wants("changed: changed none", "empty: gone none", "folder/gone: gone none", "gone: gone none", "kind: left none", "kind/x: gone none", "new: new copy b", "only: only_there none", "room: kind none", "room/x: new none b", "unclear: unclear none")
	settleWant(t, "the groups", settleGroups(r), []string{"new b 2 without 1", "changed 1", "kind 1", "gone 3", "only_there 1", "unclear 1", "left 1"})
	settleWant(t, "the brakes", settleBrakes(r), nil)
	for path, want := range map[string][]compare.Choice{"changed": {compare.ChoiceNothing, compare.ChoiceLeave}, "room": {compare.ChoiceNothing, compare.ChoiceLeave}, "gone": {}, "kind": {},
		"unclear": {compare.ChoiceNothing, compare.ChoiceSame, compare.ChoiceLeave, compare.ChoiceRead}} {
		if e := b.row(path); !slices.Equal(e.choices, want) || e.choice != compare.ChoiceNothing {
			t.Errorf("%s has the choices %q and %q", path, e.choices, e.choice)
		}
	}
	b.chooses(compare.ChoiceLeave, "changed", "room")
	b.chooses(compare.ChoiceNothing, "room")
	b.wants("changed: changed none", "empty: gone none", "folder/gone: gone none", "gone: gone none", "kind: left none", "kind/x: gone none", "new: new copy b", "only: only_there none", "room: kind none", "room/x: new none b", "unclear: unclear none")
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE entries SET state = 'done' WHERE run = ? AND step = 'copy'", b.run.n)
		if err == nil {
			err = b.endRun(tx, b.run, "", nil)
		}
		return err
	})
	settleWant(t, "what waits for somebody", b.now().numbers.NeedsYou, 2)
}

// A disk of FAT keeps every second second. Of 5,000 files only 15 differ, and for those the step of the others counts.
func TestSettleRoughDisk(t *testing.T) {
	b := settleNew(t, settleMirror)
	for i := range 5000 {
		at := settleTime.Add(time.Duration(i) * 3 * time.Second)
		b.a.put(fmt.Sprintf("%d/%d", i%50, i), 5, at)
		b.b.put(fmt.Sprintf("%d/%d", i%50, i), 5, at.Truncate(2*time.Second))
	}
	for i := range 15 {
		b.a.put(fmt.Sprintf("%d/%d", i, i), 5, settleTime.Add(time.Hour))
	}
	r := b.settles()
	settleWant(t, "the groups", settleGroups(r), []string{"changed b 15"})
	remembered := 0
	for _, e := range b.rows() {
		if e.step == compare.StepRemember && e.kind == wire.File {
			remembered++
		}
	}
	settleWant(t, "files that are the same", remembered, 4985)
}

// After a change to summer time, all files of B are one hour off. Those that somebody has changed are still found, and the note says it once.
func TestSettleShiftedClock(t *testing.T) {
	b := settleNew(t, settleMirror)
	at := func(i int) time.Time { return settleTime.Add(time.Duration(i) * 433 * time.Second) }
	for i := range 60 {
		b.a.put(fmt.Sprintf("d/%d", i), int64(i+1), at(i))
		b.b.put(fmt.Sprintf("d/%d", i), int64(i+1), at(i))
	}
	b.remember()
	for i := range 60 {
		b.b.put(fmt.Sprintf("d/%d", i), int64(i+1), at(i).Add(time.Hour))
	}
	b.edit("a", "d/7")
	b.a.drop("d/8")
	b.edit("b", "d/9")
	r := b.settles()
	settleWant(t, "the groups", settleGroups(r), []string{"changed b 1", "older b 1", "gone b 1"})
	if e := b.row("d/3"); e.step != compare.StepRemember || e.b.State != compare.Known {
		t.Errorf("a file that has not changed is %+v", e)
	}
	if len(r.notes) != 2 || !strings.Contains(r.notes[1], "one hour later") {
		t.Errorf("the notes are %q", r.notes)
	}
	if e := b.row("d/8"); e.group != compare.GroupGone { // known in B in spite of the clock, so no question
		t.Errorf("got %+v", e)
	}
}

// A new name is found if exactly one file has gone and one has come, and in no other case. What is not found is copied and deleted.
func TestSettleRenames(t *testing.T) {
	one := func(change func(b *settleBegun)) (*settleBegun, run) {
		b := settleNew(t, settleMirror)
		b.put("x/old", "stays")
		b.remember()
		b.rename("a", "x/old", "y/new")
		b.a.drop("x")
		change(b)
		return b, b.settles()
	}
	b, r := one(func(*settleBegun) {})
	b.wants("x: gone delete b", "y: new copy b", "y/new: moved move b")
	settleWant(t, "the groups", settleGroups(r), []string{"new b 0", "moved b 1", "gone b 0"})
	if e := b.row("y/new"); e.other != b.row("x/old").n {
		t.Errorf("the rename is %+v", e)
	}
	b.chooses(compare.ChoiceLeave, "y/new") // then the old one stays, and the folder with it
	b.wants("y: new copy b", "y/new: moved none b")
	b.chooses(compare.ChoiceDo, "y/new")
	b.chooses(compare.ChoiceLeave, "y") // everything in it
	b.wants("y: new none b", "y/new: moved none b with y")
	b.chooses(compare.ChoiceDo, "y")
	b.wants("x: gone delete b", "y: new copy b", "y/new: moved move b")

	b, _ = one(func(b *settleBegun) { b.a.put("z/copy", *b.a.entries["y/new"].Size, *b.a.entries["y/new"].MTime) })
	b.wants("x: gone delete b", "x/old: gone delete b with x", "y: new copy b", "y/new: new copy b", "z: new copy b", "z/copy: new copy b")

	b, _ = one(func(b *settleBegun) { b.a.put("other", 77, *b.a.entries["y/new"].MTime) }) // the time is not one of its own
	b.wants("other: new copy b", "x: gone delete b", "x/old: gone delete b with x", "y: new copy b", "y/new: new copy b")

	b, _ = one(func(b *settleBegun) {
		b.b.links["y"] = true
		b.b.put("y/", 0, settleTime)
	})
	b.wants("x: gone delete b", "x/old: gone delete b with x", "y: remember", "y/new: new copy b")

	b, _ = one(func(b *settleBegun) { // another disk has come to A, and nobody knows the times of all files on it
		b.job.aIs, b.run.aIs = &identity{Disks: []queue.Disk{{ID: "one"}}}, &identity{Disks: []queue.Disk{{ID: "one"}, {Inside: "usb", ID: "two"}}}
		b.write(func(tx *sql.Tx) error { _, err := tx.Exec("UPDATE jobs SET a_is = ?", packNull(b.job.aIs)); return err })
	})
	b.wants("x: gone delete b", "x/old: gone delete b with x", "y: new copy b", "y/new: new copy b")

	b = settleNew(t, settleMirror) // the folder around the old name has to go for a file
	b.put("k/old", "k/more")
	b.remember()
	b.rename("a", "k/old", "new")
	b.a.drop("k")
	b.put("a:k")
	b.settles()
	b.wants("k: kind copy b", "k/more: gone delete b with k", "k/old: gone delete b with k", "new: new copy b")

	b = settleNew(t, settleMirror)
	b.Files = settleApart{b.files}
	b.put("x/old")
	b.remember()
	b.rename("a", "x/old", "y/new")
	b.a.drop("x")
	b.settles()
	b.wants("x: gone delete b", "x/old: gone delete b with x", "y: new copy b", "y/new: new copy b")
}

// Nor is there a rename from one disk to another.
func TestSettleRenameToAnotherDisk(t *testing.T) {
	for _, disk := range []string{"usb", "elsewhere"} {
		b := settleNew(t, settleMirror)
		b.put("old", "usb/x")
		b.remember()
		b.rename("a", "old", "usb/deep/new")
		b.run.bIs = &identity{Disks: []queue.Disk{{ID: "one"}, {Inside: disk, ID: "two"}}}
		if b.settles(); (b.row("usb/deep/new").group == compare.GroupMoved) != (disk != "usb") {
			t.Errorf("with a disk at %s, the plan is %q", disk, b.plan())
		}
	}
}

// settleApart are files of which no rename can bring one into another folder.
type settleApart struct{ *fakeFiles }

func (settleApart) Meet(thing, folder wire.Location) (one, other wire.Location, ok bool) {
	return thing, folder, false
}

// A side that ignores case has "a.txt". Somebody gives "b.txt" of the other side the name "A.txt" beside it: two names there are one here, so all
// of them are left alone. Above all, b.txt is not deleted: it is the last copy of what is A.txt now.
func TestSettleNamesThatAreOne(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("a.txt", "b.txt")
	b.remember()
	b.rename("a", "b.txt", "A.txt")
	b.settles()
	b.wants("a.txt: left none", "a.txt: left none", "b.txt: left none")
	if e := b.row("a.txt"); !slices.Equal(e.choices, []compare.Choice{compare.ChoiceNothing, compare.ChoiceNever}) {
		t.Errorf("the choices are %q", e.choices)
	}
	if e := b.row("b.txt"); len(e.choices) != 0 || !strings.Contains(e.b.Why, "A.txt") {
		t.Errorf("nobody says why b.txt stays: %+v", e)
	}
}

// The same with a name that the other side cannot have.
func TestSettleNameThatIsRefused(t *testing.T) {
	for _, isAway := range []bool{false, true} { // the server has said it to the look, and does not have to say it again
		b := settleNew(t, settleMirror)
		b.b.names = queue.Names{ShortNames: true}
		b.refuse = func(name string) bool { return name == "nul" }
		b.put("d/file", "d/other")
		b.remember()
		b.rename("a", "d/file", "nul")
		b.a.drop("d")
		b.look()
		b.files.hook = func(call string) error {
			if isAway && strings.HasPrefix(call, "names b:") {
				return wire.Errorf(wire.CodeRemoteError, "it does not say it")
			}
			return nil
		}
		b.again()
		b.wants("d/file: left none", "d/other: gone delete b", "nul: left none")
		if e := b.row("nul"); !slices.Contains(e.choices, compare.ChoiceNever) {
			t.Errorf("the choices are %q", e.choices)
		}
	}
}

// A deletion waits while the file that it can be does not come: somebody has left that out, and takes it in again.
func TestSettleLastCopy(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.Files = settleApart{b.files}
	b.put("x/deep/old", "x/other")
	b.remember()
	b.rename("a", "x/deep/old", "y/new")
	b.a.drop("x")
	b.settles()
	before := b.plan()
	b.chooses(compare.ChoiceLeave, "y/new")
	b.wants("x/deep/old: gone none b", "x/other: gone delete b", "y: new copy b", "y/new: new none b")
	b.chooses(compare.ChoiceDo, "y/new")
	b.wants(before...)
	if e := b.row("x/deep/old"); e.b.Why != "" {
		t.Errorf("a reason has stayed: %q", e.b.Why)
	}

	// The new name is that of a folder in B, and something in that stays.
	b = settleNew(t, settleMirror)
	b.put("x/old", "k/stays", "k/other")
	b.remember()
	b.a.drop("k")
	b.rename("a", "x/old", "k")
	b.settles()
	b.wants("k: kind copy b", "k/other: gone delete b with k", "k/stays: gone delete b with k", "x/old: gone delete b")
	b.chooses(compare.ChoiceLeave, "k/stays")
	b.wants("k: left none", "k/other: gone none b", "k/stays: gone none b", "x/old: gone none b")
	b.chooses(compare.ChoiceDo, "k/stays")
	b.wants("k: kind copy b", "k/other: gone delete b with k", "k/stays: gone delete b with k", "x/old: gone delete b")

	// "d/a" gets the name "d": if each of the two waited for the other, neither would ever come.
	b = settleNew(t, settleMirror)
	b.put("d/a", "d/b")
	b.remember()
	b.rename("a", "d/a", "tmp")
	b.a.drop("d")
	b.rename("a", "tmp", "d")
	b.settles()
	b.wants("d: kind copy b", "d/a: gone delete b with d", "d/b: gone delete b with d")
	b.chooses(compare.ChoiceLeave, "d/b")
	b.wants("d: left none", "d/a: gone none b", "d/b: gone none b")
	b.chooses(compare.ChoiceDo, "d/b")
	b.wants("d: kind copy b", "d/a: gone delete b with d", "d/b: gone delete b with d")
}

// A file whose content comes in the place of an older one, as many programs save, is the last copy of it, too.
func TestSettleLastCopyOfAChangedFile(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("d/report", "d/report.new", "other")
	b.remember()
	b.rename("a", "d/report.new", "d/report")
	b.settles()
	before := b.plan()
	b.wants("d/report: changed copy b", "d/report.new: gone delete b")
	b.chooses(compare.ChoiceLeave, "d/report")
	b.wants("d/report: changed none b", "d/report.new: gone none b")
	if e := b.row("d/report.new"); !strings.Contains(e.b.Why, "the last copy of “d/report”") {
		t.Errorf("the reason is %q", e.b.Why)
	}
	b.chooses(compare.ChoiceDo, "d/report")
	b.wants(before...)
}

// A choice for a single new name can hold back thousands of deletions. Each old row needs only one write, including the reason.
func TestSettleLastCopiesWithOneTrace(t *testing.T) {
	b := settleNew(t, settleMirror)
	old := []string{"first", "second", "third"}
	for _, path := range old {
		lookBoth(b.begun, path, 4096, settleTime)
	}
	b.remember()
	for _, path := range old {
		b.a.drop(path)
	}
	b.a.put("new", 4096, settleTime)
	b.settles()
	before := b.plan()
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TEMP TABLE writes(n INTEGER);
			CREATE TEMP TRIGGER count_writes AFTER UPDATE ON entries WHEN old.grp = 'gone'
			BEGIN INSERT INTO writes VALUES (old.n); END`)
		return err
	})
	for i, choice := range []compare.Choice{compare.ChoiceLeave, compare.ChoiceDo} {
		b.chooses(choice, "new")
		b.write(func(tx *sql.Tx) error {
			var writes int
			err := tx.QueryRow("SELECT count(*) FROM writes").Scan(&writes)
			settleWant(t, "writes to the old rows", writes, (i+1)*len(old))
			return err
		})
		for _, path := range old {
			want := ""
			if choice == compare.ChoiceLeave {
				want = lastCopy + "“new”, which is not copied to this side"
			}
			settleWant(t, path, b.row(path).b.Why, want)
		}
	}
	b.wants(before...)
}

// Thousands of files can have one size and one time, such as the pieces of a data set from an archive, in one folder or in many. A choice for one of them must not compare each with
// each: the queue waits as long. So four times as many files take about four times as long, and not sixteen times.
func TestSettleManyFilesWithOneTrace(t *testing.T) {
	for _, test := range []struct {
		name     string
		inFolder int
		choice   string // of one new file, or of all that are gone
	}{
		{"one file of a large folder", 1_000_000, "UPDATE entries SET choice = 'leave' WHERE grp = 'new' AND key = '7' RETURNING folder"},
		{"all of many folders", 5, "UPDATE entries SET choice = 'leave' WHERE grp = 'gone' RETURNING folder"},
	} {
		takes := func(n int) time.Duration {
			b := settleNew(t, settleMirror)
			for i := range n {
				lookBoth(b.begun, fmt.Sprintf("old/%d/%d", i/test.inFolder, i), 4096, settleTime)
			}
			b.remember()
			b.a.drop("old")
			for i := range n {
				b.a.put(fmt.Sprintf("new/%d/%d", i/test.inFolder, i), 4096, settleTime)
			}
			b.look()
			if err := b.settle(t.Context(), b.run.n); err != nil {
				t.Fatal(err)
			}
			// Time the choice in its transaction. A commit can also checkpoint the log of the look and of the whole plan.
			var took time.Duration
			b.write(func(tx *sql.Tx) error {
				began := time.Now()
				folders, err := list(tx, scanOne[int64], test.choice)
				if err != nil {
					return err
				}
				err = b.resettle(tx, b.run.n, folders[0])
				took = time.Since(began)
				return err
			})
			b.write(func(tx *sql.Tx) error {
				var stay int
				err := tx.QueryRow("SELECT count(*) FROM entries WHERE grp = 'gone' AND kind = 'file' AND step = 'none'").Scan(&stay)
				settleWant(t, "the files that stay", stay, n) // each of them can be the last copy
				return err
			})
			return took
		}
		var few, many time.Duration
		for range 3 { // another program can hold one of them up
			if few, many = takes(1000), takes(4000); many < 8*few {
				break
			}
		}
		t.Logf("%s: %v with 1,000 files and %v with 4,000", test.name, few, many)
		if many >= 8*few {
			t.Errorf("%s: a choice takes %v with 1,000 files and %v with 4,000", test.name, few, many)
		}
	}
}

// More renames than one transaction has. The times of all of them are counted once, and one that another file has too proves nothing in any of them. With
// FILEBRIDGE_JOBS_ROWS=1000000 it says how long that takes.
func TestSettleManyRenames(t *testing.T) {
	n, _ := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_JOBS_ROWS"), "2500"))
	b := settleNew(t, settleMirror)
	at := func(i int) time.Time { return settleTime.Add(time.Duration(i) * time.Millisecond) }
	for i := range n {
		lookBoth(b.begun, fmt.Sprintf("old%d/%d", i/100, i), int64(i+1), at(i))
	}
	lookBoth(b.begun, "other/x", 1_000_000_000, at(n/2))
	b.remember()
	for i := range n {
		if i%100 == 0 {
			b.a.drop(fmt.Sprintf("old%d", i/100))
		}
		b.a.put(fmt.Sprintf("new%d/%d", i/100, i), int64(i+1), at(i))
	}
	b.look()
	began := time.Now()
	if err := b.settle(t.Context(), b.run.n); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d renames: %v to settle", n, time.Since(began))
	b.write(func(tx *sql.Tx) error {
		r, err := scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", b.run.n))
		settleWant(t, "the groups", settleGroups(r), []string{"new b 1", fmt.Sprintf("moved b %d", n-1), "gone b 1"})
		return err
	})
}

// A choice for many entries is one call for each of their folders, in one transaction. The first one settles all of them.
func TestSettleManyChoicesAtOnce(t *testing.T) {
	b := settleMany(t, settleMirror, 100, 40)
	b.a.drop("d3")
	b.settles()
	before, folders := b.plan(), map[int64]bool{}
	choose := func(choice compare.Choice) (calls int) {
		b.write(func(tx *sql.Tx) error {
			changed, err := list(tx, scanOne[int64], "UPDATE entries SET choice = ? WHERE grp = 'gone' RETURNING folder", choice)
			for _, n := range changed {
				folders[n] = true
			}
			for n := range folders {
				var brakes string
				_, err1 := tx.Exec("UPDATE runs SET brakes = '[]'")
				err2 := b.resettle(tx, b.run.n, n)
				err3 := tx.QueryRow("SELECT brakes FROM runs WHERE n = ?", b.run.n).Scan(&brakes)
				if err = errors.Join(err, err1, err2, err3); brakes != "[]" {
					calls++
				}
			}
			return errors.Join(err, b.resettle(tx, b.run.n, 0))
		})
		return calls
	}
	choose(compare.ChoiceLeave)
	settleWant(t, "the groups", settleGroups(b.now()), []string{"gone b 46 without 46"})
	if n := choose(compare.ChoiceDo); n != 1 {
		t.Errorf("the plan was counted %d times, want once", n)
	}
	b.now()
	b.wants(before...)
}

// A server that cannot give a file another folder says so each time. After the first time, the file is copied, and its old name is deleted.
func TestSettleRenameThatIsRefused(t *testing.T) {
	for state, code := range map[string]wire.Code{entryFailed: wire.CodeCannotMove, entryDone: ""} {
		b := settleNew(t, settleMirror)
		b.put("x/old", "y/stays", "x/stays")
		b.remember()
		b.rename("a", "x/old", "y/new")
		b.settles()
		b.wants("y/new: moved move b")
		b.write(func(tx *sql.Tx) error {
			result := queue.Result{State: wire.ItemState(state)}
			if code != "" {
				result.Error = &wire.ErrorPayload{Code: code}
			}
			_, err := tx.Exec("UPDATE entries SET state = ?, result = ? WHERE step = 'move'", state, pack(result))
			return err
		})
		b.begins(wire.ByPerson)
		b.settles()
		if code == "" {
			b.wants("y/new: moved move b")
		} else {
			b.wants("x/old: gone delete b", "y/new: new copy b")
		}
	}
}

// A folder goes as a whole. One file at depth 3 is left out, and taken in again.
func TestSettleFolderThatGoes(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("stays", "old/deep/er/keep", "old/deep/er/go", "old/other/go")
	b.remember()
	b.a.drop("old")
	r := b.settles()
	whole := b.plan()
	b.wants("old: gone delete b", "old/deep: gone delete b with old", "old/deep/er: gone delete b with old", "old/deep/er/go: gone delete b with old", "old/deep/er/keep: gone delete b with old",
		"old/other: gone delete b with old", "old/other/go: gone delete b with old")
	settleWant(t, "the groups", settleGroups(r), []string{"gone b 3"})
	settleWant(t, "the steps", r.numbers.Steps.Total, 1)

	r = b.chooses(compare.ChoiceLeave, "old/deep/er/keep")
	b.wants("old/deep/er/go: gone delete b", "old/deep/er/keep: gone none b", "old/other: gone delete b", "old/other/go: gone delete b with old/other")
	settleWant(t, "the groups", settleGroups(r), []string{"gone b 3 without 1"})
	settleWant(t, "the steps", r.numbers.Steps.Total, 2)
	b.chooses(compare.ChoiceDo, "old/deep/er/keep")
	b.wants(whole...)

	// A folder that somebody leaves out takes everything with it that is in it, but not what was left out before.
	b.chooses(compare.ChoiceLeave, "old/other/go")
	b.chooses(compare.ChoiceLeave, "old/deep")
	for _, path := range []string{"old/deep", "old/deep/er", "old/deep/er/go", "old/deep/er/keep", "old/other/go"} {
		if e := b.row(path); e.choice != compare.ChoiceLeave || e.step != compare.StepNone {
			t.Errorf("%s is not left out: %q, %q", path, e.choice, e.step)
		}
	}
	b.chooses(compare.ChoiceDo, "old/deep/er") // one folder in it goes all the same
	b.wants("old/deep: gone none b", "old/deep/er: gone delete b", "old/deep/er/go: gone delete b with old/deep/er", "old/deep/er/keep: gone delete b with old/deep/er", "old/other/go: gone none b")
	b.chooses(compare.ChoiceDo, "old/deep")
	b.wants("old/deep: gone delete b", "old/deep/er: gone delete b with old/deep", "old/deep/er/go: gone delete b with old/deep", "old/deep/er/keep: gone delete b with old/deep", "old/other/go: gone none b")
	b.chooses(compare.ChoiceDo, "old/other/go")
	b.wants(whole...)

	// Taken in again, a folder does not take in one in it that was left out by itself.
	b.begins(wire.ByPerson)
	b.put("a:fresh/one", "a:fresh/sub/two")
	b.a.put("old/", 0, settleTime)
	b.a.put("old/deep/er/keep", *b.b.entries["old/deep/er/keep"].Size, *b.b.entries["old/deep/er/keep"].MTime)
	b.a.put("old/deep/er/go", *b.b.entries["old/deep/er/go"].Size, *b.b.entries["old/deep/er/go"].MTime)
	b.a.put("old/other/go", *b.b.entries["old/other/go"].Size, *b.b.entries["old/other/go"].MTime)
	b.settles()
	b.chooses(compare.ChoiceLeave, "fresh/sub", "fresh")
	b.chooses(compare.ChoiceDo, "fresh")
	b.wants("fresh: new copy b", "fresh/one: new copy b", "fresh/sub: new none b", "fresh/sub/two: new none b with fresh/sub")
}

// What a rule leaves out, what cannot be read and what a list lacks keeps the folder, and the rest goes one by one. A new folder is made for what
// comes into it, also if somebody has left the folder out.
func TestSettleFolderThatStays(t *testing.T) {
	b := settleNew(t, asked{Mode: wire.ModeMirror, LeaveOut: []string{"*.tmp"}})
	b.put("rule/x", "rule/sub/y", "closed/in/x", "closed/z", "new/keep")
	b.remember()
	b.put("b:rule/x.tmp", "a:fresh/one", "a:fresh/two")
	for _, name := range []string{"rule", "closed"} {
		b.a.drop(name)
	}
	b.b.list["closed/in"] = func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteDenied, "closed") }
	b.settles()
	b.wants("closed/z: gone delete b", "fresh: new copy b", "fresh/one: new copy b", "fresh/two: new copy b", "rule/sub: gone delete b", "rule/sub/y: gone delete b with rule/sub", "rule/x: gone delete b")
	b.chooses(compare.ChoiceLeave, "fresh")
	b.chooses(compare.ChoiceDo, "fresh/two")
	b.wants("closed/z: gone delete b", "fresh: new copy b", "fresh/one: new none b with fresh", "fresh/two: new copy b", "rule/sub: gone delete b", "rule/sub/y: gone delete b with rule/sub", "rule/x: gone delete b")
}

// A file has the place of a folder in A. As long as something in the folder stays, the file cannot come and nothing in the folder goes.
func TestSettleFileAgainstFolder(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("k/one", "k/sub/two", "k/sub/three")
	b.remember()
	b.a.drop("k")
	b.put("a:k")
	b.settles()
	whole := b.plan()
	b.wants("k: kind copy b", "k/one: gone delete b with k", "k/sub: gone delete b with k", "k/sub/three: gone delete b with k", "k/sub/two: gone delete b with k")
	b.chooses(compare.ChoiceLeave, "k/sub/two")
	b.wants("k: left none", "k/one: gone none b", "k/sub/three: gone none b", "k/sub/two: gone none b")
	if e := b.row("k"); !strings.Contains(e.a.Why, "stays") {
		t.Errorf("nobody says why: %+v", e)
	}
	b.chooses(compare.ChoiceDo, "k/sub/two")
	b.wants(whole...)
	b.chooses(compare.ChoiceLeave, "k")
	for _, e := range b.rows() {
		if e.choice != compare.ChoiceLeave || e.step != compare.StepNone {
			t.Errorf("%s is not left: %q, %q", e.path, e.choice, e.step)
		}
	}
	b.chooses(compare.ChoiceDo, "k")
	b.wants(whole...)

	// The other way round, in the mode copy: the files in a folder of A wait until somebody lets the file go that is in their way.
	b = settleNew(t, asked{Mode: wire.ModeCopy})
	b.put("b:k", "a:k/one")
	b.settles()
	b.wants("k: kind none", "k/one: new none b")
	b.chooses(compare.ChoiceDo, "k")
	b.wants("k: kind copy b", "k/one: new copy b")
	b.chooses(compare.ChoiceNothing, "k")
	b.wants("k: kind none", "k/one: new none b")
}

// Somebody has once left something like this. It stays, with the folder around it, until one of the sides changes.
func TestSettleLeftLikeThis(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("f/one", "f/two", "differs")
	b.remember()
	b.edit("b", "differs")
	b.write(func(tx *sql.Tx) error {
		at := func(side *fakeServer, path string) compare.Print { return settlePrint(side.entries[path]) }
		lines, err := readLines(tx, b.job.n, b.key("f"), b.key)
		lines[b.key("one")] = compare.Line{Kind: wire.File, NameA: []byte("one"), B: at(b.b, "f/one"), Left: true, OnlyB: true}
		err = errors.Join(err, writeLines(tx, b.job.n, b.key("f"), lines))
		top, err2 := readLines(tx, b.job.n, "", b.key)
		top[b.key("differs")] = compare.Line{Kind: wire.File, NameA: []byte("differs"), A: at(b.a, "differs"), B: at(b.b, "differs"), Left: true}
		return errors.Join(err, err2, writeLines(tx, b.job.n, "", top))
	})
	b.a.drop("f")
	b.settles()
	b.wants("f/two: gone delete b")
	b.begins(wire.ByPerson)
	b.edit("b", "f/one")
	b.edit("a", "differs")
	b.edit("a", "differs")
	b.settles()
	b.wants("differs: changed copy b", "f: gone delete b", "f/one: only_there delete b with f", "f/two: gone delete b with f")
}

// The same with a file against a folder: nobody has a row for the two, and what is new in the folder since then neither comes nor goes.
func TestSettleFolderLeftBesideAFile(t *testing.T) {
	for side, other := range map[string]string{"a": "b", "b": "a"} {
		b := settleNew(t, settleMirror)
		b.put(side+":k/one", side+":k/sub/two", other+":k")
		line := compare.Line{Kind: wire.Folder, NameA: []byte("k"), KindB: wire.File, B: settlePrint(b.b.entries["k"]), Left: true}
		if side == "b" {
			line = compare.Line{Kind: wire.File, NameA: []byte("k"), KindB: wire.Folder, A: settlePrint(b.a.entries["k"]), Left: true}
		}
		b.write(func(tx *sql.Tx) error { return writeLines(tx, b.job.n, "", map[string]compare.Line{b.key("k"): line}) })
		b.settles()
		for _, e := range b.rows() {
			if e.step != compare.StepNone {
				t.Errorf("%s at %s has the step %s", e.path, side, e.step)
			}
		}
		b.chooses(compare.ChoiceDo, "k/one")
		if e := b.row("k/one"); e.step != compare.StepNone || e.choice != compare.ChoiceNothing {
			t.Errorf("%s at %s has the step %s", e.path, side, e.step)
		}
	}
}

// Behind a link nothing is deleted, replaced or renamed. The link is found from the top, and what is below it is not asked for any more.
func TestSettleLinks(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("current/deep/gone", "current/deep/changed", "real/gone", "real/sub/gone", "real/stays", "unknown/gone")
	b.remember()
	for _, path := range []string{"current/deep/gone", "real/gone", "real/sub", "unknown/gone"} {
		b.a.drop(path)
	}
	b.edit("a", "current/deep/changed")
	b.put("a:current/new")
	b.b.links["current"] = true
	b.files.hook = func(call string) error {
		if call == "is link b:unknown" {
			return wire.Errorf(wire.CodeRemoteError, "it cannot tell")
		}
		return nil
	}
	b.settles()
	b.wants("current/deep/changed: left none", "current/deep/gone: left none", "current/new: new copy b", "real/gone: gone delete b", "real/sub: gone delete b", "real/sub/gone: gone delete b with real/sub",
		"unknown/gone: left none")
	if e := b.row("current/deep/gone"); !strings.Contains(e.b.Why, "current") || len(e.choices) > 0 {
		t.Errorf("got %+v", e)
	}
	if slices.Contains(b.files.calls, "is link b:current/deep") {
		t.Errorf("the calls are %q", b.files.calls)
	}
}

// settleByName are files of which a server says only by the name of something in a folder whether that is a link, as some versions of Samba do.
type settleByName struct{ *fakeFiles }

func (f settleByName) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	_, err := f.Look(ctx, wire.Location{Connection: at.Connection, Path: joined(at.Path, child)})
	if err != nil {
		return false, err
	}
	is, err := f.fakeFiles.IsLink(ctx, at, child)
	return is && child != "", err
}

// So the question has the name of something that is still there, and not of what is gone at this side.
func TestSettleLinksByWhatIsInThem(t *testing.T) {
	for _, proves := range []bool{true, false} {
		b := settleNew(t, settleMirror)
		b.Files = settleByName{b.files}
		b.b.facts.Proves = proves
		b.put("current/a", "current/x")
		b.remember()
		b.b.drop("current/a")
		b.a.drop("current/x")
		b.b.links["current"] = true
		b.settles()
		b.wants("current/a: returns copy b", "current/x: left none")
	}
}

// If a server does not answer whether a folder is a link, a changed file in it does not come, in this run and perhaps in no other one. Then the run is not
// "done". That is no quality of the file, as it is one to be behind a link. And nobody has to know where the side itself is at the server.
func TestSettleLinksWithoutAnAnswer(t *testing.T) {
	for _, isTold := range []bool{true, false} {
		b := settleNew(t, settleMirror)
		b.write(func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE jobs SET b_path = 'srv/backup' WHERE n = ?", b.job.n)
			return err
		})
		b.job.b.Path = "srv/backup"
		b.b.put("srv/backup", 0, settleTime)
		b.b.entries["srv/backup"] = wire.Entry{Name: "backup", Path: "srv/backup", Kind: wire.Folder}
		b.put("a:d/x", "a:d/y")
		for path, size := range map[string]int64{"srv/backup/d/x": 1, "srv/backup/d/y": 2} {
			b.b.put(path, size, settleTime)
		}
		b.b.links["srv/backup/d"] = isTold
		b.files.hook = func(call string) error {
			if call == "is link b:srv/backup/d" && !isTold {
				return wire.Errorf(wire.CodeRemoteDenied, "you may not")
			}
			return nil
		}
		b.settles()
		b.wants("d: remember", "d/x: left none", "d/y: left none")
		if why := b.row("d/x").b.Why; !strings.Contains(why, "“d”") {
			t.Errorf("the reason is %q", why)
		}
		b.write(func(tx *sql.Tx) error {
			r, _, err := findRun(tx, "n = ?", b.run.n)
			if err == nil {
				err = b.endRun(tx, r, "", nil)
			}
			return err
		})
		want := map[bool]string{true: "done 0", false: "needs_you 2"}[isTold]
		b.write(func(tx *sql.Tx) error {
			r, _, err := findRun(tx, "n = ?", b.run.n)
			settleWant(t, "the end", fmt.Sprint(r.result, " ", r.numbers.NeedsYou), want)
			return err
		})
	}
}

// In the mode copy, nobody can choose anything about what only B has. But a file can get another name there, and a folder can make room for a file. Neither
// happens behind a link, also if the folder with the new name is not there yet.
func TestSettleLinksWithoutDeletions(t *testing.T) {
	for _, mode := range []wire.Mode{wire.ModeCopy, wire.ModeMirror} {
		b := settleNew(t, asked{Mode: mode})
		b.put("current/x", "current/stays", "here/y", "here/stays", "k/deep/z")
		b.remember()
		b.rename("a", "current/x", "here/x")
		b.rename("a", "here/y", "current/new/deep/y")
		b.a.drop("k")
		b.put("a:k")
		b.b.links["current"], b.b.links["k"] = true, true
		b.settles()
		for path, want := range map[string]string{"here/x": "new copy", "current/new/deep/y": "new copy", "k": "left none", "k/deep/z": "left none"} {
			if e := b.row(path); fmt.Sprintf("%s %s", e.group, e.step) != want || want == "left none" && len(e.choices) > 0 {
				t.Errorf("%s: %s is %s %s, with the choices %q, want %s", mode, path, e.group, e.step, e.choices, want)
			}
		}
	}
}

// settleBuilt are files of which connections have some folders.
type settleBuilt struct {
	*fakeFiles
	on    []string
	asked *int
}

func (f settleBuilt) BuiltOn(places ...wire.Location) (ids []string, err error) {
	*f.asked++
	for _, on := range f.on {
		if slices.ContainsFunc(places, func(p wire.Location) bool { return on == p.Path || strings.HasPrefix(on, p.Path+"/") }) {
			ids = append(ids, "vault")
		}
	}
	return ids, nil
}

// A folder in which a connection has its own stays, and so do those around it. What is beside it goes.
func TestSettleConnectionBuiltOnAFolder(t *testing.T) {
	b, asked := settleNew(t, settleMirror), 0
	for i := range 20 {
		b.put(fmt.Sprintf("%02d/x", i))
	}
	b.put("old/deep/vault/x", "old/other/x", "file", "disk/here/x", "disk/x")
	b.remember()
	for path := range maps.Clone(b.a.entries) {
		if path != "" {
			b.a.drop(path)
		}
	}
	b.put("a:file/x", "a:stays")
	b.Files = settleBuilt{b.files, []string{"old/deep/vault"}, &asked}
	b.run.bIs = &identity{Disks: []queue.Disk{{ID: "one"}, {Inside: "disk/here", ID: "two"}}}
	b.settles()
	got := slices.DeleteFunc(b.plan(), func(text string) bool { return text[0] < 'a' })
	settleWant(t, "the plan", got, []string{"disk: left none", "disk/here: left none", "disk/here/x: gone delete b", "disk/x: gone delete b", "file: kind copy b", "file/x: new copy b",
		"old: left none", "old/deep: left none", "old/deep/vault: left none", "old/deep/vault/x: gone delete b", "old/other: gone delete b", "old/other/x: gone delete b with old/other", "stays: new copy b"})
	if e := b.row("old"); !strings.Contains(e.b.Why, "vault") {
		t.Errorf("got %+v", e)
	}
	if asked > 25 {
		t.Errorf("the store was read %d times", asked)
	}
}

// A run without a person leaves what is not as at the last run.
func TestSettleWithoutAPerson(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("gone", "changed", "theirs", "k/known")
	b.remember()
	b.a.drop("gone")
	b.edit("a", "changed")
	b.edit("b", "theirs")
	b.put("b:only/x", "a:new", "b:k/more")
	b.a.drop("k")
	b.put("a:k")
	b.b.entries["k"] = wire.Entry{Name: "k", Path: "k", Kind: wire.Folder}
	b.begins(wire.ByScript)
	r := b.settles()
	b.wants("changed: changed copy b", "gone: gone delete b", "k: left none", "k/known: gone none b", "k/more: only_there none b", "new: new copy b", "only/x: only_there none b", "theirs: older none b")
	settleWant(t, "the groups", settleGroups(r), []string{"new b 1", "changed b 1", "older b 1 without 1", "gone b 2 without 1", "only_there b 2 without 2", "left 1"})
}

// settleMany makes a job with n files of which some are gone.
func settleMany(t *testing.T, as asked, n, gone int) *settleBegun {
	b := settleNew(t, as)
	for i := range n {
		b.put(fmt.Sprintf("d%d/%d", i%10, i))
	}
	b.remember()
	for i := range gone {
		b.a.drop(fmt.Sprintf("d%d/%d", i%10, i))
	}
	return b
}

// Each brake with its numbers, and one file less with which there is none.
func TestSettleBrakes(t *testing.T) {
	for _, test := range []struct {
		name string
		make func() *settleBegun
		want []string
	}{
		{"none", func() *settleBegun { return settleMany(t, settleMirror, 100, 25) }, nil},
		{"many deleted", func() *settleBegun { return settleMany(t, settleMirror, 100, 26) }, []string{"many_deleted b 26/100"}},
		{"a limit of its own", func() *settleBegun {
			return settleMany(t, asked{Mode: wire.ModeMirror, MayDelete: new(int64(3))}, 100, 4)
		}, []string{"many_deleted b 4/100"}},
		{"empty", func() *settleBegun {
			b := settleMany(t, settleMirror, 12, 12)
			b.put("a:new")
			return b
		}, []string{"empty a 12/12"}},
		{"empty without a memory", func() *settleBegun {
			b := settleNew(t, settleMirror)
			b.put("b:x")
			return b
		}, []string{"empty a 1/0"}},
		{"an empty original that costs nothing", func() *settleBegun {
			b := settleNew(t, asked{Mode: wire.ModeCopy})
			b.put("b:x")
			return b
		}, nil},
		{"no room", func() *settleBegun {
			b := settleNew(t, settleMirror)
			b.a.put("x", 100, settleTime)
			b.b.free = new(int64(99))
			return b
		}, []string{"no_room b 100/99"}},
		{"many replaced", func() *settleBegun {
			b := settleNew(t, settleMirror)
			for i := range 200 {
				b.put(fmt.Sprint(i))
			}
			b.remember()
			for i := range 101 {
				b.edit("a", fmt.Sprint(i))
			}
			return b
		}, []string{"many_replaced b 101/200"}},
		{"went back", func() *settleBegun {
			b := settleNew(t, settleMirror)
			b.put("1", "2", "3", "4", "5", "6", "7")
			b.remember()
			for i := 1; i <= 3; i++ {
				b.a.put(fmt.Sprint(i), int64(i), settleTime.Add(-time.Hour))
			}
			b.edit("a", "4")
			return b
		}, []string{"went_back a 3/4"}},
		{"an emptied folder", func() *settleBegun {
			b := settleNew(t, settleMirror)
			for i := range 12 {
				b.put(fmt.Sprintf("photos/2019/0/%d", i), fmt.Sprintf("other/%d", i), fmt.Sprintf("more/%d", i), fmt.Sprintf("yet/%d", i), fmt.Sprintf("renamed/%d", i))
			}
			b.put("photos/top")
			b.remember()
			for i := range 12 {
				b.a.drop(fmt.Sprintf("photos/2019/0/%d", i))
				b.rename("a", fmt.Sprintf("renamed/%d", i), fmt.Sprintf("elsewhere/%d", i))
			}
			b.put("a:photos/2019/new")
			return b
		}, []string{"emptied_folder a photos/2019 12/12"}},
		{"what a new rule leaves out is not gone", func() *settleBegun {
			b := settleNew(t, asked{Mode: wire.ModeMirror, LeaveOut: []string{"/out", "*.tmp"}})
			for i := range 12 {
				b.put(fmt.Sprintf("out/in/%d", i), fmt.Sprintf("in/%d.tmp", i))
			}
			b.put("x")
			b.remember()
			b.a.drop("x")
			b.put("a:new")
			return b
		}, nil},
		{"an emptied folder with something that a rule leaves out", func() *settleBegun {
			b := settleNew(t, asked{Mode: wire.ModeMirror, LeaveOut: []string{"*.tmp", "skip/"}})
			for i := range 12 {
				b.put(fmt.Sprintf("e/%d", i), fmt.Sprintf("more/%d", i), fmt.Sprintf("e/%d.tmp", i), fmt.Sprintf("e/skip/%d", i))
			}
			b.remember()
			for i := range 12 {
				b.a.drop(fmt.Sprintf("e/%d", i))
			}
			b.put("a:e/new")
			return b
		}, []string{"emptied_folder a e 12/12"}},
		{"a folder that both have emptied", func() *settleBegun {
			b := settleMany(t, settleMirror, 100, 1)
			for i := range 100 {
				b.a.drop(fmt.Sprintf("d1/%d", i))
				b.b.drop(fmt.Sprintf("d1/%d", i))
			}
			return b
		}, nil},
		{"another disk", func() *settleBegun {
			b := settleNew(t, settleMirror)
			b.put("usb/x", "y")
			b.remember()
			b.a.drop("usb/x")
			is := func(id string) *identity { return &identity{Disks: []queue.Disk{{ID: "one"}, {Inside: "usb", ID: id}}} }
			b.job.aIs, b.run.aIs = is("two"), is("three")
			b.write(func(tx *sql.Tx) error {
				_, err := tx.Exec("UPDATE jobs SET a_is = ?", packNull(b.job.aIs))
				return err
			})
			return b
		}, []string{"other_side a usb 1/0"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := test.make()
			b.T = t
			r := b.settles()
			settleWant(t, "the brakes", settleBrakes(r), test.want)
			held := slices.DeleteFunc(slices.Clone(r.brakes), func(b answered) bool { return b.Kind == wire.BrakeNoRoom || b.Kind == wire.BrakeOtherSide })
			settleWant(t, "what is held", len(b.job.held), len(held))
			// Each of them holds something back, if that is what it is about.
			b.write(func(tx *sql.Tx) error {
				for _, brake := range r.brakes {
					where, args := holdsBack(b.run.n, brake.Brake)
					var n int64
					if err := tx.QueryRow("SELECT count(*) FROM entries WHERE run = ? AND ("+where+")", append([]any{b.run.n}, args...)...).Scan(&n); err != nil || n == 0 {
						t.Errorf("%s holds %d rows: %v", brake.Kind, n, err)
					}
				}
				return nil
			})
		})
	}
}

// What a brake has held back stays held in the next runs, also when the numbers alone would let it go, until nothing of it is left. A plan that
// nobody begins changes nothing in that.
func TestSettleBrakeThatIsHeld(t *testing.T) {
	b := settleMany(t, settleMirror, 100, 30)
	b.begins(wire.BySchedule)
	r := b.settles()
	settleWant(t, "the first run", settleBrakes(r), []string{"many_deleted b 30/100"})
	settleWant(t, "its groups", settleGroups(r), []string{"gone b 30 without 30"})
	for i := range 21 {
		b.put(fmt.Sprintf("a:new/%d", i), fmt.Sprintf("b:new/%d", i))
	}
	b.begins(wire.BySchedule)
	settleWant(t, "with more files", settleBrakes(b.settles()), []string{"many_deleted b 30/121 held"})

	b.begins(wire.ByPerson)
	b.settles()
	var paths []string
	for _, e := range b.rows() {
		if e.group == compare.GroupGone {
			paths = append(paths, e.path)
		}
	}
	settleWant(t, "a person leaves some", settleBrakes(b.chooses(compare.ChoiceLeave, paths[:20]...)), []string{"many_deleted b 10/121 held"})
	settleWant(t, "and all of them", settleBrakes(b.chooses(compare.ChoiceLeave, paths[20:]...)), nil)
	settleWant(t, "what is held", len(b.job.held), 1)

	for i := range 25 { // most are there again
		b.put(fmt.Sprintf("a:d%d/%d", i%10, i))
	}
	b.begins(wire.BySchedule)
	settleWant(t, "with smaller numbers", settleBrakes(b.settles()), []string{"many_deleted b 5/121 held"})
	for i := range 30 {
		b.put(fmt.Sprintf("a:d%d/%d", i%10, i))
	}
	b.begins(wire.BySchedule)
	settleWant(t, "with nothing left", settleBrakes(b.settles()), nil)
	settleWant(t, "what is held at the end", len(b.job.held), 0)

	// Somebody has repaired the files that a program had damaged, and deleted some since. What waits because of that question would not be replaced.
	b = settleNew(t, settleMirror)
	for i := range 200 {
		b.put(fmt.Sprint(i))
	}
	b.remember()
	for i := range 101 {
		b.edit("a", fmt.Sprint(i))
	}
	b.begins(wire.BySchedule)
	settleWant(t, "damaged files", settleBrakes(b.settles()), []string{"many_replaced b 101/200"})
	for i := range 101 {
		b.put(fmt.Sprintf("a:%d", i))
	}
	for i := range 3 {
		b.a.drop(fmt.Sprint(i))
	}
	b.begins(wire.BySchedule)
	settleWant(t, "with only deletions", settleBrakes(b.settles()), []string{"many_replaced b 0/200 held"})

	// If a folder cannot be read, nobody knows whether something is left in there. One that nobody could ever read says nothing.
	b = settleMany(t, settleMirror, 100, 30)
	b.put("secret/x")
	b.begins(wire.BySchedule)
	b.settles()
	for i := range 21 {
		b.put(fmt.Sprintf("a:new/%d", i), fmt.Sprintf("b:new/%d", i))
	}
	denied := func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteDenied, "you may not") }
	for i := range 10 {
		b.a.list[fmt.Sprintf("d%d", i)] = denied
	}
	b.begins(wire.BySchedule)
	settleWant(t, "in a night without these folders", settleBrakes(b.settles()), nil)
	clear(b.a.list)
	b.a.list["secret"] = denied
	b.begins(wire.BySchedule)
	settleWant(t, "in the next one", settleBrakes(b.settles()), []string{"many_deleted b 30/122 held"})
	for i := range 30 {
		b.put(fmt.Sprintf("a:d%d/%d", i%10, i))
	}
	b.begins(wire.BySchedule)
	b.settles()
	settleWant(t, "what is held after that", len(b.job.held), 0)

	// The same in a night in which the lists prove nothing, or in which the server of the target does not say what is a link.
	for _, night := range []string{"no list proves anything", "no answer about links"} {
		b = settleMany(t, settleMirror, 100, 30)
		b.begins(wire.BySchedule)
		b.settles()
		for i := range 21 {
			b.put(fmt.Sprintf("a:new/%d", i), fmt.Sprintf("b:new/%d", i))
		}
		if night == "no answer about links" {
			b.files.hook = func(call string) error {
				if strings.HasPrefix(call, "is link b:") {
					return wire.Errorf(wire.CodeRemoteTimeout, "it does not answer")
				}
				return nil
			}
		} else {
			b.a.facts.Proves = false
		}
		b.begins(wire.BySchedule)
		settleWant(t, night, settleBrakes(b.settles()), nil)
		b.files.hook, b.a.facts.Proves = nil, true
		b.begins(wire.BySchedule)
		settleWant(t, "after that", settleBrakes(b.settles()), []string{"many_deleted b 30/121 held"})
	}

	// The same if the list of the root lacks something. Beside a store, the memory has no lines of folders, so it has nothing about the root.
	b = settleMany(t, settleMirror, 100, 30)
	b.a.facts.IgnoreCase, b.b.facts.Folders = true, false
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM memory WHERE folder = ''")
		return err
	})
	night := func() []string {
		b.begins(wire.BySchedule)
		if err := b.Service.look(t.Context(), b.run.n); err != nil {
			t.Fatal(err)
		}
		return settleBrakes(b.again())
	}
	settleWant(t, "a store", night(), []string{"many_deleted b 30/100"})
	for i := range 21 {
		b.put(fmt.Sprintf("new/%d", i))
	}
	lacks := func(l *wire.Listing) error {
		l.Entries, l.Complete, l.Lost = nil, false, "it has more names than it says"
		return nil
	}
	b.a.list[""], b.b.list[""] = lacks, lacks
	settleWant(t, "in a night without any name", night(), nil)
	clear(b.a.list)
	clear(b.b.list)
	settleWant(t, "in the next one", night(), []string{"many_deleted b 30/121 held"})

	// And if the disk with these files is not there.
	b = settleNew(t, settleMirror)
	b.a.facts.IgnoreCase = true
	b.a.disks = []queue.Disk{{ID: "one"}, {Inside: "usb", ID: "two"}}
	files := func(from, to int) (all []string) {
		for i := from; i < to; i++ {
			all = append(all, fmt.Sprintf("usb/%d", i))
		}
		return all
	}
	b.put(files(0, 100)...)
	night()
	for _, path := range files(0, 30) {
		b.a.drop(path)
	}
	settleWant(t, "on another disk", night(), []string{"many_deleted b 30/100"})
	for i := range 21 {
		b.put(fmt.Sprintf("new/%d", i))
	}
	for _, path := range files(30, 100) {
		b.a.drop(path)
	}
	b.a.disks = b.a.disks[:1]
	settleWant(t, "in a night without the disk", night(), []string{"other_side a usb 0/0"})
	for _, path := range files(30, 100) {
		b.put("a:" + path)
	}
	b.a.disks = append(b.a.disks, queue.Disk{Inside: "usb", ID: "two"})
	settleWant(t, "with the disk again", night(), []string{"many_deleted b 30/121 held"})

	// The side that was empty has everything again, and a new file. That one deletes nothing, so there is nothing to ask.
	b = settleMany(t, settleMirror, 12, 12)
	b.begins(wire.ByPerson)
	settleWant(t, "an empty side", settleBrakes(b.settles()), []string{"empty a 12/12"})
	for i := range 12 {
		b.put(fmt.Sprintf("a:d%d/%d", i%10, i))
	}
	b.put("a:new")
	b.begins(wire.ByPerson)
	settleWant(t, "with all of it again", settleBrakes(b.settles()), nil)
	settleWant(t, "what is held of it", len(b.job.held), 0)
}

// Nothing says which disk this is, and another one of its kind has the same name. If not a single file is there as it was at the last run, a person has to look.
func TestSettleADiskThatNothingTellsFromOthers(t *testing.T) {
	five := []string{"1", "2", "3", "4", "5"}
	in := func(folder string, names ...string) (all []string) {
		for _, name := range names {
			all = append(all, folder+name)
		}
		return all
	}
	root := func(isVague bool) []queue.Disk { return []queue.Disk{{ID: "fuse.s3fs s3fs", Vague: isVague}} }
	usb := func(isVague bool) []queue.Disk {
		return append(root(!isVague), queue.Disk{Inside: "Usb", ID: "xfs /dev/sdb1", Vague: isVague})
	}
	for name, test := range map[string]struct {
		disks              []queue.Disk
		had, changed, gone []string
		want               []string
	}{
		"another disk":                      {root(true), five, in("", "1", "2"), in("", "3", "4", "5"), []string{"other_side a 6/5"}},
		"all of them have changed":          {root(true), five, five, nil, []string{"other_side a 6/5"}},
		"one file is as it was":             {root(true), five, in("", "1", "2"), in("", "3", "4"), nil},
		"nothing changes at the target":     {root(true), five, nil, nil, nil},
		"a disk that the system can name":   {root(false), five, in("", "1", "2"), in("", "3", "4", "5"), nil},
		"too few to say anything":           {root(true), in("", "1", "2"), in("", "1", "2"), nil, nil},
		"a disk in it":                      {usb(true), append(in("Usb/", five...), five...), in("Usb/", "1"), in("Usb/", "2", "3", "4", "5"), []string{"other_side a Usb 5/5"}},
		"only what is on another one stays": {usb(false), append(in("Usb/", five...), five...), five, nil, []string{"other_side a 6/5"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := settleNew(t, settleMirror)
			b.put(test.had...)
			b.remember()
			for _, path := range test.changed {
				b.a.put(path, 4321, lookNoon.Add(time.Hour))
			}
			for _, path := range test.gone {
				b.a.drop(path)
			}
			b.put("a:new")
			b.begins(wire.ByScript)
			b.job.aIs, b.run.aIs = &identity{Disks: test.disks}, &identity{Disks: test.disks}
			b.write(func(tx *sql.Tx) error { _, err := tx.Exec("UPDATE jobs SET a_is = ?", packNull(b.job.aIs)); return err })
			got := slices.DeleteFunc(settleBrakes(b.settles()), func(brake string) bool { return !strings.HasPrefix(brake, wire.BrakeOtherSide) })
			settleWant(t, name, got, test.want)
		})
	}
}

// "Keep them for now" holds everything in each of these folders, also if there are thousands of them, and if a name is not UTF-8: the brakes of a run are
// JSON, and that has another name then.
func TestSettleHoldsAllFolders(t *testing.T) {
	for name, test := range map[string]struct {
		folders int
		name    string
		by      wire.RunBy
	}{
		"many folders":                   {1100, "d%d", wire.ByPerson},
		"many folders, without a person": {1100, "d%d", wire.ByScript},
		"a name that is not UTF-8":       {1, "old/caf\xe9 %d", wire.ByPerson},
	} {
		t.Run(name, func(t *testing.T) {
			b := settleNew(t, asked{Mode: wire.ModeMirror, MayDelete: new(int64(1))})
			var folders []string
			for i := range test.folders {
				folders = append(folders, fmt.Sprintf(test.name, i))
				b.put(folders[i]+"/1", folders[i]+"/2")
			}
			b.put("rest/1", "rest/2", "rest/3", "old/stays")
			b.remember()
			for _, folder := range folders {
				b.a.drop(folder)
				b.put("a:" + folder + "/")
			}
			b.a.drop("rest/3")
			b.begins(test.by)
			b.look()
			if err := b.settle(t.Context(), b.run.n); err != nil {
				t.Fatal(err)
			}
			read := func() (r run) {
				b.write(func(tx *sql.Tx) (err error) {
					r, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", b.run.n))
					return err
				})
				return r
			}
			if test.by == wire.ByPerson {
				b.write(func(tx *sql.Tx) error {
					_, err := tx.Exec("UPDATE runs SET stage = ?, brakes = (SELECT json_group_array(value) FROM json_each(brakes) WHERE value ->> '$.kind' = 'emptied_folder') WHERE n = ?", stageReady, b.run.n)
					return err
				})
				if _, err := b.Start(t.Context(), b.run.id, wire.StartRun{Seen: seenOf(read()), Hold: []string{wire.BrakeEmptiedFolder}}); err != nil {
					t.Fatal(err)
				}
			}
			r := read()
			if want := 2 * int64(test.folders); len(r.numbers.Groups) != 1 || r.numbers.Groups[0].Undone < want {
				t.Errorf("the groups are %q, and %d files have to stay", settleGroups(r), want)
			}
		})
	}
}

// In one plan, a brake goes when somebody has left out so much that its condition is not true any more. It comes back with the choice.
func TestSettleBrakeAndChoices(t *testing.T) {
	b := settleMany(t, settleMirror, 100, 26)
	b.settles()
	first := "d0/0"
	settleWant(t, "one less", settleBrakes(b.chooses(compare.ChoiceLeave, first)), nil)
	settleWant(t, "one more", settleBrakes(b.chooses(compare.ChoiceDo, first)), []string{"many_deleted b 26/100"})
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET brakes = ? WHERE n = ?", packList([]answered{{wire.Brake{Kind: wire.BrakeManyDeleted, Side: "b", Files: 26, Of: 100}, answerHold}}), b.run.n)
		return errors.Join(err, b.resettle(tx, b.run.n, 0))
	})
	r := b.now()
	if r.brakes[0].Answer != answerHold {
		t.Errorf("the answer is gone: %+v", r.brakes)
	}
	settleWant(t, "the groups", settleGroups(r), []string{"gone b 26 without 26"})
	b.chooses(compare.ChoiceLeave, first)
	if r = b.chooses(compare.ChoiceDo, first); r.brakes[0].Answer != "" {
		t.Errorf("an answer counts for a plan that has changed since: %+v", r.brakes)
	}
}

// What runs without a person have deleted since yesterday counts, too.
func TestSettleManySmallRuns(t *testing.T) {
	for by, want := range map[wire.RunBy][]string{wire.BySchedule: {"many_deleted b 13/87"}, wire.ByPerson: nil} { // whoever has seen the first 13 has said yes to them
		b := settleMany(t, settleMirror, 100, 13)
		b.begins(by)
		settleWant(t, "13 files", settleBrakes(b.settles()), nil)
		b.write(func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE entries SET state = 'done' WHERE step = 'delete' AND whole = 0")
			return err
		})
		for i := range 13 {
			b.b.drop(fmt.Sprintf("d%d/%d", i%10, i))
		}
		b.remember()
		for i := range 13 {
			b.a.drop(fmt.Sprintf("d%d/%d", i%10, i+13))
		}
		b.a.drop("d3/13")
		for i := 13; i < 26; i++ {
			b.a.drop(fmt.Sprintf("d%d/%d", i%10, i))
		}
		b.begins(wire.BySchedule)
		settleWant(t, "13 more after a run by "+string(by), settleBrakes(b.settles()), want)
	}
}

// Two files that a list cannot tell apart are asked for one by one where that says more, and nobody is asked twice after a crash.
func TestSettleSingleQuestions(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.b.facts.OneByOne, b.b.facts.KeepsTimes = true, false
	b.put("same", "other", "gone since", "larger since", "sized")
	details := maps.Clone(b.b.entries)
	for path, e := range b.b.entries { // a store shows no time in its lists
		e.MTime = nil
		b.b.entries[path] = e
	}
	b.b.put("sized", 3, settleTime)
	b.Files = settleDetails{b.files, func(path string) (wire.Entry, error) {
		e := details[path]
		switch path {
		case "other":
			e.MTime = new(e.MTime.Add(-time.Hour))
		case "gone since":
			return e, wire.Errorf(wire.CodePathNotFound, "gone")
		case "larger since":
			e.Size = new(*e.Size + 1)
		}
		return e, nil
	}}
	b.settles()
	b.wants("gone since: unclear none", "larger since: unclear none", "other: changed copy b", "same: remember", "sized: changed copy b")
	n := len(b.files.calls)
	b.again()
	if slices.ContainsFunc(b.files.calls[n:], func(call string) bool { return strings.HasPrefix(call, "detail") }) {
		t.Errorf("somebody asks again: %q", b.files.calls[n:])
	}
}

// A disk that keeps only every second second, beside a server that knows the exact time of a single file: 1.5 seconds prove nothing.
func TestSettleSingleQuestionsAndARoughDisk(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.b.facts.OneByOne, b.b.facts.KeepsTimes = true, false
	even := settleTime.Truncate(2 * time.Second)
	for i := range 30 {
		b.a.put(fmt.Sprint(i), 5, even.Add(time.Duration(i)*time.Minute))
		b.b.put(fmt.Sprint(i), 5, even.Add(time.Duration(i)*time.Minute-1500*time.Millisecond))
	}
	details := maps.Clone(b.b.entries)
	for path, e := range b.b.entries {
		e.MTime = nil
		b.b.entries[path] = e
	}
	b.Files = settleDetails{b.files, func(path string) (wire.Entry, error) { return details[path], nil }}
	settleWant(t, "the groups", settleGroups(b.settles()), []string{"unclear 30"})
}

type settleDetails struct {
	*fakeFiles
	detail func(path string) (wire.Entry, error)
}

func (f settleDetails) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if _, err := f.fakeFiles.Detail(ctx, at); err != nil {
		return wire.Entry{}, err
	}
	return f.detail(at.Path)
}

// Settling ends at any point, and goes on to the same plan.
func TestSettleEndsAnywhere(t *testing.T) {
	build := func() *settleBegun {
		b := settleNew(t, settleMirror)
		b.put("x/old", "x/y/z", "d/1", "d/2", "k/a", "k/b", "l/gone", "keep/a", "keep/b")
		b.remember()
		b.rename("a", "x/old", "y/new")
		for _, path := range []string{"x", "d", "k", "l/gone", "keep/a"} {
			b.a.drop(path)
		}
		b.put("a:k", "a:new/1", "b:only/1")
		b.b.links["l"] = true
		return b
	}
	b := build()
	b.settles()
	want := b.plan()
	for end := 1; ; end++ {
		b := build()
		b.look()
		ctx, stop := context.WithCancel(t.Context())
		var calls atomic.Int64
		b.files.hook = func(string) error {
			if calls.Add(1) == int64(end) {
				stop()
			}
			return ctx.Err()
		}
		err := b.settle(ctx, b.run.n)
		if err == nil {
			if stop(); end < 5 {
				t.Errorf("it has asked only %d times", end)
			}
			return
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		b.files.hook = nil
		b.again()
		if !slices.Equal(b.plan(), want) {
			t.Errorf("after the end at call %d, the plan is\n%s\nwant\n%s", end, strings.Join(b.plan(), "\n"), strings.Join(want, "\n"))
		}
	}
}

// With an object store at one side nobody compares folders. One is only made for what comes into it.
func TestSettleStore(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.b.facts.Folders = false
	b.put("f/x", "f/gone", "all/gone")
	b.remember()
	b.write(func(tx *sql.Tx) error { _, err := tx.Exec("DELETE FROM memory WHERE folder = ''"); return err })
	b.a.drop("all")
	b.a.drop("f/gone")
	b.put("a:empty/", "a:new/deep/x")
	b.settles()
	b.wants("all/gone: gone delete b", "f/gone: gone delete b", "new: new copy b", "new/deep: new copy b", "new/deep/x: new copy b")
}

// The two sides have nothing in common, but one has a folder with the name of the other.
func TestSettleOneFolderTooHigh(t *testing.T) {
	for _, mode := range []wire.Mode{wire.ModeMirror, wire.ModeCopy} { // where nobody reads that folder
		for _, proves := range []bool{true, false} { // what is only absent in a list is not there either
			t.Run(fmt.Sprint(mode, " ", proves), func(t *testing.T) { settleOneFolderTooHigh(t, mode, proves) })
		}
	}
}

func settleOneFolderTooHigh(t *testing.T, mode wire.Mode, proves bool) {
	b := settleNew(t, asked{Mode: mode})
	b.a.facts.Proves, b.b.facts.Proves = proves, proves
	b.job.a.Path = "home/Pictures"
	b.write(func(tx *sql.Tx) error { _, err := tx.Exec("UPDATE jobs SET a_path = ?", b.job.a.Path); return err })
	b.put("a:home/Pictures/x", "b:Pictures/x")
	r := b.settles()
	if len(r.notes) != 1 || r.notes[0] != "“all of b” has a folder “Pictures”. Did you mean that one?" {
		t.Errorf("the notes are %q", r.notes)
	}
	b.begins(wire.ByPerson)
	b.put("a:home/Pictures/y", "b:y")
	if r = b.settles(); len(r.notes) != 0 {
		t.Errorf("the notes are %q", r.notes)
	}
}

// FILEBRIDGE_JOBS_ROWS is how many rows TestSettleManyRows has. A million takes some minutes.
func TestSettleManyRows(t *testing.T) {
	n, _ := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_JOBS_ROWS"), "20000"))
	b := settleNew(t, settleMirror)
	const inFolder = 50
	var last int64
	at := compare.Moment{Time: settleTime}
	began := time.Now()
	b.write(func(tx *sql.Tx) error {
		root, err := insertFolder(tx, folder{run: b.run.n, aPath: new(""), bPath: new(""), state: folderRead})
		if err != nil {
			return err
		}
		insert, err := tx.Prepare(insertEntry)
		if err != nil {
			return err
		}
		for i := 0; i < n && err == nil; i++ {
			if i%inFolder == 0 {
				name := fmt.Sprintf("D%d", i/inFolder)
				last, err = insertFolder(tx, folder{run: b.run.n, above: root, depth: 1, path: name, bPath: &name, state: folderRead})
				_, err2 := insert.Exec(entry{run: b.run.n, folder: root, key: name, kind: wire.Folder, a: compare.Found{State: compare.Gone}, b: compare.Found{State: compare.Known, Entry: &compare.Saved{Kind: wire.Folder, Path: []byte(name)}},
					line: &compare.Line{Kind: wire.Folder, NameA: []byte(name)}, state: entryOpen}.values()...)
				err = errors.Join(err, err2)
			}
			name, size := fmt.Sprintf("%d", i), int64(i+1)
			saved := &compare.Saved{Kind: wire.File, Path: fmt.Appendf(nil, "D%d/%s", i/inFolder, name), Size: &size, Time: &at}
			print := compare.Print{Size: &size, Time: &at}
			e := entry{run: b.run.n, folder: last, key: name, kind: wire.File, size: size, a: compare.Found{State: compare.Gone}, b: compare.Found{State: compare.Known, Entry: saved},
				line: &compare.Line{Kind: wire.File, NameA: []byte(name), A: print, B: print}, state: entryOpen}
			_, err2 := insert.Exec(e.values()...)
			err = errors.Join(err, err2)
		}
		_, err2 := tx.Exec("UPDATE runs SET numbers = ? WHERE n = ?", pack(numbers{FactsA: &b.a.facts, FactsB: &b.b.facts, Look: wire.LookProgress{FilesB: int64(n)}}), b.run.n)
		return errors.Join(err, err2, insert.Close())
	})
	written := time.Since(began)
	began = time.Now()
	if err := b.settle(t.Context(), b.run.n); err != nil {
		t.Fatal(err)
	}
	settled := time.Since(began)
	began = time.Now()
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE entries SET choice = 'leave' WHERE folder = ? AND key = ?", last, fmt.Sprint(n-1))
		return errors.Join(err, b.resettle(tx, b.run.n, last))
	})
	chosen := time.Since(began)
	b.write(func(tx *sql.Tx) error {
		r, err := scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", b.run.n))
		settleWant(t, "the groups", settleGroups(r), []string{fmt.Sprintf("gone b %d without 1", n)})
		settleWant(t, "the steps", r.numbers.Steps.Total, int64((n-1)/inFolder+inFolder-1))
		return err
	})
	t.Logf("%d rows: %v to write them, %v to settle, %v for one choice", n, written, settled, chosen)
}

// Random trees, edits and choices. After each choice, what resettle does with one folder is the same as with all of them, the plan agrees with
// itself, and with all choices taken back it is the first plan again.
func TestSettleRandom(t *testing.T) {
	seeds, _ := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_JOBS_SEEDS"), "60"))
	first, _ := strconv.Atoi(os.Getenv("FILEBRIDGE_JOBS_FIRST"))
	met := map[string]int{}
	for seed := first; seed < first+seeds && !t.Failed(); seed++ {
		random := rand.New(rand.NewPCG(uint64(seed), 7))
		mode := []wire.Mode{wire.ModeMirror, wire.ModeMirror, wire.ModeCopy}[random.IntN(3)]
		b := settleNew(t, asked{Mode: mode, LeaveOut: []string{"*.tmp"}})
		if random.IntN(4) == 0 {
			b.Files = settleApart{b.files}
		}
		pick := func(all ...string) string { return all[random.IntN(len(all))] }
		path := func() string {
			path := pick("a", "b", "c")
			for random.IntN(3) > 0 && len(path) < 7 {
				path += "/" + pick("a", "b", "c", "d")
			}
			return path
		}
		size := func() int64 { return int64(1 + random.IntN(4)) } // some have one trace
		put := func(side *fakeServer, path string, size int64, at time.Time) {
			for i := range path { // a file is in the way of a folder
				if path[i] == '/' && side.entries[path[:i]].Kind == wire.File {
					return
				}
			}
			if side.entries[path].Kind != wire.Folder {
				side.put(path, size, at)
			}
		}
		moment := func() time.Time { return settleTime.Add(time.Duration(random.IntN(30)) * time.Hour) }
		for range 12 {
			at, n, when := path(), size(), moment()
			put(b.a, at, n, when)
			put(b.b, at, n, when)
		}
		b.remember()
		for range 1 + random.IntN(12) {
			side := b.a
			if random.IntN(4) == 0 {
				side = b.b
			}
			files := slices.Sorted(maps.Keys(side.entries))[1:]
			if len(files) == 0 {
				continue
			}
			at := pick(files...)
			switch e := side.entries[at]; random.IntN(6) {
			case 0:
				put(side, path(), size(), moment())
			case 1:
				side.drop(at)
			case 2:
				side.drop(at)
				put(side, at, size(), moment())
			case 3, 4:
				if e.Kind == wire.File {
					side.drop(at)
					put(side, path(), *e.Size, *e.MTime)
				}
			case 5:
				put(side, at+".tmp", 1, moment())
			}
		}
		r := b.settles()
		for _, g := range r.numbers.Groups {
			met[g.Group]++
		}
		before := b.plan()
		type choice struct {
			path string
			is   compare.Choice
		}
		var made []choice
		for range 6 {
			var can []settleRow
			for _, e := range b.rows() {
				if len(e.choices) > 0 {
					can = append(can, e)
				}
			}
			if len(can) == 0 {
				break
			}
			e := can[random.IntN(len(can))]
			choices := slices.DeleteFunc(slices.Clone(e.choices), func(c compare.Choice) bool { return c == compare.ChoiceRead })
			made = append(made, choice{e.path, choices[random.IntN(len(choices))]})
			met["choice "+string(made[len(made)-1].is)]++
			r = b.chooses(made[len(made)-1].is, e.path)
			for _, g := range r.numbers.Groups {
				met[g.Group]++
			}
			plan := b.plan()
			b.write(func(tx *sql.Tx) error { return b.resettle(tx, b.run.n, 0) })
			if again := b.now(); !slices.Equal(plan, b.plan()) || !reflect.DeepEqual(again.numbers, r.numbers) || !reflect.DeepEqual(again.brakes, r.brakes) {
				t.Errorf("seed %d, after %q: settled for all folders, the plan is\n\t%s\nand for one\n\t%s", seed, made, strings.Join(b.plan(), "\n\t"), strings.Join(plan, "\n\t"))
			}
			if t.Failed() {
				break
			}
		}
		if t.Failed() {
			t.Fatalf("seed %d, %s, after %q; at first\n\t%s\nnow\n\t%s", seed, mode, made, strings.Join(before, "\n\t"), strings.Join(b.plan(), "\n\t"))
		}
		b.write(func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE entries SET choice = coalesce(choices ->> '$[0]', '') WHERE choice IN ('leave', 'never', 'same') OR choices LIKE '[\"\"%'")
			return errors.Join(err, b.resettle(tx, b.run.n, 0))
		})
		if b.now(); !slices.Equal(before, b.plan()) {
			t.Errorf("seed %d, %s, after %q: with all choices taken back, the plan is\n\t%s\nand was\n\t%s", seed, mode, made, strings.Join(b.plan(), "\n\t"), strings.Join(before, "\n\t"))
		}
	}
	if first == 0 && seeds >= 60 {
		for _, what := range []string{"new", "changed", "moved", "returns", "kind", "gone", "only_there", "left", "choice leave", "choice do", "choice never"} {
			if met[what] == 0 {
				t.Errorf("no world has %q: %v", what, met)
			}
		}
	}
}
