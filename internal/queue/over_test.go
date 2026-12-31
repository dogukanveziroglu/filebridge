package queue

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about a program that gives a file the name of another one if the server has both, see over.go.

// overThing is what such a program wants, as it has seen both files.
func (p *programs) overThing(from, to string) changes.Thing {
	p.t.Helper()
	w := p.thing(from)
	w.Over = new(p.thing(to))
	return w
}

func (p *programs) renamesOver(from, to string) error {
	p.t.Helper()
	return p.steps.Move(context.Background(), theVolume, p.overThing(from, to), at(there, to))
}

func TestProgramRenamesOverAFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/index", "old")
		p.put(there, "docs/index.lock", "new")
		p.put(there, "other/b", "b")
		isNamed := false
		p.files.before("second c_1:docs/index", func() error {
			if isNamed {
				return nil
			}
			isNamed = true
			names := p.steps.Between(at(there, "docs"))
			if was := names["index"].Was; was == nil || *was.Size != 3 || names["index.lock"].Was == nil || len(names) != 2 {
				t.Errorf("between the two renames, the queue has %v", names)
			}
			return nil
		})
		if err := p.renamesOver("docs/index.lock", "docs/index"); err != nil || !isNamed {
			t.Fatal(err, isNamed)
		}
		if names := p.steps.Between(at(there, "docs")); names != nil && names["index"].Ended.IsZero() {
			t.Errorf("afterwards, the queue has %v", names)
		}
		// Right after the answer, and not some time later.
		p.wantServer("a new index", map[string]string{"docs/": "", "docs/index": "new", "trash: docs/index": "old", "other/": "", "other/b": "b"})
		if place, err := p.steps.Kept(t.Context(), at(there, "docs/index"), time.Now().Add(-time.Second), time.Time{}); err != nil || !strings.HasPrefix(place.Path, "docs/"+TrashName+"/") {
			t.Errorf("the old one is at %q, %v", place.Path, err)
		}
		if place, err := p.steps.Kept(t.Context(), at(there, "docs/index"), time.Now().Add(time.Second), time.Time{}); err != nil || place.Path != "" {
			t.Errorf("for whoever comes later, the old one is at %q, %v", place.Path, err)
		}
		time.Sleep(time.Second)
		first := time.Now()
		if err := p.renamesOver("other/b", "docs/index"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		place := func(since, until time.Time) string {
			is, err := p.steps.Kept(t.Context(), at(there, "docs/index"), since, until)
			if err != nil {
				t.Error(err)
			}
			return is.Path
		}
		// Whoever had a file open there goes on with the first one that was replaced while it was that file.
		old, next := place(first.Add(-time.Hour), time.Time{}), place(first.Add(-time.Millisecond), time.Time{})
		if old == "" || next == "" || old == next || place(first.Add(-time.Hour), first.Add(-time.Hour/2)) != "" || place(first.Add(-time.Hour), first) != old {
			t.Errorf("the two are at %q and %q", old, next)
		}
		p.settled()
		p.wantServer("from another folder", map[string]string{"docs/": "", "docs/index": "b", "trash: docs/index": "old", "trash: docs/index (2)": "new", "other/": ""})
		if w := p.work(); w.Volume.Moved != 2 || w.Volume.Deleted != 0 || w.Files.Failed != 0 || w.Files.Total != 2 || len(w.Warnings) != 0 {
			t.Errorf("the transfer has %+v, %+v, %q", w.Volume, w.Files, w.Warnings)
		}
		p.tidyAtLast(t)
	})
}

// overPrograms has two files, and what a program has saved in both of them and nobody could send.
func overPrograms(t *testing.T) *programs {
	p := withPrograms(t)
	p.put(there, "docs/a", "old")
	p.put(there, "docs/b", "b")
	p.put(there, "docs/new", "new")
	p.files.failing("upload", 1000, wire.Errorf(wire.CodeRemoteDenied, "no"))
	p.save("docs/a", "newer", p.base("docs/a"), "b")
	p.save("docs/new", "newest", p.base("docs/new"), "b")
	time.Sleep(10 * time.Minute)
	p.wantList("before", "failed docs/a: remote_denied", "failed docs/new: remote_denied")
	return p
}

