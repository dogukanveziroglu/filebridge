package names

import (
	"encoding/json"
	"os"
	"testing"
)

// The web screens have rules of their own for these names, and their tests read the same table.
func TestTableOfTheScreens(t *testing.T) {
	table, err := os.ReadFile("../../ui/src/lib/names.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name             string
		Trash, Temporary bool
	}
	if err := json.Unmarshal(table, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		if got := IsTrash(c.Name); got != c.Trash {
			t.Errorf("IsTrash(%q) = %t", c.Name, got)
		}
		if got := IsTemporary(c.Name); got != c.Temporary {
			t.Errorf("IsTemporary(%q) = %t", c.Name, got)
		}
	}
}
