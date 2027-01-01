// Package jobs compares two folders and makes them the same, in one direction or in both. A job is two folders with the rules between them, and a
// run is one look at both, one plan, and the work. See docs/design/sync.md.
//
// The rules themselves are in internal/compare. What a run does at the servers goes through the queue: it reads with the patience of a step, and
// its work are transfers, see queue.Part. This package imports no rclone.
package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Files are those of the queue, with what only a comparison needs. internal/engine makes them.
type Files interface {
	queue.Files
	queue.Places
	// Space is that of volume.Files.
	Space(ctx context.Context, at wire.Location) (wire.Space, error)
	// Lists says at which server the list of a folder is made, and how many of them it takes at the same time, for all runs together. Two
	// connections can lead to one server. It asks nobody.
	Lists(at wire.Location) (server string, most int)
	// MayBeSide returns bad_request for a folder that no job can have: the list of the drives or the root of a combine, one in a trash, a place of
	// the engine, one that shows a server, and one that only shows what the system does. If the job changes something there, also one with a place of
	// the engine in it, and one in an encrypted folder that is not named as such. It can wait for a disk.
	MayBeSide(ctx context.Context, at wire.Location, isChanged bool) error
	// KeepsOut returns which of some names in a folder no run reads, for the same reasons, each with a sentence. There are none at a server.
	KeepsOut(ctx context.Context, folder wire.Location, names []string) (map[string]string, error)
	// User is the name with which the engine signs in at the server that has a place, or "". A connection that somebody has edited can lead to
	// other files.
	User(at wire.Location) (string, error)
}

// Queue is what a run needs of the queue. *queue.Service implements it, and tests have one of their own.
type Queue interface {
	Use(c queue.Checks)
	Reach(ctx context.Context, at wire.Location, waits func(*wire.ErrorPayload), call func(ctx context.Context) error) error
	AddPart(tx *sql.Tx, p queue.Part) (id string, err error)
	TakePart(tx *sql.Tx, id string) ([]queue.Result, error)
	GiveUp(tx *sql.Tx, id string) error
	Unanswered(tx *sql.Tx, run string) (*wire.Unanswered, error)
	Told(ids ...string)
	Parts(ctx context.Context, run string) ([]wire.Transfer, error)
	Cancel(ctx context.Context, id string) (wire.Transfer, error)
	TryAgain(ctx context.Context, run string) error
	Subscribe(changed func(wire.Transfer), removed func(id string))
	WhyAllWaits() *wire.ErrorPayload
	SubscribePause(changed func(wire.Pause))
}

var _ Queue = (*queue.Service)(nil)

// Config is what the service needs. All fields are required.
type Config struct {
	DB     *state.DB
	Files  Files
	Queue  Queue
	Logger *slog.Logger
	Now    func() time.Time // the clock on the wall
}

// Service has the jobs of an engine and their runs. It implements queue.Checks.
type Service struct {
	Config
	ctx   context.Context // ends with Close
	stop  context.CancelFunc
	ended sync.WaitGroup // everything that works by itself, but for what tells the clients
	do    stages
	// Each of these belongs to one file, and its zero value has to do.
	looking looking // look.go
	working working // work.go

	asking sync.Mutex    // requests that change something come one after the other
	wake   chan struct{} // wakes keep; has room for one

	mu     sync.Mutex        // nobody waits for the database or for a server with it
	at     map[int64]reading // by the number of a run, like the others here
	active map[int64]*active
	held   int64 // a request needs this run for itself, so the loop leaves it alone; 0 is none
	turns  map[int64]turn
	turned chan struct{} // closed when a turn has ended, and then there is a new one
	// waiting is for what the runs wait now, and earlier for what they have waited before they tried it again. unsaved are those of which the database
	// says something else.
	waiting   map[int64]*waiting
	earlier   map[int64]waiting
	unsaved   map[int64]bool
	listeners []*listener
}

// stages are what the loop calls. Each function does one stage of a run: it returns nil when that is done, can be called again after a crash at any
// point, and returns the error of ctx when it has to end. An error of wire makes the run stopped with this reason. Only the loop writes the columns
// stage, starts, paused, result, reason and waits_since of a run, and only it sends events. The tests of the loop have others here.
type stages struct {
	look     func(ctx context.Context, run int64) error // look.go
	settle   func(ctx context.Context, run int64) error // settle.go; writes the numbers and the brakes, too
	read     func(ctx context.Context, run int64) error // content.go: the files with the choice read
	work     func(ctx context.Context, run int64) error // work.go: until no part is left
	takeBack func(ctx context.Context, run int64) error // work.go: the parts, for a pause, and before remember after a cancel
	remember func(ctx context.Context, run int64) error // memory.go: closing
	clean    func(ctx context.Context) error            // clean.go: now and then, for all runs
	// These two are for a request, in its transaction, see there. For resettle, the folder 0 stands for the whole plan.
	resettle   func(tx *sql.Tx, run, folder int64) error         // settle.go
	forgetLeft func(tx *sql.Tx, job int64, paths []string) error // memory.go
}

// reading is what only the memory has of a look: the folder that takes longest at the moment, and how many names it has brought so far.
type reading struct {
	folder string
	names  int64
	since  time.Time
}

