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

// A program still has a file of an original open, and writes into it when the move has ended. The first erase refuses that,
// however it was asked, and an erase of everything leaves it from then on. Whoever chooses it once more deletes it.
func TestWrittenAfterTheMove(t *testing.T) {
	const text = "may have been written after it was copied, so nothing was deleted; look at it, and choose it again if you do not need that"
	for name, do := range map[string]func(v *server){
		"a changed file": func(v *server) {
			at := v.atTrash("docs/a")
			v.files[at] = &data{text: "a new version", mtime: time.Unix(90000, 0)}
		},
		"only its time":   func(v *server) { v.files[v.atTrash("docs/a")].mtime = time.Unix(90000, 0) },
		"a new file":      func(v *server) { v.put(v.atTrash("docs/sub")+"/new", "new") },
		"a new folder":    func(v *server) { v.put(v.atTrash("docs/sub")+"/new/", "") },
		"a file is gone":  func(v *server) { delete(v.files, v.atTrash("docs/sub/b")) },
		"it is a pipe":    func(v *server) { at := v.atTrash("docs/a"); delete(v.files, at); v.others[at] = "special" },
		"cannot be read":  func(v *server) { v.hidden[v.atTrash("docs/sub")] = "something is missing" },
		"another spelled": func(v *server) { v.rename(v.atTrash("docs/a"), v.atTrash("docs")+"/A") },
	} {
		for _, isAll := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				what := fmt.Sprintf("%s, everything %v", name, isAll)
				b, v, _ := newBetween(t)
				tr := b.finish(b.take("docs", "x").ID)
				wantOriginals(t, what, tr, 2, 2, 0)
				b.files.set(func() { do(v) })
				e := b.entry("docs")
				var refused wire.Transfer
				if isAll {
					refused = b.finish(b.empty().ID)
				} else {
					refused = b.finish(b.erase("docs", "x").ID)
				}
				if refused.Files.Done != 1 || refused.Files.Failed != 1 {
					t.Errorf("%s: got %+v", what, refused.Files)
				}
				wantReason(t, what, one(t, b.items(refused.ID, wire.ItemFailed)), wire.CodeChanged, text)
				if got := b.entry("docs"); got.Problem == nil || got.Problem.Code != wire.CodeChanged || got.Incomplete {
					t.Errorf("%s: %+v", what, got)
				}
				// Whoever empties the trash every night does not delete it in the second one.
				b.left(what, 1)
				b.left(what, 1)
				if it := b.eraseOne(e.ID); it.State != wire.ItemDone {
					t.Errorf("%s: got %+v", what, it.Error)
				}
				if got := b.trash(""); len(got) != 0 {
					t.Errorf("%s: the list has %+v", what, got)
				}
				b.clean(t)
			})
		}
	}
}

// Nothing has changed, so both ways delete it at once. The times of folders say nothing.
func TestEraseOriginals(t *testing.T) {
	for _, isAll := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			tr := b.finish(b.take("docs", "x").ID)
			b.files.set(func() { v.folderTime = new(time.Unix(90000, 0)) })
			erased := wire.Transfer{}
			if isAll {
				erased = b.finish(b.empty().ID)
			} else {
				erased = b.finish(b.erase("docs", "x").ID)
			}
			if erased.Files != (wire.FileCounts{Total: 2, Done: 2}) || len(b.outside(there)) != 0 || len(v.files) != 0 {
				t.Errorf("got %+v, and %v is left", erased.Files, v.everything())
			}
			for _, it := range b.items(erased.ID, "") {
				if *it.Kind == wire.Folder && it.Size != nil {
					t.Errorf("a folder has the size %d", *it.Size)
				}
			}
			if tr = b.get(tr.ID); tr.InTrash != 0 || tr.Originals.Bytes != 0 || tr.Originals.Done != 2 {
				t.Errorf("got %+v, %+v", tr, tr.Originals)
			}
			b.clean(t)
		})
	}
}

// Two originals are in one folder of the trash. The one that has to be compared first goes in a step of its own, also if it is the last
// one of that folder: what a program writes into it while others go must be seen.
func TestComparedOriginalIsTheLastOfItsFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("other", "other")
		b.finish(b.take("x", "docs").ID)
		b.finish(b.remove(at(there, "other")).ID)
		b.files.set(func() { b.files.calls = nil })
		if tr := b.finish(b.erase("x", "docs", "other").ID); tr.Files.Done != 3 {
			t.Errorf("got %+v", tr.Files)
		}
		b.files.set(func() {
			read := slices.Index(b.files.calls, "list c_1:.filebridge-trash/op/docs")
			if first := slices.Index(b.files.calls, "erase c_1:.filebridge-trash/op"); first < 0 || read < first {
				t.Errorf("it was read before the other one had gone: %q", b.files.calls)
			}
		})
		b.clean(t)
	})
}

