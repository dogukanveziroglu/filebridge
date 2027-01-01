package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for what a program takes away in a volume: it deletes something, or gives it another name. The program waits for the end
// of the item, and the same transaction that ends the item changes the places of what it has saved there, see followed.
//
// An item that was refused, or for which nobody waits any more before it has begun, goes without a trace: the program has got an error,
// and would be surprised if it happened later. If it has begun, the row in uploads stays until somebody has found out, as for every move.

// Trash implements volume.Steps.
func (v *VolumeSteps) Trash(ctx context.Context, volume string, what changes.Thing) error {
	return v.service.inTime(ctx, errNoAnswer, func(ctx context.Context) error {
		if what.Seen == nil {
			v.service.holdBack(answerLimit, what.Change) // or its next version is sent as soon as this has waited for the one before it
			defer v.service.holdBack(0, what.Change)
			seen, err := v.service.trashChange(ctx, volume, what)
			if err != nil || seen == nil {
				return err
			}
			what.Seen = seen // it was sent a moment ago
		}
		it := awayItem(toTrash, what)
		_, it.targetPath = split(what.At.Path)
		return v.service.forProgram(ctx, volume, it, wire.Location{}, what)
	})
}

// Move implements volume.Steps.
func (v *VolumeSteps) Move(ctx context.Context, volume string, what changes.Thing, to wire.Location) error {
	switch {
	case what.Seen == nil:
		return wire.Errorf(wire.CodeInternal, "%q is not at the server, so nobody can rename it there", shown(what.At))
	case to.Connection != what.At.Connection || isIn(to.Path, what.At.Path) && to.Path != what.At.Path:
		return wire.Errorf(wire.CodeBadRequest, "%q cannot get the place %q", shown(what.At), shown(to))
	}
	it := awayItem(byMove, what)
	it.targetPath = to.Path
	if over := what.Over; over != nil {
		if it.seen.Over, it.seen.Mode = new(seen), what.Seen.Mode; over.Seen != nil {
			*it.seen.Over = seenAs(*over.Seen)
			it.seen.Over.Mode = over.Seen.Mode
		}
	}
	return v.service.inTime(ctx, errNoAnswer, func(ctx context.Context) error { return v.service.forProgram(ctx, volume, it, to, what) })
}

// inTime does something for a program that waits for it, but not longer than answerLimit, and then the error is late. do hears from its
// context when the program has gone. But nobody can end a write to the disk of this computer, and that can stand still. So after one more
// second do goes on alone.
func (s *Service) inTime(ctx context.Context, late error, do func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeoutCause(ctx, answerLimit, late)
	defer cancel()
	ended := make(chan error, 1)
	if !s.inBackground(func() { ended <- do(ctx) }) {
		return errClosed
	}
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
	case <-s.ctx.Done():
	}
	select {
	case err := <-ended:
		return err // which can say more
	case <-time.After(time.Second):
		return cmp.Or(context.Cause(ctx), error(errClosed))
	}
}

// awayItem returns the item for something that the server has.
func awayItem(how string, what changes.Thing) item {
	e := what.Seen
	return item{how: how, state: queued, source: what.At, kind: storedKind(e.Kind), size: e.Size, mtime: e.MTime, seen: seenAs(*e), change: cmp.Or(what.Change, noChange)}
}

// noChange is what an item of a volume has that is about no change. Without a number, the counts of its transfer would not follow when it
// goes, see internal/state.
const noChange = -1

