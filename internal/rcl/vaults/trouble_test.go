package vaults

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withThings is a vault with these things, and a writer and an engine for it.
func withThings(t *testing.T, things map[string]string) (*testvault.Vault, *writer, *Table) {
	t.Helper()
	v := job{before: things}.vault(t, made(t))
	w := newWriter(v.Tree, -1)
	return v, w, w.engine(t, v.Vault)
}

// erases deletes things in the trash of a folder for good.
func erases(t *Table, folder string, again bool, things ...queue.Erased) (map[string]error, error) {
	ends := map[string]error{}
	err := t.Erase(context.Background(), queue.Erase{Folder: in(folder), Operation: nameOf(folder), Things: things, Ask: again},
		queue.Erasing{Gone: func(int64) {}, Link: func(string, string) error { return nil }, Ended: func(name string, _ bool, err error) { ends[name] = err }})
	return ends, err
}

// TestEraseEndsAnywhere deletes a folder for good in which something else was deleted before, and ends the engine at each request. Nothing that is not in
// that folder is ever touched, and what the next engine leaves is nothing.
func TestEraseEndsAnywhere(t *testing.T) {
	long := strings.Repeat("a long name ", 15)
	things := map[string]string{"stays": "folder", "stays/file": "file s", "goes": "folder", "goes/file": "file a", "goes/" + long: "folder", "goes/" + long + "/deep": "folder", "goes/" + long + "/deep/file": "file b",
		"goes/old": "folder", "goes/old/file": "file c", "goes/" + long + ".txt": "file d"}
	empty, ctx := made(t), t.Context()
	moves := func(table *Table, folder, name string) string {
		trash, err := table.TrashFolder(ctx, in(folder), operation)
		must(t, err)
		kind := wire.File
		if !strings.Contains(name, ".txt") {
			kind = wire.Folder
		}
		must(t, table.Move(ctx, queue.Move{Item: letters(name), Connection: "c_vault", From: join(folder, name), To: trash + "/" + name, Kind: kind}))
		return trash
	}
	for stop := 0; ; stop++ {
		v := job{before: things}.vault(t, empty)
		w := newWriter(v.Tree, -1)
		first := w.engine(t, v.Vault)
		inner := moves(first, "goes", "old")
		if inner != moves(first, "goes", long+".txt") {
			t.Fatal("one operation has two folders in the trash of one folder")
		}
		trash := moves(first, "", "goes")
		thing := queue.Erased{ID: anItem, Name: "goes", Kind: wire.Folder, Holds: []string{strings.TrimPrefix(inner, "goes/")}}
		w.changes, w.stop, w.log = 0, stop, nil
		ends, err := erases(first, trash, false, thing)
		isOver := !w.hasEnded
		if isOver && (err != nil || len(ends) != 1 || ends["goes"] != nil) {
			t.Fatalf("it ends with %v, %v", ends, err)
		}
		if !isOver {
			at := fmt.Sprintf("ended at %d after %q", stop, w.log[max(len(w.log)-1, 0):])
			if ends["goes"] == nil && len(ends) > 0 {
				t.Errorf("%s: it says that the folder is gone", at)
			}
			if now := seen(t, w.tree, v); !maps.Equal(now, map[string]string{"stays": "folder", "stays/file": "file s"}) {
				t.Errorf("%s: an app sees %v", at, now)
			}
			w.stop, w.hasEnded = -1, false
			next := w.engine(t, v.Vault)
			if ends, err = erases(next, trash, true, thing); err != nil {
				t.Errorf("%s: nobody can ask how it has ended: %v", at, err)
			} else if ends, err = erases(next, trash, false, thing); err != nil || len(ends) != 1 || ends["goes"] != nil {
				t.Errorf("%s: the next engine has %v, %v", at, ends, err)
			}
			next.Tidy(ctx, in(trash))
		} else {
			w.stop = -1
			first.Tidy(ctx, in(trash))
		}
		if now := seen(t, w.tree, v); !maps.Equal(now, map[string]string{"stays": "folder", "stays/file": "file s"}) || placesIn(w.tree) != 2 {
			t.Errorf("ended at %d: %d places, %v", stop, placesIn(w.tree), now)
		}
		for path := range w.tree {
			if rest, isIn := strings.CutPrefix(path, names.Trash+"/"); isIn && rest != steps {
				t.Errorf("ended at %d: %s is left", stop, path)
			}
		}
		if isOver {
			t.Logf("it ended at %d moments", stop)
			return
		}
	}
}

