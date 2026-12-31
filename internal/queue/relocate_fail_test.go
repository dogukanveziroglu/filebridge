package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// tryAgain does that and waits for the end.
func (b *bench) tryAgain(id string) wire.Transfer {
	b.t.Helper()
	if _, err := b.Retry(b.t.Context(), id); err != nil {
		b.t.Fatal(err)
	}
	return b.finish(id)
}

// restoreAll brings everything back that is in the trash.
func (b *bench) restoreAll() wire.Transfer {
	b.t.Helper()
	var ids []string
	for _, e := range b.trash("") {
		ids = append(ids, e.ID)
	}
	back, err := b.RestoreTrash(b.t.Context(), ids)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.finish(back.ID)
}

// What the service refuses to delete stays at the old place, and another try goes on with that. Whatever was deleted there
// meanwhile keeps its own place in the trash.
func TestStoreTryAgain(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		v.kept["b/photos/a.jpg"] = true
		tr := b.finish(b.remove(at(there, "b/photos")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeRemoteDenied || it.Attempts != 1 {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		first := b.entry("b/photos")
		b.wantNoRest("after the first try")

		b.files.set(func() { v.put("b/photos/new.jpg", "new") })
		b.finish(b.remove(at(there, "b/photos/new.jpg")).ID)
		later := b.entry("b/photos/new.jpg")
		b.files.set(func() { delete(v.kept, "b/photos/a.jpg") })
		copies := b.files.count("copy")
		if tr = b.tryAgain(tr.ID); tr.Files.Done != 1 || b.files.count("copy") != copies {
			t.Errorf("got %+v, %q", tr.Files, b.problems(tr.ID))
		}
		if e := b.entry("b/photos"); e.ID != first.ID || e.Place != first.Place || e.Problem != nil {
			t.Errorf("got %+v, want %+v", e, first)
		}
		if e := b.entry("b/photos/new.jpg"); e.Place != later.Place {
			t.Errorf("what was deleted later is at %q in the list, and at %q in the bucket", e.Place, later.Place)
		}
		if back := b.restoreAll(); back.Files.Done != 2 {
			t.Errorf("got %q", b.problems(back.ID))
		}
		want := before
		if way == wire.WayCopy { // the trash in the old folder has its name
			want = movedIn(before, "b/photos", "b/photos (2)")
		}
		want["b/photos/new.jpg"] = "new"
		b.wantAll(there, want)
		b.wantNoRest("back")
	})
}

// The same for a way back that is finished later: it has the name that was free then.
func TestStoreTryBackAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		before := album(v)
		deleted := b.finish(b.remove(at(there, "b/photos")).ID)
		place := b.entry("b/photos").Place
		b.files.set(func() { v.put("b/photos/new.jpg", "new"); v.kept[place+"/a.jpg"] = true })
		back := b.finish(b.putBack(deleted.ID).ID)
		if it := one(t, b.items(back.ID, wire.ItemFailed)); it.Error.Code != wire.CodeRemoteDenied || it.Target.Path != "b/photos (2)" {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		if e := b.entry("b/photos"); e.Problem == nil {
			t.Errorf("got %+v", e)
		}
		b.files.set(func() { delete(v.kept, place+"/a.jpg") })
		if back = b.tryAgain(back.ID); back.Files.Done != 1 || one(t, b.items(back.ID, wire.ItemDone)).Target.Path != "b/photos (2)" {
			t.Errorf("got %+v, %+v", back, b.items(back.ID, ""))
		}
		want := movedIn(before, "b/photos", "b/photos (2)")
		want["b/photos/new.jpg"] = "new"
		b.wantAll(there, want)
		b.wantNoRest("back")
		if len(b.trash("")) != 0 {
			t.Errorf("the trash has %+v", b.trash(""))
		}
	})
}

// If all attempts fail before the originals can go, nothing is left of the copies. The next try has another name in the
// trash, because a late request can still arrive under the old one.
func TestStoreGivesUp(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		isBroken := true
		for _, name := range []string{"copy", "hide"} {
			b.files.before(name+" c_1:b/photos/c/d.jpg", func() error {
				if isBroken {
					return wire.Errorf(wire.CodeRemoteError, "it has failed")
				}
				return nil
			})
		}
		tr := b.finish(b.remove(at(there, "b/photos")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Attempts != 3 {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		if n := b.files.count("copy c_1:b/photos/c/d.jpg") + b.files.count("hide c_1:b/photos/c/d.jpg"); n != 3 {
			t.Errorf("%d attempts, want 3", n)
		}
		b.wantNoRest("given up")
		if way == wire.WayCopy {
			b.wantAll(there, before)
			if len(b.trash("")) != 0 {
				t.Errorf("the trash has %+v", b.trash(""))
			}
		} else if e := b.entry("b/photos"); e.Problem == nil && len(b.trash("")) != 1 {
			t.Errorf("got %+v", b.trash(""))
		}
		b.files.set(func() { isBroken = false })
		if tr = b.tryAgain(tr.ID); tr.Files.Done != 1 {
			t.Errorf("got %q", b.problems(tr.ID))
		}
		if e := b.entry("b/photos"); way == wire.WayCopy && !strings.HasSuffix(e.Place, "/photos (2)") {
			t.Errorf("got %+v", e)
		}
		b.restoreAll()
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// As long as something gets done, three errors in some hours take nothing back. If the service has not answered, that
// costs no attempt at all.
func TestStoreGoesOnWithProgress(t *testing.T) {
	for _, code := range []wire.Code{wire.CodeRemoteError, wire.CodeRemoteTimeout} {
		eachWay(t, func(b *bench, v *server, way wire.Way) {
			before, hasFailed := album(v), map[string]bool{}
			for _, name := range []string{"copy ", "remove ", "hide ", "show "} {
				b.files.before(name, func() error {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					if call := b.files.calls[len(b.files.calls)-1]; !hasFailed[call] {
						hasFailed[call] = true
						return wire.Errorf(code, "it has failed")
					}
					return nil
				})
			}
			for range 2 {
				var tr wire.Transfer
				if len(b.trash("")) == 0 {
					tr = b.finish(b.remove(at(there, "b/photos")).ID)
				} else {
					tr = b.restoreAll()
				}
				if tr.Files.Done != 1 || code == wire.CodeRemoteTimeout && one(b.t, b.items(tr.ID, wire.ItemDone)).Attempts != 0 {
					b.t.Errorf("got %+v, %q", b.items(tr.ID, ""), b.problems(tr.ID))
				}
			}
			b.wantAll(there, before)
			b.wantNoRest("back")
		})
	}
}

// But one object that the service never deletes is no progress, however often a call says how far it is.
func TestStoreEndsWithoutProgress(t *testing.T) {
	for _, code := range []wire.Code{wire.CodeRemoteError, wire.CodeRemoteDenied} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			before := album(b.bucketed(wire.WayCopy))
			reached := make(chan bool, 1)
			b.files.before("copy c_1:b/photos/f.jpg", func() error { reached <- true; time.Sleep(time.Second); return nil })
			b.files.before("take back c_1:b/pictures/f.jpg", func() error { return wire.Errorf(code, "it has failed") })
			b.files.before("take back c_1:b/pictures/c/e.jpg", func() error { return wire.Errorf(code, "it has failed") })
			tr := b.renameTo("b/photos", "pictures", "")
			<-reached
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			b.wantNoRest("without progress")
			if tr = b.get(tr.ID); len(tr.Warnings) != 1 {
				t.Errorf("got %q", tr.Warnings)
			}
			for path, text := range before {
				if b.files.servers[there].files[path] == nil || b.files.servers[there].files[path].text != text {
					t.Errorf("%q is gone", path)
				}
			}
		})
	}
}

// Nor is what the service only says that it has done. A gateway that names a marker for each file, and sets none, would
// otherwise get the same request every few seconds for ever.
func TestStoreEndsIfTheServiceLies(t *testing.T) {
	for _, isCancelled := range []bool{false, true} {
		eachWay(t, func(b *bench, v *server, way wire.Way) {
			t := b.t
			before := album(v)
			v.lies = true
			calls := 0
			b.files.before("after save c_1:b/photos", func() error {
				if calls++; calls == 1 && isCancelled {
					list, err := b.List(t.Context())
					if err != nil {
						return err
					}
					_, err = b.Cancel(t.Context(), list[0].ID)
					return err
				}
				return nil
			})
			id := b.remove(at(there, "b/photos")).ID
			time.Sleep(time.Hour)
			b.wantNoRest("given up")
			b.wantAll(there, before)
			if n := calls; n > 3*3*2+3 { // attempts, parts, and both answers; the first call has saved each part once more
				t.Errorf("cancelled %t: it was written down %d times", isCancelled, n)
			}
			if isCancelled {
				return
			}
			if it := one(t, b.items(id, wire.ItemFailed)); it.Error.Code != wire.CodeRemoteError || it.Attempts != 3 {
				t.Errorf("got %+v, %+v", it, it.Error)
			}
			b.files.set(func() { v.lies = false })
			if tr := b.tryAgain(id); tr.Files.Done != 1 {
				t.Errorf("got %q", b.problems(id))
			}
			b.restoreAll()
			b.wantAll(there, before)
			b.wantNoRest("back")
		})
	}
}

// An outage costs no attempt, and the relocation goes on where it was.
func TestStoreOutage(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		first := map[wire.Way]string{wire.WayCopy: "copy", wire.WayVersions: "hide"}[way] + " c_1:b/photos/"
		wasDown := false
		b.files.before(first+"c/d.jpg", func() error {
			b.files.set(func() {
				if !wasDown {
					wasDown, v.down = true, wire.Errorf(wire.CodeRemoteUnreachable, "no answer")
				}
			})
			return nil
		})
		tr := b.remove(at(there, "b/photos"))
		time.Sleep(20 * time.Minute)
		text := map[wire.Way]string{ // as after a pause: how far it is says whether it can still be cancelled
			wire.WayCopy:     `Copies of "b/photos" can be at "b/.filebridge-trash/op/photos" already. The originals are all there.`,
			wire.WayVersions: `"b/photos" is on its way to the trash.`,
		}[way]
		if tr = b.until(tr.ID, "waiting", isWaiting); len(tr.Warnings) != 1 || plainPath(tr.Warnings[0]) != text {
			t.Errorf("got %q, want %q", tr.Warnings, text)
		}
		b.files.set(func() { v.down = nil })
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || one(t, b.items(tr.ID, wire.ItemDone)).Attempts != 0 {
			t.Errorf("got %+v, %+v", tr, b.items(tr.ID, ""))
		}
		if n := b.files.count(first + "a.jpg"); way == wire.WayCopy && n != 1 {
			t.Errorf("a.jpg was copied %d times", n)
		}
		b.restoreAll()
		b.wantAll(there, before)
	})
}

