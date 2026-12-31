package queue

import (
	"context"
	"database/sql"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has cases in which a program, or somebody else at the server, has put another file in the place of one that a program has open or has
// saved: which content is where in the end, under which name, and who may read it.

// atServer returns what the server has in a folder, without the trash.
func (b *bench) atServer(folder string) map[string]string {
	all := map[string]string{}
	b.files.set(func() {
		for path, d := range b.files.servers[there].files {
			if name, isIn := strings.CutPrefix(path, folder+"/"); isIn && !isInTrash(path) {
				all[name] = d.text
			}
		}
	})
	return all
}

// A program saves a file, and before it is sent, somebody deletes that at the server. The program moves it to another folder, where nothing of it was
// ever. So it is sent there. But in its own folder, which is empty now, another disk can be missing, and somebody has to say that this is the right one.
func TestVolumeRenamesWhatIsGoneAtTheServer(t *testing.T) {
	for to, want := range map[string]string{"d": "new", "e": ""} {
		synctest.Test(t, func(t *testing.T) {
			b, v := coreBench(t)
			p := volume.Program{PID: 7, Start: time.Now()}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			b.put(there, "e/a", "old")
			b.put(there, "d/", "")
			time.Sleep(time.Minute)
			from, err := v.Look(t.Context(), v.Root(), "e")
			must(err)
			folder, err := v.Look(t.Context(), v.Root(), to)
			must(err)
			n, err := v.Look(t.Context(), from, "a")
			must(err)
			f, err := v.OpenFor(t.Context(), n, volume.Access{Write: true, Empty: true}, p)
			must(err)
			_, _, err = f.Write(t.Context(), []byte("new"), 0)
			must(err)
			must(f.Flush())
			f.Close()
			b.files.set(func() { delete(b.files.servers[there].files, "e/a") })
			time.Sleep(1500 * time.Millisecond) // the list is out of date by now, and nobody has sent it yet
			must(v.Rename(t.Context(), from, "a", folder, "b", false, p))
			time.Sleep(10 * time.Minute)
			if all := b.atServer(to); all["b"] != want {
				t.Errorf("renamed into %s: the server has %q there, and what waits is %s", to, all, b.waits())
			}
		})
	}
}

// waits returns what was not sent, and why.
func (b *bench) waits() (all string) {
	_ = b.db.Read(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT coalesce(group_concat(path || ': ' || state || ' ' || coalesce(base, 'no base') || ' ' || coalesce((SELECT error FROM items WHERE change = changes.n), 'no reason'), '; '), 'nothing') FROM changes").Scan(&all)
	})
	return all
}

// A program has a file open and another one puts its own file in the place. What the first one writes then gets the name of a conflict. Its
// program does not know that name, so the user has to hear of it.
func TestVolumeTellsOfAFileThatHasLostItsPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		p, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
		folder, err := v.Look(t.Context(), v.Root(), "e")
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(err)
		makes := func(name, text string, by volume.Program) volume.File {
			t.Helper()
			f, err := v.Create(t.Context(), folder, name, volume.Access{Mode: 0o644}, by)
			must(err)
			_, _, err = f.Write(t.Context(), []byte(text), 0)
			must(err)
			must(f.Flush())
			return f
		}
		f := makes("a", "one", p)
		makes("new", "the other one", other).Close()
		must(v.Rename(t.Context(), folder, "new", folder, "a", false, other))
		_, _, err = f.Write(t.Context(), []byte("two"), volume.AtEnd)
		must(err)
		must(f.Flush())
		f.Close()
		time.Sleep(time.Minute)
		if all := b.atServer("e"); len(all) != 2 || all["a"] != "the other one" {
			t.Fatalf("the server has %q", all)
		}
		if b.count("SELECT count(*) FROM transfers WHERE instr(warnings, '(conflict ') > 0") == 0 {
			t.Error("nobody was told that what a program has saved has another name")
		}
	})
}

// Two programs have written to a file, and one of them has closed it and still has it open, as with a second number for it. Something else gets the place,
// and the other one writes on. That is whole when it has closed the file, and does not wait for the first one.
func TestVolumeSendsAConflictBesideAnOpenFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		must := func(_ int, _ int64, err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		b.put(there, "e/a", "old")
		first, other := b.opens(v, "e", "a"), b.opens(v, "e", "a")
		defer first.Close()
		must(first.Write(t.Context(), []byte("one"), 0))
		must(0, 0, first.Flush())
		p := volume.Program{PID: 9, Start: time.Now()}
		f, err := v.Create(t.Context(), folder, "new", volume.Access{Mode: 0o644}, p)
		must(0, 0, err)
		f.Close()
		must(0, 0, v.Rename(t.Context(), folder, "new", folder, "a", false, p))
		must(other.Write(t.Context(), []byte(" and two"), volume.AtEnd))
		must(0, 0, other.Flush())
		other.Close()
		time.Sleep(time.Hour)
		if all := slices.Collect(maps.Values(b.atServer("e"))); !slices.Contains(all, "one and two") {
			t.Errorf("the server has %q", all)
		}
	})
}

