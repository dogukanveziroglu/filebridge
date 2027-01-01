package nfsfront

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestHandles(t *testing.T) {
	v := newMemory("docs/a.txt", "docs/b.txt", "b.txt")
	m := mounted(t, v)
	a, docs := m.must("docs/a.txt"), m.must("docs")
	if len(a.Handle) != handleSize || a.Handle != m.must("docs/a.txt").Handle {
		t.Error("a file has two handles")
	}
	seen := map[nfs3.Handle]string{}
	for _, path := range []string{"docs", "docs/a.txt", "docs/b.txt", "b.txt", "."} {
		if other, isThere := seen[m.must(path).Handle]; isThere {
			t.Errorf("%s and %s have one handle", path, other)
		}
		seen[m.must(path).Handle] = path
	}
	if other := mounted(t, v); other.must("docs/a.txt").Handle == a.Handle || other.top == m.top {
		t.Error("a handle of one mount is good for another one")
	}

	v.put("docs/a.txt", "another content")
	_, err := m.handler.GetAttr(t.Context(), a.Handle)
	m.want("a file that is another one by now", err, nfs3.ErrStale)
	_, err = m.read(a.Handle, 0, 10)
	m.want("the content of that", err, nfs3.ErrStale)
	now := m.must("docs/a.txt")
	if now.Handle == a.Handle || now.Attr.FileID == a.Attr.FileID {
		t.Error("the new version has the handle of the old one")
	}
	if got, err := m.read(now.Handle, 0, 100); got != "another content" || err != nil {
		t.Errorf("the new version is %q, %v", got, err)
	}
	if m.must("docs").Handle != docs.Handle || m.must("docs").Attr.FileID != docs.Attr.FileID {
		t.Error("the folder is another one, although only something in it has changed")
	}

	v.remove("docs/b.txt")
	for h, path := range seen {
		if path == "docs/b.txt" {
			_, err := m.handler.GetAttr(t.Context(), h)
			m.want("a file that is gone", err, nfs3.ErrStale)
			_, err = m.read(h, 0, 10)
			m.want("its content", err, nfs3.ErrStale)
		}
	}
	v.remove("b.txt")
	v.put("b.txt/", "")
	for h, path := range seen {
		if path == "b.txt" {
			_, err := m.handler.GetAttr(t.Context(), h)
			m.want("a file that is a folder by now", err, nfs3.ErrStale)
		}
	}

	asked := len(v.asked)
	for _, h := range []nfs3.Handle{"", "x", nfs3.Handle(strings.Repeat("x", handleSize)), nfs3.Handle(strings.Repeat("x", 64)), a.Handle[:31], a.Handle + "x"} {
		_, err := m.handler.GetAttr(t.Context(), h)
		m.want(fmt.Sprintf("the handle %q", h), err, nfs3.ErrStale)
		_, err = m.read(h, 0, 1)
		m.want(fmt.Sprintf("a read of the handle %q", h), err, nfs3.ErrStale)
		_, _, err = m.handler.Access(t.Context(), ours, h, nfs3.AccessRead)
		m.want(fmt.Sprintf("the rights for the handle %q", h), err, nfs3.ErrStale)
	}
	if len(v.asked) != asked {
		t.Errorf("the core was asked for that: %v", v.asked[asked:])
	}
}

