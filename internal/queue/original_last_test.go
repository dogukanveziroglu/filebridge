package queue

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// hideOnce lets the server not show something for one request that looks at it, and shows it again before the next call of
// another kind.
func (b *bench) hideOnce(v *server, place, until string) {
	b.once("look c_1:"+plainPath(place), func() { v.relative = map[string]string{place: "nowhere"} })
	b.files.before(until, func() error {
		b.files.set(func() { v.relative = nil })
		return nil
	})
}

// Nobody could look at an original in the trash. Meanwhile, its folder is made anew at the old place, and something in that
// goes to the trash, too. Another try must not take that for something that has gone along with the original.
func TestOtherTryLeavesNewThingsAlone(t *testing.T) {
	for _, replaces := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, target := newBetween(t)
			moved, tries := false, 0
			b.files.before("after move c_1:docs", func() error {
				b.files.set(func() { moved = true })
				return nil
			})
			b.files.before("has c_2:in/docs", func() error {
				if moved && tries < 3 {
					tries++
					return errBadLuck
				}
				return nil
			})
			tr := b.finish(b.take("docs").ID)
			wantOriginals(t, "nobody could look", tr, 1, 0, 1)
			v.put("docs/diary", "the only copy of the old diary")
			if replaces {
				target.put("new/diary", "a new diary")
				b.finish(b.create(wire.Replace, at(there, "docs"), at(other, "new/diary")).ID)
			} else {
				b.finish(b.remove(at(there, "docs/diary")).ID)
			}
			old := b.entry("docs/diary")
			wantOriginals(t, "looked again", b.again(tr.ID), 1, 1, 0)
			if e := b.entry("docs/diary"); e.Place != old.Place || v.files[old.Place] == nil {
				t.Errorf("replaced %v: it is at %q, and the list has %q", replaces, old.Place, e.Place)
			}
			b.finish(b.empty().ID)
			b.clean(t)
		})
	}
}

// Files beside each other are compared with one list. Its server has no times in it, or cannot delete anything.
func TestWrittenFilesOfAMove(t *testing.T) {
	for _, server := range []string{"no times in lists", "nothing can be deleted", "usual"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.asksForTime, v.cannotErase = server == "no times in lists", server == "nothing can be deleted"
			v.put("y", "content of y")
			b.finish(b.take("x", "y").ID)
			b.files.set(func() {
				d := v.files[b.placeOf("x")]
				d.text, d.mtime = strings.ToUpper(d.text), d.mtime.Add(time.Hour) // of the same size
			})
			tr := b.finish(b.empty().ID)
			if e := b.entry("x"); !e.Unproven || e.Problem == nil || !strings.Contains(e.Problem.Message, `something in "x" may have been written after it was copied`) {
				t.Errorf("%s: got %+v, %+v", server, tr.Files, e.Problem)
			}
			if n := len(b.trash("")); (n == 2) != v.cannotErase {
				t.Errorf("%s: %d things are left", server, n)
			}
			if server != "nothing can be deleted" {
				b.finish(b.erase("x").ID) // by somebody who has read that
			}
			b.clean(t)
		})
	}
}

// A chosen thing was a link, which the server shows as what it leads to. From the trash, or because that has gone, it leads
// nowhere by now. The link itself has nothing to lose.
func TestLinkLeadsNowhereByNow(t *testing.T) {
	for _, path := range []string{"docs", "x"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.finish(b.take(path).ID)
			b.files.set(func() {
				place := b.placeOf(path)
				v.drop(place)
				v.others[place] = "link"
			})
			if tr := b.finish(b.empty().ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
				t.Errorf("%s: got %+v, and the list has %+v", path, tr.Files, b.trash(""))
			}
			b.clean(t)
		})
	}
}

