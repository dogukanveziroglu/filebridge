package queue

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about originals that are looked at once more: because nobody knows what has become of them, or because the
// user tries again.

// loseAnswer lets the server do the next rename whose name begins with call, changes something, and gives no answer.
func (b *bench) loseAnswer(call string, do func()) {
	isDone := false
	b.files.before("after "+call, func() error {
		b.files.mu.Lock()
		defer b.files.mu.Unlock()
		if isDone {
			return nil
		}
		isDone = true
		do()
		return errBadLuck
	})
}

// A program puts a link to a new version in the place of a file that was copied. On this computer a list shows links, so
// that is something new, also through a connection of the user. Where a list shows what a link leads to, a link that can be
// seen leads nowhere, and has nothing to lose.
func TestFileIsReplacedByALink(t *testing.T) {
	replace := func(v *server, path string) {
		delete(v.files, path)
		v.others[path] = "link"
	}
	for _, connection := range []string{here, "c_home", "c_follows"} {
		isNew := connection != "c_follows"
		begin := func(t *testing.T) (*bench, *server, wire.NewTransfer) {
			b, _, _ := newBetween(t)
			v := b.files.servers[here]
			v.mount = "/"
			v.put("x", "content of x")
			v.names.ListsLinks = isNew
			b.files.aliases = map[string]wire.Location{"c_home": at(here, ""), "c_follows": at(here, "")}
			n := newTake()
			n.Sources = wire.Sources(at(connection, "x"))
			return b, v, n
		}
		done := map[bool]int64{true: 0, false: 1}[isNew]

		synctest.Test(t, func(t *testing.T) {
			b, v, n := begin(t)
			b.once("after commit c_2:in/x", func() { replace(v, "x") })
			tr := b.finish(b.request(n).ID)
			wantOriginals(t, connection+", before the rename", tr, 1, done, 1-done)
			if isNew {
				wantReason(t, connection, b.failedOriginal(tr.ID), wire.CodeChanged, `x" was changed since it was copied`)
			}
			if got := v.others["x"]; (got == "link") != isNew {
				t.Errorf("%s: at its old place is %q", connection, got)
			}
			b.clean(t)
		})
		synctest.Test(t, func(t *testing.T) {
			b, v, n := begin(t)
			b.once("after move local:x", func() { replace(v, v.atTrash("x")) })
			tr := b.finish(b.request(n).ID)
			wantOriginals(t, connection+", at the last moment", tr, 1, done, 1-done)
			if e := b.trash("")[0]; e.Unproven != isNew {
				t.Errorf("%s: got %+v, %+v", connection, e, e.Problem)
			}
			b.clean(t)
		})
		synctest.Test(t, func(t *testing.T) {
			b, v, n := begin(t)
			b.finish(b.request(n).ID)
			b.files.set(func() { replace(v, v.atTrash("x")) })
			it := one(t, b.items(b.finish(b.empty().ID).ID, ""))
			if isNew {
				wantReason(t, connection+", in the trash", it, wire.CodeChanged, "may have been written after it was copied")
			} else if it.State != wire.ItemDone {
				t.Errorf("%s, in the trash: got %+v", connection, it.Error)
			}
			b.clean(t)
		})
		synctest.Test(t, func(t *testing.T) { // the file has gone, and the link is at its old place
			if !isNew {
				return // nobody can tell the link from the file that was there
			}
			b, v, n := begin(t)
			b.loseAnswer("move local:x", func() { v.others["x"] = "link" })
			tr := b.finish(b.request(n).ID)
			wantOriginals(t, connection+", without an answer", tr, 1, 1, 0)
			if e := b.trash("")[0]; e.Unproven || e.Unclear || v.others["x"] == "" {
				t.Errorf("%s: got %+v, %+v", connection, e, e.Problem)
			}
			b.clean(t)
		})
	}
}