// The client keeps handles for days. One that was forgotten here has to work again, or a program gets an error for a file that is still the same.
func TestForgottenHandles(t *testing.T) {
	v := newMemory()
	for i := range 40 {
		v.put(fmt.Sprintf("docs/%d.txt", i), fmt.Sprint("content ", i))
	}
	for i := range 20 {
		v.put(fmt.Sprintf("folders/%d/x.txt", i), "x")
	}
	m := mounted(t, v)
	m.atMost = 10
	handles := map[int]nfs3.Handle{}
	docs := m.must("docs").Handle
	for i := range 40 {
		handles[i] = m.must(fmt.Sprintf("docs/%d.txt", i)).Handle
	}
	if n := len(m.by); n > 2*m.atMost+1 {
		t.Errorf("%d handles are known", n)
	}
	// The server asks for that before it lets anybody wait, so it says nothing of a list and asks for none.
	if v.fail("list docs", wire.Errorf(wire.CodeRemoteUnreachable, "x")); !m.handler.Knows(m.top) || !m.handler.Knows(docs) || !m.handler.Knows(handles[0]) {
		t.Error("the handles of the client count as those of a stranger")
	}
	v.fail("list docs", nil)
	oneBit := []byte(handles[0])
	oneBit[0] ^= 1
	for _, wrong := range []nfs3.Handle{"", "x", nfs3.Handle(make([]byte, handleSize)), nfs3.Handle(oneBit), handles[0][1:]} {
		if m.handler.Knows(wrong) {
			t.Errorf("%q counts as a handle of the client", wrong)
		}
	}
	for i, h := range handles {
		if got, err := m.read(h, 0, 100); got != fmt.Sprint("content ", i) || err != nil {
			t.Errorf("%d: %q, %v", i, got, err)
		}
		if a, err := m.handler.GetAttr(t.Context(), h); err != nil || a.Size != uint64(len(fmt.Sprint("content ", i))) {
			t.Errorf("%d: %+v, %v", i, a, err)
		}
	}
	v.put("docs/1.txt", "another content")
	for i := 20; i < 40; i++ {
		m.must(fmt.Sprintf("docs/%d.txt", i))
	}
	_, err := m.handler.GetAttr(t.Context(), handles[1])
	m.want("a forgotten one that is another file by now", err, nfs3.ErrStale)

	// The list of the folder is what says it, so without that nobody knows.
	m.forgetsLists()
	v.fail("list docs", wire.Errorf(wire.CodeRemoteUnreachable, "x"))
	_, err = m.handler.GetAttr(t.Context(), handles[2])
	m.want("a forgotten one while the server is away", err, hostDown)
	v.fail("list docs", nil)
	v.change("docs", func(d *thingInMemory) { d.lost = wire.Errorf(wire.CodeRemoteError, "something is missing") })
	v.remove("docs/3.txt")
	m.forgetsLists()
	_, err = m.handler.GetAttr(t.Context(), handles[3])
	m.want("a forgotten one that is perhaps only missing in the list", err, nfs3.ErrIO)
	_, err = m.handler.GetAttr(t.Context(), handles[4])
	m.want("a forgotten one that is in such a list", err, nil)

	// With its folder nobody knows it any more, until somebody has been in there again.
	for i := range 20 {
		m.must(fmt.Sprintf("folders/%d/x.txt", i))
	}
	_, err = m.handler.GetAttr(t.Context(), handles[5])
	m.want("a file in a forgotten folder", err, nfs3.ErrStale)
	if _, err = m.handler.GetAttr(t.Context(), docs); err != nil {
		t.Errorf("a forgotten folder in one that is known: %v", err)
	}
	if got, err := m.read(handles[5], 0, 100); got != "content 5" || err != nil {
		t.Errorf("a file whose folder is known again: %q, %v", got, err)
	}
	if n := len(m.by); n > 2*m.atMost+1 || len(m.folders) > m.atMost+1 {
		t.Errorf("%d handles and %d folders are known", n, len(m.folders))
	}
}

// The client keeps more files than the table has. Whoever goes through them once more, such as a second "ls -l", comes with one forgotten handle after the
// other. If each of them asked for the list of the folder, that would be hours for 200,000 files.
func TestForgottenHandlesInALargeFolder(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newHuge(20_000)
		m := mounted(t, v)
		m.atMost = 1000
		all, err := m.names(m.top, true, 2000)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range all[:3000] {
			if may, _, err := m.handler.Access(t.Context(), ours, e.Handle, nfs3.AccessRead); may != nfs3.AccessRead || err != nil {
				t.Fatalf("%s: %v, %v", e.Name, may, err)
			}
			if at := m.by[e.Handle]; at == nil || at.name != e.Name {
				t.Fatalf("the handle of %s stands for %+v", e.Name, at)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if n := v.count("list "); n > 2 {
			t.Errorf("the core was asked for the list %d times", n)
		}
		// One that the list does not have can be new.
		before := v.count("list ")
		time.Sleep(freshFor)
		_, err = m.handler.GetAttr(t.Context(), all[0].Handle[:folderSize]+all[1].Handle[:handleSize-folderSize])
		m.want("a handle that nobody has given", err, nfs3.ErrStale)
		if n := v.count("list ") - before; n != 1 {
			t.Errorf("the core was asked for the list %d times", n)
		}
	})(t)
}

