package volume

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (b *coreBench) open(path string) Reader {
	b.Helper()
	r, err := b.View.Open(b.Context(), b.mustFind(path))
	if err != nil {
		b.Fatalf("%s: %v", path, err)
	}
	return r
}

// part reads some bytes at a position.
func (b *coreBench) part(r Reader, off int64, n int) (string, error) {
	p := make([]byte, n)
	n, err := r.ReadAt(b.Context(), p, off)
	return string(p[:n]), err
}

// An open file holds nothing, so many can be open.
func TestCoreManyOpenFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.delay = 20 * time.Millisecond
		const n = 600
		var open []Reader
		for i := range n {
			b.put(fmt.Sprintf("many/%d", i), strings.Repeat(fmt.Sprintf("%06d\n", i), 60_000))
		}
		for i := range n {
			open = append(open, b.open(fmt.Sprintf("many/%d", i)))
		}
		var all sync.WaitGroup
		for i, r := range open {
			all.Go(func() {
				if got, err := b.all(r); err != nil || got != strings.Repeat(fmt.Sprintf("%06d\n", i), 60_000) {
					t.Errorf("%d: %d bytes, %v", i, len(got), err)
				}
				r.Close()
			})
		}
		all.Wait()
		if b.most > 8 {
			t.Errorf("%d streams at one time", b.most)
		}
	})
}

// Programs that only look into files leave little behind.
func TestCoreManyFilesLookedInto(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.delay = time.Millisecond
		data := make([]byte, 2<<20)
		for i := range 2000 {
			b.put(fmt.Sprintf("many/%d", i), "").data = data
		}
		most := int64(0)
		for i := range 2000 {
			r := b.open(fmt.Sprintf("many/%d", i))
			if _, err := b.part(r, 0, 4096); err != nil {
				t.Fatal(err)
			}
			if i%3 == 0 { // some want more than the first part
				if _, err := b.part(r, 256<<10, 4096); err != nil {
					t.Fatal(err)
				}
			}
			r.Close()
			b.set(func() { most = max(most, b.stored) })
		}
		// Those with a place have at most 1 MiB each.
		if most > 32<<20+8<<20 || b.most > 8 {
			t.Errorf("%d bytes in store and %d streams at one time", most, b.most)
		}
		time.Sleep(time.Minute + 3*time.Second)
		b.set(func() {
			if b.stored != 0 || b.streams != 0 {
				t.Errorf("a minute later there are %d bytes and %d streams", b.stored, b.streams)
			}
		})
	})
}

// Every place that a program can jump to has the right bytes, and a small step ahead does not cost a request.
func TestCoreJumps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.delay = time.Millisecond
		text := coreBytes(5<<20+123, 1)
		b.put("big", text)
		r := b.open("big")
		random := rand.New(rand.NewPCG(2, 0))
		var all sync.WaitGroup
		for range 4 {
			for range 250 {
				off := random.Int64N(int64(len(text)) + 10)
				n := 1 + random.IntN(300<<10)
				all.Go(func() {
					got, err := b.part(r, off, n)
					want := text[min(int(off), len(text)):min(int(off)+n, len(text))]
					if got != want || (err == io.EOF) != (len(want) < n) || err != nil && err != io.EOF {
						t.Errorf("%d bytes at %d: got %d, %v", n, off, len(got), err)
					}
				})
			}
			all.Wait()
		}
		if b.most > 8 {
			t.Errorf("%d streams at one time", b.most)
		}

		b.put("steps", text)
		r = b.open("steps")
		for off := int64(0); off < 4<<20; off += 500 << 10 {
			if got, err := b.part(r, off, 100); err != nil || got != text[off:off+100] {
				t.Errorf("at %d: %v", off, err)
			}
		}
		if n := b.count("open steps"); n != 1 {
			t.Errorf("%d requests for steps", n)
		}
		if _, err := b.part(r, 0, 100); err != nil {
			t.Error(err)
		}
		if n := b.count("open steps"); n != 2 {
			t.Errorf("%d requests after a jump back", n)
		}
		if got, err := b.part(r, 2<<20, 100); err != nil || got != text[2<<20:2<<20+100] || b.count("open steps") != 3 {
			t.Errorf("a jump of 2 MiB: %v after %d requests", err, b.count("open steps"))
		}
		if got, err := b.part(r, 5<<20, 200); err != io.EOF || got != text[5<<20:] {
			t.Errorf("the end is %d bytes, %v", len(got), err)
		}
		if got, err := b.part(r, 6<<20, 200); err != io.EOF || got != "" {
			t.Errorf("after the end there are %d bytes, %v", len(got), err)
		}
		if _, err := r.ReadAt(t.Context(), make([]byte, 1), -1); err == nil {
			t.Error("before the start there is something")
		}
	})
}

// A music player takes a little now and then. It holds no connection, and needs one request for each 256 KiB.
func TestCoreStreamRests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(4<<20, 3)
		b.put("song", text)
		r := b.open("song")
		for off := 0; off < len(text); off += 64 << 10 {
			if got, err := b.part(r, int64(off), 64<<10); err != nil || got != text[off:off+64<<10] {
				t.Fatalf("at %d: %v", off, err)
			}
			time.Sleep(3 * time.Second)
			b.set(func() {
				if b.streams != 0 {
					t.Errorf("at %d, it has a connection all the time", off)
				}
			})
		}
		if n := b.count("open song"); n > 16 {
			t.Errorf("%d requests", n)
		}
	})
}

// Everybody gets a place some time, also if there is only one.
func TestCoreLines(t *testing.T) {
	for _, room := range []Room{{Streams: 1, Lists: 1}, {Streams: 2, Lists: 3}, {Streams: 8, Lists: 4}, {Streams: 1, Lists: 1, IsLimited: true, Together: 1}, {Streams: 3, Lists: 1, IsLimited: true, Together: 3}} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			b.room = room
			b.delay = time.Second
			text := coreBytes(700<<10, 4)
			for i := range 100 {
				b.put(fmt.Sprintf("files/%d", i), text)
				b.put(fmt.Sprintf("folder %d/a", i), "a")
			}
			// A second volume over the same connection shares the places.
			views := []View{b.View, b.view("")}
			dir := b.mustFind("files")
			var all sync.WaitGroup
			for i := range 100 {
				all.Go(func() {
					n, err := views[i%2].Look(t.Context(), dir, fmt.Sprint(i))
					if err != nil {
						t.Error(err)
						return
					}
					r, err := views[i%2].Open(t.Context(), n)
					if err != nil {
						t.Error(err)
						return
					}
					if got, err := b.all(r); err != nil || got != text {
						t.Errorf("%d: %d bytes, %v", i, len(got), err)
					}
				})
				all.Go(func() {
					if got, err := views[i%2].List(t.Context(), Node{Kind: wire.Folder, Path: fmt.Sprintf("folder %d", i)}); err != nil || len(got) != 1 {
						t.Errorf("folder %d: %v, %v", i, got, err)
					}
				})
			}
			all.Wait()
			if b.most > room.Streams || b.listed > room.Lists || room.IsLimited && b.together > room.Together {
				t.Errorf("%+v: %d streams and %d lists at one time", room, b.most, b.listed)
			}
		})
	}
}

