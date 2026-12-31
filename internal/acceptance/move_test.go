//go:build unix

package acceptance

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about moving and renaming, and about what is refused before it begins. Those
// about the trash are in trash_test.go, and those about a server or an engine that fails in the
// middle are in movefaults_test.go.

// strangeNames are names that rclone writes in another way, next to the names that they are then
// mixed up with.
var strangeNames = []string{
	"a‛b", "a‛‛b", "‛", "␀", "‛␀", "／", "‛／", "␠", "．", "．．", "．a", "\x7f", "␡",
	"\x01", "␁", "x\x01␁", "\t", "␉", "x\t␉", "\n", "␊", "x\n␊", "\r", "␍", "\x1b", "␛", "x\x1b␛",
}

// makeThings fills a place with everything that is easily lost, mixed up or followed. What the test
// chooses is in the folder "things". The rest must never change.
func (p *place) makeThings() {
	p.t.Helper()
	things := p.disk("things")
	put(p.t, p.root, map[string]string{
		"bystander.txt": "nobody has asked for this", "other/there/": "", "outside/precious.txt": "not to be touched",
		"things/odd/a.txt": "a", "things/odd/sub/deep/b.txt": "b", "things/odd/none/": "",
		"things/odd/link": "-> a.txt", "things/odd/link to a folder": "-> sub", "things/odd/link up": "-> ..",
		"things/odd/link outside": "-> ../../outside", "things/odd/dead link": "-> nowhere",
		"things/odd/link with its whole path": "-> " + p.disk("outside"),
		"things/tool.sh":                      "#!/bin/sh",
		"things/only to read.txt":             "secret",
	})
	makeTree(p.t, things, 40, 1<<20)
	for _, name := range strangeNames {
		put(p.t, things, map[string]string{name: fmt.Sprintf("this is %q", name)})
	}
	if err := errors.Join(
		plain.Chmod(filepath.Join(things, "tool.sh"), 0o755),
		plain.Chmod(filepath.Join(things, "only to read.txt"), 0o400),
		plain.Mkfifo(filepath.Join(things, "odd", "pipe"), 0o600),
		plain.Chtimes(filepath.Join(things, "odd"), past, past),
		plain.Chtimes(filepath.Join(things, "odd", "sub"), past, past),
	); err != nil {
		p.t.Fatal(err)
	}
	// It has no path in the API, but it goes along with its folder.
	if err := plain.WriteFile(filepath.Join(things, "odd", "not \xff UTF-8"), []byte("raw"), 0o600); err != nil {
		p.t.Logf("this disk refuses names that are not UTF-8: %v", err)
	}
}

// everything returns what happens to all things in a folder that go to another one.
func (p *place) everything(from, to string) (all []rename) {
	p.t.Helper()
	entries, err := plain.ReadDir(p.disk(from))
	if err != nil {
		p.t.Fatal(err)
	}
	for _, entry := range entries {
		all = append(all, rename{path.Join(from, entry.Name()), path.Join(to, entry.Name())})
	}
	return all
}

