package queue

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// points runs a test without an interruption, and then once for each call to a server. Do begins with the
// call before which something is to happen, or with an empty text, and returns all calls.
func points(t *testing.T, name string, do func(t *testing.T, point string) []string) {
	all := do(t, "")
	if len(all) < 10 {
		t.Errorf("%s: only %d points", name, len(all))
	}
	for _, point := range all {
		t.Run(name+" "+point, func(t *testing.T) {
			t.Parallel()
			do(t, point)
		})
	}
}

// atPoint calls do at one of the calls, and returns a function that has all calls so far.
func (f *fakeFiles) atPoint(point string, do func()) (all func() []string) {
	var calls []string
	passed := map[string]int{}
	f.set(func() {
		f.hook = func(_ context.Context, call string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			passed[call]++
			call = fmt.Sprint(call, " #", passed[call])
			calls = append(calls, call)
			if call == point {
				do()
			}
			return nil
		}
	})
	return func() []string {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(calls)
	}
}

// The engine crashes at the first call to a server, then in another run at the second one, and so on.
// Everything that was chosen is gone in the end, and nothing else.
func TestEraseCrashAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, byItself := range []bool{false, true} {
		points(t, fmt.Sprint("by itself=", byItself), func(t *testing.T, point string) (all []string) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.byItself, v.takes = byItself, 100*time.Millisecond
				for _, path := range []string{"d/a", "d/sub/b", "d/sub/c", "x", "y", "k", "e/z"} {
					v.put(path, path)
				}
				b.finish(b.remove(at(there, "d/sub/b"), at(there, "e/z")).ID)
				b.finish(b.remove(at(there, "d"), at(there, "x"), at(there, "y")).ID)
				crashed := make(chan bool, 1)
				calls := b.files.atPoint(point, func() {
					b.files.dead = true
					crashed <- true
				})
				tr := b.erase("d", "x", "d/sub/b", "e/z")
				for begin := time.Now(); tr.State != wire.TransferFinished; tr = b.get(tr.ID) {
					if time.Since(begin) > 24*time.Hour {
						t.Fatalf("after a crash at %s, this never ends: %+v, %+v", point, tr, tr.Reason)
					}
					select {
					case <-crashed:
						b.crash()
					default:
					}
					time.Sleep(time.Second)
				}
				if tr.Files != (wire.FileCounts{Total: 3, Done: 3}) {
					t.Errorf("after a crash at %s: %+v, %+v", point, tr.Files, b.items(tr.ID, wire.ItemFailed))
				}
				if got, want := b.without(there), map[string]string{"k": "k", "e/": "", ".filebridge-trash/op/y": "y"}; !maps.Equal(got, want) {
					t.Errorf("after a crash at %s: %v, want %v", point, got, want)
				}
				if e := one(t, b.trash("")); e.Path != "y" || e.Incomplete || e.Problem != nil {
					t.Errorf("after a crash at %s: %+v", point, e)
				}
				b.clean(t)
				all = calls()
			})
			return all
		})
	}
}

// The engine ends right after an erase has begun with a folder, and the next one finds a reason to keep it. If that is certain that nothing of it is gone, as in a
// vault, it can be put back with what was deleted in it before. Otherwise it cannot.
func TestEraseStaysWhole(t *testing.T) {
	t.Parallel()
	for _, isWhole := range []bool{false, true} {
		t.Run(fmt.Sprint(isWhole), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("d/a", "a")
				v.put("d/sub/b", "b")
				b.finish(b.remove(at(there, "d/sub")).ID)
				b.finish(b.remove(at(there, "d")).ID)
				if v.keeps = wire.Errorf(wire.CodeChanged, "somebody has saved something there"); isWhole {
					v.keeps = Whole{v.keeps}
				}
				crashed, once := make(chan bool), sync.Once{}
				b.files.set(func() {
					b.files.hook = func(_ context.Context, call string) error {
						if strings.HasPrefix(call, "erase ") {
							once.Do(func() {
								b.files.mu.Lock()
								b.files.dead = true
								b.files.mu.Unlock()
								close(crashed)
							})
						}
						return nil
					}
				})
				tr := b.erase("d")
				<-crashed
				b.crash()
				for tr = b.get(tr.ID); tr.State != wire.TransferFinished; tr = b.get(tr.ID) {
					time.Sleep(time.Second)
				}
				if tr.Files.Failed != 1 {
					t.Fatalf("the erase ends with %+v", tr.Files)
				}
				back, err := b.RestoreTrash(t.Context(), []string{b.entry("d").ID})
				if !isWhole {
					if wire.CodeOf(err) != wire.CodeChanged {
						t.Fatalf("a folder of which a part can be gone: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				b.finish(back.ID)
				if back, err = b.RestoreTrash(t.Context(), []string{b.entry("d/sub").ID}); err != nil {
					t.Fatal(err)
				}
				b.finish(back.ID)
				if got, want := b.without(there), map[string]string{"d/": "", "d/a": "a", "d/sub/": "", "d/sub/b": "b"}; !maps.Equal(got, want) {
					t.Errorf("put back, it is %v, want %v", got, want)
				}
				b.clean(t)
			})
		})
	}
}

