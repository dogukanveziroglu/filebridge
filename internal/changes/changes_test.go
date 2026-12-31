package changes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// table is a database with a clock and a spool that only has numbers.
type table struct {
	*testing.T
	db    *state.DB
	now   time.Time
	files map[int64]bool
}

func newTable(t *testing.T) *table {
	db, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	one := &table{T: t, db: db, now: time.UnixMilli(1_800_000_000_000).UTC(), files: map[int64]bool{}}
	one.do(func(tx *sql.Tx) error { // the transfer of the hour
		return exec(tx, `INSERT INTO transfers (n, id, connections, target_connection, target_path, on_conflict, state, created_at, operation, volume)
			VALUES (1, 't_1', '[]', '', '', '', 'active', 0, 'volume', 'v_1')`)
	})
	return one
}

func (t *table) try(f func(tx *sql.Tx) error) error { return t.db.Write(context.Background(), f) }

func (t *table) do(f func(tx *sql.Tx) error) {
	t.Helper()
	if err := t.try(f); err != nil {
		t.Fatal(err)
	}
}

func (t *table) deletes(gone []int64) {
	t.Helper()
	for _, n := range gone {
		if !t.files[n] {
			t.Fatalf("version %d goes, and there is none", n)
		}
		delete(t.files, n)
	}
}

func place(path string) wire.Location { return wire.Location{Connection: "c_1", Path: path} }

func (t *table) begin(path string, base *Base, empty bool) (c Change) {
	t.Helper()
	t.do(func(tx *sql.Tx) (err error) {
		c, err = Begin(tx, New{Volume: "v_1", At: place(path), File: path, Base: base, Fetch: !empty && base != nil, Empty: empty})
		return err
	})
	for _, n := range []int64{c.Fetched, c.Next} {
		if n != 0 {
			t.files[n] = true
		}
	}
	return c
}

func (t *table) next(c Change, how Beginning) (b Begun) {
	t.Helper()
	t.do(func(tx *sql.Tx) (err error) {
		b, err = Next(tx, c.N, how, t.now)
		return err
	})
	if b.From != 0 && !t.files[b.From] {
		t.Fatalf("version %d begins with %d, which is gone", b.Version, b.From)
	}
	t.files[b.Version] = true
	t.deletes(b.Gone)
	return b
}

func (t *table) version(n int64) Version {
	return Version{N: n, Size: n * 10, MTime: t.now, ClosedAt: &t.now}
}

func (t *table) whole(c Change, n int64) {
	t.Helper()
	var gone []int64
	t.do(func(tx *sql.Tx) (err error) {
		gone, err = Whole(tx, c.N, t.version(n), t.now)
		return err
	})
	t.deletes(gone)
}

// save is a program that empties a file, writes and goes.
func (t *table) save(path string, base *Base) (Change, int64) {
	t.Helper()
	c := t.begin(path, base, true)
	t.whole(c, c.Next)
	return c, c.Next
}

func (t *table) get(c Change) (is Change) {
	t.Helper()
	t.do(func(tx *sql.Tx) (err error) {
		is, err = Get(tx, c.N)
		return err
	})
	return is
}

func (t *table) isGone(c Change) bool {
	err := t.try(func(tx *sql.Tx) error { _, err := Get(tx, c.N); return err })
	return wire.CodeOf(err) == wire.CodeNotFound
}

// takes is the queue that takes everything that is due and begins to send it. It returns the items by their changes.
func (t *table) takes() map[int64]int64 {
	t.Helper()
	items := map[int64]int64{}
	t.do(func(tx *sql.Tx) error {
		some, _, err := Due(tx, t.now)
		if err != nil {
			return err
		}
		for _, c := range some {
			ok, err := Take(tx, c.N, c.Whole, t.now)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%q is due and cannot be taken", c.At.Path)
			}
			var item int64
			err = tx.QueryRow(`INSERT INTO items (transfer, kind, source_connection, source_path, target_path, state, size, change)
				VALUES (1, 'file', 'spool', ?, ?, 'queued', 10, ?) RETURNING n`, fmt.Sprint(c.Whole), c.At.Path, c.N).Scan(&item)
			if err != nil {
				return err
			}
			items[c.N] = item
		}
		return nil
	})
	return items
}

// uploads begins to send what an item has.
func (t *table) uploads(item int64) (version int64) {
	t.Helper()
	t.do(func(tx *sql.Tx) error {
		if err := tx.QueryRow("SELECT source_path FROM items WHERE n = ?", item).Scan(&version); err != nil {
			return err
		}
		return errors.Join(exec(tx, `INSERT INTO uploads (id, transfer, item, source_connection, source_path, target_connection, target_path, target_key, version)
			VALUES (?, 1, ?, 'spool', '', 'c_1', ?, ?, ?)`, fmt.Sprint(item), item, fmt.Sprint(item), fmt.Sprint(item), version),
			exec(tx, "UPDATE items SET state = 'copying' WHERE n = ?", item))
	})
	return version
}

// ends takes the upload away and does what comes with that.
func (t *table) ends(item int64, state string, do func(tx *sql.Tx) ([]int64, error)) {
	t.Helper()
	var gone []int64
	t.do(func(tx *sql.Tx) (err error) {
		if err := errors.Join(exec(tx, "DELETE FROM uploads WHERE item = ?", item), exec(tx, "UPDATE items SET state = ? WHERE n = ?", state, item)); err != nil {
			return err
		}
		gone, err = do(tx)
		return err
	})
	t.deletes(gone)
}

// A program that saves in several steps costs one upload, and one that saves all the time is not left out for ever.
func TestSettling(test *testing.T) {
	t := newTable(test)
	c, _ := t.save("log", nil)
	if n := len(t.takes()); n != 0 {
		t.Fatal("it is sent at once")
	}
	sent := time.Duration(0)
	for passed := time.Duration(0); passed < 2*time.Minute && sent == 0; passed += time.Second {
		t.now = t.now.Add(time.Second)
		if len(t.takes()) == 1 {
			sent = passed
		}
		b := t.next(c, Beginning{})
		t.now = t.now.Add(10 * time.Millisecond)
		t.whole(c, b.Version)
	}
	if sent < Longest-2*time.Second || sent > Longest+2*time.Second {
		t.Errorf("a file that is saved every second is sent after %v", sent)
	}
}

// What was closed stays, also if another program empties the file before the kernel has let go of the first one.
func TestEmptiedRightAfterTheClose(test *testing.T) {
	t := newTable(test)
	c := t.begin("a", nil, true)
	first := t.version(c.Next)
	t.do(func(tx *sql.Tx) error { return Closed(tx, c.N, first) })
	b := t.next(c, Beginning{Empty: true, Closed: &first})
	if is := t.get(c); is.Whole != first.N || is.Next != b.Version || b.Version == first.N || b.From != 0 {
		t.Fatalf("after the second program has emptied it: %+v, %+v", is, b)
	}
	// A crash here: the second one is interrupted, and the first one is sent.
	t.do(func(tx *sql.Tx) error { _, _, err := Recover(tx, t.look, t.now); return err })
	if is := t.get(c); is.Whole != first.N || is.Next != 0 || is.State != wire.ChangeSettling {
		t.Errorf("after the crash: %+v", is)
	}
}

func (t *table) look(n int64) (int64, time.Time, bool) { return n * 10, t.now, t.files[n] }

