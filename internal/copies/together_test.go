package copies

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Everything at the same time, with too little room for all of it. Whatever somebody gets is right for the generation that he has asked for, and whoever reads a copy
// gets all of one version.
func TestTogether(t *testing.T) {
	b := newBench(t, func(cfg *Config) { cfg.Limits.Most = 2_000_000 })
	const folders, names = 4, 5
	content := func(path string, version int64) string {
		return strings.Repeat(fmt.Sprintf("%s %d. ", path, version), 1+int(version*7919%20_000))
	}
	entry := func(path string, version int64) wire.Entry {
		e, at := file(path, content(path, version)), savedAt.Add(time.Duration(version)*time.Second)
		e.MTime = &at
		return e
	}
	// The server and state.db, at one moment.
	var mu sync.Mutex
	generation, versions := int64(1), map[string]int64{}
	history := map[int64]map[string]int64{}
	for f := range folders {
		for n := range names {
			versions[fmt.Sprintf("f%d/n%d", f, n)] = 1
		}
	}
	look := func() (g int64, now map[string]int64) {
		mu.Lock()
		defer mu.Unlock()
		if history[generation] == nil {
			all := map[string]int64{}
			for path, version := range versions {
				all[path] = version
			}
			history[generation] = all
		}
		return generation, history[generation]
	}
	stop := make(chan struct{})
	var all sync.WaitGroup
	runs := func(seed uint64, do func(r *rand.Rand)) {
		all.Go(func() {
			r := rand.New(rand.NewPCG(seed, 9))
			for {
				select {
				case <-stop:
					return
				default:
					do(r)
				}
			}
		})
	}
	aPath := func(r *rand.Rand) (folder, path string) {
		folder = fmt.Sprintf("f%d", r.IntN(folders))
		return folder, fmt.Sprintf("%s/n%d", folder, r.IntN(names))
	}
	// Programs save, and the queue tells of it.
	runs(1, func(r *rand.Rand) {
		_, path := aPath(r)
		look()
		mu.Lock()
		generation++
		versions[path]++
		g, step := generation, Step{Generation: generation, Came: map[string]wire.Entry{path: entry(path, versions[path])}}
		mu.Unlock()
		if err := b.Follow("c_nas", g, []Step{step}); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Duration(r.IntN(10)) * time.Millisecond)
	})
	var lists, found, read int
	count := func(n *int) { mu.Lock(); *n++; mu.Unlock() }
	for i := range uint64(3) {
		runs(10+i, func(r *rand.Rand) { // look into folders
			folder, _ := aPath(r)
			began := time.Now()
			g, now := look()
			l := wire.Listing{Complete: true}
			for n := range names {
				path := fmt.Sprintf("%s/n%d", folder, n)
				l.Entries = append(l.Entries, entry(path, now[path]))
			}
			if err := b.Saw(nas(folder), "", l, began, g); err != nil {
				t.Error(err)
			}
			g, now = look()
			got, _, ok := b.List(nas(folder), "", g)
			if !ok {
				return
			}
			if count(&lists); len(got.Entries) != names {
				t.Errorf("%q has %d names", folder, len(got.Entries))
			}
			for _, e := range got.Entries {
				if want := entry(join(folder, e.Name), now[join(folder, e.Name)]); !e.MTime.Equal(*want.MTime) {
					t.Errorf("at generation %d, %s is of %v, and not of %v", g, e.Name, e.MTime, want.MTime)
				}
			}
		})
		runs(20+i, func(r *rand.Rand) { // read files at the server
			_, path := aPath(r)
			now := time.Now()
			g, versions := look()
			e, text := entry(path, versions[path]), content(path, versions[path])
			c := b.Catch(Caught{At: nas(path), Listed: e, First: Sight{e, now.Add(-time.Minute), now.Add(-time.Minute)}, Now: e, From: now, Generation: g})
			for off := 0; off < len(text); off += 30_000 {
				c.Add(int64(off), []byte(text[off:min(len(text), off+30_000)]))
			}
			if r.IntN(5) == 0 {
				c.End()
			}
			to := time.Now()
			c.Whole(to, Sight{e, time.Now(), time.Now()})
			if r.IntN(2) == 0 {
				<-c.Over()
			}
		})
		runs(30+i, func(r *rand.Rand) { // and copies
			_, path := aPath(r)
			g, now := look()
			c, ok := b.Find(nas(path), g)
			if !ok {
				return
			}
			version := int64(c.Listed.MTime.Sub(savedAt) / time.Second)
			if count(&found); version != now[path] && (version > now[path] || c.IsFirm) { // what somebody keeps stays until the new one is here
				t.Errorf("at generation %d, %s is of version %d, and not %d", g, path, version, now[path])
			}
			f, err := b.Open(c.N, g)
			if err != nil {
				if !errors.Is(err, ErrGone) {
					t.Error(err)
				}
				return
			}
			defer f.Close()
			time.Sleep(time.Duration(r.IntN(2)) * time.Millisecond)
			got, err := io.ReadAll(io.NewSectionReader(f, 0, 1<<40))
			if count(&read); err != nil || string(got) != content(path, version) {
				t.Errorf("%s has %d bytes of something else: %v", path, len(got), err)
			}
		})
	}
	runs(40, func(r *rand.Rand) { // and somebody tidies up
		folder, path := aPath(r)
		var err error
		switch r.IntN(8) {
		case 0:
			_, err = b.Free(nas(folder))
		case 1:
			err = b.Forget(nas(path))
		case 2:
			err = b.Erase(nas(folder))
		case 3:
			err = b.Keep([]wire.Location{nas(path)})
		case 4:
			b.SetLimits(Limits{Most: 500_000 + r.Int64N(2_000_000), Days: 30})
		case 5:
			err = b.Passed("c_nas", 10*time.Hour)
		case 6:
			_, err = b.Sums(nas(folder))
		case 7:
			b.evicts(r.Int64N(1_000_000), true)
		}
		if err != nil {
			t.Error(err)
		}
		time.Sleep(time.Duration(r.IntN(5)) * time.Millisecond)
	})
	time.Sleep(3 * time.Second)
	for range 60 { // on a slow computer
		mu.Lock()
		isEnough := lists >= 10 && found >= 10 && read >= 10
		mu.Unlock()
		if isEnough {
			break
		}
		time.Sleep(time.Second)
	}
	close(stop)
	all.Wait()
	b.rested()
	for range 1000 {
		b.mu.Lock()
		isQuiet := len(b.catches) == 0
		b.mu.Unlock()
		if isQuiet {
			break
		}
		time.Sleep(time.Millisecond)
	}
	b.rested()
	if b.coming != 0 || b.buffered != 0 || len(b.holds) != 0 {
		t.Errorf("%d bytes are coming, %d in memory, and %v are held", b.coming, b.buffered, b.holds)
	}
	if lists < 10 || found < 10 || read < 10 {
		t.Errorf("only %d lists, %d copies and %d reads", lists, found, read)
	}
	t.Logf("%d lists, %d copies and %d reads", lists, found, read)
}
