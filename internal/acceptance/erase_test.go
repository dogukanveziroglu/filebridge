//go:build unix

package acceptance

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about deleting for good what is in the trash. Nobody can undo that, so they believe
// nothing that the engine says about it, and there is something precious behind every link and on every
// disk. Those about a server or an engine that fails in the middle are in erasefaults_test.go, those about
// emptying the trash and about other transfers in erasemany_test.go, and those about disks in
// erasemounts_linux_test.go.

// ownFolder finds the folder of t.TempDir in a path.
var ownFolder = regexp.MustCompile(`^/.*/Test[^/]*/[0-9]{3}`)

// onlyOurs ends the test if an erase could reach anything that does not belong to the test. The place has
// to be in a folder of t.TempDir, and so does what every link in it leads to, also a link that leads
// nowhere. It runs before every erase, because an engine with a fault must not find a file of the user.
func (p *place) onlyOurs() {
	p.t.Helper()
	// A vault inside an encrypted folder has a different name on disk. Check the logical path, the physical path and its actual destination.
	stored := plain.atFolder(p.root)
	real, err := filepath.EvalSymlinks(stored)
	if err != nil {
		p.t.Fatal(err)
	}
	var ours []string
	for _, root := range []string{p.root, stored, real} {
		found := ownFolder.FindString(root)
		if found == "" {
			p.t.Fatalf("%s is not in a folder of the test", root)
		}
		ours = append(ours, filepath.Dir(found)) // all folders of one test are side by side
	}
	isOurs := func(full string) bool {
		return slices.ContainsFunc(ours, func(folder string) bool { return strings.HasPrefix(full, folder+"/") })
	}
	err = plain.WalkDir(p.root, func(full string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // another transfer has taken it away
		}
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		target, err := plain.Readlink(full)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(full), target)
		}
		if end, err := filepath.EvalSymlinks(target); !isOurs(filepath.Clean(target)) || err == nil && !isOurs(end) {
			return fmt.Errorf("the link %s leads out of the test, to %s", full, target)
		}
		return nil
	})
	if err != nil {
		p.t.Fatal(err)
	}
}

// askErase sends a request to delete things for good.
func (p *place) askErase(request wire.EraseTrash) (wire.Transfer, error) {
	p.t.Helper()
	p.onlyOurs()
	var t wire.Transfer
	err := p.do(http.MethodPost, "/v1/trash/erase", request, &t)
	return t, err
}

// erase deletes these things for good, and returns the id of the transfer.
func (p *place) erase(entries ...wire.TrashEntry) string {
	p.t.Helper()
	t, err := p.askErase(wire.EraseTrash{IDs: idsOf(entries)})
	if err != nil {
		p.t.Fatalf("deleting for good: %v", err)
	}
	return t.ID
}

func idsOf(entries []wire.TrashEntry) (ids []string) {
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids
}

// counted returns what the first page of the trash says about everything that matches.
func (e *engine) counted(query url.Values) wire.TrashTotals {
	e.t.Helper()
	var page wire.Trash
	if err := e.do(http.MethodGet, "/v1/trash?"+query.Encode(), nil, &page); err != nil {
		e.t.Fatal(err)
	}
	if page.Totals == nil {
		e.t.Fatal("the first page of the trash has no totals")
	}
	return *page.Totals
}

func (p *place) totals() wire.TrashTotals {
	p.t.Helper()
	return p.counted(url.Values{"connection": {p.connection}})
}

// all is a request for everything in the trash of the place, as far as it has been counted.
func (p *place) all(seen wire.TrashTotals) wire.EraseTrash {
	return wire.EraseTrash{All: &wire.AllTrash{TrashFilter: wire.TrashFilter{Connection: &p.connection}, Seen: seen.Seen}}
}

// empty deletes everything for good that is in the trash of the place.
func (p *place) empty() string {
	p.t.Helper()
	t, err := p.askErase(p.all(p.totals()))
	if err != nil {
		p.t.Fatalf("emptying the trash: %v", err)
	}
	return t.ID
}

// inTrash returns the entries of things by their old paths.
func (p *place) inTrash(paths ...string) (entries []wire.TrashEntry) {
	p.t.Helper()
	all := map[string]wire.TrashEntry{}
	for _, entry := range p.trash() {
		all[entry.Path] = entry
	}
	for _, at := range paths {
		entry, ok := all[at]
		if !ok {
			p.t.Fatalf("%q is not in the list of the trash", at)
		}
		entries = append(entries, entry)
	}
	return entries
}

