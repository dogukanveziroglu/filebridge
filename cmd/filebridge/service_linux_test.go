package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func init() { testcloud.ReservePort() }

// startCloudEngine runs an engine for which all online services are a fake on this computer.
func startCloudEngine(t *testing.T) (*testcloud.Cloud, *fakeEngine) {
	t.Helper()
	testcloud.HoldPort(t)
	cloud := testcloud.Start(t)
	for _, variable := range cloud.Env() {
		name, value, _ := strings.Cut(variable, "=")
		t.Setenv(name, value)
	}
	t.Setenv("SSH_CONNECTION", "192.0.2.1 50000 192.0.2.2 22") // so that no test opens the browser of the user
	folder := t.TempDir()
	initStore(t, folder)
	startEngine(t, folder)
	return cloud, &fakeEngine{home: folder}
}

// signInPattern finds the address of the sign-in page in what the user sees.
const signInPattern = `(?m)^  (https://\S+)$`

func (f *fakeEngine) connections(t *testing.T) (ids []string) {
	t.Helper()
	var all []wire.Connection
	if err := json.Unmarshal([]byte(f.run(t, "", "connections", "--json").out), &all); err != nil {
		t.Fatal(err)
	}
	for _, c := range all {
		if !c.BuiltIn {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// The whole way with rclone: from the first question to a listing, and a new sign-in after the service has ended the old one.
func TestServiceFromStartToEnd(t *testing.T) {
	cloud, f := startCloudEngine(t)
	user, program := openTerminal(t)
	j := f.background(t, program, "connections", "add", "onedrive", "--label", "Work")
	last, err := cloud.VisitElsewhere(j.find(t, signInPattern))
	if err != nil {
		t.Fatal(err)
	}
	typeIn(t, user, last+"\n")
	j.find(t, `(?s)Signed in\.\n.*(Which files\?)\n.*Choose \[1\]: $`)
	typeIn(t, user, "4\n")
	j.find(t, `(?s)(What is the site called\?).*Answer: $`)
	typeIn(t, user, "nothing\n")
	j.find(t, `(?s)(returned no results).*Choose \[1\]: $`)
	typeIn(t, user, "search\n")
	j.find(t, `(?s)returned no results.*(What is the site called\?).*Answer: $`)
	typeIn(t, user, "team\n")
	j.find(t, `(?s)(Which site\?).*Team.*: $`)
	typeIn(t, user, "1\n")
	j.find(t, `(?s)(Which drive\?).*Photos, 2026.*: $`)
	typeIn(t, user, "2\n")
	if code := j.wait(t); code != exitOK {
		t.Fatalf("code %d, %s", code, j.errOut.String())
	}
	id := regexp.MustCompile(`^Added (c_\w+) \(Work\)`).FindStringSubmatch(j.out.String())
	if id == nil {
		t.Fatalf("got %q", j.out.String())
	}
	if r := f.run(t, "", "ls", id[1]); r.code != exitOK || !strings.Contains(r.out, "hello.txt") {
		t.Fatalf("ls: %+v", r)
	}
	before := f.run(t, "", "connections")

	// The same again, with the browser of this computer.
	browser := fakeBrowser(t, "")
	j = f.background(t, noInput(t), "connections", "sign-in", id[1])
	page := waitForFile(t, filepath.Join(browser, "page"))
	address := j.find(t, signInPattern)
	contains(t, "page", page, strings.ReplaceAll(address, "&", "&amp;"))
	if status, page, err := cloud.Visit(address); status != 200 || err != nil {
		t.Fatalf("the browser has ended with %d %s, %v", status, page, err)
	}
	if code := j.wait(t); code != exitOK {
		t.Fatalf("code %d, %s", code, j.errOut.String())
	}
	contains(t, "output", j.out.String(), "Signed in again: "+id[1]+" (Work)")
	if left, err := filepath.Glob(filepath.Join(f.dirs(t).Runtime, "ui-*.html")); err != nil || len(left) != 0 {
		t.Errorf("left behind: %q, %v", left, err)
	}
	if r := f.run(t, "", "ls", id[1]); r.code != exitOK {
		t.Errorf("ls: %+v", r)
	}
	if after := f.run(t, "", "connections"); after.out != before.out {
		t.Errorf("the connections have changed from\n%sto\n%s", before.out, after.out)
	}
}

// Whatever ends it, nothing is saved, and the next sign-in can begin.
func TestServiceIsGivenUp(t *testing.T) {
	cloud, f := startCloudEngine(t)
	add := []string{"connections", "add", "dropbox", "--label", "Files"}
	visit := func(j *job) {
		t.Helper()
		if _, _, err := cloud.Visit(j.find(t, signInPattern)); err != nil {
			t.Fatal(err)
		}
	}

	j := f.background(t, noInput(t), add...)
	j.find(t, signInPattern)
	j.cancel()
	if code := j.wait(t); code != exitError {
		t.Errorf("Ctrl+C: code %d", code)
	}
	contains(t, "errors", j.errOut.String(), "Nothing was saved.")

	cloud.Change(func(b *testcloud.Behaviour) { b.Deny = "access_denied" })
	j = f.background(t, noInput(t), add...)
	visit(j)
	if code := j.wait(t); code != exitError {
		t.Errorf("the user says no: code %d", code)
	}
	contains(t, "errors", j.errOut.String(), "Nothing was saved.", "(remote_auth_failed)", "!Signed in.")
	cloud.Change(func(b *testcloud.Behaviour) { b.Deny = "" })

	// After a question. The connection must not be there with its sign-in, but without its drive.
	j = f.background(t, noInput(t), "connections", "add", "onedrive", "--label", "Work")
	visit(j)
	if code := j.wait(t); code != exitError {
		t.Errorf("a missing answer: code %d", code)
	}
	contains(t, "errors", j.errOut.String(), "add --answer config_type=VALUE")
	if ids := f.connections(t); len(ids) != 0 {
		t.Errorf("saved: %q", ids)
	}

	j = f.background(t, noInput(t), append(add, "--json")...)
	visit(j)
	if code := j.wait(t); code != exitOK {
		t.Errorf("code %d, %s", code, j.errOut.String())
	}
	if ids := f.connections(t); len(ids) != 1 || !strings.Contains(j.out.String(), ids[0]) {
		t.Errorf("saved %q, printed %s", ids, j.out.String())
	}
}

// The way of the README for Google Drive, and the one of somebody who has not read it.
func TestGoogleDriveFromStartToEnd(t *testing.T) {
	cloud, f := startCloudEngine(t)
	visit := func(j *job) {
		t.Helper()
		address := j.find(t, signInPattern)
		contains(t, "address", address, "client_id=my-id&")
		if _, _, err := cloud.Visit(address); err != nil {
			t.Fatal(err)
		}
	}
	in, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := input.WriteString("my-client-secret\n"); err != nil {
		t.Fatal(err)
	}
	j := f.background(t, in, "connections", "add", "drive", "--label", "Drive", "-o", "client_id=my-id", "--secret", "client_secret",
		"--answer", "config_change_team_drive=false")
	visit(j)
	if code := j.wait(t); code != exitOK {
		t.Errorf("code %d, %s", code, j.errOut.String())
	}
	input.Close()

	user, program := openTerminal(t)
	j = f.background(t, program, "connections", "add", "drive", "--label", "Shared")
	j.find(t, `(Use the shared client ID all the same).*\[no\]: $`)
	typeIn(t, user, "\n")
	j.find(t, `(Your client ID)\nAnswer: $`)
	typeIn(t, user, "my-id\n")
	j.find(t, `(The client secret that belongs to it)\nAnswer: $`)
	waitForNoEcho(t, program)
	typeIn(t, user, "my-client-secret\n")
	visit(j)
	j.find(t, `(Use a shared drive in place of "My Drive"\?).*\[no\]: $`)
	typeIn(t, user, "yes\n")
	j.find(t, `(?s)(Which shared drive\?).*Sales.*: $`)
	typeIn(t, user, "2\n")
	if code := j.wait(t); code != exitOK {
		t.Errorf("code %d, %s", code, j.errOut.String())
	}
	contains(t, "output", j.errOut.String()+j.out.String(), "!my-client-secret", "Added c_")
	if ids := f.connections(t); len(ids) != 2 {
		t.Errorf("saved %q", ids)
	}
}

// A script that follows the advice of each error, one after the other.
func TestAdviceForScripts(t *testing.T) {
	cloud, f := startCloudEngine(t)
	args := []string{"connections", "add", "drive", "--label", "Drive"}
	for _, step := range []struct{ advice, name, value string }{
		{"add --answer config_shared_client_id=VALUE", "--answer", "config_shared_client_id=no"},
		{"add --answer client_id=VALUE", "--answer", "client_id=my-id"},
		{"add --secret client_secret, and give the answer on standard input", "--secret", "client_secret"},
	} {
		r := f.run(t, "", args...)
		contains(t, "errors", r.errOut, step.advice, "Nothing was saved.")
		args = append(args, step.name, step.value)
	}
	run := func(input string, args ...string) *job {
		t.Helper()
		in, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { in.Close(); w.Close() })
		typeIn(t, w, input)
		return f.background(t, in, args...)
	}
	visit := func(j *job, clientID string) {
		t.Helper()
		address := j.find(t, signInPattern)
		contains(t, "address", address, "client_id="+clientID+"&")
		if _, _, err := cloud.Visit(address); err != nil {
			t.Fatal(err)
		}
	}
	j := run("my-client-secret\n", append(args, "--answer", "config_change_team_drive=maybe")...)
	visit(j, "my-id")
	if code := j.wait(t); code != exitError {
		t.Errorf("a wrong answer: exit code %d", code)
	}
	contains(t, "errors", j.errOut.String(), "yes or no\n", "the question config_change_team_drive: ", "(option_invalid)")

	j = run("my-client-secret\n", append(args, "--answer", "config_change_team_drive=no")...)
	visit(j, "my-id")
	if code := j.wait(t); code != exitOK {
		t.Fatalf("code %d, %s", code, j.errOut.String())
	}
	id := f.connections(t)[0]

	// Google has another client ID for the user, or another secret of the same one.
	for _, command := range [][]string{
		{"connections", "sign-in", id, "-o", "client_id=new-id", "--secret", "client_secret"},
		{"connections", "change", id, "--secret", "client_secret"},
		{"connections", "change", id, "-o", "client_id=other-id", "--secret", "client_secret"},
	} {
		j := run("another-secret\n", append(command, "--answer", "config_change_team_drive=no")...)
		want := "new-id"
		if slices.Contains(command, "client_id=other-id") {
			want = "other-id"
		}
		visit(j, want)
		if code := j.wait(t); code != exitOK {
			t.Errorf("%q: code %d, %s", command, code, j.errOut.String())
		}
	}
	contains(t, "connection", f.run(t, "", "connections", "--json").out, `"client_id":{"value":"other-id"}`, `"client_secret":{"set":true}`, id, "!my-client-secret")
	if ids := f.connections(t); len(ids) != 1 {
		t.Errorf("there are %q", ids)
	}

	cloud.Withdraw()
	contains(t, "errors", f.run(t, "", "connections", "check", id).errOut, "connections sign-in "+id+"\n", "!--secret")
}
