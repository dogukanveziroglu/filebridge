package volume

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// writeSteps is the queue for the tests of the core: it does what Steps promises, at the server in memory and in the real tables. It sends
// nothing by itself, see send.
type writeSteps struct {
	t      *testing.T
	server *coreServer
	db     *state.DB
	spool  *testspool.Spool

	mu          sync.Mutex
	ignoresCase bool
	slash       string // see Slash
	keepsNone   bool   // the server says yes to permissions, and gives every file the usual ones
	timeless    bool   // it cannot set the time of a file that is there
	timed       func() // happens once, as soon as it has set one, and before anybody knows that; can be nil
	timesSet    int
	arrivesIn   *time.Duration                  // happens once: the answer to a new time is lost, and the server does it after so long
	hasNoAnswer bool                            // happens once: nobody can ask whether it has a new time
	noTime      error                           // happens once: why it does not set one, and it will not do that later either
	busy        map[string]bool                 // places at which another transfer works
	shut        error                           // the gate
	before      func()                          // happens once, right before the next step for a program
	leaves      func()                          // happens once, as soon as nobody can begin anything any more in a folder that a step takes away
	asked       func()                          // happens once, when the core asks about case: between its look at a place and its own step there
	stops       func(ctx context.Context) error // in place of Stop; can be nil
	arrives     func()                          // happens once, as soon as a step waits for a version that is complete at the server and only gets its name
	woken       int
	held, freed int                           // how often the queue had to leave a change alone, and could go on
	lets        func()                        // happens each time when nobody holds a change back any more; can be nil
	holds       map[int64]int                 // those that it has to leave alone at the moment
	trash       map[string]string             // what was deleted at the server, by the place where it was
	halfway     func()                        // happens once in a rename over a file, when the old one has gone and the new one does not have the name yet
	between     map[wire.Location]*wire.Entry // both places of such a rename until its end
	kept        []keptFile
	keepsAll    bool // also the file that a version of ours has replaced, as in internal/queue
	// The model hears of each content that goes there, because somebody has replaced or deleted it. Both can be nil.
	replaces func(path, old, by string)
	deletes  func(path, old string)
	sentAs   func(text string, mode fs.FileMode)       // each content that goes there, and who may read it; can be nil
	diverts  func(path, is string, base *changes.Base) // where somebody else has changed the file, so a version has got the name of a conflict; can be nil
	told     func(changes.News)

	// isExact lets the steps do more of what internal/queue does: as long as one works, nobody else begins anything at its places. A program that
	// deletes only a change hears of it if that has gone or has another place by now. And nothing is sent that has to be left alone.
	isExact bool

	links      map[string]bool // what is a link at the server. What it leads to is there too, as the server shows it
	untold     error           // why the server does not say what is a link
	linksAsked int
}

var _ Steps = (*writeSteps)(nil)

// emptyTables is a database in which nothing has happened yet. Most of the time of a short test would go into making its tables.
var emptyTables = sync.OnceValue(func() []byte {
	folder, err := os.MkdirTemp("", "")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(folder)
	db, err := state.Open(folder)
	if err == nil {
		err = db.Close()
	}
	if err != nil {
		panic(err)
	}
	all, err := os.ReadFile(filepath.Join(folder, "state.db"))
	if err != nil {
		panic(err)
	}
	return all
})

func newWriteSteps(t *testing.T, server *coreServer) *writeSteps {
	t.Helper()
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "state.db"), emptyTables(), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := state.Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &writeSteps{t: t, server: server, db: db, spool: testspool.New(), busy: map[string]bool{}, links: map[string]bool{}, trash: map[string]string{}, told: func(changes.News) {}}
}

// writing is what a volume needs so that programs can write.
func (s *writeSteps) writing() *Writing {
	return &Writing{DB: s.db, Spool: s.spool, Steps: s, MayWrite: func(wire.Location) error { return nil }, KnowsModes: func(wire.Location) bool { return !s.server.knowsNoModes }, IsKept: func(name string) bool { return strings.HasPrefix(name, ".~lock.") }}
}

