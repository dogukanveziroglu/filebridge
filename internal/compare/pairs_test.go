package compare_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func fileAt(path string, p compare.Print) wire.Entry {
	e := wire.Entry{Name: path[strings.LastIndex(path, "/")+1:], Path: path, Kind: wire.File, Size: p.Size, Stamp: p.Stamp}
	if p.Time != nil {
		e.MTime = &p.Time.Time
	}
	return e
}

func folderAt(path string) wire.Entry {
	return wire.Entry{Name: path[strings.LastIndex(path, "/")+1:], Path: path, Kind: wire.Folder}
}

func whole(entries ...wire.Entry) *compare.Listed {
	return &compare.Listed{Entries: entries, Proves: true}
}

// remembered is a line about a file that was the same at both sides.
func remembered(p compare.Print) compare.Line {
	return compare.Line{Kind: wire.File, NameA: []byte("a"), A: p, B: p}
}

func rules(ignoreCase bool, patterns ...string) compare.Rules {
	leaveOut, err := compare.Patterns(patterns, false)
	if err != nil {
		panic(err)
	}
	return compare.Rules{Key: compare.Key(ignoreCase), LeaveOut: leaveOut, Folders: true}
}

func states(p compare.Pair) string {
	names := []string{"none", "known", "changed", "new", "gone", "absent", "unsure"}
	return names[p.A.State] + " " + names[p.B.State]
}

// The table of "What a list proves", for the name "a". B always has it as at the last run, or as something new.
func TestWhatAListProves(t *testing.T) {
	same, other := shows(1, 0), shows(2, 0)
	in := func(l compare.Listed, entries ...wire.Entry) *compare.Listed {
		l.Entries = entries
		return &l
	}
	for _, test := range []struct {
		name          string
		a             *compare.Listed
		with, without string // the states with a line, and without one
	}{
		{"is complete: a name that is missing is gone", whole(), "gone known", "none new"},
		{"is complete: the names that are there count", whole(fileAt("a", other)), "changed known", "new new"},
		{"is complete but for links that lead nowhere: is gone", in(compare.Listed{Proves: true, Unsure: map[string]string{"b": "dead"}}), "gone known", "none new"},
		{"is complete but for links that lead nowhere: the dead ones are unsure", in(compare.Listed{Proves: true, Unsure: map[string]string{"a": "dead"}}),
			"unsure known", "unsure new"},
		{"cannot be proven: is absent", in(compare.Listed{}), "absent known", "absent new"},
		{"cannot be proven: the names that are there count", in(compare.Listed{}, fileAt("a", same)), "known known", "new new"},
		{"certainly lacks something: is unsure", in(compare.Listed{Lost: "2 errors"}), "unsure known", "unsure new"},
		{"certainly lacks something, although it seems to prove everything", in(compare.Listed{Proves: true, Lost: "2 errors"}), "unsure known", "unsure new"},
		{"certainly lacks something: the names that are there count", in(compare.Listed{Lost: "2 errors"}, fileAt("a", same)), "known known", "new new"},
		{"cannot be read: everything in the folder is unsure", in(compare.Listed{Lost: "permission denied"}), "unsure known", "unsure new"},
		{"the side does not have the folder", nil, "gone known", "none new"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, hasLine := range []bool{true, false} {
				f, want := compare.Folder{A: test.a, B: whole(fileAt("a", same)), Rules: rules(false)}, test.without
				if hasLine {
					f.Lines, want = map[string]compare.Line{"a": remembered(same)}, test.with
				}
				found := false
				for p := range compare.Pairs(f) {
					if p.Key != "a" {
						continue
					}
					found = true
					if got := states(p); got != want {
						t.Errorf("with a line %v: got %q, want %q", hasLine, got, want)
					}
					if (p.Line != nil) != hasLine || (p.A.State == compare.Unsure) != (p.A.Why != "") || p.B.Entry == nil {
						t.Errorf("with a line %v: got %+v", hasLine, p)
					}
				}
				if !found {
					t.Error("the name has not come out")
				}
			}
		})
	}
}

