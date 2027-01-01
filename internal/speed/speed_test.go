package speed

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"modernc.org/sqlite"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const mega = 1_000_000

var berlin = func() *time.Location {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		panic(err)
	}
	return zone
}()

// daily is "from 08:00 to 23:00, 2 MB/s up; else none".
var daily = wire.SpeedLimits{Times: []wire.SpeedTime{{From: "08:00", To: "23:00", Up: 2 * mega}}}

func TestTimes(t *testing.T) {
	night := wire.SpeedLimits{Up: 5 * mega, Times: []wire.SpeedTime{
		{Days: []string{"fri"}, From: "22:00", To: "06:30", Up: 1 * mega},
		{Days: []string{"sat", "sun"}, From: "00:00", To: "24:00", Up: 2 * mega},
		{From: "12:00", To: "12:00", Up: 3 * mega}, // a whole day from noon on, so it is every hour of each day
	}}
	early := wire.SpeedLimits{Times: []wire.SpeedTime{{From: "02:30", To: "04:00", Up: mega}}}
	for _, test := range []struct {
		name   string
		limits wire.SpeedLimits
		at     string // in Berlin
		up     int64
	}{
		{"before", daily, "2026-12-31T07:59:59", 0},
		{"at its begin", daily, "2026-12-31T08:00:00", 2 * mega},
		{"in its last second", daily, "2026-12-31T22:59:59", 2 * mega},
		{"at its end", daily, "2026-12-31T23:00:00", 0},
		{"at midnight", daily, "2027-01-01T00:00:00", 0},
		{"Friday in the evening", night, "2027-01-01T22:00:00", mega},
		{"after midnight it is still the time of Friday", night, "2027-01-02T06:29:59", mega},
		{"then that of Saturday", night, "2027-01-02T06:30:00", 2 * mega},
		{"the last minute of Sunday", night, "2027-01-03T23:59:59", 2 * mega},
		{"Monday", night, "2027-01-04T00:00:00", 3 * mega},
		{"the night of Monday is none of Friday", night, "2027-01-04T23:00:00", 3 * mega},
		{"in spring, 02:30 does not come, and it begins at 03:00", early, "2027-03-28T03:00:00", mega},
		{"and not before", early, "2027-03-28T01:59:59", 0},
	} {
		at, err := time.ParseInLocation("2006-01-02T15:04:05", test.at, berlin)
		if err != nil {
			t.Fatal(err)
		}
		if got := At(test.limits, at).Up; got != test.up {
			t.Errorf("%s: %d, want %d", test.name, got, test.up)
		}
	}
}

// changesIn returns when other limits come in the 24 hours after a moment.
func changesIn(limits wire.SpeedLimits, from time.Time) (all []string) {
	for at := from; ; {
		next := next(limits, at)
		if next == nil || next.Sub(from) > 24*time.Hour {
			return all
		}
		at = next.In(berlin)
		all = append(all, at.Format("15:04 MST"))
	}
}

func TestSummerTime(t *testing.T) {
	early := wire.SpeedLimits{Times: []wire.SpeedTime{{From: "02:30", To: "04:00", Up: mega}}}
	for _, test := range []struct {
		name   string
		limits wire.SpeedLimits
		day    time.Time
		want   []string
	}{
		{"spring", daily, time.Date(2027, 3, 28, 0, 0, 0, 0, berlin), []string{"08:00 CEST", "23:00 CEST"}},
		{"autumn", daily, time.Date(2027, 10, 31, 0, 0, 0, 0, berlin), []string{"08:00 CET", "23:00 CET"}},
		{"spring, in the hour that is missing", early, time.Date(2027, 3, 28, 0, 0, 0, 0, berlin), []string{"03:00 CEST", "04:00 CEST"}},
		// The clock shows 02:30 twice. In between it shows a time before that.
		{"autumn, in the hour that comes twice", early, time.Date(2027, 10, 31, 0, 0, 0, 0, berlin), []string{"02:30 CEST", "02:00 CET", "02:30 CET", "04:00 CET"}},
	} {
		got := changesIn(test.limits, test.day)
		if len(got) != len(test.want) {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
			continue
		}
		for i := range got {
			if got[i] != test.want[i] {
				t.Errorf("%s: %v, want %v", test.name, got, test.want)
				break
			}
		}
	}
}

