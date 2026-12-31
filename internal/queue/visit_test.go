package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about the gates together with the core of the volumes, in front of the same servers as the transfers.

// visited is what a volume needs from the fake servers.
type visited struct{ *fakeFiles }

func (f visited) Room(at wire.Location) volume.Room {
	return volume.Room{Connection: at.Connection, Streams: 8, Lists: 4}
}

func (f visited) Whole(context.Context, wire.Location, int64) ([]byte, wire.Entry, error) {
	panic("every file has a size")
}

func (f visited) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	_, err := f.begin(ctx, "space", at)
	if err == nil {
		f.mu.Unlock()
	}
	return wire.Space{}, err
}

func (f visited) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	v, err := f.begin(ctx, "open", at)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	defer f.mu.Unlock()
	now, found := v.entry(at.Path)
	switch {
	case !found:
		return nil, now, missing(at.Path)
	case *now.Size != *seen.Size || !now.MTime.Equal(*seen.MTime):
		return nil, now, wire.Errorf(wire.CodeChanged, "changed")
	}
	s := &visitedStream{files: f.fakeFiles, at: at, text: v.files[at.Path].text[from:], rests: make(chan struct{})}
	s.ctx, s.stop = context.WithCancel(context.Background())
	return s, now, nil
}

// visitedStream asks the server for each part of 4 bytes.
type visitedStream struct {
	files *fakeFiles
	at    wire.Location
	text  string
	ctx   context.Context
	stop  func()
	rests chan struct{}
	once  sync.Once
}

func (s *visitedStream) Read(p []byte) (int, error) {
	if s.text == "" {
		s.Rest()
		return 0, io.EOF
	}
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	if _, err := s.files.goOn(ctx, "part "+s.at.Connection+":"+s.at.Path, s.at); err != nil {
		return 0, err
	}
	s.files.mu.Unlock()
	n := copy(p, s.text[:min(len(s.text), partSize)])
	s.text = s.text[n:]
	return n, nil
}
func (s *visitedStream) Rest()                  { s.once.Do(func() { close(s.rests) }) }
func (s *visitedStream) Rests() <-chan struct{} { return s.rests }
func (s *visitedStream) Close() error           { s.stop(); s.Rest(); return nil }

// visits is a bench with a volume of a whole connection.
type visits struct {
	*bench
	common *volume.Common
	volume.View
	hangs map[string]chan struct{} // the calls that get no answer, by their beginning
	takes time.Duration            // each call
}

func newVisits(t *testing.T) *visits {
	b := &visits{bench: newBench(t, "c_1", "c_2"), hangs: map[string]chan struct{}{}}
	b.files.hook = func(ctx context.Context, call string) error {
		b.files.mu.Lock()
		var hangs chan struct{}
		for some, until := range b.hangs {
			if strings.HasPrefix(call, some) {
				hangs = until
			}
		}
		takes := b.takes
		b.files.mu.Unlock()
		time.Sleep(takes)
		if hangs == nil {
			return nil
		}
		// As the backends do: a list can go on for longer.
		limit := 30 * time.Second
		if strings.HasPrefix(call, "list ") {
			limit = 150 * time.Second
		}
		select {
		case <-hangs:
			return nil
		case <-ctx.Done():
			return wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
		case <-time.After(limit):
			return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
		}
	}
	b.mount()
	t.Cleanup(func() {
		b.common.Close()
		time.Sleep(10 * time.Minute)
	})
	return b
}

// mount makes a volume with the gates of the queue that runs.
func (b *visits) mount() {
	b.common = volume.NewCommon(visited{b.files}, b.Service)
	b.View = volume.NewView(b.common, at("c_1", ""), func(name string) string { return name }, func(string) {})
}

// allCalls are the beginnings of all calls to a server. Its root is asked with "folder c_1:".
var allCalls = []string{"stat c_1:", "list c_1:", "folder c_1:", "look c_1:", "open c_1:", "part c_1:", "space c_1:", "upload c_1:", "names c_1"}

func (b *visits) freeze(calls ...string) {
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	for _, call := range calls {
		b.hangs[call] = make(chan struct{})
	}
}

// comesBack lets new calls through. Those from before never get an answer, as over a connection that is dead.
func (b *visits) comesBack() {
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	clear(b.hangs)
}

func (b *visits) down(err error) { b.files.set(func() { b.files.servers["c_1"].down = err }) }

func (b *visits) count(prefix string) (n int) {
	b.files.set(func() {
		for _, call := range b.files.calls {
			if strings.HasPrefix(call, prefix) {
				n++
			}
		}
	})
	return n
}

func (b *visits) ls(path string) error {
	_, err := b.View.List(b.t.Context(), volume.Node{Path: path, Kind: wire.Folder})
	return err
}

// cat reads a file whose name was found before.
func (b *visits) cat(n volume.Node) (string, error) {
	r, err := b.View.Open(b.t.Context(), n)
	if err != nil {
		return "", err
	}
	defer r.Close()
	p := make([]byte, n.Size)
	got, err := r.ReadAt(b.t.Context(), p, 0)
	return string(p[:got]), err
}

func (b *visits) find(path string) volume.Node {
	b.t.Helper()
	dir, name := split(path)
	n, err := b.View.Look(b.t.Context(), volume.Node{Path: dir, Kind: wire.Folder}, name)
	if err != nil {
		b.t.Fatalf("%s: %v", path, err)
	}
	return n
}

// within fails if something takes longer. It returns the error.
func (b *visits) within(limit time.Duration, what string, do func() error) error {
	b.t.Helper()
	before := time.Now()
	err := do()
	if took := time.Since(before); took > limit {
		b.t.Errorf("%s took %v: %v", what, took, err)
	}
	return err
}

func (b *visits) isShut() bool { return b.Shut(at("c_1", "")) != nil }

// Fifty programs begin to read right after the start of the engine, and the password is wrong. Some servers lock an account after a few
// of those.
func TestVisitPasswordIsSentOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.takes = 100 * time.Millisecond
		for i := range 50 {
			b.files.servers["c_1"].put(fmt.Sprintf("d%d/a", i), "text")
		}
		wrong := wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
		b.down(wrong)
		look := func() {
			var all sync.WaitGroup
			for i := range 50 {
				all.Go(func() {
					for range 5 {
						if err := b.ls(fmt.Sprintf("d%d", i)); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
							t.Errorf("got %v", err)
						}
						time.Sleep(time.Second)
					}
				})
			}
			all.Wait()
		}
		look()
		if n := b.count(""); n != 1 {
			t.Errorf("the password was sent %d times", n)
		}
		done := b.Keep(at("c_1", ""))
		defer done()
		time.Sleep(24 * time.Hour)
		if n := b.count(""); n != 1 {
			t.Errorf("a day later the password was sent %d times", n)
		}
		b.Changed("c_1") // to another wrong one
		look()
		if n := b.count(""); n != 2 {
			t.Errorf("both were sent %d times", n)
		}
		b.down(nil)
		b.Changed("c_1")
		time.Sleep(time.Second)
		if b.isShut() {
			t.Error("nobody has tried the right one")
		}
		if err := b.ls("d1"); err != nil {
			t.Error(err)
		}
		// Also if nobody but a program tries, right after the last one.
		done()
		b.down(wrong)
		for range 2 {
			if err := b.ls("d2"); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
				t.Errorf("got %v", err)
			}
			b.Changed("c_1")
		}
		if err := b.ls("d2"); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("got %v", err)
		}
		b.down(nil)
		b.Changed("c_1")
		if err := b.ls("d2"); err != nil {
			t.Errorf("right after the new password: %v", err)
		}
	})
}

