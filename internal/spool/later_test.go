package spool

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// newLate is a spool in which files count as large from 10 bytes on, with one of 40 bytes that was saved.
func newLate(t *testing.T) (s *folder, d *fakeDisk, was string) {
	t.Helper()
	s, d = newRoom(t, 1<<20, 0, false)
	d.size = 1 << 30
	s.atOnce, s.piece = 10, 4
	was = strings.Repeat("0123456789", 4)
	f, err := s.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(was), 0); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.SetTime(d.now.Add(-time.Hour)), f.Sync(), f.Close()); err != nil {
		t.Fatal(err)
	}
	return s, d, was
}

func contentOf(t *testing.T, f File) string {
	t.Helper()
	p := make([]byte, f.Size())
	if _, err := f.ReadAt(p, 0); err != nil {
		t.Fatal(err)
	}
	return string(p)
}

// Nobody waits for the copy of a large file, but for whoever wants to know that it is on the disk. In the kernel, a program that waits in a
// write holds everybody up who only wants to delete the file, and all others in the folder with him.
func TestLargeCopyComesLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d, was := newLate(t)
		at := s.files[1].at
		goes := make(chan struct{})
		var pieces atomic.Int64
		d.reading = func() {
			<-goes
			pieces.Add(1)
		}
		f, err := s.Copy(t.Context(), 2, 1)
		if err != nil {
			t.Fatal(err)
		}
		if f.Size() != 40 || !f.Time().Equal(at) {
			t.Errorf("the copy has %d bytes of %v, want 40 of %v", f.Size(), f.Time(), at)
		}
		s.wantRoom(t, "before anything was copied", 1<<20-80)
		if off, err := f.Append([]byte("new")); err != nil || off != 40 {
			t.Errorf("the first line went to %d: %v", off, err)
		}
		if _, err := f.WriteAt([]byte("XY"), 20); err != nil {
			t.Error(err)
		}
		var syncs sync.WaitGroup
		isSynced := false
		syncs.Go(func() {
			if err := f.Sync(); err != nil {
				t.Error(err)
			}
			isSynced = true
		})
		synctest.Wait()
		if isSynced || pieces.Load() != 0 {
			t.Errorf("after %d pieces, all of it is on the disk", pieces.Load())
		}
		// Whoever reads gets what he needs, and not all that comes before it.
		read := make(chan string)
		go func() {
			p := make([]byte, 4)
			_, _ = f.ReadAt(p, 32)
			read <- string(p)
		}()
		synctest.Wait()
		for got, more := "", 0; got == ""; more++ {
			synctest.Wait() // so that he gets no more pieces than he needs: the rest of the copy always waits for one more
			select {
			case got = <-read:
				if got != "2345" || more > 4 { // of 10: the one that is on its way, the one that he needs, and his own look at the copy
					t.Errorf("after %d pieces, there is %q in the middle", more, got)
				}
			default:
				goes <- struct{}{}
			}
		}
		wrote := f.Time()
		close(goes)
		syncs.Wait()
		if got, want := contentOf(t, f), was[:20]+"XY"+was[22:]+"new"; got != want || !f.Time().Equal(wrote) {
			t.Errorf("the copy has %q of %v, want %q of %v", got, f.Time(), want, wrote)
		}
		f.Close()
		synctest.Wait()
		if s.owed != 0 || s.files[1].open != 0 || s.files[2].open != 0 {
			t.Errorf("at the end %d bytes are missing, and the files are open %d and %d times", s.owed, s.files[1].open, s.files[2].open)
		}
		s.wantRoom(t, "at the end", 1<<20-83)
	})
}

