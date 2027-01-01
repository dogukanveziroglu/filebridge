// Package speed keeps the limits for the speed that the user has set, and tells a Pacer which of them hold at the moment.
package speed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	mostTimes = 50
	// longestOff is how long somebody can turn the limits off with an end.
	longestOff = 7 * 24 * time.Hour
	// setBack is how far the clock can go back after somebody has turned the limits off. Systems correct their clock by seconds. If it is
	// more, nobody knows any more when the hour is over, and then it is over.
	setBack = 5 * time.Minute
)

// Service has the limits. A timer looks at the clock once in a minute, and not only when the next change is due: the clock can be set, the
// computer can sleep, and it can come into another time zone.
type Service struct {
	db    *state.DB
	pacer *pace.Pacer
	now   func() time.Time // tests have another clock

	saving sync.Mutex // held while the file changes, and before mu

	mu     sync.Mutex
	limits wire.SpeedLimits
	// since is when somebody has turned the limits off, or zero, and until when that ends, or zero.
	since, until time.Time
	last         wire.Speed // that the readers have got
	readers      []func(wire.Speed)
	timer        *time.Timer
	isClosed     bool
}

// Open reads the limits. From then on they hold, until Close.
func Open(ctx context.Context, db *state.DB, pacer *pace.Pacer) (*Service, error) {
	return open(ctx, db, pacer, localTime)
}

func open(ctx context.Context, db *state.DB, pacer *pace.Pacer, now func() time.Time) (*Service, error) {
	s := &Service{db: db, pacer: pacer, now: now, limits: wire.SpeedLimits{Times: []wire.SpeedTime{}}}
	err := db.Read(ctx, func(tx *sql.Tx) error {
		var text string
		var since, until int64
		err := tx.QueryRow("SELECT limits, off_since, off_until FROM speed").Scan(&text, &since, &until)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			err = json.Unmarshal([]byte(text), &s.limits)
		}
		s.since, s.until = fromMilli(since), fromMilli(until)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("cannot read the limits for the speed: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apply()
	return s, nil
}

func fromMilli(at int64) time.Time {
	if at == 0 {
		return time.Time{}
	}
	return time.UnixMilli(at).UTC()
}

func toMilli(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

// Close stops looking at the clock.
func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.isClosed = true
	if s.timer != nil {
		s.timer.Stop()
	}
}

// Subscribe calls changed after each change of the limits, also after one that comes with the time of the day.
func (s *Service) Subscribe(changed func(wire.Speed)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readers = append(s.readers, changed)
}

// Speed returns the limits.
func (s *Service) Speed() wire.Speed {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apply()
}

// SetSpeed changes the limits, and turns them on if they were off.
func (s *Service) SetSpeed(ctx context.Context, limits wire.SpeedLimits) (wire.Speed, error) {
	limits, err := check(limits)
	if err != nil {
		return wire.Speed{}, err
	}
	return s.save(ctx, &limits, time.Time{}, time.Time{})
}

// SpeedOff turns the limits off, for a time or until SpeedOn.
func (s *Service) SpeedOff(ctx context.Context, off wire.SpeedOff) (wire.Speed, error) {
	if off.Seconds < 0 || off.Seconds > int64(longestOff/time.Second) {
		return wire.Speed{}, wire.Errorf(wire.CodeBadRequest, "the limits can be off for up to 7 days, or until they are turned on again").WithField("seconds")
	}
	now := s.now().UTC().Truncate(time.Millisecond)
	until := time.Time{}
	if off.Seconds > 0 {
		until = now.Add(time.Duration(off.Seconds) * time.Second)
	}
	return s.save(ctx, nil, now, until)
}

// SpeedOn ends SpeedOff.
func (s *Service) SpeedOn(ctx context.Context) (wire.Speed, error) {
	return s.save(ctx, nil, time.Time{}, time.Time{})
}

// save keeps limits, or those that there are if limits is nil. If the file cannot take them, the old ones hold: otherwise others would hold than the
// answer says, until the next start of the engine.
func (s *Service) save(ctx context.Context, limits *wire.SpeedLimits, since, until time.Time) (wire.Speed, error) {
	s.saving.Lock() // so that two calls leave the same in the file and in the memory, and none takes back what the other has set
	defer s.saving.Unlock()
	s.mu.Lock()
	is := s.limits
	s.mu.Unlock()
	if limits != nil {
		is = *limits
	}
	text, err := json.Marshal(is)
	if err != nil {
		return wire.Speed{}, err
	}
	if err := s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO speed (n, limits, off_since, off_until) VALUES (1, ?, ?, ?) ON CONFLICT (n) DO UPDATE SET limits = excluded.limits, off_since = excluded.off_since, off_until = excluded.off_until",
			string(text), toMilli(since), toMilli(until))
		return err
	}); err != nil {
		return wire.Speed{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits, s.since, s.until = is, since, until
	return s.apply(), nil
}

// apply makes the limits of this moment hold, and returns them. The caller holds the lock.
func (s *Service) apply() wire.Speed {
	now := s.now()
	is := wire.Speed{SpeedLimits: s.limits, Off: s.isOff(now)}
	is.Times = slices.Clone(is.Times)
	depends := len(s.limits.Times) > 0
	if is.Off {
		if !s.until.IsZero() {
			is.Until, is.Changes, depends = new(s.until), new(s.until), true
		}
	} else {
		is.Now = At(s.limits, now)
		is.Changes = next(s.limits, now)
	}
	s.pacer.Set(is.Now.Up, is.Now.Down)
	if s.timer != nil {
		s.timer.Stop()
	}
	if depends && !s.isClosed {
		s.timer = time.AfterFunc(untilNextMinute(now), func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if !s.isClosed {
				s.apply()
			}
		})
	}
	if !isSame(is, s.last) {
		s.last = is
		for _, changed := range s.readers {
			changed(is)
		}
	}
	return is
}

