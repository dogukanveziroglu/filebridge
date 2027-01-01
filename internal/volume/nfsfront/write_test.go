package nfsfront

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// saving is a volume in which programs of a Mac write, with everything that is there but macOS itself.
type saving struct {
	*testing.T
	*client
	to     *reach
	server *testssh.Server
	root   string // the folder of the server, on this computer
	h      *handler
}

func newSaving(t *testing.T, config testssh.Config, files map[string]string) *saving {
	t.Helper()
	config.Dir = t.TempDir()
	s := &saving{T: t, root: config.Dir}
	for name, text := range files {
		s.put(name, text, time.Now().Add(-time.Hour))
	}
	s.to = overSFTP(t, config)
	s.server = s.to.server
	s.mount(s.to.writes(t, ""))
	return s
}

// mount puts a client before a view, as a mount does.
func (s *saving) mount(v volume.Writable) {
	h, path := NewHandler(v, volume.Mount{Volume: "v_test", Name: "NAS"})
	s.h = h.(*handler)
	s.h.deafens()
	theirs := &theirPrograms{c: func() *client { return s.client }, told: map[*func(int, bool)]bool{}}
	s.h.programs, s.h.deafens = theirs, theirs.hears(s.h.hasEnded)
	top, err := s.h.Mount(s.Context(), ours, path)
	if err != nil {
		s.Fatal(err)
	}
	s.client = newClient(s.h, top)
	s.client.size, s.client.programs = 4096, theirs
	s.Cleanup(func() { s.h.Close() })
}

// put is what somebody else does at the server.
func (s *saving) put(name, text string, at time.Time) {
	s.Helper()
	full := filepath.Join(s.root, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o700), os.WriteFile(full, []byte(text), 0o600), os.Chtimes(full, at, at)); err != nil {
		s.Fatal(err)
	}
}

// has returns the files of a folder on this computer with their content, and "" for a folder. The trash of filebridge does not count.
func filesIn(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(root, func(at string, d fs.DirEntry, err error) error {
		if err != nil || at == root {
			return err
		}
		name, _ := filepath.Rel(root, at)
		if d.IsDir() && names.IsTrash(d.Name()) {
			return fs.SkipDir
		}
		if d.IsDir() {
			all[name+"/"] = ""
			return nil
		}
		text, err := os.ReadFile(at)
		all[name] = string(text)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func (s *saving) wantServer(want map[string]string) {
	s.Helper()
	if left := s.to.sent(s.T); len(left) > 0 {
		s.Errorf("not sent: %+v", left)
	}
	if got := filesIn(s.T, s.root); !maps.Equal(got, want) {
		s.Errorf("the server has %.300q, want %.300q", got, want)
	}
}

// saves writes a file as a shell does it.
func (s *saving) saves(name, text string) {
	s.Helper()
	f := s.opens(1, name, "wct")
	s.must(f.write([]byte(text)))
	s.must(f.close())
}

func (s *saving) opens(pid int, name, how string) *opened {
	s.Helper()
	f, err := s.openFor(pid, name, how)
	if err != nil {
		s.Fatalf("open %s: %v", name, err)
	}
	return f
}

func (s *saving) must(err error) {
	s.Helper()
	if err != nil {
		s.Error(err)
	}
}

func (s *saving) wants(name, want string) {
	s.Helper()
	f := s.opens(2, name, "r")
	got, err := f.read(len(want)+100, 0)
	if err != nil || got != want {
		s.Errorf("%s has %.80q, %v; want %.80q", name, got, err, want)
	}
	s.must(f.close())
}

func (s *saving) wantError(what string, err, want error) {
	s.Helper()
	if err != want {
		s.Errorf("%s: got %v, want %v", what, err, want)
	}
}

// isFree waits until nobody in a volume holds the name of a file any more, so that an editor of filebridge can send its next save. NFS has no close: the front
// keeps a reader for a while after the last program has gone.
func (s *saving) isFree(name string) {
	s.Helper()
	at := wire.Location{Connection: s.to.id, Path: name}
	for end := time.Now().Add(hereFor + 5*time.Second); ; time.Sleep(20 * time.Millisecond) {
		var c changes.Change
		var isHeld bool
		if err := servers.db.Read(s.Context(), func(tx *sql.Tx) (err error) {
			c, isHeld, err = changes.At(tx, at)
			return err
		}); err != nil {
			s.Fatal(err)
		}
		if !isHeld {
			return
		}
		if time.Now().After(end) {
			s.Fatalf("%s is still in use: %+v", name, c)
		}
	}
}

// forgets lets the client forget all that it has read, as macOS does when something else needs the memory.
func (s *saving) forgets() {
	now := newClient(s.h, s.h.root.id)
	now.size, now.programs = s.client.size, s.client.programs
	s.client = now
}

// A program reads a file, and another one saves it. Nobody has it open any more, and so its name is free once it was sent.
func TestNameIsFreeAfterASave(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"plan.txt": "by the edit"})
	s.wants("plan.txt", "by the edit")
	s.saves("plan.txt", "by a program in the folder")
	s.wantServer(map[string]string{"plan.txt": "by a program in the folder"})
	s.isFree("plan.txt")
	s.wants("plan.txt", "by a program in the folder")
}

// The reader that is left can be that of another folder of the same server, in which nobody has written.
func TestNameIsFreeAfterASaveInAnotherFolder(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"plan.txt": "by the edit"})
	other := &saving{T: t, root: s.root, to: s.to, server: s.server}
	other.mount(s.to.writesBeside(t, nil, ""))
	other.wants("plan.txt", "by the edit")
	s.saves("plan.txt", "by a program in the folder")
	s.wantServer(map[string]string{"plan.txt": "by a program in the folder"})
	s.isFree("plan.txt")
	other.wants("plan.txt", "by a program in the folder")
}

// The same if a program reads the new version while that is on its way to the server. It can take its time between two parts of it.
func TestNameIsFreeAfterAReadOfWhatIsSent(t *testing.T) {
	t.Parallel()
	hasCome, goes := make(chan struct{}, 100), make(chan struct{})
	s := newSaving(t, testssh.Config{Links: testssh.Honest, OnWrite: func(string, int64, []byte) error {
		hasCome <- struct{}{}
		<-goes
		return nil
	}}, map[string]string{"plan.txt": "by the edit"})
	text := strings.Repeat("by a program in the folder\n", 2000)
	s.saves("plan.txt", text)
	<-hasCome // so for the front, no program has the file open any more
	s.forgets()
	f := s.opens(2, "plan.txt", "r")
	begin, err := f.read(len(text)/2, 0)
	if s.must(err); s.atServer("plan.txt") != "by the edit" {
		t.Fatal("the server has the new version already")
	}
	close(goes)
	s.wantServer(map[string]string{"plan.txt": text})
	s.isFree("plan.txt")
	rest, err := f.read(len(text), uint64(len(begin)))
	if s.must(err); begin+rest != text {
		t.Errorf("the program has %d and %d bytes of %d", len(begin), len(rest), len(text))
	}
	s.must(f.close())
}

func TestSave(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"old": "of the server\n", "docs/a": "a\n"})
	long := strings.Repeat("0123456789", 5000)
	s.saves("new", "new\n")
	s.wants("new", "new\n")
	s.saves("long", long)
	s.wants("long", long)
	f := s.opens(1, "old", "a")
	s.must(f.write([]byte("one more line\n")))
	s.must(f.close())
	s.wants("old", "of the server\none more line\n")
	s.must(s.mkdir("made"))
	s.must(s.rename("new", "made/other"))
	s.wants("made/other", "new\n")
	s.saves("made/over", "over\n")
	s.must(s.rename("made/over", "docs/a"))
	s.wants("docs/a", "over\n")
	at := time.Unix(1_500_000_000, 0)
	s.must(s.setsTime("long", at))
	s.saves("gone", "gone")
	s.must(s.remove("gone"))
	_, err := s.openFor(1, "gone", "r")
	s.wantError("a file that is gone", err, nfs3.ErrNoEnt)
	all, err := s.lists("")
	if want := []string{"docs/", "docs/a 5 now", "long 50000 1500000000", "made/", "made/other 4 now", "old 28 now"}; err != nil || !slices.Equal(all, want) {
		t.Errorf("a list has %q, %v", all, err)
	}
	s.wantServer(map[string]string{"docs/": "", "docs/a": "over\n", "long": long, "made/": "", "made/other": "new\n", "old": "of the server\none more line\n"})
	if info, err := os.Stat(filepath.Join(s.root, "long")); err != nil || !info.ModTime().Equal(at) {
		t.Errorf("the server has another time: %v, %v", info, err)
	}
	s.must(s.remove("made/other"))
	s.must(s.rmdir("made"))
	s.must(s.truncate("long", 5))
	s.wantServer(map[string]string{"docs/": "", "docs/a": "over\n", "long": "01234", "old": "of the server\none more line\n"})
}

// changesOf returns what waits for a volume, by the state and the path.
func (s *saving) list() (all []string) {
	s.Helper()
	for _, c := range s.to.unsent(s.T) {
		all = append(all, string(c.State)+" "+c.At.Path)
	}
	return all
}

// atServer is what the server has under a name, or "nothing".
func (s *saving) atServer(name string) string {
	s.Helper()
	text, err := os.ReadFile(filepath.Join(s.root, name))
	if errors.Is(err, fs.ErrNotExist) {
		return "nothing"
	} else if err != nil {
		s.Fatal(err)
	}
	return string(text)
}

// stays waits for a while in which the server has to keep what it has.
func (s *saving) stays(name, want string) {
	s.Helper()
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if got := s.atServer(name); got != want {
			s.Fatalf("the server has %.100q in %s, and %v waits", got, name, s.list())
		}
	}
}

// A program opens a file, empties it and thinks. Then it writes a half, syncs it, and thinks again. The client sends nothing when it opens and closes a file, and
// a sync looks like a close.
func TestSaveOfAProgramThatThinks(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	f := s.opens(1, "file", "wct")
	s.stays("file", "the good one")
	s.must(f.write([]byte("one half")))
	s.must(f.sync())
	s.stays("file", "the good one")
	s.must(f.write([]byte(" and the other")))
	s.must(f.close())
	s.wantServer(map[string]string{"file": "one half and the other"})
}

