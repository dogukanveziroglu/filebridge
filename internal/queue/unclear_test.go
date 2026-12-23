package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// errorsAt makes the calls that begin with prefix fail, one after the other with these errors. An error
// that is nil lets the call pass.
func (f *fakeFiles) errorsAt(prefix string, errs ...error) {
	f.set(func() {
		f.hook = func(_ context.Context, call string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(errs) == 0 || !strings.HasPrefix(call, prefix) {
				return nil
			}
			err := errs[0]
			errs = errs[1:]
			return err
		}
	})
}

var (
	errBadLuck = wire.Errorf(wire.CodeRemoteError, "bad luck")
	errTimeout = wire.Errorf(wire.CodeRemoteTimeout, "no answer")
)

// oneMove is a transfer that gives the folder d another place.
type oneMove struct {
	name     string
	from, to string // where the folder is before and afterwards
	make     func(b *bench) wire.Transfer
}

var allMoves = []oneMove{
	{"move", "d", "t/d", func(b *bench) wire.Transfer { return b.move(at(there, "t"), at(there, "d")) }},
	{"rename", "d", "e", func(b *bench) wire.Transfer {
		return b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "d")), Target: new(at(there, "")), Name: "e"})
	}},
	{"delete", "d", ".filebridge-trash/op/d", func(b *bench) wire.Transfer { return b.remove(at(there, "d")) }},
	{"restore", ".filebridge-trash/op/d", "d", func(b *bench) wire.Transfer { return b.restoreOne("d") }},
}

// prepare makes the folder d, and puts it into the trash if it is to come back from there.
func (g oneMove) prepare(b *bench) *server {
	v := b.files.servers[there]
	v.put("d/a", "content of a")
	v.put("t/", "")
	if g.name == "restore" {
		b.finish(b.remove(at(there, "d")).ID)
	}
	return v
}

// wantAt makes sure that the content of the folder d is at exactly one place.
func (b *bench) wantAt(what, path string) {
	b.t.Helper()
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	var found []string
	for other, d := range b.files.servers[there].files {
		if d.text == "content of a" {
			found = append(found, plainPath(other))
		}
	}
	if len(found) != 1 || found[0] != path+"/a" {
		b.t.Errorf("%s: it is at %q, want %q", what, found, path+"/a")
	}
}

// The answer of the server is lost, before or after it has done its work. The next call finds out.
func TestLostAnswer(t *testing.T) {
	t.Parallel()
	for _, test := range allMoves {
		for _, prefix := range []string{"move", "after move"} {
			for _, errs := range [][]error{{errBadLuck}, {errTimeout}, {errUnreachable}, {errBadLuck, errBadLuck}, {errTimeout, errTimeout, errTimeout}, {errBadLuck, errTimeout}} {
				for _, crash := range []bool{false, true} {
					what := fmt.Sprintf("%s, %s, %v, crash %v", test.name, prefix, errs, crash)
					synctest.Test(t, func(t *testing.T) {
						b := newBench(t)
						test.prepare(b)
						b.files.errorsAt(prefix, errs...)
						tr := test.make(b)
						got := b.until(tr.ID, "waiting", func(t wire.Transfer) bool { return t.State == wire.TransferWaiting })
						if !got.Reason.Retryable || got.Reason.Code != wire.CodeOf(errs[0]) {
							t.Errorf("%s: it waits for %+v", what, got.Reason)
						}
						if n := b.count("SELECT count(*) FROM uploads WHERE step <> 'copy'"); n != 1 {
							t.Errorf("%s: %d moves are written down", what, n)
						}
						if test.name == "delete" && (got.InTrash != 0 || b.count("SELECT count(*) FROM trash WHERE upload <> 0") != 1) {
							t.Errorf("%s: nobody knows whether it is in the trash, but %d are", what, got.InTrash)
						}
						if crash {
							b.crash()
						}
						tr = b.finish(tr.ID)
						if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemDone || it.Error != nil || it.Attempts != 0 || len(tr.Warnings) != 0 {
							t.Errorf("%s: got %+v, %+v, %q", what, it, it.Error, tr.Warnings)
						}
						b.wantAt(what, test.to)
						if inTrash := len(b.trash("")); test.name == "delete" != (inTrash == 1) {
							t.Errorf("%s: %d in the trash", what, inTrash)
						}
						b.clean(t)
					})
				}
			}
		}
	}
}