// A program has a file open to change it, and has not read anything through that. Meanwhile somebody else saves the file, and the program reads that
// version in another way. What it writes through the first one still goes into the old content, so it must not replace the new one.
func TestVolumeKeepsWhatAnOpenFileDoesNotHave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		p := volume.Program{PID: 7, Start: time.Now()}
		saves := func(text string) {
			b.files.set(func() { b.files.servers[there].files["e/a"] = &data{text: text, mtime: time.Now()} })
		}
		time.Sleep(time.Hour)
		saves("old")
		time.Sleep(time.Hour)
		f, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), volume.Access{Write: true}, p)
		if err != nil {
			t.Fatal(err)
		}
		saves("new, of somebody else")
		time.Sleep(time.Hour)
		r, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), volume.Access{}, p)
		if err != nil {
			t.Fatal(err)
		}
		text, err := contentOf(t.Context(), r)
		t.Logf("the program has read %q, %v", text, err)
		r.Close()
		if _, _, err = f.Write(t.Context(), []byte(" and mine"), 3); err == nil {
			err = f.Flush()
		}
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if all := b.atServer("e"); all["a"] != "new, of somebody else" || len(all) != 2 {
			t.Errorf("the server has %q", all)
		}
	})
}

// A program gives a file another folder, and has to wait for a long time before the server is asked whether the old folder is a link. So little
// is left of its time that nobody can say that this folder is silent: all others go on with it.
func TestVolumeGoesOnBesideALateQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "text")
		b.put(there, "e/b", "text")
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				pause := time.Duration(0)
				switch call {
				case "list " + there + ":d":
					pause = 29 * time.Second
				case "is link " + there + ":e":
					pause = 2 * time.Second
				}
				select {
				case <-time.After(pause):
				case <-ctx.Done():
				}
				return nil
			}
		})
		if err := b.renames(v, "e", "d", "a"); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Fatalf("the rename ended with %v", err)
		}
		time.Sleep(10 * time.Second) // until its last list is too old
		if _, err := v.List(t.Context(), folder); err != nil {
			t.Errorf("nobody can list the folder: %v", err)
		}
	})
}

// A folder comes out of another one, and that one goes into it. A new folder at its first place keeps its number when the outer one gets another
// name, and no two folders have the same one.
func TestVolumeKeepsTheNumbersOfFolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, v := coreBench(t)
		p := volume.Program{PID: 7, Start: time.Now()}
		at := func(path string) volume.Node {
			t.Helper()
			n := v.Root()
			for part := range strings.SplitSeq(path, "/") {
				var err error
				if n, err = v.Look(t.Context(), n, part); path != "" && err != nil {
					t.Fatalf("%s: %v", path, err)
				} else if path == "" {
					return v.Root()
				}
			}
			return n
		}
		makes := func(folder, name string) {
			t.Helper()
			if _, err := v.MakeFolder(t.Context(), at(folder), name, 0o755, p); err != nil {
				t.Fatal(err)
			}
		}
		renames := func(folder, name, to, newName string) {
			t.Helper()
			if err := v.Rename(t.Context(), at(folder), name, at(to), newName, false, p); err != nil {
				t.Fatal(err)
			}
		}
		makes("e", "in")
		renames("e", "in", "", "out")
		renames("", "e", "out", "e")
		makes("out/e", "in")
		before := at("out/e/in").File
		renames("", "out", "", "other")
		if now := at("other/e/in").File; now != before || now == at("other").File {
			t.Errorf("the folder had the number %q, and has %q; the one above it has %q", before, now, at("other").File)
		}
	})
}