// isWhole checks that a rename over a file has happened or not, and nothing in between.
func (p *programs) isWhole(what string, isDone bool) {
	p.t.Helper()
	server, list := map[string]string{"docs/": "", "docs/a": "old", "docs/b": "b", "docs/new": "new"}, []string{"failed docs/a: remote_denied", "failed docs/new: remote_denied"}
	if isDone {
		server, list = map[string]string{"docs/": "", "docs/a": "new", "docs/b": "b", "trash: docs/a": "old"}, []string{"deleted docs/a", "failed docs/a: remote_denied"}
	}
	p.wantServer(what, server)
	p.wantList(what, list...)
	synctest.Wait()
	if names := p.steps.Between(at(there, "docs")); names != nil {
		p.t.Errorf("%s: the queue still has %v", what, names)
	}
}

// The engine crashes at each call. Then the program has got no answer. It has happened or not, and what the program has saved is where its file is.
func TestProgramRenamesOverAFileAndCrashes(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, point string) (points []string) {
		synctest.Test(t, func(t *testing.T) {
			p := overPrograms(t)
			crashed := p.crashAt(point, &points)
			w := p.overThing("docs/new", "docs/a")
			ended := make(chan error, 1)
			go func() { ended <- p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a")) }()
			if point != "" {
				select {
				case <-crashed:
					p.crashes()
				case <-time.After(time.Minute):
					t.Fatalf("the point %s was not reached", point)
				}
			}
			if err := <-ended; err != nil && point == "" {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			p.settled()
			p.isWhole("after "+point, p.seen("docs/new") == nil)
			p.tidyAtLast(t)
		})
		return points
	}
	points := run(t, "")
	if len(points) < 8 {
		t.Errorf("only %q", points)
	}
	for _, point := range points {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			run(t, point)
		})
	}
}

// The answer to each request is lost, once or for as long as the program waits, and the server has done what was asked or not. Whatever the program
// hears, both files are somewhere, and at the end only one of the two is true. After a yes, it is done.
func TestProgramRenamesOverAFileWithoutAnswers(t *testing.T) {
	t.Parallel()
	var points []string
	synctest.Test(t, func(t *testing.T) {
		p := overPrograms(t)
		p.crashAt("", &points)
		if err := p.renamesOver("docs/new", "docs/a"); err != nil {
			t.Fatal(err)
		}
	})
	for _, point := range points {
		for _, times := range []int{1, 2, 1000} {
			t.Run(fmt.Sprint(point, ", ", times), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					p := overPrograms(t)
					w := p.overThing("docs/new", "docs/a")
					p.files.failing(point, times, errTimeout)
					err := p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a"))
					p.nothingIsMissing("right after the answer")
					time.Sleep(time.Hour)
					p.files.set(func() { p.files.hook = nil })
					p.settled()
					isDone := p.seen("docs/new") == nil
					if err == nil && !isDone {
						t.Error("the program has heard yes, and nothing has happened")
					}
					p.files.failing("upload", 1000, wire.Errorf(wire.CodeRemoteDenied, "no"))
					p.isWhole(fmt.Sprintf("the program has heard %v", err), isDone)
					p.tidyAtLast(t)
				})
			})
		}
	}
}

