//go:build unix

package acceptance

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// People write a place as an address, with the name of a connection or with its ID, and each of them is the same file. Nobody has to add a
// connection for that twice, and reading an address contacts no server.
func TestAddresses(t *testing.T) {
	t.Parallel()
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.Mkdir("/srv")
	server.Mkdir("/srv/İş, 100% @home")
	server.WriteFile("/srv/İş, 100% @home/a b.txt", "the same file")
	host := "sftp://" + testssh.User + "@" + server.Addr()
	folder := host + "/srv/İş, 100%25 %40home"
	run := func(wantCode int, input string, args ...string) string {
		t.Helper()
		out, errOut, code := e.run(input, args...)
		if code != wantCode {
			t.Fatalf("%q ended with code %d: %s%s", args, code, out, errOut)
		}
		return out + errOut
	}

	wantTexts(t, "ls without a connection", run(1, "", "ls", folder), "no connection leads there; to add one, use: ", " connections add '"+folder+"'\n")
	if text := run(2, "", "ls", strings.Replace(host, "@", ":"+testssh.Password+"@", 1)); !strings.Contains(text, "has a password in it") {
		t.Errorf("an address with a password: %s", text)
	}
	run(0, testssh.Password+"\n", "connections", "add", folder, "--secret", "pass")
	if n := server.Connections(); n != 0 {
		t.Errorf("the server was contacted %d times before anybody has opened something", n)
	}
	var nas wire.Connection
	for _, c := range e.connections() {
		if !c.BuiltIn {
			nas = c
		}
	}
	if nas.Label != "127.0.0.1" || nas.Root != "/" || nas.Start != "srv/İş, 100% @home" {
		t.Errorf("the new connection is %+v", nas)
	}
	_, err := e.list(nas.ID, "")
	if err := e.trust(wantChallenge(t, err), wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}

	// The address that people get is one that leads back.
	var found wire.Address
	if err := e.do(http.MethodPost, "/v1/addresses", wire.TypedAddress{Address: nas.Address}, &found); err != nil ||
		len(found.Matches) != 1 || found.Matches[0] != (wire.Match{Connection: nas.ID, Path: nas.Start}) {
		t.Errorf("%s leads to %+v, %v", nas.Address, found, err)
	}
	run(0, "", "connections", "change", nas.ID, "--label", "NAS")
	for _, place := range []string{nas.ID + ":" + nas.Start, "NAS:" + nas.Start, folder, nas.Address} {
		to := t.TempDir()
		e.cp(to, place+"/a b.txt", ".")
		if got, err := os.ReadFile(filepath.Join(to, "a b.txt")); err != nil || string(got) != "the same file" {
			t.Errorf("%s: got %q, %v", place, got, err)
		}
	}
	wantTexts(t, "ls", run(0, "", "ls", folder), "a b.txt")
	run(0, "", "mv", folder+"/a b.txt", host+"/srv")
	if text, ok := server.ReadFile("/srv/a b.txt"); !ok || text != "the same file" {
		t.Errorf("after mv: %q, %t", text, ok)
	}
	server.WriteFile("/srv/Old", "without a space")
	server.WriteFile("/srv/Old ", "with one")
	wantTexts(t, "rm with a space at the end", run(2, "", "rm", host+"/srv/Old "), "begins or ends with a space")
	run(0, "", "rm", host+"/srv/Old%20")
	if _, isLeft := server.ReadFile("/srv/Old "); isLeft {
		t.Error("the file with the space is still there")
	}
	if _, isLeft := server.ReadFile("/srv/Old"); !isLeft {
		t.Error("the file without the space is gone")
	}
	wantTexts(t, "rm with a dot at the end", run(2, "", "rm", host+"/srv/%2e"), "does not name what it means")
	if _, isLeft := server.ReadFile("/srv/Old"); !isLeft {
		t.Error("the folder with a dot behind it is gone")
	}

	// Once two connections have the name, nothing happens to the wrong one.
	run(0, "", "connections", "copy", "NAS", "--label", "Below", "--root", "/srv")
	wantTexts(t, "ls of the deeper root", run(0, "", "ls", host+"/srv"), "a b.txt")
	// A connection that begins at a folder changes nothing for commands that name the folder.
	to := t.TempDir()
	e.cp(to, host+"/srv", ".")
	if got, err := os.ReadFile(filepath.Join(to, "srv", "a b.txt")); err != nil || string(got) != "the same file" {
		t.Errorf("cp of a folder that is a root too: %q, %v", got, err)
	}
	run(0, "", "connections", "change", "Below", "--label", "NAS")
	wantTexts(t, "rm with a name that two have", run(2, "", "rm", "NAS:a b.txt"), "2 connections have the name")
	run(0, "", "rm", host+"/srv/a b.txt")
	if _, ok := server.ReadFile("/srv/a b.txt"); ok {
		t.Error("the file is still there")
	}
	run(0, "", "rm", host+"/srv")
	if _, ok := server.ReadFile("/srv/Old"); ok {
		t.Error("the folder is still there")
	}
	if n := server.WrongPasswords(); n != 0 {
		t.Errorf("the server got %d wrong passwords", n)
	}
}

