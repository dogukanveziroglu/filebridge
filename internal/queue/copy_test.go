package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

var errUnreachable = wire.Errorf(wire.CodeRemoteUnreachable, "no route to the server")

// timeline notes when calls that begin with prefix are made.
func (f *fakeFiles) timeline(prefix string, answer func() error) func() []time.Duration {
	begin := time.Now()
	var times []time.Duration
	f.set(func() {
		f.hook = func(_ context.Context, call string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if !strings.HasPrefix(call, prefix) {
				return nil
			}
			times = append(times, time.Since(begin).Round(time.Second))
			return answer()
		}
	})
	return func() []time.Duration {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(times)
	}
}

func TestOfflineTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		target := b.files.servers[there]
		for i := range 20 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "text")
		}
		// It goes away in the middle: four files are on their way, and the other sixteen wait.
		var uploads atomic.Int32
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "upload c_1") && uploads.Add(1) == 9 {
				b.files.set(func() { target.down = errUnreachable })
			}
			return nil
		}
		tr := b.create("", at(there, ""), at(here, "d"))
		waiting := func(t wire.Transfer) bool { return t.State == wire.TransferWaiting }
		tr = b.until(tr.ID, "waiting", waiting)
		if tr.Reason == nil || tr.Reason.Code != wire.CodeRemoteUnreachable || !tr.Reason.Retryable {
			t.Errorf("the reason is %+v", tr.Reason)
		}
		tries := b.files.timeline("", func() error { return nil })
		a := b.listen(0)
		time.Sleep(20 * time.Minute)
		a.mu.Lock()
		for _, seen := range a.changed {
			if !waiting(seen) {
				t.Errorf("a try looks like progress: %+v", seen)
			}
		}
		a.mu.Unlock()
		if tr = b.get(tr.ID); !waiting(tr) {
			t.Errorf("after a while the state is %s", tr.State)
		}
		// Each try is one step and one look at the root of the target, and nothing else.
		if n := len(tries()); n != 2*8 {
			t.Errorf("%d calls", n)
		}
		var gaps []time.Duration
		last := time.Duration(0)
		for _, at := range slices.Compact(tries()) {
			gaps = append(gaps, at-last)
			last = at
		}
		want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute}
		if !slices.Equal(gaps, want) {
			t.Errorf("the pauses are %v, want %v", gaps, want)
		}

		b.files.set(func() { target.down = nil })
		tr = b.finish(tr.ID)
		if tr.Files != (wire.FileCounts{Total: 20, Done: 20}) || tr.Reason != nil {
			t.Errorf("got %+v", tr)
		}
		for _, it := range b.items(tr.ID, "") {
			if it.Attempts != 0 || it.Error != nil {
				t.Errorf("being offline has cost an attempt: %+v", it)
			}
		}
		if left := b.files.temporary(); left != nil {
			t.Errorf("left at the target: %v", left)
		}
	})
}

// Only the user can help. The queue must not try passwords again and again.
func TestBlockedConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, test := range []struct {
			err error
			act func(b *bench, id string)
		}{
			{wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"), func(b *bench, id string) { b.Resume(b.t.Context(), id) }},
			{wire.Errorf(wire.CodeStoreLocked, "locked"), func(b *bench, id string) { b.Resume(b.t.Context(), id) }},
			{wire.Errorf(wire.CodeStoreSaveFailed, "the disk is full"), func(b *bench, id string) { b.Retry(b.t.Context(), id) }},
			{wire.Errorf(wire.CodeTrustRequired, "new key"), func(b *bench, _ string) { b.Recheck() }},
			{wire.Errorf(wire.CodeCodeRequired, "sign in"), func(b *bench, _ string) { b.SignedIn() }},
		} {
			b := newBench(t)
			b.files.servers[here].put("a", "a")
			b.files.servers[here].put("b", "b")
			b.files.servers[there].down = test.err
			tr := b.create("", at(there, ""), at(here, "a"), at(here, "b"))
			time.Sleep(24 * time.Hour)
			tr = b.get(tr.ID)
			if tr.State != wire.TransferWaiting || tr.Reason == nil || tr.Reason.Code != wire.CodeOf(test.err) || tr.Reason.Retryable {
				t.Errorf("%v: got %+v", test.err, tr)
			}
			if n := b.files.count(""); n != 1 {
				t.Errorf("%v: %d calls in a day, want one", test.err, n)
			}
			// Nothing has changed yet, so it is asked once more.
			test.act(b, tr.ID)
			time.Sleep(time.Hour)
			if n := b.files.count(""); n != 2 || b.get(tr.ID).State != wire.TransferWaiting {
				t.Errorf("%v: %d calls after a look, want one more", test.err, n)
			}
			b.files.set(func() { b.files.servers[there].down = nil })
			test.act(b, tr.ID)
			if tr = b.finish(tr.ID); tr.Files.Done != 2 {
				t.Errorf("%v: got %+v", test.err, tr.Files)
			}
		}
	})
}

// A server behind another one wants a code, and that one too. A sign-in lets go on what waits for a person, wherever that is, and nothing that
// waits for something else: to try a refused password again could lock an account.
func TestSignInLetsOnlyThatGoOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2", "c_3")
		b.files.servers[here].put("a", "a")
		between := &wire.Error{Code: wire.CodeCodeRequired, Message: "sign in", Details: &wire.Details{Connection: "c_gate", SignIn: "c_gate"}}
		b.files.servers["c_1"].down = between
		b.files.servers["c_2"].down = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
		b.files.servers["c_3"].down = wire.Errorf(wire.CodeTrustRequired, "new key")
		var ids []string
		for _, target := range []string{"c_1", "c_2", "c_3"} {
			ids = append(ids, b.create("", at(target, ""), at(here, "a")).ID)
		}
		time.Sleep(time.Hour)
		if d := b.get(ids[0]).Reason.Details; d == nil || d.SignIn != "c_gate" {
			t.Errorf("the first one waits for %+v", d)
		}
		b.files.set(func() {
			for _, server := range []string{"c_1", "c_2", "c_3"} {
				b.files.servers[server].down = nil
			}
		})
		b.SignedIn()
		b.finish(ids[0])
		time.Sleep(time.Hour)
		for _, id := range ids[1:] {
			if tr := b.get(id); tr.State != wire.TransferWaiting {
				t.Errorf("%s: %s", id, tr.State)
			}
		}
	})
}

// The user has accepted the key while a server was still about to refuse.
func TestErrorFromBeforeTheUserActed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		var once atomic.Bool
		b.files.hook = func(_ context.Context, call string) error {
			if strings.Contains(call, there) && once.CompareAndSwap(false, true) {
				time.Sleep(10 * time.Second)
				return wire.Errorf(wire.CodeTrustRequired, "new key")
			}
			return nil
		}
		tr := b.create("", at(there, ""), at(here, "a"))
		time.Sleep(5 * time.Second)
		b.Recheck()
		begin := time.Now()
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || time.Since(begin) > time.Minute {
			t.Errorf("after %v: %+v", time.Since(begin), tr)
		}
	})
}

// Nobody can answer a question about a server key that has expired.
func TestQuestionAboutServerKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		asked := 0
		b.files.hook = func(_ context.Context, call string) error {
			if !strings.Contains(call, there) {
				return nil
			}
			asked++
			e := wire.Errorf(wire.CodeTrustRequired, "new key")
			e.Details = &wire.Details{Challenge: &wire.Challenge{ID: fmt.Sprint("ch", asked), ExpiresAt: time.Now().Add(10 * time.Minute)}}
			return e
		}
		tr := b.create("", at(there, ""), at(here, "a"))
		time.Sleep(9 * time.Minute)
		if r := b.get(tr.ID).Reason; r == nil || r.Details == nil || r.Details.Challenge.ID != "ch1" {
			t.Errorf("got %+v", r)
		}
		time.Sleep(2 * time.Minute)
		if r := b.get(tr.ID).Reason; r == nil || r.Details == nil || r.Details.Challenge.ID != "ch2" {
			t.Errorf("after it has expired: %+v", r)
		}
	})
}

