package queue

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestIsOperation(t *testing.T) {
	for path, want := range map[string]bool{
		"d/.filebridge-trash/2026-12-23_140322_k3v9qx2m7abc": true,
		".filebridge-trash-2026-12-23_140322_k3v9qx2m7abc":   true,
		"d/filebridge-trash":                                                    false,
		"d/.filebridge-trash/mine":                                              false,
		".filebridge-trash-old":                                                 false,
		"d/.filebridge-trash/2026-12-23_140322_k3v9qx2m7abc/d":                  false,
		"2026-12-23_140322_k3v9qx2m7abc":                                        false,
		"x/2026-12-23_140322_k3v9qx2m7abc/2026-12-23_140322_k3v9qx2m7abc":       false,
		"filebridge-trash/2026-12-23_140322_k3v9qx2m7abc/filebridge-trash/2026": false,
	} {
		if isOperation(path) != want {
			t.Errorf("isOperation(%q) is %v", path, !want)
		}
	}
}

func TestDeleteAndPutBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		before := b.kinds().everything()
		time.Sleep(time.Second) // the clock of the test begins at midnight
		tr := b.finish(b.remove(at(there, "d/a.txt"), at(there, "d/sub"), at(there, "link"), at(there, "pipe")).ID)
		if tr.Operation != wire.OperationDelete || tr.Files != (wire.FileCounts{Total: 4, Done: 4}) || tr.Bytes != (wire.ByteCounts{}) || tr.Speed != 0 || tr.ETA != nil ||
			tr.Target != nil || tr.OnConflict != "" || tr.InTrash != 4 || len(tr.Warnings) != 0 || !slices.Equal(tr.Folders, []wire.Location{at(there, "d"), at(there, "")}) {
			t.Errorf("got %+v", tr)
		}
		b.wantAll(there, map[string]string{
			"d/": "", "d/link": "<link>", "t/": "",
			"d/.filebridge-trash/": "", "d/.filebridge-trash/op/": "", "d/.filebridge-trash/op/a.txt": "content of a",
			"d/.filebridge-trash/op/sub/": "", "d/.filebridge-trash/op/sub/b": "b", "d/.filebridge-trash/op/sub/empty/": "",
			".filebridge-trash/": "", ".filebridge-trash/op/": "", ".filebridge-trash/op/link": "<link>", ".filebridge-trash/op/pipe": "<special>",
		})
		if n := b.files.count("trash "); n != 2 {
			t.Errorf("%d requests for two folders in the trash", n)
		}
		operation := "2000-01-01_000001_" + strings.TrimPrefix(tr.ID, "t_")
		for _, it := range b.items(tr.ID, "") {
			dir, name := split(it.Source.Path)
			if it.State != wire.ItemDone || it.Target != nil || it.Trashed == nil || *it.Trashed != at(there, join(dir, ".filebridge-trash/"+operation+"/"+name)) {
				t.Errorf("got %+v, in the trash at %+v", it, it.Trashed)
			}
		}
		entries := b.trash(there)
		var paths []string
		for _, e := range entries {
			paths = append(paths, e.Path)
			if e.Path == "d/a.txt" && (e.Size == nil || *e.Size != 12 || *e.Kind != wire.File) || e.Path == "d/sub" && (e.Size != nil || *e.Kind != wire.Folder) ||
				e.Transfer != tr.ID || e.Restoring || e.DeletedAt.Sub(tr.CreatedAt) > time.Minute || e.Connection != there {
				t.Errorf("got %+v", e)
			}
		}
		slices.Sort(paths)
		if !slices.Equal(paths, []string{"d/a.txt", "d/sub", "link", "pipe"}) {
			t.Errorf("in the trash: %v", paths)
		}

		back := b.finish(b.putBack(tr.ID).ID)
		if back.Operation != wire.OperationRestore || back.Files != (wire.FileCounts{Total: 4, Done: 4}) || back.Target != nil || back.OnConflict != "" || back.InTrash != 0 ||
			!slices.Equal(back.Sources, tr.Sources) || !slices.Equal(back.Folders, tr.Folders) || back.Bytes != (wire.ByteCounts{}) {
			t.Errorf("got %+v", back)
		}
		for _, it := range b.items(back.ID, "") {
			if !strings.Contains(it.Source.Path, operation) || it.Target == nil || isInTrash(it.Target.Path) || it.Trashed != nil || it.Verified != "moved" {
				t.Errorf("got %+v", it)
			}
		}
		before["d/.filebridge-trash/"], before[".filebridge-trash/"] = "", "" // the folders of the transfer are gone
		b.wantAll(there, before)
		if got := b.get(tr.ID); got.InTrash != 0 || len(b.trash("")) != 0 || b.items(tr.ID, "")[0].Trashed != nil {
			t.Errorf("afterwards: %+v", got)
		}
		_, err := b.Restore(t.Context(), tr.ID)
		wantCode(t, err, wire.CodeBadRequest)
		b.clean(t)
	})
}

