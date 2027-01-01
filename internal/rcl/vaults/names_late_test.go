package vaults

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests give something another name, and something happens right at one of the requests: an app does something with one of the names, a request or its answer
// is lost, or the engine ends. TestAnotherProgramAtAnyMoment does most of that at every moment; what is here needs two things at once.

// between is the server, with something that happens around one of its calls.
type between struct {
	*writer
	move func(from, to string, pass func() error) error
	look func(path string) error
}

func (b between) Move(ctx context.Context, m queue.Move) error {
	pass := func() error { return b.writer.Move(ctx, m) }
	if b.move == nil {
		return pass()
	}
	return b.move(strings.TrimPrefix(m.From, base+"/"), strings.TrimPrefix(m.To, base+"/"), pass)
}

func (b between) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if b.look != nil {
		if err := b.look(at.Path); err != nil {
			return wire.Entry{}, err
		}
	}
	return b.writer.Look(ctx, at)
}

// serves makes it the server of an engine.
func (b between) serves(table *Table) *Table {
	table.below, table.To = b, func(string) Writes { return b }
	return table
}

// finds fails if one of these contents is not there exactly once.
func finds(t *testing.T, w *writer, v *testvault.Vault, at string, wants ...string) {
	t.Helper()
	now, wrong := reaches(w.tree, v)
	for _, is := range wants {
		n := 0
		for _, one := range now {
			if one == is {
				n++
			}
		}
		if n != 1 {
			text := fmt.Sprintf("%s: %q is there %d times: %v, %q\nlog %s", at, is, n, now, wrong, strings.Join(w.log, "\n"))
			t.Error(strings.ReplaceAll(text, aLongName, "LONG"))
		}
	}
}

func moveOf(from, to string, kind wire.EntryKind) queue.Move {
	return queue.Move{Item: anItem, Connection: "c_vault", From: from, To: to, Kind: kind}
}

// Two programs put two folders into each other. The places of both are side by side at the server, so it refuses neither rename. Afterwards nothing leads to them.
func TestFoldersIntoEachOther(t *testing.T) {
	empty, results := made(t), map[string]int{}
	things := map[string]string{"a": "folder", "a/f": "file in a", "b": "folder", "b/f": "file in b", aLongName: "folder", aLongName + "/f": "file in LONG"}
	for _, from := range []string{"a", aLongName} {
		for _, name := range []string{"a", aLongName + "2"} {
			for moment, isOver := 0, false; !isOver; moment++ { // an app does it at any moment
				v := job{before: things}.vault(t, empty)
				w := newWriter(v.Tree, -1)
				table, asked, hasDone := w.engine(t, v.Vault), 0, false
				isOver = true
				w.meddles = func() {
					if asked++; asked != moment+1 {
						return
					}
					isOver = false
					if now := (app{v, w}).sees(); now[from] == "folder" && now["b"] == "folder" {
						hasDone = true
						in, err := v.Folder(from)
						must(t, err)
						old, _ := testvault.Entry(v.Root(), "b")
						next, _ := testvault.Entry(in, "b")
						w.moves(old, next)
					}
				}
				w.before = func(int, string) error { w.meddles(); return nil }
				err := table.Move(t.Context(), moveOf(from, "b/"+name, wire.Folder))
				w.meddles, w.before = nil, nil
				finds(t, w, v, fmt.Sprintf("at %d: %v", moment, err), "file in a", "file in b", "file in LONG")
				if hasDone == (err == nil) {
					t.Errorf("at %d, and the app did it %t: %v", moment, hasDone, err)
				}
			}
		}
	}
	for seed := range uint64(600) { // and two engines at the same time
		v := job{before: things}.vault(t, empty)
		w := newWriter(v.Tree, -1)
		turn := &turns{random: rand.New(rand.NewPCG(seed, 4))}
		from := []string{"a", aLongName}[seed%2]
		var said [2]error
		turn.both(func(me int) {
			table := w.engine(t, v.Vault)
			server := turning{writer: w, turns: turn, me: me}
			table.below, table.To = server, func(string) Writes { return server }
			m := moveOf([]string{from, "b"}[me], []string{"b/new", from + "/new"}[me], wire.Folder)
			m.Item = letters(fmt.Sprint(me))
			said[me] = table.Move(t.Context(), m)
		})
		w.yields = nil
		finds(t, w, v, fmt.Sprintf("seed %d: %v", seed, said), "file in a", "file in b", "file in LONG")
		results[fmt.Sprint(said[0] == nil, said[1] == nil)]++
	}
	t.Logf("of two engines, these could do it: %v", results)
}

