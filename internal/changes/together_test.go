package changes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// world is a computer with programs, an engine and its spool, and a server that others use too. The engine or the power can go between any
// two steps. Everything that lasts is in the first part. Each text is written only once, so the content says whose it is.
type world struct {
	*table
	random *rand.Rand
	log    []string

	spool    *testspool.Spool
	server   map[string]string // the content of each path
	foreign  map[string]bool   // what others have saved there
	arrived  map[int64]string  // the versions that have got a name there, and which
	seen     map[string]bool   // what programs here have seen at the server
	step     func()            // of the queue at the server: what it still has to write down, as in its table uploads
	busy     string            // the place of that
	promised map[int64]string  // what a program has been told is safe, by version
	texts    int

	// What only an engine that runs knows.
	open    []*opened
	giveUp  []int64 // versions that the program or the user gives up with this step, also if the engine ends in the middle
	unused  int64   // the numbers that were reserved for a copy that nobody has needed then
	crashes int     // one in so many steps is the last one
}

// opened is an open file.
type opened struct {
	change              int64
	hasWritten, isSaved bool // isSaved: it was closed since its last write
}

type crash struct{}

func newWorld(test *testing.T, seed uint64) *world {
	return &world{
		table: newTable(test), random: rand.New(rand.NewPCG(seed, 5)), spool: testspool.New(), server: map[string]string{}, foreign: map[string]bool{},
		arrived: map[int64]string{}, seen: map[string]bool{}, promised: map[int64]string{}, crashes: 50,
	}
}

func (w *world) note(format string, args ...any) { w.log = append(w.log, fmt.Sprintf(format, args...)) }

func (w *world) fail(format string, args ...any) {
	w.Helper()
	w.Fatalf("%s\n%s", fmt.Sprintf(format, args...), strings.Join(w.log, "\n"))
}

// passes is a moment in which the engine can end.
func (w *world) passes() {
	if w.crashes > 0 && w.random.IntN(w.crashes) == 0 {
		panic(crash{})
	}
}

func (w *world) tx(f func(tx *sql.Tx) error) error {
	w.passes()
	err := w.db.Write(context.Background(), f)
	w.passes()
	return err
}

func (w *world) must(f func(tx *sql.Tx) error) {
	w.Helper()
	if err := w.tx(f); err != nil {
		w.fail("%v", err)
	}
}

func (w *world) rare(one int) bool { return w.random.IntN(one) == 0 }

func (w *world) text() string {
	w.texts++
	return fmt.Sprintf("<%d>", w.texts)
}

// deletes takes files away that have no row any more.
func (w *world) deletes(gone []int64) {
	w.Helper()
	for _, n := range gone {
		_, isPromised := w.promised[n]
		_, hasArrived := w.arrived[n]
		if isPromised && !hasArrived && !slices.Contains(w.giveUp, n) {
			w.fail("version %d goes, and nobody has given it up", n)
		}
		delete(w.promised, n)
		w.passes()
		if err := w.spool.Delete(n); err != nil {
			w.fail("%v", err)
		}
	}
}

func (w *world) change(n int64) (c Change, ok bool) {
	err := w.tx(func(tx *sql.Tx) (err error) { c, err = Get(tx, n); return err })
	return c, err == nil
}

func (w *world) at(path string) (c Change, ok bool) {
	w.must(func(tx *sql.Tx) (err error) { c, ok, err = At(tx, place(path)); return err })
	return c, ok
}

func (w *world) rows() (all []Change) {
	w.must(func(tx *sql.Tx) (err error) { all, err = All(tx); return err })
	return all
}

// base is what the server has at a path, as a program that looks now knows it.
func (w *world) base(tx *sql.Tx, path string) (*Base, error) {
	text, ok := w.server[path]
	if !ok {
		return nil, nil
	}
	w.seen[text] = true
	folder, name := split(path)
	ours, err := SentIn(tx, place(folder), false)
	if f, ok := ours[name]; ok && f.Base.SHA256 == text {
		return &f.Base, err
	}
	return &Base{Size: int64(len(text)), SHA256: text}, err
}

