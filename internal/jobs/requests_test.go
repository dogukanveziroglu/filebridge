package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// requestsWant compares the code and the field of an error.
func requestsWant(t *testing.T, what string, err error, code wire.Code, field string) *wire.Error {
	t.Helper()
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != code || field != "" && (e.Details == nil || e.Details.Field != field) {
		t.Errorf("%s: got %v, want %s about %q", what, err, code, field)
		return &wire.Error{Details: &wire.Details{}}
	}
	if e.Details == nil {
		e.Details = &wire.Details{}
	}
	return e
}

// requestsPlan has a plan that waits. Its entries go by their paths.
type requestsPlan struct {
	*servicePlay
	n       map[string]int64
	folders map[string]int64
}

// newRequestsPlan makes a job from Documents to backup/docs, with a folder "old" that only B has and a folder "new" that only A has.
func newRequestsPlan(t *testing.T) *requestsPlan {
	t.Helper()
	p := &requestsPlan{servicePlay: newPlay(t), n: map[string]int64{}, folders: map[string]int64{}}
	p.job.a.Path, p.job.b.Path = "Documents", "backup/docs"
	p.exec("UPDATE jobs SET a_path = ?, b_path = ?", p.job.a.Path, p.job.b.Path)
	p.exec("UPDATE runs SET stage = 'ready'")
	const do, leave, never, read, same, nothing = compare.ChoiceDo, compare.ChoiceLeave, compare.ChoiceNever, compare.ChoiceRead, compare.ChoiceSame, compare.ChoiceNothing
	gone, isNew := []compare.Choice{do, leave}, []compare.Choice{do, leave, never}
	folderAt := func(path string, inA, inB bool) {
		f := folder{run: p.run.n, path: strings.ToLower(path), state: folderRead}
		if above, _, isBelow := cutLast(path); isBelow || path != "" {
			f.above = p.folders[above]
		}
		if inA {
			f.aPath = new(belowRoot("Documents", path))
		}
		if inB {
			f.bPath = new(belowRoot("backup/docs", path))
		}
		write(t, p.DB, func(tx *sql.Tx) (err error) {
			p.folders[path], err = insertFolder(tx, f)
			return err
		})
	}
	add := func(path string, kind wire.EntryKind, group compare.Group, step compare.Step, choices []compare.Choice, whole string, in ...compare.Side) {
		above, name, _ := cutLast(path)
		e := entry{folder: p.folders[above], key: strings.ToLower(name), kind: kind, group: group, step: step, choices: choices, whole: p.n[whole], size: 5}
		if step != compare.StepNone {
			e.to = compare.B
		}
		if len(choices) > 0 {
			e.choice = choices[0]
		}
		for _, side := range in {
			root, found := "Documents", &e.a
			if side == compare.B {
				root, found = "backup/docs", &e.b
			}
			*found = compare.Found{State: compare.New, Entry: compare.Save(wire.Entry{Path: belowRoot(root, path), Kind: kind, Size: new(int64(5))})}
		}
		p.n[path] = p.has(e).n
	}
	folderAt("", true, true)
	add("Old", wire.Folder, compare.GroupGone, compare.StepDelete, gone, "", compare.B)
	add("top.txt", wire.File, compare.GroupChanged, compare.StepCopy, []compare.Choice{do, leave, read}, "", compare.A, compare.B)
	add("new", wire.Folder, compare.GroupNew, compare.StepCopy, isNew, "", compare.A)
	add("unclear", wire.File, compare.GroupUnclear, compare.StepNone, []compare.Choice{nothing, same, leave, do, read}, "", compare.A, compare.B)
	add("link", wire.File, compare.GroupLeft, compare.StepNone, nil, "", compare.A)
	folderAt("Old", false, true)
	add("Old/x", wire.File, compare.GroupGone, compare.StepDelete, gone, "Old", compare.B)
	add("Old/deep", wire.Folder, compare.GroupGone, compare.StepDelete, gone, "Old", compare.B)
	folderAt("Old/deep", false, true)
	add("Old/deep/y", wire.File, compare.GroupOnlyThere, compare.StepDelete, gone, "Old", compare.B)
	folderAt("new", true, false)
	add("new/a*b?.txt", wire.File, compare.GroupNew, compare.StepCopy, isNew, "", compare.A)
	add("new/n", wire.File, compare.GroupNew, compare.StepCopy, isNew, "", compare.A)
	folderAt("old times", true, true) // beside the folder "old", and not in it
	add("old times/z", wire.File, compare.GroupGone, compare.StepDelete, gone, "", compare.B)
	p.log.took()
	// As settling does it: what is in a folder that is left out goes with it, and comes back with it. The rest of that is a question for its own tests.
	p.passesOn = func(tx *sql.Tx, run int64) error {
		for _, path := range []string{"Old", "new", "Old/deep"} {
			all, err := rowsIn(tx, "e.n = ?", p.n[path])
			if err != nil {
				return err
			}
			e := all[0]
			below, args := inFolder(run, e.keyOf())
			query, values := "UPDATE entries AS e SET whole = 0, choice = choices ->> '$[0]' WHERE whole = ? AND choice IN ('leave', 'never') AND ", []any{e.n}
			if e.choice == compare.ChoiceLeave || e.choice == compare.ChoiceNever {
				query = "UPDATE entries AS e SET whole = ?1, choice = iif(?2 = 'never' AND instr(choices, 'never'), 'never', 'leave') WHERE choice NOT IN ('leave', 'never') AND instr(choices, 'leave') AND "
				values = append(values, e.choice)
			}
			if _, err := tx.Exec(query+below, append(values, args...)...); err != nil {
				return err
			}
		}
		return nil
	}
	return p
}

func cutLast(path string) (above, name string, isBelow bool) {
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return "", path, false
	}
	return path[:i], path[i+1:], true
}

func (p *requestsPlan) ids(paths ...string) (ids []string) {
	for _, path := range paths {
		ids = append(ids, fmt.Sprint("e_", p.n[path]))
	}
	return ids
}

// choices returns what is not as it was at the beginning, such as "Old/x=leave".
func (p *requestsPlan) choices() string {
	p.t.Helper()
	page, err := p.Entries(p.t.Context(), p.run.id, Filter{})
	if err != nil {
		p.t.Fatal(err)
	}
	var all []string
	for _, e := range page.Entries {
		if len(e.Choices) > 0 && e.Choice != e.Choices[0] {
			all = append(all, e.Path+"="+e.Choice)
		}
	}
	return strings.Join(all, " ")
}

func requestsTest(t *testing.T, name string, test func(t *testing.T, p *requestsPlan)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { test(t, newRequestsPlan(t)) })
	})
}