// Nobody knows whether an original has gone, and another try has not come so far that it asks. Whoever puts it back then
// finds out that it has never left.
func TestPutBackAfterAnotherTry(t *testing.T) {
	for name, end := range map[string]func(b *bench, target *server, id string){
		"cancelled while it copies": func(b *bench, _ *server, id string) {
			b.files.before("upload c_2:in/docs/a", func() error { time.Sleep(time.Hour); return nil })
			if _, err := b.Retry(b.t.Context(), id); err != nil {
				b.t.Fatal(err)
			}
			time.Sleep(10 * time.Second)
			if _, err := b.Cancel(b.t.Context(), id); err != nil {
				b.t.Fatal(err)
			}
		},
		"cancelled before the first look": func(b *bench, _ *server, id string) {
			b.files.before("look c_2:in/p", func() error { time.Sleep(time.Hour); return nil }) // which takes all places for originals
			if _, err := b.Retry(b.t.Context(), id); err != nil {
				b.t.Fatal(err)
			}
			time.Sleep(10 * time.Second)
			if n := b.count("SELECT count(*) FROM items WHERE state = 'queued' AND source_path = 'x'"); n != 1 {
				b.t.Fatalf("%d originals are free", n)
			}
			if _, err := b.Cancel(b.t.Context(), id); err != nil {
				b.t.Fatal(err)
			}
		},
		"its copy has failed": func(b *bench, target *server, id string) {
			b.files.set(func() { delete(target.files, "in/x") })
			b.mustWrite("UPDATE items SET state = 'failed' WHERE place = 0 AND source_path = 'x'")
			b.files.before("upload c_2:in/x", func() error { return errBadLuck })
			b.again(id)
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, target := newBetween(t)
			b.files.failing("move c_1:x", len(retryPauses)+1, errBadLuck)
			b.files.failing("upload c_2:in/docs/a", 3, errBadLuck)
			b.files.failing("move c_1:p", 3*workers, &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")})
			paths := []string{"docs"}
			for i := range workers {
				paths = append(paths, fmt.Sprint("p", i))
				v.put(paths[i+1], "p")
			}
			tr := b.finish(b.take(append(paths, "x")...).ID)
			if e := b.entry("x"); !e.Unclear {
				t.Fatalf("%s: got %+v", name, e)
			}
			end(b, target, tr.ID)
			time.Sleep(2 * time.Hour)
			back := b.finish(b.restoreOne("x").ID)
			if want := []string{`"x" is still at its old place, so there was nothing to put back.`}; back.Files.Done != 1 || !slices.Equal(back.Warnings, want) {
				t.Errorf("%s: got %+v, %q, %v", name, back.Files, back.Warnings, b.reasons(back.ID, wire.ItemFailed))
			}
			if v.files["x"] == nil || slices.Contains(b.inTrash(), "x") {
				t.Errorf("%s: the list has %q", name, b.inTrash())
			}
			b.clean(t)
		})
	}
}

