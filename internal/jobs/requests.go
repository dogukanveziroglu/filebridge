package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	runsPage, entriesPage = 50, 200
	// mostNever is how many entries can get the choice never at the same time: each is a line in the rules of the job, and every name of every look is
	// compared with all of them.
	mostNever = 200
	// mostApart is how many folders are settled one by one after a choice. With more of them, all of the plan is settled once.
	mostApart = 200
	// chosenStays is how long a plan in which somebody has decided something is in the way of a run without a person, since anybody has last touched it.
	chosenStays = 24 * time.Hour
	// touchPause is how exactly a plan knows when somebody has last looked at it.
	touchPause = 10 * time.Minute
)

// findRun returns one run with its job. A run whose job was removed is gone, too.
func findRun(tx *sql.Tx, where string, args ...any) (run, job, error) {
	r, err := scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE "+where, args...))
	if err == nil {
		var j job
		if j, err = findJob(tx, "n = ?", r.job); err == nil {
			return r, j, nil
		}
	}
	if errors.Is(err, sql.ErrNoRows) || wire.CodeOf(err) == wire.CodeNotFound {
		err = wire.Errorf(wire.CodeNotFound, "there is no run %v", args[0])
	}
	return run{}, job{}, err
}

func findJob(tx *sql.Tx, where string, args ...any) (job, error) {
	j, err := scanJob(tx.QueryRow("SELECT "+jobColumns+" FROM jobs WHERE "+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		err = wire.Errorf(wire.CodeNotFound, "there is no job %v", args[0])
	}
	return j, err
}

// errAtWork is for a request that cannot be done as long as a run is at work.
func (s *Service) errAtWork(r run, j job) error {
	text := fmt.Sprintf("“%s” is at work. Wait for the end of that, or cancel it.", s.called(j))
	switch {
	case r.result != "": // somebody has cancelled it, or it was stopped
		text = fmt.Sprintf("“%s” is ending, and waits for a server that has not answered yet. Try again when it has ended, or end it without waiting if that server never comes back.", s.called(j))
	case r.stage == stageClosing:
		text = fmt.Sprintf("“%s” is about to end. Try again in a moment.", s.called(j))
	case r.paused:
		text = fmt.Sprintf("“%s” was paused in the middle of its work. Go on with that, or cancel it.", s.called(j))
	}
	err := wire.Errorf(wire.CodeInUse, "%s", text)
	err.Details = &wire.Details{Run: r.id}
	return err
}

// openRun returns the run of a job that has not ended, or false. isAtWork: the loop is not done with it, or its first step is behind it.
func (s *Service) openRun(tx *sql.Tx, j job) (r run, isOpen, isAtWork bool, err error) {
	r, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE job = ? AND stage <> 'ended'", j.n))
	if errors.Is(err, sql.ErrNoRows) {
		return run{}, false, false, nil
	}
	return r, true, r.stage != stageReady && (!r.paused || s.isActive(r.n)), err
}

func (s *Service) isActive(n int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[n] != nil
}

// untilQuiet waits until the loop is done with a run, but not for longer than a client would. It is false if it is still at work then.
func (s *Service) untilQuiet(ctx context.Context, n int64) bool {
	s.mu.Lock()
	d := s.active[n]
	s.mu.Unlock()
	if d == nil {
		return true
	}
	timer := time.NewTimer(waitsForEnd)
	defer timer.Stop()
	select {
	case <-d.ended:
		return true
	case <-timer.C:
	case <-ctx.Done():
	}
	return false
}

// lastIsQuiet waits for the last run of a job if that has ended, but what it has asked a server for has not. Such a run could still write something down.
func (s *Service) lastIsQuiet(ctx context.Context, j job) error {
	var last run
	err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		last, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE job = ? ORDER BY n DESC LIMIT 1", j.n))
		return err
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case last.stage == stageEnded && !s.untilQuiet(ctx, last.n):
		return s.errAtWork(last, j)
	}
	return nil
}

// Jobs returns all jobs by their names, and then the comparisons that nobody has saved, the newest first.
func (s *Service) Jobs(ctx context.Context) (views []wire.Job, err error) {
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		views = nil
		all, err := list(tx, scanJob, "SELECT "+jobColumns+" FROM jobs ORDER BY name = '', name_key, n DESC")
		for _, j := range all {
			v, err := s.viewJob(tx, j)
			if err != nil {
				return err
			}
			views = append(views, v)
		}
		return err
	})
	return views, err
}

// Job returns one job.
func (s *Service) Job(ctx context.Context, id string) (v wire.Job, err error) {
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		j, err := findJob(tx, "id = ?", id)
		if err == nil {
			v, err = s.viewJob(tx, j)
		}
		return err
	})
	return v, err
}

func (j job) asNew() wire.NewJob {
	return wire.NewJob{Name: j.name, A: j.a, B: j.b, Mode: j.asked.Mode, LeaveOut: j.asked.LeaveOut, WithSystemFiles: j.asked.WithSystemFiles, KeepBoth: j.asked.KeepBoth,
		MayDelete: j.asked.MayDelete, Schedule: j.asked.Schedule, Keep: j.asked.Keep}
}

