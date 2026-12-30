package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Five connections on one server wait at one gate. So a password that has become wrong while the engine was off is sent once, and the right one
// lets all go on.
func TestOnePasswordForFiveLenses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "a alias c_1:a", "b alias a:b", "c combine x=c_1:c y=c_1:d", "v crypt c_1:v", "w crypt v:w")
		for _, folder := range []string{"a/b/", "c/", "d/", "v/", ""} {
			b.files.servers["c_1"].put(folder+"x", "x")
		}
		p, err := l.Below(t.Context(), at("w", ""), wire.Folder)
		if err != nil {
			t.Fatal(err)
		}
		b.files.servers["c_1"].put(p.Path+"/", "")
		b.files.servers[here].put("mine", "mine")
		b.files.servers["c_1"].down = errUnreachable
		var all []string
		for _, target := range []wire.Location{at("a", "b"), at("b", ""), at("c", "x"), at("c", "y"), at("v", ""), at("w", "")} {
			all = append(all, b.create("", target, at(here, "mine")).ID)
		}
		b.crash()
		b.close()
		signIns := 0
		b.files.set(func() {
			b.files.servers["c_1"].down = nil
			b.files.hook = func(_ context.Context, call string) error {
				if strings.Contains(call, " c_1:") {
					b.files.set(func() { signIns++ })
					time.Sleep(time.Second)
					return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
				}
				return nil
			}
		})
		b.open()
		time.Sleep(24 * time.Hour)
		if signIns != 1 {
			t.Errorf("the password was sent %d times: %q", signIns, b.files.calledFor("c_1"))
		}
		for _, id := range all {
			tr := b.get(id)
			if tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteAuthFailed {
				t.Fatalf("got %+v, %+v", tr, tr.Reason)
			}
			if tr.Reason.Details == nil || tr.Reason.Details.Connection != "c_1" {
				t.Errorf("to %s: the reason does not say that c_1 is meant: %+v", tr.Target.Connection, tr.Reason.Details)
			}
		}
		b.files.set(func() { b.files.hook = nil })
		b.Changed("c_1")
		for _, id := range all {
			if tr := b.finish(id); tr.Files.Done != 1 {
				t.Errorf("to %s: got %+v", tr.Target.Connection, tr.Files)
			}
		}
		b.clean(t)
	})
}

// A wrong password of an encrypted folder holds up only what goes through that folder. It goes on after the right one, and no try was lost.
func TestWrongPasswordOfAFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v", "a alias v:", "n alias c_1:")
		b.files.servers["c_1"].put("v/", "")
		b.files.servers[here].put("mine", "mine")
		l.wrong["v"] = true
		waits := []string{b.create("", at("v", ""), at(here, "mine")).ID, b.create("", at("a", ""), at(here, "mine")).ID}
		if tr := b.finish(b.create("", at("n", ""), at(here, "mine")).ID); tr.Files.Done != 1 {
			t.Errorf("beside the folder: got %+v", tr.Files)
		}
		time.Sleep(24 * time.Hour)
		for i, id := range waits {
			tr := b.get(id)
			if tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeWrongPassword || tr.Reason.Retryable {
				t.Fatalf("got %+v, %+v", tr, tr.Reason)
			}
			if d := tr.Reason.Details; i == 1 && (d == nil || d.Connection != "v") {
				t.Errorf("through the alias, the reason does not name the folder: %+v", d)
			}
		}
		for _, changed := range []string{"n", "c_1"} { // the first one changes nothing for the folder
			b.Changed(changed)
			time.Sleep(time.Minute)
			if tr := b.get(waits[0]); tr.State != wire.TransferWaiting {
				t.Fatalf("after a change of %s: %+v", changed, tr)
			}
		}
		b.files.set(func() { l.wrong["v"] = false })
		b.Changed("c_1") // another disk is mounted there, and that is its password
		for _, id := range waits {
			if tr := b.finish(id); tr.Files.Done != 1 || b.items(id, "")[0].Attempts != 0 {
				t.Errorf("got %+v, %+v", tr.Files, b.items(id, "")[0])
			}
		}
		want := map[string]string{"mine": "mine", "mine (2)": "mine"}
		if got := l.at(t, "v"); !maps.Equal(got, want) {
			t.Errorf("in the folder is %q", got)
		}
		b.clean(t)
	})
}

// As long as nobody knows whether the password is right, nobody can look for the marker of a transfer. If none was written, nothing is left after a cancellation, or
// the connection could never be removed. One that can be there stays in the list, also if the next try is refused, and goes with the right one.
func TestMarkerAndAWrongPassword(t *testing.T) {
	for _, test := range []struct {
		mayBeThere bool
		unsure     int // before that, nobody gets an answer
	}{{false, 0}, {true, 0}, {false, 1}, {false, 2}} {
		mayBeThere := test.mayBeThere
		synctest.Test(t, func(t *testing.T) {
			b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
			v := b.files.servers["c_1"]
			v.put("v/", "")
			b.files.servers[here].put("mine", "mine")
			if mayBeThere {
				b.files.failing("after mark", 1, errUnreachable)
				b.files.before("after mark", func() error { b.files.set(func() { l.untried["v"] = true }); return nil })
			} else {
				l.untried["v"], l.unsure["v"] = true, test.unsure
			}
			tr := b.until(b.create("", at("v", ""), at(here, "mine")).ID, "waiting for the password", func(t wire.Transfer) bool {
				return isWaiting(t) && t.Reason.Code == wire.CodeWrongPassword
			})
			time.Sleep(time.Hour)
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			uses, err := b.Uses(t.Context(), "v")
			if isLeft := uses.Unfinished == 1; isLeft != mayBeThere || isLeft != b.files.is(func() bool { return v.marker() != "" }) || err != nil {
				t.Errorf("a marker can be there after %d bad answers: %v, and the list says %+v, %v", test.unsure, mayBeThere, uses, err)
			}
			b.files.set(func() { l.untried["v"] = false })
			b.Changed("v")
			time.Sleep(time.Hour)
			if uses, err = b.Uses(t.Context(), "v"); uses != (wire.Uses{}) || err != nil || b.files.is(func() bool { return v.marker() != "" }) {
				t.Errorf("with the right password, there is still something: %+v, %v", uses, err)
			}
			if tr = b.get(tr.ID); len(tr.Warnings) != 0 {
				t.Errorf("it says %q", tr.Warnings)
			}
			b.clean(t)
		})
	}
}

// If a look for the password gets no answer, that can be bad luck, and the next one is worth a try. But it can also be so for ever, and then the
// transfer goes on without a marker. It makes no difference that nothing was sent.
func TestNoAnswerBeforeTheFirstRequest(t *testing.T) {
	const always = 1000
	for _, test := range []struct {
		unsure, marks, attempts int // marks is how many the server gets
	}{{1, 1, 0}, {2, 1, 0}, {3, 0, 0}, {4, 0, 1}, {always, 0, 3}} {
		synctest.Test(t, func(t *testing.T) {
			b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
			b.files.servers["c_1"].put("v/", "")
			b.files.servers[here].put("mine", "mine")
			l.unsure["v"] = test.unsure
			tr := b.finish(b.create("", at("v", ""), at(here, "mine")).ID)
			it := one(t, b.items(tr.ID, ""))
			if isDone := it.State == wire.ItemDone; isDone != (test.unsure < always) || it.Attempts != test.attempts || b.files.count("mark") != test.marks {
				t.Errorf("a copy, after %d: %+v, %+v, and %d markers", test.unsure, it, it.Error, b.files.count("mark"))
			}
			b.clean(t)
		})
	}
	for _, test := range []struct {
		unsure, attempts int
		isWrong          bool // is what the next look finds out
	}{{unsure: 1, attempts: 1}, {unsure: 2, attempts: 2}, {unsure: 1, attempts: 1, isWrong: true}, {unsure: always, attempts: 3}} {
		synctest.Test(t, func(t *testing.T) {
			b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
			b.files.servers["c_1"].put("v/", "")
			b.files.servers[here].put("mine", "mine")
			b.finish(b.create("", at("v", ""), at(here, "mine")).ID)
			b.files.set(func() { l.unsure["v"], l.untried["v"] = test.unsure, test.isWrong })
			tr := b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at("v", "mine")), Target: new(at("v", "")), Name: "renamed"})
			if test.isWrong {
				tr = b.until(tr.ID, "waiting for the password", func(t wire.Transfer) bool { return isWaiting(t) && t.Reason.Code == wire.CodeWrongPassword })
				if n := b.count("SELECT count(*) FROM uploads"); n != 0 {
					t.Errorf("a rename that was never sent can have %d ends", n)
				}
				b.files.set(func() { clear(l.untried) })
				b.Changed("v")
			}
			tr = b.finish(tr.ID)
			it, name := one(t, b.items(tr.ID, "")), "renamed"
			if test.unsure == always {
				name = "mine"
			}
			if isDone := it.State == wire.ItemDone; isDone != (name == "renamed") || it.Attempts != test.attempts || !isDone && it.Error.Code != wire.CodeRemoteError {
				t.Errorf("a rename, after %+v: %+v, %+v", test, it, it.Error)
			}
			b.files.set(func() { clear(l.unsure) })
			if got := l.at(t, "v"); !maps.Equal(got, map[string]string{name: "mine"}) {
				t.Errorf("after %+v, the folder has %q", test, got)
			}
			b.clean(t)
		})
	}
}

// Without the right password nothing is sent, so nobody has to look for what is left of it. A bucket gets no marker, and what a program has saved
// or what gets another name needs none, so there the files themselves are the first that is refused.
func TestNothingIsLeftOfWhatWasNotSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, there, "c_2", wire.SpoolID}, "v crypt c_1:v", "w crypt c_2:w")
		b.bucketed(wire.WayCopy).put("v/of somebody else", "")
		b.files.servers["c_2"].put("w/", "")
		b.files.servers[here].put("mine", "mine")
		l.untried["v"], l.untried["w"] = true, true
		p := programsOn(b, "w")
		tr := b.create("", at("v", ""), at(here, "mine"))
		p.save("saved", "saved", nil)
		time.Sleep(time.Hour)
		p.wantList("without the password", "queued saved, waits: wrong_password")
		if tr = b.get(tr.ID); !isWaiting(tr) || tr.Reason.Code != wire.CodeWrongPassword {
			t.Errorf("the copy is %+v, %+v, %+v", tr, tr.Reason, b.items(tr.ID, "")[0].Error)
		}
		if n := b.count("SELECT count(*) FROM uploads"); n != 0 {
			t.Errorf("%d copies can be there", n)
		}
		b.files.set(func() { clear(l.untried) })
		b.Changed("v")
		b.Changed("w")
		b.finish(tr.ID)
		p.settled()
		if v, w := l.at(t, "v"), l.at(t, "w"); !maps.Equal(v, map[string]string{"mine": "mine"}) || !maps.Equal(w, map[string]string{"saved": "saved"}) {
			t.Errorf("with the password: %q, %q", v, w)
		}
		b.files.set(func() { l.untried["w"] = true })
		tr = b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at("w", "saved")), Target: new(at("w", "")), Name: "renamed"})
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); !isWaiting(tr) || b.count("SELECT count(*) FROM uploads") != 0 {
			t.Errorf("the rename is %+v, %+v", tr, tr.Reason)
		}
		b.files.set(func() { clear(l.untried) })
		b.Changed("w")
		b.finish(tr.ID)
		if w := l.at(t, "w"); !maps.Equal(w, map[string]string{"renamed": "saved"}) {
			t.Errorf("after the rename: %q", w)
		}
		b.clean(t)
	})
}

// Two parts of a combine are on one server, and one of them is an encrypted folder in which nobody may change anything yet. What was chosen in
// the other one goes at once, and nobody asks for the rest again and again.
func TestOnePartWaitsForItsPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2"}, "v crypt c_1:v", "both combine s=v: p=c_1:p")
		b.files.servers["c_1"].put("v/", "")
		b.files.servers["c_1"].put("p/plain", "plain")
		b.files.servers[here].put("sealed", "sealed")
		b.finish(b.create("", at("v", ""), at(here, "sealed")).ID)
		l.untried["v"] = true
		tr := b.move(at("c_2", ""), at("both", "s/sealed"), at("both", "p/plain"))
		for range 100 { // not one long sleep, which would never end if a step began again and again
			time.Sleep(time.Second)
			if n := len(b.files.calledFor("c_1")); n > 100 {
				t.Fatalf("%d calls", n)
			}
		}
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeWrongPassword || tr.Reason.Details.Connection != "v" {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		if n := b.count("SELECT count(*) FROM items WHERE kind = 'file' AND place = 0 AND source_path = 'p/plain'"); n != 1 {
			t.Error("nobody has looked at the plain one")
		}
		b.files.set(func() { l.untried["v"] = false })
		b.Changed("v")
		wantOriginals(t, "with the password", b.finish(tr.ID), 2, 2, 0)
		b.clean(t)
	})
}

// What nobody may write is refused at once, and never tried again.
func TestCannotWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		tries := 0
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "upload") {
				tries++
				return wire.Errorf(wire.CodeCannotWrite, "programs can only read there")
			}
			return nil
		}
		tr := b.finish(b.create("", at(there, ""), at(here, "a")).ID)
		if it := b.items(tr.ID, "")[0]; tr.Files.Failed != 1 || it.Error.Code != wire.CodeCannotWrite || tries != 1 {
			t.Errorf("after %d tries: %+v, %+v", tries, tr.Files, it.Error)
		}
	})
}

// One part of a combine is off, with 200 things that were chosen in it. The only one in the other part goes at once.
func TestPartThatIsOff(t *testing.T) {
	for name, operation := range map[string]wire.Operation{"copy": wire.OperationCopy, "delete": wire.OperationDelete} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, _ := withLenses(t, []string{here, "c_1", "c_2"}, "both combine off=c_1:x on=c_2:y", "side alias both:")
				var sources []wire.Location
				for i := range 200 {
					b.files.servers["c_1"].put(fmt.Sprintf("x/d%d/a", i), "a")
					sources = append(sources, at("side", fmt.Sprintf("off/d%d/a", i)))
				}
				b.files.servers["c_2"].put("y/one", "one")
				b.files.servers["c_1"].down = errUnreachable
				n := wire.NewTransfer{Operation: operation, Sources: wire.Sources(append(sources, at("side", "on/one"))...)}
				if operation == wire.OperationCopy {
					n.Target = new(at(here, ""))
				}
				tr := b.request(n)
				time.Sleep(time.Minute)
				tr = b.get(tr.ID)
				isGone := b.files.is(func() bool { return b.files.servers["c_2"].files["y/one"] == nil })
				if operation == wire.OperationDelete && !isGone {
					t.Errorf("it waits for the other part: %+v, %+v", tr, tr.Reason)
				}
				if tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteUnreachable || tr.Reason.Details == nil || tr.Reason.Details.Connection != "c_1" {
					t.Errorf("got %+v, %+v", tr, tr.Reason)
				}
				if operation == wire.OperationCopy && b.count("SELECT count(*) FROM items WHERE state = 'queued'") != 1 {
					t.Error("the one in the other part was not even found")
				}
				b.files.set(func() { b.files.servers["c_1"].down = nil })
				if tr = b.finish(tr.ID); tr.Files.Done != 201 {
					t.Errorf("got %+v", tr.Files)
				}
				b.clean(t)
			})
		})
	}
}

// Programs have saved many files in a part whose server is off. What they save in another one is sent at once, also if a file has only been
// moved there.
func TestSavedBesideAPartThatIsOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1", "c_2", wire.SpoolID}, "both combine off=c_1: on=c_2:")
		p := programsOn(b, "both")
		b.files.set(func() { b.files.servers["c_1"].down = errUnreachable })
		for i := range 40 {
			p.save(fmt.Sprintf("off/%d", i), "mine", nil)
		}
		time.Sleep(time.Minute)
		p.save("on/saved", "mine", nil)
		p.do(func(tx *sql.Tx) error {
			return changes.Moved(tx, at("both", "off/39"), at("both", "on/moved"), false, 1<<40, time.Now())
		})
		p.steps.Wake()
		time.Sleep(10 * time.Minute)
		for _, name := range []string{"saved", "moved"} {
			if !b.files.is(func() bool { return b.files.servers["c_2"].files[name] != nil }) {
				t.Errorf("%s waits for the other part: %q", name, p.list())
			}
		}
		b.files.set(func() { b.files.servers["c_1"].down = nil })
		p.settled()
		b.clean(t)
	})
}

