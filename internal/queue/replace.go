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
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A copy can give a file the name that another one has at the target. The old one goes to the trash beside
// it first, and Files.Replace does both renames in one call. Before that, a row in the table trash says
// where the old file goes, with the number of the upload in it. Whoever clears the receipt of an upload or
// deletes its row settles the row in trash in the same transaction. So the database names the place of
// both files at every moment, and each state has one next action:
//
//   - A receipt and a row: Replace finds out how far the last call has come and goes on. If the transfer was
//     cancelled, it only finishes what has begun.
//   - A receipt and no row: nothing has happened to the old file. The row is written, unless the transfer was
//     cancelled. Then the receipt goes.
//   - No receipt: there is no row either. The rest of the upload is deleted, as for every copy.

// replaces reports whether the transfer can give a file the name that another one has.
func (t transfer) replaces() bool {
	return t.onConflict == wire.Replace || t.onConflict == wire.Update || t.onConflict == exactly
}

// overOld reports whether an item is to be copied over a file that has its name at the target.
func (it item) overOld() bool { return it.how == byCopy && it.seen.Kind != "" }

// ruleFor is what happens to a file if somebody else has its name by the time it is to get it. Only a file
// with the name of its source replaces another one, and nothing in a trash is replaced: the list of the
// trash would name something else then.
func (t transfer) ruleFor(it item) string {
	switch {
	case t.isPart():
		return exactly
	case t.takesAway() && it.parent != 0:
		return wire.KeepBoth // skip is about what was chosen, and its folder is a new one
	case !t.replaces():
		return t.onConflict
	}
	_, wanted := split(it.source.Path)
	_, given := split(it.targetPath)
	switch {
	case isInTrash(it.targetPath):
		return wire.Skip
	case key(writeSlash(wanted, "／"), true) != key(writeSlash(given, "／"), true):
		return wire.KeepBoth // it was chosen because it was free
	}
	return t.onConflict
}

// checkGoals refuses a source that lies at or below the place that one of the sources gets, unless it is its
// own target. It could be replaced before it was read.
func (c *covering) checkGoals(n wire.NewTransfer) error {
	goals := map[place]map[int]bool{} // the sources that get a place, by their numbers
	for i, source := range n.Sources {
		goal := *n.Target
		if _, name := split(source.Path); name != "" {
			goal.Path = join(goal.Path, name)
		}
		for _, at := range c.of(goal, source.Kind) {
			if goals[placeOf(at)] == nil {
				goals[placeOf(at)] = map[int]bool{}
			}
			goals[placeOf(at)][i] = true
		}
	}
	for i, source := range n.Sources {
		for _, place := range c.of(source.Location, source.Kind) {
			from := placeOf(place)
			for at, ok := from, true; ok; at, ok = at.above() {
				isOwn := goals[at][i]
				switch {
				case len(goals[at]) > 1 || len(goals[at]) == 1 && !isOwn:
					return wire.Errorf(wire.CodeBadRequest, "something else that was chosen would replace %q, perhaps before that was copied; copy the two one after the other", shown(source.Location)).WithField("sources")
				case isOwn && at != from:
					return wire.Errorf(wire.CodeBadRequest, "%q is inside of the folder in which its copy would replace files, so it could replace some of its own before they were copied; copy it to another folder first", shown(source.Location)).WithField("sources")
				}
			}
		}
	}
	return nil
}

// placeOver decides what becomes of a file whose name is taken at the target, by old.
func (f *folder) placeOver(it *item, parent string, old taken, t transfer) {
	target := wire.Location{Connection: t.target.Connection, Path: join(parent, old.name)}
	it.targetPath = target.Path
	ignoreCase := f.ignoreCase && !f.caseUnknown
	switch {
	case old.kind != file:
		it.skip("%q exists already at the target, and is not a file", old.name)
	case old.given:
		it.skip("another file of this transfer has the name %q at the target already", old.name)
	case newCovering(f.places).isWithin(target, wire.File, it.source, wire.File, ignoreCase): // also through two connections
		it.skip("%q is its own target", old.name)
	case isInTrash(target.Path):
		it.skip("%q exists already, and is in a trash or has a name like that of one, so it is not replaced", old.name)
	case t.onConflict == wire.Replace:
		it.seen = seen{Kind: wire.File}
	default:
		source, there := entry(it.source.Path, it.size, it.mtime), entry(target.Path, old.size, old.mtime)
		switch v := judge(source, there, f.step, f.longest); v {
		case isChanged:
			it.seen = seenAs(there)
		case isUnchanged:
			it.state = unchanged
		default:
			it.outdated = true
			it.skip("%s", v.reason(source, there, old.name, f.longest))
		}
	}
	f.addItem(*it)
}