// If a program is killed while it writes, what there is of the file is in the list, and the good one stays. What was only added to a file is no half of it. And
// when one is killed that has never written here, as macOS does it with its helpers, that says nothing.
func TestSaveOfAKilledProgram(t *testing.T) {
	t.Parallel()
	for name, wait := range map[string]time.Duration{"after a while": time.Second, "at once": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one", "log": "one\n", "closed": "old"})
			if wait == 0 { // it was seen with another file, and that is how the front knows it
				s.isSeen(7)
			}
			f, l, c := s.opens(7, "file", "wct"), s.opens(7, "log", "a"), s.opens(7, "closed", "wct")
			s.must(f.write([]byte("half")))
			s.must(l.write([]byte("two\n")))
			s.must(c.write([]byte("new")))
			s.must(c.close())
			time.Sleep(wait)
			s.kill(7, f, l)
			left := s.to.sent(t)
			if wait == 0 { // nobody has seen what the program had open, so it can also have been this one
				left = slices.DeleteFunc(left, func(c changes.Change) bool { return c.At.Path == "closed" })
			} else if got := s.atServer("closed"); got != "new" {
				t.Errorf("what was closed before is %q", got)
			}
			if len(left) != 1 || left[0].At.Path != "file" || left[0].State != wire.ChangeInterrupted {
				t.Errorf("in the list are %+v", left)
			}
			s.saves("whole", "whole")
			s.programs.ended(4711, true)
			s.to.sent(t)
			if got := s.atServer("whole"); got != "whole" {
				t.Errorf("after the end of another program, the server has %q", got)
			}
			s.wants("file", "the good one")
			if s.atServer("file") != "the good one" || s.atServer("log") != "one\ntwo\n" {
				t.Errorf("the server has %q", filesIn(t, s.root))
			}
			s.saves("file", "the next one") // as if nothing had been there
			s.wants("file", "the next one")
		})
	}
}

// The same on a computer that stands still for a moment just then: the files of the program are closed, the front looks who has them, and only after that it hears that
// the program was killed. It has seen the program with another file before, so it can know that somebody has just ended who writes here. If it hears nothing for too
// long, nobody knows whether the file is whole.
func TestSaveOfAKilledProgramThatIsToldLate(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		wait     time.Duration
		isKilled bool
		want     string
	}{
		"killed":                         {quietFor + time.Second, true, "the good one"}, // it looks some times
		"ended well":                     {quietFor + time.Second, false, "half"},
		"killed, and much later":         {endsFor + 2*time.Second, true, "the good one"},
		"ended well, and it is too late": {endsFor + 2*time.Second, false, "the good one"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
			s.isSeen(7)
			f := s.opens(7, "file", "wct")
			s.must(f.write([]byte("half")))
			s.must(f.sync())
			s.programs.leaves(7)
			s.must(f.close())
			time.Sleep(test.wait)
			s.programs.ended(7, test.isKilled)
			left := s.to.sent(t)
			if s.atServer("file") != test.want || (len(left) == 1) != (test.want != "half") {
				t.Errorf("the server has %q, and in the list are %+v", s.atServer("file"), left)
			}
			s.saves("file", "whole") // it has nothing to do with the next one
			if s.to.sent(t); s.atServer("file") != "whole" {
				t.Errorf("after that, the server has %q, and %q waits", s.atServer("file"), s.list())
			}
		})
	}
}

// A program ends, and the kernel closes its files. That takes long if the disk or the computer has much to do. As long as it goes on, the end is not told, and that says
// nothing about how the program ends.
func TestSaveOfAProgramThatEndsSlowly(t *testing.T) {
	t.Parallel()
	for name, isKilled := range map[string]bool{"well": false, "killed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
			s.isSeen(7)
			f := s.opens(7, "file", "wct")
			s.must(f.write([]byte("all of it")))
			s.must(f.sync())
			s.programs.mu.Lock()
			s.programs.closing = map[int]bool{7: true}
			s.programs.mu.Unlock()
			s.programs.leaves(7)
			s.stays("file", "the good one") // which is less than endsFor
			s.must(f.close())
			s.stays("file", "the good one")
			s.programs.ended(7, isKilled)
			left := s.to.sent(t)
			if want := map[bool]string{false: "all of it", true: "the good one"}[isKilled]; s.atServer("file") != want || len(left) == 1 != isKilled {
				t.Errorf("the server has %q, want %q, and in the list are %+v", s.atServer("file"), want, left)
			}
		})
	}
}

// A shell starts programs that end at once. Such a one can have begun after the front has asked to hear of the end of all, and end before the next time. Nobody will tell
// then how it has ended, and its file is not half because of that.
func TestSaveOfAProgramThatNobodyHasMet(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	ended := make(chan struct{})
	s.programs.looks = sync.OnceFunc(func() { // the first look, which comes only after the first write, has found it
		s.programs.leaves(7)
		close(ended)
	})
	f := s.opens(7, "file", "w")
	s.must(f.write([]byte("all of it 12")))
	s.must(f.sync())
	<-ended
	s.must(f.close())
	if left := s.to.sent(t); s.atServer("file") != "all of it 12" || len(left) > 0 {
		t.Errorf("the server has %q, and in the list are %+v", s.atServer("file"), left)
	}
}

// isSeen lets a program save a file, until the front has seen it with that and nobody writes here any more.
func (s *saving) isSeen(pid int) {
	s.Helper()
	f := s.opens(pid, "first", "wct")
	until := func(what string, is func() bool) {
		s.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			s.h.mu.Lock()
			ok := is()
			s.h.mu.Unlock()
			if ok {
				return
			} else if time.Now().After(end) {
				s.Fatalf("the front never sees that the program has %s the file", what)
			}
		}
	}
	until("opened", func() bool { return s.h.seen[pid] })
	s.must(f.close())
	until("closed", func() bool { return len(s.h.pens) == 0 })
}

// A program was killed that has perhaps written a file, and nobody has seen it with that. What comes then does not make the half a whole one: somebody else begins with
// another file before the news is there, or the system still brings something of what the program has written.
func TestSaveOfAKilledProgramAndWhatComesThen(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ before, after func(s *saving, f *opened) }{
		"another file": {before: func(s *saving, _ *opened) { s.opens(8, "another", "wct") }},
		"the rest": {after: func(s *saving, f *opened) {
			if _, err := s.h.Write(s.Context(), f.v.fh, 4, []byte(" and more"), nfs3.Unstable); err != nil {
				s.Error(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
			s.isSeen(7)
			f := s.opens(7, "file", "wct")
			s.must(f.write([]byte("half")))
			s.programs.leaves(7)
			s.must(f.close())
			if test.before != nil {
				test.before(s, f)
			}
			s.programs.ended(7, true)
			if test.after != nil {
				test.after(s, f)
			}
			s.stays("file", "the good one")
			if left := s.list(); !slices.Contains(left, "interrupted file") {
				t.Errorf("in the list are %q", left)
			}
		})
	}
}

// A look finds a program with a file, and before it is over, that has ended and the system has told how. So nobody has to wait for that any more, and neither this file
// nor those of others are in doubt, unless it was killed.
func TestSaveOfAProgramThatEndsDuringALook(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		isKilled bool
		want     string
	}{"killed": {true, "the good one"}, "ended well": {false, "whole"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one", "other": "old"})
			f := s.opens(7, "file", "wct")
			s.must(f.write([]byte("whole")))
			var once sync.Once
			found := make(chan struct{})
			s.mu.Lock()
			s.programs.looks = func() {
				once.Do(func() {
					s.programs.leaves(7)
					s.must(f.close())
					s.programs.ended(7, test.isKilled)
					close(found)
				})
			}
			s.mu.Unlock()
			<-found
			began := time.Now()
			s.saves("other", "new")
			left := s.to.sent(t)
			if got := s.atServer("other"); got != "new" || time.Since(began) > endsFor {
				t.Errorf("after %v, the server has %q in the other file", time.Since(began), got)
			}
			if got := s.atServer("file"); got != test.want || len(left) > 0 != test.isKilled {
				t.Errorf("the server has %q, and in the list are %+v", got, left)
			}
		})
	}
}

// The system tells how a program ends only if somebody has met it before. So the front does that before it looks who writes.
func TestWhoeverWritesIsMet(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	met := func() int {
		s.programs.mu.Lock()
		defer s.programs.mu.Unlock()
		return s.programs.met
	}
	f, g, before := s.opens(1, "file", "w"), s.opens(2, "file", "w"), met()
	s.must(f.write([]byte("THE")))
	s.must(f.sync())
	// Once at the first write, for the program that waits for its answer, and once more before the look that finds the second one.
	for end := time.Now().Add(20 * time.Second); met() < before+2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nobody meets the second program")
		}
	}
	s.must(g.close())
	s.must(f.close())
	s.wantServer(map[string]string{"file": "THE good one"})
}

// lateView is a core that has made a file, and the answer comes later.
type lateView struct {
	volume.Writable
	made, goesOn, ended chan struct{}
}

func (v *lateView) Create(ctx context.Context, folder volume.Node, name string, how volume.Access, by volume.Program) (volume.File, error) {
	file, err := v.Writable.Create(ctx, folder, name, how, by)
	close(v.made)
	<-v.goesOn
	return &lateFile{file, v}, err
}

type lateFile struct {
	volume.File
	v *lateView
}

func (f *lateFile) Abandon(isGone func() bool) {
	f.File.Abandon(isGone)
	close(f.v.ended)
}

// The folder has gone while the core makes a file, because somebody has unmounted it with force, or the engine has stood still. Nobody is there any more who would
// close the file, and it would be open for ever in the list (found with real programs on a Mac).
func TestCreateThatEndsAfterTheMount(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, nil)
	v := &lateView{s.h.writes, make(chan struct{}), make(chan struct{}), make(chan struct{})}
	s.h.writes = v
	go s.h.Create(t.Context(), ours, s.h.root.handle, "new", nfs3.Create{})
	<-v.made
	s.h.Close()
	close(v.goesOn)
	select {
	case <-v.ended:
	case <-time.After(20 * time.Second):
		t.Error("nobody ends the file")
	}
}

// A program has saved a file, and right after that another one empties it and is killed. What the first one has saved is there.
func TestSaveBeforeAKilledProgram(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the old one"})
	for i, wait := range []time.Duration{0, 20 * time.Millisecond, 200 * time.Millisecond, time.Second} {
		text := fmt.Sprint("the good one ", i)
		s.saves("file", text)
		time.Sleep(wait)
		f := s.opens(7+i, "file", "wct")
		s.must(f.write([]byte("half")))
		s.must(f.sync())
		time.Sleep(200 * time.Millisecond) // until somebody has seen it with the file
		s.kill(7+i, f)
		if left := s.to.sent(t); len(left) != i+1 || s.atServer("file") != text {
			t.Fatalf("the server has %q, and in the list are %+v", s.atServer("file"), left)
		}
		s.wants("file", text)
	}
	f := s.opens(1, "file", "w") // one that empties what it has written itself has not saved that
	s.must(f.write([]byte("first")))
	s.must(f.sync())
	s.must(s.truncate("file", 0))
	s.must(f.write([]byte("second")))
	s.must(f.sync())
	time.Sleep(200 * time.Millisecond)
	s.kill(1, f)
	if left := s.to.sent(t); len(left) != 5 || s.atServer("file") != "the good one 3" {
		t.Errorf("the server has %q, and in the list are %+v", s.atServer("file"), left)
	}
}

