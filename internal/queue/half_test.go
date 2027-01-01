package queue

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// film is a file of 60 bytes, which goes in 15 parts of the fake.
const film = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWX"

// newHalfBench has the film here, and a target at which a copy that was broken off goes on. Each part takes a second.
func newHalfBench(t *testing.T) *bench {
	b := newBench(t)
	b.files.servers[here].put("film", film)
	b.files.servers[there].goesOn = true
	b.files.hook = newHalfHook()
	return b
}

func newHalfHook() func(ctx context.Context, call string) error {
	return func(ctx context.Context, call string) error {
		if strings.HasPrefix(call, "upload ") {
			select {
			case <-time.After(time.Second):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
}

// halfway waits until a transfer has come some way.
func (b *bench) halfway(id string) wire.Transfer {
	b.t.Helper()
	return b.until(id, "halfway", func(t wire.Transfer) bool { return t.Bytes.Done >= 20 })
}

// partials are the unfinished copies at the target, by their content.
func (b *bench) partials() (all []string) {
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	for path, d := range b.files.servers[there].files {
		if _, name := split(path); strings.HasPrefix(name, "fb-") && d.text != markerText {
			all = append(all, d.text)
		}
	}
	return all
}

func (b *bench) resumed() int {
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	return b.files.resumed
}

// While a transfer is paused, and after a crash, the half stays, and everybody can see how far the file is. After that only the rest is sent.
func TestHalfStays(t *testing.T) {
	t.Parallel()
	for name, breakOff := range map[string]func(b *bench, id string){
		"a pause": func(b *bench, id string) {
			if _, err := b.Pause(b.t.Context(), id); err != nil {
				b.t.Fatal(err)
			}
			time.Sleep(time.Hour)
		},
		"a crash": func(b *bench, _ string) {
			b.files.set(func() { b.files.servers[there].down = errUnreachable }) // so that somebody sees it before it goes on
			b.crash()
			time.Sleep(time.Second)
		},
		"a server that is away": func(b *bench, _ string) {
			b.files.set(func() { b.files.servers[there].down = errUnreachable })
			time.Sleep(time.Hour)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newHalfBench(t)
				id := b.create("", at(there, ""), at(here, "film")).ID
				b.halfway(id)
				breakOff(b, id)
				tr, item := b.get(id), b.items(id, "")[0]
				if left := b.partials(); len(left) != 1 || len(left[0]) < 16 || !strings.HasPrefix(film, left[0]) {
					t.Errorf("the target has the halves %q", left)
				}
				if item.State != wire.ItemQueued || item.ResumedAt == nil || *item.ResumedAt < 16 || item.Bytes != *item.ResumedAt || tr.Bytes.Done != item.Bytes {
					t.Errorf("%+v (%v) of %+v", item, item.ResumedAt, tr.Bytes)
				}
				b.files.set(func() { b.files.servers[there].down = nil })
				if _, err := b.Resume(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				tr = b.until(id, "on its way again", func(now wire.Transfer) bool {
					if now.Bytes.Done < item.Bytes { // also before the first word of the next try, which can take minutes
						t.Fatalf("%d bytes were done, and now %d", item.Bytes, now.Bytes.Done)
					}
					return now.Bytes.Done > item.Bytes
				})
				if tr.Speed > 8 { // four bytes in a second
					t.Errorf("a speed of %d bytes per second counts what was there", tr.Speed)
				}
				if now := b.items(id, "")[0]; now.ResumedAt == nil || *now.ResumedAt != *item.ResumedAt {
					t.Errorf("it goes on at %v, want %d", now.ResumedAt, *item.ResumedAt)
				}
				tr = b.finish(id)
				b.wantTree(there, map[string]string{"film": film})
				if tr.Files.Done != 1 || b.resumed() != 1 || len(tr.Notes)+len(tr.Warnings) != 0 || tr.Bytes.Done != 60 {
					t.Errorf("%+v, and %d tries went on", tr, b.resumed())
				}
				if done := b.items(id, "")[0]; done.ResumedAt != nil || done.Attempts != 0 {
					t.Errorf("at the end: %+v", done)
				}
			})
		})
	}
}

// A half that nobody goes on with is deleted: after a cancellation, and when the file has failed.
func TestHalfGoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		id := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(id)
		if _, err := b.Pause(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		b.wantTree(there, map[string]string{})

		// The same place is bad each time.
		hook := b.files.hook
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				if left := b.partials(); strings.HasPrefix(call, "upload ") && len(left) == 1 && len(left[0]) >= 24 {
					return wire.Errorf(wire.CodeRemoteError, "no space left on device")
				}
				return hook(ctx, call)
			}
		})
		tr := b.finish(b.create("", at(there, ""), at(here, "film")).ID)
		if item := b.items(tr.ID, "")[0]; item.State != wire.ItemFailed || item.ResumedAt != nil {
			t.Errorf("%+v", item)
		}
		time.Sleep(time.Minute)
		b.wantTree(there, map[string]string{})
	})
}