// The error of an upload does not say which side it comes from.
func TestWhichSideIsOffline(t *testing.T) {
	for _, offline := range []string{"c_1", "c_2"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, "c_1", "c_2", "c_3")
			for _, c := range []string{"c_1", "c_2"} {
				b.files.servers[c].put("a", "content")
				b.files.servers[c].put("b", "content")
			}
			var once atomic.Bool
			b.files.hook = func(_ context.Context, call string) error {
				if strings.HasPrefix(call, "upload c_2") && once.CompareAndSwap(false, true) {
					b.files.set(func() { b.files.servers[offline].down = errUnreachable })
				}
				return nil
			}
			tr := b.create("", at("c_2", ""), at("c_1", "a"), at("c_1", "b"))
			b.until(tr.ID, "waiting", func(t wire.Transfer) bool { return t.State == wire.TransferWaiting })
			b.mu.Lock()
			if len(b.gates) != 1 || b.gates[offline] == nil {
				t.Errorf("%s is offline, but the closed gates are %v", offline, slices.Collect(maps.Keys(b.gates)))
			}
			b.mu.Unlock()
			// The other side still works for everybody else.
			other := map[string]string{"c_1": "c_2", "c_2": "c_1"}[offline]
			if tr := b.finish(b.create("", at("c_3", ""), at(other, "a")).ID); tr.Files.Done != 1 {
				t.Errorf("got %+v", tr)
			}
		})
	}
}

// One dead mount on a healthy server: it neither stops the rest nor makes the transfer wait
// for ever.
func TestFolderWithoutAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 30 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d/a", i), "text")
		}
		b.files.hook = func(ctx context.Context, call string) error {
			if call != "list local:d/03" {
				return nil
			}
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
			return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
		}
		begin := time.Now()
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if took := time.Since(begin); took > 10*time.Minute {
			t.Errorf("it took %v", took)
		}
		if tr.Files != (wire.FileCounts{Total: 30, Done: 29, Failed: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Source.Path != "d/03" || it.Error.Code != wire.CodeRemoteTimeout {
			t.Errorf("got %+v", it)
		}
	})
}

// A server that always stops in the middle of one file, or closes the connection there, for
// example because the file is too large for it.
func TestFileThatNeverArrives(t *testing.T) {
	for code, pause := range map[wire.Code]time.Duration{wire.CodeRemoteTimeout: 30 * time.Second, wire.CodeRemoteUnreachable: 0} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[here].put("d/bad", "content of the bad file")
			b.files.servers[here].put("d/good", "good")
			parts := 0
			b.files.hook = func(ctx context.Context, call string) error {
				if call != "upload c_1:d/bad" {
					return nil
				}
				if parts++; parts%5 != 0 {
					return nil
				}
				select {
				case <-ctx.Done():
				case <-time.After(pause):
				}
				return wire.Errorf(code, "no answer")
			}
			begin := time.Now()
			tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
			if tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) || time.Since(begin) > 10*time.Minute {
				t.Errorf("%s: after %v: %+v", code, time.Since(begin), tr.Files)
			}
			b.wantTree(there, map[string]string{"d/": "", "d/good": "good"})
		})
	}
}

// A server that has only two connections for this computer. The files that find none wait for those that have one, however often they hear
// that. If one hears it also when it is alone, the transfer must end.
func TestServerIsFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 12 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "text")
		}
		var mu sync.Mutex
		connected, refused := map[string]bool{}, map[string]int{}
		b.files.hook = func(_ context.Context, call string) error {
			file, isUpload := strings.CutPrefix(call, "upload c_1:d/")
			if done, isDone := strings.CutPrefix(call, "after upload c_1:d/"); isDone {
				mu.Lock()
				delete(connected, done)
				mu.Unlock()
			}
			if !isUpload {
				return nil
			}
			mu.Lock()
			if !connected[file] && (len(connected) == 2 || file == "00") {
				refused[file]++
				mu.Unlock()
				return wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("421 too many connections")})
			}
			connected[file] = true
			mu.Unlock()
			time.Sleep(20 * time.Second)
			return nil
		}
		begin := time.Now()
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if tr.Files != (wire.FileCounts{Total: 12, Done: 11, Failed: 1}) || time.Since(begin) > 20*time.Minute {
			t.Errorf("after %v: %+v, refused %v", time.Since(begin), tr.Files, refused)
		}
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Source.Path != "d/00" || slices.ContainsFunc(b.items(tr.ID, wire.ItemDone), func(i wire.TransferItem) bool { return i.Attempts > 0 }) {
			t.Errorf("%+v has failed, and the others are %+v", it, b.items(tr.ID, wire.ItemDone))
		}
	})
}

// The same with a step that has no item to remember it: the rename of a complete copy.
func TestRenameThatNeverHappens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("d/bad", "bad")
		b.files.servers[here].put("d/good", "good")
		b.files.failing("commit c_1:d/bad", 1000, errUnreachable)
		begin := time.Now()
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) || time.Since(begin) > 10*time.Minute {
			t.Errorf("after %v: %+v", time.Since(begin), tr.Files)
		}
		b.wantTree(there, map[string]string{"d/": "", "d/good": "good"})
	})
}

// A server that has restarted can have lost what it had not yet written, and somebody can delete
// the temporary file. Then the file is copied again.
func TestCopyThatIsDamagedBeforeItsName(t *testing.T) {
	for _, test := range []struct {
		name   string
		times  int
		damage func(files map[string]*data, path string)
		want   wire.FileCounts
	}{
		{"once", 1, func(files map[string]*data, path string) { files[path].text = "\x00\x00\x00" }, wire.FileCounts{Total: 2, Done: 2}},
		{"deleted", 1, func(files map[string]*data, path string) { delete(files, path) }, wire.FileCounts{Total: 2, Done: 2}},
		{"each time", 100, func(files map[string]*data, path string) { files[path].text = "" }, wire.FileCounts{Total: 2, Done: 1, Failed: 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[here].put("d/bad", "content")
				b.files.servers[here].put("d/good", "good")
				b.files.hook = func(_ context.Context, call string) error {
					if call != "commit c_1:d/bad" {
						return nil
					}
					b.files.set(func() {
						files := b.files.servers[there].files
						for path := range files {
							if strings.HasSuffix(path, ".partial") && files[path].text == "content" && test.times > 0 {
								test.times--
								test.damage(files, path)
								break
							}
						}
					})
					return nil
				}
				tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
				if tr.Files != test.want || len(tr.Warnings) != 0 {
					t.Errorf("got %+v, %q", tr.Files, tr.Warnings)
				}
				want := map[string]string{"d/": "", "d/good": "good"}
				if test.want.Failed == 0 {
					want["d/bad"] = "content"
				} else if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Attempts != 3 || !strings.Contains(it.Error.Message, "damaged") {
					t.Errorf("got %+v, %+v", it, it.Error)
				}
				b.wantTree(there, want)
			})
		})
	}
}

// The server loses a part of the copy after it has got its name, and nobody hears how the rename has ended. What has the name then is
// not the copy, and can also be what somebody has made of it. So the user has to look at it, whatever the rule is and also if the
// transfer was cancelled. Another try must not take the damaged file for a good one: it is only there for the rules that make a
// second copy or replace the first one.
func TestCopyThatIsDamagedUnderItsName(t *testing.T) {
	for _, rule := range []string{wire.KeepBoth, wire.Skip, wire.Update, wire.Replace} {
		for _, then := range []string{"it goes on", "a restart", "a cancellation"} {
			t.Run(rule+", "+then, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.files.servers[there]
					v.timeStep = time.Second
					b.files.servers[here].put("d/bad", "content")
					b.files.servers[here].put("d/good", "good")
					wasDamaged, hasFailed := false, make(chan bool, 1)
					b.files.before("after commit c_1:d/bad", func() error {
						b.files.mu.Lock()
						defer b.files.mu.Unlock()
						if wasDamaged {
							return nil
						}
						wasDamaged, v.files["d/bad"].text = true, "damaged"
						hasFailed <- true
						return errUnreachable
					})
					tr := b.create(rule, at(there, ""), at(here, "d"))
					<-hasFailed
					switch then {
					case "a restart":
						b.crash()
					case "a cancellation":
						b.until(tr.ID, "there but for one file", func(tr wire.Transfer) bool { return tr.Files.Done == 1 })
						if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
							t.Fatal(err)
						}
					}
					time.Sleep(time.Hour)
					if tr = b.get(tr.ID); tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) {
						t.Fatalf("got %+v", tr.Files)
					}
					if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeChanged || !strings.HasPrefix(it.Error.Message, `"d/bad" is not the copy`) {
						t.Errorf("got %+v", it.Error)
					}
					b.wantTree(there, map[string]string{"d/": "", "d/good": "good", "d/bad": "damaged"})
					if tr.State == wire.TransferCancelled {
						return
					}
					want := wire.FileCounts{Total: 2, Done: 2}
					switch rule {
					case wire.Skip, wire.Update:
						_, err := b.Retry(t.Context(), tr.ID)
						if wantCode(t, err, wire.CodeChanged); b.get(tr.ID).Files != tr.Files {
							t.Errorf("another try has made %+v of %+v", b.get(tr.ID).Files, tr.Files)
						}
						b.wantTree(there, map[string]string{"d/": "", "d/good": "good", "d/bad": "damaged"})
						return
					case wire.Replace:
						want.Replaced = 1
					}
					if tr = b.again(tr.ID); tr.Files != want {
						t.Errorf("another try has made %+v", tr.Files)
					}
					if b.accounts("damaged", "content"); rule == wire.KeepBoth {
						b.wantTree(there, map[string]string{"d/": "", "d/good": "good", "d/bad": "damaged", "d/bad (2)": "content"})
					}
				})
			})
		}
	}
}