func (s *Service) viewJob(tx *sql.Tx, j job) (wire.Job, error) {
	v := wire.Job{ID: j.id, NewJob: j.asNew(), Seen: j.seen, Paused: j.paused, CreatedAt: j.createdAt}
	v.NameA, v.NameB = s.named(j.a, j.b)
	last, err := scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE job = ? ORDER BY n DESC LIMIT 1", j.n))
	if errors.Is(err, sql.ErrNoRows) {
		v.Needs = s.needs(v, "", false)
		return v, nil
	}
	if err != nil {
		return v, err
	}
	if last, err = s.withParts(tx, last); err != nil {
		return v, err
	}
	v.LastRun = new(s.viewRun(last, j.id))
	// The last one and not the latest: that can be from a time in which the clock was wrong. And a job can have had many thousand runs.
	var complete sql.NullInt64
	err = tx.QueryRow("SELECT ended_at FROM runs WHERE job = ? AND stage = 'ended' AND result IN ('done', 'needs_you') ORDER BY n DESC LIMIT 1", j.n).Scan(&complete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	v.LastComplete = unpackMoment(complete)
	// A run that somebody has cancelled, and a plan that gave way to the next one, say nothing new about what is open.
	var result wire.RunResult
	var isEmpty bool
	err = tx.QueryRow("SELECT result, coalesce(numbers ->> '$.needs_you', 0), coalesce(numbers ->> '$.empty', 0) FROM runs WHERE job = ? AND stage = 'ended' AND result <> 'cancelled' ORDER BY n DESC LIMIT 1", j.n).Scan(&result, &v.NeedsYou, &isEmpty)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	v.Needs = s.needs(v, result, isEmpty)
	return v, nil
}

// The answers of wire.Job.Needs, in their order.
const (
	needsWaits   = "waits"
	needsStopped = "stopped"
	needsNotSeen = "not_seen"
	needsLate    = "late"
	needsEmpty   = "empty"
	needsEntries = "entries"
)

// asksSomebody are the errors that no time heals: the password, a code, the key or the certificate of a server, and the store.
var asksSomebody = []wire.Code{wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeTrustRequired, wire.CodeCodeRequired, wire.CodeSetupRequired,
	wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreUninitialised, wire.CodeStoreDamaged}

// needs says why a job needs somebody, see section 7 of the design. result is that of the last run that nobody has cancelled, and isEmpty
// whether that has found an empty original.
func (s *Service) needs(j wire.Job, result wire.RunResult, isEmpty bool) string {
	const day = 24 * time.Hour
	now := s.Now()
	if r := j.LastRun; r != nil && r.State != wire.RunEnded && r.WaitsSince != nil && !isPaused(r.Reason) {
		if r.Reason != nil && slices.Contains(asksSomebody, r.Reason.Code) || now.Sub(*r.WaitsSince) > day {
			return needsWaits
		}
	}
	switch hasSchedule := j.Schedule != nil && !j.Paused; {
	case result == wire.ResultStopped:
		return needsStopped
	case hasSchedule && !j.Seen:
		return needsNotSeen
	case hasSchedule:
		complete := j.CreatedAt
		if j.LastComplete != nil {
			complete = *j.LastComplete
		}
		if now.Sub(complete) > max(3*period(*j.Schedule), 2*day) {
			return needsLate
		}
	}
	switch {
	case isEmpty:
		return needsEmpty
	case j.NeedsYou > 0:
		return needsEntries
	}
	return ""
}

// period is how long a schedule leaves a job alone at most. A job that follows changes has a full look once a day.
func period(c wire.Schedule) time.Duration {
	const day = 24 * time.Hour
	switch {
	case c.Every > 0:
		return time.Duration(c.Every) * time.Minute
	case len(c.At) > 0 && len(c.Days) > 0:
		return 7 * day / time.Duration(len(c.Days))
	}
	return day
}

// viewRun is a run as clients see it.
func (s *Service) viewRun(r run, job string) wire.Run {
	v := wire.Run{ID: r.id, Job: job, By: r.by, Mode: r.jobAs.Mode, Look: r.numbers.Look, Groups: r.numbers.Groups, Bytes: r.numbers.Bytes, Steps: r.numbers.Steps, RoomA: r.numbers.RoomA, RoomB: r.numbers.RoomB,
		Notes: r.notes, StartedAt: r.startedAt, EndedAt: r.endedAt}
	for _, b := range r.brakes {
		v.Brakes = append(v.Brakes, b.Brake)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch isAtWork := s.active[r.n] != nil; {
	case r.stage == stageEnded:
		v.State, v.Result, v.Reason = wire.RunEnded, r.result, r.reason
		return v
	case r.stage == stageReady:
		v.State, v.Seen = wire.RunReady, seenOf(r)
		return v
	case r.paused && !isAtWork: // before that, something of it can still be at work at a server
		v.State, v.WaitsSince = wire.RunPaused, r.waitsSince
		return v
	case r.stage == stageWorking, r.stage == stageClosing:
		v.State, v.Unanswered = wire.RunWorking, r.unanswered
	default:
		v.State = wire.RunLooking
	}
	v.Pausing = r.paused
	if at, isKnown := s.at[r.n]; isKnown {
		v.Look.Now, v.Look.NowNames, v.Look.NowSince = at.folder, at.names, new(at.since.UTC())
	}
	if w := s.waiting[r.n]; w != nil {
		v.Reason, v.WaitsSince = w.calls[0].reason, new(w.since.UTC())
	} else if r.paused || r.result != "" {
		v.Reason = &wire.ErrorPayload{Code: wire.CodeInUse, Message: "This stops as soon as a server has answered what it was asked for."}
		if r.result != "" {
			v.WaitsSince = r.waitsSince
		}
	}
	return v
}

// seenOf stands for exactly the plan that a run has now: each choice makes another one of it, and so does what was read.
func seenOf(r run) string { return fmt.Sprintf("%s.%d", r.id, r.choices) }

// change runs the transaction of a request. Requests come one after the other, so that each of them can wait for the loop.
func (s *Service) change(ctx context.Context, f func(tx *sql.Tx) error) error {
	s.asking.Lock()
	defer s.asking.Unlock()
	return queue.NoRoom(s.DB.Write(ctx, f))
}

// Add makes a job. Without a name, it is the comparison of the same two sides again if there is one, with the new options.
func (s *Service) Add(ctx context.Context, n wire.NewJob) (wire.Job, error) {
	return s.add(ctx, n, false)
}

// AddUnseen is Add for a run without a person, which comes next. Where Compare would refuse that, this is refused already, with the same error: otherwise the
// comparison would have other options by then, and lack what somebody has said there.
func (s *Service) AddUnseen(ctx context.Context, n wire.NewJob) (wire.Job, error) {
	return s.add(ctx, n, true)
}

func (s *Service) add(ctx context.Context, n wire.NewJob, unseen bool) (wire.Job, error) {
	if err := s.mayBe(ctx, n); err != nil {
		return wire.Job{}, err
	}
	// If the server is away, the look says so. Only a certain no is one.
	if facts, err := s.factsOf(ctx, n.B); err == nil && !facts.Writes {
		_, b := s.named(n.A, n.B)
		return wire.Job{}, notWritten(facts, "in “"+b+"”").WithField("b")
	}
	j := job{name: n.Name, a: n.A, b: n.B, asked: askedIn(n), createdAt: s.Now()}
	err := s.change(ctx, func(tx *sql.Tx) error {
		if n.Name != "" {
			if err := isFree(tx, n.Name, 0); err != nil {
				return err
			}
			return insertJob(tx, &j)
		}
		old, err := findJob(tx, "name = '' AND a_connection = ? AND a_path = ? AND b_connection = ? AND b_path = ? ORDER BY n DESC LIMIT 1", n.A.Connection, n.A.Path, n.B.Connection, n.B.Path)
		if wire.CodeOf(err) == wire.CodeNotFound {
			return insertJob(tx, &j)
		}
		if err != nil {
			return err
		}
		switch r, isOpen, isAtWork, err := s.openRun(tx, old); { // as in Compare, which comes next
		case err != nil:
			return err
		case isAtWork, isOpen && r.stage == stageWorking:
			return s.errAtWork(r, old)
		case isOpen && unseen && s.isDecided(r):
			return s.errDecided(r, old)
		}
		j.id = old.id
		return s.giveOptions(tx, old, j.asked, "")
	})
	if err != nil {
		return wire.Job{}, err
	}
	s.newsOfJob(j.id)
	return s.Job(ctx, j.id)
}

// isFree returns exists if another job has a name.
func isFree(tx *sql.Tx, name string, except int64) error {
	isTaken, err := isThere(tx, "SELECT 1 FROM jobs WHERE name_key = ? AND n <> ?", names.Key(name, true), except)
	if err == nil && isTaken {
		return wire.Errorf(wire.CodeExists, "there is already a job with the name “%s”", name).WithField("name")
	}
	return err
}

// giveOptions writes what somebody has said about a job. An open run keeps what it was begun with, so a plan stays what it was.
func (s *Service) giveOptions(tx *sql.Tx, j job, now asked, name string) error {
	if r, _, isAtWork, err := s.openRun(tx, j); err != nil || isAtWork {
		return cmp.Or(err, s.errAtWork(r, j))
	}
	_, err := tx.Exec("UPDATE jobs SET name = ?, name_key = ?, mode = ?, options = ?, seen = ? WHERE n = ?",
		name, names.Key(name, true), now.Mode, pack(now), j.seen && !doesMore(j.asked, now), j.n)
	return err
}

// doesMore reports whether a run could do something with the new options that it could not do before. Then somebody has to begin the first one.
func doesMore(then, now asked) bool {
	limit := func(a asked) int64 {
		if a.MayDelete == nil {
			return 0
		}
		return *a.MayDelete
	}
	switch {
	case then.Mode != now.Mode, now.WithSystemFiles && !then.WithSystemFiles, now.KeepBoth && !then.KeepBoth:
		return true
	case slices.ContainsFunc(then.LeaveOut, func(line string) bool { return !slices.Contains(now.LeaveOut, line) }):
		return true
	case (then.MayDelete == nil) != (now.MayDelete == nil), limit(now) > limit(then): // nobody can say which of the usual numbers is smaller
		return true
	case now.Keep == nil:
		return false
	}
	return then.Keep == nil || now.Keep.Days < then.Keep.Days || now.Keep.Versions < then.Keep.Versions
}

// Change is in_use while a run works.
func (s *Service) Change(ctx context.Context, id string, c wire.JobChange) (wire.Job, error) {
	err := s.change(ctx, func(tx *sql.Tx) error {
		j, err := findJob(tx, "id = ?", id)
		if err != nil {
			return err
		}
		n := j.asNew()
		patch(&n.Name, c.Name)
		patch(&n.Mode, c.Mode)
		patch(&n.LeaveOut, c.LeaveOut)
		patch(&n.WithSystemFiles, c.WithSystemFiles)
		patch(&n.KeepBoth, c.KeepBoth)
		patch(&n.MayDelete, c.MayDelete)
		patch(&n.Schedule, c.Schedule)
		patch(&n.Keep, c.Keep)
		if err := refuse(n); err != nil {
			return err
		}
		if n.Name == "" && j.name != "" { // it would go after a week, with its memory
			return wire.Errorf(wire.CodeBadRequest, "a job needs a name").WithField("name")
		}
		if n.Name != "" {
			if err := isFree(tx, n.Name, j.n); err != nil {
				return err
			}
		}
		if now := askedIn(n); n.Name != j.name || !reflect.DeepEqual(now, j.asked) {
			return s.giveOptions(tx, j, now, n.Name)
		}
		return nil
	})
	if err != nil {
		return wire.Job{}, err
	}
	s.newsOfJob(id)
	return s.Job(ctx, id)
}

func patch[T any](field *T, with wire.Patch[T]) {
	if with.IsSet {
		*field = with.Value
	}
}

// Remove takes away a job with its memory and its runs. What it has put into the trash stays there. in_use while a run works, and if one was paused in the
// middle of its work: somebody has to end that first, see Cancel.
func (s *Service) Remove(ctx context.Context, id string) error {
	j, err := s.quietJob(ctx, id)
	if err != nil {
		return err
	}
	err = s.change(ctx, func(tx *sql.Tx) error {
		r, isOpen, isAtWork, err := s.openRun(tx, j)
		switch {
		case err != nil:
			return err
		case isAtWork, isOpen && r.stage == stageWorking: // paused, and its report says what is missing at the target, see Compare
			return s.errAtWork(r, j)
		case isOpen:
			if err := s.endRun(tx, r, wire.ResultCancelled, nil); err != nil {
				return err
			}
		}
		// The rows of its runs go afterwards, see sweep: there can be a million of them.
		for _, statement := range []string{"DELETE FROM memory WHERE job = ?", "DELETE FROM jobs WHERE n = ?"} {
			if _, err := tx.Exec(statement, j.n); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.newsOfJob(id)
	pokes(s.wake)
	return nil
}

// quietJob returns a job once nothing of a run that has ended can write anything down any more.
func (s *Service) quietJob(ctx context.Context, id string) (j job, err error) {
	err = s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		j, err = findJob(tx, "id = ?", id)
		return err
	})
	if err == nil {
		err = s.lastIsQuiet(ctx, j)
	}
	return j, err
}

// SetPaused is about the schedule.
func (s *Service) SetPaused(ctx context.Context, id string, paused bool) (wire.Job, error) {
	err := s.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE jobs SET paused = ? WHERE id = ?", paused, id)
		return err
	})
	if err != nil {
		return wire.Job{}, err
	}
	s.newsOfJob(id)
	return s.Job(ctx, id)
}

// Ask forgets that somebody has left something as it is, see wire.AskAgain.
func (s *Service) Ask(ctx context.Context, id string, paths []string) error {
	err := s.change(ctx, func(tx *sql.Tx) error {
		j, err := findJob(tx, "id = ?", id)
		if err == nil {
			err = s.do.forgetLeft(tx, j.n, paths)
		}
		return err
	})
	if err == nil {
		s.newsOfJob(id)
	}
	return err
}

// Compare begins a run. unseen: it is one without a person. in_use with details.run if one is at work. A plan that waits is replaced, but not by a run without
// a person if somebody has decided something in it since yesterday: that is needs_answer with details.run.
func (s *Service) Compare(ctx context.Context, job string, unseen bool) (wire.Run, error) {
	j, err := s.quietJob(ctx, job)
	if err != nil {
		return wire.Run{}, err
	}
	if err := s.mayStillBe(ctx, j); err != nil {
		return wire.Run{}, err
	}
	by := wire.ByPerson
	if unseen {
		by = wire.ByScript
	}
	var begun, before run
	err = s.change(ctx, func(tx *sql.Tx) (err error) {
		if j, err = findJob(tx, "id = ?", job); err != nil { // with what somebody has changed meanwhile
			return err
		}
		var isOpen, isAtWork bool
		before, isOpen, isAtWork, err = s.openRun(tx, j)
		switch {
		case err != nil:
			return err
		case isAtWork, isOpen && before.stage == stageWorking: // paused, and what it has done is not in the memory yet
			return s.errAtWork(before, j)
		case isOpen && unseen && s.isDecided(before):
			return s.errDecided(before, j)
		case isOpen:
			if err := s.endRun(tx, before, wire.ResultCancelled, nil); err != nil {
				return err
			}
		}
		begun, err = insertRun(tx, j, by, s.Now())
		return err
	})
	if err != nil {
		return wire.Run{}, err
	}
	if before.n != 0 {
		s.news(before.n)
	}
	s.goOn(begun.n)
	s.news(begun.n)
	s.newsOfJob(j.id)
	return s.Run(ctx, begun.id)
}

// isDecided reports whether somebody has decided something since yesterday in a plan that waits. A clock that was wrong when they did must not keep the plan for
// a year.
func (s *Service) isDecided(r run) bool {
	return r.choices > 0 && s.Now().Sub(r.touchedAt).Abs() < chosenStays
}

func (s *Service) errDecided(r run, j job) error {
	err := wire.Errorf(wire.CodeNeedsAnswer, "somebody has decided something in a plan of “%s” that waits, and has not begun it yet. Begin it, or end it", s.called(j))
	err.Details = &wire.Details{Run: r.id}
	return err
}

// after reads the cursor of a page: the number of the last row of the page before.
func after(cursor string) (n int64, err error) {
	if cursor == "" {
		return 0, nil
	}
	if n, err = strconv.ParseInt(cursor, 10, 64); err != nil || n <= 0 {
		return 0, errCursor()
	}
	return n, nil
}

func errCursor() error {
	return wire.Errorf(wire.CodeBadRequest, "this cursor is not from an earlier page").WithField("cursor")
}

// Runs returns one page of the runs of a job, or of all, the newest first.
func (s *Service) Runs(ctx context.Context, job, cursor string) (page wire.Runs, err error) {
	before, err := after(cursor)
	if err != nil {
		return page, err
	}
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		page = wire.Runs{Runs: []wire.Run{}}
		which, args := "job IN (SELECT n FROM jobs)", []any{}
		if job != "" {
			j, err := findJob(tx, "id = ?", job)
			if err != nil {
				return err
			}
			which, args, page.OlderGone = "job = ?", []any{j.n}, j.runsGone > 0
		} else if page.OlderGone, err = isThere(tx, "SELECT 1 FROM jobs WHERE runs_gone > 0"); err != nil {
			return err
		}
		if before > 0 {
			which, args = which+" AND n < ?", append(args, before)
		}
		all, err := list(tx, scanRun, "SELECT "+runColumns+" FROM runs WHERE "+which+" ORDER BY n DESC LIMIT ?", append(args, runsPage+1)...)
		if err != nil {
			return err
		}
		if len(all) > runsPage {
			all = all[:runsPage]
			page.Next = new(strconv.FormatInt(all[runsPage-1].n, 10))
		}
		ids := map[int64]string{}
		for _, r := range all {
			if ids[r.job] == "" {
				j, err := findJob(tx, "n = ?", r.job)
				if err != nil {
					return err
				}
				ids[r.job] = j.id
			}
			if r, err = s.withParts(tx, r); err != nil {
				return err
			}
			page.Runs = append(page.Runs, s.viewRun(r, ids[r.job]))
		}
		return nil
	})
	return page, err
}