// forProgram lets a step do what a program wants, and waits for its end. to is empty for a deletion.
func (s *Service) forProgram(ctx context.Context, volume string, it item, to wire.Location, what changes.Thing) error {
	rules, err := s.passes(ctx, it.source)
	if err != nil {
		return err
	}
	ignoreCase := rules.IgnoreCase || rules.CaseUnknown
	it.server = s.serverOf(it.source)
	if err := s.refuseBuiltOn(request{items: []item{it}}); err != nil {
		return err
	}
	var stopped []int64
	own := int64(0) // the version of exactly this file that was on its way
	defer func() { s.holdBack(0, stopped...) }()
	for {
		sending, t, err := []int64(nil), transfer{}, error(nil)
		err = s.db.Write(ctx, func(tx *sql.Tx) error {
			below, err := changes.Below(tx, it.source, ignoreCase)
			if err != nil {
				return err
			}
			if f, isSent, err := changes.SentAs(tx, own); err != nil && !errors.Is(err, changes.ErrSending) {
				return err
			} else if isSent && f.At == it.source { // meanwhile it has got its name, and it is what the program means
				is, over, mode := entry(it.source.Path, &f.Base.Size, f.Base.MTime), it.seen.Over, it.seen.Mode
				it.size, it.mtime, it.seen = is.Size, is.MTime, seenAs(is)
				it.seen.Over, it.seen.Mode = over, mode
			}
			if sending, err = atWork(tx, below); err != nil || len(sending) > 0 {
				for _, c := range below {
					if err == nil && c.N == it.change && slices.Contains(sending, c.N) {
						own, err = versionAtWork(tx, c)
					}
				}
				return err
			}
			var over []changes.Change
			if what.Over != nil {
				if over, sending, err = whatGoes(tx, to, *what.Over, ignoreCase); err != nil || len(sending) > 0 {
					return err
				}
			}
			if sending, err = restsOf(tx, slices.Concat(below, over), stopped); err != nil || len(sending) > 0 {
				return err
			}
			if it.how == toTrash && it.kind == tree && len(below) > 0 {
				return wire.Errorf(wire.CodeInUse, "a program has saved %q in this folder", shown(below[0].At))
			}
			if to.Connection != "" {
				if err := isFreeFor(tx, to, append(below, over...), ignoreCase); err != nil {
					return err
				}
			}
			if t, err = volumeTransfer(tx, volume, it.source.Connection, time.Now()); err != nil {
				return err
			}
			q := s.toSave(t, it.source)                          // what programs have saved there was looked at above
			q.isBesideTrash = q.isBesideTrash && it.kind == file // a folder goes with the trash in it
			q.items = []item{it}
			q.use()
			if err := q.refuseSaved(tx, it.source.Connection); err != nil {
				return err
			}
			if err := q.refuseOthers(tx); err != nil {
				return err
			}
			it.transfer = t.n
			if err := tx.QueryRow(insertItem, it.values()...).Scan(&it.n); err != nil {
				return err
			}
			// Before anybody else can see it, or its end could come when nobody waits yet.
			if what.Leaves != nil {
				what.Leaves()
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			s.volumes.awaited[it.n] = ctx
			return nil
		})
		if err != nil {
			s.isOver(ctx, it.n)
			return endOf(ctx, err)
		}
		if len(sending) == 0 {
			s.changed(t.id)
			break
		}
		stopped = append(stopped, sending...)
		s.holdBack(answerLimit, stopped...) // to stop thousands of them can take longer than a moment
		if err := s.stopSending(ctx, sending...); err != nil {
			return err
		}
	}
	s.nudgeSoon()
	return s.await(ctx, it)
}

// endOf returns why the time is over for a call of a program, if that is the reason of an error.
func endOf(ctx context.Context, err error) error {
	if ctx.Err() != nil && (errors.Is(err, ctx.Err()) || errors.Is(err, sql.ErrTxDone)) { // the second one is for a transaction that had begun
		return context.Cause(ctx)
	}
	return err
}

func (s *Service) nudgeSoon() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nudge()
}

// passes waits until the gate of a connection is open, as long as that is worth it, and returns its rules for names.
func (s *Service) passes(ctx context.Context, at wire.Location) (Names, error) {
	s.mu.Lock()
	n := s.needsOf(at)
	isOpen := s.shutFor(n.connections) == nil && s.answered[n.servers[0]]
	s.mu.Unlock()
	if !isOpen {
		root := wire.Location{Connection: n.servers[0]}
		err := s.Ask(ctx, at, func(ctx context.Context) error {
			_, err := s.files.Folder(ctx, root)
			return err
		})
		if err != nil {
			return Names{}, endOf(ctx, err)
		}
	}
	rules, err := s.namesAt(ctx, at)
	return rules, endOf(ctx, err)
}

// restsOf returns those among some changes of which the rest of an upload that was broken off is still to be deleted at the server, see stopOne. Until then
// it has the place there. But nobody waits a second time for one of them.
func restsOf(tx *sql.Tx, some []changes.Change, but []int64) (left []int64, err error) {
	for _, c := range some {
		if slices.Contains(but, c.N) {
			continue
		}
		isLeft, err := has(tx, restOfUpload, wire.SpoolID, c.At.Connection, key(c.At.Path, c.IgnoreCase))
		if err != nil {
			return nil, err
		}
		if isLeft {
			left = append(left, c.N)
		}
	}
	return left, nil
}