// opens is a program that opens a file to write.
func (w *world) opens(path string, empty bool) {
	c, ok := w.at(path)
	if !ok {
		w.must(func(tx *sql.Tx) error {
			base, err := w.base(tx, path)
			if err != nil {
				return err
			}
			c, err = Begin(tx, New{Volume: "v_1", At: place(path), File: fmt.Sprint("f", w.texts), Base: base, IsKept: strings.HasPrefix(path, "~$"),
				Fetch: base != nil && !empty, Empty: empty})
			return err
		})
		for _, n := range []int64{c.Fetched, c.Next} {
			if n == 0 {
				continue
			}
			f, err := w.spool.Make(n)
			if err != nil {
				w.fail("%v", err)
			}
			w.passes()
			if n == c.Fetched {
				_, _ = f.WriteAt([]byte(w.server[path]), 0)
				w.passes()
			}
			f.Close()
		}
	}
	h := &opened{change: c.N, hasWritten: !ok && empty}
	w.open = append(w.open, h)
	w.note("open %d for %d at %s, empty %v", len(w.open), c.N, path, empty)
	if ok && empty {
		w.writes(h, true)
	}
}

func (w *world) others(h *opened, is func(*opened) bool) bool {
	return slices.ContainsFunc(w.open, func(other *opened) bool { return other != h && other.change == h.change && is(other) })
}

func (w *world) content(n int64) string {
	f, err := w.spool.Open(n)
	if err != nil {
		w.fail("version %d: %v", n, err)
	}
	defer f.Close()
	text := make([]byte, f.Size())
	if n, err := f.ReadAt(text, 0); n < len(text) {
		w.fail("%v", err)
	}
	return string(text)
}

func (w *world) versionNow(n int64) Version {
	text := w.content(n)
	return Version{N: n, Size: int64(len(text)), MTime: w.now, ClosedAt: &w.now}
}

// writes appends to a file, or empties it. The rules are those of the design for the core.
func (w *world) writes(h *opened, empty bool) {
	c, ok := w.change(h.change)
	if !ok {
		w.fail("change %d is gone, and somebody has it open", h.change)
	}
	isBeside := c.Next != 0 && !h.hasWritten && !w.others(h, func(other *opened) bool { return other.hasWritten && !other.isSaved })
	switch {
	case c.Next == 0 || isBeside:
		how := Beginning{Empty: empty}
		if isBeside {
			w.giveUp = []int64{c.Whole}
			how.Closed = new(w.versionNow(c.Next))
			for _, other := range w.open {
				if other.change == h.change {
					other.hasWritten = false // what it has written is whole
				}
			}
		}
		var b Begun
		w.must(func(tx *sql.Tx) (err error) {
			if !empty && c.Whole == 0 && c.Next == 0 && w.rare(2) {
				if _, isThere := w.server[c.At.Path]; isThere && c.Base != nil { // it has read it through the same open file
					how.Rebase = c.Base
				}
			}
			b, err = Next(tx, c.N, how, w.now)
			return err
		})
		w.note("version %d of %d after %d, whole %d, closed %v", b.Version, c.N, b.From, c.Whole, isBeside)
		var err error
		if w.rare(12) {
			err = errors.New("no room")
		} else if b.From == 0 {
			_, err = w.spool.Make(b.Version)
		} else if b.From != b.Version {
			_, err = w.spool.Copy(context.Background(), b.Version, b.From)
		}
		w.deletes(b.Gone)
		if err != nil {
			var gone []int64
			w.must(func(tx *sql.Tx) (err error) { gone, err = NotBegun(tx, c.N, b.Version); return err })
			w.deletes(gone)
			w.note("which has not begun")
			return
		}
		c.Next = b.Version
	default:
		w.must(func(tx *sql.Tx) error { return Written(tx, c.N) })
	}
	if _, hasArrived := w.arrived[c.Next]; hasArrived {
		w.fail("version %d is at the server, and is written to again", c.Next)
	}
	h.hasWritten, h.isSaved = true, false
	if empty {
		return // Truncate for a version that is being written would only take away what its own program has not closed
	}
	f, err := w.spool.Open(c.Next)
	if err != nil {
		w.fail("%v", err)
	}
	defer f.Close()
	_, _ = f.Append([]byte(w.text()))
	w.passes()
	if w.rare(15) {
		w.breaks(c.N, wire.ChangeIncomplete)
	}
}

