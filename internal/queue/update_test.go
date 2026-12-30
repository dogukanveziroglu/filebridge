package queue

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The table of the design, section 8, "When a file counts as changed".
func TestJudge(t *testing.T) {
	base := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	file := func(size int64, mtime time.Time) wire.Entry {
		return wire.Entry{Kind: wire.File, Size: &size, MTime: &mtime}
	}
	noTime, noSize := file(1, base), file(1, base)
	noTime.MTime, noSize.Size = nil, nil
	for _, test := range []struct {
		name           string
		source, target wire.Entry
		step           time.Duration
		want           verdict
	}{
		{"later, same size", file(1, base.Add(time.Second)), file(1, base), time.Second, isChanged},
		{"later, another size", file(2, base.Add(time.Hour)), file(1, base), time.Second, isChanged},
		{"same time, same size", file(1, base), file(1, base), time.Second, isUnchanged},
		{"same time, another size", file(2, base), file(1, base), time.Second, isChanged},
		{"earlier, same size", file(1, base.Add(-time.Second)), file(1, base), time.Second, isOlder},
		{"earlier, another size", file(2, base.Add(-time.Hour)), file(1, base), time.Second, isOlder},
		{"no time at the source", noTime, file(1, base), time.Second, isUnknown},
		{"no time at the target", file(1, base), noTime, time.Second, isUnknown},
		{"the target keeps no times", file(1, base.Add(time.Hour)), file(1, base), 0, isUnknown},
		{"no size at the source, same time", noSize, file(1, base), time.Second, isUnchanged},
		{"no size at the target, later", file(1, base.Add(time.Hour)), noSize, time.Second, isChanged},
		// A copy comes back from a server that keeps whole seconds, to a disk that keeps more.
		{"back from a server", file(1, base), file(1, base.Add(999999999)), 1, isUnchanged},
		{"back from a server, another size", file(2, base), file(1, base.Add(5)), 1, isOlder},
		{"back from a server, no size", noSize, file(1, base.Add(5)), 1, isOlder},
		{"back from a server, a second later", file(1, base), file(1, base.Add(time.Second)), 1, isOlder},
		{"both keep more than seconds", file(1, base.Add(1)), file(1, base.Add(5)), 1, isOlder},
		{"back from SMB", file(1, base.Add(276189200)), file(1, base.Add(276189299)), 1, isUnchanged},
		{"back from SMB, changed there", file(1, base.Add(276189200)), file(1, base.Add(276189300)), 1, isOlder},
		{"back from microseconds", file(1, base.Add(276189000)), file(1, base.Add(276189999)), 1, isUnchanged},
		{"back from milliseconds", file(1, base.Add(276000000)), file(1, base.Add(276999999)), 1, isUnchanged},
		{"back from ten milliseconds", file(1, base.Add(270000000)), file(1, base.Add(279999999)), 1, isUnchanged},
		{"back from ten milliseconds, changed there", file(1, base.Add(270000000)), file(1, base.Add(280000001)), 1, isOlder},
		{"back from two seconds", file(1, base.Add(time.Second)), file(1, base.Add(2999999999)), 1, isUnchanged},
		{"back from two seconds, another size", file(2, base.Add(time.Second)), file(1, base.Add(2999999999)), 1, isOlder},
		{"a second later, and both have whole ones", file(1, base.Add(time.Second)), file(1, base.Add(2*time.Second)), time.Second, isOlder},
		// Before 1970, some servers leave out the rest in the other direction.
		{"before 1970, back from Samba", file(1, time.Unix(-462482429, 0)), file(1, time.Unix(-462482430, 700000000)), 1, isUnchanged},
		{"before 1970, back from Samba, another size", file(2, time.Unix(-462482429, 0)), file(1, time.Unix(-462482430, 700000000)), 1, isChanged},
		{"before 1970, back from 100 ns", file(1, time.Unix(-5, 123456800)), file(1, time.Unix(-5, 123456789)), 1, isUnchanged},
		{"before 1970, changed there", file(1, time.Unix(-462482429, 0)), file(1, time.Unix(-462482431, 700000000)), 1, isChanged},
		{"after 1970, changed there", file(1, base.Add(time.Second)), file(1, base.Add(700000000)), 1, isChanged},
		{"before 1970, back from SFTP", file(1, time.Unix(1<<32-462482430, 0)), file(1, time.Unix(-462482430, 700000000)), 1, isUnchanged},
		{"before 1970, back from SFTP, another size", file(2, time.Unix(1<<32-462482430, 0)), file(1, time.Unix(-462482430, 700000000)), 1, isChanged},
		{"before 1970, back from SFTP, changed there", file(1, time.Unix(1<<32-462482427, 0)), file(1, time.Unix(-462482430, 700000000)), 1, isChanged},
		{"after 2106, back from SFTP", file(1, time.Unix(5000, 0)), file(1, time.Unix(1<<32+5000, 700000000)), 1, isUnchanged},
		{"after 2262, back from SMB", file(1, time.Date(1715, 6, 13, 0, 25, 26, 290448400, time.UTC)), file(1, time.Date(2300, 1, 1, 0, 0, 0, 7, time.UTC)), 1, isUnchanged},
		{"after 2262, back from SFTP", file(1, time.Date(2027, 10, 18, 11, 3, 28, 0, time.UTC)), file(1, time.Date(2300, 1, 1, 0, 0, 0, 7, time.UTC)), 1, isUnchanged},
		{"a whole second at the target only", file(1, base.Add(5)), file(1, base), 1, isChanged},
		// SFTP begins again after 32 bits.
		{"before 1970", file(1, time.Date(1960, 1, 2, 0, 0, 0, 5, time.UTC)), file(1, time.Date(2096, 2, 7, 6, 28, 16, 0, time.UTC)), time.Second, isUnchanged},
		{"after 2106", file(1, time.Date(2110, 1, 2, 0, 0, 0, 0, time.UTC)), file(1, time.Date(1973, 11, 25, 17, 31, 44, 0, time.UTC)), time.Second, isUnchanged},
		{"before 1970, another size", file(2, time.Date(1960, 1, 2, 0, 0, 0, 0, time.UTC)), file(1, time.Date(2096, 2, 7, 6, 28, 16, 0, time.UTC)), time.Second, isChanged},
		{"twice after 2106", file(1, time.Date(2300, 1, 1, 0, 0, 0, 7, time.UTC)), file(1, time.Date(2027, 10, 18, 11, 3, 28, 0, time.UTC)), time.Second, isUnchanged},
		// 64 bits of nanoseconds end in 2262, and begin again in 1677.
		{"after 2262", file(1, time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)), file(1, time.Date(1715, 6, 13, 0, 25, 26, 290448384, time.UTC)), 1, isUnchanged},
		{"after 2262, cut to 100 ns", file(1, time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)), file(1, time.Date(1715, 6, 13, 0, 25, 26, 290448300, time.UTC)), 100, isUnchanged},
		{"after 2262, another size", file(2, time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)), file(1, time.Date(1715, 6, 13, 0, 25, 26, 290448384, time.UTC)), 1, isChanged},
		{"after 2262, changed since", file(1, time.Date(2300, 1, 1, 0, 0, 1, 0, time.UTC)), file(1, time.Date(1715, 6, 13, 0, 25, 26, 290448384, time.UTC)), 1, isChanged},
		{"after 2262, corrected", file(1, base), file(1, time.Date(1715, 6, 13, 0, 25, 26, 290448384, time.UTC)), 1, isChanged},
		{"after 2262, and the target has another one", file(1, time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)), file(1, base), 1, isUnknown},
		// Some disks keep the first or the last time that they know.
		{"before 1901", file(1, time.Date(1850, 1, 1, 0, 0, 0, 5, time.UTC)), file(1, time.Date(1901, 12, 13, 20, 45, 52, 0, time.UTC)), 1, isUnchanged},
		{"before 1901, another size", file(2, time.Date(1850, 1, 1, 0, 0, 0, 5, time.UTC)), file(1, time.Date(1901, 12, 13, 20, 45, 52, 0, time.UTC)), 1, isChanged},
		{"after 2262 and before 1901", file(1, time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)), file(1, time.Date(1901, 12, 13, 20, 45, 52, 0, time.UTC)), 1, isUnchanged},
		{"after 2038", file(1, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)), file(1, time.Date(2038, 1, 19, 3, 14, 7, 0, time.UTC)), time.Second, isUnchanged},
		{"not after 2038", file(1, base), file(1, time.Date(2038, 1, 19, 3, 14, 7, 0, time.UTC)), time.Second, isOlder},
		{"back from there", file(1, time.Date(1715, 6, 13, 0, 25, 26, 290448384, time.UTC)), file(1, time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)), 1, isUnchanged},
		{"a second more", file(1, time.Date(2110, 1, 2, 0, 0, 1, 0, time.UTC)), file(1, time.Date(1973, 11, 25, 17, 31, 44, 0, time.UTC)), time.Second, isChanged},
	} {
		if got := judge(test.source, test.target, test.step, 0); got != test.want {
			t.Errorf("%s: %d, want %d", test.name, got, test.want)
		}
	}
}

