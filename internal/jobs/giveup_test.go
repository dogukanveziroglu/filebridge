package jobs

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Nothing gives up a server by itself. A cancelled run waits for its answer for as long as it takes, says for whom and since when, and is in the way of its job
// until then. Only somebody who knows that the server never comes back can end that, and what they have said holds, also if the engine ends just then.
func TestServiceGiveUp(t *testing.T) {
	serviceTest(t, "a run that waits", func(t *testing.T, p *servicePlay) {
		shut := &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "no route"}
		p.stands(stageWorking)
		p.log.set("work", func(ctx context.Context, run int64) error {
			p.waitsFor(run, nil, shut)
			return serviceWaits(ctx, run)
		})
		isCrash := true
		p.log.set("takeBack", func(ctx context.Context, run int64) error {
			if !p.row().givesUp || isCrash {
				p.waitsFor(run, nil, &wire.ErrorPayload{Code: wire.CodeInUse, Message: "it can still be at work"})
				return serviceWaits(ctx, run)
			}
			return nil
		})
		p.queue.unanswered = &wire.Unanswered{Servers: []string{"b"}, Renames: 3, Deletions: 2}
		p.begin()
		began := time.Now()
		time.Sleep(time.Hour)
		if r, err := p.GiveUp(t.Context(), p.run.id); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("a run that works is given up: %+v, %v", r, err)
		}
		if r := p.one(p.run.id); r.Unanswered != nil {
			t.Errorf("a run that works asks what shall become of %+v", r.Unanswered)
		}
		if _, err := p.Cancel(t.Context(), p.run.id); err != nil {
			t.Fatal(err)
		}
		waits := func(when string) {
			t.Helper()
			r := p.one(p.run.id)
			if r.State != wire.RunWorking || r.Unanswered == nil || r.Unanswered.Renames != 3 || !slices.Equal(r.Unanswered.Servers, []string{"b"}) ||
				r.WaitsSince == nil || !r.WaitsSince.Equal(began) || r.Reason == nil || r.Reason.Code != wire.CodeInUse {
				t.Errorf("%s: %+v, for %+v since %v", when, r, r.Unanswered, r.WaitsSince)
			}
		}
		waits("after the end")
		time.Sleep(100 * 24 * time.Hour)
		waits("months later")
		p.end()
		p.next()
		synctest.Wait()
		waits("after a restart")
		if err := p.Remove(t.Context(), p.job.id); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("the job goes, although something of it can still be at work: %v", err)
		}

		if r, err := p.GiveUp(t.Context(), p.run.id); err != nil || r.State != wire.RunWorking {
			t.Errorf("before its parts are back: %+v, %v", r, err)
		}
		p.end() // the engine ends before the parts are back
		isCrash = false
		p.next()
		synctest.Wait()
		for range 2 { // a second time changes nothing
			if r, err := p.GiveUp(t.Context(), p.run.id); err != nil || r.State != wire.RunEnded || r.Result != wire.ResultCancelled || r.Unanswered != nil || r.WaitsSince != nil {
				t.Errorf("at the end: %+v, %v", r, err)
			}
		}
		if err := p.Remove(t.Context(), p.job.id); err != nil {
			t.Error(err)
		}
		p.end()
	})
	serviceTest(t, "a plan", func(t *testing.T, p *servicePlay) {
		p.has(aCopy("x"))
		p.begin()
		synctest.Wait()
		if r, err := p.GiveUp(t.Context(), p.run.id); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("got %+v, %v", r, err)
		}
		p.end()
	})
}

// The parts are given up in the transaction in which they come back, and only if somebody has said so. What the queue does not know has failed, with the reason
// of the queue, and nobody is told to put something back of which nobody knows whether it is in the trash.
func TestWorkGivenUp(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.puts("gone", "room/in", "kept")
	b.knows()
	b.a.drop("a/gone")
	b.a.drop("a/room")
	b.plans()
	b.q.waits = true
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- b.work(ctx, b.run.n) }()
	b.has(1)
	stop()
	<-ended
	b.q.untaken = wire.Errorf(wire.CodeInUse, "a rename is still on its way")
	b.q.ends = func(string) *queue.Result {
		return &queue.Result{State: wire.ItemFailed, Error: &wire.ErrorPayload{Code: wire.CodeRemoteError, Message: "nobody knows it"}, Trash: "x_1", IsUnclear: true}
	}
	set := func(what string) {
		write(t, b.DB, func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE runs SET "+what+" WHERE n = ?", b.run.n)
			return err
		})
	}
	set("stage = 'closing', result = 'cancelled'")
	ctx, stop = context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	if err := b.takeBack(ctx, b.run.n); err == nil || len(b.q.given) > 0 {
		t.Fatalf("it is back although nobody has said that: %v, %q", err, b.q.given)
	}
	if r, err := b.Run(t.Context(), b.run.id); err != nil || r.Unanswered == nil || r.Unanswered.Deletions != 1 {
		t.Errorf("the question is about %+v, %v", r.Unanswered, err)
	}
	set("gives_up = 1")
	if err := b.takeBack(t.Context(), b.run.n); err != nil || len(b.q.given) != 1 {
		t.Fatalf("got %v, and given up is %q", err, b.q.given)
	}
	b.wantStates(map[string]string{"gone": "failed x_1", "room": "failed x_1", "room/in": "failed x_1"})
	page, err := b.Entries(t.Context(), b.run.id, Filter{})
	for _, e := range page.Entries {
		if e.State != entryFailed || e.Trash != "" || e.Error == nil || e.Error.Message != "nobody knows it" {
			t.Errorf("%s says %+v, and the trash %q", e.Path, e.Error, e.Trash)
		}
	}
	if err != nil || len(page.Entries) < 2 {
		t.Errorf("the entries are %+v, %v", page.Entries, err)
	}
}
