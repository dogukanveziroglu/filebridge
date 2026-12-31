package spool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// saver writes files as the core does it, and notes what it was told.
type saver struct {
	*testing.T
	disk     *fakeDisk
	spool    *folder
	random   *rand.Rand
	isLate   bool // most files are large, so that their copies come later
	rows     map[int64]bool
	last     int64
	promised map[int64]saved // what has to be there, whatever happens
}

type saved struct {
	content string
	at      time.Time
}

var usual = Config{Folder: filepath.FromSlash("/state/spool"), Database: "one", Most: 1 << 30, Leave: 0}

func newSaver(t *testing.T, seed uint64) *saver {
	return &saver{T: t, disk: newFakeDisk(seed), random: rand.New(rand.NewPCG(seed, 8)), rows: map[int64]bool{}, promised: map[int64]saved{}}
}

// starts is an engine that begins, with the database cfg names.
func (s *saver) starts(cfg Config) (aside []string, err error) {
	is, first, err := open(cfg, s.disk)
	if err != nil {
		return []string{first}, err
	}
	if s.spool = is; s.isLate {
		is.atOnce, is.piece = 5, 7
	}
	var rows []int64
	for n := range s.rows {
		rows = append(rows, n)
	}
	second, err := is.Tidy(rows, s.last)
	return []string{first, second}, err
}

// keeps notes what a file has if a Sync says yes.
func (s *saver) keeps(n int64, f File, content string) {
	delete(s.promised, n)
	if f.Sync() == nil {
		s.promised[n] = saved{content, f.Time()}
	} else if f.Sync() == nil {
		s.Errorf("a Sync of file %d has failed, and the next one says yes", n)
	}
}

func (s *saver) text() string {
	return string(bytes.Repeat([]byte{byte('a' + s.random.IntN(26))}, 1+s.random.IntN(50)))
}

// any returns a file that was saved.
func (s *saver) any() int64 {
	var all []int64
	for n := range s.promised {
		all = append(all, n)
	}
	if len(all) == 0 {
		return 0
	}
	slices.Sort(all)
	return all[s.random.IntN(len(all))]
}

func (s *saver) step() {
	n, what := s.any(), s.random.IntN(6)
	if n == 0 || what == 0 { // a new file, which is perhaps closed in between
		s.last++
		n = s.last
		s.rows[n] = true
		f, err := s.spool.Make(n)
		if err != nil {
			return
		}
		one, two := s.text(), s.text()
		_, err = f.WriteAt([]byte(one), 0)
		if s.random.IntN(2) == 0 {
			f.Close()
			var openErr error
			if f, openErr = s.spool.Open(n); openErr != nil {
				return
			}
		}
		if _, appendErr := f.Append([]byte(two)); errors.Join(err, appendErr) == nil {
			s.keeps(n, f, one+two)
		}
		f.Close()
		return
	}
	was := s.promised[n]
	switch what {
	case 1: // the next version, which takes the place of this one
		s.last++
		next := s.last
		s.rows[next] = true
		f, err := s.spool.Copy(context.Background(), next, n)
		if err != nil {
			return
		}
		defer f.Close()
		more := s.text()
		if _, err := f.Append([]byte(more)); err != nil {
			return
		}
		s.keeps(next, f, was.content+more)
		if s.promised[next].content != "" {
			delete(s.promised, n)
			delete(s.rows, n)
			s.spool.Delete(n)
		}
	case 2: // the user gives it up
		delete(s.promised, n)
		delete(s.rows, n)
		s.spool.Delete(n)
	default:
		f, err := s.spool.Open(n)
		if err != nil {
			return
		}
		defer f.Close()
		delete(s.promised, n)
		switch what {
		case 3:
			s.disk.mu.Lock() // a copy can still be on its way
			at := s.disk.now.Add(-time.Hour)
			s.disk.mu.Unlock()
			err = f.SetTime(at)
		case 4:
			size := 1 + s.random.IntN(len(was.content))
			err, was.content = f.Truncate(int64(size)), was.content[:size]
		default:
			_, err = f.WriteAt([]byte("X"), int64(len(was.content)/2))
			was.content = was.content[:len(was.content)/2] + "X" + was.content[len(was.content)/2+1:]
		}
		if err == nil || what == 3 { // a time that is refused takes nothing away
			s.keeps(n, f, was.content)
		} else if f.Sync() == nil && !errors.Is(err, ErrFull) {
			s.Errorf("after %v, a Sync of file %d says yes", err, n)
		}
	}
}