// The rename of an original was done, its answer was lost, and a program makes the folder anew. The user reads that there is
// something at both places. Another try looks at what is at the old place, as for a delete, and says what is new there. When
// that has gone, the next one finds the original in the trash.
func TestOtherTryWithSomethingAtBothPlaces(t *testing.T) {
	for _, piecewise := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.piecewise = piecewise
			b.loseAnswer("move c_1:docs", func() { v.put("docs/log", "a new log") })
			tr := b.finish(b.take("docs").ID)
			wantReason(t, "at first", b.failedOriginal(tr.ID), wire.CodeRemoteError, "there is something at both places")
			for try := range 3 {
				tr = b.again(tr.ID)
				wantOriginals(t, fmt.Sprint("try ", try), tr, 1, 0, 1)
				wantReason(t, fmt.Sprint("try ", try), b.failedOriginal(tr.ID), wire.CodeChanged, `"docs/log" is new, or was changed, since "docs" was copied`)
			}
			if v.files["docs/log"] == nil || len(b.trash("")) != 1 {
				t.Errorf("the list has %q", b.inTrash())
			}
			b.files.set(func() { v.drop("docs") })
			tr = b.again(tr.ID)
			wantOriginals(t, "in the end", tr, 1, 1, 0)
			if e := b.entry("docs"); e.Unclear || e.Unproven || e.Problem != nil {
				t.Errorf("got %+v, %+v", e, e.Problem)
			}
			b.finish(b.empty().ID)
			b.clean(t)
		})
	}
	// Somebody has put the same things there again. They go too, beside the first ones, and the list has both.
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		x := *v.files["x"]
		b.loseAnswer("move c_1:x", func() { v.files["x"] = &x })
		tr := b.finish(b.take("x", "docs").ID)
		wantReason(t, "a file", b.failedOriginal(tr.ID), wire.CodeRemoteError, "there is something at both places")
		b.files.set(func() { delete(target.files, "in/x") })
		tr = b.again(tr.ID)
		wantReason(t, "a file without its copy", b.failedOriginal(tr.ID), wire.CodeNotCopied, `so "x" stays where it is. To copy it once more, try again`)
		tr = b.again(tr.ID)
		wantOriginals(t, "a file, in the end", tr, 2, 2, 0)
		if all := b.trash(""); len(all) != 3 || slices.ContainsFunc(all, func(e wire.TrashEntry) bool { return e.Unclear }) || len(b.outside(there)) != 0 {
			t.Errorf("the list has %+v", all)
		}
		b.clean(t)
	})
	// The server refuses that one, and says that another try can help. What is in the trash is no reason against it.
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		x := *v.files["x"]
		b.loseAnswer("move c_1:x", func() { v.files["x"] = &x })
		tr := b.finish(b.take("x").ID)
		b.files.refuse = func(Move) error { return &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")} }
		tr = b.again(tr.ID)
		wantReason(t, "refused", b.failedOriginal(tr.ID), wire.CodeInUse, `everything of "x" was copied, but it cannot be taken away from there`)
		b.files.set(func() { b.files.refuse = nil })
		wantOriginals(t, "after a refusal", b.again(tr.ID), 1, 1, 0)
		b.finish(b.putBack(tr.ID).ID)
		b.clean(t)
	})
	// The user stops that try while it looks. The next one still knows what to ask.
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.loseAnswer("move c_1:docs", func() { v.put("docs/log", "a new log") })
		tr := b.finish(b.take("docs").ID)
		b.files.before("list c_1:docs", func() error { time.Sleep(time.Minute); return nil })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second)
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		b.files.set(func() { v.drop("docs") })
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		wantOriginals(t, "after a pause", b.finish(tr.ID), 1, 1, 0)
		b.clean(t)
	})
}

// wantSize makes sure that the list and the transfer have the size of the only original. As long as nobody knows where that is,
// it is at its old place here.
func (b *bench) wantSize(what string, tr wire.Transfer, path string) {
	b.t.Helper()
	e, size := b.entry(path), int64(0)
	place := e.Place
	if e.Unclear {
		place = path
	}
	b.files.set(func() {
		for at, d := range b.files.servers[there].files {
			if within(at, place, false) {
				size += int64(len(d.text))
			}
		}
	})
	if e.Size == nil || *e.Size != size || tr.Originals.Bytes != size && !e.Unclear {
		b.t.Errorf("%s: %q has %d bytes, the list has %+v, and the transfer %+v", what, path, size, e, tr.Originals)
	}
}