// seenAs is what an item remembers of the file that it is to replace.
func seenAs(e wire.Entry) seen {
	s := seen{Kind: e.Kind, Size: e.Size}
	if e.MTime != nil {
		s.MTime = packTime(e.MTime).(string)
	}
	return s
}

// entry is the opposite of seenAs.
func (c seen) entry() *wire.Entry {
	mtime, _ := unpackTime(sql.NullString{String: c.MTime, Valid: c.MTime != ""})
	return &wire.Entry{Kind: c.Kind, Size: c.Size, MTime: mtime, Stamp: c.Stamp}
}

func errNoFile(u upload) error {
	return wire.Errorf(wire.CodeBadRequest, "%q exists already at the target, and is not a file", shown(u.Target))
}

func errItself(u upload) error {
	return wire.Errorf(wire.CodeBadRequest, "%q is the same file as %q, by another way", shown(u.Target), shown(u.Source))
}

func errCannotReplace(u upload) error {
	return wire.Errorf(wire.CodeCannotMove, "this connection cannot put %q into a trash, so it cannot be replaced", shown(u.Target))
}

// whyNotReplaced returns an error with a reason for people. ErrCannotMove alone has none, and is about the connection.
func whyNotReplaced(u upload, err error) error {
	if errors.Is(err, ErrCannotMove) && wire.CodeOf(err) != wire.CodeCannotMove {
		return errCannotReplace(u)
	}
	return err
}

// lookAtOld looks right before an upload at the file whose name it is to get, because the plan can be
// hours old. It also makes the folder in the trash: if there can be none, nothing has to be sent. An error
// ends the step, see leaveOld.
func (s *Service) lookAtOld(ctx context.Context, r *run, t transfer, it *item, u *upload) error {
	if isOne, _ := s.knownSides(t, *u); isOne {
		return errItself(*u)
	}
	found, err := s.lookAt(ctx, r, u.Target)
	isFree := isMissing(err)
	if err != nil && !isFree {
		if saysNothing(err) {
			return err
		}
		// An FTP server never says for certain that something is missing. A list without it has to do, as in
		// isListed: the upload looks at the name once more.
		if isThere, listErr := s.has(ctx, r, u.Target); isThere || listErr != nil {
			return cmp.Or(listErr, err)
		}
		isFree = true
	}
	now, isOutdated := seen{}, false
	var stays error
	switch {
	case t.isPart():
		if now = it.seen; isFree {
			stays = errGone(u.Target)
		} else if it.seen.compare(found) != nil {
			stays = errTaken(u.Target)
		} else {
			stays = s.isInside(ctx, r, t, u.Target, false)
		}
	case isFree:
	case found.Kind != wire.File:
		stays = errNoFile(*u)
	case t.onConflict == wire.Replace:
		now.Kind = wire.File
	default:
		step, err := s.stepIn(ctx, r, t, *it, above(u.Target))
		if err != nil {
			return err
		}
		rules, err := s.rules(ctx, r, u.Target)
		if err != nil {
			return err
		}
		switch v := judge(u.Seen, found, step, rules.Longest); v {
		case isChanged:
			now = seenAs(found)
		case isUnchanged:
			stays = errUnchanged
		default:
			_, name := split(u.Target.Path)
			isOutdated, stays = true, wire.Errorf(wire.CodeBadRequest, "%s", v.reason(u.Seen, found, name, rules.Longest))
		}
	}
	if isFree || stays != nil {
		// This can be the disk below that of the target, and nobody looks again at what is decided here.
		if err := s.sameDisk(ctx, r, t); err != nil {
			return err
		}
		if it.outdated = isOutdated; stays != nil {
			return stays
		}
	}
	if isFree {
		s.leaveFolder(r, t, *it, *u, nil)
	}
	if packSeen(now) != packSeen(it.seen) {
		err := s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE items SET seen = ? WHERE n = ?", packSeen(now), it.n))
		})
		if err != nil {
			return err
		}
		it.seen = now
	}
	if u.Replaces = !isFree; isFree {
		return nil
	}
	_, err = s.folderForOld(ctx, r, t, *u)
	return err
}

// errUnchanged means that the target has the file already.
var errUnchanged = errors.New("the target has this file already")

