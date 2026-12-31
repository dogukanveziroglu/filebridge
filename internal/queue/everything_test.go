package queue

import (
	"context"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// pausesAll pauses everything until somebody ends it, or for some seconds.
func (b *bench) pausesAll(seconds int64) wire.Pause {
	b.t.Helper()
	is, err := b.PauseAll(b.t.Context(), wire.NewPause{Seconds: seconds})
	if err != nil || !is.Paused {
		b.t.Fatalf("%+v, %v", is, err)
	}
	return is
}

func (b *bench) goesOnWithAll() {
	b.t.Helper()
	if is, err := b.ResumeAll(b.t.Context()); err != nil || is.Paused {
		b.t.Fatalf("%+v, %v", is, err)
	}
}

// isQuiet makes sure that no server hears anything for a while.
func (b *bench) isQuiet(what string, d time.Duration) {
	b.t.Helper()
	synctest.Wait()
	b.files.set(func() { b.files.calls = nil })
	time.Sleep(d)
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	if len(b.files.calls) > 0 {
		b.t.Errorf("%s: the servers have heard %q", what, b.files.calls)
	}
}

// While everything is paused, nothing goes on and nothing is lost: a half stays, an attempt is not counted, and what is new waits too. After the end,
// also of a pause that has outlasted a crash, all of it goes on, but for what somebody has paused by itself.
func TestPauseForAll(t *testing.T) {
	t.Parallel()
	for _, crashes := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newHalfBench(t)
			b.files.servers[here].put("other", "other")
			b.files.servers[here].put("late", "late")
			apart := b.create("", at(there, ""), at(here, "other")).ID
			if _, err := b.Pause(t.Context(), apart); err != nil {
				t.Fatal(err)
			}
			id := b.create("", at(there, ""), at(here, "film")).ID
			before := b.halfway(id)
			var told []wire.Pause
			b.SubscribePause(func(is wire.Pause) { told = append(told, is) })
			b.pausesAll(0)
			late := b.create("", at(there, ""), at(here, "late")).ID
			w, listed := &waiting{}, make(chan error, 1)
			ctx := t.Context()
			if !crashes {
				go func() { listed <- b.lists(ctx, at(there, ""), w.waits) }()
			}
			b.isQuiet("a pause", 36*time.Hour)
			if crashes {
				b.crash()
				b.isQuiet("a pause after a crash", 36*time.Hour)
			}
			for _, id := range []string{id, late} {
				if tr := b.get(id); tr.State != wire.TransferWaiting || tr.Reason == nil || tr.Reason.Code != wire.CodePaused || !tr.Reason.Retryable {
					t.Errorf("%+v, %+v", tr, tr.Reason)
				}
			}
			if tr := b.get(id); tr.Bytes.Done < before.Bytes.Done {
				t.Errorf("%d bytes were done, and now %d", before.Bytes.Done, tr.Bytes.Done)
			}
			if tr := b.get(apart); tr.State != wire.TransferPaused {
				t.Errorf("what was paused by itself is %s", tr.State)
			}
			if item := b.items(id, "")[0]; item.Attempts != 0 || item.Error != nil || item.State != wire.ItemQueued {
				t.Errorf("%+v", item)
			}
			b.goesOnWithAll()
			b.finish(id)
			b.finish(late)
			if b.resumed() != 1 {
				t.Errorf("%d copies have gone on with their half", b.resumed())
			}
			if tr := b.get(apart); tr.State != wire.TransferPaused {
				t.Errorf("what was paused by itself is %s after the end", tr.State)
			}
			b.wantTree(there, map[string]string{"film": film, "late": "late"})
			if !crashes {
				if err := <-listed; err != nil || !slices.Equal(w.all(), []string{"paused", "goes on"}) {
					t.Errorf("a list of a run: %v, %q", err, w.all())
				}
				if len(told) != 2 || !told[0].Paused || told[1].Paused {
					t.Errorf("the clients have heard %+v", told)
				}
			}
		})
	}
}

