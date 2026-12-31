package volume

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// unsentTest has the real tables with what programs have written, a spool in memory and a queue that only does what a test says.
type unsentTest struct {
	*testing.T
	*Unsent
	db    *state.DB
	spool *testspool.Spool
	gates *serviceGates
	queue *unsentQueue
	core  []int64 // the changes of which the core was told
}

// unsentQueue sends nothing by itself.
type unsentQueue struct {
	Steps // a call that no test expects hits the nil interface
	db    *state.DB

	mu             sync.Mutex
	woken, stopped int
	refuses        error // why it cannot stop
	ignoresCase    func(path string) (bool, error)
}

func (q *unsentQueue) IgnoresCase(_ context.Context, at wire.Location) (bool, error) {
	if q.ignoresCase == nil {
		return false, nil
	}
	return q.ignoresCase(at.Path)
}

func (q *unsentQueue) Tell(func(changes.News)) {}

func (q *unsentQueue) Wake() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.woken++
}

func (q *unsentQueue) Hold(int64) (free func()) { return func() {} }

func (q *unsentQueue) Stop(_ context.Context, change int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.refuses != nil {
		return q.refuses
	}
	q.stopped++
	return q.db.WriteTogether(func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM items WHERE change = ?", change)
		return errors.Join(err, changes.Stopped(tx, change, time.Now()))
	})
}

func newUnsentTest(t *testing.T) *unsentTest {
	t.Helper()
	db, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &unsentTest{T: t, db: db, spool: testspool.New(), gates: &serviceGates{shut: map[string]*wire.ErrorPayload{}, kept: map[string]int{}}, queue: &unsentQueue{db: db}}
	s := &Service{cfg: Config{DB: db, Gates: c.gates, Logger: slog.New(slog.DiscardHandler), Writing: &Writing{Spool: c.spool, Steps: c.queue}}}
	var stop context.CancelFunc
	s.running, stop = context.WithCancel(context.Background())
	c.Unsent = &Unsent{service: s, fills: make(chan struct{}, 1)}
	c.told = func(news changes.News) {
		c.core = append(c.core, news.Changes...)
		for _, n := range news.Files {
			_ = c.spool.Delete(n)
		}
		c.Heard(news.Changes...)
	}
	t.Cleanup(func() {
		stop()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	c.do(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO transfers (n, id, connections, target_connection, target_path, on_conflict, state, created_at, operation, volume)
			VALUES (1, 't_1', '[]', '', '', '', 'active', 0, 'volume', 'v_1')`)
		return err
	})
	return c
}

func (c *unsentTest) do(f func(tx *sql.Tx) error) {
	c.Helper()
	if err := c.db.Write(context.Background(), f); err != nil {
		c.Fatal(err)
	}
}

// opens is a program that begins a new version at a place, and writes this much of it.
func (c *unsentTest) opens(path, text string) (change changes.Change) {
	c.Helper()
	at := wire.Location{Connection: "c_1", Path: path}
	isKept := strings.Contains(path, ".~lock") || strings.Contains(path, "._") || path == ".DS_Store"
	c.do(func(tx *sql.Tx) (err error) {
		var ok bool
		if change, ok, err = changes.At(tx, at); err == nil && !ok {
			change, err = changes.Begin(tx, changes.New{Volume: "v_1", At: at, File: path, IsKept: isKept})
		}
		if err == nil {
			_, err = changes.Next(tx, change.N, changes.Beginning{Empty: true}, time.Now())
		}
		if err == nil {
			change, err = changes.Get(tx, change.N)
		}
		return err
	})
	f, err := c.spool.Make(change.Next)
	if err != nil {
		c.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte(text), 0); err != nil {
		c.Fatal(err)
	}
	return change
}

// closes says that the program is done with it.
func (c *unsentTest) closes(change changes.Change) changes.Change {
	c.Helper()
	c.do(func(tx *sql.Tx) (err error) {
		if change, err = changes.Get(tx, change.N); err != nil {
			return err
		}
		v := changes.Version{N: change.Next, Size: int64(len(c.spool.Files()[change.Next])), MTime: time.Now(), ClosedAt: new(time.Now())}
		if _, err = changes.Whole(tx, change.N, v, time.Now()); err == nil {
			change, err = changes.Get(tx, change.N)
		}
		return err
	})
	return change
}

func (c *unsentTest) saves(path, text string) changes.Change { return c.closes(c.opens(path, text)) }

// fails is a server that refuses the version of a change.
func (c *unsentTest) fails(change changes.Change) {
	c.do(func(tx *sql.Tx) error {
		_, err := changes.Failed(tx, change.N, change.Whole, &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "no"})
		return err
	})
}

// sending is the queue that has begun with a change.
func (c *unsentTest) sending(change changes.Change) {
	c.do(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (transfer, kind, source_connection, source_path, target_path, state, size, change)
			VALUES (1, 'file', 'spool', ?, ?, 'copying', 1, ?)`, fmt.Sprint(change.Whole), change.At.Path, change.N)
		if err == nil {
			_, err = tx.Exec("UPDATE changes SET state = 'queued' WHERE n = ?", change.N)
		}
		return err
	})
}

