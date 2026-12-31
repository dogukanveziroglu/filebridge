package queue

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The plan leaves alone what is behind a link, because a folder somewhere else would change. But it can have waited for days until somebody has begun
// the work, and by then a folder of the plan can be a link: nothing goes there, and no folder for the trash is made there either.
func TestPartBehindALink(t *testing.T) {
	for _, when := range []string{"before the part", "during the step"} {
		for _, what := range []string{"delete", "delete the folder", "move", "move into it", "replace"} {
			t.Run(what+" "+when, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newRunBench(t)
					b.b.put("b/docs/deep/x", "x")
					b.b.put("b/y", "y")
					b.a.put("a/docs/deep/x", "new")
					var p Part
					switch what {
					case "delete":
						p = partOf(wire.OperationDelete, b.goes(1, "docs/deep/x", ""))
					case "delete the folder":
						p = partOf(wire.OperationDelete, b.goes(1, "docs", ""))
					case "move":
						p = partOf(wire.OperationMove, b.goes(1, "docs/deep/x", "z"))
					case "move into it":
						p = partOf(wire.OperationMove, b.goes(1, "y", "docs/deep/z"))
					case "replace":
						p = partOf(wire.OperationCopy, b.copies(1, "docs/deep/x"))
					}
					var want map[string]string
					becomesLink := func() { // the same files are there, and are seen through it
						b.files.set(func() {
							change(b.b.files, "b/docs", "elsewhere")
							change(b.b.folders, "b/docs", "elsewhere")
							b.b.links = map[string]string{"b/docs": "elsewhere"}
							want = outsideTrash(b.b)
						})
					}
					later := func() error {
						time.Sleep(2 * noLinkFor)
						becomesLink()
						return nil
					}
					switch {
					case when == "before the part":
						becomesLink()
					case what == "replace": // for that nobody asks the run, but the file can be a large one
						b.files.before("upload", later)
					default:
						b.before = func(context.Context, int64) error { return later() }
					}
					b.wantChanged(what, b.do(p)[1], `"b/docs" is a link`)
					b.wantOutside(want)
					b.files.set(func() {
						for path := range b.b.folders {
							if when == "before the part" && isInTrash(path+"/x") { // later, only that of the operation goes again
								t.Errorf("there is %s", path)
							}
						}
					})
				})
			})
		}
	}

	// That costs no request for each file.
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		var things []Thing
		for i := range 40 {
			name := fmt.Sprint("docs/deep/", i)
			b.b.put("b/"+name, name)
			things = append(things, b.goes(int64(i+1), name, ""))
		}
		for key, r := range b.do(partOf(wire.OperationDelete, things...)) {
			if r.State != wire.ItemDone {
				t.Errorf("%d: %+v, %+v", key, r, r.Error)
			}
		}
		if n := b.files.count("is link"); n > 2*mostMoves {
			t.Errorf("somebody has asked %d times for a link", n)
		}
	})
}

