package edits

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file does what a person decides, and ends edits. A copy is only deleted if the server or another place has its content.

// Answer does what a person has chosen. changed: the question is another one by now, or the server has another version than the one that was seen. The
// result is the edit that goes on, which is a new one after theirs and again, and then is that of Create.
func (s *Service) Answer(ctx context.Context, id string, a wire.EditAnswer, then func(wire.Edit)) (wire.Edit, error) {
	e, err := s.known(id)
	if err != nil {
		return wire.Edit{}, err
	}
	if err := e.take(ctx); err != nil {
		return wire.Edit{}, err
	}
	at, isReadOnly, err := s.answers(ctx, e, a)
	e.free()
	if err != nil {
		return wire.Edit{}, err
	}
	if at == nil {
		s.tells(ctx, e)
		e.nudge()
		return s.Get(ctx, id)
	}
	made, _, err := s.Create(ctx, wire.NewEdit{Connection: at.Connection, Path: at.Path, ReadOnly: isReadOnly}, then)
	return made, err
}

// answers returns the place of the file if a new edit has to take the place of this one. The caller has the turn.
func (s *Service) answers(ctx context.Context, e *edit, a wire.EditAnswer) (anew *wire.Location, isReadOnly bool, err error) {
	n, err := s.read(ctx, e.id)
	if err == nil && n.stage == ended {
		err = errOver
	}
	if err != nil {
		return nil, false, err
	}
	if n.stage == fetching {
		if n.reason == nil || a.Question != wire.QuestionRefused {
			return nil, false, errOtherQuestion
		}
		if a.Choice != wire.ChoiceAgain {
			return nil, false, errNoChoice
		}
		e.fetches = 0
		_, err := s.change(e.id, func(_ *sql.Tx, r *row) error { r.reason = nil; return nil })
		return nil, false, err
	}
	question, _ := n.asks()
	switch {
	case question == "" || a.Question != question:
		return nil, false, errOtherQuestion
	case !slices.Contains(n.choices(question), a.Choice) || a.Choice == wire.ChoiceKeep || a.Choice == wire.ChoiceStop:
		return nil, false, errNoChoice
	}
	to := s.asNew(n.row)
	switch a.Choice {
	case wire.ChoiceMine:
		switch question {
		case wire.QuestionChanged:
			if a.Seen == nil || !isSameEntry(*a.Seen, *n.theirs) {
				return nil, false, wire.Errorf(wire.CodeChanged, "%q was changed at the server once more. Look at it again.", n.at.Path)
			}
			base := volume.BaseOf(*n.theirs, e.asked)
			to.Base = &base
		case wire.QuestionGone:
			to.Base, to.IsForced = nil, true
		case wire.QuestionEmpty:
			e.mayEmpty = true
		case wire.QuestionReadOnly:
			place, err := s.Check(ctx, n.at, false)
			if err != nil {
				return nil, false, err
			}
			to.At = place.At // a link can be read, and nothing may take its place
			if err := os.Chmod(s.fileOf(n.row), 0o600); err != nil {
				return nil, false, s.explain(err)
			}
		}
		return nil, false, s.renews(ctx, e, n, to)
	case wire.ChoiceBoth:
		if to.At, err = s.freeName(ctx, n.at); err != nil {
			return nil, false, err
		}
		_, name := split(n.at.Path)
		to.Base = nil
		if question == wire.QuestionChanged {
			to.Neighbours = []string{name} // where that is, the folder is the right one
		}
		return nil, false, s.renews(ctx, e, n, to)
	case wire.ChoiceRetry:
		return nil, false, s.again(ctx, n)
	}
	if n.change != nil && question != wire.QuestionChanged { // and a new copy would have what the server had before
		return nil, false, wire.Errorf(wire.CodeInUse, "The last save of %q is still on its way to the server. Wait until it is there.", n.at.Path)
	}
	return &n.at, n.isReadOnly, s.putsAside(ctx, e, n, question)
}

