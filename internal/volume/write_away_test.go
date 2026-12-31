package volume

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// vim gives a file another name, writes a new one and deletes the old one. Here the old one came through the volume too, and the queue tells of
// the rename before the call for the program returns. The same with a second rename, and with a program that only knows the list.
func TestWriteBackupOfASavedFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.saves(program(1), "letter", "first")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"letter"})
		time.Sleep(time.Minute)
		vim := program(2)
		b.is("read", b.readsAs(vim, "letter"), "first")
		b.renames(vim, "letter", "letter.old", "")
		b.renames(vim, "letter.old", "letter~", "")
		b.is("read by its new name", b.readsAs(vim, "letter~"), "first")
		b.saves(vim, "letter", "second")
		b.removes(vim, "letter~", "")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"letter"})
		b.is("the trash", b.trash["letter~"], "first")
		b.is("the server", b.at("letter"), "second")
	})
}

// A program has a file open that somebody else has deleted at the server, and another one gives a file that it has just saved this name. Both
// the file and what was saved have to go there. The same for a file in a folder.
func TestWriteRenameToANameThatIsOnlyOpen(t *testing.T) {
	for _, inside := range []string{"", "/text"} {
		t.Run("the file"+inside, func(t *testing.T) { renameToAnOpenName(t, inside) })
	}
}

func renameToAnOpenName(t *testing.T, inside string) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		from, to := "draft", "report"
		old, now := from+inside, to+inside
		b.put(now, "the report")
		b.put(old, "the draft")
		office := b.mustOpen(program(1), now, toChange)
		b.coreServer.goes(to, false)
		time.Sleep(time.Minute)
		p := program(2)
		b.saves(p, old, "the draft with a new end")
		b.renames(p, from, to, "")
		b.is("the new name", b.readsAs(program(3), now), "the draft with a new end")
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at(now), "the draft with a new end")
		b.is("the server at the old name", b.at(old), "(nothing)")
		b.writes(office, "THE REPORT", 0) // which still has its own content
		b.closes(office)
		time.Sleep(changes.Settle)
		if sent := b.send(); len(sent) != 1 || b.at(sent[0]) != "THE REPORT" || sent[0] == now {
			t.Errorf("the open file was sent to %q", sent)
		}
		b.is("the server", b.at(now), "the draft with a new end")
	})
}

// If the server has the file at the name again, the list was only out of date, and that file goes to the trash as every other one.
func TestWriteRenameToANameThatIsThereAgain(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("report", "the report")
		b.put("draft", "the draft")
		office := b.mustOpen(program(1), "report", toChange)
		back := b.coreServer.goes("report", false)
		time.Sleep(time.Minute)
		b.names("")
		back()
		b.renames(program(2), "draft", "report", "")
		b.is("the server", b.at("report"), "the draft")
		b.is("the trash", b.trash["report"], "the report")
		b.writes(office, "THE", 0)
		b.closes(office)
		time.Sleep(changes.Settle)
		if sent := b.send(); len(sent) != 1 || sent[0] == "report" || b.at(sent[0]) != "THE report" {
			t.Errorf("the open file was sent to %q", sent)
		}
		b.is("the server", b.at("report"), "the draft")
	})
}

// The disk of this computer is slow, and the queue sends the file again before its rename has its turn. The rename stops that once more, or the
// server would have it under the old name.
func TestWriteRenameWhileItIsSentAgain(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		p := program(1)
		b.is("read", b.readsAs(p, "a.txt"), "old")
		b.saves(p, "a.txt", "new")
		b.coreServer.goes("a.txt", false)
		time.Sleep(changes.Settle)
		stops := 0
		b.stops = func(ctx context.Context) error {
			stops++
			return b.db.Write(ctx, func(tx *sql.Tx) error {
				some, err := changes.All(tx)
				if err != nil {
					return err
				}
				c, text := some[0], "DELETE FROM items WHERE change = ?"
				if stops == 1 {
					_, err = changes.Take(tx, c.N, c.Whole, time.Now())
					text = "INSERT INTO items (transfer, kind, source_connection, source_path, target_path, state, size, change) VALUES (1, 'file', 'spool', '', 'a.txt', 'copying', 3, ?)"
				} else {
					err = changes.Stopped(tx, c.N, time.Now())
				}
				_, execErr := tx.Exec(text, c.N)
				return cmp.Or(err, execErr)
			})
		}
		b.renames(p, "a.txt", "b.txt", "")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"b.txt"})
		b.is("stops", stops, 2)
	})
}

