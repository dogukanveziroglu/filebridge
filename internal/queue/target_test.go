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

// A backend that cannot say where a disk is mounted, or whether something is still there, must
// not compile.
var _ interface {
	Folder(ctx context.Context, at wire.Location) (mount string, err error)
	Has(ctx context.Context, at wire.Location) (bool, error)
} = Files(nil)

// mountDisk puts the target on a disk of its own that is mounted at "usb".
func (b *bench) mountDisk() *server {
	v := b.files.servers[there]
	v.mount = "/usb"
	v.below = newFake(there).servers[there]
	v.below.mount = "/"
	v.folders["usb"], v.below.folders["usb"] = true, true
	return v
}

// marker returns the path of a marker on the disk that is there, or "".
func (v *server) marker() string {
	for path, d := range v.files {
		if d.text == markerText {
			return path
		}
	}
	return ""
}

// sayNothing makes the disk that of a server, which does not tell where it is mounted.
func (v *server) sayNothing() { v.mount, v.below.mount = "", "" }

// unmounting is a case of TestUnmountAtEveryPoint.
type unmounting struct {
	target  string
	restart bool
	server  bool // the disk is that of a server
	noHas   bool
	vague   bool // see server
}

// TestUnmountAtEveryPoint takes the disk of the target away at the first call to a server, then
// in another run at the second one, and so on. Nothing is reported as done that is not on the
// disk, and once the disk is back, all files arrive.
func TestUnmountAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, test := range []unmounting{
		{target: "usb"}, {target: "usb/backup", restart: true},
		{target: "usb/backup", server: true}, {target: "usb", restart: true, server: true, noHas: true},
		{target: "usb/backup", server: true, noHas: true, vague: true},
	} {
		t.Run(fmt.Sprintf("%+v", test), func(t *testing.T) {
			t.Parallel()
			points := copyWithUnmount(t, test, "")
			if len(points) < 20 {
				t.Errorf("only %d points", len(points))
			}
			if test.server {
				// Before the folder m is there and written down, nothing could be missing.
				points = points[slices.Index(points, "mkdir c_1:"+test.target+"/d #1"):]
			} else if test.target == "usb" {
				// Before that, it has never seen the disk, and nobody could know that there is one.
				points = points[slices.Index(points, "folder c_1:usb #1")+1:]
			}
			for _, point := range points {
				t.Run(point, func(t *testing.T) {
					t.Parallel()
					copyWithUnmount(t, test, point)
				})
			}
		})
	}
}

func copyWithUnmount(t *testing.T, test unmounting, point string) (points []string) {
	target := test.target
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, disk := b.files.servers[here], b.mountDisk()
		if test.server {
			disk.sayNothing()
		}
		disk.noHas, disk.vague = test.noHas, test.vague
		disk.below.vague = test.vague
		disk.folders[target] = true
		files := []string{"d/a", "d/e/b", "x"}
		for _, path := range files {
			source.put(path, "content of "+path)
		}
		source.put("m/", "")
		gone := make(chan bool, 1)
		passed := map[string]int{}
		b.files.hook = func(_ context.Context, call string) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			passed[call]++
			now := fmt.Sprint(call, " #", passed[call])
			points = append(points, now)
			if now == point {
				disk.swapDisk()
				gone <- true
			}
			if call == "after upload c_1:"+target+"/x" && passed[call] == 1 {
				return wire.Errorf(wire.CodeRemoteError, "broken") // so that there is something to discard
			}
			return nil
		}
		tr := b.create("", at(there, target), at(here, "m"), at(here, "d"), at(here, "x"))
		if point == "" {
			b.finish(tr.ID)
			return
		}
		select {
		case <-gone:
		case <-time.After(time.Minute):
			// Which file is asked for depends on which one was done last.
			if !strings.HasPrefix(point, "has ") && !strings.HasPrefix(point, "stat ") {
				t.Fatalf("the point %s was not reached", point)
			}
			return
		}
		if test.restart {
			b.crash()
		}
		time.Sleep(10 * time.Minute)
		b.files.set(func() {
			for path, d := range disk.files {
				// If the engine crashes in the same moment too, nobody deletes the marker there.
				if d.text != markerText || !test.restart || !strings.HasPrefix(point, "mark ") {
					t.Errorf("unmounted at %s: %s is on the disk below", point, path)
				}
			}
		})
		got := b.get(tr.ID)
		for _, it := range b.items(tr.ID, wire.ItemDone) {
			if disk.below.files[it.Target.Path] == nil {
				t.Errorf("unmounted at %s: %s is done, but not on the disk", point, it.Target.Path)
			}
		}
		// The transfer can fail only if it has never seen the disk.
		if got.State != wire.TransferWaiting && got.Files.Done != 3 && got.Files.Failed != 3 {
			t.Errorf("unmounted at %s: %+v, %+v", point, got, got.Reason)
		}
		b.files.set(disk.swapDisk)
		if got.State == wire.TransferFinished && got.Files.Failed > 0 {
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
		}
		if got = b.finish(tr.ID); got.Files != (wire.FileCounts{Total: 3, Done: 3}) {
			t.Errorf("unmounted at %s, then mounted: %+v, failed %+v", point, got, b.items(tr.ID, wire.ItemFailed))
		}
		for _, it := range b.items(tr.ID, "") {
			if it.Attempts != 0 && it.Source.Path != "x" && !test.restart { // a crash can cost one
				t.Errorf("unmounted at %s: that has cost an attempt: %+v", point, it)
			}
		}
		want := map[string]string{"usb/": "", target + "/d/": "", target + "/d/e/": "", target + "/m/": "", target + "/": ""}
		for _, path := range files {
			want[target+"/"+path] = "content of " + path
		}
		// The disk of a server can go away after the last file. If it does so just before the marker is
		// deleted, nobody notices.
		if left := disk.marker(); left != "" && test.server && got.Files.Done == 3 {
			told := slices.ContainsFunc(got.Warnings, func(w string) bool { return strings.Contains(w, left) })
			if !told && point != "discard c_1:"+target+"/marker #1" {
				t.Errorf("unmounted at %s: %s is left, and the warnings are %q", point, left, got.Warnings)
			}
			want[left] = markerText
		}
		b.wantTree(there, want)
		if t.Failed() {
			t.Logf("unmounted at %s; all calls: %s", point, strings.Join(b.files.calls, ", "))
		}
	})
	return points
}

