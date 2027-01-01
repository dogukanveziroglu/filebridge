package queue

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The disk of the target folder can go away at any time, or be missing after a restart. An
// empty folder is then in its place, or none at all, or the folder of another disk. What is copied
// there would end up where nobody looks for it. So the queue never makes the target folder, and
// looks again and again whether it is still the same one.
//
// It knows it by a marker: a small file that it puts there before anything else and deletes at the
// end. The random name of the file is found nowhere else. The files that were copied prove less,
// because an earlier copy can have left the same names on the disk below. If the marker is gone,
// somebody can have deleted it, and only the user can say so.
//
// On the local disk, the place where the disk is mounted is compared first. If that has changed,
// the disk is certainly missing, and the user can read which one.

// folder looks for a folder and for the place where its disk is mounted.
func (s *Service) folder(ctx context.Context, r *run, at wire.Location) (mount string, err error) {
	err = s.ask(ctx, r, func() (err error) {
		mount, err = s.files.Folder(ctx, at)
		return err
	}, at)
	return mount, err
}

// noAnswer is true for errors that say nothing about the target, because the step was stopped, a
// gate has closed or the connection does not exist any more.
func noAnswer(err error) bool {
	return unsettled(err) || errors.As(err, new(held)) || wire.CodeOf(err) == wire.CodeNotFound
}

// needTarget returns nil if the target folder is there. A transfer that has seen it before
// waits until it is back. Otherwise the user has named a wrong one, or it has no connection any
// more: that has to be seen, and the error is returned as it is.
func (s *Service) needTarget(ctx context.Context, r *run, t transfer) error {
	found, isLocal := noTrace, t.mount.String != ""
	if !isLocal {
		var err error
		found, err = s.trace(ctx, r, t)
		switch {
		case noAnswer(err):
			return err
		case found == traceFound: // and so is the folder
			s.open(t.id)
			return nil
		}
		// Any other error leaves it to sameDisk, after the step.
	}
	mount, err := s.folder(ctx, r, t.target)
	switch {
	case noAnswer(err):
		return err
	case t.isElsewhere(mount):
		return s.waitForTarget(r, t, errElsewhere(t))
	case err != nil && found == tracesGone && wire.CodeOf(err) != wire.CodePathNotFound:
		return s.waitForMarker(r, t, t.marker) // which says more
	case err != nil && (t.mount.Valid || t.targetHas != "" && wire.CodeOf(err) == wire.CodePathNotFound || s.hasSeen(r, t)):
		return s.waitForTarget(r, t, aboutTarget(err))
	case err != nil:
		return aboutTarget(err)
	}
	if isLocal {
		if found, err = s.trace(ctx, r, t); noAnswer(err) {
			return err
		}
	}
	// A copy has a marker later. Nothing else tells the folder of a move from the one below its disk.
	// Of a move to another connection, everything depends on the right folder, so there this counts until the first
	// file is there.
	isEmpty := t.takesAway() && found == noTrace && t.files.Done == 0
	if found != tracesGone && (!t.mount.Valid || !t.copies() || isEmpty) {
		if err := s.needSeen(ctx, r, t); err != nil {
			return err
		}
	}
	switch {
	case found == tracesGone:
		return s.waitForMarker(r, t, t.marker)
	case !t.mount.Valid:
		err := s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE transfers SET target_mount = ? WHERE n = ?", mount, t.n))
		})
		if err != nil {
			return err
		}
	}
	s.open(t.id)
	return nil
}

// hasSeen reports whether a step has seen the target folder since this one has read the transfer. Several begin at once.
func (s *Service) hasSeen(r *run, t transfer) (seen bool) {
	err := s.read(r, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT target_mount IS NOT NULL FROM transfers WHERE n = ?", t.n).Scan(&seen)
	})
	return err == nil && seen
}

// needSeen makes sure that the target folder has what the client has seen in it. If that is gone, the
// transfer waits until it is back or the user says that the folder is the right one, see Pause. A move to another
// connection takes no such answer, because the originals would go too. Nothing is copied yet, so nothing is lost if the user
// cancels it and asks again.
func (s *Service) needSeen(ctx context.Context, r *run, t transfer) error {
	if t.targetHas == "" {
		return nil
	}
	found, err := s.has(ctx, r, wire.Location{Connection: t.target.Connection, Path: join(t.target.Path, t.targetHas)})
	switch {
	case err != nil:
		return aboutTarget(err)
	case found:
		return s.emptied(r, t, userPaused, notEmptied)
	case t.takesAway():
		return s.waitForTarget(r, t, wire.Errorf(wire.CodePathNotFound,
			"%q is not in the target folder any more, so another disk or none may be mounted; if the folder is the right one, cancel the move and ask for it again", t.targetHas))
	case t.emptied == userPaused && t.state == active:
		return s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE transfers SET target_has = '', emptied = 0 WHERE n = ?", t.n))
		})
	}
	defer s.setEmptied(t.id, true)
	return s.waitForTarget(r, t, wire.Errorf(wire.CodePathNotFound,
		"%q is not in the target folder any more, so another disk or none may be mounted; if the folder is the right one, pause the transfer and resume it", t.targetHas))
}