// The new file has its name, but the engine crashes or gets no answer, and before anybody knows that, somebody else uses the old name again, as with
// index.lock. The rename has happened all the same: what the program has saved is where its file is, and theirs stays.
func TestProgramRenamesOverAFileAndTheOldNameIsUsedAgain(t *testing.T) {
	for _, isCrash := range []bool{true, false} {
		t.Run(fmt.Sprint("a crash: ", isCrash), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := overPrograms(t)
				w := p.overThing("docs/new", "docs/a")
				isFirst, ended, reached := true, make(chan error, 1), make(chan bool, 1)
				p.files.before("after second c_1:docs/a", func() error {
					if !isFirst {
						return nil
					}
					isFirst = false
					p.files.set(func() {
						p.files.servers[there].files["docs/new"] = &data{text: "of somebody else", mtime: time.Now()}
						p.files.dead = isCrash
					})
					reached <- true
					return errTimeout
				})
				go func() { ended <- p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a")) }()
				if <-reached; isCrash {
					p.crashes()
				}
				if err := <-ended; err == nil {
					t.Error("nobody has got an answer, and the program hears yes")
				}
				time.Sleep(time.Hour)
				p.settled()
				p.wantServer("afterwards", map[string]string{"docs/": "", "docs/a": "new", "docs/b": "b", "docs/new": "of somebody else", "trash: docs/a": "old"})
				p.wantList("afterwards", "deleted docs/a", "failed docs/a: remote_denied")
				p.tidyAtLast(t)
			})
		})
	}
}

// nothingIsMissing checks that the server has the content of both files, wherever they are.
func (p *programs) nothingIsMissing(what string) {
	p.t.Helper()
	p.files.set(func() {
		has := map[string]bool{}
		for _, d := range p.files.servers[there].files {
			has[d.text] = true
		}
		if !has["old"] || !has["new"] {
			p.t.Errorf("%s: the server has only %v", what, p.files.servers[there].tree())
		}
	})
}

// The server is late with one of the renames: it does it when the engine has given it up already, or after the next engine has begun.
func TestProgramRenamesOverAFileAndTheServerIsLate(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"first", "second"} {
		for _, late := range []time.Duration{5 * time.Second, 50 * time.Second, 5 * time.Minute} {
			t.Run(fmt.Sprint(step, " ", late), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					p := overPrograms(t)
					isFirst := true
					p.files.set(func() {
						p.files.servers[there].lateStep = func(is string) time.Duration {
							if is == step && isFirst {
								isFirst = false
								return late
							}
							return 0
						}
					})
					began := time.Now()
					err := p.renamesOver("docs/new", "docs/a")
					if took := time.Since(began); took > 32*time.Second {
						t.Errorf("the program has waited for %v", took)
					}
					if err != nil && p.steps.Between(at(there, "docs")) == nil {
						t.Error("the server is still at it, and nobody says so")
					}
					p.nothingIsMissing("right after the answer")
					time.Sleep(time.Hour)
					p.settled()
					isDone := p.seen("docs/new") == nil
					if err == nil && !isDone {
						t.Error("the program has heard yes, and nothing has happened")
					}
					p.isWhole(fmt.Sprintf("the program has heard %v", err), isDone)
					p.tidyAtLast(t)
				})
			})
		}
	}
}

// Somebody else changes one of the two files, or takes it away, at each moment. Theirs is never gone without a word: it is at its place or in the trash.
func TestProgramRenamesOverAFileOfSomebodyElse(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"look c_1:docs/new", "look c_1:docs/a", "replace c_1:docs/a", "first c_1:docs/a", "after first c_1:docs/a", "second c_1:docs/a"} {
		for _, path := range []string{"docs/a", "docs/new"} {
			for _, isGone := range []bool{false, true} {
				t.Run(fmt.Sprint(call, ", ", path, ", ", isGone), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						p := withPrograms(t)
						p.put(there, "docs/a", "old")
						p.put(there, "docs/b", "b")
						p.put(there, "docs/new", "new")
						w := p.overThing("docs/new", "docs/a")
						isFirst := true
						p.files.before(call, func() error {
							if isFirst {
								isFirst = false
								p.files.set(func() {
									files := p.files.servers[there].files
									if delete(files, path); !isGone {
										files[path] = &data{text: "of somebody else", mtime: time.Now()}
									}
								})
							}
							return nil
						})
						err := p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a"))
						p.settled()
						all := map[string]string{}
						p.files.set(func() { all = maps.Clone(p.files.servers[there].tree()) })
						texts := map[string]string{}
						for where, text := range all {
							texts[text] = where
						}
						if !isGone && texts["of somebody else"] == "" {
							t.Errorf("their version is gone; the program has heard %v, and the server has %v", err, all)
						}
						if !isGone && texts["of somebody else"] != "" && strings.Contains(texts["of somebody else"], TrashName) && len(p.work().Warnings) == 0 {
							t.Errorf("their version is in the trash, and nobody says so: %v", all)
						}
						if err == nil && texts["new"] != "docs/a" && path == "docs/a" && !isGone && call != "second c_1:docs/a" {
							t.Errorf("the program has heard yes, and the server has %v", all)
						}
						if err != nil && path == "docs/a" && texts["new"] != "docs/new" {
							t.Errorf("the program has heard %v, and the server has %v", err, all)
						}
						if err != nil && path == "docs/new" && texts["old"] != "docs/a" {
							t.Errorf("the program has heard %v, and the server has %v", err, all)
						}
						if code := wire.CodeOf(err); err != nil && code != wire.CodeChanged && code != wire.CodePathNotFound {
							t.Errorf("the program has heard %v", err)
						}
						p.tidyAtLast(t)
					})
				})
			}
		}
	}
}