// In an encrypted folder, a file without a size is damaged, whatever is known of the source. It does not count as unchanged, and if it stays, the
// text says what it is.
func TestJudgeADamagedFile(t *testing.T) {
	now := time.Unix(1700000000, 0)
	size, old, late := new(int64(1)), new(now.Add(-time.Hour)), new(now.Add(time.Hour))
	const damage = ", but is damaged: no encrypted file has its size"
	for name, test := range map[string]struct {
		source  *int64
		target  wire.Entry
		step    time.Duration
		longest int
		want    verdict
		text    string // if the file stays
	}{
		"the same time":                       {size, wire.Entry{MTime: &now}, 1, 143, isChanged, ""},
		"the same time, no size here":         {nil, wire.Entry{MTime: &now}, 1, 143, isChanged, ""},
		"no size here, and it is whole":       {nil, wire.Entry{Size: size, MTime: &now}, 1, 143, isUnchanged, ""},
		"no size here, and not encrypted":     {nil, wire.Entry{MTime: &now}, 1, 0, isUnchanged, ""},
		"an online document":                  {size, wire.Entry{MTime: &now}, 1, 0, isUnchanged, ""},
		"an older one":                        {nil, wire.Entry{MTime: old}, 1, 143, isChanged, ""},
		"a newer one":                         {size, wire.Entry{MTime: late}, 1, 143, isOlder, `"x" at the target is newer (2023-11-14 23:13:20 there, 2023-11-14 22:13:20 here, in UTC)` + damage},
		"a newer online document":             {size, wire.Entry{MTime: late}, 1, 0, isOlder, `"x" at the target is newer (2023-11-14 23:13:20 there, 2023-11-14 22:13:20 here, in UTC)`},
		"a target that keeps no times":        {size, wire.Entry{MTime: &now}, 0, 143, isUnknown, `"x" exists already at the target` + damage + `, and nobody can tell which of the two is newer`},
		"a whole one, and no times are there": {size, wire.Entry{Size: size, MTime: &now}, 0, 143, isUnknown, `"x" exists already at the target, and nobody can tell which of the two is newer`},
	} {
		source := wire.Entry{Size: test.source, MTime: &now}
		got := judge(source, test.target, test.step, test.longest)
		if got != test.want {
			t.Errorf("%s: %d, want %d", name, got, test.want)
			continue
		}
		if test.text == "" {
			continue
		}
		if text := got.reason(source, test.target, "x", test.longest); text != test.text {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// The text never shows the same time twice.
func TestReasonWithFractions(t *testing.T) {
	source, target := time.Unix(5000, 0), time.Unix(5000, 120000000)
	want := `"x" at the target is newer (1970-01-01 01:23:20.12 there, 1970-01-01 01:23:20 here, in UTC)`
	if got := isOlder.reason(wire.Entry{MTime: &source}, wire.Entry{MTime: &target}, "x", 0); got != want {
		t.Errorf("got %s", got)
	}
	target = time.Unix(5001, 120000000)
	want = `"x" at the target is newer (1970-01-01 01:23:21 there, 1970-01-01 01:23:20 here, in UTC)`
	if got := isOlder.reason(wire.Entry{MTime: &source}, wire.Entry{MTime: &target}, "x", 0); got != want {
		t.Errorf("got %s", got)
	}
}

func TestSameStep(t *testing.T) {
	at := func(seconds, nanoseconds int64) time.Time { return time.Unix(seconds, nanoseconds) }
	for _, test := range []struct {
		name string
		a, b time.Time
		step time.Duration
		want bool
	}{
		{"equal", at(5, 7), at(5, 7), 1, true},
		{"a nanosecond", at(5, 7), at(5, 8), 1, false},
		{"cut to 100 ns", at(5, 123456789), at(5, 123456700), 100, true},
		{"cut to the second", at(5, 999999999), at(5, 0), time.Second, true},
		{"rounded up", at(5, 999999999), at(6, 0), time.Second, true},
		{"a second later", at(6, 0), at(5, 0), time.Second, false},
		{"both have more than the target can keep", at(5, 900), at(5, 100), time.Second, false},
		{"cut to two seconds", at(7, 5), at(6, 0), 2 * time.Second, true},
		{"an odd second is no step of two", at(6, 5), at(7, 0), 2 * time.Second, false},
		{"two seconds later", at(8, 0), at(6, 0), 2 * time.Second, false},
		{"a millisecond", at(5, 123999999), at(5, 123000000), time.Millisecond, true},
		{"long ago", at(-300000000001, 5), at(-300000000001, 0), time.Second, true},
		{"far apart", at(math.MinInt64/2, 0), at(math.MaxInt64/2, 0), time.Second, false},
	} {
		if got := isSameStep(test.a, test.b, test.step); got != test.want || isSameStep(test.b, test.a, test.step) != test.want {
			t.Errorf("%s: %v", test.name, got)
		}
	}
}

// An update copies what has changed, says why it has left something out, and copies nothing the second time.
func TestUpdate(t *testing.T) {
	then := time.Date(2026, 1, 2, 15, 4, 5, 123456789, time.UTC)
	for _, step := range []time.Duration{1, 100, time.Second, 2 * time.Second} {
		t.Run(fmt.Sprint(step), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				source, target := b.files.servers[here], b.files.servers[there]
				target.timeStep = step
				names := []string{"same", "later", "longer", "touched", "older", "older and longer", "changed there", "long ago"}
				for _, name := range names {
					source.putAt("d/"+name, "text", then)
				}
				source.files["d/long ago"].mtime = time.Date(1931, 1, 1, 0, 0, 0, 0, time.UTC)
				first := b.finish(b.create(wire.Update, at(there, ""), at(here, "d")).ID)
				if first.Files != (wire.FileCounts{Total: 8, Done: 8}) || len(first.Warnings) != 0 {
					t.Errorf("the first time: %+v, %q", first.Files, first.Warnings)
				}
				update := func(what string, want wire.FileCounts) wire.Transfer {
					t.Helper()
					tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "d")).ID)
					if tr.Files != want {
						t.Errorf("%s: %+v", what, tr.Files)
					}
					if n := b.count("SELECT count(*) FROM items WHERE state = 'unchanged'"); n != 0 {
						t.Errorf("%s: %d rows of unchanged files are left", what, n)
					}
					return tr
				}
				calls := b.files.count("upload")
				update("nothing has changed", wire.FileCounts{Unchanged: 8})
				if n := b.files.count("upload") + b.files.count("trash"); n != calls {
					t.Error("something was sent although nothing has changed")
				}

				source.putAt("d/later", "TEXT", then.Add(3*time.Second))
				source.putAt("d/longer", "longer text", then)
				source.putAt("d/touched", "text", then.Add(time.Hour))
				source.putAt("d/older", "TEXT", then.Add(-time.Hour))
				source.putAt("d/older and longer", "an older text", then.Add(-time.Hour))
				target.putAt("d/changed there", "of somebody else", then.Add(time.Minute).Truncate(step))
				source.putAt("d/new", "new", then)
				tr := update("after some changes", wire.FileCounts{Total: 7, Done: 4, Skipped: 3, Replaced: 3, Unchanged: 2})
				want := map[string]string{
					"d/older":            `"older" at the target is newer (`,
					"d/older and longer": `"older and longer" at the target is newer (`,
					"d/changed there":    `"changed there" at the target is newer (`,
				}
				got := b.reasons(tr.ID, wire.ItemSkipped)
				for path, reason := range got {
					if !strings.HasPrefix(reason, cmp.Or(want[path], "nothing")) {
						t.Errorf("%s: %s", path, reason)
					}
				}
				warning := "Files that are newer at the target, or of which nobody can tell: 3. They were not copied; the list of files names them."
				if len(got) != 3 || !slices.Equal(tr.Warnings, []string{warning}) {
					t.Errorf("got %q, %q", got, tr.Warnings)
				}
				if tr.Bytes.Total != tr.Bytes.Done || tr.Bytes.Done != int64(len("TEXT")+len("longer text")+len("text")+len("new")) {
					t.Errorf("the sizes add up to %+v", tr.Bytes)
				}
				if _, err := b.Items(t.Context(), tr.ID, "unchanged", ""); wire.CodeOf(err) != wire.CodeBadRequest {
					t.Errorf("unchanged is no state for clients: %v", err)
				}
				b.accounts("of somebody else")
				update("once more", wire.FileCounts{Total: 3, Skipped: 3, Unchanged: 6})
			})
		})
	}
}