// The same when the engine ends in place of the program, and nobody can say for a while who has the file open: another mount of this Mac does not answer.
func TestSaveBeforeAnEndWhenNobodyKnows(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the old one"})
	s.programs.isUnsure = true
	s.saves("file", "the good one")
	time.AfterFunc(500*time.Millisecond, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.programs.isUnsure = false
	})
	f := s.opens(7, "file", "wct")
	s.must(f.write([]byte("half")))
	s.must(f.sync())
	s.h.settles()
	s.h.Close()
	if left := s.to.sent(t); len(left) != 1 || s.atServer("file") != "the good one" {
		t.Errorf("the server has %q, and in the list are %+v", s.atServer("file"), left)
	}
}

// guardThatTakes is the guard as the front sees it: at some moment it answers in place of the engine.
type guardThatTakes struct{ is atomic.Bool }

func (*guardThatTakes) writes(map[nfs3.Handle][]writer) {}
func (*guardThatTakes) opens(nfs3.Handle, nfs3.Attr)    {}
func (*guardThatTakes) closes(nfs3.Handle)              {}
func (g *guardThatTakes) isTaken() bool                 { return g.is.Load() }

// The engine has stood still, and goes on when the guard has taken over. What a program had asked for by then was an error for it, so it must not happen any more: it
// had saved a file, had heard that all was well, and was about to empty it for the next version. The good one has to stay (found with real programs on a Mac).
func TestSaveBeforeTheGuardTakesOver(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the old one", "other": "one", "folder/a": "a"})
	g := &guardThatTakes{}
	s.h.isWatched(g)
	s.h.isMounted(func() bool { return !g.isTaken() })
	good := "the good one of " + t.Name()
	s.programs.isUnsure = true
	s.saves("file", good)
	time.AfterFunc(500*time.Millisecond, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		g.is.Store(true)
		s.programs.isUnsure = false
	})
	if err := s.truncate("file", 0); err == nil {
		t.Error("the front has emptied a file after the guard has refused that")
	}
	for what, do := range map[string]func() error{
		"a deletion":       func() error { return s.remove("other") },
		"a rename":         func() error { return s.rename("other", "new") },
		"a new folder":     func() error { return s.mkdir("new folder") },
		"to cut a file":    func() error { return s.truncate("other", 1) },
		"to empty another": func() error { return s.truncate("folder/a", 0) },
	} {
		if err := do(); err == nil {
			t.Errorf("%s works after the guard has taken over", what)
		}
	}
	s.h.Close()
	if left := s.to.sent(t); len(left) != 1 || left[0].At.Path != "file" {
		t.Errorf("in the list are %+v", left)
	}
	if got := filesIn(t, s.root); !maps.Equal(got, map[string]string{"file": "the old one", "other": "one", "folder/": "", "folder/a": "a"}) {
		t.Errorf("the server has %q", got)
	}
	if !slices.Contains(slices.Collect(maps.Values(filesIn(t, filepath.Join(servers.home, "spool")))), good) {
		t.Error("what the program has saved is not in the list")
	}
}

// The same if the queue is just at work with the file, so the front tries again and again to empty it, and the engine stands still in between.
func TestGuardTakesOverBetweenTwoTries(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	g := &guardThatTakes{}
	s.h.isWatched(g)
	tries := new(atomic.Int32)
	s.h.writes = &gated{Writable: s.h.writes, before: func(what string) error {
		if what == "cut" && tries.Add(1) == 1 {
			g.is.Store(true)
			return wire.Errorf(wire.CodeInUse, "the file is just being sent")
		}
		return nil
	}}
	if err := s.truncate("file", 0); err == nil || tries.Load() != 1 {
		t.Errorf("after %d tries: %v", tries.Load(), err)
	}
}

// A program opens a file and empties it with that. The client sends what it writes only at its close, and for the system nobody has the file open any more by then.
// If that takes long, or the engine ends just then, an empty file must not take the place of the good one.
func TestSaveOfAnEmptiedFile(t *testing.T) {
	t.Parallel()
	for name, then := range map[string]struct {
		does func(s *saving)
		want string // at the server
		left int    // in the list
	}{
		"the engine ends":          {func(s *saving) { s.h.settles() }, "the good one", 1},
		"the rest comes later":     {func(s *saving) { s.stays("file", "the good one"); s.saves("file", "new"); s.h.settles() }, "new", 0},
		"nobody has more to write": {func(s *saving) { s.wantServer(map[string]string{"file": ""}) }, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the old one"})
			s.saves("file", "the good one")
			s.wantServer(map[string]string{"file": "the good one"})
			s.must(s.truncate("file", 0))
			then.does(s)
			s.h.Close()
			if left := s.to.sent(t); len(left) != then.left || s.atServer("file") != then.want {
				t.Errorf("the server has %q, and in the list are %+v", s.atServer("file"), left)
			}
		})
	}
}

// A write has no answer in time, and the client tells its program an error and does not send it again. What the file has by then lacks a part.
func TestSaveWithoutAWriteThatWasGivenUp(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	f := s.opens(1, "file", "wct")
	s.must(f.write([]byte("the first part")))
	s.must(f.sync())
	var p *pen
	s.h.mu.Lock()
	for p = range s.h.pens {
	}
	s.h.mu.Unlock()
	p.turn <- struct{}{} // another call takes for ever
	heard := make(chan error, 1)
	go func() {
		_, err := s.h.Write(t.Context(), f.v.fh, 14, []byte("the second"), nfs3.Unstable)
		heard <- err
	}()
	time.Sleep(100 * time.Millisecond)
	s.h.refuses()
	if err := <-heard; err != nfs3.ErrIO {
		t.Fatalf("the program hears %v", err)
	}
	<-p.turn
	s.h.goesOn()
	_ = f.close()
	s.stays("file", "the good one")
	if left := s.to.sent(t); len(left) != 1 || left[0].State != wire.ChangeInterrupted || inSpool(t, left[0].Whole) != "the first part" {
		t.Errorf("in the list are %+v", left)
	}
}

// slowToOpen is a volume whose server needs a while for the content of a file that a program changes.
type slowToOpen struct {
	volume.Writable
	comes chan struct{} // closed when it is there
}

func (s slowToOpen) OpenFor(ctx context.Context, file volume.Node, how volume.Access, by volume.Program) (volume.File, error) {
	if how.Write {
		<-s.comes
	}
	return s.Writable.OpenFor(ctx, file, how, by)
}

// A program changes parts of a large file, and a slow server needs longer for its content than the client waits. So the program hears an error for the first part.
// The content comes a moment later, and the client sends the other parts. The file at the server must not get only these.
func TestSaveWithoutAWriteThatWasGivenUpAtTheOpen(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	slow := slowToOpen{s.h.writes, make(chan struct{})}
	s.h.writes = slow
	f := s.opens(1, "file", "w")
	heard := make(chan error, 1)
	go func() {
		_, err := s.h.Write(t.Context(), f.v.fh, 0, []byte("THE"), nfs3.Unstable)
		heard <- err
	}()
	time.Sleep(100 * time.Millisecond)
	s.h.refuses() // as after 44 seconds
	if err := <-heard; err != nfs3.ErrIO {
		t.Fatalf("the program hears %v", err)
	}
	s.h.goesOn()
	at := time.Unix(1_500_000_000, 0)
	if _, err := s.h.SetAttr(t.Context(), ours, f.v.fh, nfs3.SetAttr{MTime: &at}, nil); err != nfs3.ErrIO { // before that, the client forgets the error of the write
		t.Errorf("a time after that: %v", err)
	}
	close(slow.comes)
	if _, err := s.h.Write(t.Context(), f.v.fh, 9, []byte("ONE"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("the other part: %v", err)
	}
	_ = f.close()
	s.stays("file", "the good one")
	if left := s.to.unsent(t); len(left) != 0 {
		t.Errorf("in the list are %+v", left)
	}
	f = s.opens(2, "file", "w") // the next try works, because the content is here by now
	s.must(f.write([]byte("THE")))
	s.must(f.close())
	s.wantServer(map[string]string{"file": "THE good one"})
}

// gated is a volume in which steps wait, or are an error, before the core hears of them, or in which they wait before anybody hears that it has done them.
type gated struct {
	volume.Writable
	before func(what string) error
	after  func(what string)
}

func (v *gated) begins(what string) error {
	if v.before == nil {
		return nil
	}
	return v.before(what)
}

func (v *gated) OpenFor(ctx context.Context, file volume.Node, how volume.Access, by volume.Program) (volume.File, error) {
	what := "read"
	if how.Size != nil {
		what = "cut"
	} else if how.Write {
		what = "write"
	}
	if err := v.begins(what); err != nil {
		return nil, err
	}
	if v.after != nil {
		defer v.after(what)
	}
	return v.Writable.OpenFor(ctx, file, how, by)
}

func (v *gated) Create(ctx context.Context, folder volume.Node, name string, how volume.Access, by volume.Program) (volume.File, error) {
	if err := v.begins("create"); err != nil {
		return nil, err
	}
	return v.Writable.Create(ctx, folder, name, how, by)
}

func (v *gated) Rename(ctx context.Context, from volume.Node, name string, to volume.Node, newName string, insists bool, by volume.Program) error {
	if err := v.begins("rename"); err != nil {
		return err
	}
	return v.Writable.Rename(ctx, from, name, to, newName, insists, by)
}

func (v *gated) SetMode(ctx context.Context, what volume.Node, bits fs.FileMode, by volume.Program) error {
	if err := v.begins("mode"); err != nil {
		return err
	}
	return v.Writable.SetMode(ctx, what, bits, by)
}

// givesUp makes a call for which nobody waits any more: its program hears an error, or was ended.
func (s *saving) givesUp(call func() error) {
	s.Helper()
	heard := make(chan error, 1)
	go func() { heard <- call() }()
	time.Sleep(200 * time.Millisecond)
	s.h.refuses() // as after 44 seconds
	if err := <-heard; err != nfs3.ErrIO {
		s.Fatalf("a call that was given up: %v", err)
	}
	s.h.goesOn()
}

// A program wants to empty or to cut a file, and hears an error because that takes too long, or is ended while it waits. What the core does then all the same must not
// take the place of the good one. Right after that, the client gives the file the size again that it knows: with zeros, if it was empty by then (found on a Mac). And
// somebody else can have opened the file just then.
func TestSaveAfterACutThatWasGivenUp(t *testing.T) {
	t.Parallel()
	const good = "the good one"
	for name, test := range map[string]struct {
		size     uint64
		isShared bool
		isKilled bool // so the call goes on here, and nobody waits for its answer
		isLate   bool // the client gives it the size again after the core has emptied it
	}{
		"empty": {}, "short": {size: 5}, "empty, and somebody else has it": {isShared: true}, "short, and somebody else has it": {size: 5, isShared: true},
		"empty, of a killed program": {isKilled: true}, "short, of a killed program": {size: 5, isKilled: true},
		"empty, and then the size": {isLate: true}, "short, and then the size": {size: 5, isLate: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": good})
			opens := map[string]chan struct{}{"write": make(chan struct{}), "cut": make(chan struct{}), "read": make(chan struct{})}
			close(opens["read"])
			s.h.writes = &gated{Writable: s.h.writes, after: func(what string) { <-opens[what] }}
			is, err := s.h.Lookup(t.Context(), s.h.root.handle, "file")
			s.must(err)
			cuts := func(size uint64) error {
				_, err := s.h.SetAttr(t.Context(), ours, is.Handle, nfs3.SetAttr{Size: &size}, nil)
				return err
			}
			if test.isShared {
				s.givesUp(func() error {
					_, err := s.h.Write(t.Context(), is.Handle, 0, []byte("THE"), nfs3.Unstable)
					return err
				})
			}
			if test.isKilled {
				go cuts(test.size)
				time.Sleep(200 * time.Millisecond)
			} else {
				s.givesUp(func() error {
					if test.isShared {
						time.AfterFunc(100*time.Millisecond, func() { close(opens["write"]) })
					}
					return cuts(test.size)
				})
			}
			if !test.isLate {
				go cuts(uint64(len(good)))
				time.Sleep(200 * time.Millisecond)
			}
			close(opens["cut"])
			if test.isLate {
				time.Sleep(200 * time.Millisecond)
				_ = cuts(uint64(len(good)))
			}
			s.stays("file", good)
			if left := s.to.sent(t); len(left) != 1 || left[0].State != wire.ChangeInterrupted {
				t.Errorf("in the list are %+v", left)
			}
			s.wants("file", good)
			if !test.isShared {
				close(opens["write"])
			}
			s.saves("file", "new")
			if s.to.sent(t); s.atServer("file") != "new" {
				t.Errorf("the server has %q, and %q waits", s.atServer("file"), s.list())
			}
		})
	}
}