// isSent is the queue that has sent it.
func (c *unsentTest) isSent(change changes.Change) {
	c.do(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM items WHERE change = ?", change.N); err != nil {
			return err
		}
		if _, err := changes.Sent(tx, change.N, change.Whole, changes.Base{Size: 1}, time.Now()); err != nil {
			return err
		}
		_, err := changes.Left(tx, change.N)
		return err
	})
}

func (c *unsentTest) row(change changes.Change) (now changes.Change) {
	c.Helper()
	c.do(func(tx *sql.Tx) (err error) {
		now, err = changes.Get(tx, change.N)
		return err
	})
	return now
}

func (c *unsentTest) get(change changes.Change) wire.Change {
	c.Helper()
	one, err := c.Get(c.Context(), change.ID)
	if err != nil {
		c.Fatal(err)
	}
	return one
}

func (c *unsentTest) want(err error, code wire.Code, text string) {
	c.Helper()
	if wire.CodeOf(err) != code || !strings.Contains(fmt.Sprint(err), text) {
		c.Errorf("got %v, want %s with %q", err, code, text)
	}
}

// People see everything that was not sent, with its size and its last close, and nothing of a file that is only open.
func TestUnsentList(t *testing.T) {
	c := newUnsentTest(t)
	if all, err := c.List(t.Context()); err != nil || len(all) != 0 || all == nil {
		t.Errorf("at first: %v, %v", all, err)
	}
	c.do(func(tx *sql.Tx) error { // a program that has a file open, and has written nothing
		_, err := changes.Begin(tx, changes.New{Volume: "v_1", At: wire.Location{Connection: "c_1", Path: "open.txt"}, Fetch: true, Base: &changes.Base{}})
		return err
	})
	written := c.opens("log", "half")
	saved := c.saves("docs/a.txt", "whole")
	failed := c.saves("b", "")
	c.fails(failed)
	again := c.opens("docs/a.txt", "whole, and more")
	c.sending(saved)

	all, err := c.List(t.Context())
	if err != nil || len(all) != 3 {
		t.Fatalf("the list has %+v, %v", all, err)
	}
	if one := all[0]; one.ID != written.ID || one.State != wire.ChangeOpen || one.Version != 0 || one.Size != 4 || !one.IsWritten || one.ClosedAt != nil || !one.IsNew || one.Since.IsZero() {
		t.Errorf("a file that is being written is %+v", one)
	}
	if one := all[1]; one.State != wire.ChangeSending || one.Version != saved.Whole || one.Size != 5 || !one.IsWritten || one.ClosedAt == nil || one.Transfer != "t_1" || one.Path != "docs/a.txt" || one.Connection != "c_1" || one.Volume != "v_1" {
		t.Errorf("a file that is being sent and written again is %+v, and the row %+v", one, again)
	}
	if one := all[2]; one.State != wire.ChangeFailed || one.Reason == nil || one.Reason.Code != wire.CodeRemoteDenied || one.Size != 0 {
		t.Errorf("a file that the server has refused is %+v", one)
	}
	_, err = c.Get(t.Context(), "w_unknown")
	c.want(err, wire.CodeNotFound, "")

	// What waits says that the server is away, and what has failed still says why.
	c.gates.set("c_1", &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable})
	if one := c.get(saved); one.Reason == nil || one.Reason.Code != wire.CodeRemoteUnreachable {
		t.Errorf("while the server is away: %+v", one)
	}
	if one := c.get(failed); one.Reason.Code != wire.CodeRemoteDenied {
		t.Errorf("while the server is away, the failed one: %+v", one)
	}
	c.service.cfg.Locked = func() error { return wire.Errorf(wire.CodeStoreLocked, "locked") }
	if one := c.get(saved); one.Reason.Code != wire.CodeStoreLocked {
		t.Errorf("while the store is locked: %+v", one)
	}
}

