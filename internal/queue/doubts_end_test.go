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

// lose makes the server do the next moves without an answer, as often as the queue tries.
func (b *bench) lose(moves int) { b.files.failing("after move", moves*3, errBadLuck) }

// rename gives something another name in its folder.
func (b *bench) rename(path, name string) wire.Transfer {
	b.t.Helper()
	at := at(there, path)
	return b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at), Target: new(above(at)), Name: name}).ID)
}

// eraseOne deletes one entry for good and returns the item of that.
func (b *bench) eraseOne(id string) wire.TransferItem {
	b.t.Helper()
	tr, err := b.EraseTrash(b.t.Context(), wire.EraseTrash{IDs: []string{id}})
	if err != nil {
		b.t.Fatal(err)
	}
	return one(b.t, b.items(b.finish(tr.ID).ID, ""))
}

// wantPlace makes sure that the list has an entry at a place, that it is certain about that, and that a file with this
// content is there.
func (b *bench) wantPlace(what, id, place, text string) {
	b.t.Helper()
	for _, e := range b.trash("") {
		if e.ID != id {
			continue
		}
		var got *data
		b.files.set(func() { got = b.files.servers[there].files[e.Place] })
		if plainPath(e.Place) != place || e.Unclear || got == nil || got.text != text {
			b.t.Errorf("%s: %q is at %s, unclear %v, and there is %+v", what, text, plainPath(e.Place), e.Unclear, got)
		}
		return
	}
	b.t.Errorf("%s: %q is not in the list any more", what, text)
}

// A folder is deleted without an answer, and somebody makes a new one with its name. The user deletes that too, with
// the same transfer or with another one. What was in the trash of the first folder is in the first one, and it must
// not go for good before the list has shown that.
func TestOldEntriesStayWithTheirFolder(t *testing.T) {
	for _, test := range []struct {
		name string
		then func(b *bench, first string) // deletes the second folder
	}{
		{"the same transfer again", func(b *bench, first string) {
			for tr := b.again(first); tr.Files.Failed > 0; tr = b.again(first) { // it reads that there is something at both places
			}
		}},
		{"another transfer", func(b *bench, _ string) { b.finish(b.remove(at(there, "top/k")).ID) }},
	} {
		for _, chosen := range []string{"first", "second", "inside"} {
			synctest.Test(t, func(t *testing.T) {
				what := test.name + ", " + chosen
				b := newBench(t)
				v := b.files.servers[there]
				v.stamps = map[string]time.Time{} // each folder has a time of its own
				v.put("top/k/a", "precious")
				v.put("top/k/b", "b")
				b.finish(b.remove(at(there, "top/k/a")).ID)
				inside := b.entry("top/k/a").ID
				b.lose(1)
				tr := b.finish(b.remove(at(there, "top/k")).ID)
				first := b.entry("top/k").ID
				b.files.set(func() { v.put("top/k/new", "new") })
				test.then(b, tr.ID)
				if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != 3 {
					t.Errorf("%s: nobody knows which of the two has it, but %+v", what, got)
				}
				id := map[string]string{"first": first, "inside": inside}[chosen]
				for _, e := range b.trash("") {
					if id == "" && e.ID != first && e.ID != inside {
						id = e.ID
					}
				}
				it := b.eraseOne(id)
				if chosen != "second" && it.State != wire.ItemFailed {
					t.Errorf("%s: %s", what, it.State)
				}
				b.wantPlace(what, inside, "top/.filebridge-trash/op/k/.filebridge-trash/op/a", "precious")
				if got := b.eraseOne(first); got.State != wire.ItemDone || len(b.trash("")) > 1 {
					t.Errorf("%s: %+v, and in the trash are %q", what, got.Error, b.inTrash())
				}
				b.clean(t)
			})
		}
	}
}

