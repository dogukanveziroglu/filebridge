package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/speed"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is the pause for everything, see docs/design/engine.md. It is one gate in front of all others, so no transfer has to change for it. What
// passes it is in run.passes and in passesAll.

const (
	// longestPauseForAll is how long a pause with an end can be.
	longestPauseForAll = 7 * 24 * time.Hour
	// setBack is how far the clock can go back during a pause without a change. Systems correct their clock by seconds.
	setBack = 5 * time.Minute
	// lookAtClock is how often somebody looks whether a pause is over: the clock can be set, and a computer that sleeps counts no time.
	lookAtClock = time.Minute
)

// pauseForAll is what the service knows of it. The row in the table pause says the same, and is written first.
type pauseForAll struct {
	saving sync.Mutex // held while the row changes, and before the lock of the service

	// The lock of the service guards the rest. gate is nil if nothing is paused.
	gate         *gate
	since, until time.Time // until is zero if somebody has to end it
	timer        *time.Timer
	readers      []func(wire.Pause)
	told         wire.Pause       // what the readers have heard last
	now          func() time.Time // the clock on the wall; tests have another one
}

// errAfterPause is why a step that goes on during a pause does not read a file. It is looked at again until the pause is over.
var errAfterPause = wire.Errorf(wire.CodePaused, "everything is paused, and this has to read a file: %w", ErrAtWork)

// passesAll reports whether a step goes on while everything is paused: a program or a person waits for it, or it only writes down what has happened.
func (r *run) passesAll() bool { return r.passes || r.kind == visiting || r.kind == taking }

// openPause reads the pause of the last engine. It comes before the first step.
func (s *Service) openPause(ctx context.Context) error {
	var since, until int64
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow("SELECT since, until FROM pause").Scan(&since, &until)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || since == 0 {
		return err
	}
	begin, end := time.UnixMilli(since).UTC(), time.Time{}
	if until != 0 {
		end = time.UnixMilli(until).UTC()
	}
	s.mu.Lock()
	s.all.since, s.all.until = begin, end
	s.holdsAll()
	nowSince, nowUntil := s.all.since, s.all.until
	s.mu.Unlock()
	if !nowSince.Equal(begin) || !nowUntil.Equal(end) { // it has ended without us, or the clock was set back
		s.keepsPause(ctx, nowSince, nowUntil)
	}
	return nil
}

// keepsPause is writePause for a change that comes with the time. It holds whether or not the row can be written: the next engine works it out anew.
func (s *Service) keepsPause(ctx context.Context, since, until time.Time) {
	if err := s.writePause(ctx, since, until); err != nil && s.ctx.Err() == nil {
		s.log.Warn("the end of the pause for everything is not written down", "error", err)
	}
}

// Paused says whether everything is paused.
func (s *Service) Paused() wire.Pause {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused()
}

func (s *Service) paused() wire.Pause {
	if s.all.gate == nil {
		return wire.Pause{}
	}
	is := wire.Pause{Paused: true, Since: new(s.all.since)}
	if !s.all.until.IsZero() {
		is.Until = new(s.all.until)
	}
	return is
}

// WhyAllWaits is the reason of everything that waits for the end of the pause, or nil.
func (s *Service) WhyAllWaits() *wire.ErrorPayload {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.all.gate == nil {
		return nil
	}
	return s.all.gate.reason
}

// PauseAll makes everything wait, or gives a pause another end. When it returns, no step begins any more, and those at work are stopped as by Pause.
func (s *Service) PauseAll(ctx context.Context, n wire.NewPause) (wire.Pause, error) {
	now := s.all.now()
	until := time.Time{}
	switch {
	case n.Seconds != 0 && n.Until != "":
		return wire.Pause{}, wire.Errorf(wire.CodeBadRequest, "a pause has either a length or an end").WithField("until")
	case n.Seconds < 0 || n.Seconds > int64(longestPauseForAll/time.Second):
		return wire.Pause{}, wire.Errorf(wire.CodeBadRequest, "everything can be paused for up to 7 days, or until somebody goes on").WithField("seconds")
	case n.Seconds > 0:
		until = now.Add(time.Duration(n.Seconds) * time.Second)
	case n.Until != "":
		var isTime bool
		if until, isTime = speed.Next(n.Until, now); !isTime {
			return wire.Pause{}, wire.Errorf(wire.CodeBadRequest, "%q is no time of the day; write it like 08:00", n.Until).WithField("until")
		}
	}
	return s.setPause(ctx, now, until)
}

// ResumeAll ends the pause. What was paused by itself stays that.
func (s *Service) ResumeAll(ctx context.Context) (wire.Pause, error) {
	return s.setPause(ctx, time.Time{}, time.Time{})
}

