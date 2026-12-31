package volume

import (
	"cmp"
	"database/sql"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// packed is the time of files from an archive. Together with their size, it says nothing about which one is which.
var packed = time.Date(1999, 1, 2, 3, 4, 5, 0, time.UTC)

// putsOld lets the server have files with that time.
func (b *writeBench) putsOld(files map[string]string) {
	for path, text := range files {
		b.put(path, text).mtime = &packed
	}
	time.Sleep(time.Minute)
}

func (b *writeBench) number(path string) string {
	b.coreBench.Helper()
	return b.mustFind(path).File
}

// nextEngine is the same volume over the same tables, after a new start.
func (b *writeBench) nextEngine() *writeBench {
	b.coreBench.Helper()
	b.common.Close()
	next := &writeBench{coreBench: &coreBench{T: b.T, coreServer: b.coreServer, gates: &coreGates{}}, writeSteps: b.writeSteps, started: time.Now()}
	next.common = NewCommon(next.coreServer, next.gates)
	next.Writable = next.volume("")
	next.coreBench.View = next.Writable
	b.Cleanup(next.common.Close)
	return next
}

// A file that no program here has written is the same one under another name too. Whoever has it open sees what others add to it there, and what he writes
// himself goes into the same file.
func TestNumbersGoAlong(t *testing.T) {
	for name, test := range map[string]struct {
		renames func(b *writeBench)
		now     string
	}{
		"another name":   {func(b *writeBench) { b.renames(program(1), "docs/a", "docs/b", "") }, "docs/b"},
		"another folder": {func(b *writeBench) { b.renames(program(1), "docs/a", "more/a", "") }, "more/a"},
		"its folder":     {func(b *writeBench) { b.renames(program(1), "docs", "more/docs", "") }, "more/docs/a"},
		"away and back": {func(b *writeBench) {
			b.renames(program(1), "docs/a", "x", "")
			b.renames(program(1), "x", "docs/a", "")
		}, "docs/a"},
		"its name and then folder": {func(b *writeBench) {
			b.renames(program(1), "docs/a", "docs/b", "")
			b.renames(program(1), "docs", "d", "")
		}, "d/b"},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.putsOld(map[string]string{"docs/a": "text", "more/other": "text"})
				was := b.number("docs/a")
				reader, writer := b.mustOpen(program(2), "docs/a", toRead), b.mustOpen(program(3), "docs/a", toAppend)
				b.is("content", b.readsAs(program(2), "docs/a"), "text")
				test.renames(b)
				b.is("the number", b.number(test.now), was)
				time.Sleep(time.Hour) // so nothing of before is in store
				b.is("the number after a while", b.number(test.now), was)
				f := b.mustOpen(program(1), test.now, toAppend)
				b.writes(f, " and more", AtEnd)
				b.closes(f)
				if got, err := b.all(reader); err != nil || got != "text and more" {
					t.Errorf("whoever has it open reads %q, %v", got, err)
				}
				b.writes(writer, " at last", AtEnd)
				b.closes(writer)
				b.closes(reader)
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{test.now})
				b.is("the server", b.at(test.now), "text and more at last")
			})
		})
	}
}

// A program has a file open, and somebody else replaces it. What the program writes then gets the name of a conflict and keeps its number, and so does
// the file that is there. If the first one comes back, it looks like the one that the program has begun with, but that number is taken.
func TestNumbersAfterAConflict(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.putsOld(map[string]string{"a": "first"})
		was := b.number("a")
		f := b.mustOpen(program(1), "a", toAppend)
		b.put("a", "of somebody else")
		time.Sleep(time.Hour)
		others := b.number("a")
		b.writes(f, " and more", AtEnd)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.send()
		conflict := ""
		for _, path := range b.paths() {
			if changes.IsConflict(255, path, "a") {
				conflict = path
			}
		}
		b.is("the texts", []string{b.at("a"), b.at(conflict)}, []string{"of somebody else", "first and more"})
		b.is("the number of what is there", b.number("a"), others)
		b.is("the number of the conflict", b.number(conflict), was)
		b.putsOld(map[string]string{"a": "first"})
		time.Sleep(time.Hour)
		if now := b.number("a"); now == was || now == others {
			t.Errorf("the first one is there again, and has the number of another file: %q", now)
		}
		b.is("the texts", []string{b.readsAs(program(2), "a"), b.readsAs(program(2), conflict)}, []string{"first", "first and more"})
	})
}

// A program has changed a report and has given it another name, and then the engine starts anew. If somebody puts the old report back, the two are not one:
// what a program adds to it would be saved in the other one.
func TestNumbersOfTheLastEngine(t *testing.T) {
	for name, renames := range map[string]func(b *writeBench){
		"the file":             func(b *writeBench) { b.renames(program(1), "docs/report", "docs/new", "") },
		"its folder":           func(b *writeBench) { b.renames(program(1), "docs", "new", "") },
		"its folder, not sent": nil,
		"the file, after others": func(b *writeBench) {
			b.removes(program(1), "docs/other", "")
			b.renames(program(1), "docs/report", "docs/other", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				old := map[string]string{"docs/report": "old", "docs/other": "old", "still": "old"}
				b.putsOld(old)
				still := b.number("still")
				f := b.mustOpen(program(1), "docs/report", toAppend)
				b.writes(f, " and a new chapter", AtEnd)
				b.closes(f)
				if renames != nil {
					time.Sleep(changes.Settle)
					b.is("sent", b.send(), []string{"docs/report"})
					renames(b)
				} else {
					b.renames(program(1), "docs", "new", "")
				}
				for engine := range 3 {
					b = b.nextEngine()
					b.is("the number of a file that nobody has touched", b.number("still"), still)
					for round := range 3 {
						b.putsOld(old)
						time.Sleep(time.Hour)
						b.areOthers()
						f := b.mustOpen(program(2), "docs/report", toAppend)
						b.writes(f, "+", AtEnd)
						b.closes(f)
						time.Sleep(changes.Settle)
						b.send()
						b.is("the server", b.at("docs/report"), "old+")
						b.renames(program(2), "docs/report", fmt.Sprintf("away %d %d", engine, round), "")
						b.areOthers()
					}
				}
			})
		})
	}
}