// What has signed in before the user types a new password, or mounts something, says nothing about the password of that moment. If it opened
// the gate, all programs would send a wrong one at the same time. The same holds after a new key of the server: nobody has sent it the
// password yet.
func TestVisitNewPasswordBesideOldCalls(t *testing.T) {
	question := &wire.Error{Code: wire.CodeTrustRequired, Message: "new key", Details: &wire.Details{Challenge: &wire.Challenge{ExpiresAt: time.Now().Add(time.Hour)}}}
	for name, test := range map[string]struct {
		at     string // the call that goes on right after the change, and the how manyth with this name
		number int
		begin  func(b *visits)
	}{
		"a film":              {"part c_1:film", 3, func(b *visits) { film := b.find("film"); go func() { _, _ = b.cat(film) }() }},
		"a list":              {"list c_1:slow", 1, func(b *visits) { go func() { _ = b.ls("slow") }() }},
		"the bytes of a copy": {"upload c_2:film", 4, func(b *visits) { b.create("", at("c_2", ""), at("c_1", "film")) }},
		"the end of a copy":   {"after upload c_2:film", 1, func(b *visits) { b.create("", at("c_2", ""), at("c_1", "film")) }},
	} {
		run := func(t *testing.T, change string) {
			synctest.Test(t, func(t *testing.T) {
				b := newVisits(t)
				b.files.servers["c_1"].put("film", strings.Repeat("text", 100))
				b.files.servers["c_1"].put("slow/a", "text")
				for i := range 50 {
					b.files.servers["c_1"].put(fmt.Sprintf("d%d/a", i), "text")
				}
				var isNew, asks atomic.Bool
				var sent, number atomic.Int32
				isThere, goesOn := make(chan struct{}), make(chan struct{})
				b.files.set(func() {
					b.files.hook = func(_ context.Context, call string) error {
						if call == test.at && number.Add(1) == int32(test.number) {
							close(isThere)
							<-goesOn
						} else if strings.HasPrefix(call, "part ") {
							time.Sleep(500 * time.Millisecond)
						} else if asks.Load() && strings.Contains(call, " c_1:") {
							return question
						} else if isNew.Load() && strings.Contains(call, " c_1:") {
							sent.Add(1)
							time.Sleep(3 * time.Second)
							return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
						}
						return nil
					}
				})
				test.begin(b)
				<-isThere
				if change == "a new server key" {
					asks.Store(true)
					if err := b.ls("d0"); wire.CodeOf(err) != wire.CodeTrustRequired {
						t.Errorf("got %v", err)
					}
					asks.Store(false)
				}
				isNew.Store(true)
				switch change {
				case "a mount":
					b.t.Cleanup(b.Keep(at("c_1", "docs")))
				case "a new password":
					b.Changed("c_1")
					b.common.Forget("c_1")
				case "a new server key":
					b.Recheck()
					b.common.Forget("c_1")
				}
				var all sync.WaitGroup
				for i := range 50 {
					all.Go(func() {
						if err := b.ls(fmt.Sprintf("d%d", i)); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
							t.Errorf("got %v", err)
						}
					})
				}
				time.Sleep(time.Second)
				close(goesOn)
				all.Wait()
				time.Sleep(time.Minute)
				if n := sent.Load(); n != 1 {
					t.Errorf("the new password was sent %d times", n)
				}
				if reason := b.Shut(at("c_1", "")); reason == nil || reason.Code != wire.CodeRemoteAuthFailed {
					t.Errorf("the gate says %+v", reason)
				}
			})
		}
		for _, change := range []string{"a mount", "a new password", "a new server key"} {
			t.Run(name+" and "+change, func(t *testing.T) { run(t, change) })
		}
	}
}

// The server was away, and the user has typed a new password meanwhile. A volume and a copy wait for it. The try for the volume sends the
// password, and the server takes its time to refuse it.
func TestVisitNewPasswordWhileAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("d/a", "text")
		var isBack atomic.Bool
		var sent atomic.Int32
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if !strings.Contains(call, " c_1:") {
					return nil
				}
				if !isBack.Load() {
					return errUnreachable
				}
				sent.Add(1)
				time.Sleep(3 * time.Second)
				return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
			}
		})
		defer b.Keep(at("c_1", ""))()
		b.create("", at("c_2", ""), at("c_1", "d/a"))
		time.Sleep(time.Minute)
		isBack.Store(true)
		b.Changed("c_1")
		b.common.Forget("c_1")
		go func() { _ = b.ls("d") }()
		time.Sleep(10 * time.Minute)
		if n := sent.Load(); n != 1 {
			t.Errorf("the new password was sent %d times", n)
		}
	})
}

// The server loses all connections right after the user has typed a new password. The calls from before are not made once more with that one,
// and their errors do not take the place of the try that is on its way.
func TestVisitNewPasswordWhileCallsAreLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		for i := range 3 { // there are four places for lists
			b.files.servers["c_1"].put(fmt.Sprintf("d%d/a", i), "text")
		}
		if err := b.ls(""); err != nil {
			t.Fatal(err)
		}
		var isNew atomic.Bool
		var sent atomic.Int32
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if isNew.Load() {
					sent.Add(1)
					time.Sleep(3 * time.Second)
					return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
				}
				time.Sleep(2 * time.Second)
				return errUnreachable
			}
		})
		for i := range 3 {
			go func() {
				time.Sleep(time.Duration(i) * 100 * time.Millisecond)
				_ = b.ls(fmt.Sprint("d", i))
			}()
		}
		time.Sleep(time.Second)
		isNew.Store(true)
		b.Changed("c_1")
		b.common.Forget("c_1")
		go func() { _ = b.ls("") }()
		time.Sleep(10 * time.Minute)
		if n := sent.Load(); n != 1 {
			t.Errorf("the new password was sent %d times", n)
		}
	})
}

// A film has the last connection of the server. A copy waits for that and does not fail, however long the film is, and the programs do not
// hear of it.
func TestVisitFilmHasTheLastConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("film", strings.Repeat("text", 200))
		b.files.servers["c_1"].put("docs/a", "text")
		film := b.find("film")
		var runs atomic.Bool
		refused := 0
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if strings.HasPrefix(call, "part ") {
					time.Sleep(9 * time.Second)
				} else if strings.HasPrefix(call, "upload c_2:") && runs.Load() {
					refused++
					return wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("421 too many connections")})
				}
				return nil
			}
		})
		runs.Store(true)
		began, ended := time.Now(), make(chan error, 1)
		go func() {
			_, err := b.cat(film)
			runs.Store(false)
			ended <- err
		}()
		time.Sleep(10 * time.Second)
		tr := b.create("", at("c_2", ""), at("c_1", "docs/a"))
		for runs.Load() {
			if err := b.ls("docs"); err != nil || b.isShut() {
				t.Fatalf("after %v, a program gets %v", time.Since(began), err)
			}
			time.Sleep(time.Second)
		}
		if err := <-ended; err != nil {
			t.Errorf("the film: %v", err)
		}
		length := time.Since(began)
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || length < 10*time.Minute || time.Since(began)-length > longestPause {
			t.Errorf("got %+v, %v after a film of %v", tr.Files, time.Since(began)-length, length)
		}
		if refused < 4 || refused > 40 { // each pause is longer than the one before
			t.Errorf("the server was asked %d times during the film", refused)
		}
	})
}

// The server gets a new key while a film runs over a connection from before. The film does not answer the question about the key.
func TestVisitNewServerKeyBesideAFilm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("film", strings.Repeat("text", 1000))
		film := b.find("film")
		b.files.servers["c_1"].put("docs/a", "text")
		question := &wire.Error{Code: wire.CodeTrustRequired, Message: "new key", Details: &wire.Details{Challenge: &wire.Challenge{ExpiresAt: time.Now().Add(10 * time.Minute)}}}
		var hasNewKey atomic.Bool
		var asked, turned atomic.Int32
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				switch {
				case strings.HasPrefix(call, "part "):
					time.Sleep(250 * time.Millisecond)
				case hasNewKey.Load():
					asked.Add(1)
					return question
				}
				return nil
			}
		})
		ended := make(chan error, 1)
		go func() {
			got, err := b.cat(film)
			if err == nil && len(got) != 4000 {
				err = fmt.Errorf("%d bytes", len(got))
			}
			ended <- err
		}()
		time.Sleep(5 * time.Second)
		hasNewKey.Store(true)
		if err := b.ls("docs"); wire.CodeOf(err) != wire.CodeTrustRequired {
			t.Errorf("got %v", err)
		}
		b.Watch(func() { turned.Add(1) })
		for range 60 {
			if err := b.ls("docs"); wire.CodeOf(err) != wire.CodeTrustRequired {
				t.Errorf("got %v", err)
			}
			time.Sleep(time.Second)
		}
		if asked.Load() != 1 || turned.Load() != 0 {
			t.Errorf("the server was asked %d times, and the gate has turned %d times", asked.Load(), turned.Load())
		}
		if err := <-ended; err != nil {
			t.Errorf("the film: %v", err)
		}
		// The answer of the user counts for all.
		hasNewKey.Store(false)
		b.Recheck()
		if err := b.ls("docs"); err != nil || b.isShut() {
			t.Errorf("after the answer: %v", err)
		}
	})
}

