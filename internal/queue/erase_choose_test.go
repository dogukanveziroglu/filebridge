package queue

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (b *bench) totals(which wire.TrashFilter) wire.TrashTotals {
	b.t.Helper()
	page, err := b.Trash(b.t.Context(), which, "")
	if err != nil {
		b.t.Fatal(err)
	}
	return *page.Totals
}

// inTrash are the old paths of everything in the list, in the order of the alphabet.
func (b *bench) inTrash() (paths []string) {
	b.t.Helper()
	for _, e := range b.trash("") {
		paths = append(paths, e.Path)
	}
	slices.Sort(paths)
	return paths
}

func TestTotalsOfTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v, w := b.files.servers[there], b.files.servers[here]
		if got := b.totals(wire.TrashFilter{}); got.Seen == "" || got.Things != 0 {
			t.Errorf("of an empty trash: %+v", got)
		}
		_, err := b.EraseTrash(t.Context(), b.all(wire.TrashFilter{}))
		wantCode(t, err, wire.CodeBadRequest)

		v.put("d/in", "12345")
		v.put("d/a", "a")
		v.put("k", "123")
		w.put("x", "1234567")
		b.finish(b.remove(at(there, "d/in")).ID)
		time.Sleep(time.Hour)
		middle := time.Now()
		time.Sleep(time.Hour)
		b.finish(b.remove(at(there, "d"), at(there, "k")).ID)
		b.finish(b.remove(at(here, "x")).ID)

		for _, test := range []struct {
			which wire.TrashFilter
			want  wire.TrashTotals
		}{
			{wire.TrashFilter{}, wire.TrashTotals{Things: 4, Bytes: 15, Unsized: 1}},
			{trashOfConnection(there), wire.TrashTotals{Things: 3, Bytes: 8, Unsized: 1}},
			{trashOfConnection(here), wire.TrashTotals{Things: 1, Bytes: 7}},
			{wire.TrashFilter{Before: &middle}, wire.TrashTotals{Things: 1, Bytes: 5}},
			{wire.TrashFilter{Before: new(time.Unix(0, 0))}, wire.TrashTotals{}},
			{trashOfConnection("c_9"), wire.TrashTotals{}},
		} {
			got := b.totals(test.which)
			if got.Seen = ""; got != test.want {
				t.Errorf("%+v: got %+v, want %+v", test.which, got, test.want)
			}
		}
		page, err := b.Trash(t.Context(), wire.TrashFilter{Before: &middle}, "")
		if err != nil || len(page.Entries) != 1 || page.Entries[0].Path != "d/in" {
			t.Errorf("before the middle: %+v, %v", page.Entries, err)
		}
		if e := b.entry("d"); e.Holds != 1 {
			t.Errorf("got %+v", e)
		}

		// If only the folder matches, what is inside goes along and is named.
		b.mustWrite("UPDATE trash SET created_at = created_at - 7200000 WHERE path = 'd'")
		b.mustWrite("UPDATE trash SET created_at = created_at + 7200000 WHERE path = 'd/in'")
		if got := b.totals(wire.TrashFilter{Before: &middle}); got.Things != 1 || got.Holds != 1 || got.Bytes != 0 || got.Unsized != 1 {
			t.Errorf("the folder without its content: %+v", got)
		}
		tr, err := b.EraseTrash(t.Context(), b.all(wire.TrashFilter{Before: &middle}))
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Total != 1 || !slices.Equal(b.inTrash(), []string{"k", "x"}) {
			t.Errorf("got %+v, and in the trash are %q", tr.Files, b.inTrash())
		}
		// Later pages have no totals.
		if page, err := b.Trash(t.Context(), wire.TrashFilter{}, "1"); err != nil || page.Totals != nil {
			t.Errorf("got %+v, %v", page, err)
		}
		b.clean(t)
	})
}

// What gets into the trash after the user has seen the totals stays there, also if it was on its way for long.
func TestEraseOnlyWhatWasSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"old", "late", "new", "back"} {
			v.put(path, path)
		}
		b.files.set(func() {
			b.files.late = func(m Move) time.Duration {
				if m.From == "late" {
					return time.Hour
				}
				return 0
			}
		})
		b.remove(at(there, "late"))
		time.Sleep(time.Minute)
		b.finish(b.remove(at(there, "old"), at(there, "back")).ID)
		question := b.all(wire.TrashFilter{})
		if got := b.totals(wire.TrashFilter{}); got.Things != 2 {
			t.Fatalf("got %+v", got)
		}
		b.finish(b.remove(at(there, "new")).ID)
		b.mustWrite("UPDATE trash SET created_at = 0 WHERE path = 'new'") // somebody has set the clock back
		time.Sleep(2 * time.Hour)
		if e := b.entry("late"); time.Since(e.DeletedAt) > 90*time.Minute {
			t.Errorf("it has arrived after an hour, but its time is %v", e.DeletedAt)
		}
		// What is less than before is no surprise.
		b.finish(b.restoreOne("back").ID)
		tr, err := b.EraseTrash(t.Context(), question)
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Total != 1 || !slices.Equal(b.inTrash(), []string{"late", "new"}) {
			t.Errorf("got %+v, and in the trash are %q", tr.Files, b.inTrash())
		}
		b.clean(t)
	})
	// The number alone does not tell that one of the things has gone, and that another one is free by now with
	// which a transfer has worked.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"a/x", "b/precious", "c/x", "d/x"} {
			v.put(path, path)
			b.finish(b.remove(at(there, path)).ID)
		}
		b.files.set(func() { v.down = errUnreachable })
		back := b.restoreOne("b/precious")
		question := b.all(wire.TrashFilter{})
		if got := b.totals(wire.TrashFilter{}); got.Things != 3 || got.Left != 1 {
			t.Errorf("got %+v", got)
		}
		if _, err := b.Cancel(t.Context(), back.ID); err != nil {
			t.Fatal(err)
		}
		b.files.set(func() { v.down = nil })
		time.Sleep(time.Hour)
		b.finish(b.restoreOne("c/x").ID)
		_, err := b.EraseTrash(t.Context(), question)
		wantCode(t, err, wire.CodeChanged)
		b.finish(b.restoreOne("b/precious").ID)
		tr, err := b.EraseTrash(t.Context(), question)
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 2 || len(b.trash("")) != 0 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
	// The totals did not count what another transfer was working with.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.put("e/b", "b")
		b.finish(b.remove(at(there, "d/a")).ID)
		b.finish(b.remove(at(there, "e/b")).ID)
		b.files.set(func() { v.down = errUnreachable })
		back := b.restoreOne("d/a")
		question := b.all(wire.TrashFilter{})
		if got := b.totals(wire.TrashFilter{}); got.Things != 1 || got.Left != 1 {
			t.Errorf("got %+v", got)
		}
		if _, err := b.Cancel(t.Context(), back.ID); err != nil {
			t.Fatal(err)
		}
		before := b.count("SELECT count(*) FROM transfers")
		_, err := b.EraseTrash(t.Context(), question)
		wantCode(t, err, wire.CodeChanged)
		if n := b.count("SELECT count(*) FROM transfers"); n != before {
			t.Error("there is a new transfer all the same")
		}
		for _, seen := range []string{"", "2", "a-b-c", "1-2-x", "1-2-3-x", "1-2-3-4", "1-2-3-4.x"} {
			_, err := b.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{Seen: seen}})
			if e := wantCode(t, err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != "seen" {
				t.Errorf("%q: got %+v", seen, e.Details)
			}
		}
		for _, e := range []wire.EraseTrash{{}, {IDs: []string{b.entry("e/b").ID}, All: b.all(wire.TrashFilter{}).All}} {
			_, err := b.EraseTrash(t.Context(), e)
			if e := wantCode(t, err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != "ids" {
				t.Errorf("got %+v", e.Details)
			}
		}
		_, err = b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry("e/b").ID, "unknown"}})
		wantCode(t, err, wire.CodeNotFound)
	})
}