// A folder is renamed without an answer, and only then deleted. Its old name is in use again. By its new name, nobody
// could see that something was deleted out of it before.
func TestOldEntriesOfWhatWasRenamed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/sub/a", "precious")
		v.put("k/sub/b", "b")
		b.finish(b.remove(at(there, "k/sub/a")).ID)
		inside := b.entry("k/sub/a").ID
		b.lose(1)
		b.rename("k", "m")
		b.files.set(func() { v.put("k/sub/new", "new") })
		b.finish(b.remove(at(there, "m/sub")).ID)
		b.finish(b.remove(at(there, "k")).ID)
		if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != 3 {
			t.Errorf("got %+v", got)
		}
		it := b.eraseOne(b.entry("m/sub").ID)
		if it.State != wire.ItemFailed || !strings.Contains(it.Error.Message, "1 other things") {
			t.Errorf("%s: %+v", it.State, it.Error)
		}
		b.wantPlace("found out", inside, "m/.filebridge-trash/op/sub/.filebridge-trash/op/a", "precious")
		if e := b.entry("k"); e.Unclear || e.Holds != 0 {
			t.Errorf("got %+v", e)
		}
		// It goes back into its folder, whose name was not known before.
		if tr := b.finish(b.restoreOne("m/sub/a").ID); tr.Files.Done != 1 {
			t.Errorf("got %+v, %q", tr.Files, b.inTrash())
		}
		b.clean(t)
	})
}

// The user has seen that a folder holds one other thing. When the erase finds out about some moves, that one has come
// back, and another one is in it. There is still one, but not the one that was chosen.
func TestEntriesAreNotOnlyCounted(t *testing.T) {
	for _, retry := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("m/a", "precious")
			v.put("m/b", "b")
			v.put("m/c", "c")
			b.finish(b.remove(at(there, "m/a")).ID)
			inside := b.entry("m/a").ID
			b.lose(1)
			b.rename("m", "k")
			b.finish(b.remove(at(there, "k/b")).ID)
			b.finish(b.remove(at(there, "k")).ID)
			b.lose(1)
			b.finish(b.restoreOne("k/b").ID)
			if e := b.entry("k"); e.Holds != 1 {
				t.Errorf("retry %v: got %+v", retry, e)
			}
			var tr wire.Transfer
			if retry { // the first try says nothing about them
				b.files.failing("folder", 100, wire.Errorf(wire.CodeRemoteError, "bad luck"))
				b.files.failing("move", 100, errBadLuck)
				tr = b.finish(b.erase("k").ID)
				b.files.set(func() { b.files.hook = nil })
				if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || !strings.Contains(it.Error.Message, "perhaps not all of") {
					t.Errorf("the first try: %s, %+v", it.State, it.Error)
				}
				tr = b.finish(b.erase("k").ID)
			} else {
				tr = b.finish(b.erase("k").ID)
			}
			if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || !strings.Contains(it.Error.Message, "1 other things") {
				t.Errorf("retry %v: %s, %+v", retry, it.State, it.Error)
			}
			b.wantPlace(fmt.Sprint("retry ", retry), inside, ".filebridge-trash/op/k/.filebridge-trash/op/a", "precious")
			_, err := b.Retry(t.Context(), tr.ID) // nobody says that he has seen it by now
			wantCode(t, err, wire.CodeChanged)
			if tr = b.finish(b.erase("k").ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
				t.Errorf("retry %v: chosen again: %+v", retry, tr.Files)
			}
			b.clean(t)
		})
	}
}

// The user has moved a trash by hand, without an answer. What is in it still goes back to where it was.
func TestOldEntriesOfATrashThatWasMoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "precious")
		v.put("d/b", "b")
		v.put("saved/", "")
		b.finish(b.remove(at(there, "d/a")).ID)
		inside := b.entry("d/a").ID
		b.lose(1)
		b.finish(b.move(at(there, "saved"), at(there, "d/.filebridge-trash")).ID)
		b.finish(b.remove(at(there, "d/b")).ID) // so there is a trash at both places
		b.eraseOne(inside)
		b.wantPlace("found out", inside, "saved/.filebridge-trash/op/a", "precious")
		if e := b.entry("d/a"); e.ID != inside {
			t.Errorf("got %+v", e)
		}
		b.clean(t)
	})
}

// Two moves of a folder have no answer, one after the other, and the first name is in use again. Whether the first one
// has worked can only be seen where the second one has ended.
func TestTwoMovesWithoutAnAnswer(t *testing.T) {
	for _, isNew := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("m/a", "precious")
			v.put("m/b", "b")
			b.finish(b.remove(at(there, "m/a")).ID)
			inside := b.entry("m/a").ID
			b.lose(1)
			b.rename("m", "n")
			b.lose(1)
			b.finish(b.remove(at(there, "n")).ID)
			if isNew {
				b.files.set(func() { v.put("m/new", "new") })
			}
			if it := b.eraseOne(b.entry("n").ID); it.State != wire.ItemFailed {
				t.Errorf("new %v: nobody has read that something else is in it: %s", isNew, it.State)
			}
			b.wantPlace(fmt.Sprint("new ", isNew), inside, ".filebridge-trash/op/n/.filebridge-trash/op/a", "precious")
			if e := b.entry("n/a"); e.ID != inside {
				t.Errorf("new %v: got %+v", isNew, e)
			}
			b.clean(t)
		})
	}
}

