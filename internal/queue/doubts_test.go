package queue

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// again tries what has failed in a transfer once more.
func (b *bench) again(id string) wire.Transfer {
	b.t.Helper()
	if _, err := b.Retry(b.t.Context(), id); err != nil {
		b.t.Fatal(err)
	}
	return b.finish(id)
}

// wantEntry makes sure that what was at a path is at a place in the trash, and that the list knows that.
func (b *bench) wantEntry(what, path, place string, isUnclear bool) wire.TrashEntry {
	b.t.Helper()
	e := b.entry(path)
	isThere := false
	b.files.set(func() { _, isThere = b.files.servers[e.Connection].entry(e.Place) })
	if plainPath(e.Place) != place || e.Unclear != isUnclear || !isUnclear && !isThere {
		b.t.Errorf("%s: %s is there: %v, and the list has %+v", what, path, isThere, e)
	}
	return e
}

// left makes sure that an erase of everything has nothing to do, and how many things it would leave.
func (b *bench) left(what string, want int64) {
	b.t.Helper()
	if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != want {
		b.t.Errorf("%s: got %+v", what, got)
	}
	_, err := b.EraseTrash(b.t.Context(), b.all(wire.TrashFilter{}))
	wantCode(b.t, err, wire.CodeBadRequest)
}

// A folder with a trash in it has gone into the trash, but the answers were lost. What is in its trash has
// gone along, so it must not go for good before the list has shown that.
func TestEraseFolderWithATrashAfterADoubt(t *testing.T) {
	for _, chosen := range []string{"top", "top/g"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("top/g", "precious")
			v.put("top/a", "a")
			b.finish(b.remove(at(there, "top/g")).ID)
			b.files.failing("after move", 3, errBadLuck)
			b.finish(b.remove(at(there, "top")).ID)
			b.left(chosen, 2)
			b.wantEntry(chosen, "top/g", "top/.filebridge-trash/op/g", true)

			tr := b.finish(b.erase(chosen).ID)
			if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged || b.files.count("erase") != 0 {
				t.Errorf("%s: got %+v", chosen, it.Error)
			}
			if e := b.wantEntry(chosen, "top", ".filebridge-trash/op/top", false); e.Holds != 1 || e.Incomplete {
				t.Errorf("%s: got %+v", chosen, e)
			}
			b.wantEntry(chosen, "top/g", ".filebridge-trash/op/top/.filebridge-trash/op/g", false)
			// The list shows that, but nobody says that he has looked at it.
			_, err := b.Retry(t.Context(), tr.ID)
			wantCode(t, err, wire.CodeChanged)
			if tr = b.finish(b.erase(chosen).ID); tr.Files.Done != 1 || len(b.inTrash()) != map[string]int{"top": 0, "top/g": 1}[chosen] {
				t.Errorf("%s: got %+v, and in the trash are %q", chosen, tr.Files, b.inTrash())
			}
			b.clean(t)
		})
	}
}

// Another erase has found out meanwhile what a chosen folder holds.
func TestEraseFolderThatHoldsMoreMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("top/g", "precious")
		v.put("top/a", "a")
		b.finish(b.remove(at(there, "top/g")).ID)
		b.files.failing("after move", 3, errBadLuck)
		b.finish(b.remove(at(there, "top")).ID)
		b.files.before("folder c_1:.filebridge-trash/op", func() error { time.Sleep(time.Minute); return nil })
		slow := b.erase("top")
		b.finish(b.erase("top/g").ID)
		b.wantEntry("the other one has ended", "top/g", ".filebridge-trash/op/top/.filebridge-trash/op/g", false)
		if it := one(t, b.items(b.finish(slow.ID).ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged || b.files.count("erase") != 0 {
			t.Errorf("got %+v", it.Error)
		}
		b.clean(t)
	})
}

