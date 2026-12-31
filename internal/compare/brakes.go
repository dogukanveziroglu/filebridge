package compare

import (
	"maps"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The numbers of the brakes. All of them are judgement and not measured, see "The brakes" in docs/design/sync.md. A share is one of so many.
const (
	someFiles = 10 // a side or a folder with fewer can become empty in the usual way

	fewDeleted, partDeleted  = 20, 4 // more files than that, and more than a quarter
	leastDeleted, halfOfFew  = 5, 2  // or more than that, and more than half
	mostDeleted              = 1000  // or more than that, whatever the share is
	manyReplaced, halfOfMany = 100, 2
	leastOlder, partOlder    = 3, 2 // at least so many, and more than half of what has changed
)

// Numbers are those of one side.
type Numbers struct {
	Before, Now       int64 // files at the last run, 0 without a memory; files that the look has found
	Still             int64 // how many of Before are there now, also under another name
	Changed, Older    int64 // how many of Still have changed, and how many of these have an earlier time than at the last run
	Deleted, Replaced int64 // by the plan, without moves
	Earlier           int64 // deleted by runs without a person in the last 24 hours
	// Emptied are the folders that had 10 files or more and are still there with none of these, and how many each had.
	Emptied map[string]int64
	Needs   int64 // bytes to copy to it
	Room    *int64
}

// Brakes checks a plan before its first step, for everything but other_side, which the look finds. held are the brakes of earlier runs that
// nobody has accepted and that still have a deletion or a replacement to hold: each of them comes out again, with Held if it would not by itself.
// Only no_room ends by itself, as other_side does.
func Brakes(a, b Numbers, mayDelete *int64, held []wire.Brake) []wire.Brake {
	brakes := slices.Concat(a.brakes(A, b, mayDelete), b.brakes(B, a, mayDelete))
	for _, old := range held {
		isSame := func(b wire.Brake) bool { return b.Kind == old.Kind && b.Side == old.Side && b.Folder == old.Folder }
		if old.Kind == wire.BrakeNoRoom || old.Kind == wire.BrakeOtherSide || slices.ContainsFunc(brakes, isSame) {
			continue
		}
		old.Held = true
		brakes = append(brakes, old)
	}
	// All that a side would lose because the other one is empty is one question, and its answer counts for how much that is, too.
	return slices.DeleteFunc(brakes, func(b wire.Brake) bool {
		return b.Kind == wire.BrakeManyDeleted && slices.ContainsFunc(brakes, func(e wire.Brake) bool { return e.Kind == wire.BrakeEmpty && e.Side != b.Side })
	})
}

// brakes returns those whose condition is about this side. other is the side that would lose files because of it.
func (n Numbers) brakes(side Side, other Numbers, mayDelete *int64) (brakes []wire.Brake) {
	add := func(kind, folder string, files, of int64) {
		brakes = append(brakes, wire.Brake{Kind: kind, Side: string(side), Folder: folder, Files: files, Of: of})
	}
	if other.Deleted > 0 && (n.Now == 0 || n.Still == 0 && isMuch(n.Before, mayDelete)) {
		add(wire.BrakeEmpty, "", other.Deleted, n.Before)
	}
	if n.Room != nil && n.Needs > *n.Room {
		add(wire.BrakeNoRoom, "", n.Needs, *n.Room)
	}
	if n.Deleted > 0 && n.deletesMany(mayDelete) {
		add(wire.BrakeManyDeleted, "", n.Deleted, n.Now)
	}
	if n.Replaced > manyReplaced && n.Replaced*halfOfMany > n.Now {
		add(wire.BrakeManyReplaced, "", n.Replaced, n.Now)
	}
	if n.Older >= leastOlder && n.Older*partOlder > n.Changed && other.Deleted+other.Replaced > 0 {
		add(wire.BrakeWentBack, "", n.Older, n.Changed)
	}
	if other.Deleted > 0 {
		for _, folder := range slices.Sorted(maps.Keys(n.Emptied)) {
			if had := n.Emptied[folder]; isMuch(had, mayDelete) {
				add(wire.BrakeEmptiedFolder, folder, had, had)
			}
		}
	}
	return brakes
}

// isMuch reports whether so many files cannot just be gone. A job with a limit of its own begins above that.
func isMuch(files int64, mayDelete *int64) bool {
	if mayDelete != nil {
		return files > *mayDelete
	}
	return files >= someFiles
}

// deletesMany counts what has gone without a person since yesterday, too. Otherwise a job that runs every five minutes would empty a side
// without ever reaching a limit.
func (n Numbers) deletesMany(mayDelete *int64) bool {
	deleted := n.Deleted + n.Earlier
	if mayDelete != nil {
		return deleted > *mayDelete
	}
	return deleted > fewDeleted && deleted*partDeleted > n.Now || deleted > leastDeleted && deleted*halfOfFew > n.Now || deleted > mostDeleted
}
