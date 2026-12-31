package linked

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	modules := map[string]Module{"example.org/a": {hash: "1", Files: []string{"LICENSE"}}}
	tests := []struct {
		name string
		list string
		want string // part of the only problem; empty for none
	}{
		{"reviewed", "# a comment\n\nexample.org/a MIT,ISC 1\n", ""},
		{"missing", "", "is not reviewed"},
		{"changed", "example.org/a MIT 2", "has changed"},
		{"not linked", "example.org/a MIT 1\nexample.org/b MIT 1", "example.org/b is not linked"},
		{"not permissive", "example.org/a MIT,GPL-3.0 1", "GPL-3.0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reviewed, err := Parse([]byte(test.list))
			if err != nil {
				t.Fatal(err)
			}
			problems := Compare(modules, reviewed, true)
			if test.want == "" {
				if len(problems) != 0 {
					t.Errorf("got %q, want no problem", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0], test.want) {
				t.Errorf("got %q, want one problem with %q", problems, test.want)
			}
		})
	}

	reviewed := map[string]Entry{"example.org/a": {[]string{"MIT"}, "1"}}
	if problems := Compare(map[string]Module{"example.org/a": {hash: "1"}}, reviewed, true); len(problems) != 1 {
		t.Errorf("a module without a licence file: got %q, want one problem", problems)
	}
	for _, list := range []string{"example.org/a MIT", "example.org/a MIT 1\nexample.org/a MIT 1"} {
		if _, err := Parse([]byte(list)); err == nil {
			t.Errorf("Parse accepted %q", list)
		}
	}
}

func TestText(t *testing.T) {
	folder := t.TempDir()
	file := func(name, text string) string {
		name = filepath.Join(folder, name)
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	modules := map[string]Module{
		"example.org/A": {Version: "v1.0.0-RC1", Files: []string{file("a", "same terms  \r\nof both\r\n"), file("empty", "")}},
		"example.org/b": {Version: "v2.0.0", Files: []string{file("b", "\nsame terms\nof both"), file("notice", "a notice")}},
	}
	reviewed := map[string]Entry{"example.org/A": {Licences: []string{"MIT"}}, "example.org/b": {Licences: []string{"MIT", "ISC"}}}
	text, err := Text("linux/amd64", modules, reviewed, nil)
	if err != nil {
		t.Fatal(err)
	}
	line := "\n" + strings.Repeat("=", 100) + "\n"
	want := "\n  example.org/A v1.0.0-RC1: MIT\n  example.org/b v2.0.0: MIT, ISC\n" + line +
		"example.org/A v1.0.0-RC1\nexample.org/b v2.0.0\n\nsame terms\nof both\n" + line + "example.org/b v2.0.0\n\na notice\n"
	if !strings.HasSuffix(text, want) || strings.Contains(text, "WinFsp") || !strings.HasPrefix(text, "This is the software of others that is in filebridge for linux/amd64") {
		t.Errorf("got\n%s\nwant at its end\n%s", text, want)
	}
	if _, err := Text("linux/amd64", nil, nil, []Package{{Name: "react", Version: "1.2.3", Licence: "MIT", Text: " \n"}}); err == nil || !strings.Contains(err.Error(), "react (in the screens) are empty") {
		t.Errorf("a licence without a word: %v", err)
	}
	if got := escaped("github.com/Azure/x v1.0.0-RC1"); got != "github.com/!azure/x v1.0.0-!r!c1" {
		t.Errorf("the address: %s", got)
	}
}
