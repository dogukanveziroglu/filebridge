package queue

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A password can have become wrong while the engine was off, and some servers lock an account
// after a few wrong ones.
func TestWrongPasswordAfterRestart(t *testing.T) {
	for _, side := range []string{"c_1", "c_2"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, "c_1", "c_2")
			for i := range 20 {
				b.files.servers["c_1"].put(fmt.Sprintf("d/%02d", i), "content")
			}
			b.files.slowly()
			tr := b.create("", at("c_2", ""), at("c_1", "d"))
			b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
			b.crash()
			tries := 0
			b.close()
			b.files.set(func() {
				b.files.servers[side].down = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
				b.files.hook = func(_ context.Context, call string) error {
					time.Sleep(100 * time.Millisecond)
					// The name of an upload is that of its target, but it needs both.
					if strings.Contains(call, " "+side) || strings.HasPrefix(call, "upload") {
						b.files.set(func() { tries++ })
					}
					return nil
				}
			})
			b.open()
			time.Sleep(24 * time.Hour)
			if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteAuthFailed {
				t.Errorf("%s: got %+v, %+v", side, tr, tr.Reason)
			}
			if tries > 3 {
				t.Errorf("%s: the password was sent %d times: %v", side, tries, b.files.calls[len(b.files.calls)-20:])
			}
			b.files.set(func() { b.files.servers[side].down, b.files.hook = nil, nil })
			if _, err := b.Resume(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if tr = b.finish(tr.ID); tr.Files.Done != 20 || b.files.temporary() != nil {
				t.Errorf("%s: got %+v", side, tr.Files)
			}
		})
	}
}

// Several files are under way when the password becomes wrong. Each of them needs the server once
// more, for its final name, and together they must not send the password that often.
func TestWrongPasswordIsSentOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 12 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "text")
		}
		uploads, tries := 0, 0
		b.files.hook = func(_ context.Context, call string) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			if strings.HasPrefix(call, "upload") {
				uploads++
				pause := time.Duration(uploads) * time.Second
				b.files.mu.Unlock()
				time.Sleep(pause)
				b.files.mu.Lock()
			} else if strings.HasPrefix(call, "commit") {
				tries++
				return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
			}
			return nil
		}
		tr := b.create("", at(there, ""), at(here, "d"))
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteAuthFailed {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		b.files.set(func() {
			if uploads < 2 || tries != 1 {
				t.Errorf("%d files were under way, and the password was sent %d times", uploads, tries)
			}
			b.files.hook = nil
		})
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 12 || b.files.temporary() != nil {
			t.Errorf("got %+v", tr.Files)
		}
		for _, it := range b.items(tr.ID, "") {
			if it.Attempts > 0 {
				t.Errorf("it cost %s an attempt", it.Target)
			}
		}
	})
}

// If the error of an upload says which connection it is about, nobody has to ask them both.
func TestErrorNamesItsConnection(t *testing.T) {
	for _, side := range []string{"c_1", "c_2"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, "c_1", "c_2")
			b.files.servers["c_1"].put("a", "a")
			b.files.failing("upload", 1, &ConnectionError{side, wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")})
			tr := b.create("", at("c_2", ""), at("c_1", "a"))
			time.Sleep(time.Hour)
			if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteAuthFailed || tr.Reason.Message != "wrong password" {
				t.Errorf("%s: got %+v, %+v", side, tr, tr.Reason)
			}
			calls := b.files.calls
			last := slices.IndexFunc(calls, func(call string) bool { return strings.HasPrefix(call, "upload") })
			if last < 0 || slices.ContainsFunc(calls[last:], func(call string) bool { return strings.HasPrefix(call, "list") }) {
				t.Errorf("%s: a connection was asked once more: %q", side, calls)
			}
			b.mu.Lock()
			closed := slices.Collect(maps.Keys(b.gates))
			b.mu.Unlock()
			if !slices.Equal(closed, []string{side}) {
				t.Errorf("%s: closed for %q", side, closed)
			}
			if _, err := b.Resume(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			b.finish(tr.ID)
		})
	}
}

// After a restart one step goes first at each connection. If it hangs at its target, the
// others that read from the same source do not have to wait for it.
func TestFrozenServerAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, there, "c_2")
		for i := range 10 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "text")
		}
		b.files.slowly()
		frozen, healthy := b.create("", at(there, ""), at(here, "d")), b.create("", at("c_2", ""), at(here, "d"))
		for _, tr := range []wire.Transfer{frozen, healthy} {
			b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		}
		b.crash()
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				switch {
				case strings.HasPrefix(call, "upload c_1"):
					<-ctx.Done()
				case strings.HasPrefix(call, "folder c_2"):
					time.Sleep(time.Second) // so that the other one goes first
				}
				return nil
			}
		})
		begin := time.Now()
		b.finish(healthy.ID)
		if took := time.Since(begin); took > 3*quietLimit {
			t.Errorf("the healthy transfer took %v", took)
		}
	})
}

