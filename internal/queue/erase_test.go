package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// entry returns what the list of the trash has about something that was at a path.
func (b *bench) entry(path string) wire.TrashEntry {
	b.t.Helper()
	for _, e := range b.trash("") {
		if e.Path == path {
			return e
		}
	}
	b.t.Fatalf("%q is not in the trash", path)
	return wire.TrashEntry{}
}

// erase deletes for good what was at some paths.
func (b *bench) erase(paths ...string) wire.Transfer {
	b.t.Helper()
	var ids []string
	for _, path := range paths {
		ids = append(ids, b.entry(path).ID)
	}
	tr, err := b.EraseTrash(b.t.Context(), wire.EraseTrash{IDs: ids})
	if err != nil {
		b.t.Fatal(err)
	}
	return tr
}

// all stands for everything in the trash that matches now.
func (b *bench) all(which wire.TrashFilter) wire.EraseTrash {
	b.t.Helper()
	page, err := b.Trash(b.t.Context(), which, "")
	if err != nil {
		b.t.Fatal(err)
	}
	return wire.EraseTrash{All: &wire.AllTrash{TrashFilter: which, Seen: page.Totals.Seen}}
}

func (b *bench) empty() wire.Transfer {
	b.t.Helper()
	tr, err := b.EraseTrash(b.t.Context(), b.all(wire.TrashFilter{}))
	if err != nil {
		b.t.Fatal(err)
	}
	return tr
}

// without is everything at a connection but the empty folders of the trash.
func (b *bench) without(connection string) map[string]string {
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	all := b.files.servers[connection].everything()
	maps.DeleteFunc(all, func(path, text string) bool { return text == "" && isInTrash(path) })
	return all
}

func TestErase(t *testing.T) {
	for _, connection := range []string{here, there} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[connection]
			for _, path := range []string{"d/a.txt", "d/sub/b", "d/sub/c/d", "k/l", "x"} {
				v.put(path, "content of "+path)
			}
			v.others["d/sub/link"], v.others["d/pipe"], v.others["link"] = "link", "special", "link"
			deleted := b.finish(b.remove(at(connection, "d/a.txt"), at(connection, "d/sub"), at(connection, "d/pipe"), at(connection, "link"), at(connection, "x")).ID)
			b.files.waiting("unlink")
			time.Sleep(time.Second)
			news := b.listen(0)

			tr := b.erase("d/sub", "d/a.txt")
			if tr.Operation != wire.OperationErase || tr.Target != nil || tr.OnConflict != "" || tr.InTrash != 0 || !tr.Scanned || tr.Files.Total != 2 ||
				!slices.Equal(tr.Sources, []wire.Location{at(connection, "d/sub"), at(connection, "d/a.txt")}) || len(tr.Folders) != 0 || tr.Folders == nil {
				t.Errorf("got %+v", tr)
			}
			time.Sleep(2500 * time.Millisecond)
			for _, it := range b.items(tr.ID, wire.ItemErasing) {
				if it.Target != nil || it.Trashed != nil || !isInTrash(it.Source.Path) || it.Kind == nil {
					t.Errorf("got %+v", it)
				}
			}
			if got := b.get(tr.ID); got.Erased != 2 || len(b.items(tr.ID, wire.ItemErasing)) != 2 || len(b.items(tr.ID, wire.ItemMoving)) != 0 {
				t.Errorf("after two files: %+v", got)
			}
			if e := b.entry("d/sub"); !e.Erasing || e.Restoring || !e.Incomplete {
				t.Errorf("got %+v", e)
			}
			if e := b.entry("d/a.txt"); !e.Erasing || e.Incomplete { // a file is there or not
				t.Errorf("got %+v", e)
			}
			tr = b.finish(tr.ID)
			if tr.Files != (wire.FileCounts{Total: 2, Done: 2}) || tr.Erased != 0 || len(tr.Warnings) != 0 || tr.Bytes != (wire.ByteCounts{}) {
				t.Errorf("got %+v", tr)
			}
			want := map[string]string{
				"d/": "", "k/": "", "k/l": "content of k/l",
				"d/.filebridge-trash/": "", "d/.filebridge-trash/op/": "", "d/.filebridge-trash/op/pipe": "<special>",
				".filebridge-trash/": "", ".filebridge-trash/op/": "", ".filebridge-trash/op/link": "<link>", ".filebridge-trash/op/x": "content of x",
			}
			b.wantAll(connection, want)
			if got := b.get(deleted.ID); got.InTrash != 3 || len(b.trash("")) != 3 {
				t.Errorf("in the trash are %d", got.InTrash)
			}
			time.Sleep(time.Second)
			news.mu.Lock()
			if !slices.ContainsFunc(news.changed, func(tr wire.Transfer) bool { return tr.ID == deleted.ID && tr.InTrash == 3 }) {
				t.Error("nobody was told that they are gone")
			}
			news.mu.Unlock()

			tr = b.finish(b.empty().ID)
			if tr.Files != (wire.FileCounts{Total: 3, Done: 3}) || len(b.trash("")) != 0 {
				t.Errorf("got %+v", tr)
			}
			b.wantAll(connection, map[string]string{"d/": "", "k/": "", "k/l": "content of k/l", "d/.filebridge-trash/": "", ".filebridge-trash/": ""})
			b.clean(t)
		})
	}
}

