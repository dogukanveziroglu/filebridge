package nfsfront

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"weak"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// opens asks what the client asks before a program opens a folder, and mayList with what it then asks before the list.
func (m *mount) opens(dir nfs3.Handle) error {
	may, _, err := m.handler.Access(m.Context(), ours, dir, 0x3f)
	if err == nil && may&nfs3.AccessRead == 0 {
		return nfs3.ErrAcces
	}
	return err
}

func (m *mount) mayList(dir nfs3.Handle) error {
	_, err := m.handler.GetAttr(m.Context(), dir)
	return err
}

// A list ends with an error where something of it is missing, and most programs of macOS do not look at that: the folder is empty for them, or it ends there.
// So the error comes when they open it, and whoever has it open gets the list that was there.
func TestFolderWithoutAList(t *testing.T) {
	away := wire.Errorf(wire.CodeRemoteUnreachable, "nobody is there")
	// lose lets everything in the folder fail, and not only its list.
	lose := func(v *memory, err error) {
		for _, question := range []string{"list docs", "look docs/a", "look docs/b", "look docs/c"} {
			v.fail(question, err)
		}
	}
	begin := func(t *testing.T) (*memory, *mount, nfs3.Handle) {
		v := newMemory("docs/a", "docs/b", "docs/c")
		m := mounted(t, v)
		return v, m, m.must("docs").Handle
	}
	whole := func(t *testing.T, m *mount, docs nfs3.Handle) {
		t.Helper()
		all, err := m.names(docs, true, 2)
		if len(all) != 3 || err != nil {
			t.Errorf("a folder that is open has %d names, %v", len(all), err)
		}
		for _, e := range all {
			began := time.Now()
			if _, err := m.handler.Lookup(t.Context(), docs, e.Name); err != nil || time.Since(began) > moment {
				t.Errorf("a program that lists the folder does not see %s: %v after %v", e.Name, err, time.Since(began))
			}
		}
	}
	t.Run("before anybody has opened it", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		lose(v, away)
		m.want("the folder itself", m.mayList(docs), nil) // ls -l of the folder above asks for that
		m.want("the open", m.opens(docs), hostDown)
		lose(v, nil)
		m.want("the open afterwards", m.opens(docs), nil)
		whole(t, m, docs)
	}))
	t.Run("after a yes that the client remembers", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		m.want("the open", m.opens(docs), nil)
		lose(v, away)
		time.Sleep(freshFor)
		m.want("a program that has just opened it", m.mayList(docs), nil)
		whole(t, m, docs)
		// The client must not go on with what it has of a file: it can be another version by now.
		a, err1 := m.handler.Lookup(t.Context(), docs, "a")
		b, err2 := m.handler.Lookup(t.Context(), docs, "a")
		if err := errors.Join(err1, err2); err != nil || a.Attr.MTime.Equal(b.Attr.MTime) || a.Attr.MTime.Unix() != b.Attr.MTime.Unix() {
			t.Errorf("two looks at a file for which only the last list speaks: %+v and %+v, %v", a.Attr, b.Attr, err)
		}
		for age := time.Duration(0); age < walksFor; age += 5 * time.Second {
			time.Sleep(5 * time.Second)
			m.want("one that opens it without a question", m.mayList(docs), nil)
			whole(t, m, docs)
			m.want("and one for which the client asks", m.opens(docs), nfs3.ErrAcces)
		}
		if l, err := m.handler.ReadDir(t.Context(), m.top, 0, nfs3.Verifier{}, true, 10); err != nil || l.Entries[0].Attr != nil {
			t.Errorf("a list has attributes with which the client opens it: %+v, %v", l.Entries, err)
		}
		// An error for its name would be no name for programs that go through the folder above. So the client gets another handle, and has to ask.
		again, err := m.handler.Lookup(t.Context(), m.top, "docs")
		if err != nil || again.Handle == docs || again.Attr == nil {
			t.Fatalf("a look at it: %+v, %v", again, err)
		}
		m.want("the folder itself", m.mayList(again.Handle), nil)
		m.want("the open with that", m.opens(again.Handle), hostDown)
		time.Sleep(walksFor)
		m.want("the open with the first one, when nobody goes through it any more", m.opens(docs), hostDown)
		lose(v, nil)
		m.want("when the server is back", m.mayList(docs), nil)
		whole(t, m, docs)
		m.want("the open with the other handle", m.opens(again.Handle), nil)
		if now := m.must("docs"); now.Handle != again.Handle || now.Attr.FileID != again.Attr.FileID {
			t.Errorf("a look then says %+v", now)
		}
		lose(v, away)
		time.Sleep(enteredFor)
		m.want("when the client asks before every open again", m.mayList(docs), nil)
		m.want("then", m.opens(docs), hostDown)
	}))
	t.Run("a silent server", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		m.want("the open", m.opens(docs), nil)
		time.Sleep(freshFor)
		release := v.hold("list docs")
		for began := time.Now(); time.Since(began) < silentFor-6*time.Second; time.Sleep(5 * time.Second) {
			asked := time.Now()
			m.want("the last list counts", m.mayList(docs), nil)
			if took := time.Since(asked); took > moment { // lsof asks for this for everything that is mounted
				t.Errorf("it waits for %v", took)
			}
			whole(t, m, docs)
			// The client goes by attributes in a list, and gives a program what it has of a file that can be another one by now.
			if l, err := m.handler.ReadDir(t.Context(), docs, 0, nfs3.Verifier{}, true, 10); err != nil || l.Entries[0].Attr != nil || l.Entries[0].Handle != "" {
				t.Errorf("an old list says more than names: %+v, %v", l.Entries, err)
			}
		}
		m.want("also for whoever opens it", m.opens(docs), nil)
		time.Sleep(10 * time.Second)
		m.want("but not for ever", m.opens(docs), nfs3.ErrAcces)
		m.want("and whoever is in goes on", m.mayList(docs), nil)
		time.Sleep(walksFor)
		m.want("when nobody is in", m.opens(docs), nfs3.ErrJukebox)
		time.Sleep(4 * time.Second)
		m.want("the same once more", m.opens(docs), hostDown)
		release()
		synctest.Wait()
		lose(v, away)
		time.Sleep(5 * time.Second)
		m.want("the error of the server", m.opens(docs), hostDown)
	}))
	t.Run("a silent server, while programs come all the time", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		m.want("the open", m.opens(docs), nil)
		time.Sleep(freshFor)
		for _, question := range []string{"list docs", "look docs/a", "look docs/b", "look docs/c"} {
			defer v.hold(question)()
		}
		for began := time.Now(); time.Since(began) < 10*time.Minute; time.Sleep(time.Second) {
			m.want("the attributes", m.mayList(docs), nil)
			whole(t, m, docs)
		}
	}))
	// The server says "not there" about each name then. For a program that has read the folder a moment ago, that would be a file that somebody has deleted.
	t.Run("a folder that has gone with all that was in it", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		m.want("the open", m.opens(docs), nil)
		for _, name := range []string{"docs/a", "docs/b", "docs/c", "docs"} {
			v.remove(name)
		}
		time.Sleep(freshFor)
		m.want("a program that has just opened it", m.mayList(docs), nil)
		whole(t, m, docs)
		time.Sleep(freshFor + 100*time.Millisecond) // the server is asked once more
		whole(t, m, docs)
		time.Sleep(5 * time.Second)
		m.want("one that opens it later", m.opens(docs), nfs3.ErrAcces)
		time.Sleep(walksFor)
		m.want("when nobody goes through it any more", m.opens(docs), nfs3.ErrStale)
	}))
	t.Run("a file without a size", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		v.change("docs/a", func(is *thingInMemory) { is.node.Size, is.node.Version = 0, "unknown "+is.node.Version })
		m.want("the open", m.opens(docs), nil)
		lose(v, away)
		time.Sleep(freshFor)
		m.want("a program that has just opened it", m.mayList(docs), nil)
		a, err := m.handler.Lookup(t.Context(), docs, "a")
		if err != nil || a.Attr.Size != 1 { // with 0, the client reads nothing, and the program hears of no error
			t.Fatalf("a look at it: %+v, %v", a.Attr, err)
		}
		_, err = m.read(a.Handle, 0, 1)
		m.want("a read", err, nfs3.ErrStale)
	}))
	t.Run("while somebody is in the middle of it", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		m.want("the open", m.opens(docs), nil)
		first, err := m.handler.ReadDir(t.Context(), docs, 0, nfs3.Verifier{}, true, 1)
		m.want("the first part", err, nil)
		lose(v, away)
		for range 10 {
			time.Sleep(20 * time.Second)
			m.want("somebody else", m.opens(docs), nfs3.ErrAcces)
			rest, err := m.handler.ReadDir(t.Context(), docs, first.Entries[0].Cookie, nfs3.Verifier{}, true, 10)
			if len(rest.Entries) != 2 || !rest.IsEnd || err != nil {
				t.Fatalf("the rest has %d names, %v", len(rest.Entries), err)
			}
		}
	}))
	// Its files can be opened by those who know a name, and nobody gets a part of the list.
	t.Run("a list with a gap", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		m.want("the open", m.opens(docs), nil)
		gap := func(err error) { v.change("docs", func(d *thingInMemory) { d.lost = err }) }
		gap(wire.Errorf(wire.CodeRemoteError, "something is missing"))
		time.Sleep(5 * time.Second)
		m.want("the open while the client remembers a yes", m.mayList(docs), nil)
		whole(t, m, docs)
		time.Sleep(enteredFor)
		m.want("the folder itself", m.mayList(docs), nil)
		m.want("the open", m.opens(docs), nfs3.ErrAcces)
		_, err := m.handler.ReadDir(t.Context(), docs, 0, nfs3.Verifier{}, true, 10)
		m.want("the list all the same", err, nfs3.ErrIO)
		if h := m.must("docs/b").Handle; h == "" {
			t.Error("nobody can open its files")
		}
		gap(nil)
		time.Sleep(5 * time.Second)
		m.want("when it is whole again", m.opens(docs), nil)
		whole(t, m, docs)
	}))
	// Nobody asks the server for some names, because the list says whether they are there. A list with a gap does not.
	t.Run("a gap where the names of the system were", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		v.put("docs/._a", "attributes")
		m.want("the open", m.opens(docs), nil)
		v.change("docs", func(d *thingInMemory) { d.lost = wire.Errorf(wire.CodeRemoteError, "something is missing") })
		v.remove("docs/._a")
		v.remove("docs/a")
		time.Sleep(freshFor)
		m.want("a program that has just opened it", m.mayList(docs), nil)
		all, err := m.names(docs, true, 2)
		if len(all) != 4 || err != nil {
			t.Errorf("it has %d names, %v", len(all), err)
		}
		for _, e := range all {
			if _, err := m.handler.Lookup(t.Context(), docs, e.Name); err != nil {
				t.Errorf("a program that lists the folder does not see %s: %v", e.Name, err)
			}
		}
	}))
	t.Run("a folder that nobody may list", inBubble(func(t *testing.T) {
		v, m, docs := begin(t)
		v.fail("list docs", wire.Errorf(wire.CodeRemoteDenied, "no"))
		m.want("the open", m.opens(docs), nfs3.ErrAcces)
		if may, _, err := m.handler.Access(t.Context(), ours, docs, 0x3f); may != nfs3.AccessLookup || err != nil {
			t.Errorf("a program that knows a name in it gets the rights %x, %v", may, err)
		}
		m.want("the folder itself", m.mayList(docs), nil)
		m.must("docs/b")
	}))
}