// Another program has saved the old file after this one has seen it, and that was not sent yet. It would be gone without a word.
func TestProgramRenamesOverAFileThatWasSavedSince(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/a", "old")
		p.put(there, "docs/new", "new")
		w := p.overThing("docs/new", "docs/a")
		p.save("docs/a", "of another program", p.base("docs/a"))
		p.wantCode("the old file was saved since", p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a")), wire.CodeChanged)
		p.settled()
		p.wantServer("afterwards", map[string]string{"docs/": "", "docs/a": "of another program", "docs/new": "new", "trash: docs/a": "old"})
		p.tidyAtLast(t)
	})
}

// If the server refuses one of the two renames, both files are where they were. And if it can have no trash, nothing is replaced, and the program hears what
// it has always heard.
func TestProgramRenamesOverAFileAndIsRefused(t *testing.T) {
	for call, want := range map[string]wire.Code{"first c_1:docs/a": wire.CodeRemoteDenied, "second c_1:docs/a": wire.CodeRemoteDenied, "trash": wire.CodeExists} {
		t.Run(call, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := overPrograms(t)
				if call == "trash" {
					p.files.failing("trash", 1000, wire.Errorf(wire.CodeCannotMove, "%w", ErrCannotMove))
				} else {
					p.files.failing(call, 1000, &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no")})
				}
				p.wantCode(call, p.renamesOver("docs/new", "docs/a"), want)
				p.isWhole(call, false)
				p.settled()
				p.files.set(func() { p.files.hook = nil })
				p.tidyAtLast(t)
			})
		})
	}
}

// Both files have a version that is just being sent. That is given up, or waited for if the copy is proven already, and then the program hears that it
// has to look again.
func TestProgramRenamesOverAFileThatIsBeingSent(t *testing.T) {
	for _, call := range []string{"put c_1:docs/a", "after upload c_1:docs/a", "second c_1:docs/a", "put c_1:docs/new", "second c_1:docs/new"} {
		t.Run(call, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.put(there, "docs/a", "old")
				p.put(there, "docs/new", "new")
				reached, goOn, isFirst := make(chan bool, 1), make(chan bool), true
				p.files.before(call, func() error {
					if isFirst {
						isFirst = false
						reached <- true
						<-goOn
					}
					return nil
				})
				path := strings.TrimPrefix(call[strings.Index(call, "c_1:"):], "c_1:")
				p.save(path, "saved", p.base(path))
				w := p.overThing("docs/new", "docs/a")
				<-reached
				time.AfterFunc(time.Second, func() { close(goOn) })
				err := p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a"))
				if err != nil && wire.CodeOf(err) != wire.CodeChanged {
					t.Errorf("the program has heard %v", err)
				}
				if err != nil {
					time.Sleep(10 * time.Millisecond) // as a volume does, because the queue tells of a new version a moment later
					if err = p.renamesOver("docs/new", "docs/a"); err != nil {
						t.Errorf("the second try: %v", err)
					}
				}
				p.settled()
				want := "new"
				if path == "docs/new" {
					want = "saved"
				}
				if now := p.files.servers[there].files["docs/a"]; now == nil || now.text != want || p.seen("docs/new") != nil {
					t.Errorf("the server has %v", p.files.servers[there].tree())
				}
				p.tidyAtLast(t)
			})
		})
	}
}

