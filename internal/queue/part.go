package queue

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for the runs that compare two folders and make them the same, see docs/design/sync.md, sections 4 and 11. A part of a run is a
// transfer with its own origin. It has the gates, proofs, pauses and crashes of every transfer, and differs from one of a person in this:
//
//   - Its things are known already, each with its kind and its place, so nobody reads a source, and no two of them are in one folder of the plan.
//   - Each goes exactly to its place. If anything but the file of the plan is there, the thing has failed with "changed", at once and without
//     another try, and never gets the name "name (2)".
//   - Right before something goes to the trash or gets another place, the run looks once more, see Checks.
//   - What a step has found out is kept until the run has taken it, see TakePart.

// Part is some work of a run.
type Part struct {
	Run       string         // its id, see wire.RunOrigin
	Operation wire.Operation // copy, move or delete
	// Target is the root of the side that changes. For a delete it does not go into transfers.target_connection: findWork would take that for a
	// move between connections.
	Target wire.Location
	Other  wire.Location // the root of the other side. Checks ask there too, so each step needs its server
	Mount  string        // where the disk of Target is mounted, as Files.Folder has told the run
	Things []Thing       // up to 1,000; each is an item of its own, with place and parent 0
}

// Thing is one step of a run.
type Thing struct {
	Key    int64          // of the row in entries. Checks and Result have it too
	Kind   wire.EntryKind // a copy only makes a folder, and copies nothing in it
	Source wire.Location
	Seen   wire.Entry // what is at the source by the plan
	Path   string     // where it goes, in the connection of Target; "" for a delete
	// Old is the only file that a copy may replace, and nil if the name has to be free.
	Old *wire.Entry
}

// Result is how a thing has ended.
type Result struct {
	Key   int64              `json:"-"`
	State wire.ItemState     `json:"state"` // done, failed or cancelled
	Error *wire.ErrorPayload `json:"error,omitempty"`
	Trash string             `json:"trash,omitempty"` // the id of the entry of what was deleted or replaced, also if the step has failed after that
	// IsUnclear says that nobody knows whether the thing of that entry is in the trash, or whether all of it is.
	IsUnclear bool `json:"unclear,omitempty"`
	// Source and Target are only for the copy of a file that is done: the source as it was read, with the stamp of the plan as long as it was still
	// that file, and the copy as the target shows it. Target is nil if nobody has looked, so nobody knows with what the next list is to be compared.
	Source *compare.Saved `json:"source,omitempty"`
	Target *compare.Saved `json:"target,omitempty"`
	SHA256 string         `json:"sha256,omitempty"` // of the content, see Receipt.Content
}

// Checks looks for a run right before and right after something goes to the trash or gets another place. An outage closes the gate, as for
// every other call of a step.
type Checks interface {
	// Before returns nil only if everything is as the plan has it. Nothing has happened after an error. With path_not_found, the root of a side is
	// not there or is on another disk: nothing has failed, and the part waits. After changed and in_use there is no other try.
	Before(ctx context.Context, key int64) error
	// After looks into a folder in the trash. After an error the entry there is "unproven", as that of a move between connections.
	After(ctx context.Context, key int64, place wire.Location) error
}

// Facts are what a connection says about the files at a place.
type Facts struct {
	wire.SideFacts
	// OneByOne says that Files.Detail knows more than a list: the time that a copy keeps, or a hash.
	OneByOne bool
	// ReadOnly says for people why Writes is false, if that is not the server but this program: it only reads in a vault of Cryptomator, for example.
	ReadOnly error `json:"-"`
}

// Disk is a disk of this computer on which files of a folder are.
type Disk struct {
	Inside string `json:"inside"`          // "" for that of the folder itself, or the path below it at which another one is mounted
	ID     string `json:"id"`              // the UUID of the file system; without one, its type and its source
	Vague  bool   `json:"vague,omitempty"` // another disk can have the same ID
}

// exactly is the rule of a part for a name that is taken, in the column on_conflict. No client can send it.
const exactly = "exactly"

// isPart reports whether the transfer is a part of a run.
func (t transfer) isPart() bool { return strings.HasPrefix(t.origin, wire.RunOrigin) }

// partsOfRuns are the numbers of all parts.
const partsOfRuns = "SELECT n FROM transfers WHERE origin <> '' AND origin GLOB '" + wire.RunOrigin + "*'"

// otherSide is Part.Other in the database.
type otherSide struct {
	wire.Location
	Mount string `json:"mount,omitempty"` // of its disk, as the part has first seen it
}

// bothSides are the places of a question of the run about something at a place of the side that changes.
func (t transfer) bothSides(at wire.Location) []wire.Location {
	if t.other == nil {
		return []wire.Location{at}
	}
	return []wire.Location{t.other.Location, at}
}