// What an update decides counts right before the upload, because the plan can be hours old, and again
// after a failed attempt.
func TestUpdateDecidesLate(t *testing.T) {
	old, then := time.Unix(5000, 0), time.Unix(9000, 0)
	for _, test := range []struct {
		name  string
		call  string // before which the file at the target changes
		mtime time.Time
		text  string
		state wire.ItemState // "" for a file that is in no list
		tries int            // uploads
	}{
		{"newer by now", "look c_1:a", then.Add(time.Hour), "theirs", wire.ItemSkipped, 0},
		{"the same by now", "look c_1:a", then, "new", "", 0},
		{"still older", "look c_1:a", old.Add(time.Hour), "theirs", wire.ItemDone, 1},
		{"newer before the rename", "replace c_1:a", then.Add(time.Hour), "theirs", wire.ItemSkipped, 1},
		{"older before the rename", "replace c_1:a", old.Add(time.Hour), "theirs", wire.ItemDone, 2},
		{"newer in between", "after first c_1:a", then.Add(time.Hour), "theirs", wire.ItemSkipped, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.timeStep = time.Second
				b.files.servers[here].putAt("a", "new", then)
				v.putAt("a", "old", old)
				b.once(test.call, func() { v.putAt("a", test.text, test.mtime) })
				tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
				var state wire.ItemState
				if items := b.items(tr.ID, ""); len(items) > 0 {
					state = items[0].State
				}
				want := map[bool]string{true: "new", false: test.text}[test.state == wire.ItemDone]
				if got := b.outside(there)["a"]; state != test.state || got != want {
					t.Errorf("it is %q, and a has %q; %+v", state, got, tr.Files)
				}
				if n := b.files.count("upload"); n != test.tries {
					t.Errorf("%d uploads", n)
				}
				if test.state == "" && (tr.Files != wire.FileCounts{Unchanged: 1}) {
					t.Errorf("got %+v", tr.Files)
				}
				if test.state == wire.ItemSkipped && len(tr.Warnings) != 1 {
					t.Errorf("the warnings are %q", tr.Warnings)
				}
				kept := []string{}
				if strings.HasSuffix(test.call, "after first c_1:a") {
					kept = append(kept, "old", "theirs")
				}
				b.accounts(kept...)
			})
		})
	}
}

// Two files at the source have the same name for the target. If the first one stays there because the
// target has a newer one, the second one is not compared with that.
func TestSkippedFileKeepsItsName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, v := b.files.servers[here], b.files.servers[there]
		source.exact, v.timeStep, v.names.IgnoreCase = true, time.Second, true
		source.putAt("d/README", "older", time.Unix(4000, 0))
		source.putAt("d/readme", "another file", time.Unix(6000, 0))
		v.putAt("d/README", "newer", time.Unix(5000, 0))
		tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "d")).ID)
		if got := b.reasons(tr.ID, wire.ItemSkipped)["d/readme"]; !strings.Contains(got, "another file of this transfer") || b.outside(there)["d/README"] != "newer" {
			t.Errorf("got %q, %v", got, b.outside(there))
		}
	})
}

// A file that the target has in another spelling is no new name, also if nothing is copied.
func TestUnchangedInAnotherSpelling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.timeStep, v.names.IgnoreCase = time.Second, true
		b.files.servers[here].putAt("Readme", "x", time.Unix(5000, 0))
		v.putAt("README", "x", time.Unix(5000, 0))
		tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "Readme")).ID)
		if tr.Files != (wire.FileCounts{Unchanged: 1}) || len(tr.Warnings) != 0 {
			t.Errorf("got %+v, %q", tr.Files, tr.Warnings)
		}
	})
}

// The source can change during the copy, and then the new one is compared.
func TestUpdateOfAChangingSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, v := b.files.servers[here], b.files.servers[there]
		v.timeStep = time.Second
		source.putAt("a", "new", time.Unix(9000, 0))
		v.putAt("a", "old", time.Unix(5000, 0))
		b.once("upload c_1:a", func() { source.putAt("a", "from a backup", time.Unix(4000, 0)) })
		tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemSkipped || b.outside(there)["a"] != "old" {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		b.accounts("old")
	})
}

// A program saves a file twice in one second, with the same size, and an update reads it in between. A target that keeps
// only whole seconds shows the same time for both, so the copy would count as unchanged for ever.
func TestFileThatIsSavedTwiceInASecond(t *testing.T) {
	const ms = time.Millisecond
	for _, test := range []struct {
		name          string
		step, own     time.Duration // of the target and of the source
		age           time.Duration // of the first version when it is read
		again         time.Duration // when it is saved again after that, or 0
		uploads       int           // of the first copy
		first, second string        // what the target has after the first copy and after the next one
	}{
		{"in the same second", time.Second, 1, 100 * ms, 100 * ms, 2, "two", "two"},
		{"in the same two seconds", 2 * time.Second, 1, 100 * ms, 1100 * ms, 2, "two", "two"},
		{"in the next second", time.Second, 1, 100 * ms, 950 * ms, 1, "one", "two"},
		{"never", time.Second, 1, 100 * ms, 0, 1, "one", "one"},
		{"in the same second, long after it was read", time.Second, 1, 100 * ms, 800 * ms, 2, "two", "two"},
		{"after a second", time.Second, 1, time.Second, 100 * ms, 1, "one", "two"},
		{"to a target that keeps more", 100, 1, 100 * ms, 100 * ms, 1, "one", "two"},
		{"from a server that shows whole seconds", 1, time.Second, 100 * ms, 100 * ms, 2, "two", "two"},
		{"never, from such a server", 1, time.Second, 100 * ms, 0, 2, "one", "one"}, // nobody can tell
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				source, target := b.files.servers[here], b.files.servers[there]
				target.timeStep = test.step
				save := func(text string) { source.putAt("a", text, time.Now().Truncate(test.own)) }
				time.Sleep(20*ms + 7)
				save("one")
				time.Sleep(test.age)
				isSaved := false
				b.files.before("after upload c_1:a", func() error {
					if !isSaved && test.again > 0 {
						isSaved = true
						time.AfterFunc(test.again, func() { b.files.set(func() { save("two") }) })
					}
					return nil
				})
				begin := time.Now()
				tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
				if got := b.outside(there)["a"]; got != test.first || b.files.count("upload") != test.uploads || tr.Files.Done != 1 {
					t.Errorf("it is %q after %d uploads; %+v", got, b.files.count("upload"), tr.Files)
				}
				if took := time.Since(begin); test.uploads == 1 && took > test.step+100*ms {
					t.Errorf("it took %s", took)
				}
				time.Sleep(time.Minute)
				b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
				if got := b.outside(there)["a"]; got != test.second {
					t.Errorf("the next copy leaves %q", got)
				}
			})
		})
	}
}

