package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A program in a volume can give a file the name of another one that the server has too. That is a replacement as in replace.go, with the file
// itself in the place of the temporary copy: the old one goes to the trash beside it, right after that the file gets the name, and Files.Replace
// does both. The rows are the same too: the one in uploads, with the step of a move, and the one in trash, with its number in it. So whatever has
// happened, the database names the place of both files, and each state has one next action.
//
// It is never sent anew, as a copy can be: the file is the only one there is. Whoever has changed one of the two files since the program has seen
// it keeps it, and the program hears that. If the program does not wait any more, what has begun is finished or taken back, and nothing else begins.

// isOver reports whether an item is such a rename. If only a change has the name, and not a file at the server, it is like every other one, but
// the change goes with it, see followed.
func (it item) isOver() bool {
	return it.how == byMove && it.seen.Over != nil && it.seen.Over.Kind != ""
}

// isOver is the same for its row in uploads. Its item can be gone.
func (u upload) isOver() bool { return u.step == byMove && u.receipt != nil }

// whatGoes returns the change that has the new name of a rename, if there is one that goes with the old file. sending has it if a step works with
// it. The error is changed if the program has seen another one.
func whatGoes(tx *sql.Tx, at wire.Location, over changes.Thing, ignoreCase bool) (goes []changes.Change, sending []int64, err error) {
	all, err := changes.Below(tx, at, ignoreCase)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range all {
		switch isIt := c.N == over.Change; {
		case isIt && c.At == at && !c.IsSentSince(over.Sent):
			goes = append(goes, c)
		case isIt, c.Newest() != 0:
			return nil, nil, errOtherChange(at)
		}
	}
	if over.Change != 0 && len(goes) == 0 { // it was sent meanwhile, or is gone
		return nil, nil, errOtherChange(at)
	}
	sending, err = atWork(tx, goes)
	return goes, sending, err
}

// lookAtOver looks at the file whose name another one is to get, right before that begins.
func (s *Service) lookAtOver(ctx context.Context, r *run, it *item, u upload) error {
	found, isThere, err := s.lookFor(ctx, r, u.Target)
	if err == nil && (!isThere || found.Kind != wire.File || it.seen.Over.compare(found) != nil) {
		err = errOtherChange(u.Target)
	}
	if err != nil {
		return err
	}
	rules, err := s.rules(ctx, r, u.Target)
	if err != nil {
		return err
	}
	if (it.size == nil || found.Size == nil) && !isDamaged(nil, rules.Longest) { // as in isBase
		return wire.Errorf(wire.CodeExists, "%q exists already, and the server does not say how large the two files are, so nobody could say afterwards which of them has the name", shown(u.Target))
	}
	mode := cmp.Or(found.Mode, it.seen.Over.Mode)
	it.seen.Over = new(seenAs(found))
	it.seen.Over.Mode = mode
	return nil
}