// After three answers that say nothing, the item has failed. Its text has both places, and the trash
// keeps the thing in its list. Retry goes on where the last try has ended.
func TestNobodyKnows(t *testing.T) {
	t.Parallel()
	for _, test := range allMoves {
		for _, happened := range []bool{false, true} {
			what := fmt.Sprintf("%s, happened %v", test.name, happened)
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				test.prepare(b)
				prefix := "move"
				if happened {
					prefix = "after move"
				}
				b.files.errorsAt(prefix, errBadLuck, errBadLuck, errBadLuck)
				begin := time.Now()
				tr := b.finish(test.make(b).ID)
				it := one(t, b.items(tr.ID, wire.ItemFailed))
				if text := plainPath(it.Error.Message); it.Attempts != 3 || !strings.Contains(text, `"`+test.from+`"`) || !strings.Contains(text, `"`+test.to+`"`) || !strings.Contains(text, "bad luck") {
					t.Errorf("%s: after %v: %+v, %+v", what, time.Since(begin), it, it.Error)
				}
				if test.name == "delete" && (tr.InTrash != 1 || it.Trashed == nil || plainPath(it.Trashed.Path) != test.to || len(b.trash("")) != 1) {
					t.Errorf("%s: %+v is not in the list of the trash", what, it)
				}
				b.clean(t)
				b.crash()
				moves := b.files.count("move")
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				tr = b.finish(tr.ID)
				if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemDone || len(tr.Warnings) != 0 || b.files.count("move") != moves+1 {
					t.Errorf("%s: after Retry: %+v, %+v, %q", what, it, it.Error, tr.Warnings)
				}
				b.wantAt(what, test.to)
				if inTrash := len(b.trash("")); test.name == "delete" != (inTrash == 1) {
					t.Errorf("%s: %d in the trash", what, inTrash)
				}
				b.clean(t)
			})
		}
	}
}

// A server that moves a folder file by file has it at both places meanwhile. Nobody interferes then.
func TestMovedInPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("d/a", "content of a")
		b.files.servers[there].put("t/", "")
		b.files.errorsAt("move", ErrPartly, ErrPartly)
		tr := b.move(at(there, "t"), at(there, "d"))
		got := b.until(tr.ID, "waiting", func(t wire.Transfer) bool { return t.State == wire.TransferWaiting })
		if !strings.Contains(got.Reason.Message, "only a part") {
			t.Errorf("it waits for %+v", got.Reason)
		}
		b.finish(tr.ID)
		b.wantAt("afterwards", "t/d")

		b.files.errorsAt("move", ErrPartly, ErrPartly, ErrPartly)
		tr = b.finish(b.remove(at(there, "t/d")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); !strings.Contains(it.Error.Message, "only a part") || it.Trashed == nil {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		// The next try takes another place, because there can be something at this one.
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || tr.InTrash != 2 {
			t.Errorf("got %+v", tr)
		}
		b.wantAt("afterwards", "t/.filebridge-trash/op/d (2)")
	})
}

// The first call was lost before it reached the server, and somebody else has the new name. That looks
// like a move that is half done. If the user tries again, it is a new one.
func TestNameIsTakenWithoutAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("d/a", "content of a")
		b.files.servers[there].put("t/d/x", "of somebody else")
		b.files.servers[there].piecewise = true
		b.files.errorsAt("move", errBadLuck)
		tr := b.finish(b.move(at(there, "t"), at(there, "d")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); !strings.Contains(it.Error.Message, "both places") {
			t.Errorf("got %+v", it.Error)
		}
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 {
			t.Errorf("got %+v, %+v", tr, b.items(tr.ID, "")[0].Error)
		}
		b.wantAt("afterwards", "t/d (2)")
	})
}

