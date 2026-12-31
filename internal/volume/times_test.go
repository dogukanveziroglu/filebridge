package volume

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// timeOf is a time that no server with whole seconds can keep.
var timeOf = time.Date(2003, 4, 5, 6, 7, 8, 9, time.UTC)

// times gives a file at the server another time, and returns how it was before.
func (b *writeBench) times(by Program, path string, to time.Time) Node {
	b.coreBench.Helper()
	was := b.mustFind(path)
	if err := b.Writable.SetTime(b.Context(), was, to, by); err != nil {
		b.coreBench.Errorf("a time for %s: %v", path, err)
	}
	return was
}

// eachOwner is a test with a file at the server that a program here has written, and with one of somebody else.
func eachOwner(t *testing.T, test func(t *testing.T, b *writeBench)) {
	for _, isOurs := range []bool{true, false} {
		t.Run(map[bool]string{true: "ours", false: "of somebody else"}[isOurs], func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				if b.put("docs/a", "text"); isOurs {
					b.saves(program(9), "docs/a", "text")
					time.Sleep(changes.Settle)
					b.send()
				}
				b.put("docs/other", "")
				time.Sleep(time.Hour)
				test(t, b)
			})
		})
	}
}

// A program gives a file at the server another time. That is no change of the content: the file keeps its number and its version, whoever has it open goes on,
// and what programs save afterwards replaces it.
func TestTimeAtTheServer(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p, reads, writes, old := program(1), program(2), program(3), program(4)
		r, f := b.mustOpen(reads, "docs/a", toRead), b.mustOpen(writes, "docs/a", toChange)
		b.is("read before", b.readsAs(old, "docs/a"), "text")
		was := b.times(p, "docs/a", timeOf)
		looks := func(when string) {
			t.Helper()
			now := b.mustFind("docs/a")
			if now.File != was.File || now.Version != was.Version || now.MTime == nil || !now.MTime.Equal(timeOf) {
				t.Errorf("%s it is %+v, and it was %+v", when, now, was)
			}
			all, err := b.Writable.List(t.Context(), b.folder("docs"))
			i := slices.IndexFunc(all, func(n Named) bool { return n.Name == "a" })
			if err != nil || i < 0 || all[i].File != was.File || !all[i].MTime.Equal(timeOf) {
				t.Errorf("%s the list has %+v, %v", when, all, err)
			}
		}
		looks("at once")
		b.is("the time at the server", b.files["docs/a"].mtime.Equal(timeOf.Truncate(time.Second)), true)
		for what, h := range map[string]File{"to read": r, "to write": f} {
			if now := h.Node(); now.File != was.File || now.Version != was.Version || !now.MTime.Equal(timeOf) {
				t.Errorf("the file that is open %s is %+v", what, now)
			}
		}
		time.Sleep(time.Hour)
		looks("after an hour,")
		if text, err := b.all(r); text != "text" || err != nil {
			t.Errorf("whoever has it open reads %q, %v", text, err)
		}
		b.is("a new reader", b.readsAs(program(5), "docs/a"), "text")
		b.closes(r)
		b.writes(f, "TEXT", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
		b.times(p, "docs/a", timeOf.Add(time.Hour))
		b.saves(old, "docs/a", "newest") // it has only seen what was there before all this
		time.Sleep(changes.Settle)
		b.is("what was sent at last", b.send(), []string{"docs/a"})
		b.is("at the server", b.at("docs/a"), "newest")
	})
}

// An editor has read the file, and saves it when another program has given it another time.
func TestTimeUnderAnEditor(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.is("read before", b.readsAs(p, "docs/a"), "text")
		b.times(program(2), "docs/a", timeOf)
		b.saves(p, "docs/a", "newest")
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
		b.is("at the server", b.at("docs/a"), "newest")
	})
}

// The next engine knows of it, and so does a file that has got another name since.
func TestTimeAtTheServerStays(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		was := b.times(p, "docs/a", timeOf)
		b.renames(p, "docs/a", "docs/b", "")
		is := func(b *writeBench, when string) {
			t.Helper()
			if now := b.mustFind("docs/b"); now.File != was.File || !now.MTime.Equal(timeOf) {
				t.Errorf("%s it is %+v, and it was %+v", when, now, was)
			}
		}
		is(b, "under its new name")
		time.Sleep(time.Hour)
		is(b, "an hour later")
		next := b.nextEngine()
		is(next, "in the next engine")
		next.times(p, "docs/b", timeOf.Add(time.Minute))
		if now := next.mustFind("docs/b"); now.File != was.File || !now.MTime.Equal(timeOf.Add(time.Minute)) {
			t.Errorf("after the next one it is %+v", now)
		}
	})
}