// areOthers checks that no two files or folders of the server have one number.
func (b *writeBench) areOthers() {
	b.coreBench.Helper()
	known := map[string]string{}
	for _, path := range b.paths() {
		number := b.number(path)
		if other, isTaken := known[number]; isTaken {
			b.Errorf("%s has the number of %s: %q", path, other, number)
		}
		known[number] = path
	}
}

// The disk of this computer is slow, and the queue tells of a step only when the program is several steps further. The program has said it all before, and
// late news change nothing.
func TestNumbersWithLateNews(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.putsOld(map[string]string{"a": "in a", "b": "in b", "one/f": "in 1", "two/f": "in 2", "gone": "in g", "last": "in l", "left": "in m", "dir/a": "in n"})
		was := map[string]string{}
		for _, path := range b.paths() {
			was[path] = b.number(path)
		}
		want := map[string]string{"a": was["b"], "b": was["a"], "one": was["two"], "two": was["one"], "one/f": was["two/f"], "two/f": was["one/f"], "gone": was["last"]}
		tells := b.tellsLate(func() {
			for _, step := range [][2]string{{"a", "t"}, {"b", "a"}, {"t", "b"}, {"one", "t"}, {"two", "one"}, {"t", "two"}} {
				b.renames(p, step[0], step[1], "")
			}
			b.removes(p, "gone", "")
			b.renames(p, "last", "gone", "")
			b.removes(p, "gone", "")
			b.renames(p, "left", "right", "")
			b.renames(p, "dir/a", "dir/b", "")
			b.renames(p, "dir", "other", "")
			b.putsOld(map[string]string{"gone": "in x", "left": "in y", "dir/a": "in z"}) // by somebody else
		})
		delete(want, "gone")
		want["right"], want["other"], want["other/b"] = was["left"], was["dir"], was["dir/a"]
		for path, number := range want {
			b.is("the number of "+path, b.number(path), number)
		}
		b.areOthers()
		for _, path := range []string{"gone", "left", "dir", "dir/a"} { // which somebody else has made since
			if want[path] = b.number(path); want[path] == was[path] || want[path] == was["last"] {
				t.Errorf("%s has the number of a file that has gone: %q", path, want[path])
			}
		}
		tells()
		for path, number := range want {
			b.is("the number of "+path+" after the news", b.number(path), number)
		}
		b.areOthers()
	})
}

// A program has a file open that another one renames and then deletes, or replaces with a file of the same size and time. It hears that, and does not go on
// with what is there now.
func TestNumbersOfWhatIsGone(t *testing.T) {
	for name, takes := range map[string]func(b *writeBench){
		"deleted": func(b *writeBench) { b.removes(program(1), "now", "") },
		"replaced": func(b *writeBench) {
			b.saves(program(1), "new", "in b")
			if err := b.Writable.SetTime(b.Context(), b.mustFind("new"), packed, program(1)); err != nil {
				b.Fatal(err)
			}
			b.renames(program(1), "new", "now", "")
			time.Sleep(changes.Settle)
			b.send()
		},
		"replaced by people": func(b *writeBench) {
			time.Sleep(time.Second)
			b.set(func() { b.files["now"] = &coreFile{kind: wire.File, data: []byte("in b"), mtime: &packed} })
			b.told(b.byPeople("now"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.putsOld(map[string]string{"a": "in a"})
				f := b.mustOpen(program(2), "a", toRead)
				b.renames(program(1), "a", "now", "")
				takes(b)
				if name == "deleted" {
					b.putsOld(map[string]string{"now": "in b"})
				}
				time.Sleep(time.Hour)
				b.renames(program(1), "now", "at last", "")
				time.Sleep(time.Hour)
				b.is("the server", b.at("at last"), "in b")
				if got, err := b.all(f); err == nil || got != "" {
					t.Errorf("whoever has the first one open reads %q, %v", got, err)
				}
				b.closes(f)
			})
		})
	}
}

// People have swapped two files in the window, or have put another file in the place of one. The queue says only where. It holds for programs that can only
// read too, and for a file that a program has saved: it looks like that, and is another one.
func TestNumbersAfterStepsOfPeople(t *testing.T) {
	for _, isOurs := range []bool{false, true} {
		t.Run(fmt.Sprintf("saved by a program: %t", isOurs), func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				files := map[string]string{"a": "in a", "b": "in b", "one/f": "in 1", "two/f": "in 2", "c": "in c"}
				if b.putsOld(files); isOurs {
					for path, text := range files {
						b.saves(program(1), path, text)
						if err := b.Writable.SetTime(t.Context(), b.mustFind(path), packed, program(1)); err != nil {
							t.Fatal(err)
						}
					}
					time.Sleep(changes.Settle)
					b.is("sent", len(b.send()), len(files))
				}
				readOnly := &coreBench{T: b.T, coreServer: b.coreServer, gates: b.gates, common: b.common, View: b.view("")}
				numbers := func() (all map[string]string) {
					all = map[string]string{}
					for path := range files {
						all["read-only "+path], all[path] = readOnly.mustFind(path).File, b.number(path)
						b.is("content of "+path, b.readsAs(program(2), path), b.at(path))
						readOnly.reads(path, b.at(path))
					}
					return all
				}
				was := numbers()
				time.Sleep(time.Second)
				b.set(func() {
					b.files["a"], b.files["b"] = b.files["b"], b.files["a"]
					b.files["one/f"], b.files["two/f"] = b.files["two/f"], b.files["one/f"]
				})
				b.told(b.byPeople("a", "b", "one", "two"))
				now := numbers()
				for path, number := range now {
					if isIt := path == "c" || path == "read-only c"; (number == was[path]) != isIt {
						t.Errorf("%s had the number %q, and has %q now", path, was[path], number)
					}
				}
				time.Sleep(time.Hour)
				for path, number := range numbers() {
					b.is("the number of "+path+" after a while", number, now[path])
				}
			})
		})
	}
}

