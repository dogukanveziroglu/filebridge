package queue

import (
	"database/sql"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about what happens between a move without an answer and the moment at which somebody finds out.

// unanswered makes the server give no answer to the next move, whether or not it does it.
func (b *bench) unanswered(happens bool) {
	if happens {
		b.lose(1)
	} else {
		b.files.failing("move", 3, errBadLuck)
	}
}

// wantTrue makes sure that something is where the list has it for certain.
func (b *bench) wantTrue(what string) {
	b.t.Helper()
	for _, e := range b.trash("") {
		isThere := false
		b.files.set(func() { _, isThere = b.files.servers[e.Connection].entry(e.Place) })
		if !isThere && !e.Unclear {
			b.t.Errorf("%s: the list says that %s is certainly at %s, and nothing is there", what, e.Path, plainPath(e.Place))
		}
	}
}

// has reports whether the servers still have a file with this content.
func (b *bench) hasFile(text string) (found bool) {
	b.files.set(func() {
		for _, d := range b.files.servers[there].files {
			found = found || d.text == text
		}
	})
	return found
}

// newest is the last entry that has got into the trash.
func (b *bench) newest() wire.TrashEntry {
	b.t.Helper()
	return b.trash("")[0]
}

// wantLeft makes sure that an erase of everything has nothing that it can take.
func (b *bench) wantLeft(what string, left int64) {
	b.t.Helper()
	if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != left {
		b.t.Errorf("%s: got %+v, want %d that stay", what, got, left)
	}
}

// A folder is deleted or moved without an answer. Then another one gets its name, out of which something was deleted
// before. When the user tries the first move again, or has it found out, the old trash stays in its folder.
func TestOldTrashThatCameLater(t *testing.T) {
	for _, how := range []string{"delete", "move"} {
		for _, crash := range []bool{false, true} {
			for _, retry := range []bool{true, false} {
				synctest.Test(t, func(t *testing.T) {
					what := fmt.Sprintf("%s, crash %v, retry %v", how, crash, retry)
					b := newBench(t)
					v := b.files.servers[there]
					v.stamps = map[string]time.Time{}
					v.put("k/a", "precious")
					v.put("k/b", "b")
					v.put("m/c", "c")
					v.put("m/d", "d")
					v.put("t/", "")
					b.finish(b.remove(at(there, "k/a")).ID)
					id := b.entry("k/a").ID
					b.finish(b.remove(at(there, "m/d")).ID) // so that there is a trash in it too
					b.lose(1)
					var moved wire.Transfer
					if how == "delete" {
						moved = b.finish(b.remove(at(there, "m")).ID)
					} else {
						moved = b.finish(b.move(at(there, "t"), at(there, "m")).ID)
					}
					b.rename("k", "m")
					if crash {
						b.crash()
					}
					if retry {
						b.files.failing("move", 1, errBadLuck)
						if tr := b.again(moved.ID); tr.Files.Done != 1 {
							t.Errorf("%s: got %+v", what, tr.Files)
						}
					} else {
						b.eraseOne(b.entry("m/d").ID)
					}
					b.wantTrue(what)
					if crash {
						b.eraseOne(id) // after a start, the trash can count as a part of the first folder
					}
					if e := b.newest(); plainPath(e.Place) != ".filebridge-trash/op/m" && how == "delete" {
						t.Errorf("%s: got %+v", what, e)
					}
					// Now the second folder is deleted for good, and everybody can see what is in it.
					if !crash {
						b.wantPlace(what, id, "m/.filebridge-trash/op/a", "precious")
						b.finish(b.remove(at(there, "m")).ID)
						if e := b.newest(); e.Holds != 1 {
							t.Errorf("%s: got %+v", what, e)
						}
					}
					b.clean(t)
				})
			}
		}
	}
}

// Something is put back without an answer, into a new folder. Then that is deleted. As long as nobody knows whether the
// thing is in there, the folder is not deleted for good, although it is newer than the doubt.
func TestPutBackIntoWhatIsDeletedLater(t *testing.T) {
	for _, happened := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			what := fmt.Sprint("happened ", happened)
			b := newBench(t)
			v := b.files.servers[there]
			v.put("k/a", "precious")
			v.put("k/b", "b")
			b.finish(b.remove(at(there, "k/a")).ID)
			b.finish(b.remove(at(there, "k")).ID)
			b.unanswered(happened)
			b.finish(b.restoreOne("k/a").ID)
			b.files.set(func() { v.put("k/new", "new") })
			b.finish(b.remove(at(there, "k")).ID)
			b.wantLeft(what, 3)
			_, err := b.EraseTrash(t.Context(), b.all(wire.TrashFilter{}))
			wantCode(t, err, wire.CodeBadRequest)
			// Whoever chooses the thing reads where it is.
			second := b.newest().ID
			it := b.eraseOne(b.entry("k/a").ID)
			if want := map[bool]wire.ItemState{true: wire.ItemFailed, false: wire.ItemDone}[happened]; it.State != want && it.State != wire.ItemSkipped {
				t.Errorf("%s: %s, %+v", what, it.State, it.Error)
			}
			if b.hasFile("precious") != happened {
				t.Errorf("%s: %q", what, b.inTrash())
			}
			b.wantTrue(what)
			if it := b.eraseOne(second); it.State != wire.ItemDone {
				t.Errorf("%s: %s, %+v", what, it.State, it.Error)
			}
			b.clean(t)
		})
	}
}

// Two folders were to go into each other, both without an answer, and then one of them is deleted, which works. That is
// certain, and nothing keeps anybody from deleting it for good.
func TestDeletedAfterDoubtsAboutOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"k/a", "k/b", "m/c"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "k/a")).ID)
		b.unanswered(false)
		b.finish(b.move(at(there, "m"), at(there, "k")).ID)
		b.unanswered(false)
		b.finish(b.move(at(there, "k"), at(there, "m")).ID)
		b.finish(b.remove(at(there, "m")).ID)
		if it := b.eraseOne(b.entry("m").ID); it.State != wire.ItemDone {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		if v.files["k/b"] == nil {
			t.Error("the other folder is gone")
		}
		b.clean(t)
	})
}