func (s *writeSteps) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *writeSteps) IgnoresCase(context.Context, wire.Location) (bool, error) {
	s.mu.Lock()
	ignoresCase, asked := s.ignoresCase, s.asked
	s.asked = nil
	s.mu.Unlock()
	if asked != nil {
		asked()
	}
	return ignoresCase, nil
}

func (s *writeSteps) Slash(context.Context, wire.Location) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.slash, s.shut
}

func (s *writeSteps) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	s.mu.Lock()
	isLink, err := s.links[at.Path], cmp.Or(s.shut, s.untold)
	s.linksAsked++
	s.mu.Unlock()
	if err == nil {
		err = s.server.answers(ctx, at.Path, answerLimit)
	}
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	if err == nil && (s.server.files[at.Path] == nil && !s.server.dead[at.Path] || child != "" && s.server.files[join(at.Path, child)] == nil) {
		err = missing(at.Path)
	}
	return isLink && err == nil, err
}

func (s *writeSteps) Busy(_ *sql.Tx, at wire.Location, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for path := range s.busy {
		if at.Path == path || strings.HasPrefix(at.Path, path+"/") || strings.HasPrefix(path, at.Path+"/") {
			return wire.Errorf(wire.CodeInUse, "another transfer works at %q", path)
		}
	}
	return nil
}

func (s *writeSteps) Wake() { s.set(func() { s.woken++ }) }

func (s *writeSteps) Hold(change int64) (free func()) {
	s.set(func() {
		if s.held++; s.holds == nil {
			s.holds = map[int64]int{}
		}
		s.holds[change]++
	})
	return func() {
		isFree := false
		s.set(func() {
			s.freed++
			s.holds[change]--
			isFree = s.holds[change] == 0
		})
		if isFree && s.lets != nil {
			s.lets()
		}
	}
}

func (s *writeSteps) Tell(told func(changes.News)) { s.set(func() { s.told = told }) }

func (s *writeSteps) Stop(ctx context.Context, _ int64) error {
	s.waits()
	if s.stops != nil {
		return s.stops(ctx)
	}
	return nil
}

// waits is for a step that gives up a sending. Nobody can stop a version that is complete at the server, so it gets its name first.
func (s *writeSteps) waits() (hasArrived bool) {
	s.mu.Lock()
	arrives := s.arrives
	s.arrives = nil
	s.mu.Unlock()
	if arrives != nil {
		arrives()
	}
	return arrives != nil
}

// begin waits for the server.
func (s *writeSteps) begin(ctx context.Context, path string) error {
	if shut := s.starts(); shut != nil {
		return shut
	}
	return s.server.answers(ctx, path, answerLimit)
}

// starts is the beginning of every step for a program, and returns why the gate is shut.
func (s *writeSteps) starts() (shut error) {
	s.mu.Lock()
	shut, before := s.shut, s.before
	s.before = nil
	s.mu.Unlock()
	if before != nil {
		before()
	}
	time.Sleep(time.Nanosecond) // or what was asked before the step would be as new as what is asked after it
	return shut
}

// takes is for the moment in which nobody can begin anything any more where a step takes something away.
func (s *writeSteps) takes(what changes.Thing) {
	if what.Leaves == nil {
		return
	}
	what.Leaves()
	s.mu.Lock()
	leaves := s.leaves
	s.leaves = nil
	s.mu.Unlock()
	if leaves != nil {
		leaves()
	}
}

func (s *writeSteps) MakeFolder(ctx context.Context, at wire.Location) error {
	if err := s.begin(ctx, at.Path); err != nil {
		return err
	}
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	if above, _ := split(at.Path); s.server.files[above] == nil {
		return missing(above)
	}
	switch f := s.server.files[at.Path]; {
	case f == nil:
		s.server.files[at.Path] = &coreFile{kind: wire.Folder, mtime: new(time.Now())}
	case f.kind != wire.Folder:
		return wire.Errorf(wire.CodeExists, "%q exists", at.Path)
	}
	return nil
}

