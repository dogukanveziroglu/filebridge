package pace

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The clock of these tests is that of testing/synctest: a second is over when nobody has anything to do any more.

const megabyte = 1_000_000

// runner takes pieces of a flow for as long as the test wants, and counts them.
type runner struct {
	flow *Flow
	way  Way
	ctx  context.Context
	stop context.CancelFunc

	mu   sync.Mutex
	came int64
}

func run(t *testing.T, f *Flow, way Way, block int) *runner {
	ctx, stop := context.WithCancel(context.Background())
	r := &runner{flow: f, way: way, ctx: ctx, stop: stop}
	ended := make(chan struct{})
	t.Cleanup(func() { stop(); <-ended })
	go func() {
		defer close(ended)
		for ctx.Err() == nil { // without a limit, Take does not look
			n := min(block, f.Piece(way))
			err := f.Take(ctx, way, n, nil)
			if err != nil {
				return
			}
			r.mu.Lock()
			r.came += int64(n)
			r.mu.Unlock()
			time.Sleep(100 * time.Microsecond) // what a fast line needs for it
		}
	}()
	return r
}

func (r *runner) count() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.came
}

// in returns what comes in a time, in bytes per second.
func (r *runner) in(d time.Duration) float64 {
	before := r.count()
	time.Sleep(d)
	return float64(r.count()-before) / d.Seconds()
}

func isAbout(got, want, tolerance float64) bool { return math.Abs(got-want) <= want*tolerance }

func TestLimitHolds(t *testing.T) {
	for _, test := range []struct {
		rate  int64
		block int
	}{{10_000, 32 << 10}, {50_000, 1 << 20}, {2 * megabyte, 32 << 10}, {2 * megabyte, 1000}, {100 * megabyte, 32 << 10}} {
		synctest.Test(t, func(t *testing.T) {
			p := New()
			p.Set(0, test.rate)
			r := run(t, p.Flow(Who{}), Down, test.block)
			if got := r.in(20 * time.Second); !isAbout(got, float64(test.rate), 0.03) {
				t.Errorf("a limit of %d with blocks of %d brings %.0f", test.rate, test.block, got)
			}
		})
	}
}

func TestLargeBlockCountsInFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(megabyte, 0)
		f, began := p.Flow(Who{}), time.Now()
		if err := f.Take(t.Context(), Up, 10*megabyte, nil); err != nil { // read before there was a limit
			t.Fatal(err)
		}
		if took := time.Since(began); took < 9*time.Second || took > 10*time.Second {
			t.Errorf("10 MB took %v with 1 MB/s", took)
		}
	})
}

func TestConnectionsShareOneLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(0, 2*megabyte)
		var flows []*runner
		for range 10 {
			flows = append(flows, run(t, p.Flow(Who{}), Down, 32<<10))
		}
		time.Sleep(10 * time.Second)
		var all int64
		for i, r := range flows {
			all += r.count()
			if got := float64(r.count()) / 10; !isAbout(got, 200_000, 0.1) {
				t.Errorf("connection %d has %.0f bytes per second", i, got)
			}
		}
		if got := float64(all) / 10; !isAbout(got, 2*megabyte, 0.04) {
			t.Errorf("ten connections have %.0f bytes per second together", got)
		}
	})
}

// One copy with four connections has the same share as one with a single one.
func TestConnectionsOfOneFlowShareItsPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(megabyte, 0)
		one, many := p.Flow(Who{}), p.Flow(Who{})
		single := run(t, one, Up, 32<<10)
		var parts []*runner
		for range 4 {
			parts = append(parts, run(t, many, Up, 32<<10))
		}
		time.Sleep(20 * time.Second)
		var all int64
		for _, r := range parts {
			all += r.count()
		}
		if !isAbout(float64(all), float64(single.count()), 0.1) {
			t.Errorf("four connections of one copy have %d bytes, and the only one of another %d", all, single.count())
		}
	})
}

func TestWhoWaitsGoesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(0, megabyte)
		var large []*runner
		for range 8 {
			large = append(large, run(t, p.Flow(Who{}), Down, 32<<10))
		}
		time.Sleep(30 * time.Second)
		small, began := p.Flow(Who{IsAwaited: true}), time.Now()
		if err := small.Take(t.Context(), Down, 1000, nil); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > 100*time.Millisecond {
			t.Errorf("a file of 1 kB waited %v beside eight copies", took)
		}
		began = time.Now()
		if err := small.Take(t.Context(), Down, 800_000, nil); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > 1100*time.Millisecond {
			t.Errorf("a file of 800 kB took %v beside eight copies with 1 MB/s", took)
		}
		run(t, p.Flow(Who{IsAwaited: true}), Down, 32<<10) // a film
		time.Sleep(10 * time.Second)
		before := int64(0)
		for _, r := range large {
			before += r.count()
		}
		time.Sleep(10 * time.Second)
		after := int64(0)
		for _, r := range large {
			after += r.count()
		}
		if got := float64(after-before) / 10; !isAbout(got, megabyte/5, 0.15) {
			t.Errorf("beside a film the copies have %.0f bytes per second", got)
		}
	})
}

