package queue

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// pageSize is the number of items in one page.
const pageSize = 500

// Service is the queue. It works from Open to Close.
type Service struct {
	db    *state.DB
	files Files
	log   *slog.Logger

	ctx     context.Context // ends with Close
	stop    context.CancelFunc
	working sync.WaitGroup
	wake    chan struct{} // wakes the scheduler; has room for one

	mu      sync.Mutex
	runs    map[*run]bool
	gates   map[string]*gate  // only the closed ones
	names   map[string]Names  // what the targets have said, by connection
	memory  map[int64]*memory // by the number of the transfer
	stale   map[int64]int     // how often in a row a step for an item could not begin
	readers []*reader
	served  uint64 // counts the files that were started
	// answered has the connections that have worked since the engine was started.
	answered map[string]bool
	// rechecks counts how often the user has done something that can open a gate. rechecked has its
	// value when that was last done for a gate, and trusted when a server key was last approved.
	rechecks  uint64
	rechecked map[string]uint64
	trusted   uint64
}

// memory is what the queue knows about a transfer without writing it down.
type memory struct {
	id      string
	waiting *wire.ErrorPayload // why nothing happens
	// retry is retryText as clients see it, see retryFor.
	retry     *wire.ErrorPayload
	retryText string
	target    bool    // whether the target folder has been seen since the last folder was read
	top       *folder // the names in the target folder, while the planner needs them
	chosen    *chosen // what the user has chosen, just as long
	nearby    *nearby // the names in a folder of the target, after one was taken
	served    uint64  // when its last file was started
	meter     meter
}

// Open goes on with everything that the database holds. An interrupted step is not special:
// the state of its item says what comes next.
func Open(db *state.DB, files Files, logger *slog.Logger) (*Service, error) {
	ctx, stop := context.WithCancel(context.Background())
	s := &Service{
		db: db, files: files, log: logger, ctx: ctx, stop: stop,
		wake: make(chan struct{}, 1),
		runs: map[*run]bool{}, gates: map[string]*gate{}, names: map[string]Names{}, memory: map[int64]*memory{},
		stale: map[int64]int{}, answered: map[string]bool{}, rechecked: map[string]uint64{},
	}
	// After two crashes in the same step it may be the step that ends the engine. Then it has
	// to wait, for longer each time, so that the engine can be used and the rest goes on.
	const pause = `not_before = iif(starts < 2, 0, ? + min(? << min(starts - 2, 16), ?))`
	pauses := []any{time.Now().UnixMilli(), firstPause.Milliseconds(), longestPause.Milliseconds()}
	err := db.Write(ctx, func(tx *sql.Tx) error {
		return exec(tx,
			sqlf(`UPDATE items SET state = iif(state = 'copying', 'queued', state), `+pause+`
				WHERE state = 'copying' OR starts > 0 OR not_before > 0`, pauses...),
			sqlf(`UPDATE uploads SET `+pause, pauses...))
	})
	if err != nil {
		stop()
		return nil, fmt.Errorf("cannot open the list of transfers: %w", err)
	}
	s.working.Go(s.schedule)
	return s, nil
}

// Close stops all work and waits until it has ended, but not longer than ctx. Files that
// were being copied begin again with the next Open.
func (s *Service) Close(ctx context.Context) error {
	s.stop()
	ended := make(chan struct{})
	go func() {
		s.working.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return errors.New("some transfers did not stop in time")
	}
}

// nudge makes the scheduler look for work.
func (s *Service) nudge() { poke(s.wake) }