// Files, folders and names of every kind get another folder, another name, go to the trash, and come
// back from each. They stay the same things of the disk, and nothing else changes.
func TestMoveRenameDeleteAndPutBack(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		p.makeThings()
		before := inventory(t, p.root)
		chosen := p.shown("things")
		moves := p.everything("things", "other/there")
		if len(chosen) != len(moves) {
			t.Fatalf("the engine shows %d things, but there are %d", len(chosen), len(moves))
		}

		items := p.whole(p.move("other/there", chosen...), len(chosen))
		for _, source := range chosen {
			item, want := items[source.Path], "other/there/"+strings.TrimPrefix(source.Path, "things/")
			if item.Target == nil || *item.Target != p.at(want) || item.Trashed != nil || item.Kind == nil || *item.Kind != source.Kind {
				t.Errorf("%q should be at %q: %+v", source.Path, want, item)
			}
		}
		p.want(before.after(t, nil, moves...))
		p.whole(p.move("things", p.shown("other/there")...), len(chosen))
		before = p.want(before.after(t, nil, append(moves, p.everythingBack(moves)...)...))

		deleted := p.remove(p.shown("things")...)
		items = p.whole(deleted, len(chosen))
		trash := p.trashOf("things", deleted)
		var gone []rename
		for _, m := range moves {
			gone = append(gone, rename{m.from, trash + strings.TrimPrefix(m.from, "things")})
		}
		p.want(before.after(t, []string{path.Dir(trash), trash}, gone...))
		places := map[string]string{}
		for _, source := range chosen {
			item, want := items[source.Path], trash+strings.TrimPrefix(source.Path, "things")
			if item.Target != nil || item.Trashed == nil || *item.Trashed != p.at(want) {
				t.Errorf("%q should be at %q: %+v", source.Path, want, item)
			}
			places[source.Path] = want
		}
		p.wantTrash(places)
		tr := p.transfer(http.MethodGet, deleted, "")
		if tr.InTrash != int64(len(chosen)) || tr.Target != nil || !slices.Equal(tr.Folders, []wire.Location{p.at("things")}) {
			t.Errorf("after the delete: %s, %+v, %+v", summary(tr), tr.Folders, tr.Target)
		}

		back := p.restore(deleted)
		p.whole(back, len(chosen))
		p.tidyTrash("things")
		p.want(before.after(t, nil, append(gone, p.everythingBack(gone)...)...))
		p.wantTrash(nil)
		if tr := p.transfer(http.MethodGet, deleted, ""); tr.InTrash != 0 {
			t.Errorf("when everything is back, there are still %d things in the trash", tr.InTrash)
		}
		if tr := p.transfer(http.MethodGet, back, ""); tr.Operation != wire.OperationRestore || tr.Target != nil {
			t.Errorf("the transfer that has brought them back: %s, %+v", summary(tr), tr.Target)
		}

		// One after the other, each gets a plain name and then its own again. Only the name of a
		// temporary file is not given to anything.
		chosen = slices.DeleteFunc(chosen, func(s wire.Source) bool { return s.Path == "things/fb-abc.partial" })
		for i, source := range chosen {
			p.whole(p.rename(source, fmt.Sprintf("renamed %d", i)), 1)
		}
		names := inventory(t, p.disk("things"))
		for i, source := range chosen {
			text, ok := names[fmt.Sprintf("renamed %d", i)]
			if !ok || source.Size != nil && !strings.Contains(text, fmt.Sprintf(" %d ", *source.Size)) {
				t.Errorf("%q is now %q", source.Path, text)
			}
			source.Path = fmt.Sprintf("things/renamed %d", i)
			p.whole(p.rename(source, strings.TrimPrefix(chosen[i].Path, "things/")), 1)
		}
		before.anyTime("things")
		p.want(before)
	})
}

// everythingBack is the way back.
func (p *place) everythingBack(moves []rename) (back []rename) {
	for _, m := range moves {
		back = append(back, rename{m.to, m.from})
	}
	return back
}

