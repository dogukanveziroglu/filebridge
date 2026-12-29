package volume

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withLink is a server on which site/photos is a link to a folder outside of the volume.
func (b *writeBench) withLink() {
	b.put("site/index.html", "index")
	b.put("site/photos/1.jpg", "one")
	b.put("site/photos/2.jpg", "two")
	b.put("site/photos/2026/3.jpg", "three")
	b.writeSteps.set(func() { b.links["site/photos"] = true })
}

func (b *writeBench) isLink(what string, err error) {
	b.coreBench.Helper()
	if !errors.Is(err, ErrLink) {
		b.Errorf("%s: got %v, want ErrLink", what, err)
	}
}

// removesAll does what rm -r does, and returns the first error.
func (b *writeBench) removesAll(by Program, path string) (first error) {
	b.coreBench.Helper()
	folder := b.folder(path)
	b.Lists(folder, by)
	all, err := b.Writable.List(b.Context(), folder)
	if err != nil {
		return err
	}
	for _, one := range all {
		if one.Kind == wire.Folder {
			err = b.removesAll(by, one.Path)
		} else {
			err = b.Remove(b.Context(), folder, one.Name, by)
		}
		if first == nil {
			first = err
		}
	}
	if first == nil {
		above, name := split(path)
		first = b.RemoveFolder(b.Context(), b.folder(above), name, Program{})
	}
	return first
}

// A program that deletes a folder, moves it to a disk or mirrors one stops at the first thing behind a link, and nothing there has gone. An
// empty folder behind a link is the link alone.
func TestWriteStopsAtALink(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.withLink()
		var warnings []string
		b.Writable = NewWritable(b.common, b.writing(), "v_1", wire.Location{Connection: "c_1"}, func(name string) string { return name }, func(text string) {
			if !slices.Contains(warnings, text) {
				warnings = append(warnings, text)
			}
		})
		b.isLink("rm -r site", b.removesAll(program(1), "site"))
		p := program(2)
		photos, year := b.folder("site/photos"), b.folder("site/photos/2026")
		b.isLink("a file", b.Remove(t.Context(), photos, "1.jpg", p))
		b.isLink("a file further below", b.Remove(t.Context(), year, "3.jpg", p))
		b.isLink("a folder", b.RemoveFolder(t.Context(), photos, "2026", Program{}))
		b.isLink("a rename out of it", b.Rename(t.Context(), photos, "1.jpg", b.folder(""), "1.jpg", false, p))
		b.isLink("a rename of a folder out of it", b.Rename(t.Context(), photos, "2026", b.folder(""), "2026", false, p))
		if len(b.trash) != 1 || b.at("site/photos/1.jpg") != "one" || b.at("site/photos/2.jpg") != "two" || b.at("site/photos/2026/3.jpg") != "three" {
			t.Errorf("behind the link, something is gone: %q", b.trash)
		}
		if len(warnings) != 1 {
			t.Errorf("the user reads %q", warnings)
		}
		// What stays behind the link has gone nowhere.
		b.renames(p, "site/photos/1.jpg", "site/photos/one.jpg", "")
		b.renames(p, "site/photos/one.jpg", "site/photos/2026/1.jpg", "")
		b.renames(p, "site/photos/2026", "site/photos/last year", "") // and that is not of its own making
		b.isLink("the folder with its new name", b.Rename(t.Context(), photos, "last year", b.folder(""), "2026", false, p))
		b.renames(p, "site/photos", "site/pictures", "") // the link itself
		b.writeSteps.set(func() { b.links = map[string]bool{"site/pictures": true} })
		b.isLink("behind its new name", b.removesAll(p, "site/pictures"))
		itself := b.volume("site/pictures") // which the user has chosen
		if err := itself.Remove(t.Context(), itself.Root(), "2.jpg", p); err != nil {
			t.Errorf("in a volume of the link: %v", err)
		}
		b.set(func() {
			for path := range b.server.files {
				if path != "site/pictures" && isIn(path, "site/pictures") {
					delete(b.server.files, path)
				}
			}
		})
		time.Sleep(time.Minute)
		if err := b.removesAll(p, "site/pictures"); err != nil {
			t.Errorf("a link to an empty folder: %v", err)
		}
	})
}

