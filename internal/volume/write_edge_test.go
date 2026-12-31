package volume

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A disk that is full costs the version that is being written, and never the one before it. The program hears of it at every later step.
func TestWriteWithoutRoom(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "a.txt", "good")
		f := b.mustOpen(p, "a.txt", toAppend)
		b.writes(f, "+", 0)
		b.spool.Set(func(s *testspool.Spool) { s.Most = 12 })
		if _, _, err := f.Write(t.Context(), []byte("too much for this disk"), 0); !errors.Is(err, ErrFull) {
			t.Errorf("a write without room: %v", err)
		}
		b.spool.Set(func(s *testspool.Spool) { s.Most = 0 })
		if _, _, err := f.Write(t.Context(), []byte("x"), 0); !errors.Is(err, ErrFull) {
			t.Errorf("the next write: %v", err)
		}
		for what, err := range map[string]error{"cut": f.Truncate(t.Context(), 0), "fsync": f.Sync(), "close": f.Flush()} {
			if !errors.Is(err, ErrFull) {
				t.Errorf("%s: %v", what, err)
			}
		}
		b.is("what others read", b.readsAs(program(2), "a.txt"), "good")
		f.Close()
		b.is("changes", b.rows(), []string{"settling a.txt", "incomplete a.txt"})
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "good")
		b.isLeft("good+")
	})
}

// isLeft checks what is in the spool after a failure of the power. What was never whole is in the list too, as far as it came.
func (b *writeBench) isLeft(want ...string) {
	b.Helper()
	// People decide by this size whether they delete it for good, and whoever sends it compares both with the file.
	err := b.db.Read(b.Context(), func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		for _, c := range all {
			v, err := changes.VersionOf(tx, c.Whole)
			if err != nil {
				return err
			}
			f, err := b.spool.Open(c.Whole)
			if err != nil {
				return err
			}
			if v.Size != f.Size() || !v.MTime.Equal(f.Time()) {
				b.Errorf("%s (%s) has %d bytes of %v, and the list says %d of %v", c.At.Path, c.State, f.Size(), f.Time(), v.Size, v.MTime)
			}
			f.Close()
		}
		return err
	})
	if err != nil {
		b.Fatal(err)
	}
	b.spool.Crash(true)
	b.is("what is left without power", slices.Sorted(maps.Values(b.spool.Files())), want)
}

// What was deleted goes when the spool needs the room, and nothing else.
func TestWriteMakesRoom(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		for _, name := range []string{"first", "second", "third"} {
			b.saves(p, name, "0123456789")
			time.Sleep(changes.Settle)
		}
		b.removes(p, "first", "")
		time.Sleep(time.Second)
		b.removes(p, "second", "")
		b.spool.Set(func(s *testspool.Spool) { s.Most = 35 })
		b.saves(p, "fourth", "0123456789")
		b.is("changes", b.rows(), []string{"deleted second", "settling third", "settling fourth"})
		if room := b.Room(); room != 5 {
			t.Errorf("there is room for %d", room)
		}
		if err := b.MakesRoom(); err != nil || len(b.rows()) != 3 {
			t.Errorf("with some room: %v, %q", err, b.rows())
		}
		b.spool.Set(func(s *testspool.Spool) { s.Most = 30 })
		if err := b.MakesRoom(); err != nil {
			t.Error(err)
		}
		b.is("changes when nothing had room", b.rows(), []string{"settling third", "settling fourth"})
		b.spool.Set(func(s *testspool.Spool) { s.Most = 20 })
		if err := b.MakesRoom(); !errors.Is(err, ErrFull) {
			t.Errorf("when nothing can go: %v", err)
		}
	})
}

// What is too large for the spool in any case takes nothing away: what was deleted can still be put back, and nobody else has it.
func TestWriteThatNeverFits(t *testing.T) {
	const far = 1 << 62
	for name, does := range map[string]func(b *writeBench, p Program) error{
		"a write": func(b *writeBench, p Program) error {
			f := b.mustOpen(p, "new", toSave)
			defer f.Close()
			_, _, err := f.Write(b.Context(), make([]byte, 60), 0)
			return err
		},
		"far behind the end": func(b *writeBench, p Program) error {
			f := b.mustOpen(p, "new", toSave)
			defer f.Close()
			_, _, err := f.Write(b.Context(), []byte("x"), far)
			return err
		},
		"a size": func(b *writeBench, p Program) error {
			f := b.mustOpen(p, "new", toSave)
			defer f.Close()
			return f.Truncate(b.Context(), far)
		},
		"a file at the server": func(b *writeBench, p Program) error {
			_, err := b.opens(p, "large", toAppend)
			return err
		},
		"a copy of what waits": func(b *writeBench, p Program) error {
			f := b.mustOpen(p, "waits", toAppend)
			defer f.Close()
			b.writeSteps.set(func() { b.woken = 0 })
			_, _, err := f.Write(b.Context(), []byte("x"), 0)
			if b.woken == 0 {
				b.Error("the queue does not hear that nobody writes the next version")
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				p := program(1)
				b.put("large", strings.Repeat("x", 60))
				for _, name := range []string{"first", "second"} {
					b.saves(p, name, "0123456789")
					time.Sleep(changes.Settle)
					b.removes(p, name, "")
				}
				b.saves(p, "waits", strings.Repeat("x", 25))
				b.spool.Set(func(s *testspool.Spool) { s.Most = 48 })
				if err := does(b, p); !errors.Is(err, ErrFull) {
					t.Errorf("without room: %v", err)
				}
				if rows := b.rows(); !slices.Contains(rows, "deleted first") || !slices.Contains(rows, "deleted second") {
					t.Errorf("of what was deleted, only this can come back: %v", rows)
				}
				if n := b.count("open large"); n != 0 {
					t.Errorf("the file that does not fit was opened %d times", n)
				}
			})
		})
	}
}

// If the disk refuses although it seems to have room, as with a limit for the user, only as much goes as the program wants to write.
func TestWriteOverTheLimitOfTheUser(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		for _, name := range []string{"first", "second", "third", "fourth"} {
			b.saves(p, name, "0123456789")
			time.Sleep(changes.Settle)
			b.removes(p, name, "")
			time.Sleep(time.Second)
		}
		f := b.mustOpen(p, "new", toSave)
		defer f.Close()
		refusals := 0
		b.spool.Set(func(s *testspool.Spool) {
			s.Fail = func(call string, _ int64) error {
				if call != "write" {
					return nil
				}
				refusals++
				return &spool.FullError{Missing: 15, OfDisk: true}
			}
		})
		if _, _, err := f.Write(t.Context(), []byte("123456789012345"), 0); !errors.Is(err, ErrFull) || refusals != 2 {
			t.Errorf("the disk has refused %d times, and then: %v", refusals, err)
		}
		if rows := b.rows(); !slices.Contains(rows, "deleted third") || slices.Contains(rows, "deleted second") {
			t.Errorf("then the changes are %v", rows)
		}
	})
}

// sendsUntold sends a file, and the core hears of it only when somebody calls the function that it returns.
func (b *writeBench) sendsUntold(path string) (tells func()) {
	b.coreBench.Helper()
	return b.tellsLate(func() { b.is("sent", b.send(), []string{path}) })
}

// tellsLate does something, and the queue tells of it only when somebody calls the function that it returns.
func (b *writeBench) tellsLate(do func()) (tells func()) {
	b.coreBench.Helper()
	var late []changes.News
	told := b.writeSteps.told
	b.writeSteps.set(func() { b.writeSteps.told = func(is changes.News) { late = append(late, is) } })
	do()
	b.writeSteps.set(func() { b.writeSteps.told = told })
	return func() {
		for _, is := range late {
			told(is)
		}
	}
}

// A program goes on with a file at the moment in which the server gets the version before, and the core does not know that yet. The file at
// the server is its own, so it is replaced, and that is no conflict.
func TestWriteWhileTheVersionBeforeArrives(t *testing.T) {
	for name, how := range map[string]Access{"at the end": toAppend, "into it": toChange} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				p := program(1)
				b.put("a.txt", "theirs")
				b.saves(p, "a.txt", "one")
				time.Sleep(changes.Settle)
				f := b.mustOpen(p, "a.txt", how)
				tells := b.sendsUntold("a.txt")
				b.writes(f, "two", AtEnd)
				tells()
				b.closes(f)
				time.Sleep(changes.Settle)
				b.is("sent again", b.send(), []string{"a.txt"})
				b.is("the server", b.at("a.txt"), "onetwo")
			})
		})
	}
}

