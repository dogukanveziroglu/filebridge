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

// app is a program on another computer that changes the same vault. Each of its steps is done at once, as others see it who look in between.
type app struct {
	*testvault.Vault
	w *writer
}

// sees returns what it shows, without what is not complete.
func (a app) sees() map[string]string {
	all, _ := reaches(a.w.tree, a.Vault)
	return all
}

// renames gives a thing a short name. It does nothing if the thing is not there, or something has the name.
func (a app) renames(from, to string) bool {
	now := a.sees()
	if _, isThere := now[from]; !isThere || now[to] != "" || folderOf(to) != "" && now[folderOf(to)] != "folder" {
		return false
	}
	entry := func(path string) string {
		in, err := a.Folder(folderOf(path))
		if err == nil {
			var entry string
			if entry, err = testvault.Entry(in, lastOf(path)); err == nil {
				return entry
			}
		}
		panic(err)
	}
	old, goal := entry(from), entry(to)
	if content := a.w.tree[old+"/"+cryptomator.ContentFile]; content != nil {
		a.drops(old)
		a.w.put(goal, content)
		return true
	}
	a.w.moves(old, goal)
	delete(a.w.tree, goal+"/"+cryptomator.NameFile)
	return true
}

func (a app) drops(path string) {
	maps.DeleteFunc(a.w.tree, func(one string, _ []byte) bool { return one == path || strings.HasPrefix(one, path+"/") })
}

// saves writes a file in a folder that is there.
func (a app) saves(path, content string) bool {
	now := a.sees()
	if folder := folderOf(path); folder != "" && now[folder] != "folder" || now[path] != "" && !strings.HasPrefix(now[path], "file ") {
		return false
	}
	return a.Put(path, content) == nil
}

// makes makes a folder with something in it, where nothing has the name.
func (a app) makes(path string) bool {
	now := a.sees()
	if folder := folderOf(path); now[path] != "" || folder != "" && now[folder] != "folder" {
		return false
	}
	return a.Put(path+"/made", "made") == nil
}

// reaches is what somebody finds in a vault and in its trash, and what nobody can open. In the trash, a path begins with that of the operation.
func reaches(tr testvault.Tree, v *testvault.Vault) (all map[string]string, wrong []string) {
	all = map[string]string{}
	times := map[string]string{} // the path of each folder, by its id
	var read func(f cryptomator.Folder, place, above string)
	read = func(f cryptomator.Folder, place, above string) {
		for _, stored := range tr.Names(place) {
			entry := place + "/" + stored
			if stored == cryptomator.BackupFile || names.IsTemporary(stored) {
				continue
			}
			inside, content := slices.DeleteFunc(tr.Names(entry), names.IsTemporary), tr[entry]
			name, err := f.Open(stored, tr[entry+"/"+cryptomator.NameFile])
			if err != nil {
				wrong = append(wrong, fmt.Sprintf("%s: %v", entry, err))
				continue
			}
			path, kind := above+name.Name, cryptomator.File
			if content == nil {
				if onlyName(inside) {
					wrong = append(wrong, fmt.Sprintf("only the name of %q", path))
					continue
				} else if kind, err = cryptomator.KindOf(inside); err != nil {
					wrong = append(wrong, fmt.Sprintf("%q: %v", path, err))
					continue
				}
				content = tr[entry+"/"+cryptomator.ContentFile]
			}
			switch kind {
			case cryptomator.Directory:
				in, err := v.Vault.Folder(tr[entry+"/"+cryptomator.DirFile])
				if err != nil {
					wrong = append(wrong, fmt.Sprintf("%q: %v", path, err))
					continue
				}
				if all[path] = "folder"; times[in.ID()] != "" {
					wrong = append(wrong, fmt.Sprintf("%q and %q are one folder", path, times[in.ID()]))
					continue
				}
				times[in.ID()] = path
				inner, _ := in.Path()
				if _, isThere := tr[inner]; !isThere {
					wrong = append(wrong, fmt.Sprintf("%q leads nowhere", path))
				}
				read(in, inner, path+"/")
			case cryptomator.Link:
				content = tr[entry+"/"+cryptomator.LinkFile]
				fallthrough
			default:
				plain, err := v.OpenSmall(content)
				if err != nil {
					wrong = append(wrong, fmt.Sprintf("%q: %v", path, err))
				}
				all[path] = map[bool]string{true: "link to ", false: "file "}[kind == cryptomator.Link] + string(plain)
			}
		}
	}
	root, _ := v.Root().Path()
	read(v.Root(), root, "")
	for _, op := range tr.Names(names.Trash) {
		place := names.Trash + "/" + op
		things := slices.DeleteFunc(tr.Names(place), func(name string) bool { return name == cryptomator.BackupFile || names.IsTemporary(name) })
		if op == steps || len(things) == 0 {
			continue
		}
		f, err := v.FolderOf(tr[place+"/"+cryptomator.BackupFile])
		if err != nil {
			wrong = append(wrong, fmt.Sprintf("nobody can open the names in the trash: %v, %q", err, things))
			continue
		}
		read(f, place, "trash/")
	}
	return all, wrong
}

