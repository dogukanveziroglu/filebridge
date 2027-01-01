package queue

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// takenPause is how long something waits at least when something else has to go first.
const takenPause = time.Second

// copyFile copies one file, from queued to done.
func (s *Service) copyFile(ctx context.Context, r *run) {
	t, it, u, err := s.beginUpload(ctx, r)
	if err != nil {
		return
	}
	forget := u.unsent()
	if err := s.staysReadable(t, u.Target, file, time.Time{}); err != nil {
		s.conclude(r, it, queued, err, forget...)
		return
	}
	if t.mount.String != "" { // elsewhere the look afterwards has to be enough
		if err := s.sameDisk(ctx, r, t); err != nil {
			s.conclude(r, it, queued, err, forget...)
			return
		}
	}
	if t.isPart() {
		if err := s.outwait(ctx, it); err != nil {
			s.conclude(r, it, queued, err, forget...)
			return
		}
	}
	if it.overOld() {
		if err := s.lookAtOld(ctx, r, t, &it, &u); err != nil {
			s.leaveOld(ctx, r, t, it, u, err)
			return
		}
	}
	var receipt Receipt
	size, began := it.size, time.Now()
	left := forget // as long as a gate is closed, nobody could look for a rest that was never there
	if u.Half == nil {
		u.Half = &Half{} // somebody keeps it
	}
	err = s.ask(ctx, r, func() (err error) {
		receipt, err = s.files.Upload(ctx, u.Upload, func(p Progress) {
			s.progress(r, size, p)
			if p.Half != nil {
				s.keepHalf(r, u, *p.Half)
			}
		})
		if !errors.As(err, new(*Refused)) {
			left = nil
		}
		if err == nil && receipt.Verified == "" {
			err = wire.Errorf(wire.CodeInternal, "the copy was not verified")
		}
		return err
	}, u.Source, u.Target)
	if err == nil || errors.Is(err, ErrExists) || cannotGoOn(err) {
		// The disk may have gone before the first byte was written. A pause does not matter any
		// more, because the copy is complete. It gets its receipt only on the right disk.
		if gone := s.sameDisk(s.ctx, r, t); gone != nil {
			isUntouched := err != nil && u.Half.rest() // the half is on the right disk, and nothing was written on this one
			err = gone
			if wire.CodeOf(gone) == wire.CodePathNotFound && !isUntouched {
				_ = s.files.Discard(s.ctx, u.Upload)                                     // now, because later the right disk can be back
				_ = s.write(r, func(tx *sql.Tx) error { return exec(tx, u.takeHalf()) }) // what it says is on this one
				s.leaveFolder(r, t, it, u, nil)
			}
		}
	}
	if err == nil && u.Replaces {
		err = s.proveApart(r, t, u)
	}
	if err == nil {
		err = s.outlast(r, t, it, u, began)
	}
	var now *Half
	if err != nil {
		left, hasGrown, readErr := s.leftBehind(r, u)
		if readErr != nil { // nobody knows, so its row stays
			s.conclude(r, it, queued, readErr)
			return
		}
		if now = left; hasGrown {
			it.attempts = min(it.attempts, s.beginsAnew(u, 0))
		}
	}
	switch {
	case cannotGoOn(err) && now.saysMore(u.Half): // the next try can go on
		s.conclude(r, it, queued, errInterrupted)
	case cannotGoOn(err), now.rest() && errors.Is(err, ErrExists): // what is there goes first, and then the item begins again
		if u.Half.Size > 0 {
			s.beginsAnew(u, 1)
		}
		again, _ := errors.AsType[BeginsAnew](err)
		_ = s.write(r, func(tx *sql.Tx) error { return giveUp(tx, u, cmp.Or(again.Why, "something else has its name now")) })
		s.conclude(r, it, queued, cmp.Or(again, BeginsAnew{"something else has its name now"}), u.takeHalf())
		s.leaveFolder(r, t, it, u, nil)
	case errors.Is(err, ErrExists):
		s.renameItem(ctx, r, t, it, u)
		s.leaveFolder(r, t, it, u, nil)
	case err != nil:
		if now.rest() {
			left = nil
		}
		err = s.refresh(ctx, r, t, &it, whyNotReplaced(u, err))
		s.conclude(r, it, queued, err, left...)
		s.leaveFolder(r, t, it, u, err)
	case receipt.Committed:
		s.done(r, u, receipt)
	default:
		err = s.write(r, func(tx *sql.Tx) error {
			return exec(tx,
				sqlf("UPDATE uploads SET receipt = ?, goes_on = 2 WHERE n = ?", packJSON(receipt), u.n),
				sqlf("UPDATE items SET state = 'committing' WHERE n = ?", it.n))
		})
		if err != nil {
			s.conclude(r, it, queued, err)
			return
		}
		s.show(r, wire.ItemCommitting)
		u.receipt = &receipt
		s.commit(r, t, it, u)
	}
}

