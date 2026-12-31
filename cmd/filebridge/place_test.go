package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const nasID, otherID, colonID, gateID = "c_aaaaaaaaaaaa", "c_bbbbbbbbbbbb", "c_cccccccccccc", "c_dddddddddddd"

// startWithAddresses starts an engine that knows a few connections and addresses. The function returns what the commands have asked it since
// the last call, without what they ask to find out which connection is meant.
func startWithAddresses(t *testing.T) (f *fakeEngine, asked func() string) {
	t.Helper()
	f = startFake(t)
	f.listed = []wire.Connection{
		{ID: nasID, Label: "NAS", Type: "sftp"}, {ID: otherID, Label: "two", Type: "sftp"}, {ID: "c_eeeeeeeeeeee", Label: "two", Type: "sftp"},
		{ID: colonID, Label: "Music: old", Type: "sftp"}, {ID: "c_ffffffffffff", Label: "Music", Type: "sftp"},
		{ID: gateID, Label: "Inner", Type: "sftp", Options: map[string]wire.OptionValue{jumpOption: {Value: nasID}}},
		{ID: "c_gggggggggggg", Label: "B\u00fccher", Type: "sftp"},
		{ID: wire.LocalID, Label: "This computer", Type: "local", BuiltIn: true},
	}
	match := func(all ...wire.Match) wire.Address {
		return wire.Address{Matches: all, Types: []string{"sftp"}, Root: "/"}
	}
	f.addresses = map[string]wire.Address{
		"sftp://nas.example/srv/x":     match(wire.Match{Connection: nasID, Path: "srv/x"}),
		"sftp://nas.example/":          match(wire.Match{Connection: nasID}),
		"file:///etc":                  match(wire.Match{Connection: wire.LocalID, Path: "etc"}),
		"sftp://two.example/x":         match(wire.Match{Connection: otherID, Path: "x"}, wire.Match{Connection: nasID, Path: "a b"}),
		"sftp://inner.example/x y":     match(wire.Match{Connection: gateID, Path: "x y"}),
		"sftp://new.example/x y":       match(),
		"sftp://both.example/x":        match(wire.Match{Connection: gateID, Path: "x"}, wire.Match{Connection: nasID, Path: "srv/x"}),
		"sftp://nas.example/top":       {OtherRoot: []string{nasID}, Types: []string{"sftp"}, Root: "/"},
		"smb://nas.example/top":        {OtherRoot: []string{nasID}, Types: []string{"smb"}},
		"sftp://nas.example/etc":       {OtherRoot: []string{gateID, nasID}, Types: []string{"sftp"}, Root: "/"},
		"sftp://inner.example/etc":     {OtherRoot: []string{gateID}, Types: []string{"sftp"}, Root: "/"},
		"https://nas.example/what?.md": {Matches: []wire.Match{{Connection: nasID, Path: "what"}}, Types: []string{"webdav"}, Notes: []wire.ImportNote{{Code: "rest_left_out"}}},
		"sftp://a:geheim@nas.example/": {Matches: []wire.Match{{Connection: nasID}}, LeftOut: []string{"password"}},
		"s3://KEY@nas.example/":        {Matches: []wire.Match{{Connection: nasID}}, LeftOut: []string{"access_key_id"}},
	}
	var mu sync.Mutex
	var all strings.Builder
	real := f.server.Config.Handler
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		mu.Lock()
		if path := r.URL.Path; path != "/v1/hello" && path != "/v1/addresses" && path != "/v1/connections" && path != "/v1/engine" {
			all.WriteString(r.Method + " " + r.URL.RequestURI() + " " + string(body) + "\n")
		}
		mu.Unlock()
		real.ServeHTTP(w, r)
	})
	return f, func() string {
		mu.Lock()
		defer mu.Unlock()
		defer all.Reset()
		return all.String()
	}
}

