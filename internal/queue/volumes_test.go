package queue

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What the volumes remember of a file that was sent is how the server has shown it under its temporary name. A look afterwards could be about
// the file of somebody else.
func TestSentAsTheServerHasShownIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		p.files.set(func() { v.timeStep = time.Hour }) // it keeps other times than the program has set
		time.Sleep(90 * time.Minute)
		p.once("after commit", func() { v.files["a.txt"] = &data{text: "his!", mtime: time.Now()} })
		p.save("a.txt", "mine", nil)
		at90 := time.Now()
		p.settled()
		want := at90.Truncate(time.Hour)
		p.do(func(tx *sql.Tx) error {
			sent, err := changes.SentIn(tx, at(there, ""), false)
			if f := sent["a.txt"]; err != nil || f.Base.MTime == nil || !f.Base.MTime.Equal(want) || f.Base.SHA256 != "mine" || !f.Shown.Equal(at90) {
				t.Errorf("sent is %+v, %v, want the time %v", f, err, want)
			}
			return nil
		})
		came := false
		p.mu.Lock()
		for _, n := range p.news {
			if e, isThere := n.Came[at(there, "a.txt")]; isThere {
				came = e.MTime != nil && e.MTime.Equal(want) && *e.Size == 4
			}
		}
		p.mu.Unlock()
		if !came {
			t.Error("nobody was told how the server has shown it")
		}
		// So the next save of the program is a conflict with that of somebody else.
		p.save("a.txt", "next", &changes.Base{Version: 1})
		time.Sleep(3 * time.Second)
		conflict := conflictName("a.txt")
		p.settled()
		p.wantServer("afterwards", map[string]string{"a.txt": "his!", conflict: "next"})
	})
}

// The server has the content already, and somebody changes the file right after it was compared. What was compared counts, so the next save of
// the program does not replace that change.
func TestSentAsItWasCompared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		p.put(there, "a.txt", "same")
		p.once("after sha256", func() { v.files["a.txt"] = &data{text: "his!", mtime: time.Now()} })
		p.save("a.txt", "same", nil)
		p.settled()
		p.save("a.txt", "mine", &changes.Base{Version: 1})
		time.Sleep(3 * time.Second)
		conflict := conflictName("a.txt")
		p.settled()
		p.wantServer("afterwards", map[string]string{"a.txt": "his!", conflict: "mine"})
		p.tidyAtLast(t)
	})
}

// After Stop, a program has two seconds for what it wants, also if the change has waited for a long time.
func TestStopHoldsForAMoment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		change := p.save("a.txt", "mine", nil)
		time.Sleep(time.Hour)
		p.wantList("before", "queued a.txt, waits: remote_unreachable")
		if err := p.steps.Stop(t.Context(), change); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1900 * time.Millisecond)
		p.wantList("for a moment", "settling a.txt")
		time.Sleep(time.Second)
		if got := p.list(); len(got) != 1 || got[0][:6] != "queued" {
			t.Errorf("afterwards: %q", got)
		}
		p.mu.Lock()
		if len(p.news) < 3 { // it was taken, it could not be sent, and it was stopped
			t.Errorf("nobody was told: %+v", p.news)
		}
		p.mu.Unlock()
		if err := p.steps.Stop(t.Context(), 999); err != nil {
			t.Errorf("a change that is gone: %v", err)
		}
		p.files.set(func() { p.files.servers[there].down = nil })
		p.settled()
		p.wantServer("sent", map[string]string{"a.txt": "mine"})
	})
}

func (p *programs) busy(path string, isWrite bool) (err error) {
	p.do(func(tx *sql.Tx) error { err = p.steps.Busy(tx, at(there, path), isWrite); return nil })
	return err
}