// A list of a run that has begun is stopped, and made again afterwards. The run hears nothing of an error.
func TestPauseStopsAReach(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, w := newBench(t), &waiting{}
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				select {
				case <-time.After(time.Minute):
				case <-ctx.Done():
					return ctx.Err()
				}
				return nil
			}
		})
		done := make(chan error, 1)
		go func() { done <- b.lists(t.Context(), at(there, ""), w.waits) }()
		time.Sleep(30 * time.Second)
		b.pausesAll(3600)
		b.isQuiet("a pause", 50*time.Minute)
		if err := <-done; err != nil || !slices.Equal(w.all(), []string{"paused", "goes on"}) {
			t.Errorf("%v, %q", err, w.all())
		}
	})
}

// A pause ends when its time is over, also in the next engine. If the clock is set back, it lasts for its length once more and no year.
func TestPauseEnds(t *testing.T) {
	t.Parallel()
	const hour = 3600
	for name, test := range map[string]struct {
		does  func(b *bench)
		lasts time.Duration
	}{
		"by itself": {func(*bench) {}, time.Hour},
		"in the next engine": {func(b *bench) {
			time.Sleep(30 * time.Minute)
			b.crash()
		}, time.Hour},
		"while no engine runs": {func(b *bench) {
			b.close()
			time.Sleep(2 * time.Hour)
			b.open()
		}, 2 * time.Hour},
		"in the next engine, whose clock is a day behind": {func(b *bench) {
			b.exec("UPDATE pause SET since = since + 86400000, until = until + 86400000")
			time.Sleep(30 * time.Minute)
			b.crash()
		}, 90 * time.Minute},
		"with another end": {func(b *bench) {
			time.Sleep(30 * time.Minute)
			b.pausesAll(hour)
		}, 90 * time.Minute},
		"after the clock was set forward": {func(b *bench) {
			time.Sleep(10 * time.Minute)
			b.shiftsClock(24 * time.Hour)
		}, 11 * time.Minute},
		"after the clock was set back": {func(b *bench) {
			time.Sleep(30 * time.Minute)
			b.shiftsClock(-24 * time.Hour)
		}, 91 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[here].put("a", "a")
				began := time.Now()
				b.pausesAll(hour)
				id := b.create("", at(there, ""), at(here, "a")).ID
				test.does(b)
				b.until(id, "at its end", func(t wire.Transfer) bool {
					return t.State == wire.TransferFinished || time.Since(began) > 72*time.Hour
				})
				if took := time.Since(began); took < test.lasts-time.Minute || took > test.lasts+time.Minute {
					t.Errorf("the pause has lasted %s, want %s", took, test.lasts)
				}
				if n := b.count("SELECT count(*) FROM pause"); n != 0 {
					t.Errorf("the pause is over, and has %d rows", n)
				}
			})
		})
	}
}

// shiftsClock sets the clock on the wall, which the time of the test is not.
func (b *bench) shiftsClock(by time.Duration) {
	b.Service.mu.Lock()
	defer b.Service.mu.Unlock()
	b.Service.all.now = func() time.Time { return time.Now().Add(by) }
}

// Several pages press at the same moment. The last one counts, for the row and for the gate, and everybody has heard of it.
func TestPauseFromManyPages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		var mu sync.Mutex
		var told wire.Pause
		b.SubscribePause(func(is wire.Pause) {
			mu.Lock()
			defer mu.Unlock()
			told = is
		})
		for round := range 40 {
			var pages sync.WaitGroup
			for page := range 4 {
				pages.Go(func() {
					var err error
					if (round+page)%3 == 0 {
						_, err = b.ResumeAll(context.Background())
					} else {
						_, err = b.PauseAll(context.Background(), wire.NewPause{Seconds: int64(100 + round*4 + page)})
					}
					if err != nil {
						t.Error(err)
					}
				})
			}
			pages.Wait()
			mu.Lock()
			is, heard := b.Paused(), told
			mu.Unlock()
			if n := b.count("SELECT count(*) FROM pause WHERE until = ?", milliOf(is)); is.Paused != (n == 1) || !isSamePause(is, heard) {
				t.Fatalf("round %d: it is %+v, the clients have heard %+v, and the table has %d rows with that end", round, is, heard, n)
			}
			time.Sleep(time.Second)
		}
	})
}

func milliOf(is wire.Pause) int64 {
	if is.Until == nil {
		return 0
	}
	return is.Until.UnixMilli()
}

func TestPauseUntilATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		zone := time.FixedZone("there", 3*3600)
		b.Service.all.now = func() time.Time { return time.Now().In(zone) }
		is, err := b.PauseAll(t.Context(), wire.NewPause{Until: "08:00"})
		if err != nil || is.Until == nil || is.Until.In(zone).Format("15:04:05") != "08:00:00" || time.Until(*is.Until) <= 0 || time.Until(*is.Until) > 24*time.Hour {
			t.Errorf("%+v, %v", is, err)
		}
		for field, n := range map[string]wire.NewPause{"until": {Until: "24:00"}, "until ": {Until: "8:00"}, "until  ": {Until: "08:00", Seconds: 1}, "seconds": {Seconds: -1}, "seconds ": {Seconds: 8 * 24 * 3600}} {
			if _, err := b.PauseAll(t.Context(), n); wantCode(t, err, wire.CodeBadRequest).Details.Field != strings.TrimSpace(field) {
				t.Errorf("%+v: %v", n, err)
			}
		}
		if now := b.Paused(); !now.Until.Equal(*is.Until) {
			t.Errorf("a pause that was refused has changed %+v to %+v", is, now)
		}
	})
}

// If the pause cannot be written down, nothing is paused, and whoever has asked for it hears it. The same with its end.
func TestPauseOnAFullDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		full := func(what string) {
			b.exec("CREATE TRIGGER full BEFORE " + what + " ON pause BEGIN SELECT raise(ABORT, 'the disk is full'); END")
		}
		full("INSERT")
		if is, err := b.PauseAll(t.Context(), wire.NewPause{}); err == nil || is.Paused || b.Paused().Paused {
			t.Errorf("%+v, %v", is, err)
		}
		b.finish(b.create("", at(there, ""), at(here, "a")).ID)
		b.exec("DROP TRIGGER full")
		b.pausesAll(0)
		full("DELETE")
		if _, err := b.ResumeAll(t.Context()); err == nil || !b.Paused().Paused {
			t.Errorf("%v", err)
		}
		b.exec("DROP TRIGGER full")
		b.goesOnWithAll()
	})
}

// What programs save waits here, and they hear nothing of it. What they rename and delete goes on, also if the rest of a file is at the server that was
// just being sent.
func TestPauseWithPrograms(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() {
			p.files.servers[there].put("old", "old")
			p.files.hook = newHalfHook()
		})
		p.save("film", film, nil)
		for p.files.count("upload "+there) == 0 && len(p.partials()) == 0 {
			time.Sleep(time.Second)
		}
		p.pausesAll(0)
		p.save("note", "note", nil)
		p.save("note", "a newer note", nil)
		time.Sleep(3 * time.Hour)
		p.wantServer("in the pause", map[string]string{"old": "old"})
		if n := p.count("SELECT count(*) FROM items WHERE attempts > 0"); n != 0 {
			t.Errorf("%d files have lost an attempt", n)
		}
		if err := p.renames("old", "new"); err != nil {
			t.Errorf("a rename in the pause: %v", err)
		}
		p.wantServer("after a rename in the pause", map[string]string{"new": "old"})
		began := time.Now()
		if err := p.unlink("film"); err != nil {
			t.Errorf("a deletion in the pause: %v", err)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("a program has waited %s for a deletion", took)
		}
		p.goesOnWithAll()
		p.settled()
		p.wantServer("at the end", map[string]string{"new": "old", "note": "a newer note"})
		p.tidyAtLast(t)
	})
}

// The server has given a version its name, and all its answers are lost. Only its content says so, and nobody reads that in a pause. So the version is not
// given up before that: somebody who deletes the file would find it there again.
func TestPauseBeforeTheLastProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() { p.files.hashes = true; p.files.servers[there].put("note", "old") })
		lost := 0
		p.files.before("after replace", func() error {
			if lost++; lost == 1 {
				if _, err := p.PauseAll(context.Background(), wire.NewPause{}); err != nil {
					t.Error(err)
				}
			}
			if !p.Paused().Paused {
				return nil
			}
			return wire.Errorf(wire.CodeRemoteError, "lost")
		})
		p.save("note", "new", p.base("note"))
		time.Sleep(3 * time.Hour)
		if n := p.files.count("sha256 "); n != 0 || lost == 0 {
			t.Errorf("%d files were read in the pause, and %d answers are lost", n, lost)
		}
		p.wantList("in the pause", "queued note, waits: paused")
		p.isQuiet("as long as nobody can read it", time.Hour)
		p.goesOnWithAll()
		p.settled()
		p.wantServer("at the end", map[string]string{"note": "new", "trash: note": "old"})
		p.wantList("at the end")
		p.tidyAtLast(t)
	})
}