// Nobody has to read thousands of folders or to make their trash again and again.
func TestDeleteManyFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		var all []wire.Location
		for i := range 1000 {
			b.files.servers[there].put(fmt.Sprintf("d/%04d", i), "x")
			all = append(all, at(there, fmt.Sprintf("d/%04d", i)))
		}
		b.files.hook = func(context.Context, string) error { time.Sleep(10 * time.Millisecond); return nil }
		begin := time.Now()
		tr := b.finish(b.remove(all...).ID)
		if tr.Files.Done != 1000 || tr.InTrash != 1000 {
			t.Errorf("got %+v", tr)
		}
		if n := b.files.count(""); n > 2*1000+10 {
			t.Errorf("%d requests", n)
		}
		// Two requests for each file, and the fake says something after a rename.
		if took := time.Since(begin); took > 5*time.Second {
			t.Errorf("it took %v", took)
		}
		b.crash()
		back := b.finish(b.putBack(tr.ID).ID)
		// The last ones come back at the same time, and each of them can be the last.
		if back.Files.Done != 1000 || b.files.count("tidy") > mostMoves || b.files.count("mkdir") != 1 {
			t.Errorf("got %+v, %d times tidied up, %d folders made", back.Files, b.files.count("tidy"), b.files.count("mkdir"))
		}
	})
}

// The names of the folders in the trash depend on the server.
func TestPlacesInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("ftp/a", "a")
		v.put("shared/a", "a")
		v.noDot = true
		first := b.finish(b.remove(at(there, "ftp/a")).ID)
		v.noDot = false
		v.closed = map[string]bool{"shared/.filebridge-trash": true}
		second := b.finish(b.remove(at(there, "shared/a")).ID)
		b.wantAll(there, map[string]string{
			"ftp/": "", "ftp/filebridge-trash/": "", "ftp/filebridge-trash/op/": "", "ftp/filebridge-trash/op/a": "a",
			"shared/": "", "shared/.filebridge-trash-op/": "", "shared/.filebridge-trash-op/a": "a",
		})
		b.finish(b.putBack(first.ID).ID)
		b.finish(b.putBack(second.ID).ID)
		b.wantAll(there, map[string]string{"ftp/": "", "ftp/filebridge-trash/": "", "ftp/a": "a", "shared/": "", "shared/a": "a"})

		// Without a folder for it, nothing goes to the trash, and nobody waits for that.
		v.closed["shared"] = true
		begin := time.Now()
		tr := b.finish(b.remove(at(there, "shared/a")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeRemoteDenied || time.Since(begin) > time.Second {
			t.Errorf("got %+v after %v", it.Error, time.Since(begin))
		}
		v.noMove = true
		tr = b.finish(b.remove(at(there, "ftp/a")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeCannotMove {
			t.Errorf("got %+v", it.Error)
		}
		b.clean(t)
	})
}

// Names that differ only in case stay as they are.
func TestDeleteNamesWithOtherCase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("a", "1")
		v.put("A", "2")
		tr := b.finish(b.remove(at(there, "a"), at(there, "A")).ID)
		if tr.Files.Done != 2 || b.files.count("list") != 0 {
			t.Errorf("got %+v", tr)
		}
		b.wantAll(there, map[string]string{".filebridge-trash/": "", ".filebridge-trash/op/": "", ".filebridge-trash/op/a": "1", ".filebridge-trash/op/A": "2"})
		b.finish(b.putBack(tr.ID).ID)
		b.wantAll(there, map[string]string{"a": "1", "A": "2", ".filebridge-trash/": ""})
	})
}

func TestPutBackWhenTheNameIsTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a.txt", "old")
		v.put("d/v1.2/x", "x")
		tr := b.finish(b.remove(at(there, "d/a.txt"), at(there, "d/v1.2")).ID)
		v.put("d/a.txt", "new")
		v.put("d/v1.2", "a file")
		back := b.finish(b.putBack(tr.ID).ID)
		if back.Files.Done != 2 || len(back.Warnings) != 2 {
			t.Errorf("got %+v", back)
		}
		b.wantAll(there, map[string]string{"d/": "", "d/.filebridge-trash/": "", "d/a.txt": "new", "d/a (2).txt": "old", "d/v1.2": "a file", "d/v1.2 (2)/": "", "d/v1.2 (2)/x": "x"})
	})
}

// The folder of a thing is made again, but only if the thing is there.
func TestPutBackWithoutItsFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("p/d/a", "a")
		first := b.finish(b.remove(at(there, "p/d/a")).ID)
		second := b.finish(b.remove(at(there, "p/d")).ID)
		b.wantAll(there, map[string]string{
			"p/": "", "p/.filebridge-trash/": "", "p/.filebridge-trash/op/": "", "p/.filebridge-trash/op/d/": "",
			"p/.filebridge-trash/op/d/.filebridge-trash/": "", "p/.filebridge-trash/op/d/.filebridge-trash/op/": "", "p/.filebridge-trash/op/d/.filebridge-trash/op/a": "a",
		})
		if tr := b.finish(b.putBack(first.ID).ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr)
		}
		if got := v.files["p/d/a"]; got == nil || got.text != "a" {
			t.Errorf("got %v", v.everything())
		}
		b.finish(b.putBack(second.ID).ID)
		if !v.folders["p/d (2)"] || len(b.trash("")) != 0 {
			t.Errorf("got %v", v.everything())
		}

		// Somebody has emptied the trash.
		third := b.finish(b.remove(at(there, "p/d/a")).ID)
		b.finish(b.remove(at(there, "p/d")).ID)
		b.files.set(func() {
			for path := range v.files {
				delete(v.files, path)
			}
		})
		made := b.files.count("mkdir")
		tr := b.finish(b.putBack(third.ID).ID)
		it := one(t, b.items(tr.ID, wire.ItemFailed))
		if it.Error.Code != wire.CodePathNotFound || !strings.Contains(it.Error.Message, `"p/d/a" is not at its place in the trash`) || b.files.count("mkdir") != made {
			t.Errorf("got %+v, and %d folders were made", it.Error, b.files.count("mkdir")-made)
		}
		if got := b.get(third.ID); got.InTrash != 1 {
			t.Errorf("the place is forgotten: %+v", got)
		}
	})
}

