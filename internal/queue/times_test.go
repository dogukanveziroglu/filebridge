package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// packedAt is a time that no server with whole seconds can keep.
var packedAt = time.Date(2003, 4, 5, 6, 7, 8, 9, time.UTC)

// times gives a file another time, as the core does it for a program.
func (p *programs) times(ctx context.Context, at wire.Location, seen *wire.Entry) (changes.News, error) {
	return p.steps.SetTime(ctx, at, *seen, "f_"+at.Path, packedAt)
}

// remembers fails unless the tables have a file as one that the server has from us, with this time at the server and that of the program.
func (p *programs) remembers(at wire.Location) (version int64) {
	p.t.Helper()
	p.do(func(tx *sql.Tx) error {
		sent, err := changes.SentIn(tx, above(at), false)
		_, name := split(at.Path)
		f, isThere := sent[name]
		if version = f.Base.Version; err != nil || !isThere || f.Base.MTime == nil || !f.Base.MTime.Equal(packedAt.Truncate(time.Second)) || !f.Shown.Equal(packedAt) || f.File != "f_"+at.Path {
			p.t.Errorf("of %v it is written down: %+v, %v", at, f, err)
		}
		return nil
	})
	return version
}

// onSeconds lets the server keep only whole seconds, with a file of somebody else.
func onSeconds(t *testing.T) *programs {
	p := withPrograms(t)
	p.files.set(func() { p.files.servers[there].timeStep = time.Second })
	p.put(there, "docs/a.txt", "old")
	return p
}

// A program has begun to change a file when another one gives that another time. What it saves replaces the file all the same, and so does what is saved
// afterwards. If somebody else saves the file, that is still a conflict.
func TestTimeIsNoConflict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onSeconds(t)
		a := at(there, "docs/a.txt")
		p.save("docs/a.txt", "one", p.base("docs/a.txt"))
		news, err := p.times(t.Context(), a, p.seen("docs/a.txt"))
		if err != nil || len(news.Timed) != 1 || len(news.Changes) != 1 {
			t.Fatalf("got %+v, %v", news, err)
		}
		p.remembers(a)
		p.settled()
		p.wantServer("after the first save", map[string]string{"docs/": "", "docs/a.txt": "one", "trash: docs/a.txt": "old"})

		if news, err = p.times(t.Context(), a, p.seen("docs/a.txt")); err != nil {
			t.Fatal(err)
		}
		if version := p.remembers(a); version != news.Timed[0].Version {
			t.Errorf("its number is %d, and the news say %d", version, news.Timed[0].Version)
		}
		base := &changes.Base{Version: news.Timed[0].Version}
		p.put(there, "docs/a.txt", "his") // as long as the one before
		p.save("docs/a.txt", "two", base)
		time.Sleep(3 * time.Second)
		conflict := conflictName("a.txt")
		p.settled()
		p.wantServer("after somebody else", map[string]string{"docs/": "", "docs/a.txt": "his", "docs/" + conflict: "two", "trash: docs/a.txt": "old"})
		p.tidyAtLast(t)
	})
}

// The program has given up before the server answers. The tables and the volumes hear of the new time all the same, or the answer is lost and they ask.
func TestTimeWithoutAnAnswer(t *testing.T) {
	for name, test := range map[string]struct {
		hook func(ctx context.Context) error // after the server has done it
		late bool
	}{
		"late": {func(context.Context) error { time.Sleep(20 * time.Second); return nil }, true},
		"lost": {func(context.Context) error { return wire.Errorf(wire.CodeRemoteTimeout, "no answer") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onSeconds(t)
				a, seen := at(there, "docs/a.txt"), p.seen("docs/a.txt")
				var isOn atomic.Bool
				isOn.Store(true)
				p.files.set(func() {
					p.files.hook = func(ctx context.Context, call string) error {
						if call == "after time" && isOn.Load() {
							return test.hook(ctx)
						}
						return nil
					}
				})
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				if news, err := p.times(ctx, a, seen); err == nil {
					t.Fatalf("got %+v", news)
				}
				time.Sleep(time.Minute)
				p.mu.Lock()
				told := 0
				for _, n := range p.news {
					told += len(n.Timed)
				}
				p.mu.Unlock()
				if (told == 1) != test.late {
					t.Errorf("the volumes have heard of %d files", told)
				}
				isOn.Store(false)
				if !test.late {
					if news, err := p.steps.HasTime(t.Context(), a, *seen, "f_"+a.Path, packedAt); err != nil || len(news.Timed) != 1 {
						t.Errorf("asked, they hear %+v, %v", news, err)
					}
				}
				p.remembers(a)
				if n := p.files.count("time "); n != 1 {
					t.Errorf("the server was asked %d times to do it", n)
				}
			})
		})
	}
}

