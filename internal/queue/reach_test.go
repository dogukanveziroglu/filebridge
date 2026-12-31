package queue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// waiting has what a run has heard about waiting.
type waiting struct {
	mu   sync.Mutex
	said []string
}

func (w *waiting) waits(reason *wire.ErrorPayload) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if reason == nil {
		w.said = append(w.said, "goes on")
	} else {
		w.said = append(w.said, string(reason.Code))
	}
}

func (w *waiting) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.said)
}

// lists reads a folder as a run does it.
func (b *bench) lists(ctx context.Context, at wire.Location, waits func(*wire.ErrorPayload)) error {
	return b.Reach(ctx, at, waits, func(ctx context.Context) error {
		_, err := b.files.List(ctx, at)
		return err
	})
}

// A run waits for a server for as long as it takes, with the pauses of a step, and then goes on by itself. What it is told are the changes.
func TestReachWaitsForAServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, w := newBench(t), &waiting{}
		if err := b.lists(t.Context(), at(there, ""), w.waits); err != nil || len(w.all()) > 0 {
			t.Fatalf("got %v, %q", err, w.all())
		}
		b.files.set(func() { b.files.servers[there].down, b.files.calls = errDown, nil })
		done := make(chan error, 4)
		for range 4 { // so many lists at a time
			go func() { done <- b.lists(t.Context(), at(there, ""), w.waits) }()
		}
		time.Sleep(3 * time.Hour)
		if n := b.files.count("list"); n < 60 || n > 100 { // one of them asks every five minutes, and then looks at the root
			t.Errorf("%d calls in three hours", n)
		}
		if said := w.all(); !slices.Equal(said, []string{"remote_unreachable", "remote_unreachable", "remote_unreachable", "remote_unreachable"}) {
			t.Errorf("the run has heard %q", said)
		}
		b.files.set(func() { b.files.servers[there].down = nil })
		for range 4 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		if said := w.all(); len(said) != 8 || !slices.Equal(said[4:], []string{"goes on", "goes on", "goes on", "goes on"}) {
			t.Errorf("the run has heard %q", said)
		}
		if err := b.lists(t.Context(), at(there, "gone"), w.waits); wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("the answer of the server: %v", err)
		}
		if err := b.lists(t.Context(), at("c_9", ""), nil); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("no such connection: %v", err)
		}
	})
}

// An error that nobody knows can be that of one connection. So the call is made once more, and only then it is the answer. What the server says about a
// folder is an answer at once.
func TestReachTriesAnUnknownErrorOnceMore(t *testing.T) {
	for _, test := range []struct {
		code       wire.Code
		errors     int
		calls      int
		isAnswered bool
	}{{wire.CodeRemoteError, 1, 2, true}, {wire.CodeRemoteError, 5, 2, false}, {wire.CodeRemoteDenied, 1, 1, false}} {
		synctest.Test(t, func(t *testing.T) {
			b, w, failed := newBench(t), &waiting{}, 0
			b.files.before("list", func() error {
				if failed++; failed > test.errors {
					return nil
				}
				return wire.Errorf(test.code, "tls: received record with version 3030")
			})
			began := time.Now()
			err := b.lists(t.Context(), at(there, ""), w.waits)
			if took := time.Since(began); test.isAnswered != (err == nil) || err != nil && wire.CodeOf(err) != test.code || took > 2*firstPause {
				t.Errorf("%s, %d times: got %v after %v", test.code, test.errors, err, took)
			}
			if n := b.files.count("list"); n != test.calls || len(w.all()) > 0 {
				t.Errorf("%s, %d times: %d calls, want %d, and the run has heard %q", test.code, test.errors, n, test.calls, w.all())
			}
		})
	}
}

// After a sleep of the computer the run asks at once.
func TestReachAfterASleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].down = errDown
		done := make(chan error, 1)
		go func() { done <- b.lists(t.Context(), at(there, ""), nil) }()
		time.Sleep(time.Hour)
		b.files.set(func() { b.files.servers[there].down = nil })
		woke := time.Now()
		b.Awake()
		if err := <-done; err != nil || time.Since(woke) > time.Second {
			t.Errorf("got %v after %v", err, time.Since(woke))
		}
	})
}