// Run returns one run.
func (s *Service) Run(ctx context.Context, id string) (wire.Run, error) {
	return s.oneRun(ctx, "id = ?", id)
}

func (s *Service) oneRun(ctx context.Context, where string, args ...any) (v wire.Run, err error) {
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		r, j, err := findRun(tx, where, args...)
		if err == nil {
			r, err = s.withParts(tx, r)
		}
		if err == nil {
			v = s.viewRun(r, j.id)
		}
		return err
	})
	return v, err
}

// Filter chooses entries of a run. What is empty says nothing.
type Filter struct{ Group, To, Folder, State, Cursor string }

// rowIn is a row of entries with the folder that it is in.
type rowIn struct {
	entry
	in folder
}

// where makes the condition of a filter for entries, which the query calls e. What is in the folder can be at any depth.
func (f Filter) where(tx *sql.Tx, r run, j job) (which string, args []any, err error) {
	which, args = "e.run = ?", []any{r.n}
	if r.stage != stageLooking && r.stage != stageSettling {
		which += " AND e.grp <> ''" // no plan shows it; before, nobody has decided yet
	}
	if f.Group != "" {
		which, args = which+" AND e.grp = ?", append(args, f.Group)
	}
	if f.To != "" {
		which, args = which+" AND e.side = ?", append(args, f.To)
	}
	switch {
	case f.State == "":
	case r.stage != stageEnded:
		which, args = which+" AND e.state = ?", append(args, f.State)
	case f.State == entryLeft:
		which += " AND e.state IN ('open', 'given', 'left')" // see viewEntry
	case f.State == entryOpen, f.State == entryGiven:
		which += " AND 0"
	default:
		which, args = which+" AND e.state = ?", append(args, f.State)
	}
	if f.Folder != "" {
		key, isKnown, err := folderKey(tx, r, j, f.Folder)
		if err != nil {
			return "", nil, err
		}
		if !isKnown {
			return which + " AND 0", args, nil
		}
		in, values := inFolder(r.n, key)
		which, args = which+" AND "+in, append(args, values...)
	}
	return which, args, nil
}