// In an object store nothing has a rename. There the run is asked right before the first original can go, and an outage of its other side is none of
// the store.
func TestPartInAStore(t *testing.T) {
	for _, way := range []wire.Way{wire.WayCopy, wire.WayVersions} {
		for _, what := range []string{"delete", "move"} {
			t.Run(fmt.Sprint(what, " ", way), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newRunBench(t)
					v := b.bucketed(way) // which is the first server
					v.put("b/x", "x")
					plan := func() Part {
						thing := Thing{Key: 1, Kind: wire.File, Source: at(there, "b/x"), Seen: b.seen(at(there, "b/x"))}
						if what == "move" {
							thing.Path = "b/y"
						}
						return Part{Run: theRun, Operation: wire.Operation(what), Target: at(there, "b"), Other: at(other, "a"), Things: []Thing{thing}}
					}
					before := v.tree()
					untouched := func(when string) {
						t.Helper()
						b.files.set(func() {
							if got := v.tree(); fmt.Sprint(got) != fmt.Sprint(before) || len(v.masked) > 0 {
								t.Errorf("%s: the store has %v and %v", when, got, v.masked)
							}
						})
						if left := b.trash(there); len(left) > 0 {
							t.Errorf("%s: the trash has %+v", when, left)
						}
					}
					b.before = func(context.Context, int64) error { return wire.Errorf(wire.CodeChanged, "it is there again") }
					r := b.do(plan())[1]
					b.wantChanged("the run has said no", r, "it is there again")
					untouched("the run has said no")

					for _, stamps := range []bool{false, true} { // the store looks only at the size
						v.stampsFiles = stamps
						b.before = func(context.Context, int64) error {
							b.files.set(func() { v.put("b/x", "y") })
							return nil
						}
						p := plan()
						if stamps {
							b.before = func(context.Context, int64) error { b.files.set(func() { v.files["b/x"].text = "z" }); return nil }
						}
						b.wantChanged("somebody has saved it meanwhile", b.do(p)[1], "was changed since")
						before["b/x"] = map[bool]string{false: "y", true: "z"}[stamps]
						untouched("somebody has saved it meanwhile")
					}

					v.keptTime = time.Unix(1, 0)
					b.before = func(context.Context, int64) (err error) {
						b.files.set(func() { err = b.b.down })
						return err
					}
					b.files.set(func() { b.b.down = wire.Errorf(wire.CodeRemoteUnreachable, "no route") })
					id := b.add(plan())
					time.Sleep(time.Second)
					b.mu.Lock()
					if g := b.gates[there]; g != nil {
						t.Errorf("the store is not to blame: %+v", g.reason)
					}
					b.mu.Unlock()
					time.Sleep(time.Hour)
					if tr := b.get(id); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteUnreachable || tr.Reason.Details == nil || tr.Reason.Details.Connection != other {
						t.Errorf("the other side is away: %+v, %+v", tr, tr.Reason)
					}
					b.files.set(func() { b.b.down = nil })
					b.finish(id)
					if r := b.take(id)[1]; r.State != wire.ItemDone || (r.Trash != "") != (what == "delete") {
						t.Errorf("got %+v, %+v", r, r.Error)
					}

					b.files.set(func() { delete(v.files, "b/y") })
					v.put("b/x", "again")
					p := plan()
					b.files.set(func() { delete(v.files, "b/x") })
					b.wantChanged("it is gone", b.do(p)[1], "cannot be found any more")
				})
			})
		}
	}
}

// A store says of a file with another size that it is not the one that somebody has chosen, and that it was not deleted. In a run nobody has chosen it, and
// it was perhaps only to make its place free.
func TestPartOfAChangedFileInAStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		v := b.bucketed(wire.WayVersions)
		v.put("b/x", "x")
		thing := Thing{Key: 1, Kind: wire.File, Source: at(there, "b/x"), Seen: b.seen(at(there, "b/x"))}
		v.put("b/x", "another size")
		r := b.do(Part{Run: theRun, Operation: wire.OperationDelete, Target: at(there, "b"), Other: at(other, "a"), Things: []Thing{thing}})[1]
		b.wantChanged("another file", r, `"b/x" was changed since the comparison, so nothing was done with it`)
	})
}

// A run makes a folder in an object store only because something comes into it, with one of the next parts. So nobody has to hear that empty folders do not
// appear there: the run would keep that as one of its notes.
func TestPartMakesFoldersInAStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.b.names.VirtualFolders = true
		b.a.put("a/docs/x", "x")
		id := b.add(partOf(wire.OperationCopy, b.copies(1, "docs/")))
		b.until(id, "at its end", func(t wire.Transfer) bool { return t.State == wire.TransferFinished })
		if tr := b.get(id); len(tr.Warnings) > 0 {
			t.Errorf("the part warns: %q", tr.Warnings)
		}
		if r := b.take(id)[1]; r.State != wire.ItemDone {
			t.Errorf("got %+v, %+v", r, r.Error)
		}
	})
}