// What another transfer does decides about what a program may do, and at which places.
func TestBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		for _, path := range []string{"docs/a", "docs/sub/b", "other/x"} {
			p.put(there, path, "text")
			p.put(here, path, "text")
		}
		isBusy := func(what, path string, write, takeAway bool) {
			t.Helper()
			for _, isWrite := range []bool{true, false} {
				err := p.busy(path, isWrite)
				want := takeAway
				if isWrite {
					want = write
				}
				if (err != nil) != want || err != nil && wire.CodeOf(err) != wire.CodeInUse {
					t.Errorf("%s, %s, to write %v: %v", what, path, isWrite, err)
				}
			}
		}
		for _, test := range []struct {
			what string
			make func() wire.Transfer
			// Whether a program may write to docs/a, and take it away; both are free at other/x.
			write, takeAway bool
		}{
			{"a copy from there", func() wire.Transfer { return p.create("", at(here, "copies"), at(there, "docs")) }, false, true},
			{"a copy to there", func() wire.Transfer { return p.create(wire.Skip, at(there, ""), at(here, "docs")) }, true, true},
			{"a deletion", func() wire.Transfer { return p.remove(at(there, "docs")) }, true, true},
			{"a rename", func() wire.Transfer { return p.move(at(there, "other"), at(there, "docs")) }, true, true},
		} {
			isBusy("before "+test.what, "docs/a", false, false)
			p.files.waiting("")
			tr := test.make()
			isBusy(test.what, "docs/a", test.write, test.takeAway)
			isBusy(test.what, "docs", test.write, test.takeAway)
			isBusy(test.what, "other/x", false, false)
			if _, err := p.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			p.files.set(func() { p.files.hook = nil })
			p.put(there, "docs/a", "text")
			p.put(there, "docs/sub/b", "text")
		}
		// Its own sending does not hold up a program that writes, and one that takes the file away stops it first.
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		p.save("docs/new", "mine", nil)
		time.Sleep(time.Minute)
		isBusy("a sending", "docs/new", false, true)
		isBusy("a sending", "docs", true, true)
		isBusy("a sending", "docs/a", false, false)
		p.files.set(func() { p.files.servers[there].down = nil })
		p.settled()
	})
}

// Over FTP nobody says for certain that something is missing, there is no way to ask for one name, and case can count or not.
func TestSendToAVagueServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		p.files.set(func() {
			v.noHas, v.vague, v.names = true, true, Names{IgnoreCase: true, CaseUnknown: true, HidesLinks: true, Slash: "／"}
			v.put("docs/old", "old")
			v.put("docs/b", "beside")
		})
		if ignores, err := p.steps.IgnoresCase(t.Context(), at(there, "")); err != nil || !ignores {
			t.Errorf("it ignores case: %v, %v", ignores, err)
		}
		if slash, err := p.steps.Slash(t.Context(), at(there, "")); err != nil || slash != "／" {
			t.Errorf("it writes a slash as %q, %v", slash, err)
		}
		p.save("docs/new", "new", nil, "b")
		p.save("docs/old", "newer", p.base("docs/old"))
		p.save("none/x", "lost", nil)
		time.Sleep(10 * time.Minute)
		p.wantServer("sent", map[string]string{"docs/": "", "docs/b": "beside", "docs/new": "new", "docs/old": "newer", "trash: docs/old": "old"})
		if got := p.list(); len(got) != 1 || got[0] != "queued none/x, waits: path_not_found" && got[0] != "failed none/x: remote_error" {
			t.Errorf("without its folder: %q", got)
		}
	})
}

// A server that ignores case has one file for two spellings.
func TestSendWithoutCase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		p.files.set(func() { v.names.IgnoreCase = true })
		v.put("Notes.txt", "his")
		var c changes.Change
		p.do(func(tx *sql.Tx) (err error) {
			c, err = changes.Begin(tx, changes.New{Volume: theVolume, At: at(there, "notes.txt"), IgnoreCase: true, File: "f", Empty: true})
			return err
		})
		p.whole(c.N, c.Next, "mine")
		time.Sleep(3 * time.Second)
		conflict := conflictName("notes.txt")
		p.settled()
		p.wantServer("afterwards", map[string]string{"Notes.txt": "his", conflict: "mine"})
	})
}