// gone waits for the end of an erase that has to delete all of these things, as the list had them before.
func (e *engine) gone(id string, entries ...wire.TrashEntry) {
	e.t.Helper()
	t, things := e.finished(id), len(entries)
	if t.Operation != wire.OperationErase || t.Files != (wire.FileCounts{Total: int64(things), Done: int64(things)}) || t.Reason != nil ||
		len(t.Warnings) != 0 || !t.Scanned || t.FinishedAt == nil || t.Erased != 0 {
		e.t.Errorf("not all of %d things are gone: %s; scanned %t, ended %v, erased %d", things, summary(t), t.Scanned, t.FinishedAt, t.Erased)
	}
	if t.Target != nil || len(t.Folders) != 0 || t.InTrash != 0 || t.OnConflict != "" || t.Name != "" {
		e.t.Errorf("an erase brings nothing anywhere: %+v, %+v, %d in the trash, %q, %q", t.Target, t.Folders, t.InTrash, t.OnConflict, t.Name)
	}
	places, old := map[wire.Location]bool{}, map[wire.Location]bool{}
	for _, entry := range entries {
		places[wire.Location{Connection: entry.Connection, Path: entry.Place}] = true
		old[wire.Location{Connection: entry.Connection, Path: entry.Path}] = true
	}
	if len(t.Sources) != min(things, 100) {
		e.t.Errorf("the transfer shows %d old places of %d things", len(t.Sources), things)
	}
	for _, source := range t.Sources {
		if !old[source] {
			e.t.Errorf("the transfer says that something was at %+v", source)
		}
	}
	items, problems := e.items(id, ""), 0
	for _, item := range items {
		if !places[item.Source] || item.State != wire.ItemDone || item.Error != nil || item.Target != nil || item.Trashed != nil {
			if problems++; problems <= 5 {
				e.t.Errorf("%q: %+v, %+v", item.Source.Path, item, item.Error)
			}
		}
	}
	if len(items) != things {
		e.t.Errorf("the transfer has %d items, want %d", len(items), things)
	}
}

// notGone waits for the end of an erase that can delete none of its things. It returns the reasons.
func (e *engine) notGone(id string, things int, code wire.Code) (reasons []string) {
	e.t.Helper()
	t, failed := e.finished(id), e.items(id, wire.ItemFailed)
	if t.Files != (wire.FileCounts{Total: int64(things), Failed: int64(things)}) || len(failed) != things {
		e.t.Fatalf("not %d failures: %s, %+v", things, summary(t), e.items(id, ""))
	}
	for _, item := range failed {
		if item.Error == nil || item.Error.Code != code || item.Error.Message == "" {
			e.t.Errorf("%q: the reason is %+v, want %s", item.Source.Path, item.Error, code)
			continue
		}
		reasons = append(reasons, item.Error.Message)
	}
	return reasons
}

// without returns what is left when things are gone, with all that is in them.
func (all tree) without(t *testing.T, paths ...string) tree {
	t.Helper()
	want := maps.Clone(all)
	for _, at := range paths {
		if _, ok := want[at]; !ok {
			t.Fatalf("%q was never there, so this test is wrong", at)
		}
		maps.DeleteFunc(want, func(name, _ string) bool { return name == at || strings.HasPrefix(name, at+"/") })
		want.anyTime(path.Dir(at))
	}
	return want
}

// placesOf returns where things are now.
func placesOf(entries []wire.TrashEntry) (places []string) {
	for _, entry := range entries {
		places = append(places, entry.Place)
	}
	return places
}

// awaitGone waits until the engine has removed a folder. It does so right after the last thing in it.
func (p *place) awaitGone(folder string) {
	p.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		_, err := plain.Lstat(p.disk(folder))
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		if err != nil || time.Now().After(deadline) {
			left, _ := plain.ReadDir(p.disk(folder))
			p.t.Fatalf("%q is still there, with %v, %v", folder, left, err)
		}
	}
}