func (s *saver) works() {
	for range 12 {
		s.step()
	}
}

// check looks for everything that was promised.
func (s *saver) check(when string) {
	s.Helper()
	for n, want := range s.promised {
		f, err := s.spool.Open(n)
		if err != nil {
			s.Errorf("%s: file %d is lost: %v", when, n, err)
			continue
		}
		got := make([]byte, f.Size())
		if _, err := f.ReadAt(got, 0); err != nil || string(got) != want.content || !f.Time().Equal(want.at) {
			s.Errorf("%s: file %d has %q of %v, want %q of %v (%v)", when, n, got, f.Time(), want.content, want.at, err)
		}
		f.Close()
	}
	for name := range s.disk.folders[s.spool.Folder] {
		if n := Number(name); n != 0 && !s.rows[n] {
			s.Errorf("%s: file %d has no row and is still there", when, n)
		}
		if strings.HasSuffix(name, lateMark) {
			s.Errorf("%s: the start leaves %s", when, name)
		}
	}
}

// What a Sync has promised is there, and whole, after every call that can fail, and at every moment in which the engine or the power can go.
func TestNothingIsLost(t *testing.T) {
	seeds := uint64(40)
	if testing.Short() {
		seeds = 8
	}
	for seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			run := func(how func(d *fakeDisk)) *saver {
				s := newSaver(t, seed)
				s.disk.canShare, s.isLate = seed%2 == 0, seed%4 > 1
				how(s.disk)
				if _, err := s.starts(usual); err != nil {
					s.disk.failAt = 0
					if _, err := s.starts(usual); err != nil && !s.disk.isDead {
						t.Fatalf("after a call that has failed once: %v", err)
					}
				}
				if s.spool != nil {
					s.works()
				}
				return s
			}
			first := run(func(*fakeDisk) {}).disk
			first.mu.Lock()
			calls := first.calls
			first.mu.Unlock()
			for at := 1; at <= calls; at++ {
				for name, how := range map[string]func(d *fakeDisk){
					"it fails":           func(d *fakeDisk) { d.failAt, d.failure = at, errIO },
					"the disk is full":   func(d *fakeDisk) { d.failAt, d.failure = at, syscall.ENOSPC },
					"the disk loses it":  func(d *fakeDisk) { d.loses = at },
					"the engine is dead": func(d *fakeDisk) { d.diesAt = at },
				} {
					for _, hasNoPower := range []bool{true, false} {
						if t.Failed() {
							return
						}
						s := run(how)
						when := fmt.Sprintf("%s at call %d, no power: %v", name, at, hasNoPower)
						s.disk.restart(hasNoPower)
						if _, err := s.starts(usual); err != nil {
							t.Fatalf("%s: %v", when, err)
						}
						s.check(when)
					}
				}
			}
		})
	}
}

// has reports whether a content is anywhere in the folders beside the database.
func (s *saver) has(content string) bool {
	for _, folder := range s.disk.folders {
		for _, f := range folder {
			if string(f.data) == content {
				return true
			}
		}
	}
	return false
}