// Another file of the same transfer has failed for another reason. So another try is only for that one, and whoever has deleted the
// damaged copy gets a good one with a new transfer, as the message says. For an update, also if the old version of the file has gone
// to the trash for the copy.
func TestRetryLeavesADamagedCopy(t *testing.T) {
	for _, rule := range []string{wire.Skip, wire.Update} {
		t.Run(rule, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v, call, isDenied := b.files.servers[there], "after commit c_1:d/bad", true
				v.timeStep = time.Second
				b.files.servers[here].putAt("d/bad", "content", time.Unix(9000, 0))
				b.files.servers[here].put("d/denied", "denied")
				if rule == wire.Update {
					v.putAt("d/bad", "old", time.Unix(5000, 0))
					call = "after replace c_1:d/bad"
				}
				b.files.before("put c_1:d/denied", func() error {
					if isDenied {
						return wire.Errorf(wire.CodeRemoteDenied, "nobody may write that")
					}
					return nil
				})
				b.files.failing(call, 1, errUnreachable)
				b.once(call, func() { v.files["d/bad"].text = "damaged" })
				tr := b.finish(b.create(rule, at(there, ""), at(here, "d")).ID)
				if tr.Files.Failed != 2 {
					t.Fatalf("got %+v", tr.Files)
				}
				isDenied = false
				tr = b.again(tr.ID)
				if it := one(t, b.items(tr.ID, wire.ItemFailed)); tr.Files.Done != 1 || it.Source.Path != "d/bad" || it.Error.Code != wire.CodeChanged {
					t.Errorf("got %+v, and %+v", tr.Files, it)
				}
				_, err := b.Retry(t.Context(), tr.ID)
				wantCode(t, err, wire.CodeChanged)
				b.files.set(func() { delete(v.files, "d/bad") })
				b.finish(b.create(rule, at(there, ""), at(here, "d")).ID)
				if got := b.outside(there); !maps.Equal(got, map[string]string{"d/bad": "content", "d/denied": "denied"}) {
					t.Errorf("after a new copy: %q", got)
				}
			})
		})
	}
}

// Nobody can read the copy under its name, so nobody knows whether it is good.
func TestCopyThatNobodyCanReadUnderItsName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "content")
		b.files.failing("after commit c_1:a", 1000, Unproven{wire.Errorf(wire.CodeRemoteDenied, "cannot read the copy back")})
		tr := b.finish(b.create("", at(there, ""), at(here, "a")).ID)
		it := one(t, b.items(tr.ID, wire.ItemFailed))
		if it.Error.Code != wire.CodeChanged || !strings.Contains(it.Error.Message, "delete it") || !strings.Contains(it.Error.Message, "cannot read the copy back") {
			t.Errorf("got %+v", it.Error)
		}
		b.wantTree(there, map[string]string{"a": "content"})
	})
}

// The same for a file that replaces another one. Another try of an update could take it for unchanged, so there is none.
func TestNewVersionThatNobodyCanReadUnderItsName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].putAt("a", "content", time.Unix(9000, 0))
		b.files.servers[there].timeStep = time.Second // an update has to know the times
		b.files.servers[there].putAt("a", "old", time.Unix(5000, 0))
		b.files.failing("after replace c_1:a", 1000, Unproven{wire.Errorf(wire.CodeRemoteDenied, "cannot read the copy back")})
		tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
		it := one(t, b.items(tr.ID, wire.ItemFailed))
		if it.Error.Code != wire.CodeChanged || !strings.Contains(it.Error.Message, "look for the old version") || !strings.Contains(it.Error.Message, "cannot read the copy back") {
			t.Errorf("got %+v", it.Error)
		}
		_, err := b.Retry(t.Context(), tr.ID)
		wantCode(t, err, wire.CodeChanged)
	})
}

// After three tries, somebody looks once more how far the last one has come. If one of these two says that the new version can have its
// name, the other one takes nothing back, because it does not know more.
func TestOneOfTwoTriesCannotReadTheNewVersion(t *testing.T) {
	last := len(retryPauses) + 2
	for unproven, want := range map[int]wire.Code{last - 1: wire.CodeChanged, last: wire.CodeChanged, 0: wire.CodeRemoteError} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[here].putAt("a", "content", time.Unix(9000, 0))
			b.files.servers[there].timeStep = time.Second
			b.files.servers[there].putAt("a", "old", time.Unix(5000, 0))
			calls := 0
			b.files.before("after replace c_1:a", func() error {
				calls++
				err := error(wire.Errorf(wire.CodeRemoteDenied, "nobody may look at it"))
				if calls == unproven {
					return Unproven{err}
				}
				return err
			})
			tr := b.finish(b.create(wire.Update, at(there, ""), at(here, "a")).ID)
			if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != want || calls != last {
				t.Errorf("call %d of %d says that it can have its name: got %+v", unproven, calls, it.Error)
			}
		})
	}
}

// The disk of the target is away while a copy gets its name. The disk below has another file of that name, which says nothing about
// the copy.
func TestOtherFileOnTheDiskBelow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "content")
		disk := b.mountDisk()
		disk.below.put("usb/a", "of somebody else")
		b.once("commit c_1:usb/a", disk.swapDisk)
		tr := b.create("", at(there, "usb"), at(here, "a"))
		time.Sleep(10 * time.Minute)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Files.Failed != 0 {
			t.Errorf("without its disk: %s, %+v, %+v", tr.State, tr.Files, tr.Reason)
		}
		b.files.set(disk.swapDisk)
		if tr = b.finish(tr.ID); tr.Files.Done != 1 {
			t.Errorf("got %+v", tr.Files)
		}
		b.wantTree(there, map[string]string{"usb/": "", "usb/a": "content"})
	})
}

// The answer to a rename is lost, and just while the next try looks, the disk is away. It is back before anybody asks for the disk. The copy has its name there,
// so it is neither given up nor made a second time, whatever the disk below has.
func TestDiskIsAwayForOneLookAtACopy(t *testing.T) {
	t.Parallel()
	for name, below := range map[string]string{"nothing below": "", "another file below": "usb/a", "a folder below": "usb/a/b"} {
		for _, rule := range []string{wire.KeepBoth, wire.Skip} {
			t.Run(name+", "+rule, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					b.files.servers[here].put("a", "content")
					disk := b.mountDisk()
					if below != "" {
						disk.below.put(below, "of somebody else")
					}
					looks := 0
					b.files.before("commit c_1:usb/a", func() error {
						if looks++; looks == 2 {
							b.files.set(disk.swapDisk)
						}
						return nil
					})
					b.files.before("after commit c_1:usb/a", func() error {
						switch looks {
						case 1:
							return errBadLuck
						case 2:
							b.files.set(disk.swapDisk)
						}
						return nil
					})
					tr := b.finish(b.create(rule, at(there, "usb"), at(here, "a")).ID)
					if it := b.items(tr.ID, "")[0]; it.State != wire.ItemDone || it.Target.Path != "usb/a" || looks != 3 {
						t.Errorf("after %d looks: %s at %q, %+v", looks, it.State, it.Target.Path, it.Error)
					}
					b.wantTree(there, map[string]string{"usb/": "", "usb/a": "content"})
				})
			})
		}
	}
}