// If the clock was ahead when a pause began, the pause must not last until then.
func TestClockThatIsSetBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		b.files.failing("upload", 1, wire.Errorf(wire.CodeRemoteError, "bad luck"))
		tr := b.create("", at(there, ""), at(here, "a"))
		time.Sleep(time.Second)
		// All that the queue keeps of the time is not_before.
		later := func(d time.Duration) {
			t.Helper()
			err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
				return expectOne(tx.Exec("UPDATE items SET not_before = not_before + ? WHERE not_before > 0", d.Milliseconds()))
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		later(3 * time.Hour)
		begin := time.Now()
		b.finish(tr.ID)
		if took := time.Since(begin); took > longestPause {
			t.Errorf("it took %v", took)
		}
	})
}

// Whoever asks for a transfer to go on does not want to wait for the end of a pause.
func TestResumeEndsPauses(t *testing.T) {
	for name, act := range map[string]func(*bench, string){
		"Resume": func(b *bench, id string) { b.Resume(b.t.Context(), id) },
		"Retry":  func(b *bench, id string) { b.Retry(b.t.Context(), id) },
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[here].put("a", "a")
			b.files.failing("upload", 2, wire.Errorf(wire.CodeRemoteError, "bad luck"))
			tr := b.create("", at(there, ""), at(here, "a"))
			time.Sleep(6 * time.Second) // after the second try, there is a pause of 30 seconds
			begin := time.Now()
			act(b, tr.ID)
			b.finish(tr.ID)
			if took := time.Since(begin); took > time.Second {
				t.Errorf("%s: it took %v", name, took)
			}
		})
	}
}

// The natural way after a wrong password: pause, repair the server, go on. The queue has no
// memory of a paused transfer, and still has to try its connections again.
func TestResumeOpensGates(t *testing.T) {
	for _, reason := range []error{wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"), errUnreachable} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[here].put("a", "a")
			b.files.servers[there].down = reason
			tr := b.create("", at(there, ""), at(here, "a"))
			time.Sleep(time.Hour)
			if _, err := b.Pause(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			b.files.set(func() { b.files.servers[there].down = nil })
			begin := time.Now()
			if _, err := b.Resume(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if b.finish(tr.ID); time.Since(begin) > time.Second {
				t.Errorf("%v: it took %v", reason, time.Since(begin))
			}
		})
	}
}

// Every question for the store can be a window that asks the user for the password of the vault.
// So nobody asks again after the first answer, and what needs no connection goes on.
func TestLockedStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2", "c_3")
		for name := range b.files.servers {
			for i := range 20 {
				b.files.servers[name].put(fmt.Sprintf("d/%02d", i), "content")
			}
		}
		b.files.slowly()
		var ids []string
		for _, way := range [][2]string{{"c_1", "c_2"}, {"c_3", here}, {here, "c_1"}, {"c_2", "c_3"}} {
			ids = append(ids, b.create("", at(way[1], ""), at(way[0], "d")).ID)
		}
		for _, id := range ids {
			b.until(id, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		}
		b.close()

		questions, answered := 0, false
		lock := func(err error) {
			b.files.set(func() {
				questions, answered = 0, false
				for _, name := range []string{"c_1", "c_2", "c_3"} {
					b.files.servers[name].down = err
				}
			})
		}
		lock(wire.Errorf(wire.CodeStoreLocked, "locked"))
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if !strings.Contains(call, " c_") {
					return nil
				}
				late := false
				b.files.set(func() { late = answered })
				time.Sleep(time.Second) // questions that come together share one answer
				b.files.set(func() {
					if answered = true; late {
						questions++
					}
				})
				return nil
			}
		})
		b.open()
		local := b.create("", at(here, "e"), at(here, "d"))
		b.files.set(func() { b.files.servers[here].put("e/", "") })
		wantWaiting := func(when string, most int) {
			t.Helper()
			time.Sleep(24 * time.Hour)
			for _, id := range ids {
				if tr := b.get(id); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeStoreLocked {
					t.Errorf("%s: got %+v, %+v", when, tr, tr.Reason)
				}
			}
			if questions > most {
				t.Errorf("%s: asked %d more times", when, questions)
			}
		}
		wantWaiting("after the start", 0)
		if tr := b.get(local.ID); tr.State != wire.TransferFinished {
			t.Errorf("a copy on this computer: %+v", tr)
		}
		// The user tries it again, and is asked once more.
		b.files.set(func() { questions = 0 })
		if _, err := b.Resume(t.Context(), ids[0]); err != nil {
			t.Fatal(err)
		}
		wantWaiting("after resume", 1)

		lock(nil)
		b.StoreOpened()
		for _, id := range ids {
			if tr := b.finish(id); tr.Files != (wire.FileCounts{Total: 20, Done: 20}) {
				t.Errorf("after the store was opened: %+v", tr)
			}
		}
	})
}