// canReplace is replaces for one item. Of a part, only that can replace something of which the plan says so.
func (t transfer) canReplace(it item) bool { return t.replaces() && (!t.isPart() || it.overOld()) }

// errTaken is what a thing of a part gets if its name is not as the plan has it.
func errTaken(at wire.Location) error {
	return wire.Errorf(wire.CodeChanged, "something else has the name %q since the comparison, so nothing was done with it", shown(at))
}

// Use sets who checks the steps of parts. Before it, and after Use(nil), no step of a part begins, and only what has begun comes to its end.
func (s *Service) Use(c Checks) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checks = c
	s.nudge()
}

// Told is called when a transaction with AddPart or TakePart has ended. It wakes the scheduler, which would not see the part before, and sends the
// events.
func (s *Service) Told(ids ...string) {
	for _, id := range ids {
		s.changed(id)
	}
	s.nudge()
}

// Parts returns the parts of a run that nobody has taken yet, the newest first.
func (s *Service) Parts(ctx context.Context, run string) ([]wire.Transfer, error) {
	return s.views(ctx, "WHERE origin = ? AND origin <> '' ORDER BY n DESC", wire.RunOrigin+run) // the second condition is that of the index
}

// AddPart makes the transfer in a transaction of the caller. in_use names the transfer that is in the way, or the changes of a program that
// were not sent yet. The parts of one run are never in the way of each other.
func (s *Service) AddPart(tx *sql.Tx, p Part) (id string, err error) {
	q := request{transfer: transfer{operation: p.Operation, onConflict: exactly, origin: wire.RunOrigin + p.Run, target: p.Target,
		mount: sql.NullString{String: p.Mount, Valid: true}, other: &otherSide{Location: p.Other}}, chosen: []wire.Location{}, of: s.covering()}
	if p.Run == "" || len(p.Things) == 0 {
		return "", wire.Errorf(wire.CodeInternal, "a part needs its run and something to do")
	}
	for _, thing := range p.Things {
		if thing.Key == 0 {
			return "", wire.Errorf(wire.CodeInternal, "a thing of a part needs its row")
		}
		it := item{state: queued, entry: thing.Key, source: thing.Source, targetPath: thing.Path, size: thing.Seen.Size, mtime: thing.Seen.MTime}
		switch {
		case p.Operation == wire.OperationCopy && thing.Kind == wire.Folder:
			it.how, it.kind, it.state, it.size, it.mtime = byCopy, dir, stateMake, nil, nil
		case p.Operation == wire.OperationCopy:
			it.how, it.kind, it.result = byCopy, file, &Result{Source: compare.Save(thing.Seen)}
			if thing.Old != nil {
				it.seen = seenInPlan(*thing.Old, wire.File)
			}
		case p.Operation == wire.OperationMove:
			it.how, it.kind, it.seen = byMove, storedKind(thing.Kind), seenInPlan(thing.Seen, thing.Kind)
		case p.Operation == wire.OperationDelete:
			it.how, it.kind, it.seen = toTrash, storedKind(thing.Kind), seenInPlan(thing.Seen, thing.Kind)
			_, it.targetPath = split(thing.Source.Path) // see moves
		default:
			return "", wire.Errorf(wire.CodeInternal, "a part cannot %s", p.Operation)
		}
		q.items = append(q.items, it)
	}
	if p.Operation == wire.OperationDelete {
		q.target, q.asked = wire.Location{}, &p.Target
	}
	q.use()
	if err := q.refuse(tx); err != nil {
		return "", err
	}
	id = "t_" + strings.ToLower(rand.Text()[:12])
	return id, s.insert(tx, id, &q)
}

// seenInPlan is what an item remembers of something in the plan.
func seenInPlan(e wire.Entry, kind wire.EntryKind) seen {
	s := seenAs(e)
	s.Kind, s.Stamp = kind, e.Stamp
	return s
}