// Copies that the service does not let go stay, but nobody waits for them, and the user knows where they are.
func TestStoreCannotTakeBack(t *testing.T) {
	for _, code := range []wire.Code{wire.CodeRemoteDenied, wire.CodeNotFound} {
		for _, what := range []string{"delete", "rename"} {
			t.Run(string(code)+" "+what, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.bucketed(wire.WayCopy)
					before, isDown := album(v), false
					reached := make(chan bool, 1)
					b.files.before("copy c_1:b/photos/f.jpg", func() error { reached <- true; time.Sleep(time.Second); return nil })
					b.files.before("take back", func() error {
						if isDown {
							return wire.Errorf(code, "it has failed")
						}
						return nil
					})
					isDown = true
					var tr wire.Transfer
					if what == "delete" {
						tr = b.remove(at(there, "b/photos"))
					} else {
						tr = b.renameTo("b/photos", "pictures", "")
					}
					<-reached
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
					if tr = b.get(tr.ID); len(tr.Warnings) != 1 || tr.Warnings[0] != `The copies of "b/photos" are being removed. The originals are all there.` {
						t.Errorf("got %q", tr.Warnings)
					}
					time.Sleep(time.Hour)
					b.wantNoRest("not taken back")
					tr = b.get(tr.ID)
					if what == "rename" {
						want := "It has failed."
						if code != wire.CodeRemoteDenied { // the first words are not those for copies that are being removed
							want = `Some copies of "b/photos" may still be at "b/pictures", because they could not be removed: it has failed; the originals are all there.`
						}
						if !slices.Equal(tr.Warnings, []string{want}) {
							t.Errorf("got %q, want %q", tr.Warnings, want)
						}
						return
					}
					e := b.entry("b/photos")
					if e.Problem == nil || e.Problem.Code != code || len(tr.Warnings) != 0 {
						t.Errorf("got %+v, %+v", e, tr.Warnings)
					}
					if tr := b.finish(b.empty().ID); tr.Files.Done != 1 {
						t.Errorf("got %q", b.problems(tr.ID))
					}
					b.wantAll(there, before)
				})
			})
		}
	}
}

// Somebody can use the new name in the last moment. A file gets another one, and somebody looks whether that is free, also
// if the engine ends in between. A folder stays where it is.
func TestStoreNameTakenInTheLastMoment(t *testing.T) {
	for _, crashes := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.bucketed(wire.WayCopy)
			want := movedIn(album(v), "b/one.txt", "b/new (2).txt")
			var points []string
			point := ""
			if crashes {
				point = "look for c_1:b/new (2).txt #1"
			}
			crashed := b.crashAt(point, &points)
			for from, to := range map[string]string{"b/one.txt": "b/new.txt", "b/photos/f.jpg": "b/pictures/f.jpg"} {
				want[to] = "theirs"
				b.files.before("copy c_1:"+from, func() error {
					b.files.set(func() { v.put(to, "theirs") })
					return nil
				})
			}
			tr := b.renameTo("b/one.txt", "new.txt", wire.KeepBoth)
			if crashes {
				<-crashed
				b.crash()
			}
			if tr = b.finish(tr.ID); tr.Files.Done != 1 || len(tr.Notes) != 1 || len(tr.Warnings) != 0 {
				t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
			}
			tr = b.finish(b.renameTo("b/photos", "pictures", wire.KeepBoth).ID)
			if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged {
				t.Errorf("got %+v", it.Error)
			}
			b.wantAll(there, want)
			b.wantNoRest("renamed")
		})
	}
}

// If the copies are gone, another try copies what is left at the old place anew.
func TestStoreWithoutItsCopies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		album(v)
		v.kept["b/photos/a.jpg"] = true
		// What is in a trash inside of the folder has its new place although the rest fails.
		b.finish(b.remove(at(there, "b/photos/f.jpg")).ID)
		tr := b.finish(b.renameTo("b/photos", "pictures", "").ID)
		b.wantNoRest("failed")
		if e := b.entry("b/pictures/f.jpg"); plainPath(e.Place) != "b/pictures/.filebridge-trash/op/f.jpg" {
			t.Errorf("got %+v", e)
		}
		if back := b.restoreAll(); back.Files.Done != 1 {
			t.Errorf("got %q", b.problems(back.ID))
		}
		b.files.set(func() {
			delete(v.kept, "b/photos/a.jpg")
			for _, name := range v.objects("b/pictures", wire.Folder) {
				delete(v.files, "b/pictures"+name)
			}
		})
		if tr = b.tryAgain(tr.ID); tr.Files.Failed != 1 || one(t, b.items(tr.ID, wire.ItemFailed)).Error.Code != wire.CodeChanged {
			t.Errorf("got %+v", b.items(tr.ID, ""))
		}
		if tr = b.tryAgain(tr.ID); tr.Files.Done != 1 {
			t.Errorf("got %q", b.problems(tr.ID))
		}
		b.wantAll(there, map[string]string{"b/pictures/a.jpg": "content of b/photos/a.jpg", "b/one.txt": "content of b/one.txt", "b/other/x": "content of b/other/x"})
		b.wantNoRest("moved")
	})
}