// byPeople is what the queue writes down after a step of people, and what it tells.
func (b *writeBench) byPeople(places ...string) changes.News {
	b.coreBench.Helper()
	news := changes.News{When: time.Now()}
	if err := b.db.Write(b.Context(), func(tx *sql.Tx) error {
		for _, path := range places {
			at := wire.Location{Connection: "c_1", Path: path}
			touched, err := changes.Touched(tx, at, false)
			if err != nil {
				return err
			}
			news.Touched, news.Changes = append(news.Touched, at), append(news.Changes, touched...)
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	return news
}

// adds lets a program add something at the end of a file, and the queue sends that.
func (b *writeBench) adds(path, text string) {
	b.coreBench.Helper()
	f := b.mustOpen(program(3), path, toAppend)
	b.writes(f, text, AtEnd)
	b.closes(f)
	time.Sleep(changes.Settle)
	b.send()
}

// givesUp is what the user does with a change in the list.
func (b *writeBench) givesUp(path string) {
	b.coreBench.Helper()
	news := changes.News{}
	if err := b.db.Write(b.Context(), func(tx *sql.Tx) error {
		c, _, err := changes.At(tx, wire.Location{Connection: "c_1", Path: path})
		if err == nil {
			news.Changes = []int64{c.N}
			news.Files, err = changes.GiveUp(tx, c.N, c.Whole)
		}
		return err
	}); err != nil {
		b.Fatal(err)
	}
	b.told(news)
}

// A program has changed a file, and one has that open. Then the file from before is there again, because somebody has put it back or the user has given up
// the change. These are two files, whatever name the first one has by now.
func TestNumbersWhenTheFirstOneIsBack(t *testing.T) {
	for name, changes := range map[string]func(b *writeBench) (path string, f File){
		"put back": func(b *writeBench) (string, File) {
			b.adds("a", " and more")
			return "a", b.mustOpen(program(2), "a", toChange)
		},
		"put back under another name": func(b *writeBench) (string, File) {
			b.renames(program(1), "a", "b", "")
			b.adds("b", " and more")
			return "b", b.mustOpen(program(2), "b", toChange)
		},
		"put back beside a conflict": func(b *writeBench) (string, File) {
			b.renames(program(1), "a", "b", "")
			f := b.mustOpen(program(2), "b", toAppend)
			b.put("b", "of somebody else")
			time.Sleep(time.Hour)
			b.writes(f, " and more", AtEnd)
			b.closes(f)
			time.Sleep(changes.Settle)
			for _, path := range b.send() {
				f = b.mustOpen(program(2), path, toChange)
			}
			return "b", f
		},
		"given up": func(b *writeBench) (string, File) {
			f := b.mustOpen(program(3), "a", toAppend)
			b.writes(f, " and more", AtEnd)
			b.closes(f)
			f = b.mustOpen(program(2), "a", toChange)
			b.givesUp("a")
			return "a", f
		},
		"given up after a write during a rename": func(b *writeBench) (string, File) {
			b.isExact = true
			f := b.mustOpen(program(3), "a", toAppend)
			b.leaves = func() { b.writes(f, " and more", AtEnd) }
			b.renames(program(1), "a", "b", "")
			b.closes(f)
			f = b.mustOpen(program(2), "b", toChange)
			b.givesUp("b")
			return "b", f
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.putsOld(map[string]string{"a": "first"})
				b.number("a")
				path, f := changes(b)
				if !strings.HasPrefix(name, "given up") {
					b.putsOld(map[string]string{path: "first"})
					time.Sleep(time.Hour)
				}
				if got, err := b.all(f); err != nil || got != "first and more" {
					t.Errorf("whoever has the changed one open reads %q, %v", got, err)
				}
				b.is("the first one", b.readsAs(program(4), path), "first")
				if number := b.number(path); number == f.Node().File {
					t.Errorf("both have the number %q", number)
				}
				b.closes(f)
				b.areOthers()
			})
		})
	}
}

// A program gives a new file the name of one that the server has, as editors do, and it is never sent: the disk refuses it, or the user gives it up. The file
// of the server is there again under its number, also if two programs have done that, because whoever has it open has just this one. If the new one was sent,
// what comes there next is another file.
func TestNumbersBehindAChange(t *testing.T) {
	for _, isSent := range []bool{false, true} {
		t.Run(fmt.Sprintf("it was sent: %t", isSent), func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.putsOld(map[string]string{"a": "first"})
				was := b.number("a")
				f := b.mustOpen(program(2), "a", toRead)
				for _, by := range []Program{program(3), program(4)} {
					b.saves(by, "a.new", "other")
					b.renames(by, "a.new", "a", "")
					if now := b.number("a"); now == was {
						t.Errorf("both have the number %q", now)
					}
				}
				if isSent {
					time.Sleep(changes.Settle)
					b.send()
					b.putsOld(map[string]string{"a": "third"})
					time.Sleep(time.Hour)
					if now := b.number("a"); now == was {
						t.Errorf("another file has the number %q", now)
					}
				} else {
					b.givesUp("a")
					b.is("the number", b.number("a"), was)
					b.is("the content", b.readsAs(program(5), "a"), "first")
					b.is("whoever has it open", f.Node().File, was)
				}
				b.closes(f)
				b.areOthers()
			})
		})
	}
}

