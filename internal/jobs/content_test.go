package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// contentUnclear makes a plan with files of which nobody can tell whether they are the same, and chooses to read them.
func contentUnclear(t *testing.T, names ...string) *settleBegun {
	b := settleNew(t, settleMirror)
	b.b.facts.KeepsTimes = false
	for _, name := range names {
		b.a.put(name, 5, settleTime)
		b.b.put(name, 5, settleTime.Add(time.Hour))
	}
	b.settles()
	b.chooses(compare.ChoiceRead, names...)
	return b
}

func (b *settleBegun) lines(folder string) map[string]compare.Line {
	b.Helper()
	var lines map[string]compare.Line
	b.write(func(tx *sql.Tx) (err error) {
		lines, err = readLines(tx, b.job.n, b.key(folder), func(name string) string { return name })
		return err
	})
	return lines
}

// Two files of one size are read. If they are the same, only a line is written, at once, and the entry is done. Otherwise the plan says what
// happens with them, and nobody is offered to read them again. Nothing changes at the sides.
func TestContent(t *testing.T) {
	b := contentUnclear(t, "d/same", "d/other", "d/changes", "d/later", "d/mind")
	b.b.content["d/other"] = "something else"
	b.files.hook = func(call string) error {
		if call == "sha256 a:d/changes" {
			return wire.Errorf(wire.CodeChanged, "it changes all the time")
		}
		if call == "sha256 a:d/mind" { // meanwhile, somebody does not want to know it any more
			return b.DB.Write(context.Background(), func(tx *sql.Tx) error {
				_, err := tx.Exec("UPDATE entries SET choice = 'leave' WHERE key = 'MIND'")
				return err
			})
		}
		return nil
	}
	b.chooses(compare.ChoiceNothing, "d/later")
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET a_is = ?, b_is = ?", pack(identity{User: "me"}), pack(identity{User: "you"}))
		return err
	})
	if err := b.read(t.Context(), b.run.n); err != nil {
		t.Fatal(err)
	}
	r := b.now()
	b.wants("d: remember", "d/changes: unclear none", "d/later: unclear none", "d/mind: unclear none", "d/other: changed copy b", "d/same: remember")
	settleWant(t, "the groups", settleGroups(r), []string{"changed b 1", "unclear 3"})
	if n := r.numbers; n.Look.Equal != 1 || *n.Listed != 0 {
		t.Errorf("%d files are the same, and %d by the lists alone", n.Look.Equal, *n.Listed)
	}
	if e := b.row("d/same"); e.state != entryDone || !e.isNoted {
		t.Errorf("got %+v", e)
	}
	if e := b.row("d/other"); slices.Contains(e.choices, compare.ChoiceRead) || e.state != entryOpen {
		t.Errorf("got %+v", e)
	}
	if e := b.row("d/changes"); e.choice != compare.ChoiceNothing || !slices.Contains(e.choices, compare.ChoiceRead) {
		t.Errorf("got %+v", e)
	}
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "“d/changes”") || !strings.Contains(r.notes[0], "all the time") {
		t.Errorf("the notes are %q", r.notes)
	}
	lines := b.lines("d")
	if line := lines["same"]; len(lines) != 1 || !line.A.Time.Equal(settleTime) || !line.B.Time.Equal(settleTime.Add(time.Hour)) || *line.A.Size != 5 {
		t.Errorf("the lines are %+v", lines)
	}
	if b.job.aIs == nil || b.job.aIs.User != "me" || b.job.bIs.User != "you" {
		t.Errorf("the job has a line and does not know its sides: %+v, %+v", b.job.aIs, b.job.bIs)
	}
	for _, call := range b.files.calls {
		if strings.Contains(call, "later") {
			t.Errorf("somebody has read what nobody wants to be read any more: %s", call)
		}
	}
	// The next look finds that they are the same.
	b.begins(wire.ByPerson)
	b.settles()
	b.wants("d: remember", "d/changes: unclear none", "d/later: unclear none", "d/mind: unclear none", "d/other: unclear none")
}

