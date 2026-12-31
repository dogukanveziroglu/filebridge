package queue

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// album fills an object store and returns what is there.
func album(v *server) map[string]string {
	for _, path := range []string{"b/photos/a.jpg", "b/photos/b.jpg", "b/photos/c/d.jpg", "b/photos/c/e.jpg", "b/photos/f.jpg", "b/one.txt", "b/other/x"} {
		v.put(path, "content of "+path)
	}
	return v.everything()
}

// movedIn returns a tree in which one name has got another one.
func movedIn(all map[string]string, from, to string) map[string]string {
	now := map[string]string{}
	for path, text := range all {
		if path == from || strings.HasPrefix(path, from+"/") {
			path = to + strings.TrimPrefix(path, from)
		}
		now[path] = text
	}
	return now
}

func (b *bench) renameTo(path, name, onConflict string) wire.Transfer {
	b.t.Helper()
	return b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, path)), Target: new(above(at(there, path))), Name: name, OnConflict: onConflict})
}

// wantNoRest makes sure that nothing is left in the tables but what the entries in the trash need.
func (b *bench) wantNoRest(what string) {
	b.t.Helper()
	b.clean(b.t)
	for _, query := range []string{
		"SELECT count(*) FROM uploads", "SELECT count(*) FROM doubts", "SELECT count(*) FROM trash WHERE upload <> 0",
		"SELECT count(*) FROM objects WHERE owner NOT IN (SELECT id FROM trash WHERE way = 'versions')",
	} {
		if n := b.count(query); n != 0 {
			b.t.Errorf("%s: %d rows are left by %q", what, n, query)
		}
	}
}

// problems are the errors of what has failed.
func (b *bench) problems(id string) (all []string) {
	b.t.Helper()
	for _, it := range b.items(id, wire.ItemFailed) {
		all = append(all, fmt.Sprintf("%s: %s: %s", plainPath(it.Source.Path), it.Error.Code, it.Error.Message))
	}
	return all
}

func eachWay(t *testing.T, test func(b *bench, v *server, way wire.Way)) {
	for _, way := range []wire.Way{wire.WayCopy, wire.WayVersions} {
		t.Run(string(way), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				test(b, b.bucketed(way), way)
			})
		})
	}
}

func TestDeleteInStore(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		v.days = new(30)
		v.earlier["b/photos/a.jpg"] = wire.Versions{Count: 2, Bytes: 50}
		began := time.Now()
		tr := b.finish(b.remove(at(there, "b/photos"), at(there, "b/one.txt")).ID)
		if tr.Files != (wire.FileCounts{Total: 2, Done: 2}) || tr.InTrash != 2 || len(tr.Warnings) != 0 || tr.Objects != nil {
			t.Errorf("got %+v, %+v", tr, b.problems(tr.ID))
		}
		entries := map[string]wire.TrashEntry{}
		for _, e := range b.trash(there) {
			entries[e.Path] = e
		}
		folder, file := entries["b/photos"], entries["b/one.txt"]
		if *folder.Kind != wire.Folder || *folder.Size != 129 || *folder.Objects != 5 || folder.Way != way || *file.Kind != wire.File || *file.Size != 20 || *file.Objects != 1 {
			t.Errorf("got %+v", entries)
		}
		if way == wire.WayCopy {
			b.wantAll(there, movedIn(movedIn(before, "b/photos", "b/.filebridge-trash/op/photos"), "b/one.txt", "b/.filebridge-trash/op/one.txt"))
			if plainPath(folder.Place) != "b/.filebridge-trash/op/photos" || folder.Until == nil || folder.UntilUnknown || folder.Earlier.Count != 0 {
				t.Errorf("got %+v", folder)
			}
		} else {
			b.wantAll(there, map[string]string{"b/other/x": before["b/other/x"]})
			if folder.Place != folder.Path || folder.Until == nil || folder.Until.Sub(began) < 30*24*time.Hour-time.Minute || folder.Until.Sub(began) > 31*24*time.Hour ||
				folder.UntilUnknown || folder.Earlier != (wire.Versions{Count: 2, Bytes: 50}) {
				t.Errorf("got %+v", folder)
			}
			if all := b.totals(wire.TrashFilter{}); all.Bytes != *folder.Size+20 || all.Unsized != 0 || all.Earlier != folder.Earlier {
				t.Errorf("the totals are %+v", all)
			}
		}
		for _, it := range b.items(tr.ID, wire.ItemDone) {
			if it.Verified != "server" || *it.Size != *entries[it.Source.Path].Size || it.Trashed == nil || it.Trashed.Path != entries[it.Source.Path].Place {
				t.Errorf("got %+v", it)
			}
		}
		b.wantNoRest("in the trash")

		if tr := b.finish(b.putBack(tr.ID).ID); tr.Files.Done != 2 || len(tr.Warnings) != 0 {
			t.Errorf("got %+v, %+v", tr, b.problems(tr.ID))
		}
		b.wantAll(there, before)
		if len(b.trash("")) != 0 {
			t.Errorf("the trash has %+v", b.trash(""))
		}
		b.wantNoRest("back")
	})
}