// Where programs can only read, a file has the number of its place, its size and its time. If a program gives another file there the time of one that was
// there before, the two have different numbers all the same.
func TestNumbersAfterAnOldTime(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.putsOld(map[string]string{"a": "in a", "b": "in b"})
		b.times(program(1), "a", timeOf)
		readOnly := &coreBench{T: b.T, View: b.view("")}
		readOnly.reads("a", "in a")
		was := readOnly.mustFind("a").File
		f, err := readOnly.View.Open(t.Context(), readOnly.mustFind("a"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		b.putsOld(map[string]string{"a": "in x"})
		time.Sleep(time.Hour)
		b.times(program(1), "a", timeOf)
		if got, err := b.all(f); err == nil && got != "in a" {
			t.Errorf("whoever has the first one open reads %q", got)
		}
		time.Sleep(time.Hour)
		readOnly.reads("a", "in x")
		if now := readOnly.mustFind("a").File; now == was {
			t.Errorf("both have the number %q", now)
		}
	})
}

// People have deleted a file, and on a slow disk the volume hears of it only when a program has saved a new one there, which another one has open. That
// is its own file, and not that of somebody else.
func TestNumbersWithLateNewsOfPeople(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.putsOld(map[string]string{"a": "first", "b": "first"})
		b.number("a")
		b.set(func() {
			delete(b.files, "a")
			delete(b.files, "b")
		})
		news := b.byPeople("a", "b")
		time.Sleep(10 * time.Second)
		b.saves(program(1), "a", "mine")
		b.saves(program(1), "b", "mine too")
		f := b.mustOpen(program(1), "a", toAppend)
		time.Sleep(changes.Settle)
		b.send()
		was, closed := b.number("a"), b.number("b")
		b.told(news)
		b.is("the number after the news", b.number("a"), was)
		b.is("that of a file that nobody has open", b.number("b"), closed)
		b.adds("a", " and theirs")
		b.writes(f, " and mine", AtEnd)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.send()
		b.is("the files", b.paths(), []string{"a", "b"})
		b.is("the server", b.at("a"), "mine and theirs and mine")
	})
}

// A server ignores case, and people have written a name in another way than it does. The volume hears that too.
func TestNumbersInAnotherSpelling(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.ignoresCase = true
		b.putsOld(map[string]string{"docs/Report": "first", "docs/gone": "first", "docs/a": "first", "docs/A": "first"})
		was := b.number("docs/Report")
		small, large := b.number("docs/a"), b.number("docs/A")
		b.set(func() {
			b.files["docs/Report"].data = []byte("other")
			delete(b.files, "docs/gone")
		})
		b.told(b.byPeople("docs/REPORT", "docs/Gone", "docs/A"))
		if now := b.number("docs/Report"); now == was {
			t.Errorf("another file has the number %q", now)
		}
		_, err := b.find("docs/gone")
		b.fails("a look at what is gone", err, wire.CodePathNotFound)
		if now := b.number("docs/A"); now == large || b.number("docs/a") != small {
			t.Errorf("where both names are, people have touched one of them: %q was %q, and %q was %q", now, large, b.number("docs/a"), small)
		}
	})
}

// The table has only the last files that were sent. A program can have one of those before open for longer. It is still that file, and what others do
// with it is no conflict.
func TestNumbersWithoutTheTable(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.putsOld(map[string]string{"a": "first"})
		f := b.mustOpen(program(1), "a", toAppend)
		b.writes(f, " and more", AtEnd)
		b.closes(f)
		f = b.mustOpen(program(1), "a", toAppend)
		time.Sleep(changes.Settle)
		b.send()
		was := b.number("a")
		if err := b.db.Write(t.Context(), func(tx *sql.Tx) error { _, err := tx.Exec("DELETE FROM sent"); return err }); err != nil {
			t.Fatal(err)
		}
		w := b.common.writes
		w.mu.Lock()
		clear(w.sent) // as after 20,000 others
		w.mu.Unlock()
		b.is("the number", b.number("a"), was)
		b.adds("a", " of another one")
		b.writes(f, " at last", AtEnd)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.send()
		b.is("the files", b.paths(), []string{"a"})
		b.is("the server", b.at("a"), "first and more of another one at last")
	})
}

// For a second, the system still believes in the names that it knows. If two files have swapped them meanwhile, an open names the wrong one, and what it
// would get is kept for that.
func TestNumbersOfAnOldName(t *testing.T) {
	for _, isWritable := range []bool{false, true} {
		for _, isByPeople := range []bool{false, true} {
			t.Run(fmt.Sprintf("writable: %t, by people: %t", isWritable, isByPeople), func(t *testing.T) {
				writeTest(t, func(t *testing.T, b *writeBench) {
					b.putsOld(map[string]string{"a": "in a", "b": "in b"})
					v := b.view("")
					if isWritable {
						v = b.Writable
					}
					was, err := v.Look(t.Context(), v.Root(), "a")
					if err != nil {
						t.Fatal(err)
					}
					if isByPeople {
						b.set(func() { b.files["a"], b.files["b"] = b.files["b"], b.files["a"] })
						b.told(b.byPeople("a", "b"))
					} else {
						for _, step := range [][2]string{{"a", "t"}, {"b", "a"}, {"t", "b"}} {
							b.renames(program(1), step[0], step[1], "")
						}
					}
					if r, err := v.Open(t.Context(), was); !isCode(err, wire.CodeChanged) {
						got, _ := b.all(r)
						t.Errorf("an open of the one before: %q, %v", got, err)
					}
					now, err := v.Look(t.Context(), v.Root(), "a")
					if err != nil {
						t.Fatal(err)
					}
					r, err := v.Open(t.Context(), now)
					if err != nil {
						t.Fatal(err)
					}
					defer r.Close()
					if got, err := b.all(r); err != nil || got != "in b" {
						t.Errorf("after another look: %q, %v", got, err)
					}
				})
			})
		}
	}
}

