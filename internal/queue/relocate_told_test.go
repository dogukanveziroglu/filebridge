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

// An object store would make a folder of every name. So a typing error, or the new name of a file, would move things to where
// nobody looks for them. But one question is enough for all things of a transfer, or thousands of files would cost more
// requests than somebody has agreed to.
func TestStoreMoveNeedsItsFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		var files []wire.Location
		for i := range 30 {
			path := fmt.Sprintf("docs/%02d", i)
			v.put(path, "x"+path)
			files = append(files, at(there, path))
		}
		v.put("archive/old", "old")
		before := v.everything()
		asked := func() (n int) {
			n = b.files.count("has folder")
			b.files.set(func() { b.files.calls = nil })
			return n
		}

		tr := b.finish(b.move(at(there, "nowhere"), files[:2]...).ID)
		for _, it := range b.items(tr.ID, wire.ItemFailed) {
			const want = `the target cannot be used: there is no folder "nowhere"; in an object store, a folder goes with the last thing in it, so make it first`
			if e := it.Error; e.Code != wire.CodePathNotFound || e.Details == nil || e.Details.Field != "target" || e.Message != want || it.Attempts != 1 {
				t.Errorf("got %+v, %+v", it, e)
			}
		}
		if tr.Files.Failed != 2 {
			t.Errorf("got %+v", tr.Files)
		}
		b.wantAll(there, before)
		b.wantNoRest("without a folder")
		b.files.set(func() { v.put("nowhere/marker", "") })
		if tr = b.tryAgain(tr.ID); tr.Files.Done != 2 {
			t.Errorf("got %q", b.problems(tr.ID))
		}

		asked()
		if tr = b.finish(b.move(at(there, "archive"), files[2:]...).ID); tr.Files.Done != 28 {
			t.Errorf("got %q", b.problems(tr.ID))
		}
		if n := b.files.count("store "); n > mostMoves { // those that begin together do not know the answer yet
			t.Errorf("%d questions how the bucket keeps what is deleted", n)
		}
		if n := asked(); n != 1 {
			t.Errorf("%d questions for one folder", n)
		}
		// The root is always there, and what stays in its folder proves that.
		b.finish(b.move(at(there, ""), at(there, "archive/old")).ID)
		b.finish(b.renameTo("old", "new", "").ID)
		b.finish(b.renameTo("archive", "archive 2", "").ID)
		b.finish(b.remove(at(there, "new")).ID)
		b.restoreAll()
		if n := asked(); n != 0 {
			t.Errorf("%d questions that nobody needs", n)
		}
		b.wantNoRest("moved")
	})
}

// A service that does not answer that question has not said that there is no folder, and nobody waits for it after a pause.
func TestStoreMoveWithoutAnAnswerAboutItsFolder(t *testing.T) {
	for _, what := range []string{"outage", "pause", "crash"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.bucketed(wire.WayCopy)
			v.put("docs/a", "a")
			v.put("docs/b", "b")
			v.put("archive/old", "old")
			isSilent := true
			b.files.hook = func(ctx context.Context, call string) error {
				if !strings.HasPrefix(call, "has folder") || !b.files.is(func() bool { return isSilent }) {
					return nil
				}
				if what == "outage" {
					b.files.set(func() { v.down = errUnreachable })
					return nil
				}
				<-ctx.Done()
				return ctx.Err()
			}
			tr := b.move(at(there, "archive"), at(there, "docs/a"), at(there, "docs/b"))
			time.Sleep(time.Minute)
			switch what {
			case "outage":
				b.until(tr.ID, "waiting", isWaiting)
			case "crash":
				b.crash()
			default:
				began := time.Now()
				if _, err := b.Pause(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if tr = b.get(tr.ID); len(b.items(tr.ID, wire.ItemQueued)) != 2 || time.Since(began) > time.Second {
					t.Errorf("got %+v after %v", b.items(tr.ID, ""), time.Since(began))
				}
			}
			b.files.set(func() { isSilent, v.down = false, nil })
			if _, err := b.Resume(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			tr = b.finish(tr.ID)
			for _, it := range b.items(tr.ID, "") {
				if it.State != wire.ItemDone || it.Attempts != 0 {
					t.Errorf("%s: got %+v, %+v", what, it, it.Error)
				}
			}
			b.wantAll(there, map[string]string{"archive/a": "a", "archive/b": "b", "archive/old": "old"})
			b.wantNoRest(what)
		})
	}
}