// The server loses the list of a folder while programs go through it all the time, so at every moment one of them is between the open and the last name. Each of
// them sees all that was there, or hears of an error when it opens the folder: whoever hears it later takes the folder for empty, and a mirror deletes its copy.
func TestFolderLosesItsListWhileProgramsAreInIt(t *testing.T) {
	names, files := map[string][]string{"": {"docs", "large", "other"}, "docs": {"a", "b", "c"}}, []string{"docs/a", "docs/b", "docs/c", "other/d"}
	for i := range 250 { // a program needs longer for it than the client remembers a yes
		names["large"] = append(names["large"], fmt.Sprintf("%03d", i))
		files = append(files, "large/"+names["large"][i])
	}
	for name, loses := range map[string]func(v *memory) (back func()){
		"everything": func(v *memory) func() {
			v.fail(everything, wire.Errorf(wire.CodeRemoteUnreachable, "nobody is there"))
			return func() { v.fail(everything, nil) }
		},
		"one folder": func(v *memory) func() {
			v.fail("list docs", wire.Errorf(wire.CodeRemoteError, "the disk has gone"))
			return func() { v.fail("list docs", nil) }
		},
		"a server that says nothing": func(v *memory) func() { return v.hold("list docs") },
	} {
		t.Run(name, inBubble(func(t *testing.T) {
			v := newMemory(files...)
			m := mounted(t, v)
			quick, slow := newClient(m.handler, m.top), newClient(m.handler, m.top)
			slow.perName = 300 * time.Millisecond
			var heard, seen atomic.Int32
			var all sync.WaitGroup
			end := time.Now().Add(6 * time.Minute)
			for i := range 10 {
				all.Go(func() {
					folder, c := []string{"", "docs"}[i%2], quick
					if i >= 8 {
						folder, c = "large", slow
					}
					for n := 0; time.Now().Before(end); n++ {
						got, err := c.readDir(folder, 1000)
						slices.Sort(got)
						switch {
						case err != nil:
							heard.Add(1)
						case !slices.Equal(got, names[folder]):
							t.Errorf("at %s a program finds %d of %d names in %q, and hears of no error", time.Now().Format(time.TimeOnly), len(got), len(names[folder]), folder)
						default:
							seen.Add(1)
						}
						time.Sleep(time.Duration(17*i+n%13) * time.Millisecond)
					}
				})
			}
			time.Sleep(10 * time.Second)
			back := loses(v)
			time.Sleep(3*time.Minute + 30*time.Second)
			if heard.Load() == 0 {
				t.Error("after three minutes nobody has heard of it")
			}
			back()
			time.Sleep(10 * time.Second)
			heard.Store(0)
			all.Wait()
			if heard.Load() > 0 || seen.Load() == 0 {
				t.Errorf("when the server is back, %d programs hear of an error", heard.Load())
			}
			for _, c := range []*client{quick, slow} {
				c.mu.Lock()
				if len(c.unheard) > 0 {
					t.Errorf("%d times a program had the folder open and heard of an error that most overlook, first %v", len(c.unheard), c.unheard[0])
				}
				c.mu.Unlock()
			}
		}))
	}
}