// beginUpload writes down an upload before it begins.
func (s *Service) beginUpload(ctx context.Context, r *run) (t transfer, it item, u upload, err error) {
	rules, err := s.rules(ctx, r, r.target)
	if err != nil {
		readErr := s.read(r, func(tx *sql.Tx) (err error) {
			it, err = itemByNumber(tx, r.item)
			return err
		})
		if readErr == nil {
			s.conclude(r, it, it.state, err)
		}
		return t, it, u, err
	}
	var first upload // see waitForName
	err = s.begun(r, s.write(r, func(tx *sql.Tx) error {
		var err error
		if it, err = r.begin(tx, queued); err != nil {
			return err
		}
		if t, err = transferByNumber(tx, it.transfer); err != nil {
			return err
		}
		half, isOther, err := s.halfOf(tx, t, it)
		if err != nil {
			return err
		}
		if isOther {
			first, u = *half, *half
			return nil
		}
		if half != nil {
			u, it.state = *half, copying
			return exec(tx, sqlf("UPDATE items SET state = 'copying', error = ? WHERE n = ?", packReason(it.lastError()), it.n))
		}
		u = upload{transfer: t.n, item: it.n, Upload: Upload{
			Item: strings.ToLower(rand.Text()), Source: it.source,
			Target: it.goal(t),
			Seen:   entry(it.source.Path, it.size, it.mtime),
		}}
		name := key(it.targetPath, rules.IgnoreCase)
		if first, err = s.onItsWayTo(tx, u.Target, rules.IgnoreCase, 0); err != nil || first.n != 0 {
			return cmp.Or(err, s.makeWay(tx, first))
		}
		it.state = copying
		err = tx.QueryRow(`INSERT INTO uploads (id, transfer, item, source_connection, source_path, size, mtime, target_connection, target_path, target_key)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING n`,
			u.Item, u.transfer, u.item, u.Source.Connection, u.Source.Path, packSize(it.size), packTime(it.mtime),
			u.Target.Connection, u.Target.Path, name).Scan(&u.n)
		if err != nil {
			return err
		}
		return exec(tx, sqlf("UPDATE items SET state = 'copying', error = ? WHERE n = ?", packReason(it.lastError()), it.n))
	}))
	if err == nil && first.n != 0 {
		err = s.waitForName(r, t, it, u, first)
	}
	if err == nil {
		s.show(r, wire.ItemCopying)
	}
	return t, it, u, err
}

// entry is what a listing has said about a file.
func entry(path string, size *int64, mtime *time.Time) wire.Entry {
	_, name := split(path)
	return wire.Entry{Name: name, Path: path, Kind: wire.File, Size: size, MTime: mtime}
}

// show changes the state of an upload that clients see.
func (s *Service) show(r *run, state wire.ItemState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.state = state
	s.announce(r.id)
}

// progress is called by an upload, possibly also after the upload was given up.
func (s *Service) progress(r *run, size *int64, p Progress) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.runs[r] || r.state != wire.ItemCopying && r.state != wire.ItemVerifying {
		return
	}
	if p.From > r.from { // nobody has sent it now, so it is no speed
		r.bytes = max(r.bytes, min(r.bytes+p.From-r.from, p.Bytes))
		r.from, r.read = p.From, max(r.read, r.bytes)
	}
	bytes, alive := p.Bytes, r.connections
	for _, c := range r.connections[:slices.Index(r.connections, r.servers[0])+1] { // on the way to the source
		switch {
		case !s.tries(r, c):
		case r.began < s.renewed[c]:
			s.freed(s.gates[c]) // this call cannot try the new sign-in
		case p.State == wire.ItemCopying:
			s.worksSince(r.began, c)
		}
	}
	if p.State == wire.ItemVerifying {
		r.state, alive = p.State, s.places.Depends(r.target) // the final check of the source is still to come
		s.showsLife(r, alive...)
		if size != nil {
			bytes = *size
		}
	}
	read := max(p.Read, bytes)
	if r.read == 0 && read > 0 {
		s.advances(r, alive)
	}
	if read > r.read || bytes > r.bytes {
		s.showsLife(r, alive...)
	}
	r.read = max(r.read, read)
	if bytes > r.bytes {
		if m := s.memory[r.transfer]; m != nil {
			m.meter.add(bytes-r.bytes, time.Now())
		}
		r.bytes = bytes
	}
	s.announce(r.id)
}