// A bucket can end to keep versions in the middle of a deletion. What was hidden so far stays in the list, also after the
// next tries, whatever way they go.
func TestStoreWithoutVersions(t *testing.T) {
	for _, last := range []wire.Way{wire.WayVersions, wire.WayCopy} {
		t.Run(string(last), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayVersions)
				before := album(v)
				for _, name := range []string{"c/d.jpg", "c/e.jpg"} {
					n := 0
					b.files.before("hide c_1:b/photos/"+name, func() error {
						b.files.set(func() {
							if n++; n == 1 {
								v.storing.way = wire.WayCopy
							}
						})
						return nil
					})
				}
				tr := b.finish(b.remove(at(there, "b/photos")).ID)
				if e := b.entry("b/photos"); *e.Objects != 2 || *e.Size != 50 {
					t.Errorf("got %d objects with %d bytes", *e.Objects, *e.Size)
				}
				for n := range 2 {
					if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged || len(b.trash("")) != n+1 {
						t.Errorf("got %+v, %+v", it.Error, b.trash(""))
					}
					b.files.set(func() {
						if v.storing.way = wire.WayVersions; n == 1 {
							v.storing.way = last
						}
					})
					tr = b.tryAgain(tr.ID)
				}
				if tr.Files.Done != 1 || tr.InTrash != 3 {
					t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
				}
				b.wantNoRest("deleted")
				if back := b.restoreAll(); back.Files.Done != 3 {
					t.Errorf("got %q", b.problems(back.ID))
				}
				if last == wire.WayVersions {
					b.wantAll(there, before)
				} else if got := len(b.files.servers[there].files); got != len(before) {
					t.Errorf("%d files are back, want %d", got, len(before))
				}
				b.wantNoRest("back")
			})
		})
	}
}

// Large folders in an object store do not hold up everything else.
func TestStoreHoldsUpNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		var folders []wire.Location
		for _, name := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"} {
			v.put("b/large/"+name+"/x", "x")
			folders = append(folders, at(there, "b/large/"+name))
		}
		v.put("b/small", "small")
		v.put("b/new/one", "one")
		b.files.before("copy c_1:b/large/", func() error { time.Sleep(time.Hour); return nil })
		large := b.move(at(there, "b/new"), folders...)
		time.Sleep(time.Second)
		if n := b.files.count("copy c_1:b/large/"); n != mostMoves {
			t.Errorf("%d folders are moved side by side, want %d", n, mostMoves)
		}
		began := time.Now()
		b.finish(b.renameTo("b/small", "other", "").ID)
		if d := time.Since(began); d > quietLimit/2 {
			t.Errorf("a small file has waited for %v", d)
		}
		b.finish(large.ID)
		b.wantNoRest("moved")
	})
}

// After a crash, a deletion of the engine before can still arrive, and the relocation waits for that. Nobody else does.
func TestStoreHoldsUpNobodyAfterACrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		before := album(b.bucketed(wire.WayCopy))
		var points []string
		crashed := b.crashAt("remove c_1:b/photos/b.jpg #1", &points)
		tr := b.remove(at(there, "b/photos"))
		<-crashed
		small := b.renameTo("b/one.txt", "two.txt", "")
		b.crash()
		began := time.Now()
		b.finish(small.ID)
		if d := time.Since(began); d > time.Second {
			t.Errorf("a small file has waited for %v", d)
		}
		if tr = b.get(tr.ID); tr.State == wire.TransferFinished {
			t.Error("the relocation has not waited")
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || one(t, b.items(tr.ID, wire.ItemDone)).Attempts != 0 {
			t.Errorf("got %+v", b.items(tr.ID, ""))
		}
		b.restoreAll()
		b.wantAll(there, movedIn(before, "b/one.txt", "b/two.txt"))
	})
}

// Somebody can also take things out of the trash with a move, and then the list does not have them any more.
func TestStoreMoveOutOfTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		before := album(b.bucketed(wire.WayCopy))
		b.finish(b.remove(at(there, "b/photos/c")).ID)
		b.finish(b.remove(at(there, "b/photos"), at(there, "b/one.txt")).ID)
		photos, file := b.entry("b/photos").Place, b.entry("b/one.txt").Place
		b.finish(b.move(at(there, "b/saved"), at(there, photos)).ID)
		if all := b.trash(""); len(all) != 2 || plainPath(b.entry("b/photos/c").Place) != "b/saved/photos/.filebridge-trash/op/c" {
			t.Errorf("got %+v", all)
		}
		b.finish(b.move(at(there, "b/saved"), at(there, file)).ID)
		b.restoreAll()
		if len(b.trash("")) != 0 {
			t.Errorf("got %+v", b.trash(""))
		}
		// What was deleted before has its old place in the list, as everywhere.
		b.wantAll(there, movedIn(movedIn(movedIn(before, "b/photos", "b/saved/photos"), "b/saved/photos/c", "b/photos/c"), "b/one.txt", "b/saved/one.txt"))
		b.wantNoRest("taken out")
	})
}

// What was in the trash of a folder waits until that is back, and asks the service nothing meanwhile.
func TestStoreWaitsForWhatIsAround(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		before := album(b.bucketed(wire.WayCopy))
		b.finish(b.remove(at(there, "b/photos/f.jpg")).ID)
		b.finish(b.remove(at(there, "b/photos")).ID)
		b.files.before("copy ", func() error { time.Sleep(time.Minute); return nil })
		asked := b.files.count("store ")
		b.restoreAll()
		if n := b.files.count("store ") - asked; n != 1 { // which is enough for both
			t.Errorf("the service was asked %d times, want 1", n)
		}
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// That can take hours, and thousands of things can wait for it. None of them must look for it all the time, and nobody has to wait
// much longer for them than for the folder.
func TestStoreLooksSeldomForWhatIsAround(t *testing.T) {
	const entries = 10
	for _, reason := range []string{"copies", "nested", "room"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayCopy)
				folders := []string{"d"} // the inner one goes first
				if reason == "nested" {
					folders = []string{"d/e", "d"}
				}
				v.putMany(folders[0], entries)
				before := v.everything()
				for i := range entries {
					b.finish(b.remove(at(there, fmt.Sprintf("%s/%03d", folders[0], i))).ID)
				}
				for _, folder := range folders {
					v.put(folder+"/last", "x")
					before[folder+"/last"] = "x"
					b.finish(b.remove(at(there, folder)).ID)
				}
				var ids []string
				for _, e := range b.trash("") {
					ids = append(ids, e.ID)
				}
				var other wire.Transfer
				release := b.hold("copy c_1:")
				if reason == "room" {
					v.putMany("other", 95)
					b.withRoom(100)
					other = b.renameTo("other", "new", "")
					time.Sleep(time.Second)
				}
				tr, err := b.RestoreTrash(t.Context(), ids)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second / 2) // so that nobody looks in the moment in which this test does
				count := func() uint64 {
					b.mu.Lock()
					defer b.mu.Unlock()
					return b.served
				}
				began := count()
				const minutes = 30
				time.Sleep(minutes * time.Minute)
				if n := count() - began; n > 4*minutes*entries {
					t.Errorf("there were %d steps for %d things in %d minutes", n, entries, minutes)
				}
				got := b.get(tr.ID)
				if hasRoom := got.Reason == nil; got.State == wire.TransferActive != hasRoom || hasRoom == (reason == "room") ||
					!hasRoom && !strings.HasPrefix(got.Reason.Message, `"d" waits until other large folders are done`) {
					t.Errorf("got %s, %+v", got.State, got.Reason)
				}
				if reason == "room" { // as soon as it has that, it waits for nothing
					copies := b.hold("copy c_1:.filebridge-trash/op/d")
					release()
					b.finish(other.ID)
					time.Sleep(time.Minute)
					if it := one(t, b.items(tr.ID, wire.ItemMoving)); it.Target.Path != "d" || it.Error != nil {
						t.Errorf("at work: got %+v, %+v", it, it.Error)
					}
					release = copies
				}
				release()
				time.Sleep(4 * time.Minute)
				if got := b.get(tr.ID); got.State != wire.TransferFinished || got.Files.Done != entries+int64(len(folders)) {
					t.Errorf("got %+v, %q", got, b.problems(tr.ID))
				}
				if reason == "room" {
					before = b.files.servers[there].everything()
				}
				b.wantAll(there, before)
				b.wantNoRest("back")
			})
		})
	}
}

