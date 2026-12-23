package queue

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// audience notes the events that one reader gets.
type audience struct {
	mu      sync.Mutex
	changed []wire.Transfer
	times   []time.Time
	removed []string
}

func (b *bench) listen(slow time.Duration) *audience {
	a := &audience{}
	b.Subscribe(func(t wire.Transfer) {
		a.mu.Lock()
		a.changed, a.times = append(a.changed, t), append(a.times, time.Now())
		a.mu.Unlock()
		time.Sleep(slow)
	}, func(id string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.removed = append(a.removed, id)
	})
	return a
}

func TestEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 100 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "0123456789")
		}
		b.files.hook = func(context.Context, string) error { time.Sleep(10 * time.Millisecond); return nil }
		quick, slow := b.listen(0), b.listen(10*time.Second)
		begin := time.Now()
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		took := time.Since(begin)
		if took > 10*time.Second {
			t.Errorf("a slow reader holds up the queue: it took %v", took)
		}
		time.Sleep(time.Minute)

		quick.mu.Lock()
		defer quick.mu.Unlock()
		for i := 1; i < len(quick.times); i++ {
			if gap := quick.times[i].Sub(quick.times[i-1]); gap < eventPause {
				t.Errorf("only %v between two events", gap)
			}
		}
		if n := len(quick.changed); n < int(took/eventPause)-2 {
			t.Errorf("%d events in %v", n, took)
		}
		slow.mu.Lock()
		defer slow.mu.Unlock()
		if n := len(slow.changed); n < 2 || n > 5 {
			t.Errorf("the slow reader got %d events", n)
		}
		for _, a := range []*audience{quick, slow} {
			if last := a.changed[len(a.changed)-1]; last.ID != tr.ID || last.State != wire.TransferFinished || last.Files.Done != 100 {
				t.Errorf("the last event is not the end: %+v", last)
			}
		}
	})
}

func TestEventForEveryChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		b.files.servers[here].put("a", strings.Repeat("x", 100))
		a := b.listen(0)
		last := func() wire.Transfer {
			time.Sleep(eventPause)
			synctest.Wait()
			a.mu.Lock()
			defer a.mu.Unlock()
			if len(a.changed) == 0 {
				return wire.Transfer{}
			}
			return a.changed[len(a.changed)-1]
		}
		tr := b.create("", at(there, ""), at(here, "a"))
		if got := last(); got.ID != tr.ID || got.State != wire.TransferActive {
			t.Errorf("after Create: %+v", got)
		}
		b.Pause(t.Context(), tr.ID)
		if got := last(); got.State != wire.TransferPaused {
			t.Errorf("after Pause: %+v", got)
		}
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.Resume(t.Context(), tr.ID)
		if got := last(); got.State != wire.TransferWaiting || got.Reason == nil {
			t.Errorf("while the target is offline: %+v", got)
		}
		b.Cancel(t.Context(), tr.ID)
		if got := last(); got.State != wire.TransferCancelled {
			t.Errorf("after Cancel: %+v", got)
		}
		b.Remove(t.Context(), tr.ID)
		last()
		if len(a.removed) != 1 || a.removed[0] != tr.ID {
			t.Errorf("after Remove: %v", a.removed)
		}
	})
}

func TestSpeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly() // partSize bytes per second and file
		for _, name := range []string{"d/a", "d/b"} {
			b.files.servers[here].put(name, strings.Repeat("x", 100*partSize))
		}
		a := b.listen(0)
		tr := b.create("", at(there, ""), at(here, "d"))
		if tr.Speed != 0 || tr.ETA != nil {
			t.Errorf("before the first byte: %+v", tr)
		}
		time.Sleep(30 * time.Second)
		tr = b.get(tr.ID)
		left := tr.Bytes.Total - tr.Bytes.Done
		if tr.Speed < partSize*3/2 || tr.Speed > partSize*5/2 || tr.ETA == nil || *tr.ETA < left/tr.Speed || *tr.ETA > left/tr.Speed+1 {
			t.Errorf("got the speed %d and %v seconds for the other %d bytes", tr.Speed, tr.ETA, left)
		}
		if tr.Bytes.Done < 20*2*partSize || tr.Files.Done != 0 {
			t.Errorf("after 30 seconds: %+v, %+v", tr.Bytes, tr.Files)
		}
		// The server hangs. Nothing happens any more, and that has to be seen.
		b.files.set(func() { b.files.hook = func(ctx context.Context, _ string) error { <-ctx.Done(); return nil } })
		time.Sleep(time.Minute)
		a.mu.Lock()
		if last := a.changed[len(a.changed)-1]; last.Speed != 0 || last.ETA != nil {
			t.Errorf("a minute after the last byte, readers see %+v", last)
		}
		a.mu.Unlock()
	})
}

// A file that begins again has not made the transfer faster.
func TestMeter(t *testing.T) {
	now := time.Unix(1000, 0)
	var m meter
	if m.speed(now) != 0 {
		t.Error("a speed without a byte")
	}
	for range 100 {
		now = now.Add(100 * time.Millisecond)
		m.add(50, now)
	}
	if got := m.speed(now); got < 450 || got > 550 {
		t.Errorf("got %d bytes per second, want 500", got)
	}
	if n := len(m.samples); n > 60 {
		t.Errorf("%d samples for five seconds", n)
	}
	if got := m.speed(now.Add(2 * speedWindow)); got != 0 {
		t.Errorf("got %d after a long pause", got)
	}
	m.add(5000, now.Add(time.Hour))
	if got := m.speed(now.Add(time.Hour)); got != 1000 {
		t.Errorf("got %d right after a long pause, want 5000 bytes in five seconds", got)
	}
}