// The server has just got a file, and a program does something with it before the core hears of that. The file does not vanish from the folder
// for this moment, or whoever mirrors the folder would delete the copy. The last list is from before.
func TestWriteStaysInTheListWhileItArrives(t *testing.T) {
	for name, does := range map[string]func(b *writeBench, p Program, n Node) error{
		"chmod":  func(b *writeBench, p Program, n Node) error { return b.Writable.SetMode(b.Context(), n, 0o600, p) },
		"a read": func(b *writeBench, p Program, n Node) error { b.readsAs(p, "docs/a.txt"); return nil },
		"a time": func(b *writeBench, p Program, n Node) error {
			_ = b.Writable.SetTime(b.Context(), n, time.Now(), p)
			return nil
		},
		"a write": func(b *writeBench, p Program, n Node) error {
			f := b.mustOpen(p, "docs/a.txt", toAppend)
			defer f.Close()
			return nil
		},
		"the news that its sending has begun, which comes late": func(b *writeBench, p Program, n Node) error {
			b.common.mu.Lock()
			e := b.common.writes.places[b.Writable.(*writable).place(n.Path)]
			b.common.mu.Unlock()
			b.common.writes.told(changes.News{Changes: []int64{e.row.N}})
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				p := program(1)
				b.put("docs/other", "x")
				b.saves(p, "docs/a.txt", "one")
				time.Sleep(changes.Settle)
				docs, n := b.folder("docs"), b.mustFind("docs/a.txt")
				lists := func(when string) {
					t.Helper()
					all, err := b.Writable.List(t.Context(), docs)
					if err != nil || len(all) != 2 || all[0].Size+all[1].Size != 4 {
						t.Errorf("%s, the folder has %+v: %v", when, all, err)
					}
				}
				lists("before")
				tells := b.sendsUntold("docs/a.txt")
				if err := does(b, p, n); err != nil {
					t.Error(err)
				}
				lists("while it arrives")
				if m := b.mustFind("docs/a.txt"); m.File != n.File || m.Version != n.Version {
					t.Errorf("it is another file: %+v and %+v", n, m)
				}
				tells()
				lists("afterwards")
				time.Sleep(time.Hour)
				lists("later")
			})
		})
	}
}

// If the kernel goes away, nobody knows whether a writer was done. The version before that is sent.
func TestWriteAbandoned(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "a.txt", "good")
		f := b.mustOpen(p, "a.txt", toSave)
		b.writes(f, "ha", 0)
		reader := b.mustOpen(p, "a.txt", toRead)
		time.Sleep(changes.Settle)
		b.is("sent while it writes", len(b.send()), 0)
		b.writeSteps.set(func() { b.woken = 0 })
		f.Abandon(nil)
		reader.Abandon(nil)
		b.is("changes", b.rows(), []string{"settling a.txt", "interrupted a.txt"})
		if b.woken == 0 { // or it would wait for a minute more
			t.Error("the queue does not hear that it can send the version before that")
		}
		b.is("content", b.readsAs(p, "a.txt"), "good")
		// It is the same if another program still writes.
		one, two := b.mustOpen(p, "b.txt", toSave), b.mustOpen(program(2), "b.txt", toAppend)
		b.writes(one, "one", 0)
		b.writes(two, "two", 0)
		one.Abandon(nil)
		b.closes(two)
		b.is("changes", b.rows(), []string{"settling a.txt", "interrupted a.txt", "interrupted b.txt"})
		b.isLeft("good", "ha", "onetwo")
	})
}

// A program that writes on while the file of a killed one still waits for the disk, or for whoever is just at work on it, says itself when all is whole.
func TestWriteOnDuringAnAbandonment(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		killed, one := b.mustOpen(program(2), "a.txt", toSave), b.mustOpen(program(1), "a.txt", toAppend)
		b.writes(killed, "k", 0)
		b.writes(one, "1", AtEnd)
		if err := one.Flush(); err != nil {
			t.Fatal(err)
		}
		e := one.(*handle).edit
		e.turn <- struct{}{}
		var both sync.WaitGroup
		var hasWritten atomic.Bool
		both.Go(func() { b.writes(one, "2", AtEnd); hasWritten.Store(true) })
		synctest.Wait()
		both.Go(func() { killed.Abandon(func() bool { return !hasWritten.Load() }) })
		synctest.Wait()
		e.free()
		both.Wait()
		b.closes(one)
		b.is("changes", b.rows(), []string{"settling a.txt"})
	})
}

// A program that writes on after another one was killed says itself when all of it is whole. It can have closed the file before, as whoever
// starts a child does.
func TestWriteOnAfterAnAbandonment(t *testing.T) {
	for writesOn, want := range map[bool][]string{true: {"settling a.txt"}, false: {"interrupted a.txt"}} {
		t.Run(fmt.Sprint(writesOn), func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				killed, one := b.mustOpen(program(2), "a.txt", toSave), b.mustOpen(program(1), "a.txt", toAppend)
				b.writes(killed, "k", 0)
				b.writes(one, "1", AtEnd)
				if err := one.Flush(); err != nil {
					t.Fatal(err)
				}
				killed.Abandon(nil)
				if writesOn {
					b.writes(one, "2", AtEnd)
				}
				b.closes(one)
				b.is("changes", b.rows(), want)
			})
		})
	}
}

// Whoever has read half a new file of a program that is killed must hear that there is more. Then he asks for it, and gets the error.
func TestWriteSizeOfWhatIsAbandoned(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		f := b.mustOpen(program(1), "a.txt", toSave)
		b.writes(f, "half", 0)
		seen := b.mustFind("a.txt")
		reader := b.mustOpen(program(2), "a.txt", toRead)
		b.writes(f, " and more", 4)
		f.Abandon(nil)
		now := b.Now(seen)
		if is := reader.Node(); now.File != seen.File || now.Size != 13 || now.Version == seen.Version || now.Size != is.Size || !is.IsWeak {
			t.Errorf("for whoever has it open, it is %+v, and the open file is %+v", now, is)
		}
		if b.Now(now) != now {
			t.Errorf("the second time it is %+v", b.Now(now))
		}
		b.saves(program(3), "a.txt", "good")
		if n := b.mustFind("a.txt"); n.Size != 4 || b.Now(n).Version != n.Version {
			t.Errorf("the next file there is %+v", b.Now(n))
		}
		b.closes(reader)
	})
}

// Two programs share a file through two volumes, as on every disk, and lines at the end go to the end.
func TestWriteThroughTwoVolumes(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/log", "")
		other := b.volume("docs")
		one := b.mustOpen(program(1), "docs/log", toAppend)
		n, err := other.Look(t.Context(), other.Root(), "log")
		if err != nil {
			t.Fatal(err)
		}
		if n.File != one.Node().File {
			t.Errorf("in the other volume it is another file: %q and %q", n.File, one.Node().File)
		}
		two, err := other.OpenFor(t.Context(), n, toAppend, program(2))
		if err != nil {
			t.Fatal(err)
		}
		b.writes(one, "1", 0)
		if _, at, err := two.Write(t.Context(), []byte("2"), AtEnd); at != 1 || err != nil {
			t.Errorf("the second line is at %d: %v", at, err)
		}
		b.writes(one, "3", 1)
		if one.Node().Version != two.Node().Version || two.Node().Path != "log" || one.Node().Path != "docs/log" {
			t.Errorf("the nodes are %+v and %+v", one.Node(), two.Node())
		}
		b.closes(one)
		b.is("changes while the other one has it open", b.rows(), []string{"open docs/log"})
		b.closes(two)
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("docs/log"), "123")

		// Somebody takes it out of the second volume. A program there goes on with it, and it has no other name for that program.
		if n, err = other.Look(t.Context(), other.Root(), "log"); err != nil {
			t.Fatal(err)
		}
		if two, err = other.OpenFor(t.Context(), n, toAppend, program(2)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := two.Write(t.Context(), []byte("4"), AtEnd); err != nil {
			t.Error(err)
		}
		b.renames(program(1), "docs/log", "elsewhere", "")
		if now := b.mustFind("elsewhere"); now.File != n.File || two.Node().Path != "log" || other.Now(n).Path != "log" {
			t.Errorf("after a rename it is %+v, and in the other volume %+v and %+v", now, two.Node(), other.Now(n))
		}
		b.closes(two)
	})
}

// Times are those of the program, also after the file was sent to a server that knows only full seconds.
func TestWriteTimes(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		at := time.Date(2001, 2, 3, 4, 5, 6, 789, time.UTC)
		f := b.mustOpen(p, "a.txt", toSave)
		b.writes(f, "a", 0)
		if err := f.SetTime(t.Context(), at); err != nil {
			t.Error(err)
		}
		b.closes(f)
		version := b.mustFind("a.txt").Version
		later := at.Add(time.Hour)
		if err := b.Writable.SetTime(t.Context(), b.mustFind("a.txt"), later, p); err != nil {
			t.Errorf("a time after the close: %v", err)
		}
		time.Sleep(changes.Settle)
		b.send()
		b.set(func() { b.server.files["a.txt"].mtime = new(later.Truncate(time.Second)) })
		b.told(changes.News{Came: map[wire.Location]wire.Entry{{Connection: "c_1", Path: "a.txt"}: b.server.entry("a.txt", b.server.files["a.txt"], false)}, When: time.Now()})
		time.Sleep(time.Minute)
		n := b.mustFind("a.txt")
		if n.MTime == nil || !(n.MTime.Equal(later) && n.Version == version || n.MTime.Equal(later.Truncate(time.Second))) {
			t.Errorf("after it was sent: %+v, and before %q", n, version)
		}
		b.writeSteps.set(func() { b.timeless = true })
		if err := b.Writable.SetTime(t.Context(), n, at, p); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("the time of a file at a server that cannot set it: %v", err)
		}
		r := b.mustOpen(p, "a.txt", toChange)
		defer r.Close()
		if err := r.SetTime(t.Context(), at); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("the time of a file that was only opened: %v", err)
		}
	})
}