// Whenever the engine ends, nothing of a part goes on before somebody checks its steps, and then each thing is either done or as it was. If the
// run says no by then, only what the server was asked for before can have happened.
func TestPartCrashAtEveryPoint(t *testing.T) {
	for _, name := range []string{"copy", "replace", "move", "delete", "folder", "store copy", "store move", "store delete", "store delete by versions"} {
		t.Run(name, func(t *testing.T) {
			var points []string
			partWithCrash(t, name, "", false, &points)
			if len(points) < 5 {
				t.Fatalf("there are only the points %q", points)
			}
			ends := map[string]int{}
			for _, point := range points {
				for _, isRefused := range []bool{false, true} {
					ends[partWithCrash(t, name, point, isRefused, new([]string))]++
				}
			}
			if ends["done"] == 0 || (ends["changed"] == 0) != slices.Contains([]string{"copy", "replace", "store copy"}, name) {
				t.Errorf("it has only ended like this: %v", ends)
			}
		})
	}
}

func partWithCrash(t *testing.T, name, point string, isRefused bool, points *[]string) (end string) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.put("a/x", "new")
		if rest, isStore := strings.CutPrefix(name, "store "); isStore {
			way := wire.WayCopy
			if name, isStore = strings.CutSuffix(rest, " by versions"); isStore {
				way = wire.WayVersions
			}
			b.files.servers[there], b.files.servers[other] = b.b, b.a // bucketed is about the first one
			b.bucketed(way)
			b.files.servers[there], b.files.servers[other] = b.a, b.b
			b.b.direct = true
		}
		b.b.put("b/docs/", "")
		if name != "copy" {
			b.b.put("b/x", "old")
		}
		b.b.put("b/folder/z", "z")
		start, want := b.outsideTrash(), map[string]string{}
		var p Part
		switch name {
		case "copy", "replace":
			p = partOf(wire.OperationCopy, b.copies(1, "x"))
			want = map[string]string{"b/": "", "b/docs/": "", "b/folder/": "", "b/folder/z": "z", "b/x": "new"}
		case "move":
			p = partOf(wire.OperationMove, b.goes(1, "x", "docs/y"))
			want = map[string]string{"b/": "", "b/docs/": "", "b/folder/": "", "b/folder/z": "z", "b/docs/y": "old"}
		case "delete":
			p = partOf(wire.OperationDelete, b.goes(1, "x", ""))
			want = map[string]string{"b/": "", "b/docs/": "", "b/folder/": "", "b/folder/z": "z"}
		case "folder":
			p = partOf(wire.OperationDelete, b.goes(1, "folder", ""))
			want = map[string]string{"b/": "", "b/docs/": "", "b/x": "old"}
		}
		if b.b.direct { // no store has an empty folder
			maps.DeleteFunc(want, func(path, _ string) bool { return path != "b/" && strings.HasSuffix(path, "/") })
		}
		crashed := b.crashAt(point, points)
		id := b.add(p)
		if point != "" {
			<-crashed
			b.crash()
			b.files.set(func() { b.files.hook, b.files.calls = nil, nil })
			time.Sleep(24 * time.Hour)
			b.files.set(func() {
				if len(b.files.calls) > 0 {
					t.Errorf("crash at %s: it goes on by itself: %q", point, b.files.calls)
				}
			})
			if isRefused {
				b.before = func(context.Context, int64) error { return wire.Errorf(wire.CodeChanged, "no") }
			}
			b.Use(b)
		}
		r := b.take(id)[1]
		switch {
		case r.State == wire.ItemDone:
			end = "done"
			b.wantOutside(want)
		case isRefused:
			end = "changed"
			b.wantChanged("crash at "+point, r, "no")
			b.wantOutside(start)
		default:
			t.Errorf("crash at %s: got %+v, %+v", point, r, r.Error)
		}
		isTrashed := end == "done" && (name == "replace" || name == "delete" || name == "folder")
		if trash := b.trash(other); isTrashed && (len(trash) != 1 || trash[0].ID != r.Trash || trash[0].Unproven) || !isTrashed && (len(trash) != 0 || r.Trash != "") {
			t.Errorf("crash at %s: got %+v, and the trash has %+v", point, r, trash)
		}
		if name == "folder" && end == "done" && !strings.HasPrefix(b.questions()[len(b.questions())-1], "after 1 ") {
			t.Errorf("crash at %s: nobody has looked into the trash: %q", point, b.questions())
		}
		if end == "done" && (name == "copy" || name == "replace") && (r.Source == nil || r.Target == nil || r.SHA256 != "new") {
			t.Errorf("crash at %s: the result is %+v", point, r)
		}
		if left := b.files.temporary(); len(left) > 0 {
			t.Errorf("crash at %s: %q is left", point, left)
		}
	})
	return end
}