// An upload ends only the version that it has sent.
func TestWrittenWhileItIsSent(test *testing.T) {
	t := newTable(test)
	c, first := t.save("a", nil)
	t.now = t.now.Add(Settle)
	item := t.takes()[c.N]
	t.uploads(item)
	b := t.next(c, Beginning{})
	if b.From != first || b.Version == first {
		t.Fatalf("the next version begins with %+v", b)
	}
	t.whole(c, b.Version)
	if err := t.try(func(tx *sql.Tx) error { _, _, err := Remove(tx, c.N, 0, t.now); return err }); !errors.Is(err, ErrSending) {
		t.Errorf("a deletion while it is sent: %v", err)
	}
	if err := t.try(func(tx *sql.Tx) error { return Moved(tx, place("a"), place("b"), false, b.Version, t.now) }); !errors.Is(err, ErrSending) {
		t.Errorf("a rename while it is sent: %v", err)
	}
	if !t.files[first] {
		t.Fatal("the file that is being sent is gone")
	}
	at := t.now.Add(-time.Hour)
	t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) {
		return Sent(tx, c.N, first, Base{Size: 5, MTime: &at, SHA256: "x"}, t.now)
	})
	is := t.get(c)
	if is.Whole != b.Version || is.State != wire.ChangeSettling || is.Base == nil || is.Base.Version != first || !is.Base.MTime.Equal(at) {
		t.Errorf("after the first version was sent: %+v, %+v", is, is.Base)
	}
	if t.files[first] {
		t.Error("the version that was sent is still in the spool")
	}
	t.now = t.now.Add(Settle)
	item = t.takes()[c.N]
	second := t.uploads(item)
	t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, c.N, second, Base{Size: 6}, t.now) })
	t.do(func(tx *sql.Tx) error { // no program has it open
		gone, err := Left(tx, c.N)
		t.deletes(gone)
		return err
	})
	if !t.isGone(c) || len(t.files) != 0 {
		t.Errorf("everything was sent, and %v is left", t.files)
	}
	t.do(func(tx *sql.Tx) error {
		all, err := SentIn(tx, place(""), false)
		if f := all["a"]; f.Base.Version != second || f.File != "a" {
			t.Errorf("what the server has from us: %+v", all)
		}
		return err
	})
}

// A program that goes on in a file after it was sent never changes the version that the server has.
func TestSentVersionIsNotWrittenAgain(test *testing.T) {
	t := newTable(test)
	c, first := t.save("a", nil)
	t.now = t.now.Add(Settle)
	item := t.takes()[c.N]
	t.uploads(item)
	t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, c.N, first, Base{Size: 5}, t.now) })
	if is := t.get(c); is.Fetched != first || is.State != wire.ChangeOpen {
		t.Fatalf("a program has it open: %+v", is)
	}
	if b := t.next(c, Beginning{}); b.From != first || b.Version == first {
		t.Errorf("the next version is %+v", b)
	}
}

// The usual ways of saving: a new file takes the place of the old one.
func TestRenameOverAnother(test *testing.T) {
	t := newTable(test)
	old := &Base{Size: 1, SHA256: "old"}
	target, first := t.save("a.txt", old)
	t.now = t.now.Add(Settle)
	t.takes()
	temporary := t.begin("a.txt.new", nil, true) // the program renames it before the kernel has let go of it
	rename := func(to New) (gone []int64, err error) {
		err = t.try(func(tx *sql.Tx) (err error) { gone, err = Rename(tx, temporary.N, to, t.now); return err })
		t.deletes(gone)
		return gone, err
	}
	if _, err := rename(New{At: place("a.txt"), Base: &Base{Size: 99}}); err != nil {
		t.Fatal(err)
	}
	is := t.get(temporary)
	if is.At.Path != "a.txt" || is.Base == nil || is.Base.SHA256 != "old" || is.State != wire.ChangeOpen || is.Next == 0 {
		t.Errorf("the new file: %+v with the base %+v", is, is.Base)
	}
	t.whole(temporary, is.Next)
	if is := t.get(target); is.State != wire.ChangeDeleted || is.Whole != first || !t.files[first] {
		t.Errorf("the file that was replaced before it was sent: %+v", is)
	}
	t.now = t.now.Add(Settle)
	if items := t.takes(); len(items) != 1 || items[temporary.N] == 0 {
		t.Errorf("these are sent: %v", items)
	}
	if n := t.count("SELECT total FROM transfers WHERE n = 1"); n != 1 {
		t.Errorf("the transfer counts %d files", n)
	}

	seen, _ := t.save("b", old)
	temporary = seen
	if _, err := rename(New{At: place("c")}); !errors.Is(err, ErrSeen) {
		t.Errorf("the rename of a file that the server has: %v", err)
	}
}

// A program has seen a new file, which gets another name and then its first one again. By then somebody else has a file of that name at the server, and nobody
// here has seen that. The number of the new file as its own base would let it wait for itself.
func TestRenameBackToWhatWasSeen(test *testing.T) {
	for name, isWhole := range map[string]bool{"it is open": false, "it is whole": true} {
		test.Run(name, func(test *testing.T) {
			for _, isOver := range []bool{false, true} {
				t := newTable(test)
				c := t.begin("a", nil, true)
				if isWhole {
					t.whole(c, c.Next)
				}
				own := &Base{Version: c.Next}
				to := New{At: place("b"), Base: own}
				if isOver { // what the program has saved there meanwhile has the same base
					t.save("b", own)
				}
				var gone []int64
				t.do(func(tx *sql.Tx) (err error) { gone, err = Rename(tx, c.N, to, t.now); return err })
				t.deletes(gone)
				if is := t.get(c); is.At.Path != "b" || is.Base == nil || !is.Base.Unknown || is.Base.Version != 0 || is.IsSentSince(0) {
					t.Errorf("over another change: %v; it has the base %+v", isOver, is.Base)
				}
			}
		})
	}
}

// Files that the server has never had have swapped their names, and each of them has another one as its base.
func TestIsCircle(test *testing.T) {
	t := newTable(test)
	all := map[string]Change{}
	numbers := map[string]int64{}
	for _, name := range []string{"itself", "one", "two", "first", "second", "third", "behind a circle", "behind another", "behind what is open", "open", "sent never"} {
		if all[name], numbers[name] = t.save(name, nil); name == "open" {
			all[name] = t.begin("still written", nil, true)
			numbers[name] = all[name].Next
		}
	}
	numbers["nothing"] = 1000
	for name, before := range map[string]string{"itself": "itself", "one": "two", "two": "one", "first": "second", "second": "third", "third": "first",
		"behind a circle": "one", "behind another": "sent never", "behind what is open": "open", "sent never": "nothing"} {
		t.do(func(tx *sql.Tx) error {
			return exec(tx, "UPDATE changes SET base = ? WHERE n = ?", packBase(&Base{Version: numbers[before]}), all[name].N)
		})
	}
	for name, c := range all {
		want := slices.Contains([]string{"itself", "one", "two", "first", "second", "third"}, name)
		t.do(func(tx *sql.Tx) error {
			if is, err := IsCircle(tx, t.read(tx, c)); err != nil || is != want {
				t.Errorf("%s: %v, %v", name, is, err)
			}
			return nil
		})
	}
}

func (t *table) read(tx *sql.Tx, c Change) Change {
	is, err := Get(tx, c.N)
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// A program saves a file every second, each time in a new one that it renames. It is sent once a minute all the same, and the versions
// between do not fill the list of what was deleted.
func TestRenamedEverySecond(test *testing.T) {
	t := newTable(test)
	sent, last, base := []int{}, 0, (*Base)(nil)
	for second := range 200 {
		c, _ := t.save("a.txt.new", nil)
		var gone []int64
		t.do(func(tx *sql.Tx) (err error) {
			gone, err = Rename(tx, c.N, New{At: place("a.txt"), Base: base}, t.now)
			return err
		})
		t.deletes(gone)
		t.now = t.now.Add(time.Second)
		for change, item := range t.takes() {
			version := t.uploads(item)
			t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) {
				return Sent(tx, change, version, Base{Size: 1, SHA256: "sent"}, t.now)
			})
			sent, last = append(sent, second-last), second
			base = &Base{Version: version}
		}
	}
	if !slices.Equal(sent, []int{59, 60, 60}) {
		t.Errorf("it was sent after so many seconds each time: %v", sent)
	}
	if n := t.count("SELECT count(*) FROM changes"); n != 1 {
		t.Errorf("%d changes are left", n)
	}
}