// The same with the command line, whose names are those of the disk.
func TestCommandsMoveRenameDeleteAndPutBack(t *testing.T) {
	t.Parallel()
	p := &place{engine: start(t), root: t.TempDir(), connection: wire.LocalID}
	p.makeThings()
	before := inventory(t, p.root)
	things := p.disk("things")
	run := func(wantCode int, args ...string) string {
		t.Helper()
		c := p.command(args...)
		c.Dir = things
		c.Env = append(c.Env[:len(c.Env):len(c.Env)], "PWD="+things)
		out, err := c.CombinedOutput()
		if c.ProcessState == nil {
			t.Fatal(err)
		}
		p.noSecret("the output", string(out))
		if code := c.ProcessState.ExitCode(); code != wantCode {
			t.Errorf("%.300q: code %d, want %d\n%s", args, code, wantCode, out)
		}
		return string(out)
	}
	moves := p.everything("things", "other/there")
	var names, others []string
	for _, m := range moves {
		names = append(names, "./"+path.Base(m.from))
		others = append(others, "../"+m.to)
	}
	run(0, append(append([]string{"mv"}, names...), "../other/there")...)
	p.want(before.after(t, nil, moves...))
	run(0, append(append([]string{"mv"}, others...), ".")...)
	now := p.want(before.after(t, nil, append(moves, p.everythingBack(moves)...)...))

	out := run(0, append([]string{"rm"}, names...)...)
	var all []wire.Transfer
	if err := p.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil || len(all) != 3 || all[0].Operation != wire.OperationDelete {
		t.Fatalf("the list of transfers has %d entries, %v", len(all), err)
	}
	relative := *p
	relative.root = "/" // for the paths of the API
	trash, err := filepath.Rel(p.root, "/"+relative.trashOf(strings.TrimPrefix(things, "/"), all[0].ID))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, ".filebridge-trash") || !strings.Contains(out, "transfers restore "+all[0].ID) {
		t.Errorf("rm does not say where the things are and how they come back:\n%s", out)
	}
	var gone []rename
	for _, m := range moves {
		gone = append(gone, rename{m.from, path.Join(trash, path.Base(m.from))})
	}
	p.want(now.after(t, []string{path.Dir(trash), trash}, gone...))
	// One by its own id, and the rest by the transfer.
	list := run(0, "trash")
	for _, entry := range p.trash() {
		if entry.Path == strings.TrimPrefix(things, "/")+"/tool.sh" {
			if !strings.Contains(list, entry.ID) || !strings.Contains(list, "/"+entry.Path) {
				t.Errorf("the trash does not show %s with its id %s:\n%s", entry.Path, entry.ID, list)
			}
			run(0, "trash", "restore", entry.ID)
		}
	}
	p.wantTrashWithout("tool.sh", len(names)-1)
	run(0, "transfers", "restore", all[0].ID)
	now = p.want(now.after(t, nil, append(gone, p.everythingBack(gone)...)...))

	for i, name := range []string{"two\nlines", "a‛b", "a‛‛b", "／", "‛／", "␊", "．．", " space at both ends ", "-rf", "x\x1b␛", "odd"} {
		if name == "．．" && !slices.Contains(strangeNames, name) {
			continue
		}
		plain := fmt.Sprintf("renamed %d", i)
		run(0, "rename", "--", "./"+name, plain)
		now = p.want(now.after(t, nil, rename{"things/" + name, "things/" + plain}))
		run(0, "rename", "--", "./"+plain, name)
		now = p.want(now.after(t, nil, rename{"things/" + plain, "things/" + name}))
	}

	run(0, "mkdir", "new")
	run(1, "mkdir", "new")
	run(1, "mkdir", "new/a/b")
	run(0, "mkdir", "-p", "new/a/b", "new")
	p.want(now.after(t, []string{"things/new", "things/new/a", "things/new/a/b"}))
	run(0, "rm", "new")
	now = inventory(t, p.root)

	// What cannot be done has a code for scripts, and changes nothing.
	run(1, "rm", "missing")
	run(1, "mv", "missing", "../other")
	run(1, "rename", "missing", "found")
	run(2, "rm")
	run(2, "mv", "tool.sh")
	run(2, "rename", "tool.sh")
	run(2, "mkdir")
	run(2, "rm", "odd/link to a folder/") // what the link leads to, or the link?
	run(2, "mv", "odd/link to a folder/", "../other")
	run(2, "rm", ".")
	run(2, "rm", "..")
	run(2, "rm", "odd/..")
	run(1, "mv", "tool.sh", "no such folder")
	p.want(now)
}

func (p *place) wantTrashWithout(name string, things int) {
	p.t.Helper()
	left := p.trash()
	for _, entry := range left {
		if path.Base(entry.Path) == name {
			p.t.Errorf("%s is back, but still in the list: %+v", name, entry)
		}
	}
	if len(left) != things {
		p.t.Errorf("there are %d things in the trash, want %d", len(left), things)
	}
}