// A file has another version by now, and the client has heard that. It gives the file the new handle, as long as no program has it open. So after that, the old one
// must not be right again. Otherwise a program opens the file with it just before the client changes it, and reads on in the next version (read: nfs_refresh_fh).
func TestHandleOfAVersionThatIsOver(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a", "docs/b")
		m := mounted(t, v)
		docs := m.must("docs").Handle
		m.want("the way into the folder", m.opens(docs), nil)
		_, err := m.handler.ReadDir(t.Context(), docs, 0, nfs3.Verifier{}, true, 100)
		m.want("the list", err, nil)
		old := m.must("docs/a").Handle
		attr := func(h nfs3.Handle) error { _, err := m.handler.GetAttr(t.Context(), h); return err }
		m.want("the first version", attr(old), nil)
		v.put("docs/a", "the next version")
		time.Sleep(2 * time.Second)
		m.want("when it is over", attr(old), nfs3.ErrStale)
		v.fail(everything, wire.Errorf(wire.CodeRemoteUnreachable, "nobody is there"))
		for range 5 {
			if err := attr(old); err == nil {
				t.Fatal("the handle of a version that is over counts again")
			}
			time.Sleep(time.Second)
		}
		// The client looks for the name again. If it gets the same handle, that one has to be right, or the client goes on asking for ever.
		again, err := m.handler.Lookup(t.Context(), docs, "a")
		m.want("a look for the name", err, nil)
		m.want("the handle that it has", attr(again.Handle), nil)
	})(t)
}