func (t *table) count(query string) (n int64) {
	t.do(func(tx *sql.Tx) error { return tx.QueryRow(query).Scan(&n) })
	return n
}

// What waits can be put back after a deletion, also if somebody has just stopped its sending. What was only whole for a moment is gone.
func TestRemove(test *testing.T) {
	t := newTable(test)
	remove := func(c Change) bool {
		var isKept bool
		t.do(func(tx *sql.Tx) (err error) {
			gone, kept, err := Remove(tx, c.N, 7, t.now)
			isKept = kept
			t.deletes(gone)
			return err
		})
		return isKept
	}
	c, _ := t.save("moment", nil)
	if remove(c) || !t.isGone(c) || len(t.files) != 0 {
		t.Error("a temporary file of a program is still there")
	}
	c, version := t.save("photo", nil)
	t.now = t.now.Add(Settle)
	item := t.takes()[c.N]
	t.uploads(item)
	t.ends(item, "failed", func(tx *sql.Tx) ([]int64, error) {
		return nil, errors.Join(exec(tx, "DELETE FROM items WHERE n = ?", item), Stopped(tx, c.N, t.now))
	})
	if !remove(c) {
		t.Fatal("a photo that has waited is gone after its deletion")
	}
	if is := t.get(c); is.Item != 7 || is.Whole != version || is.HasPlace() {
		t.Errorf("the deleted photo: %+v", is)
	}
	t.save("photo", nil) // its place is free
	if err := t.try(func(tx *sql.Tx) error { return Retry(tx, c.N, nil, false, false, t.now) }); wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("it comes back to a place that is taken: %v", err)
	}
	other := place("photo 2")
	t.do(func(tx *sql.Tx) error { return Retry(tx, c.N, &other, false, false, t.now) })
	if items := t.takes(); items[c.N] == 0 {
		t.Error("what was put back is not sent")
	}
}

// A rename that ends late takes along what was there when it began, and not what a program has saved since under the old name. But if a folder has another
// name, all of it goes along: at the old place, it would wait for a folder that has gone.
func TestMovedLate(test *testing.T) {
	t := newTable(test)
	var last int64
	before, _ := t.save("docs/a", &Base{Size: 1})
	t.do(func(tx *sql.Tx) (err error) { last, err = Last(tx); return err })
	after, _ := t.save("docs/b", &Base{Size: 2})
	beside, _ := t.save("docs2/a", nil)
	alone, _ := t.save("photo", &Base{Size: 3})
	t.do(func(tx *sql.Tx) error {
		return errors.Join(Moved(tx, place("docs"), place("old/docs"), false, last, t.now), Moved(tx, place("photo"), place("old/photo"), false, last, t.now))
	})
	for c, want := range map[*Change]string{&before: "old/docs/a", &after: "old/docs/b", &beside: "docs2/a", &alone: "photo"} {
		is := t.get(*c)
		if is.At.Path != want {
			t.Errorf("%q is at %q, want %q", c.At.Path, is.At.Path, want)
		}
		if hasBase := is.Base != nil; hasBase != (c == &before || c == &after) {
			t.Errorf("%q has the base %+v", is.At.Path, is.Base)
		}
	}
}

// A write that has failed takes only its own version along, and the user can send that all the same.
func TestBroken(test *testing.T) {
	t := newTable(test)
	c, first := t.save("a", &Base{Size: 1})
	b := t.next(c, Beginning{})
	breaks := func(c Change) (left Change) {
		t.do(func(tx *sql.Tx) (err error) {
			var gone []int64
			left, gone, err = Broken(tx, c.N, wire.ChangeIncomplete, &wire.ErrorPayload{Message: "no room"}, t.now)
			t.deletes(gone)
			return err
		})
		return left
	}
	left := breaks(c)
	if is := t.get(c); is.Whole != first || is.Next != 0 {
		t.Errorf("the version before: %+v", is)
	}
	if left.Whole != b.Version || left.State != wire.ChangeIncomplete || left.HasPlace() || left.Base == nil || left.Base.Version != first || left.Error.Message != "no room" {
		t.Errorf("the broken version: %+v with the base %+v", left, left.Base)
	}
	t.now = t.now.Add(2 * Longest)
	if items := t.takes(); items[c.N] == 0 || items[left.N] != 0 {
		t.Errorf("these are sent: %v", items)
	}
	if again := breaks(c); again.N != 0 {
		t.Errorf("a second time: %+v", again)
	}

	// Without a version before, nothing stays at the place. What only stays on this computer is not worth a line for people.
	alone := t.begin("b", &Base{Size: 1}, false)
	t.next(alone, Beginning{})
	if left := breaks(alone); !t.isGone(alone) || left.Base == nil || left.Base.Size != 1 {
		t.Errorf("the only version of a file: %+v", left)
	}
	var lock Change
	t.do(func(tx *sql.Tx) (err error) {
		lock, err = Begin(tx, New{At: place(".~lock.b#"), IsKept: true, Base: &Base{Size: 1}, Empty: true})
		return err
	})
	t.files[lock.Next] = true
	if lock.Base != nil || breaks(lock).N != 0 || !t.isGone(lock) || t.files[lock.Next] {
		t.Errorf("a lock file whose write has failed: %+v", lock)
	}
}

// A name that stays on this computer is never sent, until a program gives it a real one.
func TestKept(test *testing.T) {
	t := newTable(test)
	var c Change
	t.do(func(tx *sql.Tx) (err error) {
		c, err = Begin(tx, New{At: place("~$a.docx"), IsKept: true, Empty: true})
		return err
	})
	t.files[c.Next] = true
	t.whole(c, c.Next)
	t.now = t.now.Add(2 * Longest)
	if is, items := t.get(c), t.takes(); is.State != wire.ChangeKept || len(items) != 0 {
		t.Errorf("it is %s, and %v are sent", is.State, items)
	}
	t.do(func(tx *sql.Tx) error {
		if some, err := Unsent(tx, ""); len(some) > 0 || err != nil {
			t.Errorf("it is in the way of others: %+v, %v", some, err)
		}
		_, err := Rename(tx, c.N, New{At: place("a.docx"), Base: &Base{Size: 3}}, t.now)
		return err
	})
	t.now = t.now.Add(Settle)
	if is, items := t.get(c), t.takes(); is.Base == nil || is.Base.Size != 3 || items[c.N] == 0 {
		t.Errorf("with a real name it is %+v, and %v are sent", is, items)
	}
	t.do(func(tx *sql.Tx) error {
		all, err := Unsent(tx, "")
		others, othersErr := Unsent(tx, c.At.Connection)
		if len(all) != 1 || len(others) != 0 {
			t.Errorf("with a real name, %d are in the way of others, and %d that were not saved through this connection", len(all), len(others))
		}
		return errors.Join(err, othersErr)
	})
}

