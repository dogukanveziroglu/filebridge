package queue

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestPlacesMeet(t *testing.T) {
	var all places
	for _, path := range []string{"a/b/c", "a/b/d", "x", "\u00c9t\u00e9/1"} {
		all.add(at(there, path))
	}
	for path, want := range map[string]string{
		"a/b/c": "a/b/c", "A/B/C": "a/b/c", "a/b/c/d/e": "a/b/c", "a": "a/b/c", "x/y": "x", "": "a/b/c", "e\u0301te\u0301": "\u00c9t\u00e9/1",
		"a/b/cc": "", "a/c": "", "xx": "", "b": "",
	} {
		if got, found := all.meet(at(there, path)); got.Path != want || found != (want != "") {
			t.Errorf("%q meets %q, want %q", path, got.Path, want)
		}
	}
	if got, found := all.meet(at(here, "a/b/c")); found {
		t.Errorf("%v is at another connection", got)
	}
	all.add(at(here, ""))
	if _, found := all.meet(at(here, "anything")); !found {
		t.Error("everything is below the root")
	}
}

// waitingFor is a transfer that does not begin, because its server is away.
type waitingFor struct {
	name string
	make func(b *bench) (wire.Transfer, error)
}

func asking(name string, n wire.NewTransfer) waitingFor {
	return waitingFor{name, func(b *bench) (wire.Transfer, error) { return b.Create(b.t.Context(), n) }}
}

func newMove(target, name string, sources ...string) waitingFor {
	n := wire.NewTransfer{Operation: wire.OperationMove, Target: new(at(there, target)), Name: name}
	for _, path := range sources {
		n.Sources = append(n.Sources, wire.Sources(at(there, path))...)
	}
	return asking(fmt.Sprintf("move %q to %s %s", sources, target, name), n)
}

func newDelete(path string) waitingFor {
	return asking("delete "+path, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, path))})
}

func newCopy(from, to wire.Location) waitingFor {
	return asking(fmt.Sprintf("copy %v to %v", from, to), wire.NewTransfer{Sources: wire.Sources(from), Target: &to})
}

// What one transfer takes away must be nothing that another one works with, whichever comes first.
func TestInTheWay(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		one, other waitingFor
		refused    bool
	}{
		{newDelete("d"), newDelete("d"), true},
		{newDelete("d"), newDelete("D/x"), true},
		{newDelete("d"), newDelete("e"), false},
		{newDelete("d/x"), newDelete("d/y"), false},
		{newDelete("d/x"), newMove("t", "", "d"), true},
		{newDelete("t"), newMove("t", "", "d"), true},
		{newDelete("t/d"), newMove("t", "", "d"), true},
		{newDelete("t/other"), newMove("t", "", "d"), false},
		{newDelete("a"), newMove("", "a", "b"), true},
		{newDelete("d/a"), newMove("", "old", "d/.filebridge-trash"), true},
		{newDelete("d/a"), newMove("", "old", "d/filebridge-trash"), true},
		{newDelete("d/a"), newMove("", "old", "d/.filebridge-trash/op"), false},
		{newDelete("d/a"), newMove("", "old", "d/e/.filebridge-trash"), false},
		{newMove("t", "", "d"), newMove("t", "", "e"), false},
		{newMove("t", "", "d"), newMove("d", "", "e"), true},
		{newMove("", "b", "a"), newMove("", "c", "b"), true},
		{newMove("", "b", "a"), newMove("", "a", "c"), true},
		{newDelete("d"), newCopy(at(there, "d"), at(here, "")), true},
		{newDelete("d/x"), newCopy(at(there, "d"), at(here, "")), true},
		{newDelete("d"), newCopy(at(there, "d/x"), at(here, "")), true},
		{newDelete("d"), newCopy(at(there, ""), at(here, "")), true},
		{newDelete("d"), newCopy(at(there, "e"), at(here, "")), false},
		{newDelete("t"), newCopy(at(here, "x"), at(there, "t")), true},
		{newDelete("t/x"), newCopy(at(here, "x"), at(there, "t")), true},
		{newDelete("t/y"), newCopy(at(here, "x"), at(there, "t")), false},
		{newDelete("t/y"), newCopy(at(here, ""), at(there, "t")), true},
		{newMove("t", "", "d"), newCopy(at(here, "x"), at(there, "t")), false},
		{newMove("t", "", "d"), newCopy(at(here, "x"), at(there, "d")), true},
		{newMove("t", "", "d"), newCopy(at(there, "t"), at(here, "")), false},
		{newCopy(at(here, "x"), at(there, "t")), newCopy(at(there, "t"), at(here, "")), false},
	} {
		for _, reverse := range []bool{false, true} {
			one, other := test.one, test.other
			if reverse {
				one, other = other, one
			}
			for _, pause := range []bool{false, true} {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					b.files.servers[there].down, b.files.servers[here].down = errUnreachable, errUnreachable
					first, err := one.make(b)
					if err != nil {
						t.Fatal(err)
					}
					if pause {
						if _, err := b.Pause(t.Context(), first.ID); err != nil {
							t.Fatal(err)
						}
					}
					what := fmt.Sprintf("%s, then %s, paused %v", one.name, other.name, pause)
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
					if all, err := b.List(t.Context()); err != nil || len(all) != 1 {
						t.Errorf("%s: %d transfers, %v", what, len(all), err)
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
}

// What a transfer has done already is in nobody's way any more, but a folder that is copied is, because
// something inside of it can still be to do.
func TestInTheWayWhileItWorks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		var all []wire.Location
		for i := range 20 {
			v.put(fmt.Sprintf("d/%02d", i), "x")
			all = append(all, at(there, fmt.Sprintf("d/%02d", i)))
			b.files.servers[here].put(fmt.Sprintf("copied/%02d", i), "content")
		}
		b.files.slowMoves()
		tr := b.remove(all...)
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		done := b.items(tr.ID, wire.ItemDone)[0].Source.Path
		b.files.set(func() { v.put(done, "a new one") })
		if _, err := newDelete(done).make(b); err != nil {
			t.Errorf("it is done: %v", err)
		}
		running := b.items(tr.ID, wire.ItemMoving)[0]
		if _, err := newDelete(running.Source.Path).make(b); err == nil {
			t.Error("it is just being deleted")
		}

		// What is still to be deleted needs its folder in the trash.
		folder := above(*b.items(tr.ID, wire.ItemDone)[0].Trashed).Path
		if _, err := newMove("", "", folder).make(b); err == nil {
			t.Error("the folder in the trash is just being filled")
		}

		b.files.slowly()
		copied := b.create("", at(there, ""), at(here, "copied"))
		b.until(copied.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		_, err := newDelete("copied/00").make(b)
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != copied.ID {
			t.Errorf("got %v", err)
		}
		// Neither the file by which the copy knows its target, nor a half-copied one.
		var partial []string
		for len(b.files.temporary()) == 0 {
			time.Sleep(100 * time.Millisecond)
		}
		b.files.set(func() { partial = append(partial, v.marker()) })
		partial = append(partial, b.files.temporary()...)
		for _, path := range partial {
			for _, other := range []waitingFor{newDelete(path), newMove("d", "", path), newMove("", "thesis.txt", path)} {
				_, err := other.make(b)
				if err == nil {
					t.Errorf("%s: nobody has refused that", other.name)
					continue
				}
				if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != copied.ID {
					t.Errorf("%s: got %v", other.name, err)
				}
			}
		}
		b.finish(copied.ID)
		b.finish(b.remove(at(there, "copied")).ID)
	})
}

// As long as nobody knows whether something is in the trash, nobody takes it out of there.
func TestTrashInTheWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		b.files.errorsAt("after move", errUnreachable)
		tr := b.remove(at(there, "d"))
		time.Sleep(time.Second)
		b.files.set(func() { v.down = errUnreachable })
		var place string
		b.files.set(func() {
			for path := range v.files {
				place = path
			}
		})
		for _, path := range []string{place, above(at(there, place)).Path, ".filebridge-trash"} {
			_, err := newMove("", "", path).make(b)
			if path == ".filebridge-trash" {
				_, err = newMove("", "old", path).make(b)
			}
			if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != tr.ID {
				t.Errorf("%s: got %v", path, err)
			}
		}
	})
}