// If a folder and something that was deleted in it before come back together, the folder goes first.
func TestPutBackFolderAndContent(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/a", "a")
			v.put("d/e/b", "b")
			v.put("d/e/c", "c")
			before := v.everything()
			b.finish(b.remove(at(there, "d/e/b")).ID)
			b.finish(b.remove(at(there, "d/e")).ID)
			b.finish(b.remove(at(there, "d")).ID)
			var ids []string
			for _, e := range b.trash(there) {
				ids = append(ids, e.ID)
			}
			if reverse {
				slices.Reverse(ids)
			}
			b.files.hook = func(context.Context, string) error { time.Sleep(time.Second); return nil }
			tr, err := b.RestoreTrash(t.Context(), append(ids, ids[0]))
			if err != nil {
				t.Fatal(err)
			}
			if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 3, Done: 3}) || len(tr.Warnings) != 0 {
				t.Errorf("got %+v", tr)
			}
			before[".filebridge-trash/"], before["d/.filebridge-trash/"], before["d/e/.filebridge-trash/"] = "", "", ""
			b.wantAll(there, before)
			b.clean(t)
		})
	}
}

// If a folder is renamed, moved or deleted, what is in its trash goes along and can still be put back.
func TestPlacesThatMove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.names.IgnoreCase = true
		v.put("Docs/a/x", "x")
		v.put("Docs/a/y", "y")
		v.put("t/", "")
		first := b.finish(b.remove(at(there, "Docs/a/x")).ID)
		where := func() (path, place string) {
			for _, e := range b.trash(there) {
				if e.Transfer == first.ID {
					return e.Path, plainPath(e.Place)
				}
			}
			return "", ""
		}
		for _, test := range []struct {
			do          func() wire.Transfer
			path, place string
		}{
			{func() wire.Transfer { // the client does not write it as the server does
				return b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "docs")), Target: new(at(there, "")), Name: "archive"})
			}, "archive/a/x", "archive/a/.filebridge-trash/op/x"},
			{func() wire.Transfer { return b.move(at(there, "t"), at(there, "archive/a")) }, "t/a/x", "t/a/.filebridge-trash/op/x"},
			{func() wire.Transfer { return b.remove(at(there, "t/a")) }, "t/a/x", "t/.filebridge-trash/op/a/.filebridge-trash/op/x"},
			{func() wire.Transfer { return b.remove(at(there, "t")) }, "t/a/x", ".filebridge-trash/op/t/.filebridge-trash/op/a/.filebridge-trash/op/x"},
			{func() wire.Transfer { return b.restoreOne("t") }, "t/a/x", "t/.filebridge-trash/op/a/.filebridge-trash/op/x"},
			{func() wire.Transfer { v.put("t/a/", ""); return b.restoreOne("t/a") }, "t/a/x", "t/a (2)/.filebridge-trash/op/x"},
		} {
			if tr := b.finish(test.do().ID); tr.Files.Done != 1 {
				t.Fatalf("got %+v", tr)
			}
			if path, place := where(); path != test.path || place != test.place {
				t.Errorf("it was at %s and is at %s, want %s and %s", path, place, test.path, test.place)
			}
		}
		b.finish(b.putBack(first.ID).ID)
		if d := v.files["t/a/x"]; d == nil || d.text != "x" || len(b.trash("")) != 0 {
			t.Errorf("got %v, and in the trash %v", v.everything(), b.trash(""))
		}
	})
}

