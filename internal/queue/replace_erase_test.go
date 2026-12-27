package queue

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about old versions of files that are in the trash, and what deletes them for good.

// The list, its totals and an erase of all that matches tell old versions from what somebody has deleted.
func TestOldVersionsInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v, w := b.files.servers[there], b.files.servers[here]
		for _, name := range []string{"a", "b", "c"} {
			w.put(name, "new "+name)
			v.put(name, "old "+name)
		}
		v.put("gone", "12345")
		b.finish(b.create(wire.Replace, at(there, ""), at(here, "a"), at(here, "b"), at(here, "c")).ID)
		b.finish(b.remove(at(there, "gone")).ID)
		old, deleted := wire.TrashFilter{Replaced: new(true)}, wire.TrashFilter{Replaced: new(false)}
		for _, test := range []struct {
			which wire.TrashFilter
			want  wire.TrashTotals
			paths string
		}{
			{wire.TrashFilter{}, wire.TrashTotals{Things: 4, Replaced: 3, Bytes: 20}, "gone c b a"},
			{old, wire.TrashTotals{Things: 3, Replaced: 3, Bytes: 15}, "c b a"},
			{deleted, wire.TrashTotals{Things: 1, Bytes: 5}, "gone"},
		} {
			page, err := b.Trash(t.Context(), test.which, "")
			if err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, e := range page.Entries {
				if paths = append(paths, e.Path); e.Replaced != (e.Path != "gone") {
					t.Errorf("%s: replaced is %t", e.Path, e.Replaced)
				}
			}
			got := *page.Totals
			if got.Seen = ""; got != test.want || len(paths) != len(strings.Fields(test.paths)) {
				t.Errorf("got %+v of %q, want %+v of %q", got, paths, test.want, test.paths)
			}
		}
		tr, err := b.EraseTrash(t.Context(), b.all(old))
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 3 || fmt.Sprint(b.inTrash()) != "[gone]" {
			t.Errorf("got %+v, %q", tr.Files, b.inTrash())
		}
		if got := b.outside(there); got["a"] != "new a" || got["b"] != "new b" || got["c"] != "new c" {
			t.Errorf("got %v", got)
		}
		b.clean(t)
	})
}

// A copy that replaces files leaves out every trash that it finds, like every other copy. Only its own old
// versions, and what it reads out of a trash, are in the way of an erase.
func TestEraseBesideACopyThatReplaces(t *testing.T) {
	t.Parallel()
	replacing := func(target wire.Location, source wire.Location) waitingFor {
		return waitingFor{"replace in " + target.Path + " with " + source.Path, func(b *bench) (wire.Transfer, error) {
			return b.Create(b.t.Context(), wire.NewTransfer{Sources: wire.Sources(source), Target: &target, OnConflict: wire.Replace})
		}}
	}
	erasing := waitingFor{"erase d/a", func(b *bench) (wire.Transfer, error) {
		return b.EraseTrash(b.t.Context(), wire.EraseTrash{IDs: []string{b.entry("d/a").ID}})
	}}
	for _, test := range []struct {
		copy    waitingFor
		refused bool
	}{
		{replacing(at(there, ""), at(here, "d")), false}, // over the folder with the trash
		{replacing(at(there, "d"), at(here, "x")), false},
		{replacing(at(there, "e"), at(here, "x")), false},
		{replacing(at(here, ""), at(there, "d")), false},
		{replacing(at(here, ""), at(there, "d/.filebridge-trash")), true},
	} {
		for _, reverse := range []bool{false, true} {
			one, other := test.copy, erasing
			if reverse {
				one, other = other, one
			}
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				for _, path := range []string{"d/a", "d/y", "d/x", "e/c", "x"} {
					b.files.servers[there].put(path, path)
				}
				for _, path := range []string{"d/y", "x"} {
					b.files.servers[here].put(path, "new "+path)
				}
				b.finish(b.remove(at(there, "d/a")).ID)
				b.files.set(func() { b.files.servers[there].down, b.files.servers[here].down = errUnreachable, errUnreachable })
				if _, err := one.make(b); err != nil {
					t.Fatalf("%s: %v", one.name, err)
				}
				if _, err := other.make(b); (err != nil) != test.refused || err != nil && wire.CodeOf(err) != wire.CodeInUse {
					t.Errorf("%s, then %s: %v", one.name, other.name, err)
				}
			})
		}
	}
}