// A folder has come back, but the answers were lost. An erase finds that out, and what is in the trash of the
// folder keeps an entry with the right place, also if the folder has another name now.
func TestEraseWhatHasComeBack(t *testing.T) {
	for _, test := range []struct{ name, moved, back string }{
		{"the name is free", "", "d"},
		{"something else has the name", "", "d (2)"},
		{"something else had the name", "d", "d (2)"},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/x", "precious")
			v.put("d/y", "y")
			v.put("e/", "")
			b.finish(b.remove(at(there, "d/x")).ID)
			b.finish(b.remove(at(there, "d")).ID)
			n := 0
			if test.back != "d" {
				v.put("d/new", "new")
				n = -1 // the first answer is that the name is taken
			}
			b.files.before("after move", func() error {
				if n++; n > 0 && n <= 3 {
					return errBadLuck
				}
				return nil
			})
			back := b.finish(b.restoreOne("d").ID)
			b.left(test.name, 2)
			if test.moved != "" {
				b.finish(b.move(at(there, "e"), at(there, test.moved)).ID)
			}
			tr := b.finish(b.erase("d").ID)
			if it := one(t, b.items(tr.ID, wire.ItemSkipped)); it.Error.Code != wire.CodeChanged || !strings.Contains(it.Error.Message, fmt.Sprintf("it is at %q", test.back)) {
				t.Errorf("%s: got %+v", test.name, it.Error)
			}
			b.wantEntry(test.name, "d/x", test.back+"/.filebridge-trash/op/x", false)
			b.again(back.ID) // which changes nothing any more
			if tr := b.finish(b.restoreOne("d/x").ID); tr.Files.Done != 1 {
				t.Errorf("%s: got %+v", test.name, tr.Files)
			}
			b.clean(t)
		})
	}
}

// The user tries a restore again whose thing has got another name. It is there and nowhere else.
func TestRetriedRestoreWithAnotherName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/x", "precious")
		v.put("d/y", "y")
		b.finish(b.remove(at(there, "d/x")).ID)
		b.finish(b.remove(at(there, "d")).ID)
		v.put("d/new", "new")
		n := 0
		b.files.before("after move", func() error {
			if n++; n > 1 && n <= 4 {
				return errBadLuck
			}
			return nil
		})
		back := b.finish(b.restoreOne("d").ID)
		if back.Files.Failed != 1 {
			t.Fatalf("got %+v", back.Files)
		}
		if back = b.again(back.ID); back.Files.Done != 1 || b.items(back.ID, "")[0].Target.Path != "d (2)" {
			t.Errorf("got %+v, %+v", back.Files, b.items(back.ID, "")[0])
		}
		b.wantEntry("tried again", "d/x", "d (2)/.filebridge-trash/op/x", false)
		b.clean(t)
	})
}

// A thing is at neither of its places. Then nobody has deleted it, and its entry stays until the user takes it
// off the list.
func TestEraseWhatIsNowhere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/x", "precious")
		v.put("d/y", "y")
		b.finish(b.remove(at(there, "d/x")).ID)
		b.finish(b.remove(at(there, "d")).ID)
		b.files.failing("after move", 3, errBadLuck)
		b.finish(b.restoreOne("d").ID)
		b.files.set(func() { v.rename("d", "elsewhere") }) // another program
		tr := b.finish(b.erase("d", "d/x").ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged {
			t.Errorf("got %+v", it.Error)
		}
		b.wantEntry("after the erase", "d", ".filebridge-trash/op/d", true)
		b.wantEntry("after the erase", "d/x", ".filebridge-trash/op/d/.filebridge-trash/op/x", true)
		// Nor is it missing.
		b.mustWrite(`UPDATE trash SET problem = '{"code":"path_not_found"}'`)
		if got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true}); err != nil || got.Removed != 0 {
			t.Errorf("got %+v, %v", got, err)
		}
		if got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("d").ID, b.entry("d/x").ID}}); err != nil || got.Removed != 2 ||
			!got.Entries[0].Unclear || !got.Entries[1].Unclear { // whoever looks for them has to know that
			t.Errorf("got %+v, %v", got, err)
		}
		b.clean(t)
	})
}

