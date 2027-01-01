// Package edits keeps files of servers open in programs of this computer: it has a copy of each, looks whether a program has saved it, and lets the
// queue send each save. See docs/design/browser.md, section 3, "Files that are open in a program".
//
// What a program has saved goes into the spool, and is a change as if a program had written it in a mounted folder: see internal/changes. So the proofs,
// the trash, the outages and the crashes are those of the volumes. An edit is a volume with one file, and needs no driver.
//
// Only programs write into a copy, never this package. Where another version is needed, the edit ends, and a new one begins in a folder of its own.
package edits

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// lookEvery is how often the engine looks at a copy, and seldom how often after an hour without a save.
	lookEvery = time.Second
	seldom    = 10 * time.Second
	restful   = time.Hour
	// still is for how long a copy has to look the same until somebody takes it, because programs save in several steps. stillOpen is that as long as a
	// program has it open for writing: some have that all day, and others have only written the first half.
	still     = 2 * time.Second
	stillOpen = 10 * time.Second
	// missingFor is how long a copy can be away, as between two renames of an editor.
	missingFor = 10 * time.Second
	// askAgain is how often the server is asked what it has, as long as a person has to choose.
	askAgain = 30 * time.Second
	// freeIn is how long an answer waits for a mounted folder in which a program has had the file open just now. On a Mac nobody is told that it has closed it.
	freeIn = 5 * time.Second
	// tryAgain is after how long something is tried again that has failed on this computer, such as a full disk.
	tryAgain = 10 * time.Second
	// unwaited is how long a fetch can take until nobody expects a window any more.
	unwaited = 2 * time.Minute
	// watchEnded is how often somebody looks whether a program has saved after the end, and rememberEnded for how long.
	watchEnded    = time.Minute
	rememberEnded = 30 * 24 * time.Hour
	// unused is after how long an edit ends by itself, see endsAlone.
	unused = 7 * 24 * time.Hour
	// mostOpen is how many edits there can be. Each has a folder, and is looked at every second.
	mostOpen = 500
	// mostFetches is how often the file can change while it is fetched.
	mostFetches = 5
)

// Files is what an edit asks a server. Each call waits at the gate of the queue, and ends after 30 seconds at the latest.
type Files interface {
	Look(ctx context.Context, at wire.Location) (wire.Entry, error)
	IgnoresCase(ctx context.Context, at wire.Location) (bool, error)
	// Longest is how many bytes a name can have in the folder of a place. It asks nobody.
	Longest(at wire.Location) int
}

// Queue is what fetches the copies and sends the saves.
type Queue interface {
	// Create goes through the checks of internal/engine, as every request.
	Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error)
	// From returns the transfer with an origin, or not_found.
	From(ctx context.Context, origin string) (wire.Transfer, error)
	Items(ctx context.Context, id string, state wire.ItemState, cursor string) (wire.TransferItems, error)
	Cancel(ctx context.Context, id string) (wire.Transfer, error)
	Remove(ctx context.Context, id string) error
	Subscribe(changed func(wire.Transfer), removed func(id string))
}

// Sending is what the queue does with the saves, see volume.Steps.
type Sending interface {
	Wake()
	Stop(ctx context.Context, change int64) error
}

// Place is where a file is that somebody wants to open.
type Place struct {
	At          wire.Location
	IsEncrypted bool
	File        string // of this computer, which is opened where it is. "" for a file at a server
}

// Config is what the service needs. All fields but the last are required.
type Config struct {
	DB      *state.DB
	Spool   spool.Spool
	Folder  string // in which the copies are, or "" if this user has no home folder
	State   string // the state folder of the engine. Others can use Folder too
	Files   Files
	Queue   Queue
	Sending Sending
	Logger  *slog.Logger
	// Told tells the volumes of changes, so that a mounted folder shows a save at once. It deletes the files of the spool that nobody needs.
	Told func(changes.News)
	// Shut returns why nothing can be sent to a place at the moment, or nil.
	Shut func(at wire.Location) *wire.ErrorPayload
	// At returns the place of something on this computer, as the queue knows it.
	At func(file string) wire.Location
	// Check returns the file that somebody means. It can be another one than the one that was named, if that is a link. cannot_write if nothing that is
	// saved there could be sent, unless it is only to read.
	Check func(ctx context.Context, at wire.Location, isReadOnly bool) (Place, error)
	// Knows reports whether there is a connection. It is true if nobody can say it now.
	Knows func(connection string) bool
	// MayUse returns why nothing can be kept in Folder now.
	MayUse func() error
	// Keep puts the content of a save into a folder of this computer, under a name that is free there, and returns where it is.
	Keep func(ctx context.Context, content spool.File, name string, isPrivate bool, folder wire.Location) (file string, err error)
	// Booted names the last start of this computer. "": nobody knows.
	Booted func() string
	// IsWritten reports whether a program has a file open for writing, see isWritten. nil asks the system; tests have their own programs.
	IsWritten func(file string) (is, isUnsure bool)
}