var (
	errOtherQuestion = wire.Errorf(wire.CodeChanged, "this is not the question any more; look at the file again")
	errNoChoice      = wire.Errorf(wire.CodeBadRequest, "this is no answer to the question").WithField("choice")
	errWriting       = wire.Errorf(wire.CodeInUse, "a program is writing to this file right now; try again in a moment")
)

// rests waits until nobody is in the middle of a save, as the watcher does it: an answer can come at any moment, and then half a file would be taken.
func (s *Service) rests(ctx context.Context, e *edit, n now) (p print, err error) {
	for began := time.Now(); ; {
		if p, err = look(s.fileOf(n.row)); err != nil || e.settled != nil && e.settled.is(p) {
			return p, err
		}
		if !p.is(e.looked) {
			e.looked, e.since = p, time.Now()
		}
		if age := time.Since(e.since); age >= stillOpen || age >= still && !s.mayBeWritten(n.row) {
			return p, nil
		}
		if time.Since(began) > stillOpen+still {
			return p, errWriting
		}
		select {
		case <-ctx.Done():
			return p, ctx.Err()
		case <-time.After(lookEvery / 4):
		}
	}
}

// newestOf makes a snapshot of the copy, or of the last save if the copy is gone.
func (s *Service) newestOf(ctx context.Context, e *edit, n now) (snap *snapshot, err error) {
	for range mostTries {
		p, lookErr := s.rests(ctx, e, n)
		if isGone(lookErr) && n.change != nil {
			return s.lastSave(ctx, n)
		}
		if errors.Is(lookErr, errWriting) || ctx.Err() != nil {
			return nil, lookErr
		}
		if lookErr != nil {
			return nil, s.explain(lookErr)
		}
		if snap, err = s.takes(ctx, s.fileOf(n.row), p); !errors.Is(err, errChanging) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lookEvery / 2):
		}
	}
	if errors.Is(err, errChanging) {
		err = errWriting
	}
	if err != nil {
		return nil, s.explain(err)
	}
	return snap, nil
}

// lastSave makes a snapshot of the last save, which the server does not have.
func (s *Service) lastSave(ctx context.Context, n now) (snap *snapshot, err error) {
	var v changes.Version
	if err = s.DB.Read(ctx, func(tx *sql.Tx) (err error) { v, err = changes.VersionOf(tx, n.change.Whole); return err }); err != nil {
		return nil, err
	}
	return s.repeats(ctx, v)
}

// renews sends the newest content with another base or to another place.
func (s *Service) renews(ctx context.Context, e *edit, n now, to changes.New) error {
	snap, err := s.newestOf(ctx, e, n)
	if err != nil {
		return err
	}
	if to.At != n.at { // another file for programs in a mounted folder too: the first one can still be there
		to.File = fmt.Sprintf("edit\x00%s\x00%d", n.id, snap.N)
	}
	var c changes.Change
	var gone []int64
	for began := time.Now(); ; {
		err = s.unlessSending(ctx, n, func() error {
			_, err := s.change(e.id, func(tx *sql.Tx, r *row) (err error) {
				now := time.Now()
				if c, gone, err = changes.Renewed(tx, r.version, to, snap.Version, now); err != nil {
					return err
				}
				r.file = to.File
				r.at, r.base, r.taken, r.version, r.savedAt, r.usedAt = to.At, to.Base, snap.SHA256, snap.N, now, now
				r.question, r.theirs, r.reason, r.isReadOnly = "", nil, nil, false
				return nil
			})
			return err
		})
		if wire.CodeOf(err) != wire.CodeExists || time.Since(began) >= freeIn {
			break
		}
		select {
		case <-ctx.Done():
			s.drop(snap)
			return ctx.Err()
		case <-time.After(lookEvery / 4):
		}
	}
	if err != nil {
		s.drop(snap)
		if wire.CodeOf(err) == wire.CodeExists {
			return wire.Errorf(wire.CodeInUse, "%q is still in use in a mounted folder, or another copy of it that is open here has a save on its way. Close it there and try again once the last save has reached the server.", to.At.Path)
		}
		return err
	}
	if snap.print.info != nil {
		e.settled, e.looked = &snap.print, snap.print
		s.isPending(e, false)
	}
	e.mayEmpty, e.asked = false, time.Time{}
	s.Told(changes.News{Changes: []int64{c.N}, Files: gone})
	s.Sending.Wake()
	return nil
}

