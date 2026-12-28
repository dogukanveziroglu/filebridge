package queue

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// wantNamed makes sure that every one of these files is at the source, or in its trash at a place that the database
// names, also as long as nobody knows whether it has got there. And whatever counts as done has its copy.
func (b *bench) wantNamed(what string, texts ...string) {
	b.t.Helper()
	// First the files: the row of a thing is written before it goes there.
	files, copies := map[string]string{}, map[string]bool{}
	b.files.set(func() {
		for path, d := range b.files.servers[there].files {
			files[path] = d.text
		}
		for _, d := range b.files.servers[other].files {
			copies[d.text] = true
		}
	})
	type entry struct{ place, state string }
	var entries []entry
	err := b.db.Read(context.Background(), func(tx *sql.Tx) (err error) {
		entries, err = list(tx, func(row scanner) (e entry, err error) { return e, row.Scan(&e.place, &e.state) },
			"SELECT place, coalesce((SELECT state FROM items WHERE n = trash.item), '') FROM trash WHERE moved_to IS NOT NULL AND connection = ?", there)
		return err
	})
	if err != nil {
		return // the engine has just crashed
	}
	for _, text := range texts {
		isNamed := false
		for path, content := range files {
			if content != text {
				continue
			}
			isNamed = isNamed || !isInTrash(path)
			for _, e := range entries {
				if !within(path, e.place, false) {
					continue
				}
				isNamed = true
				if e.state == done && !copies[text] {
					b.t.Errorf("%s: the original of %q counts as done, and there is no copy", what, text)
				}
			}
		}
		if !isNamed {
			b.t.Errorf("%s: nobody knows where %q is", what, text)
		}
	}
}

// movedTexts are the files of newBetween.
var movedTexts = []string{"content of docs/a", "content of docs/sub/b", "content of docs/sub/c", "content of x"}

// The engine crashes at the first call to a server, then in another run at the second one, and so on. The result is
// always the same.
func TestMoveAwayCrashAtEveryPoint(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(v *server){
		"temporary names": func(*server) {},
		"direct":          func(v *server) { v.direct = true },
		"like FTP":        func(v *server) { v.noHas, v.vague = true, true },
	} {
		run := func(t *testing.T, point string) (points []string) {
			synctest.Test(t, func(t *testing.T) {
				b, source, target := newBetween(t)
				before := source.everything()
				set(target)
				crashed := make(chan bool, 1)
				all := b.files.atPoint(point, func() {
					b.files.dead = true
					crashed <- true
				})
				b.files.before("", func() error { b.wantNamed(point, movedTexts...); return nil })
				tr := b.take("docs", "x")
				for begin := time.Now(); tr.State != wire.TransferFinished; tr = b.get(tr.ID) {
					select {
					case <-crashed:
						b.crash()
					default:
					}
					time.Sleep(time.Second)
					if time.Since(begin) > 24*time.Hour {
						t.Fatalf("after a crash at %s, this never ends: %+v, %+v", point, tr, tr.Reason)
					}
				}
				wantOriginals(t, "after a crash at "+point, tr, 2, 2, 0)
				if tr.Files != (wire.FileCounts{Total: 4, Done: 4}) || tr.InTrash != 2 || len(tr.Warnings) != 0 {
					t.Errorf("after a crash at %s: %+v", point, tr)
				}
				if got := b.outside(other); len(got) != 4 || len(b.outside(there)) != 0 || target.marker() != "" {
					t.Errorf("after a crash at %s, the target has %v, and the source %v", point, got, b.outside(there))
				}
				for _, e := range b.trash("") {
					if e.Problem != nil || e.Unclear {
						t.Errorf("after a crash at %s: %+v", point, e)
					}
				}
				b.clean(t)
				points = all()
				b.files.set(func() { b.files.hook = nil })
				b.finish(b.putBack(tr.ID).ID)
				if got := b.without(there); !maps.Equal(got, before) {
					t.Errorf("after a crash at %s, put back: %v", point, got)
				}
			})
			return points
		}
		points := run(t, "")
		if len(points) < 40 {
			t.Errorf("%s: only %d points", name, len(points))
		}
		for _, point := range points {
			t.Run(fmt.Sprint(name, " ", point), func(t *testing.T) {
				t.Parallel()
				run(t, point)
			})
		}
	}
}