// The disk of this computer is full when the server has done one of the two renames. Nobody can write that down, and as soon as there is room, the end is
// found out.
func TestProgramRenamesOverAFileOnAFullDisk(t *testing.T) {
	for _, call := range []string{"replace c_1:docs/a", "after first c_1:docs/a", "after second c_1:docs/a", "after replace c_1:docs/a"} {
		t.Run(call, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := overPrograms(t)
				w := p.overThing("docs/new", "docs/a")
				const full = `CREATE TRIGGER no_room_1 BEFORE UPDATE ON items BEGIN SELECT RAISE(ABORT, 'no room'); END;
					CREATE TRIGGER no_room_2 BEFORE UPDATE ON uploads BEGIN SELECT RAISE(ABORT, 'no room'); END;
					CREATE TRIGGER no_room_3 BEFORE UPDATE ON trash BEGIN SELECT RAISE(ABORT, 'no room'); END;
					CREATE TRIGGER no_room_4 BEFORE DELETE ON uploads BEGIN SELECT RAISE(ABORT, 'no room'); END`
				isFirst := true
				p.files.before(call, func() error {
					if isFirst {
						isFirst = false
						p.do(func(tx *sql.Tx) error { _, err := tx.Exec(full); return err })
					}
					return nil
				})
				if err := p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a")); err == nil {
					t.Error("nobody has written it down, and the program hears yes")
				}
				p.nothingIsMissing("on the full disk")
				p.do(func(tx *sql.Tx) error {
					_, err := tx.Exec("DROP TRIGGER no_room_1; DROP TRIGGER no_room_2; DROP TRIGGER no_room_3; DROP TRIGGER no_room_4")
					return err
				})
				p.crashes()
				time.Sleep(time.Hour)
				p.settled()
				p.isWhole("afterwards", p.seen("docs/new") == nil)
				p.tidyAtLast(t)
			})
		})
	}
}

// Whoever looks at the two files through another connection while one gets the name of the other never finds that the name is gone.
func TestProgramRenamesOverAFileThatIsSeenElsewhere(t *testing.T) {
	for name, of := range onePlace {
		if len(of.tops) == 1 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPlaces(t, name)
				p.puts("a", "old")
				p.puts("new", "the new one")
				time.Sleep(time.Minute)
				by := volume.Program{PID: 7, Start: time.Now()}
				seen, isFirst := make(chan string, 1), true
				p.files.set(func() {
					p.files.hook = func(_ context.Context, call string) error {
						if strings.HasPrefix(call, "second ") && isFirst {
							isFirst = false
							go func() {
								v := p.views[len(p.views)-1]
								all, err := v.List(t.Context(), v.Root())
								names := fmt.Sprint(err)
								for _, n := range all {
									names += " " + n.Name
								}
								_, err = v.Look(t.Context(), v.Root(), "a")
								seen <- fmt.Sprint(names, ", ", err)
							}()
							time.Sleep(time.Second)
						}
						return nil
					}
				})
				if !p.renames(0, "new", "a", by) {
					t.Fatal("it was refused")
				}
				if got := <-seen; got != "<nil> a, <nil>" && got != "<nil> a new, <nil>" {
					t.Errorf("through the other connection: %s", got)
				}
				time.Sleep(time.Minute)
				for i, v := range p.views {
					if n, err := v.Look(t.Context(), v.Root(), "a"); err != nil || n.Size != 11 {
						t.Errorf("volume %d has %+v, %v", i, n, err)
					}
				}
			})
		})
	}
}