// unlessSending does something with the change of an edit. If the queue is just sending that, it is stopped first.
func (s *Service) unlessSending(ctx context.Context, n now, do func() error) error {
	for range mostTries {
		err := do()
		if !errors.Is(err, changes.ErrSending) {
			return err
		}
		if n.change == nil {
			return errNoTurn
		}
		if err := s.Sending.Stop(ctx, n.change.N); err != nil {
			return err
		}
	}
	return errNoTurn
}

// freeName returns a place beside a file whose name is free, as a conflict in a mounted folder gets it.
func (s *Service) freeName(ctx context.Context, at wire.Location) (wire.Location, error) {
	folder, name := split(at.Path)
	for number, began := 1, time.Now(); number <= 100; number++ {
		to := wire.Location{Connection: at.Connection, Path: strings.TrimPrefix(folder+"/"+changes.ConflictNameUpTo(s.Files.Longest(at), name, began, number), "/")}
		if _, err := s.Files.Look(ctx, to); err != nil && wire.CodeOf(err) == wire.CodePathNotFound {
			return to, nil
		} else if err != nil {
			return to, err
		}
	}
	return at, wire.Errorf(wire.CodeExists, "there is no free name for %q", at.Path)
}

func split(path string) (folder, name string) {
	i := strings.LastIndexByte(path, '/')
	return path[:max(i, 0)], path[i+1:]
}

// putsAside ends an edit whose saves nobody wants to send. For some days, they can be put back.
func (s *Service) putsAside(ctx context.Context, e *edit, n now, question wire.EditQuestion) error {
	if err := s.isClosed(n); err != nil {
		return err
	}
	sum, err := s.sumNow(ctx, n.row)
	switch {
	case isGone(err):
		sum = n.taken
	case errors.Is(err, errChanging):
		return errWriting
	case err != nil:
		return s.explain(err)
	case question == wire.QuestionMissing || question == wire.QuestionEmpty && sum != emptySum: // a program has saved it since, and nobody else has that
		return errOtherQuestion
	}
	var snap *snapshot
	if question == wire.QuestionChanged && sum != n.atServer && (n.change == nil || n.change.Edit != n.id || sum != n.taken) {
		if snap, err = s.newestOf(ctx, e, n); err != nil {
			return err
		}
		sum = snap.SHA256
	}
	var gone []int64
	if question == wire.QuestionChanged {
		err = s.unlessSending(ctx, n, func() error {
			return s.DB.WriteTogether(func(tx *sql.Tx) (err error) {
				var v *changes.Version
				if snap != nil {
					v = &snap.Version
				}
				_, gone, err = changes.PutAside(tx, n.version, s.asNew(n.row), v, time.Now())
				return err
			})
		})
		if err != nil {
			s.drop(snap)
			return err
		}
		news := changes.News{Files: gone}
		if n.change != nil {
			news.Changes = []int64{n.change.N}
		}
		s.Told(news)
		s.Sending.Wake() // its transfer can end now
	}
	_, err = s.ends(ctx, e, n, sum)
	return err
}

// isClosed returns in_use if a program has the copy open for writing: what it saves after the end could go into a file without a name. The same if nobody
// can delete it while a program reads it: then the edit would be over, and the copy still there. If nobody can say it, because a program does not answer,
// nobody has to wait for that one, which can take days: the edit ends, and the copy stays where a save would be found, see deletes.
func (s *Service) isClosed(n now) error {
	if is, _ := s.hasWriter(s.fileOf(n.row)); is || isHeld(s.fileOf(n.row)) {
		return wire.Errorf(wire.CodeInUse, "A program still has “%s” open. Close it there first.", n.name)
	}
	return nil
}

