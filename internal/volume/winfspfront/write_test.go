package winfspfront

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (s *saving) opensAs(pid int, name string, access, how, options uint32) *handle {
	s.Helper()
	h, err := s.openFor(pid, name, access, how, options)
	if err != nil {
		s.Fatalf("%s: %v", name, err)
	}
	return h
}

func (s *saving) must(err error) {
	s.Helper()
	if err != nil {
		s.Fatal(err)
	}
}

// left waits until nothing is on its way, and returns the states of what needs somebody, by the path.
func (s *saving) left() map[string]wire.ChangeState {
	s.Helper()
	all := map[string]wire.ChangeState{}
	for _, c := range s.to.sent(s.T) {
		all[c.At.Path] = c.State
	}
	return all
}

func TestSave(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"old": "what was there", "log": "one\n", "docs/x": "x"})
	s.saves("new", "new")
	s.saves("old", "in its place")
	h := s.opensAs(1, "log", appendsData, opensOld, 0)
	if _, err := s.write(h.o, []byte("two\n"), volume.AtEnd, false); err != nil {
		t.Error(err)
	}
	h.close()
	s.must(s.mkdir("docs/deep"))
	s.saves("docs/deep/y", "y")
	packed := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	h = s.opensAs(1, "timed", writesData, makesNew, 0)
	s.must(s.setSize(h.o, 5, false)) // as copy does it
	s.must(s.setTime(h.o, packed))
	s.must(h.write("timed"))
	h.close() // what was written after the time does not change it
	s.wantServer(map[string]string{"new": "new", "old": "in its place", "log": "one\ntwo\n", "docs/": "", "docs/x": "x", "docs/deep/": "", "docs/deep/y": "y", "timed": "timed"})
	if all, err := s.lists(""); err != nil || !slices.Contains(all, "timed 5 1577934245") {
		t.Errorf("%q, %v", all, err)
	}
	if got := s.inTrash(); !slices.Equal(got, []string{"one\n", "what was there"}) {
		t.Errorf("in the trash is %q", got)
	}
	if _, err := s.openFor(1, "old", writesData, makesNew, 0); wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("a new file with a name that is there: %v", err)
	}
	if _, err := s.openFor(1, "none/x", writesData, overwritesOrMakes, 0); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a new file in a folder that is not there: %v", err)
	}
}

// For Windows, names that differ only in case are one. For the server they are two, so whoever writes means the one that is there.
func TestSaveUnderANameInAnotherCase(t *testing.T) {
	if _, err := os.Stat(strings.ToUpper(t.TempDir())); err == nil { // Windows, and most Macs
		t.Skip("the disk of the server has to tell names in another case apart")
	}
	s := newSaving(t, testssh.Config{}, map[string]string{"Letter.txt": "1", "README": "first", "readme": "second", "b.txt": "b"})
	s.saves("LETTER.TXT", "2")
	s.saves("readme (2)", "third")
	s.must(s.rename(1, "b.txt", "letter.TXT", true))
	s.saves("report.txt", "r")
	s.must(s.rename(1, "report.txt", "Report.txt", true)) // only its spelling
	if _, err := s.openFor(1, "REPORT.txt", writesData, makesNew, 0); wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("a new file with a name in another case: %v", err)
	}
	if err := s.mkdir("LETTER.txt"); wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("a folder with a name in another case: %v", err)
	}
	s.wantServer(map[string]string{"Letter.txt": "b", "README": "first", "readme": "third", "Report.txt": "r"})
	s.saves("new", "fourth")
	s.must(s.rename(1, "new", "ReadMe (2)", true))
	h := s.opensAs(1, "readme (2)", readsData, opensOld, 0)
	if got, err := h.readAll(); got != "fourth" || err != nil || h.o.path != `\ReadMe (2)` && h.o.path != `\readme (2)` { // the driver takes no other name
		t.Errorf("right after that it is %q at %s, %v", got, h.o.path, err)
	}
	h.close()
	s.must(s.remove(1, "Readme (2)"))
	s.wantServer(map[string]string{"Letter.txt": "b", "README": "first", "Report.txt": "r"})
}

