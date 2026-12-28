package names

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"iter"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Print is a fingerprint of the list of a folder. It is small, so that somebody can keep those of many folders.
type Print struct {
	// Names is the same for two folders that have the same names and kinds.
	Names [sha256.Size]byte
	// Files is the same if all files have the same sizes and times too. It is empty if there are no files, or if nobody knows the
	// size or the time of one of them.
	Files [sha256.Size]byte
}

// PrintOf returns the fingerprint of a list. The order does not matter.
func PrintOf(entries []wire.Entry) Print {
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b wire.Entry) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind)) })
	names, files := sha256.New(), sha256.New()
	hasFiles, isKnown := false, true
	for _, e := range entries {
		fmt.Fprintf(names, "%d %s %s\n", len(e.Name), e.Name, e.Kind)
		if e.Kind != wire.File {
			continue
		}
		hasFiles = true
		if isKnown = isKnown && e.Size != nil && e.MTime != nil; isKnown {
			fmt.Fprintf(files, "%d %d %d\n", *e.Size, e.MTime.Unix(), e.MTime.Nanosecond())
		}
	}
	print := Print{Names: [sha256.Size]byte(names.Sum(nil))}
	if hasFiles && isKnown {
		print.Files = [sha256.Size]byte(files.Sum(nil))
	}
	return print
}

// Step is one step on the way up from a folder.
type Step struct {
	// Below is the folder from which this step begins, as the list of the folder above has it.
	Below wire.Entry
	// Print returns the fingerprint of the folder above, or an empty one if nobody knows it any more. It is only called if that can be
	// needed.
	Print func() Print
}

// mostRepeats is how many folders above it a folder without files may look like. mostUnknown is the same if the server shows no times of
// folders. Then only the names are left, and a folder with many files can have 0 to 9 on several levels, one for each digit of a number.
const mostRepeats, mostUnknown = 2, 8

// LeadsBack returns the folder above it that a folder seems to be, or 0: 1 is the one that it is in. Most servers follow
// symbolic links and do not tell. A link to a folder above itself could then be read deeper
// and deeper, and with two of them that would never end.
//
// Folders of the same name inside each other are nothing special either, and in an unpacked
// archive all of them can have the same time. So the names alone prove nothing: there have to be
// files, all with the same size and time, or the same names again and again.
//
// Most web pages with a list show no times of folders. A folder without one can only be a link if followsLinks says that this server has
// some, see wire.Listing. Object stores show no times either, and a copy of a folder that somebody keeps in it looks the same there.
//
// entries is the list of the folder, and way goes up from it as far as the lists are known.
func LeadsBack(entries []wire.Entry, followsLinks bool, way iter.Seq[Step]) int {
	var own Print // as soon as somebody needs it
	repeats, above := 0, 0
	for step := range way {
		above++
		most, when := mostRepeats, step.Below.MTime
		if when == nil {
			if most = mostUnknown; !followsLinks {
				continue
			}
		}
		// If the two are the same folder, the way down is in both of them. This is quick
		// to see, and hardly ever so for two that are not the same.
		if !slices.ContainsFunc(entries, func(e wire.Entry) bool {
			return e.Kind == wire.Folder && e.Name == step.Below.Name && (e.MTime == nil && when == nil || e.MTime != nil && when != nil && e.MTime.Equal(*when))
		}) {
			continue
		}
		if own == (Print{}) {
			own = PrintOf(entries)
		}
		other := step.Print()
		if other.Names != own.Names {
			continue
		}
		repeats++
		if own.Files != [sha256.Size]byte{} && other.Files == own.Files || repeats > most {
			return above
		}
	}
	return 0
}