// Nobody can say what became of the disk of a transfer that was cancelled. If it comes back,
// the rest of the upload is still deleted.
func TestCancelWithoutDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.mountDisk()
		b.files.slowly()
		b.files.servers[here].put("a", strings.Repeat("x", 100))
		tr := b.create("", at(there, "usb"), at(here, "a"))
		time.Sleep(10 * time.Second)
		b.files.set(disk.swapDisk)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		b.files.set(disk.swapDisk)
		if len(b.files.temporary()) != 1 {
			t.Error("the unfinished copy is not on the disk any more")
		}
		time.Sleep(longestPause + time.Second)
		b.wantTree(there, map[string]string{"usb/": ""})
	})
}

// On a server nobody can tell one disk from another, but the target folder is missing. It was
// there when the folders were read, and it is not made again.
func TestTargetThatGoesAwayWhileReading(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			target := b.files.servers[there]
			target.put("disk/backup/", "")
			var from []wire.Location
			for i := range 20 {
				b.files.servers[here].put(fmt.Sprintf("d%02d/f", i), "content")
				from = append(from, at(here, fmt.Sprintf("d%02d", i)))
			}
			b.files.hook = func(context.Context, string) error { time.Sleep(time.Second); return nil }
			tr := b.create("", at(there, "disk/backup"), from...)
			time.Sleep(10 * time.Second)
			b.files.set(func() { delete(target.folders, "disk/backup") })
			if restart {
				b.crash()
			}
			time.Sleep(time.Hour)
			tr = b.get(tr.ID)
			if tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodePathNotFound || tr.Files.Failed != 0 {
				t.Errorf("restart %v: got %+v, %+v", restart, tr, tr.Reason)
			}
			b.wantTree(there, map[string]string{"disk/": ""})
			b.files.set(func() { target.folders["disk/backup"] = true })
			if tr = b.finish(tr.ID); tr.Files.Done != 20 {
				t.Errorf("restart %v: got %+v", restart, tr.Files)
			}
		})
	}
}

// The same while the folders are made. MakeFolder would make the target too.
func TestTargetThatGoesAwayWhileMaking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		target := b.files.servers[there]
		target.put("disk/backup/", "")
		for i := range 5 {
			b.files.servers[here].put(fmt.Sprintf("d/%d/", i), "")
		}
		made := 0
		b.files.hook = func(_ context.Context, call string) error {
			if call != "after mkdir" {
				return nil
			}
			b.files.set(func() {
				if made++; made == 2 {
					target.folders, target.files = map[string]bool{"": true, "disk": true}, map[string]*data{}
				}
			})
			return nil
		}
		tr := b.create("", at(there, "disk/backup"), at(here, "d"))
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodePathNotFound {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		b.wantTree(there, map[string]string{"disk/": ""})
	})
}

