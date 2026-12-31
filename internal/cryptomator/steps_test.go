package cryptomator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// This file has the steps of docs/design/cryptomator.md, "Several steps at the server", and looks at what is there after each of them: with this
// package, and with cryptomator-cli if there is one. A crash can be between any two steps.

// rename gives a thing another name in one step. As with every server that filebridge uses, it never goes in the place of something.
func (s server) rename(from, to string) error {
	if _, is := s[from]; !is {
		return fmt.Errorf("%s: %w", from, fs.ErrNotExist)
	}
	if _, is := s[to]; is {
		return fmt.Errorf("%s: %w", to, fs.ErrExist)
	}
	if content, is := s[path.Dir(to)]; !is || content != nil {
		return fmt.Errorf("%s: %w", path.Dir(to), fs.ErrNotExist)
	}
	for name, content := range maps.Clone(s) {
		if rest, is := strings.CutPrefix(name, from); is && (rest == "" || rest[0] == '/') {
			delete(s, name)
			s[to+rest] = content
		}
	}
	return nil
}

// remove deletes a file or an empty folder.
func (s server) remove(name string) error {
	if _, is := s[name]; !is || len(s.names(name)) > 0 {
		return errors.New(name + " is not there, or not empty")
	}
	delete(s, name)
	return nil
}

type step func(server) error

func create(name string, content []byte) step {
	return func(s server) error { return s.Create(context.Background(), name, content) }
}
func mkdir(name string) step {
	return func(s server) error { return s.MakeFolder(context.Background(), name) }
}
func rename(from, to string) step { return func(s server) error { return s.rename(from, to) } }
func remove(name string) step     { return func(s server) error { return s.remove(name) } }

// shelf is a folder of the vault in which one operation happens.
type shelf struct {
	v     *Vault
	f     Folder
	place string
	temp  string // the name of what is not complete
	trash string // the folder of the operation in the trash, which is beside DataFolder: the apps delete the place of a folder with everything in it
}

func (h shelf) name(plain string) Name {
	n, err := h.f.Name(plain)
	if err != nil {
		panic(err)
	}
	return n
}
func (h shelf) at(n Name) string { return h.place + "/" + n.Stored }
func (h shelf) sealed(plain string) []byte {
	stored, err := h.v.SealSmall([]byte(plain))
	if err != nil {
		panic(err)
	}
	return stored
}

// intoTrash makes the folder of the operation in the trash. Its BackupFile says from which folder the things in it come: their names are sealed
// with the id of that one, so nobody could find or open them otherwise.
func (h shelf) intoTrash() []step {
	backup, err := h.f.Backup()
	if err != nil {
		panic(err)
	}
	return []step{mkdir(h.trash), create(h.trash+"/"+BackupFile, backup)}
}

// newFile: a short name needs a folder. It is filled under the temporary name, so that it is never there without what belongs into it.
func (h shelf) newFile(plain, content string) []step {
	n := h.name(plain)
	if !n.IsShort() {
		return []step{create(h.place+"/"+h.temp, h.sealed(content)), rename(h.place+"/"+h.temp, h.at(n))}
	}
	return []step{mkdir(h.place + "/" + h.temp), create(h.place+"/"+h.temp+"/"+NameFile, []byte(n.Long)),
		create(h.place+"/"+h.temp+"/"+ContentFile, h.sealed(content)), rename(h.place+"/"+h.temp, h.at(n))}
}

// newFolder: first the place, and then the entry, or there would be an entry that leads nowhere, which the apps neither show nor delete.
func (h shelf) newFolder(plain string) []step {
	n, f := h.name(plain), h.v.NewFolder()
	place, err := f.Path()
	if err != nil {
		panic(err)
	}
	backup, err := f.Backup()
	if err != nil {
		panic(err)
	}
	all := []step{mkdir(place), create(place+"/"+BackupFile, backup), mkdir(h.place + "/" + h.temp),
		create(h.place+"/"+h.temp+"/"+DirFile, []byte(f.ID()))}
	if n.IsShort() {
		all = append(all, create(h.place+"/"+h.temp+"/"+NameFile, []byte(n.Long)))
	}
	return append(all, rename(h.place+"/"+h.temp, h.at(n)))
}