// Two parts of a combine are at one server, and nobody has the password for one of them. What was chosen in the other one goes at once.
func TestPlainPartBesideAWrongPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v", "both combine s=v: p=c_1:p")
		b.files.servers["c_1"].put("v/", "")
		b.files.servers["c_1"].put("p/plain", "plain")
		var sources []wire.Location
		for i := range 200 {
			p, err := l.Below(t.Context(), at("v", fmt.Sprint(i)), wire.File)
			if err != nil {
				t.Fatal(err)
			}
			b.files.servers["c_1"].put(p.Path, seal(p, "x"))
			sources = append(sources, at("both", fmt.Sprint("s/", i)))
		}
		l.wrong["v"] = true
		tr := b.remove(append(sources, at("both", "p/plain"))...)
		time.Sleep(time.Minute)
		if tr = b.get(tr.ID); tr.Files.Done != 1 || tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeWrongPassword {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		b.files.set(func() { l.wrong["v"] = false })
		b.Changed("v")
		if tr = b.finish(tr.ID); tr.Files.Done != 201 {
			t.Errorf("with the password: %+v", tr.Files)
		}
		b.clean(t)
	})
}

// The search for the next steps goes from one server to the next in an index, and reads no row that it does not need.
func TestNextServerIsFoundInTheIndex(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for query, want := range map[string]string{
			"SELECT min(server)" + toDo(queued) + " AND server > ?":                           "SEARCH items USING COVERING INDEX items_to_do (transfer=? AND state=? AND source_connection=? AND server>?)",
			"SELECT error" + toDo(queued) + " AND server = ? ORDER BY not_before, n LIMIT 16": "SEARCH items USING INDEX items_to_do (transfer=? AND state=? AND source_connection=? AND server=?)",
		} {
			var plan []string
			err := b.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
				plan, err = list(tx, func(row scanner) (text string, err error) { return text, row.Scan(new(int), new(int), new(int), &text) }, "EXPLAIN QUERY PLAN "+query, 1, there, "")
				return err
			})
			if err != nil || !slices.Equal(plan, []string{want}) {
				t.Errorf("%s: %q, %v", query, plan, err)
			}
		}
	})
}

// Whatever is one file or folder at the server is that for every rule, through whichever connections.
func TestSamePlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1", "c_2"}, "photos alias c_1:photos", "deep alias photos:2026", "both combine p=c_1:photos o=c_2: q=c_1:photos/2026",
			"v crypt c_1:v", "twin crypt c_1:v")
		v := b.files.servers["c_1"]
		for _, path := range []string{"photos/2026/one.txt", "photos/2026/Two.txt", "photos/2026/two.txt", "photos/b.txt", "v/"} {
			v.exact = true
			v.put(path, path)
		}
		b.refused(toCopy(at("photos", "2026"), at("c_1", "photos")), wire.CodeBadRequest, "target", `"photos" cannot be copied into itself`)
		b.refused(toCopy(at("c_1", "photos/2026"), at("photos", "")), wire.CodeBadRequest, "target", "a whole connection cannot be copied into itself")
		b.refused(toMove(at("both", "q"), at("c_1", "photos")), wire.CodeBadRequest, "target", `"photos" cannot be moved into itself`)
		b.refused(toMove(at("twin", "d"), at("v", "d/x")), wire.CodeBadRequest, "target", `"d/x" is in this folder already`)
		// The inner one would go along, and its entry in the trash would not.
		for _, test := range []struct {
			text    string
			sources []wire.Location
		}{
			{"“one.txt” is also in “2026”, which was chosen through “Server c_1”. Choose only one of them.", []wire.Location{at("c_1", "photos/2026"), at("photos", "2026/one.txt")}},
			{"“one.txt” is also in “2026”, which was chosen through “The photos”", []wire.Location{at("deep", "one.txt"), at("photos", "2026")}},
			{"“one.txt” was also chosen through “The deep”", []wire.Location{at("deep", "one.txt"), at("photos", "2026/one.txt")}},
			{"“one.txt” is also in “2026”, which was chosen through “The both”", []wire.Location{at("both", "p/2026"), at("both", "q/one.txt")}},
		} {
			b.refused(toDelete(test.sources...), wire.CodeBadRequest, "sources", test.text)
			b.refused(toMove(at("c_1", "new"), test.sources...), wire.CodeBadRequest, "sources", test.text)
		}
		b.refused(toMove(at("c_2", ""), at("both", "p/b.txt"), at("both", "o/x")), wire.CodeBadRequest, "sources", "some of these things are at the server of the target already")
		// A file that is its own target is left out, and another one that only looks like it is not.
		n := toCopy(at("photos", "2026"), at("c_1", "photos/2026/one.txt"))
		n.OnConflict = wire.Replace
		tr := b.finish(b.request(n).ID)
		if it := b.items(tr.ID, "")[0]; tr.Files.Skipped != 1 || !strings.Contains(it.Error.Message, "is its own target") {
			t.Errorf("got %+v, %+v", tr.Files, it.Error)
		}
		// Two names that differ only in case are two things in one connection.
		if tr := b.finish(b.remove(at("photos", "2026/Two.txt"), at("photos", "2026/two.txt")).ID); tr.Files.Done != 2 {
			t.Errorf("got %+v", tr.Files)
		}
		// What would replace something of itself before it was read.
		n = toCopy(at("photos", ""), at("deep", "one.txt"), at("both", "p/2026"))
		n.OnConflict = wire.Replace
		if _, err := b.Create(t.Context(), n); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("got %v", err)
		}
		b.clean(t)
	})
}

// Where one rename can bring a thing, nobody copies it, also if the user has named two connections. And between two parts of a combine on two
// servers it is a copy, although that is one connection.
func TestMeet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2"}, "photos alias c_1:photos", "deep alias photos:2026", "both combine p=c_1:photos o=c_2:other", "v crypt c_1:v", "in alias v:in")
		b.files.servers["c_1"].put("photos/2026/a", "a")
		b.files.servers["c_1"].put("photos/2026/b", "b")
		b.files.servers["c_1"].put("photos/c", "c")
		b.files.servers["c_1"].put("v/", "")
		b.files.servers["c_2"].put("other/", "")

		n := toMove(at("photos", ""), at("deep", "a"), at("c_1", "photos/2026/b"))
		n.Sources[0].Kind, n.TargetHas = wire.File, "c"
		b.files.set(func() { b.files.servers["c_1"].down = errUnreachable })
		waits := b.request(n)
		for connection, want := range map[string]int{"photos": 1, "deep": 1, "c_1": 1, "both": 0} { // as the user has named them, and as the steps do
			if uses, err := b.Uses(t.Context(), connection); err != nil || uses.Transfers != want {
				t.Errorf("%s is used %+v, %v", connection, uses, err)
			}
		}
		b.files.set(func() { b.files.servers["c_1"].down = nil })
		tr := b.finish(waits.ID)
		if tr.Originals != nil || tr.Files.Done != 2 || *tr.Target != at("photos", "") || !slices.Equal(tr.Sources, []wire.Location{at("deep", "a"), at("c_1", "photos/2026/b")}) ||
			!slices.Equal(tr.Folders, []wire.Location{at("deep", ""), at("c_1", "photos/2026"), at("photos", "")}) {
			t.Errorf("got %+v", tr)
		}
		items := b.items(tr.ID, "")
		if items[0].Source != at("deep", "a") || *items[0].Target != at("photos", "a") || items[1].Source != at("c_1", "photos/2026/b") || *items[1].Target != at("photos", "b") {
			t.Errorf("the items are %+v and %+v", items[0], items[1])
		}
		if n := len(b.files.calledFor("c_1")); slices.ContainsFunc(b.files.calledFor("c_1"), func(call string) bool { return strings.HasPrefix(call, "upload") }) {
			t.Errorf("something was copied in %d calls", n)
		}
		if uses, err := b.Uses(t.Context(), "photos"); err != nil || uses.Transfers != 0 {
			t.Errorf("after the end: %+v, %v", uses, err)
		}

		tr = b.finish(b.move(at("both", "o"), at("both", "p/a")).ID)
		wantOriginals(t, "between two parts", tr, 1, 1, 0)
		tr = b.finish(b.move(at("v", ""), at("c_1", "photos/b")).ID)
		wantOriginals(t, "into an encrypted folder", tr, 1, 1, 0)
		b.finish(b.request(wire.NewTransfer{Sources: wire.Sources(at("photos", "c")), Target: new(at("v", ""))}).ID)
		tr = b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at("v", "c")), Target: new(at("v", "")), Name: "new"}).ID)
		if tr.Originals != nil || tr.Files.Done != 1 {
			t.Errorf("a rename in an encrypted folder: %+v", tr)
		}
		if got := l.at(t, "v"); !maps.Equal(got, map[string]string{"b": "b", "new": "c"}) {
			t.Errorf("the encrypted folder has %q", got)
		}
		if got := l.at(t, "c_2"); !maps.Equal(got, map[string]string{"other/": "", "other/a": "a"}) {
			t.Errorf("the other server has %q", got)
		}
		if got := l.at(t, "photos"); !maps.Equal(got, map[string]string{"2026/": "", "c": "c"}) {
			t.Errorf("the first server has %q", got)
		}
		for path, d := range b.files.servers["c_1"].files {
			if strings.HasPrefix(path, "v/") && !isInTrash(path) && !strings.HasPrefix(d.text, "#") {
				t.Errorf("%s is not encrypted", path)
			}
		}
		b.clean(t)
	})
}

// What was deleted through another connection does not go away with the folder around it, and neither does a folder on which something is
// built. The same is so if a failed delete is tried again.
func TestFolderOfOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2"}, "photos alias c_1:photos", "deep alias photos:2026", "both combine p=c_1: o=c_2: q=c_1:photos")
		v := b.files.servers["c_1"]
		for _, path := range []string{"photos/2026/one", "photos/2026/two", "photos/b", "docs/a", "docs/sub/b", "work/x/y"} {
			v.put(path, path)
		}
		refused := func(n wire.NewTransfer, text string, connections ...string) {
			t.Helper()
			if e := b.refused(n, wire.CodeInUse, "", text); !slices.Equal(e.Details.Connections, connections) {
				t.Errorf("the connections are %q, want %q", e.Details.Connections, connections)
			}
		}
		is := "“The deep” and “The photos” are in this folder. Remove these connections first, or choose what is beside it."
		refused(toDelete(at("c_1", "photos")), strings.Replace(is, "“The deep” and “The photos”", "“The both”, “The deep” and “The photos”", 1), "both", "deep", "photos")
		refused(toMove(at("c_1", "docs"), at("c_1", "photos")), "are in this folder", "both", "deep", "photos")
		refused(toMove(at("c_2", ""), at("photos", "2026")), "“The deep” is in this folder. Remove that connection first", "deep")
		refused(toDelete(at("c_1", "docs"), at("photos", "2026")), "“The deep” is in “2026”", "deep")

		// Through one connection, and then the folder around it through another one, in both directions.
		b.finish(b.remove(at("photos", "2026/one")).ID)
		b.finish(b.remove(at("both", "p/docs/sub/b")).ID)
		refused(toDelete(at("c_1", "docs/sub")), "“sub” holds things that were deleted through “The both”. Put them back or delete them for good there first.", "both")
		refused(toMove(at("c_2", ""), at("c_1", "docs")), "“docs” holds things", "both")
		refused(toMove(at("c_1", "work"), at("c_1", "docs")), "“docs” holds things", "both")
		b.finish(b.remove(at("c_1", "work/x/y")).ID)
		refused(toDelete(at("both", "p/work/x")), "“x” holds things that were deleted through “Server c_1”", "c_1")
		b.finish(b.putBack(b.trash("c_1")[0].Transfer).ID)
		if tr := b.finish(b.remove(at("both", "p/docs"), at("both", "p/work/x")).ID); tr.Files.Done != 2 {
			t.Errorf("its own things go along: %+v", tr.Files)
		}

		// The delete fails, and before it is tried again, somebody builds something there, or deletes something in it.
		for _, path := range []string{"later/a", "last/a", "last/b"} {
			b.files.set(func() { v.put(path, path) })
		}
		b.files.set(func() { b.files.refuse = func(Move) error { return wire.Errorf(wire.CodeRemoteDenied, "no") } })
		first, second := b.finish(b.remove(at("c_1", "later")).ID), b.finish(b.remove(at("c_1", "last")).ID)
		b.files.set(func() { b.files.refuse = nil })
		l.build(t, "new alias c_1:later")
		b.finish(b.remove(at("both", "p/last/a")).ID)
		if _, err := b.Retry(t.Context(), first.ID); !strings.Contains(wantCode(t, err, wire.CodeInUse).Message, "“The new” is in this folder") {
			t.Errorf("got %v", err)
		}
		if _, err := b.Retry(t.Context(), second.ID); !strings.Contains(wantCode(t, err, wire.CodeInUse).Message, "deleted through “The both”") {
			t.Errorf("got %v", err)
		}
		b.clean(t)
	})
}

// If nobody knows whether something was moved, it can be at both places, and neither of them goes away through another connection.
func TestFolderWithADoubt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1"}, "all alias c_1:")
		v := b.files.servers["c_1"]
		for _, path := range []string{"from/d/x", "to/x", "gone"} {
			v.put(path, path)
		}
		b.finish(b.remove(at("all", "from/d/x")).ID) // so that a move of the folder matters for the trash
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "move c_1:from/d") {
				return wire.Errorf(wire.CodeRemoteError, "the server says nothing that makes sense")
			}
			return nil
		}
		b.finish(b.move(at("all", "to"), at("all", "from/d")).ID)
		if n := b.count("SELECT count(*) FROM doubts"); n == 0 {
			t.Fatal("there is no doubt")
		}
		b.files.set(func() { b.files.hook = nil })
		for _, folder := range []string{"from", "to"} {
			e := b.refused(toDelete(at("c_1", folder)), wire.CodeInUse, "", "holds things that were deleted through “The all”")
			if !slices.Equal(e.Details.Connections, []string{"all"}) {
				t.Errorf("%s: %+v", folder, e.Details)
			}
		}
		if tr := b.finish(b.remove(at("c_1", "gone")).ID); tr.Files.Done != 1 {
			t.Errorf("a file beside it: %+v", tr.Files)
		}
	})
}

// Somebody takes something out of the trash that was deleted through another connection, or through another part of a combine. If nobody heard how
// that has ended, its entry would not say so, and an erase could take the only one there is. So it is refused. A copy takes nothing away.
func TestMoveOutOfTheTrashOfAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "n alias c_1:d", "n2 alias c_1:d", "both combine p=c_1:d w=c_1:")
		type way struct{ connection, prefix string } // prefix is what comes before a path in d
		in := func(w way, path string) wire.Location { return at(w.connection, w.prefix+path) }
		plain, alias, part, whole := way{"c_1", "d/"}, way{"n", ""}, way{"both", "p/"}, way{"both", "w/d/"}
		for i, test := range []struct {
			by, through, to way
			isRefused       bool
		}{
			{alias, plain, plain, true}, {plain, alias, alias, true}, {alias, way{"n2", ""}, alias, true}, {part, whole, whole, true}, {part, plain, plain, true},
			{plain, plain, plain, false}, {alias, alias, alias, false}, {part, part, part, false},
			// The steps work where both ways meet, so the doubt would belong to that connection.
			{alias, alias, plain, true}, {plain, alias, plain, false},
		} {
			x, y, out := fmt.Sprint("x", i), fmt.Sprint("y", i), fmt.Sprint("out", i)
			b.files.set(func() {
				for _, path := range []string{x + "/in", x + "/deep/", y, out + "/"} {
					b.files.servers["c_1"].put("d/"+path, path)
				}
			})
			deleted := b.finish(b.remove(in(test.by, x), in(test.by, y)).ID)
			place := map[string]string{}
			for _, e := range b.trash("") {
				if e.Transfer == deleted.ID {
					place[strings.TrimPrefix(e.Path, test.by.prefix)] = strings.TrimPrefix(e.Place, test.by.prefix)
				}
			}
			for path, kind := range map[string]wire.EntryKind{place[x] + "/in": wire.File, place[x] + "/deep": "", place[y]: wire.File} {
				source := in(test.through, path)
				if tr := b.finish(b.create("", at(here, ""), source).ID); tr.Files.Failed+tr.Files.Skipped != 0 {
					t.Errorf("%+v: a copy of %s: %+v", test, path, tr.Files)
				}
				n := ofKind(toMove(in(test.to, out), source), kind)
				if !test.isRefused {
					if tr := b.finish(b.request(n).ID); tr.Files.Failed != 0 {
						t.Errorf("%+v: %s: %+v, %q", test, path, tr.Files, b.problems(tr.ID))
					}
					continue
				}
				e := b.refused(n, wire.CodeInUse, "", "was deleted through “"+l.Label(test.by.connection)+"”")
				if !slices.Equal(e.Details.Connections, []string{test.by.connection}) {
					t.Errorf("%+v: %s: %+v", test, path, e.Details)
				}
			}
		}
		b.clean(t)
	})
}