const (
	// mostStarts is after how many crashes in one stage a run is stopped, so that it cannot end the engine at each start.
	mostStarts = 3
	// mostTries is how often in a row a stage may fail for a reason that no server has given, such as a full disk below the database.
	mostTries = 5
	// firstTry and lastTry are the shortest and the longest time between two of these.
	firstTry, lastTry = time.Second, time.Minute
	// waitsForEnd is how long a request waits until what it has stopped has come to its end.
	waitsForEnd = 10 * time.Second
	// eventPause is the shortest time between two events of one run or of one job.
	eventPause = 250 * time.Millisecond
	// unseenWaits is how long a run without a person waits for the same thing, and planStays how long a plan stays that nobody looks at.
	unseenWaits, planStays = 24 * time.Hour, 7 * 24 * time.Hour
	// tryLasts is after how long a try was not in vain, although nobody has said so: after a restart, no call is the one that has waited.
	tryLasts = time.Hour
	// tidyPause and cleanPause are the times between two looks for these, and between two calls of clean.
	tidyPause, cleanPause = time.Minute, time.Hour
)

var _ queue.Checks = (*Service)(nil)

// newService returns a service that does nothing by itself yet.
func newService(cfg Config) *Service {
	s := &Service{Config: cfg, at: map[int64]reading{}, active: map[int64]*active{}, turns: map[int64]turn{}, turned: make(chan struct{}),
		waiting: map[int64]*waiting{}, earlier: map[int64]waiting{}, unsaved: map[int64]bool{}, wake: make(chan struct{}, 1)}
	s.do = stages{look: s.look, settle: s.settle, read: s.read, work: s.work, takeBack: s.takeBack, remember: s.remember, clean: s.clean, resettle: s.resettle, forgetLeft: s.forgetLeft}
	s.ctx, s.stop = context.WithCancel(context.Background())
	return s
}

// Open goes on with the runs that the last engine has left. At its end it calls Queue.Use, and from then on parts can work.
func Open(ctx context.Context, cfg Config) (*Service, error) {
	s := newService(cfg)
	if err := s.begin(ctx); err != nil {
		s.stop()
		return nil, fmt.Errorf("cannot open the list of jobs: %w", err)
	}
	return s, nil
}

