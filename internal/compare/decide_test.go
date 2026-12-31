package compare_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// is makes a side with a file, or without one if the state says so.
func is(s compare.State, p compare.Print) compare.Found {
	switch s {
	case compare.Known, compare.Changed, compare.New:
		return compare.Found{State: s, Entry: compare.Save(fileAt("a", p))}
	case compare.Unsure:
		return compare.Found{State: s, Entry: compare.Save(fileAt("a", p)), Why: "it is a symbolic link"}
	}
	return compare.Found{State: s}
}

func isFolder(s compare.State) compare.Found {
	f := is(s, compare.Print{})
	if f.Entry != nil {
		f.Entry = compare.Save(folderAt("a"))
	}
	return f
}

// text is a decision in short: the group, the step, the side that changes, and "asks".
func text(d compare.Decision) string {
	group := string(d.Group)
	if group == "" {
		group = "-"
	}
	s := group + " " + string(d.Step)
	if d.To != "" {
		s += " " + string(d.To)
	}
	if d.Asks {
		s += " asks"
	}
	return s
}

var (
	kept    = compare.Times{Kept: true, Step: time.Second}
	aLine   = remembered(shows(1, 0))
	early   = shows(1, 0)
	late    = shows(2, time.Hour)
	nothing = compare.Print{}
)

const (
	none    = compare.None
	known   = compare.Known
	changed = compare.Changed
	isNew   = compare.New
	gone    = compare.Gone
	absent  = compare.Absent
	unsure  = compare.Unsure
)