// As long as the store of the connections is locked, nobody knows what is built on a folder of this computer. Files go as before.
func TestFolderWhileTheStoreIsLocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "mine alias local:home/docs")
		v := b.files.servers[here]
		for _, path := range []string{"home/docs/a", "home/b", "home/c", "old/x"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(here, "old")).ID)
		b.finish(b.remove(at(here, "home/c")).ID)
		ids := map[string]string{}
		for _, e := range b.trash(here) {
			ids[e.Path] = e.ID
		}
		b.files.set(func() { l.store.isLocked = true })
		b.refused(toDelete(at(here, "home")), wire.CodeStoreLocked, "", "locked") // nobody has said that it is a folder
		b.refused(ofKind(toMove(at(here, "new"), at(here, "home")), wire.Folder), wire.CodeStoreLocked, "", "locked")
		if _, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{ids["old"]}}); wire.CodeOf(err) != wire.CodeStoreLocked {
			t.Errorf("an erase of a folder: %v", err)
		}
		if tr := b.finish(b.request(ofKind(toDelete(at(here, "home/b")), wire.File)).ID); tr.Files.Done != 1 {
			t.Errorf("a file: %+v", tr.Files)
		}
		tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{ids["home/c"]}})
		if err != nil || b.finish(tr.ID).Files.Done != 1 {
			t.Errorf("an erase of a file: %+v, %v", tr, err)
		}
		b.files.set(func() { l.store.isLocked = false })
		b.refused(toDelete(at(here, "home")), wire.CodeInUse, "", "“The mine” is in this folder")
		if tr := b.finish(b.remove(at(here, "home/docs/a")).ID); tr.Files.Done != 1 {
			t.Errorf("a file in it: %+v", tr.Files)
		}
		b.clean(t)
	})
}

// A transfer is in the way of another one if both work at one place, through whichever connections.
func TestInUseThroughLenses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "photos alias c_1:photos", "v crypt c_1:v", "in alias v:in")
		var asksDisk atomic.Bool
		l.WithoutLinks = func(at wire.Location) wire.Location { asksDisk.Store(true); return at }
		b.files.servers["c_1"].put("photos/a/b", strings.Repeat("b", 1000)) // both take some minutes
		b.files.servers["c_1"].put("v/", "")
		b.files.servers[here].put("big", strings.Repeat("x", 1000))
		b.files.slowly()
		inVault := b.create("", at("v", ""), at(here, "big"))
		copying := b.create("", at(here, ""), at("photos", "a"))
		time.Sleep(5 * time.Second)
		for _, test := range []struct {
			n  wire.NewTransfer
			id string
		}{
			{toDelete(at("c_1", "photos/a")), copying.ID},
			{toMove(at("c_1", ""), at("c_1", "photos/a/b")), copying.ID},
		} {
			if e := b.refused(test.n, wire.CodeInUse, "", "because another transfer still works with it"); e.Details.Transfer != test.id {
				t.Errorf("%v: it names %q", test.n.Sources, e.Details.Transfer)
			}
		}
		takes := func(what string, at wire.Location, orFills bool, want string) {
			t.Helper()
			asksDisk.Store(false)
			if got, _, err := b.Takes(t.Context(), []wire.Location{at}, orFills); err != nil || got != want || asksDisk.Load() {
				t.Errorf("%s: %q, %v; want %q; it has asked a disk about a server: %v", what, got, err, want, asksDisk.Load())
			}
		}
		takes("a copy takes nothing", at("c_1", "photos/a"), false, "")
		takes("but it writes into the vault", at("c_1", "v"), true, inVault.ID)
		takes("also below that", at("in", ""), true, "")
		takes("and reads here", at("c_1", "photos"), true, "")
		if got, folder, err := b.Takes(t.Context(), []wire.Location{at("c_1", "beside"), at("c_1", "v"), at("c_1", "photos")}, true); got != inVault.ID || folder != at("c_1", "v") || err != nil {
			t.Errorf("one of three: %q in %v, %v", got, folder, err)
		}
		for _, id := range []string{inVault.ID, copying.ID} {
			b.finish(id)
		}
		b.files.set(func() { b.files.servers["c_1"].down = errUnreachable })
		gone := b.remove(at("photos", "a"))
		takes("a delete that waits", at("c_1", "photos/a/deep/er"), false, gone.ID)
		takes("beside it", at("c_1", "photos/b"), false, "")
		takes("around it", at("c_1", "photos"), false, "")
		takes("its trash is there", at("c_1", "photos"), true, gone.ID)
		if _, err := b.Pause(t.Context(), gone.ID); err != nil {
			t.Fatal(err)
		}
		takes("paused", at("c_1", "photos/a"), false, gone.ID)
		if _, err := b.Cancel(t.Context(), gone.ID); err != nil {
			t.Fatal(err)
		}
		takes("cancelled", at("c_1", "photos/a"), false, "")
	})
}

// A program has saved something through one connection, and nobody has sent it yet. Whoever makes something new without a transfer hears of
// that under every name that the place has, or what the program has saved would get the name of a conflict.
func TestNewBesideWhatWasSavedThroughAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2", wire.SpoolID}, "v crypt c_1:v", "a alias v:docs", "both combine p=c_1: o=c_2:", "plain alias c_1:v")
		b.files.servers["c_1"].put("v/", "")
		sealed, err := l.Below(t.Context(), at("v", "docs/new/letter.txt"), wire.File)
		if err != nil {
			t.Fatal(err)
		}
		inner := strings.TrimPrefix(sealed.Path, "v/")
		folder, _ := split(inner)
		p := programsOn(b, "v")
		p.save("docs/new/letter.txt", "mine", nil)
		for _, test := range []struct {
			at     wire.Location
			kind   wire.EntryKind
			isFree bool
		}{
			{at("v", "docs/new/letter.txt"), wire.File, false},
			{at("a", "new/letter.txt"), wire.File, false},
			{at("a", "new/letter.txt"), wire.Folder, false},
			{at("a", "new/Letter.txt"), wire.File, true}, // which is another name when it is encrypted
			{at("a", "new/letter.txt/below"), wire.File, false},
			{at("a", "new/letter.txt/below"), wire.Folder, false},
			{at("a", "new"), wire.File, false},
			{at("a", "new"), wire.Folder, true}, // which the queue makes too when it sends the letter
			{at("a", "new/other.txt"), wire.File, true},
			{at("c_1", sealed.Path), wire.File, false},
			{at("c_1", strings.ToUpper(sealed.Path)), wire.File, false}, // nobody has asked the server
			{at("both", "p/"+sealed.Path), wire.File, false},
			{at("plain", inner), wire.Folder, false},
			{at("plain", folder), wire.File, false},
			{at("plain", folder), wire.Folder, true},
			{at("plain", "docs/new/letter.txt"), wire.File, true},
			{at("both", "o/"+sealed.Path), wire.File, true},
			{at("c_2", "docs/new/letter.txt"), wire.File, true},
		} {
			if err := b.IsFree(t.Context(), test.at, test.kind); (err == nil) != test.isFree || err != nil && wire.CodeOf(err) != wire.CodeInUse {
				t.Errorf("a new %s at %v: %v", test.kind, test.at, err)
			}
		}
		b.files.servers["c_1"].put("v/"+folder+"/", "")
		p.settled()
		if err := b.IsFree(t.Context(), at("a", "new/letter.txt"), wire.File); err != nil {
			t.Errorf("after it was sent: %v", err)
		}
		b.clean(t)
	})
}

// rclone opens a union and a chunker itself, so each has a gate of its own. But their files are in folders of other connections, and nobody
// takes these away while something is copied out of them.
func TestCopyOutOfAUnion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1", "c_2", "u", "k"}, "u union c_1:x c_2:y", "k chunker c_1:parts")
		b.files.servers["u"].put("d/a", strings.Repeat("a", 1000))
		b.files.servers["k"].put("big", strings.Repeat("b", 1000))
		for _, path := range []string{"x/d/a", "x/e", "parts/big", "parts/big.rclone_chunk.001", "z"} {
			b.files.servers["c_1"].put(path, path)
		}
		b.files.servers["c_2"].put("y/d/a", "a")
		b.files.slowly()
		b.refused(toCopy(at("c_2", "y/d/new"), at("u", "d")), wire.CodeBadRequest, "target", "cannot be copied into itself")
		all := map[string]string{"u": b.create("", at(here, ""), at("u", "d")).ID, "k": b.create("", at(here, ""), at("k", "big")).ID}
		time.Sleep(10 * time.Second)
		for from, places := range map[string][]wire.Location{"u": {at("c_1", "x/d"), at("c_2", "y/d/a"), at("c_1", "x")}, "k": {at("c_1", "parts/big.rclone_chunk.001"), at("c_1", "parts")}} {
			for _, place := range places {
				if place.Path == "x" || place.Path == "parts" {
					b.refused(toDelete(place), wire.CodeInUse, "", "“The "+from+"” is in this folder")
				} else if e := b.refused(toDelete(place), wire.CodeInUse, "", "another transfer still works with it"); e.Details.Transfer != all[from] {
					t.Errorf("%v: it names %q", place, e.Details.Transfer)
				}
			}
		}
		if tr := b.finish(b.remove(at("c_1", "x/e"), at("c_1", "z")).ID); tr.Files.Done != 2 {
			t.Errorf("what is beside them: %+v", tr.Files)
		}
		b.files.set(func() { b.files.servers["c_1"].down = errUnreachable }) // the union says by itself whether it can go on
		for _, id := range all {
			if tr := b.finish(id); tr.Files.Done != 1 {
				t.Errorf("got %+v", tr.Files)
			}
		}
	})
}

// To encrypt a name takes time, and a request is compared with thousands of things while everybody waits for the database. So it asks only once
// for the folders in the trash that all of them have.
func TestManyThingsInOneEncryptedFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2"}, "v crypt c_1:v")
		b.files.servers["c_1"].down = errUnreachable
		const many = 300
		var things []wire.Source
		for i := range many {
			things = append(things, wire.Source{Location: at("v", fmt.Sprintf("d/%d", i)), Kind: wire.File})
		}
		b.request(wire.NewTransfer{Operation: wire.OperationDelete, Sources: things})
		time.Sleep(time.Second)
		l.counts(map[wire.Location]int{})
		b.request(ofKind(toDelete(at("c_2", "x")), wire.File))
		covered := l.counts(nil)
		for at, n := range covered {
			if n > many/10 {
				t.Errorf("it was worked out %d times where %v is", n, at)
			}
		}
		if len(covered) < many {
			t.Errorf("the request was compared with %d places only", len(covered))
		}
	})
}

// Two uploads on their way to one name through two connections do not notice each other at the server. The second one waits, and then gets
// another name, also for a file that lies in an encrypted folder.
func TestTwoUploadsToOnePlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v", "a alias v:", "n alias c_1:")
		b.files.servers["c_1"].put("v/", "")
		b.files.servers[here].put("one/x.txt", strings.Repeat("1", 40))
		b.files.servers[here].put("two/x.txt", strings.Repeat("2", 40))
		b.files.slowly()
		var most int
		b.files.set(func() {
			slow := b.files.hook
			b.files.hook = func(ctx context.Context, call string) error {
				b.files.set(func() { most = max(most, b.files.active) })
				return slow(ctx, call)
			}
		})
		for _, connections := range [][2]string{{"v", "a"}, {"c_1", "n"}} {
			first, second := b.create("", at(connections[0], ""), at(here, "one/x.txt")), b.create("", at(connections[1], ""), at(here, "two/x.txt"))
			for _, id := range []string{first.ID, second.ID} {
				if tr := b.finish(id); tr.Files.Done != 1 {
					t.Errorf("%q: got %+v", connections, tr.Files)
				}
			}
			got := l.at(t, connections[0])
			if len(got["x.txt"]) != 40 || len(got["x (2).txt"]) != 40 || got["x.txt"] == got["x (2).txt"] {
				t.Errorf("%q: there is %q", connections, got)
			}
		}
		if most != 1 {
			t.Errorf("%d uploads at one time to one name", most)
		}
		b.clean(t)
	})
}

// A file and its encrypted copy lie side by side in one folder at the server, and there they are two, whatever the user sees. The same file
// through two connections is still found out, also if nobody knows under which name its parts are stored.
func TestReplaceBesideThePlainFile(t *testing.T) {
	for _, test := range []struct {
		name        string
		from, to    string
		unencrypted bool
		isOne       bool
	}{
		{name: "into the encrypted folder", from: "c_1:v", to: "v:"},
		{name: "through another connection", from: "c_9:v", to: "v:"},
		{name: "with readable names", from: "c_1:v", to: "r:"},
		{name: "out of it", from: "v:", to: "c_9:v", unencrypted: true},
		{name: "the same encrypted file", from: "v:", to: "w:", isOne: true},
		{name: "parts of a file", from: "k:", to: "c_1:v", isOne: true, unencrypted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_1", "c_9", "k"}, "v crypt c_1:v", "w crypt c_9:v", "r readable c_1:v", "k chunker c_9:v")
				b.files.aliases = map[string]wire.Location{"c_9": at("c_1", ""), "k": at("c_1", "v")}
				b.files.servers["c_1"].put("v/", "")
				place := func(text string) wire.Location {
					connection, path, _ := strings.Cut(text, ":")
					return at(connection, path)
				}
				from, to := place(test.from), place(test.to)
				var sources []wire.Location
				for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
					for where, text := range map[wire.Location]string{from: "new", to: "old"} {
						p, err := l.Below(t.Context(), at(where.Connection, join(where.Path, name)), wire.File)
						if err != nil {
							t.Fatal(err)
						}
						b.files.servers["c_1"].put(b.files.real(p.Location).Path, seal(p, text+" "+name))
					}
					sources = append(sources, at(from.Connection, join(from.Path, name)))
				}
				n := toCopy(to, sources...)
				n.OnConflict, n.Unencrypted = wire.Replace, test.unencrypted
				tr := b.finish(b.request(n).ID)
				done := int64(3)
				if test.isOne {
					done = 0
				}
				reasons := b.reasons(tr.ID, wire.ItemSkipped) // out of the encrypted folder, also what is not encrypted there
				if tr.Files.Done != done || tr.Files.Replaced != done || test.isOne != strings.Contains(reasons["a.txt"], "is the same file as") {
					t.Errorf("got %+v, %q", tr.Files, reasons)
				}
				p, err := l.Below(t.Context(), at(to.Connection, join(to.Path, "a.txt")), wire.File)
				if err != nil {
					t.Fatal(err)
				}
				if text := b.files.servers["c_1"].files[b.files.real(p.Location).Path].text; !test.isOne && text != seal(p, "new a.txt") {
					t.Errorf("the target has %q", text)
				}
			})
		})
	}
}

// A name in an encrypted folder is longer at the server, so a number at its end has less room.
func TestLongNamesInAnEncryptedFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
		b.files.servers["c_1"].put("v/", "")
		name := strings.Repeat("n", 139) + ".txt" // as long as it can be
		b.files.servers[here].put(name, "x")
		for range 2 {
			b.finish(b.create("", at("v", ""), at(here, name)).ID)
		}
		got := slices.Collect(maps.Keys(l.at(t, "v")))
		slices.Sort(got)
		if want := []string{strings.Repeat("n", 135) + " (2).txt", name}; !slices.Equal(got, want) {
			t.Errorf("got %q", got)
		}
	})
}