// Somebody else has saved the file since the program has seen it. With another time, that would look old, so nothing is set. Whoever looks again finds it.
func TestTimeOfAFileThatSomebodyHasChanged(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		was := b.mustFind("docs/a")
		b.put("docs/a", "of somebody else")
		saved := *b.files["docs/a"].mtime
		b.fails("the time", b.Writable.SetTime(t.Context(), was, timeOf, p), wire.CodeChanged)
		b.mustFind("docs/a") // the core knows of it now, and the program has still seen the one before
		b.fails("the time", b.Writable.SetTime(t.Context(), was, timeOf, p), wire.CodeChanged)
		b.is("the time at the server", b.files["docs/a"].mtime.Equal(saved), true)
		b.times(p, "docs/a", timeOf)
		b.is("its content", b.readsAs(p, "docs/a"), "of somebody else")
	})
}

// Somebody else puts another file of the same size there, with the time that the first one had. Programs get that one, and nobody takes it for the first.
func TestTimeThatComesBack(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		was := *b.files["docs/a"].mtime
		first := b.times(program(1), "docs/a", timeOf)
		time.Sleep(time.Hour)
		b.put("docs/a", "next").mtime = &was
		time.Sleep(time.Hour)
		if now := b.mustFind("docs/a"); !now.MTime.Equal(was) || now.File == first.File || !b.Writable.Now(now).MTime.Equal(was) {
			t.Errorf("it is %+v, and the first one was %+v", now, first)
		}
		b.is("its content", b.readsAs(program(2), "docs/a"), "next")
		b.saves(program(2), "docs/a", "last")
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
	})
}

// It stays a file that somebody else has saved: a program that has seen only the one before gets a conflict, as without the new time.
func TestTimeMakesNobodySeeAFile(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		old := program(1)
		b.is("read before", b.readsAs(old, "docs/a"), "text")
		b.put("docs/a", "of somebody else")
		time.Sleep(time.Hour)
		f := b.mustOpen(program(3), "docs/a", toChange) // which writes nothing
		b.times(program(2), "docs/a", timeOf)
		b.closes(f)
		b.saves(old, "docs/a", "newest")
		time.Sleep(changes.Settle)
		sent := b.send()
		if len(sent) != 1 || !strings.Contains(sent[0], "conflict") || b.at("docs/a") != "of somebody else" {
			t.Errorf("sent as %q, and the server has %q", sent, b.at("docs/a"))
		}
	})
}

// So it is for a program that opens the file without emptying it and then writes what it has made of the one before. It has not read what is there now.
func TestTimeMakesNobodySeeAFileThatItOpensToChange(t *testing.T) {
	for what, hasRead := range map[string]bool{"only the one before": false, "both": true} {
		t.Run(what, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("docs/a", "text")
				old := program(1)
				b.is("read before", b.readsAs(old, "docs/a"), "text")
				b.put("docs/a", "of somebody else")
				time.Sleep(time.Hour)
				b.times(program(2), "docs/a", timeOf)
				if hasRead {
					b.is("read since", b.readsAs(old, "docs/a"), "of somebody else")
				}
				f := b.mustOpen(old, "docs/a", toChange)
				b.writes(f, "newest", 0)
				if err := f.Truncate(t.Context(), int64(len("newest"))); err != nil {
					t.Error(err)
				}
				b.closes(f)
				time.Sleep(changes.Settle)
				sent := b.send()
				switch isConflict := len(sent) == 1 && strings.Contains(sent[0], "conflict"); {
				case len(sent) != 1, isConflict == hasRead:
					t.Errorf("sent as %q", sent)
				case isConflict:
					b.is("at the server", b.at("docs/a"), "of somebody else")
				}
			})
		})
	}
}