// eraseLists changes only the listings that reach an erasure. The server still has everything.
type eraseLists struct {
	Below
	change func(wire.Location, *wire.Listing)
}

func (b eraseLists) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	l, err := b.Below.List(ctx, at)
	if err == nil {
		b.change(at, &l)
	}
	return l, err
}

// A file with a short name in the trash of a deleted folder is a file at the server too. Its size can be unknown.
func TestEraseHeldWithoutSize(t *testing.T) {
	ctx := t.Context()
	v, w, table := withThings(t, map[string]string{"goes": "folder", "goes/file": "file a", "stays": "file s"})
	inner, err := table.TrashFolder(ctx, in("goes"), operation)
	must(t, err)
	must(t, table.Move(ctx, queue.Move{Item: letters("file"), Connection: "c_vault", From: "goes/file", To: inner + "/file", Kind: wire.File}))
	trash, err := table.TrashFolder(ctx, in(""), operation)
	must(t, err)
	must(t, table.Move(ctx, queue.Move{Item: anItem, Connection: "c_vault", From: "goes", To: trash + "/goes", Kind: wire.Folder}))
	table.below = eraseLists{w, func(_ wire.Location, l *wire.Listing) {
		for i := range l.Entries {
			l.Entries[i].Size = nil
		}
	}}
	thing := queue.Erased{ID: anItem, Name: "goes", Kind: wire.Folder, Holds: []string{strings.TrimPrefix(inner, "goes/")}}
	ends, err := erases(table, trash, false, thing)
	if err != nil || len(ends) != 1 || ends["goes"] != nil {
		t.Fatalf("it ends with %v, %v", ends, err)
	}
	if now := seen(t, w.tree, v); !maps.Equal(now, map[string]string{"stays": "file s"}) || placesIn(w.tree) != 1 {
		t.Errorf("an app sees %v, with %d places", now, placesIn(w.tree))
	}
	held, _, _ := splitTrash(inner)
	if w.is(held) != "" {
		t.Error("the trash of the folder is still there")
	}
}

// If the list of an operation is incomplete, nobody knows when the folder was deleted, or whether all its places have gone.
func TestEraseWithAnIncompleteList(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("after the move %t", moved), func(t *testing.T) {
			v, w, table := withThings(t, map[string]string{"goes": "folder", "goes/file": "file a", "stays": "file s"})
			trash, err := table.TrashFolder(t.Context(), in(""), operation)
			must(t, err)
			must(t, table.Move(t.Context(), queue.Move{Item: anItem, Connection: "c_vault", From: "goes", To: trash + "/goes", Kind: wire.Folder}))
			before, incomplete := w.changes, false
			table.below = eraseLists{w, func(at wire.Location, l *wire.Listing) {
				if !incomplete && at.Path == base+"/"+trash && moved == slices.ContainsFunc(l.Entries, func(e wire.Entry) bool { return isGathering(e.Name) }) {
					incomplete = true
					l.Entries, l.Complete = nil, false
				}
			}}
			thing := queue.Erased{ID: anItem, Name: "goes", Kind: wire.Folder}
			ends, err := erases(table, trash, false, thing)
			if !incomplete || err == nil && ends["goes"] == nil || !moved && w.changes != before {
				t.Fatalf("it ends with %v, %v after %d changes", ends, err, w.changes-before)
			}
			next := w.engine(t, v.Vault)
			if ends, err = erases(next, trash, false, thing); err != nil || len(ends) != 1 || ends["goes"] != nil {
				t.Fatalf("the next engine has %v, %v", ends, err)
			}
			next.Tidy(t.Context(), in(trash))
			if w.is(trash) != "" || placesIn(w.tree) != 1 || seen(t, w.tree, v)["stays"] != "file s" {
				t.Error("something of the folder was left, or something else was lost")
			}
		})
	}
}