// What was counted of one connection says nothing about the others, also if the request leaves out for which one that was.
func TestEraseOnlyTheConnectionThatWasSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for _, at := range []wire.Location{at(there, "a"), at(here, "mine"), at(there, "b"), at(here, "newest")} {
			b.files.servers[at.Connection].put(at.Path, at.Path)
			b.finish(b.remove(at).ID)
		}
		seen := b.all(trashOfConnection(there))
		for _, which := range []wire.TrashFilter{{}, trashOfConnection(here)} {
			_, err := b.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{TrashFilter: which, Seen: seen.All.Seen}})
			wantCode(t, err, wire.CodeChanged)
		}
		tr, err := b.EraseTrash(t.Context(), seen)
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 2 || !slices.Equal(b.inTrash(), []string{"mine", "newest"}) {
			t.Errorf("got %+v, and in the trash are %q", tr.Files, b.inTrash())
		}
	})
}

// Two pages are open. In one of them, an erase finds something else at the place of an entry, and the list takes that.
// The other page has not shown it.
func TestEraseOnlyTheContentThatWasSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "a")
		v.put("b", "b")
		b.finish(b.remove(at(there, "a"), at(there, "b")).ID)
		b.mustWrite("UPDATE trash SET created_at = created_at + 3600000 WHERE path = 'b'") // somebody has set the clock back since
		question, e := b.all(wire.TrashFilter{}), b.entry("a")
		wantFailed := func() {
			t.Helper()
			if it := one(t, b.items(b.finish(b.erase("a").ID).ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged {
				t.Errorf("got %+v", it.Error)
			}
		}
		b.files.failing("erase", 1, wire.Errorf(wire.CodeChanged, "not the folder of the operation"))
		if wantFailed(); !b.entry("a").DeletedAt.Equal(e.DeletedAt) {
			t.Errorf("nothing else is there, but the time is %v", b.entry("a").DeletedAt)
		}
		b.files.set(func() { v.files[e.Place] = &data{text: "something else, and longer", mtime: time.Unix(5, 0)} })
		wantFailed()
		if got := b.entry("a"); *got.Size == *e.Size || !got.DeletedAt.After(e.DeletedAt) {
			t.Errorf("got %+v", got)
		}
		tr, err := b.EraseTrash(t.Context(), question)
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Total != 1 || !slices.Equal(b.inTrash(), []string{"a"}) {
			t.Errorf("got %+v, and in the trash are %q", tr.Files, b.inTrash())
		}
		if tr = b.finish(b.empty().ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// The other content can also be at the place of an entry inside of a folder that the old page has chosen, or of the only
// entry that there is.
func TestEraseWhatHasChangedSince(t *testing.T) {
	for _, filter := range []bool{false, true} { // which leaves out the entry inside of the folder
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("k/a", "a")
			v.put("k/b", "b")
			b.finish(b.remove(at(there, "k/a")).ID)
			b.finish(b.remove(at(there, "k")).ID)
			which := wire.TrashFilter{}
			if filter {
				b.mustWrite("UPDATE trash SET created_at = created_at + 3600000 WHERE path = 'k/a'")
				which.Before = new(time.Now().Add(time.Minute))
			}
			question := b.all(which)
			b.files.set(func() {
				v.files[b.trash("")[1].Place] = &data{text: "something else, and longer", mtime: time.Unix(5, 0)}
			})
			b.eraseOne(b.entry("k/a").ID)
			_, err := b.EraseTrash(t.Context(), question)
			wantCode(t, err, wire.CodeChanged)
			if got := b.totals(which); got.Things+got.Holds != 2 {
				t.Errorf("filter %v: got %+v", filter, got)
			}
			// Now everybody can see it.
			if tr, err := b.EraseTrash(t.Context(), b.all(which)); err != nil || b.finish(tr.ID).Files.Done != 1 || len(b.trash("")) != 0 {
				t.Errorf("filter %v: %v, and in the trash are %q", filter, err, b.inTrash())
			}
			b.clean(t)
		})
	}
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "a")
		v.put("b", "b")
		b.finish(b.remove(at(there, "a")).ID)
		question := b.all(wire.TrashFilter{})
		b.files.set(func() {
			v.files[b.trash("")[0].Place] = &data{text: "something else, and longer", mtime: time.Unix(5, 0)}
		})
		b.eraseOne(b.entry("a").ID)
		_, err := b.EraseTrash(t.Context(), question)
		wantCode(t, err, wire.CodeChanged)
		b.finish(b.empty().ID)
		_, err = b.EraseTrash(t.Context(), question)
		wantCode(t, err, wire.CodeBadRequest) // there is really nothing
		b.finish(b.remove(at(there, "b")).ID)
		_, err = b.EraseTrash(t.Context(), question)
		wantCode(t, err, wire.CodeChanged)
		b.clean(t)
	})
}

// Two transfers have deleted things of two connections at the same time. What a client has to send for one of the two does
// not grow with their number, because a request has a limit.
func TestSeenStaysSmall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.fillTrash(there, 1000)
		b.fillTrash(here, 1000)
		b.mustWrite("UPDATE trash SET n = n + 1000000")
		b.mustWrite("UPDATE trash SET n = 2 * (n - 1000000) WHERE connection = 'c_1'")
		b.mustWrite("UPDATE trash SET n = 2 * (n - 1001000) + 1 WHERE connection = 'local'")
		question := b.all(trashOfConnection(there))
		if len(question.All.Seen) > 100 {
			t.Errorf("it has %d bytes", len(question.All.Seen))
		}
		tr, err := b.EraseTrash(t.Context(), question)
		if err != nil || tr.Files.Total != 1000 {
			t.Errorf("%+v, %v", tr.Files, err)
		}
	})
}

// With everything, what another transfer works with stays, and what is chosen by its id is refused.
func TestEraseBesideOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"restored/a", "restored/b", "outer/d/in", "outer/d/x", "open/1", "open/2", "beside/3", "free/a"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "restored/a"), at(there, "restored/b")).ID)
		b.finish(b.remove(at(there, "outer/d/in")).ID)
		b.finish(b.remove(at(there, "outer/d")).ID)
		b.finish(b.remove(at(there, "free/a")).ID)
		b.files.before("move c_1:open/2", func() error { return &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")} })
		deleting := b.remove(at(there, "open/1"), at(there, "open/2"), at(there, "beside/3"))
		b.until(deleting.ID, "done with two", func(t wire.Transfer) bool { return t.Files.Done == 2 })
		b.files.set(func() { v.down = errUnreachable })
		one := b.restoreOne("restored/a")
		two := b.restoreOne("outer/d/in")
		if got := b.totals(wire.TrashFilter{}); got.Things != 1 || got.Left != 6 {
			t.Errorf("got %+v", got)
		}
		for path, other := range map[string]string{"restored/a": one.ID, "restored/b": one.ID, "outer/d": two.ID, "outer/d/in": two.ID, "open/1": deleting.ID, "beside/3": deleting.ID} {
			_, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry("free/a").ID, b.entry(path).ID}})
			if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != other {
				t.Errorf("%s: got %v, %+v", path, err, e.Details)
			}
		}
		tr := b.empty()
		if tr.Files.Total != 1 || !b.entry("free/a").Erasing {
			t.Errorf("got %+v", tr.Files)
		}
		// By now, somebody works with everything.
		_, err := b.EraseTrash(t.Context(), b.all(wire.TrashFilter{}))
		if err == nil || wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("got %v", err)
		}
	})
}