// The table of "One direction", and what is said below it.
func TestOneDirection(t *testing.T) {
	line := &aLine
	for _, test := range []struct {
		name         string
		a, b         compare.Found
		line         *compare.Line
		answer       compare.Answer
		times        compare.Times
		copy, mirror string
	}{
		{"there | not there, without a line", is(isNew, early), is(none, nothing), nil, compare.Unclear, kept, "new copy b", "new copy b"},
		{"there | absent, without a line", is(isNew, early), is(absent, nothing), nil, compare.Unclear, kept, "new copy b", "new copy b"},
		{"there | gone", is(known, early), is(gone, nothing), line, compare.Unclear, kept, "returns copy b", "returns copy b"},
		{"there | absent with a line", is(changed, early), is(absent, nothing), line, compare.Unclear, kept, "returns copy b", "returns copy b"},
		{"known | known", is(known, early), is(known, late), line, compare.Differs, kept, "- none", "- none"},
		{"changed | known", is(changed, late), is(known, early), line, compare.Differs, kept, "changed copy b", "changed copy b"},
		{"changed | known, and their times say that they are the same", is(changed, early), is(known, early), line, compare.Same, kept,
			"changed copy b", "changed copy b"},
		{"changed | known, with an earlier time", is(changed, early), is(known, late), line, compare.Differs, kept, "older copy b", "older copy b"},
		{"changed | known, with an earlier time that proves nothing", is(changed, early), is(known, late), line, compare.Differs, compare.Times{},
			"changed copy b", "changed copy b"},
		{"changed | changed; they differ", is(changed, late), is(changed, early), line, compare.Differs, kept, "other_changed copy b asks", "other_changed copy b asks"},
		{"changed | changed; they differ, and A is older", is(changed, early), is(changed, late), line, compare.Differs, kept, "older copy b asks", "older copy b asks"},
		{"known | changed", is(known, late), is(changed, early), line, compare.Differs, kept, "other_changed none", "other_changed copy b asks"},
		{"known | changed, and their times say that they are the same", is(known, early), is(changed, early), line, compare.Same, kept,
			"other_changed none", "other_changed copy b asks"},
		{"known | changed, and A is older", is(known, early), is(changed, late), line, compare.Differs, kept, "other_changed none", "older copy b asks"},
		{"there, without a line | there, and the same", is(isNew, early), is(isNew, early), nil, compare.Same, kept, "- remember", "- remember"},
		{"both have changed | there, and the same", is(changed, early), is(changed, early), line, compare.Same, kept, "- remember", "- remember"},
		{"there, without a line | nobody can tell", is(isNew, early), is(isNew, early), nil, compare.Unclear, kept, "unclear none", "unclear none"},
		{"both have changed | nobody can tell", is(changed, early), is(changed, early), line, compare.Unclear, kept, "unclear none", "unclear none"},
		{"there, without a line | they differ, and A is not older", is(isNew, late), is(isNew, early), nil, compare.Differs, kept, "changed copy b asks", "changed copy b asks"},
		{"there, without a line | they differ, and nobody knows which one is older", is(isNew, early), is(isNew, late), nil, compare.Differs, compare.Times{},
			"changed copy b asks", "changed copy b asks"},
		{"there, without a line | they differ, and A is older", is(isNew, early), is(isNew, late), nil, compare.Differs, kept, "older none", "older copy b asks"},
		{"there, without a line | A is older only by the shift of the clock", is(isNew, late), is(isNew, shows(1, 90*time.Minute)), nil, compare.Differs,
			compare.Times{Kept: true, Step: time.Second, Shift: time.Hour}, "changed copy b asks", "changed copy b asks"},
		{"gone | known", is(gone, nothing), is(known, early), line, compare.Unclear, kept, "gone none", "gone delete b"},
		{"not there | there without a line", is(none, nothing), is(isNew, early), nil, compare.Unclear, kept, "only_there none", "only_there delete b asks"},
		{"gone | changed", is(gone, nothing), is(changed, early), line, compare.Unclear, kept, "only_there none", "only_there delete b asks"},
		{"gone | gone", is(gone, nothing), is(gone, nothing), line, compare.Unclear, kept, "- forget", "- forget"},
		{"absent | gone", is(absent, nothing), is(gone, nothing), line, compare.Unclear, kept, "- forget", "- forget"},
		{"absent | absent", is(absent, nothing), is(absent, nothing), line, compare.Unclear, kept, "- forget", "- forget"},
		{"a file | a folder", is(changed, early), isFolder(known), line, compare.Unclear, kept, "kind none", "kind copy b"},
		{"a file | a folder, and that is new", is(known, early), isFolder(changed), line, compare.Unclear, kept, "kind none", "kind copy b asks"},
		{"a folder | a file, without a line", isFolder(isNew), is(isNew, early), nil, compare.Unclear, kept, "kind none", "kind copy b asks"},
		{"unsure at A", is(unsure, early), is(known, early), line, compare.Differs, kept, "left none", "left none"},
		{"unsure at B", is(changed, early), is(unsure, early), line, compare.Differs, kept, "left none", "left none"},
		{"unsure at A, and nothing at B", is(unsure, early), is(none, nothing), nil, compare.Unclear, kept, "left none", "left none"},
		{"absent at A, and there at B", is(absent, nothing), is(known, early), line, compare.Unclear, kept, "left none", "left none"},
		{"absent at A, and there at B without a line", is(absent, nothing), is(isNew, early), nil, compare.Unclear, kept, "left none", "left none"},
		{"a file without a size is copied if its time has changed", is(changed, withoutSize(late)), is(known, early), line, compare.Unclear, kept,
			"changed copy b", "changed copy b"},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := compare.Pair{Key: "a", Line: test.line, A: test.a, B: test.b}
			for mode, want := range map[wire.Mode]string{wire.ModeCopy: test.copy, wire.ModeMirror: test.mirror} {
				if got := text(compare.Decide(mode, false, p, test.answer, test.times)); got != want {
					t.Errorf("%s: got %q, want %q", mode, got, want)
				}
			}
		})
	}
}

