package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file gives the rows of a plan to the queue, see "The order" in the design, and writes down what has become of them. All that it knows is in the
// rows: one that is open has still to be done, a given one is in a part, and one that is open and has a result has made its place free and nothing
// more. So it can begin again after an end at any point. checks.go looks at each step right before it is done.

const (
	// mostThings are in one part, and the next one begins when fewer than mostOpen of them are left.
	mostThings, mostOpen = 1000, 8
	// mostFreed places are made free at the same time, or as many as mostFreedBytes of files are to get: until their copies are there, these names are
	// missing.
	mostFreed, mostFreedBytes = 100, 1 << 30
	// looksSoon and looksAgain are the shortest and the longest time until the work looks at its parts again, if nobody has told it anything: the queue tells
	// news of one transfer only four times in a second, and many parts are done before that. If another transfer is in the way of a part, each try writes to
	// the database, so the time between two of them grows from looksAgain to triesAgain.
	looksSoon, looksAgain, triesAgain = 20 * time.Millisecond, time.Second, 10 * time.Second
	// mostNotes is how many warnings of its parts a run keeps.
	mostNotes = 50
)

// working is what the work of all runs shares, such as who waits for the end of a part.
type working struct {
	mu   sync.Mutex // nobody waits for anything with it
	runs map[string]*atWork
	most int // things in one part, if a test wants fewer
}

// atWork is what only the memory has of a run at work. After a crash all of it is found out again.
type atWork struct {
	run     int64
	wake    chan struct{} // has room for one
	mu      sync.Mutex
	bytes   map[string]int64   // of each part, with those of the files that are not whole yet
	stops   error              // the run cannot go on, see After
	slashes [2]*string         // how each side writes a ／, see queue.Names
	lists   map[int64]*newList // of folders in which many things go, see checks.go
}

// of returns what is known of a run at work.
func (w *working) of(r run) *atWork {
	w.mu.Lock()
	defer w.mu.Unlock()
	at := w.runs[r.id]
	if at == nil {
		if w.runs == nil {
			w.runs = map[string]*atWork{}
		}
		at = &atWork{run: r.n, wake: make(chan struct{}, 1), bytes: map[string]int64{}, lists: map[int64]*newList{}}
		w.runs[r.id] = at
	}
	return at
}

func (w *working) forget(r run) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.runs, r.id)
}

// partChanged is called after a transfer of the queue has changed, also for those that are no part. It must not wait. Open subscribes it.
func (s *Service) partChanged(t wire.Transfer) {
	id, isPart := strings.CutPrefix(t.Origin, wire.RunOrigin)
	hasEnded := t.State == wire.TransferFinished || t.State == wire.TransferCancelled
	s.working.mu.Lock()
	var some []*atWork
	if at := s.working.runs[id]; isPart && at != nil {
		some = append(some, at)
	} else if hasEnded { // it can have been in the way of a part
		for _, at := range s.working.runs {
			some = append(some, at)
		}
	}
	s.working.mu.Unlock()
	for _, at := range some {
		if isPart {
			at.mu.Lock()
			at.bytes[t.ID] = t.Bytes.Done
			at.mu.Unlock()
			s.news(at.run)
		}
		pokes(at.wake)
	}
}

// work gives the open entries of a plan to the queue, in the order of the design, and takes the results of each part, until nothing is left to do.
// A part is made in the transaction that marks its rows as given.
func (s *Service) work(ctx context.Context, run int64) error {
	w, err := s.newWorker(ctx, run)
	if err == nil {
		_, err = w.begins(ctx)
	}
	if err == nil {
		err = w.all(ctx)
	}
	if err == nil {
		s.working.forget(w.run)
	}
	return endOf(ctx, err)
}

// takeBack cancels the parts of a run, waits until nothing of them is at work any more, and puts what was not done back into the plan.
func (s *Service) takeBack(ctx context.Context, run int64) error {
	w, err := s.newWorker(ctx, run)
	if err != nil {
		return endOf(ctx, err)
	}
	w.isBack = true
	if err = w.until(ctx, 0); err == nil {
		s.working.forget(w.run)
	}
	return endOf(ctx, err)
}

// worker is one call of work or of takeBack.
type worker struct {
	*plan
	with   *atWork
	isBack bool               // its parts are cancelled
	told   *wire.ErrorPayload // for what the run waits
	mounts [2]string          // where the disks of the roots are mounted
	isOld  bool               // that is from before the last part
	slash  map[compare.Side]string
	held   string // the condition for what waits for the answer to a brake, and its values
	values []any
}

func (s *Service) newWorker(ctx context.Context, run int64) (w *worker, err error) {
	w = &worker{slash: map[compare.Side]string{}}
	err = s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		w.plan, err = s.planOf(tx, run)
		return err
	})
	if err != nil {
		return nil, err
	}
	w.with = s.working.of(w.run)
	var open []wire.Brake
	for _, b := range w.run.brakes {
		if b.Answer != answerAccept {
			open = append(open, b.Brake)
		}
	}
	w.held, w.values = holdBack(run, open)
	return w, nil
}

