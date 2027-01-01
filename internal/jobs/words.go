package jobs

import (
	"cmp"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the words of the rules as clients know them.

var (
	groups = []compare.Group{compare.GroupNew, compare.GroupChanged, compare.GroupMoved, compare.GroupReturns, compare.GroupKind, compare.GroupOlder, compare.GroupOtherChanged, compare.GroupGone,
		compare.GroupOnlyThere, compare.GroupConflict, compare.GroupUnclear, compare.GroupLeft}
	choices = []compare.Choice{compare.ChoiceNothing, compare.ChoiceDo, compare.ChoiceLeave, compare.ChoiceNever, compare.ChoiceA, compare.ChoiceB, compare.ChoiceBoth, compare.ChoiceNewer,
		compare.ChoiceSame, compare.ChoiceRead}
	states = []string{entryOpen, entryGiven, entryDone, entryFailed, entryLeft}
)

// shownChoice has a word for ChoiceNothing too. Without one, a request that lacks its choice would be one.
func shownChoice(c compare.Choice) string { return cmp.Or(string(c), wire.ChoiceNothing) }

// choiceOf is the opposite of shownChoice, and false for a word that is no choice.
func choiceOf(word string) (compare.Choice, bool) {
	i := slices.IndexFunc(choices, func(c compare.Choice) bool { return shownChoice(c) == word })
	if i < 0 {
		return "", false
	}
	return choices[i], true
}

// shownStep is one of those in wire.RunEntry. A line that is written or forgotten changes nothing at the sides, so for people it is no step.
func shownStep(s compare.Step) string {
	if s == compare.StepRemember || s == compare.StepForget {
		s = compare.StepNone
	}
	return string(s)
}

// IsChoice, IsGroup and IsState report whether a request can have a word.
func IsChoice(word string) bool { _, ok := choiceOf(word); return ok }

// IsGroup see IsChoice.
func IsGroup(word string) bool { return slices.Contains(groups, compare.Group(word)) }

// IsState see IsChoice.
func IsState(word string) bool { return slices.Contains(states, word) }