// Where the disk can share a file, nothing has to be copied. But what is still missing in a file is missing in its clone too.
func TestLargeCopyOfACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d, was := newLate(t)
		goes := make(chan struct{})
		d.reading = func() { <-goes }
		first, err := s.Copy(t.Context(), 2, 1)
		if err != nil {
			t.Fatal(err)
		}
		d.canShare = true
		second, err := s.Copy(t.Context(), 3, 2)
		if err != nil {
			t.Fatal(err)
		}
		close(goes)
		_, one := first.WriteAt([]byte("one"), 0)
		_, two := second.Append([]byte("two"))
		if err := errors.Join(one, two, first.Sync(), second.Sync()); err != nil {
			t.Fatal(err)
		}
		if one, two := contentOf(t, first), contentOf(t, second); one != "one"+was[3:] || two != was+"two" {
			t.Errorf("the copies have %q and %q", one, two)
		}
		errs := errors.Join(first.Close(), second.Close())
		if errs != nil {
			t.Error(errs)
		}
	})
}

// If something is wrong with the rest of a copy, no Sync ever says yes, and nobody gets zeros in its place. The room is free again when it is
// deleted.
func TestLargeCopyThatFails(t *testing.T) {
	for name, breaks := range map[string]func(s *folder, d *fakeDisk){
		"the disk":   func(_ *folder, d *fakeDisk) { d.failAt, d.failure = d.calls+2, errIO },
		"the end":    func(s *folder, _ *fakeDisk) { s.files[1].lets(5, math.MaxInt64) }, // as somebody who makes the first one shorter
		"no more":    func(_ *folder, d *fakeDisk) { d.failAt, d.failure = d.calls+1, syscall.ENOSPC },
		"the engine": func(_ *folder, d *fakeDisk) { d.isDead = true },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, d, _ := newLate(t)
				goes := make(chan struct{})
				d.reading = func() { <-goes }
				f, err := s.Copy(t.Context(), 2, 1)
				if err != nil {
					t.Fatal(err)
				}
				breaks(s, d)
				close(goes)
				if err := f.Sync(); err == nil || f.Sync() == nil || errors.Is(err, ErrCut) != (name == "the end") {
					t.Errorf("a Sync says %v", err)
				}
				p := make([]byte, 40)
				if n, err := f.ReadAt(p, 0); err == nil {
					t.Errorf("somebody reads %q", p[:n])
				}
				if _, err := f.Append([]byte("x")); err == nil {
					t.Error("somebody can write to it")
				}
				d.isDead = false
				if err := errors.Join(f.Close(), s.Delete(2), s.Delete(1)); err != nil {
					t.Error(err)
				}
				synctest.Wait()
				if s.used != 0 || s.owed != 0 {
					t.Errorf("without a file, the spool counts %d, and %d are missing", s.used, s.owed)
				}
			})
		})
	}
}

// Without room, nothing is left of a copy. Whoever has made some can do the same once more.
func TestLargeCopyWithoutRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d, was := newLate(t)
		s.Most = 60
		if _, err := s.Copy(t.Context(), 2, 1); !errors.Is(err, ErrFull) || len(d.folders[s.Folder]) != 2 {
			t.Errorf("without room: %v, and the spool has %v", err, d.folders[s.Folder])
		}
		s.Most = 100
		f, err := s.Copy(t.Context(), 2, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil || contentOf(t, f) != was {
			t.Errorf("with room: %v", err)
		}
		f.Close()
	})
}

// The disk says only at the next Sync that it has lost something. If that is the one of the file from which the copy comes, the copy hears of it.
func TestLargeCopyOfWhatIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d, _ := newLate(t)
		from, err := s.Open(1)
		if err != nil {
			t.Fatal(err)
		}
		d.loses = d.calls + 1
		if _, err := from.WriteAt([]byte("XX"), 5); err != nil {
			t.Fatal(err)
		}
		f, err := s.Copy(t.Context(), 2, 1)
		if err == nil {
			err = f.Sync()
		}
		if !errors.Is(err, ErrMissing) || !errors.Is(err, errIO) {
			t.Errorf("the copy says %v", err)
		}
		_ = errors.Join(from.Close(), f.Close())
	})
}