// One call deletes everything that is side by side, because some servers can do it only together. Whole says
// whether they may.
func TestEraseFolderByFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		var all []wire.Location
		for i := range 100 {
			for _, folder := range []string{"d", "e", "f/g"} {
				path := fmt.Sprintf("%s/%03d", folder, i)
				v.put(path, "x")
				all = append(all, at(there, path))
			}
		}
		b.finish(b.remove(all...).ID)
		b.finish(b.remove(at(there, "f/g")).ID)
		tr := b.finish(b.empty().ID)
		// What is in the trash of f/g goes with the folder.
		if tr.Files != (wire.FileCounts{Total: 201, Done: 201}) || b.files.count("erase") != 3 || b.files.count("tidy") != 3 {
			t.Errorf("got %+v after %d calls", tr.Files, b.files.count("erase"))
		}
		b.wantTree(there, map[string]string{"d/": "", "e/": "", "f/": "", "d/.filebridge-trash/": "", "e/.filebridge-trash/": "", "f/.filebridge-trash/": ""})
		b.clean(t)
	})
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.together = true
		for _, path := range []string{"a", "b", "d/a"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d/a")).ID)
		b.finish(b.remove(at(there, "a"), at(there, "b"), at(there, "d")).ID)
		tr := b.finish(b.erase("a", "d").ID)
		if tr.Files.Failed != 2 || b.items(tr.ID, "")[0].Error.Code != wire.CodeCannotErase || len(b.trash("")) != 4 {
			t.Errorf("without the third one: %+v, %+v", tr.Files, b.items(tr.ID, "")[0].Error)
		}
		if e := b.entry("d"); e.Incomplete || e.Problem == nil || e.Problem.Code != wire.CodeCannotErase {
			t.Errorf("nothing has happened, but the list says %+v", e)
		}
		if tr = b.finish(b.empty().ID); tr.Files.Done != 3 || len(b.trash("")) != 0 {
			t.Errorf("all together: %+v", tr.Files)
		}
		b.wantTree(there, map[string]string{".filebridge-trash/": ""})

		// The client has written the folder in two ways, and the server takes them for the same one.
		v.put("Docs/a", "a")
		v.put("Docs/b", "b")
		b.finish(b.remove(at(there, "Docs/a"), at(there, "Docs/b")).ID)
		b.mustWrite("UPDATE trash SET place = replace(place, 'Docs', 'docs') WHERE path = 'Docs/b'")
		if tr = b.finish(b.erase("Docs/a").ID); tr.Files.Failed != 1 || len(b.trash("")) != 2 {
			t.Errorf("the second one was not chosen: %+v", tr.Files)
		}
		b.clean(t)
	})
}

// A client has shown the user something else as this link, namely what it leads to.
func TestEraseLinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("films/a", "precious")
		v.put("d/x", "x")
		v.links = map[string]string{"shortcut": "films", "d/shortcut": "films"}
		b.finish(b.remove(at(there, "shortcut"), at(there, "d")).ID)
		if e := b.entry("shortcut"); *e.Kind != wire.Folder {
			t.Fatalf("got %+v", e)
		}
		if tr := b.finish(b.empty().ID); tr.Files.Done != 2 || len(v.links) != 0 {
			t.Errorf("got %+v, and the links %v", tr.Files, v.links)
		}
		b.wantTree(there, map[string]string{"films/": "", "films/a": "precious", ".filebridge-trash/": ""})
		b.clean(t)
	})
}

// Something was deleted in a folder by the way of a link, and later the link itself. The server shows a link as
// what it leads to, so the list has it as a folder that holds the other thing. That is in the trash of the
// real folder, and does not go with the link.
func TestEraseLinkListedAsAFolder(t *testing.T) {
	prepare := func(t *testing.T) (*bench, *server) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("disk/y", "precious")
		v.put("home/", "")
		v.links = map[string]string{"home/data": "disk"}
		b.finish(b.remove(at(there, "home/data/y")).ID)
		b.finish(b.remove(at(there, "home/data")).ID)
		if e := b.entry("home/data"); *e.Kind != wire.Folder || e.Holds != 1 {
			t.Fatalf("got %+v", e)
		}
		return b, v
	}
	synctest.Test(t, func(t *testing.T) {
		b, v := prepare(t)
		if tr := b.finish(b.empty().ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1}) || len(v.links) != 0 {
			t.Errorf("got %+v, and the links %v", tr.Files, v.links)
		}
		if e := one(t, b.trash("")); e.Path != "home/data/y" || e.Incomplete {
			t.Errorf("got %+v", e)
		}
		b.wantAll(there, map[string]string{"disk/": "", "disk/.filebridge-trash/": "", "disk/.filebridge-trash/op/": "", "disk/.filebridge-trash/op/y": "precious", "home/": "", "home/.filebridge-trash/": "", "home/.filebridge-trash/op/": ""})
		b.clean(t)
	})
	// The link is somewhere inside of a folder.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("disk/y", "precious")
		v.put("home/sub/x", "x")
		v.put("home/sub/z", "z")
		v.links = map[string]string{"home/sub/data": "disk"}
		b.finish(b.remove(at(there, "home/sub/data/y"), at(there, "home/sub/x")).ID)
		b.finish(b.remove(at(there, "home")).ID)
		if e := b.entry("home"); e.Holds != 2 {
			t.Errorf("got %+v", e)
		}
		if tr := b.finish(b.empty().ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1}) || len(v.links) != 0 {
			t.Errorf("got %+v, and the links %v", tr.Files, v.links)
		}
		if e := one(t, b.trash("")); e.Path != "home/sub/data/y" || e.Incomplete {
			t.Errorf("got %+v", e)
		}
		if got, want := b.without(there), map[string]string{"disk/": "", "disk/.filebridge-trash/op/y": "precious"}; !maps.Equal(got, want) {
			t.Errorf("got %v", got)
		}
		b.clean(t)
	})
	// Nothing has happened yet when it is cancelled. Then both can still be put back.
	synctest.Test(t, func(t *testing.T) {
		b, _ := prepare(t)
		b.files.failing("unlink", 1, errUnreachable)
		tr := b.erase("home/data")
		b.until(tr.ID, "waiting", isWaiting)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		for _, path := range []string{"home/data", "home/data/y"} {
			if e := b.entry(path); e.Incomplete || e.Holds != 0 {
				t.Errorf("got %+v", e)
			}
			b.finish(b.restoreOne(path).ID)
		}
		b.wantTree(there, map[string]string{"disk/": "", "disk/y": "precious", "disk/.filebridge-trash/": "", "home/": "", "home/.filebridge-trash/": ""})
		b.clean(t)
	})
	// The engine ends right after the link has gone, or cannot write down that it is one.
	for _, isFull := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, _ := prepare(t)
			ended := make(chan bool, 1)
			if isFull {
				b.files.before("lstat", func() error {
					b.mustWrite("CREATE TRIGGER IF NOT EXISTS full BEFORE UPDATE OF kind ON trash BEGIN SELECT raise(ABORT, 'the disk is full'); END")
					return nil
				})
			} else {
				b.files.before("after unlink", func() error { b.files.set(func() { b.files.dead = true }); ended <- true; return nil })
			}
			tr := b.erase("home/data")
			if isFull {
				time.Sleep(time.Minute)
				if n := b.files.count("unlink"); n != 0 {
					t.Errorf("%d links are gone, and nobody has written down that they are links", n)
				}
				b.files.set(func() { b.files.hook = nil })
				b.mustWrite("DROP TRIGGER full")
			} else {
				<-ended
				b.files.set(func() { b.files.hook = nil })
				b.crash()
			}
			if tr = b.finish(tr.ID); tr.Files.Done != 1 {
				t.Errorf("full %v: got %+v", isFull, tr.Files)
			}
			if e := one(t, b.trash("")); e.Path != "home/data/y" || e.Incomplete {
				t.Errorf("full %v: got %+v", isFull, e)
			}
			b.clean(t)
		})
	}
}