// The same, but the first move was a delete, and the second one that of a new folder with its name. Each of the two has
// its own things.
func TestTwoFoldersWithoutAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("m/a", "a")
		b.lose(1)
		b.finish(b.remove(at(there, "m")).ID)
		b.files.set(func() { v.put("m/b", "precious"); v.put("m/c", "c") })
		b.finish(b.remove(at(there, "m/b")).ID)
		inside := b.entry("m/b").ID
		b.lose(1)
		b.rename("m", "n")
		if it := b.eraseOne(b.entry("m").ID); it.State != wire.ItemDone {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.wantPlace("found out", inside, "n/.filebridge-trash/op/b", "precious")
		b.clean(t)
	})
}

// The delete of a thing and that of the folder around it have no answer, and both have new ones. As long as nobody
// knows where the folder is, a look at the old place of the thing proves nothing.
func TestDoubtsInsideOfOthers(t *testing.T) {
	for _, test := range []struct {
		name  string
		isNew bool // whether there is a new folder too
		do    func(b *bench, inside, deleted string)
	}{
		{"erase", true, func(b *bench, inside, _ string) { b.eraseOne(inside) }},
		{"erase, without a new folder", false, func(b *bench, inside, _ string) { b.eraseOne(inside) }},
		{"restore", true, func(b *bench, _, _ string) { b.finish(b.restoreOne("k/a").ID) }},
		{"the same delete again", true, func(b *bench, _, deleted string) { b.again(deleted) }},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("k/a", "precious")
			v.put("k/b", "b")
			old := *v.files["k/a"]
			b.lose(1)
			deleted := b.finish(b.remove(at(there, "k/a")).ID)
			inside := b.entry("k/a").ID
			b.lose(1)
			b.finish(b.remove(at(there, "k")).ID)
			if test.isNew { // from a backup, so it looks the same
				b.files.set(func() { v.put("k/a", "precious"); *v.files["k/a"] = old })
			}
			test.do(b, inside, deleted.ID)
			if !slices.ContainsFunc(b.trash(""), func(e wire.TrashEntry) bool { return e.ID == inside }) {
				t.Errorf("%s: the first one is in the trash, but not in the list any more", test.name)
			}
			b.files.set(func() { delete(v.files, "k/a"); delete(v.folders, "k") })
			it := b.eraseOne(inside)
			if it.State == wire.ItemFailed { // it reads that it is at another place
				it = b.eraseOne(inside)
			}
			place := b.entry("k").Place
			if left := v.inside(place); it.State != wire.ItemDone || slices.ContainsFunc(left, func(path string) bool { return strings.HasSuffix(path, "/a") }) || v.files[place+"/b"] == nil {
				t.Errorf("%s: %s, %+v, and in the folder are %q", test.name, it.State, it.Error, left)
			}
			b.clean(t)
		})
	}
}

// Not even a third program that has taken the thing away is a proof.
func TestDoubtInsideOfAnUnknown(t *testing.T) {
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
		b.files.set(func() {
			v.put("k/a", "new")
			v.rename(b.placeInTrash("precious"), "elsewhere")
		})
		b.eraseOne(inside)
		if e := b.entry("k/a"); e.ID != inside || !e.Unclear {
			t.Errorf("got %+v", e)
		}
		b.clean(t)
	})
}

// placeInTrash returns the folder of the operation in which a file with this content is. The caller holds the lock.
func (b *bench) placeInTrash(text string) string {
	for path, d := range b.files.servers[there].files {
		if folder, _ := split(path); d.text == text && isOperation(folder) {
			return folder
		}
	}
	b.t.Fatalf("%q is not in the trash", text)
	return ""
}

