package queue

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// doubt is a move that was given up although nobody knows how it has ended. The thing can be at its old
// place, at its new one, or in part at both, and what is around it can be without a part. As long as that is so,
// none of these is deleted for good.
//
// If the thing is a folder, what is in a trash inside of it has perhaps gone along. By the time that somebody
// finds out, each of the two places can have another folder, or can be a part of one that was moved or deleted. So
// each folder of an operation in there has a doubt of its own, see isPart. Its name is random, so wherever it is,
// it is the right one with all its things.
//
// Two things can find out: the next try of the move, and an erase of an entry that somebody has chosen
// by itself. A doubt also goes with the last entry that depends on it.
type doubt struct {
	id             string // that of the Move; in a part, something follows that makes it unique
	step           string // as in upload
	source, target wire.Location
	last           int64 // the highest number of an entry that it can be about, and allEntries in a part
	ignoreCase     bool
	from, to       string    // the paths of both places, in the form in which they are compared
	folded         [2]string // the same without case, to compare them with those of other doubts
}

// allEntries is for a part, because every folder is without something if the part is not in there.
const allEntries = math.MaxInt64

// isPart reports whether a doubt is about a folder of an operation that was inside of what was moved.
func (d doubt) isPart() bool { return d.last == allEntries }

// item is that of the Move that has caused the doubt.
func (d doubt) item() string {
	id, _, _ := strings.Cut(d.id, "/")
	return id
}

// doubts are all of them at some time. There are hardly ever any.
type doubts []doubt

const doubtColumns = "id, step, connection, source, target, ignore_case, last"

func scanDoubt(row scanner) (d doubt, err error) {
	err = row.Scan(&d.id, &d.step, &d.source.Connection, &d.source.Path, &d.target.Path, &d.ignoreCase, &d.last)
	d.target.Connection = d.source.Connection
	return d.at(d.source.Path, d.target.Path), err
}

// at returns the same doubt about other places.
func (d doubt) at(source, target string) doubt {
	d.source.Path, d.target.Path = source, target
	d.from, d.to = key(source, d.ignoreCase), key(target, d.ignoreCase)
	d.folded = [2]string{key(source, true), key(target, true)}
	return d
}

func findDoubts(tx *sql.Tx) (doubts, error) {
	return list(tx, scanDoubt, "SELECT "+doubtColumns+" FROM doubts ORDER BY rowid")
}

// about returns those that an entry depends on. If both places are inside of it, it does not: wherever
// the thing is, it goes with this one. Nor does it if it is inside of one of them, unless that is a part.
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
			(isIn(d.from, place) != isIn(d.to, place) || d.isPart() && (isIn(place, d.from) || isIn(place, d.to))) {
			some = append(some, d)
		}
	}
	return some
}

// isInside reports whether a place of one doubt is inside of a place of another move, so that nobody knows where it is
// itself. With orSame, the two can also be the same.
func (d doubt) isInside(other doubt, orSame bool) bool {
	if d.source.Connection != other.source.Connection || d.item() == other.item() {
		return false
	}
	for _, place := range d.folded {
		for _, around := range other.folded {
			if isIn(place, around) && (orSame || place != around) {
				return true
			}
		}
	}
	return false
}

// wentOn reports whether another move has begun where this one was to end.
func (d doubt) wentOn(other doubt) bool {
	return !d.isPart() && d.source.Connection == other.source.Connection && d.item() != other.item() && d.folded[1] == other.folded[0]
}

// hasPlaceIn reports whether one of the two places is in a folder, or is the same.
func (d doubt) hasPlaceIn(at wire.Location) bool {
	around := key(at.Path, d.ignoreCase)
	return d.source.Connection == at.Connection && (isIn(d.from, around) || isIn(d.to, around))
}

// connected returns the ids of those for which isNeeded is true, and of those that they depend on in turn: a part on
// the whole, and a place on what is known about the folders around it.
func (all doubts) connected(isNeeded func(doubt) bool) map[string]bool {
	ids := map[string]bool{}
	var some doubts
	for i := -1; i < len(some); i++ {
		for _, d := range all {
			if !ids[d.id] && (i < 0 && isNeeded(d) || i >= 0 && (d.id == some[i].item() || some[i].isInside(d, true))) {
				ids[d.id] = true
				some = append(some, d)
			}
		}
	}
	return ids
}