// The store opens in the moment in which a step learns that it is locked.
func TestStoreOpensAtTheLastMoment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		asked := false
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if asked || !strings.Contains(call, " "+there) {
					return nil
				}
				asked = true
				b.StoreOpened()
				return wire.Errorf(wire.CodeStoreLocked, "locked")
			}
		})
		begin := time.Now()
		b.finish(b.create("", at(there, ""), at(here, "a")).ID)
		if took := time.Since(begin); took > 2*firstPause {
			t.Errorf("it took %v", took)
		}
	})
}

// The same at the question how a server keeps what is deleted, which comes before every move and deletion.
func TestStoreOpensBeforeAnOldAnswer(t *testing.T) {
	for _, code := range []wire.Code{wire.CodeStoreLocked, wire.CodeRemoteAuthFailed} {
		t.Run(string(code), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				album(b.bucketed(wire.WayCopy))
				asked := false
				b.files.before("store ", func() error {
					if asked {
						return nil
					}
					asked = true
					if code == wire.CodeStoreLocked {
						b.StoreOpened()
					} else {
						b.Changed(there)
					}
					return wire.Errorf(code, "the old answer")
				})
				begin := time.Now()
				b.finish(b.remove(at(there, "b/one.txt")).ID)
				if took := time.Since(begin); took > 2*firstPause {
					t.Errorf("it took %v", took)
				}
			})
		})
	}
}

// There is no room for the content of a large folder, but for small changes there still is.
func TestNoRoomForLargeFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 300 {
			b.files.servers[here].put(fmt.Sprintf("d/%s%04d", strings.Repeat("n", 50), i), "x")
		}
		limit := func(more int) {
			t.Helper()
			err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
				var pages int
				if err := tx.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
					return err
				}
				return tx.QueryRow(fmt.Sprintf("PRAGMA max_page_count = %d", pages+more)).Scan(&pages)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		limit(4)
		tr := b.create("", at(there, ""), at(here, "d"))
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || !strings.Contains(tr.Reason.Message, "disk is full") || tr.Files.Failed != 0 {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		limit(10000)
		if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 300, Done: 300}) {
			t.Errorf("got %+v", tr.Files)
		}
	})
}

// If an index does not fit its table, the scheduler finds a step that cannot begin. That must
// neither go on at full speed nor look like progress. Here a trigger plays the damaged index.
func TestStepThatCannotBegin(t *testing.T) {
	// Not with synctest: its time would stand still while the scheduler runs in circles.
	b := newBench(t)
	b.files.servers[here].put("a", "a")
	b.files.servers[here].put("b", "b")
	err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
		return exec(tx, sqlf("CREATE TRIGGER wrong BEFORE UPDATE OF starts ON items WHEN old.state = 'queued' BEGIN SELECT raise(IGNORE); END"))
	})
	if err != nil {
		t.Fatal(err)
	}
	tr := b.create("", at(there, ""), at(here, "a"), at(here, "b"))
	for begin := time.Now(); tr.State != wire.TransferWaiting; time.Sleep(5 * time.Millisecond) {
		if tr = b.get(tr.ID); time.Since(begin) > firstPause {
			t.Fatalf("it never waits: %+v", tr)
		}
	}
	if !strings.Contains(tr.Reason.Message, "damaged") {
		t.Errorf("got %+v", tr.Reason)
	}
}

// Something in the list that the queue cannot have written. No start would ever get past it.
func TestDamagedList(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{
		"UPDATE items SET mtime = '1x 0' WHERE kind = 'file'",
		"UPDATE items SET source_connection = 'lxcal' WHERE kind = 'file'",
		"UPDATE transfers SET connections = replace(connections, 'local', 'lxcal')",
		"UPDATE transfers SET warnings = '[x'",
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.slowly()
			for i := range 20 {
				b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "content")
			}
			tr := b.create("", at(there, ""), at(here, "d"))
			b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
			if err := b.db.Write(t.Context(), func(tx *sql.Tx) error { return exec(tx, sqlf(damage)) }); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			tr, err := b.Get(t.Context(), tr.ID)
			if err == nil && (tr.State != wire.TransferWaiting || !strings.Contains(tr.Reason.Message, "damaged")) {
				t.Errorf("%s: got %+v, %+v", damage, tr, tr.Reason)
			}
			b.close()
			b.open()
			if all, err := b.List(t.Context()); err != nil || len(all) != 0 || len(b.db.Warnings()) != 1 {
				t.Errorf("%s: after a restart: %+v, %v, the warnings are %q", damage, all, err, b.db.Warnings())
			}
		})
	}
}