// A program saves a file all the time. The copy is one of its versions, and that is no reason to fail.
func TestUpdateOfAFileThatIsAlwaysSaved(t *testing.T) {
	for _, own := range []time.Duration{1, time.Second} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			source := b.files.servers[here]
			b.files.servers[there].timeStep = time.Second
			n, isOver := 0, make(chan bool)
			save := func() {
				n++
				source.putAt("a", fmt.Sprintf("%05d", n), time.Now().Truncate(own))
			}
			save()
			go func() {
				for tick := time.NewTicker(130 * time.Millisecond); ; {
					select {
					case <-tick.C:
						b.files.set(save)
					case <-isOver:
						return
					}
				}
			}()
			for night := range 20 {
				time.Sleep(time.Duration(night*77) * time.Millisecond)
				if tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID); tr.Files.Failed != 0 || tr.Files.Skipped != 0 {
					t.Errorf("%s, night %d: %+v, %q", own, night, tr.Files, b.reasons(tr.ID, wire.ItemFailed))
				}
			}
			isOver <- true
			time.Sleep(time.Minute)
			b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
			if got := b.outside(there)["a"]; got != source.files["a"].text {
				t.Errorf("%s: the target has %s, and the source %s", own, got, source.files["a"].text)
			}
		})
	}
}

// Each time that a file is copied once more, the copy before that was good. So it costs none of the attempts, which are for
// a bad line.
func TestSecondLookCostsNoAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		b.files.servers[there].timeStep = time.Second
		time.Sleep(time.Millisecond)
		mtime, n := time.Now(), 0
		source.putAt("a", "0", mtime)
		b.files.before("after upload c_1:a", func() error {
			if n++; n > 2 && n < 5 {
				return errBadLuck
			}
			b.files.set(func() { source.putAt("a", fmt.Sprint(n), mtime.Add(time.Duration(n))) })
			return nil
		})
		tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemDone || it.Attempts != 2 || n != 5 || b.outside(there)["a"] != "2" {
			t.Errorf("after %d uploads: %+v, %+v, %v", n, it, it.Error, b.outside(there))
		}
	})
}

// After the last attempt, the next error would be the end. So that copy counts as it is.
func TestNoSecondLookAfterTheLastAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		b.files.servers[there].timeStep = time.Second
		mtime, n := time.Now().Add(retryPauses[0]+retryPauses[1]), 0 // the clock of the source is wrong
		source.putAt("a", "0", mtime)
		b.files.before("after upload c_1:a", func() error {
			if n++; n != 3 {
				return errBadLuck
			}
			b.files.set(func() { source.putAt("a", fmt.Sprint(n), mtime.Add(1)) })
			return nil
		})
		if tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID); tr.Files.Done != 1 || n != 3 {
			t.Errorf("after %d uploads: %+v, %v", n, tr.Files, b.reasons(tr.ID, wire.ItemFailed))
		}
	})
}

// However often the second look finds another version, there is an end to it.
func TestSecondLookEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		b.files.servers[there].timeStep = time.Second
		time.Sleep(time.Millisecond)
		mtime, n := time.Now(), 0
		source.putAt("a", "0", mtime)
		b.files.before("after upload c_1:a", func() error {
			n++
			b.files.set(func() { source.putAt("a", fmt.Sprint(n), mtime.Add(time.Duration(n))) })
			return nil
		})
		tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
		if tr.Files.Done != 1 || n != 3 || b.outside(there)["a"] != "2" {
			t.Errorf("after %d uploads: %+v, %v", n, tr.Files, b.outside(there))
		}
	})
}

// Nobody waits for files that are older, and nobody asks for them once more. If the source is away by then, the copy
// counts all the same.
func TestSecondLookAtNewFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		b.files.servers[there].timeStep = time.Second
		for i := range 40 {
			source.putAt(fmt.Sprint("d/", i), "text", time.Now().Add(-longestStep))
		}
		begin := time.Now()
		b.finish(b.create(wire.Update, at(there, ""), at(here, "d")).ID)
		if took, looks := time.Since(begin), b.files.count("stat"); took >= time.Second || looks != 0 {
			t.Errorf("it took %s, with %d more looks", took, looks)
		}
		for i := range 40 { // the first ones wait, and by then the others are old enough
			source.putAt(fmt.Sprint("d/", i), "texts", time.Now().Add(-1))
		}
		begin = time.Now()
		if tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "d")).ID); tr.Files.Replaced != 40 {
			t.Errorf("got %+v", tr.Files)
		}
		if took, looks := time.Since(begin), b.files.count("stat"); took >= 2*time.Second || looks > workers {
			t.Errorf("it took %s, with %d more looks", took, looks)
		}
		source.putAt("e", "text", time.Now().Add(-1))
		b.files.before("stat", func() error { return errUnreachable })
		if tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "e")).ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr.Files)
		}
	})
}

// A copy cannot have such a time. It gets another one, and must not be replaced again every night.
func TestUpdateOfFilesFromTheFarFuture(t *testing.T) {
	for _, step := range []time.Duration{1, 100, time.Second} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			source, target := b.files.servers[here], b.files.servers[there]
			target.timeStep = step
			source.putAt("d/new", "text", time.Date(2300, 1, 1, 0, 0, 0, 5, time.UTC))
			source.putAt("d/old", "text", time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC))
			target.putAt("d/old", "another", time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
			for night := range 3 {
				tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "d")).ID)
				if tr.Files.Replaced != 0 || tr.Files.Skipped != 1 || tr.Files.Unchanged != int64(min(night, 1)) {
					t.Errorf("night %d: %+v", night, tr.Files)
				}
				if reason := b.reasons(tr.ID, wire.ItemSkipped)["d/old"]; !strings.Contains(reason, "cannot keep the time of the file here (2500-01-01") {
					t.Errorf("got %s", reason)
				}
			}
		})
	}
}