// A server moves a folder file by file, and stops half-way. Something in the trash of the folder has gone along,
// and the folder of its operation is still there. So nothing at its place does not mean that it is gone.
func TestEraseAfterHalfAMove(t *testing.T) {
	for _, what := range []string{"restore", "move", "delete"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.piecewise = true
			for _, path := range []string{"d/x", "d/y", "d/z", "k"} {
				v.put(path, path)
			}
			v.put("e/", "")
			b.finish(b.remove(at(there, "d/x"), at(there, "d/y"), at(there, "k")).ID)
			if what == "restore" {
				b.finish(b.remove(at(there, "d")).ID)
			}
			b.files.set(func() {
				b.files.refuse = func(m Move) error {
					for path, d := range v.files {
						if strings.HasPrefix(path, m.From+"/") && strings.HasSuffix(path, "/x") {
							target := m.To + strings.TrimPrefix(path, m.From)
							v.makeAbove(target)
							v.files[target] = d
							delete(v.files, path)
						}
					}
					return errBadLuck
				}
			})
			switch what {
			case "restore":
				b.finish(b.restoreOne("d").ID)
			case "move":
				b.finish(b.move(at(there, "e"), at(there, "d")).ID)
			case "delete":
				b.finish(b.remove(at(there, "d")).ID)
			}
			b.files.set(func() { b.files.refuse = nil })
			before := b.without(there)
			if tr := b.finish(b.empty().ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1}) { // k is not in doubt
				t.Errorf("%s: got %+v", what, tr.Files)
			}
			delete(before, ".filebridge-trash/op/k")
			if after := b.without(there); !maps.Equal(before, after) {
				t.Errorf("%s: there was %v, and now %v", what, before, after)
			}
			tr := b.finish(b.erase("d/x", "d/y").ID)
			for _, it := range b.items(tr.ID, "") {
				if it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged {
					t.Errorf("%s: got %+v, %+v", what, it, it.Error)
				}
			}
			if after := b.without(there); !maps.Equal(before, after) {
				t.Errorf("%s: there was %v, and now %v", what, before, after)
			}
			if n := len(b.trash("")); n < 2 {
				t.Errorf("%s: %d entries are left", what, n)
			}
			b.clean(t)
		})
	}
}

// A delete has stopped half-way, and the user tries it again. Then the rest is in the trash under another name, and
// each part has an entry that is certain.
func TestEraseBothPartsOfADelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.piecewise = true
		v.put("d/a", "a")
		v.put("d/b", "b")
		b.files.set(func() {
			b.files.refuse = func(m Move) error {
				if d := v.files["d/a"]; d != nil {
					v.makeAbove(m.To + "/a")
					v.files[m.To+"/a"] = d
					delete(v.files, "d/a")
				}
				return errBadLuck
			}
		})
		deleted := b.finish(b.remove(at(there, "d")).ID)
		b.left("half of it", 1)
		b.files.set(func() { b.files.refuse = nil })
		b.again(deleted.ID)
		for _, e := range b.trash("") {
			if e.Path != "d" || e.Unclear {
				t.Errorf("got %+v", e)
			}
		}
		if tr := b.finish(b.empty().ID); tr.Files.Done != 2 || len(v.files) != 0 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and %d files are left", tr.Files, len(v.files))
		}
		b.clean(t)
	})
}