// staysThere waits before each part until both roots are there and on their disks. The queue looks at the root of the target, and not at the original:
// without its disk each file of a part is not there any more, and says so. So at most one part finds that out, and not each of a million files.
func (w *worker) staysThere(ctx context.Context) error {
	for pause := looksAgain; w.isOld; pause = min(2*pause, triesAgain) {
		isAway, err := w.begins(ctx)
		if !isAway {
			w.isOld = false
			return err
		}
		reason := w.payloadOf(err)
		reason.Code, reason.Message = wire.CodePathNotFound, strings.TrimSuffix(reason.Message, compareAgain)
		w.says(reason)
		if err := w.rests(ctx, pause); err != nil {
			return err
		}
	}
	return nil
}

const compareAgain = "; compare again"

// begins looks at both roots once more, because the plan can have waited for days: they have to be there, on the disks of the look. Below them, only a disk
// on which something is to be done matters, because all kinds of programs mount something somewhere. isAway says that only a root is missing.
func (w *worker) begins(ctx context.Context) (isAway bool, err error) {
	for i, side := range lookSides {
		at, was, called := w.job.side(side), w.run.isAt(side), w.name(w.job, side)
		var now *identity
		err := w.asks(ctx, side, func(ctx context.Context) (err error) {
			if w.mounts[i], err = w.Files.Folder(ctx, at); err != nil {
				return err
			}
			for _, disk := range was.disksBelow() { // some are only mounted as long as somebody uses them
				_, _ = w.Files.Folder(ctx, w.at(side, belowRoot(at.Path, disk)))
			}
			if now, err = w.identityOf(ctx, at); err != nil {
				return err
			}
			w.slash[side], err = w.slashOf(ctx, w.with, w.job, side)
			return err
		})
		if e, isAnswer := errors.AsType[*wire.Error](err); isAnswer && ctx.Err() == nil {
			return isNoFolder(err), e.WithMessage(called + ": " + e.Message)
		}
		if err != nil {
			return false, err
		}
		others := was.others(now)
		switch {
		case len(others) == 0:
			continue
		case was.User != now.User:
			return false, wire.Errorf(wire.CodeChanged, "the user name for %s has changed since the comparison"+compareAgain, called)
		case others[0] == "":
			return true, wire.Errorf(wire.CodeChanged, "%s is on another disk than at the comparison"+compareAgain, called)
		}
		for _, place := range others {
			matters := false
			err := w.DB.Read(ctx, func(tx *sql.Tx) (err error) {
				where, args := inPlaces(w.run.n, []string{place})
				query, args := "SELECT 1 FROM entries WHERE run = ? AND state IN ('open', 'given') AND "+acts+" AND "+where, append([]any{w.run.n}, args...)
				if w.isOld { // what is in a part already says itself what is wrong, and what a brake holds is not done anyway
					query, args = query+" AND state = 'open' AND NOT "+w.held, append(args, w.values...)
				}
				matters, err = isThere(tx, query, args...)
				return err
			})
			if err != nil {
				return false, err
			}
			if matters {
				return false, wire.Errorf(wire.CodeChanged, "a disk in %s was connected or taken away since the comparison, at %q"+compareAgain, called, place)
			}
		}
	}
	return false, nil
}

// isAt is by what a side was known at the look.
func (r run) isAt(side compare.Side) *identity {
	if side == compare.B {
		return r.bIs
	}
	return r.aIs
}

// disksBelow are the places in a side at which other disks are mounted.
func (i *identity) disksBelow() (places []string) {
	if i == nil {
		return nil
	}
	for _, disk := range i.Disks {
		if disk.Inside != "" {
			places = append(places, disk.Inside)
		}
	}
	return places
}

// slashOf returns how a side writes a ／. Only its connection decides that, so nobody asks twice.
func (s *Service) slashOf(ctx context.Context, at *atWork, j job, side compare.Side) (string, error) {
	i := slices.Index(lookSides[:], side)
	at.mu.Lock()
	known := at.slashes[i]
	at.mu.Unlock()
	if known != nil {
		return *known, nil
	}
	rules, err := s.Files.Names(ctx, j.side(side))
	if err != nil {
		return "", err
	}
	at.mu.Lock()
	defer at.mu.Unlock()
	at.slashes[i] = &rules.Slash
	return rules.Slash, nil
}

// some are the rows of one step, all with one side.
type some struct {
	operation wire.Operation
	step      compare.Step
	side      compare.Side
	where     string
	args      []any
	isAFew    bool // where says which rows, so SQLite must not go through all that are open
	most      int
	bytes     int64 // that the things of one part have together at most, but for the first one; 0 is no limit
	atATime   int64 // the next part begins when fewer things of the last one are left; with 0, when it has ended
	// missing are the traces of files that have not come to this side, each with the path of one. Whatever has one of them stays.
	missing map[string]string
}