// A program has saved a file, and it was sent. Then another file comes into the folder, and memory forgets for a moment what we have sent there. The
// kernel still knows the file, and a change of its permissions is about that one.
func TestVolumeKnowsItsFileForItsMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := modeBench(t)
		b.put(there, "d/b", "of somebody")
		p := volume.Program{PID: 7, Start: time.Now()}
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		f, err := v.Create(t.Context(), folder, "a", volume.Access{Mode: 0o644}, p)
		if err == nil {
			_, _, err = f.Write(t.Context(), []byte("text"), 0)
		}
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		time.Sleep(time.Minute)
		n := b.looks(v, "e", "a")
		if err := b.renames(v, "d", "e", "b"); err != nil {
			t.Fatal(err)
		}
		if err := v.SetMode(t.Context(), n, 0o600, p); err != nil {
			t.Errorf("the permissions of a file that programs see: %v", err)
		}
	})
}

// A program has a private file open, and somebody else saves another one in its place. Then another program lets everybody read that one. What the first
// one writes to the old content stays private.
func TestVolumeKeepsAConflictPrivate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := modeBench(t)
		saves := func(text string, mode fs.FileMode) {
			b.files.set(func() {
				b.files.servers[there].files["e/a"] = &data{text: text, mtime: time.Now(), mode: mode}
			})
			time.Sleep(time.Hour)
		}
		time.Sleep(time.Hour)
		saves("private", 0o600)
		p, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
		opens := func(by volume.Program, how volume.Access) volume.File {
			t.Helper()
			f, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), how, by)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		writes := func(f volume.File, text string) {
			t.Helper()
			_, _, err := f.Write(t.Context(), []byte(text), volume.AtEnd)
			if err == nil {
				err = f.Flush()
			}
			if f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		f := opens(p, volume.Access{Write: true, Append: true})
		saves("of somebody else", 0o600)
		if err := v.SetMode(t.Context(), b.looks(v, "e", "a"), 0o644, other); err != nil { // that is about the new file
			t.Fatal(err)
		}
		writes(opens(other, volume.Access{Write: true, Empty: true}), "new")
		writes(f, " and more")
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		all, err := v.List(t.Context(), folder)
		if i := slices.IndexFunc(all, func(one volume.Named) bool { return changes.IsConflict(longestName, one.Name, "a") }); i < 0 || all[i].Mode != 0o600 {
			t.Errorf("programs see %+v, %v", all, err)
		}
		time.Sleep(time.Minute)
		has := false
		b.files.set(func() {
			for path, d := range b.files.servers[there].files {
				if d.text == "private and more" {
					if has = true; d.mode != 0o600 {
						t.Errorf("%s has the permissions %v", path, d.mode)
					}
				}
			}
		})
		if !has {
			t.Errorf("the server has %q", b.atServer("e"))
		}
	})
}

// Two programs have a file open, and what one of them saves gets the name of a conflict. The other one does not know that. It reads the new file at
// the old place and then writes through its open one: that is still the file of the conflict, and there is only one of them.
func TestVolumeWritesOnInAConflict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		p, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
		saves := func(text string) {
			time.Sleep(time.Hour)
			b.files.set(func() { b.files.servers[there].files["e/a"] = &data{text: text, mtime: time.Now()} })
			time.Sleep(time.Hour)
		}
		opens := func(by volume.Program, how volume.Access) volume.File {
			t.Helper()
			f, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), how, by)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		writes := func(f volume.File, text string, off int64) {
			t.Helper()
			_, _, err := f.Write(t.Context(), []byte(text), off)
			if err == nil {
				err = f.Flush()
			}
			if f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		saves("old")
		f, g := opens(p, volume.Access{Write: true}), opens(other, volume.Access{Write: true})
		saves("new, of somebody else")
		writes(g, " one", 3)
		time.Sleep(time.Hour)
		opens(p, volume.Access{}).Close()
		writes(f, " two", 7)
		time.Sleep(time.Hour)
		all := b.atServer("e")
		isWhole := false
		for _, text := range all {
			isWhole = isWhole || text == "old one two"
		}
		if all["a"] != "new, of somebody else" || len(all) != 2 || !isWhole {
			t.Errorf("the server has %q", all)
		}
	})
}