// The user has changed a file after its rename had no answer, and it was copied once more. The list has the numbers of what
// went, and an erase finds that nothing was written into it.
func TestSizeOfWhatWasCopiedOnceMore(t *testing.T) {
	for _, path := range []string{"x", "docs"} {
		file := map[string]string{"x": "x", "docs": "docs/a"}[path]
		begin := func(t *testing.T) (*bench, *server, wire.Transfer) {
			b, v, target := newBetween(t)
			b.files.failing("move", 1, errBadLuck)
			b.once("move", func() { delete(target.files, "in/"+file) })
			tr := b.finish(b.take(path).ID)
			v.put(file, "edited by the user, and longer than before")
			return b, v, tr
		}
		synctest.Test(t, func(t *testing.T) {
			b, _, tr := begin(t)
			tr = b.again(tr.ID)
			wantOriginals(t, path, tr, 1, 1, 0)
			b.wantSize(path, tr, path)
			if tr := b.finish(b.empty().ID); tr.Files.Done != 1 {
				t.Errorf("%s: %v", path, b.reasons(tr.ID, wire.ItemFailed))
			}
			b.clean(t)
		})
		synctest.Test(t, func(t *testing.T) { // nobody can look at it there
			b, _, tr := begin(t)
			b.files.before("look c_1:.filebridge-trash/op/", func() error { return errBadLuck })
			tr = b.again(tr.ID)
			wantOriginals(t, path+", without a look", tr, 1, 0, 1)
			b.wantSize(path+", without a look", tr, path)
		})
		synctest.Test(t, func(t *testing.T) { // the second rename has no answer either
			b, _, tr := begin(t)
			isAsked := false // the first request asks where it is
			b.files.before("move", func() error {
				if isAsked {
					return errBadLuck
				}
				isAsked = true
				return nil
			})
			tr = b.again(tr.ID)
			if e := b.entry(path); !e.Unclear {
				t.Fatalf("%s: got %+v", path, e)
			}
			b.wantSize(path+", without an answer", tr, path)
		})
	}
	// The engine ends right after the second rename, and a program makes a new file at the old place.
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		b.files.failing("move", 1, errBadLuck)
		b.once("move", func() { delete(target.files, "in/x") })
		tr := b.finish(b.take("x").ID)
		v.put("x", "edited by the user, and longer than before")
		crashed := make(chan bool, 1)
		b.files.before("after move c_1:x", func() error {
			b.files.set(func() {
				if v.files["x"] == nil { // and not only after the question where it is
					v.put("x", "a new file")
					b.files.dead = true
					crashed <- true
				}
			})
			return nil
		})
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		<-crashed
		b.crash()
		tr = b.finish(tr.ID)
		wantOriginals(t, "after a crash", tr, 1, 1, 0)
		b.wantSize("after a crash", tr, "x")
		b.clean(t)
	})
}

// Somebody deletes a file while its folder goes to the trash. The target has it, so all is well. Or somebody writes into a file
// just then. The list has the size of what is there.
func TestSizeOfWhatIsInTheTrash(t *testing.T) {
	for path, done := range map[string]int64{"docs": 1, "x": 0} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.once("after move c_1:"+path, func() {
				if path == "x" {
					v.put(v.atTrash("x"), "written at the last moment")
				} else {
					delete(v.files, v.atTrash("docs")+"/a")
				}
			})
			tr := b.finish(b.take(path).ID)
			wantOriginals(t, path, tr, 1, done, 1-done)
			b.wantSize(path, tr, path)
			b.clean(t)
		})
	}
}

// At the target there is a folder of somebody else with the name of the original. After the last look too, nobody may be told
// to copy into that.
func TestWayOutAfterTheLastLook(t *testing.T) {
	for _, isTaken := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, v, target := newBetween(t)
			if isTaken {
				target.put("in/docs/a", "of somebody else")
			}
			b.once("after move c_1:docs", func() { v.put(v.atTrash("docs")+"/new", "new") })
			tr := b.finish(b.take("docs").ID)
			it := b.failedOriginal(tr.ID)
			wantReason(t, "docs", it, wire.CodeChanged, `"docs/new" was written at the last moment, and the target does not have that. Put "docs" back, and copy it`)
			if names := strings.Contains(it.Error.Message, "--update"); names == isTaken {
				t.Errorf("the name is taken: %v, and the reason is %q", isTaken, it.Error.Message)
			}
			b.clean(t)
		})
	}
}

// Renames without an answer do not count for the last look: that has its own tries, also if the engine ends in between.
func TestLastLookHasItsOwnTries(t *testing.T) {
	for lost := range len(retryPauses) + 1 {
		for _, isCrash := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b, v, _ := newBetween(t)
				crashed := make(chan bool, 1)
				isMoved, crashes, fails := false, isCrash, true
				b.files.failing("move c_1:docs", lost, errBadLuck)
				b.files.before("after move c_1:docs", func() error { // also after the question where it is
					b.files.set(func() { isMoved = v.files["docs/a"] == nil })
					return nil
				})
				b.files.before("has c_2:in/docs", func() error {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					switch {
					case !isMoved:
					case crashes:
						crashes, b.files.dead = false, true
						crashed <- true
					case fails:
						fails = false
						return errBadLuck
					}
					return nil
				})
				tr := b.take("docs")
				if isCrash {
					<-crashed
					b.crash()
				}
				tr = b.finish(tr.ID)
				wantOriginals(t, fmt.Sprintf("%d lost, crash %v", lost, isCrash), tr, 1, 1, 0)
				if fails {
					t.Error("nobody has looked at the copy")
				}
				b.clean(t)
			})
		}
	}
}