// The queue has just sent a version of a file whose own one was deleted at the server. A rename of that has to take the new one along.
func TestWriteRenameOfWhatWasSentMeanwhile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		p := program(1)
		b.is("read", b.readsAs(p, "a.txt"), "old")
		b.saves(p, "a.txt", "new")
		b.coreServer.goes("a.txt", false)
		time.Sleep(changes.Settle)
		b.stops = func(context.Context) error { b.send(); return nil } // a copy that is complete gets its name
		b.renames(p, "a.txt", "b.txt", "")
		b.is("read", b.readsAs(p, "b.txt"), "new")
		b.is("the server", b.at("b.txt"), "new")
		b.is("the server at the old name", b.at("a.txt"), "(nothing)")
		b.is("changes", b.rows(), []string(nil))
	})
}

// looksAs checks everything that programs hear of a file at its new name: a look, the list, and what the kernel asks about the number that
// it has taken along. was is the file as it was before.
func (b *writeBench) looksAs(when, path, text string, was Node) {
	b.coreBench.Helper()
	was.Path = path
	above, name := split(path)
	all, err := b.Writable.List(b.Context(), b.folder(above))
	i := slices.IndexFunc(all, func(n Named) bool { return n.Name == name })
	if err != nil || i < 0 {
		b.Fatalf("%s, the list: %v, %v", when, all, err)
	}
	for what, is := range map[string]Node{"a look": b.mustFind(path), "the list": all[i].Node, "its number": b.Writable.Now(was)} {
		if is.Size != int64(len(text)) || is.File != was.File || is.Version != was.Version {
			b.Errorf("%s, %s says %d bytes and %q of %q, and the server has %d and %q of %q", when, what, is.Size, is.Version, is.File, len(text), was.Version, was.File)
		}
	}
}

// A program gives a file another name while its new version is at the server and just gets the old one. The rename waits for that and takes it
// along. So programs see the new version, and not the size of the one before, and can go on with the file.
func TestWriteRenameWhileItGetsItsName(t *testing.T) {
	for _, before := range []string{"", "the text before"} {
		for _, isTold := range []bool{true, false} {
			t.Run(fmt.Sprintf("after %d bytes, told at once %v", len(before), isTold), func(t *testing.T) {
				writeTest(t, func(t *testing.T, b *writeBench) {
					b.put("docs/", "")
					p := program(1)
					b.saves(p, "a.txt", before)
					time.Sleep(changes.Settle)
					b.is("sent", b.send(), []string{"a.txt"})
					b.names("docs")
					b.saves(p, "a.txt", "ten bytes.")
					was := b.mustFind("a.txt")
					time.Sleep(changes.Settle)
					tells := func() {}
					b.arrives = func() {
						if tells = b.sendsUntold("a.txt"); isTold {
							tells()
						}
					}
					b.renames(p, "a.txt", "docs/b.txt", "")
					b.is("the server", b.at("docs/b.txt"), "ten bytes.")
					b.looksAs("after the rename", "docs/b.txt", "ten bytes.", was)
					tells()
					b.looksAs("when all is told", "docs/b.txt", "ten bytes.", was)
					b.is("read", b.readsAs(p, "docs/b.txt"), "ten bytes.")
					b.removes(p, "docs/b.txt", "")
				})
			})
		}
	}
}