// A program that is killed has its files closed by Windows, and that looks like a close of its own.
func TestHalfOfAKilledProgram(t *testing.T) {
	for _, test := range []struct {
		name   string
		does   func(s *saving, h *handle)
		want   string
		isLeft bool
	}{
		{"it is killed", func(s *saving, h *handle) { s.who[7].ends(isKilled); h.close() }, "good", true},
		{"it ends without closing the file", func(s *saving, h *handle) { s.who[7].ends(isDone); h.close() }, "half", false},
		{"somebody else has the file from it", func(s *saving, h *handle) { s.who[7].ends(wasKilled); h.close() }, "half", false},
		{"it is killed after its close", func(s *saving, h *handle) { h.cleanUp(); s.who[7].ends(wasKilled); h.release() }, "half", false},
		{"it is killed while it changes its memory of the file", func(s *saving, h *handle) {
			h.cleanUp()
			if n, err := s.write(h.o, []byte("HALF of a page"), 0, true); n != 4 || err != nil {
				s.Errorf("from the memory: %d, %v", n, err)
			}
			s.who[7].ends(wasKilled)
			h.release()
		}, "good", true},
		{"another one goes on", func(s *saving, h *handle) {
			other := s.opensAs(8, "file", usual, opensOld, 0)
			s.must(other.writeAt("and more", 4))
			s.who[7].ends(isKilled)
			h.close()
			other.close()
		}, "halfand more", false},
		{"another one begins anew", func(s *saving, h *handle) {
			other := s.opensAs(8, "file", usual, opensOld, 0)
			s.who[7].ends(isKilled)
			h.cleanUp()
			s.must(s.setSize(other.o, 0, false))
			s.must(other.writeAt("whole", 0))
			other.close()
			h.release()
		}, "whole", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "good"})
			h := s.opensAs(7, "file", writesData, overwrites, 0)
			s.must(h.write("half"))
			test.does(s, h)
			left := s.left()
			if state := left["file"]; test.isLeft != (state == wire.ChangeInterrupted) || len(left) > 1 {
				t.Errorf("the list has %v", left)
			}
			if got := filesIn(t, s.root)["file"]; got != test.want {
				t.Errorf("the server has %q", got)
			}
			if got, err := s.reads(9, "file"); got != test.want || err != nil {
				t.Errorf("programs read %q, %v", got, err)
			}
		})
	}
	s := newSaving(t, testssh.Config{}, map[string]string{"log": "one\n"})
	h := s.opensAs(7, "log", writesData, opensOld, 0)
	s.must(h.writeAt("two\n", 4)) // as >> of cmd
	s.who[7].ends(isKilled)
	h.close()
	s.wantServer(map[string]string{"log": "one\ntwo\n"})
}

func (s *saving) whenAsked(sends func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sends = sends
}