// refresh looks at the source after a failed attempt. If the file was changed since the
// folder was read, the next attempt has to expect the new one. If it is gone, there is no
// next attempt. Then it looks at the target. It returns the error that counts.
func (s *Service) refresh(ctx context.Context, r *run, t transfer, it *item, cause error) error {
	missing := wire.CodeOf(cause) == wire.CodePathNotFound
	if t.isPart() && wire.CodeOf(cause) == wire.CodeNotAFolder {
		missing = true // a folder on the way is a file by now. Windows says that at once, and other systems only if somebody asks for the file
	}
	if unsettled(cause) || errors.As(cause, new(held)) || hopeless(wire.CodeOf(cause)) && !missing {
		return cause
	}
	var found wire.Entry
	err := s.ask(ctx, r, func() (err error) {
		found, err = s.files.Stat(ctx, it.source)
		return err
	}, it.source)
	if t.isPart() && !unsettled(err) && !errors.As(err, new(held)) {
		if gone := s.readsPlan(ctx, r, t, *it, found, err); gone != nil {
			return gone
		}
	}
	switch {
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return err
	case err != nil && missing:
		return err // nobody knows on which side something is missing
	case err != nil:
		return cause
	case found.Kind != wire.File:
		return wire.Errorf(wire.CodeNotAFolder, "%q is no longer a file", shown(it.source))
	}
	if t.takesAway() && unknownOf(found) != "" { // the original is compared with these later
		if found, err = s.lookAt(ctx, r, it.source); err != nil {
			return cause
		}
	}
	it.size, it.mtime = found.Size, found.MTime
	// If the disk of the target is gone, the file has to wait and not fail.
	if gone := s.needTarget(ctx, r, t); gone != nil {
		return gone
	}
	if err := s.needFolder(ctx, r, t, *it); err != nil {
		return err
	}
	if missing && t.isPart() {
		return errNoFolder(above(it.goal(t)))
	}
	if missing { // so it is the folder at the target
		return wire.Errorf(wire.CodeRemoteError, "the folder at the target is gone: %s", message(cause))
	}
	return cause
}

// needFolder looks for the folder of a file at the target, which is there itself. If the folder is
// gone, the planner makes it again before the next attempt: somebody has deleted it, or it is on the
// disk below that of a server, because the right one was away for a moment.
func (s *Service) needFolder(ctx context.Context, r *run, t transfer, it item) error {
	if rules, err := s.rules(ctx, r, t.target); err != nil || rules.VirtualFolders || it.place == 0 {
		return err
	}
	folder, _ := split(it.targetPath)
	found, err := s.has(ctx, r, wire.Location{Connection: t.target.Connection, Path: folder})
	switch {
	case noAnswer(err):
		return err
	case found || err != nil:
		return nil // the error of the upload says more
	}
	return s.write(r, func(tx *sql.Tx) error {
		// Not one that has never been made: that has its own error. One that could not be read
		// completely has failed for that, but was made.
		return exec(tx, sqlf("UPDATE items SET state = 'make' WHERE n = ? AND (state = 'done' OR state = 'failed' AND error = problem)", it.place))
	})
}

// done writes down that a file has arrived. Nothing was at its place, but programs can still have seen or have open what was there before, and that can look
// the same.
func (s *Service) done(r *run, u upload, receipt Receipt) {
	var news changes.News
	everywhere := s.seenAt(file, u.Target)
	err := s.write(r, func(tx *sql.Tx) (err error) {
		if news, err = byPeople(tx, false, everywhere); err != nil {
			return err
		}
		news.IsNew = true
		return cmp.Or(exec(tx, named(u, receipt)...), saveResult(tx, u, receipt))
	})
	if err == nil {
		s.report(news)
	}
}