// breaks is a write that has failed, or the kernel that has gone away.
func (w *world) breaks(change int64, as wire.ChangeState) {
	c, ok := w.change(change)
	if !ok {
		w.fail("change %d is gone, and somebody has it open", change)
	}
	if c.State == wire.ChangeKept {
		delete(w.promised, c.Next)
	}
	if f, err := w.spool.Open(c.Next); err == nil { // it is in the list for people, so it should last
		_ = f.Sync()
		f.Close()
	}
	var left Change
	var gone []int64
	w.must(func(tx *sql.Tx) (err error) { left, gone, err = Broken(tx, change, as, nil, w.now); return err })
	w.open = slices.DeleteFunc(w.open, func(h *opened) bool { return h.change == change })
	w.note("%d breaks, and %d is left", change, left.N)
	w.deletes(gone)
	w.leaves(change)
}

func (w *world) leaves(change int64) {
	var gone []int64
	w.must(func(tx *sql.Tx) (err error) { gone, err = Left(tx, change); return err })
	w.deletes(gone)
}

// closes is one close of a program, and isLast says that the kernel lets go of the file.
func (w *world) closes(h *opened, isLast bool) {
	c, ok := w.change(h.change)
	if !ok {
		w.fail("change %d is gone, and somebody has it open", h.change)
	}
	if h.hasWritten && c.Next != 0 {
		f, err := w.spool.Open(c.Next)
		if err != nil {
			w.fail("%v", err)
		}
		if err := f.Sync(); err != nil {
			w.fail("%v", err)
		}
		f.Close()
		v := w.versionNow(c.Next)
		w.must(func(tx *sql.Tx) error { return Closed(tx, c.N, v) })
		h.isSaved, w.promised[v.N] = true, w.content(v.N)
		w.note("close %d of %d: %s", v.N, c.N, w.promised[v.N])
		if isLast && !w.others(h, func(other *opened) bool { return other.hasWritten }) {
			var gone []int64
			w.giveUp = []int64{c.Whole}
			w.must(func(tx *sql.Tx) (err error) { gone, err = Whole(tx, c.N, v, w.now); return err })
			w.note("which is whole")
			w.deletes(gone)
		}
	}
	if !isLast {
		return
	}
	w.open = slices.DeleteFunc(w.open, func(other *opened) bool { return other == h })
	if !w.others(h, func(*opened) bool { return true }) {
		w.leaves(h.change)
	}
}

// upload is a row of the table uploads.
type upload struct{ item, change, version int64 }

func (w *world) uploading() (all []upload) {
	w.must(func(tx *sql.Tx) (err error) {
		all, err = list(tx, func(row scanner) (u upload, err error) { return u, row.Scan(&u.item, &u.change, &u.version) },
			"SELECT items.n, items.change, uploads.version FROM uploads JOIN items ON items.n = uploads.item ORDER BY items.n")
		return err
	})
	return all
}