// replace keeps the old content in the trash. For a file with a short name both happen inside of its folder.
func (h shelf) replace(plain, content string) []step {
	n := h.name(plain)
	at := h.place + "/" + n.Content()
	temp := path.Dir(at) + "/" + h.temp
	kept := h.trash + "/" + n.Stored
	if !n.IsShort() {
		return slices.Concat([]step{create(temp, h.sealed(content))}, h.intoTrash(), []step{rename(at, kept), rename(temp, at)})
	}
	return slices.Concat([]step{create(temp, h.sealed(content))}, h.intoTrash(),
		[]step{mkdir(kept), create(kept+"/"+NameFile, []byte(n.Long)), rename(at, kept+"/"+ContentFile), rename(temp, at)})
}

// move gives a thing another name, or puts it into another folder. There is one step after which it has the new name, and before that the old one.
func (h shelf) move(kind Kind, from string, to shelf, plain string) []step {
	was, is := h.name(from), to.name(plain)
	inner := map[Kind]string{File: ContentFile, Directory: DirFile, Link: LinkFile}[kind]
	at, goal := h.at(was), to.at(is)
	// The folder for a short name is there before the thing comes into it. Until then the apps show a name that nobody can open.
	prepared := []step{mkdir(to.place + "/" + to.temp), create(to.place+"/"+to.temp+"/"+NameFile, []byte(is.Long)), rename(to.place+"/"+to.temp, goal)}
	emptied := []step{remove(at + "/" + NameFile), remove(at)}
	switch {
	case !was.IsShort() && !is.IsShort():
		return []step{rename(at, goal)}
	case was.IsShort() && is.IsShort():
		return slices.Concat(prepared, []step{rename(at+"/"+inner, goal+"/"+inner)}, emptied)
	case kind == File && is.IsShort():
		return append(prepared, rename(at, goal+"/"+inner))
	case kind == File:
		return append([]step{rename(at+"/"+inner, goal)}, emptied...)
	case is.IsShort(): // The entry of a folder or a link is a folder with either name, and one file more in it disturbs nobody.
		return []step{create(at+"/"+NameFile, []byte(is.Long)), rename(at, goal)}
	}
	return []step{rename(at, goal), remove(goal + "/" + NameFile)}
}

// delete puts the entry into the trash. What is in a folder stays at its place, and nothing leads there any more.
func (h shelf) delete(plain string) []step {
	n := h.name(plain)
	return append(h.intoTrash(), rename(h.at(n), h.trash+"/"+n.Stored))
}

// putBack is the way back.
func (h shelf) putBack(plain string) []step {
	n := h.name(plain)
	return []step{rename(h.trash+"/"+n.Stored, h.at(n))}
}

