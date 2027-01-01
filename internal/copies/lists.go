package copies

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"maps"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has what servers have said about folders. An answer is there as it came. A step of ours changes one name of a folder, and the list of that can have a
// million, so it is not written anew: what the name has now is a row of its own, as if somebody had asked for this name alone. See List.

// listKey is the list of a folder, or what was said about one name in it.
type listKey struct {
	at   wire.Location // of the folder
	only string
}

// place returns where the answer leads: the folder, or what has the name in it.
func (k listKey) place() wire.Location {
	if k.only == "" {
		return k.at
	}
	return wire.Location{Connection: k.at.Connection, Path: join(k.at.Path, k.only)}
}

// printOf says whether two records are the same one.
func printOf(record []byte) []byte {
	sum := sha256.Sum256(record)
	return sum[:16]
}

var (
	selectList = "SELECT generation, session, turn, print, n, size, kept FROM lists WHERE connection = ? AND folder = ? AND name = ?"
	// putList has the number of the row after it. What is the same as before needs no new record.
	putList = `INSERT INTO lists VALUES (NULL, ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, 1, ?12, coalesce((SELECT age FROM facts WHERE connection = ?1), 0))
		ON CONFLICT DO UPDATE SET generation = ?4, session = ?5, turn = ?6, began = ?7, print = ?8, size = ?9, kept = ?10, used = ?11, ` + anotherHour("?12") + `, age = excluded.age
		RETURNING n`
	putRecord    = "INSERT OR REPLACE INTO records VALUES (?, ?)"
	deleteList   = "DELETE FROM lists WHERE n = ?"
	deleteRecord = "DELETE FROM records WHERE n = ?"
	selectNames  = "SELECT n, size, kept FROM lists WHERE connection = ?1 AND folder = ?2 AND name > '' AND (generation < ?3 OR generation = ?3 AND (session < ?4 OR turn < ?5))"
	selectFact   = "SELECT generation FROM facts WHERE connection = ?"
	insertFact   = "INSERT INTO facts VALUES (?, ?, 0) ON CONFLICT DO NOTHING"
	// readList returns the list of a folder with all that is known of single names in it, and readName only that of one name.
	readLists = `SELECT l.name, l.generation, l.session, l.turn, l.began, l.print, r.record, coalesce((SELECT f.generation FROM facts f WHERE f.connection = l.connection), 0)
		FROM lists l JOIN records r USING (n) WHERE l.connection = ? AND l.folder = ?`
	readList = readLists + " ORDER BY l.name"
	readName = readLists + " AND l.name = ?"
)

var (
	usualWrites = []string{selectList, putList, putRecord, selectNames, selectFact, insertFact}
	usualReads  = []string{readList, findCopy, openCopy}
)

// Saw stores what a server has said about a folder, or if only is not empty, about this one name in it: an answer without an entry says that the name is not
// there. It is for answers and not for errors, see Forget. The caller promises that
//
//   - began is time.Now of this process, right before the request was sent,
//   - generation is that of the connection in state.db at that moment or before it,
//   - and the listing is the one of the server, before anything in it was hidden, renamed or added.
//
// It returns when the answer is there also after the end of the engine, so call it before a program gets it. It holds no lock of others, and gives up if the disk
// stands still. After an error, what was stored before is not given out any more. An answer that came late, or from before a step of ours that it can have
// missed, is not stored, which is no error.
func (s *Store) Saw(at wire.Location, only string, l wire.Listing, began time.Time, generation int64) error {
	key := listKey{at, only}
	if !s.isPlain(at) || !s.isPlain(key.place()) {
		return nil
	}
	record, err := packListing(at.Path, only, l)
	isStored := false
	if err == nil {
		isStored, err = does(s, func() (bool, error) { return s.saw(key, l, record, began, generation) })
	}
	s.mu.Lock()
	if isStored {
		maps.DeleteFunc(s.unsure, func(other listKey, when time.Time) bool {
			return !began.Before(when) && (other == key || other.at == at && only == "") // a list says it of every name
		})
	} else if err != nil && s.unsure[key].Before(began) {
		s.unsure[key] = began
	}
	s.mu.Unlock()
	if err != nil {
		s.log("a list could not be kept on this computer", err)
		return err
	}
	s.rests()
	return nil
}