func (s *Service) begin(ctx context.Context) error {
	var open []run
	turns := map[int64]turn{}
	err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		open, err = list(tx, scanRun, "SELECT "+runColumns+" FROM runs WHERE stage <> 'ended' AND job IN (SELECT n FROM jobs) ORDER BY n")
		for _, r := range open {
			if r.stage == stageWorking || r.stage == stageClosing {
				j, err := findJob(tx, "n = ?", r.job)
				if err != nil {
					return err
				}
				turns[r.n] = s.turnOf(r, j)
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	for _, r := range open {
		// Its parts go on by themselves, so no other run may begin beside them, whichever of the two is faster now.
		if _, mayHaveParts := turns[r.n]; mayHaveParts {
			parts, err := s.Queue.Parts(ctx, r.id)
			if err != nil {
				return err
			}
			if len(parts) > 0 {
				s.turns[r.n] = turns[r.n]
			}
		}
	}
	s.Queue.Subscribe(s.partChanged, func(string) {})
	s.Queue.SubscribePause(func(wire.Pause) { // who waits for a turn has to say something else now, see orAll
		s.mu.Lock()
		defer s.mu.Unlock()
		s.turnsAgain()
	})
	s.ended.Go(s.keep)
	for _, r := range open {
		if r.waitsSince != nil && (r.reason != nil || r.result != "") {
			reason := r.reason
			if r.result != "" {
				reason = nil // that one is why it ends, and not for what it waits until then
			}
			s.mu.Lock()
			s.earlier[r.n] = waiting{since: *r.waitsSince, until: s.Now(), calls: []reasonOf{{reason: reason}}}
			s.mu.Unlock()
		}
		if r.stage != stageReady {
			s.goOn(r.n)
		}
	}
	pokes(s.wake) // the last engine may have left the rows of a deleted job
	s.Queue.Use(s)
	return nil
}

// Close begins with Queue.Use(nil). It comes before that of the queue, and leaves the parts to it.
func (s *Service) Close(ctx context.Context) error {
	s.Queue.Use(nil)
	s.mu.Lock() // see goOn
	s.stop()
	s.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		s.ended.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return errors.New("some comparisons of folders did not stop in time")
	}
}

// active is a run at which the loop is at work. A plan that waits for a person has none, and neither has a paused run once its parts are back.
type active struct {
	cancel context.CancelFunc // of what it does at the moment
	again  bool               // the row has changed, so the loop looks at it once more
	ended  chan struct{}      // closed at the end
}

// goOn makes the loop look at the row of a run, because it has changed: what the loop does at the moment is interrupted, and the row says what
// comes now. So whoever changes a row writes it first, and then calls this.
func (s *Service) goOn(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch d := s.active[n]; {
	case s.ctx.Err() != nil, s.held == n:
	case d != nil:
		d.again = true
		d.cancel()
	default:
		d = &active{cancel: func() {}, ended: make(chan struct{})}
		s.active[n] = d
		s.ended.Go(func() { s.loop(n, d) })
	}
}

// loop does one stage after the other until the run has ended, waits for a person, or is paused.
func (s *Service) loop(n int64, d *active) {
	failed := 0
	for {
		ctx, cancel := context.WithCancel(s.ctx)
		s.mu.Lock()
		d.again, d.cancel = false, cancel // before the look at the row, so that no change of it is missed
		isHeld := s.held == n
		s.mu.Unlock()
		goesOn := false
		var err error
		if !isHeld {
			goesOn, err = s.step(ctx, n)
		}
		switch {
		case err == nil:
			failed = 0
			s.waitsNoMore(n, d)
		case ctx.Err() != nil: // somebody has interrupted it
			goesOn = !isHeld
		default:
			goesOn = true
			failed++
			s.Logger.Error("a run could not go on", "run", n, "error", err, "times", failed)
			reason := s.payloadOf(err)
			if failed >= mostTries && !errors.Is(err, errNotBack) {
				if err := s.stopRun(n, reason); err == nil {
					failed = 0
					break
				}
			}
			s.waitsFor(n, d, reason)
			select {
			case <-ctx.Done():
			case <-time.After(min(firstTry<<min(failed-1, 10), lastTry)):
			}
			s.waitsFor(n, d, nil)
		}
		cancel()
		if !s.staysAt(n, d, goesOn) {
			return
		}
	}
}

// staysAt is false if the loop is done with a run. Then the run is in nobody's way any more.
func (s *Service) staysAt(n int64, d *active, goesOn bool) bool {
	s.mu.Lock()
	if s.ctx.Err() == nil && s.held != n && (goesOn || d.again) {
		s.mu.Unlock()
		return true
	}
	delete(s.active, n)
	delete(s.at, n)
	delete(s.waiting, n) // of a stage that has forgotten to say that it goes on
	if _, hadTurn := s.turns[n]; hadTurn {
		delete(s.turns, n)
		s.turnsAgain()
	}
	close(d.ended)
	s.mu.Unlock()
	s.news(n)
	return false
}

// errNotBack marks an error of takeBack. As long as a part can still be at work at a server, the run does not end, whatever happens.
var errNotBack = errors.New("the parts of the run are not back yet")

// step does the next thing of a run, and reports whether there is more to do.
func (s *Service) step(ctx context.Context, n int64) (goesOn bool, err error) {
	var r run
	var j job
	err = s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		r, j, err = findRun(tx, "n = ?", n)
		return err
	})
	switch {
	case wire.CodeOf(err) == wire.CodeNotFound: // its job is gone
		return false, nil
	case err != nil:
		return true, err
	case r.stage == stageReady, r.stage == stageEnded, r.paused && r.stage != stageWorking:
		return false, nil
	case r.paused, r.stage == stageClosing && r.result != "":
		if err := s.do.takeBack(ctx, n); err != nil {
			return true, fmt.Errorf("%w: %w", errNotBack, err)
		}
		if r.paused {
			return false, nil
		}
	}

	do, isCounted, needsTurn := s.do.look, false, true
	switch r.stage {
	case stageLooking: // it counts its crashes by folder
	case stageSettling:
		do, isCounted = s.do.settle, true
	case stageReading:
		do, isCounted, needsTurn = s.do.read, true, false
	case stageWorking: // the queue counts for each item
		do = s.do.work
	case stageClosing:
		do, isCounted, needsTurn = s.do.remember, true, false
	default:
		return true, damaged(fmt.Errorf("a run has the stage %q", r.stage))
	}
	if needsTurn {
		if err := s.takesTurn(ctx, r, j); err != nil {
			return true, err
		}
	}
	count := func(by int) error {
		if !isCounted {
			return nil
		}
		return s.writeRun("UPDATE runs SET starts = max(0, starts + ?) WHERE n = ? AND stage = ?", by, n, r.stage)
	}
	if isCounted && r.starts >= mostStarts {
		return true, s.stopRun(n, &wire.ErrorPayload{Code: wire.CodeInternal, Message: fmt.Sprintf("filebridge has ended %d times at the same point of this comparison, so it was stopped", mostStarts)})
	}
	if err := count(1); err != nil {
		return true, err
	}
	if err = do(ctx, n); err == nil {
		return true, s.stageDone(r, j)
	}
	if err := count(-1); err != nil { // it was no crash
		return true, err
	}
	// That the engine is about to end is no answer of a server.
	if e, isAnswer := errors.AsType[*wire.Error](err); isAnswer && e.Code != wire.CodeEngineStopping && ctx.Err() == nil {
		return true, s.stopRun(n, s.payloadOf(err))
	}
	return true, err
}

// writeRun runs one statement. It does not end with a stage: what has happened has to be written down.
func (s *Service) writeRun(statement string, args ...any) error {
	return s.DB.WriteTogether(func(tx *sql.Tx) error {
		_, err := tx.Exec(statement, args...)
		return err
	})
}

