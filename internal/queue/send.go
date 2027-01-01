package queue

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file sends what programs have saved in volumes. Each version is a file in the spool that nobody changes any more, and its change says
// which file at the server it may replace: its base. A look at the server right before the upload decides, and Replace compares once more.
// See docs/design/volumes.md, section 11, "When a change is sent".
//
// The row in uploads is that of a copy. It goes in the transaction that says what has become of the version, so an engine that ends at any
// point finds out from it how far it was. As soon as nobody wants the copy any more, the row has no version, and settle only deletes what
// is left at the server.
//
// As long as the content has no name at the server, it is on this computer. So whenever nobody knows, it is sent once more, under another
// name if it has to be: two files are better than none.

// pauseForPlace is how long the queue waits at first until it looks again for a folder that is not there, or is another one.
const pauseForPlace = 30 * time.Second

// uploadItem copies a file, or sends what a program has saved.
func (s *Service) uploadItem(ctx context.Context, r *run) {
	if r.isSending {
		s.sendChange(ctx, r)
	} else {
		s.copyFile(ctx, r)
	}
}

// sendChange sends the whole version of a change, from queued to done.
func (s *Service) sendChange(ctx context.Context, r *run) {
	t, it, u, c, err := s.beginSending(r)
	if err != nil {
		return
	}
	if err := s.staysReadable(t, u.Target, file, time.Time{}); err != nil { // a program cannot say that it is right
		s.notSent(r, it, u, err, sqlf("DELETE FROM uploads WHERE n = ?", u.n))
		return
	}
	if it.seen, err = s.whatToReplace(ctx, r, t, &it, &u, c); err != nil {
		s.notSent(r, it, u, err, sqlf("DELETE FROM uploads WHERE n = ?", u.n))
		s.leaveFolder(r, t, it, u, err)
		return
	}
	size := it.size
	var receipt Receipt
	var left []statement // see copyFile
	for names := (conflict{}); ; {
		left = []statement{sqlf("DELETE FROM uploads WHERE n = ?", u.n)}
		err = s.ask(ctx, r, func() (err error) {
			receipt, err = s.files.Upload(ctx, u.Upload, func(p Progress) { s.progress(r, size, p) })
			if !errors.As(err, new(*Refused)) {
				left = nil
			}
			if err == nil && receipt.Verified == "" {
				err = wire.Errorf(wire.CodeInternal, "the copy was not verified")
			}
			return err
		}, u.Source, u.Target)
		if !errors.Is(err, ErrExists) {
			break
		}
		// A folder or a link has the name, and nothing was sent.
		if err = s.divert(r, &it, &u, &names); err != nil {
			break
		}
	}
	if err != nil {
		if isMissing(err) {
			if _, folderErr := s.folder(ctx, r, above(u.Target)); folderErr == nil {
				err = wire.Errorf(wire.CodeRemoteError, "%q cannot be sent, because its content %s", shown(u.Target), changes.LostText)
			}
		}
		s.notSent(r, it, u, whyNotReplaced(u, err), left...)
		s.leaveFolder(r, t, it, u, err)
		return
	}
	err = s.write(r, func(tx *sql.Tx) error {
		// From here on, nobody can stop it any more, see stopSending.
		if err := expectOne(tx.Exec("UPDATE items SET state = 'committing', seen = ? WHERE n = ? AND state = 'copying'", packSeen(it.seen), it.n)); err != nil {
			return err
		}
		return exec(tx, sqlf("UPDATE uploads SET receipt = ? WHERE n = ?", packJSON(receipt), u.n))
	})
	if err != nil {
		s.notSent(r, it, u, err)
		return
	}
	s.show(r, wire.ItemCommitting)
	it.state, u.receipt = committing, &receipt
	s.giveName(r, t, it, u)
}

