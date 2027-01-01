//go:build unix

package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests give the program to a real browser. The steps are in ui/e2e. They need Node.js,
// the packages of ui/, a Chromium for Playwright and the built screens, so they only run when
// somebody asks for them, as CI does. Then they are never skipped.

// screens is an engine whose web screens are open in a browser.
type screens struct {
	*engine
	opened   string // the opener of the desktop writes here which file it was given
	commands []*exec.Cmd
	printed  []*output
}

func needBrowser(t *testing.T) {
	t.Helper()
	if os.Getenv("FILEBRIDGE_BROWSER") == "" {
		t.Skip("FILEBRIDGE_BROWSER is not set; ui/README.md says what the test needs")
	}
}

func startScreens(t *testing.T, env ...string) *screens {
	t.Helper()
	needBrowser(t)
	if _, err := os.Stat(filepath.Join(root, "internal", "webui", "dist", "index.html")); err != nil {
		t.Fatalf("the program has no web screens: %v", err)
	}
	t.Parallel()
	// What "filebridge ui" runs to open the browser. It hands the file over to the test.
	opener, opened := t.TempDir(), filepath.Join(t.TempDir(), "file")
	script := "#!/bin/sh\nprintf %s \"$1\" > '" + opened + ".new' && mv '" + opened + ".new' '" + opened + "'\n"
	for _, name := range []string{"xdg-open", "open"} {
		if err := os.WriteFile(filepath.Join(opener, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// What the desktop of this computer would open a file with must not matter, and above all not start.
	if err := os.WriteFile(filepath.Join(opener, "xdg-mime"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &screens{engine: start(t, append(env, "PATH="+opener+":"+os.Getenv("PATH"), "DISPLAY=:0")...), opened: opened}
}

// open runs "filebridge ui", perhaps with a folder, and returns the file that the browser has to open.
func (s *screens) open(folder ...string) string {
	s.t.Helper()
	c, printed := s.command(append([]string{"ui"}, folder...)...), &output{}
	c.Stdout, c.Stderr = printed, printed
	if err := c.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.commands, s.printed = append(s.commands, c), append(s.printed, printed)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if file, err := os.ReadFile(s.opened); err == nil {
			if err := os.Remove(s.opened); err != nil {
				s.t.Fatal(err)
			}
			return string(file)
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("filebridge ui opens nothing: %s", printed)
		}
	}
}

// browse runs one file of ui/e2e to its end. It can ask for what only this side can do; the
// answers run in the goroutine of the test, one after the other.
func (s *screens) browse(name string, answers map[string]func() any) {
	s.t.Helper()
	if answers["ui"] == nil {
		answers["ui"] = func() any { return s.open() }
	}
	type question struct {
		answer func() any
		reply  chan any
	}
	questions := make(chan question)
	mux := http.NewServeMux()
	for path, answer := range answers {
		mux.HandleFunc("POST /"+path, func(w http.ResponseWriter, r *http.Request) {
			q := question{answer, make(chan any, 1)}
			select {
			case questions <- q:
				json.NewEncoder(w).Encode(<-q.reply)
			case <-r.Context().Done():
			}
		})
	}
	control := httptest.NewServer(mux)
	defer control.Close()

	// Not with npx: that would stand between the tests and Playwright, and Playwright would not end with them.
	browser := exec.CommandContext(s.t.Context(), "node", "node_modules/@playwright/test/cli.js", "test", name+".spec.ts",
		"--output", "node_modules/e2e-results/"+name)
	browser.Dir = filepath.Join(root, "ui")
	// Playwright writes what it has compiled into one folder for all, and another run can read a file there that is only half written.
	browser.Env = append(os.Environ(), "FILEBRIDGE_E2E="+control.URL, "PWTEST_CACHE_DIR="+s.t.TempDir())
	var out bytes.Buffer
	browser.Stdout, browser.Stderr = &out, &out
	testssh.EndWithTests(browser)
	if err := browser.Start(); err != nil {
		s.t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- browser.Wait() }()
	for running := true; running; {
		select {
		case q := <-questions:
			q.reply <- q.answer()
		case err := <-ended:
			if running = false; err != nil {
				s.t.Fatalf("%v\n%s\nfilebridge ui: %s", err, out.String(), s.printed)
			}
		}
	}
	for i, c := range s.commands {
		if err := c.Wait(); err != nil || !strings.Contains(s.printed[i].String(), "The web screens are open.\n") {
			s.t.Errorf("filebridge ui: %v, %s", err, s.printed[i])
		}
	}
	left, err := fs.Glob(os.DirFS(s.dirs.Runtime), "ui-*")
	if err != nil || len(left) != 0 {
		s.t.Errorf("the file with the ticket is still there: %q, %v", left, err)
	}
}

// writeFiles makes files and the folders above them.
func writeFiles(t *testing.T, folder string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(folder, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
}

// From the sign-in to a new server and its key; ui/e2e/engine.spec.ts.
func TestWebScreensInBrowser(t *testing.T) {
	s := startScreens(t)
	files, target := t.TempDir(), t.TempDir()
	writeFiles(t, files, map[string]string{"Çalışma notları/ığdır gezisi.txt": "notes", "links/data.csv": "a,b\n"})
	if err := os.Symlink("nowhere", filepath.Join(files, "links", "gone")); err != nil {
		t.Fatal(err)
	}
	key, nextKey := testssh.NewKey(t, ssh.KeyAlgoED25519), testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{Dir: files, HostKeys: []ssh.Signer{key}})
	host, port, err := net.SplitHostPort(server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	describe := func() any {
		return map[string]any{
			"host": host, "port": port, "user": testssh.User, "password": testssh.Password,
			"fingerprint": ssh.FingerprintSHA256(key.PublicKey()), "logins": server.LoginAttemptsWithNewKeys(), "target": target, "files": files,
		}
	}
	s.browse("engine", map[string]func() any{
		"server": describe,
		"new-key": func() any {
			key = nextKey
			server.SetHostKeys(key)
			server.DropConnections()
			return describe()
		},
	})
	// The screens have copied both files, one of them with its folder.
	const file, folder = "ığdır gezisi.txt", "Çalışma notları/"
	source := readTree(t, files)
	wantTree(t, target, tree{folder: "", folder + file: source[folder+file], "data.csv": source["links/data.csv"]})
}

// slowLine is in front of a server. While it is slow, it passes on 2 MB in a second at the most, and
// hardly anything of the last part of a large file, so that there is a minute for what a test does in
// the middle of it.
type slowLine struct {
	slow atomic.Bool
	mu   sync.Mutex
}

func (l *slowLine) pass(offset int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case !l.slow.Load():
	case offset < 16<<20:
		time.Sleep(16 * time.Millisecond)
	default:
		time.Sleep(160 * time.Millisecond)
	}
}

func (l *slowLine) write(_ string, offset int64, _ []byte) error {
	l.pass(offset)
	return nil
}

// set returns an answer for the browser that changes the pace.
func (l *slowLine) set(slow bool) func() any {
	return func() any { l.slow.Store(slow); return nil }
}

// large is the content of a file that needs some time on a slowLine.
func large(name string) string { return strings.Repeat(name+"\n", 24<<20/(len(name)+1)) }

// More tabs than a browser has connections; ui/e2e/tabs.spec.ts.
func TestManyTabsInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	film := large("film")
	writeFiles(t, home, map[string]string{"film.mov": film})
	server, h := hookedServer(t)
	var line slowLine
	line.slow.Store(true)
	h.set(func() { h.write = line.write })
	s.addTrusted(server)
	s.browse("tabs", map[string]func() any{"fast": line.set(false)})
	compareTrees(t, "the server", server.Tree("/"), map[string]string{"film.mov": film})
}

// Copying in both directions, with everything that can happen meanwhile; ui/e2e/copy.spec.ts.
func TestCopyInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	here := map[string]string{
		"Photos/beach.jpg": large("beach"), "Photos/2025/hills.jpg": "hills", "Photos/2025/lake.jpg": "lake",
		"notes.txt": "notes", "todo.txt": "todo", "film.mov": large("film"),
	}
	writeFiles(t, home, here)
	if err := errors.Join(os.Mkdir(filepath.Join(home, "Incoming"), 0o700),
		os.Symlink("beach.jpg", filepath.Join(home, "Photos", "latest.jpg"))); err != nil {
		t.Fatal(err)
	}
	server, h := hookedServer(t)
	const lost, draft, older = "/backup/Reports/draft.txt", "a report that somebody deletes in the wrong moment", "a report"
	server.Mkdir("/backup")
	server.Mkdir("/backup/Reports")
	server.WriteFile(lost, draft)
	server.WriteFile("/backup/Reports/2024.txt", older)
	c, err := s.create(wire.NewConnection{Label: "Test server", Type: "sftp", Options: server.Options()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.list(c.ID, "")
	if err := s.trust(wantChallenge(t, err), wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}

	var line slowLine
	var isLost atomic.Bool
	h.set(func() {
		h.write = line.write
		h.read = func(path string, offset int64) error {
			// The engine has seen the file before.
			if path == lost && isLost.CompareAndSwap(false, true) {
				server.Remove(path)
				return os.ErrNotExist
			}
			line.pass(offset)
			return nil
		}
	})
	partial := func() bool {
		for name := range server.Tree("/") {
			if strings.HasSuffix(name, ".partial") {
				return true
			}
		}
		return false
	}
	s.browse("copy", map[string]func() any{
		"home":    func() any { return home[1:] },
		"slow":    line.set(true),
		"fast":    line.set(false),
		"partial": func() any { return partial() },
		"restore": func() any { server.WriteFile(lost, draft); return nil },
		"new-key": func() any {
			server.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoED25519))
			server.DropConnections()
			return nil
		},
		"restart": func() any {
			s.stop(syscall.SIGTERM)
			s.launch()
			return nil
		},
	})

	// Both sides have everything now, and nothing else: no half-copied file, no second copy.
	atServer := map[string]string{"backup/": ""}
	atHome := map[string]string{"Photos/": "", "Photos/2025/": "", "Photos/latest.jpg": fs.ModeSymlink.String(), "Incoming/": ""}
	for name, content := range here {
		atServer["backup/"+name], atHome[name] = content, content
		if strings.HasPrefix(name, "Photos/") {
			atHome["Incoming/"+name] = content
		}
	}
	for name, content := range map[string]string{
		"Photos/": "", "Photos/2025/": "", "Reports/": "", "Reports/draft.txt": draft, "Reports/2024.txt": older,
	} {
		atServer["backup/"+name], atHome["Incoming/"+name] = content, content
	}
	compareTrees(t, "the server", server.Tree("/"), atServer)
	onDisk := map[string]string{}
	for name, text := range readTree(t, home) {
		if info, err := os.Lstat(filepath.Join(home, name)); err == nil && info.Mode().IsRegular() {
			text = readFile(t, filepath.Join(home, name))
		}
		onDisk[name] = text
	}
	compareTrees(t, "the home folder", onDisk, atHome)
}

// New names, moves, new folders and the trash, here and at a server; ui/e2e/moves.spec.ts.
func TestMovesInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	put(t, home, map[string]string{
		"draft.txt": "draft", "notes.txt": "notes", "Photos/beach.jpg": "beach", "Photos/2025/lake.jpg": "lake", "Incoming/notes.txt": "older notes",
	})
	server := overSFTP(s.engine, t.TempDir(), "")
	put(t, server.root, map[string]string{"report.txt": "report", "old.txt": "old", "Reports/2024/sums.csv": "1,2", "Archive/": ""})
	here, there := readTree(t, home), readTree(t, server.root)
	s.browse("moves", map[string]func() any{
		"places": func() any { return map[string]string{"home": home[1:], "server": server.connection} },
		"take-the-name": func() any {
			put(t, server.root, map[string]string{"summary.txt": "of somebody else"})
			there["summary.txt"] = readTree(t, server.root)["summary.txt"]
			return nil
		},
	})
	wantTree(t, home, tree{
		"Çalışma planı.txt": here["draft.txt"], "Yeni klasör/": "",
		"Incoming/": "", "Incoming/notes.txt": here["Incoming/notes.txt"], "Incoming/notes (2).txt": here["notes.txt"],
		"Incoming/Photos/": "", "Incoming/Photos/beach.jpg": here["Photos/beach.jpg"],
		"Incoming/Photos/2025/": "", "Incoming/Photos/2025/lake.jpg": here["Photos/2025/lake.jpg"],
	})
	// The one thing that has stayed in the trash is where the engine says.
	var place string
	for _, entry := range server.trash() {
		if place = entry.Place; entry.Path != "old.txt" || len(server.trash()) != 1 {
			t.Errorf("in the trash is %+v", entry)
		}
	}
	got, want := readTree(t, server.root), tree{
		place: there["old.txt"], "summary.txt": there["summary.txt"],
		"Archive/": "", "Archive/report 2026.txt": there["report.txt"],
		"Reports/": "", "Reports/2024/": "", "Reports/2024/sums.csv": there["Reports/2024/sums.csv"],
	}
	for name := range got {
		if strings.HasPrefix(name, ".filebridge-trash/") && strings.HasSuffix(name, "/") {
			delete(got, name)
		}
	}
	compareTrees(t, "the server", got, want)
}

// New files, second copies, the clipboard, dragging, and hits from two folders, beginning in a folder of a server; ui/e2e/browse.spec.ts.
func TestBrowseInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	put(t, home, map[string]string{"Inbox/2026/": "", "=sum.csv": "1;2"})
	server := overSFTP(s.engine, t.TempDir(), "")
	put(t, server.root, map[string]string{
		"web/index.html": "<p>hello", "web/img/logo.svg": "<svg/>", "web/old.css": "p {}", "web/img/deep/plan.md": "a plan", "web/notes/plan.md": "another plan",
	})
	here, there := readTree(t, home), readTree(t, server.root)
	s.browse("browse", map[string]func() any{
		"ui":     func() any { return s.open(server.connection + ":web") },
		"places": func() any { return map[string]string{"home": home[1:], "server": server.connection} },
		"take-the-name": func() any {
			put(t, server.root, map[string]string{"web/robots.txt": "of somebody else"})
			there["web/robots.txt"] = readTree(t, server.root)["web/robots.txt"]
			return nil
		},
	})
	wantTree(t, home, tree{
		"=sum.csv": here["=sum.csv"], "Inbox/": "", "Inbox/2026/": "", "Inbox/index.html": there["web/index.html"], "Inbox/index (2).html": there["web/index.html"],
		"Inbox/2026/old.css": there["web/old.css"], "Inbox/2026/plan.md": there["web/img/deep/plan.md"], "Inbox/2026/plan (2).md": there["web/notes/plan.md"],
	})
	got := readTree(t, server.root)
	for name, content := range got {
		// The empty file has a time of its own, and the original of what was moved is in the trash.
		if strings.Contains(name, ".filebridge-trash/") {
			delete(got, name)
		} else if name == "web/günlük.txt" {
			if info, err := os.Stat(filepath.Join(server.root, name)); err != nil || info.Size() != 0 {
				t.Errorf("the new file is %q, %v", content, err)
			}
			delete(got, name)
			got["the new file"] = ""
		}
	}
	compareTrees(t, "the server", got, tree{
		"web/": "", "web/index.html": there["web/index.html"], "web/index (2).html": there["web/index.html"], "web/robots.txt": there["web/robots.txt"],
		"web/img/": "", "web/img/logo.svg": there["web/img/logo.svg"], "the new file": "", "web/img/deep/": "", "web/notes/": "",
		"web/img/deep/plan.md": there["web/img/deep/plan.md"], "web/img/deep/plan (2).md": there["web/img/deep/plan.md"],
		"web/notes/plan.md": there["web/notes/plan.md"], "web/notes/plan (2).md": there["web/notes/plan.md"],
	})
	if trash := server.trash(); len(trash) != 1 || trash[0].Path != "web/old.css" {
		t.Errorf("in the trash is %+v", trash)
	}
}

