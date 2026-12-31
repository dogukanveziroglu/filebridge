package changes

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// planOf returns how SQLite answers a query.
func (t *table) planOf(query string) (plan []string) {
	t.Helper()
	args := make([]any, strings.Count(query, "?")-strings.Count(query, "?1")+min(1, strings.Count(query, "?1")))
	t.do(func(tx *sql.Tx) (err error) {
		plan, err = list(tx, func(row scanner) (text string, err error) {
			return text, row.Scan(new(int), new(int), new(int), &text)
		}, "EXPLAIN QUERY PLAN "+query, args...)
		return err
	})
	return plan
}

// While a program saves many small files, the queue and each of these files ask for something all the time. None of the questions reads all
// changes that wait, or all items of all transfers.
func TestNoQuestionReadsEverything(test *testing.T) {
	t := newTable(test)
	ofChanges := "SELECT " + columns + " FROM changes WHERE "
	for name, query := range map[string]string{
		"what is ready":              ofChanges + readyNow,
		"what is late":               ofChanges + readyLate,
		"what is ready soon":         ofChanges + readySoon,
		"whether it is sent":         "SELECT 1 WHERE " + atWork("?1"),
		"what the queue does":        stepOf,
		"whether a version is named": namesVersion,
		"whether a place is free":    ofChanges + taken,
		"what is in a folder":        ofChanges + placed + " AND " + inside,
	} {
		plan := t.planOf(query)
		reads := 0
		for _, step := range plan {
			if strings.HasPrefix(step, "SEARCH changes") || strings.HasPrefix(step, "SEARCH items") {
				reads++
			}
			// uploads has only what is on its way at this moment.
			if strings.HasPrefix(step, "SCAN") && !strings.HasPrefix(step, "SCAN uploads") && step != "SCAN CONSTANT ROW" || strings.Contains(step, "TEMP B-TREE") {
				t.Errorf("%s reads everything: %q", name, step)
			}
		}
		if reads == 0 {
			t.Errorf("%s: %q", name, plan)
		}
	}
}

// Of thousands that wait, only those are read that are due, and the next one.
func TestDueOfMany(test *testing.T) {
	t := newTable(test)
	const many = 2500
	c, _ := t.save("first", nil)
	fill := func(name string, due time.Time) {
		t.do(func(tx *sql.Tx) error {
			return exec(tx, `WITH RECURSIVE numbers (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM numbers WHERE i < ?)
				INSERT INTO changes (id, volume, connection, path, path_key, ignore_case, state, file, whole, since, due, neighbours, created_at)
				SELECT ? || i, 'v_1', 'c_1', ? || i, ? || i, 0, 'settling', ? || i, 1000 + i, ?, ?, 'nobody can read this', 1 FROM numbers`,
				many, name, name, name, name, millis(due.Add(-Settle)), millis(due))
		})
	}
	fill("later", t.now.Add(Settle+time.Second)) // whoever reads one of them gets an error, except for the first one
	t.do(func(tx *sql.Tx) error {
		return exec(tx, "UPDATE changes SET neighbours = '[]', due = due - 1 WHERE id = 'later7'")
	})
	due := func(now time.Time) (names []string, next time.Time) {
		t.do(func(tx *sql.Tx) error {
			some, at, err := Due(tx, now)
			for _, c := range some {
				names = append(names, c.At.Path)
			}
			next = at
			return err
		})
		return names, next
	}
	if names, next := due(t.now); len(names) != 0 || !next.Equal(t.now.Add(Settle)) {
		t.Errorf("at once, %v are due, and the next one in %v", names, next.Sub(t.now))
	}
	if names, next := due(t.now.Add(Settle)); !slices.Equal(names, []string{"first"}) || !next.Equal(t.now.Add(Settle+time.Second-time.Millisecond)) {
		t.Errorf("then %v are due, and the next one after %v", names, next.Sub(t.now))
	}
	t.do(func(tx *sql.Tx) error { return exec(tx, "UPDATE changes SET neighbours = '[]'") })
	now := t.now.Add(time.Minute)
	names, next := due(now)
	if len(names) != 1000 || names[0] != "first" || next.After(now) {
		t.Errorf("of the many, %d are due at first, and the next ones at %v", len(names), next)
	}
	if t.get(c).State != wire.ChangeSettling {
		t.Error("the question has changed something")
	}
}

// Thousands can wait while a program deletes as many others at the server. None of the first is read for that.
func TestDeletionsBesideMany(test *testing.T) {
	t := newTable(test)
	var beside Change
	t.do(func(tx *sql.Tx) (err error) {
		if beside, err = Begin(tx, New{Volume: "v_1", At: place("old/b"), File: "b", Neighbours: []string{"a", "\"c\" ü"}, Empty: true}); err != nil {
			return err
		}
		if err := exec(tx, "INSERT INTO changes (id, volume, connection, path, path_key, ignore_case, state, file, whole, neighbours, created_at) VALUES ('w', 'v_1', 'c_1', 'new/x', 'new/x', 0, 'settling', 'x', 1000, '[\"y\", nobody can read this', 1)"); err != nil {
			return err
		}
		for _, name := range []string{"a", "\"c\" ü"} {
			if _, err := Removed(tx, place("old/"+name), false, 1000, 0, t.now); err != nil {
				return err
			}
		}
		return nil
	})
	if is := t.get(beside); !slices.Equal(is.Neighbours, []string{WasTaken + "a", WasTaken + "\"c\" ü"}) {
		t.Errorf("both were deleted here, and beside it are: %q", is.Neighbours)
	}
}

// The table says the same as isDue, whatever programs do and whatever the clock says.
func TestReady(test *testing.T) {
	const atOnce = -1 // see Hurry
	t := newTable(test)
	var all []Change
	for i, how := range []struct {
		since, due time.Duration
		next       int64
	}{{0, Settle, 0}, {0, Settle, 7}, {0, atOnce, 0}, {0, atOnce, 7}, {time.Hour, atOnce, 7}, {-Longest, Settle, 0}, {-Longest, Settle, 7}, {-time.Hour, -time.Hour, 0}, {time.Hour, time.Hour + Settle, 0}, {time.Hour, time.Hour + Settle, 7}} {
		c, _ := t.save(fmt.Sprint(i), nil)
		c = t.get(c)
		c.Since, c.Due, c.Next = t.now.Add(how.since), t.now.Add(how.due), how.next
		if how.due == atOnce {
			c.Due = time.Time{}
		}
		t.do(func(tx *sql.Tx) error { return save(tx, c) })
		all = append(all, c)
	}
	for passed := range 3 * time.Minute / time.Second {
		now := t.now.Add(passed*time.Second - time.Minute)
		var want, got []int64
		var first time.Time
		for _, c := range all {
			if due := c.isDue(now); !due.After(now) {
				want = append(want, c.N)
			} else if first.IsZero() || due.Before(first) {
				first = due
			}
		}
		t.do(func(tx *sql.Tx) error {
			some, next, err := Due(tx, now)
			for _, c := range some {
				got = append(got, c.N)
			}
			if !next.Equal(first) {
				t.Errorf("after %v, the next one comes at %v, want %v", now.Sub(t.now), next, first)
			}
			return err
		})
		if !slices.Equal(got, want) {
			t.Errorf("after %v, %v are due, want %v", now.Sub(t.now), got, want)
		}
	}
}