// Right before the rename, an app deletes the thing and makes something of another kind with its name. Nobody can open that in the other form of an entry.
func TestAnotherKindGetsTheName(t *testing.T) {
	empty := made(t)
	for _, one := range []struct {
		from, to string
		kind     wire.EntryKind
	}{{"name", aLongName, wire.File}, {"name", aLongName, wire.Folder}, {"name", aLongName, wire.Link}, {aLongName, "name", wire.Folder}, {aLongName, "name", wire.Link}, {aLongName, "name", wire.File},
		{aLongName, aLongName + "2", wire.File}, {aLongName, aLongName + "2", wire.Folder}} {
		for _, isFile := range []bool{false, true} {
			if isFile == (one.kind == wire.File) {
				continue
			}
			before := map[wire.EntryKind]string{wire.File: "file old", wire.Folder: "folder", wire.Link: "link to somewhere"}[one.kind]
			v := job{before: map[string]string{one.from: before}}.vault(t, empty)
			w := newWriter(v.Tree, -1)
			entry, err := testvault.Entry(v.Root(), one.from)
			must(t, err)
			want, hasDone := "file new", false
			table := between{writer: w, move: func(from, to string, pass func() error) error {
				if from != entry && folderOf(from) != entry || hasDone {
					return pass()
				}
				hasDone = true
				app{v, w}.drops(entry)
				if isFile {
					must(t, v.Put(one.from, "new"))
				} else {
					must(t, v.Put(one.from+"/f", "new"))
				}
				if w.tree[from] == nil && w.is(from) == "" {
					return notThere(from)
				}
				w.moves(from, to)
				return nil
			}}.serves(w.engine(t, v.Vault))
			err = table.Move(t.Context(), moveOf(one.from, one.to, one.kind))
			if finds(t, w, v, fmt.Sprintf("a %s, %d to %d, and then a file %t: %v", one.kind, len(one.from), len(one.to), isFile, err), want); err == nil || !hasDone {
				t.Errorf("a %s, %d to %d, and then a file %t: %v", one.kind, len(one.from), len(one.to), isFile, err)
			}
		}
	}
}

// The engine ends between the two renames of a replacement. Only the name is there then, and an app makes a folder with it.
func TestFolderInPlaceOfAReplacedFile(t *testing.T) {
	ctx := t.Context()
	for _, renames := range []bool{false, true} {
		for _, late := range []bool{false, true} { // and the same right between the two
			v, w, table := withThings(t, map[string]string{aLongName: "file old", "new": "file new"})
			w.source = "copy"
			trash, err := table.TrashFolder(ctx, in(""), operation)
			must(t, err)
			u := queue.Upload{Item: anItem, Target: in(aLongName), Replaces: true, Seen: wire.Entry{Kind: wire.File, Size: new(int64(3))}}
			r := queue.Receipt{}
			if u.Renames = renames; renames {
				u.Source = in("new")
			} else {
				r, err = table.Upload(ctx, u, func(queue.Progress) {})
				must(t, err)
			}
			old := queue.Old{Place: trash + "/old", Seen: &wire.Entry{Kind: wire.File, Size: new(int64(3))}}
			entry, err := testvault.Entry(v.Root(), aLongName)
			must(t, err)
			next := table
			if late {
				w.meddles = func() {
					if w.tree[entry+"/"+cryptomator.ContentFile] == nil {
						w.meddles = nil
						must(t, v.Put(aLongName+"/f", "in the folder"))
					}
				}
			} else {
				w.changes, w.stop = 0, 1 // right after the old one has gone into the trash
				if _, err := table.Replace(ctx, u, r, old); !errors.Is(err, errEnded) {
					t.Fatal(err)
				}
				w.stop, w.hasEnded, u.Again = -1, false, true
				must(t, v.Put(aLongName+"/f", "in the folder"))
				next = w.engine(t, v.Vault)
			}
			kept, err := next.Replace(ctx, u, r, old)
			if !errors.Is(err, queue.ErrExists) || kept.Old == nil {
				t.Errorf("renames %t, late %t: %v, and the old one is %v", renames, late, err, kept.Old)
			}
			finds(t, w, v, fmt.Sprintf("renames %t, late %t: %v", renames, late, err), "file old", "file new", "file in the folder")
			if renames {
				continue
			}
			// The queue asks once more with another place, hears that this is no file, and gives the copy up. Nothing of it stays, also not in the folder of the app.
			old.Place += " (2)"
			if kept, err = next.Replace(ctx, u, r, old); wire.CodeOf(err) != wire.CodeChanged || kept.Old != nil {
				t.Errorf("late %t, once more: %v, and the old one is %v", late, err, kept.Old)
			}
			must(t, next.Discard(ctx, u))
			for path := range w.tree {
				if strings.Contains(path, anItem) {
					t.Errorf("late %t: %s is left", late, path)
				}
			}
			finds(t, w, v, "given up", "file old", "file new", "file in the folder")
		}
	}
}