func TestEraseInStore(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		b.finish(b.remove(at(there, "b/photos"), at(there, "b/one.txt")).ID)
		v.kept["b/photos/a.jpg"] = true // it is locked
		v.stuck = map[string]bool{b.entry("b/photos").Place + "/a.jpg": true}
		tr := b.finish(b.empty().ID)
		if tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) {
			t.Errorf("got %+v, %+v", tr.Files, b.problems(tr.ID))
		}
		if e := b.entry("b/photos"); !e.Incomplete || e.Problem == nil {
			t.Errorf("got %+v", e)
		}
		delete(v.kept, "b/photos/a.jpg")
		delete(v.stuck, b.entry("b/photos").Place+"/a.jpg")
		if tr := b.finish(b.empty().ID); tr.Files.Done != 1 {
			t.Errorf("got %+v, %+v", tr.Files, b.problems(tr.ID))
		}
		b.wantAll(there, map[string]string{"b/other/x": before["b/other/x"]})
		if way == wire.WayVersions && len(v.masked["b/photos/a.jpg"])+len(v.masked["b/one.txt"]) != 0 {
			t.Errorf("the bucket still has %+v", v.masked)
		}
		b.wantNoRest("erased")
	})
}

func TestRenameInStore(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		v.put("b/pictures/theirs", "theirs")
		// The things in a trash inside of it go along, and what the versions of the bucket keep does not.
		b.finish(b.remove(at(there, "b/photos/f.jpg")).ID)
		if tr := b.finish(b.renameTo("b/photos", "pictures", "").ID); tr.Files.Failed != 1 || b.items(tr.ID, wire.ItemFailed)[0].Error.Code != wire.CodeExists {
			t.Errorf("got %+v", tr)
		}
		tr := b.finish(b.renameTo("b/photos", "pictures", wire.KeepBoth).ID)
		if tr.Files.Done != 1 || len(tr.Notes) != 1 || len(tr.Warnings) != 0 || !strings.Contains(tr.Notes[0], `"pictures (2)"`) {
			t.Errorf("got %+v, %+v", tr, b.problems(tr.ID))
		}
		if it := one(t, b.items(tr.ID, wire.ItemDone)); it.Verified != "server" || it.Target.Path != "b/pictures (2)" || *it.Kind != wire.Folder {
			t.Errorf("got %+v", it)
		}
		e := b.entry(map[wire.Way]string{wire.WayCopy: "b/pictures (2)/f.jpg", wire.WayVersions: "b/photos/f.jpg"}[way])
		if way == wire.WayCopy && plainPath(e.Place) != "b/pictures (2)/.filebridge-trash/op/f.jpg" {
			t.Errorf("got %+v", e)
		}
		if back, err := b.RestoreTrash(t.Context(), []string{e.ID}); err != nil || b.finish(back.ID).Files.Done != 1 {
			t.Errorf("got %+v, %v", back, err)
		}
		want := movedIn(before, "b/photos", "b/pictures (2)")
		want["b/pictures/theirs"] = "theirs"
		if way == wire.WayVersions {
			delete(want, "b/pictures (2)/f.jpg")
			want["b/photos/f.jpg"] = before["b/photos/f.jpg"]
		}
		b.wantAll(there, want)
		b.wantNoRest("renamed")

		// Something that is there already needs nothing but a look.
		copies := b.files.count("copy")
		if tr := b.finish(b.move(at(there, "b"), at(there, "b/pictures"), at(there, "b/one.txt"), at(there, "b/nothing")).ID); tr.Files.Done != 2 || tr.Files.Failed != 1 {
			t.Errorf("got %+v, %+v", tr, b.problems(tr.ID))
		}
		if tr := b.finish(b.move(at(there, "b/other"), at(there, "b/pictures"), at(there, "b/one.txt")).ID); tr.Files.Done != 2 {
			t.Errorf("got %+v, %+v", tr, b.problems(tr.ID))
		}
		if b.files.count("folder c_1:b/other") == 0 {
			t.Error("nobody has looked at the target")
		}
		if n := b.files.count("copy") - copies; n != 2 {
			t.Errorf("%d objects were copied, want 2", n)
		}
		b.wantAll(there, movedIn(movedIn(want, "b/pictures", "b/other/pictures"), "b/one.txt", "b/other/one.txt"))
		b.wantNoRest("moved")
	})
}