// The connection is lost after the server has said that there is a link inside of a folder. What is behind the link stays
// in the list, also if the link has gone by the time of the next try. And what only has a name like that of the link
// goes with the folder.
func TestEraseInterruptedAtALink(t *testing.T) {
	const link = "c_1:.filebridge-trash/op/home/sub/data"
	for _, cancels := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("disk/y", "precious")
			v.put("home/sub/data (2)/z", "z")
			v.put("home/sub/data (2)/other", "other")
			v.links = map[string]string{"home/sub/data": "disk"}
			b.finish(b.remove(at(there, "home/sub/data/y"), at(there, "home/sub/data (2)/z")).ID)
			b.finish(b.remove(at(there, "home")).ID)
			id := b.entry("home/sub/data/y").ID
			if e := b.entry("home"); e.Holds != 2 {
				t.Errorf("before anybody knows of the link: %+v", e)
			}
			b.files.hook = func(_ context.Context, call string) error {
				if call == "after unlink "+link {
					return errTimeout
				}
				return nil
			}
			erase := b.empty()
			time.Sleep(time.Second) // before the next try
			if e := b.entry("home/sub/data (2)/z"); !e.Incomplete {
				t.Errorf("a part of the folder is gone, and what goes with it counts as whole: %+v", e)
			}
			if e := b.entry("home"); e.Holds != 1 || len(v.links) != 0 {
				t.Errorf("got %+v, and the links %v", e, v.links)
			}
			if cancels {
				if _, err := b.Cancel(t.Context(), erase.ID); err != nil {
					t.Fatal(err)
				}
				time.Sleep(10 * time.Minute) // until the server has said that it is done
				erase = b.erase("home")
			}
			b.finish(erase.ID)
			if e := one(t, b.trash("")); e.ID != id || e.Incomplete {
				t.Errorf("cancelled %v: got %+v", cancels, e)
			}
			if got, want := b.without(there), map[string]string{"disk/": "", "disk/.filebridge-trash/op/y": "precious"}; !maps.Equal(got, want) {
				t.Errorf("cancelled %v: got %v", cancels, got)
			}
			b.clean(t)
		})
	}
}

// The folder with the link comes back, and is deleted once more. The list still knows that the link is on the way.
func TestLinkGoesWithItsFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("disk/y", "precious")
		v.put("home/sub/x", "x")
		v.links = map[string]string{"home/sub/data": "disk"}
		b.finish(b.remove(at(there, "home/sub/data/y"), at(there, "home/sub/x")).ID)
		b.finish(b.remove(at(there, "home")).ID)
		b.files.set(func() { v.disks = map[string]bool{b.placeOf("home") + "/sub": true} }) // so nothing is deleted
		b.finish(b.erase("home").ID)
		behind := func(what, want string) {
			t.Helper()
			var place, link string
			err := b.db.Read(t.Context(), func(tx *sql.Tx) error {
				return tx.QueryRow("SELECT place, behind FROM trash WHERE path = 'home/sub/data/y'").Scan(&place, &link)
			})
			if err != nil || plainPath(link) != want || !strings.HasPrefix(place, link+"/") {
				t.Errorf("%s: %s is behind %q, want %q, %v", what, plainPath(place), plainPath(link), want, err)
			}
		}
		behind("after an erase that was refused", ".filebridge-trash/op/home/sub/data")
		b.files.set(func() { v.disks = nil })
		b.finish(b.restoreOne("home").ID)
		behind("when it is back", "home/sub/data")
		var many []wire.Location
		for i := range 20 {
			many = append(many, at(there, fmt.Sprint("home/more ", i)))
			b.files.set(func() { v.put(many[i].Path, "more") })
		}
		b.finish(b.remove(append(many, at(there, "home/sub"))...).ID)
		behind("in the trash of its folder", "home/.filebridge-trash/op/sub/data")
		if e := b.entry("home/sub"); e.Holds != 1 {
			t.Errorf("only x goes with it: %+v", e)
		}
		if got := b.totals(wire.TrashFilter{}); got.Things != 23 || got.Holds != 0 {
			t.Errorf("got %+v", got)
		}
		// Without the link, nobody would find y any more. So that goes first, however long it takes. Meanwhile the
		// server is asked about the other folder once a second, and not once more for each thing in it.
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "erase ") && strings.HasSuffix(call, "/data/.filebridge-trash/op") {
				time.Sleep(time.Minute)
			}
			return nil
		}
		const asks = "folder c_1:home/.filebridge-trash/op"
		before := b.files.count(asks)
		if tr := b.finish(b.empty().ID); tr.Files != (wire.FileCounts{Total: 22, Done: 22}) || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and the list has %q", tr.Files, b.inTrash())
		}
		if n := b.files.count(asks) - before; n < 50 || n > 70 {
			t.Errorf("in a minute, the server was asked %d times", n)
		}
		if got, want := b.without(there), map[string]string{"disk/": "", "home/": ""}; !maps.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
		b.clean(t)
	})
}