// moveOver gives a file the name of another one. Neither a pause nor the end of the program stops what has begun. again says that an earlier call can
// have begun.
func (s *Service) moveOver(r *run, t transfer, it item, u upload, again bool) {
	defer s.leaveFolder(r, t, it, u, nil)
	u.Renames, u.Again = true, again
	for times := 1; ; times++ {
		waits := it.n != 0 && !s.nobodyWaits(it)
		if !waits && !again { // since it was written down, on a disk that stands still
			s.notMoved(r, t, it, u, nil)
			return
		}
		row, now, err := s.beginReplace(r, t, it, u)
		switch {
		case unsettled(err):
			return
		case again && errors.As(err, new(held)): // perhaps only the tables could not be read, and they can say that the old file is in the trash already
			s.postpone(r, u, err)
			return
		case err != nil && wire.CodeOf(err) == wire.CodeCannotMove:
			s.notMoved(r, t, it, u, wire.Errorf(wire.CodeExists, "%q exists already, and %s", shown(u.Target), message(err)))
			return
		case err != nil || row.n == 0: // so nothing was sent
			s.notMoved(r, t, it, u, err)
			return
		}
		s.volumes.between.begins(u, it, append(s.seenAt(file, u.Source), s.seenAt(file, u.Target)...))
		old := Old{Place: row.place, Ask: !waits}
		if it.isOver() {
			old.Seen = it.seen.Over.entry()
		}
		kept, err := s.askReplace(r, now, u, old)
		settled, warning := row.settled(kept.Old, u.item), kept.Warning
		if kept.Unseen {
			settled = append(row.unclear(), sqlf("UPDATE items SET replaced = 1 WHERE n = ?", u.item))
			warning = unseenOld(u, row)
		} else if it.isOver() {
			warning = cmp.Or(warning, tookOther(kept, *it.seen.Over, u, row))
		}
		isChanged := err != nil && wire.CodeOf(err) == wire.CodeChanged && !errors.As(err, new(held))
		switch {
		case err == nil, isChanged && kept.Old != nil: // or somebody has changed it since, under its new name
			s.moved(r, t, it, u, warning, settled...)
			return
		case isChanged, errors.Is(err, ErrExists):
			s.notMoved(r, t, it, u, errOtherChange(u.Target), settled...)
			return
		case errors.Is(err, ErrDamaged):
			_, err := s.lookAt(s.ctx, r, u.Source)
			if err == nil {
				err = errOtherChange(u.Source)
			}
			s.notMoved(r, t, it, u, err, settled...)
			return
		case errors.Is(err, ErrNotMoved):
			s.notMoved(r, t, it, u, nil, settled...)
			return
		case isMissing(err) && times < mostNames:
			if s.write(r, func(tx *sql.Tx) error { return exec(tx, settled...) }) != nil {
				return
			}
			s.forgetFolder(t, it, upload{step: toTrash, Upload: Upload{Source: u.Target}})
			continue
		case errors.Is(err, ErrCannotMove):
			s.notMoved(r, t, it, u, errCannotMove(t, it, u, err), settled...)
			return
		case isMissing(err), errors.As(err, new(*Refused)):
			if isRefusedAgain(err) {
				err = lasting{err}
			}
			s.notMoved(r, t, it, u, err, settled...)
			return
		}
		s.unclearOver(r, now, it, u, row, err)
		return
	}
}

// tookOther is a warning if the old version that has gone to the trash is not the one that was seen. No server compares and renames in one step. The time
// says nothing, because some change it with a rename.
func tookOther(kept Kept, was seen, u upload, row trashRow) string {
	old := kept.Old
	if old == nil || old.Kind == wire.File && (old.Size == nil || was.Size != nil && *old.Size == *was.Size) {
		return ""
	}
	return fmt.Sprintf("Somebody else has changed %q in the moment in which it was replaced. Their version is in the trash, at %q.",
		shown(u.Target), shown(wire.Location{Connection: row.connection, Path: row.place}))
}

// unclearOver is unclear for such a rename. As long as perhaps nothing has the name, or nobody can say who has it, the next try goes on.
func (s *Service) unclearOver(r *run, t transfer, it item, u upload, row trashRow, err error) {
	if s.postpone(r, u, err) {
		return
	}
	what := s.waitsFor(r, s.replacementOf(u, row), s.restOf(r, t, u))
	if what == "" && s.canHaveMoved(r, it, u) {
		what = fmt.Sprintf("nobody can say yet whether %q is at %q", shown(u.Source), shown(u.Target))
	}
	if what != "" {
		s.holdOn(r, u, what, err)
		return
	}
	settled := append(row.unclear(), sqlf("UPDATE items SET replaced = 1 WHERE n = ?", u.item))
	if old, err := s.lookAt(s.ctx, r, wire.Location{Connection: row.connection, Path: row.place}); err == nil {
		settled = row.settled(&old, u.item)
	}
	s.giveUp(r, t, it, u, err, settled...)
}

// halfway has the places of these renames as long as nobody knows how they have ended. For a moment, the server has nothing at the new one, and nobody
// is to find that: until the end, all is as before. It has a lock of its own, because the volumes ask with theirs.
type halfway struct {
	count atomic.Int64 // of the renames: nearly always there is none, and the volumes ask for each file of a folder
	mu    sync.Mutex
	all   map[int64]map[wire.Location]changes.Between // by the rows in uploads
}