// While the server is away, what is here can be read and written, and nothing new can be opened. Nobody waits.
func TestWriteWithoutTheServer(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.put("docs/a.txt", "a")
		b.put("docs/b.txt", "b")
		f := b.mustOpen(p, "docs/a.txt", toChange)
		b.set(func() { b.down = errCoreDown })
		b.writeSteps.set(func() { b.shut = errCoreDown })
		b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "nobody is there"})
		time.Sleep(10 * time.Second)
		begun := time.Now()
		b.writes(f, "A", 0)
		b.closes(f)
		b.is("the change", b.readsAs(p, "docs/a.txt"), "A")
		b.saves(p, "docs/a.txt", "A2")
		if _, err := b.opens(p, "docs/b.txt", toSave); !isCode(err, wire.CodeRemoteUnreachable) {
			t.Errorf("another file: %v", err)
		}
		b.is("time", time.Since(begun), time.Duration(0))
		b.is("changes", b.rows(), []string{"settling docs/a.txt"})
	})
}

// A program that is ended while its file is fetched is gone at once, also from a frozen server, and nothing is left of it.
func TestWriteFetchIsEnded(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("film", strings.Repeat("0123456789", 1<<18)) // larger than one part
		n := b.mustFind("film")
		b.speed = 100 << 10
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		type result struct {
			f   File
			err error
		}
		second := make(chan result, 1)
		go func() {
			time.Sleep(time.Second)
			f, err := b.OpenFor(t.Context(), n, toChange, program(2))
			second <- result{f, err}
		}()
		begun := time.Now()
		if _, err := b.OpenFor(ctx, n, toChange, program(1)); !errors.Is(err, context.DeadlineExceeded) || time.Since(begun) != 5*time.Second {
			t.Errorf("the first program after %v: %v", time.Since(begun), err)
		}
		r := <-second // the other one gets what was begun
		if r.err != nil {
			t.Fatal(r.err)
		}
		if opens := b.count("open film"); opens != 1 {
			t.Errorf("the file was opened %d times", opens)
		}
		b.closes(r.f)
		time.Sleep(time.Second)
		b.is("changes", len(b.rows()), 0)
		b.is("the spool", len(b.spool.Files()), 0)

		short, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := b.OpenFor(short, n, toChange, program(3)); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the third program: %v", err)
		}
		time.Sleep(3 * time.Second) // the rest would need 22 more
		b.is("files of the spool that are open", b.spool.Opened(), 0)

		b.freeze("film")
		ctx, cancel = context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := b.OpenFor(ctx, n, toChange, program(1)); err == nil {
			t.Error("a frozen server has a file")
		}
		time.Sleep(time.Minute)
		b.is("changes", len(b.rows()), 0)
		b.is("the spool", len(b.spool.Files()), 0)
		b.thaw("film")
	})
}

// The file at the server can become another one while it is fetched, or right before.
func TestWriteFetchOfAnotherFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		n := b.mustFind("a.txt")
		b.put("a.txt", "theirs").mtime = new(time.Now().Add(-time.Minute))
		for _, how := range []Access{toChange, toSave, toAppend} {
			if _, err := b.OpenFor(t.Context(), n, how, program(1)); !isCode(err, wire.CodeChanged) {
				t.Errorf("%+v: %v", how, err)
			}
		}
		b.is("changes", len(b.rows()), 0)
		f := b.mustOpen(program(1), "a.txt", toAppend) // the kernel looks once more
		b.writes(f, "!", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "theirs!")
		b.set(func() { delete(b.server.files, "a.txt") })
		if _, err := b.OpenFor(t.Context(), n, toChange, program(1)); err == nil {
			t.Error("a file that is gone can be opened")
		}
	})
}

// Somebody else replaces a file while a program has it open here, and nothing of it waits: the program goes on with its own content, and what
// it writes gets a name of its own.
func TestWriteAfterItLostItsPlace(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		first := b.mustOpen(program(1), "a.txt", toChange)
		b.put("a.txt", "theirs").mtime = new(time.Now().Add(-time.Minute))
		time.Sleep(10 * time.Second)
		b.is("a new reader", b.readsAs(program(2), "a.txt"), "theirs")
		second := b.mustOpen(program(2), "a.txt", toAppend)
		b.writes(second, "+", 0)
		b.writes(first, "O", 0)
		got, err := b.all(first)
		if b.is("the first program", got, "Old"); err != nil {
			t.Error(err)
		}
		b.closes(first)
		b.closes(second)
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "theirs+")
		names, _ := b.names("")
		slices.Sort(names)
		if len(names) != 2 || !strings.HasPrefix(names[0], "a (conflict ") || b.at(names[0]) != "Old" {
			t.Errorf("the folder has %q", names)
		}
	})
}

// A program has a file open through a volume that shows only its old folder, and another volume has moved it out of there. If it loses its place there, what
// the program writes gets a name that nothing has: the file of an earlier conflict stays where programs have seen it.
func TestConflictOutsideOfItsVolume(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a.txt", "old")
		f, err := b.opensIn(b.volume("docs"), program(1), "a.txt", toAppend)
		if err != nil {
			t.Fatal(err)
		}
		b.renames(program(2), "docs/a.txt", "a.txt", "")
		b.saves(program(2), "b.txt", "new")
		b.renames(program(2), "b.txt", "a.txt", "")
		first := changes.ConflictName("a.txt", time.Now(), 1)
		b.put(first, "of an earlier conflict")
		time.Sleep(10 * time.Second)
		b.is("the file of the earlier conflict", b.readsAs(program(3), first), "of an earlier conflict")
		b.writes(f, " and more", 0)
		b.is("the file of the earlier conflict after the write", b.readsAs(program(3), first), "of an earlier conflict")
		b.closes(f)
		time.Sleep(changes.Settle)
		b.send()
		b.is("the texts", []string{b.at("a.txt"), b.at(first), b.at(changes.ConflictName("a.txt", time.Now(), 2))}, []string{"new", "of an earlier conflict", "old and more"})
	})
}

// The user gives a change up while a program has the file open. What that program writes afterwards is not lost, also if it is faster than
// the news.
func TestWriteAfterItWasGivenUp(t *testing.T) {
	for name, isTold := range map[string]bool{"told": true, "not told yet": false} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				p, name := program(1), strings.Repeat("a", 36)+".txt"
				b.set(func() { b.room.Longest = 40 }) // as in an encrypted folder
				b.saves(p, name, "one")
				f := b.mustOpen(p, name, toChange)
				b.gives(name, isTold)
				b.writes(f, "O", 0)
				b.closes(f)
				time.Sleep(changes.Settle)
				sent := b.send()
				if len(sent) != 1 || !strings.HasPrefix(sent[0], "aaaaaaaa (conflict ") || len(sent[0]) != 40 || b.at(sent[0]) != "One" {
					t.Errorf("sent %q", sent)
				}
			})
		})
	}
}

// After a save that has failed, a program goes on with what it has seen before: its next save is no conflict, unless somebody else has saved.
func TestWriteAgainAfterAnError(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		p := program(1)
		b.is("read", b.readsAs(p, "a.txt"), "old")
		f := b.mustOpen(p, "a.txt", toSave)
		b.writes(f, "1", 0)
		b.spool.Set(func(s *testspool.Spool) { s.Fail = func(call string, _ int64) error { return failOn(call, "write") } })
		if _, _, err := f.Write(t.Context(), []byte("2"), 1); err == nil {
			t.Error("a write without a disk has worked")
		}
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		f.Close()
		b.saves(p, "a.txt", "new")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.is("the server", b.at("a.txt"), "new")
	})
}

// What the core writes down for the queue and for the next engine.
func TestWriteRows(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		for _, name := range []string{"docs/a.txt", "docs/b", "docs/c", "docs/d", "docs/e"} {
			b.put(name, "old")
		}
		row := func() (c changes.Change, next changes.Version) {
			t.Helper()
			err := b.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
				if c, _, err = changes.At(tx, wire.Location{Connection: "c_1", Path: "docs/a.txt"}); err == nil && c.Next != 0 {
					next, err = changes.VersionOf(tx, c.Next)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			return c, next
		}
		f := b.mustOpen(program(1), "docs/a.txt", toChange)
		b.writes(f, "O", 0)
		sum := sha256.Sum256([]byte("old"))
		if c, _ := row(); c.Base == nil || c.Base.SHA256 != hex.EncodeToString(sum[:]) || c.Volume != "v_1" {
			t.Errorf("the change is %+v with the base %+v", c, c.Base)
		}
		if c, _ := row(); len(c.Neighbours) != 3 || slices.Contains(c.Neighbours, "a.txt") {
			t.Errorf("the neighbours are %q", c.Neighbours)
		}
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		if _, v := row(); v.ClosedAt == nil || v.Size != 3 {
			t.Errorf("after the close: %+v", v)
		}
		b.writes(f, "L", 1)
		if _, v := row(); v.ClosedAt != nil {
			t.Errorf("after a write behind the close: %+v", v)
		}
		b.closes(f)
	})
}