// Whatever has made something unclear, nothing stays so when somebody has found out.
func TestDoubtsThatEnd(t *testing.T) {
	// The restore of something in the trash of d makes d again. That is no reason to keep the old one.
	t.Run("something inside is back", func(t *testing.T) {
		for _, happened := range []bool{false, true} {
			for _, retry := range []bool{false, true} {
				synctest.Test(t, func(t *testing.T) {
					what := fmt.Sprintf("happened %v, retry %v", happened, retry)
					b := newBench(t)
					v := b.files.servers[there]
					v.put("d/x", "x")
					v.put("d/y", "y")
					b.finish(b.remove(at(there, "d/x")).ID)
					b.finish(b.remove(at(there, "d")).ID)
					prefix := "move"
					if happened {
						prefix = "after move"
					}
					b.files.failing(prefix, 3, errBadLuck)
					back := b.finish(b.restoreOne("d/x").ID)
					b.left(what, 2)
					var tr wire.Transfer
					if retry {
						b.again(back.ID)
						b.wantEntry(what, "d", ".filebridge-trash/op/d", false)
						tr = b.empty()
					} else {
						tr = b.erase("d")
					}
					if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1}) || len(b.trash("")) != 0 {
						t.Errorf("%s: got %+v, and in the trash %+v", what, tr.Files, b.trash(""))
					}
					if isBack := v.files["d/x"] != nil; isBack != (happened || retry) {
						t.Errorf("%s: x is back: %v", what, isBack)
					}
					b.clean(t)
				})
			}
		}
	})
	t.Run("another one looks the same", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.exact = true
			v.put("Foo", "1")
			v.put("foo", "2")
			b.finish(b.remove(at(there, "Foo"), at(there, "foo")).ID)
			b.files.failing("after move", 3, errBadLuck)
			back := b.finish(b.restoreOne("Foo").ID)
			b.wantEntry("after the restore", "Foo", ".filebridge-trash/op/Foo", true)
			b.wantEntry("after the restore", "foo", ".filebridge-trash/op/foo", false)
			b.finish(b.erase("foo").ID) // which says nothing about the other one
			b.wantEntry("after an erase", "Foo", ".filebridge-trash/op/Foo", true)
			b.again(back.ID)
			if len(b.trash("")) != 0 || v.files["Foo"] == nil {
				t.Errorf("in the trash are %q", b.inTrash())
			}
			b.clean(t)
		})
	})
	t.Run("the server ignores case", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.names.IgnoreCase = true
			v.put("dir/a", "a")
			v.put("dir/b", "b")
			v.put("new/", "")
			b.finish(b.remove(at(there, "dir/a")).ID)
			b.files.failing("after move", 3, errBadLuck)
			b.finish(b.move(at(there, "new"), at(there, "DIR")).ID)
			b.left("after the move", 1)
			b.finish(b.erase("dir/a").ID)
			b.wantEntry("after the erase", "new/DIR/a", "new/DIR/.filebridge-trash/op/a", false)
			b.clean(t)
		})
	})
	t.Run("a folder above has another name", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("top/d/x", "precious")
			v.put("top/d/y", "y")
			v.put("top/e/", "")
			b.finish(b.remove(at(there, "top/d/x")).ID)
			b.files.failing("after move", 3, errBadLuck)
			b.finish(b.move(at(there, "top/e"), at(there, "top/d")).ID)
			b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "top")), Target: new(at(there, "")), Name: "new"}).ID)
			b.left("after the second move", 1)
			b.finish(b.erase("new/d/x").ID)
			b.wantEntry("after the erase", "new/e/d/x", "new/e/d/.filebridge-trash/op/x", false)
			b.clean(t)
		})
	})
	t.Run("what has come back is in the trash again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/x", "precious")
			v.put("d/y", "y")
			b.finish(b.remove(at(there, "d/x")).ID)
			b.finish(b.remove(at(there, "d")).ID)
			b.files.failing("after move", 3, errBadLuck)
			back := b.finish(b.restoreOne("d").ID)
			time.Sleep(time.Second)
			deleted := b.finish(b.remove(at(there, "d")).ID)
			b.again(back.ID)
			if e := b.wantEntry("in the end", "d", ".filebridge-trash/op/d", false); e.Transfer != deleted.ID || e.Holds != 1 || len(b.trash("")) != 2 {
				t.Errorf("got %+v, and in the trash are %q", e, b.inTrash())
			}
			if tr := b.finish(b.empty().ID); tr.Files.Done != 1 || len(v.files) != 0 {
				t.Errorf("got %+v, and %d files are left", tr.Files, len(v.files))
			}
			b.clean(t)
		})
	})
	t.Run("the connection is gone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[there].put("d/x", "x")
			b.files.failing("move", 3, errBadLuck)
			b.finish(b.remove(at(there, "d/x")).ID)
			if err := b.ForgetTrash(t.Context(), there); err != nil {
				t.Fatal(err)
			}
			if n := b.count("SELECT count(*) FROM doubts"); n != 0 {
				t.Errorf("%d are left", n)
			}
		})
	})
}