// While a copy is compared at its target, its source says nothing. So that is no sign of life of the source, whose programs would all wait
// for 30 seconds. The same is true for a copy that is found at the target, of which all bytes are there with the first news.
func TestVisitFrozenSourceOfACopy(t *testing.T) {
	size := int64(4)
	t.Run("read back", func(t *testing.T) { frozenSourceOfACopy(t, "after upload c_2:large", nil, 0) })
	t.Run("found", func(t *testing.T) { frozenSourceOfACopy(t, "upload c_2:large", &size, 10*time.Second) })
}

func frozenSourceOfACopy(t *testing.T, when string, size *int64, after time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("large", "text")
		b.files.servers["c_1"].put("d/a", "text")
		if err := b.ls(""); err != nil {
			t.Fatal(err)
		}
		hook := b.files.hook
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				if call == when { // as if somebody read the copy back
					b.Service.mu.Lock()
					var r *run
					for is := range b.runs {
						if is.kind == uploading {
							r = is
						}
					}
					b.Service.mu.Unlock()
					time.Sleep(after)
					for range 100 {
						b.progress(r, size, Progress{State: wire.ItemVerifying})
						time.Sleep(time.Second)
					}
				}
				return hook(ctx, call)
			}
		})
		tr := b.create("", at("c_2", ""), at("c_1", "large"))
		for b.count("upload c_2:") == 0 {
			time.Sleep(time.Second)
		}
		time.Sleep(time.Second)
		b.freeze(allCalls...)
		if err := b.within(30*time.Second, "the first program", func() error { return b.ls("d") }); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Error(err)
		}
		if !b.isShut() {
			t.Error("the gate of the source is open")
		}
		if b.Shut(at("c_2", "")) != nil {
			t.Error("the gate of the target is shut")
		}
		b.comesBack()
		b.finish(tr.ID)
	})
}

// A comparison at the target alone says nothing about the sign-in at the source. The upload can still ask the source for its stamp.
func TestVerificationDoesNotGiveUpTheSourceProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, "c_1", "c_2")
		r := &run{kind: uploading, state: wire.ItemCopying, connections: []string{"c_1", "c_2"}, servers: []string{"c_1", "c_2"}, target: at("c_2", "a"), moved: time.Now()}
		b.Service.mu.Lock()
		b.runs[r] = true
		b.gates["c_1"] = &gate{prober: r, next: time.Now()}
		b.Service.mu.Unlock()
		defer b.end(r)

		b.progress(r, nil, Progress{State: wire.ItemVerifying, Bytes: 4})
		b.Service.mu.Lock()
		defer b.Service.mu.Unlock()
		if !b.tries(r, "c_1") || b.answered["c_1"] || !b.heard["c_1"].IsZero() {
			t.Error("an answer from the target changed the probe at the source")
		}
		if !b.answered["c_2"] {
			t.Error("the target has answered")
		}
	})
}

// An upload checks its source even when it finds the copy at the target. Other programs can use that sign-in while the target is read back.
func TestVisitFoundCopyDoesNotHoldItsSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("large", "text")
		b.freeze("upload c_2:large")
		tr := b.create("", at("c_2", ""), at("c_1", "large"))
		for b.count("upload c_2:") == 0 {
			time.Sleep(time.Second)
		}
		b.close()
		b.comesBack()
		size, hook := int64(4), b.files.hook
		b.files.set(func() {
			b.files.calls = nil
			b.files.hook = func(ctx context.Context, call string) error {
				if call == "upload c_2:large" { // as if somebody read the copy back
					b.Service.mu.Lock()
					var r *run
					for is := range b.runs {
						if is.kind == uploading {
							r = is
						}
					}
					b.Service.mu.Unlock()
					b.progress(r, &size, Progress{State: wire.ItemCopying})
					for range 100 {
						b.progress(r, &size, Progress{State: wire.ItemVerifying})
						time.Sleep(time.Second)
					}
				}
				return hook(ctx, call)
			}
		})
		b.open()
		b.mount()
		for b.count("upload c_2:") == 0 {
			time.Sleep(time.Second)
		}
		if err := b.within(5*time.Second, "a program at the source", func() error { return b.ls("") }); err != nil {
			t.Error(err)
		}
		b.finish(tr.ID)
	})
}

// A step for two servers goes on at one of them, and that is no sign of life of the other one either.
func TestVisitFrozenServerOfAStepAtTwo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("d/a", "text")
		b.files.servers["c_2"].put("a", "text")
		if err := b.ls(""); err != nil {
			t.Fatal(err)
		}
		b.freeze(allCalls...)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			r := &run{kind: leaving, connections: []string{"c_2", "c_1"}, servers: []string{"c_2", "c_1"}}
			for ctx.Err() == nil {
				if _, err := b.lookAt(ctx, r, at("c_2", "a")); err != nil && ctx.Err() == nil {
					t.Error(err)
				}
				time.Sleep(time.Second)
			}
		}()
		if err := b.within(30*time.Second, "the first program", func() error { return b.ls("d") }); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Error(err)
		}
		if !b.isShut() || b.Shut(at("c_2", "")) != nil {
			t.Error("the wrong gate is shut")
		}
		b.comesBack()
	})
}

// The user checks a connection. What comes out counts for all who wait for this server, unless it was about what the user has changed
// meanwhile: then the gate would stay shut although everything works.
func TestVisitAfterACheckThatFails(t *testing.T) {
	refused := wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("docs/a", "text")
		defer b.Keep(at("c_1", "docs"))()
		for _, err := range []error{nil, wire.Errorf(wire.CodePathNotFound, "no such folder"), context.Canceled} {
			b.Past("c_1")(err)
			if b.isShut() {
				t.Errorf("shut after %v", err)
			}
		}
		if err := b.ls(""); err != nil {
			t.Fatal(err)
		}
		b.Past("c_1")(refused)
		if reason := b.Shut(at("c_1", "docs")); reason == nil || reason.Code != wire.CodeRemoteAuthFailed {
			t.Errorf("the gate says %+v", reason)
		}
		b.Changed("c_1")
		time.Sleep(time.Second)
		if b.isShut() {
			t.Error("still shut after the right password")
		}
		// Something else had an answer since the check has begun, so it was only the folder that is silent.
		failed := b.Past("c_1")
		time.Sleep(time.Second)
		if err := b.ls("docs"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // a program has its answer before the gate hears of it
		failed(errNoAnswer)
		if b.isShut() {
			t.Error("shut although the server works")
		}
		failed = b.Past("c_1")
		b.Changed("c_1")
		failed(refused)
		time.Sleep(10 * time.Second)
		if b.isShut() {
			t.Error("the error of the old password keeps the gate shut")
		}
	})
}

// The password was changed at the server, which takes a while before it refuses the old one. A program mounts something there and checks the
// connection at once, and later the user types another wrong one. Each password goes to the server once.
func TestVisitCheckRightAfterTheEngine(t *testing.T) {
	refused := wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
	for _, takes := range []time.Duration{0, 100 * time.Millisecond, 6 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			b := newVisits(t)
			b.files.servers["c_1"].put("docs/a", "text")
			check := func(what string, isRefused bool) {
				t.Helper()
				if err := b.JustRefused(t.Context(), "c_1", nil, nil); (wire.CodeOf(err) == wire.CodeRemoteAuthFailed) != isRefused || err != nil != isRefused {
					t.Errorf("%v: %s: got %v", takes, what, err)
				}
			}
			if err := b.ls(""); err != nil {
				t.Fatal(err)
			}
			synctest.Wait() // a program has its answer before the gate hears of it
			b.down(refused)
			b.files.set(func() { b.takes = takes })
			before := b.count("")
			sent := func(what string, want int) {
				t.Helper()
				if n := b.count("") - before; n != want {
					t.Errorf("%v: %s: %d passwords were sent, want %d", takes, what, n, want)
				}
			}
			defer b.Keep(at("c_1", "docs"))()
			go func() { _ = b.ls("docs") }() // as the question of a volume right after its mount
			synctest.Wait()
			check("after the mount", true)
			check("once more", true)
			sent("after the mount", 1)

			b.Changed("c_1")
			synctest.Wait()
			check("with another password", true)
			sent("with another password", 2)
			time.Sleep(time.Minute)
			check("when the user asks again", false) // the reason can be settled at the server
			sent("when the user asks again", 2)
			b.Past("c_1")(refused) // but it is not
			check("right behind that", true)

			b.down(nil)
			b.Changed("c_1") // with the refusal from before still there
			check("with the right one", false)
		})
	}
}

