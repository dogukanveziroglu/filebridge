package connection

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Connections of an import are in the form of the store already, so nothing prepares them.
func TestAddAll(t *testing.T) {
	s, f := newService()
	all := []store.Connection{
		{ID: "c_1", Label: "b", Type: "test", Options: map[string]string{"host": "h", "pass": "obscured"}},
		{ID: "c_2", Label: "a", Type: "test"},
	}
	got, err := s.AddAll(all, []store.TrustedKey{{Address: "h:22", Key: "k"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "c_1" || got[1].ID != "c_2" {
		t.Fatalf("got %+v", got)
	}
	if o := got[0].Options; o["host"].Value != "h" || o["pass"] != (wire.OptionValue{Set: true}) {
		t.Errorf("options %+v", o)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls %q", f.calls)
	}
	if c, err := f.Store.Connection("c_1"); err != nil || c.Options["pass"] != "obscured" {
		t.Errorf("stored %+v, %v", c, err)
	}
	if _, found, _ := f.Store.TrustedKey("h:22"); !found {
		t.Error("the key is missing")
	}
	if got, err := s.AddAll(all, nil); err == nil || got != nil {
		t.Errorf("a second time: %v, %v", got, err)
	}
}