// A disk that goes away twice, each time just before a folder is made. After the first time, some
// of the folders are on the disk below too, and prove nothing any more.
func TestServerDiskThatGoesAwayTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.mountDisk()
		disk.sayNothing()
		b.files.servers[here].put("a/x/1", "1")
		b.files.servers[here].put("b/y/2", "2")
		b.files.servers[here].put("c/", "")
		b.files.servers[here].put("other/a/", "") // goes into the first a
		left := []string{"mkdir c_1:usb/a/x", "mkdir c_1:usb/b/y"}
		b.files.hook = func(_ context.Context, call string) error {
			b.files.set(func() {
				if len(left) > 0 && call == left[0] {
					left = left[1:]
					disk.swapDisk()
				}
			})
			return nil
		}
		tr := b.create(wire.Skip, at(there, "usb"), at(here, "a"), at(here, "b"), at(here, "c"), at(here, "other/a"))
		for i := range 2 {
			time.Sleep(10 * time.Minute)
			if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodePathNotFound {
				t.Fatalf("without the disk for the %d. time: %+v, %+v", i+1, got, got.Reason)
			}
			b.files.set(disk.swapDisk)
		}
		if got := b.finish(tr.ID); got.Files.Done != 2 || len(disk.below.files) != 0 {
			t.Errorf("got %+v, and on the disk below %v", got.Files, disk.below.tree())
		}
		b.wantTree(there, map[string]string{"usb/": "", "usb/a/": "", "usb/a/x/": "", "usb/a/x/1": "1", "usb/b/": "", "usb/b/y/": "", "usb/b/y/2": "2", "usb/c/": ""})
	})
}

// The disk goes away just before the first byte of a file is written, and is soon back. By then the
// unfinished copy on the disk below is deleted.
func TestShortUnmount(t *testing.T) {
	for _, server := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			disk := b.mountDisk()
			if server {
				disk.sayNothing()
			}
			b.files.servers[here].put("a", "a")
			b.files.servers[here].put("m/", "")
			swapped := false
			b.files.hook = func(_ context.Context, call string) error {
				b.files.set(func() {
					if call == "put c_1:usb/a" && !swapped {
						swapped = true
						disk.swapDisk()
					}
				})
				return nil
			}
			tr := b.create("", at(there, "usb"), at(here, "m"), at(here, "a"))
			time.Sleep(time.Second)
			b.files.set(disk.swapDisk)
			if got := b.finish(tr.ID); got.Files.Done != 1 || !swapped {
				t.Errorf("got %+v", got)
			}
			b.wantTree(there, map[string]string{"usb/": "", "usb/m/": "", "usb/a": "a"})
			if len(disk.below.files) != 0 {
				t.Errorf("server %v: on the disk below: %v", server, disk.below.tree())
			}
		})
	}
}

// What the disk below has under the name of a file says nothing about the file. And if its copy was
// complete before the disk has gone, it is still good when the disk is back.
func TestUnmountBeforeTheRename(t *testing.T) {
	t.Parallel()
	for _, server := range []bool{false, true} {
		for call, uploads := range map[string]int{"upload c_1:usb/a": 2, "commit c_1:usb/a": 1, "rename c_1:usb/a": 1} {
			for _, taken := range []bool{false, true} {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					disk := b.mountDisk()
					if server {
						disk.sayNothing()
					}
					if taken {
						disk.below.put("usb/a", "of somebody else")
					}
					b.files.servers[here].put("a", "a")
					b.files.servers[here].put("m/", "")
					swapped := false
					b.files.hook = func(_ context.Context, now string) error {
						b.files.set(func() {
							if now == call && !swapped {
								swapped = true
								disk.swapDisk()
							}
						})
						return nil
					}
					tr := b.create(wire.Skip, at(there, "usb"), at(here, "m"), at(here, "a"))
					time.Sleep(time.Hour)
					if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Files.Skipped != 0 {
						t.Errorf("server %v, %s, taken %v: got %+v", server, call, taken, got)
					}
					b.files.set(disk.swapDisk)
					b.finish(tr.ID)
					if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemDone || it.Attempts != 0 || b.files.count("upload") != uploads {
						t.Errorf("server %v, %s, taken %v: %d uploads, got %+v, %+v", server, call, taken, b.files.count("upload"), it, it.Error)
					}
					b.wantTree(there, map[string]string{"usb/": "", "usb/m/": "", "usb/a": "a"})
				})
			}
		}
	}
}

