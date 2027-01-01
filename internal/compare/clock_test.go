package compare_test

import (
	"encoding/json"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
)

// saved gives a clock the way through the database that it has after each transaction of a look.
func saved(t *testing.T, c *compare.Clock) *compare.Clock {
	t.Helper()
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	c = new(compare.Clock)
	if err := json.Unmarshal(data, c); err != nil {
		t.Fatal(err)
	}
	return c
}

// "One step is how exactly the rougher side keeps times, from 100 ns to 2 seconds. With fewer than 20 files, a step is never longer than one second."
func TestStepOfAClock(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, step := range []time.Duration{
		100 * time.Nanosecond, time.Microsecond, 10 * time.Microsecond, 100 * time.Microsecond, time.Millisecond,
		10 * time.Millisecond, 100 * time.Millisecond, time.Second, 2 * time.Second,
	} {
		for _, files := range []int{19, 20} {
			for _, rough := range []compare.Side{compare.A, compare.B} {
				exact := compare.A
				if rough == compare.A {
					exact = compare.B
				}
				var c compare.Clock
				for i := range files {
					// The first one hits no longer step, as one of so many real files always does.
					at := noon.Add(step * time.Duration(random.Int64N(1e6)*10+1))
					if i > 0 {
						at = noon.Add(step * time.Duration(random.Int64N(1e9)))
					}
					c.Seen(rough, at)
					c.Seen(exact, at.Add(time.Duration(random.Int64N(int64(step)))))
				}
				want := step
				if files < 20 {
					want = min(step, time.Second)
				}
				times := saved(t, &c).Times(true)
				if times.Step != want || times.Shift != 0 || !times.Kept {
					t.Errorf("%d files with a step of %v in %s: got %+v", files, step, rough, times)
				}
			}
		}
	}
	var none compare.Clock
	if got := none.Times(false); got != (compare.Times{Step: time.Nanosecond}) {
		t.Errorf("without a file: %+v", got)
	}
}