// A copy leaves out every trash that it finds, so it goes on while the trash is emptied, and the other way
// round. Everything else that takes something away is in the way of an erase.
func TestEraseInTheWay(t *testing.T) {
	t.Parallel()
	erasing := func(path string) waitingFor {
		return waitingFor{"erase " + path, func(b *bench) (wire.Transfer, error) {
			return b.EraseTrash(b.t.Context(), wire.EraseTrash{IDs: []string{b.entry(path).ID}})
		}}
	}
	// in is a path in the folder of the operation in the trash of d.
	in := func(name string, make func(path string) waitingFor) waitingFor {
		return waitingFor{make("op/" + name).name, func(b *bench) (wire.Transfer, error) {
			folder, _ := split(b.entry("d/a").Place)
			return make(strings.TrimSuffix(folder+"/"+name, "/")).make(b)
		}}
	}
	for _, test := range []struct {
		one, other waitingFor
		refused    bool
	}{
		{erasing("d/a"), newCopy(at(there, "d"), at(here, "")), false},
		{erasing("d/a"), newCopy(at(there, ""), at(here, "")), false},
		{erasing("d/a"), newCopy(at(here, "d"), at(there, "")), false},
		{erasing("d/a"), newCopy(at(here, "x"), at(there, "d")), false},
		{erasing("d/a"), newCopy(at(there, "d/.filebridge-trash"), at(here, "")), true},
		{erasing("d/a"), newCopy(at(here, "d/.filebridge-trash"), at(there, "d")), true}, // it would go into the same one
		{erasing("d/a"), newCopy(at(here, "d/.filebridge-trash"), at(there, "e")), false},
		{erasing("d/a"), in("a", func(path string) waitingFor { return newCopy(at(there, path), at(here, "")) }), true},
		{erasing("d/a"), in("", func(path string) waitingFor { return newCopy(at(there, path), at(here, "")) }), true},
		{erasing("d/a"), in("b", func(path string) waitingFor { return newCopy(at(there, path), at(here, "")) }), true},
		{erasing("d/a"), waitingFor{"copy d and its trash", func(b *bench) (wire.Transfer, error) {
			return b.Create(b.t.Context(), wire.NewTransfer{Sources: wire.Sources(at(there, "d"), at(there, "d/.filebridge-trash")), Target: new(at(here, ""))})
		}}, true},
		{erasing("d/a"), newMove("e", "", "d"), true},
		{erasing("d/a"), newMove("", "old", "d/.filebridge-trash"), true},
		{erasing("d/a"), in("b", func(path string) waitingFor { return newMove("e", "", path) }), true},
		{erasing("d/a"), newMove("e", "", "d/y"), false},
		{erasing("d/a"), newDelete("d"), true},
		{erasing("d/a"), newDelete("d/y"), false},
		{erasing("d/a"), erasing("d/a"), true},
		{erasing("d/a"), erasing("d/b"), true}, // which is in the same folder of the trash
		{erasing("d/a"), erasing("e/c"), false},
		{erasing("d/a"), waitingFor{"restore d/b", func(b *bench) (wire.Transfer, error) {
			return b.RestoreTrash(b.t.Context(), []string{b.entry("d/b").ID})
		}}, true},
		{erasing("d/a"), waitingFor{"restore e/c", func(b *bench) (wire.Transfer, error) {
			return b.RestoreTrash(b.t.Context(), []string{b.entry("e/c").ID})
		}}, false},
	} {
		for _, reverse := range []bool{false, true} {
			one, other := test.one, test.other
			if reverse {
				one, other = other, one
			}
			what := fmt.Sprintf("%s, then %s", one.name, other.name)
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				for _, path := range []string{"d/a", "d/b", "d/y", "e/c"} {
					b.files.servers[there].put(path, path)
				}
				b.files.servers[here].put("d/.filebridge-trash/x", "x")
				b.finish(b.remove(at(there, "d/a"), at(there, "d/b"), at(there, "e/c")).ID)
				b.files.set(func() { b.files.servers[there].down, b.files.servers[here].down = errUnreachable, errUnreachable })
				first, err := one.make(b)
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				_, err = other.make(b)
				if !test.refused {
					if err != nil {
						t.Errorf("%s: %v", what, err)
					}
					return
				}
				if err == nil {
					t.Fatalf("%s: nobody has refused that", what)
				}
				if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != first.ID {
					t.Errorf("%s: got %v, %+v", what, err, e.Details)
				}
				if _, err := b.Cancel(t.Context(), first.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := other.make(b); err != nil {
					t.Errorf("%s, after a cancellation: %v", what, err)
				}
			})
		}
	}
}

// A file that is just copied out of the trash is in the way too, although its transfer was cancelled.
func TestEraseBesideAnUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("d/a", "a")
		b.files.servers[there].put("d/b", "a longer content")
		b.finish(b.remove(at(there, "d/a")).ID)
		b.files.before("put", func() error { b.files.set(func() { b.files.servers[here].down = errUnreachable }); return nil })
		b.create("", at(here, ""), at(there, "d/b"))
		time.Sleep(time.Second)
		if n := b.count("SELECT count(*) FROM uploads WHERE step = 'copy' AND item <> 0"); n != 1 {
			t.Fatalf("%d uploads", n)
		}
		b.finish(b.erase("d/a").ID) // which is beside the file
	})
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("d/a", "a longer content")
		b.finish(b.remove(at(there, "d/a")).ID)
		b.files.before("put", func() error { b.files.set(func() { b.files.servers[here].down = errUnreachable }); return nil })
		tr := b.create("", at(here, ""), at(there, b.entry("d/a").Place))
		time.Sleep(time.Second)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		_, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry("d/a").ID}})
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != tr.ID {
			t.Errorf("got %v", err)
		}
	})
}

// A delete that is tried again uses the same folder in the trash. If that is just being emptied, the thing
// would be gone for good a moment later.
func TestRetriedDeleteAndErase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.put("d/x", "precious")
		b.files.failing("move c_1:d/x", 1, &Refused{Err: errBadLuck, Lasting: true})
		deleted := b.finish(b.remove(at(there, "d/a"), at(there, "d/x")).ID)
		b.files.set(func() { v.down = errUnreachable })
		tr := b.erase("d/a")
		_, err := b.Retry(t.Context(), deleted.ID)
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != tr.ID {
			t.Errorf("got %v", err)
		}
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Retry(t.Context(), deleted.ID); err != nil {
			t.Fatal(err)
		}
		_, err = b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry("d/a").ID}})
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != deleted.ID {
			t.Errorf("got %v", err)
		}
		b.files.set(func() { v.down = nil })
		b.finish(deleted.ID)
		b.finish(b.erase("d/a").ID)
		if e := one(t, b.trash("")); e.Path != "d/x" || v.files[e.Place].text != "precious" {
			t.Errorf("got %+v", e)
		}
		b.clean(t)
	})
}

// A delete ends without an answer, somebody changes the file, and the delete is tried again. If the first
// one had not happened, the second one goes to the same place, and there is only one entry for it.
func TestOneEntryForAPlace(t *testing.T) {
	for _, happened := range []bool{false, true} {
		for _, unclear := range []bool{false, true} {
			what := fmt.Sprintf("happened %v, unclear again %v", happened, unclear)
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("d/x", "version 1")
				prefix := "move"
				if happened {
					prefix = "after move"
				}
				b.files.failing(prefix, 3, errBadLuck)
				tr := b.finish(b.remove(at(there, "d/x")).ID)
				if e := one(t, b.trash("")); tr.Files.Failed != 1 || !e.Unclear {
					t.Fatalf("%s: got %+v, %+v", what, tr.Files, e)
				}
				time.Sleep(time.Hour)
				b.files.set(func() { v.files["d/x"] = &data{text: "version 2, which is longer", mtime: time.Now()} })
				if unclear {
					// The first question is whether the last one has ended.
					b.files.set(func() { b.files.hook = nil })
					asked := false
					b.files.before("after move", func() error {
						if !asked {
							asked = true
							return nil
						}
						return errBadLuck
					})
				}
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				b.finish(tr.ID)
				entries := b.trash("")
				want := map[string]string{".filebridge-trash/op/x": "version 2, which is longer"}
				if happened {
					want = map[string]string{".filebridge-trash/op/x": "version 1", ".filebridge-trash/op/x (2)": "version 2, which is longer"}
				}
				if len(entries) != len(want) {
					t.Errorf("%s: got %+v", what, entries)
				}
				for _, e := range entries {
					if got := v.files[e.Place]; got == nil || got.text != want[strings.TrimPrefix(plainPath(e.Place), "d/")] {
						t.Errorf("%s: got %+v with %+v", what, e, got)
					}
					if isOld := time.Since(e.DeletedAt) > time.Minute; isOld != (happened && strings.HasSuffix(e.Place, "/x")) {
						t.Errorf("%s: %s has the time %v", what, plainPath(e.Place), e.DeletedAt)
					}
				}
				b.clean(t)
			})
		}
	}
}