// The same if the new time is the one that it had, and the program writes before anybody here knows of that.
func TestTimeMakesNobodySeeAFileThatKeepsItsTime(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a", "text")
		old := program(1)
		b.is("read before", b.readsAs(old, "docs/a"), "text")
		at := wire.Location{Connection: "c_1", Path: "docs/a"}
		is := b.entry("docs/a", b.put("docs/a", "of somebody else"), false)
		time.Sleep(time.Hour)
		f := b.mustOpen(old, "docs/a", toChange)
		tells := b.tellsLate(func() {
			if _, err := b.hasTime(changes.Timed{At: at, File: b.mustFind("docs/a").File, Was: []wire.Entry{is, is}, Now: is, Shown: *is.MTime}); err != nil {
				t.Error(err)
			}
		})
		time.AfterFunc(time.Second, tells)
		b.writes(f, "newest", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		if sent := b.send(); len(sent) != 1 || !strings.Contains(sent[0], "conflict") || b.at("docs/a") != "of somebody else" {
			t.Errorf("sent as %q, and the server has %q", sent, b.at("docs/a"))
		}
	})
}

// As soon as the server has the new time, and before anybody here knows that, a list can show it. The file is still the same one for everybody, and whoever
// opens it waits for a moment.
func TestTimeThatNobodyKnowsYet(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p, other := program(1), program(2)
		was := b.mustFind("docs/a")
		r := b.mustOpen(other, "docs/a", toRead)
		opened, read := make(chan string, 1), make(chan string, 1)
		b.timed = func() {
			time.Sleep(time.Hour) // so that no list is good any more
			all, err := b.Writable.List(t.Context(), b.folder("docs"))
			i := slices.IndexFunc(all, func(n Named) bool { return n.Name == "a" })
			if err != nil || i < 0 || all[i].File != was.File || all[i].Version != was.Version {
				t.Errorf("the list has %+v, %v, and it was %+v", all, err, was)
			}
			go func() {
				text, err := b.all(r)
				read <- text + answerOf(err)
			}()
			go func() {
				f, err := b.opensIn(b.Writable, other, "docs/a", toChange)
				if err == nil {
					_, _, err = f.Write(t.Context(), []byte("T"), 0)
					err = errors.Join(err, f.Flush(), f.Close())
				}
				opened <- answerOf(err)
			}()
			time.Sleep(time.Second)
		}
		b.times(p, "docs/a", timeOf)
		b.is("whoever has it open", <-read, "textyes")
		b.is("whoever opens it", <-opened, "yes")
		b.closes(r)
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
		b.is("at the server", b.at("docs/a"), "Text")
	})
}

// Whoever has a file open asks for its new time over a slow server, and meanwhile another program writes to it. The first one goes on with that.
func TestTimeWhileAProgramBeginsToWrite(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a", strings.Repeat("old ", 1<<20))
		time.Sleep(time.Hour)
		r := b.mustOpen(program(1), "docs/a", toRead)
		b.times(program(2), "docs/a", timeOf)
		b.set(func() { b.delay = time.Second })
		read := make(chan string, 1)
		go func() {
			p := make([]byte, 4)
			_, err := r.ReadAt(t.Context(), p, 3<<20) // only the server has it
			read <- string(p) + ", " + answerOf(err)
		}()
		time.Sleep(time.Second / 2)
		b.set(func() { b.delay = 0 })
		b.saves(program(3), "docs/a", strings.Repeat("new ", 1<<20))
		b.is("whoever has it open", <-read, "new , yes")
		b.closes(r)
	})
}

// The answer is lost, and the server has done it, or does it a minute later. The program hears that, but the time is not from somebody else: the file keeps
// its number, and what programs save replaces it.
func TestTimeWhoseAnswerIsLost(t *testing.T) {
	for _, in := range []time.Duration{0, time.Minute} {
		t.Run(in.String(), func(t *testing.T) {
			eachOwner(t, func(t *testing.T, b *writeBench) {
				p, reads := program(1), program(2)
				b.is("read before", b.readsAs(p, "docs/a"), "text")
				r, was := b.mustOpen(reads, "docs/a", toRead), b.mustFind("docs/a")
				b.writeSteps.set(func() { b.arrivesIn = &in })
				b.fails("the time", b.Writable.SetTime(t.Context(), was, timeOf, program(3)), wire.CodeRemoteTimeout)
				last := time.Time{}
				for range 8 {
					time.Sleep(20 * time.Second)
					all, err := b.Writable.List(t.Context(), b.folder("docs"))
					i := slices.IndexFunc(all, func(n Named) bool { return n.Name == "a" })
					if err != nil || i < 0 || all[i].File != was.File || all[i].Version != was.Version {
						t.Fatalf("the list has %+v, %v, and it was %+v", all, err, was)
					}
					last = *all[i].MTime
				}
				b.is("the time in the last list", last.String(), timeOf.String())
				if now := b.mustFind("docs/a"); now.File != was.File || !now.MTime.Equal(timeOf) {
					t.Errorf("in the end it is %+v", now)
				}
				if text, err := b.all(r); text != "text" || err != nil {
					t.Errorf("whoever has it open reads %q, %v", text, err)
				}
				b.closes(r)
				b.saves(p, "docs/a", "newest")
				time.Sleep(changes.Settle)
				b.is("what was sent", b.send(), []string{"docs/a"})
				b.is("the server was asked to do it", b.timesSet, 1)
			})
		})
	}
}

