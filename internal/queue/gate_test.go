package queue

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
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