// What a copy has replaced so far stays as long as the copy is on its way, because it still uses the folder.
func TestOldVersionsOfARunningCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v, w := b.files.servers[there], b.files.servers[here]
		for _, name := range []string{"a", "b"} {
			w.put(name, "new "+name)
			v.put(name, "old "+name)
		}
		b.files.before("upload c_1:b", func() error { return errUnreachable })
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"), at(here, "b"))
		b.until(tr.ID, "done with one", func(t wire.Transfer) bool { return t.Files.Done == 1 })
		if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != 1 {
			t.Errorf("got %+v", got)
		}
		_, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry("a").ID}})
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != tr.ID {
			t.Errorf("got %v, %+v", err, e.Details)
		}
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := b.finish(b.erase("a").ID); got.Files.Done != 1 {
			t.Errorf("after the cancellation: %+v", got.Files)
		}
	})
}

// Nobody has found out whether a file was replaced, so its old version is left out of an erase of everything. If
// somebody chooses it, the server is asked where it is. That the name has a file again means nothing: it is the new
// version, or the old one that has never left.
func TestEraseAnOldVersionInDoubt(t *testing.T) {
	for _, test := range []struct {
		name  string
		call  string // that has no answer
		state wire.ItemState
		code  wire.Code
		left  int // entries of the trash
	}{
		{"it is in the trash", "after replace", wire.ItemDone, "", 0},
		{"it has never left", "first", wire.ItemSkipped, wire.CodeChanged, 0},
		{"it is at neither place", "after replace", wire.ItemFailed, wire.CodeChanged, 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			b.files.servers[here].put("a", "new")
			v.put("a", "old")
			b.files.failing(test.call, 100, errBadLuck)
			b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
			entries := b.trash(there)
			if test.call == "first" {
				// The queue has looked, and knows that nothing has happened.
				if len(entries) != 0 {
					t.Errorf("%s: %+v", test.name, entries)
				}
				return
			}
			if len(entries) != 1 || !entries[0].Unclear || !entries[0].Replaced {
				t.Fatalf("%s: %+v", test.name, entries)
			}
			b.files.set(func() {
				if b.files.hook = nil; test.code != "" {
					delete(v.files, entries[0].Place)
					delete(v.files, "a")
				}
			})
			if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != 1 {
				t.Errorf("%s: %+v", test.name, got)
			}
			tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{entries[0].ID}})
			if err != nil {
				t.Fatal(err)
			}
			it := one(t, b.items(b.finish(tr.ID).ID, ""))
			if it.State != test.state || (it.Error == nil) != (test.code == "") || it.Error != nil && it.Error.Code != test.code || len(b.trash(there)) != test.left {
				t.Errorf("%s: %+v, %+v, %+v", test.name, it, it.Error, b.trash(there))
			}
			if test.code == "" && b.outside(there)["a"] != "new" {
				t.Errorf("%s: %v", test.name, b.outside(there))
			}
		})
	}
}

// The disk of an entry in doubt is not mounted. The disk below has something with the old name, and nothing in the trash, which
// says nothing about the entry. It stays in the list, and can go when the disk is back.
func TestEraseInDoubtWithoutItsDisk(t *testing.T) {
	for _, isReplaced := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.mountDisk()
			b.files.servers[here].put("f", "new")
			v.put("usb/d/f", "old")
			v.below.put("usb/d/f", "earlier")
			if isReplaced {
				b.files.failing("after replace", 100, errBadLuck)
				b.finish(b.create(wire.Replace, at(there, "usb/d"), at(here, "f")).ID)
			} else {
				b.files.failing("after move", 100, errBadLuck)
				b.finish(b.remove(at(there, "usb/d/f")).ID)
			}
			b.files.set(func() { b.files.hook = nil })
			entries := b.trash(there)
			if len(entries) != 1 || !entries[0].Unclear {
				t.Fatalf("replaced: %v: %+v", isReplaced, entries)
			}
			b.files.set(v.swapDisk)
			if it := b.eraseEntry(entries[0].ID); it.State != wire.ItemFailed || len(b.trash(there)) != 1 {
				t.Errorf("replaced: %v, without the disk: %+v, %+v, %+v", isReplaced, it, it.Error, b.trash(there))
			}
			b.files.set(v.swapDisk)
			if it := b.eraseEntry(entries[0].ID); it.State != wire.ItemDone || len(b.trash(there)) != 0 || slices.ContainsFunc(slices.Collect(maps.Keys(v.files)), isInTrash) {
				t.Errorf("replaced: %v, with the disk: %+v, %+v, %+v, %v", isReplaced, it, it.Error, b.trash(there), v.files)
			}
		})
	}
}

