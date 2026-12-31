package volume

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about what the core knows of what a program has seen, and about when it has to say that nobody knows it.

// A program has read a file while nobody has noted that. Somebody else has put another one there since, and it can have kept an old time.
// What the program saves does not replace it.
func TestWriteOfAnOlderProgram(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		older, younger := program(5), Program{PID: 6, Start: time.Now().Add(time.Second)}
		theirs := func(path string) { b.put(path, "theirs").mtime = new(older.Start.Add(-time.Hour)) }
		if err := b.common.writes.hasNotSeen(wire.Location{Connection: "c_1", Path: "docs"}); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"docs/a.txt", "docs/b.txt", "docs/c.txt", "else.txt"} {
			theirs(path)
		}
		b.saves(older, "docs/a.txt", "mine")
		b.saves(older, "docs/b.txt.tmp", "mine")
		b.renames(older, "docs/b.txt.tmp", "docs/b.txt", "")
		b.saves(older, "else.txt", "mine")
		b.saves(younger, "docs/c.txt", "mine")
		time.Sleep(changes.Settle)
		if sent := b.send(); len(sent) != 4 || !strings.HasPrefix(sent[0], "docs/a (conflict ") || !strings.HasPrefix(sent[1], "docs/b (conflict ") {
			t.Errorf("sent %q", sent)
		}
		b.is("a file that was saved", b.at("docs/a.txt"), "theirs")
		b.is("a file over which another one was renamed", b.at("docs/b.txt"), "theirs")
		b.is("a file of a younger program", b.at("docs/c.txt"), "mine")
		b.is("a file in another folder", b.at("else.txt"), "mine")

		b.saves(older, "docs/sent.txt", "one")
		time.Sleep(changes.Settle)
		b.send()
		b.saves(older, "docs/sent.txt", "two")
		b.is("read", b.readsAs(older, "docs/c.txt"), "mine")
		b.saves(older, "docs/c.txt", "three")
		time.Sleep(changes.Settle)
		b.send()
		b.is("what it has saved itself", b.at("docs/sent.txt"), "two")
		b.is("what it has read since", b.at("docs/c.txt"), "three")
	})
}

// If such a program saves in a private file, nobody knows what it has seen, and its version gets another name. That is private too, also if
// the program has made a new file for it that everybody can read, and has given that the name.
func TestWriteOfAnOlderProgramStaysPrivate(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(5)
		if err := b.common.writes.hasNotSeen(wire.Location{Connection: "c_1"}); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"a.key", "b.key"} {
			b.put(path, "theirs").mode = 0o600
		}
		b.saves(p, "a.key", "mine")
		b.makes(p, "b.key.tmp", "mine", 0o644)
		b.renames(p, "b.key.tmp", "b.key", "")
		time.Sleep(changes.Settle)
		sent := b.send()
		b.is("how many were sent", len(sent), 2)
		for _, path := range sent {
			b.is(path, b.at(path), "mine")
			if !strings.Contains(path, " (conflict ") {
				t.Errorf("sent as %s", path)
			}
			b.is("who may read "+path, b.files[path].mode, fs.FileMode(0o600))
			b.is("what programs see of "+path, b.mode(path), fs.FileMode(0o600))
		}
		b.is("a.key", b.at("a.key"), "theirs")
		b.is("b.key", b.at("b.key"), "theirs")
	})
}