// Somebody cancels after the server has begun with a folder and before anything of it is gone. Who does that wants to have it back. If the server can say that
// afterwards, as for a vault, it comes back with what was deleted in it before.
func TestEraseCancelledWhileWhole(t *testing.T) {
	t.Parallel()
	for _, isWhole := range []bool{false, true} {
		t.Run(fmt.Sprint(isWhole), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("d/a", "a")
				v.put("d/sub/b", "b")
				b.finish(b.remove(at(there, "d/sub")).ID)
				b.finish(b.remove(at(there, "d")).ID)
				v.isWhole = isWhole
				begun := make(chan bool, 1)
				b.files.set(func() {
					b.files.hook = func(ctx context.Context, call string) error {
						if strings.HasPrefix(call, "erase ") {
							begun <- true
							<-ctx.Done()
							return context.Cause(ctx)
						}
						return nil
					}
				})
				tr := b.erase("d")
				<-begun
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				for _, path := range []string{"d", "d/sub"} {
					back, err := b.RestoreTrash(t.Context(), []string{b.entry(path).ID})
					if !isWhole {
						if wire.CodeOf(err) != wire.CodeChanged {
							t.Errorf("a folder of which a part can be gone: %v", err)
						}
						return
					} else if err != nil {
						t.Fatal(err)
					}
					b.finish(back.ID)
				}
				if got, want := b.without(there), map[string]string{"d/": "", "d/a": "a", "d/sub/": "", "d/sub/b": "b"}; !maps.Equal(got, want) {
					t.Errorf("put back, it is %v, want %v", got, want)
				}
				b.clean(t)
			})
		})
	}
}

// The user cancels at each call, and puts back what he can as soon as that is allowed. What is back stays
// there, also at a server that goes on by itself, and also if the engine has crashed meanwhile.
func TestEraseCancelAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, how := range []struct{ byItself, crash, tells bool }{{}, {crash: true}, {byItself: true}, {byItself: true, crash: true}, {tells: true}} {
		points(t, fmt.Sprintf("%+v", how), func(t *testing.T, point string) (all []string) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.byItself, v.tells, v.takes = how.byItself, how.tells, 10*time.Second
				for i := range 4 {
					for _, folder := range []string{"d", "e"} {
						v.put(fmt.Sprintf("%s/%d", folder, i), "x")
					}
				}
				v.put("f", "x")
				b.finish(b.remove(at(there, "d"), at(there, "e"), at(there, "f")).ID)
				now := make(chan bool, 1)
				calls := b.files.atPoint(point, func() { now <- true })
				tr := b.erase("d", "e", "f")
				if point == "" {
					b.finish(tr.ID)
					all = calls()
					return
				}
				<-now
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if how.crash {
					b.crash()
				}
				count := func(folder string) (n int) {
					b.files.set(func() {
						for path := range v.files {
							if strings.HasPrefix(path, folder) {
								n++
							}
						}
					})
					return n
				}
				// Once the server has ended, everything is free again, whatever has become of it.
				var back wire.Transfer
				var err error
				for tries := 0; ; tries++ {
					var ids []string
					for _, e := range b.trash("") {
						if !e.Incomplete {
							ids = append(ids, e.ID)
						}
					}
					if len(ids) == 0 {
						break
					}
					if back, err = b.RestoreTrash(t.Context(), ids); err == nil {
						b.finish(back.ID)
						break
					}
					if code := wire.CodeOf(err); code != wire.CodeInUse && code != wire.CodeNotFound && code != wire.CodeChanged || tries > 1000 {
						t.Fatalf("cancelled at %s: %v", point, err)
					}
					time.Sleep(time.Second)
				}
				if back.Files.Failed != 0 {
					t.Errorf("cancelled at %s: %+v", point, back)
				}
				for _, folder := range []string{"d/", "e/"} {
					if n := count(folder); n != 0 && n != 4 {
						t.Errorf("cancelled at %s: %d files are back in %s", point, n, folder)
					}
				}
				before := []int{count("d/"), count("e/"), count("f")}
				time.Sleep(time.Hour)
				if after := []int{count("d/"), count("e/"), count("f")}; !slices.Equal(before, after) {
					t.Errorf("cancelled at %s: there were %v files, and later %v", point, before, after)
				}
				if got := b.get(tr.ID); len(got.Warnings) != 0 {
					t.Errorf("cancelled at %s: %q", point, got.Warnings)
				}
				for _, it := range b.items(tr.ID, "") {
					if it.State != wire.ItemDone && it.State != wire.ItemCancelled {
						t.Errorf("cancelled at %s: got %+v", point, it)
					}
				}
				// The rest can be deleted.
				if len(b.trash("")) > 0 {
					if tr := b.finish(b.empty().ID); tr.Files.Done != tr.Files.Total || len(b.trash("")) != 0 {
						t.Errorf("cancelled at %s: then got %+v", point, tr.Files)
					}
				}
				b.clean(t)
			})
			return all
		})
	}
}

// If the server says which things it has not begun with, they can still be put back after a cancellation.
func TestEraseWhatHasNotBegun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.tells = true
		for _, path := range []string{"d/a", "d/b", "e/a", "e/b"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d"), at(there, "e")).ID)
		b.files.waiting("unlink")
		tr := b.erase("d", "e")
		time.Sleep(1500 * time.Millisecond)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if d, e := b.entry("d"), b.entry("e"); !d.Incomplete || e.Incomplete {
			t.Errorf("got %+v and %+v", d, e)
		}
		if tr := b.finish(b.restoreOne("e").ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr)
		}
		b.clean(t)
	})
}

