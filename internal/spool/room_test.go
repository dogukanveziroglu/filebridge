package spool

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func newRoom(t *testing.T, most, leave int64, canShare bool) (*folder, *fakeDisk) {
	t.Helper()
	d := newFakeDisk(1)
	d.size, d.canShare = 1000+int64(len("one")), canShare // with the name of the database
	s, _, err := open(Config{Folder: filepath.FromSlash("/state/spool"), Database: "one", Most: most, Leave: leave}, d)
	if err != nil {
		t.Fatal(err)
	}
	return s, d
}

func (s *folder) wantRoom(t *testing.T, when string, want int64) {
	t.Helper()
	if got := s.Room(); got != want {
		t.Errorf("%s there is room for %d, want %d", when, got, want)
	}
}

func made(t *testing.T, s *folder, n, size int64) File {
	t.Helper()
	f, err := s.Make(n)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, size), 0); err != nil {
		t.Fatal(err)
	}
	return f
}

// Another program can have a file open that nobody needs any more, and then Windows does not delete it. It goes with one of the next.
func TestFileThatSomebodyHasOpen(t *testing.T) {
	s, d := newRoom(t, 300, 100, false)
	for n := range int64(3) {
		made(t, s, n+1, 100).Close()
	}
	d.keepsAll = true
	if err := errors.Join(s.Delete(1), s.Delete(1)); err == nil {
		t.Error("it is gone")
	}
	s.wantRoom(t, "with a file that stays", 0)
	d.keepsAll = false
	if err := s.Delete(2); err != nil {
		t.Error(err)
	}
	s.wantRoom(t, "after the next one", 200)
	if f, err := s.Open(3); err != nil {
		t.Error(err)
	} else {
		f.Close()
	}
	if len(s.stays) != 0 {
		t.Errorf("%v would be deleted once more", s.stays)
	}
}

// The spool has a limit of its own, and leaves some of the disk to others. Nothing that is refused changes the file.
func TestRoom(t *testing.T) {
	s, d := newRoom(t, 300, 100, false)
	s.wantRoom(t, "at first", 300)
	f := made(t, s, 1, 200)
	s.wantRoom(t, "after a write", 100)
	if _, err := f.Append(make([]byte, 101)); !errors.Is(err, ErrFull) || f.Size() != 200 {
		t.Errorf("a write that is too long: %v, and the file has %d bytes", err, f.Size())
	}
	if err := errors.Join(f.Truncate(math.MaxInt64), f.Truncate(301)); !errors.Is(err, ErrFull) || f.Size() != 200 {
		t.Errorf("a size that is too large: %v", err)
	}
	if _, err := f.WriteAt([]byte("x"), math.MaxInt64); !errors.Is(err, ErrFull) {
		t.Errorf("a write far behind the end: %v", err)
	}
	if _, err := s.Copy(context.Background(), 2, 1); !errors.Is(err, ErrFull) || s.files[2] != nil || d.folders[s.Folder]["2"] != nil {
		t.Errorf("a copy without room: %v", err)
	}
	if _, err := f.WriteAt(make([]byte, 200), 0); err != nil {
		t.Errorf("the same bytes once more: %v", err)
	}
	if err := f.Truncate(50); err != nil {
		t.Error(err)
	}
	s.wantRoom(t, "after it was cut", 250)
	if err := f.Sync(); err != nil {
		t.Error(err)
	}
	other := made(t, s, 2, 250)
	s.wantRoom(t, "with two files", 0)
	if err := s.Delete(1); err != nil {
		t.Error(err)
	}
	s.wantRoom(t, "as long as somebody has the deleted one open", 0)
	f.Close()
	s.wantRoom(t, "after that", 50)
	other.Close()

	again, _, err := open(s.Config, d)
	if err != nil {
		t.Fatal(err)
	}
	again.wantRoom(t, "for the next engine", 50)
}