// Each small file is a new flow, and it is next. With thousands of them, one after the other, a large copy still goes on beside them, and so does a film
// beside a program that searches in a folder.
func TestSmallFilesLeaveRoomForALargeOne(t *testing.T) {
	for _, who := range []Who{{}, {IsAwaited: true}} {
		synctest.Test(t, func(t *testing.T) {
			p := New()
			p.Set(0, megabyte)
			large := run(t, p.Flow(who), Down, 32<<10)
			ctx, stop := context.WithCancel(t.Context())
			var others sync.WaitGroup
			for range 4 {
				others.Go(func() {
					for ctx.Err() == nil {
						_ = p.Flow(who).Take(ctx, Down, 10_000, nil)
						time.Sleep(time.Millisecond)
					}
				})
			}
			if got := large.in(30 * time.Second); !isAbout(got, megabyte/5, 0.15) {
				t.Errorf("beside four small files at a time, the large one has %.0f bytes per second of %d", got, megabyte)
			}
			stop()
			others.Wait()
		})
	}
}

// Whoever comes new does not wait for all that the others have asked for before, and gets nothing for the time when nobody has seen it.
func TestNewFlowIsNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(0, 100_000)
		early := run(t, p.Flow(Who{}), Down, 32<<10)
		time.Sleep(time.Minute)
		late := run(t, p.Flow(Who{}), Down, 32<<10)
		a, b := early.count(), late.count()
		time.Sleep(10 * time.Second)
		a, b = early.count()-a, late.count()-b
		if !isAbout(float64(a), float64(b), 0.1) {
			t.Errorf("the one that was there has got %d bytes, and the new one %d", a, b)
		}
	})
}

func TestChangeWhileSomebodyWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(10_000, 0)
		r := run(t, p.Flow(Who{}), Up, 32<<10)
		if got := r.in(10 * time.Second); !isAbout(got, 10_000, 0.15) {
			t.Errorf("%.0f with 10,000", got)
		}
		p.Set(megabyte, 0)
		if got := r.in(10 * time.Second); !isAbout(got, megabyte, 0.05) {
			t.Errorf("%.0f with 1,000,000", got)
		}
		p.Set(20_000, 0) // what was saved up with the fast limit would be more than ten seconds of this one
		if got := r.in(10 * time.Second); !isAbout(got, 20_000, 0.15) {
			t.Errorf("%.0f with 20,000", got)
		}
		done := make(chan error, 1)
		go func() { done <- p.Flow(Who{}).Take(context.Background(), Up, 10*megabyte, nil) }()
		time.Sleep(time.Second)
		began := time.Now()
		p.Set(0, 0)
		if err := <-done; err != nil || time.Since(began) > 0 {
			t.Errorf("after the end of the limit it took %v more, %v", time.Since(began), err)
		}
	})
}

// What an idle line has saved with a fast limit would be minutes of a slow one, and so would what somebody has borrowed.
func TestChangeOfAnIdleLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(100*megabyte, 0)
		time.Sleep(time.Minute)
		p.Set(20_000, 0)
		if got := run(t, p.Flow(Who{}), Up, 32<<10).in(10 * time.Second); got > 22_000 {
			t.Errorf("%.0f bytes per second with 20,000", got)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(megabyte, 0)
		hasty := p.Flow(Who{})
		calm := hasty.Hurry(0)
		_ = hasty.Take(t.Context(), Up, 5*megabyte, nil) // it owes a second of this limit
		calm()
		p.Set(20_000, 0)
		began := time.Now()
		if err := p.Flow(Who{}).Take(t.Context(), Up, 1000, nil); err != nil || time.Since(began) > time.Second {
			t.Errorf("the next one waited %v, %v", time.Since(began), err)
		}
	})
}

func TestCancelWaitsForNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(10_000, 0)
		other := run(t, p.Flow(Who{}), Up, 32<<10)
		ctx, cancel := context.WithCancelCause(t.Context())
		done := make(chan error, 1)
		go func() { done <- p.Flow(Who{}).Take(ctx, Up, 10*megabyte, nil) }()
		time.Sleep(5 * time.Second)
		why, began := errors.New("paused"), time.Now()
		cancel(why)
		if err := <-done; !errors.Is(err, why) || time.Since(began) > 0 {
			t.Errorf("it took %v, and the error is %v", time.Since(began), err)
		}
		if got := other.in(10 * time.Second); !isAbout(got, 10_000, 0.15) { // it has left the line
			t.Errorf("the other one has %.0f bytes per second", got)
		}
	})
}

func TestLimitOfOneTransfer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, own := New(), New()
		own.Set(100_000, 100_000)
		var mine []*runner
		for range 4 { // files
			mine = append(mine, run(t, p.Flow(Who{Own: own}), Up, 32<<10))
		}
		other := run(t, p.Flow(Who{}), Up, 32<<10)
		sum := func() (all int64) {
			for _, r := range mine {
				all += r.count()
			}
			return all
		}
		time.Sleep(10 * time.Second)
		if got := float64(sum()) / 10; !isAbout(got, 100_000, 0.1) {
			t.Errorf("a transfer with four files has %.0f bytes per second", got)
		}
		p.Set(megabyte, 0)
		mineBefore, otherBefore := sum(), other.count()
		time.Sleep(10 * time.Second)
		if got := float64(sum()-mineBefore) / 10; !isAbout(got, 100_000, 0.1) {
			t.Errorf("with a limit for everything too, it has %.0f", got)
		}
		if got := float64(other.count()-otherBefore) / 10; !isAbout(got, 900_000, 0.1) {
			t.Errorf("the other one has %.0f of what is left", got)
		}
	})
}

// A machine that stands still for a while does not send all that it has missed at once.
func TestNothingIsSavedForLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(0, megabyte)
		time.Sleep(time.Hour)
		r := run(t, p.Flow(Who{}), Down, 32<<10)
		if got := r.in(time.Second); got > 1.3*megabyte {
			t.Errorf("%.0f bytes in the first second after a pause", got)
		}
	})
}

func TestHurry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(0, 50_000)
		other := run(t, p.Flow(Who{}), Down, 32<<10)
		f, began := p.Flow(Who{IsAwaited: true}), time.Now()
		calm := f.Hurry(10 * time.Second)
		if err := f.Take(t.Context(), Down, 50*megabyte, nil); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took < 9*time.Second || took > 10*time.Second {
			t.Errorf("it waited %v", took)
		}
		before := other.count()
		time.Sleep(3 * time.Second)
		if other.count() == before {
			t.Error("whoever comes after that waits for all of it")
		}
		calm()
		began = time.Now()
		if err := f.Take(t.Context(), Down, 50_000, nil); err != nil || time.Since(began) < time.Second/2 {
			t.Errorf("it does not wait any more: %v, %v", time.Since(began), err)
		}
	})
}

func TestPauses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(0, 10_000)
		waits, ended := 0, 0
		f := p.Flow(Who{})
		for range 10 {
			if err := f.Take(t.Context(), Down, 1000, func() func() { waits++; return func() { ended++ } }); err != nil {
				t.Fatal(err)
			}
		}
		if waits == 0 || waits != ended {
			t.Errorf("%d waits have begun and %d have ended", waits, ended)
		}
		if w := f.Waited(); w < 700*time.Millisecond || w > time.Second {
			t.Errorf("10 kB waited %v with 10 kB/s", w)
		}
	})
}

func TestGiveBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.Set(100_000, 0)
		f, began := p.Flow(Who{}), time.Now()
		for range 1000 { // each asks for ten times what it needs
			if err := f.Take(t.Context(), Up, 10_000, nil); err != nil {
				t.Fatal(err)
			}
			f.GiveBack(Up, 9000)
		}
		if took := time.Since(began); took < 9*time.Second || took > 11*time.Second || p.Passed(Up) != 1_000_000 {
			t.Errorf("1 MB took %v with 100 kB/s, and %d bytes count", took, p.Passed(Up))
		}
	})
}

func TestWithoutFlow(t *testing.T) {
	var f *Flow
	if In(t.Context()) != nil || f.Take(t.Context(), Up, 1<<40, nil) != nil || f.Piece(Down) != math.MaxInt || f.Likely(Down) != math.MaxInt64 || f.Waited() != 0 {
		t.Error("a call without a flow has limits")
	}
	f.GiveBack(Up, 1)
	f.Hurry(time.Second)()
}