// What is not encrypted in an encrypted folder is left out by a copy, keeps an original at its place, and takes no name at the target.
func TestForeignEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
		b.files.servers["c_1"].put("v/", "")
		b.files.servers[here].put("d/.DS_Store", "mine")
		b.files.servers[here].put("d/a", "a")
		b.finish(b.create("", at("v", ""), at(here, "d")).ID)
		p, _ := l.Below(t.Context(), at("v", "d"), wire.Folder)
		b.files.set(func() { b.files.servers["c_1"].put(p.Path+"/.DS_Store", "of a Mac") })
		unfinished := "fb-" + strings.Repeat("a", 26) + ".partial"
		b.files.set(func() { b.files.servers["c_1"].put("v/"+unfinished, "of another computer") })
		if text := b.items(b.finish(b.create("", at(here, ""), at("v", "")).ID).ID, wire.ItemSkipped)[0].Error.Message; text != `"`+unfinished+`" has the name of an unfinished copy of filebridge, so it was left out` {
			t.Errorf("an unfinished copy: %s", text)
		}

		b.files.servers[here].put("out/", "")
		tr := b.finish(b.create("", at(here, "out"), at("v", "d")).ID)
		if tr.Files != (wire.FileCounts{Total: 3, Done: 2, Skipped: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		skipped := b.items(tr.ID, wire.ItemSkipped)
		if len(skipped) != 1 || skipped[0].Error.Message != `".DS_Store" is not encrypted with the password of this folder, so it was left out` {
			t.Errorf("skipped %+v", skipped)
		}
		b.files.mu.Lock()
		if got := b.files.servers[here].files["out/d/.DS_Store"]; got == nil || got.text != "mine" {
			t.Errorf("the one with the same name is %+v", got)
		}
		b.files.mu.Unlock()

		tr = b.finish(b.move(at(here, "out"), at("v", "d")).ID)
		if it := b.items(tr.ID, wire.ItemFailed)[0]; !strings.Contains(it.Error.Message, "is not encrypted with the password of this folder. Take it out of the folder") {
			t.Errorf("a move: %+v", it.Error)
		}
		b.files.set(func() { b.files.servers["c_1"].put(p.Path+"/b", "of somebody else") })
		b.files.servers[here].put("b", "b")
		b.finish(b.create("", at("v", "d"), at(here, "d/a"), at(here, "b")).ID)
		if got := l.at(t, "v"); !maps.Equal(got, map[string]string{"d/": "", "d/.DS_Store": "mine", "d/a": "a", "d/a (2)": "a", "d/b": "b"}) {
			t.Errorf("the folder has %q", got)
		}
		b.files.servers[here].put("moved/", "")
		tr = b.finish(b.move(at(here, "moved"), at("v", "d/b")).ID) // the foreign one with this path is none of two with one name
		if got := b.files.servers["c_1"].files[p.Path+"/b"]; tr.Files != (wire.FileCounts{Total: 1, Done: 1}) || got == nil || got.text != "of somebody else" || l.at(t, "v")["d/b"] != "" {
			t.Errorf("one beside a foreign one: %+v, %+v", tr.Files, b.items(tr.ID, ""))
		}

		// The folder is read once more, and by then one of ours has the path of the foreign one.
		q, _ := l.Below(t.Context(), at("v", "e"), wire.Folder)
		b.files.set(func() {
			v := b.files.servers["c_1"]
			v.put(q.Path+"/x", "of somebody else")
			v.hidden[q.Path] = "one folder in it says nothing"
			b.files.servers[here].put("again/", "")
		})
		tr = b.finish(b.create("", at(here, "again"), at("v", "e")).ID)
		b.files.servers[here].put("x", "x")
		b.finish(b.create("", at("v", "e"), at(here, "x")).ID)
		b.files.set(func() { b.files.servers["c_1"].hidden = map[string]string{} })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		tr = b.finish(tr.ID)
		b.files.mu.Lock()
		if got := b.files.servers[here].files["again/e/x"]; got == nil || got.text != "x" {
			t.Errorf("it was taken for the foreign one: %+v, %+v", got, tr.Files)
		}
		b.files.mu.Unlock()
		b.clean(t)
	})
}

// A delete through two connections puts things of both into one folder of the trash. A server that can only delete that as a whole must not
// take what belongs to the other one.
func TestEraseBesideAnotherConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "n alias c_1:", "both combine p=c_1: q=c_1:")
		v := b.files.servers["c_1"]
		v.together = true
		for _, path := range []string{"a", "b", "c", "d"} {
			v.put(path, path)
		}
		for _, sources := range [][2]wire.Location{{at("c_1", "a"), at("n", "b")}, {at("both", "p/c"), at("both", "q/d")}} {
			b.finish(b.remove(sources[0], sources[1]).ID)
			_, own := split(sources[0].Path)
			i := slices.IndexFunc(b.trash(""), func(e wire.TrashEntry) bool {
				return e.Connection == sources[0].Connection && e.Path == sources[0].Path
			})
			tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.trash("")[i].ID}})
			if err != nil {
				t.Fatal(err)
			}
			if tr = b.finish(tr.ID); tr.Files.Failed != 1 || b.items(tr.ID, "")[0].Error.Code != wire.CodeCannotErase {
				t.Errorf("%s: got %+v", own, tr.Files)
			}
			if n := b.files.is(func() bool { return len(v.files) == 4 }); !n {
				t.Fatal("something of the other connection is gone")
			}
		}
		if b.files.is(func() bool { return l.saysWhole }) { // a real one only looks at the folder once more, and that can be too early
			t.Error("the server was told that there is nothing else in the folder")
		}
		b.files.set(func() { v.put("alone", "alone") })
		b.finish(b.remove(at("n", "alone")).ID)
		tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.trash("n")[0].ID}})
		if err != nil || b.finish(tr.ID).Files.Done != 1 || !b.files.is(func() bool { return l.saysWhole }) {
			t.Errorf("the only thing in its folder: %+v, %v", tr, err)
		}
	})
}

// Two things of one folder are deleted through two connections, so both go into one folder in the trash. One of them has gone away meanwhile, and
// its step does not take that folder from the other one, which has it already.
func TestFolderInTheTrashOfTwoConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1"}, "n alias c_1:docs")
		v := b.files.servers["c_1"]
		v.put("docs/a", "a")
		v.put("docs/b", "b")
		b.files.before("move c_1:docs/a", func() error { time.Sleep(time.Second); return nil })
		b.files.before("move c_1:docs/b", func() error {
			b.files.set(func() { delete(v.files, "docs/a") })
			time.Sleep(3 * time.Second)
			return nil
		})
		begun := time.Now()
		if tr := b.finish(b.remove(at("c_1", "docs/a"), at("n", "b")).ID); tr.Files.Done != 1 || tr.Files.Failed != 1 {
			t.Errorf("got %+v", tr.Files)
		}
		if n := b.files.count("move c_1:docs/b"); n != 1 || time.Since(begun) > firstPause {
			t.Errorf("the second one was moved %d times, in %v", n, time.Since(begun))
		}
		b.clean(t)
	})
}

// As above, but both things have gone away meanwhile, and the one that ends last takes the folder away. So a third one that comes later asks for it
// anew, also through the connection that has left it to the other one.
func TestFolderInTheTrashThatAnotherConnectionTakesAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1"}, "n alias c_1:docs")
		v := b.files.servers["c_1"]
		sources := []wire.Location{at("c_1", "docs/a"), at("n", "b")}
		for i := range 10 { // these go first, and take longer
			name := fmt.Sprintf("sub/%d", i)
			v.put("docs/"+name, name)
			sources = append(sources, at("n", name))
			b.files.before("move c_1:docs/"+name, func() error { time.Sleep(4 * time.Second); return nil })
		}
		for name, takes := range map[string]time.Duration{"docs/a": 2 * time.Second, "docs/b": time.Second} {
			v.put(name, name)
			b.files.before("move c_1:"+name, func() error {
				b.files.set(func() { delete(v.files, name) })
				time.Sleep(takes)
				return nil
			})
		}
		v.put("docs/z", "z")
		if tr := b.finish(b.remove(append(sources, at("n", "z"))...).ID); tr.Files.Done != 11 || tr.Files.Failed != 2 {
			t.Errorf("got %+v", tr.Files)
		}
		if n := b.files.count("move c_1:docs/z"); n != 1 {
			t.Errorf("the third one was moved %d times", n)
		}
		b.clean(t)
	})
}

// While one connection deletes for good in a folder of the trash, what another one has there stays when everything is to go, and the rest goes.
func TestEraseEverythingBesideAnotherErase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1"}, "n alias c_1:")
		v := b.files.servers["c_1"]
		for _, path := range []string{"a", "b", "c/x"} {
			v.put(path, path)
		}
		b.finish(b.remove(at("c_1", "a"), at("n", "b")).ID)
		b.finish(b.remove(at("c_1", "c/x")).ID)
		b.files.set(func() { v.takes = time.Hour })
		first, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.trash("n")[0].ID}})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		page, err := b.Trash(t.Context(), wire.TrashFilter{}, "")
		if err != nil || page.Totals.Things != 1 || page.Totals.Left != 2 {
			t.Fatalf("got %+v, %v", page.Totals, err)
		}
		second, err := b.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{Seen: page.Totals.Seen}})
		if err != nil {
			t.Fatal(err)
		}
		b.finish(second.ID)
		b.finish(first.ID)
		if left := b.trash(""); len(left) != 1 || left[0].Path != "a" {
			t.Errorf("the list has %+v", left)
		}
		b.clean(t)
	})
}

// A move that has copied is known by its row, and not by the ids of its connections: with another part of a combine they are the same.
func TestApartAfterACrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2"}, "both combine p=c_1: o=c_2:")
		for i := range 6 {
			b.files.servers["c_1"].put(fmt.Sprintf("d/%d", i), strings.Repeat("x", 20))
		}
		b.files.slowly()
		tr := b.move(at("both", "o"), at("both", "p/d"))
		if tr.Originals == nil || tr.Originals.Total != 1 {
			t.Errorf("the answer does not say that it copies: %+v", tr)
		}
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 1 })
		b.crash()
		wantOriginals(t, "after a crash", b.finish(tr.ID), 1, 1, 0)
		if got := l.at(t, "c_2"); len(got) != 7 {
			t.Errorf("the target has %q", got)
		}
		b.clean(t)
	})
}

// An object store does in many steps what another server does in one, and a combine can show both. Each thing is moved, deleted, put back and
// deleted for good in the way of its own server.
func TestObjectStoreThroughLenses(t *testing.T) {
	for _, way := range []wire.Way{wire.WayCopy, wire.WayVersions} {
		t.Run(string(way), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, there, "c_2"}, "n alias c_1:b", "both combine s=n: o=c_2:dir")
				v := b.bucketed(way)
				before := album(v)
				b.files.servers["c_2"].put("dir/y", "y")

				b.refused(toDelete(at(there, "b")), wire.CodeInUse, "", "are in this folder")
				tr := b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at("both", "s/photos")), Target: new(at("n", "")), Name: "pictures"}).ID)
				if got := v.everything(); tr.Originals != nil || !maps.Equal(got, movedIn(before, "b/photos", "b/pictures")) {
					t.Errorf("after the rename: %+v, %v", tr, got)
				}
				b.files.set(func() { b.files.servers["c_2"].put("dir/z", "z") })
				tr = b.finish(b.move(at("both", "s"), at("both", "o/z")).ID)
				wantOriginals(t, "from the other server", tr, 1, 1, 0)
				if got := l.at(t, "n")["z"]; got != "z" {
					t.Errorf("the copy in the store has %q", got)
				}
				b.finish(b.remove(at("n", "z")).ID)
				now := movedIn(before, "b/photos", "b/pictures")
				if way == wire.WayCopy {
					now["b/.filebridge-trash/op/z"] = "z"
				}

				deleted := b.finish(b.remove(at("both", "s/pictures"), at("both", "s/one.txt"), at("both", "o/y")).ID)
				if back := b.finish(b.putBack(deleted.ID).ID); back.Files.Done != 3 {
					t.Errorf("put back: %+v, %q", back.Files, b.problems(back.ID))
				}
				if got := v.everything(); !maps.Equal(got, now) || l.at(t, "c_2")["dir/y"] != "y" {
					t.Errorf("after all is back: %v", got)
				}
				b.finish(b.remove(at("both", "s/pictures"), at("n", "one.txt"), at("both", "o/y")).ID)
				var ids []string
				for _, e := range b.trash("") {
					ids = append(ids, e.ID)
				}
				gone, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: ids})
				if err != nil {
					t.Fatal(err)
				}
				if gone = b.finish(gone.ID); gone.Files.Failed != 0 || len(b.trash("")) != 0 {
					t.Errorf("deleted for good: %+v, %q", gone.Files, b.problems(gone.ID))
				}
				if got := v.everything(); !maps.Equal(got, map[string]string{"b/other/x": "content of b/other/x"}) || len(l.at(t, "c_2")) != 1 {
					t.Errorf("at the end: %v, %v", got, l.at(t, "c_2"))
				}
				b.wantNoRest("at the end")
			})
		})
	}
}

// A bucket with versions only hides what is deleted. That stays where it is when the folder around it goes, whoever has deleted it.
func TestFolderWithHiddenThingsOfAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, there}, "n alias c_1:b")
		v := b.bucketed(wire.WayVersions)
		for _, path := range []string{"b/d/a", "b/d/keep"} {
			v.put(path, path)
		}
		b.finish(b.remove(at("n", "d/a")).ID)
		around := b.finish(b.remove(at(there, "b/d")).ID)
		ids := map[string]string{}
		for _, e := range b.trash("") {
			ids[e.Path] = e.ID
		}
		gone, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{ids["b/d"]}})
		if err != nil || around.Files.Done != 1 || b.finish(gone.ID).Files.Done != 1 {
			t.Fatalf("the folder: %+v, for good: %+v, %v", around.Files, gone.Files, err)
		}
		back, err := b.RestoreTrash(t.Context(), []string{ids["d/a"]})
		if err != nil || b.finish(back.ID).Files.Done != 1 || !b.files.is(func() bool { return maps.Equal(v.everything(), map[string]string{"b/d/a": "b/d/a"}) }) {
			t.Errorf("what was in it: %+v, %v", back.Files, err)
		}
		b.wantNoRest("at the end")
	})
}

// The engine ends in the middle of a copy from a server to this computer, and at the next start nobody has the key of the store. What is left of
// the copy is here, so it goes without the store. If a step needs that all the same, it is not tried again and again without a pause.
func TestRestOfACopyWithALockedStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "n alias c_1:d")
		b.files.servers["c_1"].put("d/a", strings.Repeat("a", 1000))
		b.files.slowly()
		tr := b.create("", at(here, ""), at("n", "a"))
		time.Sleep(5 * time.Second)
		b.close()
		if len(b.files.servers[here].files) != 2 { // and the marker
			t.Fatalf("there is no rest: %v", b.files.servers[here].files)
		}
		l.store.isLocked = true
		began, discards := time.Now(), 0
		b.files.hook = func(_ context.Context, call string) error {
			switch {
			case strings.HasPrefix(call, "discard") && time.Since(began) < 30*time.Second: // no gate of the step is shut for that
				if discards++; discards > 100 { // or it would hold up the test
					time.Sleep(time.Second)
				}
				return errStoreLocked
			case !strings.Contains(call, " local"):
				return errStoreLocked
			}
			return nil
		}
		b.open()
		time.Sleep(time.Minute)
		if tr = b.get(tr.ID); len(b.files.servers[here].files) != 1 || discards > 10 || tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeStoreLocked {
			t.Errorf("got %+v, %+v after %d tries; here is %v", tr, tr.Reason, discards, b.files.servers[here].files)
		}
	})
}

// Each part of a combine compares names in the way of its own server.
func TestNamesInEachPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2"}, "both combine p=c_1: o=c_2:")
		b.files.servers["c_1"].names.IgnoreCase = true
		b.files.servers[here].put("d/A.txt", "A")
		b.files.servers[here].put("d/a.txt", "a")
		for part, want := range map[string][]string{"p": {"p/d/A.txt", "p/d/a (2).txt"}, "o": {"o/d/A.txt", "o/d/a.txt"}} {
			b.finish(b.create("", at("both", part), at(here, "d")).ID)
			for _, path := range want {
				if l.at(t, "both")[path] == "" {
					t.Errorf("%s is missing: %q", path, l.at(t, "both"))
				}
			}
		}
	})
}

// Between two parts of a combine, the target goes away after the last copy. The originals wait at the gate of its server, and nobody asks that
// all the time.
func TestOriginalsWaitForThePartOfTheTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1", "c_2"}, "both combine p=c_1: o=c_2:in")
		b.files.servers["c_1"].put("d/a", "a")
		b.files.servers["c_2"].put("in/", "")
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "list c_2:in/d") { // the look at the copy, before its original goes
				b.files.set(func() { b.files.servers["c_2"].down = errUnreachable })
			}
			return nil
		}
		tr := b.move(at("both", "o"), at("both", "p/d"))
		time.Sleep(time.Minute)
		before := len(b.files.calledFor("c_2"))
		time.Sleep(time.Hour)
		if n := len(b.files.calledFor("c_2")) - before; n < 2 || n > 60 {
			t.Errorf("%d calls in an hour", n)
		}
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Details == nil || tr.Reason.Details.Connection != "c_2" || tr.Originals.Done != 0 {
			t.Errorf("got %+v, %+v, %+v", tr, tr.Reason, tr.Originals)
		}
		err := b.db.Read(t.Context(), func(tx *sql.Tx) error {
			now, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", tr.ID))
			if err != nil {
				return err
			}
			next, err := b.findNext(tx, now, 0)
			if len(next.steps) != 1 || !next.leaves || !slices.Equal(next.steps[0].connections, []string{"both", "c_1", "c_2"}) {
				t.Errorf("the next steps are %+v", next.steps)
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
		b.files.set(func() { b.files.servers["c_2"].down, b.files.hook = nil, nil })
		wantOriginals(t, "when it is back", b.finish(tr.ID), 1, 1, 0)
		b.clean(t)
	})
}