// Large downloads do not hold up everybody else: after 5 seconds, or if nobody uses it, a stream gives its place away.
func TestCorePlacesChangeHands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.room.Streams = 2
		b.speed = 1 << 20
		b.put("large", string(make([]byte, 60<<20)))
		b.put("small", "small")
		b.put("idle", string(make([]byte, 5<<20)))
		reads := func(r Reader, ends chan struct{}) {
			defer close(ends)
			if got, err := b.all(r); err != nil || len(got) != 60<<20 {
				t.Errorf("got %d bytes, %v", len(got), err)
			}
		}
		ends := []chan struct{}{make(chan struct{}), make(chan struct{})}
		go reads(b.open("large"), ends[0])
		time.Sleep(time.Second)
		go reads(b.open("large"), ends[1])
		time.Sleep(time.Second)
		begun := time.Now()
		b.reads("small", "small")
		if took := time.Since(begun); took > 6*time.Second {
			t.Errorf("a small file took %v", took)
		}
		<-ends[0]
		<-ends[1]

		b.open("idle")
		b.open("large")
		time.Sleep(time.Second)
		begun = time.Now()
		b.reads("small", "small")
		if took := time.Since(begun); took > 300*time.Millisecond {
			t.Errorf("behind two that nobody uses, a small file took %v", took)
		}
		if b.most > 2 {
			t.Errorf("%d streams at one time", b.most)
		}
	})
}

// A program that has the old version open never gets bytes of the new one.
func TestCoreFileChangesWhileItIsOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		first, second := coreBytes(3<<20, 5), coreBytes(4<<20, 6)
		b.put("a", first)
		r := b.open("a")
		if got, err := b.part(r, 0, 1000); err != nil || got != first[:1000] {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		b.put("a", second)
		time.Sleep(time.Second)
		for _, off := range []int64{2 << 20, 1000, 0} { // a stream still has the second one in store
			if got, err := b.part(r, off, 1000); !isCode(err, wire.CodeChanged) || got != "" {
				t.Errorf("at %d: got %d bytes, %v", off, len(got), err)
			}
		}
		b.reads("a", second)
	})
}

// A program that reads one file after the other hears at each open whether it has changed, also with one place for all.
func TestCoreOneFileAfterTheOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.room.Streams = 1
		b.delay = 10 * time.Millisecond
		for i := range 50 {
			b.put(fmt.Sprintf("d/%d", i), "before")
		}
		b.names("d")
		for i := range 50 {
			b.put(fmt.Sprintf("d/%d", i), "it was changed")
		}
		for i := range 50 {
			b.reads(fmt.Sprintf("d/%d", i), "it was changed")
		}
		if n := b.count("list "); n > 3 {
			t.Errorf("%d lists", n)
		}
	})
}

func TestCoreStreamThatFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(3<<20, 7)
		b.put("a", text)
		r := b.open("a")
		if _, err := b.part(r, 0, 256<<10); err != nil {
			t.Fatal(err)
		}
		if b.gates.heard != nil {
			t.Errorf("what was in store says %v about the server", b.gates.heard)
		}
		// It is lost once.
		b.set(func() { b.drops = 1 })
		if got, err := b.part(r, 256<<10, 256<<10); err != nil || got != text[256<<10:512<<10] {
			t.Errorf("after one loss: %v", err)
		}
		// Nothing comes any more. The read ends after 30 seconds, the next one at once, and the gate hears of it.
		time.Sleep(time.Minute)
		b.freeze("a")
		b.gates.heard = nil
		before := time.Now()
		if _, err := b.part(r, 2<<20, 1000); !isCode(err, wire.CodeRemoteTimeout) || time.Since(before) != 30*time.Second {
			t.Errorf("got %v after %v", err, time.Since(before))
		}
		before = time.Now()
		if _, err := b.part(r, 2<<20, 1000); !isCode(err, wire.CodeRemoteTimeout) || time.Since(before) != 0 {
			t.Errorf("got %v after %v", err, time.Since(before))
		}
		if _, err := b.View.Open(t.Context(), b.mustFind("a")); !isCode(err, wire.CodeRemoteTimeout) || time.Since(before) != 0 {
			t.Errorf("got %v after %v", err, time.Since(before))
		}
		b.thaw("a")
		time.Sleep(31 * time.Second)
		b.reads("a", text)

		// The same in the middle of a stream.
		b.put("b", text)
		time.Sleep(2 * time.Second)
		r = b.open("b")
		b.freeze("b")
		before = time.Now()
		if _, err := b.part(r, 0, 300<<10); !isCode(err, wire.CodeRemoteTimeout) || time.Since(before) != 30*time.Second {
			t.Errorf("got %v after %v", err, time.Since(before))
		}
		before = time.Now()
		if _, err := b.part(r, 2<<20, 1000); !isCode(err, wire.CodeRemoteTimeout) || time.Since(before) != 0 {
			t.Errorf("got %v after %v", err, time.Since(before))
		}
		b.gates.mu.Lock()
		defer b.gates.mu.Unlock()
		if n := len(b.gates.heard); n == 0 || !isCode(b.gates.heard[n-1], wire.CodeRemoteTimeout) {
			t.Errorf("the gate has heard %v", b.gates.heard)
		}
	})
}

// One program waits for a file in vain, and another one gets something of it meanwhile, or right after that. Then the file is not silent, and
// whoever reads it goes on.
func TestCoreFileThatAnswersSomebodyElse(t *testing.T) {
	const second = time.Second
	for what, test := range map[string]struct{ opens, thaws time.Duration }{
		"open before it":   {-second, second},
		"opened meanwhile": {10 * second, second},
		"opened after it":  {20 * second, 32 * second},
	} {
		t.Run(what, inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			text := coreBytes(8<<20, 3)
			b.put("docs/film", text)
			film := b.mustFind("docs/film")
			begun := time.Now().Add(second)
			var all sync.WaitGroup
			all.Go(func() {
				time.Sleep(time.Until(begun))
				b.freeze("docs/film")
				if _, err := b.View.Open(t.Context(), film); !isCode(err, wire.CodeRemoteTimeout) {
					t.Errorf("the first program gets %v", err)
				}
			})
			all.Go(func() {
				time.Sleep(time.Until(begun.Add(test.thaws)))
				if test.thaws > answerLimit {
					b.thaw("docs/film")
				} else {
					b.set(func() { delete(b.hangs, "docs/film") }) // but the request from before gets no answer
				}
			})
			time.Sleep(time.Until(begun.Add(test.opens)))
			r, err := b.View.Open(t.Context(), film)
			if err != nil {
				t.Fatalf("the second program gets %v", err)
			}
			for off := int64(0); time.Since(begun) < 40*second; off += 128 << 10 {
				if got, err := b.part(r, off, 128<<10); err != nil || got != text[off:off+128<<10] {
					t.Errorf("a read is %v", err)
				}
				time.Sleep(second + second/10)
			}
			if got, err := b.part(r, 7<<20, 1000); err != nil || got != text[7<<20:7<<20+1000] {
				t.Errorf("a jump is %v", err)
			}
			if _, err := b.View.Open(t.Context(), film); err != nil {
				t.Errorf("an open is %v", err)
			}
			all.Wait()
		}))
	}
}

