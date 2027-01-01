package vaults

import (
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

// stillOpen is an app on another computer that still has folders open which filebridge has deleted. It knows only their places, and hears of nothing.
type stillOpen struct {
	app
	t       *testing.T
	folders map[string]cryptomator.Folder
}

func (s stillOpen) placeOf(path string) string {
	place, err := s.folders[path].Path()
	must(s.t, err)
	return place
}

// has reports whether the places of some folders are where the app knows them. If not, it gets an error.
func (s stillOpen) has(paths ...string) bool {
	return !slices.ContainsFunc(paths, func(path string) bool { _, isThere := s.w.tree[s.placeOf(path)]; return !isThere })
}

func (s stillOpen) entry(path string) string {
	entry, err := testvault.Entry(s.folders[folderOf(path)], lastOf(path))
	must(s.t, err)
	return entry
}

// puts writes a file into a folder. With a time, the file gets that one, as it does from a program that copies or moves it.
func (s stillOpen) puts(path string, at time.Time) bool {
	if !s.has(folderOf(path)) {
		return false
	}
	sealed, err := s.SealSmall([]byte("saved"))
	must(s.t, err)
	entry := s.entry(path)
	if name, _ := s.folders[folderOf(path)].Name(lastOf(path)); name.IsShort() {
		s.w.put(entry, nil)
		s.w.put(entry+"/"+cryptomator.NameFile, []byte(name.Long))
		entry += "/" + cryptomator.ContentFile
	}
	s.w.put(entry, sealed)
	if !at.IsZero() {
		s.w.times[entry] = at
	}
	return true
}

// takesOut brings a folder from there into one that nobody has deleted.
func (s stillOpen) takesOut(path string) bool {
	s.w.moves(s.entry(path), s.entry("taken out"))
	delete(s.w.tree, s.entry("taken out")+"/"+cryptomator.NameFile)
	return true
}

// makes makes a folder with another id, where there is none with this name.
func (s stillOpen) makes(path string) {
	f := s.NewFolder()
	s.folders[path] = f
	s.makesPlace(path)
	s.w.put(s.entry(path), nil)
	s.w.put(s.entry(path)+"/"+cryptomator.DirFile, []byte(f.ID()))
}

func (s stillOpen) makesPlace(path string) {
	backup, err := s.folders[path].Backup()
	must(s.t, err)
	s.w.put(s.placeOf(path), nil)
	s.w.put(s.placeOf(path)+"/"+cryptomator.BackupFile, backup)
}

// TestEraseBesideAnApp deletes two folders for good while an app on another computer still has them open and does one thing at any moment, and our engine ends at
// any request. Then the next one goes on, or the folders are put back. Nothing that the app has done is lost, and a folder that stays is whole, and comes back.
func TestEraseBesideAnApp(t *testing.T) {
	ctx, empty := t.Context(), made(t)
	long := strings.Repeat("a long name ", 15)
	things := map[string]string{"stays": "folder", "stays/old": "file s", "goes": "folder", "goes/file": "file a", "goes/deep": "folder", "goes/deep/file": "file b",
		"goes/" + long: "folder", "goes/" + long + "/file": "file c", "also": "folder", "also/file": "file d", "goes/held": "folder", "goes/held/file": "file e"}
	old := written.Add(-1000 * time.Hour)
	for what, one := range map[string]struct {
		does func(s stillOpen) bool
		want string // what has to be somewhere afterwards, under a name
	}{
		"saves a file":       {func(s stillOpen) bool { return s.puts("goes/new", time.Time{}) }, "file saved"},
		"brings an old file": {func(s stillOpen) bool { return s.puts("goes/new", old) }, "file saved"},
		"brings an old file into the deep folder":        {func(s stillOpen) bool { return s.puts("goes/deep/new", old) }, "file saved"},
		"brings an old file with a long name there":      {func(s stillOpen) bool { return s.puts("goes/deep/"+long, old) }, "file saved"},
		"writes over a file there and keeps an old time": {func(s stillOpen) bool { return s.puts("goes/deep/file", old) }, "file saved"},
		"brings an old file into the second folder":      {func(s stillOpen) bool { return s.puts("also/new", old) }, "file saved"},
		"brings an old file into what was deleted there": {func(s stillOpen) bool { return s.puts("goes/held/new", old) }, "file saved"},
		"takes a folder out":                             {func(s stillOpen) bool { return s.has("goes", "goes/deep") && s.takesOut("goes/deep") }, "file b"},
		"takes a folder out whose place has gone":        {func(s stillOpen) bool { return s.has("goes") && !s.has("goes/deep") && s.takesOut("goes/deep") }, "file b"},
		"takes a folder with a long name out":            {func(s stillOpen) bool { return s.has("goes", "goes/"+long) && s.takesOut("goes/"+long) }, "file c"},
		"makes a folder anew": {func(s stillOpen) bool {
			if !s.has("goes", "goes/deep") {
				return false
			}
			s.drops(s.placeOf("goes/deep"))
			s.drops(s.entry("goes/deep"))
			s.makes("goes/deep")
			return s.puts("goes/deep/new", time.Time{})
		}, "file saved"},
		"makes an entry with an id that it remembers": {func(s stillOpen) bool {
			if !s.has("goes/deep") {
				return false
			}
			s.w.put(s.entry("twin"), nil)
			s.w.put(s.entry("twin")+"/"+cryptomator.DirFile, []byte(s.folders["goes/deep"].ID()))
			return true
		}, "file b"},
		"makes a place anew that is missing": {func(s stillOpen) bool {
			if s.has("goes/deep") {
				return false
			}
			s.makesPlace("goes/deep")
			return true
		}, "file s"},
	} {
		t.Run(what, func(t *testing.T) {
			done, kept, back, bad := 0, 0, 0, 0
			fails := func(format string, all ...any) {
				if bad++; bad < 4 {
					t.Errorf(format, all...)
				}
			}
			for _, restores := range []bool{false, true} {
				moments := 0
				for moment := 0; moments == 0; moment++ {
					for stop := -1; ; stop++ {
						if stop >= 0 && (31*moment+stop)%29 != 0 && stop < 400 { // each of them with some of the moments is enough
							continue
						}
						v := job{before: things}.vault(t, empty)
						w := newWriter(v.Tree, -1)
						table := w.engine(t, v.Vault)
						s := stillOpen{app{v, w}, t, map[string]cryptomator.Folder{"": v.Root()}}
						for path, is := range things {
							if is == "folder" {
								f, err := v.Folder(path)
								must(t, err)
								s.folders[path] = f
							}
						}
						deletes := func(folder, name string) (string, queue.Erased) {
							trash, err := table.TrashFolder(ctx, in(folder), operation)
							must(t, err)
							must(t, table.Move(ctx, queue.Move{Item: letters(folder, name), Connection: "c_vault", From: join(folder, name), To: trash + "/" + name, Kind: wire.Folder}))
							return trash, queue.Erased{ID: letters(name), Name: name, Kind: wire.Folder}
						}
						held, _ := deletes("goes", "held")
						trash, first := deletes("", "goes")
						_, second := deletes("", "also")
						first.Holds = []string{strings.TrimPrefix(held, "goes/")}
						w.clock = w.clock.Add(time.Hour)
						asked, isOver, hasDone := 0, true, false
						w.meddles = func() {
							if asked++; asked == moment+1 {
								isOver = false
								w.clock = w.clock.Add(time.Hour)
								hasDone = one.does(s)
								w.clock = w.clock.Add(time.Hour)
							}
						}
						w.before = func(int, string) error { w.meddles(); return nil }
						w.changes, w.stop, w.log = 0, stop, nil
						ends, err := erases(table, trash, false, first, second)
						hasEnded := w.hasEnded
						if isOver && stop < 0 {
							moments = moment
						}
						w.stop, w.hasEnded = -1, false
						next := w.engine(t, v.Vault)
						isGoing := strings.Contains(strings.Join(w.log, "\n"), "/"+goingPlaces)
						if hasEnded && (!restores || isGoing) { // the queue puts nothing back of which a part can be gone
							w.stop = 2*w.changes + moment%9 // and the next one ends too
							if ends, err = erases(next, trash, false, first, second); w.hasEnded {
								w.stop, w.hasEnded = -1, false
								next = w.engine(t, v.Vault)
								ends, err = erases(next, trash, false, first, second)
							}
							w.stop = -1
						} else if hasEnded {
							ends, err = map[string]error{"goes": queue.Whole{Err: errStopped}, "also": queue.Whole{Err: errStopped}}, nil
						}
						at := fmt.Sprintf("at %d, ended at %d, puts back %t: %v, %v", moment, stop, restores, ends, err)
						if hasDone {
							done++
						}
						if err != nil || len(ends) != 2 {
							fails("%s", at)
						}
						for name, why := range ends {
							if why == nil {
								continue
							}
							if kept++; !errors.As(why, new(queue.Whole)) {
								fails("%s: %q stays, and nobody can put it back", at, name)
							}
							entry, err := testvault.Entry(v.Root(), name)
							must(t, err)
							if w.is(trash+"/"+lastPart(entry)) == "" { // it was gone already when the engine ended
								continue
							}
							if err := next.Move(ctx, queue.Move{Item: letters("back", name), Connection: "c_vault", From: trash + "/" + name, To: name + " again", Kind: wire.Folder}); err != nil {
								fails("%s: %q does not come back: %v\nlog %s", at, name, err, strings.Join(w.log, "\n"))
							} else {
								back++
							}
						}
						if now, _ := reaches(w.tree, v); now["goes again"] != "" && now["trash/held"] != "" {
							must(t, next.Move(ctx, queue.Move{Item: letters("back", "held"), Connection: "c_vault", From: "goes again/" + strings.TrimPrefix(held, "goes/") + "/held", To: "goes again/held", Kind: wire.Folder}))
						}
						next.Tidy(ctx, in(held))
						next.Tidy(ctx, in(trash))
						now, wrong := reaches(w.tree, v)
						has := slices.Collect(maps.Values(now))
						wants := []string{"file s"}
						if hasDone {
							wants = append(wants, one.want)
						}
						if now["goes again"] != "" {
							for _, path := range []string{"goes/file", "goes/deep/file", "goes/" + long + "/file", "goes/held/file"} {
								if !(hasDone && what == "makes a folder anew" && path == "goes/deep/file") && !(strings.HasPrefix(what, "writes over") && hasDone && path == "goes/deep/file") {
									wants = append(wants, things[path])
								}
							}
						}
						for _, want := range wants {
							if !slices.Contains(has, want) {
								fails("%s: %q is gone, %v\nlog %s", at, want, now, strings.Join(w.log, "\n"))
							}
						}
						if what == "makes an entry with an id that it remembers" { // and this is what the app does to the vault
							wrong = slices.DeleteFunc(wrong, func(what string) bool { return strings.HasSuffix(what, "are one folder") })
						}
						if len(wrong) > 0 {
							fails("%s: %q, %v\nlog %s", at, wrong, now, strings.Join(w.log, "\n"))
						}
						if all := slices.Collect(maps.Values(ends)); err == nil && !slices.ContainsFunc(all, func(err error) bool { return err != nil }) {
							for path := range w.tree {
								if rest, isIn := strings.CutPrefix(path, names.Trash+"/"); isIn && rest != steps {
									fails("%s: %s is left", at, path)
								}
							}
						}
						if !hasEnded && stop >= 0 || isOver && stop < 0 && moment > 0 {
							break
						}
					}
				}
			}
			t.Logf("the app did it %d times, %d folders stayed, and %d came back; %d are bad", done, kept, back, bad)
		})
	}
}

// TestEraseWithoutProof has an engine end while it takes folders away, and then something is not as it has to be. Nothing was deleted until then, so all of it goes
// back, and it can be put back or deleted once more.
func TestEraseWithoutProof(t *testing.T) {
	ctx := t.Context()
	things := map[string]string{"stays": "file s", "goes": "folder", "goes/file": "file a", "goes/deep": "folder", "goes/deep/file": "file b"}
	thing := queue.Erased{ID: anItem, Name: "goes", Kind: wire.Folder}
	seen := func(w *writer) (path string) {
		for one := range w.tree {
			if lastOf(one) == seenFile {
				path = one
			}
		}
		return path
	}
	for what, one := range map[string]struct {
		changes func(w *writer)
		forEver bool // whether that goes on
	}{
		"nothing says what was seen": {func(w *writer) { delete(w.tree, seen(w)) }, false},
		"only a part of it is there": {func(w *writer) { w.tree[seen(w)] = w.tree[seen(w)][:60] }, false},
		"its last line is missing": {func(w *writer) {
			lines := strings.SplitAfter(string(w.tree[seen(w)]), "\n")
			w.tree[seen(w)] = []byte(strings.Join(lines[:len(lines)-2], ""))
		}, false},
		"another version has written it": {func(w *writer) {
			w.tree[seen(w)] = []byte(strings.Replace(string(w.tree[seen(w)]), seenHead, "filebridge 2", 1))
		}, false},
		"a file of somebody else is beside it": {func(w *writer) { w.tree[folderOf(seen(w))+"/notes.txt"] = []byte("x") }, true},
		"the server gives a new time with each rename": {func(w *writer) {
			w.renamed = func(path string) {
				for one := range w.tree {
					if strings.HasPrefix(one, path+"/") {
						w.times[one] = w.clock
					}
				}
			}
		}, true},
		"the server has no times": {func(w *writer) { w.noTimes = true }, true},
	} {
		t.Run(what, func(t *testing.T) {
			for _, moved := range []int{0, 1, 2} {
				v, w, table := withThings(t, things)
				trash, err := table.TrashFolder(ctx, in(""), operation)
				must(t, err)
				must(t, table.Move(ctx, queue.Move{Item: letters("goes"), Connection: "c_vault", From: "goes", To: trash + "/goes", Kind: wire.Folder}))
				isOfServer := strings.HasPrefix(what, "the server")
				if isOfServer {
					one.changes(w)
				}
				w.log, w.changes, w.stop = nil, 0, 2*(6+moved)-1 // two for the time, the folder, two for what was seen and its name, and then the places
				if _, err := erases(table, trash, false, thing); w.hasEnded == w.noTimes || (seen(w) == "") != w.noTimes {
					t.Fatalf("%d: %v\n%s", moved, err, strings.Join(w.log, "\n"))
				}
				if w.stop, w.hasEnded = -1, false; !isOfServer {
					one.changes(w)
				}
				next := w.engine(t, v.Vault)
				ends, err := erases(next, trash, false, thing)
				isProven := moved == 0 && slices.Contains([]string{"nothing says what was seen"}, what) // that was before anything has moved
				if err != nil || (ends["goes"] == nil) != isProven || !isProven && !errors.As(ends["goes"], new(queue.Whole)) {
					t.Errorf("%d: %v, %v\n%s", moved, ends, err, strings.Join(w.log, "\n"))
				}
				if isProven {
					continue
				}
				if !one.forEver {
					ends, err := erases(next, trash, false, thing)
					if err != nil || ends["goes"] != nil {
						t.Errorf("%d, once more: %v, %v", moved, ends, err)
					}
					continue
				}
				must(t, next.Move(ctx, queue.Move{Item: letters("back"), Connection: "c_vault", From: trash + "/goes", To: "goes", Kind: wire.Folder}))
				if now, wrong := reaches(w.tree, v); !maps.Equal(now, things) || len(wrong) > 0 && what != "a file of somebody else is beside it" {
					t.Errorf("%d: put back, it is %v, %q", moved, now, wrong)
				}
				if what == "a file of somebody else is beside it" && len(w.tree.Names(folderOf(seen(w)))) != 2 {
					t.Errorf("%d: the file of somebody else is gone", moved)
				}
			}
		})
	}
}

// TestEraseWhereRenamesAreRefused has a server that refuses one of the renames of an erase. Then nothing was deleted, and the folder can be put back.
func TestEraseWhereRenamesAreRefused(t *testing.T) {
	ctx := t.Context()
	things := map[string]string{"stays": "file s", "goes": "folder", "goes/file": "file a", "goes/deep": "folder", "goes/deep/file": "file b"}
	for _, alsoBack := range []bool{false, true} {
		for refused := range 3 {
			v, w, table := withThings(t, things)
			trash, err := table.TrashFolder(ctx, in(""), operation)
			must(t, err)
			must(t, table.Move(ctx, queue.Move{Item: letters("goes"), Connection: "c_vault", From: "goes", To: trash + "/goes", Kind: wire.Folder}))
			count, refuses := 0, false
			table.To = func(string) Writes {
				return lateWriter{w, func(m queue.Move) {
					count++
					w.renames = count == refused+1 || alsoBack && count > refused+1 && refuses
					refuses = refuses || w.renames
				}}
			}
			ends, err := erases(table, trash, false, queue.Erased{ID: anItem, Name: "goes", Kind: wire.Folder})
			if err != nil || !refuses || !errors.As(ends["goes"], new(queue.Whole)) {
				t.Errorf("refused %d: %v, %v", refused, ends, err)
			}
			w.renames = false
			next := w.engine(t, v.Vault)
			must(t, next.Move(ctx, queue.Move{Item: letters("back"), Connection: "c_vault", From: trash + "/goes", To: "goes", Kind: wire.Folder}))
			next.Tidy(ctx, in(trash))
			if now, wrong := reaches(w.tree, v); !maps.Equal(now, things) || len(wrong) > 0 {
				t.Errorf("refused %d, and back %t: put back, it is %v, %q", refused, alsoBack, now, wrong)
			}
		}
	}
}

// TestEraseOfTwoThatShareAFolder has two deleted folders with an entry for the same one in each, as an app makes it that has remembered an id. While both are on
// their way, something turns up that leads to the first one, or its last rename is refused. So that stays, and the shared folder with it.
func TestEraseOfTwoThatShareAFolder(t *testing.T) {
	ctx := t.Context()
	for _, isRefused := range []bool{false, true} {
		v, w, table := withThings(t, map[string]string{"goes": "folder", "goes/deep": "folder", "goes/deep/file": "file a", "also": "folder", "also/file": "file b"})
		ids := map[string]cryptomator.Folder{}
		for _, path := range []string{"goes", "goes/deep", "also"} {
			f, err := v.Folder(path)
			must(t, err)
			ids[path] = f
		}
		leads := func(in cryptomator.Folder, to string) {
			entry, err := testvault.Entry(in, "twin")
			must(t, err)
			w.tree[entry], w.tree[entry+"/"+cryptomator.DirFile] = nil, []byte(ids[to].ID())
		}
		leads(ids["also"], "goes/deep")
		trash, err := table.TrashFolder(ctx, in(""), operation)
		must(t, err)
		var gone []queue.Erased
		for _, name := range []string{"goes", "also"} {
			must(t, table.Move(ctx, queue.Move{Item: letters(name), Connection: "c_vault", From: name, To: trash + "/" + name, Kind: wire.Folder}))
			gone = append(gone, queue.Erased{ID: letters(name), Name: name, Kind: wire.Folder})
		}
		also, err := ids["also"].Path()
		must(t, err)
		hasCome := false
		table.To = func(string) Writes {
			return lateWriter{w, func(m queue.Move) {
				switch {
				case strings.HasSuffix(m.From, also) && !isRefused:
					leads(v.Root(), "goes")
					hasCome = true
				case strings.Contains(m.To, goingPlaces) && isRefused:
					w.renames, hasCome = !hasCome, true
				default:
					w.renames = false
				}
			}}
		}
		ends, err := erases(table, trash, false, gone...)
		if err != nil || !hasCome || !errors.As(ends["goes"], new(queue.Whole)) {
			t.Fatalf("refused %t: %v, %v", isRefused, ends, err)
		}
		w.renames = false
		must(t, table.Move(ctx, queue.Move{Item: letters("back"), Connection: "c_vault", From: trash + "/goes", To: "back", Kind: wire.Folder}))
		if now, _ := reaches(w.tree, v); now["back/deep/file"] != "file a" && now["twin/deep/file"] != "file a" {
			t.Errorf("refused %t: the folder that both have is gone: %v\n%v", isRefused, now, ends)
		}
	}
}

// What an earlier version has brought out of reach has another name, and nobody knows what was in it. So nothing of it goes.
//
// Nobody brings it back either, also if only a folder in the thing has gone, so nobody says that the thing is whole. The answer says where that is.
func TestEraseAfterAnOlderVersion(t *testing.T) {
	for _, path := range []string{"goes", "goes/deep"} {
		v, w, table := withThings(t, twoDeep)
		folder, err := v.Folder(path)
		must(t, err)
		place, err := folder.Path()
		must(t, err)
		trash, thing := trashes(t, table, "goes")
		w.moves(place, trash+"/place-"+letters(folder.ID()))
		before := maps.Clone(w.tree)
		ends, err := erases(table, trash, false, thing)
		if why := ends["goes"]; err != nil || wire.CodeOf(why) != wire.CodeChanged || isWhole(why) || !strings.Contains(why.Error(), trash) {
			t.Errorf("%s: it ends with %v, %v", path, ends, err)
		}
		if !maps.EqualFunc(before, w.tree, func(a, b []byte) bool { return string(a) == string(b) }) {
			t.Errorf("%s: the server has changed", path)
		}
	}
}