// A resumed transfer tries the servers of all parts of a combine again, and not only the connection that the user has named.
func TestResumeThroughLenses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1", "c_2"}, "both combine p=c_1: o=c_2:")
		b.files.servers["c_1"].put("a", "a")
		b.files.servers["c_2"].put("b", "b")
		b.files.servers["c_2"].down = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
		tr := b.create("", at(here, ""), at("both", ""))
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Details == nil || tr.Reason.Details.Connection != "c_2" {
			t.Fatalf("got %+v, %+v", tr, tr.Reason)
		}
		b.files.set(func() { b.files.servers["c_2"].down = nil })
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 2 || tr.Files.Total != 2 {
			t.Errorf("got %+v", tr.Files)
		}
	})
}

// Some servers hide names with a dot, so an unfinished copy has one if its final name has. That is the name at the server.
func TestTemporaryNameThroughLenses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v", "r readable c_1:r", "n alias c_1:")
		for place, want := range map[wire.Location]string{
			at("v", ".hidden"): "fb-id.partial", at("r", ".hidden"): ".fb-id.partial", at("n", "a/.hidden"): ".fb-id.partial", at("n", "a"): "fb-id.partial", at("c_1", ".a"): ".fb-id.partial",
		} {
			if got := b.temporaryName(Upload{Item: "id", Target: place}); got != want {
				t.Errorf("%v: %s, want %s", place, got, want)
			}
		}
	})
}

// Two volumes show one folder through two connections, and people change it through a third one. Everybody hears of each step at the place that he knows,
// and nothing that was there before counts as a file of ours any more, through whichever connection it was saved. What programs have seen or have open there
// is in doubt. A program hears of its own steps as before.
func TestNewsForOtherConnections(t *testing.T) {
	const sealed = "c_1"
	for name, test := range map[string]struct {
		does func(p *programs, in func(connection, name string) wire.Location) error
		from string
		to   string // of the name, or "" if it has none after that
		own  string // the connection of the program, which hears of the two in another way
		left []string
	}{
		"people at the server": {func(p *programs, in func(string, string) wire.Location) error {
			from, to := in(sealed, "x"), in(sealed, "t")
			_, name := split(to.Path)
			p.finish(p.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(from), Target: new(above(from)), Name: name, Unencrypted: true}).ID)
			return nil
		}, "x", "t", "", []string{"a:z", "v:docs/y"}},
		"people in the encrypted folder": {func(p *programs, in func(string, string) wire.Location) error {
			p.finish(p.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("v", "z")), Target: new(at("v", "docs")), Name: "t"}).ID)
			return nil
		}, "z", "t", "", []string{"v:docs/x", "v:docs/y"}},
		"people delete": {func(p *programs, in func(string, string) wire.Location) error {
			p.finish(p.remove(in("a", "x")).ID)
			return nil
		}, "x", "", "", []string{"a:z", "v:docs/y"}},
		"people replace": {func(p *programs, in func(string, string) wire.Location) error {
			p.finish(p.create(wire.Replace, at("a", ""), at(here, "x")).ID)
			return nil
		}, "x", "", "", []string{"a:z", "v:docs/y"}},
		"a program gives another name": {func(p *programs, in func(string, string) wire.Location) error {
			seen, err := p.layer.Stat(p.t.Context(), in("v", "x"))
			return errors.Join(err, p.steps.Move(p.t.Context(), theVolume, changes.Thing{At: in("v", "x"), Seen: &seen}, in("v", "t")))
		}, "x", "t", "v", []string{"a:z", "v:docs/t", "v:docs/y"}},
		"a program deletes": {func(p *programs, in func(string, string) wire.Location) error {
			seen, err := p.layer.Stat(p.t.Context(), in("v", "z"))
			return errors.Join(err, p.steps.Trash(p.t.Context(), theVolume, changes.Thing{At: in("v", "z"), Seen: &seen}))
		}, "z", "", "v", []string{"v:docs/x", "v:docs/y"}},
		"a program saves": {func(p *programs, in func(string, string) wire.Location) error {
			seen, err := p.layer.Stat(p.t.Context(), in("a", "x"))
			p.in = "a"
			p.save("x", "anew", &changes.Base{Size: *seen.Size, MTime: seen.MTime})
			time.Sleep(time.Minute) // until it is sent
			return err
		}, "x", "", "a", []string{"a:x", "a:z", "v:docs/y"}},
		"a program saves a new one": {func(p *programs, in func(string, string) wire.Location) error {
			p.in = "a"
			p.save("new", "anew", nil)
			time.Sleep(time.Minute)
			return nil
		}, "new", "", "a", []string{"a:new", "a:z", "v:docs/x", "v:docs/y"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_1", wire.SpoolID}, "v crypt c_1:in/v", "a alias v:docs", "n alias c_1:in")
				b.files.servers["c_1"].put("in/v/", "")
				b.files.servers[here].put("x", "from here")
				p := programsOn(b, "v")
				in := func(connection, name string) wire.Location {
					stored, err := l.Below(t.Context(), at("v", "docs/"+name), wire.File)
					if err != nil {
						t.Fatal(err)
					}
					switch connection {
					case sealed:
						return stored.Location
					case "n":
						return at("n", strings.TrimPrefix(stored.Path, "in/"))
					case "a":
						return at("a", name)
					}
					return at("v", "docs/"+name)
				}
				if err := b.layer.MakeFolder(t.Context(), at("v", "docs")); err != nil {
					t.Fatal(err)
				}
				p.save("docs/x", "ours", nil)
				p.save("docs/y", "ours", nil)
				p.in = "a"
				p.save("z", "ours", nil)
				p.settled()
				p.in = "v"
				ours := func() (all []string) {
					p.do(func(tx *sql.Tx) (err error) {
						all, err = list(tx, scanText, "SELECT connection || ':' || path FROM sent ORDER BY 1")
						return err
					})
					return all
				}
				if got := ours(); !slices.Equal(got, []string{"a:z", "v:docs/x", "v:docs/y"}) {
					t.Fatalf("of us the server has %q", got)
				}
				synctest.Wait()
				p.mu.Lock()
				p.news = nil
				p.mu.Unlock()
				opened := map[int64]string{} // by programs that look through another connection
				var seen []changes.Seen
				p.do(func(tx *sql.Tx) error {
					for _, connection := range []string{"a", "v"} {
						if connection == test.own {
							continue
						}
						is := in(connection, test.from)
						base := &changes.Base{Size: 4, MTime: new(time.Now())}
						c, err := changes.Begin(tx, changes.New{Volume: theVolume, At: is, File: "opened", Base: base})
						if err != nil {
							return err
						}
						p.opens(c.N)
						opened[c.N] = connection
						seen = append(seen, changes.Seen{PID: 7, Start: time.Now(), At: is, Base: base})
					}
					return changes.SaveSeen(tx, seen)
				})
				if err := test.does(p, in); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				var want, got []string
				for _, connection := range []string{sealed, "n", "a", "v"} {
					for _, name := range []string{test.from, test.to} {
						if name != "" && connection != test.own {
							want = append(want, fmt.Sprint(in(connection, name)))
						}
					}
				}
				p.mu.Lock()
				defer p.mu.Unlock()
				isTold := map[int64]bool{}
				for _, is := range p.news {
					for _, at := range is.Touched {
						got = append(got, fmt.Sprint(at))
					}
					if isNew := test.from == "new"; len(is.Touched) > 0 && is.IsNew != isNew {
						t.Errorf("nothing was there: %v, and the volumes hear %v", isNew, is.IsNew)
					}
					for _, n := range is.Changes {
						isTold[n] = isTold[n] || len(is.Touched) > 0
						if _, isElsewhere := opened[n]; !isElsewhere && len(is.Touched) > 0 {
							t.Errorf("a change of the program itself is in doubt: %+v", is)
						}
					}
				}
				p.do(func(tx *sql.Tx) error {
					for n, connection := range opened {
						if c, err := changes.Get(tx, n); err != nil || !c.Base.Unknown || !isTold[n] {
							t.Errorf("what a program has open in %s has the base %+v, %v, and that is told: %v", connection, c.Base, err, isTold[n])
						}
					}
					all, _, err := changes.ReadSeen(tx)
					for _, is := range all {
						if !is.Base.Unknown {
							t.Errorf("a program has seen %+v at %v", is.Base, is.At)
						}
					}
					return err
				})
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("the volumes hear of %q, want %q", got, want)
				}
				if got := ours(); !slices.Equal(got, test.left) {
					t.Errorf("of us the server has %q, want %q", got, test.left)
				}
			})
		})
	}
}

// Programs save files in a volume that shows an encrypted folder. The queue compares the plain content, and never the stored one.
func TestVolumeOfAnEncryptedFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", wire.SpoolID}, "v crypt c_1:v", "n alias c_1:")
		b.files.servers["c_1"].put("v/", "")
		p := programsOn(b, "v")
		stored := func(path string) *data {
			at, _ := l.Below(t.Context(), at("v", path), wire.File)
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			return b.files.servers["c_1"].files[at.Path]
		}
		p.save("a.txt", "first", nil)
		p.settled()
		if got := l.at(t, "v"); !maps.Equal(got, map[string]string{"a.txt": "first"}) || !strings.HasPrefix(stored("a.txt").text, "#") {
			t.Fatalf("the folder has %q", got)
		}
		var sum string
		p.do(func(tx *sql.Tx) error { return tx.QueryRow("SELECT sha256 FROM sent").Scan(&sum) })
		if sum != "first" { // the fake has the content itself for its hash
			t.Errorf("the hash of what was sent is that of %q", sum)
		}
		// The next version replaces it, and its time is so new that only the content tells that it is the one that was seen.
		size := int64(len("first"))
		p.save("a.txt", "second", &changes.Base{Size: size, MTime: new(stored("a.txt").mtime), SHA256: "first", IsWeak: true})
		p.settled()
		if got := l.at(t, "v"); !maps.Equal(got, map[string]string{"a.txt": "second"}) {
			t.Errorf("after the second version: %q", got)
		}
		// Somebody else has the name, with exactly this content: nothing is a conflict.
		b.files.set(func() { b.files.servers[here].put("b.txt", "same") })
		b.finish(b.create("", at("v", ""), at(here, "b.txt")).ID)
		p.save("b.txt", "same", nil)
		p.settled()
		if got := l.at(t, "v"); !maps.Equal(got, map[string]string{"a.txt": "second", "b.txt": "same"}) || len(p.list()) != 0 {
			t.Errorf("the same content twice: %q, %q", got, p.list())
		}

		// A program deletes a folder on which something is built, or that holds things of others.
		b.files.set(func() {
			for _, name := range []string{"d", "e"} {
				folder, _ := l.Below(context.Background(), at("v", name), wire.Folder)
				b.files.servers["c_1"].put(folder.Path+"/", "")
			}
		})
		l.build(t, "in alias v:d")
		folder := func(name string) changes.Thing {
			return changes.Thing{At: at("v", name), Seen: &wire.Entry{Name: name, Path: name, Kind: wire.Folder}}
		}
		for _, err := range []error{p.steps.Trash(t.Context(), theVolume, folder("d")), p.steps.Move(t.Context(), theVolume, folder("d"), at("v", "new"))} {
			if e := wantCode(t, err, wire.CodeInUse); !strings.Contains(e.Message, "“The in” is in this folder") {
				t.Errorf("got %v", err)
			}
		}
		if err := p.steps.Trash(t.Context(), theVolume, folder("e")); err != nil {
			t.Errorf("the one beside it: %v", err)
		}
		// Nobody deletes the folder at the server while a file waits to be sent into it through the encrypted one.
		b.files.set(func() { b.files.servers["c_1"].down = errUnreachable })
		p.save("late.txt", "late", nil)
		b.refused(ofKind(toDelete(at("n", "v")), wire.Folder), wire.CodeInUse, "", "“The v”")
		if id, _, err := b.Takes(t.Context(), []wire.Location{at("c_1", "v")}, true); id != "" || len(wantCode(t, err, wire.CodeInUse).Details.Changes) != 1 {
			t.Errorf("before it is on its way: %q, %v", id, err)
		}
		if id, _, err := b.Takes(t.Context(), []wire.Location{at("c_1", "v")}, false); id != "" || err != nil {
			t.Errorf("a new file takes nothing away: %q, %v", id, err)
		}
		time.Sleep(time.Minute)
		if id, _, err := b.Takes(t.Context(), []wire.Location{at("c_1", "v")}, true); id != p.work().ID || err != nil {
			t.Errorf("on its way: %q, %v", id, err)
		}
		b.files.set(func() { b.files.servers["c_1"].down = nil })
		p.settled()
		b.clean(t)
	})
}

// A server keeps the name and the time of a file and loses its content, as some disks do after a power failure. If no encrypted file can have the
// size that is left, nobody can say which one the file had. An update replaces it all the same, also if the source does not say a size either. If
// it stays, the text says what it is.
func TestDamagedFileAtAnEncryptedTarget(t *testing.T) {
	for name, test := range map[string]struct {
		left     int
		isUnsaid bool // the source says no size
	}{"nothing is left": {}, "a part is left": {left: 40}, "nobody knows the right size": {40, true}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v", "in combine p=v:sub")
				b.files.servers["c_1"].timeStep = time.Second
				b.files.servers["c_1"].put("v/", "")
				sub, _ := l.Below(t.Context(), at("v", "sub"), wire.Folder)
				b.files.servers["c_1"].put(sub.Path+"/", "")
				b.files.servers[here].put("d/a.txt", "the first text")
				b.files.servers[here].put("d/b.txt", "the second text")
				b.files.servers[here].noSize = map[string]bool{"d/a.txt": test.isUnsaid}
				for connection, folder := range map[string]string{"v": "", "in": "p"} {
					target := at(connection, folder)
					copies := func(rule string, want wire.FileCounts) wire.Transfer {
						t.Helper()
						tr := b.finish(b.create(rule, target, at(here, "d")).ID)
						if tr.Files != want {
							t.Errorf("%s with the rule %s: %+v, %q", connection, rule, tr.Files, b.reasons(tr.ID, wire.ItemSkipped))
						}
						return tr
					}
					copies(wire.Update, wire.FileCounts{Total: 2, Done: 2})
					file, err := l.Below(t.Context(), at(connection, join(folder, "d/a.txt")), wire.File)
					if err != nil {
						t.Fatal(err)
					}
					damage := func(later time.Duration) {
						b.files.set(func() {
							d := b.files.servers["c_1"].files[file.Path]
							d.text, d.mtime = d.text[:test.left], d.mtime.Add(later)
						})
					}
					damage(0)
					tr := copies(wire.Skip, wire.FileCounts{Total: 2, Skipped: 2})
					if got := b.reasons(tr.ID, wire.ItemSkipped)["d/a.txt"]; got != `"a.txt" exists already at the target, but is damaged: no encrypted file has its size` || len(tr.Warnings) != 1 {
						t.Errorf("skipped because of %s, with %q", got, tr.Warnings)
					}
					copies(wire.Update, wire.FileCounts{Total: 1, Done: 1, Replaced: 1, Unchanged: 1})
					if got := l.at(t, connection)[join(folder, "d/a.txt")]; got != "the first text" {
						t.Errorf("the file has %q", got)
					}
					copies(wire.Update, wire.FileCounts{Unchanged: 2})
					damage(time.Hour) // another program can be writing it at this moment
					tr = copies(wire.Update, wire.FileCounts{Total: 1, Skipped: 1, Unchanged: 1})
					if got := b.reasons(tr.ID, wire.ItemSkipped)["d/a.txt"]; !strings.HasPrefix(got, `"a.txt" at the target is newer (`) || !strings.HasSuffix(got, "in UTC), but is damaged: no encrypted file has its size") {
						t.Errorf("the update has skipped it because of %s", got)
					}
				}
			})
		})
	}
}

// The old file is in the trash, and no rename works any more. Then the server loses the end of the new one, and nobody knows its size. The user must
// not read that it is complete.
func TestDamagedCopyWithoutItsName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
		server := b.files.servers["c_1"]
		server.put("v/", "")
		file, _ := l.Below(t.Context(), at("v", "a.txt"), wire.File)
		server.put(file.Path, seal(file, "old"))
		b.files.servers[here].put("a.txt", "new")
		b.files.failing("second", 1000, errBadLuck)
		b.files.failing("back", 1000, errBadLuck)
		b.once("second", func() {
			for _, d := range server.files {
				if strings.HasSuffix(d.text, "new") {
					d.text = d.text[:40]
				}
			}
		})
		tr := b.create(wire.Replace, at("v", ""), at(here, "a.txt"))
		time.Sleep(10 * time.Minute)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || !strings.Contains(tr.Reason.Message, "is gone or damaged") {
			t.Errorf("got %s, %+v", tr.State, tr.Reason)
		}
	})
}