// Service has the edits of an engine. Its errors are wire.Errors, not_found for an edit that is over.
type Service struct {
	Config
	mine string // how the id of each edit of this engine begins

	// seesWriters says whether the disk with Folder tells whether a program has a file open for writing, see isWritten.
	seesWriters func() bool

	running context.Context
	stop    context.CancelFunc
	working sync.WaitGroup

	creating sync.Mutex // held while somebody looks for an edit of a file, and makes one
	mu       sync.Mutex
	edits    map[string]*edit
	hears    func(wire.Edit)
	goes     func(id string)
}

// edit is what is in memory of one that has not ended.
type edit struct {
	id   string
	turn chan struct{} // has room for one: whoever has put something in may change the edit
	poke chan struct{} // the same, for whoever wants it to look at once

	// These are for whoever has the turn.
	looked    print     // the last look at the copy
	since     time.Time // since when it looks like that
	settled   *print    // how it looked when somebody last knew its content. nil after a start
	isStuck   bool      // the last save could not be taken, such as because of a full disk
	notBefore time.Time // when that is tried again
	gone      time.Time // since when the copy is not there
	mayEmpty  bool      // a person has said that the file is empty on purpose
	asked     time.Time // when the server was last asked for a question
	fetches   int       // how often it was begun
	wanted    time.Time // when somebody has asked for it, to open it in a program, and what comes then. Zero and nil: nobody waits
	then      func(wire.Edit)

	// The lock of the service guards these.
	told    string             // the last event
	notice  *wire.ErrorPayload // see Notice
	pending bool               // see isPending
}

func newEdit(id string) *edit {
	return &edit{id: id, turn: make(chan struct{}, 1), poke: make(chan struct{}, 1), pending: true}
}

