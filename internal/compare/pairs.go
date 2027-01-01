package compare

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Side is one of the two folders. In one direction, A is the original.
type Side string

// The sides.
const (
	A Side = "a"
	B Side = "b"
)

func (s Side) other() Side {
	if s == A {
		return B
	}
	return A
}

// Line is what the memory has about one name in a folder.
type Line struct {
	Kind  wire.EntryKind `json:"k"`
	NameA []byte         `json:"na"`           // as each side writes it
	NameB []byte         `json:"nb,omitempty"` // nil if it is the same
	A     Print          `json:"a"`
	B     Print          `json:"b"`
	// Left says that the two sides were not the same, and that a person wants it so. OnlyA and OnlyB: the other side had
	// nothing.
	Left  bool `json:"l,omitempty"`
	OnlyA bool `json:"oa,omitempty"`
	OnlyB bool `json:"ob,omitempty"`
	// KindB is "" if B has the same kind. Only what is Left can be a file at one side and a folder at the other.
	KindB wire.EntryKind `json:"kb,omitempty"`
}

// at returns what a side had, and false if that was nothing.
func (l *Line) at(side Side) (Print, bool) {
	switch {
	case l == nil:
		return Print{}, false
	case side == A:
		return l.A, !l.OnlyB
	}
	return l.B, !l.OnlyA
}

func (l *Line) kind(side Side) wire.EntryKind {
	if side == B && l.KindB != "" {
		return l.KindB
	}
	return l.Kind
}

// State is what has become of a name at one side since the last run. The database has the numbers, so they never change.
type State int

// The states.
const (
	None    State = iota // it is not there, and was not
	Known                // as at the last run
	Changed              // also if a file has become a folder, or the other way round
	New                  // there, and the memory does not know it
	Gone                 // proven
	Absent               // not in a list that proves nothing
	Unsure               // nobody can say it
)

func (s State) isThere() bool { return s == Known || s == Changed || s == New }

// Found is one side of an entry.
type Found struct {
	State State
	Entry *Saved // nil if it is not there
	Why   string // of Unsure, a sentence
	// Others are more names of this side for the same key. Then the state is Unsure, and each name gets a row of its own.
	Others []Saved
}

func (f Found) kind() wire.EntryKind {
	if f.Entry == nil {
		return ""
	}
	return f.Entry.Kind
}

// Folder is one folder at both sides, as the lists have it.
type Folder struct {
	Path string // relative to the sides, with the names of A where A has them
	// A and B are nil if that side certainly does not have the folder. If it is only absent, the list is empty and proves nothing.
	A, B  *Listed
	Lines map[string]Line // by Key
	Rules Rules
}

// Listed is a list with what it proves.
type Listed struct {
	Entries []wire.Entry
	// Proves is false if a name that is missing can be there all the same.
	Proves bool
	Unsure map[string]string // by name: what is there and cannot be used, with the reason
	// Lost is wire.Listing.Lost: why the list certainly lacks something, or "". Then a name that is missing is unsure, and not only absent.
	Lost string
}

// Rules are those of a job for names.
type Rules struct {
	Key func(name string) string // the same for two names that one of the sides takes for one; see Key
	// LeaveOut is nil if nothing is left out. What it leaves out does not come out of Pairs, so whoever decides about a folder asks it, too.
	LeaveOut func(path string, isFolder bool) Out
	// Folders says that both sides can have empty folders. Otherwise nobody compares folders: one that is there counts as Known, without a Line,
	// and DecideFolder only makes it where something is copied into it.
	Folders bool
}

// Pair is one name with both sides, before anything is decided.
type Pair struct {
	Key  string
	Line *Line
	A, B Found
}

func (p Pair) at(side Side) Found {
	if side == A {
		return p.A
	}
	return p.B
}

// thing is one name in the list of a side. entry is nil if the list only says that it is there.
type thing struct {
	key, name string
	entry     *wire.Entry
	isOut     bool
}

func (t thing) isFolder() bool { return t.entry != nil && t.entry.Kind == wire.Folder }

// Pairs brings the two lists and the memory of a folder together. Every name of the three comes out once, in the order of the keys, except for
// what the rules leave out. The states are those without a shifted clock, because nobody knows that before everything is read.
func Pairs(f Folder) iter.Seq[Pair] {
	return func(yield func(Pair) bool) {
		a, b := f.things(f.A), f.things(f.B)
		lines := slices.Sorted(maps.Keys(f.Lines))
		for len(a)+len(b)+len(lines) > 0 {
			key := first(a, b, lines)
			var hereA, hereB []thing
			hereA, a = take(a, key)
			hereB, b = take(b, key)
			var line *Line
			if len(lines) > 0 && lines[0] == key {
				known := f.Lines[key]
				line, lines = &known, lines[1:]
			}
			if p, isIn := f.pair(key, hereA, hereB, line); isIn && !yield(p) {
				return
			}
		}
	}
}

// foreign is in front of the key of something in an encrypted folder that is not encrypted with its password. Ours are written in another way at
// the server, so it takes the name of none of them, and no path leads to it.
const foreign = "\x00"