// A program never stops writing into an original. Somebody who chooses it hears that twice, and then it goes.
func TestProgramGoesOnWriting(t *testing.T) {
	for _, path := range []string{"docs", "x"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.finish(b.take(path).ID)
			place, n := b.entry(path).Place, 0
			b.files.before("folder", func() error { // with every step
				n++
				b.files.set(func() {
					if path == "x" {
						v.files[place].text += "x"
					} else {
						v.files[place+"/a"].text += "a"
					}
				})
				return nil
			})
			for i, want := range []string{"may have been written after it was copied", `something writes into "` + path + `" again and again`} {
				it := b.eraseOne(b.entry(path).ID)
				if wantReason(t, path, it, wire.CodeChanged, ""); !strings.Contains(it.Error.Message, want) {
					t.Errorf("%s, try %d: %s", path, i, it.Error.Message)
				}
			}
			b.left("a script", 1)
			if it := b.eraseOne(b.entry(path).ID); it.State != wire.ItemDone || n < 3 {
				t.Errorf("%s: %+v after %d steps", path, it.Error, n)
			}
			b.clean(t)
		})
	}
}

// The target folder is inside of the original by another way, and something was written into a folder that is read before.
// Whoever reads only that would follow its advice, and delete the original with its copy in it.
func TestTargetInsideIsNamedFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.files.aliases = map[string]wire.Location{"c_3": at(there, "docs/sub")}
		b.once("commit", func() { v.put("docs/log", "new") })
		n := newTake("docs")
		n.Target = new(at("c_3", ""))
		tr := b.finish(b.request(n).ID)
		wantReason(t, "written before", b.failedOriginal(tr.ID), wire.CodeCannotMove, `the target folder is inside of "docs", by another way`)
	})
}

// While an erase finds out that a folder has got to the trash, it also finds out that an original is inside of it. That
// news has to be kept, or it would find it out again for ever.
func TestEraseFindsAnOriginalInside(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("home/docs/a", "a")
		b.finish(b.take("home/docs").ID)
		b.unanswered(true)
		b.finish(b.remove(at(there, "home")).ID)
		tr := b.erase("home")
		time.Sleep(time.Hour)
		tr = b.get(tr.ID)
		if tr.State != wire.TransferFinished {
			t.Fatalf("after an hour: %s", tr.State)
		}
		wantReason(t, "seen for the first time", one(t, b.items(tr.ID, "")), wire.CodeChanged, `"home" holds more than could be seen when it was chosen`)
		b.finish(b.erase("home").ID)
		b.clean(t)
	})
}

// The same if somebody has chosen both. The step of the inner one has ended before the news about the folder, so only that
// of the folder can look at it.
func TestEraseLooksAtAnOriginalThatItFinds(t *testing.T) {
	for _, isWritten := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.put("home/docs/a", "a")
			b.finish(b.take("home/docs").ID)
			if isWritten {
				v.put(b.entry("home/docs").Place+"/new", "new")
			}
			b.unanswered(true)
			b.finish(b.remove(at(there, "home")).ID)
			b.files.set(func() { v.down = errUnreachable })
			tr := b.erase("home", "home/docs")
			time.Sleep(time.Minute)
			b.mustWrite("UPDATE items SET state = 'failed', attempts = 9 WHERE state = 'queued' AND trash = (SELECT n FROM trash WHERE path = 'home/docs')")
			b.files.set(func() { v.down = nil })
			if _, err := b.Resume(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			if tr = b.get(tr.ID); tr.State != wire.TransferFinished {
				t.Fatalf("after an hour: %s", tr.State)
			}
			if isGone := len(b.trash("")) == 0; isGone == isWritten || b.hasFile("new") != isWritten {
				t.Errorf("written %v: the list has %q", isWritten, b.inTrash())
			}
		})
	}
}

// Something new is in an original that is in the trash of a deleted folder. The user has read that after the move, but
// nobody has told him yet that it goes with the folder. If the server does not show it just then, that is no reason to
// leave the question out.
func TestHiddenOriginalInsideIsNamedOnce(t *testing.T) {
	for _, hides := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.once("after move c_1:docs/sub", func() {
				for _, path := range slices.Collect(maps.Keys(v.folders)) {
					if isInTrash(path) && strings.HasSuffix(path, "/sub") {
						v.put(path+"/new", "new")
					}
				}
			})
			b.finish(b.take("docs/sub").ID)
			b.finish(b.remove(at(there, "docs")).ID)
			if hides {
				b.hideOnce(v, b.entry("docs/sub").Place, "erase")
			}
			it := b.eraseOne(b.entry("docs").ID)
			if wantReason(t, "chosen for the first time", it, wire.CodeChanged, ""); !b.hasFile("new") {
				t.Errorf("hidden %v: the only version was deleted without a word", hides)
			}
			if it := b.eraseOne(b.entry("docs").ID); it.State != wire.ItemDone {
				t.Errorf("hidden %v: chosen again: %+v", hides, it.Error)
			}
			b.clean(t)
		})
	}
}