// An editor writes beside the file and gives that its name. The server needs too long, so the person hears an error, or ends the program. The rename happens all the
// same. The next time, the same rename is about another content, and what has come of the first one is no answer to it.
func TestSaveOnceMoreAfterARenameThatWasGivenUp(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"letter": "old"})
	s.saves("new", "first")
	s.wantServer(map[string]string{"letter": "old", "new": "first"})
	goesOn := make(chan struct{})
	s.h.writes = &gated{Writable: s.h.writes, before: func(what string) error {
		if what == "rename" {
			<-goesOn
		}
		return nil
	}}
	top := s.h.root.id
	s.givesUp(func() error { _, _, err := s.h.Rename(t.Context(), top, "new", top, "letter"); return err })
	close(goesOn)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) { // until programs see it too
		if _, err := s.openFor(1, "new", "r"); err == nfs3.ErrNoEnt {
			break
		} else if time.Now().After(end) {
			t.Fatalf("the rename does not happen: %v", err)
		}
	}
	s.saves("new", "second")
	time.Sleep(1100 * time.Millisecond) // until the client asks for the names once more
	s.must(s.rename("new", "letter"))
	s.wantServer(map[string]string{"letter": "second"})
}

// The same with the rights of a file. A person takes them away from others, gives them back, and takes them away again.
func TestSetRightsOnceMoreAfterACallThatWasGivenUp(t *testing.T) {
	t.Parallel()
	for _, isLate := range []bool{false, true} { // the answer is still on its way while the person goes on
		t.Run(fmt.Sprint("late: ", isLate), func(t *testing.T) { setsRightsOnceMore(t, isLate) })
	}
}

// lateRights is a core whose first answer about the rights of a file comes long after they have changed.
type lateRights struct {
	volume.Writable
	goesOn chan struct{}
	asked  atomic.Int32
}

func (v *lateRights) SetMode(ctx context.Context, what volume.Node, bits os.FileMode, by volume.Program) error {
	err := v.Writable.SetMode(ctx, what, bits, by)
	if v.asked.Add(1) == 1 {
		<-v.goesOn
	}
	return err
}

func setsRightsOnceMore(t *testing.T, isLate bool) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "text"})
	goesOn := make(chan struct{})
	if isLate {
		s.h.writes = &lateRights{Writable: s.h.writes, goesOn: goesOn}
	} else {
		s.h.writes = &gated{Writable: s.h.writes, before: func(string) error { <-goesOn; return nil }}
	}
	is, err := s.h.Lookup(t.Context(), s.h.root.handle, "file")
	s.must(err)
	sets := func(mode uint32) error {
		_, err := s.h.SetAttr(t.Context(), ours, is.Handle, nfs3.SetAttr{Mode: &mode}, nil)
		return err
	}
	wants := func(mode uint32) {
		t.Helper()
		var info fs.FileInfo
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if info, err = os.Stat(filepath.Join(s.root, "file")); err != nil || uint32(info.Mode().Perm()) == mode {
				s.must(err)
				return
			}
		}
		t.Errorf("the server has the mode %v; want %o", info.Mode(), mode)
	}
	s.givesUp(func() error { return sets(0o640) })
	if !isLate {
		close(goesOn)
	}
	wants(0o640)
	for _, mode := range []uint32{0o644, 0o640} {
		s.must(sets(mode))
		wants(mode)
		if isLate && mode == 0o644 {
			close(goesOn)
			time.Sleep(200 * time.Millisecond) // until it is here
		}
	}
}

// Two programs want to make a file that must be new, as a lock. Only one of them has it.
func TestMakeALockTwice(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, nil)
	goesOn := make(chan struct{})
	s.h.writes = &gated{Writable: s.h.writes, before: func(string) error { <-goesOn; return nil }}
	heard := make(chan error, 2)
	for i := range 2 {
		go func() {
			_, err := s.h.Create(t.Context(), ours, s.h.root.handle, "lock", nfs3.Create{Verifier: &nfs3.Verifier{byte(i)}})
			heard <- err
		}()
	}
	time.Sleep(200 * time.Millisecond)
	close(goesOn)
	if all := []error{<-heard, <-heard}; !slices.Contains(all, nil) || !slices.Contains(all, error(nfs3.ErrExist)) {
		t.Errorf("the two programs hear %v", all)
	}
}

// The disk takes no time for a file. After that, all that the program writes is an error, so what there is of the file is half of it.
func TestSaveAfterATimeThatWasRefused(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	f := s.opens(1, "file", "wct")
	s.must(f.write([]byte("one half")))
	s.must(f.sync())
	refuses(t, func(what, _ string) error {
		if what == "time" {
			return errors.New("the disk is broken")
		}
		return nil
	})
	s.wantError("a time", s.setsTime("file", time.Unix(1_500_000_000, 0)), nfs3.ErrIO)
	refuses(t, nil)
	s.must(f.write([]byte(" and the other")))
	s.wantError("a close", f.close(), nfs3.ErrIO)
	s.stays("file", "the good one")
	if left := s.to.sent(t); len(left) != 1 || left[0].State != wire.ChangeInterrupted || inSpool(t, left[0].Whole) != "one half" {
		t.Errorf("in the list are %+v", left)
	}
}

// slowToLook is a volume whose server needs longer for a look at a name than a program that goes through a folder waits for it.
type slowToLook struct {
	volume.Writable
	isSlow *atomic.Bool
}

func (s slowToLook) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	if s.isSlow.Load() {
		time.Sleep(2 * moment)
	}
	return s.Writable.Look(ctx, folder, name)
}

func (s slowToLook) List(ctx context.Context, folder volume.Node) ([]volume.Named, error) {
	if s.isSlow.Load() {
		time.Sleep(2 * moment)
	}
	return s.Writable.List(ctx, folder)
}

// A program lists a folder, saves a file in it, and gives another one a new time. The server is slow for a while, so what the last list says is all that there
// is about a name. It must not say how the file was before: with the old size, the end of the file is cut off for whoever reads it, and whoever adds something
// writes over it.
func TestSaveAndLookWhileTheServerIsSlow(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"docs/file": "short", "docs/other": "other"})
	slow := slowToLook{s.h.writes, new(atomic.Bool)}
	s.h.view = slow
	if all, err := s.lists("docs"); err != nil || len(all) != 2 {
		t.Fatalf("%q, %v", all, err)
	}
	s.mu.Lock()
	dir, err := s.at("docs")
	s.mu.Unlock()
	s.must(err)
	slow.isSlow.Store(true)
	long, at := "now it is longer", time.Unix(1_500_000_000, 0)
	s.saves("docs/file", long)
	s.must(s.setsTime("docs/other", at))
	if left := s.to.sent(t); len(left) > 0 {
		t.Fatalf("not sent: %+v", left)
	}
	time.Sleep(1100 * time.Millisecond) // until the client asks again
	s.wants("docs/file", long)
	if is, err := s.h.Lookup(t.Context(), dir.fh, "file"); err != nil || is.Attr.Size != uint64(len(long)) {
		t.Errorf("about a file with %d bytes a program hears %+v, %v", len(long), is.Attr, err)
	}
	if is, err := s.h.Lookup(t.Context(), dir.fh, "other"); err != nil || is.Attr.MTime.Unix() != at.Unix() {
		t.Errorf("about a file with another time a program hears %+v, %v", is.Attr, err)
	}
	time.Sleep(1100 * time.Millisecond) // until the client asks again
	f := s.opens(1, "docs/file", "a")
	s.must(f.write([]byte(" and longer")))
	s.must(f.close())
	s.wantServer(map[string]string{"docs/": "", "docs/file": long + " and longer", "docs/other": "other"})
}

// A folder goes at the server right after a program has read its list, and the client looks for each name of it. It leaves out one that is not there, and tells
// nobody. So a mirror would delete its copies of all of them.
func TestLooksInAFolderThatHasJustGone(t *testing.T) {
	t.Parallel()
	for i := range 12 { // the list that the front has can be older or newer than what the core knows
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"docs/a": "a", "docs/b": "b"})
			for range 2 {
				if all, err := s.lists("docs"); err != nil || len(all) != 2 {
					t.Fatalf("%q, %v", all, err)
				}
				time.Sleep(time.Duration(i) * 200 * time.Millisecond)
			}
			s.mu.Lock()
			dir, err := s.at("docs")
			s.mu.Unlock()
			s.must(err)
			if _, err := s.lists("docs"); err != nil {
				t.Fatal(err)
			}
			files := map[string]nfs3.Handle{}
			for _, name := range []string{"a", "b"} {
				is, err := s.h.Lookup(t.Context(), dir.fh, name)
				s.must(err)
				files[name] = is.Handle
			}
			s.must(os.Rename(filepath.Join(s.root, "docs"), filepath.Join(s.root, "elsewhere")))
			for end := time.Now().Add(openedFor - 250*time.Millisecond); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				for _, name := range []string{"a", "b"} {
					if _, err := s.h.Lookup(t.Context(), dir.fh, name); err == nfs3.ErrNoEnt {
						t.Fatalf("%s is not there", name)
					}
					if _, err := s.h.GetAttr(t.Context(), files[name]); err != nil { // what the client asks if it knows the name
						t.Fatalf("about %s: %v", name, err)
					}
				}
			}
		})
	}
}