// all goes through the steps in their order. Each begins when the last part of the one before has ended: otherwise a copy would find its name still taken,
// or a deletion would come before a copy that can still fail.
//
// What the design calls the fourth step is two here. The copies that need no place to be made free come first, so whatever makes a place free has nothing
// in it that a copy still has to bring somewhere else.
func (w *worker) all(ctx context.Context) error {
	if err := w.until(ctx, 0); err != nil { // the parts of an earlier call, or of the last engine
		return err
	}
	for _, side := range w.changing() {
		theirs, ours := string(side)+" ->> '$.Entry.k'", string(otherSide(side))+" ->> '$.Entry.k'"
		// needs is for what has to make its place free: something of another kind has it, or any file in an object store, where nothing can be replaced with a
		// rename.
		needs := "(" + theirs + " IS NOT NULL AND " + theirs + " <> " + ours + ")"
		if !w.facts(side).Folders {
			needs = "(" + theirs + " IS NOT NULL)"
		}
		var roofs []int64 // the folders that take the place of a file. Whatever goes into them has to wait for that
		err := w.DB.Read(ctx, func(tx *sql.Tx) (err error) {
			roofs, err = list(tx, scanOne[int64], "SELECT n FROM entries WHERE run = ? AND grp IN ('kind', 'conflict') AND step = 'copy' AND side = ? AND "+ours+" = 'folder' AND "+needs, w.run.n, side)
			return err
		})
		if err != nil {
			return err
		}
		waits, roofed := "NOT "+needs, []any{}
		if len(roofs) > 0 {
			waits, roofed = waits+" AND folder NOT IN ("+foldersIn+")", append(roofed, pack(roofs))
		}
		for _, one := range []some{
			{operation: wire.OperationCopy, step: compare.StepCopy, where: ours + " = 'folder' AND " + waits, args: roofed},
			{operation: wire.OperationMove, step: compare.StepMove, where: "1", atATime: mostOpen},
			{operation: wire.OperationCopy, step: compare.StepCopy, where: ours + " <> 'folder' AND " + waits, args: roofed, atATime: mostOpen},
		} {
			one.side, one.most = side, mostThings
			if err := w.gives(ctx, one); err != nil {
				return err
			}
		}
		if err := w.makesRoom(ctx, side, ours, needs, waits, roofed); err != nil {
			return err
		}
		missing, err := w.missing(ctx, side, "1", nil)
		if err != nil {
			return err
		}
		if err := w.gives(ctx, some{operation: wire.OperationDelete, step: compare.StepDelete, side: side, where: "1", most: mostThings, atATime: mostOpen, missing: missing}); err != nil {
			return err
		}
	}
	return nil
}

// foldersIn are the folders at and below the entries with some numbers. The numbers are the only argument: JSON would change a path that is not UTF-8.
const foldersIn = `SELECT f.n FROM (SELECT k.run, CASE kf.path WHEN '' THEN '' ELSE kf.path || '/' END || k.key AS path
	FROM json_each(?) one CROSS JOIN entries k ON k.n = one.value JOIN folders kf ON kf.n = k.folder) roof
	JOIN folders f ON f.run = roof.run AND f.path >= roof.path AND f.path < roof.path || '0' AND (f.path = roof.path OR f.path > roof.path || '/')`

// ofFree is for the rows whose places are free now, and for what goes into the folders among them. Their numbers are the argument, three times.
const ofFree = ` AND n IN (SELECT value FROM json_each(?) UNION ALL SELECT e.n FROM entries e WHERE e.folder IN (` + foldersIn + `)) AND (result IS NOT NULL OR n NOT IN (SELECT value FROM json_each(?)))`

// makesRoom is for what has to make its place free. That goes to the trash first, and then the copies come, a few at a time.
func (w *worker) makesRoom(ctx context.Context, side compare.Side, ours, needs, waits string, roofed []any) error {
	missing, err := w.missing(ctx, side, waits, roofed)
	if err != nil {
		return err
	}
	// Those that somebody has stopped in the middle, or a crash, are first. A folder that is there can still lack what goes into it.
	var free []int64
	err = w.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		free, err = list(tx, scanOne[int64], "SELECT n FROM entries WHERE run = ?1 AND step = 'copy' AND side = ?2 AND "+needs+" AND (state = 'open' AND result IS NOT NULL OR state = 'done' AND "+ours+" = 'folder')", w.run.n, side)
		return err
	})
	if err != nil {
		return err
	}
	for last := int64(0); ; {
		if len(free) > 0 {
			copies := some{operation: wire.OperationCopy, step: compare.StepCopy, side: side, args: []any{pack(free), pack(free), pack(free)}, isAFew: true, most: mostThings}
			copies.where = ours + " = 'folder'" + ofFree
			if err := w.gives(ctx, copies); err != nil {
				return err
			}
			// The next places are made free while the last of these are on their way.
			copies.where, copies.atATime = ours+" <> 'folder'"+ofFree, mostOpen
			if err := w.givesAll(ctx, copies); err != nil {
				return err
			}
		}
		if err := w.until(ctx, mostOpen); err != nil {
			return err
		}
		var next int64
		free, next, err = w.part(ctx, some{operation: wire.OperationDelete, step: compare.StepCopy, side: side, where: needs + " AND result IS NULL", most: mostFreed, bytes: mostFreedBytes, missing: missing}, last)
		if err != nil {
			return err
		}
		if err := w.until(ctx, 0); err != nil || next == last {
			return err
		}
		last = next
	}
}