// The next version of a file is due while a program gives the file another name. The queue sends it as soon as it may, which is not before the
// volume knows how the rename has ended: or that would take the version before for the newest.
func TestWriteRenameBeforeTheNextVersion(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/", "")
		p := program(1)
		b.saves(p, "a.txt", "")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.names("docs")
		b.saves(p, "a.txt", "ten bytes.")
		was := b.mustFind("a.txt")
		time.Sleep(changes.Settle)
		told := b.told
		b.told = func(news changes.News) {
			b.told = told
			told(news)
			if b.held == b.freed {
				b.send()
				time.Sleep(time.Millisecond)
			}
		}
		b.renames(p, "a.txt", "docs/b.txt", "")
		b.looksAs("after the rename", "docs/b.txt", "ten bytes.", was)
		b.send()
		b.looksAs("when it is sent", "docs/b.txt", "ten bytes.", was)
		b.is("the server", b.at("docs/b.txt"), "ten bytes.")
		b.is("nobody holds it", b.held, b.freed)
	})
}

// A program has made a file, and gives its folder another name when the file was sent. The kernel knows the number of the file from when that
// was empty, and can ask about it before anybody has looked at the folder again.
func TestWriteNumberAfterARenameOfTheFolder(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/", "")
		p := program(1)
		f := b.mustOpen(p, "docs/a.txt", toSave)
		was := f.Node()
		b.writes(f, "ten bytes.", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"docs/a.txt"})
		b.renames(p, "docs", "old", "")
		was.Path = "old/a.txt"
		b.is("the size", fmt.Sprint(b.Writable.Now(was).Size), "10")
	})
}

// A program changes a file, and another one gives it a new name. Then somebody puts the old version back under the old name, with its old time. For
// programs, two files with one number are one, and the system would show them the content of the wrong one.
func TestWriteNumberOfAFileThatIsThereAgain(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a", "old")
		f := b.mustOpen(program(7), "docs/a", Access{Write: true})
		b.writes(f, "new", 0)
		number := f.Node().File
		b.renames(program(8), "docs/a", "docs/b", "")
		b.set(func() { b.files["docs/a"] = new(*b.files["docs/b"]) })
		time.Sleep(time.Minute)
		a, moved := b.mustFind("docs/a"), b.mustFind("docs/b")
		if moved.File != number || a.File == number {
			t.Errorf("the file of the program has the number %q, and before it was %q; the other one has %q", moved.File, number, a.File)
		}
		b.is("the other file", b.readsAs(program(9), "docs/a"), "old")
		b.is("the file of the program", b.readsAs(program(9), "docs/b"), "new")
		b.closes(f)
	})
}

// Two files have one size and one time, as files from one archive can, and swap their names, or their folders do. Or one takes the name of the other
// one after that was deleted. If it got the number of that one too, the system would show the kept content of the wrong file, and what a program
// saves would go there.
func TestWriteNumbersOfFilesThatSwap(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p, packed := program(1), time.Date(1999, 1, 2, 3, 4, 5, 0, time.UTC)
		for _, path := range []string{"docs/a", "docs/b", "one/f", "gone/a", "gone/b"} {
			b.put(path, "in "+path[len(path)-1:]).mtime = &packed
		}
		b.put("two/f", "in g").mtime = &packed
		swap := func(one, two string) {
			b.renames(p, one, "t", "")
			b.renames(p, two, one, "")
			b.renames(p, "t", two, "")
		}
		time.Sleep(time.Minute)
		for _, pair := range []struct {
			one, two, texts string
			swap            func()
		}{
			{"docs/a", "docs/b", "in b, in a", func() { swap("docs/a", "docs/b") }},
			{"docs/a", "docs/b", "in a, in b", func() { swap("docs/a", "docs/b") }},
			{"one/f", "two/f", "in g, in f", func() { swap("one", "two") }},
		} {
			one, two := b.mustFind(pair.one), b.mustFind(pair.two)
			pair.swap()
			if one.File == b.mustFind(pair.one).File || two.File == b.mustFind(pair.two).File {
				t.Errorf("%s and %s have swapped their names, and one has the number of the other one", pair.one, pair.two)
			}
			b.is("the texts", b.readsAs(p, pair.one)+", "+b.readsAs(p, pair.two), pair.texts)
		}
		was := b.mustFind("gone/a").File
		b.removes(p, "gone/a", "")
		b.renames(p, "gone/b", "gone/a", "")
		if b.mustFind("gone/a").File == was {
			t.Error("a file has the number of the one that was deleted before")
		}
	})
}

