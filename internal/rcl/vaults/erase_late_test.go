package vaults

import (
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// These tests delete a folder for good that an app still has open, and something happens late: after filebridge has looked, after it has sent a rename, or after
// an engine has ended.

var (
	twoDeep   = map[string]string{"stays": "file s", "goes": "folder", "goes/file": "file a", "goes/deep": "folder", "goes/deep/file": "file b"}
	withALong = map[string]string{"stays": "file s", "other": "file x", "goes": "folder", "goes/file": "file a", "goes/deep": "folder", "goes/deep/file": "file b", "goes/" + aLongName: "file c"}
)

// opens is an app that has all folders open.
func opens(t *testing.T, v *testvault.Vault, w *writer, things map[string]string) stillOpen {
	t.Helper()
	s := stillOpen{app{v, w}, t, map[string]cryptomator.Folder{"": v.Root()}}
	for path, is := range things {
		if is == "folder" {
			f, err := v.Folder(path)
			must(t, err)
			s.folders[path] = f
		}
	}
	return s
}

// twins makes an entry that leads to a folder whose id the app remembers.
func (s stillOpen) twins(folder, path string) {
	s.w.put(s.entry(path), nil)
	s.w.put(s.entry(path)+"/"+cryptomator.DirFile, []byte(s.folders[folder].ID()))
}

// trashes deletes a folder, and returns what somebody has to say who deletes it for good.
func trashes(t *testing.T, table *Table, name string) (trash string, thing queue.Erased) {
	t.Helper()
	trash, err := table.TrashFolder(t.Context(), in(""), operation)
	must(t, err)
	must(t, table.Move(t.Context(), queue.Move{Item: letters(name), Connection: "c_vault", From: name, To: trash + "/" + name, Kind: wire.Folder}))
	return trash, queue.Erased{ID: letters(name), Name: name, Kind: wire.Folder}
}

func putsBack(t *testing.T, table *Table, trash, name string) error {
	t.Helper()
	return table.Move(t.Context(), queue.Move{Item: letters("back", name), Connection: "c_vault", From: trash + "/" + name, To: name, Kind: wire.Folder})
}

func isWhole(err error) bool { return errors.As(err, new(queue.Whole)) }

// comesBack puts "goes" back, of which an answer has said that nothing is gone, and fails if something is missing in it.
func comesBack(t *testing.T, v *testvault.Vault, w *writer, table *Table, trash, at string) {
	t.Helper()
	err := putsBack(t, table, trash, "goes")
	if now, wrong := reaches(w.tree, v); err != nil || now["goes/file"] != "file a" || now["goes/deep/file"] != "file b" {
		t.Errorf("%s: it says that nothing is gone, and put back it is %v, %q: %v\nlog %s", at, now, wrong, err, strings.Join(w.log, "\n"))
	}
}

// What time it is at the server is asked once for an erase. Something in one folder makes it necessary, and the app saves a file in another one after that.
func TestEraseAfterTheTimeWasAsked(t *testing.T) {
	things, empty := map[string]string{"stays": "file s", "goes": "folder", "goes/file": "file a", "also": "folder", "also/file": "file d", "also/deep": "folder", "also/deep/file": "file e"}, made(t)
	for what, before := range map[string]func(w *writer, s stillOpen){
		"something was saved in the other folder before": func(w *writer, s stillOpen) { s.puts("goes/new", time.Time{}) },
		"an old copy there has a time of the future":     func(w *writer, s stillOpen) { w.times[s.entry("also/file")] = w.clock.AddDate(3, 0, 0) },
	} {
		kept, isOver := 0, false
		for moment := 0; !isOver; moment++ {
			v := job{before: things}.vault(t, empty)
			w := newWriter(v.Tree, -1)
			table, s := w.engine(t, v.Vault), opens(t, v, w, things)
			trash, first := trashes(t, table, "goes")
			_, second := trashes(t, table, "also")
			w.clock = w.clock.Add(time.Hour)
			before(w, s)
			w.clock = w.clock.Add(time.Hour)
			asked, hasSaved := 0, false
			isOver = true
			w.meddles = func() {
				if asked++; asked == moment+1 {
					isOver = false
					w.clock = w.clock.Add(10 * time.Second)
					hasSaved = s.puts("also/deep/saved", time.Time{})
				}
			}
			w.before = func(int, string) error { w.meddles(); return nil }
			ends, err := erases(table, trash, false, first, second)
			if now, _ := reaches(w.tree, v); hasSaved && now["trash/also/deep/saved"] == "" {
				t.Errorf("%s, saved at %d: it is gone: %v, %v; now %v", what, moment, ends, err, now)
			} else if hasSaved {
				kept++
			}
		}
		t.Logf("%s: kept %d times", what, kept)
	}
}

// The server answers some questions about the folder with the places out of a memory in which they are not there yet.
func TestEraseWithOldLists(t *testing.T) {
	for old := range 7 {
		v, w, table := withThings(t, withALong)
		trash, thing := trashes(t, table, "goes")
		left := old
		table.below = eraseLists{w, func(at wire.Location, l *wire.Listing) {
			if isGathering(lastOf(at.Path)) && left > 0 {
				left--
				l.Entries = slices.DeleteFunc(l.Entries, func(e wire.Entry) bool { return e.Kind == wire.Folder })
			}
		}}
		w.log = nil
		ends, err := erases(table, trash, false, thing)
		if err != nil || ends["goes"] != nil && !isWhole(ends["goes"]) {
			t.Errorf("%d old lists: %v, %v", old, ends, err)
		}
		if ends["goes"] != nil {
			comesBack(t, v, w, table, trash, "old lists")
		}
	}
}

// Two engines delete the same folder for good at the same time, or one of them puts it back, and an app saves a file in it.
func TestTwoEnginesErase(t *testing.T) {
	empty, results := made(t), map[string]int{}
	for seed := range uint64(2000) {
		random := rand.New(rand.NewPCG(seed, 3))
		v := job{before: twoDeep}.vault(t, empty)
		w := newWriter(v.Tree, -1)
		table, s := w.engine(t, v.Vault), opens(t, v, w, twoDeep)
		trash, thing := trashes(t, table, "goes")
		saves, asked, hasSaved := random.IntN(120), 0, false
		w.before = func(int, string) error {
			if asked++; asked == saves {
				w.clock = w.clock.Add(time.Hour)
				hasSaved = s.puts("goes/new", time.Time{})
			}
			return nil
		}
		turn, restores := &turns{random: random}, seed%2 == 0
		var ends, errs [2]error
		turn.both(func(me int) {
			table := w.engine(t, v.Vault)
			server := turning{writer: w, turns: turn, me: me}
			table.below, table.To = server, func(string) Writes { return server }
			if me == 1 && restores {
				ends[me] = putsBack(t, table, trash, "goes")
				return
			}
			all, err := erases(table, trash, false, thing)
			ends[me], errs[me] = all["goes"], err
		})
		w.before, w.yields = nil, nil
		now, wrong := reaches(w.tree, v)
		folder, isGone := "trash/goes", ends[0] == nil || ends[1] == nil
		if restores {
			folder, isGone = map[bool]string{true: "goes", false: "trash/goes"}[ends[1] == nil], ends[1] != nil && ends[0] == nil
		}
		results[map[bool]string{true: "gone", false: "stays"}[isGone]]++
		if errs[0] != nil || errs[1] != nil || !isGone && (now[folder+"/file"] == "" || now[folder+"/deep/file"] == "") || hasSaved && now[folder+"/new"] == "" {
			t.Errorf("seed %d: %v, %v; now %v, %q; an app has saved a file: %t", seed, ends, errs, now, wrong, hasSaved)
		}
	}
	t.Logf("%v", results)
}

// An app moves an old file over one in the folder. Only the folder around the content has a new time then, and for a long name that is its entry.
func TestEraseAfterAMoveOverAFile(t *testing.T) {
	for _, path := range []string{"goes/file", "goes/" + aLongName} {
		v, w, table := withThings(t, withALong)
		s := opens(t, v, w, withALong)
		from := s.entry("other")
		trash, thing := trashes(t, table, "goes")
		w.clock = w.clock.Add(time.Hour)
		to := s.entry(path)
		if cryptomator.IsShort(to) {
			to += "/" + cryptomator.ContentFile
		}
		delete(w.tree, to)
		w.moves(from, to)
		w.clock = w.clock.Add(time.Hour)
		ends, err := erases(table, trash, false, thing)
		if now, _ := reaches(w.tree, v); err != nil || !isWhole(ends["goes"]) || !slices.Contains(slices.Collect(maps.Values(now)), "file x") {
			t.Errorf("%s: %v, %v; now %v", path, ends, err, now)
		}
	}
}

// The answer to one of the renames is lost, the engine ends, and the server does it only while the next one is at work.
func TestEraseWithALateRename(t *testing.T) {
	empty := made(t)
	for lost := 1; lost <= 3; lost++ { // two places, and the sign that deleting begins
		whole, isOver := 0, false
		for moment := 0; !isOver; moment++ {
			v := job{before: twoDeep}.vault(t, empty)
			w := newWriter(v.Tree, -1)
			table := w.engine(t, v.Vault)
			trash, thing := trashes(t, table, "goes")
			server := losing{w, new(lost), &queue.Move{}}
			table.To = func(string) Writes { return server }
			if _, err := erases(table, trash, false, thing); err == nil {
				t.Fatal("it has not noticed")
			}
			next, asked := w.engine(t, v.Vault), 0
			isOver = true
			w.meddles = func() {
				if asked++; asked == moment+1 {
					isOver = false
					server.arrives()
				}
			}
			w.before = func(int, string) error { w.meddles(); return nil }
			ends, err := erases(next, trash, false, thing)
			if w.meddles, w.before = nil, nil; err != nil {
				t.Errorf("rename %d, late at %d: %v, %v", lost, moment, ends, err)
			} else if isWhole(ends["goes"]) {
				whole++
				comesBack(t, v, w, next, trash, "a late rename")
			}
		}
		t.Logf("rename %d: whole %d times", lost, whole)
	}
}

// An erase ends anywhere, for example because somebody has cancelled it, and then somebody asks what has become of it. As long as nothing is gone, the folder can be
// put back. The same answer after that would be wrong, and also another engine does not put back what is left then.
func TestAskAfterAnErase(t *testing.T) {
	empty, whole := made(t), 0
	for stop := 0; ; stop++ {
		v := job{before: twoDeep}.vault(t, empty)
		w := newWriter(v.Tree, -1)
		table := w.engine(t, v.Vault)
		trash, thing := trashes(t, table, "goes")
		w.changes, w.stop, w.log = 0, stop, nil
		_, _ = erases(table, trash, false, thing)
		if !w.hasEnded {
			break
		}
		w.stop, w.hasEnded = -1, false
		next := w.engine(t, v.Vault)
		isGoing := strings.Contains(strings.Join(w.log, "\n"), "/"+goingPlaces)
		ends, err := erases(next, trash, true, thing)
		if why := ends["goes"]; err != nil || isWhole(why) == isGoing {
			t.Errorf("ended at %d, and deleting has begun %t: %v, %v", stop, isGoing, ends, err)
		} else if !isGoing {
			whole++
			comesBack(t, v, w, next, trash, "ended")
		} else if all := slices.Collect(maps.Keys(w.tree)); slices.ContainsFunc(all, func(path string) bool { return strings.HasPrefix(lastOf(path), goingPlaces) }) {
			if err := putsBack(t, next, trash, "goes"); err == nil {
				t.Errorf("ended at %d: a part of it can be gone, and it is put back", stop)
			}
		}
	}
	t.Logf("whole %d times", whole)
}

// An app has made an entry with the id of a folder in the trash. While filebridge searches the vault for such entries, that one gets another name or another place.
func TestEraseWhileAnEntryMoves(t *testing.T) {
	things, empty := maps.Clone(twoDeep), made(t)
	things["x"], things["y"] = "folder", "folder"
	for _, to := range []string{"x/holiday", "y/twin"} {
		runs := 0
		for first := 20; first < 40; first += 2 {
			for second := first + 1; second < first+30; second++ {
				v := job{before: things}.vault(t, empty)
				w := newWriter(v.Tree, -1)
				table, s := w.engine(t, v.Vault), opens(t, v, w, things)
				trash, thing := trashes(t, table, "goes")
				asked := 0
				w.meddles = func() {
					if asked++; asked == first && s.has("goes") {
						s.twins("goes", "x/twin")
					} else if from := s.entry("x/twin"); asked == second && w.tree[from+"/"+cryptomator.DirFile] != nil {
						w.moves(from, s.entry(to))
					}
				}
				w.before = func(int, string) error { w.meddles(); return nil }
				ends, err := erases(table, trash, false, thing)
				runs++
				if now, wrong := reaches(w.tree, v); (now["x/twin"] != "" || now[to] != "") && now["x/twin/file"] == "" && now[to+"/file"] == "" {
					t.Errorf("made at %d, and %s at %d: %v, %v; now %v, %q", first, to, second, ends, err, now, wrong)
				}
			}
		}
		t.Logf("%s: %d runs", to, runs)
	}
}

// What comes after a deletion is known by the clock of the server. The BackupFile can have its time from this computer, and both clocks can be wrong.
func TestEraseWithOtherClocks(t *testing.T) {
	backupOf := func(w *writer, trash string) string { return trash + "/" + cryptomator.BackupFile }
	for what, one := range map[string]struct {
		does func(w *writer, s stillOpen, backup string)
		code wire.Code
	}{
		"saved a moment later": {func(w *writer, s stillOpen, backup string) {
			w.clock = w.times[backup].Add(1500 * time.Millisecond)
			s.puts("goes/new", time.Time{})
			w.clock = w.clock.Add(time.Hour)
		}, wire.CodeChanged},
		"the clock of the server was set back": {func(w *writer, s stillOpen, backup string) {
			w.clock = w.times[backup].Add(-time.Hour)
			s.puts("goes/new", time.Time{})
			w.clock = w.clock.Add(10 * time.Minute)
		}, wire.CodeCannotErase},
		"the clock of this computer is ahead": {func(w *writer, s stillOpen, backup string) {
			w.ahead = time.Hour
			w.times[backup] = w.times[backup].Add(w.ahead)
			w.clock = w.clock.Add(10 * time.Minute)
			s.puts("goes/new", time.Time{})
			w.clock = w.clock.Add(2 * time.Hour)
		}, wire.CodeChanged},
		"the clock of this computer is ahead, and nothing was saved": {func(w *writer, s stillOpen, backup string) {
			w.ahead = time.Hour
			w.times[backup] = w.times[backup].Add(w.ahead)
			w.clock = w.clock.Add(10 * time.Minute)
		}, ""},
	} {
		v, w, table := withThings(t, twoDeep)
		s := opens(t, v, w, twoDeep)
		trash, thing := trashes(t, table, "goes")
		w.clock = w.clock.Add(time.Minute)
		one.does(w, s, backupOf(w, trash))
		ends, err := erases(table, trash, false, thing)
		now, _ := reaches(w.tree, v)
		if isGone := ends["goes"] == nil; err != nil || isGone != (one.code == "") || !isGone && (!isWhole(ends["goes"]) || wire.CodeOf(ends["goes"]) != one.code || now["trash/goes/new"] == "") {
			t.Errorf("%s: %v, %v; now %v", what, ends, err, now)
		}
	}
}

// Everything in the folder is gone but its entry when the engine ends, and a program that checks the vault makes the missing place anew. So there is a folder again,
// and with it nobody may say that nothing was deleted.
func TestEraseWithOnlyTheEntryLeft(t *testing.T) {
	empty, tried := made(t), 0
	for stop := 0; ; stop++ {
		v := job{before: twoDeep}.vault(t, empty)
		w := newWriter(v.Tree, -1)
		table, s := w.engine(t, v.Vault), opens(t, v, w, twoDeep)
		trash, thing := trashes(t, table, "goes")
		w.changes, w.stop, w.log = 0, stop, nil
		_, _ = erases(table, trash, false, thing)
		if !w.hasEnded {
			break
		}
		w.stop, w.hasEnded = -1, false
		if s.has("goes") {
			continue
		}
		w.clock = w.clock.Add(time.Hour)
		s.makesPlace("goes")
		w.clock = w.clock.Add(time.Hour)
		next := w.engine(t, v.Vault)
		ends, err := erases(next, trash, false, thing)
		if tried++; err != nil {
			t.Errorf("ended at %d: %v, %v", stop, ends, err)
		} else if isWhole(ends["goes"]) {
			comesBack(t, v, w, next, trash, "only the entry")
		}
	}
	t.Logf("tried %d times", tried)
}

// beforeErase calls something before the first thing is deleted.
type beforeErase struct {
	*writer
	do func()
}

func (w beforeErase) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error {
	if slices.ContainsFunc(e.Things, func(thing queue.Erased) bool { return !isGathering(thing.Name) }) {
		w.do()
	}
	return w.writer.Erase(ctx, e, on)
}

// Two connections show one vault, and in the trash are two entries for the same folder. Somebody deletes each of them through another connection at the same time.
// If both found the entry of the other one, both would leave the files where nobody sees them.
func TestEraseThroughTwoConnections(t *testing.T) {
	v, w, table := withThings(t, twoDeep)
	s := opens(t, v, w, twoDeep)
	trash, first := trashes(t, table, "goes")
	s.twins("goes", "goes")
	other := store.Connection{ID: "c_other", Label: "Photos", Type: Type, BuildsOn: []wire.Reference{{Connection: "c_nas", Path: base}}, Options: map[string]string{Passphrase: obscure.MustObscure("open sesame")}}
	must(t, table.store.Add(other))
	table.vaultOf(other.ID).set(&opened{t: table, c: other, base: wire.Location{Connection: "c_nas", Path: base}, keys: v.Vault,
		known: map[string]*child{}, homes: map[string]string{}, asks: map[string]*asking{}, trashes: map[string]string{}})
	at := func(path string) wire.Location { return wire.Location{Connection: other.ID, Path: path} }
	next, err := table.TrashFolder(t.Context(), at(""), "2027-01-02_030405_zzzzzzzzzzzzz")
	must(t, err)
	must(t, table.Move(t.Context(), queue.Move{Item: letters("two"), Connection: other.ID, From: "goes", To: next + "/goes", Kind: wire.Folder}))
	said, hasBegun := make(chan error, 2), false
	erasesOther := func() {
		said <- table.Erase(context.Background(), queue.Erase{Folder: at(next), Operation: nameOf(next), Things: []queue.Erased{{ID: letters("second"), Name: "goes", Kind: wire.Folder}}},
			queue.Erasing{Gone: func(int64) {}, Link: func(string, string) error { return nil }, Ended: func(_ string, _ bool, err error) { said <- err }})
	}
	table.To = func(vault string) Writes {
		if vault == other.ID {
			return w
		}
		return beforeErase{w, func() {
			if !hasBegun {
				hasBegun = true
				go erasesOther()
				time.Sleep(200 * time.Millisecond) // enough for all of it, if nothing holds it up
			}
		}}
	}
	ends, err := erases(table, trash, false, first)
	if err != nil || ends["goes"] != nil || !hasBegun {
		t.Fatalf("the first one: %v, %v", ends, err)
	}
	if err := errors.Join(<-said, <-said); err != nil {
		t.Fatalf("the second one: %v", err)
	}
	if s.has("goes") || s.has("goes/deep") {
		t.Errorf("both say that it is gone for good, and its files are still there: %q", w.tree.Names(s.placeOf("goes")))
	}
}

// Something has tidied up the empty folders in DataFolder while the places were out of reach.
func TestPutBackWithoutTheEmptyFolders(t *testing.T) {
	v, w, table := withThings(t, twoDeep)
	s := opens(t, v, w, twoDeep)
	trash, thing := trashes(t, table, "goes")
	w.changes, w.stop = 0, 2*8-1 // two for the time, one for the folder, three for what was seen, and two places
	if _, err := erases(table, trash, false, thing); err == nil || s.has("goes") || s.has("goes/deep") {
		t.Fatalf("the places are not out of reach: %v", err)
	}
	w.stop, w.hasEnded = -1, false
	for _, path := range []string{"goes", "goes/deep"} {
		if half := folderOf(s.placeOf(path)); len(w.tree.Names(half)) == 0 {
			delete(w.tree, half)
		}
	}
	comesBack(t, v, w, w.engine(t, v.Vault), trash, "without the empty folders")
}