func (s *writeSteps) SetMode(ctx context.Context, at wire.Location, _ wire.EntryKind, mode changes.Mode) (fs.FileMode, error) {
	if err := s.begin(ctx, at.Path); err != nil {
		return 0, err
	}
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	f := s.server.files[at.Path]
	switch {
	case s.server.knowsNoModes:
		return 0, errors.ErrUnsupported
	case f == nil:
		return 0, missing(at.Path)
	}
	f.mode = mode.Of(cmp.Or(f.mode, 0o755), true)
	return f.mode, nil
}

func (s *writeSteps) SetsTimes(context.Context, wire.Location) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timeless {
		return errors.ErrUnsupported
	}
	return nil
}

func (s *writeSteps) HasTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (changes.News, error) {
	if err := s.begin(ctx, at.Path); err != nil {
		return changes.News{}, err
	}
	s.mu.Lock()
	hasNoAnswer := s.hasNoAnswer
	s.hasNoAnswer = false
	s.mu.Unlock()
	if hasNoAnswer {
		return changes.News{}, wire.Errorf(wire.CodeRemoteUnreachable, "no connection")
	}
	s.server.mu.Lock()
	f := s.server.files[at.Path]
	if f == nil || !f.mtime.Equal(to.Truncate(time.Second)) || seen.Size != nil && *seen.Size != int64(len(f.data)) {
		s.server.mu.Unlock()
		return changes.News{}, nil
	}
	now := s.server.entry(at.Path, f, false)
	s.server.mu.Unlock()
	return s.hasTime(changes.Timed{At: at, File: file, Was: []wire.Entry{seen, now}, Now: now, Shown: to})
}

func (s *writeSteps) hasTime(t changes.Timed) (news changes.News, err error) {
	err = s.write(&news, func(tx *sql.Tx) (err error) {
		news.Changes, err = changes.HasTime(tx, &t, false)
		news.Timed = []changes.Timed{t}
		return err
	})
	return news, err
}

// SetTime does it at a server that keeps only whole seconds.
func (s *writeSteps) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (changes.News, error) {
	if err := s.begin(ctx, at.Path); err != nil {
		return changes.News{}, err
	}
	s.server.mu.Lock()
	f := s.server.files[at.Path]
	if f == nil {
		s.server.mu.Unlock()
		return changes.News{}, missing(at.Path)
	}
	before := s.server.entry(at.Path, f, false)
	if s.server.looked != nil { // as files.SetTime does it before anything else
		s.server.looked(at.Path, string(f.data))
	}
	if err := s.noTime; err != nil {
		s.noTime = nil
		s.server.mu.Unlock()
		return changes.News{}, err
	}
	if seen.Size != nil && *seen.Size != int64(len(f.data)) || seen.MTime != nil && !seen.MTime.Equal(*f.mtime) {
		s.server.mu.Unlock()
		return changes.News{}, wire.Errorf(wire.CodeChanged, "%q is another file", at.Path)
	}
	if in := s.arrivesIn; in != nil {
		s.arrivesIn = nil
		s.timesSet++
		s.server.mu.Unlock()
		time.AfterFunc(*in, func() { s.server.set(func() { f.mtime = new(to.Truncate(time.Second)) }) })
		time.Sleep(time.Millisecond)
		return changes.News{}, wire.Errorf(wire.CodeRemoteTimeout, "no answer")
	}
	f.mtime, f.listed, f.rough = new(to.Truncate(time.Second)), nil, nil
	now := s.server.entry(at.Path, f, false)
	s.server.mu.Unlock()
	s.mu.Lock()
	timed := s.timed
	s.timed = nil
	s.timesSet++
	s.mu.Unlock()
	if timed != nil {
		timed()
	}
	return s.hasTime(changes.Timed{At: at, File: file, Was: []wire.Entry{seen, before}, Now: now, Shown: to})
}

// is returns an error if the server does not have what the program has seen.
func (s *writeSteps) is(at wire.Location, seen *wire.Entry) error {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	f := s.server.files[at.Path]
	switch {
	case seen == nil:
		return nil
	case f == nil:
		return missing(at.Path)
	case seen.Size != nil && *seen.Size != int64(len(f.data)), seen.MTime != nil && f.mtime != nil && !seen.MTime.Equal(*f.mtime):
		return wire.Errorf(wire.CodeChanged, "%q is another file", at.Path)
	}
	return nil
}

