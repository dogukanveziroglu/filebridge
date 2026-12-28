package imports

import (
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// rclone has an option for what people write about a connection. filebridge has a note for that, and nobody has to look in two places.
func TestDescriptionBecomesTheNote(t *testing.T) {
	w := newWorld(t)
	first := one("sftp", nas, map[string]string{"pass": w.hidden("x"), "description": "In the cellar,\tbehind the door. "})
	long := one("ftp", files, map[string]string{"pass": w.hidden("x"), "description": strings.Repeat("ş", 10_001)})
	long.Key, long.Name = "two", "two"
	i, _, err := w.choose(wire.ImportRclone, []found.Connection{first, long}, wire.ChosenEntry{Key: "one"}, wire.ChosenEntry{Key: "two"})
	if err != nil {
		t.Fatal(err)
	}
	const note = "In the cellar,\tbehind the door."
	if e := i.Entries[0]; e.Note != note || e.Options["description"].Value != "" || e.State != wire.ImportReady || len(e.Notes) != 0 {
		t.Errorf("the preview shows %+v", e)
	}
	if e := i.Entries[1]; e.Note != "" || len(e.Notes) != 1 || e.Notes[0].Code != found.LeftOut || e.Notes[0].Field != "description" || len(e.Notes[0].Message) > 200 {
		t.Errorf("the preview shows %+v", e)
	}
	all := w.stored()
	if len(all) != 2 || all[0].Note+all[1].Note != note || all[0].Options["description"]+all[1].Options["description"] != "" {
		t.Fatalf("stored %+v", all)
	}
	// It is the same connection the next time, also with another remark in the file.
	first.Options["description"] = "In the garden."
	if e := w.entry(wire.ImportRclone, first); e.State != wire.ImportKnown {
		t.Errorf("the second time it is %+v", e)
	}
}
