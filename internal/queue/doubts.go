package queue

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// doubt is a move that was given up although nobody knows how it has ended. The thing can be at its old
// place, at its new one, or in part at both. So can everything in the trash that is inside of it, and what is
// around it can be without a part. As long as that is so, none of these is deleted for good.
//
// Two things can find out: the next try of the move, and an erase of an entry that somebody has chosen
// by itself.
type doubt struct {
	id             string // that of the Move
	step           string // as in upload
	source, target wire.Location
	last           int64 // the highest number of an entry that it can be about
	ignoreCase     bool
	from, to       string // the paths of both places, in the form in which they are compared
}

// doubts are all of them at some time. There are hardly ever any.
type doubts []doubt

const doubtColumns = "id, step, connection, source, target, ignore_case, last"

func scanDoubt(row scanner) (d doubt, err error) {
	err = row.Scan(&d.id, &d.step, &d.source.Connection, &d.source.Path, &d.target.Path, &d.ignoreCase, &d.last)
	d.target.Connection = d.source.Connection
	d.from, d.to = key(d.source.Path, d.ignoreCase), key(d.target.Path, d.ignoreCase)
	return d, err
}

func findDoubts(tx *sql.Tx) (doubts, error) {
	return list(tx, scanDoubt, "SELECT "+doubtColumns+" FROM doubts ORDER BY rowid")
}

// about returns those that an entry depends on. If both places are inside of it, it does not: wherever
// the thing is, it goes with this one.
func (all doubts) about(e trashRow) (some doubts) {
	if len(all) == 0 {
		return nil
	}
	exact, folded := key(e.place, false), key(e.place, true)
	for _, d := range all {
		place := exact
		if d.ignoreCase {
			place = folded
		}
		if d.source.Connection == e.connection && e.n <= d.last &&
			(isIn(place, d.from) || isIn(place, d.to) || isIn(d.from, place) != isIn(d.to, place)) {
			some = append(some, d)
		}
	}
	return some
}

// leaveDoubt writes down that a move was given up without knowing its end. It matters only if something is in
// the trash.
func leaveDoubt(tx *sql.Tx, u upload, ignoreCase bool) error {
	return exec(tx, sqlf(`INSERT OR REPLACE INTO doubts (id, item, step, connection, source, target, ignore_case, last)
		SELECT ?, ?, ?, ?, ?, ?, ?, last FROM (SELECT max(n) AS last FROM trash WHERE connection = ?) WHERE last IS NOT NULL`,
		u.Item, u.item, u.step, u.Source.Connection, u.Source.Path, u.Target.Path, ignoreCase, u.Source.Connection))
}

// followDoubts changes the places of the doubts after something has got a new place, like moveTrash.
func followDoubts(tx *sql.Tx, u upload, goesAlong func(path string) bool) error {
	all, err := findDoubts(tx)
	for _, d := range all {
		if d.source.Connection != u.Source.Connection {
			continue
		}
		places, isOther := []string{d.source.Path, d.target.Path}, false
		for i, path := range places {
			if goesAlong(path) {
				places[i], isOther = rebase(path, u.Source.Path, u.Target.Path), true
			}
		}
		change := sqlf("UPDATE doubts SET source = ?, target = ? WHERE id = ?", places[0], places[1], d.id)
		switch {
		case !isOther:
			continue
		case places[0] == places[1]: // whatever that move has done, the thing is there now
			change = sqlf("DELETE FROM doubts WHERE id = ?", d.id)
		}
		if err := exec(tx, change); err != nil {
			return err
		}
	}
	return err
}

// answer is what a server has said about a doubt. The error is nil if the thing is at its new place, and
// ErrNotMoved if it is at its old one. With every other error, the doubt stays.
type answer struct {
	doubt
	err    error
	others map[string]bool // see namesakes
}

// isClear is false if the server has not said where the thing is. The next try can get another answer.
func (a answer) isClear() bool {
	return slices.ContainsFunc([]error{nil, ErrNotMoved, ErrPartly, ErrExists, ErrNotShown}, func(known error) bool { return errors.Is(a.err, known) })
}

// askAbout finds out how some moves have ended. As long as there is a next try, it is an error if the server
// does not say so.
func (s *Service) askAbout(ctx context.Context, r *run, all doubts, isLast bool) (answers []answer, err error) {
	for _, d := range all {
		if ctx.Err() != nil {
			return nil, errInterrupted
		}
		a := answer{doubt: d, err: s.askMove(r, item{}, d.move(), true, true)}
		if a.err == nil {
			a.err = s.proveMove(r, item{}, d.move())
		}
		if a.err == nil {
			a.others, a.err = s.namesakes(r, d.move(), item{}, d.ignoreCase)
		}
		if saysNothing(a.err) || !isLast && !a.isClear() {
			return nil, a.err
		}
		answers = append(answers, a)
	}
	return answers, nil
}

func (d doubt) move() upload {
	return upload{step: d.step, Upload: Upload{Item: d.id, Source: d.source, Target: d.target}}
}

// settle writes down where the thing is, and returns the transfers that have news.
func (a *answer) settle(tx *sql.Tx) (from []string, err error) {
	if a.err != nil && !errors.Is(a.err, ErrNotMoved) {
		return nil, nil
	}
	// The answer before this one can have changed the places, and another step can have been faster.
	now, err := scanDoubt(tx.QueryRow("DELETE FROM doubts WHERE id = ? RETURNING "+doubtColumns, a.id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if a.doubt = now; a.err == nil {
		return moveTrash(tx, a.move(), item{}, a.ignoreCase, a.others)
	}
	// What was to go to the trash has never left.
	never, err := list(tx, scanTrash, "SELECT "+trashColumns+" FROM trash WHERE id = ?", a.id)
	if err != nil || len(never) == 0 {
		return nil, err
	}
	id, err := takeOff(tx, never[0])
	return []string{id}, err
}

// whereIs returns the place of something that the list had at another one.
func (a answer) whereIs(at wire.Location) wire.Location {
	place := key(at.Path, a.ignoreCase)
	switch {
	case a.err == nil && isIn(place, a.from):
		at.Path = rebase(at.Path, a.source.Path, a.target.Path)
	case errors.Is(a.err, ErrNotMoved) && place == a.to:
		at = a.source
	}
	return at
}

// refuse says why an entry stays because of a doubt.
func (d doubt) refuse(e trashRow) error {
	other := d.source
	if key(e.place, d.ignoreCase) != d.to {
		other = d.target
	}
	return wire.Errorf(wire.CodeChanged, "perhaps not all of %q is in the trash, so nothing was deleted; look for it there and at %q, and put it back or take it off the list",
		shown(e.was()), shown(other))
}