// The commands send no kind. A file keeps its ending all the same if its name is taken, or programs do not know any more what
// it is.
func TestStoreNewNameKeepsTheEnding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		for _, path := range []string{"from/n.txt", "from/v1.2/x", "from/two.txt", "from/two.txt/x", "to/n.txt", "to/v1.2/y", "to/two.txt"} {
			v.put(path, path)
		}
		tr := b.finish(b.move(at(there, "to"), at(there, "from/n.txt"), at(there, "from/v1.2"), at(there, "from/two.txt")).ID)
		b.wantAll(there, map[string]string{
			"to/n.txt": "to/n.txt", "to/v1.2/y": "to/v1.2/y", "to/two.txt": "to/two.txt",
			"to/n (2).txt": "from/n.txt", "to/v1.2 (2)/x": "from/v1.2/x",
			"from/two.txt": "from/two.txt", "from/two.txt/x": "from/two.txt/x", // nobody has said which one is meant
		})
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Source.Path != "from/two.txt" || it.Error.Code != wire.CodeChanged {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		// If the service does not answer, that is no reason for another name, and none to give up.
		b.files.failing("has folder c_1:to/n.txt", 1, wire.Errorf(wire.CodeRemoteUnreachable, "no answer"))
		b.finish(b.move(at(there, "to/v1.2"), at(there, "to/n.txt")).ID)
		b.files.set(func() { v.put("to/n.txt", "new") })
		if tr = b.finish(b.move(at(there, "to/v1.2"), at(there, "to/n.txt")).ID); tr.Files.Done != 1 || one(t, b.items(tr.ID, wire.ItemDone)).Target.Path != "to/v1.2/n (2).txt" {
			t.Errorf("got %+v, %q", b.items(tr.ID, ""), b.problems(tr.ID))
		}
		b.wantNoRest("moved")
	})
}

// hold lets the calls that begin like this wait until the function is called that it returns.
func (b *bench) hold(prefix string) (release func()) {
	gate := make(chan struct{})
	b.files.set(func() {
		hook := b.files.hook
		b.files.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, prefix) {
				select {
				case <-gate:
				case <-ctx.Done():
				}
			}
			if hook == nil {
				return nil
			}
			return hook(ctx, call)
		}
	})
	return func() { close(gate) }
}

// tooLate is the first request after which nobody can give up the deletion of something.
var tooLate = map[wire.Way]string{wire.WayCopy: "remove", wire.WayVersions: "hide"}

// While a deletion still brings something to the trash that nobody can stop, nothing of it can be put back: it would be only
// a part, and look like everything.
func TestStorePutsNothingBackTooEarly(t *testing.T) {
	for _, state := range []string{active, paused, cancelled, "crashed", "removed"} {
		eachWay(t, func(b *bench, v *server, way wire.Way) {
			t := b.t
			before := album(v)
			release := b.hold(tooLate[way] + " c_1:b/photos/b.jpg")
			id := b.remove(at(there, "b/photos"), at(there, "b/one.txt")).ID
			b.until(id, "half done", func(tr wire.Transfer) bool { return tr.InTrash == 1 })
			time.Sleep(time.Minute)
			var err error
			switch state {
			case active:
			case paused:
				_, err = b.Pause(t.Context(), id)
			default:
				_, err = b.Cancel(t.Context(), id)
			}
			if err == nil && state == "removed" {
				err = b.Remove(t.Context(), id)
			}
			if err != nil {
				t.Fatal(err)
			}
			if state == "crashed" {
				b.crash()
			}
			one := []string{b.entry("b/one.txt").ID}
			tries := map[string]func() (wire.Transfer, error){
				"all": func() (wire.Transfer, error) { return b.Restore(t.Context(), id) },
				"one": func() (wire.Transfer, error) { return b.RestoreTrash(t.Context(), one) },
			}
			if state == "removed" {
				delete(tries, "all")
			}
			for what, try := range tries {
				_, err := try()
				e := wantCode(t, err, wire.CodeInUse)
				const want = `nothing of this deletion can be put back yet, because "b/photos" is still on its way to the trash; wait until that has ended, or resume it if it is paused`
				if e.Message != want || (e.Details != nil && e.Details.Transfer == id) != (state != "removed") {
					t.Errorf("%s, %s: got %q, %+v", state, what, e.Message, e.Details)
				}
			}
			release()
			if state == paused {
				if _, err := b.Resume(t.Context(), id); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Hour)
			if state == "removed" {
				b.restoreAll()
			} else if tr := b.finish(b.putBack(id).ID); tr.Files.Done != 2 {
				t.Errorf("%s: got %+v", state, tr.Files)
			}
			b.wantAll(there, before)
			b.wantNoRest(state)
		})
	}
}