// Whoever deletes or renames some of the files during the copy does not stop it.
func TestFilesThatAreTakenAway(t *testing.T) {
	t.Parallel()
	for _, rename := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			target := b.files.servers[there]
			for i := range 40 {
				b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "content")
			}
			b.files.slowly()
			tr := b.create("", at(there, ""), at(here, "d"))
			a := b.listen(0)
			taken := 0
			for {
				time.Sleep(time.Second)
				got := b.get(tr.ID)
				if got.State == wire.TransferFinished || got.State == wire.TransferWaiting {
					break
				}
				// Always the last one, which is the first that the queue asks for.
				done := b.items(tr.ID, wire.ItemDone)
				if len(done) < 2 {
					continue
				}
				path := done[len(done)-1].Target.Path
				b.files.set(func() {
					if d := target.files[path]; d != nil {
						taken++
						delete(target.files, path)
						if rename {
							target.files[path+" of mine"] = d
						}
					}
				})
			}
			if got := b.get(tr.ID); got.Files.Done != 40 || taken < 5 {
				t.Errorf("%d were taken away: %+v", taken, got.Files)
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, seen := range a.changed {
				if seen.State == wire.TransferWaiting {
					t.Errorf("it waits: %+v", seen.Reason)
				}
			}
		})
	}
}

// If nothing is left at the target, nobody can tell it from the folder below a disk. The user
// can, and says so with a pause.
func TestAllFilesAreTakenAway(t *testing.T) {
	t.Parallel()
	newTransfer := func(t *testing.T) (*bench, *server, string) {
		b := newBench(t)
		disk := b.mountDisk()
		disk.sayNothing()
		for i := range 20 {
			b.files.servers[here].put(fmt.Sprintf("%02d", i), "content")
		}
		b.files.slowly()
		var from []wire.Location
		for i := range 20 {
			from = append(from, at(here, fmt.Sprintf("%02d", i)))
		}
		tr := b.create("", at(there, "usb"), from...)
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		return b, disk, tr.ID
	}
	waits := func(b *bench, id string) {
		b.t.Helper()
		time.Sleep(time.Hour)
		if got := b.get(id); got.State != wire.TransferWaiting || !strings.Contains(got.Reason.Message, "pause the transfer and resume it") {
			b.t.Fatalf("got %+v, %+v", got, got.Reason)
		}
	}
	pauseAndResume := func(b *bench, id string, meanwhile func()) {
		b.t.Helper()
		if _, err := b.Pause(b.t.Context(), id); err != nil {
			b.t.Fatal(err)
		}
		time.Sleep(time.Hour)
		meanwhile()
		if _, err := b.Resume(b.t.Context(), id); err != nil {
			b.t.Fatal(err)
		}
	}

	// taking makes a program take away every finished file at once, and the marker if it takes all.
	taking := func(b *bench, disk *server, all bool) {
		b.files.set(func() {
			slow := b.files.hook
			b.files.hook = func(ctx context.Context, call string) error {
				b.files.set(func() {
					for path, d := range disk.files {
						if !strings.HasSuffix(path, ".partial") || all && d.text == markerText {
							delete(disk.files, path)
						}
					}
				})
				return slow(ctx, call)
			}
		})
	}
	t.Run("by a program that moves them on", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, disk, id := newTransfer(t)
			taking(b, disk, false)
			a := b.listen(0)
			if got := b.finish(id); got.Files.Done != 20 || len(got.Warnings) != 0 {
				t.Errorf("got %+v, %q", got.Files, got.Warnings)
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, seen := range a.changed {
				if seen.State == wire.TransferWaiting {
					t.Errorf("it waits: %+v", seen.Reason)
				}
			}
		})
	})
	t.Run("by a program that takes everything", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, disk, id := newTransfer(t)
			taking(b, disk, true)
			waits(b, id)
			// Another try is not yet an answer.
			if _, err := b.Resume(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			waits(b, id)
			pauseAndResume(b, id, b.crash)
			if got := b.finish(id); got.Files.Done != 20 || len(got.Warnings) != 0 {
				t.Errorf("got %+v, %q", got.Files, got.Warnings)
			}
		})
	})
	t.Run("with their disk", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, disk, id := newTransfer(t)
			b.files.set(disk.swapDisk)
			waits(b, id)
			// The pause was only for the way to the disk, and the next time nothing goes below either.
			pauseAndResume(b, id, func() { b.files.set(disk.swapDisk) })
			done := b.get(id).Files.Done
			b.until(id, "further", func(t wire.Transfer) bool { return t.Files.Done > done })
			b.files.set(disk.swapDisk)
			waits(b, id)
			if len(disk.files) != 0 {
				t.Errorf("on the disk below: %v", disk.tree())
			}
			b.files.set(disk.swapDisk)
			if got := b.finish(id); got.Files.Done != 20 {
				t.Errorf("got %+v", got.Files)
			}
		})
	})
}