// The same for the folders in it that nobody has opened for a while. If the names of all of them are left out, a mirror takes the whole folder for empty.
func TestFoldersInAFolderThatHasJustGone(t *testing.T) {
	t.Parallel()
	for i := range 12 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"docs/a/x": "x", "docs/b/x": "x"})
			is, err := s.h.Lookup(t.Context(), s.h.root.handle, "docs")
			if err != nil {
				t.Fatal(err)
			}
			docs := is.Handle
			folders := map[string]nfs3.Handle{}
			lists := func() {
				if _, _, err := s.h.Access(t.Context(), ours, docs, nfs3.AccessRead); err != nil {
					t.Fatal(err)
				}
				all, err := s.h.ReadDir(t.Context(), docs, 0, nfs3.Verifier{}, true, 100)
				if err != nil || len(all.Entries) != 2 {
					t.Fatalf("%+v, %v", all, err)
				}
				for _, e := range all.Entries {
					folders[e.Name] = e.Handle
				}
			}
			for range 2 {
				lists()
				time.Sleep(time.Duration(i) * 200 * time.Millisecond)
			}
			lists()
			s.must(os.Rename(filepath.Join(s.root, "docs"), filepath.Join(s.root, "elsewhere")))
			for end := time.Now().Add(openedFor - 250*time.Millisecond); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				for name, folder := range folders {
					if _, err := s.h.GetAttr(t.Context(), folder); err != nil {
						t.Fatalf("about %s: %v", name, err)
					}
				}
			}
			for name, folder := range folders { // and nobody can open it
				if may, _, err := s.h.Access(t.Context(), ours, folder, nfs3.AccessRead); err == nil && may&nfs3.AccessRead != 0 {
					t.Errorf("a program can open %s", name)
				}
			}
		})
	}
}

// A program closes a file that it has mapped into its memory, and writes on there.
func TestSaveThroughAMapping(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	f := s.opens(1, "file", "wct")
	s.must(f.write([]byte("half")))
	number := f.v.attr.FileID
	time.Sleep(time.Second)
	set := func(mapped map[int]uint64) {
		s.programs.mu.Lock()
		defer s.programs.mu.Unlock()
		s.programs.mapped = mapped
	}
	set(map[int]uint64{1: number})
	s.must(f.close())
	s.stays("file", "the good one")
	if _, err := s.h.Write(t.Context(), f.v.fh, 4, []byte(" and half"), nfs3.Unstable); err != nil {
		t.Error(err)
	}
	s.stays("file", "the good one")
	set(nil)
	s.wantServer(map[string]string{"file": "half and half"})
}

// As long as the system cannot say who has a file open, nothing is sent soon.
func TestSaveWhenNobodyKnowsTheWriters(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	s.programs.isUnsure = true
	s.saves("file", "new")
	s.stays("file", "the good one")
	s.mu.Lock()
	s.programs.isUnsure = false
	s.mu.Unlock()
	s.wantServer(map[string]string{"file": "new"})
}

// Another server on this Mac does not answer, so a look waits for that until its limit, and has not found out about everybody. When that server has gone, the next
// look is soon.
func TestSaveAfterALookThatTookLong(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	s.programs.isUnsure = true
	var hasGone time.Time
	s.programs.looks = func() {
		time.Sleep(looksLimit)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.programs.isUnsure, s.programs.looks, hasGone = false, nil, time.Now()
	}
	s.saves("file", "new")
	s.wantServer(map[string]string{"file": "new"})
	if took := time.Since(hasGone); took > looksMost+5*time.Second {
		t.Errorf("the file has waited for %v more", took)
	}
}

// The disk of this computer stands still while the client sends a file that its program has closed. The write waits for the disk, and the rest comes after it. So what
// is there by then is not all.
func TestSaveWhileTheDiskStandsStill(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	is, err := s.h.Lookup(t.Context(), s.h.root.handle, "file")
	if err != nil {
		t.Fatal(err)
	}
	goesOn, waits := make(chan struct{}), new(atomic.Int32)
	slowly(t, func(string) {
		if waits.Add(1) == 1 { // only the first one, or nothing could be sent anyway
			<-goesOn
		}
	})
	_, err = s.h.SetAttr(t.Context(), ours, is.Handle, nfs3.SetAttr{Size: new(uint64(0))}, nil)
	s.must(err)
	said := make(chan error, 1)
	go func() {
		_, err := s.h.Write(t.Context(), is.Handle, 0, []byte("one half"), nfs3.Unstable)
		said <- err
	}()
	s.stays("file", "the good one")
	close(goesOn)
	s.must(<-said)
	s.h.mu.Lock() // the client was told to ask again for the rest, and does so after four seconds
	s.h.told[question{writeCall, is.Handle, "8 14"}] = []time.Time{time.Now()}
	s.h.mu.Unlock()
	s.stays("file", "the good one")
	_, err = s.h.Write(t.Context(), is.Handle, 8, []byte(" and the other"), nfs3.Unstable)
	s.must(err)
	s.wantServer(map[string]string{"file": "one half and the other"})
}

// The disk needs longer for a write than the client waits, and then it is an error. The client tells nobody about the error of a COMMIT, so it has to send all of it
// once more, and hears it then.
func TestSaveOnADiskThatFailsLate(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	fails := new(atomic.Bool)
	refuses(t, func(what, _ string) error {
		if what == "sync" && fails.Load() {
			return errors.New("the disk is broken")
		}
		return nil
	})
	slowly(t, func(what string) {
		time.Sleep(safeIn + time.Second)
		fails.Store(true)
	})
	f := s.opens(1, "file", "wct")
	s.must(f.write([]byte("new")))
	s.wantError("a close", f.close(), nfs3.ErrIO)
	refuses(t, nil)
	slowly(t, nil)
	if left := s.to.sent(t); len(left) != 1 || left[0].State != wire.ChangeIncomplete || s.atServer("file") != "the good one" {
		t.Errorf("the server has %q, and in the list are %+v", s.atServer("file"), left)
	}
}

// The same, but the client asks only when nobody has the file open any more, and somebody else has perhaps begun with the next version. The disk has not said yet
// whether it has the one before.
func TestSaveOnADiskThatFailsAfterTheEnd(t *testing.T) {
	for _, isFollowed := range []bool{false, true} {
		t.Run(fmt.Sprint("followed=", isFollowed), func(t *testing.T) {
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
			is, err := s.h.Lookup(t.Context(), s.h.root.handle, "file")
			s.must(err)
			_, err = s.h.SetAttr(t.Context(), ours, is.Handle, nfs3.SetAttr{Size: new(uint64(0))}, nil)
			s.must(err)
			goesOn := make(chan struct{})
			slowly(t, func(string) { <-goesOn })
			w, err := s.h.Write(t.Context(), is.Handle, 0, []byte("new"), nfs3.Unstable)
			if err != nil || w.Committed != nfs3.Unstable {
				t.Fatalf("the write is %+v, %v", w, err)
			}
			for isThere := true; isThere; time.Sleep(10 * time.Millisecond) {
				s.h.mu.Lock()
				isThere = len(s.h.pens) > 0
				s.h.mu.Unlock()
			}
			refuses(t, func(what, _ string) error {
				if what == "sync" {
					return errors.New("the disk is broken")
				}
				return nil
			})
			if isFollowed {
				close(goesOn)
				if _, err = s.h.SetAttr(t.Context(), ours, is.Handle, nfs3.SetAttr{Size: new(uint64(0))}, nil); err != nil {
					t.Fatal(err)
				}
				refuses(t, nil) // the disk takes that one
			} else {
				time.AfterFunc(time.Second, func() { close(goesOn) })
			}
			if v, _, err := s.h.Commit(t.Context(), is.Handle, 0, 0); err != nil || v == w.Verifier {
				t.Errorf("the client hears that all is on the disk, or nothing: %v", err)
			}
		})
	}
}

// The engine stands still for a while, and what the client has sent meanwhile waits. The time in which nobody has read it is no pause of the program.
func TestSaveWhileTheEngineStandsStill(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	is, err := s.h.Lookup(t.Context(), s.h.root.handle, "file")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.h.SetAttr(t.Context(), ours, is.Handle, nfs3.SetAttr{Size: new(uint64(0))}, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	s.h.mu.Lock()
	time.Sleep(emptyFor)
	said := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond) // until somebody has read it
		_, err := s.h.Write(t.Context(), is.Handle, 0, []byte("new"), nfs3.Unstable)
		said <- err
	}()
	s.h.mu.Unlock()
	s.must(<-said)
	for _, c := range s.to.unsent(t) {
		if c.State != wire.ChangeOpen || c.Whole != 0 {
			t.Errorf("an empty file is on its way: %+v", c)
		}
	}
	s.wantServer(map[string]string{"file": "new"})
}

// The system takes the mount away by force, because the engine has stood still for too long. What the client had not sent is lost, and nobody has the file open any
// more. So what is there of it is not all, and nobody has told the front yet.
func TestSaveWhenTheMountHasGone(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	b := newMacBench(t)
	b.Handler = func(volume.View, volume.Mount) (nfs3.Handler, string) { return s.h, "/word" }
	b.mountAt(b.folder("NAS"))
	f := s.opens(1, "file", "wct")
	s.must(f.write([]byte("half")))
	s.must(f.sync())
	b.mac.mu.Lock()
	b.mac.all = nil
	b.mac.mu.Unlock()
	s.must(f.close())
	s.stays("file", "the good one")
	if left := s.to.sent(t); len(left) != 1 || left[0].State != wire.ChangeInterrupted || inSpool(t, left[0].Whole) != "half" {
		t.Errorf("in the list are %+v", left)
	}
}

// The engine unmounts the folder, and stands still just then. The guard refuses what the client sends for that, and takes the mount away. When the engine goes on, it
// must not take that for its own unmount, after which every file would be whole.
func TestSaveWhenTheGuardWasFasterThanAnUnmount(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	b := newMacBench(t)
	b.Handler = func(volume.View, volume.Mount) (nfs3.Handler, string) { return s.h, "/word" }
	m := b.mountAt(b.folder("NAS"))
	f := s.opens(1, "file", "wct")
	s.must(f.write([]byte("half")))
	s.must(f.sync())
	s.h.closes(true)
	b.keeper = newKeeper(nil, slog.New(slog.DiscardHandler))
	b.keeper.mounts[m.from] = &kept{isTaken: true}
	m.leaves()
	<-m.Ended()
	if left := s.to.sent(t); len(left) != 1 || left[0].State != wire.ChangeInterrupted || s.atServer("file") != "the good one" {
		t.Errorf("the server has %q, and in the list are %+v", s.atServer("file"), left)
	}
}

