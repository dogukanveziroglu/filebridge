package volume

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Programs read through two volumes while files change, connections are lost, disks are away, lists lack something and the server freezes, all of
// that at random. Every answer has to be right for
// some moment not long ago, or it is an error. And nobody waits for longer than the design says.
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestCoreModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "30"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	var good atomic.Int64
	t.Cleanup(func() {
		if good.Load() < int64(200*runs) && !t.Failed() {
			t.Errorf("only %d answers in %d runs", good.Load(), runs)
		}
	})
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { coreModel(t, seed, &good) })
		})
	}
}

// coreHistory is everything that the server has had.
type coreHistory struct {
	mu       sync.Mutex
	contents map[string]string   // by path, size and time
	sizes    map[string][]string // by path and size
	twice    map[string]bool     // where two contents had the same
	names    map[string][]coreAt // by folder
	// shown has for a file, by its volume and path, since when the newest one is there that a complete list had. No later answer may be older.
	shown map[string]time.Time
}

type coreAt struct {
	since  time.Time
	names  string
	isLost bool // lists are not complete
}

// lacks reports whether a name was not there.
func (at coreAt) lacks(name string) bool { return !slices.Contains(strings.Fields(at.names), name) }

func (h *coreHistory) key(path string, size int64, mtime *time.Time) string {
	if mtime == nil {
		return fmt.Sprintf("%s %d", path, size)
	}
	return fmt.Sprintf("%s %d %v", path, size, mtime.UnixNano())
}