// A saved file that a program has moved to another folder is a conflict there like every other one. What was beside it in its old folder says
// nothing about the new one.
func TestConflictAfterAMove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		for _, path := range []string{"a/x.txt", "a/beside.txt", "b/other.txt"} {
			p.put(there, path, path)
		}
		p.save("a/x.txt", "mine", p.base("a/x.txt"), "beside.txt")
		if err := p.renames("a/x.txt", "b/x.txt"); err != nil {
			t.Fatal(err)
		}
		p.files.set(func() { p.files.servers[there].put("b/x.txt", "his, and longer") })
		time.Sleep(3 * time.Second)
		conflict := conflictName("b/x.txt")
		p.settled()
		p.wantServer("afterwards", map[string]string{"a/": "", "a/beside.txt": "a/beside.txt", "b/": "", "b/other.txt": "b/other.txt", "b/x.txt": "his, and longer", conflict: "mine"})
	})
}

// What a server has said of its names counts until somebody changes the connection, also for programs.
func TestNamesAfterAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		wantIgnores := func(what string, want bool) {
			t.Helper()
			if got, err := p.steps.IgnoresCase(t.Context(), at(there, "")); err != nil || got != want {
				t.Errorf("%s: got %v, %v", what, got, err)
			}
		}
		set := func(ignores bool) { p.files.set(func() { p.files.servers[there].names.IgnoreCase = ignores }) }
		set(true)
		wantIgnores("at first", true)
		set(false)
		wantIgnores("without a change of the connection", true)
		p.Changed(there)
		wantIgnores("after it", false)
		p.Changed(there)
		p.files.lateNames = func() { p.files.lateNames = nil; set(true); p.Changed(there) }
		wantIgnores("with a change before the answer", true)
		wantIgnores("and later", true)
	})
}

// A thousand files at once are sent four at a time, and a rename does not wait for all of them.
func TestManySaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "x/a", "a")
		p.files.waiting("put")
		for i := range 300 {
			p.save("docs/"+string(rune('a'+i%26))+time.Duration(i).String(), "text", nil)
		}
		p.put(there, "docs/", "")
		time.Sleep(5 * time.Second)
		begin := time.Now()
		if err := p.renames("x/a", "x/b"); err != nil || time.Since(begin) > 5*time.Second {
			t.Errorf("a rename has taken %v: %v", time.Since(begin), err)
		}
		p.settled()
		if w := p.work(); w.Volume.Sent != 300 || p.files.most > 4 {
			t.Errorf("sent %d, %d at once", w.Volume.Sent, p.files.most)
		}
	})
}

// The disk of this computer is full, so nobody can write down that a file was sent or deleted. It is found out as soon as there is room, and
// done once.
func TestVolumeWithAFullDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "old", "old")
		p.put(there, "b", "b")
		p.exec("CREATE TRIGGER is_full BEFORE INSERT ON sent BEGIN SELECT RAISE(ABORT, 'full'); END")
		p.save("new", "new", nil)
		p.save("old", "newer", p.base("old"))
		time.Sleep(10 * time.Minute)
		if got := p.list(); len(got) != 2 {
			t.Errorf("the list has %q", got)
		}
		if err := p.unlink("b"); err == nil {
			t.Error("a deletion that nobody can write down")
		}
		p.exec("DROP TRIGGER is_full")
		p.settled()
		p.wantServer("with room", map[string]string{"new": "new", "old": "newer", "trash: old": "old", "b": "b"})

		p.exec("CREATE TRIGGER is_full BEFORE DELETE ON uploads WHEN old.step = 'trash' BEGIN SELECT RAISE(ABORT, 'full'); END")
		if err := p.unlink("b"); err == nil {
			t.Error("nobody has written down that it is deleted")
		}
		time.Sleep(time.Minute)
		p.exec("DROP TRIGGER is_full")
		p.settled()
		p.wantServer("with room again", map[string]string{"new": "new", "old": "newer", "trash: old": "old", "trash: b": "b"})
		if w := p.work(); w.Volume.Deleted != 1 || w.InTrash != 1 {
			t.Errorf("the transfer has %+v, %d in the trash", w.Volume, w.InTrash)
		}
		p.tidyAtLast(t)
	})
}