// The client reads no more than the size that it was told, and asks for nothing if that is 0. So a program would make an empty copy, without an error.
func TestFilesThatSeemToBeEmpty(t *testing.T) { inBubble(testFilesThatSeemToBeEmpty)(t) }

func testFilesThatSeemToBeEmpty(t *testing.T) {
	v := newMemory("docs/a.txt")
	unmeasured := func(name string) {
		v.change(name, func(f *thingInMemory) {
			f.node.Size, f.node.Version = 0, "unknown "+f.node.MTime.String()
			f.node.File = name + "\x00" + f.node.Version
		})
	}
	v.put("docs/letter", "of which nobody knows the size")
	unmeasured("docs/letter")
	m := mounted(t, v)
	list, err := m.names(m.must("docs").Handle, true, 10)
	if err != nil || len(list) != 2 {
		t.Fatal(list, err)
	}
	letter := list[0]
	if letter.Name != "letter" {
		letter = list[1]
	}
	if letter.Attr.Size != 0 || v.count("open docs/letter") != 0 {
		t.Error("a list has read the file")
	}
	if a := m.stat(letter.Handle); a.Size != 0 || v.count("open docs/letter") != 0 {
		t.Error("the attributes have read the file")
	}
	// Whoever opens it asks first whether he may, and the client takes the size from the answer.
	may, attr, err := m.handler.Access(t.Context(), ours, letter.Handle, nfs3.AccessRead|nfs3.AccessModify)
	if err != nil || may != nfs3.AccessRead || attr == nil || attr.Size != 30 {
		t.Fatalf("%x, %+v, %v", may, attr, err)
	}
	for range 2 {
		if a := m.stat(letter.Handle); a.Size != 30 {
			t.Errorf("then the size is %d", a.Size)
		}
		if got, err := m.read(letter.Handle, 0, 100); got != "of which nobody knows the size" || err != nil {
			t.Errorf("%q, %v", got, err)
		}
		unmeasured("docs/letter") // the core has forgotten it, for example while the computer slept
		time.Sleep(freshFor)
		if again, err := m.names(m.must("docs").Handle, true, 10); err != nil || again[0].Attr.Size == 0 || again[1].Attr.Size == 0 {
			t.Errorf("a list says 0 again: %+v, %v", again, err)
		}
	}
	// The client gives the handle of an old version a new one, and then it does not ask again whether somebody may read.
	v.put("docs/letter", "a new letter")
	unmeasured("docs/letter")
	time.Sleep(readFor)
	_, err = m.handler.GetAttr(t.Context(), letter.Handle)
	m.want("the old version", err, nfs3.ErrStale)
	if now := m.must("docs/letter"); now.Attr.Size != 12 {
		t.Errorf("a look says that the size is %d", now.Attr.Size)
	}

	// An empty file can have got a content since its list.
	v.put("docs/empty", "")
	empty := m.must("docs/empty")
	if _, attr, err := m.handler.Access(t.Context(), ours, empty.Handle, nfs3.AccessRead); err != nil || attr == nil || attr.Size != 0 {
		t.Errorf("an empty file is %+v, %v", attr, err)
	}
	v.put("docs/empty", "not any more")
	if _, attr, err := m.handler.Access(t.Context(), ours, empty.Handle, nfs3.AccessRead); err != nil || attr == nil || attr.Size != 12 {
		t.Errorf("a file that is not empty any more is %+v, %v", attr, err)
	}
	if got, err := m.read(empty.Handle, 0, 100); got != "not any more" || err != nil {
		t.Errorf("%q, %v", got, err)
	}

	for want, reason := range map[nfs3.Status]error{nfs3.ErrFBig: volume.ErrTooLarge, hostDown: wire.Errorf(wire.CodeRemoteTimeout, "x")} {
		v.put("docs/letter", "one more")
		unmeasured("docs/letter")
		time.Sleep(freshFor)
		list, err := m.names(m.must("docs").Handle, true, 10)
		if err != nil {
			t.Fatal(err)
		}
		v.fail("open docs/letter", reason)
		for _, e := range list {
			if e.Name == "letter" {
				_, _, err = m.handler.Access(t.Context(), ours, e.Handle, nfs3.AccessRead)
				m.want("a file that cannot be measured", err, want)
			}
		}
		// An error for a name would be no name for programs that go through the folder. With the size 0 they would read nothing, and hear of no error.
		is, err := m.find("docs/letter")
		if err != nil || is.Attr.Size == 0 {
			t.Errorf("a look at a file that cannot be measured: %+v, %v", is.Attr, err)
		}
		_, err = m.read(is.Handle, 0, 1)
		m.want("a read of a file that cannot be measured", err, nfs3.ErrIO)
		v.fail("open docs/letter", nil)
	}
	m.files.closing.Wait()
	if v.openFiles() != 0 && v.openFiles() != len(m.files.by) {
		t.Errorf("%d files are open", v.openFiles())
	}
}