// A server moves a folder file by file and stops in the middle. That the trash in it has not moved yet says nothing about
// the rest.
func TestAPartSaysNothingAboutTheWhole(t *testing.T) {
	for _, how := range []string{"delete", "restore"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.piecewise = true
			v.put("k/a", "a")
			v.put("k/b", "precious")
			v.put("k/c", "c")
			b.finish(b.remove(at(there, "k/a")).ID)
			b.unanswered(how == "restore")
			b.finish(b.remove(at(there, "k")).ID)
			from, to := "k", b.entry("k").Place
			if how == "restore" {
				b.eraseOne(b.entry("k").ID) // finds out that it is there, but not yet that something is in it
				b.unanswered(false)
				b.finish(b.restoreOne("k").ID)
				from, to = to, from
			}
			b.files.set(func() {
				v.put(to+"/b", "precious")
				delete(v.files, from+"/b")
			})
			if it := b.eraseOne(b.entry("k/a").ID); it.State != wire.ItemDone {
				t.Errorf("%s: %s, %+v", how, it.State, it.Error)
			}
			b.wantLeft(how, 1)
			if it := b.eraseOne(b.entry("k").ID); it.State != wire.ItemFailed || !b.hasFile("precious") || v.files["k/c"] == nil && how == "delete" {
				t.Errorf("%s: only a half of it is in the trash, but %s", how, it.State)
			}
			b.clean(t)
		})
	}
}

// Of two deletes of a folder without an answer, only the second one has worked, or only the first.
func TestTwoDeletesWithoutAnAnswer(t *testing.T) {
	for _, inside := range []bool{true, false} {
		for _, happened := range [][2]bool{{false, true}, {true, false}, {true, true}, {false, false}} {
			for _, act := range []string{"erase the first", "erase the second", "try the first again", "try the second again"} {
				synctest.Test(t, func(t *testing.T) {
					what := fmt.Sprintf("inside %v, happened %v, %s", inside, happened, act)
					b := newBench(t)
					v := b.files.servers[there]
					v.stamps = map[string]time.Time{}
					v.put("k/a", "precious")
					v.put("k/b", "b")
					if inside {
						b.finish(b.remove(at(there, "k/a")).ID)
					}
					b.unanswered(happened[0])
					one := b.finish(b.remove(at(there, "k")).ID)
					first := b.entry("k").ID
					if happened[0] {
						b.files.set(func() { v.put("k/new", "new") })
					}
					b.unanswered(happened[1])
					two := b.finish(b.remove(at(there, "k")).ID)
					second := b.newest().ID
					switch act {
					case "erase the first":
						b.eraseOne(first)
					case "erase the second":
						b.eraseOne(second)
					case "try the first again":
						b.again(one.ID)
					case "try the second again":
						b.again(two.ID)
					}
					b.wantTrue(what)
					// If something is unclear, it is so for a reason: it is all there, and somebody finds out.
					for range 3 {
						for _, id := range b.ids() {
							if slices.Contains(b.ids(), id) { // it can go with another one
								b.eraseOne(id)
								b.wantTrue(what)
							}
						}
					}
					if left := b.trash(""); len(left) > 0 && v.folders["k"] == false {
						t.Errorf("%s: nobody finds out about %+v", what, left)
					}
					b.clean(t)
				})
			}
		}
	}
}

// A delete has no answer, and nothing has happened. The user deletes the thing once more, and that for good. That
// says nothing about the first entry, and nobody can say that its thing is still in the trash.
func TestOneIsGoneForGood(t *testing.T) {
	for _, how := range []string{"delete", "restore"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/f", "precious")
			v.put("d/g", "g")
			b.unanswered(how == "restore")
			if how == "delete" {
				b.finish(b.remove(at(there, "d/f")).ID)
			} else {
				b.finish(b.remove(at(there, "d/f")).ID)
				b.findOut(b.entry("d/f").ID)
				b.lose(1)
				b.finish(b.restoreOne("d/f").ID)
			}
			first := b.entry("d/f").ID
			b.finish(b.remove(at(there, "d/f")).ID)
			if it := b.eraseOne(b.newest().ID); it.State != wire.ItemDone {
				t.Errorf("%s: %s, %+v", how, it.State, it.Error)
			}
			if e := one(t, b.trash("")); e.ID != first || !e.Unclear {
				t.Errorf("%s: got %+v", how, e)
			}
			// But it need not stay for ever.
			if it := b.eraseOne(first); it.State != wire.ItemDone || len(b.trash("")) != 0 || b.count("SELECT count(*) FROM doubts") != 0 {
				t.Errorf("%s: %s, %+v", how, it.State, it.Error)
			}
			b.clean(t)
		})
	}
}

// findOut has an erase look where an entry is, and delete nothing.
func (b *bench) findOut(id string) {
	b.t.Helper()
	b.files.failing("erase", 1, wire.Errorf(wire.CodeChanged, "not the folder of the operation"))
	b.eraseOne(id)
	b.files.set(func() { b.files.hook = nil })
	for _, e := range b.trash("") {
		if e.ID == id && e.Unclear {
			b.t.Errorf("nobody has found out about %s", e.Path)
		}
	}
}

