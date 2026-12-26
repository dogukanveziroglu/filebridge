package queue

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// localDisk puts a disk of its own at "usb" of this computer. The thing to move is on the disk of the
// computer itself, at "home/film". The server only holds the disk.
func (b *bench) localDisk() *server {
	v := b.files.servers[here]
	v.mount = "/usb"
	v.below = newFake(here).servers[here]
	v.below.mount = "/"
	for _, side := range []*server{v, v.below} {
		side.folders["usb"], side.folders["home"], side.folders["home/film"] = true, true, true
		side.outside, side.stamps = "usb", map[string]time.Time{}
	}
	v.put("usb/films/old", "old")
	v.put("home/film/a", "content of a")
	v.below.files["home/film/a"] = v.files["home/film/a"]
	return v
}

// wantFilm makes sure that the thing is at exactly one place, on the disk that is mounted now.
func (b *bench) wantFilm(what, path string) {
	b.t.Helper()
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	var found []string
	for other, d := range b.files.servers[here].files {
		if d.text == "content of a" {
			found = append(found, other)
		}
	}
	if len(found) != 1 || found[0] != path {
		b.t.Errorf("%s: it is at %q, want %q", what, found, path)
	}
}

func isWaiting(t wire.Transfer) bool { return t.State == wire.TransferWaiting }

// The disk of the target goes away at the first call, then in another run at the second one, and so on.
// The thing is never left below the mount point, and once the disk is back, it arrives.
func TestMoveToADiskThatGoesAway(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, point string, restart bool) (points []string) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			disk := b.localDisk()
			gone := make(chan bool, 1)
			passed := map[string]int{}
			b.files.hook = func(_ context.Context, call string) error {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				passed[call]++
				now := fmt.Sprint(call, " #", passed[call])
				points = append(points, now)
				if now == point {
					disk.unplug()
					gone <- true
				}
				return nil
			}
			tr := b.move(at(here, "usb/films"), at(here, "home/film"))
			if point == "" {
				b.finish(tr.ID)
				b.wantFilm("without a problem", "usb/films/film/a")
				return
			}
			<-gone
			if restart {
				b.crash()
			}
			time.Sleep(20 * time.Minute)
			what := fmt.Sprintf("unmounted at %s, restart %v", point, restart)
			got := b.get(tr.ID)
			if got.State == wire.TransferWaiting {
				if got.Reason.Code != wire.CodePathNotFound || !strings.Contains(got.Reason.Message, `the disk at "/usb"`) {
					t.Errorf("%s: it waits for %+v", what, got.Reason)
				}
				// It can have arrived just before the disk went away.
				b.files.set(func() {
					if disk.below.files["usb/films/film/a"] == nil && disk.files["home/film/a"] == nil {
						t.Errorf("%s: it is on neither disk, but in %v", what, disk.tree())
					}
				})
			} else if got.Files.Done != 1 {
				t.Errorf("%s: got %+v, %+v", what, got, b.items(tr.ID, "")[0].Error)
			}
			b.files.set(disk.unplug)
			got = b.finish(tr.ID)
			b.wantFilm(what+", then mounted", "usb/films/film/a")
			if it := one(t, b.items(tr.ID, "")); it.Attempts != 0 || len(got.Warnings) != 0 {
				t.Errorf("%s: that has cost an attempt: %+v, %q", what, it, got.Warnings)
			}
			b.clean(t)
		})
		return points
	}
	points := run(t, "", false)
	// Before that, the engine has never seen the disk.
	points = points[slices.Index(points, "folder local:usb/films #1")+1:]
	if len(points) < 5 {
		t.Errorf("only %q", points)
	}
	for _, point := range points {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprint(point, " restart=", restart), func(t *testing.T) {
				t.Parallel()
				run(t, point, restart)
			})
		}
	}
}

