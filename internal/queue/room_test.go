package queue

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withRoom lets all relocations have only so many objects in memory together.
func (b *bench) withRoom(objects int64) {
	b.room = objects
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Service.room = objects
}

// held is how many objects were in the hands of all relocations at one time.
func (b *bench) held() (n int) {
	b.files.set(func() { n = b.files.servers[there].mostHeld })
	return n
}

// putMany makes a folder with files.
func (v *server) putMany(path string, files int) {
	for i := range files {
		v.put(fmt.Sprintf("%s/%03d", path, i), "x")
	}
}

// The lists of large folders are in memory for hours. So only some of these folders are moved at the same time, whatever
// transfers they belong to, and the others wait and say so. Small things wait for nobody.
func TestStoreSharesOneRoom(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		b.withRoom(100)
		v.put("small/one", "one")
		v.put("small/two", "two")
		var ids []string
		var folders [3][]wire.Location
		for i := range folders {
			for j := range 2 {
				path := fmt.Sprintf("large/%d/%d", i, j)
				v.putMany(path, 50)
				folders[i] = append(folders[i], at(there, path))
			}
		}
		b.files.waiting("copy c_1:large/")
		b.files.waiting("hide c_1:large/")
		for _, some := range folders {
			ids = append(ids, b.remove(some...).ID)
		}
		time.Sleep(5 * time.Second)
		began := time.Now()
		b.finish(b.remove(at(there, "small/one"), at(there, "small/two")).ID)
		if d := time.Since(began); d > quietLimit/2 {
			t.Errorf("small files have waited for %v", d)
		}

		waiting := 0
		for _, id := range ids {
			tr := b.get(id)
			if tr.State != wire.TransferWaiting {
				continue
			}
			waiting++
			const want = " waits until other large folders are done, because filebridge works with at most 100 files in object stores at a time"
			if !strings.HasPrefix(tr.Reason.Message, `"large/`) || !strings.HasSuffix(tr.Reason.Message, want) || !tr.Reason.Retryable {
				t.Errorf("got %+v", tr.Reason)
			}
			for _, it := range b.items(id, wire.ItemQueued) {
				if it.Error == nil || it.Error.Message != fmt.Sprintf("%q", it.Source.Path)+want {
					t.Errorf("got %+v, %+v", it, it.Error)
				}
			}
			if n := b.count("SELECT count(*) FROM uploads JOIN transfers ON transfers.n = uploads.transfer WHERE transfers.id = ?", id); n != 0 {
				t.Errorf("%d things that wait have begun", n)
			}
		}
		if waiting == 0 {
			t.Error("nobody waits")
		}
		asked := b.files.count("store ")
		time.Sleep(5 * time.Second)
		if n := b.files.count("store ") - asked; n != 0 {
			t.Errorf("while everybody waits, the service was asked %d times", n)
		}
		for _, id := range ids {
			if tr := b.finish(id); tr.Files.Done != 2 || tr.InTrash != 2 {
				t.Errorf("got %+v, %q", tr, b.problems(id))
			}
			for _, it := range b.items(id, "") {
				if it.Attempts != 0 || it.Error != nil {
					t.Errorf("got %+v, %+v", it, it.Error)
				}
			}
		}
		if n := b.held(); n < 100 || n > 100+2 { // with the small ones
			t.Errorf("the lists had %d objects at one time, want two folders with 50", n)
		}
		b.wantNoRest("deleted")
	})
}

// What a bucket keeps comes back object by object, so the lists of the deletion are in memory again, and that before anybody
// counts them.
func TestStoreRoomOnTheWayBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayVersions)
		v.put("small", "small")
		var folders []wire.Location
		for i := range 8 {
			path := fmt.Sprint("large/", i)
			v.putMany(path, 50)
			folders = append(folders, at(there, path))
		}
		before := v.everything()
		b.finish(b.remove(append(folders, at(there, "small"))...).ID)
		b.withRoom(100)
		b.files.set(func() { v.mostHeld = 0 })
		b.files.waiting("counted c_1:")
		if tr := b.restoreAll(); tr.Files.Done != 9 {
			t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
		}
		if n := b.held(); n < 100 || n > 200 { // what is given back can still be there for a moment when another one takes the room
			t.Errorf("the lists had %d objects at one time, and there is room for 100", n)
		}
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// What is larger than the whole room goes alone. Nobody has to count to the end to find out that there is no room.
func TestStoreRoomForTheLargest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		b.withRoom(100)
		v.putMany("first", 60)
		v.putMany("large", 150)
		b.files.before("copy c_1:first/000", func() error { time.Sleep(time.Minute); return nil })
		first := b.renameTo("first", "one", "")
		time.Sleep(time.Second)
		large := b.renameTo("large", "two", "")
		time.Sleep(time.Second)
		if tr := b.get(large.ID); tr.State != wire.TransferWaiting {
			t.Errorf("got %+v", tr)
		}
		read := 0
		b.files.set(func() {
			for _, k := range v.storing.calls {
				if k.counted == "" {
					read = k.read
				}
			}
		})
		if read == 0 || read > 42 {
			t.Errorf("%d objects were read, and there is only room for 40", read)
		}
		b.finish(first.ID)
		if tr := b.finish(large.ID); tr.Files.Done != 1 {
			t.Errorf("got %+v, %q", tr, b.problems(large.ID))
		}
		b.wantNoRest("renamed")
	})
}

