package copies

import (
	"maps"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about what changes at the servers through us. state.db counts these steps for each connection, and writes down which places each one has changed. The
// store has to follow in that order, and until it has done so, nobody gets anything that a step can have changed: the news of the queue come twice, and late, and say
// nothing about the order. See docs/design/offline.md, section 4.

// Step is what one step of ours has changed at a connection, by paths, as it was written down in the transaction that has ended it. Everything in it was so when the
// generation had this number. Within a step, Moved comes first and Touched last. The paths are written as the lists of the server have them, also if it ignores case:
// with another spelling, the old name would stay in the list of its folder. If nobody knows how the server writes a name, leave the step out. Then it is a gap.
type Step struct {
	Generation int64
	// Moved are things that have another place now, with all that is in them. Came has each of them under its new path, or the list of its new folder is forgotten.
	Moved []Move
	// Gone are places where nothing is any more, and nothing below. What is replaced or moved away is not among them. The caller has made sure that the
	// server has the last version in its trash, or that nobody wants it: the copies go too, but for those that a person keeps, which are set aside.
	Gone []string
	// Came is what the server has shown at a place after the step. Of a folder that was not moved, nobody knows what is in it.
	Came map[string]wire.Entry
	// Same are those of Came at which only the time or the rights are others, and the content is the one from before, as after touch.
	Same []string
	// Touched are places where something is or was of which nobody has written down what. It costs the list of their folder, so Gone and Came are better. What is
	// in both, such as what a person has put there, can be another file with the same size and time: its copies are not firm any more.
	Touched []string
}

// Move is one of Step.Moved.
type Move struct{ From, To string }

// mostSteps is how many steps of a connection the store remembers, for answers that were on their way meanwhile.
const mostSteps = 1000

// paths returns all places of a step.
func (s Step) paths() []string {
	all := slices.Concat(s.Gone, s.Touched, slices.Collect(maps.Keys(s.Came)))
	for _, m := range s.Moved {
		all = append(all, m.From, m.To)
	}
	return all
}

// touchesList reports whether a step at a path can have changed a list, or what was said about one name.
func touchesList(path string, key listKey) bool {
	if isIn(key.place().Path, path) {
		return true
	}
	folder, _ := split(path)
	return key.only == "" && folder == key.at.Path
}

// touchedSince reports whether one of the steps after a generation is at a path of which touches says yes, or whether nobody can say that.
func (s *Store) touchedSince(connection string, from, to int64, touches func(path string) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := s.steps[connection]
	first, isKnown := slices.BinarySearchFunc(all, from+1, func(step Step, n int64) int { return int(step.Generation - n) })
	if !isKnown {
		return true
	}
	for _, step := range all[first:] {
		if step.Generation > to {
			break
		}
		if from++; step.Generation != from || slices.ContainsFunc(step.paths(), touches) {
			return true
		}
	}
	return from < to
}

// Generation returns the last step of a connection that is in the store. It is false if the store knows nothing of the connection.
func (s *Store) Generation(connection string) (generation int64, isKnown bool, err error) {
	type answer struct {
		generation int64
		isKnown    bool
	}
	is, err := does(s, func() (is answer, err error) {
		err = s.db.look(func(tx *transaction) (err error) {
			is.isKnown, err = tx.first(selectFact, []any{connection}, &is.generation)
			return err
		})
		return is, err
	})
	return is.generation, is.isKnown, err
}

// Follow brings what is stored of a connection to its generation in state.db. Steps are those that are still written down there, also more than are needed. Whoever
// wires the store calls it at the start and after each step, for each connection of which something can be kept; until then List and Find have nothing for the
// new generation. If steps are missing in between, all lists of the connection go, and its copies wait until a list has shown them again. So it is if state.db has an
// older generation than the store: then that was damaged, or is a backup, and nobody knows which steps were taken back. After an error nothing has changed: call
// it once more with the same steps.
func (s *Store) Follow(connection string, generation int64, steps []Step) error {
	steps = slices.SortedFunc(slices.Values(steps), func(a, b Step) int { return int(a.Generation - b.Generation) })
	_, err := waits(s, func() (struct{}, error) { return struct{}{}, s.follow(connection, generation, steps) })
	if err != nil {
		s.log("the files that stay on this computer could not follow a change", err)
		return err
	}
	s.rests()
	return nil
}

func (s *Store) follow(connection string, generation int64, steps []Step) error {
	return s.change(func(tx *transaction, is *result) error {
		var known int64
		isKnown, err := tx.first(selectFact, []any{connection}, &known)
		if err != nil || isKnown && known == generation {
			return err
		}
		if !isKnown {
			// Nothing is here that could have missed a step. But an answer from before these can still be on its way.
			s.remembers(connection, steps...)
			_, err := tx.exec(insertFact, connection, generation)
			return err
		}
		var next []Step
		for _, step := range steps {
			if step.Generation == known+int64(len(next))+1 && step.Generation <= generation {
				next = append(next, step)
			}
		}
		if known+int64(len(next)) != generation {
			next = nil
			s.mu.Lock()
			delete(s.steps, connection)
			s.inDoubt[connection] = true
			s.mu.Unlock()
			// What was asked at this very generation has missed nothing.
			if err := tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ?1 AND (generation < ?2 OR ?3)", connection, generation, generation < known); err != nil {
				return err
			}
			_, err := tx.exec("UPDATE copies SET generation = 0, doubt = 1, firm = 0 WHERE connection = ?1 AND (generation < ?2 OR ?3)", connection, generation, generation < known)
			if err != nil {
				return err
			}
		}
		for _, step := range next {
			s.remembers(connection, step) // before it is committed, or an answer from before the step could still come in between
			if err := s.applies(tx, connection, step, is); err != nil {
				return err
			}
		}
		_, err = tx.exec("UPDATE facts SET generation = ? WHERE connection = ?", generation, connection)
		return err
	})
}