// The answer to the rename is lost, or the engine ends before the server has done it. Meanwhile somebody writes into the
// folder. Then the folder is not renamed any more, although nobody knows whether the server still does it.
func TestChangedWhileTheRenameIsOpen(t *testing.T) {
	for name, do := range map[string]func(v *server){
		"a new file":     func(v *server) { v.put("docs/new", "new") },
		"a changed file": func(v *server) { v.files["docs/a"] = &data{text: "changed!", mtime: time.Unix(80000, 0)} },
	} {
		for _, isCrash := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b, v, _ := newBetween(t)
				var crashed bool
				moves := 0
				b.files.before("move c_1:docs", func() error {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					if moves++; moves > 1 {
						return nil
					}
					if isCrash {
						b.files.dead, crashed = true, true
						return nil
					}
					v.down = errUnreachable
					return errUnreachable
				})
				tr := b.take("docs")
				b.until(tr.ID, "open", func(wire.Transfer) bool { return b.files.is(func() bool { return crashed || moves > 0 }) })
				b.files.set(func() { do(v) })
				if isCrash {
					b.crash()
				}
				time.Sleep(3 * time.Hour)
				b.files.set(func() { v.down = nil })
				tr = b.finish(tr.ID)
				wantOriginals(t, name, tr, 1, 0, 1)
				wantReason(t, name, b.failedOriginal(tr.ID), wire.CodeRemoteError, `nobody knows whether "docs" was moved; look for it at its old place and at`)
				if e := b.entry("docs"); !e.Unclear {
					t.Errorf("%s: %+v", name, e)
				}
				if _, isThere := v.entry("docs"); !isThere {
					t.Errorf("%s: it was renamed: %v", name, v.everything())
				}
				b.left(name, 1)
				// Trying again finds out that it is still there, and that it has changed.
				tr = b.again(tr.ID)
				wantReason(t, name+", again", b.failedOriginal(tr.ID), wire.CodeChanged, "is new, or was changed, since")
				if len(b.trash("")) != 0 {
					t.Errorf("%s: it is still in the list of the trash", name)
				}
				b.clean(t)
			})
		}
	}
}

// A rename has no answer, and the server does it all the same: at some moment, or never. The list has the thing each
// time, once, and nothing is done that is not in the trash as it was copied.
func TestRenameThatComesLate(t *testing.T) {
	for name, test := range map[string]struct {
		point  string // the call at which the server does it, and the number of that
		done   int64
		failed int64
	}{
		"while the looks begin anew":     {"list c_1:docs/sub #3", 1, 0},
		"before the first look":          {"list c_2:in/docs #2", 1, 0},
		"right before the second rename": {"move c_1:docs #3", 1, 0}, // the second one is only the question
		"after it has failed":            {"", 0, 1},
		"not at all":                     {"never", 0, 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			// Each rename that is asked for is lost.
			passed := map[string]int{}
			var place string
			come := func() {
				if place != "" && v.folders["docs"] {
					v.rename("docs", place)
				}
			}
			b.files.refuse = func(m Move) error {
				if m.From == "docs" && !m.Ask {
					place = m.To
					return errBadLuck
				}
				return nil
			}
			b.files.before("", func() error { return nil })
			b.files.set(func() {
				b.files.hook = func(_ context.Context, call string) error {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					passed[call]++
					if fmt.Sprint(call, " #", passed[call]) == test.point {
						come()
					}
					return nil
				}
			})
			b.files.before("", func() error { b.wantNamed(name, movedTexts...); return nil })
			tr := b.finish(b.take("docs").ID)
			wantOriginals(t, name, tr, 1, test.done, test.failed)
			if test.point == "" {
				b.files.set(come)
			}
			if got := b.trash(""); len(got) != 1 || got[0].Unclear != (test.failed == 1) {
				t.Errorf("%s: the list has %+v", name, got)
			}
			b.wantNamed(name, movedTexts...)
			if test.failed == 1 {
				wantReason(t, name, b.failedOriginal(tr.ID), wire.CodeRemoteError, "nobody knows whether")
				b.files.set(func() { b.files.refuse = nil })
				tr = b.again(tr.ID)
				wantOriginals(t, name+", again", tr, 1, 1, 0)
				if got := b.trash(""); len(got) != 1 || got[0].Unclear || got[0].Problem != nil {
					t.Errorf("%s, again: the list has %+v", name, got)
				}
			}
			b.clean(t)
		})
	}
}