// setPause writes the pause down, and then it holds. If the row cannot be written, everything stays as it is: otherwise something else would hold after
// the next start than the answer has said.
func (s *Service) setPause(ctx context.Context, since, until time.Time) (wire.Pause, error) {
	s.all.saving.Lock() // so that two calls leave the same in the row and in the memory
	defer s.all.saving.Unlock()
	since, until = since.UTC().Truncate(time.Millisecond), until.UTC().Truncate(time.Millisecond)
	if err := s.writePause(context.WithoutCancel(ctx), since, until); err != nil { // whoever has pressed the button and closed the page wants it all the same
		return wire.Pause{}, NoRoom(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all.since, s.all.until = since, until
	return s.holdsAll(), nil
}

func (s *Service) writePause(ctx context.Context, since, until time.Time) error {
	change := sqlf("DELETE FROM pause")
	if !since.IsZero() {
		end := int64(0)
		if !until.IsZero() {
			end = until.UnixMilli()
		}
		change = sqlf("INSERT INTO pause (n, since, until) VALUES (1, ?, ?) ON CONFLICT (n) DO UPDATE SET since = excluded.since, until = excluded.until", since.UnixMilli(), end)
	}
	err := s.db.Write(ctx, func(tx *sql.Tx) error { return exec(tx, change) })
	if err != nil {
		return fmt.Errorf("cannot write the pause down: %w", err)
	}
	return nil
}

// holdsAll closes or opens the gate by what the clock says, and tells everybody about a change. The caller holds the lock, so no step can begin before
// all others were stopped.
func (s *Service) holdsAll() wire.Pause {
	now := s.all.now()
	switch {
	case s.all.since.IsZero():
	case !s.all.until.IsZero() && !now.Before(s.all.until):
		s.all.since, s.all.until = time.Time{}, time.Time{}
	case now.Before(s.all.since.Add(-setBack)):
		// Nobody knows any more how much of it is over. It lasts for its whole length once more, and no year.
		if !s.all.until.IsZero() {
			s.all.until = now.Add(s.all.until.Sub(s.all.since)).UTC()
		}
		s.all.since = now.UTC()
	}
	if s.all.timer != nil {
		s.all.timer.Stop()
		s.all.timer = nil
	}
	switch isPaused := !s.all.since.IsZero(); {
	case isPaused && s.all.gate == nil:
		s.all.gate = &gate{reason: &wire.ErrorPayload{Code: wire.CodePaused, Message: "everything is paused", Retryable: true}, since: time.Now()}
		for r := range s.runs {
			if !r.passesAll() && (r.kind != settling || r.looks) && r.cancel != nil { // as in interrupt
				r.cancel()
			}
			if r.reading != nil {
				r.reading()
			}
		}
	case !isPaused:
		s.all.gate = nil
	}
	if s.all.gate != nil && s.ctx.Err() == nil {
		wait := lookAtClock
		if !s.all.until.IsZero() {
			wait = max(time.Millisecond, min(wait, s.all.until.Sub(now)))
		}
		s.all.timer = time.AfterFunc(wait, s.looksAtClock)
	}
	before, is := s.all.told, s.paused()
	s.all.told = is
	if before.Paused != is.Paused {
		s.changes.ring() // the files that programs have saved say why they wait
		s.turned.ring()
		s.nudge()
	}
	if !isSamePause(before, is) {
		for _, changed := range s.all.readers {
			changed(is)
		}
	}
	return is
}

func isSamePause(a, b wire.Pause) bool {
	isSame := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
	return a.Paused == b.Paused && isSame(a.Since, b.Since) && isSame(a.Until, b.Until)
}

// looksAtClock ends a pause whose time is over. That holds at once, whether or not the row can be written: the next engine reads its end there too.
func (s *Service) looksAtClock() {
	s.inBackground(func() {
		s.all.saving.Lock()
		defer s.all.saving.Unlock()
		s.mu.Lock()
		before := s.all.told
		is := s.holdsAll()
		since, until := s.all.since, s.all.until
		s.mu.Unlock()
		if !isSamePause(before, is) {
			s.keepsPause(s.ctx, since, until)
		}
	})
}

// SubscribePause calls changed after each change of the pause. The calls come with the lock of the service, so changed must not wait for anything.
func (s *Service) SubscribePause(changed func(wire.Pause)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all.readers = append(s.all.readers, changed)
}

// allWaits returns the gate of the pause for a step that waits there, or nil. The caller holds the lock.
func (s *Service) allWaits(r *run) *gate {
	if r.passesAll() {
		return nil
	}
	return s.all.gate
}

// readsFor makes a call that reads a file to prove something. A step that only brings something to its end is not stopped by a pause for everything, but
// it does not read during one: such a file can have gigabytes. What a program waits for may.
func (s *Service) readsFor(ctx context.Context, r *run, call func(ctx context.Context) error) error {
	if r.kind == moving {
		return call(ctx)
	}
	reading, stop := context.WithCancel(ctx)
	defer stop()
	s.mu.Lock()
	isPaused := s.all.gate != nil
	r.reading = stop
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		r.reading = nil
	}()
	err := errInterrupted
	if !isPaused {
		err = call(reading)
	}
	if errors.Is(err, errInterrupted) && ctx.Err() == nil {
		return errAfterPause
	}
	return err
}