// inFolder is the condition for entries in a folder of a run, at any depth. key is that of its path. It needs no condition for the run itself: with one,
// SQLite goes through the whole plan, for each folder again.
func inFolder(run int64, key string) (which string, args []any) {
	return "e.folder IN (SELECT n FROM folders WHERE run = ? AND " + below("path") + ")", append([]any{run}, belowArgs(key)...)
}

// folderKey returns the key of a folder of a run whose path is as one of the two sides writes it.
func folderKey(tx *sql.Tx, r run, j job, path string) (key string, isKnown bool, err error) {
	err = tx.QueryRow("SELECT path FROM folders WHERE run = ? AND (a_path = ? OR b_path = ?) LIMIT 1", r.n, belowRoot(j.a.Path, path), belowRoot(j.b.Path, path)).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return key, err == nil, err
}

// Entries returns one page of what a plan has, by path: folder by folder, and in each one by name.
func (s *Service) Entries(ctx context.Context, id string, f Filter) (page wire.RunEntries, err error) {
	last, err := after(f.Cursor)
	if err != nil {
		return page, err
	}
	var r run
	err = s.DB.Read(ctx, func(tx *sql.Tx) error {
		page = wire.RunEntries{Entries: []wire.RunEntry{}}
		var j job
		var err error
		if r, j, err = findRun(tx, "id = ?", id); err != nil {
			return err
		}
		// The condition for the folder is about f and not about e, or SQLite goes through the whole group for each folder.
		within, values := "", []any{}
		if f.Folder != "" {
			key, isKnown, err := folderKey(tx, r, j, f.Folder)
			if err != nil || !isKnown {
				return err
			}
			within, values, f.Folder = " AND "+below("f.path"), belowArgs(key), ""
		}
		which, args, err := f.where(tx, r, j)
		if err != nil {
			return err
		}
		// The folders are read in the order of their paths, and the rows of each one in that of their names, so nothing is sorted.
		query := "SELECT f.n, e.n FROM folders f CROSS JOIN entries e ON e.folder = f.n WHERE f.run = ?" + within + " AND " + which
		args = slices.Concat([]any{r.n}, values, args)
		if last > 0 {
			var path, key string
			err := tx.QueryRow("SELECT f.path, e.key FROM entries e JOIN folders f ON f.n = e.folder WHERE e.n = ? AND e.run = ?", last, r.n).Scan(&path, &key)
			if errors.Is(err, sql.ErrNoRows) {
				return errCursor()
			}
			if err != nil {
				return err
			}
			query += " AND f.path >= ? AND (f.path > ? OR e.key > ? OR e.key = ? AND e.n > ?)"
			args = append(args, path, path, key, key, last)
		}
		found, err := list(tx, func(row scanner) (at [2]int64, err error) {
			err = row.Scan(&at[0], &at[1])
			return at, err
		}, query+" ORDER BY f.path, e.key, e.n LIMIT ?", append(args, entriesPage+1)...)
		if err != nil {
			return err
		}
		if len(found) > entriesPage {
			found = found[:entriesPage]
			page.Next = new(strconv.FormatInt(found[entriesPage-1][1], 10))
		}
		in := map[int64]folder{}
		for _, at := range found {
			if _, isKnown := in[at[0]]; !isKnown {
				if in[at[0]], err = scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", at[0])); err != nil {
					return err
				}
			}
			e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", at[1]))
			if err != nil {
				return err
			}
			v, err := s.viewEntry(tx, r, j, rowIn{e, in[at[0]]})
			if err != nil {
				return err
			}
			page.Entries = append(page.Entries, v)
		}
		return nil
	})
	if err == nil {
		s.touch(r)
	}
	return page, err
}