// Create adds a transfer. Whether its sources and its target exist turns out later, because
// a connection can be offline now.
func (s *Service) Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error) {
	if err := check(&n); err != nil {
		return wire.Transfer{}, err
	}
	id := "t_" + strings.ToLower(rand.Text()[:12])
	var connections []string
	var chosen []wire.Location
	for _, source := range n.Sources {
		chosen = append(chosen, source.Location)
		connections = appendNew(connections, source.Connection)
	}
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var number int64
		err := tx.QueryRow(`INSERT INTO transfers (id, connections, target_connection, target_path, on_conflict, state, created_at)
			VALUES (?, ?, ?, ?, ?, 'active', ?) RETURNING n`,
			id, packJSON(connections), n.Target.Connection, n.Target.Path, n.OnConflict, time.Now().UnixMilli()).Scan(&number)
		if err == nil {
			err = exec(tx, sqlf("INSERT INTO sources (transfer, list) VALUES (?, ?)", number, packJSON(chosen)))
		}
		if err != nil {
			return err
		}
		for _, source := range n.Sources {
			target := n.Target.Path
			if _, name := split(source.Path); name != "" {
				target = join(target, name) // the planner decides whether it stays so
			}
			err := exec(tx, sqlf(`INSERT INTO items (transfer, kind, source_connection, source_path, target_path, state)
				VALUES (?, '', ?, ?, ?, 'scan')`, number, source.Connection, source.Path, target))
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return wire.Transfer{}, err
	}
	s.changed(id)
	// The user expects a try now, also if the last one has failed.
	s.mu.Lock()
	s.recheck(withStore(append(connections, n.Target.Connection))...)
	s.mu.Unlock()
	return s.Get(ctx, id)
}

// check refuses what can never work, and fills in the default.
func check(n *wire.NewTransfer) error {
	refuse := func(field, format string, args ...any) error {
		return wire.Errorf(wire.CodeBadRequest, format, args...).WithField(field)
	}
	if n.Operation != "" && n.Operation != wire.OperationCopy {
		return refuse("operation", "this version can only copy")
	}
	switch n.OnConflict {
	case "":
		n.OnConflict = wire.KeepBoth
	case wire.KeepBoth, wire.Skip:
	default:
		return refuse("on_conflict", "on_conflict must be %s or %s", wire.KeepBoth, wire.Skip)
	}
	if len(n.Sources) == 0 {
		return refuse("sources", "a transfer needs at least one source")
	}
	usable := func(at wire.Location) bool {
		return at.Connection != "" && !strings.HasPrefix(at.Path, "/") && !strings.HasSuffix(at.Path, "/")
	}
	if n.Target == nil || !usable(*n.Target) {
		return refuse("target", "the target needs a connection, and a path that neither begins nor ends with /")
	}
	var sources []wire.Source
	seen := map[wire.Location]bool{}
	for _, source := range n.Sources {
		if !usable(source.Location) {
			return refuse("sources", "a source needs a connection, and a path that neither begins nor ends with /")
		}
		// The planner asks again with the rules of the target for names.
		if source.Connection == n.Target.Connection && within(n.Target.Path, source.Path, false) {
			return refuse("target", "%s", intoItself(source.Location))
		}
		if !seen[source.Location] {
			seen[source.Location] = true
			sources = append(sources, source)
		}
	}
	n.Sources = sources
	return nil
}

func intoItself(source wire.Location) string {
	if source.Path == "" {
		return "a whole connection cannot be copied into itself"
	}
	return fmt.Sprintf("%q cannot be copied into itself", shown(source))
}

// List returns all transfers, the newest first.
func (s *Service) List(ctx context.Context) ([]wire.Transfer, error) {
	return s.views(ctx, "ORDER BY n DESC")
}

// Get returns one transfer.
func (s *Service) Get(ctx context.Context, id string) (wire.Transfer, error) {
	found, err := s.views(ctx, "WHERE id = ?", id)
	if err != nil {
		return wire.Transfer{}, err
	}
	if len(found) == 0 {
		return wire.Transfer{}, errUnknown(id)
	}
	return found[0], nil
}

func errUnknown(id string) error {
	return wire.Errorf(wire.CodeNotFound, "no transfer has the id %q", id)
}

