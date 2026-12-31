package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/visible"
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

// escape makes characters visible that nobody would see, or that could do something to a terminal.
func escape(s string) string { return visible.Text(s) }

// plainJSON does what escape does for a text in JSON, but in the way of JSON: a program reads the same as before, and a terminal does nothing with
// the names of a server. JSON itself writes out only the oldest control characters.
func plainJSON(text []byte) []byte {
	last := rune(0)
	var b []byte
	done := 0 // text[:done] is in b
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRune(text[i:])
		if r >= 0x7f && visible.IsHidden(last, r) && (r != utf8.RuneError || size > 1) {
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

// called is what starts this program in the lines that it prints for people.
var called = "filebridge"

// calledAs returns the first word of the command line as somebody can type it again, if the file has another name, such as
// ./filebridge-darwin-arm64 after a download. Nothing else would start it. PowerShell gives the full path in its place.
func calledAs(word string) string {
	here, _ := os.Getwd()
	return calledIn(here, word)
}

func calledIn(here, word string) string {
	folder, name := filepath.Split(word)
	if name == "" || strings.TrimSuffix(strings.ToLower(name), ".exe") == "filebridge" {
		return "filebridge"
	}
	isFull := filepath.IsAbs(word)
	if isFull && filepath.Clean(folder) == here {
		word = "." + string(filepath.Separator) + name
	}
	line := quote(word)
	if runtime.GOOS == "windows" && line != word && isFull {
		line = "& " + line // PowerShell takes a word in quotes for a text. For cmd, which leaves the word as it was typed, this would be wrong
	}
	return line
}

// calledAnywhere is calledAs for somebody in another folder.
func calledAnywhere(word string) string {
	if folder, _ := filepath.Split(word); folder != "" {
		if full, err := filepath.Abs(word); err == nil {
			word = full
		}
	}
	return calledIn("", word)
}

// command returns a command line of this program that works for the same home folder.
func (a *app) command(args ...string) string { return a.lineOf(called, args) }

// commandAnywhere is command for the clients of an engine, to which it passes the line on.
func (a *app) commandAnywhere(args ...string) string {
	return a.lineOf(calledAnywhere(os.Args[0]), args)
}

func (a *app) lineOf(line string, args []string) string {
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
	// {a,b} would be two words, and zsh looks for a program with the name behind a = at the beginning.
	if !strings.ContainsAny(s, " \t\n'\"\\$&|;<>()*?[]{}#~`!^") && !strings.HasPrefix(s, "=") {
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