// Nobody knows whether an original has gone, and the user wants to have it back. It has never left, so there is nothing to
// do. Or it has gone, and comes back.
func TestPutBackALostOriginal(t *testing.T) {
	for _, isGone := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.stamps = map[string]time.Time{} // by which a folder is known again
			before := v.everything()
			b.unanswered(isGone)
			tr := b.finish(b.take("docs").ID)
			wantReason(t, "lost", b.failedOriginal(tr.ID), wire.CodeRemoteError, "nobody knows whether")
			back := b.finish(b.putBack(tr.ID).ID)
			if back.Files.Done != 1 || (len(back.Warnings) == 0) != isGone {
				t.Errorf("gone %v: got %+v", isGone, back)
			}
			if got := b.without(there); !maps.Equal(got, before) || len(b.trash("")) != 0 {
				t.Errorf("gone %v: %v, and the list has %+v", isGone, got, b.trash(""))
			}
			wantOriginals(t, "put back", b.get(tr.ID), 1, 0, 1)
			b.clean(t)
		})
	}
}

// Nobody knows whether an original has gone, and then the folder around it gets another name. Another try finds the original
// in the trash, but nobody compares it any more, so it does not count as done.
func TestLostOriginalInARenamedFolder(t *testing.T) {
	for _, isGone := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.put("home/docs/a", "content of docs/a")
			b.unanswered(isGone)
			tr := b.finish(b.take("home/docs").ID)
			wantReason(t, "lost", b.failedOriginal(tr.ID), wire.CodeRemoteError, "nobody knows whether")
			b.rename("home", "house")
			tr = b.again(tr.ID)
			wantOriginals(t, "again", tr, 1, 0, 1)
			it := b.failedOriginal(tr.ID)
			if !isGone {
				wantReason(t, "it has stayed", it, wire.CodePathNotFound, `"home/docs" is not at its place any more, so nothing was taken away. Its copy is at "in/docs"`)
				if len(b.trash("")) != 0 || b.outside(there)["house/docs/a"] == "" {
					t.Errorf("it is in the list: %+v", b.trash(""))
				}
				return
			}
			wantReason(t, "it has gone", it, wire.CodeRemoteError, `"home/docs" went to the trash, but nobody could look at it there`)
			if e := b.entry("house/docs"); e.Unclear || it.Trashed == nil || it.Trashed.Path != e.Place {
				t.Errorf("got %+v, %+v", it, e)
			}
			b.left("it has gone", 1)
			b.clean(t)
		})
	}
}

// Somebody writes into the folder after the look at it, right before the rename or right after it. Then it is in the trash
// with something that has no copy, and everybody can see that.
func TestWrittenAtTheLastMoment(t *testing.T) {
	for _, point := range []string{"move c_1:docs", "after move c_1:docs"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			before := b.outside(there)
			b.once(point, func() {
				if point == "move c_1:docs" {
					v.put("docs/sub/new", "new")
					return
				}
				v.put(v.atTrash("docs")+"/sub/new", "new")
			})
			tr := b.finish(b.take("docs", "x").ID)
			wantOriginals(t, point, tr, 2, 1, 1)
			it := b.failedOriginal(tr.ID)
			const text = `"docs" went to the trash, but "docs/sub/new" was written at the last moment, and the target does not have that. Put "docs" back, and copy it again with the rule that replaces older files (--update)`
			wantReason(t, point, it, wire.CodeChanged, text)
			e := b.entry("docs")
			if e.Problem == nil || e.Problem.Message != text || e.Unclear || it.Trashed == nil || it.Trashed.Path != e.Place {
				t.Errorf("%s: %+v, %+v", point, it, e)
			}
			// Another try leaves it alone, because the user has to look at it.
			b.files.set(func() { b.files.calls = nil })
			_, err := b.Retry(t.Context(), tr.ID)
			if wantCode(t, err, wire.CodeChanged); err == nil || !strings.HasSuffix(err.Error(), ": somebody has to look at what has failed first: "+it.Error.Message) {
				t.Errorf("%s, again: %v", point, err)
			}
			if tr = b.get(tr.ID); tr.State != wire.TransferFinished || tr.Originals.Failed != 1 || b.files.count("") != 0 {
				t.Errorf("%s, again: %+v, %q", point, tr.Originals, b.files.calls)
			}
			// An erase of everything leaves it, and also the second one.
			if got := b.totals(wire.TrashFilter{}); got.Things != 1 || got.Left != 1 {
				t.Errorf("%s: %+v", point, got)
			}
			b.finish(b.empty().ID)
			b.left(point, 1)
			if point == "move c_1:docs" {
				// One by its id refuses that once, because the user may not have read it.
				wantReason(t, point, b.eraseOne(e.ID), wire.CodeChanged, `something in "docs" may have been written after it was copied, so nothing was deleted`)
				b.left(point, 1)
				if it := b.eraseOne(e.ID); it.State != wire.ItemDone || len(b.trash("")) != 0 {
					t.Errorf("%s: %+v", point, it.Error)
				}
				return
			}
			b.finish(b.putBack(tr.ID).ID)
			before["docs/sub/new"] = "new"
			delete(before, "x")
			if got := b.outside(there); !maps.Equal(got, before) {
				t.Errorf("%s, put back: %v", point, got)
			}
			b.clean(t)
		})
	}
}