// TryAgain is for a run that somebody lets go on, as Resume is for a transfer: what is left of its parts does not wait for the time of its next look. After a
// server that has not answered, that can be half a minute, and by now the server can be back. When nobody can know the end of a request yet, the look says so again.
func (s *Service) TryAgain(ctx context.Context, run string) error {
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		return exec(tx, sqlf("UPDATE uploads SET not_before = 0 WHERE not_before > 0 AND transfer IN (SELECT n FROM transfers WHERE origin = ?)", wire.RunOrigin+run))
	})
	if err != nil {
		return NoRoom(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nudge()
	return nil
}

// restStays is for how long a cancelled part waits until what its unfinished copies have left at the target is deleted.
const restStays = 10 * time.Minute

// Rests is a condition for uploads: those of which only an unfinished copy can be left.
const Rests = "item <> 0 AND step = '" + byCopy + "' AND receipt IS NULL"

// TakePart returns the results of a part that has ended, in the order of its things, and removes its transfer and its items in the same
// transaction. in_use: something of it can still be at work at the server. As long as that does not answer, nobody can say more, also after a
// cancellation. But an unfinished copy changes nothing that a run has to know. If its server or its disk is gone for good, the run would never end,
// so after a while the queue goes on with that alone, as with the rest of a transfer that was removed. Told belongs behind the transaction.
func (s *Service) TakePart(tx *sql.Tx, id string) ([]Result, error) {
	t, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
	switch {
	case errors.Is(err, sql.ErrNoRows) || err == nil && !t.isPart():
		return nil, errUnknown(id)
	case err != nil:
		return nil, err
	case t.state != finished && t.state != cancelled:
		return nil, inUse(id, "this part of the run has not ended")
	}
	isOld := t.state == cancelled && t.finishedAt != nil && time.Since(*t.finishedAt).Abs() >= restStays // or somebody has set the clock back
	rests, err := list(tx, scanUpload, "SELECT "+uploadColumns+" FROM uploads WHERE transfer = ? AND NOT (? AND "+Rests+") ORDER BY n LIMIT 1", t.n, isOld)
	if err != nil {
		return nil, err
	}
	if len(rests) > 0 {
		pending, err := s.pendingIn(tx, rests[0])
		return nil, cmp.Or(err, inUse(id, "%s", pending))
	}
	s.mu.Lock()
	isBusy := false // a step can have made a folder, for example, of which no row says so
	for r := range s.runs {
		isBusy = isBusy || r.transfer == t.n && t.state == cancelled && !r.isGivenUp.Load()
	}
	s.mu.Unlock()
	if isBusy {
		return nil, inUse(id, "a step of this part of the run has not ended")
	}
	type entry struct {
		id        string
		isUnclear bool // nobody knows whether it is there, or only some of its copies can be, see notUndone
	}
	trashed := map[int64]entry{} // by the item, only the first one: after that, somebody else has made the file again
	_, err = list(tx, func(row scanner) (n int64, err error) {
		var one entry
		if err = row.Scan(&n, &one.id, &one.isUnclear); err == nil && trashed[n].id == "" {
			trashed[n] = one
		}
		return n, err
	}, "SELECT item, id, EXISTS (SELECT 1 FROM doubts WHERE doubts.id = trash.id) OR way <> '' AND objects IS NULL FROM trash WHERE transfer = ? AND upload = 0 ORDER BY n", t.n)
	if err != nil {
		return nil, err
	}
	results, err := list(tx, func(row scanner) (one Result, err error) {
		var n int64
		var state string
		var reason, saved sql.NullString
		if err = row.Scan(&n, &one.Key, &state, &reason, &saved); err != nil {
			return one, err
		}
		key := one.Key
		if state == done && saved.Valid {
			err = damaged(json.Unmarshal([]byte(saved.String), &one))
		}
		one.Key, one.Trash = key, trashed[n].id
		one.IsUnclear = state != done && trashed[n].isUnclear
		switch state {
		case done:
			one.State = wire.ItemDone
		case failed, skipped: // a run has no word for something that the target cannot have
			one.State = wire.ItemFailed
			var reasonErr error
			one.Error, reasonErr = unpackReason(reason)
			err = damaged(reasonErr)
		default:
			one.State = wire.ItemCancelled
			if one.IsUnclear { // all of it is where it was
				one.Trash, one.IsUnclear = "", false
			}
		}
		return one, err
	}, "SELECT n, entry, state, error, result FROM items WHERE transfer = ? ORDER BY n", t.n)
	if err != nil {
		return nil, err
	}
	return results, exec(tx,
		sqlf("DELETE FROM items WHERE transfer = ?", t.n),
		sqlf("DELETE FROM sources WHERE transfer = ?", t.n),
		sqlf("DELETE FROM transfers WHERE n = ?", t.n))
}

func packResult(r *Result) any {
	if r == nil {
		return nil
	}
	return packJSON(r)
}

// saveResult keeps what a run needs of a copy, in the transaction in which its item is done. Until then, the item has the source as the plan or
// the last look has it.
func saveResult(tx *sql.Tx, u upload, receipt Receipt) error {
	var one Result
	var saved sql.NullString
	err := tx.QueryRow("SELECT entry, result FROM items WHERE n = ?", u.item).Scan(&one.Key, &saved)
	if errors.Is(err, sql.ErrNoRows) || err == nil && one.Key == 0 {
		return nil
	}
	if err == nil && saved.Valid {
		err = damaged(json.Unmarshal([]byte(saved.String), &one))
	}
	if err != nil {
		return err
	}
	read := u.Seen
	if last := one.Source; last != nil && isSamePrint(last.Entry(), read) {
		read.Stamp = last.Stamp // if the content was changed since, the next look finds another stamp, and the file is copied once more
	}
	one.State, one.Source, one.Target, one.SHA256 = wire.ItemDone, compare.Save(read), receipt.Shown, receipt.Content()
	return exec(tx, sqlf("UPDATE items SET result = ? WHERE n = ?", packJSON(one), u.item))
}

// shownNow is for a server that does not keep the times of files. Some of those do a rename as a copy, and then a file has another time under its name than
// the receipt says: the next look of the run would take it for one that somebody has changed, each time. So it is looked at once more. Only if its
// content is still that of the copy does the new time count, because somebody can have saved it since. Without an answer, the receipt stays as it is.
func (s *Service) shownNow(r *run, t transfer, u upload, receipt Receipt) Receipt {
	if !t.isPart() || receipt.Committed || receipt.Shown == nil || receipt.Shown.Stamp != "" || receipt.Shown.Size == nil {
		return receipt
	}
	var facts Facts
	err := s.ask(s.ctx, r, func() (err error) {
		facts, err = s.files.Facts(s.ctx, u.Target)
		return err
	}, u.Target)
	if err != nil || facts.KeepsTimes {
		return receipt
	}
	found, err := s.lookAt(s.ctx, r, u.Target)
	if err != nil || isSamePrint(found, receipt.Shown.Entry()) {
		return receipt
	}
	if isCopy, err := s.hasContent(s.ctx, r, u.Target, found, *receipt.Shown.Size, receipt.Content()); err == nil && isCopy {
		receipt.Shown = compare.Save(found)
	}
	return receipt
}

// isSamePrint reports whether two looks have shown the same size and the same time.
func isSamePrint(a, b wire.Entry) bool {
	return packSize(a.Size) == packSize(b.Size) && packTime(a.MTime) == packTime(b.MTime)
}

// checksNow returns who checks the steps of parts, or nil.
func (s *Service) checksNow() Checks {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checks
}

// asksRun is for a thing of a part that is to go to the trash or to get another place. After it comes the look at the thing itself, and then the
// rename: what somebody saves there meanwhile is not in the plan, and to read a whole folder can take the run minutes. So the folder in the trash
// is made before all that.
func (s *Service) asksRun(ctx context.Context, r *run, t transfer, it item) error {
	if t.mount.String != "" {
		if err := s.needSide(ctx, r, t); err != nil {
			return err
		}
	}
	if err := s.hasNoLink(ctx, r, t, it); err != nil { // or the folder in the trash would be made behind it
		return err
	}
	if it.how == toTrash {
		if _, err := s.trashFolder(ctx, r, t, above(it.source)); err != nil {
			return err
		}
	}
	if err := s.checkedBefore(ctx, r, t, it); err != nil {
		return err
	}
	return s.hasNoLink(ctx, r, t, it)
}

// noLinkFor is for how long a part believes that a folder is no link. Most of its things are in a few folders, and nobody wants to ask again for each.
const noLinkFor = time.Minute

// hasNoLink is isInside for both places of something that is to go to the trash or to get another place. A folder must not be a link itself: only that
// would go, and what the plan has seen in it would stay where it is.
func (s *Service) hasNoLink(ctx context.Context, r *run, t transfer, it item) error {
	err := s.isInside(ctx, r, t, it.source, !holdsNothing(it.kind))
	if err == nil && it.how == byMove {
		err = s.isInside(ctx, r, t, above(it.goal(t)), true) // nothing has the new name yet, so that tells nothing about its folder
	}
	return err
}

// isInside returns changed if a folder on the way from the root of the side to a place is a symbolic link by now, or with isFolder the thing itself. The
// plan leaves alone what is behind one, but it can have waited for days since. The folder would change to which the link leads.
func (s *Service) isInside(ctx context.Context, r *run, t transfer, at wire.Location, isFolder bool) error {
	root, names := t.askedTarget().Path, strings.Split(at.Path, "/")
	if at.Path == root {
		return nil // somebody has chosen that one
	}
	first, last := 1, len(names)-1
	if root != "" {
		first += strings.Count(root, "/") + 1
	}
	if isFolder {
		last++
	}
	for i := first; i <= last; i++ {
		folder, child, isLink := wire.Location{Connection: at.Connection, Path: strings.Join(names[:i], "/")}, "", false
		if i < len(names) {
			child = names[i]
		}
		s.mu.Lock()
		m := s.memory[t.n]
		isKnown := m != nil && time.Since(m.noLinks[folder]) < noLinkFor
		s.mu.Unlock()
		if isKnown {
			continue
		}
		err := s.ask(ctx, r, func() (err error) {
			isLink, err = s.files.IsLink(ctx, folder, child)
			return err
		}, folder)
		switch {
		case isMissing(err), errors.As(err, new(wire.Unseen)):
			return nil // the step finds that out
		case err != nil:
			return err
		case isLink:
			return wire.Errorf(wire.CodeChanged, "%q is a link since the comparison, and nothing is changed behind one", shown(folder))
		}
		s.mu.Lock()
		if m != nil {
			if m.noLinks == nil {
				m.noLinks = map[wire.Location]time.Time{}
			}
			m.noLinks[folder] = time.Now()
		}
		s.mu.Unlock()
	}
	return nil
}

// checkedBefore asks the run right before a thing of a part goes to the trash or gets another place. An error is that of the step.
func (s *Service) checkedBefore(ctx context.Context, r *run, t transfer, it item) error {
	checks := s.checksNow()
	if checks == nil {
		return errInterrupted // since the step has begun
	}
	if t.mount.String != "" { // elsewhere nobody can tell one disk from another
		if err := s.needSide(ctx, r, t); err != nil {
			return err
		}
	}
	if !holdsNothing(it.kind) {
		var held error
		err := s.read(r, func(tx *sql.Tx) error {
			q := request{transfer: t, items: []item{it}, of: s.covering()}
			err := q.refuseHeld(tx)
			if wire.CodeOf(err) == wire.CodeInUse {
				held, err = err, nil
			}
			return err
		})
		if err != nil {
			return err
		}
		if held != nil {
			return lasting{held}
		}
	}
	if err := s.opensOther(ctx, r, t); err != nil {
		return err
	}
	err := s.ask(ctx, r, func() error { return checks.Before(ctx, it.entry) }, t.bothSides(it.source)...)
	switch {
	case unsettled(err), errors.As(err, new(held)):
		return err
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return s.waitForTarget(r, t, err)
	case wire.CodeOf(err) == wire.CodeInUse:
		err = lasting{err}
	}
	s.open(t.id) // the roots are there, whatever it says about this thing
	return err
}

// opensOther is for a step that tries the gate of the other side. The run can read a large folder for an hour until it has an answer, and all others would
// wait for that long at a server that is there. So its root is asked for first. The error is only that of a gate; everything else is up to the run.
func (s *Service) opensOther(ctx context.Context, r *run, t transfer) error {
	if t.other == nil {
		return nil
	}
	needed := s.needsOf(t.other.Location).connections
	s.mu.Lock()
	isShut := slices.ContainsFunc(needed, func(c string) bool { return s.tries(r, c) })
	s.mu.Unlock()
	if !isShut {
		return nil
	}
	if _, err := s.folder(ctx, r, t.other.Location); noAnswer(err) {
		return err
	}
	return nil
}

// isStillPlanned returns an error if a file in an object store is not the one of the plan any more. Everywhere else prepareMove looks at it.
func (s *Service) isStillPlanned(r *run, it item) error {
	if it.kind != file {
		return nil
	}
	var found wire.Entry
	err := s.ask(s.ctx, r, func() (err error) {
		found, err = s.files.Detail(s.ctx, it.source)
		return err
	}, it.source)
	if err == nil && found.Stamp != "" && it.seen.Stamp != "" {
		found.MTime = nil // it can be another one than in a list, and the stamps say more
	} else if err == nil || errors.Is(err, errors.ErrUnsupported) {
		found, err = s.lookAt(s.ctx, r, it.source)
	}
	switch {
	case isMissing(err):
		return errGone(it.source)
	case err == nil && it.seen.compare(found) != nil:
		return errOther(it.source)
	}
	return err
}

// sincePlan returns the error of a step for something that is to go to the trash or to get another place. If it is not as the plan has it, that is
// changed. But if the root of its side is gone, nothing has failed.
func (s *Service) sincePlan(ctx context.Context, r *run, t transfer, it item, err error) error {
	if err == nil || unsettled(err) || errors.As(err, new(held)) {
		return err
	}
	isGone := isMissing(err) || errors.As(err, new(wire.Unseen))
	if isGone || wire.CodeOf(err) == wire.CodeChanged { // the disk below that one can have another file there
		if gone := s.needSide(ctx, r, t); gone != nil {
			return gone
		}
	}
	s.open(t.id)
	if isGone {
		return errGone(it.source)
	}
	return err
}

// errNoFolder is for a folder into which something was to go. A step before this one can have failed to make it.
func errNoFolder(at wire.Location) error {
	return wire.Errorf(wire.CodeChanged, "the folder %q is not there, so nothing was done", shown(at))
}

// errGone is also for a server that never says for certain that something is missing: it has shown it before, and does not show it now.
func errGone(at wire.Location) error {
	return wire.Errorf(wire.CodeChanged, "%q cannot be found any more since the comparison, so nothing was done", shown(at))
}

// errOther is errChanged for a part, whose things nobody can choose again.
func errOther(at wire.Location) error {
	return wire.Errorf(wire.CodeChanged, "%q was changed since the comparison, so nothing was done with it", shown(at))
}

// whyAgain is for a rename of a part that has not happened, although the server was asked for it. The next try begins with a new look of the run,
// so it is another attempt of the item: otherwise a server that says each time that something went wrong would be asked for ever.
func whyAgain(t transfer, it item, u upload) error {
	if !t.isPart() || t.state != active || u.tries == 0 || it.reason == nil {
		return nil
	}
	return it.reason.AsError()
}

// needSide returns nil if the root of the side that a part changes is there, on the disk on which the run has seen it. Otherwise the part waits.
func (s *Service) needSide(ctx context.Context, r *run, t transfer) error {
	_, err := s.needRoot(ctx, r, t, t.askedTarget(), t.mount.String)
	return err
}

// needOther is needSide for the other side, whose disk the first look of the part finds out.
func (s *Service) needOther(ctx context.Context, r *run, t transfer) error {
	if t.other == nil {
		return nil
	}
	root := *t.other
	mount, err := s.needRoot(ctx, r, t, root.Location, root.Mount)
	if err != nil || mount == "" || root.Mount != "" {
		return err
	}
	root.Mount = mount
	return s.write(r, func(tx *sql.Tx) error {
		return exec(tx, sqlf("UPDATE transfers SET other = ? WHERE n = ?", packJSON(root), t.n))
	})
}

func (s *Service) needRoot(ctx context.Context, r *run, t transfer, root wire.Location, was string) (mount string, err error) {
	mount, err = s.folder(ctx, r, root)
	switch {
	case noAnswer(err):
		return "", err
	case mount != "" && was != "" && mount != was:
		return "", s.waitForTarget(r, t, wire.Errorf(wire.CodePathNotFound, "%q is not on the same disk as before; is the disk at %q mounted?", shown(root), was))
	case err != nil:
		return "", s.waitForTarget(r, t, wire.Errorf(wire.CodeOf(err), "%q cannot be used: %s", shown(root), message(err)))
	}
	return mount, nil
}

// readsPlan looks at the source of a part after an attempt has failed. found and err are what Stat has said. If somebody has saved the file again,
// the next attempt copies that. Everything else is changed, unless the root of that side is gone or is on another disk: then the part waits.
func (s *Service) readsPlan(ctx context.Context, r *run, t transfer, it item, found wire.Entry, err error) error {
	// With not_a_folder, a folder on the way to it is a file by now.
	isGone := wire.CodeOf(err) == wire.CodePathNotFound || wire.CodeOf(err) == wire.CodeNotAFolder || errors.As(err, new(wire.Unseen))
	if err != nil && !isGone || err == nil && found.Kind == wire.File && isSamePrint(found, entry(it.source.Path, it.size, it.mtime)) {
		return nil
	}
	if err := s.needOther(ctx, r, t); err != nil {
		return err
	}
	switch {
	case isGone:
		return errGone(it.source)
	case found.Kind != wire.File:
		return errOther(it.source)
	}
	return s.write(r, func(tx *sql.Tx) error {
		return exec(tx, sqlf("UPDATE items SET result = ? WHERE n = ?", packJSON(Result{Source: compare.Save(found)}), it.n))
	})
}

// outwait waits for the end of the second in which a file was saved. A program can save it again in that second, with the same size, and if the
// source shows only whole seconds, no later look would tell the two apart. An update copies such a file once more, see outlast. But a run
// compares each side only with itself, so the steps of the target do not matter, and to wait before the file is read is enough.
func (s *Service) outwait(ctx context.Context, it item) error {
	if it.mtime == nil || time.Since(*it.mtime).Abs() >= longestStep {
		return nil
	}
	select {
	case <-time.After(time.Until(it.mtime.Add(stepOf(*it.mtime)))):
		return nil
	case <-ctx.Done():
		return errInterrupted
	}
}

// isLookedInto reports whether the run looks into something that a part has just put into the trash. Only a folder can have got something new.
func (it item) isLookedInto(u upload) bool {
	return it.entry != 0 && u.step == toTrash && !holdsNothing(it.kind) && u.way != wire.WayVersions
}

// lookOfRun lets the run look into a folder that is in the trash by now. If that has something new, or if nobody could look, the item has failed, and
// the entry is unproven: an erase of everything leaves it. It returns false if that has to be done later, as lastLook.
func (s *Service) lookOfRun(r *run, t transfer, it item, u upload) (p proof, hasEnded bool) {
	checks := s.checksNow()
	if checks == nil {
		return p, !s.postpone(r, u, errInterrupted)
	}
	err := s.opensOther(s.ctx, r, t)
	if err == nil {
		err = s.ask(s.ctx, r, func() error { return checks.After(s.ctx, it.entry, u.Target) }, t.bothSides(u.Target)...)
	}
	if err == nil {
		return p, true
	}
	isWanted := false // nobody waits for a server any more after a cancellation
	if readErr := s.read(r, func(tx *sql.Tx) (err error) {
		isWanted, err = has(tx, "SELECT 1 FROM transfers WHERE n = ? AND state = 'active'", t.n)
		return err
	}); readErr != nil {
		return p, !s.postpone(r, u, readErr)
	}
	isFound := hopeless(wire.CodeOf(err)) && !errors.As(err, new(held))
	if unsettled(err) || !isFound && (isWanted || !isOutage(err)) {
		if s.postpone(r, u, err) {
			return p, false
		}
	}
	p = proof{isAbout: true, isOfRun: true, seal: noSeal, err: err}
	if !isFound {
		p.err = wire.Errorf(wire.CodeOf(err), "%q went to the trash, but nobody could look at it there: %s. Look at it before you delete it for good", shown(it.source), message(err))
	}
	p.problem = wire.Errorf(wire.CodeChanged, "%s", message(p.err)) // see trashRow.toRead
	return p, true
}

// lookAtLate is for a file that a part has put into the trash, if the answer of the server was lost. It can have done that long after the last look,
// and what somebody has saved until then is in the trash now, and nowhere else. Without that, one request lies between the two, and nobody looks.
func (s *Service) lookAtLate(r *run, it item, u upload) (p proof, hasEnded bool) {
	found, err := s.lookAt(s.ctx, r, u.Target)
	switch {
	case saysNothing(err) && s.postpone(r, u, err):
		return p, false
	case isMissing(err) || errors.As(err, new(wire.Unseen)) || err == nil && !u.isOther(found, it):
		return p, true
	}
	p = proof{isAbout: true, isOfRun: true, seal: noSeal, size: found.Size, mtime: found.MTime}
	if p.err = wire.Errorf(wire.CodeChanged, "%q went to the trash late, and somebody has saved it before that. Look at it there, and put it back if you need it", shown(it.source)); err != nil {
		p.err = wire.Errorf(wire.CodeChanged, "%q went to the trash late, but nobody could look at it there: %s. Look at it before you delete it for good", shown(it.source), message(err))
	}
	p.problem = p.err
	return p, true
}

// Reach makes a call that only reads, with the patience of a step: it waits while a gate on the way to the place is shut, and makes the call again
// after an outage. It returns the answer of the server, or the error of ctx. If the server answers other questions, but not this one, that error
// comes after some more tries, and an error that nobody knows after one more. waits gets the reason each time it begins to wait, and nil when it goes on. So a wrong password is sent once,
// whoever asks. A call that can take long has to say news, see NewsOf, as List and SHA256 do: the first ones open the gate for the others.
//
// It is a step of its own that the scheduler has not begun. As every step, it is the one that tries a gate when it is time for that, so nobody has
// to keep the gate for it, see Keep.
func (s *Service) Reach(ctx context.Context, at wire.Location, waits func(*wire.ErrorPayload), call func(ctx context.Context) error) error {
	var told *wire.ErrorPayload
	tell := func(reason *wire.ErrorPayload) {
		isNews := (reason == nil) != (told == nil) || reason != nil && (reason.Code != told.Code || reason.Message != told.Message)
		if isNews && waits != nil {
			waits(reason)
		}
		told = reason
	}
	var mu sync.Mutex
	var current *run // whose call has not ended; guarded by mu
	isCurrent := func(r *run) {
		mu.Lock()
		defer mu.Unlock()
		current = r
	}
	tries, isAgain, isSilent, notBefore := 0, false, false, time.Time{}
	for {
		r := s.visitTo(at)
		r.kind, r.item, r.silent = reaching, math.MinInt64, isSilent // no other step is about this item
		r.passes = ctx.Value(askedKey{}) != nil
		if err := s.waitToReach(ctx, r, notBefore, tell); err != nil {
			return err
		}
		isCurrent(r)
		err := s.reach(ctx, r, at, func() {
			mu.Lock()
			defer mu.Unlock()
			if current == r {
				tell(nil)
			}
		}, call)
		isCurrent(nil)
		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err != nil && s.ctx.Err() != nil:
			return errClosed
		case errors.Is(err, errInterrupted): // everything was paused, and that has nothing to do with the server
			isSilent, notBefore = false, time.Time{}
		case errors.As(err, new(held)):
			isSilent, notBefore = waitsFor(err), time.Time{}
			if isOutage(err) && !s.isHeldUp(r) { // see postpone
				notBefore = time.Now().Add(firstPause)
			}
			tell(s.payload(err))
		case isOutage(err) && tries < len(retryPauses):
			isSilent, notBefore = true, time.Now().Add(retryPauses[tries])
			tries++
			tell(s.payload(err))
		case wire.CodeOf(err) == wire.CodeRemoteError && !isAgain:
			// Every item of a transfer would be tried again, too. Without this, one broken connection for data ends a run, or leaves out a folder until the next one.
			isAgain, isSilent, notBefore = true, false, time.Now().Add(firstPause)
		default:
			tell(nil)
			return err
		}
	}
}