// TestEraseKeeps is about folders in the trash that must not go: another entry leads to what is in them, somebody has saved something since, or something is
// there that belongs to nobody here.
func TestEraseKeeps(t *testing.T) {
	things := map[string]string{"goes": "folder", "goes/file": "file a", "goes/deep": "folder", "goes/deep/file": "file b", "goes/deep/er": "folder", "goes/deep/er/file": "file c", "stays": "folder"}
	deletes := func(t *testing.T, table *Table) string {
		t.Helper()
		trash, err := table.TrashFolder(t.Context(), in(""), operation)
		must(t, err)
		must(t, table.Move(t.Context(), queue.Move{Item: anItem, Connection: "c_vault", From: "goes", To: trash + "/goes", Kind: wire.Folder}))
		return trash
	}
	goes := queue.Erased{ID: anItem, Name: "goes", Kind: wire.Folder}
	t.Run("the server does not show the entry", func(t *testing.T) {
		v, w, table := withThings(t, things)
		entry := stored(t, v, "", "goes")
		trash := deletes(t, table)
		w.before = func(_ int, call string) error {
			if call == "list "+trash+"/"+entry {
				return wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen("the server might have left it out"))
			}
			return nil
		}
		before := w.changes
		ends, err := erases(table, trash, false, goes)
		if w.changes != before || err != nil || wire.CodeOf(ends["goes"]) != wire.CodeCannotErase {
			t.Fatalf("with an uncertain list: %d changes, %v, %v", w.changes-before, ends, err)
		}
	})
	placeOf := func(t *testing.T, v *testvault.Vault, path string) string {
		t.Helper()
		f, err := v.Folder(path)
		must(t, err)
		place, err := f.Path()
		must(t, err)
		return place
	}
	t.Run("another entry", func(t *testing.T) {
		v, w, table := withThings(t, things)
		deep := placeOf(t, v, "goes/deep")
		f, err := v.Folder("goes/deep")
		must(t, err)
		trash := deletes(t, table)
		// An app that has remembered an old id makes an entry with it.
		twin, err := testvault.Entry(v.Root(), "twin")
		must(t, err)
		w.tree[twin], w.tree[twin+"/"+cryptomator.DirFile] = nil, []byte(f.ID())
		// Until the whole scan succeeds, the other entry cannot be ruled out.
		root, err := v.Root().Path()
		must(t, err)
		for _, missing := range []string{cryptomator.DataFolder, root} {
			w.before = func(_ int, call string) error {
				if call == "list "+missing {
					return notThere(missing)
				}
				return nil
			}
			before := w.changes
			ends, err := erases(table, trash, false, goes)
			if w.changes != before || err == nil && ends["goes"] == nil {
				t.Fatalf("with no list of %q: %d changes, %v, %v", missing, w.changes-before, ends, err)
			}
		}
		w.before = nil
		ends, err := erases(table, trash, false, goes)
		if err != nil || ends["goes"] != nil {
			t.Fatalf("it ends with %v, %v", ends, err)
		}
		want := map[string]string{"stays": "folder", "twin": "folder", "twin/file": "file b", "twin/er": "folder", "twin/er/file": "file c"}
		if now := seen(t, w.tree, v); !maps.Equal(now, want) {
			t.Errorf("an app sees %v", now)
		}
		if _, isThere := w.tree[deep]; !isThere || placesIn(w.tree) != 4 {
			t.Errorf("there are %d places", placesIn(w.tree))
		}
	})
	t.Run("two entries in the trash", func(t *testing.T) {
		v, w, table := withThings(t, things)
		id := ""
		for path, content := range w.tree {
			if f, err := v.Folder("goes"); err == nil && strings.HasSuffix(path, cryptomator.DirFile) && string(content) == f.ID() {
				id = string(content)
			}
		}
		trash := deletes(t, table)
		again, err := testvault.Entry(v.Root(), "goes")
		must(t, err)
		w.tree[again], w.tree[again+"/"+cryptomator.DirFile] = nil, []byte(id)
		must(t, table.Move(t.Context(), queue.Move{Item: letters("x"), Connection: "c_vault", From: "goes", To: trash + "/goes (2)", Kind: wire.Folder}))
		if ends, err := erases(table, trash, false, goes); err != nil || ends["goes"] != nil {
			t.Fatalf("the first one: %v, %v", ends, err)
		}
		must(t, table.Move(t.Context(), queue.Move{Item: letters("y"), Connection: "c_vault", From: trash + "/goes (2)", To: "back", Kind: wire.Folder}))
		if now := seen(t, w.tree, v); now["back/deep/er/file"] != "file c" || now["back/file"] != "file a" {
			t.Errorf("what was put back is %v", now)
		}
	})
	for what, changes := range map[string]func(t *testing.T, v *testvault.Vault, w *writer) wire.Code{
		"a file that is new since": func(t *testing.T, v *testvault.Vault, w *writer) wire.Code {
			place := placeOf(t, v, "goes/deep/er")
			w.clock = w.clock.Add(time.Hour)
			w.put(place+"/"+stored(t, v, "goes/deep/er", "new"), []byte("x"))
			return wire.CodeChanged
		},
		"a file that somebody has written to since": func(t *testing.T, v *testvault.Vault, w *writer) wire.Code {
			w.times[placeOf(t, v, "goes")+"/"+stored(t, v, "goes", "file")] = w.clock.Add(time.Hour)
			w.clock = w.clock.Add(2 * time.Hour)
			return wire.CodeChanged
		},
		"a foreign file": func(t *testing.T, v *testvault.Vault, w *writer) wire.Code {
			w.tree[placeOf(t, v, "goes/deep/er")+"/notes.txt"] = []byte("x")
			return wire.CodeCannotErase
		},
		"a foreign file beside the id of a child folder": func(t *testing.T, v *testvault.Vault, w *writer) wire.Code {
			entry := placeOf(t, v, "goes") + "/" + stored(t, v, "goes", "deep")
			w.tree[entry+"/notes.txt"] = []byte("x")
			return wire.CodeCannotErase
		},
		"a foreign file in a shortened entry": func(t *testing.T, v *testvault.Vault, w *writer) wire.Code {
			entry := placeOf(t, v, "goes") + "/other.c9s"
			w.tree[entry], w.tree[entry+"/notes.txt"] = nil, []byte("x")
			return wire.CodeCannotErase
		},
		"another version of a file": func(t *testing.T, v *testvault.Vault, w *writer) wire.Code {
			at := placeOf(t, v, "goes/deep") + "/" + stored(t, v, "goes/deep", "file")
			w.tree[strings.TrimSuffix(at, ".c9r")+" (Created by Alice).c9r"] = w.tree[at]
			return wire.CodeCannotErase
		},
		"a file from the future": func(t *testing.T, v *testvault.Vault, w *writer) wire.Code {
			w.times[placeOf(t, v, "goes")+"/"+stored(t, v, "goes", "file")] = w.clock.AddDate(3, 0, 0)
			return ""
		},
	} {
		t.Run(what, func(t *testing.T) {
			v, w, table := withThings(t, things)
			all := maps.Clone(v.Tree) // the names stay those from before the deletion
			trash := deletes(t, table)
			code := changes(t, &testvault.Vault{Tree: all, Vault: v.Vault}, w)
			before := maps.Clone(w.tree)
			ends, err := erases(table, trash, false, goes)
			if err != nil || wire.CodeOf(ends["goes"]) != code && code != "" || (ends["goes"] == nil) != (code == "") {
				t.Fatalf("it ends with %v, %v", ends, err)
			}
			maps.DeleteFunc(w.tree, func(path string, _ []byte) bool { return strings.HasPrefix(path, names.Trash+"/"+steps) })
			if code != "" && !maps.EqualFunc(before, w.tree, func(a, b []byte) bool { return string(a) == string(b) }) {
				t.Error("something has changed at the server")
			}
			for name, err := range ends {
				if err != nil && (strings.Contains(err.Error(), "d/") || strings.Contains(err.Error(), "dir.c9r")) {
					t.Errorf("%q: %v names something at the server", name, err)
				}
			}
			if code == "" && placesIn(w.tree) != 2 {
				t.Errorf("there are %d places", placesIn(w.tree))
			}
		})
	}
}