// The list of a folder takes longer than a program waits, and another program plays a film that is in it.
func TestCoreSlowFolderWhileSomebodyReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(8<<20, 4)
		b.put("docs/film", text)
		r := b.open("docs/film")
		b.common.files = coreNeverLists{b.coreServer}
		time.Sleep(time.Minute)
		begun := time.Now()
		var all sync.WaitGroup
		all.Go(func() {
			if _, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "docs"}); !isCode(err, wire.CodeRemoteTimeout) {
				t.Errorf("the list is %v", err)
			}
		})
		for off := int64(0); time.Since(begun) < time.Minute; off += 128 << 10 {
			if got, err := b.part(r, off, 128<<10); err != nil || got != text[off:off+128<<10] {
				t.Errorf("after %v a read is %v", time.Since(begun), err)
			}
			time.Sleep(1100 * time.Millisecond)
		}
		all.Wait()
	})
}

// The lists of a folder and of the one above it hang while somebody plays a film. The first look in each of them waits, and the others have
// their error at once, however long the film goes on.
func TestCoreSilentFolderWhileSomebodyReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(8<<20, 5)
		b.put("films/old/film", text)
		r := b.open("films/old/film")
		b.common.files = coreNeverLists{b.coreServer}
		time.Sleep(time.Minute)
		var all sync.WaitGroup
		for _, folder := range []string{"films/old", ""} {
			all.Go(func() {
				begun := time.Now()
				for i := range 10 {
					if _, err := b.View.Look(t.Context(), Node{Kind: wire.Folder, Path: folder}, "name"); !isCode(err, wire.CodeRemoteTimeout) {
						t.Errorf("look %d in %q is %v", i, folder, err)
					}
				}
				if took := time.Since(begun); took != answerLimit {
					t.Errorf("ten looks in %q took %v", folder, took)
				}
			})
		}
		for off := int64(0); off < 60*64<<10; off += 64 << 10 {
			if got, err := b.part(r, off, 64<<10); err != nil || got != text[off:off+64<<10] {
				t.Errorf("a read is %v", err)
			}
			time.Sleep(time.Second)
		}
		if got, err := b.part(r, 7<<20, 1000); err != nil || got != text[7<<20:7<<20+1000] {
			t.Errorf("a jump is %v", err)
		}
		all.Wait()
	})
}

// Files in a folder whose list never comes. Whoever has one of them open reads on, whatever the others do.
func TestCoreOpenFilesInASilentFolder(t *testing.T) {
	const second = time.Second
	text := coreBytes(3<<20, 6)
	bench := func(t *testing.T) (b *coreBench, begun time.Time, reads func(r Reader, off int64)) {
		b = newCoreBench(t, "")
		b.put("docs/film", text)
		b.put("docs/other", text)
		b.mustFind("docs/film")
		b.common.files = coreNeverLists{b.coreServer}
		time.Sleep(time.Minute)
		begun = time.Now()
		return b, begun, func(r Reader, off int64) {
			t.Helper()
			if got, err := b.part(r, off, 1000); err != nil || got != text[off:off+1000] {
				t.Errorf("after %v a read at %d is %v", time.Since(begun), off, err)
			}
		}
	}
	lists := func(b *coreBench) {
		if _, err := b.View.List(b.Context(), Node{Kind: wire.Folder, Path: "docs"}); !isCode(err, wire.CodeRemoteTimeout) {
			b.Errorf("the list is %v", err)
		}
	}
	t.Run("it was just opened", inBubble(func(t *testing.T) {
		b, begun, reads := bench(t)
		film := b.common.lists[listKey{b.View.(*view), "docs", ""}].lines
		n, _ := film.node("docs", film.by["film"], nil)
		var all sync.WaitGroup
		all.Go(func() { lists(b) })
		time.Sleep(20 * second)
		b.set(func() { b.delay = 12 * second })
		r, err := b.View.Open(t.Context(), n)
		if err != nil || time.Since(begun) != 32*second {
			t.Fatalf("after %v an open is %v", time.Since(begun), err)
		}
		b.set(func() { b.delay = 0 })
		reads(r, 0)
		time.Sleep(second)
		reads(r, 2<<20)
		all.Wait()
	}))
	t.Run("another one was read to its end", inBubble(func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/film", text)
		b.put("docs/other", text)
		film, other := b.open("docs/film"), b.open("docs/other")
		time.Sleep(3 * time.Minute) // nothing is left of their streams
		b.common.files = coreNeverLists{b.coreServer}
		var all sync.WaitGroup
		all.Go(func() { lists(b) })
		time.Sleep(29 * second)
		if got, err := b.all(film); err != nil || got != text {
			t.Errorf("the first one is %v", err)
		}
		time.Sleep(2 * second)
		if got, err := b.all(other); err != nil || got != text {
			t.Errorf("the second one is %v", err)
		}
		all.Wait()
	}))
}

// One program waits for a file in vain. Another one reads it meanwhile, but its only read has begun before that and ends later, or it has
// read all of it by then.
func TestCoreFileThatSomebodyReadsMeanwhile(t *testing.T) {
	const second = time.Second
	for what, test := range map[string]struct {
		size, reads int
		at          time.Duration
	}{
		"slowly":     {size: 8 << 20, reads: 2 << 20},
		"to its end": {size: 100 << 10, reads: 100 << 10, at: 16 * second},
	} {
		t.Run(what, inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			text := coreBytes(test.size, 7)
			b.put("docs/film", text)
			b.put("docs/other", "other")
			r, film := b.open("docs/film"), b.mustFind("docs/film")
			time.Sleep(3 * time.Minute)
			b.reads("docs/other", "other")
			time.Sleep(30 * second)
			b.set(func() { b.speed = 25 << 10 })
			begun := time.Now()
			var all sync.WaitGroup
			all.Go(func() {
				time.Sleep(test.at)
				if got, err := b.part(r, 0, test.reads); err != nil || got != text[:test.reads] {
					t.Errorf("the read is %v", err)
				}
			})
			time.Sleep(15 * second)
			b.freeze("docs/film")
			all.Go(func() {
				if _, err := b.View.Open(t.Context(), film); !isCode(err, wire.CodeRemoteTimeout) {
					t.Errorf("the first program gets %v", err)
				}
			})
			time.Sleep(second / 2)
			b.set(func() { delete(b.hangs, "docs/film") }) // but the request from before gets no answer
			time.Sleep(time.Until(begun.Add(35 * second)))
			b.reads("docs/other", "other") // so that there is news of something else a minute after the last time, see comes
			time.Sleep(time.Until(begun.Add(46 * second)))
			if _, err := b.View.Open(t.Context(), film); err != nil {
				t.Errorf("after %v an open is %v", time.Since(begun), err)
			}
			all.Wait()
		}))
	}
}

// A file that can be opened, but nothing of it comes. Only the first program waits for that, also if others open the file meanwhile.
func TestCoreFileWithoutAContent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("film", coreBytes(3<<20, 8))
		film := b.mustFind("film")
		b.common.files = coreLiar{b.coreServer, coreLie{silent: true}}
		r, err := b.View.Open(t.Context(), film)
		if err != nil {
			t.Fatal(err)
		}
		var all sync.WaitGroup
		all.Go(func() {
			if _, err := b.part(r, 0, 1000); !isCode(err, wire.CodeRemoteTimeout) {
				t.Errorf("the first read is %v", err)
			}
		})
		time.Sleep(20 * time.Second)
		if _, err := b.View.Open(t.Context(), film); err != nil {
			t.Errorf("an open is %v", err)
		}
		all.Wait()
		begun := time.Now()
		if _, err := b.View.Open(t.Context(), film); !isCode(err, wire.CodeRemoteTimeout) || time.Since(begun) != 0 {
			t.Errorf("the next open is %v after %v", err, time.Since(begun))
		}
	})
}