// A link is a thing of its own, wherever it leads to and also if it leads nowhere. In another folder,
// a relative link can lead somewhere else, but it stays the same link.
func TestLinksAreMovedAsLinks(t *testing.T) {
	links := map[string]string{
		"to a folder": "precious", "to a file": "precious/x.txt", "up": "..", "dead": "nowhere",
		"to a folder with its whole path": "/precious", "to a file with its whole path": "/precious/x.txt",
	}
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{
			"home/precious/x.txt": "x", "home/precious/sub/y.txt": "y", "other/deep/": "",
			"home/docs/a.txt": "a", "home/docs/up": "-> ..", "home/docs/precious": "-> ../precious", "home/docs/dead": "-> nowhere",
			"home/docs/whole": "-> " + p.disk("home/precious"),
		})
		for name, target := range links {
			if strings.HasPrefix(target, "/") {
				target = p.disk("home" + target)
			}
			put(t, p.root, map[string]string{"home/" + name: "-> " + target})
		}
		// A server does not show a link that leads nowhere. The others are sent as they were shown.
		var chosen []wire.Source
		l, err := p.list(p.connection, "home")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range append(slices.Sorted(maps.Keys(links)), "docs") {
			source := p.sources("home/" + name)[0]
			for _, entry := range l.Entries {
				if entry.Name == name {
					source.Kind, source.Size, source.MTime = entry.Kind, entry.Size, entry.MTime
				}
			}
			if source.Kind == "" && (p.server == nil || name != "dead") {
				t.Errorf("%q is not in the list", name)
			}
			chosen = append(chosen, source)
		}
		now := inventory(t, p.root)
		step := func(id string, made []string, renames ...rename) {
			t.Helper()
			p.wholeWithWarnings(id, len(renames))
			now = p.want(now.after(t, made, renames...))
		}
		places := func(folder string) (sources []wire.Source, ways, back []rename) {
			for _, source := range chosen {
				name := path.Base(source.Path)
				sources = append(sources, p.sources(folder+"/"+name)...)
				ways = append(ways, rename{source.Path, folder + "/" + name})
				back = append(back, rename{folder + "/" + name, source.Path})
			}
			return sources, ways, back
		}

		there, ways, back := places("other/deep")
		step(p.move("other/deep", chosen...), nil, ways...)
		step(p.move("home", there...), nil, back...)
		for _, source := range chosen {
			step(p.rename(source, "renamed"), nil, rename{source.Path, "home/renamed"})
			step(p.rename(p.sources("home/renamed")[0], path.Base(source.Path)), nil, rename{"home/renamed", source.Path})
		}
		deleted := p.remove(chosen...)
		p.finished(deleted)
		trash := p.trashOf("home", deleted)
		_, ways, back = places(trash)
		step(deleted, []string{path.Dir(trash), trash}, ways...)
		restored := p.restore(deleted)
		p.finished(restored)
		p.tidyTrash("home")
		for folder := range now {
			if strings.HasPrefix(folder, path.Dir(trash)) && isFolder(now[folder]) && !strings.HasPrefix(folder, trash+"/") {
				delete(now, folder)
			}
		}
		step(restored, nil, back...)
	})
}

// As in a folder with releases, a link leads to one of the things that are chosen together with it. A
// server shows it as what it leads to, and when its turn comes, that has gone already.
func TestLinkGoesWithWhatItLeadsTo(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		things := map[string]string{"new/": "", "old/zz folder": "-> r00", "old/zz file": "-> f00"}
		for i := range 20 { // more than are moved at a time
			things[fmt.Sprintf("old/r%02d/x", i)], things[fmt.Sprintf("old/f%02d", i)] = "x", "f"
		}
		put(t, p.root, things)
		p.whole(p.move("new", p.shown("old")...), 42)
		left, err := plain.ReadDir(p.disk("old"))
		if err != nil || len(left) != 0 {
			t.Errorf("still at the old place: %v, %v", left, err)
		}
		id := p.remove(p.shown("new")...)
		p.whole(id, 42)
		for _, name := range []string{"zz folder", "zz file"} {
			if _, err := plain.Readlink(p.disk(p.trashOf("new", id) + "/" + name)); err != nil {
				t.Error(err)
			}
		}
		p.whole(p.restore(id), 42)
		for name, target := range map[string]string{"zz folder": "r00", "zz file": "f00"} {
			if got, err := plain.Readlink(p.disk("new/" + name)); err != nil || got != target {
				t.Errorf("%s leads to %q, %v", name, got, err)
			}
		}
	})
}

