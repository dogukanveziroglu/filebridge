package walk

import (
	"cmp"
	"context"
	"iter"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// folder is one that is read, or was read and has some below it that are not.
type folder struct {
	at    wire.Location
	mtime *time.Time
	above *folder     // nil for one at which the walk begins
	print names.Print // of its list
	alike int         // how many on the way to it, and itself, look like one above them and are none, see mostAlike
	tries int
	until time.Time // when it can be asked for again, if the server has refused it
}

func (f *folder) name() string { return f.at.Path[strings.LastIndexByte(f.at.Path, '/')+1:] }

// way goes up from a folder, see names.LeadsBack.
func (f *folder) way() iter.Seq[names.Step] {
	return func(yield func(names.Step) bool) {
		for ; f.above != nil; f = f.above {
			above := f.above
			if !yield(names.Step{Below: wire.Entry{Name: f.name(), MTime: f.mtime}, Print: func() names.Print { return above.print }}) {
				return
			}
		}
	}
}

// mostAlike is how many folders in each other can look like one above them without being a link, as after a copy of a folder into itself. A server
// can also show a disk that follows links by itself and does not tell. With two links on it, there would be twice as many folders on each level.
const mostAlike = 5

// up returns the folder n steps above.
func (f *folder) up(n int) *folder {
	for ; n > 0; n-- {
		f = f.above
	}
	return f
}

// found is what was found in one folder.
type found struct {
	folder     *folder
	names      int       // how many its list had
	counts     wire.Walk // what it adds to the numbers of the walk
	hits       []wire.Hit
	folders    []*folder              // in it
	starts     map[wire.Location]bool // the named places in it. True: the walk has it, so nobody reads it by itself
	lost       *wire.ErrorPayload     // why something in it is missing, or nil
	isUnproven bool                   // no list of this server says whether it is whole
}

// read asks for a folder and looks through it. A finder that is nil adds up what is there, also if the place where it begins is a file.
// starts are all of these places.
func (f *finder) read(ctx context.Context, files Files, dir *folder, isStore bool, starts named) (*found, error) {
	listing, err := files.List(ctx, dir.at)
	is := &found{folder: dir, names: len(listing.Entries), starts: map[wire.Location]bool{}}
	isStart := dir.above == nil && dir.at.Path != ""
	// An object store has an empty list for every name, also for that of a file if the key may not ask about single ones.
	isDoubtful := err == nil && len(listing.Entries) == 0
	if isStart && (isDoubtful || f == nil && wire.CodeOf(err) == wire.CodeNotAFolder) {
		entry, lookErr := files.Look(ctx, dir.at)
		if isDoubtful && entry.Kind == wire.File {
			err = wire.Errorf(wire.CodeNotAFolder, "%q is a file and not a folder", dir.at.Path)
		}
		switch {
		case lookErr != nil: // also if the server lets nobody look: then nobody knows whether anything is there
			return nil, lookErr
		case err == nil || f != nil:
			// a folder, or a search, which needs one
		case entry.Kind == wire.Link:
			return nil, wire.Errorf(wire.CodeNotAFolder, "this is a link to a file; name that file")
		case entry.Kind != wire.File:
			return nil, err
		default:
			is.adds(entry)
			return is, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if n := names.LeadsBack(listing.Entries, listing.FollowsLinks, dir.way()); n > 0 && !listing.NoLoops {
		isSame, isKnown, err := files.IsSame(ctx, dir.up(n).at, dir.at)
		dir.alike = dir.above.alike + 1
		switch {
		case err != nil:
			return nil, err
		case isSame: // what is in it, the walk has above
			return is, nil
		case !isKnown || dir.alike > mostAlike:
			is.lost = &wire.ErrorPayload{Code: wire.CodeRemoteError, Message: "it looks like a folder above it, so this takes it for a link that leads back, and does not go into it"}
			return is, nil
		}
	}
	if dir.above != nil {
		is.counts.Folders = 1
	}
	switch {
	case listing.Complete:
	case listing.Lost == "" && len(listing.Dead) == 0:
		is.isUnproven = true
	default:
		is.lost = &wire.ErrorPayload{Code: wire.CodeRemoteError, Message: cmp.Or(listing.Lost, strings.Join(listing.Warnings, "; "), "the list is not complete")}
	}
	for _, e := range listing.Entries {
		if e.Kind == wire.Foreign { // no path leads to it, so nobody could do anything with it
			continue
		}
		if e.Kind == wire.Folder && names.IsTrash(e.Name) || names.IsTemporary(e.Name) || f != nil && !f.Hidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		is.adds(e)
		at := wire.Location{Connection: dir.at.Connection, Path: e.Path}
		if e.Kind == wire.Folder {
			is.folders = append(is.folders, &folder{at: at, mtime: e.MTime, above: dir, alike: dir.alike})
		}
		if len(starts) > 1 {
			for _, one := range starts[keyOfPlace(at)] {
				// Somebody can have typed PHOTOS for photos. If both are there, only the one with exactly this name says what it is.
				if _, isKnown := is.starts[one]; !isKnown || one == at {
					is.starts[one] = e.Kind == wire.Folder || e.Kind == wire.File
				}
			}
		}
		if f == nil {
			continue
		}
		shown := e
		if isStore && e.MTime == nil {
			shown.MTime = e.Listed // when the store has got the file. That of an FTP server is in the time of its country, which nobody knows.
		}
		switch fits, isKnown := f.fits(shown); {
		case !isKnown:
			is.counts.Unknown++
		case fits:
			is.hits = append(is.hits, wire.Hit{Entry: e, Connection: dir.at.Connection})
		}
	}
	if len(is.folders) > 0 {
		dir.print = names.PrintOf(listing.Entries)
	}
	return is, nil
}

// adds counts an entry if it is a file.
func (is *found) adds(e wire.Entry) {
	switch {
	case e.Kind != wire.File:
		return
	case e.Size == nil:
		is.counts.Unsized++
	default:
		is.counts.Bytes += *e.Size
	}
	is.counts.Files++
}

// finder says what a walk looks for.
type finder struct {
	wire.Find
	name      []rune // as keyOf writes it
	isPattern bool   // name describes the whole name
}

func newFinder(find wire.Find) *finder {
	return &finder{Find: find, name: []rune(keyOf(find.Name)), isPattern: strings.ContainsAny(find.Name, "*?")}
}

// keyOf returns the same text for all names that people take for the same one. Unlike for servers, that is so for the four letters i of
// Turkish too, and for letters with a mark: who types "calisma" also means "Çalışma". The web screens filter a folder by the same rule,
// see fold in ui/src/lib/match.ts, so a search below it finds what the filter has shown.
func keyOf(name string) string {
	plain := strings.Map(func(r rune) rune {
		switch {
		case r >= 0x300 && r <= 0x36f: // a mark, which stands after its letter in this form
			return -1
		case r == 'ı':
			return 'i'
		}
		return r
	}, norm.NFKD.String(name))
	return names.Key(plain, true)
}

// fits reports whether an entry is what somebody looks for. isKnown is false if everything fits that the server shows, and something else is
// not known.
func (f *finder) fits(e wire.Entry) (fits, isKnown bool) {
	hasSize, hasTime := f.Larger != nil || f.Smaller != nil, f.After != nil || f.Before != nil
	name := []rune(keyOf(e.Name))
	switch {
	case f.Kind != "" && e.Kind != f.Kind,
		f.isPattern && !matches(f.name, name),
		!f.isPattern && len(f.name) > 0 && !strings.Contains(string(name), string(f.name)),
		hasSize && e.Kind != wire.File,
		hasTime && e.Kind != wire.File && e.Kind != wire.Folder, // a link has a time of its own, which no list shows
		e.Size != nil && (f.Larger != nil && *e.Size <= *f.Larger || f.Smaller != nil && *e.Size >= *f.Smaller),
		e.MTime != nil && (f.After != nil && e.MTime.Before(*f.After) || f.Before != nil && !e.MTime.Before(*f.Before)):
		return false, true
	}
	return true, !(hasSize && e.Size == nil || hasTime && e.MTime == nil)
}

// matches reports whether a pattern describes a whole name: * stands for any characters, also none, and ? for one.
func matches(pattern, name []rune) bool {
	star, after := -1, 0 // where the last * is, and what comes after what it stands for
	p := 0
	for n := 0; n < len(name); {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, after = p, n
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == name[n]):
			p++
			n++
		case star >= 0: // it stands for one more
			after++
			p, n = star+1, after
		default:
			return false
		}
	}
	return !slices.ContainsFunc(pattern[p:], func(c rune) bool { return c != '*' })
}