// As long as one call has heard twice that it shall come again, the client takes everything that it remembers for true. So nobody hears it twice.
func TestAskAgainOnlyOnce(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a")
		m := mounted(t, v)
		docs := m.must("docs").Handle
		defer v.hold("look docs/a")()
		var all sync.WaitGroup
		for i := range 20 { // programs come at any time, also while others have just heard it
			all.Go(func() {
				time.Sleep(time.Duration(i) * 1700 * time.Millisecond)
				for try := range 2 {
					_, err := m.handler.Lookup(t.Context(), docs, "a")
					if err == hostDown {
						return
					}
					if try > 0 || err != nfs3.ErrJukebox {
						t.Errorf("program %d hears %v at its call %d", i, err, try+1)
					}
					time.Sleep(4 * time.Second)
				}
			})
		}
		all.Wait()
		time.Sleep(time.Minute)
		m.mu.Lock()
		defer m.mu.Unlock()
		if n := len(m.told); n != 0 {
			t.Errorf("%d questions are remembered", n)
		}
	})(t)
}

func TestCloseForgetsLists(t *testing.T) {
	m := mounted(t, newMemory("a"))
	if err := m.opens(m.top); err != nil {
		t.Fatal(err)
	}
	l := m.kept(m.root, listFor)
	if l == nil {
		t.Fatal("the list is missing")
	}
	m.handler.Close()
	if l.forget.Stop() {
		t.Error("the timer of the list was still running")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.lists.by) != 0 || m.lists.names != 0 || len(m.lists.entered) != 0 {
		t.Error("the handler still keeps lists of the mount")
	}
	// A list that the core was still making can come after Close.
	m.keeps(m.top, m.sorted(nil))
	if len(m.lists.by) != 0 {
		t.Error("the handler kept a late list")
	}
}

