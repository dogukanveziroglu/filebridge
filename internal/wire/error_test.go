package wire

import (
	"reflect"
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

func TestDetailsOfAnImport(t *testing.T) {
	shared := Errorf(CodeOptionInvalid, "wrong").WithField("pass")
	got := shared.WithEntry("nas")
	if !reflect.DeepEqual(*got.Details, Details{Field: "pass", Entry: "nas"}) || got.Code != CodeOptionInvalid || got.Message != "wrong" {
		t.Errorf("got %+v with %+v", got, got.Details)
	}
	if shared.Details.Entry != "" {
		t.Error("the first error was changed")
	}
	if got := Errorf(CodeOptionDenied, "no").WithEntry("nas"); !reflect.DeepEqual(*got.Details, Details{Entry: "nas"}) {
		t.Errorf("without a field: %+v", got.Details)
	}
	if got := Errorf(CodeFileInvalid, "no").WithLine(7); !reflect.DeepEqual(*got.Details, Details{Line: 7}) {
		t.Errorf("a line: %+v", got.Details)
	}
}