// A file whose version nobody can tell from the next one stays like that while a program only has it open, so that nothing of it is kept.
func TestWriteOfAWeakFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old").mtime = new(time.Now())
		f := b.mustOpen(program(1), "a.txt", toChange)
		if n := f.Node(); !n.IsWeak {
			t.Errorf("before the first write: %+v", n)
		}
		b.writes(f, "O", 0)
		if n := f.Node(); n.IsWeak {
			t.Errorf("after the first write: %+v", n)
		}
		b.closes(f)
	})
}

// A step of the database that fails at the end of a version is made again until it works, and nobody waits for that.
func TestWriteIsWrittenDownLater(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		f := b.mustOpen(program(1), "a.txt", toSave)
		b.writes(f, "one", 0)
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		b.breaksTable(true)
		f.Close()
		b.is("changes", b.rows(), []string{"open a.txt"})
		b.is("content", b.readsAs(program(2), "a.txt"), "one")
		b.breaksTable(false)
		time.Sleep(2 * time.Second)
		b.is("changes", b.rows(), []string{"settling a.txt"})
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "one")
	})
}

// A close that cannot be written down is an error, and then the version is never sent by itself.
func TestWriteCloseThatFails(t *testing.T) {
	for _, what := range []string{"sync", "database"} {
		t.Run(what, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.saves(program(1), "a.txt", "good")
				f := b.mustOpen(program(1), "a.txt", toSave)
				b.writes(f, "bad", 0)
				if what == "sync" {
					b.spool.Set(func(s *testspool.Spool) { s.Fail = func(call string, _ int64) error { return failOn(call, "sync") } })
				} else {
					b.breaksTable(true)
				}
				if f.Flush() == nil {
					t.Error("the close has worked")
				}
				b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
				if f.Flush() == nil || f.Sync() == nil {
					t.Error("the second close has worked")
				}
				if what != "sync" {
					b.breaksTable(false)
				}
				time.Sleep(2 * time.Second)
				f.Close()
				b.is("changes", b.rows(), []string{"settling a.txt", "incomplete a.txt"})
				b.is("content", b.readsAs(program(2), "a.txt"), "good")
				time.Sleep(changes.Settle)
				b.send()
				b.is("the server", b.at("a.txt"), "good")
			})
		})
	}
}

// Before the computer sleeps, and at the end of the engine, only what needs the server is refused.
func TestWriteAtTheEnd(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("b.txt", "b")
		n := b.mustFind("b.txt")
		p := program(1)
		f := b.mustOpen(p, "a.txt", toSave)
		b.common.Sleep(true)
		b.writes(f, "one", 0)
		if err := f.Flush(); err != nil {
			t.Error(err)
		}
		if _, err := b.OpenFor(t.Context(), n, toSave, p); !errors.Is(err, errAsleep) {
			t.Errorf("an open while the computer goes to sleep: %v", err)
		}
		b.common.Sleep(false)
		done := make(chan time.Duration, 1)
		begun := time.Now()
		go func() {
			b.common.ending(t.Context())
			done <- time.Since(begun)
		}()
		time.Sleep(time.Second)
		if _, err := b.OpenFor(t.Context(), n, toSave, p); !errors.Is(err, errStopping) {
			t.Errorf("an open at the end of the engine: %v", err)
		}
		if _, err := b.Create(t.Context(), b.Writable.Root(), "new", toSave, p); !errors.Is(err, errStopping) {
			t.Errorf("a new file at the end of the engine: %v", err)
		}
		b.writes(f, " two", 3)
		b.closes(f)
		if took := <-done; took < time.Second || took > 2*time.Second {
			t.Errorf("the engine has waited for %v", took)
		}
		b.common.Close()
		b.is("changes", b.rows(), []string{"settling a.txt"})
	})
}

// Files that nobody may replace cannot be written, and the list says nothing else than the server.
func TestWriteIsRefused(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "a")
		b.put("busy/a.txt", "a")
		p := program(1)
		n, folder := b.mustFind("a.txt"), b.mustFind("busy")
		b.writeSteps.set(func() { b.busy["busy"] = true })
		if _, err := b.OpenFor(t.Context(), b.mustFind("busy/a.txt"), toSave, p); !isCode(err, wire.CodeInUse) {
			t.Errorf("a file with which a transfer works: %v", err)
		}
		if _, err := b.Create(t.Context(), folder, "new", toSave, p); !isCode(err, wire.CodeInUse) {
			t.Errorf("a new file where a transfer works: %v", err)
		}
		b.Writable.(*writable).with.MayWrite = func(wire.Location) error { return wire.Errorf(wire.CodeCannotWrite, "no") }
		for what, do := range map[string]func() error{
			"open":   func() error { _, err := b.OpenFor(t.Context(), n, toSave, p); return err },
			"create": func() error { _, err := b.Create(t.Context(), b.Writable.Root(), "new", toSave, p); return err },
			"mkdir": func() error {
				_, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "new", 0o755, Program{})
				return err
			},
			"unlink": func() error { return b.Remove(t.Context(), b.Writable.Root(), "a.txt", p) },
			"rmdir":  func() error { return b.RemoveFolder(t.Context(), b.Writable.Root(), "busy", Program{}) },
			"rename": func() error {
				return b.Rename(t.Context(), b.Writable.Root(), "a.txt", b.Writable.Root(), "b.txt", false, p)
			},
		} {
			if err := do(); !isCode(err, wire.CodeCannotWrite) {
				t.Errorf("%s: %v", what, err)
			}
		}
		b.is("changes", len(b.rows()), 0)
		b.is("read", b.readsAs(p, "a.txt"), "a")

		// Only one folder can be like that, such as an encrypted one. Nothing goes in there, and nothing comes out.
		b.Writable.(*writable).with.MayWrite = func(at wire.Location) error {
			if strings.HasPrefix(at.Path+"/", "busy/") {
				return wire.Errorf(wire.CodeCannotWrite, "no")
			}
			return nil
		}
		b.writeSteps.set(func() { delete(b.busy, "busy") })
		root := b.Writable.Root()
		for what, err := range map[string]error{
			"in":  b.Rename(t.Context(), root, "a.txt", folder, "b.txt", false, p),
			"out": b.Rename(t.Context(), folder, "a.txt", root, "b.txt", false, p),
			"all": b.Rename(t.Context(), root, "busy", root, "idle", false, p),
		} {
			if !isCode(err, wire.CodeCannotWrite) {
				t.Errorf("a rename, %s: %v", what, err)
			}
		}
		b.is("in the folder", b.readsAs(p, "busy/a.txt"), "a")
	})
}

// Two connections can have files with the same path, size and time. They are never the same file.
func TestWriteOfTwoConnections(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		other := NewWritable(b.common, b.writing(), "v_2", wire.Location{Connection: "c_2"}, func(name string) string { return name }, func(string) {})
		one := b.mustFind("a.txt")
		two, err := other.Look(t.Context(), other.Root(), "a.txt")
		if err != nil || one.File == two.File {
			t.Fatalf("%+v and %+v: %v", one, two, err)
		}
		r, err := other.OpenFor(t.Context(), two, toRead, program(2))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		b.saves(program(1), "a.txt", "new")
		got, err := b.all(r)
		if b.is("the other connection", got, "old"); err != nil {
			t.Error(err)
		}
	})
}

// A program can map a file and close it, and write afterwards. When the kernel lets go of it, all of that is on the disk before the version
// counts as whole.
func TestWriteAfterTheLastClose(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		f := b.mustOpen(program(1), "a.txt", toSave)
		b.writes(f, "one", 0)
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		b.writes(f, " two", 3)
		f.Close()
		b.spool.Crash(true)
		for n, text := range b.spool.Files() {
			b.is("file "+decimal(n), text, "one two")
		}
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "one two")
	})
}