// By the next start, a folder has got the old name of a file that is in doubt. What is in the trash inside of that folder has
// nothing to do with the doubt.
func TestFolderWithTheNameOfAnOldVersionInDoubt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"k/x", "k/y", "d/f"} {
			v.put(path, "old")
		}
		b.files.servers[here].put("f", "new")
		b.finish(b.remove(at(there, "k/x")).ID)
		b.files.failing("after replace", 100, errBadLuck)
		b.finish(b.create(wire.Replace, at(there, "d"), at(here, "f")).ID)
		b.files.set(func() { b.files.hook = nil; delete(v.files, "d/f") })
		tr := b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "k")), Target: new(at(there, "d")), Name: "f"})
		if tr = b.finish(tr.ID); tr.Files.Done != 1 {
			t.Fatalf("got %+v", tr.Files)
		}
		b.close()
		b.open()
		for _, e := range b.trash(there) {
			if e.Unclear != e.Replaced {
				t.Errorf("got %+v", e)
			}
		}
	})
}

// Put back, an old version in doubt gets a name beside the new one, and nobody is in doubt any more.
func TestRestoreAnOldVersionInDoubt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "new")
		b.files.servers[there].put("a", "old")
		b.files.failing("after replace", 100, errBadLuck)
		b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
		if e := b.entry("a"); !e.Unclear {
			t.Fatalf("got %+v", e)
		}
		b.files.set(func() { b.files.hook = nil })
		if it := one(t, b.items(b.finish(b.restoreOne("a").ID).ID, "")); it.State != wire.ItemDone {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		if got := b.outside(there); len(got) != 2 || got["a"] != "new" || got["a (2)"] != "old" {
			t.Errorf("got %v", got)
		}
		if n := b.count("SELECT count(*) FROM doubts"); n != 0 || len(b.trash(there)) != 0 {
			t.Errorf("%d doubts and the entries %+v are left", n, b.trash(there))
		}
		b.clean(t)
	})
}

// inDoubt replaces d/f, and nobody finds out how that has ended. In truth it is done.
func inDoubt(t *testing.T) (b *bench, v *server, old wire.TrashEntry) {
	b = newBench(t)
	v = b.files.servers[there]
	b.files.servers[here].put("f", "new")
	v.put("d/f", "old")
	v.put("d/other", "other")
	b.files.failing("after replace", 100, errBadLuck)
	b.finish(b.create(wire.Replace, at(there, "d"), at(here, "f")).ID)
	b.files.set(func() { b.files.hook = nil })
	if old = b.entry("d/f"); !old.Unclear || !old.Replaced {
		t.Fatalf("got %+v", old)
	}
	return b, v, old
}

// eraseEntry deletes one entry of the trash for good.
func (b *bench) eraseEntry(id string) wire.TransferItem {
	b.t.Helper()
	tr, err := b.EraseTrash(b.t.Context(), wire.EraseTrash{IDs: []string{id}})
	if err != nil {
		b.t.Fatal(err)
	}
	return one(b.t, b.items(b.finish(tr.ID).ID, ""))
}

// An old version in doubt has an entry with its own place. Whatever has the old name by now, or had it, has nothing
// to do with that: it keeps its entry, and the old version can go for good.
func TestEraseAnOldVersionWhoseNameIsUsed(t *testing.T) {
	for _, test := range []struct {
		name string
		do   func(b *bench, v *server)
		kept []string
	}{
		{"by the new version", func(*bench, *server) {}, []string{"new"}},
		{"by the new version, which was deleted", func(b *bench, _ *server) { b.finish(b.remove(at(there, "d/f")).ID) }, []string{"new"}},
		{"by the new version, which is gone for good", func(b *bench, _ *server) {
			b.finish(b.remove(at(there, "d/f")).ID)
			b.eraseEntry(b.trash("")[0].ID)
		}, nil},
		{"by the new version, which has another place", func(b *bench, v *server) {
			v.put("k/", "")
			b.finish(b.move(at(there, "k"), at(there, "d/f")).ID)
		}, []string{"new"}},
		{"by a folder that has a trash", func(b *bench, v *server) {
			v.put("k/x", "precious")
			v.put("k/y", "y")
			b.files.set(func() { delete(v.files, "d/f") }) // another program
			b.finish(b.remove(at(there, "k/x")).ID)
			b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "k")), Target: new(at(there, "d")), Name: "f"}).ID)
		}, []string{"precious", "y"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, v, old := inDoubt(t)
				test.do(b, v)
				if it := b.eraseEntry(old.ID); it.State != wire.ItemDone {
					t.Errorf("got %s, %+v", it.State, it.Error)
				}
				b.accounts(test.kept...)
				if v.files[old.Place] != nil || b.count("SELECT count(*) FROM doubts") != 0 {
					t.Errorf("the old version or its doubt is still there: %v", v.everything())
				}
				for _, e := range b.trash("") { // each entry brings back what was at its path
					b.finish(b.restoreOne(e.Path).ID)
				}
				got := b.outside(there)
				if text, isThere := got["d/f"]; isThere && text != "new" {
					t.Errorf("put back, d/f is %q", text)
				}
				b.clean(t)
			})
		})
	}
}