// A rename to a long name is refused. Before the entry for it goes, an app saves a file there, and the engine ends right after that has gone with it. The next one
// gets the same answer, and has to bring the file back before it makes the entry anew.
func TestRefusedAndEnded(t *testing.T) {
	v, w, table := withThings(t, map[string]string{"name": "file old"})
	isFirst := true
	server := between{writer: w, move: func(from, to string, pass func() error) error {
		switch {
		case strings.HasPrefix(to, "d/") && strings.HasSuffix(to, "/"+cryptomator.ContentFile):
			return &queue.Refused{Err: wire.Errorf(wire.CodeInUse, "a program has it open")}
		case strings.Contains(to, "/"+rest) && isFirst:
			isFirst = false
			must(t, v.Put(aLongName, "saved by an app"))
			w.stop = 2*w.changes + 1 // right after this rename
		}
		return pass()
	}}
	m := moveOf("name", aLongName, wire.File)
	_ = server.serves(table).Move(t.Context(), m)
	w.stop, w.hasEnded, m.Again = -1, false, true
	err := server.serves(w.engine(t, v.Vault)).Move(t.Context(), m)
	if finds(t, w, v, fmt.Sprint("the next engine: ", err), "file old", "file saved by an app"); err == nil || isFirst {
		t.Errorf("the next engine: %v", err)
	}
}

// The new version is lost after the old one has gone into the trash, so the entry goes. An app saves a file there right before that, and the engine ends then.
func TestDamagedAndEnded(t *testing.T) {
	ctx := t.Context()
	v, w, table := withThings(t, map[string]string{aLongName: "file old"})
	trash, err := table.TrashFolder(ctx, in(""), operation)
	must(t, err)
	w.source = "new"
	u := queue.Upload{Item: anItem, Target: in(aLongName), Replaces: true}
	r, err := table.Upload(ctx, u, func(queue.Progress) {})
	must(t, err)
	entry, err := testvault.Entry(v.Root(), aLongName)
	must(t, err)
	w.meddles = func() {
		if w.tree[entry+"/"+cryptomator.ContentFile] == nil {
			delete(w.tree, entry+"/"+names.Temporary(anItem, ""))
		}
	}
	old := queue.Old{Place: trash + "/old"}
	_, _ = between{writer: w, move: func(from, to string, pass func() error) error {
		if strings.Contains(to, "/"+rest) {
			w.meddles = nil
			must(t, v.Put(aLongName, "saved by an app"))
			w.stop = 2*w.changes + 1
		}
		return pass()
	}}.serves(table).Replace(ctx, u, r, old)
	if !w.hasEnded {
		t.Fatal("the entry has not gone")
	}
	w.stop, w.hasEnded = -1, false
	_, err = w.engine(t, v.Vault).Replace(ctx, u, r, old)
	if finds(t, w, v, fmt.Sprint("the next engine: ", err), "file old", "file saved by an app"); !errors.Is(err, queue.ErrDamaged) {
		t.Errorf("the next engine: %v", err)
	}
}