// Somebody has opened files and read nothing yet, so the core has begun to fetch them. Then others with the same size and time take their places. What
// a program reads and changes from then on is what is there now, and not what the core has in store of the one before. And whoever has a file open goes
// on with that one, wherever it is.
func TestWriteAfterFilesHaveSwapped(t *testing.T) {
	p := program(1)
	swap := func(b *writeBench, one, two string) {
		b.renames(p, one, "t", "")
		b.renames(p, two, one, "")
		b.renames(p, "t", two, "")
	}
	for name, test := range map[string]struct {
		do   func(b *writeBench)
		a, b string // what is there afterwards
	}{
		"once":          {func(b *writeBench) { swap(b, "one/a", "two/a") }, "in b", "in a"},
		"twice":         {func(b *writeBench) { swap(b, "one/a", "two/a"); b.opensAll(p); swap(b, "one/a", "two/a") }, "in a", "in b"},
		"their folders": {func(b *writeBench) { swap(b, "one", "two") }, "in b", "in a"},
		"after a deletion": {func(b *writeBench) {
			b.removes(p, "one/a", "")
			b.renames(p, "two/a", "one/a", "")
			b.renames(p, "more/a", "two/a", "")
		}, "in b", "in c"},
		"somebody else does it": {func(b *writeBench) {
			b.set(func() { b.files["one/a"], b.files["two/a"] = b.files["two/a"], b.files["one/a"] })
		}, "in b", "in a"},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				packed := time.Date(1999, 1, 2, 3, 4, 5, 0, time.UTC)
				for path, text := range map[string]string{"one/a": "in a", "two/a": "in b", "more/a": "in c"} {
					b.put(path, text).mtime = &packed
				}
				time.Sleep(time.Minute)
				one, two := b.mustOpen(p, "one/a", toRead), b.mustOpen(p, "two/a", toRead)
				b.opensAll(p)
				test.do(b)
				if name != "somebody else does it" { // of which nobody hears so soon, so programs can still see what was there
					b.is("what programs read", b.readsAs(p, "one/a")+", "+b.readsAs(p, "two/a"), test.a+", "+test.b)
					time.Sleep(2 * time.Minute) // until nothing is in store any more, so it has to come from the server once more
					for f, want := range map[File]string{one: "in a", two: "in b"} {
						if got, err := b.all(f); got != want && !(name == "after a deletion" && f == one) { // which nobody has any more
							t.Errorf("an open file has %q, %v, want %q", got, err, want)
						}
					}
				}
				b.closes(one)
				b.closes(two)
				for path, text := range map[string]string{"one/a": test.a, "two/a": test.b} {
					f := b.mustOpen(p, path, Access{Write: true, Append: true})
					b.writes(f, " and more", 0)
					b.closes(f)
					time.Sleep(changes.Settle)
					b.send()
					b.is("the server, "+path, b.at(path), text+" and more")
				}
				b.common.mu.Lock()
				defer b.common.mu.Unlock()
				if n := len(b.common.begun); n != 0 {
					t.Errorf("%d files are open for the core, and all were closed", n)
				}
			})
		})
	}
}