// stageDone writes down what comes after a stage, unless somebody has already said something else.
func (s *Service) stageDone(r run, j job) error {
	err := s.DB.Write(context.Background(), func(tx *sql.Tx) error {
		now, _, err := findRun(tx, "n = ?", r.n)
		if err != nil || now.stage != r.stage {
			return err
		}
		switch r.stage {
		case stageLooking:
			return s.goesTo(tx, r.n, stageSettling)
		case stageSettling:
			return s.settled(tx, now)
		case stageReading: // some rows are not as the person has seen them
			if _, err := tx.Exec("UPDATE runs SET choices = choices + 1 WHERE n = ?", r.n); err != nil {
				return err
			}
			return s.goesTo(tx, r.n, stageReady)
		case stageWorking:
			return s.goesTo(tx, r.n, stageClosing)
		}
		return s.endRun(tx, now, now.result, now.reason)
	})
	if wire.CodeOf(err) == wire.CodeNotFound {
		return nil
	}
	s.forgetsWaits(r.n)
	s.news(r.n)
	s.newsOfJob(j.id)
	return err
}

// goesTo gives a run another stage. A plan that waits for a person does nothing, and neither does a run whose work is done, so neither is paused, and nothing
// that comes after such a plan is, whatever an older version of this program has left there.
func (s *Service) goesTo(tx *sql.Tx, n int64, stage string) error {
	staysPaused := stage != stageReady && stage != stageClosing
	_, err := tx.Exec(`UPDATE runs SET stage = ?1, starts = 0, reason = NULL, paused = paused AND ?2 AND stage <> 'ready', waits_since = iif(paused AND ?2 AND stage <> 'ready', waits_since, NULL),
		touched_at = iif(?1 = 'ready', ?3, touched_at) WHERE n = ?4`, stage, staysPaused, s.Now().UnixMilli(), n)
	return err
}

// settled is for a plan that has just been made. Without a person, a brake holds back what the design says, or stops the run. A plan in which nobody
// can say or do anything ends by itself.
func (s *Service) settled(tx *sql.Tx, r run) error {
	hasMore, err := isThere(tx, `SELECT 1 FROM entries WHERE run = ? AND state = 'open' AND grp <> '' AND (choices <> '[]' OR step NOT IN ('', 'none', 'remember', 'forget'))`, r.n)
	if err != nil {
		return err
	}
	if !r.isUnseen() {
		if hasMore || len(r.brakes) > 0 {
			return s.goesTo(tx, r.n, stageReady)
		}
		return s.goesTo(tx, r.n, stageClosing)
	}
	for i, b := range r.brakes {
		if isForAll(b.Brake) {
			return s.endRun(tx, r, wire.ResultStopped, nil) // the brakes say why
		}
		r.brakes[i].Answer = answerHold
	}
	if _, err := tx.Exec("UPDATE runs SET brakes = ? WHERE n = ?", packList(r.brakes), r.n); err != nil {
		return err
	}
	if hasMore {
		return s.goesTo(tx, r.n, stageWorking)
	}
	return s.goesTo(tx, r.n, stageClosing)
}

// isForAll reports whether the whole run waits for the answer to a brake, see "The brakes" in the design. Of another disk below a side, only what is
// below it does, and an empty side that is not empty any more holds only the deletions.
func isForAll(b wire.Brake) bool {
	return b.Kind == wire.BrakeEmpty && !b.Held || b.Kind == wire.BrakeNoRoom || b.Kind == wire.BrakeOtherSide && b.Folder == ""
}

// stopRun ends a run that cannot go on. After its first step, its parts come back first, and what is done is written into the memory.
func (s *Service) stopRun(n int64, reason *wire.ErrorPayload) error {
	var j job
	err := s.DB.Write(context.Background(), func(tx *sql.Tx) (err error) {
		var r run
		if r, j, err = findRun(tx, "n = ?", n); err != nil {
			return err
		}
		return s.breakOff(tx, r, wire.ResultStopped, reason)
	})
	if wire.CodeOf(err) == wire.CodeNotFound {
		return nil
	}
	s.forgetsWaits(n)
	s.news(n)
	s.newsOfJob(j.id)
	return err
}

// breakOff ends a run before it is done. After its first step, that takes time, and until then the result says that it is on its way there. If it has waited for
// a server, it has waited since then.
func (s *Service) breakOff(tx *sql.Tx, r run, result wire.RunResult, reason *wire.ErrorPayload) error {
	switch r.stage {
	case stageEnded:
		return nil
	case stageClosing:
		if r.result != "" { // something else has ended it before
			result, reason = r.result, r.reason
		}
	case stageWorking:
		_, err := tx.Exec("UPDATE runs SET stage = 'closing', starts = 0, waits_since = iif(paused, NULL, waits_since), paused = 0, result = ?, reason = ? WHERE n = ?", result, packNull(reason), r.n)
		return err
	}
	return s.endRun(tx, r, result, reason)
}

// waitsForSomebody are the entries of a run that somebody has to decide or to repair, see section 7 of the design: what has failed, and what was not
// done although somebody could say something about it, or because a server did not answer. What a person has left out or called the same is not among
// them. What goes with a folder counts as one.
const waitsForSomebody = `whole = 0 AND (state = 'failed' OR state <> 'done' AND grp <> '' AND choices <> '[]' AND choice NOT IN ('leave', 'never', 'same')
	OR grp = 'left' AND (a ->> '$.Why' LIKE '` + untold + `%' OR b ->> '$.Why' LIKE '` + untold + `%'))`

