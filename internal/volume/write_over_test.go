package volume

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about a rename over a file if the server has both, see over.go.

// A program writes a new file, needs longer for that than the queue waits, and gives it the name of the old one. As on a disk, the new content has the
// name then, the file keeps its number, and whoever has one of the two open goes on with it.
func TestWriteRenameOver(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		long := strings.Repeat("old ", 200<<10)
		b.put("d/index", long)
		p := program(1)
		old := b.mustOpen(program(2), "d/index", toRead)
		defer old.Close()
		start := make([]byte, 4)
		if _, err := old.ReadAt(t.Context(), start, 0); err != nil {
			t.Fatal(err)
		}
		b.saves(p, "d/index.lock", "the new index")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"d/index.lock"})
		was := b.mustFind("d/index.lock")
		new := b.mustOpen(program(3), "d/index.lock", toRead)
		defer new.Close()
		b.renames(p, "d/index.lock", "d/index", "")
		b.is("the server", b.at("d/index"), "the new index")
		b.is("the old name", b.at("d/index.lock"), "(nothing)")
		b.is("the trash", b.trash["d/index"], long)
		b.is("read", b.readsAs(p, "d/index"), "the new index")
		b.is("read by another one", b.readsAs(program(2), "d/index"), "the new index")
		b.is("names", b.listed("d"), []string{"index"})
		if now := b.mustFind("d/index"); now.File != was.File || now.Version != was.Version {
			t.Errorf("it was %+v and is %+v", was, now)
		}
		if got, err := b.all(old); got != long || err != nil {
			t.Errorf("who has the old one open reads %d bytes, %v", len(got), err)
		}
		if got, err := b.all(new); got != "the new index" || err != nil {
			t.Errorf("who has the new one open reads %q, %v", got, err)
		}
		// All of them have seen it, so nobody gets a conflict.
		b.saves(p, "d/index", "one more")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"d/index"})
		b.is("changes", len(b.rows()), 0)
	})
}

// Between its two renames, the server has nothing at the name. No program finds that: neither who looks for the name nor who reads the list, and who opens
// the file waits and gets the new one.
func TestWriteRenameOverInBetween(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("d/a", "old")
		b.put("d/new", "the new one")
		other := b.volume("d") // with lists of its own
		was := b.mustFind("d/a")
		opened := make(chan string, 2)
		b.halfway = func() {
			b.is("the server", b.at("d/a"), "(nothing)")
			for i, w := range []Writable{b.Writable, other} {
				folder := w.Root()
				if i == 0 {
					folder = b.folder("d")
				}
				if n, err := w.Look(t.Context(), folder, "a"); err != nil || n.Version != was.Version || n.File != was.File {
					t.Errorf("a look finds %+v, %v", n, err)
				}
				time.Sleep(time.Minute) // the lists are old now
				all, err := w.List(t.Context(), folder)
				if got := namesOf(all); !slices.Equal(got, []string{"a", "new"}) || err != nil {
					t.Errorf("a list has %q, %v", got, err)
				}
			}
			for i, w := range []Writable{b.Writable, other} {
				path := []string{"d/a", "a"}[i]
				go func() {
					f, err := b.opensIn(w, program(4), path, toRead)
					if err != nil {
						opened <- err.Error()
						return
					}
					defer f.Close()
					got, _ := b.all(f)
					opened <- got
				}()
				time.Sleep(time.Second)
			}
		}
		b.renames(program(1), "d/new", "d/a", "")
		for range 2 {
			b.is("who has opened it in between", <-opened, "the new one")
		}
		b.is("names", b.listed("d"), []string{"a"})
	})
}

func namesOf(all []Named) (names []string) {
	for _, n := range all {
		names = append(names, n.Name)
	}
	slices.Sort(names)
	return names
}