// The queue has sent a save in the moment in which its program deletes the file or gives it another name. The program means its own file, and
// not the one before that.
func TestWriteSentInTheSameMoment(t *testing.T) {
	for what, does := range map[string]func(b *writeBench, p Program){
		"a deletion": func(b *writeBench, p Program) { b.removes(p, "a.txt", "") },
		"a rename":   func(b *writeBench, p Program) { b.renames(p, "a.txt", "b.txt", "") },
	} {
		t.Run(what, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				p := program(1)
				b.put("a.txt", "old")
				b.put("c.txt", "old")
				b.is("the file", b.readsAs(p, "a.txt"), "old")
				b.saves(p, "a.txt", "newer")
				time.Sleep(changes.Settle)
				b.writeSteps.set(func() { b.before = func() { b.send() } })
				does(b, p)
				b.is("the old place", b.at("a.txt"), "(nothing)")
				if what == "a rename" {
					b.is("the new place", b.at("b.txt"), "newer")
				}
				b.is("changes", len(b.rows()), 0)
				// Whoever else has saved there is still safe.
				b.is("the file", b.readsAs(p, "c.txt"), "old")
				b.saves(p, "c.txt", "newest")
				time.Sleep(changes.Settle)
				b.writeSteps.set(func() {
					b.before = func() {
						b.send()
						b.put("c.txt", "theirs")
					}
				})
				if err := b.Writable.Remove(t.Context(), b.Writable.Root(), "c.txt", p); wire.CodeOf(err) != wire.CodeChanged {
					t.Errorf("the deletion of the file of somebody else: %v", err)
				}
				b.is("the server", b.at("c.txt"), "theirs")
			})
		})
	}
}

// Another file gets the name of one that a program still writes. Both are kept, the second one under a name of its own.
func TestWriteAfterARenameOverIt(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		slow, editor := program(1), program(2)
		f := b.mustOpen(slow, "a.txt", toSave)
		b.writes(f, "slow", 0)
		b.saves(editor, "tmp", "from the editor")
		b.renames(editor, "tmp", "a.txt", "")
		b.is("the file", b.readsAs(program(3), "a.txt"), "from the editor")
		b.writes(f, " and long", 4)
		b.closes(f)
		time.Sleep(changes.Settle)
		sent := b.send()
		if len(sent) != 2 || b.at("a.txt") != "from the editor" || b.at(sent[0]) != "slow and long" {
			t.Errorf("sent %q: %q and %q", sent, b.at("a.txt"), b.at(sent[0]))
		}
		b.is("the spool", len(b.spool.Files()), 0)
	})
}

// The same if somebody makes the other file only when the rename has looked already whether the name is free. And if the server gets the
// other one in this moment, that is what the rename replaces, and no file of a stranger.
func TestWriteWhileARenameLooks(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		slow, editor := program(1), program(2)
		b.saves(editor, "tmp", "from the editor")
		var f File
		b.asked = func() {
			f = b.mustOpen(slow, "a.txt", toSave)
			b.writes(f, "slow", 0)
		}
		b.renames(editor, "tmp", "a.txt", "")
		b.writes(f, " and long", 4)
		b.closes(f)
		time.Sleep(changes.Settle)
		if sent := b.send(); len(sent) != 2 || b.at("a.txt") != "from the editor" || b.at(sent[0]) != "slow and long" {
			t.Errorf("sent %q: %q and %q", sent, b.at("a.txt"), b.at(sent[0]))
		}

		b.saves(slow, "b.txt", "slow")
		time.Sleep(changes.Settle)
		b.saves(editor, "tmp", "from the editor")
		b.asked = func() { b.is("sent meanwhile", b.send(), []string{"b.txt"}) }
		b.renames(editor, "tmp", "b.txt", "")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"b.txt"})
		b.is("the server", b.at("b.txt"), "from the editor")
		b.is("the spool", len(b.spool.Files()), 0)
	})
}

// If the file has a name that stays on this computer, so does what is written into the old one.
func TestWriteAfterARenameOverALock(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		f := b.mustOpen(program(1), ".~lock.a#", toSave)
		b.writes(f, "slow", 0)
		b.saves(program(2), ".~lock.b#", "from the other")
		b.renames(program(2), ".~lock.b#", ".~lock.a#", "")
		b.writes(f, " and long", 4)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string(nil))
		rows := b.rows()
		if len(rows) != 2 || rows[0] != "kept .~lock.a#" || !strings.HasPrefix(rows[1], "kept .~lock (conflict ") {
			t.Errorf("the changes are %q", rows)
		}
	})
}

// A program that nobody can name goes by what the kernel has asked for, and can delete a file if it insists.
func TestWriteWithoutAProgram(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old").mtime = new(time.Now().Add(time.Hour)) // which is newer than no program at all
		b.saves(Program{}, "a.txt", "new")
		b.set(func() {
			b.server.files["a.txt"] = &coreFile{kind: wire.File, data: []byte("theirs"), mtime: new(time.Now())}
		})
		time.Sleep(time.Second)
		b.removes(Program{}, "a.txt", wire.CodeChanged)
		b.is("the server", b.at("a.txt"), "theirs")
		time.Sleep(time.Second)
		b.removes(Program{}, "a.txt", "")
		b.is("the server", b.at("a.txt"), "(nothing)")
	})
}

// Of so many pairs of program and file, the oldest go. A program of which one had to go can have read a file of which nobody knows.
func TestWritePairs(t *testing.T) {
	t.Parallel()
	p := newPairs()
	at := func(name string) wire.Location { return wire.Location{Connection: "c_1", Path: name} }
	reader, other := Program{PID: 1, Start: time.Now().Add(time.Second)}, Program{PID: 2, Start: time.Now().Add(time.Second)}
	p.sees(reader, at("first"), pair{base: changes.Base{Size: 1}})
	for i := range mostPairs - 1 {
		p.sees(other, at(decimal(int64(i))), pair{})
	}
	if p.of(reader, at("first")) == nil || p.canHaveLost(reader, at("0"), nil) || p.canHaveLost(other, at("0"), nil) {
		t.Error("something is gone too early")
	}
	p.sees(other, at("one more"), pair{}) // the pair of the reader was just used, so another one goes
	if p.of(reader, at("first")) == nil || !p.canHaveLost(other, at("0"), nil) || len(p.known) != mostPairs {
		t.Errorf("the wrong pair went, and %d are left", len(p.known))
	}
	if p.canHaveLost(other, at("never seen"), nil) || p.canHaveLost(reader, at("0"), nil) {
		t.Error("a program can have lost what it has never opened")
	}
	p.sees(other, at("0"), pair{})
	if p.canHaveLost(other, at("0"), nil) || !p.canHaveLost(other, at("1"), nil) {
		t.Error("whoever opens a file once more knows it again, and another one goes")
	}
	p.goes(other, at("1"), at("one"))
	p.sees(other, at("docs/1"), pair{})
	for i := range mostPairs {
		p.sees(other, at("more/"+decimal(int64(i))), pair{})
	}
	p.follows(at("docs"), at("letters"))
	if p.canHaveLost(other, at("1"), nil) || !p.canHaveLost(other, at("one"), nil) || p.canHaveLost(other, at("docs/1"), nil) || !p.canHaveLost(other, at("letters/1"), nil) {
		t.Error("what was forgotten has not gone along with a rename")
	}
	p.sees(reader, at("first"), pair{base: changes.Base{Size: 1}})
	p.follows(at("first"), at("second")) // a folder, so nothing of this name goes along
	p.goes(reader, at("first"), at("second"))
	if p.of(reader, at("first")) != nil || p.of(reader, at("second")) == nil {
		t.Error("the pair has not gone along with a rename")
	}
	p.sees(reader, at("docs/a"), pair{base: changes.Base{Size: 2}})
	p.sees(reader, at("letters/a"), pair{base: changes.Base{Size: 3}})
	p.follows(at("docs"), at("letters"))
	if is := p.of(reader, at("letters/a")); is == nil || is.base.Size != 2 || len(p.known) != p.recent.Len() {
		t.Errorf("after the rename of a folder: %+v, %d and %d", is, len(p.known), p.recent.Len())
	}
}

// The queue gives a change the name of a conflict while a program has the file open. The program knows nothing of that: what it saves under
// the old name later never replaces the version of somebody else.
func TestWriteAfterAConflict(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		editor, logger := program(1), program(2)
		b.is("read", b.readsAs(editor, "a.txt"), "old")
		b.put("a.txt", "theirs").mtime = new(time.Now().Add(-time.Minute))
		b.saves(editor, "a.txt", "mine")
		f := b.mustOpen(logger, "a.txt", toAppend)
		time.Sleep(changes.Settle)
		sent := b.send()
		if len(sent) != 1 || !strings.HasPrefix(sent[0], "a (conflict ") {
			t.Fatalf("sent %q", sent)
		}
		b.writes(f, "+", 0)
		b.closes(f)
		b.saves(logger, "a.txt", "all of it")
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "theirs")
		b.is("the conflict", b.at(sent[0]), "mine+")
	})
}

// What a program writes into an open file after it has renamed it is known under the new name.
func TestWriteAfterARename(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "tmp", "1")
		f := b.mustOpen(p, "tmp", toAppend)
		b.renames(p, "tmp", "a.txt", "")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.writes(f, "2", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.saves(p, "a.txt", "3")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.is("the trash", b.trash["a.txt"], "12")
	})
}