// A rename that the server refuses each time without a reason is an attempt each time, although every try begins with a new look of the run.
func TestPartGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.b.put("b/x", "x")
		b.files.refuse = func(Move) error { return wire.Errorf(wire.CodeRemoteError, "something went wrong") }
		r := b.do(partOf(wire.OperationDelete, b.goes(1, "x", "")))[1]
		if r.State != wire.ItemFailed || r.Error.Code != wire.CodeRemoteError || r.Trash != "" {
			t.Errorf("got %+v, %+v", r, r.Error)
		}
		if asked := b.questions(); len(asked) != len(retryPauses)+1 {
			t.Errorf("the run was asked %q", asked)
		}
		b.wantB("at the end", map[string]string{"b/x": "x"})
	})
}

// Without its disk, everything seems to be gone or to be free. On this computer the part knows that, waits, and has failed for nothing. sides says
// which side is on the disk.
func TestPartWithoutItsDisk(t *testing.T) {
	for _, side := range []string{"target", "source"} {
		for _, operation := range []wire.Operation{wire.OperationCopy, wire.OperationMove, wire.OperationDelete} {
			if side == "source" && operation != wire.OperationCopy {
				continue // the run asks for that
			}
			t.Run(fmt.Sprint(side, " ", operation), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newRunBench(t)
					disk := b.files.servers[here]
					disk.mount, disk.below = "/usb", newFake(here).servers[here]
					disk.below.mount = "/"
					for path, text := range map[string]string{"s/x": "the version on the disk below", "s/docs/": ""} {
						disk.below.put(path, text)
					}
					disk.put("s/docs/", "")
					disk.put("s/x", "x")
					disk.put("s/y", "y")
					b.a.put("a/x", "new x")
					b.a.put("a/y", "new y")
					p := Part{Run: theRun, Operation: operation, Target: at(here, "s"), Other: at(there, "a"), Mount: "/usb"}
					call := "upload"
					switch {
					case side == "source":
						p.Target, p.Other, p.Mount = at(other, "b"), at(here, "s"), ""
						for i, name := range []string{"x", "y"} {
							p.Things = append(p.Things, Thing{Key: int64(i + 1), Kind: wire.File, Source: at(here, "s/"+name), Seen: b.seen(at(here, "s/"+name)), Path: "b/" + name})
						}
					case operation == wire.OperationCopy:
						for i, name := range []string{"x", "y"} {
							p.Things = append(p.Things, Thing{Key: int64(i + 1), Kind: wire.File, Source: at(there, "a/"+name), Seen: b.seen(at(there, "a/"+name)), Path: "s/docs/" + name})
						}
					default:
						call = "look local:s"
						for i, name := range []string{"x", "y"} {
							thing := Thing{Key: int64(i + 1), Kind: wire.File, Source: at(here, "s/"+name), Seen: b.seen(at(here, "s/"+name))}
							if operation == wire.OperationMove {
								thing.Path = "s/docs/" + name
							}
							p.Things = append(p.Things, thing)
						}
					}
					isOut := false
					b.files.before(call, func() error {
						b.files.set(func() {
							if !isOut {
								isOut = true
								disk.swapDisk()
							}
						})
						return nil
					})
					id := b.add(p)
					time.Sleep(time.Hour)
					if tr := b.get(id); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodePathNotFound || !strings.Contains(tr.Reason.Message, "/usb") {
						t.Errorf("without the disk: %+v, %+v", tr, tr.Reason)
					}
					b.crash() // the part still knows the disk
					b.Use(b)
					time.Sleep(time.Hour)
					if tr := b.get(id); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodePathNotFound {
						t.Errorf("without the disk after a crash: %+v, %+v", tr, tr.Reason)
					}
					b.files.set(func() {
						if got := disk.tree(); len(got) != 3 || got["s/x"] != "the version on the disk below" {
							t.Errorf("the disk below has %v", got)
						}
						disk.swapDisk()
					})
					for key, r := range b.take(id) {
						if r.State != wire.ItemDone {
							t.Errorf("%d: %+v, %+v", key, r, r.Error)
						}
					}
				})
			})
		}
	}
}

