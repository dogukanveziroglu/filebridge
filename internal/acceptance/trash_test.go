//go:build unix

package acceptance

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What was deleted can be put back as long as it is there, whatever has happened to the list of
// transfers, to the engine and to the folders above it.
func TestPutBackLater(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		steps := []struct {
			name string
			test func(t *testing.T, p *place)
		}{
			{"after the transfer was removed from the list", putBackWithoutTheTransfer},
			{"after the folders above were renamed and moved", putBackIntoRenamedFolders},
			{"before the folder above, which was deleted too", putBackBeforeTheFolder},
			{"after the folder above, which was deleted too", putBackAfterTheFolder},
			{"when the name is taken", putBackToATakenName},
			{"what was taken out of the trash by hand", takeOutOfTheTrash},
			{"through a link that was renamed and deleted too", putBackThroughALink},
		}
		defer func() { p.t = t }()
		for i, step := range steps {
			t.Run(step.name, func(t *testing.T) {
				p.t = t
				// Each has a part of the place, so that a mistake in one does not disturb the next.
				folder := fmt.Sprintf("part %d", i)
				put(t, p.root, map[string]string{folder + "/": ""})
				step.test(t, p.inside(folder))
			})
		}
	})
}

// inside makes a connection whose root is a folder of the place.
func (p *place) inside(folder string) *place {
	p.t.Helper()
	if kind := os.Getenv(lensVariable); !p.remote && (kind == "crypt" || kind == "readable") {
		// One more encrypted folder in this one would be refused: the engine knows on this computer that it is in it.
		c, err := p.create(wire.NewConnection{Label: "inside", Type: "alias", BuildsOn: []wire.Reference{{Connection: p.connection, Path: folder}}})
		if err != nil {
			p.t.Fatal(err)
		}
		return &place{engine: p.engine, root: p.disk(folder), connection: c.ID}
	}
	if !p.remote {
		return onThisComputer(p.engine, p.disk(folder))
	}
	c, err := p.create(wire.NewConnection{Type: "sftp", Root: strings.TrimPrefix(plain.at(p.disk(folder)), p.server.root+"/"), Options: p.server.options()})
	if err != nil {
		p.t.Fatal(err)
	}
	// The key of the server is known already.
	return &place{engine: p.engine, root: p.disk(folder), connection: throughLens(p.engine, p.disk(folder), c.ID), remote: true, server: p.server}
}

// deletedNow deletes things that are in one folder, and returns the transfer and the folder in the
// trash.
func (p *place) deletedNow(paths ...string) (id, trash string) {
	p.t.Helper()
	id = p.remove(p.sources(paths...)...)
	p.whole(id, len(paths))
	return id, p.trashOf(folderOf(paths[0]), id)
}

func (p *place) putBack(entries ...wire.TrashEntry) {
	p.t.Helper()
	var ids []string
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	t, err := p.restoreEntries(ids...)
	if err != nil {
		p.t.Fatal(err)
	}
	p.wholeWithWarnings(t.ID, len(ids))
}