// The same with a link that the list shows as one, as on this computer.
func TestEraseLinkToATrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[here]
		v.put("d/in", "in")
		b.finish(b.remove(at(here, "d/in")).ID)
		b.finish(b.remove(at(here, "d")).ID)
		b.files.set(func() {
			place := b.placeOf("d")
			for _, path := range v.inside(place) {
				b.files.unlink(v, path)
			}
			v.others[place] = "link"
		})
		b.mustWrite("UPDATE trash SET kind = 'link' WHERE path = 'd'")
		if e := b.entry("d"); e.Holds != 0 {
			t.Errorf("got %+v", e)
		}
		if tr := b.finish(b.erase("d").ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr.Files)
		}
		if e := one(t, b.trash("")); e.Path != "d/in" || e.Incomplete {
			t.Errorf("got %+v", e)
		}
		b.clean(t)
	})
}

// A folder with a mounted disk stays as it is, and so does one that is not what the list has.
func TestEraseLeavesAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[here]
		v.put("d/disk/a", "precious")
		v.put("d/b", "b")
		v.put("k/a", "a")
		b.finish(b.remove(at(here, "d"), at(here, "k")).ID)
		b.files.set(func() { v.disks = map[string]bool{b.placeOf("d") + "/disk": true} })
		before := v.everything()
		tr := b.finish(b.erase("d").ID)
		it := one(t, b.items(tr.ID, wire.ItemFailed))
		if it.Error.Code != wire.CodeInUse || it.Attempts != 1 || b.files.count("erase") != 1 {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		b.wantAll(here, before)
		e := b.entry("d")
		if e.Incomplete || e.Erasing || e.Problem == nil || e.Problem.Code != wire.CodeInUse || e.Problem.Message != it.Error.Message {
			t.Errorf("got %+v", e)
		}
		// So it can still be put back, and then it has no problem any more.
		b.files.failing("move", 1, &Refused{Err: errBadLuck, Lasting: true})
		tr = b.finish(b.restoreOne("d").ID)
		if e := b.entry("d"); tr.Files.Failed != 1 || e.Problem == nil || e.Problem.Code != wire.CodeRemoteError {
			t.Errorf("a restore that has failed: %+v, %+v", tr.Files, e.Problem)
		}
		b.files.waiting("move")
		tr = b.restoreOne("d")
		if e := b.entry("d"); e.Problem != nil || !e.Restoring || e.Erasing {
			t.Errorf("while it is on its way: %+v", e)
		}
		b.finish(tr.ID)
		b.clean(t)
	})
}

// placeOf is where something is that was at a path, for a caller that holds the lock of the files.
func (b *bench) placeOf(path string) (place string) {
	b.files.mu.Unlock()
	defer b.files.mu.Lock()
	return b.entry(path).Place
}

// The user has taken something off the list, and its file was not touched. It stays when the server can only
// delete the whole folder with everything beside it.
func TestEraseBesideAForgottenThing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.together = true
		v.put("a", "precious")
		v.put("b", "b")
		b.finish(b.remove(at(there, "a"), at(there, "b")).ID)
		b.finish(b.erase("a").ID)
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("a").ID}}); err != nil {
			t.Fatal(err)
		}
		tr := b.finish(b.empty().ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeCannotErase {
			t.Errorf("got %+v", it.Error)
		}
		b.wantAll(there, map[string]string{".filebridge-trash/": "", ".filebridge-trash/op/": "", ".filebridge-trash/op/a": "precious", ".filebridge-trash/op/b": "b"})
		b.clean(t)
	})
}

// If a part cannot be deleted, the rest goes. Nobody tries that again by itself, and nobody puts back
// the rest.
func TestErasePart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"d/a", "d/b", "d/sub/c", "d/in", "k"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d/in")).ID)
		deleted := b.finish(b.remove(at(there, "d"), at(there, "k")).ID)
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("d") + "/sub/c": true} })
		tr := b.finish(b.erase("d", "k").ID)
		if tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) || b.files.count("erase") != 1 {
			t.Errorf("got %+v after %d calls", tr.Files, b.files.count("erase"))
		}
		it := one(t, b.items(tr.ID, wire.ItemFailed))
		if it.Error.Code != wire.CodeRemoteDenied || !strings.Contains(it.Error.Message, "could not be deleted") {
			t.Errorf("got %+v", it.Error)
		}
		b.wantAll(there, map[string]string{".filebridge-trash/": "", ".filebridge-trash/op/": "", ".filebridge-trash/op/d/": "", ".filebridge-trash/op/d/sub/": "", ".filebridge-trash/op/d/sub/c": "d/sub/c"})
		// Nobody knows what has become of the one inside, so that is not complete either.
		for _, path := range []string{"d", "d/in"} {
			e := b.entry(path)
			if !e.Incomplete || e.Erasing || (e.Problem != nil) != (path == "d") {
				t.Errorf("got %+v", e)
			}
			_, err := b.RestoreTrash(t.Context(), []string{e.ID})
			wantCode(t, err, wire.CodeChanged)
		}
		if got := b.get(deleted.ID); got.InTrash != 0 {
			t.Errorf("%d can be put back", got.InTrash)
		}
		_, err := b.Restore(t.Context(), deleted.ID)
		wantCode(t, err, wire.CodeBadRequest)

		b.files.set(func() { v.stuck = nil })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 2 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and in the trash %+v", tr.Files, b.trash(""))
		}
		b.wantTree(there, map[string]string{".filebridge-trash/": ""})
		b.clean(t)
	})
}