// A file of which something is missing takes less room on the disk than it will. Nobody else gets that room.
func TestLargeCopyKeepsItsRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d, _ := newLate(t)
		s.Most = 1 << 40
		s.asked = time.Time{}
		before := s.Room()
		goes := make(chan struct{})
		d.reading = func() { <-goes }
		f, err := s.Copy(t.Context(), 2, 1)
		if err != nil {
			t.Fatal(err)
		}
		d.size += 40 // as a disk that knows only what was written
		s.asked = time.Time{}
		s.wantRoom(t, "before anything was copied", before-40)
		d.size -= 40
		close(goes)
		if err := f.Sync(); err != nil {
			t.Error(err)
		}
		s.asked = time.Time{}
		s.wantRoom(t, "when all of it is there", before-40)
		f.Close()
	})
}

// The engine can end before all of a copy is there. Then nobody finds a file that has zeros in the middle. After a Sync has said yes, all of it
// is there, also if the power fails right after that.
func TestLargeCopyAfterACrash(t *testing.T) {
	for _, hasNoPower := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, d, was := newLate(t)
			goes := make(chan struct{})
			d.reading = func() { <-goes }
			f, err := s.Copy(t.Context(), 2, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Append([]byte("new")); err != nil {
				t.Fatal(err)
			}
			goes <- struct{}{}
			synctest.Wait()
			d.restart(hasNoPower)
			close(goes)
			synctest.Wait()
			starts := func(last int64) *folder {
				t.Helper()
				next, _, err := open(s.Config, d)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := next.Tidy([]int64{1, 2, 3}, last); err != nil {
					t.Fatal(err)
				}
				next.atOnce, next.piece = 10, 4
				return next
			}
			next := starts(2)
			if f, err := next.Open(2); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("somebody finds %q: %v", contentOf(t, f), err)
			}
			if names := d.folders[s.Folder]; len(names) != 2 {
				t.Errorf("the spool has %v", names)
			}
			if f, err = next.Copy(t.Context(), 3, 1); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			d.restart(hasNoPower)
			if f, err = starts(3).Open(3); err != nil || contentOf(t, f) != was {
				t.Errorf("what was saved is not there: %v", err)
			}
		})
	}
}

// What nobody needs any more is not copied to its end.
func TestLargeCopyThatNobodyNeeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d, _ := newLate(t)
		goes := make(chan struct{})
		var pieces atomic.Int64
		d.reading = func() {
			<-goes
			pieces.Add(1)
		}
		f, err := s.Copy(t.Context(), 2, 1)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := errors.Join(s.Delete(2), f.Close()); err != nil {
			t.Fatal(err)
		}
		close(goes)
		synctest.Wait()
		if n := pieces.Load(); n > 1 {
			t.Errorf("%d pieces were copied", n)
		}
		s.wantRoom(t, "after that", 1<<20-40)
	})
}