// Files, folders with content, links and names of every kind go one by one, several at a time and all at
// once. Everything else stays: what is beside them in the trash, what is in another trash, and what has
// never been deleted.
func TestDeleteForGood(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		p.makeThings()
		deep := 200
		if hidesNames() {
			deep = 100 // the system takes paths of 4,096 bytes, and an encrypted name has at least 26
		}
		put(t, p.root, map[string]string{
			"things/deep" + strings.Repeat("/d", deep) + "/the last one.txt": "deep",
			"other/kept.txt": "kept", "other/kept/sub/a.txt": "kept too",
		})
		_, inOther := p.deletedNow("other/kept.txt", "other/kept")
		// The API writes some names in another way than the disk. So each thing gets a time of its own, by
		// which it can be found.
		names := map[int64]string{}
		for i, thing := range p.everything("things", "") {
			changed := past.Add(time.Duration(i) * time.Hour)
			names[changed.Unix()] = path.Base(thing.from)
			if err := plain.Chtimes(p.disk(thing.from), changed, changed); err != nil {
				t.Fatal(err)
			}
		}
		chosen := p.shown("things")
		id := p.remove(chosen...)
		p.whole(id, len(chosen))
		trash := p.trashOf("things", id)
		listed := map[string]string{"other/kept.txt": inOther + "/kept.txt", "other/kept": inOther + "/kept"}
		left := map[string]string{} // the paths of the API by the names on the disk
		for _, source := range chosen {
			listed[source.Path] = trash + strings.TrimPrefix(source.Path, "things")
			left[names[source.MTime.Unix()]] = source.Path
		}
		if len(left) != len(chosen) {
			t.Fatalf("only %d of %d things were found on the disk", len(left), len(chosen))
		}
		p.wantTrash(listed)
		now := inventory(t, p.root)

		pick := func(names ...string) (entries []wire.TrashEntry) {
			t.Helper()
			var paths []string
			for _, name := range names {
				if left[name] == "" {
					t.Fatalf("%q is not in the trash any more", name)
				}
				paths = append(paths, left[name])
				delete(listed, left[name])
				delete(left, name)
				now = now.without(t, trash+"/"+name)
			}
			return p.inTrash(paths...)
		}
		for _, name := range []string{"odd", "deep", "empty folder", "two\nlines", "a‛b", "a‛‛b", "x\x01␁", "␊", "／", "-rf", "fb-abc.partial", "only to read.txt", "large.bin"} {
			entries := pick(name)
			p.gone(p.erase(entries...), entries...)
			now = p.want(now)
			p.wantTrash(listed)
		}
		some := pick(slices.Sorted(maps.Keys(left))[:12]...)
		p.gone(p.erase(some...), some...)
		now = p.want(now)
		if n := p.transfer(http.MethodGet, id, "").InTrash; n != int64(len(left)) {
			t.Errorf("the transfer says that %d of its things are in the trash, want %d", n, len(left))
		}
		p.putBack(p.inTrash("other/kept.txt", "other/kept")...)
		p.tidyTrash("other")
		now = p.want(now.after(t, nil, rename{inOther + "/kept.txt", "other/kept.txt"}, rename{inOther + "/kept", "other/kept"}).without(t, path.Dir(inOther)))

		if n := p.totals(); n.Things != int64(len(left)) || n.Left != 0 || n.Holds != 0 {
			t.Errorf("%d things are in the trash, and the engine counts %+v", len(left), n)
		}
		rest := pick(slices.Sorted(maps.Keys(left))...)
		last := p.empty()
		p.gone(last, rest...)
		p.awaitGone(path.Dir(trash))
		p.want(now.without(t, path.Dir(trash)))
		p.wantTrash(nil)
		if n := p.totals(); n.Things != 0 || n.Bytes != 0 || n.Unsized != 0 || n.Left != 0 || n.Holds != 0 {
			t.Errorf("nothing is in the trash, and the engine counts %+v", n)
		}
		if n := p.transfer(http.MethodGet, id, "").InTrash; n != 0 {
			t.Errorf("the transfer says that %d of its things are in the trash", n)
		}
		// Nothing of that comes back.
		for _, id := range []string{id, last} {
			wantCode(t, p.do(http.MethodPost, "/v1/transfers/"+id+"/restore", nil, nil), wire.CodeBadRequest)
		}
		_, err := p.restoreEntries(rest[0].ID)
		wantCode(t, err, wire.CodeNotFound)
	})
}