// stored is the name of something at the server.
func stored(t *testing.T, v *testvault.Vault, folder, name string) string {
	t.Helper()
	f, err := v.Folder(folder)
	must(t, err)
	n, err := f.Name(name)
	must(t, err)
	return n.Stored
}

// Between attempts the two names can have come to point at the very same directory of the vault.
func TestMoveAgainIntoItself(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(fmt.Sprintf("remembered parent %t", cached), func(t *testing.T) {
			v, w, table := withThings(t, map[string]string{"from": "folder", "from/old": "file a", "to": "folder"})
			if cached {
				_, err := table.List(t.Context(), in("to"))
				must(t, err)
			}
			entry := func(name string) string {
				path, err := testvault.Entry(v.Root(), name)
				must(t, err)
				return path + "/" + cryptomator.DirFile
			}
			w.tree[entry("to")] = w.tree[entry("from")]
			before := w.changes
			err := table.Move(t.Context(), queue.Move{Item: anItem, Connection: "c_vault", From: "from", To: "to/new", Kind: wire.Folder, Again: true})
			if err == nil || w.changes != before {
				t.Fatalf("a folder moved into itself: %v, %d changes", err, w.changes-before)
			}
		})
	}
}

// A shortened entry can have been prepared by the interrupted rename, or somebody else can have put something there meanwhile.
func TestMoveAgainToAnotherEntry(t *testing.T) {
	long := strings.Repeat("a long name ", 15)
	for _, other := range []string{"folder", "wrong name", "another file", "incomplete list", "next page", "dead link", "unseen", "lost entry", "folder as content"} {
		t.Run(other, func(t *testing.T) {
			v, w, table := withThings(t, map[string]string{"from": "file a", long: "folder"})
			entry, err := testvault.Entry(v.Root(), long)
			must(t, err)
			if !cryptomator.IsShort(entry) {
				t.Fatal("the name was not shortened")
			}
			if other != "folder" {
				delete(w.tree, entry+"/"+cryptomator.DirFile)
			}
			switch other {
			case "wrong name":
				w.tree[entry+"/"+cryptomator.NameFile] = []byte("something else")
			case "another file":
				w.tree[entry+"/notes"] = []byte("mine")
			case "folder as content":
				w.tree[entry+"/"+cryptomator.ContentFile] = nil
			}
			table.below = eraseLists{w, func(at wire.Location, l *wire.Listing) {
				if at.Path != base+"/"+entry {
					return
				}
				switch other {
				case "incomplete list":
					l.Complete = false
				case "next page":
					l.Next = new("more")
				case "dead link":
					l.Dead = []string{"other"}
				case "unseen":
					l.Unseen = true
				case "lost entry":
					l.Lost = "missing"
				}
			}}
			before := w.changes
			err = table.Move(t.Context(), queue.Move{Item: anItem, Connection: "c_vault", From: "from", To: long, Kind: wire.File, Again: true})
			if err == nil || w.changes != before {
				t.Fatalf("wrote into an unverified entry: %v, %d changes", err, w.changes-before)
			}
		})
	}
}