// A server that has no answer about any of the files does not end the transfer for that, and is not
// asked again and again.
func TestNoTraceWithAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		for i := range 20 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "content")
		}
		tr := b.create("", at(there, ""), at(here, "d"))
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		b.crash()
		asked := 0
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				if !strings.HasPrefix(call, "has") || asked > 10000 {
					return nil
				}
				asked++
				return wire.Errorf(wire.CodeRemoteDenied, "not allowed")
			}
		})
		tr = b.finish(tr.ID)
		if tr.Files.Failed == 0 || asked > 5000 {
			t.Errorf("asked %d times, got %+v", asked, tr.Files)
		}
		if it := b.items(tr.ID, wire.ItemFailed)[0]; it.Error.Message != "not allowed" || it.Attempts != 3 {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
	})
}

// If a target takes no marker, the files have to do. If the server gives no answer about some of
// them, the others count.
func TestTraceWithoutAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].noMark = true
		for i := range 20 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "content")
		}
		asked := 0
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "upload") {
				time.Sleep(time.Second)
			}
			if call != "has c_1:d/11" && call != "has c_1:d/15" {
				return nil
			}
			b.files.set(func() { asked++ })
			return wire.Errorf(wire.CodeRemoteDenied, "not allowed")
		}
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		for _, it := range b.items(tr.ID, "") {
			if it.State != wire.ItemDone || it.Attempts != 0 {
				t.Errorf("got %+v, %+v", it, it.Error)
			}
		}
		if asked == 0 {
			t.Error("nobody has asked for these files")
		}
	})
}

// The disk below the mount point has the same files and folders, from an earlier copy that was made
// when the right disk was missing. And another disk can come to the same place. Names prove nothing.
// The disk goes away just before a copy gets its name, and the disk below has the same file from
// an earlier copy. Commit cannot tell it from its own work.
func TestSameFileOnAnotherDisk(t *testing.T) {
	t.Parallel()
	for _, server := range []bool{false, true} {
		for _, call := range []string{"commit c_1:usb/a", "rename c_1:usb/a"} {
			for _, onConflict := range []string{wire.KeepBoth, wire.Skip} {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					disk := b.mountDisk()
					if server {
						disk.sayNothing()
					}
					disk.below.put("usb/a", "a")
					b.files.servers[here].put("a", "a")
					swapped := false
					b.files.hook = func(_ context.Context, now string) error {
						b.files.set(func() {
							if now == call && !swapped {
								swapped = true
								disk.swapDisk()
							}
						})
						return nil
					}
					tr := b.create(onConflict, at(there, "usb"), at(here, "a"))
					time.Sleep(time.Hour)
					if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Files.Done != 0 {
						t.Errorf("server %v, %s, %s: without the disk %+v", server, call, onConflict, got)
					}
					b.files.set(disk.swapDisk)
					b.finish(tr.ID)
					b.wantTree(there, map[string]string{"usb/": "", "usb/a": "a"})
				})
			}
		}
	}
}

// The disk is away while the engine reads which names the target has. Those of the disk below
// must not decide what is left out.
func TestNamesOfAnotherDisk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.mountDisk()
		for i := range 10 {
			path := fmt.Sprintf("p/%02d/a", i)
			b.files.servers[here].put(path, "a")
			disk.below.put("usb/"+path, "a")
			disk.put(fmt.Sprintf("usb/p/%02d/", i), "")
		}
		swapped := false
		b.files.hook = func(_ context.Context, now string) error {
			time.Sleep(time.Second)
			b.files.set(func() {
				if strings.HasPrefix(now, "list c_1:usb/p/05") && !swapped {
					swapped = true
					disk.swapDisk()
				}
			})
			return nil
		}
		tr := b.create(wire.Skip, at(there, "usb"), at(here, "p"))
		time.Sleep(time.Hour)
		b.files.set(disk.swapDisk)
		if got := b.finish(tr.ID); got.Files.Done != 10 || got.Files.Skipped != 0 {
			t.Errorf("got %+v", got.Files)
		}
	})
}