// The folders of Go modules, for example, may not be written to, not even by their owner.
func TestDeleteForGoodFoldersThatAreOnlyToRead(t *testing.T) {
	t.Parallel()
	p := onThisComputer(start(t), t.TempDir())
	put(t, p.root, map[string]string{
		"docs/mod/a@v1/x.go": "x", "docs/mod/a@v1/sub/y.go": "y", "docs/mod/a@v1/empty/": "",
		"docs/mod/a@v1/link": "-> " + p.disk("precious"), "precious/z.go": "z",
	})
	readOnly := []string{"docs/mod/a@v1/sub", "docs/mod/a@v1/empty", "docs/mod/a@v1", "precious"}
	for _, folder := range readOnly {
		if err := plain.Chmod(p.disk(folder), 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { // or nobody could delete what is left after a failure
		plain.WalkDir(p.root, func(full string, d fs.DirEntry, err error) error {
			if d.IsDir() {
				plain.Chmod(full, 0o700)
			}
			return nil
		})
	})
	before := inventory(t, p.root)
	p.deletedNow("docs/mod")
	entries := p.inTrash("docs/mod")
	p.gone(p.erase(entries...), entries...)
	p.awaitGone("docs/.filebridge-trash")
	p.want(before.without(t, "docs/mod")) // with the rights of the folder behind the link
	p.wantTrash(nil)
}

// A link is deleted as a link, wherever it leads to, and wherever it would lead to from the place in which
// the engine works with it. So there is something precious in every folder above.
func TestLinksAreDeletedForGoodAsLinks(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		const home = "a/b/c/home"
		things := map[string]string{home + "/docs/a.txt": "a", home + "/docs/sub/b.txt": "b"}
		for _, folder := range []string{"", "a/", "a/b/", "a/b/c/", home + "/"} {
			things[folder+"precious/x.txt"] = "x in " + folder
			things[folder+"precious/sub/y.txt"] = "y in " + folder
		}
		targets := []string{
			".", "..", "../..", "../../..", "nowhere", "../nowhere", "itself", p.root, p.disk("a"), p.disk(home), p.disk(home + "/nowhere"),
			p.disk(home + "/precious"), p.disk(home + "/precious/x.txt"),
		}
		for up := range 5 {
			targets = append(targets, strings.Repeat("../", up)+"precious", strings.Repeat("../", up)+"precious/x.txt")
		}
		var names []string
		for i, target := range targets {
			name := fmt.Sprintf("link %02d", i)
			if target == "itself" {
				target = name
			}
			// This server cannot describe such a link, so nobody can delete it alone.
			if target != name || p.server == nil || p.server.program != "" {
				names = append(names, name)
			}
			for _, folder := range []string{"", "docs/", "docs/sub/"} {
				things[home+"/"+folder+name] = "-> " + target
			}
		}
		put(t, p.root, things)
		before := inventory(t, p.root)

		// Every second one is sent as a client has seen it. A server shows most links as what they lead to.
		l, err := p.list(p.connection, home)
		if err != nil {
			t.Fatal(err)
		}
		var chosen []wire.Source
		var paths []string
		for i, name := range append(names, "docs") {
			source := p.sources(home + "/" + name)[0]
			for _, entry := range l.Entries {
				if entry.Name == name && i%2 == 0 {
					source.Kind, source.Size, source.MTime = entry.Kind, entry.Size, entry.MTime
				}
			}
			chosen, paths = append(chosen, source), append(paths, source.Path)
		}
		deleted := p.remove(chosen...)
		p.wholeWithWarnings(deleted, len(chosen))
		trash := p.trashOf(home, deleted)
		var gone []rename
		for _, at := range paths {
			gone = append(gone, rename{at, trash + strings.TrimPrefix(at, home)})
		}
		now := p.want(before.after(t, []string{path.Dir(trash), trash}, gone...))

		one := p.inTrash(fmt.Sprintf("%s/link %02d", home, slices.Index(targets, "../../precious")), home+"/docs")
		for _, entry := range one {
			p.gone(p.erase(entry), entry)
			now = p.want(now.without(t, entry.Place))
		}
		rest := p.inTrash(slices.DeleteFunc(paths, func(at string) bool { return at == one[0].Path || at == one[1].Path })...)
		p.gone(p.empty(), rest...)
		p.awaitGone(path.Dir(trash))
		p.want(now.without(t, path.Dir(trash)))
		p.wantTrash(nil)
	})
}

// The folder with the trash can have a path through a link. If that leads somewhere else by then, the engine
// finds nothing there, and does not take that for the end.
func TestDeleteForGoodThroughALink(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{
			"releases/5/f.txt": "f", "releases/5/docs/a.txt": "a", "releases/5/stays.txt": "stays",
			"releases/6/f.txt": "f", "releases/6/docs/a.txt": "a", "current": "-> releases/5",
		})
		before := inventory(t, p.root)
		id := p.remove(p.sources("current/f.txt", "current/docs")...)
		p.whole(id, 2)
		trash := p.trashOf("releases/5", id)
		entries := p.inTrash("current/f.txt", "current/docs")
		lead := func(target string) {
			t.Helper()
			if err := errors.Join(plain.Remove(p.disk("current")), plain.Symlink(target, p.disk("current"))); err != nil {
				t.Fatal(err)
			}
		}
		lead("releases/6")
		now := inventory(t, p.root)
		p.notGone(p.erase(entries...), 2, wire.CodePathNotFound)
		p.want(now)
		lead("releases/5")
		p.gone(p.erase(entries...), entries...)
		p.awaitGone(path.Dir(trash))
		after := before.without(t, "releases/5/f.txt", "releases/5/docs")
		after["current"] = inventory(t, p.root)["current"]
		p.want(after)
		p.wantTrash(nil)
	})
}

