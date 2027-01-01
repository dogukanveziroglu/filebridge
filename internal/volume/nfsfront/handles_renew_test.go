package nfsfront

import (
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

// Each recovery grants access to a fresh handle. An old walk can still be
// in progress when all the later clients have stopped using the folder.
func TestRenewedHandlesExpire(t *testing.T) {
	inBubble(func(t *testing.T) {
		m := mounted(t, newMemory("docs/a", "docs/b"))
		id := m.must("docs").Handle
		renew := func() nfs3.Handle {
			m.mu.Lock()
			defer m.mu.Unlock()
			folder := m.by[id]
			m.renews(folder)
			return folder.handle
		}
		busy := renew()
		m.want("begin the walk", m.opens(busy), nil)
		var old []nfs3.Handle
		for range 32 {
			current := renew()
			m.want("open after recovery", m.opens(current), nil)
			old = append(old, current)
			time.Sleep(walksFor / 2)
			m.mu.Lock()
			m.walks(busy)
			m.mu.Unlock()
		}
		for range int(enteredFor/(walksFor/2)) + 1 {
			time.Sleep(walksFor / 2)
			m.mu.Lock()
			m.walks(busy)
			m.mu.Unlock()
		}
		current := renew()
		m.mu.Lock()
		folder := m.by[id]
		if folder == nil || m.by[busy] != folder || m.by[current] != folder || len(folder.others) != 2 {
			t.Errorf("expected the original, the busy handle and the current one, got %d handles", len(m.by))
		}
		for _, alias := range old {
			if _, entered := m.lists.entered[alias]; entered || m.by[alias] != nil {
				t.Error("an expired renewal is still cached")
				break
			}
		}
		m.mu.Unlock()
		if names, err := m.names(busy, true, 1); err != nil || len(names) != 2 {
			t.Fatalf("could not finish the walk: %v, %v", names, err)
		}
		m.want("use the new handle", m.opens(current), nil)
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