// Nothing can be seen at the place of an old version. If the server shows every link, it has never got there, and the
// entry goes: what has the name can be the old version or a newer one, and nobody says which. Otherwise it can be a link
// that leads nowhere. Then the entry stays until the user has looked, and says where.
func TestEraseAnOldVersionThatNobodySees(t *testing.T) {
	for _, hidesLinks := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.names.HidesLinks = hidesLinks
			b.files.servers[here].put("f", "new")
			v.put("d/f", "old")
			if hidesLinks {
				v.relative = map[string]string{"d/f": "d"}
			} else {
				b.files.failing("replace", 100, errBadLuck)
			}
			tr := b.finish(b.create(wire.Replace, at(there, "d"), at(here, "f")).ID)
			b.files.set(func() { b.files.hook = nil })
			e := b.entry("d/f")
			if !hidesLinks { // the next try finds the old version at its name, and gives it another place
				b.again(tr.ID)
			}
			it := b.eraseEntry(e.ID)
			if got := b.outside(there)["d/f"]; got != "new" || it.Error == nil || it.Error.Code != wire.CodeChanged {
				t.Fatalf("hides links: %v: d/f is %q, %+v", hidesLinks, got, it.Error)
			}
			if !hidesLinks {
				if it.State != wire.ItemSkipped || !strings.Contains(it.Error.Message, "nothing is at its place") || !strings.Contains(it.Error.Message, "or something newer") {
					t.Errorf("got %s, %+v", it.State, it.Error)
				}
				b.accounts("old", "new")
				return
			}
			if it.State != wire.ItemFailed || !strings.Contains(it.Error.Message, "shows nothing") || !strings.Contains(it.Error.Message, e.Place) {
				t.Errorf("got %s, %+v", it.State, it.Error)
			}
			b.accounts("old", "new")
			if got := b.entry("d/f"); !got.Unclear || got.Problem == nil {
				t.Errorf("got %+v", got)
			}
			if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{e.ID}}); err != nil {
				t.Error(err)
			}
		})
	}
}

// An old version comes back beside the new one, which has its name. The engine crashes at every call to the server, and
// after each start it finds something at both places. That is no move that has stopped half-way.
func TestRestoreOldVersionsWithACrash(t *testing.T) {
	t.Parallel()
	restore := func(t *testing.T, point string) (points []string) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.piecewise = true // the answer about both places is ErrPartly then, as with real servers
			for _, name := range []string{"d/a.txt", "d/b"} {
				b.files.servers[here].put(name, "new "+name)
				v.put(name, "old "+name)
			}
			b.finish(b.create(wire.Replace, at(there, ""), at(here, "d")).ID)
			crashed := make(chan bool, 1)
			passed := map[string]int{}
			b.files.hook = func(_ context.Context, call string) error {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				passed[call]++
				now := fmt.Sprint(call, " #", passed[call])
				if points = append(points, now); now == point {
					b.files.dead = true
					crashed <- true
				}
				return nil
			}
			var ids []string
			for _, e := range b.trash("") {
				ids = append(ids, e.ID)
			}
			tr, err := b.RestoreTrash(t.Context(), ids)
			if err != nil {
				t.Fatal(err)
			}
			for range 100 {
				select {
				case <-crashed:
					b.crash()
				default:
				}
				time.Sleep(time.Second)
			}
			if tr = b.finish(tr.ID); tr.Files.Done != 2 || len(b.trash("")) != 0 || b.count("SELECT count(*) FROM doubts") != 0 {
				t.Errorf("after a crash at %s: %+v, %q, %+v", point, tr.Files, b.reasons(tr.ID, wire.ItemFailed), b.trash(""))
			}
			want := map[string]string{"d/a.txt": "new d/a.txt", "d/a (2).txt": "old d/a.txt", "d/b": "new d/b", "d/b (2)": "old d/b"}
			if got := b.outside(there); !maps.Equal(got, want) {
				t.Errorf("after a crash at %s: %v", point, got)
			}
			if len(tr.Warnings) != 2 {
				t.Errorf("after a crash at %s: %q", point, tr.Warnings)
			}
			b.clean(t)
		})
		return points
	}
	points := restore(t, "")
	if len(points) < 10 {
		t.Errorf("only %d points", len(points))
	}
	for _, point := range points {
		t.Run(point, func(t *testing.T) { t.Parallel(); restore(t, point) })
	}
}