// The same with a link that leads nowhere, which only the reason of an incomplete list names. And if the reason is another one,
// nobody can say what is there.
func TestDeadLinkInTheTrash(t *testing.T) {
	for _, isOnlyThat := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.once("after move c_1:docs", func() {
				at := v.atTrash("docs") + "/sub"
				if !isOnlyThat {
					v.hidden[at] = "something is missing"
					return
				}
				v.put(at+"/l", "l")
				v.lists, v.relative = "dead", map[string]string{at + "/l": "nowhere"}
			})
			tr := b.finish(b.take("docs").ID)
			wantOriginals(t, "docs", tr, 1, 0, 1)
			if it := b.failedOriginal(tr.ID); isOnlyThat {
				wantReason(t, "a link", it, wire.CodeChanged, `"docs" went to the trash, but "docs/sub/l" was written at the last moment`)
			} else {
				wantReason(t, "not complete", it, wire.CodeRemoteError, `nobody could look at it there, or at its copy: the folder ".filebridge-trash/`)
			}
			b.left("docs", 1)
			b.clean(t)
		})
	}
}

// The server does not show the thing in the trash for one request, although it has a new file in it. So nobody can say
// whether it is as it was copied.
func TestNotShownInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.once("after move c_1:docs", func() { v.put(v.atTrash("docs")+"/new", "new") })
		b.files.before("look c_1:.filebridge-trash/op/docs", func() error {
			b.files.set(func() { v.relative = map[string]string{v.atTrash("docs"): "nowhere"} })
			return nil
		})
		tr := b.finish(b.take("docs").ID)
		wantOriginals(t, "not shown", tr, 1, 1, 0)
		if len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], "but cannot be seen there") {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
		if e := b.entry("docs"); e.Problem == nil || e.Problem.Code != wire.CodeChanged || e.Problem.Message != tr.Warnings[0] {
			t.Errorf("got %+v", e)
		}
		b.left("not shown", 1)
		b.files.set(func() { b.files.hook, v.relative = nil, nil })
		if it := b.eraseOne(b.entry("docs").ID); it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged {
			t.Errorf("got %+v", it)
		}
		b.left("after a refusal", 1)
		if it := b.eraseOne(b.entry("docs").ID); it.State != wire.ItemDone {
			t.Errorf("got %+v", it.Error)
		}
	})
}

