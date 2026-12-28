package queue

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Whatever still has a place in a connection counts, at both ends of a transfer, and nothing else does.
func TestUses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		want := func(when string, source, target wire.Uses) {
			t.Helper()
			for connection, want := range map[string]wire.Uses{here: source, there: target, "c_none": {}} {
				if got, err := b.Uses(t.Context(), connection); err != nil || got != want {
					t.Errorf("%s: %s has %+v, %v; want %+v", when, connection, got, err, want)
				}
			}
		}
		one := wire.Uses{Transfers: 1}
		want("at the beginning", wire.Uses{}, wire.Uses{})
		b.files.servers[here].put("a", strings.Repeat("x", 100))
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		lost := b.create("", at(there, ""), at(here, "a"))
		time.Sleep(10 * time.Second)
		want("the address is wrong", one, one)
		if _, err := b.Cancel(t.Context(), lost.ID); err != nil {
			t.Fatal(err)
		}
		want("cancelled to correct the address", wire.Uses{}, wire.Uses{})
		b.files.set(func() { b.files.servers[there].down = nil })
		b.files.slowly()
		copied := b.create("", at(there, ""), at(here, "a"))
		time.Sleep(10 * time.Second)
		want("while it copies", one, one)
		if _, err := b.Pause(t.Context(), copied.ID); err != nil {
			t.Fatal(err)
		}
		want("paused", one, one)
		if _, err := b.Resume(t.Context(), copied.ID); err != nil {
			t.Fatal(err)
		}
		b.finish(copied.ID)
		want("whole", wire.Uses{}, wire.Uses{})

		refused := wire.Errorf(wire.CodeRemoteDenied, "no")
		b.files.before("upload", func() error {
			if refused != nil {
				return refused
			}
			return nil
		})
		b.files.servers[here].put("b", "x")
		failed := b.finish(b.create("", at(there, ""), at(here, "b")).ID)
		if failed.Files.Failed != 1 {
			t.Fatalf("got %+v", failed)
		}
		want("failed, so it can be tried again", one, one)
		if err := b.Remove(t.Context(), failed.ID); err != nil {
			t.Fatal(err)
		}
		want("removed", wire.Uses{}, wire.Uses{})

		refused = nil
		b.finish(b.remove(at(there, "a")).ID)
		want("in the trash", wire.Uses{}, wire.Uses{InTrash: 1})

		// A copy that was given up, and whose rest nobody could delete yet.
		b.files.servers[here].put("c", strings.Repeat("x", 100))
		given := b.create("", at(there, ""), at(here, "c"))
		time.Sleep(10 * time.Second)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		time.Sleep(10 * time.Second)
		if _, err := b.Cancel(t.Context(), given.ID); err != nil {
			t.Fatal(err)
		}
		want("the rest of a copy", wire.Uses{Unfinished: 1}, wire.Uses{Unfinished: 1, InTrash: 1})
		if err := b.Remove(t.Context(), given.ID); err != nil {
			t.Fatal(err)
		}
		want("the rest without its transfer", wire.Uses{Unfinished: 1}, wire.Uses{Unfinished: 1, InTrash: 1})
		b.files.set(func() { b.files.servers[there].down = nil })
		time.Sleep(longestPause + time.Second)
		want("tidied", wire.Uses{}, wire.Uses{InTrash: 1})

		// Nothing is left of this one, and nobody can try it again, although something has failed.
		b.files.failing("upload c_1:b", 100, wire.Errorf(wire.CodeRemoteDenied, "no"))
		b.files.servers[here].put("c", strings.Repeat("x", 100_000))
		stopped := b.create("", at(there, ""), at(here, "b"), at(here, "c"))
		b.until(stopped.ID, "copying after a failure", func(t wire.Transfer) bool { return t.Files.Failed == 1 })
		if _, err := b.Cancel(t.Context(), stopped.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(longestPause)
		if tr, err := b.Retry(t.Context(), stopped.ID); err != nil || tr.State != wire.TransferCancelled || tr.Files.Failed != 1 || tr.Files.Total != 2 {
			t.Fatalf("got %+v, %v", tr, err)
		}
		want("cancelled", wire.Uses{}, wire.Uses{InTrash: 1})
	})
}