// After a pause nothing more is deleted, what is gone has no entry any more, and the rest is still taken.
func TestErasePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		var all []wire.Location
		for i := range 20 {
			v.put(fmt.Sprintf("d/%02d", i), "x")
			all = append(all, at(there, fmt.Sprintf("d/%02d", i)))
		}
		b.finish(b.remove(all...).ID)
		b.files.waiting("unlink")
		tr := b.empty()
		time.Sleep(5500 * time.Millisecond)
		if n := len(b.trash("")); n > 16 {
			t.Errorf("after 5 files, the list still has %d", n)
		}
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		left := len(v.files)
		if got := b.get(tr.ID); left != 15 && left != 14 || len(b.trash("")) != left || got.Files.Done != int64(20-left) || got.Erased != 0 || got.State != wire.TransferPaused {
			t.Errorf("%d files are left, and in the list %d: %+v", left, len(b.trash("")), got)
		}
		time.Sleep(time.Hour)
		if len(v.files) != left {
			t.Errorf("%d more are gone", left-len(v.files))
		}
		_, err := b.RestoreTrash(t.Context(), []string{b.trash("")[0].ID})
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != tr.ID || !strings.Contains(e.Message, "is being deleted for good") {
			t.Errorf("got %v", err)
		}
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 20 || b.items(tr.ID, "")[19].Attempts != 0 {
			t.Errorf("got %+v", tr)
		}
		b.clean(t)
	})
}

// As long as a server can still be deleting after a cancellation, everybody can read that, and nobody works
// with the same things. That holds also if the transfer was removed from the list.
func TestEraseThatGoesOn(t *testing.T) {
	for _, remove := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.byItself, v.takes = true, time.Second
			for i := range 60 {
				v.put(fmt.Sprintf("d/%02d", i), "x")
			}
			v.put("e", "e")
			b.finish(b.remove(at(there, "d"), at(there, "e")).ID)
			tr := b.erase("d")
			time.Sleep(3 * time.Second)
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(quietLimit)
			if got := b.get(tr.ID); len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "may still be deleting") {
				t.Errorf("the warnings are %q", got.Warnings)
			}
			if remove {
				if err := b.Remove(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				b.crash()
			}
			what, err := b.Unfinished(t.Context(), there)
			if err != nil || !strings.Contains(what, "may still be deleting") {
				t.Errorf("at the connection, there is still to do: %q, %v", what, err)
			}
			// The two are in the same folder. Whatever becomes of the first one, it does not come back.
			for path, code := range map[string]wire.Code{"d": wire.CodeChanged, "e": wire.CodeInUse} {
				_, err := b.RestoreTrash(t.Context(), []string{b.entry(path).ID})
				wantCode(t, err, code)
				_, err = b.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{b.entry(path).ID}})
				wantCode(t, err, wire.CodeInUse)
			}
			time.Sleep(5 * time.Minute)
			if e := one(t, b.trash("")); e.Path != "e" || e.Incomplete {
				t.Errorf("got %+v", e)
			}
			if what, err := b.Unfinished(t.Context(), there); err != nil || what != "" {
				t.Errorf("afterwards there is still to do: %q, %v", what, err)
			}
			b.finish(b.restoreOne("e").ID)
			b.clean(t)
		})
	}
}

// As long as nobody knows whether the server has ended, everything in the folder stays as it is, however
// long that takes. A server that answers with an error each time is not at work.
func TestEraseWithoutAnEnd(t *testing.T) {
	for _, err := range []error{errUnreachable, wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork), errBadLuck} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/a", "a")
			v.put("e", "e")
			b.finish(b.remove(at(there, "d"), at(there, "e")).ID)
			b.files.failing("unlink", 1, errBadLuck)
			b.files.before("ask", func() error { return err })
			tr := b.erase("d")
			time.Sleep(time.Hour + time.Second) // and not at the moment of a question
			_, restoreErr := b.RestoreTrash(t.Context(), []string{b.entry("e").ID})
			if err == errBadLuck {
				if got := b.get(tr.ID); got.State != wire.TransferFinished || got.Files.Done != 1 || restoreErr != nil {
					t.Errorf("%v: got %+v, %+v, %v", err, got, got.Reason, restoreErr)
				}
				return
			}
			if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodeOf(err) || !got.Reason.Retryable {
				t.Errorf("%v: got %+v, %+v", err, got, got.Reason)
			}
			wantCode(t, restoreErr, wire.CodeInUse)
			b.files.set(func() { b.files.hook = nil })
			if tr = b.finish(tr.ID); tr.Files.Done != 1 {
				t.Errorf("%v: got %+v", err, tr.Files)
			}
			b.finish(b.restoreOne("e").ID)
			b.clean(t)
		})
	}
}

// The connection is lost at one thing each time, although the server answers otherwise. That has an end, also after
// a cancellation, and everything beside it is free again.
func TestEraseThingThatEndsTheConnection(t *testing.T) {
	for _, how := range []string{"", "cancelled", "removed"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			for _, path := range []string{"bad/a", "beside/a", "other/a"} {
				v.put(path, path)
			}
			b.finish(b.remove(at(there, "bad"), at(there, "beside"), at(there, "other")).ID)
			b.files.before("lstat c_1:.filebridge-trash/op/bad", func() error { return errUnreachable })
			tr := b.erase("bad", "beside")
			if how != "" {
				b.until(tr.ID, "waiting", isWaiting)
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
			}
			if how == "removed" {
				if err := b.Remove(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Hour)
			if n := b.count("SELECT count(*) FROM uploads"); n != 0 {
				t.Errorf("%q: nobody has given up", how)
			}
			if how == "" {
				if tr = b.get(tr.ID); tr.Files.Failed != 2 || b.items(tr.ID, "")[0].Error.Code != wire.CodeRemoteUnreachable {
					t.Errorf("got %+v", tr)
				}
			}
			b.finish(b.restoreOne("other").ID)
			b.clean(t)
		})
	}
}