// At the same moment, a program opens the file without looking for its name once more, or deletes it.
func TestTimeAndTheNextCall(t *testing.T) {
	for what, do := range map[string]func(b *writeBench, was Node) error{
		"reads": func(b *writeBench, was Node) error {
			f, err := b.Writable.OpenFor(b.Context(), was, toRead, program(2))
			if err == nil {
				b.closes(f)
			}
			return err
		},
		"writes": func(b *writeBench, was Node) error {
			f, err := b.Writable.OpenFor(b.Context(), was, toChange, program(2))
			if err == nil {
				b.writes(f, "T", 0)
				b.closes(f)
			}
			return err
		},
		"deletes": func(b *writeBench, _ Node) error {
			return b.Writable.Remove(b.Context(), b.mustFind("docs"), "a", program(2))
		},
	} {
		t.Run(what, func(t *testing.T) {
			eachOwner(t, func(t *testing.T, b *writeBench) {
				was, heard := b.mustFind("docs/a"), make(chan error, 1)
				b.timed = func() {
					go func() { heard <- do(b, was) }()
					time.Sleep(time.Second)
				}
				b.times(program(1), "docs/a", timeOf)
				if err := <-heard; err != nil {
					t.Error(err)
				}
				time.Sleep(changes.Settle)
				b.send()
				b.is("at the server", b.at("docs/a"), map[string]string{"reads": "text", "writes": "Text", "deletes": "(nothing)"}[what])
			})
		})
	}
}

// A server that cannot do it is asked nothing for each file of a large copy.
func TestTimeThatNoServerSets(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a", "text")
		n := b.mustFind("docs/a")
		b.writeSteps.set(func() { b.timeless = true })
		calls, links := len(b.calls), b.linksAsked
		if err := b.Writable.SetTime(t.Context(), n, timeOf, program(1)); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("got %v", err)
		}
		if len(b.calls) != calls || b.linksAsked != links {
			t.Errorf("the server was asked %q and for %d links", b.calls[calls:], b.linksAsked-links)
		}
	})
}

// The file gets another time while it is fetched for a program that wants to write, and then the connection is lost. The rest comes from the same file.
func TestTimeWhileAFileIsFetched(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		text := strings.Repeat("0123456789", 4*fetchPart/10)
		b.put("docs/a", text)
		time.Sleep(time.Hour)
		n := b.mustFind("docs/a")
		b.set(func() { b.speed = fetchPart })
		heard := make(chan error, 1)
		time.AfterFunc(1500*time.Millisecond, func() {
			heard <- b.Writable.SetTime(t.Context(), n, timeOf, program(1))
			b.set(func() { b.drops = 1 })
		})
		f, err := b.Writable.OpenFor(t.Context(), n, toChange, program(2)) // and nobody tries it once more
		if err := errors.Join(err, <-heard); err != nil {
			t.Fatal(err)
		}
		b.writes(f, "X", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
		b.is("at the server", b.at("docs/a") == "X"+text[1:], true)
	})
}