// A choice is for exactly what somebody has named. Whoever leaves out a folder leaves out what is in it, and what is left out stays so until somebody says so.
func TestRequestsChoose(t *testing.T) {
	type step struct {
		c     wire.Choose
		of    []string // for ids
		want  string
		calls string // of resettle, by the paths of the folders
	}
	for _, test := range []struct {
		name  string
		steps []step
	}{
		{"one file", []step{{wire.Choose{Choice: "leave"}, []string{"top.txt"}, "top.txt=leave", "/"}, {wire.Choose{Choice: "do"}, []string{"top.txt"}, "", "/"}}},
		{"a folder with all that is in it", []step{
			{wire.Choose{Choice: "leave"}, []string{"Old"}, "Old=leave Old/deep=leave Old/x=leave Old/deep/y=leave", "/"},
			{wire.Choose{Choice: "do"}, []string{"Old"}, "", "/"},
		}},
		{"a file by itself, and then the folder around it", []step{
			{wire.Choose{Choice: "leave"}, []string{"new/n"}, "new/n=leave", "new"},
			{wire.Choose{Choice: "leave"}, []string{"new"}, "new=leave new/a*b?.txt=leave new/n=leave", "/"},
			{wire.Choose{Choice: "do"}, []string{"new"}, "new/n=leave", "/"}, // it stays left out
		}},
		{"a group", []step{
			{wire.Choose{Choice: "leave", Group: "only_there"}, nil, "Old/deep/y=leave", "Old/deep"},
			{wire.Choose{Choice: "leave", Group: "gone", To: "b"}, nil, "Old=leave Old/deep=leave Old/x=leave old times/z=leave Old/deep/y=leave", "Old,old times"},
			// It takes in the group and no more: what somebody has left out by itself is not deleted because of that.
			{wire.Choose{Choice: "do", Group: "gone"}, nil, "Old/deep/y=leave", "Old,old times"},
		}},
		{"a group in a folder", []step{
			{wire.Choose{Choice: "leave", Group: "gone", Folder: "Old"}, nil, "Old/deep=leave Old/x=leave Old/deep/y=leave", "Old"},
		}},
		{"unclear files", []step{
			{wire.Choose{Choice: "same", Group: "unclear"}, nil, "unclear=same", "/"},
			{wire.Choose{Choice: "nothing"}, []string{"unclear"}, "", "/"},
		}},
	} {
		requestsTest(t, test.name, func(t *testing.T, p *requestsPlan) {
			p.exec("UPDATE entries SET whole = 0") // see passesOn
			seen := p.one(p.run.id).Seen
			for i, step := range test.steps {
				if step.of != nil {
					step.c.IDs = p.ids(step.of...)
				}
				r, err := p.Choose(t.Context(), p.run.id, step.c)
				if err != nil || r.State != wire.RunReady || r.Seen == seen || r.Seen == "" {
					t.Fatalf("step %d: got %+v, %v", i, r, err)
				}
				seen = r.Seen
				if got := p.choices(); got != step.want {
					t.Errorf("step %d: the choices are %q, want %q", i, got, step.want)
				}
				var calls []string
				for _, path := range strings.Split(step.calls, ",") {
					calls = append(calls, fmt.Sprint("resettle ", p.folders[strings.TrimPrefix(path, "/")]))
				}
				slices.Sort(calls)
				got := strings.Split(p.log.took(), ", ")
				if slices.Sort(got); !slices.Equal(got, calls) {
					t.Errorf("step %d: %q were settled again, want %q", i, got, calls)
				}
			}
		})
	}
	// To settle a folder takes some milliseconds, and to settle all of them some seconds.
	requestsTest(t, "a group in many folders", func(t *testing.T, p *requestsPlan) {
		p.exec("UPDATE entries SET whole = 0")
		for i := range mostApart {
			e := aCopy("x")
			write(t, p.DB, func(tx *sql.Tx) (err error) {
				e.folder, err = insertFolder(tx, folder{run: p.run.n, above: p.folders[""], path: fmt.Sprint("many ", i), state: folderRead})
				return err
			})
			p.has(e)
		}
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{Group: "new", Choice: "leave"}); err != nil {
			t.Fatal(err)
		}
		if calls := p.log.took(); calls != "resettle 0" {
			t.Errorf("settled were %s", calls)
		}
	})
	requestsTest(t, "what nobody can choose", func(t *testing.T, p *requestsPlan) {
		seen := p.one(p.run.id).Seen
		p.exec("UPDATE entries SET state = 'done' WHERE n = ?", p.n["old times/z"])
		for field, all := range map[string][]wire.Choose{
			"choice": {{IDs: p.ids("Old"), Choice: "never"}, {IDs: p.ids("top.txt", "link"), Choice: "leave"}, {Group: "left", Choice: "leave"}, {Group: "new", Choice: "read"}, {Group: "conflict", Choice: "leave"},
				{Group: "gone", Folder: "old times", Choice: "leave"}, {IDs: p.ids("Old/x", "old times/z"), Choice: "leave"}, {Group: "changed", Choice: "newer"}, {Group: "changed", Choice: ""}},
			"ids":    {{IDs: []string{"e_999"}, Choice: "do"}, {IDs: []string{"5"}, Choice: "do"}, {IDs: []string{"e_x"}, Choice: "do"}},
			"folder": {{Group: "gone", Folder: "Ol", Choice: "leave"}},
		} {
			for _, c := range all {
				_, err := p.Choose(t.Context(), p.run.id, c)
				requestsWant(t, fmt.Sprintf("%+v", c), err, wire.CodeBadRequest, field)
			}
		}
		if got := p.choices(); got != "" || p.one(p.run.id).Seen != seen {
			t.Errorf("something has changed: %q", got)
		}
		// The page shows one box for a folder. If something in it is not left out with it, nobody would see that.
		passesOn := p.passesOn
		p.passesOn = nil
		for _, choice := range []string{"leave", "never"} {
			if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("new"), Choice: choice}); err == nil || p.choices() != "" || p.one(p.run.id).Seen != seen {
				t.Errorf("a folder is left out, and what is in it is not: %v, %q", err, p.choices())
			}
		}
		if j, err := p.Job(t.Context(), p.job.id); err != nil || len(j.LeaveOut) != 0 {
			t.Errorf("the rules are %q, %v", j.LeaveOut, err)
		}
		p.passesOn = passesOn
		p.log.set("resettle", func(context.Context, int64) error { return errors.New("the disk is full") })
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("Old"), Choice: "leave"}); err == nil || p.choices() != "" || p.one(p.run.id).Seen != seen {
			t.Errorf("half of a choice stays: %v, %q", err, p.choices())
		}
		_, err := p.Choose(t.Context(), "r_none", wire.Choose{IDs: p.ids("Old"), Choice: "leave"})
		requestsWant(t, "no run", err, wire.CodeNotFound, "")
		for stage, code := range map[string]wire.Code{stageLooking: wire.CodeChanged, stageSettling: wire.CodeChanged, stageWorking: wire.CodeInUse, stageClosing: wire.CodeInUse, stageEnded: wire.CodeChanged} {
			p.stands(stage)
			_, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("Old"), Choice: "leave"})
			requestsWant(t, stage, err, code, "")
		}
	})
}

// "Never copy this" is a line in the rules of the job, at once, and it goes again if somebody has thought better of it.
func TestRequestsNever(t *testing.T) {
	requestsTest(t, "a file", func(t *testing.T, p *requestsPlan) {
		p.exec("UPDATE jobs SET seen = 1")
		lines := func() []string {
			t.Helper()
			j, err := p.Job(t.Context(), p.job.id)
			if err != nil || !j.Seen {
				t.Errorf("the job is %+v, %v", j, err)
			}
			return j.LeaveOut
		}
		choose := func(choice string, paths ...string) {
			t.Helper()
			if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids(paths...), Choice: choice}); err != nil {
				t.Fatal(err)
			}
		}
		choose("never", "new/a*b?.txt")
		if got := lines(); !slices.Equal(got, []string{`/new/a\*b\?.txt`}) {
			t.Errorf("the rules are %q", got)
		}
		choose("never", "new")
		if got, choices := lines(), p.choices(); !slices.Equal(got, []string{`/new/a\*b\?.txt`, "/new"}) || choices != "new=never new/a*b?.txt=never new/n=never" {
			t.Errorf("the rules are %q, and the choices %q", got, choices)
		}
		for what, c := range map[string]wire.Choose{"one file": {IDs: p.ids("new/n"), Choice: "do"}, "all that is in it": {Group: "new", Folder: "new", Choice: "do"}} {
			_, err := p.Choose(t.Context(), p.run.id, c)
			requestsWant(t, what+" of a folder that is left out for good", err, wire.CodeBadRequest, "choice")
		}
		if got := p.choices(); got != "new=never new/a*b?.txt=never new/n=never" {
			t.Errorf("a refused choice has changed something: %q", got)
		}
		choose("leave", "new") // what was left out for good with it is not any more, and what was so before still is
		if got, choices := lines(), p.choices(); !slices.Equal(got, []string{`/new/a\*b\?.txt`}) || choices != "new=leave new/a*b?.txt=never new/n=leave" {
			t.Errorf("the rules are %q, and the choices %q", got, choices)
		}
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{Group: "new", Choice: "never"}); err != nil {
			t.Fatal(err)
		}
		if got := lines(); !slices.Equal(got, []string{`/new/a\*b\?.txt`, "/new"}) {
			t.Errorf("the rules are %q", got)
		}
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{Group: "new", Choice: "do"}); err != nil {
			t.Fatal(err)
		}
		if got := lines(); len(got) != 0 {
			t.Errorf("the rules are %q", got)
		}
	})
	// All that is in the folder has the choice never, too. Whoever takes the group in again takes in the folder, or it would be copied now and never again.
	requestsTest(t, "a large folder", func(t *testing.T, p *requestsPlan) {
		for i := range 5 * mostNever {
			e := aCopy(fmt.Sprint("many ", i))
			e.folder = p.folders["new"]
			p.has(e)
		}
		p.exec("UPDATE entries SET n = n + 100000 WHERE n = ?", p.n["new"]) // the row of the folder is the last one
		p.n["new"] += 100000
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("new"), Choice: "never"}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{Group: "new", Choice: "do"}); err != nil {
			t.Fatal(err)
		}
		if j, err := p.Job(t.Context(), p.job.id); err != nil || len(j.LeaveOut) != 0 || p.choices() != "" {
			t.Errorf("the rules are %q, %v", j.LeaveOut, err)
		}
	})
	requestsTest(t, "too many", func(t *testing.T, p *requestsPlan) {
		for i := range mostNever {
			e := aCopy(fmt.Sprint("many ", i))
			e.folder = p.folders[""]
			p.has(e)
		}
		_, err := p.Choose(t.Context(), p.run.id, wire.Choose{Group: "new", Choice: "never"})
		requestsWant(t, "more than anybody can read", err, wire.CodeBadRequest, "choice")
		if j, err := p.Job(t.Context(), p.job.id); err != nil || len(j.LeaveOut) != 0 || p.choices() != "" {
			t.Errorf("got %+v, %v", j.LeaveOut, err)
		}
	})
}

// The pattern of a path fits this path, whatever is in it, and is a line that comes back from the database as it went there.
func TestPatternOf(t *testing.T) {
	for _, path := range []string{"a", "docs/drafts", `a*b?c\d`, "**", "**/x", " ", "é", "two\nlines", "p\xff/x", "AC／DC", "[x]", "!no", "a/ b /c"} {
		line := patternOf(path)
		var back []string
		if err := unpack(pack([]string{line}), &back); err != nil {
			t.Fatal(err)
		}
		out, err := compare.Patterns(back, true)
		if err != nil || strings.ContainsAny(line, "\r\n") {
			t.Errorf("%q becomes %q: %v", path, line, err)
			continue
		}
		if out(path, false) != compare.Holds || out(path, true) != compare.Holds || out("x"+path, false) != compare.In || out("x/"+path, false) != compare.In {
			t.Errorf("%q becomes %q, and that fits something else", path, line)
		}
	}
}