// Two folders were moved into each other without an answer, or one of them into a new one with its old name. Each of the
// two moves waits for the other one then, but the trash in them has a name that nobody else has.
func TestFoldersThatGoIntoEachOther(t *testing.T) {
	for _, how := range []string{"erase", "restore"} {
		for _, happened := range []string{"none", "first", "second"} {
			synctest.Test(t, func(t *testing.T) {
				what := how + ", " + happened
				b := newBench(t)
				v := b.files.servers[there]
				for _, path := range []string{"k/a", "k/b", "m/c", "m/d"} {
					v.put(path, path)
				}
				b.finish(b.remove(at(there, "k/a")).ID)
				b.finish(b.remove(at(there, "m/c")).ID)
				b.unanswered(happened == "first")
				b.finish(b.move(at(there, "m"), at(there, "k")).ID)
				b.unanswered(happened == "second")
				b.finish(b.move(at(there, "k"), at(there, "m")).ID)
				for _, id := range b.ids() {
					b.findOut(id)
				}
				b.wantTrue(what)
				for _, id := range b.ids() {
					if how == "erase" {
						b.eraseOne(id)
					} else if tr, err := b.RestoreTrash(t.Context(), []string{id}); err != nil || b.finish(tr.ID).Files.Done != 1 {
						t.Errorf("%s: %v, %+v", what, err, tr.Files)
					}
				}
				if left := b.inTrash(); len(left) != 0 || b.count("SELECT count(*) FROM doubts") != 0 {
					t.Errorf("%s: %q cannot be deleted", what, left)
				}
				b.clean(t)
			})
		}
	}
	for _, first := range []bool{true, false} {
		for _, second := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				what := fmt.Sprintf("into a new one, happened %v and %v", first, second)
				b := newBench(t)
				v := b.files.servers[there]
				v.put("k/a", "precious")
				v.put("k/b", "b")
				b.finish(b.remove(at(there, "k/a")).ID)
				b.unanswered(first)
				b.rename("k", "m")
				b.files.set(func() { v.put(map[bool]string{true: "k/new", false: "m/new"}[first], "new") })
				b.unanswered(second)
				b.finish(b.move(at(there, "k"), at(there, "m")).ID)
				b.eraseOne(b.entry("k/a").ID)
				b.wantTrue(what)
				for range b.trash("") {
					b.eraseOne(b.newest().ID)
				}
				if len(b.trash("")) != 0 || b.hasFile("precious") {
					t.Errorf("%s: it cannot be deleted for good", what)
				}
				b.clean(t)
			})
		}
	}
}

// The queue asks thousands of questions about a move only if it has to. A server that gives an error for each of them
// makes everything unclear, and that must not take much longer than what goes well.
func TestManyDoubts(t *testing.T) {
	const many = 300
	took := map[string]uint64{} // the allocations, which do not depend on the speed of the computer
	for _, how := range []string{"well", "badly"} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			var all []wire.Location
			for i := range many {
				all = append(all, at(there, fmt.Sprint("d/", i)))
				b.files.servers[there].put(all[i].Path, "x")
			}
			if how == "badly" {
				b.files.failing("move", 3*many, errBadLuck)
			}
			tr := b.finish(b.remove(all...).ID)
			if n := b.count("SELECT count(*) FROM doubts"); n != map[string]int{"badly": many}[how] || len(b.trash("")) == 0 {
				t.Errorf("%s: %d doubts", how, n)
			}
			if tr = b.finish(b.putBack(tr.ID).ID); tr.Files.Done != many || len(b.trash("")) != 0 || b.count("SELECT count(*) FROM doubts") != 0 {
				t.Errorf("%s: got %+v", how, tr.Files)
			}
		})
		runtime.ReadMemStats(&after)
		took[how] = after.Mallocs - before.Mallocs
	}
	t.Logf("without answers it takes %d allocations, and otherwise %d", took["badly"], took["well"])
	if took["badly"] > 5*took["well"] { // it is about three times as much
		t.Errorf("without answers it takes %d allocations, and otherwise %d", took["badly"], took["well"])
	}
}

// A delete has no answer, and its folder is in the trash. The user tries again, which the server refuses for the new
// folder with the old name. Or he has tried to bring the first one back. In both cases, the new one is no proof that the
// first one has never left.
func TestNeverLeftIsAboutTheSameThing(t *testing.T) {
	for _, how := range []string{"refused", "a copy with the same time"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.stamps = map[string]time.Time{}
			v.put("k/a", "precious")
			v.put("k/b", "b")
			b.finish(b.remove(at(there, "k/a")).ID)
			inside := b.entry("k/a").ID
			b.files.set(func() { v.timeOf("k") })
			stamp := v.stamps["k"]
			b.lose(1)
			deleted := b.finish(b.remove(at(there, "k")).ID)
			first := b.entry("k").ID
			b.files.set(func() { v.put("k/new", "new") })
			if how == "refused" {
				b.files.refuse = func(Move) error { return &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no"), Lasting: true} }
				for range 3 {
					b.again(deleted.ID)
				}
				b.files.refuse = nil
			} else {
				b.files.set(func() { v.stamps["k"] = stamp })
			}
			b.files.failing("after move", 4, errBadLuck) // the first one says that the name is taken
			if tr := b.finish(b.restoreOne("k").ID); tr.Files.Failed != 1 || v.files["k (2)/b"] == nil {
				t.Fatalf("%s: got %+v", how, tr.Files)
			}
			tr, err := b.RestoreTrash(t.Context(), []string{first})
			if err != nil {
				t.Fatal(err)
			}
			if tr = b.finish(tr.ID); len(tr.Warnings) != 0 {
				t.Errorf("%s: got %q", how, tr.Warnings)
			}
			b.wantTrue(how)
			b.eraseOne(first)
			b.wantPlace(how, inside, "k (2)/.filebridge-trash/op/a", "precious")
			if len(b.trash("")) != 1 {
				t.Errorf("%s: in the trash are %q", how, b.inTrash())
			}
			b.clean(t)
		})
	}
}

// A delete has no answer, and by the time that the user tries it again, another transfer has taken the thing, or its
// folder has another name.
func TestDeleteAgainAfterOthers(t *testing.T) {
	for _, test := range []struct {
		name  string
		other func(b *bench)
	}{
		{"deleted", func(b *bench) { b.finish(b.remove(at(there, "d/f")).ID) }},
		{"deleted with its folder", func(b *bench) { b.finish(b.remove(at(there, "d")).ID) }},
		{"renamed", func(b *bench) { b.rename("d", "e") }},
	} {
		for _, happened := range []bool{false, true} {
			for _, isNew := range []bool{false, true} { // whether something else has the old name by then
				synctest.Test(t, func(t *testing.T) {
					what := fmt.Sprintf("%s, happened %v, new %v", test.name, happened, isNew)
					b := newBench(t)
					v := b.files.servers[there]
					v.put("d/f", "precious")
					v.put("d/g", "g")
					b.unanswered(happened)
					deleted := b.finish(b.remove(at(there, "d/f")).ID)
					first := b.entry("d/f").ID
					if happened && test.name == "deleted" {
						b.files.set(func() { v.put("d/f", "second") })
					}
					test.other(b)
					if isNew {
						b.files.set(func() { v.put("d/f", "new") })
					}
					before := b.count("SELECT count(*) FROM trash")
					folder := ""
					for _, e := range b.trash("") {
						if e.ID == first {
							folder, _ = split(e.Place)
						}
					}
					tr := b.again(deleted.ID)
					it := one(t, b.items(tr.ID, ""))
					b.wantTrue(what)
					isLeft := slices.ContainsFunc(b.trash(""), func(e wire.TrashEntry) bool { return e.ID == first })
					switch {
					case len(tr.Warnings) != 0 || isLeft != happened || !b.hasFile("precious"):
						t.Errorf("%s: %s, %+v, %q, and in the trash are %q", what, it.State, it.Error, tr.Warnings, b.inTrash())
					case happened: // that was the thing, and what is new is none of its business
						if it.State != wire.ItemDone || isNew && v.files["d/f"] == nil || b.count("SELECT count(*) FROM trash") != before {
							t.Errorf("%s: %s, %+v", what, it.State, it.Error)
						}
					case isNew:
						if it.State != wire.ItemDone || v.files["d/f"] != nil {
							t.Errorf("%s: %s, %+v", what, it.State, it.Error)
						}
					case it.State != wire.ItemFailed || it.Error.Code != wire.CodePathNotFound || v.folders[folder]: // nobody else knows it
						t.Errorf("%s: %s, %+v, %s is there: %v", what, it.State, it.Error, folder, v.folders[folder])
					}
					if n := b.count("SELECT count(*) FROM doubts"); n != 0 {
						t.Errorf("%s: %d doubts are left", what, n)
					}
					b.clean(t)
				})
			}
		}
	}
}