// A disk can have no limit, or tell none, as on systems that nobody has asked yet. What goes from it must not make its room so large that it
// is no number any more, or nothing could be saved for a moment.
func TestDiskWithoutALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, d := newRoom(t, 300, 0, false)
		d.says = func(int64) (int64, error) { return mostFree, nil }
		f := made(t, s, 1, 100)
		time.Sleep(2 * often)
		s.wantRoom(t, "after the disk was asked once more", 200) // it knows nothing of the file
		f.Close()
		if err := s.Delete(1); err != nil {
			t.Error(err)
		}
		s.wantRoom(t, "after the file has gone", 300)
	})
	isKnown := runtime.GOOS == "linux" || runtime.GOOS == "darwin"
	if room, err := free(t.TempDir()); err != nil || room <= 0 || room > mostFree || isKnown && room == mostFree {
		t.Errorf("this disk has %d, %v", room, err)
	}
}

// A program can write here and there into a file, as into the image of a disk. Then nobody remembers each part that is still missing, but the disk
// does not give all of them to somebody else.
func TestRoomOfAFileInManyParts(t *testing.T) {
	s, d := newRoom(t, 1<<30, 0, false)
	const size, step = 100_000, 40
	d.size = 2 * size
	f := made(t, s, 1, 1)
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	written := int64(1)
	for at := int64(step); at < size; at += step { // more often than mostEmpty
		if _, err := f.WriteAt([]byte("x"), at); err != nil {
			t.Fatal(err)
		}
		written++
	}
	const left = size - int64(len("one"))
	d.size, s.asked = 2*size+size-written, time.Time{} // the one in memory counts all of a file
	if got := s.Room(); got > left || got < left-written {
		t.Errorf("there is room for %d, want %d, or %d less at most", got, left, written)
	}
	if _, err := f.WriteAt(make([]byte, size), 0); err != nil { // all of it
		t.Fatal(err)
	}
	d.size, s.asked = 2*size, time.Time{}
	s.wantRoom(t, "when nothing is missing any more", left)
	f.Close()
}

// A copy that shares its room with the file before it counts for what changes there: then it has that alone. This needs room too.
func TestChangeOfAFileWithACopy(t *testing.T) {
	s, _ := newRoom(t, 400, 0, true)
	f := made(t, s, 1, 200)
	copied, err := s.Copy(context.Background(), 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	s.wantRoom(t, "with a copy", 200)
	if _, err := f.WriteAt(make([]byte, 150), 50); err != nil {
		t.Fatal(err)
	}
	s.wantRoom(t, "when they have only the first 50 bytes together", 50)
	if _, err := f.Append(make([]byte, 40)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, 50), 0); !errors.Is(err, ErrFull) || s.used > s.Most {
		t.Errorf("for the last 50 there is room for 10: %v, and %d of %d are used", err, s.used, s.Most)
	}
	copied.Close()
	f.Close()

	// The same if it becomes shorter, and two others have each byte of it too.
	s, _ = newRoom(t, 250, 0, true)
	f = made(t, s, 1, 200)
	for n := int64(2); n < 4; n++ {
		if copied, err = s.Copy(context.Background(), n, 1); err != nil {
			t.Fatal(err)
		}
		defer copied.Close()
	}
	if err := f.Truncate(100); !errors.Is(err, ErrFull) || f.Size() != 200 || s.used > s.Most {
		t.Errorf("a cut for which the two copies need 100 more: %v, and the file has %d bytes", err, f.Size())
	}
	if err := f.Truncate(160); err != nil {
		t.Errorf("a cut for which they need 40: %v", err)
	}
	if likes := s.files[1].likes; likes != 2 {
		t.Errorf("%d files are like it, want 2", likes)
	}
	for n := int64(2); n < 4; n++ {
		if err := s.Delete(n); err != nil {
			t.Fatal(err)
		}
	}
	copied.Close()
	f.Close()
}

// A file that is saved again and again is a copy of the one before it each time. Those that are gone need no memory any more.
func TestCopyOfACopy(t *testing.T) {
	s, _ := newRoom(t, 1000, 0, true)
	made(t, s, 1, 100).Close()
	for n := int64(2); n < 6; n++ {
		f, err := s.Copy(context.Background(), n, n-1)
		if err != nil {
			t.Fatal(err)
		}
		if like := s.files[n].like; like != s.files[n-1] {
			t.Fatalf("version %d shares nothing with the one before it", n)
		}
		f.Close()
		if err := s.Delete(n - 1); err != nil {
			t.Fatal(err)
		}
		if s.files[n].like != nil {
			t.Errorf("version %d still knows the one before it, which is gone", n)
		}
	}
	last, err := s.Copy(context.Background(), 6, 5)
	if err != nil {
		t.Fatal(err)
	}
	last.Close()
	if err := s.Delete(6); err != nil {
		t.Fatal(err)
	}
	if likes := s.files[5].likes; likes != 0 {
		t.Errorf("each write to the last one still looks for %d copies that are gone", likes)
	}
	s.wantRoom(t, "with the last one", 900)
}