// A server can have two folders whose names look the same. What is in the trash of one of them does not
// go along with the other one, and in the trash they are two things.
func TestNamesThatLookAlike(t *testing.T) {
	const one, two = "caf\u00e9", "cafe\u0301"
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.exact = true
		for _, folder := range []string{one, two} {
			v.put(folder+"/a", "in "+folder)
			b.finish(b.remove(at(there, folder+"/a")).ID)
		}
		b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, one)), Target: new(at(there, "")), Name: "bar"}).ID)
		got := map[string]string{}
		for _, e := range b.trash(there) {
			got[e.Path] = plainPath(e.Place)
		}
		if want := map[string]string{"bar/a": "bar/.filebridge-trash/op/a", two + "/a": two + "/.filebridge-trash/op/a"}; !maps.Equal(got, want) {
			t.Errorf("in the trash are %q, want %q", got, want)
		}

		v.put(one+"/b", "new")
		both := b.finish(b.remove(at(there, one), at(there, two)).ID)
		if back := b.finish(b.putBack(both.ID).ID); back.Files.Done != 2 {
			t.Errorf("put back: %+v", back)
		}
		for _, e := range b.trash(there) {
			b.finish(b.restoreOne(e.Path).ID)
		}
		tree := v.everything()
		for path := range tree {
			if strings.Contains(path, "trash") {
				delete(tree, path)
			}
		}
		if want := map[string]string{"bar/": "", "bar/a": "in " + one, one + "/": "", one + "/b": "new", two + "/": "", two + "/a": "in " + two}; !maps.Equal(tree, want) {
			t.Errorf("got %q, want %q", tree, want)
		}
	})
}

// restoreOne brings back what was at a path.
func (b *bench) restoreOne(path string) wire.Transfer {
	b.t.Helper()
	for _, e := range b.trash("") {
		if e.Path == path {
			tr, err := b.RestoreTrash(b.t.Context(), []string{e.ID})
			if err != nil {
				b.t.Fatal(err)
			}
			return tr
		}
	}
	b.t.Fatalf("%s is not in the trash", path)
	return wire.Transfer{}
}

// Who moves something out of the trash by hand has it back.
func TestMoveOutOfTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"a", "b", "d/x", "c"} {
			v.put(path, path)
		}
		tr := b.finish(b.remove(at(there, "a"), at(there, "b"), at(there, "d")).ID)
		if tr.InTrash != 3 {
			t.Fatalf("got %+v", tr)
		}
		places := map[string]string{}
		for _, e := range b.trash("") {
			places[e.Path] = e.Place
		}
		b.finish(b.move(at(there, ""), at(there, places["a"])).ID)
		b.finish(b.move(at(there, ""), at(there, places["d"]+"/x")).ID)
		if got := b.get(tr.ID); got.InTrash != 2 {
			t.Errorf("a file: %+v", got)
		}
		folder, _ := split(places["b"])
		b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, folder)), Target: new(at(there, "")), Name: "saved"}).ID)
		if got := b.trash(""); len(got) != 0 {
			t.Errorf("the whole folder: %+v", got)
		}
		b.wantAll(there, map[string]string{"a": "a", "x": "d/x", "c": "c", "saved/": "", "saved/b": "b", "saved/d/": "", ".filebridge-trash/": ""})
		b.finish(b.remove(at(there, "c")).ID)
		b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, ".filebridge-trash")), Target: new(at(there, "")), Name: "old"}).ID)
		if got := b.trash(""); len(got) != 0 {
			t.Errorf("the whole trash: %+v", got)
		}
	})
}