// The engine has ended while a program was writing. The user sends the interrupted version again, and the one before it is still to be sent
// itself, by now under another name. So it waits for that one, and then takes its place. If that one was given up, nobody knows what the
// program has seen, and everything at the server is something else.
func TestSendAfterTheVersionBefore(t *testing.T) {
	for _, isGivenUp := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			old := "old"
			if isGivenUp {
				old = "" // nobody knows a size or a time either, and an empty file must not look like that
			}
			p.put(there, "a.txt", old)
			p.files.set(func() { p.files.servers[there].down = errUnreachable })
			first := p.save("a.txt", "one", nil)
			var left changes.Change
			p.do(func(tx *sql.Tx) error {
				next, err := changes.Next(tx, first, changes.Beginning{Empty: true}, time.Now())
				if err != nil {
					return err
				}
				p.files.set(func() {
					p.files.servers[wire.SpoolID].files[strconv.FormatInt(next.Version, 10)] = &data{text: "two", mtime: time.Now()}
				})
				if left, _, err = changes.Broken(tx, first, wire.ChangeInterrupted, nil, time.Now()); err != nil {
					return err
				}
				_, err = changes.Rename(tx, first, changes.New{Volume: theVolume, At: at(there, "c.txt")}, time.Now())
				return err
			})
			size := int64(len("two"))
			p.exec("UPDATE versions SET size = ?, mtime = (SELECT mtime FROM versions WHERE n = 1) WHERE n = ?", size, left.Whole)
			p.files.set(func() {
				spool := p.files.servers[wire.SpoolID].files
				spool[strconv.FormatInt(left.Whole, 10)].mtime = spool["1"].mtime
			})
			if isGivenUp {
				var gone []int64
				p.do(func(tx *sql.Tx) (err error) { gone, err = changes.GiveUp(tx, first, 1); return err })
				p.dropFiles(gone)
			}
			p.do(func(tx *sql.Tx) error { return changes.Retry(tx, left.N, nil, false, false, time.Now()) })
			p.steps.Wake()
			time.Sleep(time.Minute)
			p.files.waiting("put") // so that the second one has to wait
			p.files.set(func() { p.files.servers[there].down = nil })
			p.settled()
			want := map[string]string{"a.txt": old, "c.txt": "two", "trash: c.txt": "one"}
			if isGivenUp {
				want = map[string]string{"a.txt": old}
				p.files.set(func() {
					for path, d := range p.files.servers[there].files {
						if strings.HasPrefix(path, "a (conflict") {
							want[path] = d.text
						}
					}
				})
				if len(want) != 2 {
					t.Errorf("there is no conflict: %v", want)
				}
			}
			p.wantServer("afterwards", want)
			w, conflicts := p.work(), 0 // to follow its own file is none
			if isGivenUp {
				conflicts = 1
			}
			if w.Volume.Conflicts != int64(conflicts) || len(w.Warnings) != conflicts {
				t.Errorf("%d conflicts, and the user reads %q, want %d", w.Volume.Conflicts, w.Warnings, conflicts)
			}
			p.tidyAtLast(t)
		})
	}
}

// The disk with the spool does not answer. That is no reason to ask the server again and again, or to give up.
func TestSendWithoutTheSpool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() { p.files.servers[wire.SpoolID].down = &ConnectionError{wire.SpoolID, errTimeout} })
		p.save("a.txt", "mine", nil)
		time.Sleep(time.Hour)
		if n := p.files.count("upload"); n > 30 {
			t.Errorf("%d tries in an hour", n)
		}
		p.wantList("without the spool", "queued a.txt, waits: remote_timeout")
		p.put(there, "b", "b")
		if err := p.unlink("b"); err != nil {
			t.Errorf("the server works: %v", err)
		}
		p.files.set(func() { p.files.servers[wire.SpoolID].down = nil })
		p.settled()
		p.wantServer("with the spool", map[string]string{"a.txt": "mine", "trash: b": "b"})
		p.tidyAtLast(t)
	})
}