// People delete and replace the files of a large folder one by one, and a file manager looks at each name in it over a slow server. That takes no list for
// each step.
func TestNumbersCostNoLists(t *testing.T) {
	for _, isWritable := range []bool{false, true} {
		t.Run(fmt.Sprintf("writable: %t", isWritable), func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				files := map[string]string{}
				for i := range 1000 {
					files[fmt.Sprintf("d/%03d", i)] = "text"
				}
				b.putsOld(files)
				b.set(func() { b.delay = 3 * time.Second })
				v := b.view("")
				if isWritable {
					v = b.Writable
				}
				folder, err := v.Look(t.Context(), v.Root(), "d")
				if err != nil {
					t.Fatal(err)
				}
				all, err := v.List(t.Context(), folder)
				if err != nil || len(all) != len(files) {
					t.Fatalf("%d files, %v", len(all), err)
				}
				lists, began := b.count("list d"), time.Now()
				done := make(chan struct{})
				go func() {
					defer close(done)
					for i := range 500 {
						time.Sleep(50 * time.Millisecond)
						path := fmt.Sprintf("d/%03d", 2*i)
						if i%2 == 0 {
							b.set(func() { delete(b.files, path) })
						}
						b.told(b.byPeople(path))
					}
				}()
				for _, is := range all {
					time.Sleep(time.Millisecond)
					_, _ = v.Look(t.Context(), folder, is.Name)
				}
				if took, more := time.Since(began), b.count("list d")-lists; took > 30*time.Second || more > 8 {
					t.Errorf("that took %v and %d lists", took, more)
				}
				<-done
				if all, err = v.List(t.Context(), folder); err != nil || len(all) != 750 {
					t.Errorf("%d files are left, %v", len(all), err)
				}
			})
		})
	}
}

// A folder is moved out of another one, and that one is deleted. What programs have done in the first one still counts.
func TestNumbersInAFolderThatWasMovedOut(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.putsOld(map[string]string{"d/e/a": "in a", "d/e/gone": "in g", "d/e/f/x": "in x"})
		b.renames(program(1), "d/e", "e", "")
		file, folder := b.number("e/a"), b.number("e/f")
		b.renames(program(1), "e/a", "e/b", "")
		b.renames(program(1), "e/f", "e/g", "")
		gone := b.number("e/gone")
		b.removes(program(1), "e/gone", "")
		if err := b.RemoveFolder(t.Context(), b.Writable.Root(), "d", program(1)); err != nil {
			t.Fatal(err)
		}
		b.is("the number of the file", b.number("e/b"), file)
		b.is("that of the folder", b.number("e/g"), folder)
		b.putsOld(map[string]string{"e/gone": "in h"})
		time.Sleep(time.Hour)
		if now := b.number("e/gone"); now == gone {
			t.Errorf("another file has the number %q", now)
		}
		b.areOthers()
	})
}

// A connection is built on a folder, and people have put another one in its place. Nothing in the volume is what it was, although it looks the same.
func TestNumbersAfterAStepAroundAll(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.putsOld(map[string]string{"a": "in a", "docs/a": "in d"})
		was := map[string]string{}
		for _, path := range []string{"a", "docs", "docs/a"} {
			was[path] = b.number(path)
		}
		b.is("content", b.readsAs(program(1), "a")+b.readsAs(program(1), "docs/a"), "in ain d")
		b.set(func() { b.files["a"], b.files["docs/a"] = b.files["docs/a"], b.files["a"] })
		b.told(changes.News{Touched: []wire.Location{{Connection: "c_1"}}, When: time.Now()})
		b.is("content after that", b.readsAs(program(1), "a")+b.readsAs(program(1), "docs/a"), "in din a")
		for path, number := range was {
			if b.number(path) == number {
				t.Errorf("%s still has the number %q", path, number)
			}
		}
		b.areOthers()
	})
}

// In another volume programs can only read. A file that was saved here is one more file at its place there, also if it has the time that all have. When
// it has another content by now, and somebody puts one there that looks like the first one, that is no file of before.
func TestNumbersWhereProgramsCanOnlyRead(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.saves(program(1), "a", "in a")
		if err := b.Writable.SetTime(t.Context(), b.mustFind("a"), packed, program(1)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(changes.Settle)
		b.send()
		readOnly := &coreBench{T: b.T, View: b.view("")}
		readOnly.reads("a", "in a")
		was := readOnly.mustFind("a").File
		b.adds("a", " and more")
		b.putsOld(map[string]string{"a": "in x"})
		time.Sleep(time.Hour)
		readOnly.reads("a", "in x")
		if now := readOnly.mustFind("a").File; now == was {
			t.Errorf("both have the number %q", now)
		}
	})
}

// A program has a file open that was deleted, and so many steps come after that that nobody knows any more that something was at its place.
func TestNumbersAfterManySteps(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.putsOld(map[string]string{"a": "first"})
		f := b.mustOpen(program(2), "a", toRead)
		b.removes(program(1), "a", "")
		w := b.common.writes
		w.mu.Lock()
		for i := range mostTouched {
			w.vacates(wire.Location{Connection: "c_1", Path: fmt.Sprint("many/", i)}, time.Now())
		}
		w.mu.Unlock()
		b.putsOld(map[string]string{"a": "other"})
		time.Sleep(time.Hour)
		if number := b.number("a"); number == f.Node().File {
			t.Errorf("both have the number %q", number)
		}
		b.closes(f)
	})
}

// People have deleted a file, and on a slow disk the volume hears of it only when a program here has given another one its name. Everybody here has seen
// that one, so the next save is in conflict with nobody.
func TestNumbersWithLateNewsAfterARename(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		one, two := program(1), program(2)
		b.putsOld(map[string]string{"a": "first", "x": "second"})
		b.is("what the first program reads", b.readsAs(one, "a"), "first")
		time.Sleep(time.Minute)
		b.set(func() { delete(b.files, "a") })
		when := time.Now()
		time.Sleep(time.Minute)
		b.renames(two, "x", "a", "")
		b.told(changes.News{Touched: []wire.Location{{Connection: "c_1", Path: "a"}}, When: when})
		b.saves(one, "a", "third")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a"})
		b.is("the server", b.at("a"), "third")
	})
}

