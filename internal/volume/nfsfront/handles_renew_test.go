package nfsfront

import (
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

// loses lets the folder docs lose its list while somebody has it open with a handle. It returns the handle that everybody gets then who goes there by its name.
func (m *mount) loses(v *memory, in nfs3.Handle) nfs3.Handle {
	m.Helper()
	time.Sleep(2 * time.Second)
	m.want("open the folder", m.opens(in), nil)
	time.Sleep(2 * time.Second) // the list is not new any more
	v.fail("list docs", hostDown)
	next := m.must("docs").Handle
	v.fail("list docs", nil)
	if next == in {
		m.Fatal("no fresh handle after losing the list")
	}
	return next
}

// A shell stands in a folder for hours and asks for nothing. Meanwhile, the folder loses its list again and again, and others come and go.
func TestHandleOfWhoeverStandsInAFolder(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a", "docs/b")
		m := mounted(t, v)
		shell := m.loses(v, m.must("docs").Handle)
		m.want("the shell goes there", m.opens(shell), nil)
		for current := shell; m.renewed < 10; {
			time.Sleep(time.Hour)
			current = m.loses(v, current)
		}
		if _, err := m.handler.GetAttr(t.Context(), shell); err != nil {
			t.Errorf("the folder in which the shell stands: %v", err)
		}
		if _, err := m.handler.Lookup(t.Context(), shell, "a"); err != nil {
			t.Errorf("a name in it: %v", err)
		}
		if names, err := m.names(shell, true, 1); err != nil || len(names) != 2 {
			t.Errorf("its list: %v, %v", names, err)
		}
	})(t)
}

// However often a folder loses its list, it does not get more and more handles. Those go first with which nobody can be at work.
func TestTooManyHandlesOfAFolder(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a", "docs/b")
		m := mounted(t, v)
		first := m.must("docs").Handle
		busy := m.loses(v, first)
		m.want("a program begins", m.opens(busy), nil)
		for current := busy; m.renewed < 3*mostRenewed; {
			time.Sleep(walksFor / 2)
			if _, err := m.handler.Lookup(t.Context(), busy, "a"); err != nil {
				t.Fatal(err)
			}
			current = m.loses(v, current)
		}
		folder := m.by[first]
		if len(folder.others) != mostRenewed || len(m.by) != mostRenewed+3 { // and the first one, the folder of the volume, and a
			t.Errorf("the folder has %d handles besides the first one, and there are %d in all", len(folder.others), len(m.by))
		}
		for handle := range m.lists.entered {
			if m.by[handle] != folder {
				t.Error("somebody is in a folder with a handle that nobody knows any more")
			}
		}
		for what, handle := range map[string]nfs3.Handle{"the first one": first, "the busy one": busy} {
			if names, err := m.names(handle, true, 1); err != nil || len(names) != 2 {
				t.Errorf("%s: %v, %v", what, names, err)
			}
		}

		// A program can be at work with each of them.
		for m.renewed < 5*mostRenewed {
			for _, handle := range folder.others {
				m.want("open the folder", m.opens(handle), nil)
			}
			m.loses(v, folder.handle)
		}
		if len(folder.others) != mostRenewed || m.by[first] != folder || m.by[folder.handle] != folder {
			t.Errorf("the folder has %d handles besides the first one", len(folder.others))
		}
	})(t)
}

// Somebody reads a file there all the time. The client does not say with which handle, so all of them count as in use, also those whose programs have ended long
// ago. One program goes on from name to name with an old one. If that went, the program would leave the next names out.
func TestHandleOfWhoeverGoesOn(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a", "docs/b")
		m := mounted(t, v)
		first := m.must("docs").Handle
		busy := m.loses(v, first)
		m.want("a program begins", m.opens(busy), nil)
		file := m.must("docs/b").Handle
		for current := busy; m.renewed < 3*mostRenewed; {
			current = m.loses(v, current)
			for range 3 {
				m.stat(file)
				time.Sleep(walksFor / 4)
			}
			if _, err := m.handler.Lookup(t.Context(), busy, "a"); err != nil {
				t.Fatalf("the next name after %d new handles: %v", m.renewed, err)
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		folder, inUse := m.by[first], 0
		for _, other := range folder.others {
			if m.isIn(other) {
				inUse++
			}
		}
		if len(folder.others) != mostRenewed || inUse < mostRenewed-1 { // nobody has come with the newest one yet
			t.Errorf("the folder has %d handles besides the first one, and %d count as in use, so this shows nothing", len(folder.others), inUse)
		}
	})(t)
}

// A program copies a large file for minutes, and then goes on with the next name, with the handle from before the folder has lost its list. In all that time, the
// client has asked only for the attributes of the file. Somebody else looks at the folder, so its last list is still there. An error would leave the name out.
func TestNextNameAfterALargeFile(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a", "docs/b")
		m := mounted(t, v)
		old := m.must("docs").Handle
		m.want("the copy begins", m.opens(old), nil)
		file := m.must("docs/a").Handle
		current := m.loses(v, old)
		m.want("somebody else looks at it", m.opens(current), nil)
		for range 300 {
			m.stat(file)
			m.stat(current)
			time.Sleep(time.Second)
		}
		v.fail("list docs", hostDown)
		v.fail("look docs/b", hostDown)
		if _, err := m.handler.Lookup(t.Context(), old, "b"); err != nil {
			t.Errorf("the next name while the server is away: %v", err)
		}
	})(t)
}

func TestRenewalAfterEviction(t *testing.T) {
	inBubble(func(t *testing.T) {
		m := mounted(t, newMemory("docs/a", "other/b"))
		m.atMost = 1
		id := m.must("docs").Handle
		m.mu.Lock()
		original := m.by[id]
		m.renews(original)
		old := original.handle
		m.mu.Unlock()
		m.must("other")
		if got, attr := m.goesTo(t.Context(), original); got != id || attr != nil {
			t.Error("an evicted folder needs its recoverable id and a fresh attribute lookup")
		}
		m.must("docs")
		m.mu.Lock()
		current := m.by[id]
		if current == nil || current == original {
			m.mu.Unlock()
			t.Fatal("expected a new folder with the same id")
		}
		m.renews(current)
		want := current.handle
		m.mu.Unlock()
		if got, attr := m.goesTo(t.Context(), original); got != want || attr != nil {
			t.Error("late lookup returned an obsolete handle or attributes")
		}
		if _, _, err := m.mayEnter(t.Context(), original, old); err != nfs3.ErrStale {
			t.Errorf("a late ACCESS on an evicted handle returned %v", err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.by[old] != nil || m.by[want] != current || m.isEntered(old) {
			t.Error("a delayed lookup or ACCESS brought back an evicted handle")
		}
	})(t)
}
