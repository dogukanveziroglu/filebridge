package queue

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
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

// TestDoubtModel is for a server that often gives no answer, an engine that crashes now and then, and a user who goes on
// all the same: he makes new folders with the names of those that he has deleted, tries again, puts back, and deletes for
// good. Nothing may go for good that he has not chosen and seen, everything in the trash is in the list, what is not
// unclear is at its place, and in the end nobody is in doubt about something that a look can tell. In TestMoveModel,
// nobody touches what is in doubt.
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestDoubtModel(t *testing.T) {
	t.Parallel()
	runDoubtModel(t, func(t *testing.T) *bench { return newBench(t) })
}

// The same, but the user goes to the server through one of two connections.
func TestDoubtModelThroughLenses(t *testing.T) {
	t.Parallel()
	runDoubtModel(t, func(t *testing.T) *bench {
		b, _ := withLenses(t, []string{here, there}, "twin alias c_1:")
		return b
	})
}

func runDoubtModel(t *testing.T, bench func(t *testing.T) *bench) {
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "40"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newDoubtModel(t, bench(t), seed)
				defer m.pausesAtRandom(uint64(seed))()
				m.run()
			})
		})
	}
}

type doubtModel struct {
	*bench
	random  *rand.Rand
	ids     []string
	history []string
	made    int            // files so far
	things  map[*data]bool // every file that somebody wants to have
	// lost are the files that no list has to have, because the user has taken them off.
	lost map[*data]bool
	// missing are the entries of which the list has once said that nothing is at their place.
	missing map[string]bool
	// What the user has seen of the trash some time ago: the question for all of it, and the entries with their files.
	question wire.EraseTrash
	seen     map[string][]*data
	agreed   map[string]map[string][]*data // the same for each erase, as it was chosen

	late time.Time // when the servers have ended all work, also what was given up

	// Guarded by the lock of the files: the calls that get no answer, how many of them still get one, how many do not
	// afterwards, and with which error.
	storm      string
	good, left int
	err        error
}

// server returns the one to which a connection leads.
func (m *doubtModel) server(connection string) *server {
	if connection == "twin" {
		connection = there
	}
	return m.files.servers[connection]
}

func newDoubtModel(t *testing.T, b *bench, seed uint64) *doubtModel {
	m := &doubtModel{bench: b, random: rand.New(rand.NewPCG(seed, 7)), things: map[*data]bool{}, lost: map[*data]bool{}, missing: map[string]bool{}, agreed: map[string]map[string][]*data{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what has happened:\n%s", strings.Join(m.history, "\n"))
		}
	})
	v := m.files.servers[there]
	v.stamps = map[string]time.Time{}
	v.names.IgnoreCase, v.piecewise = seed%2 == 0, seed%5 == 0
	if seed%3 == 0 { // the trash of somebody else
		v.closed = map[string]bool{"k/.filebridge-trash": true, ".filebridge-trash": seed%6 == 0}
	}
	for _, path := range []string{"k/a", "k/b", "k/sub/c", "m/d", "m/sub/e", "t/f"} {
		m.put(there, path)
	}
	for _, path := range []string{"x", "y", "z/a", "z/b"} {
		m.put(here, path)
	}
	m.files.set(func() {
		m.files.wished = map[*data]bool{}
		m.files.hook = func(_ context.Context, call string) error {
			m.files.mu.Lock()
			defer m.files.mu.Unlock()
			isHit := m.left > 0 && strings.HasPrefix(call, m.storm)
			if m.good > 0 && isHit {
				m.good--
				isHit = false
			}
			if !isHit {
				m.history = append(m.history, "    "+call)
				return nil
			}
			m.left--
			m.history = append(m.history, "    "+call+": "+m.err.Error())
			return m.err
		}
	})
	return m
}

func (m *doubtModel) note(format string, args ...any) {
	m.files.set(func() { m.history = append(m.history, fmt.Sprintf(format, args...)) })
}