// Somebody else has saved the file, and a program gives that one the time of the version before, as touch -r and rsync --size-only do. It looks like the
// older version now, but whoever has seen or opened only that one has not seen what is there.
func TestTimeOfAnOlderVersion(t *testing.T) {
	for what, isLost := range map[string]bool{"at once": false, "the answer is lost": true} {
		for _, isOpen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, open %t", what, isOpen), func(t *testing.T) {
				eachOwner(t, func(t *testing.T, b *writeBench) {
					old := program(1)
					b.is("read before", b.readsAs(old, "docs/a"), "text")
					var f File
					if isOpen {
						f = b.mustOpen(old, "docs/a", toChange) // and has written nothing yet
					}
					was := *b.files["docs/a"].mtime
					time.Sleep(time.Hour)
					b.put("docs/a", "next").mtime = new(was.Add(time.Minute)) // as long as the one before
					time.Sleep(time.Hour)
					if isLost {
						b.writeSteps.set(func() { b.arrivesIn = new(time.Duration) })
						b.fails("the time", b.Writable.SetTime(t.Context(), b.mustFind("docs/a"), was, program(2)), wire.CodeRemoteTimeout)
					} else {
						b.times(program(2), "docs/a", was)
					}
					b.is("the time at the server", b.files["docs/a"].mtime.Equal(was), true)
					if b.mustFind("docs/a"); isOpen {
						b.writes(f, "T", 0)
						b.closes(f)
					} else {
						b.saves(old, "docs/a", "mine")
					}
					time.Sleep(changes.Settle)
					if sent := b.send(); len(sent) != 1 || !strings.Contains(sent[0], "conflict") || b.at("docs/a") != "next" {
						t.Errorf("sent as %q, and the server has %q", sent, b.at("docs/a"))
					}
				})
			})
		}
	}
}

// The answer is lost, and the program gives the file another name before the server has done it, or its folder, or the name of another file, as rsync does.
// The new time comes to the file all the same, wherever it is, and is from nobody else.
func TestTimeThatComesAfterARename(t *testing.T) {
	for name, renames := range map[string]func(b *writeBench) string{
		"another name":             func(b *writeBench) string { b.renames(program(3), "docs/a", "docs/b", ""); return "docs/b" },
		"the name of another file": func(b *writeBench) string { b.renames(program(3), "docs/a", "docs/other", ""); return "docs/other" },
		"another folder":           func(b *writeBench) string { b.renames(program(3), "docs", "else", ""); return "else/a" },
	} {
		for _, in := range []time.Duration{0, time.Minute} {
			t.Run(fmt.Sprint(name, ", ", in), func(t *testing.T) {
				eachOwner(t, func(t *testing.T, b *writeBench) {
					p := program(1)
					b.is("read before", b.readsAs(p, "docs/a"), "text")
					was := b.mustFind("docs/a")
					b.writeSteps.set(func() { b.arrivesIn = &in })
					b.fails("the time", b.Writable.SetTime(t.Context(), was, timeOf, program(3)), wire.CodeRemoteTimeout)
					time.Sleep(50 * time.Second) // until then, nobody asks a server that has said nothing
					path := renames(b)
					time.Sleep(2 * time.Minute)
					if now := b.mustFind(path); now.File != was.File || now.MTime == nil || !now.MTime.Equal(timeOf) {
						t.Errorf("it is %+v, and it was %+v", now, was)
					}
					b.is("read", b.readsAs(program(4), path), "text")
					b.saves(p, path, "newest")
					time.Sleep(changes.Settle)
					b.is("what was sent", b.send(), []string{path})
				})
			})
		}
	}
}

// The answer is lost, and then the file is deleted or replaced. The next one at its place can have this size and just this time, as from an archive, and it
// is another file all the same.
func TestTimeThatComesForAnotherFile(t *testing.T) {
	for name, replaces := range map[string]func(b *writeBench){
		"deleted": func(b *writeBench) { b.removes(program(3), "docs/a", "") },
		"saved":   func(b *writeBench) {},
	} {
		t.Run(name, func(t *testing.T) {
			eachOwner(t, func(t *testing.T, b *writeBench) {
				r, was := b.mustOpen(program(2), "docs/a", toRead), b.mustFind("docs/a")
				b.writeSteps.set(func() { b.arrivesIn = new(4 * time.Minute) })
				b.fails("the time", b.Writable.SetTime(t.Context(), was, timeOf, program(3)), wire.CodeRemoteTimeout)
				time.Sleep(50 * time.Second)
				replaces(b)
				b.saves(program(3), "docs/a", "next")
				if err := b.Writable.SetTime(t.Context(), b.mustFind("docs/a"), timeOf, program(3)); err != nil {
					t.Fatal(err)
				}
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{"docs/a"})
				time.Sleep(time.Minute)
				b.is("read", b.readsAs(program(4), "docs/a"), "next")
				time.Sleep(time.Minute)
				now := b.mustFind("docs/a")
				if (now.File == was.File) != (name == "saved") || !now.MTime.Equal(timeOf) { // to save keeps the number, as on a disk
					t.Errorf("it is %+v, and the first one was %+v", now, was)
				}
				b.closes(r)
				b.saves(program(3), "docs/a", "newest") // which has seen the one that it has saved
				time.Sleep(changes.Settle)
				b.is("sent then", b.send(), []string{"docs/a"})
			})
		})
	}
}