// Several connections lead through one server, and transfers with all of them wait for it. One step is enough to find out what
// has become of that server: more of them would each send a wrong password, or wait for minutes although it is back.
//
// The server can have transfers of its own. Its own errors do not name it, as in internal/rcl, but the transfers behind it have to
// say which server they wait for, whoever has found that out.
func TestSameServerOnTheWay(t *testing.T) {
	behind := []string{"c_1", "c_2", "c_3"}
	for itself := range len(behind) + 1 { // which one of them is the server on the way, or none
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, here, "c_1", "c_2", "c_3", "c_gate", "c_other")
			b.files.servers[here].put("a", "a")
			targets := slices.Clone(behind)
			if itself < len(targets) {
				targets[itself] = "c_gate"
			}
			works := func() {
				b.files.set(func() {
					for _, target := range targets {
						b.files.servers[target].down = nil
					}
				})
			}
			become := func(code wire.Code, text string) {
				b.files.set(func() {
					for _, target := range targets {
						down := &wire.Error{Code: code, Message: text}
						if target != "c_gate" {
							down.Details = &wire.Details{Connection: "c_gate"}
						}
						b.files.servers[target].down = down
					}
				})
			}
			tries := func() (n int) {
				for _, target := range targets {
					n += b.files.count("names " + target)
				}
				return n
			}
			become(wire.CodeRemoteUnreachable, "the server on the way is off")
			b.files.servers["c_other"].down = errUnreachable
			other := b.create("", at("c_other", ""), at(here, "a"))
			var ids []string
			for _, target := range targets {
				ids = append(ids, b.create("", at(target, ""), at(here, "a")).ID)
				time.Sleep(time.Minute) // so that they do not try at the same time
			}
			all := func(what string, state wire.TransferState, code wire.Code) {
				t.Helper()
				for i, id := range ids {
					got := b.get(id)
					if got.State != state || code != "" && got.Reason.Code != code {
						t.Errorf("%s, %s: got %+v, %+v", what, targets[i], got, got.Reason)
					} else if code != "" && targets[i] != "c_gate" && (got.Reason.Details == nil || got.Reason.Details.Connection != "c_gate") {
						t.Errorf("%s, %s: the reason does not name the server on the way: %+v", what, targets[i], got.Reason)
					} else if wasItself := what == "with a wrong password" && itself == 0; wasItself && targets[i] != "c_gate" && got.Reason.Message != "a server on the way there says: wrong password" {
						t.Errorf("%s, %s: the reason does not say whose words it has: %q", what, targets[i], got.Reason.Message)
					}
				}
			}
			time.Sleep(20 * time.Minute)
			all("off", wire.TransferWaiting, wire.CodeRemoteUnreachable)

			before := tries()
			become(wire.CodeRemoteAuthFailed, "wrong password")
			time.Sleep(20 * time.Minute)
			all("with a wrong password", wire.TransferWaiting, wire.CodeRemoteAuthFailed)
			if n := tries() - before; n != 1 {
				t.Errorf("the wrong password was sent %d times", n)
			}
			if got := b.get(other.ID); got.Reason.Code != wire.CodeRemoteUnreachable {
				t.Errorf("another server: %+v", got.Reason)
			}

			// Somebody has repaired it at the server, and says so for one of them.
			works()
			time.Sleep(20 * time.Minute)
			all("before anybody says so", wire.TransferWaiting, wire.CodeRemoteAuthFailed)
			if _, err := b.Resume(t.Context(), ids[1]); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			all("repaired", wire.TransferFinished, "")

			become(wire.CodeRemoteUnreachable, "the server on the way is off again")
			for i, target := range targets {
				ids[i] = b.create("", at(target, "again"), at(here, "a")).ID
				time.Sleep(time.Minute)
			}
			time.Sleep(20 * time.Minute)
			works()
			finished := func(id string) bool { return b.get(id).State == wire.TransferFinished }
			for !slices.ContainsFunc(ids, finished) {
				time.Sleep(time.Second)
			}
			time.Sleep(time.Second)
			all("back", wire.TransferFinished, "")
			if got := b.get(other.ID); got.State != wire.TransferWaiting {
				t.Errorf("another server: %+v", got)
			}

			// A new password for the server on the way counts for all of them.
			become(wire.CodeRemoteAuthFailed, "wrong password again")
			for i, target := range targets {
				ids[i] = b.create("", at(target, "with a new password"), at(here, "a")).ID
				time.Sleep(time.Minute)
			}
			all("with a wrong password again", wire.TransferWaiting, wire.CodeRemoteAuthFailed)
			works()
			for _, target := range targets {
				b.Changed(target)
			}
			time.Sleep(time.Second)
			all("with a new password", wire.TransferFinished, "")
		})
	}
}