// The engine ends in the middle of a move to a long name, and nobody waits for it any more. Then the queue only asks how it has ended, and forgets it. Whatever
// was prepared for it has to go then, because nobody else knows of it: the apps show an entry with only a name, and the next move would find the name taken.
func TestAskAboutShortenedMove(t *testing.T) {
	ctx, from, to := t.Context(), strings.Repeat("old ", 45), strings.Repeat("new ", 45)
	for stop := 0; ; stop++ {
		v, w, table := withThings(t, map[string]string{from: "file a"})
		w.stop = stop
		m := queue.Move{Item: anItem, Connection: "c_vault", From: from, To: to, Kind: wire.File}
		first := table.Move(ctx, m)
		if !w.hasEnded {
			must(t, first)
			return
		}
		at := fmt.Sprintf("ended at %d after %q", stop, w.log[max(len(w.log)-1, 0):])
		w.stop, w.hasEnded = -1, false
		next := w.engine(t, v.Vault)
		m.Again, m.Ask = true, true
		err := next.Move(ctx, m)
		want := to
		if errors.Is(err, queue.ErrNotMoved) {
			want = from
		} else if err != nil {
			t.Errorf("%s: %v", at, err)
		}
		if plain, err := w.tree.PlainWith(v.Vault); err != nil || !maps.Equal(plain, map[string]string{want: "file a"}) {
			t.Errorf("%s: an app sees %v, %v", at, plain, err)
		}
		if want == from { // and the user does it once more
			if err := next.Move(ctx, queue.Move{Item: letters("the next one"), Connection: "c_vault", From: from, To: to, Kind: wire.File}); err != nil {
				t.Errorf("%s: the next move: %v", at, err)
			}
		}
	}
}

