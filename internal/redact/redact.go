// Package redact removes known secrets from log lines and error messages.
package redact

import (
	"cmp"
	"encoding/json"
	"html"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// minLength is the length of the shortest secret that is removed. Shorter ones
	// would turn too much ordinary text into masks.
	minLength = 4
	mask      = "[redacted]"
	// maxLevels is how often a text can be escaped. A server escapes its answer, and a library, an
	// error of rclone and a line of its log can each put it in quotes again.
	maxLevels = 4
)

// Redactor knows the secrets of the running engine. It is safe for concurrent use.
type Redactor struct {
	mu sync.Mutex // serialises Add; readers never take it
	// known is replaced and never changed, so that logging does not wait for Add.
	known atomic.Pointer[index]
}

// New returns an empty Redactor.
func New() *Redactor { return &Redactor{} }

// Add registers secrets. Values shorter than 4 characters are ignored. The forms they
// have in URLs, JSON and HTML are covered automatically; obscured forms must be added by
// the caller.
func (r *Redactor) Add(secrets ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := make(index)
	if old := r.known.Load(); old != nil {
		next = maps.Clone(*old)
	}
	changed := false
	for _, secret := range secrets {
		if utf8.RuneCountInString(secret) < minLength {
			continue
		}
		for _, form := range forms(secret) {
			changed = next.add(form) || changed
		}
	}
	if changed {
		r.known.Store(&next)
	}
}

// String returns s with every known secret replaced, and with the keys in addresses, which nobody has to register.
func (r *Redactor) String(s string) string {
	var known index
	if all := r.known.Load(); all != nil {
		known = *all
	}
	find := func(text string) []span { return append(known.findEncoded(text), findUnknown(text)...) }
	found := find(s)
	text, offsets := s, []int(nil)
	for range maxLevels {
		if !strings.ContainsAny(text, `\&`) {
			break
		}
		plain, inText := unescape(text, textChar)
		if plain == text {
			break
		}
		if offsets != nil { // text is itself the result of a level
			for i, at := range inText {
				inText[i] = offsets[at]
			}
		}
		text, offsets = plain, inText
		found = append(found, inOriginal(find(text), offsets)...)
	}
	if len(found) == 0 {
		return s
	}
	slices.SortFunc(found, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	var b strings.Builder
	done := 0 // s[:done] has been written or masked
	for _, f := range found {
		if f.start >= done {
			b.WriteString(s[done:f.start])
			b.WriteString(mask)
		}
		// Secrets that overlap in s share one mask, or the end of one would remain.
		done = max(done, f.end)
	}
	b.WriteString(s[done:])
	return b.String()
}

// index holds secrets by their first bytes, longest first. The cost of a search
// therefore does not grow with their number, which matters because every refreshed
// token adds one.
type index map[[minLength]byte][]string

// add reports whether the secret is new.
func (x index) add(secret string) bool {
	key := [minLength]byte([]byte(secret[:minLength]))
	if slices.Contains(x[key], secret) {
		return false
	}
	// Append to a copy: the old slice belongs to an index that is in use.
	list := append(slices.Clone(x[key]), secret)
	slices.SortFunc(list, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	x[key] = list
	return true
}

// span is a part of a string, as byte offsets.
type span struct{ start, end int }

// inOriginal moves spans of an unescaped text to the text it was made from.
func inOriginal(found []span, offsets []int) []span {
	for i, f := range found {
		found[i] = span{offsets[f.start], offsets[f.end]}
	}
	return found
}

// findEncoded returns the secrets in s, also those in URL encoding.
func (x index) findEncoded(s string) []span {
	found := x.find(s)
	if strings.ContainsAny(s, "%+") {
		// Programs disagree on which characters to escape and how to write them, so the
		// search runs on the unescaped text instead of trying all forms.
		plain, offsets := unescape(s, urlChar)
		found = append(found, inOriginal(x.find(plain), offsets)...)
	}
	return found
}

// find returns the longest secret at every position of s.
func (x index) find(s string) []span {
	var found []span
	for i := 0; i+minLength <= len(s); i++ {
		for _, secret := range x[[minLength]byte([]byte(s[i:i+minLength]))] {
			if strings.HasPrefix(s[i:], secret) {
				found = append(found, span{i, i + len(secret)})
				break
			}
		}
	}
	return found
}

// forms returns the spellings of a secret that find looks for.
func forms(secret string) []string {
	quoted := strconv.Quote(secret)
	list := []string{
		secret,
		// urlChar turns every plus sign into a space.
		strings.ReplaceAll(secret, "+", " "),
		// Error texts often quote what they repeat, and servers answer in JSON. Both can
		// be inside a URL, too.
		quoted[1 : len(quoted)-1],
	}
	if b, err := json.Marshal(secret); err == nil {
		list = append(list, string(b[1:len(b)-1]))
	}
	// In HTML a backslash stands for itself, and in JSON an ampersand does, but textChar
	// undoes both.
	if plain, _ := unescape(secret, textChar); utf8.RuneCountInString(plain) >= minLength {
		list = append(list, plain)
	}
	return list
}

// unescape undoes an encoding. The function next reads the first character of a text: what
// it stands for, and how many bytes it takes there. offsets[i] is the position in s of byte
// i of the result, and the last element is the length of s.
func unescape(s string, next func(string) (string, int)) (plain string, offsets []int) {
	b := make([]byte, 0, len(s))
	offsets = make([]int, 0, len(s)+1)
	for i := 0; i < len(s); {
		c, width := next(s[i:])
		for range len(c) {
			offsets = append(offsets, i)
		}
		b = append(b, c...)
		i += width
	}
	return string(b), append(offsets, len(s))
}

// urlChar reads a character in URL encoding.
func urlChar(s string) (string, int) {
	switch {
	case s[0] == '+':
		return " ", 1
	case s[0] == '%' && len(s) >= 3:
		if v, err := strconv.ParseUint(s[1:3], 16, 8); err == nil {
			return string([]byte{byte(v)}), 3
		}
	}
	return s[:1], 1
}

// textChar reads a character of a JSON string or of HTML. Programs differ in what they
// escape there: PHP writes a slash as \/, and many write every letter outside ASCII as \u015f.
func textChar(s string) (string, int) {
	switch {
	case s[0] == '&':
		// Longer names exist only for rare mathematical signs.
		end := strings.IndexByte(s[:min(len(s), 12)], ';')
		if c := html.UnescapeString(s[:end+1]); utf8.RuneCountInString(c) == 1 {
			return c, end + 1
		}
	case s[0] == '\\' && len(s) >= 2:
		if c, ok := jsonEscapes[s[1]]; ok {
			return c, 2
		}
		if r, ok := codeUnit(s); ok {
			// Characters beyond 16 bits, such as emoji, are written as two units.
			low, _ := codeUnit(s[6:])
			if pair := utf16.DecodeRune(r, low); pair != utf8.RuneError {
				return string(pair), 12
			}
			return string(r), 6
		}
	}
	return s[:1], 1
}

var jsonEscapes = map[byte]string{
	'"': `"`, '\\': `\`, '/': "/", 'b': "\b", 'f': "\f", 'n': "\n", 'r': "\r", 't': "\t",
}

// codeUnit reads an escape like \u015f at the start of s.
func codeUnit(s string) (rune, bool) {
	if len(s) < 6 || s[:2] != `\u` {
		return 0, false
	}
	v, err := strconv.ParseUint(s[2:6], 16, 16)
	return rune(v), err == nil
}
