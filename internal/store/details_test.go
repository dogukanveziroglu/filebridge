package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestEdit(t *testing.T) {
	sealed := newStore(t)
	for kind, s := range map[string]Store{"in memory": NewMemory(), "in a file": sealed} {
		must(t, s.Add(nas()))
		must(t, s.Trust(TrustedKey{Address: "a:22", Key: "approved by the user"}))
		groups := []string{"home"}
		must(t, s.Edit("c_1", []TrustedKey{{Address: "a:22", Key: "another one"}, {Address: "b:22", Key: "new"}}, func(c *Connection) error {
			c.ID, c.Label, c.Note, c.Groups, c.Options["port"] = "c_other", "New name", "x", groups, "2222"
			return nil
		}))
		groups[0] = "changed by the caller"
		want := nas()
		want.Label, want.Options["port"], want.Details = "New name", "2222", Details{Note: "x", Groups: []string{"home"}}
		check := func(when string) {
			t.Helper()
			got, err := s.Connection("c_1")
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s, %s: got %+v, %v", kind, when, got, err)
				return
			}
			got.Groups[0] = "changed by whoever has asked"
			for address, want := range map[string]string{"a:22": "approved by the user", "b:22": "new"} {
				if key, _, err := s.TrustedKey(address); err != nil || key.Key != want {
					t.Errorf("%s, %s: the key of %s is %q, %v", kind, when, address, key.Key, err)
				}
			}
		}
		check("after a change")
		no := errors.New("no")
		if err := s.Edit("c_1", []TrustedKey{{Address: "c:22"}}, func(c *Connection) error {
			c.Label, c.Groups[0], c.Options["host"] = "half", "half", "half"
			return no
		}); err != no {
			t.Errorf("%s: got %v", kind, err)
		}
		if _, found, _ := s.TrustedKey("c:22"); found {
			t.Errorf("%s: a refused change has added a key", kind)
		}
		check("after a refused change")
		wantCode(t, kind, s.Edit("c_none", nil, func(*Connection) error { return nil }), wire.CodeNotFound)
	}
	sealed.reopen()
	if c, err := sealed.Connection("c_1"); err != nil || c.Note != "x" || c.Label != "New name" {
		t.Errorf("after a restart: %+v, %v", c, err)
	}
}

// An engine without notes has saved the text about an imported connection as an option, which nobody can change.
func TestDescriptionOfBeforeIsTheNote(t *testing.T) {
	s := newStore(t)
	for id, note := range map[string]string{"c_1": "", "c_2": "A note"} {
		one := nas()
		one.ID, one.Note, one.Options[NoteOption] = id, note, "In the cellar"
		must(t, s.Add(one))
	}
	s.reopen()
	for id, want := range map[string][2]string{"c_1": {"In the cellar", ""}, "c_2": {"A note", "In the cellar"}} {
		if c, err := s.Connection(id); err != nil || c.Note != want[0] || c.Options[NoteOption] != want[1] || c.Options["host"] != "nas.example.com" {
			t.Errorf("%s: %+v, %v", id, c, err)
		}
	}
}

// People take passwords out of notes. An older version of the file must not keep them.
func TestWhatIsTakenAwayLeavesTheCopy(t *testing.T) {
	const note, pass = "The PIN is 4711.", "obscured-password"
	for what, test := range map[string]struct {
		change     func(*Connection)
		note, pass string // in the copy afterwards
	}{
		"another note":      {func(c *Connection) { c.Note = "The door is in the cellar." }, "", ""},
		"no note":           {func(c *Connection) { c.Note = "" }, "", ""},
		"no password":       {func(c *Connection) { delete(c.Options, "pass") }, "", ""},
		"an empty password": {func(c *Connection) { c.Options["pass"] = "" }, "", ""},
		"another password":  {func(c *Connection) { c.Options["pass"] = "new" }, note, pass},
		"no host":           {func(c *Connection) { delete(c.Options, "host") }, note, pass},
		"another name":      {func(c *Connection) { c.Label = "New" }, note, pass},
	} {
		s := newStore(t)
		one := nas()
		one.Note = note
		must(t, s.Add(one))
		must(t, s.Add(Connection{ID: "c_2", Options: map[string]string{"pass": "p2"}, Details: Details{Note: "another one"}}))
		must(t, s.Edit("c_1", nil, func(c *Connection) error { test.change(c); return nil }))
		old := s.copy()
		c, err := old.Connection("c_1")
		must(t, err)
		if c.Note != test.note || c.Options["pass"] != test.pass || c.Options["host"] != "nas.example.com" {
			t.Errorf("%s: the copy has the note %q and the options %v", what, c.Note, c.Options)
		}
		if other, err := old.Connection("c_2"); err != nil || other.Note != "another one" || other.Options["pass"] != "p2" {
			t.Errorf("%s: the other connection in the copy: %+v, %v", what, other, err)
		}
	}

	s := newStore(t)
	one := nas()
	one.Note, one.Groups = note, []string{"home"}
	must(t, s.Add(one))
	must(t, s.Delete("c_1"))
	if c, err := s.copy().Connection("c_1"); err != nil || c.Note != "" || len(c.Groups) != 1 {
		t.Errorf("after Delete, the copy has %+v, %v", c, err)
	}

	// An address can lose its password and stay.
	for url, want := range map[string]string{
		"https://nas.example/dav": "", "https://me@nas.example/dav": "", "https://me:new@nas.example/dav": "https://me:old@nas.example/dav",
	} {
		s := newStore(t)
		s.cfg.WithoutSecrets = func(c Connection) map[string]string {
			if strings.Contains(c.Options["url"], "me:") {
				return nil
			}
			return map[string]string{"url": c.Options["url"]}
		}
		s.reopen()
		must(t, s.Add(Connection{ID: "c_1", Options: map[string]string{"url": "https://me:old@nas.example/dav"}}))
		must(t, s.Edit("c_1", nil, func(c *Connection) error { c.Options["url"] = url; return nil }))
		if c, err := s.copy().Connection("c_1"); err != nil || c.Options["url"] != want {
			t.Errorf("after %s, the copy has %q, %v", url, c.Options["url"], err)
		}
	}

	// The first note takes nothing away, and without the password the copy would be worth less.
	s = newStore(t)
	must(t, s.Add(nas()))
	must(t, s.Edit("c_1", nil, func(c *Connection) error { c.Note = "new"; return nil }))
	if c, err := s.copy().Connection("c_1"); err != nil || c.Options["pass"] != pass {
		t.Errorf("after the first note, the copy has %+v, %v", c, err)
	}
}