// Only of an original it is known how large the files in it are. Some servers give a folder a size of its own.
func TestSizesInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("d/a", "a")
		b.finish(b.remove(at(there, "d")).ID)
		b.exec("UPDATE trash SET size = 4096")
		if got := b.totals(wire.TrashFilter{}); got.Bytes != 0 || got.Unsized != 1 {
			t.Errorf("deleted: %+v", got)
		}
		tr := b.finish(b.take("docs").ID)
		if got := b.totals(wire.TrashFilter{}); got.Bytes != tr.Bytes.Total || got.Unsized != 1 || got.Things != 2 {
			t.Errorf("moved: %+v", got)
		}
	})
}

// The original is inside of another folder that was deleted later. It goes with that, but not if it has changed.
func TestOriginalInsideOfADeletedFolder(t *testing.T) {
	for _, isAll := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			what := fmt.Sprint("everything ", isAll)
			b, v, _ := newBetween(t)
			v.put("home/docs/a", "content of docs/a")
			v.put("home/other", "other")
			b.finish(b.take("home/docs").ID)
			b.finish(b.remove(at(there, "home")).ID)
			b.files.set(func() { v.put(v.atTrash("docs")+"/new", "new") })
			outer := b.entry("home")
			refused := wire.Transfer{}
			if isAll {
				refused = b.finish(b.empty().ID)
			} else {
				refused = b.finish(b.erase("home").ID)
			}
			it := one(t, b.items(refused.ID, ""))
			wantReason(t, what, it, wire.CodeChanged, `something in "home/docs" may have been written after it was copied`)
			if e := b.entry("home/docs"); e.Problem == nil || e.Incomplete {
				t.Errorf("%s: %+v", what, e)
			}
			b.left(what, 2)
			if it := b.eraseOne(outer.ID); it.State != wire.ItemDone || len(b.trash("")) != 0 {
				t.Errorf("%s: %+v, and the list has %+v", what, it.Error, b.trash(""))
			}
			b.clean(t)
		})
	}
}

// As soon as a part can be gone, there is nothing to compare any more. So an erase that was interrupted comes to its end.
func TestInterruptedEraseOfAnOriginal(t *testing.T) {
	for name, interrupt := range map[string]func(b *bench, v *server, id string){
		"a lost connection": func(b *bench, v *server, _ string) {
			b.files.set(func() { v.down = errUnreachable })
			time.Sleep(time.Minute)
			b.files.set(func() { v.down = nil })
		},
		"a pause": func(b *bench, _ *server, id string) {
			if _, err := b.Pause(b.t.Context(), id); err != nil {
				b.t.Fatal(err)
			}
			time.Sleep(time.Minute)
			if _, err := b.Resume(b.t.Context(), id); err != nil {
				b.t.Fatal(err)
			}
		},
		"a crash": func(b *bench, _ *server, _ string) { b.crash() },
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.finish(b.take("docs").ID)
			b.files.set(func() { v.takes = time.Second })
			tr := b.erase("docs")
			b.until(tr.ID, "begun", func(tr wire.Transfer) bool { return tr.Erased > 1 })
			interrupt(b, v, tr.ID)
			if tr = b.finish(tr.ID); tr.Files.Done != 1 || len(b.outside(there)) != 1 || len(v.files) != 1 || len(b.trash("")) != 0 {
				t.Errorf("%s: got %+v, and %v is left", name, tr.Files, v.everything())
			}
			b.clean(t)
		})
	}
	// One file cannot be deleted. The rest goes, and then another try deletes that too.
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		b.files.set(func() { v.stuck = map[string]bool{v.atTrash("docs/a"): true} })
		tr := b.finish(b.erase("docs").ID)
		if e := b.entry("docs"); tr.Files.Failed != 1 || !e.Incomplete || e.Problem.Code != wire.CodeRemoteDenied {
			t.Errorf("got %+v, %+v", tr.Files, e)
		}
		b.files.set(func() { v.stuck = nil })
		if tr = b.again(tr.ID); tr.Files.Done != 1 || len(b.outside(there)) != 1 || len(v.files) != 1 {
			t.Errorf("got %+v, and %v is left", tr.Files, v.everything())
		}
		b.clean(t)
	})
	// It is not there any more, so nothing is to be deleted.
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs", "x").ID)
		b.files.set(func() { v.drop(v.atTrash("docs")) })
		if tr := b.finish(b.erase("docs", "x").ID); tr.Files.Done != 2 || len(b.trash("")) != 0 {
			t.Errorf("got %+v", tr.Files)
		}
	})
}

