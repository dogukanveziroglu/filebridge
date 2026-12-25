package queue

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestMoveCrashAtEveryPoint lets the engine crash at the first call to a server, then in another run at
// the second one, and so on. The result is always the same.
func TestMoveCrashAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, piecewise := range []bool{false, true} {
		points := moveWithCrash(t, piecewise, "")
		if len(points) < 40 {
			t.Errorf("only %d points", len(points))
		}
		for _, point := range points {
			t.Run(fmt.Sprintf("piecewise=%v %s", piecewise, point), func(t *testing.T) {
				t.Parallel()
				moveWithCrash(t, piecewise, point)
			})
		}
	}
}

// moveWithCrash moves, renames and deletes some things and puts them back, with a crash if point is not
// empty, and returns the points that it has passed.
func moveWithCrash(t *testing.T, piecewise bool, point string) (points []string) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.piecewise, v.stamps = piecewise, map[string]time.Time{}
		for _, path := range []string{"d/a", "d/sub/b", "d/sub/c", "x", "t/x"} {
			v.put(path, path)
		}
		v.others["link"] = "link"
		crashed := make(chan bool, 1)
		passed := map[string]int{}
		b.files.hook = func(_ context.Context, call string) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			passed[call]++
			here := fmt.Sprint(call, " #", passed[call])
			points = append(points, here)
			if here == point {
				b.files.dead = true
				crashed <- true
			}
			return nil
		}
		wait := func(tr wire.Transfer) wire.Transfer {
			t.Helper()
			for begin := time.Now(); ; {
				if time.Since(begin) > 24*time.Hour {
					t.Fatalf("after a crash at %s, this never ends: %+v, %+v; calls %q", point, tr, tr.Reason, b.files.calls[max(0, len(b.files.calls)-20):])
				}
				select {
				case <-crashed:
					b.crash()
				default:
				}
				if tr = b.get(tr.ID); tr.State == wire.TransferFinished {
					break
				}
				time.Sleep(time.Second)
			}
			if tr.Files.Failed == 1 && piecewise {
				// The name was taken by something else before the crash, and nobody can tell that from a
				// move that is half done. The user can.
				if it := b.items(tr.ID, wire.ItemFailed)[0]; !strings.Contains(it.Error.Message, "both places") {
					t.Errorf("after a crash at %s: %+v", point, it.Error)
				}
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				tr = b.finish(tr.ID)
			}
			if tr.Files.Done != tr.Files.Total {
				t.Errorf("after a crash at %s: %+v, %+v", point, tr, b.items(tr.ID, wire.ItemFailed)[0].Error)
			}
			return tr
		}
		wait(b.move(at(there, "t"), at(there, "d"), at(there, "x"), at(there, "link")))
		first := wait(b.remove(at(there, "t/d/sub/b"), at(there, "t/x (2)")))
		second := wait(b.remove(at(there, "t/d/sub")))
		wait(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "t")), Target: new(at(there, "")), Name: "u"}))
		third := wait(b.remove(at(there, "u/d"), at(there, "u/link")))
		var ids []string
		for _, e := range b.trash("") {
			if e.Transfer != first.ID {
				ids = append(ids, e.ID)
			}
		}
		if len(ids) != 3 || second.InTrash != 1 || third.InTrash != 2 {
			t.Errorf("after a crash at %s, the trash has %+v", point, b.trash(""))
		}
		back, err := b.RestoreTrash(t.Context(), ids)
		if err != nil {
			t.Fatal(err)
		}
		wait(back)
		wait(b.putBack(first.ID))
		want := map[string]string{"u/": "", "u/d/": "", "u/d/a": "d/a", "u/d/sub/": "", "u/d/sub/b": "d/sub/b", "u/d/sub/c": "d/sub/c", "u/x": "t/x", "u/x (2)": "x", "u/link": "<link>"}
		// If the engine crashes just before it tidies up, an empty folder stays.
		b.files.mu.Lock()
		got := v.everything()
		b.files.mu.Unlock()
		maps.DeleteFunc(got, func(path, text string) bool { return text == "" && isInTrash(path) })
		if !maps.Equal(got, want) {
			t.Errorf("after a crash at %s:\n%v, want\n%v", point, got, want)
		}
		if len(b.trash("")) != 0 {
			t.Errorf("after a crash at %s, the trash has %+v", point, b.trash(""))
		}
		b.clean(t)
		if t.Failed() {
			t.Logf("after a crash at %s; all calls: %s", point, strings.Join(b.files.calls, ", "))
		}
	})
	return points
}