// An editor deletes its own temporary files and backups behind a link too. But once it has read the list of the folder, it can be about to
// delete all of it, as a file manager that has put the files there.
func TestWriteOwnFilesBehindALink(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.withLink()
		b.put("site/photos/notes.txt", "old")
		vim, photos := program(1), b.folder("site/photos")
		b.saves(vim, "site/photos/.notes.swp", "swap")
		b.is("read", b.readsAs(vim, "site/photos/notes.txt"), "old")
		b.renames(vim, "site/photos/notes.txt", "site/photos/notes.txt~", "")
		b.saves(vim, "site/photos/notes.txt", "new")
		b.removes(vim, "site/photos/notes.txt~", "")
		time.Sleep(time.Hour)
		b.send()
		b.isLink("another program", b.Remove(t.Context(), photos, ".notes.swp", program(2)))
		b.Lists(photos, program(3))
		b.Lists(b.folder("site"), vim)
		b.removes(vim, "site/photos/.notes.swp", "")
		b.isLink("the same name once more", b.Remove(t.Context(), photos, "2.jpg", vim))
		git := program(5) // makes a folder, and takes it away again when nothing is in it any more
		for range 2 {
			if _, err := b.Writable.MakeFolder(t.Context(), photos, "tmp_objdir", 0o755, git); err != nil {
				t.Fatal(err)
			}
			b.isLink("an empty folder of another program", b.RemoveFolder(t.Context(), photos, "tmp_objdir", vim))
			if err := b.RemoveFolder(t.Context(), photos, "tmp_objdir", git); err != nil {
				t.Errorf("an empty folder of its own: %v", err)
			}
		}
		b.put("site/photos/tmp_objdir/x", "somebody else has made it")
		time.Sleep(time.Minute)
		b.isLink("a folder with the name of one that it has deleted", b.RemoveFolder(t.Context(), photos, "tmp_objdir", git))
		if _, err := b.Writable.MakeFolder(t.Context(), photos, "first", 0o755, git); err != nil {
			t.Fatal(err)
		}
		b.renames(git, "site/photos/first", "site/photos/second", "")
		if _, err := b.Writable.MakeFolder(t.Context(), photos, "first", 0o755, vim); err != nil {
			t.Fatal(err)
		}
		b.isLink("a folder with the name that its own one had", b.RemoveFolder(t.Context(), photos, "first", git))
		b.set(func() {
			delete(b.server.files, "site/photos/tmp_objdir/x")
			delete(b.server.files, "site/photos/tmp_objdir")
		})
		time.Sleep(time.Minute)

		files := program(4)
		b.saves(files, "site/photos/copy.jpg", "copy")
		b.saves(files, "site/photos/later.jpg", "later")
		b.renames(files, "site/photos/later.jpg", "site/photos/last.jpg", "")
		b.isLink("a file manager", b.removesAll(files, "site/photos"))
		time.Sleep(changes.Settle)
		b.send()
		for path, want := range map[string]string{"notes.txt": "new", "copy.jpg": "copy", "last.jpg": "later", "1.jpg": "one", ".notes.swp": "(nothing)"} {
			b.is(path, b.at("site/photos/"+path), want)
		}
	})
}

// While the server is away, nobody can say what is a link. What it has never seen can go all the same, because it can come back, and so can
// what stays on this computer.
func TestWriteLinksWithoutTheServer(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a.txt", "a")
		p := program(1)
		b.saves(p, "docs/new.txt", "new")
		b.saves(p, "docs/.~lock.a.txt#", "me")
		time.Sleep(changes.Settle)
		docs := b.folder("docs")
		away := wire.Errorf(wire.CodeRemoteUnreachable, "the server is away")
		b.writeSteps.set(func() { b.shut = away })
		b.fails("a file at the server", b.Remove(t.Context(), docs, "a.txt", program(2)), wire.CodeRemoteUnreachable)
		b.writeSteps.set(func() { b.shut, b.untold = nil, away })
		b.fails("a file at the server", b.Remove(t.Context(), docs, "a.txt", program(2)), wire.CodeRemoteUnreachable)
		for _, name := range []string{"new.txt", ".~lock.a.txt#"} {
			if err := b.Remove(t.Context(), docs, name, program(2)); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		b.is("changes", b.rows(), []string{"deleted docs/new.txt"})
		b.is("the server", b.at("docs/a.txt"), "a")

		// And if it answers, and the folder is a link, everything stays.
		b.saves(p, "docs/b.txt", "b")
		b.writeSteps.set(func() { b.untold, b.links["docs"] = nil, true })
		b.isLink("a file that was not sent", b.Remove(t.Context(), docs, "b.txt", program(2)))
		b.isLink("its rename", b.Rename(t.Context(), docs, "b.txt", b.folder(""), "b.txt", false, program(2)))
		b.renames(p, "docs/b.txt", "b.txt", "") // which is its own
	})
}

// The server is asked once for each folder for a while, and anew as soon as a folder has gone from there or has another name.
func TestWriteAsksOnceForLinks(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		for _, name := range []string{"1", "2", "3", "4", "5"} {
			b.put("a/b/"+name, name)
		}
		b.put("other/5", "5")
		p := program(1)
		for _, name := range []string{"1", "2", "3"} {
			b.removes(p, "a/b/"+name, "")
		}
		b.is("questions", b.linksAsked, 2)
		time.Sleep(shortestList)
		b.removes(p, "a/b/4", "")
		b.is("questions after a while", b.linksAsked, 4)
		// The folder makes room for a link that has its name.
		b.renames(p, "a", "was", "")
		b.renames(p, "other", "a", "")
		b.writeSteps.set(func() { b.links["a"] = true })
		b.isLink("the link", b.Remove(t.Context(), b.folder("a"), "5", p))
	})
}

