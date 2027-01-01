package edits

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file looks at the copies again and again. It does not wait for events of the system: they get lost, and differ on each platform.

// watches looks at an edit until it ends.
func (s *Service) watches(e *edit) {
	for {
		wait := lookEvery
		if e.take(s.running) != nil {
			return
		}
		s.mu.Lock()
		isOver := s.edits[e.id] != e
		s.mu.Unlock()
		if !isOver {
			wait = s.steps(s.running, e)
		}
		e.free()
		if isOver {
			return
		}
		s.tells(s.running, e)
		select {
		case <-s.running.Done():
			return
		case <-time.After(wait):
		case <-e.poke:
		}
	}
}

// steps does what is to do for an edit now, and returns when somebody has to look again. The caller has the turn.
func (s *Service) steps(ctx context.Context, e *edit) (wait time.Duration) {
	n, err := s.read(ctx, e.id)
	if wire.CodeOf(err) == wire.CodeNotFound || err == nil && n.stage == ended {
		s.forgets(e.id)
		return 0
	}
	if err != nil {
		return tryAgain
	}
	if n.stage == fetching {
		wait, err = s.fetches(ctx, e, n.row)
	} else {
		wait, err = s.looks(ctx, e, n)
	}
	if err != nil && ctx.Err() == nil {
		s.Logger.Warn("cannot go on with a file that is open in a program", "error", err)
		return tryAgain
	}
	return wait
}

// fetches begins to fetch a copy, or finishes that.
func (s *Service) fetches(ctx context.Context, e *edit, r row) (wait time.Duration, err error) {
	if r.reason != nil { // a person has to say what comes next
		return time.Hour, nil
	}
	t, err := s.Queue.From(ctx, wire.EditOrigin+r.id)
	switch {
	case err != nil && wire.CodeOf(err) == wire.CodeNotFound:
		return s.beginsFetch(ctx, e, r)
	case err != nil:
		return 0, err
	case t.State == wire.TransferCancelled:
		return 0, s.notFetched(ctx, r, t, &wire.ErrorPayload{Code: wire.CodeChanged, Message: "somebody has cancelled the copy"})
	case t.State != wire.TransferFinished:
		return time.Minute, nil // the queue tells of each step
	case t.Files.Done == 1:
		return s.arrives(ctx, e, r, t)
	}
	why := &wire.ErrorPayload{Code: wire.CodeRemoteError, Message: "nothing was fetched"}
	if failed, err := s.Queue.Items(ctx, t.ID, "", ""); err != nil {
		return 0, err
	} else {
		for _, it := range failed.Items {
			if it.Error != nil {
				why = it.Error
			}
		}
	}
	if why.Code == wire.CodeChanged && e.fetches < mostFetches { // since the look
		return 0, s.beginsAnew(ctx, r, t)
	}
	return 0, s.notFetched(ctx, r, t, why)
}

// beginsFetch asks the server for the file, writes the answer down, and lets the queue copy it.
func (s *Service) beginsFetch(ctx context.Context, e *edit, r row) (wait time.Duration, err error) {
	if err := s.makesFolder(r); err != nil {
		return 0, s.notFetched(ctx, r, wire.Transfer{}, payload(err))
	}
	found, err := s.Files.Look(ctx, r.at)
	if err == nil && found.Kind != wire.File {
		err = wire.Errorf(wire.CodeBadRequest, "%q is no file", r.at.Path)
	}
	if err == nil && found.Size == nil && !r.isReadOnly {
		err = wire.Errorf(wire.CodeCannotWrite, "The server does not say how large %q is, so nobody could tell later whether somebody else has changed it. Open it to read instead.", r.at.Path)
	}
	ignoreCase := true
	if err == nil {
		ignoreCase, _ = s.Files.IgnoresCase(ctx, r.at) // it is true if nobody can tell
	}
	if err != nil {
		if isOutage(err) && ctx.Err() == nil {
			s.Notice(e.id, payload(err))
			return tryAgain, nil
		}
		return 0, s.notFetched(ctx, r, wire.Transfer{}, payload(err))
	}
	if err := s.empties(r); err != nil {
		return 0, err
	}
	e.fetches++
	s.Notice(e.id, nil)
	_, err = s.change(r.id, func(_ *sql.Tx, r *row) error {
		r.looked, r.ignoreCase, r.mode = &found, ignoreCase, changes.NewMode(modeOf(found), changes.ModeBase)
		return nil
	})
	if err != nil {
		return 0, err
	}
	folder := s.At(s.folderOf(r))
	_, err = s.Queue.Create(ctx, wire.NewTransfer{Origin: wire.EditOrigin + r.id, Target: &folder, OnConflict: wire.Skip,
		Sources: []wire.Source{{Location: r.at, Kind: wire.File, Size: found.Size, MTime: found.MTime}}})
	if err != nil {
		if wire.CodeOf(err) == wire.CodeInUse {
			return tryAgain, nil
		}
		return 0, s.notFetched(ctx, r, wire.Transfer{}, payload(err))
	}
	return time.Minute, nil
}