// touch notes that somebody looks at a plan. Without that it goes after a week.
func (s *Service) touch(r run) {
	if now := s.Now(); r.stage == stageReady && now.Sub(r.touchedAt).Abs() > touchPause {
		s.logs("cannot write down that somebody looks at a plan", s.writeRun("UPDATE runs SET touched_at = ? WHERE n = ?", now.UnixMilli(), r.n))
	}
}

// pathOf is where an entry is, relative to the sides, as A writes it if A has it.
func (e rowIn) pathOf(j job) string {
	for _, side := range []compare.Side{compare.A, compare.B} {
		if found := e.on(side); found.Entry != nil {
			return fromRoot(j.side(side).Path, string(found.Entry.Path))
		}
	}
	name := strings.TrimPrefix(e.key, "\x00") // see compare.Pairs
	if e.line != nil {
		name = nameOf(*e.line)
	}
	return belowRoot(e.in.pathOf(j), name)
}

// keyOf is that of the path of an entry, as in folders.path.
func (e rowIn) keyOf() string { return belowRoot(e.in.path, e.key) }

func (s *Service) viewEntry(tx *sql.Tx, r run, j job, e rowIn) (wire.RunEntry, error) {
	v := wire.RunEntry{ID: "e_" + strconv.FormatInt(e.n, 10), Path: e.pathOf(j), Kind: e.kind, Group: string(e.group), Step: shownStep(e.step), To: string(e.to), A: sideOf(e.a), B: sideOf(e.b),
		Choices: make([]string, 0, len(e.choices)), Choice: shownChoice(e.choice), State: e.state}
	for _, c := range e.choices {
		v.Choices = append(v.Choices, shownChoice(c))
	}
	if r.stage == stageEnded && (e.state == entryOpen || e.state == entryGiven) {
		v.State = entryLeft // nobody does anything with it any more
	}
	if e.result != nil {
		v.Error = e.result.Error
		if !e.result.IsUnclear { // the error says where it can be, and nobody may be told that it is there
			v.Trash = e.result.Trash
		}
	}
	if v.Error == nil && e.group == compare.GroupLeft {
		v.Error = &wire.ErrorPayload{Code: wire.CodeNotCopied, Message: s.whyLeft(j, e)}
	}
	if why := cmp.Or(e.a.Why, e.b.Why); v.Error == nil && e.whole == stopped && e.step == compare.StepNone && why != "" { // nobody else would say why the choice does nothing
		v.Error = &wire.ErrorPayload{Code: wire.CodeNotCopied, Message: why}
	}
	if e.other != 0 {
		old, err := rowsIn(tx, "e.n = ?", e.other)
		if err != nil {
			return v, err
		}
		if len(old) > 0 { // clean keeps it, and without it only this name is missing
			v.From = old[0].pathOf(j)
		}
	}
	if e.whole == 0 && e.hasFolder() && (e.step == compare.StepDelete || e.group == compare.GroupKind) {
		along := "along_b"
		if e.to == compare.A {
			along = "along_a"
		}
		err := tx.QueryRow("SELECT coalesce(sum("+along+"), 0) FROM folders WHERE run = ? AND "+below("path"), append([]any{r.n}, belowArgs(e.keyOf())...)...).Scan(&v.Along)
		if err != nil {
			return v, err
		}
		which, args := inFolder(r.n, e.keyOf())
		err = tx.QueryRow("SELECT count(*), coalesce(sum(e.size), 0) FROM entries e WHERE e.whole = ? AND e.kind <> 'folder' AND "+which, append([]any{e.n}, args...)...).Scan(&v.Files, &v.Bytes)
		if err != nil {
			return v, err
		}
	}
	return v, nil
}

func sideOf(f compare.Found) *wire.EntrySide {
	if f.Entry == nil {
		return nil
	}
	e := f.Entry.Entry()
	return &wire.EntrySide{Path: e.Path, Kind: e.Kind, Size: e.Size, MTime: e.MTime}
}

// whyLeft says why nothing can happen with an entry.
func (s *Service) whyLeft(j job, e rowIn) string {
	if why := cmp.Or(e.a.Why, e.b.Why); why != "" {
		return why
	}
	for _, side := range []compare.Side{compare.A, compare.B} {
		if e.on(side).State == compare.Absent {
			return fmt.Sprintf("“%s” does not show it, and cannot prove that it is gone there", s.name(j, side))
		}
	}
	return "nobody can say whether the two sides have the same"
}

// Choose says what happens with some entries of a plan that waits, and settles the folders around them again.
func (s *Service) Choose(ctx context.Context, id string, c wire.Choose) (wire.Run, error) {
	choice, isOne := choiceOf(c.Choice)
	switch {
	case !isOne:
		return wire.Run{}, wire.Errorf(wire.CodeBadRequest, "there is no choice %q", c.Choice).WithField("choice")
	case choice == compare.ChoiceNewer: // it gives each entry another choice, and only a conflict has it
		return wire.Run{}, wire.Errorf(wire.CodeBadRequest, "the newer one of each can only be used if changes go in both directions, and that is not possible yet").WithField("choice")
	}
	s.asking.Lock()
	defer s.asking.Unlock()
	r, err := s.runNow(ctx, id)
	if err != nil {
		return wire.Run{}, err
	}
	if r.stage == stageReading { // what it reads begins anew afterwards, if somebody still wants to know it
		release, err := s.hold(ctx, r.n)
		if err != nil {
			return wire.Run{}, err
		}
		defer release()
	}
	var job string
	err = queue.NoRoom(s.DB.Write(ctx, func(tx *sql.Tx) error {
		now, j, err := findRun(tx, "id = ?", id)
		if err != nil {
			return err
		}
		if now.stage != stageReady && now.stage != stageReading {
			return s.errNoPlan(now, j)
		}
		job = j.id
		changed, left, err := s.writeChoice(tx, now, j, c, choice)
		if err != nil {
			return err
		}
		if len(changed) > mostApart {
			changed = []int64{0}
		} else if changed, err = lowest(tx, changed); err != nil {
			return err
		}
		for _, folder := range changed {
			if err := s.do.resettle(tx, r.n, folder); err != nil {
				return err
			}
		}
		if err := checkLeftOut(tx, r.n, left); err != nil {
			return err
		}
		stage := stageReady // and not paused any more, if somebody has done that while the files were read
		if choice == compare.ChoiceRead {
			stage = stageReading
		} else if now.stage == stageReading {
			isWanted, err := isThere(tx, "SELECT 1 FROM entries WHERE run = ? AND state = 'open' AND choice = 'read'", r.n)
			if err != nil {
				return err
			}
			if isWanted {
				stage = stageReading
			}
		}
		if _, err := tx.Exec("UPDATE runs SET choices = choices + 1, touched_at = ? WHERE n = ?", s.Now().UnixMilli(), r.n); err != nil {
			return err
		}
		return s.goesTo(tx, r.n, stage)
	}))
	if err != nil {
		return wire.Run{}, err
	}
	if choice == compare.ChoiceRead && r.stage == stageReady {
		s.goOn(r.n)
	}
	s.news(r.n)
	s.newsOfJob(job)
	return s.Run(ctx, id)
}

