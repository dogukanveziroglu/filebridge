//go:build unix

package main

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// process is this program, running for real with rclone.
type process struct {
	*exec.Cmd
	out  output
	done chan struct{} // closed when it has ended
}

type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

func startProcess(t *testing.T, folder string, args ...string) *process {
	t.Helper()
	return startCommand(t, folder, exec.Command(os.Args[0], args...))
}

func startCommand(t *testing.T, folder string, command *exec.Cmd) *process {
	t.Helper()
	p := &process{Cmd: command, done: make(chan struct{})}
	p.Env = append(os.Environ(), "FILEBRIDGE_TEST_MAIN=1", "FILEBRIDGE_HOME="+folder, "HOME="+cmp.Or(os.Getenv("FILEBRIDGE_TEST_HOME_OF_USER"), t.TempDir()),
		"DBUS_SESSION_BUS_ADDRESS="+cmp.Or(os.Getenv("FILEBRIDGE_TEST_BUS"), "unix:path=/nonexistent/bus"), // keeps the vault of the user out
		iconVariable+"="+cmp.Or(os.Getenv("FILEBRIDGE_TEST_ICON"), "off"))                                  // and nothing appears on his desktop
	p.Stdout, p.Stderr = &p.out, &p.out
	testssh.InheritNothing(command)
	testssh.EndWithTests(command)
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		p.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		p.Process.Kill()
		<-p.done
	})
	return p
}