// A copy that has failed in part has old versions in the trash of a folder. While the server deletes one of them for
// good, the copy cannot be tried again, because it would put more there. The other way round it is the same.
func TestRetryBesideAnErase(t *testing.T) {
	for _, eraseFirst := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v, w := b.files.servers[there], b.files.servers[here]
			for _, name := range []string{"d/sub/a", "d/sub/b", "e/c"} {
				w.put(name, "new "+name)
				v.put(name, "old "+name)
			}
			b.files.failing("put c_1:d/sub/b", 3, errBadLuck)
			copied := b.finish(b.create(wire.Replace, at(there, ""), at(here, "d")).ID)
			other := b.finish(b.create(wire.Replace, at(there, ""), at(here, "e")).ID)
			if copied.Files.Failed != 1 || other.Files.Done != 1 {
				t.Fatalf("got %+v, %+v", copied.Files, other.Files)
			}
			b.finish(b.erase("e/c").ID) // which is in the folder of another copy
			v.byItself, v.takes = true, time.Minute
			if !eraseFirst {
				b.files.waiting("put")
				if _, err := b.Retry(t.Context(), copied.ID); err != nil {
					t.Fatal(err)
				}
				_, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry("d/sub/a").ID}})
				wantCode(t, err, wire.CodeInUse)
				b.finish(copied.ID)
				return
			}
			erased := b.erase("d/sub/a")
			time.Sleep(time.Second)
			_, err := b.Retry(t.Context(), copied.ID)
			if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != erased.ID {
				t.Errorf("got %v, %+v", err, e.Details)
			}
			b.finish(erased.ID)
			if tr := b.again(copied.ID); tr.Files.Done != 2 {
				t.Errorf("got %+v", tr.Files)
			}
		})
	}
}

// Nobody knows how a restore has ended, because something is at both places. If the list has a file, and just that is
// still in the trash, it can go for good, unless a server that copies has stopped half-way with it: then the user would take
// the part for the whole. A folder cannot go: a part of it may have left.
func TestEraseAfterARestoreInDoubt(t *testing.T) {
	for _, test := range []struct {
		name      string
		path      string
		piecewise bool
		holder    string // what is at the old place
		isErased  bool
	}{
		{"it is somebody else's", "a", false, "somebody else's", true},
		{"it can be a part", "a", true, "dele", false},
		{"it can be a part of the same size", "a", true, "del\x00\x00\x00\x00", false},
		{"it is the whole file", "a", true, "deleted", true},
		{"a folder", "d", true, "somebody else's", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.piecewise = test.piecewise
				v.put("a", "deleted")
				v.put("d/x", "deleted")
				original := *v.files["a"]
				b.finish(b.remove(at(there, test.path)).ID)
				b.files.failing("move", 100, errBadLuck)
				b.wantDoubt(b.finish(b.restoreOne(test.path).ID).ID)
				b.files.set(func() {
					b.files.hook = nil
					if v.put(map[string]string{"a": "a", "d": "d/x"}[test.path], test.holder); test.holder == original.text {
						*v.files["a"] = original
					}
				})
				before := b.without(there)
				it := b.eraseEntry(b.entry(test.path).ID)
				if test.isErased {
					if it.State != wire.ItemDone || len(b.trash("")) != 0 {
						t.Errorf("got %+v, %+v", it, it.Error)
					}
				} else if after := b.without(there); it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged || len(b.trash("")) != 1 || !maps.Equal(before, after) {
					t.Errorf("got %+v, %+v; there was %v, and now %v", it, it.Error, before, after)
				} else if says := strings.Contains(it.Error.Message, "can be only a part"); says != (test.path == "a") {
					t.Errorf("got %+v", it.Error)
				}
				if got := b.outside(there); len(got) != 2 || test.path == "a" && got["a"] != test.holder {
					t.Errorf("got %v", got)
				}
				b.clean(t)
			})
		})
	}
}