// Nobody knows about a delete, and its server may still be at it for minutes. Whoever puts the things back waits for
// that, but the others that use the same connection do not.
func TestPutBackWaitsAlone(t *testing.T) {
	for _, how := range []string{"restore", "erase", "delete again", "delete again after another one"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			var all []wire.Location
			for i := range 20 {
				all = append(all, at(there, fmt.Sprint("d/", i)))
				v.put(all[i].Path, "x")
			}
			v.put("e/f", "copied")
			b.files.servers[here].put("to/", "")
			b.files.failing("move", 3*len(all), errBadLuck)
			deleted := b.finish(b.remove(all...).ID)
			if how == "delete again after another one" {
				b.files.set(func() { b.files.hook = nil })
				b.finish(b.remove(at(there, "d")).ID)
			}
			last := time.Now()
			b.files.before("move", func() error {
				if time.Since(last) < 5*time.Minute {
					return wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork)
				}
				return nil
			})
			var tr wire.Transfer
			var err error
			switch how {
			case "restore":
				tr = b.putBack(deleted.ID)
			case "erase":
				var ids []string
				for _, e := range b.trash("") {
					ids = append(ids, e.ID)
				}
				tr, err = b.EraseTrash(t.Context(), wire.EraseTrash{IDs: ids})
			default:
				tr, err = b.Retry(t.Context(), deleted.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			begin := time.Now()
			b.finish(b.create("", at(here, "to"), at(there, "e")).ID)
			if waited := time.Since(begin); waited > time.Second {
				t.Errorf("%s: a copy over the same connection has waited for %v", how, waited)
			}
			tr = b.finish(tr.ID)
			if waited := time.Since(last); waited < 5*time.Minute || waited > 6*time.Minute {
				t.Errorf("%s: it has ended after %v", how, waited)
			}
			for _, it := range b.items(tr.ID, "") {
				if it.Attempts > 1 {
					t.Errorf("%s: %+v, %+v", how, it, it.Error)
				}
			}
			b.clean(t)
		})
	}
}

// An entry was taken off the list that has a problem. That says nothing about another one with the same old place.
func TestForgetOneOfTwo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("d/f", "precious")
		b.files.servers[there].put("d/g", "g")
		b.unanswered(false)
		b.finish(b.remove(at(there, "d/f")).ID)
		first := b.entry("d/f").ID
		b.finish(b.remove(at(there, "d/f")).ID)
		b.mustWrite(`UPDATE trash SET problem = '{"code":"changed"}' WHERE n = (SELECT max(n) FROM trash)`)
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.newest().ID}}); err != nil {
			t.Fatal(err)
		}
		if e := one(t, b.trash("")); e.ID != first || !e.Unclear {
			t.Errorf("got %+v", e)
		}
		b.clean(t)
	})
}

// A file was put back without an answer, deleted again, and put back once more. When the user tries the first restore
// again, or chooses the second entry, nothing is at any of its places. Nobody may say then that it is in the trash. The
// same if the first delete has never happened.
func TestNothingIsAtBothPlaces(t *testing.T) {
	for _, how := range []string{"try again", "erase", "never deleted, erase"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/f", "precious")
			v.put("d/g", "g")
			isNever := how == "never deleted, erase"
			if isNever {
				b.unanswered(false)
			}
			b.finish(b.remove(at(there, "d/f")).ID)
			first := b.entry("d/f").ID
			var back wire.Transfer
			if !isNever {
				b.lose(1)
				back = b.finish(b.restoreOne("d/f").ID)
			}
			b.finish(b.remove(at(there, "d/f")).ID)
			second := b.newest().ID
			b.lose(1)
			tr, err := b.RestoreTrash(t.Context(), []string{second})
			if err != nil {
				t.Fatal(err)
			}
			b.finish(tr.ID)
			if how == "try again" {
				tr = b.again(back.ID)
				if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || len(tr.Warnings) != 0 {
					t.Errorf("%s: %s, %q", how, it.State, tr.Warnings)
				}
			} else {
				b.eraseOne(second)
			}
			b.wantUnknown(how, first)
			// Whoever chooses it is rid of it.
			if slices.Contains(b.ids(), first) {
				b.eraseOne(first)
			}
			if slices.Contains(b.ids(), first) || !b.hasFile("precious") {
				t.Errorf("%s: in the trash are %q", how, b.inTrash())
			}
			b.clean(t)
		})
	}
}

func (b *bench) ids() (ids []string) {
	b.t.Helper()
	for _, e := range b.trash("") {
		ids = append(ids, e.ID)
	}
	return ids
}

// wantUnknown makes sure that the list does not say of an entry that it is at its place: it is unclear, or known to be
// missing, or gone.
func (b *bench) wantUnknown(what, id string) {
	b.t.Helper()
	for _, e := range b.trash("") {
		if e.ID == id && !e.Unclear && (e.Problem == nil || e.Problem.Code != wire.CodePathNotFound) {
			b.t.Errorf("%s: got %+v, %+v", what, e, e.Problem)
		}
	}
}