// A server that gives no answer when an erase looks at the seal has not deleted anything, and nothing has failed.
func TestSealWithoutAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		b.once("list c_1:.filebridge-trash/op/docs/sub", func() { v.down = errUnreachable })
		tr := b.erase("docs")
		b.until(tr.ID, "waiting", isWaiting)
		if e := b.entry("docs"); e.Incomplete {
			t.Error("a part of it can be gone")
		}
		b.files.set(func() { v.down = nil })
		if tr = b.finish(tr.ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr)
		}
		b.clean(t)
	})
}

// A thing that somebody has chosen after a refusal can be left again, and that says nothing about what is in it.
func TestProblemOfAnOriginalStays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		b.files.set(func() { v.put(v.atTrash("docs")+"/new", "new") })
		b.finish(b.erase("docs").ID)
		problem := b.entry("docs").Problem
		b.files.set(func() { v.down = errUnreachable })
		tr := b.erase("docs")
		b.until(tr.ID, "waiting", isWaiting)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		b.files.set(func() { v.down = nil })
		time.Sleep(time.Hour)
		if e := b.entry("docs"); e.Problem == nil || e.Problem.Message != problem.Message {
			t.Errorf("got %+v", e.Problem)
		}
		b.left("after a cancellation", 1)
		// Nor is it any better known if it could not be put back.
		b.files.failing("move c_1:.filebridge-trash", 1, &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no")})
		if back := b.finish(b.restoreOne("docs").ID); back.Files.Failed != 1 {
			t.Errorf("got %+v", back.Files)
		}
		b.left("after a restore that has failed", 1)
		// But if only the server could not delete it, somebody has looked at it by then, and needs to know what to do.
		b.files.set(func() { v.cannotErase = true })
		if it := b.eraseOne(b.entry("docs").ID); it.State != wire.ItemFailed || it.Error.Code != wire.CodeCannotErase {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		b.files.set(func() { v.cannotErase = false })
		if e := b.entry("docs"); e.Unproven || e.Problem == nil || e.Problem.Code != wire.CodeCannotErase {
			t.Errorf("got %+v, %+v", e, e.Problem)
		}
		b.finish(b.putBack(b.entry("docs").Transfer).ID)
		if got := b.outside(there); got["docs/new"] != "new" {
			t.Errorf("put back: %v", got)
		}
	})
}

// What a transfer that has failed or was refused can do when somebody tries it again. The numbers are right each time.
func TestRetryOfOriginals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		for _, path := range []string{"changed/a", "gone/a", "late/a", "lost/a", "part/a", "part/b", "refused/a"} {
			v.put(path, "content of "+path)
		}
		v.others["refused/l"] = "link"
		trials := 0
		b.files.before("trash c_1:", func() error {
			b.files.set(func() {
				if trials++; trials == 2 {
					v.put("changed/new", "new")
					v.drop("gone")
				}
			})
			return nil
		})
		b.once("after move c_1:late", func() { v.put(v.atTrash("late")+"/new", "new") })
		b.files.failing("move c_1:lost", 100, errBadLuck)
		b.files.failing("upload c_2:in/part/b", 3, errBadLuck)
		tr := b.finish(b.take("changed", "gone", "late", "lost", "part", "refused", "x").ID)
		wantOriginals(t, "first", tr, 7, 1, 5)
		if tr.Files != (wire.FileCounts{Total: 8, Done: 6, Failed: 2}) || tr.InTrash != 3 {
			t.Errorf("first: %+v, %d in the trash", tr.Files, tr.InTrash)
		}
		b.files.set(func() { b.files.hook, b.files.calls = nil, nil; delete(v.others, "refused/l") })
		tr = b.again(tr.ID)
		wantOriginals(t, "again", tr, 7, 4, 3)
		if tr.Files != (wire.FileCounts{Total: 8, Done: 8}) || tr.InTrash != 5 {
			t.Errorf("again: %+v, %d in the trash", tr.Files, tr.InTrash)
		}
		codes := map[string]wire.Code{}
		for _, it := range b.items(tr.ID, wire.ItemFailed) {
			codes[it.Source.Path] = it.Error.Code
		}
		if len(codes) != 3 || codes["changed"] != wire.CodeChanged || codes["gone"] != wire.CodePathNotFound || codes["late"] != wire.CodeChanged {
			t.Errorf("again: %v", codes)
		}
		var uploads []string
		b.files.set(func() {
			for _, call := range b.files.calls {
				if strings.HasPrefix(call, "commit c_2") {
					uploads = append(uploads, call)
				}
			}
		})
		slices.Sort(uploads)
		if want := []string{"commit c_2:in/part/b", "commit c_2:in/refused/a"}; !slices.Equal(uploads, want) {
			t.Errorf("again: %q", uploads)
		}
		if n := b.files.count("move c_1:late"); n != 0 || target.marker() != "" {
			t.Errorf("what is in the trash was moved %d times", n)
		}
		b.clean(t)
	})
}