// "sudo tar cf - / >file": the shell has opened the file, and then it is one of root into which nobody can look. As long as that runs, a pause is no end. One that has
// been there for longer has nothing to do with the file.
func TestSaveOfAProgramThatNobodyCanLookInto(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
	runs := func(since time.Time) {
		s.programs.mu.Lock()
		defer s.programs.mu.Unlock()
		s.programs.started = since
	}
	runs(time.Now().Add(-time.Hour))
	s.saves("file", "the next one")
	s.wantServer(map[string]string{"file": "the next one"})
	runs(time.Now())
	s.saves("file", "half")
	s.stays("file", "the next one")
	f := s.opens(1, "file", "a")
	s.must(f.write([]byte(" and half")))
	s.must(f.close())
	runs(time.Time{})
	s.wantServer(map[string]string{"file": "half and half"})
}

// The disk of this computer is full, or fails. Every program that has the file open hears it, also of those parts that would have found room, and the good version
// stays. Without this, the rest of the file would get into the old one.
func TestSaveOnAFullDisk(t *testing.T) {
	for _, test := range []struct {
		what string
		err  error
		want nfs3.Status
	}{{"write", volume.ErrFull, nfs3.ErrNoSpc}, {"write", errors.New("the disk is broken"), nfs3.ErrIO}, {"sync", errors.New("the disk is broken"), nfs3.ErrIO}} {
		t.Run(test.what+" "+test.want.Error(), func(t *testing.T) {
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one", "other": "old"})
			refuses(t, func(what, content string) error {
				if what == test.what && (what == "sync" || strings.HasPrefix(content, "x")) {
					return test.err
				}
				return nil
			})
			f := s.opens(1, "file", "wct")
			text := strings.Repeat("a", int(s.size)) + strings.Repeat("x", int(s.size)) + strings.Repeat("b", 3*int(s.size))
			s.must(f.write([]byte(text)))
			s.wantError("a sync", f.sync(), test.want)
			s.must(f.write([]byte("more"))) // the client has told the error, and takes the next part
			s.wantError("a close", f.close(), test.want)
			s.wants("file", "the good one")
			refuses(t, func(what, _ string) error {
				if what == "room" {
					return volume.ErrFull
				}
				return nil
			})
			_, err := s.openFor(2, "new", "wct") // before the program has written: the mv of macOS deletes its original otherwise
			s.wantError("a new file without room", err, nfs3.ErrNoSpc)
			refuses(t, nil)
			for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) { // the front looks who still has it open
				f = s.opens(2, "file", "w")
				if err := errors.Join(f.write([]byte("THE")), f.close()); err == nil {
					break
				} else if time.Now().After(end) {
					t.Fatalf("the next program: %v", err)
				}
			}
			left := s.to.sent(t)
			if len(left) != 1 || left[0].State != wire.ChangeIncomplete || s.atServer("file") != "THE good one" {
				t.Errorf("the server has %.100q, and in the list are %+v", s.atServer("file"), left)
			}
		})
	}
}

// A program replaces a file that another one has open, as every editor does. The client does this in two steps, and gives the old file a name of its own in between.
func TestSaveOverAnOpenFile(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "old", "new": "new", "other/new": "newer"})
	f := s.opens(1, "file", "r")
	s.must(s.rename("new", "file"))
	if got, err := f.read(100, 0); err != nil || got != "old" {
		t.Errorf("whoever has the old one open reads %q, %v", got, err)
	}
	s.wants("file", "new")
	if all, err := s.lists(""); err != nil || !slices.Equal(all, []string{"file 3 now", "other/", "other/new 5 now"}) {
		t.Errorf("the folder has %q, %v", all, err)
	}
	g := s.opens(1, "file", "r")
	s.must(s.rename("other/new", "file"))
	s.must(f.close())
	s.must(g.close())
	s.wants("file", "newer")
	s.wantServer(map[string]string{"file": "newer", "other/": ""})
	if n := len(s.h.silly); n != 0 {
		t.Errorf("%d names of the client are left", n)
	}

	// The second step fails. Then the first one has not happened either.
	s.put("over", "stays", time.Now().Add(-time.Hour))
	s.saves("next", "never gets there")
	time.Sleep(1100 * time.Millisecond)
	f = s.opens(1, "over", "r")
	s.server.Freeze()
	defer s.server.Unfreeze()
	if err := s.rename("next", "over"); err == nil || err == nfs3.ErrNoEnt {
		t.Errorf("a rename without an answer: %v", err)
	}
	s.server.Unfreeze()
	for end := time.Now().Add(time.Minute); s.atServer("over") != "stays" && s.atServer("over") != "never gets there"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the server has %q", filesIn(t, s.root))
		}
	}
	s.must(f.close())
}

// The second of the two steps takes long, because the folder is just being unmounted. The first one must not become a deletion meanwhile. And if the second one fails,
// nothing of the first one stays.
func TestSaveOverAnOpenFileWhileOthersWait(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "old", "new": "new"})
	f := s.opens(1, "file", "r")
	s.mu.Lock()
	s.asksForOther(s.top, "new")
	s.must(s.putsAside(s.top, f.v, "file"))
	s.mu.Unlock()
	s.h.halts()
	top := s.h.root.id
	heard := make(chan error, 1)
	go func() { _, _, err := s.h.Rename(t.Context(), top, "new", top, "file"); heard <- err }()
	s.stays("file", "old")
	s.h.refuses()
	s.wantError("a rename in a folder that goes", <-heard, nfs3.ErrIO)
	s.h.goesOn()

	s.h.writes = &gated{Writable: s.h.writes, before: func(what string) error {
		if what == "rename" {
			return volume.ErrFull
		}
		return nil
	}}
	if _, _, err := s.h.Rename(t.Context(), top, "new", top, "file"); err != nfs3.ErrNoSpc {
		t.Errorf("a rename that fails: %v", err)
	}
	s.must(f.close())
	is, err := s.h.thing(t.Context(), f.v.fh)
	s.must(err)
	s.h.mu.Lock()
	if is.held != nil || is.pinned > 0 {
		t.Error("the front keeps the file open for nobody")
	}
	s.h.mu.Unlock()
	s.wantServer(map[string]string{"file": "old", "new": "new"})
}

// A program deletes a file that another one has open. It is gone for everybody else, and at the server, and the other one goes on with it.
func TestSaveIntoADeletedFile(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"read": "read me", "written": "of the server"})
	s.saves("here", "only here")
	r, w, h := s.opens(1, "read", "r"), s.opens(1, "written", "w"), s.opens(1, "here", "r")
	for _, name := range []string{"read", "written", "here"} {
		s.must(s.remove(name))
	}
	if all, err := s.lists(""); err != nil || len(all) != 0 {
		t.Errorf("the folder has %q, %v", all, err)
	}
	s.wantServer(map[string]string{})
	at := time.Unix(1_500_000_000, 0)
	if _, err := s.h.SetAttr(t.Context(), ours, w.v.fh, nfs3.SetAttr{MTime: &at}, nil); err != nil { // before it has written anything
		t.Errorf("the time of a deleted file: %v", err)
	}
	s.must(w.write([]byte("OF")))
	s.must(w.sync())
	for want, f := range map[string]*opened{"read me": r, "OF the server": w, "only here": h} {
		if got, err := f.read(100, 0); err != nil || got != want {
			t.Errorf("whoever has it open reads %q, %v; want %q", got, err, want)
		}
		s.must(f.close())
	}
	s.saves("written", "another one")
	s.wants("written", "another one")
	s.wantServer(map[string]string{"written": "another one"})
	if n := len(s.h.silly) + len(s.h.pens); n != 0 {
		t.Errorf("%d names and files are left", n)
	}
}

// The client says for "not there" that a rename or a deletion has worked. So it never hears that of a rename.
func TestErrorsOfStepsReachTheProgram(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"a": "a", "b": "b", "folder/x": "x"})
	s.must(s.setsTime("a", time.Unix(1_500_000_000, 0))) // so that everything is known
	if _, err := s.lists(""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.root, "a")); err != nil {
		t.Fatal(err)
	}
	top := s.h.root.id
	if _, _, err := s.h.Rename(t.Context(), top, "a", top, "c"); err == nil || err == nfs3.ErrNoEnt || err == nfs3.ErrStale {
		t.Errorf("a rename of what is gone: %v", err)
	}
	_, err := s.h.RmDir(t.Context(), top, "folder")
	s.wantError("rmdir of a folder with something in it", err, nfs3.ErrNotEmpty)
	_, _, err = s.h.Link(t.Context(), s.h.root.id, top, "link")
	s.wantError("a link", err, notSupported)
	s.server.Freeze()
	defer s.server.Unfreeze()
	if err := s.remove("b"); err == nil {
		t.Error("a deletion without an answer is a success")
	}
}

// Somebody else has saved the file since a program of this Mac has read it. What is saved over it then gets a name of its own. Nobody knows which program that
// was, so a rename over it is refused once. For a file that nobody here has read, the last one wins, and the trash has the other one.
func TestSaveOverWhatSomebodyElseHasSaved(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"read": "first", "read too": "first", "seen by nobody": "first"})
	s.wants("read", "first")
	s.wants("read too", "first")
	now := time.Now().Add(-10 * time.Minute)
	for _, name := range []string{"read", "read too", "seen by nobody"} {
		s.put(name, "of somebody else", now)
	}
	s.saves("new", "mine")
	time.Sleep(12 * time.Second) // until the front does not take the files for some that are being read
	s.saves("read", "mine")
	s.saves("seen by nobody", "mine")
	s.wantError("a rename over it", s.rename("new", "read too"), busy)
	s.must(s.rename("new", "read too"))
	if left := s.to.sent(t); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}

	// He saves it once more, and the program too, a minute later. What it heard before was about another version.
	s.put("read too", "once more of somebody else", now.Add(time.Minute))
	s.saves("new", "mine once more")
	time.Sleep(12 * time.Second)
	s.wantError("a rename over the next one", s.rename("new", "read too"), busy)
	if got := s.atServer("read too"); got != "once more of somebody else" {
		t.Errorf("the server has %q", got)
	}
	s.must(s.rename("new", "read too"))
	s.to.sent(t)
	all := filesIn(t, s.root)
	conflicts := 0
	for name, text := range all {
		if strings.HasPrefix(name, "read (conflict") && text == "mine" {
			conflicts++
		}
	}
	if conflicts != 1 || len(all) != 4 || all["read"] != "of somebody else" || all["read too"] != "mine once more" || all["seen by nobody"] != "mine" {
		t.Errorf("the server has %q", all)
	}
}