// Somebody else has the name of a file that a program saves, and at the server that one is damaged. It is another file all the same, so the one of
// the program gets there beside it, as in a folder that is not encrypted.
func TestSavedBesideADamagedFile(t *testing.T) {
	for _, in := range []string{"v", "plain"} {
		t.Run(in, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_1", wire.SpoolID}, "v crypt c_1:v", "plain alias c_1:plain")
				b.files.servers["c_1"].put("v/", "")
				b.files.servers["c_1"].put("plain/", "")
				p := programsOn(b, in)
				damaged := map[string]string{}
				for _, name := range []string{"new.txt", "seen.txt"} {
					file, _ := l.Below(t.Context(), at(in, name), wire.File)
					stored := strings.Replace(seal(file, "his!!"), "#h", "xh", 1)
					b.files.servers["c_1"].put(file.Path, stored)
					damaged[name] = l.at(t, in)[name]
				}
				p.save("new.txt", "mine!", nil)
				seen, err := l.Look(t.Context(), at(in, "seen.txt"))
				if err != nil {
					t.Fatal(err)
				}
				// The time is so new that only the content tells whether it is still what the program has read.
				p.save("seen.txt", "next!", &changes.Base{Size: 5, MTime: seen.MTime, SHA256: "read!", IsWeak: true})
				p.settled()
				var texts []string
				for path, text := range l.at(t, in) {
					if was, isOld := damaged[path]; !isOld {
						texts = append(texts, text)
					} else if text != was {
						t.Errorf("%s has %q", path, text)
					}
				}
				if slices.Sort(texts); !slices.Equal(texts, []string{"mine!", "next!"}) || len(p.list()) != 0 {
					t.Errorf("beside the damaged ones are %q, and %q is left", texts, p.list())
				}
				b.clean(t)
			})
		})
	}
}

// A program has seen a damaged file whose size no encrypted file can have, and saves it anew. That is no conflict as long as nobody else has
// changed the file. In a folder that is not encrypted, a file without a size is an online document, and nothing takes its place.
func TestSavedOverADamagedFile(t *testing.T) {
	whole := strings.Repeat("#", 48) + "whole" // as the server has it
	const beside = "Somebody else can have changed"
	for name, test := range map[string]struct {
		in     string
		change func(b *bench, d *data)
		isOver bool // the new version has the name at the end
		says   string
	}{
		"nobody else":           {"v", func(*bench, *data) {}, true, ""},
		"an online document":    {"plain", func(*bench, *data) {}, false, beside},
		"damaged by another":    {"v", func(_ *bench, d *data) { d.mtime = d.mtime.Add(time.Hour) }, false, beside},
		"somebody has saved it": {"v", func(_ *bench, d *data) { d.text = whole }, false, beside},
		"right before the rename": {"v", func(b *bench, d *data) {
			b.once("first", func() { d.text = whole })
		}, true, "in the moment in which it was replaced"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_1", wire.SpoolID}, "v crypt c_1:v", "plain alias c_1:plain")
				server := b.files.servers["c_1"]
				server.put("v/", "")
				server.put("plain/", "")
				p := programsOn(b, test.in)
				file, _ := l.Below(t.Context(), at(test.in, "a.txt"), wire.File)
				server.put(file.Path, strings.Repeat("#", 40))
				server.noSize = map[string]bool{"plain/a.txt": true}
				seen, err := l.Look(t.Context(), at(test.in, "a.txt"))
				if err != nil || seen.Size != nil {
					t.Fatalf("it has the size %v, %v", seen.Size, err)
				}
				var d *data
				b.files.set(func() { d = server.files[file.Path] })
				test.change(b, d)
				before := d.text
				p.save("a.txt", "new", &changes.Base{Size: changes.NoSize, MTime: seen.MTime})
				p.settled()
				all, old := l.at(t, test.in), ""
				b.files.set(func() {
					for path, is := range server.files {
						if is == d {
							old = path
						}
					}
				})
				if test.isOver {
					if !maps.Equal(all, map[string]string{"a.txt": "new"}) || !isInTrash(old) {
						t.Errorf("the folder has %q, and the old file is at %q", all, old)
					}
				} else if len(all) != 2 || old != file.Path || d.text != before {
					t.Errorf("the folder has %q, and the old file is at %q", all, old)
				}
				if got := p.work().Warnings; test.says == "" && len(got) > 0 || test.says != "" && (len(got) != 1 || !strings.Contains(got[0], test.says)) {
					t.Errorf("the warnings are %q", got)
				}
				b.clean(t)
			})
		})
	}
}

// A folder becomes an encrypted one, and what somebody has asked for before that knows nothing of it. Nothing gets there any more that everybody
// can read who can read the folder.
func TestNothingReadableGetsIntoAnEncryptedFolder(t *testing.T) {
	setUp := func(t *testing.T) (*bench, *layer) {
		b, l := withLenses(t, []string{here, "c_1", wire.SpoolID}, "all alias c_1:")
		b.files.servers["c_1"].put("v/", "")
		return b, l
	}
	// plain returns the files in the encrypted folder that are not encrypted.
	plain := func(b *bench) (found []string) {
		b.files.set(func() {
			for path, d := range b.files.servers["c_1"].files {
				if strings.HasPrefix(path, "v/") && !isInTrash(path) && !strings.HasPrefix(d.text, "#") {
					found = append(found, path+"="+d.text)
				}
			}
		})
		return found
	}
	treeOf := func(b *bench) (all map[string]string) {
		b.files.set(func() { all = b.files.servers["c_1"].tree() })
		return all
	}
	none := func(t *testing.T, b *bench, what string) {
		t.Helper()
		if found := plain(b); len(found) > 0 {
			t.Errorf("%s: everybody can read %q", what, found)
		}
	}
	isAbout := func(t *testing.T, what string, reason *wire.ErrorPayload) {
		t.Helper()
		if reason == nil || reason.Code != wire.CodeBadRequest || !strings.Contains(reason.Message, "Use “The v”") {
			t.Errorf("%s: the reason is %+v", what, reason)
		}
	}
	t.Run("a copy and a move that are tried again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, l := setUp(t)
			b.files.set(func() { b.files.servers["c_1"].put("beside/b", "b"); b.files.servers[here].put("d/", "") })
			b.files.failing("move", 100, errBadLuck)
			ids := []string{b.create("", at("all", "v"), at(here, "late")).ID, b.move(at("c_1", "v"), at("c_1", "beside/b")).ID}
			for _, id := range ids {
				if tr := b.finish(id); tr.Files.Failed != 1 {
					t.Fatalf("got %+v", tr.Files)
				}
			}
			none(t, b, "before")
			b.files.set(func() { b.files.servers[here].put("late", "late"); b.files.hook = nil })
			l.build(t, "v crypt c_1:v")
			for _, id := range ids {
				tr := b.again(id)
				if tr.Files.Done != 0 {
					t.Errorf("%s: got %+v", tr.Operation, tr.Files)
				}
				isAbout(t, string(tr.Operation), one(t, b.items(id, "")).Error)
			}
			none(t, b, "tried again")
		})
	})
	t.Run("what comes back from the trash", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, l := setUp(t)
			b.files.set(func() { b.files.servers["c_1"].put("v/old", "old"); b.files.servers["c_1"].put("w/old", "old") })
			before := b.finish(b.remove(at("c_1", "v/old"), at("c_1", "w/old")).ID)
			l.build(t, "v crypt c_1:v")
			tr := b.finish(b.putBack(before.ID).ID)
			if tr.Files.Done != 1 || tr.Files.Failed != 1 || len(b.trash("c_1")) != 1 {
				t.Errorf("got %+v, and in the trash are %+v", tr.Files, b.trash("c_1"))
			}
			isAbout(t, "put back", one(t, b.items(tr.ID, wire.ItemFailed)).Error)
			none(t, b, "put back")

			// What was deleted there as everybody sees it goes back as it was, if it was deleted after the folder was made: not in the same moment, as
			// the clock of this test can have it.
			time.Sleep(time.Second)
			b.files.set(func() { b.files.servers["c_1"].put("v/x", "#x") })
			after := b.finish(b.remove(at("c_1", "v/x")).ID)
			if tr := b.finish(b.putBack(after.ID).ID); tr.Files.Done != 1 {
				t.Errorf("an encrypted file comes back: %+v, %+v", tr.Files, b.items(tr.ID, ""))
			}
		})
	})
	// A bucket with versions shows nothing of what it only hides, and a whole folder joins what is at its place by now.
	t.Run("what a bucket shows again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, l := withLenses(t, []string{here, there, "c_2"}, "n alias c_1:b")
			v := b.bucketed(wire.WayVersions)
			for _, path := range []string{"b/work/docs/a", "b/fine/a", "b/docs/a", "b/beside/a"} {
				v.put(path, path)
			}
			deleted := b.finish(b.remove(at("n", "work"), at("n", "docs/a"), at("n", "fine")).ID)
			for path, want := range map[string]string{
				"b/docs": "The trash in “b/docs” still has files", "b": "The trash in “b” still has files", "b/WORK/docs": "Files of “b/WORK/docs” were deleted with “work”",
				"b/work/new": "", "b/work/doc": "", "b/beside": "",
			} {
				if id, _, err := b.Takes(t.Context(), []wire.Location{at(there, path)}, true); id != "" || want == "" && err != nil || want != "" && !strings.Contains(wantCode(t, err, wire.CodeExists).Message, want) {
					t.Errorf("a new encrypted folder %s: %q, %v", path, id, err)
				}
				if id, _, err := b.Takes(t.Context(), []wire.Location{at(there, path)}, false); id != "" || err != nil {
					t.Errorf("another connection to %s: %q, %v", path, id, err)
				}
			}
			b.files.set(func() { v.put("b/work/docs/", ""); v.put("b/work/new", "new") })
			l.build(t, "v crypt c_1:b/work/docs")
			l.build(t, "empty crypt c_1:b/fine/new") // into which nothing comes back
			l.build(t, "other crypt c_2:o")          // which is in the folder fine only through a combine
			l.build(t, "both combine p=c_1:b/fine/p o=other:")
			tr := b.finish(b.putBack(deleted.ID).ID)
			if failed := one(t, b.items(tr.ID, wire.ItemFailed)); tr.Files.Done != 2 || failed.Error.Code != wire.CodeBadRequest || !strings.Contains(failed.Error.Message, "“The v” is an encrypted folder in this one by now") {
				t.Errorf("got %+v, %+v", tr.Files, failed.Error)
			}
			want := map[string]string{"b/fine/a": "b/fine/a", "b/docs/a": "b/docs/a", "b/beside/a": "b/beside/a", "b/work/new": "new"}
			if !b.files.is(func() bool { return maps.Equal(v.everything(), want) }) || len(b.trash("n")) != 1 {
				t.Errorf("the bucket has %v, and in the trash are %+v", v.everything(), b.trash("n"))
			}
		})
	})
	// A folder gets its place in one step, with all that is in it. The encrypted folder there has no file yet, and no list shows it.
	for _, way := range []wire.Way{"", wire.WayCopy, wire.WayVersions} {
		t.Run("a whole folder around it, "+cmp.Or(string(way), "at another server"), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, there}, "n alias c_1:")
				v := b.files.servers[there]
				if way != "" {
					b.bucketed(way)
				}
				for _, path := range []string{"work/docs/a", "old/docs/a", "file"} {
					v.put(path, path)
				}
				deleted := b.finish(b.remove(at("n", "work"), at("n", "file")).ID)
				l.build(t, "v crypt c_1:work/docs")
				l.build(t, "f crypt c_1:file/in") // a file has nothing in it
				back := b.finish(b.putBack(deleted.ID).ID)
				if failed := one(t, b.items(back.ID, wire.ItemFailed)); back.Files.Done != 1 || failed.Error.Code != wire.CodeBadRequest || !strings.Contains(failed.Error.Message, "“The v” is an encrypted folder in this one by now") {
					t.Errorf("what comes back: %+v, %+v", back.Files, failed.Error)
				}
				rename := toMove(at("n", ""), at("n", "old"))
				rename.Name = "work"
				renamed := b.finish(b.request(rename).ID)
				if failed := one(t, b.items(renamed.ID, wire.ItemFailed)); failed.Error.Code != wire.CodeBadRequest || !strings.Contains(failed.Error.Message, "“The v” is an encrypted folder in “work”") {
					t.Errorf("another name: %+v", failed.Error)
				}
				shown := func() (all map[string]string) {
					b.files.set(func() { all = v.everything() })
					maps.DeleteFunc(all, func(path, _ string) bool { return isInTrash(path) || strings.HasSuffix(path, "/") })
					return all
				}
				if got, want := shown(), map[string]string{"old/docs/a": "old/docs/a", "file": "file"}; !maps.Equal(got, want) {
					t.Errorf("the server has %v", got)
				}
				// Somebody can say that this is right. And if the name is taken, the folder gets another one, so nothing is joined.
				rename.Unencrypted = true
				if renamed = b.finish(b.request(rename).ID); renamed.Files.Done != 1 {
					t.Errorf("as it is: %+v, %q", renamed.Files, b.problems(renamed.ID))
				}
				want := map[string]string{"work/docs/a": "old/docs/a", "file": "file"}
				if way != wire.WayVersions { // which has only the old place
					if back = b.finish(b.putBack(deleted.ID).ID); back.Files.Done != 1 {
						t.Errorf("beside it: %+v, %q", back.Files, b.problems(back.ID))
					}
					want["work (2)/docs/a"] = "work/docs/a"
				}
				if got := shown(); !maps.Equal(got, want) {
					t.Errorf("at the end, the server has %v", got)
				}
				b.wantNoRest("at the end")
			})
		})
	}
	t.Run("deeper in a folder that is joined", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, l := setUp(t)
			b.files.set(func() {
				b.files.servers["c_1"].put("d/v/", "")
				for _, path := range []string{"d/a", "d/v/a", "d/v/in/b", "d/v/empty/"} {
					b.files.servers[here].put(path, strings.Trim(path, "/"))
				}
			})
			l.build(t, "deep crypt c_1:d/v")
			n := wire.NewTransfer{Sources: wire.Sources(at(here, "d")), Target: new(at("c_1", "")), OnConflict: wire.Update}
			tr := b.finish(b.request(n).ID)
			for _, it := range b.items(tr.ID, wire.ItemSkipped) { // also the folders
				if it.Error == nil || it.Error.Code != wire.CodeBadRequest || !strings.Contains(it.Error.Message, "Use “The deep”") {
					t.Errorf("%s: the reason is %+v", it.Source.Path, it.Error)
				}
			}
			want := map[string]string{"d/": "", "d/a": "d/a", "d/v/": "", "v/": ""}
			if got := treeOf(b); tr.Files.Done != 1 || tr.Files.Skipped != 5 || !maps.Equal(got, want) {
				t.Errorf("got %+v, and the server has %q", tr.Files, got)
			}
			// If the user wants that, it goes, also with a second try.
			b.files.failing("upload", 100, errBadLuck)
			n.Unencrypted = true
			tr = b.finish(b.request(n).ID)
			b.files.set(func() { b.files.hook = nil })
			b.again(tr.ID)
			maps.Copy(want, map[string]string{"d/v/a": "d/v/a", "d/v/in/": "", "d/v/in/b": "d/v/in/b", "d/v/empty/": ""})
			if got := treeOf(b); tr.Files.Failed != 2 || !maps.Equal(got, want) {
				t.Errorf("first %+v; the server has %q", tr.Files, got)
			}
		})
	})
	t.Run("what a program has saved", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, l := setUp(t)
			p := programsOn(b, "c_1")
			b.files.set(func() { b.files.servers["c_1"].down = errUnreachable })
			p.save("v/late", "late", nil)
			time.Sleep(time.Minute)
			l.build(t, "v crypt c_1:v")
			b.files.set(func() { b.files.servers["c_1"].down = nil })
			p.settled()
			if got := p.list(); !slices.Equal(got, []string{"failed v/late: bad_request"}) {
				t.Errorf("got %q", got)
			}
			none(t, b, "saved")
		})
	})
}