// label is what the screens call the connection of the place.
func (p *place) label() string {
	p.t.Helper()
	var c wire.Connection
	if err := p.do(http.MethodGet, "/v1/connections/"+p.connection, nil, &c); err != nil {
		p.t.Fatal(err)
	}
	return c.Label
}

// Files that somebody drops from the disk into a pane, or chooses in the browser, on their way to a server; ui/e2e/upload.spec.ts.
func TestUploadInBrowser(t *testing.T) {
	home, files := t.TempDir(), t.TempDir()
	s := startScreens(t, "HOME="+home)
	given := map[string]string{
		"Çalışma/film.mov": large("film"), "Çalışma/ığdır.txt": "a journey", "Çalışma/empty.txt": "", "Çalışma/empty/": "",
		"index.html": "<p>new", "new.css": "p {}", "one/report.pdf": "one", "two/report.pdf": "two",
	}
	for n := range 250 {
		given[fmt.Sprintf("Çalışma/notes/note %d.txt", n)] = fmt.Sprint("note ", n)
	}
	put(t, files, given)
	server := overSFTP(s.engine, t.TempDir(), "")
	put(t, server.root, map[string]string{"web/index.html": "<p>old", "web/img/": ""})
	here := readTree(t, files) // before the link, which the browser leaves out
	if err := os.Symlink("film.mov", filepath.Join(files, "Çalışma", "link")); err != nil {
		t.Fatal(err)
	}
	s.browse("upload", map[string]func() any{
		"places":   func() any { return map[string]string{"home": home[1:], "server": server.connection, "files": files} },
		"incoming": func() any { return append([]string{}, s.incoming()...) },
	})
	want := tree{"web/": "", "web/img/": "", "web/index.html": here["index.html"], "web/new.css": here["new.css"]}
	for name, content := range here {
		if strings.HasPrefix(name, "Çalışma/") {
			want["web/img/"+name] = content
		}
	}
	want["web/report.pdf"], want["web/report (2).pdf"] = here["one/report.pdf"], here["two/report.pdf"]
	got := readTree(t, server.root)
	for name := range got {
		if strings.Contains(name, ".filebridge-trash/") {
			delete(got, name)
		}
	}
	compareTrees(t, "the server", got, want)
	if trash := server.trash(); len(trash) != 1 || trash[0].Path != "web/index.html" {
		t.Errorf("in the trash is %+v", trash)
	}
}