// A key that may not see old versions has only hidden the original of a move. Whatever else is wrong with its entry afterwards, the next
// erase finds nothing there, and that is no proof that it has gone for good.
func TestHiddenOriginalStaysHidden(t *testing.T) {
	const path = "docs/a"
	for name, meanwhile := range map[string]func(t *testing.T, b *bench, v *server){
		"it is missing in a folder that goes too": func(t *testing.T, b *bench, _ *server) {
			b.finish(b.remove(at(there, "docs")).ID)
			wantReason(t, "the folder", b.eraseOne(b.entry("docs").ID), wire.CodeChanged, "nobody can say whether something was written into it")
		},
		"for a while, something else is at its place": func(t *testing.T, b *bench, v *server) {
			place := b.entry(path).Place
			b.files.set(func() { v.put(place, "something else") })
			wantReason(t, "something else", b.eraseOne(b.entry(path).ID), wire.CodeChanged, "may have been written after it was copied")
			b.files.set(func() { delete(v.files, place) })
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.finish(b.take(path).ID)
			b.files.set(func() { v.hides = true })
			wantReason(t, name, b.eraseOne(b.entry(path).ID), wire.CodeCannotErase, "")
			meanwhile(t, b, v)
			if it := b.eraseOne(b.entry(path).ID); it.State != wire.ItemFailed || it.Error.Code != wire.CodeCannotErase {
				t.Errorf("%s: got %s, %+v, and the list has %q, although the server has only hidden it", name, it.State, it.Error, b.inTrash())
			}
			b.clean(t)
		})
	}
}

// Nobody can see such a file. So whatever the list says about its place, it does not go when somebody takes off everything that is missing.
func TestHiddenFileIsNotMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.set(func() { b.files.servers[there].hides = true })
		for _, path := range []string{"hidden", "gone"} {
			b.files.set(func() { b.files.servers[there].put(path, "content") })
			b.finish(b.remove(at(there, path)).ID)
		}
		b.finish(b.erase("hidden").ID)
		missing := wire.ErrorPayload{Code: wire.CodePathNotFound, Message: "nothing can be seen at its place"}
		b.exec("UPDATE trash SET problem = "+theProblem("?"), packReason(&missing))
		got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true})
		if err != nil || got.Removed != 1 || got.Entries[0].Path != "gone" || b.entry("hidden").Problem == nil {
			t.Errorf("got %+v, %v, and the list has %q", got, err, b.inTrash())
		}
		b.clean(t)
	})
}

// Where nothing can be deleted, a single look that finds nothing does not say that something has gone.
func TestHiddenWhereNothingCanBeDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		place := b.entry("docs").Place
		v.put(place+"/new", "the only version")
		v.cannotErase = true
		b.hideOnce(v, place, "ask")
		b.finish(b.empty().ID)
		if e := b.entry("docs"); e.Problem == nil || e.Problem.Code != wire.CodeChanged {
			t.Errorf("got %+v", e.Problem)
		}
		if got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true}); err != nil || got.Removed != 0 {
			t.Errorf("got %+v, %v", got, err)
		}
		b.clean(t)
	})
}

// Nothing can be deleted there, and something new is in an original. Somebody looks at it and chooses it again. From then on,
// the list says what he can do, and not once more that he has to look.
func TestChosenAgainWhereNothingCanBeDeleted(t *testing.T) {
	for _, path := range []string{"docs", "x"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.finish(b.take(path).ID)
			b.files.set(func() {
				if place := b.placeOf(path); path == "x" {
					v.files[place].text = "changed"
				} else {
					v.put(place+"/new", "new")
				}
			})
			v.cannotErase = true
			for i, want := range []wire.Code{wire.CodeChanged, wire.CodeCannotErase} {
				b.eraseOne(b.entry(path).ID)
				if e := b.entry(path); e.Problem == nil || e.Problem.Code != want || e.Unproven != (want == wire.CodeChanged) {
					t.Errorf("%s, try %d: got %+v, %+v", path, i, e, e.Problem)
				}
			}
			b.clean(t)
		})
	}
}