func coreModel(t *testing.T, seed uint64, good *atomic.Int64) {
	random := rand.New(rand.NewPCG(seed, 0))
	b := newCoreBench(t, "")
	b.room = Room{Connection: "c_1", Streams: 1 + random.IntN(8), Lists: 1 + random.IntN(4)}
	if random.IntN(3) == 0 {
		b.room.IsLimited, b.room.Together = true, 1+random.IntN(b.room.Streams+b.room.Lists)
	}
	b.delay, b.isEarly = time.Duration(random.IntN(400))*time.Millisecond, random.IntN(2) == 0
	h := &coreHistory{contents: map[string]string{}, sizes: map[string][]string{}, twice: map[string]bool{}, names: map[string][]coreAt{}, shown: map[string]time.Time{}}
	folders := []string{"d0", "d1", "d1/d2", "d3"}
	b.common.files = topped{b.coreServer, &Service{tops: map[wire.Location]int{{Connection: "c_1"}: 1, {Connection: "c_1", Path: "d1"}: 1}}}
	away := map[string]func(){} // folders that are links to a disk which is missing, and what brings it back
	isAway := func(path string) bool {
		for folder := range away {
			if isIn(path, folder) {
				return true
			}
		}
		return false
	}

	// note writes down what the server has. For what is away, it has no answer. The caller holds the lock of the server.
	note := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, folder := range folders {
			if isAway(folder) {
				continue
			}
			var names []string
			for path := range b.files {
				if dir, name := split(path); dir == folder {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			h.names[folder] = append(h.names[folder], coreAt{time.Now(), strings.Join(names, " "), b.lost[folder] != ""})
		}
	}
	write := func(path string) {
		data := coreBytes(random.IntN(3)*200<<10+random.IntN(700<<10), random.Uint64())
		if random.IntN(4) == 0 {
			data = coreBytes(5000, random.Uint64()) // the same size as others
		}
		mtime := time.Now().Truncate(time.Second)
		key := h.key(path, int64(len(data)), &mtime)
		h.mu.Lock()
		h.twice[key] = h.contents[key] != ""
		h.contents[key] = data
		h.sizes[h.key(path, int64(len(data)), nil)] = append(h.sizes[h.key(path, int64(len(data)), nil)], data)
		h.mu.Unlock()
		b.files[path] = &coreFile{kind: wire.File, data: []byte(data), mtime: &mtime}
		switch random.IntN(10) {
		case 0, 1:
			rough := mtime.Truncate(time.Minute)
			b.files[path].listed = &rough
		case 2, 3:
			b.files[path].listed = &time.Time{}
		}
		b.files[path].noSize = random.IntN(8) == 0
	}
	var paths []string
	for _, folder := range folders {
		b.put(folder+"/", "")
		for i := range 4 {
			paths = append(paths, fmt.Sprintf("%s/f%d", folder, i))
		}
	}
	b.set(func() {
		for _, path := range paths {
			write(path)
		}
		note()
	})
	outer, inner := coreTop{b.View, ""}, coreTop{b.view("d1"), "d1"}
	for _, folder := range folders { // nobody can miss what was never in a complete list
		for _, v := range []coreTop{outer, inner} {
			if !isIn(folder, v.top) {
				continue
			}
			if _, err := v.List(t.Context(), v.dir(folder)); err != nil {
				t.Fatal(err)
			}
		}
	}

	ctx, stop := context.WithCancel(t.Context())
	var all sync.WaitGroup
	all.Go(func() { // the server
		for ctx.Err() == nil {
			time.Sleep(time.Duration(random.IntN(4000)) * time.Millisecond)
			at := append(slices.Clone(folders), "")[random.IntN(len(folders)+1)]
			path := paths[random.IntN(len(paths))]
			what := random.IntN(40)
			if what == 25 && at != "" && !isAway(at) && len(away) == 0 {
				away[at] = b.goes(at, true)
			}
			if what > 28 {
				for folder, back := range away {
					back()
					delete(away, folder)
				}
			}
			b.set(func() {
				switch {
				case what < 15 && isAway(path):
				case what < 15:
					write(path)
				case what < 18:
					delete(b.files, path)
				case what < 20:
					b.drops += 1 + random.IntN(3)
				case what == 20:
					b.down = errCoreDown
				case what == 21 && b.hangs[at] == nil:
					b.hangs[at] = make(chan struct{})
				case what < 24 && b.hangs[path] == nil:
					b.hangs[path] = make(chan struct{})
				case what == 24 || what == 26 || what == 27:
					b.lost[at] = "something"
					salt := random.Uint64()
					b.skips = func(path string) bool { return crc32.ChecksumIEEE(fmt.Append(nil, salt, path))%3 == 0 }
				case what == 28:
					b.fails[at] = wire.Errorf(wire.CodeRemoteDenied, "nobody may list it")
				case what > 28:
					b.down = nil
					clear(b.lost)
					clear(b.fails)
					for path, hangs := range maps.Clone(b.hangs) {
						switch { // or the requests from before get no answer
						case what > 34:
							close(hangs)
						case what > 31:
							time.AfterFunc(time.Duration(random.IntN(90))*time.Second, func() { close(hangs) })
						}
						delete(b.hangs, path)
					}
				}
				note()
			})
			// The gate finds out by itself that nobody is there.
			var reason *wire.ErrorPayload
			b.set(func() {
				if b.down != nil {
					reason = &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "the gate is shut"}
				}
			})
			b.gates.shut(reason)
		}
	})
	for i := range 10 {
		random := rand.New(rand.NewPCG(seed, uint64(i+1)))
		all.Go(func() {
			for range 60 {
				time.Sleep(time.Duration(random.IntN(2000)) * time.Millisecond)
				ctx, cancel, limit := t.Context(), context.CancelFunc(func() {}), 90*time.Second
				if random.IntN(6) == 0 {
					limit = time.Duration(random.IntN(1000)) * time.Millisecond
					ctx, cancel = context.WithTimeout(ctx, limit)
				}
				path := paths[random.IntN(len(paths))]
				v := outer
				if isIn(path, inner.top) && random.IntN(2) == 0 {
					v = inner
				}
				begun := time.Now()
				var err error
				if random.IntN(3) == 0 {
					err = h.checksList(ctx, v, path)
				} else {
					err = h.checksFile(ctx, v, path, random)
				}
				cancel()
				if took := time.Since(begun); took > 5*limit { // which is for each call, and here are up to five of them
					t.Errorf("it took %v and not %v: %v", took, limit, err)
				}
				if wrong := (*coreWrong)(nil); errors.As(err, &wrong) {
					t.Error(err)
				}
				if err == nil {
					good.Add(1)
				}
			}
		})
	}
	go func() {
		time.Sleep(100 * time.Second)
		b.common.Forget()
		time.Sleep(30 * time.Second)
		b.common.Sleep(true)
		time.Sleep(5 * time.Second)
		b.common.Sleep(false)
	}()
	time.Sleep(3 * time.Minute)
	stop()
	all.Wait()
	time.Sleep(3 * time.Minute)
	b.set(func() {
		if b.room.IsLimited && b.together > b.room.Together {
			t.Errorf("%+v: %d streams and lists", b.room, b.together)
		}
		if b.most > b.room.Streams || b.listed > b.room.Lists {
			// A call for which nobody waits does not count, and with a server that freezes there are some.
			if b.most > b.room.Streams+20 || b.listed > b.room.Lists+20 {
				t.Errorf("%+v: %d streams and %d lists", b.room, b.most, b.listed)
			}
		}
	})
}

type coreWrong struct{ text string }

func (w *coreWrong) Error() string { return w.text }

func wrong(format string, args ...any) error { return &coreWrong{fmt.Sprintf(format, args...)} }

// coreTop is a volume that shows a folder of the server.
type coreTop struct {
	View
	top string
}

// dir returns the node of a folder, by its path at the server.
func (v coreTop) dir(path string) Node {
	return Node{Kind: wire.Folder, Path: strings.TrimPrefix(strings.TrimPrefix(path, v.top), "/")}
}