// A ? or # ends an address of the web. What stands in front of it can be the name of another file.
func TestAddressThatEndsTooEarly(t *testing.T) {
	t.Parallel()
	e, root := start(t), t.TempDir()
	server := startDavServer(t, root)
	e.add("webdav", "", map[string]string{"url": server.URL, "user": "me", "pass": "dav-pass-1"})
	put(t, root, map[string]string{"what": "1", "what?.txt": "2", "notes/a.txt": "3", "notes#1.txt": "4"})
	for _, name := range []string{"what?.txt", "notes#1.txt"} {
		for _, command := range []string{"rm", "mkdir", "size"} {
			out, errOut, code := e.run("", command, server.URL+"/"+name)
			if code != 2 {
				t.Errorf("%s %s: code %d, %s%s", command, name, code, out, errOut)
			}
			wantTexts(t, command, errOut, "it would mean another file")
		}
	}
	if out, errOut, code := e.run("", "rm", server.URL+"/what%3F.txt", server.URL+"/notes%231.txt"); code != 0 {
		t.Fatalf("code %d, %s%s", code, out, errOut)
	}
	for name, isLeft := range map[string]bool{"what": true, "notes/a.txt": true, "what?.txt": false, "notes#1.txt": false} {
		if _, err := os.Stat(filepath.Join(root, name)); (err == nil) != isLeft {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Many keys can open one bucket and not see the others. A connection from an address works with them.
func TestAddressOfABucket(t *testing.T) {
	t.Parallel()
	e, server := start(t), s3test.Start(t)
	server.Put("photos/2026/cat.jpg", "a cat")
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.HTTP.URL.Path == "/" {
			return s3test.Denied
		}
		return s3test.None
	})
	var found wire.Address
	if err := e.do(http.MethodPost, "/v1/addresses", wire.TypedAddress{Address: "s3://" + s3test.Bucket + "/photos/2026"}, &found); err != nil {
		t.Fatal(err)
	}
	c, err := e.create(wire.NewConnection{Label: found.Label, Type: found.Types[0], Root: found.Root, Start: found.Start, Options: server.Options()})
	if err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := e.run("", "connections", "check", c.ID); code != 0 {
		t.Errorf("code %d, %s%s", code, out, errOut)
	}
	if list, err := e.list(c.ID, c.Start); err != nil || len(list.Entries) != 1 || list.Entries[0].Name != "cat.jpg" {
		t.Errorf("got %+v, %v", list, err)
	}
}

// Every kind of address makes a connection that the engine takes, and that has the same address. Nothing is sent, so there are no servers.
func TestAddTheKindsOfAddresses(t *testing.T) {
	t.Parallel()
	e := start(t)
	for typed, want := range map[string]string{
		"anna@nas.example":                    "sftp://anna@nas.example/~",
		"nas.example:2222":                    "sftp://nas.example:2222/~",
		"ssh://anna@[2001:db8::1]/x":          "sftp://anna@[2001:db8::1]/x",
		"ftp://nas.example/pub":               "ftpes://nas.example/pub",
		"ftps://anna@nas.example/":            "ftps://anna@nas.example:990/",
		"https://cloud.example/dav/anna?x=1":  "davs://cloud.example/dav/anna",
		"dav://localhost:8080/":               "dav://localhost:8080/",
		"smb://CORP;anna@nas.example/share/ş": "smb://CORP;anna@nas.example/share/%C5%9F",
		`\\NAS\share`:                         "smb://nas/share",
		"s3://bucket/x":                       "s3://bucket/x",
		"s3://nas.example:443/bucket/a b":     "s3://nas.example:443/bucket/a%20b",
		"sftp://münchen.example/":             "sftp://xn--mnchen-3ya.example/",
		"sftp://nas.example/␊%0A/~":           "sftp://nas.example/%E2%90%8A%0A/~",
	} {
		out, errOut, code := e.run("", "connections", "add", typed, "--json")
		var c wire.Connection
		if err := json.Unmarshal([]byte(out), &c); err != nil || code != 0 || c.Address != want {
			t.Errorf("%s: got the address %q, want %q; code %d, %v, %s%s", typed, c.Address, want, code, err, out, errOut)
		}
	}
	out, errOut, code := e.run("", "connections", "add", "http://nas.example/")
	if code != 1 {
		t.Errorf("without encryption: code %d, %s%s", code, out, errOut)
	}
	wantTexts(t, "without encryption", errOut, "only servers on this computer may be used without encryption", "option_denied")

	// A folder that no list could show is refused here as in a change.
	options := map[string]string{"host": "nas.example"}
	_, err := e.create(wire.NewConnection{Type: "sftp", Start: "a/../b", Options: options})
	refused := wantCode(t, err, wire.CodeBadRequest)
	err = e.do(http.MethodPost, "/v1/drafts", wire.NewDraft{Label: "NAS", Type: "sftp", Start: "/a", Options: options}, nil)
	if e := wantCode(t, err, wire.CodeBadRequest); refused.Details.Field != "start" || e.Details.Field != "start" {
		t.Errorf("got %+v and %+v", refused, e)
	}
}