// named returns the changes for a file that has its final name.
func named(u upload, receipt Receipt) []statement {
	return []statement{
		sqlf(`UPDATE items SET state = 'done', verified = ?, size = ?, error = NULL, not_before = 0, starts = 0 WHERE n = ?`,
			receipt.Verified, receipt.Size, u.item),
		sqlf("DELETE FROM uploads WHERE n = ?", u.n),
	}
}

// settle finishes an upload that was interrupted. If it was verified, it only needs its
// final name. Otherwise its rest is deleted, and its item begins again. For a marker, it is time to
// go away.
func (s *Service) settle(ctx context.Context, r *run) {
	var u upload
	var it item
	var t transfer
	isBack := false
	err := s.write(r, func(tx *sql.Tx) (err error) {
		if isBack, err = putBack(tx, r.upload, r.notBefore); err != nil || isBack {
			return err
		}
		// From here on, nobody goes on with it. If its item was put back into the queue since the scheduler has looked, somebody does.
		u, err = scanUpload(tx.QueryRow("UPDATE uploads SET starts = starts + 1, goes_on = 2 WHERE n = ? AND not_before = ? AND NOT "+goesOnLater+" RETURNING "+uploadColumns, r.upload, r.notBefore))
		if errors.Is(err, sql.ErrNoRows) {
			return errStale
		}
		if err != nil {
			return err
		}
		// Both can be gone, if the transfer was removed.
		if it, err = itemByNumber(tx, u.item); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if t, err = transferByNumber(tx, u.transfer); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return nil
	})
	if err != nil || isBack {
		return
	}
	switch {
	case u.step == toErase:
		s.settleErase(r, it, u)
		return
	case u.way != "":
		s.settleRelocation(r, t, it, u)
		return
	case it.isOriginal():
		s.settleOriginal(ctx, r, t, it, u)
		return
	case u.Source.Connection == wire.SpoolID:
		s.settleSending(r, t, it, u)
		return
	case u.step != byCopy:
		s.settleMove(r, t, it, u)
		return
	case u.item == 0:
		s.unmark(r, t, u)
		return
	}
	// On the disk below it, there is nothing to rename. But the upload can have begun just after
	// the disk had gone, and then its rest is there. Nobody else has a file of that name.
	if err := s.sameDisk(s.ctx, r, t); err != nil {
		if u.receipt == nil && wire.CodeOf(err) == wire.CodePathNotFound {
			_ = s.files.Discard(s.ctx, u.Upload)
		}
		if s.postpone(r, u, err) {
			return
		}
		// If nobody can tell, Commit still can: a copy with a receipt is on the right disk.
	}
	if u.receipt != nil {
		s.commit(r, t, it, u)
	} else {
		s.discard(r, t, it, u)
	}
}

