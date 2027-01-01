package volume

import (
	"cmp"
	"container/list"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the changes in memory, with the programs that have their files open, and every step of a version until it is whole. The
// tables are the truth: whoever changes a row reads it again in the same transaction, and puts that into memory before the next one.
//
// The order of the locks is: the turn of an edit, stepping, the lock of Common. Nobody calls Steps with one of them, but for Busy and Wake.

const (
	// againPause is how long the core waits until it tries again to write down what a program has closed already.
	againPause = time.Second
	// endLimit is how long programs have at the end of the engine to close what they write.
	endLimit = 5 * time.Second
	// deletedFor is how long what was deleted before it was sent can be put back, and expirePause how often somebody looks.
	deletedFor, expirePause = 7 * 24 * time.Hour, time.Hour
	// mostRounds is how often a call begins anew because the queue or another program was faster.
	mostRounds = 20
)

var (
	errOtherFile = wire.Errorf(wire.CodeChanged, "it is another file by now")
	errLeaving   = wire.Errorf(wire.CodeChanged, "it is just getting another name, or its folder is") // no program gets it, see hasLeft
	errFaster    = errors.New("another program was faster")                                           // no program gets it either, see begins
	errTooBusy   = wire.Errorf(wire.CodeInUse, "other programs change this file all the time")
	errLeft      = wire.Errorf(wire.CodeInternal, "the program that has written this was ended, or its folder was taken away, before it had closed the file")
)

// writes is what programs have written, for all volumes of an engine. The lock of Common guards what comes after isReady.
type writes struct {
	*Common
	with *Writing
	// stepping is held from the beginning of a transaction until memory has what it has changed.
	stepping stepLock
	isReady  atomic.Bool // memory has the changes that the last engine has left
	// moment is for the tests, which let somebody else come there: before a step has its turn, before and while it is written down, and before memory
	// knows it.
	moment func()

	heard    func(numbers ...int64) // see hears
	isEnding bool
	edits    map[int64]*edit // those that have a place, by the number of the row
	places   map[wire.Location]*edit
	folders  map[wire.Location]map[string]bool // the names of places
	files    map[string]*edit                  // by Node.File
	contents map[int64]*edit                   // by the file of the spool that is open
	readers  map[string]map[*handle]bool       // open files that get their content from the server, by Node.File

	// See overlay.go.
	own      map[wire.Location]map[string]own
	ownSince time.Time
	sent     map[wire.Location]map[string]sentFile
	sendings int // how often something in sent has changed
	// See numbers.go. touches are by the home of a place, touched has these homes by their rank with the last one at the end, and turn is the highest one.
	// taken are the numbers that nothing else gets, of files of a server that programs have given another name or have rewritten, and numbers has them in
	// their order.
	touches map[string]touch
	touched [2]*list.List
	turn    int
	taken   map[string]*list.Element
	numbers *list.List
	// forgotten has the folders whose lists do not count any more if they have begun before that.
	forgotten []forgotten
	leaving   []*leaving // what the queue is just deleting or giving another name, or was a moment ago, in the order in which it has begun, see hasLeft

	// See times.go. late are the steps whose answer was lost.
	timing  map[wire.Location]*timing
	late    map[wire.Location]*lateTime
	timedAt map[wire.Location]time.Time // the last one at a place at which another connection shows the file

	pairs   pairs
	volumes map[string]wire.Location     // in which programs can write or could, by their ids
	links   map[wire.Location]linkAnswer // see links.go
	made    map[pairKey]bool             // true for a file, false for a folder
}

// writing returns what the volumes share that are not read-only.
func (c *Common) writing(with *Writing) *writes {
	c.mu.Lock()
	if c.writes != nil {
		defer c.mu.Unlock()
		return c.writes
	}
	patiently := *with
	patiently.Steps = &patient{with.Steps, c}
	w := &writes{
		Common: c, with: &patiently,
		edits: map[int64]*edit{}, places: map[wire.Location]*edit{}, folders: map[wire.Location]map[string]bool{}, files: map[string]*edit{},
		contents: map[int64]*edit{}, readers: map[string]map[*handle]bool{}, own: map[wire.Location]map[string]own{},
		sent: map[wire.Location]map[string]sentFile{}, pairs: newPairs(), volumes: map[string]wire.Location{},
		links: map[wire.Location]linkAnswer{}, made: map[pairKey]bool{}, touches: map[string]touch{}, touched: [2]*list.List{list.New(), list.New()},
		taken: map[string]*list.Element{}, numbers: list.New(), timing: map[wire.Location]*timing{},
		late: map[wire.Location]*lateTime{}, timedAt: map[wire.Location]time.Time{},
	}
	w.stepping = newStepLock(w)
	c.writes = w
	c.mu.Unlock()
	with.Steps.Tell(w.told)
	go w.expires()
	return w
}

// stepLock is a lock for those who can have to wait for the disk or for each other. It is no Mutex, because the clock of the tests stands still while
// somebody waits for one of these.
type stepLock struct {
	writes *writes
	taken  chan struct{} // has room for one
}

func newStepLock(w *writes) stepLock { return stepLock{w, make(chan struct{}, 1)} }

func (l stepLock) Lock() {
	l.writes.passes()
	l.taken <- struct{}{}
}

func (l stepLock) Unlock() { <-l.taken }

func (w *writes) passes() {
	if w.moment != nil {
		w.moment()
	}
}

// hears lets somebody hear which changes have made a step here, or of any of them if there is no number. It must not wait.
func (w *writes) hears(heard func(numbers ...int64)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.heard = heard
}

func (w *writes) tells(numbers ...int64) {
	w.mu.Lock()
	heard := w.heard
	w.mu.Unlock()
	if heard != nil {
		heard(numbers...)
	}
}

// edit is a change in memory, with the open files that have its content. If it loses its place, they go on with it.
type edit struct {
	writes *writes
	// turn is held by whoever writes, or makes a version whole, from its first look until everything about it is written down. It has room
	// for one. Nobody waits for a server with it.
	turn chan struct{}

	// The lock of Common guards these.
	row  changes.Change
	file string // Node.File
	// isPlaced says that programs find it at row.At. Otherwise a program has deleted it, if it isNameless: then all goes with the last
	// close. Or something else has the place, and the next write begins a change under another name.
	isPlaced, isNameless bool
	// isReplaced says that something else has got its place, or is about to. That counts as long as nobody knows whether a deletion of it works.
	isReplaced  bool
	going       int // how many programs are just deleting it, see hasNoName
	handles     map[*handle]bool
	writers     map[*handle]bool // of the version that is being written: whether they have closed it since they have last written
	isClosed    bool             // the table says when it was closed, and that has to go before the next byte
	isAbandoned bool             // nobody knows whether one of its writers was done
	failed      error            // the version is incomplete, and so is every later write to it
	base        *changes.Base    // what the server had when the content came from there, or went there
	fetch       *fetch           // while the content is on its way
	size        int64
	at          *time.Time
	text        string      // the version that programs see
	isWeak      bool        // it is that of the server, and weak there, see Node
	mode        fs.FileMode // who can use the file at the server, as far as anybody knows, or will be able to
	count       int         // of its writes
	whole       shape       // how the last whole version looks, for when it was sent
	mine        []int64

	// content is held while somebody reads. To put another file here needs the turn, this one and the lock of Common.
	content sync.RWMutex
	f       spool.File
	n       int64 // its number
}

// shape is how a version looks for programs.
type shape struct {
	n    int64
	at   time.Time
	text string
}

func decimal(n int64) string { return strconv.FormatInt(n, 10) }

// isShown reports whether programs find the content of a change at its place. If nothing of it is left to send, they see what the server
// has.
func (e *edit) isShown() bool {
	return e.isPlaced && (e.row.Newest() != 0 || e.row.State == wire.ChangeKept)
}

// isOnlyHere reports whether the server has never had what programs find at the place of a change.
func (e *edit) isOnlyHere() bool {
	return e.isShown() && (e.row.Base == nil || e.row.State == wire.ChangeKept)
}

// isAsSent reports whether a server shows exactly what programs have open, because that was sent, and nothing else of it is left to send.
func (e *edit) isAsSent(is wire.Entry) bool {
	b := e.base
	return !e.isShown() && b != nil && b.Version != 0 && !b.IsWeak && !b.Unknown && sentFile{SentFile: changes.SentFile{Base: *b}}.isIt(is)
}

// hasNoName reports whether a program has deleted the file. If one is just doing that and the row has gone, that is why, unless something else
// has the place: others can hear of it before the program does.
func (e *edit) hasNoName() bool { return e.isNameless || !e.isPlaced && !e.isReplaced && e.going > 0 }

// isVersion reports whether an edit still has the content of a version that programs have seen. After a rename of the folder, a file that was
// sent has only its number as its version. What was fetched has a number of its own. The caller holds the lock.
func (e *edit) isVersion(text string) bool {
	sent := e.n
	if b := e.row.Base; b != nil && b.Version != 0 && e.n == e.row.Fetched {
		sent = b.Version
	}
	return e.writes.contents[e.n] == e && (text == e.text || text == textOf(sent))
}

// current is the number of the file with the newest content. A whole version can be a copy of what is still being written, see
// changes.Copied.
func (e *edit) current() int64 { return cmp.Or(e.row.Next, e.row.Whole, e.row.Fetched) }

// take waits for the turn.
func (e *edit) take(ctx context.Context) error {
	e.writes.passes()
	select {
	case e.turn <- struct{}{}:
		return nil
	default:
	}
	select {
	case e.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// isToSync reports whether somebody who closes a file, or only wants it on the disk, has to wait for that. What a program has written into a
// mapping comes through any open file, so a sync counts for whatever others have written. The caller holds the lock.
func (e *edit) isToSync(h *handle, isClose bool) bool {
	_, isWriter := e.writers[h]
	return isWriter || !isClose && e.row.Next != 0 && e.row.Next == e.n
}

// takeSynced waits for the turn of such a program. To write all of a large file to the disk takes long, so that comes before the turn: others
// only want to write a line, and the kernel locks the file while they wait.
func (e *edit) takeSynced(h *handle, isClose bool) {
	w := e.writes
	for {
		w.mu.Lock()
		isToSync, n := e.isToSync(h, isClose), e.n
		w.mu.Unlock()
		if isToSync {
			w.syncs(n)
		}
		_ = e.take(context.Background())
		if !isToSync || e.n == n {
			return
		}
		e.free() // another version has begun meanwhile
	}
}

// syncs writes a file of the spool to the disk. Whoever needs to know whether that works asks once more, because the answer stays the same.
func (w *writes) syncs(n int64) {
	if f, err := w.with.Spool.Open(n); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
}

func (e *edit) free() { <-e.turn }

// step runs a transaction. do returns the changes that it has touched, and the files that nobody needs any more. first is called with the
// lock of Common if all went well, before memory hears of it.
func (w *writes) step(do func(tx *sql.Tx) (touched, gone []int64, err error), first func()) error {
	w.stepping.Lock()
	defer w.stepping.Unlock()
	return w.steps(do, first)
}

// steps is step for whoever holds stepping.
func (w *writes) steps(do func(tx *sql.Tx) (touched, gone []int64, err error), first func()) error {
	var touched, gone []int64
	var now []*rowNow
	w.passes()
	err := w.with.DB.WriteTogether(func(tx *sql.Tx) (err error) {
		w.passes()
		if touched, gone, err = do(tx); err == nil {
			now, err = statesOf(tx, touched)
		}
		return err
	})
	if err != nil {
		return err
	}
	w.passes()
	w.mu.Lock()
	if first != nil {
		first()
	}
	w.knows(now, false)
	w.mu.Unlock()
	w.deletes(gone)
	if len(touched) > 0 {
		w.tells(touched...)
	}
	return nil
}

// rowNow is a row as the tables have it. isThere is false if it is gone.
type rowNow struct {
	number  int64
	isThere bool
	changes.Change
	version changes.Version // the newest, if nobody writes it
	sent    changes.SentFile
	isSent  bool // the base is ours, and the server has it
}

func statesOf(tx *sql.Tx, numbers []int64) (all []*rowNow, err error) {
	for _, n := range numbers {
		s := &rowNow{number: n}
		s.Change, err = changes.Get(tx, n)
		if wire.CodeOf(err) == wire.CodeNotFound && err != nil {
			all = append(all, s)
			continue
		}
		if err != nil {
			return nil, err
		}
		s.isThere = true
		if s.Whole != 0 {
			if s.version, err = changes.VersionOf(tx, s.Whole); err != nil {
				return nil, err
			}
		}
		if s.Base != nil && s.Base.Version != 0 {
			if s.sent, s.isSent, err = changes.SentAs(tx, s.Base.Version); err != nil && !errors.Is(err, changes.ErrSending) {
				return nil, err
			}
		}
		all = append(all, s)
	}
	return all, nil
}

// knows puts rows into memory. isDeleted says that a program has deleted those that are gone. The caller holds stepping and the lock.
func (w *writes) knows(all []*rowNow, isDeleted bool) {
	for _, s := range all { // first all places become free, because one can have that of another by now
		if e := w.edits[s.number]; e != nil && (!s.isThere || !s.HasPlace() || s.At != e.row.At) {
			w.leavesPlace(e)
			if !s.isThere || !s.HasPlace() {
				delete(w.edits, s.number)
				e.isNameless = !e.isReplaced && (isDeleted || s.isThere && s.State == wire.ChangeDeleted)
				if len(e.handles) == 0 { // its last program has left while the row went
					go w.whenFree(e, e.ends)
				}
			}
		}
	}
	for _, s := range all {
		if !s.isThere || !s.HasPlace() {
			continue
		}
		e := w.edits[s.number]
		if e == nil {
			e = w.newEdit(s.File)
			w.edits[s.number] = e
			e.size, e.at, e.text = s.version.Size, &s.version.MTime, textOf(s.Whole)
			e.whole = shape{s.Whole, s.version.MTime, e.text}
			e.base, e.isWeak = s.Base, false
		}
		if s.Mode != nil {
			e.mode = s.Mode.Bits
		}
		folder, name := folderAndName(s.At)
		if s.isSent && s.sent.At == s.At {
			f := sentFile{SentFile: s.sent, text: textOf(s.Base.Version)}
			// A replacement inherits the base of the file it covers. If the disk refuses the
			// replacement, programs see that file again and it must keep its own number.
			if s.sent.File == s.File {
				f.File = e.file
			}
			if e.whole.n == s.Base.Version {
				f.text = e.whole.text
			}
			w.hasSent(f)
			if e.row.Base == nil || e.row.Base.Version != s.Base.Version { // it was sent just now
				e.base = s.Base
				w.pairs.goesBy(s.Base.Version, *s.Base)
				if s.Base.IsOurs() { // and not a file of somebody else with which a program just begins, see HasTime
					w.pairs.brings(s.At, pair{base: *s.Base, seen: entryOf(*s.Base)}, s.Whole, s.Next)
				}
				// Whoever tells of it can come later, and the last list does not have it: it would be gone for a moment. But the rows can come late
				// too, and what has happened at the place since the sending counts more.
				if e.row.Whole == s.Base.Version && !w.own[folder][name].at.After(s.Since) {
					entry := entryOf(s.sent.Base)
					entry.Mode = uint32(cmp.Or(s.Base.Mode, e.mode))
					// The table has only the millisecond, and a list from the same one does not have the file either.
					at := s.Since.Add(time.Millisecond)
					if now := time.Now(); now.Before(at) {
						at = now
					}
					w.notes(s.At, own{entry: entry, at: at})
				}
			}
		}
		e.row = s.Change
		w.places[s.At], w.files[e.file], e.isPlaced, e.isNameless, e.isReplaced = e, e, true, false, false
		if w.folders[folder] == nil {
			w.folders[folder] = map[string]bool{}
		}
		w.folders[folder][name] = true
	}
}

func (w *writes) newEdit(file string) *edit {
	if w.files[file] != nil { // one that was tried again at another place, while the rest of its file goes on
		file = ownFile(file)
	}
	return &edit{writes: w, turn: make(chan struct{}, 1), file: file, handles: map[*handle]bool{}, writers: map[*handle]bool{}}
}

// ownFile is Node.File for a new file, or for one that has another content than the one at its place.
func ownFile(path string) string { return path + "\x00" + rand.Text() }

// leavesPlace says that programs do not find an edit any more. The caller holds the lock.
func (w *writes) leavesPlace(e *edit) {
	if w.places[e.row.At] == e {
		delete(w.places, e.row.At)
		folder, name := folderAndName(e.row.At)
		delete(w.folders[folder], name)
		if len(w.folders[folder]) == 0 {
			delete(w.folders, folder)
		}
	}
	if w.files[e.file] == e {
		delete(w.files, e.file)
	}
	e.isPlaced = false
}

// ready reads the changes that the last engine has left.
func (w *writes) ready(ctx context.Context) error {
	if w.isReady.Load() {
		return nil
	}
	w.stepping.Lock()
	defer w.stepping.Unlock()
	if w.isReady.Load() {
		return nil
	}
	var now []*rowNow
	var numbers []string
	var seen []changes.Seen
	var unseen map[wire.Location]time.Time
	err := w.with.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		if seen, unseen, err = changes.ReadSeen(tx); err != nil {
			return err
		}
		if numbers, err = changes.Numbers(tx); err != nil {
			return err
		}
		all, err := changes.All(tx)
		if err != nil {
			return err
		}
		rows := make([]int64, len(all))
		for i, c := range all {
			rows[i] = c.N
		}
		now, err = statesOf(tx, rows)
		return err
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pairs.loads(seen, unseen)
	w.reserves(numbers)
	w.knows(now, false)
	w.isReady.Store(true)
	return nil
}

// savesSeen writes down which versions programs have seen, for the next engine.
func (w *writes) savesSeen() error {
	if !w.isReady.Load() {
		return nil // no program has asked for anything, so the tables are right
	}
	w.mu.Lock()
	all := w.pairs.all()
	for i, is := range all { // see brings: the next engine can send what waits before it has read this
		if e := w.places[is.At]; is.Base != nil && e != nil && e.row.Whole != 0 && (is.Base.Version == 0 || is.Base.Version != e.row.Next) {
			all[i].Base, all[i].IsListed = &changes.Base{Version: e.row.Whole}, false
		}
	}
	w.mu.Unlock()
	return w.with.DB.WriteTogether(func(tx *sql.Tx) error { return changes.SaveSeen(tx, all) })
}

// hasNotSeen says that programs can have opened files in some folders until this moment, and that nobody knows which.
func (w *writes) hasNotSeen(folders ...wire.Location) error {
	if len(folders) == 0 {
		return nil
	}
	now := time.Now()
	w.mu.Lock()
	for _, at := range folders {
		w.pairs.unseen[at] = now
	}
	w.mu.Unlock()
	return w.with.DB.WriteTogether(func(tx *sql.Tx) error { return changes.SaveUnseen(tx, now, folders...) })
}

// reads puts a row into memory that somebody else has changed.
func (w *writes) reads(ctx context.Context, numbers ...int64) error {
	w.stepping.Lock()
	defer w.stepping.Unlock()
	return w.readsRows(ctx, nil, nil, numbers...)
}

// readsRows puts some rows into memory, with what a step has done at the server. first is called with the lock of Common right before that, also if the
// tables cannot be read. Both can be nil.
func (w *writes) readsRows(ctx context.Context, news *changes.News, first func(), numbers ...int64) error {
	var now []*rowNow
	err := w.with.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		now, err = statesOf(tx, numbers)
		return err
	})
	if err != nil {
		now = nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if first != nil {
		first()
	}
	isDeleted := func(s *rowNow) bool {
		e := w.edits[s.number]
		return news != nil && e != nil && slices.ContainsFunc(news.Gone, func(at wire.Location) bool {
			return at.Connection == e.row.At.Connection && isIn(e.row.At.Path, at.Path)
		})
	}
	var deleted, others []*rowNow
	for _, s := range now {
		if e := w.edits[s.number]; news != nil && e != nil && len(news.Gone) > 0 && (!s.isThere || !s.HasPlace()) {
			_, isReplaced := news.Came[e.row.At] // by a rename, also if its program has heard of an error
			e.isReplaced = e.isReplaced || isReplaced
		}
		if news != nil && w.isAhead(news, s) {
			continue
		} else if !s.isThere && isDeleted(s) {
			deleted = append(deleted, s)
		} else {
			others = append(others, s)
		}
	}
	if news != nil {
		w.takesPlace(news, now)
		w.takesTimes(news)
	}
	w.knows(deleted, true)
	w.knows(others, false)
	return err
}

// isAhead reports whether a row has gone along with a rename of which the queue has not told yet, because what it tells now is older. That comes in a moment
// and names the row too. With the new place alone, the file that the server had before would be at the old one until then. The caller holds the lock.
func (w *writes) isAhead(news *changes.News, s *rowNow) bool {
	e := w.edits[s.number]
	return e != nil && s.isThere && slices.ContainsFunc(w.leaving, func(step *leaving) bool {
		if len(step.places) != 2 || slices.Contains(news.Gone, step.places[0]) || !isIn(e.row.At.Path, step.places[0].Path) {
			return false
		}
		from, to := step.places[0], step.places[1]
		folder, name := folderAndName(from)
		return e.row.At.Connection == from.Connection && s.At == wire.Location{Connection: to.Connection, Path: to.Path + e.row.At.Path[len(from.Path):]} && !w.own[folder][name].isGone
	})
}

// takesPlace notes what a step of the queue has done at the server. The queue tells of it, and the program that has waited for it does too.
// Nobody knows who is first, and on a slow disk the queue can come when programs are several steps further. rows are the changes by now. The caller
// holds the lock.
func (w *writes) takesPlace(news *changes.News, rows []*rowNow) {
	for _, at := range news.Stayed {
		w.hasStayed(at, news.When)
	}
	var ours []sentFile // what has gone, as far as we have sent it
	for _, at := range news.Gone {
		if len(news.Came) == 0 { // or it goes along, see latesGo
			w.latesEnd(at, news.When)
		}
		w.anotherAt(at, news.When)
		folder, name := folderAndName(at)
		is := w.own[folder][name]
		isOld := is.at.After(news.When)
		if isOld && !is.isGone || w.isFrom(folder, news.When) {
			continue // something else is there by now, or its folder is another one
		}
		w.forgetsBelow(at, false, time.Now())
		if f, isOurs := w.sent[folder][name]; isOurs {
			ours = append(ours, f)
		}
		delete(w.sent[folder], name)
		w.sendings++
		if !isOld {
			w.notes(at, own{isGone: true, isTaken: true, at: news.When})
		}
	}
	for at, entry := range news.Came {
		w.anotherAt(at, news.When)
		folder, name := folderAndName(at)
		if w.own[folder][name].at.After(news.When) || w.isFrom(folder, news.When) {
			continue // as above. What has come to the place itself does not count: that is this folder, and somebody else has told of it already
		}
		if entry.Kind == wire.Folder {
			w.forgetsBelow(at, true, time.Now())
		} else if e := w.places[at]; e != nil && len(news.Gone) == 0 { // the version before it can have had others
			entry.Mode = cmp.Or(entry.Mode, uint32(e.mode))
		}
		if len(news.Gone) == 0 {
			w.latesEnd(at, news.When)
		}
		w.notes(at, own{entry: entry, at: news.When})
		if now, isKnown := w.sent[folder][name]; len(news.Gone) == 0 || entry.Kind == wire.Folder || w.sent[folder] == nil || isKnown && now.isIt(entry) {
			continue
		}
		// It is still our file under its new name, also if the program has not waited for that. Otherwise it would have another time and number.
		hasStayed := func(s *rowNow) bool { return s.isThere && s.HasPlace() && slices.Contains(news.Gone, s.At) } // then this is another file, see changes.Moved
		if len(ours) == 1 && ours[0].isIt(entry) && !slices.ContainsFunc(rows, hasStayed) {
			ours[0].At = at
			w.sent[folder][name] = ours[0]
		} else { // the table knows it
			delete(w.sent, folder)
			w.sendings++
		}
	}
}

// follows puts what a step has done into memory. If the tables cannot be read, that is tried again, because the step has happened. first is as in readsRows.
func (w *writes) follows(news *changes.News, first func()) error {
	w.stepping.Lock()
	defer w.stepping.Unlock()
	err := w.readsRows(context.Background(), news, first, news.Changes...)
	if err != nil && !w.isOver() {
		time.AfterFunc(againPause, func() { w.told(changes.News{Changes: news.Changes}) })
	}
	return err
}

// isOver reports whether the engine ends.
func (w *writes) isOver() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.refusal == errStopping
}

// told is for Steps.Tell, and for whatever else changes rows outside of this file.
func (w *writes) told(news changes.News) {
	w.touchesAfter(&news)
	err := w.follows(&news, nil)
	w.deletes(news.Files)
	if err != nil {
		return
	}
	w.mu.Lock()
	var idle []*edit
	for _, n := range news.Changes {
		if e := w.edits[n]; e != nil && e.isUnused() && !e.isShown() {
			idle = append(idle, e)
		}
	}
	w.mu.Unlock()
	for _, e := range idle {
		w.whenFree(e, e.ends)
	}
	if len(news.Changes) > 0 {
		w.tells(news.Changes...)
	}
}

// whenFree does something with the turn of an edit, at once if it is free.
func (w *writes) whenFree(e *edit, do func()) {
	select {
	case e.turn <- struct{}{}:
		defer e.free()
		do()
	default:
		go func() {
			e.turn <- struct{}{}
			defer e.free()
			do()
		}()
	}
}

// deletes takes files of the spool away that have no row any more. One that programs have open waits for the last of them, because its
// content can still be needed.
func (w *writes) deletes(gone []int64) {
	for _, n := range gone {
		w.mu.Lock()
		e := w.contents[n]
		if e != nil {
			e.mine = append(e.mine, n)
		}
		w.mu.Unlock()
		if e == nil {
			_ = w.with.Spool.Delete(n) // or the next start does it
		}
	}
}

// puts puts another file under the open files of an edit, or none. The caller has the turn.
func (e *edit) puts(f spool.File, n int64) {
	w := e.writes
	w.passes()
	e.content.Lock()
	w.mu.Lock()
	old, was := e.f, e.n
	e.f, e.n = f, n
	if w.contents[was] == e {
		delete(w.contents, was)
	}
	if n != 0 {
		w.contents[n] = e
	}
	var gone []int64
	e.mine = slices.DeleteFunc(e.mine, func(mine int64) bool {
		if mine == was && mine != n {
			gone = append(gone, mine)
		}
		return mine == was && mine != n
	})
	w.mu.Unlock()
	e.content.Unlock()
	if old != nil {
		old.Close()
	}
	w.deletes(gone)
}

// opens makes sure that the open files of an edit have its content.
func (e *edit) opens(ctx context.Context) error {
	if err := e.take(ctx); err != nil {
		return err
	}
	defer e.free()
	return e.isOpen(ctx)
}

// isOpen is opens for whoever has the turn.
func (e *edit) isOpen(ctx context.Context) error {
	w := e.writes
	var path string
	for range 3 {
		w.mu.Lock()
		number, n, isPlaced := e.current(), e.row.N, e.isPlaced
		path = e.row.At.Path
		if e.f == nil {
			w.contents[number] = e // as in begin
		}
		w.mu.Unlock()
		if e.f != nil {
			return nil
		}
		f, err := w.with.Spool.Open(number)
		if err == nil {
			e.puts(f, number)
			w.attaches(e)
			return nil
		}
		w.mu.Lock()
		if delete(w.contents, number); !isPlaced && errors.Is(err, fs.ErrNotExist) { // it was deleted before this one could have it
			err = errFaster
		}
		w.mu.Unlock()
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := w.reads(ctx, n); err != nil { // it can have been sent a moment ago
			return err
		}
	}
	return wire.Errorf(wire.CodeInternal, "the content of %q is not on this computer any more", path)
}

// attaches lets those read what is on this computer who have the same version of the file open from the server.
func (w *writes) attaches(e *edit) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for h := range w.readers[e.file] {
		if h.node.IsWeak { // it can be another content
			continue
		}
		delete(w.readers[e.file], h)
		h.edit, e.handles[h] = e, true
		go h.reader.Close()
	}
	if len(w.readers[e.file]) == 0 {
		delete(w.readers, e.file)
	}
}