// sameDisk is for the steps that change something in the target folder, before or after they do
// it. It returns nil if the disk is certainly there, or if nobody can tell one disk from another.
// Whether the folder still exists is left to the step itself.
func (s *Service) sameDisk(ctx context.Context, r *run, t transfer) error {
	if exists, err := s.sameMount(ctx, r, t); err != nil || !exists {
		return err
	}
	found, err := s.trace(ctx, r, t)
	switch {
	case err != nil:
		return err
	case found == tracesGone:
		return s.waitForMarker(r, t, t.marker)
	case found == traceFound || t.mount.String != "":
		s.open(t.id)
	}
	return nil
}

// sameMount is the part of sameDisk that needs no marker. exists is false if the disk is there
// without the target folder.
func (s *Service) sameMount(ctx context.Context, r *run, t transfer) (exists bool, err error) {
	if t.mount.String == "" {
		return true, nil // a server does not tell
	}
	mount, err := s.folder(ctx, r, t.target)
	switch {
	case noAnswer(err):
		return false, err
	case t.isElsewhere(mount):
		return false, s.waitForTarget(r, t, errElsewhere(t))
	case err != nil && mount == "":
		return false, s.waitForTarget(r, t, aboutTarget(err))
	}
	return err == nil, nil
}

func (t transfer) isElsewhere(mount string) bool {
	return mount != "" && t.mount.String != "" && mount != t.mount.String
}

func errElsewhere(t transfer) error {
	return wire.Errorf(wire.CodePathNotFound, "the target folder is not on the same disk as before; is the disk at %q mounted?", t.mount.String)
}

// finding is what the traces of a transfer say about its target.
type finding int

const (
	noTrace finding = iota // there is none, or it proves nothing
	traceFound
	tracesGone
)

// trace looks for the marker of a transfer. If it has none, because the target takes none or because
// its last one was deleted when it had finished, some of its files have to do.
func (s *Service) trace(ctx context.Context, r *run, t transfer) (finding, error) {
	if t.emptied == takenAway || !t.copies() {
		return noTrace, nil
	}
	if t.isPart() {
		return noTrace, nil // it has no marker, and if somebody deletes the few files that it has just copied, the run must not wait for ever
	}
	paths := []string{t.marker}
	if t.marker == "" {
		err := s.read(r, func(tx *sql.Tx) (err error) {
			paths, err = someFiles(tx, t.n)
			return err
		})
		if err != nil || len(paths) == 0 {
			return noTrace, err
		}
		if rules, err := s.rules(ctx, r, t.target); err != nil || rules.VirtualFolders {
			return noTrace, err // an object store has no disk that somebody could unmount
		}
	}
	if t.state == cancelled {
		// Nobody can say any more that the marker was deleted on purpose. A replacement that has begun can do
		// without it: only its own disk has one of its two files.
		err := s.read(r, func(tx *sql.Tx) error {
			open, err := s.replacements(tx, "n = ?", r.upload)
			for _, one := range open {
				old, temporary := one.places()
				paths = append(paths, temporary.Path, old.Path)
			}
			return err
		})
		if err != nil {
			return noTrace, err
		}
	}
	var problem error
	for _, path := range paths {
		found, err := s.has(ctx, r, wire.Location{Connection: t.target.Connection, Path: path})
		switch {
		case unsettled(err) || errors.As(err, new(held)):
			return noTrace, err
		case err != nil:
			problem = err // one of the others is enough
		case found:
			return traceFound, s.emptied(r, t, userPaused, notEmptied)
		}
	}
	switch {
	case problem != nil:
		return noTrace, problem
	case t.emptied == userPaused && t.state == active:
		return noTrace, s.emptied(r, t, userPaused, takenAway)
	}
	return tracesGone, nil
}

// has reports whether something is at a target.
func (s *Service) has(ctx context.Context, r *run, at wire.Location) (found bool, err error) {
	err = s.ask(ctx, r, func() (err error) {
		found, err = s.files.Has(ctx, at)
		if errors.Is(err, errors.ErrUnsupported) {
			found, err = s.isListed(ctx, at)
		}
		return err
	}, at)
	return found, err
}