// How a name comes out that both sides have, or had.
func TestPairs(t *testing.T) {
	same, other := shows(1, 0), shows(2, 0)
	lineOf := func(change func(l *compare.Line)) map[string]compare.Line {
		l := remembered(same)
		change(&l)
		return map[string]compare.Line{"a": l}
	}
	known := lineOf(func(*compare.Line) {})
	link, pipe := wire.Entry{Name: "a", Path: "a", Kind: wire.Link}, wire.Entry{Name: "a", Path: "a", Kind: wire.Special}
	foreign := wire.Entry{Name: "a", Path: "a", Kind: wire.Foreign}
	inStore := rules(false)
	inStore.Folders = false
	for _, test := range []struct {
		name string
		f    compare.Folder
		want string // "" if nothing comes out
	}{
		{"both as at the last run", compare.Folder{A: whole(fileAt("a", same)), B: whole(fileAt("a", same)), Lines: known}, "known known"},
		{"each side is compared with itself", compare.Folder{A: whole(fileAt("a", same)), B: whole(fileAt("a", other)),
			Lines: lineOf(func(l *compare.Line) { l.B = other })}, "known known"},
		{"a file has become a folder", compare.Folder{A: whole(folderAt("a")), B: whole(fileAt("a", same)), Lines: known}, "changed known"},
		{"a folder has become a file", compare.Folder{A: whole(fileAt("a", same)), B: whole(folderAt("a")),
			Lines: lineOf(func(l *compare.Line) { l.Kind = wire.Folder })}, "changed known"},
		{"gone at both sides", compare.Folder{A: whole(), B: whole(), Lines: known}, "gone gone"},
		{"a file that shows nothing to compare", compare.Folder{A: whole(fileAt("a", compare.Print{})), B: whole(fileAt("a", same)), Lines: known}, "unsure known"},
		{"a link of this computer: the link is there, so nothing is gone", compare.Folder{A: whole(link), B: whole(fileAt("a", same)), Lines: known}, "unsure known"},
		{"a special file", compare.Folder{A: whole(pipe), B: whole()}, "unsure none"},
		{"something of somebody else in an encrypted folder", compare.Folder{A: whole(), B: whole(foreign), Lines: known}, "none unsure,gone gone"},
		{"it takes the name of nothing of ours", compare.Folder{A: whole(fileAt("a", same)), B: whole(foreign, fileAt("a", same)), Lines: known}, "none unsure,known known"},
		{"a rule leaves it out as every other one", compare.Folder{A: whole(), B: whole(foreign), Rules: rules(false, "a")}, ""},
		{"a name that the other side cannot have", compare.Folder{A: &compare.Listed{Entries: []wire.Entry{fileAt("a", same)}, Proves: true,
			Unsure: map[string]string{"a": "NAS cannot have this name"}}, B: whole()}, "unsure none"},
		{"no rule leaves anything out", compare.Folder{A: whole(fileAt("a", same)), B: whole(), Rules: compare.Rules{Key: compare.Key(false)}}, "new none"},
		{"only A had it, and it is so", compare.Folder{A: whole(fileAt("a", same)), B: whole(),
			Lines: lineOf(func(l *compare.Line) { l.Left, l.OnlyA = true, true })}, "known none"},
		{"only A had it, and B has something now", compare.Folder{A: whole(fileAt("a", same)), B: whole(fileAt("a", same)),
			Lines: lineOf(func(l *compare.Line) { l.Left, l.OnlyA = true, true })}, "known new"},
		{"only B had it, and it is gone", compare.Folder{A: whole(), B: whole(),
			Lines: lineOf(func(l *compare.Line) { l.Left, l.OnlyB = true, true })}, "none gone"},
		{"another case, and nobody ignores it", compare.Folder{A: whole(fileAt("a", same)), B: whole(fileAt("A", same)), Rules: rules(false)}, "none new,new none"},
		{"another case, and one side ignores it", compare.Folder{A: whole(fileAt("a", same)), B: whole(fileAt("A", same)), Rules: rules(true)}, "new new"},
		{"é in two forms", compare.Folder{A: whole(fileAt("caf\u00e9", same)), B: whole(fileAt("cafe\u0301", same))}, "new new"},
		{"a rule leaves it out", compare.Folder{A: whole(fileAt("a", same)), B: whole(), Lines: known, Rules: rules(false, "a")}, ""},
		{"a rule leaves it out, and only the memory has it", compare.Folder{A: whole(), B: whole(), Lines: known, Rules: rules(false, "a")}, ""},
		{"a rule leaves it out deep in the sides", compare.Folder{Path: "x/y", A: whole(fileAt("r/x/y/a", same)), B: whole(), Rules: rules(false, "/x/y/a")}, ""},
		{"a rule leaves out a folder, and the other side has a file there",
			compare.Folder{A: whole(folderAt("a")), B: whole(fileAt("a", same)), Lines: known, Rules: rules(false, "a/")}, "unsure known"},
		{"an empty folder at one side", compare.Folder{A: whole(folderAt("a")), B: whole()}, "new none"},
		{"an object store has no folders: at one side", compare.Folder{A: whole(folderAt("a")), B: whole(), Rules: inStore}, "known none"},
		{"an object store has no folders: at both", compare.Folder{A: whole(folderAt("a")), B: whole(folderAt("a")), Rules: inStore}, "known known"},
		{"an object store has no folders: a line from before", compare.Folder{A: whole(folderAt("a")), B: whole(),
			Lines: lineOf(func(l *compare.Line) { l.Kind = wire.Folder }), Rules: inStore}, "known none"},
		{"an object store has no folders: absent", compare.Folder{A: whole(folderAt("a")), B: &compare.Listed{}, Rules: inStore}, "known absent"},
		{"an object store has no folders: a folder in the place of a file", compare.Folder{A: whole(folderAt("a")), B: whole(fileAt("a", same)), Lines: known,
			Rules: inStore}, "changed known"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.f.Rules.Key == nil {
				test.f.Rules = rules(false)
			}
			var got []string
			for p := range compare.Pairs(test.f) {
				got = append(got, states(p))
			}
			if got := strings.Join(got, ","); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

// "If a side has two names that are one entry, all of them are left alone at both sides, and shown."
func TestTwoNamesThatAreOne(t *testing.T) {
	same := shows(1, 0)
	for _, test := range []struct {
		name, first, second string
	}{
		{"another case", "Foo", "foo"},
		{"two forms of é", "cafe\u0301", "caf\u00e9"},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := compare.Key(true)(test.first)
			f := compare.Folder{
				A: whole(fileAt("x/"+test.second, same), fileAt("x/"+test.first, same)), B: whole(fileAt(test.first, same)), Rules: rules(true),
				Lines: map[string]compare.Line{key: remembered(same)},
			}
			for _, sides := range []string{"a", "b"} {
				for p := range compare.Pairs(f) {
					twice, once := p.A, p.B
					if sides == "b" {
						twice, once = p.B, p.A
					}
					if twice.State != compare.Unsure || len(twice.Others) != 1 || once.State != compare.Known {
						t.Fatalf("got %+v", p)
					}
					if string(twice.Entry.Path) != "x/"+test.first || string(twice.Others[0].Path) != "x/"+test.second {
						t.Errorf("got %q and %q", twice.Entry.Path, twice.Others[0].Path)
					}
					if want := fmt.Sprintf("%q and %q count as one name", test.first, test.second); twice.Why != want {
						t.Errorf("got %q", twice.Why)
					}
					for _, mode := range []wire.Mode{wire.ModeCopy, wire.ModeMirror, wire.ModeBoth, wire.ModeMerge} {
						if d := compare.Decide(mode, true, p, compare.Differs, compare.Times{}); d.Step != compare.StepNone || d.Group != compare.GroupLeft {
							t.Errorf("%s: %+v", mode, d)
						}
					}
				}
				f.A, f.B = f.B, f.A
			}
		})
	}
	t.Run("a file and a folder with one name in an object store", func(t *testing.T) {
		for p := range compare.Pairs(compare.Folder{A: whole(fileAt("a", same), folderAt("a")), B: whole(), Rules: rules(false)}) {
			if p.A.State != compare.Unsure || p.A.Why != `there are several things with the name "a"` {
				t.Errorf("got %+v", p)
			}
		}
	})
}

// "Every name of the three comes out once", also if nobody wants all of them.
func TestPairsComeOnce(t *testing.T) {
	var a, b []wire.Entry
	lines, want := map[string]compare.Line{}, []string{}
	for i := range 700 {
		name := fmt.Sprintf("%03d", i)
		if i%2 == 0 {
			a = append(a, fileAt(name, shows(1, time.Duration(i))))
		}
		if i%3 == 0 {
			b = append(b, fileAt(name, shows(1, time.Duration(i))))
		}
		if i%5 == 0 {
			lines[name] = remembered(shows(1, time.Duration(i)))
		}
		if i%2 == 0 || i%3 == 0 || i%5 == 0 {
			want = append(want, name)
		}
	}
	slices.Reverse(a)
	f := compare.Folder{A: whole(a...), B: whole(b...), Lines: lines, Rules: rules(false)}
	var got []string
	for p := range compare.Pairs(f) {
		got = append(got, p.Key)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %d names, want %d: %v", len(got), len(want), got)
	}
	for range compare.Pairs(f) {
		break
	}
}