// As long as a server is at work with one thing, everything else goes on at the same connection, however often it
// is asked whether it has ended.
func TestServerAtWorkHoldsUpNobody(t *testing.T) {
	const files = 400 // four in a second
	for _, how := range []string{"erase", "cancelled erase", "removed erase", "move", "cancelled move", "removed move"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.byItself, v.takes = true, time.Hour
			v.put("big/a", "x")
			v.put("copies/", "")
			for i := range files {
				b.files.servers[here].put(fmt.Sprintf("small/%03d", i), "x")
			}
			var tr wire.Transfer
			if strings.HasSuffix(how, "move") {
				b.files.set(func() { b.files.late = func(Move) time.Duration { return time.Hour } })
				tr = b.remove(at(there, "big"))
			} else {
				b.finish(b.remove(at(there, "big")).ID)
				tr = b.empty()
			}
			time.Sleep(time.Second)
			b.files.set(func() { b.files.late = nil })
			switch what, _, _ := strings.Cut(how, " "); what {
			case "erase":
				b.crash() // or nobody asks as long as the call goes on
			case "cancelled", "removed":
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if what == "cancelled" {
					break
				}
				if err := b.Remove(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Minute + 500*time.Millisecond) // so no file arrives in the moment in which somebody asks
			b.files.waiting("put")
			for tr = b.create("", at(there, "copies"), at(here, "small")); tr.State != wire.TransferFinished; tr = b.get(tr.ID) {
				b.mu.Lock()
				g := b.gates[there]
				isShut := g != nil && g.reason != nil // only until the next file has arrived, but nothing new begins meanwhile
				b.mu.Unlock()
				if isShut || isWaiting(tr) {
					t.Fatalf("%s: the others wait after %d: %+v", how, tr.Files.Done, tr.Reason)
				}
				time.Sleep(50 * time.Millisecond)
			}
			if b.count("SELECT count(*) FROM uploads") == 0 {
				t.Errorf("%s: the server is not at work any more", how)
			}
			time.Sleep(3 * time.Hour)
			b.clean(t)
		})
	}
}

// The same, looked at from the gate: it stays open while a server is at work with a move that nobody wants any more, also if its transfer is
// not in the list any more. Whether others notice a gate that is shut for a moment is a matter of luck.
func TestServerAtWorkKeepsItsGateOpen(t *testing.T) {
	for _, isRemoved := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[there].put("big/a", "x")
			b.files.set(func() { b.files.late = func(Move) time.Duration { return time.Hour } })
			tr := b.remove(at(there, "big"))
			time.Sleep(time.Second)
			b.files.set(func() { b.files.late = nil })
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if isRemoved {
				if err := b.Remove(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Minute)        // the first question can shut it
			asked := b.files.count("look") // which comes before each question
			for range 6000 {
				if shut := b.Shut(at(there, "")); shut != nil {
					t.Fatalf("removed %v: %+v", isRemoved, shut)
				}
				time.Sleep(100 * time.Millisecond)
			}
			if b.files.count("look") < asked+5 {
				t.Errorf("removed %v: nobody asks any more", isRemoved)
			}
			time.Sleep(3 * time.Hour)
			b.clean(t)
		})
	}
}

// Without the connection, nobody can ask any more.
func TestEraseAtARemovedConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("d/a", "a")
		b.finish(b.remove(at(there, "d")).ID)
		b.files.failing("unlink", 1, errUnreachable)
		b.files.failing("ask", 1, errUnreachable)
		tr := b.erase("d")
		time.Sleep(time.Second)
		b.files.set(func() { delete(b.files.servers, there) })
		tr = b.finish(tr.ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodeNotFound {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		if err := b.ForgetTrash(t.Context(), there); err != nil {
			t.Fatal(err)
		}
		b.clean(t)
	})
}

// A lost connection costs an attempt only if nothing was deleted since the last one.
func TestEraseLostConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		every    int // after how many files the connection is lost
		attempts int
		state    wire.ItemState
	}{{20, 0, wire.ItemDone}, {0, 3, wire.ItemFailed}} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			for i := range 200 {
				v.put(fmt.Sprintf("d/%03d", i), "x")
			}
			b.finish(b.remove(at(there, "d")).ID)
			n, lost := 0, 0
			b.files.before("unlink", func() error {
				if n++; test.every == 0 || n%test.every == 0 {
					lost++
					return errUnreachable
				}
				return nil
			})
			tr := b.finish(b.empty().ID)
			it := one(t, b.items(tr.ID, ""))
			if it.State != test.state || it.Attempts != test.attempts || lost < 4 || it.Error != nil && it.Error.Code != wire.CodeRemoteUnreachable {
				t.Errorf("after %d lost connections: %+v, %+v, and %d files are left", lost, it, it.Error, len(v.files))
			}
			if test.state == wire.ItemFailed && b.entry("d").Problem == nil {
				t.Error("the list does not say why")
			}
			b.clean(t)
		})
	}
}

// Every other error of the whole call is tried again twice, and no permission not at all.
func TestEraseThatFails(t *testing.T) {
	for _, test := range []struct {
		err   error
		calls int
	}{{errBadLuck, 3}, {wire.Errorf(wire.CodeRemoteDenied, "not for you"), 1}} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			for _, path := range []string{"a", "b", "c"} {
				v.put(path, path)
			}
			b.finish(b.remove(at(there, "a"), at(there, "b"), at(there, "c")).ID)
			b.files.failing("erase", 100, test.err)
			tr := b.finish(b.empty().ID)
			if tr.Files.Failed != 3 || b.files.count("erase") != test.calls {
				t.Errorf("got %+v after %d calls", tr.Files, b.files.count("erase"))
			}
			for _, it := range b.items(tr.ID, "") {
				if it.Attempts != 3 || it.Error.Code != wire.CodeOf(test.err) {
					t.Errorf("got %+v, %+v", it, it.Error)
				}
			}
			for _, e := range b.trash("") {
				if e.Problem == nil || e.Problem.Code != wire.CodeOf(test.err) {
					t.Errorf("got %+v", e)
				}
			}
			b.clean(t)
		})
	}
}