// An app has saved a file with the old long name right before the entry goes away with it, and the list of where that is now is not complete. Over FTP it never is,
// and what it shows counts. Otherwise something was left out, and the move is not over before somebody has seen everything there.
func TestListOfWhatWentAwayIsNotComplete(t *testing.T) {
	for _, lost := range []string{"", "1 error while reading the folder"} {
		for _, shows := range []bool{false, true} {
			v, w, table := withThings(t, map[string]string{aLongName: "file old"})
			hasSaved, left := false, 1
			between{writer: w, move: func(from, to string, pass func() error) error {
				if strings.Contains(to, "/"+rest) && !hasSaved {
					hasSaved = true
					must(t, v.Put(aLongName, "saved by an app"))
				}
				return pass()
			}}.serves(table)
			table.below = eraseLists{table.below, func(at wire.Location, l *wire.Listing) {
				if strings.Contains(at.Path, "/"+steps+"/") && (lost == "" || left > 0) {
					left--
					l.Complete, l.Lost, l.Unseen = false, lost, lost != ""
					if !shows {
						l.Entries = nil
					}
				}
			}}
			m := moveOf(aLongName, "short", wire.File)
			err := table.Move(t.Context(), m)
			if (err == nil) != (lost == "" || shows) {
				t.Errorf("lost %q, shows %t: %v", lost, shows, err)
			}
			if m.Again = true; err != nil {
				if err = table.Move(t.Context(), m); err != nil {
					t.Errorf("lost %q, shows %t, once more: %v", lost, shows, err)
				}
			}
			if lost != "" || shows {
				finds(t, w, v, fmt.Sprintf("lost %q, shows %t", lost, shows), "file old", "file saved by an app")
			}
		}
	}
}

// Somebody has taken the short name of a proven copy, and the next one is long. One request is lost while the copy goes where it can get that.
func TestNextNameIsLongAndOneRequestIsLost(t *testing.T) {
	ctx := t.Context()
	for lost := 0; ; lost++ {
		v, w, table := withThings(t, map[string]string{})
		w.source = "new"
		u := queue.Upload{Item: anItem, Target: in("name")}
		r, err := table.Upload(ctx, u, func(queue.Progress) {})
		must(t, err)
		must(t, v.Put("name", "theirs"))
		if err := table.Commit(ctx, u, r); !errors.Is(err, queue.ErrExists) {
			t.Fatal(err)
		}
		u.Target = in(aLongName)
		left := lost
		w.loses = func() (isLost, isSent bool) {
			left--
			return left == -1, lost%2 == 1
		}
		if err = table.Commit(ctx, u, r); left >= 0 {
			break
		}
		if err != nil {
			err = table.Commit(ctx, u, r)
		}
		if finds(t, w, v, fmt.Sprintf("request %d: %v", lost, err), "file new", "file theirs"); err != nil {
			t.Errorf("request %d: the copy is whole, and it says: %v", lost, err)
		}
	}
}

// Somebody gives a copy up, and one question is lost. Nobody else would ever find what is at the server.
func TestGivenUpAndOneQuestionIsLost(t *testing.T) {
	ctx := t.Context()
	_, w, table := withThings(t, map[string]string{})
	w.source = "new"
	u := queue.Upload{Item: anItem, Target: in(aLongName)}
	_, err := table.Upload(ctx, u, func(queue.Progress) {})
	must(t, err)
	isLost := false
	between{writer: w, look: func(path string) error {
		if !isLost && strings.HasSuffix(path, "/"+steps+"/"+anItem) {
			isLost = true
			return errLine
		}
		return nil
	}}.serves(table)
	if err := table.Discard(ctx, u); err == nil || !isLost {
		t.Errorf("it says %v", err)
	}
	must(t, table.Discard(ctx, u))
	if left := slices.DeleteFunc(slices.Sorted(maps.Keys(w.tree)), func(path string) bool { return !strings.Contains(path, anItem) }); len(left) > 0 {
		t.Errorf("it says that all is gone, and %q is there", left)
	}
}