// sends is one step of the queue: it takes what is due, begins an upload, or ends one.
func (w *world) sends() {
	if all := w.uploading(); len(all) > 0 {
		w.ends(all[w.random.IntN(len(all))])
		return
	}
	w.must(func(tx *sql.Tx) error {
		some, _, err := Due(tx, w.now)
		some = slices.DeleteFunc(some, w.waits)
		if err != nil || len(some) == 0 {
			return err
		}
		c := some[w.random.IntN(len(some))]
		if ok, err := Take(tx, c.N, c.Whole, w.now); err != nil || !ok {
			return errors.Join(err, fmt.Errorf("change %d is due and cannot be taken", c.N))
		}
		return exec(tx, `INSERT INTO items (transfer, kind, source_connection, source_path, target_path, state, size, change) VALUES (1, 'file', 'spool', '', '', 'queued', 1, ?)`, c.N)
	})
	w.must(func(tx *sql.Tx) error {
		some, err := list(tx, func(row scanner) (u upload, err error) { return u, row.Scan(&u.item, &u.change) },
			"SELECT n, change FROM items WHERE state = 'queued' AND how = 'copy' ORDER BY n")
		if err != nil || len(some) == 0 {
			return err
		}
		u := some[w.random.IntN(len(some))]
		c, err := Get(tx, u.change)
		if err != nil || w.waits(c) {
			return err
		}
		if c.Whole == 0 || c.State != wire.ChangeQueued {
			return fmt.Errorf("the item of change %d has nothing to send: %+v", c.N, c)
		}
		w.note("send %d of %d", c.Whole, c.N)
		return errors.Join(exec(tx, "UPDATE items SET state = 'copying' WHERE n = ?", u.item),
			exec(tx, `INSERT INTO uploads (id, transfer, item, source_connection, source_path, target_connection, target_path, target_key, version)
				VALUES (?, 1, ?, 'spool', '', 'c_1', ?, ?, ?)`, fmt.Sprint(u.item), u.item, fmt.Sprint(u.item), fmt.Sprint(u.item), c.Whole))
	})
}

// waits reports whether another step of the queue works at the place of a change, as Steps.Busy does it.
func (w *world) waits(c Change) bool { return w.step != nil && c.At.Path == w.busy }

// ends gives an upload its name at the server, or finds out that it has it already.
func (w *world) ends(u upload) {
	path, hasArrived := w.arrived[u.version]
	if !hasArrived {
		if w.rare(6) {
			w.over(u, "failed", func(tx *sql.Tx) ([]int64, error) {
				return Failed(tx, u.change, u.version, &wire.ErrorPayload{Code: wire.CodeRemoteDenied})
			})
			w.note("the server refuses %d", u.version)
			return
		}
		for number := 1; ; number++ {
			c, ok := w.change(u.change)
			if !ok {
				w.fail("change %d is being sent, and is gone", u.change)
			}
			path = c.At.Path
			if w.mayReplace(c) {
				break
			}
			to := place(ConflictName(path, w.now, number))
			err := w.tx(func(tx *sql.Tx) error { return Diverted(tx, c.N, to, nil) })
			if err != nil && wire.CodeOf(err) != wire.CodeExists {
				w.fail("%v", err)
			}
			w.note("%d goes to %s: %v", c.N, to.Path, err)
		}
		text := w.content(u.version)
		if !strings.HasPrefix(text, w.promised[u.version]) {
			w.fail("version %d is sent as %s, and a program has closed it with %s", u.version, text, w.promised[u.version])
		}
		w.arrived[u.version], w.server[path] = path, text
		w.note("%d is at the server as %s", u.version, path)
		w.passes()
	}
	is := Base{Size: int64(len(w.content(u.version))), SHA256: w.content(u.version)}
	w.over(u, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, u.change, u.version, is, w.now) })
	w.note("%d of %d was sent", u.version, u.change)
	if !slices.ContainsFunc(w.open, func(h *opened) bool { return h.change == u.change }) {
		w.leaves(u.change)
	}
}

// mayReplace compares what the server has with the base.
func (w *world) mayReplace(c Change) bool {
	text, isThere := w.server[c.At.Path]
	if !isThere {
		return true
	}
	if c.Base == nil {
		return false
	}
	base := *c.Base
	if base.Version != 0 {
		w.must(func(tx *sql.Tx) error {
			f, ok, err := SentAs(tx, base.Version)
			if ok {
				base = f.Base
			}
			if errors.Is(err, ErrSending) {
				return nil
			}
			return err
		})
	}
	if base.SHA256 != text {
		return false
	}
	if w.foreign[text] && !w.seen[text] {
		w.fail("change %d replaces %s, which nobody here has seen", c.N, text)
	}
	return true
}

func (w *world) over(u upload, state string, do func(tx *sql.Tx) ([]int64, error)) {
	var gone []int64
	w.must(func(tx *sql.Tx) (err error) {
		if err := errors.Join(exec(tx, "DELETE FROM uploads WHERE item = ?", u.item), exec(tx, "UPDATE items SET state = ? WHERE n = ?", state, u.item)); err != nil {
			return err
		}
		gone, err = do(tx)
		return err
	})
	w.deletes(gone)
}