// That is so too while the transfer has something else that somebody could still stop, and the reason is the same.
func TestStorePutsNothingBackBesideOthers(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		look, release := b.hold("look for c_1:b/other"), b.hold(tooLate[way]+" c_1:b/photos/b.jpg")
		id := b.remove(at(there, "b/one.txt"), at(there, "b/photos"), at(there, "b/other")).ID
		b.until(id, "one of three is done", func(tr wire.Transfer) bool { return tr.InTrash == 1 })
		time.Sleep(time.Minute)
		if tr := b.get(id); tr.State != wire.TransferActive || tr.Files.Total-tr.Files.Done != 2 || len(tr.Warnings) != 1 {
			t.Fatalf("got %+v", tr)
		}
		_, err := b.RestoreTrash(t.Context(), []string{b.entry("b/one.txt").ID})
		if e := wantCode(t, err, wire.CodeInUse); !strings.HasPrefix(e.Message, `nothing of this deletion can be put back yet, because "b/photos" is still on its way`) {
			t.Errorf("got %q", e.Message)
		}
		release()
		look()
		b.finish(id)
		b.restoreAll()
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// The same for another try of something that was to come back before.
func TestStoreTriesNoWayBackTooEarly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayVersions)
		before := album(v)
		v.kept["b/photos/a.jpg"] = true
		deleted := b.finish(b.remove(at(there, "b/photos"), at(there, "b/one.txt")).ID)
		if deleted.Files.Failed != 1 {
			t.Fatalf("got %+v", deleted.Files)
		}
		b.files.set(func() { v.kept["b/one.txt"] = true })
		back, err := b.RestoreTrash(t.Context(), []string{b.entry("b/one.txt").ID})
		if err != nil || b.finish(back.ID).Files.Failed != 1 {
			t.Fatalf("got %+v, %v", back, err)
		}
		b.files.set(func() { clear(v.kept) })
		release := b.hold("hide c_1:b/photos/a.jpg")
		if _, err := b.Retry(t.Context(), deleted.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if _, err := b.Cancel(t.Context(), deleted.ID); err != nil { // too late
			t.Fatal(err)
		}
		_, err = b.Retry(t.Context(), back.ID)
		if e := wantCode(t, err, wire.CodeInUse); !strings.HasPrefix(e.Message, "nothing of this deletion can be put back yet") || e.Details == nil || e.Details.Transfer != deleted.ID {
			t.Errorf("got %+v", e)
		}
		release()
		time.Sleep(time.Hour)
		if tr := b.tryAgain(back.ID); tr.Files.Done != 1 {
			t.Errorf("got %q", b.problems(tr.ID))
		}
		b.restoreAll()
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// Whoever is in the way of something that nobody can give up any more reads nothing about a cancellation.
func TestStoreInTheWay(t *testing.T) {
	const canCancel, onlyWait = "wait until that has ended, or cancel it. If it was cancelled already, its warnings say what is left to do", "wait until that has ended, or resume it if it is paused"
	for name, test := range map[string]struct {
		way  wire.Way
		call string // at which the first transfer waits
		what string
		path string // which the second one wants to delete
		help string
	}{
		"copies":              {wire.WayCopy, "copy c_1:b/photos/f.jpg", "rename", "b/pictures/a.jpg", canCancel},
		"originals":           {wire.WayCopy, "remove c_1:b/photos/f.jpg", "rename", "b/pictures/a.jpg", onlyWait},
		"the old place":       {wire.WayCopy, "remove c_1:b/photos/f.jpg", "rename", "b/photos/f.jpg", onlyWait},
		"counting":            {wire.WayVersions, "look for c_1:b/photos", "delete", "b/photos/f.jpg", canCancel},
		"hiding":              {wire.WayVersions, "hide c_1:b/photos/f.jpg", "delete", "b/photos/f.jpg", onlyWait},
		"on the way back":     {wire.WayVersions, "show c_1:b/photos/f.jpg", "restore", "b/photos/a.jpg", onlyWait},
		"copied back":         {wire.WayCopy, "remove c_1:b/.filebridge-trash/op/photos/f.jpg", "restore", "b/photos/a.jpg", onlyWait},
		"being copied back":   {wire.WayCopy, "copy c_1:b/.filebridge-trash/op/photos/f.jpg", "restore", "b/photos/a.jpg", canCancel},
		"deleted by copy":     {wire.WayCopy, "remove c_1:b/photos/f.jpg", "delete", "b/photos/f.jpg", onlyWait},
		"to be deleted still": {wire.WayCopy, "copy c_1:b/photos/f.jpg", "delete", "b/photos/f.jpg", canCancel},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				album(b.bucketed(test.way))
				var tr wire.Transfer
				if test.what == "restore" {
					tr = b.finish(b.remove(at(there, "b/photos")).ID)
				}
				release := b.hold(test.call)
				switch test.what {
				case "rename":
					tr = b.renameTo("b/photos", "pictures", "")
				case "delete":
					tr = b.remove(at(there, "b/photos"))
				default:
					tr = b.putBack(tr.ID)
				}
				for _, state := range []string{active, paused, cancelled} {
					time.Sleep(time.Minute)
					var err error
					switch state {
					case paused:
						_, err = b.Pause(t.Context(), tr.ID)
					case cancelled:
						_, err = b.Cancel(t.Context(), tr.ID)
					}
					if err != nil {
						t.Fatal(err)
					}
					if state == cancelled && test.help == canCancel && test.call[:4] == "look" {
						break // nothing has happened, so nothing is in the way
					}
					_, err = newDelete(test.path).make(b)
					if e := wantCode(t, err, wire.CodeInUse); !strings.HasSuffix(e.Message, "; "+test.help) || e.Details.Transfer != tr.ID {
						t.Errorf("%s: got %q", state, e.Message)
					}
				}
				release()
				time.Sleep(time.Hour)
				b.wantNoRest(name)
			})
		})
	}
}