// Whoever wants to make room knows how much is missing, and what each file gives back.
func TestMissingRoom(t *testing.T) {
	s, d := newRoom(t, 300, 100, true)
	missing := func(err error) (int64, bool) {
		full := new(FullError)
		if !errors.As(err, &full) || !errors.Is(err, ErrFull) {
			t.Fatalf("no error about the room: %v", err)
		}
		return full.Missing, full.OfDisk
	}
	f := made(t, s, 1, 200)
	_, tooLong := f.Append(make([]byte, 150))
	if n, _ := missing(tooLong); n != 50 {
		t.Errorf("for a write, %d bytes are missing, want 50", n)
	}
	if n, _ := missing(f.Truncate(math.MaxInt64)); n != math.MaxInt64-300 {
		t.Errorf("for the largest size, %d bytes are missing", n)
	}
	if n := s.Frees(1); n != 0 {
		t.Errorf("a file that is open frees %d", n)
	}
	f.Close()
	like, err := s.Copy(context.Background(), 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := like.Append(make([]byte, 30)); err != nil {
		t.Fatal(err)
	}
	like.Close()
	if a, b, c := s.Frees(1), s.Frees(2), s.Frees(3); a != 0 || b != 30 || c != 0 {
		t.Errorf("one that shares its room frees %d, the other one %d, and one that is not there %d", a, b, c)
	}
	d.size, s.asked = 310, time.Time{} // somebody else has filled the disk, so that it has less than it should keep
	other, err := s.Make(4)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	_, tooFull := other.Append(make([]byte, 10))
	free, _ := d.Free(s.Folder)
	if n, isOfDisk := missing(tooFull); isOfDisk || free >= s.Leave || n != 10+s.Leave-free {
		t.Errorf("on a disk with %d bytes, %d are missing", free, n)
	}
	d.size, s.asked = 1000, time.Time{}
	d.failAt, d.failure = d.calls+1, syscall.EDQUOT
	_, refused := other.Append(make([]byte, 10))
	if n, isOfDisk := missing(refused); !isOfDisk || n != 10 {
		t.Errorf("a limit for the user: %d bytes are missing, by the disk: %v", n, isOfDisk)
	}
}

// Whoever fetches a file takes all of its room at once, and the disk knows only what was written. Nobody else gets that room.
func TestRoomThatTheDiskDoesNotKnow(t *testing.T) {
	s, d := newRoom(t, 1<<40, 0, false)
	d.size = 1000
	unknown, before := int64(0), s.Room()
	want := func(when string, taken int64) {
		t.Helper()
		d.size, s.asked = 1000+unknown, time.Time{} // the one in memory counts all of a file
		s.wantRoom(t, when, before-taken)
	}
	f, err := s.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(400); err != nil {
		t.Fatal(err)
	}
	unknown = 400
	want("before anything has come", 400)
	if _, err := f.WriteAt(make([]byte, 100), 0); err != nil {
		t.Fatal(err)
	}
	unknown = 300
	want("after the first piece", 400)
	if _, err := f.WriteAt(make([]byte, 50), 500); err != nil { // and it leaves a hole
		t.Fatal(err)
	}
	unknown = 400
	want("after a write behind the end", 550)
	if err := f.Truncate(200); err != nil {
		t.Fatal(err)
	}
	unknown = 100
	want("after a cut", 200)
	for i := range int64(2 * mostEmpty) {
		if _, err := f.WriteAt(make([]byte, 1), 10_000+2*i); err != nil && !errors.Is(err, ErrFull) {
			t.Fatal(err)
		}
	}
	_ = f.Close()
	if err := s.Delete(1); err != nil {
		t.Fatal(err)
	}
	unknown = 0
	want("at the end", 0)
}

// The disk can be full before the limit is reached. A write that comes through in part is undone, so after somebody has made room the same
// one is right.
func TestFullDisk(t *testing.T) {
	s, d := newRoom(t, 5000, 100, false)
	f := made(t, s, 1, 500)
	gone := made(t, s, 2, 200)
	gone.Close()
	s.wantRoom(t, "for a disk of 1000", 200)
	d.size = 753 // somebody else has written meanwhile
	if _, err := f.Append(make([]byte, 100)); !errors.Is(err, ErrFull) || f.Size() != 500 {
		t.Fatalf("a write to a full disk: %v, and the file has %d bytes", err, f.Size())
	}
	if err := s.Delete(2); err != nil {
		t.Fatal(err)
	}
	s.wantRoom(t, "right after a file has gone", 150)
	if off, err := f.Append(make([]byte, 100)); off != 500 || err != nil || f.Size() != 600 || f.Sync() != nil {
		t.Errorf("the same write once more, at %d: %v, and the file has %d bytes", off, err, f.Size())
	}
}

// A copy that shares its room counts only for what was written since, until the file that it is like is gone.
func TestSharedRoom(t *testing.T) {
	s, d := newRoom(t, 700, 0, true)
	d.size = 1 << 30
	old := made(t, s, 1, 500)
	f, err := s.Copy(context.Background(), 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	s.wantRoom(t, "after a copy", 200)
	if _, err := f.Append(make([]byte, 50)); err != nil {
		t.Error(err)
	}
	s.wantRoom(t, "after a new line", 150)
	if _, err := old.WriteAt(make([]byte, 30), 0); err != nil {
		t.Error(err)
	}
	s.wantRoom(t, "after a write to the first", 120)
	if _, err := f.WriteAt(make([]byte, 121), 0); !errors.Is(err, ErrFull) {
		t.Errorf("a write into shared bytes without room: %v", err)
	}
	if err := errors.Join(old.Close(), s.Delete(1)); err != nil {
		t.Error(err)
	}
	s.wantRoom(t, "after the first is gone", 150)
	if err := errors.Join(f.Close(), s.Delete(2)); err != nil {
		t.Error(err)
	}
	s.wantRoom(t, "at the end", 700)
}

// A program can be ended while a large file is copied for it. Nothing is left of the copy, and its room is free again.
func TestEndedCopy(t *testing.T) {
	s, d := newRoom(t, 1<<30, 0, false)
	d.size = 1 << 40
	made(t, s, 1, 5<<20).Close()
	ctx, cancel := context.WithCancel(context.Background())
	pieces := 0
	d.during = func(call string) {
		if pieces++; call == "write" && pieces == 3 {
			cancel()
		}
	}
	if _, err := s.Copy(ctx, 2, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("the copy: %v", err)
	}
	if d.during = nil; pieces > 4 || s.files[2] != nil || d.folders[s.Folder]["2"] != nil {
		t.Errorf("after %d pieces, something is left of it", pieces)
	}
	s.wantRoom(t, "after that", 1<<30-5<<20)
}

// Whatever programs do, and whatever fails, the spool knows how much room it has. With shared room it can only think that it has less.
func TestRoomOfAll(t *testing.T) {
	for seed := range uint64(200) {
		s, d := newRoom(t, 2000, 0, seed%2 == 0)
		d.size = 1 << 30
		if seed%4 > 1 { // copies come later
			s.atOnce, s.piece = 50, 40
		}
		random := rand.New(rand.NewPCG(seed, 9))
		var open []*handle
		last := int64(0)
		for range 60 {
			if random.IntN(10) == 0 {
				d.failAt, d.failure = d.calls+1+random.IntN(3), []error{syscall.EIO, syscall.ENOSPC}[random.IntN(2)]
			}
			var f File
			err := errors.New("nothing")
			some := func() int64 { return 1 + random.Int64N(max(last, 1)) }
			switch random.IntN(8) {
			case 0:
				last++
				f, err = s.Make(last)
			case 1:
				last++
				f, err = s.Copy(context.Background(), last, some())
			case 2:
				f, err = s.Open(some())
			case 3:
				_ = s.Delete(some())
			default:
				if len(open) == 0 {
					continue
				}
				i := random.IntN(len(open))
				switch random.IntN(5) {
				case 0:
					_ = open[i].Truncate(random.Int64N(400))
				case 1:
					_ = open[i].Sync()
				case 2:
					_ = open[i].Close()
					open = slices.Delete(open, i, i+1)
				default:
					_, _ = open[i].WriteAt(make([]byte, random.IntN(300)), random.Int64N(300))
				}
			}
			if err == nil {
				open = append(open, f.(*handle))
			}
			if err == nil && f.(*handle).isAll != nil {
				<-f.(*handle).isAll // or the sizes are not certain
			}
			all := map[*content]bool{}
			for _, c := range s.files {
				all[c] = true
			}
			for _, h := range open {
				all[h.content] = true
			}
			sum, largest := int64(0), int64(0)
			for c := range all {
				sum, largest = sum+c.size, max(largest, c.size)
			}
			if s.used > sum || s.used < largest || !d.canShare && s.used != sum {
				t.Fatalf("seed %d: the files have %d bytes, the largest of them %d, and the spool counts %d", seed, sum, largest, s.used)
			}
		}
		d.failAt = 0
		for _, h := range open {
			h.Close()
		}
		for n := range last {
			if err := s.Delete(n + 1); err != nil {
				t.Fatal(err)
			}
		}
		if s.used != 0 || s.owed != 0 {
			t.Fatalf("seed %d: without a file, the spool counts %d, and %d that the disk does not know", seed, s.used, s.owed)
		}
	}
}

// Whoever makes room deletes the only copy of something. So nothing more is missing than there is, also if the disk cannot say for a moment
// how much room it has, or still says what it had before the last file has gone.
func TestDiskThatIsWrongAboutItsRoom(t *testing.T) {
	refuses := func(int64) (int64, error) { return 0, errIO }
	synctest.Test(t, func(t *testing.T) {
		s, d := newRoom(t, 1<<40, 100, false)
		made(t, s, 1, 200).Close()
		f := made(t, s, 2, 200)
		defer f.Close()
		s.wantRoom(t, "of 1000", 500)
		time.Sleep(often)
		d.says = refuses
		s.wantRoom(t, "when the disk says nothing", 500)
		if _, err := f.Append(make([]byte, 100)); err != nil {
			t.Error(err)
		}
		s.wantRoom(t, "after a write that it did not count", 400)

		time.Sleep(often)
		d.says = func(int64) (int64, error) { return 150, nil }
		missing := new(FullError)
		if _, err := f.Append(make([]byte, 100)); !errors.As(err, &missing) || missing.Missing != 50 {
			t.Errorf("without room: %v, and %d bytes are missing", err, missing.Missing)
		}
		if err := s.Delete(1); err != nil {
			t.Error(err)
		}
		if _, err := f.Append(make([]byte, 100)); err != nil {
			t.Errorf("after one file has gone: %v", err)
		}
		time.Sleep(20 * time.Second)
		s.wantRoom(t, "as long as the disk can be late", 150)
		d.says = func(int64) (int64, error) { return 0, nil } // whatever it does not know, others have taken some
		time.Sleep(often)
		s.wantRoom(t, "when the disk says less than before", 100)
		d.says = func(int64) (int64, error) { return 130, nil }
		time.Sleep(slowest)
		s.wantRoom(t, "after that, as the disk says", 30)
	})
	// At first nobody knows anything. Then nothing is written, and there is no reason to delete something.
	d := newFakeDisk(1)
	d.says = refuses
	s, _, err := open(usual, d)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	missing := new(FullError)
	if _, err := f.Append([]byte("x")); !errors.As(err, &missing) || missing.Missing < 1<<60 {
		t.Errorf("on a disk that has said nothing: %v, and %d bytes are missing", err, missing.Missing)
	}
	s.wantRoom(t, "then", 0)
	d.says, s.asked = nil, time.Time{}
	if _, err := f.Append([]byte("x")); err != nil {
		t.Errorf("as soon as it says something: %v", err)
	}
}

// A program saves every few seconds on a full disk, and each time one of the files goes that somebody has deleted. If the disk says only half a
// minute later that there is room, no file more goes than on every other disk. The same holds when a program begins its file anew.
func TestFullDiskThatIsLate(t *testing.T) {
	const saves, size = 40, 10
	for _, late := range []time.Duration{0, 5 * time.Second, 30 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			for seed := range uint64(40) {
				s, d := newRoom(t, 1<<40, 0, false)
				d.late = late
				for n := range int64(2 * saves) {
					made(t, s, n+1, size).Close()
				}
				f := made(t, s, 1000, 1000-2*saves*size)
				if seed%2 == 0 { // most files are from before the last start
					f.Close()
					var err error
					if s, _, err = open(s.Config, d); err != nil {
						t.Fatal(err)
					}
					if f, err = s.Open(1000); err != nil {
						t.Fatal(err)
					}
				}
				s.wantRoom(t, "at first", 0)
				random, gone := rand.New(rand.NewPCG(seed, 10)), int64(0)
				for i := range int64(saves) {
					time.Sleep(time.Duration(random.IntN(8000)) * time.Millisecond)
					if random.IntN(4) == 0 {
						all := f.Size()
						if err := f.Truncate(0); err != nil {
							t.Fatal(err)
						}
						time.Sleep(time.Duration(random.IntN(2000)) * time.Millisecond)
						if _, err := f.WriteAt(make([]byte, all), 0); err != nil {
							t.Fatalf("late by %v, seed %d: the same bytes have no room any more: %v", late, seed, err)
						}
					}
					_, err := f.Append(make([]byte, size))
					for ; errors.Is(err, ErrFull) && gone < 2*saves; _, err = f.Append(make([]byte, size)) {
						gone++
						if err := s.Delete(gone); err != nil {
							t.Fatal(err)
						}
					}
					if err != nil || gone != i+1 {
						t.Fatalf("late by %v, seed %d: for %d saves, %d files have gone: %v", late, seed, i+1, gone, err)
					}
				}
				f.Close()
			}
		})
	}
}

