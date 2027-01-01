//go:build !windows

package winfspfront

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// folded is a name nearly as Windows compares it, for the tests on other systems.
func folded(name string) string {
	return strings.Map(func(r rune) rune {
		if is := unicode.ToUpper(r); r < utf8.RuneSelf || is >= utf8.RuneSelf {
			return is
		}
		return r // ı is no I there
	}, name)
}
