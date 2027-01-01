package copies

import (
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func sized(size int64) wire.Entry { return wire.Entry{Name: "a", Kind: wire.File, Size: &size} }

func timed(size int64, at time.Time) wire.Entry {
	e := sized(size)
	e.MTime = &at
	return e
}

func listed(size int64, at time.Time) wire.Entry {
	e := sized(size)
	e.Listed = &at
	return e
}

func stamped(e wire.Entry, stamp, hash string) wire.Entry {
	e.Stamp, e.Hash = stamp, hash
	return e
}

func TestIsFirm(t *testing.T) {
	day := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	minute, second, fraction := day.Add(9*time.Hour+41*time.Minute), day.Add(34_861*time.Second), day.Add(34_861*time.Second+123_456_789)
	const s, m, h = time.Second, time.Minute, time.Hour
	for _, test := range []struct {
		name        string
		first, last wire.Entry
		// waited is from the first answer to the first request for content, and after from the last byte to the last request.
		waited, after time.Duration
		want          bool
	}{
		{"a full second, known for two", timed(1, second), timed(1, second), 2 * s, 0, true},
		{"a full second, known for less", timed(1, second), timed(1, second), 2*s - 1, 0, false},
		{"fractions of a second", timed(1, fraction), timed(1, fraction), 2 * s, 0, true},
		{"fractions of a second, just seen", timed(1, fraction), timed(1, fraction), 0, 0, false},
		{"a time that looks a year old, just seen", timed(1, second.AddDate(-1, 0, 0)), timed(1, second.AddDate(-1, 0, 0)), 0, 0, false},
		{"a time that is still to come", timed(1, second.AddDate(70, 0, 0)), timed(1, second.AddDate(70, 0, 0)), 2 * s, 0, true},
		{"a minute, known for two seconds", timed(1, minute), timed(1, minute), 2 * s, 0, false},
		{"a minute, known for one", timed(1, minute), timed(1, minute), m, 0, true},
		{"a minute in a list of FTP", listed(1, minute), listed(1, minute), m, 0, true},
		{"a minute in a list of FTP, known for less", listed(1, minute), listed(1, minute), m - 1, 0, false},
		{"a day", listed(1, day), listed(1, day), 47 * h, 0, false},
		{"a day, known for two", listed(1, day), listed(1, day), 48 * h, 0, true},
		{"the minute of a list, and then the second of the file", listed(1, minute), timed(1, second), 48 * h, 0, false},
		{"both of them, twice", with(listed(1, minute), timed(1, second)), with(listed(1, minute), timed(1, second)), 2 * s, 0, true},
		{"no time", sized(1), sized(1), 48 * h, 0, false},
		{"no time at last", timed(1, second), sized(1), 48 * h, 0, false},
		{"the time of a package", timed(1, time.Unix(1, 0)), timed(1, time.Unix(1, 0)), 48 * h, 0, false},
		{"the time of npm", timed(1, npmTime), timed(1, npmTime), 48 * h, 0, false},
		{"the time of a package, with that of a list", with(listed(1, second), timed(1, npmTime)), with(listed(1, second), timed(1, npmTime)), 48 * h, 0, false},
		{"another time", timed(1, second), timed(1, second.Add(s)), 48 * h, 0, false},
		{"another size", timed(1, second), timed(2, second), 48 * h, 0, false},
		{"no size", wire.Entry{Kind: wire.File, MTime: &second}, wire.Entry{Kind: wire.File, MTime: &second}, 48 * h, 0, false},
		{"a folder", wire.Entry{Kind: wire.Folder, MTime: &second}, wire.Entry{Kind: wire.Folder, MTime: &second}, 48 * h, 0, false},
		{"a stamp, just seen", stamped(sized(1), "etag:x", ""), stamped(sized(1), "etag:x", ""), 0, 0, true},
		{"a stamp beside a time that says nothing", stamped(timed(1, npmTime), "etag:x", ""), stamped(timed(1, npmTime), "etag:x", ""), 0, 0, true},
		{"another stamp, with an old time", stamped(timed(1, second), "etag:x", ""), stamped(timed(1, second), "etag:y", ""), 48 * h, 0, false},
		{"a stamp only at first", stamped(sized(1), "etag:x", ""), sized(1), 48 * h, 0, false},
		{"a hash, just seen", stamped(sized(1), "", "md5:x"), stamped(sized(1), "", "md5:x"), 0, 0, true},
		{"another hash", stamped(timed(1, second), "", "md5:x"), stamped(timed(1, second), "", "md5:y"), 48 * h, 0, false},
		{"two kinds of hash", stamped(timed(1, second), "", "md5:x"), stamped(timed(1, second), "", "sha1:y"), 2 * s, 0, true},
		{"the last look was too early", timed(1, second), timed(1, second), 48 * h, -1, false},
		{"a stamp, and the last look was too early", stamped(sized(1), "etag:x", ""), stamped(sized(1), "etag:x", ""), 0, -1, false},
		{"first seen after the first byte", timed(1, second), timed(1, second), -1, 0, false},
	} {
		now := time.Now()
		read := Read{now.Add(test.waited), now.Add(test.waited + s)}
		first, last := Sight{test.first, now.Add(-s), now}, Sight{test.last, read.To.Add(test.after), read.To.Add(test.after + s)}
		if got := IsFirm(first, read, last); got != test.want {
			t.Errorf("%s: %t", test.name, got)
		}
		// Somebody can turn the clock on the wall between any two of these.
		for i, strip := range []func(){
			func() { first.Answered = first.Answered.Round(0) }, func() { read.From = read.From.Round(0) }, func() { read.To = read.To.Round(0) }, func() { last.Asked = last.Asked.Round(0) },
		} {
			a, b, c := first, read, last
			if strip(); IsFirm(first, read, last) {
				t.Errorf("%s: firm by the clock on the wall (%d)", test.name, i)
			}
			first, read, last = a, b, c
		}
	}
}

// with puts what two entries say into one.
func with(a, b wire.Entry) wire.Entry {
	if a.MTime == nil {
		a.MTime = b.MTime
	}
	if a.Listed == nil {
		a.Listed = b.Listed
	}
	return a
}

func TestMatches(t *testing.T) {
	at := time.Date(2026, 12, 24, 9, 41, 1, 0, time.UTC)
	other := at.Add(time.Second)
	named := func(e wire.Entry, name string) wire.Entry { e.Name = name; return e }
	for _, test := range []struct {
		name             string
		listed, now, new wire.Entry
		want             bool
	}{
		{"the same", timed(1, at), timed(1, at), timed(1, at), true},
		{"another time", timed(1, at), timed(1, at), timed(1, other), false},
		{"another size", timed(1, at), timed(1, at), timed(2, at), false},
		{"another name", timed(1, at), timed(1, at), named(timed(1, at), "b"), false},
		{"a folder", timed(1, at), timed(1, at), wire.Entry{Name: "a", Kind: wire.Folder}, false},
		{"the time of the list is missing", with(timed(1, at), listed(1, at)), timed(1, at), timed(1, at), false},
		{"the same line, and the file alone said more", listed(1, at), timed(1, other), listed(1, at), true},
		{"another stamp", stamped(timed(1, at), "etag:x", ""), timed(1, at), stamped(timed(1, at), "etag:y", ""), false},
		{"another stamp than the file alone had", timed(1, at), stamped(timed(1, at), "etag:x", ""), stamped(timed(1, at), "etag:y", ""), false},
		{"the stamp is missing, and the time is enough", stamped(timed(1, at), "etag:x", ""), timed(1, at), timed(1, at), true},
		{"the stamp is missing, and there is no time", stamped(sized(1), "etag:x", ""), sized(1), sized(1), false},
		{"the stamp, and there is no time", stamped(sized(1), "etag:x", ""), sized(1), stamped(sized(1), "etag:x", ""), true},
		{"no time", sized(1), sized(1), sized(1), false},
		{"the time of a package", timed(1, npmTime), timed(1, npmTime), timed(1, npmTime), false},
		{"another hash", stamped(timed(1, at), "", "md5:x"), timed(1, at), stamped(timed(1, at), "", "md5:y"), false},
	} {
		if got := (Copy{Listed: test.listed, Now: test.now}).Matches(test.new); got != test.want {
			t.Errorf("%s: %t", test.name, got)
		}
	}
}