// The same without a volume: a copy has waited for the new password, and tries it at the moment when the page checks the connection.
func TestVisitCheckBesideACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("film", "text")
		b.down(wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
		b.files.set(func() { b.takes = 3 * time.Second })
		b.create("", at("c_2", ""), at("c_1", "film"))
		time.Sleep(time.Minute)
		sent := func() (n int) {
			for _, call := range allCalls {
				n += b.count(call)
			}
			return n
		}
		before := sent()
		b.Changed("c_1")
		synctest.Wait()
		if err := b.JustRefused(t.Context(), "c_1", nil, nil); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("got %v", err)
		}
		time.Sleep(time.Minute)
		if n := sent() - before; n != 1 {
			t.Errorf("the new password was sent %d times", n)
		}
	})
}

// Two connections lead through one server. If that one refuses the sign-in in a check of the first, the second does not send it the same wrong
// password. And what a check has heard last is the answer to the next one: it can be the server at the end that refuses now.
func TestVisitCheckThroughTheSameServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		onTheWay := &wire.Error{Code: wire.CodeRemoteAuthFailed, Message: "wrong password", Details: &wire.Details{Connection: "c_gate"}}
		for _, c := range []string{"c_1", "c_2"} {
			defer b.Keep(at(c, ""))()
			b.Past(c)(onTheWay)
		}
		time.Sleep(time.Minute)
		if err := b.JustRefused(t.Context(), "c_2", nil, nil); err != nil {
			t.Errorf("a minute later: %v", err)
		}
		b.Past("c_1")(onTheWay)
		if err := b.JustRefused(t.Context(), "c_2", nil, nil); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("right after a check of the other one: %v", err)
		}
		b.Past("c_1")(wire.Errorf(wire.CodeRemoteAuthFailed, "the server at the end says no"))
		if err := b.JustRefused(t.Context(), "c_1", nil, nil); err == nil || !strings.Contains(err.Error(), "at the end") {
			t.Errorf("right after the server at the end has refused: %v", err)
		}
		time.Sleep(time.Minute)
		b.Past("c_gate")(wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
		err := b.JustRefused(t.Context(), "c_2", []string{"c_gate"}, nil)
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeRemoteAuthFailed || e.Details == nil || e.Details.Connection != "c_gate" {
			t.Errorf("right after a check of the server on the way: %+v", err)
		}
	})
}

// The user types a wrong password for a server on the way, and the page checks that one at once. A volume behind it has begun to send the
// password by then, also if it still waits for the answer to the one before.
func TestVisitCheckOfAServerOnTheWay(t *testing.T) {
	onTheWay := &wire.Error{Code: wire.CodeRemoteAuthFailed, Message: "wrong password", Details: &wire.Details{Connection: "c_gate"}}
	for _, takes := range []time.Duration{0, 100 * time.Millisecond, 6 * time.Second} {
		for _, isTrying := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b := newVisits(t)
				defer b.Keep(at("c_1", ""))()
				if !isTrying {
					if err := b.ls(""); err != nil {
						t.Fatal(err)
					}
				}
				synctest.Wait() // a program has its answer before the gate hears of it
				b.files.set(func() { b.takes = takes })
				if isTrying {
					go func() { _ = b.ls("") }()
					synctest.Wait()
				}
				b.down(onTheWay)
				before := b.count("folder c_1:")
				b.Changed("c_1")
				err := b.JustRefused(t.Context(), "c_gate", nil, []string{"c_1", "c_2"})
				if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeRemoteAuthFailed || e.Details == nil || e.Details.Connection != "" {
					t.Errorf("%v, %v: got %+v, which has to be about this server and not about one on its way", takes, isTrying, err)
				}
				time.Sleep(time.Minute)
				if n := b.count("folder c_1:") - before; n != 1 {
					t.Errorf("%v, %v: the new password was sent %d times", takes, isTrying, n)
				}
				// What the server at the end says is not about the one on the way.
				b.down(wire.Errorf(wire.CodeRemoteAuthFailed, "the server at the end says no"))
				b.Changed("c_1")
				if err := b.JustRefused(t.Context(), "c_gate", nil, []string{"c_1", "c_2"}); err != nil {
					t.Errorf("%v, %v: the server at the end has refused it: %v", takes, isTrying, err)
				}
			})
		}
	}
}

// Nobody waits longer for what the engine asks than everybody else, and nobody at all for something that says nothing about the sign-in.
func TestVisitCheckDoesNotWaitForLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		asks := func(what string, limit time.Duration) {
			t.Helper()
			if err := b.within(limit, what, func() error { return b.JustRefused(t.Context(), "c_1", nil, nil) }); err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
		b.freeze(allCalls...)
		defer b.Keep(at("c_1", ""))()
		go func() { _ = b.ls("") }()
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_ = b.within(0, "a check that is given up", func() error { return b.JustRefused(ctx, "c_1", nil, nil) })
		asks("a silent server", quietLimit)
		time.Sleep(time.Minute)
		if !b.isShut() {
			t.Fatal("the gate is open")
		}
		go func() { _ = b.ls("") }()
		synctest.Wait()
		asks("a gate that opens by itself", 0) // the check can get through while the one before hangs
	})
}

// A check has found a new server key, and the user has said yes. What begins right after that must not look as if it still waited for the
// answer, or a command would ask for it once more. And there can be another question, behind a server on the way.
func TestVisitAnsweredQuestionIsNoReason(t *testing.T) {
	ask := func(what string) error {
		return &wire.Error{Code: wire.CodeTrustRequired, Message: what, Details: &wire.Details{Challenge: &wire.Challenge{ExpiresAt: time.Now().Add(10 * time.Minute)}}}
	}
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		reasons := func() (c1, c2 string) {
			for i, reason := range []*wire.ErrorPayload{b.Shut(at("c_1", "docs")), b.Shut(at("c_2", ""))} {
				if reason != nil && i == 0 {
					c1 = reason.Message
				} else if reason != nil {
					c2 = reason.Message
				}
			}
			return c1, c2
		}
		defer b.Keep(at("c_1", "docs"))()
		b.down(ask("the second key"))
		b.files.set(func() { b.takes = time.Second }) // or the engine could have asked again before the test looks
		b.Past("c_1")(ask("the first key"))
		b.Past("c_2")(ask("the first key"))
		if c1, c2 := reasons(); c1 != "the first key" || c2 != "the first key" {
			t.Errorf("before the answer: %q and %q", c1, c2)
		}
		b.Recheck()
		if c1, c2 := reasons(); c1 != "" || c2 != "" {
			t.Errorf("right after the answer: %q and %q", c1, c2)
		}
		time.Sleep(time.Minute)
		if c1, _ := reasons(); c1 != "the second key" {
			t.Errorf("a folder that is mounted shows %q", c1)
		}
	})
}

// A question about a server key has expired, so the server is asked anew, and just then the user answers the old one. What the engine hears
// after that is about the time before the answer. So the volume asks once more, or it would not show that there is another question.
func TestVisitAnswerWhileTheServerIsAskedAnew(t *testing.T) {
	ask := func(what string, limit time.Duration) error {
		return &wire.Error{Code: wire.CodeTrustRequired, Message: what, Details: &wire.Details{Challenge: &wire.Challenge{ExpiresAt: time.Now().Add(limit)}}}
	}
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		defer b.Keep(at("c_1", ""))()
		b.files.set(func() { b.takes = 3 * time.Second })
		b.down(ask("the second key", time.Hour))
		b.Past("c_1")(ask("the first key", 10*time.Second))
		time.Sleep(11 * time.Second)
		if n := b.count("folder c_1:"); n != 1 {
			t.Fatalf("the server was asked %d times", n)
		}
		b.Recheck()
		time.Sleep(time.Minute)
		if reason := b.Shut(at("c_1", "")); reason == nil || reason.Message != "the second key" || b.count("folder c_1:") != 2 {
			t.Errorf("after %d questions the volume shows %+v", b.count("folder c_1:"), reason)
		}
	})
}