// End ends an edit and deletes its copy. changed: the last save is not at the server. With keep, a folder of this computer, the copy goes there first, and
// is not sent any more.
func (s *Service) End(ctx context.Context, id string, keep *wire.Location) (wire.EndedEdit, error) {
	e, err := s.known(id)
	if err != nil {
		return wire.EndedEdit{}, err
	}
	if err := e.take(ctx); err != nil {
		return wire.EndedEdit{}, err
	}
	defer e.free()
	n, err := s.read(ctx, id)
	if err == nil && n.stage == ended {
		err = errOver
	}
	if err != nil {
		return wire.EndedEdit{}, err
	}
	if n.stage == fetching {
		return wire.EndedEdit{Stays: []string{}}, s.givesUpFetch(ctx, n.row)
	}
	if err := s.isClosed(n); err != nil {
		return wire.EndedEdit{}, err
	}
	if keep != nil {
		return s.keeps(ctx, e, n, *keep)
	}
	sum, err := s.sumNow(ctx, n.row)
	switch {
	case isGone(err):
		sum = n.taken
	case errors.Is(err, errChanging):
		return wire.EndedEdit{}, errWriting
	case err != nil:
		return wire.EndedEdit{}, s.explain(err)
	}
	isEmpty := n.question == wire.QuestionEmpty && sum == emptySum
	if n.change != nil && n.change.Edit == n.id && n.change.HasPlace() || sum != n.atServer && !isEmpty || n.taken != n.atServer && n.version != 0 {
		at := n.savedAt
		if p, err := look(s.fileOf(n.row)); err == nil && (sum != n.taken || at.IsZero()) {
			at = p.info.ModTime()
		}
		err := wire.Errorf(wire.CodeChanged, "The save of %s is not at the server yet. Wait until it is there, or keep the copy only on this computer.", at.Local().Format("15:04"))
		if n.isReadOnly {
			err = wire.Errorf(wire.CodeChanged, "You have changed this copy, which was only to read, and that is not at the server. Send it, or keep it only on this computer.")
		}
		if n.isCut {
			err = wire.Errorf(wire.CodeChanged, "The save of %s cannot go to the server any more, because its connection was deleted. Keep the copy only on this computer.", at.Local().Format("15:04"))
		}
		return wire.EndedEdit{}, err
	}
	return s.ends(ctx, e, n, sum)
}

// keeps puts the copy into a folder of this computer and ends the edit. What was not sent is not sent any more.
func (s *Service) keeps(ctx context.Context, e *edit, n now, folder wire.Location) (is wire.EndedEdit, err error) {
	snap, err := s.newestOf(ctx, e, n)
	if err != nil {
		return is, err
	}
	sum := snap.SHA256
	if sum == emptySum && n.isOurs() { // nobody else has the save before the one that has emptied the copy
		s.drop(snap)
		if snap, err = s.lastSave(ctx, n); err != nil {
			return is, err
		}
	}
	defer s.drop(snap)
	content, err := s.Spool.Open(snap.N)
	if err != nil {
		return is, err
	}
	_, name := split(n.at.Path)
	file, err := s.Keep(ctx, content, name, n.mode.Shuts() || n.isEncrypted, folder)
	if err = errors.Join(err, content.Close()); err != nil {
		return is, err
	}
	var gone []int64
	err = s.unlessSending(ctx, n, func() error {
		return s.DB.WriteTogether(func(tx *sql.Tx) (err error) { gone, err = changes.Dropped(tx, n.id, n.version); return err })
	})
	if err != nil {
		return is, err
	}
	news := changes.News{Files: gone}
	if n.change != nil {
		news.Changes = []int64{n.change.N}
	}
	s.Told(news)
	s.Sending.Wake() // its transfer can end now
	is, err = s.ends(ctx, e, n, sum)
	is.File = file
	return is, err
}

