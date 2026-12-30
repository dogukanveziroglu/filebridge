//go:build unix

package acceptance

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// wantOnDisk compares names and contents, and no times or rights. The folders above each name have to be there too.
func (p *place) wantOnDisk(want map[string]string) {
	p.t.Helper()
	all := maps.Clone(want)
	for name := range want {
		for folder := folderOf(strings.TrimSuffix(name, "/")); folder != ""; folder = folderOf(folder) {
			all[folder+"/"] = ""
		}
	}
	compareTrees(p.t, "the disk", readFiles(p.t, p.root), all)
}

// A new file is empty and takes nobody's name.
func TestTouch(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"docs/a.txt": "precious", "docs/empty": "", "dead": "-> nothing here"})
		at := func(name string) string { return p.connection + ":" + name }
		before := inventory(t, p.root)
		for _, name := range []string{"docs/a.txt", "docs/empty", "docs", "dead", "docs/fb-1.partial", "docs/.filebridge-trash", "none/new", "docs/a.txt/new", "new/"} {
			if out, errOut, code := p.run("", "touch", at(name)); code == 0 || out != "" || errOut == "" {
				t.Errorf("%s: code %d, %s%s", name, code, out, errOut)
			}
		}
		p.want(before)

		out, errOut, code := p.run("", "touch", at("docs/İki satır – 1.txt"), at("docs/a.txt"), at(".hidden"))
		if code != 1 || out != "" || !strings.Contains(errOut, `docs/a.txt: there is already something called "a.txt" in this folder (exists)`) {
			t.Errorf("three files, and one name is taken: code %d, %s%s", code, out, errOut)
		}
		var made wire.Entry
		if out, errOut, code := p.run("", "touch", "--json", at("new")); code != 0 || json.Unmarshal([]byte(out), &made) != nil ||
			made.Name != "new" || made.Kind != wire.File || made.Size == nil || *made.Size != 0 || made.MTime == nil {
			t.Errorf("with --json: code %d, %s%s", code, out, errOut)
		}
		now := inventory(t, p.root)
		for _, name := range []string{"docs/İki satır – 1.txt", ".hidden", "new"} {
			if content := readFile(t, p.disk(name)); content != "" {
				t.Errorf("%s has %q", name, content)
			}
			delete(now, name)
		}
		before.anyTime("docs")
		now.anyTime("docs")
		compareTrees(t, "all the others", now, before)
	})
}

// The server makes the file, and the connection ends before anybody hears of it. The next look finds the new file.
func TestTouchWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	const open = 3
	for name, fate := range map[string]testssh.Fate{"the answer is lost": {Mute: true}, "the request is lost": {Lost: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, root := start(t), t.TempDir()
			var isArmed atomic.Bool
			server := testssh.Start(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				if packet[4] == open && isArmed.Swap(false) {
					return fate
				}
				return testssh.Fate{}
			}})
			id := e.addTrusted(server)
			isArmed.Store(true)
			_, errOut, code := e.run("", "touch", id+":new")
			if isArmed.Load() {
				t.Fatal("no answer was lost, so this test proves nothing")
			}
			want := map[string]string{}
			if fate.Mute {
				want["new"] = ""
			}
			if (code == 0) != fate.Mute {
				t.Errorf("code %d, %s", code, errOut)
			}
			compareTrees(t, "the disk", readFiles(t, root), want)
			if _, errOut, code := e.run("", "touch", id+":new"); (code == 0) == fate.Mute {
				t.Errorf("once more: code %d, %s", code, errOut)
			}
		})
	}
}

