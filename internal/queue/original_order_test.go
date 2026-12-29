package queue

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A move to another connection takes its sources away from the beginning, like a delete, and is a copy for its target.
// It does not matter which one was first, or whether that is paused.
func TestMoveAwayInTheWay(t *testing.T) {
	t.Parallel()
	take := func(paths ...string) waitingFor { return asking(fmt.Sprintf("take %q", paths), newTake(paths...)) }
	inTarget := func(operation wire.Operation, path string) waitingFor {
		return asking(fmt.Sprint(operation, " in the target ", path), wire.NewTransfer{Operation: operation, Sources: wire.Sources(at(other, path))})
	}
	erase := func(path string) waitingFor {
		return waitingFor{"erase what was at " + path, func(b *bench) (wire.Transfer, error) {
			return b.EraseTrash(b.t.Context(), wire.EraseTrash{IDs: []string{b.entry(path).ID}})
		}}
	}
	restore := waitingFor{"restore d/old", func(b *bench) (wire.Transfer, error) {
		return b.RestoreTrash(b.t.Context(), []string{b.entry("d/old").ID})
	}}
	for _, test := range []struct {
		one, other waitingFor
		refused    bool
	}{
		{take("d"), newDelete("d"), true},
		{take("d"), newDelete("d/x"), true},
		{take("d/x"), newDelete("d"), true},
		{take("d/x"), newDelete("d/y"), false},
		{take("d"), newMove("t", "", "d"), true},
		{take("d"), newMove("d", "", "e"), true},
		{take("d/x"), newMove("", "old", "d/.filebridge-trash"), true},
		{take("d"), newMove("t", "", "e"), false},
		{take("d"), take("d"), true},
		{take("d"), take("d/x"), true},
		{take("d"), take("e"), false},
		{take("d"), newCopy(at(there, "d"), at(here, "")), true},
		{take("d"), newCopy(at(there, "d/x"), at(here, "")), true},
		{take("d"), newCopy(at(there, "e"), at(here, "")), false},
		{take("d"), newCopy(at(here, "x"), at(there, "d")), true},
		{take("d"), newCopy(at(here, "x"), at(other, "in")), false},
		{take("d"), newCopy(at(other, "in/y"), at(here, "")), false},
		{take("d"), inTarget(wire.OperationDelete, "in"), true},
		{take("d"), inTarget(wire.OperationDelete, "in/d"), true},
		{take("d"), inTarget(wire.OperationDelete, "in/y"), false},
		{take("d"), restore, true},
		{take("d"), erase("d/old"), true},
		{take("e"), erase("d/old"), false},
	} {
		for _, reverse := range []bool{false, true} {
			one, second := test.one, test.other
			if reverse {
				one, second = second, one
			}
			for _, pause := range []bool{false, true} {
				synctest.Test(t, func(t *testing.T) {
					b, v, _ := newBetween(t)
					v.put("d/old", "old")
					b.finish(b.remove(at(there, "d/old")).ID)
					b.files.set(func() {
						for _, v := range b.files.servers {
							v.down = errUnreachable
						}
					})
					first, err := one.make(b)
					if err != nil {
						t.Fatal(err)
					}
					if pause {
						if _, err := b.Pause(t.Context(), first.ID); err != nil {
							t.Fatal(err)
						}
					}
					what := fmt.Sprintf("%s, then %s, paused %v", one.name, second.name, pause)
					_, err = second.make(b)
					if !test.refused {
						if err != nil {
							t.Errorf("%s: %v", what, err)
						}
						return
					}
					if err == nil {
						t.Fatalf("%s: nobody has refused that", what)
					}
					if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != first.ID {
						t.Errorf("%s: got %v, %+v", what, err, e.Details)
					}
					if _, err := b.Cancel(t.Context(), first.ID); err != nil {
						t.Fatal(err)
					}
					if _, err := second.make(b); err != nil {
						t.Errorf("%s, after a cancellation: %v", what, err)
					}
				})
			}
		}
	}
}

