package compare

import (
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Out says whether something is left out of a comparison, and what that means for the folder around it when that is to be deleted.
type Out int

// The answers of Rules.LeaveOut.
const (
	In        Out = iota // it is compared
	Holds                // left out, and the folder around it stays
	GoesAlong            // left out, and goes with the folder around it
)

// ofSystems are the files that each computer makes by itself. A folder with such a name in it goes with everything else if nobody would miss
// them. The others can hold what people have deleted or lost.
var ofSystems = slices.Concat(
	patternsFor(GoesAlong, ".DS_Store", "._*", "Thumbs.db", "desktop.ini", "~$*"),
	patternsFor(Holds, ".Trash-*", ".Trashes", ".Spotlight-V100", ".fseventsd", "$RECYCLE.BIN", "System Volume Information", "lost+found"),
)

// patternsFor is for patterns that are certainly right.
func patternsFor(out Out, lines ...string) []pattern {
	patterns := make([]pattern, len(lines))
	for i, line := range lines {
		p, err := parse(line)
		if err != nil {
			panic(line + ": " + err.Error())
		}
		p.out, p.filesOnly, p.line = out, out == GoesAlong, -1
		patterns[i] = p
	}
	return patterns
}

// Patterns reads the rules of a user, one pattern in each line, and adds what is always left out by its name. The error names the line. A path
// is relative to the sides, and what is in a folder that is left out is left out too.
func Patterns(lines []string, withSystemFiles bool) (func(path string, isFolder bool) Out, error) {
	which, err := Which(lines, withSystemFiles)
	if err != nil {
		return nil, err
	}
	return func(path string, isFolder bool) Out {
		out, _ := which(path, isFolder)
		return out
	}, nil
}

// Which is Patterns, and also says which line leaves something out, counted from 0. It is -1 if none of the user does.
func Which(lines []string, withSystemFiles bool) (func(path string, isFolder bool) (out Out, line int), error) {
	var patterns []pattern
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		p, err := parse(line)
		if err != nil {
			return nil, wire.Errorf(wire.CodeBadRequest, "line %d, %q: %w", i+1, line, err).WithLine(i + 1)
		}
		p.line = i
		patterns = append(patterns, p)
	}
	if !withSystemFiles {
		patterns = append(patterns, ofSystems...) // after those of the user, which never go along
	}
	key := Key(true)
	return func(path string, isFolder bool) (Out, int) {
		if path == "" {
			return In, -1
		}
		all := strings.Split(path, "/")
		way := make([][]rune, 0, len(all))
		for i, name := range all {
			isFolder := isFolder || i < len(all)-1
			switch {
			case isFolder && names.IsTrash(name):
				return GoesAlong, -1
			case names.IsTemporary(name):
				return Holds, -1
			}
			way = append(way, letters(key(name)))
			for _, p := range patterns {
				if p.fits(way, isFolder) {
					return p.out, p.line
				}
			}
		}
		return In, -1
	}, nil
}

// pattern is one rule. Its parts are between slashes, and anyDepth is one of them.
type pattern struct {
	parts [][]rune
	// foldersOnly is for a slash at the end. filesOnly is for system files that go along with a folder: nobody knows what is in a folder with
	// such a name, so that is compared like every other.
	foldersOnly, filesOnly bool
	out                    Out
	line                   int // of the user, or -1
}

// anyDepth stands for ** in place of a name: any number of folders, also none.
var anyDepth []rune

// These stand for * and ? in a part. No letter has such a number.
const (
	anyText   rune = -1
	anyLetter rune = -2
)

func parse(line string) (pattern, error) {
	text, isAnchored := strings.CutPrefix(line, "/")
	text, foldersOnly := strings.CutSuffix(text, "/")
	p := pattern{foldersOnly: foldersOnly, out: Holds}
	if text == "" {
		return p, errors.New("it names nothing")
	}
	if !isAnchored {
		p.parts = append(p.parts, anyDepth)
	}
	for part := range strings.SplitSeq(text, "/") {
		switch part {
		case "":
			return p, errors.New("there is no name between two slashes")
		case ".", "..":
			return p, errors.New(`no file or folder has the name "." or ".."`)
		case "**":
			p.parts = append(p.parts, anyDepth)
			continue
		}
		read, err := parsePart(part)
		if err != nil {
			return p, err
		}
		p.parts = append(p.parts, read)
	}
	if strings.HasSuffix("/"+text, "/**") {
		p.parts = append(p.parts, []rune{anyText}) // everything in the folder, but not the folder itself
	}
	return p, nil
}

func parsePart(part string) ([]rune, error) {
	var read []rune
	var literal strings.Builder
	key := Key(true)
	end := func() {
		read = append(read, letters(key(literal.String()))...)
		literal.Reset()
	}
	for i := 0; i < len(part); i++ {
		switch c := part[i]; c {
		case '*':
			end()
			read = append(read, anyText)
		case '?':
			end()
			read = append(read, anyLetter)
		case '\\':
			i++
			if i == len(part) || !strings.ContainsRune(`*?\`, rune(part[i])) {
				return nil, errors.New(`a backslash can only stand before *, ? or another backslash; between folders there is a "/"`)
			}
			literal.WriteByte(part[i])
		default:
			literal.WriteByte(c)
		}
	}
	end()
	return read, nil
}

// letters returns the characters of a key. A byte that is not UTF-8 counts as one that nothing else has.
func letters(key string) []rune {
	all := make([]rune, 0, len(key))
	for i := 0; i < len(key); {
		r, size := utf8.DecodeRuneInString(key[i:])
		if r == utf8.RuneError && size == 1 {
			r = utf8.MaxRune + 1 + rune(key[i])
		}
		all = append(all, r)
		i += size
	}
	return all
}

// fits reports whether the pattern is about exactly this path.
func (p pattern) fits(way [][]rune, isFolder bool) bool {
	if p.foldersOnly && !isFolder || p.filesOnly && isFolder {
		return false
	}
	return align(len(p.parts), len(way),
		func(i int) bool { return p.parts[i] == nil },
		func(i, j int) bool {
			part, name := p.parts[i], way[j]
			return align(len(part), len(name),
				func(i int) bool { return part[i] == anyText },
				func(i, j int) bool { return part[i] == anyLetter || part[i] == name[j] })
		})
}

// align reports whether m signs in a row stand for n things in a row. isAny says which signs stand for any number of things, and are whether
// another one stands for a certain thing. If something does not fit, only the last isAny has to take one thing more, so this is never slow.
func align(m, n int, isAny func(i int) bool, are func(i, j int) bool) bool {
	i, j, last, from := 0, 0, -1, 0
	for j < n {
		switch {
		case i < m && isAny(i):
			last, from = i, j
			i++
		case i < m && are(i, j):
			i++
			j++
		case last >= 0:
			from++
			i, j = last+1, from
		default:
			return false
		}
	}
	for i < m && isAny(i) {
		i++
	}
	return i == m
}