// TestRefusedRenames has a server that gives nothing another name. Then nothing has changed for an app, and nothing of ours is in the vault.
func TestRefusedRenames(t *testing.T) {
	for _, j := range theJobs() {
		v := j.vault(t, made(t))
		w := newWriter(v.Tree, -1)
		w.source, w.renames = "new", true
		err := j.do(w.engine(t, v.Vault), false)
		if err == nil && !strings.Contains(j.what, "given up") && !strings.HasPrefix(j.what, "a new file, short") && !strings.HasPrefix(j.what, "a copy, short") && !strings.HasPrefix(j.what, "a replacement") && !strings.HasPrefix(j.what, "a file ") {
			t.Errorf("%s: no error", j.what)
		}
		if strings.HasPrefix(j.what, "a replacement") || strings.HasPrefix(j.what, "a file ") || err == nil {
			continue // these renames belong to the connection below
		}
		if now := seen(t, w.tree, v); !maps.Equal(now, j.before) {
			t.Errorf("%s: an app sees %v", j.what, now)
		}
		for path, content := range w.tree {
			if all := w.tree.Names(path); content == nil && strings.HasPrefix(path, "d/") && cryptomator.IsShort(path) && slices.Equal(all, []string{cryptomator.NameFile}) {
				t.Errorf("%s: %s has only a name", j.what, path)
			}
		}
	}
}

// TestOtherNameForACopy gives a copy that was proven the next name, because the first one is taken. Each of them can be long or not.
func TestOtherNameForACopy(t *testing.T) {
	ctx, long := t.Context(), strings.Repeat("a long name ", 15)
	for _, one := range []string{"in/name", "in/" + long} {
		for _, other := range []string{"in/name (2)", "in/" + long + "(2)"} {
			v, w, table := withThings(t, map[string]string{"in": "folder"})
			w.source = "new"
			u := queue.Upload{Item: anItem, Target: in(one)}
			r, err := table.Upload(ctx, u, func(queue.Progress) {})
			must(t, err)
			must(t, v.Put(one, "theirs")) // in the last moment
			if err := table.Commit(ctx, u, r); !errors.Is(err, queue.ErrExists) {
				t.Errorf("%q: %v", one, err)
			}
			must(t, v.Put(other, "theirs too"))
			u.Target = in(other)
			if err := table.Commit(ctx, u, r); !errors.Is(err, queue.ErrExists) {
				t.Errorf("%q: %v", other, err)
			}
			for _, last := range []string{"in/last", "in/" + long + "(3)"} {
				u.Target = in(last)
				if err := table.Commit(ctx, u, r); err != nil && last == "in/last" || last != "in/last" && !errors.Is(err, queue.ErrDamaged) {
					t.Errorf("%q, %q, %q: %v", one, other, last, err)
				}
			}
			want := map[string]string{"in": "folder", one: "file theirs", other: "file theirs too", "in/last": "file new"}
			if now, err := w.tree.PlainWith(v.Vault); err != nil || !maps.Equal(now, want) {
				t.Errorf("%q, %q: %v, %v", one, other, now, err)
			}
			if left := w.tree.Names(names.Trash + "/" + steps); len(left) > 0 {
				t.Errorf("%q, %q: %q is left", one, other, left)
			}
		}
	}
}