// A volume shows a question that somebody has answered, although no program looks.
func TestVisitGateOpensWithoutAProgram(t *testing.T) {
	for code, act := range map[wire.Code]func(b *visits){
		wire.CodeRemoteUnreachable: func(b *visits) {},
		wire.CodeRemoteTimeout:     func(b *visits) {},
		wire.CodeRemoteAuthFailed:  func(b *visits) { b.Changed("c_1") },
		wire.CodeTrustRequired:     func(b *visits) { b.Recheck() },
		wire.CodeCodeRequired:      func(b *visits) { b.SignedIn() },
		wire.CodeStoreLocked:       func(b *visits) { b.StoreOpened() },
		wire.CodeStoreSaveFailed:   func(b *visits) {},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newVisits(t)
			var changes atomic.Int64
			b.Watch(func() { changes.Add(1) })
			done := b.Keep(at("c_1", "docs"))
			b.down(wire.Errorf(code, "no"))
			if err := b.ls(""); wire.CodeOf(err) != code {
				t.Errorf("%s: got %v", code, err)
			}
			synctest.Wait()
			if reason := b.Shut(at("c_1", "docs")); reason == nil || reason.Code != code || changes.Load() == 0 {
				t.Errorf("%s: the gate says %+v after %d changes", code, reason, changes.Load())
			}
			if b.Shut(at("c_2", "")) != nil && code != wire.CodeStoreLocked {
				t.Errorf("%s: another gate is shut", code)
			}
			time.Sleep(time.Hour)
			opensItself := waits(code) || code == wire.CodeStoreSaveFailed
			if n := b.count(""); opensItself == (n < 10) {
				t.Errorf("%s: %d tries in an hour", code, n)
			}
			b.down(nil)
			changes.Store(0)
			act(b)
			limit := time.Second
			if opensItself {
				limit = longestPause + time.Second
			}
			time.Sleep(limit)
			if b.isShut() || changes.Load() == 0 {
				t.Errorf("%s: the gate is shut: %v, after %d changes", code, b.isShut(), changes.Load())
			}
			// Nobody asks for a volume that is off.
			done()
			b.down(wire.Errorf(code, "no"))
			_ = b.ls("")
			time.Sleep(time.Second)
			before := b.count("")
			time.Sleep(time.Hour)
			if n := b.count("") - before; n != 0 {
				t.Errorf("%s: %d tries for nobody", code, n)
			}
		})
	}
}

// Ten programs go into a dead folder of a healthy server, one after the other. Only the first one waits, and a transfer hardly at all.
func TestVisitDeadFolder(t *testing.T) {
	took := map[bool]time.Duration{}
	for _, isDead := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newVisits(t)
			b.takes = 50 * time.Millisecond
			for i := range 200 {
				b.files.servers["c_1"].put(fmt.Sprintf("many/%d", i), "a text of some length")
			}
			b.files.servers["c_1"].put("dead/a", "text")
			if err := b.ls("many"); err != nil {
				t.Fatal(err)
			}
			if isDead {
				b.freeze("list c_1:dead")
			}
			begun := time.Now()
			tr := b.create("", at("c_2", ""), at("c_1", "many"))
			var all sync.WaitGroup
			all.Go(func() {
				for i := range 10 {
					limit := time.Duration(0)
					if i == 0 {
						limit = 30 * time.Second
					}
					if err := b.within(limit, fmt.Sprintf("program %d", i), func() error { return b.ls("dead") }); isDead && wire.CodeOf(err) != wire.CodeRemoteTimeout {
						t.Errorf("program %d: %v", i, err)
					}
				}
			})
			b.finish(tr.ID)
			took[isDead] = time.Since(begun)
			all.Wait()
			if b.isShut() {
				t.Error("the gate stays shut")
			}
		})
	}
	if took[true] > took[false]+time.Second {
		t.Errorf("the transfer took %v, and %v beside a dead folder", took[false], took[true])
	}
}

// The same if nothing else happens at the server: the question about its root opens the gate again at once.
func TestVisitDeadFolderAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("dead/a", "text")
		b.files.servers["c_1"].put("good/a", "text")
		b.takes = 50 * time.Millisecond
		b.freeze("list c_1:dead")
		if err := b.within(31*time.Second, "the first program", func() error { return b.ls("dead") }); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Error(err)
		}
		time.Sleep(60 * time.Millisecond)
		if b.isShut() {
			t.Error("the queue has not asked for the root")
		}
		if err := b.within(200*time.Millisecond, "another folder", func() error { return b.ls("good") }); err != nil {
			t.Error(err)
		}
		for range 9 {
			if err := b.within(0, "the next one", func() error { return b.ls("dead") }); wire.CodeOf(err) != wire.CodeRemoteTimeout {
				t.Error(err)
			}
			time.Sleep(3 * time.Second)
		}
	})
}

// While a slow list is on its way, a dead folder shuts the gate for a moment. The list is right all the same.
func TestVisitSlowFolderBesideADeadOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("dead/a", "text")
		b.files.servers["c_1"].put("slow/a", "text")
		if err := b.ls(""); err != nil {
			t.Fatal(err)
		}
		hook := b.files.hook
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				if call == "list c_1:slow" {
					time.Sleep(10 * time.Second)
				}
				return hook(ctx, call)
			}
		})
		b.takes = 2 * time.Second // also the question about the root
		b.freeze("list c_1:dead")
		var shut atomic.Int64
		b.Watch(func() { shut.Add(1) })
		var all sync.WaitGroup
		all.Go(func() { _ = b.ls("dead") })
		time.Sleep(25 * time.Second)
		if err := b.within(12*time.Second, "the slow one", func() error { return b.ls("slow") }); err != nil {
			t.Error(err)
		}
		all.Wait()
		if shut.Load() == 0 {
			t.Error("the gate was never shut")
		}
	})
}

// A dead folder is directly in the root, and the server has no question about the root but a list, which hangs because of it. The other
// folders have to work all the same.
func TestVisitDeadRoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		for i := range 200 {
			b.files.servers["c_1"].put(fmt.Sprintf("d%d/a", i), "text")
		}
		defer b.Keep(at("c_1", ""))()
		b.takes = 50 * time.Millisecond
		b.freeze("folder c_1:", "list c_1:dead")
		good := 0
		for i := range 200 {
			if i%50 == 0 {
				if err := b.ls("dead"); wire.CodeOf(err) != wire.CodeRemoteTimeout {
					t.Errorf("got %v", err)
				}
			}
			if err := b.within(11*time.Second, "ls", func() error { return b.ls(fmt.Sprintf("d%d", i)) }); err == nil {
				good++
			}
			time.Sleep(time.Second)
		}
		if good < 150 {
			t.Errorf("only %d of 200 folders have an answer", good)
		}
	})
}

// A list that waits behind a large upload or a film on a slow line does not stop them.
func TestVisitDoesNotShutItsOwnGate(t *testing.T) {
	for _, isStream := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newVisits(t)
			b.files.servers["c_2"].put("large", strings.Repeat("text", 100))
			b.files.servers["c_1"].put("film", strings.Repeat("text", 100))
			film := b.find("film")
			b.takes = time.Second
			b.freeze("list c_1:behind")
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				if isStream {
					if got, err := b.cat(film); err != nil || len(got) != 400 {
						t.Errorf("the film has %d bytes, %v", len(got), err)
					}
				} else {
					b.finish(b.create("", at("c_1", ""), at("c_2", "large")).ID)
				}
			}()
			for b.count("upload c_1:")+b.count("open c_1:") == 0 {
				time.Sleep(time.Second)
			}
			time.Sleep(10 * time.Second) // from here on, nothing but the bytes says that the server works
			var shut atomic.Int64
			b.Watch(func() {
				if b.isShut() {
					shut.Add(1)
				}
			})
			if err := b.ls("behind"); wire.CodeOf(err) != wire.CodeRemoteTimeout {
				t.Errorf("got %v", err)
			}
			<-ended
			if n := shut.Load(); n > 0 {
				t.Errorf("of a stream %v: the gate was shut %d times", isStream, n)
			}
		})
	}
}

// After a stream that has frozen with its server, the next program hears it at once.
func TestVisitFrozenStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("film", strings.Repeat("text", 100))
		b.files.servers["c_1"].put("d/a", "text")
		film := b.find("film")
		r, err := b.View.Open(t.Context(), film)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		b.freeze(allCalls...)
		err = b.within(30*time.Second, "the read", func() error { _, err := r.ReadAt(t.Context(), make([]byte, 100), 0); return err })
		if wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Error(err)
		}
		synctest.Wait()
		if !b.isShut() {
			t.Error("the gate is open")
		}
		if err := b.within(time.Second, "the next ls", func() error { return b.ls("d") }); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Error(err)
		}
	})
}