func (s *Service) runNow(ctx context.Context, id string) (r run, err error) {
	err = s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		r, _, err = findRun(tx, "id = ?", id)
		return err
	})
	return r, err
}

// hold takes a run away from the loop, until release.
func (s *Service) hold(ctx context.Context, n int64) (release func(), err error) {
	s.mu.Lock()
	s.held = n
	if d := s.active[n]; d != nil {
		d.cancel()
	}
	s.mu.Unlock()
	release = func() {
		s.mu.Lock()
		s.held = 0
		s.mu.Unlock()
		s.goOn(n)
	}
	if !s.untilQuiet(ctx, n) {
		release()
		return nil, wire.Errorf(wire.CodeInUse, "the files of this plan are being read, and a server does not answer; try again in a moment")
	}
	return release, nil
}

// errNoPlan says why nobody can say anything about the plan of a run.
func (s *Service) errNoPlan(r run, j job) error {
	switch r.stage {
	case stageLooking, stageSettling, stageReading:
		return wire.Errorf(wire.CodeChanged, "the comparison has not ended yet, so there is no plan to begin or to change")
	case stageEnded:
		return wire.Errorf(wire.CodeChanged, "this comparison has ended; compare again")
	}
	return s.errAtWork(r, j)
}

// writeChoice gives entries a choice, and returns the numbers of the folders in which it has changed one, and the keys of the folders that were left out.
// What is in such a folder is left out with it, which is for resettle.
func (s *Service) writeChoice(tx *sql.Tx, r run, j job, c wire.Choose, choice compare.Choice) (folders []int64, left []string, err error) {
	chosen, args, err := s.chosenRows(tx, r, j, c, choice)
	if err != nil {
		return nil, nil, err
	}
	chosen += " AND e.state = 'open' AND instr(e.choices, ?) > 0"
	args = append(args, pack(choice))
	if err := s.writeNever(tx, j, choice, chosen, args); err != nil {
		return nil, nil, err
	}
	isOut := choice == compare.ChoiceLeave || choice == compare.ChoiceNever
	if isOut {
		around, err := rowsIn(tx, chosen+" AND (e.kind = 'folder' OR e.grp IN ('kind', 'conflict'))", args...)
		if err != nil {
			return nil, nil, err
		}
		for _, e := range around {
			if e.hasFolder() {
				left = append(left, e.keyOf())
			}
		}
	}
	set, values := "choice = ?", []any{choice}
	if isOut { // nothing else says of a row without a step that this is new, and what is in a folder has to be left out with it, see isNotSettled
		set += ", whole = CASE step WHEN 'none' THEN -1 ELSE whole END"
	}
	changed, err := list(tx, scanOne[int64], "UPDATE entries AS e SET "+set+" WHERE "+chosen+" RETURNING folder", append(values, args...)...)
	if err != nil {
		return nil, nil, err
	}
	if len(changed) == 0 {
		return nil, nil, wire.Errorf(wire.CodeBadRequest, "nothing of this can be answered with %q", c.Choice).WithField("choice")
	}
	slices.Sort(changed)
	folders = slices.Compact(changed)
	if !isOut && choice != compare.ChoiceNothing {
		err = refuseLeftOut(tx, folders)
	}
	return folders, left, err
}

// checkLeftOut makes sure that nothing happens in the folders that somebody has just left out. The page shows one box for such a folder, so nobody would
// notice it.
func checkLeftOut(tx *sql.Tx, run int64, left []string) error {
	slices.SortFunc(left, func(a, b string) int { return strings.Compare(a+"/", b+"/") }) // what is in a folder comes right after it
	last := ""
	for _, key := range left {
		if last != "" && strings.HasPrefix(key, last+"/") {
			continue
		}
		last = key
		in, args := inFolder(run, key)
		goesOn, err := isThere(tx, `SELECT 1 FROM entries e WHERE e.state = 'open' AND instr(e.choices, '"leave"') > 0 AND e.choice NOT IN ('leave', 'never') AND `+in, args...)
		if err != nil {
			return err
		}
		if goesOn {
			return fmt.Errorf("the folder %q is left out, and something in it is not", key)
		}
	}
	return nil
}

// refuseLeftOut is for something that somebody takes in although the folder around it has the choice never. It would be copied now, and the rules of the
// job would leave it out in every later run.
func refuseLeftOut(tx *sql.Tx, folders []int64) error {
	isKnown := map[int64]bool{}
	for _, n := range folders {
		for n != 0 && !isKnown[n] {
			isKnown[n] = true
			var above int64
			var path, shown string
			if err := tx.QueryRow("SELECT above, path, coalesce(a_path, b_path, path) FROM folders WHERE n = ?", n).Scan(&above, &path, &shown); err != nil {
				return err
			}
			key, name := path[strings.LastIndexByte(path, '/')+1:], shown[strings.LastIndexByte(shown, '/')+1:]
			if isOut, err := isThere(tx, "SELECT 1 FROM entries WHERE folder = ? AND key = ? AND state = 'open' AND choice = 'never'", above, key); err != nil || isOut {
				return cmp.Or(err, error(wire.Errorf(wire.CodeBadRequest, "the folder “%s” is left out for good, so nothing in it can be taken in by itself; take in the folder first", name).WithField("choice")))
			}
			n = above
		}
	}
	return nil
}