func TestUnsentRetry(t *testing.T) {
	c := newUnsentTest(t)
	retry := func(change changes.Change, how wire.RetryChange) (wire.Change, error) {
		return c.Retry(t.Context(), change.ID, how)
	}
	failed := c.saves("docs/a.txt", "a")
	c.fails(failed)
	one, err := retry(failed, wire.RetryChange{Force: true})
	if row := c.row(failed); err != nil || one.State != wire.ChangeSettling || one.Reason != nil || !row.IsForced || row.Due.After(time.Now()) || c.queue.woken != 1 {
		t.Errorf("after the retry: %+v, %+v, %v; the queue was woken %d times", one, row, err, c.queue.woken)
	}
	if !slices.Equal(c.core, []int64{failed.N}) {
		t.Errorf("the core has heard of %v", c.core)
	}

	// While it is being sent, nothing is to be done, unless it shall go to another place.
	c.sending(failed)
	if one, err = retry(failed, wire.RetryChange{Path: "docs/a.txt"}); err != nil || one.State != wire.ChangeSending || c.queue.stopped != 0 {
		t.Errorf("while it is sent: %+v, %v", one, err)
	}
	// This step has perhaps begun without knowing that the folder is the right one. The next one knows it.
	c.do(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE changes SET forced = 0 WHERE n = ?", failed.N)
		return err
	})
	if one, err = retry(failed, wire.RetryChange{Force: true}); err != nil || one.State != wire.ChangeSettling || !c.row(failed).IsForced || c.queue.stopped != 1 {
		t.Errorf("the folder is the right one while it is sent: %+v, %v", one, err)
	}
	c.sending(failed)
	if one, err = retry(failed, wire.RetryChange{Force: true}); err != nil || one.State != wire.ChangeSending || c.queue.stopped != 1 {
		t.Errorf("the same once more: %+v, %v", one, err)
	}
	c.queue.stopped = 0
	// A copy that is complete at the server only waits for its name, and to stop it can take as long as its folder is away.
	c.do(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE changes SET forced = 0 WHERE n = ?", failed.N)
		if err == nil {
			_, err = tx.Exec(`INSERT INTO uploads (id, transfer, item, source_connection, source_path, target_connection, target_path, target_key, receipt)
				SELECT 'u_1', transfer, n, source_connection, source_path, 'c_1', target_path, target_path, '{}' FROM items WHERE change = ?`, failed.N)
		}
		return err
	})
	c.queue.refuses = wire.Errorf(wire.CodeInUse, "it gets its name as soon as its folder is there")
	if one, err = retry(failed, wire.RetryChange{Force: true}); err != nil || one.State != wire.ChangeSending {
		t.Errorf("a complete copy: %+v, %v", one, err)
	}
	_, err = retry(failed, wire.RetryChange{Path: "b.txt"})
	c.want(err, wire.CodeInUse, "its folder")
	c.queue.refuses = nil
	c.do(func(tx *sql.Tx) error { _, err := tx.Exec("DELETE FROM uploads"); return err })
	if one, err = retry(failed, wire.RetryChange{Path: "b.txt"}); err != nil || one.Path != "b.txt" || one.State != wire.ChangeSettling || c.queue.stopped != 1 {
		t.Errorf("to another place: %+v, %v", one, err)
	}
	c.sending(failed)
	// The try that is on its way does not know that the folder is the right one, and would only wait for it again.
	if one, err = retry(failed, wire.RetryChange{Force: true}); err != nil || one.State != wire.ChangeSettling || !c.row(failed).IsForced || c.queue.stopped != 2 {
		t.Errorf("all the same: %+v, %v", one, err)
	}
	c.sending(failed)
	if one, err = retry(failed, wire.RetryChange{Force: true}); err != nil || one.State != wire.ChangeSending || c.queue.stopped != 2 {
		t.Errorf("all the same, for the second time: %+v, %v", one, err)
	}
	c.queue.refuses = wire.Errorf(wire.CodeInUse, "it gets its name right now")
	_, err = retry(failed, wire.RetryChange{Path: "c.txt"})
	c.want(err, wire.CodeInUse, "right now")

	// Two files at one place are none.
	deleted := c.saves("d", "d")
	c.do(func(tx *sql.Tx) error {
		_, _, err := changes.Remove(tx, deleted.N, 0, time.Now().Add(time.Minute))
		return err
	})
	if one := c.get(deleted); one.State != wire.ChangeDeleted {
		t.Fatalf("the deleted one is %+v", one)
	}
	other := c.saves("d", "another")
	_, err = retry(deleted, wire.RetryChange{})
	c.want(err, wire.CodeExists, "")
	if one, err := retry(deleted, wire.RetryChange{Path: "e"}); err != nil || one.State != wire.ChangeSettling || one.Path != "e" {
		t.Errorf("put back at another place: %+v, %v", one, err)
	}
	c.isSent(other)

	written, kept := c.opens("log", "half"), c.saves(".~lock.a#", "me")
	_, err = retry(written, wire.RetryChange{})
	c.want(err, wire.CodeBadRequest, "still writing")
	_, err = retry(kept, wire.RetryChange{})
	c.want(err, wire.CodeBadRequest, "stays on this computer")
	_, err = retry(other, wire.RetryChange{})
	c.want(err, wire.CodeNotFound, "")
}

// Finder of macOS writes into each folder how it shows that. Nobody can do anything with it, so the list does not have it. What stays here with a file of the
// user, such as its tags, is in the list, and goes only with the volume. If such a file waits for a server all the same, it is one like any other.
func TestUnsentNamesNoViewsOfFolders(t *testing.T) {
	c := newUnsentTest(t)
	hidden := []changes.Change{c.saves(".DS_Store", "how it looks"), c.saves("docs/._.DS_Store", "a tag of that")}
	c.saves("docs/._letter", "a tag")
	c.saves("sent/.DS_Store", "of another Mac")
	list, err := c.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, one := range list {
		all = append(all, one.Path+" "+string(one.State))
	}
	if want := []string{"docs/._letter kept", "sent/.DS_Store settling"}; !slices.Equal(all, want) {
		t.Errorf("the list has %q, want %q", all, want)
	}
	for _, change := range hidden {
		_, err := c.Get(t.Context(), change.ID)
		c.want(err, wire.CodeNotFound, "")
	}
}

