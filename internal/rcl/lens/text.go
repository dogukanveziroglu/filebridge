package lens

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// word is a path at the server that a text can name, and the one that the user knows.
type word struct {
	from, to string
	isThing  bool   // it is the place itself, or has an encrypted name, so it can be no other word of the text
	in       Place  // opens what comes behind it, if that is encrypted
	above    string // the name of the folder, if what comes behind it can depend on that
}

// textOf looks for the folders on which the places are built. What comes behind them stays, as far as it has no other name there. A folder
// that has no name for the user keeps its own one: “docs” is missing says more than “” is missing.
func textOf(text string, places ...Place) string {
	words := wordsOf(places)
	var out strings.Builder
	for last := ' '; text != ""; {
		shown, size := "", 0
		if !isInName(last) && !strings.ContainsRune("/-_.", last) { // in a longer path or name it is something else
			shown, size = turnedWord(text, last, words, places)
		}
		if size > 0 {
			last = 'x'
		} else {
			last, size = utf8.DecodeRuneInString(text)
			shown = text[:size]
		}
		out.WriteString(shown)
		text = text[size:]
	}
	return out.String()
}

func isInName(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func isQuote(r rune) bool { return r == '"' || r == '“' || r == '”' }

// wordsOf returns what to look for, in this order.
func wordsOf(places []Place) (words []word) {
	add := func(w word) {
		if w.from == "" || w.from == w.to && !w.in.IsSealed() {
			return
		}
		add := func(w word) {
			words = append(words, w)
			if quoted := inQuotes(w.from); quoted != w.from {
				w.from, w.to = quoted, inQuotes(w.to)
				words = append(words, w)
			}
		}
		add(w)
		if w.in.disk != "" { // an error of a disk has the whole path
			w.from = w.in.disk + w.from
			add(w)
		}
	}
	for _, p := range places {
		if p.Location == p.Asked {
			continue
		}
		around := word{from: p.Base, to: p.shownBase()}
		if p.Base == "" { // it is built on a whole connection, so there is only the first name of the place to look for
			around.from = cut(p.Path, 1)
			around.to = below(around.to, cut(after(p.Asked.Path, deep(around.to)), 1))
			around.above = around.from
		}
		if p.IsSealed() {
			around.in = p
			if p.Path != p.Base {
				add(word{from: p.Path, to: p.Asked.Path, isThing: true, in: p, above: lastOf(p.Path)})
			}
		}
		add(around)
	}
	longestFirst := func(a, b word) int { return len(b.from) - len(a.from) }
	slices.SortStableFunc(words, longestFirst)
	// The folder of a reference and those above it have no path in the connection that somebody has asked for. So the text gets the one at the
	// server with readable names, if no other place knows better.
	known := len(words)
	for _, p := range places {
		for n := range deep(p.Base) {
			if name, plain := cut(p.Base, n+1), cut(p.plainBase, n+1); name != plain {
				add(word{from: name, to: plain, isThing: true, in: Place{disk: p.disk}})
			}
		}
	}
	slices.SortStableFunc(words[known:], longestFirst)
	return words
}

// turnedWord returns what the user has to see for the beginning of a text, and how long that is there, or 0. last is what comes before it.
func turnedWord(text string, last rune, words []word, places []Place) (shown string, size int) {
	for _, w := range words {
		rest, isIt := strings.CutPrefix(text, w.from)
		if !isIt {
			continue
		}
		next, _ := utf8.DecodeRuneInString(rest)
		switch {
		case next == '/':
			opened, size := "", 0
			if w.in.IsSealed() {
				opened, size = w.in.openedText(rest[1:], w.above, last == '"')
			}
			if w.to != "" && size == 0 {
				return w.to, len(w.from)
			}
			return below(w.to, opened), len(w.from) + 1 + size
		case w.to != "" && isQuote(last) && isQuote(next), w.isThing && isEnd(rest): // without quotes, a single name can be any word
			return w.to, len(w.from)
		}
	}
	if isQuote(last) { // a name alone, as in a warning about a list
		for _, p := range places {
			if !slices.ContainsFunc(p.keys, (*Key).HidesNames) {
				continue
			}
			shown, size := p.openedText(text, "", last == '"')
			if next, _ := utf8.DecodeRuneInString(text[size:]); size > 0 && isQuote(next) {
				return shown, size
			}
		}
	}
	return "", 0
}

// isEnd reports whether a name can end where a text goes on like this.
func isEnd(text string) bool {
	next, size := utf8.DecodeRuneInString(text)
	if next == '.' {
		next, _ = utf8.DecodeRuneInString(text[size:])
	}
	return !isInName(next) && next != '-' && next != '_'
}

// openedText opens the names of a path at the beginning of a text, one by one, and returns how long they are there. It ends at the first one
// that does not open. isQuoted: the path is written as %q does it.
func (p Place) openedText(text, above string, isQuoted bool) (shown string, size int) {
	open := func(text string, kind wire.EntryKind) (plain string, ok bool) {
		if isQuoted {
			name, err := strconv.Unquote(`"` + text + `"`)
			if err != nil {
				return "", false
			}
			text = name
		}
		plain, is := p.opened(above, text, kind)
		if isQuoted {
			plain = inQuotes(plain)
		}
		return plain, is == isOpen
	}
	for {
		rest := text[size:]
		ends := endsIn(rest, isQuoted)
		if name := rest[:ends[0]]; strings.HasPrefix(rest[ends[0]:], "/") {
			if plain, ok := open(name, wire.Folder); ok {
				shown, size, above = shown+plain+"/", size+len(name)+1, name
				continue
			}
		}
		for _, kind := range []wire.EntryKind{wire.File, wire.Folder} {
			for _, end := range ends {
				if plain, ok := open(rest[:end], kind); ok && end > 0 {
					return shown + plain, size + end
				}
			}
		}
		return shown, size
	}
}

// endsIn returns where a name at the beginning of a text can end, the last place first. It can have spaces, so nobody knows that.
func endsIn(text string, isQuoted bool) []int {
	ends, isEscaped, end := []int{}, false, len(text)
	for i, r := range text {
		if isEscaped {
			isEscaped = false
			continue
		}
		if isEscaped = isQuoted && r == '\\'; r == '/' || r == '\n' || isQuote(r) {
			end = i
			break
		}
		if i > 0 && !isInName(r) {
			ends = append(ends, i)
		}
	}
	ends = append(ends, end)
	slices.Reverse(ends)
	return ends
}

// inQuotes returns how %q writes a path, without the quotes.
func inQuotes(path string) string {
	quoted := strconv.Quote(path)
	return quoted[1 : len(quoted)-1]
}
