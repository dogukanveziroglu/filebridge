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
	n              int64  // what was given up later, for the first time, has a higher number
	id             string // that of the Move; in a part, something follows that makes it unique
	step           string // as in upload, or toReplace
	source, target wire.Location
	last           int64 // the highest number of an entry then, and allEntries in a part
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

const doubtColumns = "rowid, id, step, connection, source, target, ignore_case, last"

func scanDoubt(row scanner) (d doubt, err error) {
	err = row.Scan(&d.n, &d.id, &d.step, &d.source.Connection, &d.source.Path, &d.target.Path, &d.ignoreCase, &d.last)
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
// the thing is, it goes with this one. Nor does it if it is inside of one of them, unless that is a part, or if it has
// got to one of them later, because that is certain. But one that came later can hold what has another entry.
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
		if d.source.Connection == e.connection && (e.n <= d.last || d.from != place && d.to != place && d.hasEntry()) &&
			(isIn(d.from, place) != isIn(d.to, place) && !d.isProven() || d.isPart() && (isIn(place, d.from) || isIn(place, d.to))) {
			some = append(some, d)
		}
	}
	return some
}

// hasEntry reports whether a doubt is about something that has an entry of its own: it was to go to the trash, or to come
// back from there.
func (d doubt) hasEntry() bool { return d.step != byMove || isOperation(above(d.source).Path) }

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

// needs reports whether a doubt depends on another one: a part on the whole, and a place on what is known about the
// folders around it.
func (d doubt) needs(other doubt) bool {
	return other.id == d.item() && other.id != d.id || d.isInside(other, true)
}

// connected returns the ids of those for which isNeeded is true, and of those that they need in turn.
func (all doubts) connected(isNeeded func(doubt) bool) map[string]bool {
	ids := map[string]bool{}
	var some doubts
	for i := -1; i < len(some); i++ {
		for _, d := range all {
			if !ids[d.id] && (i < 0 && isNeeded(d) || i >= 0 && some[i].needs(d)) {
				ids[d.id] = true
				some = append(some, d)
			}
		}
	}
	return ids
}

// leaveDoubt writes down that a move was given up without knowing its end. It matters only if something is in
// the trash. kind is that of the item. There can be thousands of these moves one after the other, so nobody goes through
// all doubts for each of them without need.
func leaveDoubt(tx *sql.Tx, u upload, kind string, ignoreCase bool) error {
	// After another try without an answer it keeps its number: nearly always the first one has done it, before everything
	// that was given up since.
	err := exec(tx, sqlf(`INSERT INTO doubts (id, item, step, connection, source, target, ignore_case, last)
		SELECT ?, ?, ?, ?, ?, ?, ?, last FROM (SELECT max(n) AS last FROM trash WHERE connection = ?) WHERE last IS NOT NULL
		ON CONFLICT (id) DO UPDATE SET source = excluded.source, target = excluded.target, ignore_case = excluded.ignore_case, last = excluded.last`,
		u.Item, u.item, u.step, u.Source.Connection, u.Source.Path, u.Target.Path, ignoreCase, u.Source.Connection))
	if err != nil {
		return err
	}
	if !holdsNothing(kind) {
		err = leaveParts(tx, "SELECT "+doubtColumns+" FROM doubts WHERE id = ? OR last = ? ORDER BY rowid", u.Item, int64(allEntries))
	}
	if err != nil || u.step == toTrash { // which has an entry
		return err
	}
	return dropDoubts(tx, u.places())
}

// toReplace is the step of a doubt about the old version of a file whose name a copy was to get. Such a file goes to
// its place in the trash with Files.Replace, and by now the new version can have the old place.
const toReplace = "replace"

// doubtOld returns the changes if nobody knows whether some old versions have got to their places in the trash.
func doubtOld(which string, args ...any) []statement {
	return []statement{
		sqlf(`INSERT OR REPLACE INTO doubts (id, item, step, connection, source, target, ignore_case, last)
			SELECT id, item, ?, connection, path, place, 1, n FROM trash WHERE `+which, append([]any{toReplace}, args...)...),
		sqlf("UPDATE trash SET upload = 0 WHERE "+which, args...),
	}
}