// Two volumes show one folder through two connections, and a program saves a new file with the same name in each. Both files get to the server,
// and the second one has a name of its own, as beside every other program.
func TestTwoVolumesWithOneFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", wire.SpoolID}, "v crypt c_1:v", "a alias v:")
		b.files.servers["c_1"].put("v/", "")
		p := programsOn(b, "v")
		b.files.set(func() { b.files.servers["c_1"].down = errUnreachable })
		for _, connection := range []string{"v", "a"} {
			p.in = connection
			p.save("x.txt", "saved through "+connection, nil)
		}
		time.Sleep(time.Minute)
		b.files.set(func() { b.files.servers["c_1"].down = nil })
		p.settled()
		var got []string
		for path, text := range l.at(t, "v") {
			if !strings.HasPrefix(path, "x") || !strings.HasSuffix(path, ".txt") {
				t.Errorf("there is %s", path)
			}
			got = append(got, text)
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"saved through a", "saved through v"}) || len(p.list()) != 0 {
			t.Errorf("got %q, and %q is left", got, p.list())
		}

		// A program does not take the folder away into which a file of the other volume is still to be sent.
		folder, _ := l.Below(t.Context(), at("v", "d"), wire.Folder)
		b.files.set(func() { b.files.servers["c_1"].put(folder.Path+"/", "") })
		p.in = "a"
		p.save("d/y.txt", "on its way", nil)
		d := changes.Thing{At: at("v", "d"), Seen: &wire.Entry{Name: "d", Path: "d", Kind: wire.Folder}}
		for _, err := range []error{p.steps.Trash(t.Context(), theVolume, d), p.steps.Move(t.Context(), theVolume, d, at("v", "e"))} {
			if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || len(e.Details.Changes) != 1 {
				t.Errorf("got %v, %+v", err, e.Details)
			}
		}
		p.settled()
		if got := l.at(t, "v")["d/y.txt"]; got != "on its way" {
			t.Errorf("the file has %q", got)
		}
		if err := p.steps.Move(t.Context(), theVolume, d, at("v", "e")); err != nil {
			t.Errorf("when it is there: %v", err)
		}
		b.clean(t)
	})
}

// The gates that a volume asks for are those of the server below, whoever has shut them.
func TestGatesOfAVolumeThroughLenses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2"}, "v crypt c_1:v", "both combine p=c_1: o=c_2:")
		b.files.servers["c_1"].put("v/", "")
		call := func(at wire.Location) error {
			return b.Ask(t.Context(), at, func(ctx context.Context) error { _, err := l.Folder(ctx, at); return err })
		}
		for _, place := range []wire.Location{at("v", ""), at("both", ""), at("both", "p"), at("both", "o")} {
			if err := call(place); err != nil {
				t.Errorf("%v: %v", place, err)
			}
		}
		b.files.set(func() { l.store.isLocked = true }) // the volume comes back before anybody has opened it
		done := b.Keep(at("both", ""))
		b.files.set(func() { l.store.isLocked = false })
		b.StoreOpened()
		b.files.set(func() { b.files.servers["c_1"].down = errUnreachable })
		if err := call(at("both", "p")); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
			t.Errorf("got %v", err)
		}
		time.Sleep(time.Second)
		for place, isShut := range map[wire.Location]bool{at("v", "x"): true, at("both", "p/x"): true, at("c_1", ""): true, at("both", "o"): false, at("both", ""): false, at(here, ""): false} {
			shut := b.Shut(place)
			if (shut != nil) != isShut {
				t.Errorf("%v is shut: %+v", place, shut)
			}
			if isShut && place.Connection != "c_1" && (shut.Details == nil || shut.Details.Connection != "c_1") {
				t.Errorf("%v: the reason does not name the server: %+v", place, shut.Details)
			}
		}
		b.files.set(func() { b.files.servers["c_1"].down = nil })
		time.Sleep(longestPause + time.Second) // only Keep tries it
		if shut := b.Shut(at("v", "")); shut != nil {
			t.Errorf("it is still shut: %+v", shut)
		}
		done()

		// A check of the encrypted folder has reached the server, so nobody waits for its password any more.
		b.files.set(func() { b.files.servers["c_1"].down = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password") })
		if err := call(at("both", "p")); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("got %v", err)
		}
		b.files.set(func() { b.files.servers["c_1"].down = nil })
		time.Sleep(time.Hour)
		if err := call(at("both", "p")); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("the password was sent once more: %v", err)
		}
		b.Changed("v")
		if err := call(at("both", "p")); err != nil {
			t.Errorf("after the check: %v", err)
		}

		b.files.set(func() { l.wrong["v"] = true })
		list := func() error {
			return b.Ask(t.Context(), at("v", ""), func(ctx context.Context) error { _, err := l.List(ctx, at("v", "")); return err })
		}
		if err := list(); wire.CodeOf(err) != wire.CodeWrongPassword {
			t.Errorf("got %v", err)
		}
		if b.Shut(at("v", "")) == nil || b.Shut(at("c_1", "")) != nil {
			t.Errorf("a wrong password shuts %+v and %+v", b.Shut(at("v", "")), b.Shut(at("c_1", "")))
		}
		b.Changed("v")
		if err := list(); wire.CodeOf(err) != wire.CodeWrongPassword || b.Shut(at("v", "")) == nil {
			t.Errorf("with another wrong one: %v, %+v", err, b.Shut(at("v", "")))
		}
		b.files.set(func() { l.wrong["v"] = false })
		time.Sleep(time.Hour)
		if err := list(); wire.CodeOf(err) != wire.CodeWrongPassword {
			t.Errorf("as long as nobody has changed anything: %v", err)
		}
		b.Changed("v")
		if err := list(); err != nil {
			t.Errorf("with the right password: %v", err)
		}
	})
}

// Somebody has typed the right password of an encrypted folder. A volume that shows it does not go on saying that it is wrong until a program
// looks there. But nobody tries that while only the user can open the gate of the server: it would refuse its own password once more.
func TestVolumeHearsOfTheRightPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v", "a alias v:")
		b.files.servers["c_1"].put("v/x/", "")
		shown := at("a", "x")
		defer b.Keep(shown)()
		calls := func() (n int) { b.files.set(func() { n = len(b.files.calls) }); return n }
		list := func() error {
			return b.Ask(t.Context(), shown, func(ctx context.Context) error { _, err := l.List(ctx, shown); return err })
		}
		b.files.set(func() { l.wrong["v"] = true })
		if err := list(); wire.CodeOf(err) != wire.CodeWrongPassword {
			t.Fatalf("got %v", err)
		}
		before := calls()
		time.Sleep(time.Hour)
		if shut := b.Shut(shown); shut == nil || shut.Code != wire.CodeWrongPassword || calls() != before {
			t.Errorf("as long as nobody has changed anything: %+v, and %d calls", shut, calls()-before)
		}

		b.files.set(func() { b.files.servers["c_1"].down = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password") })
		b.Changed("c_1")
		time.Sleep(time.Minute)
		if shut := b.Shut(shown); shut == nil || shut.Code != wire.CodeRemoteAuthFailed {
			t.Fatalf("the server refuses its password: %+v", shut)
		}
		b.files.set(func() { l.wrong["v"] = false })
		before = calls()
		time.Sleep(time.Hour)
		if n := calls() - before; n > 0 {
			t.Errorf("the server was asked %d times with a password that it has refused", n)
		}

		b.files.set(func() { b.files.servers["c_1"].down = nil })
		b.Changed("v")
		time.Sleep(time.Minute)
		if shut := b.Shut(shown); shut != nil {
			t.Errorf("with the right passwords: %+v", shut)
		}
	})
}

// A call for a volume begins before the store is opened, and says only afterwards that it is locked. The store stays open, so nobody waits for it,
// also if the encrypted folder is on this computer.
func TestVolumeAfterTheStoreIsOpen(t *testing.T) {
	for _, server := range []string{here, "c_1"} {
		synctest.Test(t, func(t *testing.T) {
			b, l := withLenses(t, []string{here, "c_1"}, "v crypt "+server+":v")
			b.files.servers[server].put("v/", "")
			b.files.set(func() { l.store.isLocked = true })
			defer b.Keep(at("v", ""))()
			late := b.Past("v")
			b.files.set(func() { l.store.isLocked = false })
			b.StoreOpened()
			late(errStoreLocked)
			if shut := b.Shut(at("v", "")); shut != nil {
				t.Errorf("on %s, it still waits: %+v", server, shut)
			}
			if err := b.Ask(t.Context(), at("v", ""), func(ctx context.Context) error { _, err := l.Folder(ctx, at("v", "")); return err }); err != nil {
				t.Errorf("on %s: %v", server, err)
			}
		})
	}
}

// The same, but the server has another password now, or gives no answer. Whoever asks first hears that, and so does everybody else: the wrong
// password is sent once, a silent server is asked after longer and longer pauses, and the volume says what is wrong now. As
// TestRefusedAfterTheStoreIsOpen.
func TestRefusedAfterTheStoreIsOpenThroughALens(t *testing.T) {
	for _, test := range []struct {
		code   wire.Code
		isStep bool // the first one is a step for the server, and the volume comes later
		most   int64
	}{{wire.CodeRemoteAuthFailed, false, 1}, {wire.CodeRemoteAuthFailed, true, 1}, {wire.CodeRemoteTimeout, false, 20}} {
		t.Run(fmt.Sprintf("%s %v", test.code, test.isStep), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
				b.files.servers["c_1"].put("v/", "")
				b.files.servers[here].put("a", "a")
				var calls atomic.Int64
				b.files.set(func() {
					l.store.isLocked = true
					b.files.hook = func(_ context.Context, call string) error {
						if !strings.Contains(call, " c_1:") || calls.Load() > 100 { // or the test would never end
							return nil
						}
						calls.Add(1)
						time.Sleep(50 * time.Millisecond)
						return wire.Errorf(test.code, "the server says no")
					}
				})
				root := at("v", "")
				if !test.isStep {
					defer b.Keep(root)()
				}
				late := b.Past("v")
				b.files.set(func() { l.store.isLocked = false })
				b.StoreOpened()
				late(errStoreLocked)
				if test.isStep {
					b.create("", at("c_1", ""), at(here, "a"))
					time.Sleep(time.Second)
					defer b.Keep(root)()
				} else if err := b.Ask(t.Context(), root, func(ctx context.Context) error { _, err := l.Folder(ctx, root); return err }); wire.CodeOf(err) != test.code {
					t.Errorf("a program gets %v", err)
				}
				time.Sleep(time.Hour)
				if shut := b.Shut(root); calls.Load() < 1 || calls.Load() > test.most || shut == nil || shut.Code != test.code {
					t.Errorf("%d calls, and the volume says %+v", calls.Load(), shut)
				}
			})
		})
	}
}

// An upload has the last connection of a server. As long as it runs, nobody learns whether the new password of an encrypted folder there is
// right. So Keep and programs ask only now and then, and whoever needs something there after the upload does not wait for Keep. As
// TestVolumeBesideAnUploadToAFullServer.
func TestVolumeBesideAnUploadToAFullServerThroughALens(t *testing.T) {
	for _, asks := range []bool{true, false} { // otherwise only Keep finds out that there is room again
		synctest.Test(t, func(t *testing.T) {
			b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
			p, err := l.Below(t.Context(), at("v", "a"), wire.File)
			if err != nil {
				t.Fatal(err)
			}
			b.files.servers["c_1"].put(p.Path, seal(p, "a"))
			b.files.servers[here].put("film", strings.Repeat("text", 1400))
			var refused atomic.Int64
			b.files.set(func() {
				l.wrong["v"] = true
				b.files.hook = func(_ context.Context, call string) error {
					b.files.mu.Lock()
					isFull := b.files.active > 0
					b.files.mu.Unlock()
					switch {
					case strings.HasPrefix(call, "upload c_1:"):
						time.Sleep(250 * time.Millisecond) // less than a try takes, so there is always some progress meanwhile
					case isFull && (strings.HasPrefix(call, "list c_1:") || strings.HasPrefix(call, "folder c_1:")):
						if refused.Add(1) > 1000 {
							time.Sleep(time.Minute) // or the test would take very long
						}
						time.Sleep(100 * time.Millisecond)
						return wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("421 too many connections")})
					}
					return nil
				}
			})
			root := at("v", "")
			defer b.Keep(root)()
			list := func() error {
				return b.Ask(t.Context(), root, func(ctx context.Context) error { _, err := l.List(ctx, root); return err })
			}
			if err := list(); wire.CodeOf(err) != wire.CodeWrongPassword {
				t.Fatalf("got %v", err)
			}
			film := b.create("", at("c_1", ""), at(here, "film"))
			time.Sleep(10 * time.Second)
			b.files.set(func() { l.wrong["v"] = false })
			b.Changed("v")
			time.Sleep(5 * time.Minute)
			if n := refused.Load(); n < 4 || n > 20 || b.Shut(root) == nil {
				t.Errorf("the server was asked %d times during the upload, and the volume says %+v", n, b.Shut(root))
			}
			before, began := refused.Load(), time.Now()
			if err := list(); err == nil || refused.Load() > before+2 || time.Since(began) > tryLimit {
				t.Errorf("a program gets %v after %v, and has caused %d calls", err, time.Since(began), refused.Load()-before)
			}
			out := b.create("", at(here, ""), at("v", "a"))
			if film = b.finish(film.ID); film.Files.Done != 1 {
				t.Fatalf("the upload: %+v", film)
			}
			ended := time.Now()
			if asks {
				if err := list(); err != nil {
					t.Errorf("after the upload, a program gets %v", err)
				}
				if out = b.finish(out.ID); out.Files.Done != 1 || time.Since(ended) > firstPause {
					t.Errorf("got %+v, %v after the upload", out.Files, time.Since(ended))
				}
				return
			}
			if _, err := b.Cancel(t.Context(), out.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(longestPause)
			if shut := b.Shut(root); shut != nil {
				t.Errorf("long after the upload, the volume says %+v", shut)
			}
		})
	}
}

// The password of a server has become wrong. Whoever mounts a folder of it through other connections, reads there and checks one of them sends
// it once, and so does everybody after the next one that the user types.
func TestCheckThroughLenses(t *testing.T) {
	for _, shown := range []wire.Location{at("v", ""), at("a", "x"), at("both", "p"), at("both", "")} {
		synctest.Test(t, func(t *testing.T) {
			b, l := withLenses(t, []string{here, "c_1", "c_2"}, "v crypt c_1:v", "a alias v:", "both combine p=c_1: o=c_2:")
			b.files.servers["c_1"].put("v/", "")
			ask := func(place wire.Location) error {
				return b.Ask(t.Context(), place, func(ctx context.Context) error { _, err := l.Folder(ctx, place); return err })
			}
			if err := ask(at("v", "")); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			sent := 0
			b.files.set(func() {
				b.files.hook = func(_ context.Context, call string) error {
					if strings.Contains(call, " c_1:") {
						b.files.set(func() { sent++ })
						time.Sleep(time.Second)
						return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
					}
					return nil
				}
			})
			for i, begins := range []func(){func() { b.Keep(shown) }, func() { b.Changed("c_1") }} {
				begins()
				for _, place := range []wire.Location{at("v", ""), at("both", "p"), at("c_1", "")} {
					go func() { _ = ask(place) }()
				}
				synctest.Wait()
				if d := wantCode(t, b.JustRefused(t.Context(), "a", nil, nil), wire.CodeRemoteAuthFailed).Details; d == nil || d.Connection != "c_1" {
					t.Errorf("%v: a check hears nothing of c_1: %+v", shown, d)
				}
				time.Sleep(time.Minute)
				if err := b.JustRefused(t.Context(), "a", nil, nil); err != nil {
					t.Errorf("%v: a check that comes later hears %v", shown, err)
				}
				b.files.set(func() {
					if sent != i+1 {
						t.Errorf("%v: %d passwords were sent, want %d", shown, sent, i+1)
					}
				})
			}
		})
	}
}

