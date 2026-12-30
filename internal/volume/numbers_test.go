package volume

import (
	"database/sql"
	"fmt"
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
			if changes.IsConflict(path, "a") {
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
			if err := b.SetTime(b.Context(), b.mustFind("new"), packed); err != nil {
				b.Fatal(err)
			}
			b.renames(program(1), "new", "now", "")
			time.Sleep(changes.Settle)
			b.send()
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
						if err := b.SetTime(t.Context(), b.mustFind(path), packed); err != nil {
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
				touched := []wire.Location{{Connection: "c_1", Path: "a"}, {Connection: "c_1", Path: "b"}, {Connection: "c_1", Path: "one"}, {Connection: "c_1", Path: "two"}}
				if err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
					for _, at := range touched {
						if err := changes.Touched(tx, at); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				b.told(changes.News{Touched: touched, When: time.Now()})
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
		for i := range mostTouched + 10 {
			w.vacates(at(fmt.Sprint("many/", i)), time.Now())
			if i%1000 == 0 {
				w.vacates(at("x"), time.Now()) // which is always one of the last
			}
		}
		if len(w.touches) != mostTouched || len(w.order) != mostTouched {
			t.Errorf("%d places are in store, and %d in their order", len(w.touches), len(w.order))
		}
		if w.numberOf(at("x"), "1") == first {
			t.Error("a place that was touched not long ago was forgotten")
		}
	})
}

func TestMadeOf(t *testing.T) {
	for file, want := range map[string]struct {
		home string
		turn int
		ok   bool
	}{
		"file\x00c:/a\x0012 5.0":                      {"c:/a", 0, true},
		"file\x00c:/a//7\x0012 5.0":                   {"c:/a", 7, true},
		"file\x00c:/d//12/e/f//7\x0012 5.0":           {"c:/d//12/e/f", 12, true},
		"file\x00c:/d//2/e//30/12\x0012 5.0":          {"c:/d//2/e//30/12", 30, true},
		"file\x00c:/a//7\x0012 5.0\x00again":          {"c:/a", 7, true},
		"file\x00c:/a//7\x0012 5.0\x00again\x00again": {"c:/a", 7, true},
		ownFile(fileOf("a", wire.File, "")):           {},
		ownFile("file\x00c:/a\x0012 5.0"):             {},
		"docs/a\x00ABCDEF":                            {},
		"folder\x00c:/a\x00":                          {},
		"":                                            {},
	} {
		if home, turn, ok := madeOf(file); home != want.home || turn != want.turn || ok != want.ok {
			t.Errorf("%q: got %q, %d, %t", file, home, turn, ok)
		}
	}
}
