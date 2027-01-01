// Package copies has the store in which lists and files of servers stay on this computer, so that people can go on reading without a network. It knows places,
// entries and files, and neither servers nor programs: it asks nobody, and whoever calls it says what the server has said and when. Nothing in it is
// needed to save anything. See docs/design/offline.md.
//
// Above everything else: nobody gets bytes that are not those of the version that the store says, no list that is not whole as a whole one, and nothing from
// before a step of ours as if it was from after it. When in doubt, the store has nothing.
package copies

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The usual limits, see docs/design/offline.md, section 6.
const (
	Most  = 10_000_000_000
	Leave = 5_000_000_000 // more than the spool leaves, so that what programs save goes first
	Days  = 30
	// AsideDays is for what the server does not have any more.
	AsideDays = 7
)

var (
	// ErrNotThere means that the folder of the store is missing, or that another one is in its place. Its disk can be away, so nothing is made.
	ErrNotThere = errors.New("the folder with the files that stay on this computer is not there. If it is on another disk, connect that one")
	// ErrInUse means that another engine has the store open.
	ErrInUse = errors.New("another engine uses the folder with the files that stay on this computer")
	// ErrOpen means that others can look into the folder.
	ErrOpen = errors.New("other users of this computer can look into the folder")
	// ErrTaken means that a folder cannot become a store, because something else is in it.
	ErrTaken = errors.New("the folder has other files in it")
	// ErrGone means that a copy is not there any more, or that nobody can say whether it is right.
	ErrGone = errors.New("the copy is not on this computer any more")
	// ErrNotKept means that the store does not want a file, and that it is of no use to ask once more: nobody has said that its place is plain, something
	// has happened there since, or it is too large.
	ErrNotKept = errors.New("the store does not keep this file")
	// ErrSlow means that the disk of the store has not answered in time. Everybody goes on without the store until it does.
	ErrSlow = errors.New("the disk with the files that stay on this computer does not answer")

	errClosed = errors.New("the store is closed")
)

// Limits say how much the store can have of what nobody has asked to keep. What is 0 is as usual.
type Limits struct {
	Most int64
	Days int // for which nobody has used something while its server was reachable
}

func (l Limits) orUsual() Limits {
	return Limits{Most: cmp.Or(l.Most, Most), Days: cmp.Or(l.Days, Days)}
}

// Config is what Open needs.
type Config struct {
	Folder string
	ID     string // what Make has returned
	Limits Limits
	// IsPlain reports whether somebody knows that a place is not in an encrypted folder or a vault, whatever connection leads there. Without a yes, nothing of the
	// place is stored, and nothing that is stored is given out. It must neither wait nor call the store.
	IsPlain func(at wire.Location) bool
	// Kept are the places that a person wants to keep, with all below them, see Store.Keep.
	Kept []wire.Location
	// Spool is the folder with what programs save. Frees helps only if it is on the same disk.
	Spool  string
	Logger *slog.Logger // can be nil

	// Tests have a spool that fails, less patience, and a disk with less room.
	files    func(cfg spool.Config) (spool.Spool, string, error)
	patience time.Duration
	leave    int64
}

// Copy is a whole file of a server on this computer.
type Copy struct {
	N  int64
	At wire.Location
	// Listed is the line of the list from which the file was opened, and Now what the server has said about the file alone.
	Listed, Now wire.Entry
	Size        int64
	SHA256      string
	// IsFirm says that no other content can look like this version, see IsFirm. Otherwise it is only for a time without the server.
	IsFirm bool
	// Said is when the server has last said that it has this version, by the clock on the wall. It is only for people.
	Said time.Time
}