// A program goes through all files of a server that does not answer. It must not wait for each of them.
func TestVisitManyOpensAtAFrozenServer(t *testing.T) {
	for _, isRefused := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newVisits(t)
			for i := range 5000 {
				b.files.servers["c_1"].put(fmt.Sprintf("d/%d", i), "text")
			}
			all, err := b.View.List(t.Context(), volume.Node{Path: "d", Kind: wire.Folder})
			if err != nil {
				t.Fatal(err)
			}
			defer b.Keep(at("c_1", ""))()
			if isRefused {
				b.down(wire.Errorf(wire.CodeRemoteUnreachable, "refused"))
			} else {
				b.freeze(allCalls...)
			}
			before := b.count("")
			_ = b.within(time.Minute, "all of them", func() error {
				for _, n := range all {
					if _, err := b.cat(n.Node); err == nil {
						t.Error("a file can be read")
					}
					time.Sleep(2500 * time.Microsecond) // what a program needs for each
				}
				return nil
			})
			if n := b.count("") - before; n > 40 {
				t.Errorf("the server was asked %d times", n)
			}
		})
	}
}

// When the server is back, the first ls works, in every folder, whatever has happened in it before.
func TestVisitServerComesBack(t *testing.T) {
	for _, isFrozen := range []bool{false, true} {
		for _, isKept := range []bool{false, true} {
			for _, away := range []time.Duration{31 * time.Second, 47 * time.Second, 10 * time.Minute} {
				synctest.Test(t, func(t *testing.T) {
					b := newVisits(t)
					for i := range 20 {
						b.files.servers["c_1"].put(fmt.Sprintf("d%d/a", i), "text")
					}
					if isKept {
						defer b.Keep(at("c_1", ""))()
					}
					if err := b.ls(""); err != nil {
						t.Fatal(err)
					}
					if isFrozen {
						b.freeze(allCalls...)
					} else {
						b.down(wire.Errorf(wire.CodeRemoteUnreachable, "refused"))
					}
					begun := time.Now()
					for i := range 10 {
						if err := b.ls(fmt.Sprintf("d%d", i)); err == nil {
							t.Error("there is an answer")
						}
					}
					time.Sleep(time.Until(begun.Add(away)))
					b.comesBack()
					b.down(nil)
					// A try from before can be in the way, but only for 10 seconds.
					time.Sleep(10 * time.Second)
					for i := range 20 {
						if err := b.within(time.Second, "ls", func() error { return b.ls(fmt.Sprintf("d%d", i)) }); err != nil {
							t.Errorf("frozen %v, kept %v, away for %v: d%d: %v", isFrozen, isKept, away, i, err)
						}
					}
				})
			}
		}
	}
}

// Programs wait for answers from before an outage while others come after it. Nobody waits for the old ones, and that they never come says
// nothing about the folders and files.
func TestVisitAnswersFromBeforeAnOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		for i := range 5 {
			b.files.servers["c_1"].put(fmt.Sprintf("d%d/a", i), "text")
		}
		n := b.find("d1/a")
		if err := b.ls(""); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		b.freeze(allCalls...)
		var all sync.WaitGroup
		begun := time.Now()
		all.Go(func() { _ = b.ls("d0") }) // shuts the gate after 30 seconds
		time.Sleep(4 * time.Second)
		all.Go(func() { _ = b.ls("d3") }) // ends right before the server is back
		time.Sleep(16 * time.Second)
		all.Go(func() { _ = b.ls("d2") })
		all.Go(func() { _, _ = b.cat(n) })
		time.Sleep(15 * time.Second)
		if !b.isShut() {
			t.Error("the gate is open")
		}
		b.comesBack()
		b.Awake() // as if the last try had ended
		time.Sleep(time.Second)
		look := func() {
			for i := range 5 {
				if err := b.within(0, "ls", func() error { return b.ls(fmt.Sprintf("d%d", i)) }); err != nil {
					t.Errorf("after %v: d%d: %v", time.Since(begun), i, err)
				}
			}
			if got, err := b.cat(n); err != nil || got != "text" {
				t.Errorf("after %v: %q, %v", time.Since(begun), got, err)
			}
		}
		look()
		all.Wait() // by now, the old ones have ended without an answer
		time.Sleep(6 * time.Second)
		look()
	})
}

// A transfer goes on at the same moment after an outage, whether programs look into a volume meanwhile or not.
func TestVisitDoesNotChangeThePauses(t *testing.T) {
	for _, isFrozen := range []bool{false, true} {
		var goesOn []time.Duration
		for _, looks := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b := newVisits(t)
				for i := range 8 {
					b.files.servers["c_1"].put(fmt.Sprintf("d/%d", i), "content")
				}
				if err := b.ls(""); err != nil {
					t.Fatal(err)
				}
				away := wire.Errorf(wire.CodeRemoteUnreachable, "away")
				if isFrozen {
					b.freeze(allCalls...)
				} else {
					b.down(away)
				}
				tr := b.create("", at("c_2", ""), at("c_1", "d"))
				begun := time.Now()
				ctx, stop := context.WithCancel(t.Context())
				if looks {
					go func() {
						for i := 0; ctx.Err() == nil; i++ {
							_, _ = b.View.List(ctx, volume.Node{Path: fmt.Sprintf("other%d", i), Kind: wire.Folder})
							time.Sleep(300 * time.Millisecond)
						}
					}()
				}
				time.Sleep(time.Until(begun.Add(10 * time.Minute)))
				b.comesBack()
				b.down(nil)
				stop()
				back := time.Now()
				b.finish(tr.ID)
				goesOn = append(goesOn, time.Since(back))
			})
		}
		// A program can only make it go on earlier, by finding out that the server is back.
		if goesOn[1] > goesOn[0]+time.Second {
			t.Errorf("frozen %v: the transfer went on after %v, and with programs that look after %v", isFrozen, goesOn[0], goesOn[1])
		}
	}
}

// Servers close connections that nobody has used for a while. No program hears of that.
func TestVisitConnectionIsLostOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("d/a", "text")
		if err := b.ls(""); err != nil {
			t.Fatal(err)
		}
		hook, lost := b.files.hook, true
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				b.files.mu.Lock()
				isLost := lost
				lost = false
				b.files.mu.Unlock()
				if isLost {
					return wire.Errorf(wire.CodeRemoteUnreachable, "lost")
				}
				return hook(ctx, call)
			}
		})
		if err := b.ls("d"); err != nil {
			t.Errorf("list: %v", err)
		}
		n := b.find("d/a")
		b.files.set(func() { lost = true })
		if got, err := b.cat(n); err != nil || got != "text" {
			t.Errorf("open: %q, %v", got, err)
		}
		r, err := b.View.Open(t.Context(), n)
		if err != nil {
			t.Fatal(err)
		}
		b.files.set(func() { lost = true })
		p := make([]byte, 4)
		if _, err := r.ReadAt(t.Context(), p, 0); err != nil || string(p) != "text" {
			t.Errorf("read: %q, %v", p, err)
		}
		if b.isShut() {
			t.Error("the gate is shut")
		}
	})
}

// The disk of this computer is full, so the gate of the database is shut. That does not keep a program from reading.
func TestVisitWithoutTheDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("d/a", "text")
		b.mu.Lock()
		b.gates[database] = &gate{reason: &wire.ErrorPayload{Code: wire.CodeInternal, Message: "the disk is full"}, next: time.Now().Add(time.Hour)}
		b.mu.Unlock()
		if err := b.within(0, "ls", func() error { return b.ls("d") }); err != nil {
			t.Error(err)
		}
		if b.isShut() {
			t.Error("the gate of the server is shut")
		}
		synctest.Wait()
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.gates[database] == nil {
			t.Error("a program has opened the gate of the database")
		}
	})
}

// Neither a step nor a program waits for the try of a volume that hangs. But after a wrong password they do, because a second one can lock
// an account.
func TestVisitBesideAStep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		for _, test := range []struct {
			code       wire.Code
			age        time.Duration
			isNew      bool // nobody has signed in since the start, or since the user has typed another password
			waits      bool // the step
			isCallATry bool // of a program
		}{
			{wire.CodeRemoteUnreachable, 0, false, true, false},
			{wire.CodeRemoteUnreachable, 2 * time.Second, false, false, false},
			{wire.CodeRemoteUnreachable, 2 * time.Second, true, true, false},
			{wire.CodeRemoteUnreachable, 11 * time.Second, false, false, true},
			{wire.CodeRemoteUnreachable, 11 * time.Second, true, false, true},
			{wire.CodeRemoteAuthFailed, 2 * time.Second, false, true, false},
			{wire.CodeRemoteAuthFailed, 11 * time.Second, false, true, false},
		} {
			b.mu.Lock()
			b.answered["c_1"] = !test.isNew
			now := time.Now()
			b.gates["c_1"] = &gate{
				reason: &wire.ErrorPayload{Code: test.code}, next: now, tried: now.Add(-test.age),
				prober: &run{kind: visiting, connections: []string{"c_1"}, servers: []string{"c_1"}},
			}
			p := pass{Service: b.Service, now: now, wait: time.Hour, held: map[int64]*gate{}}
			if isReady := p.ready(step{run: &run{connections: []string{"c_1"}, servers: []string{"c_1"}}}); isReady == test.waits || p.wait <= 0 {
				t.Errorf("%s, %v after the last try: ready %v, and again in %v", test.code, test.age, isReady, p.wait)
			}
			if _, _, isTry := b.hinders(b.visitTo(at("c_1", ""))); isTry != test.isCallATry {
				t.Errorf("%s, %v after the last try: the call of a program is one: %v", test.code, test.age, isTry)
			}
			delete(b.gates, "c_1")
			b.mu.Unlock()
		}
	})
}