func (e *edit) take(ctx context.Context) error {
	select {
	case e.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *edit) free() { <-e.turn }

func (e *edit) nudge() {
	select {
	case e.poke <- struct{}{}:
	default:
	}
}

// Open goes on with what the last engine has left, before the queue sends anything of it.
func Open(ctx context.Context, cfg Config) (*Service, error) {
	sum := sha256.Sum256([]byte(cfg.State))
	s := &Service{Config: cfg, mine: "e_" + hex.EncodeToString(sum[:4]) + "_", edits: map[string]*edit{}}
	s.running, s.stop = context.WithCancel(context.Background())
	s.seesWriters = sync.OnceValue(s.canSeeWriters)
	var open []row
	var sent []int64
	err := s.DB.Write(ctx, func(tx *sql.Tx) (err error) {
		if sent, err = changes.SentOfEdits(tx); err == nil {
			err = changes.Orphaned(tx)
		}
		if err == nil {
			open, err = find(tx, "stage <> 'ended' ORDER BY n")
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(sent) > 0 {
		s.Told(changes.News{Changes: sent})
	}
	s.Queue.Subscribe(func(t wire.Transfer) {
		if id, isOurs := strings.CutPrefix(t.Origin, wire.EditOrigin); isOurs {
			s.nudge(id)
		}
	}, func(string) {})
	for _, r := range open {
		s.begins(r.id, nil)
	}
	s.working.Go(s.watchesEnded)
	return s, nil
}

// canSeeWriters asks about a file that nobody has open. Some disks that are on a server say of each one that it is: then every save would wait for longer, and
// no edit could ever end.
func (s *Service) canSeeWriters() bool {
	if runtime.GOOS == "darwin" { // the answer comes from the kernel's list of open files, not the disk. One slow look must not disable all later ones.
		return true
	}
	f, err := os.CreateTemp(s.Folder, ".fb-*.partial")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	if f.Close() != nil {
		return false
	}
	is, _ := isWritten(f.Name())
	return !is
}

// mayBeWritten reports whether a program has the copy of an edit open for writing, or whether nobody can say it. It is only for a wait that ends.
func (s *Service) mayBeWritten(r row) bool {
	is, isUnsure := s.hasWriter(s.fileOf(r))
	return is || isUnsure
}

// hasWriter is isWritten, as far as anybody can believe that.
func (s *Service) hasWriter(file string) (is, isUnsure bool) {
	ask := s.IsWritten
	if ask == nil {
		ask = isWritten
	}
	is, isUnsure = ask(file)
	return is && s.seesWriters(), isUnsure
}

// Close ends all looks, but not longer than ctx. What programs save from now on is found by the next engine.
func (s *Service) Close(ctx context.Context) error {
	s.stop()
	ended := make(chan struct{})
	go func() { s.working.Wait(); close(ended) }()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return errors.New("a file that is open in a program was still being read")
	}
}

// Subscribe calls changed after an edit has changed, and removed after one has ended. There is one subscriber, and it must not wait for anything.
func (s *Service) Subscribe(changed func(wire.Edit), removed func(id string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hears, s.goes = changed, removed
}

func (s *Service) nudge(id string) {
	s.mu.Lock()
	e := s.edits[id]
	s.mu.Unlock()
	if e != nil {
		e.nudge()
	}
}

// Notice says something about an edit that stops nothing, such as why no program was started. nil takes it away.
func (s *Service) Notice(id string, why *wire.ErrorPayload) {
	s.mu.Lock()
	e := s.edits[id]
	if e != nil {
		e.notice = why
	}
	s.mu.Unlock()
	if e != nil {
		s.tells(s.running, e)
	}
}

// begins watches an edit from now on. then can be nil.
func (s *Service) begins(id string, then func(wire.Edit)) *edit {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.edits[id]; e != nil {
		return e
	}
	e := newEdit(id)
	if e.then = then; then != nil {
		e.wanted = time.Now()
	}
	s.edits[id] = e
	s.working.Go(func() { s.watches(e) })
	return e
}

// known returns an edit that has not ended.
func (s *Service) known(id string) (*edit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.edits[id]; e != nil {
		return e, nil
	}
	return nil, errOver
}

func (s *Service) folderOf(r row) string { return filepath.Join(s.Folder, r.id) }
func (s *Service) fileOf(r row) string   { return filepath.Join(s.Folder, r.id, r.name) }

// awayOf is where the copy of an edit is while it is deleted, see removes.
func (s *Service) awayOf(r row) string { return filepath.Join(s.Folder, r.id, ".filebridge-ended") }

// read returns an edit as it is now.
func (s *Service) read(ctx context.Context, id string) (n now, err error) {
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		r, err := get(tx, id)
		if err == nil {
			n, err = r.asOf(tx)
		}
		return err
	})
	if err == nil {
		n.isCut = !s.Knows(n.at.Connection)
	}
	return n, err
}

// change writes something about an edit. do gets the row as it is in that moment.
func (s *Service) change(id string, do func(tx *sql.Tx, r *row) error) (r row, err error) {
	err = s.DB.WriteTogether(func(tx *sql.Tx) (err error) {
		if r, err = get(tx, id); err != nil {
			return err
		}
		if err = do(tx, &r); err != nil {
			return err
		}
		return save(tx, r)
	})
	return r, err
}

// List returns what is open, the newest first.
func (s *Service) List(ctx context.Context) (all wire.Edits, err error) {
	all = wire.Edits{Edits: []wire.Edit{}, Strays: []string{}, Left: []string{}}
	var open []now
	known := map[string]row{}
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		rows, err := find(tx, "1 ORDER BY n DESC")
		for _, r := range rows {
			if err != nil {
				break
			}
			known[r.id] = r
			if r.stage != ended {
				var n now
				n, err = r.asOf(tx)
				open = append(open, n)
			}
		}
		return err
	})
	if err != nil {
		return all, err
	}
	for _, n := range open {
		n.isCut = !s.Knows(n.at.Connection)
		all.Edits = append(all.Edits, s.view(ctx, n))
	}
	if s.Folder != "" && s.MayUse() == nil {
		folders, _ := os.ReadDir(s.Folder)
		for _, entry := range folders {
			r, isKnown := known[entry.Name()]
			switch {
			case !strings.HasPrefix(entry.Name(), s.mine):
			case !isKnown:
				all.Strays = append(all.Strays, filepath.Join(s.Folder, entry.Name()))
			case r.stage == ended && r.name != "":
				for _, file := range others(s.folderOf(r), "") {
					if file != s.awayOf(r) { // which is just being deleted
						all.Left = append(all.Left, file)
					}
				}
			}
		}
	}
	return all, nil
}