// TestMoveModel makes random moves, renames, deletes, restores and copies on overlapping paths, with
// answers that are lost, servers that finish too late, a disk that comes and goes, an engine that
// crashes, and a user who pauses and cancels. In the end, everything that has ever existed is at exactly
// one place, and what is in the trash can be put back. FILEBRIDGE_MODEL_RUNS sets the number of runs.
func TestMoveModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "16"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { newMoveModel(t, seed).run() })
		})
	}
}

type moveModel struct {
	*bench
	random  *rand.Rand
	luck    *rand.Rand // for the calls to the servers; guarded by files.mu
	things  map[*data]string
	ids     []string
	history []string // what has happened; guarded by files.mu
	crashAt int      // calls until the next crash
	crashed chan bool
	trouble bool // whether calls may fail
	// calm is set when a transfer was cancelled. If a server gives no answer three times, nobody finds
	// out any more what has become of its last move, and all that is left is a warning.
	calm bool
	// plugged is until when the disk of this computer stays where it is, for the same reason: without it,
	// nobody finds out either.
	plugged time.Time
	full    bool            // whether most changes of the database fail
	away    bool            // whether the disk at "usb" of this computer is away
	asked   map[string]bool // the transfers that were tried again in the end
}

func newMoveModel(t *testing.T, seed uint64) *moveModel {
	m := &moveModel{
		bench: newBench(t), random: rand.New(rand.NewPCG(seed, 2)), luck: rand.New(rand.NewPCG(seed, 3)),
		things: map[*data]string{}, crashed: make(chan bool, 1), trouble: true, crashAt: -1, asked: map[string]bool{},
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what has happened:\n%s", strings.Join(m.history, "\n"))
		}
	})
	v := m.files.servers[here]
	v.mount, v.outside = "/usb", "usb"
	v.below = newFake(here).servers[here]
	v.below.mount, v.below.outside = "/", "usb"
	v.oneWay = true // a disk that is away would look like a thing that has gone
	v.folders["usb"], v.below.folders["usb"] = true, true
	for _, v := range []*server{v, v.below, m.files.servers[there]} {
		v.stamps = map[string]time.Time{}
	}
	m.files.servers[there].names.IgnoreCase = seed%2 == 0
	m.files.servers[there].noDot = seed%5 == 0
	m.files.servers[there].piecewise = seed%3 == 0
	for _, connection := range []string{here, there} {
		for _, path := range []string{"a", "b", "d/a", "d/b", "d/e/a", "d/e/c", "k/a", "k/l/m", "usb/a", "usb/f/b"} {
			m.put(connection, path)
		}
		m.files.servers[connection].others["d/link"] = "link"
	}
	m.prepare = func() { m.fill(false) }
	m.files.set(func() {
		m.files.hook = m.interfere
		m.files.late = func(Move) time.Duration {
			if !m.trouble || m.luck.IntN(12) > 0 {
				return 0
			}
			return time.Duration(m.luck.IntN(60)) * time.Second
		}
		m.files.refuse = func(Move) error {
			if !m.trouble || m.luck.IntN(12) > 0 {
				return nil
			}
			return &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")}
		}
	})
	return m
}