// To compare the content goes back to a stage of the loop. Until it has ended nobody can begin the plan, and a choice in between ends the reading of what
// nobody wants to know any more.
func TestRequestsRead(t *testing.T) {
	requestsTest(t, "a choice in between", func(t *testing.T, p *requestsPlan) {
		isRead := make(chan struct{})
		p.log.set("read", func(ctx context.Context, _ int64) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-isRead:
				p.exec("UPDATE entries SET state = 'done', choice = '' WHERE choice = 'read'")
				return nil
			}
		})
		p.begin()
		before := p.one(p.run.id)
		r, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("top.txt", "unclear"), Choice: "read"})
		if err != nil || r.State != wire.RunLooking || r.Seen != "" {
			t.Fatalf("got %+v, %v", r, err)
		}
		synctest.Wait()
		if calls := p.log.took(); !strings.HasSuffix(calls, "read 1") {
			t.Errorf("the calls are %s", calls)
		}
		_, err = p.Start(t.Context(), p.run.id, wire.StartRun{Seen: before.Seen})
		requestsWant(t, "a start while the files are read", err, wire.CodeChanged, "")
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("unclear"), Choice: "leave"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if r, calls := p.one(p.run.id), p.log.took(); r.State != wire.RunLooking || !strings.HasSuffix(calls, "read 1") {
			t.Errorf("one file is still to be read: %+v, %s", r, calls)
		}
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("top.txt"), Choice: "do"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		now := p.one(p.run.id)
		if calls := p.log.took(); now.State != wire.RunReady || strings.Contains(calls, "read") {
			t.Errorf("nobody wants to know anything any more: %+v, %s", now, calls)
		}
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{Group: "changed", Choice: "read"}); err != nil {
			t.Fatal(err)
		}
		chosen := p.row().choices
		close(isRead)
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunReady || p.row().choices != chosen+1 {
			t.Errorf("after the reading, the plan is another one: %+v", r)
		}
		p.end()
	})
	requestsTest(t, "the loop is awake in the middle of a choice", func(t *testing.T, p *requestsPlan) {
		p.log.set("read", serviceWaits)
		p.begin()
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("top.txt", "unclear"), Choice: "read"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		p.log.took()
		p.log.set("resettle", func(context.Context, int64) error {
			p.goOn(p.run.n)
			time.Sleep(time.Second)
			if calls := p.log.took(); strings.Contains(calls, "read") {
				t.Errorf("a file is read while somebody changes what is read: %s", calls)
			}
			return nil
		})
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("unclear"), Choice: "leave"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if calls := p.log.took(); calls != "read 1" {
			t.Errorf("afterwards: %s", calls)
		}
		p.end()
	})
	requestsTest(t, "a pause", func(t *testing.T, p *requestsPlan) {
		p.log.set("read", serviceWaits)
		p.log.set("work", serviceWaits)
		p.begin()
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("top.txt", "unclear"), Choice: "read"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if r, err := p.Pause(t.Context(), p.run.id); err != nil || r.State != wire.RunPaused {
			t.Fatalf("got %+v, %v", r, err)
		}
		p.log.took()
		if r, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("unclear"), Choice: "leave"}); err != nil || r.State != wire.RunPaused || r.WaitsSince == nil {
			t.Errorf("one file is still to be read, but not now: %+v, %v", r, err)
		}
		r, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("top.txt"), Choice: "do"})
		if err != nil || r.State != wire.RunReady {
			t.Fatalf("got %+v, %v", r, err)
		}
		if _, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: r.Seen}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if r, calls := p.one(p.run.id), p.log.took(); r.State != wire.RunWorking || r.Reason != nil || calls != "resettle 1, resettle 1, work 1" {
			t.Errorf("after the start it is %+v, %s", r, calls)
		}
		p.end()
	})
	requestsTest(t, "a server that does not answer", func(t *testing.T, p *requestsPlan) {
		answers := make(chan struct{})
		p.log.set("read", func(context.Context, int64) error { <-answers; return nil })
		p.begin()
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("top.txt"), Choice: "read"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		_, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("top.txt"), Choice: "do"})
		requestsWant(t, "a choice", err, wire.CodeInUse, "")
		close(answers)
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunReady {
			t.Errorf("got %+v", r)
		}
		p.end()
	})
}

// Nothing begins without somebody who has seen exactly this plan, and who has said something about each brake.
func TestRequestsStart(t *testing.T) {
	many := wire.Brake{Kind: wire.BrakeManyDeleted, Side: "b", Files: 30, Of: 40}
	empty := wire.Brake{Kind: wire.BrakeEmpty, Side: "a", Files: 30}
	inFolder := wire.Brake{Kind: wire.BrakeEmptiedFolder, Side: "a", Folder: "x", Files: 12, Of: 12}
	other := wire.Brake{Kind: wire.BrakeManyDeleted, Side: "a", Held: true}
	requestsTest(t, "brakes", func(t *testing.T, p *requestsPlan) {
		p.log.set("work", serviceWaits)
		p.exec("UPDATE runs SET brakes = ?", packList([]answered{{Brake: many}, {Brake: empty}, {Brake: inFolder}}))
		p.exec("UPDATE jobs SET held = ?", packList([]wire.Brake{many, inFolder, other}))
		p.begin()
		seen := p.one(p.run.id).Seen
		for _, test := range []struct {
			c    wire.StartRun
			open []wire.Brake
		}{
			{wire.StartRun{Seen: seen}, []wire.Brake{many, empty, inFolder}},
			{wire.StartRun{Seen: seen, Accept: []string{wire.BrakeEmpty}}, []wire.Brake{many, inFolder}},
			{wire.StartRun{Seen: seen, Accept: []string{wire.BrakeManyDeleted}, Hold: []string{wire.BrakeEmptiedFolder}}, []wire.Brake{empty}},
		} {
			_, err := p.Start(t.Context(), p.run.id, test.c)
			if e := requestsWant(t, fmt.Sprintf("%+v", test.c), err, wire.CodeNeedsAnswer, ""); !slices.Equal(e.Details.Brakes, test.open) {
				t.Errorf("open are %+v, want %+v", e.Details.Brakes, test.open)
			}
		}
		_, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seen, Accept: []string{wire.BrakeManyDeleted, wire.BrakeEmpty, wire.BrakeNoRoom}, Hold: []string{wire.BrakeEmptiedFolder}})
		requestsWant(t, "an answer in advance", err, wire.CodeBadRequest, "accept")
		_, err = p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seen, Accept: []string{wire.BrakeManyDeleted, wire.BrakeEmptiedFolder}, Hold: []string{wire.BrakeEmpty}})
		requestsWant(t, "a brake for the whole run is held", err, wire.CodeBadRequest, "hold")
		if r := p.row(); r.stage != stageReady || r.brakes[0].Answer != "" {
			t.Fatalf("the run is %+v", r)
		}
		r, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seen, Accept: []string{wire.BrakeManyDeleted, wire.BrakeEmpty}, Hold: []string{wire.BrakeEmptiedFolder}})
		if err != nil || r.State != wire.RunWorking {
			t.Fatalf("got %+v, %v", r, err)
		}
		var answers []string
		for _, b := range p.row().brakes {
			answers = append(answers, b.Answer)
		}
		var j job
		write(t, p.DB, func(tx *sql.Tx) (err error) {
			j, err = findJob(tx, "n = ?", p.job.n)
			return err
		})
		// What was accepted is not held any more, and that of the other side is.
		if !slices.Equal(answers, []string{answerAccept, answerAccept, answerHold}) || !slices.Equal(j.held, []wire.Brake{inFolder, other}) || !j.seen {
			t.Errorf("the answers are %q, and held are %+v", answers, j.held)
		}
		// Whoever presses the button twice has begun it once.
		synctest.Wait()
		p.log.took()
		if r, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seen}); err != nil || r.State != wire.RunWorking || p.log.took() != "" {
			t.Errorf("the second time: %+v, %v", r, err)
		}
		p.end()
	})
	// A version of this program has left plans that were paused while files were read, and ready after that.
	requestsTest(t, "a plan that counts as paused", func(t *testing.T, p *requestsPlan) {
		p.log.set("work", serviceWaits)
		p.exec("UPDATE runs SET paused = 1, waits_since = 5")
		p.begin()
		if _, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: p.one(p.run.id).Seen}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunWorking || p.log.took() != "work 1" {
			t.Errorf("got %+v", r)
		}
		p.end()
	})
	requestsTest(t, "another plan", func(t *testing.T, p *requestsPlan) {
		p.begin()
		seen := p.one(p.run.id).Seen
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("top.txt"), Choice: "leave"}); err != nil {
			t.Fatal(err)
		}
		for _, seen := range []string{seen, "", "x", strings.ToUpper(seen)} {
			_, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seen})
			requestsWant(t, seen, err, wire.CodeChanged, "")
		}
		for stage, code := range map[string]wire.Code{stageLooking: wire.CodeChanged, stageSettling: wire.CodeChanged, stageClosing: wire.CodeInUse, stageEnded: wire.CodeChanged} {
			p.stands(stage)
			_, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seenOf(p.row())})
			requestsWant(t, stage, err, code, "")
		}
		p.end()
	})
	// The plan does what it says, also if the job was changed since. But then nobody has begun the job as it is now.
	for _, change := range []struct {
		wire.JobChange
		isSeen bool
	}{{wire.JobChange{Name: wire.Set("Other"), LeaveOut: wire.Set([]string{"*.tmp"})}, true}, {wire.JobChange{Mode: wire.Set(wire.ModeCopy)}, false}} {
		requestsTest(t, fmt.Sprint("a job that has changed, ", change.isSeen), func(t *testing.T, p *requestsPlan) {
			p.begin()
			seen := p.one(p.run.id).Seen
			if j, err := p.Change(t.Context(), p.job.id, change.JobChange); err != nil || j.Seen || j.LastRun.State != wire.RunReady {
				t.Fatalf("got %+v, %v", j, err)
			}
			if _, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seen}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if j, err := p.Job(t.Context(), p.job.id); err != nil || j.Seen != change.isSeen {
				t.Errorf("got %+v, %v", j, err)
			}
			p.end()
		})
	}
	// Meanwhile somebody can have made an encrypted folder of B, or mounted a server in it.
	requestsTest(t, "a side that cannot be one any more", func(t *testing.T, p *requestsPlan) {
		p.begin()
		seen := p.one(p.run.id).Seen
		p.files.hook = func(call string) error {
			if call == "may be side true b:backup/docs" {
				return wire.Errorf(wire.CodeBadRequest, "it is encrypted")
			}
			return nil
		}
		both := func(what string) {
			t.Helper()
			_, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seen})
			requestsWant(t, "a start, "+what, err, wire.CodeBadRequest, "b")
			_, err = p.Compare(t.Context(), p.job.id, false)
			requestsWant(t, "a look, "+what, err, wire.CodeBadRequest, "b")
		}
		both("an encrypted folder")
		p.files.hook = nil
		files := p.Files
		p.Files = serviceCovers{p.files, func(at wire.Location) []wire.Location {
			return []wire.Location{{Connection: "a", Path: at.Path}, {Connection: "a", Path: "Documents"}}
		}}
		both("a connection that leads to the other side")
		p.Files = files
		if _, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: seen}); err != nil {
			t.Error(err)
		}
		synctest.Wait()
		p.end()
	})
}