// The same for whoever looks at the files through another connection. Nobody knows their sizes there, but the names are not free.
func TestProgramRenamesOverAFileThatIsSeenElsewhereWhileTheNextEngineHasNoServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlaces(t, "plain")
		p.puts("a", "old")
		p.puts("new", "the new one")
		seen := func(path string) *wire.Entry {
			is, err := p.layer.Look(t.Context(), p.placeIn(p.views[0], path))
			if err != nil {
				t.Fatal(err)
			}
			return &is
		}
		w, to := changes.Thing{At: p.placeIn(p.views[0], "new"), Seen: seen("new")}, p.placeIn(p.views[0], "a")
		w.Over = &changes.Thing{At: to, Seen: seen("a")}
		crashed := p.crashAt("after first c_1:in/a #1", new([]string))
		steps, ended := p.Steps(), make(chan error, 1)
		go func() { ended <- steps.Move(context.Background(), "vol_0", w, to) }()
		select {
		case <-crashed:
		case <-time.After(time.Minute):
			t.Fatal("the first rename was not made")
		}
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		p.crash()
		<-ended
		for _, top := range p.tops {
			names := p.Steps().Between(top)
			if _, isA := names["a"]; !isA || len(names) != 2 {
				t.Errorf("right after the start, the queue has %v in %v", names, top)
			}
		}
		p.files.set(func() { p.files.servers[there].down = nil })
		time.Sleep(time.Hour)
		if now := p.now(""); now["a"] != "the new one" {
			t.Errorf("in the end the server has %q", now)
		}
	})
}

// The engine crashes between the two renames, and the server is away. The next engine knows at once what programs have to find until the end.
func TestProgramRenamesOverAFileWhileTheNextEngineHasNoServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := overPrograms(t)
		crashed := p.crashAt("after first c_1:docs/a #1", new([]string))
		w := p.overThing("docs/new", "docs/a")
		ended := make(chan error, 1)
		go func() { ended <- p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a")) }()
		select {
		case <-crashed:
		case <-time.After(time.Minute):
			t.Fatal("the first rename was not made")
		}
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		p.crashes()
		<-ended
		time.Sleep(time.Hour)
		names := p.steps.Between(at(there, "docs"))
		if was, is := names["a"].Was, names["new"].Was; was == nil || is == nil || *was.Size != 3 || *is.Size != 3 || was.MTime.Equal(*is.MTime) || !names["a"].Ended.IsZero() {
			t.Errorf("without a server, the queue has %v", names)
		}
		var err error
		p.do(func(tx *sql.Tx) error { err = p.steps.Busy(tx, at(there, "docs/a"), true); return nil })
		p.wantCode("to write there meanwhile", err, wire.CodeInUse)
		p.files.set(func() { p.files.servers[there].down = nil })
		time.Sleep(time.Hour)
		p.settled()
		p.isWhole("afterwards", true)
		p.tidyAtLast(t)
	})
}

// The old file is in the trash, the new one does not have the name yet, and the list of transfers cannot be read for a while. That says nothing about the
// files: as soon as it can be read again, the rename goes on, and there is a file with the name.
func TestProgramRenamesOverAFileAndTheListCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := overPrograms(t)
		w := p.overThing("docs/new", "docs/a")
		renames := func(from, to string) {
			p.do(func(tx *sql.Tx) error {
				_, err := tx.Exec("ALTER TABLE trash RENAME COLUMN " + from + " TO " + to)
				return err
			})
		}
		isFirst := true
		p.files.before("after first c_1:docs/a", func() error {
			if !isFirst {
				return nil
			}
			isFirst = false
			renames("replaced", "unreadable")
			time.AfterFunc(3*time.Minute, func() { renames("unreadable", "replaced") })
			return errTimeout
		})
		if err := p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a")); err == nil {
			t.Error("nobody has got an answer, and the program hears yes")
		}
		time.Sleep(time.Hour)
		p.settled()
		p.isWhole("afterwards", true)
		p.tidyAtLast(t)
	})
}