// Somebody else has saved the file. Ours goes beside it, and whoever saves again finds it there.
func TestDiverted(test *testing.T) {
	t := newTable(test)
	c, version := t.save("a", &Base{Size: 1})
	if step, err := t.step(c); err != nil || step.Transfer != "" || step.IsAtWork {
		t.Errorf("before the queue has it: %+v, %v", step, err)
	}
	t.now = t.now.Add(Settle)
	item := t.takes()[c.N]
	t.do(func(tx *sql.Tx) error {
		return exec(tx, `UPDATE items SET error = '{"code":"remote_timeout","message":"no answer"}' WHERE n = ?`, item)
	})
	if step, err := t.step(c); err != nil || step.Transfer != "t_1" || step.IsAtWork || step.Reason == nil || step.Reason.Code != wire.CodeRemoteTimeout {
		t.Errorf("while it waits: %+v, %v", step, err)
	}
	t.uploads(item)
	if step, err := t.step(c); err != nil || !step.IsAtWork {
		t.Errorf("while it is sent: %+v, %v", step, err)
	}
	if err := t.try(func(tx *sql.Tx) error { return SetTime(tx, c.N, t.now) }); !errors.Is(err, ErrSending) {
		t.Errorf("another time while it is sent: %v", err)
	}
	as := func() (f SentFile, ok bool, err error) {
		err = t.try(func(tx *sql.Tx) (err error) { f, ok, err = SentAs(tx, version); return err })
		return f, ok, err
	}
	if _, _, err := as(); !errors.Is(err, ErrSending) {
		t.Errorf("where the version is, before it has a name: %v", err)
	}
	t.save("taken", nil)
	if err := t.try(func(tx *sql.Tx) error { return Diverted(tx, c.N, place("taken"), nil) }); wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("a name that another change has: %v", err)
	}
	at := t.now.Add(-time.Hour)
	t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) {
		if err := Diverted(tx, c.N, place("a (conflict)"), nil); err != nil {
			return nil, err
		}
		return Sent(tx, c.N, version, Base{Size: 5, MTime: &at, SHA256: "x"}, t.now)
	})
	if f, ok, err := as(); err != nil || !ok || f.At.Path != "a (conflict)" || f.Base.Size != 5 || !f.Base.MTime.Equal(at) || f.Base.Version != version || !f.Shown.Equal(t.now.Add(-Settle)) {
		t.Errorf("where the version is: %+v, %v, %v", f, ok, err)
	}
	if again, _ := t.save("a", &Base{Version: version}); again.N == c.N {
		t.Error("the place is not free for the next save")
	}
}

func (t *table) step(c Change) (s Step, err error) {
	c = t.get(c)
	err = t.try(func(tx *sql.Tx) (err error) { s, err = StepOf(tx, c); return err })
	return s, err
}

// Somebody has stopped a sending and then not done what that was for. So it is sent all the same, a moment later. If a newer version has
// come meanwhile, nobody needs the older file.
func TestStopped(test *testing.T) {
	t := newTable(test)
	c, first := t.save("a", nil)
	for _, isNewer := range []bool{false, true} {
		t.now = t.now.Add(Settle)
		item := t.takes()[c.N]
		t.uploads(item)
		if isNewer {
			t.whole(c, t.next(c, Beginning{}).Version)
		}
		t.ends(item, "failed", func(tx *sql.Tx) ([]int64, error) {
			if err := errors.Join(exec(tx, "DELETE FROM items WHERE n = ?", item), Stopped(tx, c.N, t.now)); err != nil {
				return nil, err
			}
			return Discarded(tx, first)
		})
		if n := len(t.takes()); n != 0 {
			t.Error("it is sent again at once")
		}
		if t.files[first] == isNewer {
			t.Errorf("with a newer version %v, the files are %v", isNewer, t.files)
		}
	}
	t.now = t.now.Add(Settle)
	if items := t.takes(); items[c.N] == 0 {
		t.Error("nobody sends it any more")
	}
}

// Nobody gives up what they have not seen, or what a program or the queue is just working with.
func TestGiveUp(test *testing.T) {
	t := newTable(test)
	c, first := t.save("a", nil)
	give := func(version int64) error {
		return t.try(func(tx *sql.Tx) error {
			gone, err := GiveUp(tx, c.N, version)
			t.deletes(gone)
			return err
		})
	}
	b := t.next(c, Beginning{})
	if err := give(first); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("while a program is writing: %v", err)
	}
	t.whole(c, b.Version)
	if err := give(first); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("after it was saved again: %v", err)
	}
	t.now = t.now.Add(Settle)
	item := t.takes()[c.N]
	t.uploads(item)
	if err := give(b.Version); !errors.Is(err, ErrSending) {
		t.Errorf("while it is sent: %v", err)
	}
	t.ends(item, "failed", func(tx *sql.Tx) ([]int64, error) {
		return Failed(tx, c.N, b.Version, &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "no"})
	})
	if is := t.get(c); is.State != wire.ChangeFailed || is.Error.Message != "no" || is.Whole != b.Version || !t.files[b.Version] {
		t.Errorf("after the server has refused it: %+v", is)
	}
	if err := give(b.Version); err != nil || !t.isGone(c) || len(t.files) != 0 {
		t.Errorf("given up: %v, and %v is left", err, t.files)
	}
}

// A database that a program never closes is sent as a copy, and the program goes on.
func TestCopied(test *testing.T) {
	t := newTable(test)
	c := t.begin("db", nil, true)
	var n int64
	t.do(func(tx *sql.Tx) (err error) { n, err = Reserve(tx); return err })
	t.files[n] = true
	t.do(func(tx *sql.Tx) error { return Copied(tx, c.N, t.version(n), t.now) })
	item := t.takes()[c.N]
	if item == 0 || t.uploads(item) != n {
		t.Fatal("the copy is not sent at once")
	}
	t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, c.N, n, Base{Size: 1}, t.now) })
	if is := t.get(c); is.Next != c.Next || is.Whole != 0 || is.Base.Version != n || !t.files[c.Next] || t.files[n] {
		t.Errorf("afterwards: %+v, and the files %v", is, t.files)
	}
}

// People decide with this time whether what is here is newer than what the server has.
func TestSince(test *testing.T) {
	t := newTable(test)
	since := func(what string, c Change, want time.Time) {
		t.Helper()
		if is := t.get(c); !is.Began().Equal(want) {
			t.Errorf("%s: since %v, want %v", what, is.Began(), want)
		}
	}
	breaks := func(c Change) (left Change) {
		t.Helper()
		t.do(func(tx *sql.Tx) (err error) {
			var gone []int64
			left, gone, err = Broken(tx, c.N, wire.ChangeInterrupted, nil, t.now)
			t.deletes(gone)
			return err
		})
		return left
	}
	// A program opens a file, writes later, and is cut off much later.
	c := t.begin("a", &Base{Size: 1}, false)
	t.now = t.now.Add(time.Hour)
	begun := t.now
	b := t.next(c, Beginning{})
	t.now = t.now.Add(time.Minute)
	if again := t.next(c, Beginning{}); again.Version != b.Version {
		t.Fatalf("one more write begins another version: %+v", again)
	}
	since("while it is written", c, begun)
	t.now = t.now.Add(15 * time.Hour)
	since("cut off", breaks(c), begun)

	// Up to its last close, another version has all of it.
	c = t.begin("b", nil, true)
	t.now = t.now.Add(time.Minute)
	t.whole(c, c.Next)
	saved := t.now
	since("saved", c, saved)
	t.now = t.now.Add(time.Minute)
	b = t.next(c, Beginning{})
	t.now = t.now.Add(time.Minute)
	t.whole(c, b.Version)
	closed := t.now
	since("saved again", c, saved)
	t.now = t.now.Add(time.Minute)
	t.next(c, Beginning{})
	t.now = t.now.Add(time.Minute)
	since("cut off after it was saved", breaks(c), closed)

	// What was sent does not count, also if the program goes on.
	c = t.begin("c", nil, true)
	begun = t.get(c).CreatedAt
	t.now = t.now.Add(24 * time.Hour)
	var n int64
	t.do(func(tx *sql.Tx) (err error) { n, err = Reserve(tx); return err })
	t.files[n] = true
	t.do(func(tx *sql.Tx) error { return Copied(tx, c.N, t.version(n), t.now) })
	since("a copy that is sent now", c, begun)
	item := t.takes()[c.N]
	t.uploads(item)
	t.now = t.now.Add(time.Minute)
	t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, c.N, n, Base{Size: 1}, t.now) })
	since("after the copy was sent", c, t.now)
}