// operations has each of them with short and with long names. before is what is in the folder "one", beside the empty folder "two".
func operations() []operation {
	long := strings.Repeat("a long name ", 15)
	content := func(name string, kind Kind) tree {
		switch kind {
		case Directory:
			return tree{name: {kind: Directory}, name + "/inside": {File, "inside"}, name + "/deeper": {kind: Directory}, name + "/deeper/file": {File, "deeper"}}
		case Link:
			return tree{name: {Link, "somewhere"}}
		}
		return tree{name: {File, "content"}}
	}
	var all []operation
	for i, name := range []string{"name", long} {
		size := []string{"short", "long"}[i]
		all = append(all,
			operation{"new file, " + size, tree{}, tree{name: {File, "content"}}, false, func(h, _ shelf) []step { return h.newFile(name, "content") }},
			operation{"new folder, " + size, tree{}, tree{name: {kind: Directory}}, false, func(h, _ shelf) []step { return h.newFolder(name) }},
			operation{"replace, " + size, tree{name: {File, "old"}}, tree{name: {File, "new"}}, true, func(h, _ shelf) []step { return h.replace(name, "new") }},
		)
		for kind, word := range map[Kind]string{File: "file", Directory: "folder", Link: "link"} {
			all = append(all,
				operation{"delete " + word + ", " + size, content(name, kind), tree{}, false, func(h, _ shelf) []step { return h.delete(name) }},
				operation{"put back " + word + ", " + size, content(name, kind), content(name, kind), true, func(h, _ shelf) []step {
					return append(h.delete(name), h.putBack(name)...)
				}},
			)
			for j, other := range []string{"other", long + "other"} {
				to := []string{"short", "long"}[j]
				all = append(all,
					operation{"rename " + word + ", " + size + " to " + to, content(name, kind), content(other, kind), false, func(h, _ shelf) []step {
						return h.move(kind, name, h, other)
					}},
					operation{"move " + word + ", " + size + " to " + to, content(name, kind), content("../two/"+other, kind), false, func(h, two shelf) []step {
						return h.move(kind, name, two, other)
					}},
				)
			}
		}
	}
	slices.SortFunc(all, func(a, b operation) int { return strings.Compare(a.what, b.what) })
	return all
}

type operation struct {
	what          string
	before, after tree
	isGone        bool // it can be missing for a moment, as with every server on which a file is replaced in two steps
	steps         func(one, two shelf) []step
}

