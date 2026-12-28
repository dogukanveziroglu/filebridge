package store_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

var _ store.Store = (*store.Memory)(nil)

func add(t *testing.T, s store.Store, c store.Connection) {
	t.Helper()
	if err := s.Add(c); err != nil {
		t.Fatalf("Add(%s): %v", c.ID, err)
	}
}

func TestMemoryIsReady(t *testing.T) {
	if got := store.NewMemory().State(); got != store.Ready {
		t.Errorf("State() = %q, want %q", got, store.Ready)
	}
}

func TestMemorySortsByLabelThenID(t *testing.T) {
	s := store.NewMemory()
	add(t, s, store.Connection{ID: "c_3", Label: "b"})
	add(t, s, store.Connection{ID: "c_2", Label: "a"})
	add(t, s, store.Connection{ID: "c_1", Label: "b"})

	list, err := s.Connections()
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, c := range list {
		got += c.ID + " "
	}
	if want := "c_2 c_1 c_3 "; got != want {
		t.Errorf("order = %q, want %q", got, want)
	}
}

func TestMemoryHandsOutCopies(t *testing.T) {
	s := store.NewMemory()
	options := map[string]string{"host": "a"}
	add(t, s, store.Connection{ID: "c_1", Options: options})
	options["host"] = "changed by the caller of Add"

	c, err := s.Connection("c_1")
	if err != nil {
		t.Fatal(err)
	}
	c.Options["host"] = "changed by the caller of Connection"

	list, err := s.Connections()
	if err != nil {
		t.Fatal(err)
	}
	list[0].Options["host"] = "changed by the caller of Connections"

	c, err = s.Connection("c_1")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Options["host"]; got != "a" {
		t.Errorf("host = %q, want a", got)
	}
}

func TestMemoryAddRefusesKnownID(t *testing.T) {
	s := store.NewMemory()
	add(t, s, store.Connection{ID: "c_1", Label: "first"})
	if err := s.Add(store.Connection{ID: "c_1", Label: "second"}); err == nil {
		t.Error("a second Add with the same id succeeded")
	}
	if c, _ := s.Connection("c_1"); c.Label != "first" {
		t.Errorf("label = %q, want first", c.Label)
	}
}

func TestMemoryAddsAllOrNone(t *testing.T) {
	s := store.NewMemory()
	add(t, s, store.Connection{ID: "c_1", Label: "old"})
	trusted := store.TrustedKey{Address: "a:22", Key: "approved by the user"}
	if err := s.Trust(trusted); err != nil {
		t.Fatal(err)
	}
	keys := []store.TrustedKey{{Address: "a:22", Key: "from a file"}, {Address: "b:22", Key: "from a file"}}
	for _, ids := range [][]string{{"c_2", "c_1"}, {"c_2", "c_2"}} {
		all := []store.Connection{{ID: ids[0]}, {ID: ids[1]}}
		if err := s.AddAll(all, keys); wire.CodeOf(err) != wire.CodeInternal {
			t.Errorf("AddAll(%v): %v", ids, err)
		}
		if _, err := s.Connection("c_2"); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("%v: a part was added", ids)
		}
		if _, found, _ := s.TrustedKey("b:22"); found {
			t.Errorf("%v: a key was added", ids)
		}
	}

	options := map[string]string{"host": "b"}
	if err := s.AddAll([]store.Connection{{ID: "c_2", Options: options}, {ID: "c_3"}}, keys); err != nil {
		t.Fatal(err)
	}
	options["host"] = "changed by the caller"
	if c, err := s.Connection("c_2"); err != nil || c.Options["host"] != "b" {
		t.Errorf("got %v, %v", c, err)
	}
	if _, err := s.Connection("c_3"); err != nil {
		t.Error(err)
	}
	if key, _, _ := s.TrustedKey("a:22"); key != trusted {
		t.Errorf("a trusted key was replaced: %v", key)
	}
	if _, found, _ := s.TrustedKey("b:22"); !found {
		t.Error("the new key is missing")
	}
}

func TestMemoryUnknownID(t *testing.T) {
	s := store.NewMemory()
	_, err := s.Connection("c_1")
	for name, err := range map[string]error{
		"Connection":   err,
		"Delete":       s.Delete("c_1"),
		"Edit":         s.Edit("c_1", nil, func(*store.Connection) error { return nil }),
		"SetOption":    s.SetOption("c_1", "token", "x"),
		"DeleteOption": s.DeleteOption("c_1", "token"),
	} {
		if err == nil || wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("%s: error = %v, want not_found", name, err)
		}
	}
	if list, _ := s.Connections(); len(list) != 0 {
		t.Errorf("a failed call created %v", list)
	}
}

func TestMemoryOptions(t *testing.T) {
	s := store.NewMemory()
	add(t, s, store.Connection{ID: "c_1"}) // no option map at all
	if err := s.SetOption("c_1", "token", "x"); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Connection("c_1"); c.Options["token"] != "x" {
		t.Errorf("options = %v, want token=x", c.Options)
	}
	for range 2 { // the second time the option is already gone
		if err := s.DeleteOption("c_1", "token"); err != nil {
			t.Fatal(err)
		}
	}
	if c, _ := s.Connection("c_1"); len(c.Options) != 0 {
		t.Errorf("options = %v, want none", c.Options)
	}
}

func TestMemoryDelete(t *testing.T) {
	s := store.NewMemory()
	add(t, s, store.Connection{ID: "c_1"})
	if err := s.Delete("c_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Connection("c_1"); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("after Delete: error = %v, want not_found", err)
	}
}

func TestMemoryTrust(t *testing.T) {
	s := store.NewMemory()
	const address = "[::1]:22"
	if _, found, err := s.TrustedKey(address); found || err != nil {
		t.Fatalf("empty store: found = %v, error = %v", found, err)
	}
	for _, key := range []string{"old", "new"} {
		if err := s.Trust(store.TrustedKey{Address: address, Type: "ssh-ed25519", Key: key}); err != nil {
			t.Fatal(err)
		}
		if got, found, err := s.TrustedKey(address); !found || err != nil || got.Key != key {
			t.Errorf("TrustedKey = %v, %v, %v; want key %q", got, found, err, key)
		}
	}
}

// The race detector does the checking here.
func TestMemoryConcurrentUse(t *testing.T) {
	s := store.NewMemory()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			id := fmt.Sprintf("c_%d", i)
			for range 100 {
				_ = s.Add(store.Connection{ID: id, Options: map[string]string{"a": "b"}})
				_ = s.SetOption(id, "token", "x")
				if list, _ := s.Connections(); len(list) > 0 {
					list[0].Options["a"] = "c"
				}
				_ = s.Trust(store.TrustedKey{Address: id})
				_, _, _ = s.TrustedKey(id)
				_ = s.DeleteOption(id, "token")
				_ = s.Delete(id)
			}
		})
	}
	wg.Wait()
}