// A step was still waiting for an answer when the user gave another connection through the same server a new sign-in. What it hears
// then is older than that, and must not close the other one again: nobody would open it any more.
func TestLateRefusalOnTheWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2", "c_from")
		b.files.servers[here].put("a", "a")
		b.files.servers["c_from"].put("b", "b")
		refused := &wire.Error{Code: wire.CodeRemoteAuthFailed, Message: "wrong password", Details: &wire.Details{Connection: "c_gate"}}
		answer := make(chan struct{})
		b.files.set(func() {
			b.files.servers["c_2"].down = refused
			b.files.servers["c_from"].down = errUnreachable
			b.files.hook = func(ctx context.Context, call string) error {
				if strings.Contains(call, " c_1:") {
					select {
					case <-answer:
					case <-ctx.Done():
					}
					return refused
				}
				return nil
			}
		})
		late := b.create("", at("c_1", ""), at(here, "a"))
		time.Sleep(quietLimit) // the first step with a connection goes alone, but not for longer
		first := b.create("", at("c_2", ""), at(here, "a"))
		time.Sleep(time.Second)
		if got := b.get(first.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodeRemoteAuthFailed {
			t.Fatalf("got %+v, %+v", got, got.Reason)
		}
		if _, err := b.Cancel(t.Context(), first.ID); err != nil {
			t.Fatal(err)
		}
		b.create("", at(here, ""), at("c_from", "b")) // finds out that c_from is off, so that the next one cannot begin
		time.Sleep(time.Second)
		second := b.create("", at("c_2", ""), at("c_from", "b"))
		time.Sleep(time.Second)

		b.files.set(func() { b.files.servers["c_2"].down = nil })
		b.Changed("c_2")
		synctest.Wait()
		close(answer)
		synctest.Wait()
		if got := b.get(late.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodeRemoteAuthFailed {
			t.Errorf("got %+v, %+v", got, got.Reason)
		}
		b.files.set(func() { b.files.servers["c_from"].down = nil })
		time.Sleep(20 * time.Minute)
		if got := b.get(second.ID); got.State != wire.TransferFinished {
			t.Errorf("got %+v, %+v", got, got.Reason)
		}
	})
}

// Whoever approves the key of one server has not changed the password at another one.
func TestApprovedKeySendsNoPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2", "c_3")
		b.files.servers[here].put("a", "a")
		b.files.servers["c_1"].down = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
		b.files.servers["c_2"].down = wire.Errorf(wire.CodeTrustRequired, "new key")
		var ids []string
		for _, target := range []string{"c_1", "c_2"} {
			ids = append(ids, b.create("", at(target, ""), at(here, "a")).ID)
		}
		time.Sleep(time.Hour)
		tries := func(connection string) int { return b.files.count("names " + connection) }
		if tries("c_1") != 1 || tries("c_2") != 1 {
			t.Fatalf("%d and %d tries", tries("c_1"), tries("c_2"))
		}
		for range 5 {
			b.Recheck()
			time.Sleep(time.Hour)
		}
		if tries("c_1") != 1 || tries("c_2") != 6 {
			t.Errorf("after 5 answers: %d and %d tries, want 1 and 6", tries("c_1"), tries("c_2"))
		}
		// Also if a try is on its way when the user answers.
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if strings.HasPrefix(call, "names c_1") {
					time.Sleep(time.Minute)
				}
				return nil
			}
		})
		b.Changed("c_1")
		time.Sleep(time.Second)
		b.Recheck()
		time.Sleep(time.Hour)
		if tries("c_1") != 2 {
			t.Errorf("after a new password: %d tries, want 2", tries("c_1"))
		}
		b.files.set(func() { b.files.servers["c_1"].down, b.files.servers["c_2"].down = nil, nil })
		b.Changed("c_1")
		b.Recheck()
		for _, id := range ids {
			b.finish(id)
		}
	})
}