// lateWriter does something right before the server gives an entry a name.
type lateWriter struct {
	*writer
	before func(m queue.Move)
}

func (w lateWriter) Move(ctx context.Context, m queue.Move) error {
	w.before(m)
	return w.writer.Move(ctx, m)
}

// TestLongNameTakenAtTheEnd has somebody else take a long name when ours is written already, right before the copy gets it. The proven content is still there for
// the next name, whether that is long or short.
func TestLongNameTakenAtTheEnd(t *testing.T) {
	ctx, long := t.Context(), strings.Repeat("a long name ", 15)
	for _, next := range []string{"in/" + long + "(2)", "in/short"} {
		v, w, table := withThings(t, map[string]string{"in": "folder"})
		w.source = "new"
		u := queue.Upload{Item: anItem, Target: in("in/" + long)}
		folder, err := v.Folder("in")
		must(t, err)
		entry, err := testvault.Entry(folder, long)
		must(t, err)
		isTaken := false
		table.To = func(string) Writes {
			return lateWriter{w, func(m queue.Move) {
				if !isTaken && w.path(wire.Location{Connection: m.Connection, Path: m.To}) == entry {
					isTaken = true
					must(t, v.Put("in/"+long, "theirs"))
				}
			}}
		}
		r, err := table.Upload(ctx, u, func(queue.Progress) {})
		must(t, err)
		if err := table.Commit(ctx, u, r); !errors.Is(err, queue.ErrExists) || !isTaken {
			t.Fatalf("taken %t: %v", isTaken, err)
		}
		u.Target = in(next)
		if err := table.Commit(ctx, u, r); err != nil {
			t.Errorf("with the next name: %v", err)
		}
		want := map[string]string{"in": "folder", "in/" + long: "file theirs", next: "file new"}
		if now, err := w.tree.PlainWith(v.Vault); err != nil || !maps.Equal(now, want) {
			t.Errorf("an app sees %v, %v", now, err)
		}
		if left := w.tree.Names(names.Trash + "/" + steps); len(left) > 0 {
			t.Errorf("%q is left", left)
		}
	}
}

