package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// importBehind has two servers behind others: a to b to c, and d to e. Only c and d have something missing.
func importBehind(t *testing.T) (*fakeEngine, *fakeImports) {
	t.Helper()
	f, i := startImport(t)
	entry := func(key string, state wire.ImportState, leadsTo ...string) wire.ImportEntry {
		e := wire.ImportEntry{Key: key, Label: key, Type: "sftp", State: state, LeadsTo: leadsTo, Options: options("host", key+".example")}
		e.Suggested = slices.Contains([]string{"alone", "other", "home"}, key)
		if state == wire.ImportNeeds {
			e.Needs = []string{"pass"}
		}
		return e
	}
	i.preview.Entries = []wire.ImportEntry{
		entry("inner", wire.ImportReady, "gate2"), entry("alone", wire.ImportReady), entry("gate2", wire.ImportReady, "gate"), entry("gate", wire.ImportNeeds),
		entry("other", wire.ImportReady, "door"), entry("door", wire.ImportReady), entry("home", wire.ImportReady, "saved"), entry("saved", wire.ImportKnown),
	}
	return f, i
}

func chosenKeys(c wire.ImportChoice) (keys []string) {
	for _, e := range c.Entries {
		keys = append(keys, e.Key)
	}
	return keys
}

// Without the servers on the way, a connection would lead nowhere.
func TestImportOfServersBehindOthers(t *testing.T) {
	for _, test := range []struct {
		args, input string
		want        []string
	}{
		{"--only inner --only gate", "secret\n", []string{"inner", "gate", "gate2"}},
		{"--only gate --only gate2 --only alone", "secret\n", []string{"gate", "gate2", "alone"}},
		{"--only other", "", []string{"other", "door"}},
		{"--only door --only other", "", []string{"door", "other"}},
		{"--only home", "", []string{"home"}},
		{"--all", "", []string{"alone", "other", "home", "door"}}, // the others need a password
	} {
		f, i := importBehind(t)
		r := f.run(t, test.input, append([]string{"import", "ssh"}, strings.Fields(test.args)...)...)
		if r.code != exitOK || len(i.choices) != 1 || !slices.Equal(chosenKeys(i.choices[0]), test.want) {
			t.Fatalf("%s: %+v, chosen %+v, want %q", test.args, r, i.choices, test.want)
		}
		if at := slices.Index(test.want, "gate"); at >= 0 && i.choices[0].Entries[at].Secrets["pass"] != "secret" {
			t.Errorf("%s: the password is missing: %+v", test.args, i.choices[0])
		}
		if test.args == "--only inner --only gate" {
			contains(t, "preview", r.errOut, "  inner  sftp  ready, but only by name  inner.example\n                                        through: gate2\n", "  gate   sftp  needs the password       gate.example\n")
		}
	}

	// The lines go by the names. The file could lead over another server the next time, and that one would get this password.
	f, i := importBehind(t)
	if r := f.run(t, "secret\n", "import", "ssh", "--only", "inner"); r.code != exitError || len(i.choices) > 0 {
		t.Errorf("a server on the way that nobody has named: %+v, chosen %+v", r, i.choices)
	} else {
		contains(t, "not named", r.errOut, "gate needs the password and is on the way to inner, gate2. Name it with --only too, because the lines on standard input go by these names. Nothing was imported\n")
	}

	// A server on the way can have no files, so its test could fail although everything is right.
	for args, id := range map[string]string{"--only other": "c_other", "--only last": "c_last", "--only door": "c_door"} {
		f, i := importBehind(t)
		last := i.preview.Entries[5]
		last.Key, last.LeadsTo = "last", []string{"door"}
		i.preview.Entries = append(i.preview.Entries, last) // after the server on the way there
		contains(t, args, f.run(t, "", append([]string{"import", "ssh"}, strings.Fields(args)...)...).out, "Test one with: filebridge --home "+f.home+" connections check "+id+"\n")
	}

	// The engine takes one along that this program does not know of.
	f, i = importBehind(t)
	i.along = []wire.Connection{{ID: "c_along", Label: "along"}}
	contains(t, "along", f.run(t, "", "import", "ssh", "--only", "home").out, "Imported 2 connections:\n", "  c_along  along\n")

	// Another program has deleted the server on the way that was there. Nobody was asked for what it lacks.
	f, i = importBehind(t)
	i.refuse = func(wire.ImportChoice) error {
		return &wire.Error{Code: wire.CodeOptionInvalid, Message: "key_file_pass is missing", Details: &wire.Details{Entry: "saved", Field: "key_file_pass"}}
	}
	contains(t, "deleted meanwhile", f.run(t, "", "import", "ssh", "--only", "home").errOut,
		"the connection for saved was deleted meanwhile, and others are reached through it. Nothing was imported. Begin again with: filebridge --home ", " import ssh (changed)\n", "!key_file_pass")

	// A file can have a circle, and the engine says what is wrong with it.
	f, i = importBehind(t)
	i.preview.Entries[3].LeadsTo = []string{"inner"}
	if r := f.run(t, "secret\n", "import", "ssh", "--only", "gate"); r.code != exitOK || len(i.choices) != 1 || len(i.choices[0].Entries) != 3 {
		t.Errorf("a circle: %+v, chosen %+v", r, i.choices)
	}
}
