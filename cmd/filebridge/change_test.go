package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Somebody leads a connection somewhere else. A secret goes with what the command has seen of the connection, or a password for one server
// could get to another one.
func TestChangeWhereItLeads(t *testing.T) {
	f := startWithMany(t)
	f.listed[0].Where = "seen"
	type options = map[string]string
	for _, test := range []struct {
		args []string
		want wire.ConnectionChange
	}{
		{[]string{"--root", "/volume1/photos", "--same-files"}, wire.ConnectionChange{Root: new("/volume1/photos"), SameFiles: true}},
		{[]string{"--root", ""}, wire.ConnectionChange{Root: new("")}},
		{[]string{"-o", "host=nas2.example", "-o", "port=", "--secret", "pass"}, wire.ConnectionChange{Options: options{"host": "nas2.example", "port": "", "pass": "hunter2"}, Where: "seen"}},
		{[]string{"-o", "acl=public-read", "--make-public"}, wire.ConnectionChange{Options: options{"acl": "public-read"}, Where: "seen", MakePublic: true}},
	} {
		f.change = wire.ConnectionChange{}
		if r := f.run(t, "hunter2\n", append([]string{"connections", "change", "Zoo"}, test.args...)...); r.code != exitOK || !reflect.DeepEqual(f.change, test.want) {
			got, _ := json.Marshal(f.change)
			t.Errorf("%q: %+v, sent %s", test.args, r, got)
		}
		r := f.run(t, "hunter2\n", append([]string{"connections", "copy", "Zoo", "--label", "Zoo 2"}, test.args...)...)
		if want := (wire.NewCopy{Label: "Zoo 2", ConnectionChange: test.want}); test.want.SameFiles {
			if r.code != exitUsage { // nothing depends on a copy
				t.Errorf("a copy with %q: %+v", test.args, r)
			}
		} else if r.code != exitOK || !reflect.DeepEqual(f.copied, want) {
			t.Errorf("a copy with %q: %+v, sent %+v", test.args, r, f.copied)
		}
	}
	for _, args := range [][]string{{"--same-files"}, {"--make-public"}} { // that alone changes nothing
		if r := f.run(t, "", append([]string{"connections", "change", "Zoo"}, args...)...); r.code != exitUsage {
			t.Errorf("%q: %+v", args, r)
		}
	}
}

// Each question of the engine comes with the option of the command that answers it.
func TestChangeSaysWhatHelps(t *testing.T) {
	f := startWithMany(t)
	refuse := func(code wire.Code, details wire.Details) *wire.Error {
		return &wire.Error{Code: code, Message: "no", Details: &details}
	}
	for what, test := range map[string]struct {
		refused *wire.Error
		want    []string
	}{
		"the password again": {refuse(wire.CodeSecretsRequired, wire.Details{Fields: []string{"key", "pass"}}), []string{"Add: --secret key --secret pass\n"}},
		"the same files": {refuse(wire.CodeInUse, wire.Details{SameFiles: true, Uses: &wire.Uses{Transfers: 1}, Volumes: []string{"v_1"}, Connections: []string{"c_a"}}),
			[]string{"If the same files are there, add: --same-files\n", "connections copy c_b --label NAME\n", "!Remove", "!unmount"}},
		"public": {refuse(wire.CodeOptionDenied, wire.Details{Field: "acl", MakePublic: true}), []string{"add: --make-public\n"}},
	} {
		f.noChange = test.refused
		r := f.run(t, "", "connections", "change", "Zoo", "-o", "host=x")
		if r.code != exitError {
			t.Errorf("%s: %+v", what, r)
		}
		contains(t, what, r.errOut, test.want...)
	}
	f.noChange = nil
	if r := f.run(t, "", "connections", "change", "Zoo", "-o", "pass=hunter2"); r.code != exitUsage || strings.Contains(r.errOut, "hunter2") {
		t.Errorf("a password as an argument: %+v", r)
	}
}

// A new sign-in and a new root are two saves, and what waits would go on in the old folder of the new place between them.
func TestSignInWithAnotherRoot(t *testing.T) {
	f := startWithMany(t)
	f.typ, f.noChange = "zoho", wire.Errorf(wire.CodeSetupRequired, "needs a sign-in")
	f.steps = []wire.Draft{{State: wire.DraftDone, Connection: new("c_1")}}
	f.fakeDrafts.saved = true
	r := f.run(t, "", "connections", "change", "c_1", "-o", "region=eu", "--root", "New", "--same-files")
	if r.code != exitUsage || f.begun != nil {
		t.Errorf("got %+v, the sign-in %+v", r, f.begun)
	}
	contains(t, "the root", r.errOut, "leave out --root")
	if r := f.run(t, "", "connections", "change", "c_1", "-o", "region=eu", "--root", "", "--same-files"); r.code != exitError || f.begun == nil || !f.begun.SameFiles {
		t.Errorf("with the root that it has: %+v, the sign-in %+v", r, f.begun)
	}
}

// The command takes the option that it names when the engine asks.
func TestSignInThatMakesPublic(t *testing.T) {
	f := startWithMany(t)
	f.typ = "google cloud storage"
	f.steps = []wire.Draft{{State: wire.DraftDone, Connection: new("c_1")}}
	f.fakeDrafts.saved = true
	r := f.run(t, "", "connections", "sign-in", "c_1", "-o", "object_acl=publicRead", "--make-public")
	if r.code != exitOK || f.begun == nil || !f.begun.MakePublic {
		t.Errorf("got %+v, the sign-in %+v", r, f.begun)
	}
}
