package volume

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A crowd of programs does everything at once with the same few files and folders, one of which can be a link, while the server freezes and the
// disk refuses or is slow. Everybody gets an answer in time, nobody waits for nobody, and nothing stays open.
// FILEBRIDGE_MODEL_RUNS and FILEBRIDGE_MODEL_FIRST are as for TestWriteModel.
func TestWriteCrowd(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "40"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	var opened, wrote, moved atomic.Int64
	t.Cleanup(func() {
		if all := int64(runs); (opened.Load() < 20*all || wrote.Load() < 5*all || moved.Load() < 5*all) && !t.Failed() {
			t.Errorf("only %d opens, %d writes, and %d renames and deletions have worked", opened.Load(), wrote.Load(), moved.Load())
		}
	})
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { writeCrowd(t, newWriteBench(t), seed, &opened, &wrote, &moved) })
		})
	}
}

func writeCrowd(t *testing.T, b *writeBench, seed uint64, opened, wrote, moved *atomic.Int64) {
	folders, names := []string{"d", "e", "d/f", "e/f"}, []string{"a", "b"}
	b.put("d/f/a", "0123456789")
	b.put("e/b", "0123456789")
	b.set(func() { b.delay = 20 * time.Millisecond })
	b.writeSteps.set(func() { b.links["d/f"] = seed%4 == 3 })
	// A file needs long to get to the disk for the first time, as the copy of a large one, but not an empty one.
	var isSlow atomic.Bool
	var isThere sync.Map
	b.spool.Set(func(s *testspool.Spool) {
		s.Slow = func(n int64) {
			if b.spool.Files()[n] == "" {
				return
			}
			if _, was := isThere.LoadOrStore(n, true); !was && isSlow.Load() {
				time.Sleep(time.Duration(n%5) * 4 * time.Second)
			}
		}
	})
	volumes := []Writable{b.Writable, b.volume("d")}
	var all sync.WaitGroup
	for i := range 12 {
		random := rand.New(rand.NewPCG(seed, uint64(i)))
		w, by := volumes[i%len(volumes)], program(i+1)
		all.Go(func() {
			var open []File
			for range 150 {
				time.Sleep(time.Duration(random.IntN(300)) * time.Millisecond)
				limit := 90 * time.Second // three questions to a server that is silent
				ctx, cancel := context.WithTimeout(t.Context(), limit)
				if random.IntN(4) == 0 {
					limit = time.Duration(random.IntN(200)) * time.Millisecond
					ctx, cancel = context.WithTimeout(t.Context(), limit)
				}
				begun := time.Now()
				node := func(path string) Node { return Node{Path: path, Kind: wire.Folder} }
				folder, name := node(folders[random.IntN(len(folders))]), names[random.IntN(len(names))]
				how := Access{Write: random.IntN(4) > 0, Append: random.IntN(2) == 0, Empty: random.IntN(3) == 0}
				how.Append, how.Empty = how.Append && how.Write, how.Empty && how.Write
				what := random.IntN(24)
				var disk time.Duration // that nobody ends to wait for in the core; the front does
				switch what {
				case 0, 1, 2:
					if f, err := w.Create(ctx, folder, name, how, by); err == nil {
						open = append(open, f)
						opened.Add(1)
					}
				case 3, 4:
					if n, err := w.Look(ctx, folder, name); err == nil && n.Kind == wire.File {
						if f, err := w.OpenFor(ctx, n, how, by); err == nil {
							open = append(open, f)
							opened.Add(1)
						}
					}
				case 5:
					if w.Remove(ctx, folder, name, by) == nil {
						moved.Add(1)
					}
				case 6:
					_ = w.Rename(ctx, folder, name, node(folders[random.IntN(len(folders))]), names[random.IntN(len(names))], random.IntN(3) == 0, by)
				case 7:
					if w.Rename(ctx, node(""), []string{"d", "e", "g"}[random.IntN(3)], node(""), []string{"d", "e", "g"}[random.IntN(3)], false, by) == nil {
						moved.Add(1)
					}
				case 8:
					_, _ = w.MakeFolder(ctx, node([]string{"", "d", "e"}[random.IntN(3)]), []string{"d", "e", "f"}[random.IntN(3)], 0o755, by)
				case 9:
					_ = w.RemoveFolder(ctx, node([]string{"", "d"}[random.IntN(2)]), []string{"e", "f"}[random.IntN(2)], Program{})
				case 10:
					w.Lists(folder, by)
					_, _ = w.List(ctx, folder)
				case 11:
					if n, err := w.Look(ctx, folder, name); err == nil {
						_ = w.SetMode(ctx, n, []fs.FileMode{0o600, 0o644, 0o755}[random.IntN(3)], by)
					}
				case 12:
					how := Access{Write: true, Size: new(int64(random.IntN(12)))}
					if n, err := w.Look(ctx, folder, name); err == nil && n.Kind == wire.File {
						if f, err := w.OpenFor(ctx, n, how, by); err == nil {
							_ = f.Flush()
							_ = f.Close()
							disk = time.Minute
						}
					}
				default:
					if len(open) == 0 {
						break
					}
					k := random.IntN(len(open))
					f := open[k]
					switch random.IntN(9) {
					case 0:
						_ = f.Truncate(ctx, int64(random.IntN(20)))
					case 1:
						_ = f.SetTime(ctx, time.Now())
						_ = w.SetTime(ctx, f.Node(), time.Now(), by)
						_ = w.Now(f.Node())
					case 2:
						_ = f.Sync()
						disk = time.Minute
					case 3:
						_, _ = f.ReadAt(ctx, make([]byte, 10), int64(random.IntN(20)))
					case 4, 5:
						_ = f.Flush()
						_ = f.Close()
						disk = time.Minute
						open = append(open[:k], open[k+1:]...)
					case 6:
						f.Abandon(nil)
						disk = time.Minute
						open = append(open[:k], open[k+1:]...)
					default:
						if _, _, err := f.Write(ctx, []byte("abc"), int64(random.IntN(20))+AtEnd); err == nil {
							wrote.Add(1)
						}
					}
				}
				cancel()
				if took := time.Since(begun); took > limit+disk+35*time.Second || limit < time.Second && took > limit+disk+time.Second {
					t.Errorf("step %d of program %d took %v and not %v", what, i, took, limit)
				}
			}
			for _, f := range open {
				_ = f.Close()
			}
		})
	}
	done := make(chan struct{})
	go func() {
		all.Wait()
		close(done)
	}()
	random := rand.New(rand.NewPCG(seed, 100))
	for isDone := false; !isDone; {
		select {
		case <-done:
			isDone = true
		case <-time.After(time.Second):
		}
		_, _ = b.sends()
		switch random.IntN(14) {
		case 0:
			b.freeze("")
			time.Sleep(time.Duration(random.IntN(40)) * time.Second)
			b.thaw("")
		case 1:
			broken := []string{"make", "copy", "write", "sync"}[random.IntN(4)]
			b.spool.Set(func(s *testspool.Spool) { s.Fail = func(call string, _ int64) error { return failOn(call, broken) } })
		case 2:
			b.breaksTable(true)
		case 12:
			isSlow.Store(true)
		case 13:
			b.spool.Set(func(s *testspool.Spool) { s.Most = 1 + int64(random.IntN(100)) })
		case 3, 4, 5:
			b.spool.Set(func(s *testspool.Spool) { s.Fail, s.Most = nil, 0 })
			b.breaksTable(false)
			isSlow.Store(false)
		}
	}
	b.spool.Set(func(s *testspool.Spool) { s.Fail, s.Most = nil, 0 })
	isSlow.Store(false)
	b.breaksTable(false)
	time.Sleep(20 * time.Second)
	for range 3 {
		b.send()
		time.Sleep(changes.Longest)
	}
	b.common.mu.Lock()
	defer b.common.mu.Unlock()
	w := b.common.writes
	for n, e := range w.contents {
		t.Errorf("file %d of %s is open: %d programs, placed %v, nameless %v, %v", n, e.row.At.Path, len(e.handles), e.isPlaced, e.isNameless, e.failed)
	}
	for _, e := range w.edits {
		t.Errorf("a change is left: %+v", e.row)
	}
	if len(w.readers) != 0 || len(w.places) != 0 || len(w.folders) != 0 || len(w.files) != 0 {
		t.Errorf("%d readers, %d places, %d folders and %d files are left", len(w.readers), len(w.places), len(w.folders), len(w.files))
	}
}