// A connection can show folders of several servers side by side. If somebody gives a file another place there, the rules for names are those of that
// place: at one server, two names that differ only in case are one, and in an encrypted folder they are two.
func TestUnsentRetryInAnotherPart(t *testing.T) {
	c := newUnsentTest(t)
	c.queue.ignoresCase = func(path string) (bool, error) {
		if strings.HasPrefix(path, "away/") {
			return true, wire.Errorf(wire.CodeRemoteUnreachable, "no connection")
		}
		return strings.HasPrefix(path, "share/"), nil
	}
	saves := func(path string, ignoresCase bool) changes.Change {
		change := c.saves("new", path)
		at := wire.Location{Connection: "c_1", Path: path}
		c.do(func(tx *sql.Tx) error { return changes.Retry(tx, change.N, &at, ignoresCase, false, time.Now()) })
		return c.row(change)
	}
	saves("share/a", true)
	saves("vault/b", false)
	sealed, shared := saves("vault/x", false), saves("share/x", true)
	_, err := c.Retry(t.Context(), sealed.ID, wire.RetryChange{Path: "share/A"})
	c.want(err, wire.CodeExists, "")
	for _, path := range []string{"away/x", "vault/B"} {
		if one, err := c.Retry(t.Context(), shared.ID, wire.RetryChange{Path: path}); err != nil || one.Path != path || c.row(shared).IgnoreCase != (path == "away/x") {
			t.Errorf("%s: %+v, %v", path, one, err)
		}
	}
}

// A copy of what is being written is sent, and the program goes on.
func TestUnsentSend(t *testing.T) {
	c := newUnsentTest(t)
	send := func(change changes.Change) (wire.Change, error) { return c.Send(t.Context(), change.ID) }
	log := c.opens("log", "one")
	one, err := send(log)
	row := c.row(log)
	if err != nil || one.State != wire.ChangeSettling || !one.IsWritten || one.Size != 3 || row.Next != log.Next || row.Whole == log.Next || c.spool.Files()[row.Whole] != "one" || c.queue.woken == 0 {
		t.Errorf("sent now: %+v, %+v, %v", one, row, err)
	}
	c.do(func(tx *sql.Tx) error {
		if due, _, err := changes.Due(tx, time.Now()); err != nil || len(due) != 1 {
			t.Errorf("the queue finds %v, %v", due, err)
		}
		return nil
	})
	if _, err := send(log); err != nil || len(c.spool.Files()) != 2 {
		t.Errorf("sent now, twice: %v with %v", err, c.spool.Files())
	}

	// One that waits for a moment waits no more.
	saved := c.saves("a", "a")
	if one, err := send(saved); err != nil || one.State != wire.ChangeSettling || c.row(saved).Due.After(time.Now()) {
		t.Errorf("without the moment: %+v, %v", one, err)
	}

	c.fails(saved)
	_, err = send(saved)
	c.want(err, wire.CodeBadRequest, "try it again")
	_, err = send(c.saves(".~lock.a#", ""))
	c.want(err, wire.CodeBadRequest, "stays on this computer")
	if c.spool.Opened() != 0 {
		t.Errorf("%d files of the spool stay open", c.spool.Opened())
	}
}

// More room does not bring back what the disk has lost of a file, also if it was full then. For a new copy, more room is what helps.
func TestUnsentSendWithoutAPart(t *testing.T) {
	c := newUnsentTest(t)
	log := c.opens("log", "half")
	for _, test := range []struct {
		err  error
		code wire.Code
		text string
	}{
		{fmt.Errorf("%w: %w", spool.ErrMissing, &spool.FullError{Missing: 1}), wire.CodeBadRequest, "save it once more in the program"},
		{&spool.FullError{Missing: 1}, wire.CodeInternal, "Make room on that disk"},
	} {
		c.spool.Set(func(s *testspool.Spool) { s.Fail = func(string, int64) error { return test.err } })
		_, err := c.Send(t.Context(), log.ID)
		c.want(err, test.code, test.text)
		if strings.Contains(fmt.Sprint(err), "Make room") != (test.code == wire.CodeInternal) {
			t.Errorf("%v: got %v", test.err, err)
		}
	}
}

// The copy of a large file takes long, and nobody has to wait for it who has given up.
func TestUnsentSendOfALargeFile(t *testing.T) {
	c := newUnsentTest(t)
	log := c.opens("large.db", "half")
	isThere := make(chan struct{})
	c.spool.Set(func(s *testspool.Spool) { s.Slow = func(int64) { <-isThere } })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := c.Send(ctx, log.ID)
		ended <- err
	}()
	select {
	case err := <-ended:
		if !errors.Is(err, context.DeadlineExceeded) || len(c.spool.Files()) != 1 || c.spool.Opened() != 0 || c.row(log).Whole != 0 {
			t.Errorf("got %v, and the spool has %v, %d of them open", err, c.spool.Files(), c.spool.Opened())
		}
		close(isThere)
	case <-time.After(20 * time.Second):
		t.Error("it waits for all of the copy")
		close(isThere)
		<-ended
	}
	if one, err := c.Send(t.Context(), log.ID); err != nil || one.State != wire.ChangeSettling {
		t.Errorf("once more: %+v, %v", one, err)
	}
}