// A program that saves in a link hears it before it writes. A new version could only get the name if the link went.
func TestWriteIntoALink(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("config", "real")
		b.put("docs/", "")
		b.writeSteps.set(func() { b.links["config"] = true })
		b.set(func() { b.dead["docs/dead"] = true })
		b.writeSteps.set(func() { b.links["docs/dead"] = true })
		p := program(1)
		for name, how := range map[string]Access{"save": toSave, "change": toChange, "append": toAppend} {
			_, err := b.opens(p, "config", how)
			b.isLink(name, err)
		}
		b.is("read", b.readsAs(p, "config"), "real")
		b.saves(p, "config.tmp", "new")
		b.isLink("a rename over it", b.Rename(t.Context(), b.folder(""), "config.tmp", b.folder(""), "config", false, p))
		b.is("changes", b.rows(), []string{"settling config.tmp"})
		// A link that leads nowhere is not shown, but its name is taken.
		_, err := b.opens(p, "docs/dead", toSave)
		b.isLink("a link that leads nowhere", err)
		b.isLink("a rename over that", b.Rename(t.Context(), b.folder(""), "config.tmp", b.folder("docs"), "dead", false, p))
		b.saves(p, "docs/new", "beside it")
		// The link goes, as on a disk, and then the name is free.
		b.removes(p, "config", "")
		b.writeSteps.set(func() { delete(b.links, "config") })
		b.renames(p, "config.tmp", "config", "")
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("config"), "new")
	})
}

// A server that is asked for a link can be silent, and a program that waits for it is ended.
func TestWriteAsksForLinksUntilTheEnd(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a.txt", "a")
		docs := b.folder("docs")
		b.freeze("docs")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		begun := time.Now()
		if err := b.Remove(ctx, docs, "a.txt", program(1)); err == nil || time.Since(begun) > 2*time.Second {
			t.Errorf("after %v: %v", time.Since(begun), err)
		}
		b.thaw("docs")
		b.is("the server", b.at("docs/a.txt"), "a")
	})
}

// Whoever changes who can use a folder and all that is in it stops at a link too. An archive that is unpacked there gives its files and
// folders their permissions at the end, and nobody has read their list by then.
func TestWriteModesBehindALink(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.withLink()
		var warnings []string
		b.Writable = NewWritable(b.common, b.writing(), "v_1", wire.Location{Connection: "c_1"}, func(name string) string { return name }, func(text string) { warnings = append(warnings, text) })
		set := func(by Program, path string) error {
			return b.Writable.SetMode(t.Context(), b.mustFind(path), 0o700, by)
		}
		chmod, tar := program(1), program(2)
		for _, path := range []string{"site/photos/1.jpg", "site/photos/2026", "site/photos/2026/3.jpg"} {
			b.isLink(path, set(chmod, path))
			b.is("the mode of "+path, b.files[path].mode, fs.FileMode(0))
		}
		if len(warnings) != 3 || !strings.Contains(warnings[0], "site/photos") {
			t.Errorf("the user reads %q", warnings)
		}
		if err := set(chmod, "site/index.html"); err != nil {
			t.Errorf("beside the link: %v", err)
		}
		if _, err := b.Writable.MakeFolder(t.Context(), b.folder("site/photos"), "new", 0o755, tar); err != nil {
			t.Fatal(err)
		}
		b.saves(tar, "site/photos/new/4.jpg", "four")
		time.Sleep(changes.Settle)
		b.send()
		for _, path := range []string{"site/photos/new/4.jpg", "site/photos/new"} {
			if err := set(tar, path); err != nil || b.files[path].mode != 0o700 {
				t.Errorf("what the program has made itself, %s: %v, and it has %o", path, err, b.files[path].mode)
			}
			b.isLink("another program, "+path, set(chmod, path))
		}
		b.isLink("the folder of its own making, moved out of it", b.Rename(t.Context(), b.folder("site/photos"), "new", b.folder(""), "new", false, tar))
		b.Lists(b.folder("site/photos"), tar)
		b.isLink("after it has read the list", set(tar, "site/photos/new"))
		itself := b.volume("site/photos")
		n, err := itself.Look(t.Context(), itself.Root(), "1.jpg")
		if err == nil {
			err = itself.SetMode(t.Context(), n, 0o600, chmod)
		}
		if err != nil || b.files["site/photos/1.jpg"].mode != 0o600 {
			t.Errorf("in a volume of the link: %v", err)
		}
	})
}