// Two things are tried again. One of them has an end of its own, and that is not what is wrong with the other one.
func TestEraseProblemsOfTheirOwn(t *testing.T) {
	denied := wire.Errorf(wire.CodeRemoteDenied, "not for you")
	for _, test := range []struct {
		name  string
		make  func(b *bench, v *server) // what happens to a before the second try
		where string                    // which call is refused then
		want  wire.Code                 // the problem of a, if it still has an entry
	}{
		{"it is back", func(b *bench, _ *server) { b.finish(b.restoreOne("a").ID) }, "erase", ""},
		{"it is gone", func(b *bench, v *server) { b.files.set(func() { delete(v.files, b.placeOf("a")) }) }, "lstat c_1:.filebridge-trash/op/b", ""},
		{"it is not the same", func(b *bench, v *server) {
			b.files.set(func() { v.files[b.placeOf("a")].text = "longer" })
		}, "lstat c_1:.filebridge-trash/op/b", wire.CodeChanged},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("a", "a")
			v.put("b", "b")
			b.finish(b.remove(at(there, "a"), at(there, "b")).ID)
			b.files.failing("erase", 1, denied)
			tr := b.finish(b.erase("a", "b").ID)
			test.make(b, v)
			b.files.before(test.where, func() error { return denied })
			b.again(tr.ID)
			for _, e := range b.trash("") {
				want := wire.CodeRemoteDenied
				if e.Path == "a" {
					want = test.want
				}
				if e.Problem == nil || e.Problem.Code != want {
					t.Errorf("%s: %s has %+v, want %s", test.name, e.Path, e.Problem, want)
				}
			}
			if got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true}); err != nil || got.Removed != 0 {
				t.Errorf("%s: got %+v, %v", test.name, got, err)
			}
			b.clean(t)
		})
	}
}

// If nothing has happened, the entry says so. Only a server that was reached can have deleted something.
func TestEraseMarks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"d/a", "d/in", "k/a"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d/in")).ID)
		b.finish(b.remove(at(there, "d"), at(there, "k")).ID)
		b.files.set(func() { v.down = errUnreachable })
		tr := b.empty()
		time.Sleep(time.Hour)
		if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodeRemoteUnreachable {
			t.Errorf("got %+v, %+v", got, got.Reason)
		}
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		for _, e := range b.trash("") {
			if e.Incomplete || e.Erasing {
				t.Errorf("the server was never reached: %+v", e)
			}
		}
		b.files.set(func() { v.down, v.cannotErase = nil, true })
		time.Sleep(longestPause)
		tr = b.finish(b.empty().ID)
		if it := b.items(tr.ID, "")[0]; it.State != wire.ItemFailed || it.Error.Code != wire.CodeCannotErase || it.Attempts != 1 {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		for _, e := range b.trash("") {
			if e.Incomplete || (e.Problem != nil) != (e.Path != "d/in") {
				t.Errorf("the server cannot do it: %+v", e)
			}
		}
		b.files.set(func() { v.cannotErase = false })
		b.finish(b.empty().ID)
		b.clean(t)
	})
}

// The first thing that is gone opens the gate of the connection. Otherwise everything else there would wait
// for an hour until a large folder is gone.
func TestEraseOpensTheGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for i := range 600 {
			v.put(fmt.Sprintf("big/%03d", i), "x")
		}
		v.put("a", "a")
		v.put("b", "b")
		b.finish(b.remove(at(there, "big")).ID)
		v.takes = time.Second
		// The connection is lost while the first look has been answered already.
		var other wire.Transfer
		b.files.before("lstat", func() error {
			if other.ID == "" {
				b.files.failing("look c_1:a", 1, errUnreachable)
				other = b.remove(at(there, "a"))
				b.until(other.ID, "waiting", isWaiting)
			}
			return nil
		})
		big := b.empty()
		b.until(big.ID, "begun", func(t wire.Transfer) bool { return t.Erased > 0 })
		begin := time.Now()
		b.finish(other.ID)
		if took := time.Since(begin); took > 2*time.Second {
			t.Errorf("a small delete has waited for %v", took)
		}
		if got := b.get(big.ID); got.State != wire.TransferActive || got.Erased == 0 {
			t.Errorf("the large one: %+v, %+v", got, got.Reason)
		}
		b.finish(big.ID)
		b.clean(t)
	})
}

// Four folders at a time, and one more for a transfer that would have none. Copies and moves have places of
// their own.
func TestEraseSideBySide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.takes = time.Second
		var all []wire.Location
		for i := range 6 {
			for j := range 100 {
				v.put(fmt.Sprintf("%d/big/%02d", i, j), "x")
			}
			all = append(all, at(there, fmt.Sprintf("%d/big", i)))
		}
		b.files.servers[here].put("small", "x")
		b.finish(b.remove(all...).ID)
		b.finish(b.remove(at(here, "small")).ID)
		big := b.erase("0/big", "1/big", "2/big", "3/big", "4/big", "5/big")
		time.Sleep(10 * time.Second)
		if n := len(b.items(big.ID, wire.ItemErasing)); n != workers {
			t.Errorf("%d folders at the same time", n)
		}
		begin := time.Now()
		b.finish(b.erase("small").ID)
		if took := time.Since(begin); took > 2*time.Second {
			t.Errorf("a small file has waited for %v", took)
		}
		b.files.servers[here].put("c", "c")
		b.finish(b.remove(at(here, "c")).ID)
		if took := time.Since(begin); took > 5*time.Second {
			t.Errorf("a delete has waited for %v", took)
		}
		b.finish(big.ID)
		b.clean(t)
	})
}