// busySpool does something in the middle of a copy.
type busySpool struct {
	spool.Spool
	during func()
}

func (s busySpool) Copy(ctx context.Context, n, from int64) (spool.File, error) {
	f, err := s.Spool.Copy(ctx, n, from)
	if s.during != nil {
		s.during()
	}
	return f, err
}

// If the program closes the file while it is copied, and the queue has sent it already, the copy would take the place of more.
func TestUnsentSendIsTooLate(t *testing.T) {
	for _, isSent := range []bool{false, true} {
		c := newUnsentTest(t)
		log := c.opens("log", "one")
		calls := 0
		c.service.cfg.Writing.Spool = busySpool{c.spool, func() {
			calls++
			f, _ := c.spool.Open(log.Next)
			f.WriteAt([]byte("one and two"), 0)
			f.Close()
			if whole := c.closes(log); isSent {
				c.opens("log", "") // the program begins again
				c.isSent(whole)
			}
			c.service.cfg.Writing.Spool = c.spool
		}}
		one, err := c.Send(t.Context(), log.ID)
		if err != nil || calls != 1 {
			t.Fatalf("got %+v, %v after %d copies", one, err, calls)
		}
		row := c.row(log)
		if got := c.spool.Files()[row.Whole]; !isSent && got != "one and two" || isSent && got != "" {
			t.Errorf("sent before: %v; what waits is %q", isSent, got)
		}
		if row.Whole == 0 {
			t.Errorf("sent before: %v; nothing waits: %+v", isSent, row)
		}
	}
	// A full disk leaves nothing behind.
	c := newUnsentTest(t)
	log := c.opens("log", "one")
	c.spool.Set(func(s *testspool.Spool) { s.Most = 4 })
	_, err := c.Send(t.Context(), log.ID)
	c.want(err, wire.CodeInternal, "it keeps 1 GB of the disk of this computer free, and at most 10 GB can wait")
	c.spool.Set(func(s *testspool.Spool) {
		s.Most, s.Fail = 0, func(call string, _ int64) error {
			if call == "sync" {
				return errors.New("a broken disk")
			}
			return nil
		}
	})
	if _, err := c.Send(t.Context(), log.ID); err == nil || len(c.spool.Files()) != 1 || c.row(log).Whole != 0 {
		t.Errorf("a copy that is not on the disk: %v, %v", err, c.spool.Files())
	}
}

func TestUnsentGiveUp(t *testing.T) {
	c := newUnsentTest(t)
	giveUp := func(change changes.Change, version int64) error {
		return c.GiveUp(t.Context(), change.ID, version)
	}
	saved := c.saves("a", "old")
	c.want(giveUp(saved, 0), wire.CodeChanged, "saved again")
	again := c.opens("a", "new")
	c.want(giveUp(saved, saved.Whole), wire.CodeInUse, "is writing")
	c.closes(again)
	c.want(giveUp(saved, saved.Whole), wire.CodeChanged, "saved again")
	now := c.row(saved)
	c.sending(now)
	if err := giveUp(saved, now.Whole); err != nil || c.queue.stopped != 1 || c.spool.Files()[now.Whole] != "" {
		t.Errorf("given up while it was sent: %v, stopped %d times, the spool has %v", err, c.queue.stopped, c.spool.Files())
	}
	c.want(giveUp(saved, now.Whole), wire.CodeNotFound, "")
	if !slices.Equal(c.core, []int64{saved.N}) {
		t.Errorf("the core has heard of %v", c.core)
	}
}

func TestUnsentRead(t *testing.T) {
	c := newUnsentTest(t)
	for change, want := range map[*changes.Change]string{new(c.saves("a", "whole")): "whole", new(c.opens("b", "half")): "half"} {
		f, one, err := c.Read(t.Context(), change.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(io.NewSectionReader(f, 0, f.Size()))
		if f.Close(); string(got) != want || err != nil || one.ID != change.ID {
			t.Errorf("got %q of %+v, %v", got, one, err)
		}
	}
	lost := c.saves("c", "lost")
	c.spool.Delete(lost.Whole)
	_, _, err := c.Read(t.Context(), lost.ID)
	c.want(err, wire.CodeInternal, "not on this computer any more")
}

// heard is what clients have been told.
type heard struct {
	mu  sync.Mutex
	all []string
}

func (h *heard) add(text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.all = append(h.all, text)
}

func (h *heard) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer func() { h.all = nil }()
	return h.all
}

func (c *unsentTest) listens() *heard {
	h := &heard{}
	c.Subscribe(func(one wire.Change) {
		reason := ""
		if one.Reason != nil {
			reason = ": " + string(one.Reason.Code)
		}
		h.add(fmt.Sprintf("%s %s%s", one.Path, one.State, reason))
	}, func(id string) { h.add("gone " + id) })
	return h
}

func (c *unsentTest) wants(h *heard, want ...string) {
	c.Helper()
	synctest.Wait()
	if got := h.take(); !reflect.DeepEqual(got, want) && len(got)+len(want) > 0 {
		c.Errorf("clients were told %q, want %q", got, want)
	}
}

