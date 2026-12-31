package engine

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Before the computer goes to sleep, the system stops all programs, and gives up if one of them waits for an engine that is stopped
// already. So the engine asks the system to tell it before, and then lets nobody wait. See docs/design/volumes.md, section 6.

const (
	// awakeAfter is how long after the announcement the computer is certainly not going to sleep any more. The clock of the timers
	// stands still during sleep.
	awakeAfter = time.Minute
	// loginAgain is the time until the engine looks again for a system that does not tell it.
	loginAgain = time.Minute
)

// loginManager tells before the computer goes to sleep, and waits a few seconds for those that have asked for a delay.
type loginManager interface {
	// Delay asks for that. The computer sleeps as soon as the result is closed.
	Delay() (io.Closer, error)
	// Sleeps says true before the sleep, and false after it, or if there was none after all. It is closed with the connection.
	Sleeps() <-chan bool
	io.Closer
}

// sleeper has a delay as long as a volume is mounted, because without one nobody can wait.
type sleeper struct {
	log      *slog.Logger
	connect  func(ctx context.Context) (loginManager, error)
	isNeeded func() bool
	sleep    func(isAsleep bool) // true: nobody waits any more when it returns
	news     chan struct{}       // the answer of isNeeded can be another one; has room for one
	stop     context.CancelFunc
	ended    sync.WaitGroup
}

func (c *realCore) newSleeper(logger *slog.Logger) *sleeper {
	s := &sleeper{log: logger, connect: connectLogin, news: make(chan struct{}, 1), sleep: c.sleep}
	s.isNeeded = func() bool {
		all, _ := c.volumes.List(context.Background())
		return slices.ContainsFunc(all, func(v wire.Volume) bool { return v.State != wire.VolumeOff })
	}
	c.volumes.Subscribe(func(wire.Volume) { s.look() }, func(string) { s.look() })
	s.start()
	return s
}

// sleep stops everything that waits for a server, or lets it go on. After the sleep, most connections are dead without saying so.
func (c *realCore) sleep(isAsleep bool) {
	if isAsleep {
		c.volumes.Sleep(true)
		return
	}
	if c.files.own.store.State() == store.Ready {
		all, _ := c.files.own.store.Connections()
		for _, one := range all {
			c.runtime.Invalidate(one.ID)
		}
	}
	c.volumes.Sleep(false)
	c.queue.Awake()
	c.walks.Awake()
}

func (s *sleeper) look() {
	select {
	case s.news <- struct{}{}:
	default:
	}
}

func (s *sleeper) start() {
	var ctx context.Context
	ctx, s.stop = context.WithCancel(context.Background())
	s.ended.Go(func() {
		for ctx.Err() == nil {
			if !s.isNeeded() {
				select {
				case <-s.news:
				case <-ctx.Done():
				}
				continue
			}
			if err := s.watch(ctx); err != nil && ctx.Err() == nil {
				// In a container there is nobody who could tell. Then the computer may stay awake.
				s.log.Debug("nobody tells the engine before the computer goes to sleep", "error", err)
				pause(ctx, loginAgain)
			}
		}
	})
}

func (s *sleeper) close() {
	s.stop()
	s.ended.Wait()
}

// watch returns nil once nothing is mounted any more.
func (s *sleeper) watch(ctx context.Context) error {
	login, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer login.Close()
	for {
		delay, err := login.Delay()
		if err != nil {
			return err
		}
		announced := s.wait(ctx, login)
		if announced {
			s.sleep(true)
		}
		if err := delay.Close(); err != nil {
			s.log.Warn("the engine may hold up the sleep of the computer", "error", err)
		}
		if !announced {
			return ctx.Err()
		}
		after := time.NewTimer(awakeAfter)
		for isAsleep := true; isAsleep; {
			select {
			case isAsleep = <-login.Sleeps(): // false also if the connection is gone
			case <-after.C:
				isAsleep = false
			case <-ctx.Done(): // the volumes go, and then everybody has an answer anyway
				after.Stop()
				return ctx.Err()
			}
		}
		after.Stop()
		s.sleep(false)
	}
}

// wait returns true when the computer is about to sleep, and false when there is no reason to wait for that any more.
func (s *sleeper) wait(ctx context.Context, login loginManager) bool {
	for {
		select {
		case isAsleep, ok := <-login.Sleeps():
			if isAsleep || !ok {
				return isAsleep
			}
		case <-s.news:
			if !s.isNeeded() {
				return false
			}
		case <-ctx.Done():
			return false
		}
	}
}

func pause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}
