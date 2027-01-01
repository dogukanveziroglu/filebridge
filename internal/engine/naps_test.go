package engine

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestNapsClosesItsChannel(t *testing.T) {
	for _, cancelParent := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			n, err := noticeNaps(ctx, func() (time.Duration, error) { return 0, nil })
			if err != nil {
				t.Fatal(err)
			}
			if cancelParent {
				cancel()
			} else if err := n.Close(); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			select {
			case _, ok := <-n.Sleeps():
				if ok {
					t.Error("unexpected sleep after shutdown")
				}
			default:
				t.Errorf("sleep channel still open (parent cancelled: %t)", cancelParent)
			}
		})
	}
}

// After a long sleep, everybody who has waited since gets an answer, and then all goes on with new connections. A short one is nothing.
func TestNaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var slept atomic.Int64
		slept.Store(int64(time.Hour)) // before the engine was started
		var mu sync.Mutex
		var said []bool
		take := func() []bool {
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			now := said
			said = nil
			return now
		}
		s := &sleeper{log: slog.New(slog.DiscardHandler), news: make(chan struct{}, 1), isNeeded: func() bool { return true },
			connect: func(ctx context.Context) (loginManager, error) {
				return noticeNaps(ctx, func() (time.Duration, error) { return time.Duration(slept.Load()), nil })
			},
			sleep: func(isAsleep bool) { mu.Lock(); defer mu.Unlock(); said = append(said, isAsleep) },
		}
		s.start()
		time.Sleep(time.Minute + time.Second) // so that each sleep is between two looks
		for range 10 {
			slept.Add(int64(20 * time.Second))
			time.Sleep(napEvery)
		}
		if got := take(); len(got) != 0 {
			t.Errorf("after short ones: %v", got)
		}
		for range 2 {
			slept.Add(int64(8 * time.Hour))
			time.Sleep(napEvery)
			if got := take(); !slices.Equal(got, []bool{true, false}) {
				t.Errorf("after a night: %v", got)
			}
		}
		s.close()
	})
}