// TestStoreCrashAtEveryPoint lets the engine crash before and after every request and every function of Relocating. The
// result is always the same.
func TestStoreCrashAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, way := range []wire.Way{wire.WayCopy, wire.WayVersions} {
		points := storeWithCrash(t, way, "")
		if len(points) < 40 {
			t.Errorf("only %d points", len(points))
		}
		for _, point := range points {
			t.Run(fmt.Sprintf("%s %s", way, point), func(t *testing.T) {
				t.Parallel()
				storeWithCrash(t, way, point)
			})
		}
	}
}

func storeWithCrash(t *testing.T, way wire.Way, point string) (points []string) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(way)
		before := album(v)
		crashed := b.crashAt(point, &points)
		wait := func(tr wire.Transfer) wire.Transfer {
			t.Helper()
			for begin := time.Now(); ; time.Sleep(time.Second) {
				select {
				case <-crashed:
					b.crash()
				default:
				}
				if tr = b.get(tr.ID); tr.State == wire.TransferFinished {
					break
				}
				if time.Since(begin) > 24*time.Hour {
					t.Fatalf("after a crash at %s, this never ends: %+v, %+v; calls %q", point, tr, tr.Reason, b.files.calls[max(0, len(b.files.calls)-20):])
				}
			}
			if tr.Files.Done != tr.Files.Total || len(tr.Warnings) != 0 {
				t.Errorf("after a crash at %s: %+v, %+v", point, tr, b.problems(tr.ID))
			}
			return tr
		}
		wait(b.remove(at(there, "b/photos/c")))
		if way == wire.WayCopy { // otherwise the folder is not where it was
			wait(b.renameTo("b/photos", "pictures", ""))
			wait(b.renameTo("b/pictures", "photos", ""))
		}
		second := wait(b.remove(at(there, "b/photos/a.jpg"), at(there, "b/one.txt")))
		var ids []string
		for _, e := range b.trash("") {
			ids = append(ids, e.ID)
		}
		if len(ids) != 3 || second.InTrash != 2 {
			t.Errorf("after a crash at %s, the trash has %+v", point, b.trash(""))
		}
		back, err := b.RestoreTrash(t.Context(), ids)
		if err != nil {
			t.Fatal(err)
		}
		wait(back)
		b.wantAll(there, before)
		if len(b.trash("")) != 0 {
			t.Errorf("after a crash at %s, the trash has %+v", point, b.trash(""))
		}
		b.wantNoRest("after a crash at " + point)
		if t.Failed() {
			t.Logf("after a crash at %s; all calls: %s", point, strings.Join(b.files.calls, ", "))
		}
	})
	return points
}

// crashAt lets the engine crash at one of the points that are written down in points, and says so.
func (b *bench) crashAt(point string, points *[]string) (crashed chan bool) {
	crashed = make(chan bool, 1)
	b.atPoint(point, points, func() {
		b.files.dead = true
		crashed <- true
	})
	return crashed
}

// atPoint calls do at a point, with the lock held. A point is a call and how often it was made before.
func (b *bench) atPoint(point string, points *[]string, do func()) {
	passed := map[string]int{}
	b.files.hook = func(_ context.Context, call string) error {
		b.files.mu.Lock()
		defer b.files.mu.Unlock()
		passed[call]++
		here := fmt.Sprint(call, " #", passed[call])
		*points = append(*points, here)
		if here == point {
			do()
		}
		return nil
	}
}