// A database that begins anew, or an older one, has never heard of some files. None of them is deleted, also if the engine or the power
// goes at any moment of the start, or if the disk fails once.
func TestForeignFilesStay(t *testing.T) {
	for _, how := range []struct{ isOlder, fails bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		isOlder := how.isOlder
		for seed := range uint64(100) {
			for at := 0; ; at++ {
				s := newSaver(t, seed)
				s.isLate = seed%4 > 1
				if _, err := s.starts(usual); err != nil {
					t.Fatal(err)
				}
				s.works()
				cfg := usual
				if isOlder {
					s.last /= 2
					showsIt := false
					for n := range s.rows {
						if n > s.last {
							delete(s.rows, n)
							showsIt = showsIt || s.spool.files[n] != nil
						}
					}
					for n := range s.rows { // of what it has fetched at that time, and what a program has written into since
						if showsIt && n%2 == 0 {
							delete(s.rows, n)
						}
					}
				} else {
					cfg.Database, s.rows, s.last = "two", map[int64]bool{}, 0
				}
				s.disk.restart(true)
				if how.fails {
					s.disk.failAt, s.disk.failure = at, errIO
				} else {
					s.disk.diesAt = at
				}
				_, _ = s.starts(cfg)
				isOver := s.disk.calls < at
				if how.fails { // the user tries once more
					s.disk.failAt = 0
					if _, err := s.starts(cfg); err != nil {
						t.Fatalf("older %v, seed %d, after call %d has failed once: %v", isOlder, seed, at, err)
					}
				}
				s.disk.restart(true)
				aside, err := s.starts(cfg)
				if err != nil {
					t.Fatalf("older %v, seed %d, call %d: %v", isOlder, seed, at, err)
				}
				for n, want := range s.promised {
					if !s.has(want.content) {
						t.Errorf("older %v, seed %d, call %d: file %d is gone; aside is %q", isOlder, seed, at, n, aside)
					}
				}
				for name := range s.disk.folders[cfg.Folder] {
					if n := Number(name); n > s.last {
						t.Errorf("older %v, seed %d, call %d: file %d is in the way of the next one with this number", isOlder, seed, at, n)
					}
				}
				if at > 0 && isOver || t.Failed() {
					break
				}
			}
		}
	}
}

// The highest number can be that of a copy that was cut off. It goes, and the next start still has to know that the database is older.
func TestHalfOfACopyBesideForeignFiles(t *testing.T) {
	for _, fails := range []bool{false, true} {
		for seed := range uint64(10) {
			for at, isOver := 0, false; !isOver; at++ {
				s := newSaver(t, seed)
				if _, err := s.starts(usual); err != nil {
					t.Fatal(err)
				}
				f, err := s.spool.Make(1)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteAt([]byte("saved"), 0); err != nil {
					t.Fatal(err)
				}
				if h, err := s.spool.make(2, true, true); err != nil || s.spool.mark(2) != nil {
					t.Fatal(err)
				} else {
					h.whole.Unlock()
				}
				if err := f.Sync(); err != nil {
					t.Fatal(err)
				}
				s.disk.restart(true)
				s.last = 1 // and the older one has no row for the file
				if fails {
					s.disk.failAt, s.disk.failure = at, errIO
				} else {
					s.disk.diesAt = at
				}
				_, _ = s.starts(usual)
				isOver = at > 0 && s.disk.calls < at
				if s.disk.failAt = 0; fails { // the user tries once more
					if _, err := s.starts(usual); err != nil {
						t.Fatal(err)
					}
				}
				s.disk.restart(true)
				if _, err := s.starts(usual); err != nil {
					t.Fatal(err)
				}
				if !s.has("saved") {
					t.Fatalf("seed %d, call %d (it fails: %v): the file is gone", seed, at, fails)
				}
				for _, name := range []string{"1", "2", "2" + lateMark} {
					if s.disk.folders[usual.Folder][name] != nil {
						t.Fatalf("seed %d, call %d (it fails: %v): %s is still there", seed, at, fails, name)
					}
				}
			}
		}
	}
}