// views reads transfers and adds what is only in memory.
func (s *Service) views(ctx context.Context, where string, args ...any) ([]wire.Transfer, error) {
	// First the memory, then the database: a file that is done in the meantime is counted by
	// the database, and must not count twice.
	type part struct{ item, bytes int64 }
	copying, working := map[string][]part{}, map[string]bool{}
	s.mu.Lock()
	for r := range s.runs {
		if r.bytes > 0 {
			copying[r.id] = append(copying[r.id], part{r.item, r.bytes})
		}
		if r.stopped == nil && s.probed(r) == nil && time.Since(r.moved) < quietLimit {
			working[r.id] = true
		}
	}
	s.mu.Unlock()

	var views []wire.Transfer
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		found, err := list(tx, scanTransfer, "SELECT "+transferColumns+" FROM transfers "+where, args...)
		if err != nil {
			return err
		}
		for _, t := range found {
			unread, err := has(tx, "SELECT 1 FROM items WHERE transfer = ? AND state = 'scan'", t.n)
			if err != nil {
				return err
			}
			for _, p := range copying[t.id] {
				isDone, err := has(tx, "SELECT 1 FROM items WHERE n = ? AND state = 'done'", p.item)
				if err != nil {
					return err
				}
				if !isDone {
					t.bytes.Done += p.bytes
				}
			}
			v := s.view(t, !unread)
			var sources string
			if err := tx.QueryRow("SELECT list FROM sources WHERE transfer = ?", t.n).Scan(&sources); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(sources), &v.Sources); err != nil {
				return damaged(err)
			}
			if t.outdated > 0 {
				v.Warnings = append(v.Warnings, fmt.Sprintf("Files that exist already at the target, but with another size or an older time: %d. They were not copied; the list of files names them.", t.outdated))
			}
			if t.moreWarnings > 0 {
				v.Warnings = append(v.Warnings, fmt.Sprintf("Warnings that are not shown here: %d. The list of files has all new names, and the log of the engine all copies that could not be deleted.", t.moreWarnings))
			}
			if t.state == cancelled && !working[t.id] { // otherwise it is a matter of a moment
				rests, err := list(tx, scanUpload, "SELECT "+uploadColumns+" FROM uploads WHERE transfer = ? ORDER BY item = 0, n", t.n)
				if err != nil {
					return err
				}
				for i, u := range rests {
					if u.item != 0 || i == 0 { // the marker is only worth a word if nothing else is left
						v.Warnings = append(v.Warnings, u.pending())
					}
				}
			}
			views = append(views, v)
		}
		return nil
	})
	return views, err
}

// pending says what is left to do for an upload of a transfer that was cancelled.
func (u upload) pending() string {
	if u.item == 0 {
		return fmt.Sprintf("The small file %q, by which the transfer knew its target folder, may still be there. It is deleted as soon as that is possible.", shown(u.Target))
	}
	if u.receipt != nil {
		return fmt.Sprintf("The copy of %q is complete, but does not have its name at the target yet. It gets it as soon as that is possible.", shown(u.Source))
	}
	return fmt.Sprintf("An unfinished copy of %q may still be at the target. It is deleted as soon as that is possible.", shown(u.Source))
}

// has reports whether a query finds anything.
func has(tx *sql.Tx, query string, args ...any) (found bool, err error) {
	err = tx.QueryRow("SELECT EXISTS ("+query+")", args...).Scan(&found)
	return found, err
}

func (s *Service) view(t transfer, scanned bool) wire.Transfer {
	v := wire.Transfer{
		ID: t.id, Operation: wire.OperationCopy, Target: &t.target, OnConflict: t.onConflict, Folders: []wire.Location{t.target},
		State: wire.TransferState(t.state), Scanned: scanned, Files: t.files, Bytes: t.bytes,
		Warnings: t.warnings, CreatedAt: t.createdAt, FinishedAt: t.finishedAt,
	}
	// The size of some files is only known when they are done.
	v.Bytes.Done = min(v.Bytes.Done, v.Bytes.Total)
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.state != active {
		return v
	}
	m := s.memory[t.n]
	if m != nil {
		v.Reason = m.waiting
	}
	if g := s.gates[database]; g != nil && v.Reason == nil {
		v.Reason = g.reason // if the list cannot be read, the scheduler explains nothing
	}
	if v.Reason != nil {
		v.State = wire.TransferWaiting
	}
	if m == nil || v.Reason != nil {
		return v
	}
	v.Speed = m.meter.speed(time.Now())
	if v.Speed > 0 && scanned {
		eta := int64(math.Ceil(float64(v.Bytes.Total-v.Bytes.Done) / float64(v.Speed)))
		v.ETA = &eta
	}
	return v
}