// A name that is taken is never replaced, whatever has it.
func TestNameThatIsTaken(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{
			"a.txt": "a", "photos/new.jpg": "new", "link": "-> a.txt", "empty/": "",
			"there/a.txt": "taken", "there/a (2).txt": "taken too", "there/photos/old.jpg": "old", "there/link": "-> nowhere",
			"there/empty/": "", "there/notes.txt/": "", "notes.txt": "a file",
		})
		now := inventory(t, p.root)

		id := p.move("there", p.sources("a.txt", "photos", "link", "empty", "notes.txt")...)
		p.wholeWithWarnings(id, 5)
		tr := p.transfer(http.MethodGet, id, "")
		if tr.OnConflict != wire.KeepBoth || !strings.Contains(strings.Join(tr.Warnings, "\n"), "a (3).txt") {
			t.Errorf("nobody says that things have other names: %s, %q", summary(tr), tr.OnConflict)
		}
		now = p.want(now.after(t, nil, rename{"a.txt", "there/a (3).txt"}, rename{"photos", "there/photos (2)"},
			rename{"link", "there/link (2)"}, rename{"empty", "there/empty (2)"}, rename{"notes.txt", "there/notes (2).txt"}))

		// With skip, it stays where it is.
		put(t, p.root, map[string]string{"a.txt": "a again"})
		now = inventory(t, p.root)
		skip, err := p.ask(wire.NewTransfer{Operation: wire.OperationMove, Sources: p.sources("a.txt"), Target: p.to("there"), OnConflict: wire.Skip})
		if err != nil {
			t.Fatal(err)
		}
		if tr := p.finished(skip.ID); tr.Files != (wire.FileCounts{Total: 1, Skipped: 1}) {
			t.Errorf("with skip: %s", summary(tr))
		}
		p.want(now)

		// A new name that is taken is an error, also if a dead link, an empty folder or a thing of
		// another kind has it. Some programs replace exactly those.
		for _, way := range [][2]string{
			{"a (2).txt", "a.txt"}, {"photos", "photos (2)"}, {"empty (2)", "empty"}, {"photos", "empty"}, {"a.txt", "empty"},
			{"a.txt", "link"}, {"photos", "link"}, {"link (2)", "link"}, {"photos", "a.txt"}, {"link", "a.txt"}, {"link", "empty"},
		} {
			reason := p.leftAlone(p.rename(p.sources("there/" + way[0])[0], way[1]))
			if reason.Code != wire.CodeExists {
				t.Errorf("%q to %q: %+v", way[0], way[1], reason)
			}
			p.want(now)
		}

		// The name that it has already is no other thing.
		same := p.rename(p.sources("a.txt")[0], "a.txt")
		p.complete(same)
		p.complete(p.move("", p.sources("a.txt")...))
		p.want(now)
		p.whole(p.rename(p.sources("a.txt")[0], "A.txt"), 1)
		now = p.want(now.after(t, nil, rename{"a.txt", "A.txt"}))
		if nfc, nfd := "caf\u00e9", "cafe\u0301"; keepsApart(t, nfc, nfd) {
			put(t, p.root, map[string]string{nfc: "another form of the same letter"})
			now = inventory(t, p.root)
			p.whole(p.rename(p.sources(nfc)[0], nfd), 1)
			now = p.want(now.after(t, nil, rename{nfc, nfd}))
		}
		if keepsApart(t, "a", "A") {
			put(t, p.root, map[string]string{"a.txt": "small"})
			now = inventory(t, p.root)
			if reason := p.leftAlone(p.rename(p.sources("A.txt")[0], "a.txt")); reason.Code != wire.CodeExists {
				t.Errorf("another thing in small letters: %+v", reason)
			}
			p.want(now)
		}
	})
}

// The commands say it to a script.
// A folder can have two paths, one of them through a link. Something that is moved to where it already is
// keeps its name.
func TestMoveToTheSameFolderThroughALink(t *testing.T) {
	t.Parallel()
	p := onThisComputer(start(t), t.TempDir())
	put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b", "way": "-> docs"})
	before := inventory(t, p.root)
	p.whole(p.move("way", p.sources("docs/a.txt", "docs/sub")...), 2)
	p.whole(p.move("docs", p.sources("way/a.txt")...), 1)
	p.want(before)
}