// stops is Steps.Stop.
func (w *world) stops(change int64) {
	for _, u := range w.uploading() {
		if u.change != change {
			continue
		}
		if _, hasArrived := w.arrived[u.version]; hasArrived {
			w.ends(u)
			continue
		}
		w.over(u, "failed", func(tx *sql.Tx) ([]int64, error) {
			if err := errors.Join(exec(tx, "DELETE FROM items WHERE n = ?", u.item), Stopped(tx, change, w.now)); err != nil {
				return nil, err
			}
			return Discarded(tx, u.version)
		})
		w.note("the sending of %d is stopped", change)
	}
}

// gives says that a change goes: what has waited can come back, and the rest is given up.
func (w *world) gives(c Change) {
	w.giveUp = append(w.giveUp, c.Next)
	if age := w.now.Sub(c.Since); c.State == wire.ChangeKept || c.State == wire.ChangeSettling && age >= 0 && age < Settle {
		w.giveUp = append(w.giveUp, c.Whole)
	}
}

// renames is a program that gives a file another name.
func (w *world) renames(from, to string) {
	c, ok := w.at(from)
	_, isThere := w.server[from]
	switch {
	case from == to || !ok && !isThere || strings.HasPrefix(to, "~$"):
		return
	case !isThere && c.Base == nil:
		other, _ := w.at(to)
		w.gives(other)
		var gone []int64
		try := func() error {
			return w.tx(func(tx *sql.Tx) error {
				base, err := w.base(tx, to)
				if err == nil {
					gone, err = Rename(tx, c.N, New{At: place(to), Base: base, IsKept: strings.HasPrefix(to, "~$")}, w.now)
				}
				return err
			})
		}
		err := try()
		if errors.Is(err, ErrSending) {
			w.stops(c.N)
			w.stops(other.N)
			err = try()
		}
		w.note("rename %d from %s to %s: %v", c.N, from, to, err)
		switch {
		case err == nil:
			w.open = slices.DeleteFunc(w.open, func(h *opened) bool { return h.change == other.N }) // that file has no name any more
			w.deletes(gone)
		case errors.Is(err, ErrSeen), wire.CodeOf(err) == wire.CodeNotFound: // it was sent meanwhile
		default:
			w.fail("%v", err)
		}
	default:
		_, isTaken := w.server[to]
		if _, hasChange := w.at(to); isTaken || hasChange || !isThere {
			return // "File exists", or something that only a look can answer
		}
		w.atServer(from, func() {
			w.server[to] = w.server[from]
			delete(w.server, from)
			for n, path := range w.arrived {
				if path == from {
					w.arrived[n] = to
				}
			}
			w.note("rename %s to %s at the server", from, to)
		}, func(tx *sql.Tx, last int64) ([]int64, error) {
			return nil, Moved(tx, place(from), place(to), false, last, w.now)
		})
	}
}

// removes is a program that deletes a file.
func (w *world) removes(path string) {
	c, ok := w.at(path)
	if _, isThere := w.server[path]; isThere {
		w.atServer(path, func() {
			delete(w.server, path)
			w.note("delete %s at the server", path)
		}, func(tx *sql.Tx, last int64) ([]int64, error) {
			return Removed(tx, place(path), false, last, 7, w.now)
		})
		return
	}
	if !ok {
		return
	}
	w.stops(c.N)
	c, _ = w.change(c.N)
	w.gives(c)
	var gone []int64
	err := w.tx(func(tx *sql.Tx) (err error) { gone, _, err = Remove(tx, c.N, 0, w.now); return err })
	w.note("delete %d: %v", c.N, err)
	if err != nil {
		if wire.CodeOf(err) != wire.CodeNotFound { // it was just sent
			w.fail("%v", err)
		}
		return
	}
	w.open = slices.DeleteFunc(w.open, func(h *opened) bool { return h.change == c.N })
	w.deletes(gone)
}