// A target that does not keep the times of files, or takes no file to find that out, gets no update of the
// files that it has. New ones are copied.
func TestUpdateWithoutTimes(t *testing.T) {
	for name, change := range map[string]func(b *bench, v *server){
		"times of the upload": func(b *bench, v *server) { v.timeStep = 0 },
		"no marker":           func(b *bench, v *server) { v.noMark = true },
		"an object store":     func(b *bench, v *server) { v.names.VirtualFolders, v.direct = true, true },
		"no answer about it":  func(b *bench, v *server) { b.files.failing("times", 100, errBadLuck) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.timeStep = time.Second
				b.files.servers[here].putAt("d/a", "new", time.Unix(9000, 0))
				b.files.servers[here].putAt("d/n", "new n", time.Unix(9000, 0))
				v.putAt("d/a", "old", time.Unix(5000, 0))
				change(b, v)
				tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "d")).ID)
				if tr.Files != (wire.FileCounts{Total: 2, Done: 1, Skipped: 1}) || !slices.Contains(tr.Warnings, noUpdate) {
					t.Errorf("got %+v, %q", tr.Files, tr.Warnings)
				}
				if got := b.reasons(tr.ID, wire.ItemSkipped)["d/a"]; !strings.Contains(got, "nobody can tell") {
					t.Errorf("the reason is %q", got)
				}
				if got := b.outside(there); !maps.Equal(got, map[string]string{"d/a": "old", "d/n": "new n"}) {
					t.Errorf("got %v", got)
				}
			})
		})
	}
}

// How the target keeps the times is known before the first folder is read. An answer that gets lost is no
// reason to do without.
func TestTimesComeFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.timeStep = time.Second
		b.files.servers[here].putAt("d/a", "new", time.Unix(9000, 0))
		v.putAt("a", "old", time.Unix(5000, 0))
		b.files.errorsAt("times", errBadLuck, errUnreachable)
		tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "d/a")).ID)
		if tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) || len(tr.Warnings) != 0 {
			t.Errorf("got %+v, %q", tr.Files, tr.Warnings)
		}
		calls := b.files.calls
		known := slices.Index(calls, "times c_1:marker")
		read := slices.Index(calls, "list local:d")
		if known < 0 || read < known {
			t.Errorf("the calls were %q", calls)
		}
		if n := b.files.count("mark"); n != 1 {
			t.Errorf("%d markers", n)
		}
		// To read all folders can take hours. So somebody looks at the target again before something goes
		// there.
		if next := calls[read+1]; next != "has c_1:marker" {
			t.Errorf("after the last folder comes %s", next)
		}
	})
}

// Everything in a wrong target fails, as with every other rule.
func TestUpdateToAWrongTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 5 {
			b.files.servers[here].put(fmt.Sprint(i), "x")
		}
		b.files.servers[there].put("file", "x")
		var sources []wire.Location
		for i := range 5 {
			sources = append(sources, at(here, fmt.Sprint(i)))
		}
		for path, want := range map[string]wire.Code{"nothing": wire.CodePathNotFound, "file": wire.CodeNotAFolder} {
			tr := b.finish(b.create(wire.Update, at(there, path), sources...).ID)
			if tr.Files.Failed != 5 {
				t.Errorf("%s: %+v", path, tr.Files)
			}
			for _, it := range b.items(tr.ID, wire.ItemFailed) {
				if it.Error.Code != want {
					t.Errorf("%s: %+v", path, it.Error)
				}
			}
		}
		if n := b.files.count(""); n > 100 {
			t.Errorf("%d calls", n)
		}
	})
}

// The target folder appears right after somebody has looked for it. Nothing is decided before the engine
// knows how it keeps the times.
func TestTargetOfAnUpdateAppears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.timeStep = time.Second
		b.files.servers[here].putAt("a", "new", time.Unix(9000, 0))
		b.once("list c_1:t", func() { v.putAt("t/a", "old", time.Unix(5000, 0)) })
		tr := b.finish(b.create(wire.Update, at(there, "t"), at(here, "a")).ID)
		if tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) || len(tr.Warnings) != 0 {
			t.Errorf("got %+v, %q, %q", tr.Files, tr.Warnings, b.reasons(tr.ID, wire.ItemSkipped))
		}
	})
}

// The rows of unchanged files are needed only to read their folder again. All others go when the transfer
// ends, also if a file has failed: a nightly copy with one that nobody may read would leave all of them there
// every night.
func TestRowsOfUnchangedFiles(t *testing.T) {
	for _, test := range []struct {
		name   string
		spoil  func(b *bench) // what goes wrong, until the user tries again
		left   int            // rows of unchanged files after the end
		failed int64
	}{
		{"a file", func(b *bench) { b.files.before("put c_1:d/new", func() error { return errBadLuck }) }, 0, 1},
		{"a folder that cannot be read", func(b *bench) { b.files.before("list local:d/e", func() error { return errBadLuck }) }, 0, 1},
		{"a folder that was read in part", func(b *bench) { b.files.servers[here].hidden["d/f"] = "a name is no text" }, 10, 1},
		{"a chosen file", func(b *bench) { b.files.before("stat local:chosen", func() error { return errBadLuck }) }, 1, 1},
		{"cancelled", func(b *bench) { b.files.before("put c_1:d/new", func() error { return errBadLuck }) }, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				source, v := b.files.servers[here], b.files.servers[there]
				v.timeStep = time.Second
				paths := []string{"x"}
				for i := range 10 {
					paths = append(paths, fmt.Sprint("d/", i), fmt.Sprint("d/f/", i))
				}
				for _, path := range paths {
					source.putAt(path, "x", time.Unix(5000, 0))
					v.putAt(path, "x", time.Unix(5000, 0))
				}
				source.putAt("d/new", "x", time.Unix(5000, 0))
				source.putAt("d/e/new", "x", time.Unix(5000, 0))
				source.putAt("chosen", "x", time.Unix(5000, 0))
				if test.name == "a chosen file" {
					delete(source.files, "chosen")
				}
				test.spoil(b)
				tr := b.create(wire.Update, at(there, ""), at(here, "d"), at(here, "x"), at(here, "chosen"))
				left := func() int { return b.count("SELECT count(*) FROM items WHERE state = 'unchanged'") }
				if test.name == "cancelled" {
					time.Sleep(time.Second)
					if n := left(); n != 21 {
						t.Errorf("%d rows while it works", n)
					}
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
				} else {
					tr = b.finish(tr.ID)
				}
				if tr = b.get(tr.ID); left() != test.left || tr.Files.Unchanged != 21 || tr.Files.Failed != test.failed {
					t.Errorf("%d rows, %+v, %+v", left(), tr.Files, b.reasons(tr.ID, wire.ItemFailed))
				}
				if n := len(b.items(tr.ID, "")); n != int(tr.Files.Total) { // the list of files leaves them out
					t.Errorf("%d files are in the list", n)
				}
				if test.name == "cancelled" {
					return
				}
				b.files.set(func() { b.files.hook = nil; clear(source.hidden); source.putAt("chosen", "x", time.Unix(5000, 0)) })
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if tr = b.finish(tr.ID); left() != 0 || tr.Files != (wire.FileCounts{Total: 3, Done: 3, Unchanged: 21}) {
					t.Errorf("tried again: %d rows, %+v, %+v", left(), tr.Files, b.reasons(tr.ID, wire.ItemFailed))
				}
			})
		})
	}
}

// The content of a folder can be in the place of another one, or right in the target folder. If it was read
// only in part, nothing in it is counted twice when the user tries again.
func TestRowsOfAFolderReadInPart(t *testing.T) {
	for name, test := range map[string]struct {
		hidden  string // the folder that is read in part
		sources []wire.Location
		prefix  string // of the copies
	}{
		"merged into another one": {"two/d", []wire.Location{at(here, "one/d"), at(here, "two/d")}, "d/"},
		"everything":              {"", []wire.Location{at(here, "")}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				source, v := b.files.servers[here], b.files.servers[there]
				v.timeStep = time.Second
				folder := strings.TrimPrefix(test.hidden+"/", "/")
				for i := range 5 {
					source.putAt(fmt.Sprint(folder, i), "x", time.Unix(5000, 0))
					v.putAt(fmt.Sprint(test.prefix, i), "x", time.Unix(5000, 0))
				}
				if test.hidden != "" {
					source.putAt("one/d/other", "x", time.Unix(5000, 0))
				}
				source.hidden[test.hidden] = "a name is no text"
				tr := b.finish(b.create(wire.Update, at(there, ""), test.sources...).ID)
				if tr.Files.Unchanged != 5 || tr.Files.Failed != 1 {
					t.Errorf("got %+v", tr.Files)
				}
				b.files.set(func() { clear(source.hidden) })
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if tr = b.finish(tr.ID); tr.Files.Unchanged != 5 || tr.Files.Failed != 0 || b.count("SELECT count(*) FROM items WHERE state = 'unchanged'") != 0 {
					t.Errorf("tried again: %+v", tr.Files)
				}
			})
		})
	}
}