// chosenRows returns the condition for the entries that somebody means. Each one that has an id has to have the choice, and of a group those that have it.
func (s *Service) chosenRows(tx *sql.Tx, r run, j job, c wire.Choose, choice compare.Choice) (which string, args []any, err error) {
	if c.IDs == nil {
		if c.Folder != "" {
			if _, isKnown, err := folderKey(tx, r, j, c.Folder); err != nil || !isKnown {
				return "", nil, cmp.Or(err, error(wire.Errorf(wire.CodeBadRequest, "this plan has no folder %q", c.Folder).WithField("folder")))
			}
		}
		return Filter{Group: c.Group, To: c.To, Folder: c.Folder}.where(tx, r, j)
	}
	numbers := make([]int64, 0, len(c.IDs))
	for _, id := range c.IDs {
		digits, isOurs := strings.CutPrefix(id, "e_")
		n, err := strconv.ParseInt(digits, 10, 64)
		if err != nil || !isOurs {
			return "", nil, wire.Errorf(wire.CodeBadRequest, "this plan has no entry %q", id).WithField("ids")
		}
		e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ? AND run = ?", n, r.n))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return "", nil, wire.Errorf(wire.CodeBadRequest, "this plan has no entry %q", id).WithField("ids")
		case err != nil:
			return "", nil, err
		case e.state != entryOpen || !slices.Contains(e.choices, choice):
			in, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", e.folder))
			if err != nil {
				return "", nil, err
			}
			return "", nil, wire.Errorf(wire.CodeBadRequest, "%q cannot be answered with %q", rowIn{e, in}.pathOf(j), c.Choice).WithField("choice")
		}
		numbers = append(numbers, n)
	}
	return "e.n IN (SELECT value FROM json_each(?))", []any{pack(numbers)}, nil // each of them is of this run
}

// rowsIn reads entries with their folders. The condition calls them e.
func rowsIn(tx *sql.Tx, which string, args ...any) ([]rowIn, error) {
	all, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries e WHERE "+which, args...)
	if err != nil {
		return nil, err
	}
	in, rows := map[int64]folder{}, make([]rowIn, len(all))
	for i, e := range all {
		if _, isKnown := in[e.folder]; !isKnown {
			if in[e.folder], err = scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", e.folder)); err != nil {
				return nil, err
			}
		}
		rows[i] = rowIn{e, in[e.folder]}
	}
	return rows, nil
}

// writeNever adds a pattern to the rules of the job for each entry that gets the choice never, and takes away those of the ones that had it. It comes before
// the choice is written.
func (s *Service) writeNever(tx *sql.Tx, j job, choice compare.Choice, chosen string, args []any) error {
	now := j.asked
	now.LeaveOut = slices.Clone(now.LeaveOut)
	if choice == compare.ChoiceNever {
		rows, err := rowsIn(tx, chosen+" LIMIT ?", append(slices.Clone(args), mostNever+1)...)
		if err != nil || len(rows) == 0 {
			return err
		}
		if len(rows) > mostNever {
			return wire.Errorf(wire.CodeBadRequest, "at most %d files and folders can be left out for good at the same time; leave out the folder with them, or write a pattern into the rules of the job", mostNever).WithField("choice")
		}
		lines := make([]string, len(rows))
		for i, e := range rows {
			lines[i] = patternOf(e.pathOf(j))
		}
		for _, line := range lines {
			isIn := func(other string) bool { return line != other && strings.HasPrefix(line, other+"/") }
			if !slices.Contains(now.LeaveOut, line) && !slices.ContainsFunc(lines, isIn) { // what is in a folder goes with it
				now.LeaveOut = append(now.LeaveOut, line)
			}
		}
		if _, err := compare.Patterns(now.LeaveOut, now.WithSystemFiles); err != nil {
			return wire.Errorf(wire.CodeBadRequest, "no pattern can stand for one of these names: %s", textOf(err)).WithField("choice")
		}
	}
	// What is in a folder with that choice has it as well, so there can be many more rows than patterns. A pattern that stays by mistake is worse than
	// one that goes: the file would be copied now, and never again.
	for last := int64(0); choice != compare.ChoiceNever && len(now.LeaveOut) > 0; {
		rows, err := rowsIn(tx, chosen+" AND e.choice = 'never' AND e.n > ? ORDER BY e.n LIMIT 1000", append(slices.Clone(args), last)...)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		last = rows[len(rows)-1].n
		for _, e := range rows {
			line := patternOf(e.pathOf(j))
			now.LeaveOut = slices.DeleteFunc(now.LeaveOut, func(other string) bool { return other == line })
			if e.hasFolder() && choice == compare.ChoiceLeave { // what was left out for good with the folder is now left out as that is, see entry.whole
				in, args := inFolder(e.run, e.keyOf())
				if _, err := tx.Exec("UPDATE entries AS e SET choice = 'leave' WHERE e.choice = 'never' AND e.whole = ? AND "+in, append([]any{e.n}, args...)...); err != nil {
					return err
				}
			}
		}
	}
	if slices.Equal(now.LeaveOut, j.asked.LeaveOut) {
		return nil
	}
	_, err := tx.Exec("UPDATE jobs SET options = ? WHERE n = ?", pack(now), j.n)
	return err
}