// As soon as the originals can go, what is inside has its new place, but the folder around it is not back yet.
func TestStoreWaitsForWhatIsAroundAfterTheSeal(t *testing.T) {
	for _, end := range []string{"crash", "pause"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayCopy)
				v.put("b/photos/z/last.jpg", "the last one")
				before := album(v)
				b.finish(b.remove(at(there, "b/photos/z/last.jpg")).ID)
				b.finish(b.remove(at(there, "b/photos")).ID)
				var ids []string
				for _, e := range b.trash("") {
					ids = append(ids, e.ID)
				}
				b.files.waiting("remove c_1:")
				tr, err := b.RestoreTrash(t.Context(), ids)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(2500 * time.Millisecond) // some originals have gone
				if end == "crash" {
					b.crash()
				} else {
					for _, do := range []func(context.Context, string) (wire.Transfer, error){b.Pause, b.Resume} {
						if _, err := do(t.Context(), tr.ID); err != nil {
							t.Fatal(err)
						}
						time.Sleep(2 * time.Second)
					}
				}
				if tr = b.finish(tr.ID); tr.Files.Done != 2 || len(tr.Warnings) != 0 {
					t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
				}
				b.wantAll(there, before)
				b.wantNoRest("back")
			})
		})
	}
}

// If the folder fails then, everything of it is at both places. So what is inside must not go before the next try has ended
// that, or its copy at the old place would stay there for ever.
func TestStoreWaitsForWhatIsAroundAfterAFailure(t *testing.T) {
	for _, state := range []string{finished, active, "crashed", "erased"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayCopy)
				v.put("b/photos/z/last.jpg", "the last one")
				v.put("b/photos/z/other.jpg", "another one")
				before := album(v)
				inner := []string{"b/photos/z/last.jpg", "b/photos/z"}
				for _, path := range append(inner, "b/photos", "b/other") {
					b.finish(b.remove(at(there, path)).ID)
				}
				var ids []string
				for _, e := range b.trash("") {
					ids = append(ids, e.ID)
				}
				release := func() {}
				if state == active { // something else keeps the transfer busy
					release = b.hold("copy c_1:b/.filebridge-trash/op/other")
				}
				b.files.failing("remove c_1:b/.filebridge-trash/op/photos", 3, wire.Errorf(wire.CodeRemoteError, "500"))
				tr, err := b.RestoreTrash(t.Context(), ids)
				if err != nil {
					t.Fatal(err)
				}
				if state == "crashed" {
					b.until(tr.ID, "half back", func(tr wire.Transfer) bool { return tr.Files.Failed > 0 })
					if n := len(b.items(tr.ID, wire.ItemQueued)); n != len(inner) {
						t.Fatalf("%d things wait", n)
					}
					b.crash()
				}
				b.until(tr.ID, "stuck", func(tr wire.Transfer) bool { return tr.Files.Failed == 3 })
				for _, path := range inner {
					want := fmt.Sprintf(`%q stays in the trash until all of the folder "b/photos" around it is back; try again, and both come back one after the other`, path)
					i := slices.IndexFunc(b.items(tr.ID, wire.ItemFailed), func(it wire.TransferItem) bool { return it.Target.Path == path && it.Error.Message == want })
					if e := b.entry(path); i < 0 || e.Problem == nil || e.Problem.Message != want {
						t.Errorf("got %q, and in the trash %+v", b.problems(tr.ID), e.Problem)
					}
				}
				if state == "erased" { // then the folder cannot come back, and nothing waits for it
					b.files.failing("unlink c_1:b/.filebridge-trash/op/photos/f.jpg", 100, wire.Errorf(wire.CodeRemoteDenied, "locked"))
					b.eraseOne(b.entry("b/photos").ID)
				}
				b.files.waiting("remove c_1:b/.filebridge-trash/op/photos")
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				release()
				if tr = b.finish(tr.ID); state == "erased" {
					if all := b.trash(""); tr.Files.Done != 3 || len(all) != 1 || !all[0].Incomplete {
						t.Errorf("got %+v, %q, and in the trash %+v", tr, b.problems(tr.ID), all)
					}
					return
				}
				if tr.Files.Done != 4 || len(tr.Warnings) != 0 {
					t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
				}
				b.wantAll(there, before)
				b.wantNoRest("back")
			})
		})
	}
}

// Clients see how far the objects are, and what a pause leaves.
func TestStoreProgress(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		album(v)
		for _, name := range []string{"copy ", "remove ", "hide "} {
			b.files.waiting(name)
		}
		tr := b.remove(at(there, "b/photos"), at(there, "b/other"))
		want := wire.ObjectProgress{Phase: wire.ObjectsCopying, Total: 6, Done: 3}
		if way == wire.WayVersions {
			want.Phase = wire.ObjectsRemoving
		}
		seen := map[wire.ObjectPhase]bool{}
		for range 60 {
			time.Sleep(time.Second / 4)
			if o := b.get(tr.ID).Objects; o != nil {
				seen[o.Phase] = true
				if o.Phase == want.Phase && o.Done > o.Total {
					t.Errorf("got %+v", o)
				}
			}
		}
		if !seen[want.Phase] || !seen[wire.ObjectsRemoving] {
			t.Errorf("got %v", seen)
		}
		b.finish(tr.ID)
		if b.get(tr.ID).Objects != nil {
			t.Error("it still counts at the end")
		}

		v.put("b/more/1", "1")
		v.put("b/more/2", "2")
		v.put("b/more/3", "3")
		tr = b.remove(at(there, "b/more"))
		time.Sleep(1500 * time.Millisecond)
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		text := map[wire.Way]string{
			wire.WayCopy:     "The originals are all there.",
			wire.WayVersions: `"b/more" is on its way to the trash.`,
		}[way]
		if tr = b.get(tr.ID); len(tr.Warnings) != 1 || !strings.HasSuffix(tr.Warnings[0], text) || tr.Objects != nil {
			t.Errorf("got %q, %+v", tr.Warnings, tr.Objects)
		}
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if tr = b.get(tr.ID); len(tr.Warnings) != 0 {
			t.Errorf("got %q", tr.Warnings)
		}
		b.wantNoRest("cancelled")
	})
}