// TestSecondWriter has an app on another computer that changes the vault between any two requests of ours: it gives the folder in which we work another
// name, deletes it, or makes the same thing. Nothing gets lost, and nothing lands in the place of another folder than the one with that name.
func TestSecondWriter(t *testing.T) {
	ctx := t.Context()
	things := map[string]string{"in": "folder", "in/old": "file old", "to": "folder", "to/beside": "file z"}
	entry := func(t *testing.T, v *testvault.Vault, name string) string {
		t.Helper()
		at, err := testvault.Entry(v.Root(), name)
		must(t, err)
		return at
	}
	does := map[string]func(t *testing.T, v *testvault.Vault, w *writer){
		"renames the folder": func(t *testing.T, v *testvault.Vault, w *writer) { w.moves(entry(t, v, "in"), entry(t, v, "renamed")) },
		"renames it and makes another one": func(t *testing.T, v *testvault.Vault, w *writer) {
			w.moves(entry(t, v, "in"), entry(t, v, "renamed"))
			_, err := v.Folder("in")
			must(t, err)
		},
		"deletes it": func(t *testing.T, v *testvault.Vault, w *writer) {
			f, err := v.Folder("in")
			must(t, err)
			place, err := f.Path()
			must(t, err)
			at := entry(t, v, "in")
			for path := range maps.Clone(w.tree) { // an app deletes everything in the place, whatever it is
				if path == place || strings.HasPrefix(path, place+"/") || path == at || strings.HasPrefix(path, at+"/") {
					delete(w.tree, path)
				}
			}
		},
	}
	jobs := map[string]func(table *Table) error{
		"a copy": func(table *Table) error {
			u := queue.Upload{Item: anItem, Target: in("in/new")}
			r, err := table.Upload(ctx, u, func(queue.Progress) {})
			if err == nil {
				err = table.Commit(ctx, u, r)
			}
			if err != nil && !errors.Is(err, queue.ErrExists) {
				_ = table.Discard(ctx, u)
			}
			return err
		},
		"a new folder": func(table *Table) error { return table.MakeFolder(ctx, in("in/new")) },
		"a move in": func(table *Table) error {
			return table.Move(ctx, queue.Move{Item: anItem, Connection: "c_vault", From: "to/beside", To: "in/new", Kind: wire.File})
		},
		"a move out": func(table *Table) error {
			return table.Move(ctx, queue.Move{Item: anItem, Connection: "c_vault", From: "in/old", To: "to/new", Kind: wire.File})
		},
	}
	for what, other := range does {
		for name, job := range jobs {
			for moment := range 200 {
				v, w, table := withThings(t, things)
				w.source = "new"
				asked, isDone := 0, false
				w.before = func(int, string) error { // it is asked with the lock
					if asked++; asked == moment+1 {
						isDone = true
						other(t, v, w)
					}
					return nil
				}
				err := job(table)
				w.before = nil
				if !isDone {
					break
				}
				now := seen(t, w.tree, v)
				ids(t, w.tree)
				at := fmt.Sprintf("%s, while somebody %s at question %d: %v", name, what, moment, err)
				if !strings.Contains(what, "deletes") {
					folder := "renamed"
					isOut, isIn := name == "a move out" && now["to/new"] == "file old", name == "a move in" && now["to/beside"] == ""
					if now[folder+"/old"] != "file old" && !isOut {
						t.Errorf("%s: the old file is gone: %v", at, now)
					}
					if isIn && now[folder+"/new"] != "file z" && now["in/new"] != "file z" {
						t.Errorf("%s: the other file is gone: %v", at, now)
					}
				} else if name == "a move in" && err != nil && now["to/beside"] != "file z" {
					t.Errorf("%s: the other file is gone: %v", at, now)
				}
				if err == nil && name != "a move out" && !strings.Contains(what, "deletes") && now["in/new"] == "" && now["renamed/new"] == "" {
					t.Errorf("%s: it says that all is well, and nothing is there: %v", at, now)
				}
			}
		}
	}
}

// TestBothLongNamesTaken has an app take the new long name of a folder right before that comes there, and the old one right before it goes back. Then nobody may
// say that the new name is taken: whoever tries another one would move what the app has made, and not the folder.
func TestBothLongNamesTaken(t *testing.T) {
	ctx, one, other := t.Context(), strings.Repeat("a long name ", 15), strings.Repeat("another name ", 15)
	v, w, table := withThings(t, map[string]string{one: "folder", one + "/file": "file a"})
	entry := func(name string) string {
		entry, err := testvault.Entry(v.Root(), name)
		must(t, err)
		return entry
	}
	renames := 0
	table.To = func(string) Writes {
		return lateWriter{w, func(m queue.Move) {
			if !strings.HasSuffix(m.From, "/"+cryptomator.DirFile) {
				return
			}
			if renames++; renames == 1 {
				w.tree[entry(other)+"/"+cryptomator.LinkFile] = []byte("x")
			} else {
				w.tree[entry(one)+"/"+cryptomator.DirFile] = []byte(v.NewFolder().ID())
			}
		}}
	}
	err := table.Move(ctx, queue.Move{Item: anItem, Connection: "c_vault", From: one, To: other, Kind: wire.Folder})
	if renames != 2 || err == nil || errors.Is(err, queue.ErrExists) || wire.CodeOf(err) != wire.CodeRemoteError {
		t.Errorf("after %d renames it says %v", renames, err)
	}
}