// One connection is slow, and the transfer is about another one too.
func TestEraseSharesItsPlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, "c_1", "c_2")
		b.files.servers["c_1"].takes = time.Hour
		for _, connection := range []string{"c_2", "c_1"} { // the newest come first
			var all []wire.Location
			for i := range 10 {
				b.files.servers[connection].put(fmt.Sprintf("%d/a", i), "x")
				all = append(all, at(connection, fmt.Sprintf("%d/a", i)))
			}
			b.finish(b.remove(all...).ID)
		}
		tr := b.empty()
		time.Sleep(time.Minute)
		if got := b.get(tr.ID); got.Files.Done != 10 || len(b.trash("c_2")) != 0 {
			t.Errorf("got %+v, and %d are left at the second connection", got.Files, len(b.trash("c_2")))
		}
		if n := len(b.items(tr.ID, wire.ItemErasing)); n != workers {
			t.Errorf("%d are being deleted at the first connection", n)
		}
		// These are busy for an hour. Something at the other one has a place all the same.
		b.files.servers["c_2"].put("b", "x")
		b.finish(b.remove(at("c_2", "b")).ID)
		begin := time.Now()
		b.mustWrite(fmt.Sprintf(`INSERT INTO items (transfer, kind, source_connection, source_path, target_path, state, how, trash)
			SELECT transfers.n, 'file', 'c_2', trash.place, substr(trash.place, 1, length(trash.place) - 2), 'queued', 'erase', trash.n FROM transfers, trash WHERE transfers.id = '%s' AND trash.path = 'b'`, tr.ID))
		b.mustWrite("UPDATE trash SET restore = (SELECT max(n) FROM transfers WHERE operation = 'erase') WHERE path = 'b'")
		b.nudge()
		b.until(tr.ID, "done with that", func(t wire.Transfer) bool { return t.Files.Done == 11 })
		if took := time.Since(begin); took > time.Minute {
			t.Errorf("it has waited for %v", took)
		}
		b.finish(tr.ID)
		b.clean(t)
	})
}

// While a large folder is being deleted, the user tries again what has failed beside it. That has to wait, and must
// not keep the other folders from going on.
func TestEraseRetriedBesideALargeFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		all := []wire.Location{at(there, "d/big")}
		v.put("d/big", "x")
		const many = 3 * workers
		for i := range many {
			for _, folder := range []string{"d", fmt.Sprint("e", i)} {
				path := fmt.Sprintf("%s/%02d", folder, i)
				v.put(path, "x")
				all = append(all, at(there, path))
			}
		}
		b.finish(b.remove(all...).ID)
		b.mustWrite("UPDATE trash SET n = n + 1000 * (path <> 'd/big') + 1000 * (path LIKE 'd/%')") // the folder d comes first, and there the large one last
		b.files.set(func() {
			v.stuck = map[string]bool{}
			for path := range v.files {
				if strings.HasPrefix(path, "d/") && !strings.HasSuffix(path, "/big") {
					v.stuck[path] = true
				}
			}
		})
		b.files.waiting("lstat c_1:d/")
		b.files.before("unlink c_1:e", func() error { time.Sleep(time.Hour); return nil })
		b.files.before("unlink c_1:d/.filebridge-trash/op/big", func() error { time.Sleep(20 * many * time.Hour); return nil })
		tr := b.empty()
		b.until(tr.ID, "done with what is stuck", func(t wire.Transfer) bool { return t.Files.Failed == many })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(many * time.Hour)
		if got := b.get(tr.ID); got.Files.Done != many || got.Files.Failed != 0 {
			t.Errorf("got %+v", got.Files)
		}
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
	})
}

// As long as the server is away, there is nothing to write down about thousands of things.
func TestEraseWhileTheServerIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.fillTrash(there, 500)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		tr := b.empty()
		b.mustWrite("CREATE TABLE noted (n)")
		b.mustWrite("CREATE TRIGGER counts AFTER UPDATE ON items BEGIN INSERT INTO noted VALUES (new.n); END")
		time.Sleep(time.Hour)
		if n, tries := b.count("SELECT count(*) FROM noted"), b.files.count("folder"); tries < 10 || n > 3*tries {
			t.Errorf("%d changes for %d tries", n, tries)
		}
		if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodeRemoteUnreachable {
			t.Errorf("got %+v, %+v", got, got.Reason)
		}
		b.mustWrite("DROP TRIGGER counts")
		b.files.set(func() { b.files.servers[there].down = nil })
		if tr = b.finish(tr.ID); tr.Files.Done != 500 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// Many things are not what the list has, and then the server is gone. A cancellation ends the looks at them.
func TestEraseChangedAndCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		const many = 50
		var all []wire.Location
		for i := range many {
			v.put(fmt.Sprintf("d/%02d", i), "x")
			all = append(all, at(there, fmt.Sprintf("d/%02d", i)))
		}
		b.finish(b.remove(all...).ID)
		b.files.set(func() {
			for _, d := range v.files {
				d.mtime = d.mtime.Add(time.Hour)
			}
		})
		looks := b.files.count("look")
		b.files.before("look", func() error { time.Sleep(30 * time.Second); return errTimeout })
		tr := b.empty()
		time.Sleep(time.Second)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if n := b.files.count("look") - looks; n != 1 || b.count("SELECT count(*) FROM uploads") != 0 {
			t.Errorf("a minute after the cancellation, there were %d looks", n)
		}
		b.files.set(func() { b.files.hook = nil })
		// What nobody has looked at ends in the same way once more.
		if tr = b.finish(b.empty().ID); tr.Files.Failed != many {
			t.Errorf("got %+v", tr.Files)
		}
		if tr = b.finish(b.empty().ID); tr.Files.Done != many {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// recorder keeps what is written into the log.
type recorder struct {
	mu   sync.Mutex
	text strings.Builder
}

func (r *recorder) Write(line []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.Write(line)
}

func (r *recorder) count(text string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Count(r.text.String(), text)
}

func (b *bench) record() *recorder {
	r := new(recorder)
	b.log = slog.New(slog.NewTextHandler(r, nil))
	return r
}

// The log is for errors, and an erase without one leaves it empty.
func TestEraseLeavesTheLogEmpty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		log := b.record()
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.put("b", "b")
		b.finish(b.remove(at(there, "d"), at(there, "b")).ID)
		b.finish(b.empty().ID)
		if log.count("") != 1 {
			t.Errorf("it has %s", log.text.String())
		}
		b.clean(t)
	})
}

// If the database cannot be written, the results wait, and nobody tries it again with every single one.
func TestEraseManyWithoutTheDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		log := b.record()
		const many = 5 * mostNews
		b.fillTrash(there, many)
		b.files.before("erase", func() error {
			b.mustWrite("CREATE TRIGGER IF NOT EXISTS full BEFORE DELETE ON trash BEGIN SELECT raise(ABORT, 'the disk is full'); END")
			return nil
		})
		tr := b.empty()
		time.Sleep(time.Second)
		if n := log.count("the disk is full"); n == 0 || n > 10 {
			t.Errorf("it was tried %d times", n)
		}
		b.mustWrite("DROP TRIGGER full")
		b.files.set(func() { b.files.hook = nil })
		if tr = b.finish(tr.ID); tr.Files.Done != many || len(b.trash("")) != 0 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// The transfer that has once deleted the things has all their names. It is sent when a step has ended, and not
// each time that something is written down.
func TestEraseIsNoNewsForOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		var all []wire.Location
		for i := range 60 {
			v.put(fmt.Sprintf("d/%02d", i), "x")
			all = append(all, at(there, fmt.Sprintf("d/%02d", i)))
		}
		deleted := b.finish(b.remove(all...).ID)
		time.Sleep(time.Minute)
		news := b.listen(0)
		v.takes = time.Second
		tr := b.finish(b.empty().ID)
		time.Sleep(time.Minute)
		news.mu.Lock()
		defer news.mu.Unlock()
		sent := map[string]int{}
		for _, tr := range news.changed {
			sent[tr.ID]++
		}
		last := news.changed[slices.IndexFunc(news.changed, func(tr wire.Transfer) bool { return tr.ID == deleted.ID })]
		if sent[deleted.ID] != 1 || last.InTrash != 0 || sent[tr.ID] < 30 {
			t.Errorf("the erase was sent %d times, and the other one %d times: %+v", sent[tr.ID], sent[deleted.ID], last)
		}
		b.clean(t)
	})
}

// The database cannot be written at some moment. When it can, everything comes to its end.
func TestEraseWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"items", "uploads", "trash"} {
		for _, change := range []string{"UPDATE", "INSERT", "DELETE"} {
			for _, when := range []string{"folder", "unlink", "after erase"} {
				what := fmt.Sprintf("%s of %s at %s", change, table, when)
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.files.servers[there]
					for _, path := range []string{"d/a", "d/b", "x", "y"} {
						v.put(path, path)
					}
					b.finish(b.remove(at(there, "d"), at(there, "x"), at(there, "y")).ID)
					isFull := false
					b.files.before(when, func() error {
						if !isFull {
							isFull = true
							b.mustWrite("CREATE TRIGGER full BEFORE " + change + " ON " + table + " BEGIN SELECT raise(ABORT, 'the disk is full'); END")
						}
						return nil
					})
					tr := b.erase("d", "x")
					time.Sleep(time.Minute)
					b.mustWrite("DROP TRIGGER full")
					if tr = b.finish(tr.ID); tr.Files.Done != 2 {
						t.Errorf("%s: got %+v", what, tr.Files)
					}
					if e := one(t, b.trash("")); e.Path != "y" || e.Incomplete {
						t.Errorf("%s: got %+v", what, e)
					}
					b.clean(t)
				})
			}
		}
	}
}

// If the engine crashes twice in the same step, that waits, and everything else goes on first.
func TestEraseStepThatCrashes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"d/a", "d/b", "e/c"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d/a"), at(there, "d/b"), at(there, "e/c")).ID)
		crashes := make(chan bool, 1)
		n := 0
		b.files.before("unlink c_1:d/", func() error {
			if n++; n <= 3 {
				b.files.set(func() { b.files.dead = true })
				crashes <- true
			}
			return nil
		})
		tr := b.erase("d/a", "d/b")
		for range 3 {
			<-crashes
			b.crash()
		}
		begin := time.Now()
		b.finish(b.erase("e/c").ID)
		if took := time.Since(begin); took > time.Second || !slices.Equal(b.inTrash(), []string{"d/a", "d/b"}) {
			t.Errorf("after %v, in the trash are %q", took, b.inTrash())
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 2 || time.Since(begin) < firstPause {
			t.Errorf("after %v: %+v", time.Since(begin), tr.Files)
		}
		b.clean(t)
	})
}