// A run without a person goes on by itself. What a brake holds back it leaves, one for the whole run stops it, and the job stays as unseen as it was.
func TestRequestsCompareUnseen(t *testing.T) {
	requestsTest(t, "with a brake for a part", func(t *testing.T, p *requestsPlan) {
		p.begin()
		p.log.set("settle", func(_ context.Context, run int64) error {
			p.exec("UPDATE runs SET brakes = ? WHERE n = ?", packList([]answered{{Brake: wire.Brake{Kind: wire.BrakeManyDeleted, Side: "b"}}, {Brake: wire.Brake{Kind: wire.BrakeOtherSide, Side: "b", Folder: "usb"}}}), run)
			p.exec("UPDATE entries SET run = ?", run)
			p.exec("UPDATE folders SET run = ?", run)
			return nil
		})
		p.log.set("work", func(context.Context, int64) error {
			p.exec("UPDATE entries SET state = 'done' WHERE grp IN ('new', 'changed')")
			p.exec("UPDATE entries SET state = 'left', choice = 'leave' WHERE n = ?", p.n["new/n"]) // somebody wants it so
			return nil
		})
		r, err := p.Compare(t.Context(), p.job.id, true)
		if err != nil || r.By != wire.ByScript || r.ID == p.run.id {
			t.Fatalf("got %+v, %v", r, err)
		}
		synctest.Wait()
		if old := p.one(p.run.id); old.Result != wire.ResultCancelled {
			t.Errorf("the plan that was there is %+v", old)
		}
		r = p.one(r.ID)
		if calls := p.log.took(); calls != "look 2, settle 2, work 2, remember 2" || r.Result != wire.ResultNeedsYou {
			t.Errorf("got %s, %+v", calls, r)
		}
		row, err := p.runNow(t.Context(), r.ID)
		if err != nil || row.brakes[0].Answer != answerHold || row.brakes[1].Answer != answerHold {
			t.Errorf("the brakes are %+v, %v", row.brakes, err)
		}
		j, err := p.Job(t.Context(), p.job.id)
		// "Old" as a whole, "old times/z", and the unclear file. The link is nothing that somebody has to do something about.
		if err != nil || j.Seen || j.NeedsYou != 3 || j.Needs != needsEntries {
			t.Errorf("the job is %+v, %v", j, err)
		}
		p.end()
	})
	for _, kind := range []string{wire.BrakeEmpty, wire.BrakeNoRoom, wire.BrakeOtherSide} {
		requestsTest(t, kind, func(t *testing.T, p *requestsPlan) {
			p.begin()
			p.log.set("settle", func(_ context.Context, run int64) error {
				p.exec("UPDATE runs SET brakes = ? WHERE n = ?", packList([]answered{{Brake: wire.Brake{Kind: kind, Side: "a"}}}), run)
				p.exec("UPDATE entries SET run = ?", run)
				return nil
			})
			r, err := p.Compare(t.Context(), p.job.id, true)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if r = p.one(r.ID); r.Result != wire.ResultStopped || len(r.Brakes) != 1 || p.log.took() != "look 2, settle 2" {
				t.Errorf("got %+v", r)
			}
			if j, err := p.Job(t.Context(), p.job.id); err != nil || j.Needs != needsStopped || j.LastComplete != nil {
				t.Errorf("the job is %+v, %v", j, err)
			}
			p.end()
		})
	}
}

// A comparison without a name has the same two sides again, and gets the options of whoever compares them. A script that is refused has changed nothing: what
// somebody has left out for good in the plan stays, and so does what the comparison may do.
func TestRequestsAddUnseenBesideAPlan(t *testing.T) {
	requestsTest(t, "a comparison without a name", func(t *testing.T, p *requestsPlan) {
		p.log.set("look", serviceWaits)
		p.exec("UPDATE jobs SET name = '', name_key = '' WHERE n = ?", p.job.n)
		p.begin()
		same := wire.NewJob{A: p.job.a, B: p.job.b, Mode: wire.ModeCopy, LeaveOut: []string{"*.tmp"}}
		options := func() string {
			t.Helper()
			j, err := p.Job(t.Context(), p.job.id)
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprint(j.Mode, j.LeaveOut)
		}
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids("new/n"), Choice: "never"}); err != nil {
			t.Fatal(err)
		}
		before := options()
		refused := func(what string, code wire.Code, add func(context.Context, wire.NewJob) (wire.Job, error)) {
			t.Helper()
			_, err := add(t.Context(), same)
			if e := requestsWant(t, what, err, code, ""); e.Details.Run != p.run.id || options() != before {
				t.Errorf("%s: in the way is %q, and the options are %s, before %s", what, e.Details.Run, options(), before)
			}
		}
		refused("a script", wire.CodeNeedsAnswer, p.AddUnseen)
		p.exec("UPDATE runs SET stage = 'working', paused = 1 WHERE n = ?", p.run.n)
		refused("a script beside work that was paused", wire.CodeInUse, p.AddUnseen)
		refused("a person beside work that was paused", wire.CodeInUse, p.Add)
		p.exec("UPDATE runs SET stage = 'ready', paused = 0 WHERE n = ?", p.run.n)
		time.Sleep(chosenStays + time.Hour)
		if j, err := p.AddUnseen(t.Context(), same); err != nil || j.ID != p.job.id || options() != "copy[*.tmp]" {
			t.Errorf("after a day: %+v, %v, %s", j, err, options())
		}
		p.end()
	})
}

// A script comes at night, and somebody has gone through a plan in the evening and not begun it. That work is not thrown away, but the script says why it has
// done nothing. A day after anybody has last touched the plan, it gives way, and only what was left out for good stays so.
func TestRequestsCompareUnseenBesideAPlan(t *testing.T) {
	compare := func(p *requestsPlan, unseen bool) (wire.Run, error) {
		return p.Compare(p.t.Context(), p.job.id, unseen)
	}
	inTheWay := func(t *testing.T, p *requestsPlan, what string) {
		t.Helper()
		_, err := compare(p, true)
		if e := requestsWant(t, what, err, wire.CodeNeedsAnswer, ""); e.Details.Run != p.run.id || p.row().stage == stageEnded {
			t.Errorf("%s: in the way is %q", what, e.Details.Run)
		}
	}
	chooses := func(t *testing.T, p *requestsPlan, choice, path string) {
		t.Helper()
		if _, err := p.Choose(t.Context(), p.run.id, wire.Choose{IDs: p.ids(path), Choice: choice}); err != nil {
			t.Fatal(err)
		}
	}
	requestsTest(t, "a choice", func(t *testing.T, p *requestsPlan) {
		p.log.set("look", serviceWaits)
		p.begin()
		chooses(t, p, "never", "new/n")
		inTheWay(t, p, "at once")
		time.Sleep(chosenStays - time.Hour)
		inTheWay(t, p, "after 23 hours")
		if _, err := p.Entries(t.Context(), p.run.id, Filter{}); err != nil { // somebody goes on with it
			t.Fatal(err)
		}
		time.Sleep(chosenStays - time.Hour)
		inTheWay(t, p, "23 hours after another look")
		time.Sleep(2 * time.Hour)
		r, err := compare(p, true)
		if err != nil || r.By != wire.ByScript || p.one(p.run.id).Result != wire.ResultCancelled {
			t.Errorf("after a day: %+v, %v", r, err)
		}
		if j, err := p.Job(t.Context(), p.job.id); err != nil || !slices.Equal(j.LeaveOut, []string{"/new/n"}) {
			t.Errorf("what was left out for good is %q, %v", j.LeaveOut, err)
		}
		p.end()
	})
	requestsTest(t, "a person", func(t *testing.T, p *requestsPlan) {
		p.log.set("look", serviceWaits)
		p.begin()
		chooses(t, p, "leave", "new/n")
		if _, err := compare(p, false); err != nil {
			t.Errorf("whoever compares again sees that: %v", err)
		}
		p.end()
	})
	requestsTest(t, "only a look", func(t *testing.T, p *requestsPlan) {
		p.log.set("look", serviceWaits)
		p.begin()
		if _, err := p.Entries(t.Context(), p.run.id, Filter{}); err != nil {
			t.Fatal(err)
		}
		if _, err := compare(p, true); err != nil {
			t.Error(err)
		}
		p.end()
	})
	requestsTest(t, "a clock that was a year ahead", func(t *testing.T, p *requestsPlan) {
		p.log.set("look", serviceWaits)
		p.begin()
		chooses(t, p, "leave", "new/n")
		p.exec("UPDATE runs SET touched_at = ?", time.Now().Add(365*24*time.Hour).UnixMilli())
		if _, err := compare(p, true); err != nil {
			t.Error(err)
		}
		p.end()
	})
	requestsTest(t, "a pause while files are read", func(t *testing.T, p *requestsPlan) {
		p.log.set("read", serviceWaits)
		p.begin()
		p.exec("UPDATE runs SET touched_at = 0")
		chooses(t, p, "read", "top.txt")
		synctest.Wait()
		_, err := compare(p, true)
		requestsWant(t, "while they are read", err, wire.CodeInUse, "")
		if _, err := p.Pause(t.Context(), p.run.id); err != nil {
			t.Fatal(err)
		}
		inTheWay(t, p, "after a pause")
		p.end()
	})
}