func isSame(a, b wire.Speed) bool {
	one, _ := json.Marshal(a)
	other, _ := json.Marshal(b)
	return string(one) == string(other)
}

func (s *Service) isOff(now time.Time) bool {
	return !s.since.IsZero() && (s.until.IsZero() || now.Before(s.until) && now.After(s.since.Add(-setBack)))
}

func untilNextMinute(now time.Time) time.Duration {
	return now.Truncate(time.Minute).Add(time.Minute).Sub(now)
}

var days = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"} // as time.Weekday counts them

// At returns the limits for a moment. Only what the clock on the wall shows counts. So an hour that a day has twice in autumn has its limits
// twice, and a time that begins in the hour that is missing in spring begins right after it.
func At(limits wire.SpeedLimits, now time.Time) wire.SpeedNow {
	minute, today := now.Hour()*60+now.Minute(), days[now.Weekday()]
	yesterday := days[(now.Weekday()+6)%7]
	for _, t := range limits.Times {
		from, _ := minuteOf(t.From)
		to, _ := minuteOf(t.To)
		isOn := func(day string) bool { return len(t.Days) == 0 || slices.Contains(t.Days, day) }
		if from < to && isOn(today) && from <= minute && minute < to ||
			from >= to && (isOn(today) && from <= minute || isOn(yesterday) && minute < to) {
			return wire.SpeedNow{Up: t.Up, Down: t.Down}
		}
	}
	return wire.SpeedNow{Up: limits.Up, Down: limits.Down}
}

// next returns when other limits hold for the first time, or nil. It asks for each minute of the next eight days: that is quick, and right for
// each time zone.
func next(limits wire.SpeedLimits, now time.Time) *time.Time {
	if len(limits.Times) == 0 {
		return nil
	}
	is := At(limits, now)
	for at, last := now.Truncate(time.Minute), now.Add(8*24*time.Hour); at.Before(last); {
		if at = at.Add(time.Minute); At(limits, at) != is {
			return new(at.UTC())
		}
	}
	return nil
}