// What a program has changed in its memory can come long after it has closed the file, and through an open file of somebody else who only reads.
func TestMemoryOfAClosedFile(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "good"})
	reader := s.opensAs(8, "file", readsData, opensOld, 0)
	h := s.opensAs(7, "file", usual, opensOld, 0)
	s.must(h.writeAt("G", 0))
	h.cleanUp()
	time.Sleep(3 * time.Second) // when something is sent that is whole
	if got := filesIn(t, s.root)["file"]; got != "good" {
		t.Errorf("before Windows has let go of the file, the server has %q", got)
	}
	s.sendsLater(20*time.Millisecond, func() {
		if n, err := s.write(reader.o, []byte("Food\x00\x00\x00"), 0, true); n != 4 || err != nil {
			t.Errorf("through the open file of a reader: %d, %v", n, err)
		}
	})
	h.release()
	if got, err := reader.readAll(); got != "Food" && got != "Good" || err != nil {
		again, _ := reader.readAll()
		t.Errorf("the reader has %q, %v, and then %q. The server has %q, the list %v, and Windows was asked for %q", got, err, again, filesIn(t, s.root)["file"], s.left(), s.back)
	}
	s.wantServer(map[string]string{"file": "Food"})
	if !slices.Contains(s.back, `\file`) {
		t.Errorf("Windows was asked for %q", s.back)
	}

	// The same if the program is killed in the middle of that, and then only half of it can be there.
	h = s.opensAs(9, "file", usual, opensOld, 0)
	s.sendsLater(20*time.Millisecond, func() {
		if n, err := s.write(reader.o, []byte("ha"), 0, true); n != 2 || err != nil {
			t.Errorf("through the open file of a reader: %d, %v", n, err)
		}
	})
	s.who[9].ends(isKilled)
	h.cleanUp()
	s.who[9].ends(hasGone) // as one that was ended with 0 looks from then on
	h.release()
	s.must(s.rename(1, "file", "moved", false))
	time.Sleep(comesWithin)
	if left := s.left(); left["moved"] != wire.ChangeInterrupted {
		t.Errorf("after the end of a program that has changed its memory, the list has %v", left)
	}
	reader.close()
	if got := filesIn(t, s.root)["moved"]; got != "Food" || !slices.Contains(s.back, `\moved`) {
		t.Errorf("the server has %q, and Windows was asked for %q", got, s.back)
	}
}

// sendsLater is for what Windows sends once, some time after it was asked for that.
func (s *saving) sendsLater(after time.Duration, does func()) {
	var once sync.Once
	s.whenAsked(func() { once.Do(func() { time.AfterFunc(after, does) }) })
}

// A program can close a file and go on to change its memory of it, as programs in Java do. If the drive goes then, the file can still have the zeros with which it
// has got its size.
func TestDriveGoesWhileAFileIsInTheMemory(t *testing.T) {
	for _, comes := range []bool{false, true} {
		t.Run(fmt.Sprint("the program gives it back ", comes), func(t *testing.T) {
			s := newSaving(t, testssh.Config{}, map[string]string{"file": "good"})
			h := s.opensAs(1, "file", usual, opensOld, 0)
			s.must(errors.Join(s.setSize(h.o, 0, false), s.setSize(h.o, 4, false)))
			h.cleanUp()
			if comes {
				s.sendsLater(300*time.Millisecond, func() {
					if err := h.fromMemory("next", 0); err != nil {
						t.Error(err)
					}
					h.release()
				})
			}
			s.lets(time.Second)
			s.goesAway()
			left, got := s.left(), filesIn(t, s.root)["file"]
			if want := map[bool]string{true: "next", false: "good"}[comes]; got != want || comes != (len(left) == 0) || !comes && left["file"] != wire.ChangeInterrupted {
				t.Errorf("the server has %q, and the list %v", got, left)
			}
		})
	}
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "good"})
	h := s.opensAs(1, "file", usual, overwrites, 0)
	s.must(h.write("half"))
	s.who[1].ends(isKilled)
	h.cleanUp()
	s.must(s.savesAs(2, "file", "anew")) // so nothing of the half is left
	s.lets(0)
	s.goesAway()
	if left := s.left(); len(left) > 0 {
		t.Errorf("after somebody has begun anew, the list has %v", left)
	}
	s.wantServer(map[string]string{"file": "anew"})
}

