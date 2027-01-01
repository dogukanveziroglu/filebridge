package compare

import (
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Decision is one entry of a plan.
type Decision struct {
	Group   Group // "" for what no plan shows
	Step    Step
	To      Side     // the side that changes; "" if none does, and for StepBoth
	Choices []Choice // the first one is what happens if nobody says anything; none if nobody can say anything
	Asks    bool     // it deletes or replaces something that is not as at the last run, so a run without a person leaves it (rule 6)
}

type (
	// Group is under what a plan shows an entry.
	Group string
	// Step is what a run does with an entry.
	Step string
	// Choice is what a person can say about an entry.
	Choice string
)

// The groups.
const (
	GroupNew          Group = "new"
	GroupChanged      Group = "changed"
	GroupOlder        Group = "older"         // a newer file would be replaced by one with an earlier time
	GroupOtherChanged Group = "other_changed" // in one direction, B has something that nobody else has ever had
	GroupKind         Group = "kind"          // a file at one side, and a folder at the other
	GroupMoved        Group = "moved"         // Decide knows only one name, so whoever has all of them finds these, see Renamed
	GroupGone         Group = "gone"
	GroupOnlyThere    Group = "only_there"
	GroupReturns      Group = "returns"
	GroupConflict     Group = "conflict"
	GroupUnclear      Group = "unclear"
	GroupLeft         Group = "left"
)

// The steps.
const (
	StepNone   Step = "none"
	StepCopy   Step = "copy" // of a file and a folder with one name, the one that is in the way goes right before
	StepMove   Step = "move"
	StepDelete Step = "delete"
	StepBoth   Step = "both" // keep both versions of a conflict of two files
	// StepRemember writes a line, or writes it again, and changes nothing at the sides.
	StepRemember Step = "remember"
	StepForget   Step = "forget"
)

// The choices.
const (
	ChoiceNothing Choice = "" // the entry stays as it is, and is asked about again
	ChoiceDo      Choice = "do"
	ChoiceLeave   Choice = "leave"
	ChoiceNever   Choice = "never"
	ChoiceA       Choice = "a"
	ChoiceB       Choice = "b"
	ChoiceBoth    Choice = "both"
	ChoiceNewer   Choice = "newer"
	ChoiceSame    Choice = "same"
	ChoiceRead    Choice = "read"
)

// Decide is the table of section 5 for ModeBoth and ModeMerge, and that of section 4 for the others. It is for files, and for a file against a
// folder: if that folder would go, DecideFolder has the last word as soon as everything in it is decided. answer is what is known about the
// content of the two. If only one of them has changed, they are not the same, so it does not count then: a rough clock can say so all the same.
func Decide(mode wire.Mode, keepBoth bool, p Pair, answer Answer, t Times) Decision {
	p, d, isDecided := p.begin()
	switch {
	case isDecided:
		return d
	case mode == wire.ModeBoth, mode == wire.ModeMerge:
		return p.decideBoth(mode, keepBoth, answer, t)
	}
	return p.decideOneWay(mode == wire.ModeMirror, answer, t)
}

// begin decides what is the same in all modes, for files and folders. If a person wants an entry as it was, and one of its sides has changed
// since, the pair comes back as one without a line.
func (p Pair) begin() (_ Pair, d Decision, isDecided bool) {
	if p.A.State == Unsure || p.B.State == Unsure {
		return p, p.left(), true
	}
	isLeft := p.Line != nil && p.Line.Left
	if isLeft && p.isAsLeft(A) && p.isAsLeft(B) {
		return p, nothing(), true
	}
	if !p.A.State.isThere() && !p.B.State.isThere() {
		return p, Decision{Step: StepForget}, true
	}
	if isLeft {
		p.A.State, p.B.State, p.Line = p.A.State.withoutLine(), p.B.State.withoutLine(), nil
	}
	return p, Decision{}, false
}

// isAsLeft reports whether a side is as it was when somebody said that the entry shall stay like this.
func (p Pair) isAsLeft(side Side) bool {
	state := p.at(side).State
	if _, had := p.Line.at(side); had {
		return state == Known
	}
	return !state.isThere()
}

func (s State) withoutLine() State {
	switch {
	case s.isThere():
		return New
	case s == Gone:
		return None
	}
	return s
}

func (p Pair) decideOneWay(isMirror bool, answer Answer, t Times) Decision {
	a, b := p.A.State, p.B.State
	switch {
	case !b.isThere():
		return p.copyTo(B)
	case a == Absent:
		return p.left()
	case !a.isThere():
		return p.deleteInB(isMirror)
	case p.isOtherKind():
		if !isMirror {
			return stays(GroupKind, doOrLeave()...)
		}
		return Decision{Group: GroupKind, Step: StepCopy, To: B, Choices: doOrLeave(), Asks: b != Known}
	case a == Known && b == Known:
		return p.known()
	case a == Changed && b == Known:
		return p.replace(GroupChanged, B, t)
	case a == Known && b == Changed:
		if !isMirror {
			return p.withRead(stays(GroupOtherChanged, doOrLeave()...))
		}
		return p.replace(GroupOtherChanged, B, t)
	case answer == Same:
		return Decision{Step: StepRemember}
	case answer == Unclear:
		return p.withRead(stays(GroupUnclear, ChoiceSame, ChoiceLeave, ChoiceDo))
	case p.Line != nil:
		return p.replace(GroupOtherChanged, B, t)
	case !isMirror && t.order(p.A.time(), p.B.time()) < 0:
		return p.withRead(stays(GroupOlder, doOrLeave()...))
	}
	return p.replace(GroupChanged, B, t)
}

// known is for a file that is as at the last run at both sides. If its line has no stamp and the list has one, the line is written again. Without
// that, only the size would decide about a file that got another name in a store, or whose line is from an older version, now and in every later run.
func (p Pair) known() Decision {
	d := nothing()
	for _, side := range []Side{A, B} {
		if p.at(side).kind() != wire.File {
			continue
		}
		print, _ := p.Line.at(side)
		switch then, now := print.Stamp != "", p.at(side).Entry.Stamp != ""; {
		case then && !now:
			return nothing() // the line knows more than this list
		case now && !then:
			d.Step = StepRemember
		}
	}
	return d
}

// deleteInB is for what only B has.
func (p Pair) deleteInB(isMirror bool) Decision {
	d := Decision{Group: GroupOnlyThere, Asks: true}
	if p.A.State == Gone && p.B.State == Known {
		d = Decision{Group: GroupGone}
	}
	if !isMirror {
		return Decision{Group: d.Group, Step: StepNone}
	}
	d.Step, d.To, d.Choices = StepDelete, B, doOrLeave()
	return d
}

func (p Pair) decideBoth(mode wire.Mode, keepBoth bool, answer Answer, t Times) Decision {
	a, b := p.A.State, p.B.State
	switch {
	case a == Known && b == Known:
		return p.known()
	case p.A.hasNoSize() || p.B.hasNoSize():
		return p.left() // a document of an online service, and its copy is another kind of file
	case !a.isThere():
		return p.bringTo(A, mode)
	case !b.isThere():
		return p.bringTo(B, mode)
	case p.isOtherKind():
		to := A
		if b == Known {
			to = B
		}
		if mode == wire.ModeBoth && p.at(to).State == Known {
			return Decision{Group: GroupKind, Step: StepCopy, To: to, Choices: doOrLeave()}
		}
		return p.conflict(keepBoth, t)
	case a == Known && b == Changed:
		return p.replace(GroupChanged, A, t)
	case a == Changed && b == Known:
		return p.replace(GroupChanged, B, t)
	case answer == Same:
		return Decision{Step: StepRemember}
	case answer == Unclear:
		return p.withRead(stays(GroupUnclear, ChoiceSame, ChoiceLeave, ChoiceBoth, ChoiceA, ChoiceB))
	}
	return p.conflict(keepBoth, t)
}

// bringTo is for what only the other side has. It comes, or goes there too.
func (p Pair) bringTo(to Side, mode wire.Mode) Decision {
	switch here, there := p.at(to).State, p.at(to.other()).State; {
	case there == Known && here == Absent:
		return p.left() // somebody may have deleted it
	case there == Known && here == Gone && mode == wire.ModeBoth:
		return Decision{Group: GroupGone, Step: StepDelete, To: to.other(), Choices: doOrLeave()}
	}
	return p.copyTo(to)
}

// copyTo is for a side that has nothing.
func (p Pair) copyTo(to Side) Decision {
	d := Decision{Group: GroupNew, Step: StepCopy, To: to, Choices: []Choice{ChoiceDo, ChoiceLeave, ChoiceNever}}
	if _, had := p.Line.at(to); had || p.at(to).State == Gone {
		d.Group = GroupReturns
	}
	return d
}

// replace is for a file that takes the place of another one. If it has an earlier time, that is shown apart: people should see it when a side was
// put back to an old state.
func (p Pair) replace(group Group, to Side, t Times) Decision {
	if order := t.order(p.A.time(), p.B.time()); to == B && order < 0 || to == A && order > 0 {
		group = GroupOlder
	}
	return p.withRead(Decision{Group: group, Step: StepCopy, To: to, Choices: doOrLeave(), Asks: p.at(to).State != Known})
}

func (p Pair) conflict(keepBoth bool, t Times) Decision {
	if p.isOtherKind() {
		// To keep both, a whole folder would get another name, and what the plan says about everything in it would be about the old one.
		return stays(GroupConflict, ChoiceA, ChoiceB, ChoiceLeave)
	}
	d := Decision{Group: GroupConflict, Step: StepNone, Choices: []Choice{ChoiceNothing, ChoiceBoth, ChoiceA, ChoiceB}}
	if keepBoth {
		d.Step, d.Choices = StepBoth, d.Choices[1:]
	}
	if t.Kept && p.A.time() != nil && p.B.time() != nil {
		d.Choices = append(d.Choices, ChoiceNewer)
	}
	d.Choices = append(d.Choices, ChoiceLeave)
	return p.withRead(d)
}

func (p Pair) left() Decision {
	d := Decision{Group: GroupLeft, Step: StepNone}
	if len(p.A.Others)+len(p.B.Others) > 0 {
		d.Choices = []Choice{ChoiceNothing, ChoiceNever} // because of the names. Whoever asks a side what names it takes knows more reasons
	}
	return d
}

func nothing() Decision { return Decision{Step: StepNone} }

// stays is for what nobody touches unless a person says so.
func stays(group Group, others ...Choice) Decision {
	return Decision{Group: group, Step: StepNone, Choices: append([]Choice{ChoiceNothing}, others...)}
}

func doOrLeave() []Choice { return []Choice{ChoiceDo, ChoiceLeave} }

// withRead adds that a person can have both files read, if they have the same size.
func (p Pair) withRead(d Decision) Decision {
	if p.A.kind() == wire.File && p.B.kind() == wire.File && sizes(p.A.Entry.Size, p.B.Entry.Size) == Same {
		d.Choices = append(d.Choices, ChoiceRead)
	}
	return d
}

// isOtherKind reports whether one side has a file and the other one a folder.
func (p Pair) isOtherKind() bool {
	return p.A.Entry != nil && p.B.Entry != nil && (p.A.kind() == wire.Folder) != (p.B.kind() == wire.Folder)
}

func (f Found) time() *Moment {
	if f.Entry == nil {
		return nil
	}
	return f.Entry.Time
}

func (f Found) hasNoSize() bool { return f.kind() == wire.File && f.Entry.Size == nil }

// Inside is what a folder has in it, at any depth, when everything below it is decided.
type Inside struct {
	StaysA, StaysB     bool // something stays there
	ComesToA, ComesToB bool // something is copied there
	// HoldsA and HoldsB say that something there cannot go, whatever a person chooses for the folder: a rule leaves it out, nobody can say what it
	// is, or somebody has left it as it is. In ModeCopy everything stays by itself, so StaysB does not tell.
	HoldsA, HoldsB bool
}

func (in Inside) stays(side Side) bool   { return side == A && in.StaysA || side == B && in.StaysB }
func (in Inside) comesTo(side Side) bool { return side == A && in.ComesToA || side == B && in.ComesToB }
func (in Inside) holds(side Side) bool   { return side == A && in.HoldsA || side == B && in.HoldsB }

// DecideFolder is Decide for folders. It also says once more what happens with a folder for which Decide has found GroupKind: it goes only if
// everything in it does.
func DecideFolder(mode wire.Mode, p Pair, in Inside) Decision {
	isBoth := mode == wire.ModeBoth || mode == wire.ModeMerge
	if p.needs(B, in) {
		return p.copyTo(B)
	}
	if isBoth && p.needs(A, in) {
		return p.copyTo(A)
	}
	if p.isLoose() {
		if p.Line != nil {
			return Decision{Step: StepForget} // it is about a file that had this name
		}
		return nothing()
	}
	p, d, isDecided := p.begin()
	switch {
	case isDecided:
		return d
	case p.isOtherKind():
		d := Decide(mode, false, p, Unclear, Times{})
		switch isFolder := d.Step == StepCopy && p.at(d.To).kind() == wire.Folder; {
		case isFolder && isBoth && (in.stays(d.To) || in.comesTo(d.To.other())):
			d = p.conflict(false, Times{})
		case !isBoth && (isFolder && in.StaysB || p.B.kind() == wire.Folder && in.HoldsB):
			return p.left()
		}
		return p.withoutHeld(d, in)
	case p.A.State.isThere() && p.B.State.isThere():
		if p.A.State == Known && p.B.State == Known {
			return nothing()
		}
		return Decision{Step: StepRemember}
	case isBoth:
		return p.decideFolderBoth(mode, in)
	case !p.B.State.isThere():
		return p.copyTo(B)
	case p.A.State == Absent:
		return p.left()
	case mode == wire.ModeMirror && in.StaysB:
		return nothing() // it stays with that, and what is in it says why
	}
	return p.deleteInB(mode == wire.ModeMirror)
}

// withoutHeld takes the choice away with which the folder would have to go although something in it cannot.
func (p Pair) withoutHeld(d Decision, in Inside) Decision {
	for _, side := range []Side{A, B} {
		if p.at(side).kind() == wire.Folder && in.holds(side) {
			d.Choices = slices.DeleteFunc(slices.Clone(d.Choices), func(c Choice) bool { return c == Choice(side.other()) })
		}
	}
	return d
}

// needs reports whether a side has to get the folder because something is copied into it. That is so also if somebody has left the folder as it
// is, or if nobody compares folders: otherwise the copy would have no place.
func (p Pair) needs(side Side, in Inside) bool {
	state := p.at(side).State
	return in.comesTo(side) && !state.isThere() && state != Unsure && p.at(side.other()).State.isThere()
}

// decideFolderBoth is for a folder that one side has.
func (p Pair) decideFolderBoth(mode wire.Mode, in Inside) Decision {
	here, there := A, B
	if p.B.State.isThere() {
		here, there = B, A
	}
	switch {
	case p.at(here).State != Known:
		return p.copyTo(there)
	case p.at(there).State == Gone && in.stays(here):
		return nothing() // it stays with that, and is not made again
	}
	return p.bringTo(there, mode)
}

// isLoose reports whether nobody compares this folder, because one of the sides has no real ones, see Rules.Folders. If somebody did, there would
// be a line about a folder that is known.
func (p Pair) isLoose() bool {
	isLoose := false
	for _, side := range []Side{A, B} {
		switch found := p.at(side); {
		case found.State == None, found.State == Absent:
		case found.State != Known || found.kind() != wire.Folder || p.Line != nil && p.Line.kind(side) == wire.Folder:
			return false
		default:
			isLoose = true
		}
	}
	return isLoose
}