// remains reports whether the copy of an edit that has ended is still there, also under the name that it has while it is deleted.
func (s *Service) remains(r row) bool {
	if r.name == "" {
		return false
	}
	for _, file := range []string{s.fileOf(r), s.awayOf(r), s.fileOf(r)} { // it can get its name back between two looks
		if _, err := os.Lstat(file); err == nil {
			return true
		}
	}
	return false
}

// Copy is that of an edit that has ended.
type Copy struct {
	At          wire.Location
	File        string
	IsEncrypted bool // at the server
}

// Remaining returns the copies of files that are not open any more, and that nobody could delete yet. They can still be read.
func (s *Service) Remaining(ctx context.Context) (all []Copy, err error) {
	if s.Folder == "" || s.MayUse() != nil {
		return nil, nil
	}
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		rows, err := find(tx, "stage = 'ended' ORDER BY n")
		for _, r := range rows {
			if s.remains(r) {
				all = append(all, Copy{r.at, s.fileOf(r), r.isEncrypted})
			}
		}
		return err
	})
	return all, err
}

// openOf returns the ids of the files of a connection that are open in programs.
func (s *Service) openOf(ctx context.Context, connection string) (ids []string, err error) {
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		all, err := find(tx, "connection = ? AND stage <> 'ended' ORDER BY n", connection)
		for _, r := range all {
			ids = append(ids, r.id)
		}
		return err
	})
	return ids, err
}

// Count returns how many files of a connection are open in programs. Their next save goes to wherever the connection leads by then.
func (s *Service) Count(ctx context.Context, connection string) (int, error) {
	ids, err := s.openOf(ctx, connection)
	return len(ids), err
}

// ConnectionMayGo returns in_use with details.edits if files of a connection are open in programs. Nobody could send their next save without it, and only its copy
// would have that.
func (s *Service) ConnectionMayGo(ctx context.Context, label, connection string) error {
	ids, err := s.openOf(ctx, connection)
	if err != nil || len(ids) == 0 {
		return err
	}
	files, them := "1 file of it is open in a program", "it"
	if len(ids) > 1 {
		files, them = fmt.Sprintf("%d files of it are open in programs", len(ids)), "them"
	}
	inUse := wire.Errorf(wire.CodeInUse, "“%s” has to stay: %s. Stop editing %s first.", label, files, them)
	inUse.Details = &wire.Details{Edits: ids}
	return inUse
}

// Get returns one that is open.
func (s *Service) Get(ctx context.Context, id string) (wire.Edit, error) {
	n, err := s.read(ctx, id)
	if err == nil && n.stage == ended {
		err = errOver
	}
	if err != nil {
		return wire.Edit{}, err
	}
	return s.view(ctx, n), nil
}

// Used says that somebody opens the copy in a program once more.
func (s *Service) Used(ctx context.Context, id string) error {
	_, err := s.change(id, func(_ *sql.Tx, r *row) error {
		if r.stage == ended {
			return errOver
		}
		r.usedAt, r.opened = time.Now(), s.Booted()
		return nil
	})
	if err == nil {
		s.nudge(id) // after an hour without a save, the next look can be some seconds away
	}
	return cmp.Or(err, ctx.Err())
}

