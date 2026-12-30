package names

import "testing"

func TestCanBeShort(t *testing.T) {
	for name, want := range map[string]bool{
		"LONGNA~1.TXT": true, "longna~1": true, "a.b": true, "report.pdf": true, "LO1A2B~1.HTM": true,
		"LONGNAM~1.TXT": false, "LONGNA~1.TEXT": false, "a b.txt": false, "a.b.c": false, ".txt": false, "a.": false, "": false, "a+b": false,
	} {
		if got := CanBeShort(name); got != want {
			t.Errorf("%q: got %v", name, got)
		}
	}
}

func TestIsShortFor(t *testing.T) {
	for _, test := range []struct {
		name, long, short string
		want              bool
	}{
		{"LONGNA~1.TXT", "long name.txt", "LONGNA~1.TXT", true},
		{"longna~1.txt", "long name.txt", "LONGNA~1.TXT", true},
		{"LONGNA~1.TXT", "LONGNA~1.TXT", "", false}, // its own name
		{"longna~1.txt", "LONGNA~1.TXT", "LONGNA~1.TXT", false},
		{"long name.txt", "long name.txt", "LONGNA~1.TXT", false},
		{"Long Name.txt", "long name.txt", "LONGNA~1.TXT", false},
	} {
		if got := IsShortFor(test.name, test.long, test.short); got != test.want {
			t.Errorf("%+v: got %v", test, got)
		}
	}
}