// Folders that were deleted one after the other can be inside of each other, with everything in their trash.
func TestHolds(t *testing.T) {
	const depth, many = 12, 1000
	allocations := func(t *testing.T, isNested bool) float64 {
		b := newBench(t)
		err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
			add := func(place, kind string) error {
				return exec(tx, sqlf(`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at)
					VALUES (?, 0, 't_x', 0, ?, ?, ?, ?, ?, 1)`, place, there, place, place, key(place, true), kind))
			}
			folder := ""
			for i := range depth {
				place := fmt.Sprint("d", i)
				if isNested {
					place = join(folder, place)
				}
				if err := add(place, tree); err != nil {
					return err
				}
				folder = place + "/.filebridge-trash/2000-01-01_000000_x"
			}
			for i := range many {
				if err := add(fmt.Sprint(folder, "/", i), file); err != nil {
					return err
				}
			}
			for i := range trashPage - depth { // so that the first page has only these and the folders
				if err := add(fmt.Sprint("z", i), file); err != nil {
					return err
				}
			}
			return exec(tx, sqlf("UPDATE trash SET n = n + 1000000 WHERE kind = 'tree' OR place LIKE 'z%'"))
		})
		if err != nil {
			t.Fatal(err)
		}
		for i := range depth {
			want := int64(0)
			if isNested || i == depth-1 {
				want = many
			}
			if isNested {
				want += int64(depth - 1 - i)
			}
			place := "d0"
			for j := 1; j <= i && isNested; j++ {
				place = fmt.Sprintf("%s/.filebridge-trash/2000-01-01_000000_x/d%d", place, j)
			}
			if !isNested {
				place = fmt.Sprint("d", i)
			}
			if e := b.entry(place); e.Holds != want {
				t.Errorf("nested %v: %s holds %d, want %d", isNested, place, e.Holds, want)
			}
		}
		return testing.AllocsPerRun(3, func() { b.trash("") })
	}
	flat, nested := allocations(t, false), allocations(t, true)
	if nested > 2*flat { // it reads every entry as often as there are folders around it
		t.Errorf("a page needs %.0f allocations, and %.0f if the folders are inside of each other", flat, nested)
	}
}

// Two names can differ only in case. Then they are two things, and one of them goes without the other.
func TestEraseLookalikes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.exact = true
		for _, path := range []string{"Docs/a", "docs/a", "docs/z", "Docs/z", "docs (2)/a", "docs.old"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "Docs/a")).ID)
		b.finish(b.remove(at(there, "docs/a")).ID)
		b.finish(b.remove(at(there, "docs (2)/a")).ID)
		b.finish(b.remove(at(there, "docs"), at(there, "Docs"), at(there, "docs (2)"), at(there, "docs.old")).ID)
		for path, want := range map[string]int64{"docs": 1, "Docs": 1, "docs (2)": 1, "docs.old": 0, "docs/a": 0} {
			if e := b.entry(path); e.Holds != want {
				t.Errorf("%s holds %d, want %d", path, e.Holds, want)
			}
		}
		b.finish(b.erase("docs").ID)
		var left []string
		for _, e := range b.trash("") {
			left = append(left, e.Path)
			if e.Incomplete {
				t.Errorf("got %+v", e)
			}
		}
		slices.Sort(left)
		if want := []string{"Docs", "Docs/a", "docs (2)", "docs (2)/a", "docs.old"}; !slices.Equal(left, want) {
			t.Errorf("in the list are %q, want %q", left, want)
		}
		b.wantAll(there, map[string]string{
			".filebridge-trash/": "", ".filebridge-trash/op/": "", ".filebridge-trash/op/docs.old": "docs.old",
			".filebridge-trash/op/Docs/": "", ".filebridge-trash/op/Docs/z": "Docs/z", ".filebridge-trash/op/Docs/.filebridge-trash/": "",
			".filebridge-trash/op/Docs/.filebridge-trash/op/": "", ".filebridge-trash/op/Docs/.filebridge-trash/op/a": "Docs/a",
			".filebridge-trash/op/docs (2)/": "", ".filebridge-trash/op/docs (2)/.filebridge-trash/": "",
			".filebridge-trash/op/docs (2)/.filebridge-trash/op/": "", ".filebridge-trash/op/docs (2)/.filebridge-trash/op/a": "docs (2)/a",
		})
		b.clean(t)
	})
}