// view is an edit for clients.
func (s *Service) view(ctx context.Context, n now) wire.Edit {
	e := wire.Edit{ID: n.id, Connection: n.at.Connection, Path: n.at.Path, ReadOnly: n.isReadOnly, State: wire.EditOpen, SavedAt: orNil(n.savedAt), SentAt: orNil(n.sentAt),
		Choices: []wire.EditChoice{}, IsEncrypted: n.isEncrypted, CreatedAt: n.createdAt}
	if n.stage == fetching {
		e.State = wire.EditFetching
		if n.reason != nil {
			e.State, e.Question, e.Reason, e.Choices = wire.EditAsks, wire.QuestionRefused, n.reason, []wire.EditChoice{wire.ChoiceAgain, wire.ChoiceStop}
			return e
		}
		if t, err := s.Queue.From(ctx, wire.EditOrigin+n.id); err == nil {
			e.Bytes = t.Bytes
			if t.Reason != nil && t.State == wire.TransferWaiting {
				e.State, e.Reason = wire.EditWaiting, t.Reason
			}
			return e
		}
		s.mu.Lock()
		if one := s.edits[n.id]; one != nil {
			e.Reason = one.notice
		}
		s.mu.Unlock()
		if e.Reason = cmp.Or(s.Shut(n.at), e.Reason); e.Reason != nil {
			e.State = wire.EditWaiting
		}
		return e
	}
	e.File = s.fileOf(n.row)
	question, reason := n.asks()
	if question != "" {
		e.State, e.Question, e.Reason, e.Theirs = wire.EditAsks, question, reason, n.theirs
		e.Choices = n.choices(question)
		if p, err := look(e.File); err == nil {
			size, at := p.info.Size(), p.info.ModTime().UTC()
			e.Mine = &wire.Entry{Name: n.name, Path: n.at.Path, Kind: wire.File, Size: &size, MTime: &at}
		}
		return e
	}
	isPending := false
	s.mu.Lock()
	if one := s.edits[n.id]; one != nil {
		e.Reason, isPending = one.notice, one.pending
	}
	s.mu.Unlock()
	c := n.change
	switch {
	case n.reason != nil: // it could not be taken into the spool
		e.State, e.Reason = wire.EditWaiting, n.reason
	case c == nil && n.taken != n.atServer && n.version != 0: // the next look asks
		e.State = wire.EditSaved
	case c == nil && isPending:
		e.State = wire.EditSaved
	case c == nil:
	case c.State == wire.ChangeQueued && n.step.IsAtWork:
		e.State = wire.EditSending
	default:
		e.State = wire.EditSaved
		if reason := cmp.Or(s.Shut(c.At), n.step.Reason); reason != nil {
			e.State, e.Reason = wire.EditWaiting, reason
		}
	}
	return e
}

func orNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// asks returns what a person has to decide, and why.
func (n now) asks() (wire.EditQuestion, *wire.ErrorPayload) {
	c, isOurs := n.change, n.isOurs()
	switch {
	case n.isCut && n.question == wire.QuestionEmpty && !isOurs:
		return wire.QuestionRefused, &wire.ErrorPayload{Code: wire.CodeNotFound, Message: "Its connection was deleted, and the copy on this computer is empty since the last save."}
	case n.isCut && (isOurs || n.question != "" && n.question != wire.QuestionMissing): // somebody has saved it after the end, and the connection is gone by now
		return wire.QuestionRefused, &wire.ErrorPayload{Code: wire.CodeNotFound, Message: "Its connection was deleted. Only this computer has what you have saved."}
	case n.question != "" && n.question != wire.QuestionChanged && n.question != wire.QuestionGone: // about the copy itself
		return n.question, n.reason
	case isOurs && c.AsksPerson():
		return n.changedOrGone(), c.Error
	case isOurs && c.State == wire.ChangeFailed:
		return wire.QuestionRefused, c.Error
	case isOurs && !c.IsForced && n.step.Reason != nil && n.step.Reason.Code == wire.CodePathNotFound:
		return wire.QuestionGone, n.step.Reason // of the files that were beside it, nothing is there. The queue looks again all the time
	case n.question != "" && !isOurs:
		return n.question, n.reason
	}
	return "", nil
}

// changedOrGone is what the last look at the server has said. The queue only knows that it is another file, or none.
func (n now) changedOrGone() wire.EditQuestion {
	if n.question == wire.QuestionGone {
		return wire.QuestionGone
	}
	return wire.QuestionChanged
}

func (n now) choices(question wire.EditQuestion) []wire.EditChoice {
	switch {
	case !n.isCut || question == "": // or nothing can be sent or fetched
	case question == wire.QuestionMissing:
		return []wire.EditChoice{wire.ChoiceStop}
	case n.question == wire.QuestionEmpty && !n.isOurs():
		return []wire.EditChoice{wire.ChoiceKeep, wire.ChoiceStop}
	default:
		return []wire.EditChoice{wire.ChoiceKeep}
	}
	switch question {
	case wire.QuestionChanged:
		if n.theirs == nil { // nobody has seen yet what would be replaced
			return []wire.EditChoice{wire.ChoiceBoth, wire.ChoiceTheirs, wire.ChoiceKeep}
		}
		return []wire.EditChoice{wire.ChoiceBoth, wire.ChoiceMine, wire.ChoiceTheirs, wire.ChoiceKeep}
	case wire.QuestionGone:
		return []wire.EditChoice{wire.ChoiceMine, wire.ChoiceKeep}
	case wire.QuestionEmpty:
		return []wire.EditChoice{wire.ChoiceMine, wire.ChoiceTheirs}
	case wire.QuestionMissing:
		return []wire.EditChoice{wire.ChoiceAgain, wire.ChoiceStop}
	case wire.QuestionRefused:
		return []wire.EditChoice{wire.ChoiceRetry, wire.ChoiceBoth, wire.ChoiceKeep}
	case wire.QuestionReadOnly:
		return []wire.EditChoice{wire.ChoiceMine, wire.ChoiceKeep}
	}
	return []wire.EditChoice{}
}