func (s *Store) saw(key listKey, l wire.Listing, record []byte, began time.Time, generation int64) (isStored bool, err error) {
	print, turn := printOf(record), s.turn(began)
	err = s.change(func(tx *transaction, is *result) error {
		if s.isPast(key.place(), began) {
			return nil
		}
		at, known := key.at, int64(0)
		isKnown, err := tx.first(selectFact, []any{at.Connection}, &known)
		if err != nil {
			return err
		}
		if !isKnown { // nothing of this connection was here, so nothing can have missed a step
			if _, err := tx.exec(insertFact, at.Connection, generation); err != nil {
				return err
			}
		} else if generation < known {
			if s.touchedSince(at.Connection, generation, known, func(path string) bool { return touchesList(path, key) }) {
				return nil
			}
			generation = known
		}
		var old listRow
		isOld, err := tx.first(selectList, []any{at.Connection, at.Path, key.only}, &old.generation, &old.session, &old.turn, &old.print, &old.n, &old.size, &old.isKept)
		if err != nil {
			return err
		}
		if isOld && (old.generation > generation || old.generation == generation && old.session == s.session && old.turn > turn) {
			return nil // whoever asked later was answered first
		}
		if err := s.putsList(tx, key, old, listRow{generation: generation, session: s.session, turn: turn, print: print}, record, began, is); err != nil {
			return err
		}
		if key.only == "" { // what was known of single names is in this list
			if err := tx.forgetsLists(is, selectNames, at.Connection, at.Path, generation, s.session, turn); err != nil {
				return err
			}
		}
		isStored = true
		return s.shows(tx, key, l)
	})
	return isStored && err == nil, err
}

// listRow is a row of lists.
type listRow struct {
	n, generation, session, turn int64
	print                        []byte
	size                         int64
	isKept                       bool
}

// putsList writes a row in the place of the old one, which is empty if there is none.
func (s *Store) putsList(tx *transaction, key listKey, old, row listRow, record []byte, began time.Time, is *result) error {
	row.size, row.isKept = int64(len(record)+len(key.at.Path)+len(key.only)+perList), s.keepsList(key)
	_, err := tx.first(putList, []any{key.at.Connection, key.at.Path, key.only, row.generation, row.session, row.turn, wall(began), row.print, row.size, row.isKept, s.nextUse(), time.Now().Unix()}, &row.n)
	if err != nil {
		return err
	}
	is.more += row.counts() - old.counts()
	if old.n != 0 && bytes.Equal(old.print, row.print) {
		return nil
	}
	is.wrote += int64(len(record))
	_, err = tx.exec(putRecord, row.n, record)
	return err
}

// perList is what a list takes beside its record, about.
const perList = 200

// counts returns what a list counts for in the limit.
func (r listRow) counts() int64 {
	if r.isKept {
		return 0
	}
	return r.size
}

func (tx *transaction) forgetsList(row listRow, is *result) error {
	rows, err := tx.exec(deleteList, row.n)
	if err != nil {
		return err
	}
	if rows > 0 {
		is.more -= row.counts()
	}
	_, err = tx.exec(deleteRecord, row.n)
	return err
}

// forgetsLists deletes the lists of which a query returns the number, the size and whether they are kept.
func (tx *transaction) forgetsLists(is *result, query string, args ...any) error {
	var all []listRow
	err := tx.each(query, args, func(scan func(...any) error) error {
		var row listRow
		all = append(all, row)
		last := &all[len(all)-1]
		return scan(&last.n, &last.size, &last.isKept)
	})
	if err != nil {
		return err
	}
	for _, row := range all {
		if err := tx.forgetsList(row, is); err != nil {
			return err
		}
	}
	return nil
}