// TestEveryStep stops each operation after each of its steps, all in one vault, each in a folder of its own.
func TestEveryStep(t *testing.T) {
	v, s := newVaultAt(t, SIVGCM)
	key, err := v.keys.write(theirPassphrase, noVersion, nil)
	if err != nil {
		t.Fatal(err)
	}
	said, err := writeConfig(config{Format: 8, Longest: usualLongest, Cipher: SIVGCM, ID: "of a test"}, v.keys)
	if err != nil {
		t.Fatal(err)
	}
	s[KeyFile], s[ConfigFile] = key, said

	want := map[string]operation{} // by the name of the folder in which it was stopped
	for i, o := range operations() {
		for stop := 0; ; stop++ {
			name := fmt.Sprintf("%s, after %d", o.what, stop)
			start := tree{name: {kind: Directory}, name + "/one": {kind: Directory}, name + "/two": {kind: Directory}}
			for path, one := range o.before {
				start[name+"/one/"+path] = one
			}
			if err := start.write(v, s, v.Root()); err != nil {
				t.Fatal(err)
			}
			at := func(folder string, n int) shelf {
				f := find(t, v, s, name+"/"+folder)
				place, err := f.Path()
				if err != nil {
					t.Fatal(err)
				}
				id := fmt.Sprintf("01J8Z4K7Q2W9X3Y5V6T8R0%04d", 100*i+10*n+stop)
				return shelf{v, f, place, "fb-" + id + ".partial", ".filebridge-trash/" + id}
			}
			steps := o.steps(at("one", 1), at("two", 2))
			for n, do := range steps[:stop] {
				if err := do(s); err != nil {
					t.Fatalf("%s, step %d: %v", o.what, n+1, err)
				}
			}
			last := o
			if stop == len(steps) {
				last.before, last.isGone = o.after, false
			}
			want[name] = last
			if stop == len(steps) {
				break
			}
		}
	}
	t.Logf("%d operations were stopped at %d places", len(operations()), len(want))

	ours, bad := readTree(v, s, v.Root())
	check := func(t *testing.T, all tree) {
		t.Helper()
		got := map[string]tree{}
		for name, one := range all {
			if first, rest, is := strings.Cut(name, "/"); is {
				if got[first] == nil {
					got[first] = tree{}
				}
				got[first][rest] = one
			}
		}
		for name, o := range want {
			inFolders := func(tr tree) tree {
				full := tree{"one": {kind: Directory}, "two": {kind: Directory}}
				for at, one := range tr {
					full[path.Join("one", at)] = one
				}
				return full
			}
			before, after := inFolders(o.before).diff(got[name]), inFolders(o.after).diff(got[name])
			if before != "" && after != "" && (!o.isGone || inFolders(tree{}).diff(got[name]) != "") {
				t.Errorf("%s: it is neither as before nor as afterwards:\n%s\n--\n%s", name, before, after)
			}
		}
	}
	check(t, ours)
	for entry, err := range bad {
		name := path.Base(entry)
		if name != ".filebridge-trash" && !strings.HasPrefix(name, "fb-") && !strings.HasSuffix(name, shortEnd) {
			t.Errorf("%s: %v", entry, err)
		}
	}

	// Whatever is in the trash, its names open without anything that filebridge has written down elsewhere.
	inTrash := 0
	for _, operation := range s.names(".filebridge-trash") {
		at := ".filebridge-trash/" + operation
		if s[at+"/"+BackupFile] == nil {
			if len(s.names(at)) > 0 {
				t.Errorf("%s has %q, and nobody knows from where", at, s.names(at))
			}
			continue
		}
		from, err := v.FolderOf(s[at+"/"+BackupFile])
		if err != nil {
			t.Fatal(err)
		}
		for _, stored := range s.names(at) {
			if stored == BackupFile {
				continue
			}
			inTrash++
			// Only the folder for a long name is there for a moment before that name is in it.
			if o, err := from.Open(stored, s[at+"/"+stored+"/"+NameFile]); err != nil && (!IsShort(stored) || len(s.names(at+"/"+stored)) > 0) {
				t.Errorf("%s/%s opens as %q, %v", at, stored, o.Name, err)
			}
		}
	}
	if inTrash == 0 {
		t.Error("nothing is in the trash")
	}

	t.Run("theirs", func(t *testing.T) {
		theirProgram(t)
		disk := t.TempDir()
		s.writeDisk(t, disk)
		theirs(t, disk, theirPassphrase, func(mount string) {
			// filepath.WalkDir gives a folder up if one name in it cannot be looked at, and here some cannot.
			all, broken := tree{}, 0
			var into func(folder string)
			into = func(folder string) {
				d, err := os.Open(filepath.Join(mount, folder))
				if err != nil {
					t.Error(err)
					return
				}
				defer d.Close()
				names, err := d.Readdirnames(-1)
				if err != nil {
					t.Error(err)
				}
				for _, name := range names {
					name = path.Join(folder, name)
					at := filepath.Join(mount, name)
					info, err := os.Lstat(at)
					switch {
					case err != nil && len(path.Base(name)) > v.Info().LongestPlain():
						broken++ // the folder for a short name with nothing in it yet, or not any more
					case err != nil:
						t.Error(err)
					case info.IsDir():
						all[name] = thing{kind: Directory}
						into(name)
					case info.Mode()&fs.ModeSymlink != 0:
						to, err := os.Readlink(at)
						if err != nil {
							t.Error(err)
						}
						all[name] = thing{Link, to}
					default:
						content, err := os.ReadFile(at)
						if err != nil {
							t.Error(err)
						}
						all[name] = thing{File, string(content)}
					}
				}
			}
			into(".")
			t.Logf("%d names lead to nothing for their program", broken)
			check(t, all)
		})
	})
}

// find goes to a folder by its names.
func find(t *testing.T, v *Vault, s server, plain string) Folder {
	t.Helper()
	f := v.Root()
	for _, name := range strings.Split(plain, "/") {
		place, err := f.Path()
		if err != nil {
			t.Fatal(err)
		}
		n, err := f.Name(name)
		if err != nil {
			t.Fatal(err)
		}
		if f, err = v.Folder(s[place+"/"+n.Stored+"/"+DirFile]); err != nil {
			t.Fatalf("%s: %v", plain, err)
		}
	}
	return f
}