// A program opens a new file while the one that has written it closes it, and in that moment the disk of this computer fails. So the first one has seen a
// file that is nowhere any more, and what it saves takes the place of nothing that somebody else has put there since.
func TestWriteAfterAnOpenOfWhatIsLost(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		f := b.mustOpen(program(1), "a.txt", toSave)
		b.writes(f, "never sent", 0)
		b.spool.Set(func(s *testspool.Spool) {
			s.Slow = func(int64) { time.Sleep(5 * time.Second) }
			s.Fail = func(call string, _ int64) error {
				if call == "sync" {
					return errors.New("the disk is broken")
				}
				return nil
			}
		})
		var closes sync.WaitGroup
		closes.Go(func() { f.Close() }) // the disk is asked twice, and while it is the second time, whoever opens the file waits
		time.Sleep(7 * time.Second)
		p := program(5)
		b.is("what the other program has read", b.readsAs(p, "a.txt"), "never sent")
		closes.Wait()
		b.spool.Set(func(s *testspool.Spool) { s.Slow, s.Fail = nil, nil })
		b.put("a.txt", "theirs")
		time.Sleep(time.Minute)
		b.saves(p, "a.txt", "mine")
		time.Sleep(changes.Settle)
		b.send()
		b.is("a.txt", b.at("a.txt"), "theirs")
	})
}

// The same without another engine: the program has read the file, and then others have opened so many that its pair had to go.
func TestWriteAfterASearch(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p, search := program(5), program(6)
		b.put("doc.txt", "one").mtime = new(p.Start.Add(-2 * time.Hour))
		b.put("other.txt", "one").mtime = new(p.Start.Add(-2 * time.Hour))
		b.is("the document", b.readsAs(p, "doc.txt"), "one")
		b.common.mu.Lock()
		for i := range mostPairs {
			b.common.writes.pairs.sees(search, wire.Location{Connection: "c_1", Path: fmt.Sprint("many/", i)}, pair{})
		}
		b.common.mu.Unlock()
		b.put("doc.txt", "theirs").mtime = new(p.Start.Add(-time.Hour))
		time.Sleep(time.Minute)
		b.saves(p, "doc.txt", "mine")
		b.saves(p, "other.txt", "mine")
		time.Sleep(changes.Settle)
		b.send()
		b.is("what it has read", b.at("doc.txt"), "theirs")
		b.is("what it has never read", b.at("other.txt"), "mine")
	})
}

// Some programs give the old file another name while they save, and delete it afterwards. If nobody knows whether the program has seen what is
// in it, it stays. A program that only renames or deletes hears of nothing.
func TestWriteAsVimAfterACrash(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(5)
		if err := b.common.writes.hasNotSeen(wire.Location{Connection: "c_1"}); err != nil {
			t.Fatal(err)
		}
		b.put("a.txt", "theirs").mtime = new(p.Start.Add(-time.Hour))
		b.put("b.txt", "b")
		b.renames(p, "a.txt", "a.txt~", "")
		b.saves(p, "a.txt", "mine")
		b.removes(p, "a.txt~", wire.CodeChanged)
		b.is("the old file", b.at("a.txt~"), "theirs")
		b.renames(p, "a.txt~", "old.txt", "")
		b.removes(p, "old.txt", wire.CodeChanged)
		b.removes(p, "old.txt", "") // whoever insists means what is there
		b.renames(p, "b.txt", "c.txt", "")
		b.renames(p, "c.txt", "d.txt", "")
		b.is("read", b.readsAs(p, "d.txt"), "b")
		b.removes(p, "d.txt", "")
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "mine")
	})
}