// The server has the new time, and then the disk of this computer has no room to write that down. It is still not from somebody else.
func TestTimeThatNobodyCanWriteDown(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.is("read before", b.readsAs(p, "docs/a"), "text")
		was := b.mustFind("docs/a")
		b.writeSteps.set(func() { b.timed = func() { b.refusesTimes(true) } })
		if err := b.Writable.SetTime(t.Context(), was, timeOf, p); err == nil {
			t.Error("the program hears nothing of it")
		}
		b.refusesTimes(false)
		time.Sleep(time.Minute)
		if now := b.mustFind("docs/a"); now.File != was.File || !now.MTime.Equal(timeOf) {
			t.Errorf("it is %+v, and it was %+v", now, was)
		}
		b.saves(p, "docs/a", "newest")
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
	})
}

func (b *writeBench) refusesTimes(isBroken bool) {
	b.coreBench.Helper()
	if err := b.db.Write(b.Context(), func(tx *sql.Tx) error {
		for _, on := range []string{"INSERT", "UPDATE"} {
			statement := "DROP TRIGGER no_times_" + on
			if isBroken {
				statement = "CREATE TRIGGER no_times_" + on + " BEFORE " + on + " ON sent BEGIN SELECT RAISE(ABORT, 'no room'); END"
			}
			if _, err := tx.Exec(statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
}

// A program has read a file, and then the engine has crashed, so nobody knows which version that was. Somebody else has saved the file since, and a program
// has given that a new time. What the first one saves does not replace it, and it does not delete it without a word.
func TestTimeAfterACrash(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		older, younger := program(5), Program{PID: 6, Start: time.Now().Add(time.Second)}
		if err := b.common.writes.hasNotSeen(wire.Location{Connection: "c_1"}); err != nil {
			t.Fatal(err)
		}
		b.put("a", "theirs")
		b.put("b", "theirs")
		time.Sleep(time.Hour)
		b.times(younger, "a", timeOf)
		b.times(younger, "b", timeOf)
		b.saves(older, "a", "mine")
		b.renames(older, "b", "b~", "")
		b.removes(older, "b~", wire.CodeChanged)
		time.Sleep(changes.Settle)
		if sent := b.send(); len(sent) != 1 || !strings.HasPrefix(sent[0], "a (conflict ") {
			t.Errorf("sent %q", sent)
		}
		b.is("a", b.at("a"), "theirs")
		b.is("b~", b.at("b~"), "theirs")
	})
}

// The answer is lost, the server does it later, and nobody can ask about that when the program tries once more. It is still not from somebody else.
func TestTimeThatNobodyCanAskFor(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.is("read before", b.readsAs(p, "docs/a"), "text")
		was := b.mustFind("docs/a")
		b.writeSteps.set(func() { b.arrivesIn = new(time.Minute) })
		b.fails("the time", b.Writable.SetTime(t.Context(), was, timeOf, p), wire.CodeRemoteTimeout)
		time.Sleep(2 * time.Minute)
		b.writeSteps.set(func() { b.hasNoAnswer = true })
		b.fails("once more", b.Writable.SetTime(t.Context(), was, timeOf, p), wire.CodeChanged)
		if now := b.mustFind("docs/a"); now.File != was.File || !now.MTime.Equal(timeOf) {
			t.Errorf("it is %+v, and it was %+v", now, was)
		}
		b.saves(p, "docs/a", "newest")
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
	})
}

// Through another connection a program has given the file another time. The volume can hear that twice, and whoever has read the file has still seen it.
func TestTimeThroughAnotherConnection(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p, at := program(1), wire.Location{Connection: "c_1", Path: "docs/a"}
		b.is("read before", b.readsAs(p, "docs/a"), "text")
		entry := func() wire.Entry {
			b.server.mu.Lock()
			defer b.server.mu.Unlock()
			return b.server.entry("docs/a", b.files["docs/a"], false)
		}
		was := entry()
		b.set(func() { b.files["docs/a"].mtime = new(timeOf.Truncate(time.Second)) })
		var news changes.News
		if err := b.write(&news, func(tx *sql.Tx) (err error) {
			is := changes.Timed{At: at, Was: []wire.Entry{was, was}, Now: entry(), Shown: timeOf}
			news.Changes, err = changes.HasTime(tx, &is, false)
			news.Timed = []changes.Timed{is}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		b.common.writes.told(news)
		b.saves(p, "docs/a", "newest")
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
	})
}