// The reason of an original says that it is not in the trash any more only if it was there.
func TestHintAboutTheTrash(t *testing.T) {
	const hint = " (it is not in the trash any more)"
	synctest.Test(t, func(t *testing.T) { // it is put back, and stays there
		b, v, _ := newBetween(t)
		b.once("after move c_1:docs", func() { v.put(v.atTrash("docs")+"/new", "new") })
		tr := b.finish(b.take("docs").ID)
		b.finish(b.restoreOne("docs").ID)
		if it := b.failedOriginal(tr.ID); !strings.HasSuffix(it.Error.Message, hint) {
			t.Errorf("put back: %q", it.Error.Message)
		}
		b.again(tr.ID)
		it := b.failedOriginal(tr.ID)
		wantReason(t, "tried again", it, wire.CodeChanged, `"docs/new" is new, or was changed, since "docs" was copied, so "docs" stays where it is`)
		if strings.Contains(it.Error.Message, hint) {
			t.Errorf("tried again: %q", it.Error.Message)
		}
		b.clean(t)
	})
	synctest.Test(t, func(t *testing.T) { // another try has found it in the trash of a folder with a new name
		b, v, _ := newBetween(t)
		v.put("home/docs/a", "a")
		b.unanswered(true)
		tr := b.finish(b.take("home/docs").ID)
		b.rename("home", "house")
		b.again(tr.ID)
		if it := b.failedOriginal(tr.ID); it.Trashed == nil || strings.Contains(it.Error.Message, hint) {
			t.Errorf("in the trash: %+v, %+v", it, it.Error)
		}
		b.finish(b.restoreOne("house/docs").ID)
		if it := b.failedOriginal(tr.ID); it.Trashed != nil || !strings.HasSuffix(it.Error.Message, hint) {
			t.Errorf("put back: %+v, %+v", it, it.Error)
		}
		b.clean(t)
	})
}

// The server does not show an original for one request. The last look has seen it, so nobody reads that it cannot be seen.
func TestSeenByTheLastLook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		moves := 0
		b.files.failing("after move c_1:docs", 1, errBadLuck)
		b.files.before("move c_1:docs", func() error {
			b.files.set(func() {
				if moves++; moves == 2 {
					v.relative = map[string]string{v.atTrash("docs"): "nowhere"}
				}
			})
			return nil
		})
		b.files.before("has c_2:in/docs", func() error { b.files.set(func() { v.relative = nil }); return nil })
		tr := b.finish(b.take("docs").ID)
		wantOriginals(t, "seen", tr, 1, 1, 0)
		if e := b.entry("docs"); len(tr.Warnings) != 0 || e.Unproven || e.Problem != nil || moves < 2 {
			t.Errorf("after %d requests: the warnings are %q, and the list has %+v", moves, tr.Warnings, e)
		}
		b.clean(t)
	})
}

// Nobody could look at an original in the trash at first. The second look counts only what went along with it, and says it
// once.
func TestSecondLookCountsWhatWentAlong(t *testing.T) {
	for _, hasOld := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			var want []string
			if hasOld {
				v.put("docs/old", "old")
				b.finish(b.remove(at(there, "docs/old")).ID)
				want = []string{`"docs" went to the trash with 1 thing in it that was there already. It was not copied.`}
			}
			isMoved, tries := false, 0
			b.once("after move c_1:docs", func() { isMoved = true })
			b.files.before("has c_2:in/docs", func() error {
				if isMoved && tries < 3 {
					tries++
					return errBadLuck
				}
				return nil
			})
			tr := b.finish(b.take("docs").ID)
			wantOriginals(t, "at first", tr, 1, 0, 1)
			v.put("docs/diary", "a diary in the new folder")
			b.finish(b.remove(at(there, "docs/diary")).ID)
			tr = b.again(tr.ID)
			wantOriginals(t, "again", tr, 1, 1, 0)
			if !slices.Equal(tr.Warnings, want) {
				t.Errorf("the warnings are %q", tr.Warnings)
			}
			b.clean(t)
		})
	}
}