// A transfer that has ended can be tried again. By then, another one can work with the same things.
func TestRetryInTheWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		b.files.servers[here].put("d/a", "a")
		b.files.servers[here].put("d/b", "b")
		deleted := b.finish(b.remove(at(there, "d")).ID)
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "upload c_1:d/b") {
				return errBadLuck
			}
			return nil
		}
		copied := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if deleted.Files.Failed != 1 || copied.Files.Failed != 1 {
			t.Fatalf("got %+v and %+v", deleted.Files, copied.Files)
		}
		b.files.set(func() { b.files.hook = nil; v.down = errUnreachable })
		if _, err := b.Retry(t.Context(), copied.ID); err != nil {
			t.Fatal(err)
		}
		_, err := b.Retry(t.Context(), deleted.ID)
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != copied.ID {
			t.Errorf("got %v", err)
		}
		if got := b.get(deleted.ID); got.State != wire.TransferFinished || got.Files.Failed != 1 {
			t.Errorf("got %+v", got)
		}
		// Asking again for one that works is no error.
		if _, err := b.Retry(t.Context(), copied.ID); err != nil {
			t.Error(err)
		}
		b.files.set(func() { v.down = nil })
		b.finish(copied.ID)
		b.files.waiting("move")
		if _, err := b.Retry(t.Context(), deleted.ID); err != nil {
			t.Fatal(err)
		}
		_, err = b.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(there, "d")), Target: new(at(here, ""))})
		if err == nil {
			t.Error("the copy has read what is just being deleted")
		}
		if tr := b.finish(deleted.ID); tr.Files.Done != 1 || tr.InTrash != 1 {
			t.Errorf("got %+v", tr)
		}
	})
}

// Two transfers with thousands of things are compared in a moment. If each path was compared with each
// other one, this would take many minutes.
func TestManyInTheWay(t *testing.T) {
	const many = 10000
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].down = errUnreachable
		list := func(folder string) (all []wire.Location) {
			for i := range many {
				all = append(all, at(there, fmt.Sprintf("%s/%05d/a file with a longer name", folder, i)))
			}
			return all
		}
		first := b.remove(list("one")...)
		b.remove(list("two")...)
		sources := append(list("three"), at(there, fmt.Sprintf("one/%05d", many-1)))
		_, err := b.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(sources...)})
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != first.ID {
			t.Errorf("got %v", err)
		}
	})
}

// Whatever an upload makes for a moment has its id in the name.
func TestPartialID(t *testing.T) {
	for path, want := range map[string]string{
		"a/fb-x1.partial": "x1", ".fb-x1.partial": "x1", "a/b/fb-x1.new.partial": "x1",
		"fb-x1.partial/a": "", "fb-x1": "", "x1.partial": "", "a/fb.partial": "",
	} {
		if id, ok := partialID(path); id != want && ok || ok != (want != "") {
			t.Errorf("%s: got %q, %v, want %q", path, id, ok, want)
		}
	}
}