func TestDelete(t *testing.T) {
	var refuses atomic.Bool
	s := newSaving(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, _ string, do func() error) error {
		if refuses.Load() && (method == "Rename" || method == "PosixRename") {
			return sftp.ErrSSHFxPermissionDenied
		}
		return do()
	}}, map[string]string{"a": "a", "b": "b", "docs/x": "x", "c": "c", "d": "d"})
	refuses.Store(true)
	if err := s.remove(1, "a"); wire.CodeOf(err) != wire.CodeRemoteDenied {
		t.Errorf("a deletion that the server refuses: %v", err)
	}
	if _, err := s.openFor(1, "a", readsData|deletes, opensOld, goesAtClose); wire.CodeOf(err) != wire.CodeRemoteDenied {
		t.Errorf("an open that deletes the file later: %v", err)
	}
	refuses.Store(false)
	if err := s.remove(1, "docs"); !errors.Is(err, volume.ErrNotEmpty) {
		t.Errorf("a folder with something in it: %v", err)
	}
	s.must(s.remove(1, "docs/x"))
	s.must(s.remove(1, "docs"))

	// Whoever has the file open goes on with it, and the name is free as soon as the one who has deleted it has closed it.
	reader, h := s.opensAs(2, "b", readsData, opensOld, 0), s.opensAs(1, "b", deletes, opensOld, 0)
	s.must(h.remove(true))
	for _, how := range []uint32{overwritesOrMakes, makesNew} {
		if _, err := s.openFor(3, "b", writesData, how, 0); !errors.Is(err, errLeaves) {
			t.Errorf("a new file in the place of one that is just being deleted: %v", err)
		}
	}
	if err := h.remove(false); !errors.Is(err, errLeaves) {
		t.Errorf("a deletion that a program takes back: %v", err)
	}
	h.cleanUp()
	s.saves("b", "another one")
	h.release()
	if got, err := reader.readAll(); got != "b" || err != nil {
		t.Errorf("whoever has the old one open reads %q, %v", got, err)
	}
	reader.close()
	s.wantServer(map[string]string{"a": "a", "b": "another one", "c": "c", "d": "d"})
}

// Compilers mark a new file as deleted, so that it goes if they crash, and take that back when they are done. Others give it back at its close.
func TestNewFileThatGoes(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"old": "old"})
	h := s.opensAs(1, "out", usual|deletes, makesNew, 0)
	s.must(h.remove(true))
	s.must(h.write("done"))
	s.must(h.remove(false))
	s.must(h.rename("out.obj", true))
	h.close()
	h = s.opensAs(1, "temporary", usual|deletes, makesNew, goesAtClose)
	s.must(h.write("x"))
	if got, err := s.reads(1, "temporary"); got != "x" || err != nil {
		t.Errorf("before its close it is %q, %v", got, err)
	}
	h.close()
	h = s.opensAs(1, "old", readsData|deletes, opensOld, goesAtClose)
	if got, err := h.readAll(); got != "old" || err != nil {
		t.Errorf("a file that goes is %q, %v", got, err)
	}
	h.close()
	s.wantServer(map[string]string{"out.obj": "done"})

	// A temporary file can have a name at which something is already. That goes at once, and the new one at its close.
	s.saves("old", "of the last time")
	s.wantServer(map[string]string{"out.obj": "done", "old": "of the last time"})
	h = s.opensAs(1, "old", usual|deletes, overwritesOrMakes, goesAtClose)
	s.must(h.write("x"))
	if got, err := s.reads(1, "old"); got != "x" || err != nil {
		t.Errorf("before its close it is %q, %v", got, err)
	}
	h.close()
	s.wantServer(map[string]string{"out.obj": "done"})
	s.put("old", "old", time.Now().Add(-time.Hour))
	for end := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) { // until the list has it
		if all, err := s.lists(""); err == nil && slices.ContainsFunc(all, func(one string) bool { return strings.HasPrefix(one, "old") }) {
			break
		} else if time.Now().After(end) {
			t.Fatalf("the list never had it: %q, %v", all, err)
		}
	}
	o, _, err := s.opens(question{at: `\old`, access: usual | deletes, options: overwritesOrMakes<<24 | goesAtClose, by: s.program(3)})
	s.must(err)
	key := s.keep(o, `\old`)
	s.must(s.marks(o))
	s.put("old", "of somebody else", time.Now())
	if err := s.overwrites(o); !errors.Is(err, errBusy) {
		t.Errorf("somebody else was faster: %v", err)
	}
	s.closes(key)
	s.wantServer(map[string]string{"out.obj": "done", "old": "of somebody else"})
	s.must(s.remove(4, "old"))

	// While others read the file, it goes too, unless they have said that nobody may delete it.
	s.saves("read", "read")
	reader := s.opensAs(2, "read", readsData, opensOld, 0)
	reader.o.shares = sharesReads
	h = s.opensAs(1, "read", deletes, opensOld, goesAtClose)
	h.o.goes, h.isClosed = false, true // the driver refuses it
	h.release()
	if _, err := s.reads(1, "read"); err != nil {
		t.Errorf("a file that nobody may delete is gone: %v", err)
	}
	reader.o.shares = sharesReads | sharesDeletions
	h = s.opensAs(1, "read", deletes, opensOld, goesAtClose)
	h.close()
	if got, err := reader.readAll(); got != "read" || err != nil {
		t.Errorf("whoever has it open reads %q, %v", got, err)
	}
	reader.close()
	s.wantServer(map[string]string{"out.obj": "done"})
}