// Nobody asks a second time what the service has said once and for all.
func TestStoreRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		before := album(v)
		v.refuses = &Refused{Err: wire.Errorf(wire.CodeCannotMove, "an option is in the way"), Lasting: true}
		tr := b.finish(b.remove(at(there, "b/photos")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Message != "an option is in the way" || it.Attempts != 1 {
			t.Errorf("got %+v", it)
		}
		b.wantAll(there, before)
		b.wantNoRest("refused")

		// A file and a folder can have one name, and then nobody knows which one is meant.
		v.refuses = nil
		v.put("b/photos", "a file")
		if tr = b.finish(b.remove(at(there, "b/photos")).ID); one(t, b.items(tr.ID, wire.ItemFailed)).Error.Code != wire.CodeChanged || len(b.trash("")) != 0 {
			t.Errorf("got %+v", tr)
		}
		two := wire.NewTransfer{Operation: wire.OperationDelete, Sources: []wire.Source{{Location: at(there, "b/photos"), Kind: wire.File}, {Location: at(there, "b/photos"), Kind: wire.Folder}}}
		_, err := b.Create(t.Context(), two)
		wantCode(t, err, wire.CodeBadRequest)
		two.Sources = two.Sources[1:]
		b.finish(b.request(two).ID)
		if b.files.servers[there].files["b/photos"] == nil {
			t.Error("the file is gone too")
		}
	})
}

// If the service refuses to hide anything, nothing is in the trash, also if an earlier call was interrupted.
func TestStoreHidesNothing(t *testing.T) {
	for _, isInterrupted := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.bucketed(wire.WayVersions)
			before := album(v)
			for path := range before {
				v.kept[path] = true
			}
			if isInterrupted {
				b.files.failing("hide", 1, wire.Errorf(wire.CodeRemoteError, "it has failed"))
			}
			tr := b.finish(b.remove(at(there, "b/photos")).ID)
			if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeRemoteDenied || len(b.trash("")) != 0 {
				t.Errorf("got %+v, %+v", it.Error, b.trash(""))
			}
			b.wantAll(there, before)
			b.wantNoRest("refused")
			clear(v.kept)
			if tr = b.tryAgain(tr.ID); tr.Files.Done != 1 || tr.InTrash != 1 {
				t.Errorf("got %+v", tr)
			}
		})
	}
}

// What is behind a marker is only in the list. So its entry stays, whatever an error says.
func TestStoreKeepsWhatIsHidden(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		before := album(b.bucketed(wire.WayVersions))
		b.files.failing("hide c_1:b/photos/c/d.jpg", 9, &Refused{Err: wire.Errorf(wire.CodeCannotMove, "it says that nothing has happened"), Lasting: true})
		b.files.failing("hide c_1:b/photos/c/d.jpg", 1, wire.Errorf(wire.CodeRemoteError, "it has failed"))
		tr := b.finish(b.remove(at(there, "b/photos")).ID)
		if tr.Files.Failed != 1 || tr.InTrash != 1 {
			t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
		}
		b.restoreAll()
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// If the database cannot be written at the end, the relocation is found again as soon as it can.
func TestStoreFullDisk(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		b.mustWrite("CREATE TRIGGER full BEFORE UPDATE ON items WHEN new.state = 'done' BEGIN SELECT raise(ABORT, 'the disk is full'); END")
		tr := b.remove(at(there, "b/photos"))
		time.Sleep(10 * time.Minute)
		b.until(tr.ID, "waiting", isWaiting) // it tries again now and then
		if len(b.trash("")) != 0 {
			t.Errorf("got %+v", b.trash(""))
		}
		b.mustWrite("DROP TRIGGER full")
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || tr.InTrash != 1 {
			t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
		}
		b.restoreAll()
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// After the seal the copies can be the only ones there are, so nobody can go back any more.
func TestStoreNeverGoesBackAfterTheSeal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		album(b.bucketed(wire.WayCopy))
		for call, want := range map[string]error{"copy": nil, "remove": errStale} {
			b.files.before(call+" c_1:b/photos/a.jpg", func() error {
				err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
					u, err := scanUpload(tx.QueryRow("SELECT " + uploadColumns + " FROM uploads"))
					if err == nil {
						err = u.undo(tx)
					}
					return cmp.Or(err, errRollback)
				})
				if want == nil && !errors.Is(err, errRollback) || want != nil && !errors.Is(err, want) {
					t.Errorf("%s: got %v", call, err)
				}
				return nil
			})
		}
		b.finish(b.remove(at(there, "b/photos")).ID)
	})
}

// Whoever cancels right before the seal gets everything back. By versions, counting is the seal.
func TestStoreSealsOnlyWhatSomebodyWants(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		call := map[wire.Way]string{wire.WayCopy: "seal", wire.WayVersions: "counted"}[way]
		b.files.before(call+" c_1:b/photos", func() error {
			list, err := b.List(t.Context())
			if err == nil {
				_, err = b.Cancel(t.Context(), list[0].ID)
			}
			return err
		})
		b.remove(at(there, "b/photos"))
		time.Sleep(time.Minute)
		b.wantAll(there, before)
		if len(b.trash("")) != 0 {
			t.Errorf("got %+v", b.trash(""))
		}
		b.wantNoRest("cancelled")
	})
}

// Nobody looks at the items of a cancelled transfer, so a warning says what has stayed at both places. It is a sentence.
func TestStoreSaysWhatStaysAfterACancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		album(v)
		v.kept["b/photos/a.jpg"] = true // it is locked
		b.files.before("remove c_1:b/photos/a.jpg", func() error {
			list, err := b.List(t.Context())
			if err == nil {
				_, err = b.Cancel(t.Context(), list[0].ID)
			}
			return err
		})
		id := b.renameTo("b/photos", "pictures", "").ID
		time.Sleep(time.Hour)
		if got := b.get(id).Warnings; len(got) != 1 || !strings.HasPrefix(got[0], "All of ") || !strings.HasSuffix(got[0], ".") {
			t.Errorf("got %q", got)
		}
		b.wantNoRest("cancelled")
	})
}

// Somebody can also cancel, and take the transfer off the list, right before a step writes down that it has given up.
func TestStoreSaysWhatStaysIfSomebodyCancelsJustThen(t *testing.T) {
	for _, what := range []string{"delete", "rename", "put back"} {
		for _, isRemoved := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s removed=%t", what, isRemoved), func(t *testing.T) {
				eachWay(t, func(b *bench, v *server, way wire.Way) {
					album(v)
					v.kept["b/photos/a.jpg"] = what != "put back"
					ids, done := make(chan string, 1), make(chan error, 1)
					b.whenLogged("not all of it is gone from its old place", func() {
						id := <-ids
						_, err := b.Cancel(b.t.Context(), id)
						if err == nil && isRemoved {
							err = b.Remove(b.t.Context(), id)
						}
						done <- err
					})
					var id string
					switch what {
					case "delete":
						id = b.remove(at(there, "b/photos")).ID
					case "rename":
						id = b.renameTo("b/photos", "pictures", "").ID
					default:
						deleted := b.finish(b.remove(at(there, "b/photos")).ID)
						b.files.set(func() { v.kept["b/photos/a.jpg"], v.kept[b.entryPlace("b/photos")+"/a.jpg"] = true, true })
						id = b.putBack(deleted.ID).ID
					}
					ids <- id
					if err := <-done; err != nil {
						b.t.Fatal(err)
					}
					time.Sleep(time.Hour)
					if what != "rename" {
						if e := b.entry("b/photos"); e.Problem == nil {
							b.t.Errorf("got %+v", e)
						}
					}
					if what != "delete" && !isRemoved { // or nobody is left who could read it
						want := "All of "
						if what == "put back" && way == wire.WayVersions {
							want = "The bucket does not let this key bring "
						}
						if got := b.get(id).Warnings; len(got) != 1 || !strings.HasPrefix(got[0], want) {
							b.t.Errorf("got %q, want %q", got, want)
						}
					}
					b.wantNoRest("cancelled")
				})
			})
		}
	}
}