// So many pairs had to go that nobody can keep all places. Then it is only known of which programs they were, but not of those that have ended.
func TestWritePairsOfManyPrograms(t *testing.T) {
	t.Parallel()
	p := newPairs()
	p.runs = func(pid int) bool { return pid != 1 }
	at := func(name string, i int) wire.Location {
		return wire.Location{Connection: "c_1", Path: fmt.Sprint(name, "/", i)}
	}
	ended, running, other := Program{PID: 1, Start: time.Now()}, Program{PID: 2, Start: time.Now()}, Program{PID: 3, Start: time.Now()}
	p.sees(other, at("other", 0), pair{})
	for i := range mostPairs + mostDropped {
		p.sees(ended, at("ended", i), pair{})
		if p.of(other, at("other", 0)) == nil {
			t.Fatal("a pair that is used all the time has gone")
		}
	}
	if len(p.dropped) != 0 || len(p.lost) != 0 || len(p.known) != 1 || p.recent.Len() != 1 {
		t.Errorf("of a program that has ended, %d and %d and %d pairs are left", len(p.dropped), len(p.lost), len(p.known))
	}
	for i := range mostPairs + mostDropped {
		p.sees(running, at("running", i), pair{})
		p.of(other, at("other", 0))
	}
	if len(p.dropped) != 0 || !p.canHaveLost(running, at("never seen", 0), nil) || p.canHaveLost(other, at("never seen", 0), nil) {
		t.Errorf("%d places are left, and the programs are %v", len(p.dropped), p.lost)
	}
	again := newPairs()
	again.loads(p.all(), nil)
	if !again.canHaveLost(running, at("never seen", 0), nil) || again.of(other, at("other", 0)) == nil || again.of(running, at("running", mostPairs+mostDropped-1)) == nil {
		t.Error("the next engine knows something else")
	}
	if !isRunning(os.Getpid()) || isRunning(1<<30) {
		t.Error("nobody knows which programs run")
	}
}

// seenBench is an engine with one folder, which can end, crash and begin anew while programs go on.
type seenBench struct {
	*serviceComputer
	*testing.T
	server *coreServer
	steps  *writeSteps
	volume string
}