// An entry can be wrong because another program has deleted a folder with its trash. If another folder gets
// that name, what is in its trash has the same place, when both were deleted together.
func TestOneEntryAfterARename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/x", "of d")
		v.put("e/x", "of e")
		b.finish(b.remove(at(there, "d/x"), at(there, "e/x")).ID)
		b.files.set(func() {
			for _, path := range v.inside("d") {
				b.files.unlink(v, path)
			}
		})
		b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "e")), Target: new(at(there, "")), Name: "d"}).ID)
		if e := one(t, b.trash("")); e.Path != "d/x" || v.files[e.Place].text != "of e" {
			t.Errorf("got %+v", e)
		}
		b.clean(t)
	})
}

// An earlier version can have written down two entries for a place. Nothing is deleted before one of them is
// off the list.
func TestEraseWithTwoEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("d/x", "x")
		b.finish(b.remove(at(there, "d/x")).ID)
		b.mustWrite(`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, size, created_at)
			SELECT 'second', transfer, transfer_id, item, connection, path, place, place_key, kind, size, created_at FROM trash`)
		for _, ids := range [][]string{{"second"}, {"second", b.trash("")[1].ID}} {
			tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: ids})
			if err != nil {
				t.Fatal(err)
			}
			tr = b.finish(tr.ID)
			if it := b.items(tr.ID, wire.ItemFailed); len(it) != len(ids) || it[0].Error.Code != wire.CodeChanged || b.files.count("erase") != 0 {
				t.Errorf("got %+v", tr.Files)
			}
		}
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{"second"}}); err != nil {
			t.Fatal(err)
		}
		if tr := b.finish(b.empty().ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// Nobody knows whether something has got into the trash, or back. Then it is not deleted with everything
// else, and whoever chooses it reads where it is.
func TestEraseUnclear(t *testing.T) {
	t.Run("it has never left", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/x", "secret")
			v.put("d/y", "y")
			b.files.failing("move c_1:d/x", 3, errBadLuck)
			deleted := b.finish(b.remove(at(there, "d/x"), at(there, "d/y")).ID)
			if got := b.totals(wire.TrashFilter{}); got.Things != 1 || got.Left != 1 || !b.entry("d/x").Unclear || b.entry("d/y").Unclear {
				t.Errorf("got %+v", got)
			}
			b.finish(b.empty().ID)
			_, err := b.EraseTrash(t.Context(), b.all(wire.TrashFilter{}))
			wantCode(t, err, wire.CodeBadRequest)
			tr := b.finish(b.erase("d/x").ID)
			it := one(t, b.items(tr.ID, wire.ItemSkipped))
			if it.Error.Code != wire.CodeChanged || !strings.Contains(it.Error.Message, "it is at \"d/x\" and not at its place in the trash") || len(b.trash("")) != 0 {
				t.Errorf("got %+v, and in the trash %+v", it.Error, b.trash(""))
			}
			b.wantTree(there, map[string]string{"d/": "", "d/x": "secret", "d/.filebridge-trash/": ""})
			if got := b.get(deleted.ID); got.InTrash != 0 {
				t.Errorf("got %+v", got)
			}
			b.clean(t)
		})
	})
	t.Run("it has arrived", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[there].put("d/x", "x")
			b.files.failing("after move", 3, errBadLuck)
			b.finish(b.remove(at(there, "d/x")).ID)
			if tr := b.finish(b.erase("d/x").ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
				t.Errorf("got %+v", tr.Files)
			}
			b.wantTree(there, map[string]string{"d/": "", "d/.filebridge-trash/": ""})
			b.clean(t)
		})
	})
	t.Run("a part is back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.piecewise = true
			v.put("d/a", "a")
			v.put("d/b", "b")
			b.finish(b.remove(at(there, "d")).ID)
			place := b.entry("d").Place
			b.files.before("move", func() error {
				b.files.set(func() { // it has moved one of two
					if d := v.files[place+"/a"]; d != nil {
						v.folders["d"], v.files["d/a"] = true, d
						delete(v.files, place+"/a")
					}
				})
				return errBadLuck
			})
			back := b.finish(b.restoreOne("d").ID)
			b.files.set(func() { b.files.hook = nil })
			if e := b.entry("d"); back.Files.Failed != 1 || !e.Unclear || e.Problem == nil {
				t.Errorf("got %+v, %+v", back.Files, e)
			}
			if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != 1 {
				t.Errorf("got %+v", got)
			}
			tr := b.finish(b.erase("d").ID)
			if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged || b.files.count("erase") != 0 || b.entry("d").Problem.Code != wire.CodeChanged {
				t.Errorf("got %+v", it.Error)
			}
			if v.files["d/a"] == nil || v.files[place+"/b"] == nil {
				t.Error("a part is gone")
			}
			// Somebody has to read that too. But nothing else was found at its place, so it is over with the next try.
			if b.entry("d").Mark == "" {
				t.Error("nobody has to read why it was left alone")
			}
			b.files.set(func() { v.down = errUnreachable })
			if _, err := b.Cancel(t.Context(), b.restoreOne("d").ID); err != nil {
				t.Fatal(err)
			}
			b.files.set(func() { v.down = nil })
			time.Sleep(time.Hour)
			if e := b.entry("d"); e.Problem != nil || e.Mark != "" {
				t.Errorf("after another try: got %+v, %+v", e, e.Problem)
			}
			b.clean(t)
		})
	})
	t.Run("the end is known later", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/x", "x")
			v.put("e/y", "y")
			b.files.failing("move c_1:d/x", 3, errBadLuck)
			tr := b.finish(b.remove(at(there, "d/x"), at(there, "e/y")).ID)
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if tr = b.finish(tr.ID); tr.Files.Done != 2 || b.entry("d/x").Unclear {
				t.Errorf("got %+v, %+v", tr.Files, b.entry("d/x"))
			}
			// A restore that was given up, and that turns out not to have happened.
			b.files.failing("move", 3, errBadLuck)
			back := b.finish(b.restoreOne("d/x").ID)
			if !b.entry("d/x").Unclear {
				t.Errorf("got %+v", b.entry("d/x"))
			}
			b.files.failing("move", 1, &Refused{Err: errBadLuck, Lasting: true})
			if _, err := b.Retry(t.Context(), back.ID); err != nil {
				t.Fatal(err)
			}
			if b.finish(back.ID); b.entry("d/x").Unclear || b.entry("d/x").Problem == nil {
				t.Errorf("got %+v", b.entry("d/x"))
			}
			b.clean(t)
		})
	})
	t.Run("somebody has moved it out by hand", func(t *testing.T) {
		for _, inside := range []string{"", "/sub", "folder"} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("d/sub/a", "a")
				v.put("saved/", "")
				b.finish(b.remove(at(there, "d")).ID)
				place := b.entry("d").Place + inside
				if inside == "folder" {
					place, _ = split(b.entry("d").Place)
				}
				b.files.failing("move", 3, errBadLuck)
				if tr := b.finish(b.move(at(there, "saved"), at(there, place)).ID); tr.Files.Failed != 1 {
					t.Fatalf("got %+v", tr.Files)
				}
				if got := b.totals(wire.TrashFilter{}); got.Things != 0 || got.Left != 1 {
					t.Errorf("%q: got %+v", inside, got)
				}
				b.clean(t)
			})
		}
	})
}