// The disk is away for one call only. The thing has gone below the mount point just then, and comes back.
func TestMoveBelowAMountPoint(t *testing.T) {
	for _, taken := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			disk := b.localDisk()
			disk.below.put("usb/films/", "") // otherwise there is no folder for it there
			if taken {
				disk.below.put("usb/films/film/x", "of somebody else")
			}
			swapped := false
			b.files.hook = func(_ context.Context, call string) error {
				b.files.set(func() {
					if call == "move local:home/film" && !swapped {
						swapped = true
						disk.unplug()
					}
				})
				return nil
			}
			tr := b.move(at(here, "usb/films"), at(here, "home/film"))
			b.until(tr.ID, "waiting", isWaiting)
			b.wantFilm("without the disk", "home/film/a")
			b.files.set(disk.unplug)
			tr = b.finish(tr.ID)
			b.wantFilm("afterwards", "usb/films/film/a")
			if tr.Files.Done != 1 || len(tr.Warnings) != 0 || taken != (disk.below.files["usb/films/film/x"] != nil) {
				t.Errorf("got %+v, and below %v", tr, disk.below.tree())
			}
			b.clean(t)
		})
	}
}

// The disk is there when the move is asked for, and gone when the transfer begins.
func TestMoveThatHasWaitedForItsDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.localDisk()
		disk.below.put("usb/films/", "")
		disk.below.put("usb/films/film", "of somebody else")
		ready := make(chan bool)
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "look") {
				<-ready
			}
			return nil
		}
		tr := b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(here, "home/film")), Target: new(at(here, "usb/films")), OnConflict: wire.Skip})
		b.files.set(disk.unplug)
		close(ready)
		if got := b.until(tr.ID, "waiting", isWaiting); got.Reason.Code != wire.CodePathNotFound || b.files.count("move") != 0 {
			t.Errorf("it waits for %+v", got.Reason)
		}
		// Whoever pauses it has not said that this is the right folder.
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if got := b.get(tr.ID); !isWaiting(got) {
			t.Errorf("after a pause: %+v", got)
		}
		b.files.set(disk.unplug)
		if tr = b.finish(tr.ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr)
		}
		b.wantFilm("afterwards", "usb/films/film/a")
	})
}

// A rename, a delete and a restore stay in one folder and ask for no disk.
func TestDiskOfThingsThatStay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.localDisk()
		rename := b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(here, "home/film")), Target: new(at(here, "home")), Name: "movie", TargetHas: "gone"}).ID)
		deleted := b.finish(b.remove(at(here, "home/movie")).ID)
		b.finish(b.putBack(deleted.ID).ID)
		if n := b.files.count("folder") + b.files.count("has"); n != 0 || rename.Files.Done != 1 {
			t.Errorf("%d questions about the folder, %+v", n, rename)
		}
		b.wantFilm("afterwards", "home/movie/a")
	})
}