const restOfUpload = "SELECT 1 FROM uploads WHERE source_connection = ? AND version = 0 AND target_connection = ? AND target_key = ?"

// atWork returns those among some changes with which a step of the queue works, or is about to.
func atWork(tx *sql.Tx, some []changes.Change) (sending []int64, err error) {
	for _, c := range some {
		isSent, err := has(tx, "SELECT 1 FROM items WHERE change = ? AND how = 'copy' AND state <> 'done'", c.N)
		if err != nil {
			return nil, err
		}
		if isSent {
			sending = append(sending, c.N)
		}
	}
	return sending, nil
}

// versionAtWork is the version of a change with which a step of the queue works, or is about to. A newer one can wait behind it.
func versionAtWork(tx *sql.Tx, c changes.Change) (int64, error) {
	versions, err := list(tx, scanNumber, "SELECT version FROM uploads WHERE version <> 0 AND item IN (SELECT n FROM items WHERE change = ? AND how = 'copy' AND state <> 'done')", c.N)
	if err != nil || len(versions) == 0 {
		return c.Whole, err
	}
	return versions[0], nil
}

// isFreeFor returns exists if a program has written something at the new place of a rename. The server is asked later. What goes along is
// not meant: only the spelling of the name can be another one.
func isFreeFor(tx *sql.Tx, to wire.Location, along []changes.Change, ignoreCase bool) error {
	others, err := changes.Below(tx, to, ignoreCase)
	if err != nil {
		return err
	}
	for _, c := range others {
		isAlong := slices.ContainsFunc(along, func(one changes.Change) bool { return one.N == c.N })
		if !isAlong && (c.Newest() != 0 || c.State == wire.ChangeKept) {
			return wire.Errorf(wire.CodeExists, "%q exists already", shown(to))
		}
	}
	return nil
}

// await waits for the end of an item for a program, and takes away what is left of it.
func (s *Service) await(ctx context.Context, it item) error {
	last, err := s.endOfItem(ctx, it)
	s.isOver(ctx, it.n) // from here on, no step begins with it
	if isTakenBack := s.leaveItem(it.n); isTakenBack && last != nil {
		return last.AsError() // which says more: nothing has happened, because of that
	}
	return err
}

// endOfItem waits for the end of an item. If the time is over before that, last is why the last try has failed.
func (s *Service) endOfItem(ctx context.Context, it item) (last *wire.ErrorPayload, err error) {
	for {
		s.mu.Lock()
		ended, turned := s.volumes.ended.next, s.changes.next
		s.mu.Unlock()
		now, err := it, error(nil)
		err = s.db.Read(s.ctx, func(tx *sql.Tx) (err error) {
			now, err = itemByNumber(tx, it.n)
			return err
		})
		switch {
		case s.ctx.Err() != nil:
			return nil, errClosed
		case err != nil && ctx.Err() != nil: // a step can have taken the item away already
			return nil, context.Cause(ctx)
		case err != nil:
			return nil, unreadable(err)
		case now.state == done:
			return nil, nil
		case now.state == failed || now.state == skipped:
			return nil, now.reason.AsError()
		}
		if shut := s.Shut(it.source); shut != nil {
			return nil, shut.AsError()
		}
		select {
		case <-ended:
		case <-turned:
		case <-s.ctx.Done():
			return nil, errClosed
		case <-ctx.Done():
			return now.reason, context.Cause(ctx) // the next try can have just begun
		}
	}
}

// isAwaited reports whether a program waits for an item.
func (s *Service) isAwaited(item int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := s.volumes.awaited[item]
	return ctx != nil && ctx.Err() == nil
}

// nobodyWaits reports whether an item is that of a program which has got an error. It can have done something else since, so nobody asks the
// server for that step any more.
func (s *Service) nobodyWaits(it item) bool {
	return it.change != 0 && it.how != byCopy && !s.isAwaited(it.n)
}

// awaitedItems returns the items for whose end programs wait, as JSON.
func (s *Service) awaitedItems() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := []int64{}
	for item, ctx := range s.volumes.awaited {
		if ctx.Err() == nil {
			items = append(items, item)
		}
	}
	return packJSON(items)
}

