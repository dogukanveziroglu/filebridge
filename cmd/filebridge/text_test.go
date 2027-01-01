package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The web screens use the same table, so that both show the same names in the same way.
func TestEscapeLikeTheWebScreens(t *testing.T) {
	table, err := os.ReadFile("../../ui/src/lib/text.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Name, Text, Shown string }
	if err := json.Unmarshal(table, &cases); err != nil || len(cases) < 10 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		if got := escape(c.Text); got != c.Shown {
			t.Errorf("%s: %q is shown as %s and not as %s", c.Name, c.Text, got, c.Shown)
		}
	}
}

// The commands, the web screens and the engine itself agree on where things can be deleted for good.
func TestCanEraseLikeTheScreensAndTheEngine(t *testing.T) {
	read := func(path, what string) (types []string) {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range regexp.MustCompile(what).FindAllSubmatch(text, -1) {
			types = append(types, string(found[1]))
		}
		return types
	}
	screens := read("../../ui/src/engine/trash.ts", `return \[([^\]]+)\]\.includes\(type\)`)
	if len(screens) != 1 {
		t.Fatalf("got the lists %q", screens)
	}
	engine := slices.Concat(read("../../internal/rcl/transfer/erase.go", `case \*(\w+)\.Fs:`), []string{"s3"}) // which inStore knows
	for _, typ := range append(engine, "drive", "dropbox", "b2", "azureblob", "swift", "http", "ssh") {
		can := slices.Contains(engine, typ)
		if canErase(typ, false) != never != can || strings.Contains(screens[0], "'"+typ+"'") != can {
			t.Errorf("%s: the engine can delete there: %t, and the commands or the screens say something else", typ, can)
		}
	}
	if n := strings.Count(screens[0], ",") + 1; n != len(engine) {
		t.Errorf("the screens know %d types, and the engine %d", n, len(engine))
	}
}

// What people copy from here works in cmd and in PowerShell. TestQuoteForTheShellsOfWindows tries it there.
func TestQuoteOnWindows(t *testing.T) {
	for word, want := range map[string]string{
		`C:\Users\me`:           `C:\Users\me`,
		`C:\Users\RUNNER~1\x-y`: `C:\Users\RUNNER~1\x-y`,
		"c_1:docs/ü.txt":        "c_1:docs/ü.txt",
		"key=value":             "key=value",
		"":                      `""`,
		"with space":            `"with space"`,
		`C:\with space\`:        `"C:\with space\\"`,
		"it's":                  `"it's"`,
		"a&b|c<d>e^f%g(h);i,j":  `"a&b|c<d>e^f%g(h);i,j"`,
		"~":                     `"~"`,
		"-a.b":                  `"-a.b"`, // PowerShell would make two words of it
		"@x":                    `"@x"`,
		"a $x":                  `'a $x'`,
		"a`b":                   "'a`b'",
		"$it's":                 `'$it''s'`,
		"$ ‘a’":                 `'$ ‘‘a’’'`,
		"“NAS”":                 `'“NAS”'`,
	} {
		if got := quoteOnWindows(word); got != want {
			t.Errorf("%s: got %s, want %s", word, got, want)
		}
	}
}

// A file at a server can have any name. In a line that somebody copies into a shell, it is one word and runs nothing.
func TestQuoteForOtherShells(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("see TestQuoteForTheShellsOfWindows")
	}
	words := []string{
		"c_1:docs/ü.txt", "with space", "it's", "$(touch x)", "`touch x`", "a;touch x", "{a,b}", "x{1..3}", "=ls", "~", "~root", "a!b", "!!", "*", "[a]", "a^b", "^a^b", "100%", "%self", "#a", "a\nb", `a\b`,
		"-rf", "a&b|c<d>e", "\ttab", "“NAS”", "👩\u200d💻", "a=b", "@x", "a,b",
	}
	line := `for word in "$@"; do printf '%s\n\0' "$word"; done`
	var quoted []string
	for _, word := range words {
		quoted = append(quoted, quote(word))
	}
	for shell, before := range map[string]string{"sh": "", "bash": "shopt -s extglob; ", "zsh": "setopt extendedglob; "} {
		if _, err := exec.LookPath(shell); err != nil {
			t.Logf("%s is not here", shell)
			continue
		}
		c := exec.Command(shell, "-c", before+"show() { "+line+"; }; show "+strings.Join(quoted, " "))
		c.Dir = t.TempDir()
		out, err := c.CombinedOutput()
		if got := strings.Split(strings.TrimSuffix(string(out), "\n\x00"), "\n\x00"); err != nil || !slices.Equal(got, words) {
			t.Errorf("%s: %v, %q", shell, err, got)
		}
		if left, _ := os.ReadDir(c.Dir); len(left) > 0 {
			t.Errorf("%s has made %v", shell, left)
		}
	}
}