// If the server has not done it, HasTime does not do it either. A crash between the answer and the tables loses nothing: the next engine asks too.
func TestTimeThatIsAskedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onSeconds(t)
		a, seen := at(there, "docs/a.txt"), p.seen("docs/a.txt")
		if news, err := p.steps.HasTime(t.Context(), a, *seen, "f_"+a.Path, packedAt); err != nil || len(news.Timed) != 0 {
			t.Errorf("before it was set: %+v, %v", news, err)
		}
		if now := p.seen("docs/a.txt"); !now.MTime.Equal(*seen.MTime) {
			t.Errorf("a question has set the time %v", now.MTime)
		}
		var isOn atomic.Bool
		isOn.Store(true)
		p.files.before("after time", func() error {
			if isOn.Load() {
				p.files.set(func() { p.files.dead = true }) // nothing comes back from here on
			}
			return nil
		})
		heard := make(chan error, 1)
		go func() {
			_, err := p.times(context.Background(), a, seen)
			heard <- err
		}()
		time.Sleep(time.Second)
		isOn.Store(false)
		p.crashes()
		if err := <-heard; err == nil {
			t.Error("the engine has crashed, and the program hears a yes")
		}
		if news, err := p.steps.HasTime(t.Context(), a, *seen, "f_"+a.Path, packedAt); err != nil || len(news.Timed) != 1 {
			t.Errorf("after the crash: %+v, %v", news, err)
		}
		p.remembers(a)
	})
}

// What is on its way there knows the old file by its time, so nothing is set.
func TestTimeWhileSomethingIsOnItsWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onSeconds(t)
		p.put(here, "a.txt", "of people")
		a, seen := at(there, "docs/a.txt"), p.seen("docs/a.txt")
		goOn := make(chan bool)
		p.files.before("put c_1", func() error { <-goOn; return nil })
		p.create("replace", at(there, "docs"), at(here, "a.txt"))
		time.Sleep(time.Minute)
		_, err := p.times(t.Context(), a, seen)
		p.wantCode("people replace it", err, wire.CodeInUse)
		goOn <- true
		p.settled()
		p.save("docs/a.txt", "of a program", p.base("docs/a.txt"))
		time.Sleep(time.Minute)
		_, err = p.times(t.Context(), a, p.seen("docs/a.txt"))
		p.wantCode("what a program has saved is on its way", err, wire.CodeInUse)
		goOn <- true
		p.settled()
		if n := p.files.count("time "); n != 0 {
			t.Errorf("the server was asked %d times", n)
		}
		_, err = p.times(t.Context(), a, seen)
		p.wantCode("it is another file by now", err, wire.CodeChanged)
	})
}

// A server that cannot do it is asked nothing.
func TestTimeThatCannotBeSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onSeconds(t)
		p.files.set(func() { p.files.servers[there].keepsNoTimes = true })
		if err := p.steps.SetsTimes(t.Context(), at(there, "docs/a.txt")); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("got %v", err)
		}
	})
}

// The same file can be seen through another connection. What a program has saved there, or is about to save, is no conflict because of the new time.
func TestTimeThroughLenses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, l := withLenses(t, []string{here, "c_1", wire.SpoolID}, "v crypt c_1:v", "a alias v:")
		b.files.servers["c_1"].put("v/", "")
		p := programsOn(b, "a")
		b.files.set(func() { b.files.servers["c_1"].timeStep = time.Second })
		p.save("one", "1", nil)
		p.settled()
		look := func(connection string) wire.Entry {
			t.Helper()
			e, err := l.Look(t.Context(), at(connection, "one"))
			if err != nil {
				t.Fatal(err)
			}
			return e
		}
		seen := look("v")
		if _, err := p.times(t.Context(), at("v", "one"), &seen); err != nil {
			t.Fatal(err)
		}
		p.remembers(at("v", "one"))
		p.remembers(at("a", "one"))
		p.save("one", "2", &changes.Base{Version: 1})
		p.settled()
		if changes := p.list(); len(changes) > 0 {
			t.Errorf("left: %q", changes)
		}
		if n := b.count("SELECT count(*) FROM items WHERE renames > 0"); n != 0 {
			t.Errorf("%d conflicts", n)
		}
	})
}