// leaveParts writes down the parts of the whole things that a query finds, see doubt. It has to find the parts of all
// others too.
func leaveParts(tx *sql.Tx, query string, args ...any) error {
	all, err := list(tx, scanDoubt, query, args...)
	for i := 0; err == nil && i < len(all); i++ {
		if d := all[i]; !d.isPart() && d.step != toReplace { // a file has none, and by now a folder can have its old name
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
	for _, path := range all.partsIn(d.source, d.ignoreCase) { // what is perhaps there because of another move
		parts[path] = true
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

// partsIn returns the places in a folder at which a part can be.
func (all doubts) partsIn(at wire.Location, ignoreCase bool) (paths []string) {
	around := key(at.Path, ignoreCase)
	for _, d := range all {
		for _, place := range []wire.Location{d.source, d.target} {
			if d.isPart() && place.Connection == at.Connection && isIn(key(place.Path, ignoreCase), around) {
				paths = append(paths, place.Path)
			}
		}
	}
	return paths
}

// dropDoubts removes those on which no entry depends any more. It has to come after every change that takes entries off
// the list or ends a doubt, with the places of these. Everything else was needed before, and still is.
func dropDoubts(tx *sql.Tx, changed places) error {
	all, err := findDoubts(tx)
	if err != nil || len(all) == 0 {
		return err
	}
	near := all.connected(func(d doubt) bool {
		_, isSource := changed.meet(d.source)
		_, isTarget := changed.meet(d.target)
		return isSource || isTarget
	})
	needed := all.connected(func(d doubt) bool {
		if err != nil || !near[d.id] {
			return false
		}
		isNeeded := slices.ContainsFunc(all, func(other doubt) bool { return !near[other.id] && other.needs(d) })
		if !isNeeded {
			isNeeded, err = d.hasEntries(tx)
		}
		return isNeeded
	})
	for id := range near {
		if err == nil && !needed[id] {
			err = exec(tx, sqlf("DELETE FROM doubts WHERE id = ?", id))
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
			some, err = list(tx, scanPlace, "SELECT "+placeColumns+" FROM trash WHERE connection = ? AND place_key = ?", around.Connection, key(around.Path, true))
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

// goesWith reports whether a part is where the thing of a move is, at both of its places. If one of them has got another
// place since, it is asked for by itself.
func (d doubt) goesWith(u upload) bool {
	return d.isPart() && d.item() == u.Item && within(d.source.Path, u.Source.Path, true) &&
		key(rebase(d.source.Path, u.Source.Path, u.Target.Path), true) == d.folded[1]
}

// endDoubts removes some doubts, and adds their places to those for dropDoubts.
func endDoubts(tx *sql.Tx, changed *places, which string, args ...any) error {
	some, err := list(tx, scanDoubt, "DELETE FROM doubts WHERE "+which+" RETURNING "+doubtColumns, args...)
	for i := 0; err == nil && i < len(some); i++ {
		changed.add(some[i].source)
		changed.add(some[i].target)
		if some[i].isPart() { // the whole can have other places by now, and be there only for this
			var whole doubts
			whole, err = list(tx, scanDoubt, "SELECT "+doubtColumns+" FROM doubts WHERE id = ?", some[i].item())
			some = append(some, whole...)
		}
	}
	return err
}

// hasStayed ends the doubts about a move that has certainly not happened. If that is only known about a part, it says
// nothing about the whole.
func hasStayed(tx *sql.Tx, u upload, changed *places) error {
	all, err := list(tx, scanDoubt, "SELECT "+doubtColumns+" FROM doubts WHERE id = ? OR id > ? AND id < ?", u.Item, u.Item+"/", u.Item+"0") // which comes after the slash
	for _, d := range all {
		if err == nil && (d.goesWith(u) || !d.isPart() && u.last != allEntries) {
			err = endDoubts(tx, changed, "id = ?", d.id)
		}
	}
	return err
}

// followDoubts changes the places of the doubts after something has got a new place, like moveTrash. Those that end with
// that add their places to changed.
func followDoubts(tx *sql.Tx, u upload, goesAlong func(path string) bool, changed *places) error {
	all, err := findDoubts(tx)
	for _, d := range all {
		now := d.follow(u, goesAlong)
		switch {
		case err != nil:
			return err
		case now.isOver():
			err = endDoubts(tx, changed, "id = ?", d.id)
		case now != d:
			err = exec(tx, sqlf("UPDATE doubts SET source = ?, target = ? WHERE id = ?", now.source.Path, now.target.Path, d.id))
		}
	}
	return err
}

// isProven reports whether something was certainly deleted, because a later move has taken it out of the trash. Then only
// that is open which was perhaps in it.
func (d doubt) isProven() bool {
	return d.step == toTrash && !d.isPart() && !isOperation(above(d.target).Path)
}

// follow returns the doubt with the places that it has after something has got a new place. If that is found out only
// later, something else can be at the old place by then. So a folder of an operation there says whether it has gone along,
// also with the other place in the same folder. Without one, a doubt that is newer than that about the move is about what
// was there later.
func (d doubt) follow(u upload, goesAlong func(path string) bool) doubt {
	if d.source.Connection != u.Source.Connection {
		return d
	}
	places := [2]string{d.source.Path, d.target.Path}
	goes, isKnown := [2]bool{goesAlong(places[0]), goesAlong(places[1])}, [2]bool{}
	if !goes[0] && !goes[1] { // as nearly always, and there can be thousands
		return d
	}
	for i, path := range places {
		isKnown[i] = u.last == 0 || within(path, u.Source.Path, d.ignoreCase) && operationOn(path, strings.Count(u.Source.Path, "/")) != ""
	}
	for i, path := range places {
		switch other := 1 - i; {
		case !goes[i], !isKnown[i] && isKnown[other] && !goes[other], !isKnown[i] && !isKnown[other] && d.n > u.doubt:
			continue
		}
		places[i] = rebase(path, u.Source.Path, u.Target.Path)
	}
	if d.step == toReplace && d.target.Path == u.Source.Path && places[1] != d.target.Path {
		places[0] = places[1] // so the old version was at its place in the trash, see isOver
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
	// isMissing says, with errApart, that there is nothing at either of them.
	isMissing bool
}

// errApart means that both places are in the trash by now. Whatever is at each of them belongs to an entry of its own,
// so nobody can be wrong about that.
var errApart = errors.New("both places are in the trash")

func (d doubt) isApart() bool {
	return !d.isPart() && isInTrash(d.source.Path) && isInTrash(d.target.Path)
}

// errUnseen is the answer about an old version if the server shows nothing at its place in the trash, but does not show
// every link either.
var errUnseen = errors.New("the server shows nothing at its place in the trash")

// aboutOld says what an answer of Move means for the old version of a file. Its place in the trash is in a folder with a
// random name, so that proves the disk, and nothing else can be there. What has the old name says nothing: the new
// version should have it, and by now it can be anything.
func (s *Service) aboutOld(r *run, d doubt, err error) error {
	switch {
	case errors.Is(err, ErrPartly), errors.Is(err, ErrExists):
		return nil
	case errors.Is(err, ErrNotMoved):
		rules, rulesErr := s.rules(s.ctx, r, d.source.Connection)
		if rulesErr != nil {
			return rulesErr
		}
		if rules.HidesLinks {
			return errUnseen
		}
	}
	return err
}

// isClear is false if the server has not said where the thing is. The next try can get another answer.
func (a answer) isClear() bool {
	return slices.ContainsFunc([]error{nil, ErrNotMoved, ErrPartly, ErrExists, ErrNotShown, errApart, errUnseen}, func(known error) bool { return errors.Is(a.err, known) })
}

// askAbout finds out how some moves have ended. They have to be in the order in which they were given up. As long as
// there is a next try, it is an error if the server does not say so.
//
// Where a thing is turns out only after it is known where the folder around it is, or where a later move has brought it.
// So these come first, and as long as nobody knows about them, nobody is asked about the thing. The answers have to be
// settled in their order. But if each of them waits for another one, such as after two folders were to go into each other,
// a part is asked for all the same: whatever is around it, its name is right.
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
			i = slices.IndexFunc(open, doubt.isPart)
		}
		if i < 0 {
			return answers, nil
		}
		d := open[i]
		open = slices.Delete(open, i, i+1)
		a := answer{doubt: d}
		if !d.isProven() {
			a.err = s.askTried(r, item{}, d.move())
		}
		if errors.Is(a.err, ErrNotMoved) && d.step != byMove && !d.isPart() {
			// Without its disk, nothing is in the trash either, and the disk below can have something with the old name.
			if _, err := s.folder(s.ctx, r, above(d.target)); err != nil {
				a.err = err
			}
		}
		switch {
		case d.isProven():
		case d.step == toReplace:
			a.err = s.aboutOld(r, d, a.err)
		case a.err == nil && operationOn(d.target.Path, 0) == "": // its name is random, and proves the disk
			a.err = s.proveMove(r, item{}, d.move())
		case !d.isApart() && (errors.Is(a.err, ErrPartly) || errors.Is(a.err, ErrExists)) && s.isWholeInTrash(r, d, a.err):
			a.err = ErrNotMoved
		case !d.isApart():
		case errors.Is(a.err, ErrPartly), errors.Is(a.err, ErrExists):
			a.err = errApart
		case a.err != nil && !errors.Is(a.err, ErrNotMoved) && !saysNothing(a.err):
			a.isMissing, a.err = s.isEmpty(r, d, a.err)
		}
		if a.err == nil && d.step != toReplace {
			a.others, a.err = s.namesakes(r, d.move(), item{}, d.ignoreCase)
		}
		if saysNothing(a.err) || !isLast && !a.isClear() {
			return nil, a.err
		}
		answers = append(answers, a)
		switch {
		case a.err == nil && d.step == toReplace: // nothing goes with it, because what has the old name now is something else
		case a.err == nil:
			for i := range open {
				open[i] = open[i].follow(d.move(), goesAlong(d.move(), d.ignoreCase, a.others))
			}
			unknown = slices.DeleteFunc(unknown, func(other doubt) bool {
				now := other.follow(d.move(), goesAlong(d.move(), d.ignoreCase, a.others))
				if now != other { // this move had taken it away, so the look at its old place has said nothing
					open = append(open, now)
				}
				return now != other
			})
			open = slices.DeleteFunc(open, doubt.isOver)
		case errors.Is(a.err, ErrNotMoved): // nor has anything in it
			open = slices.DeleteFunc(open, func(part doubt) bool { return part.goesWith(d.move()) })
		case !a.settles():
			unknown = append(unknown, d)
		}
	}
}

// isEmpty looks at both places of a doubt that are in the trash. If there is nothing, and the folder of the operation
// proves the disk, the answer is errApart, and otherwise the error that there was before.
func (s *Service) isEmpty(r *run, d doubt, before error) (bool, error) {
	own := d.target
	if d.step != toTrash {
		own = d.source // it was to come back from there
	}
	for _, at := range []wire.Location{d.source, d.target} {
		if _, err := s.lookAt(s.ctx, r, at); saysNothing(err) {
			return false, err
		} else if !isMissing(err) {
			return false, before
		}
	}
	if _, err := s.folder(s.ctx, r, above(own)); saysNothing(err) {
		return false, err
	} else if err != nil {
		return false, before
	}
	return true, errApart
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

// settleAll writes down some answers, and returns the transfers that have news. If the server can have been asked in the
// middle of a move, it does nothing, and moved is the first answer around whose places that is.
func settleAll(tx *sql.Tx, answers []answer) (from []string, moved *doubt, err error) {
	if moved, err = areMoved(tx, answers); err != nil || moved != nil || len(answers) == 0 {
		return nil, moved, err
	}
	var changed places
	for i := range answers {
		some, err := answers[i].settle(tx, &changed)
		if err != nil {
			return nil, nil, err
		}
		from = append(from, some...)
	}
	return from, nil, dropDoubts(tx, changed)
}

// errBusy is for the first of them.
func (d doubt) errBusy() error {
	return wire.Errorf(wire.CodeInUse, "another transfer is just moving something around %q or %q, so nobody can say what is there", shown(d.source), shown(d.target))
}

// isWholeInTrash is for something that was to come back from the trash, and of which there is something at both places. It
// reports whether that is a file, and still in the trash as the list has it, and whether it can go without a loss: after
// ErrExists, what has the old name is somebody else's. After ErrPartly, it can be a part of the file, with which the server
// has stopped, and the user could take that for the whole. So it has to have the same size and time.
func (s *Service) isWholeInTrash(r *run, d doubt, answer error) bool {
	if d.step != byMove || !isInTrash(d.source.Path) {
		return false
	}
	var e trashRow
	err := s.read(r, func(tx *sql.Tx) (err error) {
		e, err = scanTrash(tx.QueryRow("SELECT "+trashColumns+" FROM trash WHERE connection = ? AND place_key = ? AND place = ?", d.source.Connection, key(d.source.Path, true), d.source.Path))
		return err
	})
	if err != nil {
		return false
	}
	u := upload{Upload: Upload{Source: d.source, Seen: entry(e.place, e.size, e.mtime)}}
	hasAll := func(at wire.Location) bool {
		found, err := s.lookAt(s.ctx, r, at)
		return err == nil && u.isSame(found, item{kind: file})
	}
	return hasAll(d.source) && (errors.Is(answer, ErrExists) || hasAll(d.target))
}

func (d doubt) move() upload {
	return upload{step: d.step, last: d.last, doubt: d.n, Upload: Upload{Item: d.item(), Source: d.source, Target: d.target}}
}

// settle writes down where the thing is, and returns the transfers that have news.
func (a *answer) settle(tx *sql.Tx, changed *places) (from []string, err error) {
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
	if err := endDoubts(tx, changed, "id = ?", a.id); err != nil {
		return nil, err
	}
	switch {
	case a.err == nil && a.step == toReplace: // it has an entry with that place already, and what has the old name now is something else
		return nil, nil
	case a.err == nil:
		return moveTrash(tx, a.move(), item{}, a.ignoreCase, a.others, changed)
	case errors.Is(a.err, errApart):
		if a.isMissing { // the entry of the other place, if there is one, was certain before
			reason := wire.Errorf(wire.CodePathNotFound, "nothing can be seen at its place in the trash; another program can have taken it away, or it has never got there")
			err = exec(tx, sqlf("UPDATE trash SET problem = "+theProblem("?")+" WHERE connection = ? AND place IN (?, ?) AND n <= ?",
				packReason(&wire.ErrorPayload{Code: reason.Code, Message: reason.Message}), a.source.Connection, a.source.Path, a.target.Path, a.last))
		}
		return nil, err
	}
	if err := hasStayed(tx, a.move(), changed); err != nil {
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
	case a.step == toReplace: // see thing.find
	case a.err == nil && isIn(place, a.from):
		at.Path = rebase(at.Path, a.source.Path, a.target.Path)
	case errors.Is(a.err, ErrNotMoved) && place == a.to:
		at = a.source
	}
	return at
}

// oldAt reports whether an answer about an old version is this one, and about this place in the trash.
func (a answer) oldAt(at wire.Location, err error) bool {
	return a.step == toReplace && errors.Is(a.err, err) && a.target.Connection == at.Connection && key(at.Path, a.ignoreCase) == a.to
}

// refuse says why an entry stays because of a doubt.
func (d doubt) refuse(e trashRow) error {
	other, place := d.source, key(e.place, d.ignoreCase)
	if isIn(place, d.from) || isIn(d.from, place) {
		other = d.target
	}
	if d.step == byMove && e.kind == file && key(e.place, d.ignoreCase) == d.from {
		return wire.Errorf(wire.CodeChanged, "what is at %q can be only a part of %q, and the whole file may be only in the trash, so nothing was deleted; look at both, and put it back once more or take it off the list",
			shown(other), shown(e.was()))
	}
	return wire.Errorf(wire.CodeChanged, "perhaps not all of %q is in the trash, so nothing was deleted; look for it there and at %q, and put it back or take it off the list",
		shown(e.was()), shown(other))
}
