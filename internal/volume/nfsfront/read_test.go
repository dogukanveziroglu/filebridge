package nfsfront

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// long is a text in which every part is another one.
func long(size int) string {
	var b strings.Builder
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "%d ", i)
	}
	return b.String()[:size]
}

// The client asks for up to 17 parts at once, and they come in any order. For the core each one that does not follow the last one is a jump.
func TestReadsComeInOrder(t *testing.T) {
	inBubble(func(t *testing.T) {
		const parts = 100
		text := long(parts*mostRead - 1000)
		v := newMemory()
		v.put("film", text)
		m := mounted(t, v)
		film := m.must("film").Handle
		got := make([]string, parts)
		var all sync.WaitGroup
		for from := 0; from < parts; from += 17 {
			order := rand.Perm(min(17, parts-from))
			for _, i := range order {
				all.Go(func() {
					r, err := m.handler.Read(t.Context(), film, uint64(from+i)*mostRead, mostRead)
					if err != nil || r.IsEnd != (from+i == parts-1) {
						t.Errorf("part %d: %v, %v", from+i, r.IsEnd, err)
					}
					got[from+i] = string(r.Data)
				})
			}
			synctest.Wait()
			if from%2 == 0 {
				time.Sleep(gather)
			}
		}
		all.Wait()
		if strings.Join(got, "") != text {
			t.Error("the content is another one")
		}
		if !slices.IsSorted(v.reads) || len(v.reads) != parts {
			t.Errorf("the reads were at %v", v.reads)
		}
		if n := v.count("open film"); n != 1 {
			t.Errorf("it was opened %d times", n)
		}
	})(t)
}

// Two programs read one file, and one of them waits for nothing of the other.
func TestTwoPlacesAtOnce(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory()
		text := long(100 * mostRead)
		v.put("film", text)
		m := mounted(t, v)
		film := m.must("film").Handle
		release := v.hold("read film")
		ended := make(chan error, 2)
		for _, i := range []int{0, 80} {
			go func() {
				_, err := m.read(film, uint64(i)*mostRead, mostRead)
				ended <- err
			}()
		}
		time.Sleep(time.Second)
		v.mu.Lock()
		if !slices.Equal(v.reads, []int64{0, 80 * mostRead}) {
			t.Errorf("the reads were at %v", v.reads)
		}
		v.mu.Unlock()
		release()
		for range 2 {
			if err := <-ended; err != nil {
				t.Error(err)
			}
		}
		if n := v.count("open film"); n != 1 {
			t.Errorf("it was opened %d times", n)
		}
	})(t)
}

// Zeros would take the place of what is missing, without an error: the client fills up what it believes to be the size.
func TestReadThatIsTooShort(t *testing.T) {
	v := newMemory()
	v.put("short", strings.Repeat("x", 5000))
	m := mounted(t, v)
	file := m.must("short").Handle
	v.change("short", func(f *thingInMemory) { f.text = f.text[:4000] })
	for _, off := range []uint64{0, 3999, 4000, 4500} {
		_, err := m.read(file, off, mostRead)
		m.want(fmt.Sprint("a read at ", off), err, nfs3.ErrIO)
	}
	if got, err := m.read(file, 0, 4000); len(got) != 4000 || err != nil {
		t.Errorf("what is there: %d bytes, %v", len(got), err)
	}
}

func TestFileChangesWhileItIsRead(t *testing.T) {
	v := newMemory()
	text := long(10 * mostRead)
	v.put("film", text)
	m := mounted(t, v)
	film := m.must("film").Handle
	if got, err := m.read(film, 0, mostRead); got != text[:mostRead] || err != nil {
		t.Fatal(err)
	}
	v.put("film", strings.ToUpper(text))
	_, err := m.read(film, mostRead, mostRead)
	m.want("the next part", err, nfs3.ErrStale)
	_, err = m.read(film, mostRead, mostRead)
	m.want("the next part once more", err, nfs3.ErrStale)
	_, err = m.handler.GetAttr(t.Context(), film)
	m.want("the attributes", err, nfs3.ErrStale)
	m.files.closing.Wait()
	if v.openFiles() != 0 {
		t.Errorf("%d files are open", v.openFiles())
	}
}

func TestFilesAreClosed(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory()
		m := mounted(t, v)
		for i := range mostFiles + 100 {
			v.put(fmt.Sprint(i), "x")
			if _, err := m.read(m.must(fmt.Sprint(i)).Handle, 0, 1); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
		m.files.closing.Wait()
		if v.openFiles() != mostFiles {
			t.Errorf("%d files are open", v.openFiles())
		}
		time.Sleep(idleFor / 2)
		last := m.must("1000").Handle
		if _, err := m.read(last, 0, 1); err != nil {
			t.Fatal(err)
		}
		if n := v.count("open 1000"); n != 1 {
			t.Errorf("it was opened %d times", n)
		}
		time.Sleep(idleFor/2 + time.Second)
		if v.openFiles() != 1 {
			t.Errorf("%d files are open after a while, and one is in use", v.openFiles())
		}
		time.Sleep(2 * idleFor)
		if v.openFiles() != 0 || len(m.files.by) != 0 || len(m.files.pieces) != 0 {
			t.Errorf("%d files are open, %d known, and %d parts", v.openFiles(), len(m.files.by), len(m.files.pieces))
		}
	})(t)
}