// below is the condition for what is in a folder or below it. ?2 is its path. No character is between the slash and the zero, and what begins like the folder and
// goes on with one before the slash is not below it. SQLite finds all that in an index.
func below(path string) string {
	if path == "" {
		return "(?2 = ?2)"
	}
	return "folder >= ?2 AND folder < ?2 || '0' AND (folder = ?2 OR folder > ?2 || '/')"
}

// remembers keeps some steps for answers that are on their way.
func (s *Store) remembers(connection string, steps ...Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, step := range steps {
		all := slices.DeleteFunc(s.steps[connection], func(old Step) bool { return old.Generation >= step.Generation })
		s.steps[connection] = append(all[max(0, len(all)+1-mostSteps):], step)
	}
}

// atOrBelow is the condition for the copies of a place, or below it, with placeArgs. With one OR for both, SQLite would look at all copies of the connection.
func atOrBelow(path string) string { return orAt("copies", path) }

// orAt is atOrBelow for any of the two tables.
func orAt(table, path string) string {
	if path == "" {
		return "connection = ?1 AND ?2 || ?3 || ?4 = ''"
	}
	return "n IN (SELECT n FROM " + table + " WHERE connection = ?1 AND " + below(path) + " UNION ALL SELECT n FROM " + table + " WHERE connection = ?1 AND folder = ?3 AND name = ?4)"
}

func placeArgs(connection, path string, more ...any) []any {
	folder, name := split(path)
	return append([]any{connection, path, folder, name}, more...)
}