// withRoom does something on the disk of this computer. If there is no room, what was deleted goes, the oldest first, but no more than is
// needed, and nothing if that is not enough: it can still be put back, and this computer has the only copy. What only those keep who have not read it for a while
// goes before that, because the server has it.
func (w *writes) withRoom(do func() error) error {
	for isRefused := false; ; {
		err := do()
		var full *spool.FullError
		// What is missing stays so, whatever goes.
		if !errors.As(err, &full) || errors.Is(err, spool.ErrMissing) || full.OfDisk && isRefused {
			return err
		}
		if w.sparesOne() {
			continue
		}
		isRefused = full.OfDisk
		var gone []int64
		failed := w.with.DB.WriteTogether(func(tx *sql.Tx) (err error) {
			gone, err = changes.Oldest(tx, full.Missing, w.with.Spool.Frees)
			return err
		})
		if failed != nil || len(gone) == 0 {
			return err
		}
		w.deletes(gone)
		w.tells()
	}
}

// spare returns the edits of which all was sent, and whose content is here only for open files that rest. The one that has rested longest is the first. The caller
// holds the lock.
func (w *writes) spare() (all []*edit) {
	for n, e := range w.contents {
		if n == e.n && !e.isPlaced && len(e.handles) > 0 && e.isUnused() && slices.Contains(e.mine, n) {
			all = append(all, e)
		}
	}
	last := func(e *edit) (at time.Time) {
		for h := range e.handles {
			if h.rested.After(at) {
				at = h.rested
			}
		}
		return at
	}
	slices.SortFunc(all, func(a, b *edit) int { return last(a).Compare(last(b)) })
	return all
}