// What was copied still counts, because its original waits, and what was refused does not count any more. Nobody puts an
// original back before the transfer has ended.
func TestMoveAwayInTheWayWhileItWorks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("y", "y")
		v.put("refused/a", "a")
		v.others["refused/l"] = "link"
		b.files.before("upload c_2:in/x", func() error { time.Sleep(time.Hour); return nil })
		tr := b.take("refused", "y", "docs", "x")
		b.until(tr.ID, "copying", func(tr wire.Transfer) bool { return tr.Files.Done == 4 })
		for _, path := range []string{"y", "docs", "docs/a"} {
			if _, err := newDelete(path).make(b); err == nil {
				t.Errorf("%s: nobody has refused that", path)
			}
		}
		if got := b.finish(b.create("", at(here, ""), at(there, "refused")).ID); got.Files.Done != 1 {
			t.Errorf("got %+v", got)
		}
		b.files.set(func() { b.files.hook = nil })
		b.files.before("move c_1:x", func() error { time.Sleep(time.Hour); return nil })
		b.until(tr.ID, "nearly done", func(tr wire.Transfer) bool { return tr.InTrash == 2 })
		_, err := b.Restore(t.Context(), tr.ID)
		wantCode(t, err, wire.CodeInUse)
		b.finish(tr.ID)
		b.finish(b.putBack(tr.ID).ID)
		b.clean(t)
	})
}

// Only an original has failed, and all files are copied. Another transfer takes the same thing, so the first one cannot be
// tried again before that has ended.
func TestRetryOfAnOriginalInTheWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.files.failing("move c_1:docs", 3, &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")})
		tr := b.finish(b.take("docs", "x").ID)
		wantOriginals(t, "first", tr, 2, 1, 1)
		wantReason(t, "first", b.failedOriginal(tr.ID), wire.CodeInUse, "somebody has it open")
		// The other one has gone, so it is in nobody's way.
		b.files.servers[there].put("x", "a new one")
		b.files.before("move c_1:", func() error { time.Sleep(time.Hour); return nil })
		second := b.take("x")
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Errorf("only x is in use: %v", err)
		}
		if _, err := newDelete("docs").make(b); err == nil {
			t.Error("docs is just being taken away")
		}
		b.finish(tr.ID)
		b.finish(second.ID)
		b.clean(t)
	})
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.files.failing("move c_1:docs", 3, &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")})
		tr := b.finish(b.take("docs").ID)
		b.files.before("move c_1:", func() error { time.Sleep(time.Hour); return nil })
		second := b.take("docs")
		_, err := b.Retry(t.Context(), tr.ID)
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != second.ID {
			t.Errorf("got %v", err)
		}
		b.finish(second.ID)
		wantOriginals(t, "refused", b.get(tr.ID), 1, 0, 1)
	})
}

// Ten large folders are looked at for a long time. They hold up neither a move at another server nor the small original
// of a second transfer, and a transfer looks at no more than four at one time.
func TestLargeOriginalsHoldNobodyUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.files.servers[here].put("a", "a")
		b.files.servers[here].put("t/", "")
		var many []string
		for i := range 10 {
			v.put(fmt.Sprintf("large%d/a", i), "a")
			many = append(many, fmt.Sprintf("large%d", i))
		}
		looking, most := 0, 0
		isCopied := false
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				b.files.mu.Lock()
				if strings.HasPrefix(call, "look c_1:large") {
					isCopied = true
				}
				isLook := isCopied && strings.HasPrefix(call, "list c_1:large")
				if isLook {
					looking++
					most = max(most, looking)
				}
				b.files.mu.Unlock()
				if !isLook {
					return nil
				}
				time.Sleep(9 * time.Second) // each of them is a sign of life
				b.files.set(func() { looking-- })
				return nil
			}
		})
		large := b.take(many...)
		b.until(large.ID, "looking", func(wire.Transfer) bool { return b.files.is(func() bool { return looking == workers }) })
		begin := time.Now()
		b.finish(b.move(at(here, "t"), at(here, "a")).ID)
		b.finish(b.take("x").ID)
		if took := time.Since(begin); took > 5*time.Second {
			t.Errorf("the others have waited for %v", took)
		}
		tr := b.finish(large.ID)
		wantOriginals(t, "large", tr, 10, 10, 0)
		if !b.files.is(func() bool { return most == workers }) {
			t.Errorf("not %d were looked at together", workers)
		}
		b.clean(t)
	})
}

