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

// These tests are about what the list of the trash says about the originals of moves to another connection, and what an
// erase does with them.

// forget takes things off the list of the trash.
func (b *bench) forget(paths ...string) wire.ForgottenTrash {
	b.t.Helper()
	f := wire.ForgetTrash{}
	for _, path := range paths {
		f.IDs = append(f.IDs, b.entry(path).ID)
	}
	forgotten, err := b.ForgetEntries(b.t.Context(), f)
	if err != nil {
		b.t.Fatal(err)
	}
	return forgotten
}

// wantListed makes sure that of these files, the list has exactly those that are in the trash of the server.
func (b *bench) wantListed(what string, paths ...string) {
	b.t.Helper()
	var left []string
	b.files.set(func() {
		for at := range b.files.servers[there].files {
			for _, path := range paths {
				if isInTrash(at) && strings.HasSuffix(at, "/"+path) {
					left = append(left, path)
				}
			}
		}
	})
	listed := b.inTrash()
	slices.Sort(left)
	slices.Sort(listed)
	if !slices.Equal(left, listed) {
		b.t.Errorf("%s: the server has %q in its trash, and the list %q", what, left, listed)
	}
}

// The user cancels an erase while the server is at one of several files. The server deletes that one all the same, and the
// list has to find out. The request leaves no mark at a file, unlike at a folder.
func TestCancelledEraseOfFiles(t *testing.T) {
	for _, isMove := range []bool{false, true} {
		for _, how := range []string{"cancelled", "crashed", "removed"} {
			synctest.Test(t, func(t *testing.T) {
				what := fmt.Sprintf("%s, a move %v", how, isMove)
				b, v, _ := newBetween(t)
				paths := []string{"f0", "f1", "f2"}
				var sources []wire.Location
				for _, path := range paths {
					v.put(path, "content of "+path)
					sources = append(sources, at(there, path))
				}
				if isMove {
					b.finish(b.take(paths...).ID)
				} else {
					b.finish(b.remove(sources...).ID)
				}
				b.files.set(func() { v.byItself, v.takes = true, time.Second })
				tr := b.erase(paths...)
				time.Sleep(1500 * time.Millisecond)
				if how == "crashed" {
					b.crash()
				}
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if how == "removed" {
					if err := b.Remove(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(24 * time.Hour)
				if n := len(b.inTrash()); n != 1 {
					t.Errorf("%s: %d things are in the list", what, n)
				}
				b.wantListed(what, paths...)
				b.clean(t)
			})
		}
	}
}

// The same with a link that the list has as the folder to which it leads. It goes as a whole too, and has no mark.
func TestCancelledEraseOfALink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("disk/y", "precious")
		v.put("disk/z", "content of z")
		v.links = map[string]string{"data": "disk"}
		b.finish(b.remove(at(there, "data/y")).ID)
		b.finish(b.take("data").ID)
		if e := b.entry("data"); e.MovedTo == nil || e.Holds != 1 {
			t.Fatalf("got %+v", e)
		}
		b.files.set(func() { v.byItself, v.takes = true, time.Second })
		tr := b.erase("data")
		b.until(tr.ID, "at work", func(wire.Transfer) bool { return b.files.is(func() bool { return len(v.busy) > 0 }) })
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(24 * time.Hour)
		if got := b.inTrash(); len(v.links) != 0 || !slices.Equal(got, []string{"data/y"}) {
			t.Errorf("the links are %v, and the list has %q", v.links, got)
		}
		b.clean(t)
	})
}