// Files from an archive have one size and one time. Whoever has one of them open goes on with that one and gets nothing of another one that has had its name
// before it, or has it now, or that a program has renamed since.
func TestWriteRenameOverWithOneTimeForAll(t *testing.T) {
	for name, test := range map[string]struct {
		opens string
		steps func(b *writeBench)
		want  string // "" is an error
	}{
		"it has replaced another one": {"b", func(b *writeBench) {
			b.renames(program(1), "b", "a", "")
			time.Sleep(time.Minute)
			b.renames(program(1), "c", "a", "")
		}, "in b"},
		"what has replaced it goes on to replace another one": {"a", func(b *writeBench) {
			b.saves(program(1), "new", "in n")
			b.renames(program(1), "new", "a", "")
			time.Sleep(changes.Settle)
			b.send()
			b.renames(program(1), "a", "b", "")
		}, "in a"},
		"it was deleted, and what came to its place was replaced": {"a", func(b *writeBench) {
			b.removes(program(1), "a", "")
			b.renames(program(1), "b", "a", "")
			time.Sleep(time.Minute)
			b.renames(program(1), "c", "a", "")
		}, ""},
		"it got another time, and then its name": {"a", func(b *writeBench) {
			b.times(program(1), "a", timeOf)
			b.renames(program(1), "b", "a", "")
		}, "in a"},
		"it got another time, and then somebody else has put one there": {"a", func(b *writeBench) {
			b.times(program(1), "a", timeOf)
			b.putsOld(map[string]string{"a": "in x"})
			time.Sleep(time.Hour)
			b.times(program(1), "a", timeOf)
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.keepsAll = true
				b.putsOld(map[string]string{"a": "in a", "b": "in b", "c": "in c"})
				b.names("")
				f := b.mustOpen(program(2), test.opens, toRead)
				defer f.Close()
				time.Sleep(time.Minute)
				test.steps(b)
				time.Sleep(time.Minute)
				if got, err := b.all(f); got != test.want || (err != nil) != (test.want == "") {
					t.Errorf("whoever has it open reads %q, %v", got, err)
				}
			})
		})
	}
}

// If somebody else has changed one of the two since the program has seen it, nothing is replaced, and the error is that of a deletion.
func TestWriteRenameOverWhatSomebodyElseHasChanged(t *testing.T) {
	for _, path := range []string{"a", "new"} {
		for _, isSeen := range []bool{true, false} {
			t.Run(path+map[bool]string{true: ", seen", false: ", not seen"}[isSeen], func(t *testing.T) {
				writeTest(t, func(t *testing.T, b *writeBench) {
					b.put("a", "old")
					b.put("new", "the new one")
					p, want := program(1), wire.Code("")
					b.names("")
					if isSeen {
						b.is("read", b.readsAs(p, path), map[string]string{"a": "old", "new": "the new one"}[path])
						want = wire.CodeChanged
					}
					b.put(path, "of somebody else").mtime = new(time.Now().Add(-time.Minute))
					b.renames(p, "new", "a", want)
					if isSeen {
						b.is("the server", b.at(path), "of somebody else")
						b.is("names", b.listed(""), []string{"a", "new"})
						b.is("the trash", len(b.trash), 0)
						return
					}
					b.is("the old name", b.at("new"), "(nothing)") // it means what is there
					if path == "a" {
						b.is("the trash", b.trash["a"], "of somebody else")
					} else {
						b.is("the server", b.at("a"), "of somebody else")
					}
				})
			})
		}
	}
}