// Or the connection is deleted then, and with it all of its trash goes off the list. The deletion ends all the same.
func TestStoreEndsWithoutItsEntry(t *testing.T) {
	eachWay(t, func(b *bench, v *server, _ wire.Way) {
		album(v)
		v.kept["b/photos/a.jpg"] = true
		b.whenLogged("not all of it is gone from its old place", func() {
			if err := b.ForgetTrash(b.t.Context(), there); err != nil {
				b.t.Error(err)
			}
		})
		if tr := b.finish(b.remove(at(there, "b/photos")).ID); tr.Files.Failed != 1 || len(b.trash("")) != 0 {
			b.t.Errorf("got %+v, %+v", tr.Files, b.trash(""))
		}
		b.wantNoRest("without the entry")
	})
}

// whenLogged calls do as soon as there is a line with a text in the log. That comes right before a step writes the same down.
func (b *bench) whenLogged(text string, do func()) {
	b.log = slog.New(slog.NewTextHandler(lineWith{text, sync.OnceFunc(do)}, nil))
}

type lineWith struct {
	text string
	do   func()
}

func (l lineWith) Write(line []byte) (int, error) {
	if strings.Contains(string(line), l.text) {
		l.do()
	}
	return len(line), nil
}

var errRollback = errors.New("so that nothing changes")

// Two things can have one place in the list: one was copied there, and the other is only behind its marker.
func TestStoreTwoWaysAtOnePlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		before := album(v)
		v.put("b/pictures/f.jpg", "another one")
		b.files.before("store c_1:b/pictures/f.jpg", func() error {
			b.files.set(func() { v.storing.way = wire.WayVersions })
			return nil
		})
		tr := b.finish(b.remove(at(there, "b/photos/f.jpg"), at(there, "b/pictures/f.jpg")).ID)
		b.files.set(func() { v.storing.way = wire.WayCopy })
		b.finish(b.renameTo("b/photos", "pictures", "").ID)
		if tr = b.get(tr.ID); tr.InTrash != 2 {
			t.Errorf("got %+v", b.trash(""))
		}
		// Whoever takes one of them off the list could lose what only the list knows.
		erased := b.finish(b.empty().ID)
		if all := b.problems(erased.ID); len(all) != 2 || !strings.HasSuffix(all[0], "put one of them back first, and then delete it again") {
			t.Errorf("got %q", all)
		}
		if tr = b.restoreAll(); tr.Files.Done != 2 {
			t.Errorf("got %q", b.problems(tr.ID))
		}
		got := slices.Sorted(maps.Values(b.files.servers[there].everything()))
		if want := slices.Sorted(maps.Values(before)); !slices.Equal(got, append([]string{"another one"}, want...)) {
			t.Errorf("got %q", got)
		}
		b.wantNoRest("back")
	})
}

// While a file with versions is deleted for good, a part of it can be gone. If it is locked, nothing of it is, and it can
// still be put back.
func TestStoreErasesAFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayVersions)
		before := album(v)
		b.finish(b.remove(at(there, "b/one.txt")).ID)
		v.kept["b/one.txt"] = true
		b.files.waiting("unlink")
		tr := b.empty()
		time.Sleep(time.Second / 2)
		if e := b.entry("b/one.txt"); !e.Incomplete {
			t.Errorf("got %+v", e)
		}
		if tr = b.finish(tr.ID); tr.Files.Failed != 1 {
			t.Errorf("got %+v", tr)
		}
		if e := b.entry("b/one.txt"); e.Incomplete || e.Problem == nil {
			t.Errorf("got %+v", e)
		}
		b.files.set(func() { clear(v.kept) })
		b.restoreAll()
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// The rules of a bucket can delete what is in the trash, and sometimes nobody may read them.
func TestStoreUntil(t *testing.T) {
	for _, days := range []*int{nil, new(0), new(7)} {
		for _, isCancelled := range []bool{false, true} { // too late, so it gets there all the same
			eachWay(t, func(b *bench, v *server, way wire.Way) {
				album(v)
				v.days = days
				call := map[wire.Way]string{wire.WayCopy: "remove", wire.WayVersions: "hide"}[way]
				b.files.before(call+" c_1:b/one.txt", func() error {
					if list, err := b.List(b.t.Context()); err != nil || !isCancelled {
						return err
					} else if _, err = b.Cancel(b.t.Context(), list[0].ID); err != nil {
						return err
					}
					return wire.Errorf(wire.CodeRemoteError, "it has failed") // so that the next call ends it
				})
				b.remove(at(there, "b/one.txt"))
				time.Sleep(time.Hour)
				e := b.entry("b/one.txt")
				if e.UntilUnknown != (days == nil) || (e.Until != nil) != (days != nil && *days != 0) {
					b.t.Errorf("%s, cancelled %t: got %v and %v", way, isCancelled, e.Until, e.UntilUnknown)
				}
			})
		}
	}
}

// It is the same for copies of a cancelled deletion that nobody can take back.
func TestStoreUntilOfCopiesThatStay(t *testing.T) {
	for name, days := range map[string]*int{"secret": nil, "none": new(0), "a week": new(7)} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayCopy)
				album(v)
				v.days = days
				release := b.hold("copy c_1:b/photos/f.jpg")
				b.files.before("take back", func() error { return wire.Errorf(wire.CodeRemoteDenied, "it is locked") })
				tr := b.remove(at(there, "b/photos"))
				time.Sleep(time.Minute)
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				release()
				time.Sleep(time.Hour)
				if e := b.entry("b/photos"); e.Problem == nil || e.UntilUnknown != (days == nil) || (e.Until != nil) != (days != nil && *days != 0) {
					t.Errorf("got %v and %v, %+v", e.Until, e.UntilUnknown, e.Problem)
				}
			})
		})
	}
}

// If the bucket begins to keep versions while something is copied to the trash, its rules about old versions say nothing about
// that copy.
func TestStoreUntilAfterAnotherWay(t *testing.T) {
	for _, isCancelled := range []bool{false, true} {
		t.Run(fmt.Sprint("cancelled=", isCancelled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayCopy)
				album(v)
				v.days = new(0)
				b.files.failing("remove c_1:b/one.txt", 1, wire.Errorf(wire.CodeRemoteError, "it has failed"))
				tr := b.remove(at(there, "b/one.txt"))
				time.Sleep(time.Second / 2)
				b.files.set(func() { v.storing.way = wire.WayVersions })
				if isCancelled {
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Hour)
				if e := b.entry("b/one.txt"); e.Way != wire.WayCopy || !e.UntilUnknown {
					t.Errorf("got %+v", e)
				}
			})
		})
	}
}