// givesUpFetch ends an edit whose copy is not here.
func (s *Service) givesUpFetch(ctx context.Context, r row) error {
	t, err := s.Queue.From(ctx, wire.EditOrigin+r.id)
	if err == nil {
		if t.State != wire.TransferFinished {
			if _, err := s.Queue.Cancel(ctx, t.ID); err != nil {
				return err
			}
		}
		for began := time.Now(); ; { // a step of it can need a moment to end
			err := s.Queue.Remove(ctx, t.ID)
			if err == nil || wire.CodeOf(err) == wire.CodeNotFound {
				break
			}
			if wire.CodeOf(err) != wire.CodeInUse || time.Since(began) > 20*time.Second {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(lookEvery / 4):
			}
		}
	} else if wire.CodeOf(err) != wire.CodeNotFound {
		return err
	}
	_, err = s.change(r.id, func(_ *sql.Tx, r *row) error {
		r.stage, r.endedAt, r.reason = ended, time.Now(), nil
		return nil
	})
	if err != nil {
		return err
	}
	s.forgets(r.id)
	if s.clears(r) {
		return nil
	}
	s.working.Go(func() { // the queue still has to delete what is half there. If that takes longer, see looksAtEnded
		for range 40 {
			select {
			case <-s.running.Done():
				return
			case <-time.After(lookEvery / 4):
			}
			if s.clears(r) {
				return
			}
		}
	})
	return nil
}

// clears deletes the folder of an edit whose copy was never here as a whole, and reports whether it is gone.
func (s *Service) clears(r row) bool {
	_ = s.empties(r)
	err := os.Remove(s.folderOf(r))
	return err == nil || errors.Is(err, fs.ErrNotExist)
}

// ends writes down that an edit is over, and deletes its copy if that still has the content sum. The caller has the turn, and has made sure that this
// content is safe.
func (s *Service) ends(_ context.Context, e *edit, n now, sum string) (is wire.EndedEdit, err error) {
	is.Stays = []string{}
	_, err = s.change(e.id, func(_ *sql.Tx, r *row) error {
		r.stage, r.endedAt, r.taken, r.question, r.theirs, r.reason = ended, time.Now(), sum, "", nil, nil
		return nil
	})
	if err != nil {
		return is, err
	}
	s.leaves(e.id)
	stays := s.removes(n.row, sum)
	s.tellsGone(e.id) // after that, because whoever hears of it asks what is left
	for _, file := range stays {
		if file == s.fileOf(n.row) || file == s.awayOf(n.row) {
			is.Copy = s.fileOf(n.row)
		} else {
			is.Stays = append(is.Stays, file)
		}
	}
	return is, nil
}

// removes deletes the copy of an edit that has ended if it has the content that is safe, and the folder if nothing else is in it. It returns what stays.
//
// A program can save at the same moment. So the copy first gets a name that no program knows: whatever is saved from then on is another file, and stays. As long
// as a program can still write to it as far as anybody knows, which can take days, nothing happens to it.
func (s *Service) removes(r row, sum string) (stays []string) {
	s.comesBack(r)
	if _, err := os.Lstat(s.awayOf(r)); err == nil || s.mayBeWritten(r) { // what is still there is another file, and nothing may replace it
		return others(s.folderOf(r), "")
	}
	if err := os.Rename(s.fileOf(r), s.awayOf(r)); err == nil {
		s.deletes(r, sum)
	} else if !isGone(err) {
		s.Logger.Warn("cannot delete the copy of a file that is not open any more", "error", err) // the next look tries it again
	}
	if os.Remove(s.folderOf(r)) == nil {
		return nil
	}
	return others(s.folderOf(r), "")
}

// deletes deletes what has the name of awayOf. If that is not what is safe, or a program can still write to it as far as anybody knows, it gets its name back,
// and the next look tries it again.
func (s *Service) deletes(r row, sum string) {
	away := s.awayOf(r)
	if is, isUnsure := s.hasWriter(away); !is && !isUnsure {
		if now, err := sumAt(context.Background(), away); err == nil && now == sum {
			if err = os.Remove(away); err == nil || isGone(err) {
				return
			}
			s.Logger.Warn("cannot delete the copy of a file that is not open any more", "error", err)
		}
	}
	s.comesBack(r)
}