// Nobody has to know for ever what was in a folder that is gone, and memory keeps only the last places.
func TestNumbersInStore(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		w := b.common.writes
		w.mu.Lock()
		defer w.mu.Unlock()
		at := func(path string) wire.Location { return wire.Location{Connection: "c_1", Path: path} }
		w.vacates(at("d/a"), time.Now())
		old := w.idOf(at("d"))
		w.removes(at("d"), old)
		w.vacates(at("d/a"), time.Now()) // in another folder at the same place
		b.is("places", len(w.touches), 2)
		w.removes(at("d"), w.idOf(at("d")))
		b.is("places after the second one has gone", len(w.touches), 1)
		id := w.idOf(at("e")) // this one gets another name, and there is a new one at its old place
		w.vacates(at("e/a"), time.Now())
		w.carries(at("e"), at("f"), id, "")
		w.vacates(at("e/a"), time.Now())
		w.removes(at("f"), id)
		b.is("places after that", len(w.touches), 4)
		if _, isKnown := w.touches[w.home(at("e/a"))]; !isKnown {
			t.Error("what was in the new one is forgotten")
		}
		first := w.numberOf(at("x"), "1")
		// A program has given a file and a folder another name before all that follows.
		file, folder := w.numberOf(at("old"), "1"), w.idOf(at("folder"))
		w.carries(at("old"), at("new"), file, "1")
		w.carries(at("folder"), at("other"), folder, "")
		for i := range mostTouched + 10 {
			w.vacates(at(fmt.Sprint("many/", i)), time.Now())
			if i%1000 == 0 {
				w.vacates(at("x"), time.Now()) // which is always one of the last
			}
		}
		if n := w.touched[0].Len() + w.touched[1].Len(); len(w.touches) != mostTouched || n != mostTouched {
			t.Errorf("%d places are in store, and %d in their order", len(w.touches), n)
		}
		if w.numberOf(at("x"), "1") == first {
			t.Error("a place that was touched not long ago was forgotten")
		}
		b.is("the number of the file", w.numberOf(at("new"), "1"), file)
		b.is("that of the folder", w.idOf(at("other")), folder)
		if w.numberOf(at("old"), "1") == file {
			t.Error("the next file at the old place has the same number")
		}
	})
}

// An engine runs for months, and programs give thousands of files another name each night. Of the numbers that nothing else gets, memory keeps the last ones
// too, and all of those that a program has open.
func TestNumbersThatAreTaken(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.putsOld(map[string]string{"read": "text", "written": "text"})
		reader, writer := b.mustOpen(program(1), "read", toRead), b.mustOpen(program(1), "written", toAppend)
		b.writes(writer, " and more", AtEnd)
		w, ours := b.common.writes, []string{reader.Node().File, writer.Node().File}
		w.mu.Lock()
		defer func() {
			w.mu.Unlock()
			b.closes(reader)
			b.closes(writer)
		}()
		w.takes(ours[0], false)
		for i := range mostTaken + 10 {
			w.takes(fileOf(fmt.Sprint("c_1:/night/", i), wire.File, "1"), i%2 == 0)
		}
		if len(w.taken) > mostTaken+len(ours) || len(w.taken) != w.numbers.Len() {
			t.Errorf("%d numbers are in store, and %d in their order", len(w.taken), w.numbers.Len())
		}
		for _, file := range ours {
			if w.taken[file] == nil {
				t.Errorf("a program has the file open, and its number is forgotten: %q", file)
			}
		}
		if !w.isRewritten(ours[1]) || w.isRewritten(ours[0]) {
			t.Error("nobody knows any more which one a program has rewritten")
		}
	})
}

func TestMadeOf(t *testing.T) {
	for file, want := range map[string]struct {
		turn int
		ok   bool
	}{
		"file\x00c:/a\x0012 5.0":                      {0, true},
		"file\x00c:/a//7\x0012 5.0":                   {7, true},
		"file\x00c://7/a//8\x0012 5.0":                {8, true},
		"file\x00c:/d//12/e/f//7\x0012 5.0":           {12, true},
		"file\x00c:/d//2/e//30/12\x0012 5.0":          {30, true},
		"file\x00c:/a//7\x0012 5.0\x00again":          {7, true},
		"file\x00c:/a//7\x0012 5.0\x00again\x00again": {7, true},
		ownFile(fileOf("a", wire.File, "")):           {},
		ownFile("file\x00c:/a\x0012 5.0"):             {},
		"docs/a\x00ABCDEF":                            {},
		"folder\x00c:/a\x00":                          {},
		"":                                            {},
	} {
		if turn, ok := madeOf(file); turn != want.turn || ok != want.ok {
			t.Errorf("%q: got %d, %t", file, turn, ok)
		}
	}
}

// All files have one size and one time, and only their contents say which one is which. Programs give them other names, change them, delete them, replace
// them and keep them open, people do the same in the window, somebody else puts old ones back, and the engine starts anew. After each step, each file has
// what it should have, and a number that no other one has had in this engine. As long as only programs have done something with it, that stays the same.
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestNumbersAtRandom(t *testing.T) {
	t.Parallel()
	first, _ := strconv.Atoi(os.Getenv("FILEBRIDGE_MODEL_FIRST"))
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "60"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := first; seed < first+runs; seed++ {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				n := &numbered{random: rand.New(rand.NewPCG(uint64(seed), 13)), files: map[string]*numberedFile{}}
				b.keepsAll = true
				n.starts(b)
				for _, path := range []string{"d1/a", "d1/b", "d1/c", "d2/a", "d2/b"} {
					n.puts(path)
				}
				for range 40 {
					n.does()
					if n.checks(); t.Failed() {
						t.Fatal(strings.Join(n.log, "\n"))
					}
				}
				for len(n.open) > 0 {
					if n.closesOne(); t.Failed() {
						t.Fatal(strings.Join(n.log, "\n"))
					}
				}
			})
		})
	}
}

// numberedFile is one file, whatever its name is.
type numberedFile struct {
	text    string
	number  string // as programs have last seen it, or ""
	isOther bool   // it does not have the size and the time that all have at first
	isLost  bool   // people have moved it, or it was deleted or replaced, so whoever has it open can get an error
}