// waitToReach waits until a call can begin, and makes it one of the steps.
func (s *Service) waitToReach(ctx context.Context, r *run, notBefore time.Time, tell func(*wire.ErrorPayload)) error {
	for {
		s.mu.Lock()
		now, passed := time.Now(), s.passed.next
		if ctx.Err() == nil && s.ctx.Err() != nil {
			s.mu.Unlock()
			return errClosed
		}
		g, wait, reason := s.closed(r, now), notBefore.Sub(now), (*wire.ErrorPayload)(nil)
		if g != nil {
			wait = max(wait, s.waitAt(g, now), time.Millisecond)
			reason = g.reasonFor(r.named)
		} else if wait <= 0 && ctx.Err() == nil {
			r.since, r.moved = now, now
			r.silent = s.probes(r, now) || r.silent
			s.runs[r] = true
			s.working.Add(1)
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		if reason != nil {
			tell(reason)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-s.ctx.Done():
		case <-passed:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// reach makes the call once, and ends the step.
func (s *Service) reach(ctx context.Context, r *run, at wire.Location, goesOn func(), call func(ctx context.Context) error) error {
	defer s.working.Done()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.runs, r)
		s.leaves(r)
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	s.mu.Lock()
	if r.cancel = cancel; s.allWaits(r) != nil { // since the step has begun
		cancel()
	}
	s.mu.Unlock()
	// The call hears of this also if it wants news of its own, see WithNews. Without that, one that takes an hour would keep the gate all that time.
	said, isFirst := NewsOf(ctx), true
	ctx = context.WithValue(ctx, newsKey{}, func(soFar int64) {
		s.mu.Lock()
		if !s.runs[r] { // nobody waits for the call any more, and rclone can still be at it
			s.mu.Unlock()
			return
		}
		opens := isFirst
		if isFirst = false; opens { // see advances
			s.worksSince(r.began, withStore(r.connections)...)
		}
		s.showsLife(r, r.connections...)
		s.mu.Unlock()
		if opens {
			goesOn()
		}
		if said != nil {
			said(soFar)
		}
	})
	return s.ask(ctx, r, func() error {
		if r.silent { // the last one had no luck either
			return call(ctx)
		}
		return s.twice(r.servers[0], func() error { return call(ctx) })
	}, at)
}

// waitsFor reports whether an error is one that goes away by itself.
func waitsFor(err error) bool { return waits(wire.CodeOf(err)) }

type newsKey struct{}

type askedKey struct{}

// Asked returns a context for a call of Reach for whose answer somebody waits at a screen. It goes on while everything is paused.
func Asked(ctx context.Context) context.Context { return context.WithValue(ctx, askedKey{}, true) }

// WithNews returns a context for a call that can take long. List calls said whenever more names have come, with how many there are so far, and as
// long as they come, it has no time limit. SHA256 calls it with the bytes that it has read. If the context has such a function already, that hears it
// too: inside of a call of Reach, it opens the gate for the others.
func WithNews(ctx context.Context, said func(soFar int64)) context.Context {
	before := NewsOf(ctx)
	if before == nil {
		return context.WithValue(ctx, newsKey{}, said)
	}
	return context.WithValue(ctx, newsKey{}, func(soFar int64) {
		before(soFar)
		said(soFar)
	})
}

// NewsOf returns the function of WithNews, or nil.
func NewsOf(ctx context.Context) func(soFar int64) {
	said, _ := ctx.Value(newsKey{}).(func(int64))
	return said
}
