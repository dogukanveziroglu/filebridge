package main

import (
	"encoding/json"
	"os"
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
