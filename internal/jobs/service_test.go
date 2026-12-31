package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// serviceStage is what a stage of a test does. Without one, it is done at once.
type serviceStage func(ctx context.Context, run int64) error

// servicePlay is a service with the stages of a test, and with a queue that can let a run wait.
type servicePlay struct {
	*begun
	t   *testing.T
	log *serviceLog
	// passesOn is what else resettle does.
	passesOn func(tx *sql.Tx, run int64) error
}

// serviceLog is what several engines in a row have done with one database.
type serviceLog struct {
	mu    sync.Mutex
	calls []string // such as "look 1"
	does  map[string]serviceStage
	reach func(ctx context.Context, waits func(*wire.ErrorPayload), call func(ctx context.Context) error) error
}

func (l *serviceLog) stage(name string) serviceStage {
	return func(ctx context.Context, run int64) error {
		l.mu.Lock()
		l.calls = append(l.calls, fmt.Sprint(name, " ", run))
		does := l.does[name]
		l.mu.Unlock()
		if does == nil {
			return nil
		}
		return does(ctx, run)
	}
}

// set gives a stage something else to do.
func (l *serviceLog) set(name string, does serviceStage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.does[name] = does
}

// took returns what was called since the last time.
func (l *serviceLog) took() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	calls := l.calls
	l.calls = nil
	return strings.Join(calls, ", ")
}

type serviceQueue struct {
	*fakeQueue
	log *serviceLog
}

func (q serviceQueue) Reach(ctx context.Context, at wire.Location, waits func(*wire.ErrorPayload), call func(ctx context.Context) error) error {
	q.log.mu.Lock()
	reach := q.log.reach
	q.log.mu.Unlock()
	if reach == nil {
		return q.fakeQueue.Reach(ctx, at, waits, call)
	}
	return reach(ctx, waits, call)
}

// serviceWaits is a stage that waits for its end.
func serviceWaits(ctx context.Context, _ int64) error {
	<-ctx.Done()
	return ctx.Err()
}

// newPlay has a run that nobody goes on with before begin.
func newPlay(t *testing.T) *servicePlay {
	t.Helper()
	p := &servicePlay{begun: newBegun(t, asked{Mode: wire.ModeMirror}), t: t, log: &serviceLog{does: map[string]serviceStage{}}}
	p.plays(p.Service)
	return p
}

func (p *servicePlay) plays(s *Service) {
	s.Queue = serviceQueue{p.queue, p.log}
	s.Now = time.Now
	s.do = stages{look: p.log.stage("look"), settle: p.log.stage("settle"), read: p.log.stage("read"), work: p.log.stage("work"), takeBack: p.log.stage("takeBack"), remember: p.log.stage("remember"),
		clean: func(context.Context) error { return p.log.stage("clean")(s.ctx, 0) },
		resettle: func(tx *sql.Tx, run, folder int64) error {
			err := p.log.stage("resettle")(s.ctx, folder)
			if err == nil && p.passesOn != nil {
				err = p.passesOn(tx, run)
			}
			return err
		},
		forgetLeft: func(*sql.Tx, int64, []string) error { return p.log.stage("forgetLeft")(s.ctx, 0) }}
}

// begin starts the engine. In a test with synctest, end has to come before its end.
func (p *servicePlay) begin() {
	p.t.Helper()
	if err := p.Service.begin(p.t.Context()); err != nil {
		p.t.Fatal(err)
	}
}

func (p *servicePlay) end() {
	p.t.Helper()
	if err := p.Close(context.Background()); err != nil {
		p.t.Error(err)
	}
}

// next puts another engine in the place of this one, which is not closed: whoever wants an orderly end calls end before.
func (p *servicePlay) next() {
	p.t.Helper()
	p.Service = newService(Config{DB: p.DB, Files: p.files, Logger: slog.New(slog.DiscardHandler)})
	p.plays(p.Service)
	p.begin()
}

func (p *servicePlay) one(id string) wire.Run {
	p.t.Helper()
	r, err := p.Run(p.t.Context(), id)
	if err != nil {
		p.t.Fatal(err)
	}
	return r
}

func (p *servicePlay) row() run {
	p.t.Helper()
	r, err := p.runNow(p.t.Context(), p.run.id)
	if err != nil {
		p.t.Fatal(err)
	}
	return r
}

func (p *servicePlay) exec(statement string, args ...any) {
	p.t.Helper()
	write(p.t, p.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec(statement, args...)
		return err
	})
}

// stands makes the test begin in one stage.
func (p *servicePlay) stands(stage string) {
	p.t.Helper()
	p.exec("UPDATE runs SET stage = ? WHERE n = ?", stage, p.run.n)
}

// has gives the plan an entry with something to do.
func (p *servicePlay) has(e entry) entry {
	p.t.Helper()
	write(p.t, p.DB, func(tx *sql.Tx) (err error) {
		if e.folder == 0 {
			root := folder{run: p.run.n, aPath: new(p.job.a.Path), bPath: new(p.job.b.Path), state: folderRead}
			if e.folder, err = insertFolder(tx, root); err != nil {
				return err
			}
		}
		e.run, e.state = p.run.n, cmp.Or(e.state, entryOpen)
		if e.kind == "" {
			e.kind = wire.File
		}
		return tx.QueryRow(insertEntry, e.values()...).Scan(&e.n)
	})
	return e
}

// aCopy is an entry that a plan would do.
func aCopy(key string) entry {
	return entry{key: key, group: compare.GroupNew, step: compare.StepCopy, to: compare.B, choices: []compare.Choice{compare.ChoiceDo, compare.ChoiceLeave, compare.ChoiceNever}, choice: compare.ChoiceDo,
		a: compare.Found{State: compare.New, Entry: compare.Save(wire.Entry{Name: key, Path: key, Kind: wire.File, Size: new(int64(5))})}}
}

func serviceTest(t *testing.T, name string, test func(t *testing.T, p *servicePlay)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { test(t, newPlay(t)) })
	})
}