// beforeNews, beforeMoves, beforeObjects, beforeVolumes, beforeChanges, beforeUses, beforeOrigin, beforeLinks, beforeLenses, beforeTrust, beforeSpeed, beforeJobs, beforeHalves, beforePause, beforeNotices and beforeEdits take the tables back to the version before each of these updates, the last one first.
var (
	beforeNews  = []string{"ALTER TABLE trash DROP COLUMN news", "ALTER TABLE trash DROP COLUMN news_at", "ALTER TABLE trash DROP COLUMN news_after"}
	beforeMoves = []string{
		"DROP INDEX trash_by_item", "DROP INDEX trash_behind",
		"ALTER TABLE trash DROP COLUMN moved_to", "ALTER TABLE trash DROP COLUMN seal", "ALTER TABLE trash DROP COLUMN refused",
		"ALTER TABLE trash DROP COLUMN forgotten", "ALTER TABLE trash DROP COLUMN more",
	}
	beforeObjects = []string{
		"DROP TRIGGER uploads_gone", "DROP TRIGGER trash_gone", "DROP TABLE objects",
		"ALTER TABLE uploads DROP COLUMN way", "ALTER TABLE uploads DROP COLUMN phase", "ALTER TABLE uploads DROP COLUMN kind",
		"ALTER TABLE uploads DROP COLUMN objects",
		"ALTER TABLE trash DROP COLUMN way", "ALTER TABLE trash DROP COLUMN until", "ALTER TABLE trash DROP COLUMN objects",
		"ALTER TABLE trash DROP COLUMN earlier", "ALTER TABLE trash DROP COLUMN earlier_bytes",
	}
	beforeVolumes = []string{"DROP TABLE volumes"}
	beforeChanges = []string{
		"DROP TABLE changes", "DROP TABLE versions", "DROP TABLE sent", "DROP TABLE seen", "DROP TABLE unseen", "DROP TABLE spool",
		"DROP TRIGGER items_gone",
		"DROP INDEX transfers_by_volume", "ALTER TABLE transfers DROP COLUMN volume", "DROP INDEX items_by_change",
		"ALTER TABLE items DROP COLUMN change", "ALTER TABLE uploads DROP COLUMN version",
	}
	beforeUses   = []string{"DROP TABLE connection_uses"}
	beforeOrigin = []string{"DROP INDEX transfers_by_origin", "ALTER TABLE transfers DROP COLUMN origin"}
	beforeLinks  = []string{"DROP TABLE links"}
	beforeLenses = []string{
		"DROP INDEX items_to_do", "CREATE INDEX items_to_do ON items (transfer)", // which the update replaces
		"ALTER TABLE items DROP COLUMN server", "ALTER TABLE transfers DROP COLUMN asked", "ALTER TABLE transfers DROP COLUMN unencrypted", "ALTER TABLE transfers DROP COLUMN apart",
	}
	beforeTrust = []string{"DROP TABLE trusted_servers"}
	beforeSpeed = []string{"DROP TABLE speed", "ALTER TABLE transfers DROP COLUMN speed_limit"}
	beforeJobs  = []string{
		"ALTER TABLE transfers DROP COLUMN other", "DROP TABLE jobs", "DROP TABLE memory", "DROP TABLE runs", "DROP TABLE folders", "DROP TABLE entries",
		"ALTER TABLE items DROP COLUMN entry", "ALTER TABLE items DROP COLUMN result", "DROP INDEX trash_by_job", "DROP INDEX trash_by_run",
		"ALTER TABLE trash DROP COLUMN job", "ALTER TABLE trash DROP COLUMN run", "ALTER TABLE trash DROP COLUMN job_age", "ALTER TABLE trash DROP COLUMN now_path",
	}
	beforeHalves  = []string{"ALTER TABLE uploads DROP COLUMN half", "ALTER TABLE uploads DROP COLUMN goes_on"}
	beforePause   = []string{"DROP TABLE pause"}
	beforeNotices = []string{"DROP TABLE notices"}
	beforeEdits   = []string{"DROP TABLE edits", "DROP INDEX changes_by_edit", "ALTER TABLE changes DROP COLUMN edit"}
)