// After a cut it can take rclone a minute to give every call up. The first one that says so is enough.
func TestLostConnectionIsShownSoon(t *testing.T) {
	t.Parallel()
	for name, connections := range map[string][2]string{"from here": {here, "c_1"}, "to here": {"c_1", here}, "between servers": {"c_2", "c_1"}} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, here, "c_1", "c_2")
			from, to := connections[0], connections[1]
			for i := range 40 {
				b.files.servers[from].put(fmt.Sprintf("d/%02d", i), "content")
			}
			b.files.slowly()
			tr := b.create("", at(to, ""), at(from, "d"))
			b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done >= 8 })
			lost := 0
			slow := b.files.hook
			b.files.set(func() {
				b.files.hook = func(ctx context.Context, call string) error {
					if !strings.HasPrefix(call, "upload") {
						if strings.Contains(call, " c_1:") {
							select {
							case <-time.After(24 * time.Second):
							case <-ctx.Done():
							}
							return errUnreachable
						}
						return slow(ctx, call)
					}
					b.files.mu.Lock()
					lost++
					wait := time.Duration(7+20*lost) * time.Second
					b.files.mu.Unlock()
					select {
					case <-time.After(wait):
					case <-ctx.Done():
					}
					return errUnreachable
				}
			})
			time.Sleep(quietLimit + 20*time.Second)
			if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodeRemoteUnreachable {
				t.Errorf("%s: got %+v, %+v", name, got, got.Reason)
			}
			b.files.set(func() { b.files.hook = nil })
			for _, it := range b.items(b.finish(tr.ID).ID, "") {
				if it.State != wire.ItemDone || it.Attempts != 0 {
					t.Errorf("%s: got %+v, %+v", name, it, it.Error)
				}
			}
		})
	}
}

// A large file is read back for minutes without a sign of life. A server that this file does not need
// says nothing about it.
func TestOtherServerIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2")
		b.files.servers["c_1"].put("large", "large")
		b.files.servers["c_2"].put("small", "small")
		b.files.hook = func(_ context.Context, call string) error {
			switch call {
			case "upload local:large":
				time.Sleep(time.Minute)
			case "upload local:small":
				return errUnreachable
			}
			return nil
		}
		tr := b.create("", at(here, ""), at("c_1", "large"), at("c_2", "small"))
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Total == 2 })
		b.files.set(func() { b.files.servers["c_2"].down = errUnreachable })
		time.Sleep(30 * time.Second)
		if got := b.get(tr.ID); got.State != wire.TransferActive {
			t.Errorf("got %+v, %+v", got, got.Reason)
		}
		time.Sleep(time.Hour)
		if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Files.Done != 1 {
			t.Errorf("when the large one is done: %+v, %+v", got, got.Reason)
		}
	})
}

// The user types a new password while calls with the old one are on their way, and the server lets the new one in. It refuses the old one only
// afterwards. That is no news about the new one, so nobody has to wait, and the user is not asked for a password once more. But if the
// server refuses a call from after the change, that counts, and nobody sends the same password again.
func TestLateRefusalOfTheOldPassword(t *testing.T) {
	wrong := wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
	for _, test := range []struct{ isStep, isKept, isTrying bool }{
		{false, false, false}, {false, true, false}, {false, true, true},
		{true, false, false}, {true, true, false}, {true, true, true}, // the last one also refuses while the volume tries the new password
	} {
		t.Run(fmt.Sprintf("%+v", test), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newVisits(t)
				b.files.servers["c_1"].put("old/a", "text")
				b.files.servers["c_1"].put("new/a", "text")
				if err := b.ls("new"); err != nil {
					t.Fatal(err)
				}
				if test.isKept {
					defer b.Keep(at("c_1", ""))()
					if err := b.ls("new"); err != nil {
						t.Fatal(err)
					}
				}
				answer, isOld := make(chan struct{}), atomic.Bool{}
				isOld.Store(true)
				b.files.set(func() {
					b.files.hook = func(_ context.Context, call string) error {
						if call == "list c_1:old" && isOld.CompareAndSwap(true, false) {
							<-answer
							return wrong
						}
						if strings.Contains(call, " c_1:") {
							time.Sleep(3 * time.Second)
						}
						return nil
					}
				})
				var tr wire.Transfer
				if test.isStep {
					tr = b.create("", at("c_2", ""), at("c_1", "old"))
				} else {
					go func() { _ = b.ls("old") }()
				}
				for isOld.Load() {
					time.Sleep(time.Second)
				}
				b.Changed("c_1")
				b.common.Forget("c_1")
				if !test.isTrying {
					if err := b.ls("new"); err != nil {
						t.Fatal(err)
					}
				}
				close(answer)
				time.Sleep(100 * time.Millisecond)
				if reason := b.Shut(at("c_1", "")); reason != nil {
					t.Errorf("the gate says %+v", reason)
				}
				b.common.Forget("c_1")
				if err := b.ls("new"); err != nil {
					t.Errorf("a program gets %v", err)
				}
				if test.isStep {
					if tr = b.finish(tr.ID); tr.Files.Done != 1 {
						t.Errorf("got %+v", tr.Files)
					}
				}

				b.down(wrong)
				b.common.Forget("c_1")
				if err := b.ls("new"); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
					t.Errorf("a program gets %v", err)
				}
				before := b.count("")
				time.Sleep(time.Hour)
				if reason := b.Shut(at("c_1", "")); reason == nil || reason.Code != wire.CodeRemoteAuthFailed || b.count("") != before {
					t.Errorf("after a refusal, the gate says %+v, and the server was asked %d times more", reason, b.count("")-before)
				}
			})
		})
	}
}

