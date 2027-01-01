package copies

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the copies: who finds one, who reads it, and what comes into the tables. Nobody ever writes to the file of a copy. Each part of it has a checksum in
// the database, and is compared with that before anybody gets a byte of it, because a disk can lose or change something without a word.

// part is how much has one checksum.
const part = 64 << 10

const (
	ofCopy = "n, connection, folder, name, version, size, sha256, firm, said, session, turn, generation"
	// findCopies is for all in a folder, and findCopy for one.
	findCopies = "SELECT " + ofCopy + ", coalesce((SELECT f.generation FROM facts f WHERE f.connection = copies.connection), 0) FROM copies WHERE connection = ? AND folder = ? AND state = 'whole' AND NOT doubt"
	findCopy   = findCopies + " AND name = ?"
	openCopy   = "SELECT " + ofCopy + ", coalesce((SELECT f.generation FROM facts f WHERE f.connection = copies.connection), 0), state, doubt, sums FROM copies JOIN sums USING (n) WHERE n = ?"

	ageOfCopy = "coalesce((SELECT f.age FROM facts f WHERE f.connection = copies.connection), 0)"
)

// copyRow is a Copy with what only the store needs of it.
type copyRow struct {
	Copy
	session, turn, generation, last int64
}

// reads is for the columns of findCopy. more are those behind them.
func (c *copyRow) reads(scan func(...any) error, more ...any) error {
	var folder, name string
	var version []byte
	var said int64
	if err := scan(append([]any{&c.N, &c.At.Connection, &folder, &name, &version, &c.Size, &c.SHA256, &c.IsFirm, &said, &c.session, &c.turn, &c.generation, &c.last}, more...)...); err != nil {
		return err
	}
	var err error
	c.At.Path, c.Said = join(folder, name), fromWall(said)
	if c.Listed, c.Now, err = unpackVersion(folder, version); err != nil {
		return err
	}
	if c.Listed.Name != name {
		return unclear("the version of another file is in the row of a copy")
	}
	return nil
}

// counts reports whether a row is right at a generation of its connection.
func (s *Store) counts(c *copyRow, generation int64) bool {
	return max(c.last, c.generation) == generation && s.isPlain(c.At) && !s.isLeft(c.At, c.session, c.turn)
}

// Find returns the copy of a file, if one is here and nothing of ours has happened at its place since. generation is that of List. It asks the database once. What it
// returns can be an older version than the last list has: the caller compares, with Copy.Matches, and as long as the server answers only a copy that is
// firm counts. Before somebody reads, Open has to hold it.
func (s *Store) Find(at wire.Location, generation int64) (c Copy, ok bool) {
	folder, name := split(at.Path)
	all := s.find(wire.Location{Connection: at.Connection, Path: folder}, name, generation)
	if len(all) != 1 {
		return Copy{}, false
	}
	return all[name], true
}

// Here returns all copies in a folder by their names, for a list without the server.
func (s *Store) Here(folder wire.Location, generation int64) map[string]Copy {
	return s.find(folder, "", generation)
}

func (s *Store) find(folder wire.Location, name string, generation int64) map[string]Copy {
	if !s.isPlain(folder) {
		return nil
	}
	query, args := findCopies, []any{folder.Connection, folder.Path}
	if name != "" {
		query, args = findCopy, append(args, name)
	}
	all, err := does(s, func() (map[string]Copy, error) {
		all := map[string]Copy{}
		err := s.db.look(func(tx *transaction) error {
			return tx.each(query, args, func(scan func(...any) error) error {
				var c copyRow
				if err := c.reads(scan); errors.Is(err, errRecord) {
					s.log("a file that was kept on this computer cannot be used", err)
					return nil
				} else if err != nil {
					return err
				}
				if s.counts(&c, generation) {
					all[c.Listed.Name] = c.Copy
				}
				return nil
			})
		})
		return all, err
	})
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, c := range all {
		if s.going[c.N] {
			delete(all, name)
		}
	}
	return all
}

// Reader is a copy that somebody reads. Several calls can come at the same time.
type Reader struct {
	store *Store
	n     int64
	file  spool.File
	size  int64
	sums  []byte
	close sync.Once
}