// put makes a file with a content that no other one has, if the place is free.
func (m *doubtModel) put(connection, path string) {
	m.files.set(func() {
		v := m.files.servers[connection]
		for at := path; at != ""; at, _ = split(at) {
			if holder := v.holder(at); holder != "" && (at == path || !v.folders[holder]) {
				return
			}
		}
		m.made++
		v.put(path, strings.Repeat(fmt.Sprint(m.made, " "), 1+m.made%3))
		m.things[v.files[path]] = true
	})
}

// paths are all things outside of the trash.
func (m *doubtModel) paths(connection string) (all []string) {
	m.files.set(func() {
		v := m.files.servers[connection]
		for _, paths := range []func(func(string) bool){keys(v.files), keys(v.folders)} {
			for path := range paths {
				if path != "" && !isInTrash(path) {
					all = append(all, path)
				}
			}
		}
	})
	slices.Sort(all)
	return all
}

func pick[T any](m *doubtModel, all []T) T { return all[m.random.IntN(len(all))] }

// trashNow returns the entries, the doubts, and the ids of the entries to which each file belongs that is in the trash or
// can get there. If the list has it at its place, that is only one.
func (m *doubtModel) trashNow() (rows []trashRow, all doubts, owners map[*data][]string) {
	err := m.db.Read(m.t.Context(), func(tx *sql.Tx) (err error) {
		if rows, err = list(tx, scanTrash, "SELECT "+trashColumns+" FROM trash ORDER BY n"); err == nil {
			all, err = findDoubts(tx)
		}
		return err
	})
	if err != nil {
		m.t.Fatal(err)
	}
	owners = map[*data][]string{}
	isKnown := map[*data]bool{}
	m.files.set(func() {
		for _, e := range rows {
			for d, isAtItsPlace := range m.filesOf(e, all) {
				if isAtItsPlace {
					owners[d], isKnown[d] = []string{e.id}, true
				} else if !isKnown[d] {
					owners[d] = append(owners[d], e.id)
				}
			}
		}
	})
	return rows, all, owners
}

// filesOf returns the files that belong to an entry, and whether they are where the list has it. What is in another
// trash inside of it has an entry of its own. The caller holds the lock.
func (m *doubtModel) filesOf(e trashRow, all doubts) map[*data]bool {
	files := map[*data]bool{}
	for path, d := range m.server(e.connection).files {
		for i, place := range possiblePlaces(all, e) {
			if within(path, place, true) && operationOn(path, strings.Count(place, "/")+1) == "" {
				files[d] = files[d] || i == 0
			}
		}
	}
	return files
}

// possiblePlaces are the place of an entry, and the others at which it can be if nobody knows.
func possiblePlaces(all doubts, e trashRow) []string {
	places := []string{e.place}
	for i := 0; i < len(places) && len(places) < 50; i++ {
		for _, d := range all {
			for _, move := range [][2]string{{d.source.Path, d.target.Path}, {d.target.Path, d.source.Path}} {
				if d.source.Connection != e.connection || !within(places[i], move[0], true) {
					continue
				}
				if other := rebase(places[i], move[0], move[1]); !slices.Contains(places, other) {
					places = append(places, other)
				}
			}
		}
	}
	return places
}

// look asks for the totals of the trash, and notes what the user can see then.
func (m *doubtModel) look() {
	var which wire.TrashFilter
	if m.random.IntN(2) == 0 {
		which.Connection = new(pick(m, []string{here, there}))
	}
	var all selection
	if err := m.db.Read(m.t.Context(), func(tx *sql.Tx) (err error) { all, err = m.selectTrash(tx, which, nil); return err }); err != nil {
		m.t.Fatal(err)
	}
	m.question = wire.EraseTrash{All: &wire.AllTrash{Seen: all.totals.Seen}}
	if m.random.IntN(2) == 0 { // a client can forget it
		m.question.All.TrashFilter = which
	}
	m.seen = m.shown(all.rows)
	m.note("STEP look at %v: %s", len(m.seen), all.totals.Seen)
}