// commit gives a verified upload its final name. Neither a pause nor a cancellation stops
// it: it is short, and nobody could say whether it has happened.
func (s *Service) commit(r *run, t transfer, it item, u upload) {
	if it.overOld() {
		s.replace(r, t, it, u)
		return
	}
	var taken []string // the names with which a commit has failed
	isSure := false    // whether the disk to which the file was copied has said that, see below
	for {
		err := s.ask(s.ctx, r, func() error { return s.files.Commit(s.ctx, u.Upload, *u.receipt) }, u.Target)
		if err == nil {
			// The disk may have gone in between. If the disk below has the same file from an
			// earlier copy, Commit takes that one for its own work.
			gone := s.sameDisk(s.ctx, r, t)
			if gone == nil || !noAnswer(gone) && wire.CodeOf(gone) != wire.CodePathNotFound {
				s.done(r, u, s.shownNow(r, t, u, *u.receipt))
				return
			}
			err = gone // the next try finds out what has happened on the right disk
		}
		isChanged := func() bool { return wire.CodeOf(err) == wire.CodeChanged && !errors.As(err, new(held)) }
		if errors.Is(err, ErrExists) || errors.Is(err, ErrDamaged) || isChanged() {
			// All of them can also mean that this is not the disk to which the file was copied. That one can be back already, and then it is asked
			// too: if the copy has its name there, everything that follows would leave it, and nobody would know of it.
			gone := s.sameDisk(s.ctx, r, t)
			if gone == nil && !isSure {
				isSure = true
				continue
			}
			err = cmp.Or(gone, err)
		}
		if errors.Is(err, ErrDamaged) {
			s.copyAgain(r, t, it, u, err)
			return
		}
		if isChanged() { // under another name, in the trash or as a file that exists, nobody would look at it
			s.abandon(r, u, failed, err)
			return
		}
		if errors.Is(err, ErrExists) {
			switch t.ruleFor(it) {
			case exactly:
				s.abandon(r, u, failed, errTaken(u.Target))
				return
			case wire.KeepBoth:
			case wire.Replace:
				s.replace(r, t, it, u)
				return
			case wire.Update:
				s.copyAgain(r, t, it, u, errOtherVersion(u))
				return
			default: // also if the transfer was removed
				s.abandon(r, u, skipped, errExists(u))
				return
			}
			if len(taken) == mostNames {
				s.abandon(r, u, failed, errNoName(u))
				return
			}
			_, name := split(u.Target.Path)
			taken = append(taken, name)
			if err = s.renameUpload(r, it, &u, taken); err == nil {
				isSure = false
				continue
			}
		}
		isUnproven := errors.As(err, new(Unproven))
		if wire.CodeOf(err) == wire.CodePathNotFound && t.n != 0 && t.state != cancelled {
			// The upload was there, so its folder has gone away.
			if gone := s.needTarget(s.ctx, r, t); gone != nil {
				err = gone
			}
		}
		if s.postpone(r, u, err) {
			return
		}
		if isUnproven {
			err = wire.Errorf(wire.CodeChanged, "%q could not be read again under its name, so nobody knows whether the copy there is still good; look at it, and delete it if you want to copy the file again: %s", shown(u.Target), message(err))
		} else {
			err = wire.Errorf(wire.CodeOf(err), "the copy is complete, but did not get its final name: %s", message(err))
		}
		s.abandon(r, u, failed, err)
		return
	}
}

// mostNames is how many other names a file gets, in case a target says that every name exists.
const mostNames = 10

func errExists(u upload) error {
	return wire.Errorf(wire.CodeBadRequest, "%q exists already at the target", shown(u.Target))
}

func errNoName(u upload) error {
	return wire.Errorf(wire.CodeRemoteError, "the target says that every name for this file exists already, also %q", shown(u.Target))
}

// copyAgain gives up an upload whose temporary file is not what was verified any more. What is
// left of it is deleted next, and then its item begins again. That costs an attempt. If the transfer was
// cancelled, nobody wants another copy, and nothing has failed. More statements belong to the same change.
func (s *Service) copyAgain(r *run, t transfer, it item, u upload, err error, more ...statement) {
	if t.state == cancelled {
		s.dropReplace(r, u, more...)
		return
	}
	it.state = committing
	s.conclude(r, it, queued, err, append(more, takeBack(u))...)
}

// abandon ends an item whose upload cannot get a name. The upload is deleted next. More statements belong to
// the same change.
func (s *Service) abandon(r *run, u upload, state string, err error, more ...statement) {
	_ = s.write(r, func(tx *sql.Tx) error {
		return exec(tx, append(more, takeBack(u),
			sqlf("UPDATE items SET state = ?, error = ?, starts = 0 WHERE n = ?", state, packReason(s.payload(err)), u.item))...)
	})
}

// takeBack takes the receipt of an upload away, so that settle deletes what is left of it.
func takeBack(u upload) statement {
	return sqlf("UPDATE uploads SET receipt = NULL, goes_on = 2, tries = 0, not_before = 0, starts = 0 WHERE n = ?", u.n)
}

// discard deletes what an upload has left at the target.
func (s *Service) discard(r *run, t transfer, it item, u upload) {
	delete := func() error { return s.files.Discard(s.ctx, u.Upload) }
	err := s.ask(s.ctx, r, delete, u.Target)
	if err == nil {
		err = s.sameDisk(s.ctx, r, t) // otherwise there was nothing to delete, and the rest is still there
	}
	if err == nil && t.mount.String == "" {
		// The disk of a server can have been away just while the first one has looked. If the target
		// refuses the second one, the first one still counts.
		if again := s.ask(s.ctx, r, delete, u.Target); noAnswer(again) {
			err = again
		}
	}
	if err == nil {
		// Perhaps nobody copies the file any more, and without the upload nobody would come back. If somebody does,
		// the next attempt makes the folder again.
		s.leaveFolder(r, t, it, u, nil)
	}
	s.discarded(r, u, err)
}

