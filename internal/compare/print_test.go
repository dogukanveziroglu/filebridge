package compare_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// noon is a whole number of steps of every clock.
var noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// shows is what a list shows of a file: its size, and its time as so much after noon.
func shows(size int64, after time.Duration) compare.Print {
	return compare.Print{Size: &size, Time: &compare.Moment{Time: noon.Add(after)}}
}

func withStamp(p compare.Print, stamp string) compare.Print {
	p.Stamp = stamp
	return p
}

func rough(p compare.Print) compare.Print {
	p.Rough = true
	return p
}

func withoutTime(p compare.Print) compare.Print {
	p.Time = nil
	return p
}

func withoutSize(p compare.Print) compare.Print {
	p.Size = nil
	return p
}

// The rules of "One side with its memory".
func TestAgain(t *testing.T) {
	const exact = 123456789 * time.Nanosecond
	for _, test := range []struct {
		name      string
		then, now compare.Print
		shift     time.Duration
		want      compare.Answer
	}{
		{"1. two sizes that differ: no", withStamp(shows(1, 0), "x"), withStamp(shows(2, 0), "x"), 0, compare.Differs},
		{"2. two stamps decide, whatever the time says: the same", withStamp(shows(1, 0), "x"), withStamp(shows(1, time.Hour), "x"), 0, compare.Same},
		{"2. two stamps decide, whatever the time says: another one", withStamp(shows(1, 0), "x"), withStamp(shows(1, 0), "y"), 0, compare.Differs},
		{"what only one of the two has says nothing: a stamp", withStamp(shows(1, 0), "x"), shows(1, 0), 0, compare.Same},
		{"what only one of the two has says nothing: a size", withoutSize(shows(1, 0)), shows(2, 0), 0, compare.Same},
		{"3. two times that are equal", shows(1, exact), shows(1, exact), 0, compare.Same},
		{"3. two times: the same only if they are equal", shows(1, 0), shows(1, time.Nanosecond), 0, compare.Differs},
		{"3. an earlier time is another one too", shows(1, 0), shows(1, -time.Hour), 0, compare.Differs},
		{"3. the last digits, and the old one is from a list", shows(1, exact), shows(1, 123*time.Millisecond), 0, compare.Differs},
		{"3. the last digits, and the old one is from a receipt", rough(shows(1, exact)), shows(1, 123*time.Millisecond), 0, compare.Same},
		{"3. all digits below the second, and the old one is from a receipt", rough(shows(1, exact)), shows(1, 0), 0, compare.Same},
		{"3. another digit, and the old one is from a receipt", rough(shows(1, exact)), shows(1, 124*time.Millisecond), 0, compare.Differs},
		{"3. another second, and the old one is from a receipt", rough(shows(1, exact)), shows(1, time.Second), 0, compare.Differs},
		{"3. more digits than the receipt", rough(shows(1, 0)), shows(1, exact), 0, compare.Differs},
		{"3. the clock is shifted", shows(1, exact), shows(1, time.Hour+exact), time.Hour, compare.Same},
		{"3. the clock is shifted, and the file has the old time", shows(1, 0), shows(1, 0), time.Hour, compare.Differs},
		{"4. otherwise the size alone decides", shows(1, 0), withoutTime(shows(1, 0)), 0, compare.Same},
		{"a file without a size and with another time", withoutSize(shows(0, 0)), withoutSize(shows(0, time.Second)), 0, compare.Differs},
		{"a file that shows nothing", compare.Print{}, compare.Print{}, 0, compare.Unclear},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := compare.Again(test.then, test.now, test.shift); got != test.want {
				t.Errorf("got %d, want %d", got, test.want)
			}
		})
	}
}