func (p *process) waitForExit(t *testing.T, want int) {
	t.Helper()
	select {
	case <-p.done:
		if got := p.ProcessState.ExitCode(); got != want {
			t.Errorf("exit code %d, want %d; output:\n%s", got, want, p.out.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the process does not end; output:\n%s", p.out.String())
	}
}

// initStore creates a store and returns the path of its key file.
func initStore(t *testing.T, folder string) string {
	t.Helper()
	keyFile := filepath.Join(t.TempDir(), "key")
	r := runWith(t, os.Stdin, "--home", folder, "init", "--key-file", keyFile)
	if r.code != exitOK {
		t.Fatalf("init: %+v", r)
	}
	contains(t, "init", r.errOut, "NOTICE: The key of the store is in the file "+keyFile, "not encrypted")
	return keyFile
}

// startEngine runs "engine run" and waits until it answers. Except on Linux, where startProcess
// hides it, the engine would use the vault of the user if the folder had no store.
func startEngine(t *testing.T, folder string, args ...string) (*process, *client.Client) {
	t.Helper()
	p := startProcess(t, folder, append([]string{"engine", "run"}, args...)...)
	return p, p.connect(t, folder)
}

func (p *process) connect(t *testing.T, folder string) *client.Client {
	t.Helper()
	dirs, err := home.Resolve(folder)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c, err := client.Connect(t.Context(), dirs)
		if err == nil {
			return c
		}
		select {
		case <-p.done:
			t.Fatalf("the engine has ended:\n%s", p.out.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no engine: %v; output:\n%s", err, p.out.String())
		}
	}
}

func noRuntimeFile(t *testing.T, folder string) {
	t.Helper()
	dirs, err := home.Resolve(folder)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dirs.ReadRuntime(); !errors.Is(err, home.ErrNoEngine) {
		t.Errorf("reading the runtime file: %v, want ErrNoEngine", err)
	}
}

// Acceptance criterion 3.
func TestEngineProcess(t *testing.T) {
	folder := t.TempDir()
	keyFile := initStore(t, folder)
	first, c := startEngine(t, folder)
	if _, err := c.Raw(t.Context(), http.MethodGet, "/v1/engine", nil); err != nil {
		t.Error(err)
	}

	status := startProcess(t, folder, "status")
	status.waitForExit(t, exitOK)
	contains(t, "status", status.out.String(), "Store:   ready", "Warning: The key of the store is in the file "+keyFile)

	second := startProcess(t, folder, "engine", "run")
	second.waitForExit(t, exitAlreadyRunning)
	contains(t, "second engine", second.out.String(), "already running", "process "+strconv.Itoa(first.Process.Pid))

	if err := first.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	first.waitForExit(t, exitOK)
	noRuntimeFile(t, folder)
	contains(t, "first engine", first.out.String(), "NOTICE: The key of the store is in the file "+keyFile, "!in memory")

	// The same with the command, and the home folder is free again.
	next, _ := startEngine(t, folder)
	startProcess(t, folder, "engine", "stop").waitForExit(t, exitOK)
	next.waitForExit(t, exitOK)
	noRuntimeFile(t, folder)
}

// Closing the terminal window stops an engine in order, unless it was started with nohup.
func TestEngineTerminalIsClosed(t *testing.T) {
	folder := t.TempDir()
	initStore(t, folder)
	p, _ := startEngine(t, folder)
	dirs, err := home.Resolve(folder)
	if err != nil {
		t.Fatal(err)
	}
	file, err := dirs.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	// The engine waits a moment for a client that has not sent its request yet.
	slow, err := net.Dial("tcp", strings.TrimPrefix(file.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	// Connections are taken in their order. So as soon as a later one has an answer, the engine knows of this one.
	later, err := net.Dial("tcp", strings.TrimPrefix(file.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer later.Close()
	fmt.Fprint(later, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
	if _, err := io.ReadAll(later); err != nil {
		t.Fatal(err)
	}
	// The shell sends the signal, and the system does, too.
	for range 10 {
		if err := p.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatalf("the engine did not wait: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	slow.Close()
	p.waitForExit(t, exitOK)
	noRuntimeFile(t, folder)

	p = startCommand(t, folder, exec.Command("/bin/sh", "-c", `trap "" HUP; exec "$0" engine run`, os.Args[0]))
	c := p.connect(t, folder)
	if err := p.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // time to stop, if it did
	if _, err := c.Raw(t.Context(), http.MethodGet, "/v1/engine", nil); err != nil {
		t.Errorf("after nohup: %v; output:\n%s", err, p.out.String())
	}
}

// A crash leaves the runtime file behind. Clients must not trust it, and the next
// engine starts anyway.
func TestCrashedEngine(t *testing.T) {
	folder := t.TempDir()
	initStore(t, folder)
	first, _ := startEngine(t, folder)
	first.Process.Kill()
	<-first.done
	if matches, _ := filepath.Glob(filepath.Join(folder, "run", "engine.json")); len(matches) != 1 {
		t.Fatal("the crash left no runtime file, so this test proves nothing")
	}
	status := startProcess(t, folder, "status")
	status.waitForExit(t, exitError)
	contains(t, "status", status.out.String(), "no engine is running", "filebridge engine start")
	startEngine(t, folder)
}

// Without a vault, the engine names the command that creates a store. It has to work for the
// folder of this engine, and in any current folder.
func TestCommandForTheStore(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only on Linux can a test take the vault of the user away")
	}
	above := t.TempDir()
	folder, keyFile := filepath.Join(above, "with space"), filepath.Join(above, "key")
	t.Chdir(above)
	engine, c := startEngine(t, folder, "--home", "with space")
	command := "filebridge --home " + quote(folder) + " init --key-file PATH"
	status := runWith(t, os.Stdin, "--home", folder, "status")
	contains(t, "status", status.out, "Store:   uninitialised", "run: "+command+"\n")
	refused := runWith(t, os.Stdin, "--home", folder, "connections")
	contains(t, "connections", refused.errOut, "run: "+command+" (store_uninitialised)\n")
	if _, err := c.Raw(t.Context(), http.MethodPost, "/v1/engine/stop", nil); err != nil {
		t.Fatal(err)
	}
	engine.waitForExit(t, exitOK)
	contains(t, "engine", engine.out.String(), "run: "+command+"\n")

	r := runWith(t, os.Stdin, "--home", folder, "init", "--key-file", keyFile)
	if r.code != exitOK {
		t.Fatalf("init: %+v", r)
	}
	_, c = startEngine(t, folder, "--home", folder)
	if _, err := c.Raw(t.Context(), http.MethodGet, "/v1/connections", nil); err != nil {
		t.Error(err)
	}
}

// The whole way: add a server, see its fingerprint, trust it, list a folder.
func TestServerFromStartToEnd(t *testing.T) {
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/hello.txt", "hello")
	folder := t.TempDir()
	initStore(t, folder)
	engine, _ := startEngine(t, folder, "--debug")

	var all strings.Builder // everything any command has printed
	command := func(input string, args ...string) result {
		t.Helper()
		r := (&fakeEngine{home: folder}).run(t, input, args...)
		all.WriteString(r.out + r.errOut)
		return r
	}
	id, r := addServer(t, folder, server)
	all.WriteString(r.out + r.errOut)

	r = command("", "ls", id+":", "--json")
	var refused wire.ErrorBody
	if err := json.Unmarshal([]byte(r.out), &refused); err != nil || refused.Error.Code != wire.CodeTrustRequired {
		t.Fatalf("ls before trust: %+v", r)
	}
	if n := server.LoginAttempts(); n != 0 {
		t.Errorf("%d login attempts before the server was trusted", n)
	}
	if r := command("", "trust", refused.Error.Details.Challenge.ID); r.code != exitOK {
		t.Fatalf("trust: %+v", r)
	}
	r = command("", "ls", id)
	if r.code != exitOK || !strings.HasSuffix(r.out, "  hello.txt\n") {
		t.Errorf("ls: %+v", r)
	}
	command("", "connections")
	command("", "engine", "stop")
	engine.waitForExit(t, exitOK)
	contains(t, "output and log", all.String()+engine.out.String(), "level=DEBUG", "!"+testssh.Password)
}

// writeTree makes a folder with files in it and returns their contents by path.
func writeTree(t *testing.T, folder string, files int) map[string]string {
	t.Helper()
	tree := make(map[string]string)
	for i := range files {
		tree[fmt.Sprintf("sub%d/şarkı %d.txt", i%7, i)] = strings.Repeat(fmt.Sprintln("line", i), 100*(i%50))
	}
	for path, content := range tree {
		full := filepath.Join(folder, path)
		if err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o700), os.WriteFile(full, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return tree
}

// wantTree checks that a folder has exactly these files, so also no temporary ones.
func wantTree(t *testing.T, folder string, want map[string]string) {
	t.Helper()
	found := 0
	err := filepath.WalkDir(folder, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		if expected, ok := want[name]; err != nil || !ok || string(content) != expected {
			t.Errorf("%s: unknown or wrong, %d bytes, %v", name, len(content), err)
		}
		found++
		return nil
	})
	if err != nil || found != len(want) {
		t.Errorf("%d files in %s, want %d; %v", found, folder, len(want), err)
	}
}

// addServer adds a connection to a server. It also returns what the command has printed.
func addServer(t *testing.T, folder string, server *testssh.Server) (id string, r result) {
	t.Helper()
	args := []string{"connections", "add", "sftp", "--label", "NAS", "--json", "--secret", "pass"}
	for name, value := range server.Options() {
		if name != "pass" {
			args = append(args, "-o", name+"="+value)
		}
	}
	r = (&fakeEngine{home: folder}).run(t, testssh.Password+"\n", args...)
	var added wire.Connection
	if r.code != exitOK || json.Unmarshal([]byte(r.out), &added) != nil {
		t.Fatalf("add: %+v", r)
	}
	return added.ID, r
}

// startWithWebDAV starts an engine and connects it to a folder of a server on which filebridge deletes no folder for good.
func startWithWebDAV(t *testing.T) (f *fakeEngine, connection, remote string) {
	t.Helper()
	folder, remote := t.TempDir(), t.TempDir()
	server := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(remote), LockSystem: webdav.NewMemLS()})
	t.Cleanup(server.Close)
	initStore(t, folder)
	startEngine(t, folder)
	f = &fakeEngine{home: folder}
	var added wire.Connection
	r := f.run(t, "dav-pass-1\n", "connections", "add", "webdav", "--label", "NAS", "--json", "-o", "url="+server.URL, "-o", "user=me", "--secret", "pass")
	if r.code != exitOK || json.Unmarshal([]byte(r.out), &added) != nil {
		t.Fatalf("add: %+v", r)
	}
	return f, added.ID, remote
}

// wants runs a command that has to end with this code.
func (f *fakeEngine) wants(t *testing.T, code int, args ...string) result {
	t.Helper()
	r := f.run(t, "", args...)
	if r.code != code {
		t.Fatalf("%q: want the code %d, got %+v", args, code, r)
	}
	return r
}

// offered returns the command that comes after a text.
func (f *fakeEngine) offered(t *testing.T, r result, text string) []string {
	t.Helper()
	_, command, isThere := strings.Cut(r.out, text+" with: filebridge --home "+f.home+" ")
	command, _, _ = strings.Cut(command, "\n")
	if !isThere {
		t.Fatalf("no command after %q: %+v", text, r)
	}
	return strings.Fields(command)
}

// binnedAt returns what the trash has, by its old place.
func (f *fakeEngine) binnedAt(t *testing.T) map[string]wire.TrashEntry {
	t.Helper()
	var page wire.Trash
	if err := json.Unmarshal([]byte(f.wants(t, exitOK, "trash", "--json").out), &page); err != nil {
		t.Fatal(err)
	}
	all := map[string]wire.TrashEntry{}
	for _, e := range page.Entries {
		all[e.Path] = e
	}
	return all
}

// On some servers, filebridge deletes nothing for good. Whoever runs what each command names next, and deletes there what it
// says, has nothing left in the trash and in its list. Nobody says to delete anything before filebridge has looked.
func TestOriginalsThatAreDeletedOnTheServer(t *testing.T) {
	f, connection, remote := startWithWebDAV(t)
	target := t.TempDir()
	writeTree(t, filepath.Join(remote, "docs"), 3)
	r := f.run(t, "", "mv", connection+":docs", target)
	_, place, _ := strings.Cut(r.out, "In the trash: "+connection+":")
	place, _, _ = strings.Cut(place, "\n")
	if r.code != exitOK || !strings.HasPrefix(place, ".filebridge-trash/") {
		t.Fatalf("mv: %+v", r)
	}
	contains(t, "mv", r.out, "It looks at them once more, and then says what to delete on the server itself.\n", "!delete the folder", "!forget")
	next := func(text string) []string { return f.offered(t, r, text) }
	_, move, _ := strings.Cut(strings.Join(next("Put them back"), " "), "restore ")
	if r = f.run(t, "", append(next("To free that space, begin"), "--yes")...); r.code != exitError {
		t.Errorf("the look: %+v", r)
	}
	contains(t, "the look", r.out, "cannot delete 1 thing for good there yet:\n  "+connection+":"+place+"/docs\n")
	forget := next("Then take it off the list")
	// Whoever comes back later reads the same.
	r = f.run(t, "", "transfers", move)
	contains(t, "after the look", r.out, "In the trash: "+connection+":"+place+"\n", "on the server itself, and nothing beside it:\n  "+connection+":"+place+"/docs\nOnce", "!trash empty")
	if later := next("Once that is done, take them off the list"); !slices.Equal(later, forget) {
		t.Errorf("got the command %q, want %q", later, forget)
	}
	if err := os.RemoveAll(filepath.Join(remote, filepath.FromSlash(place), "docs")); err != nil {
		t.Fatal(err)
	}
	if r = f.run(t, "", forget...); r.code != exitOK || !strings.HasPrefix(r.out, connection+":docs/, in the trash at "+connection+":"+place+"/docs\n") {
		t.Errorf("%q: %+v", forget, r)
	}
	if r := f.run(t, "", "trash"); r.out != "Nothing is in the trash.\n" {
		t.Errorf("the list has %+v", r)
	}
}

// Somebody takes an original off the list, because he wants to keep what a program has written into it. No text may name the
// folder that it is in: whoever deletes that on the server loses it.
func TestOriginalOffTheListIsNotDeletedOnTheServer(t *testing.T) {
	f, connection, remote := startWithWebDAV(t)
	writeTree(t, filepath.Join(remote, "docs"), 2)
	writeTree(t, filepath.Join(remote, "papers"), 2)
	r := f.wants(t, exitOK, "mv", connection+":docs", connection+":papers", t.TempDir())
	move := f.offered(t, r, "Put them back")[2]
	entries := f.binnedAt(t)
	late := filepath.Join(remote, filepath.FromSlash(entries["docs"].Place), "late.txt")
	if err := os.WriteFile(late, []byte("only here"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.wants(t, exitError, "trash", "empty", "--transfer", move, "--yes")
	f.wants(t, exitOK, "trash", "forget", entries["docs"].ID)

	r = f.wants(t, exitOK, "transfers", move)
	contains(t, "after that", r.out, "on the server itself, and nothing beside it:\n  "+connection+":"+entries["papers"].Place+"\nOnce that is done", "!/docs\n", "!the folder")
	if err := os.RemoveAll(filepath.Join(remote, filepath.FromSlash(entries["papers"].Place))); err != nil {
		t.Fatal(err)
	}
	f.wants(t, exitOK, f.offered(t, r, "Once that is done, take them off the list")...)
	contains(t, "at the end", f.wants(t, exitOK, "transfers", move).out, "!take up", "!trash forget")
	if text, err := os.ReadFile(late); string(text) != "only here" {
		t.Errorf("the only version has %q, %v", text, err)
	}
}

// A folder was moved with the trash that was in it, and an original in there has something new. An erase of everything leaves
// the folder then, so nobody offers it. As soon as that original is off the list, nothing but these texts tells of it.
func TestSomethingNewInsideOfAnOriginal(t *testing.T) {
	f, connection, _ := startWithWebDAV(t)
	from := t.TempDir()
	for _, isForgotten := range []bool{true, false} {
		folder := filepath.Join(from, fmt.Sprintf("docs %t", isForgotten))
		writeTree(t, folder, 2)
		writeTree(t, filepath.Join(folder, "log"), 1)
		f.wants(t, exitOK, "mv", filepath.Join(folder, "log"), connection+":")
		at := func(path string) string { return strings.TrimPrefix(filepath.ToSlash(path), "/") }
		log := f.binnedAt(t)[at(folder)+"/log"]
		if err := os.WriteFile(filepath.Join("/", filepath.FromSlash(log.Place), "late.txt"), []byte("only here"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.wants(t, exitError, "trash", "empty", "--yes")

		r := f.wants(t, exitOK, "mv", folder, connection+":")
		log, docs := f.binnedAt(t)[at(folder)+"/log"], f.binnedAt(t)[at(folder)]
		const look = "Something inside of them can be nowhere else. Look at it before you delete them for good:\n  "
		contains(t, "mv", r.out, look+placeNow(log)+" (", "written after it was copied", "!trash empty")
		later := f.wants(t, exitOK, "transfers", f.offered(t, r, "Put them back")[2])
		contains(t, "later", later.out, look+placeNow(log)+" (", "!trash empty")
		remove := f.offered(t, later, "If you do not need that, delete them for good")
		if want := []string{"trash", "delete", docs.ID}; !slices.Equal(remove, want) {
			t.Errorf("got the command %q, want %q", remove, want)
		}

		if isForgotten {
			r = f.wants(t, exitOK, "trash", "forget", log.ID)
			contains(t, "forget", r.out, "Taken off the list: 1\nSomething of that is inside of this, which is still in the list. If you delete this for good, it goes too:\n  "+placeNow(docs)+" (", "\"filebridge trash empty\" leaves it.")
			contains(t, "the move around it", f.wants(t, exitOK, "transfers", docs.Transfer).out, "Look at them before you delete them for good.", "!trash empty")
			f.wants(t, exitSkipped, "trash", "empty", "--yes")
			if text, err := os.ReadFile(filepath.Join("/", filepath.FromSlash(log.Place), "late.txt")); string(text) != "only here" {
				t.Errorf("the only version has %q, %v", text, err)
			}
			continue
		}
		f.wants(t, exitOK, append(remove, "--yes")...)
		if _, err := os.Lstat(filepath.Join("/", filepath.FromSlash(docs.Place))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("after the command that was offered: %v", err)
		}
	}
}

// Files go to a server and back, with everything a user meets on the way.
func TestCopyFromStartToEnd(t *testing.T) {
	remote, local, back, folder := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: remote})
	initStore(t, folder)
	engine, _ := startEngine(t, folder)
	events, ended := listen(t, folder)
	command := func(args ...string) result {
		t.Helper()
		return (&fakeEngine{home: folder}).run(t, "", args...)
	}
	id, _ := addServer(t, folder, server)
	tree := writeTree(t, filepath.Join(local, "music"), 30)

	r := command("cp", filepath.Join(local, "music"), id+":")
	if r.code != exitError || server.LoginAttempts() != 0 {
		t.Fatalf("a server nobody trusts: %+v, %d login attempts", r, server.LoginAttempts())
	}
	challenge := regexp.MustCompile(` trust ([^ ]+)\n`).FindStringSubmatch(r.errOut)
	if challenge == nil {
		t.Fatalf("no challenge: %+v", r)
	}
	if r := command("trust", challenge[1]); r.code != exitOK {
		t.Fatalf("trust: %+v", r)
	}
	// The transfer has waited for the answer and goes on by itself.
	waiting := regexp.MustCompile(`The transfer ([^ ]+) stays in the queue`).FindStringSubmatch(r.errOut)
	if waiting == nil {
		t.Fatalf("no transfer: %+v", r)
	}
	waitForTransfer(t, folder, waiting[1])
	wantTree(t, filepath.Join(remote, "music"), tree)
	if r := command("cp", id+":music", back); r.code != exitOK {
		t.Fatalf("cp from the server: %+v", r)
	}
	wantTree(t, filepath.Join(back, "music"), tree)

	r = command("cp", "c_nothing:x", back)
	if r.code != exitError {
		t.Errorf("an unknown connection: %+v", r)
	}
	contains(t, "errors", r.errOut, `no connection has the id "c_nothing" (not_found)`, "!queue")

	// A name that is taken.
	if err := os.WriteFile(filepath.Join(local, "note.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remote, "note.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = command("cp", "--skip-existing", filepath.Join(local, "note.txt"), id+":")
	if r.code != exitSkipped {
		t.Errorf("a skipped file: %+v", r)
	}
	contains(t, "summary", r.out, "skipped: "+filepath.Join(local, "note.txt")+": ", "0 of 1 files copied", "1 skipped")
	if r := command("cp", filepath.Join(local, "note.txt"), id+":"); r.code != exitOK {
		t.Errorf("a name that is taken: %+v", r)
	}
	for name, want := range map[string]string{"note.txt": "old", "note (2).txt": "new"} {
		if got, err := os.ReadFile(filepath.Join(remote, name)); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, want)
		}
	}
	contains(t, "transfers", command("transfers").out, "finished", id+":music", back)
	if r := command("transfers", "rm", waiting[1]); r.code != exitOK {
		t.Errorf("transfers rm: %+v", r)
	}

	for _, text := range []string{"event: transfer\n", `"id":"` + waiting[1] + `"`, `"state":"finished"`, "event: transfer_removed\ndata: {\"id\":\"" + waiting[1] + "\"}\n"} {
		for deadline := time.Now().Add(20 * time.Second); !strings.Contains(events.String(), text); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no event has %q:\n%s", text, events.String())
			}
		}
	}
	command("engine", "stop")
	engine.waitForExit(t, exitOK)
	if err := <-ended; err != nil {
		t.Errorf("the events have ended with %v", err)
	}
	contains(t, "events", events.String(), "!"+testssh.Password)
}

// listen writes down all events of an engine until it stops.
func listen(t *testing.T, folder string) (events *output, ended <-chan error) {
	t.Helper()
	dirs, err := home.Resolve(folder)
	if err != nil {
		t.Fatal(err)
	}
	file, err := dirs.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, file.URL+"/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+file.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	events = &output{}
	end := make(chan error, 1)
	go func() {
		defer response.Body.Close()
		_, err := io.Copy(events, response.Body)
		end <- err
	}()
	return events, end
}

// Folders are made at a server and on this computer, and what the engine needs stays where it is. This
// is a real engine, so everything that is named here is in a folder of the test.
func TestFoldersAndPlacesOfTheEngine(t *testing.T) {
	remote, local, folder := t.TempDir(), t.TempDir(), t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: remote})
	keyFile := initStore(t, folder)
	engine, _ := startEngine(t, folder)
	command := func(args ...string) result {
		t.Helper()
		return (&fakeEngine{home: folder}).run(t, "", args...)
	}
	id, _ := addServer(t, folder, server)

	r := command("mkdir", id+":new")
	challenge := regexp.MustCompile(` trust ([^ ]+)\n`).FindStringSubmatch(r.errOut)
	if r.code != exitError || challenge == nil || server.LoginAttempts() != 0 {
		t.Fatalf("a server nobody trusts: %+v, %d login attempts", r, server.LoginAttempts())
	}
	if r := command("trust", challenge[1]); r.code != exitOK {
		t.Fatalf("trust: %+v", r)
	}
	if err := os.WriteFile(filepath.Join(remote, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		args []string
		code int
		text string
	}{
		{[]string{id + ":new", id + ":new/ş b", filepath.Join(local, "here")}, exitOK, ""},
		{[]string{id + ":new"}, exitError, "(exists)"},
		{[]string{"-p", id + ":new", id + ":a/b/c"}, exitOK, ""},
		{[]string{"-p", id + ":file"}, exitError, "(exists)"},
		{[]string{id + ":gone/x"}, exitError, "(path_not_found)"},
		{[]string{id + ":.filebridge-trash"}, exitError, "uses itself"},
		{[]string{filepath.Join(folder, "config", "x")}, exitError, "belongs to the engine"},
	} {
		if r := command(append([]string{"mkdir"}, test.args...)...); r.code != test.code || !strings.Contains(r.errOut, test.text) {
			t.Errorf("mkdir %q: %+v", test.args, r)
		}
	}
	for _, path := range []string{filepath.Join(remote, "new", "ş b"), filepath.Join(remote, "a", "b", "c"), filepath.Join(local, "here")} {
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			t.Errorf("%s: %v", path, err)
		}
	}

	// Refused before there is a transfer.
	for _, args := range [][]string{
		{"rm", folder}, {"rm", filepath.Join(folder, "config")}, {"rm", keyFile}, {"rm", filepath.Dir(keyFile)}, {"rm", id + ":"},
		{"mv", folder, local}, {"mv", filepath.Join(local, "here"), filepath.Join(folder, "state")}, {"rename", folder, "x"},
		{"rename", filepath.Join(local, "here"), ".filebridge-trash"}, {"rm", id + ":a/.filebridge-trash/x"},
	} {
		r := command(args...)
		if r.code != exitError {
			t.Errorf("%q: %+v", args, r)
		}
		contains(t, fmt.Sprintf("%q", args), r.errOut, "(bad_request)", "!queue", "!can only copy")
	}
	for _, args := range [][]string{
		{"cp", "--replace", id + ":" + filepath.Base(keyFile), filepath.Dir(keyFile)}, {"cp", "--update", id + ":new", id + ":config", folder},
		{"cp", "--replace", id + ":file", filepath.Join(folder, "config")},
	} {
		r := command(args...)
		if r.code != exitError {
			t.Errorf("%q: %+v", args, r)
		}
		contains(t, fmt.Sprintf("%q", args), r.errOut, "belongs to the engine", "(bad_request)")
	}
	if r := command("transfers", "--json"); r.out != "[]\n" {
		t.Errorf("there are transfers: %s", r.out)
	}
	if r := command("trash", id); r.code != exitOK || r.out != "Nothing of "+id+" is in the trash.\n" {
		t.Errorf("trash: %+v", r)
	}
	command("engine", "stop")
	engine.waitForExit(t, exitOK)
}

// Ctrl+C pauses a transfer, even if the server is frozen. Its connection cannot be deleted
// before the transfer is cancelled.
func TestInterruptedCopyToAFrozenServer(t *testing.T) {
	remote, local, folder := t.TempDir(), t.TempDir(), t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: remote})
	initStore(t, folder)
	engine, _ := startEngine(t, folder)
	command := func(args ...string) result {
		t.Helper()
		return (&fakeEngine{home: folder}).run(t, "", args...)
	}
	id, _ := addServer(t, folder, server)
	var refused wire.ErrorBody
	if err := json.Unmarshal([]byte(command("ls", id, "--json").out), &refused); err != nil || refused.Error.Details == nil {
		t.Fatalf("no challenge: %+v, %v", refused, err)
	}
	command("trust", refused.Error.Details.Challenge.ID)
	tree := writeTree(t, filepath.Join(local, "music"), 200)

	copying := startProcess(t, folder, "cp", filepath.Join(local, "music"), id+":")
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		if matches, _ := filepath.Glob(filepath.Join(remote, "music", "*", "*")); len(matches) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("nothing is copied; output:\n%s", copying.out.String())
		}
	}
	server.Freeze()
	copying.Process.Signal(os.Interrupt)
	copying.waitForExit(t, exitError)
	resume := regexp.MustCompile(` transfers resume ([^ ]+)\n`).FindStringSubmatch(copying.out.String())
	if resume == nil {
		t.Fatalf("not paused:\n%s", copying.out.String())
	}
	transfer := resume[1]
	r := command("connections", "rm", id)
	if r.code != exitError {
		t.Errorf("the connection was deleted: %+v", r)
	}
	contains(t, "errors", r.errOut, transfer, "(in_use)")

	server.Unfreeze()
	if r := command("transfers", "resume", transfer); r.code != exitOK {
		t.Errorf("resume: %+v", r)
	}
	waitForTransfer(t, folder, transfer)
	wantTree(t, filepath.Join(remote, "music"), tree)
	if r := command("connections", "rm", id); r.code != exitOK {
		t.Errorf("the connection is still in use: %+v", r)
	}
	if r := command("transfers", "rm", transfer); r.code != exitOK {
		t.Errorf("transfers rm: %+v", r)
	}
	contains(t, "transfers", command("transfers").out, "!"+transfer)
	command("engine", "stop")
	engine.waitForExit(t, exitOK)
}