// An answer comes after its program has given up. Then nobody has to wait until the silence has faded.
func TestCoreAnswerAfterTheProgramHasGivenUp(t *testing.T) {
	const second = time.Second
	denied, lost := wire.Errorf(wire.CodeRemoteDenied, "no"), wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost")
	for what, test := range map[string]struct {
		answers []error // the first one after 20 seconds, and the second one 15 seconds later
		noSize  bool
		isList  bool
		want    wire.Code // of the next program
	}{
		"an open":                         {answers: []error{lost, nil}},
		"a file without a size":           {answers: []error{lost, nil}, noSize: true, want: wire.CodeChanged},
		"a file without a size, an error": {answers: []error{lost, denied}, noSize: true, want: wire.CodeRemoteDenied},
		"a list":                          {answers: []error{lost, nil}, isList: true},
		"a list, an error":                {answers: []error{lost, denied}, isList: true, want: wire.CodeRemoteDenied},
	} {
		t.Run(what, inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("docs/file", "the text").noSize = test.noSize
			file := b.mustFind("docs/file")
			time.Sleep(3 * time.Minute)
			begun := time.Now()
			ask := func() error {
				if test.isList {
					_, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "docs"})
					return err
				}
				_, err := b.View.Open(t.Context(), file)
				return err
			}
			b.common.files = &coreLateAnswers{b.coreServer, []time.Duration{20 * second, 15 * second}, test.answers}
			if err := ask(); !isCode(err, wire.CodeRemoteTimeout) || time.Since(begun) != answerLimit {
				t.Errorf("after %v the first program gets %v", time.Since(begun), err)
			}
			b.set(func() {
				if test.want == wire.CodeRemoteDenied {
					b.fails["docs/file"], b.fails["docs"] = denied, denied
				}
			})
			time.Sleep(6 * second)
			if err := ask(); test.want == "" && err != nil || test.want != "" && !isCode(err, test.want) {
				t.Errorf("the next one gets %v", err)
			}
		}))
	}
}

// coreLateAnswers takes some time for the first requests, and has the errors for them.
type coreLateAnswers struct {
	*coreServer
	takes   []time.Duration
	answers []error
}

func (l *coreLateAnswers) next() (err error) {
	var takes time.Duration
	l.set(func() {
		if len(l.takes) > 0 {
			takes, l.takes, err, l.answers = l.takes[0], l.takes[1:], l.answers[0], l.answers[1:]
		}
	})
	time.Sleep(takes)
	return err
}

func (l *coreLateAnswers) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if err := l.next(); err != nil {
		return wire.Listing{}, err
	}
	return l.coreServer.List(ctx, at)
}

func (l *coreLateAnswers) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (Stream, wire.Entry, error) {
	if err := l.next(); err != nil {
		return nil, wire.Entry{}, err
	}
	return l.coreServer.Open(ctx, at, seen, from)
}

func (l *coreLateAnswers) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	if err := l.next(); err != nil {
		return nil, wire.Entry{}, err
	}
	return l.coreServer.Whole(ctx, at, most)
}

// The user has allowed one connection. Two programs have given up, and the next one waits for their connection. It is free when the call of the
// first one has lost it, or when the file that nobody takes any more is closed.
func TestCoreOnlyConnectionAfterTheProgramHasGivenUp(t *testing.T) {
	const second = time.Second
	for _, isLost := range []bool{true, false} {
		t.Run(fmt.Sprint("the connection is lost: ", isLost), inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("docs/file", "the text")
			b.put("other/a", "a")
			file := b.mustFind("docs/file")
			time.Sleep(time.Minute)
			b.set(func() { b.room.IsLimited, b.room.Together, b.delay = true, 1, second })
			answer := error(nil)
			if isLost {
				answer = wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost")
			}
			b.common.files = coreSlowEnds{&coreLateAnswers{b.coreServer, []time.Duration{40 * second}, []error{answer}}}
			begun := time.Now()
			if _, err := b.View.Open(t.Context(), file); !isCode(err, wire.CodeRemoteTimeout) {
				t.Errorf("the first program gets %v", err)
			}
			time.Sleep(5 * second)
			if list, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "other"}); err != nil || len(list) != 1 {
				t.Errorf("the next one gets %v, %v", list, err)
			}
			want, opens := 41*second, 0
			if !isLost {
				want, opens = 45*second, 1 // a second for the open and three for the end
			}
			if took := time.Since(begun); took != want {
				t.Errorf("the next one has its answer after %v", took)
			}
			time.Sleep(10 * second)
			if n := b.count("open docs/file"); n != opens || b.together > 1 {
				t.Errorf("the file was opened %d times, with %d connections", n, b.together)
			}
		}))
	}
}

// coreSlowEnds has streams that need three seconds to give their connection back.
type coreSlowEnds struct{ *coreLateAnswers }

func (s coreSlowEnds) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (Stream, wire.Entry, error) {
	is, now, err := s.coreLateAnswers.Open(ctx, at, seen, from)
	if err != nil {
		return nil, now, err
	}
	rests := make(chan struct{})
	go func() {
		<-is.Rests()
		time.Sleep(3 * time.Second)
		close(rests)
	}()
	return coreSlowEnd{is, rests}, now, nil
}

type coreSlowEnd struct {
	Stream
	rests chan struct{}
}

func (s coreSlowEnd) Rests() <-chan struct{} { return s.rests }

// Two volumes show the same folder. The list for one of them never comes, and the other one has got it meanwhile.
func TestCoreFolderThatAnswersAnotherVolume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/a", "a")
		other, docs := b.view(""), Node{Kind: wire.Folder, Path: "docs"}
		b.freeze("docs")
		var all sync.WaitGroup
		all.Go(func() {
			if _, err := b.View.List(t.Context(), docs); !isCode(err, wire.CodeRemoteTimeout) {
				t.Errorf("the first volume gets %v", err)
			}
		})
		time.Sleep(10 * time.Second)
		b.set(func() { delete(b.hangs, "docs") }) // but the request from before gets no answer
		if _, err := other.List(t.Context(), docs); err != nil {
			t.Errorf("the other one gets %v", err)
		}
		all.Wait()
		time.Sleep(time.Second)
		if list, err := other.List(t.Context(), docs); err != nil || len(list) != 1 {
			t.Errorf("then it gets %v, %v", list, err)
		}
	})
}

type coreNeverLists struct{ *coreServer }

func (coreNeverLists) List(ctx context.Context, _ wire.Location) (wire.Listing, error) {
	<-ctx.Done()
	return wire.Listing{}, ctx.Err()
}

// One program waits for a file in vain. Then the server says to another one that the file has changed, which is an answer too.
func TestCoreFileChangesWhileItIsSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("text", "old")
		n := b.mustFind("text")
		b.freeze("text")
		var all sync.WaitGroup
		all.Go(func() {
			if _, err := b.View.Open(t.Context(), n); !isCode(err, wire.CodeRemoteTimeout) {
				t.Errorf("the first program gets %v", err)
			}
		})
		all.Go(func() {
			time.Sleep(20 * time.Second)
			b.reads("text", "newer")
		})
		time.Sleep(32 * time.Second)
		b.put("text", "newer")
		b.thaw("text")
		all.Wait()
	})
}