// TestAnotherProgramAtAnyMoment has an app on another computer that does one thing at any moment of each step of ours, with the same things, the folders around them
// or the name that one is about to get. After an error, the queue tries again. Whatever it says in the end, every content that nobody has deleted is there
// once, in the vault or in the trash, under a name that somebody can open.
//
// In the second part our engine ends at any moment instead, the app does its thing then, and the next engine goes on. In the third one it does both: the app does
// its thing, and some requests later our engine ends. In the last one only one question or request has no answer then.
func TestAnotherProgramAtAnyMoment(t *testing.T) {
	t.Run("at the same time", func(t *testing.T) { meddles(t, false, -1, "") })
	t.Run("before the next engine", func(t *testing.T) { meddles(t, true, -1, "") })
	t.Run("at the same time, and our engine ends", func(t *testing.T) {
		for later := range 8 {
			meddles(t, false, later, "")
		}
	})
	for i, lost := range []string{"request", "answer"} {
		t.Run("at the same time, and then one "+lost+" is lost", func(t *testing.T) {
			for later := i; later < 8; later += 2 { // half of them for each are enough
				meddles(t, false, later, lost)
			}
		})
	}
}

func meddles(t *testing.T, ends bool, later int, lost string) {
	ctx, empty := t.Context(), made(t)
	common := []string{"in", "to", "to/beside"}
	runs, results := 0, map[bool]int{}
	for _, j := range theJobs() {
		var things, goals []string // the ones that the step is about
		for path := range j.before {
			if !slices.Contains(common, path) && j.before[folderOf(folderOf(path))] == "" {
				things = append(things, path)
			}
		}
		for path := range j.after {
			if j.before[path] == "" && j.after[folderOf(folderOf(path))] == "" {
				goals = append(goals, path)
			}
		}
		slices.Sort(things)
		does := map[string]func(a app) bool{}
		for _, folder := range []string{"in", "to"} {
			does["renames "+folder] = func(a app) bool { return a.renames(folder, "renamed") }
			does["makes another "+folder] = func(a app) bool {
				if !a.renames(folder, "renamed") {
					return false
				}
				_, err := a.Folder(folder)
				return err == nil
			}
		}
		for i, path := range things {
			does[fmt.Sprint("renames thing ", i)] = func(a app) bool { return a.renames(path, folderOf(path)+"/by the app") }
			does[fmt.Sprint("moves thing ", i)] = func(a app) bool { return a.renames(path, "by the app") }
			if strings.HasPrefix(j.before[path], "file ") {
				does[fmt.Sprint("saves thing ", i)] = func(a app) bool { return a.sees()[path] != "" && a.saves(path, "saved") }
			}
		}
		for i, path := range things {
			does[fmt.Sprint("takes the old name ", i)] = func(a app) bool { return a.sees()[path] == "" && a.saves(path, "taken") }
			does[fmt.Sprint("makes a folder with the old name ", i)] = func(a app) bool { return a.makes(path) }
		}
		for i, path := range goals {
			does[fmt.Sprint("takes goal ", i)] = func(a app) bool { return a.sees()[path] == "" && a.saves(path, "taken") }
			does[fmt.Sprint("makes a folder with goal ", i)] = func(a app) bool { return a.makes(path) }
		}
		for _, what := range slices.Sorted(maps.Keys(does)) {
			for moment := 0; ; moment++ {
				v := j.vault(t, empty)
				w := newWriter(v.Tree, -1)
				w.source = "new"
				table, asked, isOver, hasDone := w.engine(t, v.Vault), 0, true, false
				other, left := app{v, w}, -1
				if ends {
					w.stop = moment
				} else {
					w.meddles = func() {
						if asked++; asked == moment+1 {
							if isOver, hasDone = false, does[what](other); hasDone && later >= 0 && lost == "" {
								w.stop = 2*w.changes + later
							} else if hasDone && later >= 0 {
								left = later
							}
						}
					}
					loses := func() bool {
						left--
						return left == -1
					}
					w.loses = func() (isLost, isSent bool) { return loses(), lost == "answer" }
					w.before = func(int, string) error {
						if w.meddles(); loses() {
							return errLine
						}
						return nil
					}
				}
				err := j.do(table, false)
				if w.hasEnded && ends {
					isOver, hasDone = false, does[what](other)
				}
				next := func() {
					if !w.hasEnded {
						return
					}
					w.stop, w.hasEnded = -1, false
					next := w.engine(t, v.Vault)
					if r, known := receipts[table.store]; known {
						receipts[next.store] = r
					}
					table, err = next, errEnded // also if it was only tidying: nobody has written down that all is well
				}
				next()
				for range 3 {
					if err == nil || errors.Is(err, queue.ErrExists) {
						break
					}
					err = j.do(table, true)
					next()
				}
				if isOver {
					break
				} else if !hasDone { // what it wanted to change was not there
					continue
				}
				if err != nil && (strings.HasPrefix(j.what, "a copy") || strings.HasPrefix(j.what, "a replacement")) {
					_ = table.Discard(context.WithoutCancel(ctx), queue.Upload{Item: anItem, Target: in(j.target())})
				}
				next()
				for _, op := range w.tree.Names(names.Trash) { // as the queue does it when nothing of a step is in the trash
					if op != steps {
						table.Tidy(context.WithoutCancel(ctx), in(names.Trash+"/"+op))
					}
				}
				runs++
				results[err == nil]++
				at := fmt.Sprintf("%s, and an app %s at %d: %v", j.what, what, moment, err)
				now, wrong := reaches(w.tree, v)
				count := map[string]int{}
				for _, is := range now {
					count[is]++
				}
				want := map[string]int{}
				for _, is := range j.before {
					want[is]++
				}
				if strings.HasPrefix(what, "saves") {
					want["file saved"] = 1
				} else if strings.HasPrefix(what, "takes") {
					want["file taken"] = 1
				} else if strings.HasPrefix(what, "makes a folder") {
					want["file made"] = 1
				}
				for is, n := range want {
					if is != "folder" && count[is] != n && !(strings.HasPrefix(what, "saves") && is != "file saved") {
						t.Errorf("%s: %q is there %d times", at, is, count[is])
					}
				}
				if ends || later >= 0 { // nobody finds an entry with only a name again once the folder around it has another name
					wrong = slices.DeleteFunc(wrong, func(what string) bool {
						return strings.HasPrefix(what, "only the name of ") && !strings.Contains(what, `"trash/`)
					})
				}
				if len(wrong) > 0 {
					t.Errorf("%s: %q", at, wrong)
				}
				if shops := w.tree.Names(names.Trash + "/" + steps); len(shops) > 0 && !ends && later < 0 {
					t.Errorf("%s: %q is left of what was prepared", at, shops)
				}
				if len(wrong) > 0 {
					t.Logf("now %v\nlog %s", now, strings.Join(w.log, "\n"))
				}
			}
		}
	}
	t.Logf("%d runs, and %d of them have ended well", runs, results[true])
}