// beginSending writes down an upload before it begins. The error is errStale if there is nothing to do, or not yet.
func (s *Service) beginSending(r *run) (t transfer, it item, u upload, c changes.Change, err error) {
	isOver, isNews := false, true
	err = s.begun(r, s.write(r, func(tx *sql.Tx) (err error) {
		if it, err = r.begin(tx, queued); err != nil {
			return err
		}
		if t, err = transferByNumber(tx, it.transfer); err != nil {
			return err
		}
		c, err = changes.Get(tx, it.change)
		switch {
		case err != nil && wire.CodeOf(err) != wire.CodeNotFound:
			return err
		case err != nil || c.State != wire.ChangeQueued || c.Whole == 0: // a program was faster
			isOver = true
			return exec(tx, sqlf("DELETE FROM items WHERE n = ?", it.n))
		}
		v, err := changes.VersionOf(tx, c.Whole)
		if err != nil {
			return err
		}
		it.source, it.targetPath, it.size, it.mtime = inSpool(c.Whole), c.At.Path, &v.Size, &v.MTime
		u = upload{transfer: t.n, item: it.n, version: c.Whole, step: byCopy, Upload: Upload{
			Item: strings.ToLower(rand.Text()), Source: it.source, Target: c.At, Seen: entry(it.source.Path, it.size, it.mtime),
			Replaces: true, // or not; what has the name counts when the copy is complete
			Mode:     c.Mode,
		}}
		name := key(c.At.Path, c.IgnoreCase)
		waits, pause := s.inTheWayOf(tx, t, c.At), retryPauses[0]
		if waits == nil { // the rest of the last upload can still be there, or a program has come since the item was written
			first, err := s.onItsWayTo(tx, c.At, c.IgnoreCase, 0)
			if err == nil && first.n != 0 {
				err = s.makeWay(tx, first)
			}
			if err != nil {
				return err
			}
			if first.n != 0 || s.isHeld(c.N) {
				waits, pause = errWaits, takenPause
			}
		}
		if waits != nil {
			isOver = true
			reason := it.reason
			if !errors.Is(waits, errWaits) {
				if wire.CodeOf(waits) != wire.CodeInUse {
					return waits
				}
				reason = s.payload(waits)
			}
			isNews = packJSON(reason) != packJSON(it.reason)
			return exec(tx, sqlf("UPDATE items SET starts = 0, not_before = ?, error = ? WHERE n = ?", time.Now().Add(pause).UnixMilli(), packReason(reason), it.n))
		}
		it.state = copying
		if u.n, err = insertSending(tx, u, name); err != nil {
			return err
		}
		return exec(tx, sqlf("UPDATE items SET state = 'copying', source_path = ?, target_path = ?, size = ?, mtime = ? WHERE n = ?",
			it.source.Path, it.targetPath, packSize(it.size), packTime(it.mtime), it.n))
	}))
	if err == nil && isNews { // people see that it is sent, or what it waits for
		s.report(changes.News{Changes: []int64{it.change}})
	}
	if err == nil && isOver {
		err = errStale
	}
	if err == nil {
		s.show(r, wire.ItemCopying)
	}
	return t, it, u, c, err
}

func insertSending(tx *sql.Tx, u upload, name string) (n int64, err error) {
	return n, tx.QueryRow(`INSERT INTO uploads (id, transfer, item, source_connection, source_path, size, mtime, target_connection, target_path, target_key, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING n`,
		u.Item, u.transfer, u.item, u.Source.Connection, u.Source.Path, packSize(u.Seen.Size), packTime(u.Seen.MTime), u.Target.Connection, u.Target.Path, name, u.version).Scan(&n)
}

// inTheWayOf returns in_use if something else works at the place of a change, or around it. The old version can go to the trash.
func (s *Service) inTheWayOf(tx *sql.Tx, t transfer, at wire.Location) error {
	q := s.toSave(t, at)
	q.add(at, wire.File, true)
	return q.others(tx, func(w work) error {
		if q.isSending(w, at) {
			return nil
		}
		return q.compare(w)
	})
}

// noTime is Receipt.MTime for a server that shows no times.
const noTime = "none"

// timeOf is Receipt.MTime for a file at the server.
func timeOf(found wire.Entry) string {
	if found.MTime == nil {
		return noTime
	}
	return packTime(found.MTime).(string)
}

// whatToReplace looks at the place of a change. If the file there is the base, it is what the new version replaces, and the folder in the
// trash is there. If the result is empty, the version is new, or a conflict: that turns out when it is to get the name.
func (s *Service) whatToReplace(ctx context.Context, r *run, t transfer, it *item, u *upload, c changes.Change) (old seen, err error) {
	base, err := s.baseOf(ctx, r, it, u, c)
	if err != nil {
		return old, err
	}
	found, isTaken, err := s.lookFor(ctx, r, u.Target)
	if err != nil {
		return old, err
	}
	if !isTaken {
		if c.Edit != "" && base != nil {
			return old, errAsks(u.Target, "is not there any more")
		}
		return old, s.needPlace(ctx, r, c, base != nil && !c.Base.WasTaken)
	}
	if base != nil {
		isBase, err := s.isBase(ctx, r, u.Target, *base, found)
		if err != nil {
			return old, err
		}
		if isBase {
			_, err = s.folderForOld(ctx, r, t, *u)
			return seenAs(found), err
		}
	}
	if c.Edit != "" {
		return old, s.asksFirst(ctx, r, *u, found)
	}
	return old, s.needPlace(ctx, r, c, false)
}

// errAsks is for what a program has saved in an edit, if the server has another file than the one that was opened, or none: a person chooses then, see
// internal/edits. Until that, it is not sent again.
func errAsks(at wire.Location, what string) error {
	return lasting{wire.Errorf(wire.CodeChanged, "%q %s since it was opened here", shown(at), what)}
}