// isListed is has for a target that cannot be asked for one file. A name that an FTP server does
// not show counts as missing. Stat could not tell, because no list of such a server is certainly
// complete. But the disk below would give just such a list, and the name of a marker is one that
// every server shows.
func (s *Service) isListed(ctx context.Context, at wire.Location) (bool, error) {
	folder := above(at)
	listing, err := s.files.List(ctx, folder)
	if wire.CodeOf(err) == wire.CodeRemoteError && folder.Path != "" {
		// Nor does such a server tell a missing folder from one that nobody may read.
		if found, aboveErr := s.isListed(ctx, folder); aboveErr == nil && !found {
			return false, nil
		} else if found {
			// It can have been missing a moment ago. Another file that is just copied makes it again,
			// also on the disk below.
			listing, err = s.files.List(ctx, folder)
		}
	}
	if wire.CodeOf(err) == wire.CodePathNotFound {
		return false, nil
	}
	_, name := split(at.Path)
	return slices.ContainsFunc(listing.Entries, func(e wire.Entry) bool { return key(e.Name, true) == key(name, true) }), err
}

// The values of the column emptied of a transfer, see internal/state.
const (
	notEmptied = iota
	userPaused
	takenAway
)

func (s *Service) emptied(r *run, t transfer, from, to int) error {
	if t.emptied != from {
		return nil
	}
	return s.write(r, func(tx *sql.Tx) error {
		return exec(tx, sqlf("UPDATE transfers SET emptied = ? WHERE n = ? AND emptied = ?", to, t.n, from))
	})
}

// mostTraces is how many files somebody can have deleted or renamed before the queue takes the
// target for another disk.
const mostTraces = 4

// someFiles returns the last files that a transfer has copied, and the first ones.
func someFiles(tx *sql.Tx, transfer int64) (paths []string, err error) {
	for _, order := range []string{"DESC", "ASC"} {
		some, err := list(tx, func(row scanner) (path string, err error) { return path, row.Scan(&path) },
			"SELECT target_path FROM items INDEXED BY items_done WHERE transfer = ? AND state = 'done' AND kind = 'file' AND place >= 0 ORDER BY n "+order+" LIMIT ?", transfer, mostTraces)
		if err != nil {
			return nil, err
		}
		for _, path := range some {
			paths = appendNew(paths, path)
		}
	}
	return paths, nil
}

// waitForTarget closes the gate of a transfer. The next step of it is a look at the target.
func (s *Service) waitForTarget(r *run, t transfer, err error) error {
	s.shut(r, t.id, err, 0)
	s.setEmptied(t.id, false)
	s.lookFirst(t.n)
	return held{err}
}

// waitForMarker is waitForTarget for a target without the marker, or without any of the files if
// marker is empty. If that is right, the user can say so, see Pause.
func (s *Service) waitForMarker(r *run, t transfer, marker string) error {
	err := wire.Errorf(wire.CodePathNotFound, "nothing that was copied before is in the target folder any more, so its disk may not be mounted; if you have moved or deleted the files yourself, pause the transfer and resume it")
	if marker != "" {
		_, name := split(marker)
		err = wire.Errorf(wire.CodePathNotFound, "the file %q, by which the transfer knows its target folder, is not there any more, so another disk or none may be mounted; if you have deleted the file yourself, pause the transfer and resume it", name)
	}
	if t.takesAway() && t.mount.String == "" { // see provesTarget
		err = wire.Errorf(wire.CodePathNotFound, "%s; the originals stay where they are then", message(err))
	}
	defer s.setEmptied(t.id, true)
	return s.waitForTarget(r, t, err)
}

func (s *Service) setEmptied(id string, emptied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.gates[id]; g != nil {
		g.emptied = emptied
	}
}

// lookFirst makes a look at the target the next step of a transfer.
func (s *Service) lookFirst(transfer int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.memory[transfer]; m != nil {
		m.target = false
	}
}

// look makes sure that the target folder is there and has a marker before something goes to it.
func (s *Service) look(ctx context.Context, r *run, t transfer, m *memory) {
	var err error
	if t.isPart() {
		err = s.needOther(ctx, r, t)
	}
	if err == nil {
		err = s.needTarget(ctx, r, t)
	}
	if err == nil && !t.isPart() { // a run has hundreds of them, and nobody can pause one to say that they have deleted its marker
		err = s.mark(ctx, r, t, m)
	}
	if err == nil && t.asksForTimes() {
		err = s.findTimeStep(ctx, r, t)
	}
	// Any other error than that of a closed gate is what has to be seen, such as that of a wrong target or a
	// connection that does not exist. The next step of an item gets it too, and it counts the attempts.
	if !unsettled(err) && !errors.As(err, new(held)) {
		s.open(t.id)
		s.mu.Lock()
		defer s.mu.Unlock()
		m.target = true
	}
}