// waitForTransfer waits until every file of a transfer is copied.
func waitForTransfer(t *testing.T, folder, id string) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		r := (&fakeEngine{home: folder}).run(t, "", "--json", "transfers", id)
		var got wire.Transfer
		if err := json.NewDecoder(strings.NewReader(r.out)).Decode(&got); err != nil {
			t.Fatalf("%v: %+v", err, r)
		}
		if got.State == wire.TransferFinished && got.Files.Done == got.Files.Total {
			return
		}
		if got.State == wire.TransferFinished || time.Now().After(deadline) {
			t.Fatalf("the transfer does not end well: %+v", r)
		}
	}
}

// A transfer goes on after the engine was killed or stopped, and a paused one stays paused.
func TestTransfersAfterARestart(t *testing.T) {
	source, target, folder := t.TempDir(), t.TempDir(), t.TempDir()
	tree := writeTree(t, filepath.Join(source, "music"), 200)
	command := func(args ...string) result {
		t.Helper()
		return (&fakeEngine{home: folder}).run(t, "", append([]string{"--json"}, args...)...)
	}
	start := func(name string) string {
		t.Helper()
		into := filepath.Join(target, name)
		if err := os.Mkdir(into, 0o700); err != nil {
			t.Fatal(err)
		}
		r := command("cp", "--detach", filepath.Join(source, "music"), into)
		var got wire.Transfer
		if r.code != exitOK || json.Unmarshal([]byte(r.out), &got) != nil {
			t.Fatalf("cp: %+v", r)
		}
		return got.ID
	}

	initStore(t, folder)
	first, _ := startEngine(t, folder)
	paused := start("paused")
	if r := command("transfers", "pause", paused); r.code != exitOK {
		t.Fatalf("pause: %+v", r)
	}
	killed := start("killed")
	first.Process.Kill()
	<-first.done

	second, _ := startEngine(t, folder)
	waitForTransfer(t, folder, killed)
	wantTree(t, filepath.Join(target, "killed", "music"), tree)

	stopped := start("stopped")
	begin := time.Now()
	command("engine", "stop")
	second.waitForExit(t, exitOK)
	if took := time.Since(begin); took > 10*time.Second {
		t.Errorf("the stop took %v", took)
	}
	contains(t, "log", second.out.String(), "!level=ERROR", "!level=WARN")
	if copied, _ := filepath.Glob(filepath.Join(target, "stopped", "music", "*", "*")); len(copied) == len(tree) {
		t.Log("the transfer had ended before the engine, so this does not show that it goes on")
	}
	startEngine(t, folder)
	waitForTransfer(t, folder, stopped)
	wantTree(t, filepath.Join(target, "stopped", "music"), tree)

	contains(t, "the paused transfer", command("transfers", paused).out, `"state":"paused"`)
	if r := command("transfers", "resume", paused); r.code != exitOK {
		t.Fatalf("resume: %+v", r)
	}
	waitForTransfer(t, folder, paused)
	wantTree(t, filepath.Join(target, "paused", "music"), tree)
	wantTree(t, filepath.Join(source, "music"), tree)
}