// Items returns one page of the files of a transfer. An empty state means all, and an empty
// cursor the first page.
func (s *Service) Items(ctx context.Context, id string, state wire.ItemState, cursor string) (wire.TransferItems, error) {
	page := wire.TransferItems{Items: []wire.TransferItem{}}
	var after int64
	if cursor != "" {
		var err error
		if after, err = strconv.ParseInt(cursor, 10, 64); err != nil {
			return page, wire.Errorf(wire.CodeBadRequest, "this cursor is not from an earlier page").WithField("cursor")
		}
	}
	// Two states are not in the database. Whether an upload has reached its verification is
	// known only while it runs, and the files of a cancelled transfer are those that are still
	// queued.
	stored := string(state)
	switch state {
	case "", wire.ItemQueued, wire.ItemCopying, wire.ItemCommitting, wire.ItemDone, wire.ItemSkipped, wire.ItemFailed:
	case wire.ItemVerifying:
		stored = copying
	case wire.ItemCancelled:
		stored = queued
	default:
		return page, wire.Errorf(wire.CodeBadRequest, "there is no item state %q", state).WithField("state")
	}

	var t transfer
	var rows []item
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		var err error
		t, err = scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return errUnknown(id)
		}
		if err != nil {
			return err
		}
		if stored == queued && (state == wire.ItemCancelled) != (t.state == cancelled) {
			return nil
		}
		query := "SELECT " + itemColumns + " FROM items WHERE transfer = ? AND n > ? AND shown"
		args := []any{t.n, after}
		if stored != "" {
			query += " AND state = ?"
			args = append(args, stored)
		}
		rows, err = list(tx, scanItem, query+" ORDER BY n LIMIT ?", append(args, pageSize+1)...)
		return err
	})
	if err != nil {
		return page, err
	}
	if len(rows) > pageSize {
		rows = rows[:pageSize]
		next := strconv.FormatInt(rows[pageSize-1].n, 10)
		page.Next = &next
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range rows {
		if v := s.viewItem(t, it); state == "" || v.State == state {
			page.Items = append(page.Items, v)
		}
	}
	return page, nil
}

func (s *Service) viewItem(t transfer, it item) wire.TransferItem {
	v := wire.TransferItem{
		ID: "i_" + strconv.FormatInt(it.n, 10), Source: it.source,
		Target: &wire.Location{Connection: t.target.Connection, Path: it.targetPath},
		State:  wire.ItemState(it.state), Size: it.size, Verified: it.verified, Error: it.reason, Attempts: it.attempts,
	}
	switch it.state {
	case committing, done:
		if it.size != nil {
			v.Bytes = *it.size
		}
	case queued:
		if t.state == cancelled {
			v.State = wire.ItemCancelled
		}
	case copying:
		for r := range s.runs {
			if r.item == it.n && r.state != "" {
				v.State, v.Bytes = r.state, r.bytes
			}
		}
	}
	return v
}

// update runs statements for one transfer. An error of the function changes nothing.
func (s *Service) update(ctx context.Context, id string, statements func(t transfer) ([]statement, error)) error {
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		t, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return errUnknown(id)
		}
		if err != nil {
			return err
		}
		all, err := statements(t)
		if err != nil {
			return err
		}
		return exec(tx, all...)
	})
	if err != nil {
		return err
	}
	s.changed(id)
	s.nudge()
	return nil
}

// change is update with fixed statements, and returns the transfer as it is afterwards.
func (s *Service) change(ctx context.Context, id string, statements ...statement) (wire.Transfer, error) {
	if err := s.update(ctx, id, func(transfer) ([]statement, error) { return statements, nil }); err != nil {
		return wire.Transfer{}, err
	}
	return s.Get(ctx, id)
}

// Pause stops a transfer until Resume. A file that is being copied begins again then.
func (s *Service) Pause(ctx context.Context, id string) (wire.Transfer, error) {
	// This and Resume together are the answer to errEmptied.
	s.mu.Lock()
	g := s.gates[id]
	answers := g != nil && g.emptied
	s.mu.Unlock()
	return s.halt(ctx, id, sqlf("UPDATE transfers SET state = 'paused', emptied = iif(? AND emptied = 0, 1, emptied) WHERE id = ? AND state = 'active'", answers, id))
}

