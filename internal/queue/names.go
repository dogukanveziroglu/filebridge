package queue

import (
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// folder knows which names are taken in one folder of a target: those that a listing has
// shown, and those that a transfer has already given to its own files.
type folder struct {
	ignoreCase bool
	slash      string           // see Names
	taken      map[string]taken // by key
}

type taken struct {
	name string // as it is written there
	kind string
	// inside is the place of a folder of the same transfer, 0 for everything else.
	inside  int64
	existed bool // before the transfer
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
func (t taken) differsFrom(it item) string {
	switch {
	case t.kind != file || it.kind != file || !t.existed:
	case t.size != nil && it.size != nil && *t.size != *it.size:
		return fmt.Sprintf(", but with another size (%d bytes there, %d here)", *t.size, *it.size)
	case t.mtime != nil && it.mtime != nil && it.mtime.Sub(*t.mtime) > slackTime:
		const format = "2006-01-02 15:04"
		return fmt.Sprintf(", but is older (%s there, %s here, in UTC)", t.mtime.UTC().Format(format), it.mtime.UTC().Format(format))
	}
	return ""
}

func (f *folder) add(t taken) {
	if f.taken == nil {
		f.taken = map[string]taken{}
	}
	f.taken[key(t.name, f.ignoreCase)] = t
}

func (f *folder) find(name string) (taken, bool) {
	t, found := f.taken[key(name, f.ignoreCase)]
	return t, found
}

// free returns the name itself if it is free, otherwise the first free one of "name (2).ext",
// "name (3).ext" and so on.
func (f *folder) free(name, kind string) string {
	stem, ext := name, ""
	// What follows the last dot of a folder, of a hidden file or of "Dr. Smith" is no
	// extension.
	if e := path.Ext(name); kind == file && e != name && !strings.Contains(e, " ") {
		stem, ext = strings.TrimSuffix(name, e), e
	}
	result := name
	for i := 2; ; i++ {
		if _, found := f.find(result); !found {
			return result
		}
		result = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
}

// key returns the same text for all names that a target may take for the same one. Some
// servers and macOS write "é" as two characters.
func key(name string, ignoreCase bool) string {
	name = norm.NFC.String(name)
	if ignoreCase {
		name = strings.Map(foldCase, name)
	}
	return name
}

// foldCase returns the smallest of the characters that differ only in case.
func foldCase(r rune) rune {
	smallest := r
	for other := unicode.SimpleFold(r); other != r; other = unicode.SimpleFold(other) {
		smallest = min(smallest, other)
	}
	return smallest
}

// writeSlash returns a name with every ／ written as slash, unless that is empty. See Names.
func writeSlash(name, slash string) string {
	if slash == "" {
		return name
	}
	return strings.NewReplacer("‛‛", "‛‛", "‛／", slash, "／", slash).Replace(name)
}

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
		return "/" + at.Path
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