type numbered struct {
	*writeBench
	random *rand.Rand
	files  map[string]*numberedFile // by path
	// folder is a volume of one of the folders, and readOnly one in which programs can only read. had are by the numbers that programs have seen in this
	// engine, and hadThere those in readOnly.
	folder, readOnly *coreBench
	had, hadThere    map[string]*numberedFile
	open             []numberedOpen
	count            int
	programs         int
	log              []string
}

type numberedOpen struct {
	File
	of     *numberedFile
	isWeak bool // it was saved a moment before, and what others write later is another version for this one, see attaches
}

func (n *numbered) logs(format string, args ...any) {
	n.log = append(n.log, fmt.Sprintf(format, args...))
}

func (n *numbered) next() string {
	n.count++
	return fmt.Sprintf("%03d.", n.count)
}

// another is one more program, as each mv and each rm is one.
func (n *numbered) another() Program {
	n.programs++
	return program(n.programs)
}

// puts is somebody at another computer.
func (n *numbered) puts(path string) {
	f := &numberedFile{text: n.next()}
	n.putsOld(map[string]string{path: f.text})
	if old := n.files[path]; old != nil {
		old.isLost = true
	}
	n.files[path] = f
	time.Sleep(time.Hour) // the volume does not hear of it at once
	n.logs("somebody puts %s: %s", path, f.text)
}

func (n *numbered) sendsAll() {
	time.Sleep(changes.Settle)
	n.send()
}

func (n *numbered) some() string {
	all := slices.Sorted(maps.Keys(n.files))
	return all[n.random.IntN(len(all))]
}

func (n *numbered) free() string {
	for {
		if path := []string{"d1/", "d2/"}[n.random.IntN(2)] + string(rune('a'+n.random.IntN(26))); n.files[path] == nil {
			return path
		}
	}
}

// moves gives a file or a folder another name in this test.
func (n *numbered) moves(from, to string, byPeople bool) {
	for path, f := range maps.Clone(n.files) {
		if rest, isBelow := strings.CutPrefix(path, from); isBelow && (rest == "" || rest[0] == '/') {
			delete(n.files, path)
			n.files[to+rest] = f
			f.isLost = f.isLost || byPeople
			if byPeople {
				f.number = ""
			}
		}
	}
}

func (n *numbered) gives(from, to string) {
	n.renames(n.another(), from, to, "")
	n.moves(from, to, false)
}

// people do a step at the server, and the queue tells of it, perhaps late.
func (n *numbered) people(from, to string) {
	n.set(func() {
		for path, f := range maps.Clone(n.writeBench.files) {
			if rest, isBelow := strings.CutPrefix(path, from); isBelow && (rest == "" || rest[0] == '/') {
				if delete(n.writeBench.files, path); to != "" {
					n.writeBench.files[to+rest] = f
				}
			}
		}
	})
	if n.told(n.byPeople(slices.DeleteFunc([]string{from, to}, func(path string) bool { return path == "" })...)); to == "" {
		n.files[from].isLost = true
		delete(n.files, from)
	} else {
		n.moves(from, to, true)
	}
}

func (n *numbered) does() {
	if len(n.files) < 3 {
		n.puts(n.free())
	}
	one, two := n.some(), n.some()
	if n.random.IntN(3) == 0 {
		n.sendsAll()
	}
	if n.random.IntN(4) == 0 {
		time.Sleep(time.Hour)
	}
	switch what := n.random.IntN(20); what {
	case 0, 1:
		to := n.free()
		n.logs("rename %s %s", one, to)
		n.gives(one, to)
	case 2, 3:
		if one != two {
			n.logs("swap %s %s", one, two)
			n.gives(one, "t")
			n.gives(two, one)
			n.gives("t", two)
		}
	case 4:
		n.logs("swap the folders")
		n.gives("d1", "t")
		n.gives("d2", "d1")
		n.gives("t", "d2")
	case 5:
		n.logs("rm %s", one)
		n.removes(n.another(), one, "")
		n.files[one].isLost = true
		delete(n.files, one)
	case 6, 7:
		n.logs("append to %s", one)
		f := n.mustOpen(n.another(), one, toAppend)
		n.writes(f, "+", AtEnd)
		n.closes(f)
		n.files[one].text += "+"
		n.files[one].isOther = true
	case 8: // as editors save, and with the time that all have
		f := &numberedFile{text: n.next()}
		n.logs("replace %s by %s", one, f.text)
		n.saves(n.another(), "d1/tmp", f.text)
		if err := n.Writable.SetTime(n.Context(), n.mustFind("d1/tmp"), packed, program(1)); err != nil {
			n.Error(err)
		}
		n.files["d1/tmp"] = f
		n.checks()
		n.over("d1/tmp", one)
	case 9, 10:
		how := []Access{toRead, toAppend}[n.random.IntN(2)]
		n.logs("open %s, to write: %t", one, how.Write)
		f := n.mustOpen(n.another(), one, how)
		n.open = append(n.open, numberedOpen{f, n.files[one], f.Node().IsWeak && !how.Write})
	case 11:
		if len(n.open) > 0 {
			n.closesOne()
		}
	case 12, 13:
		n.sendsAll() // people cannot do that before
		switch n.random.IntN(4) {
		case 0:
			n.logs("people swap the folders")
			n.people("d1", "t")
			n.people("d2", "d1")
			n.people("t", "d2")
		case 1:
			n.logs("people delete %s", one)
			n.people(one, "")
		default:
			if one != two {
				n.logs("people swap %s %s", one, two)
				n.people(one, "t")
				n.people(two, one)
				n.people("t", two)
			}
		}
	case 14:
		n.sendsAll()
		if n.files[one].isOther {
			n.puts(one)
		} else {
			n.puts(n.free())
		}
	case 15:
		if n.random.IntN(3) == 0 {
			n.logs("the engine starts anew")
			for len(n.open) > 0 {
				n.closesOne()
			}
			n.starts(n.nextEngine())
		}
	case 16:
		if one != two {
			if n.random.IntN(2) == 0 {
				n.sendsAll()
			}
			n.logs("rename %s over %s", two, one)
			n.over(two, one)
		}
	case 17, 18: // the time that all have, or another one
		at := packed.Add(time.Duration(n.random.IntN(2)) * time.Hour)
		n.logs("set the time of %s to %v", one, at)
		n.setsTimeOf(one, at)
	case 19: // two editors save, and the user gives that up, so the file of the server is there once more
		n.sendsAll()
		was := n.files[one]
		if was == nil {
			return
		}
		n.logs("give up what has replaced %s", one)
		for range 1 + n.random.IntN(2) {
			f := &numberedFile{text: n.next()}
			n.saves(n.another(), "d1/tmp", f.text)
			n.renames(n.another(), "d1/tmp", one, "")
			if n.files[one] = f; n.random.IntN(2) == 0 {
				n.setsTimeOf(one, packed)
			}
			n.checks()
			if !n.places()[one] {
				was.isLost = true
				return // it was sent meanwhile
			}
			f.isLost = true
		}
		n.givesUp(one)
		n.files[one], was.isLost = was, true // whoever had it open for writing has lost it all the same
	}
}