// Ask itself: its limit, a program that is ended, and the end of the engine.
func TestAsk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.freeze(allCalls...)
		never := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		// Behind the first call after the start, which gets no answer. Nobody waits longer than 30 seconds in all.
		var all sync.WaitGroup
		for i := range 20 {
			all.Go(func() {
				time.Sleep(time.Duration(i) * time.Second)
				err := b.within(30*time.Second, "a call", func() error { return b.Ask(t.Context(), at("c_1", ""), never) })
				if wire.CodeOf(err) != wire.CodeRemoteTimeout {
					t.Errorf("got %v", err)
				}
			})
		}
		all.Wait()
		b.comesBack()
		time.Sleep(time.Minute)

		// The gate is shut before the program hears of it, or the next one would wait as long.
		for range 50 {
			b.freeze(allCalls...)
			if err := b.Ask(t.Context(), at("c_1", ""), never); wire.CodeOf(err) != wire.CodeRemoteTimeout || !b.isShut() {
				t.Fatalf("got %v, and the gate is shut: %v", err, b.isShut())
			}
			b.comesBack()
			time.Sleep(time.Minute)
			if err := b.Ask(t.Context(), at("c_1", ""), func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		reached, answers := false, make(chan struct{})
		err := b.within(time.Second, "a program that is ended", func() error {
			return b.Ask(ctx, at("c_1", ""), func(ctx context.Context) error {
				<-answers
				reached = ctx.Err() == nil
				return nil
			})
		})
		if err != context.DeadlineExceeded {
			t.Errorf("got %v", err)
		}
		close(answers)
		synctest.Wait()
		if !reached {
			t.Error("the call has ended with its program")
		}

		all.Go(func() {
			if err := b.Ask(t.Context(), at("c_1", ""), never); err == nil {
				t.Error("a call without an answer has one")
			}
		})
		time.Sleep(time.Second)
		if err := b.within(0, "the end", func() error { return b.Close(t.Context()) }); err != nil {
			t.Error(err)
		}
		all.Wait()
		if err := b.Ask(t.Context(), at("c_1", ""), never); wire.CodeOf(err) != wire.CodeEngineStopping {
			t.Errorf("after the end: %v", err)
		}
		b.Heard(at("c_1", ""), nil)
		b.Heard(at("c_1", ""), wire.Errorf(wire.CodeRemoteTimeout, "late"))
		b.Keep(at("c_1", ""))()
		b.Watch(func() { t.Error("something has changed") })
		b.Awake()
	})
}

// The computer sleeps while programs wait. No gate is shut by that, and afterwards everything goes on at once.
func TestVisitSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("d/a", "text")
		if err := b.ls(""); err != nil {
			t.Fatal(err)
		}
		b.freeze("list c_1:d")
		var all sync.WaitGroup
		all.Go(func() {
			if err := b.ls("d"); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
				t.Errorf("got %v", err)
			}
		})
		time.Sleep(time.Second)
		_ = b.within(0, "falling asleep", func() error { b.common.Sleep(true); return nil })
		all.Wait()
		if b.isShut() {
			t.Error("the gate is shut")
		}
		time.Sleep(5 * time.Second)
		b.comesBack()
		b.common.Sleep(false)
		if err := b.within(0, "ls", func() error { return b.ls("d") }); err != nil {
			t.Error(err)
		}
		// A gate that was shut before with a pause of minutes is tried at once.
		defer b.Keep(at("c_1", ""))()
		b.down(wire.Errorf(wire.CodeRemoteUnreachable, "away"))
		time.Sleep(time.Minute)
		if err := b.ls("d"); err == nil {
			t.Error("it answers")
		}
		time.Sleep(time.Hour)
		b.freeze("folder c_1:")
		for isTried := false; !isTried; time.Sleep(time.Second) { // that try hangs for ever
			b.mu.Lock()
			isTried = b.gates["c_1"].prober != nil
			b.mu.Unlock()
		}
		b.comesBack()
		b.down(nil)
		b.Awake()
		synctest.Wait()
		if b.isShut() {
			t.Error("the gate is shut after the sleep")
		}
	})
}

// After a start with a wrong password, the programs that look into a volume send it no more often than the transfer does by itself, which
// has to find out which of its two connections it is about.
func TestVisitAndATransferAfterTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		b.files.servers["c_1"].put("d/a", "text")
		b.freeze("list c_1:d")
		tr := b.create("", at("c_2", ""), at("c_1", "d"))
		time.Sleep(time.Second)
		b.close()
		b.comesBack()
		b.takes = 3 * time.Second // as OpenSSH does after a wrong password
		b.down(wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
		sends := func(most int, what string) {
			t.Helper()
			b.files.set(func() { b.files.calls = nil })
			var all sync.WaitGroup
			for range 10 {
				all.Go(func() {
					if err := b.ls("d"); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
						t.Error(err)
					}
				})
			}
			all.Wait()
			time.Sleep(time.Hour)
			b.files.set(func() {
				calls := slices.DeleteFunc(slices.Clone(b.files.calls), func(call string) bool { return strings.Contains(call, "c_2") })
				if len(calls) > most {
					t.Errorf("%s was sent with %q", what, calls)
				}
			})
		}
		b.open()
		b.mount()
		sends(2, "the password")
		defer b.Keep(at("c_1", ""))()
		b.Changed("c_1") // to another wrong one
		sends(2, "the second password")
		b.down(nil)
		b.Changed("c_1")
		b.finish(tr.ID)
		if err := b.ls("d"); err != nil {
			t.Error(err)
		}
	})
}

// Everything that can happen to a server, at random, while programs look and transfers run. No program waits for longer than 30 seconds,
// and when the server works again, so does everything else.
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestVisitModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "15"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { visitModel(t, seed) })
		})
	}
}