// A link that leads nowhere in the trash is not shown there. It can still be put back.
func TestLinkThatNobodySeesInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		v.others["d/link"] = "link"
		v.relative = map[string]string{"d/link": "d"}
		tr := b.finish(b.remove(at(there, "d/link")).ID)
		if tr.Files.Done != 1 || len(tr.Warnings) != 0 {
			t.Errorf("with an answer: %+v", tr)
		}
		b.files.set(func() { v.relative = map[string]string{}; v.others["d/other"] = "link"; v.relative["d/other"] = "d" })
		b.files.errorsAt("after move", errBadLuck)
		tr = b.finish(b.remove(at(there, "d/other")).ID)
		if tr.Files.Done != 1 || len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], `"d/other" was moved to`) || tr.InTrash != 1 {
			t.Errorf("without an answer: %+v", tr)
		}
		b.clean(t)
	})
}

// The engine has given up, but the server is still at it. Nothing else happens with the thing before
// that has ended.
func TestLateRename(t *testing.T) {
	t.Parallel()
	for _, late := range []time.Duration{time.Second, time.Minute, time.Hour} {
		for _, cancel := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[there].put("d/a", "content of a")
				first := true
				b.files.late = func(Move) time.Duration {
					if first {
						first = false
						return late
					}
					return 0
				}
				tr := b.remove(at(there, "d"))
				time.Sleep(time.Millisecond)
				if cancel {
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
					got := b.get(tr.ID)
					if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "not known yet") {
						t.Errorf("the warnings are %q", got.Warnings)
					}
					_, err := b.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, "d"))})
					if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != tr.ID {
						t.Errorf("got %v", err)
					}
				}
				if late == time.Hour && !cancel {
					// The user sees why it takes so long, and nobody takes it for a failure.
					time.Sleep(late / 2)
					if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodeRemoteTimeout || got.Files.Failed != 0 {
						t.Errorf("while the server is at it: %+v, %+v", got, got.Reason)
					}
				}
				time.Sleep(late + 2*longestPause)
				b.wantAt(fmt.Sprintf("late %v, cancelled %v", late, cancel), ".filebridge-trash/op/d")
				got := b.get(tr.ID)
				if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemDone || got.InTrash != 1 || len(got.Warnings) != 0 {
					t.Errorf("late %v, cancelled %v: %+v, %+v", late, cancel, it, got)
				}
				b.clean(t)
			})
		}
	}
}

// What has begun is finished after a pause and a cancellation, unless it has certainly not happened.
func TestPauseAndCancelMoves(t *testing.T) {
	t.Parallel()
	for _, test := range allMoves {
		for _, prefix := range []string{"move", "after move"} {
			for _, act := range []string{"pause", "cancel", "remove", "remove and crash"} {
				what := fmt.Sprintf("%s, %s, %s", test.name, prefix, act)
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := test.prepare(b)
					b.files.errorsAt(prefix, errUnreachable)
					tr := test.make(b)
					time.Sleep(time.Second)
					b.files.set(func() { v.down = errUnreachable })
					var err error
					if act == "pause" {
						_, err = b.Pause(t.Context(), tr.ID)
					} else {
						_, err = b.Cancel(t.Context(), tr.ID)
					}
					if err != nil {
						t.Fatal(err)
					}
					if strings.HasPrefix(act, "remove") {
						if err := b.Remove(t.Context(), tr.ID); err != nil {
							t.Fatal(err)
						}
					}
					if strings.HasSuffix(act, "crash") {
						b.crash()
					}
					time.Sleep(time.Hour)
					b.files.set(func() { v.down = nil })
					time.Sleep(longestPause + time.Second)
					b.clean(t)
					want, state, done := test.from, wire.ItemCancelled, 0
					if prefix == "after move" {
						want, state, done = test.to, wire.ItemDone, 1
					} else if act == "pause" {
						state = wire.ItemQueued
					}
					b.wantAt(what, want)
					if test.name == "restore" {
						done = 1 - done
					} else if test.name != "delete" {
						done = 0
					}
					if inTrash := len(b.trash("")); inTrash != done {
						t.Errorf("%s: %d in the trash, want %d", what, inTrash, done)
					}
					if strings.HasPrefix(act, "remove") {
						return
					}
					if it := one(t, b.items(tr.ID, "")); it.State != state {
						t.Errorf("%s: got %+v, %+v", what, it, it.Error)
					}
					if act == "pause" {
						if _, err := b.Resume(t.Context(), tr.ID); err != nil {
							t.Fatal(err)
						}
						b.finish(tr.ID)
						b.wantAt(what+", then resumed", test.to)
					}
				})
			}
		}
	}
}