// newest returns the open edit of a file.
func newest(tx *sql.Tx, at wire.Location, isReadOnly bool) (r row, ok bool, err error) {
	all, err := find(tx, "connection = ? AND path = ? AND read_only = ? AND stage <> 'ended' ORDER BY n DESC LIMIT 1", at.Connection, at.Path, isReadOnly)
	if err != nil || len(all) == 0 {
		return row{}, false, err
	}
	return all[0], true, nil
}

// Create fetches the copy of a file. If it is open already, that is the one, unless the server has a newer version and nothing was saved here. then is called
// when the copy is here, if that is soon enough for a person who waits for a window. It can be nil.
func (s *Service) Create(ctx context.Context, n wire.NewEdit, then func(wire.Edit)) (e wire.Edit, isNew bool, err error) {
	place, err := s.Check(ctx, wire.Location{Connection: n.Connection, Path: n.Path}, n.ReadOnly)
	if err != nil {
		return wire.Edit{}, false, err
	}
	if place.File != "" {
		return wire.Edit{Connection: place.At.Connection, Path: place.At.Path, File: place.File, State: wire.EditOpen, Choices: []wire.EditChoice{}}, false, nil
	}
	s.creating.Lock()
	defer s.creating.Unlock()
	var was row
	isThere := false
	if err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) { was, isThere, err = newest(tx, place.At, n.ReadOnly); return err }); err != nil {
		return wire.Edit{}, false, err
	}
	if isThere {
		isOld, err := s.isOutdated(ctx, was)
		if err != nil {
			return wire.Edit{}, false, err
		}
		if !isOld {
			if e, err = s.opensAgain(ctx, was.id, then); wire.CodeOf(err) != wire.CodeNotFound { // or it has just ended by itself
				return e, false, err
			}
		} else if _, err := s.End(ctx, was.id, nil); wire.CodeOf(err) == wire.CodeInUse { // and nobody may think that the old version is the newest
			return wire.Edit{}, false, wire.Errorf(wire.CodeInUse, "“%s” was changed at the server, and a program still has the version from before open. Close it there first, and then open it again.", was.name)
		} else if err != nil && wire.CodeOf(err) != wire.CodeNotFound { // somebody has just saved it
			e, getErr := s.Get(ctx, was.id)
			return e, false, getErr
		}
	}
	id, err := s.makes(ctx, place, n.ReadOnly)
	if err != nil {
		return wire.Edit{}, false, err
	}
	s.begins(id, then)
	e, err = s.Get(ctx, id)
	return e, true, err
}

// opensAgain opens the copy of a file that is open already once more. That counts as a use, or the copy could go while its program shows it, see isForgotten.
func (s *Service) opensAgain(ctx context.Context, id string, then func(wire.Edit)) (wire.Edit, error) {
	if one, err := s.known(id); err == nil && then != nil {
		if err := one.take(ctx); err != nil {
			return wire.Edit{}, err
		}
		if n, err := s.read(ctx, id); err == nil && n.stage == fetching {
			one.wanted, one.then, then = time.Now(), then, nil
		}
		one.free()
	}
	if err := s.Used(ctx, id); err != nil {
		return wire.Edit{}, err
	}
	e, err := s.Get(ctx, id)
	if err == nil && then != nil {
		then(e)
	}
	return e, err
}