// The table of "Both directions". Each row counts for A and B, and for B and A.
func TestBothDirections(t *testing.T) {
	line := &aLine
	for _, test := range []struct {
		name        string
		one, other  compare.Found
		line        *compare.Line
		answer      compare.Answer
		both, merge string // "1" is the side of one, and "2" the other one
	}{
		{"known | known", is(known, early), is(known, late), line, compare.Differs, "- none", "- none"},
		{"changed | known", is(changed, late), is(known, early), line, compare.Differs, "changed copy 2", "changed copy 2"},
		{"changed | known, and their times say that they are the same", is(changed, early), is(known, early), line, compare.Same, "changed copy 2", "changed copy 2"},
		{"changed | known, with an earlier time", is(changed, early), is(known, late), line, compare.Differs, "older copy 2", "older copy 2"},
		{"gone | known", is(gone, nothing), is(known, early), line, compare.Unclear, "gone delete 2", "returns copy 1"},
		{"gone | gone", is(gone, nothing), is(gone, nothing), line, compare.Unclear, "- forget", "- forget"},
		{"gone | absent", is(gone, nothing), is(absent, nothing), line, compare.Unclear, "- forget", "- forget"},
		{"changed | gone", is(changed, early), is(gone, nothing), line, compare.Unclear, "returns copy 2", "returns copy 2"},
		{"changed | absent", is(changed, early), is(absent, nothing), line, compare.Unclear, "returns copy 2", "returns copy 2"},
		{"changed | changed, the same", is(changed, late), is(changed, late), line, compare.Same, "- remember", "- remember"},
		{"changed | changed, they differ", is(changed, late), is(changed, early), line, compare.Differs, "conflict none", "conflict none"},
		{"no line, there | not there", is(isNew, early), is(none, nothing), nil, compare.Unclear, "new copy 2", "new copy 2"},
		{"no line, there | absent", is(isNew, early), is(absent, nothing), nil, compare.Unclear, "new copy 2", "new copy 2"},
		{"no line, there | there, the same", is(isNew, early), is(isNew, early), nil, compare.Same, "- remember", "- remember"},
		{"no line, there | there, they differ", is(isNew, early), is(isNew, late), nil, compare.Differs, "conflict none", "conflict none"},
		{"there; no line | there; nobody can tell", is(isNew, early), is(isNew, early), nil, compare.Unclear, "unclear none", "unclear none"},
		{"there; both have changed | there; nobody can tell", is(changed, early), is(changed, early), line, compare.Unclear, "unclear none", "unclear none"},
		{"has become a folder | the file as known", isFolder(changed), is(known, early), line, compare.Unclear, "kind copy 2", "conflict none"},
		{"has become a file | the folder as known", is(changed, early), isFolder(known), line, compare.Unclear, "kind copy 2", "conflict none"},
		{"has become a folder | anything else: the file has changed", isFolder(changed), is(changed, early), line, compare.Unclear, "conflict none", "conflict none"},
		{"has become a folder | anything else: no line", isFolder(isNew), is(isNew, early), nil, compare.Unclear, "conflict none", "conflict none"},
		{"unsure | changed", is(unsure, early), is(changed, late), line, compare.Differs, "left none", "left none"},
		{"unsure | gone", is(unsure, early), is(gone, nothing), line, compare.Unclear, "left none", "left none"},
		{"absent | known", is(absent, nothing), is(known, early), line, compare.Unclear, "left none", "left none"},
		{"a file without a size, new", is(isNew, withoutSize(early)), is(none, nothing), nil, compare.Unclear, "left none", "left none"},
		{"a file without a size, changed", is(changed, withoutSize(early)), is(known, early), line, compare.Differs, "left none", "left none"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for mode, want := range map[wire.Mode]string{wire.ModeBoth: test.both, wire.ModeMerge: test.merge} {
				for _, isTurned := range []bool{false, true} {
					p, side := compare.Pair{Key: "a", Line: test.line, A: test.one, B: test.other}, map[rune]rune{'1': 'a', '2': 'b'}
					if isTurned {
						p.A, p.B, side = p.B, p.A, map[rune]rune{'1': 'b', '2': 'a'}
					}
					want := mapped(want, side)
					if got := text(compare.Decide(mode, false, p, test.answer, kept)); got != want {
						t.Errorf("%s, turned %v: got %q, want %q", mode, isTurned, got, want)
					}
				}
			}
		})
	}
	t.Run("a conflict in a job that keeps both", func(t *testing.T) {
		p := compare.Pair{A: is(changed, late), B: is(changed, early), Line: line}
		if got := text(compare.Decide(wire.ModeMerge, true, p, compare.Differs, kept)); got != "conflict both" {
			t.Errorf("got %q", got)
		}
	})
}

func mapped(text string, to map[rune]rune) string {
	all := []rune(text)
	for i, r := range all {
		if other, found := to[r]; found {
			all[i] = other
		}
	}
	return string(all)
}