// A pause ends the questions before a move at once. A move that the server is just doing goes on.
func TestPauseDuringMoves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		var all []wire.Location
		for i := range 20 {
			v.put(fmt.Sprintf("d/%02d", i), "x")
			all = append(all, at(there, fmt.Sprintf("d/%02d", i)))
		}
		b.files.slowMoves()
		tr := b.remove(all...)
		time.Sleep(500 * time.Millisecond)
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if got := b.get(tr.ID); got.Files.Done != mostMoves || got.State != wire.TransferPaused {
			t.Errorf("after the pause: %+v", got)
		}
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if got := b.finish(tr.ID); got.Files.Done != 20 || got.InTrash != 20 {
			t.Errorf("got %+v", got)
		}
		for _, it := range b.items(tr.ID, "") {
			if it.Attempts != 0 {
				t.Errorf("the pause has cost an attempt: %+v", it)
			}
		}
	})
}

// While the answer is lost, somebody uses the old name again. That thing is left alone.
func TestOldNameIsUsedAgain(t *testing.T) {
	t.Parallel()
	for _, happened := range []bool{false, true} {
		for _, cancel := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("log", "the old one")
				prefix := "move"
				if happened {
					prefix = "after move"
				}
				b.files.errorsAt(prefix, errUnreachable)
				tr := b.remove(at(there, "log"))
				time.Sleep(time.Second)
				b.files.set(func() { v.files["log"] = &data{text: "a new one, which is longer", mtime: time.Now()} })
				if cancel {
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Hour)
				got, it := b.get(tr.ID), one(t, b.items(tr.ID, ""))
				want := map[string]string{"log": "a new one, which is longer", ".filebridge-trash/": ""}
				if happened {
					want[".filebridge-trash/op/"], want[".filebridge-trash/op/log"] = "", "the old one"
					if it.State != wire.ItemDone || got.InTrash != 1 {
						t.Errorf("cancelled %v: got %+v, %+v", cancel, it, it.Error)
					}
				} else if it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged || got.InTrash != 0 {
					t.Errorf("cancelled %v: got %+v, %+v", cancel, it, it.Error)
				}
				b.wantAll(there, want)
				b.clean(t)
			})
		}
	}
}

// A file that never gets an answer, while the server answers everything else, does not hold up the
// transfer for ever.
func TestMoveWithoutAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 5 {
			b.files.servers[there].put(fmt.Sprint(i), "x")
		}
		b.files.hook = func(ctx context.Context, call string) error {
			if call != "move c_1:3" {
				return nil
			}
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
			return errTimeout
		}
		var all []wire.Location
		for i := range 5 {
			all = append(all, at(there, fmt.Sprint(i)))
		}
		begin := time.Now()
		tr := b.finish(b.remove(all...).ID)
		if took := time.Since(begin); took > 10*time.Minute || tr.Files != (wire.FileCounts{Total: 5, Done: 4, Failed: 1}) {
			t.Errorf("after %v: %+v", took, tr.Files)
		}
	})
}

// The folder in the trash goes away while things are deleted. It is made again.
func TestTrashThatIsTakenAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		var all []wire.Location
		for i := range 30 {
			v.put(fmt.Sprintf("d/%02d", i), "x")
			all = append(all, at(there, fmt.Sprintf("d/%02d", i)))
		}
		b.files.slowMoves()
		tr := b.remove(all...)
		time.Sleep(1500 * time.Millisecond)
		b.files.set(func() {
			for path := range v.folders {
				if isInTrash(path) {
					delete(v.folders, path)
				}
			}
		})
		if tr = b.finish(tr.ID); tr.Files.Done != 30 {
			t.Errorf("got %+v", tr)
		}
	})
}