// Whoever wants to send a file now does not wait for the program that writes the next version.
func TestHurry(test *testing.T) {
	t := newTable(test)
	c, _ := t.save("log", nil)
	t.next(c, Beginning{})
	if n := len(t.takes()); n != 0 {
		t.Fatal("it is sent while the next version is being written")
	}
	t.do(func(tx *sql.Tx) error { return Hurry(tx, c.N) })
	if n := len(t.takes()); n != 1 {
		t.Error("it is not sent now")
	}
}

// What was deleted at the server takes its changes along, except for those that a program has saved since. Later it is forgotten.
func TestRemoved(test *testing.T) {
	t := newTable(test)
	base := &Base{Size: 1}
	before, version := t.save("d/a", base)
	t.now = t.now.Add(Settle)
	t.takes()
	t.do(func(tx *sql.Tx) error { return exec(tx, "UPDATE changes SET neighbours = '[\"b\", \"c\"]'") })
	var last int64
	t.do(func(tx *sql.Tx) (err error) { last, err = Last(tx); return err })
	after, _ := t.save("d/b", base)
	removed := func(path string) {
		t.do(func(tx *sql.Tx) error {
			gone, err := Removed(tx, place(path), false, last, 5, t.now)
			t.deletes(gone)
			return err
		})
	}
	removed("d/b")
	if is, other := t.get(after), t.get(before); is.State != wire.ChangeSettling || is.Base != nil || !slices.Equal(other.Neighbours, []string{WasTaken + "b", "c"}) {
		t.Errorf("what was saved since is %+v, and beside it is still %v", is, other.Neighbours)
	}
	removed("d")
	if is := t.get(before); is.State != wire.ChangeDeleted || is.Item != 5 || is.Base == nil {
		t.Errorf("the deleted one: %+v", is)
	}
	forgets := func(how func(tx *sql.Tx) ([]int64, error)) (gone []int64) {
		t.do(func(tx *sql.Tx) (err error) { gone, err = how(tx); return err })
		t.deletes(gone)
		return gone
	}
	if gone := forgets(func(tx *sql.Tx) ([]int64, error) { return Expired(tx, t.now) }); len(gone) != 0 {
		t.Errorf("%v is forgotten too early", gone)
	}
	room := func(missing int64) func(tx *sql.Tx) ([]int64, error) {
		return func(tx *sql.Tx) ([]int64, error) {
			return Oldest(tx, missing, func(n int64) int64 {
				if !t.files[n] {
					return 0
				}
				return 10
			})
		}
	}
	if gone := forgets(room(11)); len(gone) != 0 || t.isGone(before) {
		t.Errorf("for more room than it has, %v is forgotten", gone)
	}
	if gone := forgets(room(10)); !slices.Equal(gone, []int64{version}) || !t.isGone(before) {
		t.Errorf("for room, %v is forgotten", gone)
	}
	if gone := forgets(room(1)); len(gone) != 0 {
		t.Errorf("then %v, although a program has just saved it", gone)
	}
}

// Of what was deleted, the oldest ones make room, and no more than are needed. Those whose files are not here give none, and stay.
func TestOldest(test *testing.T) {
	t := newTable(test)
	var all []Change
	for _, name := range []string{"a", "b", "c", "d"} {
		c, _ := t.save(name, nil)
		t.now = t.now.Add(Settle)
		t.do(func(tx *sql.Tx) error { _, _, err := Remove(tx, c.N, 0, t.now); return err })
		all = append(all, t.get(c))
	}
	frees := map[int64]int64{all[1].Whole: 5, all[2].Whole: 5, all[3].Whole: 5}
	var gone []int64
	t.do(func(tx *sql.Tx) (err error) {
		gone, err = Oldest(tx, 8, func(n int64) int64 { return frees[n] })
		return err
	})
	if !slices.Equal(gone, []int64{all[1].Whole, all[2].Whole}) || t.isGone(all[0]) || t.isGone(all[3]) {
		t.Errorf("%v made room", gone)
	}
}

// After a crash, a file that is missing is only forgotten if no program has ever closed it.
func TestRecoverWithoutTheFiles(test *testing.T) {
	t := newTable(test)
	never := t.begin("never", nil, true)
	closed := t.begin("closed", nil, true)
	t.do(func(tx *sql.Tx) error { return Closed(tx, closed.N, t.version(closed.Next)) })
	whole, _ := t.save("whole", nil)
	deleted, _ := t.save("deleted", nil)
	t.do(func(tx *sql.Tx) error { _, _, err := Remove(tx, deleted.N, 0, t.now.Add(Settle)); return err })
	reading := t.begin("reading", &Base{Size: 1}, false)
	t.files = map[int64]bool{reading.Fetched: true}
	var rows []int64
	var last int64
	t.do(func(tx *sql.Tx) (err error) { rows, last, err = Recover(tx, t.look, t.now); return err })
	if !t.isGone(never) || !t.isGone(reading) || slices.Contains(rows, reading.Fetched) || last != reading.Fetched {
		t.Errorf("the spool needs %v up to %d", rows, last)
	}
	states := map[string]wire.ChangeState{}
	t.do(func(tx *sql.Tx) error {
		all, err := All(tx)
		for _, c := range all {
			if states[c.At.Path] = c.State; c.Error == nil {
				t.Errorf("nobody says that the content of %q is gone", c.At.Path)
			}
		}
		return err
	})
	if len(states) != 3 || states["closed"] != wire.ChangeInterrupted || states["deleted"] != wire.ChangeDeleted || states["whole"] != wire.ChangeFailed || !t.get(whole).HasPlace() {
		t.Errorf("the changes are %v", states)
	}
}

// If only the disk with the spool was missing at one start, everything goes on as soon as it is back.
func TestRecoverWithTheFilesAgain(test *testing.T) {
	t := newTable(test)
	open := t.begin("open", nil, true)
	closed := t.begin("closed", nil, true)
	t.do(func(tx *sql.Tx) error { return Closed(tx, closed.N, t.version(closed.Next)) })
	whole, _ := t.save("whole", nil)
	deleted, _ := t.save("deleted", nil)
	t.do(func(tx *sql.Tx) error { _, _, err := Remove(tx, deleted.N, 0, t.now.Add(Settle)); return err })

	recover := func(look func(n int64) (int64, time.Time, bool)) map[string]Change {
		all := map[string]Change{}
		t.do(func(tx *sql.Tx) error {
			if _, _, err := Recover(tx, look, t.now); err != nil {
				return err
			}
			some, err := All(tx)
			for _, c := range some {
				all[c.At.Path] = c
			}
			return err
		})
		return all
	}
	all := recover(func(n int64) (int64, time.Time, bool) { return -1, time.Time{}, n == open.Next }) // nobody can tell whether that was made
	for name, want := range map[string]wire.ChangeState{"open": wire.ChangeInterrupted, "closed": wire.ChangeInterrupted, "whole": wire.ChangeFailed, "deleted": wire.ChangeDeleted} {
		if is := all[name]; is.State != want || is.Whole == 0 || (is.Error == nil) != (name == "open") {
			t.Errorf("without the disk, %q is %+v", name, is)
		}
	}
	all = recover(t.look)
	for name, want := range map[string]wire.ChangeState{"open": wire.ChangeInterrupted, "closed": wire.ChangeInterrupted, "whole": wire.ChangeSettling, "deleted": wire.ChangeDeleted} {
		is := all[name]
		if is.State != want || is.Error != nil {
			t.Errorf("with the disk, %q is %+v with %v", name, is, is.Error)
		}
		t.do(func(tx *sql.Tx) error {
			v, err := VersionOf(tx, is.Whole)
			if err == nil && v.Size < 0 {
				t.Errorf("with the disk, nobody knows the size of %q", name)
			}
			return err
		})
	}
	if t.now = t.now.Add(time.Millisecond); t.takes()[whole.N] == 0 {
		t.Error("it is never sent")
	}
}