// A folder was deleted without an answer, and there is a new one. When the first one is put back, it is clear that it was
// in the trash. Nobody has to ask about its old name any more to find out about what was inside of it.
func TestWhatIsPutBackWasThere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "a")
		v.put("k/b", "precious")
		v.put("k/c", "c")
		b.finish(b.remove(at(there, "k/a")).ID)
		b.lose(1)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { v.put("k/new", "new") })
		b.finish(b.restoreOne("k").ID)
		b.finish(b.remove(at(there, "k")).ID)
		b.lose(1)
		b.finish(b.remove(at(there, "k (2)/b")).ID)
		if it := b.eraseOne(b.entry("k (2)/b").ID); it.State != wire.ItemDone || b.hasFile("precious") {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.clean(t)
	})
}

// Two transfers have put the same thing back without an answer, and then the folder around its old place in the trash is
// chosen. When it turns out that the thing is back, nobody is in doubt about the second time.
func TestPutBackTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "precious")
		v.put("k/b", "b")
		b.finish(b.remove(at(there, "k/a")).ID)
		b.finish(b.remove(at(there, "k")).ID)
		b.unanswered(false)
		back := b.finish(b.restoreOne("k/a").ID)
		b.lose(1)
		b.finish(b.restoreOne("k/a").ID)
		b.again(back.ID)
		if it := b.eraseOne(b.entry("k").ID); it.State != wire.ItemDone || len(b.trash("")) != 0 {
			t.Errorf("%s, %+v, and in the trash are %q", it.State, it.Error, b.inTrash())
		}
		if v.files["k/a"] == nil {
			t.Error("it was back, and is gone for good")
		}
		b.clean(t)
	})
}

// The same, but the other transfer has deleted the thing for good since. Then nobody can say that the first delete has
// worked.
func TestDeleteAgainAfterItIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/f", "f")
		v.put("d/g", "g")
		b.unanswered(false)
		deleted := b.finish(b.remove(at(there, "d/f")).ID)
		first := b.entry("d/f").ID
		b.finish(b.remove(at(there, "d/f")).ID)
		b.eraseOne(b.newest().ID)
		if it := one(t, b.items(b.again(deleted.ID).ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodePathNotFound {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.wantUnknown("afterwards", first)
		b.clean(t)
	})
}

// The same, and before all that, something was moved into the folder without an answer. That has gone along each time.
func TestWhatIsPutBackHeldIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("s/a", "precious")
		v.put("s/b", "b")
		v.put("k/c", "c")
		b.finish(b.remove(at(there, "s/a")).ID)
		id := b.entry("s/a").ID
		b.lose(1)
		b.finish(b.move(at(there, "k"), at(there, "s")).ID)
		b.lose(1)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { v.put("k/new", "new"); v.put("s/new", "new") })
		b.finish(b.restoreOne("k").ID)
		b.findOut(id)
		b.wantPlace("found out", id, "k (2)/s/.filebridge-trash/op/a", "precious")
		b.clean(t)
	})
}

// A folder was deleted without an answer, and then a new one with its name, which was put back without an answer. That the
// first one is in the trash says nothing about where the second one is.
func TestTheSecondOfTwoIsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "a")
		b.lose(1)
		b.finish(b.remove(at(there, "k")).ID)
		first := b.newest().ID
		b.files.set(func() { v.put("k/b", "precious") })
		b.finish(b.remove(at(there, "k")).ID)
		second := b.newest().ID
		b.lose(1)
		tr, err := b.RestoreTrash(t.Context(), []string{second})
		if err != nil {
			t.Fatal(err)
		}
		b.finish(tr.ID)
		b.findOut(first)
		b.wantTrue("the first one is found")
		if slices.Contains(b.ids(), second) || v.files["k/b"] == nil {
			t.Errorf("the second one is back, but in the trash are %q", b.inTrash())
		}
		if it := b.eraseOne(first); it.State != wire.ItemDone || len(b.trash("")) != 0 {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.clean(t)
	})
}

// One delete takes something out of both folders between which nobody can decide. So there is a folder of this operation
// in each of the two, and what is in the one has not come from the other.
func TestOneOperationInBothFolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"k/a", "k/b", "k/c"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "k/a")).ID)
		first := b.entry("k/a").ID
		b.lose(1)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { v.put("k/new", "new"); v.put("k/x", "x") })
		b.finish(b.restoreOne("k").ID)
		b.finish(b.remove(at(there, "k/new"), at(there, "k (2)/b")).ID)
		id := b.entry("k/new").ID
		b.findOut(first)
		b.wantPlace("in the new one", id, "k/.filebridge-trash/op/new", "new")
		b.wantPlace("in the old one", first, "k (2)/.filebridge-trash/op/a", "k/a")
		b.clean(t)
	})
}