// leaveDoubt writes down that a move was given up without knowing its end. It matters only if something is in
// the trash.
func leaveDoubt(tx *sql.Tx, u upload, ignoreCase bool) error {
	err := exec(tx, sqlf(`INSERT OR REPLACE INTO doubts (id, item, step, connection, source, target, ignore_case, last)
		SELECT ?, ?, ?, ?, ?, ?, ?, last FROM (SELECT max(n) AS last FROM trash WHERE connection = ?) WHERE last IS NOT NULL`,
		u.Item, u.item, u.step, u.Source.Connection, u.Source.Path, u.Target.Path, ignoreCase, u.Source.Connection))
	if err != nil {
		return err
	}
	if err := leaveParts(tx, func(d doubt) bool { return d.id == u.Item }); err != nil {
		return err
	}
	return dropDoubts(tx, nil)
}

// leaveParts writes down the parts of some doubts, see doubt.
func leaveParts(tx *sql.Tx, which func(d doubt) bool) error {
	all, err := findDoubts(tx)
	for i := 0; err == nil && i < len(all); i++ {
		if d := all[i]; !d.isPart() && which(d) {
			err = d.leaveParts(tx, all)
		}
	}
	return err
}

func (d doubt) leaveParts(tx *sql.Tx, all doubts) error {
	rows, err := inTrashOf(tx, d.source)
	if err != nil {
		return err
	}
	parts := map[string]bool{}
	for _, e := range rows {
		if e.n <= d.last && isIn(key(e.place, d.ignoreCase), d.from) {
			parts[operationOn(e.place, strings.Count(d.source.Path, "/"))] = true
		}
	}
	for _, other := range all { // what is perhaps there because of another move
		for _, at := range []wire.Location{other.source, other.target} {
			if other.isPart() && at.Connection == d.source.Connection && isIn(key(at.Path, d.ignoreCase), d.from) {
				parts[at.Path] = true
			}
		}
	}
	delete(parts, "") // the entry that was to come back
	for path := range parts {
		target := rebase(path, d.source.Path, d.target.Path)
		if slices.ContainsFunc(all, func(other doubt) bool {
			return other.isPart() && other.source == wire.Location{Connection: d.source.Connection, Path: path} && other.target.Path == target
		}) {
			continue
		}
		step := d.step
		if !isIn(key(trashOwner(path), d.ignoreCase), d.from) {
			step = toTrash // only the trash was moved, so its things go back to where they were
		}
		if err := exec(tx, sqlf("INSERT INTO doubts (id, item, step, connection, source, target, ignore_case, last) VALUES (?, 0, ?, ?, ?, ?, ?, ?)",
			d.id+"/"+rand.Text(), step, d.source.Connection, path, target, d.ignoreCase, int64(allEntries))); err != nil {
			return err
		}
	}
	return nil
}

// dropDoubts removes those on which no entry depends any more, and those about a whole thing for which isOver is true. It
// has to come after every change that takes entries off the list.
func dropDoubts(tx *sql.Tx, isOver func(doubt) bool) error {
	all, err := findDoubts(tx)
	if err != nil || len(all) == 0 {
		return err
	}
	open := slices.DeleteFunc(slices.Clone(all), func(d doubt) bool { return isOver != nil && !d.isPart() && isOver(d) })
	ids := open.connected(func(d doubt) bool {
		isNeeded := false
		if err == nil {
			isNeeded, err = d.hasEntries(tx)
		}
		return isNeeded
	})
	for _, d := range all {
		if err == nil && !ids[d.id] {
			err = exec(tx, sqlf("DELETE FROM doubts WHERE id = ?", d.id))
		}
	}
	return err
}

// hasEntries reports whether an entry depends on a doubt. The folders around a part do so only because of what can be
// in it.
func (d doubt) hasEntries(tx *sql.Tx) (bool, error) {
	for _, at := range []wire.Location{d.source, d.target} {
		rows, err := inTrashOf(tx, at)
		for around := above(at); err == nil && !d.isPart() && around.Path != ""; around = above(around) {
			var some []trashRow
			some, err = list(tx, scanPlace, "SELECT n, path, place FROM trash WHERE connection = ? AND place_key = ?", around.Connection, key(around.Path, true))
			rows = append(rows, some...)
		}
		if err != nil {
			return false, err
		}
		for _, e := range rows {
			if e.connection = at.Connection; (doubts{d}).about(e) != nil {
				return true, nil
			}
		}
	}
	return false, nil
}