// Of several things at once, the numbers say only how far all of them are together. So an active transfer names each one
// with which it has begun, as a paused one does.
func TestStoreSaysWhatIsOnItsWay(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		album(v)
		look, copied, hidden := b.hold("look for c_1:b/photos"), func() {}, b.hold(tooLate[way]+" c_1:b/")
		if way == wire.WayCopy {
			copied = b.hold("copy c_1:b/")
		}
		id := b.remove(at(there, "b/photos"), at(there, "b/other")).ID
		wants := func(when string, want ...string) {
			t.Helper()
			time.Sleep(time.Minute)
			tr := b.get(id)
			for i := range tr.Warnings {
				tr.Warnings[i] = plainPath(tr.Warnings[i])
			}
			if slices.Sort(tr.Warnings); tr.State != wire.TransferActive || !slices.Equal(tr.Warnings, want) {
				t.Errorf("%s: got %s, %q, want %q", when, tr.State, tr.Warnings, want)
			}
		}
		const other, photos = `Copies of "b/other" can be at "b/.filebridge-trash/op/other" already. The originals are all there.`, `Copies of "b/photos" can be at "b/.filebridge-trash/op/photos" already. The originals are all there.`
		if way == wire.WayCopy {
			wants("one is counted", other)
			look()
			wants("both are copied", other, photos)
			copied()
			wants("the originals go", `All of "b/other" is at its new place, and originals can still be at the old one.`, `All of "b/photos" is at its new place, and originals can still be at the old one.`)
		} else {
			wants("one is counted", `"b/other" is on its way to the trash.`)
			look()
			wants("both are hidden", `"b/other" is on its way to the trash.`, `"b/photos" is on its way to the trash.`)
		}
		hidden()
		if tr := b.finish(id); len(tr.Warnings) != 0 {
			t.Errorf("at the end: got %q", tr.Warnings)
		}
		b.wantNoRest("deleted")
	})
}