// A server that answers an open and then nothing right.
func TestCoreStreamThatLies(t *testing.T) {
	for what, stream := range map[string]coreLie{
		"ends too early":      {text: "ab", err: io.EOF},
		"is lost each time":   {err: errCoreDown},
		"is lost over SFTP":   {text: "ab", err: errCoreLost},
		"rests at once":       {err: ErrRests},
		"breaks":              {err: wire.Errorf(wire.CodeRemoteError, "broken")},
		"says nothing at all": {silent: true},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("a", "abcdef")
			b.common.files = coreLiar{b.coreServer, stream}
			r := b.open("a")
			before := time.Now()
			got, err := b.part(r, 0, 6)
			if err == nil || err == io.EOF || got != "" {
				t.Errorf("a stream that %s: got %q, %v", what, got, err)
			}
			if stream.err == errCoreLost && !isCode(err, wire.CodeRemoteUnreachable) {
				t.Errorf("a stream that %s: %v", what, err)
			}
			if took := time.Since(before); took > 30*time.Second {
				t.Errorf("a stream that %s: it took %v", what, took)
			}
		})
	}
}

// A stream is lost after 20 seconds, and the next open gets no answer. Both together have 30 seconds.
func TestCoreSecondTryHasNoLimitOfItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("a", "abcdef")
		b.common.files = coreLiar{b.coreServer, coreLie{after: 20 * time.Second, err: errCoreDown}}
		r := b.open("a")
		b.common.files = b.coreServer
		b.freeze("a")
		before := time.Now()
		if _, err := b.part(r, 0, 6); !isCode(err, wire.CodeRemoteTimeout) || time.Since(before) != 30*time.Second {
			t.Errorf("got %v after %v", err, time.Since(before))
		}
	})
}

// An open has its answer after 29 seconds. The content comes two seconds later, or never: then the program has its error 30 seconds after
// the last thing that the server has said.
func TestCoreContentAfterASlowOpen(t *testing.T) {
	for what, test := range map[string]struct {
		stream coreLie
		text   string
		code   wire.Code
		took   time.Duration
	}{
		"it comes":    {coreLie{text: "abcdef", after: 2 * time.Second}, "abcdef", wire.CodeOf(nil), 31 * time.Second},
		"it does not": {coreLie{silent: true}, "", wire.CodeRemoteTimeout, 59 * time.Second},
	} {
		t.Run(what, inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("a", "abcdef")
			b.common.files = coreLiar{b.coreServer, coreLie{err: errCoreDown}}
			r := b.open("a")
			b.common.files = coreSlow{coreLiar{b.coreServer, test.stream}, 29 * time.Second}
			before := time.Now()
			got, err := b.part(r, 0, 6)
			if took := time.Since(before) - lostPause; got != test.text || wire.CodeOf(err) != test.code || took != test.took {
				t.Errorf("got %q, %v after %v", got, err, took)
			}
		}))
	}
}

// coreSlow needs some time for each open.
type coreSlow struct {
	Files
	opens time.Duration
}

func (s coreSlow) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (Stream, wire.Entry, error) {
	time.Sleep(s.opens)
	return s.Files.Open(ctx, at, seen, from)
}

type coreLiar struct {
	Files
	stream coreLie
}

func (l coreLiar) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (Stream, wire.Entry, error) {
	is := l.stream
	is.closed, is.once = make(chan struct{}), &sync.Once{}
	return &is, seen, nil
}

type coreLie struct {
	text   string
	err    error
	after  time.Duration // until it says anything
	silent bool
	closed chan struct{}
	once   *sync.Once
}

func (l *coreLie) Read(p []byte) (int, error) {
	if l.silent {
		<-l.closed
		return 0, io.ErrClosedPipe
	}
	select {
	case <-l.closed:
		return 0, io.ErrClosedPipe
	case <-time.After(l.after):
	}
	if n := copy(p, l.text); n > 0 {
		l.text = l.text[n:]
		return n, nil
	}
	return 0, l.err
}
func (l *coreLie) Rest()                  {}
func (l *coreLie) Rests() <-chan struct{} { return l.closed }
func (l *coreLie) Close() error           { l.once.Do(func() { close(l.closed) }); return nil }

// A program that is ended is gone at once. What it has begun goes on for the next one who asks.
func TestCoreProgramIsEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(3<<20, 8)
		b.put("docs/a", text)
		b.delay = 10 * time.Second
		ended := func(what string, do func(ctx context.Context) error) {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			before := time.Now()
			if err := do(ctx); err != context.DeadlineExceeded || time.Since(before) != time.Second {
				t.Errorf("%s: got %v after %v", what, err, time.Since(before))
			}
		}
		var n Node
		ended("list", func(ctx context.Context) error { _, err := b.View.List(ctx, b.Root()); return err })
		ended("look", func(ctx context.Context) error { _, err := b.View.Look(ctx, b.Root(), "docs"); return err })
		n = b.mustFind("docs/a")
		if lists := b.count("list "); lists != 2 {
			t.Errorf("%d lists", lists)
		}
		ended("open", func(ctx context.Context) error { _, err := b.View.Open(ctx, n); return err })
		time.Sleep(10 * time.Second)
		before := time.Now()
		r, err := b.View.Open(t.Context(), n)
		if err != nil || time.Since(before) != 0 || b.count("open ") != 1 {
			t.Errorf("the next open: %v after %v", err, time.Since(before))
		}
		for range 3 {
			b.common.mu.Lock()
			for _, all := range b.common.streams {
				for s := range all {
					b.common.drop(s)
				}
			}
			b.common.mu.Unlock()
			if got, err := b.part(r, 0, 200<<10); err != nil || got != text[:200<<10] {
				t.Error(err)
			}
			// There are 256 KiB. The next ones need the server, and the kernel asks for them twice.
			opens := b.count("open ")
			ended("read", func(ctx context.Context) error { _, err := r.ReadAt(ctx, make([]byte, 128<<10), 200<<10); return err })
			time.Sleep(20 * time.Second)
			if got, err := b.part(r, 200<<10, 128<<10); err != nil || got != text[200<<10:328<<10] || b.count("open ") != opens {
				t.Errorf("the same once more: %v after %d requests", err, b.count("open ")-opens)
			}
		}
	})
}

// Of a weak version nothing is kept for the next one who opens the file.
func TestCoreWeakVersionIsNotShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("a", "first").mtime = nil
		n := b.mustFind("a")
		r, err := b.View.Open(t.Context(), n)
		if err != nil {
			t.Fatal(err)
		}
		b.put("a", "other").mtime = nil // the same size, and nobody can tell
		b.reads("a", "other")
		if got, err := b.all(r); err != nil || got != "first" {
			t.Errorf("the one from before has %q, %v", got, err)
		}
		r.Close()
		b.common.mu.Lock()
		defer b.common.mu.Unlock()
		if len(b.common.streams) != 0 {
			t.Errorf("%d are kept", len(b.common.streams))
		}
	})
}