// isOver says that a program does not wait for an item any more. If that was never written down, another one can have its number.
func (s *Service) isOver(ctx context.Context, item int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.volumes.awaited[item] == ctx {
		delete(s.volumes.awaited, item)
	}
}

// leftItems are the items of deletions and renames after which nothing has happened, or of which nobody has begun with. Some cannot say how
// they have ended, and stay.
const leftItems = `how IN ('trash', 'move') AND (state = 'queued' OR state = 'failed' AND coalesce(seen ->> '$.tried', '') = '')
	AND transfer IN (SELECT n FROM transfers WHERE volume <> '') AND n NOT IN (SELECT item FROM uploads)`

// leaveItem takes an item away for which nobody waits, unless it has begun. A step that is about to begin with it finds that out.
func (s *Service) leaveItem(item int64) (isGone bool) {
	err := s.write(&run{kind: taking}, func(tx *sql.Tx) error {
		return expectOne(tx.Exec("DELETE FROM items WHERE n = ? AND "+leftItems, item))
	})
	s.nudgeSoon() // nothing may be left to do in the transfer
	return err == nil
}

// stepped is called after each step for a deletion or a rename of a program.
func (s *Service) stepped(r *run) {
	if !s.isAwaited(r.item) {
		s.leaveItem(r.item)
	}
}

// followed changes the places of what programs have saved after something at the server was deleted or has got another name. It belongs into
// the transaction that writes that down. isBusy says that a step sends something from there. That cannot be, because both look for the other
// one before they begin, and then the end has to wait.
func (s *Service) followed(tx *sql.Tx, u upload, it item, rules Names) (news changes.News, isBusy bool, err error) {
	ignoreCase, now := rules.IgnoreCase || rules.CaseUnknown, time.Now()
	below, err := changes.Below(tx, u.Source, ignoreCase)
	if err != nil {
		return news, false, err
	}
	for _, c := range below {
		news.Changes = append(news.Changes, c.N)
	}
	news.Gone, news.When = []wire.Location{u.Source}, now
	if u.step == toTrash {
		news.Files, err = changes.Removed(tx, u.Source, ignoreCase, u.version, u.item, now)
		return news, errors.Is(err, changes.ErrSending), err
	}
	last := u.version
	if s.isAwaited(u.item) { // the program hears that it has worked, so nobody has saved anew under the old name: whoever has written since had the file open
		last = math.MaxInt64
	}
	if it.seen.Over != nil {
		over, err := changes.Below(tx, u.Target, ignoreCase)
		if err != nil {
			return news, false, err
		}
		for _, c := range over {
			news.Changes = append(news.Changes, c.N)
		}
		if news.Files, err = changes.Removed(tx, u.Target, ignoreCase, last, 0, now); err != nil {
			return news, errors.Is(err, changes.ErrSending), err
		}
	}
	err = changes.Moved(tx, u.Source, u.Target, ignoreCase, last, now)
	is := entry(u.Target.Path, it.size, it.mtime)
	if kind := shownKind(it.kind); kind != nil {
		is.Kind = *kind
	}
	news.Came = map[wire.Location]wire.Entry{u.Target: is}
	return news, errors.Is(err, changes.ErrSending), err
}

// forgetFolders forgets the folders in the trash that a transfer has made in something that is at another place now. A program can make a
// folder of the same name again and delete something in it.
func (s *Service) forgetFolders(transfer int64, at wire.Location) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.memory[transfer]
	if m == nil {
		return
	}
	for things, made := range m.made {
		if things.Connection == at.Connection && isIn(names.Key(things.Path, true), names.Key(at.Path, true)) {
			made.path = ""
		}
	}
}