func (s *Store) applies(tx *transaction, connection string, step Step, is *result) error {
	at := func(path string) wire.Location { return wire.Location{Connection: connection, Path: path} }
	for _, m := range step.Moved {
		// What was at the new place has been replaced.
		if err := s.goes(tx, connection, m.To, step.Generation, is); err != nil {
			return err
		}
		if err := s.moves(tx, connection, m, step, is); err != nil {
			return err
		}
		if err := s.says(tx, at(m.From), nil, step.Generation, is); err != nil {
			return err
		}
		if _, isKnown := step.Came[m.To]; !isKnown {
			if err := tx.forgetsPlace(connection, m.To, step.Generation, is); err != nil {
				return err
			}
		}
	}
	for _, path := range step.Gone {
		if err := s.goes(tx, connection, path, step.Generation, is); err != nil {
			return err
		}
		if err := s.says(tx, at(path), nil, step.Generation, is); err != nil {
			return err
		}
	}
	for _, path := range slices.Sorted(maps.Keys(step.Came)) {
		e := step.Came[path]
		var err error
		if slices.Contains(step.Same, path) {
			err = s.renews(tx, connection, path, path, step)
		} else if !slices.ContainsFunc(step.Moved, func(m Move) bool { return m.To == path }) {
			err = s.replaces(tx, connection, path, e, step.Generation, is)
		}
		if err != nil {
			return err
		}
		if err := s.says(tx, at(path), &e, step.Generation, is); err != nil {
			return err
		}
	}
	for _, path := range step.Touched {
		_, hasCome := step.Came[path]
		if !hasCome && !slices.Contains(step.Gone, path) {
			if err := tx.forgetsPlace(connection, path, step.Generation, is); err != nil {
				return err
			}
			if err := tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ?1 AND "+below(path)+" AND generation < ?3", connection, path, step.Generation); err != nil {
				return err
			}
		}
		if _, err := tx.exec("UPDATE copies SET firm = 0 WHERE "+atOrBelow(path)+" AND generation < ?5", placeArgs(connection, path, step.Generation)...); err != nil {
			return err
		}
	}
	return nil
}

// forgetsPlace is for a place of which nobody knows what it has: neither the list of its folder nor what was said about it alone counts any more.
func (tx *transaction) forgetsPlace(connection, path string, generation int64, is *result) error {
	folder, name := split(path)
	return tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ? AND folder = ? AND name IN ('', ?) AND generation < ?", connection, folder, name, generation)
}

// says writes down what the server has at a place now, or that nothing is there. That is only of use where the list of the folder is, or an answer about this name.
func (s *Store) says(tx *transaction, at wire.Location, e *wire.Entry, generation int64, is *result) error {
	folder, name := split(at.Path)
	if at.Path == "" {
		return nil
	}
	key := listKey{wire.Location{Connection: at.Connection, Path: folder}, name}
	var of int64
	isUseful, err := tx.first("SELECT max(generation) FROM lists WHERE connection = ? AND folder = ? AND name IN ('', ?) HAVING count(*) > 0", []any{at.Connection, folder, name}, &of)
	if err != nil || !isUseful || of >= generation { // the server was asked after the step
		return err
	}
	var old listRow
	if _, err := tx.first(selectList, []any{at.Connection, folder, name}, &old.generation, &old.session, &old.turn, &old.print, &old.n, &old.size, &old.isKept); err != nil {
		return err
	}
	l := wire.Listing{}
	if e != nil {
		entry := *e
		if entry.Name != name || entry.Kind == "" { // such as the entry of a place below an encrypted folder, which is no answer about this name
			return tx.forgetsPlace(at.Connection, at.Path, generation, is)
		}
		l.Entries = []wire.Entry{entry}
	}
	record, err := packListing(folder, name, l)
	if err != nil {
		return err
	}
	// Without a session: everybody who asks at this generation asks after the step, and knows more.
	return s.putsList(tx, key, old, listRow{generation: generation, print: printOf(record)}, record, time.Now(), is)
}

// goes is for a place where nothing is any more, or something else.
func (s *Store) goes(tx *transaction, connection, path string, generation int64, is *result) error {
	err := tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ?1 AND "+below(path)+" AND generation < ?3", connection, path, generation)
	if err != nil {
		return err
	}
	if _, err := tx.exec("UPDATE copies SET state = 'aside', hours = 1, used = ?6, age = "+ageOfCopy+" WHERE "+atOrBelow(path)+" AND state = 'whole' AND kept AND generation < ?5",
		placeArgs(connection, path, generation, s.nextUse())...); err != nil {
		return err
	}
	return tx.forgetsCopies(is, atOrBelow(path)+" AND state = 'whole' AND generation < ?5", placeArgs(connection, path, generation)...)
}