// The days of a rule count for each object from the moment in which it got to the trash, and a large folder can take days. So
// the list has the time of the first one. Another rule can have a fixed date, and that stays the same. The entry itself is as
// old as its end: before that, nobody has seen it.
func TestStoreUntilOfTheFirstObject(t *testing.T) {
	const day, long = 24 * time.Hour, 2 * time.Hour
	for _, test := range []struct {
		name string
		days *int // what the bucket says before another try, if there is one
		then func(b *bench, id string)
	}{
		{"slow", nil, nil},
		{"a crash", nil, func(b *bench, _ string) { b.crash() }},
		{"cancelled", nil, func(b *bench, id string) {
			if _, err := b.Cancel(b.t.Context(), id); err != nil {
				b.t.Error(err)
			}
		}},
		{"another try", new(7), nil},
		{"another try, and a crash", new(7), func(b *bench, _ string) { b.crash() }},
		{"another try with a shorter rule", new(30), nil},
		{"another try with the first rule", new(0), nil},
	} {
		check := func(b *bench, v *server, way wire.Way, date time.Duration) {
			t := b.t
			album(v)
			began, first := time.Now(), time.Time{}
			if date != 0 {
				v.date = began.Add(date)
			}
			b.files.before("after "+map[wire.Way]string{wire.WayCopy: "copy", wire.WayVersions: "hide"}[way]+" c_1:b/photos/", func() error {
				b.files.set(func() {
					if first.IsZero() {
						first = time.Now()
					}
				})
				return nil
			})
			v.days = new(7)
			if test.days != nil {
				v.days = test.days
				v.kept["b/photos/f.jpg"] = true
			}
			release := b.hold(tooLate[way] + " c_1:b/photos/f.jpg")
			id := b.remove(at(there, "b/photos")).ID
			time.Sleep(long)
			if test.days != nil {
				release()
				time.Sleep(time.Hour)
				if it := one(t, b.items(id, "")); it.State != wire.ItemFailed {
					t.Fatalf("got %+v", it)
				}
				b.files.set(func() { v.days = new(7); clear(v.kept) })
				release = b.hold(tooLate[way] + " c_1:b/photos/f.jpg")
				if _, err := b.Retry(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				time.Sleep(long)
			}
			if test.then != nil {
				test.then(b, id)
			}
			release()
			ended := time.Now()
			time.Sleep(time.Hour)
			e := b.entry("b/photos")
			b.files.set(func() {
				from, to := began.Add(7*day), first.Add(7*day)
				switch {
				case date < 0: // such a rule deletes at once
					from, to = began, first
				case date > 0 && date < 7*day:
					from, to = v.date, v.date
				}
				if e.Problem != nil || e.Until == nil || e.Until.Before(from.Truncate(time.Millisecond)) || e.Until.After(to) {
					t.Errorf("the first object got there at %v, and the list says until %v, %+v, want %v to %v", first, e.Until, e.Problem, from, to)
				}
			})
			if e.DeletedAt.Before(ended.Add(-time.Second)) {
				t.Errorf("it was there at %v, and the list says %v", ended, e.DeletedAt)
			}
		}
		t.Run(test.name, func(t *testing.T) {
			eachWay(t, func(b *bench, v *server, way wire.Way) { check(b, v, way, 0) })
			for name, date := range map[string]time.Duration{"a date since long": -100 * day, "a date meanwhile": long / 2, "a date before": 4*day + long/2, "a date after": 30 * day} {
				t.Run(name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						b := newBench(t)
						check(b, b.bucketed(wire.WayCopy), wire.WayCopy, date)
					})
				})
			}
		})
	}
}

// If the first try has hidden nothing, everything gets to the trash with the next one, perhaps weeks later. But if an answer was
// lost, nobody knows that.
func TestStoreUntilAfterATryInVain(t *testing.T) {
	const day = 24 * time.Hour
	for _, test := range []struct {
		call string
		err  error
		want time.Duration // after the first try, how much later the days begin
	}{
		{"hide", wire.Errorf(wire.CodeRemoteUnreachable, "no route"), 2 * day},
		{"hide", errBadLuck, 2 * day},
		{"after hide", wire.Errorf(wire.CodeRemoteTimeout, "no answer"), 0},
	} {
		t.Run(test.call+" "+string(wire.CodeOf(test.err)), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayVersions)
				album(v)
				v.days = new(7)
				isOver := false
				b.files.before(test.call+" c_1:b/photos/a.jpg", func() error {
					if b.files.is(func() bool { return isOver }) {
						return nil
					}
					return test.err
				})
				began := time.Now()
				id := b.remove(at(there, "b/photos")).ID
				time.Sleep(2 * day)
				if it := one(t, b.items(id, "")); it.State != wire.ItemFailed {
					t.Fatalf("got %+v", it)
				}
				b.files.set(func() { isOver = true })
				if _, err := b.Retry(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Hour)
				e, from := b.entry("b/photos"), began.Add(test.want+7*day)
				if e.Problem != nil || e.Until == nil || e.Until.Before(from.Truncate(time.Millisecond)) || e.Until.After(from.Add(time.Minute)) {
					t.Errorf("the list says until %v, %+v, want %v", e.Until, e.Problem, from)
				}
			})
		})
	}
}

// What an engine has done before is no progress of the next one, or an object that never goes would get new attempts with each
// start.
func TestStoreProgressOfAnotherEngine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for _, hadBegun := range []bool{false, true} {
			c := &relocating{Service: b.Service, r: &run{connections: []string{there}}, it: &item{}, u: &upload{Upload: Upload{Item: fmt.Sprint(hadBegun)}}, hadBegun: hadBegun}
			tell := func(done int64) bool {
				c.hasCome = false
				c.moved(wire.ObjectProgress{Phase: wire.ObjectsRemoving, Total: 10, Done: done})
				return c.hasCome
			}
			if got := []bool{tell(4), tell(4), tell(5)}; !slices.Equal(got, []bool{!hadBegun, false, true}) {
				t.Errorf("after a call before: %t, got %v", hadBegun, got)
			}
		}
	})
}

// Only what is more than ever before counts as progress, of each part, and the next engine knows it from the database.
func TestStoreSameCopiesAreNoProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		save := func(part, copies int) bool {
			c := &relocating{Service: b.Service, r: &run{connections: []string{there}}, it: &item{}, u: &upload{Upload: Upload{Item: "one"}}, owner: "one", hadBegun: true}
			list := make([]Object, 5)
			for i := range copies {
				list[i].Copy = "x"
			}
			if err := c.save(part, list); err != nil {
				t.Fatal(err)
			}
			return c.hasCome
		}
		for i, test := range []struct {
			part, copies int
			isCrash      bool
			want         bool
		}{{0, 0, false, false}, {0, 2, false, true}, {0, 0, false, false}, {0, 2, false, false}, {1, 1, false, true}, {0, 3, false, true}, {0, 3, true, false}, {0, 4, false, true}} {
			if test.isCrash {
				b.crash()
			}
			if got := save(test.part, test.copies); got != test.want {
				t.Errorf("%d: got %t", i, got)
			}
		}
	})
}

// Every name comes back from the database byte by byte.
func TestPackObjects(t *testing.T) {
	for _, list := range [][]Object{{}, {{Name: ""}}, {
		{Name: "/a//b", Size: 5, ETag: `"1"`, Copy: `"2"`}, {Name: "/\xff\xfe", Version: "null", Marker: "m"}, {Name: "/\u2028<&>\n\x01\x7f", Parts: "p"}, {Name: "/e\u0301"}, {Name: "/\u00e9"}, {Name: "/\ufffd"},
	}} {
		got, err := unpackObjects(packObjects(list))
		if err != nil || got == nil || !slices.Equal(got, list) {
			t.Errorf("got %+v, %v, want %+v", got, err, list)
		}
	}
	if _, err := unpackObjects([]byte("no list")); err == nil {
		t.Error("something else was a list")
	}
}

// refusing makes a call for something say that nothing has happened, as long as the function says so.
func (b *bench) refusing(call string, isOn func() bool) {
	b.files.before(call, func() (err error) {
		b.files.set(func() {
			if isOn() {
				err = &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "the key may not write here, so nothing was moved"), Lasting: true}
			}
		})
		return err
	})
}

