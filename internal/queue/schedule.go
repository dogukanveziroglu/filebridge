package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// workers is the number of files that are copied side by side, and beside them that of the folders
	// in the trash in which something is deleted for good. Transfers that would have none of them get one
	// each, up to twice as many in all.
	workers = 4
	// quietLimit is how long a file may make no progress before others may take its place. A
	// frozen server would otherwise hold up every transfer until its connection ends, which
	// takes minutes. The file still counts for its own transfer.
	quietLimit = 10 * time.Second
)

type runKind int

const (
	planning runKind = iota // looks at the target, reads a folder or makes one; one per transfer
	uploading
	moving   // gives one thing another place in its connection, see move.go
	erasing  // deletes things in the trash for good, see erase.go
	leaving  // looks at an original and its copy, and takes the original away, see original.go
	settling // gives an upload its final name or deletes its rest; goes on after a pause and a cancellation
	visiting // asks for a program that looks into a volume, or for the volume itself; no transfer has it, see visit.go
	taking   // writes items for what programs have saved in volumes, see volumes.go; no transfer has it either
	reaching // asks for a run that compares two folders, see Reach; no transfer has it either
)

// run is a step that is being done.
type run struct {
	kind        runKind
	transfer    int64
	id          string        // of the transfer
	item        int64         // for a look at the target and for its marker, the number of the transfer with a minus
	upload      int64         // only for settling and for a marker
	notBefore   int64         // of the item or the upload when the scheduler has seen it, as in the database
	connections []string      // that the step needs, see needs
	servers     []string      // those of them whose servers have its places
	named       []string      // those that the user has named, for the texts
	target      wire.Location // of a copy, as the scheduler has seen it
	silent      bool          // the last try of the item, or of a connection, got no answer or lost the connection
	began       uint64        // the value of rechecks when its last call began, see worksSince; guarded by the lock of the service
	cancel      context.CancelFunc
	// folder is the one in the trash that a move or an erase uses. Guarded by the lock of the service.
	folder wire.Location
	// emptied is that folder if somebody else has wanted to take it away meanwhile, and has left that to this step. Guarded by the lock too.
	emptied wire.Location
	// stopped is the gate that the step has found closed or has closed itself. All that is
	// left for it is to write that down. Guarded by the lock of the service.
	stopped *gate

	// How far an upload is. Guarded by the lock of the service.
	state wire.ItemState
	bytes int64
	read  int64     // see Progress
	from  int64     // the same: how much of bytes was there already
	since time.Time // its begin
	moved time.Time // the last sign of progress
	gone  int64     // how many files and folders the step has deleted for good
	// relocates says that a move is in an object store, where it can take hours, and objects how far that is.
	relocates bool
	objects   *wire.ObjectProgress
	holds     int64 // how many objects a relocation has in memory, see room.go
	// looks is true while a settling step looks at an original once more. Then it has one of the places of the kind
	// leaving, and a pause ends it. Guarded by the lock of the service.
	looks bool
	// isAsked is only for a visiting step: a program has caused it, so it changes nothing about when the next one tries.
	isAsked bool
	// isSending is only for an uploading step: it sends what a program has saved in a volume, see send.go.
	isSending bool
	// isGivenUp says that nobody waits for this step any more, see GiveUp. Whatever it finds out, it writes nothing down.
	isGivenUp atomic.Bool
	// passes says that the step goes on while everything is paused, see everything.go. reading stops a read of it that has to wait then. Guarded by the
	// lock of the service.
	passes  bool
	reading context.CancelFunc
}

func (r *run) leadTo(n needs) { r.connections, r.servers = n.connections, n.servers }

// gates are the names of the gates that a step goes through. A transfer has one of its own, for
// its target folder. Its id is empty if it was removed, and that is the name of the database. A program can read also while
// the disk of this computer is full.
func (r *run) gates() []string { return r.gatesAt(r.connections) }