// put makes a file with a content that nobody else has, if the name is free.
func (m *moveModel) put(connection, path string) {
	m.files.set(func() {
		v := m.files.servers[connection]
		dir, _ := split(path)
		for at := dir; at != ""; at, _ = split(at) {
			if holder := v.holder(at); holder != "" && !v.folders[holder] {
				return
			}
		}
		if v.holder(v.goal(path)) != "" || v.outside != "" && m.away && within(path, "usb", false) {
			return
		}
		path = v.goal(path)
		v.put(path, fmt.Sprintf("%s:%s %d", connection, path, len(m.things)))
		m.things[v.files[path]] = connection + ":" + path
	})
}

// paths are all that a user sees at a connection, sometimes also in the trash.
func (m *moveModel) paths(connection string, folders, inTrash bool) (all []string) {
	m.files.set(func() {
		v := m.files.servers[connection]
		for path := range v.folders {
			if path != "" && path != "usb" && (inTrash || !isInTrash(path)) {
				all = append(all, path)
			}
		}
		if folders {
			all = append(all, "", "usb")
			return
		}
		for path := range v.files {
			if inTrash || !isInTrash(path) {
				all = append(all, path)
			}
		}
		for path := range v.others {
			all = append(all, path)
		}
	})
	slices.Sort(all)
	return all
}

func (m *moveModel) some(connection string) (some []wire.Location) {
	all := m.paths(connection, false, m.random.IntN(8) == 0)
	if m.away && connection == here {
		// What the user sees at the mount point now is not what the engine knows there.
		all = slices.DeleteFunc(all, func(path string) bool { return within(path, "usb", false) })
	}
	if len(all) == 0 {
		all = []string{"nothing"}
	}
	for range 1 + m.random.IntN(3) {
		some = append(some, at(connection, all[m.random.IntN(len(all))]))
	}
	return some
}

// note writes something down for whoever has to find out why a run has failed.
func (m *moveModel) note(format string, args ...any) {
	m.files.set(func() {
		m.history = append(m.history, time.Now().Format("04:05.000 ")+fmt.Sprintf(format, args...))
	})
}

func (m *moveModel) interfere(ctx context.Context, call string) error {
	err := m.trouble1(ctx, call)
	m.note("%s: %v", call, err)
	return err
}

// interfere is called with every call to a server.
func (m *moveModel) trouble1(ctx context.Context, call string) error {
	select {
	case <-time.After(time.Duration(len(call)) * 7 * time.Millisecond):
	case <-ctx.Done():
	}
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	if m.crashAt >= 0 {
		if m.crashAt--; m.crashAt < 0 {
			m.files.dead = true
			m.crashed <- true
			return nil
		}
	}
	if !m.trouble || m.calm || strings.Contains(call, "mark") {
		// Without a marker, a copy knows its target only by its files, and here somebody moves them away.
		return nil
	}
	switch m.luck.IntN(30) {
	case 0:
		return errBadLuck
	case 1:
		return errUnreachable
	case 2:
		return errTimeout
	}
	return nil
}