// Duplicate, and paste into the folder where the things are, is a copy there. It never replaces them.
func TestCopyIntoItsOwnFolder(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/photos/İ.jpg": "picture", "docs/photos/more/b": "b"})
		at := func(name string) string { return p.connection + ":" + name }
		for range 2 {
			if out, errOut, code := p.run("", "cp", at("docs/a.txt"), at("docs/photos"), at("docs")); code != 0 {
				t.Fatalf("code %d, %s%s", code, out, errOut)
			}
		}
		want := map[string]string{}
		for _, number := range []string{"", " (2)", " (3)"} {
			want["docs/a"+number+".txt"], want["docs/photos"+number+"/İ.jpg"], want["docs/photos"+number+"/more/b"] = "a", "picture", "b"
		}
		p.wantOnDisk(want)
		// What was cut and comes back to where it was keeps its names.
		cut := p.shown("docs")
		if done := p.finished(p.move("docs", cut...)); done.Files.Failed > 0 {
			t.Errorf("a move into the same folder: %s", summary(done))
		}
		p.wantOnDisk(want)
	})
}

// The page keeps what somebody has cut or copied, and that can have gone by the time of the paste.
func TestPasteLate(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"in/a.txt": "a", "in/photos/b": "b", "one/": "", "two/": "", "gone/": ""})
		cut := p.shown("in")
		copied := func(folder string) wire.NewTransfer {
			return wire.NewTransfer{Sources: cut, Target: p.to(folder), OnConflict: wire.KeepBoth}
		}
		moved := func(folder string) wire.NewTransfer {
			n := copied(folder)
			n.Operation = wire.OperationMove
			return n
		}
		if err := os.Remove(p.disk("gone")); err != nil {
			t.Fatal(err)
		}
		all := map[string]string{"in/a.txt": "a", "in/photos/b": "b", "one/": "", "two/": ""}
		for what, n := range map[string]wire.NewTransfer{"copied": copied("gone"), "cut": moved("gone")} {
			made, err := p.ask(n)
			if err == nil && p.finished(made.ID).Files.Done > 0 {
				t.Errorf("%s, into a folder that has gone: %s", what, summary(p.finished(made.ID)))
			}
			p.wantOnDisk(all)
		}

		p.whole(p.begin(moved("one")), 2)
		all = map[string]string{"in/": "", "one/a.txt": "a", "one/photos/b": "b", "two/": ""}
		p.wantOnDisk(all)
		for what, n := range map[string]wire.NewTransfer{"cut": moved("two"), "cut, into the same folder": moved("one"), "copied": copied("two")} {
			if made, err := p.ask(n); err == nil {
				if t2 := p.finished(made.ID); t2.Files.Done > 0 || t2.Files.Failed == 0 {
					t.Errorf("%s, once more: %s", what, summary(t2))
				}
			}
			p.wantOnDisk(all)
		}
	})
}

// The address of the folder is a part of what the command prints, and the page is there.
func TestWebScreensBeginWithAFolder(t *testing.T) {
	t.Parallel()
	e := start(t)
	folder := t.TempDir()
	id := e.add("local", folder, nil)
	command, printed, code := e.startUI(id + ":Fotoğraflar/a&b #1/")
	want := e.runtimeFile().URL + "/files?left=" + url.QueryEscape(id+":Fotoğraflar/a&b #1")
	if !strings.Contains(printed.String(), "\n  "+want+"\n") {
		t.Errorf("printed is\n%s\nwant the address %s", printed, want)
	}
	page := &browser{t: t, address: e.runtimeFile().URL}
	if resp := page.do(http.MethodGet, strings.TrimPrefix(want, page.address), nil, nil, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("the page: %s", resp.Status)
	}
	if resp := page.do(http.MethodPost, "/v1/ui/session", nil, wire.NewSession{Ticket: code}, nil); resp.StatusCode != http.StatusCreated {
		t.Errorf("the code is refused: %s", resp.Status)
	}
	if err := command.Wait(); err != nil {
		t.Errorf("filebridge ui: %v, %s", err, printed)
	}
	if _, errOut, code := e.run("", "ui", "c_nobody:"+path.Base(folder)); code != 1 || !strings.Contains(errOut, "(not_found)") || strings.Contains(errOut, "Code") {
		t.Errorf("a connection that nobody has: code %d, %s", code, errOut)
	}
}