// A newer version of the source is copied in its place, and the result says what was read. The stamp of the plan is only that of the old one.
func TestPartCopiesANewerVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.stampsFiles = true
		b.a.put("a/x", "first")
		p := partOf(wire.OperationCopy, b.copies(1, "x"))
		b.a.put("a/x", "second version")
		r := b.do(p)[1]
		now := b.seen(at(there, "a/x"))
		if r.State != wire.ItemDone || r.SHA256 != "second version" {
			t.Fatalf("got %+v, %+v", r, r.Error)
		}
		if read := r.Source.Entry(); *read.Size != *now.Size || !read.MTime.Equal(*now.MTime) || read.Stamp != "stamp of second version" {
			t.Errorf("got %+v, want %+v", read, now)
		}
		// If the content is another one by the time of the copy, and neither the size nor the time says so, only the stamp of the plan can: with it,
		// the next look finds a file that has changed.
		b.a.put("a/y", "one")
		p = partOf(wire.OperationCopy, b.copies(1, "y"))
		b.a.files["a/y"].text = "two"
		if r = b.do(p)[1]; r.SHA256 != "two" || r.Source.Stamp != "stamp of one" {
			t.Errorf("got %+v", r)
		}
	})
}

// A file that was saved in this very second is read when that is over: later, nobody could tell that it was saved once more, if the source shows
// only whole seconds.
func TestPartWaitsForTheEndOfASecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		time.Sleep(time.Until(time.Now().Truncate(time.Hour).Add(time.Hour + time.Second))) // an odd second
		b.a.files["a/x"] = &data{text: "one", mtime: time.Now()}
		p := partOf(wire.OperationCopy, b.copies(1, "x"))
		time.Sleep(100 * time.Millisecond)
		id := b.add(p)
		time.Sleep(500 * time.Millisecond)
		b.files.set(func() { b.a.files["a/x"].text = "two" })
		if r := b.take(id)[1]; r.State != wire.ItemDone || r.SHA256 != "two" {
			t.Errorf("got %+v", r)
		}
		began := time.Now()
		b.a.files["a/y"] = &data{text: "one", mtime: time.Now().Add(-time.Minute)}
		b.do(partOf(wire.OperationCopy, b.copies(2, "y")))
		if took := time.Since(began); took > 100*time.Millisecond {
			t.Errorf("an old file has waited %v", took)
		}
	})
}