// The table of "The two sides with each other".
func TestBetween(t *testing.T) {
	seconds := compare.Times{Kept: true, Step: time.Second}
	for _, test := range []struct {
		name         string
		a, b         compare.Print
		hashA, hashB string
		times        compare.Times
		want         compare.Answer
	}{
		{"two sizes that differ", shows(1, 0), shows(2, 0), "md5:x", "md5:x", seconds, compare.Differs},
		{"two hashes of one type decide: the same", shows(1, 0), shows(1, time.Hour), "md5:x", "md5:x", seconds, compare.Same},
		{"two hashes of one type decide: another one", shows(1, 0), shows(1, 0), "md5:x", "md5:y", seconds, compare.Differs},
		{"two hashes of two types", shows(1, 0), shows(1, time.Hour), "md5:x", "sha1:x", seconds, compare.Differs},
		{"a hash at one side only", shows(1, 0), shows(1, 0), "md5:x", "", seconds, compare.Same},
		{"a type without a hash", shows(1, 0), shows(1, 0), "md5:", "md5:", compare.Times{}, compare.Unclear},
		{"two times that a copy keeps, equal within one step", shows(1, 300*time.Millisecond), shows(1, 0), "", "", seconds, compare.Same},
		{"two times that a copy keeps, rounded up", shows(1, 300*time.Millisecond), shows(1, time.Second), "", "", seconds, compare.Same},
		{"two such times that are not equal", shows(1, 300*time.Millisecond), shows(1, 2*time.Second), "", "", seconds, compare.Differs},
		{"two such times that are one step apart", shows(1, time.Second), shows(1, 0), "", "", seconds, compare.Differs},
		{"two such times, and none is a whole number of steps", shows(1, 300*time.Millisecond), shows(1, 400*time.Millisecond), "", "", seconds, compare.Differs},
		{"two times that are equal to the last digit, whatever the step is", shows(1, 7), shows(1, 7), "", "", seconds, compare.Same},
		{"B is ahead by a shift", shows(1, 300*time.Millisecond), shows(1, time.Hour), "", "", compare.Times{Kept: true, Step: time.Second, Shift: time.Hour}, compare.Same},
		{"times that a copy does not keep", shows(1, 0), shows(1, 0), "", "", compare.Times{Step: time.Second}, compare.Unclear},
		{"a time at one side only", shows(1, 0), withoutTime(shows(1, 0)), "", "", seconds, compare.Unclear},
		{"two empty files, and nobody keeps times", withoutTime(shows(0, 0)), withoutTime(shows(0, 0)), "", "", compare.Times{}, compare.Same},
		{"two empty files with other times", shows(0, 0), shows(0, time.Hour), "", "", seconds, compare.Same},
		{"an empty file, and one without a size", withoutTime(shows(0, 0)), withoutSize(withoutTime(shows(0, 0))), "", "", seconds, compare.Unclear},
		{"stamps of two sides say nothing", withStamp(withoutTime(shows(1, 0)), "x"), withStamp(withoutTime(shows(1, 0)), "x"), "", "", seconds, compare.Unclear},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := compare.Between(test.a, test.b, test.hashA, test.hashB, test.times); got != test.want {
				t.Errorf("got %d, want %d", got, test.want)
			}
		})
	}
}

// What the database keeps comes back as it was: a stamp, a name of raw bytes and a year that the JSON of time.Time refuses.
func TestJSON(t *testing.T) {
	size, far := int64(5), time.Date(10001, 2, 3, 4, 5, 6, 7, time.UTC)
	e := wire.Entry{Name: "caf\xe9", Path: "old/caf\xe9", PathB64: "b2xkL2NhZuk", Kind: wire.File, Size: &size, MTime: &far, Stamp: `"a"`, Hash: "md5:b"}
	saved := compare.Save(e)
	if got := saved.Entry(); !reflect.DeepEqual(got, e) {
		t.Errorf("Entry is %+v, want %+v", got, e)
	}
	early := compare.Moment{Time: time.Date(-3, 1, 1, 0, 0, 0, 999, time.UTC)}
	back(t, *saved)
	back(t, compare.Saved{Kind: wire.Folder, Path: []byte("a")})
	back(t, compare.Line{
		Kind: wire.File, NameA: []byte("caf\xe9"), NameB: []byte("CAF\xe9"),
		A: compare.Print{Size: &size, Time: saved.Time, Stamp: "s"}, B: compare.Print{Time: &early, Rough: true},
		Left: true, OnlyA: true, OnlyB: true, KindB: wire.Folder,
	})
	back(t, compare.Found{State: compare.Unsure, Entry: saved, Why: "it is a link", Others: []compare.Saved{*saved}})
	back(t, compare.Found{State: compare.Gone})
	for _, text := range []string{`"5"`, `"a b"`, `5`, `""`} {
		if err := json.Unmarshal([]byte(text), &compare.Moment{}); err == nil {
			t.Errorf("%s is a time", text)
		}
	}
}

func back[T any](t *testing.T, want T) {
	t.Helper()
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got T
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s came back as %+v, want %+v", data, got, want)
	}
}