// A server that does not say the size of a file: programs have another one as soon as somebody has read it. That is no reason to say that somebody else has
// changed it.
func TestTimeOfAFileWithoutASize(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a", "text").noSize = true
		was := b.mustFind("docs/a")
		b.is("its content", b.readsAs(program(1), "docs/a"), "text")
		for _, n := range []Node{was, b.mustFind("docs/a")} {
			if err := b.Writable.SetTime(t.Context(), n, timeOf, program(1)); !errors.Is(err, errors.ErrUnsupported) {
				t.Errorf("for %+v: %v", n, err)
			}
		}
	})
}

// The server refuses the new time, which is about now, as after touch, and then somebody else saves a file of the same size. That is no late answer: whoever
// has seen only the version before gets a conflict.
func TestTimeThatTheServerRefuses(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.is("read before", b.readsAs(p, "docs/a"), "text")
		was, now := b.mustFind("docs/a"), time.Now()
		b.writeSteps.set(func() { b.noTime = wire.Errorf(wire.CodeRemoteDenied, "no") })
		b.fails("the time", b.Writable.SetTime(t.Context(), was, now, program(3)), wire.CodeRemoteDenied)
		b.put("docs/a", "next").mtime = new(now.Truncate(time.Second))
		time.Sleep(time.Minute)
		b.saves(p, "docs/a", "newest")
		time.Sleep(changes.Settle)
		if sent := b.send(); len(sent) != 1 || !strings.Contains(sent[0], "conflict") || b.at("docs/a") != "next" {
			t.Errorf("sent as %q, and the server has %q", sent, b.at("docs/a"))
		}
	})
}

// The answer is lost, and the next try is not made, because a transfer works there. The server can still do the first one, and that is from nobody else.
func TestTimeThatComesAfterABusyMoment(t *testing.T) {
	for name, no := range map[string]error{"busy": wire.Errorf(wire.CodeInUse, "a transfer works there"), "unknown": errors.ErrUnsupported} {
		t.Run(name, func(t *testing.T) {
			eachOwner(t, func(t *testing.T, b *writeBench) {
				p := program(1)
				b.is("read before", b.readsAs(p, "docs/a"), "text")
				was := b.mustFind("docs/a")
				b.writeSteps.set(func() { b.arrivesIn = new(time.Minute) })
				b.fails("the time", b.Writable.SetTime(t.Context(), was, timeOf, p), wire.CodeRemoteTimeout)
				time.Sleep(50 * time.Second)
				b.writeSteps.set(func() { b.noTime = no })
				if err := b.Writable.SetTime(t.Context(), b.mustFind("docs/a"), timeOf.Add(time.Hour), p); !errors.Is(err, no) {
					t.Errorf("once more: %v", err)
				}
				time.Sleep(time.Minute)
				if now := b.mustFind("docs/a"); now.File != was.File || !now.MTime.Equal(timeOf) {
					t.Errorf("it is %+v, and it was %+v", now, was)
				}
				b.saves(p, "docs/a", "newest")
				time.Sleep(changes.Settle)
				b.is("what was sent", b.send(), []string{"docs/a"})
			})
		})
	}
}

// The answer is lost, and then people replace the file through filebridge, or a program deletes it and somebody else puts another one there. That has the same
// size and just this time, as from an archive. It is no late answer: whoever has seen only the version before gets a conflict.
func TestTimeThatComesForAFileOfSomebodyElse(t *testing.T) {
	for name, puts := range map[string]func(b *writeBench, put func()){
		"people":  func(b *writeBench, put func()) { put(); b.told(b.byPeople("docs/a")) },
		"deleted": func(b *writeBench, put func()) { b.removes(program(3), "docs/a", ""); time.Sleep(time.Second); put() },
	} {
		t.Run(name, func(t *testing.T) {
			eachOwner(t, func(t *testing.T, b *writeBench) {
				p := program(1)
				b.is("read before", b.readsAs(p, "docs/a"), "text")
				b.writeSteps.set(func() { b.arrivesIn = new(4 * time.Minute) })
				b.fails("the time", b.Writable.SetTime(t.Context(), b.mustFind("docs/a"), timeOf, program(3)), wire.CodeRemoteTimeout)
				time.Sleep(50 * time.Second)
				puts(b, func() { b.put("docs/a", "next").mtime = new(timeOf.Truncate(time.Second)) })
				time.Sleep(time.Minute)
				b.mustFind("docs/a")
				b.saves(p, "docs/a", "newest")
				time.Sleep(changes.Settle)
				if sent := b.send(); len(sent) != 1 || !strings.Contains(sent[0], "conflict") || b.at("docs/a") != "next" {
					t.Errorf("sent as %q, and the server has %q", sent, b.at("docs/a"))
				}
			})
		})
	}
}