// isInDoubt reports whether the places of a move are themselves inside of something of which nobody knows where it is.
func isInDoubt(tx *sql.Tx, u upload) (bool, error) {
	all, err := findDoubts(tx)
	d := doubt{id: u.Item, source: u.Source, target: u.Target}.at(u.Source.Path, u.Target.Path)
	return slices.ContainsFunc(all, func(other doubt) bool { return d.isInside(other, false) }), err
}

// goesWith reports whether a doubt is about something that is where the thing of a move is, at both of its places. If one
// of them has got another place since, it is asked for by itself.
func (d doubt) goesWith(u upload) bool {
	return d.isPart() && d.item() == u.Item && within(d.source.Path, u.Source.Path, true) &&
		key(rebase(d.source.Path, u.Source.Path, u.Target.Path), true) == d.folded[1]
}

// hasStayed removes the doubts about a move that has certainly not happened.
func hasStayed(tx *sql.Tx, u upload) error {
	all, err := findDoubts(tx)
	for _, d := range all {
		if err == nil && (d.id == u.Item || d.goesWith(u)) {
			err = exec(tx, sqlf("DELETE FROM doubts WHERE id = ?", d.id))
		}
	}
	return err
}

// followDoubts changes the places of the doubts after something has got a new place, like moveTrash.
func followDoubts(tx *sql.Tx, u upload, goesAlong func(path string) bool) error {
	all, err := findDoubts(tx)
	for _, d := range all {
		now := d.follow(u, goesAlong)
		change := sqlf("UPDATE doubts SET source = ?, target = ? WHERE id = ?", now.source.Path, now.target.Path, d.id)
		switch {
		case now == d:
			continue
		case now.isOver():
			change = sqlf("DELETE FROM doubts WHERE id = ?", d.id)
		}
		if err := exec(tx, change); err != nil {
			return err
		}
	}
	return err
}

// follow returns the doubt with the places that it has after something has got a new place. If it is not older than the
// move, it is about what was there later, unless that is in a folder of an operation that has gone along.
func (d doubt) follow(u upload, goesAlong func(path string) bool) doubt {
	places := [2]string{d.source.Path, d.target.Path}
	isLater := u.last != 0 && !d.isPart() && d.last >= u.last
	for i, path := range places {
		if d.source.Connection == u.Source.Connection && goesAlong(path) {
			places[i] = rebase(path, u.Source.Path, u.Target.Path)
			isLater = isLater && operationOn(path, strings.Count(u.Source.Path, "/")) == ""
		}
	}
	if isLater {
		return d
	}
	return d.at(places[0], places[1])
}

// isOver reports whether both places are the same by now. Whatever the move has done, the thing is there.
func (d doubt) isOver() bool { return d.source == d.target }

// answer is what a server has said about a doubt. The error is nil if the thing is at its new place, and
// ErrNotMoved if it is at its old one. With every other error but errApart, the doubt stays.
type answer struct {
	doubt
	err    error
	others map[string]bool // see namesakes
}

// errApart means that both places are in the trash by now. Whatever is at each of them belongs to an entry of its own,
// so nobody can be wrong about that.
var errApart = errors.New("both places are in the trash")

func (d doubt) isApart() bool {
	return !d.isPart() && isInTrash(d.source.Path) && isInTrash(d.target.Path)
}

// isClear is false if the server has not said where the thing is. The next try can get another answer.
func (a answer) isClear() bool {
	return slices.ContainsFunc([]error{nil, ErrNotMoved, ErrPartly, ErrExists, ErrNotShown, errApart}, func(known error) bool { return errors.Is(a.err, known) })
}