// sparesOne takes the content of one of them away, and reports whether there was one. Whoever reads on there gets an error.
func (w *writes) sparesOne() bool {
	w.mu.Lock()
	all := w.spare()
	w.mu.Unlock()
	for _, e := range all {
		select {
		case e.turn <- struct{}{}:
		default: // the caller can have the turn of another one, so nobody waits here
			continue
		}
		w.mu.Lock()
		isSpare := slices.Contains(w.spare(), e) // or somebody has read on meanwhile
		w.mu.Unlock()
		if isSpare {
			e.puts(nil, 0)
		}
		e.free()
		if isSpare {
			return true
		}
	}
	return false
}

// MakesRoom implements Writable.
func (w *writable) MakesRoom() error {
	return w.writes.withRoom(func() error {
		if w.with.Spool.Room() < 1 {
			return &spool.FullError{Missing: 1}
		}
		return nil
	})
}

// baseFor is the version that a program may replace, if the server has something at the place: the one that it has seen, or if it has seen
// none, what the server has. The caller holds the lock.
func (w *writes) baseFor(by Program, at wire.Location, server *changes.Base) *changes.Base {
	if server == nil {
		return nil
	}
	if p := w.pairs.of(by, at); p != nil {
		if p.isIt(*server) {
			return server // which can have a hash
		}
		return new(p.base)
	}
	// It can have read an older version. The time of the file says nothing about that: whoever has copied another one there can have kept it.
	if by != (Program{}) && !server.IsOurs() && w.pairs.canHaveLost(by, at, server.MTime) {
		return &changes.Base{Size: server.Size, MTime: server.MTime, Unknown: true}
	}
	return server
}

