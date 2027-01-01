package volume

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Unsent is what people can do with the files that programs have written and that are not at the server yet. Its errors are wire.Errors,
// not_found also for a change that was sent a moment ago. With the checks of the engine in front of it, it is api.Changes.
type Unsent struct {
	service *Service
	// told tells the core what people have changed, as Steps.Tell does for the queue. The core deletes the files, unless a program still
	// reads one, and calls Heard. It is nil as long as every volume is read-only: then nobody can change anything.
	told func(changes.News)

	// giving is held to read while an answer with changes is made, and to write while somebody looks whether one has gone. So no client gets
	// a change after it was told that this has gone.
	giving    sync.RWMutex
	mu        sync.Mutex
	listeners []*unsentListener
	isLow     bool          // see Room
	fills     chan struct{} // wakes who looks at the room; has room for one
}

// Unsent returns what was not sent yet.
func (s *Service) Unsent() *Unsent { return s.unsent }

// Told is for whoever else changes rows of internal/changes, after the transaction. The volumes show it at once, and the files that nobody needs go.
func (s *Service) Told(news changes.News) {
	if s.unsent.told != nil {
		s.unsent.told(news)
	}
}

// mostTries is how often a step begins anew because the queue or a program was faster.
const mostTries = 5

var (
	errNoChange = wire.Errorf(wire.CodeNotFound, "this file is not in the list any more: it was sent, given up, or deleted by a program")
	errNoTurn   = wire.Errorf(wire.CodeInUse, "this file is just being sent or written; try again in a moment")
	errOfEdit   = wire.Errorf(wire.CodeBadRequest, "this file is open in a program, and what becomes of it is decided there: below the panes, or with “filebridge edits”")
	errNoSpool  = wire.Errorf(wire.CodeInternal, "filebridge could not open the files that were not sent yet; its log says why, and a restart can help")
	// errMoved says that a program has closed the version of which somebody wanted a copy, so that one is on its way by itself.
	errMoved = errors.New("this version is not being written any more")
)

// isForPeople reports whether there is anything to see of a change. A program that only has the file open has changed nothing. How Finder shows a folder is no
// file of the user, and there is one in each folder that he has opened.
func isForPeople(c changes.Change) bool {
	_, name := split(c.At.Path)
	return c.Newest() != 0 && !(c.State == wire.ChangeKept && strings.TrimPrefix(name, "._") == ".DS_Store")
}

// isInTheWay reports whether a volume or a connection cannot go because of a change. What was deleted counts as what is in the trash of the
// connection.
func isInTheWay(c changes.Change) bool {
	return isForPeople(c) && c.State.IsUnsent()
}

// isWaiting reports whether a change goes on by itself as soon as the server lets it.
func isWaiting(state wire.ChangeState) bool {
	return state == wire.ChangeSettling || state == wire.ChangeQueued || state == wire.ChangeSending
}

// List returns all of them, the oldest first.
func (u *Unsent) List(ctx context.Context) ([]wire.Change, error) { return u.look(ctx, changes.All) }

// Get returns one.
func (u *Unsent) Get(ctx context.Context, id string) (wire.Change, error) {
	all, err := u.look(ctx, func(tx *sql.Tx) ([]changes.Change, error) {
		c, err := changes.ByID(tx, id)
		return []changes.Change{c}, err
	})
	switch {
	case err != nil:
		return wire.Change{}, err
	case len(all) == 0:
		return wire.Change{}, errNoChange
	}
	return all[0], nil
}