func putBackWithoutTheTransfer(t *testing.T, p *place) {
	put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b", "docs/c.txt": "c", "docs/stays.txt": "stays"})
	before := inventory(t, p.root)
	one, first := p.deletedNow("docs/a.txt", "docs/sub")
	two, second := p.deletedNow("docs/c.txt")
	want := map[string]string{"docs/a.txt": first + "/a.txt", "docs/sub": first + "/sub", "docs/c.txt": second + "/c.txt"}
	p.wantTrash(want)
	if err := p.do(http.MethodDelete, "/v1/transfers/"+one, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := p.do(http.MethodPost, "/v1/transfers/clear", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{one, two} {
		wantCode(t, p.do(http.MethodPost, "/v1/transfers/"+id+"/restore", nil, nil), wire.CodeNotFound)
	}
	p.wantTrash(want)
	if code := p.stop(syscall.SIGTERM); code != 0 {
		t.Errorf("the engine ended with code %d", code)
	}
	p.launch()
	entries := p.wantTrash(want)
	if file, sub := entries["docs/a.txt"], entries["docs/sub"]; file.Kind == nil || *file.Kind != wire.File || file.Size == nil || *file.Size != 1 ||
		sub.Kind == nil || *sub.Kind != wire.Folder || sub.Size != nil {
		t.Errorf("the list does not say what the things are: %+v, %+v", file, sub)
	}
	p.putBack(entries["docs/c.txt"], entries["docs/sub"])
	delete(want, "docs/c.txt")
	delete(want, "docs/sub")
	p.putBack(p.wantTrash(want)["docs/a.txt"])
	p.wantTrash(nil)
	p.tidyTrash("docs")
	before.anyTime("docs")
	p.want(before)
	// Nothing comes back twice.
	_, err := p.restoreEntries(entries["docs/a.txt"].ID)
	if err == nil {
		t.Error("something was put back that is not in the trash")
	}
	p.want(before)
}

func putBackIntoRenamedFolders(t *testing.T, p *place) {
	put(t, p.root, map[string]string{"top/docs/a.txt": "a", "top/docs/b.txt": "b", "top/c.txt": "c", "topping/d.txt": "d", "elsewhere/": ""})
	before := inventory(t, p.root)
	_, a := p.deletedNow("top/docs/a.txt")
	c, inTop := p.deletedNow("top/c.txt")
	_, inTopping := p.deletedNow("topping/d.txt")
	want := map[string]string{"top/docs/a.txt": a + "/a.txt", "top/c.txt": inTop + "/c.txt", "topping/d.txt": inTopping + "/d.txt"}
	p.wantTrash(want)
	moved := func(from, to string) {
		t.Helper()
		// This is what has to happen to both paths of everything that is inside.
		now := map[string]string{}
		for old, place := range want {
			if rest, ok := strings.CutPrefix(old, from+"/"); ok {
				old = to + "/" + rest
			}
			if rest, ok := strings.CutPrefix(place, from+"/"); ok {
				place = to + "/" + rest
			}
			now[old] = place
		}
		want = now
		p.wantTrash(want)
	}
	p.whole(p.rename(p.sources("top")[0], "new top"), 1)
	moved("top", "new top")
	p.whole(p.move("elsewhere", p.sources("new top/docs")...), 1)
	moved("new top/docs", "elsewhere/docs")
	for _, item := range p.items(c, "") {
		if item.Trashed == nil || *item.Trashed != p.at(want["new top/c.txt"]) {
			t.Errorf("the transfer says that c.txt is at %+v", item.Trashed)
		}
	}
	entries := p.wantTrash(want)
	p.putBack(entries["elsewhere/docs/a.txt"], entries["topping/d.txt"])
	p.wholeWithWarnings(p.restore(c), 1)
	p.wantTrash(nil)
	for _, folder := range []string{"new top", "elsewhere/docs", "topping"} {
		p.tidyTrash(folder)
	}
	after := before.after(t, nil, rename{"top", "new top"}, rename{"new top/docs", "elsewhere/docs"})
	for _, folder := range []string{"new top", "elsewhere/docs", "topping"} {
		after.anyTime(folder)
	}
	p.want(after)
}

// makeNested deletes a file, then the folder that it was in, and then gives the folder above it
// another name. It returns the old paths of both and where they are.
func (p *place) makeNested() (file, folder string, places map[string]string) {
	p.t.Helper()
	put(p.t, p.root, map[string]string{"up/docs/a.txt": "a", "up/docs/b.txt": "b", "up/c.txt": "c"})
	_, inDocs := p.deletedNow("up/docs/a.txt")
	_, inUp := p.deletedNow("up/docs")
	p.wantTrash(map[string]string{
		"up/docs/a.txt": inUp + strings.TrimPrefix(inDocs, "up") + "/a.txt",
		"up/docs":       inUp + "/docs",
	})
	p.whole(p.rename(p.sources("up")[0], "new"), 1)
	inUp = "new" + strings.TrimPrefix(inUp, "up")
	places = map[string]string{
		"new/docs/a.txt": inUp + strings.TrimPrefix(inDocs, "up") + "/a.txt",
		"new/docs":       inUp + "/docs",
	}
	p.wantTrash(places)
	return "new/docs/a.txt", "new/docs", places
}

func putBackBeforeTheFolder(t *testing.T, p *place) {
	file, folder, places := p.makeNested()
	before := inventory(t, p.root)
	p.putBack(p.wantTrash(places)[file])
	// The folder was made again for it, so its name is taken now.
	p.putBack(p.wantTrash(map[string]string{folder: places[folder]})[folder])
	p.wantTrash(nil)
	p.tidyTrash("new")
	p.tidyTrash("new/docs (2)")
	after := before.after(t, nil, rename{places[folder], "new/docs (2)"}).after(t, []string{"new/docs"},
		rename{"new/docs (2)" + strings.TrimPrefix(places[file], places[folder]), file})
	after.anyTime("new/docs (2)")
	p.want(after.withoutTrash())
}

func putBackAfterTheFolder(t *testing.T, p *place) {
	file, folder, places := p.makeNested()
	before := inventory(t, p.root)
	p.putBack(p.wantTrash(places)[folder])
	place := folder + strings.TrimPrefix(places[file], places[folder])
	p.putBack(p.wantTrash(map[string]string{file: place})[file])
	p.wantTrash(nil)
	p.tidyTrash("new")
	p.tidyTrash("new/docs")
	p.want(before.after(t, nil, rename{places[folder], folder}, rename{place, file}).withoutTrash())
}

// withoutTrash leaves the folders of the trash out. There must be nothing in them.
func (all tree) withoutTrash() tree {
	rest := tree{}
	for name, text := range all {
		if !strings.Contains("/"+name+"/", "/.filebridge-trash/") || !isFolder(text) {
			rest[name] = text
		}
	}
	return rest
}

// The trash of a folder has the path of the link through which somebody has deleted something, and that
// path changes with the link.
func putBackThroughALink(t *testing.T, p *place) {
	put(t, p.root, map[string]string{"releases/5/f.txt": "f", "releases/5/stays.txt": "stays", "current": "-> releases/5"})
	file := p.remove(p.sources("current/f.txt")...)
	p.whole(file, 1)
	in := strings.TrimPrefix(p.trashOf("releases/5", file), "releases/5")
	p.wantTrash(map[string]string{"current/f.txt": "current" + in + "/f.txt"})
	p.whole(p.rename(p.sources("current")[0], "previous"), 1)
	p.wantTrash(map[string]string{"previous/f.txt": "previous" + in + "/f.txt"})

	link := p.remove(p.sources("previous")...)
	p.wholeWithWarnings(link, 1) // from there it leads nowhere, and a server does not show it
	p.wholeWithWarnings(p.restore(link), 1)
	if target, err := plain.Readlink(p.disk("previous")); err != nil || target != "releases/5" {
		t.Errorf("the link leads to %q, %v", target, err)
	}
	entries := p.wantTrash(map[string]string{"previous/f.txt": "previous" + in + "/f.txt"})
	p.putBack(entries["previous/f.txt"])
	if text := readFile(t, p.disk("releases/5/f.txt")) + readFile(t, p.disk("releases/5/stays.txt")); text != "fstays" {
		t.Errorf("the files have %q", text)
	}
	p.wantTrash(nil)
}

func putBackToATakenName(t *testing.T, p *place) {
	put(t, p.root, map[string]string{"a.txt": "old", "docs/b.txt": "old"})
	id, trash := p.deletedNow("a.txt", "docs")
	put(t, p.root, map[string]string{"a.txt": "new", "docs/b.txt": "new"})
	now := inventory(t, p.root)
	back := p.restore(id)
	p.wholeWithWarnings(back, 2)
	if warnings := strings.Join(p.transfer(http.MethodGet, back, "").Warnings, "\n"); !strings.Contains(warnings, "a (2).txt") || !strings.Contains(warnings, "docs (2)") {
		t.Errorf("nobody says that things have other names: %q", warnings)
	}
	p.tidyTrash("")
	p.want(now.after(t, nil, rename{trash + "/a.txt", "a (2).txt"}, rename{trash + "/docs", "docs (2)"}).withoutTrash())
	p.wantTrash(nil)
}

func takeOutOfTheTrash(t *testing.T, p *place) {
	put(t, p.root, map[string]string{"a.txt": "a", "b.txt": "b", "docs/": ""})
	id, trash := p.deletedNow("a.txt", "b.txt")
	now := inventory(t, p.root)
	p.whole(p.move("docs", p.sources(trash+"/a.txt")...), 1)
	now = p.want(now.after(t, nil, rename{trash + "/a.txt", "docs/a.txt"}))
	p.wantTrash(map[string]string{"b.txt": trash + "/b.txt"})
	// What is in the trash already cannot be deleted once more, neither can the trash.
	for _, bad := range []string{trash + "/b.txt", trash, path.Dir(trash)} {
		_, err := p.ask(wire.NewTransfer{Operation: wire.OperationDelete, Sources: p.sources(bad)})
		if e := wantCode(t, err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != "sources" {
			t.Errorf("deleting %q: %+v", bad, e.Details)
		}
	}
	p.want(now)
	p.wholeWithWarnings(p.restore(id), 1)
	p.tidyTrash("")
	p.want(now.after(t, nil, rename{trash + "/b.txt", "b.txt"}).withoutTrash())
}

// A restore that was cancelled has brought some things back and others not, and none of them is
// forgotten.
func TestPutBackAfterACancelledRestore(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		const files = 300
		var paths []string
		for i := range files {
			paths = append(paths, fmt.Sprintf("docs/%03d.txt", i))
			put(t, p.root, map[string]string{paths[i]: fmt.Sprint("file ", i)})
		}
		before := inventory(t, p.root)
		before.anyTime("docs")
		if p.server != nil {
			p.server.watch(func(request, func()) bool { time.Sleep(2 * time.Millisecond); return true })
		}
		// If the restore was faster than the cancellation, it proves nothing, and there is another one.
		for try := 0; ; try++ {
			deleted, trash := p.deletedNow(paths...)
			back := p.restore(deleted)
			p.await(back, "in the middle", func(tr wire.Transfer) bool { return tr.Files.Done >= 5 || tr.State == wire.TransferFinished })
			tr := p.transfer(http.MethodPost, back, "/cancel")
			// A rename that has begun is finished.
			for deadline := time.Now().Add(time.Minute); len(p.items(back, wire.ItemMoving)) > 0; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("something is still on its way: %+v", p.items(back, wire.ItemMoving))
				}
			}
			cancelled := p.items(back, wire.ItemCancelled)
			if len(cancelled) == 0 && try < 50 {
				p.tidyTrash("docs")
				p.want(before)
				continue
			}
			if tr.State != wire.TransferCancelled {
				t.Fatalf("not cancelled: %s", summary(tr))
			}
			now, left := before.after(t, []string{path.Dir(trash), trash}), map[string]string{}
			for _, item := range cancelled {
				name := path.Base(item.Target.Path)
				now = now.after(t, nil, rename{"docs/" + name, trash + "/" + name})
				left["docs/"+name] = trash + "/" + name
			}
			t.Logf("%d of %d files were not back when the restore was cancelled", len(left), files)
			p.want(now)
			p.wantTrash(left)
			if n := p.transfer(http.MethodGet, deleted, "").InTrash; n != int64(len(left)) {
				t.Errorf("the transfer says that %d things are in the trash, want %d", n, len(left))
			}
			p.whole(p.restore(deleted), len(left))
			p.tidyTrash("docs")
			p.want(before)
			p.wantTrash(nil)
			break
		}
		if p.server == nil {
			return
		}

		// The same if the server was away the whole time, so nothing has happened yet.
		deleted, trash := p.deletedNow("docs/000.txt")
		now := inventory(t, p.root)
		p.server.setAway(true)
		back := p.restore(deleted)
		p.await(back, "waiting", isWaiting)
		if entry := p.trash()[0]; !entry.Restoring {
			t.Errorf("nobody says that it is on its way back: %+v", entry)
		}
		p.transfer(http.MethodPost, back, "/cancel")
		p.server.setAway(false)
		entries := p.wantTrash(map[string]string{"docs/000.txt": trash + "/000.txt"})
		p.want(now)
		p.putBack(entries["docs/000.txt"])
		p.tidyTrash("docs")
		p.want(maps.Clone(before))
	})
}