// leaveOld ends a step before anything was sent, because of an error of lookAtOld.
func (s *Service) leaveOld(ctx context.Context, r *run, t transfer, it item, u upload, err error) {
	forget := u.unsent()
	switch {
	case errors.Is(err, errUnchanged):
		_ = s.write(r, func(tx *sql.Tx) error {
			return exec(tx, append(forget, sqlf("UPDATE items SET state = 'unchanged', error = NULL, starts = 0 WHERE n = ?", it.n))...)
		})
	case it.outdated:
		s.conclude(r, it, queued, err, append(forget, sqlf("UPDATE transfers SET outdated = outdated + 1 WHERE n = ?", t.n))...)
	default:
		err = s.refresh(ctx, r, t, &it, err)
		s.conclude(r, it, queued, err, forget...)
	}
	s.leaveFolder(r, t, it, u, err)
}

// takenSince is for an upload that has sent nothing, because its name was free when somebody looked and is
// taken now. The item begins again, with a look at what has the name.
func (s *Service) takenSince(r *run, it item, u upload) {
	_ = s.write(r, func(tx *sql.Tx) error {
		return exec(tx,
			sqlf("DELETE FROM uploads WHERE n = ?", u.n),
			sqlf("UPDATE items SET state = 'queued', seen = ?, renames = renames + 1, not_before = 0, starts = 0 WHERE n = ?", packSeen(seen{Kind: wire.File}), it.n))
	})
}

// folderForOld returns the folder in the trash for a file that is replaced.
func (s *Service) folderForOld(ctx context.Context, r *run, t transfer, u upload) (string, error) {
	folder, err := s.trashFolder(ctx, r, t, above(u.Target))
	if wire.CodeOf(err) == wire.CodeCannotMove {
		err = errCannotReplace(u)
	}
	return folder, err
}

// leaveFolder is for a step after which nothing has come to the folder in the trash that was made for it. If
// a connection does not answer, the folder is still needed. If the step does not know the folder, an
// earlier one can have made it that was interrupted, or has got no answer.
func (s *Service) leaveFolder(r *run, t transfer, it item, u upload, err error) {
	if errors.As(err, new(held)) {
		return
	}
	s.mu.Lock()
	folders := []wire.Location{r.folder}
	s.mu.Unlock()
	if folders[0].Path == "" {
		folders = nil
		if it.overOld() || it.isOver() {
			folders = trashOf(u.Target, t.operationName())
		}
	}
	for _, folder := range folders {
		folder.Path = join(folder.Path, "something")
		s.tidy(r, folder)
	}
}

// sides are the two folders of a file that is copied.
type sides struct{ source, target wire.Location }

func (u upload) sides() sides { return sides{above(u.Source), above(u.Target)} }