// The engine ends while it deletes one of two originals. The next one asks what has gone, and the other one is away just
// then. Nobody has begun with that, so it keeps its entry until its own step looks at it.
func TestCrashBesideAnotherOriginal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("photos/1", "1")
		b.finish(b.take("docs", "photos").ID)
		photos := b.entry("photos").Place
		v.put(photos+"/new", "new")
		b.files.before("list c_1:"+plainPath(photos), func() error { time.Sleep(time.Hour); return nil })
		v.takes = time.Minute
		tr := b.erase("docs", "photos")
		time.Sleep(10 * time.Second)
		if n := b.count("SELECT count(*) FROM uploads WHERE step = 'erase'"); n != 1 {
			t.Fatalf("%d steps have begun", n)
		}
		asks := func(when, from, to string) { // the first answers can be that the server is still at work
			b.files.before(when, func() error {
				b.files.set(func() {
					if v.folders[from] {
						v.rename(from, to)
					}
				})
				return nil
			})
		}
		asks("ask", photos, "elsewhere")
		asks("after ask", "elsewhere", photos)
		b.crash()
		b.finish(tr.ID)
		if e := b.entry("photos"); e.ID == "" || !b.hasFile("new") {
			t.Errorf("the list has %q", b.inTrash())
		}
		b.clean(t)
	})
}

// A part of an original was deleted for good. Then an old restore is tried again, and says that it cannot come back. An
// erase of everything takes what is left all the same, as of every other folder.
func TestRestOfAnOriginalGoesWithTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		b.files.failing("move", 1, &Refused{Err: errBadLuck, Lasting: true})
		back := b.finish(b.restoreOne("docs").ID)
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("docs") + "/a": true} })
		b.finish(b.erase("docs").ID)
		b.again(back.ID)
		if e := b.entry("docs"); !e.Incomplete || e.Unproven || e.Problem == nil || e.Problem.Code != wire.CodeChanged {
			t.Errorf("got %+v, %+v", e, e.Problem)
		}
		b.files.set(func() { v.stuck = nil })
		b.finish(b.empty().ID)
		b.clean(t)
	})
}

// The rename of an original had no answer, and somebody else has taken the name of its copy. Another try makes a new copy,
// with another name. Then the list names that one.
func TestListNamesTheLastCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, target := newBetween(t)
		b.files.failing("move", 1, errBadLuck)
		b.once("move", func() { target.put("in/x", "a file of somebody else") })
		tr := b.finish(b.take("x").ID)
		tr = b.again(tr.ID)
		wantOriginals(t, "in the end", tr, 1, 1, 0)
		if e := b.entry("x"); e.MovedTo == nil || target.files[e.MovedTo.Path] == nil || target.files[e.MovedTo.Path].text != "content of x" {
			t.Errorf("the list says that the copy is at %+v", e.MovedTo)
		}
		b.clean(t)
	})
}

// The rename of an original had no answer. Before it is sent again, a copy is gone, so the user asks for that file once
// more. By now it is another one, and that does not get to the target. Then the server does the first rename after all. So
// the only version of the file is in the trash, and nobody may take it for one that was copied.
func TestFileIsNotCopiedOnceMore(t *testing.T) {
	for _, path := range []string{"docs", "x"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, target := newBetween(t)
			file, isSent := path, false
			if path == "docs" {
				file = "docs/a"
			}
			b.files.stray = func(Move) time.Duration {
				if isSent {
					return 0
				}
				isSent = true
				delete(target.files, "in/"+file)
				v.put(file, "the only one of this version")
				return time.Minute + retryPauses[0] // while the file is tried again
			}
			tr := b.take(path)
			time.Sleep(time.Minute)
			b.files.before("commit", func() error { return errBadLuck })
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			if e := b.entry(path); !e.Unproven || v.files[file] != nil {
				t.Errorf("%s: the list has %+v, %+v", path, e, e.Problem)
			}
			if _, err := b.EraseTrash(t.Context(), b.all(wire.TrashFilter{})); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("%s: an erase of everything: %v", path, err)
			}
			time.Sleep(time.Hour)
			if !b.hasFile("the only one of this version") {
				t.Errorf("%s: it is gone, and the move has %+v", path, b.get(tr.ID).Originals)
			}
		})
	}
}