// The engine starts without the list of transfers, says so and keeps the damaged file.
func TestDamagedListOfTransfers(t *testing.T) {
	folder := t.TempDir()
	const content = "this is not a database, but somebody may still want to look at it"
	file := filepath.Join(folder, "state", "state.db")
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
	initStore(t, folder)
	engine, _ := startEngine(t, folder)
	r := (&fakeEngine{home: folder}).run(t, "", "status")
	contains(t, "status", r.out, "Warning: The list of transfers and of the trash was damaged", file+".damaged-")
	(&fakeEngine{home: folder}).run(t, "", "engine", "stop") // it says that at its start, but not before somebody can ask it
	engine.waitForExit(t, exitOK)
	contains(t, "engine", engine.out.String(), "NOTICE: The list of transfers and of the trash was damaged")
	kept, _ := filepath.Glob(file + ".damaged-*")
	if len(kept) != 1 {
		t.Fatalf("kept %q", kept)
	}
	if got, err := os.ReadFile(kept[0]); err != nil || string(got) != content {
		t.Errorf("kept %q, %v", got, err)
	}
}

// An engine that cannot read the list of transfers must not start with an empty one, and it
// must not change the file.
func TestListOfTransfersFromANewerVersion(t *testing.T) {
	folder := t.TempDir()
	initStore(t, folder)
	first, _ := startEngine(t, folder)
	(&fakeEngine{home: folder}).run(t, "", "engine", "stop")
	first.waitForExit(t, exitOK)
	file := filepath.Join(folder, "state", "state.db")
	db, err := sql.Open("sqlite", file) // the driver comes with internal/state
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 1000"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	next := startProcess(t, folder, "engine", "run")
	next.waitForExit(t, exitError)
	contains(t, "output", next.out.String(), file, "newer version", "!running (process")
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(after, before) {
		t.Errorf("the file has changed, %v", err)
	}
	noRuntimeFile(t, folder)
}