func newSeenBench(t *testing.T, isReadOnly bool) *seenBench {
	t.Helper()
	b := &seenBench{serviceComputer: newServiceComputer(t), T: t, server: newCoreServer()}
	b.steps = newWriteSteps(t, b.server)
	b.begins()
	v, err := b.s.Create(t.Context(), wire.NewVolume{Connection: "c_1", Name: "NAS", ReadOnly: isReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	b.volume = v.ID
	b.mount(t, b.volume)
	return b
}

func (b *seenBench) begins() {
	b.Helper()
	b.steps.db = b.db
	b.cfg.Files, b.cfg.Writing = b.server, b.steps.writing()
	b.open(b.T)
	b.s.common.writes.pairs.runs = func(int) bool { return true }
}

// again is the next engine. The last one has ended in order, or not.
func (b *seenBench) again(isCrash bool) {
	b.Helper()
	if isCrash {
		old := b.s
		b.crash(b.T)
		defer old.Close(b.Context())
	} else {
		if err := b.s.Close(b.Context()); err != nil {
			b.Fatal(err)
		}
		b.crash(b.T)
	}
	b.start(b.T)
	b.begins()
	b.mount(b.T, b.volume)
}

func (b *seenBench) view() View {
	b.front.mu.Lock()
	defer b.front.mu.Unlock()
	return b.front.mounts[len(b.front.mounts)-1].view
}

func (b *seenBench) node(name string) Node {
	b.Helper()
	n, err := b.view().Look(b.Context(), b.view().Root(), name)
	if err != nil {
		b.Fatal(err)
	}
	return n
}

// reads opens a file and closes it.
func (b *seenBench) reads(by Program, name string) {
	b.Helper()
	var r Reader
	var err error
	if w, isWritable := b.view().(Writable); isWritable {
		r, err = w.OpenFor(b.Context(), b.node(name), Access{}, by)
	} else if r, err = b.view().Open(b.Context(), b.node(name)); err == nil {
		b.view().(Noter).Opened(b.Context(), b.node(name), r, by)
	}
	if err != nil {
		b.Fatal(err)
	}
	r.Close()
}

// base is what a save of a program may replace.
func (b *seenBench) base(by Program, name string) changes.Base {
	b.Helper()
	f, err := b.view().(Writable).OpenFor(b.Context(), b.node(name), toSave, by)
	if isCode(err, wire.CodeChanged) { // the list has another time, so the kernel looks once more
		f, err = b.view().(Writable).OpenFor(b.Context(), b.node(name), toSave, by)
	}
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	if err := f.Flush(); err != nil {
		b.Fatal(err)
	}
	var c changes.Change
	if err := b.db.Read(b.Context(), func(tx *sql.Tx) (err error) {
		c, _, err = changes.At(tx, wire.Location{Connection: "c_1", Path: name})
		return err
	}); err != nil {
		b.Fatal(err)
	}
	if c.Base == nil {
		b.Fatalf("%s has no base", name)
	}
	return *c.Base
}

// file puts a file there with a time that says nothing.
func (b *seenBench) file(name string, size int) {
	b.server.put(name, strings.Repeat("x", size)).mtime = new(time.Now().Add(-48 * time.Hour).Truncate(time.Second))
}

// What a program has opened in a folder in which it can only read counts for what it saves there as soon as it may do that, also when another
// engine is there by then. For what it has never opened, the file of the server counts.
func TestWriteAfterWritingWasAllowed(t *testing.T) {
	t.Parallel()
	b := newSeenBench(t, true)
	for _, name := range []string{"a", "b", "c", "d"} {
		b.file(name, 1)
	}
	b.file("e", 2)
	p := Program{PID: 5, Start: time.Now().Add(-time.Hour)}
	b.reads(p, "a")
	b.reads(p, "c")
	b.again(false)
	b.reads(p, "b")
	b.file("a", 2)
	b.file("b", 2)
	if _, err := b.s.Unmount(t.Context(), b.volume, false); err != nil {
		t.Fatal(err)
	}
	if _, err := b.s.Change(t.Context(), b.volume, wire.VolumeChange{ReadOnly: new(false)}); err != nil {
		t.Fatal(err)
	}
	b.mount(t, b.volume)
	for _, name := range []string{"a", "b", "c", "d"} {
		if base := b.base(p, name); base.Unknown || base.Size != 1 {
			t.Errorf("%s: the program may replace %+v", name, base)
		}
	}
	if base := b.base(p, "e"); base.Unknown || base.Size != 2 {
		t.Errorf("a file that the program has never opened: it may replace %+v", base)
	}
	if err := b.s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// An engine that ends in order leaves to the next one what programs have seen. So no save of a program that goes on becomes a conflict for
// nothing, and none replaces the file of somebody else.
func TestWriteWithTheNextEngine(t *testing.T) {
	t.Parallel()
	b := newSeenBench(t, false)
	for _, name := range []string{"same", "changed", "never", "listed"} {
		b.file(name, 1)
	}
	p := Program{PID: 5, Start: time.Now().Add(-time.Hour)}
	b.reads(p, "same")
	b.reads(p, "changed")
	b.s.common.mu.Lock() // the server has only said the minute, see TestWriteWithTimesOfLists
	minute := b.server.files["listed"].mtime.Truncate(time.Minute)
	b.s.common.writes.pairs.sees(p, wire.Location{Connection: "c_1", Path: "listed"}, pair{base: changes.Base{Size: 1, MTime: &minute}, seen: wire.Entry{Kind: wire.File, Size: new(int64(1)), Listed: &minute}})
	b.s.common.mu.Unlock()
	b.again(false)
	b.file("changed", 2)
	p.Start = p.Start.Add(20 * time.Millisecond) // as the next engine sees it
	for _, name := range []string{"same", "changed", "never", "listed"} {
		base, now := b.base(p, name), b.server.files[name]
		if isSame := base.Size == int64(len(now.data)) && base.MTime.Equal(*now.mtime); base.Unknown || base.Size != 1 || isSame == (name == "changed") {
			t.Errorf("%s: the program may replace %+v", name, base)
		}
	}
	if err := b.s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A program has read a file, another one saves it, and the engine ends before that is sent. The next one sends it before any program asks for something.
// What the first one saves then is no conflict: everybody here has seen what programs here save.
func TestWriteAfterWhatTheNextEngineSends(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "one")
		p := program(1)
		b.is("read", b.readsAs(p, "a.txt"), "one")
		b.saves(program(2), "a.txt", "two")
		if err := b.common.writes.savesSeen(); err != nil {
			t.Fatal(err)
		}
		b.common.Close()
		b.common = NewCommon(b.coreServer, b.gates)
		b.Writable = b.volume("")
		b.coreBench.View = b.Writable
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		time.Sleep(time.Minute)
		b.saves(p, "a.txt", "three")
		time.Sleep(changes.Settle)
		b.is("sent then", b.send(), []string{"a.txt"})
	})
}

// A program saves, reads the file where it can only do that, and saves again. All of that is one version.
func TestWriteAfterReadingWhatWasSent(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(program(2), "a.txt", "one")
		time.Sleep(changes.Settle)
		b.send()
		time.Sleep(time.Minute)
		v := NewView(b.common, wire.Location{Connection: "c_1"}, func(name string) string { return name }, func(string) {})
		n, err := v.Look(t.Context(), v.Root(), "a.txt")
		if err != nil {
			t.Fatal(err)
		}
		r, err := v.Open(t.Context(), n)
		if err != nil {
			t.Fatal(err)
		}
		b.common.mu.Lock()
		clear(b.common.writes.sent) // as in another engine: only volumes in which programs can write read it from the tables
		b.common.mu.Unlock()
		v.(Noter).Opened(t.Context(), n, r, p)
		r.Close()
		time.Sleep(time.Minute) // so that the next list is a new one
		if _, err := b.names(""); err != nil {
			t.Fatal(err)
		}
		b.saves(p, "a.txt", "two")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
	})
}