// over gives a file the name of another one, whether the server has the two of them or not.
func (n *numbered) over(from, to string) {
	n.files[to].isLost = true
	n.gives(from, to)
}

func (n *numbered) setsTimeOf(path string, at time.Time) {
	if err := n.Writable.SetTime(n.Context(), n.mustFind(path), at, n.another()); err != nil {
		n.Errorf("the time of %s: %v", path, err)
	}
	n.files[path].isOther = len(n.files[path].text) != len("001.") || !at.Equal(packed)
}

// places are those with something that was not sent yet.
func (n *numbered) places() map[string]bool {
	all := map[string]bool{}
	for _, row := range n.rows() {
		if state, path, _ := strings.Cut(row, " "); state != string(wire.ChangeDeleted) {
			all[path] = true
		}
	}
	return all
}

func (n *numbered) closesOne() {
	i := n.random.IntN(len(n.open))
	o := n.open[i]
	n.open = slices.Delete(n.open, i, i+1)
	n.logs("close %s", o.of.text)
	if o.File.(*handle).how.Write && !o.of.isLost {
		n.writes(o.File, "-", AtEnd)
		o.of.text += "-"
		o.of.isOther = true
	}
	mayBeOld := o.of.isLost || o.isWeak
	switch got, err := n.all(o); {
	case err != nil && mayBeOld:
	case err != nil || got != o.of.text && !(mayBeOld && got != "" && strings.HasPrefix(o.of.text, got)):
		n.Errorf("whoever has %s open reads %q, %v", o.of.text, got, err)
	}
	n.closes(o.File)
}

func (n *numbered) checks() {
	n.coreBench.Helper()
	is := func(what, number string, f *numberedFile) {
		if other := n.had[number]; other != nil && other != f {
			n.Errorf("%s has %q and the number of what had %q: %q", what, f.text, other.text, number)
		}
		n.had[number] = f
	}
	for _, path := range slices.Sorted(maps.Keys(n.files)) {
		f := n.files[path]
		number := n.number(path)
		if f.number != "" && f.number != number {
			n.Errorf("%s with %q had the number %q, and has %q", path, f.text, f.number, number)
		}
		f.number = number
		is(path, number, f)
		if n.random.IntN(3) == 0 {
			n.is("the content of "+path, n.readsAs(n.another(), path), f.text)
		}
	}
	for _, o := range n.open {
		is("an open file", o.Node().File, o.of)
	}
	if n.random.IntN(3) == 0 {
		n.sendsAll()
		for path, f := range n.files {
			n.is("the server at "+path, n.at(path), f.text)
		}
		n.checksOthers()
	}
}

// checksOthers looks through the two other volumes.
func (n *numbered) checksOthers() {
	n.coreBench.Helper()
	for _, path := range slices.Sorted(maps.Keys(n.files)) {
		f := n.files[path]
		if name, isIn := strings.CutPrefix(path, "d1/"); isIn {
			n.is("the number of "+path+" in the volume of its folder", n.folder.mustFind(name).File, f.number)
			n.folder.reads(name, f.text)
		}
		n.readOnly.reads(path, f.text) // first, because the list can be older, and then the number that it has gets no content
		number := n.readOnly.mustFind(path).File
		if other := n.hadThere[number]; other != nil && other != f {
			n.Errorf("%s has %q and the number of what had %q where programs can only read: %q", path, f.text, other.text, number)
		}
		n.hadThere[number] = f
	}
}

// starts is for the start of an engine.
func (n *numbered) starts(b *writeBench) {
	n.writeBench, n.had, n.hadThere = b, map[string]*numberedFile{}, map[string]*numberedFile{}
	n.folder, n.readOnly = &coreBench{T: b.T, View: b.volume("d1")}, &coreBench{T: b.T, View: b.view("")}
	for _, f := range n.files {
		f.number = ""
	}
}

// A program renames something, and before all of that is in memory, another program looks at it: while the old name is still there, it has its number, or a
// shell that stands in the folder would be somewhere else.
func TestNumberUntilTheEndOfARename(t *testing.T) {
	for name, path := range map[string]string{"a file": "docs/a", "a folder": "docs"} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.putsOld(map[string]string{"docs/a": "in a", "b": "in b"})
				was, looks := b.number(path), 0
				tells := b.tellsLate(func() {
					b.common.writes.moment = func() {
						n, err := b.find(path)
						if looks++; err == nil && n.File != was {
							t.Errorf("before the end of the rename, the old name has the number %q and not %q", n.File, was)
						}
					}
					b.renames(program(1), path, "c", "")
					b.common.writes.moment = nil
				})
				if looks == 0 {
					t.Error("nobody has looked")
				}
				b.is("the number of the new name", b.number("c"), was)
				tells()
				b.is("the number after the news", b.number("c"), was)
			})
		})
	}
}