// A delete is tried again and takes another name in the trash. What nobody knows about the first try stays unclear.
func TestDeleteAgainUnderAnotherName(t *testing.T) {
	// Nobody knows where the folder is in which the first one was to go.
	for _, isRenamed := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("k/f", "precious")
			v.put("k/g", "g")
			b.unanswered(false)
			deleted := b.finish(b.remove(at(there, "k/f")).ID)
			first := b.entry("k/f").ID
			b.unanswered(isRenamed)
			b.rename("k", "m")
			if isRenamed {
				b.files.set(func() { v.put("k/f", "new") })
			}
			if tr := b.again(deleted.ID); tr.Files.Done != 1 || len(b.trash("")) != 2 {
				t.Errorf("renamed %v: got %+v, and in the trash are %q", isRenamed, tr.Files, b.inTrash())
			}
			it := b.eraseOne(first)
			// Both folders have one of this operation then, and nobody can tell which one is meant.
			if want := map[bool]wire.ItemState{false: wire.ItemSkipped, true: wire.ItemFailed}[isRenamed]; it.State != want || !b.hasFile("precious") {
				t.Errorf("renamed %v: %s, %+v", isRenamed, it.State, it.Error)
			}
			b.wantTrue(fmt.Sprint("renamed ", isRenamed))
			b.clean(t)
		})
	}
	// The server has said that there is something at both places, and later that nothing has happened.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		b.files.errorsAt("move", ErrPartly, ErrPartly, ErrPartly)
		deleted := b.finish(b.remove(at(there, "d")).ID)
		if tr := b.again(deleted.ID); tr.Files.Done != 1 || len(b.trash("")) != 2 {
			t.Errorf("got %+v, and in the trash are %q", tr.Files, b.inTrash())
		}
		b.wantTrue("under another name")
		b.clean(t)
	})
	// It gets the same name, because nothing has it.
	for _, isAnswered := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/f", "f")
			b.unanswered(false)
			deleted := b.finish(b.remove(at(there, "d/f")).ID)
			b.files.set(func() { v.files["d/f"] = &data{text: "written since", mtime: time.Unix(5, 0)} })
			if !isAnswered {
				b.files.errorsAt("after move c_1:d/f", nil, errBadLuck, errBadLuck, errBadLuck) // the first one only asks
			}
			b.again(deleted.ID)
			if e := one(t, b.trash("")); e.Unclear == isAnswered || !b.hasFile("written since") {
				t.Errorf("answered %v: got %+v", isAnswered, e)
			}
			if !isAnswered {
				b.eraseOne(b.newest().ID)
			}
			if n := b.count("SELECT count(*) FROM doubts"); n != 0 {
				t.Errorf("answered %v: %d doubts are left", isAnswered, n)
			}
			b.clean(t)
		})
	}
}

// A delete has worked, but nobody knows it. Then the user tries again, which the server refuses for something new with the
// old name, and another program empties the trash. That something is at the old place is no proof.
func TestNeverLeftAfterAnotherTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/f", "f")
		b.lose(1)
		deleted := b.finish(b.remove(at(there, "d/f")).ID)
		b.files.set(func() { v.files["d/f"] = &data{text: "something new", mtime: time.Unix(5, 0)} })
		b.files.refuse = func(Move) error { return &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no"), Lasting: true} }
		b.again(deleted.ID)
		b.files.refuse = nil
		b.files.set(func() { b.files.unlink(v, b.entryPlace("d/f")) })
		if tr := b.finish(b.restoreOne("d/f").ID); tr.Files.Failed != 1 || len(tr.Warnings) != 0 || len(b.trash("")) != 1 {
			t.Errorf("got %+v, %q", tr.Files, tr.Warnings)
		}
		b.clean(t)
	})
}

// Something is put back without an answer, and another program takes it away from there. The next try can only guess that
// it was back, so its entry stays, and nobody says that it is in the trash.
func TestPutBackAndTakenAway(t *testing.T) {
	for _, times := range []int{1, 3} { // how often there is no answer
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/f", "f")
			v.put("d/g", "g")
			b.finish(b.remove(at(there, "d/f")).ID)
			left := times
			b.files.before("after move", func() error {
				b.files.set(func() { delete(v.files, "d/f") })
				if left--; left < 0 {
					return nil
				}
				return errBadLuck
			})
			back := b.finish(b.restoreOne("d/f").ID)
			if times == 3 {
				back = b.again(back.ID)
			}
			if back.Files.Done != 1 || len(back.Warnings) != 1 {
				t.Errorf("%d times: got %+v, %q", times, back.Files, back.Warnings)
			}
			if e := b.entry("d/f"); !e.Unclear {
				t.Errorf("%d times: got %+v", times, e)
			}
			b.clean(t)
		})
	}
}

// What was in doubt goes from the list, or is found out. Then the doubts go that others have needed for it.
func TestNeededDoubtsGo(t *testing.T) {
	for _, test := range []struct {
		name string
		do   func(b *bench)
	}{
		{"never left", func(b *bench) {
			b.unanswered(false)
			b.finish(b.remove(at(there, "k/f")).ID)
			b.unanswered(false)
			b.finish(b.move(at(there, "t"), at(there, "k/f")).ID)
			b.finish(b.restoreOne("k/f").ID)
		}},
		{"refused", func(b *bench) {
			b.finish(b.remove(at(there, "k/f")).ID)
			b.finish(b.move(at(there, "t"), at(there, "k/.filebridge-trash")).ID)
			b.unanswered(false)
			back := b.finish(b.restoreOne("k/f").ID)
			b.unanswered(false)
			b.rename("k", "m")
			b.files.refuse = func(Move) error { return &Refused{Err: errBadLuck, Lasting: true} }
			b.again(back.ID)
		}},
		{"put back", func(b *bench) {
			b.finish(b.remove(at(there, "k/f")).ID)
			b.finish(b.move(at(there, "t"), at(there, "k/.filebridge-trash")).ID)
			b.unanswered(false)
			back := b.finish(b.restoreOne("k/f").ID)
			b.unanswered(false)
			b.rename("k", "m")
			b.again(back.ID)
		}},
		{"deleted", func(b *bench) {
			b.finish(b.remove(at(there, "k/f")).ID)
			b.unanswered(true)
			b.finish(b.restoreOne("k/f").ID)
			b.unanswered(false)
			deleted := b.finish(b.remove(at(there, "k/f")).ID)
			if _, err := b.ForgetEntries(b.t.Context(), wire.ForgetTrash{IDs: []string{b.trash("")[1].ID}}); err != nil {
				b.t.Fatal(err)
			}
			b.again(deleted.ID)
		}},
		{"with the folder around it", func(b *bench) {
			b.unanswered(true)
			b.finish(b.remove(at(there, "k/f")).ID)
			b.finish(b.remove(at(there, "k")).ID)
			if tr := b.finish(b.empty().ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
				b.t.Errorf("got %+v, and in the trash are %q", tr.Files, b.inTrash())
			}
		}},
		{"with the folder of its other place", func(b *bench) {
			b.finish(b.remove(at(there, "k/f")).ID)
			b.unanswered(false)
			b.finish(b.move(at(there, "m"), at(there, "k")).ID)
			b.finish(b.remove(at(there, "m")).ID) // which can hold it
			b.mustWrite(`UPDATE trash SET problem = '{"code":"changed"}' WHERE path = 'k/f'`)
			if _, err := b.ForgetEntries(b.t.Context(), wire.ForgetTrash{IDs: []string{b.entry("k/f").ID}}); err != nil {
				b.t.Fatal(err)
			}
			b.finish(b.restoreOne("m").ID)
		}},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			for _, path := range []string{"k/f", "k/g", "m/x", "t/"} {
				b.files.servers[there].put(path, path)
			}
			test.do(b)
			if n := b.count("SELECT count(*) FROM doubts"); n != 0 {
				t.Errorf("%s: %d doubts are about nothing", test.name, n)
			}
			b.clean(t)
		})
	}
}