// Some files give back less than their size: those with holes, and those that share their room with others. The spool does not believe that it has
// more than the disk has, or it would take what it leaves to others.
func TestFilesThatGiveLittle(t *testing.T) {
	s, d := newRoom(t, 1<<40, 100, false)
	f := made(t, s, 1, 300)
	made(t, s, 2, 300).Close()
	made(t, s, 3, 100).Close()
	for n, holes := range map[string]int64{"1": 250, "2": 250, "3": 40} { // more of them than the spool remembers
		d.folders[s.Folder][n].holes = holes
	}
	s.asked = time.Time{}
	want := func(when string) {
		t.Helper()
		s.wantRoom(t, when, d.free()-s.Leave)
	}
	want("with holes")
	if n := s.Frees(2); n != 50 {
		t.Errorf("a file with holes frees %d", n)
	}
	if err := f.Truncate(10); err != nil {
		t.Fatal(err)
	}
	want("after one has become shorter")
	if err := errors.Join(f.Close(), s.Delete(2)); err != nil {
		t.Fatal(err)
	}
	want("after one has gone")

	var err error
	if s, _, err = open(s.Config, d); err != nil {
		t.Fatal(err)
	}
	want("for the next engine")
	if n := s.Frees(3); n != 60 {
		t.Errorf("then a file with holes frees %d", n)
	}
	if err := s.Delete(3); err != nil {
		t.Fatal(err)
	}
	want("after one from before has gone")

	for _, cannotSay := range []bool{false, true} {
		s, d = newRoom(t, 1<<40, 100, true)
		d.cannotSay = cannotSay
		made(t, s, 1, 400).Close()
		if f, err = s.Copy(t.Context(), 2, 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if s, _, err = open(s.Config, d); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"1", "2"} {
			d.folders[s.Folder][name].shared = 400
		}
		d.says = func(int64) (int64, error) { return 600, nil } // with one of them, or both
		s.wantRoom(t, "with two that share", 500)
		if err := s.Delete(1); err != nil {
			t.Fatal(err)
		}
		s.wantRoom(t, "with one of them", 500)
	}
}