// opensAll begins to read every file, as a program that finds the content in the memory of the system.
func (b *writeBench) opensAll(by Program) {
	b.coreBench.Helper()
	for _, path := range []string{"one/a", "two/a", "more/a"} {
		if n, err := b.find(path); err == nil && n.Kind == wire.File {
			b.closes(b.mustOpen(by, path, toRead))
		}
	}
}

// An editor replaces a file before the queue tells the core that the previous version has arrived.
// If the disk refuses the new version, the original keeps its number, also when its folder moves.
func TestWriteNumberAfterAFailedReplacement(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/", "")
		p := program(1)
		b.saves(p, "docs/a", "original")
		before := b.mustFind("docs/a")
		time.Sleep(changes.Settle)
		tell := b.sendsUntold("docs/a")
		f := b.mustOpen(p, "docs/a.new", toSave)
		b.writes(f, "new", 0)
		b.renames(p, "docs/a.new", "docs/a", "")
		tell()
		b.spool.Set(func(s *testspool.Spool) { s.Fail = func(call string, _ int64) error { return failOn(call, "write") } })
		if _, _, err := f.Write(t.Context(), []byte(" text"), 3); err == nil {
			t.Fatal("the disk accepted the write")
		}
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		f.Close()
		b.is("content after the failed write", b.readsAs(program(2), "docs/a"), "original")
		b.is("number after the failed write", b.mustFind("docs/a").File, before.File)
		b.renames(p, "docs", "old", "")
		b.is("number after the rename", b.mustFind("old/a").File, before.File)
	})
}

// The server does not say how long a file is, so that was found out by reading it. It can still be read when a program has given it another name
// or other permissions, and it is not empty.
func TestWriteAwayWithoutASize(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("page", "text").noSize = true
		p := program(1)
		b.is("read", b.readsAs(p, "page"), "text")
		for i, step := range []func(){
			func() { b.renames(p, "page", "leaf", "") },
			func() { b.renames(p, "leaf", "page", "") },
			func() { b.fails("chmod", b.Writable.SetMode(t.Context(), b.mustFind("page"), 0o600, p), "") },
		} {
			step()
			path := []string{"leaf", "page", "page"}[i]
			b.is("the size", fmt.Sprint(b.mustFind(path).Size), "4")
			f := b.mustOpen(p, path, toRead)
			f.Close()
			time.Sleep(time.Minute)
			b.is("read later", b.readsAs(p, path), "text")
		}
	})
}

// The queue tells late that a file was sent. Meanwhile a program has given the folder another name and has made a new one. That is empty.
func TestWriteLateNewsOfAnotherFolder(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/", "")
		p := program(1)
		b.saves(p, "docs/a.txt", "ten bytes.")
		time.Sleep(changes.Settle)
		tells := b.sendsUntold("docs/a.txt")
		time.Sleep(time.Millisecond)
		b.renames(p, "docs", "old", "")
		if _, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "docs", 0o755, p); err != nil {
			t.Fatal(err)
		}
		tells()
		b.names("docs")
		if n, err := b.find("docs/a.txt"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("the new folder has a file with %d bytes, %v", n.Size, err)
		}
		b.is("read in the old one", b.readsAs(p, "old/a.txt"), "ten bytes.")
	})
}

// The queue tells late that a file was deleted. Meanwhile the program has given its folder another name, and another folder has got the old one.
// The file of the same name in that is still there, and it is the same for programs as before.
func TestWriteLateNewsOfADeletionInAnotherFolder(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a.txt", "the old text")
		b.put("new/", "")
		p := program(1)
		b.saves(p, "new/a.txt", "ten bytes.")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"new/a.txt"})
		tells := b.tellsLate(func() { b.removes(p, "docs/a.txt", "") })
		time.Sleep(time.Millisecond)
		b.renames(p, "docs", "old", "")
		b.renames(p, "new", "docs", "")
		was := b.mustFind("docs/a.txt")
		time.Sleep(time.Millisecond)
		tells()
		b.looksAs("after the late news", "docs/a.txt", "ten bytes.", was)
		time.Sleep(5 * time.Minute)
		b.looksAs("later", "docs/a.txt", "ten bytes.", was)
		b.renames(p, "docs/a.txt", "docs/b.txt", "")
		b.is("the server", b.at("docs/b.txt"), "ten bytes.")
	})
}