// After a crash, the renames whose end is not known are looked at again before others begin. Otherwise they would wait until
// nothing else is left to do.
func TestOpenOriginalsGoFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		var many []string
		for i := range 40 {
			v.put(fmt.Sprintf("large%02d/a", i), "a")
			many = append(many, fmt.Sprintf("large%02d", i))
		}
		slowly := func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "look c_1:large") {
				time.Sleep(5 * time.Second)
			}
			return nil
		}
		b.files.set(func() { b.files.hook = slowly })
		b.files.before("move c_1:large", func() error { time.Sleep(time.Minute); return nil }) // the engine ends before the server has done it
		tr := b.take(many...)
		b.until(tr.ID, "open", func(wire.Transfer) bool {
			return b.count("SELECT count(*) FROM uploads WHERE step = 'trash'") == workers
		})
		b.files.set(func() { b.files.hook = slowly })
		b.crash()
		b.until(tr.ID, "going on", func(tr wire.Transfer) bool { return tr.Originals.Done >= 3*workers })
		if n := b.count("SELECT count(*) FROM uploads WHERE step = 'trash' AND id IN (SELECT id FROM trash WHERE n <= ?)", workers); n != 0 {
			t.Errorf("%d of the first ones are still open", n)
		}
		wantOriginals(t, "in the end", b.finish(tr.ID), 40, 40, 0)
		b.clean(t)
	})
}

// Somebody tries an original again just when the transfer is about to end. Then it must not end.
func TestRetryWhileTheTransferEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.files.failing("move c_1:docs", 3, &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")})
		tr := b.finish(b.take("docs").ID)
		wantOriginals(t, "first", tr, 1, 0, 1)
		b.mu.Lock() // the scheduler has decided that nothing is left to do
		b.exec("UPDATE items SET state = 'waits' WHERE place = -1")
		b.exec("UPDATE transfers SET state = 'active', finished_at = NULL")
		var ending transfer
		err := b.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
			ending, err = transferByNumber(tx, 1)
			return err
		})
		b.Service.finish(&run{}, ending)
		if n := b.count("SELECT count(*) FROM transfers WHERE state = 'active'"); err != nil || n != 1 { // before the scheduler can go on
			t.Errorf("it has ended, %v", err)
		}
		b.mu.Unlock()
		b.nudge()
		wantOriginals(t, "again", b.finish(tr.ID), 1, 1, 0)
		b.clean(t)
	})
}

// Somebody tries a failed file again while the other originals are looked at. They wait for it, and then everything goes.
func TestRetryInTheSecondHalf(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		for i := range 10 {
			v.put(fmt.Sprintf("file%d", i), "text")
		}
		b.files.failing("upload c_2:in/docs/sub/b", 3, wire.Errorf(wire.CodeRemoteDenied, "no"))
		b.files.before("look c_1:file", func() error { time.Sleep(time.Minute); return nil })
		b.files.before("upload c_2:in/docs", func() error { time.Sleep(time.Second); return nil })
		b.files.before("move c_1:", func() error {
			if b.count("SELECT count(*) FROM items WHERE place >= 0 AND state IN ('scan', 'make', 'queued', 'copying', 'committing')") > 0 && b.count("SELECT count(*) FROM items WHERE place = -1 AND state = 'copying'") > workers {
				t.Error("originals go although something is left to copy")
			}
			return nil
		})
		tr := b.take("docs", "file0", "file1", "file2", "file3", "file4", "file5", "file6", "file7", "file8", "file9")
		b.until(tr.ID, "looking", func(tr wire.Transfer) bool { return tr.Files.Failed == 1 && b.files.count("look c_1:file") >= workers })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if n := b.count("SELECT count(*) FROM items WHERE place = -1 AND state = 'queued'"); n != 0 {
			t.Errorf("%d originals do not wait", n)
		}
		tr = b.finish(tr.ID)
		wantOriginals(t, "in the end", tr, 11, 11, 0)
		if tr.Files != (wire.FileCounts{Total: 13, Done: 13}) {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}