func (s *writeSteps) Trash(ctx context.Context, _ string, what changes.Thing) error {
	removes := func(tx *sql.Tx, news *changes.News) error {
		last, err := changes.Last(tx)
		if err == nil {
			news.Files, err = changes.Removed(tx, what.At, false, last, 0, time.Now())
		}
		return err
	}
	if what.Seen == nil { // then nobody asks the server, unless that has got the file since the program has looked, as in internal/queue
		_ = s.starts()
		news := changes.News{Changes: []int64{what.Change}} // and nothing about the server
		err := s.write(&news, func(tx *sql.Tx) (err error) {
			if what.Seen, err = s.sentSince(tx, what); err != nil || what.Seen != nil {
				return cmp.Or(err, changes.ErrSending)
			}
			if c, err := changes.Get(tx, what.Change); s.isExact && (err != nil || c.At != what.At || !c.HasPlace()) {
				return errOtherFile
			}
			if err := removes(tx, &news); err != nil {
				return err
			}
			if what.Leaves != nil {
				what.Leaves()
			}
			return nil
		})
		if what.Seen == nil {
			return err
		}
	}
	if err := s.begin(ctx, what.At.Path); err != nil {
		return err
	}
	free, err := s.reserves(what)
	defer free()
	if err != nil {
		return err
	}
	s.takes(what)
	if err := s.is(what.At, what.Seen); err != nil {
		return err
	}
	s.server.set(func() {
		for path, f := range s.server.files {
			if path == what.At.Path || strings.HasPrefix(path, what.At.Path+"/") {
				s.trash[path] = string(f.data)
				if s.deletes != nil && f.kind == wire.File {
					s.deletes(path, string(f.data))
				}
				delete(s.server.files, path)
			}
		}
	})
	news := changes.News{Gone: []wire.Location{what.At}}
	return s.write(&news, func(tx *sql.Tx) error {
		defer free()
		return cmp.Or(s.along(tx, what.At, &news), removes(tx, &news))
	})
}