// Whenever somebody cancels, the thing is at one of its places as a whole afterwards, and the list knows it. Every point
// has one of the ends in turn, and all of them with FILEBRIDGE_MODEL_RUNS.
func TestStoreCancelAtEveryPoint(t *testing.T) {
	t.Parallel()
	ways := map[string]wire.Way{"delete by copy": wire.WayCopy, "restore by copy": wire.WayCopy, "delete by versions": wire.WayVersions, "restore by versions": wire.WayVersions, "rename": wire.WayCopy}
	ends := []string{"cancel", "pause and cancel", "cancel and remove", "cancel and crash", "pause and resume"}
	for name, way := range ways {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			what, _, _ := strings.Cut(name, " ")
			times := map[string]int{}
			for i, point := range storeWithCancel(t, way, what, "", "", nil) {
				for j, end := range ends {
					if os.Getenv("FILEBRIDGE_MODEL_RUNS") != "" || (i+j)%len(ends) == 0 {
						storeWithCancel(t, way, what, end, point, times)
					}
				}
			}
			if times["before"] == 0 || times["after"] == 0 {
				t.Errorf("it has only ended like this: %v", times)
			}
		})
	}
}

func storeWithCancel(t *testing.T, way wire.Way, what, end, point string, times map[string]int) (points []string) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(way)
		before := album(v)
		after := movedIn(before, "b/photos", "b/pictures")
		if what != "rename" {
			after = map[string]string{"b/other/x": before["b/other/x"], "b/one.txt": before["b/one.txt"]}
			if way == wire.WayCopy {
				after = movedIn(before, "b/photos", "b/.filebridge-trash/op/photos")
			}
		}
		var tr wire.Transfer
		if what == "restore" {
			tr = b.finish(b.remove(at(there, "b/photos")).ID)
			before, after = after, before
		}
		reached := make(chan bool, 1)
		b.atPoint(point, &points, func() { reached <- true })
		hook := b.files.hook
		b.files.hook = func(ctx context.Context, call string) error {
			err := hook(ctx, call)
			time.Sleep(time.Millisecond) // so that the cancellation comes in between
			return err
		}
		switch what {
		case "delete":
			tr = b.remove(at(there, "b/photos"))
		case "restore":
			tr = b.putBack(tr.ID)
		default:
			tr = b.renameTo("b/photos", "pictures", "")
		}
		if point == "" {
			b.finish(tr.ID)
			return
		}
		must := func(_ wire.Transfer, err error) {
			t.Helper()
			if err != nil && wire.CodeOf(err) != wire.CodeInUse { // it can have finished
				t.Fatalf("%s at %s: %v", end, point, err)
			}
		}
		<-reached
		if strings.HasPrefix(end, "pause") {
			must(b.Pause(t.Context(), tr.ID))
			time.Sleep(time.Minute)
			if left := b.get(tr.ID); left.State == wire.TransferPaused {
				for _, warning := range left.Warnings {
					if strings.Contains(warning, "not known") || strings.Contains(warning, "being removed") {
						t.Errorf("%s at %s, a pause says %q", end, point, warning)
					}
				}
			}
		}
		if end == "pause and resume" {
			must(b.Resume(t.Context(), tr.ID))
			b.finish(tr.ID)
		} else {
			must(b.Cancel(t.Context(), tr.ID))
		}
		switch end {
		case "cancel and remove":
			if err := b.Remove(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
		case "cancel and crash":
			b.crash()
		}
		time.Sleep(time.Hour)
		got := map[string]string{}
		b.files.set(func() { got = v.everything() })
		inTrash := len(b.trash(""))
		var left []string // what the user reads
		if end != "cancel and remove" {
			left = b.get(tr.ID).Warnings
		}
		switch {
		case maps.Equal(got, before):
			times["before"]++
			if inTrash != map[string]int{"restore": 1}[what] || end == "pause and resume" {
				t.Errorf("%s at %s, it is where it was, and the trash has %d things", end, point, inTrash)
			}
		case maps.Equal(got, after):
			times["after"]++
			if inTrash != map[string]int{"delete": 1}[what] {
				t.Errorf("%s at %s, it is at its new place, and the trash has %d things", end, point, inTrash)
			}
		case strings.Contains(strings.Join(left, " "), "can be copies"):
			// The engine has ended between a copy and its answer. Nobody can prove that it is ours, and the user reads that.
			times["both"]++
			for path, text := range after {
				if got[path] == text && before[path] == "" {
					delete(got, path)
				}
			}
			if !maps.Equal(got, before) || what == "delete" {
				t.Errorf("%s at %s, there is\n%v", end, point, got)
			}
		default:
			t.Errorf("%s at %s, there is\n%v", end, point, got)
		}
		b.wantNoRest(end + " at " + point)
		if t.Failed() {
			t.Logf("%s at %s; all calls: %s", end, point, strings.Join(b.files.calls, ", "))
		}
	})
	return slices.Compact(points)
}