// Some servers have only the minute of a file in their lists. That is no reason to take a file for the one of somebody else.
func TestWriteWithTimesOfLists(t *testing.T) {
	for name, streams := range map[string]int{"the open has asked": 8, "no place was free": 1} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.room.Streams = streams
				exact := time.Now().Add(-50 * time.Hour).Truncate(time.Hour).Add(17*time.Minute + 23*time.Second)
				rough := func(path, text string) {
					f := b.put(path, text)
					f.mtime, f.rough = &exact, new(exact.Truncate(time.Minute))
				}
				rough("a.txt", "old")
				b.put("busy", strings.Repeat("0123456789", 200<<10))
				p := program(1)
				node := b.mustFind("a.txt")
				if streams == 1 { // somebody else has the only place
					b.speed = 200 << 10
					busy := b.mustOpen(program(2), "busy", toRead)
					defer busy.Close()
					go busy.ReadAt(t.Context(), make([]byte, 2000<<10), 0)
					time.Sleep(time.Millisecond)
				}
				opens := b.count("open a.txt")
				r, err := b.OpenFor(t.Context(), node, toRead, p)
				if err != nil {
					t.Fatal(err)
				}
				r.Close()
				if hasAsked := b.count("open a.txt") > opens; hasAsked != (streams > 1) {
					t.Fatalf("the open has asked: %v", hasAsked)
				}
				b.saves(p, "a.txt", "new")
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{"a.txt"})
				b.is("the server", b.at("a.txt"), "new")
				time.Sleep(20 * time.Second)
			})
		})
	}
}

// A folder that was silent, or whose call from before a rename ends without an answer after it, says nothing about a new folder of the old name.
func TestWriteSilenceFromBefore(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/old.txt", "old")
		docs := b.mustFind("docs")
		b.set(func() { b.delay = time.Minute })
		listed := make(chan error, 1)
		go func() {
			_, err := b.Writable.List(t.Context(), docs)
			listed <- err
		}()
		time.Sleep(time.Second)
		b.set(func() { b.delay = 0 })
		b.renames(program(1), "docs", "letters", "")
		if _, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "docs", 0o755, Program{}); err != nil {
			t.Fatal(err)
		}
		if err := <-listed; err == nil {
			t.Fatal("the list of the old folder has come")
		}
		if names, err := b.names("docs"); len(names) != 0 || err != nil {
			t.Errorf("the new folder has %q, %v", names, err)
		}
	})
}

// A list can come long after its program has got an error, and then it still counts. But not if the folder has got another name meanwhile: it
// says nothing about a new folder of the old name.
func TestWriteListFromBefore(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/old.txt", "old")
		docs := b.mustFind("docs")
		b.set(func() { b.delay = time.Minute })
		listed := make(chan error, 1)
		go func() {
			_, err := b.Writable.List(t.Context(), docs)
			listed <- err
		}()
		time.Sleep(time.Second)
		b.set(func() { b.delay = 0 })
		if err := <-listed; !isCode(err, wire.CodeRemoteTimeout) {
			t.Fatalf("the list: %v", err)
		}
		b.renames(program(1), "docs", "letters", "")
		if _, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "docs", 0o755, Program{}); err != nil {
			t.Fatal(err)
		}
		// The answer is from before the rename. This server makes it only when it sends it, so it gets the old file for a moment.
		time.Sleep(29 * time.Second)
		b.put("docs/old.txt", "old")
		time.Sleep(time.Second + time.Millisecond)
		b.set(func() { delete(b.server.files, "docs/old.txt") })
		if names, err := b.names("docs"); len(names) != 0 || err != nil {
			t.Errorf("the new folder has %q, %v", names, err)
		}
		if names, err := b.names("letters"); len(names) != 1 || err != nil {
			t.Errorf("the old folder has %q, %v", names, err)
		}
	})
}

// The disk behind a link at the server is missing, and nobody can say whether something is gone. A program that mirrors the folder has just seen
// it in the list, and would delete its copy after "no such file". What a program has deleted here is gone all the same.
func TestWriteWhileTheListIsNotComplete(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		for _, path := range []string{"docs/disk/a.txt", "docs/link.txt", "docs/tmp", "docs/old"} {
			b.put(path, "text")
		}
		docs := b.mustFind("docs")
		if names, err := b.names("docs"); len(names) != 4 || err != nil {
			t.Fatalf("the folder has %q, %v", names, err)
		}
		b.coreServer.goes("docs/disk", true)
		b.coreServer.goes("docs/link.txt", true)
		b.set(func() { b.lost["docs"] = "something else is missing too" })
		b.removes(p, "docs/tmp", "")
		b.renames(p, "docs/old", "docs/new", "")
		opens := func(path string) { // which asks the server for this one name, and that says that nothing is there
			t.Helper()
			_, err := b.OpenFor(t.Context(), Node{Path: path, Kind: wire.File}, toChange, p)
			b.fails("an open of "+path, err, wire.CodePathNotFound)
		}
		opens("docs/tmp")
		look := func(when string) {
			t.Helper()
			for name, want := range map[string]wire.Code{"disk": wire.CodeRemoteError, "link.txt": wire.CodeRemoteError, "tmp": wire.CodePathNotFound, "old": wire.CodePathNotFound} {
				_, err := b.Look(t.Context(), docs, name)
				b.fails(when+", "+name, err, want)
			}
		}
		time.Sleep(time.Minute)
		look("a minute later")
		opens("docs/link.txt")
		look("after an open")
		time.Sleep(time.Hour)
		look("after an hour")
		b.saves(p, "docs/tmp", "new")
		b.is("a new file with the name of one that was deleted", b.readsAs(p, "docs/tmp"), "new")
	})
}

// A program has deleted a file, and somebody else has put it back. Later it is missing in a list that is not complete, and nobody can say
// whether it is gone, as for every other file there.
func TestWriteWhileTheListMissesWhatCameBack(t *testing.T) {
	for _, after := range []time.Duration{time.Minute, time.Hour} {
		t.Run(after.String(), func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("docs/a.txt", "text")
				b.put("docs/other", "text")
				docs := b.mustFind("docs")
				has := func(when string, want ...string) {
					t.Helper()
					time.Sleep(time.Minute)
					names, err := b.names("docs")
					if slices.Sort(names); err != nil || !slices.Equal(names, want) {
						t.Errorf("%s, the folder has %q, %v", when, names, err)
					}
				}
				has("at first", "a.txt", "other")
				b.removes(program(1), "docs/a.txt", "")
				has("after the deletion", "other")
				b.put("docs/a.txt", "text")
				has("after it is back", "a.txt", "other")
				time.Sleep(after)
				b.coreServer.goes("docs/a.txt", false)
				b.set(func() { b.lost["docs"] = "a part of it is missing" })
				_, err := b.Look(t.Context(), docs, "a.txt")
				b.fails("a look", err, wire.CodeRemoteError)
			})
		})
	}
}

// Nobody can change a file of which nobody knows how large it is.
func TestWriteWithoutASize(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("page", "text").noSize = true
		b.is("read", b.readsAs(program(1), "page"), "text")
		for _, how := range []Access{toSave, toAppend} {
			n := b.mustFind("page")
			if _, err := b.OpenFor(t.Context(), n, how, program(1)); !isCode(err, wire.CodeCannotWrite) && !isCode(err, wire.CodeChanged) {
				t.Errorf("%+v: %v", how, err)
			}
		}
		b.is("the server", b.at("page"), "text")
	})
}

// In an encrypted folder, a file without a size is damaged. A program can replace it, or write all of it anew, and that is no conflict. But it
// cannot go on with what is in it.
func TestWriteOverADamagedFile(t *testing.T) {
	for name, save := range map[string]func(b *writeBench, by Program, text string){
		"writes in place": func(b *writeBench, by Program, text string) { b.saves(by, "a.txt", text) },
		"cuts it by its name": func(b *writeBench, by Program, text string) {
			f := b.mustOpen(by, "a.txt", Access{Write: true, Size: new(int64(0))})
			b.writes(f, text, 0)
			b.closes(f)
		},
		"saves as an editor": func(b *writeBench, by Program, text string) {
			b.saves(by, "a.tmp", text)
			b.renames(by, "a.tmp", "a.txt", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.set(func() { b.room.Longest = 143 })
				b.put("a.txt", "damaged").noSize = true
				for how, err := range map[string]error{"to append": errOf(b.opens(program(1), "a.txt", toAppend)), "to change": errOf(b.opens(program(1), "a.txt", toChange)),
					"to cut": errOf(b.opens(program(1), "a.txt", Access{Write: true, Size: new(int64(3))}))} {
					if !isCode(err, wire.CodeRemoteError) || !strings.Contains(err.Error(), "is damaged") {
						t.Errorf("an open %s: %v", how, err)
					}
				}
				b.is("changes", b.rows(), []string(nil))
				save(b, program(1), "one")
				b.is("read", b.readsAs(program(2), "a.txt"), "one")
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{"a.txt"})
				b.is("the trash", b.trash["a.txt"], "damaged")
				save(b, program(1), "two")
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{"a.txt"})
				b.is("the server", b.at("a.txt"), "two")
				// It is deleted before the server has got the new version, and nothing says that somebody else has changed it.
				b.put("a.txt", "damaged again").noSize = true
				time.Sleep(time.Minute)
				save(b, program(1), "three")
				b.removes(program(1), "a.txt", "")
				b.is("the trash", b.trash["a.txt"], "damaged again")
				b.is("the server", b.at("a.txt"), "(nothing)")
			})
		})
	}
}