// After a crash, nobody knows what programs have seen that go on, unless the computer was started again too.
func TestWriteAfterACrash(t *testing.T) {
	t.Parallel()
	for _, isNewBoot := range []bool{false, true} {
		t.Run(fmt.Sprintf("another boot=%v", isNewBoot), func(t *testing.T) {
			t.Parallel()
			b := newSeenBench(t, false)
			b.file("a", 1)
			b.file("b", 1)
			p := Program{PID: 5, Start: time.Now().Add(-time.Hour)}
			b.reads(p, "a")
			if isNewBoot {
				if thisBoot() == "" {
					t.Skip("this system does not say it")
				}
				data, err := json.Marshal(record{engine{Boot: "an older one", PID: 1, Started: "1"}, []recorded{{b.volume, 1}}})
				if err == nil {
					err = os.WriteFile(b.cfg.Mounts, data, 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			b.again(true)
			if base := b.base(p, "b"); base.Unknown == isNewBoot {
				t.Errorf("the program may replace %+v", base)
			}
			if err := b.s.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The database takes everything but what programs have seen. Then the next engine has to know that it does not know that, as after a crash: a program
// that goes on would replace what somebody else has saved.
func TestWriteSeenThatNobodyCanSave(t *testing.T) {
	t.Parallel()
	for _, isFull := range []bool{false, true} {
		b := newSeenBench(t, false)
		b.file("a", 1)
		p := Program{PID: 5, Start: time.Now().Add(-time.Hour)}
		b.reads(p, "a")
		change := func(what string) {
			t.Helper()
			if err := b.db.Write(t.Context(), func(tx *sql.Tx) error { _, err := tx.Exec(what); return err }); err != nil {
				t.Fatal(err)
			}
		}
		if isFull {
			change("CREATE TRIGGER refuses BEFORE INSERT ON seen BEGIN SELECT RAISE(FAIL, 'no room'); END")
		}
		b.again(false)
		if isFull {
			change("DROP TRIGGER refuses")
		}
		b.file("a", 2) // from somebody else
		if base := b.base(p, "a"); base.Size == 2 && !base.Unknown {
			t.Errorf("full: %v; the program has read one byte, and may replace %+v", isFull, base)
		}
		if err := b.s.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// The disk refuses the file of a new version, and the database cannot take that back at once. The next write gets the same number, and its
// file can be made. The late try leaves it alone, and also one that has begun after it.
func TestWriteBegunAgainInTime(t *testing.T) {
	for name, saves := range map[string][]string{"the same version": {"all of the new text"}, "the one after it": {"new", "all of the new text"}} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.saves(program(5), "a.txt", "old")
				reader := b.mustOpen(program(1), "a.txt", toRead) // keeps the file open
				defer reader.Close()
				b.spool.Set(func(s *testspool.Spool) {
					s.Fail = func(call string, _ int64) error {
						if call == "make" || call == "copy" {
							_ = b.db.Write(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec(noRoom); return err })
						}
						return cmp.Or(failOn(call, "make"), failOn(call, "copy"))
					}
				})
				if f, err := b.opens(program(2), "a.txt", toSave); err == nil {
					f.Close()
					t.Fatal("an open without a disk has worked")
				}
				b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
				b.breaksTable(false)
				var f File
				for _, text := range saves {
					if f != nil {
						b.closes(f)
					}
					f = b.mustOpen(program(2), "a.txt", toSave)
					b.writes(f, text, 0)
				}
				time.Sleep(2 * time.Second)
				b.closes(f)
				time.Sleep(changes.Settle)
				b.send()
				b.is("the server", b.at("a.txt"), "all of the new text")
			})
		})
	}
}

// A save waits, and nobody knows whether its program has seen what the server has. If the program deletes the file, it hears that this is another
// one, as if it had seen an older one.
func TestWriteRemoveWithAnUnknownBase(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(5)
		if err := b.common.writes.hasNotSeen(wire.Location{Connection: "c_1"}); err != nil {
			t.Fatal(err)
		}
		b.put("a.txt", "theirs").mtime = new(p.Start.Add(-time.Hour))
		b.put("b.txt", "theirs").mtime = new(p.Start.Add(-time.Hour))
		b.saves(p, "a.txt", "mine")
		b.saves(p, "b.txt", "mine")
		b.renames(p, "a.txt", "c.txt", wire.CodeChanged)
		b.removes(p, "a.txt", wire.CodeChanged)
		b.is("the server", b.at("a.txt"), "theirs")
		b.is("the folder", b.readsAs(program(6), "a.txt"), "mine")
		b.removes(p, "a.txt", "")
		b.is("the server", b.at("a.txt"), "(nothing)")
		b.set(func() { delete(b.server.files, "b.txt") })
		time.Sleep(time.Minute)
		b.is("the folder", b.readsAs(program(6), "b.txt"), "mine")
		if err := b.Remove(t.Context(), b.folder(""), "b.txt", p); err != nil && !isCode(err, wire.CodeChanged) {
			t.Error(err)
		}
	})
}

// A program deletes a file that was just sent, and the queue tells of both steps only later. A new file can have the name at once.
func TestWriteNewAfterADeletion(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "a.txt", "one")
		time.Sleep(changes.Settle)
		var news []changes.News
		b.writeSteps.set(func() {
			told := b.writeSteps.told
			b.writeSteps.told = func(is changes.News) {
				if len(is.Came) > 0 { // the program is not faster than that
					told(is)
				} else {
					news = append(news, is)
				}
			}
			b.before = func() { b.send() } // between the look of the core and the step of the queue
		})
		b.removes(p, "a.txt", "")
		if _, err := b.find("a.txt"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("the deleted file: %v", err)
		}
		b.saves(p, "a.txt", "two")
		for _, is := range news {
			b.common.writes.told(is)
		}
		b.is("the new file", b.readsAs(p, "a.txt"), "two")
	})
}