// Whatever programs do with a file and its copies while these are on their way, each has what it would have on a disk.
func TestLargeCopiesTogether(t *testing.T) {
	for seed := range uint64(300) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			s, d, was := newLate(t)
			d.canShare = seed%3 == 0
			random := rand.New(rand.NewPCG(seed, 11))
			var slow sync.Mutex
			slowRandom := rand.New(rand.NewPCG(seed, 12))
			d.reading = func() {
				slow.Lock()
				pause := time.Duration(slowRandom.IntN(3)) * 20 * time.Microsecond
				slow.Unlock()
				time.Sleep(pause)
			}
			first, err := s.Open(1)
			if err != nil {
				t.Fatal(err)
			}
			files, want := []File{first}, []string{was}
			for range 60 {
				i := random.IntN(len(files))
				f, is := files[i], want[i]
				switch random.IntN(8) {
				case 0:
					if len(files) == 5 {
						break
					}
					c, err := s.Copy(context.Background(), int64(len(files)+1), int64(i+1))
					if err != nil {
						t.Fatal(err)
					}
					files, want = append(files, c), append(want, is)
				case 1:
					size := max(len(is)-random.IntN(10), 11)
					if len(is) > size {
						if err := f.Truncate(int64(size)); err != nil {
							t.Fatal(err)
						}
						want[i] = is[:size]
					}
				case 2:
					if err := f.Sync(); err != nil {
						t.Fatal(err)
					}
				case 3:
					if _, err := f.Append([]byte("end")); err != nil {
						t.Fatal(err)
					}
					want[i] += "end"
				case 4, 5:
					off, more := random.IntN(len(is)), strings.Repeat(string(rune('a'+random.IntN(26))), 1+random.IntN(9))
					if _, err := f.WriteAt([]byte(more), int64(off)); err != nil {
						t.Fatal(err)
					}
					want[i] = is[:off] + more + is[min(len(is), off+len(more)):]
				default:
					off := random.IntN(len(is))
					p := make([]byte, 1+random.IntN(len(is)-off))
					if _, err := f.ReadAt(p, int64(off)); err != nil || string(p) != is[off:off+len(p)] {
						t.Fatalf("file %d has %q at %d, want %q: %v", i+1, p, off, is[off:off+len(p)], err)
					}
				}
			}
			times := make([]time.Time, len(files))
			for i, f := range files {
				if got := contentOf(t, f); got != want[i] {
					t.Errorf("file %d has %q, want %q", i+1, got, want[i])
				}
				times[i] = f.Time()
				if err := errors.Join(f.Sync(), f.Close()); err != nil {
					t.Error(err)
				}
			}
			for i, at := range times {
				is := d.folders[s.Folder][fmt.Sprint(i+1)]
				if string(is.kept) != want[i] || !is.keptAt.Equal(at) {
					t.Errorf("on the disk file %d has %q of %v, want %q of %v", i+1, is.kept, is.keptAt, want[i], at)
				}
			}
			if len(d.folders[s.Folder]) != len(files)+1 {
				t.Errorf("the spool has %v", d.folders[s.Folder])
			}
		})
	}
}

// If the list of files is gone too, only whole ones are kept for the user.
func TestLargeCopyInAnotherDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d, was := newLate(t)
		goes := make(chan struct{})
		d.reading = func() { <-goes }
		if _, err := s.Copy(t.Context(), 2, 1); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		d.restart(false)
		close(goes)
		synctest.Wait()
		cfg := s.Config
		cfg.Database = "two"
		_, aside, err := open(cfg, d)
		if err != nil {
			t.Fatal(err)
		}
		if files := d.folders[aside]; len(files) != 1 || files["1"] == nil || string(files["1"].data) != was {
			t.Errorf("the user finds %v", files)
		}
	})
}

// The disk can lose that a mark has gone, together with the names of other files, and it says so only once. If a Sync says yes all the same, the
// next start would delete the file with its mark.
func TestMarkThatComesBack(t *testing.T) {
	s, d, was := newLate(t)
	goes := make(chan struct{})
	d.reading = func() { <-goes }
	f, err := s.Copy(t.Context(), 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	isSynced := make(chan struct{})
	d.removed = func(path string) {
		if path != s.path(2)+lateMark {
			return
		}
		var once sync.Once
		d.naming = func() {
			once.Do(func() {
				d.mu.Lock()
				d.failAt, d.failure = d.calls+1, errIO
				d.mu.Unlock()
			})
		}
		go func() {
			defer close(isSynced)
			if other, err := s.Make(3); err != nil {
				t.Error(err)
			} else {
				_ = other.Sync()
			}
		}()
		select {
		case <-isSynced:
		case <-time.After(20 * time.Millisecond): // it has to wait
		}
	}
	close(goes)
	err = f.Sync()
	<-isSynced
	if err != nil {
		return // whoever has written it knows
	}
	d.removed, d.naming = nil, nil
	d.restart(true)
	next, _, err := open(s.Config, d)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := next.Open(2); err != nil || contentOf(t, f) != was {
		t.Errorf("a Sync has said yes, and then: %v", err)
	}
}

// The disk can lose the mark of a copy together with the name of another file, before the copy has its own. Nobody would hear of that, and after
// a failure of the power, the half of a file would look whole.
func TestMarkThatIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d, _ := newLate(t)
		other, err := s.Make(3)
		if err != nil {
			t.Fatal(err)
		}
		d.made = func(path string) {
			if path == s.path(2)+lateMark {
				d.made = nil
				d.failAt, d.failure = d.calls+2, errIO // after the content comes the name
				if err := other.Sync(); !errors.Is(err, errIO) {
					t.Errorf("the disk loses the names: %v", err)
				}
			}
		}
		goes := make(chan struct{})
		d.reading = func() { <-goes }
		_, copied := s.Copy(t.Context(), 2, 1)
		if last, err := s.Make(4); err != nil || last.Sync() != nil {
			t.Fatalf("the disk works again: %v", err)
		}
		d.restart(true)
		close(goes)
		synctest.Wait()
		next, _, err := open(s.Config, d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := next.Tidy([]int64{1, 2, 3, 4}, 4); err != nil {
			t.Fatal(err)
		}
		if f, err := next.Open(2); err == nil {
			t.Errorf("the half of a copy (%v) looks whole, with %d bytes", copied, f.Size())
		}
	})
}