// A folder with 2,000 files at a server, one of which is deleted and put back; ui/e2e/large.spec.ts.
func TestLargeFolderInBrowser(t *testing.T) {
	s := startScreens(t)
	server, files := overSFTP(s.engine, t.TempDir(), ""), map[string]string{}
	for n := range 2000 {
		files[fmt.Sprintf("file %d.txt", n+1)] = "a file"
	}
	put(t, server.root, files)
	before := inventory(t, server.root)
	s.browse("large", map[string]func() any{"ui": func() any { return s.open(server.connection + ":") }})
	server.awaitGone(".filebridge-trash")
	wantInventory(t, server.root, before)
}

// Things go for good from the page of the trash: one entry, all of a server, and then all; ui/e2e/trash.spec.ts.
func TestTrashInBrowser(t *testing.T) {
	s := startScreens(t)
	here, there := onThisComputer(s.engine, t.TempDir()), overSFTP(s.engine, t.TempDir(), "")
	put(t, here.root, map[string]string{
		"letter.txt": "12345", "precious.txt": "precious", "cache/a": "a", "cache/deep/b": "b", "cache/link": "-> " + here.disk("precious.txt"),
	})
	put(t, there.root, map[string]string{"report.txt": "1234567890", "old/a": "a", "another.txt": "another", "Archive/2024.csv": "1,2"})
	atHome, atServer := inventory(t, here.root), inventory(t, there.root)
	here.deletedNow("letter.txt", "cache")
	there.deletedNow("report.txt", "old")
	here.onlyOurs()
	there.onlyOurs()
	s.browse("trash", map[string]func() any{
		"places": func() any { return map[string]string{"server": there.label()} },
		"delete-another": func() any {
			there.deletedNow("another.txt")
			return nil
		},
	})
	for _, p := range []*place{here, there} {
		p.awaitGone(".filebridge-trash")
	}
	wantInventory(t, here.root, atHome.without(t, "letter.txt", "cache"))
	wantInventory(t, there.root, atServer.without(t, "report.txt", "old", "another.txt"))
}