// In a folder that several accounts share, another one can exchange a folder of the trash for a link. Then
// the same names with the same sizes and times can be somewhere else, and nobody has deleted those.
func TestTrashThatWasExchangedForALink(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		for _, test := range []struct {
			name  string
			whole bool // the trash itself, or the folder of the operation
			link  func(target string) string
		}{
			{"folder of the operation", false, func(target string) string { return p.disk(target) }},
			{"folder of the operation, relative", false, func(target string) string { return "../../" + target }},
			{"trash", true, func(target string) string { return p.disk(target) }},
			{"trash, relative", true, func(target string) string { return "../" + target }},
		} {
			folder := "docs of the " + test.name
			put(t, p.root, map[string]string{folder + "/thesis.txt": "the only one", folder + "/pictures/1.jpg": "1", folder + "/stays.txt": "stays"})
			before := inventory(t, p.root)
			_, trash := p.deletedNow(folder+"/thesis.txt", folder+"/pictures")
			exchanged, precious := trash, "precious "+test.name
			if test.whole {
				exchanged = path.Dir(trash)
			}
			if err := errors.Join(plain.Rename(p.disk(exchanged), p.disk(precious)), plain.Symlink(test.link(precious), p.disk(exchanged))); err != nil {
				t.Fatal(err)
			}
			if _, err := plain.Stat(p.disk(trash + "/thesis.txt")); err != nil {
				t.Fatalf("the link leads nowhere, so this test proves nothing: %v", err)
			}
			now := inventory(t, p.root)
			entries := p.inTrash(folder+"/thesis.txt", folder+"/pictures")
			for range 2 { // to ask for the same again is no answer to that
				p.notGone(p.erase(entries...), 2, wire.CodeChanged)
				p.want(now)
			}
			p.notGone(p.empty(), 2, wire.CodeChanged)
			p.want(now)
			for _, entry := range p.inTrash(folder+"/thesis.txt", folder+"/pictures") {
				if entry.Incomplete || entry.Problem == nil || entry.Problem.Code != wire.CodeChanged {
					t.Errorf("%s: nothing was deleted, and the list says %+v", test.name, entry)
				}
			}

			if err := errors.Join(plain.Remove(p.disk(exchanged)), plain.Rename(p.disk(precious), p.disk(exchanged))); err != nil {
				t.Fatal(err)
			}
			p.gone(p.erase(entries...), entries...)
			p.awaitGone(path.Dir(trash))
			before.anyTime(folder)
			p.want(before.without(t, folder+"/thesis.txt", folder+"/pictures"))
		}
	})
}

// Something else has got into the place of a deleted thing, or it has the name that the thing had before.
// Nobody has asked to delete that. If the user asks again after the list has shown it, it goes.
func TestSomethingElseIsAtThePlace(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		later := past.Add(time.Hour)
		cases := map[string]struct {
			before, after map[string]string
			time          time.Time // of what is there after
		}{
			"another size":       {map[string]string{"thing": "old"}, map[string]string{"thing": "a longer text"}, past},
			"another time":       {map[string]string{"thing": "old"}, map[string]string{"thing": "new"}, later},
			"a folder, no file":  {map[string]string{"thing": "old"}, map[string]string{"thing/precious.txt": "new"}, past},
			"a file, no folder":  {map[string]string{"thing/a.txt": "a"}, map[string]string{"thing": "new"}, past},
			"a link, no file":    {map[string]string{"thing": "old"}, map[string]string{"thing": "-> " + p.disk("precious/x.txt")}, past},
			"a link, no folder":  {map[string]string{"thing/a.txt": "a"}, map[string]string{"thing": "-> " + p.disk("precious")}, past},
			"the same as before": {map[string]string{"thing": "old"}, nil, past},
		}
		put(t, p.root, map[string]string{"precious/x.txt": "old", "precious/a.txt": "a"})
		places, entries := map[string]string{}, map[string]wire.TrashEntry{}
		for name, c := range cases {
			put(t, p.disk(name), c.before)
			_, trash := p.deletedNow(name + "/thing")
			places[name], entries[name] = trash+"/thing", p.inTrash(name + "/thing")[0]
			put(t, p.disk(name), map[string]string{"thing": "a new one at the old place"})
			if c.after == nil {
				continue
			}
			if err := plain.RemoveAll(p.disk(places[name])); err != nil {
				t.Fatal(err)
			}
			put(t, p.disk(trash), c.after)
			if !strings.HasPrefix(c.after["thing"], "->") {
				if err := plain.Chtimes(p.disk(places[name]), c.time, c.time); err != nil {
					t.Fatal(err)
				}
			}
		}
		now := inventory(t, p.root)
		for name := range cases {
			// A server shows a link as what it leads to, so nobody knows whether it was one before.
			goes := name == "the same as before" || p.remote && strings.HasPrefix(name, "a link")
			id := p.erase(entries[name])
			if goes {
				p.gone(id, entries[name])
			} else {
				p.notGone(id, 1, wire.CodeChanged)
				p.want(now)
				entry := p.inTrash(name + "/thing")[0]
				if entry.Problem == nil || entry.Problem.Code != wire.CodeChanged || entry.Incomplete {
					t.Errorf("%s: the list says %+v, %+v", name, entry, entry.Problem)
				}
				if info, err := plain.Lstat(p.disk(places[name])); err != nil || info.Mode().IsRegular() && (entry.Size == nil || *entry.Size != info.Size()) ||
					entry.Kind == nil || info.IsDir() != (*entry.Kind == wire.Folder) {
					t.Errorf("%s: the list does not show what is there: %+v, %v", name, entry, err)
				}
				p.gone(p.erase(entry), entry)
			}
			p.awaitGone(name + "/.filebridge-trash")
			now = p.want(now.without(t, name+"/.filebridge-trash"))
		}
		p.wantTrash(nil)
	})
}