// missing returns the traces of all files that have not come to a side although the plan says so, because their step has failed or waits for the answer to a
// brake. What has the same trace there can be the last copy of one.
func (w *worker) missing(ctx context.Context, side compare.Side, where string, args []any) (missing map[string]string, err error) {
	err = w.DB.Read(ctx, func(tx *sql.Tx) error {
		missing = map[string]string{}
		return eachRow(ctx, tx, func(row scanner) error {
			var trace []byte
			var saved sql.NullString
			var found compare.Found
			err := row.Scan(&trace, &saved)
			if err == nil {
				err = damaged(unpackNull(saved, &found))
			}
			if err == nil && found.Entry != nil {
				missing[string(trace)] = w.inSide(otherSide(side), string(found.Entry.Path))
			}
			return err
		}, "SELECT trace, "+string(otherSide(side))+" FROM entries WHERE run = ? AND trace IS NOT NULL AND step IN ('copy', 'move') AND side = ? AND state <> 'done' AND "+where, append([]any{w.run.n, side}, args...)...)
	})
	return missing, err
}

// gives is givesAll, and waits for the end of the last part.
func (w *worker) gives(ctx context.Context, one some) error {
	if err := w.givesAll(ctx, one); err != nil {
		return err
	}
	return w.until(ctx, 0)
}

// givesAll makes the parts for all rows of a step, in the order of their numbers: a look finds a folder before what is in it.
func (w *worker) givesAll(ctx context.Context, one some) error {
	for last := int64(0); ; {
		if err := w.until(ctx, one.atATime); err != nil {
			return err
		}
		_, next, err := w.part(ctx, one, last)
		if err != nil || next == last {
			return err
		}
		last = next
	}
}

// part makes one part of the rows after the last one, and returns their numbers and the last row that it has looked at. If something is in the way, it says
// so and waits.
func (w *worker) part(ctx context.Context, one some, last int64) (keys []int64, next int64, err error) {
	if err := w.staysThere(ctx); err != nil {
		return nil, last, err
	}
	var id string
	for pause := looksAgain; ; pause = min(2*pause, triesAgain) {
		err = w.DB.Write(ctx, func(tx *sql.Tx) (err error) {
			id, keys, next, err = w.makes(tx, one, last)
			return err
		})
		if wire.CodeOf(err) != wire.CodeInUse {
			break
		}
		if _, _, err := w.looks(ctx); err != nil { // what has ended meanwhile
			return nil, last, err
		}
		w.says(w.orAll(w.payloadOf(err)))
		if err := w.rests(ctx, pause); err != nil {
			return nil, last, err
		}
	}
	if err != nil {
		return nil, last, err
	}
	w.says(nil)
	if id != "" {
		w.isOld = true
		w.Queue.Told(id)
	}
	return keys, next, nil
}

// makes is part in a transaction.
func (w *worker) makes(tx *sql.Tx, one some, last int64) (id string, keys []int64, next int64, err error) {
	most := one.most
	if w.working.most > 0 {
		most = min(most, w.working.most)
	}
	query, args := w.rowsOf(one, last, most)
	rows, err := list(tx, scanEntry, query, args...)
	if err != nil {
		return "", nil, last, err
	}
	part := queue.Part{Run: w.run.id, Operation: one.operation, Target: w.job.side(one.side), Other: w.job.side(otherSide(one.side)), Mount: w.mounts[slices.Index(lookSides[:], one.side)]}
	goals, bytes := map[int64]string{}, int64(0)
	next = last
	for i := range rows {
		e := &rows[i]
		if bytes += e.size; one.bytes > 0 && bytes > one.bytes && len(keys) > 0 {
			break
		}
		next = e.n
		if name, isLast, err := w.isLastCopy(tx, e, one); err != nil {
			return "", nil, last, err
		} else if isLast {
			if err := w.leavesLast(tx, e, one, name); err != nil {
				return "", nil, last, err
			}
			continue
		}
		thing, err := w.thing(tx, e, one, goals)
		if err != nil {
			return "", nil, last, err
		}
		part.Things, keys = append(part.Things, thing), append(keys, e.n)
	}
	if len(keys) == 0 {
		return "", nil, next, nil
	}
	if id, err = w.Queue.AddPart(tx, part); err != nil {
		return "", nil, last, err
	}
	_, err = tx.Exec("UPDATE entries SET state = 'given', transfer = ? WHERE n IN (SELECT value FROM json_each(?))", id, pack(keys))
	return id, keys, next, err
}