// If two parts of a combine lead to one server, one rename can bring a file from one to the other.
func TestPartRenamesThroughACombine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, there}, "all combine docs=c_1:b/docs pictures=c_1:b/pictures")
		r := &runBench{bench: b, a: b.files.servers[here], b: b.files.servers[there]}
		r.Use(r)
		r.b.put("b/docs/x", "x")
		r.b.put("b/pictures/", "")
		thing := Thing{Key: 1, Kind: wire.File, Source: at("all", "docs/x"), Path: "pictures/y"}
		thing.Seen = r.seen(at(there, "b/docs/x"))
		p := Part{Run: theRun, Operation: wire.OperationMove, Target: at("all", ""), Other: at(here, ""), Things: []Thing{thing}}
		if got := r.do(p)[1]; got.State != wire.ItemDone {
			t.Errorf("got %+v, %+v", got, got.Error)
		}
		r.wantFiles("after the rename", there, map[string]string{"b/pictures/y": "x"})
	})
}

// A connection that is only the other side of a part is used all the same: if it led to other files, everything would seem to be gone there.
func TestPartUsesItsOtherConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.b.put("b/x", "x")
		b.files.waiting("move")
		id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", "")))
		for _, connection := range []string{there, other} {
			if uses, err := b.Uses(t.Context(), connection); err != nil || uses.Transfers != 1 {
				t.Errorf("%s: %+v, %v", connection, uses, err)
			}
		}
		b.take(id)
		if uses, err := b.Uses(t.Context(), there); err != nil || uses.Transfers != 0 {
			t.Errorf("at the end: %+v, %v", uses, err)
		}
	})
}

// After Use(nil) no step of a part begins, and one that has begun and has not touched anything yet goes back.
func TestPartWithoutChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.b.put("b/x", "x")
		b.b.put("b/y", "y")
		b.files.before("trash", func() error { b.Use(nil); return nil })
		id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", ""), b.goes(2, "y", "")))
		time.Sleep(time.Hour)
		b.wantB("nobody checks", map[string]string{"b/x": "x", "b/y": "y"})
		if tr := b.get(id); tr.State != wire.TransferActive || tr.Files.Failed > 0 || len(b.questions()) > 0 {
			t.Errorf("got %+v", tr)
		}
		b.files.set(func() { b.files.hook = nil })
		b.Use(b)
		results := b.take(id)
		if results[1].State != wire.ItemDone || results[2].State != wire.ItemDone {
			t.Errorf("got %+v", results)
		}
		if asked := b.questions(); len(asked) != 2 || !slices.Contains(asked, "before 1") {
			t.Errorf("the run was asked %q", asked)
		}
	})
}

// If a folder holds things that were deleted through another connection, only this thing fails, with a reason. The run does not wait for it.
func TestPartWithAFolderThatHoldsOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, there}, "twin alias c_1:")
		r := &runBench{bench: b, a: b.files.servers[here], b: b.files.servers[there]}
		r.Use(r)
		r.b.put("b/folder/x", "x")
		r.b.put("b/folder/y", "y")
		r.b.put("b/other/z", "z")
		b.finish(b.remove(at("twin", "b/folder/x")).ID)
		p := Part{Run: theRun, Operation: wire.OperationDelete, Target: at(there, "b"), Other: at(here, "")}
		for i, name := range []string{"b/folder", "b/other"} {
			p.Things = append(p.Things, Thing{Key: int64(i + 1), Kind: wire.Folder, Source: at(there, name), Seen: r.seen(at(there, name))})
		}
		began := time.Now()
		results := r.do(p)
		if e := results[1].Error; results[1].State != wire.ItemFailed || e == nil || e.Code != wire.CodeInUse || e.Details == nil || len(e.Details.Connections) != 1 {
			t.Errorf("got %+v, %+v", results[1], e)
		}
		if results[2].State != wire.ItemDone || time.Since(began) > time.Second {
			t.Errorf("got %+v after %v", results[2], time.Since(began))
		}
	})
}