// write lets an open file change the content. empties says that nothing of the content stays. The caller has the turn.
func (e *edit) write(ctx context.Context, h *handle, empties bool, do func(f spool.File) error) error {
	w := e.writes
	if h.failed != nil {
		return h.failed
	}
	for range mostRounds {
		w.mu.Lock()
		_, isWriter := e.writers[h]
		isDone := !isWriter
		for _, hasClosed := range e.writers {
			isDone = isDone && hasClosed
		}
		failed, isPlaced, isNameless, isAbandoned, next, n := e.failed, e.isPlaced, e.hasNoName(), e.isAbandoned, e.row.Next, e.row.N
		isClosed, at := e.isClosed, e.row.At
		w.mu.Unlock()
		if h.isOpening && (failed != nil || !isPlaced) {
			return errFaster
		}
		var err error
		switch isNew := next != 0 && next != e.n; {
		case failed != nil:
			return failed
		case isNameless:
			err = e.ownCopy(ctx, empties)
		case !isPlaced:
			err = e.divert(ctx, h.volume, empties)
		case next != 0 && !isNew && isDone && isAbandoned:
			e.breaks(wire.ChangeInterrupted, errLeft)
			if h.isOpening {
				return errFaster // it wants to empty or to cut the good one, and has nothing of the half yet
			}
			return errLeft
		case next == 0, isNew, isDone:
			err = e.begin(ctx, h, empties, next != 0 && !isNew)
		case isClosed:
			err = w.step(func(tx *sql.Tx) (_, _ []int64, err error) { return []int64{n}, nil, changes.Written(tx, n) }, func() { e.isClosed = false })
		}
		if wire.CodeOf(err) == wire.CodeNotFound && err != nil { // the queue was faster
			// If a program is just deleting the file, that knows in a moment that it has. Without this, it would look as if something else had the place.
			if err := w.whenKnown(ctx, func() error { return w.hasLeft(at, time.Now()) }); err != nil {
				return err
			}
			if err := w.reads(ctx, n); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				h.failed = err
			}
			return err
		}
		w.mu.Lock()
		if e.writers[h] = false; empties || isWriter {
			e.isAbandoned = false // nothing of what was left is there any more, or this one goes on, and says when all of it is whole
		}
		w.mu.Unlock()
		if err := w.withRoom(func() error { return do(e.f) }); err != nil {
			e.breaks(wire.ChangeIncomplete, err)
			return err
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if e.count++; !strings.HasPrefix(e.text, ours) {
			w.rewrites(e.file)
		}
		e.isWeak = false
		h.read = nil // from here on it goes by what it has written itself
		e.size, e.at, e.text = e.f.Size(), new(e.f.Time()), fmt.Sprintf("%s.%d", textOf(e.n), e.count)
		if e.isPlaced {
			w.pairs.sees(h.by, h.at, pair{base: changes.Base{Version: e.n}})
		}
		return nil
	}
	return errTooBusy
}