// What an engine has written and not synced can still get lost. The next one must not take it for safe.
func TestSyncAfterAnotherEngine(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	f, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("half"), 0); err != nil {
		t.Fatal(err)
	}
	s.rows[1], s.last = true, 1
	s.disk.restart(false)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	if f, err = s.spool.Open(1); err != nil {
		t.Fatal(err)
	}
	s.keeps(1, f, "half")
	if s.disk.restart(true); s.promised[1].content == "" {
		t.Fatal("the disk works, and the Sync does not")
	}
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	s.check("after the power has failed")
}

// Of two files that lose their names together, the disk tells only one.
func TestNamesThatAreLost(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	var files []File
	for n := range int64(2) {
		f, err := s.spool.Make(n + 1)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	s.disk.failAt, s.disk.failure = s.disk.calls+2, errIO // after the content comes the name
	for i := range 2 {
		if err := files[i].Sync(); !errors.Is(err, errIO) {
			t.Errorf("file %d: %v", i+1, err)
		}
		if err := files[i].Sync(); !errors.Is(err, errIO) {
			t.Errorf("file %d a second time: %v", i+1, err)
		}
	}
	if f, err := s.spool.Make(3); err != nil || f.Sync() != nil {
		t.Errorf("a new file does not work any more: %v", err)
	}
	if _, err := s.spool.Copy(context.Background(), 4, 1); !errors.Is(err, errIO) {
		t.Errorf("a copy of a broken file: %v", err)
	}
	files[0].Close()
	f, err := s.spool.Open(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); !errors.Is(err, errIO) {
		t.Errorf("after it was opened again: %v", err)
	}
}

// A Sync can come between the beginning of a write and its bytes. The next one still has something to do.
func TestSyncInTheMiddleOfAWrite(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	f, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	s.rows[1], s.last = true, 1
	early := make(chan error)
	isOver := make(chan struct{})
	s.disk.during = func(call string) {
		switch call {
		case "write": // the bytes come after everything that the early Sync does at the disk
			s.disk.during = func(string) { close(isOver) }
			go func() { early <- f.Sync() }()
			<-isOver
			for isSynced := false; !isSynced; time.Sleep(time.Millisecond) {
				s.disk.mu.Lock()
				isSynced = s.disk.folders[s.spool.Folder]["1"].isSynced
				s.disk.mu.Unlock()
			}
			s.disk.during = nil
		}
	}
	if _, err := f.WriteAt([]byte("late"), 0); err != nil {
		t.Fatal(err)
	}
	if err := <-early; err != nil {
		t.Fatal(err)
	}
	s.keeps(1, f, "late")
	if s.disk.restart(true); s.promised[1].content == "" {
		t.Fatal("the disk works, and the Sync does not")
	}
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	s.check("after the power has failed")
}

// When the name of a new file is lost, those that were there before are as safe as they were.
func TestLostNameOfANewFile(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	f, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	s.keeps(1, f, "")
	s.rows[1], s.last = true, 1
	s.disk.restart(false)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	if f, err = s.spool.Make(2); err != nil {
		t.Fatal(err)
	}
	s.disk.failAt, s.disk.failure = s.disk.calls+2, errIO
	if err := f.Sync(); !errors.Is(err, errIO) {
		t.Fatalf("the new file: %v", err)
	}
	if _, err := s.spool.Copy(context.Background(), 3, 1); err != nil {
		t.Errorf("a copy of the old one: %v", err)
	}
}

// A time that the disk does not take is an error for whoever has set it, and nothing else: the content is still whole.
func TestRefusedTime(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	f, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("whole"), 0); err != nil {
		t.Fatal(err)
	}
	was := f.Time()
	s.disk.failAt, s.disk.failure = s.disk.calls+1, syscall.EPERM
	if err := f.SetTime(was.Add(-time.Hour)); !errors.Is(err, syscall.EPERM) || !f.Time().Equal(was) {
		t.Errorf("the time is %v: %v", f.Time(), err)
	}
	if err := f.Sync(); err != nil {
		t.Errorf("the content: %v", err)
	}
}