// Cancel ends a transfer. Files that are done stay; what an unfinished upload has left at
// the target is deleted soon after.
func (s *Service) Cancel(ctx context.Context, id string) (wire.Transfer, error) {
	return s.halt(ctx, id, sqlf("UPDATE transfers SET state = 'cancelled', finished_at = ? WHERE id = ? AND state IN ('active', 'paused')",
		time.Now().UnixMilli(), id))
}

func (s *Service) halt(ctx context.Context, id string, change statement) (wire.Transfer, error) {
	// The first time, so that the change does not wait until the planner has written a large
	// folder. The second time for steps that have begun in between; later ones see the change.
	s.interrupt(id)
	defer s.interrupt(id)
	return s.change(ctx, id, change)
}

// interrupt stops the steps of a transfer that can begin again without a loss.
func (s *Service) interrupt(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for r := range s.runs {
		if r.id == id && r.kind != settling {
			r.cancel()
		}
	}
}

// Resume goes on with a paused transfer. If the transfer waits, it tries again at once.
func (s *Service) Resume(ctx context.Context, id string) (wire.Transfer, error) {
	return s.goOn(ctx, id, sqlf("UPDATE transfers SET state = 'active' WHERE id = ? AND state = 'paused'", id))
}

// Retry puts the failed items back into the queue. A folder is read again, and what was not
// known of it is added.
func (s *Service) Retry(ctx context.Context, id string) (wire.Transfer, error) {
	return s.goOn(ctx, id,
		sqlf(`UPDATE items SET state = iif(kind = 'file', 'queued', 'scan'), attempts = 0, renames = 0, not_before = 0, starts = 0, error = NULL, problem = NULL
			WHERE state = 'failed' AND transfer = (SELECT n FROM transfers WHERE id = ? AND state <> 'cancelled')`, id),
		sqlf(`UPDATE transfers SET state = 'active', finished_at = NULL WHERE id = ? AND state = 'finished'
			AND EXISTS (SELECT 1 FROM items WHERE transfer = transfers.n AND state IN ('scan', 'queued'))`, id))
}

// goOn changes a transfer whose user wants to see something happen now. So its pauses end, and
// its connections are tried again, whether or not it has worked with them since the start.
func (s *Service) goOn(ctx context.Context, id string, changes ...statement) (wire.Transfer, error) {
	var t transfer
	err := s.update(ctx, id, func(found transfer) ([]statement, error) {
		t = found
		return append(changes, sqlf("UPDATE items SET not_before = 0 WHERE transfer = ? AND state IN ('scan', 'make', 'queued') AND not_before > 0", t.n)), nil
	})
	if err != nil {
		return wire.Transfer{}, err
	}
	if t.state != cancelled {
		s.lookFirst(t.n)
		s.mu.Lock()
		s.recheck(append(withStore(append(t.connections, t.target.Connection)), database, t.id)...)
		s.mu.Unlock()
	}
	return s.Get(ctx, id)
}

// Remove takes a transfer that has ended from the list. It touches no file, except for what
// an unfinished upload has left.
func (s *Service) Remove(ctx context.Context, id string) error {
	return s.update(ctx, id, func(t transfer) ([]statement, error) {
		if t.state != finished && t.state != cancelled {
			return nil, wire.Errorf(wire.CodeInUse, "the transfer has not ended; cancel it first")
		}
		return []statement{
			sqlf("DELETE FROM items WHERE transfer = ?", t.n),
			sqlf("DELETE FROM sources WHERE transfer = ?", t.n),
			sqlf("DELETE FROM transfers WHERE n = ?", t.n),
		}, nil
	})
}

// Unfinished returns the path of a file for which the queue still has something to do at a
// target, and the id of its upload, which is a part of its name until then. Both are empty if
// there is none. Its transfer can have been cancelled or removed. A marker comes last.
func (s *Service) Unfinished(ctx context.Context, connection string) (path, id string, err error) {
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow("SELECT target_path, id FROM uploads WHERE target_connection = ? ORDER BY item = 0, n LIMIT 1", connection).Scan(&path, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return path, id, err
}