// The rename of a file had no answer, and its copy has gone. The user changes the file and tries again. The new copy has
// the change, so the file can go.
func TestChangedAndCopiedOnceMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		b.files.failing("move", 1, errBadLuck)
		b.once("move", func() { delete(target.files, "in/x") })
		tr := b.finish(b.take("x").ID)
		v.put("x", "edited by the user")
		tr = b.again(tr.ID)
		wantOriginals(t, "in the end", tr, 1, 1, 0)
		if d := target.files["in/x"]; d == nil || d.text != "edited by the user" {
			t.Errorf("the target has %+v", d)
		}
		b.clean(t)
	})
}

// The target goes away together with an original. As long as the move waits for it, somebody can look for the original.
func TestWaitingMoveNamesItsOriginal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, target := newBetween(t)
		b.once("after move c_1:docs", func() { target.rename("in", "elsewhere") })
		tr := b.until(b.take("docs").ID, "waiting", isWaiting)
		if len(tr.Warnings) != 1 || !strings.HasPrefix(tr.Warnings[0], `It is not known yet whether "docs" got to the trash as it was copied.`) || !strings.Contains(tr.Warnings[0], `at its old place and at ".filebridge-trash/`) {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
		b.files.set(func() { target.rename("elsewhere", "in") })
		if tr = b.finish(tr.ID); len(tr.Warnings) != 0 {
			t.Errorf("at the end, the warnings are %q", tr.Warnings)
		}
		b.clean(t)
	})
}

// The server does not give an original away. The reason says that everything of it was copied, and what helps.
func TestOriginalCannotBeTakenAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.files.failing("move c_1:docs", 1, &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "permission denied"), Lasting: true})
		tr := b.finish(b.take("docs").ID)
		wantReason(t, "without rights", b.failedOriginal(tr.ID), wire.CodeRemoteDenied,
			`everything of "docs" was copied, but it cannot be taken away from there, so it stays where it is: permission denied. Change its rights, and try again`)
		wantOriginals(t, "with them", b.again(tr.ID), 1, 1, 0)
		b.clean(t)
	})
}

// What the reason of an original asks for was done, so it says that.
func TestReasonOfAnOriginalThatIsBack(t *testing.T) {
	for _, puts := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.once("after move c_1:docs", func() { v.put(v.atTrash("docs")+"/new", "new") })
			tr := b.finish(b.take("docs").ID)
			before := b.failedOriginal(tr.ID)
			if before.Trashed == nil || strings.Contains(before.Error.Message, "not in the trash") {
				t.Errorf("got %+v, %+v", before, before.Error)
			}
			if puts {
				b.finish(b.restoreOne("docs").ID)
			} else {
				b.eraseOne(b.entry("docs").ID)
				b.eraseOne(b.entry("docs").ID)
			}
			if it := b.failedOriginal(tr.ID); it.Trashed != nil || it.Error.Message != before.Error.Message+" (it is not in the trash any more)" {
				t.Errorf("put back %v: got %+v, %+v", puts, it, it.Error)
			}
			b.clean(t)
		})
	}
}

// Nobody knows whether an original has got to the trash. It counts by itself, because the text about the others must not
// say that it is there.
func TestUnclearOriginalCountsByItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.files.failing("move c_1:x", len(retryPauses)+1, errBadLuck)
		tr := b.finish(b.take("docs", "x").ID)
		if got := tr.Originals; got.Total != 2 || got.Done != 1 || got.Failed != 1 || got.Unclear != 1 || got.Bytes != *b.entry("docs").Size || tr.InTrash != 2 {
			t.Errorf("got %+v, %d in the trash", got, tr.InTrash)
		}
		if e := b.entry("x"); !e.Unclear || !e.Unproven {
			t.Errorf("got %+v", e)
		}
	})
}