// What was deleted can be put back after its transfer was removed, and after a restore was cancelled.
func TestPutBackLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for i := range 30 {
			v.put(fmt.Sprintf("d/%02d", i), "x")
		}
		before := v.everything()
		var all []wire.Location
		for i := range 30 {
			all = append(all, at(there, fmt.Sprintf("d/%02d", i)))
		}
		deleted := b.finish(b.remove(all...).ID)
		b.files.slowMoves()
		back := b.putBack(deleted.ID)
		b.until(back.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		for _, e := range b.trash(there) {
			if !e.Restoring {
				t.Errorf("nobody can see that it is on its way back: %+v", e)
			}
		}
		_, err := b.Restore(t.Context(), deleted.ID)
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != back.ID {
			t.Errorf("got %v, %+v", err, e.Details)
		}
		id := b.trash(there)[0].ID
		_, err = b.RestoreTrash(t.Context(), []string{id})
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != back.ID {
			t.Errorf("got %v, %+v", err, e.Details)
		}
		if _, err := b.Cancel(t.Context(), back.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		back = b.get(back.ID)
		left := b.get(deleted.ID).InTrash
		if left == 0 || left+back.Files.Done != 30 || b.trash(there)[0].Restoring {
			t.Errorf("after the cancellation %d are left, and %+v", left, back)
		}
		if err := b.Remove(t.Context(), deleted.ID); err != nil {
			t.Fatal(err)
		}
		if err := b.Remove(t.Context(), back.ID); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, e := range b.trash(there) {
			ids = append(ids, e.ID)
			if e.Transfer != "" {
				t.Errorf("the transfer is gone: %+v", e)
			}
		}
		again, err := b.RestoreTrash(t.Context(), ids)
		if err != nil {
			t.Fatal(err)
		}
		b.finish(again.ID)
		before["d/.filebridge-trash/"] = ""
		b.wantAll(there, before)
		b.clean(t)

		_, err = b.RestoreTrash(t.Context(), ids[:1])
		wantCode(t, err, wire.CodeNotFound)
		_, err = b.RestoreTrash(t.Context(), nil)
		wantCode(t, err, wire.CodeBadRequest)
		_, err = b.Restore(t.Context(), "t_unknown")
		wantCode(t, err, wire.CodeNotFound)
	})
}

// slowMoves makes every rename take a second.
func (f *fakeFiles) slowMoves() {
	f.set(func() {
		f.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "move ") {
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
			return nil
		}
	})
}

func TestPagesOfTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2")
		var all []wire.Location
		for i := range trashPage + 3 {
			b.files.servers["c_1"].put(fmt.Sprintf("d/%04d", i), "x")
			all = append(all, at("c_1", fmt.Sprintf("d/%04d", i)))
		}
		b.finish(b.remove(all...).ID)
		b.files.servers["c_2"].put("last", "x")
		b.finish(b.remove(at("c_2", "last")).ID)
		page, err := b.Trash(t.Context(), wire.TrashFilter{}, "")
		if err != nil || len(page.Entries) != trashPage || page.Next == nil || page.Entries[0].Path != "last" {
			t.Fatalf("got %d entries, %v", len(page.Entries), err)
		}
		seen := map[string]bool{}
		for _, e := range page.Entries {
			seen[e.ID] = true
		}
		page, err = b.Trash(t.Context(), wire.TrashFilter{}, *page.Next)
		if err != nil || len(page.Entries) != 4 || page.Next != nil {
			t.Errorf("then %d entries, %v, %v", len(page.Entries), page.Next, err)
		}
		for _, e := range page.Entries {
			if seen[e.ID] {
				t.Errorf("%+v is there twice", e)
			}
		}
		page, err = b.Trash(t.Context(), trashOfConnection("c_2"), "")
		if err != nil || len(page.Entries) != 1 {
			t.Errorf("of one connection: %+v, %v", page, err)
		}
		if page, err = b.Trash(t.Context(), trashOfConnection("c_9"), ""); err != nil || page.Entries == nil || len(page.Entries) != 0 {
			t.Errorf("of another one: %+v, %v", page, err)
		}
		_, err = b.Trash(t.Context(), wire.TrashFilter{}, "x")
		wantCode(t, err, wire.CodeBadRequest)

		for connection, want := range map[string]int{"c_1": trashPage + 3, "c_2": 1, here: 0} {
			if n, err := b.InTrash(t.Context(), connection); err != nil || n != want {
				t.Errorf("%s has %d, %v", connection, n, err)
			}
		}
		calls := b.files.count("")
		if err := b.ForgetTrash(t.Context(), "c_1"); err != nil {
			t.Fatal(err)
		}
		if got := b.trash(""); len(got) != 1 || got[0].Connection != "c_2" || b.files.count("") != calls {
			t.Errorf("after forgetting: %+v", got)
		}
	})
}