// A line that breaks again and again ends no copy, as long as each try brings something.
func TestHalfThatGrowsDoesNotFail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		hook, parts := b.files.hook, 0
		b.files.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "upload ") {
				if parts++; parts%6 == 5 {
					return wire.Errorf(wire.CodeRemoteError, "bad luck")
				}
			}
			return hook(ctx, call)
		}
		tr := b.finish(b.create("", at(there, ""), at(here, "film")).ID)
		b.wantTree(there, map[string]string{"film": film})
		if tr.Files.Done != 1 || b.resumed() < 4 {
			t.Errorf("%+v, and %d tries went on", tr.Files, b.resumed())
		}
	})
}

// But a source that changes all the time and a disk that is full at the same place each time do not keep a copy going for ever, although each try brings something.
func TestHalfThatNeverGetsThereFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		hook, tries, isSending := b.files.hook, 0, false
		b.files.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "put ") {
				tries, isSending = tries+1, true
				b.files.set(func() { b.files.servers[here].put("film", fmt.Sprintf("%06d", tries)+film[6:]) })
			}
			if left := b.partials(); isSending && strings.HasPrefix(call, "upload ") && len(left) == 1 && len(left[0]) >= 24 {
				isSending = false
				return wire.Errorf(wire.CodeRemoteError, "no space left on device")
			}
			return hook(ctx, call)
		}
		id := b.create("", at(there, ""), at(here, "film")).ID
		time.Sleep(3 * time.Hour)
		if tr := b.get(id); tr.State != wire.TransferFinished || tr.Files.Failed != 1 || tries < 3 || tries > 12 {
			t.Errorf("after %d tries it is %s, %+v", tries, tr.State, tr.Files)
		}
		b.wantTree(there, map[string]string{})
	})
}

// If the source is another one, or the half is not what was written down, the file begins anew and says so.
func TestHalfOfNoUse(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(source, target *server, partial string){
		"its source has changed":                    func(source, _ *server, _ string) { source.put("film", "another film") },
		"the unfinished copy is not there any more": func(_, target *server, partial string) { delete(target.files, partial) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newHalfBench(t)
				id := b.create("", at(there, ""), at(here, "film")).ID
				b.halfway(id)
				if _, err := b.Pause(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				b.files.set(func() {
					target := b.files.servers[there]
					for path, d := range target.files {
						if d.text != markerText {
							change(b.files.servers[here], target, path)
						}
					}
				})
				if _, err := b.Resume(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				tr := b.finish(id)
				if tr.Files.Failed > 0 { // what the listing has said about the source is not so any more
					t.Errorf("%+v", tr)
				}
				b.wantTree(there, map[string]string{"film": b.files.servers[here].files["film"].text})
				if want := `"film" begins anew, because ` + name + "."; !slices.Contains(tr.Notes, want) || len(tr.Warnings) > 0 {
					t.Errorf("the notes are %q and the warnings %q, want %q", tr.Notes, tr.Warnings, want)
				}
			})
		})
	}
}

// Nobody waits for a transfer that is paused: whoever wants the name of its half gets it.
func TestHalfMakesWay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		first := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(first)
		if _, err := b.Pause(t.Context(), first); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		begun := time.Now()
		b.finish(b.create("", at(there, ""), at(here, "film")).ID)
		if took := time.Since(begun); took > time.Minute {
			t.Errorf("the second copy has waited for the first one: %v", took)
		}
		if left := b.partials(); len(left) > 0 {
			t.Errorf("the half is still there: %q", left)
		}
		if tr := b.get(first); len(tr.Notes) != 1 || tr.Bytes.Done != 0 {
			t.Errorf("the first one says %q and has %d bytes", tr.Notes, tr.Bytes.Done)
		}
		if _, err := b.Resume(t.Context(), first); err != nil {
			t.Fatal(err)
		}
		tr := b.finish(first)
		b.wantTree(there, map[string]string{"film": film, "film (2)": film})
		if want := `"film" begins anew, because something else needed its name while it was paused.`; !slices.Contains(tr.Notes, want) || b.resumed() != 0 {
			t.Errorf("the notes are %q", tr.Notes)
		}
	})
}