// Copies replace files at a server, by an update and by choice, and the old versions come back or go for good;
// ui/e2e/replace.spec.ts.
func TestReplaceInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	// The pages have the same size, so an update can only tell by their times which one is newer.
	put(t, home, map[string]string{
		"site/index.html": "the new page", "site/about.html": "about", "site/style.css": "style", "letter.txt": "the new letter", "notes.txt": "notes",
	})
	now := time.Now()
	if err := os.Chtimes(filepath.Join(home, "site", "index.html"), now, now); err != nil {
		t.Fatal(err)
	}
	server := overSFTP(s.engine, t.TempDir(), "")
	put(t, server.root, map[string]string{
		"site/index.html": "the old page", "site/style.css": "style", "site/photo.jpg": "only here", "letter.txt": "the old letter", "report.txt": "report",
	})
	here, there := readTree(t, home), readTree(t, server.root)
	letter, err := os.Stat(filepath.Join(server.root, "letter.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, trash := server.deletedNow("report.txt")
	server.onlyOurs()
	s.browse("replace", map[string]func() any{
		"places": func() any { return map[string]string{"server": server.label()} },
	})

	here["site/letter ("+letter.ModTime().Format("2006-01-02 15.04.05")+").txt"] = there["letter.txt"] // saved as an old version
	wantTree(t, home, here)
	want := there.without(t, "report.txt")
	want[trash+"/report.txt"] = there["report.txt"] // the only thing that is still in the trash
	want["site/index.html"], want["site/index (2).html"] = here["site/index.html"], there["site/index.html"]
	want["site/about.html"] = here["site/about.html"]
	want["letter.txt"], want["letter (2).txt"] = here["letter.txt"], here["letter.txt"]
	want["notes.txt"] = here["notes.txt"]
	server.awaitGone("site/.filebridge-trash")
	got := readTree(t, server.root)
	for name := range got {
		if strings.HasPrefix(name, ".filebridge-trash/") && strings.HasSuffix(name, "/") {
			delete(got, name)
		}
	}
	compareTrees(t, "the server", got, want)
}

// A folder goes to a server, comes back with one key, goes again, and then its original goes for good;
// ui/e2e/between.spec.ts.
func TestBetweenInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	film := large("film")
	put(t, home, map[string]string{"Trip/film.mov": film, "Trip/2025/a.jpg": "a", "Trip/2025/b.jpg": "b", "Linked/a.txt": "a", "Linked/b": "-> a.txt", "keep.txt": "keep"})
	server, h := hookedServer(t)
	server.Mkdir("/Archive")
	var line slowLine
	h.set(func() { h.write = line.write })
	id := s.addTrusted(server)
	label := (&place{engine: s.engine, connection: id}).label()
	s.browse("between", map[string]func() any{
		"places": func() any {
			return map[string]string{"home": home[1:], "server": id, "label": label, "size": "25.2 MB"}
		},
		"slow": line.set(true),
		"fast": line.set(false),
	})
	want := map[string]string{"Archive/": ""}
	for _, name := range []string{"Archive/Trip/", "Archive/Trip (2)/"} {
		want[name], want[name+"2025/"], want[name+"film.mov"], want[name+"2025/a.jpg"], want[name+"2025/b.jpg"] = "", "", film, "a", "b"
	}
	compareTrees(t, "the server", server.Tree("/"), want)
	// Only the other thing is left here, in the trash.
	var files []string
	for name := range readTree(t, home) {
		if !strings.HasSuffix(name, "/") && !strings.HasPrefix(name, "Linked/") {
			files = append(files, name)
		}
	}
	if len(files) != 1 || !strings.HasSuffix(files[0], "/keep.txt") || !strings.HasPrefix(files[0], ".filebridge-trash/") {
		t.Errorf("at home are %q", slices.Sorted(slices.Values(files)))
	}
}