// Only what has a problem can be taken off the list, and nobody takes off what is on its way.
// Nobody knows whether a folder has got into the trash, so the list shows nothing inside of it. That turns out while
// the user still reads the question. What he has not seen then must not go with it.
func TestEraseHoldsMoreThanSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for _, path := range []string{"k/a", "k/b", "k/c"} {
			b.files.servers[there].put(path, path)
		}
		b.finish(b.remove(at(there, "k/a"), at(there, "k/c")).ID)
		b.unanswered(true)
		b.finish(b.remove(at(there, "k")).ID)
		k := b.entry("k")
		erase := func(e wire.EraseTrash) error {
			_, err := b.EraseTrash(t.Context(), e)
			return err
		}
		if k.Holds != 0 || !k.Unclear {
			t.Fatalf("got %+v", k)
		}
		b.eraseOne(b.entry("k/a").ID) // which finds it out, and leaves k/a alone
		if now := b.entry("k"); now.Holds != 2 || now.Unclear {
			t.Fatalf("got %+v", now)
		}
		for _, seen := range []map[string]int64{{k.ID: k.Holds}, {k.ID: 1}, {}, {"other": 7}} {
			wantCode(t, erase(wire.EraseTrash{IDs: []string{k.ID}, Holds: seen}), wire.CodeChanged)
		}
		wantCode(t, erase(wire.EraseTrash{All: &wire.AllTrash{Seen: b.totals(wire.TrashFilter{}).Seen}, Holds: map[string]int64{}}), wire.CodeBadRequest)
		time.Sleep(time.Minute)
		if got := b.inTrash(); len(got) != 3 {
			t.Errorf("the list has %q", got)
		}
		tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{k.ID}, Holds: map[string]int64{k.ID: 3}}) // one has gone since
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and the list has %q", tr.Files, b.inTrash())
		}
		b.clean(t)
	})
}

// An erase has found something else in the place of one thing. By then, somebody else has the older list on the screen, and
// chooses the same thing or the folder in which it is. As many things are inside of that as before. The same happens again when
// the other program writes once more, and then even the reason is the same.
func TestEraseWhatNobodyHasReadOf(t *testing.T) {
	for _, chosen := range []string{"k", "k/a"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			for _, path := range []string{"k/a", "k/b", "k/c", "other"} {
				v.put(path, path)
			}
			b.finish(b.remove(at(there, "k/a"), at(there, "k/b"), at(there, "other")).ID)
			b.finish(b.remove(at(there, "k")).ID)
			b.files.set(func() { // what is beside it is not in the way
				v.files[b.placeOf("other")] = &data{text: "beside it", mtime: time.Now()}
			})
			b.finish(b.erase("other").ID)
			erase := func(marks map[string]string) (wire.Transfer, error) {
				e := b.entry(chosen)
				return b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{e.ID}, Holds: map[string]int64{e.ID: e.Holds}, Marks: marks})
			}
			before, a := b.entry("k").Holds, b.entry("k/a")
			if a.Mark != "" {
				t.Errorf("nothing is wrong, and the mark is %q", a.Mark)
			}
			now := time.Now()
			for _, next := range []*data{
				{text: "something new", mtime: now},
				{text: "something old", mtime: now.Add(time.Hour)}, // which has the same size
				{text: "something with the same time", mtime: now.Add(time.Hour)},
			} {
				last := a
				b.files.set(func() { v.files[b.placeOf("k/a")] = next })
				b.finish(b.erase("k/a").ID)
				a = b.entry("k/a")
				if a.Problem == nil || a.Problem.Code != wire.CodeChanged || last.Problem != nil && *a.Problem != *last.Problem || b.entry("k").Holds != before {
					t.Fatalf("got %+v and %+v", a, b.entry("k"))
				}
				for _, seen := range []map[string]string{{}, {a.ID: last.Mark}, {a.ID: a.Problem.Message}, {b.entry("k").ID: a.Mark}} {
					_, err := erase(seen)
					if e := wantCode(t, err, wire.CodeChanged); !strings.Contains(e.Message, "k/a") || !strings.HasSuffix(e.Message, a.Problem.Message) {
						t.Errorf("chosen %s: the user cannot know why: %v", chosen, e)
					}
				}
				if time.Sleep(time.Minute); !b.hasFile(next.text) {
					t.Errorf("chosen %s: %q is gone, and nobody knew about it", chosen, next.text)
				}
			}
			_, err := b.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{Seen: b.totals(wire.TrashFilter{}).Seen}, Marks: map[string]string{}})
			wantCode(t, err, wire.CodeBadRequest)
			tr, err := erase(map[string]string{a.ID: a.Mark})
			if err != nil {
				t.Fatalf("chosen %s: %v", chosen, err)
			}
			if tr = b.finish(tr.ID); tr.Files.Done != 1 || b.hasFile("something with the same time") || !b.hasFile("beside it") {
				t.Errorf("chosen %s: got %+v, and the list has %q", chosen, tr.Files, b.inTrash())
			}
		})
	}
}

// Somebody has read what speaks against a deletion. While they think about it, an erase in another window has begun and has stopped in
// the middle. So there is nothing to read any more, and their yes counts.
func TestEraseWithAMarkFromBefore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		b.mustWrite("UPDATE trash SET forgotten = 'docs/old'")
		seen := b.entry("docs")
		b.mustWrite("UPDATE trash SET erased = 1")
		if now := b.entry("docs"); seen.Mark == "" || now.Mark != "" {
			t.Fatalf("got the marks %q and %q", seen.Mark, now.Mark)
		}
		tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{seen.ID}, Holds: map[string]int64{seen.ID: 0}, Marks: map[string]string{seen.ID: seen.Mark}})
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and the list has %q", tr.Files, b.inTrash())
		}
	})
}

// The other program has written once more, and an erase has found that, but the server does not say what is there. So the list still
// has the version of which the user has read. He has not read of this one, and it must not go with its folder.
func TestEraseWhatTheListDoesNotHave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "a")
		b.finish(b.remove(at(there, "k/a")).ID)
		b.finish(b.remove(at(there, "k")).ID)
		var read wire.TrashEntry
		for _, text := range []string{"something new", "something newer"} {
			read = b.entry("k/a")
			b.files.set(func() { v.files[b.placeOf("k/a")] = &data{text: text, mtime: time.Now()} })
			if text == "something newer" {
				b.files.failing("look", 1000, wire.Errorf(wire.CodeRemoteDenied, "nobody may look at it"))
			}
			b.finish(b.erase("k/a").ID)
		}
		if now := b.entry("k/a"); *now.Size != *read.Size || *now.Problem != *read.Problem {
			t.Fatalf("got %+v after %+v", now, read)
		}
		_, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry("k").ID}, Marks: map[string]string{read.ID: read.Mark}})
		wantCode(t, err, wire.CodeChanged)
		if time.Sleep(time.Minute); !b.hasFile("something newer") {
			t.Error("what nobody knew about is gone")
		}
	})
}

// An erase has found something else in the place of a file, and nobody could look at that afterwards: the server refuses it, the
// connection is lost, or the engine is killed at that moment. Whoever has seen only the old file counted has not chosen this one.
func TestEraseEverythingAfterNobodyCouldLook(t *testing.T) {
	for _, reason := range []string{"refused", "lost", "killed"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("k/a", "a")
			b.finish(b.remove(at(there, "k/a")).ID)
			b.finish(b.remove(at(there, "k")).ID)
			question, before := b.all(wire.TrashFilter{}), b.entry("k/a")
			b.files.set(func() { v.files[before.Place] = &data{text: "something new", mtime: time.Now()} })
			switch reason {
			case "refused":
				b.files.failing("look", 1000, wire.Errorf(wire.CodeRemoteDenied, "nobody may look at it"))
			case "lost":
				b.files.before("look c_1:"+plainPath(before.Place), func() error { b.files.set(func() { v.down = errUnreachable }); return errUnreachable })
			case "killed":
				b.files.before("look c_1:"+plainPath(before.Place), func() error { time.Sleep(time.Hour); return nil })
			}
			tr := b.erase("k/a")
			b.until(tr.ID, "sure that something else is there", func(wire.Transfer) bool { return b.entry("k/a").Mark != "" })
			if reason == "killed" {
				b.crash()
			}
			b.files.set(func() { b.files.hook, v.down = nil, nil })
			if e := b.entry("k/a"); *e.Size != *before.Size || !e.DeletedAt.Equal(before.DeletedAt) {
				t.Errorf("%s: the list has %d bytes from %v, and nobody has looked", reason, *e.Size, e.DeletedAt)
			}
			b.finish(tr.ID)
			_, err := b.EraseTrash(t.Context(), question)
			wantCode(t, err, wire.CodeChanged)
			if time.Sleep(time.Minute); !b.hasFile("something new") {
				t.Errorf("%s: what nobody knew about is gone", reason)
			}
			if tr := b.finish(b.empty().ID); tr.Files.Failed != 0 || b.hasFile("something new") {
				t.Errorf("%s: the new question is about it, and it is still there: %+v", reason, tr.Files)
			}
		})
	}
}

