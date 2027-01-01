//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeBrowser puts a script in the place of the programs that open a browser. The PATH has
// nothing else, so no test can start a real one. The script notes its arguments and what is
// in the file; then it does what the test wants.
func fakeBrowser(t *testing.T, then string) (folder string) {
	t.Helper()
	folder, err := os.MkdirTemp("", "browser")
	if err != nil {
		t.Fatal(err)
	}
	// Not t.TempDir: the script can still write something when its test is over.
	t.Cleanup(func() {
		for deadline := time.Now().Add(10 * time.Second); os.RemoveAll(folder) != nil && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
	})
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + folder + "/args'\n" +
		"/bin/cat \"$1\" > '" + folder + "/copy' && /bin/mv '" + folder + "/copy' '" + folder + "/page'\n" + then + "\n"
	for _, name := range []string{"xdg-open", "open"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", folder)
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("DISPLAY", ":0")
	return folder
}

// job is a run of the program whose output can be read before it has ended.
type job struct {
	out, errOut output
	code        chan int
	cancel      context.CancelFunc // what Ctrl+C does
}

func (f *fakeEngine) background(t *testing.T, in *os.File, args ...string) *job {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	j := &job{code: make(chan int, 1), cancel: cancel}
	go func() { j.code <- run(ctx, append([]string{"--home", f.home}, args...), in, &j.out, &j.errOut) }()
	t.Cleanup(cancel)
	return j
}

// wait returns the exit code.
func (j *job) wait(t *testing.T) int {
	t.Helper()
	select {
	case code := <-j.code:
		return code
	case <-time.After(30 * time.Second):
		t.Fatalf("the command does not end: %s", j.errOut.String())
		return 0
	}
}

// find waits until the pattern appears in what the user sees, and returns its first group.
func (j *job) find(t *testing.T, pattern string) string {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if m := regexp.MustCompile(pattern).FindStringSubmatch(j.errOut.String()); m != nil {
			return m[1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not appear: %s", pattern, j.errOut.String())
		}
	}
}

const codePattern = `Code, valid for 15 seconds: (\w+)\n`

// signIn does what the page does with a ticket, and returns the token of the session.
func signIn(t *testing.T, address, ticket string) string {
	t.Helper()
	body, _ := json.Marshal(wire.NewSession{Ticket: ticket})
	resp, err := http.Post(address+"v1/ui/session", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var session wire.Session
	if err := json.NewDecoder(resp.Body).Decode(&session); err != nil || resp.StatusCode != http.StatusCreated || session.Token == "" {
		t.Fatalf("the page is not signed in: %s, %v", resp.Status, err)
	}
	return session.Token
}

// address returns the address of the web screens.
func (f *fakeEngine) address(t *testing.T) string {
	t.Helper()
	file, err := f.dirs(t).ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	return file.URL + "/"
}

func (f *fakeEngine) dirs(t *testing.T) home.Dirs {
	t.Helper()
	dirs, err := home.Resolve(f.home)
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// noPages checks that no file with a ticket is left.
func (f *fakeEngine) noPages(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(f.dirs(t).Runtime)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "engine.json" {
			t.Errorf("%s was left behind", entry.Name())
		}
	}
}

func waitForFile(t *testing.T, name string) string {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if data, err := os.ReadFile(name); err == nil {
			return string(data)
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

// ticketPage finds the address of the screens and the ticket.
var ticketPage = regexp.MustCompile(`<meta http-equiv="refresh" content="0;url=(http://[^"#]+)#ticket=(\w+)">`)

func TestUIOpensTheBrowser(t *testing.T) {
	f := startFake(t)
	browser := fakeBrowser(t, "")
	j := f.background(t, noInput(t), "ui")

	page := waitForFile(t, filepath.Join(browser, "page"))
	m := ticketPage.FindStringSubmatch(page)
	if m == nil || m[1] != f.address(t) {
		t.Fatalf("the page leads to the wrong place:\n%s", page)
	}
	ticket := m[2]

	// Other users can read the arguments of a program, but not this file.
	args, err := os.ReadFile(filepath.Join(browser, "args"))
	if err != nil {
		t.Fatal(err)
	}
	file := strings.TrimSuffix(string(args), "\n")
	info, err := os.Stat(file)
	if err != nil || info.Mode() != 0o600 || filepath.Dir(file) != f.dirs(t).Runtime {
		t.Errorf("the browser got %q, %v, %v", args, info, err)
	}
	if strings.Contains(string(args), ticket) || strings.Contains(string(args), "fbk_") {
		t.Errorf("a secret is in the arguments: %s", args)
	}

	time.Sleep(300 * time.Millisecond) // longer than the command waits between two looks
	if out := j.out.String(); out != "" {
		t.Errorf("the command reports success before the browser is signed in: %q", out)
	}
	token := signIn(t, m[1], ticket)
	if code := j.wait(t); code != exitOK || j.out.String() != "The web screens are open.\n" {
		t.Errorf("code %d, %q %q", code, j.out.String(), j.errOut.String())
	}
	contains(t, "output", j.out.String()+j.errOut.String(), "!"+ticket, "!"+token, "!fbk_", "!Code")
	f.noPages(t)
}

// A browser that is not open yet can need longer for its start than a ticket lives. When it reads the file, the ticket in it is a new one, and
// the one before it still works for a browser that has just read that.
func TestUIBrowserStartsSlowly(t *testing.T) {
	was := renewAfter
	t.Cleanup(func() { renewAfter = was })
	for name, usesLast := range map[string]bool{"it reads the file late": true, "it has just read the one before": false} {
		t.Run(name, func(t *testing.T) {
			renewAfter = 300 * time.Millisecond
			f := startFake(t)
			browser := fakeBrowser(t, "")
			j := f.background(t, noInput(t), "ui")
			waitForFile(t, filepath.Join(browser, "page"))
			args, err := os.ReadFile(filepath.Join(browser, "args"))
			if err != nil {
				t.Fatal(err)
			}
			file := strings.TrimSuffix(string(args), "\n")
			ticketIn := func() string {
				content, err := os.ReadFile(file)
				m := regexp.MustCompile(`#ticket=(\w+)">`).FindSubmatch(content)
				if err != nil || m == nil {
					t.Fatalf("the browser finds %q, %v", content, err)
				}
				return string(m[1])
			}
			before, now := ticketIn(), ""
			for deadline := time.Now().Add(10 * time.Second); now == "" || now == before; now = ticketIn() {
				if time.Now().After(deadline) {
					t.Fatal("the file keeps its first ticket")
				}
				time.Sleep(time.Millisecond)
			}
			if info, err := os.Stat(file); err != nil || info.Mode() != 0o600 {
				t.Errorf("others can read the new file: %v, %v", info, err)
			}
			if usesLast {
				signIn(t, f.address(t), now)
			} else {
				signIn(t, f.address(t), before)
			}
			if code := j.wait(t); code != exitOK || j.out.String() != "The web screens are open.\n" {
				t.Errorf("code %d, %q %q", code, j.out.String(), j.errOut.String())
			}
			f.noPages(t)
		})
	}
}

// The page begins with a folder, whose name is no secret but can have every character.
func TestUIWithAFolder(t *testing.T) {
	f := startFake(t)
	here := t.TempDir()
	t.Chdir(here)
	for arg, want := range map[string]string{
		"c_1:Fotoğraflar/a&b+c #1?\"/": "c_1:Fotoğraflar/a&b+c #1?\"",
		"c_1:":                         "c_1:",
		".":                            "local:" + here[1:],
	} {
		browser := fakeBrowser(t, "")
		j := f.background(t, noInput(t), "ui", arg)
		page := waitForFile(t, filepath.Join(browser, "page"))
		m := regexp.MustCompile(`content="0;url=([^"]+)">`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("%s: the page leads nowhere:\n%s", arg, page)
		}
		address, err := url.Parse(html.UnescapeString(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		ticket, found := strings.CutPrefix(address.Fragment, "ticket=")
		if !found || !strings.HasPrefix(m[1], f.address(t)+"files?") || len(address.Query()) != 1 || address.Query().Get("left") != want {
			t.Errorf("%s: the page leads to %s", arg, address)
		}
		signIn(t, f.address(t), ticket)
		if code := j.wait(t); code != exitOK {
			t.Errorf("%s: code %d, %s", arg, code, j.errOut.String())
		}
	}
	// The address for another computer has the folder too.
	t.Setenv("SSH_CONNECTION", "192.0.2.1 50000 192.0.2.2 22")
	j := f.background(t, noInput(t), "ui", "c_1:docs")
	code := j.find(t, codePattern)
	contains(t, "errors", j.errOut.String(), "\n  "+f.address(t)+"files?left=c_1%3Adocs\n")
	signIn(t, f.address(t), code)
	j.wait(t)

	browser := fakeBrowser(t, "")
	f.lost = wire.Errorf(wire.CodeNotFound, "no such connection")
	r := f.run(t, "", "ui", "c_gone:docs")
	if _, err := os.Stat(filepath.Join(browser, "args")); r.code != exitError || err == nil {
		t.Errorf("a connection that is not there: %+v, %v", r, err)
	}
	contains(t, "errors", r.errOut, "no such connection")
	if r := f.run(t, "", "ui", "c_1:", "c_2:"); r.code != exitUsage {
		t.Errorf("two folders: %+v", r)
	}
}

// The opener ends before the browser has read the file, and it can also be the browser
// itself. Neither tells whether the page has appeared.
func TestUIBrowserKeepsRunning(t *testing.T) {
	f := startFake(t)
	browser := fakeBrowser(t, "exec /bin/sleep 5")
	j := f.background(t, noInput(t), "ui")
	page := waitForFile(t, filepath.Join(browser, "page"))
	signIn(t, f.address(t), regexp.MustCompile(`#ticket=(\w+)`).FindStringSubmatch(page)[1])
	if code := j.wait(t); code != exitOK {
		t.Errorf("code %d, %s", code, j.errOut.String())
	}
	f.noPages(t)
}

// Then the user gets a code, and the file is gone.
func TestUIBrowserFails(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T){
		"no program": func(t *testing.T) { t.Setenv("PATH", t.TempDir()) },
		"it fails":   func(t *testing.T) { fakeBrowser(t, "exit 3") },
	} {
		t.Run(name, func(t *testing.T) {
			f := startFake(t)
			fakeBrowser(t, "")
			prepare(t)
			j := f.background(t, noInput(t), "ui")
			code := j.find(t, codePattern)
			f.noPages(t)
			contains(t, "errors", j.errOut.String(), "browser", "\n  "+f.address(t)+"\n")
			token := signIn(t, f.address(t), code)
			if code := j.wait(t); code != exitOK {
				t.Errorf("code %d, %s", code, j.errOut.String())
			}
			contains(t, "output", j.out.String()+j.errOut.String(), "!"+token, "!fbk_", "!#ticket")
		})
	}
}

func TestUIOverSSH(t *testing.T) {
	f := startFake(t)
	browser := fakeBrowser(t, "")
	t.Setenv("SSH_CONNECTION", "192.0.2.1 50000 192.0.2.2 22")
	j := f.background(t, noInput(t), "ui")
	code := j.find(t, codePattern)
	address := f.address(t)
	port := regexp.MustCompile(`\d+/$`).FindString(address)
	port = port[:len(port)-1]
	contains(t, "errors", j.errOut.String(), "\n  "+address+"\n", "ssh -L "+port+":127.0.0.1:"+port+" -L 53682:127.0.0.1:53682 NAME\n")
	signIn(t, address, code)
	if code := j.wait(t); code != exitOK {
		t.Errorf("code %d, %s", code, j.errOut.String())
	}
	if _, err := os.Stat(filepath.Join(browser, "args")); err == nil {
		t.Error("a browser was opened at the wrong end")
	}
}

// Ctrl+C must not leave a file with a ticket behind.
func TestUIIsInterrupted(t *testing.T) {
	f := startFake(t)
	browser := fakeBrowser(t, "")
	j := f.background(t, noInput(t), "ui")
	waitForFile(t, filepath.Join(browser, "page"))
	j.cancel()
	if code := j.wait(t); code != exitError {
		t.Errorf("code %d", code)
	}
	contains(t, "errors", j.errOut.String(), "interrupted")
	f.noPages(t)
}

// Closing the terminal window must not leave a file with a ticket behind either.
func TestUITerminalIsClosed(t *testing.T) {
	f := startFake(t)
	browser := fakeBrowser(t, "")
	p := startProcess(t, f.home, "ui")
	waitForFile(t, filepath.Join(browser, "page"))
	if err := p.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	p.waitForExit(t, exitError)
	f.noPages(t)
}

// Nothing can be done when the program is killed, so the next one cleans up. It only takes
// away what is surely such a file and of no use to another command.
func TestUIWasKilled(t *testing.T) {
	f := startFake(t)
	browser := fakeBrowser(t, "")
	killed := startProcess(t, f.home, "ui")
	waitForFile(t, filepath.Join(browser, "page"))
	killed.Process.Kill()
	<-killed.done

	folder := f.dirs(t).Runtime
	left, err := filepath.Glob(filepath.Join(folder, "ui-*.html"))
	if err != nil || len(left) != 1 {
		t.Fatalf("the killed command has left %q, %v, so this test proves nothing", left, err)
	}
	keep := []string{"ui-notes.html", "ui-1.html.txt", "my-ui-1.html", "ui-1.html", "ui-2.html"}
	for _, name := range keep[:4] {
		if err := os.WriteFile(filepath.Join(folder, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(folder, "ui-2.html"), 0o700); err != nil {
		t.Fatal(err)
	}
	// All but ui-1.html, which another command could have written just now.
	old := time.Now().Add(-2 * time.Minute)
	for _, name := range []string{filepath.Base(left[0]), "ui-notes.html", "ui-1.html.txt", "my-ui-1.html", "ui-2.html"} {
		if err := os.Chtimes(filepath.Join(folder, name), old, old); err != nil {
			t.Fatal(err)
		}
	}

	j := f.background(t, noInput(t), "ui")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Lstat(left[0]); errors.Is(err, fs.ErrNotExist) {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the old file is still there: %v", err)
		}
	}
	j.cancel()
	j.wait(t)
	contains(t, "errors", j.errOut.String(), "!Cannot delete")
	for _, name := range keep {
		if _, err := os.Lstat(filepath.Join(folder, name)); err != nil {
			t.Errorf("a file of somebody else is gone: %v", err)
		}
	}
}

func TestUINeedsAnEngineWithScreens(t *testing.T) {
	f := startFake(t)
	browser := fakeBrowser(t, "")
	f.noScreens = true
	r := f.run(t, "", "ui")
	if r.code != exitError {
		t.Errorf("code %d", r.code)
	}
	contains(t, "errors", r.errOut, "without the web screens", f.address(t), "!Code")

	f.stopped()
	r = f.run(t, "", "ui")
	if r.code != exitError {
		t.Errorf("code %d", r.code)
	}
	contains(t, "errors", r.errOut, "no engine is running", "Start it with: filebridge --home "+f.home+" engine start\n")
	if _, err := os.Stat(filepath.Join(browser, "args")); err == nil {
		t.Error("a browser was opened")
	}
}

func TestHasBrowser(t *testing.T) {
	for _, test := range []struct {
		env  map[string]string
		want bool // on Linux; a Mac needs no variable
	}{
		{nil, false},
		{map[string]string{"DISPLAY": ":0"}, true},
		{map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, true},
		{map[string]string{"DISPLAY": ":10", "SSH_CONNECTION": "192.0.2.1 50000 192.0.2.2 22"}, false},
	} {
		want := test.want || runtime.GOOS == "darwin" && test.env["SSH_CONNECTION"] == ""
		if got := hasBrowser(func(name string) string { return test.env[name] }); got != want {
			t.Errorf("%v: %v", test.env, got)
		}
	}
}