func TestMoveToAFolderThatIsNotThere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		tr := b.finish(b.move(at(there, "new"), at(there, "d")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodePathNotFound || v.folders["new"] {
			t.Errorf("got %+v", it.Error)
		}
		tr = b.finish(b.move(at(there, "d"), at(there, "gone")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodePathNotFound || !strings.Contains(it.Error.Message, "gone") || it.Kind != nil {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		// Somebody deletes the folder in the middle of the transfer, and makes it again.
		var all []wire.Location
		for i := range 20 {
			v.put(fmt.Sprintf("x/%02d", i), "x")
			all = append(all, at(there, fmt.Sprintf("x/%02d", i)))
		}
		v.put("t/", "")
		b.files.slowMoves()
		tr = b.move(at(there, "t"), all...)
		time.Sleep(1500 * time.Millisecond)
		kept := map[string]*data{}
		b.files.set(func() {
			delete(v.folders, "t")
			for path, d := range v.files {
				if strings.HasPrefix(path, "t/") {
					kept[path] = d
					delete(v.files, path)
				}
			}
		})
		if got := b.until(tr.ID, "waiting", isWaiting); got.Reason.Code != wire.CodePathNotFound {
			t.Errorf("it waits for %+v", got.Reason)
		}
		b.files.set(func() { v.folders["t"] = true })
		if tr = b.finish(tr.ID); tr.Files.Done != 20 {
			t.Errorf("got %+v, %+v", tr.Files, b.items(tr.ID, wire.ItemFailed)[0].Error)
		}
	})
}

// On a server, only the client can say what the right folder has. That is asked for a copy too, but
// only when it begins.
func TestTargetHas(t *testing.T) {
	t.Parallel()
	for _, operation := range []wire.Operation{wire.OperationMove, wire.OperationCopy} {
		for _, isFTP := range []bool{false, true} {
			for _, end := range []string{"back", "pause", "folder"} {
				what := fmt.Sprintf("%s, FTP %v, %s", operation, isFTP, end)
				t.Run(what, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						b := newBench(t)
						v := b.files.servers[there]
						v.noHas = isFTP
						v.put("home/film", "content")
						b.files.servers[here].put("film", "content")
						if end != "folder" {
							v.put("usb/films/", "")
						}
						n := wire.NewTransfer{Operation: operation, Sources: wire.Sources(at(there, "home/film")), Target: new(at(there, "usb/films")), TargetHas: "old"}
						if operation == wire.OperationCopy {
							n.Sources = wire.Sources(at(here, "film"))
						}
						tr := b.request(n)
						got := b.until(tr.ID, "waiting", isWaiting)
						if got.Reason.Code != wire.CodePathNotFound || end != "folder" && !strings.Contains(got.Reason.Message, `"old" is not in the target folder`) {
							t.Errorf("%s: it waits for %+v", what, got.Reason)
						}
						// Another try is not yet an answer.
						if _, err := b.Resume(t.Context(), tr.ID); err != nil {
							t.Fatal(err)
						}
						time.Sleep(time.Hour)
						if got := b.get(tr.ID); !isWaiting(got) || v.files["home/film"] == nil || v.files["usb/films/film"] != nil {
							t.Errorf("%s: got %+v", what, got)
						}
						if end == "pause" {
							if _, err := b.Pause(t.Context(), tr.ID); err != nil {
								t.Fatal(err)
							}
							b.crash()
							if _, err := b.Resume(t.Context(), tr.ID); err != nil {
								t.Fatal(err)
							}
						} else {
							b.files.set(func() { v.put("usb/films/old", "old") })
						}
						begin := time.Now()
						if tr = b.finish(tr.ID); tr.Files.Done != 1 || len(tr.Warnings) != 0 || time.Since(begin) > longestPause+time.Second {
							t.Errorf("%s: after %v: %+v", what, time.Since(begin), tr)
						}
						if d := v.files["usb/films/film"]; d == nil || d.text != "content" {
							t.Errorf("%s: got %v", what, v.tree())
						}
						b.clean(t)
					})
				})
			}
		}
	}
}

// If the disk of a server goes away in the middle of many moves, the rest waits and is not hidden.
func TestTargetHasInTheMiddle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.mountDisk()
		disk.sayNothing()
		disk.put("usb/old", "old")
		var all []wire.Location
		for i := range 30 {
			for _, side := range []*server{disk, disk.below} {
				side.folders["home"] = true
			}
			disk.put(fmt.Sprintf("home/%02d", i), fmt.Sprint("film ", i))
			all = append(all, at(there, fmt.Sprintf("home/%02d", i)))
		}
		disk.outside, disk.below.outside = "usb", "usb"
		b.files.slowMoves()
		tr := b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(all...), Target: new(at(there, "usb")), TargetHas: "old"})
		time.Sleep(1200 * time.Millisecond)
		b.files.set(disk.unplug)
		b.until(tr.ID, "waiting", isWaiting)
		time.Sleep(time.Hour)
		if n := len(disk.files); n == 0 {
			t.Error("nothing is left at the old place")
		}
		b.files.set(disk.unplug)
		if tr = b.finish(tr.ID); tr.Files.Done != 30 {
			t.Errorf("got %+v", tr)
		}
	})
}

// An FTP server does not tell a missing folder from one that nobody may read. While the queue finds out
// which it is, another copy makes the folder again on the disk below, as rclone does.
func TestFolderThatAppearsWhileAsking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.mountDisk()
		disk.sayNothing()
		disk.noHas, disk.vague, disk.below.vague = true, true, true
		disk.folders["usb/backup"] = true
		b.files.servers[here].put("m/", "")
		b.files.servers[here].put("a", "a")
		swapped, made := false, false
		b.files.hook = func(_ context.Context, call string) error {
			b.files.set(func() {
				switch {
				case call == "upload c_1:usb/backup/a" && !swapped:
					swapped = true
					disk.swapDisk()
				case call == "list c_1:usb" && swapped && !made:
					made = true
					disk.folders["usb/backup"] = true
				}
			})
			return nil
		}
		tr := b.create("", at(there, "usb/backup"), at(here, "m"), at(here, "a"))
		b.until(tr.ID, "waiting", isWaiting)
		time.Sleep(time.Hour)
		if it := one(t, b.items(tr.ID, "")); it.Attempts != 0 || !isWaiting(b.get(tr.ID)) || !made {
			t.Errorf("that has cost an attempt: %+v, %+v", it, it.Error)
		}
		b.files.set(disk.swapDisk)
		if tr = b.finish(tr.ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr)
		}
	})
}