// What a target cannot have has failed. A run has no other word for it.
func TestPartThatTheTargetCannotHave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.put("a/x?", "x")
		b.files.failing("upload", 1, wire.Errorf(wire.CodeBadRequest, "no file can have this name here"))
		if r := b.do(partOf(wire.OperationCopy, b.copies(1, "x?")))[1]; r.State != wire.ItemFailed || r.Error == nil || r.Error.Code != wire.CodeBadRequest {
			t.Errorf("got %+v, %+v", r, r.Error)
		}
	})
}

// A server that never says for certain that something is missing has shown it in its list before. If it does not show it now, that is no reason
// for more tries.
func TestPartOnAVagueServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.noHas, b.a.vague, b.b.noHas, b.b.vague = true, true, true, true
		b.a.put("a/x", "x")
		b.a.put("a/y", "y")
		b.b.put("b/y", "old")
		b.b.put("b/z", "z")
		parts := map[string]Part{
			"a copy": partOf(wire.OperationCopy, b.copies(1, "x")), "a replacement": partOf(wire.OperationCopy, b.copies(1, "y")),
			"a deletion": partOf(wire.OperationDelete, b.goes(1, "z", "")), "a rename": partOf(wire.OperationMove, b.goes(1, "z", "w")),
		}
		delete(b.a.files, "a/x")
		delete(b.b.files, "b/y")
		delete(b.b.files, "b/z")
		began := time.Now()
		for what, p := range parts {
			b.wantChanged(what, b.do(p)[1], "cannot be found any more")
		}
		if took := time.Since(began); took > time.Second {
			t.Errorf("it took %v", took)
		}
	})
}

// What an operation has made in the trash goes again if nothing has got there.
func TestPartLeavesNoEmptyFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.put("a/x", "new")
		b.b.put("b/x", "old")
		remove, replace := partOf(wire.OperationDelete, b.goes(1, "x", "")), partOf(wire.OperationCopy, b.copies(1, "x"))
		b.before = func(context.Context, int64) error { return wire.Errorf(wire.CodeChanged, "no") }
		b.do(remove)
		b.before = nil
		b.files.before("replace", func() error { b.files.set(func() { b.b.put("b/x", "somebody") }); return nil })
		b.do(replace)
		b.do(remove)
		b.files.set(func() {
			for path := range b.b.folders {
				if randomOperation.MatchString(path) {
					t.Errorf("%s is left", path)
				}
			}
		})
	})
}

// Through an encrypted folder and through a connection to a folder, a part does the same.
func TestPartThroughOtherConnections(t *testing.T) {
	for _, through := range []string{"v", "a"} {
		t.Run(through, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bench, l := withLenses(t, []string{here, there}, "v crypt c_1:v", "a alias c_1:a")
				b := &runBench{bench: bench, a: bench.files.servers[here], b: bench.files.servers[there]}
				b.Use(b)
				for path, text := range map[string]string{"s/new": "new", "s/docs/changed": "second", "t/changed": "first", "t/moved": "moved", "t/gone": "gone", "t/folder/x": "x"} {
					b.a.put(path, text)
				}
				b.b.put("v/", "")
				b.b.put("a/", "")
				b.finish(b.create("", at(through, ""), at(here, "t")).ID)
				list := func(at wire.Location) (e wire.Entry) {
					t.Helper()
					l, err := l.List(t.Context(), above(at))
					if err != nil {
						t.Fatal(err)
					}
					_, name := split(at.Path)
					i := slices.IndexFunc(l.Entries, func(e wire.Entry) bool { return e.Name == name })
					if i < 0 {
						t.Fatalf("%v is not in %+v", at, l.Entries)
					}
					return l.Entries[i]
				}
				old := list(at(through, "t/changed"))
				gone := func(key int64, path string) Thing {
					e := list(at(through, path))
					return Thing{Key: key, Kind: e.Kind, Source: at(through, path), Seen: e}
				}
				moved := gone(4, "t/moved")
				moved.Path = "t/docs/moved"
				for _, p := range []Part{
					{Operation: wire.OperationCopy, Things: []Thing{
						{Key: 1, Kind: wire.Folder, Source: at(here, "s/docs"), Path: "t/docs"},
						{Key: 2, Kind: wire.File, Source: at(here, "s/new"), Seen: list(at(here, "s/new")), Path: "t/docs/new"},
						{Key: 3, Kind: wire.File, Source: at(here, "s/docs/changed"), Seen: list(at(here, "s/docs/changed")), Path: "t/changed", Old: &old},
					}},
					{Operation: wire.OperationMove, Things: []Thing{moved}},
					{Operation: wire.OperationDelete, Things: []Thing{gone(5, "t/gone"), gone(6, "t/folder")}},
				} {
					p.Run, p.Target, p.Other = theRun, at(through, "t"), at(here, "s")
					for key, r := range b.do(p) {
						if r.State != wire.ItemDone {
							t.Errorf("%d: %+v, %+v", key, r, r.Error)
						}
					}
				}
				got := map[string]string{}
				for path, text := range l.at(t, through) {
					if !strings.HasSuffix(path, "/") {
						got[plainPath(path)] = text
					}
				}
				if want := map[string]string{"t/docs/new": "new", "t/changed": "second", "t/docs/moved": "moved"}; !maps.Equal(got, want) {
					t.Errorf("got %v, want %v", got, want)
				}
				if trash := b.trash(through); len(trash) != 3 {
					t.Errorf("the trash has %+v", trash)
				}
			})
		})
	}
}

