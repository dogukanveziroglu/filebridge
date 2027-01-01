package compare_test

import (
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
)

// "Files that got another name."
func TestRenamed(t *testing.T) {
	const exact = 1234 * time.Nanosecond
	for _, test := range []struct {
		name      string
		p         compare.Print
		then, now string
		others    int64
		want      bool
	}{
		{"a time that no other file has", shows(5, exact), "a.txt", "b.txt", 0, true},
		{"a time that another file has", shows(5, exact), "a.txt", "b.txt", 1, false},
		{"a time of whole seconds, and another last name", shows(5, time.Second), "x/a.txt", "x/b.txt", 0, false},
		{"a time of whole seconds, and the same last name", shows(5, time.Second), "x/a.txt", "y/a.txt", 0, true},
		{"the files of an archive with one time are no rename", shows(5, time.Second), "v1/a.txt", "v2/a.txt", 40, false},
		{"the same stamp", withStamp(shows(5, time.Second), "x"), "a.txt", "b.txt", 40, true},
		{"the same stamp, and no time", withStamp(withoutTime(shows(5, 0)), "x"), "a.txt", "b.txt", 0, true},
		{"an empty file", withStamp(shows(0, exact), "x"), "a.txt", "x/a.txt", 0, false},
		{"a file without a size", withoutSize(shows(0, exact)), "a.txt", "x/a.txt", 0, false},
		{"neither a stamp nor a time", withoutTime(shows(5, 0)), "a.txt", "x/a.txt", 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := compare.Renamed(test.p, test.then, test.now, test.others); got != test.want {
				t.Errorf("got %v", got)
			}
		})
	}
}

// "Both have the same trace: the same size, not 0, and the same stamp or time at that side."
func TestTrace(t *testing.T) {
	first := withStamp(shows(5, 1), "x")
	for _, test := range []struct {
		name string
		p    compare.Print
		want bool // the same trace as that of first
	}{
		{"the same", withStamp(shows(5, 1), "x"), true},
		{"the same stamp and another time", withStamp(shows(5, 2), "x"), true},
		{"another stamp", withStamp(shows(5, 1), "y"), false},
		{"another size", withStamp(shows(6, 1), "x"), false},
		{"no stamp", shows(5, 1), false},
	} {
		if got := compare.Trace(test.p) == compare.Trace(first); got != test.want {
			t.Errorf("%s: %q and %q", test.name, compare.Trace(test.p), compare.Trace(first))
		}
	}
	if compare.Trace(shows(5, 1)) == compare.Trace(shows(5, 2)) || compare.Trace(shows(5, 1)) != compare.Trace(rough(shows(5, 1))) {
		t.Error("two times have one trace, or one time has two")
	}
	for _, p := range []compare.Print{withStamp(shows(0, 1), "x"), withoutSize(first), withoutTime(shows(5, 1)), {}} {
		if got := compare.Trace(p); got != "" {
			t.Errorf("%+v has the trace %q", p, got)
		}
	}
}