// checksList lists the folder of a path.
func (h *coreHistory) checksList(ctx context.Context, v coreTop, path string) error {
	dir, _ := split(path)
	before := h.shownBy(v)
	list, err := v.List(ctx, v.dir(dir))
	if isCode(err, wire.CodePathNotFound) {
		return wrong("the folder %s was always there: %v", dir, err)
	}
	if err != nil {
		return err
	}
	got := map[string]bool{"f0": false, "f1": false, "f2": false, "f3": false}
	for _, n := range list {
		got[n.Name] = true
		h.shows(v, join(dir, n.Name), n.Node)
	}
	for name, isThere := range got { // one by one, because an open can have found out that one of them is gone
		var since time.Time
		if !isThere {
			since = before[join(dir, name)]
		}
		if !h.was(dir, since, coreLongest, func(at coreAt) bool { return at.lacks(name) != isThere }) {
			return wrong("in the list of %s, it is wrong that %s is there: %v", dir, name, isThere)
		}
	}
	return nil
}

// shows notes that a complete list had a file.
func (h *coreHistory) shows(v coreTop, path string, n Node) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if key := v.top + ":" + path; n.MTime != nil && n.MTime.After(h.shown[key]) {
		h.shown[key] = *n.MTime
	}
}

// shownBy returns what a volume has shown so far, by path.
func (h *coreHistory) shownBy(v coreTop) map[string]time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	all := map[string]time.Time{}
	for key, since := range h.shown {
		if path, is := strings.CutPrefix(key, v.top+":"); is {
			all[path] = since
		}
	}
	return all
}

// coreLongest is how old an answer can be.
const coreLongest = coreUnhurried + longestList

// was reports whether something was true for a folder not longer ago than that, and not only before a moment.
func (h *coreHistory) was(dir string, since time.Time, longest time.Duration, is func(at coreAt) bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.names[dir]
	for i, at := range all {
		if i+1 < len(all) && (time.Since(all[i+1].since) > longest || all[i+1].since.Before(since)) {
			continue
		}
		if is(at) {
			return true
		}
	}
	return false
}

// hasAll reports whether one version of a file has had all these parts. It does not say no if two versions had the same size and time.
func (h *coreHistory) hasAll(path, key string, parts map[int64]string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, data := range h.sizes[key] {
		isIt := true
		for off, part := range parts {
			isIt = isIt && strings.HasPrefix(data[off:], part)
		}
		if isIt {
			return true
		}
	}
	for key, isTwice := range h.twice {
		if isTwice && strings.HasPrefix(key, path+" ") {
			return true
		}
	}
	return false
}

// checksFile looks for a file, opens it and reads some parts of it.
func (h *coreHistory) checksFile(ctx context.Context, v coreTop, path string, random *rand.Rand) error {
	dir, name := split(path)
	before := h.shownBy(v)[path]
	n, err := v.Look(ctx, v.dir(dir), name)
	lacks := func(at coreAt) bool { return at.lacks(name) }
	if isCode(err, wire.CodePathNotFound) && !h.was(dir, before, coreLongest, lacks) &&
		// If the last complete list did not have it, those after it that are not complete say nothing about it.
		!(h.was(dir, before, time.Hour, lacks) && h.was(dir, time.Time{}, coreLongest, func(at coreAt) bool { return at.isLost })) {
		return wrong("%s was always there, or since %v", path, before)
	}
	if err != nil {
		return err
	}
	r, err := v.Open(ctx, n)
	if err != nil {
		return err
	}
	defer r.Close()
	h.mu.Lock()
	key := h.key(path, n.Size, n.MTime)
	want, isKnown := h.contents[key]
	h.mu.Unlock()
	if !isKnown && n.MTime != nil { // the list has only minutes, and the open could not ask for lack of a place
		_, err := r.ReadAt(ctx, make([]byte, 1), 0)
		if err == nil {
			return wrong("%s was never like %s, and can be read", path, key)
		}
		return err
	}
	parts := map[int64]string{}
	for range 1 + random.IntN(3) {
		if _, isEnded := ctx.Deadline(); !isEnded && random.IntN(2) == 0 {
			time.Sleep(time.Duration(random.IntN(10_000)) * time.Millisecond) // the file can change while it is open
		}
		off := random.Int64N(n.Size + 1)
		p := make([]byte, random.IntN(300<<10))
		got, err := r.ReadAt(ctx, p, off)
		if err != nil && err != io.EOF {
			if got != 0 {
				return wrong("%d bytes with %v", got, err)
			}
			return err
		}
		if n.MTime == nil { // nobody knows which of them it is, but all parts are from the same
			parts[off] = max(parts[off], string(p[:got]))
			if !h.hasAll(path, key, parts) {
				return wrong("%s has the bytes of no file, or of two, with those at %d", key, off)
			}
			continue
		}
		h.mu.Lock()
		isTwice := h.twice[key] // also since the open
		h.mu.Unlock()
		if isTwice && n.IsWeak {
			continue // nobody can tell them apart
		}
		if end := min(int(off)+len(p), len(want)); string(p[:got]) != want[off:end] {
			return wrong("%s (weak %v, twice %v) has other bytes at %d", key, n.IsWeak, isTwice, off)
		}
	}
	return nil
}