func (m *moveModel) run() {
	for range 60 {
		m.step()
		time.Sleep(time.Duration(m.random.IntN(4000)) * time.Millisecond)
		m.recover()
	}
	// From now on everything works, and nobody intervenes.
	m.files.set(func() {
		m.trouble, m.crashAt = false, -1
		for _, v := range m.files.servers {
			v.down = nil
		}
	})
	m.recover()
	m.fill(false)
	time.Sleep(2 * longestPause)
	m.files.set(func() { m.unplug(false) })
	if m.away {
		m.t.Errorf("something is still below the disk: %v", m.files.servers[here].tree())
	}
	time.Sleep(time.Minute) // for the servers that are still at it
	for tries := 0; m.tryAll(); tries++ {
		if tries == 5 {
			m.t.Errorf("somebody never finds out what has happened: %+v", m.items(m.unknown(), wire.ItemFailed)[0].Error)
			break
		}
	}
	time.Sleep(2 * longestPause) // the rests of cancelled transfers
	m.check("at the end")

	// Whatever is in the trash comes back.
	stuck := map[wire.Location]bool{}
	for page := 0; ; page++ {
		var ids []string
		for _, e := range m.trash("") {
			if m.isAt(e.Connection, e.Place) && !stuck[at(e.Connection, e.Place)] {
				ids = append(ids, e.ID)
			}
		}
		if len(ids) == 0 || page == 5 {
			break
		}
		tr, err := m.RestoreTrash(m.t.Context(), ids)
		if err != nil {
			m.t.Fatal(err)
		}
		m.finish(tr.ID)
		for _, it := range m.items(tr.ID, wire.ItemFailed) {
			if strings.Contains(it.Error.Message, "not in the trash any more") {
				continue // somebody has renamed the trash in which it was, and that has come back with its folder
			}
			// Either a file has the name of the folder now, or the thing is on the other disk with its trash.
			if it.Error.Code != wire.CodeNotAFolder && it.Error.Code != wire.CodeCannotMove {
				m.t.Errorf("not everything has come back: %+v, %+v", it, it.Error)
				continue
			}
			stuck[it.Source] = true
		}
	}
	m.check("after everything was put back")
	m.files.set(func() {
		for connection, v := range m.files.servers {
			for path, d := range v.files {
				isStuck := false
				for place := range stuck {
					isStuck = isStuck || place.Connection == connection && within(path, place.Path, false)
				}
				if isInTrash(path) && m.things[d] != "" && !isStuck {
					m.t.Errorf("%s:%s is still in the trash", connection, path)
				}
			}
		}
	})
}

// unknown returns a transfer of which nobody knows what has become of something.
func (m *moveModel) unknown() string {
	i := slices.IndexFunc(m.ids, func(id string) bool {
		page, err := m.Items(m.t.Context(), id, wire.ItemFailed, "")
		return err == nil && slices.ContainsFunc(page.Items, func(it wire.TransferItem) bool { return strings.Contains(it.Error.Message, "nobody knows") })
	})
	if i < 0 {
		return ""
	}
	return m.ids[i]
}

// tryAll lets all transfers come to their end. The result is true if something has failed of which
// everybody can know now what has happened to it.
func (m *moveModel) tryAll() (again bool) {
	for _, id := range m.ids {
		tr, err := m.Resume(m.t.Context(), id)
		if wire.CodeOf(err) == wire.CodeNotFound || tr.State == wire.TransferCancelled {
			continue
		}
		// If its target folder was moved away or deleted, a transfer waits for that until somebody cancels
		// it.
		tr = m.until(id, "at an end", func(t wire.Transfer) bool {
			return t.State == wire.TransferFinished || isWaiting(t) && t.Reason.Code == wire.CodePathNotFound
		})
		if isWaiting(tr) {
			if _, err := m.Cancel(m.t.Context(), id); err != nil {
				m.t.Error(err)
			}
			continue
		}
		// What was at neither place can have been on the disk that was away then. If one more try does not find
		// it, somebody else has taken it away.
		if !slices.ContainsFunc(m.items(id, wire.ItemFailed), func(it wire.TransferItem) bool {
			return strings.Contains(it.Error.Message, "nobody knows") && (!strings.Contains(it.Error.Message, "at neither place") || !m.asked[id])
		}) {
			continue
		}
		again, m.asked[id] = true, true
		if _, err := m.Retry(m.t.Context(), id); err != nil && wire.CodeOf(err) != wire.CodeInUse {
			m.t.Error(err)
		}
	}
	return again
}

func (m *moveModel) isAt(connection, path string) (found bool) {
	m.files.set(func() {
		v := m.files.servers[connection]
		_, found = v.entry(v.actual(path))
	})
	return found
}