func withUnsent(t *testing.T, test func(c *unsentTest)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { test(newUnsentTest(t)) })
}

// A save that is at the server in a moment is no news. What takes longer is told, step by step, and its end too.
func TestUnsentEvents(t *testing.T) {
	withUnsent(t, func(c *unsentTest) {
		h := c.listens()
		quick := c.saves("quick", "q")
		c.Heard(quick.N)
		time.Sleep(2 * time.Second)
		c.isSent(quick)
		c.Heard(quick.N)
		time.Sleep(time.Minute)
		c.wants(h)

		slow := c.saves("slow", "s")
		c.Heard(slow.N)
		time.Sleep(quickly + time.Second)
		c.wants(h, "slow settling")
		c.sending(slow) // the queue does not say that
		time.Sleep(lookEvery + time.Second)
		c.wants(h, "slow sending")
		time.Sleep(time.Minute)
		c.wants(h)
		c.fails(slow)
		c.do(func(tx *sql.Tx) error { _, err := tx.Exec("DELETE FROM items"); return err })
		c.Heard(slow.N)
		time.Sleep(time.Second)
		c.wants(h, "slow failed: remote_denied")
		if _, err := c.Retry(c.Context(), slow.ID, wire.RetryChange{}); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Second)
		c.wants(h, "slow settling")
		c.isSent(slow)
		c.Heard(slow.N)
		time.Sleep(time.Second)
		c.wants(h, "gone "+slow.ID)
	})
}

// A client that has a change from an answer hears of its end, also if no event was about it. And nobody has to say which change it was.
func TestUnsentEventsAfterAnAnswer(t *testing.T) {
	withUnsent(t, func(c *unsentTest) {
		h := c.listens()
		saved := c.saves("a", "a")
		if all, err := c.List(c.Context()); err != nil || len(all) != 1 {
			t.Fatal(all, err)
		}
		c.isSent(saved)
		c.Heard()
		time.Sleep(time.Second)
		c.wants(h, "gone "+saved.ID)
		log := c.opens("log", "half")
		c.Heard()
		time.Sleep(time.Second)
		c.wants(h, "log open")
		c.do(func(tx *sql.Tx) error {
			_, _, err := changes.Broken(tx, log.N, wire.ChangeIncomplete, nil, time.Now())
			return err
		})
		c.Heard()
		time.Sleep(time.Second)
		synctest.Wait()
		got := h.take()
		if slices.Sort(got); !slices.Equal(got, []string{"gone " + log.ID, "log incomplete"}) {
			t.Errorf("after a write that has failed: %q", got)
		}
	})
}

// The answer to a retry says that the file waits again. If the server refuses it before anybody has told that as an event, the next event says
// the same as the last one, and is needed all the same.
func TestUnsentEventsAfterARetry(t *testing.T) {
	withUnsent(t, func(c *unsentTest) {
		h := c.listens()
		one := c.saves("a", "a")
		c.fails(one)
		c.Heard(one.N)
		time.Sleep(time.Second)
		c.wants(h, "a failed: remote_denied")
		for range 2 {
			if again, err := c.Retry(c.Context(), one.ID, wire.RetryChange{}); err != nil || again.State != wire.ChangeSettling {
				t.Fatal(again, err)
			}
			time.Sleep(50 * time.Millisecond)
			c.fails(one)
			c.Heard(one.N)
			// Another client reads the list meanwhile. It has the new state, and the first one still has not.
			if _, err := c.List(c.Context()); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute)
			c.wants(h, "a failed: remote_denied")
		}
		// An answer that says the same as the last event is no reason for another one.
		if _, err := c.List(c.Context()); err != nil {
			t.Fatal(err)
		}
		c.Heard(one.N)
		time.Sleep(time.Minute)
		c.wants(h)
	})
}

