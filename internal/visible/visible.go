// Package visible writes texts that can come from a server or from a file of somebody else in a way that shows everything in them. The commands and
// the icon in the tray use it.
package visible

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Text makes characters visible that could control a terminal, change the order in which
// text is shown, or make two different names look the same. Everything else stays as it is.
// The web screens do it in the same way: see ui/src/lib/text.ts.
func Text(s string) string {
	last := rune(0)
	isHidden := func(r rune) bool {
		is := IsHidden(last, r)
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

// IsHidden reports whether nobody would see r, or see something else, behind last, which is the character before it or 0.
func IsHidden(last, r rune) bool { return dangerous(r) || isSecond(last, r) }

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