// Somebody else saves a file in the minute in which the one before it was saved, and some servers list only the minute. The exact times say that it is another
// one, so whoever has seen only the first one gets a conflict, also after the second one has got another time.
func TestTimeOfAnotherFileFromTheSameMinute(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		minute := time.Now().Add(-50 * time.Hour).Truncate(time.Hour).Add(17 * time.Minute)
		puts := func(text string, mtime time.Time) {
			f := b.put("docs/a", text)
			f.mtime, f.rough = &mtime, &minute
		}
		puts("text", minute)
		old := program(1)
		b.is("read before", b.readsAs(old, "docs/a"), "text")
		time.Sleep(time.Hour)
		puts("next", minute.Add(30*time.Second))
		time.Sleep(time.Hour)
		b.times(program(2), "docs/a", timeOf)
		b.saves(old, "docs/a", "newest")
		time.Sleep(changes.Settle)
		if sent := b.send(); len(sent) != 1 || !strings.Contains(sent[0], "conflict") || b.at("docs/a") != "next" {
			t.Errorf("sent as %q, and the server has %q", sent, b.at("docs/a"))
		}
	})
}

// Some servers list only the minute. While the time of a file is set there, a list has the minute of the new one, and the file is still as it was.
func TestTimeThatAListRounds(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		file := b.files["docs/a"]
		rounds := func() { b.set(func() { file.rough = new(file.mtime.Truncate(time.Minute)) }) }
		rounds()
		time.Sleep(time.Hour)
		p, read := program(1), make(chan string, 1)
		was := b.mustFind("docs/a")
		b.timed = func() {
			rounds()
			time.Sleep(time.Hour)
			all, err := b.Writable.List(t.Context(), b.folder("docs"))
			i := slices.IndexFunc(all, func(n Named) bool { return n.Name == "a" })
			if err != nil || i < 0 || all[i].File != was.File || all[i].Version != was.Version || !all[i].MTime.Equal(*was.MTime) {
				t.Errorf("meanwhile the list has %+v, %v, and it was %+v", all, err, was)
			}
			go func() { read <- b.readsAs(p, "docs/a") }() // which waits until the server has said yes
			time.Sleep(time.Second)
		}
		b.times(program(2), "docs/a", timeOf.Add(30*time.Second))
		b.is("read meanwhile", <-read, "text")
		b.saves(p, "docs/a", "newest")
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
	})
}

// A program sets a time and takes it back, and only then the queue tells of the first step. Whoever has the file open goes on with the time that it has.
func TestTimeThatIsToldLate(t *testing.T) {
	eachOwner(t, func(t *testing.T, b *writeBench) {
		first := timeOf.Add(time.Hour)
		b.times(program(1), "docs/a", first)
		r, f := b.mustOpen(program(2), "docs/a", toRead), b.mustOpen(program(3), "docs/a", toChange)
		var late []changes.News
		told := b.told
		b.writeSteps.set(func() { b.told = func(is changes.News) { late = append(late, is) } })
		b.times(program(1), "docs/a", timeOf)
		time.Sleep(time.Second)
		b.times(program(1), "docs/a", first)
		b.writeSteps.set(func() { b.told = told })
		for i := range late {
			told(late[i])
			for what, now := range map[string]Node{"to read": r.Node(), "to write": f.Node(), "by its name": b.mustFind("docs/a")} {
				if !now.MTime.Equal(first) {
					t.Errorf("after %d of the news, the file that is open %s has %v", i+1, what, now.MTime)
				}
			}
		}
		b.closes(r)
		b.writes(f, "TEXT", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("what was sent", b.send(), []string{"docs/a"})
	})
}