// "At least 20 and more than 90 % differ by the same whole number of quarter hours, but for less than one step", "at least 20 different times",
// "less than 24 hours". The files are from as many days as there are times, as those of people are.
func TestShiftOfAClock(t *testing.T) {
	const quarter = 15 * time.Minute
	for _, test := range []struct {
		name           string
		shift          time.Duration
		shifted, times int           // how many files are shifted, and how many times they have
		others         int           // files that are not shifted
		step, rest     time.Duration // of B, and by how much it is off
		want           time.Duration
	}{
		{"one hour", time.Hour, 20, 20, 0, time.Second, 0, time.Hour},
		{"one hour back", -time.Hour, 20, 20, 0, time.Second, 0, -time.Hour},
		{"a quarter of an hour", quarter, 20, 20, 0, time.Second, 0, quarter},
		{"ten minutes", 10 * time.Minute, 20, 20, 0, time.Second, 0, 0},
		{"23 hours and three quarters", 24*time.Hour - quarter, 20, 20, 0, time.Second, 0, 24*time.Hour - quarter},
		{"24 hours", 24 * time.Hour, 20, 20, 0, time.Second, 0, 0},
		{"24 hours back", -24 * time.Hour, 20, 20, 0, time.Second, 0, 0},
		{"90 % of the files", time.Hour, 90, 90, 10, time.Second, 0, 0},
		{"91 % of the files", time.Hour, 91, 91, 9, time.Second, 0, time.Hour},
		{"19 files", time.Hour, 19, 19, 0, time.Second, 0, 0},
		{"19 different times", time.Hour, 500, 19, 0, time.Second, 0, 0},
		{"20 different times", time.Hour, 500, 20, 0, time.Second, 0, time.Hour},
		{"but for less than one step", time.Hour, 40, 40, 0, 2 * time.Second, time.Second, time.Hour},
		{"but for less than one step, the other way", time.Hour, 40, 40, 0, 2 * time.Second, -time.Second, time.Hour},
		{"but for one step", time.Hour, 40, 40, 0, time.Second, time.Second, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := new(compare.Clock)
			add := func(a, b time.Time) {
				size := int64(7)
				c.Seen(compare.A, a)
				c.Seen(compare.B, b)
				c.Pair(compare.Print{Size: &size, Time: &compare.Moment{Time: a}}, compare.Print{Size: &size, Time: &compare.Moment{Time: b}})
			}
			for i := range test.shifted {
				apart := test.step
				if apart == time.Second {
					apart = 3 * time.Second // or all of them would be even
				}
				b := noon.Add(time.Duration(i%test.times)*(25*time.Hour+apart) + test.shift)
				add(b.Add(-test.shift-test.rest), b)
				if i%7 == 0 {
					c = saved(t, c)
				}
			}
			for i := range test.others {
				add(noon.Add(time.Duration(i)*time.Second), noon.Add(time.Duration(i)*time.Second))
			}
			if got := c.Times(true); got.Shift != test.want || got.Step != test.step {
				t.Errorf("got %+v, want the shift %v and the step %v", got, test.want, test.step)
			}
		})
	}
	t.Run("files that a program writes anew each night at midnight", func(t *testing.T) {
		var c compare.Clock
		for range 30 {
			c.Pair(shows(1, 0), shows(1, 24*time.Hour))
		}
		for range 300 {
			c.Pair(shows(1, 0), shows(1, time.Hour)) // and once an hour later, because of summer time
		}
		if got := c.Times(true); got.Shift != 0 {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("files without a time", func(t *testing.T) {
		var c compare.Clock
		for i := range 40 {
			after := time.Duration(i) * (25*time.Hour + time.Second)
			c.Pair(shows(1, after), shows(1, after+time.Hour))
		}
		for range 5 {
			c.Pair(shows(1, 0), withoutTime(shows(1, 0)))
		}
		if got := c.Times(true); got.Shift != 0 {
			t.Errorf("40 of 45 files are not more than 90 %%, and it got %+v", got)
		}
	})
}

// "The times lie further apart than the shift, and at least 20 of them are different within their quarter of an hour." Otherwise all of these files
// would count as they were at the last run, and nobody would ever copy what is in them now.
func TestFilesThatAProgramWritesAgain(t *testing.T) {
	const minute = time.Minute
	for _, test := range []struct {
		name         string
		files        int
		apart, later time.Duration // from one file to the next one, and from one round to the next one
		want         time.Duration
	}{
		{"one for each minute, all of them anew each hour", 60, minute, 60 * minute, 0},
		{"one for each half of a minute, all of them anew each hour", 120, minute / 2, 60 * minute, 0},
		{"the round after the next one", 60, minute, 120 * minute, 0},
		{"the round before", 60, minute, -60 * minute, 0},
		{"one for each hour of ten days, all of them anew every six hours", 240, 60 * minute, 360 * minute, 0},
		{"as far apart as the shift", 91, 40 * time.Second, 60 * minute, 0},
		{"further apart than the shift, and no such program does that", 92, 40 * time.Second, 60 * minute, 60 * minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := new(compare.Clock)
			for i := range test.files {
				then := shows(4096, time.Second+time.Duration(i)*test.apart)
				now := shows(4096, time.Second+time.Duration(i)*test.apart+test.later)
				c.Seen(compare.A, then.Time.Time)
				c.Seen(compare.B, now.Time.Time)
				c.Pair(then, now)
			}
			if got := saved(t, c).Times(true).Shift; got != test.want {
				t.Errorf("the clock counts as shifted by %v, want %v", got, test.want)
			}
		})
	}
}

// "As JSON it is small, however many files it has seen."
func TestClockIsSmall(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	var c compare.Clock
	for range 200_000 {
		a := noon.Add(time.Duration(random.Int64N(1e18)))
		b := a.Add(time.Duration(random.Int64N(2*96)-96)*15*time.Minute + time.Duration(random.Int64N(4e9)-2e9))
		c.Seen(compare.A, a)
		c.Seen(compare.B, b)
		c.Pair(compare.Print{Time: &compare.Moment{Time: a}}, compare.Print{Time: &compare.Moment{Time: b}})
	}
	data, err := json.Marshal(&c)
	if err != nil || len(data) > 150_000 {
		t.Errorf("%d bytes, %v", len(data), err)
	}
	for _, text := range []string{`{"g":[{"s":10},{}]}`, `{"g":[{"s":-1},{}]}`, `{"s":{"1":null}}`, `{"s":{"1":{"t":{"5":10}}}}`, `[]`} {
		if err := json.Unmarshal([]byte(text), new(compare.Clock)); err == nil {
			t.Errorf("%s is a clock", text)
		}
	}
}