// gatesAt are its gates without those of its other connections.
func (r *run) gatesAt(connections []string) []string {
	if r.kind == visiting {
		return withStore(connections)
	}
	names := []string{database, r.id}
	if r.kind == reaching { // it writes nothing
		names = nil
	}
	names = append(names, withStore(connections)...)
	for _, c := range connections {
		names = append(names, roomAt+c)
	}
	return names
}

// step is a run that could begin.
type step struct {
	*run
	notBefore time.Time
	reason    string // why its last try has failed, as in the database; empty if there was none
	// isOriginal is only set for a rest: an original of which nobody knows whether it has gone.
	isOriginal bool
}

// job is what can come next in an active transfer.
type job struct {
	transfer
	stage string // the state of the items in steps; empty if there are none
	steps []step // the first ones, in their order; the one for the marker if there are no items
	ends  bool   // no file has anything left to do
	// leaves says that the steps are about originals, and frees that nothing is left to copy, so that some of them can go.
	leaves, frees bool
}

// schedule starts steps until Close.
func (s *Service) schedule() {
	for {
		timer := time.NewTimer(s.startSteps())
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// startSteps starts everything that can start now. It returns the time after which there may
// be more, if nothing else happens.
func (s *Service) startSteps() time.Duration {
	// What is read here can be out of date a moment later. So it is only a proposal, and every
	// step checks it when it begins.
	jobs, rests, unsent, err := s.findWork()
	if err != nil {
		_ = s.failedDatabase(&run{}, unreadable(err))
		return firstPause
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := pass{Service: s, now: time.Now(), wait: time.Hour, busy: map[int64]bool{}, used: map[place]bool{}, held: map[int64]*gate{}, retries: map[int64]string{}, open: map[int64]int{}}
	looks := map[int64]bool{}
	for r := range s.runs {
		p.busy[r.item] = true
		looks[r.item] = r.looks
		p.use(r)
	}
	p.remember(jobs)
	for _, rest := range rests {
		p.use(rest.run) // whoever has worked there may still be at it
		if !p.busy[rest.item] && p.ready(rest) {
			p.start(rest.run, func(ctx context.Context) { s.settle(ctx, rest.run) })
		}
		p.busy[rest.item] = true // its next upload waits until the last one is settled
		if rest.isOriginal && !looks[rest.item] && rest.notBefore.Sub(p.now) <= retryPauses[0] {
			p.open[rest.transfer]++
		}
	}
	p.takes(unsent)
	for _, j := range jobs {
		p.plan(j)
	}
	p.share(uploading, jobs, func(j job) bool { return j.isVolume() || j.copies() && !j.leaves && p.memory[j.n].target }, p.uploadItem)
	p.move(jobs)
	p.share(erasing, jobs, func(j job) bool { return j.erases() }, p.eraseFolder)
	p.share(leaving, jobs, func(j job) bool { return j.leaves && p.memory[j.n].target }, p.takeAway)
	p.keep() // after the steps, which try more than the root
	p.explain(jobs)
	p.passed.ring()
	return p.wait
}

// findWork reads what comes next in every active transfer, all uploads that are not
// done, and what programs have saved.
func (s *Service) findWork() (jobs []job, rests []step, unsent unsent, err error) {
	s.mu.Lock()
	waiting, isChecked := len(s.tooLarge), s.checks != nil
	s.mu.Unlock()
	err = s.db.Read(s.ctx, func(tx *sql.Tx) (err error) {
		if unsent.due, unsent.next, err = changes.Due(tx, time.Now()); err != nil {
			return err
		}
		all, err := list(tx, scanTransfer, "SELECT "+transferColumns+" FROM transfers WHERE state = 'active' ORDER BY n")
		if err != nil {
			return err
		}
		for _, t := range all {
			if t.isPart() && !isChecked {
				continue
			}
			j, err := s.findNext(tx, t, waiting)
			if err != nil {
				return err
			}
			jobs = append(jobs, j)
		}
		// What has come to its end as far as it can without reading a file, see errAfterPause, would ask the server for the same again and again until the
		// end of a pause, so it waits for that.
		//
		// A marker is needed as long as something is to do for its transfer. If that is active,
		// findNext takes care of it, because it must not go away during a look at the target.
		rests, err = list(tx, func(row scanner) (step, error) {
			r := &run{kind: settling}
			var at, target wire.Location
			var what, reason string
			var other sql.NullString
			err := row.Scan(&r.upload, &r.transfer, &r.item, &at.Connection, &at.Path, &target.Connection, &target.Path, &what, &r.notBefore, &r.id, &reason, &other, &r.passes)
			r.leadTo(s.needsOf(at, target)) // it looks at the copy of an original, unless nobody waits for that any more
			r.named = []string{at.Connection, target.Connection}
			if other.Valid { // and the run looks at its other side
				var root otherSide
				if err = errors.Join(err, damaged(json.Unmarshal([]byte(other.String), &root))); err == nil {
					r.leadTo(needs{r.connections, r.servers}.and(s.places.Depends(root.Location)))
				}
			}
			if what == toErase {
				r.folder = at
			}
			return step{r, time.UnixMilli(r.notBefore), reason, target.Connection != ""}, err
		}, `SELECT n, transfer, iif(item = 0, -transfer, item), target_connection, target_path,
			iif(step = 'trash', coalesce((SELECT target_connection FROM transfers WHERE n = uploads.transfer AND state <> 'cancelled'), ''), ''),
			iif(step = 'trash', coalesce((SELECT target_path FROM transfers WHERE n = uploads.transfer), ''), ''), step, not_before,
			coalesce((SELECT id FROM transfers WHERE n = uploads.transfer), ''),
			coalesce((SELECT error FROM items WHERE n = uploads.item), ''),
			iif(step = 'trash' AND receipt IS NOT NULL, (SELECT other FROM transfers WHERE n = uploads.transfer AND state <> 'cancelled'), NULL),
			(step = 'copy' AND receipt IS NOT NULL OR coalesce((SELECT state <> 'active' OR volume <> '' FROM transfers WHERE n = uploads.transfer), 1))
				AND coalesce((SELECT error ->> '$.code' FROM items WHERE n = uploads.item), '') <> '`+string(wire.CodePaused)+`' FROM uploads
			WHERE (item <> 0 AND (way = '' OR `+isRest+`) OR item = 0 AND coalesce((SELECT state FROM transfers WHERE n = uploads.transfer), 'cancelled') = 'cancelled'
				AND NOT EXISTS (SELECT 1 FROM uploads AS other WHERE other.transfer = uploads.transfer AND other.item <> 0))
				AND (? OR transfer NOT IN (`+partsOfRuns+`)) AND NOT `+goesOnLater+`
			ORDER BY not_before, n`, isChecked)
		return err
	})
	return jobs, rests, unsent, err
}

// look is a search for the next items of a transfer: those in a state for which a condition is true.
type look struct{ stage, which string }

const ofCopies, ofOriginals = " AND place >= 0", " AND place < 0"

// looks returns the searches for what comes next in a transfer, in their order. The first one that finds something counts.
func (t transfer) looks() []look {
	switch {
	case t.erases():
		// Somebody is at work in a folder for hours, and what has failed there is tried again meanwhile. These few
		// must not hide all others.
		return []look{{queued, " AND (source_connection, target_path) NOT IN (SELECT source_connection, source_path FROM uploads WHERE step = 'erase')"}, {queued, ""}}
	case t.takesAway() && t.files.Done+t.files.Skipped+t.files.Failed == t.files.Total:
		// Nothing is left to copy. To find that out, the search for it would read all originals that wait, for each step
		// once more, and there can be thousands.
		return []look{{stateScan, ""}, {stateMake, ""}, {queued, ofOriginals}, {queued, ofCopies}}
	case t.takesAway():
		return []look{{stateScan, ""}, {stateMake, ""}, {queued, ofCopies}, {queued, ofOriginals}}
	}
	return []look{{stateScan, ""}, {stateMake, ""}, {queued, ""}}
}

// isRest is true for a relocation that nobody goes on with. Otherwise its item finds it.
const isRest = `(phase = 'undo' OR coalesce((SELECT state FROM transfers WHERE n = uploads.transfer), 'cancelled') = 'cancelled'
	OR (SELECT state FROM items WHERE n = uploads.item) = 'copying')`

// toDo is the part of a query about the items of a transfer in a state that come from a connection. The index has them in the order of their
// servers, and then in that of their times, so nobody reads thousands of them to find the first ones, or the next server.
func toDo(stage string) string {
	return " FROM items INDEXED BY items_to_do WHERE transfer = ? AND state = '" + stage + "' AND source_connection = ?"
}

// findNext returns what can come next in a transfer. waiting is how many relocations wait for room: they stay in front of
// all that is to be tried again, and must not hide it.
func (s *Service) findNext(tx *sql.Tx, t transfer, waiting int) (job, error) {
	j := job{transfer: t}
	// All folders are read before the target is touched, and all are made before the first
	// file goes there. If a target lies inside of its source by a way that nobody can see, such
	// as a second connection to the same server, the copy would otherwise find itself and never
	// end.
	for _, look := range t.looks() {
		stage := look.stage
		kind, most := planning, 2*workers // some may be busy
		if stage == queued {
			switch {
			case look.which == ofOriginals:
				kind = leaving
			case t.copies():
				kind = uploading
			case t.erases():
				kind = erasing // which takes all items of one folder, and then others come first
			default: // also what programs delete or rename; what they save is below
				kind, most = moving, 2*mostMoves+waiting
			}
		}
		for _, connection := range t.connections {
			isSending := t.isVolume() && connection == wire.SpoolID
			if isSending {
				kind = uploading
			} else if t.isVolume() {
				kind = moving
			}
			// The first ones for each server. If one is off, hundreds of steps for it would hide the only one that can go.
			for server, isLast := "", false; !isLast; {
				steps, err := list(tx, func(row scanner) (step, error) {
					r := &run{kind: kind, transfer: t.n, id: t.id, named: t.named(), isSending: isSending, passes: kind == moving && t.isVolume()}
					source := wire.Location{Connection: connection}
					var reason, target string
					err := row.Scan(&r.item, &r.notBefore, &reason, &source.Path, &target)
					if kind == erasing {
						r.folder = wire.Location{Connection: connection, Path: target}
					}
					switch {
					case kind == leaving:
						r.target = t.target // for the look at the copy; the item has only a name for the trash
					case t.copies() || isSending:
						r.target = wire.Location{Connection: t.target.Connection, Path: target}
					}
					r.leadTo(s.needsOf(source, r.target))
					if t.other != nil {
						r.leadTo(needs{r.connections, r.servers}.and(s.places.Depends(t.other.Location)))
					}
					return step{run: r, notBefore: time.UnixMilli(r.notBefore), reason: reason}, err
				}, "SELECT n, not_before, coalesce(error, ''), source_path, target_path"+toDo(stage)+" AND server = ?"+look.which+" ORDER BY not_before, n LIMIT ?", t.n, connection, server, most)
				if err != nil {
					return job{}, err
				}
				j.steps = append(j.steps, steps...)
				var next sql.NullString
				err = tx.QueryRow("SELECT min(server)"+toDo(stage)+" AND server > ?", t.n, connection, server).Scan(&next)
				if err != nil {
					return job{}, err
				}
				server, isLast = next.String, !next.Valid
			}
		}
		if len(j.steps) > 0 {
			j.stage, j.leaves = stage, kind == leaving
			slices.SortStableFunc(j.steps, func(a, b step) int { return a.notBefore.Compare(b.notBefore) })
			return j, nil
		}
	}
	lost, err := has(tx, "SELECT 1 FROM items WHERE transfer = ? AND state IN ('scan', 'make', 'queued')", t.n)
	if err == nil && lost {
		err = damaged(errors.New("the transfer has none of the connections of its items"))
	}
	if err != nil {
		return job{}, err
	}
	unfinished, err := has(tx, unfinishedItems+" UNION ALL SELECT 1 FROM uploads WHERE transfer = ? AND item <> 0", t.n, t.n)
	if j.ends = !unfinished; err != nil || unfinished {
		return j, err
	}
	if t.takesAway() {
		if j.frees, err = has(tx, readyOriginals+" = ?", t.n); err != nil || j.frees {
			return j, err
		}
	}
	j.steps, err = list(tx, func(row scanner) (step, error) {
		r := &run{kind: planning, transfer: t.n, id: t.id, item: -t.n, named: t.named(), passes: true}
		r.leadTo(s.needsOf(t.target))
		err := row.Scan(&r.upload, &r.notBefore)
		return step{run: r, notBefore: time.UnixMilli(r.notBefore)}, err
	}, "SELECT n, not_before FROM uploads WHERE transfer = ?", t.n)
	return j, err
}

const unfinishedItems = "SELECT 1 FROM items WHERE transfer = ? AND state IN ('scan', 'make', 'queued', 'copying', 'committing')"

// readyOriginals are those that wait although nothing is left to do for their copies. The number of the transfer follows.
const readyOriginals = "SELECT 1" + fromReady

const fromReady = ` FROM items AS original INDEXED BY items_by_place CROSS JOIN items AS copy ON copy.n = original.parent
	WHERE original.place = -1 AND original.state = 'waits' AND copy.state = 'done' AND original.transfer`

// finish marks a transfer in which nothing is left to do.
func (s *Service) finish(r *run, t transfer) {
	_ = s.write(r, func(tx *sql.Tx) error {
		perhapsJoined, err := foldersLikeUnread(tx, t.n)
		if err != nil {
			return err
		}
		if t.isVolume() {
			return finishVolume(tx, t)
		}
		return exec(tx, sqlf("UPDATE transfers SET state = 'finished', finished_at = ? WHERE n = ? AND state = 'active' AND NOT EXISTS ("+unfinishedItems+" UNION ALL SELECT 1 FROM uploads WHERE transfer = ? UNION ALL "+readyOriginals+" = ?)",
			time.Now().UnixMilli(), t.n, t.n, t.n, t.n),
			sqlf(dropUnchanged, t.n, packJSON(slices.DeleteFunc(slices.Clone(t.connections), func(id string) bool { return s.files.IsLocal(wire.Location{Connection: id}) })), packJSON(perhapsJoined)))
	})
}

// foldersLikeUnread returns the chosen folders with the name of something chosen that nobody could read. If that is a folder
// too, the content of both goes to the same place. Names count as the same here if they are that for any target.
func foldersLikeUnread(tx *sql.Tx, transfer int64) ([]int64, error) {
	all, err := list(tx, scanItem, "SELECT "+itemColumns+` FROM items INDEXED BY items_by_place WHERE transfer = ? AND place = 0 AND parent = 0
		AND source_path <> '' AND (kind = '' AND state = 'failed' OR kind = 'folder' AND inside = 0)`, transfer)
	name := func(it item) string { return key(writeSlash(it.targetPath, "／"), true) } // only one with a place is written as the target does it
	unread, folders := map[string]bool{}, []int64{}
	for _, it := range all {
		if it.kind == "" {
			unread[name(it)] = true
		}
	}
	for _, it := range all {
		if it.kind == dir && unread[name(it)] {
			folders = append(folders, it.n)
		}
	}
	return folders, err
}

// dropUnchanged deletes the rows of unchanged files after the end of the transfer ?1. Nobody reads them any more, except where
// Retry can still find something: in the content of a folder that could not be read, or in the target folder for something that
// the user has chosen. If the content of another folder goes to the same place, the rows in all folders below stay too, because
// they say which of the two has a name there; ?3 is from foldersLikeUnread. And what is beside the folders above stays, because
// leadsBack compares a folder with them. On this computer a link is seen as one, so only the servers in ?2 need that.
const dropUnchanged = `DELETE FROM items WHERE transfer = ?1 AND state = 'unchanged' AND (SELECT state = 'finished' FROM transfers WHERE n = ?1)
	AND place NOT IN (WITH RECURSIVE again (place, shared) AS (
		SELECT CASE WHEN kind = '' OR source_path = '' THEN 0 WHEN inside <> 0 THEN inside ELSE n END,
			kind <> '' AND (inside <> 0 OR n IN (SELECT inside FROM items WHERE transfer = ?1 AND inside <> 0)
				OR source_path = '' AND (SELECT count(*) FROM items WHERE transfer = ?1 AND place = 0 AND parent = 0) > 1)
			FROM items WHERE transfer = ?1 AND state = 'failed' AND kind IN ('', 'folder')
		UNION
		SELECT value, 1 FROM json_each(?3)
		UNION -- the order of this join is the quick one, and SQLite would take the other
		SELECT items.n, 1 FROM again CROSS JOIN items INDEXED BY items_by_place ON items.transfer = ?1 AND items.place = again.place
			AND items.kind = 'folder' AND items.inside = 0 AND items.source_path <> '' WHERE again.shared
	) SELECT place FROM again)
	AND NOT (source_connection IN (SELECT value FROM json_each(?2)) AND parent IN (WITH RECURSIVE above (n) AS (
		SELECT parent FROM items WHERE transfer = ?1 AND state = 'failed' AND kind = 'folder'
		UNION
		SELECT items.parent FROM above CROSS JOIN items ON items.n = above.n
	) SELECT n FROM above))`

// pass is one search for steps that can start. It holds the lock of the service.
type pass struct {
	*Service
	now  time.Time
	wait time.Duration
	busy map[int64]bool  // items that are being worked on
	used map[place]bool  // folders in the trash in which somebody works or may still be at work
	held map[int64]*gate // by transfer: what keeps one of its steps from starting
	// retries has the reason of the first step of a transfer that waits for another try.
	retries map[int64]string
	// open is how many originals of a transfer are to be looked at once more, because nobody knows the end of their
	// renames. They go before those with which nobody has begun, see takesPlace.
	open map[int64]int
}

// remember keeps the memory of the active transfers and drops the rest.
func (p *pass) remember(jobs []job) {
	active := map[int64]*memory{}
	for _, j := range jobs {
		m := p.memory[j.n]
		if m == nil {
			m = &memory{id: j.id, own: pace.New()}
		}
		m.own.Set(j.speedLimit, j.speedLimit) // also for what is on its way
		active[j.n] = m
	}
	for n, m := range p.memory {
		if active[n] == nil {
			delete(p.gates, m.id)
		}
	}
	p.memory = active
}

func (p *pass) use(r *run) {
	if r.folder.Connection != "" {
		p.used[placeOf(p.atServer(r.folder))] = true
	}
}

// waitAt returns how long to wait at a gate until a step can try it, if nothing else happens. The caller holds the lock.
func (s *Service) waitAt(g *gate, now time.Time) time.Duration {
	switch {
	case g.reason == nil:
		return quietLimit - now.Sub(g.prober.moved)
	case g.next.IsZero():
		return time.Hour
	case g.prober == nil:
		return g.next.Sub(now)
	}
	return max(g.next.Sub(now), s.patience(g)-now.Sub(g.tried))
}

// ready reports whether a step can start now.
func (p *pass) ready(st step) bool {
	if g := p.closed(st.run, p.now); g != nil {
		p.wait = min(p.wait, p.waitAt(g, p.now))
		if g.reason != nil {
			p.held[st.transfer] = g
		}
		return false
	}
	// If it is longer than any pause, somebody has set the clock back.
	if d := st.notBefore.Sub(p.now); d > 0 && d <= longestPause {
		p.wait = min(p.wait, d)
		p.waitsAgain(st)
		return false
	}
	if n := p.tooLarge[st.item]; n.objects > 0 && !p.fits(st.run, n.objects) { // the end of another step wakes the scheduler
		p.waitsAgain(st)
		return false
	}
	return true
}

// waitsAgain notes why a step waits for its next try.
func (p *pass) waitsAgain(st step) {
	if p.retries[st.transfer] == "" {
		p.retries[st.transfer] = st.reason
	}
}

// start does a step in the background.
func (p *pass) start(r *run, do func(ctx context.Context)) {
	who := pace.Who{IsAwaited: r.isSending} // what a program has saved goes before the copies
	if m := p.memory[r.transfer]; m != nil {
		who.Own = m.own
	}
	ctx, cancel := context.WithCancel(pace.With(p.ctx, who))
	r.cancel, r.since, r.moved, r.holds = cancel, p.now, p.now, p.tooLarge[r.item].objects
	delete(p.tooLarge, r.item) // it says so again if there is still no room
	p.runs[r] = true
	// Its first call can open the gate, and the next one can fail all the same.
	r.silent = p.probes(r, p.now) || r.silent
	p.working.Go(func() {
		defer cancel()
		do(ctx)
		p.end(r)
	})
}

func (s *Service) end(r *run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for r.emptied != (wire.Location{}) {
		folder := r.emptied
		r.emptied = wire.Location{}
		s.mu.Unlock()
		s.tidyFolder(r, folder)
		s.mu.Lock()
	}
	delete(s.runs, r)
	s.leaves(r)
	s.announce(r.id)
	s.volumes.ended.ring()
}

// plan starts the next step of the planner.
func (p *pass) plan(j job) {
	m := p.memory[j.n]
	for r := range p.runs {
		if r.transfer == j.n && r.kind == planning {
			return
		}
	}
	if j.stage != stateScan {
		m.top, m.chosen, m.behind = nil, nil, nil // no longer needed, and they can be large
	}
	for _, st := range j.steps { // as long as that connection does not answer, there is no point in a look
		if at := m.behind[st.item]; at.Connection != "" {
			st.leadTo(needs{st.connections, st.servers}.and(p.places.Depends(at)))
		}
	}
	r := &run{kind: planning, transfer: j.n, id: j.id, item: -j.n, named: j.named()}
	var do func(ctx context.Context)
	switch {
	case j.frees:
		r.passes = true
		do = func(context.Context) { p.freeOriginals(r, j.transfer) }
	case j.ends && len(j.steps) > 0:
		if !p.ready(j.steps[0]) {
			return
		}
		r = j.steps[0].run
		do = func(ctx context.Context) { p.settle(ctx, r) }
	case j.ends:
		r.passes = true
		do = func(context.Context) { p.finish(r, j.transfer) }
	case !j.copies():
		return // see move and share
	case j.stage != "" && (j.stage != stateScan || j.asksForTimes()) && !m.target:
		if r.leadTo(p.needsOf(j.target)); j.other != nil {
			r.leadTo(needs{r.connections, r.servers}.and(p.places.Depends(j.other.Location)))
		}
		do = func(ctx context.Context) { p.look(ctx, r, j.transfer, m) }
	case j.stage == stateScan || j.stage == stateMake:
		i := slices.IndexFunc(j.steps, p.ready)
		if i < 0 {
			return
		}
		r = j.steps[i].run
		if j.stage == stateScan {
			m.target = false // an update has seen it before, and to read all folders can take hours
		}
		do = func(ctx context.Context) { p.planStep(ctx, r, m, j.stage) }
	default:
		return
	}
	if p.ready(step{run: r}) {
		p.start(r, do)
	}
}

// share gives the free workers for one kind of step to the transfers with the fewest of them on their way,
// and among those to the one that has waited longest. A transfer without any gets one more worker
// if none is free, because the steps of the others can take hours. An erase can be about several
// connections, and shares its workers between them in the same way.
//
// Those for originals are apart, because each of them can read a large folder for a long time.
func (p *pass) share(kind runKind, jobs []job, wants func(job) bool, do func(context.Context, *run)) {
	type part struct {
		transfer   int64
		connection string // of an erase
	}
	partOf := func(r *run) part {
		if kind != erasing { // an original gets its folder in the trash on the way, and counts all the same
			return part{r.transfer, ""}
		}
		return part{r.transfer, r.folder.Connection}
	}
	running, inPart, total := map[int64]int{}, map[part]int{}, 0
	for r := range p.runs {
		if r.kind != kind && !(kind == leaving && r.looks) {
			continue
		}
		running[r.transfer]++
		inPart[partOf(r)]++
		if left := quietLimit - p.now.Sub(r.moved); left > 0 {
			total++
			p.wait = min(p.wait, left)
		}
	}
	if kind == leaving {
		for transfer, n := range p.open {
			running[transfer] += n
			inPart[part{transfer, ""}] += n
		}
	}
	for ; total < 2*workers; total++ {
		var best *run
		for _, j := range jobs {
			if j.stage != queued || !wants(j) {
				continue
			}
			isFull := running[j.n] >= workers || total >= workers && running[j.n] > 0
			var next *run
			for _, st := range j.steps {
				if st.kind != kind { // what programs do in a volume can be all at once
					continue
				}
				n := inPart[partOf(st.run)]
				if (next == nil || n < inPart[partOf(next)]) && (n == 0 || !isFull) && !p.busy[st.item] && !p.used[placeOf(p.atServer(st.folder))] && p.ready(st) {
					next = st.run
				}
			}
			if next != nil && (best == nil || running[j.n] < running[best.transfer] ||
				running[j.n] == running[best.transfer] && p.memory[j.n].served < p.memory[best.transfer].served) {
				best = next
			}
		}
		if best == nil {
			return
		}
		p.served++
		p.memory[best.transfer].served = p.served
		running[best.transfer]++
		inPart[partOf(best)]++
		p.busy[best.item] = true
		p.use(best)
		p.start(best, func(ctx context.Context) { do(ctx, best) })
	}
}

// explain says for every transfer why nothing happens in it, if that is so.
func (p *pass) explain(jobs []job) {
	works, hasRuns := map[int64]bool{}, map[int64]bool{}
	lost := map[string]bool{} // the connections that do not answer
	for name, g := range p.gates {
		lost[name] = g.reason != nil && waits(g.reason.Code)
	}
	trying := func(r *run) *gate {
		if r.stopped != nil && r.stopped.reason != nil { // or the user has answered its question since
			return r.stopped
		}
		return p.probed(r)
	}
	for r := range p.runs {
		hasRuns[r.transfer] = true
		if g := trying(r); g != nil {
			p.held[r.transfer] = g // it only tries, and may take long to find out
			for _, c := range r.connections {
				lost[c] = lost[c] || waits(g.reason.Code)
			}
		}
	}
	for r := range p.runs {
		// If one step has lost a connection, another one there without a sign of life has too. rclone
		// can take a minute to say so.
		isLost := p.held[r.transfer] != nil && p.now.Sub(r.moved) >= quietLimit &&
			slices.ContainsFunc(r.connections, func(c string) bool { return lost[c] })
		works[r.transfer] = works[r.transfer] || trying(r) == nil && !isLost
	}
	for _, j := range jobs {
		for _, st := range j.steps {
			// It may only wait for a free worker. If the transfer has some, it waits for them.
			works[j.n] = !p.busy[st.item] && p.ready(st) && !hasRuns[j.n] || works[j.n]
		}
		var waiting *wire.ErrorPayload
		m := p.memory[j.n]
		if g := p.held[j.n]; works[j.n] {
		} else if g != nil {
			named := j.named()
			if j.isPart() { // a run has two sides, and says which of them it is, see jobs.ofPart
				named = nil
			}
			waiting = g.reasonFor(named)
		} else if text := p.retries[j.n]; text != "" {
			waiting = m.retryFor(text)
		}
		if waiting != m.waiting {
			m.waiting = waiting
			p.announce(j.id)
		}
	}
}

// retryFor returns the reason of a transfer that waits only for the next try of its steps. As
// long as the text is the same, so is the result.
func (m *memory) retryFor(text string) *wire.ErrorPayload {
	if m.retryText != text {
		m.retryText, m.retry = text, nil
		if reason, err := unpackReason(sql.NullString{String: text, Valid: true}); err == nil {
			reason.Retryable = true // nobody has to do anything for it
			m.retry = reason
		}
	}
	return m.retry
}