// Something was deleted out of a new folder before anybody has found out that the old one with its name is in the
// trash, or at another place. It has not gone along.
func TestNewerEntriesStay(t *testing.T) {
	for _, test := range []struct {
		name string
		move func(b *bench) wire.Transfer
	}{
		{"delete", func(b *bench) wire.Transfer { return b.remove(at(there, "k")) }},
		// There is nothing in the trash then.
		{"move", func(b *bench) wire.Transfer { return b.move(at(there, "t"), at(there, "k")) }},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.stamps = map[string]time.Time{}
			v.put("k/a", "a")
			v.put("t/", "")
			b.lose(1)
			moved := b.finish(test.move(b).ID)
			b.files.set(func() { v.put("k/c", "newer") })
			b.finish(b.remove(at(there, "k/c")).ID)
			b.files.failing("move", 1, errBadLuck)
			if tr := b.again(moved.ID); tr.Files.Done != 1 {
				t.Errorf("%s: got %+v", test.name, tr.Files)
			}
			b.wantPlace(test.name, b.entry("k/c").ID, "k/.filebridge-trash/op/c", "newer")
			b.clean(t)
		})
	}
	// But if the folder is moved only now, it has.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "a")
		v.put("k/c", "newer")
		b.files.failing("move", 3, errBadLuck)
		deleted := b.finish(b.remove(at(there, "k")).ID)
		b.finish(b.remove(at(there, "k/c")).ID)
		b.again(deleted.ID)
		b.wantPlace("moved later", b.entry("k/c").ID, ".filebridge-trash/op/k/.filebridge-trash/op/c", "newer")
		b.clean(t)
	})
}

// A file has the name of a folder that is perhaps in the trash. When it is deleted too, nothing goes along with it.
func TestNothingIsInsideOfAFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/sub/a", "precious")
		v.put("k/sub/b", "b")
		b.finish(b.remove(at(there, "k/sub/a")).ID)
		inside := b.entry("k/sub/a").ID
		b.lose(1)
		b.finish(b.remove(at(there, "k/sub")).ID)
		b.files.set(func() { v.put("k/sub", "a file") })
		b.finish(b.remove(at(there, "k/sub")).ID)
		b.eraseOne(inside)
		b.wantPlace("found out", inside, "k/.filebridge-trash/op/sub/.filebridge-trash/op/a", "precious")
		b.clean(t)
	})
}

// A folder was moved without an answer. Then a part of it has got another place, and the folder is gone, so that its
// two places say that it has never left. That is not true for the part.
func TestPartsAreAskedForByThemselves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/sub/a", "precious")
		v.put("k/sub/b", "b")
		v.put("k/c", "c")
		v.put("t/", "")
		b.finish(b.remove(at(there, "k/c")).ID)
		b.finish(b.remove(at(there, "k/sub/a")).ID)
		inside := b.entry("k/sub/a").ID
		b.lose(1)
		b.finish(b.move(at(there, "t"), at(there, "k")).ID)
		b.finish(b.move(at(there, ""), at(there, "t/k/sub")).ID)
		b.files.set(func() { // another program
			for _, path := range v.inside("t/k") {
				b.files.unlink(v, path)
			}
			v.put("k/new", "new")
		})
		b.eraseOne(inside)
		b.wantPlace("found out", inside, "sub/.filebridge-trash/op/a", "precious")
		b.clean(t)
	})
}

// A deletion without an answer has not happened, and somebody finds that out. Then nobody is in doubt about what was in
// the folder either.
func TestNothingHasLeft(t *testing.T) {
	for _, how := range []string{"erase", "restore", "again"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.stamps = map[string]time.Time{}
			v.put("k/a", "precious")
			v.put("k/b", "b")
			b.finish(b.remove(at(there, "k/a")).ID)
			b.files.failing("move", 3, errBadLuck)
			deleted := b.finish(b.remove(at(there, "k")).ID)
			if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != 2 {
				t.Errorf("%s: got %+v", how, got)
			}
			switch how {
			case "erase":
				b.eraseOne(b.entry("k").ID)
			case "restore":
				b.finish(b.restoreOne("k").ID)
			case "again":
				b.files.failing("move", 1, &Refused{Err: errBadLuck, Lasting: true})
				b.again(deleted.ID)
			}
			b.wantPlace(how, b.entry("k/a").ID, "k/.filebridge-trash/op/a", "precious")
			if tr := b.finish(b.empty().ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
				t.Errorf("%s: got %+v, and in the trash are %q", how, tr.Files, b.inTrash())
			}
			b.clean(t)
		})
	}
}