// Between two tries nothing happens in a transfer, and the user has to see why.
func TestReasonBetweenTwoTries(t *testing.T) {
	t.Parallel()
	for _, failing := range []string{"upload c_1:d/a", "commit c_1:d/a", "list local:d", "mkdir c_1:d"} {
		t.Run(failing, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t, here, there, "c_2")
				b.files.servers[here].put("d/a", "a")
				for i := range 200 {
					b.files.servers[here].put(fmt.Sprintf("other/%03d", i), "content")
				}
				left := 2
				b.files.hook = func(_ context.Context, call string) error {
					if strings.HasPrefix(call, "upload c_2") {
						time.Sleep(200 * time.Millisecond) // so that the scheduler has something to do
					}
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					if call != failing || left == 0 {
						return nil
					}
					left--
					return wire.Errorf(wire.CodeRemoteError, "bad luck")
				}
				other := b.create("", at("c_2", ""), at(here, "other"))
				a := b.listen(0)
				tr := b.create("", at(there, ""), at(here, "d"))
				for _, pause := range []time.Duration{firstPause - time.Second, 29 * time.Second} {
					time.Sleep(pause)
					got := b.get(tr.ID)
					if got.State != wire.TransferWaiting || got.Reason.Code != wire.CodeRemoteError || got.Reason.Message != "bad luck" || !got.Reason.Retryable {
						t.Errorf("between two tries: %+v, %+v", got, got.Reason)
					}
				}
				if got := b.finish(tr.ID); got.Files.Done != 1 || got.Reason != nil {
					t.Errorf("at the end: %+v, %+v", got, got.Reason)
				}
				time.Sleep(time.Second)
				a.mu.Lock()
				defer a.mu.Unlock()
				events := 0
				for _, seen := range a.changed {
					if seen.ID == tr.ID {
						events++
					}
				}
				if done := b.get(other.ID).Files.Done; events > 20 || done < 100 {
					t.Errorf("%d events; the other transfer has copied %d files", events, done)
				}
			})
		})
	}
	// As long as something else goes on, there is nothing to explain.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("d/bad", "bad")
		b.files.servers[here].put("d/large", strings.Repeat("x", 100))
		b.files.hook = func(_ context.Context, call string) error {
			if call == "upload c_1:d/bad" {
				return wire.Errorf(wire.CodeRemoteError, "bad luck")
			}
			time.Sleep(time.Second)
			return nil
		}
		tr := b.create("", at(there, ""), at(here, "d"))
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Bytes.Done > 0 })
		time.Sleep(2 * time.Second)
		if got := b.get(tr.ID); got.State != wire.TransferActive {
			t.Errorf("got %+v, %+v", got, got.Reason)
		}
	})
}

// What is left of a cancelled transfer is deleted later if the server does not answer. Until then
// the user knows of it.
func TestCleaningThatIsNotDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		b.files.servers[here].put("home/a", strings.Repeat("x", 100))
		tr := b.create("", at(there, ""), at(here, "home/a"))
		time.Sleep(10 * time.Second)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if got := b.get(tr.ID).Warnings; len(got) != 1 || !strings.HasPrefix(got[0], `An unfinished copy of "`+names.OnThisComputer("home/a")+`" may still be at the target, with "`) {
			t.Errorf("without the server: %q", got)
		}
		a := b.listen(0)
		b.files.set(func() { b.files.servers[there].down = nil })
		time.Sleep(longestPause)
		if got := b.get(tr.ID).Warnings; len(got) != 0 {
			t.Errorf("afterwards: %q", got)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if n := len(a.changed); n == 0 || len(a.changed[n-1].Warnings) != 0 {
			t.Errorf("nobody has told that it is done: %+v", a.changed)
		}
	})
}

// A server that refuses every rename and every deletion. The warnings are in each event, so
// there must not be hundreds of them.
func TestManyWarnings(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		const n = 2 * mostWarnings
		for i := range n {
			b.files.servers[here].put(fmt.Sprintf("d/%03d", i), "content")
		}
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "commit") || strings.HasPrefix(call, "discard") {
				return wire.Errorf(wire.CodeRemoteDenied, "not allowed")
			}
			return nil
		}
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if len(tr.Warnings) != mostWarnings+1 || !strings.Contains(tr.Warnings[mostWarnings], fmt.Sprintf("not shown here: %d.", n+1-mostWarnings)) { // one more for the marker
			t.Errorf("%d warnings, the last one is %q", len(tr.Warnings), tr.Warnings[len(tr.Warnings)-1])
		}
	})
}

// The warnings name only the first ones, and the list of files has no folders. So there is a list of all that was chosen.
func TestNewNamesOfManyFolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		var sources []wire.Location
		for n := range mostNewNames + 2 {
			name := fmt.Sprintf("d%02d", n)
			b.files.servers[here].put(name+"/", "")
			b.files.servers[there].put(name, "a file")
			sources = append(sources, at(here, name))
		}
		b.files.servers[here].put("d00/inside", "x")
		tr := b.finish(b.create(wire.KeepBoth, at(there, ""), sources...).ID)
		if len(tr.Notes) != mostNewNames+1 || len(tr.Warnings) != 0 || !strings.Contains(tr.Notes[mostNewNames], `"filebridge transfers `+tr.ID+`"`) {
			t.Errorf("got the notes %q and the warnings %q", tr.Notes, tr.Warnings)
		}
		page, err := b.Chosen(t.Context(), tr.ID, "")
		if err != nil || len(page.Items) != len(sources) || page.Next != nil {
			t.Fatalf("got %+v, %v", page, err)
		}
		for n, it := range page.Items {
			if it.Source != sources[n] || it.State != wire.ItemDone || it.Kind == nil || *it.Kind != wire.Folder || it.Target.Path != sources[n].Path+" (2)" {
				t.Errorf("got %+v", it)
			}
		}
		if it := one(t, b.items(tr.ID, "")); it.Source.Path != "d00/inside" {
			t.Errorf("got %+v", it)
		}
	})
}

// Some states are only for the queue. Clients do not know them, so what is in one is not in the list yet.
func TestChosenWithoutAState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, there, "c_2")
		b.files.servers["c_2"].put("d/a", "x")
		b.files.servers["c_2"].down = errUnreachable
		tr := b.create(wire.KeepBoth, at(there, ""), at("c_2", "d"))
		time.Sleep(time.Minute)
		for range 2 {
			if page, err := b.Chosen(t.Context(), tr.ID, ""); err != nil || len(page.Items) != 0 {
				t.Errorf("got %+v, %v", page, err)
			}
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// A folder that was read only in part has failed, but it is at the target with its new name. One that could not be read at all
// is not there.
func TestNewNamesOfFailedFolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for _, name := range []string{"part", "none"} {
			b.files.servers[here].put(name+"/a", "x")
			b.files.servers[there].put(name, "a file")
		}
		b.files.servers[here].hidden["part"] = "a name is no text"
		b.files.failing("list local:none", 100, errBadLuck)
		tr := b.finish(b.create(wire.KeepBoth, at(there, ""), at(here, "part"), at(here, "none")).ID)
		page, err := b.Chosen(t.Context(), tr.ID, "")
		if err != nil || len(page.Items) != 1 || page.Items[0].Target.Path != "part (2)" || page.Items[0].State != wire.ItemFailed || tr.Files.Failed != 2 {
			t.Errorf("got %+v, %v, %+v", page, err, tr.Files)
		}
	})
}

// The old name of what comes back from the trash is only in the sources of the transfer. So each of them has its line, also a
// folder that could not be put back.
func TestNewNamesOfARestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/a", "x")
		v.put("f", "old")
		v.put("g", "old")
		removed := b.finish(b.remove(at(there, "d"), at(there, "f"), at(there, "g")).ID)
		v.put("g", "new")
		b.files.failing("move c_1:"+plainPath(b.entryPlace("d")), 100, &Refused{Err: errBadLuck, Lasting: true})
		tr := b.finish(b.putBack(removed.ID).ID)
		page, err := b.Chosen(t.Context(), tr.ID, "")
		if err != nil || tr.Files.Failed != 1 || len(page.Items) != len(tr.Sources) {
			t.Fatalf("got %+v, %v, %+v", page, err, tr)
		}
		for n, want := range []string{"d", "f", "g (2)"} {
			if it := page.Items[n]; it.Target.Path != want || (it.State == wire.ItemFailed) != (n == 0) || !strings.HasPrefix(want, tr.Sources[n].Path) {
				t.Errorf("%s: got %+v", tr.Sources[n].Path, it)
			}
		}
	})
}

func TestDeletedConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("d/a", "a")
		b.files.servers[here].put("d/b", "b")
		var once atomic.Bool
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "upload") && once.CompareAndSwap(false, true) {
				b.files.set(func() { delete(b.files.servers, there) })
			}
			return nil
		}
		begin := time.Now()
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if tr.Files != (wire.FileCounts{Total: 2, Failed: 2}) || time.Since(begin) > time.Second {
			t.Errorf("got %+v after %v", tr.Files, time.Since(begin))
		}
		for _, it := range b.items(tr.ID, "") {
			if it.Error.Code != wire.CodeNotFound {
				t.Errorf("got %+v", it.Error)
			}
		}
	})
}

func TestAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("d/bad", "bad content")
		b.files.servers[here].put("d/good", "good")
		// The upload fails at its third part, so each attempt leaves something.
		parts := 0
		times := b.files.timeline("upload c_1:d/bad", func() error {
			if parts++; parts%3 != 0 {
				return nil
			}
			return wire.Errorf(wire.CodeRemoteError, "broken")
		})
		tr := b.create("", at(there, ""), at(here, "d"))
		time.Sleep(10 * time.Second)
		it := b.items(tr.ID, wire.ItemQueued)
		if len(it) != 1 || it[0].Attempts != 2 || it[0].Error == nil || it[0].Error.Message != "broken" {
			t.Errorf("between two attempts: %+v", it)
		}
		tr = b.finish(tr.ID)
		if want := []time.Duration{0, 5 * time.Second, 35 * time.Second}; !slices.Equal(slices.Compact(times()), want) {
			t.Errorf("the attempts were at %v, want %v", times(), want)
		}
		if left := b.files.temporary(); left != nil {
			t.Errorf("the transfer is finished, but %v is left", left)
		}
		if tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) || tr.State != wire.TransferFinished {
			t.Errorf("got %+v", tr)
		}
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Attempts != 3 || it.Error.Message != "broken" {
			t.Errorf("got %+v", it)
		}
		b.files.set(func() { b.files.hook = nil })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		tr = b.finish(tr.ID)
		if tr.Files != (wire.FileCounts{Total: 2, Done: 2}) || tr.Bytes != (wire.ByteCounts{Total: 15, Done: 15}) {
			t.Errorf("after Retry: %+v", tr)
		}
		if b.files.temporary() != nil {
			t.Error("a temporary file is left")
		}
	})
}

// A finished transfer has nothing more to do, not even to delete something.
func TestFinishedMeansClean(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "content")
		b.files.hook = func(_ context.Context, call string) error {
			switch {
			case strings.HasPrefix(call, "discard"):
				time.Sleep(time.Minute)
			case strings.HasPrefix(call, "after upload"):
				return wire.Errorf(wire.CodeRemoteError, "broken")
			}
			return nil
		}
		tr := b.create("", at(there, ""), at(here, "a"))
		b.until(tr.ID, "a failure", func(t wire.Transfer) bool { return t.Files.Failed == 1 })
		if tr = b.get(tr.ID); tr.State != wire.TransferActive || len(b.files.temporary()) != 1 {
			t.Errorf("before the rest is deleted: %+v", tr)
		}
		if tr = b.finish(tr.ID); b.files.temporary() != nil {
			t.Error("the rest is still there")
		}
	})
}

// An upload that proves nothing is not a copy.
func TestUnverifiedCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		b.files.unverified = true
		tr := b.finish(b.create("", at(there, ""), at(here, "a")).ID)
		if tr.Files != (wire.FileCounts{Total: 1, Failed: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		b.wantTree(there, map[string]string{})
	})
}

func TestSourceThatChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		for _, name := range []string{"d/changed", "d/gone", "d/folder", "d/same"} {
			source.put(name, "old")
		}
		var once atomic.Bool
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "mkdir") && once.CompareAndSwap(false, true) {
				b.files.set(func() {
					source.put("d/changed", "new and longer")
					delete(source.files, "d/gone")
					delete(source.files, "d/folder")
					source.put("d/folder/a", "a")
				})
			}
			return nil
		}
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if tr.Files != (wire.FileCounts{Total: 4, Done: 2, Failed: 2}) {
			t.Errorf("got %+v", tr.Files)
		}
		b.wantTree(there, map[string]string{"d/": "", "d/changed": "new and longer", "d/same": "old"})
		codes := map[string]wire.Code{}
		for _, it := range b.items(tr.ID, wire.ItemFailed) {
			codes[it.Source.Path] = it.Error.Code
		}
		if want := map[string]wire.Code{"d/gone": wire.CodePathNotFound, "d/folder": wire.CodeNotAFolder}; !maps.Equal(codes, want) {
			t.Errorf("got %v, want %v", codes, want)
		}
	})
}

// Somebody else takes a name between the plan and the end of the upload.
func TestNameThatIsTakenLater(t *testing.T) {
	for _, test := range []struct {
		when       string
		onConflict string
		names      []string // at the target before the call
		state      wire.ItemState
		target     string
	}{
		{"upload c_1:d/a.txt", wire.KeepBoth, []string{"d/a.txt"}, wire.ItemDone, "d/a (2).txt"},
		{"upload c_1:d/a.txt", wire.Skip, []string{"d/a.txt"}, wire.ItemSkipped, "d/a.txt"},
		{"commit c_1:d/a.txt", wire.KeepBoth, []string{"d/a.txt"}, wire.ItemDone, "d/a (2).txt"},
		{"commit c_1:d/a.txt", wire.KeepBoth, []string{"d/A.txt", "d/a (2).txt"}, wire.ItemDone, "d/a (4).txt"},
		{"commit c_1:d/a.txt", wire.Skip, []string{"d/a.txt"}, wire.ItemSkipped, "d/a.txt"},
	} {
		t.Run(fmt.Sprint(test.when, test.onConflict, test.names), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				target := b.files.servers[there]
				target.names.IgnoreCase = true
				b.files.servers[here].put("d/a.txt", "ours")
				b.files.servers[here].put("d/a (3).txt", "also ours")
				b.files.hook = func(_ context.Context, call string) error {
					if call == test.when {
						b.files.set(func() {
							for _, name := range test.names {
								if target.files[name] == nil {
									target.put(name, "theirs")
								}
							}
						})
					}
					return nil
				}
				tr := b.finish(b.create(test.onConflict, at(there, ""), at(here, "d")).ID)
				if got := b.targets(tr.ID)["d/a.txt"]; got != string(test.state)+" "+test.target {
					t.Errorf("got %q, want %s %s", got, test.state, test.target)
				}
				want := map[string]string{"d/": "", "d/a (3).txt": "also ours"}
				for _, name := range test.names {
					want[name] = "theirs"
				}
				if test.state == wire.ItemDone {
					want[test.target] = "ours"
				}
				b.wantTree(there, want)
			})
		})
	}
}

// On Windows, a file from a server can have a name that is the short one of something else in the target folder. No list shows that. Whatever
// the user wants in place of files with the same name, that one is none of them.
func TestShortNamesAtTheTarget(t *testing.T) {
	for onConflict, want := range map[string]string{
		wire.KeepBoth: "done LONGNA~1 (2).TXT", wire.Skip: "skipped LONGNA~1.TXT", wire.Replace: "skipped LONGNA~1.TXT", wire.Update: "skipped LONGNA~1.TXT",
	} {
		t.Run(onConflict, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				target := b.files.servers[there]
				target.names.IgnoreCase, target.names.ShortNames = true, true
				target.put("long name.txt", "mine")
				target.put("long folder/a.txt", "mine")
				target.short = map[string]string{"LONGNA~1.TXT": "long name.txt", "LONGFO~1": "long folder"}
				source := b.files.servers[here]
				source.put("LONGNA~1.TXT", "ours") // of the same size and time, so an update could take it for an old copy
				source.files["LONGNA~1.TXT"].mtime = target.files["long name.txt"].mtime
				source.put("LONGFO~1/a.txt", "ours")
				source.put("LONGFO~1/sub/b.txt", "ours")
				source.put("other/a.txt", "ours")
				tr := b.finish(b.create(onConflict, at(there, ""), at(here, "LONGNA~1.TXT"), at(here, "LONGFO~1"), at(here, "other")).ID)
				if got := b.targets(tr.ID)["LONGNA~1.TXT"]; got != want {
					t.Errorf("got %q, want %q", got, want)
				}
				all := map[string]string{"long name.txt": "mine", "long folder/": "", "long folder/a.txt": "mine", "other/": "", "other/a.txt": "ours"}
				if onConflict == wire.KeepBoth {
					all["LONGNA~1 (2).TXT"] = "ours"
				}
				b.wantTree(there, all)
				for _, it := range slices.Concat(b.items(tr.ID, wire.ItemSkipped), b.items(tr.ID, wire.ItemFailed)) {
					if onConflict != wire.Skip && !strings.Contains(it.Error.Message, "is the short name that Windows") {
						t.Errorf("%s: %s", it.Source.Path, it.Error.Message)
					}
				}
			})
		})
	}
}

