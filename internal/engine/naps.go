package engine

import (
	"context"
	"io"
	"time"
)

const (
	napEvery = 5 * time.Second
	// longNap is a sleep after which most connections are dead. A Mac with a closed lid wakes up by itself now and then, for a few seconds.
	longNap = 30 * time.Second
)

// naps is a loginManager for a system that says only afterwards for how long it has slept. Nobody can prevent anything then, and nothing has to be: such a
// system also goes to sleep while programs wait. But whoever has waited since before the sleep waits for a connection that is dead, so both words come
// together, right after it.
type naps struct {
	sleeps chan bool
	stop   context.CancelFunc
}

// noticeNaps looks how long the computer was asleep since its start.
func noticeNaps(ctx context.Context, asleep func() (time.Duration, error)) (*naps, error) {
	last, err := asleep()
	if err != nil {
		return nil, err
	}
	n := &naps{sleeps: make(chan bool)}
	ctx, n.stop = context.WithCancel(ctx)
	go func() {
		defer close(n.sleeps)
		look := time.NewTicker(napEvery)
		defer look.Stop()
		for {
			select {
			case <-look.C:
			case <-ctx.Done():
				return
			}
			now, err := asleep()
			if err != nil {
				continue
			}
			slept := now - last
			last = now
			if slept < longNap {
				continue
			}
			for _, isAsleep := range []bool{true, false} {
				select {
				case n.sleeps <- isAsleep:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return n, nil
}

// Delay implements loginManager. Nobody waits for it.
func (n *naps) Delay() (io.Closer, error) { return io.NopCloser(nil), nil }

// Sleeps implements loginManager.
func (n *naps) Sleeps() <-chan bool { return n.sleeps }

// Close implements loginManager.
func (n *naps) Close() error { n.stop(); return nil }
