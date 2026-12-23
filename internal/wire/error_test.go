package wire

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestShorten(t *testing.T) {
	fits := strings.Repeat("ş", longest/2)
	if got := Shorten(fits); got != fits {
		t.Errorf("a text of %d bytes was changed", len(fits))
	}
	// Whatever the cuts hit, the result is valid text with its beginning and its end.
	for _, noise := range []string{"x", "ş", "€", "😀"} {
		for before := range 4 {
			text := strings.Repeat("a", before) + "cannot read: " + strings.Repeat(noise, 1<<20) + ": status 500"
			got := Shorten(text)
			if len(got) > longest || len(got) < longest-10 || !utf8.ValidString(got) || !strings.Contains(got, noise+" [...] "+noise) ||
				!strings.HasPrefix(got, text[:before+13]) || !strings.HasSuffix(got, ": status 500") {
				t.Errorf("%q: %d bytes: %.60q ... %q", noise, len(got), got, got[max(0, len(got)-30):])
			}
		}
	}
}
