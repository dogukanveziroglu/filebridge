package store

import (
	"encoding/json/v2"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func vaultOn(id, connection string) Connection {
	return Connection{ID: id, Label: id, Type: "crypt", Options: map[string]string{"password": "hidden"}, BuildsOn: []wire.Reference{{Connection: connection, Path: "a"}}}
}

func TestNeeds(t *testing.T) {
	for _, test := range []struct {
		c    Connection
		want []string
	}{
		{Connection{}, nil},
		{Connection{Options: map[string]string{"jump": "gate"}}, []string{"gate"}},
		{vaultOn("v", "nas"), []string{"nas"}},
		{Connection{BuildsOn: []wire.Reference{{Connection: "a", Name: "x"}, {Connection: "b", Name: "y"}, {Connection: "a", Path: "p", Name: "z"}}}, []string{"a", "b"}},
	} {
		if got := test.c.Needs(); !slices.Equal(got, test.want) {
			t.Errorf("%+v needs %q, want %q", test.c, got, test.want)
		}
	}
}

// The file keeps these names. An older engine must not open it, because it would write to the right server at a wrong place.
func TestFileWithReferences(t *testing.T) {
	c := vaultOn("c_1", "c_nas")
	c.BuildsOn[0].Name, c.Settled = "part", true
	text, err := json.Marshal(c)
	must(t, err)
	if want := `"builds_on":[{"connection":"c_nas","path":"a","name":"part"}],"settled":true`; !strings.Contains(string(text), want) {
		t.Errorf("got %s, want %s in it", text, want)
	}
	if text, _ = json.Marshal(nas()); strings.Contains(string(text), "builds_on") || strings.Contains(string(text), "settled") {
		t.Errorf("a connection of its own has %s", text)
	}

	s := newStore(t)
	for _, add := range []struct {
		c       Connection
		version int
	}{{nas(), 1}, {Connection{ID: "c_noted", Details: Details{Note: "x"}}, 3}, {vaultOn("c_vault", "c_1"), 4}, {Connection{ID: "c_way", Options: map[string]string{"jump": "c_1"}}, 4}} {
		must(t, s.Add(add.c))
		if got := s.content.version(); got != add.version {
			t.Errorf("with %s the version is %d, want %d", add.c.ID, got, add.version)
		}
	}
	s.reopen()
	if got, err := s.Connection("c_vault"); err != nil || !reflect.DeepEqual(got, vaultOn("c_vault", "c_1")) {
		t.Errorf("got %+v, %v", got, err)
	}
	must(t, s.Delete("c_vault"))
	if got := s.content.version(); got != 3 {
		t.Errorf("without a reference the version is %d", got)
	}
}

// A password with which something was written is the only key to it.
func TestSettle(t *testing.T) {
	for name, s := range map[string]Store{"in memory": NewMemory(), "in the file": newStore(t)} {
		t.Run(name, func(t *testing.T) {
			must(t, s.Add(vaultOn("c_1", "c_nas")))
			another := func(c *Connection) error { c.Options["password"] = "another"; return nil }
			looked, err := s.Connection("c_1")
			must(t, err)
			must(t, s.Edit("c_1", nil, another))
			wantCode(t, "a password that nobody has looked with", s.Settle(looked), wire.CodeChanged)
			looked, _ = s.Connection("c_1")
			must(t, s.Settle(looked))
			must(t, s.Settle(looked))

			wantCode(t, "another password", s.Edit("c_1", nil, func(c *Connection) error { c.Options["password"] = "third"; return nil }), wire.CodeOptionDenied)
			wantCode(t, "a second password", s.SetOption("c_1", "password2", "more"), wire.CodeOptionDenied)
			wantCode(t, "no password", s.DeleteOption("c_1", "password"), wire.CodeOptionDenied)
			must(t, s.DeleteOption("c_1", "never set"))
			must(t, s.Edit("c_1", nil, func(c *Connection) error {
				c.Label, c.Settled, c.BuildsOn = "renamed", false, nil
				return nil
			}))
			got, err := s.Connection("c_1")
			if err != nil || got.Label != "renamed" || !got.Settled || len(got.BuildsOn) != 1 || got.Options["password"] != "another" {
				t.Errorf("got %+v, %v", got, err)
			}
			wantCode(t, "a connection that is gone", s.Settle(Connection{ID: "c_gone"}), wire.CodeNotFound)
		})
	}
}

// Perhaps nobody else has the password of a settled connection, so the copy keeps it when somebody deletes that by mistake.
func TestCopyKeepsASettledPassword(t *testing.T) {
	s := newStore(t)
	for _, id := range []string{"c_1", "c_2"} {
		must(t, s.Add(vaultOn(id, "c_nas")))
	}
	must(t, s.Settle(vaultOn("c_1", "c_nas")))
	must(t, s.Delete("c_1"))
	if c, err := s.copy().Connection("c_1"); err != nil || !maps.Equal(c.Options, vaultOn("c_1", "c_nas").Options) {
		t.Errorf("the copy has %+v, %v", c, err)
	}
	must(t, s.Delete("c_2"))
	if c, err := s.copy().Connection("c_2"); err != nil || c.Options["password"] != "" {
		t.Errorf("the copy has %+v, %v", c, err)
	}
}