// shown returns the files of some entries, and of those that the list shows inside of them.
func (m *doubtModel) shown(chosen []trashRow) map[string][]*data {
	rows, _, owners := m.trashNow()
	files := map[string][]*data{}
	for _, e := range rows {
		if slices.ContainsFunc(chosen, func(c trashRow) bool { return c.connection == e.connection && within(e.place, c.place, false) }) {
			files[e.id] = []*data{}
		}
	}
	for d, ids := range owners {
		for _, id := range ids {
			if files[id] != nil {
				files[id] = append(files[id], d)
			}
		}
	}
	return files
}

// wish allows the servers to delete the files of these entries for good, and no others.
func (m *doubtModel) wish(files map[string][]*data) {
	rows, _, owners := m.trashNow()
	isInside := insideOf(rows)
	m.files.set(func() {
		clear(m.files.wished)
		for d := range m.lost { // it goes with whatever is around it
			m.files.wished[d] = true
		}
		for _, e := range rows {
			for d, ids := range owners {
				// It can have come back since. And what is in a folder can change.
				if slices.Contains(ids, e.id) && files[e.id] != nil && (slices.Contains(files[e.id], d) || isInside(e)) {
					m.files.wished[d] = true
				}
			}
		}
	})
}

func (m *doubtModel) step() {
	ctx := m.t.Context()
	what := pick(m, []string{"put", "put", "put", "delete", "delete", "delete", "delete", "move", "rename", "retry", "retry", "retry", "restore", "restore",
		"erase", "erase", "look", "erase all", "erase all", "forget", "remove", "change", "crash", "crash"})
	if rest := time.Until(m.late); rest > 0 {
		what = pick(m, []string{"retry", "restore", "erase", what})
		if !slices.Contains([]string{"retry", "restore", "erase"}, what) {
			// What is deleted out of a folder while the server is still moving that would go along, and nobody would know.
			time.Sleep(rest)
		}
	}
	isLate := false
	storms := []string{"", "", "move", "after move", "after move", "after move", "late"}
	m.files.set(func() {
		m.storm, m.good, m.left, m.err = pick(m, storms), 0, 3+m.random.IntN(6), errBadLuck
		m.files.late = nil
		if m.storm == "" {
			m.left = 0
		}
		if isLate = m.storm == "late"; isLate { // the server has much to do, and nobody can look meanwhile
			m.storm, m.good, m.err = "look", m.random.IntN(3), errTimeout
			m.files.late = func(Move) time.Duration { return serverTakes }
		}
		m.history = append(m.history, fmt.Sprintf("STORM %q, %d times", m.storm, m.left))
	})
	connection := there
	if m.random.IntN(4) == 0 {
		connection = here
	}
	paths := m.paths(connection)
	if m.layer != nil && connection == there && m.random.IntN(2) == 0 {
		connection = "twin"
	}
	entries := m.trash("")
	var some []string
	for range min(len(entries), 1+m.random.IntN(2)) {
		e := pick(m, entries)
		if i := slices.IndexFunc(entries, func(e wire.TrashEntry) bool { return e.Unclear }); i >= 0 && m.random.IntN(3) == 0 {
			e = entries[i]
		}
		some = append(some, e.ID)
	}
	var tr wire.Transfer
	var err error
	switch {
	case what == "put":
		m.put(there, pick(m, []string{"k/a", "k/n", "k/sub/c", "k/sub/n", "m/d", "m/sub/n", "t/k/a", "f"}))
	case what == "delete" && len(paths) > 0:
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(connection, pick(m, paths)), at(connection, pick(m, paths)))})
	case what == "move" && len(paths) > 0:
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(connection, pick(m, paths))), Target: new(at(connection, pick(m, []string{"", "k", "m", "m/sub", "t", "t/k"})))})
	case what == "rename" && len(paths) > 0:
		source := at(connection, pick(m, paths))
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(source), Target: new(above(source)), Name: pick(m, []string{"k", "m", "sub", "n"})})
	case what == "retry" && len(m.ids) > 0:
		id := pick(m, m.ids)
		if m.get(id).Operation == wire.OperationErase {
			m.wish(m.agreed[id]) // that is no new choice
		}
		if m.count(`SELECT count(*) FROM items JOIN transfers ON transfers.n = items.transfer WHERE id = ? AND items.state = 'failed'
			AND NOT EXISTS (SELECT 1 FROM doubts WHERE id = json_extract(items.seen, '$.tried'))`, id) > 0 {
			time.Sleep(time.Until(m.late)) // that is a new move, see above
		}
		tr, err = m.Retry(ctx, id)
	case what == "restore" && len(some) > 0:
		m.wish(nil)
		tr, err = m.RestoreTrash(ctx, some)
	case what == "erase" && len(some) > 0:
		rows, _, _ := m.trashNow()
		files := m.shown(slices.DeleteFunc(rows, func(e trashRow) bool { return !slices.Contains(some, e.id) }))
		m.wish(files)
		if tr, err = m.EraseTrash(ctx, wire.EraseTrash{IDs: some}); err == nil {
			m.agreed[tr.ID] = files
		}
	case what == "look":
		m.look()
	case what == "erase all" && m.seen != nil:
		m.wish(m.seen)
		if tr, err = m.EraseTrash(ctx, m.question); err == nil {
			m.agreed[tr.ID] = m.seen
		}
	case what == "forget":
		m.forget()
	case what == "crash":
		m.crash()
	case what == "remove" && len(m.ids) > 0:
		id := pick(m, m.ids)
		if err = m.Remove(ctx, id); err == nil {
			m.ids = slices.DeleteFunc(m.ids, func(other string) bool { return other == id })
		}
	case what == "change" && len(entries) > 0: // a program goes on writing into something that was deleted
		e := pick(m, entries)
		m.files.set(func() {
			v := m.server(e.Connection)
			if old := v.files[e.Place]; old != nil {
				m.made++
				now := &data{text: strings.Repeat("changed ", m.made), mtime: time.Now()}
				v.files[e.Place], m.things[now] = now, true
				delete(m.things, old)
			}
		})
	}
	m.note("STEP %s: %s %+v to %+v %q %s, %v", what, tr.Operation, tr.Sources, tr.Target, tr.Name, tr.ID, err)
	if err != nil && !slices.Contains([]wire.Code{wire.CodeBadRequest, wire.CodeInUse, wire.CodeChanged, wire.CodeNotFound}, wire.CodeOf(err)) {
		m.t.Error(err)
	}
	if err == nil && tr.ID != "" {
		if m.random.IntN(6) == 0 {
			time.Sleep(time.Duration(m.random.IntN(40)) * time.Second)
			m.note("  crash")
			m.crash()
		}
		m.finishOne(tr.ID)
		if !slices.Contains(m.ids, tr.ID) {
			m.ids = append(m.ids, tr.ID)
		}
	}
	if isLate {
		m.late = time.Now().Add(serverTakes)
	}
	m.check(what)
}