func TestSameNamesOnAnotherDisk(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(disk *server){
		"server":                       func(disk *server) { disk.sayNothing() },
		"FTP server":                   func(disk *server) { disk.sayNothing(); disk.noHas, disk.vague = true, true },
		"other disk at the same place": func(disk *server) { disk.below.mount = disk.mount },
	} {
		for _, onConflict := range []string{wire.KeepBoth, wire.Skip} {
			t.Run(name+" "+onConflict, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					disk := b.mountDisk()
					prepare(disk)
					want := map[string]string{"usb/": "", "usb/photos/": "", "usb/docs/": ""}
					disk.put("usb/photos/", "")
					disk.put("usb/docs/", "")
					for i := range 40 {
						path := fmt.Sprintf("%s/%02d", []string{"photos", "docs"}[i%2], i)
						b.files.servers[here].put(path, "content")
						disk.below.put("usb/"+path, "earlier")
						want["usb/"+path] = "content"
					}
					b.files.slowly()
					tr := b.create(onConflict, at(there, "usb"), at(here, "photos"), at(here, "docs"))
					if onConflict == wire.KeepBoth {
						want = map[string]string{"usb/": "", "usb/photos/": "", "usb/docs/": "", "usb/photos (2)/": "", "usb/docs (2)/": ""}
						for i := range 40 {
							want[fmt.Sprintf("usb/%s (2)/%02d", []string{"photos", "docs"}[i%2], i)] = "content"
						}
						disk.below.put("usb/photos (2)/", "")
						disk.below.put("usb/docs (2)/", "")
					}
					b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done >= 8 })
					earlier := disk.below.tree()
					b.files.set(disk.swapDisk)
					time.Sleep(time.Hour)
					if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodePathNotFound || !strings.Contains(got.Reason.Message, "pause the transfer and resume it") {
						t.Errorf("without the disk: %+v, %+v", got, got.Reason)
					}
					b.wantTree(there, earlier)
					b.files.set(disk.swapDisk)
					if got := b.finish(tr.ID); got.Files.Done != 40 {
						t.Errorf("afterwards: %+v", got.Files)
					}
					b.wantTree(there, want)
				})
			})
		}
	}
}

// Another disk comes to the same place while the folders are made. None of them may go there.
func TestOtherDiskWhileMaking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		disk := b.mountDisk()
		disk.below.mount = disk.mount
		for i := range 5 {
			b.files.servers[here].put(fmt.Sprintf("d/%d/", i), "")
		}
		made := 0
		b.files.hook = func(_ context.Context, call string) error {
			b.files.set(func() {
				if call == "after mkdir" {
					if made++; made == 2 {
						disk.swapDisk()
					}
				}
			})
			return nil
		}
		tr := b.create("", at(there, "usb"), at(here, "d"))
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodePathNotFound {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		b.wantTree(there, map[string]string{"usb/": ""})
		b.files.set(disk.swapDisk)
		b.finish(tr.ID)
		b.wantTree(there, map[string]string{"usb/": "", "usb/d/": "", "usb/d/0/": "", "usb/d/1/": "", "usb/d/2/": "", "usb/d/3/": "", "usb/d/4/": ""})
	})
}

// The disk of a server is away for one call and is back before the queue asks for it.
func TestDiskThatIsAwayForAMoment(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"mark c_1:usb/marker", "mkdir c_1:usb/d/e", "mkdir c_1:usb/d/e/empty", "discard c_1:usb/d/e/b"} {
		for _, isFTP := range []bool{false, true} {
			if isFTP && strings.HasSuffix(call, "empty") {
				continue // nobody would notice, because such a server does not say that a folder is missing
			}
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				disk := b.mountDisk()
				disk.sayNothing()
				disk.noHas, disk.vague = isFTP, isFTP
				b.files.servers[here].put("d/a", "a")
				b.files.servers[here].put("d/e/b", "content of b")
				b.files.servers[here].put("d/e/empty/", "")
				away, broken := false, false
				b.files.hook = func(_ context.Context, now string) error {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					if now == call && !away {
						away = true
						disk.swapDisk()
					} else if away && disk.below.folders["usb"] && strings.HasPrefix(now, "after "+strings.Fields(call)[0]) {
						disk.swapDisk()
						away = false
						call = "" // once is enough
					}
					if now == "after upload c_1:usb/d/e/b" && !broken {
						broken = true
						return wire.Errorf(wire.CodeRemoteError, "broken") // so that there is something to discard
					}
					return nil
				}
				tr := b.finish(b.create("", at(there, "usb"), at(here, "d")).ID)
				if tr.Files.Done != 2 || len(tr.Warnings) != 0 || call != "" {
					t.Errorf("%s, FTP %v: got %+v, %q", call, isFTP, tr.Files, tr.Warnings)
				}
				b.wantTree(there, map[string]string{"usb/": "", "usb/d/": "", "usb/d/a": "a", "usb/d/e/": "", "usb/d/e/b": "content of b", "usb/d/e/empty/": ""})
			})
		}
	}
}

