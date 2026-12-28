package main

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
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