// serverTakes is how long a busy server needs for a move.
const serverTakes = 3 * time.Minute

// finishOne waits until a transfer has ended. If it waits for a folder that is gone, the user gives up.
func (m *doubtModel) finishOne(id string) {
	tr := m.until(id, "at an end", func(t wire.Transfer) bool {
		return t.State == wire.TransferFinished || t.State == wire.TransferCancelled || isWaiting(t) && t.Reason.Code == wire.CodePathNotFound
	})
	if isWaiting(tr) {
		if _, err := m.Cancel(m.t.Context(), id); err != nil {
			m.t.Error(err)
		}
		time.Sleep(longestPause)
	}
	for _, it := range m.items(id, "") {
		if it.Error != nil {
			m.note("  %s: %s, %s", it.Source.Path, it.State, it.Error.Message)
		}
	}
}

// forget takes something off the list that has a problem.
func (m *doubtModel) forget() {
	rows, all, _ := m.trashNow()
	for _, e := range rows {
		if e.problem == nil {
			continue
		}
		if _, err := m.ForgetEntries(m.t.Context(), wire.ForgetTrash{IDs: []string{e.id}}); err != nil {
			m.t.Error(err)
		}
		m.files.set(func() { // and with everything in it
			for path, d := range m.server(e.connection).files {
				if slices.ContainsFunc(possiblePlaces(all, e), func(place string) bool { return within(path, place, true) }) {
					m.lost[d] = true
				}
			}
		})
		m.note("  %s is off the list", e.place)
		return
	}
}