// Dead files and folders do not hold up everybody else for ever, because a call for which nobody waits does not count.
func TestCoreDeadFilesTakeNoPlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.room.Streams, b.room.Lists = 2, 2
		b.put("good/a", "a")
		for i := range 6 {
			b.put(fmt.Sprintf("dead/%d", i), "dead")
			b.put(fmt.Sprintf("dead%d/a", i), "dead")
		}
		dir := b.mustFind("dead")
		b.names("dead")
		b.freeze("dead")
		for i := range 6 {
			b.freeze(fmt.Sprintf("dead%d", i))
		}
		ctx, cancel := context.WithCancel(t.Context())
		for i := range 6 {
			go func() {
				n, err := b.View.Look(ctx, dir, fmt.Sprint(i))
				if err == nil {
					_, _ = b.View.Open(ctx, n)
				}
			}()
			go func() { _, _ = b.View.List(ctx, Node{Kind: wire.Folder, Path: fmt.Sprintf("dead%d", i)}) }()
		}
		time.Sleep(time.Second)
		cancel()
		synctest.Wait()
		before := time.Now()
		b.reads("good/a", "a")
		if took := time.Since(before); took != 0 {
			t.Errorf("it took %v", took)
		}
	})
}

// If no place is free, an open does not ask. But if the gate is shut, nobody has to wait for the first read to hear that.
func TestCoreOpenWithoutAPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.room.Streams = 1
		b.put("a", "a")
		b.put("b", "b")
		n := b.mustFind("b")
		b.freeze("a")
		go b.content("a")
		synctest.Wait()
		if _, err := b.View.Open(t.Context(), n); err != nil || b.count("open b") != 0 {
			t.Errorf("got %v after %d requests", err, b.count("open b"))
		}
		b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "wrong password"})
		if _, err := b.View.Open(t.Context(), n); !isCode(err, wire.CodeRemoteAuthFailed) {
			t.Errorf("got %v", err)
		}
	})
}

// On a slow line, a read lasts as long as something comes.
func TestCoreSlowLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.speed = 10 << 10
		text := coreBytes(2<<20, 10)
		b.put("a", text)
		r := b.open("a")
		before := time.Now()
		if got, err := b.part(r, 0, 1<<20); err != nil || got != text[:1<<20] {
			t.Errorf("got %d bytes, %v after %v", len(got), err, time.Since(before))
		}
	})
}

// If nobody in the line gets a place for 30 seconds, that is an error, but nobody was asked, so nothing is silent.
func TestCoreLineWithoutAnEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.room = Room{Connection: "c_1", Streams: 1, Lists: 1, IsLimited: true, Together: 1} // or another folder would get the place after 5 seconds
		b.put("slow/a", "a")
		b.put("next/a", "a")
		b.common.gates = coreNeverEnds{b.gates}
		b.freeze("slow")
		go b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "slow"})
		time.Sleep(time.Second)
		before := time.Now()
		_, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "next"})
		if !isCode(err, wire.CodeRemoteTimeout) || time.Since(before) != 30*time.Second {
			t.Errorf("got %v after %v", err, time.Since(before))
		}
		if len(b.common.silent) != 0 || b.count("list next") != 0 {
			t.Errorf("silent are %v, after %d lists", b.common.silent, b.count("list next"))
		}
		b.thaw("slow")
		if got, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "next"}); err != nil || len(got) != 1 {
			t.Errorf("got %v, %v", got, err)
		}
	})
}

// coreNeverEnds has calls without a limit.
type coreNeverEnds struct{ *coreGates }

func (coreNeverEnds) Ask(ctx context.Context, at wire.Location, call func(ctx context.Context) error) error {
	return call(ctx)
}

// Before the computer goes to sleep nobody may wait for a server, or it stays awake.
func TestCoreSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(3<<20, 9)
		b.put("docs/a", text)
		b.put("other/a", "a")
		b.put("doc", "text").noSize = true
		b.names("")
		b.names("docs")
		r := b.open("docs/a")
		doc := b.mustFind("doc")
		if _, err := b.part(r, 0, 1000); err != nil {
			t.Fatal(err)
		}
		b.freeze("")
		calls := map[string]func() error{
			"list": func() error { _, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "other"}); return err },
			"look": func() error {
				_, err := b.View.Look(t.Context(), Node{Kind: wire.Folder, Path: "other"}, "a")
				return err
			},
			"read":  func() error { _, err := b.part(r, 2<<20, 1000); return err },
			"open":  func() error { _, err := b.View.Open(t.Context(), doc); return err },
			"space": func() error { b.View.Space(t.Context()); return errAsleep },
		}
		var all sync.WaitGroup
		for what, call := range calls {
			all.Go(func() {
				if err := call(); !isCode(err, wire.CodeRemoteUnreachable) {
					t.Errorf("a %s that waits: %v", what, err)
				}
			})
		}
		time.Sleep(time.Second)
		before := time.Now()
		b.common.Sleep(true)
		b.common.mu.Lock()
		if n := b.common.programs; n != 0 {
			t.Errorf("%d programs wait", n)
		}
		b.common.mu.Unlock()
		all.Wait()
		for what, call := range calls {
			if err := call(); !isCode(err, wire.CodeRemoteUnreachable) {
				t.Errorf("a new %s: %v", what, err)
			}
		}
		if got, err := b.names("docs"); err != nil || len(got) != 1 {
			t.Errorf("what is known is %q, %v", got, err)
		}
		if took := time.Since(before); took != 0 {
			t.Errorf("it took %v", took)
		}
		time.Sleep(time.Second)
		// Every request from before hangs for ever, and nobody waits for those.
		b.set(func() { delete(b.hangs, "") })
		b.common.Sleep(false)
		for what, call := range calls {
			if err := call(); err != nil && !(what == "open" && isCode(err, wire.CodeChanged)) && what != "space" {
				t.Errorf("a %s afterwards: %v", what, err)
			}
		}
		if len(b.gates.heard) > 0 && b.gates.heard[len(b.gates.heard)-1] != nil {
			t.Errorf("the gate has heard %v", b.gates.heard)
		}
	})
}

// What a stream has in store needs no server, so a music player goes on until that is over.
func TestCoreReadsFromTheStoreBeforeSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(3<<20, 21)
		b.put("song", text)
		r := b.open("song")
		if got, err := b.part(r, 0, 300<<10); err != nil || got != text[:300<<10] {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		b.freeze("")
		b.common.Sleep(true)
		before, off := time.Now(), 300<<10
		for {
			got, err := b.part(r, int64(off), 128<<10)
			if err != nil {
				if !isCode(err, wire.CodeRemoteUnreachable) || got != "" {
					t.Errorf("at %d: %d bytes, %v", off, len(got), err)
				}
				break
			}
			if got != text[off:off+128<<10] {
				t.Fatalf("at %d there are other bytes", off)
			}
			off += 128 << 10
		}
		if off < 700<<10 || time.Since(before) != 0 {
			t.Errorf("it was read up to %d after %v", off, time.Since(before))
		}
		b.thaw("")
		b.common.Sleep(false)
		if got, err := b.part(r, int64(off), 128<<10); err != nil || got != text[off:off+128<<10] {
			t.Errorf("after the sleep: %d bytes, %v", len(got), err)
		}
	})
	// A stream that begins at that very moment does not know of it.
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(3<<20, 22)
		b.put("song", text)
		r := b.open("song")
		b.freeze("")
		b.common.mu.Lock()
		b.common.refusal = errAsleep
		close(b.common.refused)
		b.common.mu.Unlock()
		before := time.Now()
		if got, err := b.part(r, 0, 256<<10); err != nil || got != text[:256<<10] {
			t.Errorf("what has come is %d bytes, %v", len(got), err)
		}
		if _, err := b.part(r, 256<<10, 1000); !isCode(err, wire.CodeRemoteUnreachable) || time.Since(before) != 0 {
			t.Errorf("a read that needs the server: %v after %v", err, time.Since(before))
		}
	})
	// Such a read does not begin to wait for the server when the computer is awake again, or it would hold up the next sleep.
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("a", "abcdef")
		b.common.files = coreLiar{b.coreServer, coreLie{after: time.Second, err: ErrRests}}
		r := b.open("a")
		b.common.files = b.coreServer
		b.freeze("a")
		b.common.Sleep(true)
		ended := make(chan error)
		go func() { _, err := b.part(r, 0, 6); ended <- err }()
		synctest.Wait()
		b.common.Sleep(false)
		time.Sleep(2 * time.Second)
		before := time.Now()
		go b.common.Sleep(true)
		if err := <-ended; !isCode(err, wire.CodeRemoteUnreachable) || time.Since(before) != 0 {
			t.Errorf("it is %v after %v", err, time.Since(before))
		}
	})
}