// mark puts the marker of a transfer into its target folder, if it has none there. A target that
// refuses it can have the files all the same, so that is no error.
func (s *Service) mark(ctx context.Context, r *run, t transfer, m *memory) error {
	if rules, err := s.rules(ctx, r, t.target); err != nil || rules.VirtualFolders {
		return err
	}
	var u upload
	mayBeThere := true
	err := s.write(r, func(tx *sql.Tx) (err error) {
		if t, err = transferByNumber(tx, t.n); err != nil {
			return err
		}
		if t.state != active || t.marker != "" || t.emptied == takenAway {
			return nil
		}
		// There is one already if the last try has not come to its end.
		u, err = scanUpload(tx.QueryRow("SELECT "+uploadColumns+" FROM uploads WHERE transfer = ? AND item = 0", t.n))
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		mayBeThere = false
		id := strings.ToLower(rand.Text())
		path := join(t.target.Path, "fb-"+id+".partial")
		u, err = scanUpload(tx.QueryRow(`INSERT INTO uploads (id, transfer, item, source_connection, source_path, target_connection, target_path, target_key)
			VALUES (?, ?, 0, '', '', ?, ?, ?) RETURNING `+uploadColumns, id, t.n, t.target.Connection, path, path))
		return err
	})
	if err != nil || u.n == 0 {
		return err
	}
	found := false
	err = s.ask(ctx, r, func() error {
		err := s.files.Mark(ctx, u.Upload)
		mayBeThere = mayBeThere || !errors.As(err, new(*Refused))
		return err
	}, u.Target)
	if err == nil {
		// The disk may have gone just before. The next look puts the marker on the right one.
		if err = s.sameDisk(ctx, r, t); errors.As(err, new(held)) && wire.CodeOf(err) == wire.CodePathNotFound {
			_ = s.files.Discard(s.ctx, u.Upload)
		}
	}
	if err == nil {
		found, err = s.has(ctx, r, u.Target)
	}
	if !mayBeThere { // or it would keep its connection as long as a gate is closed, because nobody could look for it
		if err := s.write(r, func(tx *sql.Tx) error { return exec(tx, sqlf("DELETE FROM uploads WHERE n = ?", u.n)) }); err != nil {
			return err
		}
	}
	switch {
	case noAnswer(err):
		return err
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return s.waitForTarget(r, t, aboutTarget(err))
	case wire.CodeOf(err) == wire.CodeRemoteError && !errors.Is(err, errors.ErrUnsupported) && m.marks < len(retryPauses):
		// It can be bad luck, and the marker may be needed for hours.
		m.marks++
		return s.waitForTarget(r, t, aboutTarget(err))
	case err != nil:
		s.log.Warn("the target folder takes no marker, so the transfer has only its files to know it by", "transfer", t.id, "error", err)
		return nil
	case !found && t.emptied == userPaused:
		return s.emptied(r, t, userPaused, takenAway)
	case !found:
		return s.waitForMarker(r, t, u.Target.Path)
	}
	m.marks = 0
	return s.write(r, func(tx *sql.Tx) error {
		return exec(tx, sqlf("UPDATE uploads SET receipt = '{}', tries = 0, not_before = 0, starts = 0 WHERE n = ?", u.n))
	})
}

// unmark deletes a marker when nothing else is left to do for its transfer, which can also have been
// cancelled or removed. If it is not there, its disk may have gone after the last file.
func (s *Service) unmark(r *run, t transfer, u upload) {
	found := false
	_, err := s.sameMount(s.ctx, r, t)
	if err == nil {
		found, err = s.has(s.ctx, r, u.Target)
		if err == nil && !found {
			// A previous try cleared the receipt before it asked to delete the marker. If the disk went away between
			// these two questions, the empty folder below it must not make us forget a marker that is still there.
			_, err = s.sameMount(s.ctx, r, t)
		}
	}
	switch {
	case err != nil:
	case found:
		// With Retry, there can be something to do again at any moment. From now on that needs another
		// marker.
		err = s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE uploads SET receipt = NULL WHERE n = ?", u.n))
		})
		if err == nil {
			err = s.ask(s.ctx, r, func() error { return s.files.Discard(s.ctx, u.Upload) }, u.Target)
		}
		if err == nil {
			_, err = s.sameMount(s.ctx, r, t) // otherwise there was nothing to delete
		}
	case u.receipt != nil && t.n != 0 && t.emptied != takenAway:
		err = wire.Errorf(wire.CodeRemoteError, "it is not in the target folder any more, and its disk may not be mounted")
	}
	s.discarded(r, u, err)
}

// aboutTarget says in an error that it is about the target folder.
func aboutTarget(err error) error {
	if unsettled(err) || errors.As(err, new(held)) {
		return err
	}
	return wire.Errorf(wire.CodeOf(err), "the target cannot be used: %s", message(err)).WithField("target")
}
