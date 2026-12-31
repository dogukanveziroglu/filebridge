package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const timeFormat = "2006-01-02 15:04:05"

// say prints text for people. Strings and errors among the arguments can come from a
// server, so they are escaped.
func say(w io.Writer, format string, args ...any) {
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			args[i] = escape(v)
		case error:
			args[i] = escape(v.Error())
		}
	}
	fmt.Fprintf(w, format, args...)
}

// sayLines prints a text of several lines, with something in front of each, and nothing for an empty one.
func sayLines(w io.Writer, before, text string) {
	for line := range strings.Lines(strings.TrimRight(text, "\t\r\n ")) {
		// Escaped tabs would be shown as codes.
		say(w, "%s%s\n", before, strings.ReplaceAll(strings.TrimRight(line, "\t\r\n"), "\t", "    "))
	}
}

// done confirms a command that has nothing else to show.
func (a *app) done(text string) {
	if !a.json {
		say(a.out, "%s\n", text)
	}
}

// escape makes characters visible that could control the terminal, change the order in which
// text is shown, or make two different names look the same. Everything else stays as it is.
// The web screens do it in the same way: see ui/src/lib/text.ts.
func escape(s string) string {
	last := rune(0)
	isHidden := func(r rune) bool {
		is := dangerous(r) || isSecond(last, r)
		last = r
		return is
	}
	if !strings.ContainsFunc(s, isHidden) {
		return s
	}
	last = 0
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case !isHidden(r) || r == utf8.RuneError && size > 1:
			b.WriteString(s[i : i+size])
		case r < utf8.RuneSelf || r == utf8.RuneError:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r > 0xffff:
			fmt.Fprintf(&b, `\U%08x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
		i += size
	}
	return b.String()
}

// dangerous is also true for the replacement character, because it stands for a byte that
// is not valid UTF-8. The two joiners and the signs that choose the look of an emoji are not,
// because some scripts and many emoji need them.
func dangerous(r rune) bool {
	switch {
	case isJoiner(r):
		return false
	case r == utf8.RuneError, r == '\u2028', r == '\u2029', r == '\u2800':
		return true
	}
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

func isJoiner(r rune) bool { return r == '\u200c' || r == '\u200d' || r == '\ufe0e' || r == '\ufe0f' }

// isSecond reports whether a sign that nobody can see stands behind another one. No text needs that, except for a joiner behind the look of an
// emoji, and with many of them a file can hide a whole program between two letters.
func isSecond(last, r rune) bool {
	return isJoiner(last) && isJoiner(r) && (last != '\ufe0f' || r != '\u200d')
}

// plainJSON does what escape does for a text in JSON, but in the way of JSON: a program reads the same as before, and a terminal does nothing with
// the names of a server. JSON itself writes out only the oldest control characters.
func plainJSON(text []byte) []byte {
	last := rune(0)
	var b []byte
	done := 0 // text[:done] is in b
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRune(text[i:])
		if r >= 0x7f && (dangerous(r) || isSecond(last, r)) && (r != utf8.RuneError || size > 1) {
			b = append(b, text[done:i]...)
			for _, unit := range utf16.Encode([]rune{r}) {
				b = fmt.Appendf(b, `\u%04x`, unit)
			}
			done = i + size
		}
		last = r
		i += size
	}
	if done == 0 {
		return text
	}
	return append(b, text[done:]...)
}

// encode prints a value as JSON.
func (a *app) encode(value any) error {
	text, err := json.Marshal(value)
	if err == nil {
		_, err = fmt.Fprintf(a.out, "%s\n", plainJSON(text))
	}
	return err
}

// command returns a command line of this program that works for the same home folder.
func (a *app) command(args ...string) string {
	line := "filebridge"
	if a.home != "" {
		folder := a.home
		// The full path, because the engine passes the line on to clients in other folders.
		if full, err := filepath.Abs(folder); err == nil {
			folder = full
		}
		line += " --home " + quote(folder)
	}
	return line + " " + strings.Join(args, " ")
}

// quote protects a word from the shell.
func quote(s string) string {
	if runtime.GOOS == "windows" {
		return quoteOnWindows(s)
	}
	if !strings.ContainsAny(s, " \t\n'\"\\$&|;<>()*?[]#~`!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// quoteOnWindows is quote for cmd and for PowerShell, because nobody can know which of them reads the line. Both take a \ as it is, and a word
// in double quotes. But cmd knows no other quotes, and PowerShell puts something in the place of a $ and a ` in these. A word with one of them,
// or with a double quote, is written for PowerShell alone, where a quote in it is doubled. For PowerShell, the curly ones are quotes too.
func quoteOnWindows(s string) string {
	const special = "$`\"\u201c\u201d\u201e"
	isPlain := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || strings.ContainsRune(`\/:._-+=~`, r)
	}
	switch {
	case s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !isPlain(r) }) && !strings.HasPrefix(s, "-") && !strings.HasPrefix(s, "~"):
		return s
	case !strings.ContainsAny(s, special):
		// Before a quote, the program itself would read \" as a quote and \\ as one \. PowerShell 7 does that by itself, and then has one too many.
		return `"` + s + strings.Repeat(`\`, len(s)-len(strings.TrimRight(s, `\`))) + `"`
	}
	return "'" + strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b").Replace(s) + "'"
}