// version is what is being written, when all of it is on the disk.
func (e *edit) version() changes.Version {
	return changes.Version{N: e.n, Size: e.f.Size(), MTime: e.f.Time(), ClosedAt: new(time.Now())}
}

// begin makes the file for a new version. If isDone, the last one is whole: each of its writers has closed it, and only the kernel has not
// let go of them yet.
func (e *edit) begin(ctx context.Context, h *handle, empties, isDone bool) error {
	w := e.writes
	how := changes.Beginning{Empty: empties}
	if isDone {
		if err := e.f.Sync(); err != nil {
			e.breaks(wire.ChangeIncomplete, err)
			return err
		}
		how.Closed = new(e.version())
	}
	w.mu.Lock()
	n, last := e.row.N, shape{e.n, time.Time{}, e.text}
	// If the server has it from a program here, everybody here has seen that, see brings, whatever this one has read of the file before. Only a program that
	// empties the file can replace what somebody else has saved since: if it has seen that, its pair says so.
	isOurs := e.base != nil && e.base.IsOurs()
	if !isOurs {
		how.Rebase = h.read
	}
	// What is appended goes to the end of what is there, whatever the program has read. And what it has seen at another place says nothing about this file.
	hasRead := h.read != nil && isOurs && h.read.Version == e.base.Version
	if h.how.Append || isOurs && !empties || hasRead || how.Rebase == nil && h.at != e.row.At {
		how.Rebase = e.base
	}
	if how.Rebase == nil {
		how.Rebase = w.baseFor(h.by, h.at, e.base)
		// It can have seen a newer version through another open file. What it saves here still has the content of the one before.
		if seen := how.Rebase; !empties && seen != nil && seen.MTime != nil && e.base.MTime != nil && (seen.Size != e.base.Size || !isSameTime(seen.MTime, e.base.MTime)) {
			how.Rebase = &changes.Base{Size: e.base.Size, MTime: e.base.MTime, Unknown: true}
		}
	}
	if how.Known = e.row.Base; how.Known != nil {
		how.Sent = how.Known.Version
	}
	w.mu.Unlock()
	var b changes.Begun
	err := w.step(func(tx *sql.Tx) (_, _ []int64, err error) {
		if hasOtherTime(tx, n, how.Known) {
			return nil, nil, errOtherTime
		}
		b, err = changes.Next(tx, n, how, time.Now())
		return []int64{n}, b.Gone, err
	}, func() {
		if isDone {
			e.whole = last
			e.whole.at = how.Closed.MTime
		}
		w.contents[b.Version] = e // before it is made, because somebody can delete the file until then, and this one goes on with it
		clear(e.writers)
		e.isClosed, e.isAbandoned, e.count = false, false, 0
	})
	if errors.Is(err, errOtherTime) {
		if err := w.waitsAMoment(ctx); err != nil {
			return err
		}
		return e.begin(ctx, h, empties, isDone)
	}
	if err != nil {
		return err
	}
	if b.From == b.Version && e.n == b.Version { // it goes on in the fetched file
		return nil
	}
	// The row can have forgotten what the content is: when somebody wanted to empty the file, and the disk has refused the new one.
	f, err := w.makes(ctx, b.Version, e.from(empties))
	if err != nil {
		w.mu.Lock()
		delete(w.contents, b.Version)
		w.mu.Unlock()
		w.untilDone(e, func() error {
			if e.n == b.Version { // the next write has got the same number, and has made the file
				return nil
			}
			err := w.step(func(tx *sql.Tx) (_, gone []int64, err error) {
				gone, err = changes.NotBegun(tx, n, b.Version)
				return []int64{n}, gone, err
			}, nil)
			w.with.Steps.Wake() // as in breaks
			return err
		})
		return err
	}
	e.puts(f, b.Version)
	w.attaches(e)
	return nil
}