// A program gives a folder another name, and the queue tells of it first, when the program is just about to write that down. The queue knows
// neither the time nor the permissions of the folder, but the program does. This needs a real clock, because that of synctest stands still
// while somebody waits for a lock.
func TestWriteRenameOfAFolderThatTheQueueTellsFirst(t *testing.T) {
	t.Parallel()
	b := &writeBench{coreBench: newCoreBench(t, "")}
	b.writeSteps = newWriteSteps(t, b.coreServer)
	b.Writable = b.volume("")
	b.coreBench.View = b.Writable
	defer b.common.Close()
	b.put("docs/", "").mode = 0o700
	b.names("")
	was, w := b.mustFind("docs"), b.common.writes
	b.told = func(news changes.News) {
		news.When = news.When.Add(-20 * time.Millisecond) // on Windows, the clock can stand still for so long that the step of the program would have the same time
		w.stepping.Lock()
		go func() {
			defer w.stepping.Unlock()
			for hasBegun := false; !hasBegun; time.Sleep(time.Millisecond) {
				w.mu.Lock()
				hasBegun = w.isFrom(news.Gone[0], news.When) // the program has noted the time of its step, and waits for its turn
				w.mu.Unlock()
			}
			if err := w.readsRows(context.Background(), &news, nil, news.Changes...); err != nil {
				t.Error(err)
			}
		}()
	}
	b.renames(program(1), "docs", "old", "")
	all, err := b.Writable.List(t.Context(), b.Writable.Root())
	if err != nil || len(all) != 1 {
		t.Fatalf("the list: %v, %v", all, err)
	}
	for what, is := range map[string]Node{"a look": b.mustFind("old"), "the list": all[0].Node} {
		if is.MTime == nil || !is.MTime.Equal(*was.MTime) || is.Mode != was.Mode {
			t.Errorf("%s says %v and %v after the rename, and before it was %v and %v", what, is.MTime, is.Mode, was.MTime, was.Mode)
		}
	}
}