func TestCommandsWithANameThatIsTaken(t *testing.T) {
	t.Parallel()
	e, root := start(t), t.TempDir()
	put(t, root, map[string]string{"a.txt": "a", "b.txt": "b", "there/a.txt": "taken", "c.txt": "c"})
	now := inventory(t, root)
	out, errOut, code := e.run("", "mv", filepath.Join(root, "a.txt"), filepath.Join(root, "there"))
	if code != 0 || !strings.Contains(out+errOut, "a (2).txt") {
		t.Errorf("mv: code %d, %s%s", code, out, errOut)
	}
	now = wantInventory(t, root, now.after(t, nil, rename{"a.txt", "there/a (2).txt"}))
	out, errOut, code = e.run("", "rename", filepath.Join(root, "b.txt"), "c.txt")
	if code != 1 {
		t.Errorf("rename: code %d, %s%s", code, out, errOut)
	}
	for _, name := range []string{"", ".", "..", "there/b.txt", "../b.txt", ".filebridge-trash", ".Filebridge-Trash-1", "filebridge-trash", "fb-abc.partial", ".fb-abc.partial"} {
		if out, errOut, code := e.run("", "rename", filepath.Join(root, "b.txt"), name); code == 0 {
			t.Errorf("rename to %q: %s%s", name, out, errOut)
		}
	}
	wantInventory(t, root, now)
}

// Somebody else takes the name in the last moment.
func TestNameThatIsTakenRightBeforeTheRename(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"a.txt": "a", "b.txt": "b", "gone.txt": "gone", "there/": ""})
		deleted := p.remove(p.sources("gone.txt")...)
		p.whole(deleted, 1)
		trash := p.trashOf("", deleted)
		now := inventory(t, p.root)
		appear := map[string]string{"there/a.txt": "of somebody else", "c.txt": "of somebody else", "gone.txt": "of somebody else"}
		p.server.watch(func(r request, do func()) bool {
			if content, ok := appear[r.target]; ok && r.isRename() {
				if f, err := plain.Create(p.disk(r.target), 0o600); err == nil {
					f.WriteString(content)
					f.Close()
				}
			}
			return true
		})
		p.wholeWithWarnings(p.move("there", p.sources("a.txt")...), 1)
		if reason := p.leftAlone(p.rename(p.sources("b.txt")[0], "c.txt")); reason.Code != wire.CodeExists {
			t.Errorf("the reason is %+v", reason)
		}
		p.wholeWithWarnings(p.restore(deleted), 1)
		p.tidyTrash("")
		got := inventory(t, p.root)
		for name, content := range appear {
			if text := readFile(t, p.disk(name)); text != content {
				t.Errorf("%s has %q now", name, text)
			}
			now[name] = got[name]
		}
		delete(now, path.Dir(trash))
		want := now.after(t, nil, rename{"a.txt", "there/a (2).txt"}, rename{path.Join(trash, "gone.txt"), "gone (2).txt"})
		delete(want, trash)
		p.want(want)
	})
}