// When one ends, no more begin than fit in.
func TestStoreRoomIsGivenOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		b.withRoom(100)
		v.putMany("first", 60)
		v.put("new/one", "one")
		var folders []wire.Location
		for i := range 4 {
			path := fmt.Sprint("large/", i)
			v.putMany(path, 42)
			folders = append(folders, at(there, path))
		}
		b.files.waiting("copy ")
		first := b.renameTo("first", "one", "")
		time.Sleep(time.Second)
		id := b.move(at(there, "new"), folders...).ID
		time.Sleep(10 * time.Second)
		asked := b.files.count("look for c_1:large/")
		time.Sleep(10 * time.Second)
		if n := b.files.count("look for c_1:large/"); n != asked {
			t.Errorf("while all wait, the service was asked %d times more", n-asked)
		}
		b.finish(first.ID)
		time.Sleep(10 * time.Second)
		if n := b.files.count("look for c_1:large/"); n != asked+2*2 { // before the copies, and in the first round
			t.Errorf("the service was asked %d times more, want two times for each of the two that go on", n-asked)
		}
		if tr := b.finish(id); tr.Files.Done != 4 {
			t.Errorf("got %+v, %q", tr, b.problems(id))
		}
	})
}

// Small things that need long keep nobody waiting.
func TestStoreRoomBesideSmallThings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		b.withRoom(100)
		v.put("small", "small")
		v.putMany("large", 100)
		b.files.before("copy c_1:small", func() error { time.Sleep(time.Hour); return nil })
		small := b.renameTo("small", "tiny", "")
		time.Sleep(time.Second)
		b.finish(b.renameTo("large", "new", "").ID)
		if tr := b.get(small.ID); tr.State != wire.TransferActive {
			t.Errorf("got %+v", tr)
		}
		b.finish(small.ID)
	})
}

// What waits for room stands before everything that has to be tried again. That goes on all the same.
func TestStoreRoomHidesNothingSmall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		b.withRoom(1000)
		v.put("small", "small")
		things := []wire.Location{at(there, "small")}
		for i := range 2*mostMoves + 4 {
			path := fmt.Sprintf("large/%02d", i)
			v.putMany(path, 501)
			things = append(things, at(there, path))
		}
		b.hold("copy c_1:large/")
		hasFailed := false
		b.files.before("copy c_1:small", func() error {
			if hasFailed {
				return nil
			}
			hasFailed = true
			time.Sleep(quietLimit) // until all others have found out that there is no room
			return wire.Errorf(wire.CodeRemoteError, "try again")
		})
		tr := b.remove(things...)
		time.Sleep(time.Minute)
		if tr = b.get(tr.ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr)
		}
	})
}

// After a crash everything goes on that has begun, and that has to fit in too. Nobody needs room for what was cancelled
// before it had any. What was cancelled later waits for room to take its copies back.
func TestStoreRoomAfterACrash(t *testing.T) {
	for _, end := range []string{"goes on", "cancelled"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayCopy)
				var folders []wire.Location
				for i := range 5 {
					path := fmt.Sprint("large/", i)
					v.putMany(path, 40)
					folders = append(folders, at(there, path))
				}
				before := v.everything()
				b.files.before("copy ", func() error { time.Sleep(100 * time.Millisecond); return nil })
				b.files.before("take back ", func() error { time.Sleep(100 * time.Millisecond); return nil })
				id := b.remove(folders...).ID
				time.Sleep(2500 * time.Millisecond) // all have begun, because there is room for all
				if n := b.held(); n != 200 {
					t.Errorf("%d objects are being copied, want 200", n)
				}
				b.room = 100
				if end == "cancelled" {
					if _, err := b.Cancel(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}
				b.crash()
				b.files.set(func() { v.mostHeld = 0 })
				if end == "goes on" {
					if tr := b.finish(id); tr.Files.Done != 5 {
						t.Errorf("got %+v, %q", tr, b.problems(id))
					}
				} else {
					time.Sleep(time.Hour)
					b.wantAll(there, before)
				}
				if n := b.held(); n > 100 {
					t.Errorf("%d objects were in memory at one time", n)
				}
				b.wantNoRest(end)
			})
		})
	}
}

// Whoever pauses or cancels something that waits has nothing to wait for.
func TestStoreCancelWithoutRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		b.withRoom(100)
		v.putMany("first", 60)
		v.putMany("second", 60)
		b.files.before("copy c_1:first/000", func() error { time.Sleep(time.Minute); return nil })
		first := b.remove(at(there, "first"))
		time.Sleep(time.Second)
		second := b.remove(at(there, "second"))
		time.Sleep(time.Second)
		for _, do := range []func() (wire.Transfer, error){
			func() (wire.Transfer, error) { return b.Pause(t.Context(), second.ID) },
			func() (wire.Transfer, error) { return b.Resume(t.Context(), second.ID) },
			func() (wire.Transfer, error) { return b.Cancel(t.Context(), second.ID) },
		} {
			tr, err := do()
			if err != nil || len(tr.Warnings) != 0 {
				t.Errorf("got %+v, %v", tr, err)
			}
			time.Sleep(time.Second)
		}
		b.mu.Lock()
		if n := len(b.tooLarge); n > 0 { // each one makes the scheduler read one more item of every transfer
			t.Errorf("%d things wait for room, and nobody wants them any more", n)
		}
		b.mu.Unlock()
		b.finish(first.ID)
		if e := one(t, b.trash("")); e.Path != "first" {
			t.Errorf("got %+v", e)
		}
		left := 0
		b.files.set(func() { left = len(v.objects("second", wire.Folder)) })
		if left != 60 {
			t.Errorf("%d files are left, want 60", left)
		}
		b.wantNoRest("cancelled")
	})
}

func TestGrouped(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 500000: "500,000", 1002003: "1,002,003"} {
		if got := Grouped(n); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