// Somebody deletes a folder that the transfer has made and not filled yet. It is made again.
func TestFolderThatIsTakenAway(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*server){
		"local": func(v *server) { v.mount = "/" }, "server": func(*server) {}, "FTP": func(v *server) { v.noHas, v.vague = true, true },
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			target := b.files.servers[there]
			prepare(target)
			want := map[string]string{"d/": "", "d/z/": "", "d/z/y/": ""}
			for i := range 30 {
				path := fmt.Sprintf("d/z/y/%02d", i)
				b.files.servers[here].put(path, "content")
				want[path] = "content"
			}
			b.files.servers[here].put("d/a", strings.Repeat("x", 50))
			want["d/a"] = strings.Repeat("x", 50)
			b.files.slowly()
			taken := false
			slow := b.files.hook
			b.files.hook = func(ctx context.Context, call string) error {
				b.files.set(func() {
					if strings.HasPrefix(call, "upload") && !taken {
						taken = true
						delete(target.folders, "d/z")
						delete(target.folders, "d/z/y")
					}
				})
				return slow(ctx, call)
			}
			tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
			if tr.Files.Done != 31 {
				t.Errorf("%s: got %+v, %+v", name, tr.Files, b.items(tr.ID, wire.ItemFailed)[0].Error)
			}
			b.wantTree(there, want)
		})
	}
}