// What nobody finds at its place stays in the list, because its disk may only be away. The user takes it
// off, and only that.
func TestMissingThingsStayInTheList(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		files := map[string]string{}
		for _, folder := range []string{"emptied", "renamed", "one", "fine"} {
			files[folder+"/a.txt"], files[folder+"/sub/b.txt"], files[folder+"/stays.txt"] = "a", "b", "stays"
		}
		put(t, p.root, files)
		trash, entries := map[string]string{}, map[string][]wire.TrashEntry{}
		for _, folder := range []string{"emptied", "renamed", "one", "fine"} {
			_, trash[folder] = p.deletedNow(folder+"/a.txt", folder+"/sub")
			entries[folder] = p.inTrash(folder+"/a.txt", folder+"/sub")
		}
		forget := func(request wire.ForgetTrash) (int, error) {
			t.Helper()
			var answer wire.ForgottenTrash
			err := p.do(http.MethodPost, "/v1/trash/forget", request, &answer)
			return answer.Removed, err
		}
		inList := func(folders ...string) {
			t.Helper()
			want := map[string]string{}
			for _, folder := range folders {
				for _, entry := range entries[folder] {
					if entry.ID != "" {
						want[entry.Path] = entry.Place
					}
				}
			}
			p.wantTrash(want)
		}

		// Somebody has emptied one trash without the engine. Another one has a new name, as if its disk
		// were not mounted. In the third one, only a single thing is gone, and that is what was wanted.
		err := errors.Join(
			plain.RemoveAll(p.disk("emptied/.filebridge-trash")),
			plain.Rename(p.disk("renamed/.filebridge-trash"), p.disk("renamed/away")),
			plain.Remove(p.disk(trash["one"]+"/a.txt")),
		)
		if err != nil {
			t.Fatal(err)
		}
		now := inventory(t, p.root)
		for range 2 {
			p.notGone(p.erase(append(entries["emptied"], entries["renamed"]...)...), 4, wire.CodePathNotFound)
			p.want(now)
			inList("emptied", "renamed", "one", "fine")
		}
		for _, entry := range p.inTrash("emptied/a.txt", "emptied/sub", "renamed/a.txt", "renamed/sub") {
			if entry.Problem == nil || entry.Problem.Code != wire.CodePathNotFound || entry.Erasing || entry.Incomplete {
				t.Errorf("the list does not say what is wrong with %q: %+v", entry.Path, entry)
			}
		}
		p.gone(p.erase(entries["one"][0]), entries["one"][0])
		entries["one"][0] = wire.TrashEntry{}
		p.want(now)
		inList("emptied", "renamed", "one", "fine")

		// An entry without a problem stays, also if it is asked for together with others.
		for _, ids := range [][]string{idsOf(entries["fine"]), {entries["emptied"][0].ID, entries["fine"][0].ID}} {
			if _, err := forget(wire.ForgetTrash{IDs: ids}); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("taking an entry without a problem off the list: %v", err)
			}
		}
		for what, bad := range map[string]wire.ForgetTrash{
			"nothing": {}, "both": {IDs: idsOf(entries["emptied"]), Missing: true}, "no connection": {Missing: true, Connection: new(string)},
		} {
			if n, err := forget(bad); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("%s: %d removed, %v", what, n, err)
			}
		}
		inList("emptied", "renamed", "one", "fine")

		// The disk is back.
		if err := plain.Rename(p.disk("renamed/away"), p.disk("renamed/.filebridge-trash")); err != nil {
			t.Fatal(err)
		}
		p.gone(p.erase(entries["renamed"]...), entries["renamed"]...)
		p.awaitGone("renamed/.filebridge-trash")
		now = p.want(now.without(t, "renamed/away"))
		inList("emptied", "one", "fine")

		if n, err := forget(wire.ForgetTrash{IDs: []string{entries["emptied"][0].ID}}); err != nil || n != 1 {
			t.Errorf("taken off the list: %d, %v", n, err)
		}
		entries["emptied"][0] = wire.TrashEntry{}
		inList("emptied", "one", "fine")
		if n, err := forget(wire.ForgetTrash{Missing: true, Connection: &p.connection}); err != nil || n != 1 {
			t.Errorf("all missing ones: %d, %v", n, err)
		}
		inList("one", "fine")
		if n, err := forget(wire.ForgetTrash{Missing: true}); err != nil || n != 0 {
			t.Errorf("when none is missing: %d, %v", n, err)
		}
		p.want(now)
		p.putBack(entries["fine"]...)
		p.gone(p.empty(), entries["one"][1])
		p.wantTrash(nil)
	})
}