// The clock by which lists get old stands still while the computer sleeps, as in this test: no time goes by here.
func TestCoreListFromBeforeTheSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("log", "old")
		b.put("photos/a", "a")
		b.put("docs/a", "a")
		b.reads("log", "old")
		b.common.Sleep(true)
		if got, err := b.names(""); err != nil || len(got) != 3 {
			t.Errorf("before the sleep: %q, %v", got, err)
		}
		b.goes("photos", true)
		b.put("log", "a line of this night")
		b.put("new", "new")
		b.common.Sleep(false)
		if got, err := b.names(""); !isCode(err, wire.CodeRemoteError) || !slices.Equal(got, []string{"docs", "log", "new"}) {
			t.Errorf("after the sleep: %q, %v", got, err)
		}
		if n := b.mustFind("log"); n.Size != 20 {
			t.Errorf("after the sleep, the log is %+v", n)
		}
		b.reads("log", "a line of this night")
	})
}

// Everybody reads when another program comes, and then they all pause. It gets the first place that nobody uses.
func TestCoreAllPauseAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("small", "text")
		for i := range 8 {
			b.put(fmt.Sprint("large", i), string(make([]byte, 3<<20)))
		}
		b.delay = 50 * time.Millisecond
		small := b.mustFind("small")
		var all sync.WaitGroup
		var paused time.Time // for all of them at the same moment
		var open []Reader
		for i := range 8 {
			open = append(open, b.open(fmt.Sprint("large", i)))
		}
		for _, r := range open {
			all.Go(func() {
				if _, err := b.part(r, 0, 600<<10); err != nil {
					t.Error(err)
				}
				b.set(func() { paused = time.Now() })
			})
		}
		time.Sleep(20 * time.Millisecond)
		r, err := b.View.Open(t.Context(), small)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := b.all(r); err != nil || got != "text" {
			t.Errorf("got %q, %v", got, err)
		}
		all.Wait()
		if took := time.Since(paused); took < 0 || took > idleFor+2*b.delay {
			t.Errorf("a small file came %v after all others have paused", took)
		}
	})
}

// The lists of some servers have no times, or only minutes. But the server says the time at each open, so nobody gets the first half of one
// file and the second half of another one with the same size.
func TestCoreOneOpenFileIsOneVersion(t *testing.T) {
	for _, hasMinutes := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) { oneVersion(t, hasMinutes) })
	}
}

func oneVersion(t *testing.T, hasMinutes bool) {
	b := newCoreBench(t, "")
	first, second := coreBytes(3<<20, 11), coreBytes(3<<20, 12)
	put := func(name, data string) {
		now := time.Now()
		b.set(func() {
			b.files[name] = &coreFile{kind: wire.File, data: []byte(data), mtime: &now, listed: &time.Time{}}
			if hasMinutes {
				minute := now.Truncate(time.Minute)
				b.files[name].rough = &minute
			}
		})
	}
	time.Sleep(5 * time.Second)
	put("a", first)
	time.Sleep(3 * time.Second)
	r := b.open("a")
	if got, err := b.part(r, 0, 1<<20); err != nil || got != first[:1<<20] {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	put("a", second)
	for _, off := range []int64{1 << 20, 2 << 20, 0} {
		if got, err := b.part(r, off, 1<<20); err == nil && got != first[off:off+1<<20] || err != nil && !isCode(err, wire.CodeChanged) {
			t.Errorf("at %d: got other bytes, %v", off, err)
		}
	}
	if _, err := b.part(r, 2<<20, 1000); !isCode(err, wire.CodeChanged) {
		t.Errorf("got %v", err)
	}
	b.reads("a", second)

	// Two reads begin before anybody knows the time, and the file changes between their requests.
	put("b", first)
	time.Sleep(time.Minute)
	b.room.Streams = 2
	b.put("x", string(make([]byte, 1<<20)))
	b.put("y", string(make([]byte, 1<<20)))
	n := b.mustFind("b")
	b.open("x")
	b.open("y")
	r, err := b.View.Open(t.Context(), n)
	if err != nil {
		t.Fatal(err)
	}
	b.delay = time.Second
	var parts [2]string
	var errs [2]error
	var all sync.WaitGroup
	for i := range parts {
		all.Go(func() {
			time.Sleep(time.Duration(i) * 500 * time.Millisecond)
			parts[i], errs[i] = b.part(r, int64(i)*2<<20, 1000)
		})
	}
	time.Sleep(1300 * time.Millisecond) // the first one has its place after 200 ms, and its answer a second later
	put("b", second)
	all.Wait()
	if parts[0] != first[:1000] || errs[0] != nil || !isCode(errs[1], wire.CodeChanged) || !hasMinutes && b.count("open b") != 3 {
		t.Errorf("got %v and %v after %d requests", errs[0], errs[1], b.count("open b"))
	}

	// Somebody has opened it and read nothing. What the server has sent for that is not for those who open it later.
	b.delay = 0
	put("a", first)
	time.Sleep(time.Minute)
	b.reads("a", first)
	b.open("a")
	put("a", second)
	time.Sleep(6 * time.Second)
	b.reads("a", second)
}

// Nobody reads an empty file. So if no place is free, an open waits for one, and asks whether the file is still empty.
func TestCoreEmptyFileBesideOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.room.Streams = 1
		b.speed = 1 << 20
		b.put("large", string(make([]byte, 60<<20)))
		b.put("new", "")
		n := b.mustFind("new")
		r := b.open("large")
		read := make(chan struct{})
		go func() {
			defer close(read)
			if got, err := b.all(r); err != nil || len(got) != 60<<20 {
				t.Errorf("got %d bytes, %v", len(got), err)
			}
		}()
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := b.View.Open(ctx, n); err != context.DeadlineExceeded {
			t.Errorf("a program that is ended while it waits: %v", err)
		}
		b.reads("new", "")
		b.put("new", "the whole report")
		if _, err := b.View.Open(t.Context(), n); !isCode(err, wire.CodeChanged) {
			t.Errorf("got %v", err)
		}
		b.reads("new", "the whole report")
		<-read
	})
}