// Somebody can know the number of a copy before that has its content, and must not take it for an empty file, or for one that is on the disk.
func TestCopyThatWasJustMade(t *testing.T) {
	for _, isLarge := range []bool{false, true} {
		s, d, was := newLate(t)
		from, err := s.open(1)
		if err != nil {
			t.Fatal(err)
		}
		h, err := s.make(2, true, isLarge)
		if err != nil {
			t.Fatal(err)
		}
		f, err := s.Open(2)
		if err != nil {
			t.Fatal(err)
		}
		size, synced := make(chan int64, 1), make(chan error, 1)
		go func() { size <- f.Size() }()
		go func() { synced <- f.Sync() }()
		select {
		case n := <-size:
			t.Fatalf("it has %d bytes", n)
		case err := <-synced:
			t.Fatalf("it is on the disk: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if isLarge {
			goes := make(chan struct{})
			d.reading = func() { <-goes }
			err = h.follows(from)
			select {
			case err := <-synced:
				t.Fatalf("it is on the disk (%v), and nothing was copied yet", err)
			case <-time.After(20 * time.Millisecond):
			}
			close(goes)
		} else {
			err = h.fill(t.Context(), from)
			close(h.isAll)
		}
		if n, syncErr := <-size, <-synced; err != nil || n != int64(len(was)) || syncErr != nil || contentOf(t, f) != was {
			t.Errorf("then it has %d bytes: %v, %v", n, err, syncErr)
		}
	}
}

// What is missing in a file is the same as in a list of all of its bytes. With very many parts, a write does not go through all of them.
func TestManyParts(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 13))
	for range 200 {
		const size = 60
		isMissing := make([]bool, size)
		for i := range isMissing {
			isMissing[i] = true
		}
		all := []span{{0, size}}
		for range 30 {
			from := random.Int64N(size)
			to := from + 1 + random.Int64N(size-from)
			var want int64
			for i := from; i < to; i++ {
				if isMissing[i] {
					want++
				}
			}
			if got := length(within(all, from, to)); got != want {
				t.Fatalf("%v has %d bytes from %d to %d, want %d", all, got, from, to, want)
			}
			if to-from > 8 {
				continue
			}
			for i := from; i < to; i++ {
				isMissing[i] = false
			}
			all = without(all, from, to)
			last := int64(-1)
			for _, is := range all {
				if is.from <= last || is.from >= is.to || slices.Contains(isMissing[is.from:is.to], false) {
					t.Fatalf("without %d to %d: %v", from, to, all)
				}
				last = is.to
			}
		}
	}

	const parts, writes = 50_000, 1000
	var all []span
	for i := range int64(parts) {
		all = append(all, span{10 * i, 10*i + 9})
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := range int64(writes) {
		all = without(all, 10*parts/2+10*i, 10*parts/2+10*i+5)
	}
	if runtime.ReadMemStats(&after); after.TotalAlloc-before.TotalAlloc > writes*parts {
		t.Errorf("each of %d writes needs %d bytes for %d parts", writes, (after.TotalAlloc-before.TotalAlloc)/writes, parts)
	}
}