func (m *moveModel) recover() {
	select {
	case <-m.crashed:
		m.note("CRASH")
		m.crash()
	default:
	}
}

// unplug takes the disk of this computer away, or brings it back. The caller holds the lock of the files.
// It does not come back as long as the engine still has something to bring back from below it: nobody
// could get at that any more.
func (m *moveModel) unplug(away bool) {
	isBelow := slices.ContainsFunc(slices.Collect(maps.Keys(m.files.servers[here].files)), func(path string) bool { return within(path, "usb", false) })
	if away != m.away && (away || !isBelow) {
		m.files.servers[here].unplug()
		m.away = away
		m.history = append(m.history, fmt.Sprintf("%s the disk is away: %v", time.Now().Format("04:05.000"), away))
	}
}

func (m *moveModel) step() {
	ctx := m.t.Context()
	id, connection := "", []string{here, there}[m.random.IntN(2)]
	if len(m.ids) > 0 {
		id = m.ids[m.random.IntN(len(m.ids))]
	}
	folders := m.paths(connection, true, false)
	folder := at(connection, folders[m.random.IntN(len(folders))])
	if m.away && connection == here && within(folder.Path, "usb", false) {
		// Nobody could know that this is not the right disk, and it does not get away with a bad answer.
		folder.Path = ""
	}
	m.files.set(func() { m.trouble = false }) // see noteDisk
	defer m.files.set(func() { m.trouble = true })
	var tr wire.Transfer
	var err error
	n := m.random.IntN(40)
	if open := m.unknown(); open != "" {
		// The user reads that nobody knows where something is. Until that is found out, nobody moves
		// anything else, and nobody throws the transfer away that says so.
		id, n = open, []int{28, 29, 30, 31, 32, 33, 34, 35, 36, 38}[m.random.IntN(10)]
	}
	switch {
	case n < 7:
		conflict := []string{wire.KeepBoth, wire.Skip, wire.Fail}[m.random.IntN(3)]
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(m.some(connection)...), Target: &folder, OnConflict: conflict})
	case n < 11:
		source := m.some(connection)[0]
		name := []string{"a", "A", "b", "new", "Link", "d"}[m.random.IntN(6)]
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(source), Target: new(above(source)), Name: name})
	case n < 18:
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(m.some(connection)...)})
	case n < 21:
		if entries := m.trash(""); len(entries) > 0 {
			var ids []string
			for range 1 + m.random.IntN(4) {
				ids = append(ids, entries[m.random.IntN(len(entries))].ID)
			}
			tr, err = m.RestoreTrash(ctx, ids)
		}
	case n < 22:
		if id != "" {
			tr, err = m.Restore(ctx, id)
		}
	case n < 25:
		if connection == here && within(folder.Path, "usb", false) {
			return // TestModel has copies to disks that go away
		}
		tr, err = m.Create(ctx, wire.NewTransfer{Sources: wire.Sources(m.some([]string{here, there}[m.random.IntN(2)])...), Target: &folder})
	case n < 28:
		m.put(connection, []string{"a", "new", "d/a", "k/b", "usb/a", "d/e/x"}[m.random.IntN(6)])
	case n < 30:
		calls := m.random.IntN(30)
		m.files.set(func() { m.crashAt = calls })
	case n < 31:
		m.files.set(func() { m.files.servers[there].down = errUnreachable })
	case n < 33:
		m.files.set(func() { m.files.servers[there].down = nil })
	case n < 34:
		m.fill(!m.full)
	case n < 36:
		if time.Now().After(m.plugged) {
			m.files.set(func() { m.unplug(!m.away) })
		}
	case id == "":
	case n < 37:
		_, err = m.Pause(ctx, id)
	case n < 38:
		m.files.set(func() {
			m.calm, m.plugged = true, time.Now().Add(3*time.Minute)
			m.unplug(false)
		})
		_, err = m.Cancel(ctx, id)
	case n < 39:
		_, err = m.Resume(ctx, id)
		if err == nil {
			_, err = m.Retry(ctx, id)
		}
	default:
		err = m.Remove(ctx, id)
	}
	m.note("STEP %s: %s %+v to %+v %q %s, %v", id, tr.Operation, tr.Sources, tr.Target, tr.Name, tr.ID, err)
	if tr.ID != "" && err == nil {
		m.ids = append(m.ids, tr.ID)
	}
	if err != nil && !m.full {
		switch wire.CodeOf(err) {
		case wire.CodeBadRequest, wire.CodeInUse, wire.CodeNotFound, wire.CodeRemoteTimeout, wire.CodeRemoteUnreachable:
		default:
			m.t.Error(err)
		}
	}
}