// check looks at every file.
func (m *doubtModel) check(when string) {
	rows, all, owners := m.trashNow()
	for _, e := range rows {
		m.note("  the list has %s at %s, number %d", e.id, e.place, e.n)
	}
	for _, d := range all {
		m.note("  %s is perhaps at %s and not at %s, up to number %d", d.id, d.target.Path, d.source.Path, d.last)
	}
	m.files.set(func() {
		if m.files.broken != nil {
			m.t.Errorf("%s: %q", when, m.files.broken)
		}
		for _, e := range rows {
			_, isThere := m.server(e.connection).entry(e.place)
			m.missing[e.id] = m.missing[e.id] || e.problem != nil && e.problem.Code == wire.CodePathNotFound
			if !isThere && !m.missing[e.id] && len(all.about(e)) == 0 {
				m.t.Errorf("%s: nobody is in doubt about %s, and nothing is there", when, e.place)
			}
		}
		found := map[*data]int{}
		for connection, v := range m.files.servers {
			for path, d := range v.files {
				if found[d]++; isInTrash(path) && owners[d] == nil && !m.lost[d] {
					m.t.Errorf("%s: %s:%s (%q) is in the trash, and no list has it", when, connection, path, d.text)
				}
			}
		}
		for d := range m.things {
			if found[d] != 1 && !m.files.erased[d] {
				m.t.Errorf("%s: %q is at %d places", when, d.text, found[d])
			}
		}
	})
	places := map[wire.Location]bool{}
	for _, e := range rows {
		if places[e.at()] {
			m.t.Errorf("%s: %s has two entries", when, e.place)
		}
		places[e.at()] = true
	}
}

func (m *doubtModel) run() {
	for i := range 4 { // so that there is something of both connections in the trash
		connection := []string{here, there}[i%2]
		m.ids = append(m.ids, m.finish(m.remove(at(connection, pick(m, m.paths(connection)))).ID).ID)
	}
	for range 20 {
		if m.step(); m.t.Failed() {
			return
		}
	}
	m.files.set(func() { m.left, m.files.late = 0, nil })
	time.Sleep(time.Hour)
	// Whoever chooses what is unclear finds out, or reads why that is not possible.
	for range 6 {
		for _, e := range m.trash("") {
			if !e.Unclear {
				continue
			}
			rows, _, _ := m.trashNow()
			m.wish(m.shown(slices.DeleteFunc(rows, func(row trashRow) bool { return row.id != e.ID })))
			tr, err := m.EraseTrash(m.t.Context(), wire.EraseTrash{IDs: []string{e.ID}})
			m.note("STEP find out %s: %s, %v", e.Place, tr.ID, err)
			if wire.CodeOf(err) == wire.CodeNotFound {
				continue // another one has found out
			}
			if err != nil {
				m.t.Fatal(err)
			}
			m.finishOne(tr.ID)
			m.check("find out")
		}
	}
	m.unknown()
}

// unknown makes sure that nobody is in doubt about something that can be told, and that no doubt is left about
// nothing.
func (m *doubtModel) unknown() {
	rows, all, _ := m.trashNow()
	isOpen := func(d doubt) bool {
		_, err := m.files.Look(m.t.Context(), d.source)
		_, other := m.files.Look(m.t.Context(), d.target)
		return (err == nil) == (other == nil) && !d.isApart() && !d.isProven()
	}
	needed := all.connected(func(d doubt) bool {
		return slices.ContainsFunc(rows, func(e trashRow) bool { return len(doubts{d}.about(e)) > 0 })
	})
	for _, d := range all {
		if !needed[d.id] {
			m.t.Errorf("nothing depends on the doubt about %s and %s", d.source.Path, d.target.Path)
		}
	}
	for _, e := range rows {
		needed := all.connected(func(d doubt) bool { return len(doubts{d}.about(e)) > 0 })
		if len(needed) > 0 && !slices.ContainsFunc(all, func(d doubt) bool { return needed[d.id] && isOpen(d) }) {
			m.t.Errorf("nobody finds out about %s, although it can be told", e.place)
		}
	}
}