// The transfer is sent with every event, so it must not name thousands of things. But whoever removes a
// connection finds the transfers by them.
func TestEraseVeryMany(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2")
		b.files.servers["c_2"].put("a", "x")
		b.finish(b.remove(at("c_2", "a")).ID)
		const many = 5000
		b.fillTrash("c_1", many)
		b.files.set(func() { b.files.servers["c_1"].down = errUnreachable })
		tr := b.empty()
		data, err := json.Marshal(tr)
		if err != nil || len(data) > 20_000 || len(tr.Sources) != mostSources || tr.Files.Total != many+1 {
			t.Errorf("%d bytes, %d sources of %d, %v", len(data), len(tr.Sources), tr.Files.Total, err)
		}
		if !slices.Contains(tr.Sources, at("c_2", "a")) {
			t.Error("nobody can see that the transfer uses the second connection")
		}
		b.until(tr.ID, "done at the other connection", func(t wire.Transfer) bool { return t.Files.Done == 1 })
		b.files.set(func() { b.files.servers["c_1"].down = nil })
		if tr = b.finish(tr.ID); tr.Files.Done != many+1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// fillTrash makes entries for things that were deleted long ago, and are not there any more. Their folder
// is.
func (b *bench) fillTrash(connection string, many int) {
	b.t.Helper()
	const folder = "d/.filebridge-trash/2026-12-23_140322_k3v9qx2m7abc"
	b.files.set(func() { b.files.servers[connection].folders[folder] = true })
	err := b.db.Write(b.t.Context(), func(tx *sql.Tx) error {
		for i := range many {
			name := fmt.Sprintf("a file with a longer name %06d", i)
			err := exec(tx, sqlf(`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, size, created_at)
				VALUES (?, 0, 't_k3v9qx2m7abc', 0, ?, ?, ?, ?, 'file', 1000, 1)`, fmt.Sprint(connection, " ", i), connection, "d/"+name, folder+"/"+name, key(folder+"/"+name, true)))
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

// Without its folder, nobody can tell a trash that somebody has emptied from a disk that is not mounted.
func TestEraseWhatIsNotThere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"a", "b", "d/c"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "a"), at(there, "b"), at(there, "d/c")).ID)
		b.files.set(func() {
			for path := range v.files {
				if strings.HasSuffix(path, "/a") || strings.HasSuffix(path, "/c") {
					delete(v.files, path)
				}
			}
			delete(v.folders, above(at(there, b.placeOf("d/c"))).Path)
		})
		tr := b.finish(b.empty().ID)
		if tr.Files != (wire.FileCounts{Total: 3, Done: 2, Failed: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		it, e := one(t, b.items(tr.ID, wire.ItemFailed)), one(t, b.trash(""))
		if it.Error.Code != wire.CodePathNotFound || e.Path != "d/c" || e.Problem == nil || e.Problem.Code != wire.CodePathNotFound {
			t.Errorf("got %+v and %+v", it.Error, e)
		}
		b.clean(t)
	})
}

// The disk of the server goes away in the middle of a folder. From then on, everything seems to be gone.
func TestEraseOnADiskThatGoesAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.below = newFake(there).servers[there]
		for i := range 5 {
			v.put(fmt.Sprintf("d/%d", i), "x")
		}
		b.finish(b.remove(at(there, "d")).ID)
		n := 0
		b.files.before("after unlink", func() error {
			if n++; n == 2 {
				b.files.set(v.swapDisk)
			}
			return nil
		})
		tr := b.finish(b.empty().ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodePathNotFound {
			t.Errorf("got %+v", it.Error)
		}
		b.files.set(v.swapDisk)
		if e := one(t, b.trash("")); !e.Incomplete || len(v.files) != 3 {
			t.Errorf("got %+v and %d files", e, len(v.files))
		}
		if tr = b.finish(b.empty().ID); tr.Files.Done != 1 || len(v.files) != 0 {
			t.Errorf("with the disk: %+v", tr.Files)
		}
		b.clean(t)
	})
}

// A server has only hidden the things, and says that nobody can see whether they are gone. If the next erase did not tell it, that
// would find nothing and take them off the list. So the entries remember it, whatever happens to them in between.
func TestEraseWhatCanBeHidden(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"d/a", "d/in", "k"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d/in")).ID)
		b.finish(b.remove(at(there, "d"), at(there, "k")).ID)
		b.files.set(func() { v.hides = true })
		wantStays := func(what string, tr wire.Transfer, code wire.Code, paths ...string) {
			t.Helper()
			for _, it := range b.items(b.finish(tr.ID).ID, wire.ItemFailed) {
				if it.Error.Code != code {
					t.Errorf("%s: got %+v", what, it.Error)
				}
			}
			if len(b.trash("")) != 3 {
				t.Fatalf("%s: only %+v is in the trash", what, b.trash(""))
			}
			for _, path := range paths {
				if e := b.entry(path); e.Problem == nil || e.Problem.Code != wire.CodeCannotErase {
					t.Errorf("%s: %s has the problem %+v", what, path, e.Problem)
				}
			}
		}
		first := b.erase("d", "k")
		wantStays("the first one", first, wire.CodeCannotErase, "d", "k")
		wantStays("another one", b.erase("d", "k"), wire.CodeCannotErase, "d", "k")
		wantStays("the one inside", b.erase("d/in"), wire.CodeCannotErase, "d", "d/in", "k")
		wantStays("the way back", b.restoreOne("k"), wire.CodePathNotFound, "k")
		wantStays("after the way back", b.erase("k"), wire.CodeCannotErase, "k")

		b.files.failing("erase", 4, errBadLuck)
		wantStays("without luck", b.erase("d", "k"), wire.CodeRemoteError, "d", "k")
		wantStays("after bad luck", b.erase("d", "k"), wire.CodeCannotErase, "d", "k")

		if _, err := b.Retry(t.Context(), first.ID); err != nil {
			t.Fatal(err)
		}
		wantStays("another try of the first one", first, wire.CodeCannotErase, "d", "k")

		// The engine ends in the middle of one. The next engine only asks first.
		tr := b.erase("k")
		b.files.waiting("erase")
		b.crash()
		wantStays("after a crash", tr, wire.CodeCannotErase, "k")

		b.files.set(func() { v.hides = false })
		if tr := b.finish(b.empty().ID); tr.Files.Failed != 0 || len(b.trash("")) != 0 {
			t.Errorf("with the right: %+v, and in the trash %+v", tr.Files, b.trash(""))
		}
		b.clean(t)
	})
}