// A part of something has got other places than the whole, because it was found there. When nobody is in doubt about the
// part any more, nobody needs the whole.
func TestWholeGoesWithItsLastPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		const operation = ".filebridge-trash/2026-12-23_140322_k3v9qx2m7abc"
		b.mustWrite(`INSERT INTO doubts (id, item, step, connection, source, target, ignore_case, last) VALUES
			('w', 1, 'move', 'c_1', 'm/s', 'n/s', 0, 1),
			('w/1', 0, 'move', 'c_1', 'x/` + operation + `', 'y/` + operation + `', 0, 9223372036854775807),
			('w/2', 0, 'move', 'c_1', 'k/s/` + operation + `', 't/s/` + operation + `', 0, 9223372036854775807)`)
		b.mustWrite(`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at)
			VALUES ('e', 0, 't_k3v9qx2m7abc', 0, 'c_1', 'k/s/a', 'k/s/` + operation + `/a', '` + key("k/s/"+operation+"/a", true) + `', 'file', 1)`)
		for _, test := range []struct {
			part string
			left int
		}{{"w/1", 2}, {"w/2", 0}} {
			err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
				var changed places
				if err := endDoubts(tx, &changed, "id = ?", test.part); err != nil {
					return err
				}
				return dropDoubts(tx, changed)
			})
			if err != nil {
				t.Fatal(err)
			}
			if n := b.count("SELECT count(*) FROM doubts"); n != test.left {
				t.Errorf("without %s, %d are left, want %d", test.part, n, test.left)
			}
		}
	})
}

// Nobody knows where a folder is, and the user takes it off the list. Something in it was deleted without an answer too,
// and as long as that is in the list, a look at its old place alone proves nothing.
func TestForgetTheFolderAround(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "precious")
		v.put("k/b", "b")
		b.lose(1)
		b.finish(b.remove(at(there, "k/a")).ID)
		inside := b.entry("k/a").ID
		b.lose(1)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { v.put("k/a", "from a backup") })
		b.mustWrite(`UPDATE trash SET problem = '{"code":"changed"}' WHERE path = 'k'`)
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("k").ID}}); err != nil {
			t.Fatal(err)
		}
		if it := b.eraseOne(inside); it.State == wire.ItemSkipped || !slices.Contains(b.ids(), inside) {
			t.Errorf("it is in the trash, but %s, %+v", it.State, it.Error)
		}
		b.clean(t)
	})
	// Something was to come back into it, out of a trash that is somewhere else by now.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "precious")
		v.put("k/b", "b")
		v.put("saved/", "")
		b.finish(b.remove(at(there, "k/a")).ID)
		b.finish(b.move(at(there, "saved"), at(there, "k/.filebridge-trash")).ID)
		b.lose(1)
		b.finish(b.restoreOne("k/a").ID)
		b.lose(1)
		b.finish(b.remove(at(there, "k")).ID)
		b.mustWrite(`UPDATE trash SET problem = '{"code":"changed"}' WHERE path = 'k'`)
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("k").ID}}); err != nil {
			t.Fatal(err)
		}
		if it := b.eraseOne(b.entry("k/a").ID); it.State != wire.ItemSkipped || len(b.trash("")) != 0 || !b.hasFile("precious") {
			t.Errorf("it was back, but %s, %+v", it.State, it.Error)
		}
		b.clean(t)
	})
	// The folder was back too, and the one of the operation is gone, because the list has nothing in it any more.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "precious")
		v.put("k/b", "b")
		v.put("other", "o")
		b.finish(b.remove(at(there, "k/a")).ID)
		b.lose(1)
		b.finish(b.restoreOne("k/a").ID)
		b.files.errorsAt("after move c_1:k", errBadLuck, errBadLuck, errBadLuck)
		b.finish(b.remove(at(there, "k"), at(there, "other")).ID)
		b.lose(1)
		b.finish(b.restoreOne("k").ID)
		folder, _ := split(b.entry("k").Place)
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("k").ID}}); err != nil {
			t.Fatal(err)
		}
		b.eraseOne(b.entry("other").ID)
		if v.folders[folder] {
			t.Fatalf("%s is still there", folder)
		}
		if it := b.eraseOne(b.entry("k/a").ID); it.State != wire.ItemSkipped || len(b.trash("")) != 0 || v.files["k/a"] == nil {
			t.Errorf("both were back, but %s, %+v", it.State, it.Error)
		}
		b.clean(t)
	})
}

// Something was moved without an answer, and later another folder has got its old name, with something of which nobody
// knows either whether it is in the trash. When it turns out that the first one has gone, both places of the second
// thing are where they were.
func TestOtherDoubtsThatCameLater(t *testing.T) {
	for _, how := range []string{"delete", "move"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.stamps = map[string]time.Time{}
			for _, path := range []string{"k/a", "k/b", "m/c", "s/x", "s/y"} {
				v.put(path, path)
			}
			if how == "delete" {
				b.unanswered(false)
				b.finish(b.remove(at(there, "k/a")).ID)
			} else {
				b.finish(b.remove(at(there, "s/x")).ID)
			}
			id := b.newest().ID
			b.lose(1)
			moved := b.finish(b.remove(at(there, "m")).ID)
			if how == "delete" {
				b.rename("k", "m")
			} else {
				b.files.set(func() { v.put("m/new", "new") })
				b.lose(1)
				b.finish(b.move(at(there, "m"), at(there, "s")).ID)
			}
			b.files.failing("move", 1, errBadLuck)
			b.again(moved.ID)
			if n := b.count("SELECT count(*) FROM doubts WHERE source LIKE '.filebridge-trash/%' OR target LIKE '.filebridge-trash/%/%/s%'"); n != 0 {
				t.Errorf("%s: %d doubts are about the first one by now", how, n)
			}
			if it := b.eraseOne(id); how == "delete" && it.State != wire.ItemSkipped || how == "move" && it.State != wire.ItemDone && b.eraseOne(id).State != wire.ItemDone {
				t.Errorf("%s: %s, %+v", how, it.State, it.Error)
			}
			if slices.Contains(b.ids(), id) {
				t.Errorf("%s: in the trash are %q", how, b.inTrash())
			}
			b.clean(t)
		})
	}
}