// endRun writes the end of a run. result is empty if it has come there by itself. The number of what waits for somebody stands beside the numbers of the
// look and the work, because the rows go before the run does.
func (s *Service) endRun(tx *sql.Tx, r run, result wire.RunResult, reason *wire.ErrorPayload) error {
	var open int64
	var isEmpty bool
	if result == "" {
		// Of a folder, why says that nobody could read it, or that its list certainly lacks something.
		err := tx.QueryRow("SELECT (SELECT count(*) FROM entries WHERE run = ?1 AND "+waitsForSomebody+") + (SELECT count(*) FROM folders WHERE run = ?1 AND why <> '')", r.n).Scan(&open)
		if err != nil {
			return err
		}
		if isEmpty, err = hasEmptyOriginal(tx, r); err != nil {
			return err
		}
		if result = wire.ResultDone; open > 0 || isEmpty {
			result = wire.ResultNeedsYou
		}
	}
	_, err := tx.Exec("UPDATE runs SET stage = 'ended', starts = 0, paused = 0, waits_since = NULL, result = ?, reason = ?, ended_at = ?, numbers = json_set(numbers, '$.needs_you', ?, '$.empty', json(iif(?, 'true', 'false'))) WHERE n = ?",
		result, packNull(reason), s.Now().UnixMilli(), open, isEmpty, r.n)
	return err
}

// hasEmptyOriginal reports whether a run that only copies has found no file at all in the original, although the target has some. Nothing goes because of that,
// so no brake asks, but a missing disk would look like a good backup, night after night. A folder that nobody could read is no proof.
func hasEmptyOriginal(tx *sql.Tx, r run) (is bool, err error) {
	look := r.numbers.Look
	if r.jobAs.Mode != wire.ModeCopy || look.FilesA > 0 || look.Folders == 0 {
		return false, nil
	}
	hasFiles := look.FilesB > 0 || slices.ContainsFunc(r.numbers.Groups, func(g wire.GroupCount) bool { return g.Files > 0 })
	if !hasFiles {
		return false, nil
	}
	isUnread, err := isThere(tx, "SELECT 1 FROM folders WHERE run = ? AND why <> ''", r.n)
	return !isUnread, err
}

// turn is what a run needs for itself while it is at work: before its look and before its first step it waits for each other one that changes a folder
// which it reads or changes, or the other way round.
type turn struct {
	id, name      string // of the run and of its job
	uses, changes []wire.Location
}

// turnOf goes by the job as it was when the run began.
func (s *Service) turnOf(r run, j job) turn {
	a, b := s.placesOf(j.a), s.placesOf(j.b)
	t := turn{id: r.id, name: s.called(j), uses: append(a, b...), changes: b}
	if r.jobAs.Mode == wire.ModeBoth || r.jobAs.Mode == wire.ModeMerge {
		t.changes = t.uses
	}
	return t
}

func (t turn) isInTheWayOf(other turn) bool {
	return areTogether(t.changes, other.uses, true) || areTogether(other.changes, t.uses, true)
}