// The marker is there from the first change of the target to the last one, whatever happens.
func TestMarker(t *testing.T) {
	t.Parallel()
	begin := func(t *testing.T) (*bench, *server, string) {
		b := newBench(t)
		target := b.files.servers[there]
		target.put("backup/", "")
		for i := range 8 {
			b.files.servers[here].put(fmt.Sprintf("d/%d", i), "content")
		}
		b.files.slowly()
		inner := b.files.hook
		b.files.hook = func(ctx context.Context, call string) error {
			b.files.set(func() {
				if (strings.HasPrefix(call, "mkdir c_1:") || strings.HasPrefix(call, "upload c_1:")) && target.marker() == "" && !target.noMark {
					t.Errorf("%s without a marker", call)
				}
			})
			return inner(ctx, call)
		}
		tr := b.create("", at(there, "backup"), at(here, "d"))
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		return b, target, tr.ID
	}
	gone := func(b *bench, when string) {
		b.t.Helper()
		b.files.set(func() {
			for path, d := range b.files.servers[there].files {
				if d.text == markerText {
					b.t.Errorf("%s: %s is left", when, path)
				}
			}
		})
	}
	t.Run("finish and retry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, _, id := begin(t)
			b.crash()
			b.files.set(func() { delete(b.files.servers[here].files, "d/7") })
			if got := b.finish(id); got.Files != (wire.FileCounts{Total: 8, Done: 7, Failed: 1}) || len(got.Warnings) != 0 {
				t.Errorf("got %+v, %q", got.Files, got.Warnings)
			}
			gone(b, "at the end")
			b.files.set(func() { b.files.servers[here].put("d/7", "content") })
			if _, err := b.Retry(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if got := b.finish(id); got.Files.Done != 8 || b.files.count("mark ") != 2 {
				t.Errorf("after Retry: %+v, %d markers", got.Files, b.files.count("mark "))
			}
			gone(b, "after Retry")
		})
	})
	t.Run("retry at the end", func(t *testing.T) {
		for _, call := range []string{"has c_1:backup/marker", "discard c_1:backup/marker", "after discard c_1:backup/marker"} {
			synctest.Test(t, func(t *testing.T) {
				b, _, id := begin(t)
				b.files.set(func() { delete(b.files.servers[here].files, "d/7") })
				b.until(id, "all but done", func(t wire.Transfer) bool { return t.Files.Failed == 1 })
				inner, retried := b.files.hook, false
				b.files.set(func() {
					b.files.hook = func(ctx context.Context, now string) error {
						if now == call && !retried && b.get(id).Files.Done == 7 {
							retried = true
							b.files.set(func() { b.files.servers[here].put("d/7", "content") })
							if _, err := b.Retry(t.Context(), id); err != nil {
								t.Error(err)
							}
						}
						return inner(ctx, now)
					}
				})
				if got := b.finish(id); got.Files.Done != 8 || len(got.Warnings) != 0 || !retried {
					t.Errorf("%s: got %+v, %q", call, got.Files, got.Warnings)
				}
				gone(b, call)
			})
		}
	})
	t.Run("disk goes during a second look for the marker", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			disk := b.mountDisk()
			b.files.servers[here].put("a", "content")
			failed := false
			b.files.hook = func(_ context.Context, call string) error {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				switch {
				case call == "discard c_1:usb/marker" && !failed:
					failed = true
					return wire.Errorf(wire.CodeRemoteError, "could not delete the marker")
				case call == "has c_1:usb/marker" && failed && disk.swaps == 0:
					// The first question about the mount saw the right disk. Only the folder below it answers the next one.
					disk.swapDisk()
				}
				return nil
			}
			id := b.create("", at(there, "usb"), at(here, "a")).ID
			time.Sleep(time.Hour)
			b.files.set(func() {
				if disk.swaps != 1 || disk.below.marker() == "" {
					t.Error("the disk did not go away with its marker")
				}
				disk.swapDisk()
			})
			if got := b.finish(id); got.Files.Done != 1 || len(got.Warnings) != 0 {
				t.Errorf("got %+v, %q", got.Files, got.Warnings)
			}
			gone(b, "after the disk came back")
		})
	})
	t.Run("pause and cancel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, target, id := begin(t)
			if _, err := b.Pause(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			b.files.set(func() {
				if target.marker() == "" {
					t.Error("the marker is gone in the pause")
				}
			})
			if _, err := b.Cancel(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			gone(b, "after Cancel")
			if what, err := b.Unfinished(t.Context(), there); err != nil || what != "" {
				t.Errorf("unfinished: %q, %v", what, err)
			}
		})
	})
	t.Run("cancel without the server", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, target, id := begin(t)
			if _, err := b.Pause(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			b.files.set(func() { target.down = errUnreachable })
			if _, err := b.Cancel(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			got := b.get(id).Warnings
			b.files.set(func() {
				if len(got) != 1 || !strings.Contains(got[0], target.marker()) {
					t.Errorf("without the server: %q", got)
				}
				target.down = nil
			})
			time.Sleep(longestPause)
			gone(b, "afterwards")
			if got := b.get(id).Warnings; len(got) != 0 {
				t.Errorf("afterwards: %q", got)
			}
		})
	})
	t.Run("refused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[there].noMark = true
			b.files.servers[here].put("d/a", "a")
			if got := b.finish(b.create("", at(there, ""), at(here, "d")).ID); got.Files.Done != 1 || len(got.Warnings) != 0 {
				t.Errorf("got %+v, %q", got.Files, got.Warnings)
			}
			b.wantTree(there, map[string]string{"d/": "", "d/a": "a"})
		})
	})
	t.Run("bad luck", func(t *testing.T) {
		for tries, want := range map[int]time.Duration{2: 2 * firstPause, 100: 2 * firstPause} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[here].put("d/a", "a")
				b.files.failing("mark", tries, wire.Errorf(wire.CodeRemoteError, "bad luck"))
				start := time.Now()
				got := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
				if took := time.Since(start).Round(time.Second); got.Files.Done != 1 || len(got.Warnings) != 0 || took != want || b.files.count("mark") != 3 {
					t.Errorf("%d times: got %+v, %q after %v and %d tries", tries, got.Files, got.Warnings, took, b.files.count("mark"))
				}
				if hasMarker := b.files.count("discard c_1:marker") == 1; hasMarker != (tries == 2) {
					t.Errorf("%d times: there was a marker: %v", tries, hasMarker)
				}
			})
		}
	})
	t.Run("copied by another transfer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, target, first := begin(t)
			marker := ""
			b.files.set(func() {
				b.files.servers["c_2"] = newFake("c_2").servers["c_2"]
				target.put("backup/fb-of-the-user.partial", "x")
				marker = target.marker()
			})
			for name, source := range map[string]string{"in a folder": "backup", "chosen": marker} {
				tr := b.finish(b.create("", at("c_2", ""), at(there, source)).ID)
				for _, it := range b.items(tr.ID, "") {
					if ours := it.Source.Path == marker; ours != (it.State == wire.ItemSkipped) && it.State != wire.ItemFailed {
						t.Errorf("%s: got %+v, %+v", name, it, it.Error)
					}
				}
			}
			b.files.set(func() {
				if v := b.files.servers["c_2"]; v.marker() != "" || v.files["backup/fb-of-the-user.partial"] == nil {
					t.Errorf("the copy has %v", v.tree())
				}
			})
			b.finish(first)
			gone(b, "at the end")
		})
	})
}