// trashChange deletes a change if the server has nothing at its place. If a version of it was sent since the program has looked, it returns what
// the server has now, and nothing has happened: the file has to go too, or it would be there again without the last version.
func (s *Service) trashChange(ctx context.Context, volume string, what changes.Thing) (seen *wire.Entry, err error) {
	for {
		news := changes.News{Changes: []int64{what.Change}}
		isKept, id := false, ""
		err := s.db.Write(ctx, func(tx *sql.Tx) error {
			now := time.Now()
			c, err := changes.Get(tx, what.Change)
			switch {
			case err != nil && wire.CodeOf(err) != wire.CodeNotFound:
				return err
			case err == nil && c.At == what.At && !c.IsSentSince(what.Sent):
				if !c.HasPlace() {
					return errOtherChange(what.At)
				}
				if err := s.mayWrite(tx, what.At); err != nil { // the server has nothing here because something is just giving the file or its folder another name
					return err
				}
				if news.Files, id, isKept, err = s.removeChange(tx, volume, c, now); err == nil && what.Leaves != nil {
					what.Leaves() // or a program that gives the name to another file now would have its answer before this one
				}
				return err
			}
			seen, err = sentTo(tx, what.At)
			if err == nil && seen == nil {
				err = errOtherChange(what.At)
			}
			return err
		})
		switch {
		case errors.Is(err, changes.ErrSending):
			if err := s.stopSending(ctx, what.Change); err != nil {
				return nil, err
			}
			continue
		case err != nil:
			return nil, endOf(ctx, err)
		case seen != nil:
			return seen, nil
		}
		if isKept {
			s.changed(id)
			s.nudgeSoon()
		}
		s.report(news)
		return nil, nil
	}
}

func errOtherChange(at wire.Location) error {
	return wire.Errorf(wire.CodeChanged, "%q is not the same any more; look at it again", shown(at))
}

// sentTo returns what the server has at a place from a program of this computer, or nil.
func sentTo(tx *sql.Tx, at wire.Location) (*wire.Entry, error) {
	_, name := split(at.Path)
	for _, ignoreCase := range []bool{false, true} { // the change is gone, and with it what is known of the server
		files, err := changes.SentIn(tx, above(at), ignoreCase)
		if err != nil {
			return nil, err
		}
		if f, isSent := files[name]; isSent && f.Base.IsOurs() { // the row of another one is only about its time
			return new(entry(at.Path, &f.Base.Size, f.Base.MTime)), nil
		}
	}
	return nil, nil
}

// removeChange deletes a change, and writes an item that is done for it if it can come back. id is that of the transfer then.
func (s *Service) removeChange(tx *sql.Tx, volume string, c changes.Change, now time.Time) (gone []int64, id string, isKept bool, err error) {
	if err := exec(tx, sqlf("SAVEPOINT deletion")); err != nil {
		return nil, "", false, err
	}
	t, err := volumeTransfer(tx, volume, c.At.Connection, now)
	if err != nil {
		return nil, "", false, err
	}
	_, name := split(c.At.Path)
	it := item{transfer: t.n, how: toTrash, state: done, source: c.At, kind: file, targetPath: name, change: c.N, server: s.serverOf(c.At)}
	if v, err := changes.VersionOf(tx, c.Whole); err == nil {
		it.size, it.mtime = &v.Size, &v.MTime
	}
	if err := tx.QueryRow(insertItem, it.values()...).Scan(&it.n); err != nil {
		return nil, "", false, err
	}
	gone, isKept, err = changes.Remove(tx, c.N, it.n, now)
	if err != nil || isKept {
		return gone, t.id, isKept, err
	}
	// Nothing is left that somebody could put back, so nobody needs the item, or a transfer that has nothing else.
	if err := exec(tx, sqlf("ROLLBACK TO deletion")); err != nil {
		return nil, "", false, err
	}
	gone, _, err = changes.Remove(tx, c.N, 0, now)
	return gone, "", false, err
}

// Stop implements volume.Steps.
func (v *VolumeSteps) Stop(ctx context.Context, change int64) error {
	late := wire.Errorf(wire.CodeInUse, "the file is just being sent to the server")
	return v.service.inTime(ctx, late, func(ctx context.Context) error { return v.service.stopSending(ctx, change) })
}

// Hold implements volume.Steps.
func (v *VolumeSteps) Hold(change int64) (free func()) {
	s := v.service
	s.mu.Lock()
	s.volumes.holders[change]++
	s.mu.Unlock()
	s.holdBack(answerLimit, change)
	return func() {
		s.mu.Lock()
		s.volumes.holders[change]--
		isLast := s.volumes.holders[change] == 0
		if isLast {
			delete(s.volumes.holders, change)
			s.volumes.rests[change] = time.Now().Add(changes.Settle)
		}
		s.mu.Unlock()
		if isLast {
			s.holdBack(0, change)
		}
	}
}