// A folder with a trash in it was moved without an answer, and then deleted without one. The user tries the move again, and
// again gets no answer. As long as nobody knows about the delete, another folder at the first place says nothing about the
// move: the delete can have taken the first folder along.
func TestMoveTriedAgainAfterADelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"m/sub/e", "m/sub/f", "k/other"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "m/sub/e")).ID)
		first := b.newest().ID
		b.lose(1)
		moved := b.finish(b.move(at(there, "k"), at(there, "m/sub")).ID)
		b.lose(1)
		b.finish(b.remove(at(there, "k/sub")).ID)
		isAway := true
		b.files.before("look", func() error {
			if isAway {
				return errTimeout
			}
			return nil
		})
		b.again(moved.ID)
		isAway = false
		b.files.set(func() { v.put("m/sub/new", "new") })
		b.files.failing("move c_1:k/sub", 3, errBadLuck) // the questions about the delete
		b.eraseOne(b.entry("k/sub").ID)
		b.wantPlace("after an erase", first, "k/.filebridge-trash/op/sub/.filebridge-trash/op/e", "m/sub/e")
		b.clean(t)
	})
}

// A delete has not worked, and then the thing gets another name without an answer. The next try of that finds out, and
// the delete is then about the new name.
func TestDeletedAndThenRenamed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "precious")
		b.unanswered(false)
		b.finish(b.remove(at(there, "k")).ID)
		b.lose(1)
		renamed := b.rename("k", "m")
		b.again(renamed.ID)
		if it := b.eraseOne(b.entry("k").ID); it.State != wire.ItemSkipped || len(b.trash("")) != 0 || v.files["m/a"] == nil {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.clean(t)
	})
}

// Both places of something are in the trash, and nothing is there, nor the folders around them. That can also be a disk
// that is not mounted, so nobody has found out anything.
func TestNothingIsThereWithoutTheDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/f", "f")
		v.put("d/g", "g")
		b.unanswered(false)
		b.finish(b.remove(at(there, "d/f")).ID)
		first := b.entry("d/f").ID
		b.finish(b.remove(at(there, "d/f")).ID)
		b.files.set(func() { v.rename("d", "elsewhere"); v.put("d/", "") })
		if it := b.eraseOne(first); it.State != wire.ItemFailed || !b.trash("")[1].Unclear {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.files.set(func() { delete(v.folders, "d"); v.rename("elsewhere", "d") })
		if it := b.eraseOne(first); it.State != wire.ItemSkipped {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.clean(t)
	})
}

// The folder of an entry has got another place without an answer, and by now the thing is not there either. Whoever chooses
// it reads that, and not only where the folder is.
func TestFoundAndMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "a")
		v.put("k/b", "b")
		b.finish(b.remove(at(there, "k/a")).ID)
		b.lose(1)
		b.finish(b.restoreOne("k/a").ID)
		b.lose(1)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { delete(v.files, b.entryPlace("k")+"/a") }) // another program
		id := b.entry("k/a").ID
		if it := b.eraseOne(id); it.State != wire.ItemFailed || it.Error.Code != wire.CodePathNotFound {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.wantUnknown("afterwards", id)
		b.clean(t)
	})
}

// entryPlace is where the list has something. The caller can hold the lock of the files.
func (b *bench) entryPlace(path string) (place string) {
	b.t.Helper()
	err := b.db.Read(b.t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT place FROM trash WHERE path = ?", path).Scan(&place)
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return place
}

// A folder was deleted and put back, both without an answer, and got another name because there is a new one. When the
// delete is tried again, nothing is at its place in the trash. But it was there, and it has gone from there with
// everything in it.
func TestDeleteAgainAfterItWasPutBack(t *testing.T) {
	for _, isAnswered := range []bool{true, false} { // whether the first question gets an answer
		synctest.Test(t, func(t *testing.T) {
			what := fmt.Sprint("answered ", isAnswered)
			b := newBench(t)
			v := b.files.servers[there]
			v.stamps = map[string]time.Time{}
			v.put("k/a", "precious")
			v.put("k/b", "b")
			b.finish(b.remove(at(there, "k/a")).ID)
			inside := b.entry("k/a").ID
			b.lose(1)
			deleted := b.finish(b.remove(at(there, "k")).ID)
			b.files.set(func() { v.put("k/new", "new") })
			b.files.failing("after move", 4, errBadLuck) // the first one says that the name is taken
			b.finish(b.restoreOne("k").ID)
			if !isAnswered {
				b.files.failing("move", 1, errBadLuck)
			}
			if tr := b.again(deleted.ID); tr.Files.Done != 1 || v.files["k/new"] != nil || v.files["k (2)/b"] == nil {
				t.Errorf("%s: got %+v, %+v", what, tr.Files, b.items(tr.ID, "")[0].Error)
			}
			b.wantTrue(what)
			b.findOut(inside)
			b.wantPlace(what, inside, "k (2)/.filebridge-trash/op/a", "precious")
			b.clean(t)
		})
	}
}

// To find out about a folder, the server is asked twice for it, and once for each folder of an operation in it. If nobody
// can say where it is, only those are of interest that hold something chosen.
func TestQuestionsAboutAFolder(t *testing.T) {
	for _, isNew := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			for _, path := range []string{"k/a", "k/sub/c", "k/b"} {
				v.put(path, path)
				if path != "k/b" {
					b.finish(b.remove(at(there, path)).ID)
				}
			}
			b.lose(1)
			b.finish(b.remove(at(there, "k")).ID)
			if isNew {
				b.files.set(func() { v.put("k/new", "new") })
			}
			before := b.files.count("move") + b.files.count("has") + b.files.count("look")
			b.findOut(b.entry("k/a").ID)
			if n := b.files.count("move") + b.files.count("has") + b.files.count("look") - before; n != map[bool]int{false: 4, true: 2}[isNew] {
				t.Errorf("new %v: %d requests", isNew, n)
			}
			b.clean(t)
		})
	}
}