// What was in the trash of a folder goes with the folder, and with nothing that only has a similar name.
func TestThingsInsideOfAnotherGoWithIt(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		big, small := "Docs", "docs"
		if !keepsApart(t, big, small) {
			small = "docs 2"
		}
		files := map[string]string{"stays.txt": "stays"}
		for _, folder := range []string{big, small, big + ".old"} {
			files[folder+"/a.txt"], files[folder+"/sub/b.txt"], files[folder+"/c.txt"] = "a", "b", "c"
		}
		put(t, p.root, files)
		before := inventory(t, p.root)
		for _, folder := range []string{big, small, big + ".old"} {
			p.deletedNow(folder + "/a.txt")
			p.deletedNow(folder + "/sub/b.txt")
		}
		_, trash := p.deletedNow(big, small, big+".old")
		holds := func(want map[string]int64) {
			t.Helper()
			all := p.trash()
			if len(all) != 3*len(want) {
				t.Errorf("there are %d entries, want %d", len(all), 3*len(want))
			}
			for _, entry := range all {
				if entry.Holds != want[entry.Path] {
					t.Errorf("%q holds %d others, want %d", entry.Path, entry.Holds, want[entry.Path])
				}
			}
		}
		holds(map[string]int64{big: 2, small: 2, big + ".old": 2})
		now := inventory(t, p.root)

		p.gone(p.erase(p.inTrash(big)...), wire.TrashEntry{Connection: p.connection, Path: big, Place: trash + "/" + big})
		now = p.want(now.without(t, trash+"/"+big))
		holds(map[string]int64{small: 2, big + ".old": 2})
		// Only what is inside. The folder stays as it was, and can come back.
		inner := p.inTrash(small + "/a.txt")
		p.gone(p.erase(inner...), inner...)
		p.awaitGone(path.Dir(path.Dir(inner[0].Place)))
		if entry := p.inTrash(small)[0]; entry.Holds != 1 || entry.Incomplete {
			t.Errorf("after something inside is gone: %+v", entry)
		}
		p.want(now.without(t, path.Dir(path.Dir(inner[0].Place))))
		p.putBack(p.inTrash(small)...)
		p.putBack(p.inTrash(small + "/sub/b.txt")...)
		p.tidyTrash(small + "/sub")
		p.finished(p.empty())
		p.awaitGone(".filebridge-trash")
		for _, folder := range []string{small, small + "/sub"} {
			before.anyTime(folder)
		}
		p.want(before.without(t, big, big+".old", small+"/a.txt"))
		p.wantTrash(nil)
	})
}

// Another program replaces a file inside of a deleted folder, and then once more. In one window, somebody finds that out each
// time. The other one still has the older question, and its folder goes only if the user has read of what is there.
func TestFolderWithSomethingNewInItStays(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	const name = "docs/a.txt"
	put(t, p.root, map[string]string{name: "old", "docs/b.txt": "b"})
	p.deletedNow(name)
	p.deletedNow("docs")
	docs, file := p.inTrash("docs")[0], p.inTrash(name)[0]
	request := wire.EraseTrash{IDs: idsOf([]wire.TrashEntry{docs}), Holds: map[string]int64{docs.ID: 1}, Marks: map[string]string{}}
	for _, content := range []string{"new, and nowhere else", "newer, and nowhere else"} {
		put(t, p.root, map[string]string{file.Place: content})
		if tr := p.finished(p.erase(file)); tr.Files.Failed != 1 {
			t.Fatalf("got %s", summary(tr))
		}
		file = p.inTrash(name)[0]
		if tr, err := p.askErase(request); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), file.Problem.Message) {
			t.Fatalf("got %s, %v", summary(tr), err)
		}
		if got, err := plain.ReadFile(p.disk(file.Place)); err != nil || string(got) != content {
			t.Errorf("the new file has %q, %v", got, err)
		}
		request.Marks[file.ID] = file.Mark
	}
	tr, err := p.askErase(request)
	if err != nil {
		t.Fatal(err)
	}
	p.gone(tr.ID, docs)
	p.wantTrash(nil)
}