// A transfer can wait for hours. What has the name by then is perhaps not what the user has seen.
func TestThingThatHasChangedSinceItWasShown(t *testing.T) {
	const same = "nothing"
	later := past.Add(time.Hour)
	cases := []struct {
		change string
		before map[string]string
		after  map[string]string
		time   time.Time // of what is there after
	}{
		// The time is the old one, as after a restore from a backup.
		{"the size", map[string]string{"thing": "old"}, map[string]string{"thing": "a longer text"}, past},
		{"the time", map[string]string{"thing": "old"}, map[string]string{"thing": "new"}, later},
		{"a file to a folder", map[string]string{"thing": "old"}, map[string]string{"thing/precious.txt": "new"}, past},
		{"a folder to a file", map[string]string{"thing/": ""}, map[string]string{"thing": "new"}, past},
		{same, map[string]string{"thing": "old"}, nil, past},
	}
	atEveryPlace(t, func(t *testing.T, p *place) {
		operations := map[string]func(source wire.Source) wire.NewTransfer{
			"delete": func(source wire.Source) wire.NewTransfer {
				return wire.NewTransfer{Operation: wire.OperationDelete, Sources: []wire.Source{source}}
			},
			"move": func(source wire.Source) wire.NewTransfer {
				return wire.NewTransfer{Operation: wire.OperationMove, Sources: []wire.Source{source}, Target: p.to("there")}
			},
			"rename": func(source wire.Source) wire.NewTransfer { return p.renaming(source, "new name") },
		}
		// Each thing has a folder of its own, so the transfers are not in each other's way.
		put(t, p.root, map[string]string{"there/": ""})
		shown := map[string]wire.NewTransfer{}
		for operation, request := range operations {
			for _, c := range cases {
				folder := operation + "/" + c.change
				put(t, p.disk(folder), c.before)
				shown[folder] = request(p.shown(folder)[0])
			}
		}
		// The server is away when the user presses the button. This computer never is, so there the
		// thing changes between the list and the request.
		transfers := map[string]string{}
		begin := func() {
			for folder, request := range shown {
				transfers[folder] = p.begin(request)
			}
		}
		if p.server != nil {
			p.server.setAway(true)
			begin()
			for _, id := range transfers {
				p.await(id, "waiting", isWaiting)
			}
		}
		for operation := range operations {
			for _, c := range cases {
				if c.after == nil {
					continue
				}
				folder := p.disk(operation + "/" + c.change)
				if err := plain.Remove(filepath.Join(folder, "thing")); err != nil {
					t.Fatal(err)
				}
				put(t, folder, c.after)
				if err := plain.Chtimes(filepath.Join(folder, "thing"), c.time, c.time); err != nil {
					t.Fatal(err)
				}
			}
		}
		want := inventory(t, p.root)
		if p.server != nil {
			p.server.setAway(false)
		} else {
			begin()
		}
		for folder, id := range transfers {
			if path.Base(folder) == same {
				continue
			}
			if reason := p.leftAlone(id); reason.Code != wire.CodeChanged {
				t.Errorf("%s: %+v", folder, reason)
			}
			p.tidyTrash(folder)
			want.anyTime(folder)
		}
		for operation := range operations {
			p.whole(transfers[operation+"/"+same], 1)
		}
		trash := p.trashOf("delete/"+same, transfers["delete/"+same])
		p.want(want.after(t, []string{path.Dir(trash), trash}, rename{"delete/" + same + "/thing", trash + "/thing"},
			rename{"move/" + same + "/thing", "there/thing"}, rename{"rename/" + same + "/thing", "rename/" + same + "/new name"}))
	})
}