// The user types a new password for a server, or for the one through which it is reached, and it is wrong. The engine tells the queue of all
// that need it, and asks for a mounted folder at once. Behind that, a page checks one connection after the other, and programs look into the
// folder. All of them send that password once, and each one hears at which connection it has to be typed.
func TestOnePasswordOnTheWholeWay(t *testing.T) {
	needing := map[string][]string{"c_gate": {"c_1", "v", "w", "a"}, "c_1": {"v", "w", "a"}, "v": {"a"}}
	for _, shown := range []string{"", "a", "v", "c_1", "c_gate"} {
		t.Run("mounted: "+shown, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_gate", "c_1"}, "v crypt c_1:v", "w crypt c_1:w", "a alias v:")
				b.files.servers["c_1"].put("v/", "")
				look := func(id string) error { _, err := l.Folder(t.Context(), at(id, "")); return err }
				looks := func() error {
					return b.Ask(t.Context(), at(shown, ""), func(context.Context) error { return look(shown) })
				}
				if shown != "" {
					defer b.Keep(at(shown, ""))()
				}
				wrong, takes, sent := "", time.Duration(0), 0
				b.files.set(func() {
					b.files.hook = func(_ context.Context, call string) (err error) {
						b.files.set(func() {
							if wrong != "" && (strings.Contains(call, " c_1:") || strings.Contains(call, " "+wrong+":")) { // nobody gets to c_1 past c_gate
								sent++
								refused := &wire.Error{Code: wire.CodeRemoteAuthFailed, Message: "wrong password"}
								if !strings.Contains(call, " "+wrong+":") {
									refused.Details = &wire.Details{Connection: wrong}
								}
								err = refused
							}
						})
						time.Sleep(takes)
						return err
					}
				})
				types := func(id string, isWrong bool, howLong time.Duration) {
					b.files.set(func() {
						if wrong, takes, sent = "", howLong, 0; isWrong {
							wrong = id
						}
					})
					b.Changed(id, needing[id]...)
				}
				check := func(id string) error { // as the engine does it
					var before []string
					if id != "c_gate" {
						before = []string{"c_gate"}
					}
					if err := b.JustRefused(t.Context(), id, before, needing[id]); err != nil {
						return err
					}
					failed := b.Past(id)
					err := look(id)
					failed(err)
					return err
				}
				for n := range 2 * 4 * 2 * 2 {
					typed, first := []string{"c_gate", "c_1"}[n/2%2], []string{"a", "v", "c_1", "c_gate"}[n/4%4]
					howLong, isAnother := time.Duration(n/16)*time.Second, n%2 == 1 // after one that was wrong too
					what := fmt.Sprintf("a password of %s, then a check of %s, %v, after a wrong one: %t", typed, first, howLong, isAnother)
					hears := func(who, id string, err error) {
						t.Helper()
						named := ""
						if d := wantCode(t, err, wire.CodeRemoteAuthFailed).Details; d != nil {
							named = d.Connection
						}
						if named != typed && (named != "" || id != typed) {
							t.Errorf("%s: %s of %s names %q", what, who, id, named)
						}
					}
					if !isAnother {
						types("c_gate", false, 0) // so all is right again
						if shown != "" {
							if err := looks(); err != nil {
								t.Fatalf("%s: %v", what, err)
							}
						}
					}
					time.Sleep(time.Minute)
					types(typed, true, howLong)
					for _, id := range []string{first, "c_1", "a", "v", "c_gate"} {
						if err := check(id); id != "c_gate" || typed == "c_gate" {
							hears("a check", id, err)
						} else if err != nil {
							t.Errorf("%s: the server on the way works, and a check of it says %v", what, err)
						}
					}
					if shown != "" && (shown != "c_gate" || typed == "c_gate") {
						for range 3 {
							hears("a program", shown, looks())
						}
						time.Sleep(time.Hour)
						hears("the volume", shown, b.Shut(at(shown, "")).AsError())
					}
					b.files.set(func() {
						if sent != 1 {
							t.Errorf("%s: it was sent %d times", what, sent)
						}
					})
				}
			})
		})
	}
}

// Somebody has seen that a server works, so what waits for it goes on. It still signs in as before: a check that is on its way there would
// otherwise end early, as after a new password.
func TestServerThatWorksIsNoNewSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
		b.files.servers["c_1"].put("a", "text")
		b.files.set(func() { b.files.servers["c_1"].down = wire.Errorf(wire.CodeTrustRequired, "another key") })
		tr := b.create("", at(here, ""), at("c_1", "a"))
		time.Sleep(time.Minute)
		if b.Shut(at("v", "")) == nil {
			t.Fatal("the gate is open")
		}
		b.files.set(func() { b.files.servers["c_1"].down = nil })
		before := b.Renewed(at("v", ""))
		if b.Works("c_1"); b.Renewed(at("v", "")) != before {
			t.Error("that counts as a change of the sign-in")
		}
		b.finish(tr.ID)
		if b.Shut(at("v", "")) != nil {
			t.Error("the gate is still shut")
		}
	})
}

// The server of one part has refused its password, and only the user may send that once more. A new password for another part says nothing
// about it, also if something is built on the part that waits. And if somebody has seen that the other one works, that is no reason either.
func TestNewPasswordOfAnotherPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", "c_2"}, "both combine p=c_1: o=c_2:", "a alias both:p", "b alias both:o")
		ask := func(id string) error {
			return b.Ask(t.Context(), at(id, ""), func(ctx context.Context) error { _, err := l.Folder(ctx, at(id, "")); return err })
		}
		sent := map[string]int{}
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if !strings.Contains(call, " c_1:") {
					return nil
				}
				b.files.set(func() { sent["c_1"]++ })
				return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
			}
		})
		for _, id := range []string{"a", "b"} {
			defer b.Keep(at(id, ""))()
		}
		time.Sleep(time.Minute)
		wantCode(t, ask("a"), wire.CodeRemoteAuthFailed)
		before := sent["c_1"]
		for range 3 {
			b.Changed("c_2", "both", "a", "b")
			b.Works("c_2")
			time.Sleep(time.Minute)
			if err := ask("b"); err != nil {
				t.Errorf("the part with the new password: %v", err)
			}
			wantCode(t, ask("a"), wire.CodeRemoteAuthFailed)
		}
		if sent["c_1"] != before || before != 1 {
			t.Errorf("the refused password was sent %d times before the change, and %d times in all", before, sent["c_1"])
		}
	})
}

// Two encrypted folders have wrong passwords, and the user has typed a new one for their server, which is wrong too. Whatever shows one of
// them wants to know whether its folder can be opened now, and sends the password of the server for that. But that is one question for all.
func TestOnePasswordForLensesThatAreShut(t *testing.T) {
	for _, isRight := range []bool{false, true} {
		for _, changed := range [][]string{{"v", "w", "c_1"}, {"v"}, {"c_1"}} {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v", "w crypt c_1:w")
				b.files.servers["c_1"].put("v/", "")
				b.files.servers["c_1"].put("w/", "")
				b.files.set(func() { l.wrong["v"], l.wrong["w"] = true, true })
				ask := func(id string) error {
					return b.Ask(t.Context(), at(id, ""), func(ctx context.Context) error { _, err := l.List(ctx, at(id, "")); return err })
				}
				shown := []string{"v", "w", "c_1"}
				for _, id := range shown {
					defer b.Keep(at(id, ""))()
					if err := ask(id); id != "c_1" {
						wantCode(t, err, wire.CodeWrongPassword)
					} else if err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Minute)
				var sent, atOnce atomic.Int64
				b.files.set(func() {
					l.wrong["v"], l.wrong["w"] = false, false
					b.files.hook = func(_ context.Context, call string) error {
						if !strings.Contains(call, " c_1:") {
							return nil
						}
						sent.Add(1)
						atOnce.Add(1)
						defer atOnce.Add(-1)
						time.Sleep(3 * time.Second)
						if isRight {
							return nil
						}
						return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
					}
				})
				b.Changed(changed[len(changed)-1], changed[:len(changed)-1]...)
				for _, id := range slices.Concat(shown, shown) {
					go func() { _ = ask(id) }()
				}
				time.Sleep(2 * time.Second)
				if n := atOnce.Load(); n != 1 {
					t.Errorf("after a change of %q, %d calls sign in at the same time", changed, n)
				}
				time.Sleep(time.Hour)
				for _, id := range shown {
					shut := b.Shut(at(id, ""))
					if isRight && (shut == nil) != (id != "w" || len(changed) == 3 || changed[0] == "c_1") {
						t.Errorf("after a change of %q, %s is shut: %+v", changed, id, shut)
					}
					if !isRight && (shut == nil || shut.Code != wire.CodeRemoteAuthFailed) {
						t.Errorf("after a change of %q, %s says %+v", changed, id, shut)
					}
				}
				if n := sent.Load(); !isRight && n != 1 {
					t.Errorf("after a change of %q, the wrong password was sent %d times", changed, n)
				}
			})
		}
	}
}

// The user has typed another password for an encrypted folder, and it takes long until something there shows whether it is right. The server
// has let somebody in at once, so nobody waits there for the rest: no program, no copy and no check.
func TestLookAtAPasswordHoldsUpNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
		b.files.servers["c_1"].put("v/", "")
		b.files.servers["c_1"].put("a", "a")
		b.files.set(func() { l.wrong["v"] = true })
		defer b.Keep(at("v", ""))()
		list := func() error {
			return b.Ask(t.Context(), at("v", ""), func(ctx context.Context) error { _, err := l.List(ctx, at("v", "")); return err })
		}
		wantCode(t, list(), wire.CodeWrongPassword)
		isAnswered := make(chan struct{})
		b.files.set(func() {
			l.wrong["v"] = false
			b.files.hook = func(_ context.Context, call string) error {
				if call == "list c_1:v" {
					<-isAnswered
				}
				return nil
			}
		})
		b.Changed("v")
		synctest.Wait()
		began := time.Now()
		if err := b.Ask(t.Context(), at("c_1", ""), func(ctx context.Context) error { _, err := l.Folder(ctx, at("c_1", "")); return err }); err != nil {
			t.Error(err)
		}
		for _, id := range []string{"v", "c_1"} {
			if err := b.JustRefused(t.Context(), id, nil, nil); err != nil {
				t.Errorf("a check of %s: %v", id, err)
			}
		}
		if took := time.Since(began); took > 0 {
			t.Errorf("a program and two checks have waited for %v", took)
		}
		if tr := b.finish(b.create("", at(here, ""), at("c_1", "a")).ID); tr.Files.Done != 1 || time.Since(began) >= quietLimit {
			t.Errorf("a copy: %+v after %v", tr.Files, time.Since(began))
		}
		if shut := b.Shut(at("v", "")); shut == nil || shut.Code != wire.CodeWrongPassword {
			t.Errorf("as long as nobody knows more, the folder says %+v", shut)
		}
		close(isAnswered)
		time.Sleep(time.Second)
		if shut := b.Shut(at("v", "")); shut != nil {
			t.Errorf("with the right password: %+v", shut)
		}
	})
}

// The password was changed at the server, and a film still comes over a connection from before that. So does a check of something that is built
// on it, and it says that all works. The end of the film is no news then: one program signs in, and the others wait for its answer.
func TestCheckThroughALensBesideAnOldCall(t *testing.T) {
	for _, checked := range []string{"c_1", "a", "v"} {
		t.Run(checked, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v", "a alias c_1:")
				b.files.servers["c_1"].put("docs/", "")
				look := func() error {
					return b.Ask(t.Context(), at("c_1", "docs"), func(ctx context.Context) error { _, err := l.Folder(ctx, at("c_1", "docs")); return err })
				}
				if err := look(); err != nil {
					t.Fatal(err)
				}
				begun, ends := make(chan struct{}), make(chan struct{})
				var sent atomic.Int32
				go func() {
					_ = b.Ask(t.Context(), at("c_1", "film"), func(context.Context) error { close(begun); <-ends; return nil })
				}()
				<-begun
				b.files.set(func() {
					b.files.hook = func(_ context.Context, call string) error {
						if !strings.Contains(call, " c_1:") {
							return nil
						}
						sent.Add(1)
						time.Sleep(3 * time.Second)
						return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
					}
				})
				wantCode(t, look(), wire.CodeRemoteAuthFailed)
				sent.Store(0)
				b.Changed(checked)
				for range 50 {
					go func() { _ = look() }()
				}
				time.Sleep(time.Second)
				close(ends)
				time.Sleep(time.Minute)
				if n := sent.Load(); n != 1 {
					t.Errorf("the wrong password was sent %d times", n)
				}
			})
		})
	}
}

// Many calls lose their connections together, while the user types another password. None of them is made once more with that one.
func TestLostCallsThroughLenses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1"}, "v crypt c_1:v")
		b.files.servers["c_1"].put("v/", "")
		ask := func() error {
			return b.Ask(t.Context(), at("v", ""), func(ctx context.Context) error { _, err := l.Folder(ctx, at("v", "")); return err })
		}
		if err := ask(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		isLost, sent := true, 0
		b.files.set(func() {
			b.files.hook = func(context.Context, string) error {
				err := errUnreachable
				b.files.set(func() {
					if !isLost {
						sent++
						err = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
					}
				})
				time.Sleep(time.Second)
				return err
			}
		})
		for range 5 {
			go func() { _ = ask() }()
		}
		time.Sleep(500 * time.Millisecond)
		b.files.set(func() { isLost = false })
		b.Changed("c_1")
		go func() { _ = ask() }()
		time.Sleep(time.Hour)
		b.files.set(func() {
			if sent != 1 {
				t.Errorf("the new password was sent %d times", sent)
			}
		})
	})
}

// Programs read all the time through a connection that is built on another one, and the server of a copy has no connection left. If they read
// there, the copy waits for them. This computer has room for all.
func TestNoConnectionLeftBesideALens(t *testing.T) {
	for shown, isShared := range map[string]bool{"a": true, "home": false} {
		synctest.Test(t, func(t *testing.T) {
			b, _ := withLenses(t, []string{here, "c_1"}, "a alias c_1:a", "n alias c_1:n", "home alias local:home")
			b.files.servers["c_1"].put("n/", "")
			b.files.servers[here].put("mine", "mine")
			isRead := true
			b.files.set(func() {
				b.files.hook = func(_ context.Context, call string) (err error) {
					b.files.set(func() {
						if isRead && strings.HasPrefix(call, "upload c_1:") {
							err = &ConnectionError{Connection: "c_1", Err: wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("421 too many connections")})}
						}
					})
					return err
				}
			})
			id := b.create("", at("n", ""), at(here, "mine")).ID
			for range 20 * 60 {
				b.Heard(at(shown, "film"), nil)
				time.Sleep(time.Second)
			}
			synctest.Wait() // it can be trying again in just this moment
			tr := b.get(id)
			if !isShared {
				if tr.State != wire.TransferFinished || tr.Files.Failed != 1 {
					t.Errorf("beside %s: got %+v, %+v", shown, tr, tr.Reason)
				}
				return
			}
			if tr.State != wire.TransferWaiting || tr.Reason.Details == nil || tr.Reason.Details.Connection != "c_1" {
				t.Fatalf("beside %s: got %+v, %+v", shown, tr, tr.Reason)
			}
			b.files.set(func() { isRead = false })
			if tr := b.finish(id); tr.Files.Done != 1 || b.items(id, "")[0].Attempts != 0 {
				t.Errorf("after the film: got %+v, %+v", tr.Files, b.items(id, "")[0])
			}
		})
	}
}

// A program changes who can use a folder of an encrypted one, and through another connection something is on its way into it, or it is just moved.
func TestModeOfAFolderThroughLenses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, "c_1", wire.SpoolID}, "v crypt c_1:v", "a alias v:")
		b.files.servers["c_1"].put("v/", "")
		p := programsOn(b, "a")
		if err := p.steps.MakeFolder(t.Context(), at("v", "docs")); err != nil {
			t.Fatal(err)
		}
		set := func(when string, want fs.FileMode) {
			t.Helper()
			got, err := p.steps.SetMode(t.Context(), at("v", "docs"), wire.Folder, *changes.NewMode(0o550, changes.ModeSet))
			if err != nil || got != want {
				t.Errorf("%s: it has %o, %v, want %o", when, got, err, want)
			}
		}
		goOn := make(chan bool)
		waits := func() error { <-goOn; return nil }
		release := func() {
			t.Helper()
			select {
			case goOn <- true:
			case <-time.After(time.Hour):
				t.Fatal("nothing is on its way, so this proves nothing")
			}
			p.settled()
		}
		p.files.before("put c_1", waits)
		p.save("docs/one", "1", nil)
		set("something was just saved in it", 0o750)
		time.Sleep(time.Minute)
		set("that is on its way", 0o750)
		release()
		set("that is there", 0o550)

		p.files.before("move c_1:v/", waits)
		p.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at("a", "docs")), Target: new(at("a", "")), Name: "papers"})
		time.Sleep(time.Minute)
		_, err := p.steps.SetMode(t.Context(), at("v", "docs"), wire.Folder, *changes.NewMode(0o755, changes.ModeSet))
		p.wantCode("the folder is just being moved", err, wire.CodeInUse)
		release()
	})
}

// The name of a conflict has less room in an encrypted folder. After it, a program goes on in its own file all the same, see
// TestSendBesideABackup.
func TestConflictInAnEncryptedFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", wire.SpoolID}, "v crypt c_1:v")
		b.files.servers["c_1"].put("v/", "")
		p := programsOn(b, "v")
		name := strings.Repeat("ü", 60) + ".txt"
		saves := func(text string, seen int64) { // in what is there now, and that is another file each time
			var c changes.Change
			p.do(func(tx *sql.Tx) (err error) {
				c, err = changes.Begin(tx, changes.New{Volume: theVolume, At: at("v", name), File: "f_" + text, Base: &changes.Base{Version: seen}, Empty: true})
				return err
			})
			p.whole(c.N, c.Next, text)
			p.settled()
		}
		p.save("old.txt", "mine", nil)
		p.settled()
		b.files.servers[here].put(name, "his!!")
		b.finish(b.create("", at("v", ""), at(here, name)).ID)
		saves("next", 1)
		conflict := ""
		for path, text := range l.at(t, "v") {
			if text == "next" {
				conflict = path
			}
		}
		saves("last", 2)
		if got, want := l.at(t, "v"), map[string]string{name: "his!!", "old.txt": "mine", conflict: "last"}; !maps.Equal(got, want) || len(conflict) > 143 {
			t.Errorf("got %q, want %q", got, want)
		}
		b.clean(t)
	})
}