// A crowd in folders of a dead disk does not hold up the rest of a healthy server.
func TestCoreCrowdInADeadFolder(t *testing.T) {
	const crowd = 40
	for _, isFiles := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			for i := range 100 {
				b.put(fmt.Sprintf("dead/%d/a", i), "a")
				b.put(fmt.Sprintf("dead/f%d", i), "a")
				b.put(fmt.Sprintf("good%d/a", i), "a")
			}
			nodes := map[string]Node{}
			list, err := b.View.List(t.Context(), b.mustFind("dead"))
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range list {
				nodes[n.Name] = n.Node
			}
			b.freeze("dead")
			var all sync.WaitGroup
			for i := range crowd {
				all.Go(func() {
					for j := i; j < 100; j += crowd {
						if !isFiles {
							_, err := b.View.List(t.Context(), nodes[fmt.Sprint(j)])
							if err == nil {
								t.Error("a dead folder has an answer")
							}
							continue
						}
						r, err := b.View.Open(t.Context(), nodes[fmt.Sprint("f", j)])
						if err == nil {
							_, err = b.part(r, 0, 1)
						}
						if err == nil {
							t.Error("a dead file has an answer")
						}
					}
				})
			}
			time.Sleep(time.Second)
			for i := range 10 {
				before := time.Now()
				b.reads(fmt.Sprintf("good%d/a", i), "a")
				if took := time.Since(before); took > 3*quietFor { // for the list of the root, that of the folder, and the file
					t.Errorf("with files %v: the good one %d took %v", isFiles, i, took)
				}
				time.Sleep(2 * time.Second)
			}
			all.Wait()
		})
	}
}

// If all who wait are in one crowd, only an answer of the server lets the wait begin anew. That a silent call gives its place to the next
// one says nothing.
func TestCoreWaitHasAnEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.room.Lists = 1
		var all sync.WaitGroup
		for i := range 30 {
			b.put(fmt.Sprintf("dead%d/a", i), "a")
			b.freeze(fmt.Sprintf("dead%d", i))
			all.Go(func() {
				before := time.Now()
				_, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: fmt.Sprintf("dead%d", i)})
				if took := time.Since(before); !isCode(err, wire.CodeRemoteTimeout) || took > 2*answerLimit { // in the line, and for the answer
					t.Errorf("%d: %v after %v", i, err, took)
				}
			})
		}
		all.Wait()
	})
}

// With an option for the number of connections, a call that hangs keeps one, also when nobody waits for it any more. Then no other call may
// take the next one, and one is left for the transfers.
func TestCoreLimitedConnections(t *testing.T) {
	for _, room := range []Room{{Streams: 1, Lists: 1, Together: 1}, {Streams: 3, Lists: 1, Together: 3}, {Streams: 8, Lists: 4, Together: 10}} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			b.room = room
			b.room.Connection, b.room.IsLimited = "c_1", true
			b.put("good/a", "a")
			for i := range 20 {
				b.put(fmt.Sprintf("dead/%d", i), "a")
				b.put(fmt.Sprintf("dead/d%d/a", i), "a")
			}
			dead, err := b.View.List(t.Context(), b.mustFind("dead"))
			if err != nil {
				t.Fatal(err)
			}
			b.freeze("dead")
			for _, n := range dead {
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				if n.Kind == wire.Folder {
					_, _ = b.View.List(ctx, n.Node)
				} else if r, err := b.View.Open(ctx, n.Node); err == nil {
					_, _ = r.ReadAt(ctx, make([]byte, 1), 0)
				}
				cancel()
			}
			time.Sleep(20 * time.Second)
			if b.together > room.Together || b.most > room.Streams || b.listed > room.Lists {
				t.Errorf("%+v: %d streams and %d lists, %d in all", room, b.most, b.listed, b.together)
			}
			b.thaw("dead")
			b.reads("good/a", "a")

			// A call that has ended for the volume can still have its connection. Only Room knows when that is free.
			b.set(func() { b.room.Together = 0 })
			time.AfterFunc(10*time.Second, func() { b.set(func() { b.room.Together = 1 }) })
			time.Sleep(6 * time.Second)
			before := time.Now()
			b.reads("good/a", "a")
			if took := time.Since(before); took < 4*time.Second || took > 5*time.Second {
				t.Errorf("%+v: it took %v", room, took)
			}
		})
	}
}

// A gate opens, and a call goes out before the core has heard of it. That call is not one from before the outage: whoever wants the same
// waits for it, and that it is silent is remembered.
func TestCoreCallBeforeTheNews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("dead/a", "a")
		b.put("dead/doc", "a").noSize = true
		file, doc := b.mustFind("dead/a"), b.mustFind("dead/doc")
		for what, call := range map[string]func() error{
			"a list":                func() error { _, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "dead"}); return err },
			"a file":                func() error { _, err := b.View.Open(t.Context(), file); return err },
			"a file without a size": func() error { _, err := b.View.Open(t.Context(), doc); return err },
		} {
			b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "no answer"})
			time.Sleep(time.Minute)
			b.freeze("dead")
			b.gates.mu.Lock()
			b.gates.reason = nil // and nobody has heard of it yet
			b.gates.mu.Unlock()
			begun := time.Now()
			var all sync.WaitGroup
			all.Go(func() { _ = call() })
			time.Sleep(time.Millisecond)
			b.gates.shut(nil)
			time.Sleep(10 * time.Second)
			if err := call(); !isCode(err, wire.CodeRemoteTimeout) || what != "a file" && time.Since(begun) > answerLimit {
				t.Errorf("%s: the second program has %v after %v", what, err, time.Since(begun))
			}
			all.Wait()
			begun = time.Now()
			if err := call(); !isCode(err, wire.CodeRemoteTimeout) || time.Since(begun) != 0 {
				t.Errorf("%s: the next program has %v after %v", what, err, time.Since(begun))
			}
			b.thaw("dead")
			time.Sleep(5 * time.Minute)
		}
	})
}

// That one connection has changed says nothing about what is silent at another one.
func TestCoreForgetsOnlyWhatHasChanged(t *testing.T) {
	list := func(b *coreBench, v View) error {
		_, err := v.List(b.Context(), Node{Kind: wire.Folder, Path: "dead"})
		return err
	}
	for _, test := range []struct {
		what      string
		change    func(b *coreBench)
		isForgot  bool
		roomIsOwn bool
	}{
		{"another connection", func(b *coreBench) { b.common.Forget("c_2") }, false, true},
		{"this one", func(b *coreBench) { b.common.Forget("c_2", "c_1") }, true, true},
		{"one below it, perhaps", func(b *coreBench) { b.common.Forget("c_2") }, true, false},
		{"any", func(b *coreBench) { b.common.Forget() }, true, true},
		{"those that wait for the user", func(b *coreBench) { b.common.Forget("") }, false, true},
	} {
		for _, isOnItsWay := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b := newCoreBench(t, "")
				if !test.roomIsOwn {
					b.room.Connection = "c_0"
				}
				b.put("dead/a", "a")
				b.freeze("dead")
				done := make(chan struct{})
				go func() {
					defer close(done)
					if err := list(b, b.View); !isCode(err, wire.CodeRemoteTimeout) {
						t.Error(err)
					}
				}()
				if time.Sleep(time.Second); !isOnItsWay {
					<-done
				}
				test.change(b)
				<-done
				before := time.Now()
				if err := list(b, b.View); !isCode(err, wire.CodeRemoteTimeout) || (time.Since(before) != 0) != test.isForgot {
					t.Errorf("%s has changed, on its way %v: %v after %v", test.what, isOnItsWay, err, time.Since(before))
				}
				b.thaw("dead")
			})
		}
	}
}