// A program moves a file that somebody else has changed since one of this Mac has read it. In the same folder that can be an editor that keeps the old version, and
// it hears of it once. In another one it means what is there.
func TestSaveMovesWhatSomebodyElseHasSaved(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"here": "first", "there": "first", "folder/x": "x"})
	s.wants("here", "first")
	s.wants("there", "first")
	now := time.Now().Add(-10 * time.Minute)
	s.put("here", "of somebody else", now)
	s.put("there", "of somebody else", now)
	time.Sleep(12 * time.Second)
	s.wantError("another name", s.rename("here", "here~"), busy)
	s.must(s.rename("here", "here~"))
	s.must(s.rename("there", "folder/there"))
	s.wantServer(map[string]string{"here~": "of somebody else", "folder/": "", "folder/x": "x", "folder/there": "of somebody else"})
}

// A program reads the beginning of a file, another one saves the file, and somebody reads all of it. The front has the old content open for some seconds, for
// whoever reads on, and nobody may get that for the new version.
func TestReadWhatHasJustBeenSaved(t *testing.T) {
	t.Parallel()
	version := func(i int) string { return strings.Repeat(string(rune('a'+i)), 100_000) } // as long as the one before
	s := newSaving(t, testssh.Config{}, map[string]string{"file": version(0)})
	for i := range 4 {
		f := s.opens(2, "file", "r")
		if got, err := f.read(4096, 0); err != nil || got != version(i)[:4096] {
			t.Errorf("version %d begins with %.20q, %v", i, got, err)
		}
		s.must(f.close())
		s.saves("file", version(i+1))
		if i%2 == 1 {
			time.Sleep(time.Second) // until that is whole
		}
		s.wants("file", version(i+1))
		s.wantServer(map[string]string{"file": version(i + 1)})
		s.wants("file", version(i+1))
	}
}

// A program has a file open and has written something, and the client has not sent that yet. Another one gives the file a new name, and the queue is still at
// work with that when the first one closes it.
func TestSaveRightAfterARename(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"a": "0123456789", "d/x": "x"})
	want := "0123456789"
	for i := range 10 {
		f := s.opens(1, "a", "a")
		s.must(f.write([]byte(fmt.Sprint(i))))
		s.must(s.rename("a", "d/a"))
		s.must(s.rename("d/a", "a"))
		s.must(f.close())
		want += fmt.Sprint(i)
		s.wantServer(map[string]string{"a": want, "d/": "", "d/x": "x"})
	}
}

// guardThatKnows is the guard as the front sees it, with what it knows of the files.
type guardThatKnows struct {
	guardThatTakes
	mu    sync.Mutex
	files map[nfs3.Handle]nfs3.Attr
}

func (g *guardThatKnows) opens(file nfs3.Handle, attr nfs3.Attr) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.files[file] = attr
}

func (g *guardThatKnows) closes(file nfs3.Handle) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.files, file)
}

// If the engine crashes, the guard says of a file that programs write what the client has heard last. With another time, the client takes the file for changed, sends
// what it has of it, and gives the error to whoever has asked: the program that writes closes its file then, and hears that all is well (found on a Mac, once in
// 6,683 saves).
func TestGuardKnowsWhatTheClientHasHeard(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"old": "begin "})
	g := &guardThatKnows{files: map[nfs3.Handle]nfs3.Attr{}}
	s.h.isWatched(g)
	for _, how := range []struct{ name, mode string }{{"new", "wct"}, {"old", "a"}} {
		f := s.opens(1, how.name, how.mode)
		for i := range 3 {
			s.must(f.write([]byte(fmt.Sprintln("line", i))))
			s.must(f.sync())
			has, err := s.h.GetAttr(t.Context(), f.v.fh)
			s.must(err)
			g.mu.Lock()
			knows, isKnown := g.files[f.v.fh]
			g.mu.Unlock()
			if !isKnown || !knows.MTime.Equal(has.MTime) || knows.Size != has.Size {
				t.Errorf("%s, line %d: the client has heard of %d bytes from %s, and the guard (%t) knows %d from %s", how.name, i, has.Size, has.MTime, isKnown, knows.Size, knows.MTime)
			}
			time.Sleep(5 * time.Millisecond)
		}
		s.must(f.close())
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		g.mu.Lock()
		n := len(g.files)
		g.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the guard still knows %d files that nobody writes any more", n)
		}
	}
}

// movingView is a core whose queue is at work with a file for a while: for whoever writes, it is not where it was, nor where it will be.
type movingView struct {
	volume.Writable
	until time.Time
}

func (v *movingView) OpenFor(ctx context.Context, file volume.Node, how volume.Access, by volume.Program) (volume.File, error) {
	if how.Write && time.Now().Before(v.until) {
		return nil, wire.Errorf(wire.CodeChanged, "it is somewhere else")
	}
	return v.Writable.OpenFor(ctx, file, how, by)
}

// A file gets another name and its old one again, and that takes two seconds at the server. Who has it open and writes hears of no error (tried on a slow Mac).
func TestSaveWhileARenameTakesLong(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"a": "begin "})
	f := s.opens(1, "a", "a")
	s.h.writes = &movingView{s.h.writes, time.Now().Add(2 * time.Second)} // before the client sends anything, which it does at once
	s.must(f.write([]byte("end")))
	s.must(f.close())
	s.wantServer(map[string]string{"a": "begin end"})
}

// The client has given up a write of a log, because the server was slow for a moment. Somebody adds a line to it all the time, and hears an error for that. But the
// next lines have nothing to do with it, so that has to end, and not only when nobody saves for a while (found on a slow Mac: every later save was an error).
func TestSaveAgainAndAgainAfterALostWrite(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"log": "begin\n"})
	f := s.opens(1, "log", "a")
	s.h.mu.Lock()
	s.h.misses(f.v.fh, nfs3.ErrStale)
	s.h.mu.Unlock()
	s.must(f.write([]byte("lost\n")))
	s.wantError("the line of that moment", f.close(), nfs3.ErrStale)
	for i, end := 0, time.Now().Add(time.Minute); ; i++ {
		time.Sleep(missedFor / 3)
		line := fmt.Sprintln("line", i)
		f := s.opens(i+2, "log", "a")
		s.must(f.write([]byte(line)))
		if err := f.close(); err == nil {
			s.wantServer(map[string]string{"log": "begin\n" + line})
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d lines later, each save is still an error", i+1)
		}
	}
}

// What macOS and Finder make for themselves stays on this computer. It is there for programs, also after the next mount, and goes with its file.
func TestFilesOfTheSystemStayHere(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"docs/a": "a", "docs/._of another Mac": "b"})
	s.saves("docs/._a", "tags")
	s.saves("docs/.DS_Store", "view")
	s.must(s.rename("docs/a", "docs/b"))
	s.must(s.rename("docs/._a", "docs/._b"))
	s.wants("docs/._b", "tags")
	s.saves("docs/._c.XXXX", "as rsync does it for _c")
	s.must(s.rename("docs/._c.XXXX", "docs/_c"))
	s.wantServer(map[string]string{"docs/": "", "docs/b": "a", "docs/._of another Mac": "b", "docs/_c": "as rsync does it for _c"})
	s.h.Close()
	s.mount(s.h.writes)
	s.wants("docs/._b", "tags") // nobody has listed the folder yet
	s.wants("docs/.DS_Store", "view")
	want := []string{"docs/._b 4 now", "docs/._of another Mac 1 now", "docs/.DS_Store 4 now", "docs/_c 23 now", "docs/b 1 now"}
	all, err := s.lists("docs")
	if slices.Sort(want); err != nil || !slices.Equal(all, want) {
		t.Errorf("the folder has %q, %v", all, err)
	}
	s.must(s.remove("docs/._b"))
	s.must(s.remove("docs/.DS_Store"))
	if _, err := s.openFor(1, "docs/._b", "r"); err != nfs3.ErrNoEnt {
		t.Errorf("after its deletion: %v", err)
	}
	s.wantServer(map[string]string{"docs/": "", "docs/b": "a", "docs/._of another Mac": "b", "docs/_c": "as rsync does it for _c"})
}

// The answer to the call that makes a file is lost. The client asks once more, over the next connection, and must not hear that it exists.
func TestSaveWithALostAnswer(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, nil)
	top, by := s.h.root.id, nfs3.Create{Verifier: &nfs3.Verifier{1}}
	first, err := s.h.Create(t.Context(), ours, top, "lock", by)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.h.Create(t.Context(), ours, top, "lock", by); err != nil || again.Handle != first.Handle {
		t.Errorf("the same call once more: %v, %v", again, err)
	}
	_, err = s.h.Create(t.Context(), ours, top, "lock", nfs3.Create{Verifier: &nfs3.Verifier{2}})
	s.wantError("another program", err, nfs3.ErrExist)
	_, err = s.h.Create(t.Context(), ours, top, "lock", nfs3.Create{IsGuarded: true})
	s.wantError("a new file", err, nfs3.ErrExist)
}

// The client asks for the attributes of something else right between the two looks that come before a deletion, so it looks like a rename over the file. The
// rename never comes, and the file goes a moment later, or as soon as the last program closes it.
func TestSaveADeletionThatLooksLikeARename(t *testing.T) {
	t.Parallel()
	for _, closes := range []bool{false, true} {
		t.Run(fmt.Sprint("closes=", closes), func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "text"})
			f := s.opens(1, "file", "r")
			top := s.h.root.id
			if _, err := s.h.Lookup(t.Context(), top, "._something else"); err != nfs3.ErrNoEnt {
				t.Fatal(err)
			}
			if _, _, err := s.h.Rename(t.Context(), top, "file", top, ".nfs.1"); err != nil {
				t.Fatal(err)
			}
			if closes {
				if _, err := s.h.Remove(t.Context(), top, ".nfs.1"); err != nil {
					t.Error(err)
				}
			}
			isLeft := func() bool { // a name of the client
				s.h.mu.Lock()
				defer s.h.mu.Unlock()
				return closes && len(s.h.silly) > 0
			}
			for end := time.Now().Add(20 * time.Second); s.atServer("file") != "nothing" || isLeft(); time.Sleep(50 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the file stays, or its other name")
				}
			}
			if closes {
				return
			}
			if got, err := f.read(100, 0); err != nil || got != "text" {
				t.Errorf("whoever has it open reads %q, %v", got, err)
			}
		})
	}
}

// An unmount with force right after a save: what nobody has open is whole, and the rest is not.
func TestSaveBeforeAnUnmount(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"open": "the good one"})
	f := s.opens(1, "open", "wct")
	s.must(f.write([]byte("half")))
	s.must(f.sync())
	s.saves("closed", "whole")
	s.h.settles()
	s.h.Close()
	left := s.to.sent(t)
	if len(left) != 1 || left[0].At.Path != "open" || left[0].State != wire.ChangeInterrupted {
		t.Errorf("in the list are %+v", left)
	}
	if got := filesIn(t, s.root); len(got) != 2 || got["open"] != "the good one" || got["closed"] != "whole" {
		t.Errorf("the server has %q", got)
	}
}