// Somebody writes into a file at the server while it is fetched, as scp does. The program gets the new version, and never half of each.
func TestWriteFetchOfAFileThatIsWritten(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		const size = 3 << 20
		f := b.put("film", strings.Repeat("1", size))
		b.set(func() { b.delay = 10 * time.Millisecond })
		writes := 0
		b.spool.Set(func(s *testspool.Spool) {
			s.Fail = func(call string, _ int64) error {
				if call == "write" {
					writes++
				}
				if call == "write" && writes == 2 { // the first one only takes the room, and by now a part has come
					b.set(func() {
						for i := range f.data {
							f.data[i] = '2'
						}
						f.mtime = new(time.Now())
					})
				}
				return nil
			}
		})
		n := b.mustFind("film")
		_, err := b.OpenFor(t.Context(), n, toChange, program(1))
		if !isCode(err, wire.CodeChanged) {
			t.Errorf("a file that was written meanwhile: %v", err)
		}
		time.Sleep(time.Minute)
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		open := b.mustOpen(program(1), "film", toChange)
		defer open.Close()
		if text, err := b.all(open); err != nil || text != strings.Repeat("2", size) {
			t.Errorf("the program has %d of the old version: %v", strings.Count(text, "1"), err)
		}
		b.is("the spool", len(b.spool.Files()), 1)
	})
}