// begins notes what was at both places. seen are all places at which somebody can see the same. In others than these two, the files can have another size,
// and nobody knows that here.
func (b *halfway) begins(u upload, it item, seen []wire.Location) {
	places := map[wire.Location]changes.Between{}
	for _, at := range seen {
		places[at] = changes.Between{}
	}
	if it.isOver() {
		is, was := entry(u.Source.Path, it.size, it.mtime), it.seen.Over.entry()
		is.Mode, was.Path, was.Mode = it.seen.Mode, u.Target.Path, it.seen.Over.Mode
		places[u.Source], places[u.Target] = changes.Between{Was: &is}, changes.Between{Was: was}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.all == nil {
		b.all = map[int64]map[wire.Location]changes.Between{}
	}
	b.all[u.n] = places
	b.count.Store(int64(len(b.all)))
}

// writeOutcome writes down how a move has ended. If it is such a rename, that is known here at the end of the transaction, before anybody can hear of it, and
// forgets comes when everybody has been told. If nobody can write it down, it goes on.
func (s *Service) writeOutcome(r *run, u upload, f func(*sql.Tx) error) error {
	err := s.write(r, func(tx *sql.Tx) error {
		err := f(tx)
		if err == nil {
			s.volumes.between.ends(u.n, time.Now())
		}
		return err
	})
	if err != nil {
		s.volumes.between.ends(u.n, time.Time{})
	}
	return err
}

// ends says when such a rename was over, or with the zero time that it is not.
func (b *halfway) ends(upload int64, when time.Time) {
	if b.count.Load() == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for at, is := range b.all[upload] {
		is.Ended = when
		b.all[upload][at] = is
	}
}

func (b *halfway) forgets(upload int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.all, upload)
	b.count.Store(int64(len(b.all)))
}

// tellsStayed is for the end of such a rename after which the files are where they were, as far as anybody knows.
func (s *Service) tellsStayed(u upload) {
	s.report(changes.News{Stayed: append(s.seenAt(file, u.Source), s.seenAt(file, u.Target)...), When: time.Now()})
	s.afterNews(func() { s.volumes.between.forgets(u.n) })
}

// Between implements volume.Steps.
func (v *VolumeSteps) Between(folder wire.Location) (names map[string]changes.Between) {
	b := &v.service.volumes.between
	if b.count.Load() == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, n := range slices.Sorted(maps.Keys(b.all)) { // of two for one name, the first has ended, and perhaps nobody was told of that yet
		for at, is := range b.all[n] {
			if above(at) == folder {
				if names == nil {
					names = map[string]changes.Between{}
				}
				_, name := split(at.Path)
				if is.Was != nil { // whoever gets it can change it
					is.Was = new(*is.Was)
				}
				names[name] = is
			}
		}
	}
	return names
}

// goesOnBetween is for the start of the engine: the renames that the last one has not finished.
func (s *Service) goesOnBetween() error {
	var all []item
	var uploads []upload
	err := s.db.Read(s.ctx, func(tx *sql.Tx) error {
		open, err := s.replacements(tx, "step = 'move'")
		for i := 0; i < len(open) && err == nil; i++ {
			var it item
			if it, err = itemByNumber(tx, open[i].item); err == nil {
				all, uploads = append(all, it), append(uploads, open[i].upload)
			} else if errors.Is(err, sql.ErrNoRows) {
				err = nil
			}
		}
		return err
	})
	for i, u := range uploads {
		s.volumes.between.begins(u, all[i], append(s.seenAt(file, u.Source), s.seenAt(file, u.Target)...))
	}
	return err
}

// Kept implements volume.Steps. The file that has come to the place at since can have replaced another one in the same millisecond, so that one does not count.
func (v *VolumeSteps) Kept(ctx context.Context, at wire.Location, since, until time.Time) (place wire.Location, err error) {
	place.Connection = at.Connection
	last := int64(math.MaxInt64)
	if !until.IsZero() {
		last = until.UnixMilli()
	}
	err = v.service.db.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT place FROM trash WHERE connection = ? AND path = ? AND replaced = 1 AND (upload <> 0 OR created_at > ?) AND created_at <= ? ORDER BY n LIMIT 1",
			at.Connection, at.Path, since.UnixMilli(), last).Scan(&place.Path)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Location{}, nil
	}
	return place, err
}
