package main

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// startWithMany starts an engine with connections that differ in everything by which people look for them.
func startWithMany(t *testing.T) *fakeEngine {
	t.Helper()
	at := func(hour int) *time.Time {
		return new(time.Date(2026, 12, 27, hour, 0, 0, 0, time.Local))
	}
	host := func(name string) map[string]wire.OptionValue {
		return map[string]wire.OptionValue{"host": {Value: name}}
	}
	f := startFake(t)
	f.listed = []wire.Connection{
		{ID: "c_b", Label: "Zoo", Type: "sftp", Options: map[string]wire.OptionValue{"host": {Value: "a.example"}, "port": {Value: "2222"}}, Groups: []string{"İşler"}, UsedAt: at(9)},
		{ID: "c_a", Label: "Özel", Type: "webdav", Options: map[string]wire.OptionValue{"url": {Value: "https://c.example/dav"}}, UsedAt: at(11)},
		{ID: "c_d", Label: "nas 10", Type: "sftp", Options: host("b.example"), Groups: []string{"Home", "İşler"}},
		{ID: "c_c", Label: "NAS 2", Type: "dropbox", Groups: []string{"Home"}},
		{ID: "local", Label: "This computer", Type: "local", Root: "/", BuiltIn: true},
	}
	return f
}

func TestListInAnOrder(t *testing.T) {
	f := startWithMany(t)
	ids := func(r result) (ids []string) {
		t.Helper()
		if r.code != exitOK || r.errOut != "" {
			t.Errorf("got %+v", r)
		}
		for line := range strings.Lines(r.out) {
			ids = append(ids, strings.Fields(line)[0])
		}
		return ids[1:]
	}
	for _, test := range []struct {
		args []string
		want string
	}{
		{nil, "local c_c c_d c_a c_b"},
		{[]string{"--sort", "name"}, "local c_c c_d c_a c_b"},
		{[]string{"--sort", "server"}, "local c_b c_d c_a c_c"},
		{[]string{"--sort", "type"}, "local c_c c_d c_b c_a"},
		{[]string{"--sort", "used"}, "local c_a c_b c_c c_d"},
		{[]string{"--group", "home"}, "c_c c_d"},
		{[]string{"--group", " IŞLER", "--sort", "used"}, "c_b c_d"},
	} {
		if got := ids(f.run(t, "", append([]string{"connections", "list"}, test.args...)...)); !slices.Equal(got, strings.Fields(test.want)) {
			t.Errorf("%q: got %q, want %s", test.args, got, test.want)
		}
		r := f.run(t, "", append([]string{"connections", "list", "--json"}, test.args...)...)
		var all []wire.Connection
		if err := json.Unmarshal([]byte(r.out), &all); err != nil {
			t.Fatal(err)
		}
		if len(test.args) > 0 && len(all) != len(strings.Fields(test.want)) || len(test.args) > 0 && all[0].ID != strings.Fields(test.want)[0] {
			t.Errorf("%q with --json: %s", test.args, r.out)
		}
	}
	// What the order is about is shown.
	contains(t, "servers", f.run(t, "", "connections", "list", "--sort", "server").out, "SERVER", "a.example:2222", "c.example", "Home, İşler", "!USED")
	contains(t, "uses", f.run(t, "", "connections", "list", "--sort", "used").out, "USED", "2026-12-27 11:00:00", "!SERVER")
	if r := f.run(t, "", "connections", "list", "--group", "nobody\x1b[2J"); r != (result{exitOK, "", "No connection is in the group “nobody\\x1b[2J”.\n"}) {
		t.Errorf("an unknown group: %+v", r)
	}
	if r := f.run(t, "", "connections", "list", "--group", "nobody", "--json"); r != (result{exitOK, "[]\n", ""}) {
		t.Errorf("an unknown group: %+v", r)
	}
	if r := f.run(t, "", "connections", "list", "--sort", "size"); r.code != exitUsage {
		t.Errorf("an unknown order: %+v", r)
	}
}