// One of several files has already gone from the trash. That is no trouble of the server, and says nothing about the
// others: they go at once, and none of them has failed.
func TestEraseBesideAFileThatIsGone(t *testing.T) {
	for _, gone := range [][]string{{"f0"}, {"f1"}, {"f0", "f2"}, {"f0", "f1", "f2", "f3"}} {
		synctest.Test(t, func(t *testing.T) {
			what := fmt.Sprint(gone)
			b, v, _ := newBetween(t)
			paths := []string{"f0", "f1", "f2", "f3"}
			for _, path := range paths {
				v.put(path, "content of "+path)
			}
			b.finish(b.take(paths...).ID)
			b.files.set(func() {
				for _, path := range gone {
					v.drop(v.atTrash(path))
				}
			})
			tr := b.erase(paths...)
			time.Sleep(time.Second)
			if tr = b.get(tr.ID); tr.State != wire.TransferFinished || tr.Files != (wire.FileCounts{Total: 4, Done: 4}) || tr.Reason != nil {
				t.Errorf("%s: after a second: %+v, %+v", what, tr, tr.Reason)
			}
			for _, it := range b.items(tr.ID, "") {
				if it.Attempts != 0 {
					t.Errorf("%s: %q has failed %d times", what, it.Source.Path, it.Attempts)
				}
			}
			if n := b.files.count("ask"); n > 1 {
				t.Errorf("%s: the server was asked %d times what is gone", what, n)
			}
			b.wantListed(what, paths...)
			b.clean(t)
		})
	}
}

// The same, but the engine crashes at one of the calls, or its answer is lost, or the user cancels there. Whatever has
// become of a file, the list knows it in the end, and all that was chosen can go.
func TestEraseBesideAFileThatIsGoneAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"crash", "lost answer", "cancel", "crash and cancel"} {
		points(t, how, func(t *testing.T, point string) (all []string) {
			synctest.Test(t, func(t *testing.T) {
				b, v, _ := newBetween(t)
				paths := []string{"f0", "f1", "f2", "f3"}
				for _, path := range paths {
					v.put(path, "content of "+path)
				}
				b.finish(b.take(append(paths, "docs")...).ID)
				b.files.set(func() {
					v.byItself, v.takes = strings.HasSuffix(how, "cancel"), time.Second
					v.drop(v.atTrash("f0"))
					v.drop(v.atTrash("f2"))
				})
				now, isLost := make(chan bool, 1), false
				calls := b.files.atPoint(point, func() {
					b.files.dead, isLost = strings.HasPrefix(how, "crash"), how == "lost answer"
					now <- true
				})
				b.files.set(func() {
					hook := b.files.hook
					b.files.hook = func(ctx context.Context, call string) (err error) {
						_ = hook(ctx, call)
						b.files.set(func() {
							if isLost {
								isLost, err = false, errTimeout
							}
						})
						return err
					}
				})
				tr := b.erase(append(paths, "docs")...)
				if point == "" {
					b.finish(tr.ID)
					all = calls()
					return
				}
				<-now
				if strings.HasPrefix(how, "crash") {
					b.crash()
				}
				if strings.HasSuffix(how, "cancel") {
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
					time.Sleep(24 * time.Hour)
				} else if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 5, Done: 5}) {
					t.Errorf("%s at %s: got %+v", how, point, tr.Files)
				}
				// What was gone before is only known if somebody has asked.
				for _, e := range b.trash("") {
					if e.Problem != nil || e.Unproven {
						t.Errorf("%s at %s: got %+v, %+v", how, point, e, e.Problem)
					}
				}
				if len(b.trash("")) > 0 {
					b.finish(b.erase(b.inTrash()...).ID)
				}
				if got := b.inTrash(); len(got) != 0 || len(b.without(there)) != 1 { // x was not chosen
					t.Errorf("%s at %s: the list has %q, and the server %v", how, point, got, b.without(there))
				}
				b.clean(t)
			})
			return all
		})
	}
}

// Whenever somebody wants to compare one of two files, the server does not show it, and right after that it is there. So it
// must not go. The other one has nothing to do with that.
func TestEraseBesideAFileThatIsHidden(t *testing.T) {
	for _, hidden := range []string{"x", "y"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.put("y", "content of y")
			b.finish(b.take("x", "y").ID)
			place := b.entry(hidden).Place
			b.files.before("list", func() error { b.files.set(func() { v.unseen = place }); return nil })
			for _, call := range []string{"ask", "erase"} {
				b.files.before(call, func() error { b.files.set(func() { v.unseen = "" }); return nil })
			}
			tr := b.finish(b.erase("x", "y").ID)
			for _, it := range b.items(tr.ID, "") {
				_, name := split(it.Source.Path)
				if (it.State == wire.ItemDone) != (name != hidden) || name != hidden && it.Attempts != 0 {
					t.Errorf("%s is hidden: got %+v, %+v", hidden, it, it.Error)
				}
			}
			b.wantListed(hidden+" is hidden", "x", "y")
			b.clean(t)
		})
	}
}

