package compare

import (
	"cmp"
	"encoding/json"
	"fmt"
	"time"
)

// Times is what the look has found out about the times of both sides.
type Times struct {
	Kept  bool          // both sides show the time that a copy has brought along
	Step  time.Duration // of the side that keeps them less exactly
	Shift time.Duration // the clock of B is ahead by this; whole quarters of an hour
}

// areEqual reports whether a time of A and one of B are less than one step apart, and one of them is a whole number of steps. Rounding down and
// rounding up both do that, and an edit within a step of the more exact side does not, unless it hits a whole one.
func (t Times) areEqual(a, b Moment) bool {
	at, apart := t.unshifted(a, b)
	return apart == 0 || apart.Abs() < t.Step && (isWhole(a.Time, t.Step) || isWhole(at, t.Step))
}

// order is -1 if the time of a file in A is earlier than that of the one in B, 1 if it is later, and 0 if they are equal or nobody knows.
func (t Times) order(a, b *Moment) int {
	if !t.Kept || a == nil || b == nil || t.areEqual(*a, *b) {
		return 0
	}
	_, apart := t.unshifted(*a, *b)
	return -cmp.Compare(apart, 0)
}

// unshifted returns the time in B as it would be without the shift, and by how much it is later than the one in A.
func (t Times) unshifted(a, b Moment) (time.Time, time.Duration) {
	at := b.Add(-t.Shift)
	return at, at.Sub(a.Time)
}

// isWhole reports whether a time is a whole number of steps.
func isWhole(t time.Time, step time.Duration) bool {
	if step < time.Second {
		return step > 0 && time.Duration(t.Nanosecond())%step == 0
	}
	return t.Nanosecond() == 0 && t.Unix()%int64(step/time.Second) == 0
}

// steps are the ways in which disks and servers keep times, from the roughest to the most exact one. The first one is that of FAT.
var steps = [...]time.Duration{
	2 * time.Second, time.Second,
	100 * time.Millisecond, 10 * time.Millisecond, time.Millisecond,
	100 * time.Microsecond, 10 * time.Microsecond, time.Microsecond,
	100 * time.Nanosecond, time.Nanosecond,
}

const (
	// enough is how many files prove something about a clock.
	enough = 20
	// quarter is by what clocks are shifted: every time zone is a whole number of these away from the next one.
	quarter = 15 * time.Minute
	// mostShifted is the first shift that is too long. By a whole day, files differ that a program writes anew each night.
	mostShifted = 24 * time.Hour
)

// Clock collects the times of a look. There are three for the roots, and three for each disk below them: one for B against A, and one for each
// side against its memory. As JSON it is small, however many files it has seen; that is runs.clocks.
type Clock struct {
	sides  [2]grid
	pairs  int64
	shifts map[time.Duration]*shifted // by the shift
}

// grid is what the times of one side have in common.
type grid struct {
	Files int64 `json:"n,omitempty"`
	// Step is the place in steps of the longest one of which all times are whole multiples.
	Step int `json:"s,omitempty"`
}

// shifted are the pairs that differ by one shift, but for a rest.
type shifted struct {
	// Files counts them by the shortest one of steps that is longer than the rest. Only at the end does somebody know which step counts.
	Files [len(steps)]int64 `json:"n"`
	// Times are up to enough different times of these files, each with the shortest such step. They are in nanoseconds since the last whole
	// quarter, so files that a program writes in every quarter, or in every hour, have only one.
	Times map[int64]int `json:"t"`
	// First and Last are the earliest and the latest time of these files at A, in seconds since 1970.
	First int64 `json:"f,omitempty"`
	Last  int64 `json:"l,omitempty"`
}

type clockJSON struct {
	Sides  [2]grid                    `json:"g"`
	Pairs  int64                      `json:"n,omitempty"`
	Shifts map[time.Duration]*shifted `json:"s,omitempty"`
}

// MarshalJSON implements json.Marshaler.
func (c *Clock) MarshalJSON() ([]byte, error) {
	return json.Marshal(clockJSON{c.sides, c.pairs, c.shifts})
}