// A program saves a file that is just being sent, somebody pauses everything, and the program deletes the file. The rest of the first version is still at
// the server for a moment, and the program waits for that instead of hearing that somebody is in its way.
func TestPauseBetweenSaveAndDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() { p.files.hook = newHalfHook(); p.files.servers[there].put("film", "old") })
		p.files.waiting("discard ")
		p.save("film", film, p.base("film"))
		for len(p.partials()) == 0 {
			time.Sleep(time.Second)
		}
		p.save("film", "another one", p.base("film"))
		p.pausesAll(0)
		synctest.Wait()
		if err := p.unlink("film"); err != nil {
			t.Error(err)
		}
		p.goesOnWithAll()
		p.settled()
		p.wantServer("at the end", map[string]string{"trash: film": "old"})
	})
}

// pauser pauses everything at random moments of a random scenario, and lets it go on. It has a source of luck of its own, so that all else stays as it is
// without it. A nil one does nothing.
type pauser struct {
	random  *rand.Rand
	restart func() // ends an engine in good order and begins the next one, or nil
}

func newPauser(b *bench, seed uint64) *pauser {
	b.files.set(func() { b.files.inPause = b.sendsInAPause })
	return &pauser{random: rand.New(rand.NewPCG(seed, 77))}
}

// sendsInAPause makes sure that nothing is sent and no content is read while everything is paused.
func (b *bench) sendsInAPause(ctx context.Context, call string) {
	if !strings.HasPrefix(call, "upload ") && !strings.HasPrefix(call, "sha256 ") {
		return
	}
	b.files.mu.Lock()
	now := b.files.pausedNow
	b.files.mu.Unlock()
	if now != nil && now() && ctx.Err() == nil {
		b.t.Errorf("everything is paused, and a server hears %q", call)
	}
}

func (p *pauser) step(b *bench) (isChanged bool) {
	if p == nil || p.random.IntN(6) > 0 {
		return false
	}
	switch p.random.IntN(8) {
	case 0, 1:
		b.pausesAll(0)
	case 2, 3, 4:
		b.pausesAll(1 + p.random.Int64N(60))
	case 5: // the engine ends between the row and the gate
		if p.restart == nil {
			break
		}
		b.exec("INSERT INTO pause (n, since, until) VALUES (1, ?, 0) ON CONFLICT (n) DO NOTHING", time.Now().UnixMilli())
		p.restart()
		if !b.Paused().Paused {
			b.t.Error("the next engine does not know the pause")
		}
	default:
		b.goesOnWithAll()
	}
	return true
}

func (p *pauser) end(b *bench) {
	if p != nil {
		b.goesOnWithAll()
	}
}

// pausesAtRandom pauses everything beside a random scenario again and again for up to a minute, until the returned function is called. That is so in one
// of four, or in all of them with FILEBRIDGE_MODEL_PAUSES. The scenario knows nothing of it: whatever it wants comes later, and nothing else is different.
func (b *bench) pausesAtRandom(seed uint64) (stop func()) {
	if seed%4 != 3 && os.Getenv("FILEBRIDGE_MODEL_PAUSES") == "" {
		return func() {}
	}
	b.files.set(func() { b.files.inPause = b.sendsInAPause })
	random, over, ended := rand.New(rand.NewPCG(seed, 78)), make(chan struct{}), make(chan struct{})
	now := func() *Service {
		b.files.mu.Lock()
		defer b.files.mu.Unlock()
		return b.files.service
	}
	go func() {
		defer close(ended)
		for {
			select {
			case <-over:
				_, _ = now().ResumeAll(context.Background())
				return
			case <-time.After(time.Duration(random.IntN(40_000)) * time.Millisecond):
			}
			_, _ = now().PauseAll(context.Background(), wire.NewPause{Seconds: 1 + random.Int64N(60)}) // the engine can have ended just now
		}
	}()
	return func() { close(over); <-ended }
}