// A folder of a server becomes one of this computer; ui/e2e/volumes.spec.ts.
func TestVolumeInBrowser(t *testing.T) {
	testssh.NeedMounts(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const wrong = "not-the-password-4711"
	s := startScreens(t, "HOME="+home)
	s.secrets = append(s.secrets, wrong)
	server := testssh.Start(t, testssh.Config{})
	server.Mkdir("/photos")
	server.WriteFile("/photos/a.jpg", "a picture")
	server.Mkdir("/letters")
	id := s.addTrusted(server)
	label := (&place{engine: s.engine, connection: id}).label()
	place := filepath.Join(home, "filebridge", "Pictures")
	var stands *exec.Cmd
	var saves *os.File
	s.browse("volumes", map[string]func() any{
		"places": func() any {
			return map[string]string{"label": label, "place": place, "password": testssh.Password}
		},
		"read": func() any {
			out, _ := exec.Command("cat", filepath.Join(place, "a.jpg")).CombinedOutput()
			return string(out)
		},
		"stand": func() any {
			stands = standsIn(t, place)
			return nil
		},
		"leave": func() any {
			stands.Process.Kill()
			stands.Wait()
			return nil
		},
		"write": func() any {
			var err error
			if saves, err = os.Create(filepath.Join(place, "b.jpg")); err == nil {
				_, err = saves.WriteString("half a picture")
			}
			if err != nil {
				t.Error(err)
			}
			return nil
		},
		"close": func() any {
			if _, err := saves.WriteString(" and the rest"); errors.Join(err, saves.Close()) != nil {
				t.Error(err)
			}
			return nil
		},
		"saved": func() any {
			text, _ := server.ReadFile("/photos/b.jpg")
			return text
		},
		"silence": func() any {
			server.Freeze()
			time.Sleep(6 * time.Second) // until the last list is old
			look := exec.Command("ls", place)
			testssh.EndWithTests(look)
			if err := look.Start(); err != nil {
				t.Error(err)
			}
			go look.Wait()
			return nil
		},
		"answer": func() any { server.Unfreeze(); return nil },
		"refuse": func() any {
			if _, err := s.change(id, wire.ConnectionChange{Options: map[string]string{"pass": wrong}}); err != nil {
				t.Error(err)
			}
			if out, err := exec.Command("ls", place).CombinedOutput(); err == nil {
				t.Errorf("with a wrong password: %s", out)
			}
			return nil
		},
	})
	if left := readTree(t, home); len(left) != 1 || len(s.volumes()) != 0 {
		t.Errorf("left are %v and %+v", left, s.volumes())
	}
}

// A server gets another address, and later somebody wants another server; ui/e2e/change.spec.ts.
func TestChangeInBrowser(t *testing.T) {
	s := startScreens(t)
	old := testssh.Start(t, testssh.Config{})
	other := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}})
	old.WriteFile("/gone.txt", "x")
	options := old.Options()
	first, second, third := startRelay(t, old.Addr()), startRelay(t, old.Addr()), startRelay(t, old.Addr())
	options["port"] = first.port()
	p := &place{engine: s.engine, connection: s.addTrustedWith(options), remote: true}
	s.whole(p.remove(p.sources("gone.txt")...), 1)
	first.stop()
	_, port, _ := net.SplitHostPort(other.Addr())
	s.browse("change", map[string]func() any{
		"places": func() any {
			return map[string]string{"label": p.label(), "moved": second.port(), "again": third.port(), "other": port, "password": testssh.Password}
		},
		"logins": func() any { return other.LoginAttempts() },
	})
	if n := old.WrongPasswords() + other.WrongPasswords(); n != 0 {
		t.Errorf("%d wrong passwords", n)
	}
	if c := s.connection(p.connection); c.Options["port"].Value != third.port() {
		t.Errorf("the connection is %+v", c)
	}
}