// A run has ended between a copy and its line: B has the file under its new name already, nobody can tell whether it is the same one, and the old name waits
// for it. When somebody has the two read, or copies A over B, nothing is missing any more, and the old name goes with the same run. Until then the plan says
// for what it waits.
func TestContentLetsAnOldNameGo(t *testing.T) {
	for _, choice := range []compare.Choice{compare.ChoiceRead, compare.ChoiceDo} {
		b := settleNew(t, settleMirror)
		b.b.facts.KeepsTimes = false
		b.put("old/x", "old/stays")
		b.remember()
		b.rename("a", "old/x", "new/x")
		b.b.put("new/x", *b.a.entries["new/x"].Size, settleTime.Add(time.Hour))
		b.settles()
		b.wants("new: remember", "new/x: unclear none", "old/x: gone none b")
		page, err := b.Entries(t.Context(), b.run.id, Filter{Group: string(compare.GroupGone)})
		if err != nil || len(page.Entries) != 1 || page.Entries[0].Error == nil || !strings.Contains(page.Entries[0].Error.Message, "the last copy of “new/x”") {
			t.Errorf("nobody says for what the old name waits: %+v, %v", page.Entries, err)
		}
		if b.chooses(choice, "new/x"); choice == compare.ChoiceRead {
			if err := b.read(t.Context(), b.run.n); err != nil {
				t.Fatal(err)
			}
			b.wants("new: remember", "new/x: remember", "old/x: gone delete b")
		} else {
			b.wants("new: remember", "new/x: unclear copy b", "old/x: gone delete b")
		}
		page, err = b.Entries(t.Context(), b.run.id, Filter{Group: string(compare.GroupGone)})
		if err != nil || len(page.Entries) != 1 || page.Entries[0].Error != nil {
			t.Errorf("a reason has stayed: %+v, %v", page.Entries, err)
		}
	}
}

// A line that was there for another spelling goes, and the others stay.
func TestContentLineOfAnotherSpelling(t *testing.T) {
	b := contentUnclear(t, "Name")
	old := compare.Line{Kind: wire.File, NameA: []byte("name"), A: compare.Print{Size: new(int64(4))}, B: compare.Print{Size: new(int64(4))}}
	b.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE entries SET line = ?", pack(old))
		return errors.Join(err, writeLines(tx, b.job.n, "", map[string]compare.Line{"name": old, "beside": {Kind: wire.File, NameA: []byte("beside")}}))
	})
	n := b.row("Name").n
	b.write(func(tx *sql.Tx) error { return b.decideAgain(tx, b.run.n, n, compare.Same) })
	if lines := b.lines(""); len(lines) != 2 || lines["Name"].A.Size == nil || *lines["Name"].A.Size != 5 {
		t.Errorf("the lines are %+v", lines)
	}
}

// On another disk than the job knows, no line is written.
func TestContentOnAnotherDisk(t *testing.T) {
	b := contentUnclear(t, "usb/x", "y")
	is := func(id string) string {
		return pack(identity{Disks: []queue.Disk{{ID: "one"}, {Inside: "usb", ID: id}}})
	}
	b.write(func(tx *sql.Tx) error {
		_, err1 := tx.Exec("UPDATE jobs SET b_is = ?", is("two"))
		_, err2 := tx.Exec("UPDATE runs SET b_is = ?", is("three"))
		return errors.Join(err1, err2)
	})
	if err := b.read(t.Context(), b.run.n); err != nil {
		t.Fatal(err)
	}
	if b.row("usb/x").state != entryDone || len(b.lines("usb")) != 0 || len(b.lines("")) != 1 {
		t.Errorf("the lines are %+v and %+v", b.lines("usb"), b.lines(""))
	}
}

// Four are read at a time. If the run has to end, what was read until then is written down, and not read again.
func TestContentEnds(t *testing.T) {
	var names []string
	for i := range 40 {
		names = append(names, fmt.Sprintf("%d/%02d", i%5, i))
	}
	b := contentUnclear(t, names...)
	ctx, stop := context.WithCancel(t.Context())
	var now, most, calls atomic.Int64
	b.files.hook = func(call string) error {
		if !strings.HasPrefix(call, "sha256") {
			return nil
		}
		if n := now.Add(1); n > most.Load() {
			most.Store(n)
		}
		time.Sleep(time.Millisecond)
		now.Add(-1)
		if calls.Add(1) == 41 {
			stop()
		}
		return ctx.Err()
	}
	if err := b.read(ctx, b.run.n); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	done := func() (n int) {
		for _, e := range b.rows() {
			if e.state == entryDone {
				n++
			}
		}
		return n
	}
	if n := done(); n < 14 || n > 20 {
		t.Errorf("%d files are done", n)
	}
	before := int64(done())
	b.files.hook = func(call string) error {
		if strings.HasPrefix(call, "sha256") {
			calls.Add(1)
		}
		return nil
	}
	calls.Store(0)
	if err := b.read(t.Context(), b.run.n); err != nil || done() != 40 || calls.Load() != 2*(40-before) {
		t.Errorf("%d are done after %d more calls, and %d before: %v", done(), calls.Load(), before, err)
	}
	if most.Load() > 8 {
		t.Errorf("%d files were read at the same time, want the two of four entries", most.Load())
	}
}