// Open holds a copy until Close: it does not go to make room, and whoever has it open reads it to the end also if it goes for another reason. generation is the one
// of Find. The error is ErrGone if it is not there any more, or if something has happened at its place since. What is aside needs no generation.
func (s *Store) Open(n, generation int64) (*Reader, error) {
	s.mu.Lock()
	if s.going[n] {
		s.mu.Unlock()
		return nil, ErrGone
	}
	s.holds[n]++
	s.mu.Unlock()
	// If the disk is slow, the file can be open only when nobody wants it any more.
	var late struct {
		sync.Mutex
		isOver bool
		r      *Reader
	}
	r, err := does(s, func() (*Reader, error) {
		r, err := s.open(n, generation)
		late.Lock()
		defer late.Unlock()
		if late.r = r; r != nil && late.isOver {
			_ = r.file.Close()
		}
		return r, err
	})
	if err != nil {
		late.Lock()
		defer late.Unlock()
		if late.isOver = true; late.r != nil {
			_ = late.r.file.Close()
		}
		s.lets(n)
		return nil, err
	}
	s.isUsed(useKey{n: n})
	return r, nil
}

func (s *Store) open(n, generation int64) (*Reader, error) {
	var c copyRow
	var state string
	var isInDoubt bool
	r := &Reader{store: s, n: n}
	isHere := false
	err := s.db.look(func(tx *transaction) error {
		return tx.each(openCopy, []any{n}, func(scan func(...any) error) error {
			isHere = true
			return c.reads(scan, &state, &isInDoubt, &r.sums)
		})
	})
	if err != nil {
		return nil, err
	}
	if !isHere || state == "whole" && (isInDoubt || !s.counts(&c, generation)) || !s.isPlain(c.At) {
		return nil, ErrGone
	}
	if r.file, err = s.files.Open(n); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if r.size = c.Size; err != nil || r.file.Size() != r.size || int64(len(r.sums)) != sumsOf(r.size) {
		if err == nil {
			_ = r.file.Close()
		}
		s.isLost(n, errors.New("it has not the size that it should have"))
		return nil, ErrGone
	}
	return r, nil
}

// sumsOf returns how many bytes the checksums of a file have.
func sumsOf(size int64) int64 { return (size + part - 1) / part * crc32.Size }

var partly = sync.Pool{New: func() any { return new([part]byte) }}

// Size returns how long the file is.
func (r *Reader) Size() int64 { return r.size }