// A pause or a cancellation at every call of the second half, also with a removal from the list.
func TestStopAtEveryPointOfTheSecondHalf(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"pause", "cancel", "remove"} {
		run := func(t *testing.T, point string) (points []string) {
			synctest.Test(t, func(t *testing.T) {
				b, source, _ := newBetween(t)
				before := b.outside(there)
				reached := make(chan bool, 1)
				all := b.files.atPoint(point, func() { reached <- true })
				b.files.before("", func() error {
					b.wantNamed(point, movedTexts...)
					time.Sleep(time.Second) // so that the stop comes during the call
					return nil
				})
				tr := b.take("docs", "x")
				if point == "" {
					b.finish(tr.ID)
					points = all()
					return
				}
				<-reached
				what := fmt.Sprintf("%s at %s", how, point)
				var err error
				if how == "pause" {
					_, err = b.Pause(t.Context(), tr.ID)
				} else {
					_, err = b.Cancel(t.Context(), tr.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
				if how == "remove" {
					if err := b.Remove(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Hour)
				b.wantNamed(what, movedTexts...)
				gone := int64(len(b.trash("")))
				switch how {
				case "pause":
					tr = b.get(tr.ID)
					wantOriginals(t, what, tr, 2, gone, 0)
					if _, err := b.Resume(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
					wantOriginals(t, what+", resumed", b.finish(tr.ID), 2, 2, 0)
				case "cancel":
					tr = b.get(tr.ID)
					wantOriginals(t, what, tr, 2, gone, 0)
					if len(tr.Warnings) != 0 {
						t.Errorf("%s: %q", what, tr.Warnings)
					}
				case "remove":
					// What was not looked at any more is not proven.
					for _, e := range b.trash("") {
						if e.Problem != nil && (e.Problem.Code != wire.CodeChanged || !strings.Contains(e.Problem.Message, "was taken off the list before anybody could look at it there")) {
							t.Errorf("%s: %+v", what, e.Problem)
						}
					}
				}
				if n := b.count("SELECT count(*) FROM uploads WHERE item <> 0"); n != 0 {
					t.Errorf("%s: %d are open", what, n)
				}
				b.clean(t)
				var ids []string
				for _, e := range b.trash("") {
					ids = append(ids, e.ID)
				}
				if len(ids) > 0 {
					back, err := b.RestoreTrash(t.Context(), ids)
					if err != nil {
						t.Fatal(err)
					}
					b.finish(back.ID)
				}
				if got := b.outside(there); !maps.Equal(got, before) || !source.folders["docs/empty"] {
					t.Errorf("%s, put back: %v", what, got)
				}
			})
			return points
		}
		points := run(t, "")
		first := slices.IndexFunc(points, func(point string) bool { return strings.HasPrefix(point, "list c_2:in/docs ") })
		for _, point := range points[first:] {
			if strings.Contains(point, "discard") {
				break // nothing is left to do but to delete the marker
			}
			t.Run(fmt.Sprint(how, " ", point), func(t *testing.T) {
				t.Parallel()
				run(t, point)
			})
		}
	}
}

// The looks begin anew because nobody knows whether the original has gone, and they take long. A pause and a cancellation
// end them at once, and then nothing is open any more.
func TestStopWhileTheLooksBeginAnew(t *testing.T) {
	for _, isPause := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.files.failing("move c_1:docs", 1, errBadLuck)
			lists := 0
			b.files.set(func() {
				hook := b.files.hook
				b.files.hook = func(ctx context.Context, call string) error {
					if call == "list c_1:docs/sub" {
						if b.files.is(func() bool { lists++; return lists == 3 }) { // after that for the copy, and that before the first rename
							select {
							case <-ctx.Done():
							case <-time.After(time.Hour):
							}
						}
					}
					return hook(ctx, call)
				}
			})
			tr := b.take("docs")
			b.until(tr.ID, "looking again", func(wire.Transfer) bool { return b.files.is(func() bool { return lists == 3 }) })
			stop := b.Cancel
			if isPause {
				stop = b.Pause
			}
			if _, err := stop(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			if n := b.count("SELECT count(*) FROM uploads WHERE item <> 0"); n != 0 || len(b.trash("")) != 0 || b.count("SELECT count(*) FROM trash") != 0 {
				t.Errorf("pause %v: %d are open, and the list has %+v", isPause, n, b.trash(""))
			}
			if !v.folders["docs"] {
				t.Errorf("pause %v: it was moved", isPause)
			}
			if isPause {
				if _, err := b.Resume(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				wantOriginals(t, "resumed", b.finish(tr.ID), 1, 1, 0)
			}
			b.clean(t)
		})
	}
}

// The target goes away right after the rename. Nobody can put the thing back or delete it as long as the transfer waits. If
// it is back, or if somebody cancels the move, one look in the trash is enough.
func TestTargetGoesAwayAfterTheRename(t *testing.T) {
	for _, isCancelled := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, _, target := newBetween(t)
			b.once("after move c_1:docs", func() { target.down = errUnreachable })
			tr := b.take("docs")
			b.until(tr.ID, "waiting", isWaiting)
			time.Sleep(time.Hour)
			if n := b.files.count("list c_1:.filebridge-trash"); n != 0 {
				t.Errorf("the trash was read %d times", n)
			}
			if _, err := b.Restore(t.Context(), tr.ID); err == nil {
				t.Error("it can be put back")
			}
			if len(b.trash("")) != 0 {
				t.Error("it is in the list")
			}
			if !isCancelled {
				b.files.set(func() { target.down = nil })
				wantOriginals(t, "back", b.finish(tr.ID), 1, 1, 0)
			} else {
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				tr = b.get(tr.ID)
				wantOriginals(t, "cancelled", tr, 1, 0, 1)
				wantReason(t, "cancelled", b.failedOriginal(tr.ID), wire.CodeRemoteUnreachable, `"docs" went to the trash, but nobody could look at it there, or at its copy`)
				if e := b.entry("docs"); e.Problem == nil || e.Unclear {
					t.Errorf("got %+v", e)
				}
				b.left("cancelled", 1)
			}
			if n := b.files.count("list c_1:.filebridge-trash/op/docs/sub"); n != 1 {
				t.Errorf("the trash was read %d times", n)
			}
			if n := b.files.count("move c_1:docs"); isCancelled && n > 40 {
				t.Errorf("%d moves", n)
			}
			b.finish(b.putBack(tr.ID).ID)
			b.clean(t)
		})
	}
}