// makes makes a file of the spool with the content of another one, or an empty one if from is 0.
func (w *writes) makes(ctx context.Context, n, from int64) (f spool.File, err error) {
	err = w.withRoom(func() (err error) {
		if from == 0 {
			f, err = w.with.Spool.Make(n)
		} else {
			f, err = w.with.Spool.Copy(ctx, n, from)
		}
		return err
	})
	return f, err
}

// ownCopy gives a file that was deleted a content of its own, because the last whole one can still come back.
func (e *edit) ownCopy(ctx context.Context, empties bool) error {
	w := e.writes
	w.mu.Lock()
	isOwn := slices.Contains(e.mine, e.n)
	w.mu.Unlock()
	if isOwn {
		return nil
	}
	var n int64
	err := w.with.DB.WriteTogether(func(tx *sql.Tx) (err error) {
		n, err = changes.Reserve(tx) // nothing names it, so the next start takes the row away
		return err
	})
	if err != nil {
		return err
	}
	f, err := w.makes(ctx, n, e.from(empties))
	if err != nil {
		return err
	}
	e.puts(f, n)
	w.mu.Lock()
	defer w.mu.Unlock()
	e.mine = append(e.mine, n)
	return nil
}

// from is the file whose content a new one needs. A new change has none.
func (e *edit) from(empties bool) int64 {
	if empties {
		return 0
	}
	return e.n
}