// If the engine ends before it has written down what it has done, the next call can say that nothing has happened, because
// it is refused before it has looked. What was written down says more: the entry stays, and copies go again.
func TestStoreBelievesNoRefusalAfterACrash(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before, refuses := album(v), false
		var points []string
		crashed := b.crashAt(map[wire.Way]string{wire.WayCopy: "after copy c_1:b/one.txt #1", wire.WayVersions: "after hide c_1:b/one.txt #1"}[way], &points)
		b.refusing("look for c_1:b/one.txt", func() bool { return refuses })
		tr := b.remove(at(there, "b/one.txt"))
		<-crashed
		b.files.set(func() { refuses = true })
		b.crash()
		tr = b.finish(tr.ID)
		it := one(t, b.items(tr.ID, wire.ItemFailed))
		b.wantNoRest("refused")
		if way == wire.WayCopy {
			b.wantAll(there, before)
			if len(b.trash("")) != 0 {
				t.Errorf("got %+v", b.trash(""))
			}
			return
		}
		if tr.InTrash != 1 || it.Error.Code != wire.CodeRemoteError || !strings.HasPrefix(it.Error.Message, `perhaps only a part of "b/one.txt" is in the trash`) {
			t.Errorf("got %+v, %+v", tr, it.Error)
		}
		b.files.set(func() { refuses = false })
		b.restoreAll()
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// If a deletion was cancelled too late and the service refuses to hide anything, nothing is left of it.
func TestStoreHidesNothingAfterACancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayVersions)
		before := album(v)
		for path := range before {
			v.kept[path] = true
		}
		b.files.before("hide c_1:b/photos/a.jpg", func() error {
			list, err := b.List(t.Context())
			if err == nil && list[0].State == wire.TransferActive {
				_, err = b.Cancel(t.Context(), list[0].ID)
			}
			return err
		})
		id := b.remove(at(there, "b/photos")).ID
		time.Sleep(time.Hour)
		if tr := b.get(id); tr.State != wire.TransferCancelled || len(tr.Warnings) != 0 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, %+v", tr, b.trash(""))
		}
		b.wantAll(there, before)
		b.wantNoRest("cancelled")
	})
}

// A server can show a new file only later. Then our own copy has the name of the next one, and with each new name there
// would be one more. In the trash there is no reason for another name at all: nobody else uses that place.
func TestStoreEndsWithItsNames(t *testing.T) {
	for _, what := range []string{"rename", "delete", "restore"} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayCopy)
				before := album(v)
				var tr wire.Transfer
				from := "b/one.txt"
				if what == "restore" {
					tr = b.finish(b.remove(at(there, from)).ID)
					from = b.entry(from).Place
					before = movedIn(before, "b/one.txt", "b/.filebridge-trash/op/one.txt")
				}
				var strays []string
				late := 99 // how many requests
				b.files.before("copy c_1:"+plainPath(from), func() error {
					var to string
					err := b.db.Read(t.Context(), func(tx *sql.Tx) error { return tx.QueryRow("SELECT target_path FROM uploads").Scan(&to) })
					b.files.set(func() {
						if late--; late >= 0 && v.files[to] == nil {
							v.put(to, "of the first request")
							strays = append(strays, to)
						}
					})
					return err
				})
				switch what {
				case "rename":
					tr = b.renameTo("b/one.txt", "new.txt", wire.KeepBoth)
				case "delete":
					tr = b.remove(at(there, "b/one.txt"))
				default:
					tr = b.putBack(tr.ID)
				}
				tr = b.finish(tr.ID)
				reason := one(t, b.items(tr.ID, wire.ItemFailed)).Error
				b.wantNoRest(what)
				if what == "delete" {
					if len(slices.Compact(strays)) != 1 || !strings.Contains(reason.Message, "its place in the trash, which nobody else uses") || len(b.trash("")) != 0 {
						t.Errorf("got %q, %+v, %+v", strays, reason, b.trash(""))
					}
					b.wantAll(there, before)
				} else {
					if len(strays) != mostSent+1 {
						t.Errorf("got %q", strays)
					}
					_, last := split(strays[mostSent])
					for _, name := range []string{strays[0], last} {
						if !strings.Contains(reason.Message, strconv.Quote(name)) {
							t.Errorf("%q does not name %q", reason.Message, name)
						}
					}
					for _, path := range strays {
						before[path] = "of the first request"
					}
					b.wantAll(there, before)
				}

				// The next try begins with a name that is free, and has all chances again.
				b.files.set(func() { late = 1 })
				if tr = b.tryAgain(tr.ID); tr.Files.Done != 1 {
					t.Errorf("got %q", b.problems(tr.ID))
				}
				b.wantNoRest(what + " once more")
			})
		})
	}
}

// If only a part of something could be deleted for good, a bucket that keeps versions still has the rest as it was. So that
// can come back, and nobody counts what is gone.
func TestStorePutsBackWhatIsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayVersions)
		before := album(v)
		v.earlier["b/photos/a.jpg"] = wire.Versions{Count: 2, Bytes: 50}
		deleted := b.finish(b.remove(at(there, "b/photos")).ID)
		v.kept["b/photos/c/d.jpg"] = true // it is locked
		tr := b.finish(b.empty().ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Source.Path != "b/photos" {
			t.Errorf("the item is about %q, where nothing is", it.Source.Path)
		}
		e, totals := b.entry("b/photos"), b.totals(wire.TrashFilter{})
		if !e.Incomplete || e.Size != nil || e.Objects != nil || e.Earlier != (wire.Versions{}) {
			t.Errorf("got %+v", e)
		}
		if totals.Things != 1 || totals.Unsized != 1 || totals.Bytes != 0 || totals.Earlier != (wire.Versions{}) {
			t.Errorf("got %+v", totals)
		}
		if tr = b.get(deleted.ID); tr.InTrash != 1 {
			t.Errorf("got %+v", tr)
		}
		b.files.set(func() { clear(v.kept) })
		if tr = b.finish(b.putBack(deleted.ID).ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
		}
		b.wantAll(there, map[string]string{"b/photos/c/d.jpg": before["b/photos/c/d.jpg"], "b/one.txt": before["b/one.txt"], "b/other/x": before["b/other/x"]})
		b.wantNoRest("back")
	})
}

// Nothing is in the trash of a bucket that only hides things, so nobody reads about a place there.
func TestStoreNamesNoPlaceInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayVersions)
		album(v)
		b.finish(b.remove(at(there, "b/photos"), at(there, "b/one.txt")).ID)
		b.files.waiting("unlink")
		tr, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry("b/photos").ID}})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second / 2)
		_, err = b.RestoreTrash(t.Context(), []string{b.entry("b/one.txt").ID})
		if e := wantCode(t, err, wire.CodeInUse); !strings.Contains(e.Message, `"b/one.txt"`) || strings.Contains(e.Message, TrashName) {
			t.Errorf("got %q", e.Message)
		}
		b.files.set(func() { v.down = wire.Errorf(wire.CodeRemoteUnreachable, "no answer") })
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if got := b.get(tr.ID).Warnings; len(got) != 1 || !strings.Contains(got[0], "may still be deleting") || strings.Contains(got[0], TrashName) {
			t.Errorf("got %q", got)
		}
	})
}

func TestShownSize(t *testing.T) {
	for _, test := range []struct {
		row     trashRow
		isKnown bool
	}{
		{trashRow{kind: file}, true},
		{trashRow{kind: file, erased: 1}, true}, // with a folder around it, and then it is there as a whole or not at all
		{trashRow{kind: tree}, false},
		{trashRow{kind: tree, way: wire.WayCopy}, true},
		{trashRow{kind: tree, way: wire.WayCopy, erased: 1}, false},
		{trashRow{kind: tree, movedTo: &wire.Location{}}, true},
		{trashRow{kind: file, way: wire.WayVersions}, true},
		{trashRow{kind: file, way: wire.WayVersions, erased: 1}, false}, // its versions go one by one
	} {
		test.row.size = new(int64(5))
		if size := test.row.shownSize(); (size != nil) != test.isKnown {
			t.Errorf("%+v: got %v", test.row, size)
		}
	}
}