// A name stands for a connection only if nobody can mean another one.
func TestNamesOfConnections(t *testing.T) {
	f := startWithMany(t)
	const long, other = "c_abcdefghijkl", "c_mnopqrstuvwx"
	f.listed = append(f.listed, wire.Connection{ID: long, Label: "twin"}, wire.Connection{ID: other, Label: "twin"},
		wire.Connection{ID: "c_x", Label: long}, wire.Connection{ID: "c_y", Label: "c_a"})
	for _, test := range []struct{ name, want string }{
		{"Zoo", "c_b"}, {"O\u0308zel", "c_a"}, {"nas 10", "c_d"}, {"c_d", "c_d"},
		{long, long}, {"c_a", "c_a"}, // an id goes first
	} {
		f.deleted = ""
		if r := f.run(t, "", "connections", "rm", test.name); r.code != exitOK || f.deleted != test.want {
			t.Errorf("%q: removed %q, want %s; %+v", test.name, f.deleted, test.want, r)
		}
	}
	f.deleted = ""
	r := f.run(t, "", "connections", "rm", "twin")
	contains(t, "two of them", r.errOut, "2 connections have the name", long+", "+other)
	if r.code != exitUsage || f.deleted != "" {
		t.Errorf("two of them: %+v, removed %q", r, f.deleted)
	}
	// Neither a part nor another spelling will do, and this computer is no connection that somebody has made.
	for _, name := range []string{"zoo", "Zo", "", "This computer"} {
		if r := f.run(t, "", "connections", "rm", name); r.code != exitError || !strings.Contains(r.errOut, "(not_found)") && !strings.Contains(r.errOut, "not_found: ") || f.deleted != "" {
			t.Errorf("%q: %+v, removed %q", name, r, f.deleted)
		}
	}
	for _, command := range [][]string{{"check"}, {"change", "--label", "x"}, {"copy", "--label", "x"}, {"sign-in"}} {
		r := f.run(t, "", append(append([]string{"connections"}, command...), "twin")...)
		contains(t, command[0], r.errOut, "2 connections have the name")
	}
}

func TestChangeDetails(t *testing.T) {
	f := startWithMany(t)
	work := t.TempDir()
	t.Chdir(work)
	if real, err := filepath.EvalSymlinks(work); err != nil || real != work {
		t.Skip("the folder for the test is a link")
	}
	for _, test := range []struct {
		args  []string
		input string
		want  wire.ConnectionChange
	}{
		{[]string{"--label", "NAS"}, "", wire.ConnectionChange{Label: new("NAS")}},
		{[]string{"--note", "x", "--group", "a, b", "--group", "c"}, "", wire.ConnectionChange{Note: new("x"), Groups: &[]string{"a, b", "c"}}},
		{[]string{"--note", "", "--no-groups", "--start", "", "--download-to", ""}, "", wire.ConnectionChange{Note: new(""), Groups: &[]string{}, Start: new(""), DownloadTo: new("")}},
		{[]string{"--note", "-"}, "two\nlines\n", wire.ConnectionChange{Note: new("two\nlines\n")}},
		{[]string{"--start", "photos/2026/"}, "", wire.ConnectionChange{Start: new("photos/2026")}},
		{[]string{"--start", "/"}, "", wire.ConnectionChange{Start: new("/")}}, // the engine says what is wrong
		{[]string{"--download-to", "in"}, "", wire.ConnectionChange{DownloadTo: new(work + "/in")}},
		{[]string{"--download-to", "/srv/a\nb"}, "", wire.ConnectionChange{DownloadTo: new("/srv/a␊b")}},
		{[]string{"--label", "NAS", "--secret", "pass"}, "hunter2\n", wire.ConnectionChange{Label: new("NAS"), Options: map[string]string{"pass": "hunter2"}}},
	} {
		f.change = wire.ConnectionChange{}
		r := f.run(t, test.input, append([]string{"connections", "change", "Zoo"}, test.args...)...)
		if r.code != exitOK || !strings.HasPrefix(r.out, "Changed c_b (Zoo).") || !reflect.DeepEqual(f.change, test.want) {
			got, _ := json.Marshal(f.change)
			t.Errorf("%q: %+v, sent %s", test.args, r, got)
		}
		if tests := strings.Contains(r.out, "Test it with"); tests != (test.want.Options != nil) {
			t.Errorf("%q: %s", test.args, r.out)
		}
	}
	for _, args := range [][]string{
		{"--group", "a", "--no-groups"}, {"--note", "-", "--secret", "pass"}, {},
	} {
		f.change = wire.ConnectionChange{}
		if r := f.run(t, "hunter2\n", append([]string{"connections", "change", "Zoo"}, args...)...); r.code != exitUsage || !reflect.DeepEqual(f.change, wire.ConnectionChange{}) {
			t.Errorf("%q: %+v, sent %+v", args, r, f.change)
		}
	}

	for _, empty := range []string{"", "\n", " \r\n\t\n"} { // echo writes a line break also for nothing
		f.change = wire.ConnectionChange{}
		if r := f.run(t, empty, "connections", "change", "Zoo", "--note", "-", "--label", "x"); r.code != exitError || !strings.Contains(r.errOut, "no note on standard input") || !reflect.DeepEqual(f.change, wire.ConnectionChange{}) {
			t.Errorf("the input %q: %+v, sent %+v", empty, r, f.change)
		}
	}
	if r := f.run(t, "my secret\xff", "connections", "change", "Zoo", "--note", "-"); r.code != exitUsage || strings.Contains(r.errOut, "secret") {
		t.Errorf("a note that is no text: %+v", r)
	}
	if r := f.run(t, "", "connections", "change", "Zoo", "--start", "a\xff"); r.code != exitUsage || !strings.Contains(r.errOut, "UTF-8") {
		t.Errorf("a folder that is no text: %+v", r)
	}

	// A sign-in takes only options. The rest is not lost, and comes after it.
	f.typ, f.noChange = "iclouddrive", wire.Errorf(wire.CodeSetupRequired, "needs a sign-in")
	f.steps = []wire.Draft{{State: wire.DraftDone, Connection: new("c_1")}}
	f.fakeDrafts.saved = true
	r := f.run(t, "hunter2\n", "connections", "change", "c_1", "--label", "Cloud", "--secret", "pass")
	if f.begun == nil || f.begun.Options["pass"] != "hunter2" || f.begun.Label != "" || f.change.Label == nil || f.change.Options != nil {
		t.Errorf("got %+v, the sign-in %+v, and then %+v", r, f.begun, f.change)
	}
}