// discarded writes down that nothing is left of an upload or of a marker, when to try again, or a
// warning that something may be left.
func (s *Service) discarded(r *run, u upload, err error) {
	if err != nil {
		if s.postpone(r, u, err) {
			return
		}
		s.log.Warn("the rest of an upload cannot be deleted", "upload", u.Item, "target", u.Target.Path, "error", err)
	}
	_ = s.write(r, func(tx *sql.Tx) error {
		if err != nil {
			warning := fmt.Sprintf("An unfinished copy of %q could not be deleted and may still be at the target. It is called %q or has %q in its name: %s",
				shown(u.from()), shown(u.Target), u.Item, s.payload(err).Message)
			if u.Half != nil && u.Half.Parts != "" {
				warning = fmt.Sprintf("The parts of an unfinished copy of %q could not be deleted and may still be in the bucket. No list of files shows them, and they can cost money; a rule of the bucket for unfinished uploads deletes them: %s",
					shown(u.from()), s.payload(err).Message)
			}
			if u.item == 0 {
				warning = fmt.Sprintf("The small file %q, by which the transfer knew its target folder, could not be deleted and may still be there: %s", shown(u.Target), s.payload(err).Message)
			}
			if err := warn(tx, u.transfer, mostWarnings, warning); err != nil {
				return err
			}
		}
		return exec(tx,
			sqlf("DELETE FROM uploads WHERE n = ?", u.n),
			// Usually this was already written when the upload was given up.
			sqlf("UPDATE items SET state = 'queued', starts = 0 WHERE n = ? AND state = 'copying'", u.item))
	})
}

// postpone writes down when to try again to settle an upload. It returns false if there is
// no point in it.
func (s *Service) postpone(r *run, u upload, err error) bool {
	tries, notBefore := u.tries, time.Time{}
	switch {
	case unsettled(err):
	case errors.As(err, new(held)):
		notBefore = time.Now()
		if isOutage(err) && !s.isHeldUp(r) { // or it would begin again at once, and so on until somebody opens that gate
			notBefore = notBefore.Add(firstPause)
		}
	case errors.Is(err, ErrAtWork): // for as long as it takes
		notBefore = time.Now().Add(retryPauses[len(retryPauses)-1])
	case wire.CodeOf(err) == wire.CodeNotFound || tries >= len(retryPauses):
		return false
	default:
		notBefore = time.Now().Add(retryPauses[tries])
		tries++
	}
	changes := []statement{sqlf("UPDATE uploads SET tries = ?, not_before = ?, starts = 0 WHERE n = ?", tries, packMoment(notBefore), u.n)}
	if tries > u.tries || errors.Is(err, ErrAtWork) {
		// The table uploads has no room for the reason.
		changes = append(changes, sqlf("UPDATE items SET error = ? WHERE n = ? AND state IN ('queued', 'copying', 'committing')", packReason(s.payload(err)), u.item))
	}
	_ = s.write(r, func(tx *sql.Tx) error { return exec(tx, changes...) })
	return true
}

// isHeldUp reports whether one of the gates of a step is shut, so that it cannot begin again before that opens.
func (s *Service) isHeldUp(r *run) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.allWaits(r) != nil || slices.ContainsFunc(r.gates(), func(name string) bool { return s.gates[name] != nil && s.gates[name].reason != nil })
}

// renameItem reacts to a name that was taken after the planner had decided it, and before
// the upload has written anything. So nothing has to be deleted.
func (s *Service) renameItem(ctx context.Context, r *run, t transfer, it item, u upload) {
	forget := sqlf("DELETE FROM uploads WHERE n = ?", u.n)
	if t.isPart() {
		s.conclude(r, it, queued, errTaken(u.Target), forget)
		return
	}
	if rule := t.ruleFor(it); rule != wire.KeepBoth {
		if rule != wire.Skip && !u.Replaces && it.renames < mostNames {
			s.takenSince(r, it, u)
			return
		}
		s.conclude(r, it, queued, errExists(u), forget)
		return
	}
	if it.renames >= mostNames {
		s.conclude(r, it, queued, errNoName(u), forget)
		return
	}
	_, name := split(u.Target.Path)
	_, wanted := split(it.source.Path)
	_, err := s.newName(ctx, r, it, u, wanted, file, []string{name}, it.renames > 0, func(tx *sql.Tx, path, _ string) error {
		it.targetPath = path
		if err := tellName(tx, it); err != nil {
			return err
		}
		return exec(tx, forget,
			sqlf("UPDATE items SET state = 'queued', target_path = ?, renames = renames + 1, not_before = 0, starts = 0 WHERE n = ?", path, it.n))
	})
	if err != nil {
		s.conclude(r, it, queued, err, forget)
	}
}