// The database is from a version that could not delete anything for good, and in which only the items knew of a
// move that was given up.
func TestDoubtsAfterAnUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"d/x", "d/y", "e/x", "k/x", "k/y"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d/x"), at(there, "e/x")).ID)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.failing("after move", 6, errBadLuck)
		b.finish(b.remove(at(there, "d")).ID)
		b.finish(b.restoreOne("k").ID)
		b.prepare = func() {
			b.prepare = nil
			for _, statement := range slices.Concat(beforeEdits, beforeNotices, beforePause, beforeHalves, beforeJobs, beforeSpeed, beforeTrust, beforeLenses, beforeLinks, beforeOrigin, beforeUses, beforeChanges, beforeVolumes, beforeObjects, beforeMoves, beforeNews, []string{
				// The one before that. The update replaces these triggers.
				"DROP TRIGGER items_added", "CREATE TRIGGER items_added AFTER INSERT ON items BEGIN SELECT 1; END",
				"DROP TRIGGER items_changed", "CREATE TRIGGER items_changed AFTER INSERT ON items BEGIN SELECT 1; END",
				"DROP INDEX trash_by_upload", "ALTER TABLE trash DROP COLUMN replaced", "ALTER TABLE items DROP COLUMN replaced",
				"ALTER TABLE transfers DROP COLUMN time_step", "ALTER TABLE transfers DROP COLUMN unchanged", "ALTER TABLE transfers DROP COLUMN replaced",
				// The first one that could delete something for good.
				"DROP TABLE doubts", "ALTER TABLE trash DROP COLUMN mtime", "ALTER TABLE trash DROP COLUMN erased", "ALTER TABLE trash DROP COLUMN problem",
				"ALTER TABLE trash DROP COLUMN behind",
				"PRAGMA user_version = 2",
			}) {
				b.mustWrite(statement)
			}
			if err := b.db.Close(); err != nil {
				t.Fatal(err)
			}
			var err error
			if b.db, err = teststate.Open(b.dir); err != nil {
				t.Fatal(err)
			}
		}
		b.crash()
		if tr := b.finish(b.empty().ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		b.left("after the update", 3)
		b.finish(b.erase("d").ID)
		b.wantEntry("after an erase", "d/x", ".filebridge-trash/op/d/.filebridge-trash/op/x", false)
		if it := one(t, b.items(b.finish(b.erase("k").ID).ID, "")); it.State != wire.ItemSkipped {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		b.clean(t)
	})
}