// A run goes through its stages, and stops at a plan until somebody begins it. A plan in which nobody can say or do anything ends by itself.
func TestServiceStages(t *testing.T) {
	serviceTest(t, "a plan", func(t *testing.T, p *servicePlay) {
		p.has(aCopy("x"))
		p.begin()
		synctest.Wait()
		r := p.one(p.run.id)
		if calls := p.log.took(); calls != "look 1, settle 1" || r.State != wire.RunReady || r.Seen == "" {
			t.Errorf("after the look: %s, %+v", calls, r)
		}
		p.log.set("work", func(context.Context, int64) error {
			p.exec("UPDATE entries SET state = 'done'")
			return nil
		})
		if _, err := p.Start(t.Context(), r.ID, wire.StartRun{Seen: r.Seen}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		r = p.one(r.ID)
		if calls := p.log.took(); calls != "work 1, remember 1" || r.State != wire.RunEnded || r.Result != wire.ResultDone || r.EndedAt == nil || r.Reason != nil {
			t.Errorf("after the work: %s, %+v", calls, r)
		}
		p.end()
	})
	serviceTest(t, "what somebody has called the same", func(t *testing.T, p *servicePlay) {
		file := func(path string) compare.Found {
			return compare.Found{State: compare.New, Entry: compare.Save(wire.Entry{Path: path, Kind: wire.File, Size: new(int64(5))})}
		}
		choices := []compare.Choice{compare.ChoiceNothing, compare.ChoiceSame, compare.ChoiceLeave, compare.ChoiceDo}
		p.has(entry{key: "x", group: compare.GroupUnclear, step: compare.StepRemember, choices: choices, choice: compare.ChoiceSame, a: file("x"), b: file("x")})
		p.begin()
		synctest.Wait()
		if _, err := p.Start(t.Context(), p.run.id, wire.StartRun{Seen: p.one(p.run.id).Seen}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if r := p.one(p.run.id); r.Result != wire.ResultDone {
			t.Errorf("got %+v", r)
		}
		if j, err := p.Job(t.Context(), p.job.id); err != nil || j.NeedsYou != 0 || j.Needs != "" {
			t.Errorf("the job is %+v, %v", j, err)
		}
		p.end()
	})
	serviceTest(t, "nothing to do", func(t *testing.T, p *servicePlay) {
		left := entry{key: "link", group: compare.GroupLeft, step: compare.StepNone, a: compare.Found{State: compare.Unsure, Why: "it is a symbolic link"}}
		p.has(left)
		p.has(entry{key: "known", step: compare.StepRemember})
		p.begin()
		synctest.Wait()
		if calls, r := p.log.took(), p.one(p.run.id); calls != "look 1, settle 1, remember 1" || r.Result != wire.ResultDone {
			t.Errorf("got %s, %+v", calls, r)
		}
		p.end()
	})
	for name, test := range map[string]struct {
		mode           wire.Mode
		filesA, filesB int64
		unread         bool
		want           string
	}{
		"an empty original, and nothing is deleted": {wire.ModeCopy, 0, 3, false, needsEmpty},
		"it was not read to its end":                {wire.ModeCopy, 0, 3, true, needsEntries},
		"both are empty":                            {wire.ModeCopy, 0, 0, false, ""},
		"it has a file":                             {wire.ModeCopy, 1, 3, false, ""},
		"a mirror, where a brake asks":              {wire.ModeMirror, 0, 3, false, ""}, // and somebody has said that they stay
	} {
		serviceTest(t, name, func(t *testing.T, p *servicePlay) {
			write(t, p.DB, func(tx *sql.Tx) error {
				if test.unread {
					if _, err := insertFolder(tx, folder{run: p.run.n, state: folderUnread, why: "closed"}); err != nil {
						return err
					}
				}
				_, err := tx.Exec("UPDATE runs SET job_as = ?, numbers = ? WHERE n = ?", pack(asked{Mode: test.mode}), pack(numbers{Look: wire.LookProgress{Folders: 1, FilesA: test.filesA, FilesB: test.filesB}}), p.run.n)
				return err
			})
			p.begin()
			synctest.Wait()
			j, err := p.Job(t.Context(), p.job.id)
			if err != nil || j.Needs != test.want || (j.LastRun.Result == wire.ResultNeedsYou) != (test.want != "") || j.LastComplete == nil || j.NameA == "" || j.NameB == "" {
				t.Errorf("the job is %+v with %+v, %v", j, j.LastRun, err)
			}
			p.end()
		})
	}
	serviceTest(t, "nothing to do, but a folder could not be read", func(t *testing.T, p *servicePlay) {
		write(t, p.DB, func(tx *sql.Tx) error {
			_, err := insertFolder(tx, folder{run: p.run.n, state: folderUnread, why: "closed"})
			return err
		})
		p.begin()
		synctest.Wait()
		if r := p.one(p.run.id); r.Result != wire.ResultNeedsYou {
			t.Errorf("got %+v", r)
		}
		j, err := p.Job(t.Context(), p.job.id)
		if err != nil || j.NeedsYou != 1 || j.Needs != needsEntries || j.LastComplete == nil {
			t.Errorf("the job is %+v, %v", j, err)
		}
		p.end()
	})
	serviceTest(t, "only a brake", func(t *testing.T, p *servicePlay) { // another disk with the same files: somebody has to say that it is the right one
		p.exec("UPDATE runs SET brakes = ?", packList([]answered{{Brake: wire.Brake{Kind: wire.BrakeOtherSide, Side: "b"}}}))
		p.begin()
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunReady {
			t.Errorf("got %+v", r)
		}
		p.end()
	})
}

var serviceStages = []struct{ stage, call string }{{stageLooking, "look"}, {stageSettling, "settle"}, {stageReading, "read"}, {stageWorking, "work"}, {stageClosing, "remember"}}

// An engine that ends in good order goes on in the same stage, however often that happens. One that crashes three times in a stage that counts it stops the
// run, or it would end at each start. The look counts by folder, and the queue by item.
func TestServiceEngineEnds(t *testing.T) {
	for _, in := range serviceStages {
		serviceTest(t, in.call+", in good order", func(t *testing.T, p *servicePlay) {
			p.has(aCopy("x"))
			p.stands(in.stage)
			p.log.set(in.call, serviceWaits)
			p.begin()
			for range 5 {
				synctest.Wait()
				if calls := p.log.took(); calls != in.call+" 1" {
					t.Fatalf("the engine calls %s", calls)
				}
				p.end()
				if r := p.row(); r.stage != in.stage || r.starts != 0 {
					t.Fatalf("after an orderly end, the run is in the stage %s after %d starts", r.stage, r.starts)
				}
				p.next()
			}
			p.log.set(in.call, nil)
			p.end()
			p.next()
			synctest.Wait()
			if r := p.one(p.run.id); r.State != wire.RunReady && r.Result != wire.ResultNeedsYou {
				t.Errorf("the run is %+v", r)
			}
			p.end()
		})
		serviceTest(t, in.call+", in a crash", func(t *testing.T, p *servicePlay) {
			p.has(aCopy("x"))
			p.stands(in.stage)
			crashed := make(chan struct{})
			p.log.set(in.call, func(context.Context, int64) error { <-crashed; return errors.New("this engine is gone") })
			var gone []*Service
			p.begin()
			for range 3 {
				synctest.Wait()
				if calls := p.log.took(); calls != in.call+" 1" {
					t.Fatalf("the engine calls %s", calls)
				}
				gone = append(gone, p.Service)
				p.next()
			}
			synctest.Wait()
			calls, r := p.log.took(), p.one(p.run.id)
			if isCounted := in.stage != stageLooking && in.stage != stageWorking; !isCounted {
				if calls != in.call+" 1" || r.State == wire.RunEnded {
					t.Errorf("after three crashes: %s, %+v", calls, r)
				}
			} else if calls != "" || r.State != wire.RunEnded || r.Result != wire.ResultStopped || r.Reason == nil || r.Reason.Code != wire.CodeInternal {
				t.Errorf("after three crashes: %s, %+v", calls, r)
			}
			for _, s := range gone {
				s.stop()
			}
			p.stop()
			close(crashed)
			p.end()
			for _, s := range gone {
				_ = s.Close(context.Background())
			}
		})
	}
}

// A server that says no ends the run with that reason. After the first step, the parts come back before, and what is done is remembered.
func TestServiceStageFails(t *testing.T) {
	no := wire.Errorf(wire.CodePathNotFound, "Documents is not there")
	for i, in := range serviceStages {
		serviceTest(t, in.call, func(t *testing.T, p *servicePlay) {
			p.has(aCopy("x"))
			p.stands(in.stage)
			p.log.set(in.call, func(context.Context, int64) error { return fmt.Errorf("around it: %w", no) })
			p.begin()
			synctest.Wait()
			want := []string{"look 1", "settle 1", "read 1", "work 1, takeBack 1, remember 1", "remember 1"}[i]
			if calls, r := p.log.took(), p.one(p.run.id); calls != want || r.Result != wire.ResultStopped || r.Reason == nil || r.Reason.Code != wire.CodePathNotFound || r.Reason.Message != no.Message {
				t.Errorf("got %s, %+v", calls, r)
			}
			j, err := p.Job(t.Context(), p.job.id)
			if err != nil || j.Needs != needsStopped || j.LastComplete != nil {
				t.Errorf("the job is %+v, %v", j, err)
			}
			p.end()
		})
	}
	serviceTest(t, "the queue ends first", func(t *testing.T, p *servicePlay) {
		p.stands(stageWorking)
		p.log.set("work", func(context.Context, int64) error {
			return wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")
		})
		p.begin()
		synctest.Wait()
		p.end()
		p.log.set("work", serviceWaits)
		p.next()
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunWorking || r.Result != "" {
			t.Errorf("the next engine does not go on: %+v", r)
		}
		p.end()
	})
	// Something else, such as a full disk below the database, can be over in a moment. But nothing goes on for ever.
	serviceTest(t, "for a moment", func(t *testing.T, p *servicePlay) {
		p.has(aCopy("x"))
		left := 4
		p.log.set("look", func(context.Context, int64) error {
			if left--; left >= 0 {
				return errors.New("the disk is full")
			}
			return nil
		})
		p.begin()
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunLooking || r.Reason == nil || r.Reason.Code != wire.CodeInternal || strings.Contains(r.Reason.Message, "disk") {
			t.Errorf("got %+v", r)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunReady || r.Reason != nil {
			t.Errorf("got %+v", r)
		}
		p.end()
	})
	serviceTest(t, "for ever", func(t *testing.T, p *servicePlay) {
		p.stands(stageWorking)
		p.log.set("work", func(context.Context, int64) error { return errors.New("the disk is full") })
		p.log.set("takeBack", func(context.Context, int64) error { return errors.New("the disk is full") })
		p.begin()
		time.Sleep(time.Hour)
		synctest.Wait()
		// As long as a part can be at work, nothing else may begin.
		if r := p.one(p.run.id); r.State != wire.RunWorking || r.Result != "" || r.Reason == nil {
			t.Errorf("a run with parts at work is %+v", r)
		}
		if _, err := p.Compare(t.Context(), p.job.id, false); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("another run beside it: %v", err)
		}
		p.log.set("takeBack", nil)
		time.Sleep(time.Hour)
		synctest.Wait()
		if r := p.one(p.run.id); r.Result != wire.ResultStopped || r.Reason == nil || r.Reason.Code != wire.CodeInternal {
			t.Errorf("got %+v", r)
		}
		p.end()
	})
}

// A pause and a cancel in each stage. Both can be said twice, and both free what the run has at the servers before they answer.
func TestServicePauseAndCancel(t *testing.T) {
	for i, in := range serviceStages {
		serviceTest(t, "pause "+in.call, func(t *testing.T, p *servicePlay) {
			p.has(aCopy("x"))
			p.stands(in.stage)
			p.log.set(in.call, serviceWaits)
			p.begin()
			synctest.Wait()
			p.log.took()
			if in.stage == stageClosing { // everything is done, and that is written down now
				p.log.set(in.call, func(ctx context.Context, _ int64) error {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(time.Minute):
						return nil
					}
				})
				p.Awake()
			}
			for range 2 {
				r, err := p.Pause(t.Context(), p.run.id)
				switch {
				case in.stage == stageClosing:
					if err != nil || r.State != wire.RunWorking {
						t.Errorf("got %+v, %v", r, err)
					}
				case err != nil || r.State != wire.RunPaused || r.Pausing || r.WaitsSince == nil || r.Result != "":
					t.Errorf("got %+v, %v", r, err)
				}
			}
			if in.stage == stageClosing {
				time.Sleep(time.Hour)
				synctest.Wait()
				if r := p.one(p.run.id); r.Result != wire.ResultNeedsYou {
					t.Errorf("at the end it is %+v", r)
				}
				p.end()
				return
			}
			want := ""
			if in.stage == stageWorking {
				want = "takeBack 1"
			}
			if calls := p.log.took(); calls != want {
				t.Errorf("the pause calls %q, want %q", calls, want)
			}
			// It stays so after a restart.
			p.end()
			p.next()
			synctest.Wait()
			if calls, r := p.log.took(), p.one(p.run.id); calls != want || r.State != wire.RunPaused {
				t.Errorf("after a restart: %q, %+v", calls, r)
			}
			p.log.set(in.call, nil)
			for range 2 {
				if r, err := p.Resume(t.Context(), p.run.id); err != nil || r.State == wire.RunPaused {
					t.Errorf("got %+v, %v", r, err)
				}
			}
			synctest.Wait()
			if q := p.queue; len(q.again) != 2 || q.again[0] != p.run.id { // what still waits for the answer of a server looks at once
				t.Errorf("the queue was asked to try again for %q", q.again)
			}
			wantCalls := []string{"look 1, settle 1", "settle 1", "read 1", "work 1, remember 1"}[i]
			if calls := p.log.took(); calls != wantCalls {
				t.Errorf("after the pause: %q, want %q", calls, wantCalls)
			}
			p.end()
		})
		serviceTest(t, "cancel "+in.call, func(t *testing.T, p *servicePlay) {
			p.has(aCopy("x"))
			p.stands(in.stage)
			p.log.set(in.call, serviceWaits)
			p.begin()
			synctest.Wait()
			p.log.took()
			if in.stage == stageClosing {
				p.log.set(in.call, nil)
				p.Awake()
				synctest.Wait()
				p.log.took()
			}
			want, result := "", wire.ResultCancelled
			switch in.stage {
			case stageWorking:
				want = "takeBack 1, remember 1"
			case stageClosing: // it was done already
				result = wire.ResultNeedsYou
			}
			for range 2 {
				if r, err := p.Cancel(t.Context(), p.run.id); err != nil || r.State != wire.RunEnded || r.Result != result || r.EndedAt == nil {
					t.Errorf("got %+v, %v", r, err)
				}
			}
			if calls := p.log.took(); calls != want {
				t.Errorf("the end calls %q, want %q", calls, want)
			}
			if _, err := p.Pause(t.Context(), p.run.id); err != nil {
				t.Errorf("a pause after the end: %v", err)
			}
			p.end()
		})
	}
	serviceTest(t, "a plan", func(t *testing.T, p *servicePlay) {
		p.has(aCopy("x"))
		p.stands(stageReady)
		p.begin()
		if r, err := p.Pause(t.Context(), p.run.id); err != nil || r.State != wire.RunReady {
			t.Errorf("a paused plan is %+v, %v", r, err)
		}
		if r, err := p.Cancel(t.Context(), p.run.id); err != nil || r.Result != wire.ResultCancelled {
			t.Errorf("a cancelled plan is %+v, %v", r, err)
		}
		p.end()
	})
	serviceTest(t, "a paused run is cancelled", func(t *testing.T, p *servicePlay) {
		p.stands(stageWorking)
		p.exec("UPDATE runs SET paused = 1")
		p.begin()
		synctest.Wait()
		p.log.took()
		if r, err := p.Cancel(t.Context(), p.run.id); err != nil || r.Result != wire.ResultCancelled || p.log.took() != "takeBack 1, remember 1" {
			t.Errorf("got %+v, %v", r, err)
		}
		p.end()
	})
	// A stage can come to its end at that moment. What somebody has said counts all the same.
	for _, stage := range []string{"look", "work"} {
		serviceTest(t, stage+" ends just then", func(t *testing.T, p *servicePlay) {
			p.has(aCopy("x"))
			p.stands(map[string]string{"look": stageLooking, "work": stageWorking}[stage])
			p.log.set(stage, func(ctx context.Context, _ int64) error { <-ctx.Done(); return nil })
			p.begin()
			synctest.Wait()
			r, err := p.Pause(t.Context(), p.run.id)
			if stage == "look" && (err != nil || r.State != wire.RunPaused || p.log.took() != "look 1") {
				t.Errorf("after the pause: %+v, %v", r, err)
			}
			p.exec("UPDATE runs SET stage = ?, paused = 0, result = ''", map[string]string{"look": stageLooking, "work": stageWorking}[stage])
			p.goOn(p.run.n)
			synctest.Wait()
			p.log.took()
			if r, err := p.Cancel(t.Context(), p.run.id); err != nil || r.Result != wire.ResultCancelled {
				t.Errorf("after the end: %+v, %v", r, err)
			}
			if calls := p.log.took(); strings.Contains(calls, "settle") {
				t.Errorf("a cancelled run goes on: %s", calls)
			}
			p.end()
		})
	}
	serviceTest(t, "somebody goes on just when it has stopped", func(t *testing.T, p *servicePlay) {
		p.stands(stageWorking)
		p.log.set("work", serviceWaits)
		p.log.set("takeBack", func(context.Context, int64) error {
			_, err := p.Resume(t.Context(), p.run.id)
			return err
		})
		p.begin()
		synctest.Wait()
		if _, err := p.Pause(t.Context(), p.run.id); err != nil {
			t.Error(err)
		}
		synctest.Wait()
		if r, calls := p.one(p.run.id), p.log.took(); r.State != wire.RunWorking || calls != "work 1, takeBack 1, work 1" {
			t.Errorf("got %s, %+v", calls, r)
		}
		p.end()
	})
	// A server does not answer. Nobody says that nothing happens any more before that is true, and nobody waits for ever.
	for _, call := range []string{"pause", "cancel"} {
		serviceTest(t, call+" with a silent server", func(t *testing.T, p *servicePlay) {
			p.stands(stageWorking)
			answers := make(chan struct{})
			p.log.set("work", serviceWaits)
			p.log.set("takeBack", func(ctx context.Context, _ int64) error {
				select {
				case <-answers:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			p.begin()
			synctest.Wait()
			do := p.Pause
			if call == "cancel" {
				do = p.Cancel
			}
			began := time.Now()
			r, err := do(t.Context(), p.run.id)
			if err != nil || r.State != wire.RunWorking || r.Pausing != (call == "pause") || r.Result != "" || r.Reason == nil || time.Since(began) != waitsForEnd {
				t.Errorf("got %+v, %v after %s", r, err, time.Since(began))
			}
			if _, err := p.Compare(t.Context(), p.job.id, false); wire.CodeOf(err) != wire.CodeInUse {
				t.Errorf("another run beside it: %v", err)
			}
			if err := p.Remove(t.Context(), p.job.id); wire.CodeOf(err) != wire.CodeInUse {
				t.Errorf("the job goes: %v", err)
			}
			// The wish is not forgotten if the engine ends now.
			p.end()
			p.next()
			close(answers)
			synctest.Wait()
			if r := p.one(p.run.id); call == "pause" && r.State != wire.RunPaused || call == "cancel" && r.Result != wire.ResultCancelled {
				t.Errorf("in the end it is %+v", r)
			}
			p.end()
		})
	}
}

// What a run waits for can be seen, with the time since when, also if a gate opens for a try now and then, and after a restart.
func TestServiceWaits(t *testing.T) {
	shut := &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "it does not answer"}
	at := wire.Location{Connection: "b"}
	const said = "“b”: it does not answer" // a run can have two servers, and the reason itself does not say which one it is about
	serviceTest(t, "a gate", func(t *testing.T, p *servicePlay) {
		p.has(aCopy("x"))
		isOpen := false
		p.log.reach = func(ctx context.Context, waits func(*wire.ErrorPayload), call func(ctx context.Context) error) error {
			for {
				p.log.mu.Lock()
				goesOn := isOpen
				p.log.mu.Unlock()
				if goesOn {
					return call(ctx)
				}
				waits(shut)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(10 * time.Minute):
				}
				waits(nil) // one try
			}
		}
		p.log.set("look", func(ctx context.Context, run int64) error {
			return p.reach(ctx, run, at, func(context.Context) error { return nil })
		})
		began := time.Now()
		p.begin()
		synctest.Wait()
		wants := func(when string) {
			t.Helper()
			synctest.Wait()
			if r := p.one(p.run.id); r.State != wire.RunLooking || r.Reason == nil || r.Reason.Message != said || r.WaitsSince == nil || !r.WaitsSince.Equal(began) {
				t.Errorf("%s: %+v, since %v", when, r, r.WaitsSince)
			}
		}
		wants("at the beginning")
		time.Sleep(5 * time.Hour)
		wants("after some tries")
		p.end()
		time.Sleep(5 * time.Hour)
		p.next()
		wants("after a restart")
		p.Sleep()
		time.Sleep(5 * time.Hour)
		p.Awake()
		wants("after a sleep")
		if j, err := p.Job(t.Context(), p.job.id); err != nil || j.Needs != "" {
			t.Errorf("before a day is over, the job needs %q, %v", j.Needs, err)
		}
		time.Sleep(10 * time.Hour)
		wants("after a day")
		if j, err := p.Job(t.Context(), p.job.id); err != nil || j.Needs != needsWaits {
			t.Errorf("after a day, the job needs %q, %v", j.Needs, err)
		}
		p.log.mu.Lock()
		isOpen = true
		p.log.mu.Unlock()
		time.Sleep(time.Hour)
		synctest.Wait()
		if r, row := p.one(p.run.id), p.row(); r.State != wire.RunReady || r.Reason != nil || r.WaitsSince != nil || row.reason != nil || row.waitsSince != nil {
			t.Errorf("in the end it is %+v", r)
		}
		p.end()
	})
	serviceTest(t, "what the last engine has waited for", func(t *testing.T, p *servicePlay) {
		p.exec("UPDATE runs SET started_by = ?", wire.ByScript)
		isShut := true
		p.log.reach = func(ctx context.Context, waits func(*wire.ErrorPayload), call func(ctx context.Context) error) error {
			p.log.mu.Lock()
			hasToWait := isShut
			p.log.mu.Unlock()
			if !hasToWait {
				return call(ctx)
			}
			waits(shut)
			<-ctx.Done()
			return ctx.Err()
		}
		p.log.set("look", func(ctx context.Context, run int64) error { // it asks one thing after the other, for days
			for {
				if err := p.reach(ctx, run, at, func(context.Context) error { return nil }); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
				case <-time.After(time.Minute):
				}
			}
		})
		set := func(is bool) {
			p.log.mu.Lock()
			defer p.log.mu.Unlock()
			isShut = is
		}
		p.begin()
		time.Sleep(time.Minute)
		p.end()
		set(false)
		p.next()
		time.Sleep(tryLasts + 2*tidyPause)
		synctest.Wait()
		if row := p.row(); row.reason != nil || row.waitsSince != nil {
			t.Errorf("the server has answered for an hour, and the run is %+v", row)
		}
		time.Sleep(unseenWaits)
		set(true)
		began := time.Now()
		time.Sleep(time.Hour)
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunLooking || r.WaitsSince == nil || r.WaitsSince.Before(began) {
			t.Errorf("the same server is away again for an hour, and the run is %+v, since %v", r, r.WaitsSince)
		}
		p.end()
	})
	serviceTest(t, "two calls", func(t *testing.T, p *servicePlay) {
		other := &wire.ErrorPayload{Code: wire.CodeWrongPassword, Message: "the password is wrong"}
		p.log.set("look", serviceWaits)
		p.begin()
		synctest.Wait()
		one, two := "one", "two"
		reason := func() string {
			p.mu.Lock()
			defer p.mu.Unlock()
			if w := p.waiting[p.run.n]; w != nil {
				return w.calls[0].reason.Message
			}
			return ""
		}
		p.waitsFor(p.run.n, &one, shut)
		p.waitsFor(p.run.n, &two, other)
		p.waitsFor(p.run.n, &one, nil)
		if got := reason(); got != other.Message {
			t.Errorf("one of two calls goes on, and the run waits for %q", got)
		}
		began := time.Now()
		time.Sleep(time.Hour)
		p.waitsFor(p.run.n, &two, nil) // one more try, and if the engine crashes now, the next one still knows since when
		synctest.Wait()
		if row := p.row(); row.waitsSince == nil || !row.waitsSince.Equal(began) || row.reason.Message != other.Message {
			t.Errorf("during a try, the run is %+v", row)
		}
		p.waitsNoMore(p.run.n, &two)
		synctest.Wait()
		if row := p.row(); row.waitsSince != nil || row.reason != nil {
			t.Errorf("after the try, the run is %+v", row)
		}
		p.waits(p.run.n, shut)
		if got := reason(); got != shut.Message {
			t.Errorf("the run waits for %q", got)
		}
		p.waits(p.run.n, nil)
		if got := reason(); got != "" || len(p.earlier) != 0 && p.earlier[p.run.n].calls[0].call == nil {
			t.Errorf("the run waits for %q, and %+v", got, p.earlier)
		}
		p.end()
	})
	serviceTest(t, "a stage that does not say that it goes on", func(t *testing.T, p *servicePlay) {
		p.stands(stageWorking)
		p.log.set("work", func(ctx context.Context, run int64) error { p.waits(run, shut); return serviceWaits(ctx, run) })
		p.begin()
		synctest.Wait()
		if r := p.one(p.run.id); r.Reason == nil {
			t.Errorf("got %+v", r)
		}
		if _, err := p.Pause(t.Context(), p.run.id); err != nil {
			t.Fatal(err)
		}
		p.log.set("work", serviceWaits)
		if _, err := p.Resume(t.Context(), p.run.id); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunWorking || r.Reason != nil {
			t.Errorf("after a pause it still waits: %+v", r)
		}
		p.end()
	})
	serviceTest(t, "a pause for everything", func(t *testing.T, p *servicePlay) {
		p.exec("UPDATE runs SET started_by = ?", wire.ByScript)
		isPaused := true
		p.log.reach = func(ctx context.Context, waits func(*wire.ErrorPayload), _ func(ctx context.Context) error) error {
			for ctx.Err() == nil {
				p.log.mu.Lock()
				reason := shut
				if isPaused {
					reason = &wire.ErrorPayload{Code: wire.CodePaused, Message: "everything is paused", Retryable: true}
				}
				p.log.mu.Unlock()
				waits(reason)
				select {
				case <-ctx.Done():
				case <-time.After(time.Minute):
				}
			}
			return ctx.Err()
		}
		p.log.set("look", func(ctx context.Context, run int64) error { return p.reach(ctx, run, at, nil) })
		p.begin()
		for range 5 { // it is said once for everything, and no run ends because of it
			time.Sleep(unseenWaits)
			p.end()
			p.next()
		}
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunLooking || r.Reason == nil || r.Reason.Code != wire.CodePaused {
			t.Errorf("after five days: %+v, %+v", r, r.Reason)
		}
		if j, err := p.Job(t.Context(), p.job.id); err != nil || j.Needs != "" {
			t.Errorf("after five days, the job needs %q, %v", j.Needs, err)
		}
		p.log.mu.Lock()
		isPaused = false
		p.log.mu.Unlock()
		time.Sleep(unseenWaits - time.Hour)
		synctest.Wait()
		if r := p.one(p.run.id); r.State != wire.RunLooking || r.Reason == nil || r.Reason.Code != shut.Code {
			t.Errorf("the server is away for less than a day after the pause, and the run is %+v", r)
		}
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		if r := p.one(p.run.id); r.Result != wire.ResultStopped {
			t.Errorf("the server is away for a day after the pause, and the run is %+v", r)
		}
		p.end()
	})
	for _, by := range []wire.RunBy{wire.ByPerson, wire.ByScript} {
		serviceTest(t, "a day, "+string(by), func(t *testing.T, p *servicePlay) {
			p.exec("UPDATE runs SET started_by = ?", by)
			p.stands(stageWorking)
			p.log.reach = func(ctx context.Context, waits func(*wire.ErrorPayload), _ func(ctx context.Context) error) error {
				waits(shut)
				<-ctx.Done()
				return ctx.Err()
			}
			p.log.set("work", func(ctx context.Context, run int64) error { return p.reach(ctx, run, at, nil) })
			p.begin()
			time.Sleep(unseenWaits - time.Minute)
			synctest.Wait()
			if r := p.one(p.run.id); r.State != wire.RunWorking {
				t.Errorf("before the day is over: %+v", r)
			}
			time.Sleep(3 * time.Minute)
			synctest.Wait()
			switch r := p.one(p.run.id); {
			case by == wire.ByPerson && r.State != wire.RunWorking:
				t.Errorf("a run of a person ends: %+v", r)
			case by == wire.ByScript && (r.Result != wire.ResultStopped || r.Reason == nil || r.Reason.Message != said):
				t.Errorf("a run without a person: %+v", r)
			case by == wire.ByScript:
				if calls := p.log.took(); !strings.Contains(calls, "takeBack 1") || !strings.Contains(calls, "remember 1") {
					t.Errorf("its parts are not taken back: %s", calls)
				}
			}
			p.end()
		})
	}
	serviceTest(t, "a plan stays for a week after the last look at it", func(t *testing.T, p *servicePlay) {
		p.has(aCopy("x"))
		p.begin()
		synctest.Wait()
		days := func(n int) { // as if they had gone by; to sleep for so long takes too many looks at the clock
			p.exec("UPDATE runs SET touched_at = touched_at - ?", (time.Duration(n) * 24 * time.Hour).Milliseconds())
			time.Sleep(2 * tidyPause)
			synctest.Wait()
		}
		days(6)
		if _, err := p.Entries(t.Context(), p.run.id, Filter{}); err != nil {
			t.Fatal(err)
		}
		days(6)
		if r := p.one(p.run.id); r.State != wire.RunReady {
			t.Errorf("got %+v", r)
		}
		days(1)
		if r := p.one(p.run.id); r.Result != wire.ResultCancelled {
			t.Errorf("got %+v", r)
		}
		p.end()
	})
}

// addsPlay makes one more job with a run that has just begun, and returns the run.
func (p *servicePlay) addsPlay(name string, a, b wire.Location) run {
	p.t.Helper()
	var r run
	write(p.t, p.DB, func(tx *sql.Tx) (err error) {
		j := job{name: name, a: a, b: b, asked: asked{Mode: wire.ModeMirror}, createdAt: time.Now()}
		if err = insertJob(tx, &j); err == nil {
			r, err = insertRun(tx, j, wire.ByPerson, time.Now())
		}
		return err
	})
	return r
}

// Two runs are never at work together if one of them changes what the other one reads or changes. If both only read a folder, they do not wait for each other,
// and neither does anybody for a plan or for a paused run.
func TestServiceTurns(t *testing.T) {
	at := func(connection, path string) wire.Location {
		return wire.Location{Connection: connection, Path: path}
	}
	for _, test := range []struct {
		name   string
		a, b   wire.Location // of the second job; the first one goes from a: to b:
		waits  bool
		covers func(at wire.Location) []wire.Location
	}{
		{"both read one folder", at("a", ""), at("c", ""), false, nil},
		{"both change one folder", at("c", ""), at("b", ""), true, nil},
		{"one changes something in the folder of the other", at("c", ""), at("b", "deep/er"), true, nil},
		{"one reads what the other one changes", at("b", "deep"), at("c", ""), true, nil},
		{"one changes what the other one reads", at("c", ""), at("a", "x"), true, nil},
		{"two connections lead to one folder", at("c", ""), at("d", "y"), true, func(at wire.Location) []wire.Location {
			if at.Connection == "d" {
				return []wire.Location{{Connection: "b", Path: "below/" + at.Path}}
			}
			return []wire.Location{at}
		}},
	} {
		serviceTest(t, test.name, func(t *testing.T, p *servicePlay) {
			for _, c := range []string{"c", "d"} {
				p.files.servers[c] = newFakeFiles(c).servers[c]
			}
			if test.covers != nil {
				p.Files = serviceCovers{p.files, test.covers}
			}
			p.log.set("look", func(ctx context.Context, run int64) error {
				if run == p.run.n {
					return serviceWaits(ctx, run)
				}
				return nil
			})
			p.has(aCopy("x"))
			p.begin()
			synctest.Wait()
			second := p.addsPlay("Second", test.a, test.b)
			p.goOn(second.n)
			synctest.Wait()
			r := p.one(second.id)
			if !test.waits {
				if r.State != wire.RunEnded {
					t.Errorf("got %+v", r)
				}
				p.end()
				return
			}
			if r.State != wire.RunLooking || r.Reason == nil || r.Reason.Code != wire.CodeInUse || r.Reason.Details.Run != p.run.id || !strings.Contains(r.Reason.Message, "“Job”") || p.log.took() != "look 1" {
				t.Errorf("the second one is %+v, %+v", r, r.Reason)
			}
			// The first one has a plan now, and that is in nobody's way.
			p.log.set("look", nil)
			p.log.set("work", serviceWaits)
			p.Awake()
			synctest.Wait()
			if r := p.one(second.id); r.State != wire.RunEnded {
				t.Errorf("after the look of the first one, the second one is %+v, %+v", r, r.Reason)
			}
			// Before its first step it waits again, and a paused run is in nobody's way.
			first := p.one(p.run.id)
			if _, err := p.Start(t.Context(), first.ID, wire.StartRun{Seen: first.Seen}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			third := p.addsPlay("Third", test.a, test.b)
			p.goOn(third.n)
			synctest.Wait()
			if r := p.one(third.id); r.State != wire.RunLooking || r.Reason == nil {
				t.Errorf("beside the work: %+v", r)
			}
			if _, err := p.Pause(t.Context(), first.ID); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if r := p.one(third.id); r.State != wire.RunEnded {
				t.Errorf("beside a pause: %+v", r)
			}
			p.end()
		})
	}
	serviceTest(t, "at the end of the engine", func(t *testing.T, p *servicePlay) {
		second := p.addsPlay("Second", at("a", "x"), at("b", ""))
		p.exec("UPDATE runs SET stage = iif(n = ?, 'looking', 'working')", second.n)
		if _, err := p.queue.AddPart(nil, queue.Part{Run: p.run.id}); err != nil { // so it is always the first one
			t.Fatal(err)
		}
		p.log.set("work", serviceWaits)
		p.begin()
		for range 20 {
			synctest.Wait()
			p.end()
			if calls := p.log.took(); calls != "work 1" {
				t.Fatalf("the engine calls %s", calls)
			}
			p.next()
		}
		p.end()
	})
	// After a restart, the parts of a run go on by themselves, so another run may not be faster than it.
	serviceTest(t, "after a restart", func(t *testing.T, p *servicePlay) {
		before := p.addsPlay("Before", at("a", "x"), at("b", ""))
		p.Files = serviceCovers{p.files, func(at wire.Location) []wire.Location {
			if at.Path == "x" {
				time.Sleep(time.Second) // so the other one is faster
			}
			return []wire.Location{at}
		}}
		p.exec("UPDATE runs SET stage = iif(n = ?, 'working', 'looking')", before.n)
		if _, err := p.queue.AddPart(nil, queue.Part{Run: before.id}); err != nil {
			t.Fatal(err)
		}
		p.log.set("work", serviceWaits)
		p.begin()
		time.Sleep(time.Minute - time.Second)
		synctest.Wait()
		if calls := p.log.took(); calls != fmt.Sprint("work ", before.n) {
			t.Errorf("the engine calls %s", calls)
		}
		p.end()
	})
}

// serviceCovers are files whose connections can lead to each other.
type serviceCovers struct {
	*fakeFiles
	covers func(at wire.Location) []wire.Location
}

func (c serviceCovers) Covers(at wire.Location, _ wire.EntryKind) []wire.Location {
	return c.covers(at)
}

// serviceTold is somebody who listens.
type serviceTold struct {
	mu      sync.Mutex
	runs    []wire.Run
	jobs    []wire.Job
	removed []string
	at      []time.Time
}

func (l *serviceTold) listens(s *Service) {
	s.Subscribe(func(j wire.Job) { l.mu.Lock(); l.jobs = append(l.jobs, j); l.mu.Unlock() },
		func(id string) { l.mu.Lock(); l.removed = append(l.removed, id); l.mu.Unlock() },
		func(r wire.Run) {
			l.mu.Lock()
			l.runs, l.at = append(l.runs, r), append(l.at, time.Now())
			l.mu.Unlock()
		})
}

// At most four events in a second for one run, and the last one has its end.
func TestServiceEvents(t *testing.T) {
	serviceTest(t, "a look with much news", func(t *testing.T, p *servicePlay) {
		var told serviceTold
		told.listens(p.Service)
		p.has(aCopy("x"))
		p.log.set("look", func(ctx context.Context, run int64) error {
			for i := range 1000 {
				p.reads(run, fmt.Sprint("folder ", i), int64(i))
				p.news(run)
				time.Sleep(10 * time.Millisecond)
			}
			return nil
		})
		p.begin()
		time.Sleep(time.Minute)
		synctest.Wait()
		if n := len(told.runs); n < 35 || n > 45 {
			t.Errorf("%d events in ten seconds", n)
		}
		for i := 4; i < len(told.at); i++ {
			if apart := told.at[i].Sub(told.at[i-4]); apart < time.Second {
				t.Errorf("five events within %s", apart)
			}
		}
		if last := told.runs[len(told.runs)-1]; last.State != wire.RunReady || last.Look.Now != "" {
			t.Errorf("the last event is %+v", last)
		}
		if !slices.ContainsFunc(told.runs, func(r wire.Run) bool { return strings.HasPrefix(r.Look.Now, "folder ") }) {
			t.Error("nobody says which folder is read")
		}
		if n := len(told.jobs); n == 0 || told.jobs[n-1].LastRun == nil || told.jobs[n-1].LastRun.State != wire.RunReady {
			t.Errorf("the job is told %d times", n)
		}
		if err := p.Remove(t.Context(), p.job.id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !slices.Equal(told.removed, []string{p.job.id}) {
			t.Errorf("removed are %q", told.removed)
		}
		p.end()
		p.news(p.run.n)
		p.Subscribe(nil, nil, nil) // after the end nobody is called
		synctest.Wait()
	})
	serviceTest(t, "a comparison that clean takes away", func(t *testing.T, p *servicePlay) {
		var told serviceTold
		told.listens(p.Service)
		p.exec("UPDATE jobs SET name = '', name_key = ''")
		p.log.set("clean", func(context.Context, int64) error { p.exec("DELETE FROM jobs"); return nil })
		p.begin()
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if !slices.Equal(told.removed, []string{p.job.id}) {
			t.Errorf("removed are %q", told.removed)
		}
		p.end()
	})
}

// The queue may only begin with parts when everything is ready for them, and they stop before the service does.
func TestServiceOpenAndClose(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	b.exec(t, "UPDATE runs SET stage = 'ready'")
	s, err := Open(t.Context(), b.Config)
	if err != nil {
		t.Fatal(err)
	}
	if b.queue.checks != queue.Checks(s) || b.queue.changed == nil {
		t.Error("the queue does not know the service")
	}
	if err := s.Close(t.Context()); err != nil {
		t.Error(err)
	}
	if b.queue.checks != nil {
		t.Error("the queue still asks a service that is closed")
	}
	b.exec(t, "UPDATE runs SET job_as = '['")
	if _, err := Open(t.Context(), b.Config); err == nil {
		t.Error("a damaged row is no reason to stop")
	}
}

func (b *begun) exec(t *testing.T, statement string) {
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec(statement)
		return err
	})
}

// serviceModel has two jobs that change one folder, and somebody who asks for everything at every moment, while servers refuse, are silent and answer late,
// and the engine ends in good order or crashes. What has to be true all the time is in stage and in is.
type serviceModel struct {
	*servicePlay
	random *rand.Rand
	jobs   []string

	mu       sync.Mutex
	engine   int              // counts the engines; what an old one still does is nothing any more
	isBusy   map[int64]string // what is at work for a run
	hasParts map[int64]bool   // its parts can be at work at a server
	mayWork  map[int64]bool   // somebody has begun it, or it is one without a person
	ended    map[int64]wire.RunResult
	isCalm   bool // at the end nothing goes wrong any more
	over     chan struct{}
	history  []string
}

func (m *serviceModel) chance(percent int) bool { return m.random.IntN(100) < percent }

func (m *serviceModel) fail(format string, args ...any) {
	if !m.t.Failed() {
		m.t.Errorf(format+"\n%s", append(args, strings.Join(m.history, "\n"))...)
	}
}

func (m *serviceModel) stage(name string) serviceStage {
	engine := m.engine
	return func(ctx context.Context, run int64) error {
		m.mu.Lock()
		if engine != m.engine {
			m.mu.Unlock()
			<-m.over
			return errors.New("this engine is gone")
		}
		m.history = append(m.history, fmt.Sprintf("  %s of %d", name, run))
		if m.isBusy[run] != "" {
			m.fail("%s of %d begins beside %s", name, run, m.isBusy[run])
		}
		for other, what := range m.isBusy {
			if other != run && (name == "look" || name == "work") && (what == "look" || what == "settle" || what == "work") {
				m.fail("%s of %d begins beside %s of %d", name, run, what, other)
			}
		}
		for other, has := range m.hasParts {
			if has && other != run && (name == "look" || name == "work") {
				m.fail("%s of %d begins, and the parts of %d are not back", name, run, other)
			}
		}
		if name == "work" && !m.mayWork[run] {
			m.fail("nobody has begun %d", run)
		}
		if name == "remember" && m.hasParts[run] {
			m.fail("%d comes to its end, and its parts are not back", run)
		}
		m.isBusy[run] = name
		m.hasParts[run] = m.hasParts[run] || name == "work"
		takes, isDeaf, end := time.Duration(m.random.IntN(3000))*time.Millisecond, m.chance(20), m.random.IntN(100)
		if m.isCalm {
			isDeaf, end = false, 99
		}
		m.mu.Unlock()

		var err error
		if isDeaf {
			time.Sleep(takes)
		} else {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(takes):
			}
		}
		if name == "settle" && err == nil {
			var isIn bool
			write(m.t, m.DB, func(tx *sql.Tx) (err error) {
				isIn, err = isThere(tx, "SELECT 1 FROM entries WHERE run = ?", run)
				return err
			})
			if !isIn && end%5 != 0 {
				e := aCopy("x")
				write(m.t, m.DB, func(tx *sql.Tx) (err error) {
					if e.folder, err = insertFolder(tx, folder{run: run, aPath: new(""), bPath: new(""), state: folderRead}); err == nil {
						e.run, e.kind, e.state = run, wire.File, entryOpen
						e.choices = append(e.choices, compare.ChoiceRead)
						_, err = tx.Exec(strings.TrimSuffix(insertEntry, " RETURNING n"), e.values()...)
					}
					return err
				})
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if engine != m.engine {
			m.mu.Unlock()
			<-m.over
			m.mu.Lock()
			return errors.New("this engine is gone")
		}
		delete(m.isBusy, run)
		switch {
		case err != nil:
		case end < 5:
			err = wire.Errorf(wire.CodePathNotFound, "it is not there")
		case end < 10:
			err = errors.New("the disk is full")
		case name == "takeBack", name == "work":
			m.hasParts[run] = false
		}
		return err
	}
}

// modelQueue knows the parts of the model.
type modelQueue struct {
	serviceQueue
	m *serviceModel
}

func (q modelQueue) Parts(_ context.Context, run string) (parts []wire.Transfer, err error) {
	r, err := q.m.runNow(context.Background(), run)
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	if q.m.hasParts[r.n] {
		parts = []wire.Transfer{{ID: "t_1"}}
	}
	return parts, err
}

// opens puts another engine in the place of the last one.
func (m *serviceModel) opens() {
	m.Service = newService(Config{DB: m.DB, Files: m.files, Logger: slog.New(slog.DiscardHandler), Now: time.Now})
	m.Queue = modelQueue{serviceQueue{m.queue, m.log}, m}
	m.do = stages{look: m.stage("look"), settle: m.stage("settle"), read: m.stage("read"), work: m.stage("work"), takeBack: m.stage("takeBack"), remember: m.stage("remember"),
		clean: func(context.Context) error { return nil }, resettle: func(*sql.Tx, int64, int64) error { return nil }}
	m.begin()
}

// is compares what clients see of a run with what is true.
func (m *serviceModel) is(r wire.Run, err error) {
	if err != nil || r.ID == "" {
		return
	}
	row, err := m.runNow(context.Background(), r.ID)
	if err != nil {
		m.fail("%v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if (r.State == wire.RunPaused || r.State == wire.RunEnded || r.State == wire.RunReady) && m.hasParts[row.n] {
		m.fail("%d is %s, and its parts are not back", row.n, r.State)
	}
	if result := m.ended[row.n]; result != "" && result != r.Result {
		m.fail("%d has ended as %s, and is %s now, %s", row.n, result, r.State, r.Result)
	}
	m.ended[row.n] = r.Result
	if (r.State == wire.RunEnded) != (r.Result != "") || (r.State == wire.RunReady) != (r.Seen != "") {
		m.fail("%d is %+v", row.n, r)
	}
}

func TestServiceModel(t *testing.T) {
	runs, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "12"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for seed := first; seed < first+runs && !t.Failed(); seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { playModel(t, rand.New(rand.NewPCG(seed, 4))) })
		})
	}
}