// Another transfer waits for what was not sent, and the error names it. What stays on this computer, what a program has only opened, and what
// has left its place is in nobody's way.
func TestTransferMeetsChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/a.txt", "a")
		p.files.failing("upload c_1", 1000, wire.Errorf(wire.CodeRemoteDenied, "no"))
		begin := func(path string, n changes.New) (c changes.Change) {
			n.Volume, n.At, n.File = theVolume, at(there, path), "f"
			p.do(func(tx *sql.Tx) (err error) { c, err = changes.Begin(tx, n); return err })
			return c
		}
		lock := begin("docs/.~lock.a.txt#", changes.New{IsKept: true, Empty: true})
		p.whole(lock.N, lock.Next, "lock")
		p.opens(begin("docs/opened", changes.New{Fetch: true}).N)
		gone := p.save("docs/gone", "gone", nil)
		time.Sleep(10 * time.Minute)
		if err := p.steps.Trash(t.Context(), theVolume, changes.Thing{At: at(there, "docs/gone"), Change: gone}); err != nil {
			t.Fatal(err)
		}
		p.wantList("before", "kept docs/.~lock.a.txt#", "open docs/opened", "deleted docs/gone")
		tr := p.finish(p.create("", at(here, ""), at(there, "docs")).ID)
		if tr.Files.Done != 1 {
			t.Errorf("copied %+v", tr.Files)
		}

		change := p.save("docs/sub/b.txt", "mine", nil)
		time.Sleep(10 * time.Minute)
		var id string
		p.do(func(tx *sql.Tx) error { c, err := changes.Get(tx, change); id = c.ID; return err })
		// Nobody has asked the server whether it ignores case.
		for _, path := range []string{"docs", "DOCS/Sub", "docs/sub/b.txt", "docs/sub/b.txt/in it"} {
			_, err := p.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, path))})
			var refused *wire.Error
			if !errors.As(err, &refused) || refused.Code != wire.CodeInUse || refused.Details == nil || !slices.Equal(refused.Details.Changes, []string{id}) {
				t.Errorf("a deletion of %q: %+v", path, err)
			}
		}
		if _, err := p.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, "docs/a.txt"), at(there, "docs/su"))}); err != nil {
			t.Errorf("a deletion beside it: %v", err)
		}
	})
}

// The server has the content already, so the copy that was sent has to go again, and just then the server goes away. That holds up nothing of
// what a program does with the file on this computer.
func TestStopWithTheRestOfACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "a.txt", "same")
		p.files.before("discard", func() error {
			p.files.set(func() { p.files.servers[there].down = errUnreachable })
			return errUnreachable
		})
		change := p.save("a.txt", "same", nil)
		p.opens(change)
		time.Sleep(time.Minute)
		p.wantList("sent", "open a.txt")
		p.save("a.txt", "newer", nil)
		p.do(func(tx *sql.Tx) error { // as a program that sets a time, or a person who gives it up
			if err := changes.SetTime(tx, change, time.Now()); err != nil {
				t.Errorf("nothing of it is being sent: %v", err)
			}
			return nil
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		w := p.thing("a.txt")
		w.Seen = nil // as if somebody had deleted the file at the server
		if err := p.steps.Trash(ctx, theVolume, w); err != nil || w.Change != change {
			t.Error(err)
		}
		p.files.set(func() { p.files.hook, p.files.servers[there].down = nil, nil })
		p.closes(change)
		p.settled()
		p.wantServer("afterwards", map[string]string{"a.txt": "same"})
		p.tidyAtLast(t)
	})
}