// A folder in the target folder is on another disk, which keeps the times less exactly. Nothing that has not
// changed is copied again. If nobody can find out how that disk keeps the times, what exists there stays.
func TestDiskInTheTarget(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(b *bench, v *server)
		second wire.FileCounts // the second night, after one file was edited
	}{
		{"two seconds", func(b *bench, v *server) {}, wire.FileCounts{Total: 1, Done: 1, Replaced: 1, Unchanged: 11}},
		{"no answer at first", func(b *bench, v *server) { b.files.errorsAt("times c_1:usb/d/stick", errUnreachable) }, wire.FileCounts{Total: 1, Done: 1, Replaced: 1, Unchanged: 11}},
		{"one bad answer", func(b *bench, v *server) { b.files.failing("times c_1:usb/d/stick", 1, errBadLuck) }, wire.FileCounts{Total: 1, Done: 1, Replaced: 1, Unchanged: 11}},
		{"no marker at first", func(b *bench, v *server) { b.files.failing("mark c_1:usb/d/stick", 1, errBadLuck) }, wire.FileCounts{Total: 1, Done: 1, Replaced: 1, Unchanged: 11}},
		{"no times", func(b *bench, v *server) { v.stickStep = 0 }, wire.FileCounts{Total: 8, Skipped: 8, Unchanged: 4}},
		{"no answer", func(b *bench, v *server) { b.files.failing("times c_1:usb/d/stick", 100, errBadLuck) }, wire.FileCounts{Total: 8, Skipped: 8, Unchanged: 4}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				source, v := b.files.servers[here], b.mountDisk()
				v.timeStep, v.stick, v.stickStep = 1, "usb/d/stick", 2*time.Second
				v.put("usb/d/stick/e/", "")
				for i := range 4 {
					for _, folder := range []string{"d/", "d/stick/", "d/stick/e/"} {
						source.putAt(fmt.Sprint(folder, i), "text", time.Unix(5001, 123456789))
					}
				}
				night := func() wire.Transfer { return b.finish(b.create(wire.Update, at(there, "usb"), at(here, "d")).ID) }
				if tr := night(); tr.Files != (wire.FileCounts{Total: 12, Done: 12}) {
					t.Errorf("the first night: %+v", tr.Files)
				}
				if tr := night(); tr.Files != (wire.FileCounts{Unchanged: 12}) || b.files.count("times c_1:usb/d/stick") != 2 {
					t.Errorf("nothing has changed: %+v after %d questions", tr.Files, b.files.count("times c_1:usb/d/stick"))
				}
				source.putAt("d/stick/e/1", "TEXT", time.Unix(5003, 123456789))
				test.change(b, v)
				tr := night()
				if tr.Files != test.second {
					t.Errorf("after an edit: %+v, %q", tr.Files, b.reasons(tr.ID, wire.ItemSkipped))
				}
				for path, reason := range b.reasons(tr.ID, wire.ItemSkipped) {
					if !strings.Contains(reason, "nobody can tell") {
						t.Errorf("%s: %s", path, reason)
					}
				}
				b.accounts("text")
				if left := v.marker(); left != "" {
					t.Errorf("%s is left", left)
				}
			})
		})
	}
}

// The engine crashes after it has read the folders, and looks at the times of the other disk once more before
// it replaces something there.
func TestDiskInTheTargetAfterACrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, v := b.files.servers[here], b.mountDisk()
		v.timeStep, v.stick, v.stickStep = 1, "usb/stick", 2*time.Second
		source.putAt("stick/a", "new", time.Unix(5003, 5))
		source.putAt("stick/b", "new", time.Unix(5003, 5))
		v.putAt("usb/stick/a", "old", time.Unix(5000, 0))
		v.putAt("usb/stick/b", "old", time.Unix(5000, 0))
		b.files.waiting("look c_1:usb/stick/b") // so nothing has become of it before the crash
		crashed := make(chan bool, 1)
		b.once("look c_1:usb/stick/a", func() {
			b.files.dead = true
			crashed <- true
		})
		tr := b.create(wire.Update, at(there, "usb"), at(here, "stick"))
		<-crashed
		b.prepare = func() { // somebody else has copied it meanwhile
			b.files.set(func() { v.putAt("usb/stick/b", "new", time.Unix(5002, 0)) })
		}
		b.crash()
		if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1, Unchanged: 1}) {
			t.Errorf("got %+v, %q", tr.Files, b.reasons(tr.ID, wire.ItemSkipped))
		}
		b.accounts("old")
	})
}

// The connection cannot say how it compares names. That costs attempts and comes to an end, also before
// the first folder is read, and after a restart in the middle of a copy.
func TestRulesForNamesCannotBeRead(t *testing.T) {
	for _, rule := range []string{wire.KeepBoth, wire.Replace, wire.Update} {
		for _, restart := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[here].put("a", "new")
				b.files.servers[there].timeStep = 1
				crashed := make(chan bool, 1)
				if restart {
					b.once("upload", func() {
						b.files.dead = true
						crashed <- true
					})
				}
				fail := func() { b.files.failing("names", 1000, errBadLuck) }
				if !restart {
					fail()
				}
				tr := b.create(rule, at(there, ""), at(here, "a"))
				if restart {
					<-crashed
					b.prepare = fail
					b.crash()
				}
				tr = b.finish(tr.ID)
				if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodeRemoteError {
					t.Errorf("%s, restart %v: %+v, %+v", rule, restart, it, it.Error)
				}
				if n := b.files.count("names"); n > 10 {
					t.Errorf("%s, restart %v: %d questions", rule, restart, n)
				}
			})
		}
	}
}

// Every night the same copy, with two sources that have the same name. Nothing piles up, and the two do not
// take turns.
func TestNightlyCopies(t *testing.T) {
	for _, rule := range []string{wire.Update, wire.Replace} {
		for _, ignoreCase := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s ignoreCase=%v", rule, ignoreCase), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					source, v := b.files.servers[here], b.files.servers[there]
					source.exact, v.timeStep, v.names.IgnoreCase = true, time.Second, ignoreCase
					source.putAt("one/x", "first", time.Unix(5000, 0))
					source.putAt("two/x", "second", time.Unix(6000, 0))
					source.putAt("d/Makefile", "large", time.Unix(5000, 0))
					source.putAt("d/makefile", "small", time.Unix(6000, 0))
					want := map[string]string{"x": "first", "d/Makefile": "large", "d/makefile": "small"}
					if ignoreCase {
						delete(want, "d/makefile")
					}
					for night := range 5 {
						tr := b.finish(b.create(rule, at(there, ""), at(here, "one/x"), at(here, "two/x"), at(here, "d")).ID)
						if got := b.outside(there); !maps.Equal(got, want) {
							t.Errorf("night %d: %v", night, got)
						}
						if n := int64(5 - len(want) - 1); tr.Files.Skipped != n || len(tr.Warnings) != 0 {
							t.Errorf("night %d: %+v, %q", night, tr.Files, tr.Warnings)
						}
						if rule == wire.Update && night > 0 && (tr.Files.Unchanged != int64(len(want)) || tr.Files.Done != 0) {
							t.Errorf("night %d: %+v", night, tr.Files)
						}
					}
				})
			})
		}
	}
}