// Somebody reads the beginning of a file that was just saved, and it is saved once more in the same second. The core still has some of the old content, and
// whoever opens the file later gets nothing of that.
func TestWeakFileThatIsOpenedLater(t *testing.T) {
	const parts = 8
	for _, pause := range []time.Duration{weakFor, 30 * time.Second, 55 * time.Second} {
		inBubble(func(t *testing.T) {
			time.Sleep(time.Hour + time.Second) // the clock of the test begins at midnight, and that would be the time of a list which has only days
			at := time.Now().Truncate(time.Second)
			s := &server{random: rand.New(rand.NewPCG(1, 1)), slow: time.Millisecond, files: map[string]*saved{
				"docs/a": {data: strings.Repeat("1", parts*mostRead), mtime: &at},
			}}
			common := volume.NewCommon(s, openGates{})
			defer common.Close()
			m := mounted(t, volume.NewView(common, wire.Location{Connection: "c_1"}, Shown, func(string) {}))
			first := m.must("docs/a")
			if got, err := m.read(first.Handle, 0, mostRead); err != nil || got[0] != '1' {
				t.Fatal(got[:1], err)
			}
			s.mu.Lock()
			s.files["docs/a"] = &saved{data: strings.Repeat("2", parts*mostRead), mtime: &at}
			s.mu.Unlock()
			time.Sleep(pause)
			again := m.must("docs/a")
			if again.Handle != first.Handle || again.Attr.MTime.Equal(first.Attr.MTime) {
				t.Errorf("after %v, the client keeps what it has: %v and %v", pause, first.Attr.MTime, again.Attr.MTime)
			}
			var all string
			for i := range uint64(parts) {
				got, err := m.read(again.Handle, i*mostRead, mostRead)
				if err != nil {
					t.Fatal(err)
				}
				all += got[:1]
			}
			if all != strings.Repeat("2", parts) {
				t.Errorf("after %v, the parts are from the versions %s", pause, all)
			}
			// When the list has come anew and the last weak reader has gone, the time is the real one, and the client may keep everything.
			time.Sleep(time.Minute)
			m.must("docs/a")
			if now := m.stat(again.Handle).MTime; !now.Equal(at) {
				t.Errorf("the time is %v and not %v", now, at)
			}
		})(t)
	}
}