// inBubble returns a service without a database, whose clock is that of the test with something added to it.
func inBubble(limits wire.SpeedLimits, begin time.Time) (*Service, *time.Duration) {
	moved := begin.Sub(time.Now())
	s := &Service{pacer: pace.New(), limits: limits}
	s.now = func() time.Time { return time.Now().Add(moved).In(berlin) }
	s.Speed()
	return s, &moved
}

func TestClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, moved := inBubble(daily, time.Date(2026, 12, 31, 22, 30, 12, 0, berlin))
		defer s.Close()
		var events []int64
		s.Subscribe(func(is wire.Speed) { events = append(events, is.Now.Up) })
		is := func(want int64, when string) {
			t.Helper()
			synctest.Wait()
			if got := s.pacer.Rate(pace.Up); got != want {
				t.Errorf("%s: %d, want %d", when, got, want)
			}
		}
		is(2*mega, "at 22:30")
		time.Sleep(29*time.Minute + 47*time.Second)
		is(2*mega, "a second before 23:00")
		time.Sleep(time.Second)
		is(0, "at 23:00")
		time.Sleep(9*time.Hour - time.Second)
		is(0, "a second before 08:00")
		time.Sleep(time.Second)
		is(2*mega, "at 08:00 of the next day")
		s.mu.Lock()
		*moved += 16 * time.Hour // somebody has set the clock, or the computer has slept
		s.mu.Unlock()
		time.Sleep(time.Minute)
		is(0, "a minute after the clock went on by 16 hours")
		s.mu.Lock()
		*moved -= 16 * time.Hour
		s.mu.Unlock()
		time.Sleep(time.Minute)
		is(2*mega, "a minute after it went back")
		if len(events) != 4 {
			t.Errorf("the readers have heard of %v", events)
		}
	})
}

func TestOffForAnHour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, moved := inBubble(wire.SpeedLimits{Up: mega}, time.Date(2026, 12, 31, 12, 0, 0, 0, berlin))
		defer s.Close()
		off := func(d time.Duration) {
			s.mu.Lock()
			s.since = s.now()
			s.until = s.since.Add(d)
			s.mu.Unlock()
			if is := s.Speed(); !is.Off || is.Now.Up != 0 || is.Until == nil || is.Up != mega {
				t.Errorf("off is %+v", is)
			}
		}
		rate := func() int64 { synctest.Wait(); return s.pacer.Rate(pace.Up) }
		off(time.Hour)
		time.Sleep(time.Hour - time.Second)
		if rate() != 0 {
			t.Error("the hour has ended too early")
		}
		time.Sleep(time.Second)
		if rate() != mega {
			t.Error("the hour has not ended")
		}
		off(time.Hour)
		s.mu.Lock()
		*moved -= time.Minute // as systems correct their clocks
		s.mu.Unlock()
		time.Sleep(2 * time.Minute)
		if rate() != 0 {
			t.Error("a small correction of the clock has ended the hour")
		}
		s.mu.Lock()
		*moved -= 24 * time.Hour
		s.mu.Unlock()
		time.Sleep(2 * time.Minute)
		if rate() != mega {
			t.Error("with a clock that was set back by a day, the hour lasts for a day")
		}
	})
}