// empties takes a copy away that no program has ever seen, or the next one would be left out because of its name.
func (s *Service) empties(r row) error {
	name, err := theCopy(s.folderOf(r))
	if isGone(err) {
		return nil
	}
	if err == nil {
		err = os.Remove(filepath.Join(s.folderOf(r), name))
	}
	return err
}

// beginsAnew throws away what was fetched, because the server has another version by now.
func (s *Service) beginsAnew(ctx context.Context, r row, t wire.Transfer) error {
	if err := s.empties(r); err != nil {
		return err
	}
	err := s.Queue.Remove(ctx, t.ID)
	s.nudge(r.id)
	return err
}

// notFetched writes down why there is no copy. Nothing goes on before a person has said what comes next.
func (s *Service) notFetched(ctx context.Context, r row, t wire.Transfer, why *wire.ErrorPayload) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_, err := s.change(r.id, func(_ *sql.Tx, r *row) error { r.reason = why; return nil })
	if err == nil && t.ID != "" {
		err = s.Queue.Remove(ctx, t.ID)
	}
	return err
}

// arrives writes down what a save may replace, if the server still has the file that was copied.
func (s *Service) arrives(ctx context.Context, e *edit, r row, t wire.Transfer) (wait time.Duration, err error) {
	name, err := theCopy(s.folderOf(r))
	if err != nil {
		return 0, s.notFetched(ctx, r, t, payload(s.explain(err)))
	}
	file := filepath.Join(s.folderOf(r), name)
	mode := os.FileMode(0o600) // so nobody can start it, and nobody else can read it
	if r.isReadOnly {
		mode = 0o400
	}
	if r.isReadOnly { // before nobody can write to it any more
		marksAsForeign(file)
	}
	if err := os.Chmod(file, mode); err != nil {
		return 0, err
	}
	p, err := look(file)
	if err != nil {
		return 0, err
	}
	sum, err := reads(ctx, file, p, nil)
	if err != nil {
		return 0, err
	}
	found, err := s.Files.Look(ctx, r.at)
	switch {
	case err != nil && isOutage(err):
		return tryAgain, nil
	case err != nil && wire.CodeOf(err) != wire.CodePathNotFound:
		return 0, s.notFetched(ctx, r, t, payload(err))
	}
	if r.isReadOnly && r.looked != nil { // such as a log that grows all the time. Nothing that is read here replaces anything
		found, err = *r.looked, nil
		found.Size = new(p.info.Size())
		r.looked.Size = found.Size
	}
	isOther := err != nil || r.looked == nil || !isSameEntry(found, *r.looked) || found.Size != nil && *found.Size != p.info.Size()
	if isOther && e.fetches < mostFetches {
		return 0, s.beginsAnew(ctx, r, t)
	}
	if isOther {
		return 0, s.notFetched(ctx, r, t, &wire.ErrorPayload{Code: wire.CodeChanged, Message: fmt.Sprintf("%q is changed at the server all the time, or the server gives another file than it says", r.at.Path)})
	}
	base := volume.BaseOf(found, time.Now())
	base.SHA256 = sum
	_, err = s.change(r.id, func(_ *sql.Tx, r *row) error {
		r.stage, r.name, r.base, r.atServer, r.taken, r.looked, r.usedAt, r.opened = opened, name, &base, sum, sum, nil, time.Now(), s.Booted()
		return nil
	})
	if err != nil {
		return 0, err
	}
	e.settled, e.looked, e.since = &p, p, time.Now()
	s.isPending(e, false)
	_ = s.Queue.Remove(ctx, t.ID) // or the next start does it
	s.tells(ctx, e)
	if then := e.then; then != nil {
		isLate := time.Since(e.wanted) >= unwaited
		e.then, e.wanted = nil, time.Time{}
		if !isLate {
			if view, err := s.Get(ctx, r.id); err == nil {
				then(view)
			}
		}
	}
	return lookEvery, nil
}