// isOutdated reports whether nothing was saved in a copy, and the server has another version by now. Without an answer, the copy is as good as any.
func (s *Service) isOutdated(ctx context.Context, r row) (bool, error) {
	n, err := s.read(ctx, r.id)
	if err != nil || n.stage != opened || n.taken != n.atServer || n.change != nil || n.question != "" || n.base == nil {
		return false, err
	}
	sum, err := s.sumNow(ctx, n.row)
	if err != nil || sum != n.atServer {
		return false, ctx.Err()
	}
	found, err := s.Files.Look(ctx, n.at)
	if err != nil {
		return false, ctx.Err()
	}
	return !n.isBase(found), nil
}

// isBase reports whether the server shows the file that a save may replace, as far as that can be seen from outside.
func (r row) isBase(found wire.Entry) bool {
	b := r.base
	if b == nil || found.Kind != wire.File || found.Size == nil || *found.Size != b.Size {
		return false
	}
	mtime := cmp.Or(found.MTime, found.Listed)
	return b.MTime == nil || mtime == nil || mtime.Equal(*b.MTime)
}

// sumNow reads the copy.
func (s *Service) sumNow(ctx context.Context, r row) (string, error) {
	return sumAt(ctx, s.fileOf(r))
}

func sumAt(ctx context.Context, file string) (string, error) {
	p, err := look(file)
	if err != nil {
		return "", err
	}
	return reads(ctx, file, p, nil)
}

// makes writes an edit down whose copy is still to be fetched.
func (s *Service) makes(ctx context.Context, place Place, isReadOnly bool) (id string, err error) {
	if s.Folder == "" {
		return "", wire.Errorf(wire.CodeCannotWrite, "This user has no home folder, in which filebridge could keep a copy of the file while it is open.")
	}
	if err := s.MayUse(); err != nil {
		return "", err
	}
	s.mu.Lock()
	isFull := len(s.edits) >= mostOpen
	s.mu.Unlock()
	if isFull {
		return "", wire.Errorf(wire.CodeInUse, "%d files are open already. Stop editing some of them first.", mostOpen)
	}
	r := row{id: s.mine + strings.ToLower(rand.Text()[:12]), at: place.At, stage: fetching, isReadOnly: isReadOnly, isEncrypted: place.IsEncrypted, createdAt: time.Now(), usedAt: time.Now()}
	r.file = "edit\x00" + r.id
	if err := s.DB.WriteTogether(func(tx *sql.Tx) error { return insert(tx, r) }); err != nil {
		return "", err
	}
	return r.id, nil
}

// makesFolder makes the folder of a copy, in which nobody else can look.
func (s *Service) makesFolder(r row) error {
	if err := s.MayUse(); err != nil {
		return err
	}
	if err := home.MakeFolder(s.Folder); err != nil {
		return s.explain(err)
	}
	if err := os.Mkdir(s.folderOf(r), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return s.explain(err)
	}
	return nil
}

// explain says for people what is wrong with the disk of this computer.
func (s *Service) explain(err error) error {
	if errors.Is(err, spool.ErrFull) {
		return wire.Errorf(wire.CodeNoRoom, "%w", err)
	}
	if _, isOurs := errors.AsType[*wire.Error](err); isOurs {
		return err
	}
	return wire.Errorf(wire.CodeCannotWrite, "filebridge cannot use its folder %s for files that are open: %w", s.Folder, err)
}

// tells tells the page how an edit is, unless it has heard that already.
func (s *Service) tells(ctx context.Context, e *edit) {
	n, err := s.read(ctx, e.id)
	if err != nil || n.stage == ended {
		return
	}
	view := s.view(ctx, n)
	text := pack(&view).(string)
	s.mu.Lock()
	hears := s.hears
	isNews := e.told != text && s.edits[e.id] == e
	e.told = text
	s.mu.Unlock()
	if isNews && hears != nil {
		hears(view)
	}
}

// forgets ends the looks at an edit, and tells the page.
func (s *Service) forgets(id string) {
	if s.leaves(id) {
		s.tellsGone(id)
	}
}

// leaves ends the looks at an edit, and reports whether there were any.
func (s *Service) leaves(id string) bool {
	s.mu.Lock()
	e := s.edits[id]
	delete(s.edits, id)
	s.mu.Unlock()
	if e != nil {
		e.nudge()
	}
	return e != nil
}

// tellsGone tells the page that an edit is over, and once more when its copy is, if that has taken longer. A program can have saved it again since.
func (s *Service) tellsGone(id string) {
	s.mu.Lock()
	goes, isBack := s.goes, s.edits[id] != nil
	s.mu.Unlock()
	if goes != nil && !isBack {
		goes(id)
	}
}