// An erase has found something else in the place of a file. Whatever happens to the entry after that, the list goes on to say so with
// the same mark, and nobody deletes the thing for good who has not read of it: neither with an older question nor with another try of
// an older transfer.
func TestNewsStayUntilSomebodyHasReadThem(t *testing.T) {
	refused := wire.Errorf(wire.CodeRemoteDenied, "nobody may do that")
	for name, then := range map[string]func(b *bench){
		"put back and deleted again with its folder": func(b *bench) {
			b.finish(b.restoreOne("k").ID)
			b.finish(b.remove(at(there, "k")).ID)
		},
		"a restore that fails": func(b *bench) {
			b.files.failing("move", 1000, &Refused{Err: refused, Lasting: true})
			if tr := b.finish(b.restoreOne("k/a").ID); tr.Files.Failed != 1 {
				b.t.Errorf("got %+v", tr.Files)
			}
		},
		"a restore that is cancelled": func(b *bench) {
			v := b.files.servers[there]
			b.files.set(func() { v.down = errUnreachable })
			if _, err := b.Cancel(b.t.Context(), b.restoreOne("k/a").ID); err != nil {
				b.t.Error(err)
			}
			b.files.set(func() { v.down = nil })
			time.Sleep(time.Hour)
		},
		"an erase that fails": func(b *bench) {
			b.files.failing("erase", 1, refused)
			if tr := b.finish(b.erase("k").ID); tr.Files.Failed != 1 {
				b.t.Errorf("got %+v", tr.Files)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("k/a", "a")
				v.put("k/b", "b")
				b.finish(b.remove(at(there, "k/a")).ID)
				b.finish(b.remove(at(there, "k")).ID)
				b.files.failing("erase", 1, refused)
				older := b.finish(b.erase("k/a").ID)
				b.files.set(func() {
					v.files[b.placeOf("k/a")] = &data{text: "x", mtime: v.files[b.placeOf("k/a")].mtime.Add(time.Hour)}
				})
				b.files.failing("look", 1, refused) // so the list cannot say what is there
				b.finish(b.erase("k/a").ID)
				found := b.entry("k/a")
				then(b)
				e, k := b.entry("k/a"), b.entry("k")
				if e.Mark == "" || e.Mark != found.Mark || e.Problem == nil || !strings.Contains(e.Problem.Message, found.Problem.Message) {
					t.Errorf("got %+v, %+v after %+v, %+v", e, e.Problem, found, found.Problem)
				}
				request := wire.EraseTrash{IDs: []string{k.ID}, Holds: map[string]int64{k.ID: k.Holds}, Marks: map[string]string{}}
				_, err := b.EraseTrash(t.Context(), request)
				wantCode(t, err, wire.CodeChanged)
				_, err = b.Retry(t.Context(), older.ID)
				wantCode(t, err, wire.CodeChanged)
				if time.Sleep(time.Minute); !b.hasFile("x") {
					t.Fatal("what nobody has read of is gone")
				}
				request.Marks[found.ID] = found.Mark
				tr, err := b.EraseTrash(t.Context(), request)
				if err != nil {
					t.Fatal(err)
				}
				if tr = b.finish(tr.ID); tr.Files.Done != 1 || b.hasFile("x") {
					t.Errorf("somebody has read of it: got %+v", tr.Files)
				}
				b.clean(t)
			})
		})
	}
}

// The clock was an hour fast when an erase found something new, and is right again since. Whoever has read of that and has chosen it can
// try once more.
func TestNewsWhileTheClockWasWrong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("a", "a")
		b.finish(b.remove(at(there, "a")).ID)
		b.files.set(func() { b.files.servers[there].files[b.placeOf("a")] = &data{text: "something new", mtime: time.Now()} })
		older := b.finish(b.erase("a").ID)
		b.mustWrite("UPDATE trash SET created_at = created_at + 3600000, news_at = news_at + 3600000")
		b.files.failing("erase", 1, wire.Errorf(wire.CodeRemoteDenied, "nobody may do that"))
		e := b.entry("a")
		tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{e.ID}, Marks: map[string]string{e.ID: e.Mark}})
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Failed != 1 {
			t.Fatalf("got %+v", tr.Files)
		}
		_, err = b.Retry(t.Context(), older.ID)
		wantCode(t, err, wire.CodeChanged)
		if tr = b.again(tr.ID); tr.Files.Done != 1 || b.hasFile("something new") {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// The engine before the update has found something else in the place of a file. Nobody has to find that a second time.
func TestNewsFromBeforeAnUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "a")
		v.put("b", "b")
		b.finish(b.remove(at(there, "a"), at(there, "b")).ID)
		refused := wire.Errorf(wire.CodeRemoteDenied, "nobody may do that")
		b.files.failing("erase", 1, refused)
		older := b.finish(b.erase("a").ID)
		b.files.set(func() { v.files[b.placeOf("a")] = &data{text: "something new", mtime: time.Now()} })
		b.files.failing("look", 1, refused) // so the list cannot say what is there
		b.finish(b.erase("a").ID)
		b.prepare = func() {
			b.prepare = nil
			for _, statement := range slices.Concat(beforeEdits, beforeNotices, beforePause, beforeHalves, beforeJobs, beforeSpeed, beforeTrust, beforeLenses, beforeLinks, beforeOrigin, beforeUses, beforeChanges, beforeVolumes, beforeObjects, beforeMoves, beforeNews, []string{"PRAGMA user_version = 4"}) {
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
		if a, other := b.entry("a"), b.entry("b"); a.Mark == "" || other.Mark != "" || other.Problem != nil {
			t.Errorf("got %+v and %+v", a, other)
		}
		_, err := b.Retry(t.Context(), older.ID)
		wantCode(t, err, wire.CodeChanged)
	})
}

// Something new is in the place of thousands of things, and a request with the marks of all of them is still far from its limit.
func TestMarksStaySmall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.fillTrash(there, 5000)
		b.mustWrite("UPDATE trash SET id = printf('%026d', n)") // as long as they are
		reason := packReason(&wire.ErrorPayload{Code: wire.CodeChanged, Message: "something else is at the place of " + strings.Repeat("ü", 120)})
		b.mustWrite("UPDATE trash SET problem = '" + reason.(string) + "', news = '" + reason.(string) + "', news_at = created_at")
		request := wire.EraseTrash{Holds: map[string]int64{}, Marks: map[string]string{}}
		for next := new(""); next != nil; {
			page, err := b.Trash(t.Context(), wire.TrashFilter{}, *next)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range page.Entries {
				request.IDs, request.Holds[e.ID], request.Marks[e.ID] = append(request.IDs, e.ID), e.Holds, e.Mark
			}
			next = page.Next
		}
		if text := packJSON(request); len(request.Marks) != 5000 || len(text) > 600_000 {
			t.Errorf("%d marks need %d bytes", len(request.Marks), len(text))
		}
		if tr, err := b.EraseTrash(t.Context(), request); err != nil || tr.Files.Total != 5000 {
			t.Errorf("%+v, %v", tr.Files, err)
		}
	})
}