// Each change has at most four events in a second, and the last one has the newest state.
func TestUnsentEventsAreFew(t *testing.T) {
	withUnsent(t, func(c *unsentTest) {
		h := c.listens()
		one := c.saves("a", "a")
		c.fails(one)
		c.Heard(one.N)
		time.Sleep(time.Second)
		c.wants(h, "a failed: remote_denied")
		for i := range 100 {
			c.do(func(tx *sql.Tx) error {
				_, err := tx.Exec("UPDATE changes SET error = ? WHERE n = ?", fmt.Sprintf(`{"code":"c%d"}`, i), one.N)
				return err
			})
			c.Heard(one.N)
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := h.take(); len(got) < 2 || len(got) > 5 || got[len(got)-1] != "a failed: c99" {
			t.Errorf("in one second: %q", got)
		}

		// A server that comes and goes all the time is no reason for more.
		c.saves("b", "b")
		c.Heard()
		time.Sleep(quickly + time.Second)
		c.wants(h, "b settling")
		for i := range 100 {
			c.gates.set("c_1", map[bool]*wire.ErrorPayload{true: {Code: wire.CodeRemoteUnreachable}}[i%2 == 0])
			c.gates.tell()
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := h.take(); len(got) > 5 {
			t.Errorf("in one second of a server that comes and goes: %q", got)
		}
	})
}

// When a server goes away, everything that waits for it says so, and nothing is asked again and again until it is back.
func TestUnsentEventsOfGates(t *testing.T) {
	withUnsent(t, func(c *unsentTest) {
		h := c.listens()
		var all []changes.Change
		for i := range mostLooks + 20 {
			all = append(all, c.saves(fmt.Sprint(i), "a"))
		}
		c.Heard()
		time.Sleep(quickly + 2*time.Second)
		synctest.Wait()
		if got := h.take(); len(got) != len(all) {
			t.Fatalf("told of %d", len(got))
		}
		c.gates.set("c_1", &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable})
		c.gates.tell()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := h.take(); len(got) != len(all) || !strings.HasSuffix(got[0], "settling: remote_unreachable") {
			t.Errorf("told of %d, first %q", len(got), got)
		}
		c.gates.set("c_1", nil)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := h.take(); len(got) != len(all) || !strings.HasSuffix(got[0], "settling") {
			t.Errorf("told of %d, first %q", len(got), got)
		}
	})
}

// A volume stays as long as something of it was not sent. What only this computer has goes with the last volume that shows it.
func TestRemoveWithUnsentFiles(t *testing.T) {
	computer := newServiceComputer(t)
	c := &unsentTest{T: t, db: computer.db, spool: testspool.New(), queue: &unsentQueue{db: computer.db}}
	computer.cfg.Writing = &Writing{Spool: c.spool, Steps: c.queue}
	computer.open(t)
	c.Unsent = computer.s.Unsent()
	v, docs := computer.create(t, wire.NewVolume{Connection: "c_1"}), computer.create(t, wire.NewVolume{Connection: "c_1", Path: "docs"})
	c.do(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO transfers (n, id, connections, target_connection, target_path, on_conflict, state, created_at) VALUES (1, 't_1', '[]', '', '', '', 'active', 0)")
		return err
	})
	belongs := func(change changes.Change) changes.Change {
		c.do(func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE changes SET volume = ? WHERE n = ?", v.ID, change.N)
			return err
		})
		return change
	}
	one, two := belongs(c.saves("a", "a")), belongs(c.opens("log", "half"))
	belongs(c.saves(".~lock.a#", "me"))
	inside := belongs(c.saves("docs/.~lock.b#", "me"))
	deleted := belongs(c.saves("d", "d"))
	c.do(func(tx *sql.Tx) error {
		_, _, err := changes.Remove(tx, deleted.N, 0, time.Now().Add(time.Minute))
		return err
	})

	err := computer.s.Remove(t.Context(), v.ID)
	c.want(err, wire.CodeInUse, "2 files")
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Details == nil || !slices.Equal(e.Details.Changes, []string{one.ID, two.ID}) {
		t.Errorf("the details are %+v", e.Details)
	}
	c.want(c.ConnectionMayGo(t.Context(), "NAS", "c_1"), wire.CodeInUse, "“NAS” has to stay: 2 files")
	if err := c.ConnectionMayGo(t.Context(), "NAS", "c_2"); err != nil {
		t.Errorf("another connection: %v", err)
	}
	if computer.get(t, v.ID); mode(v.Place) != Closed {
		t.Error("the folder of a volume that stays is gone")
	}
	c.isSent(one)
	c.want(computer.s.Remove(t.Context(), v.ID), wire.CodeInUse, "1 file ")
	c.isSent(c.closes(two))
	if err := computer.s.Remove(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	states := func() (all []string) {
		list, err := c.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, one := range list {
			all = append(all, one.Path+" "+string(one.State))
		}
		return all
	}
	if got := states(); !slices.Equal(got, []string{"docs/.~lock.b# kept", "d deleted"}) {
		t.Errorf("without the volume: %q", got)
	}
	if err := computer.s.Remove(t.Context(), docs.ID); err != nil {
		t.Fatal(err)
	}
	if got := states(); !slices.Equal(got, []string{"d deleted"}) || c.spool.Files()[inside.Whole] != "" {
		t.Errorf("without any volume: %q, the spool has %v", got, c.spool.Files())
	}

	// A program can close one after the last volume has gone. The commands name it before its connection goes, and then it does. It stays if
	// something else goes, because nobody has named it then.
	remove := func(v wire.Volume) {
		t.Helper()
		if err := computer.s.Remove(t.Context(), v.ID); err != nil {
			t.Fatal(err)
		}
	}
	last := computer.create(t, wire.NewVolume{Connection: "c_1"})
	late := c.opens("docs/.~lock.c#", "me")
	remove(last)
	c.closes(late)
	remove(computer.create(t, wire.NewVolume{Connection: "c_1", Path: "other"}))
	if err := computer.s.Forget(t.Context(), "c_2"); err != nil {
		t.Fatal(err)
	}
	if got := states(); !slices.Equal(got, []string{"d deleted", "docs/.~lock.c# kept"}) {
		t.Errorf("closed after the last volume: %q", got)
	}
	if err := computer.s.Forget(t.Context(), "c_1"); err != nil {
		t.Fatal(err)
	}
	if got := states(); !slices.Equal(got, []string{"d deleted"}) || c.spool.Files()[late.Next] != "" {
		t.Errorf("without the connection: %q, the spool has %v", got, c.spool.Files())
	}
}