// A rename to such a name says what has it, because no list shows that.
func TestRenameToAShortName(t *testing.T) {
	for onConflict, want := range map[string]wire.ItemState{"": wire.ItemFailed, wire.Skip: wire.ItemSkipped} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			target := b.files.servers[there]
			target.names.IgnoreCase, target.names.ShortNames = true, true
			target.put("long name.txt", "mine")
			target.put("a.txt", "ours")
			target.put("b.txt", "ours")
			target.short = map[string]string{"LONGNA~1.TXT": "long name.txt"}
			it := one(t, b.items(b.finish(b.renameTo("a.txt", "LONGNA~1.TXT", onConflict).ID).ID, ""))
			if it.State != want || it.Error.Code != wire.CodeExists || !strings.Contains(it.Error.Message, `"LONGNA~1.TXT" is the short name that Windows has given to "long name.txt"`) {
				t.Errorf("%q: %s, %+v", onConflict, it.State, it.Error)
			}
			it = one(t, b.items(b.finish(b.renameTo("a.txt", "b.txt", onConflict).ID).ID, ""))
			if it.State != want || !strings.Contains(it.Error.Message, "exists already") {
				t.Errorf("%q: %s, %+v", onConflict, it.State, it.Error)
			}
			b.wantTree(there, map[string]string{"long name.txt": "mine", "a.txt": "ours", "b.txt": "ours"})
		})
	}
}

// Two transfers that are planned at the same time choose the same name.
func TestTwoTransfersToOneName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("x/a", strings.Repeat("x", 100))
		b.files.servers[here].put("y/a", strings.Repeat("y", 100))
		b.files.hook = func(context.Context, string) error { time.Sleep(time.Second); return nil }
		a := b.listen(0)
		x, y := b.create("", at(there, ""), at(here, "x/a")), b.create("", at(there, ""), at(here, "y/a"))
		b.finish(x.ID)
		b.finish(y.ID)
		a.mu.Lock()
		for _, seen := range a.changed {
			if seen.State == wire.TransferWaiting {
				t.Errorf("the second one shows an error: %+v", seen.Reason)
			}
		}
		a.mu.Unlock()
		names := map[string]bool{one(t, b.items(x.ID, "")).Target.Path: true, one(t, b.items(y.ID, "")).Target.Path: true}
		if !maps.Equal(names, map[string]bool{"a": true, "a (2)": true}) {
			t.Errorf("got the names %v", names)
		}
		if n := b.files.most; n != 1 {
			t.Errorf("%d uploads to one name at the same time", n)
		}
	})
}

// If the first one needs long, whoever waits for its name says so, and does not ask all the time.
func TestLongWaitForAName(t *testing.T) {
	for name, make := range map[string]func(b *bench) wire.Transfer{
		"copy":   func(b *bench) wire.Transfer { return b.create("", at(there, ""), at(here, "y/a")) },
		"rename": func(b *bench) wire.Transfer { return b.renameTo("old", "a", wire.KeepBoth) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[here].put("x/a", "x")
				b.files.servers[here].put("y/a", "y")
				b.files.servers[there].put("old", "y")
				release := b.hold("upload c_1:a")
				first := b.create("", at(there, ""), at(here, "x/a"))
				time.Sleep(time.Second)
				second := make(b)
				time.Sleep(time.Hour)
				tr := b.get(second.ID)
				if tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeInUse || !strings.Contains(tr.Reason.Message, `waits, because something else is on its way to the name "a"`) {
					t.Errorf("got %+v, %+v", tr, tr.Reason)
				}
				b.mu.Lock()
				served := b.served
				b.mu.Unlock()
				if served > 4*60 {
					t.Errorf("there were %d steps in an hour", served)
				}
				call := map[string]string{"copy": "upload c_1:a (2)", "rename": "move c_1:old"}[name]
				works := b.hold(call)
				release()
				b.finish(first.ID)
				time.Sleep(2 * time.Minute)
				if it := one(t, b.items(second.ID, "")); it.State != wire.ItemCopying && it.State != wire.ItemMoving || it.Error != nil {
					t.Errorf("at work: got %+v, %+v", it, it.Error)
				}
				works()
				b.finish(second.ID)
				if it := one(t, b.items(second.ID, "")); it.State != wire.ItemDone || it.Target.Path != "a (2)" || it.Error != nil || it.Attempts != 0 {
					t.Errorf("got %+v, %+v", it, it.Error)
				}
			})
		})
	}
}

// A copy that was started twice. The second one finds every name taken, and must not list the
// folder for each of them.
func TestSameCopyTwice(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		const n = 200
		want := map[string]string{"photos/": ""}
		for i := range n {
			name := fmt.Sprintf("photos/%04d", i)
			b.files.servers[here].put(name+".jpg", name)
			want[name+".jpg"], want[name+" (2).jpg"] = name, name
		}
		b.files.waiting("mkdir") // so that neither finds the folder of the other one when it chooses its name
		one, two := b.create("", at(there, ""), at(here, "photos")), b.create("", at(there, ""), at(here, "photos"))
		for _, tr := range []wire.Transfer{one, two} {
			if tr = b.finish(tr.ID); tr.Files.Done != n {
				t.Errorf("got %+v", tr.Files)
			}
		}
		b.wantTree(there, want)
		if listed := b.files.count("list c_1:photos"); listed > 5 {
			t.Errorf("the folder was listed %d times", listed)
		}
	})
}

// slowly makes every part of an upload take a second.
func (f *fakeFiles) slowly() {
	f.set(func() {
		f.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "upload") {
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
			return nil
		}
	})
}

func TestPauseAndResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		for i := range 10 {
			b.files.servers[here].put(fmt.Sprint("d/", i), strings.Repeat("x", 100))
		}
		tr := b.create("", at(there, ""), at(here, "d"))
		if tr, err := b.Resume(t.Context(), tr.ID); err != nil || tr.State != wire.TransferActive {
			t.Errorf("Resume without a pause: %+v, %v", tr, err)
		}
		time.Sleep(10 * time.Second)
		if n := len(b.items(tr.ID, wire.ItemCopying)); n != workers {
			t.Errorf("%d files are being copied, want %d", n, workers)
		}
		for range 2 {
			tr, err := b.Pause(t.Context(), tr.ID)
			if err != nil || tr.State != wire.TransferPaused || tr.Speed != 0 {
				t.Errorf("after Pause: %+v, %v", tr, err)
			}
		}
		time.Sleep(time.Second)
		if left := b.files.temporary(); left != nil {
			t.Errorf("a second after the pause, %v are left", left)
		}
		if n := len(b.items(tr.ID, wire.ItemQueued)); n != 10 {
			t.Errorf("%d files wait, want 10", n)
		}
		calls := b.files.count("")
		time.Sleep(time.Hour)
		if n := b.files.count("") - calls; n != 0 {
			t.Errorf("%d calls in the pause", n)
		}
		if tr := b.get(tr.ID); tr.Files.Done != 0 || tr.State != wire.TransferPaused || tr.Bytes.Done != 0 {
			t.Errorf("in the pause: %+v", tr)
		}
		b.crash() // it is still paused after a restart
		time.Sleep(time.Hour)
		if n := b.files.count("") - calls; n != 0 {
			t.Errorf("%d calls in the pause, after a restart", n)
		}
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr := b.finish(tr.ID); tr.Files.Done != 10 {
			t.Errorf("got %+v", tr.Files)
		}
		for _, it := range b.items(tr.ID, "") {
			if it.Attempts != 0 {
				t.Errorf("the pause has cost an attempt: %+v", it)
			}
		}
	})
}

func TestCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		for i := range 10 {
			b.files.servers[here].put(fmt.Sprint("d/", i), strings.Repeat("x", 40))
		}
		tr := b.create("", at(there, ""), at(here, "d"))
		wantCode(t, b.Remove(t.Context(), tr.ID), wire.CodeInUse)
		tr = b.until(tr.ID, "half done", func(t wire.Transfer) bool { return t.Files.Done == 4 })
		time.Sleep(3 * time.Second)
		for range 2 {
			tr, err := b.Cancel(t.Context(), tr.ID)
			if err != nil || tr.State != wire.TransferCancelled || tr.FinishedAt == nil {
				t.Errorf("after Cancel: %+v, %v", tr, err)
			}
		}
		time.Sleep(time.Second)
		want := map[string]string{"d/": ""}
		for i := range 4 {
			want[fmt.Sprint("d/", i)] = strings.Repeat("x", 40)
		}
		b.wantTree(there, want) // and no temporary file
		if done, rest := len(b.items(tr.ID, wire.ItemDone)), len(b.items(tr.ID, wire.ItemCancelled)); done != 4 || rest != 6 || len(b.items(tr.ID, wire.ItemQueued)) != 0 {
			t.Errorf("%d files are done and %d cancelled", done, rest)
		}
		for name, call := range map[string]func(context.Context, string) (wire.Transfer, error){"Pause": b.Pause, "Resume": b.Resume, "Retry": b.Retry} {
			if tr, err := call(t.Context(), tr.ID); err != nil || tr.State != wire.TransferCancelled {
				t.Errorf("%s after Cancel: %+v, %v", name, tr, err)
			}
		}
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		_, err := b.Get(t.Context(), tr.ID)
		wantCode(t, err, wire.CodeNotFound)
		b.wantTree(there, want)
	})
}

