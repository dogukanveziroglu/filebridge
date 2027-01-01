package engine

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// One folder can be written in many ways on Windows. A mirror of a folder to itself would delete nothing, but one of a folder to a part of itself would,
// so no job has two sides that are one place, whichever way leads there.
func TestSidesInOtherSpellings(t *testing.T) {
	d := newOnTwoDrives(t)
	const long = "a folder with a long name"
	d.write(t, 0, long+"/inside/a.txt", "a")
	d.write(t, 1, "other/b.txt", "b")
	junction := filepath.Join(d.disk[1], "junction")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, filepath.Join(d.disk[0], long)).CombinedOutput(); err != nil {
		t.Fatalf("a junction: %v: %s", err, out)
	}
	drive := ""
	for letter := 'Z'; letter > 'G' && drive == ""; letter-- {
		if _, err := os.Stat(string(letter) + `:\`); err != nil {
			drive = string(letter) + ":"
		}
	}
	if out, err := exec.Command("subst", drive, d.disk[0]).CombinedOutput(); err != nil {
		t.Fatalf("a drive for a folder: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("subst", drive, "/D").CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
	})
	local := func(path string) wire.Location { return wire.Location{Connection: wire.LocalID, Path: path} }
	original := d.here(0, long)
	spellings := map[string]wire.Location{
		"another case":              local(strings.ToUpper(original.Path)),
		"a small letter":            local(strings.ToLower(original.Path[:1]) + original.Path[1:]),
		"a junction":                d.here(1, "junction"),
		"a drive for a folder":      local(drive + "/" + long),
		"that in another case":      local(strings.ToLower(drive) + "/" + strings.ToUpper(long)),
		"a connection to the drive": {Connection: d.make(t, "alias", "alias", d.on(0, strings.ToUpper(long)))},
	}
	if _, err := os.Stat(filepath.Join(d.disk[0], "AFOLDE~1", "inside")); err == nil {
		spellings["its short name"] = d.here(0, "AFOLDE~1")
		spellings["its short name on the other drive"] = local(drive + "/afolde~1")
	} else {
		t.Log("this disk makes no short names")
	}
	for what, at := range spellings {
		inside := at
		inside.Path = strings.TrimPrefix(at.Path+"/inside", "/")
		for _, other := range []wire.Location{at, inside} {
			for _, sides := range [][2]wire.Location{{original, other}, {other, original}} {
				_, err := d.Jobs().Add(t.Context(), wire.NewJob{A: sides[0], B: sides[1], Mode: wire.ModeMirror})
				if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeBadRequest || !strings.Contains(e.Message, "are the same folder, or one is inside of the other") {
					t.Errorf("%s, %q and %q: %v", what, sides[0].Path, sides[1].Path, err)
				}
			}
		}
	}
	if _, err := d.Jobs().Add(t.Context(), wire.NewJob{A: original, B: d.here(1, "other"), Mode: wire.ModeMirror}); err != nil {
		t.Errorf("two folders: %v", err)
	}
}