// The system tells everybody that the mount has gone, and only then the one who has unmounted it. All files were closed.
func TestSaveBeforeAnUnmountWithoutForce(t *testing.T) {
	t.Parallel()
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprint("force=", force), func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the old one"})
			b := newMacBench(t)
			b.Handler = func(volume.View, volume.Mount) (nfs3.Handler, string) { return s.h, "/word" }
			m := b.mountAt(b.folder("NAS"))
			b.mac.returns = func() { wantClosedSoon(t, "the end", m.Ended()) }
			s.saves("file", "whole")
			if err := m.Unmount(force); err != nil {
				t.Fatal(err)
			}
			if left := s.to.sent(t); len(left) > 0 || s.atServer("file") != "whole" {
				t.Errorf("the server has %q, and in the list are %+v", s.atServer("file"), left)
			}
		})
	}
}

// An unmount with force, or the end of the engine, while programs save. The client throws away what it has not sent, and says to a program that closes its file
// after that that all is well. So a program has time to end its save, another one that begins waits and gets an error, and what one that goes on has written until
// then is in the list.
func TestSaveWhileAnUnmountComes(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		closes bool
		shown  time.Duration // when the system shows that the file is open
		want   string
	}{"a program that is nearly done": {true, 0, "all of it"}, "one that has just begun": {true, 150 * time.Millisecond, "all of it"},
		"one that goes on": {false, 0, "the good one"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one", "other": "the other"})
			b := newMacBench(t)
			b.finishes = time.Second
			b.Handler = func(volume.View, volume.Mount) (nfs3.Handler, string) { return s.h, "/word" }
			m := b.mountAt(b.folder("NAS"))
			f := s.opens(1, "file", "wct")
			s.must(f.write([]byte("all of it")))
			var isForced, isOpen atomic.Bool
			isOpen.Store(true)
			began := time.Now()
			b.mac.writes = func() bool { return isOpen.Load() && time.Since(began) >= test.shown }
			b.mac.busy = func() bool { return true } // a shell stands in the folder
			b.mac.sends = func() {
				if isOpen.Load() {
					s.must(f.sync())
				}
			}
			b.mac.unmounts = func(string) error { return nil }
			begun := make(chan error, 1)
			go func() {
				time.Sleep(100 * time.Millisecond)
				_, err := s.openFor(2, "other", "wct")
				begun <- err
			}()
			ends := make(chan struct{})
			time.AfterFunc(300*time.Millisecond, func() {
				defer close(ends)
				if isForced.Load() {
					t.Error("the program had no time")
				} else if test.closes {
					s.must(f.close())
					isOpen.Store(false)
				}
			})
			if err := m.Unmount(true); err != nil {
				t.Fatal(err)
			}
			isForced.Store(true)
			<-ends
			if err := <-begun; err == nil {
				t.Error("a program could begin")
			}
			wantClosedSoon(t, "the end", m.Ended())
			left := s.to.sent(t)
			if got := filesIn(t, s.root); got["file"] != test.want || got["other"] != "the other" || test.closes != (len(left) == 0) {
				t.Errorf("the server has %q, and in the list are %+v", got, left)
			}
			if !test.closes && (len(left) != 1 || left[0].State != wire.ChangeInterrupted || inSpool(t, left[0].Whole) != "all of it") {
				t.Errorf("in the list are %+v", left)
			}
		})
	}
}

// inSpool returns what a version has.
func inSpool(t *testing.T, version int64) string {
	t.Helper()
	f, err := servers.spool.Open(version)
	if err != nil {
		t.Error(err)
		return ""
	}
	defer f.Close()
	text, err := io.ReadAll(io.NewSectionReader(f, 0, 1<<20))
	if err != nil {
		t.Error(err)
	}
	return string(text)
}

// If the unmount fails, everybody goes on. While the client waits for a server that says nothing, nobody else could unmount it, so whoever waits gets an error.
func TestSaveAfterAnUnmountThatFailed(t *testing.T) {
	t.Parallel()
	for _, isSilent := range []bool{false, true} {
		t.Run(fmt.Sprint("silent=", isSilent), func(t *testing.T) {
			t.Parallel()
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "the good one"})
			b := newMacBench(t)
			b.finishes = 200 * time.Millisecond
			b.Handler = func(volume.View, volume.Mount) (nfs3.Handler, string) { return s.h, "/word" }
			m := b.mountAt(b.folder("NAS"))
			hangs := make(chan struct{})
			if !isSilent {
				close(hangs)
			}
			b.mac.sends = func() { <-hangs }
			b.mac.busy, b.mac.writes = func() bool { return true }, func() bool { return true }
			b.mac.refuses = errors.New("no")
			waited := make(chan error, 1)
			time.AfterFunc(100*time.Millisecond, func() {
				f, err := s.openFor(1, "file", "wct")
				if err == nil {
					err = errors.Join(f.write([]byte("new")), f.close())
				}
				waited <- err
			})
			began := time.Now()
			if err := m.Unmount(true); err == nil || time.Since(began) > 5*time.Second {
				t.Errorf("after %s: %v", time.Since(began), err)
			}
			if err := <-waited; (err != nil) != isSilent {
				t.Errorf("whoever has begun meanwhile hears %v", err)
			}
			if isSilent {
				close(hangs)
			} else {
				s.wantServer(map[string]string{"file": "new"})
			}
			s.saves("file", "and again")
			s.wantServer(map[string]string{"file": "and again"})
		})
	}
}

// Programs set the time of files that the server has, more than once, as rsync, tar and make do it.
func TestTimesOfFilesAtTheServer(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"old": "of the server\n", "d1/a": "a", "d2/a": "b"})
	stat := func(name string) int64 {
		s.mu.Lock()
		defer s.mu.Unlock()
		v, err := s.at(name)
		if err == nil {
			err = s.getAttr(v)
		}
		if err != nil {
			t.Fatal(err)
		}
		return v.attr.MTime.Unix()
	}
	for i, wait := range []time.Duration{3 * time.Second, 3 * time.Second, 0, 0, 3 * time.Second} {
		at := int64(1_000_000_000 + i*100_000_000)
		for _, name := range []string{"old", "d1/a"} {
			s.must(s.setsTime(name, time.Unix(at, 0)))
			if got := stat(name); got != at {
				t.Errorf("%s has the time %d right after it got %d", name, got, at)
			}
		}
		time.Sleep(wait)
		for _, name := range []string{"old", "d1/a"} {
			if got := stat(name); got != at {
				t.Errorf("after %v, %s has the time %d and not %d", wait, name, got, at)
			}
		}
	}
	s.saves("d1/new", "x")
	s.must(s.setsTime("d1/new", time.Unix(1_500_000_000, 0)))
	time.Sleep(4 * time.Second)
	s.must(s.setsTime("d1/new", time.Unix(1_600_000_000, 0)))
	if got := stat("d1/new"); got != 1_600_000_000 {
		t.Errorf("a file of ours has the time %d", got)
	}
	time.Sleep(3 * time.Second)
	if got := stat("d1/new"); got != 1_600_000_000 {
		t.Errorf("a file of ours has the time %d after a while", got)
	}
}

// An editor looks at the time of a file when it opens it, and again before it saves. If that is another one, it says that somebody else has changed the file, and
// asks. vim in a script saves nothing then. So the time stays the same while the file is sent, and as long as somebody else could save it in the same second.
func TestTimeOfAFileWhileItIsSent(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"old": "of the server"})
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second))) // the server has whole seconds, and it counts for three how long ago that was
	s.saves("file", "new")
	s.saves("old", "of ours")
	timeOf := func(name string) time.Time {
		s.Helper()
		is, err := s.h.Lookup(t.Context(), s.h.root.handle, name)
		if err != nil {
			t.Fatal(err)
		}
		return is.Attr.MTime
	}
	before := map[string]time.Time{"file": timeOf("file"), "old": timeOf("old")}
	if left := s.to.sent(t); len(left) > 0 {
		t.Fatalf("not sent: %+v", left)
	}
	s.wants("file", "new")
	for end := time.Now().Add(weakFor + time.Second); time.Now().Before(end) && !t.Failed(); time.Sleep(100 * time.Millisecond) {
		for name, want := range before {
			if got := timeOf(name); !got.Equal(want) {
				t.Errorf("%s has the time %v after it was sent, and had %v", name, got, want)
			}
		}
	}
}

// A program gives a file another time that the server has got a moment ago, as cp -p does it, and finds exactly that.
func TestTimeOfAFileThatWasJustSent(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, nil)
	s.saves("file", "new")
	if left := s.to.sent(t); len(left) > 0 {
		t.Fatalf("not sent: %+v", left)
	}
	is, err := s.h.Lookup(t.Context(), s.h.root.handle, "file")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_500_000_000, 123_456_789)
	change, err := s.h.SetAttr(t.Context(), ours, is.Handle, nfs3.SetAttr{MTime: &at}, nil)
	if err != nil || !change.After.MTime.Equal(at) {
		t.Errorf("right after that it is %v, %v", change.After, err)
	}
	if now, err := s.h.GetAttr(t.Context(), is.Handle); err != nil || !now.MTime.Equal(at) {
		t.Errorf("and then %v, %v", now, err)
	}
}

// A program opens a file to save, right after somebody else has saved it. The client does not know that yet, and on Linux the kernel would look once more.
func TestSaveRightAfterSomebodyElse(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"read": "first", "not read": "first"})
	s.wants("read", "first")
	if _, err := s.lists(""); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-10 * time.Minute)
	s.put("read", "of somebody else", now)
	s.put("not read", "of somebody else", now)
	s.saves("read", "mine")
	s.saves("not read", "mine")
	s.wants("not read", "mine")
	if left := s.to.sent(t); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	all := filesIn(t, s.root)
	conflict := 0
	for name, text := range all {
		if strings.HasPrefix(name, "read (conflict") && text == "mine" {
			conflict++
		}
	}
	if all["read"] != "of somebody else" || conflict != 1 || all["not read"] != "mine" || len(all) != 3 {
		t.Errorf("the server has %q", all)
	}
}

// A program has a file open, and another one gives that another name through a volume of its own. What the first one writes goes into the same file.
func TestSaveIntoAFileThatHasMovedElsewhere(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"docs/a": "90", "docs/b": "91"})
	other := &saving{T: t, root: s.root, to: s.to}
	other.mount(s.to.writesBeside(t, nil, "docs"))
	f := s.opens(1, "docs/a", "a")
	for _, step := range [][2]string{{"a", "t"}, {"b", "a"}, {"t", "b"}} {
		s.must(other.rename(step[0], step[1]))
	}
	s.must(f.write([]byte(" more")))
	s.must(f.close())
	s.wantServer(map[string]string{"docs/": "", "docs/a": "91", "docs/b": "90 more"})
	other.wants("b", "90 more")
}