// Acceptance criterion 16, with rclone and the debug log.
func TestNoSecretInLogOrAnswers(t *testing.T) {
	const password = "S3cret/päss+word"
	folder := t.TempDir()
	initStore(t, folder)
	p, c := startEngine(t, folder, "--debug")
	created, err := c.Raw(t.Context(), http.MethodPost, "/v1/connections", wire.NewConnection{
		Label: "x", Type: "webdav",
		// Nothing listens on this port.
		Options: map[string]string{"url": "http://127.0.0.1:1/", "user": "me", "pass": password},
	})
	if err != nil {
		t.Fatal(err)
	}
	var connection wire.Connection
	if err := json.Unmarshal(created, &connection); err != nil {
		t.Fatal(err)
	}
	id := connection.ID
	list, err := c.Raw(t.Context(), http.MethodGet, "/v1/connections", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Raw(t.Context(), http.MethodPost, "/v1/connections/"+id+"/check", nil)
	if err == nil {
		t.Error("the check of a closed port succeeded")
	} else {
		contains(t, "check", err.Error(), "!S3cret", "!word")
	}
	contains(t, "answers", string(created)+string(list), id, "!S3cret", "!word")

	p.Process.Signal(syscall.SIGTERM)
	p.waitForExit(t, exitOK)
	contains(t, "log", p.out.String(), "level=DEBUG", "!S3cret", "!fbk_")
	filepath.WalkDir(folder, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		contains(t, path, string(data), "!S3cret")
		return nil
	})
}