// The database cannot be written at some moment. The next one finds everything as it is.
func TestMoveWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"items", "uploads", "trash"} {
		for _, change := range []string{"UPDATE", "INSERT", "DELETE"} {
			for _, test := range allMoves {
				what := fmt.Sprintf("%s of %s, %s", change, table, test.name)
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					test.prepare(b)
					write := func(statement string) {
						if err := b.db.Write(t.Context(), func(tx *sql.Tx) error { return exec(tx, sqlf(statement)) }); err != nil {
							t.Fatal(err)
						}
					}
					b.files.set(func() {
						b.files.hook = func(context.Context, string) error { time.Sleep(time.Second); return nil }
					})
					tr := test.make(b)
					write("CREATE TRIGGER full BEFORE " + change + " ON " + table + " BEGIN SELECT raise(ABORT, 'the disk is full'); END")
					time.Sleep(time.Minute)
					isNeeded := b.get(tr.ID).State != wire.TransferFinished
					write("DROP TRIGGER full")
					if used := change == "INSERT" && table == "uploads"; used && !isNeeded {
						t.Errorf("%s: it was done without the database", what)
					}
					if tr = b.finish(tr.ID); tr.Files.Done != 1 {
						t.Errorf("%s: got %+v", what, tr)
					}
					b.wantAt(what, test.to)
					b.clean(t)
				})
			}
		}
	}
}

// The name is taken, and before the queue has found another one, the user cancels.
func TestCancelWhenTheNameIsTaken(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("a", "1")
			v.put("t/a", "2")
			b.files.before("list", func() error {
				if cancel {
					return b.toTheOnly(b.Cancel)
				}
				return b.toTheOnly(b.Pause)
			})
			id := b.move(at(there, "t"), at(there, "a")).ID
			time.Sleep(time.Minute)
			b.wantAll(there, map[string]string{"a": "1", "t/": "", "t/a": "2"})
			if it := one(t, b.items(id, "")); it.State != wire.ItemCancelled && it.State != wire.ItemQueued || it.Attempts != 0 {
				t.Errorf("got %+v, %+v", it, it.Error)
			}
			b.clean(t)
		})
	}
}

// The transfer is no longer in the list, and somebody has used the old name again. The time of the thing
// tells which is which.
func TestRemovedWithoutAnAnswer(t *testing.T) {
	for _, happened := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.stamps, v.piecewise = map[string]time.Time{}, true
			v.put("d/a", "content of a")
			prefix, want := "move", 0
			if happened {
				prefix, want = "after move", 1
			}
			b.files.errorsAt(prefix, errUnreachable)
			tr := b.remove(at(there, "d"))
			time.Sleep(time.Second)
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if err := b.Remove(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			b.files.set(func() { v.put("d/new", "a new one") })
			time.Sleep(time.Hour)
			if got := b.trash(""); len(got) != want {
				t.Errorf("happened %v: in the trash %+v", happened, got)
			}
			b.clean(t)
		})
	}
}

// toTheOnly pauses or cancels the only transfer. A step of it can do that, and it has no other way to
// know the id: the test itself knows it only later.
func (b *bench) toTheOnly(do func(ctx context.Context, id string) (wire.Transfer, error)) error {
	all, err := b.List(b.t.Context())
	if err == nil {
		_, err = do(b.t.Context(), all[0].ID)
	}
	return err
}

// The folder that was made in the trash does not stay if nothing gets there.
func TestNoEmptyFolderInTheTrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "a")
		b.files.before("after trash", func() error { return b.toTheOnly(b.Cancel) })
		b.remove(at(there, "d/a"))
		time.Sleep(time.Minute)
		b.wantAll(there, map[string]string{"d/": "", "d/a": "a", "d/.filebridge-trash/": ""})
	})
}

func TestErrorsOfMove(t *testing.T) {
	inner := wire.Errorf(wire.CodeInUse, "somebody has it open")
	if err := error(&Refused{Err: inner}); wire.CodeOf(err) != wire.CodeInUse || !errors.Is(err, inner) || err.Error() != inner.Error() {
		t.Errorf("got %v", err)
	}
}