// If the spool could not be opened, everybody can still see what was not sent, and nothing of it goes.
func TestUnsentWithoutASpool(t *testing.T) {
	c := newUnsentTest(t)
	saved := c.saves("a", "a")
	c.service.cfg.Writing = nil
	if one := c.get(saved); one.State != wire.ChangeSettling || one.Size != 1 {
		t.Errorf("got %+v", one)
	}
	c.want(c.GiveUp(t.Context(), saved.ID, saved.Whole), wire.CodeInternal, "could not open")
	c.want(c.ConnectionMayGo(t.Context(), "NAS", "c_1"), wire.CodeInUse, "1 file ")
	c.forgetKept(wire.Location{Connection: "c_1"})
}

// The rest of a large file can still be on its way to the disk when a write to it has failed. The queue reads the file from there, so "try
// again" waits for that. If some of it never comes, nobody can send it.
func TestUnsentRetryOfALargeFile(t *testing.T) {
	c := newUnsentTest(t)
	change := c.opens("large", "half")
	c.do(func(tx *sql.Tx) error {
		left, _, err := changes.Broken(tx, change.N, wire.ChangeIncomplete, nil, time.Now())
		change = left
		return err
	})
	isThere := make(chan struct{})
	c.spool.Set(func(s *testspool.Spool) { s.Slow = func(int64) { <-isThere } })
	for _, patience := range []time.Duration{0, 20 * time.Millisecond} { // 0 is somebody who has gone already
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		if _, err := c.Retry(ctx, change.ID, wire.RetryChange{}); !errors.Is(err, context.DeadlineExceeded) || c.row(change).State != wire.ChangeIncomplete {
			t.Errorf("before all of it is there, after %s: %v, and it is %s", patience, err, c.row(change).State)
		}
		cancel()
	}
	close(isThere)
	c.spool.Set(func(s *testspool.Spool) {
		s.Fail = func(string, int64) error { return spool.ErrMissing }
	})
	_, err := c.Retry(t.Context(), change.ID, wire.RetryChange{})
	c.want(err, wire.CodeBadRequest, "is missing")
	if state := c.row(change).State; state != wire.ChangeIncomplete {
		t.Errorf("it is %s", state)
	}
}

// Whatever else is wrong with the disk, the user can send what is there.
func TestUnsentRetryAfterAnError(t *testing.T) {
	c := newUnsentTest(t)
	change := c.opens("a", "half")
	c.do(func(tx *sql.Tx) error {
		left, _, err := changes.Broken(tx, change.N, wire.ChangeIncomplete, nil, time.Now())
		change = left
		return err
	})
	c.spool.Set(func(s *testspool.Spool) { s.Fail = func(string, int64) error { return spool.ErrFull } })
	if _, err := c.Retry(t.Context(), change.ID, wire.RetryChange{}); err != nil || c.row(change).State != wire.ChangeSettling {
		t.Errorf("%v, and it is %s", err, c.row(change).State)
	}
}

// Whoever tries again and again to send what a program is writing leaves nothing behind, whatever goes wrong.
func TestUnsentSendLeavesNothing(t *testing.T) {
	c := newUnsentTest(t)
	log := c.opens("log", "first line")
	versions := func() (n int) {
		c.do(func(tx *sql.Tx) error { return tx.QueryRow("SELECT count(*) FROM versions").Scan(&n) })
		return n
	}
	before := versions()
	for _, fails := range []string{"copy", "sync"} {
		c.spool.Set(func(s *testspool.Spool) {
			s.Fail = func(call string, _ int64) error {
				if call == fails {
					return spool.ErrFull
				}
				return nil
			}
		})
		if _, err := c.Send(t.Context(), log.ID); err == nil {
			t.Errorf("%s: it was sent", fails)
		}
		if n := versions(); n != before || len(c.spool.Files()) != 1 {
			t.Errorf("%s: there are %d versions, and there were %d; the spool has %v", fails, n, before, c.spool.Files())
		}
	}
}

// If the program empties a large file while that is copied, nothing of it is missing: the next copy is right.
func TestUnsentSendOfAFileThatIsEmptied(t *testing.T) {
	c := newUnsentTest(t)
	log := c.opens("log", "a large file")
	syncs := 0
	c.spool.Set(func(s *testspool.Spool) {
		s.Fail = func(call string, _ int64) error {
			if call != "sync" {
				return nil
			}
			if syncs++; syncs == 1 {
				return fmt.Errorf("%w: %w", spool.ErrMissing, spool.ErrCut)
			}
			return nil
		}
	})
	if one, err := c.Send(t.Context(), log.ID); err != nil || one.State != wire.ChangeSettling || syncs != 2 || len(c.spool.Files()) != 2 {
		t.Errorf("sent now, after %d copies: %+v, %v, with %v", syncs, one, err, c.spool.Files())
	}
}