// As long as the front brings to the disk what a program has saved, Windows still counts that program. If it lets nobody delete the file, a deletion in that time is
// an error, so nothing may happen.
func TestDeletionDuringAClose(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "good"})
	h := s.opensAs(1, "file", writesData, overwrites, 0)
	h.o.shares = sharesReads
	s.must(h.write("next"))
	isIn, goesOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	slowly(t, func(string) { once.Do(func() { close(isIn); <-goesOn }) })
	closed := make(chan struct{})
	go func() { h.close(); close(closed) }()
	<-isIn
	del := s.opensAs(2, "file", deletes, opensOld, goesAtClose)
	isGone := del.o.isGone
	del.isClosed = true // the driver refuses it
	del.release()
	close(goesOn)
	<-closed
	if s.wantServer(map[string]string{"file": "next"}); isGone {
		t.Error("a deletion that ends with an error has happened")
	}
}

func TestRename(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"a": "a", "b": "b", "docs/x": "x", "docs/deep/y": "y"})
	if err := s.rename(1, "a", "b", false); wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("over a file: %v", err)
	}
	if err := s.rename(1, "a", "none/a", false); !errors.Is(err, errNoFolder) {
		t.Errorf("into a folder that is not there: %v", err)
	}
	reader, h := s.opensAs(2, "b", readsData, opensOld, 0), s.opensAs(1, "a", usual|deletes, opensOld, 0)
	s.must(h.rename("b", true))
	s.must(h.writeAt("more of a", 0))
	if got, err := reader.readAll(); got != "b" || err != nil {
		t.Errorf("whoever has the old b open reads %q, %v", got, err)
	}
	if got, err := s.reads(1, "b"); got != "more of a" || err != nil {
		t.Errorf("the new b is %q, %v", got, err)
	}
	reader.close()
	h.close()
	s.must(s.rename(1, "docs", "papers", false))
	s.saves("papers/deep/y", "why")
	if err := s.rename(1, "b", "~$b", false); !errors.Is(err, volume.ErrElsewhere) {
		t.Errorf("to a name that stays here: %v", err)
	}
	s.saves("papers/~$letter.docx", "ada")
	s.saves("papers/desktop.ini", "[.ShellClassInfo]")
	s.wantServer(map[string]string{"b": "more of a", "papers/": "", "papers/x": "x", "papers/deep/": "", "papers/deep/y": "why"})
	if got, err := s.reads(1, "papers/Desktop.ini"); got != "[.ShellClassInfo]" || err != nil {
		t.Errorf("what stays here is %q, %v", got, err)
	}
}