// fill makes the database refuse changes, as if the disk was full, or stops that.
func (m *moveModel) fill(full bool) {
	m.full = full
	statement := "DROP TRIGGER IF EXISTS full"
	if full {
		table := []string{"items", "uploads", "trash"}[m.random.IntN(3)]
		statement = "CREATE TRIGGER full BEFORE UPDATE ON " + table + " BEGIN SELECT raise(ABORT, 'the disk is full'); END"
	}
	if err := m.db.Write(m.t.Context(), func(tx *sql.Tx) error { return exec(tx, sqlf(statement)) }); err != nil {
		m.t.Fatal(err)
	}
}

func (m *moveModel) check(when string) {
	m.clean(m.t)
	entries := m.trash("")
	isNamed := func(connection, path string) bool {
		ignoreCase := m.files.servers[connection].names.IgnoreCase
		return slices.ContainsFunc(entries, func(e wire.TrashEntry) bool { return e.Connection == connection && within(path, e.Place, ignoreCase) })
	}
	m.files.set(func() {
		found := map[*data][]string{}
		for connection, v := range m.files.servers {
			for path, d := range v.files {
				found[d] = append(found[d], connection+":"+path)
				if strings.HasSuffix(path, ".partial") && m.things[d] != "" {
					m.t.Errorf("%s, %s:%s has still the name of a moment", when, connection, path)
				}
				// Whoever copies a trash has a second one that nobody can put back.
				if isInTrash(path) && m.things[d] != "" && !isNamed(connection, path) {
					m.t.Errorf("%s, nobody can say what %s:%s is", when, connection, path)
				}
			}
		}
		for d, name := range m.things {
			if len(found[d]) != 1 {
				m.t.Errorf("%s, %s (%q) is at %q", when, name, d.text, found[d])
			}
		}
		for path := range m.files.servers[here].below.files {
			if within(path, "usb", false) {
				m.t.Errorf("%s, %s is hidden below the disk", when, path)
			}
		}
	})
	for _, id := range m.ids {
		tr, err := m.Get(m.t.Context(), id)
		if wire.CodeOf(err) == wire.CodeNotFound {
			continue
		}
		if err != nil {
			m.t.Fatal(err)
		}
		var files wire.FileCounts
		for _, it := range m.items(id, "") {
			files.Total++
			switch it.State {
			case wire.ItemDone:
				files.Done++
			case wire.ItemSkipped:
				files.Skipped++
			case wire.ItemFailed:
				files.Failed++
			case wire.ItemCancelled:
				if tr.State != wire.TransferCancelled {
					m.t.Errorf("%+v is cancelled in a transfer that is %s", it, tr.State)
				}
			case wire.ItemCommitting:
				// A copy that was cancelled gets its name when it finds its target folder again. Here the
				// user has moved away all by which it could do so.
				if tr.State != wire.TransferCancelled || tr.Operation != wire.OperationCopy {
					m.t.Errorf("%+v has not got its name", it)
				}
			default:
				m.t.Errorf("%+v is still to do", it)
			}
		}
		if files != tr.Files {
			m.t.Errorf("%s counts %+v, but its items are %+v", id, tr.Files, files)
		}
	}
}