func errOf(_ File, err error) error { return err }

// Whoever shows the changes to people hears of each step.
func TestWriteTellsOfItsSteps(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		var mu sync.Mutex
		var heard []int64
		b.common.writes.hears(func(numbers ...int64) {
			mu.Lock()
			defer mu.Unlock()
			heard = append(heard, numbers...)
		})
		steps := func() int {
			mu.Lock()
			defer mu.Unlock()
			n := len(heard)
			heard = nil
			return n
		}
		f := b.mustOpen(program(1), "a.txt", toSave)
		if steps() == 0 {
			t.Error("nobody has heard of a new file")
		}
		b.writes(f, "a", 0)
		b.closes(f)
		if steps() == 0 {
			t.Error("nobody has heard of the end")
		}
		time.Sleep(changes.Settle)
		b.send()
		if steps() == 0 {
			t.Error("nobody has heard that it was sent")
		}
	})
}

// The queue can tell of a rename when the program has long gone on. That does not hide what has the old name by then.
func TestWriteLateNews(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a.txt", "a")
		p := program(1)
		var late []changes.News
		b.writeSteps.set(func() { b.writeSteps.told = func(news changes.News) { late = append(late, news) } })
		b.renames(p, "docs", "letters", "")
		time.Sleep(time.Millisecond)
		if _, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "docs", 0o755, Program{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
		for _, news := range late {
			b.common.writes.told(news)
		}
		b.mustFind("docs")
		b.mustFind("letters/a.txt")
		// But what the queue alone knows counts, such as a deletion for which no program has waited long enough.
		time.Sleep(time.Second)
		b.set(func() { delete(b.server.files, "docs") })
		b.common.writes.told(changes.News{Gone: []wire.Location{{Connection: "c_1", Path: "docs"}}, When: time.Now()})
		if _, err := b.find("docs"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("a folder that is gone: %v", err)
		}
	})
}

// The queue tells of a sending when a program has long renamed or deleted the file. The old name does not come back into the list.
func TestWriteLateArrival(t *testing.T) {
	for next, want := range map[string]string{"a rename": "name", "a deletion": "", "a new file": "tmp"} {
		t.Run(next, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				p := program(1)
				b.saves(p, "tmp", "text")
				time.Sleep(changes.Settle)
				tells := b.sendsUntold("tmp")
				if next == "a rename" {
					b.renames(p, "tmp", "name", "")
				} else {
					b.removes(p, "tmp", "")
				}
				time.Sleep(time.Millisecond)
				if next == "a new file" {
					b.saves(p, "tmp", "longer text")
				}
				tells()
				all, err := b.Writable.List(t.Context(), b.Writable.Root())
				if err != nil {
					t.Fatal(err)
				}
				var names []string
				for _, n := range all {
					names = append(names, n.Name)
				}
				if got := strings.Join(names, " "); got != want {
					t.Errorf("the folder has %q, want %q", got, want)
				}
				if want == "tmp" {
					b.is("the file", b.readsAs(p, "tmp"), "longer text")
				}
			})
		})
	}
}

// While a program that has closed the file still has it, another one can write as fast as the disk: only its first write goes into the
// database.
func TestWriteManyTimes(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		one, two := b.mustOpen(program(1), "a.txt", toAppend), b.mustOpen(program(2), "a.txt", toAppend)
		b.writes(two, "2", 0)
		b.writes(one, "1", 0)
		if err := one.Flush(); err != nil {
			t.Fatal(err)
		}
		var steps atomic.Int64
		b.common.writes.hears(func(...int64) { steps.Add(1) })
		for range 100 {
			b.writes(two, "2", 0)
		}
		if n := steps.Load(); n != 1 {
			t.Errorf("100 writes are %d steps in the database", n)
		}
		b.closes(two)
		b.closes(one)
	})
}

// What a program has saved is known to the queue by more than its number, when the server has it.
func TestWriteBaseOfOurs(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "a.txt", "one")
		time.Sleep(changes.Settle)
		b.send()
		b.put("a.txt", "theirs")
		b.saves(p, "a.txt", "two!!")
		err := b.db.Read(t.Context(), func(tx *sql.Tx) error {
			c, _, err := changes.At(tx, wire.Location{Connection: "c_1", Path: "a.txt"})
			if c.Base == nil || c.Base.Version == 0 || c.Base.Size != 3 || c.Base.MTime == nil {
				t.Errorf("the base is %+v", c.Base)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

// A program wants to empty a file or to add something, and the disk refuses the new version. Whoever writes next goes on with the content
// that is there, and not with nothing.
func TestWriteAfterAFileCouldNotBeMade(t *testing.T) {
	for _, how := range []Access{toSave, toAppend} {
		for _, isTableBroken := range []bool{false, true} {
			t.Run(fmt.Sprintf("empty=%v database=%v", how.Empty, isTableBroken), func(t *testing.T) {
				writeTest(t, func(t *testing.T, b *writeBench) {
					b.saves(program(5), "a.txt", "old")
					office := b.mustOpen(program(1), "a.txt", toChange) // keeps the file open
					other := b.mustOpen(program(4), "a.txt", toChange)
					time.Sleep(changes.Settle)
					b.send() // so nobody may write into this file any more
					b.spool.Set(func(s *testspool.Spool) {
						s.Fail = func(call string, _ int64) error {
							if isTableBroken && call != "write" && call != "sync" { // from here on, nothing can be taken back either
								_ = b.db.Write(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec(noRoom); return err })
							}
							return cmp.Or(failOn(call, "make"), failOn(call, "copy"))
						}
					})
					f, err := b.opens(program(2), "a.txt", how)
					if err == nil {
						if _, _, err = f.Write(t.Context(), []byte("x"), 0); f.Flush() == nil {
							t.Error("the close has worked")
						}
						f.Close()
					}
					if err == nil {
						t.Error("a write without a disk has worked")
					}
					b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
					b.breaksTable(false)
					b.is("the open file", b.readsAs(program(3), "a.txt"), "old")
					if _, _, err := other.Write(t.Context(), []byte("O"), 0); err != nil {
						t.Error(err)
					}
					b.closes(other)
					got, err := b.all(office)
					if b.is("the open file", got, "Old"); err != nil {
						t.Error(err)
					}
					office.Close()
					time.Sleep(changes.Settle)
					b.send()
					b.is("the server", b.at("a.txt"), "Old")
				})
			})
		}
	}
}

// The disk is so full that neither the file of a new change can be made, nor can that be written down. Nothing stays at the place later, or no
// program could use the name any more.
func TestWriteBegunAndNoMore(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.spool.Set(func(s *testspool.Spool) {
			s.Fail = func(call string, _ int64) error {
				_ = b.db.Write(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec(noRoom); return err })
				return failOn(call, "make")
			}
		})
		if _, err := b.opens(program(1), "a.txt", toSave); err == nil {
			t.Error("a new file without a disk")
		}
		time.Sleep(3 * time.Second)
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		b.breaksTable(false)
		time.Sleep(3 * time.Second)
		b.is("changes", len(b.rows()), 0)
		b.saves(program(1), "a.txt", "one")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
	})
}

// A fetch that has failed is no reason for the next program to fail.
func TestWriteFetchOnceMore(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		n := b.mustFind("a.txt")
		b.spool.Set(func(s *testspool.Spool) { s.Fail = func(call string, _ int64) error { return failOn(call, "write") } })
		if _, err := b.OpenFor(t.Context(), n, toChange, program(1)); err == nil {
			t.Fatal("a fetch without a disk has worked")
		}
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		f, err := b.OpenFor(t.Context(), n, toChange, program(2)) // at once
		if err != nil {
			t.Fatal(err)
		}
		b.writes(f, "O", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "Old")
		b.is("the spool", len(b.spool.Files()), 0)
	})
}

// The queue tells only of the change when it deletes one that the server has never seen. The open file has lost its name all the same, and what
// the server has at this place is there.
func TestWriteRemoveOfAChangeOnly(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		f := b.mustOpen(p, "tmp", toSave)
		b.writes(f, "one", 0)
		b.removes(p, "tmp", "")
		b.writes(f, "two", 3)
		b.closes(f)
		b.is("changes", len(b.rows()), 0)
		b.is("the spool", len(b.spool.Files()), 0)

		b.saves(p, ".~lock.a#", "me")
		b.put(".~lock.a#", "somebody else")
		time.Sleep(time.Minute)
		b.is("the lock file", b.readsAs(p, ".~lock.a#"), "me")
		b.removes(p, ".~lock.a#", "")
		b.is("the lock file", b.readsAs(p, ".~lock.a#"), "somebody else")
	})
}