// A server goes on with a rename after the engine has given it up, and meanwhile the user puts the thing back. That
// it is at its old place proves nothing then.
func TestRestoreBeforeALateRename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "precious")
		v.put("b", "b")
		b.files.set(func() {
			b.files.late = func(m Move) time.Duration {
				if m.From == "b" {
					return 0
				}
				return 3 * time.Minute
			}
		})
		// It has much to do. How many questions there are depends on which of the two goes first.
		b.files.errorsAt("look c_1:a", append([]error{nil}, slices.Repeat([]error{errTimeout}, 10)...)...)
		b.finish(b.remove(at(there, "a"), at(there, "b")).ID)
		if e := b.entry("a"); !e.Unclear {
			t.Fatalf("got %+v", e)
		}
		b.files.set(func() { b.files.late, b.files.hook = nil, nil })
		back := b.finish(b.restoreOne("a").ID)
		if it := one(t, b.items(back.ID, "")); it.State != wire.ItemDone || it.Attempts != 0 || len(back.Warnings) != 0 {
			t.Errorf("got %+v, %+v, %q", it, it.Error, back.Warnings)
		}
		time.Sleep(time.Hour)
		if !slices.Equal(b.inTrash(), []string{"b"}) {
			t.Errorf("in the trash are %q", b.inTrash())
		}
		b.wantTree(there, map[string]string{"a": "precious", ".filebridge-trash/": "", plainOf(b, "b"): "", b.entry("b").Place: "b"})
		b.clean(t)
	})
	// The server has just come to its end when it is asked.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "precious")
		b.files.failing("move", 3, errBadLuck)
		b.finish(b.remove(at(there, "a")).ID)
		place := b.entry("a").Place
		b.files.before("move c_1:a", func() error {
			b.files.set(func() {
				if v.files["a"] != nil {
					v.rename("a", place)
				}
			})
			return nil
		})
		back := b.finish(b.restoreOne("a").ID)
		if it := one(t, b.items(back.ID, "")); it.State != wire.ItemDone || it.Attempts != 0 || len(back.Warnings) != 0 || v.files["a"] == nil {
			t.Errorf("got %+v, %+v, %q", it, it.Error, back.Warnings)
		}
		b.clean(t)
	})
	// The transfer that has deleted it is gone, and so is the thing. The database works all the same.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "a")
		tr := b.finish(b.remove(at(there, "a")).ID)
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		b.files.set(func() { delete(v.files, b.trash("")[0].Place) })
		begin := time.Now()
		back := b.finish(b.restoreOne("a").ID)
		if it := one(t, b.items(back.ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodePathNotFound || time.Since(begin) > time.Second {
			t.Errorf("after %v: got %+v, %+v", time.Since(begin), it, it.Error)
		}
	})
}

// plainOf is the folder in the trash of an entry, as wantTree writes it.
func plainOf(b *bench, path string) string {
	folder, _ := split(b.entry(path).Place)
	return folder + "/"
}

// A restore has no answer, and then the folder of its old place is deleted. The next try does not bring it there.
func TestRestoreIntoTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "precious")
		v.put("d/b", "b")
		b.finish(b.remove(at(there, "d/a")).ID)
		b.files.failing("move", 3, errBadLuck)
		back := b.finish(b.restoreOne("d/a").ID)
		b.finish(b.remove(at(there, "d")).ID)
		if tr := b.again(back.ID); tr.Files.Done != 1 || b.items(tr.ID, "")[0].Target.Path != "d/a" {
			t.Errorf("got %+v, %+v", tr.Files, b.items(tr.ID, "")[0])
		}
		if d := v.files["d/a"]; d == nil || !slices.Equal(b.inTrash(), []string{"d"}) {
			t.Errorf("there is %+v, and in the trash are %q", d, b.inTrash())
		}
		b.clean(t)
	})
}