// A program renames a file while another one waits for its content: before anything of it has come, or when only the last question is left.
// The second one goes on, as on every disk.
func TestWriteFetchOfAFileThatIsRenamed(t *testing.T) {
	for _, after := range []int{1, 2} { // the first write only takes the room
		t.Run(fmt.Sprint("after write ", after), func(t *testing.T) { writeRenamesWhatIsFetched(t, after) })
	}
}

func writeRenamesWhatIsFetched(t *testing.T, after int) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		n := b.mustFind("a.txt")
		b.set(func() { b.delay = 10 * time.Millisecond })
		writes := 0
		b.spool.Set(func(s *testspool.Spool) {
			s.Fail = func(call string, _ int64) error {
				if call == "write" {
					writes++
				}
				if call == "write" && writes == after {
					b.set(func() { b.delay = time.Second })
				}
				return nil
			}
		})
		opened := make(chan File, 1)
		go func() {
			f, err := b.OpenFor(t.Context(), n, toChange, program(1))
			if err != nil {
				t.Error(err)
			}
			opened <- f
		}()
		time.Sleep(100 * time.Millisecond)
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		b.set(func() { b.delay = 0 })
		other := b.volume("") // it does not wait for the question of the first one
		if err := other.Rename(t.Context(), other.Root(), "a.txt", other.Root(), "b.txt", false, program(2)); err != nil {
			t.Fatal(err)
		}
		if len(opened) > 0 {
			t.Error("the rename has ended too late for this test")
		}
		f := <-opened
		if t.Failed() {
			return
		}
		b.writes(f, "O", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"b.txt"})
		b.is("the server", b.at("b.txt"), "Old")
	})
}

// A front has to know whether programs can write to the same files through another volume. A volume that was off meanwhile is the same one.
func TestWriteSharedPlaces(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		volume := func(id, connection, path string) Writable {
			return NewWritable(b.common, b.writing(), id, wire.Location{Connection: connection, Path: path}, func(name string) string { return name }, func(string) {})
		}
		docs := volume("v_docs", "c_2", "docs")
		volume("v_docs", "c_2", "docs")
		volume("v_other", "c_2", "docs and more")
		volume("v_same", "c_3", "docs")
		if docs.IsShared() || b.IsShared() {
			t.Error("a volume is shared with one that has other files")
		}
		letters, all := volume("v_letters", "c_2", "docs/letters"), volume("v_all", "c_3", "")
		if !docs.IsShared() || !letters.IsShared() || !all.IsShared() || b.IsShared() {
			t.Errorf("shared: %v, %v and %v, and %v", docs.IsShared(), letters.IsShared(), all.IsShared(), b.IsShared())
		}
	})
}