// A list with 200,000 names has 20 MiB, and somebody can ask for it once a second. So the old one goes when a new one comes.
func TestOldListsAreGone(t *testing.T) {
	v := newHuge(1000)
	m := mounted(t, v)
	var old []weak.Pointer[listing]
	for range 5 {
		if _, err := m.handler.listed(t.Context(), m.root); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		old = append(old, weak.Make(m.lists.by[m.top]))
		m.mu.Unlock()
	}
	for try := 0; ; try++ {
		runtime.GC()
		isThere := 0
		for _, l := range old {
			if l.Value() != nil {
				isThere++
			}
		}
		if isThere == 1 {
			break
		}
		if try == 100 {
			t.Fatalf("%d of %d lists are in memory", isThere, len(old))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if m.kept(m.root, listFor) == nil {
		t.Error("the last one has gone too")
	}
}

// huge is a view of one folder with many files.
type huge struct {
	*memory
	all []volume.Named
}

func newHuge(n int) *huge {
	h := &huge{memory: newMemory()}
	at := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	for i := range n {
		name := fmt.Sprintf("a file with a name of some length %06d.txt", i)
		h.all = append(h.all, volume.Named{Name: name, Node: volume.Node{Path: name, File: name, Kind: wire.File, Size: 5, MTime: &at, Version: "1"}})
	}
	return h
}

func (h *huge) List(ctx context.Context, folder volume.Node) ([]volume.Named, error) {
	if folder.Path != "" { // a small one beside them
		return h.memory.List(ctx, folder)
	}
	if err := h.ask(ctx, "list "+folder.Path); err != nil {
		return nil, err
	}
	return slices.Clone(h.all), nil
}

func (h *huge) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	i, isThere := slices.BinarySearchFunc(h.all, name, func(n volume.Named, name string) int { return strings.Compare(n.Name, name) })
	if folder.Path != "" || !isThere {
		return h.memory.Look(ctx, folder, name)
	}
	return h.all[i].Node, h.ask(ctx, "look")
}

// Between the open of a folder and the last look at a name in it can be minutes if it has many names, and for all of that time the server can go. A name whose
// look is an error then is left out without a word, and a program that mirrors the folder takes it for deleted, unless it hears of another error.
func TestServerGoesWhileProgramsAreInALargeFolder(t *testing.T) {
	inBubble(func(t *testing.T) {
		const count = 60_000
		v := newHuge(count)
		v.put("docs/a", "a")
		m := mounted(t, v)
		docs := m.must("docs").Handle
		m.want("the open", m.opens(m.top), nil)
		opened, asked := time.Now(), time.Now()
		var cookie uint64
		for n := 0; ; {
			l, err := m.handler.ReadDir(t.Context(), m.top, cookie, nfs3.Verifier{}, false, 1500)
			if err != nil {
				t.Fatalf("the list after %d names: %v", n, err)
			}
			for _, e := range l.Entries {
				time.Sleep(2500 * time.Microsecond)
				now := time.Now()
				if now.Sub(opened) >= time.Minute { // a yes counts for so long
					m.want("once more", m.opens(m.top), nil)
					opened, asked = now, now
				} else if now.Sub(asked) >= time.Second {
					m.want("the attributes", m.mayList(m.top), nil)
					asked = now
				}
				if _, err := m.handler.Lookup(t.Context(), m.top, e.Name); err != nil {
					t.Fatalf("name %d is left out %v after the open: %v", n, time.Since(opened), err)
				}
				if n++; n == 2000 {
					// Another program is in a small folder at that moment. The list of the large one, which is new again and again, must not drive out that one.
					m.want("the open of a small folder", m.opens(docs), nil)
					time.Sleep(freshFor)
					m.want("the attributes of the large one", m.mayList(m.top), nil)
					v.fail(everything, wire.Errorf(wire.CodeRemoteUnreachable, "nobody is there"))
					if _, err := m.handler.Lookup(t.Context(), docs, "a"); err != nil {
						t.Errorf("a name in the small folder is left out: %v", err)
					}
				}
			}
			if l.IsEnd {
				if n != count {
					t.Errorf("the list has %d names", n)
				}
				break
			}
			cookie = l.Entries[len(l.Entries)-1].Cookie
		}
		time.Sleep(walksFor)
		m.want("the next open", m.opens(m.top), hostDown)
	})(t)
}

// A yes for a folder is remembered for a while. A program that goes through 100,000 folders must not make each question a look at all of them.
func TestManyFoldersAreOpened(t *testing.T) {
	inBubble(func(t *testing.T) {
		m := mounted(t, newMemory())
		h, looks := m.handler, 0
		for i := range 20_000 {
			before := len(h.lists.entered)
			h.mu.Lock()
			h.enters(nfs3.Handle(fmt.Sprint(i)))
			h.mu.Unlock()
			if len(h.lists.entered) != before+1 { // old ones have gone
				looks++
			}
			time.Sleep(10 * time.Millisecond)
		}
		if n := len(h.lists.entered); n > 3*int(enteredFor/(10*time.Millisecond)) || looks > 100 {
			t.Errorf("%d folders are remembered, after %d looks at all of them", n, looks)
		}
		if !h.isEntered("19999") || h.isEntered("1") {
			t.Error("the wrong ones are remembered")
		}
	})(t)
}

func TestHugeFolder(t *testing.T) {
	const count = 20_000
	v := newHuge(count)
	m := mounted(t, v)
	for _, isPlus := range []bool{false, true} {
		seen := map[string]bool{}
		all, err := m.names(m.top, isPlus, 300)
		if err != nil {
			t.Fatal(err)
		}
		cookies := map[uint64]bool{}
		for _, e := range all {
			seen[e.Name], cookies[e.Cookie] = true, true
			if e.Cookie < 1<<61 || e.Cookie >= 1<<62 || e.FileID == 0 {
				t.Fatalf("%+v", e)
			}
			if isPlus != (e.Attr != nil && e.Handle != "") {
				t.Fatalf("%+v", e)
			}
		}
		if len(all) != count || len(seen) != count || len(cookies) != count {
			t.Errorf("%d entries with %d names and %d cookies", len(all), len(seen), len(cookies))
		}
	}
	if n := v.count("list "); n > 2 {
		t.Errorf("the core was asked %d times", n)
	}
}

// Somebody makes and deletes files while a program lists the folder, and between two parts the list can also be forgotten. What was there all the time is in
// what the program gets, and once.
func TestListWhileItChanges(t *testing.T) {
	for _, forgets := range []bool{false, true} {
		v := newMemory()
		for i := range 300 {
			v.put(fmt.Sprintf("stays %d", i), "x")
			v.put(fmt.Sprintf("goes %d", i), "x")
		}
		m := mounted(t, v)
		var cookie uint64
		seen := map[string]int{}
		for part := 0; ; part++ {
			l, err := m.handler.ReadDir(t.Context(), m.top, cookie, nfs3.Verifier{byte(part)}, part%2 == 0, 7)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range l.Entries {
				seen[e.Name]++
				cookie = e.Cookie
			}
			if l.IsEnd {
				break
			}
			v.remove(fmt.Sprintf("goes %d", part))
			v.put(fmt.Sprintf("comes %d", part), "x")
			if forgets {
				m.mu.Lock()
				clear(m.lists.by)
				m.mu.Unlock()
			}
		}
		for i := range 300 {
			if n := seen[fmt.Sprintf("stays %d", i)]; n != 1 {
				t.Errorf("forgets %v: %d is there %d times", forgets, i, n)
			}
		}
		for name, n := range seen {
			if n != 1 {
				t.Errorf("forgets %v: %s is there %d times", forgets, name, n)
			}
		}
		if n := v.count("list "); (n == 1) == forgets {
			t.Errorf("forgets %v: the core was asked %d times", forgets, n)
		}
	}
}

// A program that mirrors the folder would delete its copy of what is missing.
func TestListThatIsNotComplete(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a", "docs/b", "docs/c", "other/a")
		v.change("docs", func(d *thingInMemory) { d.lost = wire.Errorf(wire.CodeRemoteError, "something is missing") })
		m := mounted(t, v)
		docs := m.must("docs").Handle
		for _, most := range []int{1, 2, 3, 100} {
			all, err := m.names(docs, true, most)
			m.want("the list", err, nfs3.ErrIO)
			if len(all) != 0 {
				t.Errorf("%d entries, with %d at once", len(all), most)
			}
		}
		other := m.must("other").Handle
		v.put("other/"+strings.Repeat("ş", 512), "the client would cut the name")
		m.want("a name that is too long", m.opens(other), nfs3.ErrAcces)
		v.remove("docs")
		time.Sleep(freshFor)
		_, err := m.names(docs, true, 10)
		m.want("a folder that is gone", err, nfs3.ErrStale)
	})(t)
}