// rowsOf is the query for the rows of a step after the last one.
func (w *worker) rowsOf(one some, last int64, most int) (query string, args []any) {
	from := "entries INDEXED BY entries_to_do"
	if one.isAFew {
		from = "entries NOT INDEXED" // which leaves it the numbers of the rows
	}
	return "SELECT " + entryColumns + " FROM " + from + " WHERE run = ? AND state = 'open' AND step = ? AND side = ? AND whole = 0 AND n > ? AND " + one.where + " AND NOT " + w.held + " ORDER BY n LIMIT ?",
		slices.Concat([]any{w.run.n, one.step, one.side, last}, one.args, w.values, []any{most})
}

// thing is one step of the queue.
func (w *worker) thing(tx *sql.Tx, e *entry, one some, goals map[int64]string) (queue.Thing, error) {
	ours, theirs := e.on(otherSide(one.side)).Entry, e.on(one.side).Entry
	from := func(side compare.Side, s *compare.Saved) queue.Thing {
		return queue.Thing{Key: e.n, Kind: s.Kind, Source: w.at(side, string(s.Path)), Seen: s.Entry()}
	}
	if one.operation == wire.OperationDelete {
		return from(one.side, theirs), nil
	}
	goal, err := w.goal(tx, e, one.side, goals)
	if err != nil {
		return queue.Thing{}, err
	}
	var thing queue.Thing
	if one.operation == wire.OperationMove {
		old, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", e.other))
		if err != nil {
			return thing, err
		}
		thing = from(one.side, old.on(one.side).Entry)
	} else {
		thing = from(otherSide(one.side), ours)
		if theirs != nil && theirs.Kind == ours.Kind && e.result == nil { // otherwise it is in the trash already
			thing.Old = new(theirs.Entry())
		}
	}
	thing.Path = goal
	return thing, nil
}

// goal is the path that something gets at a side: what is there keeps its spelling.
func (w *worker) goal(tx *sql.Tx, e *entry, side compare.Side, goals map[int64]string) (string, error) {
	ours, theirs := e.on(otherSide(side)).Entry, e.on(side).Entry
	if theirs != nil && theirs.Kind == ours.Kind {
		return string(theirs.Path), nil
	}
	folder, err := w.goalOf(tx, e.folder, side, goals)
	return joined(folder, names.WriteSlash(lastName(ours), w.slash[side])), err
}

// goalOf is goal for a folder.
func (w *worker) goalOf(tx *sql.Tx, n int64, side compare.Side, goals map[int64]string) (string, error) {
	if path, isKnown := goals[n]; isKnown {
		return path, nil
	}
	f, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", n))
	if err != nil {
		return "", err
	}
	path := ""
	switch at := f.at(side); {
	case at != nil:
		path = *at
	case f.above == 0 || f.at(otherSide(side)) == nil:
		return "", damaged(fmt.Errorf("no side has the folder %q", f.path))
	default:
		above, err := w.goalOf(tx, f.above, side, goals)
		if err != nil {
			return "", err
		}
		_, name := lastOfPath(*f.at(otherSide(side)))
		path = joined(above, names.WriteSlash(name, w.slash[side]))
	}
	goals[n] = path
	return path, nil
}

// isLastCopy reports whether a file that has not come to this side can be the one that is to go, or one of those in the folder that is to go. It returns the
// name of that file. If two of them take the place of each other, each would wait for the other, so makesRoom does not have those among the missing ones.
func (w *worker) isLastCopy(tx *sql.Tx, e *entry, one some) (name string, isLast bool, err error) {
	if len(one.missing) == 0 {
		return "", false, nil
	}
	if e.step == compare.StepDelete {
		if name, isLast = one.missing[e.trace]; isLast && e.trace != "" {
			return name, true, nil
		}
	} else if print, had := e.knownPrint(otherSide(one.side)); had && e.isKind() {
		if name, isLast = one.missing[compare.Trace(print)]; isLast {
			return name, true, nil
		}
	}
	if kindOf(e.on(one.side)) != wire.Folder {
		return "", false, nil
	}
	in, err := w.below(tx, e)
	if err != nil {
		return "", false, err
	}
	where, args := in.where(w.run.n)
	err = eachRow(w.ctx, tx, func(row scanner) error {
		var trace []byte
		err := row.Scan(&trace)
		if found, is := one.missing[string(trace)]; is {
			name, isLast = found, true
		}
		return err
	}, "SELECT trace FROM entries WHERE "+where+" AND whole = ? AND trace IS NOT NULL", append(args, e.n)...)
	return name, isLast, err
}