func isSameEntry(a, b wire.Entry) bool {
	return a.Kind == b.Kind && (a.Size == nil) == (b.Size == nil) && (a.Size == nil || *a.Size == *b.Size) &&
		(a.MTime == nil) == (b.MTime == nil) && (a.MTime == nil || a.MTime.Equal(*b.MTime))
}

func modeOf(e wire.Entry) os.FileMode { return os.FileMode(e.Mode) & os.ModePerm }

func payload(err error) *wire.ErrorPayload {
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return &wire.ErrorPayload{Code: e.Code, Message: err.Error(), Details: e.Details}
	}
	return &wire.ErrorPayload{Code: wire.CodeInternal, Message: err.Error()}
}

// isOutage reports whether the same question can have another answer later, without anybody doing something about it. For everything else, a person
// has to know why nothing comes.
func isOutage(err error) bool {
	code := wire.CodeOf(err)
	return code.Retryable() || code == wire.CodeStoreLocked
}

// looks looks at a copy, and sends what was saved.
func (s *Service) looks(ctx context.Context, e *edit, n now) (wait time.Duration, err error) {
	if err := s.follows(ctx, e, n); err != nil {
		return 0, err
	}
	file := s.fileOf(n.row)
	p, err := look(file)
	switch {
	case err != nil && !isGone(err): // such as a disk that fails, which says something else than that nothing is there
		return tryAgain, s.sticks(e, err)
	case err != nil:
		e.looked = print{}
		if e.gone.IsZero() {
			e.gone = time.Now()
		}
		// What becomes of the last save comes first, as long as the spool has it. After that nobody has it, and no other question has an answer that works.
		if time.Since(e.gone) >= missingFor && n.question != wire.QuestionMissing && (n.change == nil || !n.change.HasPlace()) {
			return lookEvery, s.asksAbout(e, wire.QuestionMissing)
		}
		return lookEvery, nil
	}
	e.gone = time.Time{}
	if n.question == wire.QuestionMissing {
		if _, err := s.change(e.id, func(_ *sql.Tx, r *row) error { r.question = ""; return nil }); err != nil {
			return 0, err
		}
		n.question, e.settled = "", nil
	}
	if !p.is(e.looked) {
		if e.since = time.Now(); e.looked.info == nil && !p.changed.IsZero() && p.changed.Before(e.since) { // the first look: it can have been still for long
			e.since = p.changed
			if begin := time.Now().Add(-still); e.since.Before(begin) {
				e.since = begin // and not longer, so that a program that has it open is still asked about
			}
		}
		e.looked = p
	}
	s.isPending(e, e.settled == nil || !e.settled.is(p)) // also after it was gone: nobody knows what has come back
	if e.settled != nil && e.settled.is(p) && !e.isStuck {
		if s.isForgotten(n) {
			_, err := s.ends(ctx, e, n, n.taken)
			return 0, err
		}
		if time.Since(n.usedAt) > restful && time.Since(e.since) > restful {
			return seldom, nil
		}
		return lookEvery, nil
	}
	if age := time.Since(e.since); age < still || age < stillOpen && s.mayBeWritten(n.row) {
		return lookEvery / 2, nil
	}
	if e.isStuck && time.Now().Before(e.notBefore) {
		return lookEvery, nil
	}
	err = s.saved(ctx, e, n, p)
	switch {
	case errors.Is(err, errChanging) || isGone(err):
		e.looked = print{}
		return lookEvery / 2, nil
	case ctx.Err() != nil:
		return 0, ctx.Err()
	case err != nil: // such as a full disk. The save is only in the copy, and people have to know that
		return lookEvery, s.sticks(e, err)
	}
	e.settled = &p
	s.isPending(e, false)
	if e.isStuck || n.reason != nil {
		e.isStuck = false
		_, err = s.change(e.id, func(_ *sql.Tx, r *row) error { r.reason = nil; return nil })
	}
	return lookEvery, err
}