// takesTurn returns when no other run is in the way. A run keeps its turn until the loop is done with it, so it takes it only once.
func (s *Service) takesTurn(ctx context.Context, r run, j job) error {
	mine := s.turnOf(r, j)
	defer func() {
		s.waitsFor(r.n, &mine, nil)
		if ctx.Err() == nil {
			s.waitsNoMore(r.n, &mine)
		}
	}()
	for {
		s.mu.Lock()
		_, isMine := s.turns[r.n]
		var other *turn
		for n, t := range s.turns {
			if n != r.n && t.isInTheWayOf(mine) {
				other = &t
			}
		}
		turned := s.turned
		if isMine || other == nil {
			s.turns[r.n] = mine
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		s.waitsFor(r.n, &mine, s.orAll(&wire.ErrorPayload{Code: wire.CodeInUse, Message: fmt.Sprintf("“%s” is at work in the same folder, so this begins when that has ended.", other.name), Details: &wire.Details{Run: other.id}}))
		select {
		case <-turned:
		case <-ctx.Done():
		}
		if ctx.Err() != nil { // at the end of the engine, every turn ends, too, and nothing may begin because of that
			return ctx.Err()
		}
	}
}

// turnsAgain lets each run that waits for a turn look once more. The caller holds the lock.
func (s *Service) turnsAgain() {
	close(s.turned)
	s.turned = make(chan struct{})
}

// orAll is the reason of a run that waits until somebody else has ended. While everything is paused, that one waits too, so the pause is the reason.
func (s *Service) orAll(inTheWay *wire.ErrorPayload) *wire.ErrorPayload {
	return cmp.Or(s.Queue.WhyAllWaits(), inTheWay)
}

// placesOf returns where a side is at the servers, and the side itself.
func (s *Service) placesOf(at wire.Location) []wire.Location {
	return append(slices.Clone(s.Files.Covers(at, wire.Folder)), at)
}

// areTogether reports whether one of some places is one of the others, inside of it or around it.
func areTogether(some, others []wire.Location, ignoreCase bool) bool {
	return slices.ContainsFunc(some, func(a wire.Location) bool {
		return slices.ContainsFunc(others, func(b wire.Location) bool {
			one, other := names.Key(a.Path, ignoreCase), names.Key(b.Path, ignoreCase)
			return a.Connection == b.Connection && (one == other || one == "" || other == "" || strings.HasPrefix(one, other+"/") || strings.HasPrefix(other, one+"/"))
		})
	})
}

// called is how a sentence names a job.
func (s *Service) called(j job) string {
	if j.name != "" {
		return j.name
	}
	a, b := s.named(j.a, j.b)
	return a + " and " + b
}

// payloadOf is an error as clients see it.
func (s *Service) payloadOf(err error) *wire.ErrorPayload {
	err = queue.NoRoom(err)
	p := &wire.ErrorPayload{Code: wire.CodeOf(err), Message: "an unexpected error; the log of the engine has the details"}
	if e, ok := errors.AsType[*wire.Error](err); ok {
		p.Message, p.Details = e.Message, e.Details
	}
	p.Retryable = p.Code.Retryable()
	return p
}

// waiting is for what a run waits. Several of its calls can wait at the same time, for one server or for two.
type waiting struct {
	since time.Time
	until time.Time  // when it has tried again, see tryLasts
	calls []reasonOf // the first one waits longest
}

type reasonOf struct {
	call   any
	reason *wire.ErrorPayload
}

// reach asks a server for a run. As long as it waits, the run says for what.
func (s *Service) reach(ctx context.Context, run int64, at wire.Location, call func(ctx context.Context) error) error {
	mine := new(byte)
	err := s.Queue.Reach(ctx, at, func(reason *wire.ErrorPayload) { s.waitsFor(run, mine, s.withServer(at, reason)) }, call)
	s.waitsFor(run, mine, nil)
	if ctx.Err() == nil {
		s.waitsNoMore(run, mine)
	}
	return err
}

// withServer names the server that a reason is about. A run can have two of them, and the reason itself is often one of a library that knows no name.
// That of code_required begins with it already.
func (s *Service) withServer(at wire.Location, reason *wire.ErrorPayload) *wire.ErrorPayload {
	if reason == nil || s.Files.IsLocal(at) || reason.Details != nil && reason.Details.Connection != "" {
		return reason
	}
	switch reason.Code {
	case wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeRemoteError, wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeTrustRequired:
		named := *reason
		named.Message = fmt.Sprintf("“%s”: %s", s.Files.Label(at.Connection), reason.Message)
		return &named
	}
	return reason
}

// ofPart is the reason of a part. The queue names there the connection that is out of order. If that is a side of the job, it is no server on the way.
func (s *Service) ofPart(j job, reason *wire.ErrorPayload) *wire.ErrorPayload {
	if reason == nil || reason.Details == nil {
		return reason
	}
	for _, side := range []wire.Location{j.a, j.b} {
		if side.Connection == reason.Details.Connection {
			own, details := *reason, *reason.Details
			details.Connection, own.Details = "", &details
			return s.withServer(side, &own)
		}
	}
	return reason
}

// waits notes for what a run waits, or with nil that it goes on. It is for what is no call of reach, such as a transfer that is in the way.
func (s *Service) waits(run int64, reason *wire.ErrorPayload) {
	s.waitsFor(run, nil, reason)
	if reason == nil {
		s.waitsNoMore(run, nil)
	}
}

// waitsFor is waits for one of several calls: a run goes on when none of them waits any more. A gate opens for one try now and then, and the next engine
// begins with one, so only waitsNoMore says that it was not in vain: if the run waits for the same again before that, it has waited all the time. Neither
// waits for the database, because the queue may call them with a lock.
func (s *Service) waitsFor(run int64, call any, reason *wire.ErrorPayload) {
	s.mu.Lock()
	w := s.waiting[run]
	if w == nil {
		w = &waiting{}
	}
	i := slices.IndexFunc(w.calls, func(r reasonOf) bool { return r.call == call })
	switch {
	case reason == nil && i < 0:
		s.mu.Unlock()
		return
	case reason == nil && len(w.calls) == 1:
		delete(s.waiting, run)
		w.until = s.Now()
		s.earlier[run] = *w
	case reason == nil:
		w.calls = slices.Delete(w.calls, i, i+1)
	case i >= 0:
		if isPaused(w.calls[i].reason) && !isPaused(reason) { // the time in a pause for everything is no time that a server was away
			w.since = s.Now()
		}
		w.calls[i].reason = reason
	default:
		w.calls = append(w.calls, reasonOf{call, reason})
	}
	if reason != nil && w.since.IsZero() {
		w.since = s.Now()
		if e, isKnown := s.earlier[run]; isKnown {
			if before := e.calls[0].reason; before == nil || before.Code == reason.Code && before.Message == reason.Message {
				w.since = e.since
			}
		}
		delete(s.earlier, run)
		s.waiting[run] = w
	}
	s.unsaved[run] = true
	s.mu.Unlock()
	pokes(s.wake)
	s.news(run)
}

// isPaused reports whether something waits only because everything is paused. That is said once for all of it, and ends no run however long it lasts.
func isPaused(reason *wire.ErrorPayload) bool { return reason != nil && reason.Code == wire.CodePaused }

// waitsNoMore is for a call that has got its answer.
func (s *Service) waitsNoMore(run int64, call any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, isKnown := s.earlier[run]; isKnown && e.calls[0].call == call {
		delete(s.earlier, run)
		s.unsaved[run] = true
		pokes(s.wake)
	}
}

// forgetsWaits is for the end of a stage: what the run waits for from now on has nothing to do with that.
func (s *Service) forgetsWaits(run int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.waiting, run)
	delete(s.earlier, run)
}