// UnmarshalJSON implements json.Unmarshaler.
func (c *Clock) UnmarshalJSON(b []byte) error {
	var saved clockJSON
	if err := json.Unmarshal(b, &saved); err != nil {
		return err
	}
	for _, g := range saved.Sides {
		if g.Step < 0 || g.Step >= len(steps) {
			return fmt.Errorf("there is no step %d", g.Step)
		}
	}
	for shift, s := range saved.Shifts {
		if s == nil {
			return fmt.Errorf("nothing is known about the shift %v", shift)
		}
		if s.Times == nil {
			s.Times = map[int64]int{}
		}
		for _, step := range s.Times {
			if step < 0 || step >= len(steps) {
				return fmt.Errorf("there is no step %d", step)
			}
		}
	}
	c.sides, c.pairs, c.shifts = saved.Sides, saved.Pairs, saved.Shifts
	return nil
}

// Seen notes the time of a file. For a side against its memory, A stands for the memory.
func (c *Clock) Seen(side Side, t time.Time) {
	g := &c.sides[0]
	if side == B {
		g = &c.sides[1]
	}
	for !isWhole(t, steps[g.Step]) {
		g.Step++ // the last one is a nanosecond, and every time is a whole number of these
	}
	g.Files++
}

// step is how exactly the side keeps times. A few files can all have even seconds by chance.
func (g grid) step() time.Duration {
	switch {
	case g.Files == 0:
		return steps[len(steps)-1]
	case g.Files < enough:
		return min(steps[g.Step], time.Second)
	}
	return steps[g.Step]
}

// Pair notes the two files of one path. They have the same size.
func (c *Clock) Pair(a, b Print) {
	c.pairs++
	if a.Time == nil || b.Time == nil {
		return
	}
	apart := b.Time.Sub(a.Time.Time)
	shift := apart.Round(quarter)
	rest := (apart - shift).Abs()
	if shift == 0 || shift.Abs() >= mostShifted || rest >= steps[0] {
		return
	}
	step := len(steps) - 1
	for rest >= steps[step] {
		step--
	}
	if c.shifts == nil {
		c.shifts = map[time.Duration]*shifted{}
	}
	at := a.Time.Unix()
	s := c.shifts[shift]
	if s == nil {
		s = &shifted{Times: map[int64]int{}, First: at, Last: at}
		c.shifts[shift] = s
	}
	s.Files[step]++
	s.First, s.Last = min(s.First, at), max(s.Last, at)
	s.note(int64(a.Time.Sub(a.Time.Truncate(quarter))), step)
}

// note keeps those times that count for the most steps, because steps go from the longest to the shortest one.
func (s *shifted) note(at int64, step int) {
	if old, found := s.Times[at]; found {
		s.Times[at] = max(old, step)
		return
	}
	if len(s.Times) >= enough {
		least, found := at, false
		for other, itsStep := range s.Times {
			if itsStep < step && (!found || itsStep < s.Times[least] || itsStep == s.Times[least] && other < least) {
				least, found = other, true
			}
		}
		if !found {
			return
		}
		delete(s.Times, least)
	}
	s.Times[at] = step
}

// isClock reports whether so many files differ by the shift that it can only be the clock. pairs is how many files there are in all.
//
// A program that writes the same files again and again does that, too: one for each minute, and an hour later all of them anew. Each of them has
// another content then. But all of its times are from one round, and so they are never further apart than the shift, which is a whole number of
// rounds. The times of a folder in which people work are.
func (s *shifted) isClock(shift time.Duration, pairs int64, step time.Duration) bool {
	if s.Last-s.First <= int64(shift.Abs()/time.Second) {
		return false
	}
	files, times := int64(0), 0
	for i, n := range s.Files {
		if steps[i] <= step {
			files += n
		}
	}
	for _, i := range s.Times {
		if steps[i] <= step {
			times++
		}
	}
	return files*10 > pairs*9 && times >= enough // and so many different times need as many files
}

// Times returns what all of them say together. kept is what the two sides say about themselves.
func (c *Clock) Times(kept bool) Times {
	t := Times{Kept: kept, Step: max(c.sides[0].step(), c.sides[1].step())}
	for shift, s := range c.shifts {
		if s.isClock(shift, c.pairs, t.Step) {
			t.Shift = shift // no second one can have more than 90 % of the files
		}
	}
	return t
}
