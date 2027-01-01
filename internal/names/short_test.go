package names

import "testing"

func TestCanBeShort(t *testing.T) {
	for name, want := range map[string]bool{
		"LONGNA~1.TXT": true, "longna~1": true, "a.b": true, "report.pdf": true, "LO1A2B~1.HTM": true, "GRÖßEN~1.TXT": true, "ÖÄÜ.ÇŞĞ": true,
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

// Where a drive stands for a shared folder, the system says where a folder is at the server, and that is on no drive.
func TestWithLongNames(t *testing.T) {
	for _, test := range []struct{ path, real, want string }{
		{`Z:\LONGFO~1\vault`, `\\nas\files\long folder\vault`, `Z:\long folder\vault`},
		{`\\?\Z:\LONGFO~1\VAULT~1`, `\\nas\files\below\long folder\vault of mine`, `Z:\long folder\vault of mine`},
		{`Z:\Docs\vault`, `\\nas\files\docs\Vault`, `Z:\Docs\vault`},
		{`Z:\`, `\\nas\files\`, `Z:\`},
		{`Z:\LONGFO~1\link`, `\\nas\files\long folder\another`, `Z:\LONGFO~1\link`}, // which only the server knows
		{`C:\disk\LONGFO~1`, `\\?\Volume{0a-1b}\long folder`, `C:\disk\LONGFO~1`},   // it has no letter
	} {
		if got := WithLongNames(test.path, test.real); got != test.want {
			t.Errorf("%s at %s: got %s, want %s", test.path, test.real, got, test.want)
		}
	}
}