// A file is copied every night, and one day another one is beside it whose name the target takes for the same,
// or which is only written in another way. The first one keeps its copy, and the new one is left out.
func TestNewNameBesideTheOld(t *testing.T) {
	for _, names := range [][2]string{{"config", "Config"}, {"r\u00e9sum\u00e9", "re\u0301sume\u0301"}} {
		for _, rule := range []string{wire.Update, wire.Replace} {
			for _, how := range []string{"files in a folder", "chosen files", "chosen files of two folders", "folders", "chosen folders"} {
				t.Run(fmt.Sprintf("%s %+q %s", rule, names[1], how), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						b := newBench(t)
						source, v := b.files.servers[here], b.files.servers[there]
						source.exact, v.timeStep = true, time.Second
						// The server tells the two forms of an é apart, but nobody relies on that.
						v.names.IgnoreCase, v.exact = names[0] == "config", names[0] != "config"
						old, added := "d/"+names[0], "d/"+names[1]
						sources := []wire.Location{at(here, "d")}
						switch how {
						case "chosen files", "chosen folders":
							sources = []wire.Location{at(here, added), at(here, old)}
						case "chosen files of two folders":
							added = "a/" + names[1]
							sources = []wire.Location{at(here, added), at(here, old)}
						}
						if strings.HasSuffix(how, "folders") && how != "chosen files of two folders" {
							old, added = old+"/x", added+"/x"
						}
						source.putAt(old, "precious", time.Unix(5000, 0))
						b.finish(b.create(rule, at(there, ""), sources[len(sources)-1]).ID)
						copied := slices.Collect(maps.Keys(b.outside(there)))
						if len(copied) != 1 {
							t.Fatalf("got %q", copied)
						}
						source.putAt(added, "another", time.Unix(6000, 0))
						for night, text := range []string{"precious", "precious", "edited"} {
							if text == "edited" {
								source.putAt(old, text, time.Unix(7000, 0))
							}
							tr := b.finish(b.create(rule, at(there, ""), sources...).ID)
							if got := b.outside(there); !maps.Equal(got, map[string]string{copied[0]: text}) {
								t.Errorf("night %d: %+q", night, got)
							}
							if got := b.reasons(tr.ID, wire.ItemSkipped); len(got) != 1 || !strings.HasPrefix(got[added], "another file of this transfer") || tr.Files.Failed != 0 {
								t.Errorf("night %d: %+v, %+q", night, tr.Files, got)
							}
						}
						b.accounts()
					})
				})
			}
		}
	}
}

// Two sources have the same name. Which of them gets it does not depend on a request that fails: the
// second one waits for the first, and does not take its place if that cannot be read at all.
func TestFirstSourceComesFirst(t *testing.T) {
	for _, rule := range []string{wire.Update, wire.Replace} {
		for _, kind := range []string{"file", "folder", "root"} { // of a connection
			for _, test := range []struct {
				name   string
				spoil  func(b *bench, folder string)
				want   string
				failed int64
			}{
				{"an error", func(b *bench, folder string) { b.files.failing("list local:"+folder, 1, errBadLuck) }, "first", 0},
				{"two errors", func(b *bench, folder string) { b.files.failing("list local:"+folder, 2, errBadLuck) }, "first", 0},
				{"no connection", func(b *bench, folder string) { b.files.failing("list local:"+folder, 1, errUnreachable) }, "first", 0},
				{"it cannot be read", func(b *bench, folder string) { b.files.failing("list local:"+folder, 3, errBadLuck) }, "first", 2},
				{"it is read in part", func(b *bench, folder string) { b.files.servers[here].hidden[folder] = "a name is no text" }, "first", 1},
				{"it is not there any more", func(b *bench, folder string) {
					b.files.set(func() { b.files.servers[here].rename("one", "elsewhere") })
				}, "second", 1},
			} {
				if kind == "root" && test.want == "second" || kind == "file" && test.name == "it is read in part" {
					continue // it is always there, and a file is found all the same
				}
				t.Run(fmt.Sprintf("%s %s %s", rule, kind, test.name), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						b := newBench(t, here, there, "c_2")
						b.files.servers[there].timeStep = time.Second
						folder, first, second := "one/x", "one/x/f", "two/x/f"
						if kind == "root" {
							folder, first, second = "", "f", "f"
						}
						b.files.servers[here].putAt(first, "first", time.Unix(5000, 0))
						b.files.servers["c_2"].putAt(second, "second", time.Unix(6000, 0))
						sources, target := []wire.Location{at(here, first), at("c_2", second)}, "f"
						switch kind {
						case "folder":
							sources, target = []wire.Location{at(here, "one/x"), at("c_2", "two/x")}, "x/f"
						case "root":
							sources = []wire.Location{at(here, ""), at("c_2", "")}
						}
						copied := func() string { return b.outside(there)[target] }
						b.finish(b.create(rule, at(there, ""), sources...).ID)
						if got := copied(); got != "first" {
							t.Fatalf("it has %q", got)
						}
						test.spoil(b, folder)
						tr := b.finish(b.create(rule, at(there, ""), sources...).ID)
						if got := copied(); got != test.want || tr.Files.Failed != test.failed {
							t.Errorf("it has %q; %+v, %q", got, tr.Files, b.reasons(tr.ID, wire.ItemFailed))
						}
						if test.failed == 2 { // both can be tried again
							if _, err := b.Retry(t.Context(), tr.ID); err != nil {
								t.Fatal(err)
							}
							if tr = b.finish(tr.ID); copied() != "first" || tr.Files.Failed != 0 || tr.Files.Skipped != 1 {
								t.Errorf("tried again: %q, %+v", copied(), tr.Files)
							}
						}
						b.accounts()
					})
				})
			}
		}
	}
}

// Three folders have the same name, and only the last two have the same file. The third one waits for the second,
// also if the first was read long ago.
func TestSecondOfThreeFolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, there, "c_2")
		b.files.servers[here].put("one/x/a", "first")
		b.files.servers["c_2"].put("two/x/f", "second")
		b.files.servers[here].put("three/x/f", "third")
		for night := range 3 {
			if night == 1 {
				b.files.errorsAt("list c_2:two/x", errBadLuck)
			}
			tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "one/x"), at("c_2", "two/x"), at(here, "three/x")).ID)
			if got := b.outside(there); !maps.Equal(got, map[string]string{"x/a": "first", "x/f": "second"}) || tr.Files.Skipped != 1 {
				t.Errorf("night %d: %v, %+v", night, got, tr.Files)
			}
		}
	})
}

// Everything in a connection was chosen, and a file beside that. The file always comes first, also if its folder
// cannot be read at once.
func TestChosenFileComesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, there, "c_2")
		b.files.servers[here].put("f", "of all")
		b.files.servers["c_2"].put("d/f", "chosen")
		for night := range 3 {
			if night == 1 {
				b.files.failing("list c_2:d", 1, errBadLuck)
			}
			tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, ""), at("c_2", "d/f")).ID)
			if got := b.outside(there)["f"]; got != "chosen" || tr.Files.Skipped != 1 {
				t.Errorf("night %d: it has %q, %+v", night, got, tr.Files)
			}
		}
	})
}