// sticks says why nobody can take what is in the copy. It is tried again until that works.
func (s *Service) sticks(e *edit, err error) error {
	e.isStuck, e.notBefore = true, time.Now().Add(tryAgain)
	why := payload(s.explain(err))
	_, err = s.change(e.id, func(_ *sql.Tx, r *row) error { r.reason = why; return nil })
	return err
}

// isPending says that a program has written to the copy, and that nobody knows yet whether anything of it is new. Until then, nobody may read that all of it
// is at the server. It begins with true: a program can have saved while no engine was running.
func (s *Service) isPending(e *edit, is bool) {
	s.mu.Lock()
	e.pending = is
	s.mu.Unlock()
}

// asksAbout writes a question about the copy itself down.
func (s *Service) asksAbout(e *edit, question wire.EditQuestion) error {
	_, err := s.change(e.id, func(_ *sql.Tx, r *row) error {
		if r.question = question; question == wire.QuestionMissing { // whatever comes back is compared with what the server has
			r.theirs, r.taken, r.version = nil, r.atServer, 0
		}
		return nil
	})
	return err
}

// saved takes what a program has saved, if it is anything new.
func (s *Service) saved(ctx context.Context, e *edit, n now, p print) error {
	file := s.fileOf(n.row)
	if n.version == 0 || p.info.Size() == sizeOf(n) { // most of what is saved without a change has the same size, and needs no copy
		sum, err := reads(ctx, file, p, nil)
		if err != nil {
			return err
		}
		if sum == n.taken {
			return s.isAsBefore(e, n)
		}
	}
	if p.info.Size() == 0 && n.atServer != emptySum && !n.isReadOnly && !e.mayEmpty {
		if n.taken == emptySum {
			return s.isAsBefore(e, n)
		}
		return s.asksAbout(e, wire.QuestionEmpty)
	}
	e.mayEmpty = false
	if n.isReadOnly {
		sum, err := reads(ctx, file, p, nil)
		if err != nil {
			return err
		}
		_, err = s.change(e.id, func(_ *sql.Tx, r *row) error {
			r.question, r.taken, r.savedAt, r.usedAt = wire.QuestionReadOnly, sum, time.Now(), time.Now()
			if sum == r.atServer { // somebody has taken the change back
				r.question = ""
			}
			return nil
		})
		return err
	}
	snap, err := s.takes(ctx, file, p)
	if err != nil {
		return err
	}
	if snap.SHA256 == n.taken {
		s.drop(snap)
		return s.isAsBefore(e, n)
	}
	return s.sends(e, snap)
}

// sizeOf is the size of the last save as far as it is known, or of the file at the server.
func sizeOf(n now) int64 {
	if n.base != nil {
		return n.base.Size
	}
	return -1
}

// isAsBefore is for a file that was only saved, or that has its content again.
func (s *Service) isAsBefore(e *edit, n now) error {
	if n.question != wire.QuestionEmpty {
		return nil
	}
	_, err := s.change(e.id, func(_ *sql.Tx, r *row) error { r.question = ""; return nil })
	return err
}