// The rights of the account keep the engine from deleting anything. As soon as somebody has changed them, another try does
// it, and the user has to know that he can ask for one.
func TestEraseAfterTheRightsWereChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		b.finish(b.remove(at(there, "d")).ID)
		b.files.set(func() { v.cannotYet = true })
		tr := b.finish(b.erase("d").ID)
		it, e := one(t, b.items(tr.ID, wire.ItemFailed)), b.entry("d")
		if it.Error.Code != wire.CodeCannotErase || !it.Error.Retryable || it.Error.Message != "not with these rights" || !reflect.DeepEqual(e.Problem, it.Error) {
			t.Errorf("got %+v and %+v", it.Error, e.Problem)
		}
		b.files.set(func() { v.cannotYet, v.cannotErase = false, true })
		if b.again(tr.ID); one(t, b.items(tr.ID, wire.ItemFailed)).Error.Retryable {
			t.Error("nobody can do anything about this")
		}
		b.files.set(func() { v.cannotErase = false })
		if tr = b.again(tr.ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and the list has %q", tr.Files, b.inTrash())
		}
	})
}

// Another program has put something else in the place of a deleted file, so an erase leaves it alone. Another try of the
// same transfer does not say that somebody has looked at it: it is only for what has failed for another reason.
func TestRetryIsNoNewChoice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"d/a", "d/b", "e/c"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d/a"), at(there, "d/b"), at(there, "e/c")).ID)
		b.files.set(func() {
			v.files[b.placeOf("d/a")] = &data{text: "something else", mtime: time.Now()}
			v.stuck = map[string]bool{b.placeOf("d/b"): true}
		})
		erase := b.finish(b.erase("d/a", "d/b", "e/c").ID)
		if erase.Files != (wire.FileCounts{Total: 3, Done: 1, Failed: 2}) {
			t.Fatalf("got %+v", erase.Files)
		}
		b.files.set(func() { v.stuck = nil })
		if tr := b.again(erase.ID); tr.Files != (wire.FileCounts{Total: 3, Done: 2, Failed: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		it, e := one(t, b.items(erase.ID, wire.ItemFailed)), b.entry("d/a")
		if it.Error.Code != wire.CodeChanged || e.Problem == nil || e.Problem.Code != wire.CodeChanged {
			t.Errorf("got %+v and %+v", it.Error, e)
		}
		_, err := b.Retry(t.Context(), erase.ID)
		wantCode(t, err, wire.CodeChanged)
		if !b.hasFile("something else") {
			t.Error("another try has deleted what nobody has chosen")
		}
		if tr := b.finish(b.erase("d/a").ID); tr.Files.Done != 1 || b.hasFile("something else") {
			t.Errorf("chosen again: got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// An erase has failed for a reason that another try can help with. Before that, a second erase finds something else in the
// place of the thing, or it finds out that another one of the list is inside of it. So the first one has to be asked for
// again, too.
func TestRetryAfterAnotherErase(t *testing.T) {
	for _, chosenAgain := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/a", "a")
			b.finish(b.remove(at(there, "d/a")).ID)
			place := b.entry("d/a").Place
			b.files.set(func() { v.stuck = map[string]bool{place: true} })
			first := b.finish(b.erase("d/a").ID)
			b.files.set(func() { v.files[place] = &data{text: "something else", mtime: time.Now()} })
			b.finish(b.erase("d/a").ID) // which refuses it
			if chosenAgain {            // but it cannot be deleted
				b.finish(b.erase("d/a").ID)
			}
			b.files.set(func() { v.stuck = nil })
			if it := one(t, b.items(first.ID, wire.ItemFailed)); it.Error.Code != wire.CodeRemoteDenied {
				t.Fatalf("got %+v", it.Error)
			}
			_, err := b.Retry(t.Context(), first.ID)
			wantCode(t, err, wire.CodeChanged)
			if !b.hasFile("something else") {
				t.Errorf("chosen again %v: another try has deleted what this transfer was not asked for", chosenAgain)
			}
			b.finish(b.erase("d/a").ID)
			b.clean(t)
		})
	}
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"k/a", "k/b", "k/c"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "k/a"), at(there, "k/b")).ID)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("k") + "/c": true} })
		first := b.finish(b.erase("k").ID)
		if first.Files.Failed != 1 {
			t.Fatalf("got %+v", first.Files)
		}
		b.files.set(func() { v.stuck = nil })
		// As many are inside as before, but another transfer has asked for one of them since.
		b.mustWrite("UPDATE trash SET restore = 77 WHERE path = 'k/b'")
		_, err := b.Retry(t.Context(), first.ID)
		wantCode(t, err, wire.CodeChanged)
		b.finish(b.erase("k").ID)
		if len(b.trash("")) != 0 {
			t.Errorf("the list has %q", b.inTrash())
		}
		b.clean(t)
	})
}

// An erase has deleted a part of a folder. Then an old restore is tried again, and says that nothing can come back any
// more. That is the last thing that the list says about the folder, but nothing else is in its place.
func TestRetryAfterARestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.put("d/b", "b")
		b.finish(b.remove(at(there, "d")).ID)
		b.files.failing("move", 1, &Refused{Err: errBadLuck, Lasting: true})
		back := b.finish(b.restoreOne("d").ID)
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("d") + "/b": true} })
		erase := b.finish(b.erase("d").ID)
		if back = b.again(back.ID); back.Files.Failed != 1 || !b.entry("d").Incomplete {
			t.Fatalf("got %+v", back.Files)
		}
		b.files.set(func() { v.stuck = nil })
		if erase = b.again(erase.ID); erase.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and the list has %q", erase.Files, b.inTrash())
		}
		b.clean(t)
	})
}

// An erase was asked for something that is no folder and could not delete it. By now, a folder is in its place, and somebody
// has chosen that for another erase, which could not delete it either. Another try of the first one must not take the folder.
func TestRetryDoesNotTakeAFolderForAFile(t *testing.T) {
	for _, kind := range []wire.EntryKind{wire.File, wire.Link, wire.Special} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			if kind == wire.File {
				v.put("x", "x")
			} else {
				b.files.set(func() { v.others["x"] = string(kind) })
			}
			b.finish(b.remove(at(there, "x")).ID)
			place := b.entry("x").Place
			b.files.set(func() { v.stuck = map[string]bool{place: true} })
			first := b.finish(b.erase("x").ID)
			b.files.set(func() {
				delete(v.files, place)
				delete(v.others, place)
				v.stuck = map[string]bool{place + "/a": true}
			})
			v.put(place+"/a", "something else")
			b.finish(b.erase("x").ID) // which refuses it
			b.finish(b.erase("x").ID) // which cannot delete it
			if e := b.entry("x"); *e.Kind != wire.Folder || e.Problem == nil || e.Problem.Code == wire.CodeChanged {
				t.Fatalf("%s: got %+v", kind, e)
			}
			b.files.set(func() { v.stuck = nil })
			_, err := b.Retry(t.Context(), first.ID)
			if wantCode(t, err, wire.CodeChanged); !b.hasFile("something else") {
				t.Errorf("%s: another try has deleted a folder that nobody has chosen for this transfer", kind)
			}
		})
	}
}

// The list has a link to a folder as a folder, because the server shows it like that, and an erase finds out what it is. It
// is still what was chosen.
func TestRetryOfWhatIsALink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("disk/y", "precious")
		v.put("home/", "")
		v.links = map[string]string{"home/data": "disk"}
		b.finish(b.remove(at(there, "home/data/y")).ID)
		b.finish(b.remove(at(there, "home/data")).ID)
		if e := b.entry("home/data"); *e.Kind != wire.Folder {
			t.Fatalf("got %+v", e)
		}
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("home/data"): true} })
		first := b.finish(b.erase("home/data").ID)
		if e := b.entry("home/data"); *e.Kind != wire.Link || first.Files.Failed != 1 {
			t.Fatalf("got %+v and %+v", e, first.Files)
		}
		b.files.set(func() { v.stuck = nil })
		if first = b.again(first.ID); first.Files.Done != 1 || !slices.Equal(b.inTrash(), []string{"home/data/y"}) {
			t.Errorf("got %+v, and the list has %q", first.Files, b.inTrash())
		}
	})
}

