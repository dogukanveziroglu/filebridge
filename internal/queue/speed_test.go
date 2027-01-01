package queue

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// forWhom says for whom the last uploads were made, by their targets.
type forWhom struct {
	mu  sync.Mutex
	all map[string]pace.Who
}

func (b *bench) forWhom() *forWhom {
	f := &forWhom{all: map[string]pace.Who{}}
	b.files.set(func() {
		before := b.files.hook
		b.files.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "upload ") {
				f.mu.Lock()
				f.all[call], _ = pace.WhoIn(ctx)
				f.mu.Unlock()
			}
			if before != nil {
				return before(ctx, call)
			}
			return nil
		}
	})
	return f
}

func (f *forWhom) of(call string) pace.Who {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.all["upload "+call]
}

// A transfer has one limit for all its files. It holds for what is on its way, for what begins later, and in the next engine.
func TestLimitOfATransfer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		for _, name := range []string{"d/a", "d/b", "e/c"} {
			b.files.servers[here].put(name, strings.Repeat("x", 100*partSize))
		}
		who := b.forWhom()
		mine, other := b.create("", at(there, ""), at(here, "d")), b.create("", at(there, ""), at(here, "e"))
		time.Sleep(10 * time.Second)
		a := who.of(there + ":" + b.target(mine.ID, "a")).Own
		if a == nil || a.Rate(pace.Up) != 0 {
			t.Fatalf("without a limit: %+v", a)
		}
		got, err := b.SetSpeed(t.Context(), mine.ID, 500_000)
		if err != nil || got.SpeedLimit != 500_000 {
			t.Errorf("got %+v, %v", got, err)
		}
		synctest.Wait()
		if a.Rate(pace.Up) != 500_000 || a.Rate(pace.Down) != 500_000 {
			t.Errorf("what is on its way has %d and %d", a.Rate(pace.Up), a.Rate(pace.Down))
		}
		if two := who.of(there + ":" + b.target(mine.ID, "b")).Own; two != a {
			t.Error("two files of a transfer have two limits")
		}
		if c := who.of(there + ":" + b.target(other.ID, "c")); c.Own == a || c.Own.Rate(pace.Up) != 0 || c.IsAwaited {
			t.Errorf("another transfer: %+v", c)
		}
		b.close()
		b.open()
		who = b.forWhom()
		time.Sleep(time.Minute)
		if a := who.of(there + ":" + b.target(mine.ID, "a")).Own; a == nil || a.Rate(pace.Up) != 500_000 || b.get(mine.ID).SpeedLimit != 500_000 {
			t.Errorf("after a restart: %+v", b.get(mine.ID))
		}
		if got, err := b.SetSpeed(t.Context(), mine.ID, 0); err != nil || got.SpeedLimit != 0 {
			t.Errorf("none: %+v, %v", got, err)
		}
		n := wire.NewTransfer{Sources: wire.Sources(at(here, "e/c")), Target: &wire.Location{Connection: there}, SpeedLimit: 20_000}
		if limited, err := b.Create(t.Context(), n); err != nil || b.get(limited.ID).SpeedLimit != 20_000 {
			t.Errorf("a limit from the start: %+v, %v", limited, err)
		}
		// What the server does by itself has no speed. Nobody may think that there is a limit for it, neither from the start nor later.
		b.files.servers[here].put("f/free", "x")
		n.Operation, n.Sources, n.Target = wire.OperationMove, wire.Sources(at(here, "f/free")), &wire.Location{Connection: here}
		if made, err := b.Create(t.Context(), n); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("a limit for a move within a server: %+v, %v", made, err)
		}
		if _, err := b.SetSpeed(t.Context(), "t_none", 0); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("an unknown transfer: %v", err)
		}
		if _, err := b.Cancel(t.Context(), other.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := b.SetSpeed(t.Context(), other.ID, 500_000); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("a transfer that has ended: %v", err)
		}
	})
}

// target returns the place of a file of a transfer.
func (b *bench) target(id, name string) string {
	b.t.Helper()
	page, err := b.Items(b.t.Context(), id, "", "")
	if err != nil {
		b.t.Fatal(err)
	}
	for _, it := range page.Items {
		if it.Target != nil && strings.HasSuffix(it.Target.Path, name) {
			return it.Target.Path
		}
	}
	b.t.Fatalf("%s has no %s: %+v", id, name, page.Items)
	return ""
}

// What a program has saved goes before the copies.
func TestSavedFilesAreAwaited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		who := p.forWhom()
		p.save("new.txt", "mine", nil)
		time.Sleep(time.Minute)
		if !who.of(there + ":new.txt").IsAwaited {
			t.Errorf("got %+v", who.all)
		}
		p.settled()
	})
}

// Some services get a large part of a file at once, and some take the hash of all of it before they send anything. As long as its source is read, the
// copy is alive, so that nobody takes its place.
func TestCollectingIsNoStandstill(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		r := &run{kind: uploading, state: wire.ItemCopying, connections: []string{there, here}, servers: []string{there, here}, moved: time.Now()}
		b.Service.mu.Lock()
		b.runs[r] = true
		b.Service.mu.Unlock()
		defer b.end(r)
		moved := func() time.Duration {
			b.Service.mu.Lock()
			defer b.Service.mu.Unlock()
			return time.Since(r.moved)
		}
		time.Sleep(quietLimit)
		b.progress(r, nil, Progress{State: wire.ItemCopying, Read: 1000})
		if quiet := moved(); quiet != 0 || r.bytes != 0 {
			t.Errorf("a copy whose source is read is quiet for %v, and has sent %d bytes", quiet, r.bytes)
		}
		time.Sleep(quietLimit)
		b.progress(r, nil, Progress{State: wire.ItemCopying, Read: 1000, Bytes: 500})
		if quiet := moved(); quiet != 0 || r.bytes != 500 {
			t.Errorf("a copy that sends what it has read is quiet for %v, and has sent %d bytes", quiet, r.bytes)
		}
		time.Sleep(quietLimit)
		b.progress(r, nil, Progress{State: wire.ItemCopying, Read: 1000, Bytes: 500})
		if quiet := moved(); quiet != quietLimit {
			t.Errorf("a copy that does nothing is quiet for %v", quiet)
		}
	})
}