// What is cancelled can still have to wait for room before its copies go, or its originals.
func TestStoreSaysThatItWaitsForRoom(t *testing.T) {
	for call, want := range map[string]string{
		"copy":   `The copies of %q go as soon as other large folders are done. The originals are all there.`,
		"remove": `All of %q is at its new place, and the originals go as soon as other large folders are done.`,
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.bucketed(wire.WayCopy)
			ids := map[string]string{}
			for _, path := range []string{"one", "two"} {
				b.files.set(func() { v.putMany(path, 60) }) // the other one is on its way already
				b.hold(call + " c_1:" + path + "/030")      // until the crash
				ids[path] = b.renameTo(path, path+" b", "").ID
			}
			time.Sleep(time.Minute)
			b.room = 100
			b.crash()
			b.files.set(func() { b.files.hook = nil })
			b.files.waiting("copy ")
			b.files.waiting("remove ")
			b.files.waiting("take back ")
			for _, id := range ids {
				if _, err := b.Cancel(t.Context(), id); err != nil {
					t.Fatal(err)
				}
			}
			// Nothing goes for two minutes after a start. Then one of the two has to wait for the other.
			waits := func(path string) bool {
				return slices.Equal(b.get(ids[path]).Warnings, []string{fmt.Sprintf(want, path)})
			}
			for begin := time.Now(); waits("one") == waits("two"); time.Sleep(time.Second) {
				if time.Since(begin) > 10*time.Minute {
					t.Fatalf("%s: nobody says that it waits, but %q and %q", call, b.get(ids["one"]).Warnings, b.get(ids["two"]).Warnings)
				}
			}
			time.Sleep(time.Hour)
			for path, id := range ids {
				if got := b.get(id).Warnings; len(got) != 0 {
					t.Errorf("%s of %s: got %q", call, path, got)
				}
			}
			b.wantNoRest(call)
		})
	}
}

// Something else can be on its way to a name for hours. Whoever waits for the name says so.
func TestStoreSaysThatItWaitsForAName(t *testing.T) {
	for _, state := range []string{active, paused} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				album(b.bucketed(wire.WayCopy))
				release := func() {}
				if state == active {
					release = b.hold("copy c_1:b/photos")
				} else {
					b.files.waiting("copy c_1:b/photos")
				}
				first := b.renameTo("b/photos", "new", "")
				time.Sleep(1500 * time.Millisecond)
				if state == paused {
					if _, err := b.Pause(t.Context(), first.ID); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Minute)
				}
				b.mu.Lock()
				working := len(b.runs)
				b.mu.Unlock()
				if working > 0 != (state == active) {
					t.Fatalf("%d steps are at work", working)
				}
				second, third := b.renameTo("b/one.txt", "new", wire.KeepBoth), b.renameTo("b/other", "new", wire.KeepBoth)
				time.Sleep(time.Minute + time.Second/2) // and never in the moment in which they look
				var served uint64
				for range 60 {
					tr := b.get(second.ID)
					const want = `"b/one.txt" waits, because something else is on its way to the name "new"; wait until that has ended, or cancel this and choose another name`
					if tr.State != wire.TransferWaiting || tr.Reason == nil || tr.Reason.Code != wire.CodeInUse || tr.Reason.Message != want {
						t.Fatalf("got %+v, %+v", tr, tr.Reason)
					}
					time.Sleep(time.Minute)
					b.mu.Lock()
					served = b.served
					b.mu.Unlock()
				}
				if served > 2*4*60 {
					t.Errorf("there were %d steps in an hour", served)
				}
				if _, err := b.Cancel(t.Context(), third.ID); err != nil {
					t.Fatal(err)
				}
				if it := one(t, b.items(third.ID, "")); it.State != wire.ItemCancelled || it.Error != nil {
					t.Errorf("cancelled: got %+v, %+v", it, it.Error)
				}
				if state == paused {
					if _, err := b.Resume(t.Context(), first.ID); err != nil {
						t.Fatal(err)
					}
				}
				copies := b.hold("copy c_1:b/one.txt")
				release()
				b.finish(first.ID)
				time.Sleep(2 * time.Minute)
				if it := one(t, b.items(second.ID, "")); it.State != wire.ItemMoving || it.Error != nil { // it has the name, so it waits for nothing
					t.Errorf("at work: got %+v, %+v", it, it.Error)
				}
				copies()
				if tr := b.finish(second.ID); tr.Files.Done != 1 || !slices.Equal(tr.Warnings, []string{`"new" exists already there, so it is called "new (2)" now.`}) {
					t.Errorf("got %+v, %q", tr, b.problems(second.ID))
				}
				for _, it := range b.items(second.ID, "") {
					if it.Attempts != 0 || it.Error != nil {
						t.Errorf("got %+v, %+v", it, it.Error)
					}
				}
				b.wantNoRest(state)
			})
		})
	}
}