// divert begins a change under another name, because something else has the place by now.
func (e *edit) divert(ctx context.Context, through *writable, empties bool) error {
	w := e.writes
	var begun changes.Change
	for number := 1; ; number++ {
		began := time.Now()
		w.mu.Lock()
		was, file := e.row, e.file
		w.mu.Unlock()
		above, name := split(was.At.Path)
		at := was.At
		at.Path = join(above, changes.ConflictNameUpTo(w.Common.files.Room(at).longest(), name, began, number))
		_, isInside := through.inside(at)
		w.mu.Lock()
		isTaken := w.isTaken(at) // the tables know only what was not sent yet
		w.mu.Unlock()
		if isTaken && number < 1000 {
			continue
		}
		err := w.step(func(tx *sql.Tx) (_, _ []int64, err error) {
			var beside []string // and not those of before, because programs can have taken them away since
			if isInside {
				beside = through.neighbours(at)
			}
			err = cmp.Or(w.with.Steps.Busy(tx, at, true), w.hasLeft(at, began))
			if err == nil && w.placeOf(e) != was.At {
				err = errOtherFile
			}
			if err == nil {
				begun, err = changes.Begin(tx, changes.New{Volume: was.Volume, At: at, IgnoreCase: was.IgnoreCase, File: ownFile(file), Neighbours: beside, Empty: true, Mode: was.Mode,
					IsKept: was.State == wire.ChangeKept, IsUntold: true})
			}
			return nil, nil, err
		}, nil)
		if wire.CodeOf(err) == wire.CodeExists && err != nil && number < 1000 {
			continue
		}
		if (errors.Is(err, errOtherFile) || errors.Is(err, errLeaving)) && ctx.Err() == nil { // in a moment memory knows where the folder is
			time.Sleep(10 * time.Millisecond)
			number--
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	f, err := w.makes(ctx, begun.Next, e.from(empties))
	if err != nil {
		w.untilDone(e, func() error {
			return w.step(func(tx *sql.Tx) (_, gone []int64, err error) {
				if gone, err = changes.NotBegun(tx, begun.N, begun.Next); err != nil {
					return nil, nil, err
				}
				more, err := changes.Left(tx, begun.N)
				return nil, append(gone, more...), err
			}, nil)
		})
		return err
	}
	e.puts(f, begun.Next)
	defer w.tells(begun.N)
	w.stepping.Lock()
	defer w.stepping.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	maps.DeleteFunc(e.writers, func(_ *handle, hasClosed bool) bool { return hasClosed }) // of the version before; it can have the file open for days
	e.row, e.file, e.isWeak, e.base = begun, begun.File, false, nil
	w.edits[begun.N] = e
	w.knows([]*rowNow{{number: begun.N, isThere: true, Change: begun}}, false)
	return nil
}

// breaks says that the version that is being written will never be whole. It becomes a change of its own, and whoever has the file open goes
// along with it. The caller has the turn.
func (e *edit) breaks(as wire.ChangeState, why error) {
	w := e.writes
	w.mu.Lock()
	e.failed = cmp.Or(e.failed, why)
	n, isNameless := e.row.N, e.hasNoName()
	w.mu.Unlock()
	if isNameless {
		return
	}
	size, at := e.f.Size(), e.f.Time()
	go w.syncs(e.n) // what is there stays in the list, also after a failure of the power
	w.untilDone(e, func() error {
		var left changes.Change
		err := w.step(func(tx *sql.Tx) (_, gone []int64, err error) {
			if left, gone, err = changes.Broken(tx, n, as, reasonOf(why), time.Now()); err == nil && left.N != 0 {
				err = changes.Ended(tx, left.Whole, size, at)
			}
			return []int64{n}, gone, err
		}, func() {
			w.leavesPlace(e)
			if before := e.row.Base; e.row.Whole != 0 {
				w.pairs.goesBy(e.row.Next, changes.Base{Version: e.row.Whole})
			} else if before != nil {
				w.pairs.goesBy(e.row.Next, *before)
			}
			if w.edits[n] == e { // what is left of the change is another file for programs
				delete(w.edits, n)
			}
			e.file, e.isWeak, e.text = ownFile(e.file), true, e.text+half // the kernel forgets what it has of it then
		})
		if err == nil && left.N != 0 {
			w.tells(left.N)
		}
		if err != nil && wire.CodeOf(err) == wire.CodeNotFound { // a program has just deleted it, and whoever looks again must not find it here
			err = w.reads(context.Background(), n)
		}
		if err != nil {
			return err
		}
		w.with.Steps.Wake() // the whole one before it does not wait for this one any more
		e.ends()            // if this was not the first try
		return nil
	})
}

// untilDone writes something down, and tries again each second until that works. At the end of the engine, the next one finds out. The caller
// has the turn of the edit, and keeps it only for the first try.
func (w *writes) untilDone(e *edit, do func() error) {
	if do() == nil {
		return
	}
	go func() {
		for isDone := false; !isDone; {
			time.Sleep(againPause)
			isOver := w.isOver()
			e.turn <- struct{}{}
			isDone = do() == nil || isOver
			e.free()
		}
	}()
}

// closes is Flush, or without isClose Sync.
func (e *edit) closes(h *handle, isClose bool) error {
	w := e.writes
	e.takeSynced(h, isClose)
	defer e.free()
	w.mu.Lock()
	isToSync := e.isToSync(h, isClose)
	failed, isNameless, n := cmp.Or(h.failed, e.failed), e.hasNoName(), e.row.N
	w.mu.Unlock()
	switch {
	case h.failed != nil:
		return h.failed
	case !isToSync:
		return nil
	case failed != nil:
		return failed
	case isNameless:
		return nil
	}
	err := e.f.Sync()
	if err == nil && isClose {
		err = w.step(func(tx *sql.Tx) (_, _ []int64, err error) {
			if err = changes.Closed(tx, n, e.version()); wire.CodeOf(err) == wire.CodeNotFound && err != nil {
				err = nil // it was deleted meanwhile
			}
			return []int64{n}, nil, err
		}, func() { e.writers[h], e.isClosed = true, true })
	}
	if err != nil {
		e.breaks(wire.ChangeIncomplete, err)
	}
	return err
}

// leaves says that an open file is closed. The caller has the turn.
func (e *edit) leaves(h *handle, isAbandoned bool) {
	w := e.writes
	w.mu.Lock()
	_, isWriter := e.writers[h]
	delete(e.writers, h)
	e.isAbandoned = e.isAbandoned || isWriter && isAbandoned
	isLast := isWriter && len(e.writers) == 0
	w.mu.Unlock()
	if isLast {
		w.untilDone(e, e.finish)
	}
	w.mu.Lock()
	delete(e.handles, h)
	w.mu.Unlock()
	e.ends()
}

// finish makes a version whole whose last writer has gone, unless another one has begun to write or has done it already.
func (e *edit) finish() error {
	w := e.writes
	w.mu.Lock()
	isOver := len(e.writers) > 0 || e.failed != nil || e.isNameless || !e.isPlaced || e.row.Next == 0 || e.row.Next != e.n
	isAbandoned, n := e.isAbandoned, e.row.N
	w.mu.Unlock()
	if isOver {
		return nil
	}
	defer e.ends() // if this was not the first try
	if isAbandoned {
		e.breaks(wire.ChangeInterrupted, errLeft)
		return nil
	}
	begin := time.Now()
	if err := e.f.Sync(); err != nil {
		e.breaks(wire.ChangeIncomplete, err)
		return nil
	}
	v := e.version()
	err := w.step(func(tx *sql.Tx) (_, gone []int64, err error) {
		gone, err = changes.Whole(tx, n, v, time.Now())
		return []int64{n}, gone, err
	}, func() { e.whole = shape{v.N, v.MTime, e.text} })
	if err != nil && wire.CodeOf(err) != wire.CodeNotFound {
		return err
	}
	if time.Since(begin) > changes.Settle/4 { // the disk is slow, and the program has its answer only now
		w.with.Steps.Hold(n)()
	}
	w.with.Steps.Wake()
	return nil
}

// isUnused reports whether no program seems to have an edit open any more, see File.Rests. The caller holds the lock.
func (e *edit) isUnused() bool {
	for h := range e.handles {
		if h.rested.IsZero() {
			return false
		}
	}
	return true
}

// ends is for an edit that no program has open any more, or only some that rest. Those keep the content, and not the place. The caller has the turn.
func (e *edit) ends() { e.writes.untilDone(e, e.end) }

func (e *edit) end() error {
	w := e.writes
	w.stepping.Lock()
	defer w.stepping.Unlock()
	w.mu.Lock()
	n, isPlaced, row := e.row.N, e.isPlaced, e.row
	isOpen, isUnused := len(e.handles) > 0, e.isUnused()
	isKept := isOpen && (e.isShown() || e.fetch != nil) // those that rest read what is not sent yet, as everybody does
	w.mu.Unlock()
	if !isUnused || isKept || isPlaced && row.Next != 0 && row.Next == e.n { // finish still tries
		return nil
	}
	if !isOpen {
		e.puts(nil, 0)
	}
	if isPlaced && (row.Fetched != 0 || row.Whole == 0 || row.Next != 0) {
		err := w.steps(func(tx *sql.Tx) (_, gone []int64, err error) {
			never, err := changes.NotBegun(tx, n, row.Next) // its file was never made
			if err != nil {
				return nil, nil, err
			}
			gone, err = changes.Left(tx, n)
			return []int64{n}, append(never, gone...), err
		}, nil)
		if err != nil {
			return err
		}
	}
	if isOpen {
		return nil
	}
	w.mu.Lock()
	gone := e.mine
	e.mine = nil
	w.mu.Unlock()
	w.deletes(gone)
	return nil
}

// expires forgets what was deleted long ago.
func (w *writes) expires() {
	for {
		w.mu.Lock()
		refused := w.refused
		w.mu.Unlock()
		if w.isOver() {
			return
		}
		var gone []int64
		err := w.with.DB.WriteTogether(func(tx *sql.Tx) (err error) {
			gone, err = changes.Expired(tx, time.Now().Add(-deletedFor))
			return err
		})
		if err == nil && len(gone) > 0 {
			w.deletes(gone)
			w.tells()
		}
		timer := time.NewTimer(expirePause)
		select {
		case <-timer.C:
		case <-refused:
			timer.Stop()
			timer = time.NewTimer(againPause) // the computer sleeps, or the engine ends
			<-timer.C
		}
		timer.Stop()
	}
}

// ending refuses every new open for writing, and gives programs a moment to close what they have open.
func (c *Common) ending(ctx context.Context) {
	c.mu.Lock()
	w := c.writes
	if w != nil {
		w.isEnding = true
	}
	c.mu.Unlock()
	if w == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, endLimit)
	defer cancel()
	for {
		w.mu.Lock()
		isWritten := false
		for _, e := range w.edits {
			isWritten = isWritten || e.row.Next != 0
		}
		w.mu.Unlock()
		if !isWritten {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}