// The folder of the chosen file cannot be read at all. Nobody knows whether that file has the name, so the one of all waits
// for the next try, and everything else goes.
func TestChosenFileThatCannotBeRead(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{{errBadLuck, "chosen"}, {wire.Errorf(wire.CodePathNotFound, "gone"), "of all"}} { // then it is certainly no file
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, here, there, "c_2")
			for _, name := range []string{"f", "g", "docs/a"} {
				b.files.servers[here].put(name, "of all")
			}
			b.files.servers["c_2"].put("d/f", "chosen")
			sources := []wire.Location{at(here, ""), at("c_2", "d/f")}
			b.finish(b.create(wire.Replace, at(there, ""), sources...).ID)
			b.files.servers[here].put("g", "newer")
			b.files.failing("list c_2:d", 3, test.err)
			tr := b.finish(b.create(wire.Replace, at(there, ""), sources...).ID)
			if got := b.outside(there); got["f"] != test.want || got["g"] != "newer" || got["docs/a"] != "of all" {
				t.Errorf("%v: got %v, %+v", test.err, got, tr.Files)
			}
			failed := b.reasons(tr.ID, wire.ItemFailed)
			if test.want != "chosen" {
				if len(failed) != 1 {
					t.Errorf("got %q", failed)
				}
				return
			}
			if len(failed) != 2 || failed[""] != `"d/f" goes to the same place and comes first, but it could not be read, so "`+names.OnThisComputer("f")+`" was left out` {
				t.Errorf("got %q", failed)
			}
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if tr = b.finish(tr.ID); b.outside(there)["f"] != "chosen" || tr.Files.Failed != 0 || tr.Files.Skipped != 1 {
				t.Errorf("tried again: %v, %+v, %q", b.outside(there), tr.Files, b.reasons(tr.ID, wire.ItemFailed))
			}
		})
	}
}

// The second of two folders with the same name cannot be read before the user tries again. A file of the first one keeps its
// name then too, although nothing had to be done for it.
func TestUnchangedFileKeepsItsName(t *testing.T) {
	for _, test := range []struct{ first, second, call, slash string }{
		{"d", "d", "list c_2:two/d", ""},
		{"d", "d", "list c_2:two", ""},
		{"Ä", "ä", "list c_2:two", ""},       // the target ignores case
		{"Ä", "A\u0308", "list c_2:two", ""}, // as macOS writes it
		{"AC／DC", "AC／DC", "list c_2:two", "‛／"},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, call := newBench(t, here, there, "c_2"), test.call
			b.files.servers[there].timeStep, b.files.servers[there].names = time.Second, Names{IgnoreCase: true, Slash: test.slash}
			b.files.servers[here].putAt("one/"+test.first+"/sub/a", "first", time.Unix(5000, 0))
			b.files.servers["c_2"].putAt("two/"+test.second+"/sub/a", "second", time.Unix(6000, 0))
			sources := []wire.Location{at(here, "one/"+test.first), at("c_2", "two/"+test.second)}
			b.finish(b.create(wire.Update, at(there, ""), sources...).ID)
			b.files.failing(call, 3, errBadLuck)
			tr := b.finish(b.create(wire.Update, at(there, ""), sources...).ID)
			if tr.Files.Failed != 1 {
				t.Errorf("%s: %+v", call, tr.Files)
			}
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if tr = b.finish(tr.ID); b.outside(there)[writeSlash(test.first, test.slash)+"/sub/a"] != "first" || tr.Files.Skipped != 1 {
				t.Errorf("%q, %s: %v, %+v", test.second, call, b.outside(there), tr.Files)
			}
		})
	}
}

// A link that leads back to the folder above it cannot be read before the user tries again. It is still not copied: that would
// be the whole folder once more, inside of itself.
func TestLinkThatLeadsBackAfterARetry(t *testing.T) {
	for _, rule := range []string{wire.KeepBoth, wire.Replace, wire.Update} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, here, there, "c_2")
			when := time.Unix(1_700_000_000, 0).UTC()
			source := b.files.servers["c_2"]
			b.files.servers[there].timeStep = time.Second
			for _, name := range []string{"a", "b"} {
				source.putAt("d/e/"+name, "x", time.Unix(5000, 0))
				if rule == wire.Update {
					b.files.servers[there].putAt("d/e/"+name, "x", time.Unix(5000, 0))
				}
			}
			source.links, source.folderTime = map[string]string{"d/e/link": "d/e"}, &when
			b.files.failing("list c_2:d/e/link", 3, errBadLuck)
			tr := b.finish(b.create(rule, at(there, ""), at("c_2", "d")).ID)
			if tr.Files.Failed != 1 {
				t.Errorf("%s: %+v", rule, tr.Files)
			}
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			tr = b.finish(tr.ID)
			if got := slices.Sorted(maps.Keys(b.outside(there))); !slices.Equal(got, []string{"d/e/a", "d/e/b"}) || tr.Files.Skipped != 1 {
				t.Errorf("%s: %q, %+v", rule, got, tr.Files)
			}
		})
	}
}

// The user asks for another try while the folder of all is being read. So the chosen file that has failed goes first again.
func TestChosenFileIsTriedAgainMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, there, "c_2")
		b.files.servers[here].put("f", "of all")
		b.files.servers["c_2"].put("d/f", "chosen")
		b.files.failing("list c_2:d", 3, errBadLuck)
		var tr wire.Transfer
		isAsked := false
		b.files.before("list local:", func() error {
			if !isAsked {
				isAsked = true
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Error(err)
				}
			}
			return nil
		})
		a := b.listen(0)
		tr = b.create(wire.Replace, at(there, ""), at(here, ""), at("c_2", "d/f"))
		if tr = b.finish(tr.ID); b.outside(there)["f"] != "chosen" || tr.Files.Failed != 0 || tr.Files.Skipped != 1 || !isAsked {
			t.Errorf("got %v, %+v, %q", b.outside(there), tr.Files, b.reasons(tr.ID, wire.ItemFailed))
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, seen := range a.changed {
			if seen.Reason != nil && seen.Reason.Code == wire.CodeInternal { // as if the database could not be read, which holds up all transfers
				t.Errorf("it waits: %+v", seen.Reason)
			}
		}
	})
}

// The server of the first source is away for hours. The last one waits, and that does not look like progress. One
// between the two that is not there changes nothing.
func TestLastSourceWaits(t *testing.T) {
	for _, asFolder := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, here, there, "c_2")
			first, second := b.files.servers["c_2"], b.files.servers[here]
			first.put("one/x/f", "first")
			second.put("two/x/f", "second")
			sources := []wire.Location{at("c_2", "one/x/f"), at(here, "gone/x/f"), at(here, "two/x/f")}
			if asFolder {
				sources = []wire.Location{at("c_2", "one/x"), at(here, "gone/x"), at(here, "two/x")}
			}
			b.files.failing("list c_2:one/x", 1, errUnreachable)
			b.once("list c_2:one/x", func() { first.down = errUnreachable })
			tr := b.create(wire.Replace, at(there, ""), sources...)
			time.Sleep(time.Minute)
			a, calls := b.listen(0), b.files.count("")
			time.Sleep(6 * time.Hour)
			a.mu.Lock()
			for _, seen := range a.changed {
				if seen.State != wire.TransferWaiting || seen.Reason.Code != wire.CodeRemoteUnreachable {
					t.Errorf("a try looks like progress: %+v", seen)
				}
			}
			a.mu.Unlock()
			if n := b.files.count(""); n-calls > 4*6*60/5+20 { // for one step every five minutes
				t.Errorf("%d calls in six hours", n-calls)
			}
			b.files.set(func() { first.down = nil })
			if tr = b.finish(tr.ID); tr.Files.Done != 1 || tr.Files.Skipped != 1 || tr.Files.Failed != 1 || !slices.Contains(slices.Collect(maps.Values(b.outside(there))), "first") {
				t.Errorf("got %+v, %v", tr.Files, b.outside(there))
			}
		})
	}
}