// While somebody reads a file, nobody asks for the list of its folder. A film does not end because that takes too long.
func TestReadingNeedsNoList(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory()
		v.put("films/film", long(100*mostRead))
		m := mounted(t, v)
		film := m.must("films/film").Handle
		before := v.count("look films/film")
		for i := range 50 {
			if _, err := m.read(film, uint64(i)*mostRead, mostRead); err != nil {
				t.Fatal(err)
			}
			m.stat(film)
			time.Sleep(readFor / 2)
		}
		if n := v.count("look films/film") - before; n != 0 {
			t.Errorf("the core was asked for the file %d times", n)
		}
		time.Sleep(time.Minute) // a pause
		release := v.hold("look films/film")
		began := time.Now()
		if a := m.stat(film); a.Size != 100*mostRead || time.Since(began) > moment {
			t.Errorf("%+v after %v", a, time.Since(began))
		}
		release()
		v.fail("look films/film", wire.Errorf(wire.CodeRemoteUnreachable, "x"))
		m.stat(film)
		if _, err := m.read(film, 60*mostRead, mostRead); err != nil {
			t.Error(err)
		}
	})(t)
}

// The next program can read with the same handle, without asking for attributes first.
func TestWeakFileReadAfterTheClientHasGivenUp(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory()
		v.put("a", "old")
		v.change("a", func(f *thingInMemory) { f.node.IsWeak = true })
		m := mounted(t, v)
		file := m.must("a").Handle
		release := v.hold("read a")
		_, err := m.read(file, 0, 3)
		m.want("while the server is silent", err, nfs3.ErrJukebox)
		release()
		synctest.Wait()
		if m.files.owed != 3 {
			t.Fatalf("the client is owed %d bytes", m.files.owed)
		}
		v.change("a", func(f *thingInMemory) { f.text = "new" })
		time.Sleep(weakFor)
		if got, err := m.read(file, 0, 3); err != nil || got != "new" {
			t.Errorf("with the same handle after a pause: %q, %v", got, err)
		}
		if m.files.owed != 0 {
			t.Errorf("%d bytes are still owed", m.files.owed)
		}
	})(t)
}

// What the client was told to ask for again is kept for it, but not for ever, and not without a limit.
func TestPartsForNobody(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory()
		text := long(100 * mostRead)
		v.put("film", text)
		m := mounted(t, v)
		m.files.atMost = 20 * mostRead
		film := m.must("film").Handle
		release := v.hold("read film")
		read := func(from, to int) (isThere int) {
			var all sync.WaitGroup
			var mu sync.Mutex
			for i := from; i < to; i++ {
				all.Go(func() {
					got, err := m.read(film, uint64(i)*mostRead, mostRead)
					mu.Lock()
					defer mu.Unlock()
					if err == nil && got == text[i*mostRead:(i+1)*mostRead] {
						isThere++
					} else if err != nfs3.ErrJukebox {
						t.Errorf("part %d: %v", i, err)
					}
				})
			}
			all.Wait()
			return isThere
		}
		wants := func(what string, reads, owed, pieces int) {
			t.Helper()
			synctest.Wait()
			v.mu.Lock()
			defer v.mu.Unlock()
			m.mu.Lock()
			defer m.mu.Unlock()
			if len(v.reads) != reads || m.files.owed != owed*mostRead || len(m.files.pieces) != pieces {
				t.Errorf("%s: %d reads, and %d bytes in %d parts wait for the client", what, len(v.reads), m.files.owed, len(m.files.pieces))
			}
		}
		if n := read(0, 16); n != 0 {
			t.Errorf("%d parts are there", n)
		}
		wants("the server is silent", 1, 0, 16)
		release()
		time.Sleep(4 * time.Second)
		wants("the client sleeps", 16, 16, 16)
		if n := read(0, 16); n != 16 {
			t.Errorf("%d parts are there", n)
		}
		wants("the client has them", 16, 0, 0)

		release = v.hold("read film")
		read(0, 90)
		release()
		wants("the program has ended", 16+90, 20, 20)
		time.Sleep(time.Minute)
		wants("after a while", 16+90, 0, 0)

		// Whoever has given up does not hold up others.
		release = v.hold("read film")
		read(0, 16)
		time.Sleep(time.Minute)
		release()
		wants("the first one is there", 16+90+1, 1, 1)
	})(t)
}
