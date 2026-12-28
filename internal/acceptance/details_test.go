//go:build unix

package acceptance

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Somebody gives a connection another name, a note, groups and two folders while a copy runs. No server hears of it, the copy goes on,
// and all of it is there after a crash. Nothing about the note is in the log or in a file that is not encrypted.
func TestDetailsOfAConnection(t *testing.T) {
	t.Parallel()
	const note = "Der Türcode ist 4711-cellar.\nAsk İpek."
	e := start(t)
	source, want := folder(t, 40)
	in := t.TempDir()
	server, h := hookedServer(t)
	// The server takes some files, and the rest only after the changes.
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	var mu sync.Mutex
	taken := map[string]bool{}
	h.set(func() {
		h.write = func(path string, _ int64, _ []byte) error {
			mu.Lock()
			taken[path] = true
			isEnough := len(taken) > 8
			mu.Unlock()
			if isEnough {
				<-hold
			}
			return nil
		}
	})
	from, to := e.add("local", source, nil), e.addTrusted(server)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	e.halfWay(id, 4)
	change := func(input string, args ...string) string {
		t.Helper()
		out, errOut, code := e.run(input, append([]string{"connections", "change"}, args...)...)
		if code != 0 {
			t.Fatalf("%q ended with code %d: %s%s", args, code, out, errOut)
		}
		return out
	}
	wantTexts(t, "change", change("", to, "--label", "Cellar", "--group", "İşler", "--group", "home"), "Changed "+to+" (Cellar).")
	change(note+"\n", "Cellar", "--note", "-", "--start", "docs/", "--download-to", in)
	change("", from, "--group", "HOME", "--label", "my files") // of which the other one has the spelling
	if now := e.transfer(http.MethodGet, id, ""); now.State != wire.TransferActive || now.Files.Done == now.Files.Total {
		t.Fatalf("the copy is %s with %+v, so this proves nothing", now.State, now.Files)
	}
	release()
	e.complete(id)
	e.noAttempts(id)
	compareTrees(t, "the server", server.Tree("/"), want)

	e.stop(syscall.SIGKILL)
	e.launch()
	got := map[string]wire.Connection{}
	for _, c := range e.connections() {
		got[c.ID] = c
	}
	nas := got[to]
	if nas.Label != "Cellar" || nas.Note != note || !slices.Equal(nas.Groups, []string{"İşler", "home"}) || nas.Start != "docs" || nas.DownloadTo != in || nas.UsedAt == nil {
		t.Errorf("after the crash: %+v", nas)
	}
	if !slices.Equal(got[from].Groups, []string{"home"}) || got[from].Note != "" {
		t.Errorf("after the crash: %+v", got[from])
	}
	if !strings.HasPrefix(string(read(t, e.sealed())), `{"format":"filebridge-store","version":3,`) {
		t.Error("an older engine would take this file for one of its own")
	}
	for _, path := range []string{e.log, e.sealed(), e.copyOfSealed(), filepath.Join(e.dirs.State, "state.db"), filepath.Join(e.dirs.State, "state.db-wal")} {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "4711-cellar") {
			t.Errorf("%s has the note", path)
		}
	}

	// A copy without a target goes into the folder for downloads.
	server.Mkdir("/docs")
	server.WriteFile("/docs/report.pdf", "the report")
	if out, errOut, code := e.run("", "cp", to+":docs/report.pdf"); code != 0 || !strings.Contains(errOut, in) || string(read(t, filepath.Join(in, "report.pdf"))) != "the report" {
		t.Errorf("cp ended with code %d: %s%s", code, out, errOut)
	}
	out, _, _ := e.run("", "connections", "list", "--group", "HOME", "--sort", "used")
	if first, second := strings.Index(out, to), strings.Index(out, from); first < 0 || second < first {
		t.Errorf("the order is\n%s", out)
	}

	// What rclone calls the description is the note, also of a new connection, so it can change.
	if out, errOut, code := e.run("", "connections", "add", "local", "--label", "Attic", "--root", in, "-o", "description="+note); code != 0 {
		t.Fatalf("add ended with code %d: %s%s", code, out, errOut)
	}
	attic := func() wire.Connection {
		all := e.connections()
		return all[slices.IndexFunc(all, func(c wire.Connection) bool { return c.Label == "Attic" })]
	}
	if c := attic(); c.Note != note || len(c.Options) != 0 {
		t.Errorf("added with a description: %+v", c)
	}
	change("", "Attic", "--note", "")
	if c := attic(); c.Note != "" {
		t.Errorf("after the note was taken away: %+v", c)
	}
}

// A duplicate works at once, because the engine takes the password along. Nobody else gets to see that: every answer and the log are
// searched for it. The first connection does not notice anything.
func TestDuplicate(t *testing.T) {
	t.Parallel()
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.Mkdir("/music")
	server.WriteFile("/music/a.ogg", "la")
	first := e.addTrusted(server)
	out, errOut, code := e.run("", "connections", "copy", "sftp", "--label", "Müzik", "--root", "/music", "--json")
	var made wire.ConnectionCopy
	if err := json.Unmarshal([]byte(out), &made); err != nil || code != 0 || made.Connection.ID == first || len(made.Notes) != 0 {
		t.Fatalf("code %d, %v: %s%s", code, err, out, errOut)
	}
	second := made.Connection.ID
	if out, errOut, code := e.run("", "connections", "check", "Müzik"); code != 0 {
		t.Errorf("check ended with code %d: %s%s", code, out, errOut)
	}
	e.stop(syscall.SIGKILL)
	e.launch()
	list, err := e.list(second, "")
	if err != nil {
		t.Fatal(err)
	}
	wantNames(t, list, "a.ogg")
	if list, err = e.list(first, ""); err != nil {
		t.Fatal(err)
	}
	wantNames(t, list, "music")

	// Each of the two can go without the other.
	if err := e.do(http.MethodDelete, "/v1/connections/"+first, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.list(second, ""); err != nil {
		t.Errorf("without the first one: %v", err)
	}
	if n := server.WrongPasswords(); n != 0 {
		t.Errorf("the server got %d wrong passwords", n)
	}
}