// Somebody else has saved the file since a program has begun to change it through another connection, and here it gets the time of the version before. What
// the first program has saved is still a conflict.
func TestTimeOfAnOlderVersion(t *testing.T) {
	for _, isLost := range []bool{false, true} {
		t.Run(map[bool]string{false: "at once", true: "the answer is lost"}[isLost], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, _ := withLenses(t, []string{here, there, wire.SpoolID}, "a alias "+there+":")
				p := programsOn(b, "a")
				b.files.set(func() { b.files.servers[there].timeStep = time.Second })
				puts := func(text string, when time.Time) wire.Entry {
					p.put(there, "one", text)
					p.files.set(func() { p.files.servers[there].files["one"].mtime = when })
					return *p.seen("one")
				}
				was, seen := puts("text", time.Unix(2000, 0)), puts("next", time.Unix(3000, 0))
				p.save("one", "mine", &changes.Base{Size: *was.Size, MTime: was.MTime})
				if isLost {
					p.files.before("after time", func() error { return wire.Errorf(wire.CodeRemoteTimeout, "no answer") })
				}
				_, err := p.steps.SetTime(t.Context(), at(there, "one"), seen, "f_one", *was.MTime)
				if isLost {
					p.wantCode("the time", err, wire.CodeRemoteTimeout)
					_, err = p.steps.HasTime(t.Context(), at(there, "one"), seen, "f_one", *was.MTime)
				}
				if err != nil {
					t.Fatal(err)
				}
				if now := p.seen("one"); !now.MTime.Equal(*was.MTime) {
					t.Errorf("the server has the time %v", now.MTime)
				}
				p.settled()
				if n := b.count("SELECT count(*) FROM items WHERE renames > 0"); n != 1 {
					t.Errorf("%d conflicts", n)
				}
			})
		})
	}
}

// Somebody else has saved the file in just the second that a program sets. That is not the time of the program.
func TestTimeThatSomebodyElseHasSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onSeconds(t)
		a, seen := at(there, "docs/a.txt"), p.seen("docs/a.txt")
		p.put(there, "docs/a.txt", "his") // as long as the one before
		p.files.set(func() { p.files.servers[there].files["docs/a.txt"].mtime = packedAt.Truncate(time.Second) })
		news, err := p.times(t.Context(), a, seen)
		if p.wantCode("the time", err, wire.CodeChanged); len(news.Timed) != 0 {
			t.Errorf("the volumes hear %+v", news)
		}
	})
}

// The tables know of the new time already, and somebody asks for it once more. Nothing is different then, also at the other places of the file.
func TestTimeThatIsKnownAlready(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := withLenses(t, []string{here, there, wire.SpoolID}, "a alias "+there+":")
		p := programsOn(b, "a")
		b.files.set(func() { b.files.servers[there].timeStep = time.Second })
		p.put(there, "one", "text")
		a, seen := at(there, "one"), *p.seen("one")
		p.save("one", "mine", p.base("one"))
		if _, err := p.times(t.Context(), a, &seen); err != nil {
			t.Fatal(err)
		}
		version := p.remembers(a)
		if news, err := p.steps.HasTime(t.Context(), a, seen, "f_one", packedAt); err != nil || len(news.Timed) == 0 || news.Timed[0].Version != version || p.remembers(a) != version {
			t.Errorf("its number was %d, and now they hear %+v, %v", version, news, err)
		}
		p.settled()
		if n := b.count("SELECT count(*) FROM items WHERE renames > 0"); n != 0 {
			t.Errorf("%d conflicts", n)
		}
	})
}

// The new time is only a second later than the old one, as after a copy that was made just now, and the answer is lost. As long as the server shows the old
// one, it can still set the new one, and nobody says that it has.
func TestTimeThatIsNearlyTheOldOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onSeconds(t)
		a, seen := at(there, "docs/a.txt"), p.seen("docs/a.txt")
		to := seen.MTime.Add(time.Second)
		if news, err := p.steps.HasTime(t.Context(), a, *seen, "f_"+a.Path, to); err != nil || len(news.Timed) != 0 {
			t.Errorf("before it was set: %+v, %v", news, err)
		}
		p.files.set(func() { p.files.servers[there].files["docs/a.txt"].mtime = to })
		news, err := p.steps.HasTime(t.Context(), a, *seen, "f_"+a.Path, to)
		if err != nil || len(news.Timed) != 1 {
			t.Fatalf("afterwards: %+v, %v", news, err)
		}
		p.save("docs/a.txt", "of a program", &changes.Base{Version: news.Timed[0].Version})
		p.settled()
		p.wantServer("what is saved then", map[string]string{"docs/": "", "docs/a.txt": "of a program", "trash: docs/a.txt": "old"})
	})
}