// Some servers do a rename as a copy, and show the time of that. The result has the time that the next list shows, but not that of a file which
// somebody has saved right after the rename.
func TestPartTimeAfterTheRename(t *testing.T) {
	for _, isSaved := range []bool{false, true} {
		for _, call := range []string{"after commit", "after replace"} {
			synctest.Test(t, func(t *testing.T) {
				b := newRunBench(t)
				b.b.timeStep = 0
				b.a.put("a/x", "content")
				if call == "after replace" {
					b.b.put("b/x", "old")
				}
				p := partOf(wire.OperationCopy, b.copies(1, "x"))
				later := time.Now().Add(time.Hour).UTC()
				b.files.before(call, func() error {
					b.files.set(func() {
						if b.b.files["b/x"].mtime = later; isSaved {
							b.b.files["b/x"].text = "CONTENT"
						}
					})
					return nil
				})
				r := b.do(p)[1]
				if r.State != wire.ItemDone || r.Target == nil || r.Target.Time.Equal(later) == isSaved {
					t.Errorf("%s, saved %v: got %+v with %+v", call, isSaved, r, r.Target)
				}
			})
		}
	}
}

// A store can refuse to take back the copies that a cancelled deletion has made in its trash. All of the thing is where it was, so for the run nothing has
// happened to it, although there is an entry in the trash.
func TestPartWhoseCopiesStayInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		v := b.bucketed(wire.WayCopy)
		v.put("b/x", "x")
		cancelled := make(chan bool)
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "after copy ") {
				b.files.set(func() {
					for path := range v.files {
						v.kept[path] = strings.Contains(path, TrashName)
					}
				})
				<-cancelled
			}
			return nil
		}
		id := b.add(Part{Run: theRun, Operation: wire.OperationDelete, Target: at(there, "b"), Other: at(other, "a"),
			Things: []Thing{{Key: 1, Kind: wire.File, Source: at(there, "b/x"), Seen: b.seen(at(there, "b/x"))}}})
		time.Sleep(time.Minute)
		if _, err := b.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		close(cancelled)
		time.Sleep(72 * time.Hour)
		r := b.take(id)[1]
		if r.State != wire.ItemCancelled || r.Trash != "" || v.tree()["b/x"] != "x" {
			t.Errorf("got %+v, and the store has %v", r, v.tree())
		}
		if left := b.trash(there); len(left) != 1 || left[0].Problem == nil {
			t.Errorf("the trash has %+v", left)
		}
	})
}