// Store is an open store. All calls can come at the same time, and none waits for a server. Those that programs wait for give up after some seconds if the
// disk stands still.
type Store struct {
	cfg      Config
	db       *database
	files    spool.Spool
	lock     *flock.Flock
	is       os.FileInfo // the folder, to notice when another one is in its place
	opened   time.Time
	session  int64
	isBeside bool          // Config.Spool is on the same disk
	stuck    atomic.Int32  // how many calls wait for the disk since longer than anybody should
	freeing  chan struct{} // has one place, for whoever makes room
	storing  chan struct{} // has a place for each file that is being written at the same time
	working  sync.WaitGroup
	// writing is held for a change of the tables together with what memory knows of them.
	writing sync.Mutex

	// The lock is only for what is in memory. Nobody holds it while the disk or the database does something.
	mu     sync.Mutex
	limits Limits
	pins   map[string]map[string]bool // the kept paths of each connection
	sum    int64                      // what the rows count for in the limit
	coming int64                      // and what is being written
	logged int64                      // about how much was written into the log of the database, see rests
	last   int64                      // the number of the newest file
	used   int64                      // that of the last use
	uses   map[useKey]use             // that no row has yet
	holds  map[int64]int              // by how many a copy is open
	going  map[int64]bool             // what nobody may open any more
	steps  map[string][]Step          // the last ones of ours, by connection, see touchedSince
	cuts   []cut
	left   []*cut                // those of which the disk has not taken the rows away yet
	unsure map[listKey]time.Time // what was asked at this time could not be stored, so what is stored from before is not the last answer
	// inDoubt are the connections that can have copies which no list has shown yet, see Store.Doubt.
	inDoubt   map[string]bool
	catches   map[*Catch]bool
	arriving  map[*coming]bool
	buffered  int64 // what they have in memory
	isResting bool
	isOver    bool
	isClosed  bool
	broken    error
}

// cut is a place at which everything from before is gone. An answer that was on its way then is not stored.
type cut struct {
	at   wire.Location
	when time.Time
}

// coming is a file on its way into the store. That can take hours, so it hears itself when everything from before has ended at its place.
type coming struct {
	at    wire.Location
	isCut bool // the lock of the store guards it
}

const (
	// patience is how long somebody waits for the disk of the store. It can be on a network, or a stick that somebody has just pulled out.
	patience = 2 * time.Second
	// longestAnswer is how old a request can be when its answer comes, see internal/volume, listLimit.
	longestAnswer = 10 * time.Minute
)

// does runs something for a program, and does not wait for the disk longer than patience. After that everybody goes on without the store until the disk has
// answered: the first one has waited for all. What was begun goes on, so do gives back what it has found, and writes nothing into the variables of whoever waits.
func does[T any](s *Store, do func() (T, error)) (is T, err error) {
	type result struct {
		is  T
		err error
	}
	done := make(chan result, 1)
	if err := s.enters(); err != nil {
		return is, err
	}
	go func() {
		defer s.working.Done()
		is, err := do()
		done <- result{is, s.notes(err)}
	}()
	timer := time.NewTimer(s.cfg.patience)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.is, r.err
	case <-timer.C:
	}
	s.stuck.Add(1)
	go func() {
		<-done
		s.stuck.Add(-1)
	}()
	return is, ErrSlow
}

// waits is does for what no program waits for, and what can take a while in a large store also on the fastest disk.
func waits[T any](s *Store, do func() (T, error)) (is T, err error) {
	if err := s.enters(); err != nil {
		return is, err
	}
	defer s.working.Done()
	is, err = do()
	return is, s.notes(err)
}

// enters is the beginning of each call, and returns why there is nothing at the moment. Otherwise somebody has to call working.Done.
func (s *Store) enters() error {
	if s.stuck.Load() > 0 {
		return ErrSlow
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.isClosed:
		return errClosed
	case s.broken != nil:
		return s.broken
	}
	s.working.Add(1)
	return nil
}

// notes returns an error of the database. If that is damaged, the store has nothing more until the next start, which begins a new one.
func (s *Store) notes(err error) error {
	if !isDamage(err) {
		return err
	}
	s.mu.Lock()
	isNew := s.broken == nil
	if isNew {
		s.broken = err
	}
	s.mu.Unlock()
	if isNew {
		s.log("the store of files that stay on this computer is damaged", err)
		if f, err := os.OpenFile(s.database()+damagedMark, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_ = f.Close()
		}
	}
	return err
}

