package copies

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file says what goes when there is no room, and what is too old. See docs/design/offline.md, section 6. What was used in only one hour goes before what was used
// in several, so that a program which reads everything once does not push out what people need. What is open never goes, and neither does what a person
// keeps.

// useKey is a copy, or a list.
type useKey struct {
	n    int64
	list listKey
}

type use struct {
	used int64
	at   int64 // in seconds
}

// mostUses is how many uses are in memory before they are written down. A crash forgets them, and then something else goes first.
const mostUses = 256

// nextUse returns a number that is higher than that of everything that was used before.
func (s *Store) nextUse() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used++
	return s.used
}

// isUsed notes that somebody uses something. No program waits for the row of that.
func (s *Store) isUsed(key useKey) {
	s.mu.Lock()
	s.used++
	s.uses[key] = use{s.used, time.Now().Unix()}
	isMuch := len(s.uses) >= mostUses
	s.mu.Unlock()
	if isMuch {
		s.rests()
	}
}

func (s *Store) writesUses() error {
	s.mu.Lock()
	uses := s.uses
	s.uses = map[useKey]use{}
	s.mu.Unlock()
	if len(uses) == 0 {
		return nil
	}
	return s.change(func(tx *transaction, is *result) error {
		for key, use := range uses {
			var err error
			if key.n != 0 {
				_, err = tx.exec(useCopy, use.used, use.at, key.n)
			} else {
				_, err = tx.exec(useList, use.used, use.at, key.list.at.Connection, key.list.at.Path, key.list.only)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

var (
	useCopy = "UPDATE copies SET used = ?1, " + anotherHour("?2") + ", age = " + ageOfCopy + " WHERE n = ?3 AND state = 'whole'"
	useList = "UPDATE lists SET used = ?1, " + anotherHour("?2") + ", age = coalesce((SELECT f.age FROM facts f WHERE f.connection = lists.connection), 0) WHERE connection = ?3 AND folder = ?4 AND name = ?5"
)

// anotherHour counts an hour if the last one that counts has begun at least an hour ago, or if somebody has turned the clock back since. now is the parameter
// with the time in seconds.
func anotherHour(now string) string {
	isNew := "(" + now + " - hour >= 3600 OR " + now + " < hour)"
	return "hours = hours + " + isNew + ", hour = iif(" + isNew + ", " + now + ", hour)"
}

// behind runs something that nobody waits for.
func (s *Store) behind(do func()) (isBegun bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isClosed {
		return false
	}
	s.working.Add(1)
	go func() {
		defer s.working.Done()
		do()
	}()
	return true
}

// longestLog is how much is written into the log of the database before it is brought into its place, and perChange what each change writes at least, about.
const longestLog, perChange = 4 << 20, 8 << 10

// rests does behind everybody what has to be done some time: it makes room if there is too much, writes down what was used, and brings what is in the log of
// the database into its place, for which the disk has to be waited for.
func (s *Store) rests() {
	s.mu.Lock()
	over, isMuch, isLong := s.over(), len(s.uses) >= mostUses, s.logged > longestLog
	if s.isResting || over <= 0 && !isMuch && !isLong {
		s.mu.Unlock()
		return
	}
	s.isResting = true
	if isLong {
		s.logged = 0
	}
	s.mu.Unlock()
	isBegun := s.behind(func() {
		if over > 0 {
			s.evicts(over, false)
		} else if isMuch {
			if err := s.writesUses(); err != nil {
				s.log("the store could not write down what was used", err)
			}
		}
		if isLong { // with one of the connections that read, so that nobody has to wait who writes
			var isBusy, pages, done int64
			_ = s.db.read.QueryRow("PRAGMA wal_checkpoint(PASSIVE)").Scan(&isBusy, &pages, &done) // if it fails, the next one does it
		}
		s.mu.Lock()
		s.isResting = false
		s.mu.Unlock()
	})
	if !isBegun {
		s.mu.Lock()
		s.isResting = false
		s.mu.Unlock()
	}
}

// over returns how much more is there than the limit allows. The caller holds the lock.
func (s *Store) over() int64 { return s.sum + s.coming - s.limits.Most }

// candidates are what can go next, the longest unused first. ?1 says whether it was used in several hours.
const candidates = `
	SELECT n, 'whole' AS state, size, used, connection, folder, name FROM copies WHERE kept = 0 AND state = 'whole' AND (hours > 1) = ?1 AND used > ?2 AND used <= ?3
	UNION ALL
	SELECT n, '', size, used, connection, folder, name FROM lists WHERE kept = 0 AND (hours > 1) = ?1 AND used > ?2 AND used <= ?3
	ORDER BY used LIMIT 200`

// candidatesAside are the last ones. In how many hours they were used says nothing any more.
const candidatesAside = `SELECT n, state, size, used, connection, folder, name FROM copies WHERE kept = 0 AND state = 'aside' AND (hours > 1) = ?1 AND used > ?2 AND used <= ?3 ORDER BY used LIMIT 200`

type candidate struct {
	n          int64
	state      string // of a copy, or "" for a list
	size, used int64
	at         listKey
}

// evicts takes away what can go until so many bytes are free, and returns how many that are: of the limit, or with isOfDisk of the disk. It waits for the disk.
func (s *Store) evicts(need int64, isOfDisk bool) (freed int64) {
	return s.evictsUntil(time.Time{}, need, isOfDisk)
}

// evictsUntil is evicts for somebody who cannot wait for longer, such as for thousands of files.
func (s *Store) evictsUntil(until time.Time, need int64, isOfDisk bool) (freed int64) {
	s.freeing <- struct{}{}
	defer func() { <-s.freeing }()
	if err := s.writesUses(); err != nil {
		s.log("the store could not write down what was used", err)
	}
	s.mu.Lock()
	last := s.used // what is used from now on does not go
	if !isOfDisk {
		need = min(need, s.over()) // somebody else can have made room meanwhile
	}
	s.mu.Unlock()
	for _, what := range []struct {
		query     string
		isSeveral bool
	}{{candidates, false}, {candidates, true}, {candidatesAside, false}} {
		for after := int64(-1); freed < need && (until.IsZero() || time.Now().Before(until)); {
			some, err := s.candidates(what.query, what.isSeveral, after, last)
			if err != nil {
				s.log("the store could not make room", err)
				return freed
			}
			if len(some) == 0 {
				break
			}
			more, last, err := s.goesFor(some, need-freed, isOfDisk)
			after = last
			if freed += more; err != nil {
				s.log("the store could not make room", err)
				return freed
			}
		}
	}
	return freed
}

func (s *Store) candidates(query string, isSeveral bool, after, last int64) (all []candidate, err error) {
	err = s.db.look(func(tx *transaction) error {
		return tx.each(query, []any{isSeveral, after, last}, func(scan func(...any) error) error {
			var c candidate
			err := scan(&c.n, &c.state, &c.size, &c.used, &c.at.at.Connection, &c.at.at.Path, &c.at.only)
			all = append(all, c)
			return err
		})
	})
	return all, err
}

// goesFor takes some of these away, until there is enough, and returns the use of the last one at which it has looked.
func (s *Store) goesFor(some []candidate, need int64, isOfDisk bool) (freed, last int64, err error) {
	var files, lists []candidate
	for _, c := range some {
		if freed >= need {
			break
		}
		if last = c.used; c.state == "" {
			if !isOfDisk { // the disk would not notice
				lists, freed = append(lists, c), freed+c.size
			}
			continue
		}
		s.mu.Lock()
		canGo := s.holds[c.n] == 0 && !s.going[c.n]
		if canGo {
			s.going[c.n] = true
		}
		s.mu.Unlock()
		if !canGo {
			continue
		}
		if files = append(files, c); isOfDisk {
			freed += s.files.Frees(c.n)
		} else {
			freed += c.size
		}
	}
	var stays int64
	rows := func(tx *transaction, is *result) error {
		stays = 0
		for _, c := range files { // if it is still what it was: somebody can have set it aside meanwhile
			if err := tx.forgetsCopies(is, "n = ?1 AND state = ?2 AND NOT kept", c.n, c.state); err != nil {
				return err
			}
		}
		for _, c := range lists {
			// What is below a folder cannot be found without its list. So the list goes after all of that.
			isNeeded, err := tx.isNeeded(c.at)
			if err != nil {
				return err
			}
			if isNeeded {
				stays += c.size
				_, err = tx.exec("UPDATE lists SET used = ? WHERE n = ?", s.nextUse(), c.n)
			} else {
				err = tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ? AND folder = ? AND name = ? AND NOT kept", c.at.at.Connection, c.at.at.Path, c.at.only)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	err = s.change(rows)
	if isFull(err) { // then the files go first, so that there is room for writing down that they have gone. A row without its file is no copy
		for _, c := range files {
			_ = s.files.Delete(c.n)
		}
		err = s.change(rows)
	}
	if !isFull(err) {
		s.mu.Lock()
		for _, c := range files {
			delete(s.going, c.n)
		}
		s.mu.Unlock()
	}
	if err != nil {
		return 0, last, err
	}
	return freed - stays, last, nil
}

// isNeeded reports whether something that is stored can be found, or is right, only with an answer. What is known of one name is a correction of the list of its folder:
// without it, the list would show again what was there before a step of ours.
func (tx *transaction) isNeeded(key listKey) (isNeeded bool, err error) {
	at := key.place()
	if key.only != "" {
		isNeeded, err = tx.first("SELECT 1 FROM lists WHERE connection = ? AND folder = ? AND name = ''", []any{key.at.Connection, key.at.Path}, new(int))
		if !isNeeded && err == nil {
			isNeeded, err = tx.first("SELECT 1 FROM copies WHERE connection = ? AND folder = ? AND name = ? AND state = 'whole'", []any{key.at.Connection, key.at.Path, key.only}, new(int))
		}
	}
	if !isNeeded && err == nil {
		isNeeded, err = tx.first("SELECT 1 FROM copies WHERE connection = ?1 AND state = 'whole' AND "+below(at.Path)+" LIMIT 1", []any{at.Connection, at.Path}, new(int))
	}
	if !isNeeded && err == nil { // but for the list itself and for the names in it, which count alone too
		isNeeded, err = tx.first("SELECT 1 FROM lists WHERE connection = ?1 AND "+below(at.Path)+" AND (folder > ?2 OR ?3) LIMIT 1", []any{at.Connection, at.Path, key.only != ""}, new(int))
	}
	return isNeeded, err
}

// Frees makes room on the disk for what programs save, and returns how many bytes were freed there. missing is spool.FullError.Disk: nothing that goes here helps a spool
// that has all that it may have. Tell the spool with Freed, and try once more if it is not 0. If the spool is on another disk, or if all that can go would not be
// enough, nothing goes.
func (s *Store) Frees(missing int64) int64 {
	if !s.isBeside || missing <= 0 || !s.canFree(missing) {
		return 0
	}
	until := time.Now().Add(s.cfg.patience / 2)
	freed, _ := does(s, func() (int64, error) { return s.evictsUntil(until, missing, true), nil })
	return freed
}

// canFree reports whether so much is there that can go. Otherwise everything would go for nothing.
func (s *Store) canFree(missing int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sum >= missing
}

// SetLimits changes the limits. What is too much by then goes behind the caller.
func (s *Store) SetLimits(limits Limits) {
	s.mu.Lock()
	s.limits = limits.orUsual()
	s.mu.Unlock()
	s.rests()
}

// Passed says that the server of a connection was reachable for so much longer, by a clock that nobody can turn, and without the time in which the computer has
// slept. Call it from time to time, such as every ten minutes. Nothing becomes older while a server is away, and a wrong clock takes nothing away. What nobody has used
// for the days of the limit goes then, and so does what is aside after AsideDays.
func (s *Store) Passed(connection string, reachable time.Duration) error {
	if reachable <= 0 {
		return nil
	}
	_, err := waits(s, func() (struct{}, error) { return struct{}{}, s.passed(connection, reachable) })
	return err
}

func (s *Store) passed(connection string, reachable time.Duration) error {
	if err := s.writesUses(); err != nil {
		return err
	}
	s.mu.Lock()
	days := s.limits.Days
	s.mu.Unlock()
	const day = int64(24 * time.Hour)
	const isOld = "NOT kept AND age < iif(state = 'aside', ?2, ?3)"
	var age int64
	err := s.change(func(tx *transaction, is *result) error {
		_, err := tx.first("UPDATE facts SET age = age + ? WHERE connection = ? RETURNING age", []any{int64(reachable), connection}, &age)
		return err
	})
	// To look for what is too old takes a while in a large store, and an hour more or less says nothing.
	if err != nil || age/int64(time.Hour) == (age-int64(reachable))/int64(time.Hour) {
		return err
	}
	var old []int64
	err = s.db.look(func(tx *transaction) error {
		return tx.each("SELECT n FROM copies WHERE connection = ?1 AND "+isOld, []any{connection, age - AsideDays*day, age - int64(days)*day}, func(scan func(...any) error) error {
			var n int64
			err := scan(&n)
			s.mu.Lock()
			if s.holds[n] == 0 {
				old = append(old, n)
			}
			s.mu.Unlock()
			return err
		})
	})
	if err != nil {
		return err
	}
	for some := range slices.Chunk(old, 1000) {
		err := s.change(func(tx *transaction, is *result) error {
			for _, n := range some {
				if err := tx.forgetsCopies(is, "n = ?1 AND "+isOld, n, age-AsideDays*day, age-int64(days)*day); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return s.change(func(tx *transaction, is *result) error {
		var lists []candidate
		err := tx.each("SELECT n, folder, name FROM lists WHERE connection = ?1 AND NOT kept AND age < ?2 ORDER BY length(folder) DESC, name DESC", []any{connection, age - int64(days)*day}, func(scan func(...any) error) error {
			c := candidate{at: listKey{at: wire.Location{Connection: connection}}}
			err := scan(&c.n, &c.at.at.Path, &c.at.only)
			lists = append(lists, c)
			return err
		})
		for _, c := range lists {
			if err != nil {
				return err
			}
			var isNeeded bool
			if isNeeded, err = tx.isNeeded(c.at); err == nil && !isNeeded {
				err = tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE n = ?", c.n)
			}
		}
		return err
	})
}

// Keep says which places a person wants to keep, all of them, in place of those that were said before. What is at one of them or below it never goes for its room or its
// age, and does not count for the limit. The same is so for the lists there and on the way to them, or nobody could get there. A place that is protected for another
// reason, such as one whose disk can be missing at the server, is one of them too.
func (s *Store) Keep(all []wire.Location) error {
	_, err := waits(s, func() (struct{}, error) {
		pins := pinsOf(all)
		s.freeing <- struct{}{} // nothing goes meanwhile
		defer func() { <-s.freeing }()
		var old map[string]map[string]bool
		err := s.change(func(tx *transaction, is *result) error {
			s.mu.Lock()
			old, s.pins = s.pins, pins
			sum := s.sum
			s.mu.Unlock()
			now, err := s.pinsChange(tx, pins)
			is.more = now - sum
			return err
		})
		if err != nil && old != nil {
			s.mu.Lock()
			s.pins = old
			s.mu.Unlock()
		}
		return struct{}{}, err
	})
	if err == nil {
		s.rests()
	}
	return err
}

// pinsChange brings the rows to what is kept now, and returns what counts for the limit then.
func (s *Store) pinsChange(tx *transaction, pins map[string]map[string]bool) (sum int64, err error) {
	old := []wire.Location{}
	err = tx.each("SELECT connection, path FROM pins", nil, func(scan func(...any) error) error {
		var at wire.Location
		err := scan(&at.Connection, &at.Path)
		old = append(old, at)
		return err
	})
	if err != nil {
		return 0, err
	}
	was := pinsOf(old)
	connections := maps.Clone(pins) // and those of which nothing is kept any more
	for connection := range was {
		connections[connection] = pins[connection]
	}
	for connection, now := range connections {
		var gone []string
		for path := range was[connection] {
			if !now[path] {
				gone = append(gone, path)
			}
		}
		for _, path := range gone {
			if err := tx.sets(connection, path, false); err != nil {
				return 0, err
			}
		}
		for path := range now {
			isNear := func(other string) bool { return isIn(path, other) || isIn(other, path) }
			if !was[connection][path] || slices.ContainsFunc(gone, isNear) {
				if err := tx.sets(connection, path, true); err != nil {
					return 0, err
				}
			}
		}
		if len(gone) > 0 { // the ways that they have had together with others
			for path := range now {
				if err := tx.setsWay(connection, path, true); err != nil {
					return 0, err
				}
			}
		}
	}
	if _, err := tx.exec("DELETE FROM pins"); err != nil {
		return 0, err
	}
	for connection, now := range pins {
		for path := range now {
			if _, err := tx.exec("INSERT INTO pins VALUES (?, ?)", connection, path); err != nil {
				return 0, err
			}
		}
	}
	_, err = tx.first("SELECT (SELECT coalesce(sum(size), 0) FROM copies WHERE NOT kept) + (SELECT coalesce(sum(size), 0) FROM lists WHERE NOT kept)", nil, &sum)
	return sum, err
}

// sets says of everything at a place and below it whether it is kept, and of the lists on the way there.
func (tx *transaction) sets(connection, path string, isKept bool) error {
	if err := tx.setsBelow(connection, path, isKept); err != nil {
		return err
	}
	return tx.setsWay(connection, path, isKept)
}

func (tx *transaction) setsBelow(connection, path string, isKept bool) error {
	if _, err := tx.exec("UPDATE copies SET kept = ?5 WHERE "+atOrBelow(path), placeArgs(connection, path, isKept)...); err != nil {
		return err
	}
	_, err := tx.exec("UPDATE lists SET kept = ?3 WHERE connection = ?1 AND "+below(path), connection, path, isKept)
	return err
}

func (tx *transaction) setsWay(connection, path string, isKept bool) error {
	for path != "" {
		folder, name := split(path)
		if _, err := tx.exec("UPDATE lists SET kept = ? WHERE connection = ? AND folder = ? AND name IN ('', ?)", isKept, connection, folder, name); err != nil {
			return err
		}
		path = folder
	}
	return nil
}

// keeps reports whether a person keeps a place or a folder above it.
func (s *Store) keeps(at wire.Location) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	pins := s.pins[at.Connection]
	for path := at.Path; len(pins) > 0; path, _ = split(path) {
		if pins[path] {
			return true
		}
		if path == "" {
			break
		}
	}
	return false
}

// keepsList reports whether an answer is about something that is kept, or is on the way there.
func (s *Store) keepsList(key listKey) bool {
	if s.keeps(key.at) || key.only != "" && s.keeps(key.place()) {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for path := range s.pins[key.at.Connection] {
		if path != "" && isIn(path, key.place().Path) {
			return true
		}
	}
	return false
}

// Aside is for a copy that the server does not have any more, when whoever calls it has made sure of that: a complete list without lost names, of the right disk.
// It is in no folder then, and has a place of its own in the order in which things go. ErrGone: it is not here any more.
func (s *Store) Aside(n int64) error {
	return s.turns(n, "UPDATE copies SET state = 'aside', hours = 1, used = ?2, age = "+ageOfCopy+" WHERE n = ?1 AND state = 'whole'", s.nextUse())
}

// Back is the opposite, if a matching stamp or the content has shown that the server has the same file again. It is not firm, and nobody gets it before a list has
// shown it. ErrGone is also the error if another copy has its place by now.
func (s *Store) Back(n int64) error {
	return s.turns(n, "UPDATE OR IGNORE copies SET state = 'whole', firm = 0, doubt = 1, used = ?2 WHERE n = ?1 AND state = 'aside'", s.nextUse())
}

// turns gives a copy another state.
func (s *Store) turns(n int64, query string, args ...any) error {
	_, err := waits(s, func() (struct{}, error) {
		return struct{}{}, s.change(func(tx *transaction, is *result) error {
			var connection string
			if isHere, err := tx.first("SELECT connection FROM copies WHERE n = ?", []any{n}, &connection); err != nil || !isHere {
				return cmp.Or(err, ErrGone)
			}
			s.mu.Lock()
			s.inDoubt[connection] = true
			s.mu.Unlock()
			rows, err := tx.exec(query, append([]any{n}, args...)...)
			if err == nil && rows == 0 {
				return ErrGone
			}
			return err
		})
	})
	return err
}

// Asides returns the copies of a connection that are aside, the last one first. Open reads one of them with any generation, and Remove takes it away.
func (s *Store) Asides(connection string) ([]Copy, error) {
	return waits(s, func() (all []Copy, err error) {
		err = s.db.look(func(tx *transaction) error {
			return tx.each("SELECT "+ofCopy+", 0 FROM copies WHERE connection = ? AND state = 'aside' ORDER BY used DESC", []any{connection}, func(scan func(...any) error) error {
				var c copyRow
				if err := c.reads(scan); err != nil {
					return err
				}
				if s.isPlain(c.At) {
					all = append(all, c.Copy)
				}
				return nil
			})
		})
		return all, err
	})
}

// Remove takes one copy away, whatever it is.
func (s *Store) Remove(n int64) error {
	_, err := waits(s, func() (struct{}, error) {
		return struct{}{}, s.change(func(tx *transaction, is *result) error { return tx.forgetsCopies(is, "n = ?1", n) })
	})
	return err
}