// Nothing can be deleted for good there, and some of several files have already gone. Each one gets the reason that is true
// for it: whoever takes everything off the list that is missing must not take the others.
func TestMissingFilesWhereNothingCanBeDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		paths := []string{"f0", "f1", "f2", "f3"}
		for _, path := range paths {
			v.put(path, "content of "+path)
		}
		b.finish(b.take(paths...).ID)
		b.files.set(func() {
			v.cannotErase = true
			v.drop(v.atTrash("f0"))
			v.drop(v.atTrash("f2"))
		})
		tr := b.finish(b.erase(paths...).ID)
		for _, it := range b.items(tr.ID, "") {
			_, name := split(it.Source.Path)
			if name == "f0" || name == "f2" {
				wantReason(t, name, it, wire.CodePathNotFound, fmt.Sprintf("%q is not at its place in the trash", name))
			} else {
				wantReason(t, name, it, wire.CodeCannotErase, "")
			}
		}
		if _, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true}); err != nil {
			t.Fatal(err)
		}
		b.wantListed("without those that are missing", paths...)
		b.clean(t)
	})
}

// An original can be unproven without a problem in the database. If nobody knows whether it is in the trash at all, the list
// says only that. Otherwise it names a problem, and then whoever has looked can take it off the list.
func TestForgetWhatNobodyHasCompared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.files.failing("move c_1:x", len(retryPauses)+1, errBadLuck)
		b.finish(b.take("docs", "x").ID)
		if e := b.entry("x"); !e.Unclear || e.Problem != nil {
			t.Errorf("nobody knows where it is, and the list says %+v", e.Problem)
		}
		_, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{b.entry("x").ID}})
		wantCode(t, err, wire.CodeBadRequest)
		b.clean(t)
	})
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("home/docs/a", "content of docs/a")
		b.unanswered(true)
		tr := b.finish(b.take("home/docs").ID)
		b.rename("home", "house")
		b.again(tr.ID)
		e := b.entry("house/docs")
		if e.Unclear || e.Problem == nil || !strings.Contains(e.Problem.Message, "nobody has compared") {
			t.Fatalf("got %+v, %+v", e, e.Problem)
		}
		if got := b.forget("house/docs"); got.Removed != 1 || got.Entries[0].Problem == nil || got.Entries[0].Problem.Message != e.Problem.Message {
			t.Errorf("got %+v", got)
		}
		if got := b.inTrash(); len(got) != 0 {
			t.Errorf("the list has %q", got)
		}
		b.clean(t)
	})
}

// Most of an original has been deleted. Nobody has counted what is left of it, so the totals do not promise its whole size.
func TestTotalsOfWhatIsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		b.files.set(func() { v.stuck = map[string]bool{v.atTrash("docs/a"): true} })
		b.finish(b.erase("docs").ID)
		if e, all := b.entry("docs"), b.totals(wire.TrashFilter{}); !e.Incomplete || e.Size != nil || all.Things != 1 || all.Bytes != 0 || all.Unsized != 1 {
			t.Errorf("got %+v, and in all %+v", e, all)
		}
	})
}