// Problem returns why the store has nothing at the moment, or nil.
func (s *Store) Problem() error {
	s.mu.Lock()
	err := s.broken
	s.mu.Unlock()
	switch {
	case err != nil:
		return err
	case s.stuck.Load() > 0:
		return ErrSlow
	case !s.isStill():
		return ErrNotThere
	}
	return nil
}

func (s *Store) log(what string, err error) {
	if s.cfg.Logger != nil {
		s.cfg.Logger.Warn(what, "error", err)
	}
}

// change runs something in a transaction, and then does what belongs to it: what has gone from the tables goes from the disk, and from the sum.
func (s *Store) change(do func(tx *transaction, is *result) error) error {
	is := &result{}
	s.writing.Lock()
	err := s.db.change(func(tx *transaction) error { return do(tx, is) })
	s.mu.Lock()
	s.logged += perChange + is.wrote
	if err == nil {
		s.sum += is.more
		for _, n := range is.gone {
			s.going[n] = true
		}
	}
	s.mu.Unlock()
	s.writing.Unlock()
	if err != nil {
		return s.notes(err)
	}
	for _, n := range is.gone {
		_ = s.files.Delete(n) // if it stays, the next start does it
	}
	s.mu.Lock()
	for _, n := range is.gone {
		delete(s.going, n)
	}
	s.mu.Unlock()
	return nil
}

// result is what a transaction has changed.
type result struct {
	more  int64   // of what counts for the limit; less than 0 if it has become less
	gone  []int64 // files without a row
	wrote int64   // the size of a record, if that is more than usual
}

// isPlain reports whether something of a place may be in the store.
func (s *Store) isPlain(at wire.Location) bool { return s.cfg.IsPlain != nil && s.cfg.IsPlain(at) }

// turn says when something was asked, for a comparison within a session. Between two sessions, the later one counts.
func (s *Store) turn(at time.Time) int64 { return int64(at.Sub(s.opened)) }

// cutsAt notes that everything from before is gone at a place and below it. Until forgets is called, rows from before can still be there.
func (s *Store) cutsAt(at wire.Location) (forgets func()) {
	is := &cut{at, time.Now()}
	for !time.Now().After(is.when) { // the clock of Windows goes in steps, and whoever asks after this has to have a later time
		time.Sleep(100 * time.Microsecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := 0
	for old < len(s.cuts) && is.when.Sub(s.cuts[old].when) > longestAnswer {
		old++
	}
	s.cuts = append(s.cuts[old:], *is)
	for file := range s.arriving {
		file.isCut = file.isCut || file.at.Connection == at.Connection && isIn(file.at.Path, at.Path)
	}
	s.left = append(s.left, is)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.left = slices.DeleteFunc(s.left, func(other *cut) bool {
			return other.at.Connection == at.Connection && isIn(other.at.Path, at.Path) && !other.when.After(is.when)
		})
	}
}

// isLeft reports whether a row should not be there any more.
func (s *Store) isLeft(at wire.Location, session, turn int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.left, func(c *cut) bool {
		return c.at.Connection == at.Connection && isIn(at.Path, c.at.Path) && (session < s.session || turn <= s.turn(c.when))
	})
}

// isPast reports whether an answer is from before something that has ended all at its place, or too old to say so.
func (s *Store) isPast(at wire.Location, asked time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if asked.Before(s.opened) || time.Since(asked) > longestAnswer {
		return true
	}
	for _, c := range s.cuts {
		if c.at.Connection == at.Connection && isIn(at.Path, c.at.Path) && !c.when.Before(asked) {
			return true
		}
	}
	return false
}

// comes notes that a file is on its way, or returns nil if the server was asked for it before something that has ended everything at its place.
func (s *Store) comes(at wire.Location, asked time.Time) *coming {
	if s.isPast(at, asked) {
		return nil
	}
	is := &coming{at: at}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.arriving[is] = true
	return is
}

// unclear is the error of a row that cannot be right.
func unclear(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errRecord}, args...)...)
}