// A copy from a server that was away tries its gate. Before its first bytes have come, the user types a new password or mounts something.
// What the copy hears from then on is about the time before that, so somebody else has to try, and nobody waits until the copy is done.
func TestNewSignInBesideALongCopy(t *testing.T) {
	for _, change := range []string{"a new password", "a new password, with a volume", "a mount"} {
		for _, isSilent := range []bool{false, true} { // the copy: its first bytes come only after everything else
			if isSilent && change == "a mount" {
				continue // which is no reason to send the same password beside that of the copy
			}
			t.Run(fmt.Sprintf("%s, silent %v", change, isSilent), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					b.files.servers[there].put("film", strings.Repeat("text", 1000))
					b.files.servers[there].put("a", "text")
					isDown, isBack, isTrying, goesOn := atomic.Bool{}, atomic.Bool{}, atomic.Bool{}, make(chan struct{})
					goOn := sync.OnceFunc(func() { close(goesOn) })
					defer goOn()
					b.files.set(func() {
						b.files.hook = func(ctx context.Context, call string) error {
							if strings.HasPrefix(call, "upload "+here+":film") {
								if isTrying.Store(isBack.Load()); isBack.Load() && isSilent {
									<-goesOn
								}
								select {
								case <-ctx.Done():
								case <-time.After(time.Second):
								}
							}
							if isDown.Load() && (strings.HasPrefix(call, "upload ") || strings.Contains(call, there)) {
								return errUnreachable
							}
							return nil
						}
					})
					root := at(there, "")
					if strings.HasSuffix(change, "volume") {
						defer b.Keep(root)()
					}
					film := b.create("", at(here, ""), at(there, "film"))
					time.Sleep(10 * time.Second)
					isDown.Store(true)
					time.Sleep(10 * time.Second)
					if b.Shut(root) == nil {
						t.Fatal("the gate is open")
					}
					isBack.Store(true)
					isDown.Store(false)
					for !isTrying.Load() {
						time.Sleep(100 * time.Millisecond)
					}
					b.mu.Lock()
					if g := b.gates[there]; g == nil || g.prober == nil || g.prober.kind != uploading {
						t.Errorf("the copy does not try the gate: %+v", g)
					}
					b.mu.Unlock()
					if change == "a mount" {
						defer b.Keep(root)()
					} else {
						b.Changed(there)
					}
					began := time.Now()
					small := b.create("", at(here, ""), at(there, "a"))
					time.Sleep(5 * time.Second)
					list := func(ctx context.Context) error { _, err := b.files.List(ctx, root); return err }
					if err := b.Ask(t.Context(), root, list); err != nil || time.Since(began) > 6*time.Second {
						t.Errorf("a program gets %v after %v", err, time.Since(began))
					}
					if small = b.finish(small.ID); small.Files.Done != 1 || time.Since(began) > 10*time.Second {
						t.Errorf("another file: %+v after %v", small.Files, time.Since(began))
					}
					if film = b.get(film.ID); film.State == wire.TransferFinished {
						t.Error("the copy is over, so this says nothing")
					}
					goOn()
					if film = b.finish(film.ID); film.Files.Done != 1 {
						t.Errorf("the copy: %+v", film.Files)
					}
				})
			})
		}
	}
}

// Some uploads are at work when the user types a new password, and it is wrong. All of them need the server once more at the same moment, for
// the final name or because the server is gone, and another file waits. The first one of them all sends the new password, and nobody else. If
// it hears nothing, one of the others tries it next, and not all of them at once.
func TestNewPasswordWhileFilesAreOnTheirWay(t *testing.T) {
	for _, test := range []struct {
		ends, first string // how the uploads end, and what comes of the first try
		sent        int
	}{
		{"with their last bytes", "a refusal", 1},
		{"without an answer", "a refusal", 1},
		{"with their last bytes", "no connection", 1}, // so this one has sent nothing
		{"with their last bytes", "a late refusal", 2},
	} {
		for _, isKept := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, %s, with a volume %v", test.ends, test.first, isKept), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					for i := range 6 { // more than can be on their way at a time
						b.files.servers[here].put(fmt.Sprintf("d/%d", i), "text")
					}
					goesOn, isNew, isFirst, sent := make(chan struct{}), atomic.Bool{}, true, []string{}
					signedIn := map[string]bool{} // the files that go over a connection from before
					b.files.set(func() {
						b.files.hook = func(_ context.Context, call string) error {
							name, path, _ := strings.Cut(call, " ")
							if !strings.HasPrefix(path, there) {
								return nil
							}
							if name == "upload" && !isNew.Load() {
								<-goesOn
								if test.ends == "without an answer" {
									return errUnreachable
								}
								b.files.set(func() { signedIn[path] = true })
								return nil
							}
							b.files.mu.Lock()
							isOld := !isNew.Load() || signedIn[path] && (name == "upload" || name == "put")
							isLost, takes := false, 3*time.Second
							if !isOld {
								if isLost = isFirst && test.first == "no connection"; !isLost {
									sent = append(sent, call)
								}
								if isFirst && test.first == "a late refusal" {
									takes = quietLimit + 5*time.Second
								}
								isFirst = false
							}
							b.files.mu.Unlock()
							if isOld {
								return nil
							}
							time.Sleep(takes)
							if isLost {
								return errUnreachable
							}
							return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
						}
					})
					if isKept {
						defer b.Keep(at(there, ""))()
					}
					tr := b.create("", at(there, ""), at(here, "d"))
					time.Sleep(time.Minute)
					isNew.Store(true)
					b.Changed(there)
					close(goesOn)
					time.Sleep(time.Hour)
					if len(sent) != test.sent {
						t.Errorf("the new password was sent with %q", sent)
					}
					if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeRemoteAuthFailed {
						t.Errorf("got %+v, %+v", tr, tr.Reason)
					}
					b.files.set(func() { b.files.hook = nil })
					b.Changed(there)
					if tr = b.finish(tr.ID); tr.Files.Done != 6 || b.files.temporary() != nil {
						t.Errorf("with the right one: %+v", tr.Files)
					}
				})
			})
		}
	}
}