// A write that has failed is an error for its program at once, and the good version stays.
func TestSaveWithoutRoom(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"file": "good"})
	refuses(t, func(what, content string) error {
		if what == "write" && strings.Contains(content, "too much") {
			return volume.ErrFull
		}
		return nil
	})
	h := s.opensAs(1, "file", writesData, overwrites, 0)
	s.must(h.write("some"))
	if err := h.write("too much"); !errors.Is(err, volume.ErrFull) {
		t.Errorf("without room: %v", err)
	}
	if err := h.write("more"); !errors.Is(err, volume.ErrFull) {
		t.Errorf("after an error: %v", err)
	}
	if one, all := s.flush(h.o), s.flushes(); !errors.Is(one, volume.ErrFull) || !errors.Is(all, volume.ErrFull) {
		t.Errorf("the disk has all of it: %v, %v", one, all)
	}
	h.close()
	if left := s.left(); left["file"] != wire.ChangeIncomplete {
		t.Errorf("the list has %v", left)
	}
	if got := filesIn(t, s.root)["file"]; got != "good" {
		t.Errorf("the server has %q", got)
	}
	for _, isRoom := range []bool{true, false} {
		h = s.opensAs(1, "large", writesData|deletes, makesNew, 0)
		if err := s.setSize(h.o, 1<<50, isRoom); !errors.Is(err, volume.ErrFull) {
			t.Errorf("room for a large file: %v", err)
		}
		s.must(h.remove(true)) // as copy does it then
		h.close()
	}
	if left := s.left(); len(left) != 1 {
		t.Errorf("after that the list has %v", left)
	}
}

// While the content of a file comes that a program wants to change, its open waits only for a moment, and its writes wait for the rest.
func TestOpenOfALargeFile(t *testing.T) {
	was := openPatience
	openPatience = 200 * time.Millisecond
	t.Cleanup(func() { openPatience = was })
	hold := make(chan struct{})
	s := newSaving(t, testssh.Config{Links: testssh.Honest, OnRead: func(name string, _ int64) error {
		if strings.Contains(name, "film") {
			<-hold
		}
		return nil
	}}, map[string]string{"film": strings.Repeat("a", 100_000), "film2": "2", "other": "o"})
	began := time.Now()
	h := s.opensAs(1, "film", usual, opensOld, 0)
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the open has taken %v", took)
	}
	if h.size() != 100_000 {
		t.Errorf("meanwhile it has %d bytes", h.size())
	}
	s.must(s.rename(1, "other", "another", false))
	written := make(chan error, 1)
	go func() { written <- h.writeAt("b", 50_000) }()
	select {
	case err := <-written:
		t.Errorf("a write that did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	began = time.Now() // as copy looks whether it may write there
	probe := s.opensAs(2, "film2", writesData, opensOrMakes, 0)
	probe.close()
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("an open without the right to read has taken %v", took)
	}
	close(hold)
	s.must(<-written)
	h.close()
	s.wantServer(map[string]string{"film": strings.Repeat("a", 50_000) + "b" + strings.Repeat("a", 49_999), "film2": "2", "another": "o"})
}

// When the drive goes, what programs have closed is whole, and what they still write is not.
func TestDriveGoesWhileProgramsWrite(t *testing.T) {
	s := newSaving(t, testssh.Config{}, map[string]string{"open": "good", "closed": "good", "ends": "good"})
	h, closed, ends := s.opensAs(1, "open", writesData, overwrites, 0), s.opensAs(2, "closed", writesData, overwrites, 0), s.opensAs(3, "ends", writesData, overwrites, 0)
	temporary := s.opensAs(3, "temporary", writesData|deletes, makesNew, goesAtClose)
	for _, h := range []*handle{h, closed, ends, temporary} {
		s.must(h.write("next"))
	}
	closed.cleanUp()
	go func() {
		time.Sleep(300 * time.Millisecond)
		if _, err := s.openFor(3, "new", writesData, makesNew, 0); wire.CodeOf(err) != wire.CodeEngineStopping {
			t.Errorf("something new: %v", err)
		}
		ends.close()
		temporary.close()
	}()
	began := time.Now()
	s.lets(time.Second)
	if took := time.Since(began); took < 900*time.Millisecond || took > 2*time.Second {
		t.Errorf("it has waited for %v", took)
	}
	s.goesAway()
	left := s.left()
	if got := filesIn(t, s.root); got["closed"] != "next" || got["open"] != "good" || got["ends"] != "next" || len(got) != 3 || len(left) != 1 || left["open"] != wire.ChangeInterrupted {
		t.Errorf("the server has %v, and the list %v", got, left)
	}
}