// Both can have a change that was not sent yet. That of the old file goes with it, and that of the new one goes along.
func TestWriteRenameOverWithChanges(t *testing.T) {
	for name, test := range map[string]struct {
		old, new bool // which of the two a program has just changed
		isNew    bool // the server has never had the old one
	}{"the old one": {old: true}, "the new one": {new: true}, "both": {old: true, new: true}, "an old one that is new": {old: true, isNew: true}} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				if !test.isNew {
					b.put("a", "old")
				}
				b.put("new", "the new one")
				p, want := program(1), "the new one"
				if test.old {
					b.readsIfThere(p, "a")
					b.saves(program(1), "a", "changed")
				}
				if test.new {
					b.is("read", b.readsAs(p, "new"), want)
					want = "the new one, changed"
					b.saves(p, "new", want)
				}
				b.renames(p, "new", "a", "")
				b.is("read", b.readsAs(program(2), "a"), want)
				b.is("the server at the old name", b.at("new"), "(nothing)")
				time.Sleep(changes.Settle)
				b.send()
				b.is("the server", b.at("a"), want)
				b.is("names", b.listed(""), []string{"a"})
				if !test.isNew && !test.new {
					b.is("the trash", b.trash["a"], "old")
				}
				for _, row := range b.rows() {
					if !strings.HasPrefix(row, "deleted ") {
						t.Errorf("left: %s", row)
					}
				}
			})
		})
	}
}

func (b *writeBench) listed(path string) []string {
	b.coreBench.Helper()
	all, err := b.names(path)
	if err != nil {
		b.Errorf("the list of %q: %v", path, err)
	}
	return all
}

func (b *writeBench) readsIfThere(by Program, path string) {
	if b.at(path) != "(nothing)" {
		b.readsAs(by, path)
	}
}

// The queue is just sending a new version of the old file. It gets its name first, and then that is what the rename replaces.
func TestWriteRenameOverWhatIsJustSent(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a", "old")
		b.put("new", "the new one")
		p := program(1)
		b.is("read", b.readsAs(p, "a"), "old")
		b.saves(p, "a", "changed")
		time.Sleep(changes.Settle)
		b.stops = func(context.Context) error {
			time.Sleep(time.Second)
			b.send()
			time.Sleep(time.Second)
			return nil
		}
		b.renames(p, "new", "a", "")
		b.is("the server", b.at("a"), "the new one")
		b.is("the trash", b.trash["a"], "changed")
		b.is("changes", len(b.rows()), 0)
	})
}

// After a no, both files are there, and a program that has the old one open can go on writing it.
func TestWriteRenameOverIsRefused(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a", "old")
		b.put("new", "the new one")
		f := b.mustOpen(program(2), "a", toChange)
		b.writeSteps.set(func() { b.shut = wire.Errorf(wire.CodeRemoteDenied, "no") })
		b.renames(program(1), "new", "a", wire.CodeRemoteDenied)
		b.writeSteps.set(func() { b.shut = nil })
		b.is("names", b.listed(""), []string{"a", "new"})
		b.is("the new one", b.readsAs(program(1), "new"), "the new one")
		b.writes(f, "OLD", 0)
		b.closes(f)
		b.is("the old one", b.readsAs(program(1), "a"), "OLD")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a"})
	})
}

// RENAME_NOREPLACE and folders stay as they are.
func TestWriteRenameOverIsNotForAll(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a", "old")
		b.put("new", "the new one")
		b.put("d/x", "x")
		root := b.folder("")
		b.fails("without replacing", b.Writable.Rename(t.Context(), root, "new", root, "a", true, program(1)), wire.CodeExists)
		b.renames(program(1), "a", "d", wire.CodeExists)
		b.renames(program(1), "d", "a", wire.CodeExists)
		b.is("names", b.listed(""), []string{"a", "d", "new"})
	})
}

// The system reads several parts of a file at the same time. All of them go on with the old file after another one has got its name.
func TestWriteRenameOverWhileManyRead(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a", "old")
		b.put("b", "the new one")
		f := b.mustOpen(program(2), "a", toRead)
		defer f.Close()
		b.renames(program(1), "b", "a", "")
		time.Sleep(10 * time.Minute) // its stream has long given the connection back
		b.set(func() { b.delay = time.Second })
		read := make(chan string, 4)
		for range cap(read) {
			go func() {
				text, err := b.all(f)
				read <- text + answerOf(err)
			}()
		}
		for range cap(read) {
			b.is("read", <-read, "oldyes")
		}
	})
}