// comesBack gives a copy its name back, also after an engine that has ended in the middle of a delete. If a program has saved another file there, both stay, and
// this one gets a name of its own: whoever had it open can still save into it, and people have to find that.
func (s *Service) comesBack(r row) {
	away := s.awayOf(r)
	is, err := os.Lstat(away)
	if err != nil {
		return
	}
	for number, now := 0, time.Now(); number <= 100; number++ {
		file := s.fileOf(r)
		if number > 0 {
			file = filepath.Join(s.folderOf(r), changes.ConflictName(r.name, now, number))
		}
		err := os.Link(away, file) // unlike a rename, this replaces nothing
		if err == nil {
			_ = os.Remove(away)
			return
		}
		there, lookErr := os.Lstat(file)
		switch {
		case lookErr == nil && os.SameFile(is, there): // it has two names since an engine has ended in the middle of this
			_ = os.Remove(away)
			return
		case lookErr == nil:
			continue
		case errors.Is(lookErr, fs.ErrNotExist):
			_ = os.Rename(away, file) // for disks without such links
		}
		return
	}
}

// isForgotten reports whether nobody can have an edit open any more: all of it is at the server, nobody has used it for a week, and the computer was started
// again since the program was opened. Before that, a window can still be there, and nobody can see it.
func (s *Service) isForgotten(n now) bool {
	if time.Since(n.usedAt) < unused || n.opened == "" || n.change != nil || n.question != "" || n.reason != nil || n.taken != n.atServer {
		return false
	}
	booted := s.Booted()
	return booted != "" && booted != n.opened
}

// watchesEnded looks now and then whether a program has saved a file after its end.
func (s *Service) watchesEnded() {
	seen := map[string]content{}
	for {
		s.looksAtEnded(s.running, seen)
		select {
		case <-s.running.Done():
			return
		case <-time.After(watchEnded):
		}
	}
}

// content is what a copy had when somebody last read it.
type content struct {
	print print
	sum   string
}

// looksAtEnded does that once. seen has the copies that stay, by the ids of their edits: one that looks as before is not read again, because it can be large, and
// can stay for days.
func (s *Service) looksAtEnded(ctx context.Context, seen map[string]content) {
	if s.Folder == "" || s.MayUse() != nil {
		return
	}
	var all []row
	if err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) { all, err = find(tx, "stage = 'ended' ORDER BY n"); return err }); err != nil {
		return
	}
	for _, r := range all {
		if ctx.Err() != nil {
			return
		}
		if _, err := os.Lstat(s.folderOf(r)); errors.Is(err, fs.ErrNotExist) {
			delete(seen, r.id)
			if time.Since(r.endedAt) > rememberEnded {
				_ = s.DB.WriteTogether(func(tx *sql.Tx) error {
					_, err := tx.Exec("DELETE FROM edits WHERE n = ? AND stage = 'ended'", r.n)
					return err
				})
			}
			continue
		}
		if r.name == "" {
			s.clears(r)
			continue
		}
		s.comesBack(r)
		p, err := look(s.fileOf(r))
		sum := seen[r.id].sum
		if err == nil && !seen[r.id].print.is(p) {
			if sum, err = reads(ctx, s.fileOf(r), p, nil); err == nil {
				seen[r.id] = content{p, sum}
			}
		}
		if isGone(err) || err == nil && (sum == r.taken || sum == r.atServer) { // the engine has ended before it could delete the copy
			s.removes(r, sum)
			if err == nil && !s.remains(r) {
				s.tellsGone(r.id)
			}
			continue
		}
		if err != nil {
			continue // a program is just writing it, or the disk is away
		}
		_, err = s.change(r.id, func(_ *sql.Tx, r *row) error {
			r.stage, r.endedAt, r.taken, r.version, r.usedAt = opened, time.Time{}, r.atServer, 0, time.Now()
			return nil
		})
		if err == nil {
			s.begins(r.id, nil)
		}
	}
}
