package tray

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/visible"
)

const (
	maxName = 40  // characters of a name
	maxLine = 120 // and of a whole line
)

// name is a name of a connection, a folder or a job in a line. It can come from a file of somebody else.
func name(s string) string { return cut(visible.Text(strings.TrimSpace(s)), maxName) }

// cut shortens a text, and never leaves a sign alone that belongs to the letter in front of it.
func cut(s string, most int) string {
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	letters := []rune(s)[:most]
	for len(letters) > 0 && belongs([]rune(s)[len(letters)]) {
		letters = letters[:len(letters)-1]
	}
	return strings.TrimSpace(string(letters[:max(0, len(letters)-1)])) + "…"
}

// wrap breaks a text into lines, between its words if they are not too long. What has no room is cut off.
func wrap(s string, most, lines int) (all []string) {
	for s != "" {
		if len(all) == lines-1 || utf8.RuneCountInString(s) <= most {
			return append(all, cut(s, most))
		}
		letters := []rune(s)
		at := most
		for at > most/2 && letters[at] != ' ' {
			at--
		}
		if letters[at] != ' ' { // one long word
			for at = most; belongs(letters[at]); at-- {
				if at == most/2 {
					break
				}
			}
		}
		all = append(all, strings.TrimSpace(string(letters[:at])))
		s = strings.TrimSpace(string(letters[at:]))
	}
	return all
}

// belongs reports whether a character changes the one in front of it.
func belongs(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Mc, unicode.Variation_Selector) || r == '\u200d' || r >= 0x1f3fb && r <= 0x1f3ff
}

func quoted(s string) string { return "“" + name(s) + "”" }

func count(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return grouped(n) + " " + many
}

// grouped writes a number as the screens do: 12,345.
func grouped(n int64) string {
	text := fmt.Sprint(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}

// timeLeft is a rough guess, because the speed changes all the time.
func timeLeft(d time.Duration) string {
	switch minutes := int64(math.Round(d.Minutes())); {
	case d < 50*time.Second:
		return "less than a minute left"
	case minutes < 90:
		return count(max(1, minutes), "minute", "minutes") + " left"
	case d < 36*time.Hour:
		return count(int64(math.Round(d.Hours())), "hour", "hours") + " left"
	}
	return count(int64(math.Round(d.Hours()/24)), "day", "days") + " left"
}
