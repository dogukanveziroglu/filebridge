package copies

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

// costly is a store on the disk of COPIES_COST_DIR, or on that of the tests, which is in memory.
func costly(b *testing.B) *Store {
	folder := os.Getenv("COPIES_COST_DIR")
	if folder == "" {
		folder = b.TempDir()
	} else {
		var err error
		if folder, err = os.MkdirTemp(folder, "cost"); err != nil {
			b.Fatal(err)
		}
		made := folder
		b.Cleanup(func() { os.RemoveAll(made) })
	}
	folder = filepath.Join(folder, "kept")
	id, _, err := Make(folder)
	if err != nil {
		b.Fatal(err)
	}
	s, _, err := Open(Config{Folder: folder, ID: id, IsPlain: isPlainForTests, leave: 1})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })
	return s
}

// slowest says how long the slowest one of a hundred and the slowest of all took.
func slowest(b *testing.B, took []time.Duration) {
	slices.Sort(took)
	b.ReportMetric(float64(took[len(took)*99/100].Microseconds()), "µs/p99")
	b.ReportMetric(float64(took[len(took)-1].Microseconds()), "µs/max")
}

func BenchmarkSaw(b *testing.B) {
	for _, n := range []int{5, 50, 1000, 100_000} {
		for _, isSame := range []bool{true, false} {
			b.Run(fmt.Sprintf("%d,same=%t", n, isSame), func(b *testing.B) {
				s, l := costly(b), manyEntries(n)
				var took []time.Duration
				for i := 0; b.Loop(); i++ {
					if !isSame {
						*l.Entries[i%n].Size++
					}
					began := time.Now()
					if err := s.Saw(nas(fmt.Sprint("photos/", i%1000)), "", l, began, 1); err != nil {
						b.Fatal(err)
					}
					took = append(took, time.Since(began))
				}
				slowest(b, took)
			})
		}
	}
}

func BenchmarkList(b *testing.B) {
	for _, n := range []int{50, 1000, 100_000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := costly(b)
			if err := s.Saw(nas("photos"), "", manyEntries(n), time.Now(), 1); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				if _, _, ok := s.List(nas("photos"), "", 1); !ok {
					b.Fatal("nothing is there")
				}
			}
		})
	}
}

// fillsCopies puts rows into the store as if so many files were there.
func fillsCopies(b testing.TB, s *Store, n int) {
	err := s.change(func(tx *transaction, is *result) error {
		if _, err := tx.exec(insertFact, "c_nas", 1); err != nil {
			return err
		}
		for i := range n {
			folder := fmt.Sprintf("docs/%d", i/100)
			e := timed(1000, savedAt)
			e.Name = fmt.Sprintf("file %d.odt", i)
			e.Path = join(folder, e.Name)
			version, err := packVersion(folder, e, e)
			if err != nil {
				return err
			}
			if _, err := tx.exec("INSERT INTO copies VALUES (?, 'c_nas', ?, ?, 'whole', 1, 1, 1, 1, ?, 1000, ?, 1, 0, 0, ?, 1, 1, 0)", i+1, folder, e.Name, version, hex.EncodeToString(make([]byte, sha256.Size)), i+1); err != nil {
				return err
			}
		}
		is.more = int64(n) * 1000
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
}

func BenchmarkFind(b *testing.B) {
	for _, n := range []int{100, 100_000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := costly(b)
			fillsCopies(b, s, n)
			var took []time.Duration
			for i := 0; b.Loop(); i++ {
				began := time.Now()
				if _, ok := s.Find(nas(fmt.Sprintf("docs/%d/file %d.odt", i%n/100, i%n)), 1); !ok {
					b.Fatal("nothing is there")
				}
				took = append(took, time.Since(began))
			}
			slowest(b, took)
		})
		b.Run(fmt.Sprintf("%d,nothing", n), func(b *testing.B) {
			s := costly(b)
			fillsCopies(b, s, n)
			for b.Loop() {
				if _, ok := s.Find(nas("docs/1/other.odt"), 1); ok {
					b.Fatal("something is there")
				}
			}
		})
	}
}

func BenchmarkFollow(b *testing.B) {
	s := costly(b)
	fillsCopies(b, s, 100_000)
	if err := s.Saw(nas("docs/1"), "", manyEntries(100_000), time.Now(), 1); err != nil {
		b.Fatal(err)
	}
	generation := int64(1)
	for b.Loop() {
		generation++
		if err := s.Follow("c_nas", generation, []Step{{Generation: generation, Came: came(file(fmt.Sprintf("docs/1/new %d", generation), "x"))}}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkCatch is a file of a stream until it is a copy, and what of that the program waits for.
func BenchmarkCatch(b *testing.B) {
	for _, size := range []int{10_000, 1 << 20, 64 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s, content := costly(b), make([]byte, size)
			e := timed(int64(size), savedAt)
			b.SetBytes(int64(size))
			var waited time.Duration
			for b.Loop() {
				now := time.Now()
				c := s.Catch(Caught{At: nas("a"), Listed: e, First: Sight{e, now, now}, Now: e, From: now, Generation: 1})
				for off := 0; off < size; off += 128 << 10 {
					began := time.Now()
					c.Add(int64(off), content[off:min(size, off+128<<10)])
					waited += time.Since(began)
					for c.waits() > mostWaiting/2 { // as a stream that is no faster than the disk
						time.Sleep(time.Millisecond)
					}
				}
				to := time.Now()
				c.Whole(to, Sight{e, to, to})
				<-c.Over()
			}
			b.ReportMetric(float64(waited.Microseconds())/float64(b.N), "µs-waited/op")
			if _, ok := s.Find(nas("a"), 1); !ok {
				b.Error("it is not there")
			}
		})
	}
}

func (c *Catch) waits() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiting)
}