// atServer is a step of the queue that changes something at the server and then follows with the tables. The engine can end in between: then
// the next one goes on, because the queue has written down what it does.
func (w *world) atServer(path string, do func(), follow func(tx *sql.Tx, last int64) ([]int64, error)) {
	var last int64
	var changes []Change
	w.must(func(tx *sql.Tx) (err error) {
		if last, err = Last(tx); err == nil {
			changes, err = Below(tx, place(path), false)
		}
		return err
	})
	for _, c := range changes {
		w.stops(c.N)
	}
	w.step = func() {
		var gone []int64
		for _, c := range w.rows() {
			if c.HasPlace() && c.At.Path == path && c.Newest() <= last {
				w.gives(c)
			}
		}
		w.must(func(tx *sql.Tx) (err error) { gone, err = follow(tx, last); return err })
		w.step = nil
		alive := map[int64]bool{}
		for _, c := range w.rows() {
			alive[c.N] = c.HasPlace()
		}
		w.open = slices.DeleteFunc(w.open, func(h *opened) bool { return !alive[h.change] })
		w.deletes(gone)
	}
	w.busy = path
	do()
	w.passes()
	if w.rare(4) { // the answer comes late, and programs go on
		return
	}
	w.step()
}

// people do something with a change from the list.
func (w *world) people(c Change) {
	var gone []int64
	var err error
	what := []string{"retry", "give up", "hurry", "copy", "time", "expire", "make room", "stop", "leave"}[w.random.IntN(9)]
	switch what {
	case "retry":
		if c.IsLost() { // which only fails once more
			return
		}
		err = w.tx(func(tx *sql.Tx) error { return Retry(tx, c.N, nil, false, w.rare(2), w.now) })
	case "give up":
		if !w.rare(4) {
			return
		}
		w.giveUp = []int64{c.Whole}
		err = w.tx(func(tx *sql.Tx) (err error) { gone, err = GiveUp(tx, c.N, c.Whole); return err })
		if err == nil {
			w.open = slices.DeleteFunc(w.open, func(h *opened) bool { return h.change == c.N })
		}
	case "hurry":
		err = w.tx(func(tx *sql.Tx) error { return Hurry(tx, c.N) })
	case "copy": // of what a program never closes
		if c.Next == 0 {
			return
		}
		var n int64
		w.must(func(tx *sql.Tx) (err error) { n, err = Reserve(tx); return err })
		f, copyErr := w.spool.Copy(context.Background(), n, c.Next)
		if copyErr != nil {
			w.fail("%v", copyErr)
		}
		if err := f.Sync(); err != nil {
			w.fail("%v", err)
		}
		if err = w.tx(func(tx *sql.Tx) error { return Copied(tx, c.N, w.versionNow(n), w.now) }); err != nil {
			gone, w.unused = []int64{n}, w.unused+1
		} else {
			w.promised[n] = w.content(n)
		}
	case "stop": // and then the program has not done what it wanted
		w.stops(c.N)
	case "leave": // the core has decided that before another program has begun to write
		if c.Next == 0 {
			return
		}
		w.leaves(c.N)
	case "time":
		err = w.tx(func(tx *sql.Tx) error { return SetTime(tx, c.N, w.now) })
	default:
		for _, c := range w.rows() {
			if c.State == wire.ChangeDeleted {
				w.giveUp = append(w.giveUp, c.Whole)
			}
		}
		err = w.tx(func(tx *sql.Tx) (err error) {
			if what == "expire" {
				gone, err = Expired(tx, w.now.Add(-20*time.Second))
			} else {
				gone, err = Oldest(tx, 1, func(int64) int64 { return 1 })
			}
			return err
		})
	}
	w.note("%s %d: %v", what, c.N, err)
	switch wire.CodeOf(err) {
	case wire.CodeBadRequest, wire.CodeExists, wire.CodeInUse, wire.CodeChanged, wire.CodeNotFound:
	default:
		if err != nil && !errors.Is(err, ErrSending) {
			w.fail("%v", err)
		}
	}
	w.deletes(gone)
}

// ending runs something that a crash can end, and then the next engine.
func (w *world) ending(do func()) {
	defer func() {
		switch what := recover(); what.(type) {
		case nil:
		case crash:
			w.starts(w.rare(2))
		default:
			panic(what)
		}
	}()
	do()
}