func TestRestart(t *testing.T) {
	dir := t.TempDir()
	start := func(at time.Time) (*Service, func()) {
		db, err := teststate.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s, err := open(t.Context(), db, pace.New(), func() time.Time { return at })
		if err != nil {
			t.Fatal(err)
		}
		return s, func() { s.Close(); _ = db.Close() }
	}
	noon := time.Date(2026, 12, 31, 12, 0, 0, 0, berlin)
	s, stop := start(noon)
	if is := s.Speed(); is.Off || is.Now != (wire.SpeedNow{}) || is.Times == nil {
		t.Errorf("at first the limits are %+v", is)
	}
	if _, err := s.SetSpeed(t.Context(), wire.SpeedLimits{Down: 3 * mega, Times: []wire.SpeedTime{{Days: []string{"sun", "mon"}, From: "08:00", To: "23:00", Up: mega}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SpeedOff(t.Context(), wire.SpeedOff{Seconds: 3600}); err != nil {
		t.Fatal(err)
	}
	stop()
	s, stop = start(noon.Add(30 * time.Minute))
	if is := s.Speed(); !is.Off || !is.Until.Equal(noon.Add(time.Hour)) || is.Down != 3*mega || s.pacer.Rate(pace.Down) != 0 || is.Times[0].Days[0] != "mon" {
		t.Errorf("after a restart in the hour: %+v", is)
	}
	stop()
	s, stop = start(noon.Add(2 * time.Hour))
	if is := s.Speed(); is.Off || s.pacer.Rate(pace.Down) != 3*mega {
		t.Errorf("after a restart after the hour: %+v", is)
	}
	if _, err := s.SpeedOff(t.Context(), wire.SpeedOff{}); err != nil {
		t.Fatal(err)
	}
	stop()
	s, stop = start(noon.Add(2000 * time.Hour))
	defer stop()
	if is := s.Speed(); !is.Off || is.Until != nil {
		t.Errorf("without an end: %+v", is)
	}
	if is, err := s.SpeedOn(t.Context()); err != nil || is.Off || is.Now.Down != 3*mega {
		t.Errorf("turned on again: %+v, %v", is, err)
	}
}

// Somebody sets a limit in the moment in which somebody else turns the limits on again.
func TestSetWhileTurnedOn(t *testing.T) {
	db, err := teststate.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := Open(t.Context(), db, pace.New())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for n := int64(1); n <= 50; n++ {
		var both sync.WaitGroup
		isBusy, goOn := make(chan struct{}), make(chan struct{})
		both.Go(func() { // both have to wait for this one, and nobody knows which one is first then
			if err := db.Write(t.Context(), func(*sql.Tx) error { close(isBusy); <-goOn; return nil }); err != nil {
				t.Error(err)
			}
		})
		<-isBusy
		both.Go(func() {
			if _, err := s.SetSpeed(t.Context(), wire.SpeedLimits{Up: n * mega}); err != nil {
				t.Error(err)
			}
		})
		both.Go(func() {
			if _, err := s.SpeedOn(t.Context()); err != nil {
				t.Error(err)
			}
		})
		time.Sleep(time.Millisecond)
		close(goOn)
		both.Wait()
		if is := s.Speed(); is.Up != n*mega {
			t.Fatalf("somebody has set %d MB/s, and the limit is %d", n, is.Up)
		}
	}
}

// The file can refuse limits at the very end, as on a full disk, or because the client has gone. Then the answer is an error, and the old ones hold.
func TestLimitsThatWereNotSaved(t *testing.T) {
	var leaves func()
	sqlite.MustRegisterScalarFunction("the_client_leaves", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) { leaves(); return nil, nil })
	db, err := teststate.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := Open(t.Context(), db, pace.New())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.SetSpeed(t.Context(), wire.SpeedLimits{Up: mega}); err != nil {
		t.Fatal(err)
	}
	if err := db.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TEMP TRIGGER leaving AFTER UPDATE ON main.speed BEGIN SELECT the_client_leaves(); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(ctx context.Context) (wire.Speed, error){
		"other limits": func(ctx context.Context) (wire.Speed, error) { return s.SetSpeed(ctx, wire.SpeedLimits{Up: 2 * mega}) },
		"none for now": func(ctx context.Context) (wire.Speed, error) { return s.SpeedOff(ctx, wire.SpeedOff{}) },
	} {
		ctx, leave := context.WithCancel(t.Context())
		leaves = leave
		if _, err := change(ctx); err == nil {
			t.Errorf("%s: no error", name)
		}
		if is := s.Speed(); is.Off || is.Up != mega || s.pacer.Rate(pace.Up) != mega {
			t.Errorf("%s were not saved, and they hold: %+v", name, is)
		}
	}
}

func TestWhatNobodyCanSet(t *testing.T) {
	for field, limits := range map[string]wire.SpeedLimits{
		"up":           {Up: 100},
		"down":         {Down: 20_000},
		"times.0.from": {Times: []wire.SpeedTime{{From: "8:00", To: "09:00"}}},
		"times.0.to":   {Times: []wire.SpeedTime{{From: "08:00", To: "24:01"}}},
		"times.1.days": {Times: []wire.SpeedTime{{From: "08:00", To: "09:00"}, {From: "08:00", To: "09:00", Days: []string{"Monday"}}}},
		"times.0.up":   {Times: []wire.SpeedTime{{From: "08:00", To: "09:00", Up: -1}}},
		"times":        {Times: make([]wire.SpeedTime, mostTimes+1)},
	} {
		_, err := check(limits)
		if e, _ := err.(*wire.Error); e == nil || e.Code != wire.CodeBadRequest || e.Details == nil || e.Details.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
}

// A time of the day is the next moment at which a clock on the wall shows it. In the night in which an hour is missing, it is never earlier than that: a
// pause until then would end too soon.
func TestNextTimeOfTheDay(t *testing.T) {
	for _, test := range []struct{ zone, now, text, want string }{
		{"Europe/Berlin", "2027-01-05 07:59:59", "08:00", "2027-01-05 08:00 CET"},
		{"Europe/Berlin", "2027-01-05 08:00:00", "08:00", "2027-01-06 08:00 CET"},
		{"Europe/Berlin", "2027-12-31 23:00:00", "08:00", "2028-01-01 08:00 CET"},
		{"Europe/Berlin", "2027-03-27 23:00:00", "08:00", "2027-03-28 08:00 CEST"},
		{"Europe/Berlin", "2027-03-27 23:00:00", "02:30", "2027-03-28 03:30 CEST"},
		{"America/New_York", "2027-03-13 23:00:00", "02:30", "2027-03-14 03:30 EDT"},
		{"America/New_York", "2027-03-14 01:45:00", "02:30", "2027-03-14 03:30 EDT"},
		{"America/Sao_Paulo", "2018-11-03 12:00:00", "00:00", "2018-11-04 01:00 -02"},
		{"Europe/Berlin", "2027-10-30 23:00:00", "08:00", "2027-10-31 08:00 CET"},
		{"Europe/Berlin", "2027-10-30 23:00:00", "02:30", "2027-10-31 02:30 CEST"},
	} {
		zone, err := time.LoadLocation(test.zone)
		if err != nil {
			t.Fatal(err)
		}
		now, err := time.ParseInLocation("2006-01-02 15:04:05", test.now, zone)
		if err != nil {
			t.Fatal(err)
		}
		if at, isTime := Next(test.text, now); !isTime || at.Format("2006-01-02 15:04 MST") != test.want {
			t.Errorf("%s after %s in %s: %s, want %s", test.text, test.now, test.zone, at, test.want)
		}
	}
}

// The first 01:30 has passed, but there is another one this morning.
func TestPauseInRepeatedHour(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, time.November, 7, 5, 45, 0, 0, time.UTC).In(zone) // 01:45 EDT
	if at, ok := Next("01:30", now); !ok || at.Sub(now) != 45*time.Minute {
		t.Errorf("after %s got %s, want the second 01:30", now, at)
	}
}
