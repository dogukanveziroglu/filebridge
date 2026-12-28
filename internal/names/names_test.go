package names

import (
	"slices"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestNamesOfOurs(t *testing.T) {
	const id = "abcdefghijklmnopqrstuvwx27"
	for name, want := range map[string]struct{ isTrash, isTemporary bool }{
		".filebridge-trash":              {isTrash: true},
		"filebridge-trash":               {isTrash: true},
		".FileBridge-Trash":              {isTrash: true}, // a server that ignores case can show it like that
		".filebridge-trash-2026_ab":      {isTrash: true},
		".filebridge-trashes":            {},
		"my.filebridge-trash":            {},
		"fb-" + id + ".partial":          {isTemporary: true},
		".fb-" + id + ".partial":         {isTemporary: true},
		"fb-" + id + ".new.partial":      {isTemporary: true},
		"..fb-" + id + ".partial":        {},
		"fb-" + id + ".old.partial":      {},
		"fb-" + id[1:] + ".partial":      {},
		"fb-" + id + "x.partial":         {},
		"fb-my notes.partial":            {},
		"fb-" + id + ".partial\n":        {},
		"copy of fb-" + id + ".partial":  {},
		"fb-" + id + ".partial.download": {},
	} {
		if got := IsTrash(name); got != want.isTrash {
			t.Errorf("IsTrash(%q) = %v", name, got)
		}
		if got := IsTemporary(name); got != want.isTemporary {
			t.Errorf("IsTemporary(%q) = %v", name, got)
		}
	}
}

func TestLeadsBack(t *testing.T) {
	noon := time.Date(2026, 12, 1, 12, 0, 0, 5, time.UTC)
	folder := func(name string) wire.Entry { return wire.Entry{Name: name, Kind: wire.Folder, MTime: &noon} }
	file := func(name string, size int64) wire.Entry {
		return wire.Entry{Name: name, Kind: wire.File, Size: &size, MTime: &noon}
	}
	unknown := wire.Entry{Name: "a", Kind: wire.File, MTime: &noon}
	list := func(entries ...wire.Entry) []wire.Entry { return entries }
	for _, test := range []struct {
		name  string
		list  []wire.Entry
		above [][]wire.Entry // from the nearest one on; the way down is always through "x"
		want  int
	}{
		{"the same files", list(folder("x"), file("a", 1)), [][]wire.Entry{list(file("a", 1), folder("x"))}, 1},
		{"the second one", list(folder("x"), file("a", 1)), [][]wire.Entry{list(folder("x")), list(folder("x"), file("a", 1))}, 2},
		{"another size", list(folder("x"), file("a", 1)), [][]wire.Entry{list(folder("x"), file("a", 2))}, 0},
		{"one more name", list(folder("x"), file("a", 1)), [][]wire.Entry{list(folder("x"), file("a", 1), file("b", 1))}, 0},
		{"a folder in the place of a file", list(folder("x"), file("a", 1)), [][]wire.Entry{list(folder("x"), folder("a"))}, 0},
		{"a size that nobody knows", list(folder("x"), unknown), [][]wire.Entry{list(folder("x"), unknown)}, 0},
		{"no way down in it", list(file("a", 1)), [][]wire.Entry{list(file("a", 1))}, 0},
		{"two without files", list(folder("x")), [][]wire.Entry{list(folder("x")), list(folder("x"))}, 0},
		{"three with folders in the place of files", list(folder("x"), unknown), [][]wire.Entry{list(folder("x"), folder("a")), list(folder("x"), folder("a")), list(folder("x"), folder("a"))}, 0},
		{"three without files", list(folder("x")), [][]wire.Entry{list(folder("x")), list(folder("x")), list(folder("x"))}, 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := LeadsBack(test.list, false, func(yield func(Step) bool) {
				for _, above := range test.above {
					if !yield(Step{Below: folder("x"), Print: func() Print { return PrintOf(above) }}) {
						return
					}
				}
			})
			if got != test.want {
				t.Errorf("got %d, want %d", got, test.want)
			}
		})
	}
	// A page with a list shows no times of folders. Then only the way down is without one.
	bare := func(name string) wire.Entry { return wire.Entry{Name: name, Kind: wire.Folder} }
	for _, test := range []struct {
		name       string
		list       []wire.Entry
		above      []wire.Entry // the list of each folder above
		many, want int
	}{
		{"the same files", list(bare("x"), file("a", 1)), list(bare("x"), file("a", 1)), 1, 1},
		{"another size", list(bare("x"), file("a", 1)), list(bare("x"), file("a", 2)), 8, 0},
		{"digits of a number", list(bare("x"), bare("y")), list(bare("x"), bare("y")), 8, 0},
		{"links without a file", list(bare("x"), bare("y")), list(bare("x"), bare("y")), 9, 9},
		{"only one of them has a time", list(folder("x"), file("a", 1)), list(bare("x"), file("a", 1)), 20, 0},
	} {
		way := func(yield func(Step) bool) {
			for range test.many {
				if !yield(Step{Below: bare("x"), Print: func() Print { return PrintOf(test.above) }}) {
					return
				}
			}
		}
		if got := LeadsBack(test.list, true, way); got != test.want {
			t.Errorf("%s, without times of folders: got %d, want %d", test.name, got, test.want)
		}
		if got := LeadsBack(test.list, false, way); got != 0 {
			t.Errorf("%s, where no server follows links: got %d", test.name, got)
		}
	}
	later := noon.Add(time.Nanosecond)
	if LeadsBack(list(folder("x"), file("a", 1)), true, slices.Values([]Step{{
		Below: wire.Entry{Name: "x", MTime: &later},
		Print: func() Print { t.Error("nobody needs the list of a folder with another time"); return Print{} },
	}})) != 0 {
		t.Error("a folder with another time counts as the same one")
	}
}

func TestTemporary(t *testing.T) {
	const id = "abcdefghijklmnopqrstuvwxyz"
	for final, want := range map[string]string{"a.txt": "fb-" + id + ".partial", ".hidden": ".fb-" + id + ".partial", "": "fb-" + id + ".partial"} {
		if got := Temporary(id, final); got != want || !IsTemporary(got) {
			t.Errorf("for %q: %q", final, got)
		}
	}
}