// The engine crashes before it has asked the server for anything, and the row of the rename in the list is lost. Nobody knows any more which file was to be
// replaced, so none is.
func TestProgramRenamesOverAFileAndItsRowIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := overPrograms(t)
		crashed := p.crashAt("replace c_1:docs/a #1", new([]string))
		w := p.overThing("docs/new", "docs/a")
		ended := make(chan error, 1)
		go func() { ended <- p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a")) }()
		select {
		case <-crashed:
		case <-time.After(time.Minute):
			t.Fatal("the server was not asked")
		}
		p.do(func(tx *sql.Tx) error { _, err := tx.Exec("DELETE FROM items WHERE how = 'move'"); return err })
		p.put(there, "docs/a", "of somebody else")
		p.crashes()
		<-ended
		time.Sleep(time.Hour)
		p.settled()
		p.wantServer("afterwards", map[string]string{"docs/": "", "docs/a": "of somebody else", "docs/b": "b", "docs/new": "new"})
	})
}

// Until a rename over a file begins, its request is in the way of a copy of the old file, as that of a replacement is: the file is about to go.
func TestCopyOfAFileThatIsAboutToBeReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/a", "old")
		p.put(there, "docs/new", "new")
		isAsked := false
		p.files.before("look c_1:docs/new", func() error {
			if isAsked {
				return nil
			}
			isAsked = true
			for _, path := range []string{"docs/new", "docs/a"} {
				_, err := p.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(there, path)), Target: new(at(here, ""))})
				p.wantCode("a copy of "+path, err, wire.CodeInUse)
			}
			return nil
		})
		if err := p.renamesOver("docs/new", "docs/a"); err != nil || !isAsked {
			t.Error(err, isAsked)
		}
	})
}

// Two files get one name, one after the other, and the volumes have not heard of the first one yet. What counts for the name is the rename that goes on.
func TestBetweenOfTwoRenames(t *testing.T) {
	v := &VolumeSteps{&Service{}}
	begins := func(n int64, from string, is, was int64) {
		v.service.volumes.between.begins(upload{n: n, step: byMove, Upload: Upload{Source: at(there, from), Target: at(there, "a")}},
			item{how: byMove, size: &is, seen: seen{Over: &seen{Kind: wire.File, Size: &was}}}, nil)
	}
	for range 50 {
		begins(1, "b", 2, 1)
		v.service.volumes.between.ends(1, time.Now())
		begins(2, "c", 3, 2)
		names := v.Between(at(there, ""))
		if is := names["a"]; !is.Ended.IsZero() || is.Was == nil || *is.Was.Size != 2 || len(names) != 3 {
			t.Fatalf("while the second one goes on, it is %+v", is)
		}
		v.service.volumes.between.ends(2, time.Now())
		if is := v.Between(at(there, ""))["a"]; is.Ended.IsZero() || *is.Was.Size != 2 {
			t.Fatalf("after both it is %+v", is)
		}
		v.service.volumes.between.forgets(2)
		v.service.volumes.between.forgets(1)
	}
}

// Nobody can write down how a rename has ended, because the disk of this computer is full. Until there is room, it has not ended for anybody: a program that
// finds a name free would put another file there.
func TestProgramRenamesOverAFileAndItsEndCannotBeWritten(t *testing.T) {
	for what, answer := range map[string]error{"done": nil, "given up": errTimeout, "refused": &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no")}} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := overPrograms(t)
				w := p.overThing("docs/new", "docs/a")
				if answer != nil {
					p.files.failing("replace c_1:docs/a", 1000, answer)
				}
				p.exec("CREATE TRIGGER no_room BEFORE DELETE ON uploads BEGIN SELECT RAISE(ABORT, 'no room'); END")
				if err := p.steps.Move(context.Background(), theVolume, w, at(there, "docs/a")); err == nil {
					t.Error("nobody has written it down, and the program hears yes")
				}
				for i := range 2 * 3600 {
					if is := p.steps.Between(at(there, "docs"))["a"]; is.Was == nil || !is.Ended.IsZero() {
						t.Errorf("after %d seconds more it is %+v", i, is)
						break
					}
					time.Sleep(time.Second)
				}
				p.files.set(func() { p.files.hook = nil })
				p.exec("DROP TRIGGER no_room")
				time.Sleep(time.Hour)
				p.settled()
				p.files.failing("upload", 1000, wire.Errorf(wire.CodeRemoteDenied, "no"))
				p.isWhole("afterwards", p.seen("docs/new") == nil)
				p.tidyAtLast(t)
			})
		})
	}
}