// Two erases of the same folder could not delete it. When that is possible again, it does not matter which one is tried
// again: they would delete the same things, and the user has seen all of them.
func TestRetryOfTheFirstOfTwo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "a")
		v.put("k/b", "b")
		b.finish(b.remove(at(there, "k/a")).ID)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("k") + "/b": true} })
		first, second := b.finish(b.erase("k").ID), b.finish(b.erase("k").ID)
		if first.Files.Failed != 1 || second.Files.Failed != 1 {
			t.Fatalf("got %+v and %+v", first.Files, second.Files)
		}
		b.files.set(func() { v.stuck = nil })
		if first = b.again(first.ID); first.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and the list has %q", first.Files, b.inTrash())
		}
		b.clean(t)
	})
}

// Another transfer still works with something in the folder that an erase could not delete. So the user hears which one
// that is, and not that he has to choose the folder again: that would be refused too.
func TestRetryDuringAnotherTransfer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("k/a", "a")
		v.put("k/b", "b")
		b.finish(b.remove(at(there, "k/a")).ID)
		b.finish(b.remove(at(there, "k")).ID)
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("k") + "/b": true} })
		first := b.finish(b.erase("k").ID)
		if first.Files.Failed != 1 {
			t.Fatalf("got %+v", first.Files)
		}
		b.files.set(func() { v.stuck, v.down = nil, errUnreachable })
		second := b.erase("k")
		time.Sleep(time.Minute)
		_, err := b.Retry(t.Context(), first.ID)
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != second.ID {
			t.Errorf("got %+v", e.Details)
		}
		b.files.set(func() { v.down = nil })
		b.finish(second.ID)
		b.clean(t)
	})
}

func TestForgetEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v, w := b.files.servers[there], b.files.servers[here]
		for _, path := range []string{"a", "b", "c", "d/in", "d/x", "stuck"} {
			v.put(path, path)
		}
		w.put("x", "x")
		b.finish(b.remove(at(there, "d/in")).ID)
		deleted := b.finish(b.remove(at(there, "a"), at(there, "b"), at(there, "d")).ID)
		b.finish(b.remove(at(there, "c"), at(there, "stuck")).ID)
		b.finish(b.remove(at(here, "x")).ID)
		forget := func(f wire.ForgetTrash) (int, error) {
			before := map[string]wire.TrashEntry{}
			for _, e := range b.trash("") {
				before[e.ID] = e
			}
			got, err := b.ForgetEntries(t.Context(), f)
			if len(got.Entries) != got.Removed {
				t.Errorf("%d are gone, and named are %+v", got.Removed, got.Entries)
			}
			for _, e := range got.Entries { // it is the last time that somebody says where they are
				old := before[e.ID]
				if old.Holds = 0; !reflect.DeepEqual(e, old) || e.Place == "" || e.Transfer == "" || slices.ContainsFunc(b.trash(""), func(left wire.TrashEntry) bool { return left.ID == e.ID }) {
					t.Errorf("got %+v, and the list had %+v", e, old)
				}
			}
			return got.Removed, err
		}
		ids := func(paths ...string) (ids []string) {
			for _, path := range paths {
				ids = append(ids, b.entry(path).ID)
			}
			return ids
		}
		_, err := forget(wire.ForgetTrash{IDs: ids("a")})
		wantCode(t, err, wire.CodeBadRequest)
		_, err = forget(wire.ForgetTrash{})
		wantCode(t, err, wire.CodeBadRequest)
		if n, err := forget(wire.ForgetTrash{Missing: true}); err != nil || n != 0 {
			t.Errorf("nobody has looked yet: %d, %v", n, err)
		}

		// Somebody deletes the folders of the trash himself.
		b.files.set(func() {
			v.stuck = map[string]bool{b.placeOf("stuck"): true}
			for _, path := range []string{"a", "x"} {
				folder := above(at("", b.placeOf(path))).Path
				for _, v := range []*server{v, w} {
					for _, path := range v.inside(folder) {
						b.files.unlink(v, path)
					}
				}
			}
		})
		tr := b.finish(b.empty().ID)
		if tr.Files != (wire.FileCounts{Total: 6, Done: 1, Failed: 5}) {
			t.Errorf("got %+v", tr.Files)
		}
		// Without a problem, the first one keeps the others too.
		_, err = forget(wire.ForgetTrash{IDs: ids("a", "d/in")})
		wantCode(t, err, wire.CodeBadRequest)
		if n := len(b.trash("")); n != 6 {
			t.Errorf("%d are left", n)
		}
		calls := b.files.count("")
		time.Sleep(time.Second)
		news := b.listen(0)
		if n, err := forget(wire.ForgetTrash{IDs: append(ids("a", "a"), "unknown")}); err != nil || n != 1 {
			t.Errorf("got %d, %v", n, err)
		}
		time.Sleep(time.Second)
		news.mu.Lock()
		if !slices.ContainsFunc(news.changed, func(tr wire.Transfer) bool { return tr.ID == deleted.ID && tr.InTrash == 2 }) {
			t.Error("nobody was told")
		}
		news.mu.Unlock()
		if n, err := forget(wire.ForgetTrash{Missing: true, Connection: new(here)}); err != nil || n != 1 {
			t.Errorf("got %d, %v", n, err)
		}

		// What is on its way stays, and then the rest is an answer all the same.
		b.files.set(func() { v.down = errUnreachable })
		again := b.erase("b")
		_, err = forget(wire.ForgetTrash{IDs: ids("b")})
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != again.ID {
			t.Errorf("got %v", err)
		}
		b.mustWrite("UPDATE trash SET problem = (SELECT problem FROM trash WHERE path = 'd') WHERE path = 'b'")
		if n, err := forget(wire.ForgetTrash{Missing: true}); err != nil || n != 0 { // d is in the same folder as b
			t.Errorf("got %d, %v", n, err)
		}
		if _, err := b.Cancel(t.Context(), again.ID); err != nil {
			t.Fatal(err)
		}
		if n, err := forget(wire.ForgetTrash{Missing: true}); err != nil || n != 2 {
			t.Errorf("got %d, %v", n, err)
		}
		// What is inside of it has a place of its own, and the last one is there.
		if got := b.inTrash(); !slices.Equal(got, []string{"d/in", "stuck"}) || b.files.count("") > calls+2 {
			t.Errorf("in the trash are %q after %d calls", got, b.files.count("")-calls)
		}
		b.clean(t)
	})
	// A delete is tried again. If the thing had no entry, nobody would find it in the trash.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("d/x", "x")
		b.files.failing("move", 3, errBadLuck)
		tr := b.finish(b.remove(at(there, "d/x")).ID)
		e := b.entry("d/x")
		b.mustWrite(`UPDATE trash SET problem = '{"code":"path_not_found"}'`)
		b.files.waiting("move")
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		_, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{e.ID}})
		wantCode(t, err, wire.CodeInUse)
		b.finish(tr.ID)
		b.clean(t)
	})
}

// On a full disk, the trash cannot be emptied, because nobody can write down what goes. The answer says so, and only that. Nothing can be put
// back either.
func TestEraseOnAFullDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.fillTrash(there, 500)
		pages := b.count("PRAGMA page_count")
		b.mustWrite(fmt.Sprintf("PRAGMA max_page_count = %d", pages))
		_, err := b.EraseTrash(context.Background(), b.all(wire.TrashFilter{}))
		const text = "the disk of this computer is full, so filebridge cannot write down what it deletes, and has deleted nothing; make a little room first: database or disk is full (13)"
		if e := wantCode(t, err, wire.CodeInternal); e.Message != text {
			t.Errorf("got %v", err)
		}
		_, err = b.RestoreTrash(context.Background(), b.ids())
		wantCode(t, err, wire.CodeNoRoom)
		b.mustWrite("PRAGMA max_page_count = 1000000")
		b.finish(b.empty().ID)
		b.clean(t)
	})
}