// A step has just heard a question about a server key, and has not ended yet when the user answers it.
func TestAnswerBeforeTheStepHasEnded(t *testing.T) {
	b := newBench(t)
	b.mu.Lock()
	r := &run{kind: uploading, transfer: 1, connections: []string{there}, servers: []string{there}, stopped: &gate{reason: &wire.ErrorPayload{Code: wire.CodeTrustRequired}}}
	b.gates[there], b.runs[r] = r.stopped, true
	b.mu.Unlock()
	b.Recheck()
	b.mu.Lock()
	defer b.mu.Unlock()
	p := pass{Service: b.Service, now: time.Now(), held: map[int64]*gate{}}
	if p.explain(nil); p.held[1] != nil {
		t.Errorf("the transfer waits for %+v", p.held[1])
	}
	delete(b.runs, r)
}

// The search for the connection that is out of order is over, and so is its step, when one of its questions gets its turn. It must not become
// the one that tries the gate, because nobody would take it away again.
func TestStepThatIsOverTriesNothing(t *testing.T) {
	b := newBench(t)
	b.Changed(there)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := &run{connections: []string{there}, servers: []string{there}}
	if b.Service.refused(ctx, r, at(there, "")) != errInterrupted || b.tries(r, there) {
		t.Error("the step tries the connection")
	}
	if err := b.ask(ctx, r, func() error {
		t.Error("a cancelled step called the server")
		return nil
	}, at(there, "")); err != errInterrupted {
		t.Errorf("got %v, want interrupted", err)
	}
}

// The previous connection can still transfer bytes while the new one is silent.
func TestOldProgressDoesNotHideTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		old := &run{kind: uploading, connections: []string{there}, servers: []string{there}}
		b.Changed(there)
		v := &visit{run: &run{kind: visiting, connections: []string{there}, servers: []string{there}}, isTry: true, since: time.Now(), rechecks: b.Renewed(at(there, ""))}
		time.Sleep(time.Second)
		b.mu.Lock()
		b.gates[there] = &gate{prober: v.run, tried: v.since, next: v.since}
		b.showsLife(old, there)
		b.mu.Unlock()
		b.learn(v, errNoAnswer)
		if reason := b.Shut(at(there, "")); reason == nil || reason.Code != wire.CodeRemoteTimeout {
			t.Errorf("the old transfer hid the timeout of the new connection: %+v", reason)
		}
	})
}

// The name was taken, so a step copies a folder within an object store for the second time. If the user has changed the connection in between,
// this call tries it, and nobody waits until the folder is done.
func TestNewSignInBetweenTwoRelocations(t *testing.T) {
	b := newBench(t)
	b.Changed(there)
	r := &run{kind: moving, connections: []string{there}, servers: []string{there}, objects: &wire.ObjectProgress{Done: 5}}
	if err := b.Service.refused(t.Context(), r, at(there, "")); err != nil || !b.tries(r, there) {
		t.Fatalf("the step does not try the connection: %v", err)
	}
	r.began = b.rechecks
	(&relocating{Service: b.Service, r: r, u: &upload{Upload: Upload{Source: at(there, "a")}}}).moved(wire.ObjectProgress{Phase: wire.ObjectsCopying, Done: 1})
	if g := b.gates[there]; g != nil {
		t.Errorf("the gate is still there: %+v", g)
	}
}