// The rest of an upload is deleted as soon as the server is back, even if the transfer is
// long gone from the list.
func TestCancelAndRemoveWhileOffline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		b.files.servers[here].put("a", strings.Repeat("x", 100))
		b.files.servers[there].put("other.partial", "of somebody else")
		tr := b.create("", at(there, ""), at(here, "a"))
		time.Sleep(10 * time.Second)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		time.Sleep(10 * time.Second)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		b.crash()
		time.Sleep(time.Hour)
		if n := len(b.files.temporary()); n != 2 {
			t.Fatalf("%d temporary files, want ours and another one", n)
		}
		unfinished := func(connection, want string) {
			t.Helper()
			what, err := b.Unfinished(t.Context(), connection)
			if err != nil || !strings.HasPrefix(what, want) || want == "" && what != "" {
				t.Errorf("unfinished at %s: %q, %v; want %q", connection, what, err, want)
			}
		}
		ours := b.files.temporary()
		slices.Sort(ours) // the other one is called other.partial
		unfinished(there, `An unfinished copy of "`+names.OnThisComputer("a")+`" may still be at the target, with "`+strings.TrimSuffix(strings.TrimPrefix(ours[0], "fb-"), ".partial"))
		unfinished(here, "")
		b.files.set(func() { b.files.servers[there].down = nil })
		time.Sleep(longestPause + time.Second)
		b.wantTree(there, map[string]string{"other.partial": "of somebody else"})
		unfinished(there, "")
	})
}

func TestRestThatCannotBeDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		b.files.failing("discard", 100, wire.Errorf(wire.CodeRemoteDenied, "not allowed"))
		b.files.servers[here].put("a", strings.Repeat("x", 100))
		tr := b.create("", at(there, ""), at(here, "a"))
		time.Sleep(10 * time.Second)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		for _, call := range []string{"discard c_1:a", "discard c_1:marker"} {
			if n := b.files.count(call); n != 3 && n != 4 {
				t.Errorf("%d times %s", n, call)
			}
		}
		id := strings.TrimSuffix(strings.TrimPrefix(b.files.temporary()[0], "fb-"), ".partial")
		tr = b.get(tr.ID)
		if len(tr.Warnings) != 2 || !strings.Contains(tr.Warnings[0], id) || !strings.HasPrefix(tr.Warnings[1], `The small file "fb-`) ||
			!strings.Contains(tr.Warnings[0], "not allowed") || !strings.Contains(tr.Warnings[1], "not allowed") {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
	})
}

func TestFairShare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		for i := range 40 {
			b.files.servers[here].put(fmt.Sprintf("many/%02d", i), "1234")
			b.files.servers[here].put(fmt.Sprintf("late/%02d", i), "1234")
		}
		first := b.create("", at(there, ""), at(here, "many"))
		time.Sleep(11 * time.Second)
		second := b.create("", at(there, ""), at(here, "late"))
		b.until(first.ID, "at a point where the workers are free", func(t wire.Transfer) bool { return t.Files.Done == 12 })
		before := b.get(first.ID).Files.Done
		time.Sleep(31 * time.Second)
		// A file takes five seconds.
		if a, c := b.get(first.ID).Files.Done-before, b.get(second.ID).Files.Done; a != 12 || c < 12 || c > 13 {
			t.Errorf("in the same time, one transfer got %d files and the other %d", a, c)
		}
		b.finish(first.ID)
		b.finish(second.ID)
		if b.files.most != workers+1 {
			t.Errorf("%d uploads at the same time, want %d, and one for the start of the second transfer", b.files.most, workers)
		}
	})
}

// Files that take hours must not keep every other transfer from beginning.
func TestSmallNextToLarge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		for i := range 3 * workers {
			b.files.servers[here].put(fmt.Sprint("large/", i), strings.Repeat("x", 3600*partSize))
			b.files.servers[here].put(fmt.Sprint("small/", i), "x")
		}
		b.create("", at(there, ""), at(here, "large"))
		time.Sleep(time.Minute)
		begin := time.Now()
		for i := range 3 * workers {
			b.create("", at(there, ""), at(here, fmt.Sprint("small/", i)))
		}
		all, err := b.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, tr := range all[:3*workers] {
			b.finish(tr.ID)
		}
		if took := time.Since(begin); took > time.Minute {
			t.Errorf("the small files took %v", took)
		}
		if b.files.most > 2*workers {
			t.Errorf("%d uploads at the same time", b.files.most)
		}
	})
}

// A frozen server gives neither an answer nor an error for minutes. Its transfer must not keep
// the others waiting, and must not begin more and more files either.
func TestTransferThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, there, "c_2")
		for i := range 20 {
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "text")
		}
		thawed := make(chan struct{})
		b.files.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "upload c_1") {
				select {
				case <-ctx.Done():
				case <-thawed:
				}
			}
			return nil
		}
		hanging := b.create("", at(there, ""), at(here, "d"))
		time.Sleep(time.Second)
		begin := time.Now()
		b.finish(b.create("", at("c_2", ""), at(here, "d")).ID)
		if took := time.Since(begin); took > 2*quietLimit {
			t.Errorf("the other transfer took %v", took)
		}
		time.Sleep(10 * time.Minute)
		if n := len(b.items(hanging.ID, wire.ItemCopying)); n != workers {
			t.Errorf("%d files of the hanging transfer are on their way, want %d", n, workers)
		}
		close(thawed)
		b.finish(hanging.ID)
		if b.files.most > 2*workers {
			t.Errorf("%d uploads at the same time", b.files.most)
		}
	})
}

// A step that seems to end the engine each time must not keep it from ever working again.
func TestStepThatCrashes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("d/bad", "bad")
		var starts []time.Time
		crashed := make(chan bool, 1)
		b.files.hook = func(ctx context.Context, call string) error {
			if call == "upload c_1:d/bad" && len(starts) < 5 {
				starts = append(starts, time.Now())
				b.files.set(func() { b.files.dead = true })
				crashed <- true
				<-ctx.Done()
			}
			return nil
		}
		b.create("", at(there, ""), at(here, "d"))
		var pauses []time.Duration
		for i := range 5 {
			begin := time.Now()
			<-crashed
			pauses = append(pauses, time.Since(begin).Round(time.Millisecond)) // the database waits for a microsecond if it is busy
			if i == 4 {
				break
			}
			b.crash()
		}
		if want := []time.Duration{0, 0, 5 * time.Second, 10 * time.Second, 20 * time.Second}; !slices.Equal(pauses, want) {
			t.Errorf("the pauses before the step are %v, want %v", pauses, want)
		}

		// The fifth time was the last one. An end in good order counts as a new beginning.
		b.crash()
		time.Sleep(41 * time.Second)
		all, err := b.List(t.Context())
		if err != nil || len(all) != 1 || all[0].State != wire.TransferFinished || all[0].Files.Done != 1 {
			t.Errorf("got %+v, %v", all, err)
		}
	})
}

// A new transfer is a reason to try a connection again at once.
func TestCreateOpensGates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		b.files.servers[there].down = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
		old := b.create("", at(there, ""), at(here, "a"))
		time.Sleep(time.Hour)
		if _, err := b.Cancel(t.Context(), old.ID); err != nil {
			t.Fatal(err)
		}
		b.files.set(func() { b.files.servers[there].down = nil })
		begin := time.Now()
		if tr := b.finish(b.create("", at(there, ""), at(here, "a")).ID); tr.Files.Done != 1 || time.Since(begin) > time.Second {
			t.Errorf("after %v: %+v", time.Since(begin), tr)
		}
	})
}

// After a restart the disk of the target may not be mounted.
func TestTargetThatIsNotThere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		target := b.files.servers[there]
		target.put("disk/backup/", "")
		for i := range 6 {
			b.files.servers[here].put(fmt.Sprint("d/", i), "content")
		}
		tr := b.create("", at(there, "disk/backup"), at(here, "d"))
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		var disk map[string]*data
		b.files.set(func() {
			disk, target.files, target.folders = target.files, map[string]*data{}, map[string]bool{"": true, "disk": true}
		})
		b.crash()
		time.Sleep(time.Hour)
		tr = b.get(tr.ID)
		if tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodePathNotFound || tr.Files.Failed != 0 {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		b.wantTree(there, map[string]string{"disk/": ""})
		b.files.set(func() {
			target.files = disk
			target.folders["disk/backup"], target.folders["disk/backup/d"] = true, true
		})
		if tr = b.finish(tr.ID); tr.Files.Done != 6 || b.files.temporary() != nil {
			t.Errorf("got %+v", tr)
		}
	})
}