// asksFirst returns errAsks before anything is sent, unless the server has exactly what is to be sent: somebody can have saved the same, and an answer
// can have been lost.
func (s *Service) asksFirst(ctx context.Context, r *run, u upload, found wire.Entry) error {
	var v changes.Version
	err := s.read(r, func(tx *sql.Tx) (err error) {
		v, err = changes.VersionOf(tx, u.version)
		return ignoreGone(err)
	})
	if err != nil {
		return err
	}
	if v.SHA256 != "" {
		if isSame, err := s.hasContent(ctx, r, u.Target, found, v.Size, v.SHA256); isSame || err != nil {
			return err
		}
	}
	return errAsks(u.Target, "was changed")
}

// baseOf returns the only version that a change may replace, as far as anybody knows it. If that is one of ours which has got another name
// because of a conflict, and is still there, the change goes there too: the program goes on with its own file, and the one of somebody
// else stays. The same if a program has renamed the file that the change still means, such as that of an interrupted version. But if the
// change has begun in another file, a program has only put ours aside, and nothing goes there.
func (s *Service) baseOf(ctx context.Context, r *run, it *item, u *upload, c changes.Change) (*changes.Base, error) {
	base := c.Base
	if base == nil || base.Version == 0 {
		return base, nil
	}
	var ours changes.SentFile
	isKnown, isOnItsWay, isCircle := false, false, false
	err := s.read(r, func(tx *sql.Tx) (err error) {
		ours, isKnown, err = changes.SentAs(tx, base.Version)
		if isOnItsWay = errors.Is(err, changes.ErrSending); isOnItsWay {
			isCircle, err = changes.IsCircle(tx, c)
		}
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case isCircle: // so the server does not have that version, and what it has at this place is another one
		return &changes.Base{Unknown: true}, nil
	case isOnItsWay:
		return nil, goesAway{wire.Errorf(wire.CodeInUse, "the version of %q before this one is still to be sent", shown(c.At))}
	case !isKnown && base.SHA256 == "": // only its number is known
		return &changes.Base{Unknown: true}, nil
	case !isKnown: // people have been there since, so it can be another file that looks the same, see changes.Touched
		return base.InDoubt(), nil
	}
	// The table does not know these: what a program has read of a file of somebody else, and that the time was new.
	if ours.Base.IsWeak = base.IsWeak; ours.Base.IsOthers {
		ours.Base.SHA256 = base.SHA256
	}
	if ours.At == u.Target {
		return &ours.Base, nil
	}
	rules, err := s.rules(ctx, r, u.Target)
	if err != nil {
		return nil, err
	}
	_, name := split(ours.At.Path)
	_, wanted := split(u.Target.Path)
	isConflict := above(ours.At) == above(u.Target) && changes.IsConflict(cmp.Or(rules.Longest, longestName), name, wanted) // see divert
	if !isConflict && ours.File != c.File {
		return &ours.Base, nil
	}
	found, isLeft, err := s.lookFor(ctx, r, ours.At)
	if err != nil || !isLeft {
		return &ours.Base, err
	}
	if isBase, err := s.isBase(ctx, r, ours.At, ours.Base, found); err != nil || !isBase {
		return &ours.Base, err
	}
	if _, err := s.goTo(r, it, u, ours.At, &ours.Base); err != nil {
		return nil, err
	}
	return &ours.Base, nil // or something else has that place, and then this is compared with what is at its own
}

// lookFor is lookAt for a place at which nothing need be.
func (s *Service) lookFor(ctx context.Context, r *run, at wire.Location) (found wire.Entry, isTaken bool, err error) {
	found, err = s.lookAt(ctx, r, at)
	switch {
	case err == nil:
		return found, true, nil
	case isMissing(err):
		return found, false, nil
	case saysNothing(err):
		return found, false, err
	}
	// An FTP server never says for certain that something is missing. A list without it has to do, see lookAtOld.
	if isListed, listErr := s.has(ctx, r, at); isListed || listErr != nil {
		return found, false, cmp.Or(listErr, err)
	}
	return found, false, nil
}

// isBase reports whether a file at the server is the version that a change may replace. The size and the time are enough, unless the time
// was so new that a later version can have it too. Otherwise the content decides, if anybody knows that of the base. Of two files without a
// size, only the times are compared, and only if both are damaged ones in an encrypted folder.
func (s *Service) isBase(ctx context.Context, r *run, at wire.Location, base changes.Base, found wire.Entry) (bool, error) {
	switch {
	case base.Unknown || found.Kind != wire.File:
		return false, nil
	case found.Size == nil && base.Size == changes.NoSize:
		rules, err := s.rules(ctx, r, at)
		if err != nil || !isDamaged(found.Size, rules.Longest) {
			return false, err
		}
	case found.Size == nil || *found.Size != base.Size:
		return false, nil
	}
	hasTimes := base.MTime != nil && found.MTime != nil
	isSameAge := hasTimes && isSameTime(*base.MTime, *found.MTime)
	switch {
	case isSameAge && !base.IsWeak:
		return true, nil
	case base.SHA256 == "":
		return isSameAge || !hasTimes, nil
	}
	return s.hasContent(ctx, r, at, found, base.Size, base.SHA256)
}

// hasContent reports whether a file that was just seen has some content. It reads the file, but only if the size is right.
func (s *Service) hasContent(ctx context.Context, r *run, at wire.Location, found wire.Entry, size int64, sum string) (bool, error) {
	if found.Kind != wire.File || found.Size == nil || *found.Size != size {
		return false, nil
	}
	var got string
	err := s.readsFor(ctx, r, func(ctx context.Context) error {
		return s.ask(ctx, r, func() (err error) {
			got, err = s.files.SHA256(ctx, at, found)
			return err
		}, at)
	})
	if errors.As(err, new(Unreadable)) {
		s.alive(r)
		return false, nil
	}
	switch wire.CodeOf(err) {
	case wire.CodeChanged, wire.CodePathNotFound:
		if err != nil && !errors.As(err, new(held)) {
			return false, wire.Errorf(wire.CodeRemoteError, "%q is just being changed at the server", shown(at)) // so the next attempt looks again
		}
	}
	s.alive(r)
	return got == sum, err
}

// needPlace returns path_not_found if the folder of a change is not there, or can be another one than that in which the program has saved:
// after a restart of the server, a disk can be missing, and an empty folder is in its place. hadFile says that the file itself was there
// and is not any more, and that nobody here has taken it away. Whether the folder is there at all, Upload finds out as well, and it makes none.
func (s *Service) needPlace(ctx context.Context, r *run, c changes.Change, hadFile bool) error {
	mustBeThere := func(name string) bool { return !strings.HasPrefix(name, changes.WasTaken) }
	if c.IsForced || !hadFile && !slices.ContainsFunc(c.Neighbours, mustBeThere) {
		return nil
	}
	folder := above(c.At)
	for _, name := range c.Neighbours {
		if isLeft, err := s.has(ctx, r, wire.Location{Connection: folder.Connection, Path: join(folder.Path, strings.TrimPrefix(name, changes.WasTaken))}); isLeft || err != nil {
			return err
		}
	}
	if _, err := s.folder(ctx, r, folder); isMissing(err) {
		return missingFolder(folder)
	} else if saysNothing(err) {
		return err
	}
	return wire.Errorf(wire.CodePathNotFound, "nothing that was beside %q is in its folder any more, so another disk or none may be mounted at the server; if the folder is the right one, send the file all the same", shown(c.At))
}

// conflict finds the names for a version whose own name has the version of somebody else.
type conflict struct {
	name   string
	at     time.Time
	number int
}

// divert gives a version that is being sent the next name of a conflict. More statements belong to the same change.
func (s *Service) divert(r *run, it *item, u *upload, names *conflict, more ...statement) error {
	isOfEdit := false
	err := s.write(r, func(tx *sql.Tx) error {
		c, err := changes.Get(tx, it.change)
		if isOfEdit = err == nil && c.Edit != ""; isOfEdit {
			return exec(tx, more...)
		}
		return ignoreGone(err)
	})
	if err != nil {
		return err
	}
	if isOfEdit {
		return errAsks(u.Target, "was changed")
	}
	rules, err := s.rules(s.ctx, r, u.Target)
	if err != nil {
		return err
	}
	folder, name := split(u.Target.Path)
	if names.number == 0 {
		names.name, names.at = name, time.Now()
	}
	for names.number < mostConflicts {
		names.number++
		to := wire.Location{Connection: u.Target.Connection, Path: join(folder, changes.ConflictNameUpTo(cmp.Or(rules.Longest, longestName), names.name, names.at, names.number))}
		// The server would say so too, but until then programs would find this version there, and not the file that has the name.
		if _, isTaken, err := s.lookFor(s.ctx, r, to); err != nil {
			return err
		} else if isTaken {
			continue
		}
		if isFree, err := s.goTo(r, it, u, to, nil, more...); isFree || err != nil {
			return err
		}
	}
	return errNoName(*u)
}

// mostConflicts is how many names a version can find taken in a row.
const mostConflicts = 100

// goTo gives a version that is being sent another place, and with it its change. Without a base, that is because of a conflict; otherwise its
// own file is there. isFree is false if another change or another upload has the place, and then nothing has happened.
func (s *Service) goTo(r *run, it *item, u *upload, to wire.Location, base *changes.Base, more ...statement) (isFree bool, err error) {
	isConflict, isTaken := base == nil, false
	var gone error
	err = s.write(r, func(tx *sql.Tx) error {
		c, err := changes.Get(tx, it.change)
		if err != nil {
			if ignoreGone(err) == nil {
				gone, err = err, errStale
			}
			return err
		}
		name := key(to.Path, c.IgnoreCase)
		if isTaken, err = s.isReserved(tx, to, c.IgnoreCase, u.n); err != nil || isTaken {
			return err
		}
		if err := changes.Diverted(tx, c.N, to, base); err != nil {
			if isTaken = wire.CodeOf(err) == wire.CodeExists; isTaken {
				return nil
			}
			return err
		}
		if err := exec(tx, append(more, sqlf("UPDATE uploads SET target_path = ?, target_key = ? WHERE n = ?", to.Path, name, u.n))...); err != nil {
			return err
		}
		// A program can have stopped this, and given the change another place.
		return expectOne(tx.Exec("UPDATE items SET target_path = ?, renames = renames + ?, seen = NULL WHERE n = ?", to.Path, isConflict, it.n))
	})
	if err != nil || isTaken {
		return false, cmp.Or(gone, err)
	}
	u.Target, it.targetPath, it.seen = to, to.Path, seen{}
	if isConflict {
		it.renames++
	}
	s.report(changes.News{Changes: []int64{it.change}})
	return true, nil
}

// settleSending finishes an upload of a version that was interrupted, or deletes what is left of it.
func (s *Service) settleSending(r *run, t transfer, it item, u upload) {
	if u.receipt == nil || it.n == 0 {
		if u.version != 0 {
			s.letGo(r, it, u)
		}
		s.discard(r, t, it, u)
		return
	}
	u.Replaces = true
	err := s.read(r, func(tx *sql.Tx) error {
		c, err := changes.Get(tx, it.change)
		if u.Mode = c.Mode; err != nil { // then nobody can say any more who may read it
			u.Mode = changes.NewMode(0o600, changes.ModeBase)
		}
		return ignoreGone(err)
	})
	if err == nil {
		s.giveName(r, t, it, u)
	}
}

// letGo is for an upload from before a crash that begins anew, perhaps with a newer version. Then nobody needs the one that it has sent.
func (s *Service) letGo(r *run, it item, u upload) {
	news := changes.News{Changes: []int64{it.change}}
	err := s.write(r, func(tx *sql.Tx) error {
		err := exec(tx, sqlf("UPDATE uploads SET version = 0 WHERE n = ?", u.n))
		if err == nil {
			news.Files, err = changes.Discarded(tx, u.version)
		}
		return err
	})
	if err == nil && len(news.Files) > 0 {
		s.report(news)
	}
}

// giveName gives a version that is complete at the server its name there. Nothing stops that: it is short, and nobody could say whether it
// has happened.
func (s *Service) giveName(r *run, t transfer, it item, u upload) {
	if u.receipt.MTime == "" && !s.noteTime(r, it, &u) {
		return
	}
	if it.overOld() {
		if isOver := s.nameOver(r, t, &it, &u); isOver {
			return
		}
	}
	for names := (conflict{}); ; {
		err := s.ask(s.ctx, r, func() error { return s.files.Commit(s.ctx, u.Upload, *u.receipt) }, u.Target)
		if err == nil {
			s.sent(r, it, u, *u.receipt, "", sqlf("DELETE FROM uploads WHERE n = ?", u.n))
			return
		}
		// What has the name can also be this copy, if the server has damaged it since. Nobody can tell that from the file of somebody
		// else. So it stays too, and the version is sent once more. That costs an attempt, because the copy is gone.
		isChanged := err != nil && wire.CodeOf(err) == wire.CodeChanged && !errors.As(err, new(held))
		if errors.Is(err, ErrExists) || isChanged {
			var is *Receipt
			switch is, err = s.isNamedAlready(r, u); {
			case err == nil && is != nil:
				s.sentAlready(r, it, u, *is, "")
				return
			case err == nil:
				if err = s.divert(r, &it, &u, &names); err == nil {
					continue
				}
			}
		}
		if errors.Is(err, ErrDamaged) {
			s.notSent(r, it, u, err)
			return
		}
		s.notNamed(r, it, u, err)
		return
	}
}

// noteTime writes down which time the server shows for a copy, as long as it has the temporary name that nobody else knows. A look afterwards
// could already show the file of somebody else. It returns false if the step is over.
func (s *Service) noteTime(r *run, it item, u *upload) bool {
	_, copied := s.replacementOf(*u, trashRow{}).places()
	found, isLeft, err := s.lookFor(s.ctx, r, copied)
	if err == nil && !isLeft { // without its folder, it is on a disk that is away, and has time
		if _, folderErr := s.folder(s.ctx, r, above(copied)); isMissing(folderErr) || saysNothing(folderErr) {
			err = folderErr
		}
	}
	switch {
	case err == nil && (!isLeft || found.Kind != wire.File || found.Size != nil && *found.Size != u.receipt.Size):
		s.notSent(r, it, *u, wire.Errorf(wire.CodeRemoteError, "the copy of %q is gone or damaged: %w", shown(u.Target), ErrDamaged))
		return false
	case err != nil:
		s.notNamed(r, it, *u, err)
		return false
	}
	u.receipt.MTime = timeOf(found)
	return s.write(r, func(tx *sql.Tx) error {
		return exec(tx, sqlf("UPDATE uploads SET receipt = ? WHERE n = ?", packJSON(u.receipt), u.n))
	}) == nil
}

// nameOver is giveName for a name that the base has, which goes to the trash. It is like replace, except that a file of somebody else is a
// conflict. isOver is false if the version needs a name that nothing has.
func (s *Service) nameOver(r *run, t transfer, it *item, u *upload) (isOver bool) {
	defer s.leaveFolder(r, t, *it, *u, nil)
	var last error // why the last try has failed. Then somebody only looks how far it has come.
	hasStayed := false
	isUnproven := false // as in replace
	for times := 1; ; times++ {
		row, now, err := s.beginReplace(r, t, *it, *u)
		if err != nil {
			s.notNamed(r, *it, *u, err)
			return true
		}
		if row.n == 0 { // nobody can cancel it, so its transfer is gone
			s.notSent(r, *it, *u, errStale)
			return true
		}
		kept, err := s.askReplace(r, now, *u, Old{Place: row.place, Seen: it.seen.entry(), Ask: last != nil})
		settled := row.settled(kept.Old, u.item)
		if kept.Unseen {
			settled = append(row.unclear(), sqlf("UPDATE items SET replaced = 1 WHERE n = ?", u.item))
			kept.Warning = cmp.Or(kept.Warning, unseenOld(*u, row))
		}
		kept.Warning = cmp.Or(kept.Warning, tookOther(kept, it.seen, *u, row))
		settle := func(more ...statement) bool {
			return s.write(r, func(tx *sql.Tx) error { return exec(tx, append(settled, more...)...) }) == nil
		}
		isChanged := wire.CodeOf(err) == wire.CodeChanged && err != nil && !errors.As(err, new(held))
		switch {
		case err == nil:
			s.sent(r, *it, *u, *u.receipt, kept.Warning, append(settled, sqlf("DELETE FROM uploads WHERE n = ?", u.n))...)
			return true
		case errors.Is(err, ErrDamaged):
			s.notSent(r, *it, *u, err, settled...)
			return true
		case isChanged && kept.Old != nil:
			// Perhaps the version had the name for a moment. But nobody can prove that, and only this computer still has it.
			if err := s.divert(r, it, u, &conflict{}, settled...); err != nil {
				s.notNamed(r, *it, *u, err)
				return true
			}
			s.notSent(r, *it, *u, savedAgain{wire.Errorf(wire.CodeChanged, "somebody has changed the file at the server meanwhile, or the server has damaged it")})
			return true
		case isChanged, errors.Is(err, ErrExists):
			if !settle(sqlf("UPDATE items SET seen = NULL WHERE n = ?", it.n)) {
				return true
			}
			it.seen = seen{}
			return false
		case errors.Is(err, ErrNotMoved): // the last try has done nothing
			if !settle() {
				return true
			}
			if hasStayed {
				s.notNamed(r, *it, *u, wire.Errorf(wire.CodeRemoteError, "%q could not be replaced: %s", shown(u.Target), message(last)))
				return true
			}
			last, hasStayed = nil, true
			continue
		case isMissing(err), errors.Is(err, ErrCannotMove), errors.As(err, new(*Refused)): // the old file has its name
			if !settle() {
				return true
			}
			if isMissing(err) {
				s.forgetFolder(t, *it, upload{step: toTrash, Upload: Upload{Source: u.Target}})
				if times < mostNames {
					continue
				}
			}
			s.notNamed(r, *it, *u, whyNotReplaced(*u, err))
			return true
		}
		isUnproven = isUnproven || errors.As(err, new(Unproven))
		if s.postpone(r, *u, err) {
			return true
		}
		if isUnproven {
			err = Unproven{err}
		}
		if last == nil {
			last = err
			continue
		}
		copied := s.restOf(r, now, *u)
		if what := s.waitsFor(r, s.replacementOf(*u, row), copied); what != "" {
			s.holdOn(r, *u, what, err)
			return true
		}
		settled, warning := append(row.unclear(), sqlf("UPDATE items SET replaced = 1 WHERE n = ?", u.item)), unseenOld(*u, row)
		if old, err := s.lookAt(s.ctx, r, wire.Location{Connection: row.connection, Path: row.place}); err == nil {
			settled, warning = row.settled(&old, u.item), ""
		}
		if s.endsNamed(r, *it, *u, warning, settled...) {
			return true
		}
		s.doubtfulSending(r, now, *it, *u, row, err, copied)
		return true
	}
}

func unseenOld(u upload, row trashRow) string {
	return fmt.Sprintf("%q was replaced, but its old version cannot be seen in the trash, at %q.", shown(u.Target), shown(wire.Location{Connection: row.connection, Path: row.place}))
}

// doubtfulSending is doubtful for a version that a program has saved. It stays here, so the user can send it again.
func (s *Service) doubtfulSending(r *run, t transfer, it item, u upload, row trashRow, err error, copied restOfCopy) {
	news := changes.News{Changes: []int64{it.change}}
	isOver := s.write(r, func(tx *sql.Tx) error {
		if err := s.doubtful(tx, t, u, row, err, copied); err != nil {
			return err
		}
		failed, err := itemByNumber(tx, it.n)
		if err != nil {
			return err
		}
		if err := exec(tx, sqlf("UPDATE uploads SET version = 0 WHERE n = ?", u.n), sqlf("DELETE FROM items WHERE n = ?", it.n)); err != nil {
			return err
		}
		news.Files, err = changes.Failed(tx, it.change, u.version, failed.reason)
		return ignoreGone(err)
	})
	if isOver == nil {
		s.report(news)
	}
}

// ignoreGone is for a change that a program or the user can have taken away meanwhile.
func ignoreGone(err error) error {
	if err != nil && wire.CodeOf(err) == wire.CodeNotFound {
		return nil
	}
	return err
}

// dropCopy leaves an upload only so that settle deletes what is left of it. It has no version any more, because nobody needs the file in the
// spool for that.
func dropCopy(u upload) statement {
	return sqlf("UPDATE uploads SET receipt = NULL, version = 0, tries = 0, not_before = 0, starts = 0 WHERE n = ?", u.n)
}

// sent writes down that a version has its name at the server, with everything that belongs to it in one transaction.
func (s *Service) sent(r *run, it item, u upload, is Receipt, warning string, more ...statement) {
	mtime, _ := unpackTime(sql.NullString{String: is.MTime, Valid: is.MTime != noTime && is.MTime != ""})
	came := entry(u.Target.Path, &is.Size, mtime)
	if u.Mode.Shuts() { // some servers keep no permissions, and then nobody must believe that the file is private
		found, isThere, err := s.lookFor(s.ctx, r, u.Target)
		if err == nil && isThere && found.Size != nil && *found.Size == is.Size { // and not a file that somebody else has just put there
			came.Mode = found.Mode
		}
	}
	news := changes.News{Changes: []int64{it.change}, Came: map[wire.Location]wire.Entry{u.Target: came}, When: time.Now()}
	var seenElsewhere changes.News
	everywhere := s.seenAt(file, u.Target)
	err := s.write(r, func(tx *sql.Tx) (err error) {
		if warning != "" {
			if err := warn(tx, u.transfer, mostWarnings, warning); err != nil {
				return err
			}
		}
		// Only here, because the server can have the first names for it already. And a program can have given it another one meanwhile.
		if _, given := split(u.Target.Path); it.renames > 0 && given != changes.NameBefore(given) {
			text := fmt.Sprintf("Somebody else can have changed %q meanwhile, so what a program has saved there is called %q now.", changes.NameBefore(given), given)
			if err := warn(tx, u.transfer, mostNewNames, text); err != nil {
				return err
			}
		}
		if err := exec(tx, append(more, sqlf("UPDATE items SET state = 'done', verified = ?, size = ?, error = NULL, not_before = 0, starts = 0 WHERE n = ?", is.Verified, is.Size, u.item))...); err != nil {
			return err
		}
		news.Files, err = changes.Sent(tx, it.change, u.version, changes.Base{Size: is.Size, MTime: mtime, SHA256: is.Content(), Mode: fs.FileMode(came.Mode)}, time.Now())
		if err = ignoreGone(err); err == nil {
			seenElsewhere, err = elsewhere(tx, everywhere, u.Target)
			seenElsewhere.IsNew = !it.overOld()
		}
		return err
	})
	if err == nil {
		s.report(news, seenElsewhere)
	}
}

// notNamed is for a copy that is complete and did not get its name. There is a next try, unless it would get the same answer.
func (s *Service) notNamed(r *run, it item, u upload, err error) {
	if err != nil && isMissing(err) { // the copy is on a disk that is away, and has time
		s.holdOn(r, u, fmt.Sprintf("%q is complete at the server, but its folder is not there", shown(u.Target)), err)
		return
	}
	if !isRefusedForGood(err) && !hopeless(wire.CodeOf(err)) && s.postpone(r, u, err) {
		return
	}
	if !s.endsNamed(r, it, u, "") {
		s.notSent(r, it, u, lasting{err})
	}
}

// endsNamed is for a version that is about to be given up. One of the tries can have worked, and only its answer was lost: then the server has the
// file, and a program that deletes it would find it there again. As long as nobody can say that, the version waits. It returns false if the version has
// certainly not got its name. warning and more are for sent.
func (s *Service) endsNamed(r *run, it item, u upload, warning string, more ...statement) bool {
	is, err := s.isNamedAlready(r, u)
	switch {
	case canAnswerLater(err):
		s.holdOn(r, u, fmt.Sprintf("%q is complete at the server, but nobody can say whether it has its name", shown(u.Target)), err)
	case err != nil || is == nil:
		return false
	default:
		s.sentAlready(r, it, u, *is, warning, more...)
	}
	return true
}

// isNamedAlready returns the receipt for a version that is complete if something with exactly its content has its name, whoever has put it there.
func (s *Service) isNamedAlready(r *run, u upload) (*Receipt, error) {
	found, isTaken, err := s.lookFor(s.ctx, r, u.Target)
	if err != nil || !isTaken {
		return nil, err
	}
	isSame, err := s.hasContent(s.ctx, r, u.Target, found, u.receipt.Size, u.receipt.Content())
	if err != nil || !isSame {
		return nil, err
	}
	return &Receipt{Verified: "readback", Size: u.receipt.Size, SHA256: u.receipt.Content(), MTime: timeOf(found)}, nil
}

// sentAlready is sent for that. The copy is deleted next, and has no item any more: with one, it would look as if the file was still being sent.
func (s *Service) sentAlready(r *run, it item, u upload, is Receipt, warning string, more ...statement) {
	s.sent(r, it, u, is, warning, append(more, dropCopy(u), sqlf("UPDATE uploads SET item = -item WHERE n = ?", u.n))...)
}

// goesAway marks an error that goes away without any attempt.
type goesAway struct{ error }

func (g goesAway) Unwrap() error { return g.error }

// notSent writes down that a version was not sent, and what comes next: another try, or the change has failed. Then only the change is left,
// because the user decides there. What is left of the copy is deleted first. More statements belong to the same change, and if they are
// about the upload, they count.
func (s *Service) notSent(r *run, it item, u upload, err error, more ...statement) {
	if errors.Is(err, errStale) || errors.Is(err, errInterrupted) && s.ctx.Err() != nil {
		return // the row says what is left to do
	}
	news := changes.News{Changes: []int64{it.change}}
	written := s.write(r, func(tx *sql.Tx) error {
		if err := exec(tx, append([]statement{dropCopy(u)}, more...)...); err != nil {
			return err
		}
		c, getErr := changes.Get(tx, it.change)
		if ignoreGone(getErr) != nil {
			return getErr
		}
		attempts, notBefore, reason, isLast := it.attempts, time.Time{}, it.reason, false
		if !unsettled(err) {
			reason = s.payload(err)
		}
		switch now := time.Now(); {
		case unsettled(err), errors.As(err, new(savedAgain)):
		case errors.As(err, new(held)):
			notBefore = now // all others go first when the gate opens, see outcome
		case errors.Is(err, ErrAtWork):
			notBefore = now.Add(retryPauses[len(retryPauses)-1])
		case errors.As(err, new(goesAway)):
			notBefore = now.Add(retryPauses[0])
		case reason.Code == wire.CodePathNotFound && !errors.As(err, new(lasting)): // for as long as it takes, or until the user says something
			notBefore = now.Add(min(max(now.Sub(c.Since)/4, pauseForPlace), longestPause))
		default:
			attempts++
			isLast = hopeless(reason.Code) || isRefusedForGood(err) || attempts > len(retryPauses)
			notBefore = now.Add(retryPauses[min(attempts, len(retryPauses))-1])
		}
		next := sqlf("UPDATE items SET state = 'queued', attempts = ?, not_before = ?, starts = 0, error = ?, seen = NULL WHERE n = ?",
			attempts, packMoment(notBefore), packReason(reason), it.n)
		if isLast || getErr != nil || c.State != wire.ChangeQueued {
			next = sqlf("DELETE FROM items WHERE n = ?", it.n)
		}
		if err := exec(tx, next); err != nil {
			return err
		}
		// If a newer version waits, that is tried by itself, and nobody needs this one any more.
		if isLast && getErr == nil {
			news.Files, err = changes.Failed(tx, it.change, u.version, reason)
		} else {
			news.Files, err = changes.Discarded(tx, u.version)
		}
		return err
	})
	if written == nil {
		s.report(news)
	}
}

// isRefusedForGood reports whether every other try would end like this one.
func isRefusedForGood(err error) bool {
	var refused *Refused
	return errors.As(err, new(lasting)) || errors.As(err, &refused) && refused.Lasting || errors.Is(err, ErrCannotMove)
}