// pokes wakes a goroutine that waits for ch, which has room for one.
func pokes(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// keep writes down what runs wait for, and does now and then what nobody asks for.
func (s *Service) keep() {
	tidy := time.NewTicker(tidyPause)
	defer tidy.Stop()
	var cleaned time.Time
	for s.ctx.Err() == nil {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
			s.saveWaits()
			s.logs("cannot take away the runs of a deleted job", s.sweep())
		case <-tidy.C:
			s.logs("cannot end runs that wait too long", s.endLate())
			if time.Since(cleaned) >= cleanPause {
				cleaned = time.Now()
				s.logs("cannot take away old runs", s.cleans())
			}
		}
	}
}

func (s *Service) logs(what string, err error) {
	if err != nil && s.ctx.Err() == nil {
		s.Logger.Warn(what, "error", err)
	}
}

// saveWaits writes down since when runs wait, so that the next engine knows it.
func (s *Service) saveWaits() {
	s.mu.Lock()
	unsaved := s.unsaved
	s.unsaved = map[int64]bool{}
	s.mu.Unlock()
	for n := range unsaved {
		err := s.DB.WriteTogether(func(tx *sql.Tx) error {
			var reason, since any
			s.mu.Lock()
			w, isKnown := s.earlier[n]
			if now := s.waiting[n]; now != nil {
				w, isKnown = *now, true
			}
			if isKnown {
				reason, since = packNull(w.calls[0].reason), w.since.UnixMilli()
			}
			s.mu.Unlock()
			_, err := tx.Exec("UPDATE runs SET reason = iif(result = '', ?, reason), waits_since = ? WHERE n = ? AND stage <> 'ended' AND paused = 0", reason, since, n)
			return err
		})
		s.logs("cannot write down what a run waits for", err)
		s.newsOfJobOf(n) // it needs somebody, or not any more
	}
}

// endLate ends the runs without a person that have waited for a day, so that they are in nobody's way any more, and the plans that nobody has looked at
// for a week.
func (s *Service) endLate() error {
	late := map[int64]*wire.ErrorPayload{} // why they are stopped
	s.mu.Lock()
	for n, w := range s.waiting {
		if s.Now().Sub(w.since) >= unseenWaits && !isPaused(w.calls[0].reason) {
			late[n] = w.calls[0].reason
		}
	}
	for n, w := range s.earlier {
		if s.Now().Sub(w.until) >= tryLasts {
			delete(s.earlier, n)
			s.unsaved[n] = true
			pokes(s.wake)
		}
	}
	s.mu.Unlock()
	var open []run
	err := s.DB.Read(s.ctx, func(tx *sql.Tx) (err error) {
		open, err = list(tx, scanRun, "SELECT "+runColumns+" FROM runs WHERE stage <> 'ended'")
		return err
	})
	if err != nil {
		return err
	}
	for _, r := range open {
		isOld := r.stage == stageReady && s.Now().Sub(r.touchedAt) >= planStays
		reason, isLate := late[r.n]
		if !isOld && !(isLate && r.isUnseen()) {
			continue
		}
		err := s.DB.Write(s.ctx, func(tx *sql.Tx) error {
			now, _, err := findRun(tx, "n = ?", r.n)
			switch {
			case err != nil || now.stage != r.stage || !now.touchedAt.Equal(r.touchedAt) || now.stage == stageClosing: // somebody was faster
				return err
			case isOld:
				return s.breakOff(tx, now, wire.ResultCancelled, nil)
			}
			return s.breakOff(tx, now, wire.ResultStopped, reason)
		})
		if err != nil && wire.CodeOf(err) != wire.CodeNotFound {
			return err
		}
		s.goOn(r.n)
		s.news(r.n)
		s.newsOfJobOf(r.n)
	}
	return nil
}

// cleans calls clean, and tells the clients about the comparisons that are gone.
func (s *Service) cleans() error {
	ids := func() (all []string, err error) {
		err = s.DB.Read(s.ctx, func(tx *sql.Tx) (err error) {
			all, err = list(tx, scanOne[string], "SELECT id FROM jobs WHERE name = ''")
			return err
		})
		return all, err
	}
	before, err := ids()
	if err != nil {
		return err
	}
	cleanErr := s.do.clean(s.ctx)
	after, err := ids()
	if err == nil {
		for _, id := range before {
			if !slices.Contains(after, id) {
				s.newsOfJob(id)
			}
		}
	}
	return errors.Join(cleanErr, err)
}