// What the user has put into a folder of the trash by himself is in no list. It stays, and so does the
// folder.
func TestStrangersInTheTrashStay(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/b/c.txt": "c"})
		_, trash := p.deletedNow("docs/a.txt", "docs/b")
		put(t, p.root, map[string]string{
			trash + "/strange.txt": "strange", trash + "/b.txt": "nearly b", trash + "/strange/x.txt": "x", path.Dir(trash) + "/y.txt": "y",
			trash + "/fb-0123456789ab.partial": "it only looks like one of the engine",
		})
		now := inventory(t, p.root)
		entries := p.inTrash("docs/a.txt", "docs/b")
		p.gone(p.empty(), entries...)
		p.want(now.without(t, trash+"/a.txt", trash+"/b"))
		p.wantTrash(nil)
	})
}

// Not every connection can do it yet. There, everything stays, and can still be put back.
func TestCannotDeleteForGoodOverWebDAV(t *testing.T) {
	t.Parallel()
	e, root := start(t), t.TempDir()
	id := e.add("webdav", "", map[string]string{"url": startDavServer(t, root).URL, "user": "me", "pass": "dav-pass-1"})
	p := &place{engine: e, root: root, connection: id, remote: true, untidy: true}
	put(t, root, map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b", "docs/stays.txt": "stays"})
	before := inventory(t, root)
	p.deletedNow("docs/a.txt", "docs/sub")
	now := inventory(t, root)
	p.notGone(p.empty(), 2, wire.CodeCannotErase)
	p.want(now)
	entries := p.inTrash("docs/a.txt", "docs/sub")
	for _, entry := range entries {
		if entry.Problem == nil || entry.Problem.Code != wire.CodeCannotErase || entry.Incomplete {
			t.Errorf("the list says %+v, %+v", entry, entry.Problem)
		}
	}
	p.putBack(entries...)
	p.tidyTrash("docs")
	before.anyTime("docs")
	p.want(before)
}

// Somebody has moved the folders of the engine, or his home folder, into something that is in the trash,
// and has put links to their old places. They stay, and the engine still finds everything of its own.
func TestPlacesOfTheEngineAreNotDeletedForGood(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put(t, base, map[string]string{
		"real/engine/": "", "settings/engine": "-> ../real/engine", "people/me/letter.txt": "letter", "keys/": "",
		"docs/one/a.txt": "a", "docs/two/a.txt": "a", "docs/three/a.txt": "a", "docs/four/a.txt": "a",
	})
	e := prepare(t, "HOME="+filepath.Join(base, "people", "me"), "FILEBRIDGE_HOME="+filepath.Join(base, "settings", "engine"))
	at := func(root string) {
		t.Helper()
		if e.dirs, err = home.Resolve(root); err != nil {
			t.Fatal(err)
		}
	}
	at(filepath.Join(base, "real", "engine"))
	e.keyFile = filepath.Join(base, "keys", "key")
	e.init()
	e.launch()
	p := onThisComputer(e, base)
	_, trash := p.deletedNow("docs/one", "docs/two", "docs/three", "docs/four")
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Errorf("the engine ended with code %d", code)
	}
	engineAt := trash + "/one/engine"
	for _, m := range [][3]string{
		{"real/engine", engineAt, "settings/engine"}, {"people/me", trash + "/two/me", "people/me"}, {"keys", trash + "/three/keys", "keys"},
	} {
		if err := plain.Rename(p.disk(m[0]), p.disk(m[1])); err != nil {
			t.Fatal(err)
		}
		if err := plain.Remove(p.disk(m[2])); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := plain.Symlink(p.disk(m[1]), p.disk(m[2])); err != nil {
			t.Fatal(err)
		}
	}
	at(p.disk(engineAt))
	e.launch()
	now := inventory(t, base, engineAt)
	entries := p.inTrash("docs/one", "docs/two", "docs/three", "docs/four")
	for _, entry := range entries[:3] {
		tr, err := p.askErase(wire.EraseTrash{IDs: []string{entry.ID}})
		if err == nil {
			tr = p.finished(tr.ID)
		}
		if tr.Files.Done != 0 {
			t.Errorf("%s: %s", entry.Path, summary(tr))
		}
		wantInventory(t, base, now, engineAt)
	}
	// They do not keep the others from going.
	if tr := p.finished(p.empty()); tr.Files != (wire.FileCounts{Total: 4, Done: 1, Failed: 3}) {
		t.Errorf("all together: %s", summary(tr))
	}
	wantInventory(t, base, now.without(t, trash+"/four"), engineAt)
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Errorf("the engine ended with code %d", code)
	}
	e.launch()
	if len(p.trash()) != 3 {
		t.Errorf("after a restart, the trash has %+v", p.trash())
	}
}