// A folder was deleted without an answer, its erase has begun, and then the user tries the delete again for a new
// folder with its name. The rest of the first one stays in the list.
func TestRetriedDeleteAfterAnErase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.scatters, v.stamps = true, map[string]time.Time{}
		v.put("d/a", "a")
		v.put("d/b", "b")
		b.lose(1)
		deleted := b.finish(b.remove(at(there, "d")).ID)
		first := b.entry("d").ID
		b.files.failing("unlink", 1, errUnreachable)
		tr := b.erase("d")
		b.until(tr.ID, "waiting", isWaiting)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		b.files.set(func() { v.put("d/new", "new") })
		b.again(deleted.ID)
		entries := b.trash("")
		if len(entries) != 2 || entries[1].ID != first || !entries[1].Incomplete || entries[0].Incomplete || entries[0].Place == entries[1].Place {
			t.Errorf("got %+v", entries)
		}
		if tr := b.finish(b.empty().ID); tr.Files.Done != 2 || len(v.files) != 0 {
			t.Errorf("got %+v, and %d files are left", tr.Files, len(v.files))
		}
		b.clean(t)
	})
}

// A delete has no answer, and later the user deletes another file with this name. Nothing keeps him from deleting
// both for good, in any order.
func TestEraseTheFirstOfTwo(t *testing.T) {
	for _, happened := range []bool{true, false} {
		for _, order := range []string{"first", "second", "everything"} {
			synctest.Test(t, func(t *testing.T) {
				what := fmt.Sprintf("%s, happened %v", order, happened)
				b := newBench(t)
				v := b.files.servers[there]
				v.put("d/f", "first")
				if happened {
					b.lose(1)
				} else {
					b.files.failing("move", 3, errBadLuck)
				}
				b.finish(b.remove(at(there, "d/f")).ID)
				first := b.entry("d/f").ID
				b.files.set(func() { v.put("d/f", "second") })
				b.finish(b.remove(at(there, "d/f")).ID)
				second := b.trash("")[0].ID
				var states []wire.ItemState
				switch order {
				case "first":
					states = append(states, b.eraseOne(first).State, b.eraseOne(second).State)
				case "second":
					states = append(states, b.eraseOne(second).State)
				case "everything":
					b.finish(b.empty().ID) // which leaves the first one
				}
				if order != "first" { // that the second one is gone says nothing about the first one
					if e := one(t, b.trash("")); e.ID != first || !e.Unclear {
						t.Errorf("%s: got %+v", what, e)
					}
					if it := b.eraseOne(first); it.State != wire.ItemDone {
						t.Errorf("%s: %s, %+v", what, it.State, it.Error)
					}
				}
				want := []wire.ItemState{wire.ItemDone, wire.ItemDone}
				if !happened {
					want[0] = wire.ItemSkipped // it has never left, and the second one is all there is
				}
				if order == "second" {
					want = want[1:]
				}
				if order != "everything" && !slices.Equal(states, want) {
					t.Errorf("%s: got %q", what, states)
				}
				if n := b.count("SELECT count(*) FROM doubts"); n != 0 || len(v.files) != 0 {
					t.Errorf("%s: %d doubts and %d files are left", what, n, len(v.files))
				}
				b.clean(t)
			})
		}
	}
}

// The same, but another program has taken the second one away. That is no reason to mix up the two.
func TestTheSecondOfTwoIsMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/f", "first")
		b.lose(1)
		b.finish(b.remove(at(there, "d/f")).ID)
		first := b.entry("d/f").ID
		b.files.set(func() { v.put("d/f", "second") })
		b.finish(b.remove(at(there, "d/f")).ID)
		second := b.trash("")[0]
		b.files.set(func() { delete(v.files, second.Place) })
		if it := b.eraseOne(first); it.State != wire.ItemDone {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		if e := one(t, b.trash("")); e.ID != second.ID || e.Place != second.Place || e.Unclear {
			t.Errorf("got %+v", e)
		}
		b.clean(t)
	})
}