// The same with parts that somebody was told to ask for again. If he comes, he gets them. If he has given up, nobody else does.
func TestPartsOfAWeakFile(t *testing.T) {
	const parts = 8
	for what, comes := range map[string]bool{"he comes again": true, "he has given up": false} {
		t.Run(what, inBubble(func(t *testing.T) {
			time.Sleep(time.Hour + time.Second) // see above
			at := time.Now().Truncate(time.Second)
			silent := make(chan struct{})
			s := &server{random: rand.New(rand.NewPCG(1, 1)), slow: time.Millisecond, files: map[string]*saved{
				"docs/a": {data: strings.Repeat("1", parts*mostRead), mtime: &at},
			}}
			common := volume.NewCommon(s, openGates{})
			defer common.Close()
			m := mounted(t, volume.NewView(common, wire.Location{Connection: "c_1"}, Shown, func(string) {}))
			file := m.must("docs/a").Handle
			reads := func(from, to uint64, want error) (all string) {
				t.Helper()
				for i := from; i < to; i++ {
					got, err := m.read(file, i*mostRead, mostRead)
					m.want(fmt.Sprint("part ", i), err, want)
					all += got[:min(1, len(got))]
				}
				return all
			}
			s.mu.Lock()
			s.hangs = silent
			s.mu.Unlock()
			reads(0, 1, nfs3.ErrJukebox)
			s.mu.Lock()
			s.hangs = nil
			s.files["docs/a"] = &saved{data: strings.Repeat("2", parts*mostRead), mtime: &at}
			opens := s.opens
			s.mu.Unlock()
			if comes {
				close(silent)
				time.Sleep(2 * time.Second)
				m.stat(file) // another program looks at the file
				time.Sleep(2 * time.Second)
				reads(0, 1, nil)
				if s.opens != opens+1 {
					t.Errorf("the server was asked %d times", s.opens-opens)
				}
				return
			}
			close(silent)
			time.Sleep(weakFor)
			s.mu.Lock()
			s.files["docs/a"] = &saved{data: strings.Repeat("3", parts*mostRead), mtime: &at}
			s.mu.Unlock()
			m.must("docs/a")
			if all := reads(0, parts, nil); all != strings.Repeat("3", parts) {
				t.Errorf("the parts are from the versions %s", all)
			}
		}))
	}
}

// The time is all that the client goes by. If it stays the same, the content stays in its memory, and it can be that of another version.
func TestFilesWhoseVersionsNobodyCanTellApart(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory()
		v.put("a.txt", strings.Repeat("x", 1000))
		weak := func(is bool) { v.change("a.txt", func(f *thingInMemory) { f.node.IsWeak = is }) }
		weak(true)
		m := mounted(t, v)
		file := m.must("a.txt")
		real := *v.files["a.txt"].node.MTime
		last := file.Attr.MTime
		if last.Unix() != real.Unix() || last.Equal(real) || !file.Attr.CTime.Equal(real) {
			t.Errorf("the time is %v, and at the server %v", last, real)
		}
		isNew := func(what string, want bool) {
			t.Helper()
			now := m.stat(file.Handle).MTime
			if now.Equal(last) == want || now.Unix() != real.Unix() {
				t.Errorf("%s: the time was %v and is %v", what, last, now)
			}
			last = now
		}
		isNew("at once", false)
		for range 20 { // somebody reads it, with a pause now and then
			if _, err := m.read(file.Handle, 0, 10); err != nil {
				t.Fatal(err)
			}
			isNew("while somebody reads", false)
			time.Sleep(weakFor / 2)
		}
		time.Sleep(weakFor)
		isNew("after a pause", true)
		isNew("right after that", false)
		news := 0
		for range 60 {
			if _, err := m.read(file.Handle, 0, 10); err != nil {
				t.Fatal(err)
			}
			if now := m.stat(file.Handle).MTime; !now.Equal(last) {
				last = now
				news++
			}
			time.Sleep(3 * time.Second)
		}
		if news < 2 || news > 3 {
			t.Errorf("in three minutes of reading the client has forgotten the content %d times", news)
		}
		// Who has paused can go on, also if nobody can say anything of the folder at the moment.
		time.Sleep(2 * weakFor)
		m.stat(file.Handle)
		v.fail("look a.txt", wire.Errorf(wire.CodeRemoteUnreachable, "x"))
		isNew("while the server is away", true)
		v.fail("look a.txt", nil)
		last = m.stat(file.Handle).MTime
		weak(false)
		time.Sleep(readFor)
		if now := m.stat(file.Handle).MTime; !now.Equal(real) || now.Equal(last) {
			t.Errorf("the version is certain, and the time is %v and not %v", now, real)
		}
	})(t)
}