func visitModel(t *testing.T, seed uint64) {
	random := rand.New(rand.NewPCG(seed, 0))
	b := newVisits(t)
	b.takes = time.Duration(random.IntN(300)) * time.Millisecond
	var paths []string
	for i := range 30 {
		paths = append(paths, fmt.Sprintf("d%d/f%d", i%6, i))
		b.files.servers["c_1"].put(paths[i], strings.Repeat("text", 1+i))
	}
	if random.IntN(4) > 0 {
		defer b.Keep(at("c_1", ""))()
	}
	ctx, stop := context.WithCancel(t.Context())
	var all sync.WaitGroup
	for i := range 3 { // there are four places for lists
		random := rand.New(rand.NewPCG(seed, uint64(i+1)))
		all.Go(func() {
			for ctx.Err() == nil {
				path := paths[random.IntN(len(paths))]
				dir, name := split(path)
				folder := volume.Node{Path: dir, Kind: wire.Folder}
				limit := 30 * time.Second
				if random.IntN(3) == 0 {
					_ = b.within(limit, "ls", func() error { return b.ls(dir) })
				}
				var n volume.Node
				err := b.within(limit, "look", func() (err error) { n, err = b.View.Look(t.Context(), folder, name); return err })
				if err == nil {
					var r volume.Reader
					err = b.within(limit, "open", func() (err error) { r, err = b.View.Open(t.Context(), n); return err })
					if err == nil {
						p := make([]byte, 8)
						got := 0
						// The limit begins anew with each byte.
						err = b.within(limit+time.Second, "read", func() (err error) { got, err = r.ReadAt(t.Context(), p, 0); return err })
						if err == io.EOF && n.Size < 8 {
							err = nil
						}
						if err == nil && string(p[:got]) != "texttext"[:min(8, n.Size)] {
							t.Errorf("%s has %q", path, p)
						}
						r.Close()
					}
				}
				if err == nil {
					continue
				}
				if code := wire.CodeOf(err); !waits(code) && code != wire.CodeRemoteAuthFailed {
					t.Errorf("%s: %v", path, err)
				}
				time.Sleep(time.Duration(random.IntN(700)) * time.Millisecond)
			}
		})
	}
	var transfers []string
	for i := range 40 {
		time.Sleep(time.Duration(random.IntN(20_000)) * time.Millisecond)
		folder := fmt.Sprintf("d%d", random.IntN(6))
		switch random.IntN(9) {
		case 0:
			b.freeze(allCalls...)
		case 1, 2:
			b.freeze("list c_1:"+folder, "look c_1:"+folder, "open c_1:"+folder, "part c_1:"+folder)
		case 3:
			b.down(wire.Errorf(wire.CodeRemoteUnreachable, "refused"))
		case 4:
			b.down(wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
		case 5:
			b.Awake()
		case 6:
			transfers = append(transfers, b.create("", at("c_2", fmt.Sprint("to", i)), at("c_1", folder)).ID)
		default:
			b.comesBack()
			b.down(nil)
			b.Changed("c_1")
		}
	}
	b.comesBack()
	b.down(nil)
	b.Changed("c_1")
	stop()
	all.Wait()
	time.Sleep(35 * time.Second) // what was silent is forgotten, and every try and call from before is over, but not the lists
	for i := range 6 {
		if err := b.within(time.Second, "ls", func() error { return b.ls(fmt.Sprintf("d%d", i)) }); err != nil {
			t.Errorf("the server works, but not d%d: %v", i, err)
		}
	}
	if b.isShut() {
		t.Error("the gate is shut")
	}
	for _, id := range transfers {
		b.finish(id)
	}
}

// A call for a volume begins before the store is opened, and says only afterwards that it is locked. By then the server refuses its password, or
// gives no answer. Whoever asks first hears that, and so does everybody else: the wrong password is sent once, a silent server is asked after
// longer and longer pauses, and the volume says what is wrong now.
func TestRefusedAfterTheStoreIsOpen(t *testing.T) {
	for _, test := range []struct {
		code   wire.Code
		isStep bool // the first one is a step, and the volume comes later
		most   int64
	}{{wire.CodeRemoteAuthFailed, false, 1}, {wire.CodeRemoteAuthFailed, true, 1}, {wire.CodeRemoteTimeout, false, 20}} {
		t.Run(fmt.Sprintf("%s %v", test.code, test.isStep), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[here].put("a", "a")
				var calls atomic.Int64
				b.files.set(func() {
					b.files.hook = func(_ context.Context, call string) error {
						if !strings.Contains(call, " "+there+":") || calls.Load() > 100 { // or the test would never end
							return nil
						}
						calls.Add(1)
						time.Sleep(50 * time.Millisecond)
						return wire.Errorf(test.code, "the server says no")
					}
				})
				root := at(there, "")
				if !test.isStep {
					defer b.Keep(root)()
				}
				late := b.Past(there)
				b.StoreOpened()
				late(wire.Errorf(wire.CodeStoreLocked, "the store is locked"))
				if shut := b.Shut(root); shut != nil && shut.Code == wire.CodeStoreLocked {
					t.Errorf("the store is open, and the volume says %+v", shut)
				}
				if test.isStep {
					b.create("", root, at(here, "a"))
					time.Sleep(time.Second)
					defer b.Keep(root)()
				} else if err := b.Ask(t.Context(), root, func(ctx context.Context) error { _, err := b.files.Folder(ctx, root); return err }); wire.CodeOf(err) != test.code {
					t.Errorf("a program gets %v", err)
				}
				time.Sleep(time.Hour)
				if shut := b.Shut(root); calls.Load() < 1 || calls.Load() > test.most || shut == nil || shut.Code != test.code {
					t.Errorf("%d calls, and the volume says %+v", calls.Load(), shut)
				}
			})
		})
	}
}

// The same, but the user has just changed the connection, so nobody knows whether the server lets them in. A program waits for that, and
// meanwhile the server is not asked again and again.
func TestVisitOfAFullServerAfterAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVisits(t)
		root := at("c_1", "")
		list := func() error {
			return b.Ask(t.Context(), root, func(ctx context.Context) error { _, err := b.files.List(ctx, root); return err })
		}
		if err := list(); err != nil {
			t.Fatal(err)
		}
		full := &ConnectionError{Connection: "c_1", Err: wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("421 too many connections")})}
		b.down(full)
		b.files.set(func() { b.takes = 100 * time.Millisecond })
		upload := time.NewTicker(50 * time.Millisecond) // which shows all the time that the server works
		defer upload.Stop()
		ends := make(chan struct{})
		go func() {
			for {
				select {
				case <-ends:
					return
				case <-upload.C:
					b.mu.Lock()
					b.showsLife(&run{}, "c_1")
					b.mu.Unlock()
				}
			}
		}()
		b.Changed("c_1")
		before := b.count("folder c_1:")
		time.AfterFunc(20*time.Second, func() { b.down(nil) })
		began := time.Now()
		err := list()
		if n, took := b.count("folder c_1:")-before, time.Since(began); err != nil || n > 10 || took > 21*time.Second+tryPause { // one try can be two calls, see twice
			t.Errorf("a program gets %v after %v, and the server was asked %d times", err, took, n)
		}
		close(ends)
	})
}

// An upload has the last connection of a server. As long as it runs, nobody learns whether the server is back. So Keep and programs ask only now
// and then, and whoever needs something there after the upload does not wait for Keep.
func TestVolumeBesideAnUploadToAFullServer(t *testing.T) {
	for _, asks := range []bool{true, false} { // otherwise only Keep finds out that there is room again
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[there].put("a", "a")
			b.files.servers[here].put("film", strings.Repeat("text", 1400))
			var refused atomic.Int64
			b.files.set(func() {
				b.files.hook = func(_ context.Context, call string) error {
					b.files.mu.Lock()
					isFull := b.files.active > 0
					b.files.mu.Unlock()
					switch {
					case strings.HasPrefix(call, "upload "+there+":"):
						time.Sleep(250 * time.Millisecond) // less than a try takes, so there is always some progress meanwhile
					case isFull && (strings.HasPrefix(call, "list "+there+":") || strings.HasPrefix(call, "folder "+there+":")):
						if refused.Add(1) > 1000 {
							time.Sleep(time.Minute) // or the test would take very long
						}
						time.Sleep(100 * time.Millisecond)
						return wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("421 too many connections")})
					}
					return nil
				}
			})
			root := at(there, "")
			defer b.Keep(root)()
			list := func() error {
				return b.Ask(t.Context(), root, func(ctx context.Context) error { _, err := b.files.List(ctx, root); return err })
			}
			if err := list(); err != nil {
				t.Fatal(err)
			}
			film := b.create("", root, at(here, "film"))
			time.Sleep(10 * time.Second)
			b.Past(there)(errUnreachable) // in a moment in which the upload stands still
			time.Sleep(5 * time.Minute)
			if n := refused.Load(); n < 4 || n > 20 || b.Shut(root) == nil {
				t.Errorf("the server was asked %d times during the upload, and the volume says %+v", n, b.Shut(root))
			}
			before, began := refused.Load(), time.Now()
			if err := list(); err == nil || refused.Load() > before+2 || time.Since(began) > tryLimit {
				t.Errorf("a program gets %v after %v, and has caused %d calls", err, time.Since(began), refused.Load()-before)
			}
			out := b.create("", at(here, ""), at(there, "a"))
			if film = b.finish(film.ID); film.Files.Done != 1 {
				t.Fatalf("the upload: %+v", film)
			}
			ended := time.Now()
			if asks {
				if err := list(); err != nil {
					t.Errorf("after the upload, a program gets %v", err)
				}
				if out = b.finish(out.ID); out.Files.Done != 1 || time.Since(ended) > firstPause {
					t.Errorf("got %+v, %v after the upload", out.Files, time.Since(ended))
				}
				return
			}
			if _, err := b.Cancel(t.Context(), out.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(longestPause)
			if shut := b.Shut(root); shut != nil {
				t.Errorf("long after the upload, the volume says %+v", shut)
			}
		})
	}
}

// Whoever lets the transfers go first counts all their steps at a server, and none that is somewhere else.
func TestStepsAtAServer(t *testing.T) {
	b := newBench(t)
	steps := []*run{{servers: []string{there}}, {servers: []string{"other", there}}, {servers: []string{"other"}}}
	b.mu.Lock()
	for _, r := range steps {
		b.runs[r] = true
	}
	b.mu.Unlock()
	if n := b.Busy(there); n != 2 {
		t.Errorf("%d steps, want 2", n)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range steps {
		delete(b.runs, r)
	}
}