// A wrong password is sent once, whoever asks: the lists of a run, a part of it, a program in a volume. When the user has given another one, one of
// them tries that for all.
func TestReachSendsAWrongPasswordOnce(t *testing.T) {
	for _, isRight := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newRunBench(t)
			b.b.put("b/x", "x")
			sent, isWrong := 0, true
			signIn := func(call string) error {
				b.files.mu.Lock()
				hasAsked := strings.Contains(call, " c_2:") && isWrong
				if hasAsked {
					sent++
				}
				b.files.mu.Unlock()
				time.Sleep(200 * time.Millisecond)
				if hasAsked {
					return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
				}
				return nil
			}
			b.files.hook = func(_ context.Context, call string) error { return signIn(call) }
			id := b.add(partOf(wire.OperationDelete, b.goes(1, "x", "")))
			w, done, asked := &waiting{}, make(chan error, 4), make(chan error, 1)
			for i := range 4 {
				go func() { done <- b.lists(t.Context(), at(other, ""), w.waits) }()
				if i == 1 {
					go func() {
						asked <- b.Ask(t.Context(), at(other, ""), func(ctx context.Context) error {
							_, err := b.files.List(ctx, at(other, ""))
							return err
						})
					}()
				}
			}
			if err := <-asked; wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
				t.Errorf("the program got %v", err)
			}
			time.Sleep(24 * time.Hour)
			b.files.set(func() {
				if sent != 1 {
					t.Errorf("the password was sent %d times", sent)
				}
				sent, isWrong = 0, !isRight
			})
			if said := w.all(); !slices.Equal(said, []string{"remote_auth_failed", "remote_auth_failed", "remote_auth_failed", "remote_auth_failed"}) {
				t.Errorf("the run has heard %q", said)
			}
			b.Changed(other)
			time.Sleep(time.Hour)
			if !isRight {
				b.files.set(func() {
					if sent != 1 {
						t.Errorf("the second one was sent %d times", sent)
					}
					isWrong = false
				})
				b.Changed(other)
			}
			for range 4 {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
			if r := b.take(id)[1]; r.State != wire.ItemDone {
				t.Errorf("got %+v, %+v", r, r.Error)
			}
		})
	}
}

// If only one folder gives no answer, that is no reason to wait for ever, and the gate stays open for all others.
func TestReachAFolderThatIsSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, w := newBench(t), &waiting{}
		b.files.servers[there].put("dead/", "")
		b.files.servers[there].put("fine/", "")
		b.files.before("list c_1:dead", func() error { return wire.Errorf(wire.CodeRemoteTimeout, "no answer") })
		began, done := time.Now(), make(chan error, 1)
		go func() { done <- b.lists(t.Context(), at(there, "dead"), w.waits) }()
		time.Sleep(20 * time.Second)
		if err := b.lists(t.Context(), at(there, "fine"), nil); err != nil {
			t.Error(err)
		}
		if err := <-done; wire.CodeOf(err) != wire.CodeRemoteTimeout || time.Since(began) > time.Minute {
			t.Errorf("got %v after %v", err, time.Since(began))
		}
		if n := b.files.count("list c_1:dead"); n < 3 || n > 4 {
			t.Errorf("%d calls", n)
		}
		if said := w.all(); !slices.Equal(said, []string{"remote_timeout", "goes on"}) {
			t.Errorf("the run has heard %q", said)
		}
	})
}

// A call that takes long has no limit. If it says that it goes on, nobody waits for its end.
func TestReachTakesLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		done, names := make(chan error, 1), int64(0)
		ctx := WithNews(t.Context(), func(soFar int64) { names = soFar })
		go func() {
			done <- b.Reach(ctx, at(there, ""), nil, func(ctx context.Context) error {
				for i := range 60 {
					time.Sleep(10 * time.Second)
					NewsOf(ctx)(int64(i))
				}
				return ctx.Err()
			})
		}()
		time.Sleep(11 * time.Second)
		began := time.Now()
		if err := b.lists(t.Context(), at(there, ""), nil); err != nil || time.Since(began) > 0 {
			t.Errorf("another list: %v after %v", err, time.Since(began))
		}
		if err := <-done; err != nil || names != 59 {
			t.Errorf("got %v with %d names", err, names)
		}
	})
}

// After an outage, one call tries the gate, and it can be a list that takes an hour. Its first names open the gate for all others, also if whoever has
// made the call wants to hear of them only inside of it.
func TestReachOpensTheGateWithItsNews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("x", "x")
		b.files.servers[there].down = errDown
		done, heard := make(chan error, 1), int64(0)
		go func() {
			done <- b.Reach(t.Context(), at(there, ""), nil, func(ctx context.Context) error {
				if _, err := b.files.List(ctx, at(there, "")); err != nil {
					return err
				}
				ctx = WithNews(ctx, func(soFar int64) { heard = soFar })
				for i := range 360 {
					time.Sleep(10 * time.Second)
					NewsOf(ctx)(int64(i))
				}
				return nil
			})
		}()
		time.Sleep(time.Second)
		id := b.remove(at(there, "x")).ID
		time.Sleep(10 * time.Minute)
		b.files.set(func() { b.files.servers[there].down = nil })
		back := time.Now()
		b.finish(id)
		if waited := time.Since(back); waited > 5*time.Minute {
			t.Errorf("somebody has waited %v for a server that was there", waited)
		}
		if err := <-done; err != nil || heard != 359 {
			t.Errorf("got %v, and heard of %d names", err, heard)
		}
	})
}