// Nothing goes on while the database cannot be written: afterwards nobody would know what
// was done.
func TestDatabaseThatCannotBeWritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		for i := range 10 {
			b.files.servers[here].put(fmt.Sprint("d/", i), "content")
		}
		tr := b.create("", at(there, ""), at(here, "d"))
		b.until(tr.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		change := func(statement string) {
			t.Helper()
			for _, table := range []string{"items", "uploads"} {
				err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
					_, err := tx.Exec(strings.ReplaceAll(statement, "TABLE", table))
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		change("CREATE TRIGGER TABLE_full BEFORE UPDATE ON TABLE BEGIN SELECT raise(ABORT, 'the disk is full'); END")
		time.Sleep(time.Minute)
		tr = b.get(tr.ID)
		if tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodeInternal || !strings.Contains(tr.Reason.Message, "the disk is full") {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		uploads := b.files.count("upload")
		time.Sleep(time.Hour)
		if n := b.files.count("upload") - uploads; n != 0 {
			t.Errorf("%d uploads that nobody has written down", n)
		}
		change("DROP TRIGGER TABLE_full")
		if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 10, Done: 10}) || b.files.temporary() != nil {
			t.Errorf("got %+v, left %v", tr.Files, b.files.temporary())
		}
	})
}

// A large change can fail while small ones still fit on the disk. Then the transfer waits, and
// not at full speed. And names that were decided but not written down are free again.
func TestDatabaseThatFailsNowAndThen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		b.files.servers[here].put("d/b", "b")
		change := func(statement string) {
			t.Helper()
			if err := b.db.Write(t.Context(), func(tx *sql.Tx) error { return exec(tx, sqlf(statement)) }); err != nil {
				t.Fatal(err)
			}
		}
		change("CREATE TRIGGER full BEFORE UPDATE OF kind ON items BEGIN SELECT raise(ABORT, 'the disk is full'); END")
		tr := b.create("", at(there, ""), at(here, "a"), at(here, "d"))
		time.Sleep(24 * time.Hour)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || !strings.Contains(tr.Reason.Message, "the disk is full") || tr.Files.Failed != 0 {
			t.Errorf("got %+v, %+v", tr, tr.Reason)
		}
		if n := b.files.count("stat"); n > 2*24*int(time.Hour/longestPause) {
			t.Errorf("%d tries in a day", n)
		}
		change("DROP TRIGGER full")
		tr = b.finish(tr.ID)
		if got, want := b.targets(tr.ID), map[string]string{"a": "done a", "d/b": "done d/b"}; !maps.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})
}

// The scheduler decides with what it has read a moment ago.
func TestStepAfterPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		b.files.servers[here].put("a", "a")
		b.files.servers[here].put("b", "b")
		tr := b.create("", at(there, ""), at(here, "a"), at(here, "b"))
		b.until(tr.ID, "half done", func(t wire.Transfer) bool { return t.Files.Done == 2 || len(b.items(tr.ID, wire.ItemCopying)) == 2 })
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		r := &run{item: 1}
		err := b.write(r, func(tx *sql.Tx) error {
			_, err := r.begin(tx, queued)
			return err
		})
		if !errors.Is(err, errStale) {
			t.Errorf("a step began in the pause: %v", err)
		}
		// The same for the pause after a failed try.
		err = b.write(r, func(tx *sql.Tx) error {
			err := exec(tx, sqlf("UPDATE transfers SET state = 'active'"), sqlf("UPDATE items SET not_before = ?", time.Now().Add(firstPause).UnixMilli()))
			if err == nil {
				_, err = r.begin(tx, queued)
			}
			return err
		})
		if !errors.Is(err, errStale) {
			t.Errorf("a step began before its time: %v", err)
		}
	})
}

// A file that is done is in the database before the queue forgets its progress.
func TestDoneFileCountsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.slowly()
		b.files.servers[here].put("a", "1234")
		b.files.servers[here].put("b", strings.Repeat("x", 100))
		tr := b.create("", at(there, ""), at(here, "a"), at(here, "b"))
		b.until(tr.ID, "half done", func(t wire.Transfer) bool { return t.Files.Done == 1 })
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		b.mu.Lock()
		b.runs[&run{id: tr.ID, item: 1, bytes: 4}] = true
		b.mu.Unlock()
		if tr = b.get(tr.ID); tr.Bytes != (wire.ByteCounts{Total: 104, Done: 4}) {
			t.Errorf("got %+v", tr.Bytes)
		}
	})
}

func TestPages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		const total = 2*pageSize + 1
		b.files.servers[here].put("a", "")
		b.files.servers[here].put("d/a", "")
		other := b.finish(b.create("", at(there, ""), at(here, "a")).ID)
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`WITH RECURSIVE i(x) AS (SELECT 2 UNION ALL SELECT x + 1 FROM i WHERE x < ?)
				INSERT INTO items (transfer, kind, source_connection, source_path, target_path, state)
				SELECT 2, 'file', 'local', 'd/' || x, 'd/' || x, 'done' FROM i`, total)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, state := range []wire.ItemState{"", wire.ItemDone} {
			var sizes []int
			seen := map[string]bool{}
			for cursor := ""; ; {
				page, err := b.Items(t.Context(), tr.ID, state, cursor)
				if err != nil {
					t.Fatal(err)
				}
				sizes = append(sizes, len(page.Items))
				for _, it := range page.Items {
					seen[it.Source.Path] = true
				}
				if page.Next == nil {
					break
				}
				cursor = *page.Next
			}
			if len(seen) != total || !slices.Equal(sizes, []int{pageSize, pageSize, 1}) {
				t.Errorf("state %q: %d files in pages of %v", state, len(seen), sizes)
			}
		}
		if n := len(b.items(tr.ID, wire.ItemFailed)); n != 0 {
			t.Errorf("%d failed items", n)
		}
		_, err = b.Items(t.Context(), tr.ID, "", "x")
		wantCode(t, err, wire.CodeBadRequest)
		_, err = b.Items(t.Context(), tr.ID, "sleeping", "")
		wantCode(t, err, wire.CodeBadRequest)
		_, err = b.Items(t.Context(), "t_x", "", "")
		wantCode(t, err, wire.CodeNotFound)
		all, err := b.List(t.Context())
		if err != nil || len(all) != 2 || all[0].ID != tr.ID || all[1].ID != other.ID {
			t.Errorf("the newest is not the first: %+v, %v", all, err)
		}
	})
}

// Every file of the same copy needs another name than those of the others, and the list of the names
// that is remembered is soon out of date.
func TestSameCopySeveralTimes(t *testing.T) {
	t.Parallel()
	const times, files = 14, 8
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		var from []wire.Location
		for i := range files {
			b.files.servers[here].put(fmt.Sprintf("%02d.jpg", i), "picture")
			from = append(from, at(here, fmt.Sprintf("%02d.jpg", i)))
		}
		random := rand.New(rand.NewPCG(1, 2))
		b.files.hook = func(context.Context, string) error {
			b.files.mu.Lock()
			pause := time.Duration(random.IntN(50)) * time.Millisecond
			b.files.mu.Unlock()
			time.Sleep(pause)
			return nil
		}
		var ids []string
		for range times {
			ids = append(ids, b.create("", at(there, ""), from...).ID)
		}
		for _, id := range ids {
			if tr := b.finish(id); tr.Files.Done != files {
				t.Errorf("got %+v, %+v", tr.Files, b.items(id, wire.ItemFailed)[0].Error)
			}
			for _, it := range b.items(id, "") {
				if it.Attempts != 0 {
					t.Errorf("another name has cost an attempt: %+v", it)
				}
			}
		}
		if n := len(b.files.servers[there].files); n != times*files {
			t.Errorf("%d files are there, want %d", n, times*files)
		}
	})
}

// An attempt that has failed for another reason leaves as many names to try as before.
func TestFailedAttemptsAreNoNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		uploads := 0
		b.files.hook = func(_ context.Context, call string) error {
			if !strings.HasPrefix(call, "upload c_1:a") {
				return nil
			}
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			if uploads++; uploads <= 2 {
				return wire.Errorf(wire.CodeRemoteError, "bad luck")
			}
			if uploads <= 6 { // somebody is faster, again and again
				return ErrExists
			}
			return nil
		}
		tr := b.finish(b.create("", at(there, ""), at(here, "a")).ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemDone || it.Attempts != 2 {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
	})
}