// replaces is for a place at which the server has something new.
func (s *Store) replaces(tx *transaction, connection, path string, e wire.Entry, generation int64, is *result) error {
	if err := tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ?1 AND "+below(path)+" AND generation < ?3", connection, path, generation); err != nil {
		return err
	}
	folder, name := split(path)
	// A folder can be one that was somewhere else before, or in the trash. What is in it has to show itself once more.
	rows, err := tx.exec("UPDATE copies SET doubt = 1, firm = 0 WHERE connection = ?1 AND "+below(path)+" AND state = 'whole' AND generation < ?3", connection, path, generation)
	if err != nil {
		return err
	}
	if rows > 0 {
		s.mu.Lock()
		s.inDoubt[connection] = true
		s.mu.Unlock()
	}
	if e.Kind != wire.File {
		if _, err := tx.exec("UPDATE copies SET state = 'aside', hours = 1, used = ?5, age = "+ageOfCopy+" WHERE connection = ?1 AND folder = ?2 AND name = ?3 AND state = 'whole' AND kept AND generation < ?4",
			connection, folder, name, generation, s.nextUse()); err != nil {
			return err
		}
	}
	// Our own step has replaced the file, and nobody wants to see the version before it again. What a person keeps stays until the new one is here. But the new
	// one can have the size and the time of the old one, as after cp -p, and then the old content would be taken for it.
	isOld := false
	var version []byte
	isKept, err := tx.first("SELECT version FROM copies WHERE connection = ? AND folder = ? AND name = ? AND state = 'whole' AND kept AND generation < ?", []any{connection, folder, name, generation}, &version)
	if err != nil {
		return err
	}
	if isKept {
		listed, now, err := unpackVersion(folder, version)
		isOld = err == nil && !isSameVersion(listed, e) && !isSameVersion(now, e)
	}
	if isOld {
		_, err := tx.exec("UPDATE copies SET firm = 0 WHERE connection = ? AND folder = ? AND name = ? AND state = 'whole'", connection, folder, name)
		return err
	}
	return tx.forgetsCopies(is, "connection = ?1 AND folder = ?2 AND name = ?3 AND state = 'whole' AND generation < ?4", connection, folder, name, generation)
}

// moves gives everything at a place and below it another one. The records of lists say nothing about where they are.
func (s *Store) moves(tx *transaction, connection string, m Move, step Step, is *result) error {
	// A folder or a copy that was asked for after the step is at its place already, and takes the one of an older row.
	behind := "CAST(?2 || substr(CAST(folder AS BLOB), length(CAST(?1 AS BLOB)) + 1) AS TEXT)"
	for _, table := range []string{"lists", "copies"} {
		if _, err := tx.exec("UPDATE OR IGNORE "+table+" SET folder = "+behind+" WHERE connection = ?3 AND (folder = ?1 OR folder > ?1 || '/' AND folder < ?1 || '0') AND generation < ?4",
			m.From, m.To, connection, step.Generation); err != nil {
			return err
		}
	}
	if err := s.renews(tx, connection, m.From, m.To, step); err != nil {
		return err
	}
	// What is still at the old place did not find a free one.
	if err := s.goes(tx, connection, m.From, step.Generation, is); err != nil {
		return err
	}
	return s.keepsAt(tx, connection, m.To, is)
}

// keepsAt is for what has just come to a place. A person keeps places, and not what has been there.
func (s *Store) keepsAt(tx *transaction, connection, path string, is *result) error {
	s.mu.Lock()
	pins := slices.Collect(maps.Keys(s.pins[connection]))
	s.mu.Unlock()
	if len(pins) == 0 {
		return nil
	}
	sum := func() (sum int64, err error) {
		_, err = tx.first("SELECT (SELECT coalesce(sum(size), 0) FROM copies WHERE "+atOrBelow(path)+" AND NOT kept) + (SELECT coalesce(sum(size), 0) FROM lists WHERE "+orAt("lists", path)+" AND NOT kept)",
			placeArgs(connection, path), &sum)
		return sum, err
	}
	before, err := sum()
	if err != nil {
		return err
	}
	if err := tx.setsBelow(connection, path, s.keeps(wire.Location{Connection: connection, Path: path})); err != nil {
		return err
	}
	for _, pin := range pins {
		if isIn(pin, path) {
			if err := tx.sets(connection, pin, true); err != nil {
				return err
			}
		}
	}
	after, err := sum()
	is.more += after - before
	return err
}