// After the server has hidden a thing, an erase is refused for another reason, such as an option of the connection. The list shows that
// one, and when it is over, an empty list still proves nothing.
func TestEraseWhatWasHiddenBeforeARefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/in", "in")
		v.put("k", "k")
		b.finish(b.remove(at(there, "d/in")).ID)
		b.finish(b.remove(at(there, "d"), at(there, "k")).ID)
		b.files.set(func() { v.hides = true })
		b.finish(b.erase("d", "k").ID)
		for _, cannotYet := range []bool{false, true} {
			b.files.set(func() { v.cannotErase, v.cannotYet = !cannotYet, cannotYet })
			b.finish(b.erase("d", "k").ID)
			want := map[bool]string{false: "not over this connection", true: "not with these rights"}[cannotYet]
			for _, path := range []string{"d", "k"} {
				if e := b.entry(path); e.Problem == nil || e.Problem.Code != wire.CodeCannotErase || e.Problem.Message != want {
					t.Errorf("%s has the problem %+v, want %q", path, e.Problem, want)
				}
			}
			b.files.set(func() { v.cannotErase, v.cannotYet = false, false })
			if tr := b.finish(b.erase("d", "k").ID); tr.Files.Failed != 2 || len(b.trash("")) != 3 {
				t.Fatalf("got %+v, and the list has %q, although the server has only hidden it", tr.Files, b.inTrash())
			}
		}
		b.files.set(func() { v.hides = false; v.put(b.placeOf("k"), "something else") })
		b.finish(b.erase("k").ID)
		if e := b.entry("k"); e.Problem == nil || e.Problem.Code != wire.CodeChanged {
			t.Errorf("k has the problem %+v, although something else is there", e.Problem)
		}
		b.files.set(func() { v.hides = true; delete(v.files, b.placeOf("k")) })
		if tr := b.finish(b.erase("k").ID); tr.Files.Failed != 1 || len(b.trash("")) != 3 {
			t.Errorf("after something else was there: got %+v, and the list has %q", tr.Files, b.inTrash())
		}
		b.clean(t)
	})
}

// A server that hides nothing refuses everything until somebody changes something. The list goes on to show the last reason, so that it
// can also lose what is missing.
func TestEraseWhatIsRefusedAndThenMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.put("k", "k")
		b.finish(b.remove(at(there, "d"), at(there, "k")).ID)
		b.files.set(func() { v.cannotYet = true })
		b.finish(b.erase("d", "k").ID)
		b.files.set(func() { v.cannotYet = false; delete(v.files, b.placeOf("k")) })
		b.finish(b.restoreOne("k").ID)
		if e := b.entry("k"); e.Problem == nil || e.Problem.Code != wire.CodePathNotFound {
			t.Errorf("k has the problem %+v", e.Problem)
		}
		if got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true}); err != nil || got.Removed != 1 {
			t.Errorf("%+v was taken off the list, %v", got, err)
		}
		b.files.failing("erase", 4, errBadLuck)
		b.finish(b.erase("d").ID)
		if e := b.entry("d"); e.Problem == nil || e.Problem.Code != wire.CodeRemoteError {
			t.Errorf("d has the problem %+v", e.Problem)
		}
		b.clean(t)
	})
}

// Somebody stops the transfer when the server has hidden the thing already, but before the end of the call.
func TestEraseWhatWasHiddenBeforeAPause(t *testing.T) {
	for _, cancels := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("k", "k")
			b.finish(b.remove(at(there, "k")).ID)
			b.files.set(func() { v.hides = true })
			b.files.waiting("show")
			tr := b.erase("k")
			time.Sleep(500 * time.Millisecond)
			stop := b.Pause
			if cancels {
				stop = b.Cancel
			}
			if _, err := stop(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Minute)
			if !cancels {
				if _, err := b.Resume(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if tr = b.finish(tr.ID); tr.Files.Failed != 1 {
					t.Errorf("after the pause: %+v", tr.Files)
				}
			}
			for range 2 {
				if e := one(t, b.trash("")); e.Problem == nil || e.Problem.Code != wire.CodeCannotErase {
					t.Errorf("cancelled %t: the entry is %+v", cancels, e)
				}
				b.finish(b.erase("k").ID)
			}
			b.clean(t)
		})
	}
}

// The server has hidden a folder with everything in it, and then the user takes the folder off the list. What was in it has an entry
// of its own, which stays, and still knows about it.
func TestEraseWhatWasHiddenWithItsFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.put("d/in", "in")
		b.finish(b.remove(at(there, "d/in")).ID)
		b.finish(b.remove(at(there, "d")).ID)
		b.files.set(func() { v.hides = true })
		b.finish(b.erase("d").ID)
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("d").ID}}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if e := one(t, b.trash("")); e.Path != "d/in" || e.Problem == nil || e.Problem.Code != wire.CodeCannotErase {
				t.Errorf("the entry is %+v", e)
			}
			b.finish(b.erase("d/in").ID)
		}
		b.clean(t)
	})
}

// The original of a move to another connection is looked at before it goes for good. A file that the server has only hidden is not
// there to see, but a mere question would never say what has become of it.
func TestEraseAnOriginalThatIsHidden(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("x", "docs").ID)
		b.files.set(func() { v.hides = true })
		for i := range 3 {
			start := time.Now()
			tr := b.finish(b.erase("x", "docs").ID)
			for _, it := range b.items(tr.ID, "") {
				if it.Error == nil || it.Error.Code != wire.CodeCannotErase || time.Since(start) > 10*time.Second {
					t.Errorf("erase %d, after %v: got %+v", i+1, time.Since(start), it)
				}
			}
		}
		// With the rights, a request to delete it goes out, and not only a question.
		b.files.set(func() { v.hides = false })
		before := b.files.count("erase")
		if tr := b.finish(b.erase("x").ID); tr.Files.Failed != 0 || b.files.count("erase") == before {
			t.Errorf("with the right: %+v after %d requests", tr.Files, b.files.count("erase")-before)
		}
		b.finish(b.erase("docs").ID)
		b.clean(t)
	})
}