// A copy leaves out every trash that it finds in a folder. Whoever chooses it gets it. A folder of the user with a name
// that only begins like one is named, or somebody would delete the original and miss it later.
func TestCopyWithoutTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[here]
		for _, path := range []string{"d/a", "d/.filebridge-trash/op/x", "d/e/filebridge-trash/op/x", "d/e/.filebridge-trash-2026-12-23_140322_k3v9qx2m7abc/x",
			"d/e/FileBridge-Trash-2026-12-23_140322_K3V9QX2M7ABC/x", "d/e/b", "d/file/filebridge-trash", "d/filebridge-trash-notes/n", "d/.FileBridge-Trash-2026/n"} {
			v.put(path, path)
		}
		tr := b.finish(b.create("", at(there, ""), at(here, "d"), at(here, "d/.filebridge-trash")).ID)
		if tr.Files != (wire.FileCounts{Total: 6, Done: 4, Skipped: 2}) || len(tr.Warnings) != 0 {
			t.Errorf("got %+v", tr)
		}
		for _, path := range []string{"d/filebridge-trash-notes", "d/.FileBridge-Trash-2026"} {
			if reason := b.reasons(tr.ID, wire.ItemSkipped)[path]; !strings.Contains(reason, "looks like that of a trash") {
				t.Errorf("%s: %q", path, reason)
			}
		}
		b.wantTree(there, map[string]string{
			"d/": "", "d/a": "d/a", "d/e/": "", "d/e/b": "d/e/b", "d/file/": "", "d/file/filebridge-trash": "d/file/filebridge-trash",
			".filebridge-trash/": "", ".filebridge-trash/op/": "", ".filebridge-trash/op/x": "d/.filebridge-trash/op/x",
		})
	})
}

// The trash has no item, so a link that leads back must not be compared with it.
func TestLinkThatLeadsBackWithTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[here]
		v.put("d/a", "a")
		v.put("d/.filebridge-trash/op/x", "x")
		v.links = map[string]string{"d/link": "d"}
		v.folderTime = new(time.Unix(1000, 0))
		tr := b.create("", at(there, ""), at(here, "d"))
		time.Sleep(time.Minute)
		if got := b.get(tr.ID); got.State != wire.TransferFinished || got.Files != (wire.FileCounts{Total: 2, Done: 1, Skipped: 1}) {
			t.Errorf("got %+v", got)
		}
	})
}

// An event tells of everything that changes in the trash of a transfer.
func TestEventsAboutTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.kinds()
		tr := b.finish(b.remove(at(there, "d")).ID)
		time.Sleep(time.Second)
		a := b.listen(0)
		b.finish(b.putBack(tr.ID).ID)
		time.Sleep(time.Second)
		a.mu.Lock()
		defer a.mu.Unlock()
		if !slices.ContainsFunc(a.changed, func(seen wire.Transfer) bool { return seen.ID == tr.ID && seen.InTrash == 0 }) {
			t.Error("nobody was told that it is back")
		}
	})
}

// Two restores that were asked for one after the other must not fight for the same thing.
func TestPutBackTheRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"a", "b", "c"} {
			v.put(path, path)
		}
		before := maps.Clone(v.everything())
		tr := b.finish(b.remove(at(there, "a"), at(there, "b"), at(there, "c")).ID)
		b.files.slowMoves()
		one := b.restoreOne("b")
		rest := b.putBack(tr.ID)
		if rest = b.finish(rest.ID); rest.Files != (wire.FileCounts{Total: 2, Done: 2}) {
			t.Errorf("got %+v", rest)
		}
		b.finish(one.ID)
		before[".filebridge-trash/"] = ""
		b.wantAll(there, before)
	})
}