// reserves is the item of the queue: until the transaction that ends the step, nobody else begins anything at its places.
func (s *writeSteps) reserves(what changes.Thing, to ...wire.Location) (free func(), err error) {
	places := append([]wire.Location{what.At}, to...)
	isFree := false
	free = func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if isFree {
			return
		}
		isFree = true
		for _, at := range places {
			delete(s.busy, at.Path)
		}
	}
	if !s.isExact {
		return func() {}, nil
	}
	return free, s.db.Write(context.Background(), func(tx *sql.Tx) error {
		for _, at := range to {
			if c, isThere, err := changes.At(tx, at); err != nil || isThere && what.Over == nil {
				return cmp.Or(err, error(wire.Errorf(wire.CodeExists, "%q exists", at.Path)))
			} else if isThere && c.N != what.Over.Change && c.Newest() != 0 {
				return errOtherFile
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, at := range places {
			s.busy[at.Path] = true
		}
		return nil
	})
}

// along names the changes that go along with what a step has taken away.
func (s *writeSteps) along(tx *sql.Tx, at wire.Location, news *changes.News) error {
	if !s.isExact {
		return nil
	}
	below, err := changes.Below(tx, at, false)
	for _, c := range below {
		news.Changes = append(news.Changes, c.N)
	}
	return err
}

// sentSince returns what the server has got from us of a change since a program has looked, or nil.
func (s *writeSteps) sentSince(tx *sql.Tx, what changes.Thing) (*wire.Entry, error) {
	c, err := changes.Get(tx, what.Change)
	if err == nil && !c.IsSentSince(what.Sent) || err != nil && wire.CodeOf(err) != wire.CodeNotFound {
		return nil, err
	}
	folder, name := folderAndName(what.At)
	files, err := changes.SentIn(tx, folder, false)
	if f, isOurs := files[name]; err == nil && isOurs {
		return new(entryOf(f.Base)), nil
	}
	return nil, err
}

func (s *writeSteps) Between(folder wire.Location) map[string]changes.Between {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := map[string]changes.Between{}
	for at, was := range s.between {
		if in, name := folderAndName(at); in == folder {
			names[name] = changes.Between{Was: was}
		}
	}
	return names
}

// keptFile is one that was replaced, in the order in which that happened.
type keptFile struct {
	at, place string
	when      time.Time
}

// keeps puts a file into the trash that another one replaces. The caller holds the lock of the server.
func (s *writeSteps) keeps(at string, f *coreFile) {
	folder, name := split(at)
	folder = join(folder, ".filebridge-trash")
	s.kept = append(s.kept, keptFile{at, join(folder, fmt.Sprint(len(s.kept), " ", name)), time.Now()})
	s.server.files[folder] = &coreFile{kind: wire.Folder, mtime: f.mtime}
	s.server.files[s.kept[len(s.kept)-1].place] = f
}

func (s *writeSteps) Kept(_ context.Context, at wire.Location, since, until time.Time) (place wire.Location, err error) {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	for _, is := range s.kept {
		if is.at == at.Path && is.when.After(since) && (until.IsZero() || !is.when.After(until)) {
			return wire.Location{Connection: at.Connection, Path: is.place}, nil
		}
	}
	return place, nil
}

// putsAway is the first half of a rename over a file. Its place in the trash is there from then on.
func (s *writeSteps) putsAway(what changes.Thing, to wire.Location) {
	s.set(func() { s.between = map[wire.Location]*wire.Entry{what.At: what.Seen, to: what.Over.Seen} })
	s.server.set(func() {
		f := s.server.files[to.Path]
		s.trash[to.Path] = string(f.data)
		if s.replaces != nil {
			s.replaces(to.Path, string(f.data), string(s.server.files[what.At.Path].data))
		}
		s.keeps(to.Path, f)
		delete(s.server.files, to.Path)
	})
	s.mu.Lock()
	halfway := s.halfway
	s.halfway = nil
	s.mu.Unlock()
	if halfway != nil {
		halfway()
	}
}

func (s *writeSteps) Move(ctx context.Context, _ string, what changes.Thing, to wire.Location) error {
	if err := s.begin(ctx, what.At.Path); err != nil {
		return err
	}
	if s.waits() { // and then the program means that version, as in internal/queue, which says nothing of it
		err := s.db.Read(ctx, func(tx *sql.Tx) error {
			now, err := s.sentSince(tx, what)
			what.Seen = cmp.Or(now, what.Seen)
			return err
		})
		if err != nil {
			return err
		}
	}
	free, err := s.reserves(what, to)
	defer free()
	if err != nil {
		return err
	}
	s.takes(what)
	if err := s.is(what.At, what.Seen); err != nil {
		return err
	}
	if what.Over != nil && what.Over.Seen != nil {
		if err := s.is(to, what.Over.Seen); err != nil {
			if wire.CodeOf(err) == wire.CodePathNotFound {
				err = wire.Errorf(wire.CodeChanged, "%q has gone", to.Path)
			}
			return err
		}
		s.putsAway(what, to)
	}
	s.server.mu.Lock()
	isTaken := s.server.files[to.Path] != nil
	news := changes.News{Gone: []wire.Location{what.At}, Came: map[wire.Location]wire.Entry{}}
	for path, f := range maps.Clone(s.server.files) {
		if rest, ok := strings.CutPrefix(path, what.At.Path); !isTaken && ok && (rest == "" || rest[0] == '/') {
			delete(s.server.files, path)
			s.server.files[to.Path+rest] = f
			if rest == "" {
				is := s.server.entry(to.Path, f, false)
				if f.kind == wire.Folder { // the queue does not know more of one
					is = wire.Entry{Name: is.Name, Path: is.Path, Kind: is.Kind}
				}
				news.Came[to] = is
			}
		}
	}
	for i := range s.kept { // of a folder
		if is := &s.kept[i]; !isTaken && isIn(is.at, what.At.Path) && is.at != what.At.Path {
			is.at, is.place = to.Path+is.at[len(what.At.Path):], to.Path+is.place[len(what.At.Path):]
		}
	}
	s.server.mu.Unlock()
	if isTaken {
		return wire.Errorf(wire.CodeExists, "%q exists", to.Path)
	}
	return s.write(&news, func(tx *sql.Tx) error {
		defer free()
		s.set(func() { s.between = nil })
		last, err := changes.Last(tx)
		if err == nil && what.Over != nil {
			if err = s.along(tx, to, &news); err == nil {
				news.Files, err = changes.Removed(tx, to, false, last, 0, time.Now())
			}
		}
		if err = cmp.Or(err, s.along(tx, what.At, &news)); err == nil {
			err = changes.Moved(tx, what.At, to, false, last, time.Now())
		}
		return err
	})
}

// write runs a transaction and tells what it has changed.
func (s *writeSteps) write(news *changes.News, do func(tx *sql.Tx) error) error {
	news.When = time.Now()
	if err := s.db.Write(context.Background(), do); err != nil {
		return err
	}
	s.mu.Lock()
	told := s.told
	s.mu.Unlock()
	told(*news)
	return nil
}

// send sends everything that is due, with the rules for conflicts, and returns the places where it is.
func (s *writeSteps) send() []string {
	s.t.Helper()
	sent, err := s.sends()
	if err != nil {
		s.t.Fatal(err)
	}
	return sent
}

func (s *writeSteps) sends() (sent []string, err error) {
	var due []changes.Change
	err = s.db.Write(context.Background(), func(tx *sql.Tx) (err error) {
		due, _, err = changes.Due(tx, time.Now())
		return err
	})
	for _, c := range due {
		isHeld := false
		if s.set(func() { isHeld = s.isExact && s.holds[c.N] > 0 }); isHeld {
			continue
		}
		news := changes.News{Changes: []int64{c.N}, Came: map[wire.Location]wire.Entry{}}
		err = cmp.Or(err, s.write(&news, func(tx *sql.Tx) error {
			ok, err := changes.Take(tx, c.N, c.Whole, time.Now())
			if err != nil || !ok {
				return err
			}
			if c, err = changes.Get(tx, c.N); err != nil { // a program can have changed who may read it
				return err
			}
			v, err := changes.VersionOf(tx, c.Whole)
			if err != nil {
				return err
			}
			s.server.mu.Lock()
			defer s.server.mu.Unlock()
			f := s.server.files[c.At.Path]
			if f != nil && (c.Base == nil || c.Base.Unknown || !s.server.hasSize(f, c.Base.Size) || c.Base.MTime == nil || !c.Base.MTime.Equal(*f.mtime) ||
				c.Base.IsWeak && c.Base.SHA256 != "" && c.Base.SHA256 != fmt.Sprintf("%x", sha256.Sum256(f.data))) { // see isBase in the queue
				if s.diverts != nil {
					s.diverts(c.At.Path, string(f.data), c.Base)
				}
				above, name := split(c.At.Path)
				for number := 1; ; number++ {
					c.At.Path = join(above, changes.ConflictName(name, time.Now(), number))
					if s.server.files[c.At.Path] != nil {
						continue
					}
					err := changes.Diverted(tx, c.N, c.At, nil)
					if err != nil && wire.CodeOf(err) == wire.CodeExists {
						continue
					}
					if err != nil {
						return err
					}
					break
				}
				f = nil
			} else if f != nil {
				s.trash[c.At.Path] = string(f.data)
				if s.keepsAll {
					s.keeps(c.At.Path, f)
				}
				if s.replaces != nil {
					s.replaces(c.At.Path, string(f.data), s.spool.Files()[c.Whole])
				}
			}
			usual, isNew := fs.FileMode(0o644), f == nil
			if !isNew {
				usual = cmp.Or(f.mode, usual)
			}
			f = &coreFile{kind: wire.File, data: []byte(s.spool.Files()[c.Whole]), mtime: &v.MTime}
			if !s.server.knowsNoModes {
				f.mode = c.Mode.Of(usual, isNew)
			}
			if s.keepsNone {
				f.mode = usual
			}
			if s.sentAs != nil {
				s.sentAs(string(f.data), f.mode)
			}
			s.server.files[c.At.Path] = f
			came := s.server.entry(c.At.Path, f, false)
			if !c.Mode.Shuts() {
				came.Mode = 0 // the queue looks only for what is private
			}
			news.Came[c.At] = came
			sent = append(sent, c.At.Path)
			news.Files, err = changes.Sent(tx, c.N, c.Whole, changes.Base{Size: int64(len(f.data)), MTime: f.mtime, SHA256: fmt.Sprintf("%x", sha256.Sum256(f.data)), Mode: fs.FileMode(came.Mode)}, time.Now())
			return err
		}))
	}
	slices.Sort(sent)
	return sent, err
}

// hasSize reports whether a file has the size of a base. Without one, only a damaged file in an encrypted folder has. The caller holds the lock.
func (s *coreServer) hasSize(f *coreFile, size int64) bool {
	if f.noSize {
		return size == changes.NoSize && s.room.isEncrypted()
	}
	return size == int64(len(f.data))
}

// rows returns the changes as they are in the tables, as text.
func (s *writeSteps) rows() (all []string) {
	s.t.Helper()
	err := s.db.Read(context.Background(), func(tx *sql.Tx) error {
		found, err := changes.All(tx)
		for _, c := range found {
			all = append(all, fmt.Sprintf("%s %s", c.State, c.At.Path))
		}
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return all
}

// The queue of these tests does what it promises, also when somebody else has changed the file.
func TestWriteSteps(t *testing.T) {
	server := newCoreServer()
	s := newWriteSteps(t, server)
	was := server.put("docs/a.txt", "old")
	seen := server.entry("docs/a.txt", was, false)
	at := wire.Location{Connection: "c_1", Path: "docs/a.txt"}
	save := func(base *changes.Base, text string) {
		var c changes.Change
		do := func(f func(tx *sql.Tx) error) {
			t.Helper()
			if err := s.db.Write(t.Context(), f); err != nil {
				t.Fatal(err)
			}
		}
		do(func(tx *sql.Tx) (err error) {
			c, err = changes.Begin(tx, changes.New{Volume: "v_1", At: at, File: "f", Base: base, Empty: true})
			return err
		})
		f, err := s.spool.Make(c.Next)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.WriteAt([]byte(text), 0)
		do(func(tx *sql.Tx) error {
			_, err := changes.Whole(tx, c.N, changes.Version{N: c.Next, Size: f.Size(), MTime: f.Time()}, time.Now().Add(-changes.Settle))
			return err
		})
	}
	save(&changes.Base{Size: 3, MTime: seen.MTime}, "new")
	if got := s.send(); len(got) != 1 || got[0] != "docs/a.txt" || string(server.files["docs/a.txt"].data) != "new" || s.trash["docs/a.txt"] != "old" {
		t.Errorf("sent %v, the trash has %v", got, s.trash)
	}
	if err := s.Trash(t.Context(), "v_1", changes.Thing{At: at, Seen: &seen}); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("the deletion of a file that nobody has seen: %v", err)
	}
	if err := s.db.Write(t.Context(), func(tx *sql.Tx) error { _, err := changes.Left(tx, 1); return err }); err != nil {
		t.Fatal(err)
	}
	save(&changes.Base{Size: 3, MTime: seen.MTime}, "mine")
	if got := s.send(); len(got) != 1 || !strings.HasPrefix(got[0], "docs/a (conflict ") || string(server.files["docs/a.txt"].data) != "new" {
		t.Errorf("a conflict is sent to %v", got)
	}
	if err := s.Move(t.Context(), "v_1", changes.Thing{At: wire.Location{Connection: "c_1", Path: "docs"}}, wire.Location{Connection: "c_1", Path: "old"}); err != nil || server.files["old/a.txt"] == nil {
		t.Errorf("the rename of a folder: %v", err)
	}
	if all := s.rows(); len(all) != 1 || !strings.HasPrefix(all[0], "open old/a (conflict ") {
		t.Errorf("the changes are %v", all)
	}
	var _ = s.writing()
}