// sweep takes away what is left of the runs of deleted jobs, in pieces, so that the queue does not wait for a million rows.
func (s *Service) sweep() error {
	var gone []int64
	err := s.DB.Read(s.ctx, func(tx *sql.Tx) (err error) {
		gone, err = list(tx, scanOne[int64], "SELECT n FROM runs WHERE job NOT IN (SELECT n FROM jobs)")
		return err
	})
	for _, n := range gone {
		for _, statement := range []string{
			"DELETE FROM entries WHERE n IN (SELECT n FROM entries WHERE run = ? LIMIT 10000)",
			"DELETE FROM folders WHERE n IN (SELECT n FROM folders WHERE run = ? LIMIT 10000)",
			"DELETE FROM runs WHERE n = ?",
		} {
			for more := int64(1); more > 0 && err == nil; {
				err = s.DB.Write(s.ctx, func(tx *sql.Tx) error {
					result, err := tx.Exec(statement, n)
					if err == nil {
						more, err = result.RowsAffected()
					}
					return err
				})
			}
		}
	}
	return err
}

// listener gets the events of all jobs and runs. It remembers only which ones have news, not what they are, so a slow one gets fewer events, always
// with the newest state.
type listener struct {
	job     func(wire.Job)
	removed func(id string)
	run     func(wire.Run)

	mu   sync.Mutex
	news map[topic]time.Time // when it may be told at the earliest
	wake chan struct{}
}

// topic is a run by its number, or a job by its id.
type topic struct {
	run int64
	job string
}

// news tells the clients about a run, soon.
func (s *Service) news(run int64) { s.announce(topic{run: run}) }

// newsOfJob tells them about a job, also if it is gone.
func (s *Service) newsOfJob(id string) { s.announce(topic{job: id}) }

// newsOfJobOf is newsOfJob for the job of a run.
func (s *Service) newsOfJobOf(run int64) {
	var id string
	err := s.DB.Read(s.ctx, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT id FROM jobs WHERE n = (SELECT job FROM runs WHERE n = ?)", run).Scan(&id)
	})
	if err == nil {
		s.newsOfJob(id)
	}
}

func (s *Service) announce(about topic) {
	if about == (topic{}) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.listeners {
		l.note(about, time.Time{})
	}
}

func (l *listener) note(about topic, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, isKnown := l.news[about]; !isKnown {
		l.news[about] = at
		pokes(l.wake)
	}
}

// Subscribe calls job after a job has changed, removed after one was removed, and run after a run has changed, but at most four times in a second for
// each. The calls come one after the other, and end with Close.
func (s *Service) Subscribe(job func(wire.Job), removed func(id string), run func(wire.Run)) {
	l := &listener{job: job, removed: removed, run: run, news: map[topic]time.Time{}, wake: make(chan struct{}, 1)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	s.listeners = append(s.listeners, l)
	go s.deliver(l)
}

// next takes something that may be told, or returns how long to wait for it.
func (l *listener) next(told map[topic]time.Time) (about topic, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	wait = time.Hour
	for one, at := range l.news {
		if earliest := told[one].Add(eventPause); earliest.After(at) {
			at = earliest
		}
		if d := at.Sub(now); d <= 0 {
			delete(l.news, one)
			return one, 0
		} else if d < wait {
			wait = d
		}
	}
	return topic{}, wait
}

// deliver runs until Close. Nobody waits for it, because the functions of a listener can take any time.
func (s *Service) deliver(l *listener) {
	told := map[topic]time.Time{}
	for s.ctx.Err() == nil {
		about, wait := l.next(told)
		if about == (topic{}) {
			timer := time.NewTimer(wait)
			select {
			case <-s.ctx.Done():
			case <-l.wake:
			case <-timer.C:
			}
			timer.Stop()
			continue
		}
		maps.DeleteFunc(told, func(_ topic, at time.Time) bool { return time.Since(at) > eventPause })
		told[about] = time.Now()
		var err error
		if about.job != "" {
			var j wire.Job
			if j, err = s.Job(s.ctx, about.job); err == nil {
				l.job(j)
			} else if wire.CodeOf(err) == wire.CodeNotFound {
				l.removed(about.job)
				err = nil
			}
		} else {
			var r wire.Run
			if r, err = s.oneRun(s.ctx, "n = ?", about.run); err == nil {
				l.run(r)
			} else if wire.CodeOf(err) == wire.CodeNotFound {
				err = nil // its job is gone, and that has an event
			}
		}
		if err != nil && s.ctx.Err() == nil {
			l.note(about, time.Now().Add(firstTry))
		}
	}
}

// reads notes which folder a look reads, and how many names have come so far. An empty one is no folder.
func (s *Service) reads(run int64, folder string, names int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if folder == "" {
		delete(s.at, run)
	} else {
		now := reading{folder, names, s.Now()}
		if before := s.at[run]; before.folder == folder {
			now.since = before.since
		}
		s.at[run] = now
	}
}

// Sleep and Awake are those of the computer. After Awake, all that a run asks for begins anew. Nothing waits for a run before the sleep, so there is
// nothing to do then.
func (s *Service) Sleep() {}

// Awake see Sleep. Most connections are dead by now without saying so, and a list with news has no time limit.
func (s *Service) Awake() {
	s.mu.Lock()
	atWork := slices.Collect(maps.Keys(s.active))
	s.mu.Unlock()
	for _, n := range atWork {
		s.goOn(n)
	}
}