// renameUpload gives an upload that is complete another final name.
func (s *Service) renameUpload(r *run, it item, u *upload, inUse []string) error {
	_, wanted := split(it.source.Path)
	path, err := s.newName(s.ctx, r, it, *u, wanted, file, inUse, len(inUse) > 1, func(tx *sql.Tx, path, key string) error {
		it.targetPath = path
		if err := tellName(tx, it); err != nil {
			return err
		}
		return exec(tx,
			sqlf("UPDATE uploads SET target_path = ?, target_key = ? WHERE n = ?", path, key, u.n),
			sqlf("UPDATE items SET target_path = ? WHERE n = ?", path, it.n))
	})
	if err == nil {
		u.Target.Path = path
	}
	return err
}

// nearbyTime is how long the names in a folder of the target are remembered.
const nearbyTime = 10 * time.Second

// nearby are the names in one folder of the target. If the same copy was started twice, every
// single file of the second one needs another name, and to list the folder for each of them
// would take hours. An old list does no harm, because every upload looks at its name itself.
type nearby struct {
	turn  chan struct{} // has room for the one step that may use the rest
	path  string
	names *folder
	until time.Time
}

// newName finds another name for something of a kind whose wanted name is taken. Free means that
// nobody has it at the target, that the transfer has not given it to another file, and that no other
// upload goes there. again says that the last such name was taken too, so what is remembered is out of
// date. save writes the name down.
func (s *Service) newName(ctx context.Context, r *run, it item, u upload, wanted, kind string, inUse []string, again bool, save func(tx *sql.Tx, path, key string) error) (path string, err error) {
	near := s.nearby(it.transfer)
	select {
	case near.turn <- struct{}{}:
		defer func() { <-near.turn }()
	case <-ctx.Done():
		return "", errInterrupted
	}
	parent, _ := split(u.Target.Path)
	if again || near.names == nil || near.path != parent || time.Now().After(near.until) {
		near.names = nil
		rules, err := s.rules(ctx, r, u.Target)
		if err != nil {
			return "", err
		}
		listing, err := s.list(ctx, r, wire.Location{Connection: u.Target.Connection, Path: parent})
		if err != nil && !(u.way != "" && isMissing(err)) { // in an object store, an empty folder is none
			return "", err
		}
		names := &folder{ignoreCase: rules.IgnoreCase, longest: rules.Longest}
		names.addListing(listing)
		if _, err := s.addOwn(r, names, it.transfer, it.place, 0); err != nil {
			return "", err
		}
		near.path, near.names, near.until = parent, names, time.Now().Add(nearbyTime)
	}
	// The listing may not show them, but they are there.
	for _, name := range inUse {
		near.names.add(taken{name: name, kind: file, existed: true})
	}
	err = s.write(r, func(tx *sql.Tx) error {
		for {
			path = join(parent, near.names.free(wanted, kind))
			uploadKey := key(path, near.names.ignoreCase)
			busy, err := s.isReserved(tx, wire.Location{Connection: u.Target.Connection, Path: path}, near.names.ignoreCase, 0)
			if err == nil && !busy { // no list shows what only has a place there by its name, see relocate.go
				busy, err = has(tx, "SELECT 1 FROM trash WHERE connection = ? AND place_key = ? AND way = 'versions'", u.Target.Connection, key(path, true))
			}
			if err != nil {
				return err
			}
			_, given := split(path)
			near.names.add(taken{name: given, kind: file})
			if busy {
				continue
			}
			return save(tx, path, uploadKey)
		}
	})
	if err != nil {
		near.names = nil // it can have a name that was not written down
	}
	return path, err
}

// nearby returns what a transfer remembers. One that has ended remembers nothing.
func (s *Service) nearby(transfer int64) *nearby {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.memory[transfer]
	if m == nil {
		m = &memory{}
	}
	if m.nearby == nil {
		m.nearby = &nearby{turn: make(chan struct{}, 1)}
	}
	return m.nearby
}
