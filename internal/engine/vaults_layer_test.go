//go:build unix

package engine

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	crypttest "github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// inFolders is a vault with the same things in each of the places in which one can be: on this computer, in an encrypted folder with names that nobody can
// read, in one with readable names, and in another vault. And it is seen through an alias and as a part of a combine.
type inFolders struct {
	*disk
	l     *through
	files map[string]string // what is in it, by the path
	at    []wire.Location   // the root of it, each time through another connection
}

func newInFolders(t *testing.T) *inFolders {
	t.Helper()
	d := newDisk(t)
	l := d.withVaults(t)
	f := &inFolders{disk: d, l: l, files: map[string]string{"work/a": "abc", "work/empty": "", "work/large": textOf(17*32<<10 + 5), "work/" + strings.Repeat("long ", 40) + "a": "long", "work/one part": textOf(32 << 10)}}
	v, err := testvault.New("inner")
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range f.files {
		if err := v.Put(path, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.Link("work/link", "a"); err != nil {
		t.Fatal(err)
	}
	if err := v.WriteDisk(filepath.Join(d.folder, "v")); err != nil {
		t.Fatal(err)
	}
	outer, err := testvault.New("outer")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range slices.Sorted(maps.Keys(v.Tree)) {
		if v.Tree[path] == nil {
			_, err = outer.Folder("in/" + path)
		} else {
			err = outer.Put("in/"+path, string(v.Tree[path]))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := outer.WriteDisk(filepath.Join(d.folder, "outer")); err != nil {
		t.Fatal(err)
	}
	from := wire.Location{Connection: wire.LocalID, Path: inBuiltIn(d.folder)}
	for _, crypt := range []string{"c_vault", "c_readable"} {
		for _, path := range slices.Sorted(maps.Keys(v.Tree)) {
			to := wire.Location{Connection: crypt, Path: "v/" + path}
			if v.Tree[path] == nil {
				if crypt == "c_readable" && strings.Count(path, "/") == 0 {
					_ = l.MakeFolder(t.Context(), wire.Location{Connection: crypt, Path: "v"})
				}
				err = l.MakeFolder(t.Context(), to)
			} else {
				_, err = copies(t, l, wire.Location{Connection: from.Connection, Path: from.Path + "/v/" + path}, to)
			}
			if err != nil {
				t.Fatalf("%+v: %v", to, err)
			}
		}
	}
	vault := func(id, passphrase string, on wire.Reference) store.Connection {
		return store.Connection{ID: id, Label: id, Type: "cryptomator", BuildsOn: []wire.Reference{on}, Options: map[string]string{"password": crypttest.Hidden(passphrase)}}
	}
	for _, c := range []store.Connection{
		vault("c_disk", "inner", reference("", wire.LocalID, from.Path+"/v")),
		vault("c_hidden", "inner", reference("", "c_vault", "v")),
		vault("c_shown", "inner", reference("", "c_readable", "v")),
		vault("c_outer", "outer", reference("", wire.LocalID, from.Path+"/outer")),
		vault("c_twice", "inner", reference("", "c_outer", "in")),
		{ID: "c_alias", Label: "alias", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_disk", "work")}},
		{ID: "c_parts", Label: "parts", Type: "combine", BuildsOn: []wire.Reference{reference("one", "c_disk", ""), reference("two", "c_twice", "work")}},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
		if c.Type == "cryptomator" {
			f.at = append(f.at, wire.Location{Connection: c.ID})
		}
	}
	f.at = append(slices.DeleteFunc(f.at, func(at wire.Location) bool { return at.Connection == "c_outer" }), wire.Location{Connection: "c_parts", Path: "one"})
	return f
}

// TestReadingInVaults makes every call of the layer that reads, in each place in which a vault can be.
func TestReadingInVaults(t *testing.T) {
	f := newInFolders(t)
	ctx, l := t.Context(), f.l
	for _, root := range f.at {
		in := func(path string) wire.Location {
			return wire.Location{Connection: root.Connection, Path: strings.Trim(root.Path+"/"+path, "/")}
		}
		isEntry := func(what string, e wire.Entry, err error, path string) {
			t.Helper()
			want, isFile := f.files[path]
			if err != nil || e.Path != in(path).Path || e.Name != lastName(path) || isFile && (e.Kind != wire.File || e.Size == nil || *e.Size != int64(len(want))) || !isFile && e.Kind == wire.File {
				t.Errorf("%s %+v: got %+v, %v", what, in(path), e, err)
			}
		}
		listing, err := l.List(ctx, in("work"))
		if err != nil || !listing.Complete || len(listing.Entries) != len(f.files)+1 || !listing.NoLoops {
			t.Fatalf("%s: the list is %+v, %v", root.Connection, listing, err)
		}
		for _, e := range listing.Entries {
			isEntry("List", e, nil, strings.TrimPrefix(strings.TrimPrefix(e.Path, root.Path), "/"))
		}
		for path, content := range f.files {
			at := in(path)
			stat, err := l.Stat(ctx, at)
			isEntry("Stat", stat, err, path)
			look, err := l.Look(ctx, at)
			isEntry("Look", look, err, path)
			detail, err := l.Detail(ctx, at)
			if isEntry("Detail", detail, err, path); detail.Hash != "" {
				t.Errorf("%+v has the hash %q", at, detail.Hash)
			}
			info, err := l.Info(ctx, at, wire.File)
			if isEntry("Info", info.Entry, err, path); !info.Encrypted {
				t.Errorf("%+v is not encrypted: %+v", at, info)
			}
			if sum, err := l.SHA256(ctx, at, stat); err != nil || sum != hashOf(content) {
				t.Errorf("%+v has the hash %s, %v", at, sum, err)
			}
			if all, now, err := l.Whole(ctx, at, 1<<20); err != nil || string(all) != content {
				t.Errorf("%+v has %d bytes, %v", at, len(all), err)
			} else {
				isEntry("Whole", now, err, path)
			}
			for _, from := range []int64{0, 1, 32<<10 - 1, 32 << 10, 8*32<<10 + 3, 16 * 32 << 10, int64(len(content)) - 1} {
				if from > max(0, int64(len(content))) || from < 0 {
					continue
				}
				if got, err := readFrom(t, l, at, stat, from); err != nil || got != content[from:] {
					t.Errorf("%+v from %d on has %d bytes, %v; want %d", at, from, len(got), err, len(content)-int(from))
				}
			}
			if is, err := l.Has(ctx, at); !is || err != nil {
				t.Errorf("Has %+v: %t, %v", at, is, err)
			}
			to := wire.Location{Connection: wire.LocalID, Path: inBuiltIn(f.folder) + "/docs/" + root.Connection + strings.ReplaceAll(path[:min(len(path), 20)], "/", "_")}
			r, err := copies(t, l, at, to)
			if got, readErr := os.ReadFile("/" + to.Path); err != nil || readErr != nil || string(got) != content || r.Size != int64(len(content)) || r.Content() != hashOf(content) {
				t.Errorf("the copy of %+v has %d bytes, %+v, %v", at, len(got), r, err)
			}
			// From one place that is encrypted to another one, with both keys on the way.
			to = wire.Location{Connection: "c_vault", Path: root.Connection + strings.ReplaceAll(path[:min(len(path), 20)], "/", "_")}
			if _, err := copies(t, l, at, to); err != nil {
				t.Errorf("the copy of %+v into an encrypted folder: %v", at, err)
			} else if all, _, err := l.Whole(ctx, to, 1<<20); err != nil || string(all) != content {
				t.Errorf("the copy of %+v in an encrypted folder has %d bytes, %v", at, len(all), err)
			}
		}
		if e, err := l.Look(ctx, in("work/link")); err != nil || e.Kind != wire.Link || e.Size != nil {
			t.Errorf("%s: the link is %+v, %v", root.Connection, e, err)
		}
		if is, err := l.IsLink(ctx, in("work"), "link"); !is || err != nil {
			t.Errorf("%s: IsLink %t, %v", root.Connection, is, err)
		}
		if is, err := l.IsLink(ctx, in("work"), ""); is || err != nil {
			t.Errorf("%s: IsLink of a folder %t, %v", root.Connection, is, err)
		}
		if is, err := l.Has(ctx, in("work/none")); is || err != nil {
			t.Errorf("%s: Has something that is not there: %t, %v", root.Connection, is, err)
		}
		for path, want := range map[string]wire.Code{"work": "", "work/a": wire.CodeNotAFolder, "work/link": wire.CodeNotAFolder, "work/none": wire.CodePathNotFound, "none/a": wire.CodePathNotFound, "work/" + strings.Repeat("x", 250): wire.CodePathNotFound} {
			if _, err := l.Folder(ctx, in(path)); (err != nil) != (want != "") || err != nil && wire.CodeOf(err) != want {
				t.Errorf("Folder %+v: %v", in(path), err)
			} else if err != nil && (strings.Contains(err.Error(), ".c9") || strings.Contains(err.Error(), "/d/")) {
				t.Errorf("Folder %+v names something at the server: %v", in(path), err)
			}
		}
		names, err := l.Names(ctx, in("work"))
		if err != nil || names.IgnoreCase || names.Longest != 255 || !names.ListsLinks || names.Slash != "" {
			t.Errorf("%s: the names are %+v, %v", root.Connection, names, err)
		}
		facts, err := l.Facts(ctx, in("work"))
		if canWrite := root.Connection != "c_twice"; err != nil || facts.Writes != canWrite || facts.Replaces != canWrite || facts.Deletes != canWrite || facts.Erases != canWrite || (facts.ReadOnly == nil) != canWrite || facts.IgnoreCase || !facts.Folders {
			t.Errorf("%s: the facts are %+v, %v", root.Connection, facts, err)
		}
		if _, err := l.Disks(ctx, in("work")); err != nil {
			t.Errorf("%s: Disks: %v", root.Connection, err)
		}
		if space, err := l.Space(ctx, in("work")); err != nil || space.Free == nil {
			t.Errorf("%s: the space is %+v, %v", root.Connection, space, err)
		}
		if room := l.Room(in("work")); room.Connection != wire.LocalID || room.Longest != 255 || !strings.HasSuffix(room.Way, wire.LocalID) || !strings.HasPrefix(room.Way, root.Connection) {
			t.Errorf("%s: the room is %+v", root.Connection, room)
		}
		if !l.IsLocal(in("work")) {
			t.Errorf("%s is not on this computer", root.Connection)
		}
	}
	// What the alias shows is the folder in the vault, and a second connection to the vault shows the same things.
	if e, err := l.Look(ctx, wire.Location{Connection: "c_alias", Path: "a"}); err != nil || *e.Size != 3 {
		t.Errorf("through the alias: %+v, %v", e, err)
	}
	if e, err := l.Look(ctx, wire.Location{Connection: "c_parts", Path: "two/a"}); err != nil || *e.Size != 3 {
		t.Errorf("through the part: %+v, %v", e, err)
	}
}

// TestNothingIsWrittenInAVault makes every call that changes something, through a vault in another one and past a vault, and nothing happens. A method that
// this does not know fails the test.
func TestNothingIsWrittenInAVault(t *testing.T) {
	f := newInFolders(t)
	ctx, l := t.Context(), f.l
	before := diskState(t, f.folder)
	past := wire.Location{Connection: wire.LocalID, Path: inBuiltIn(f.folder) + "/v"}
	source := wire.Location{Connection: wire.LocalID, Path: inBuiltIn(f.folder) + "/docs/a.txt"}
	seen := wire.Entry{Kind: wire.File, Size: new(int64(0))}
	tried := map[string]bool{}
	for _, root := range []wire.Location{{Connection: "c_twice"}, past} {
		in := func(path string) wire.Location {
			return wire.Location{Connection: root.Connection, Path: strings.Trim(root.Path+"/"+path, "/")}
		}
		a, b := in("work/a"), in("work/b")
		u := queue.Upload{Item: "i1", Source: source, Target: b, Seen: seen}
		renames := queue.Upload{Item: "i1", Source: a, Target: b, Seen: seen, Renames: true}
		for what, do := range map[string]func() error{
			"MakeFolder":  func() error { return l.MakeFolder(ctx, b) },
			"NewFile":     func() error { _, err := l.NewFile(ctx, b, nil); return err },
			"SetMode":     func() error { _, err := l.SetMode(ctx, a, changes.Mode{Bits: 0o600}); return err },
			"SetTime":     func() error { _, _, err := l.SetTime(ctx, a, seen, time.Now()); return err },
			"Mark":        func() error { return l.Mark(ctx, u) },
			"Upload":      func() error { _, err := l.Upload(ctx, u, func(queue.Progress) {}); return err },
			"Commit":      func() error { return l.Commit(ctx, u, queue.Receipt{}) },
			"Replace":     func() error { _, err := l.Replace(ctx, u, queue.Receipt{}, queue.Old{Place: a.Path}); return err },
			"Replace too": func() error { _, err := l.Replace(ctx, renames, queue.Receipt{}, queue.Old{Place: a.Path}); return err },
			"Move":        func() error { return l.Move(ctx, queue.Move{Connection: a.Connection, From: a.Path, To: b.Path}) },
			"TrashFolder": func() error { _, err := l.TrashFolder(ctx, in(""), "t_1"); return err },
			"Relocate": func() error {
				return l.Relocate(ctx, queue.Relocation{ID: "r", Connection: a.Connection, From: a.Path, To: b.Path, Kind: wire.File}, queue.Relocating{})
			},
			"NewFolder":   func() error { return l.NewFolder(ctx, b) },
			"CanBeFolder": func() error { return l.CanBeFolder(ctx, b) },
			"MayWrite":    func() error { return l.MayWrite(b) },
			"Erase": func() error {
				var failed error
				err := l.Erase(ctx, queue.Erase{Folder: in(""), Things: []queue.Erased{{Name: "work", Kind: wire.Folder}}}, queue.Erasing{Gone: func(int64) {}, Ended: func(_ string, _ bool, err error) { failed = err }})
				return errors.Join(err, failed)
			},
		} {
			tried[strings.TrimSuffix(what, " too")] = true
			if err := do(); wire.CodeOf(err) != wire.CodeCannotWrite || err == nil {
				t.Errorf("%s in %+v: %v", what, root, err)
			}
		}
		l.Tidy(ctx, in("work"))
		if root != past {
			if err := l.CanMove(ctx, a, wire.File); wire.CodeOf(err) != wire.CodeCannotWrite || err == nil {
				t.Errorf("CanMove %+v: %v", a, err)
			}
			if err := l.SetsTimes(ctx, a); !errors.Is(err, errors.ErrUnsupported) {
				t.Errorf("SetsTimes %+v: %v", a, err)
			}
			if l.KnowsModes(a) || l.Conditions(a.Connection, a.Path) != nil {
				t.Errorf("%+v has modes or conditions", a)
			}
		}
		if err := l.Discard(ctx, u); err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("Discard in %+v: %v", root, err)
		}
	}
	if after := diskState(t, f.folder); !maps.Equal(before, after) {
		t.Error("something has changed")
	}
	reads := []string{"Stat", "Look", "Detail", "List", "Info", "SHA256", "Whole", "Open", "Has", "HasFolder", "Folder", "IsLink", "IsLocal", "Names", "Facts", "Disks", "Space", "Room", "Read", "Small", "Size", "Store", "TimeStep",
		"CanMove", "SetsTimes", "KnowsModes", "Conditions", "Discard", "Tidy"}
	for typ, i := reflect.TypeFor[disks](), 0; i < typ.NumMethod(); i++ {
		if name := typ.Method(i).Name; !tried[name] && !slices.Contains(reads, name) {
			t.Errorf("nobody has tried %s in a vault", name)
		}
	}
}

// TestDamagedVaultFile changes one byte in each part of a file, cuts it, and puts another one of the same size into its place. Nothing of a part that
// does not open is given out, and a copy leaves nothing at its target.
func TestDamagedVaultFile(t *testing.T) {
	d := newDisk(t)
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	const part = 32<<10 + 28
	content := textOf(20*32<<10 + 100)
	if err := errors.Join(v.Put("file", content), v.Put("other", textOf(len(content)))); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(d.folder, "v")
	if err := errors.Join(v.WriteDisk(folder), d.connections.Add(store.Connection{ID: "c_disk", Label: "Photos", Type: "cryptomator",
		BuildsOn: []wire.Reference{reference("", wire.LocalID, inBuiltIn(folder))}, Options: map[string]string{"password": crypttest.Hidden("open sesame")}})); err != nil {
		t.Fatal(err)
	}
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	l, at := d.through(), wire.Location{Connection: "c_disk", Path: "file"}
	entry, _ := testvault.Entry(v.Root(), "file")
	other, _ := testvault.Entry(v.Root(), "other")
	path, whole := filepath.Join(folder, entry), v.Tree[entry]
	written := time.Now().Add(-time.Hour)
	const swappedParts = "another part in the place of the first one"
	try := func(what string, stored []byte, opens int) {
		t.Helper()
		if err := errors.Join(os.WriteFile(path, stored, 0o600), os.Chtimes(path, written, written)); err != nil {
			t.Fatal(err)
		}
		written = written.Add(time.Second)
		seen, err := l.Look(t.Context(), at)
		if err != nil {
			t.Fatal(err)
		}
		if seen.Size == nil {
			t.Fatalf("%s: no size", what)
		}
		for from := int64(0); from < int64(len(content)); from += 5 * 32 << 10 {
			got, err := readFrom(t, l, at, seen, from)
			if isBehind := int(from) >= opens+32<<10 && opens > 0 || int(from) >= 2*32<<10 && what == swappedParts; isBehind { // whoever begins there gets nothing of the damage
				if err != nil || got != content[from:] {
					t.Errorf("%s: behind it, from %d on, there are %d bytes, %v", what, from, len(got), err)
				}
				continue
			}
			if !strings.HasPrefix(content[from:], got) || int(from)+len(got) > max(opens, int(from)) || wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), "“file” is damaged") {
				t.Errorf("%s: from %d on, %d bytes were given out, %v", what, from, len(got), err)
			}
		}
		if _, err := l.SHA256(t.Context(), at, seen); !errors.As(err, new(queue.Unreadable)) {
			t.Errorf("%s: its hash is %v", what, err)
		}
		if all, _, err := l.Whole(t.Context(), at, 1<<30); err == nil || len(all) > 0 {
			t.Errorf("%s: all of it is %d bytes, %v", what, len(all), err)
		}
		to := wire.Location{Connection: wire.LocalID, Path: inBuiltIn(d.folder) + "/docs/copy"}
		if _, err := copies(t, l, at, to); !errors.Is(err, lens.ErrDamaged) {
			t.Errorf("%s: its copy: %v", what, err)
		}
		left, err := os.ReadDir(filepath.Join(d.folder, "docs"))
		if err != nil || slices.ContainsFunc(left, func(e os.DirEntry) bool {
			return strings.Contains(e.Name(), "copy") || strings.Contains(e.Name(), "partial")
		}) {
			t.Errorf("%s: the copy has left %v, %v", what, left, err)
		}
	}
	for i := range 20 { // the first one is in the next loop
		i++
		stored := slices.Clone(whole)
		stored[68+i*part+20] ^= 1
		try("a changed byte in part "+string(rune('a'+i)), stored, i*32<<10)
	}
	head := slices.Clone(whole)
	head[30] ^= 1
	try("a changed head", head, 0)
	swapped := slices.Clone(whole)
	copy(swapped[68:68+part], whole[68+part:68+2*part])
	try(swappedParts, swapped, 0)
	mixed := slices.Clone(v.Tree[other])
	copy(mixed[:68], whole[:68])
	try("the content of another file behind this head", mixed, 0)
	if _, err := cryptomator.KindOf(nil); err == nil {
		t.Error("nothing is something")
	}
}