// The list has many pages, and nothing is left out or twice.
func TestTrashWithManyThings(t *testing.T) {
	t.Parallel()
	p := onThisComputer(start(t), t.TempDir())
	const files = 450
	var paths []string
	things := map[string]string{"last.txt": "last"}
	for i := range files {
		paths = append(paths, fmt.Sprintf("docs/%03d.txt", i))
		things[paths[i]] = ""
	}
	put(t, p.root, things)
	first, trash := p.deletedNow(paths...)
	last, inRoot := p.deletedNow("last.txt")
	want := map[string]string{"last.txt": inRoot + "/last.txt"}
	for _, at := range paths {
		want[at] = trash + "/" + path.Base(at)
	}
	p.wantTrash(want)
	all := p.trash()
	if all[0].Path != "last.txt" || all[0].Transfer != last || all[1].Transfer != first {
		t.Errorf("the newest is not the first: %+v", all[0])
	}
	var of wire.Trash
	if err := p.do(http.MethodGet, "/v1/trash?connection="+wire.LocalID, nil, &of); err != nil || len(of.Entries) != 0 || of.Next != nil {
		t.Errorf("the trash of another connection: %+v, %v", of, err)
	}
	if err := p.do(http.MethodGet, "/v1/trash", nil, &of); err != nil || len(of.Entries) == 0 || of.Next == nil {
		t.Errorf("the trash of all connections: %d entries, %v", len(of.Entries), err)
	}
	if out, errOut, code := p.run("", "trash", p.connection); code != 0 || strings.Count(out, ".txt") < files+1 {
		t.Errorf("filebridge trash: code %d, %d lines, %s", code, strings.Count(out, "\n"), errOut)
	}
	if err := plain.Remove(p.disk(inRoot + "/last.txt")); err != nil {
		t.Fatal(err)
	}
	// Somebody has emptied the trash without the engine. The thing is gone, and nothing takes its name.
	before := inventory(t, p.root)
	if reason := p.leftAlone(p.restore(last)); reason.Code != wire.CodePathNotFound {
		t.Errorf("a thing that is not in the trash any more: %+v", reason)
	}
	p.want(before)
}