// Next returns when the clock on the wall shows a time such as "08:00" the next time after now, in the zone of now.
func Next(text string, now time.Time) (time.Time, bool) {
	minute, isTime := minuteOf(text)
	if !isTime || minute == 24*60 {
		return time.Time{}, false
	}
	// In autumn time.Date could choose either of two occurrences. Look up to the next change of the clock first,
	// then from the first minute of the new time on, including that minute.
	wait := minute - (now.Hour()*60 + now.Minute())
	if wait <= 0 {
		wait += 24 * 60
	}
	for {
		at := now.Truncate(time.Minute).Add(time.Duration(wait) * time.Minute)
		_, change := now.ZoneBounds()
		if change.IsZero() || at.Before(change) {
			return at, true
		}
		_, before := now.Zone()
		_, after := change.Zone()
		if at.Before(change.Add(time.Duration(after-before) * time.Second)) {
			return at, true // the missing hour in spring, so 02:30 means 03:30
		}
		now = change
		wait = (minute - now.Hour()*60 - now.Minute() + 24*60) % (24 * 60)
	}
}

// LocalTime is the time in the zone that this computer has at the moment.
func LocalTime() time.Time { return localTime() }

// minuteOf reads "08:00".
func minuteOf(text string) (int, bool) {
	if text == "24:00" {
		return 24 * 60, true
	}
	if len(text) != len("15:04") || text[2] != ':' {
		return 0, false
	}
	for _, i := range []int{0, 1, 3, 4} {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	hour, minute := int(text[0]-'0')*10+int(text[1]-'0'), int(text[3]-'0')*10+int(text[4]-'0')
	return hour*60 + minute, hour < 24 && minute < 60
}

// CheckLimit returns an error with a field for a limit that nobody can have.
func CheckLimit(limit, least int64, field string) error {
	switch {
	case limit < 0 || limit > math.MaxInt64/2:
		return wire.Errorf(wire.CodeBadRequest, "a limit is a number of bytes in a second, and 0 is none").WithField(field)
	case limit > 0 && limit < least:
		return wire.Errorf(wire.CodeBadRequest, "the lowest limit is %d kB/s here; with less, servers and programs would take a transfer for one that hangs", least/1000).WithField(field)
	}
	return nil
}

// check returns the limits in the form in which they are kept.
func check(limits wire.SpeedLimits) (wire.SpeedLimits, error) {
	if len(limits.Times) > mostTimes {
		return limits, wire.Errorf(wire.CodeBadRequest, "there can be at most %d times with limits of their own", mostTimes).WithField("times")
	}
	if err := errors.Join(CheckLimit(limits.Up, wire.LeastUp, "up"), CheckLimit(limits.Down, wire.LeastDown, "down")); err != nil {
		return limits, firstOf(err)
	}
	limits.Times = append([]wire.SpeedTime{}, limits.Times...)
	for i := range limits.Times {
		t := &limits.Times[i]
		field := func(name string) string { return fmt.Sprintf("times.%d.%s", i, name) }
		if _, ok := minuteOf(t.From); !ok || t.From == "24:00" {
			return limits, wire.Errorf(wire.CodeBadRequest, "%q is no time of the day; write it like 08:00", t.From).WithField(field("from"))
		}
		if _, ok := minuteOf(t.To); !ok {
			return limits, wire.Errorf(wire.CodeBadRequest, "%q is no time of the day; write it like 23:00", t.To).WithField(field("to"))
		}
		for _, day := range t.Days {
			if !slices.Contains(days, day) {
				return limits, wire.Errorf(wire.CodeBadRequest, "%q is no day; they are mon, tue, wed, thu, fri, sat and sun", day).WithField(field("days"))
			}
		}
		if err := errors.Join(CheckLimit(t.Up, wire.LeastUp, field("up")), CheckLimit(t.Down, wire.LeastDown, field("down"))); err != nil {
			return limits, firstOf(err)
		}
		inOrder := []string{}
		for n := range days {
			if day := days[(n+1)%7]; slices.Contains(t.Days, day) { // a week begins with Monday
				inOrder = append(inOrder, day)
			}
		}
		t.Days = inOrder
	}
	return limits, nil
}

func firstOf(err error) error {
	var first *wire.Error
	if errors.As(err, &first) {
		return first
	}
	return err
}