// What gets into the trash later has nothing to do with an old doubt, also if it is at the same place.
func TestDoubtsAreOnlyAboutWhatWasThere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/x", "x")
		v.put("d/y", "y")
		v.put("e/", "")
		b.finish(b.remove(at(there, "d/x")).ID)
		b.files.failing("move", 3, errBadLuck)
		b.finish(b.move(at(there, "e"), at(there, "d")).ID)
		b.finish(b.remove(at(there, "d/y")).ID)
		b.wantEntry("deleted before", "d/x", "d/.filebridge-trash/op/x", true)
		b.wantEntry("deleted afterwards", "d/y", "d/.filebridge-trash/op/y", false)
		if tr := b.finish(b.empty().ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// As long as a move that was given up can still be at work, or the server does not answer, an erase waits. Other
// errors cost attempts, and then only what depends on the answer has failed.
func TestEraseAsksAgain(t *testing.T) {
	for _, test := range []struct {
		err   error
		times int
		state wire.ItemState
	}{
		{errUnreachable, 3, wire.ItemDone},
		{wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork), 20, wire.ItemDone},
		{errBadLuck, 2, wire.ItemDone},
		{errBadLuck, 100, wire.ItemFailed},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/x", "x")
			v.put("d/y", "y")
			b.files.failing("after move c_1:d/x", 3, errBadLuck)
			b.finish(b.remove(at(there, "d/x"), at(there, "d/y")).ID)
			b.files.failing("move", test.times, test.err)
			tr := b.finish(b.erase("d/x", "d/y").ID)
			for i, want := range []wire.ItemState{test.state, wire.ItemDone} {
				if it := b.items(tr.ID, "")[i]; it.State != want {
					t.Errorf("%v, %d times: got %+v, %+v", test.err, test.times, it, it.Error)
				}
			}
			b.clean(t)
		})
	}
}

// The erase of a folder has begun after a doubt about it, and was cancelled. The rest has another name now, and
// something new has the old one. The entry is about the rest.
func TestEraseTheRestAfterADoubt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.scatters = true
		v.put("d/a", "a")
		v.put("d/b", "b")
		b.files.failing("after move", 3, errBadLuck)
		b.finish(b.remove(at(there, "d")).ID)
		b.files.failing("unlink", 1, errUnreachable)
		tr := b.erase("d")
		b.until(tr.ID, "waiting", isWaiting)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if e := b.entry("d"); !e.Incomplete || e.Unclear {
			t.Errorf("got %+v", e)
		}
		b.files.set(func() { v.put("d/new", "new") })
		if tr = b.finish(b.erase("d").ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v", tr.Files)
		}
		b.wantTree(there, map[string]string{"d/": "", "d/new": "new", ".filebridge-trash/": ""})
		b.clean(t)
	})
}

// An erase has not found something, because the folder around it was at another place, which nobody knew. When
// that is known, the entry is not missing any more.
func TestForgetWhenThePlaceIsKnown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("top/g", "precious")
		v.put("new/", "")
		b.finish(b.remove(at(there, "top/g")).ID)
		b.files.failing("after move", 3, errBadLuck)
		moved := b.finish(b.move(at(there, "new"), at(there, "top")).ID)
		b.finish(b.restoreOne("top/g").ID)
		if e := b.entry("top/g"); e.Problem == nil || e.Problem.Code != wire.CodePathNotFound {
			t.Errorf("got %+v", e)
		}
		b.again(moved.ID)
		if e := b.wantEntry("after the next try", "new/top/g", "new/top/.filebridge-trash/op/g", false); e.Problem != nil {
			t.Errorf("got %+v", e.Problem)
		}
		if got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true}); err != nil || got.Removed != 0 {
			t.Errorf("got %+v, %v", got, err)
		}
		b.clean(t)
	})
	// A restore looks at the old place, and only then an erase finds out the new one.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("top/g", "precious")
		v.put("top/k/h", "h")
		v.put("new/", "")
		b.finish(b.remove(at(there, "top/g")).ID)
		b.finish(b.remove(at(there, "top/k/h")).ID)
		b.files.failing("after move", 3, errBadLuck)
		b.finish(b.move(at(there, "new"), at(there, "top")).ID)
		b.files.before("look c_1:top/.filebridge-trash/op/g", func() error { time.Sleep(time.Minute); return nil })
		back := b.restoreOne("top/g")
		time.Sleep(time.Second) // now it waits for the answer about the old place
		b.finish(b.erase("top/k/h").ID)
		b.finish(back.ID)
		if e := b.wantEntry("in the end", "new/top/g", "new/top/.filebridge-trash/op/g", false); e.Problem != nil {
			t.Errorf("got %+v", e.Problem)
		}
		b.clean(t)
	})
}