// badNames has a file whose name turns the direction of the text and begins a command of the terminal.
type badNames struct{ api.Contents }

func (badNames) Info(context.Context, wire.Location, wire.EntryKind) (wire.Info, error) {
	return wire.Info{Entry: wire.Entry{Name: "photo\u202egpj.exe\u009b2J", Kind: wire.File}}, nil
}

// A server can put signs into a name that a terminal takes for commands, also newer ones than those that JSON writes out. A program still reads the
// same name.
// Whoever has downloaded the program for one system starts it under the name of that file, and no other one is in the PATH.
func TestCommandsHaveTheNameOfTheFile(t *testing.T) {
	here := t.TempDir()
	t.Chdir(here)
	here, err := os.Getwd() // which can lead to it on another way
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(here, "bin", "filebridge-new")
	cases := map[string]string{
		"filebridge": "filebridge", "./filebridge": "filebridge", filepath.Join(here, "FileBridge.exe"): "filebridge", "": "filebridge",
		"filebridge-linux-amd64": "filebridge-linux-amd64", other: other,
		filepath.Join(here, "filebridge-new"): "." + string(filepath.Separator) + "filebridge-new",
	}
	if runtime.GOOS == "windows" {
		cases[`C:\Users\Ada Example\filebridge-new.exe`] = `& "C:\Users\Ada Example\filebridge-new.exe"`
		cases[filepath.Join(here, "filebridge-new (1).exe")] = `& ".\filebridge-new (1).exe"` // the second download has such a name
		cases["filebridge-new (1).exe"] = `"filebridge-new (1).exe"`                          // typed for cmd
	} else {
		cases["filebridge-new (1)"] = "'filebridge-new (1)'"
		cases["./filebridge-darwin-arm64"] = "./filebridge-darwin-arm64"
		cases["/home/ada/my programs/filebridge-new"] = "'/home/ada/my programs/filebridge-new'"
		cases[filepath.Join(here, "filebridge-new (1)")] = "'./filebridge-new (1)'"
	}
	for word, want := range cases {
		if got := calledAs(word); got != want {
			t.Errorf("%s is %s, and not %s", word, got, want)
		}
	}
	// The engine passes a line on to clients that can be in other folders.
	for word, want := range map[string]string{"./filebridge": "filebridge", "filebridge-new": "filebridge-new", "./filebridge-new": quote(filepath.Join(here, "filebridge-new")), other: quote(other)} {
		if got := calledAnywhere(word); got != want {
			t.Errorf("%s is %s for others, and not %s", word, got, want)
		}
	}
	called = calledAs("filebridge-new")
	defer func() { called = "filebridge" }()
	if got := (&app{}).command("engine", "stop"); got != "filebridge-new engine stop" {
		t.Errorf("the line is %s", got)
	}
}

func TestJSONForATerminal(t *testing.T) {
	table, err := os.ReadFile("../../ui/src/lib/text.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Text string }
	if err := json.Unmarshal(table, &cases); err != nil {
		t.Fatal(err)
	}
	names := []string{"a\u009b2J", "\x7f", "photo\u202egpj.exe", "\U000e0061", "plain ş 日本 👩\u200d🚀", `\u009b`, "\x1b]0;x\a"}
	for _, c := range cases {
		names = append(names, c.Text)
	}
	f := startFake(t)
	for _, name := range names {
		f.listing.Entries = append(f.listing.Entries, wire.Entry{Name: name, Path: name, Kind: wire.File})
	}
	r := f.run(t, "", "ls", "c_1:", "--json")
	if text := strings.TrimSuffix(r.out, "\n"); text != escape(text) {
		t.Errorf("a terminal would do something with %q", text)
	}
	var got wire.Listing
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || len(got.Entries) != len(names) {
		t.Fatalf("%v, %d entries", err, len(got.Entries))
	}
	for i, name := range names {
		if want := strings.ToValidUTF8(name, "\ufffd"); got.Entries[i].Name != want {
			t.Errorf("%q has become %q", want, got.Entries[i].Name)
		}
	}
	// The details of a file are put together here, and are not the answer as it came.
	if r := f.run(t, "", "info", "c_1:x", "--json"); r.code != exitOK || !strings.Contains(r.out, `"name":"photo\u202egpj.exe\u009b2J"`) {
		t.Errorf("the details of a file: %+q", r.out)
	}
	var out strings.Builder
	if err := (&app{out: &out}).encode([]string{"a\u009b2J"}); err != nil || out.String() != `["a\u009b2J"]`+"\n" {
		t.Errorf("got %q, %v", out.String(), err)
	}
}