// The client keeps the names of a folder, and parts of lists that nobody has read to their end, as long as the time of the folder is the same. Many servers
// never change it.
func TestTimeOfAFolder(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a", "docs/b", "other/c")
		m := mounted(t, v)
		docs := m.must("docs")
		for range 10 {
			if now := m.stat(docs.Handle); !now.MTime.Equal(docs.Attr.MTime) {
				t.Error("the time is another one, although nobody has listed the folder")
			}
			time.Sleep(time.Hour)
		}
		if n := v.count("list docs"); n != 0 {
			t.Errorf("the folder was listed %d times for its time", n)
		}
		list := func() {
			t.Helper()
			l, err := m.handler.ReadDir(t.Context(), docs.Handle, 0, nfs3.Verifier{}, true, 1)
			if err != nil || l.IsEnd || !l.Directory.MTime.Equal(m.stat(docs.Handle).MTime) {
				t.Fatalf("%+v, %v", l, err)
			}
		}
		list()
		last := m.stat(docs.Handle).MTime
		isNew := func(what string, want bool) {
			t.Helper()
			now := m.stat(docs.Handle).MTime
			if now.Equal(last) == want || now.Unix() != docs.Attr.MTime.Unix() {
				t.Errorf("%s: the time was %v and is %v", what, last, now)
			}
			last = now
		}
		isNew("the same", false)
		time.Sleep(2 * time.Second)
		isNew("still the same", false)
		v.put("docs/new", "x")
		time.Sleep(2 * time.Second)
		isNew("a new file", true)
		isNew("nothing since", false)
		v.put("docs/new", "another version")
		time.Sleep(2 * time.Second)
		isNew("a new version", true)
		v.remove("docs/a")
		time.Sleep(2 * time.Second)
		isNew("one is gone", true)

		// If nobody can say it, the client may not go on with what it has.
		v.fail("list docs", wire.Errorf(wire.CodeRemoteUnreachable, "x"))
		time.Sleep(2 * time.Second)
		isNew("the server is away", true)
		time.Sleep(2 * time.Second)
		isNew("the server is still away", false)
		v.fail("list docs", nil)
		time.Sleep(2 * time.Second)
		isNew("it is back", true)
		release := v.hold("list docs")
		time.Sleep(2 * time.Second)
		began := time.Now()
		isNew("the server is silent", true)
		if took := time.Since(began); took > moment {
			t.Errorf("the attributes have waited for %v", took)
		}
		release()
		synctest.Wait()

		// A window of Finder asks every 5 seconds.
		list()
		time.Sleep(time.Hour)
		before := v.count("list docs")
		for range 12 * 60 {
			m.stat(docs.Handle)
			time.Sleep(5 * time.Second)
		}
		if n := v.count("list docs") - before; n < 55 || n > 61 {
			t.Errorf("a window that is open for an hour has cost %d lists", n)
		}
	})(t)
}