// A pause ends no rename that the server was asked for. That is known a moment later, so only an original of a move is worth
// a word before that. A server that does not answer is, in both cases.
func TestPausedDeleteThatIsStillAtWork(t *testing.T) {
	for _, isMove := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, _, _ := newBetween(t)
			var tr wire.Transfer
			b.files.before("move", func() error { time.Sleep(time.Hour); return nil })
			if isMove {
				tr = b.take("docs", "x")
			} else {
				tr = b.remove(at(there, "docs"), at(there, "x"))
			}
			b.until(tr.ID, "asked", func(wire.Transfer) bool { return b.files.count("move") == 2 })
			tr, err := b.Pause(t.Context(), tr.ID)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{false: 0, true: 2}[isMove]; len(tr.Warnings) != want {
				t.Errorf("a move %v: at once: %q", isMove, tr.Warnings)
			}
			time.Sleep(quietLimit)
			if tr = b.get(tr.ID); len(tr.Warnings) != 2 || !strings.Contains(tr.Warnings[0], "It is not known yet whether") {
				t.Errorf("a move %v: without an answer: %q", isMove, tr.Warnings)
			}
			time.Sleep(time.Hour)
			if tr = b.get(tr.ID); len(tr.Warnings) != 0 {
				t.Errorf("a move %v: at the end: %q", isMove, tr.Warnings)
			}
		})
	}
}

// Somebody takes an original off the list that has something new in it. It stays where it is, and so must everything around
// it that is still in the list, or a script that empties the trash would delete it with that.
func TestForgottenOriginalKeepsWhatIsAroundIt(t *testing.T) {
	const reason = `"home/docs/log" is inside of it, and may have something that is nowhere else`
	for _, isMove := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			what := fmt.Sprint("the folder around it was moved: ", isMove)
			b, v, _ := newBetween(t)
			v.put("home/docs/log/old", "old")
			v.put("home/docs/other", "other")
			v.put("home/more", "more")
			v.put("y", "y")
			b.finish(b.take("home/docs/log").ID)
			b.files.set(func() { v.put(v.atTrash("log")+"/late", "only here") })
			goes := func(path string) {
				if isMove {
					b.finish(b.take(path).ID)
				} else {
					b.finish(b.remove(at(there, path)).ID)
				}
			}
			goes("home/docs")
			b.finish(b.remove(at(there, "y")).ID)
			if tr := b.finish(b.empty().ID); tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) { // only y goes
				t.Fatalf("%s: got %+v", what, tr.Files)
			}
			goes("home")
			b.left(what, 3)
			if got := b.forget("home/docs/log"); !got.Entries[0].Unproven {
				t.Errorf("%s: got %+v", what, got.Entries)
			}
			check := func(when string) {
				t.Helper()
				b.left(what+", "+when, 2)
				for _, path := range []string{"home/docs", "home"} {
					if e := b.entry(path); !e.Unproven || e.Problem == nil || e.Problem.Code != wire.CodeChanged || !strings.Contains(e.Problem.Message, reason) {
						t.Errorf("%s, %s: %q has %+v, %+v", what, when, path, e, e.Problem)
					}
				}
			}
			check("forgotten")
			b.crash()
			check("after a restart")
			// Another problem does not hide the reason, and does not end it.
			b.files.failing("move c_1:.filebridge-trash", 1, &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no")})
			if back := b.finish(b.restoreOne("home").ID); back.Files.Failed != 1 {
				t.Errorf("%s: got %+v", what, back.Files)
			}
			check("after a restore that has failed")
			// Nor does it if the next one is taken off the list, too.
			b.forget("home/docs")
			b.left(what+", both forgotten", 1)
			if e := b.entry("home"); !strings.Contains(e.Problem.Message, `"home/docs/log" and 1 more are inside of it`) {
				t.Errorf("%s: got %+v", what, e.Problem)
			}
			if !b.hasFile("only here") {
				t.Errorf("%s: it is gone", what)
			}
			// Whoever has read that and chooses it deletes all of it.
			if it := b.eraseOne(b.entry("home").ID); it.State != wire.ItemDone || b.hasFile("only here") {
				t.Errorf("%s: got %+v", what, it.Error)
			}
			b.clean(t)
		})
	}
}