// ReadAt implements io.ReaderAt. Nothing of a part that has changed on the disk is given out, and the copy goes then.
func (r *Reader) ReadAt(p []byte, off int64) (n int, err error) {
	if off < 0 {
		return 0, errors.New("a file has nothing before its start")
	}
	for n < len(p) && off < r.size {
		begin := off - off%part
		length := min(part, r.size-begin)
		to := p[n:]
		if off == begin && int64(len(to)) >= length {
			if err := r.reads(to[:length], begin); err != nil {
				return n, err
			}
			n, off = n+int(length), off+length
			continue
		}
		b := partly.Get().(*[part]byte)
		err := r.reads(b[:length], begin)
		got := 0
		if err == nil {
			got = copy(to, b[off-begin:length])
		}
		partly.Put(b)
		if err != nil {
			return n, err
		}
		n, off = n+got, off+int64(got)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// reads gets one whole part.
func (r *Reader) reads(p []byte, begin int64) error {
	n, err := r.file.ReadAt(p, begin)
	if n < len(p) {
		if err == nil || err == io.EOF {
			err = errors.New("the file is shorter than it was")
		}
	} else if i := begin / part * crc32.Size; crc32.Checksum(p, castagnoli) != binary.BigEndian.Uint32(r.sums[i:]) {
		err = errors.New("its content has changed on the disk")
	} else {
		return nil
	}
	r.store.isLost(r.n, err)
	return fmt.Errorf("%w: %w", ErrGone, err)
}

// Close lets the copy go.
func (r *Reader) Close() error {
	var err error
	r.close.Do(func() {
		err = r.file.Close()
		r.store.lets(r.n)
	})
	return err
}

func (s *Store) lets(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holds[n]--; s.holds[n] <= 0 {
		delete(s.holds, n)
	}
}

// isLost is for a copy whose file is not the one that it should be. Nobody opens it any more. What is aside stays all the same, because the server does not have it
// any more, and a part of it can be better than nothing.
func (s *Store) isLost(n int64, why error) {
	s.log(fmt.Sprintf("the file %d that was kept on this computer cannot be used", n), why)
	s.mu.Lock()
	isNew := !s.going[n] && !s.isClosed
	s.mu.Unlock()
	if !isNew {
		return
	}
	s.behind(func() {
		_ = s.change(func(tx *transaction, is *result) error { return tx.forgetsCopies(is, "n = ?1 AND state = 'whole'", n) })
	})
}

// forgets deletes the row of a copy.
func (tx *transaction) forgets(n int64) error {
	_, err := tx.exec("DELETE FROM copies WHERE n = ?", n)
	if err == nil {
		_, err = tx.exec("DELETE FROM sums WHERE n = ?", n)
	}
	return err
}

// forgetsCopies deletes the rows of copies for which a condition is true. Their files go after the transaction.
func (tx *transaction) forgetsCopies(is *result, where string, args ...any) error {
	before := len(is.gone)
	err := tx.each("SELECT n, iif(kept, 0, size) FROM copies WHERE "+where, args, func(scan func(...any) error) error {
		var n, size int64
		err := scan(&n, &size)
		is.gone, is.more = append(is.gone, n), is.more-size
		return err
	})
	if err != nil {
		return err
	}
	for _, n := range is.gone[before:] {
		if err := tx.forgets(n); err != nil {
			return err
		}
	}
	return nil
}

// arrival is a file that is on the disk, and that becomes a copy when its row is there.
type arrival struct {
	n           int64
	of          *coming
	listed, now wire.Entry
	generation  int64
	said        time.Time // when the server was asked for its version for the last time
	isFirm      bool
	size        int64
	sha256      string
	sums        []byte
}

// publishes makes a copy of a file, in the place of the one before it. It says ErrNotKept if that would be wrong by now. The caller deletes
// the file after an error.
func (s *Store) publishes(a arrival) error {
	at := a.of.at
	folder, name := split(at.Path)
	version, err := packVersion(folder, a.listed, a.now)
	if err != nil {
		return err
	}
	return s.change(func(tx *transaction, is *result) error {
		s.mu.Lock()
		isCut := a.of.isCut
		s.mu.Unlock()
		if isCut || !s.isPlain(at) {
			return ErrNotKept
		}
		known, turn := int64(0), s.turn(a.said)
		isKnown, err := tx.first(selectFact, []any{at.Connection}, &known)
		if err != nil {
			return err
		}
		if !isKnown {
			if _, err := tx.exec(insertFact, at.Connection, a.generation); err != nil {
				return err
			}
		} else if a.generation < known {
			if s.touchedSince(at.Connection, a.generation, known, func(path string) bool { return isIn(at.Path, path) }) {
				return ErrNotKept
			}
			a.generation = known
		}
		var isLater, isFirm bool
		var n, hours, hour int64
		var sha256 string
		var before []byte
		isOld, err := tx.first("SELECT n, generation > ?4 OR generation = ?4 AND session = ?5 AND turn > ?6, firm AND NOT doubt, sha256, version, hours, hour FROM copies "+
			"WHERE connection = ?1 AND folder = ?2 AND name = ?3 AND state = 'whole'",
			[]any{at.Connection, folder, name, a.generation, s.session, turn}, &n, &isLater, &isFirm, &sha256, &before, &hours, &hour)
		if err != nil {
			return err
		}
		if isOld && isLater {
			return ErrNotKept
		}
		if isOld && isFirm && !a.isFirm && sha256 == a.sha256 { // the same file once more, and the first time has proven more
			if listed, now, err := unpackVersion(folder, before); err == nil && isSameVersion(listed, a.listed) && isSameVersion(now, a.now) {
				is.gone = append(is.gone, a.n)
				_, err := tx.exec("UPDATE copies SET generation = ?, session = ?, turn = ?, said = ? WHERE n = ?", a.generation, s.session, turn, wall(a.said), n)
				return err
			}
		}
		if isOld {
			if err := tx.forgetsCopies(is, "connection = ?1 AND folder = ?2 AND name = ?3 AND state = 'whole'", at.Connection, folder, name); err != nil {
				return err
			}
		}
		now := time.Now().Unix()
		if now-hour >= 3600 || now < hour {
			hours, hour = hours+1, now
		}
		isKept := s.keeps(at)
		if !isKept {
			is.more += a.size
		}
		_, err = tx.exec("INSERT INTO copies SELECT ?1, ?2, ?3, ?4, 'whole', ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, 0, ?13, ?14, ?15, ?16, coalesce((SELECT age FROM facts WHERE connection = ?2), 0)",
			a.n, at.Connection, folder, name, a.generation, s.session, turn, wall(a.said), version, a.size, a.sha256, a.isFirm, isKept, s.nextUse(), hours, hour)
		if err != nil {
			return err
		}
		_, err = tx.exec("INSERT INTO sums VALUES (?, ?)", a.n, a.sums)
		return err
	})
}

// shows is for an answer that has just come: a copy in doubt whose version it has is the one of this place, and can be found again.
func (s *Store) shows(tx *transaction, key listKey, l wire.Listing) error {
	s.mu.Lock()
	isInDoubt := s.inDoubt[key.at.Connection]
	s.mu.Unlock()
	if !isInDoubt {
		return nil
	}
	waiting := map[string]copyRow{}
	err := tx.each("SELECT "+ofCopy+", 0 FROM copies WHERE connection = ? AND folder = ? AND state = 'whole' AND doubt", []any{key.at.Connection, key.at.Path}, func(scan func(...any) error) error {
		var c copyRow
		err := c.reads(scan)
		if errors.Is(err, errRecord) {
			return nil
		}
		waiting[c.Listed.Name] = c
		return err
	})
	if err != nil || len(waiting) == 0 {
		return err
	}
	for _, e := range l.Entries {
		if c, isWaiting := waiting[e.Name]; isWaiting && c.Matches(e) {
			if _, err := tx.exec("UPDATE copies SET doubt = 0 WHERE n = ?", c.N); err != nil {
				return err
			}
		}
	}
	return nil
}

// next returns a number for a new file, which no other one has ever had as far as the tables know.
func (s *Store) next() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last++
	return s.last
}

// Erase takes away everything that is stored of a place and below it, with the list that has its name, also what a person keeps and what is aside: for a connection that is deleted, with "" for the
// path, or for a place that turns out to be in an encrypted folder. Its names are not in the database any more either, but what was on a disk can often be found
// there by somebody who has the disk. What is on its way from there is not stored any more. Readers go on.
func (s *Store) Erase(at wire.Location) error {
	forgets := s.cutsAt(at)
	_, err := waits(s, func() (struct{}, error) {
		return struct{}{}, s.change(func(tx *transaction, is *result) error {
			err := tx.forgetsLists(is, "SELECT n, size, kept FROM lists WHERE connection = ?1 AND "+below(at.Path), at.Connection, at.Path)
			if err == nil && at.Path != "" {
				err = tx.forgetsPlace(at.Connection, at.Path, math.MaxInt64, is)
			}
			if err == nil {
				err = tx.forgetsCopies(is, atOrBelow(at.Path), placeArgs(at.Connection, at.Path)...)
			}
			if err == nil && at.Path == "" {
				_, err = tx.exec("DELETE FROM facts WHERE connection = ?", at.Connection)
			}
			return err
		})
	})
	if err != nil {
		return err
	}
	forgets()
	_, err = waits(s, func() (struct{}, error) { // or the names would still be in the log
		var isBusy, pages, done int64
		return struct{}{}, s.db.write.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&isBusy, &pages, &done)
	})
	return err
}