// After a failure of the power, the disk can have less of a version that was never whole than its program has written. Then that is its size,
// or nobody could send it. A version that was closed keeps its own: if the disk has another one, something is wrong.
func TestRecoverWithLessThanWasWritten(test *testing.T) {
	t := newTable(test)
	size := func(name string, isClosed bool) (int64, int64) {
		c := t.begin(name, nil, true)
		t.do(func(tx *sql.Tx) error {
			v := t.version(c.Next)
			if v.Size += 7; !isClosed {
				v.ClosedAt = nil
			}
			if err := v.save(tx); err != nil {
				return err
			}
			_, _, err := Broken(tx, c.N, wire.ChangeIncomplete, nil, t.now)
			return err
		})
		var v Version
		t.do(func(tx *sql.Tx) (err error) {
			if _, _, err = Recover(tx, t.look, t.now); err == nil {
				v, err = VersionOf(tx, c.Next)
			}
			return err
		})
		return v.Size, c.Next * 10
	}
	if got, onDisk := size("open", false); got != onDisk {
		t.Errorf("what was never closed has %d bytes, and on the disk %d", got, onDisk)
	}
	if got, onDisk := size("closed", true); got != onDisk+7 {
		t.Errorf("what was closed has %d bytes, and on the disk %d", got, onDisk)
	}
}

// A base is the same after a restart, with every year and nanosecond of its time.
func TestBase(test *testing.T) {
	t := newTable(test)
	at := time.Date(12026, 1, 2, 3, 4, 5, 6, time.UTC)
	for i, want := range []*Base{nil, {}, {Size: 7, MTime: &at, SHA256: "x", IsWeak: true}, {Version: 9}, {Unknown: true}} {
		if got := t.get(t.begin(fmt.Sprint(i), want, false)).Base; !reflect.DeepEqual(got, want) {
			t.Errorf("%+v becomes %+v", want, got)
		}
	}
}

// Two spellings of a name are one file at some servers, and must never get each other's content.
func TestTwoSpellings(test *testing.T) {
	t := newTable(test)
	t.do(func(tx *sql.Tx) error { _, err := Begin(tx, New{At: place("README"), IgnoreCase: true}); return err })
	err := t.try(func(tx *sql.Tx) error { _, err := Begin(tx, New{At: place("readme"), IgnoreCase: true}); return err })
	if wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("a second spelling: %v", err)
	}
	t.do(func(tx *sql.Tx) error {
		if _, ok, err := At(tx, place("readme")); ok || err != nil {
			t.Errorf("readme is README: %v, %v", ok, err)
		}
		return nil
	})
}

// After a crash, the queue has an upload that nobody has settled, and perhaps a change without an item. Neither is forgotten.
func TestQueueAfterACrash(test *testing.T) {
	t := newTable(test)
	c, first := t.save("a", nil)
	t.now = t.now.Add(Settle)
	item := t.takes()[c.N]
	t.uploads(item)
	t.do(func(tx *sql.Tx) error { return exec(tx, "UPDATE items SET state = 'queued'") }) // as queue.Open does
	t.whole(c, t.next(c, Beginning{}).Version)
	if n := t.count("SELECT count(*) FROM items"); n != 1 {
		t.Fatal("nobody knows any more what the upload was for")
	}
	t.now = t.now.Add(Settle)
	if items := t.takes(); len(items) != 0 {
		t.Errorf("the next version is sent before the last upload is settled: %v", items)
	}
	t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, c.N, first, Base{Size: 5}, t.now) })
	if items := t.takes(); items[c.N] == 0 {
		t.Fatal("the next version is not sent afterwards")
	}
	t.do(func(tx *sql.Tx) error {
		_, _, err := Recover(tx, t.look, t.now)
		return err
	})
	if is := t.get(c); is.State != wire.ChangeQueued {
		t.Errorf("a change with an item is %s after the start", is.State)
	}
	t.do(func(tx *sql.Tx) error { return exec(tx, "DELETE FROM items WHERE state = 'queued'") })
	t.do(func(tx *sql.Tx) error { _, _, err := Recover(tx, t.look, t.now); return err })
	if items := t.takes(); items[c.N] == 0 {
		t.Error("a change that has lost its item is never sent")
	}
}

func TestConflictName(t *testing.T) {
	at := time.Date(2026, 12, 26, 18, 4, 0, 0, time.UTC)
	for name, want := range map[string]string{
		"letter.odt": "letter (conflict 2026-12-26 18.04 2).odt",
		".bashrc":    ".bashrc (conflict 2026-12-26 18.04 2)",
		"Dr. Smith":  "Dr. Smith (conflict 2026-12-26 18.04 2)",
		// Another conflict of the same file.
		"letter (conflict 2026-12-26 18.03).odt":   "letter (conflict 2026-12-26 18.04 2).odt",
		"letter (conflict 2026-12-26 18.04 12).md": "letter (conflict 2026-12-26 18.04 2).md",
		".bashrc (conflict 2026-12-26 18.04)":      ".bashrc (conflict 2026-12-26 18.04 2)",
		"a (conflict of interest).odt":             "a (conflict of interest) (conflict 2026-12-26 18.04 2).odt",
		" (conflict 2026-12-26 18.04)":             " (conflict 2026-12-26 18.04) (conflict 2026-12-26 18.04 2)",
	} {
		if got := ConflictName(name, at, 2); got != want {
			t.Errorf("%q becomes %q, want %q", name, got, want)
		}
	}
	long := strings.Repeat("ü", 126) + ".odt"
	if got := ConflictName(long, at, 1); len(got) > 255 || !strings.HasSuffix(got, " (conflict 2026-12-26 18.04).odt") {
		t.Errorf("a long name becomes %q", got)
	}
	for _, name := range []string{"letter.odt", ".bashrc", "Dr. Smith", "a (conflict of interest).odt", ConflictName("letter.odt", at, 7), long} {
		for _, longest := range []int{longestName, 143, 40} { // it is shorter in an encrypted folder
			got := ConflictNameUpTo(longest, name, at, 12)
			if !IsConflict(longest, got, name) || IsConflict(longest, got, "x"+name) || IsConflict(longest, "old "+name, name) {
				t.Errorf("with %d bytes, nobody can tell which name has become %q", longest, got)
			}
		}
	}
}

// Programs, the queue and crashes at random, with one question after each step: is every version that was closed at the server, or in the
// table with its file, unless its own program has replaced or deleted it?
func TestModel(test *testing.T) {
	runs := 25
	if testing.Short() {
		runs = 10
	}
	for seed := range runs {
		test.Run(fmt.Sprint(seed), func(test *testing.T) { runModel(newTable(test), rand.New(rand.NewPCG(uint64(seed), 1))) })
	}
}

