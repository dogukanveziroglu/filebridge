package rcloneconf

import (
	"regexp"
	"strconv"
	"strings"
)

// The names that goconfig, the reader of rclone, uses for itself.
const (
	defaults = "DEFAULT" // the section of the keys before the first connection
	marker   = " "       // a key that every section has which stands in the file
)

// file is a configuration as it stands there.
type file struct {
	sections []*section // in their order
	byName   map[string]*section
	filled   int64 // what is left of maxFilled
	options  int   // what is left of maxOptions
}

type section struct {
	name string
	line int      // where it begins
	keys []string // in their order
	raw  map[string]string
	done map[string]result // the values that are filled in already
}

type result struct {
	text string
	ok   bool
}

// parse splits a file as goconfig does it. That package has no part in this, because its errors repeat the line, it does not
// tell the number of the line, and some of its functions write the file to the temporary folder.
func parse(text string) (*file, error) {
	f := &file{byName: map[string]*section{}, filled: maxFilled, options: maxOptions}
	name, count, n := defaults, 1, 0
	for line := range strings.Lines(strings.TrimPrefix(text, "\ufeff")) {
		n++
		line = strings.TrimSpace(line)
		switch {
		case line == "" || line[0] == '#' || line[0] == ';':
		case line[0] == '[' && line[len(line)-1] == ']':
			name = strings.TrimSpace(line[1 : len(line)-1])
			f.set(name, marker, marker, n)
			count = 1
		case name == "":
			return nil, LineError{n}
		default:
			key, value, ok := split(line)
			if !ok {
				return nil, LineError{n}
			}
			if key == "-" { // an entry of a list without names
				key = "#" + strconv.Itoa(count)
				count++
			}
			f.set(name, key, value, n)
		}
	}
	return f, nil
}

func (f *file) set(name, key, value string, line int) {
	if name == "" {
		name = defaults
	}
	if key == "" {
		return
	}
	s := f.byName[name]
	if s == nil {
		s = &section{name: name, line: line, raw: map[string]string{}, done: map[string]result{}}
		f.byName[name] = s
		f.sections = append(f.sections, s)
	}
	if _, ok := s.raw[key]; !ok {
		s.keys = append(s.keys, key)
	}
	s.raw[key] = value
}

// split returns the key and the value of a line. Both can stand in ` or """, a key also in ".
func split(line string) (key, value string, ok bool) {
	quote := ""
	switch {
	case len(line) >= 6 && strings.HasPrefix(line, `"""`):
		quote = `"""`
	case line[0] == '"' || line[0] == '`':
		quote = line[:1]
	}
	rest := line[len(quote):]
	if quote != "" {
		if key, rest, ok = strings.Cut(rest, quote); !ok {
			return "", "", false
		}
	}
	i := strings.IndexAny(rest, "=:")
	if i < 0 || i == 0 && quote == "" {
		return "", "", false
	}
	if quote == "" {
		key = strings.TrimSpace(rest[:i])
	}
	value = strings.TrimSpace(rest[i+1:])
	switch {
	case len(value) >= 2 && value[0] == '`':
		quote = "`"
	case len(value) >= 6 && strings.HasPrefix(value, `"""`):
		quote = `"""`
	default:
		return key, value, true
	}
	value = value[len(quote):]
	end := strings.LastIndex(value, quote)
	if end < 0 {
		return "", "", false
	}
	return key, value[:end], true
}

// parent returns the section from which rclone takes what a section does not have: "nas" for "nas.work".
func (f *file) parent(s *section) *section {
	i := strings.LastIndexByte(s.name, '.')
	if i < 0 {
		return nil
	}
	if i == 0 {
		return f.byName[defaults]
	}
	return f.byName[s.name[:i]]
}

// value returns the value of a key that the section has. ok is false if it gets too large, or if there are more than maxDepth
// values in each other, as in a circle.
func (f *file) value(s *section, key string, depth int) (text string, ok bool) {
	if r, ok := s.done[key]; ok {
		return r.text, r.ok
	}
	text, ok = f.fill(s, s.raw[key], depth)
	s.done[key] = result{text, ok}
	return text, ok
}

var reference = regexp.MustCompile(`%\(([^\)]+)\)s`)

// fill puts other values in the place of %(key)s, first those before the first connection and then those of the section.
func (f *file) fill(s *section, text string, depth int) (string, bool) {
	if depth > maxDepth {
		return "", false
	}
	for range 200 { // rclone leaves the rest as it is too
		ref := reference.FindString(text)
		if ref == "" {
			break
		}
		// rclone cuts off these characters, however many there are, and not these two words: %(hosts)s is "host".
		key := strings.TrimRight(strings.TrimLeft(ref, "%("), ")s")
		value := ""
		if d := f.byName[defaults]; d != nil && has(d, key) {
			var ok bool
			if value, ok = f.value(d, key, depth+1); !ok {
				return "", false
			}
		} else {
			value = s.raw[key]
		}
		// The new size can be more than an int takes on a computer with 32 bits.
		size := int64(len(text)) + int64(strings.Count(text, ref))*int64(len(value)-len(ref))
		if f.filled -= int64(len(text)) + size; size > maxValue || f.filled < 0 {
			return "", false
		}
		text = strings.ReplaceAll(text, ref, value)
	}
	return text, true
}

func has(s *section, key string) bool {
	_, ok := s.raw[key]
	return ok
}