// Never two runs of one job. A plan gives way to a new look, and a run that has begun does not.
func TestRequestsCompare(t *testing.T) {
	requestsTest(t, "beside another one", func(t *testing.T, p *requestsPlan) {
		p.begin()
		for _, stage := range []string{"look", "work"} {
			p.log.set(stage, serviceWaits)
		}
		r, err := p.Compare(t.Context(), p.job.id, false)
		if err != nil || r.State != wire.RunLooking || r.By != wire.ByPerson {
			t.Fatalf("got %+v, %v", r, err)
		}
		inTheWay := func(what, run string) {
			t.Helper()
			_, err := p.Compare(t.Context(), p.job.id, false)
			if e := requestsWant(t, what, err, wire.CodeInUse, ""); e.Details.Run != run {
				t.Errorf("%s: in the way is %q", what, e.Details.Run)
			}
		}
		inTheWay("a look", r.ID)
		if _, err := p.Pause(t.Context(), r.ID); err != nil {
			t.Fatal(err)
		}
		next, err := p.Compare(t.Context(), p.job.id, false) // nothing has happened yet
		if err != nil || p.one(r.ID).Result != wire.ResultCancelled {
			t.Fatalf("after a paused look: %+v, %v", next, err)
		}
		synctest.Wait()
		p.exec("UPDATE entries SET run = 3")
		p.log.set("look", nil)
		p.Awake()
		synctest.Wait()
		if _, err := p.Start(t.Context(), next.ID, wire.StartRun{Seen: p.one(next.ID).Seen}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		inTheWay("the work", next.ID)
		if _, err := p.Pause(t.Context(), next.ID); err != nil {
			t.Fatal(err)
		}
		inTheWay("work that was paused", next.ID) // what it has done is not in the memory yet
		if _, err := p.Cancel(t.Context(), next.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Compare(t.Context(), p.job.id, false); err != nil {
			t.Error(err)
		}
		_, err = p.Compare(t.Context(), "j_none", false)
		requestsWant(t, "no job", err, wire.CodeNotFound, "")
		p.end()
	})
	// A look that was cancelled can still write something down until its server has answered.
	requestsTest(t, "after a silent server", func(t *testing.T, p *requestsPlan) {
		p.begin()
		answers := make(chan struct{})
		p.log.set("look", func(context.Context, int64) error { <-answers; return nil })
		r, err := p.Compare(t.Context(), p.job.id, false)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if r, err = p.Cancel(t.Context(), r.ID); err != nil || r.Result != wire.ResultCancelled {
			t.Errorf("got %+v, %v", r, err)
		}
		_, err = p.Compare(t.Context(), p.job.id, false)
		if e := requestsWant(t, "another look", err, wire.CodeInUse, ""); strings.Contains(e.Message, "cancel") || !strings.Contains(e.Message, "is ending") {
			t.Errorf("somebody has cancelled it already, and the answer is %q", e.Message)
		}
		err = p.Remove(t.Context(), p.job.id)
		requestsWant(t, "the job goes", err, wire.CodeInUse, "")
		time.AfterFunc(5*time.Second, func() { close(answers) })
		if _, err := p.Compare(t.Context(), p.job.id, false); err != nil {
			t.Error(err)
		}
		p.end()
	})
}

// A field that is missing stays as it is, and null takes it away.
func TestRequestsChange(t *testing.T) {
	requestsTest(t, "fields", func(t *testing.T, p *requestsPlan) {
		p.begin()
		id := p.job.id
		read := func(body string) (c wire.JobChange) {
			t.Helper()
			if err := unpack(body, &c); err != nil {
				t.Fatal(err)
			}
			return c
		}
		p.exec("UPDATE jobs SET seen = 1")
		for _, test := range []struct {
			body   string
			want   func(j *wire.Job)
			isSeen bool
		}{
			{`{}`, func(*wire.Job) {}, true},
			{`{"leave_out":["*.tmp","cache/"]}`, func(j *wire.Job) { j.LeaveOut = []string{"*.tmp", "cache/"} }, true}, // it can delete nothing
			{`{"name":"Photos"}`, func(j *wire.Job) { j.Name = "Photos" }, true},
			{`{"leave_out":["*.tmp"]}`, func(j *wire.Job) { j.LeaveOut = []string{"*.tmp"} }, false},
			{`{"leave_out":null}`, func(j *wire.Job) { j.LeaveOut = nil }, false},
			{`{"may_delete":5}`, func(j *wire.Job) { j.MayDelete = new(int64(5)) }, false},
			{`{"may_delete":4}`, func(j *wire.Job) { j.MayDelete = new(int64(4)) }, true},
			{`{"may_delete":6}`, func(j *wire.Job) { j.MayDelete = new(int64(6)) }, false},
			{`{"may_delete":null}`, func(j *wire.Job) { j.MayDelete = nil }, false},
			{`{"with_system_files":true}`, func(j *wire.Job) { j.WithSystemFiles = true }, false},
			{`{"with_system_files":null}`, func(j *wire.Job) { j.WithSystemFiles = false }, true},
			{`{"mode":"copy"}`, func(j *wire.Job) { j.Mode = wire.ModeCopy }, false},
		} {
			before, err := p.Job(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			p.exec("UPDATE jobs SET seen = 1")
			got, err := p.Change(t.Context(), id, read(test.body))
			want := before
			test.want(&want)
			want.Seen = test.isSeen
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: got\n%+v, %v, want\n%+v", test.body, got, err, want)
			}
		}
		if j, err := p.Job(t.Context(), id); err != nil || j.Mode != wire.ModeCopy || j.LastRun.Mode != wire.ModeMirror {
			t.Errorf("the job and its plan have the modes %q and %q, %v", j.Mode, j.LastRun.Mode, err)
		}
		p.addsPlay("Straße", p.job.a, p.job.b)
		for field, bodies := range map[string][]string{
			"name": {`{"name":null}`, `{"name":""}`, `{"name":" x"}`}, "mode": {`{"mode":null}`, `{"mode":"both"}`}, "leave_out": {`{"leave_out":["/"]}`},
			"schedule": {`{"schedule":{"at":["03:00"]}}`}, "keep": {`{"keep":{"days":30,"versions":3}}`}, "keep_both": {`{"keep_both":true}`}, "may_delete": {`{"may_delete":0}`},
		} {
			for _, body := range bodies {
				_, err := p.Change(t.Context(), id, read(body))
				requestsWant(t, body, err, wire.CodeBadRequest, field)
			}
		}
		_, err := p.Change(t.Context(), id, read(`{"name":"STRAßE"}`))
		requestsWant(t, "a name that is taken", err, wire.CodeExists, "name")
		_, err = p.Change(t.Context(), "j_none", read(`{}`))
		requestsWant(t, "no job", err, wire.CodeNotFound, "")

		p.log.set("look", serviceWaits)
		r, err := p.Compare(t.Context(), id, false)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Change(t.Context(), id, read(`{"name":"X"}`))
		if e := requestsWant(t, "while a run works", err, wire.CodeInUse, ""); e.Details.Run != r.ID {
			t.Errorf("in the way is %q", e.Details.Run)
		}
		p.end()
	})
	requestsTest(t, "the schedule and what is left", func(t *testing.T, p *requestsPlan) {
		for _, paused := range []bool{true, false} {
			if j, err := p.SetPaused(t.Context(), p.job.id, paused); err != nil || j.Paused != paused {
				t.Errorf("got %+v, %v", j, err)
			}
		}
		_, err := p.SetPaused(t.Context(), "j_none", true)
		requestsWant(t, "no job", err, wire.CodeNotFound, "")
		if err := p.Ask(t.Context(), p.job.id, []string{"x"}); err != nil || p.log.took() != "forgetLeft 0" {
			t.Errorf("got %v", err)
		}
		requestsWant(t, "no job", p.Ask(t.Context(), "j_none", nil), wire.CodeNotFound, "")
	})
	then := asked{Mode: wire.ModeMirror, Keep: &wire.Keep{Days: 30, Versions: 3}}
	for i, test := range []struct {
		now  asked
		want bool
	}{
		{then, false}, {asked{Mode: wire.ModeMirror}, false}, {asked{Mode: wire.ModeMirror, Keep: &wire.Keep{Days: 29, Versions: 3}}, true}, {asked{Mode: wire.ModeMirror, Keep: &wire.Keep{Days: 30, Versions: 2}}, true},
		{asked{Mode: wire.ModeMirror, Keep: &wire.Keep{Days: 31, Versions: 3}, Schedule: &wire.Schedule{Every: 5}}, false}, {asked{Mode: wire.ModeMirror, Keep: then.Keep, KeepBoth: true}, true},
	} {
		if got := doesMore(then, test.now); got != test.want {
			t.Errorf("%d: got %v", i, got)
		}
	}
	if !doesMore(asked{Mode: wire.ModeMirror}, then) {
		t.Error("old versions that begin to go are nothing new")
	}
}

// Without a name, it is the comparison of the same two sides again, with its memory. A name belongs to one job.
func TestRequestsAdd(t *testing.T) {
	requestsTest(t, "a comparison", func(t *testing.T, p *requestsPlan) {
		p.begin()
		at := func(connection, path string) wire.Location {
			return wire.Location{Connection: connection, Path: path}
		}
		n := wire.NewJob{A: at("a", "x"), B: at("b", "y"), Mode: wire.ModeCopy}
		first, err := p.Add(t.Context(), n)
		if err != nil || first.Name != "" || first.Seen || first.Mode != wire.ModeCopy || first.LastRun != nil || first.Needs != "" {
			t.Fatalf("got %+v, %v", first, err)
		}
		n.Mode, n.LeaveOut = wire.ModeMirror, []string{"*.tmp"}
		again, err := p.Add(t.Context(), n)
		if err != nil || again.ID != first.ID || again.Mode != wire.ModeMirror || !slices.Equal(again.LeaveOut, n.LeaveOut) {
			t.Errorf("the same two sides: %+v, %v", again, err)
		}
		n.A, n.B = n.B, n.A
		if other, err := p.Add(t.Context(), n); err != nil || other.ID == first.ID {
			t.Errorf("the other way round: %+v, %v", other, err)
		}
		n.A, n.B, n.Name = n.B, n.A, "Photos"
		saved, err := p.Add(t.Context(), n)
		if err != nil || saved.ID == first.ID {
			t.Errorf("a job with a name: %+v, %v", saved, err)
		}
		n.Name = "PHOTOS"
		_, err = p.Add(t.Context(), n)
		requestsWant(t, "the name once more", err, wire.CodeExists, "name")
		n.Name = ""

		p.log.set("look", serviceWaits)
		if _, err := p.Compare(t.Context(), first.ID, false); err != nil {
			t.Fatal(err)
		}
		_, err = p.Add(t.Context(), n)
		requestsWant(t, "while it is at work", err, wire.CodeInUse, "")

		all, err := p.Jobs(t.Context())
		var names []string
		for _, j := range all {
			names = append(names, j.Name)
		}
		if err != nil || !slices.Equal(names, []string{"Job", "Photos", "", ""}) || all[3].ID != first.ID {
			t.Errorf("the jobs are %q, %v", names, err)
		}
		p.end()
	})
	requestsTest(t, "refused", func(t *testing.T, p *requestsPlan) {
		p.files.servers["c"] = newFakeFiles("c").servers["c"]
		p.files.servers["c"].facts.Writes = false
		p.files.servers["d"] = newFakeFiles("d").servers["d"]
		p.files.servers["d"].names.CaseUnknown = true
		p.Files = serviceCovers{p.files, func(at wire.Location) []wire.Location {
			if at.Connection == "a" && strings.HasPrefix(at.Path, "encrypted") {
				return []wire.Location{{Connection: "b", Path: "secret" + strings.TrimPrefix(at.Path, "encrypted")}}
			}
			return []wire.Location{at}
		}}
		at := func(text string) wire.Location {
			connection, path, _ := strings.Cut(text, ":")
			return wire.Location{Connection: connection, Path: path}
		}
		for _, test := range []struct {
			a, b  string
			code  wire.Code
			field string
		}{
			{"a:x", "a:x", wire.CodeBadRequest, "b"},
			{"a:x", "a:x/y", wire.CodeBadRequest, "b"},
			{"a:x/y", "a:x", wire.CodeBadRequest, "b"},
			{"a:", "a:x", wire.CodeBadRequest, "b"},
			{"a:encrypted/x", "b:secret", wire.CodeBadRequest, "b"},
			{"b:secret/x/y", "a:encrypted/x", wire.CodeBadRequest, "b"},
			{"d:Docs", "d:docs", wire.CodeBadRequest, "b"},
			{":x", "b:y", wire.CodeBadRequest, "a"},
			{"a:/x", "b:y", wire.CodeBadRequest, "a"},
			{"a:x", "b:y/", wire.CodeBadRequest, "b"},
			{"a:x", "b:y//z", wire.CodeBadRequest, "b"},
			{"a:x", "c:y", wire.CodeCannotWrite, "b"},
			{"z:x", "b:y", wire.CodeNotFound, "a"},
			{"a:x", "b:y", "", ""},
			{"a:x", "a:xy", "", ""},
			{"a:Docs", "a:docs", "", ""}, // two folders, where names differ in case
			{"c:y", "a:x", "", ""},
			{"a:encrypted/x", "b:other", "", ""},
		} {
			_, err := p.Add(t.Context(), wire.NewJob{A: at(test.a), B: at(test.b), Mode: wire.ModeMirror})
			if test.code == "" {
				if err != nil {
					t.Errorf("%s to %s: %v", test.a, test.b, err)
				}
				continue
			}
			requestsWant(t, test.a+" to "+test.b, err, test.code, test.field)
		}
		_, err := p.Add(t.Context(), wire.NewJob{A: at("a:x"), B: at("b:y"), Mode: wire.ModeBoth})
		requestsWant(t, "both directions", err, wire.CodeBadRequest, "mode")
		// A server that is away is no reason: the look says so.
		p.files.hook = func(call string) error {
			if strings.HasPrefix(call, "facts") {
				return wire.Errorf(wire.CodeRemoteUnreachable, "it is away")
			}
			return nil
		}
		if _, err := p.Add(t.Context(), wire.NewJob{Name: "Away", A: at("a:x"), B: at("b:y"), Mode: wire.ModeMirror}); err != nil {
			t.Error(err)
		}
	})
}

// foldsIn are files of a disk without case somewhere below a system that tells case apart, such as a stick. The connection knows nothing about it.
type foldsIn struct {
	Files
	folder string
}

func (f foldsIn) Facts(ctx context.Context, at wire.Location) (queue.Facts, error) {
	facts, err := f.Files.Facts(ctx, at)
	facts.IgnoreCase = facts.IgnoreCase || at.Path == f.folder
	return facts, err
}

// A mirror from "PHOTOS/sub" to "photos" would delete everything around its own original if both are one folder.
func TestRequestsAddOnADiskWithoutCase(t *testing.T) {
	for _, folder := range []string{"media/PHOTOS/sub", "media/photos", ""} {
		b := newBegun(t, settleMirror)
		b.Files = foldsIn{b.files, folder}
		for _, sides := range [][2]string{{"media/PHOTOS/sub", "media/photos"}, {"media/photos", "media/PHOTOS/sub"}} {
			_, err := b.Add(t.Context(), wire.NewJob{A: wire.Location{Connection: "a", Path: sides[0]}, B: wire.Location{Connection: "a", Path: sides[1]}, Mode: wire.ModeMirror})
			if folder == "" && err != nil {
				t.Errorf("two folders: %v", err)
			} else if folder != "" {
				requestsWant(t, fmt.Sprint(sides, " with ", folder), err, wire.CodeBadRequest, "b")
			}
		}
	}
}

// A run that was paused in the middle of its work has a report that says what is missing at the target, and that would go with the job. The page and the
// command refuse it alike, and say which run has to be ended. A paused look has done nothing, and neither has a plan.
func TestRequestsRemovePaused(t *testing.T) {
	requestsTest(t, "the work", func(t *testing.T, p *requestsPlan) {
		p.exec("UPDATE runs SET stage = 'working', paused = 1")
		p.begin()
		synctest.Wait()
		err := p.Remove(t.Context(), p.job.id)
		if e := requestsWant(t, "a job with a paused run", err, wire.CodeInUse, ""); e.Details.Run != p.run.id || !strings.Contains(e.Message, "was paused in the middle of its work. Go on with that, or cancel it.") {
			t.Errorf("got %q about %q", e.Message, e.Details.Run)
		}
		if _, err := p.Cancel(t.Context(), p.run.id); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := p.Remove(t.Context(), p.job.id); err != nil {
			t.Errorf("after the end of that run: %v", err)
		}
		p.end()
	})
	requestsTest(t, "a look", func(t *testing.T, p *requestsPlan) {
		p.exec("UPDATE runs SET stage = 'looking', paused = 1")
		p.begin()
		synctest.Wait()
		if err := p.Remove(t.Context(), p.job.id); err != nil {
			t.Error(err)
		}
		p.end()
	})
}

// On a full disk, a request says that room is missing, and not that something is wrong inside filebridge. So does a run that cannot go on.
func TestRequestsOnAFullDisk(t *testing.T) {
	requestsTest(t, "everything", func(t *testing.T, p *requestsPlan) {
		long := make([]string, 150)
		for i := range long {
			long[i] = fmt.Sprintf("%0200d", i)
		}
		p.exec("UPDATE runs SET stage = 'ended', result = 'done'")
		p.exec("UPDATE jobs SET options = json_set(options, '$.leave_out', json(?))", pack(long))
		p.begin()
		limit := func(statement string) {
			t.Helper()
			write(t, p.DB, func(tx *sql.Tx) error { return tx.QueryRow(statement).Scan(new(int)) })
		}
		pages := 0
		write(t, p.DB, func(tx *sql.Tx) error { return tx.QueryRow("PRAGMA page_count").Scan(&pages) })
		limit(fmt.Sprintf("PRAGMA max_page_count = %d", pages))
		_, added := p.Add(t.Context(), wire.NewJob{Name: "Other", A: wire.Location{Connection: "a"}, B: wire.Location{Connection: "b", Path: "x"}, Mode: wire.ModeCopy, LeaveOut: long})
		_, begun := p.Compare(t.Context(), p.job.id, false)
		for what, err := range map[string]error{"a new job": added, "a comparison": begun} {
			if e := requestsWant(t, what, err, wire.CodeNoRoom, ""); !strings.HasPrefix(e.Message, "The disk of this computer is full, so filebridge cannot write down what it has to do.") {
				t.Errorf("%s: %q", what, e.Message)
			}
			if said := p.payloadOf(fmt.Errorf("a stage: %w", errors.Unwrap(err))); said.Code != wire.CodeNoRoom {
				t.Errorf("a run says %+v", said)
			}
		}
		limit("PRAGMA max_page_count = 1000000")
		if _, err := p.Compare(t.Context(), p.job.id, false); err != nil {
			t.Errorf("with room again: %v", err)
		}
		p.end()
	})
}

// A job goes with its memory and its runs, however many rows those have. A connection says which jobs and runs need it.
func TestRequestsRemove(t *testing.T) {
	requestsTest(t, "a job", func(t *testing.T, p *requestsPlan) {
		count := func(table string) (n int) {
			t.Helper()
			write(t, p.DB, func(tx *sql.Tx) error { return tx.QueryRow("SELECT count(*) FROM " + table).Scan(&n) })
			return n
		}
		other := p.addsPlay("Other", wire.Location{Connection: "a"}, wire.Location{Connection: "c"})
		p.exec("UPDATE runs SET stage = 'ready'")
		p.exec("UPDATE jobs SET name = '', name_key = '' WHERE n = ?", other.job)
		p.exec(`WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM i WHERE n < 11000)
			INSERT INTO entries (run, folder, key, kind, grp, step, side, choices, choice, state) SELECT ?, 1, n, 'file', 'new', 'copy', 'b', '[]', '', 'open' FROM i`, p.run.n)
		p.exec("INSERT INTO entries (run, folder, key, kind, grp, step, side, choices, choice, state) VALUES (?, 99, 'x', 'file', 'new', 'copy', 'b', '[]', '', 'open')", other.n)
		p.exec("INSERT INTO memory (job, folder, files, lines) VALUES (?, '', 0, x''), (?, '', 0, x'')", p.job.n, other.job)
		p.begin()
		jobs, comparisons, runs, err := p.Uses(t.Context(), "a")
		if err != nil || !slices.Equal(jobs, []string{p.job.id}) || len(comparisons) != 1 || !slices.Equal(runs, []string{p.run.id, other.id}) {
			t.Errorf("a is used by %q, %q, %q, %v", jobs, comparisons, runs, err)
		}
		if jobs, comparisons, runs, err := p.Uses(t.Context(), "b"); err != nil || len(jobs) != 1 || len(comparisons) != 0 || len(runs) != 1 {
			t.Errorf("b is used by %q, %q, %q, %v", jobs, comparisons, runs, err)
		}
		if err := p.Remove(t.Context(), p.job.id); err != nil {
			t.Fatal(err)
		}
		for what, err := range map[string]error{"the job": second(p.Job(t.Context(), p.job.id)), "the run": second(p.Run(t.Context(), p.run.id)), "its entries": second(p.Entries(t.Context(), p.run.id, Filter{})), "again": p.Remove(t.Context(), p.job.id),
			"its runs": second(p.Runs(t.Context(), p.job.id, ""))} {
			requestsWant(t, what, err, wire.CodeNotFound, "")
		}
		if page, err := p.Runs(t.Context(), "", ""); err != nil || len(page.Runs) != 1 || page.Runs[0].ID != other.id {
			t.Errorf("the runs are %+v, %v", page, err)
		}
		synctest.Wait()
		if e, f, r, m := count("entries"), count("folders"), count("runs"), count("memory"); e != 1 || f != 0 || r != 1 || m != 1 {
			t.Errorf("left are %d entries, %d folders, %d runs and %d rows of the memory", e, f, r, m)
		}
		p.end()
	})
	// The engine can end before the rows are gone. The next one goes on with that.
	requestsTest(t, "a job, and the engine ends", func(t *testing.T, p *requestsPlan) {
		p.exec("DELETE FROM jobs")
		p.begin()
		synctest.Wait()
		write(t, p.DB, func(tx *sql.Tx) error {
			if isLeft, err := isThere(tx, "SELECT 1 FROM entries UNION SELECT 1 FROM runs"); err != nil || isLeft {
				t.Errorf("rows of a job that is gone are left, %v", err)
			}
			return nil
		})
		p.end()
	})
}

func second[T any](_ T, err error) error { return err }

// Somebody closes the page while the engine works out what a choice means. That is no damage: after one, the next engine begins with an empty database.
func TestRequestsGivenUp(t *testing.T) {
	db := openDB(t)
	for name, walk := range map[string]func(tx *sql.Tx) error{
		"the lowest folders": func(tx *sql.Tx) error { _, err := lowest(tx, []int64{1, 2}); return err },
		"what is left out":   func(tx *sql.Tx) error { return refuseLeftOut(tx, []int64{1, 2}) },
	} {
		ctx, cancel := context.WithCancel(t.Context())
		err := db.Write(ctx, func(tx *sql.Tx) error {
			cancel()
			for tx.QueryRow("SELECT 1").Scan(new(int)) == nil { // until the transaction is given up
				time.Sleep(time.Millisecond)
			}
			return walk(tx)
		})
		if err == nil || errors.Is(err, state.ErrDamaged) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A choice for a group asks for each of its folders what is in it. If that went through the whole plan each time, one with a million rows would hold up the
// queue for hours.
func TestRequestsFolderByIndex(t *testing.T) {
	below, args := inFolder(1, "a")
	write(t, openDB(t), func(tx *sql.Tx) error {
		plan, err := list(tx, func(row scanner) (step string, err error) {
			var n, above, unused int
			err = row.Scan(&n, &above, &unused, &step)
			return step, err
		}, "EXPLAIN QUERY PLAN UPDATE entries AS e SET choice = '' WHERE e.state = 'open' AND "+below, args...)
		if text := strings.Join(plan, "; "); !strings.Contains(text, "entries_by_folder (folder=?)") || !strings.Contains(text, "folders_by_path (run=? AND path>? AND path<?)") {
			t.Errorf("SQLite does this: %s", text)
		}
		return err
	})
}

// The page opens a group as a tree. What is in one of its folders must not take longer than the first page of the whole group.
func TestRequestsEntriesOfAFolder(t *testing.T) {
	b := settleNew(t, settleMirror)
	for i := range 20_000 {
		b.put(fmt.Sprintf("d%d/%d/%d", i/1000, i/50, i))
	}
	b.remember()
	for i := range 20 {
		b.a.drop(fmt.Sprintf("d%d", i))
	}
	b.look()
	if err := b.settle(t.Context(), b.run.n); err != nil {
		t.Fatal(err)
	}
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET stage = ?", stageReady)
		return err
	})
	takes := func(f Filter) time.Duration {
		began := time.Now()
		page, err := b.Entries(t.Context(), b.run.id, f)
		if err != nil || len(page.Entries) != entriesPage {
			t.Fatalf("%+v: %d entries, %v", f, len(page.Entries), err)
		}
		return time.Since(began)
	}
	var all, one time.Duration
	for range 3 { // another program can hold one of them up
		if all, one = takes(Filter{Group: "gone"}), takes(Filter{Group: "gone", Folder: "d7"}); one < 10*all {
			return
		}
	}
	t.Errorf("a page takes %v, and one of a folder %v", all, one)
}

// Each entry of a plan comes once, by its path as the sides write it, whatever is in the way of a page.
func TestRequestsEntries(t *testing.T) {
	requestsTest(t, "one page", func(t *testing.T, p *requestsPlan) {
		p.exec("UPDATE entries SET grp = '' WHERE n = ?", p.n["new/n"]) // no plan shows it
		page, err := p.Entries(t.Context(), p.run.id, Filter{})
		if err != nil || page.Next != nil {
			t.Fatal(page, err)
		}
		all := map[string]wire.RunEntry{}
		var paths []string
		for _, e := range page.Entries {
			all[e.Path], paths = e, append(paths, e.Path)
		}
		if want := []string{"link", "new", "Old", "top.txt", "unclear", "new/a*b?.txt", "Old/deep", "Old/x", "old times/z", "Old/deep/y"}; !slices.Equal(paths, want) {
			t.Errorf("the paths are %q", paths)
		}
		if e := all["Old"]; e.Kind != wire.Folder || e.Files != 2 || e.Bytes != 10 || e.A != nil || e.B == nil || e.B.Path != "backup/docs/Old" || e.To != "b" || e.Step != "delete" || !slices.Equal(e.Choices, []string{"do", "leave"}) || e.Choice != "do" {
			t.Errorf("a folder that goes is %+v", e)
		}
		if e := all["Old/deep"]; e.Files != 0 { // it counts with the one around it
			t.Errorf("a folder in it is %+v", e)
		}
		if e := all["unclear"]; e.Choice != wire.ChoiceNothing || e.Choices[0] != wire.ChoiceNothing || *e.A.Size != 5 || e.State != "open" || e.Error != nil {
			t.Errorf("an unclear file is %+v", e)
		}
		if e := all["link"]; e.Choice != wire.ChoiceNothing || len(e.Choices) != 0 || e.Error == nil || e.Error.Message == "" {
			t.Errorf("what is left is %+v", e)
		}
		for filter, want := range map[Filter]int{{Group: "gone"}: 4, {Group: "gone", Folder: "Old"}: 2, {Folder: "Old"}: 3, {Folder: "OLD"}: 0, {To: "a"}: 0, {State: "open"}: 10, {State: "left"}: 0, {Folder: "old times"}: 1, {Folder: "/"}: 10, {Group: "gone", Folder: "/"}: 4, {Group: "unclear", To: "b"}: 0} {
			if page, err := p.Entries(t.Context(), p.run.id, filter); err != nil || len(page.Entries) != want {
				t.Errorf("%+v has %d entries, want %d, %v", filter, len(page.Entries), want, err)
			}
		}
		// Before anybody has decided, all differences can be seen. After the end, what was not done is left.
		p.stands(stageLooking)
		if page, err := p.Entries(t.Context(), p.run.id, Filter{}); err != nil || len(page.Entries) != 11 {
			t.Errorf("during the look there are %d entries, %v", len(page.Entries), err)
		}
		p.stands(stageEnded)
		p.exec("UPDATE entries SET state = 'done' WHERE n = ?", p.n["top.txt"])
		for state, want := range map[string]int{"open": 0, "given": 0, "done": 1, "left": 9, "failed": 0} {
			page, err := p.Entries(t.Context(), p.run.id, Filter{State: state})
			if err != nil || len(page.Entries) != want || slices.ContainsFunc(page.Entries, func(e wire.RunEntry) bool { return e.State != state }) {
				t.Errorf("after the end, %d entries are %s, want %d, %v", len(page.Entries), state, want, err)
			}
		}
	})
	requestsTest(t, "what a step has found out", func(t *testing.T, p *requestsPlan) {
		in, saved := p.folders[""], func(path string) *compare.Saved {
			return compare.Save(wire.Entry{Path: path, Kind: wire.File, Size: new(int64(1))})
		}
		old := p.has(entry{folder: p.folders["Old"], key: "before", step: compare.StepNone, a: compare.Found{State: compare.Gone}, b: compare.Found{State: compare.Known, Entry: saved("backup/docs/Old/Before")}})
		p.has(entry{folder: in, key: "moved", group: compare.GroupMoved, step: compare.StepMove, to: compare.B, other: old.n, a: compare.Found{State: compare.New, Entry: saved("Documents/Moved")}, state: entryFailed,
			result: &queue.Result{State: wire.ItemFailed, Error: &wire.ErrorPayload{Code: wire.CodeChanged, Message: "somebody has changed it"}, Trash: "tr_1"}})
		p.has(entry{folder: in, key: "both", group: compare.GroupLeft, step: compare.StepNone, a: compare.Found{State: compare.Unsure, Why: "“Foo” and “foo” count as one name", Entry: saved("Documents/Foo"), Others: []compare.Saved{*saved("Documents/foo")}}})
		p.has(entry{folder: in, key: "absent", group: compare.GroupLeft, step: compare.StepNone, a: compare.Found{State: compare.Absent}, b: compare.Found{State: compare.New, Entry: saved("backup/docs/absent")}})
		p.has(entry{folder: in, key: "last", group: compare.GroupLeft, step: compare.StepNone, a: compare.Found{State: compare.Absent}, b: compare.Found{State: compare.New, Entry: saved("backup/docs/last"), Why: "it can be the last copy"}})
		p.has(entry{folder: p.folders["new"], key: "\x00nobody", group: compare.GroupLeft, step: compare.StepNone, a: compare.Found{State: compare.Unsure, Why: "nobody knows it"}})
		all := map[string]wire.RunEntry{}
		page, err := p.Entries(t.Context(), p.run.id, Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			all[e.Path] = e
		}
		if e := all["Moved"]; e.From != "Old/Before" || e.State != "failed" || e.Error == nil || e.Error.Code != wire.CodeChanged || e.Trash != "tr_1" {
			t.Errorf("a rename is %+v", e)
		}
		if e := all["Foo"]; e.Error == nil || e.Error.Message != "“Foo” and “foo” count as one name" {
			t.Errorf("two names that count as one: %+v", e)
		}
		if e := all["absent"]; e.Error == nil || !strings.Contains(e.Error.Message, "Documents (a)") {
			t.Errorf("what is only absent: %+v", e.Error)
		}
		if e := all["last"]; e.Error == nil || e.Error.Message != "it can be the last copy" {
			t.Errorf("a reason that somebody has written down: %+v", e.Error)
		}
		if e := all["new/nobody"]; e.Error == nil {
			t.Errorf("a name without a thing: %q", slices.Collect(maps.Keys(all)))
		}
	})
	requestsTest(t, "many pages", func(t *testing.T, p *requestsPlan) {
		want := 0
		for _, folder := range []string{"", "Old", "Old/deep", "new"} {
			for i := range 170 {
				e := aCopy(fmt.Sprintf("many %03d", i))
				e.folder = p.folders[folder]
				p.has(e)
				want++
			}
		}
		seen, pages := map[string]bool{}, 0
		f := Filter{Group: "new", To: "b"}
		for {
			page, err := p.Entries(t.Context(), p.run.id, f)
			if err != nil {
				t.Fatal(err)
			}
			pages++
			for _, e := range page.Entries {
				if seen[e.ID] {
					t.Errorf("%s comes twice", e.Path)
				}
				seen[e.ID] = true
			}
			if page.Next == nil {
				break
			}
			f.Cursor = *page.Next
		}
		if len(seen) != want+3 || pages != 4 {
			t.Errorf("%d pages have %d entries, want %d", pages, len(seen), want+3)
		}
		for _, cursor := range []string{"x", "-1", "999999"} {
			_, err := p.Entries(t.Context(), p.run.id, Filter{Cursor: cursor})
			requestsWant(t, cursor, err, wire.CodeBadRequest, "cursor")
		}
	})
}

func TestRequestsRuns(t *testing.T) {
	requestsTest(t, "pages", func(t *testing.T, p *requestsPlan) {
		p.stands(stageEnded)
		p.exec(`WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM i WHERE n < 120)
			INSERT INTO runs (id, job, started_by, stage, result, job_as, touched_at, started_at) SELECT 'r_' || n, ?, 'person', 'ended', 'done', '{}', n, n FROM i`, p.job.n)
		var ids []string
		cursor, pages := "", 0
		for {
			page, err := p.Runs(t.Context(), p.job.id, cursor)
			if err != nil {
				t.Fatal(err)
			}
			pages++
			for _, r := range page.Runs {
				if ids = append(ids, r.ID); r.Job != p.job.id {
					t.Errorf("%s has the job %q", r.ID, r.Job)
				}
			}
			if page.Next == nil {
				break
			}
			cursor = *page.Next
		}
		if len(ids) != 121 || ids[0] != "r_120" || ids[120] != p.run.id || pages != 3 {
			t.Errorf("%d pages have %d runs, from %s to %s", pages, len(ids), ids[0], ids[len(ids)-1])
		}
		_, err := p.Runs(t.Context(), "", "x")
		requestsWant(t, "a wrong cursor", err, wire.CodeBadRequest, "cursor")
	})
}

// Each reason why a job needs somebody, and what is none.
func TestRequestsNeeds(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := newService(Config{Now: func() time.Time { return now }})
	ago := func(d time.Duration) *time.Time { return new(now.Add(-d)) }
	const hour, day = time.Hour, 24 * time.Hour
	waits := func(state wire.RunState, since time.Duration, code wire.Code) *wire.Run {
		r := &wire.Run{State: state, WaitsSince: ago(since)}
		if code != "" {
			r.Reason = &wire.ErrorPayload{Code: code}
		}
		return r
	}
	nightly, often, onChange := &wire.Schedule{At: []string{"03:00"}}, &wire.Schedule{Every: 60}, &wire.Schedule{Changes: true}
	weekly := &wire.Schedule{At: []string{"03:00"}, Days: []string{"mon"}}
	for _, test := range []struct {
		name     string
		run      *wire.Run
		result   wire.RunResult
		schedule *wire.Schedule
		seen     bool
		paused   bool
		complete *time.Time
		created  time.Duration
		open     int64
		isEmpty  bool
		want     string
	}{
		{name: "nothing", want: ""},
		{name: "a password", run: waits(wire.RunLooking, 0, wire.CodeRemoteAuthFailed), result: wire.ResultStopped, want: needsWaits},
		{name: "the key of a server", run: waits(wire.RunWorking, 0, wire.CodeTrustRequired), want: needsWaits},
		{name: "the store", run: waits(wire.RunWorking, 0, wire.CodeStoreLocked), want: needsWaits},
		{name: "a server that is away", run: waits(wire.RunWorking, 23*hour, wire.CodeRemoteUnreachable), want: ""},
		{name: "… for more than a day", run: waits(wire.RunWorking, 25*hour, wire.CodeRemoteUnreachable), want: needsWaits},
		{name: "a pause", run: waits(wire.RunPaused, 23*hour, ""), want: ""},
		{name: "… for more than a day", run: waits(wire.RunPaused, 25*hour, ""), want: needsWaits},
		{name: "a plan", run: &wire.Run{State: wire.RunReady}, want: ""},
		{name: "stopped", run: &wire.Run{State: wire.RunEnded, Reason: &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed}}, result: wire.ResultStopped, schedule: nightly, open: 4, want: needsStopped},
		{name: "not seen", schedule: nightly, open: 4, want: needsNotSeen},
		{name: "a schedule that is paused", schedule: nightly, paused: true, created: 90 * day, want: ""},
		{name: "a night", schedule: nightly, seen: true, complete: ago(2 * day), open: 4, want: needsEntries},
		{name: "some nights", schedule: nightly, seen: true, complete: ago(4 * day), open: 4, want: needsLate},
		{name: "every hour, for a day", schedule: often, seen: true, complete: ago(day), want: ""},
		{name: "… for more than two", schedule: often, seen: true, complete: ago(2*day + hour), want: needsLate},
		{name: "every week, for two", schedule: weekly, seen: true, complete: ago(15 * day), want: ""},
		{name: "… for more than three", schedule: weekly, seen: true, complete: ago(22 * day), want: needsLate},
		{name: "after changes", schedule: onChange, seen: true, complete: ago(4 * day), want: needsLate},
		{name: "never complete", schedule: nightly, seen: true, created: 4 * day, want: needsLate},
		{name: "entries", result: wire.ResultNeedsYou, open: 1, want: needsEntries},
		{name: "an empty original", result: wire.ResultNeedsYou, open: 2, isEmpty: true, want: needsEmpty},
		{name: "done", result: wire.ResultDone, want: ""},
	} {
		j := wire.Job{NewJob: wire.NewJob{Schedule: test.schedule}, Seen: test.seen, Paused: test.paused, LastRun: test.run, LastComplete: test.complete, NeedsYou: test.open, CreatedAt: *ago(test.created)}
		if got := s.needs(j, test.result, test.isEmpty); got != test.want {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
	// A plan that gave way to another look says nothing new.
	requestsTest(t, "after a plan that nobody has begun", func(t *testing.T, p *requestsPlan) {
		p.exec("UPDATE runs SET stage = 'ended', result = 'needs_you', numbers = '{\"needs_you\":4}', ended_at = 5")
		p.exec("INSERT INTO runs (id, job, started_by, stage, result, job_as, touched_at, started_at) VALUES ('r_2', ?, 'person', 'ended', 'cancelled', '{}', 0, 0)", p.job.n)
		j, err := p.Job(t.Context(), p.job.id)
		if err != nil || j.NeedsYou != 4 || j.Needs != needsEntries || j.LastRun.ID != "r_2" || j.LastComplete.UnixMilli() != 5 {
			t.Errorf("got %+v, %v", j, err)
		}
		// The clock was a year ahead once. If that run counted for ever, nobody would hear of a job that has stopped.
		p.exec("INSERT INTO runs (id, job, started_by, stage, result, job_as, touched_at, started_at, ended_at) VALUES ('r_3', ?, 'person', 'ended', 'done', '{}', 0, 0, 3)", p.job.n)
		if j, err := p.Job(t.Context(), p.job.id); err != nil || j.LastComplete.UnixMilli() != 3 {
			t.Errorf("got %+v, %v", j, err)
		}
	})
}
