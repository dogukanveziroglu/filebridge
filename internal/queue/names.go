package queue

import (
	"cmp"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// folder knows which names are taken in one folder of a target: those that a listing has
// shown, and those that a transfer has already given to its own files.
type folder struct {
	ignoreCase bool
	// caseUnknown says that ignoring case is only a guess, see Names.
	caseUnknown bool
	slash       string             // see Names
	longest     int                // the same
	places      Places             // for placeOver
	taken       map[string][]taken // by key
	// step is how exactly the folder keeps the times of files, for an update; see judge.
	step time.Duration
}

// folderAt returns an empty folder of a target with these rules.
func (s *Service) folderAt(n Names) *folder {
	return &folder{ignoreCase: n.IgnoreCase, caseUnknown: n.CaseUnknown, slash: n.Slash, longest: n.Longest, places: s.places}
}

type taken struct {
	name string // as it is written there
	kind string
	// inside is the place of a folder of the same transfer, 0 for everything else.
	inside  int64
	existed bool // before the transfer
	// given is true if a file of the transfer has the name, or would have got it if it had been copied.
	given bool
	// Only for what a listing has shown, and only if the target tells.
	size  *int64
	mtime *time.Time
}

// slackTime is how much newer a source has to be than a file at the target, to count as changed
// since that was copied. Some servers keep only the minute.
const slackTime = time.Minute

// differsFrom says what tells a file at the target from the file that was to be copied there, or
// nothing. Many targets do not keep the time of a file, but have that of its copy. So the time proves
// something only if the source is newer.
func (t taken) differsFrom(it item, longest int) string {
	switch {
	case t.kind != file || it.kind != file || !t.existed:
	case isOtherSize(it.size, t.size, longest):
		if t.size == nil {
			return ", " + whyDamaged
		}
		return fmt.Sprintf(", but with another size (%d bytes there, %d here)", *t.size, *it.size)
	case t.mtime != nil && it.mtime != nil && it.mtime.Sub(*t.mtime) > slackTime:
		const format = "2006-01-02 15:04"
		return fmt.Sprintf(", but is older (%s there, %s here, in UTC)", t.mtime.UTC().Format(format), it.mtime.UTC().Format(format))
	}
	return ""
}

// what says what it is, unless it is a folder.
func (t taken) what() string {
	switch t.kind {
	case file:
		return "a file"
	case string(wire.Link):
		return "a symbolic link"
	}
	return "neither a file nor a folder"
}

func (f *folder) add(t taken) {
	if f.taken == nil {
		f.taken = map[string][]taken{}
	}
	k := key(t.name, f.ignoreCase)
	for i, other := range f.taken[k] {
		if other.name == t.name {
			f.taken[k][i] = t
			return
		}
	}
	f.taken[k] = append(f.taken[k], t)
}

// key is the key of the name that something from a source gets here.
func (f *folder) key(name string) string { return key(writeSlash(name, f.slash), f.ignoreCase) }

// find returns what has a name. A folder can have two that count as the same one, because the server
// tells them apart after all. Then the one in exactly this spelling goes first.
func (f *folder) find(name string) (taken, bool) {
	all := f.taken[key(name, f.ignoreCase)]
	for _, t := range all {
		if t.name == name {
			return t, true
		}
	}
	if len(all) == 0 {
		return taken{}, false
	}
	return all[len(all)-1], true
}

// isSpelledOtherwise reports whether the target has a name only in another spelling. That one can belong to
// another file of the same transfer.
func (f *folder) isSpelledOtherwise(name string) bool {
	name = writeSlash(name, f.slash)
	old, found := f.find(name)
	return found && old.name != name
}

// claim notes that a name in exactly this spelling belongs to a file of the transfer, although that was not
// copied. Otherwise the next file of this name would be compared with the same one at the target.
func (f *folder) claim(name string) {
	for i, t := range f.taken[key(name, f.ignoreCase)] {
		if t.name == name && t.kind == file {
			f.taken[key(name, f.ignoreCase)][i].given = true
		}
	}
}

// free returns the name itself if it is free, otherwise the first free one of "name (2).ext",
// "name (3).ext" and so on.
func (f *folder) free(name, kind string) string {
	result := name
	for i := 2; ; i++ {
		if _, found := f.find(result); !found {
			return result
		}
		result = withNumber(name, kind == file, i, f.longest)
	}
}

// Numbered returns "name (2).ext" for the number 2, as free does.
func Numbered(name string, isFile bool, number int) string {
	return withNumber(name, isFile, number, 0)
}

// NumberedToFit is Numbered for a file where a name can have at most so many bytes, as in an encrypted folder. It gets still shorter until
// fits takes it, or until nothing is left in front of the number.
func NumberedToFit(name string, number, longest int, fits func(name string) bool) string {
	for stem, ext := stemOf(name, true); ; stem = withoutLast(stem) {
		if name = numbered(stem, ext, number, cmp.Or(longest, longestName)); fits(name) || stem == "" {
			return name
		}
	}
}

func withNumber(name string, isFile bool, number, longest int) string {
	stem, ext := stemOf(name, isFile)
	return numbered(stem, ext, number, cmp.Or(longest, longestName))
}

func stemOf(name string, isFile bool) (stem, ext string) {
	// What follows the last dot of a folder, of a hidden file or of "Dr. Smith" is no
	// extension, nor is half a sentence.
	if e := path.Ext(name); isFile && e != name && !strings.Contains(e, " ") && len(e) < longestName/2 {
		return strings.TrimSuffix(name, e), e
	}
	return name, ""
}

func withoutLast(text string) string {
	_, last := utf8.DecodeLastRuneInString(text)
	return text[:len(text)-last]
}

// longestName is how many bytes a name can have on most disks and servers. Some count characters instead, in the way of
// UTF-16.
const longestName = 255

// numbered returns "stem (2).ext". It takes so much off the stem that this is no longer than names can be, or than the
// one without a number was.
func numbered(stem, ext string, number, longest int) string {
	characters := func(text string) int { return len(utf16.Encode([]rune(text))) }
	mostBytes, mostCharacters := max(longest, len(stem+ext)), max(longest, characters(stem+ext))
	for {
		name := fmt.Sprintf("%s (%d)%s", stem, number, ext)
		if stem == "" || len(name) <= mostBytes && characters(name) <= mostCharacters {
			return name
		}
		stem = withoutLast(stem)
	}
}

// key returns the same text for all names that a target may take for the same one.
func key(name string, ignoreCase bool) string { return names.Key(name, ignoreCase) }

// writeSlash returns a name with every ／ written as slash, unless that is empty. See Names.
func writeSlash(name, slash string) string { return names.WriteSlash(name, slash) }

// within reports whether a path is dir or something below it.
func within(at, dir string, ignoreCase bool) bool {
	return isIn(key(at, ignoreCase), key(dir, ignoreCase))
}

// isIn is within for the keys of two paths.
func isIn(at, dir string) bool {
	rest, found := strings.CutPrefix(at, dir)
	return found && (dir == "" || rest == "" || rest[0] == '/')
}

// join adds a name to the path of a folder, which is empty for the root of a connection.
func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// shown is a path as people write it. In the API, those of this computer have no slash in front.
func shown(at wire.Location) string {
	if at.Connection == wire.LocalID {
		return names.OnThisComputer(at.Path)
	}
	return at.Path
}

// split is the opposite of join.
func split(at string) (dir, name string) {
	i := strings.LastIndex(at, "/")
	if i < 0 {
		return "", at
	}
	return at[:i], at[i+1:]
}

// The kinds that the queue copies.
const (
	file = string(wire.File)
	dir  = string(wire.Folder)
)