// An erase that has failed before it began is no permission for what was taken off the list since.
func TestRetryAfterSomethingInsideWasForgotten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs/sub").ID)
		b.finish(b.remove(at(there, "docs")).ID)
		b.files.set(func() { v.disks = map[string]bool{v.atTrash("docs/a"): true} })
		tr := b.finish(b.erase("docs").ID)
		if tr.Files.Failed != 1 || b.entry("docs").Incomplete {
			t.Fatalf("got %+v, %+v", tr.Files, b.entry("docs"))
		}
		b.files.set(func() { v.disks = nil; v.put(v.atTrash("sub")+"/new", "only here") })
		b.finish(b.erase("docs/sub").ID)
		b.forget("docs/sub")
		_, err := b.Retry(t.Context(), tr.ID)
		if e := wantCode(t, err, wire.CodeChanged); !strings.Contains(e.Message, `somebody has to look at "docs"`) {
			t.Errorf("got %v", err)
		}
		if !b.hasFile("only here") {
			t.Error("it is gone")
		}
		b.clean(t)
	})
}

// What is beside something that was forgotten, or around the folder to which a link leads, does not hold it.
func TestForgottenOriginalKeepsNothingElse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("disk/log/old", "old")
		v.put("home/a", "a")
		v.links = map[string]string{"home/data": "disk"}
		b.finish(b.take("home/data/log").ID)
		b.finish(b.remove(at(there, "home"), at(there, "docs"), at(there, "x")).ID)
		b.files.set(func() { v.disks = map[string]bool{b.placeOf("home") + "/a": true} })
		b.finish(b.erase("home").ID) // which finds the link, and deletes nothing
		b.files.set(func() { v.disks = nil; v.put(v.atTrash("log")+"/late", "only here") })
		b.finish(b.erase("home/data/log").ID)
		b.forget("home/data/log")
		for _, e := range b.trash("") {
			if e.Unproven {
				t.Errorf("got %+v", e)
			}
		}
		b.finish(b.empty().ID)
		if !b.hasFile("only here") || len(b.trash("")) != 0 {
			t.Errorf("the list has %q, and the server %v", b.inTrash(), v.everything())
		}
		b.clean(t)
	})
}

// When all files are copied, thousands of originals can wait. The look for something to copy reads each of them only to find
// out that it is none, so it comes last then.
func TestOriginalsAreFoundFirst(t *testing.T) {
	const ofCopies, ofOriginals = queued + " AND place >= 0", queued + " AND place < 0"
	move := transfer{operation: wire.OperationMove, connections: []string{there}, target: at(other, "in"), apart: true}
	for _, test := range []struct {
		files wire.FileCounts
		want  []string
	}{
		{wire.FileCounts{Total: 5, Done: 2}, []string{stateScan, stateMake, ofCopies, ofOriginals}},
		{wire.FileCounts{Total: 5, Done: 2, Skipped: 1, Failed: 2}, []string{stateScan, stateMake, ofOriginals, ofCopies}},
	} {
		move.files = test.files
		var got []string
		for _, l := range move.looks() {
			got = append(got, l.stage+l.which)
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("%+v: got %q, want %q", test.files, got, test.want)
		}
	}
	// Whatever the numbers say, both are found.
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.exec("CREATE TRIGGER wrong AFTER UPDATE OF done ON transfers BEGIN UPDATE transfers SET done = total WHERE n = new.n AND done <> total; END")
		tr := b.finish(b.take("docs", "x").ID)
		wantOriginals(t, "with wrong numbers", tr, 2, 2, 0)
		b.clean(t)
	})
}