// A program that makes a file to write it has begun with that. If it is killed before its first write, or the drive goes, nobody has said that the file is to be
// empty.
func TestNewFileBeforeItsFirstWrite(t *testing.T) {
	for _, test := range []struct {
		name   string
		access uint32
		does   func(s *saving, h *handle)
		isLeft bool
	}{
		{"it is killed", writesData, func(s *saving, h *handle) { s.somebody(7).ends(isKilled); h.close() }, true},
		{"the drive goes", writesData, func(s *saving, h *handle) { s.lets(0); s.goesAway() }, true},
		{"it closes the file", writesData, func(s *saving, h *handle) { h.close() }, false},
		{"it closes the file, and the drive goes", writesData, func(s *saving, h *handle) { h.cleanUp(); s.lets(0); s.goesAway() }, false},
		{"it wants to write nothing, and is killed", readsData, func(s *saving, h *handle) { s.somebody(7).ends(isKilled); h.close() }, false},
	} {
		for _, how := range []uint32{makesNew, overwritesOrMakes, opensOrMakes} {
			t.Run(fmt.Sprint(test.name, " ", how), func(t *testing.T) {
				t.Parallel()
				s := newSaving(t, testssh.Config{}, nil)
				test.does(s, s.opensAs(7, "new", test.access, how, 0))
				left := s.left()
				if state := left["new"]; test.isLeft != (state == wire.ChangeInterrupted) || len(left) > 1 {
					t.Errorf("the list has %v", left)
				}
				if _, isThere := filesIn(t, s.root)["new"]; isThere == test.isLeft {
					t.Errorf("it is at the server: %t", isThere)
				}
			})
		}
	}
}

// A new file that the driver could not give to its program is gone.
func TestNewFileThatNobodyGets(t *testing.T) {
	s := newSaving(t, testssh.Config{}, nil)
	h, folder := s.opensAs(1, "new", writesData, makesNew, 0), s.opensAs(1, "folder", readsData, makesNew, isForAFolder)
	h.release()
	folder.release()
	s.wantServer(map[string]string{})
	if all, err := s.lists(""); len(all) != 0 || err != nil {
		t.Errorf("there are %q, %v", all, err)
	}
	long := strings.Repeat("ü", 200)
	if h, err := s.openFor(1, long, writesData, makesNew, 0); err == nil {
		h.close()
	} else if !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Errorf("a name that is too long for the server: %v", err)
	}
}

func TestUnder(t *testing.T) {
	for _, test := range []struct {
		path, above, rest string
		isIt              bool
	}{
		{`\docs\a`, `\DOCS`, `\a`, true}, {`\docs`, `\DOCS`, "", true}, {`\docs2\a`, `\DOCS`, "", false}, {`\a`, `\A\B`, "", false}, {`\ı\x`, folded(`\ı`), `\x`, true},
	} {
		if rest, isIt := under(test.path, folded(test.above)); isIt != test.isIt || isIt && rest != test.rest {
			t.Errorf("%+v: %q, %t", test, rest, isIt)
		}
	}
}