func runModel(t *table, random *rand.Rand) {
	var steps []string
	note := func(format string, args ...any) { steps = append(steps, fmt.Sprintf(format, args...)) }
	must := map[int64]string{} // versions that were closed, and that nothing has taken the place of
	server := map[int64]bool{} // versions that have had their name
	closed := map[int64]bool{} // of what is being written: whether all writers have closed it
	items := map[int64]int64{} // changes that are being sent, with their items
	forgets := func(n int64) { delete(must, n) }
	all := func() (rows []Change) {
		t.do(func(tx *sql.Tx) (err error) { rows, err = All(tx); return err })
		return rows
	}
	names := []string{"a", "b", "d/a", "d/b", "e/a"}
	for range 80 {
		t.now = t.now.Add(time.Duration(random.IntN(1500)) * time.Millisecond)
		rows := all()
		var c Change
		if len(rows) > 0 {
			c = rows[random.IntN(len(rows))]
		}
		switch what := random.IntN(14); {
		case what < 3 || c.N == 0:
			path := names[random.IntN(len(names))]
			var isThere bool
			t.do(func(tx *sql.Tx) (err error) { _, isThere, err = At(tx, place(path)); return err })
			if !isThere {
				c = t.begin(path, []*Base{nil, {Size: 1}}[random.IntN(2)], random.IntN(2) == 0)
				note("begin %d at %s, next %d", c.N, path, c.Next)
			}
		case what < 5 && c.HasPlace(): // another open file writes
			how := Beginning{Empty: random.IntN(2) == 0}
			if c.Next != 0 && closed[c.Next] {
				v := t.version(c.Next)
				how.Closed = &v
			}
			b := t.next(c, how)
			if how.Closed != nil {
				forgets(c.Whole)
			}
			note("next of %d is %d after %d (whole %d), closed %v", c.N, b.Version, c.Next, c.Whole, how.Closed != nil)
		case what == 5 && c.HasPlace() && c.Next != 0:
			v := t.version(c.Next)
			t.do(func(tx *sql.Tx) error { return Closed(tx, c.N, v) })
			closed[v.N], must[v.N] = true, c.At.Path
			note("close %d of %d", v.N, c.N)
		case what == 6 && c.HasPlace() && c.Next != 0 && closed[c.Next]:
			t.whole(c, c.Next)
			forgets(c.Whole)
			note("%d of %d is whole, after %d", c.Next, c.N, c.Whole)
		case what == 7:
			for change, item := range t.takes() {
				if random.IntN(2) == 0 {
					t.uploads(item)
					items[change] = item
				}
				note("take %d", change)
			}
		case what == 8 && len(items) > 0:
			for change, item := range items {
				var version int64
				t.do(func(tx *sql.Tx) error {
					return tx.QueryRow("SELECT version FROM uploads WHERE item = ?", item).Scan(&version)
				})
				delete(items, change)
				switch random.IntN(3) {
				case 0:
					t.ends(item, "failed", func(tx *sql.Tx) ([]int64, error) {
						return Failed(tx, change, version, &wire.ErrorPayload{Code: wire.CodeRemoteDenied})
					})
					t.do(func(tx *sql.Tx) error { return exec(tx, "DELETE FROM items WHERE n = ?", item) })
				case 1:
					t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) {
						if err := Diverted(tx, change, place(ConflictName(fmt.Sprint(change), t.now, int(version))), nil); err != nil {
							return nil, err
						}
						return Sent(tx, change, version, Base{Size: 3}, t.now)
					})
					server[version] = true
				default:
					t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, change, version, Base{Size: 3}, t.now) })
					server[version] = true
				}
				note("version %d of %d has ended, sent %v", version, change, server[version])
				break
			}
		case what == 9 && c.HasPlace():
			var err error
			var gone []int64
			if random.IntN(2) == 0 {
				var isKept bool
				err = t.try(func(tx *sql.Tx) (err error) { gone, isKept, err = Remove(tx, c.N, 0, t.now); return err })
				if err == nil {
					forgets(c.Next)
					if !isKept {
						forgets(c.Whole)
					}
				}
				note("remove %d: %v", c.N, err)
			} else {
				to := names[random.IntN(len(names))]
				var other Change
				t.do(func(tx *sql.Tx) (err error) { other, _, err = At(tx, place(to)); return err })
				err = t.try(func(tx *sql.Tx) (err error) { gone, err = Rename(tx, c.N, New{At: place(to)}, t.now); return err })
				if err == nil && other.N != c.N && other.N != 0 {
					forgets(other.Next)
					if t.isGone(other) {
						forgets(other.Whole)
					}
				}
				note("rename %d to %s: %v", c.N, to, err)
			}
			if err != nil && !errors.Is(err, ErrSending) && !errors.Is(err, ErrSeen) {
				t.Fatal(err)
			}
			t.deletes(gone)
		case what == 11 && c.HasPlace() && c.Next != 0: // a write fails, or the kernel goes away
			t.do(func(tx *sql.Tx) error {
				_, gone, err := Broken(tx, c.N, wire.ChangeIncomplete, nil, t.now)
				t.deletes(gone)
				return err
			})
			note("break %d of %d", c.Next, c.N)
		case what == 12 && c.Whole != 0:
			err := t.try(func(tx *sql.Tx) error { return Retry(tx, c.N, nil, false, false, t.now) })
			if err != nil && !errors.Is(err, ErrSending) && wire.CodeOf(err) != wire.CodeExists {
				t.Fatal(err)
			}
			note("retry %d: %v", c.N, err)
		case what == 13 && len(items) == 0: // the server renames a folder
			from, to := "d", "e"
			if random.IntN(2) == 0 {
				from, to = to, from
			}
			t.do(func(tx *sql.Tx) error {
				last, err := Last(tx)
				if err != nil {
					return err
				}
				return Moved(tx, place(from), place(to), false, last-int64(random.IntN(3)), t.now)
			})
			note("move %s to %s", from, to)
		case what == 10 && random.IntN(3) == 0: // the engine is killed; the queue finds its uploads again
			var rows []int64
			t.do(func(tx *sql.Tx) (err error) { rows, _, err = Recover(tx, t.look, t.now); return err })
			for n := range t.files {
				if !slices.Contains(rows, n) {
					delete(t.files, n)
				}
			}
			note("crash")
		}
		found := map[int64]bool{}
		for _, c := range all() {
			for _, n := range []int64{c.Fetched, c.Whole, c.Next} {
				if n == 0 {
					continue
				}
				found[n] = true
				if !t.files[n] {
					t.Fatalf("change %d needs version %d, and its file is gone\n%s", c.N, n, strings.Join(steps, "\n"))
				}
			}
			if c.HasPlace() && c.State != wire.ChangeOpen && c.Whole == 0 {
				t.Fatalf("change %d is %s without a version\n%s", c.N, c.State, strings.Join(steps, "\n"))
			}
		}
		for n, path := range must {
			if !found[n] && !server[n] {
				t.Fatalf("version %d of %q was closed and is lost\n%s", n, path, strings.Join(steps, "\n"))
			}
		}
	}
	// At the end, everything that waits is found by the queue.
	t.now = t.now.Add(2 * Longest)
	t.takes()
	for _, c := range all() {
		if c.HasPlace() && c.Whole != 0 && c.State != wire.ChangeQueued && c.State != wire.ChangeFailed && items[c.N] == 0 {
			t.Fatalf("change %d is %s and nobody sends it\n%s", c.N, c.State, strings.Join(steps, "\n"))
		}
	}
}