// A program has a file open, or saves it anew. Another one gives it the time of this moment, as touch does, and in the same second somebody else saves as many
// bytes. The size and the time are the same then, and only the content says that this is another version. Nobody knows that of a file of somebody else that
// no program has fetched.
func TestTimeOfThisMoment(t *testing.T) {
	for _, test := range []struct{ isOurs, isOpen bool }{{true, true}, {true, false}, {false, true}} {
		for _, isChanged := range []bool{true, false} {
			t.Run(fmt.Sprintf("%+v, changed: %v", test, isChanged), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b, v := coreBench(t)
					b.files.set(func() { b.files.servers[there].timeStep = time.Second })
					b.put(there, "e/a", "text")
					time.Sleep(time.Hour)
					saves := func(f volume.File, text string) {
						t.Helper()
						if _, _, err := f.Write(t.Context(), []byte(text), 0); err != nil {
							t.Fatal(err)
						}
						if err := f.Flush(); err != nil {
							t.Fatal(err)
						}
						f.Close()
						time.Sleep(time.Minute)
					}
					if test.isOurs {
						saves(b.opens(v, "e", "a"), "ours")
					}
					opens := func(how volume.Access) volume.File {
						t.Helper()
						f, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), how, volume.Program{PID: 9})
						if err != nil {
							t.Fatal(err)
						}
						return f
					}
					f, now := opens(volume.Access{Write: true}), time.Now() // to change it means to fetch it first
					time.Sleep(time.Millisecond)
					if err := v.SetTime(t.Context(), b.looks(v, "e", "a"), now, volume.Program{PID: 8, Start: now}); err != nil {
						t.Fatal(err)
					}
					if isChanged {
						b.files.set(func() { b.files.servers[there].files["e/a"] = &data{text: "next", mtime: now.Truncate(time.Second)} })
					}
					time.Sleep(time.Millisecond)
					if !test.isOpen {
						f.Close()
						f = opens(volume.Access{Write: true, Empty: true})
					}
					saves(f, "mine!")
					want, count := "mine!", 1
					if isChanged { // and what the program has saved gets the name of a conflict
						want, count = "next", 2
					}
					if all := b.atServer("e"); all["a"] != want || len(all) != count {
						t.Errorf("the server has %q", all)
					}
				})
			})
		}
	}
}

// A program deletes what only this computer has. In that moment another one has deleted that already, and somebody else has put a file there, which a program
// has given a new time. Nobody who has seen only the change has seen that file, so it stays.
func TestTimeIsNoReasonToDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onSeconds(t)
		p.files.failing("upload", 1000, wire.Errorf(wire.CodeRemoteDenied, "no"))
		p.save("docs/new", "new", nil, "a.txt")
		w := p.thing("docs/new")
		if err := p.steps.Trash(t.Context(), theVolume, p.thing("docs/new")); err != nil {
			t.Fatal(err)
		}
		p.put(there, "docs/new", "of somebody else")
		if _, err := p.times(t.Context(), at(there, "docs/new"), p.seen("docs/new")); err != nil {
			t.Fatal(err)
		}
		p.wantCode("the deletion", p.steps.Trash(t.Context(), theVolume, w), wire.CodeChanged)
		p.settled()
		p.wantServer("afterwards", map[string]string{"docs/": "", "docs/a.txt": "old", "docs/new": "of somebody else"})
	})
}

// People have put another file there that looks like the one with which a program has begun, so only the content tells them apart. A new time does not take
// that doubt away.
func TestTimeKeepsADoubt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onSeconds(t)
		base := p.base("docs/a.txt")
		base.SHA256 = p.files.hash("old")
		was := *base.MTime
		p.put(there, "docs/a.txt", "his")
		p.files.set(func() { p.files.servers[there].files["docs/a.txt"].mtime = was })
		p.save("docs/a.txt", "mine", base.InDoubt())
		// An old time: a new one would be a doubt by itself.
		if _, err := p.steps.SetTime(t.Context(), at(there, "docs/a.txt"), *p.seen("docs/a.txt"), "f_docs/a.txt", time.Unix(500, 0)); err != nil {
			t.Fatal(err)
		}
		conflict := conflictName("a.txt")
		p.settled()
		p.wantServer("afterwards", map[string]string{"docs/": "", "docs/a.txt": "his", "docs/" + conflict: "mine"})
	})
}