// What was deleted before it was sent can be put back for seven days.
func TestWriteDeletedForSevenDays(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "a.txt", "one")
		time.Sleep(changes.Settle)
		b.removes(p, "a.txt", "")
		time.Sleep(deletedFor - time.Hour)
		b.is("changes", b.rows(), []string{"deleted a.txt"})
		time.Sleep(3 * time.Hour)
		b.is("changes", len(b.rows()), 0)
		b.is("the spool", len(b.spool.Files()), 0)
	})
}

// A folder keeps its number through every rename, and no other one ever gets it.
func TestWriteNumbersOfFolders(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		make := func(name string) string {
			t.Helper()
			dir, own := split(name)
			n, err := b.Writable.MakeFolder(t.Context(), Node{Path: dir, Kind: wire.Folder}, own, 0o755, Program{})
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Second) // so the list of the server counts
			if now := b.mustFind(name); now.File != n.File {
				t.Errorf("%s has two numbers: %q and %q", name, n.File, now.File)
			}
			return n.File
		}
		first := make("a")
		b.renames(p, "a", "b", "")
		second := make("a")
		if strange := make("a\x011"); strange == second || strange == first {
			t.Errorf("a folder with a strange name has the number of another one: %q", strange)
		}
		b.renames(p, "a", "c", "")
		third := make("a")
		for path, want := range map[string]string{"b": first, "c": second, "a": third} {
			b.is(path, b.mustFind(path).File, want)
		}
		b.renames(p, "b", "d", "")
		b.is("the first one", b.mustFind("d").File, first)
		if err := b.Writable.RemoveFolder(t.Context(), b.Writable.Root(), "d", Program{}); err != nil {
			t.Fatal(err)
		}
		b.is("the second one", b.mustFind("c").File, second)
		b.is("the third one", b.mustFind("a").File, third)
		if fourth := make("d"); fourth == first || first == second || second == third || first == third {
			t.Errorf("the numbers are %q, %q, %q and %q", first, second, third, fourth)
		}
		b.renames(p, "c", "b", "")
		b.is("the second one", b.mustFind("b").File, second)
		// It is the same for one that has never had another name, and what was in it goes along.
		make("a/in it")
		for _, name := range []string{"a/in it", "a"} {
			dir, own := split(name)
			if err := b.Writable.RemoveFolder(t.Context(), Node{Path: dir, Kind: wire.Folder}, own, Program{}); err != nil {
				t.Fatal(err)
			}
		}
		b.is("places that somebody has to know", len(b.common.writes.touches), 4)
		if fifth := make("a"); fifth == third {
			t.Errorf("a new folder has the number of the one that was removed: %q", fifth)
		}
		// So does a second one at the same place, when the folder above it gets another name.
		make("a/in it")
		if err := b.Writable.RemoveFolder(t.Context(), Node{Path: "a", Kind: wire.Folder}, "in it", Program{}); err != nil {
			t.Fatal(err)
		}
		again := make("a/in it")
		b.renames(p, "a", "e", "")
		b.is("the second one in it", b.mustFind("e/in it").File, again)
	})
}

// Whoever reads a file goes on when it gets another name, and never with the bytes of another file.
func TestWriteReadOnAfterARename(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		film := strings.Repeat("0123456789", 100<<10)
		b.put("docs/film", film)
		player, p := program(1), program(2)
		f := b.mustOpen(player, "docs/film", toRead)
		defer f.Close()
		first := make([]byte, 1000)
		if _, err := f.ReadAt(t.Context(), first, 0); err != nil {
			t.Fatal(err)
		}
		b.renames(p, "docs/film", "docs/old", "")
		b.renames(p, "docs", "letters", "")
		time.Sleep(10 * time.Minute) // the stream has long given its connection back
		got, err := b.all(f)
		if err != nil || got != film {
			t.Errorf("%d bytes: %v", len(got), err)
		}
		b.renames(p, "letters/old", "letters/older", "")
		b.put("letters/older", strings.Repeat("9876543210", 100<<10)).mtime = new(time.Now())
		time.Sleep(10 * time.Minute)
		if _, err := b.all(f); !isCode(err, wire.CodeChanged) && !isCode(err, wire.CodePathNotFound) {
			t.Errorf("another file at the new place: %v", err)
		}
	})
}

// If the server goes silent while a reader follows a rename, the program can try the new name again on the same open file.
func TestWriteReadAfterARenameTimesOut(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("b", "text")
		f := b.mustOpen(program(1), "b", toRead)
		defer f.Close()
		if got, err := b.all(f); err != nil || got != "text" {
			t.Fatalf("before the rename: %q, %v", got, err)
		}
		b.renames(program(2), "b", "c", "")
		time.Sleep(10 * time.Minute) // the old stream is gone
		b.freeze("c")
		if got, err := b.all(f); got != "" || !isCode(err, wire.CodeRemoteTimeout) {
			t.Errorf("while the server is silent at the new name: %q, %v", got, err)
		}
		b.thaw("c")
		time.Sleep(10 * time.Minute)
		if got, err := b.all(f); err != nil || got != "text" {
			t.Errorf("after the server comes back: %q, %v", got, err)
		}
	})
}

// While a program opens a file at the server, another one writes to it. Both have the same content from then on.
func TestWriteWhileAnotherProgramOpens(t *testing.T) {
	for name, how := range map[string]Access{"empties it": toSave, "changes it": toChange} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("a.txt", "old")
				n := b.mustFind("a.txt")
				b.set(func() { b.delay = 10 * time.Second })
				opened := make(chan File)
				go func() {
					f, err := b.Writable.OpenFor(b.Context(), n, toRead, program(1))
					if err != nil {
						t.Error(err)
					}
					opened <- f
				}()
				time.Sleep(time.Second)
				b.set(func() { b.delay = 0 })
				w := b.mustOpen(program(2), "a.txt", how)
				b.writes(w, "new text", 0)
				r := <-opened
				if got, err := b.all(r); got != "new text" || r.Node().Size != 8 || err != nil {
					t.Errorf("the other program has %q with %d bytes: %v", got, r.Node().Size, err)
				}
				b.closes(r)
				b.closes(w)
			})
		})
	}
}

// What a program writes into a mapping comes through any open file. So whoever wants a file on the disk gets what others have written too.
func TestWriteSyncOfWhatOthersHaveWritten(t *testing.T) {
	for name, how := range map[string]Access{"a program that can write": toChange, "one that only reads": toRead} {
		for _, isFull := range []bool{false, true} {
			t.Run(fmt.Sprint(name, ", without room: ", isFull), func(t *testing.T) {
				writeTest(t, func(t *testing.T, b *writeBench) {
					b.saves(program(1), "a.txt", "old text")
					one, two := b.mustOpen(program(1), "a.txt", how), b.mustOpen(program(2), "a.txt", toChange)
					b.writes(two, "NEW", 0)
					if isFull {
						b.spool.Set(func(s *testspool.Spool) { s.Fail = func(call string, _ int64) error { return failOn(call, "sync") } })
					}
					if err := one.Sync(); (err != nil) != isFull {
						t.Errorf("the sync says %v", err)
					}
					b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
					b.spool.Crash(true) // which closes all files
					if all := slices.Collect(maps.Values(b.spool.Files())); !isFull && !slices.Contains(all, "NEW text") {
						t.Errorf("after a failure of the power, there is %q", all)
					}
				})
			})
		}
	}
}

// A program can make a file and open it only to read, as those do that lock it.
func TestWriteCreateToRead(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		f, err := b.Create(t.Context(), b.Root(), "lock", Access{IsNew: true}, program(1))
		if err != nil {
			t.Fatal(err)
		}
		b.saves(program(2), "lock", "text")
		if got, err := b.all(f); got != "text" || err != nil {
			t.Errorf("the open file has %q, %v", got, err)
		}
		time.Sleep(changes.Settle)
		b.is("sent while it is open", b.send(), []string{"lock"})
		b.closes(f)
		b.is("changes", len(b.rows()), 0)
	})
}

// A program that sets the time of its open file waits for others that write to it, but not for longer than it lives.
func TestWriteTimeOfABusyFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		f := b.mustOpen(program(1), "a.txt", toSave)
		b.writes(f, "text", 0)
		e := f.(*handle).edit
		e.turn <- struct{}{}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := f.SetTime(ctx, time.Now()); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a program that was ended gets %v", err)
		}
		e.free()
		b.closes(f)
	})
}

// A program that has only made a file and keeps it open holds nothing back that others save there.
func TestWriteBesideItsCreator(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		creator := b.mustOpen(program(1), "a.txt", toChange) // there is none yet
		p := program(2)
		b.saves(p, "a.txt", "good")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.is("the server", b.at("a.txt"), "good")
		// And what is saved later cannot take it away.
		b.saves(p, "a.txt", "better")
		f := b.mustOpen(p, "a.txt", toSave)
		b.writes(f, "ha", 0)
		b.spool.Set(func(s *testspool.Spool) { s.Fail = func(call string, _ int64) error { return failOn(call, "sync") } })
		if f.Flush() == nil {
			t.Error("a close without a disk has worked")
		}
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		f.Close()
		b.closes(creator)
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "better")
	})
}