// A copy that begins anew is as good as any other, so these notes do not take the room of warnings.
func TestFewNotesAboutHalves(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		id := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(id)
		if _, err := b.Pause(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		notes := []string{"Something else is wrong."}
		for i := range mostNewNames {
			notes = append(notes, newBegin(upload{Upload: Upload{Source: at(here, fmt.Sprint(i))}}, "its source has changed"))
		}
		b.exec("UPDATE transfers SET warnings = ?", packJSON(notes))
		b.finish(b.create("", at(there, ""), at(here, "film")).ID)
		if tr := b.get(id); len(tr.Notes) != mostNewNames || len(tr.Warnings) != 1 {
			t.Errorf("%d notes, and the warnings %q", len(tr.Notes), tr.Warnings)
		}
	})
}

// The same if its transfer has to wait for a server, such as a computer that somebody has turned off for the weekend. But a line that is broken for a minute
// is no reason to give up a half.
func TestHalfMakesWayWhileItsSourceIsAway(t *testing.T) {
	t.Parallel()
	for _, isLong := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, here, there, "c_2")
			b.files.servers["c_2"].put("film", film)
			b.files.servers[here].put("film", "another film")
			b.files.servers[there].goesOn = true
			b.files.hook = newHalfHook()
			first := b.create("", at(there, ""), at("c_2", "film")).ID
			b.halfway(first)
			b.files.set(func() { b.files.servers["c_2"].down = errUnreachable })
			b.files.failing("upload c_1:film", 1, &ConnectionError{Connection: "c_2", Err: errUnreachable})
			time.Sleep(time.Minute)
			second := b.create("", at(there, ""), at(here, "film")).ID
			time.Sleep(3 * time.Minute)
			if tr := b.get(second); tr.State == wire.TransferFinished || tr.Reason == nil || !strings.Contains(tr.Reason.Message, "on its way to the name") {
				t.Errorf("after a few minutes the second one is %s, %+v", tr.State, tr.Reason)
			}
			if isLong {
				time.Sleep(halfWaits)
				if tr := b.get(second); tr.State != wire.TransferFinished {
					t.Errorf("the second one still waits: %s, %+v", tr.State, tr.Reason)
				}
			}
			b.files.set(func() { b.files.servers["c_2"].down = nil })
			tr := b.finish(first)
			b.finish(second)
			if isLong {
				b.wantTree(there, map[string]string{"film": "another film", "film (2)": film})
			} else {
				b.wantTree(there, map[string]string{"film": film, "film (2)": "another film"})
			}
			want := `"film" begins anew, because something else needed its name while it had to wait.`
			if slices.Contains(tr.Notes, want) != isLong || (b.resumed() == 0) != isLong {
				t.Errorf("long %t: the notes are %q, and %d tries went on", isLong, tr.Notes, b.resumed())
			}
		})
	}
}

// A call that was given up can still say what it has left. Once somebody has begun to delete that, nothing makes it a half again.
func TestGivenUpHalfStaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		id := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(id)
		if _, err := b.Pause(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		var u upload
		read := func() {
			t.Helper()
			if err := b.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
				u, err = scanUpload(tx.QueryRow("SELECT " + uploadColumns + " FROM uploads WHERE item <> 0"))
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		say := func(size int64) (isEnded bool) {
			b.keepHalf(&run{cancel: func() { isEnded = true }}, u, Half{Size: size, GoesOn: true})
			read()
			return isEnded
		}
		read()
		if isEnded := say(40); isEnded || !u.Half.GoesOn || u.Half.Size != 40 {
			t.Errorf("a late word changes nothing: %+v, %t", u.Half, isEnded)
		}
		b.mustWrite("UPDATE uploads SET goes_on = 2 WHERE item <> 0")
		if isEnded := say(44); !isEnded || u.Half.GoesOn || u.Half.Size != 40 {
			t.Errorf("a half that was given up is %+v again, %t", u.Half, isEnded)
		}
	})
}

// The same if the engine ends in between: what a try has brought counts, however it has ended.
func TestHalfThatHasGrownBeforeACrash(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		var isBad atomic.Bool
		hook := b.files.hook
		b.files.hook = func(ctx context.Context, call string) error {
			if isBad.Load() && strings.HasPrefix(call, "upload ") {
				return wire.Errorf(wire.CodeRemoteError, "bad luck")
			}
			return hook(ctx, call)
		}
		id := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(id)
		failsUntil := func(attempts int) {
			t.Helper()
			isBad.Store(true)
			b.until(id, "at that many attempts", func(wire.Transfer) bool {
				item := b.items(id, "")[0]
				if item.State == wire.ItemFailed {
					t.Fatalf("it has failed with %d attempts", item.Attempts)
				}
				return item.Attempts == attempts
			})
			isBad.Store(false)
		}
		failsUntil(2)
		before := b.get(id).Bytes.Done
		b.until(id, "further", func(tr wire.Transfer) bool { return tr.Bytes.Done >= before+12 })
		b.crash()
		failsUntil(1)
		b.finish(id)
		b.wantTree(there, map[string]string{"film": film})
	})
}