// Free takes away the copies at a place and below it that the server has too and that no person keeps, and returns how many bytes these were. Without a connection,
// it is for all of them. The lists stay. What is open is gone from the disk when it is closed.
func (s *Store) Free(at wire.Location) (freed int64, err error) {
	return waits(s, func() (freed int64, err error) {
		err = s.change(func(tx *transaction, is *result) error {
			err := tx.forgetsCopies(is, "(?1 = '' OR "+atOrBelow(at.Path)+") AND state = 'whole' AND NOT kept", placeArgs(at.Connection, at.Path)...)
			freed = -is.more
			return err
		})
		return freed, err
	})
}

// Sums say what is stored of a place and below it, in bytes of content.
type Sums struct {
	Files, Bytes int64 // all whole copies
	CanGo        int64 // of Bytes, what Free would take away
	Aside        int64 // what the server does not have any more
	Lists        int64
}

// Sums counts what is there, for a place or for a whole connection.
func (s *Store) Sums(at wire.Location) (Sums, error) {
	return waits(s, func() (is Sums, err error) {
		err = s.db.look(func(tx *transaction) error {
			_, err := tx.first("SELECT count(*) FILTER (WHERE state = 'whole'), coalesce(sum(size) FILTER (WHERE state = 'whole'), 0), coalesce(sum(size) FILTER (WHERE state = 'whole' AND NOT kept), 0),"+
				" coalesce(sum(size) FILTER (WHERE state = 'aside'), 0) FROM copies WHERE "+atOrBelow(at.Path), placeArgs(at.Connection, at.Path), &is.Files, &is.Bytes, &is.CanGo, &is.Aside)
			if err == nil {
				_, err = tx.first("SELECT coalesce(sum(size), 0) FROM lists WHERE connection = ?1 AND "+below(at.Path), []any{at.Connection, at.Path}, &is.Lists)
			}
			return err
		})
		return is, err
	})
}

// Connections returns all of which something is stored. Whoever wires the store erases those that do not exist any more.
func (s *Store) Connections() ([]string, error) {
	return waits(s, func() (all []string, err error) {
		err = s.db.look(func(tx *transaction) error {
			return tx.each("SELECT connection FROM facts ORDER BY connection", nil, func(scan func(...any) error) error {
				var connection string
				err := scan(&connection)
				all = append(all, connection)
				return err
			})
		})
		return all, err
	})
}