// List returns what the server has last said about a folder, or about one name in it, with everything that steps of ours have changed there since. began is when it
// was asked, by the clock on the wall, for people. generation is the one of the connection in state.db now, and the caller looks at it once more before
// anybody gets the answer. It is false if nothing is here, if the server has said something later that could not be stored, or if a step of ours is missing in it,
// see Follow. That never means that a folder is empty. Who wants to know a name asks for the folder first, and for the name alone if there is no list: a folder
// that nobody may list can answer these.
func (s *Store) List(at wire.Location, only string, generation int64) (l wire.Listing, began time.Time, ok bool) {
	key := listKey{at, only}
	if !s.isPlain(at) || !s.isPlain(key.place()) {
		return l, began, false
	}
	type answer struct {
		l     wire.Listing
		began time.Time
		ok    bool
	}
	is, err := does(s, func() (is answer, err error) {
		is.l, is.began, is.ok, err = s.list(key, generation)
		return is, err
	})
	if err != nil || !is.ok {
		return l, began, false
	}
	return is.l, is.began, true
}

func (s *Store) list(key listKey, generation int64) (l wire.Listing, began time.Time, ok bool, err error) {
	s.mu.Lock()
	unsure := map[string]int64{}
	for other, when := range s.unsure {
		if other.at == key.at && (key.only == "" || other.only == key.only) {
			unsure[other.only] = s.turn(when)
		}
	}
	s.mu.Unlock()
	type part struct {
		listRow
		name   string
		record []byte
	}
	query, args := readList, []any{key.at.Connection, key.at.Path}
	if key.only != "" {
		query, args = readName, append(args, key.only)
	}
	var all []part
	err = s.db.look(func(tx *transaction) error {
		return tx.each(query, args, func(scan func(...any) error) error {
			var p part
			var asked, last int64
			if err := scan(&p.name, &p.generation, &p.session, &p.turn, &asked, &p.print, &p.record, &last); err != nil {
				return err
			}
			if max(last, p.generation) != generation || s.isLeft(listKey{key.at, p.name}.place(), p.session, p.turn) {
				return errStep
			}
			if when, isUnsure := unsure[p.name]; isUnsure && (p.session < s.session || p.turn < when) {
				return errStep
			}
			delete(unsure, p.name)
			if p.name == key.only {
				began = fromWall(asked)
			}
			all = append(all, p)
			return nil
		})
	})
	if err == errStep || err == nil && (len(all) == 0 || all[0].name != key.only || len(unsure) > 0) {
		return l, began, false, nil
	}
	if err != nil {
		return l, began, false, err
	}
	now := map[string][]wire.Entry{}
	for i, p := range all {
		if !bytes.Equal(printOf(p.record), p.print) {
			err = errRecord
		}
		var is wire.Listing
		if err == nil {
			is, err = unpackListing(key.at.Path, p.name, p.record)
		}
		if err != nil {
			s.log("a list that was kept on this computer cannot be read", err)
			return wire.Listing{}, began, false, nil
		}
		if i == 0 {
			l = is
		} else if p.isAfter(all[0].listRow) {
			now[p.name] = is.Entries
		}
	}
	if len(now) > 0 {
		l = withNames(l, now)
	}
	s.isUsed(useKey{list: key})
	return l, began, true, nil
}

// isAfter reports whether an answer knows more than another one.
func (r listRow) isAfter(other listRow) bool {
	return cmp.Or(cmp.Compare(r.generation, other.generation), cmp.Compare(r.session, other.session), cmp.Compare(r.turn, other.turn)) > 0
}

// errStep ends a look at a row that is not the last word.
var errStep = unclear("something has happened since")

// withNames returns the list of a folder in which some names have something else now, or nothing.
func withNames(l wire.Listing, now map[string][]wire.Entry) wire.Listing {
	l.Dead = slices.DeleteFunc(l.Dead, func(name string) bool { _, isOther := now[name]; return isOther })
	old := l.Entries
	l.Entries = make([]wire.Entry, 0, len(old)+len(now))
	for _, e := range old {
		is, isOther := now[e.Name]
		switch {
		case e.Kind == wire.Foreign || !isOther: // the name of something foreign is that of the server, and another one than ours with the same letters
			l.Entries = append(l.Entries, e)
		default:
			l.Entries = append(l.Entries, is...)
			now[e.Name] = nil
		}
	}
	for _, name := range slices.Sorted(maps.Keys(now)) {
		l.Entries = append(l.Entries, now[name]...)
	}
	return l
}