// knownSides says what proveApart has found out about the folders of an upload. If only one of the two files is encrypted, they are two also in
// one folder.
func (s *Service) knownSides(t transfer, u upload) (isOne, known bool) {
	if !s.canHaveOneName(u) {
		return false, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.memory[t.n]; m != nil {
		isOne, known = m.sides[u.sides()]
	}
	return isOne, known
}

// proveApart is for an upload that is complete and does not have its name yet. A second connection, or a
// link on the way, can lead to the same folder. Then the file that is to be replaced is the one that was
// read. If that is so, the temporary file, whose name nobody else has, can be seen beside the source.
func (s *Service) proveApart(r *run, t transfer, u upload) error {
	isOne, known := s.knownSides(t, u)
	if !known {
		var err error
		beside := wire.Location{Connection: u.Source.Connection, Path: join(above(u.Source).Path, s.temporaryName(u.Upload))}
		if isOne, err = s.has(s.ctx, r, beside); err != nil {
			return err
		}
		s.mu.Lock()
		if m := s.memory[t.n]; m != nil {
			if m.sides == nil {
				m.sides = map[sides]bool{}
			}
			m.sides[u.sides()] = isOne
		}
		s.mu.Unlock()
	}
	if isOne {
		return errItself(u)
	}
	return nil
}

// canHaveOneName reports whether the source and the target of an upload can have the same name at their servers. Nobody knows the names of a
// file that is stored in parts, and then there is only the folder around it, see Places.Covers.
func (s *Service) canHaveOneName(u upload) bool {
	nameOf := func(at wire.Location) string {
		_, name := split(at.Path)
		return key(writeSlash(name, "／"), true)
	}
	name, folders := nameOf(s.places.Covers(u.Target, wire.File)[0]), s.places.Covers(above(u.Source), wire.Folder)
	return slices.ContainsFunc(s.places.Covers(u.Source, wire.File), func(at wire.Location) bool {
		return nameOf(at) == name || slices.Contains(folders, at)
	})
}

// temporaryName is the name of an upload until it gets the final one, see Upload.Item. It goes by the final name at the server.
func (s *Service) temporaryName(u Upload) string {
	_, final := split(s.places.Covers(u.Target, wire.File)[0].Path)
	return names.Temporary(u.Item, final)
}

// beginReplace returns the row in the trash of the file whose name an upload gets, and writes it if there is
// none. now is the transfer as it is at this moment. If it does not want the copy any more and nothing has
// begun, the row has no number.
func (s *Service) beginReplace(r *run, t transfer, it item, u upload) (row trashRow, now transfer, err error) {
	find := func(tx *sql.Tx) (err error) {
		if now, err = transferByNumber(tx, t.n); errors.Is(err, sql.ErrNoRows) {
			now = transfer{state: cancelled}
		} else if err != nil {
			return err
		}
		row, err = scanTrash(tx.QueryRow("SELECT "+trashColumns+" FROM trash WHERE upload = ? AND upload <> 0", u.n))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if err := s.read(r, find); err != nil {
		return trashRow{}, transfer{}, err // perhaps only a part of it was read, and that says nothing
	}
	if row.n != 0 {
		s.mu.Lock()
		r.folder = above(wire.Location{Connection: row.connection, Path: row.place}) // see leaveFolder
		s.mu.Unlock()
	}
	if row.n != 0 || now.state == cancelled {
		return row, now, nil
	}
	if t.isPart() { // to send a large file can have taken hours
		if err := s.isInside(s.ctx, r, t, u.Target, false); wire.CodeOf(err) == wire.CodeChanged {
			return row, now, lasting{err}
		} else if err != nil {
			return row, now, err
		}
	}
	path, err := s.folderForOld(s.ctx, r, t, u)
	if err != nil {
		return row, now, err
	}
	err = s.write(r, func(tx *sql.Tx) error {
		// It can have been cancelled until now. Once the row is there, both renames are finished.
		if err := find(tx); err != nil || now.state == cancelled {
			return err
		}
		_, name := split(u.Target.Path)
		old := upload{n: u.n, Upload: Upload{Item: strings.ToLower(rand.Text()), Source: u.Target}}
		// An earlier try can have put an older version there.
		for names := (folder{ignoreCase: true}); ; {
			given := names.free(name, file)
			old.Target = wire.Location{Connection: u.Target.Connection, Path: join(path, given)}
			isUsed, err := has(tx, "SELECT 1 FROM trash WHERE connection = ? AND place_key = ?", old.Target.Connection, key(old.Target.Path, true))
			if err != nil {
				return err
			}
			if !isUsed {
				break
			}
			names.add(taken{name: given, kind: file})
		}
		if err := writeTrash(tx, now, item{n: it.n, kind: file}, old); err != nil {
			return err
		}
		err := exec(tx,
			sqlf("UPDATE trash SET replaced = 1 WHERE id = ?", old.Item),
			// Somebody can have made the file a moment ago, and settle has to know that.
			sqlf("UPDATE items SET seen = ? WHERE n = ? AND seen IS NULL", packSeen(seen{Kind: wire.File}), it.n))
		if err != nil {
			return err
		}
		return find(tx)
	})
	return row, now, err
}

// settled returns the changes for the row of a file that was to be replaced, once it is known whether that
// is at its place in the trash.
func (e trashRow) settled(kept *wire.Entry, item int64) []statement {
	if kept == nil {
		return []statement{sqlf("DELETE FROM trash WHERE n = ?", e.n)}
	}
	return []statement{
		sqlf("UPDATE trash SET upload = 0, kind = ?, size = ?, mtime = ?, created_at = ? WHERE n = ?",
			storedKind(kept.Kind), packSize(kept.Size), packTime(kept.MTime), time.Now().UnixMilli(), e.n),
		sqlf("UPDATE items SET replaced = 1 WHERE n = ?", item),
	}
}

// unclear is settled for a file of which nobody knows whether it is there. It stays in the list, so that
// somebody can look for it.
func (e trashRow) unclear() []statement { return doubtOld("n = ?", e.n) }

// replace gives an upload that is complete the name that a file has. Like commit, it goes on after a
// pause. A cancellation stops it only as long as nothing has happened to the old file.
func (s *Service) replace(r *run, t transfer, it item, u upload) {
	defer s.leaveFolder(r, t, it, u, nil)
	var last error      // why the last try has failed. Then somebody only looks how far it has come.
	isUnproven := false // see Unproven. Whatever the next try or a look at the target folder says, it does not take that back.
	for times := 1; ; times++ {
		row, now, err := s.beginReplace(r, t, it, u)
		if err != nil {
			s.notReplaced(r, now, u, s.orTarget(r, now, err))
			return
		}
		if row.n == 0 {
			s.dropReplace(r, u)
			return
		}
		old := Old{Place: row.place, Ask: now.state == cancelled || last != nil}
		if now.onConflict == wire.Update || now.isPart() {
			old.Seen = it.seen.entry()
		}
		kept, err := s.askReplace(r, now, u, old)
		settled := row.settled(kept.Old, u.item)
		if kept.Unseen {
			settled = append(row.unclear(), sqlf("UPDATE items SET replaced = 1 WHERE n = ?", u.item))
		}
		settle := func() bool { // on its own, if more is to follow for the upload
			return s.write(r, func(tx *sql.Tx) error { return exec(tx, settled...) }) == nil
		}
		isChanged := wire.CodeOf(err) == wire.CodeChanged && !errors.As(err, new(held))
		hasStayed := errors.Is(err, ErrNotMoved) || isChanged && kept.Old == nil && old.Ask
		switch {
		case err == nil && kept.Unseen:
			// A relative link leads nowhere from there, and then such a server says that nothing is there.
			kept.Warning = fmt.Sprintf("%q was replaced, but its old version cannot be seen in the trash, at %q. Most servers do not show a symbolic link that leads nowhere; otherwise somebody has taken it away.",
				shown(u.Target), shown(wire.Location{Connection: row.connection, Path: row.place}))
			s.replaced(r, t, u, kept, settled)
			return
		case err == nil:
			s.replaced(r, t, u, kept, settled)
			return
		case errors.Is(err, ErrExists) && kept.Old != nil: // it is in the trash, and somebody has made a new one
			if old.Ask || times >= mostNames {
				what := "somebody has made %q again"
				if times >= mostNames {
					what = "a program seems to make %q again and again"
				}
				s.abandon(r, u, failed, wire.Errorf(wire.CodeRemoteError, what+", so that file keeps the name; the old version is in the trash", shown(u.Target)), settled...)
				return
			}
			if !settle() {
				return
			}
			continue
		case errors.Is(err, ErrDamaged):
			s.copyAgain(r, now, it, u, err, settled...)
			return
		case hasStayed && (last == nil || now.state == cancelled):
			s.dropReplace(r, u, settled...)
			return
		case hasStayed:
			if !s.isNamed(r, u) {
				_, copied := s.replacementOf(u, row).places()
				s.holdOn(r, u, fmt.Sprintf("the new version is complete, but could not get the name %q yet, which perhaps nothing has now; it is at %q", shown(u.Target), shown(copied)), last, settled...)
				return
			}
			s.abandon(r, u, failed, errNotReplaced(u, last), settled...)
			return
		case isChanged && kept.Old != nil:
			s.abandon(r, u, failed, wire.Errorf(wire.CodeChanged,
				"something else has the name of %q, and the copy is gone, so nothing was done with it; perhaps the copy had the name before, and somebody has changed it or the server has damaged it since; look at it, and delete it if you want to copy the file again; the old version is in the trash, at %q",
				shown(u.Target), shown(wire.Location{Connection: row.connection, Path: row.place})), settled...)
			return
		case isChanged && now.isPart():
			s.abandon(r, u, failed, errTaken(u.Target), settled...)
			return
		case isChanged && now.onConflict == wire.Update:
			s.copyAgain(r, now, it, u, errOtherVersion(u), settled...)
			return
		case isChanged:
			s.abandon(r, u, skipped, errNoFile(u), settled...)
			return
		case isMissing(err), errors.Is(err, ErrCannotMove), errors.As(err, new(*Refused)): // the old file has its name
			if !settle() {
				return
			}
			if isMissing(err) {
				s.forgetFolder(t, it, upload{step: toTrash, Upload: Upload{Source: u.Target}})
				if times < mostNames {
					continue
				}
			}
			s.notReplaced(r, now, u, err)
			return
		}
		isUnproven = isUnproven || errors.As(err, new(Unproven))
		err = s.orTarget(r, now, err)
		if s.postpone(r, u, err) {
			return
		}
		if last != nil {
			if isUnproven {
				err = Unproven{err}
			}
			copied := s.restOf(r, now, u)
			if now.state != cancelled {
				if what := s.waitsFor(r, s.replacementOf(u, row), copied); what != "" {
					s.holdOn(r, u, what, err)
					return
				}
			}
			_ = s.write(r, func(tx *sql.Tx) error { return s.doubtful(tx, now, u, row, err, copied) })
			return
		}
		last = err
	}
}

// isNamed reports whether something certainly has the final name of an upload.
func (s *Service) isNamed(r *run, u upload) bool {
	_, err := s.lookAt(s.ctx, r, u.Target)
	return err == nil
}

// restOfCopy is what the temporary file of an upload is worth if nobody knows whether it has replaced a file.
type restOfCopy int

const (
	copyNeeded  restOfCopy = iota // perhaps nothing has the name, so it stays: the next try or the user can give it that
	copySpare                     // something certainly has the name
	copyDamaged                   // it is certainly not what was proven any more
	copyGone                      // it is certainly not there any more
)

func (s *Service) restOf(r *run, t transfer, u upload) restOfCopy {
	if s.isNamed(r, u) {
		return copySpare
	}
	_, copied := s.replacementOf(u, trashRow{}).places()
	isThere, err := s.has(s.ctx, r, copied)
	if err != nil {
		return copyNeeded
	}
	if isThere {
		found, err := s.lookAt(s.ctx, r, copied)
		rules, _ := s.rules(s.ctx, r, u.Target)
		if err == nil && (found.Kind != wire.File || isOtherSize(&u.receipt.Size, found.Size, rules.Longest)) {
			return copyDamaged
		}
		return copyNeeded
	}
	if s.sameDisk(s.ctx, r, t) != nil {
		return copyNeeded // without its disk, everything seems to be gone
	}
	return copyGone
}

// waitsFor says what the next try can still bring to the name of a file: the copy, or the old version if the copy is no
// good. It is empty if neither of them is there, or if something has the name.
func (s *Service) waitsFor(r *run, one replacement, copied restOfCopy) string {
	switch copied {
	case copyNeeded:
		return fmt.Sprintf("the new version is complete, but could not get the name %q yet, which perhaps nothing has now; %s", shown(one.Target), one.where())
	case copySpare:
		return ""
	}
	// If a server does not show it there, because it is a link, no try brings it back either.
	old, _ := one.places()
	if _, err := s.lookAt(s.ctx, r, old); err != nil && !saysNothing(err) {
		return ""
	}
	return fmt.Sprintf("the copy of %q is gone or damaged, and the old version could not get its name back yet; it is there or at %q", shown(one.Target), shown(old))
}

// holdOn is for a name that perhaps nothing has, although a file is there that has to get it, see waitsFor and canHaveMoved. So the next
// try has to go on, for as long as it takes or until the user cancels the transfer. what says so, and where the files are
// meanwhile, because neither the list of the trash nor a warning does. More statements belong to the same change.
func (s *Service) holdOn(r *run, u upload, what string, err error, more ...statement) {
	code := wire.CodeOf(err)
	if !isOutage(err) && code != wire.CodePaused {
		code = wire.CodeRemoteError // it is tried again, also if this alone would be no reason for that
	}
	reason := s.payload(wire.Errorf(code, "%s: %s", what, message(err)))
	_ = s.write(r, func(tx *sql.Tx) error {
		return exec(tx, append(more,
			sqlf("UPDATE uploads SET not_before = ?, starts = 0 WHERE n = ?", packMoment(time.Now().Add(retryPauses[len(retryPauses)-1])), u.n),
			sqlf("UPDATE items SET error = ? WHERE n = ? AND state IN ('copying', 'committing')", packReason(reason), u.item))...)
	})
}

// orTarget returns the error of the target folder instead of another one, if there is one. As long as the
// folder is not there, nobody finds out anything, and the transfer waits for it.
func (s *Service) orTarget(r *run, t transfer, err error) error {
	if noAnswer(err) || t.n == 0 || t.state == cancelled {
		return err
	}
	return cmp.Or(s.needTarget(s.ctx, r, t), err)
}

// askReplace calls Replace for an upload. What that finds on another disk than the right one says nothing.
func (s *Service) askReplace(r *run, t transfer, u upload, old Old) (kept Kept, err error) {
	err = s.ask(s.ctx, r, func() (err error) {
		kept, err = s.files.Replace(s.ctx, u.Upload, *u.receipt, old)
		return err
	}, u.Target)
	if unsettled(err) || errors.As(err, new(held)) {
		return kept, err
	}
	if gone := s.sameDisk(s.ctx, r, t); gone != nil && (noAnswer(gone) || wire.CodeOf(gone) == wire.CodePathNotFound) {
		return Kept{}, gone
	}
	if kept.Old == nil && !kept.Unseen && (err == nil || errors.Is(err, ErrDamaged)) {
		// These two can also be the answers of another disk that was there only for this one call. The old file
		// would be in no list any more.
		place := wire.Location{Connection: u.Target.Connection, Path: old.Place}
		if isThere, hasErr := s.has(s.ctx, r, place); hasErr != nil {
			return Kept{}, hasErr
		} else if isThere {
			return Kept{}, wire.Errorf(wire.CodeRemoteError, "the old version is in the trash after all, at %q", shown(place))
		}
	}
	return kept, err
}

// replaced writes down that a file has the name of an older one, and where that is.
func (s *Service) replaced(r *run, t transfer, u upload, kept Kept, settled []statement) {
	receipt := s.shownNow(r, t, u, *u.receipt)
	var news changes.News
	everywhere := s.seenAt(file, u.Target)
	err := s.write(r, func(tx *sql.Tx) (err error) {
		if kept.Warning != "" {
			if err := warn(tx, u.transfer, mostWarnings, kept.Warning); err != nil {
				return err
			}
		}
		if news, err = byPeople(tx, false, everywhere); err != nil {
			return err
		}
		return cmp.Or(exec(tx, append(settled, named(u, receipt)...)...), saveResult(tx, u, receipt))
	})
	if err == nil {
		s.report(news)
	}
}

// dropReplace ends the upload of a transfer that was cancelled, if nothing has changed at the target. The
// copy is deleted next.
func (s *Service) dropReplace(r *run, u upload, settled ...statement) {
	_ = s.write(r, func(tx *sql.Tx) error {
		return exec(tx, append(settled, takeBack(u), sqlf("UPDATE items SET state = 'queued', error = NULL, starts = 0 WHERE n = ?", u.item))...)
	})
}

// notReplaced is for an error after which the old file has its name, and no row in the trash. There is a
// next try, unless it would get the same answer.
func (s *Service) notReplaced(r *run, t transfer, u upload, err error) {
	err = whyNotReplaced(u, err)
	var refused *Refused
	code, isLasting := wire.CodeOf(err), errors.As(err, new(lasting)) || errors.As(err, &refused) && refused.Lasting
	switch {
	case t.state == cancelled:
		s.dropReplace(r, u)
	case !isLasting && code != wire.CodeCannotMove && code != wire.CodeBadRequest && s.postpone(r, u, err):
	case code == wire.CodeBadRequest:
		s.abandon(r, u, skipped, errNotReplaced(u, err)) // it is a place of the engine, see outcome
	default:
		s.abandon(r, u, failed, errNotReplaced(u, err))
	}
}

func errNotReplaced(u upload, err error) error {
	return wire.Errorf(wire.CodeOf(err), "the copy is complete, but %q was not replaced: %s", shown(u.Target), message(err))
}

// errOtherVersion is for an update that has compared another file than the one that has the name now. The
// next attempt compares again.
func errOtherVersion(u upload) error {
	return wire.Errorf(wire.CodeRemoteError, "%q was changed at the target during the copy", shown(u.Target))
}

// doubtful is for a file of which nobody finds out whether it was replaced. The old version is in the list of
// the trash then. What is left of the copy is deleted next, unless it is needed.
func (s *Service) doubtful(tx *sql.Tx, t transfer, u upload, row trashRow, err error, copied restOfCopy) error {
	code := wire.CodeOf(err)
	if errors.As(err, new(Unproven)) {
		code = wire.CodeChanged // or another try of an update could take a damaged file for unchanged, see failedAgain
	} else if !isOutage(err) {
		code = wire.CodeRemoteError // clients take the others for a proof that nothing has happened
	}
	old, temporary := s.replacementOf(u, row).places()
	where := fmt.Sprintf("whether %q was replaced; look for the old version there and at %q", shown(u.Target), shown(old))
	rest := sqlf("DELETE FROM uploads WHERE n = ?", u.n)
	switch copied {
	case copyNeeded:
		where += fmt.Sprintf(", and for the new one, which is complete, there and at %q", shown(temporary))
	case copyGone:
		where += fmt.Sprintf("; its copy %q is not there any more", shown(temporary))
	case copyDamaged:
		where += fmt.Sprintf("; its copy %q was damaged", shown(temporary))
		rest = takeBack(u)
	case copySpare:
		rest = takeBack(u)
	}
	s.log.Warn("nobody knows whether a file was replaced", "transfer", t.id, "target", u.Target.Path, "old", row.place, "error", err)
	if isUnseen, err := nobodyLooks(tx, u.transfer); err != nil {
		return err
	} else if isUnseen {
		if err := warn(tx, u.transfer, mostWarnings, "Nobody knows "+where+"."); err != nil {
			return err
		}
	}
	return exec(tx, append(row.unclear(),
		rest,
		sqlf("UPDATE items SET state = 'failed', error = ?, starts = 0 WHERE n = ?",
			packReason(s.payload(wire.Errorf(code, "nobody knows %s: %s", where, message(err)))), u.item))...)
}

// replacement is an upload that can have begun to replace a file, with the row of that in the trash.
type replacement struct {
	upload
	old       trashRow
	temporary wire.Location // where the new file is until it gets the name
}

func (s *Service) replacementOf(u upload, old trashRow) replacement {
	if u.step == byMove { // no copy, see over.go
		return replacement{u, old, u.Source}
	}
	return replacement{u, old, wire.Location{Connection: u.Target.Connection, Path: join(above(u.Target).Path, s.temporaryName(u.Upload))}}
}

// replacements returns those among some uploads.
func (s *Service) replacements(tx *sql.Tx, which string, args ...any) ([]replacement, error) {
	uploads, err := list(tx, scanUpload, "SELECT "+uploadColumns+" FROM uploads WHERE "+which+" AND n IN (SELECT upload FROM trash WHERE upload <> 0 AND replaced = 1) ORDER BY n", args...)
	if err != nil {
		return nil, err
	}
	all := make([]replacement, len(uploads))
	for i, u := range uploads {
		old, err := scanTrash(tx.QueryRow("SELECT "+trashColumns+" FROM trash WHERE upload = ? AND upload <> 0", u.n))
		if err != nil {
			return nil, err
		}
		all[i] = s.replacementOf(u, old)
	}
	return all, nil
}

// places are the names of the two files, as long as the old version has not its own or the new one has not
// got it. Nothing else ever has them.
func (r replacement) places() (old, new wire.Location) {
	return wire.Location{Connection: r.old.connection, Path: r.old.place}, r.temporary
}

// where says where the two files are.
func (r replacement) where() string {
	old, temporary := r.places()
	return fmt.Sprintf("the old version is there or at %q, and the new one there or at %q", shown(old), shown(temporary))
}

// pendingIn is pending for an upload that can be about to replace a file.
func (s *Service) pendingIn(tx *sql.Tx, u upload) (string, error) {
	open, err := s.replacements(tx, "n = ?", u.n)
	if err != nil {
		return "", err
	}
	if len(open) > 0 {
		return fmt.Sprintf("It is not known yet whether %q was replaced: %s. That is found out as soon as possible. If the target folder never comes back, remove the transfer from the list; the old version is in the list of the trash then.",
			shown(u.Target), open[0].where()), nil
	}
	isDropped := false
	if u.step == byCopy && u.receipt != nil {
		isDropped, err = has(tx, `SELECT 1 FROM items JOIN transfers ON transfers.n = items.transfer
			WHERE items.n = ? AND items.seen IS NOT NULL AND transfers.state = 'cancelled'`, u.item)
	}
	if isDropped {
		return fmt.Sprintf("The copy of %q is complete, but the transfer was cancelled before %q was replaced. The copy is deleted as soon as that is possible.",
			shown(u.Source), shown(u.Target)), err
	}
	if err == nil && u.step == byCopy && u.item != 0 && u.receipt != nil {
		if isListed, err := has(tx, "SELECT 1 FROM transfers WHERE n = ?", u.transfer); err != nil || !isListed { // see ruleFor
			return fmt.Sprintf("The copy of %q is complete, but does not have its name at the target yet. As soon as that is possible, it gets the name, or it is deleted if something else has that.",
				shown(u.Source)), err
		}
	}
	if err == nil && u.step == toErase {
		// What a bucket only hides is not in that folder.
		if isHidden, err := has(tx, "SELECT 1 FROM trash WHERE way = 'versions' AND "+isInside, inside(u.Source)...); err != nil || isHidden {
			return "The service may still be deleting for good what was chosen. What is left of it is known as soon as that has ended.", err
		}
	}
	isOriginal := false
	if err == nil && u.step == toTrash {
		isOriginal, err = has(tx, "SELECT 1 FROM trash WHERE id = ? AND moved_to IS NOT NULL", u.Item)
	}
	return u.pending(isOriginal), err
}

// leaveReplacements is for a transfer that somebody takes from the list. That is refused as long as a file
// that it replaces is on its way: without the transfer nobody would know the disk of its target. But if the
// server has answered and the target folder is lost, only the user can know that it never comes back, and
// this is how they say so. Otherwise nothing else could ever go there. The old version is in the list of the
// trash then, and nothing is on another disk: only the right one had the two files. If that comes back after
// all, the copy is still there too, because perhaps nothing has its name.
func (s *Service) leaveReplacements(tx *sql.Tx, t transfer, isLost bool) error {
	open, err := s.replacements(tx, "transfer = ?", t.n)
	if err != nil {
		return err
	}
	for _, one := range open {
		if !isLost {
			return wire.Errorf(wire.CodeInUse, "it is not known yet whether %q was replaced: %s; the transfer can be removed when its server has answered", shown(one.Target), one.where())
		}
		if err := s.doubtful(tx, t, one.upload, one.old, wire.Errorf(wire.CodePathNotFound, "the target folder is not there"), copyNeeded); err != nil {
			return err
		}
	}
	return nil
}

// step is how exactly the target of an update keeps the times of files, or 0 if it does not.
func (t transfer) step() time.Duration { return time.Duration(t.timeStep.Int64) }