// starts is a new engine, which can end too before it has done everything.
func (w *world) starts(hasNoPower bool) {
	w.note("the engine ends, no power: %v", hasNoPower)
	w.open, w.unused = nil, 0
	w.spool.Crash(hasNoPower)
	was := w.crashes
	w.crashes = 0
	for _, c := range w.rows() {
		if c.State == wire.ChangeKept { // what is not whole of such a name is of no use
			delete(w.promised, c.Next)
		}
	}
	w.crashes = was
	w.ending(func() {
		var rows []int64
		var last int64
		isOpen, isCutOff := map[int64]bool{}, map[int64]bool{}
		opens := func() {
			clear(isOpen)
			for _, c := range w.rows() {
				isOpen[c.Next] = true
				isCutOff[c.Whole] = !c.HasPlace() && c.State != wire.ChangeDeleted
			}
		}
		if opens(); w.rare(4) { // the disk with the spool is missing at one start, and there again at the next one
			w.note("the disk with the spool is missing")
			w.must(func(tx *sql.Tx) error {
				if _, _, err := Recover(tx, func(n int64) (int64, time.Time, bool) { return -1, time.Time{}, isOpen[n] }, w.now); err != nil {
					return err
				}
				// The queue finds nothing to send there, and gives these items up.
				return exec(tx, "DELETE FROM items WHERE state = 'queued' AND how = 'copy' AND n NOT IN (SELECT item FROM uploads) AND change NOT IN (SELECT n FROM changes WHERE state = 'queued')")
			})
			opens()
		}
		w.must(func(tx *sql.Tx) (err error) {
			rows, last, err = Recover(tx, func(n int64) (int64, time.Time, bool) {
				f, err := w.spool.Open(n)
				if err != nil {
					return 0, time.Time{}, false
				}
				defer f.Close()
				if (isOpen[n] || isCutOff[n]) && f.Sync() != nil {
					w.fail("version %d cannot be synced", n)
				}
				return f.Size(), f.Time(), true
			}, w.now)
			return err
		})
		if aside, err := w.spool.Tidy(rows, last); aside != "" || err != nil {
			w.fail("the spool has a number above %d: %v", last, err)
		}
		// The queue: what has begun is finished by a look, or goes back.
		w.must(func(tx *sql.Tx) error { return exec(tx, "UPDATE items SET state = 'queued' WHERE state = 'copying'") })
		for _, u := range w.uploading() {
			if _, hasArrived := w.arrived[u.version]; hasArrived {
				w.ends(u)
				continue
			}
			var gone []int64
			w.must(func(tx *sql.Tx) error {
				c, err := Get(tx, u.change)
				if err != nil {
					return err
				}
				err = exec(tx, "DELETE FROM uploads WHERE item = ?", u.item)
				if err == nil && c.State != wire.ChangeQueued {
					err = exec(tx, "DELETE FROM items WHERE n = ?", u.item)
				}
				if err == nil {
					gone, err = Discarded(tx, u.version)
				}
				return err
			})
			w.deletes(gone)
		}
		if w.step != nil {
			w.step()
		}
	})
}

// check asks after each step: is everything that was promised at the server, or in a row with its content?
func (w *world) check() {
	was := w.crashes
	w.crashes = 0
	defer func() { w.crashes = was }()
	files := w.spool.Files()
	named, missing := map[int64]bool{}, int64(0)
	for _, c := range w.rows() {
		for _, n := range []int64{c.Fetched, c.Whole, c.Next} {
			// What nobody has closed can be gone with the power, and as long as its disk was missing, nobody could know that.
			if _, ok := files[n]; n != 0 && !ok && c.IsLost() && w.promised[n] == "" {
				missing++
			} else if n != 0 && !ok {
				w.fail("change %d needs version %d, and its file is gone", c.N, n)
			}
			named[n] = n != 0
		}
	}
	for _, n := range w.giveUp {
		if !named[n] {
			delete(w.promised, n)
		}
	}
	w.giveUp = nil
	for n, text := range w.promised {
		if _, hasArrived := w.arrived[n]; !hasArrived && !(named[n] && strings.HasPrefix(files[n], text)) {
			w.fail("version %d with %s was closed and is lost; the spool has %q", n, text, files[n])
		}
	}
	for _, u := range w.uploading() {
		named[u.version] = true
	}
	for n := range files {
		if !named[n] {
			w.fail("nobody needs version %d, and it is still there", n)
		}
	}
	if versions := w.count("SELECT count(*) FROM versions"); versions != int64(len(files))+w.unused+missing {
		w.fail("the table has %d versions, and the spool %v", versions, slices.Collect(maps.Keys(files)))
	}
}

