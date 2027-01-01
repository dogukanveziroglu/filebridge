package volume

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A front that hears of no close says when nobody has read for a while. Then the name is free as soon as all was sent, and whoever reads on after all gets the rest
// of the same version, although somebody else has saved as many bytes in the same second.
func TestReaderThatRests(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		one, other := b.mustOpen(program(1), "a.txt", toRead), File(nil) // the first one is from before the save
		b.saves(program(2), "a.txt", "ours")
		other = b.mustOpen(program(3), "a.txt", toRead)
		rests := func(f File) { f.Rests(); synctest.Wait() }
		reads := func(what string, f File, want string) {
			t.Helper()
			got, err := b.all(f)
			if b.is(what, got, want); err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
		rests(one)
		rests(other)
		b.is("nothing was sent yet", b.rows(), []string{"settling a.txt"})
		reads("the first one reads on", one, "ours")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		synctest.Wait()
		b.is("one of them still reads", b.rows(), []string{"open a.txt"})
		node := b.mustFind("a.txt")
		rests(one)
		b.is("both rest", b.rows(), []string(nil))
		if now := b.mustFind("a.txt"); now.File != node.File || now.Version != node.Version {
			t.Errorf("it is %+v, and was %+v", now, node)
		}
		at := b.server.files["a.txt"].mtime
		b.put("a.txt", "them").mtime = at
		reads("the first one, much later", one, "ours")
		reads("the other one, much later", other, "ours")
		b.is("and then", b.rows(), []string(nil))
		if n := len(b.spool.Files()); n != 1 {
			t.Errorf("%d files of the spool", n)
		}
		one.Close()
		reads("the first one has gone", other, "ours")
		rests(other)
		other.Close()
		if n := len(b.spool.Files()); n != 0 {
			t.Errorf("%d files of the spool are left", n)
		}
	})
}

// What a reader keeps that rests has nothing to do with what programs save at the name after that, or do with it.
func TestChangesBesideAReaderThatRests(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		sends := func(want ...string) {
			t.Helper()
			time.Sleep(changes.Settle)
			b.is("sent", b.send(), want)
			synctest.Wait()
		}
		rested := func(text string) File {
			t.Helper()
			b.saves(program(1), "a.txt", text)
			f := b.mustOpen(program(2), "a.txt", toRead)
			sends("a.txt")
			f.Rests()
			synctest.Wait()
			b.is("after "+text, b.rows(), []string(nil))
			return f
		}
		is := func(what string, f File, want string) {
			t.Helper()
			if got, err := b.all(f); got != want || err != nil {
				t.Errorf("%s: the reader has %q, %v; want %q", what, got, err, want)
			}
		}
		first := rested("first")
		f := b.mustOpen(program(3), "a.txt", toChange)
		b.writes(f, "F", 0)
		is("while it is written again", first, "first")
		b.is("whoever opens it then", b.readsAs(program(4), "a.txt"), "First")
		b.closes(f)
		sends("a.txt")
		b.is("the server", b.at("a.txt"), "First")
		is("after that was sent", first, "first")
		b.is("the changes", b.rows(), []string(nil))

		second := rested("second")
		b.renames(program(3), "a.txt", "b.txt", "")
		b.saves(program(3), "a.txt", "another")
		is("after a rename", second, "second")
		b.is("the new name", b.readsAs(program(4), "b.txt"), "second")
		sends("a.txt")

		third := rested("third")
		b.removes(program(3), "a.txt", "")
		is("after a deletion", third, "third")
		b.is("the changes", b.rows(), []string(nil))
		for _, f := range []File{first, second, third} {
			f.Close()
		}
		if all := b.spool.Files(); len(all) != 0 {
			t.Errorf("%v are left in the spool", all)
		}
	})
}

// After a program that has only looked at the file with the right to write, nothing is left that could hold the name.
func TestReaderThatRestsBesideAWriter(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		reader := b.mustOpen(program(1), "a.txt", toRead)
		defer reader.Close()
		writer := b.mustOpen(program(2), "a.txt", toChange)
		reader.Rests()
		writer.Rests() // which says nothing: the program can write at any time
		synctest.Wait()
		b.is("with the writer", b.rows(), []string{"open a.txt"})
		b.closes(writer)
		b.is("without it", b.rows(), []string(nil))
	})
}

// If the engine crashes while a reader rests, nothing of what it has read is left for people.
func TestCrashWithAReaderThatRests(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.saves(program(1), "a.txt", "ours")
		f := b.mustOpen(program(2), "a.txt", toRead)
		defer f.Close()
		time.Sleep(changes.Settle)
		b.send()
		f.Rests()
		synctest.Wait()
		b.is("the changes", b.rows(), []string(nil))
		next := b.nextEngine()
		b.is("the next engine", next.rows(), []string(nil))
		b.is("the file", next.readsAs(program(3), "a.txt"), "ours")
	})
}

// The content that a reader keeps is at the server too. So it goes when programs need the room, and they hear that this is there. Whoever reads on after that gets an
// error, and never the rest of another version.
func TestRoomBesideAReaderThatRests(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		readers := map[string]File{}
		for _, name := range []string{"a", "b", "c"} { // c is not at the server yet
			b.saves(program(1), name, strings.Repeat(name, 10))
			readers[name] = b.mustOpen(program(2), name, toRead)
			defer readers[name].Close()
			if name != "c" {
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{name})
			}
			readers[name].Rests()
			synctest.Wait()
		}
		b.spool.Set(func(s *testspool.Spool) { s.Most = 32 })
		if room := b.Room(); room != 22 {
			t.Errorf("there is room for %d bytes", room)
		}
		f := b.mustOpen(program(3), "new", toSave)
		b.writes(f, "0123456789", 0)
		if _, err := readers["a"].ReadAt(t.Context(), make([]byte, 5), 5); !isCode(err, wire.CodeChanged) {
			t.Errorf("the one that has rested longest: %v", err)
		}
		for _, name := range []string{"b", "c"} {
			if got, err := b.all(readers[name]); got != strings.Repeat(name, 10) || err != nil {
				t.Errorf("%s: %q, %v", name, got, err)
			}
		}
		if _, _, err := f.Write(t.Context(), []byte("more"), 10); !errors.Is(err, ErrFull) { // both have just been read
			t.Errorf("without room: %v", err)
		}
		f.Close()
		b.is("what was sent", b.readsAs(program(2), "a"), "aaaaaaaaaa")
	})
}