// If another disk is at the place of the target, the half is not there, but it is not lost either: the transfer waits for the right disk.
func TestHalfWaitsForItsDisk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		disk := b.files.servers[there]
		disk.below = newFake(there).servers[there]
		disk.sayNothing() // only the marker tells
		id := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(id)
		hook := b.files.hook
		b.files.set(func() { // right before the upload looks at its half
			b.files.hook = func(ctx context.Context, call string) error {
				if strings.HasPrefix(call, "upload ") {
					b.files.set(func() {
						if b.files.hook = hook; disk.below != nil {
							disk.swapDisk()
						}
					})
					return wire.Errorf(wire.CodeRemoteUnreachable, "connection lost")
				}
				return hook(ctx, call)
			}
		})
		b.until(id, "waiting for its disk", func(tr wire.Transfer) bool {
			return tr.State == wire.TransferWaiting && tr.Reason.Code == wire.CodePathNotFound
		})
		time.Sleep(time.Hour)
		b.files.set(disk.swapDisk)
		if _, err := b.Resume(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		tr := b.finish(id)
		b.wantTree(there, map[string]string{"film": film})
		if len(tr.Notes) != 0 || b.resumed() != 1 {
			t.Errorf("the notes are %q, and %d tries went on", tr.Notes, b.resumed())
		}
	})
}

// No list shows the parts that an object store keeps, so nobody can look for them by a name. The warning says what they are.
func TestPartsThatStayAreTold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		id := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(id)
		if _, err := b.Pause(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		b.exec(`UPDATE uploads SET half = '{"size":20,"parts":"some-id"}' WHERE item <> 0`)
		b.files.failing("discard c_1:film", 100, wire.Errorf(wire.CodeRemoteDenied, "this key may not do that"))
		if _, err := b.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // until it has tried to delete them for the first time
		for range 2 {   // as long as it tries that, and afterwards
			if tr := b.get(id); len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], "in the bucket") || strings.Contains(tr.Warnings[0], "in its name") {
				t.Errorf("the warnings are %q", tr.Warnings)
			}
			time.Sleep(time.Hour)
		}
		if tr := b.get(id); len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], "in the bucket") || strings.Contains(tr.Warnings[0], "It is called") {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
	})
}

// A pause does not wait until the call has said how far a file was encrypted. If somebody resumes the transfer before that, the next try has not heard of it.
// It ends then, and the one after it goes on.
func TestLastWordComesAfterTheNextTryHasBegun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		id := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(id)
		if _, err := b.Pause(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		hook, isLate := b.files.hook, true
		b.files.set(func() {
			b.files.hook = func(ctx context.Context, call string) error {
				if isLate && strings.HasPrefix(call, "put ") {
					isLate = false
					b.exec(`UPDATE uploads SET half = json_set(half, '$.reach', 40) WHERE item <> 0`)
					return BeginsAnew{"nobody knows how far it was encrypted"}
				}
				return hook(ctx, call)
			}
		})
		if _, err := b.Resume(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if tr := b.finish(id); len(tr.Notes) > 0 || b.resumed() != 1 || isLate {
			t.Errorf("the notes are %q, and %d tries went on", tr.Notes, b.resumed())
		}
		b.wantTree(there, map[string]string{"film": film})
	})
}

// If a try cannot go on, its half goes in any case, also if that has nothing in it. Otherwise the next one would find it again, and so on for ever.
func TestEmptyHalfGoesToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newHalfBench(t)
		id := b.create("", at(there, ""), at(here, "film")).ID
		b.halfway(id)
		if _, err := b.Pause(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		b.exec(`UPDATE uploads SET half = json_set(half, '$.size', 0) WHERE item <> 0`)
		b.files.set(func() {
			for path, d := range b.files.servers[there].files {
				if d.text != markerText {
					delete(b.files.servers[there].files, path)
				}
			}
		})
		if _, err := b.Resume(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Minute)
		if tr := b.get(id); tr.State != wire.TransferFinished || tr.Files.Done != 1 {
			t.Errorf("after some minutes it is %s, %+v", tr.State, tr.Files)
		}
	})
}