// things returns every name of a list, by key.
func (f *Folder) things(l *Listed) []thing {
	if l == nil {
		return nil
	}
	all := make([]thing, 0, len(l.Entries)+len(l.Unsure))
	add := func(name string, e *wire.Entry) {
		t := thing{key: f.Rules.Key(name), name: name, entry: e}
		if e != nil && e.Kind == wire.Foreign {
			t.key = foreign + t.key
		}
		t.isOut = f.leavesOut(name, t.isFolder())
		all = append(all, t)
	}
	listed := map[string]bool{}
	for i := range l.Entries {
		name := l.Entries[i].Name
		if _, isUnsure := l.Unsure[name]; isUnsure {
			listed[name] = true
		}
		add(name, &l.Entries[i])
	}
	for name := range l.Unsure {
		if !listed[name] {
			add(name, nil)
		}
	}
	slices.SortStableFunc(all, func(a, b thing) int { return cmp.Or(cmp.Compare(a.key, b.key), cmp.Compare(a.name, b.name)) })
	return all
}

func (f *Folder) leavesOut(name string, isFolder bool) bool {
	if f.Rules.LeaveOut == nil {
		return false
	}
	if f.Path != "" {
		name = f.Path + "/" + name
	}
	return f.Rules.LeaveOut(name, isFolder) != In
}

// first returns the smallest key.
func first(a, b []thing, lines []string) string {
	var keys []string
	for _, all := range [][]thing{a, b} {
		if len(all) > 0 {
			keys = append(keys, all[0].key)
		}
	}
	return slices.Min(append(keys, lines[:min(1, len(lines))]...))
}

// take cuts off the things with a key. They are at the beginning.
func take(all []thing, key string) (here, rest []thing) {
	n := 0
	for n < len(all) && all[n].key == key {
		n++
	}
	return all[:n], all[n:]
}

// pair is false if the rules leave the name out.
func (f *Folder) pair(key string, a, b []thing, line *Line) (Pair, bool) {
	isIn, isFile := false, false
	for _, here := range [][]thing{a, b} {
		for _, t := range here {
			isIn, isFile = isIn || !t.isOut, isFile || !t.isFolder()
		}
	}
	if len(a)+len(b) == 0 {
		isIn = !f.leavesOut(cmp.Or(string(line.NameA), string(line.NameB)), line.Kind == wire.Folder)
	}
	if !isIn {
		return Pair{}, false
	}
	p := Pair{Key: key, Line: line}
	isLoose := !f.Rules.Folders && !isFile && len(a)+len(b) > 0
	if isLoose && line != nil && (line.Kind == wire.Folder || line.KindB == wire.Folder) {
		p.Line = nil
	}
	known := p.Line
	if isLoose {
		known = nil
	}
	p.A, p.B = f.found(f.A, A, a, known), f.found(f.B, B, b, known)
	for _, side := range []*Found{&p.A, &p.B} {
		if isLoose && side.State == New {
			side.State = Known
		}
	}
	return p, true
}

// found says what one side has of a name.
func (f *Folder) found(l *Listed, side Side, here []thing, line *Line) Found {
	print, had := line.at(side)
	if len(here) == 0 {
		return missing(l, had)
	}
	var found Found
	for _, t := range here {
		switch {
		case t.entry == nil:
		case found.Entry == nil:
			found.Entry = Save(*t.entry)
		default:
			found.Others = append(found.Others, *Save(*t.entry))
		}
	}
	if found.Why = f.unusable(l, here); found.Why != "" {
		found.State = Unsure
		return found
	}
	switch {
	case !had:
		found.State = New
	case line.kind(side) != found.Entry.Kind:
		found.State = Changed
	case found.Entry.Kind == wire.Folder:
		found.State = Known
	default:
		switch Again(print, found.Entry.print(), 0) {
		case Same:
			found.State = Known
		case Differs:
			found.State = Changed
		default:
			found.State, found.Why = Unsure, "nobody can tell whether it has changed since the last run"
		}
	}
	return found
}

// missing is found for a name that is not in the list.
func missing(l *Listed, had bool) Found {
	switch {
	case l != nil && l.Lost != "":
		return Found{State: Unsure, Why: "the list of its folder is not complete: " + l.Lost}
	case l != nil && !l.Proves:
		return Found{State: Absent}
	case had:
		return Found{State: Gone}
	}
	return Found{}
}

// unusable says why nothing can be done with what a side has, or returns "".
func (f *Folder) unusable(l *Listed, here []thing) string {
	if len(here) > 1 {
		if first, second := here[0].name, here[1].name; first != second {
			return fmt.Sprintf("%q and %q count as one name", first, second)
		}
		return fmt.Sprintf("there are several things with the name %q", here[0].name)
	}
	t := here[0]
	if why, isUnsure := l.Unsure[t.name]; isUnsure {
		return cmp.Or(why, "it cannot be used")
	}
	switch t.entry.Kind {
	case wire.Link:
		return "it is a symbolic link"
	case wire.Special:
		return "it is neither a file nor a folder"
	case wire.Foreign:
		if t.entry.Why != "" {
			return "it " + t.entry.Why
		}
		return "it is not encrypted with the password of this folder"
	}
	if t.isOut {
		return "a rule leaves it out here, but not what the other side has"
	}
	return ""
}