func (w *world) acts() {
	paths := []string{"a", "b", "d/a", "d/b", "~$a"}
	path := paths[w.random.IntN(len(paths))]
	some := func(do func(h *opened)) {
		if len(w.open) > 0 {
			do(w.open[w.random.IntN(len(w.open))])
		}
	}
	switch what := w.random.IntN(20); {
	case what < 4:
		if len(w.open) < 5 {
			w.opens(path, w.rare(2))
		}
	case what < 8:
		some(func(h *opened) { w.writes(h, w.rare(4)) })
	case what < 10:
		some(func(h *opened) { w.closes(h, false) })
	case what < 13:
		some(func(h *opened) { w.closes(h, true) })
	case what < 16:
		w.sends()
	case what == 16:
		if w.step != nil {
			w.step()
		} else if w.rare(2) {
			w.renames(path, paths[w.random.IntN(len(paths))])
		} else {
			w.removes(path)
		}
	case what == 17:
		if all := w.rows(); len(all) > 0 {
			w.people(all[w.random.IntN(len(all))])
		}
	case what == 18: // somebody else saves
		w.server[path] = "somebody" + w.text()
		w.foreign[w.server[path]] = true
		w.note("%s has %s", path, w.server[path])
	default:
		some(func(h *opened) {
			if w.rare(6) {
				w.breaks(h.change, wire.ChangeInterrupted)
			}
		})
	}
}

// The core, the queue and the user work with the same rows, the server changes by itself, and the engine and the power go between any two
// steps of all of them. The clock jumps too, and the disk with the spool can be missing at a start. Every version that a program has closed is at
// the server, or in a row with all of its content, or was given up by a program or by the user. And no version of somebody else is replaced
// that nobody here has seen.
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestTogether(t *testing.T) {
	seeds, first := 24, 0
	if testing.Short() {
		seeds = 8
	}
	for name, number := range map[string]*int{"FILEBRIDGE_MODEL_RUNS": &seeds, "FILEBRIDGE_MODEL_FIRST": &first} {
		if text := os.Getenv(name); text != "" {
			var err error
			if *number, err = strconv.Atoi(text); err != nil {
				t.Fatal(err)
			}
		}
	}
	for seed := range seeds {
		seed += first
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, uint64(seed))
			for range 150 {
				w.now = w.now.Add(time.Duration(w.random.IntN(1200)) * time.Millisecond)
				if w.rare(100) { // the clock of the computer is set
					w.now = w.now.Add([]time.Duration{-24 * time.Hour, 24 * time.Hour}[w.random.IntN(2)])
					w.note("it is %v", w.now)
				}
				w.ending(w.acts)
				w.check()
			}
			// Then it is quiet, and everything that waits gets to the server.
			w.crashes = 0
			for len(w.open) > 0 {
				w.closes(w.open[0], true)
				w.check()
			}
			if w.step != nil {
				w.step()
			}
			for isQuiet := false; !isQuiet; {
				w.now = w.now.Add(Longest)
				w.sends()
				isQuiet = w.count("SELECT count(*) FROM uploads") == 0 && w.count("SELECT count(*) FROM items WHERE state = 'queued'") == 0
				w.must(func(tx *sql.Tx) error {
					some, next, err := Due(tx, w.now)
					isQuiet = isQuiet && len(some) == 0 && next.IsZero()
					return err
				})
			}
			w.check()
			for _, c := range w.rows() {
				if c.HasPlace() && c.State != wire.ChangeFailed && c.State != wire.ChangeKept {
					w.fail("change %d is %s, and nobody sends it", c.N, c.State)
				}
			}
		})
	}
}
