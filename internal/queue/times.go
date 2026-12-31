package queue

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for a program that gives a file another time which the server has already.

// SetsTimes implements volume.Steps.
func (v *VolumeSteps) SetsTimes(ctx context.Context, at wire.Location) error {
	return v.service.Ask(ctx, at, func(ctx context.Context) error { return v.service.files.SetsTimes(ctx, at) })
}

// SetTime implements volume.Steps. Whether the program still waits or not, the tables know of the new time as soon as the server has said that it has it.
// Otherwise the file would look as if somebody else had changed it.
func (v *VolumeSteps) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (changes.News, error) {
	isAgain := false
	return v.service.setsTime(ctx, at, seen, file, to, func(ctx context.Context) (before, now wire.Entry, err error) {
		before, now, err = v.service.files.SetTime(ctx, at, seen, to)
		// Only a request of before, whose connection was lost, can have set it already. Otherwise somebody else has saved the file in that very second.
		if err == nil && !isAgain && !isSeenAt(seen, before) && before.MTime != nil && now.MTime != nil && before.MTime.Equal(*now.MTime) {
			err = wire.Errorf(wire.CodeChanged, "somebody else has changed %q", shown(at))
		}
		isAgain = true
		return before, now, err
	})
}

// isSeenAt reports whether a file can have the time that was seen, maybe in a list with less exact times.
func isSeenAt(seen, now wire.Entry) bool {
	if seen.MTime == nil || now.MTime == nil {
		return seen.Listed == nil || now.MTime == nil || changes.IsListedAs(*seen.Listed, *now.MTime)
	}
	return isSameTime(*seen.MTime, *now.MTime)
}

// errNotYet means that the server shows the old time.
var errNotYet = errors.New("the file does not have the new time")

// HasTime implements volume.Steps.
func (v *VolumeSteps) HasTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (changes.News, error) {
	news, err := v.service.setsTime(ctx, at, seen, file, to, func(ctx context.Context) (before, now wire.Entry, err error) {
		now, err = v.service.files.Look(ctx, at)
		isIt := now.Kind == wire.File && now.Size != nil && seen.Size != nil && *now.Size == *seen.Size
		isIt = isIt && now.MTime != nil && changes.IsKeptAs(to, *now.MTime)
		// If the old time is nearly the new one, the server can still be about to set that, and then nobody would expect it any more.
		isIt = isIt && (changes.IsExactly(to, *now.MTime) || !isSeenAt(seen, now))
		if err == nil && !isIt {
			err = errNotYet
		}
		return now, now, err
	})
	if errors.Is(err, errNotYet) {
		err = nil
	}
	return news, err
}

func (s *Service) setsTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time, do func(ctx context.Context) (before, now wire.Entry, err error)) (changes.News, error) {
	names, err := s.namesAt(ctx, at)
	if err != nil {
		return changes.News{}, err
	}
	others := s.seenAt(string(wire.File), at)
	places := append([]wire.Location{at}, slices.DeleteFunc(others, func(place wire.Location) bool { return place == at })...)
	isFree := func(ctx context.Context) error {
		return s.db.Read(ctx, func(tx *sql.Tx) error { return s.isTimeFree(tx, at, places) })
	}
	if err := isFree(ctx); err != nil {
		return changes.News{}, err
	}
	told := make(chan changes.News, 1) // the call can go on without this one
	err = s.Ask(ctx, at, func(ctx context.Context) error {
		if err := isFree(ctx); err != nil { // the server can have been away for a while, and by now a transfer puts another file there
			return err
		}
		before, now, err := do(ctx)
		if err != nil {
			return err
		}
		news := changes.News{When: time.Now()}
		isNew := now.MTime != nil && news.When.Sub(*now.MTime) <= 3*time.Second // as isYoung in internal/volume
		err = s.db.WriteTogether(func(tx *sql.Tx) error {
			news.Timed, news.Changes = nil, nil
			for _, place := range places {
				t := changes.Timed{At: place, Was: []wire.Entry{seen, before}, Now: now, Shown: to, IsNew: isNew}
				if place == at {
					t.File = file
				}
				touched, err := changes.HasTime(tx, &t, names.IgnoreCase || names.CaseUnknown)
				if err != nil {
					return err
				}
				news.Timed, news.Changes = append(news.Timed, t), append(news.Changes, touched...)
				if t.IsDone { // so they know it at the other places too
					break
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		s.report(news)
		told <- news
		return nil
	})
	if err != nil {
		return changes.News{}, err
	}
	return <-told, nil
}

// isTimeFree returns in_use if a transfer or a step puts something at a place, or takes it away. So does the sending of what a program has saved there,
// also through another connection: it knows the old version by its time.
func (s *Service) isTimeFree(tx *sql.Tx, at wire.Location, places []wire.Location) error {
	if err := s.mayWrite(tx, at); err != nil {
		return err
	}
	for _, place := range places {
		c, isThere, err := changes.At(tx, place)
		if err != nil || !isThere {
			if err != nil {
				return err
			}
			continue
		}
		if sending, err := atWork(tx, []changes.Change{c}); err != nil {
			return err
		} else if len(sending) > 0 {
			return wire.Errorf(wire.CodeInUse, "%q is just being sent to the server", shown(at))
		}
	}
	return nil
}