// holdBack keeps the queue from sending some changes for a while, or for as long as somebody else has said. Without a time, it can begin again.
func (s *Service) holdBack(d time.Duration, some ...int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, change := range some {
		if until := time.Now().Add(d); d == 0 && s.volumes.holders[change] == 0 {
			delete(s.volumes.held, change)
		} else if until.After(s.volumes.held[change]) {
			s.volumes.held[change] = until
		}
	}
	if len(some) > 0 {
		s.nudge()
	}
}

// isHeld reports whether nobody may begin to send a change at this moment.
func (s *Service) isHeld(change int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Now().Before(s.volumes.held[change])
}

// stopSending gives up the sending of some changes. What has not begun is taken back at once, for all of them together, or the queue would
// go on with the next one meanwhile. Then it waits for those that are at the server already.
func (s *Service) stopSending(ctx context.Context, some ...int64) error {
	for {
		s.mu.Lock()
		ended, turned := s.volumes.ended.next, s.changes.next
		s.mu.Unlock()
		var all []stopping
		var items, files []int64
		err := s.db.Write(ctx, func(tx *sql.Tx) error {
			all, items, files = nil, nil, nil
			for _, change := range some {
				one, err := stopOne(tx, change)
				if err != nil {
					return err
				}
				items, files = append(items, one.items...), append(files, one.files...)
				if one.isProven || one.isLeft {
					all = append(all, one)
				}
			}
			return nil
		})
		if err != nil {
			return endOf(ctx, err)
		}
		if len(items) > 0 {
			s.holdBack(changes.Settle, some...)
			s.interruptItems(items)
			s.report(changes.News{Changes: some, Files: files})
		}
		some = nil
		for _, one := range all {
			switch shut := s.Shut(one.at); {
			case shut == nil:
				some = append(some, one.change)
			case one.isProven:
				return wire.Errorf(wire.CodeInUse, "%q is just being sent, and gets its name at the server as soon as that answers again: %s", shown(one.at), shut.Message)
			} // the rest of an upload has time: nobody ever gives it another name
		}
		if len(some) == 0 {
			return nil
		}
		select {
		case <-ended:
		case <-turned:
		case <-s.ctx.Done():
			return errClosed
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// stopping is a change whose sending is given up.
type stopping struct {
	change   int64
	at       wire.Location
	items    []int64 // those that would have sent it
	files    []int64 // versions that nobody needs any more
	isProven bool    // the copy is complete, so it gets its name, and nothing was given up
	isLeft   bool    // what is left of the last upload has to be deleted at the server
}

func stopOne(tx *sql.Tx, change int64) (one stopping, err error) {
	c, err := changes.Get(tx, change)
	if err != nil {
		return one, ignoreGone(err) // it was sent, or somebody has given it up
	}
	one.change, one.at = change, c.At
	const sending = " FROM items WHERE change = ? AND how = 'copy' AND state <> 'done'"
	if one.isProven, err = has(tx, "SELECT 1 FROM uploads WHERE receipt IS NOT NULL AND item IN (SELECT n"+sending+")", change); err != nil || one.isProven {
		return one, err
	}
	if one.items, err = list(tx, scanNumber, "SELECT n"+sending, change); err != nil {
		return one, err
	}
	if len(one.items) > 0 {
		versions, err := list(tx, scanNumber, "SELECT version FROM uploads WHERE item IN (SELECT n"+sending+")", change)
		if err == nil {
			err = exec(tx, sqlf("UPDATE uploads SET version = 0 WHERE item IN (SELECT n"+sending+")", change), sqlf("DELETE"+sending, change))
		}
		if err == nil {
			err = changes.Stopped(tx, change, time.Now())
		}
		for i := 0; err == nil && i < len(versions); i++ {
			var gone []int64
			gone, err = changes.Discarded(tx, versions[i])
			one.files = append(one.files, gone...)
		}
		if err != nil {
			return one, err
		}
	}
	one.isLeft, err = has(tx, restOfUpload, wire.SpoolID, c.At.Connection, key(c.At.Path, c.IgnoreCase))
	return one, err
}

// interruptItems stops the uploads of some items.
func (s *Service) interruptItems(items []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for r := range s.runs {
		if r.kind == uploading && slices.Contains(items, r.item) {
			r.cancel()
		}
	}
}