// askAbout finds out how some moves have ended. They have to be in the order in which they were given up. As long as
// there is a next try, it is an error if the server does not say so.
//
// Where a thing is turns out only after it is known where the folder around it is, or where a later move has brought it.
// So these come first, and as long as nobody knows about them, nobody is asked about the thing. The answers have to be
// settled in their order.
func (s *Service) askAbout(ctx context.Context, r *run, all doubts, isLast bool) (answers []answer, err error) {
	open, unknown := slices.Clone(all), doubts(nil)
	order := map[string]int{}
	for i, d := range all {
		order[d.id] = i
	}
	for {
		if ctx.Err() != nil {
			return nil, errInterrupted
		}
		i := slices.IndexFunc(open, func(d doubt) bool {
			isAround := func(other doubt) bool {
				return d.isInside(other, false) || order[other.id] > order[d.id] && d.wentOn(other)
			}
			return !slices.ContainsFunc(open, isAround) && !slices.ContainsFunc(unknown, isAround)
		})
		if i < 0 {
			return answers, nil
		}
		d := open[i]
		open = slices.Delete(open, i, i+1)
		a := answer{doubt: d, err: s.askMove(r, item{}, d.move(), true, true)}
		switch {
		case saysNothing(a.err) || !isLast && !a.isClear():
			return nil, a.err
		case d.isApart() && a.err != nil && !errors.Is(a.err, ErrNotMoved):
			a.err = errApart
		case a.err == nil && operationOn(d.target.Path, 0) == "": // its name is random, and proves the disk
			a.err = s.proveMove(r, item{}, d.move())
		}
		if a.err == nil {
			a.others, a.err = s.namesakes(r, d.move(), item{}, d.ignoreCase)
		}
		if saysNothing(a.err) || !isLast && !a.isClear() {
			return nil, a.err
		}
		answers = append(answers, a)
		switch {
		case a.err == nil:
			for i := range open {
				open[i] = open[i].follow(d.move(), goesAlong(d.move(), d.ignoreCase, a.others))
			}
			open = slices.DeleteFunc(open, doubt.isOver)
		case errors.Is(a.err, ErrNotMoved): // nor has anything in it
			open = slices.DeleteFunc(open, func(part doubt) bool { return part.goesWith(d.move()) })
		case !a.settles():
			unknown = append(unknown, d)
		}
	}
}

// settles reports whether an answer ends the doubt.
func (a answer) settles() bool {
	return a.err == nil || errors.Is(a.err, ErrNotMoved) || errors.Is(a.err, errApart)
}

// areMoved returns the first answer around whose places a transfer is just moving something, or nil if there is none. The
// server can have been asked in the middle of that.
func areMoved(tx *sql.Tx, answers []answer) (*doubt, error) {
	if len(answers) == 0 {
		return nil, nil
	}
	moves, err := list(tx, scanUpload, "SELECT "+uploadColumns+" FROM uploads WHERE step IN (?, ?)", byMove, toTrash)
	for _, u := range moves {
		for _, at := range []wire.Location{u.Source, u.Target} {
			for _, a := range answers {
				if a.hasPlaceIn(at) {
					return &a.doubt, err
				}
			}
		}
	}
	return nil, err
}

func (d doubt) move() upload {
	return upload{step: d.step, last: d.last, Upload: Upload{Item: d.item(), Source: d.source, Target: d.target}}
}

// settle writes down where the thing is, and returns the transfers that have news.
func (a *answer) settle(tx *sql.Tx) (from []string, err error) {
	if !a.settles() {
		return nil, nil
	}
	// Another step can have been faster, or something has got another place since. Then the answer says nothing.
	now, err := scanDoubt(tx.QueryRow("SELECT "+doubtColumns+" FROM doubts WHERE id = ?", a.id))
	if errors.Is(err, sql.ErrNoRows) || err == nil && now != a.doubt {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := exec(tx, sqlf("DELETE FROM doubts WHERE id = ?", a.id)); err != nil {
		return nil, err
	}
	switch {
	case a.err == nil:
		return moveTrash(tx, a.move(), item{}, a.ignoreCase, a.others)
	case errors.Is(a.err, errApart):
		return nil, nil
	}
	if err := hasStayed(tx, a.move()); err != nil {
		return nil, err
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
	other, place := d.source, key(e.place, d.ignoreCase)
	if isIn(place, d.from) || isIn(d.from, place) {
		other = d.target
	}
	return wire.Errorf(wire.CodeChanged, "perhaps not all of %q is in the trash, so nothing was deleted; look for it there and at %q, and put it back or take it off the list",
		shown(e.was()), shown(other))
}