// "ls NAS" is a connection, so its error sends whoever means a folder to ./NAS. That has to work.
func TestListThisComputer(t *testing.T) {
	f, asked := startWithAddresses(t)
	home, err := filepath.EvalSymlinks(f.home) // on a Mac, the folder for temporary files is behind a link, and .. leads to the one above its target
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	at := func(path string) string {
		return "/v1/connections/local/files?path=" + url.QueryEscape(strings.Trim(filepath.ToSlash(path), "/")) + " "
	}
	for arg, want := range map[string]string{
		"./NAS": at(here + "/NAS"), "./NAS/": at(here + "/NAS"), ".": at(here), "../x": at(filepath.Dir(here) + "/x"), "~/NAS": at(home + "/NAS"), "~": at(home), filepath.Join(here, "NAS"): at(here + "/NAS"),
		"NAS": "/v1/connections/" + nasID + "/files?path= ", "Music/x": "",
	} {
		r := f.run(t, "", "ls", arg)
		if got := asked(); !strings.Contains(got, want) || (want == "") != (got == "") {
			t.Errorf("ls %s asks %q, and not %q: %s", arg, got, want, r.errOut)
		}
	}
}

// Windows leaves *.jpg to the programs.
func TestFilesForASign(t *testing.T) {
	folder := t.TempDir()
	t.Chdir(folder)
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.jpg", "B.JPG", "c.png", "a[1].txt", "a1.txt", "2025/x.jpg", "2025/y.txt", "2026/x.jpg", "2026/z/x.jpg", "x.jpg"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	a := &app{connections: []wire.Connection{{ID: "c_hhhhhhhhhhhh", Label: "NAS"}, {ID: "c_iiiiiiiiiiii", Label: "Work/Home"}}} // no place here needs the engine
	names := func(args ...string) string {
		all, err := a.filesFor(t.Context(), args)
		for i, path := range all {
			if below, err := filepath.Rel(here, path); err == nil && filepath.IsAbs(path) {
				all[i] = filepath.ToSlash(below)
			}
		}
		return fmt.Sprint(all, err)
	}
	for want, args := range map[string][]string{
		"[B.JPG a.jpg x.jpg NAS:*.jpg c.png] <nil>":  {"*.jpg", "NAS:*.jpg", "c.png"},
		"[a[1].txt] <nil>":                           {"A[1].t?t"},
		"[c.png] <nil>":                              {filepath.Join(here, "?.png")},
		"[2025/x.jpg 2026/x.jpg] <nil>":              {"20*/x.jpg"},
		"[2025 2026] <nil>":                          {"*" + string(filepath.Separator)}, // and no file: rm deletes what comes out of this
		"[2025/x.jpg 2025/y.txt 2026/x.jpg] <nil>":   {"202?/*.*"},
		`[] nothing on this computer fits "*.gif"`:   {"c.png", "*.gif"},
		`[] nothing on this computer fits "none/*"`:  {"none/*"},
		`[] nothing on this computer fits "c.png/*"`: {"c.png/*"},
	} {
		if got := names(args...); got != want {
			t.Errorf("%q: %s, and not %s", args, got, want)
		}
	}
	if got := names("Work/Home:*.jpg"); !strings.Contains(got, "can mean two things") {
		t.Errorf("a connection with a slash in its name: %s", got)
	}
	if got, err := a.matching(t.Context(), []string{"*.jpg"}); err != nil || (len(got) == 3) != ourNames.HasDrives {
		t.Errorf("on this system, *.jpg is %q, %v", got, err)
	}
	if os.Getuid() > 0 { // a copy would lack something, and nobody would hear it
		if err := os.Chmod("2026", 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod("2026", 0o700)
		if got := names("20*/*.jpg"); !strings.Contains(got, "a folder cannot be read") {
			t.Errorf("beside a folder that cannot be read: %s", got)
		}
	}
}

func TestMarkBeforeAPassword(t *testing.T) {
	if got, err := readLine(bufio.NewReader(strings.NewReader("\ufeffhunter2\r\nnext\n"))); got != "hunter2" || err != nil {
		t.Errorf("read %q, %v", got, err)
	}
}

// Every command takes the name of a connection and an address where it takes its ID.
func TestNamesAndAddressesInCommands(t *testing.T) {
	f, asked := startWithAddresses(t)
	f.queue.set(taking(wire.OperationDelete, wire.TransferFinished, 1))
	f.changes.all = []wire.Change{{ID: "w_1", Connection: nasID, Path: "old", State: wire.ChangeKept}}
	f.walks.answers = []wire.Walk{{State: wire.WalkDone, IsProven: true}}
	const place = `{"connection":"` + nasID + `","path":"srv/x"}`
	for _, test := range []struct {
		args string // P is the place
		want string
	}{
		{"ls P", "GET /v1/connections/" + nasID + "/files?path=srv%2Fx "},
		{"cp P /", `"sources":[` + place},
		{"cp /etc P", `"target":` + place},
		{"mv P local:tmp", `"sources":[` + place},
		{"mv local:tmp/a P", `"target":` + place},
		{"rm P", `"sources":[` + place},
		{"rename P y", `"target":{"connection":"` + nasID + `","path":"srv"},"name":"y"`},
		{"mkdir P", "POST /v1/connections/" + nasID + `/folders {"path":"srv/x"`},
		{"touch P", "POST /v1/connections/" + nasID + `/files {"path":"srv/x"`},
		{"find P", `"at":[` + place}, {"size P", `"at":[` + place},
		{"share P --yes", "/v1/connections/" + nasID + "/links?path=srv%2Fx"},
		{"links P", "GET /v1/links?connection=" + nasID + "&path=srv%2Fx"},
		{"versions P", "GET /v1/connections/" + nasID + "/versions?path=srv%2Fx"},
		{"versions save P v_1", "POST /v1/connections/" + nasID + `/versions/save {"path":"srv/x"`},
		{"mount P --name x", `"connection":"` + nasID + `","path":"srv/x"`},
		{"unsent save w_1 P", place},
		{"unsent retry w_1 P", `"path":"srv/x"`},
	} {
		for _, written := range []string{nasID + ":srv/x", "NAS:srv/x", "sftp://nas.example/srv/x", "sftp://both.example/x"} {
			var args []string
			for word := range strings.FieldsSeq(test.args) {
				args = append(args, strings.Replace(word, "P", written, 1))
			}
			f.volumes.all = nil
			r := f.run(t, "", args...)
			if got := asked(); r.code == exitUsage || !strings.Contains(got, test.want) || strings.Contains(got, "NAS:") || strings.Contains(got, "sftp:") {
				t.Errorf("%q: got %+v, asked %s\nwant %s", args, r, got, test.want)
			}
		}
	}
}

// The trash of a connection has its name as every other place has it.
func TestTrashByName(t *testing.T) {
	f, _ := startWithAddresses(t)
	for _, name := range []string{"NAS", "NAS:", nasID} {
		if r := f.run(t, "", "trash", name, "--json"); r.code != exitOK {
			t.Errorf("%s: got %+v", name, r)
		}
	}
	for name, want := range map[string]string{"nas": `perhaps you mean "NAS"`, "two": "2 connections have the name", "": "the ID of the connection is empty"} {
		for _, args := range [][]string{{"trash", name}, {"trash", "empty", name, "--yes"}, {"trash", "forget", "--missing", name}} {
			if r := f.run(t, "", args...); r.code == exitOK || !strings.Contains(r.errOut, want) {
				t.Errorf("%q: got %+v", args, r)
			}
		}
	}
}

func TestPlacesThatNameNoConnection(t *testing.T) {
	f, asked := startWithAddresses(t)
	for _, test := range []struct {
		place string
		code  int
		texts []string
	}{
		{"two:x", exitUsage, []string{"2 connections have the name", otherID + ", c_eeeeeeeeeeee"}},
		{"Music: old:x", exitUsage, []string{"ends at the first colon", colonID + ", c_ffffffffffff"}},
		{"Music: old", exitUsage, []string{colonID + ", c_ffffffffffff"}},
		{"Nobody:x", exitError, []string{`no connection has the ID or the name "Nobody"`, "connections", "!perhaps"}},
		{"nas:x", exitError, []string{`no connection has the ID or the name "nas"; perhaps you mean "NAS"; to see all of them, use: `}},
		{"nas.example:2222", exitError, []string{`no connection has the ID or the name "nas.example"`, "write sftp://"}},
		{"anna:geheim@nas.example:x", exitError, []string{`the name "anna"`, "!geheim"}},
		{"sftp://nowhere.example/x", exitError, []string{"the name of the server is not right", "option_invalid"}},
		{"sftp://new.example/x y", exitError, []string{"no connection leads there; to add one, use: ", "connections add " + quote("sftp://new.example/x y") + "\n"}},
		{"sftp://nas.example/top", exitError, []string{"“NAS” leads to this server, but not to this folder", "connections copy " + nasID + " --label NAME --root /\n"}},
		{"smb://nas.example/top", exitError, []string{"--root " + map[bool]string{false: "''", true: `""`}[onWindows] + "\n"}},
		{"sftp://two.example/x", exitUsage, []string{"several connections lead there", otherID + ":x (two), " + quote(nasID+":a b") + " (NAS)"}},
		{"sftp://nas.example/etc", exitError, []string{"“NAS” leads to this server", "connections copy " + nasID}}, // a copy of the other one would not do
		{"sftp://inner.example/etc", exitError, []string{"no connection leads there; to add one"}},
		{"https://nas.example/what?.md", exitUsage, []string{"it would mean another file", "write %3F for a ?"}},
		{"sftp://nas.example/srv/x ", exitUsage, []string{"begins or ends with a space", "%20"}},
		{" sftp://nas.example/srv/x", exitError, []string{"no connection has"}},
		{"sftp://a:geheim@nas.example/\xff", exitUsage, []string{"the address is not valid UTF-8", "!geheim"}},
		{"sftp://inner.example/x y", exitUsage, []string{"goes over another server, so from here the name can mean another one", quote(gateID+":x y") + " (Inner)"}},
		{"sftp://a:geheim@nas.example/", exitUsage, []string{"has a password in it", "!geheim"}},
		{"s3://KEY@nas.example/", exitUsage, []string{"has a key in it", "!KEY"}},
	} {
		for _, args := range [][]string{{"ls", test.place}, {"cp", "local:x", test.place}, {"rm", test.place}, {"mv", "local:x", test.place}, {"mkdir", test.place}} {
			if strings.HasSuffix(test.place, "/") && args[0] == "rm" {
				continue // where it says that it is the root
			}
			r := f.run(t, "", args...)
			if got := asked(); r.code != test.code || r.out != "" || got != "" {
				t.Errorf("%q: got %+v, asked %s", args, r, got)
			}
			contains(t, strings.Join(args, " "), r.errOut, test.texts...)
		}
	}
	// The slash behind a server is the top of it, and not the home folder. The engine says why that cannot go.
	f.queue.set(taking(wire.OperationDelete, wire.TransferFinished, 1))
	if r := f.run(t, "", "rm", "sftp://nas.example/"); f.queue.created == nil || f.queue.created.Sources[0].Location != (wire.Location{Connection: nasID}) {
		t.Errorf("rm of the top: %+v, sent %+v", r, f.queue.created)
	}
	// A place that would be another one than people see.
	for text, args := range map[string][]string{
		"sftp://nas.example/srv/x/\" ends":   {"rm", "sftp://nas.example/srv/x/"},
		"write it without the slash":         {"rm", "sftp://a:geheim@nas.example/x/"},
		"the address does not name what":     {"mv", "sftp://a:geheim@nas.example/x/..", "NAS:"},
		"only the name of a folder does":     {"touch", "sftp://a:geheim@nas.example/x/"},
		"the new name is an address":         {"rename", "NAS:a.txt", "sftp://a:geheim@nas.example/x"},
		"and not an address":                 {"connections", "check", "sftp://a:geheim@nas.example/x"},
		"the name of a connection ends at":   {"unsent", "retry", "w_1", "Music: old:x"},
		"2 connections have the name":        {"unsent", "retry", "w_1", "two:x"},
		"does not name what it means":        {"rm", "sftp://nas.example/srv/x/.."},
		"NAS:b.txt\" is a place; write only": {"rename", "NAS:a.txt", "NAS:b.txt"},
		"written as " + nasID + ":PATH":      {"unsent", "retry", "w_1", otherID + ":x"},
	} {
		asked()
		f.changes.all = []wire.Change{{ID: "w_1", Connection: nasID, Path: "old", State: wire.ChangeKept}}
		r := f.run(t, "", args...)
		if r.code != exitUsage {
			t.Errorf("%q: got %+v", args, r)
		}
		contains(t, strings.Join(args, " "), r.errOut, text, "!geheim")
		if got := asked(); strings.Contains(got, "POST") {
			t.Errorf("%q: asked %s", args, got)
		}
	}
}

// In an address %2e is a dot and %2f a slash, so what is written with them must not lose more than people see.
func TestAddressThatEndsWithACode(t *testing.T) {
	f, asked := startWithAddresses(t)
	f.queue.set(taking(wire.OperationDelete, wire.TransferFinished, 1))
	for end, text := range map[string]string{
		"/%2e": "does not name what it means", "/.%2F": "does not name what it means", "%2f%2E/": "does not name what it means",
		"/%2E%2e": "does not name what it means", "%2f": "ends with a slash",
	} {
		place := "sftp://nas.example/srv/x" + end
		f.addresses[place] = wire.Address{Matches: []wire.Match{{Connection: nasID, Path: "srv/x"}}}
		for _, args := range [][]string{{"rm", place}, {"rm", "NAS:y", place}, {"mv", place, "NAS:"}, {"rename", place, "y"}} {
			r := f.run(t, "", args...)
			if got := asked(); r.code != exitUsage || strings.Contains(got, "POST") {
				t.Errorf("%q: got %+v, asked %s", args, r, got)
			}
			contains(t, strings.Join(args, " "), r.errOut, text)
		}
	}
	// These are names.
	for place, path := range map[string]string{"sftp://nas.example/srv/%252e": "srv/%2e", "NAS:srv/%2e": "srv/%2e", "sftp://nas.example/100%": "100%"} {
		f.addresses[place] = wire.Address{Matches: []wire.Match{{Connection: nasID, Path: path}}}
		if r := f.run(t, "", "rm", place); !strings.Contains(asked(), `"sources":[{"connection":"`+nasID+`","path":"`+path+`"`) {
			t.Errorf("rm %s: got %+v, sent %+v", place, r, f.queue.created)
		}
	}
}

// The scheme of an address is no connection, so a new name can begin with it.
func TestNewNameLikeAScheme(t *testing.T) {
	f, asked := startWithAddresses(t)
	f.queue.set(taking(wire.OperationMove, wire.TransferFinished, 1))
	for _, place := range []string{"sftp://nas.example/srv/x", nasID + ":srv/x"} {
		if r := f.run(t, "", "rename", place, "sftp:notes"); !strings.Contains(asked(), `"name":"sftp:notes"`) {
			t.Errorf("rename %s: got %+v", place, r)
		}
	}
}

// Of the root of a connection, only what is in it is copied. Somebody who names a folder with an address does not see that it is one.
func TestCopyOfARootWithAnAddress(t *testing.T) {
	f, _ := startWithAddresses(t)
	root := wire.Address{Matches: []wire.Match{{Connection: nasID}}, Types: []string{"sftp"}}
	for _, test := range []struct {
		place string
		isTop bool
	}{
		{"sftp://nas.example/srv/photos", false}, {"sftp://nas.example/srv/photos/", false}, {"sftp://nas.example/~/photos", false}, {"smb://nas.example/share", false},
		{"s3://bucket", false}, {"https://cloud.example/dav/", false},
		{"sftp://nas.example", true}, {"sftp://nas.example/", true}, {"sftp://nas.example/~", true}, {"smb://nas.example", true}, {"s3://nas.example:443", true}, {"https://cloud.example", true},
		{"NAS:", true}, {nasID + ":", true},
	} {
		f.addresses[test.place] = root
		f.queue.created = nil
		f.queue.set(taking(wire.OperationCopy, wire.TransferFinished, 1))
		r := f.run(t, "", "cp", "local:x", test.place, "local:tmp")
		if test.isTop != (r.code != exitUsage && f.queue.created != nil) {
			t.Errorf("cp of %s: got %+v, sent %+v", test.place, r, f.queue.created)
		}
		if !test.isTop {
			contains(t, test.place, r.errOut, "only what is in it would be copied", "write "+nasID+":\n")
		}
		// As a target it is the folder that everybody sees.
		if r := f.run(t, "", "cp", "local:x", test.place); f.queue.created == nil || *f.queue.created.Target != (wire.Location{Connection: nasID}) {
			t.Errorf("cp into %s: got %+v, sent %+v", test.place, r, f.queue.created)
		}
	}
}

// A slash behind a link means what it leads to, also in an address.
func TestAddressOfALink(t *testing.T) {
	f, _ := startWithAddresses(t)
	here, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	here = filepath.ToSlash(here)
	address := "file:///" + strings.TrimPrefix(here, "/") // also in front of a drive
	if err := errors.Join(os.Mkdir(here+"/real", 0o700), os.Symlink("real", here+"/link")); err != nil {
		t.Fatal(err)
	}
	for end, want := range map[string]string{"/link": "/link", "/link/": "/real", "/link/.": "/real", "/real/": "/real", "/link%2f": "/real", "/link/%2E": "/real"} {
		link, _, hasCode := strings.Cut(end, "%")
		at := wire.Match{Connection: wire.LocalID, Path: toEngine(strings.TrimPrefix(here+strings.TrimRight(link, "/."), "/"))}
		f.addresses[address+end] = wire.Address{Matches: []wire.Match{at}}
		for _, place := range []string{here + end, address + end} {
			if hasCode && !strings.HasPrefix(place, "file:") {
				continue // only an address knows codes
			}
			f.queue.set(taking(wire.OperationCopy, wire.TransferFinished, 1))
			if r := f.run(t, "", "cp", place, "NAS:"); f.queue.created == nil || printPlace(f.queue.created.Sources[0].Location) != here+want {
				t.Errorf("%s: got %+v, sent %+v, want %s", place, r, f.queue.created, want)
			}
		}
	}
}

// The name of a connection can have a slash in it, and then it looks like a file on this computer.
func TestNamesWithASlash(t *testing.T) {
	f, asked := startWithAddresses(t)
	f.listed = append(f.listed, wire.Connection{ID: "c_hhhhhhhhhhhh", Label: "Work/Home", Type: "sftp"}, wire.Connection{ID: "c_iiiiiiiiiiii", Label: "Work/Home: old", Type: "sftp"})
	f.changes.all = []wire.Change{{ID: "w_1", Connection: "c_hhhhhhhhhhhh", Path: "old", State: wire.ChangeKept}}
	here := t.TempDir()
	t.Chdir(here)
	for _, args := range [][]string{{"mkdir", "Work/Home:new"}, {"touch", "Work/Home:new"}, {"cp", "Work/Home:x", "."}, {"mv", "Work/Home:x", "NAS:"}, {"rm", "Work/Home:x"}, {"cp", "/etc", "Work/Home:"}} {
		r := f.run(t, "", args...)
		if got := asked(); r.code != exitUsage || strings.Contains(got, "POST") {
			t.Errorf("%q: got %+v, asked %s", args, r, got)
		}
		contains(t, strings.Join(args, " "), r.errOut, "can mean two things: write ./Work/Home:", "for the connection \"Work/Home\", use its ID, which is c_hhhhhhhhhhhh")
	}
	for place, want := range map[string]string{"./Work/Home:new": "Work/Home:new", "Work/Other:new": "Work/Other:new", "Work/Home": "Work/Home", "Work/12:30": "Work/12:30"} {
		f.run(t, "", "mkdir", place)
		if got := asked(); !strings.Contains(got, "POST /v1/connections/local/folders") || !strings.Contains(got, "/"+want+`"`) {
			t.Errorf("mkdir %s: asked %s", place, got)
		}
	}
	// Where a file on this computer has no meaning, it is the connection.
	f.run(t, "", "unsent", "retry", "w_1", "Work/Home:docs/x")
	contains(t, "unsent retry", asked(), `{"path":"docs/x"`)
	// An ID has no slash, so this is a file in a folder.
	r := f.run(t, "", "unsent", "retry", "w_1", "c_archive/report:2026.txt")
	contains(t, fmt.Sprintf("unsent retry: %+v", r), asked(), `{"path":"c_archive/report:2026.txt"`)
}

// Many places in one command are looked up once, and an ID needs no look at all.
func TestNamesAreLookedUpOnce(t *testing.T) {
	f, _ := startWithAddresses(t)
	args := []string{"rm"}
	for range 300 {
		args = append(args, "NAS:x", "Bu\u0308cher:y", nasID+":z")
	}
	f.queue.set(taking(wire.OperationDelete, wire.TransferFinished, 3))
	if r := f.run(t, "", args...); r.code != exitOK || len(f.queue.created.Sources) != 900 || f.queue.created.Sources[1].Connection != "c_gggggggggggg" {
		t.Errorf("got %+v, sent %+v", r, f.queue.created)
	}
	if f.looked != 1 {
		t.Errorf("the list of connections was read %d times", f.looked)
	}
	f.looked = 0
	if f.run(t, "", "ls", nasID+":x"); f.looked != 0 {
		t.Errorf("the list of connections was read %d times for an ID", f.looked)
	}
	if r := f.run(t, "", "ls", "file:///etc"); r.code != exitOK || f.looked != 0 { // or it would not work while the store is locked
		t.Errorf("the list of connections was read %d times for this computer: %+v", f.looked, r)
	}
}

func TestAddAnAddress(t *testing.T) {
	f := startFake(t)
	const typed = "sftp://anna@nas.example:2222/srv/photos"
	f.addresses = map[string]wire.Address{
		typed: {Types: []string{"sftp"}, Label: "nas.example", Root: "/", Start: "srv/photos", Options: map[string]string{"host": "nas.example", "port": "2222", "user": "anna"},
			Notes: []wire.ImportNote{{Code: "two_ways", Message: "It can mean two things."}}},
		"anna@nas.example":        {Types: []string{"sftp"}, Label: "nas.example", Options: map[string]string{"host": "nas.example", "user": "anna"}},
		"https://cloud.example/a": {Types: []string{"webdav", "http"}, Label: "cloud.example", Options: map[string]string{"url": "https://cloud.example/a", "host": "x"}},
		"NAS:x":                   {Matches: []wire.Match{{Connection: "c_1", Path: "x"}}},
		"sftp://a:geheim@nas.example": {Types: []string{"sftp"}, Label: "nas.example", Options: map[string]string{"host": "nas.example"},
			LeftOut: []string{"password"}},
	}
	r := f.run(t, "word\n", "connections", "add", typed, "--secret", "pass", "-o", "jump=c_1")
	want := wire.NewConnection{Label: "nas.example", Type: "sftp", Root: "/", Start: "srv/photos", Options: map[string]string{"host": "nas.example", "port": "2222", "user": "anna", "pass": "word", "jump": "c_1"}}
	if r.code != exitOK || f.created == nil || !reflect.DeepEqual(*f.created, want) {
		t.Errorf("got %+v, sent %+v", r, f.created)
	}
	contains(t, "add", r.errOut, "It can mean two things.")
	if r = f.run(t, "", "connections", "add", "anna@nas.example", "--label", "NAS"); r.code != exitOK || f.created.Label != "NAS" || f.created.Root != "" {
		t.Errorf("got %+v, sent %+v", r, f.created)
	}
	f.types = []string{"webdav"}
	r = f.run(t, "", "connections", "add", "https://cloud.example/a")
	if r.code != exitOK || f.created.Type != "webdav" {
		t.Errorf("got %+v, sent %+v", r, f.created)
	}
	contains(t, "add", r.errOut, "This becomes a connection with WebDAV.", "connections add http --label NAME -o url=https://cloud.example/a\n")

	f.created = nil
	for text, args := range map[string][]string{
		"the option host is given twice":           {typed, "-o", "host=other.example"},
		"leave --root out":                         {typed, "--root", "/srv"},
		"a connection that is there already":       {"NAS:x"},
		"give it with --secret":                    {"sftp://a:geheim@nas.example"},
		"--label is missing":                       {"sftp", "-o", "host=nas.example"},
		"the name of the server is not right (opt": {"sftp://"},
	} {
		r := f.run(t, "", append([]string{"connections", "add"}, args...)...)
		if r.code == exitOK || f.created != nil {
			t.Errorf("%q: got %+v, sent %+v", args, r, f.created)
		}
		contains(t, strings.Join(args, " "), r.errOut, text, "!geheim")
	}
}