// awayAt takes the disk away at the first call of a kind, and does something else then.
func (b *bench) awayAt(disk *server, at string, also func()) {
	gone := false
	b.files.set(func() {
		b.files.hook = func(_ context.Context, call string) error {
			b.files.set(func() {
				if call == at && !gone {
					gone = true
					disk.unplug()
					if also != nil {
						also()
					}
				}
			})
			return nil
		}
	})
}

// A thing has gone below the mount point, and before it comes back, somebody else uses its old name. It
// gets another one beside that, and what is in its trash can still be put back.
func TestBroughtBackBesideItsOldName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.localDisk()
		disk.below.put("usb/films/", "")
		disk.put("home/film/old scene", "x")
		b.finish(b.remove(at(here, "home/film/old scene")).ID)
		b.awayAt(disk, "move local:home/film", nil)
		inner := b.files.hook
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				if call == "after move local:home/film" && disk.files["home/film/new"] == nil {
					b.files.set(func() { disk.put("home/film/new", "of somebody else") })
				}
				return inner(ctx, call)
			}
		})
		tr := b.move(at(here, "usb/films"), at(here, "home/film"))
		b.until(tr.ID, "waiting, with everything brought back", func(t wire.Transfer) bool {
			return isWaiting(t) && b.count("SELECT count(*) FROM uploads") == 0
		})
		got := b.get(tr.ID)
		b.wantFilm("without the disk", "home/film (2)/a")
		if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], `called "film (2)"`) {
			t.Errorf("the warnings are %q", got.Warnings)
		}
		b.files.set(func() { b.files.hook = nil; disk.unplug() })
		b.finish(tr.ID)
		b.wantFilm("afterwards", "usb/films/film/a")
		if e := b.trash(here); len(e) != 1 || plainPath(e[0].Place) != "usb/films/film/.filebridge-trash/op/old scene" {
			t.Errorf("in the trash: %+v", e)
		}
		b.finish(b.restoreOne("usb/films/film/old scene").ID)
		if disk.files["usb/films/film/old scene"] == nil || disk.files["home/film/new"] == nil {
			t.Errorf("got %v", disk.tree())
		}
		b.clean(t)
	})
}

// The file system hangs, and the rename below the mount point happens long after the engine has given it
// up. The thing is brought back all the same.
func TestLateRenameBelowAMountPoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.localDisk()
		disk.below.put("usb/films/", "")
		b.awayAt(disk, "move local:home/film", nil)
		first := true
		b.files.late = func(Move) time.Duration {
			if first {
				first = false
				return 10 * time.Minute
			}
			return 0
		}
		tr := b.move(at(here, "usb/films"), at(here, "home/film"))
		time.Sleep(time.Hour)
		if got := b.get(tr.ID); !isWaiting(got) {
			t.Errorf("got %+v", got)
		}
		b.wantFilm("without the disk", "home/film/a")
		b.files.set(disk.unplug)
		b.finish(tr.ID)
		b.wantFilm("afterwards", "usb/films/film/a")
	})
}