// No program of Windows sees who can use a file at the server, so what it puts in the place of another one keeps the rights of that.
func TestNewFileKeepsTheRightsOfTheOldOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the disk of the server has to keep permissions")
	}
	s := newSaving(t, testssh.Config{}, map[string]string{"private": "1", "word": "1", "anew": "1", "script": "1", "open": "1", "late": "1", "gone": "1"})
	for name, mode := range map[string]os.FileMode{"private": 0o600, "word": 0o600, "anew": 0o640, "script": 0o755, "open": 0o644, "late": 0o600, "gone": 0o600} {
		s.must(os.Chmod(filepath.Join(s.root, name), mode))
	}
	for _, name := range []string{"private", "script", "open"} { // as most editors do it
		s.saves(name+".tmp", "2")
		s.must(s.rename(1, name+".tmp", name, true))
	}
	s.saves("~WRD.tmp", "2") // and as Word does it
	s.must(s.rename(1, "word", "~WRL.tmp", false))
	s.must(s.rename(1, "~WRD.tmp", "word", false))
	s.must(s.remove(1, "~WRL.tmp"))
	s.must(s.remove(1, "anew"))
	s.saves("anew", "2")
	s.saves("late.tmp", "2")
	if left := s.left(); len(left) > 0 {
		t.Errorf("not sent: %v", left)
	}
	s.must(s.rename(1, "late.tmp", "late", true))      // when the server has it already
	gone := s.opensAs(1, "gone", deletes, opensOld, 0) // a program opens it to empty it, and another one is faster
	o, _, err := s.opens(question{at: `\gone`, access: writesData, options: overwritesOrMakes << 24, by: s.program(2)})
	s.must(err)
	h := &handle{s: s, p: s.programs, o: o, at: `\gone`, key: s.keep(o, `\gone`), node: &fcb{handles: 1}}
	s.must(gone.remove(true))
	gone.close()
	s.must(s.overwrites(o))
	s.must(h.write("2"))
	h.close()
	s.saves("other", "2")
	s.wantServer(map[string]string{"gone": "2", "private": "2", "word": "2", "anew": "2", "script": "2", "open": "2", "late": "2", "other": "2"})
	for name, want := range map[string]os.FileMode{"private": 0o600, "word": 0o600, "anew": 0o640, "script": 0o755, "open": 0o644, "late": 0o600, "gone": 0o600} {
		if info, err := os.Stat(filepath.Join(s.root, name)); err != nil || info.Mode() != want {
			t.Errorf("%s has %v, %v", name, info.Mode(), err)
		}
	}
	if info, _ := os.Stat(filepath.Join(s.root, "other")); info.Mode()&0o044 == 0 {
		t.Skip("here all new files are private")
	}
}

// A program that does not get the content of a large file in time has an error with its write, and the next try works: the content goes on to come meanwhile.
func TestNextTryWithALargeFile(t *testing.T) {
	wasOpen, was := openPatience, waits
	openPatience, waits = 100*time.Millisecond, 700*time.Millisecond
	t.Cleanup(func() { openPatience, waits = wasOpen, was })
	hold, reads := make(chan struct{}), atomic.Int64{}
	s := newSaving(t, testssh.Config{Links: testssh.Honest, OnRead: func(name string, at int64) error {
		if strings.HasSuffix(name, "film") {
			if at == 0 {
				reads.Add(1)
			}
			<-hold
		}
		return nil
	}}, map[string]string{"film": strings.Repeat("a", 100_000)})
	h := s.opensAs(1, "film", usual, opensOld, 0)
	if err := h.writeAt("b", 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a write that waits for too long: %v", err)
	}
	close(hold)
	if _, err := h.readAll(); err != nil {
		t.Error(err)
	}
	if err := s.flush(h.o); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("what was never written is on the disk: %v", err)
	}
	h.close()
	waits = was
	time.Sleep(500 * time.Millisecond)
	before := reads.Load()
	h = s.opensAs(1, "film", usual, opensOld, 0)
	s.must(h.writeAt("b", 0))
	h.close()
	if now := reads.Load(); now != before {
		t.Errorf("the file was fetched once more: %d and %d", before, now)
	}
	s.goesAway() // which waits for nobody
	s.wantServer(map[string]string{"film": "b" + strings.Repeat("a", 99_999)})
}