// What has waited for its server says so only until the work goes on, which can take hours.
func TestStoreForgetsThatItHasWaited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		album(b.bucketed(wire.WayCopy))
		crashed := b.crashAt("remove c_1:b/photos/b.jpg #1", new([]string))
		id := b.renameTo("b/photos", "new", "").ID
		<-crashed
		b.crash()
		time.Sleep(time.Minute + time.Second/2) // the queue tries it again at each half minute
		if it := one(t, b.items(id, "")); it.State != wire.ItemQueued || it.Error == nil || it.Error.Code != wire.CodeRemoteTimeout {
			t.Errorf("after the crash: got %+v, %+v", it, it.Error)
		}
		release := b.hold("remove c_1:")
		time.Sleep(5 * time.Minute)
		if it := one(t, b.items(id, "")); it.State != wire.ItemMoving || it.Error != nil {
			t.Errorf("at work: got %+v, %+v", it, it.Error)
		}
		release()
		b.finish(id)
		b.wantNoRest("moved")
	})
}

// Without an object store a rename needs no time. But a server can leave open for a while how one has ended, and then nobody
// has the name.
func TestLongWaitForARename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for _, path := range []string{"one", "two", "three"} {
			b.files.servers[there].put(path, path)
		}
		began := time.Now()
		b.files.before("move c_1:one", func() error {
			if time.Since(began) < time.Hour {
				return wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork)
			}
			return nil
		})
		ids := []string{b.renameTo("one", "new", wire.KeepBoth).ID}
		time.Sleep(time.Second)
		ids = append(ids, b.renameTo("two", "new", wire.KeepBoth).ID, b.renameTo("three", "new", wire.KeepBoth).ID)
		time.Sleep(time.Second / 2) // so that nobody looks in the moment in which this test does
		looks := b.files.count("look ")
		for range 50 {
			time.Sleep(time.Minute)
			for i, path := range []string{"two", "three"} {
				tr, want := b.get(ids[i+1]), fmt.Sprintf(`%q waits, because something else is on its way to the name "new"`, path)
				if tr.State != wire.TransferWaiting || tr.Reason == nil || !strings.HasPrefix(tr.Reason.Message, want) {
					t.Fatalf("got %+v, %+v", tr, tr.Reason)
				}
			}
		}
		if looks = b.files.count("look ") - looks; looks > 2*4*50 {
			t.Errorf("the server was asked %d times in 50 minutes", looks)
		}
		for _, id := range ids {
			if tr := b.finish(id); tr.Files.Done != 1 {
				t.Errorf("got %+v, %q", tr, b.problems(id))
			}
		}
		b.clean(t)
	})
}

// Many things of one transfer can want the same name. Each of them waits only as long as the one before it needs, and that is
// nothing that anybody has to read.
func TestStoreManyWithOneName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		v.put("all/x", "x")
		const files = 40
		var things []wire.Location
		for i := range files {
			path := fmt.Sprintf("%02d/cover.jpg", i)
			v.put(path, path)
			things = append(things, at(there, path))
		}
		b.files.before("copy c_1:", func() error { time.Sleep(time.Second / 3); return nil })
		began := time.Now()
		tr := b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(things...), Target: new(at(there, "all")), OnConflict: wire.KeepBoth}).ID)
		if took := time.Since(began); tr.Files.Done != files || took > 2*files*time.Second {
			t.Errorf("got %+v, %q after %v", tr, b.problems(tr.ID), took)
		}
	})
}

// Nothing is in the trash folder of a bucket that only hides things, so whoever empties the trash reads about what he knows.
func TestStoreNamesWhatIsInUse(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		album(v)
		release := b.hold(tooLate[way] + " c_1:b/photos/b.jpg")
		id := b.remove(at(there, "b/photos"), at(there, "b/one.txt")).ID
		b.until(id, "half done", func(tr wire.Transfer) bool { return tr.InTrash == 1 })
		want := map[wire.Way]string{wire.WayCopy: `"b/.filebridge-trash/op" cannot`, wire.WayVersions: `"b/one.txt" cannot`}[way]
		_, err := b.EraseTrash(t.Context(), b.all(wire.TrashFilter{}))
		if e := wantCode(t, err, wire.CodeInUse); !strings.HasPrefix(plainPath(e.Message), want) {
			t.Errorf("got %q", e.Message)
		}
		b.exec("UPDATE trash SET problem = ? WHERE path = 'b/one.txt'", packReason(&wire.ErrorPayload{Code: wire.CodePathNotFound}))
		_, err = b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("b/one.txt").ID}})
		if e := wantCode(t, err, wire.CodeInUse); way == wire.WayVersions && !strings.HasPrefix(e.Message, want) {
			t.Errorf("got %q", e.Message)
		}
		release()
		b.finish(id)
	})
}