// Two transfers must not work with the same thing if one of them takes it away. The second one is
// refused while the first one waits for its server, in whatever order they come.
func TestTransfersInEachOthersWay(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	put(t, p.root, map[string]string{
		"docs/a/x.txt": "x", "docs/a/y.txt": "y", "docs/ab": "not in a", "other/z.txt": "z", "target/": "", "old/v.txt": "v", "old/w.txt": "w",
	})
	deleted := p.remove(p.sources("old/v.txt", "old/w.txt")...)
	p.whole(deleted, 2)
	entries := map[string]string{}
	for _, entry := range p.trash() {
		entries[entry.Path] = entry.ID
	}
	before := inventory(t, p.root)
	p.server.setAway(true)

	remove := func(paths ...string) wire.NewTransfer {
		return wire.NewTransfer{Operation: wire.OperationDelete, Sources: p.sources(paths...)}
	}
	move := func(from, to string) wire.NewTransfer {
		return wire.NewTransfer{Operation: wire.OperationMove, Sources: p.sources(from), Target: p.to(to)}
	}
	copies := func(from, to string) wire.NewTransfer {
		return wire.NewTransfer{Sources: p.sources(from), Target: p.to(to)}
	}
	renames := func(from, name string) wire.NewTransfer { return p.renaming(p.sources(from)[0], name) }
	list := func() (all []wire.Transfer) {
		if err := p.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	for _, test := range []struct {
		name     string
		one, two wire.NewTransfer
		together bool
	}{
		{"the same thing twice", remove("docs/a"), remove("docs/a"), false},
		{"something below", remove("docs/a"), remove("docs/a/x.txt"), false},
		{"a folder far above", remove("docs/a/x.txt"), move("docs", "target"), false},
		{"a copy of it", remove("docs/a"), copies("docs/a", "target"), false},
		{"a copy from below", move("docs/a", "target"), copies("docs/a/x.txt", "other"), false},
		{"a copy of the folder above", renames("docs/a", "b"), copies("docs", "target"), false},
		{"a copy that goes there", remove("docs/a"), copies("other/z.txt", "docs/a"), false},
		{"a copy that goes to a folder above", remove("target"), copies("other", "target"), false},
		{"a move that goes there", remove("target"), move("docs/a", "target"), false},
		{"a new name for the folder above", renames("docs", "papers"), move("docs/a/x.txt", "other"), false},
		{"one of many", remove("other/z.txt", "docs/a/y.txt"), copies("docs/a/y.txt", "target"), false},
		{"other letters", remove("Docs/A"), copies("docs/a", "target"), hidesNames()},
		{"a name that only begins in the same way", remove("docs/a"), remove("docs/ab"), true},
		{"other folders", remove("docs/a"), copies("other", "target"), true},
		{"two copies", copies("docs/a", "target"), copies("docs/a", "other"), true},
	} {
		for _, order := range [][2]wire.NewTransfer{{test.one, test.two}, {test.two, test.one}} {
			first, err := p.ask(order[0])
			if err != nil {
				t.Errorf("%s: the first one is refused: %v", test.name, err)
				continue
			}
			known := len(list())
			second, err := p.ask(order[1])
			if test.together {
				if err != nil {
					t.Errorf("%s: %v", test.name, err)
				} else {
					p.transfer(http.MethodPost, second.ID, "/cancel")
				}
			} else if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != first.ID {
				t.Errorf("%s: the answer names %+v, not %s", test.name, e.Details, first.ID)
			} else if n := len(list()); n != known {
				t.Errorf("%s: the transfer that was refused is in the list", test.name)
			}
			// A pause is not the end, and a cancellation is.
			if !test.together {
				p.transfer(http.MethodPost, first.ID, "/pause")
				_, err = p.ask(order[1])
				wantCode(t, err, wire.CodeInUse)
			}
			p.transfer(http.MethodPost, first.ID, "/cancel")
			p.await(first.ID, "cancelled", func(tr wire.Transfer) bool { return tr.State == wire.TransferCancelled })
			if second, err = p.ask(order[1]); err != nil {
				t.Errorf("%s, after the first one was cancelled: %v", test.name, err)
				continue
			}
			p.transfer(http.MethodPost, second.ID, "/cancel")
		}
	}

	// What is on its way back from the trash.
	first, err := p.restoreEntries(entries["old/v.txt"])
	if err != nil {
		t.Fatal(err)
	}
	inUse := func(what string, err error) {
		t.Helper()
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != first.ID {
			t.Errorf("%s: the answer names %+v, not %s", what, e.Details, first.ID)
		}
	}
	_, err = p.restoreEntries(entries["old/v.txt"], entries["old/w.txt"])
	inUse("the same entry again", err)
	_, err = p.ask(remove("old"))
	inUse("the folder that it goes to", err)
	for _, entry := range p.trash() {
		if entry.Restoring != (entry.Path == "old/v.txt") {
			t.Errorf("on its way back: %+v", entry)
		}
	}
	// The rest of what the transfer has deleted can come back too, but not twice.
	var second wire.Transfer
	rest := "/v1/transfers/" + deleted + "/restore"
	if err := p.do(http.MethodPost, rest, nil, &second); err != nil || !slices.Equal(second.Sources, []wire.Location{p.at("old/w.txt")}) {
		t.Errorf("the rest: %+v, %v", second.Sources, err)
	}
	inUse("the rest again", p.do(http.MethodPost, rest, nil, nil))
	p.want(before)
	p.server.setAway(false)
	p.whole(first.ID, 1)
	p.whole(second.ID, 1)
	p.tidyTrash("old")
	if text := readFile(t, p.disk("old/v.txt")) + readFile(t, p.disk("old/w.txt")); text != "vw" {
		t.Errorf("back are %q", text)
	}
	p.wantTrash(nil)

	// The command line names the transfer that is in the way.
	p.server.setAway(true)
	waiting := p.remove(p.sources("docs/a")...)
	if out, errOut, code := p.run("", "rm", p.connection+":docs/a/x.txt"); code != 1 || !strings.Contains(out+errOut, waiting) {
		t.Errorf("rm: code %d, %s%s", code, out, errOut)
	}
}