// A program is about to save a file. Then another one gives the old one another name or deletes it. That is in the tables, and for a moment memory does
// not know it yet. What the first one saves just then has no base, or it would wait for a file that has gone.
func TestWriteWhereAFileHasJustGone(t *testing.T) {
	for _, isRename := range []bool{false, true} { // of the first one; otherwise it empties the file
		for _, isDeletion := range []bool{false, true} {
			t.Run(fmt.Sprintf("rename=%v deletion=%v", isRename, isDeletion), inBubble(func(t *testing.T) {
				b := newWriteBench(t)
				b.put("docs/a.txt", "old")
				p, told := program(1), b.told
				if isRename {
					b.saves(p, "docs/new", "text")
				}
				folder, is := b.mustFind("docs"), b.mustFind("docs/a.txt")
				hasGone, mayTell, ended := make(chan bool), make(chan bool), make(chan error, 2)
				b.writeSteps.set(func() {
					b.told = func(news changes.News) {
						hasGone <- true
						<-mayTell
						told(news)
					}
					b.asked = func() { // the last question of the first one, which has seen the old file
						go func() {
							if isDeletion {
								b.removes(program(2), "docs/a.txt", "")
							} else {
								b.renames(program(2), "docs/a.txt", "docs/b.txt", "")
							}
						}()
						<-hasGone
					}
				})
				go func() {
					if isRename {
						ended <- b.Writable.Rename(t.Context(), folder, "new", folder, "a.txt", false, p)
						return
					}
					f, err := b.Writable.OpenFor(t.Context(), is, toSave, p)
					if err == nil {
						f.Close()
					}
					ended <- err
				}()
				time.Sleep(time.Second)
				close(mayTell)
				if err := <-ended; isRename && err != nil || !isRename && !isCode(err, wire.CodePathNotFound) {
					t.Errorf("the first one hears %v", err)
				}
				time.Sleep(time.Second)
				err := b.db.Read(t.Context(), func(tx *sql.Tx) error {
					all, err := changes.All(tx)
					for _, c := range all {
						if c.Base != nil {
							t.Errorf("the change at %s waits for %+v", c.At.Path, c.Base)
						}
					}
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}))
		}
	}
}

// A program lists a folder or looks at a file in it. The list is there, and on a slow disk it takes a while to read what we have sent into the folder.
// Meanwhile the folder gets another name, and all that programs have saved in it goes along. The old list without that would show the files of before.
func TestWriteListOfAFolderThatHasJustGone(t *testing.T) {
	for _, isLook := range []bool{false, true} {
		t.Run(fmt.Sprintf("look=%v", isLook), inBubble(func(t *testing.T) {
			b := newWriteBench(t)
			b.put("docs/a.txt", "old")
			b.names("docs")
			time.Sleep(time.Millisecond)
			folder, at, w := b.mustFind("docs"), wire.Location{Connection: "c_1", Path: "docs"}, b.common.writes
			w.mu.Lock()
			delete(w.sent, at) // as after each step with something in it
			w.sendings++
			w.mu.Unlock()
			free, ended := make(chan bool), make(chan error, 1)
			for range 100 { // more than can read at once
				go b.db.Read(t.Context(), func(*sql.Tx) error { <-free; return nil })
			}
			synctest.Wait()
			go func() {
				var err error
				if isLook {
					_, err = b.Writable.Look(t.Context(), folder, "a.txt")
				} else {
					_, err = b.Writable.List(t.Context(), folder)
				}
				ended <- err
			}()
			synctest.Wait()
			b.set(func() {
				files := b.coreServer.files
				files["old"], files["old/a.txt"] = files["docs"], files["docs/a.txt"]
				delete(files, "docs")
				delete(files, "docs/a.txt")
			})
			w.mu.Lock()
			w.forgetsBelow(at, true, time.Now())
			w.mu.Unlock()
			close(free)
			if err := <-ended; !isCode(err, wire.CodePathNotFound) {
				t.Errorf("the folder has another name, and the answer is %v", err)
			}
		}))
	}
}

// The queue has sent a file, and on a slow disk it takes a while until memory has the row of it. Meanwhile a program has deleted the file.
func TestWriteRowThatComesLate(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.saves(program(1), "a.txt", "ten bytes.")
		time.Sleep(changes.Settle)
		w, at, told := b.common.writes, wire.Location{Connection: "c_1", Path: "a.txt"}, b.told
		n := w.places[at].row.N
		var late []changes.News
		b.told = func(news changes.News) { late = append(late, news) }
		b.is("sent", b.send(), []string{"a.txt"})
		var rows []*rowNow
		err := b.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
			rows, err = statesOf(tx, []int64{n})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
		if err := b.Trash(t.Context(), "v_1", changes.Thing{At: at, Seen: new(entryOf(*rows[0].Base)), Change: n, Sent: rows[0].Base.Version}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
		w.mu.Lock()
		w.knows(rows, false)
		w.mu.Unlock()
		for _, news := range late {
			told(news)
		}
		if n, err := b.find("a.txt"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("the file is there again with %d bytes, %v", n.Size, err)
		}
	})
}

// Somebody else has saved a file after the queue has sent it, and a list shows that. Then the volume hears of the sending, which is older.
func TestWriteLateNewsOfAnOlderVersion(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.saves(program(1), "a.txt", "ours")
		time.Sleep(changes.Settle)
		tells := b.sendsUntold("a.txt")
		time.Sleep(time.Minute)
		b.put("a.txt", "of somebody else")
		time.Sleep(time.Minute)
		b.names("")
		time.Sleep(time.Millisecond)
		tells()
		b.is("the size", fmt.Sprint(b.mustFind("a.txt").Size), "16")
	})
}