// rclone can still be at a call for which nobody waits any more. What that says then does not mean that the next one goes on.
func TestReachHearsNothingLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, w := newBench(t), &waiting{}
		heard, calls, done := int64(0), 0, make(chan error, 1)
		ctx := WithNews(t.Context(), func(soFar int64) { heard = soFar })
		go func() {
			done <- b.Reach(ctx, at(there, ""), w.waits, func(ctx context.Context) error {
				if calls++; calls > 3 {
					return nil
				}
				go func() {
					time.Sleep(time.Second)
					NewsOf(ctx)(7)
				}()
				return errDown
			})
		}()
		if err := <-done; err != nil || heard != 0 {
			t.Errorf("got %v, and heard of %d names", err, heard)
		}
		if said := w.all(); !slices.Equal(said, []string{"remote_unreachable", "goes on"}) {
			t.Errorf("the run has heard %q", said)
		}
	})
}

// The end of its context ends it at once, whatever it is doing, and so does the end of the engine.
func TestReachEnds(t *testing.T) {
	for _, isDown := range []bool{true, false} {
		for _, isClosed := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				if isDown {
					b.files.servers[there].down = errDown
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					done <- b.Reach(ctx, at(there, ""), nil, func(ctx context.Context) error {
						if _, err := b.files.List(ctx, at(there, "")); err != nil {
							return err
						}
						<-ctx.Done()
						return wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
					})
				}()
				time.Sleep(time.Minute)
				ended := time.Now()
				if isClosed {
					if err := b.Close(context.Background()); err != nil {
						t.Error(err)
					}
				} else {
					cancel()
				}
				err := <-done
				if time.Since(ended) > 0 || isClosed && wire.CodeOf(err) != wire.CodeEngineStopping || !isClosed && !errors.Is(err, context.Canceled) {
					t.Errorf("down: %v, closed: %v, got %v after %v", isDown, isClosed, err, time.Since(ended))
				}
				b.mu.Lock()
				for r := range b.runs {
					t.Errorf("a step is left: %+v", r)
				}
				b.mu.Unlock()
			})
		}
	}
}

// A server that has no connection for one more list lets it wait until another one has ended, and is not taken for one that is away.
func TestReachWithoutRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		busy := 0
		b.files.hook = func(_ context.Context, call string) error {
			if !strings.HasPrefix(call, "list c_1:") {
				return nil
			}
			b.files.mu.Lock()
			if busy == 2 {
				b.files.mu.Unlock()
				return wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("too many connections")})
			}
			busy++
			b.files.mu.Unlock()
			time.Sleep(time.Minute)
			b.files.set(func() { busy-- })
			return nil
		}
		done, began := make(chan error, 4), time.Now()
		if err := b.lists(t.Context(), at(there, ""), nil); err != nil {
			t.Fatal(err)
		}
		for i := range 4 {
			go func() { time.Sleep(time.Duration(i) * time.Second); done <- b.lists(t.Context(), at(there, ""), nil) }()
		}
		for range 4 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		if took := time.Since(began); took > 5*time.Minute {
			t.Errorf("it took %v", took)
		}
		b.mu.Lock()
		if g := b.gates[there]; g != nil {
			t.Errorf("the server counts as away: %+v", g.reason)
		}
		b.mu.Unlock()
	})
}

// Whatever only the user can do, the run goes on as soon as it is done.
func TestReachWaitsForTheUser(t *testing.T) {
	for name, test := range map[string]struct {
		code wire.Code
		do   func(b *bench)
	}{
		"a new password":  {wire.CodeRemoteAuthFailed, func(b *bench) { b.Changed(there) }},
		"a server key":    {wire.CodeTrustRequired, func(b *bench) { b.Recheck() }},
		"a locked store":  {wire.CodeStoreLocked, func(b *bench) { b.StoreOpened() }},
		"a check of it":   {wire.CodeRemoteAuthFailed, func(b *bench) { b.Works(there) }},
		"a mount of it":   {wire.CodeRemoteUnreachable, func(b *bench) { b.Keep(at(there, ""))() }},
		"its next minute": {wire.CodeRemoteUnreachable, func(*bench) {}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, w := newBench(t), &waiting{}
				err := wire.Errorf(test.code, "not yet")
				b.files.before("list", func() error { return err })
				done := make(chan error, 1)
				go func() { done <- b.lists(t.Context(), at(there, ""), w.waits) }()
				time.Sleep(time.Hour)
				if said := w.all(); !slices.Equal(said, []string{string(test.code)}) {
					t.Errorf("the run has heard %q", said)
				}
				b.files.set(func() { b.files.hook = nil })
				began := time.Now()
				test.do(b)
				if err := <-done; err != nil || time.Since(began) > longestPause {
					t.Errorf("got %v after %v", err, time.Since(began))
				} else if took := time.Since(began); took > time.Second && test.code != wire.CodeRemoteUnreachable {
					t.Errorf("it took %v", took)
				}
			})
		})
	}
}