// For the user, a deletion is over as soon as that is written down, and its step is still on the list for a moment. If the thing is deleted for
// good just then, the folder is left to that step, which takes it away at its end.
func TestFolderOfAStepThatIsAboutToEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		folder := at(there, "d/.filebridge-trash/2026-12-23_140322_k3v9qx2m7abc")
		b.files.servers[there].put(folder.Path+"/", "")
		ends, erases := &run{folder: folder}, &run{}
		b.mu.Lock()
		b.runs[ends], b.runs[erases] = true, true
		b.mu.Unlock()
		b.tidyFolder(erases, folder)
		b.end(erases)
		b.wantTree(there, map[string]string{"d/": "", "d/.filebridge-trash/": "", folder.Path + "/": ""})
		b.end(ends)
		b.wantTree(there, map[string]string{"d/": "", "d/.filebridge-trash/": ""})
	})
}

// The same, but the step takes the folder away before its end, and the next one of its transfer makes it again.
func TestFolderThatIsMadeAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		folder := at(there, "d/.filebridge-trash/2026-12-23_140322_k3v9qx2m7abc")
		b.files.servers[there].put(folder.Path+"/", "")
		ends, erases := &run{folder: folder}, &run{}
		b.mu.Lock()
		b.runs[ends], b.runs[erases] = true, true
		b.mu.Unlock()
		b.tidyFolder(erases, folder)
		b.end(erases)
		b.tidyFolder(ends, folder)
		b.files.servers[there].put(folder.Path+"/", "")
		b.end(ends)
		b.wantTree(there, map[string]string{"d/": "", "d/.filebridge-trash/": "", folder.Path + "/": ""})
	})
}

// Whoever wants to take a folder out of the trash waits for its turn there, and then looks who uses it. So a step has to say that it does before
// it gives its turn away, also if it finds the folder there.
func TestFolderIsUsedBeforeTheNextTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		synctest.Wait() // or the queue could forget the memory of a transfer that it does not know
		things, folder := at(there, "d"), "d/.filebridge-trash/2026-12-23_140322_k3v9qx2m7abc"
		for what, known := range map[string]string{"it is there": folder, "it has to be made": ""} {
			made, used := &madeFolder{path: known, turn: make(chan struct{}, 1)}, ""
			b.mu.Lock()
			b.memory[1] = &memory{made: map[wire.Location]*madeFolder{things: made}}
			b.mu.Unlock()
			uses := func(path string) {
				if used = path; len(made.turn) == 0 {
					t.Errorf("%s: the next one has its turn already", what)
				}
			}
			path, err := b.folderFor(t.Context(), 1, things, uses, func() (string, error) { return folder, nil })
			if err != nil || path != folder || used != folder || len(made.turn) != 0 {
				t.Errorf("%s: got %q, %v, and %q is in use", what, path, err, used)
			}
		}
		r := &run{}
		b.mu.Lock()
		b.memory[1] = &memory{made: map[wire.Location]*madeFolder{things: {path: folder, turn: make(chan struct{}, 1)}}}
		b.mu.Unlock()
		if _, err := b.trashFolder(t.Context(), r, transfer{n: 1}, things); err != nil || r.folder != at(there, folder) {
			t.Errorf("a step uses %+v, %v", r.folder, err)
		}
	})
}

// Two steps that end at the same moment have used one folder in the trash. The last one takes it away, also if the first one is still on the list.
func TestTwoStepsLeaveAFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		folder := at(there, "d/.filebridge-trash/2026-12-23_140322_k3v9qx2m7abc")
		b.files.servers[there].put(folder.Path+"/", "")
		first, last := &run{folder: folder}, &run{folder: folder}
		b.mu.Lock()
		b.runs[first], b.runs[last] = true, true
		b.mu.Unlock()
		b.tidyFolder(first, folder)
		b.wantTree(there, map[string]string{"d/": "", "d/.filebridge-trash/": "", folder.Path + "/": ""})
		b.tidyFolder(last, folder)
		b.wantTree(there, map[string]string{"d/": "", "d/.filebridge-trash/": ""})
		b.mu.Lock()
		delete(b.runs, first)
		delete(b.runs, last)
		b.mu.Unlock()
	})
}