// patternOf returns the pattern that stands for exactly one path. A character that no line can have, or no JSON, becomes a "?": that is a little more, and
// what is left out is never deleted.
func patternOf(path string) string {
	var line strings.Builder
	line.WriteByte('/')
	for len(path) > 0 {
		letter, size := utf8.DecodeRuneInString(path)
		switch {
		case letter == utf8.RuneError && size == 1, letter == '\n', letter == '\r':
			line.WriteByte('?')
		case strings.ContainsRune(`*?\`, letter):
			line.WriteByte('\\')
			line.WriteRune(letter)
		default:
			line.WriteRune(letter)
		}
		path = path[size:]
	}
	return line.String()
}

// lowest leaves out the folders that are around another one of them: whoever settles that one again goes up to the root.
func lowest(tx *sql.Tx, folders []int64) ([]int64, error) {
	above, isAround := map[int64]int64{}, map[int64]bool{}
	for _, n := range folders {
		for at := n; at != 0; {
			next, isKnown := above[at]
			if !isKnown {
				if err := tx.QueryRow(aboveOf, at).Scan(&next); err != nil {
					return nil, err
				}
				above[at] = next
			}
			if isAround[next] {
				break
			}
			isAround[next] = true
			at = next
		}
	}
	return slices.DeleteFunc(folders, func(n int64) bool { return isAround[n] }), nil
}

// Start begins the work of a plan. changed: it is not the one of c.Seen any more. needs_answer with details.brakes: a brake has no answer.
func (s *Service) Start(ctx context.Context, id string, c wire.StartRun) (wire.Run, error) {
	var j job
	err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		_, j, err = findRun(tx, "id = ?", id)
		return err
	})
	if err != nil {
		return wire.Run{}, err
	}
	if err := s.mayStillBe(ctx, j); err != nil {
		return wire.Run{}, err
	}
	var r run
	err = s.change(ctx, func(tx *sql.Tx) (err error) {
		if r, j, err = findRun(tx, "id = ?", id); err != nil {
			return err
		}
		switch {
		case r.stage == stageWorking && c.Seen == seenOf(r): // asked twice
			return nil
		case r.stage != stageReady:
			return s.errNoPlan(r, j)
		case c.Seen != seenOf(r):
			return wire.Errorf(wire.CodeChanged, "the plan is not the one that was shown any more; look at it once more")
		}
		held, err := answerBrakes(&r, j.held, c)
		if err != nil {
			return err
		}
		// The job as it is now can do less than the plan, but not more.
		seen := j.seen || r.by == wire.ByPerson && !doesMore(r.jobAs, j.asked)
		if _, err := tx.Exec("UPDATE jobs SET held = ?, seen = ? WHERE n = ?", packList(held), seen, j.n); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE runs SET brakes = ? WHERE n = ?", packList(r.brakes), r.n); err != nil {
			return err
		}
		if len(c.Hold) > 0 {
			if err := s.countsAsHeld(tx, r.n); err != nil {
				return err
			}
		}
		return s.goesTo(tx, r.n, stageWorking)
	})
	if err != nil {
		return wire.Run{}, err
	}
	if r.stage == stageReady {
		s.goOn(r.n)
		s.news(r.n)
		s.newsOfJob(j.id)
	}
	return s.Run(ctx, id)
}

// answerBrakes writes the answers into the brakes of a run, and returns what stays held in the job. An answer to a brake that this plan does not have is
// refused: a script that accepts everything in advance has not looked at anything.
func answerBrakes(r *run, held []wire.Brake, c wire.StartRun) ([]wire.Brake, error) {
	for field, kinds := range map[string][]string{"accept": c.Accept, "hold": c.Hold} {
		for _, kind := range kinds {
			if !slices.ContainsFunc(r.brakes, func(b answered) bool { return b.Kind == kind }) {
				return nil, wire.Errorf(wire.CodeBadRequest, "nothing in this plan waits for the answer to %q", kind).WithField(field)
			}
		}
	}
	var open []wire.Brake
	for i, b := range r.brakes {
		switch {
		case slices.Contains(c.Accept, b.Kind):
			r.brakes[i].Answer = answerAccept
			held = slices.DeleteFunc(slices.Clone(held), func(h wire.Brake) bool { return h.Kind == b.Kind && h.Side == b.Side && h.Folder == b.Folder })
		case slices.Contains(c.Hold, b.Kind) && !isForAll(b.Brake):
			r.brakes[i].Answer = answerHold
		case slices.Contains(c.Hold, b.Kind):
			return nil, wire.Errorf(wire.CodeBadRequest, "%q is about the whole run here, so it can only be accepted", b.Kind).WithField("hold")
		default:
			open = append(open, b.Brake)
		}
	}
	if len(open) > 0 {
		err := wire.Errorf(wire.CodeNeedsAnswer, "something in this plan looks like an accident, and nobody has said yet what to do about it")
		err.Details = &wire.Details{Brakes: open}
		return nil, err
	}
	return held, nil
}

// changeRun changes the row of an open run and has the loop look at it. isDone is false if there was nothing to change. It waits until what was stopped
// has come to its end, if that does not take long.
func (s *Service) changeRun(ctx context.Context, id string, stops bool, f func(tx *sql.Tx, r run) (isChanged bool, err error)) (wire.Run, error) {
	var r run
	var j job
	isChanged := false
	err := s.change(ctx, func(tx *sql.Tx) (err error) {
		if r, j, err = findRun(tx, "id = ?", id); err == nil && r.stage != stageEnded {
			isChanged, err = f(tx, r)
		}
		return err
	})
	if err != nil {
		return wire.Run{}, err
	}
	if isChanged {
		s.goOn(r.n)
		s.news(r.n)
		s.newsOfJob(j.id)
	}
	if stops {
		s.untilQuiet(ctx, r.n)
	}
	return s.Run(ctx, id)
}

// Pause takes the parts of a run back until Resume. It is no error if that has happened already. A plan that waits for a person does nothing, so there
// is nothing to pause, and neither is there at the end.
func (s *Service) Pause(ctx context.Context, id string) (wire.Run, error) {
	return s.changeRun(ctx, id, true, func(tx *sql.Tx, r run) (bool, error) {
		if r.paused || r.stage == stageReady || r.stage == stageClosing {
			return false, nil
		}
		_, err := tx.Exec("UPDATE runs SET paused = 1, reason = NULL, waits_since = ? WHERE n = ?", s.Now().UnixMilli(), r.n)
		return true, err
	})
}

// Resume goes on with the same plan. If it still waits for the end of what it was doing before the pause, it looks at that at once.
func (s *Service) Resume(ctx context.Context, id string) (wire.Run, error) {
	if err := s.Queue.TryAgain(ctx, id); err != nil {
		return wire.Run{}, err
	}
	return s.changeRun(ctx, id, false, func(tx *sql.Tx, r run) (bool, error) {
		if !r.paused {
			return false, nil
		}
		_, err := tx.Exec("UPDATE runs SET paused = 0, waits_since = NULL WHERE n = ?", r.n)
		return true, err
	})
}

// Cancel ends a run. What is done stays done.
func (s *Service) Cancel(ctx context.Context, id string) (wire.Run, error) {
	return s.changeRun(ctx, id, true, func(tx *sql.Tx, r run) (bool, error) {
		if r.stage == stageClosing { // everything is done
			return false, nil
		}
		return true, s.breakOff(tx, r, wire.ResultCancelled, nil)
	})
}

// GiveUp ends a run that was cancelled or stopped, and that waits for a server which never comes back, as a person has said. Each thing of which nobody
// knows what has become of it has failed then. changed: the run still works, so it has to be cancelled first. The mark is written down, so also a crash in
// between changes nothing.
func (s *Service) GiveUp(ctx context.Context, id string) (wire.Run, error) {
	return s.changeRun(ctx, id, true, func(tx *sql.Tx, r run) (bool, error) {
		if r.stage != stageClosing || r.result == "" {
			return false, wire.Errorf(wire.CodeChanged, "this run was not cancelled, so it waits for its work and not only for an answer; cancel it first")
		}
		_, err := tx.Exec("UPDATE runs SET gives_up = 1 WHERE n = ?", r.n)
		return !r.givesUp, err
	})
}

// Uses returns the ids of the jobs and of the open runs that have a side in a connection. The comparisons that nobody has saved are apart: they are in
// nobody's way if the connection is deleted, but if it leads to other files, their memory is wrong, too.
func (s *Service) Uses(ctx context.Context, connection string) (jobs, comparisons, runs []string, err error) {
	err = s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		const isSide = "(a_connection = ?1 OR b_connection = ?1)"
		if jobs, err = list(tx, scanOne[string], "SELECT id FROM jobs WHERE name <> '' AND "+isSide+" ORDER BY name_key", connection); err != nil {
			return err
		}
		if comparisons, err = list(tx, scanOne[string], "SELECT id FROM jobs WHERE name = '' AND "+isSide+" ORDER BY n", connection); err != nil {
			return err
		}
		runs, err = list(tx, scanOne[string], "SELECT id FROM runs WHERE stage <> 'ended' AND job IN (SELECT n FROM jobs WHERE "+isSide+") ORDER BY n", connection)
		return err
	})
	return jobs, comparisons, runs, err
}