// Nobody knows how a move has ended, but no entry depends on that, or the last one is gone. Then nothing is unclear
// that has got one of the two places since.
func TestDoubtsAboutNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"c/x", "c/y", "d/z", "t/"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "c/x")).ID) // an old entry, elsewhere
		b.lose(1)
		b.finish(b.move(at(there, "t"), at(there, "d")).ID)
		if n := b.count("SELECT count(*) FROM doubts"); n != 0 {
			t.Errorf("%d doubts are about nothing", n)
		}
		b.rename("c", "d")
		if tr := b.finish(b.empty().ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
	for _, how := range []string{"restore", "forget", "erase"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			for _, path := range []string{"c/x", "c/y", "d/x", "d/z", "t/"} {
				v.put(path, path)
			}
			b.finish(b.remove(at(there, "c/x")).ID)
			b.finish(b.remove(at(there, "d/x")).ID)
			b.files.failing("move", 3, errBadLuck)
			b.finish(b.move(at(there, "t"), at(there, "d")).ID)
			if e := b.entry("d/x"); !e.Unclear || b.entry("c/x").Unclear {
				t.Errorf("%s: got %+v", how, e)
			}
			switch how {
			case "restore":
				b.finish(b.restoreOne("d/x").ID)
			case "forget":
				b.mustWrite(`UPDATE trash SET problem = '{"code":"changed"}' WHERE path = 'd/x'`)
				if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("d/x").ID}}); err != nil {
					t.Fatal(err)
				}
			case "erase":
				b.finish(b.erase("d/x").ID)
			}
			if n := b.count("SELECT count(*) FROM doubts"); n != 0 || !slices.Equal(b.inTrash(), []string{"c/x"}) {
				t.Errorf("%s: %d doubts are left, and in the trash are %q", how, n, b.inTrash())
			}
			b.clean(t)
		})
	}
	// Two folders were moved without an answer, and the name of the first one is in use again. What was deleted out of
	// the new one before is certain, although the first one stays in doubt.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"c/x", "c/y", "d/x", "d/z"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "c/x")).ID)
		b.finish(b.remove(at(there, "d/x")).ID)
		b.lose(1)
		b.finish(b.remove(at(there, "d")).ID)
		id := b.entry("c/x").ID
		b.rename("c", "d")
		b.wantPlace("with the name of the first one", id, "d/.filebridge-trash/op/x", "c/x")
		if tr := b.finish(b.empty().ID); tr.Files.Done != 1 || len(b.trash("")) != 2 {
			t.Errorf("got %+v, and in the trash are %q", tr.Files, b.inTrash())
		}
		b.clean(t)
	})
}

// The user takes the entry of a folder off the list of which nobody knows where it is. Only the rest of the list counts
// from then on.
func TestForgetWhatIsInDoubt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "a")
		v.put("k/b", "b")
		b.files.failing("move", 3, errBadLuck)
		b.finish(b.remove(at(there, "k/a")).ID)
		b.lose(1)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { // somebody has put it back by hand
			v.rename(b.entry("k").Place, "k")
			v.put("saved/", "")
		})
		b.mustWrite(`UPDATE trash SET problem = '{"code":"changed"}' WHERE path = 'k'`)
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("k").ID}}); err != nil {
			t.Fatal(err)
		}
		if it := b.eraseOne(b.entry("k/a").ID); it.State != wire.ItemSkipped || len(b.trash("")) != 0 {
			t.Errorf("%s, %+v", it.State, it.Error)
		}
		b.clean(t)
	})
}

// While a server says where something is, the user moves the folder around it by hand. Then the answer counts for
// nothing.
func TestAnswerWhileSomethingIsMoved(t *testing.T) {
	for _, isSlow := range []bool{true, false} { // whether the queue still waits for the end of that move
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("k/a", "precious")
			v.put("k/b", "b")
			v.put("saved/", "")
			b.finish(b.remove(at(there, "k/a")).ID)
			inside := b.entry("k/a").ID
			b.lose(1)
			b.finish(b.remove(at(there, "k")).ID)
			first := b.entry("k").ID
			b.files.set(func() { v.put("k/new", "new") })
			var moved wire.Transfer
			b.files.before("move c_1:k", func() error {
				if moved.ID != "" {
					return nil
				}
				moved = b.move(at(there, "saved"), at(there, ".filebridge-trash"))
				time.Sleep(time.Second)
				return nil
			})
			if isSlow {
				b.files.before("after move c_1:.filebridge-trash", func() error { time.Sleep(time.Minute); return nil })
			}
			b.eraseOne(inside)
			b.finish(moved.ID)
			if e := b.entry("k"); e.ID != first || plainPath(e.Place) != "saved/.filebridge-trash/op/k" {
				t.Errorf("slow %v: got %+v", isSlow, e)
			}
			if b.entry("k/a").Unclear { // the answer came too early
				b.eraseOne(inside)
			}
			b.wantPlace(fmt.Sprint("slow ", isSlow), inside, "saved/.filebridge-trash/op/k/.filebridge-trash/op/a", "precious")
			b.clean(t)
		})
	}
}