// Any call can fail, before or after the server has done its work. That is found out, and costs nothing but
// time.
func TestEraseLostAnswerAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, how := range []struct {
		name     string
		err      error
		byItself bool
	}{{"unreachable", errUnreachable, false}, {"timeout", errTimeout, true}, {"bad luck", errBadLuck, false}} {
		points(t, how.name, func(t *testing.T, point string) (all []string) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.byItself = how.byItself
				for _, path := range []string{"d/a", "d/sub/b", "x", "y", "e/z"} {
					v.put(path, path)
				}
				b.finish(b.remove(at(there, "d"), at(there, "x"), at(there, "y"), at(there, "e/z")).ID)
				passed := map[string]int{}
				b.files.set(func() {
					b.files.hook = func(_ context.Context, call string) error {
						b.files.mu.Lock()
						defer b.files.mu.Unlock()
						passed[call]++
						call = fmt.Sprint(call, " #", passed[call])
						all = append(all, call)
						if call == point {
							return how.err
						}
						return nil
					}
				})
				tr := b.finish(b.erase("d", "x", "e/z").ID)
				if tr.Files != (wire.FileCounts{Total: 3, Done: 3}) || len(tr.Warnings) != 0 {
					t.Errorf("%v at %s: %+v, %+v", how.err, point, tr.Files, b.items(tr.ID, wire.ItemFailed))
				}
				if e := one(t, b.trash("")); e.Path != "y" || e.Incomplete || e.Problem != nil {
					t.Errorf("%v at %s: %+v", how.err, point, e)
				}
				if got, want := b.without(there), map[string]string{"e/": "", ".filebridge-trash/op/y": "y"}; !maps.Equal(got, want) {
					t.Errorf("%v at %s: %v, want %v", how.err, point, got, want)
				}
				b.clean(t)
			})
			return all
		})
	}
}

// Between a failure and the next try, somebody can give the folder around the trash another name, or put
// something back.
func TestEraseAgainAfterARename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		for _, path := range []string{"d/a/x", "d/b/x", "d/c"} {
			v.put(path, path)
		}
		b.finish(b.remove(at(there, "d/a"), at(there, "d/b"), at(there, "d/c")).ID)
		b.files.set(func() {
			v.stuck = map[string]bool{b.placeOf("d/a") + "/x": true, b.placeOf("d/b") + "/x": true, b.placeOf("d/c"): true}
		})
		tr := b.finish(b.empty().ID)
		if tr.Files.Failed != 3 {
			t.Fatalf("got %+v", tr.Files)
		}
		b.files.set(func() { v.stuck = nil })
		b.finish(b.restoreOne("d/c").ID) // a file is there or not, so it can come back
		b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "d")), Target: new(at(there, "")), Name: "e"}).ID)
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		tr = b.finish(tr.ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodePathNotFound || tr.Files.Done != 2 {
			t.Errorf("got %+v, %+v", tr.Files, it.Error)
		}
		b.wantTree(there, map[string]string{"e/": "", "e/c": "d/c", "e/.filebridge-trash/": ""})
		b.clean(t)
	})
}

// After a crash, a server can still be at work in one folder for minutes. The other folders do not wait for
// that, however many things are in the first one.
func TestEraseBesideAServerAtWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.byItself = true
		all := []wire.Location{at(there, "e/x")}
		v.put("e/x", "x")
		for i := range 30 {
			v.put(fmt.Sprintf("d/%02d", i), "x")
			all = append(all, at(there, fmt.Sprintf("d/%02d", i)))
		}
		b.finish(b.remove(at(there, "e/x")).ID) // the older one comes last
		b.finish(b.remove(all[1:]...).ID)
		b.files.before("erase c_1:d/", func() error { b.files.set(func() { v.takes = time.Hour }); return nil })
		b.files.before("folder c_1:e/", func() error { time.Sleep(time.Minute); return nil })
		tr := b.empty()
		time.Sleep(time.Second)
		b.files.set(func() { v.takes = 0; b.files.hook = nil })
		b.crash()
		begin := time.Now()
		b.until(tr.ID, "done with something", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		if took := time.Since(begin); took > 2*time.Minute || slices.Contains(b.inTrash(), "e/x") {
			t.Errorf("after %v, in the trash are %q", took, b.inTrash())
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 31 {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// While the engine asks whether the folder is there, another transfer finds out that the password is wrong. So the
// request to delete is never sent, and nothing may count as half gone.
func TestEraseThatWasNeverSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.put("e", "e")
		b.finish(b.remove(at(there, "d")).ID)
		b.files.waiting("folder c_1:.filebridge-trash/op")
		erase := b.erase("d")
		time.Sleep(500 * time.Millisecond)
		b.files.failing("list c_1:", 1, wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
		other := b.create("", at(here, ""), at(there, "e"))
		time.Sleep(time.Minute)
		for _, id := range []string{erase.ID, other.ID} {
			if tr := b.get(id); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteAuthFailed {
				t.Fatalf("got %s, %+v", tr.State, tr.Reason)
			}
		}
		if n := b.files.count("erase "); n != 0 {
			t.Fatalf("the server was asked %d times to delete", n)
		}
		if e := b.entry("d"); e.Incomplete {
			t.Errorf("nothing was sent, and the list has %+v", e)
		}
		if _, err := b.Cancel(t.Context(), erase.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Resume(t.Context(), other.ID); err != nil {
			t.Fatal(err)
		}
		b.finish(other.ID)
		time.Sleep(time.Minute)
		b.finish(b.restoreOne("d").ID)
		if got := b.without(there); got["d/a"] != "a" {
			t.Errorf("got %v", got)
		}
		b.clean(t)
	})
}