// A copy that has failed is never taken for a whole one, also if the disk does not even delete it.
func TestHalfOfACopy(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	f, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("all of it"), 0); err != nil || f.Sync() != nil {
		t.Fatal(err)
	}
	s.disk.failAt, s.disk.failure = s.disk.calls+2, errIO // after the new name come the bytes
	s.disk.keepsAll = true
	if _, err := s.spool.Copy(context.Background(), 2, 1); !errors.Is(err, errIO) {
		t.Fatalf("the copy: %v", err)
	}
	if f, err = s.spool.Open(2); err == nil && f.Sync() == nil {
		t.Errorf("the half of a copy looks whole, with %d bytes", f.Size())
	}
}

// Nobody waits longer than needed: reads go on while the disk is busy with a Sync or a copy, and only one write keeps them away, because they
// would see the half of it.
func TestWhoWaits(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	f, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	c := s.spool.files[1]
	for name, one := range map[string]struct {
		does               func() error
		mayRead, mayChange bool
	}{
		"write": {func() error { _, err := f.WriteAt([]byte("x"), 0); return err }, false, false},
		"sync":  {f.Sync, true, true},
		"copy":  {func() error { _, err := s.spool.Copy(context.Background(), 2, 1); return err }, true, false},
	} {
		calls := 0
		s.disk.during = func(string) {
			calls++
			canRead, canChange := c.whole.TryRLock(), len(c.changing) == 0
			if canRead {
				c.whole.RUnlock()
			}
			if canRead != one.mayRead || canChange != one.mayChange {
				t.Errorf("during a %s, others can read: %v, and write: %v", name, canRead, canChange)
			}
		}
		if err := f.SetTime(s.disk.now); err != nil { // so that there is something to sync
			t.Fatal(err)
		}
		if err := one.does(); err != nil || calls == 0 {
			t.Errorf("%s: %v, after %d calls", name, err, calls)
		}
		s.disk.during = nil
	}
}

// Whoever reads while a write is on its way gets all of it.
func TestReadDuringAWrite(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	f, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("old"), 0); err != nil {
		t.Fatal(err)
	}
	read := make(chan string, 1)
	s.disk.during = func(string) {
		isBack := make(chan struct{})
		go func() {
			defer close(isBack)
			page := make([]byte, 3)
			_, _ = f.ReadAt(page, 0)
			read <- string(page)
		}()
		select {
		case <-isBack: // too early
		case <-time.After(20 * time.Millisecond):
		}
	}
	if _, err := f.WriteAt([]byte("new"), 0); err != nil {
		t.Fatal(err)
	}
	if got := <-read; got != "new" {
		t.Errorf("a reader has got %q", got)
	}
}

// A file that nobody needs, and that cannot be deleted, only takes room. The engine starts all the same, and tries again the next time.
func TestFileThatStays(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	f, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	s.last = 1
	s.disk.keepsAll = true
	if _, err := s.starts(usual); err != nil {
		t.Errorf("the start: %v", err)
	}
	s.disk.keepsAll = false
	if _, err := s.starts(usual); err != nil || len(s.disk.folders[usual.Folder]) != 1 {
		t.Errorf("then the spool has %v: %v", s.disk.folders[usual.Folder], err)
	}
}

// A file can be made while the names of others are lost. It has lost its own one then, and nobody says so a second time.
func TestNameThatIsLostWithOthers(t *testing.T) {
	s := newSaver(t, 1)
	if _, err := s.starts(usual); err != nil {
		t.Fatal(err)
	}
	first, err := s.spool.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	var second File
	s.disk.naming = func() {
		s.disk.naming = nil
		if second, err = s.spool.Make(2); err != nil {
			t.Fatal(err)
		}
		s.disk.failAt, s.disk.failure = s.disk.calls+1, errIO
	}
	if err := first.Sync(); !errors.Is(err, errIO) {
		t.Fatalf("the first one: %v", err)
	}
	if err := second.Sync(); !errors.Is(err, errIO) {
		t.Errorf("the second one: %v", err)
	}
}