// A program goes on writing into a deleted file. That is seen once, and the list shows it. Whoever chooses
// it again deletes it.
func TestEraseChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"server.log", "touched", "old"} {
			v.put(path, "1234")
		}
		b.finish(b.remove(at(there, "server.log"), at(there, "touched"), at(there, "old")).ID)
		b.files.set(func() {
			v.files[b.placeOf("server.log")].text = "12345678"
			v.files[b.placeOf("touched")].mtime = time.Unix(4000, 0)
		})
		tr := b.finish(b.empty().ID)
		for _, it := range b.items(tr.ID, wire.ItemFailed) {
			if it.Error.Code != wire.CodeChanged {
				t.Errorf("got %+v", it.Error)
			}
		}
		if tr.Files.Done != 1 || tr.Files.Failed != 2 {
			t.Errorf("got %+v", tr.Files)
		}
		b.finish(b.erase("touched").ID)
		e := b.entry("server.log")
		if *e.Size != 8 || e.Incomplete || e.Problem == nil || e.Problem.Code != wire.CodeChanged {
			t.Errorf("got %+v", e)
		}
		// Another time is enough. The size is the same then.
		b.files.set(func() { v.files[e.Place].mtime = time.Unix(5000, 0) })
		if tr = b.finish(b.empty().ID); tr.Files.Failed != 1 {
			t.Errorf("with another time: %+v", tr.Files)
		}
		// By now, it is a folder.
		b.files.set(func() { delete(v.files, e.Place); v.folders[e.Place] = true })
		if tr = b.finish(b.empty().ID); tr.Files.Failed != 1 || *b.entry("server.log").Kind != wire.Folder || b.entry("server.log").Size != nil {
			t.Errorf("as a folder: %+v, %+v", tr.Files, b.entry("server.log"))
		}
		if tr = b.finish(b.empty().ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("chosen again: %+v", tr.Files)
		}
		b.clean(t)
	})
}

// The folder of an operation has the id of its transfer. Another one does not count, whatever is in it.
func TestEraseInAnotherFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "a")
		tr := b.finish(b.remove(at(there, "a")).ID)
		b.mustWrite("UPDATE trash SET transfer_id = 't_another'")
		erased := b.finish(b.empty().ID)
		if it := one(t, b.items(erased.ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged || b.files.count("erase") != 0 || b.entry("a").Problem == nil {
			t.Errorf("got %+v", it.Error)
		}
		b.mustWrite("UPDATE trash SET transfer_id = '" + tr.ID + "'")
		if erased = b.finish(b.empty().ID); erased.Files.Done != 1 {
			t.Errorf("got %+v", erased.Files)
		}
		b.clean(t)
	})
	for path, want := range map[string]bool{
		"d/.filebridge-trash/2026-12-23_140322_k3v9qx2m7abc/a": true, "d/.filebridge-trash-2026-12-23_140322_k3v9qx2m7abc/a": true, "filebridge-trash/2026-12-23_140322_k3v9qx2m7abc/a": true,
		"d/.filebridge-trash/2026-12-23_140322_xk3v9qx2m7abc/a": false, "d/2026-12-23_140322_k3v9qx2m7abc/a": false, "d/.filebridge-trash/k3v9qx2m7abc/a": false,
	} {
		e := trashRow{place: path, transferID: "t_k3v9qx2m7abc"}
		if e.isInItsOperation() != want {
			t.Errorf("%s: %v", path, !want)
		}
		if got := operationIn(above(e.at()).Path); want && got != "2026-12-23_140322_k3v9qx2m7abc" {
			t.Errorf("the operation of %s is %q", path, got)
		}
	}
}

// mustWrite changes the database behind the back of the queue.
func (b *bench) mustWrite(statement string) {
	b.t.Helper()
	if err := b.db.Write(context.Background(), execute(statement)); err != nil {
		b.t.Fatal(err)
	}
}

// An erase and a restore of the same thing fail one after the other. Whichever is tried again has it then.
func TestEraseAndRestoreInTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "a")
		b.finish(b.remove(at(there, "a")).ID)
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("a"): true} })
		erased := b.finish(b.erase("a").ID)
		b.files.set(func() { b.files.refuse = func(Move) error { return &Refused{Err: errBadLuck, Lasting: true} } })
		back := b.finish(b.restoreOne("a").ID)
		b.files.waiting("folder")
		b.files.waiting("look")
		for _, test := range []struct {
			id        string
			isErasing bool
		}{{erased.ID, true}, {back.ID, false}, {erased.ID, true}} {
			if e := b.entry("a"); e.Erasing || e.Restoring || e.Problem == nil {
				t.Errorf("before the next try: %+v", e)
			}
			if _, err := b.Retry(t.Context(), test.id); err != nil {
				t.Fatal(err)
			}
			if e := b.entry("a"); e.Erasing != test.isErasing || e.Restoring == test.isErasing || e.Problem != nil {
				t.Errorf("while it is tried again: %+v", e)
			}
			b.finish(test.id)
		}
		b.files.set(func() { v.stuck = nil })
		if _, err := b.Retry(t.Context(), back.ID); err != nil {
			t.Fatal(err)
		}
		b.finish(back.ID)
		if _, err := b.Retry(t.Context(), erased.ID); err != nil {
			t.Fatal(err)
		}
		if tr := b.finish(erased.ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// A restore has failed, and then an erase has deleted a part. The restore cannot be tried again.
func TestRetriedRestoreOfAPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.put("d/b", "b")
		b.finish(b.remove(at(there, "d")).ID)
		b.files.failing("move", 1, &Refused{Err: errBadLuck, Lasting: true})
		back := b.finish(b.restoreOne("d").ID)
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("d") + "/b": true} })
		b.finish(b.empty().ID)
		moves := b.files.count("move")
		if _, err := b.Retry(t.Context(), back.ID); err != nil {
			t.Fatal(err)
		}
		back = b.finish(back.ID)
		if it := one(t, b.items(back.ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged || b.files.count("move") != moves {
			t.Errorf("got %+v", it.Error)
		}
		if e := one(t, b.trash("")); !e.Incomplete || e.Problem == nil || e.Problem.Code != wire.CodeChanged {
			t.Errorf("got %+v", e)
		}
	})
}