// The table of "The choices of an entry". The first one is what happens if nobody says anything.
func TestChoices(t *testing.T) {
	line, long := &aLine, shows(1, time.Hour)
	for _, test := range []struct {
		name     string
		mode     wire.Mode
		keepBoth bool
		p        compare.Pair
		answer   compare.Answer
		times    compare.Times
		want     []compare.Choice
	}{
		{"new", wire.ModeCopy, false, compare.Pair{A: is(isNew, early)}, compare.Unclear, kept, []compare.Choice{"do", "leave", "never"}},
		{"returns", wire.ModeBoth, false, compare.Pair{A: is(changed, early), B: is(gone, nothing), Line: line}, compare.Unclear, kept, []compare.Choice{"do", "leave", "never"}},
		{"changed", wire.ModeCopy, false, compare.Pair{A: is(changed, late), B: is(known, early), Line: line}, compare.Differs, kept, []compare.Choice{"do", "leave"}},
		{"changed, with a file of the same size at both sides", wire.ModeCopy, false, compare.Pair{A: is(changed, long), B: is(known, early), Line: line}, compare.Differs, kept,
			[]compare.Choice{"do", "leave", "read"}},
		{"gone", wire.ModeMirror, false, compare.Pair{A: is(gone, nothing), B: is(known, early), Line: line}, compare.Unclear, kept, []compare.Choice{"do", "leave"}},
		{"only_there", wire.ModeMirror, false, compare.Pair{B: is(isNew, early)}, compare.Unclear, kept, []compare.Choice{"do", "leave"}},
		{"kind", wire.ModeMirror, false, compare.Pair{A: is(isNew, early), B: isFolder(isNew)}, compare.Unclear, kept, []compare.Choice{"do", "leave"}},
		{"kind where it stays", wire.ModeCopy, false, compare.Pair{A: is(isNew, early), B: isFolder(isNew)}, compare.Unclear, kept, []compare.Choice{"", "do", "leave"}},
		{"older where the table has a step", wire.ModeMirror, false, compare.Pair{A: is(isNew, early), B: is(isNew, late)}, compare.Differs, kept, []compare.Choice{"do", "leave"}},
		{"older where the file stays", wire.ModeCopy, false, compare.Pair{A: is(isNew, early), B: is(isNew, late)}, compare.Differs, kept, []compare.Choice{"", "do", "leave"}},
		{"other_changed where the file stays", wire.ModeCopy, false, compare.Pair{A: is(known, early), B: is(changed, late), Line: line}, compare.Differs, kept,
			[]compare.Choice{"", "do", "leave"}},
		{"gone in copy", wire.ModeCopy, false, compare.Pair{A: is(gone, nothing), B: is(known, early), Line: line}, compare.Unclear, kept, nil},
		{"only_there in copy", wire.ModeCopy, false, compare.Pair{B: is(isNew, early)}, compare.Unclear, kept, nil},
		{"left", wire.ModeMirror, false, compare.Pair{A: is(unsure, early), B: is(isNew, early)}, compare.Unclear, kept, nil},
		{"left, and a name is the reason", wire.ModeMirror, false, compare.Pair{A: compare.Found{State: unsure, Others: []compare.Saved{{}}}}, compare.Unclear, kept,
			[]compare.Choice{"", "never"}},
		{"conflict", wire.ModeBoth, false, compare.Pair{A: is(isNew, early), B: is(isNew, late)}, compare.Differs, kept, []compare.Choice{"", "both", "a", "b", "newer", "leave"}},
		{"conflict with keep_both", wire.ModeBoth, true, compare.Pair{A: is(isNew, early), B: is(isNew, late)}, compare.Differs, kept,
			[]compare.Choice{"both", "a", "b", "newer", "leave"}},
		{"conflict, and one side does not keep times", wire.ModeBoth, false, compare.Pair{A: is(isNew, early), B: is(isNew, late)}, compare.Differs, compare.Times{},
			[]compare.Choice{"", "both", "a", "b", "leave"}},
		{"conflict of a file and a folder", wire.ModeBoth, false, compare.Pair{A: is(isNew, early), B: isFolder(isNew)}, compare.Unclear, kept,
			[]compare.Choice{"", "a", "b", "leave"}},
		{"conflict of a file and a folder with keep_both: nobody can keep both", wire.ModeMerge, true, compare.Pair{A: isFolder(isNew), B: is(isNew, early)},
			compare.Unclear, kept, []compare.Choice{"", "a", "b", "leave"}},
		{"unclear in one direction", wire.ModeCopy, false, compare.Pair{A: is(isNew, early), B: is(isNew, early)}, compare.Unclear, kept,
			[]compare.Choice{"", "same", "leave", "do", "read"}},
		{"unclear in both", wire.ModeBoth, false, compare.Pair{A: is(isNew, early), B: is(isNew, early)}, compare.Unclear, kept,
			[]compare.Choice{"", "same", "leave", "both", "a", "b", "read"}},
		{"nothing to say", wire.ModeBoth, false, compare.Pair{A: is(known, early), B: is(known, early), Line: line}, compare.Same, kept, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := compare.Decide(test.mode, test.keepBoth, test.p, test.answer, test.times).Choices; !slices.Equal(got, test.want) {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

// "A look writes the line of a file again if the list has a stamp and the line has none." In a store, lists have no times, so without that an edit
// that keeps the size would never be seen after a rename, and a deletion at the other side would take it away.
func TestLineWithoutAStamp(t *testing.T) {
	bare := withoutTime(shows(5, 0))
	first, edited := withStamp(bare, "first"), withStamp(bare, "edited")
	line := remembered(bare)
	line.B = shows(5, 0)
	for _, mode := range []wire.Mode{wire.ModeCopy, wire.ModeMirror, wire.ModeBoth, wire.ModeMerge} {
		look := func(a compare.Print) (compare.Pair, compare.Decision) {
			for p := range compare.Pairs(compare.Folder{A: whole(fileAt("a", a)), B: whole(fileAt("a", shows(5, 0))),
				Lines: map[string]compare.Line{"a": line}, Rules: rules(false)}) {
				return p, compare.Decide(mode, false, p, compare.Unclear, compare.Times{})
			}
			return compare.Pair{}, compare.Decision{}
		}
		line.A = bare
		if p, d := look(first); states(p) != "known known" || text(d) != "- remember" || len(d.Choices) > 0 {
			t.Fatalf("%s: %s and %s", mode, states(p), text(d))
		}
		line.A = first
		if p, d := look(first); states(p) != "known known" || text(d) != "- none" {
			t.Errorf("%s, the look after that: %s and %s", mode, states(p), text(d))
		}
		line.A, line.B = bare, withStamp(shows(5, 0), "b")
		if p, d := look(first); states(p) != "known known" || text(d) != "- none" {
			t.Errorf("%s, and the list of B has lost its stamp: %s and %s", mode, states(p), text(d))
		}
		line.A, line.B = first, shows(5, 0)
		if p, d := look(edited); states(p) != "changed known" || text(d) != "changed copy b" {
			t.Errorf("%s, after an edit that keeps the size: %s and %s", mode, states(p), text(d))
		}
		line.Left, line.A = true, bare
		if _, d := look(first); text(d) != "- none" {
			t.Errorf("%s, and somebody has left it: %s", mode, text(d))
		}
		line.Left = false
	}
}

// "Leave it": as long as both sides stay so, no run touches the entry. As soon as one of the two changes, it counts as one without a line.
func TestLeaveIt(t *testing.T) {
	both, onlyA, onlyB := aLine, aLine, aLine
	both.Left, onlyA.Left, onlyA.OnlyA, onlyB.Left, onlyB.OnlyB = true, true, true, true, true
	for _, test := range []struct {
		name         string
		p            compare.Pair
		mirror, both string
	}{
		{"both are as they were", compare.Pair{A: is(known, early), B: is(known, late), Line: &both}, "- none", "- none"},
		{"A has changed", compare.Pair{A: is(changed, late), B: is(known, early), Line: &both}, "changed copy b asks", "conflict none"},
		{"B has changed", compare.Pair{A: is(known, late), B: is(changed, early), Line: &both}, "changed copy b asks", "conflict none"},
		{"B is gone", compare.Pair{A: is(known, early), B: is(gone, nothing), Line: &both}, "new copy b", "new copy b"},
		{"both are gone", compare.Pair{A: is(gone, nothing), B: is(gone, nothing), Line: &both}, "- forget", "- forget"},
		{"nobody can say it", compare.Pair{A: is(unsure, early), B: is(known, early), Line: &both}, "left none", "left none"},
		{"only B had it, and has it", compare.Pair{A: is(none, nothing), B: is(known, early), Line: &onlyB}, "- none", "- none"},
		{"only B had it, and A shows nothing", compare.Pair{A: is(absent, nothing), B: is(known, early), Line: &onlyB}, "- none", "- none"},
		{"only B had it, and has changed it", compare.Pair{A: is(none, nothing), B: is(changed, early), Line: &onlyB}, "only_there delete b asks", "new copy a"},
		{"only B had it, and A has it now", compare.Pair{A: is(isNew, late), B: is(known, early), Line: &onlyB}, "changed copy b asks", "conflict none"},
		{"only A had it, and has it", compare.Pair{A: is(known, early), B: is(none, nothing), Line: &onlyA}, "- none", "- none"},
		{"only A had it, and it is gone", compare.Pair{A: is(gone, nothing), B: is(none, nothing), Line: &onlyA}, "- forget", "- forget"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for mode, want := range map[wire.Mode]string{wire.ModeMirror: test.mirror, wire.ModeBoth: test.both} {
				if got := text(compare.Decide(mode, false, test.p, compare.Differs, kept)); got != want {
					t.Errorf("%s: got %q, want %q", mode, got, want)
				}
			}
		})
	}
	t.Run("a file and a folder that somebody has left", func(t *testing.T) {
		line := aLine
		line.Left, line.KindB = true, wire.Folder
		has := func(a, b wire.Entry) compare.Pair {
			for p := range compare.Pairs(compare.Folder{A: whole(a), B: whole(b), Lines: map[string]compare.Line{"a": line}, Rules: rules(false)}) {
				return p
			}
			return compare.Pair{}
		}
		for _, mode := range []wire.Mode{wire.ModeCopy, wire.ModeMirror, wire.ModeBoth, wire.ModeMerge} {
			for _, d := range []compare.Decision{
				compare.Decide(mode, true, has(fileAt("a", early), folderAt("a")), compare.Unclear, kept),
				compare.DecideFolder(mode, has(fileAt("a", early), folderAt("a")), compare.Inside{}),
			} {
				if text(d) != "- none" || len(d.Choices) > 0 {
					t.Errorf("%s: got %q and %q", mode, text(d), d.Choices)
				}
			}
			if d := compare.Decide(mode, false, has(fileAt("a", late), folderAt("a")), compare.Unclear, kept); d.Group != compare.GroupKind && d.Group != compare.GroupConflict {
				t.Errorf("%s: the file has changed, and nobody is asked: %q", mode, text(d))
			}
			if p := has(folderAt("a"), folderAt("a")); states(p) != "changed known" {
				t.Errorf("A has a folder there now: got %q", states(p))
			}
		}
		// The list of A proves nothing, and the file is not in it.
		p := compare.Pair{A: is(absent, nothing), B: isFolder(known), Line: &line}
		if got := text(compare.DecideFolder(wire.ModeBoth, p, compare.Inside{})); got != "new copy a" {
			t.Errorf("A shows nothing any more: got %q", got)
		}
	})
	t.Run("a folder that somebody has left", func(t *testing.T) {
		line := onlyB
		line.Kind = wire.Folder
		p := compare.Pair{B: isFolder(known), Line: &line}
		for _, mode := range []wire.Mode{wire.ModeMirror, wire.ModeBoth} {
			if got := text(compare.DecideFolder(mode, p, compare.Inside{StaysB: true})); got != "- none" {
				t.Errorf("%s: got %q", mode, got)
			}
		}
		// A new file in it goes to the other side, and needs the folder there.
		if got := text(compare.DecideFolder(wire.ModeBoth, p, compare.Inside{StaysB: true, ComesToA: true})); got != "new copy a" {
			t.Errorf("with a new file in it: got %q", got)
		}
	})
}

// Folders, with "A folder that is gone at one side", "Empty folders" and what the tables say about a folder with something in it that stays.
func TestFolders(t *testing.T) {
	folder := compare.Line{Kind: wire.Folder}
	leftFile := aLine
	leftFile.Left, leftFile.OnlyA = true, true
	line, ofAFile, ofALeftFile := &folder, &aLine, &leftFile
	stays, comes := compare.Inside{StaysB: true}, compare.Inside{ComesToA: true}
	for _, test := range []struct {
		name                      string
		a, b                      compare.Found
		line                      *compare.Line
		in                        compare.Inside
		copy, mirror, both, merge string
	}{
		{"at both sides", isFolder(known), isFolder(known), line, stays, "- none", "- none", "- none", "- none"},
		{"at both sides, without a line", isFolder(isNew), isFolder(isNew), nil, stays, "- remember", "- remember", "- remember", "- remember"},
		{"new in A", isFolder(isNew), is(none, nothing), nil, compare.Inside{}, "new copy b", "new copy b", "new copy b", "new copy b"},
		{"new in A, and absent at B", isFolder(isNew), is(absent, nothing), nil, compare.Inside{}, "new copy b", "new copy b", "new copy b", "new copy b"},
		{"new in B", is(none, nothing), isFolder(isNew), nil, compare.Inside{}, "only_there none", "only_there delete b asks", "new copy a", "new copy a"},
		{"new in B, and something in it stays", is(none, nothing), isFolder(isNew), nil, stays, "only_there none", "- none", "new copy a", "new copy a"},
		{"gone in A, and nothing stays in it", is(gone, nothing), isFolder(known), line, compare.Inside{}, "gone none", "gone delete b", "gone delete b", "returns copy a"},
		{"gone in A, and something in it stays", is(gone, nothing), isFolder(known), line, stays, "gone none", "- none", "- none", "- none"},
		{"gone in A, and something in it comes back", is(gone, nothing), isFolder(known), line, comes, "gone none", "gone delete b", "returns copy a", "returns copy a"},
		{"gone in A, and something in it comes back, which stays in B too", is(gone, nothing), isFolder(known), line, compare.Inside{StaysB: true, ComesToA: true},
			"gone none", "- none", "returns copy a", "returns copy a"},
		{"gone in B", isFolder(known), is(gone, nothing), line, compare.Inside{}, "returns copy b", "returns copy b", "gone delete a", "returns copy b"},
		{"absent at A", is(absent, nothing), isFolder(known), line, compare.Inside{}, "left none", "left none", "left none", "left none"},
		{"absent at A, and something in it comes back", is(absent, nothing), isFolder(known), line, comes, "left none", "left none", "returns copy a", "returns copy a"},
		{"unsure at A", is(unsure, nothing), isFolder(known), line, compare.Inside{}, "left none", "left none", "left none", "left none"},
		{"gone at both", is(gone, nothing), is(gone, nothing), line, compare.Inside{}, "- forget", "- forget", "- forget", "- forget"},
		{"in the place of a file, which is gone at B", isFolder(changed), is(gone, nothing), ofAFile, compare.Inside{},
			"returns copy b", "returns copy b", "returns copy b", "returns copy b"},
		{"A has a file there, and everything in it goes", is(changed, early), isFolder(known), line, compare.Inside{}, "kind none", "kind copy b", "kind copy b", "conflict none"},
		{"A has a file there, and something in it stays", is(changed, early), isFolder(known), line, stays, "kind none", "left none", "conflict none", "conflict none"},
		{"A has a file there, and something in it has changed", is(changed, early), isFolder(known), line, comes, "kind none", "kind copy b", "conflict none", "conflict none"},
		{"A has a folder there", isFolder(changed), is(known, early), ofAFile, compare.Inside{StaysA: true}, "kind none", "kind copy b", "kind copy b", "conflict none"},
		{"one side has no folders", isFolder(known), is(none, nothing), nil, compare.Inside{}, "- none", "- none", "- none", "- none"},
		{"one side has no folders, and the other one is empty", is(none, nothing), isFolder(known), nil, compare.Inside{}, "- none", "- none", "- none", "- none"},
		{"one side has no folders, and something is copied to the other one", isFolder(known), is(none, nothing), nil, compare.Inside{ComesToB: true},
			"new copy b", "new copy b", "new copy b", "new copy b"},
		{"one side has no folders, and proves nothing", is(absent, nothing), isFolder(known), nil, compare.Inside{}, "- none", "- none", "- none", "- none"},
		{"one side has no folders, and there was a file", isFolder(known), is(none, nothing), ofAFile, compare.Inside{}, "- forget", "- forget", "- forget", "- forget"},
		{"one side has no folders, and there was a file that somebody has left", isFolder(known), is(none, nothing), ofALeftFile, compare.Inside{},
			"- forget", "- forget", "- forget", "- forget"},
		{"one side has no folders, and both show one where a file was", isFolder(known), isFolder(known), ofALeftFile, compare.Inside{},
			"- forget", "- forget", "- forget", "- forget"},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := compare.Pair{Key: "a", Line: test.line, A: test.a, B: test.b}
			for mode, want := range map[wire.Mode]string{wire.ModeCopy: test.copy, wire.ModeMirror: test.mirror, wire.ModeBoth: test.both, wire.ModeMerge: test.merge} {
				if got := text(compare.DecideFolder(mode, p, test.in)); got != want {
					t.Errorf("%s: got %q, want %q", mode, got, want)
				}
			}
		})
	}
}

// Something in a folder can stay whatever a person chooses for it. Then nobody is offered to put a file in its place.
func TestFolderThatHoldsSomething(t *testing.T) {
	line := compare.Line{Kind: wire.Folder}
	for _, test := range []struct {
		name string
		a, b compare.Found
		in   compare.Inside
		want map[wire.Mode]string
	}{
		{"A has a file, and nothing holds the folder", is(changed, early), isFolder(changed), compare.Inside{StaysB: true}, map[wire.Mode]string{
			wire.ModeCopy: "kind none [ do leave]", wire.ModeMirror: "left none []", wire.ModeBoth: "conflict none [ a b leave]", wire.ModeMerge: "conflict none [ a b leave]"}},
		{"A has a file, and the folder holds something", is(changed, early), isFolder(changed), compare.Inside{StaysB: true, HoldsB: true}, map[wire.Mode]string{
			wire.ModeCopy: "left none []", wire.ModeMirror: "left none []", wire.ModeBoth: "conflict none [ b leave]", wire.ModeMerge: "conflict none [ b leave]"}},
		{"A has a file, and only the folder in B was known", is(changed, early), isFolder(known), compare.Inside{StaysB: true, HoldsB: true}, map[wire.Mode]string{
			wire.ModeCopy: "left none []", wire.ModeMirror: "left none []", wire.ModeBoth: "conflict none [ b leave]", wire.ModeMerge: "conflict none [ b leave]"}},
		{"A has the folder, which holds something", isFolder(changed), is(changed, early), compare.Inside{StaysA: true, HoldsA: true}, map[wire.Mode]string{
			wire.ModeCopy: "kind none [ do leave]", wire.ModeMirror: "kind copy b asks [do leave]", wire.ModeBoth: "conflict none [ a leave]", wire.ModeMerge: "conflict none [ a leave]"}},
	} {
		for mode, want := range test.want {
			d := compare.DecideFolder(mode, compare.Pair{Key: "a", Line: &line, A: test.a, B: test.b}, test.in)
			if got := fmt.Sprintf("%s %s", text(d), d.Choices); got != want {
				t.Errorf("%s, %s: got %q, want %q", test.name, mode, got, want)
			}
		}
	}
}

// What has to be true for each row of all tables, whatever the two sides say: rules 1, 5 and 6, and that copy and merge delete nothing.
func TestEveryPairOfStates(t *testing.T) {
	all := []compare.State{none, known, changed, isNew, gone, absent, unsure}
	isThere := func(s compare.State) bool { return s == known || s == changed || s == isNew }
	lines := []*compare.Line{nil, &aLine}
	for _, mode := range []wire.Mode{wire.ModeCopy, wire.ModeMirror, wire.ModeBoth, wire.ModeMerge} {
		for i := range len(all) * len(all) * len(lines) * 3 * 4 {
			a, b, line, answer := all[i%7], all[i/7%7], lines[i/49%2], compare.Answer(i/98%3)
			p := compare.Pair{Line: line, A: is(a, early), B: is(b, late)}
			if i/294%2 == 1 {
				p.A = isFolder(a)
			}
			if i/588 == 1 {
				p.B = isFolder(b)
			}
			decisions := []compare.Decision{compare.Decide(mode, i%5 == 0, p, answer, kept)}
			if i/294 > 0 {
				decisions = []compare.Decision{compare.DecideFolder(mode, p, compare.Inside{StaysA: i%2 == 0, ComesToA: i%3 == 0, StaysB: i%5 == 0, ComesToB: i%11 == 0})}
			}
			for _, d := range decisions {
				name := fmt.Sprintf("%s: %v with a line %v: %+v", mode, p, line != nil, d)
				target, source := p.B, p.A
				if d.To == compare.A {
					target, source = p.A, p.B
				}
				changes := d.Step == compare.StepCopy || d.Step == compare.StepDelete
				replaces := d.Step == compare.StepDelete || d.Step == compare.StepCopy && isThere(target.State)
				switch {
				case changes != (d.To != ""):
					t.Errorf("no side changes, or nobody says which one: %s", name)
				case (a == unsure || b == unsure) && (changes || d.Step != compare.StepNone):
					t.Errorf("something happens with what nobody can say: %s", name)
				case d.Step == compare.StepDelete && (mode == wire.ModeCopy || mode == wire.ModeMerge):
					t.Errorf("this mode never deletes: %s", name)
				case d.Step == compare.StepDelete && (!isThere(target.State) || source.State != gone && source.State != none):
					t.Errorf("it is deleted without a proof: %s", name)
				case d.Step == compare.StepCopy && !isThere(source.State):
					t.Errorf("there is nothing to copy: %s", name)
				case (mode == wire.ModeCopy || mode == wire.ModeMirror) && d.To == compare.A:
					t.Errorf("the original changes: %s", name)
				case replaces && target.State != known && !d.Asks:
					t.Errorf("a run without a person would do it: %s", name)
				case d.Asks && !replaces:
					t.Errorf("it asks for nothing: %s", name)
				case replaces && target.State != known && (mode == wire.ModeBoth || mode == wire.ModeMerge):
					t.Errorf("what has changed is lost: %s", name)
				case len(d.Choices) > 0 && (d.Step == compare.StepNone) != (d.Choices[0] == compare.ChoiceNothing):
					t.Errorf("the first choice is not what happens: %s", name)
				}
			}
		}
	}
}