// sends hands a snapshot over to the queue, as the newest version of what was saved.
func (s *Service) sends(e *edit, snap *snapshot) error {
	var c changes.Change
	var gone []int64
	isTaken := false
	_, err := s.change(e.id, func(tx *sql.Tx, r *row) (err error) {
		now := time.Now()
		c, gone, err = changes.Edited(tx, r.version, s.asNew(*r), snap.Version, now)
		if isTaken = err != nil && wire.CodeOf(err) == wire.CodeExists; isTaken { // a program in a mounted folder has saved something there
			r.question, r.theirs, r.savedAt, r.usedAt = wire.QuestionChanged, nil, now, now
			return nil
		}
		if err != nil {
			return err
		}
		r.taken, r.version, r.savedAt, r.usedAt = snap.SHA256, snap.N, now, now
		if !c.AsksPerson() {
			r.question, r.theirs, r.reason = "", nil, nil
		}
		return nil
	})
	if err != nil || isTaken {
		s.drop(snap)
		return err
	}
	s.Told(changes.News{Changes: []int64{c.N}, Files: gone})
	s.Sending.Wake()
	return nil
}

func (s *Service) asNew(r row) changes.New {
	return changes.New{Volume: wire.EditsID, Edit: r.id, At: r.at, IgnoreCase: r.ignoreCase, File: r.file, Base: r.base, Mode: r.mode}
}

// follows does what the last save asks for: it goes to another place with it, and asks the server what it has if a person has to choose.
func (s *Service) follows(ctx context.Context, e *edit, n now) error {
	if c := n.change; c != nil && c.Edit == n.id && c.HasPlace() && c.At != n.at {
		if _, err := s.change(e.id, func(_ *sql.Tx, r *row) error { r.at = c.At; return nil }); err != nil {
			return err
		}
		n.at = c.At
	}
	switch n.question {
	case "", wire.QuestionChanged, wire.QuestionGone:
	default: // one about the copy itself comes first
		return nil
	}
	isOurs := n.change != nil && n.change.HasPlace() && n.change.Edit == n.id
	isAsking := isOurs && n.change.AsksPerson() || n.isOvertaken() || !isOurs && (n.question == wire.QuestionChanged || n.question == wire.QuestionGone)
	if !isAsking {
		e.asked = time.Time{}
		return nil
	}
	if !e.asked.IsZero() && time.Since(e.asked) < askAgain {
		return nil
	}
	e.asked = time.Now()
	found, err := s.Files.Look(ctx, n.at)
	isThere := err == nil
	if err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
		if n.question == "" { // it is the question all the same, and nobody knows more yet
			return s.asksAbout(e, wire.QuestionChanged)
		}
		return nil
	}
	if isOurs && isThere && n.isStill(found) { // it was away for a while, such as with its disk
		return s.again(ctx, n)
	}
	_, err = s.change(e.id, func(_ *sql.Tx, r *row) error {
		if r.question = wire.QuestionGone; isThere {
			r.question, r.theirs = wire.QuestionChanged, &found
		} else {
			r.theirs = nil
		}
		return nil
	})
	return err
}

// isStill reports whether the server has the file again that a save may replace. A base that is weak proves nothing.
func (n now) isStill(found wire.Entry) bool {
	b := n.change.Base
	return b != nil && !b.IsWeak && !b.Unknown && n.question == wire.QuestionGone && n.row.isBase(found)
}

// again lets the queue try the same once more.
func (s *Service) again(ctx context.Context, n now) error {
	for range mostTries {
		_, err := s.change(n.id, func(tx *sql.Tx, r *row) error {
			r.question, r.theirs = "", nil
			return changes.Retry(tx, n.change.N, nil, n.change.IgnoreCase, false, time.Now())
		})
		if !errors.Is(err, changes.ErrSending) {
			if err == nil {
				s.Told(changes.News{Changes: []int64{n.change.N}})
				s.Sending.Wake()
			}
			return err
		}
		if err := s.Sending.Stop(ctx, n.change.N); err != nil {
			return err
		}
	}
	return errNoTurn
}

// mostTries is how often a step begins anew because the queue was faster.
const mostTries = 5

var errNoTurn = wire.Errorf(wire.CodeInUse, "this file is just being sent; try again in a moment")