func BenchmarkRead(b *testing.B) {
	s, content := costly(b), make([]byte, 64<<20)
	e, now := timed(int64(len(content)), savedAt), time.Now()
	c := s.Catch(Caught{At: nas("a"), Listed: e, First: Sight{e, now, now}, Now: e, From: now, Generation: 1})
	for off := 0; off < len(content); off += 1 << 20 {
		c.Add(int64(off), content[off:off+1<<20])
		for c.waits() > mostWaiting/2 {
			time.Sleep(time.Millisecond)
		}
	}
	c.Whole(time.Now(), Sight{e, time.Now(), time.Now()})
	<-c.Over()
	r, err := s.Open(1, 1)
	if err != nil {
		b.Fatal(err)
	}
	defer r.Close()
	for _, size := range []int{4 << 10, 128 << 10, 1 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			b.SetBytes(int64(size))
			p := make([]byte, size)
			for i := 0; b.Loop(); i++ {
				if _, err := r.ReadAt(p, int64(i*size)%int64(len(content)-size)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	b.Run("open", func(b *testing.B) {
		for b.Loop() {
			r, err := s.Open(1, 1)
			if err != nil {
				b.Fatal(err)
			}
			r.Close()
		}
	})
}

// A folder with a million names is stored and read in some seconds, and needs no more memory than its entries have.
func TestMillionNames(t *testing.T) {
	if testing.Short() {
		t.Skip("it takes some seconds")
	}
	n := 1_000_000
	if isRace {
		n = 50_000
	}
	b := newBench(t, func(cfg *Config) { cfg.patience = time.Minute })
	l := manyEntries(n)
	memory := func() uint64 {
		var is runtime.MemStats
		runtime.ReadMemStats(&is)
		return is.TotalAlloc
	}
	before, began := memory(), time.Now()
	record, err := packListing("photos", "", l)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d names have %d bytes, %.1f for each, after %v and with %d MB", n, len(record), float64(len(record))/float64(n), time.Since(began), (memory()-before)>>20)
	before, began = memory(), time.Now()
	b.saw("photos", "", l)
	t.Logf("stored after %v, with %d MB", time.Since(began), (memory()-before)>>20)
	began = time.Now()
	b.saw("photos", "", l)
	t.Logf("the same once more after %v", time.Since(began))
	before, began = memory(), time.Now()
	got, _, ok := b.List(nas("photos"), "", 1)
	took := time.Since(began)
	t.Logf("read after %v, with %d MB", took, (memory()-before)>>20)
	if !ok || len(got.Entries) != n || got.Entries[n-1].Name != l.Entries[n-1].Name || !got.Entries[n/2].MTime.Equal(*l.Entries[n/2].MTime) {
		t.Errorf("%d names are back", len(got.Entries))
	}
	began = time.Now()
	for i := range 100 {
		b.step(Step{Gone: []string{"photos/" + l.Entries[i].Name}})
	}
	t.Logf("each of 100 steps of ours there after %v", time.Since(began)/100)
	if got, _, ok := b.List(nas("photos"), "", b.generation); !ok || len(got.Entries) != n-100 {
		t.Errorf("%d names are left", len(got.Entries))
	}
	b.wantSum()
}

// BenchmarkOpen is the start with many copies, as one file of a megabyte or ten files of a kilobyte has the same cost there.
func BenchmarkOpen(b *testing.B) {
	for _, n := range []int{1000, 100_000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := costly(b)
			fillsCopies(b, s, n)
			cfg := s.cfg
			for i := range n {
				if err := os.WriteFile(filepath.Join(cfg.Folder, fmt.Sprint(i+1)), nil, 0o600); err != nil {
					b.Fatal(err)
				}
			}
			for i := range n / 10 {
				if err := s.Saw(nas(fmt.Sprintf("docs/%d/%d", i/100, i)), "", manyEntries(10), time.Now(), 1); err != nil {
					b.Fatal(err)
				}
			}
			s.Close()
			var is runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&is)
			before, last := is.HeapAlloc, (*Store)(nil)
			for b.Loop() {
				if last != nil {
					b.StopTimer()
					last.Close()
					b.StartTimer()
				}
				var err error
				if last, _, err = Open(Config{Folder: cfg.Folder, ID: cfg.ID, IsPlain: isPlainForTests, leave: 1}); err != nil {
					b.Fatal(err)
				}
			}
			runtime.GC()
			runtime.ReadMemStats(&is)
			b.ReportMetric(float64(int64(is.HeapAlloc)-int64(before))/float64(n), "bytes/copy")
			last.Close()
		})
	}
}