func TestCopyAConnection(t *testing.T) {
	f := startWithMany(t)
	r := f.run(t, "", "connections", "copy", "Zoo", "--label", "Zoo 2")
	if r.code != exitOK || f.copyOf != "c_b" || !reflect.DeepEqual(f.copied, wire.NewCopy{Label: "Zoo 2"}) ||
		r.out != "Added c_copy (Zoo 2). Test it with: filebridge --home "+f.home+" connections check c_copy\n" {
		t.Errorf("got %+v, copied %+v of %s", r, f.copied, f.copyOf)
	}
	// An empty root is the usual folder of the server, and not the root of the first one.
	if f.run(t, "", "connections", "copy", "Zoo", "--label", "x", "--root", ""); f.copied.Root == nil || *f.copied.Root != "" {
		t.Errorf("copied %+v", f.copied)
	}
	f.copyNotes = []wire.ImportNote{{Code: signInLater, Field: "token", Message: "Only one can use it."}}
	contains(t, "without a sign-in", f.run(t, "", "connections", "copy", "Zoo", "--label", "x").out,
		"Only one can use it.\n", "Sign in with: filebridge --home "+f.home+" connections sign-in c_copy\n", "!Test it")
	contains(t, "json", f.run(t, "", "connections", "copy", "Zoo", "--label", "x", "--json").out, `{"connection":{"id":"c_copy"`, `"notes":[{"code":"sign_in_later"`)
	f.copyOf = ""
	if r := f.run(t, "", "connections", "copy", "Zoo"); r.code != exitUsage || f.copyOf != "" {
		t.Errorf("without a name: %+v", r)
	}
}

// Without a target, a copy goes into the folder for downloads, and says so, because nobody has typed that.
func TestCopyIntoTheFolderForDownloads(t *testing.T) {
	f := startWithMany(t)
	f.queue.set(wire.Transfer{ID: "t_1", State: wire.TransferFinished, Operation: wire.OperationCopy, Files: wire.FileCounts{Total: 1, Done: 1}})
	f.listed[0].DownloadTo = ourNames.OnThisComputer(ours("/home/anna/a␊b"))
	r := f.run(t, "", "cp", "c_b:docs/a.txt")
	want := &wire.Location{Connection: wire.LocalID, Path: ours("/home/anna/a␊b")}
	if r.code != exitOK || f.queue.created == nil || !reflect.DeepEqual(f.queue.created.Target, want) || len(f.queue.created.Sources) != 1 {
		t.Errorf("got %+v, created %+v", r, f.queue.created)
	}
	lineBreak := `a\x0ab`
	if onWindows {
		lineBreak = "a␊b" // which is what the disk has there
	}
	contains(t, "the folder", r.errOut, "for downloads of this connection: "+strings.TrimSuffix(onScreen("/home/anna/a"), "a")+lineBreak+"\n")
	f.queue.created = nil
	r = f.run(t, "", "cp", "c_a:docs/a.txt")
	contains(t, "no folder", r.errOut, "no folder for downloads", "connections change c_a --download-to FOLDER")
	for _, args := range [][]string{{"c_a:docs/a.txt"}, {"/etc/hosts"}, {}} {
		if r := f.run(t, "", append([]string{"cp"}, args...)...); r.code != exitUsage || f.queue.created != nil {
			t.Errorf("%q: %+v, created %+v", args, r, f.queue.created)
		}
	}
	if r := f.run(t, "", "cp", "c_b:a", "c_b:b"); r.code != exitOK || f.queue.created.Target.Connection != "c_b" {
		t.Errorf("with two places the last one is the target: %+v, %+v", r, f.queue.created)
	}
}