// A cancelled transfer brings back what has gone below the mount point, too. Only the transfer knows the
// disk, so it stays in the list until then.
func TestCancelWithoutTheDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.localDisk()
		disk.below.put("usb/films/", "")
		frozen := make(chan bool)
		b.files.hook = func(_ context.Context, call string) error {
			if call == "after move local:home/film" {
				<-frozen
			}
			return nil
		}
		tr := b.move(at(here, "usb/films"), at(here, "home/film"))
		time.Sleep(time.Second)
		b.files.set(disk.unplug)
		time.Sleep(time.Second)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if e := wantCode(t, b.Remove(t.Context(), tr.ID), wire.CodeInUse); !strings.Contains(e.Message, `the disk at "/usb"`) {
			t.Errorf("got %v", e)
		}
		close(frozen)
		time.Sleep(time.Hour)
		if disk.files["home/film/a"] == nil && disk.below.files["usb/films/film/a"] == nil {
			t.Errorf("without the disk: %v", disk.tree())
		}
		b.files.set(disk.unplug)
		time.Sleep(longestPause + time.Second)
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Error(err)
		}
		b.clean(t)
	})
}

// Without its disk, a thing is at neither place. That does not mean that it was moved.
func TestDeleteOnADiskThatGoesAway(t *testing.T) {
	for _, happened := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			disk := b.localDisk()
			disk.put("usb/d/a", "content")
			disk.below.put("usb/d/x", "of somebody else, on the disk below")
			call := "move local:usb/d/a"
			if happened {
				call = "after move local:usb/d/a"
			}
			gone := false
			b.files.hook = func(_ context.Context, now string) error {
				var err error
				b.files.set(func() {
					if now == call && !gone {
						gone = true
						disk.unplug()
						err = errTimeout
					}
				})
				return err
			}
			tr := b.finish(b.remove(at(here, "usb/d/a")).ID)
			it := one(t, b.items(tr.ID, wire.ItemFailed))
			if !strings.Contains(it.Error.Message, "nobody knows") || len(b.trash("")) != 1 {
				t.Errorf("happened %v: got %+v", happened, it.Error)
			}
			b.files.set(disk.unplug)
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if tr = b.finish(tr.ID); tr.Files.Done != 1 || tr.InTrash != 1 || len(tr.Warnings) != 0 {
				t.Errorf("happened %v: with the disk %+v", happened, tr)
			}
			b.finish(b.putBack(tr.ID).ID)
			if d := disk.files["usb/d/a"]; d == nil || d.text != "content" || disk.below.files["usb/d/x"] == nil {
				t.Errorf("happened %v: %v", happened, disk.tree())
			}
		})
	}
}

// While its disk is away, a thing in the trash is not at its place, and something on the disk below can
// have its old name. It has not come back then.
func TestPutBackOnADiskThatGoesAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.localDisk()
		disk.put("usb/d/a", "content")
		disk.below.put("usb/d/a", "of somebody else, on the disk below")
		b.finish(b.remove(at(here, "usb/d")).ID)
		gone := false
		b.files.hook = func(_ context.Context, now string) error {
			var err error
			b.files.set(func() {
				if strings.HasPrefix(now, "move") && !gone {
					gone = true
					disk.unplug()
					err = errTimeout
				}
			})
			return err
		}
		tr := b.finish(b.restoreOne("usb/d").ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); !strings.Contains(it.Error.Message, "nobody knows") || len(b.trash("")) != 1 {
			t.Errorf("got %+v", it.Error)
		}
		b.files.set(disk.unplug)
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || len(b.trash("")) != 0 || disk.files["usb/d/a"].text != "content" {
			t.Errorf("got %+v, %v", tr, disk.tree())
		}
	})
}

// A connection that the user has made for a folder leads to a disk of this computer too, and on Windows all of them do. Where that
// disk is mounted is written down when the move is made. So if it has gone before the first step, nothing goes to the folder
// below it, and nothing fails.
func TestDiskThatGoesBeforeTheFirstStep(t *testing.T) {
	for _, target := range []string{"usb", "usb/films"} { // the first one is there without the disk too
		for _, connection := range []string{here, "c_own"} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				disk := b.localDisk()
				b.files.aliases = map[string]wire.Location{"c_own": at(here, "")}
				goOn := make(chan struct{})
				b.files.hook = func(_ context.Context, call string) error {
					if strings.HasPrefix(call, "look") {
						<-goOn
					}
					return nil
				}
				tr := b.move(at(connection, target), at(connection, "home/film"))
				synctest.Wait()
				b.files.set(func() { disk.unplug(); b.files.hook = nil })
				close(goOn)
				if tr = b.until(tr.ID, "waiting", isWaiting); tr.Files.Failed != 0 || tr.Reason.Code != wire.CodePathNotFound {
					t.Errorf("%s at %s, without the disk: %+v, %+v", target, connection, tr, tr.Reason)
				}
				b.wantFilm("without the disk", "home/film/a")
				b.files.set(disk.unplug)
				if tr = b.finish(tr.ID); tr.Files.Done != 1 {
					t.Errorf("%s at %s, with the disk: %+v", target, connection, tr)
				}
				b.wantFilm("with the disk", target+"/film/a")
			})
		}
	}
}