// A server knows only whole seconds, and a program reads a file that another one has saved. Then its folder and the file get other names. Whoever has
// it open reads on, as on every disk.
func TestVolumeReadsOnAfterRenames(t *testing.T) {
	for _, how := range []string{"file", "folder", "both"} {
		t.Run(how, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, v := coreBench(t)
				b.files.set(func() { b.files.servers[there].timeStep = time.Second })
				time.Sleep(time.Hour + 300*time.Millisecond)
				p, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
				folder, err := v.Look(t.Context(), v.Root(), "e")
				if err != nil {
					t.Fatal(err)
				}
				f, err := v.Create(t.Context(), folder, "a", volume.Access{Mode: 0o644}, p)
				if err == nil {
					_, _, err = f.Write(t.Context(), []byte("text"), 0)
				}
				if err != nil {
					t.Fatal(err)
				}
				f.Close()
				time.Sleep(time.Minute)
				r, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), volume.Access{}, p)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				at := "e"
				if how != "folder" {
					if err := b.renames(v, "e", "d", "a"); err != nil {
						t.Fatal(err)
					}
					at = "d"
				}
				if how != "file" {
					if err := v.Rename(t.Context(), v.Root(), at, v.Root(), "f", false, other); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Minute)
				if text, err := contentOf(t.Context(), r); err != nil || text != "text" {
					t.Errorf("the open file has %q, %v", text, err)
				}
			})
		})
	}
}

// A program has a file open to append to it, and has read it. Another one saves the file, and that is sent. What the first one appends then goes to the end
// of that version, so it replaces it. Otherwise it would be a conflict with nobody.
func TestVolumeAppendsAfterAnotherSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "a file from before")
		time.Sleep(time.Hour)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		opens := func(how volume.Access, by volume.Program) volume.File {
			t.Helper()
			e, err := v.Look(t.Context(), v.Root(), "e")
			must(err)
			n, err := v.Look(t.Context(), e, "a")
			must(err)
			f, err := v.OpenFor(t.Context(), n, how, by)
			must(err)
			return f
		}
		p, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
		f := opens(volume.Access{Write: true, Append: true}, p)
		defer f.Close()
		if text, err := contentOf(t.Context(), f); err != nil || text != "a file from before" {
			t.Fatalf("the file has %q (%v)", text, err)
		}
		size := int64(6)
		cut := opens(volume.Access{Write: true, Size: &size}, other)
		must(cut.Flush())
		cut.Close()
		time.Sleep(time.Minute) // it is at the server
		_, _, err := f.Write(t.Context(), []byte(", and more"), volume.AtEnd)
		must(err)
		must(f.Flush())
		f.Close()
		time.Sleep(time.Minute)
		b.files.set(func() {
			files := b.files.servers[there].files
			if d := files["e/a"]; d == nil || d.text != "a file, and more" {
				t.Errorf("at the server, the file is %+v", d)
			}
			for path, d := range files {
				if path != "e/a" && !isInTrash(path) {
					t.Errorf("%s has %q", path, d.text)
				}
			}
		})
	})
}

// Nobody else can read a file at the server. A program has it open while another file takes its name, and writes on, so it gets a name of its own. If
// somebody gives it the place of a file that everybody can read, still nobody else can read it.
func TestVolumeKeepsAFileShutUnderAnotherName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := modeBench(t)
		b.put(there, "e/open", "for everybody")
		time.Sleep(time.Hour)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		at := func() volume.Node {
			t.Helper()
			n, err := v.Look(t.Context(), v.Root(), "e")
			must(err)
			return n
		}
		makes := func(name, text string, mode fs.FileMode, by volume.Program) volume.File {
			t.Helper()
			f, err := v.Create(t.Context(), at(), name, volume.Access{Write: true, Empty: true, Mode: mode}, by)
			must(err)
			_, _, err = f.Write(t.Context(), []byte(text), 0)
			must(err)
			must(f.Flush())
			return f
		}
		p, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
		f := makes("key", "secret", 0o600, p)
		g, err := v.Look(t.Context(), at(), "key")
		must(err)
		f.Close()
		time.Sleep(time.Minute) // it is at the server
		f, err = v.OpenFor(t.Context(), g, volume.Access{Write: true}, p)
		if err != nil {
			g, err = v.Look(t.Context(), at(), "key")
			must(err)
			f, err = v.OpenFor(t.Context(), g, volume.Access{Write: true}, p)
		}
		must(err)
		makes("new", "another one", 0o644, other).Close()
		must(v.Rename(t.Context(), at(), "new", at(), "key", false, other))
		_, _, err = f.Write(t.Context(), []byte("secret, and more"), 0)
		must(err)
		must(f.Flush())
		f.Close()
		all, err := v.List(t.Context(), at())
		must(err)
		for _, one := range all {
			if strings.HasPrefix(one.Name, "key (conflict") {
				must(v.Rename(t.Context(), at(), one.Name, at(), "open", false, p))
			}
		}
		time.Sleep(time.Minute)
		b.files.set(func() {
			d := b.files.servers[there].files["e/open"]
			if d == nil || d.text != "secret, and more" || d.mode != 0o600 {
				t.Errorf("at the server is %+v", d)
			}
		})
	})
}
