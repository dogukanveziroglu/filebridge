package testdesktop

import (
	"strings"
	"testing"
	"time"
)

// Side is what a person can do with the icon on the desktop of this computer: see it, read its menu and click. On Linux it is one of our own, and on
// Windows and on a Mac the real one, so only a computer of the CI may run such a test.
type Side interface {
	HasIcon() bool
	// Text opens the menu, reads it and closes it: a line for each, "---" for a rule, and two spaces before what is under another line.
	Text() string
	// Click opens the menu and clicks a line. The words before the last one are the lines above it.
	Click(words ...string) error
	// Picture makes one of the screen with the menu open, if this desktop has a screen.
	Picture(file string)
}

// Wait waits until what is true.
func Wait(t testing.TB, s Side, what string, limit time.Duration, is func() bool) {
	t.Helper()
	for begin := time.Now(); !is(); time.Sleep(200 * time.Millisecond) {
		if time.Since(begin) > limit {
			t.Fatalf("%s has not come within %s. The icon is there: %v. Its menu:\n%s", what, limit, s.HasIcon(), s.Text())
		}
	}
}

// Has reports whether a menu has a line with these words, wherever it is.
func Has(menu, line string) bool {
	for l := range strings.Lines(menu) {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}