// As long as nobody knows whether an original has gone, its reason does not say that it stays where it is.
func TestReasonWithoutAnAnswer(t *testing.T) {
	const unknown = `nobody knows whether "docs" was moved`
	synctest.Test(t, func(t *testing.T) {
		b, _, target := newBetween(t)
		b.files.failing("move", 1, errBadLuck)
		b.once("move", func() { delete(target.files, "in/docs/a") })
		tr := b.finish(b.take("docs").ID)
		it := b.failedOriginal(tr.ID)
		wantReason(t, "a copy is gone", it, wire.CodeRemoteError, unknown)
		wantReason(t, "a copy is gone", it, wire.CodeRemoteError, `1 file of "docs" is not at the target any more, or has another size there, "docs/a". To copy it once more, try again`)
		if strings.Contains(it.Error.Message, "stays where it is") {
			t.Errorf("a copy is gone: %q", it.Error.Message)
		}
		wantOriginals(t, "a copy is gone, again", b.again(tr.ID), 1, 1, 0)
		b.clean(t)
	})
	synctest.Test(t, func(t *testing.T) { // the user asks for that file at once, and it does not get there
		b, _, target := newBetween(t)
		b.files.failing("move", 1, errBadLuck)
		b.once("move", func() {
			delete(target.files, "in/docs/a")
			b.files.hook = nil
		})
		tr := b.take("docs")
		time.Sleep(time.Second)
		b.mustWrite("UPDATE items SET state = 'failed', verified = '', error = '{\"code\":\"not_copied\",\"message\":\"x\"}' WHERE source_path = 'docs/a'")
		tr = b.finish(tr.ID)
		it := b.failedOriginal(tr.ID)
		wantReason(t, "not copied", it, wire.CodeRemoteError, unknown)
		if strings.Contains(it.Error.Message, "stays where it is") || !strings.Contains(it.Error.Message, `1 of the 3 files in "docs" was not copied, "docs/a"`) {
			t.Errorf("not copied: %q", it.Error.Message)
		}
	})
}

// Ten files have got other names at the target, and each has a note. The warning about things without a copy is there all the
// same.
func TestWarningBesideManyNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		v.put("docs/thesis", "the only version")
		b.finish(b.remove(at(there, "docs/thesis")).ID)
		paths := []string{"docs"}
		for i := range mostNewNames {
			path := fmt.Sprint("f", i)
			v.put(path, path)
			target.put("in/"+path, "of somebody else")
			paths = append(paths, path)
		}
		tr := b.finish(b.take(paths...).ID)
		wantOriginals(t, "all", tr, mostNewNames+1, mostNewNames+1, 0)
		if len(tr.Notes) != mostNewNames || !slices.Equal(tr.Warnings, []string{`"docs" went to the trash with 1 thing in it that was there already. It was not copied.`}) {
			t.Errorf("the notes are %q and the warnings %q", tr.Notes, tr.Warnings)
		}
		b.clean(t)
	})
}

// The server says that an original has gone. While the engine asks about a folder that only seems to have the same name, it
// ends, and a program makes the original anew. The answer of the server was written down before.
func TestAnswerIsWrittenDownFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.exact, v.names.IgnoreCase = true, true
		v.put("DOCS/old", "old")
		b.finish(b.remove(at(there, "DOCS/old")).ID)
		crashed := make(chan bool, 1)
		isMoved := false
		b.once("after move c_1:docs", func() { isMoved = true })
		b.files.before("has c_1:DOCS", func() error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			if isMoved && !b.files.dead {
				isMoved = false
				v.put("docs/log", "a new log")
				b.files.dead = true
				crashed <- true
			}
			return nil
		})
		tr := b.take("docs")
		select {
		case <-crashed:
		case <-time.After(time.Hour):
			t.Fatal("nobody has asked about the other folder")
		}
		b.crash()
		tr = b.finish(tr.ID)
		wantOriginals(t, "after a crash", tr, 1, 1, 0)
		b.clean(t)
	})
}