// Whether a folder is a link, only the server knows. Without its answer that is an error, and never a no.
func TestStepAsksForLinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/a.txt", "a")
		p.files.set(func() { p.files.servers[there].links = map[string]string{"photos": "docs"} })
		for path, want := range map[string]bool{"docs": false, "photos": true} {
			if got, err := p.steps.IsLink(t.Context(), at(there, path), "a.txt"); got != want || err != nil {
				t.Errorf("%s: %v, %v", path, got, err)
			}
		}
		_, err := p.steps.IsLink(t.Context(), at(there, "docs"), "gone")
		p.wantCode("something that is gone", err, wire.CodePathNotFound)
		p.files.before("is link", func() error { return errTimeout })
		if is, err := p.steps.IsLink(t.Context(), at(there, "photos"), "a.txt"); is || err == nil {
			t.Errorf("without an answer: %v, %v", is, err)
		}
	})
}

// People give a file another name in the window, delete it, or put another file in its place. The volumes hear where that was, and what is there now counts
// as no file of ours any more: it can look like the one that a program has saved. A file with a new name can look like one that somebody else has deleted.
func TestVolumesHearOfStepsOfPeople(t *testing.T) {
	for name, test := range map[string]struct {
		does    func(p *programs) wire.Transfer
		touched []string
		left    []string // of what the server has from us
	}{
		"another name": {func(p *programs) wire.Transfer {
			return p.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "docs/a")), Target: new(at(there, "docs")), Name: "c"})
		}, []string{"docs/a", "docs/c"}, []string{"docs/b", "more/a"}},
		"the folder": {func(p *programs) wire.Transfer {
			return p.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "docs")), Target: new(at(there, "")), Name: "new"})
		}, []string{"docs", "new"}, []string{"more/a"}},
		"a deletion": {func(p *programs) wire.Transfer { return p.remove(at(there, "docs/a")) }, []string{"docs/a"}, []string{"docs/b", "more/a"}},
		"another file": {func(p *programs) wire.Transfer {
			return p.create(wire.Replace, at(there, "docs"), at(here, "a"))
		}, []string{"docs/a"}, []string{"docs/b", "more/a"}},
		"a new one": {func(p *programs) wire.Transfer {
			return p.create(wire.Replace, at(there, "docs"), at(here, "new"))
		}, []string{"docs/new"}, []string{"docs/a", "docs/b", "more/a"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.files.servers[here].put("a", "from here")
				p.files.servers[here].put("new", "from here")
				for _, path := range []string{"docs/a", "docs/b", "more/a"} {
					p.files.servers[there].put(path, "theirs")
					p.save(path, "ours", p.base(path))
				}
				p.settled()
				ours := func() (all []string) {
					p.do(func(tx *sql.Tx) (err error) {
						all, err = list(tx, func(row scanner) (path string, err error) { return path, row.Scan(&path) }, "SELECT path FROM sent ORDER BY path")
						return err
					})
					return all
				}
				if got, want := ours(), []string{"docs/a", "docs/b", "more/a"}; !slices.Equal(got, want) {
					t.Fatalf("of us the server has %q, want %q", got, want)
				}
				p.mu.Lock()
				p.news = nil
				p.mu.Unlock()
				before := time.Now()
				if tr := p.finish(test.does(p).ID); tr.Files.Done != 1 {
					t.Fatalf("got %+v", tr)
				}
				synctest.Wait()
				p.mu.Lock()
				defer p.mu.Unlock()
				var touched []string
				for _, is := range p.news {
					if len(is.Gone) > 0 || len(is.Came) > 0 || len(is.Changes) > 0 || len(is.Touched) > 0 && (is.When.Before(before) || is.IsNew != (name == "a new one")) {
						t.Errorf("the volumes hear %+v", is)
					}
					for _, at := range is.Touched {
						touched = append(touched, at.Path)
					}
				}
				if !slices.Equal(touched, test.touched) {
					t.Errorf("the volumes hear of %q, want %q", touched, test.touched)
				}
				if got := ours(); !slices.Equal(got, test.left) {
					t.Errorf("of us the server has %q, want %q", got, test.left)
				}
			})
		})
	}
}