// The queue sends a new file less than a millisecond after a list was asked for. The tables only know the millisecond, but the file is not in
// that list, and it is there.
func TestWriteSentRightAfterAList(t *testing.T) {
	for _, isTold := range []bool{true, false} { // or somebody has read it in the table before the queue tells of it
		t.Run(fmt.Sprintf("told=%v", isTold), inBubble(func(t *testing.T) {
			b := newWriteBench(t)
			b.saves(program(1), "a.txt", "ten bytes.")
			time.Sleep(time.Until(time.Now().Truncate(time.Hour).Add(time.Hour + 500*time.Microsecond)))
			b.names("")
			time.Sleep(300 * time.Microsecond)
			if told := b.told; !isTold {
				b.told = func(news changes.News) { told(changes.News{Changes: news.Changes}) }
			}
			b.is("sent", b.send(), []string{"a.txt"})
			if all, err := b.names(""); len(all) != 1 || err != nil {
				t.Errorf("the list has %v, %v", all, err)
			}
		}))
	}
}

// The queue has given a file another name, or the folder above it, and before it tells of that, the core hears of something older about the version of a
// program that has gone along. The older version that the server has is not at the old name for this moment.
func TestOlderNewsDuringARename(t *testing.T) {
	for name, c := range map[string]struct{ from, to, now string }{
		"a file":   {"docs/a.txt", "docs/b.txt", "docs/b.txt"},
		"a folder": {"docs", "more", "more/a.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				p := program(1)
				b.put("docs/a.txt", "old")
				b.saves(p, "docs/a.txt", "old and new")
				b.is("the file", b.readsAs(p, "docs/a.txt"), "old and new")
				told, hasLooked := b.writeSteps.told, false
				b.writeSteps.set(func() {
					b.writeSteps.told = func(news changes.News) {
						if len(news.Gone) > 0 && !hasLooked {
							hasLooked = true
							told(changes.News{Changes: news.Changes})
							if got, err := b.content("docs/a.txt"); err != nil || got != "old and new" {
								t.Errorf("before the news of the rename, the old name has %q, %v", got, err)
							}
						}
						told(news)
					}
				})
				b.writeSteps.isExact = true
				b.renames(p, c.from, c.to, "")
				b.is("somebody has looked", hasLooked, true)
				b.is("at the new name", b.readsAs(p, c.now), "old and new")
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{c.now})
				b.is("the server", b.at(c.now), "old and new")
			})
		})
	}
}

// A version of a file gets its name while a program waits to rename the file, and the next one is waiting already. Until the rename is over, the queue may
// not begin with that, or it would go to the old name, and the program would have an error if that is there before it looks again.
func TestRenameBetweenTwoVersions(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.put("docs/a.txt", "old")
		b.saves(p, "docs/a.txt", "one")
		f := b.mustOpen(program(2), "docs/a.txt", toSave)
		b.writes(f, "two", 0)
		time.Sleep(2 * time.Minute) // after one, the queue does not wait for the next version any more
		stops, lets, isOver := 0, 0, false
		b.stops = func(context.Context) error {
			if stops++; stops == 1 {
				b.is("sent first", b.send(), []string{"docs/a.txt"})
				b.closes(f)
			}
			return nil
		}
		b.lets = func() {
			if lets++; !isOver && b.at("docs/a.txt") != "(nothing)" {
				t.Error("the queue can send the next version to the old name")
			}
		}
		b.renames(p, "docs/a.txt", "docs/b.txt", "")
		isOver = true
		b.is("the times that the program has looked", stops, 2)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"docs/b.txt"})
		b.is("the server", b.at("docs/b.txt"), "two")
		b.is("the server at the old name", b.at("docs/a.txt"), "(nothing)")
		if lets == 0 {
			t.Error("nothing was held back")
		}
	})
}