// renews is for one file that is another version now, or has another name, or both. It is the same content, because the queue has done that with this very file.
// But if its time is another one, that is no version which somebody has read.
func (s *Store) renews(tx *transaction, connection, from, to string, step Step) error {
	folder, name := split(from)
	var n int64
	var version []byte
	isHere, err := tx.first("SELECT n, version FROM copies WHERE connection = ? AND folder = ? AND name = ? AND state = 'whole' AND generation < ?", []any{connection, folder, name, step.Generation}, &n, &version)
	if err != nil || !isHere {
		return err
	}
	listed, now, err := unpackVersion(folder, version)
	if err != nil {
		return nil // nobody gets it in any case
	}
	folder, name = split(to)
	for _, e := range []*wire.Entry{&listed, &now} {
		if e.Name, e.Path, e.PathB64 = name, to, ""; !utf8.ValidString(to) {
			e.PathB64 = inBase64(to)
		}
	}
	isSame := false
	if e, isKnown := step.Came[to]; isKnown {
		if isSame = (Copy{Listed: listed, Now: now}).Matches(e); !isSame {
			if e.Size == nil || now.Size == nil || *e.Size != *now.Size {
				_, err := tx.exec("UPDATE copies SET doubt = 1, firm = 0 WHERE n = ?", n) // it is another file all the same
				return err
			}
			listed, now = e, e
		}
	}
	record, err := packVersion(folder, listed, now)
	if err != nil {
		return err
	}
	_, err = tx.exec("UPDATE OR IGNORE copies SET folder = ?, name = ?, version = ?, firm = firm AND ? WHERE n = ?", folder, name, record, isSame, n)
	return err
}

// Forget is for a place that a program may not use any more as it was: the server has refused it, or has said that it is gone. What was stored of it goes, and so
// does all below it, and the copies there wait until a list has shown them again. So does what was known of a connection when that leads elsewhere, with "" for the
// path, if a person has said that the same files are there. What is on its way from before counts no more.
//
// If only the list of a folder was refused, as that of /home, use ForgetList: what is below can still be open to everybody. An outage or a time limit is no
// refusal.
//
// After an error, nothing of the place is given out either, as long as the store is open. Call it once more some time, or the next engine finds it again.
func (s *Store) Forget(at wire.Location) error {
	forgets := s.cutsAt(at)
	_, err := does(s, func() (struct{}, error) {
		err := s.change(func(tx *transaction, is *result) error {
			s.mu.Lock()
			s.inDoubt[at.Connection] = true
			s.mu.Unlock()
			err := tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ?1 AND "+below(at.Path), at.Connection, at.Path)
			if err != nil {
				return err
			}
			// What is known of its name can be a correction of the list around it. Then it goes with that.
			folder, name := split(at.Path)
			err = tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ?1 AND folder = ?2 AND name = ?3 AND name > '' AND NOT EXISTS (SELECT 1 FROM lists WHERE connection = ?1 AND folder = ?2 AND name = '')",
				at.Connection, folder, name)
			if err != nil {
				return err
			}
			_, err = tx.exec("UPDATE copies SET doubt = 1 WHERE "+atOrBelow(at.Path)+" AND state = 'whole'", placeArgs(at.Connection, at.Path)...)
			return err
		})
		if err == nil {
			forgets()
		}
		return struct{}{}, err
	})
	return err
}

// ForgetList takes away the list of one folder. What is known of single names in it stays.
func (s *Store) ForgetList(at wire.Location) error {
	_, err := does(s, func() (struct{}, error) {
		return struct{}{}, s.change(func(tx *transaction, is *result) error {
			return tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ? AND folder = ? AND name = ''", at.Connection, at.Path)
		})
	})
	return err
}