// A question is open while another erase finds something in an original that its copy does not have. The yes is to what the
// question has said, and not to that. If it finds something once more, that is news again.
func TestEraseWithoutTheReasonRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		e := b.entry("docs")
		b.files.set(func() { v.put(e.Place+"/late", "only here") })
		b.finish(b.empty().ID)
		now := b.entry("docs")
		if now.Problem == nil || e.Mark != "" || now.Mark == "" {
			t.Fatalf("got %+v, and before that %+v", now, e)
		}
		erase := func(marks map[string]string) (wire.Transfer, error) {
			return b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{e.ID}, Marks: marks})
		}
		for _, read := range []map[string]string{{}, {e.ID: "something else"}, {"other": now.Mark}} {
			_, err := erase(read)
			wantCode(t, err, wire.CodeChanged)
		}
		_, err := b.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{Seen: b.totals(wire.TrashFilter{}).Seen}, Marks: map[string]string{}})
		wantCode(t, err, wire.CodeBadRequest)
		if got := b.inTrash(); len(got) != 1 {
			t.Errorf("the list has %q", got)
		}
		b.files.set(func() { v.put(e.Place+"/later", "only here too") })
		tr, err := erase(map[string]string{e.ID: now.Mark})
		if err != nil {
			t.Fatal(err)
		}
		b.finish(tr.ID)
		again := b.entry("docs")
		if again.Mark == "" || again.Mark == now.Mark {
			t.Errorf("got %+v, and before that %+v", again, now)
		}
		_, err = erase(map[string]string{e.ID: now.Mark})
		wantCode(t, err, wire.CodeChanged)
		// Whoever has read of it and has chosen it can also try once more.
		b.files.failing("erase", 1, wire.Errorf(wire.CodeRemoteDenied, "nobody may do that"))
		if tr, err = erase(map[string]string{e.ID: again.Mark}); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Failed != 1 {
			t.Errorf("got %+v", tr.Files)
		}
		if tr = b.again(tr.ID); tr.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and the list has %q", tr.Files, b.inTrash())
		}
		b.clean(t)
	})
}

// Something in an original can be nowhere else, and the original goes along with a chosen folder. So the user has to read of that too,
// whether the database has a problem for it or only the list says so, and also if the original itself has been taken off the list.
func TestEraseWithoutTheReasonReadInside(t *testing.T) {
	for name, prepare := range map[string]func(b *bench, v *server) (chosen, inside string){
		"something new": func(b *bench, v *server) (string, string) {
			b.finish(b.take("docs/sub").ID)
			b.files.set(func() { v.put(v.atTrash("sub")+"/late", "only here") })
			b.finish(b.empty().ID)
			b.finish(b.remove(at(there, "docs")).ID)
			return "docs", "docs/sub"
		},
		"nobody has compared it": func(b *bench, v *server) (string, string) {
			v.put("home/docs/a", "content of docs/a")
			b.unanswered(true)
			tr := b.finish(b.take("home/docs").ID)
			b.rename("home", "house")
			b.again(tr.ID)
			b.finish(b.remove(at(there, "house")).ID)
			return "house", "house/docs"
		},
		"taken off the list": func(b *bench, v *server) (string, string) {
			v.put("home/docs/log/old", "old")
			b.finish(b.take("home/docs/log").ID)
			b.files.set(func() { v.put(v.atTrash("log")+"/late", "only here") })
			b.finish(b.remove(at(there, "home/docs")).ID)
			b.finish(b.empty().ID)
			b.finish(b.remove(at(there, "home")).ID)
			b.forget("home/docs/log")
			return "home", "home/docs"
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			chosen, inside := prepare(b, v)
			e, other := b.entry(chosen), b.entry(inside)
			if other.Problem == nil || other.Problem.Code != wire.CodeChanged || other.Mark == "" || e.Holds == 0 {
				t.Fatalf("%s: got %+v, and inside of it %+v", name, e, other)
			}
			read := map[string]string{}
			if e.Mark != "" {
				read[e.ID] = e.Mark
			}
			erase := func() error {
				_, err := b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{e.ID}, Holds: map[string]int64{e.ID: e.Holds}, Marks: read})
				return err
			}
			before := len(b.trash(""))
			if err := wantCode(t, erase(), wire.CodeChanged); !strings.Contains(err.Message, other.Problem.Message) {
				t.Errorf("%s: got %v", name, err)
			}
			if got := len(b.trash("")); got != before {
				t.Errorf("%s: %d of %d entries are left", name, got, before)
			}
			read[other.ID] = other.Mark
			if err := erase(); err != nil {
				t.Errorf("%s, after it was read: %v", name, err)
			}
		})
	}
}
