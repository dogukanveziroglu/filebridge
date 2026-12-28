package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// fakeLogin notes in which order things happen.
type fakeLogin struct {
	mu     sync.Mutex
	events []string
	sleeps chan bool
	refuse error
}

func (l *fakeLogin) note(what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, what)
}

func (l *fakeLogin) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	events := l.events
	l.events = nil
	return events
}

func (l *fakeLogin) now() chan bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sleeps
}

func (l *fakeLogin) send(isAsleep bool) { l.now() <- isAsleep }

// breakOff closes the connection. The next one has a channel of its own.
func (l *fakeLogin) breakOff() {
	l.mu.Lock()
	defer l.mu.Unlock()
	close(l.sleeps)
	l.sleeps = make(chan bool)
}

func (l *fakeLogin) Sleeps() <-chan bool { return l.now() }
func (l *fakeLogin) Close() error        { l.note("gone"); return nil }
func (l *fakeLogin) Delay() (io.Closer, error) {
	if l.refuse != nil {
		return nil, l.refuse
	}
	l.note("delay")
	return closing(func() { l.note("free") }), nil
}

type closing func()

func (c closing) Close() error { c(); return nil }

func TestSleeper(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		login := &fakeLogin{sleeps: make(chan bool)}
		var isNeeded, fails atomic.Bool
		var connected atomic.Int32
		s := &sleeper{log: slog.New(slog.DiscardHandler), news: make(chan struct{}, 1),
			connect: func(context.Context) (loginManager, error) {
				connected.Add(1)
				if fails.Load() {
					return nil, errors.New("no bus")
				}
				return login, nil
			},
			isNeeded: isNeeded.Load,
		}
		s.sleep = func(isAsleep bool) {
			if isAsleep {
				time.Sleep(time.Second) // until nobody waits any more
				login.note("asleep")
			} else {
				login.note("awake")
			}
		}
		want := func(what string, events ...string) {
			t.Helper()
			synctest.Wait()
			if got := login.take(); !slices.Equal(got, events) {
				t.Errorf("%s: got %q, want %q", what, got, events)
			}
		}
		s.start()
		time.Sleep(time.Hour)
		if want("without a volume"); connected.Load() != 0 {
			t.Error("the engine asks for a delay that nobody needs")
		}
		isNeeded.Store(true)
		s.look()
		want("with the first volume", "delay")
		s.look()
		want("with the second one")
		// The system sleeps as soon as the delay is free, so everybody has to have an answer before.
		login.send(true)
		time.Sleep(2 * time.Second)
		want("before the sleep", "asleep", "free")
		time.Sleep(30 * time.Second)
		login.send(false)
		want("after the sleep", "awake", "delay")
		login.send(false)
		want("once more")
		login.send(true)
		time.Sleep(2 * time.Minute)
		want("the computer has not slept after all", "asleep", "free", "awake", "delay")
		isNeeded.Store(false)
		s.look()
		want("without a volume again", "free", "gone")

		// The bus was started again: with the volumes that are still there, the engine looks for it.
		isNeeded.Store(true)
		s.look()
		want("the next volume", "delay")
		login.breakOff()
		want("the bus has gone", "free", "gone", "delay")
		fails.Store(true)
		login.breakOff()
		time.Sleep(10 * time.Second)
		want("and does not come back", "free", "gone")
		fails.Store(false)
		time.Sleep(time.Minute)
		want("later it does", "delay")
		login.send(true)
		synctest.Wait()
		s.close()
		if got := login.take(); slices.Contains(got, "delay") || !slices.Contains(got, "gone") {
			t.Errorf("the end of the engine while the computer goes to sleep: %q", got)
		}
	})
}