// look returns some changes for a client.
func (u *Unsent) look(ctx context.Context, which func(tx *sql.Tx) ([]changes.Change, error)) ([]wire.Change, error) {
	u.giving.RLock()
	defer u.giving.RUnlock()
	var rows []changes.Change
	all := []wire.Change{}
	err := u.service.cfg.DB.Read(ctx, func(tx *sql.Tx) error {
		found, err := which(tx)
		for _, c := range found {
			if err != nil {
				return err
			}
			if isForPeople(c) {
				var one wire.Change
				one, err = forClient(tx, c)
				rows, all = append(rows, c), append(all, one)
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	for i, c := range rows {
		u.complete(&all[i], c)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, r := range u.listeners {
		r.show(rows, all)
	}
	return all, nil
}

// forClient is a change as clients see it, but for what complete adds.
func forClient(tx *sql.Tx, c changes.Change) (wire.Change, error) {
	one := wire.Change{ID: c.ID, Volume: c.Volume, Connection: c.At.Connection, Path: c.At.Path, State: c.State, Version: c.Whole, IsNew: c.Base == nil,
		IsWritten: c.Next != 0, Since: c.Began(), Reason: c.Error, IsPrivate: c.Mode.Shuts(), Edit: c.Edit}
	v, err := changes.VersionOf(tx, cmp.Or(c.Whole, c.Next))
	if err != nil {
		return wire.Change{}, err
	}
	step, err := changes.StepOf(tx, c)
	if err != nil {
		return wire.Change{}, err
	}
	one.Size, one.ClosedAt, one.Transfer = v.Size, v.ClosedAt, step.Transfer
	if step.IsAtWork && c.State == wire.ChangeQueued {
		one.State = wire.ChangeSending
	}
	if one.Reason == nil && isWaiting(one.State) {
		one.Reason = step.Reason
	}
	return one, nil
}

// complete adds what is not in the tables: how much a program has written so far, and why nothing can be sent at the moment. A server that
// is away is the first reason, whatever the last try has said.
func (u *Unsent) complete(one *wire.Change, c changes.Change) {
	if one.Size < 0 {
		one.Size = 0
	}
	if with := u.service.cfg.Writing; with != nil && one.Version == 0 {
		if f, err := with.Spool.Open(c.Next); err == nil {
			one.Size = f.Size()
			f.Close()
		}
	}
	if isWaiting(one.State) {
		one.Reason = cmp.Or(u.shut(c.At), one.Reason)
	}
}

// shut returns why nothing can be sent to a place at the moment, or nil. A pause for everything comes first: until its end, nobody asks a server.
func (u *Unsent) shut(at wire.Location) *wire.ErrorPayload {
	if u.service.cfg.Paused != nil {
		if reason := u.service.cfg.Paused(); reason != nil {
			return reason
		}
	}
	if u.service.cfg.Locked != nil {
		if err := u.service.cfg.Locked(); err != nil {
			return reasonOf(err)
		}
	}
	return u.service.cfg.Gates.Shut(at)
}

// find returns the row of a change that people can see.
func (u *Unsent) find(tx *sql.Tx, id string) (changes.Change, error) {
	c, err := changes.ByID(tx, id)
	switch {
	case err != nil:
		return c, err
	case !isForPeople(c):
		return c, errNoChange
	case c.Edit != "":
		return c, errOfEdit
	case u.service.cfg.Writing == nil:
		return c, errNoSpool
	}
	return c, nil
}

// step makes one step of a change. If the queue is just sending the change, that is given up first.
func (u *Unsent) step(ctx context.Context, id string, do func(tx *sql.Tx, c changes.Change) (gone []int64, err error)) error {
	for range mostTries {
		var c changes.Change
		var gone []int64
		err := u.service.cfg.DB.WriteTogether(func(tx *sql.Tx) (err error) {
			if c, err = u.find(tx, id); err == nil {
				gone, err = do(tx, c)
			}
			return err
		})
		switch {
		case err == nil:
			u.ended(c, gone...)
			return nil
		case !errors.Is(err, changes.ErrSending):
			return err
		}
		if err := u.service.cfg.Writing.Steps.Stop(ctx, c.N); err != nil {
			return err
		}
	}
	return errNoTurn
}

// ended tells everybody about a step.
func (u *Unsent) ended(c changes.Change, gone ...int64) {
	u.told(changes.News{Changes: []int64{c.N}, Files: gone})
	u.service.cfg.Writing.Steps.Wake()
}

// Retry lets the queue send one again that has failed, was not whole or was deleted. If it is just being sent, there is nothing to do, unless
// it shall go to another place, or this step does not know yet that the folder is the right one. A copy that is complete at the server does
// not need to know that: it only waits for its name, and nobody can stop it.
func (u *Unsent) Retry(ctx context.Context, id string, how wire.RetryChange) (wire.Change, error) {
	if err := u.isAllThere(ctx, id); err != nil {
		return wire.Change{}, err
	}
	ignoresCase := u.rulesAt(ctx, id, how.Path)
	err := u.step(ctx, id, func(tx *sql.Tx, c changes.Change) ([]int64, error) {
		switch {
		case c.State == wire.ChangeKept:
			return nil, wire.Errorf(wire.CodeBadRequest, "%q stays on this computer, because of its name", c.At.Path)
		case c.Whole == 0:
			return nil, wire.Errorf(wire.CodeBadRequest, "a program is still writing to %q, and has not closed it", c.At.Path)
		}
		var to *wire.Location
		if how.Path != "" && how.Path != c.At.Path {
			to = &wire.Location{Connection: c.At.Connection, Path: how.Path}
		}
		err := changes.Retry(tx, c.N, to, ignoresCase(c), how.Force, time.Now())
		if !errors.Is(err, changes.ErrSending) || to != nil {
			return nil, err
		}
		if step, stepErr := changes.StepOf(tx, c); stepErr != nil || step.IsComplete || c.IsForced || !how.Force {
			return nil, stepErr
		}
		return nil, err
	})
	if err != nil {
		return wire.Change{}, err
	}
	return u.Get(ctx, id)
}

// rulesAt says whether names that differ only in case are one at another path for a change. A connection can show folders of several servers side by
// side, and nobody sees such names in an encrypted one. If nobody can say it soon, it is as at the first place, which mostly is at the same server.
func (u *Unsent) rulesAt(ctx context.Context, id, path string) func(c changes.Change) bool {
	asWas := func(c changes.Change) bool { return c.IgnoreCase }
	was, err := u.Get(ctx, id)
	if err != nil || path == "" || path == was.Path || u.service.cfg.Writing == nil {
		return asWas
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	is, err := u.service.cfg.Writing.Steps.IgnoresCase(ctx, wire.Location{Connection: was.Connection, Path: path})
	if err != nil {
		return asWas
	}
	return func(changes.Change) bool { return is }
}

// isAllThere waits until all of a version is on the disk that was cut off, because the queue reads it from there. The rest of a large file
// can still be on its way after the write that has failed, see Spool.Copy.
func (u *Unsent) isAllThere(ctx context.Context, id string) error {
	f, c, err := u.Read(ctx, id)
	if err != nil {
		return ctx.Err() // whatever else that is, the step says it better
	}
	if c.State != wire.ChangeIncomplete && c.State != wire.ChangeInterrupted {
		return f.Close()
	}
	err = unlessGone(ctx, func() error {
		defer f.Close() // and not before: a Sync that finds the file closed would take that for an error of the disk
		return f.Sync()
	})
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, spool.ErrMissing):
		return errMissing(c.Path)
	}
	return nil
}

// errMissing is for a file of which this computer has lost a part, see spool.ErrMissing. If that was because of a full disk, more room does
// not bring it back.
func errMissing(path string) error {
	return wire.Errorf(wire.CodeBadRequest, "some of %q is missing, because the disk of this computer has failed while a program was writing it, so nobody can send it; save it once more in the program, and give this one up", path)
}

// unlessGone returns what do does, or an error as soon as the client has gone. Nobody can end a Sync, and that of a large file can take long.
func unlessGone(ctx context.Context, do func() error) error {
	done := make(chan error, 1)
	go func() { done <- do() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Send sends a copy of what a program is writing, or a version that would wait for a moment.
func (u *Unsent) Send(ctx context.Context, id string) (wire.Change, error) {
	for range mostTries {
		var c changes.Change
		err := u.step(ctx, id, func(tx *sql.Tx, now changes.Change) ([]int64, error) {
			switch c = now; c.State {
			case wire.ChangeKept:
				return nil, wire.Errorf(wire.CodeBadRequest, "%q stays on this computer, because of its name", c.At.Path)
			case wire.ChangeFailed, wire.ChangeIncomplete, wire.ChangeInterrupted, wire.ChangeDeleted:
				return nil, wire.Errorf(wire.CodeBadRequest, "%q is not sent by itself; let filebridge try it again", c.At.Path)
			}
			return nil, changes.Hurry(tx, c.N)
		})
		if err == nil && c.Whole == 0 {
			err = u.sendCopy(ctx, c)
		}
		if errors.Is(err, errMoved) {
			continue
		}
		if err != nil {
			return wire.Change{}, err
		}
		return u.Get(ctx, id)
	}
	return wire.Change{}, errNoTurn
}

// sendCopy makes a whole version out of what a program is writing at this moment. The program goes on.
func (u *Unsent) sendCopy(ctx context.Context, c changes.Change) error {
	with, db := u.service.cfg.Writing, u.service.cfg.DB
	var n int64
	err := db.WriteTogether(func(tx *sql.Tx) (err error) {
		n, err = changes.Reserve(tx)
		return err
	})
	if err != nil {
		return err
	}
	// Nobody needs the number then, nor what has it.
	failed := func(err error) error {
		_ = db.WriteTogether(func(tx *sql.Tx) error { _, err := changes.Discarded(tx, n); return err }) // or the next start does it
		u.told(changes.News{Files: []int64{n}})
		return err
	}
	f, err := with.Spool.Copy(ctx, n, c.Next)
	switch {
	case errors.Is(err, fs.ErrNotExist): // it was closed and sent, or the program has only just begun
		return failed(errMoved)
	case errors.Is(err, spool.ErrMissing): // of the file itself, and not of the copy
		return failed(errMissing(c.At.Path))
	case err != nil:
		return failed(ofSpool(err))
	}
	defer f.Close()                                                  // if that is before the end of the Sync, nobody needs the copy, and the spool gives up what is missing of it
	if err = unlessGone(ctx, f.Sync); errors.Is(err, spool.ErrCut) { // the program has emptied its file meanwhile, and goes on
		err = errMoved
	}
	if err = ofSpool(err); err == nil {
		err = db.WriteTogether(func(tx *sql.Tx) error {
			// If the version has become whole meanwhile, it can even be at the server by now, and the copy would replace it with less.
			now, err := changes.Get(tx, c.N)
			if err != nil {
				return err
			}
			if now.Next != c.Next || now.Whole != 0 {
				return errMoved
			}
			return changes.Copied(tx, c.N, changes.Version{N: n, Size: f.Size(), MTime: f.Time()}, time.Now())
		})
	}
	if err != nil {
		return failed(err)
	}
	u.ended(c)
	return nil
}

// ofSpool says for people what is wrong with the disk of this computer.
func ofSpool(err error) error {
	if errors.Is(err, spool.ErrFull) {
		return wire.Errorf(wire.CodeInternal, "%w", err)
	}
	return err
}

// Read opens the last whole content of a change, or what is being written if there is none, and returns the change with it. Whoever has it
// open keeps it, whatever becomes of the change.
func (u *Unsent) Read(ctx context.Context, id string) (f spool.File, c wire.Change, err error) {
	for range mostTries {
		var row changes.Change
		all, err := u.look(ctx, func(tx *sql.Tx) (_ []changes.Change, err error) {
			row, err = u.find(tx, id)
			return []changes.Change{row}, err
		})
		if err != nil {
			return nil, c, err
		}
		c = all[0]
		if f, err = u.service.cfg.Writing.Spool.Open(cmp.Or(row.Whole, row.Next)); !errors.Is(err, fs.ErrNotExist) {
			return f, c, err
		}
	}
	return nil, c, wire.Errorf(wire.CodeInternal, "the content of %q is not on this computer any more: %w", c.Path, err)
}

// GiveUp forgets a change with its content.
func (u *Unsent) GiveUp(ctx context.Context, id string, version int64) error {
	return u.step(ctx, id, func(tx *sql.Tx, c changes.Change) ([]int64, error) { return changes.GiveUp(tx, c.N, version) })
}

// mayGo returns in_use if something was not sent, so that a volume or a connection cannot go. what is its name for people.
func (u *Unsent) mayGo(ctx context.Context, what string, is func(changes.Change) bool) error {
	var ids []string
	err := u.service.cfg.DB.Read(ctx, func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		for _, c := range all {
			if isInTheWay(c) && is(c) {
				ids = append(ids, c.ID)
			}
		}
		return err
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	files := "1 file that programs have written there was"
	if len(ids) > 1 {
		files = fmt.Sprintf("%d files that programs have written there were", len(ids))
	}
	inUse := wire.Errorf(wire.CodeInUse, "“%s” has to stay: %s not sent yet. Send or give up each of them first.", what, files)
	inUse.Details = &wire.Details{Changes: ids}
	return inUse
}

// ConnectionMayGo returns in_use with details.changes if something for a connection was not sent, also through a volume that is gone.
func (u *Unsent) ConnectionMayGo(ctx context.Context, label, connection string) error {
	return u.mayGo(ctx, label, func(c changes.Change) bool { return c.At.Connection == connection })
}

// Count returns how many files a connection has that can still get to its server, also those that were deleted before that: people can put
// them back.
func (u *Unsent) Count(ctx context.Context, connection string) (n int, err error) {
	err = u.service.cfg.DB.Read(ctx, func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		for _, c := range all {
			if c.At.Connection == connection && isForPeople(c) && c.State != wire.ChangeKept {
				n++
			}
		}
		return err
	})
	return n, err
}

// forgetKept is for the end of a volume or of a connection. It deletes the files that stay on this computer in that place, and that no volume
// shows any more. If a program still writes to one, that stays in the list, where people can give it up.
func (u *Unsent) forgetKept(from wire.Location) {
	s := u.service
	if s.cfg.Writing == nil {
		return
	}
	s.mu.Lock()
	var shown []wire.Location
	for _, v := range s.volumes {
		shown = append(shown, v.at())
	}
	s.mu.Unlock()
	isShown := func(c changes.Change) bool {
		return slices.ContainsFunc(shown, func(at wire.Location) bool { return at.Connection == c.At.Connection && isIn(c.At.Path, at.Path) })
	}
	var gone, went []int64
	err := s.cfg.DB.WriteTogether(func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		for _, c := range all {
			if err != nil {
				return err
			}
			isThere := c.At.Connection == from.Connection && isIn(c.At.Path, from.Path)
			if !isThere || c.State != wire.ChangeKept || c.Whole == 0 || c.Next != 0 || isShown(c) {
				continue
			}
			var files []int64
			files, err = changes.GiveUp(tx, c.N, c.Whole)
			gone, went = append(gone, files...), append(went, c.N)
		}
		return err
	})
	if err != nil {
		s.cfg.Logger.Warn("files that were only on this computer stay in the list", "error", err)
	} else if len(went) > 0 {
		u.told(changes.News{Changes: went, Files: gone})
	}
}