// Somebody has changed a file and puts the old version back. It has its old handle again then, and whoever goes through the folder when the server goes must see it.
func TestVersionThatIsBackWithoutAServer(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a")
		m := mounted(t, v)
		docs, a, first := m.must("docs").Handle, m.must("docs/a").Handle, *v.files["docs/a"]
		v.put("docs/a", "another version")
		time.Sleep(5 * time.Second)
		_, err := m.handler.GetAttr(t.Context(), a)
		m.want("the old version", err, nfs3.ErrStale)
		v.change("docs/a", func(is *thingInMemory) { *is = first })
		time.Sleep(5 * time.Second)
		if again := m.must("docs/a").Handle; again != a {
			t.Fatal("it has another handle")
		}
		m.want("the open of the folder", m.opens(docs), nil)
		v.fail(everything, wire.Errorf(wire.CodeRemoteUnreachable, "x"))
		time.Sleep(2 * time.Second)
		_, err = m.handler.GetAttr(t.Context(), a)
		m.want("the name while the server is away", err, nil)
	})(t)
}

// If a folder was forgotten, nobody knows any more what the client has of it. It can be the beginning of an old list, and for the same time it would go on after
// that, without a name that has come since.
func TestTimeOfAFolderThatWasForgotten(t *testing.T) {
	inBubble(func(t *testing.T) {
		for range 20 { // the order of a list is another one each time
			v := newMemory("docs/a", "docs/b", "docs/c", "docs/d", "docs/e", "other1/x", "other2/x", "other3/x")
			m := mounted(t, v)
			m.atMost = 2
			at := v.files["docs"].node.MTime
			if a := m.must("docs").Attr; !a.MTime.Equal(*at) {
				t.Errorf("the time is %v, and at the server %v", a.MTime, at)
			}
			c := newClient(m.handler, m.top)
			if _, err := c.readDir("docs", 1); err != nil {
				t.Fatal(err)
			}
			v.put("docs/new", "new")
			v.change("docs", func(d *thingInMemory) { d.node.MTime = at }) // as with many servers
			time.Sleep(enteredFor)
			for _, name := range []string{"other1", "other2", "other3"} {
				m.must(name)
			}
			if names, err := c.readDir("docs", 100); len(names) != 6 || err != nil {
				t.Errorf("a program sees %q, %v", names, err)
			}
		}
	})(t)
}