// The user changes a connection while a list is on its way. What our own steps have done since it was asked for is still newer than that list,
// or a program that mirrors the folder would delete its copy of a file that is at the server.
func TestWriteWhileAConnectionChanges(t *testing.T) {
	// The volume can also show an encrypted folder, and the user changes the connection below it.
	bench := func(t *testing.T, changed string) *writeBench {
		b := newWriteBench(t)
		if changed == "c_below" {
			b.room.Connection, b.room.Way = changed, "c_1\n"+changed
		}
		return b
	}
	for _, changed := range []string{"c_1", "c_2", "c_below"} {
		t.Run("a list on its way "+changed, inBubble(func(t *testing.T) {
			b, p := bench(t, changed), program(1)
			b.put("docs/a", "a")
			b.names("docs")
			time.Sleep(10 * time.Minute)
			b.mustFind("docs/a")
			b.set(func() {
				b.isEarly = true
				b.underway = func(call string) {
					if call == "list docs" {
						b.set(func() { b.underway = nil })
						time.Sleep(10 * time.Second)
					}
				}
			})
			b.saves(p, "docs/new", "mine")
			time.Sleep(3 * changes.Settle)
			go b.names("docs")
			time.Sleep(time.Second)
			b.is("sent", b.send(), []string{"docs/new"})
			waited := make(chan struct{})
			go func() {
				defer close(waited)
				if names, err := b.names("docs"); err != nil || !slices.Equal(names, []string{"a", "new"}) {
					t.Errorf("whoever waited for the list gets %q, %v", names, err)
				}
			}()
			time.Sleep(time.Second)
			b.common.Forget(changed)
			<-waited
		}))
		// A program has deleted it, so it is gone, and that needs no list in which nothing is missing.
		t.Run("a list that is not complete "+changed, inBubble(func(t *testing.T) {
			b := bench(t, changed)
			b.put("docs/a", "a")
			b.put("docs/old", "old")
			b.names("docs")
			b.removes(program(1), "docs/old", "")
			b.common.Forget(changed)
			b.set(func() { b.lost["docs"] = "the server could not read one of them" })
			time.Sleep(time.Minute)
			_, err := b.find("docs/old")
			b.fails("a look at what is gone", err, wire.CodePathNotFound)
		}))
	}
	// The connection leads to another server. What we have sent to the one before is not in its lists, and takes no name there.
	for _, changed := range []string{"c_1", "c_below"} {
		t.Run("another server "+changed, inBubble(func(t *testing.T) {
			b, p := bench(t, changed), program(1)
			b.writeSteps.set(func() { b.ignoresCase = true })
			b.put("docs/a", "a")
			b.saves(p, "docs/Letter", "mine")
			time.Sleep(changes.Longest)
			b.is("sent", b.send(), []string{"docs/Letter"})
			b.set(func() { delete(b.coreServer.files, "docs/Letter") })
			b.common.Forget(changed)
			time.Sleep(3 * time.Second)
			names, err := b.names("docs")
			if want := []string{"a"}; err != nil || !slices.Equal(names, want) {
				t.Errorf("got %q, %v and not %q", names, err, want)
			}
			b.saves(p, "docs/letter", "mine")
			time.Sleep(changes.Longest)
			b.is("sent there", b.send(), []string{"docs/letter"})
		}))
	}
}

// A program has a file open and reads it twice: first the version of the server, and then that of another program, before it was sent. What it writes
// afterwards replaces the second one, and is no conflict with anybody.
func TestWriteAfterAReadOfWhatWasNotSent(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "one")
		f := b.mustOpen(program(1), "a.txt", toChange)
		reads := func(want string) {
			t.Helper()
			got, err := b.all(f)
			b.is("the open file", fmt.Sprint(got, err), fmt.Sprint(want, nil))
		}
		reads("one")
		b.saves(program(2), "a.txt", "two")
		reads("two")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.writes(f, "T", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent then", b.send(), []string{"a.txt"})
		b.is("the server", b.at("a.txt"), "Two")
	})
}