// The second save of a file waits for ten minutes, because the first one is large and still on its way. Then a program deletes the file, or
// renames another one over it: what was closed ten minutes ago can come back, whatever has just ended.
func TestWhatHasWaitedForALongCopyIsNotNew(test *testing.T) {
	for _, how := range []string{"deleted", "renamed over"} {
		test.Run(how, func(test *testing.T) {
			t := newTable(test)
			c, first := t.save("a", nil)
			t.now = t.now.Add(Settle)
			item := t.takes()[c.N]
			t.uploads(item)
			b := t.next(c, Beginning{Empty: true})
			t.whole(c, b.Version)
			t.now = t.now.Add(10 * time.Minute)
			t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, c.N, first, Base{Size: 5}, t.now) })
			t.now = t.now.Add(time.Second)
			if how == "renamed over" {
				other, _ := t.save("a.tmp", nil)
				t.do(func(tx *sql.Tx) error {
					gone, err := Rename(tx, other.N, New{Volume: "v_1", At: place("a")}, t.now)
					if len(gone) > 0 {
						t.Errorf("gone for good: %v", gone)
					}
					return err
				})
				return
			}
			t.do(func(tx *sql.Tx) error {
				gone, isKept, err := Remove(tx, c.N, 7, t.now)
				if !isKept {
					t.Errorf("gone for good: %v", gone)
				}
				return err
			})
		})
	}
}

// A user can say that a server ignores upper and lower case, or that it does not, while files wait. What was written before is found by its
// exact path, and nobody else gets its place.
func TestCaseThatWasChanged(test *testing.T) {
	for _, before := range []bool{false, true} {
		t := newTable(test)
		saves := func(path string, ignoreCase bool) (c Change) {
			t.do(func(tx *sql.Tx) (err error) {
				c, err = Begin(tx, New{Volume: "v_1", At: place(path), IgnoreCase: ignoreCase, File: path, Empty: true})
				return err
			})
			t.files[c.Next] = true
			t.whole(c, c.Next)
			return c
		}
		moved, letter, beside := saves("Docs/New.txt", before), saves("Other/Letter.txt", before), saves("docs2/New.txt", before)
		t.now = t.now.Add(Settle)
		last := int64(1000)
		if before { // the folder of another name
			other := saves("docs/sub", !before)
			t.do(func(tx *sql.Tx) error { return Moved(tx, place("docs"), place("away"), !before, last, t.now) })
			if a, b := t.get(other).At.Path, t.get(moved).At.Path; a != "away/sub" || b != "Docs/New.txt" {
				t.Errorf("after a rename of docs: %q and %q", a, b)
			}
		}
		t.do(func(tx *sql.Tx) error { return Moved(tx, place("Docs"), place("Old"), !before, last, t.now) })
		if is := t.get(moved); is.At.Path != "Old/New.txt" {
			t.Errorf("ignored before: %v; after a rename of its folder, it is at %q", before, is.At.Path)
		}
		if err := t.try(func(tx *sql.Tx) error {
			_, err := Begin(tx, New{At: place("Other/Letter.txt"), IgnoreCase: !before})
			return err
		}); wire.CodeOf(err) != wire.CodeExists {
			t.Errorf("ignored before: %v; a second change at the same place: %v", before, err)
		}
		draft := saves("Other/.tmp1", !before)
		t.do(func(tx *sql.Tx) error {
			gone, err := Rename(tx, draft.N, New{At: place("Other/Letter.txt"), IgnoreCase: !before}, t.now)
			t.deletes(gone)
			return err
		})
		if is, was := t.get(draft), t.get(letter); is.At.Path != "Other/Letter.txt" || was.State != wire.ChangeDeleted {
			t.Errorf("ignored before: %v; after a rename over it, there are %+v and %+v", before, is, was)
		}
		t.do(func(tx *sql.Tx) error {
			gone, err := Removed(tx, place("Old"), !before, last, 0, t.now)
			t.deletes(gone)
			return err
		})
		if is, other := t.get(moved), t.get(beside); is.State != wire.ChangeDeleted || other.State != wire.ChangeSettling {
			t.Errorf("ignored before: %v; after its folder has gone, it is %s, and another one %s", before, is.State, other.State)
		}
	}
}

// The file of a change is gone at the server, and its program gives it another name. Only the change goes there, and only if the place is free.
func TestFollow(test *testing.T) {
	t := newTable(test)
	saves := func(path string, base *Base) (c Change) {
		t.do(func(tx *sql.Tx) (err error) {
			c, err = Begin(tx, New{Volume: "v_1", At: place(path), File: path, Base: base, Neighbours: []string{"beside"}, Empty: true})
			return err
		})
		t.files[c.Next] = true
		t.whole(c, c.Next)
		return c
	}
	other := saves("docs/taken", nil)
	c := saves("docs/a", &Base{Size: 1})
	follows := func(path string) error {
		return t.try(func(tx *sql.Tx) error {
			return Follow(tx, c.N, New{At: place(path), Neighbours: []string{"there"}}, t.now)
		})
	}
	if err := follows("docs/taken"); wire.CodeOf(err) != wire.CodeExists || t.get(c).At.Path != "docs/a" || t.get(c).Base == nil || t.get(other).At.Path != "docs/taken" {
		t.Errorf("to a place that another change has: %v, and it is %+v", err, t.get(c))
	}
	if err := follows("docs/b"); err != nil {
		t.Fatal(err)
	}
	if is := t.get(c); is.At.Path != "docs/b" || is.Base == nil || !slices.Equal(is.Neighbours, []string{"beside"}) {
		t.Errorf("in its own folder, it has forgotten that a file was there: %+v", is)
	}
	t.now = t.now.Add(Settle)
	t.takes()
	if err := follows("new/b"); err != nil {
		t.Fatal(err)
	}
	if is := t.get(c); is.At.Path != "new/b" || is.Base != nil || !slices.Equal(is.Neighbours, []string{"there"}) || is.State != wire.ChangeSettling {
		t.Errorf("in another folder, it is not a new file: %+v", is)
	}
	t.now = t.now.Add(Settle)
	t.uploads(t.takes()[c.N])
	if err := follows("docs/c"); err != ErrSending {
		t.Errorf("while it is sent: %v", err)
	}
	// What has lost its place in the meantime stays where people know it.
	c = saves("docs/deleted", nil)
	t.do(func(tx *sql.Tx) error { _, _, err := Remove(tx, c.N, 7, t.now.Add(time.Hour)); return err })
	if err := follows("new/deleted"); wire.CodeOf(err) != wire.CodeNotFound || t.get(c).At.Path != "docs/deleted" || t.get(c).State != wire.ChangeDeleted {
		t.Errorf("a file that was deleted: %v, and it is %+v", err, t.get(c))
	}
}

// A file that has got another folder has others beside it there. With its folder, those beside it come along.
func TestNeighboursOfAMovedFile(test *testing.T) {
	for _, one := range []struct {
		from, to, path string
		isLeft         bool
	}{{"a/x", "a/y", "a/y", true}, {"a/x", "b/x", "b/x", false}, {"a/x", "x", "x", false}, {"a", "b/a", "b/a/x", true}} {
		t := newTable(test)
		var c Change
		t.do(func(tx *sql.Tx) (err error) {
			c, err = Begin(tx, New{Volume: "v_1", At: place("a/x"), File: "f", Base: &Base{Size: 1}, Neighbours: []string{"beside"}, Empty: true})
			return err
		})
		t.do(func(tx *sql.Tx) error { return Moved(tx, place(one.from), place(one.to), false, c.Next, t.now) })
		if is := t.get(c); is.At.Path != one.path || slices.Contains(is.Neighbours, "beside") != one.isLeft {
			t.Errorf("from %q to %q: it is at %q beside %q", one.from, one.to, is.At.Path, is.Neighbours)
		}
	}
}