// Several things begin to move at once, before any of them has seen the target folder. If it goes away after the first one has, all
// others wait for it too.
func TestFolderThatGoesDuringTheFirstSteps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		server := b.files.servers[there]
		server.put("a/1", "1")
		server.put("a/2", "2")
		server.put("t/old", "old")
		begun, goOn := make(chan struct{}), make(chan struct{})
		b.files.hook = func(_ context.Context, call string) error {
			switch {
			case call == "look "+there+":a/2":
				close(begun)
				<-goOn
			case strings.HasPrefix(call, "folder"):
				<-begun
			}
			return nil
		}
		tr := b.move(at(there, "t"), at(there, "a/1"), at(there, "a/2"))
		b.until(tr.ID, "half done", func(t wire.Transfer) bool { return t.Files.Done == 1 })
		b.files.set(func() { server.rename("t", "elsewhere"); b.files.hook = nil })
		close(goOn)
		if tr = b.until(tr.ID, "waiting", isWaiting); tr.Files.Failed != 0 {
			t.Errorf("without the folder: %+v, %+v", tr, b.items(tr.ID, wire.ItemFailed))
		}
		b.files.set(func() { server.rename("elsewhere", "t") })
		if tr = b.finish(tr.ID); tr.Files.Done != 2 {
			t.Errorf("with the folder: %+v", tr)
		}
	})
}

// If nobody can say where the disk of the target is mounted, a move is refused at once.
func TestMoveToADiskWithoutAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.localDisk()
		n := wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(here, "home/film")), Target: new(at(here, "usb/films"))}
		b.files.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "folder") {
				<-ctx.Done()
			}
			return nil
		}
		begin := time.Now()
		_, err := b.Create(t.Context(), n)
		if e := wantCode(t, err, wire.CodeRemoteTimeout); e.Details == nil || e.Details.Field != "target" || time.Since(begin) > noteLimit {
			t.Errorf("got %v after %v", e, time.Since(begin))
		}
		b.files.set(func() { b.files.hook = nil })
		b.files.failing("folder", 1, wire.Errorf(wire.CodeRemoteDenied, "not allowed"))
		_, err = b.Create(t.Context(), n)
		wantCode(t, err, wire.CodeRemoteDenied)
		if all, err := b.List(t.Context()); err != nil || len(all) != 0 {
			t.Errorf("%d transfers, %v", len(all), err)
		}
	})
}

// The answer to a rename is lost, and then its disk is away for longer than the queue tries to find out.
// When the disk is back, Retry finds the thing at its new place, and what is in a trash inside of it too.
func TestRetryWhenTheDiskIsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.localDisk()
		disk.put("usb/f/old", "old")
		disk.put("usb/f/b", "b")
		b.finish(b.remove(at(here, "usb/f/old")).ID)
		b.files.errorsAt("after move", errTimeout)
		tr := b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(here, "usb/f")), Target: new(at(here, "usb")), Name: "d"})
		b.until(tr.ID, "waiting", isWaiting)
		b.files.set(disk.unplug)
		tr = b.finish(tr.ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); !strings.Contains(it.Error.Message, "nobody knows") || !strings.Contains(it.Error.Message, "at neither place") {
			t.Errorf("without the disk: %+v", it.Error)
		}
		b.files.set(disk.unplug)
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 {
			t.Errorf("with the disk: %+v, %+v", tr, b.items(tr.ID, "")[0].Error)
		}
		if e := b.trash(here); len(e) != 1 || e[0].Path != "usb/d/old" || plainPath(e[0].Place) != "usb/d/.filebridge-trash/op/old" {
			t.Errorf("in the trash: %+v", e)
		}
		b.clean(t)
	})
}