func playModel(t *testing.T, random *rand.Rand) {
	m := &serviceModel{servicePlay: newPlay(t), random: random, isBusy: map[int64]string{}, hasParts: map[int64]bool{}, mayWork: map[int64]bool{}, ended: map[int64]wire.RunResult{}, over: make(chan struct{})}
	other := m.addsPlay("Second", wire.Location{Connection: "c"}, wire.Location{Connection: "b", Path: "deep"})
	m.files.servers["c"] = newFakeFiles("c").servers["c"]
	ctx := context.Background()
	runs := []string{m.run.id, other.id}
	m.jobs = []string{m.job.id}
	all, err := m.Jobs(ctx)
	if err != nil || len(all) != 2 {
		t.Fatal(all, err)
	}
	m.jobs = append(m.jobs, all[1].ID)
	m.opens()
	var gone []*Service
	for range 60 {
		m.mu.Lock()
		what, id, job := m.random.IntN(100), runs[max(0, len(runs)-1-m.random.IntN(3))], m.jobs[m.random.IntN(2)]
		note := func(text string) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.history = append(m.history, fmt.Sprintf("%s (%s)", text, id))
		}
		sleeps, stale, isUnseen, isRead := time.Duration(m.random.IntN(6000))*time.Millisecond, m.chance(20), m.chance(40), m.chance(40)
		m.mu.Unlock()
		switch {
		case what < 25:
			time.Sleep(sleeps)
		case what < 45:
			note("compare")
			r, err := m.Compare(ctx, job, isUnseen)
			if err == nil {
				runs = append(runs, r.ID)
				row, _ := m.runNow(ctx, r.ID)
				m.mu.Lock()
				m.mayWork[row.n] = isUnseen
				m.mu.Unlock()
			}
			m.is(r, err)
		case what < 62:
			note("start")
			r, err := m.Run(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			row, _ := m.runNow(ctx, id)
			if stale {
				r.Seen += "0"
			}
			m.mu.Lock()
			before := m.mayWork[row.n]
			m.mayWork[row.n] = before || !stale && r.State == wire.RunReady
			m.mu.Unlock()
			r, err = m.Start(ctx, id, wire.StartRun{Seen: r.Seen})
			if err != nil {
				m.mu.Lock()
				m.mayWork[row.n] = before
				m.mu.Unlock()
			}
			m.is(r, err)
		case what < 70:
			note("pause")
			r, err := m.Pause(ctx, id)
			m.is(r, err)
		case what < 80:
			note("resume")
			r, err := m.Resume(ctx, id)
			m.is(r, err)
		case what < 86:
			note("cancel")
			r, err := m.Cancel(ctx, id)
			if row, _ := m.runNow(ctx, id); err == nil && row.stage != stageEnded && row.stage != stageClosing {
				m.fail("%d goes on after a cancel: %+v", row.n, row)
			}
			m.is(r, err)
		case what < 92:
			note("choose")
			choice := "leave"
			if isRead {
				choice = "read"
			}
			r, err := m.Choose(ctx, id, wire.Choose{Group: "new", Choice: choice})
			m.is(r, err)
		case what < 96:
			note("the engine ends")
			m.end()
			m.mu.Lock()
			m.engine++
			m.mu.Unlock()
			m.opens()
		default:
			note("the engine crashes")
			m.mu.Lock()
			m.engine++
			clear(m.isBusy)
			m.mu.Unlock()
			m.stop() // what is at work never comes back, and nothing else begins
			synctest.Wait()
			gone = append(gone, m.Service)
			m.opens()
		}
		for _, id := range runs[max(0, len(runs)-3):] {
			m.is(m.Run(ctx, id))
		}
	}
	// In the end everything comes to its end, or to a plan.
	m.mu.Lock()
	m.isCalm = true
	m.mu.Unlock()
	for _, id := range runs {
		if _, err := m.Resume(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(30 * time.Minute)
	synctest.Wait()
	for _, id := range runs {
		if r := m.one(id); r.State != wire.RunEnded && r.State != wire.RunReady {
			m.fail("in the end, %s is %+v, %+v", id, r, r.Reason)
		}
	}
	if len(m.active)+len(m.turns) != 0 {
		m.fail("in the end, %d runs are at work, and %d have a turn", len(m.active), len(m.turns))
	}
	m.end()
	close(m.over)
	for _, s := range gone {
		_ = s.Close(ctx)
	}
}