// The same with the handle for a folder that has no list. The client goes by a yes for the last one, and then most programs take the folder for empty.
func TestHandleOfAFolderThatWasForgotten(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a", "other1/x", "other2/x", "other3/x")
		m := mounted(t, v)
		m.atMost = 2
		docs := m.must("docs").Handle
		m.want("the open", m.opens(docs), nil)
		all := map[nfs3.Handle]bool{docs: true}
		for range 3 {
			v.fail("list docs", wire.Errorf(wire.CodeRemoteUnreachable, "x"))
			time.Sleep(2 * openedFor)
			now := m.must("docs").Handle
			if all[now] {
				t.Error("a folder without a list has a handle that the client knows")
			}
			all[now] = true
			m.want("the open while the server is away", m.opens(now), hostDown)
			v.fail("list docs", nil)
			m.want("the open afterwards", m.opens(now), nil)
			for _, name := range []string{"other1", "other2", "other3"} {
				m.must(name)
			}
		}
	})(t)
}

// A search through many folders does not keep their lists.
func TestListsAreForgotten(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory()
		for i := range mostLists + 50 {
			v.put(fmt.Sprintf("%d/a", i), "x")
		}
		m := mounted(t, v)
		for i := range mostLists + 50 {
			if all, err := m.names(m.must(fmt.Sprint(i)).Handle, true, 10); len(all) != 1 || err != nil {
				t.Fatal(all, err)
			}
			time.Sleep(10 * time.Millisecond) // a list that was used a moment ago stays, see atWorkFor
		}
		wants := func(what string, n int) {
			t.Helper()
			m.mu.Lock()
			defer m.mu.Unlock()
			if len(m.lists.by) != n || m.lists.names != n {
				t.Errorf("%s: %d lists with %d names are known", what, len(m.lists.by), m.lists.names)
			}
		}
		wants("after the search", mostLists)
		time.Sleep(listFor)
		wants("after a while", 0)
	})(t)
}

// The system asks for these in every folder, again and again.
func TestNamesOfTheSystem(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a.txt", "docs/._a.txt", "docs/.DS_Store", "docs/.htaccess")
		m := mounted(t, v)
		docs := m.must("docs").Handle
		names := []string{
			".DS_Store", "._a.txt", "._.", "._b", ".Spotlight-V100", ".Trashes", ".fseventsd", ".TemporaryItems", ".apdisk", ".hidden", ".metadata_never_index",
			".metadata_never_index_unless_rootfs",
		}
		before := len(v.asked)
		for _, name := range names {
			_, err := m.handler.Lookup(t.Context(), docs, name)
			m.want(name, err, nfs3.ErrNoEnt)
		}
		if len(v.asked) != before {
			t.Errorf("the core was asked for that: %v", v.asked[before:])
		}
		m.must("docs/.htaccess")
		// If somebody has listed the folder, he has seen them, and they are files as every other one.
		if _, err := m.names(docs, false, 100); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		for _, name := range names {
			_, err := m.handler.Lookup(t.Context(), docs, name)
			want := error(nfs3.ErrNoEnt)
			if name == ".DS_Store" || name == "._a.txt" {
				want = nil
			}
			m.want(name+" after a list", err, want)
		}
	})(t)
}

// Programs that use Cocoa take letters and accents apart when they ask for a name.
func TestNamesInTwoForms(t *testing.T) {
	const name = "Bütçe şubat é.txt"
	v := newMemory(Shown(name))
	m := mounted(t, v)
	apart := norm.NFD.String(name)
	if apart == Shown(name) || Shown(apart) != Shown(name) {
		t.Fatal("the forms are the same")
	}
	if m.must(apart).Handle != m.must(Shown(name)).Handle {
		t.Error("they are two files")
	}
}