// target is the name that the upload of a job gets.
func (j job) target() string {
	if strings.HasSuffix(j.what, "long") {
		return "in/" + strings.Repeat("a long name ", 15)
	}
	return "in/name"
}

// TestEraseWhileAnAppSaves deletes a folder for good while an app on another computer still has it open. That knows only the places of the folders, and its
// user gets no error for what is saved there. Once something was saved, it is not deleted, also if our engine ends afterwards and the next one goes on.
func TestEraseWhileAnAppSaves(t *testing.T) {
	ctx, empty := t.Context(), made(t)
	long := strings.Repeat("a long name ", 15)
	things := map[string]string{"stays": "file s", "goes": "folder", "goes/file": "file a", "goes/" + long + "2": "file c", "goes/deep": "folder", "goes/deep/file": "file b"}
	for _, path := range []string{"goes/new", "goes/" + long, "goes/file", "goes/" + long + "2", "goes/deep/new", "goes/deep/" + long, "goes/deep/file", "goes/deep/foreign"} {
		saved, moments := 0, 0
		for moment := 0; moments == 0; moment++ {
			for stop := -1; ; stop++ {
				v := job{before: things}.vault(t, empty)
				w := newWriter(v.Tree, -1)
				table := w.engine(t, v.Vault)
				folder, err := v.Folder(folderOf(path))
				must(t, err)
				trash, err := table.TrashFolder(ctx, in(""), operation)
				must(t, err)
				must(t, table.Move(ctx, queue.Move{Item: letters("goes"), Connection: "c_vault", From: "goes", To: trash + "/goes", Kind: wire.Folder}))
				asked, isOver, hasSaved := 0, true, false
				w.meddles = func() {
					if asked++; asked != moment+1 {
						return
					}
					isOver = false
					if place, _ := folder.Path(); w.tree.Names(place) == nil {
						return
					}
					hasSaved = true
					entry, err := testvault.Entry(folder, lastOf(path))
					must(t, err)
					content, err := v.SealSmall([]byte("saved"))
					must(t, err)
					w.clock = w.clock.Add(time.Hour)
					if lastOf(path) == "foreign" { // as a sync program names another version
						entry = strings.TrimSuffix(entry, ".c9r") + " (Created by Alice).c9r"
					}
					if name, _ := folder.Name(lastOf(path)); name.IsShort() {
						w.put(entry, nil)
						w.put(entry+"/"+cryptomator.NameFile, []byte(name.Long))
						entry += "/" + cryptomator.ContentFile
					}
					w.put(entry, content)
				}
				w.before = func(int, string) error { w.meddles(); return nil }
				w.changes, w.stop, w.log = 0, stop, nil
				thing := queue.Erased{ID: anItem, Name: "goes", Kind: wire.Folder}
				ends, err := erases(table, trash, false, thing)
				hasEnded := w.hasEnded
				if hasEnded {
					w.stop, w.hasEnded = -1, false
					ends, err = erases(w.engine(t, v.Vault), trash, false, thing)
				}
				if isOver && stop < 0 {
					moments = moment
				}
				if hasSaved {
					saved++
					at := fmt.Sprintf("%s, saved at %d, ended at %d: %v, %v", strings.ReplaceAll(path, long, "LONG"), moment, stop, ends, err)
					now, wrong := reaches(w.tree, v)
					isSaved := slices.Contains(slices.Collect(maps.Values(now)), "file saved")
					if !isSaved {
						t.Errorf("%s: what the app has saved is gone\nlog %s", at, strings.Join(w.log, "\n"))
					} else if len(wrong) > 0 {
						t.Errorf("%s: %q, %v", at, wrong, now)
					}
				}
				if !hasEnded && stop >= 0 || isOver {
					break
				}
			}
		}
		t.Logf("%s: saved %d times at %d moments", strings.ReplaceAll(path, long, "LONG"), saved, moments)
	}
}