// below is everything in the folder of a row.
func (w *worker) below(tx *sql.Tx, e *entry) (area, error) {
	var path string
	err := tx.QueryRow("SELECT path FROM folders WHERE n = ?", e.folder).Scan(&path)
	return area{path: joined(path, e.key)}, err
}

// leavesLast leaves something at its place because it can be the last copy of a file. The next run asks again.
func (w *worker) leavesLast(tx *sql.Tx, e *entry, one some, name string) error {
	why := queue.Result{State: wire.ItemCancelled, Error: &wire.ErrorPayload{Code: wire.CodeNotCopied, Message: fmt.Sprintf("it can be the last copy of “%s”, which has not come to this side", name)}}
	if kindOf(e.on(one.side)) == wire.Folder {
		why.Error.Message = fmt.Sprintf("something in it can be the last copy of “%s”, which has not come to this side", name)
	}
	if _, err := tx.Exec("UPDATE entries SET state = 'left', result = ? WHERE n = ?", pack(why), e.n); err != nil {
		return err
	}
	_, err := w.cannotCome(tx, e, entryLeft, one.side)
	return err
}

// cannotCome is for what was to go into a folder that is not there now. Nobody has to ask a server for each of thousands of files to find that out.
func (w *worker) cannotCome(tx *sql.Tx, e *entry, state string, side compare.Side) (rows int64, err error) {
	folder := e.on(otherSide(side))
	if e.step != compare.StepCopy || kindOf(folder) != wire.Folder {
		return 0, nil
	}
	in, err := w.below(tx, e)
	if err != nil {
		return 0, err
	}
	why := queue.Result{State: wire.ItemCancelled, Error: &wire.ErrorPayload{Code: wire.CodeChanged, Message: fmt.Sprintf("the folder “%s” is not in %s, so nothing could go into it", w.inSide(otherSide(side), string(folder.Entry.Path)), w.name(w.job, side))}}
	if state == entryFailed {
		why.State = wire.ItemFailed
	}
	where, args := in.where(w.run.n)
	result, err := tx.Exec("UPDATE entries SET state = ?, result = ? WHERE "+where+" AND state = 'open' AND result IS NULL AND whole = 0 AND step IN ('copy', 'move') AND side = ?", append(append([]any{state, pack(why)}, args...), side)...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// says tells for what the run waits, or with nil that it goes on.
func (w *worker) says(reason *wire.ErrorPayload) {
	if (reason == nil) == (w.told == nil) && (reason == nil || reason.Code == w.told.Code && reason.Message == w.told.Message) {
		return
	}
	w.told = reason
	w.waits(w.run.n, reason)
}

// rests waits until there is news about the transfers, but not for ever.
func (w *worker) rests(ctx context.Context, most time.Duration) error {
	timer := time.NewTimer(most)
	defer timer.Stop()
	select {
	case <-w.with.wake:
	case <-timer.C:
	case <-ctx.Done():
	}
	return ctx.Err()
}

// until waits until fewer than most things of the parts are left, or with 0 until there is no part any more. It takes the results of those that have ended.
func (w *worker) until(ctx context.Context, most int64) error {
	for pause := looksSoon; ; pause = min(2*pause, looksAgain) {
		left, reason, err := w.looks(ctx)
		if err != nil {
			return err
		}
		if w.says(reason); left == 0 || left < most {
			return nil
		}
		if err := w.rests(ctx, pause); err != nil {
			return err
		}
	}
}

// looks takes what has ended, and returns how many things are left, and for what they wait.
func (w *worker) looks(ctx context.Context) (left int64, reason *wire.ErrorPayload, err error) {
	w.with.mu.Lock()
	stops := w.with.stops
	w.with.mu.Unlock()
	if stops != nil && !w.isBack {
		return 0, nil, stops
	}
	parts, err := w.Queue.Parts(ctx, w.run.id)
	if err != nil {
		return 0, nil, err
	}
	for _, part := range slices.Backward(parts) { // the oldest first
		hasEnded := func() bool { return part.State == wire.TransferFinished || part.State == wire.TransferCancelled }
		if w.isBack && !hasEnded() {
			part, err = w.Queue.Cancel(ctx, part.ID)
			if wire.CodeOf(err) == wire.CodeNotFound {
				continue
			}
			if err != nil {
				return 0, nil, err
			}
		}
		if !hasEnded() {
			f := part.Files // without its folders
			left, reason = left+max(1, f.Total-f.Done-f.Skipped-f.Failed), cmp.Or(reason, w.ofPart(w.job, part.Reason))
			continue
		}
		switch err := w.takes(ctx, part); {
		case wire.CodeOf(err) == wire.CodeInUse: // something of it can still be at work at a server
			left, reason = left+1, cmp.Or(reason, w.payloadOf(err))
		case err != nil:
			return 0, nil, err
		}
	}
	return left, reason, nil
}

// takes writes the results of a part into the rows, in the transaction that removes the part.
func (w *worker) takes(ctx context.Context, part wire.Transfer) error {
	err := w.DB.Write(ctx, func(tx *sql.Tx) error {
		if w.run.givesUp {
			if err := w.Queue.GiveUp(tx, part.ID); err != nil {
				return err
			}
		}
		// First, because the transfer goes. With an error, all of this is undone.
		if err := w.marksTrash(tx, part.ID); err != nil {
			return err
		}
		results, err := w.Queue.TakePart(tx, part.ID)
		if err != nil {
			return err
		}
		var sum counts
		for i := range results {
			e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", results[i].Key))
			if err != nil {
				return err
			}
			if err := w.ended(tx, &e, results[i], part.Operation, &sum); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`UPDATE runs SET numbers = json_set(numbers, '$.steps.done', numbers ->> '$.steps.done' + ?, '$.steps.failed', numbers ->> '$.steps.failed' + ?,
			'$.bytes.done', numbers ->> '$.bytes.done' + ?) WHERE n = ?`, sum.done, sum.failed, sum.bytes, w.run.n)
		return err
	})
	if err != nil {
		return err
	}
	w.with.mu.Lock()
	delete(w.with.bytes, part.ID)
	w.with.mu.Unlock()
	w.Queue.Told(part.ID)
	w.news(w.run.n)
	return nil
}

// counts are steps that have ended.
type counts struct{ done, failed, bytes int64 }

// marksTrash writes down of everything that a part has put into the trash whose it is, and keeps the warnings of the part: both would go with the transfer.
// Nor would anybody hear then of the unfinished copies that TakePart leaves behind.
func (w *worker) marksTrash(tx *sql.Tx, id string) error {
	_, err := tx.Exec(`UPDATE trash SET run = ?1, job = ?2, job_age = (SELECT age FROM jobs WHERE id = ?2), now_path = path WHERE transfer = (SELECT n FROM transfers WHERE id = ?3) AND run = ''`,
		w.run.id, w.job.id, id)
	if err != nil {
		return err
	}
	var warned, noted string
	var n, more int64
	err = tx.QueryRow("SELECT t.n, t.warnings, t.more_warnings, r.notes FROM transfers t, runs r WHERE t.id = ? AND r.n = ?", id, w.run.n).Scan(&n, &warned, &more, &noted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	var warnings, notes []string
	if err == nil {
		err = damaged(json.Unmarshal([]byte(warned), &warnings), json.Unmarshal([]byte(noted), &notes))
	}
	if err == nil {
		var left []string
		left, err = list(tx, func(row scanner) (string, error) {
			var side compare.Side
			var path, id string
			var isParts bool
			err := row.Scan(&side, &path, &id, &isParts)
			if isParts {
				return fmt.Sprintf("The parts of an unfinished copy of “%s” may still be in the bucket of %s, where no list of files shows them, and they can cost money.", w.inSide(side, path), w.name(w.job, side)), err
			}
			return fmt.Sprintf("An unfinished copy of “%s” may still be in %s, with “%s” in its name.", w.inSide(side, path), w.name(w.job, side), id), err
		}, "SELECT e.side, u.target_path, u.id, coalesce(u.half ->> '$.parts', '') <> '' FROM (SELECT * FROM uploads WHERE "+queue.Rests+") u JOIN items i ON i.n = u.item JOIN entries e ON e.n = i.entry WHERE i.transfer = ? ORDER BY u.n", n)
		warnings = append(warnings, left...)
	}
	if err != nil || len(warnings) == 0 {
		return err
	}
	const rest = "There were more warnings than are shown here. The log of the engine has all of them."
	had := len(notes)
	for _, text := range warnings {
		if len(notes) < mostNotes && !slices.Contains(notes, text) {
			notes = append(notes, text)
		} else if !slices.Contains(notes, text) {
			more++
		}
	}
	if more > 0 && !slices.Contains(notes, rest) {
		notes = append(notes, rest)
	}
	if len(notes) == had {
		return nil
	}
	_, err = tx.Exec("UPDATE runs SET notes = ? WHERE n = ?", packList(notes), w.run.n)
	return err
}

// ended writes down what has become of one row.
func (w *worker) ended(tx *sql.Tx, e *entry, r queue.Result, operation wire.Operation, sum *counts) error {
	isRoom := operation == wire.OperationDelete && e.step != compare.StepDelete // it has only made its place free
	isGone := operation == wire.OperationDelete && (r.State == wire.ItemDone || r.Trash != "")
	state := entryFailed
	switch {
	case r.State == wire.ItemFailed:
		sum.failed++
	case r.State == wire.ItemCancelled && r.Trash == "": // as if nobody had begun it. If its place is free already, it still has that result
		_, err := tx.Exec("UPDATE entries SET state = 'open', transfer = '' WHERE n = ?", e.n)
		return err
	case isRoom, r.State == wire.ItemCancelled && !isGone: // the old version is in the trash, and the new one has not come yet
		state, r.State = entryOpen, wire.ItemCancelled
	default:
		state, r.State = entryDone, wire.ItemDone
		sum.done++
		if operation == wire.OperationCopy && kindOf(e.on(otherSide(e.to))) == wire.File {
			sum.bytes += e.size
		}
	}
	if e.result != nil {
		r.Trash = cmp.Or(r.Trash, e.result.Trash)
	}
	if _, err := tx.Exec("UPDATE entries SET state = ?, result = ?, transfer = '' WHERE n = ?", state, pack(r), e.n); err != nil {
		return err
	}
	if operation == wire.OperationCopy && state == entryDone && r.Trash != "" && kindOf(e.on(compare.A)) == wire.File && kindOf(e.on(compare.B)) == wire.File {
		// In an object store, the old file made its place free by itself. Since the new one is there, it is an old version, and nothing that was deleted:
		// whoever puts back what a run has deleted does not mean it, and would get it as a second file beside the new one.
		if _, err := tx.Exec("UPDATE trash SET replaced = 1 WHERE id = ?", r.Trash); err != nil {
			return err
		}
	}
	if state == entryFailed {
		rows, err := w.cannotCome(tx, e, entryFailed, e.to)
		if sum.failed += rows; err != nil {
			return err
		}
	}
	if isGone && kindOf(e.on(e.to)) == wire.Folder { // what is in it went with it, also if somebody has found something new there after that
		in, err := w.below(tx, e)
		if err != nil {
			return err
		}
		along, why := entryDone, any(nil)
		if state == entryFailed {
			along, why = entryFailed, pack(queue.Result{State: wire.ItemFailed, Error: r.Error, Trash: r.Trash, IsUnclear: r.IsUnclear})
		}
		where, args := in.where(w.run.n)
		if _, err := tx.Exec("UPDATE entries SET state = ?, result = ? WHERE "+where+" AND whole = ? AND step = 'delete' AND state = 'open'", append(append([]any{along, why}, args...), e.n)...); err != nil {
			return err
		}
	}
	if operation == wire.OperationMove && state == entryDone {
		return w.renamesOld(tx, e)
	}
	return nil
}

// renamesOld lets the old versions of a file that has another name now belong to that one.
func (w *worker) renamesOld(tx *sql.Tx, e *entry) error {
	old, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", e.other))
	if err != nil {
		return err
	}
	goal, err := w.goal(tx, e, e.to, map[int64]string{})
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE trash SET now_path = ? WHERE job = ? AND job <> '' AND connection = ? AND now_path = ?", goal, w.job.id, w.job.side(e.to).Connection, string(old.on(e.to).Entry.Path))
	return err
}

// withParts adds what the parts of a run have done so far to its numbers, which only know those that have ended. Both are from one transaction, so
// nothing counts twice. Of a run that is ending, it also says what the server can still do.
func (s *Service) withParts(tx *sql.Tx, r run) (run, error) {
	isEnding := r.stage == stageClosing && r.result != ""
	if r.stage != stageWorking && !isEnding {
		return r, nil
	}
	if isEnding {
		var err error
		if r.unanswered, err = s.Queue.Unanswered(tx, r.id); err != nil {
			return r, err
		}
		if r.unanswered != nil {
			for i, id := range r.unanswered.Servers {
				r.unanswered.Servers[i] = s.Files.Label(id)
			}
		}
	}
	s.working.mu.Lock()
	at := s.working.runs[r.id]
	s.working.mu.Unlock()
	err := eachRow(s.ctx, tx, func(row scanner) error {
		var id string
		var isCopy bool
		var done, failed, bytes int64
		if err := row.Scan(&id, &isCopy, &done, &failed, &bytes); err != nil {
			return err
		}
		if isCopy && at != nil {
			at.mu.Lock()
			bytes = max(bytes, at.bytes[id])
			at.mu.Unlock()
		}
		n := &r.numbers
		n.Steps.Done, n.Steps.Failed, n.Bytes.Done = n.Steps.Done+done, n.Steps.Failed+failed, min(n.Bytes.Done+bytes, max(n.Bytes.Total, n.Bytes.Done))
		return nil
	}, `SELECT t.id, t.operation = 'copy', sum(i.state = 'done' AND (t.operation <> 'delete' OR e.step = 'delete')), sum(i.state IN ('failed', 'skipped')),
			sum(iif(t.operation = 'copy' AND i.state = 'done' AND i.kind = 'file', e.size, 0))
		FROM transfers t JOIN items i ON i.transfer = t.n JOIN entries e ON e.n = i.entry WHERE t.origin = ? AND t.origin <> '' GROUP BY t.id`, wire.RunOrigin+r.id)
	return r, err
}