// While a cancelled transfer has an original on its way, it says so.
func TestWarningAboutAnOpenOriginal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.once("after move c_1:docs", func() { v.down = errUnreachable })
		b.files.before("look c_1:.filebridge-trash", func() error { return errUnreachable })
		tr := b.take("docs")
		b.until(tr.ID, "waiting", isWaiting)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		tr = b.get(tr.ID)
		if len(tr.Warnings) != 1 || !strings.HasPrefix(tr.Warnings[0], `It is not known yet whether "docs" got to the trash as it was copied. That is found out as soon as possible. Until then, look for it at its old place and at ".filebridge-trash/`) {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
	})
}

// Nobody can look at the thing in the trash, three times. Then another try looks once more, and does nothing else.
func TestNobodyCouldLook(t *testing.T) {
	for _, call := range []string{"list c_1:.filebridge-trash/op/docs/sub", "has c_2:in/docs"} {
		synctest.Test(t, func(t *testing.T) {
			b, _, _ := newBetween(t)
			b.once("move c_1:docs", func() {})
			var isMoved bool
			b.files.before("after move c_1:docs", func() error { b.files.set(func() { isMoved = true }); return nil })
			b.files.before("", func() error { return nil })
			tries := 0
			hook := b.files.hook
			b.files.set(func() {
				b.files.hook = func(ctx context.Context, now string) error {
					b.files.mu.Lock()
					fails := isMoved && now == call && tries < 6
					if fails {
						tries++
					}
					b.files.mu.Unlock()
					if fails {
						return errBadLuck
					}
					return hook(ctx, now)
				}
			})
			tr := b.finish(b.take("docs").ID)
			for i := range 2 {
				wantOriginals(t, call, tr, 1, 0, 1)
				it := b.failedOriginal(tr.ID)
				wantReason(t, call, it, wire.CodeRemoteError, `"docs" went to the trash, but nobody could look at it there, or at its copy: bad luck. Look at both before you delete it for good`)
				if it.Trashed == nil || !b.files.is(func() bool { return tries == 3*(i+1) }) || tr.InTrash != 1 {
					t.Errorf("%s: %+v, not after %d tries", call, it, 3*(i+1))
				}
				b.left(call, 1)
				tr = b.again(tr.ID)
			}
			wantOriginals(t, call+", in the end", tr, 1, 1, 0)
			if e := b.entry("docs"); e.Problem != nil || b.files.count("move c_1:docs") > 8 {
				t.Errorf("%s: %+v", call, e.Problem)
			}
			if got := b.totals(wire.TrashFilter{}); got.Things != 1 || got.Left != 0 {
				t.Errorf("%s: %+v", call, got)
			}
			b.clean(t)
		})
	}
}
