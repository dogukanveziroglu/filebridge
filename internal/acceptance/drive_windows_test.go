package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has what the tests of drives_windows_test.go need: an engine, a server and programs of Windows. The helpers of the other systems are
// about signals, shells and folders.

// program is the path of the built binary.
var program string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "filebridge-acceptance-")
	if err == nil {
		program = filepath.Join(dir, "filebridge.exe")
		var said []byte
		if said, err = exec.Command("go", "build", "-o", program, "github.com/dogukanveziroglu/filebridge/cmd/filebridge").CombinedOutput(); err != nil {
			err = fmt.Errorf("cannot build the program: %w\n%s", err, said)
		}
	}
	code := 1
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = m.Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// needDrives skips a test where nobody has asked for drives. Then WinFsp has to be there.
func needDrives(t *testing.T) {
	t.Helper()
	if os.Getenv("FILEBRIDGE_TEST_DRIVES") == "" {
		t.Skip("this test shows servers as drives of this computer. If you want that, set FILEBRIDGE_TEST_DRIVES=1")
	}
}

// engine is a running "filebridge engine run --debug" and a verified client for it.
type engine struct {
	*client.Client
	t       *testing.T
	dirs    home.Dirs
	home    string // of the user
	env     []string
	log     string // the path of the log
	process *exec.Cmd
	done    chan struct{} // closed when the process has ended
}

func start(t *testing.T, env ...string) *engine {
	t.Helper()
	e := &engine{t: t, home: t.TempDir(), log: filepath.Join(t.TempDir(), "log")}
	folder := t.TempDir()
	var err error
	if e.dirs, err = home.Resolve(folder); err != nil {
		t.Fatal(err)
	}
	e.env = append(append(os.Environ(), "FILEBRIDGE_HOME="+folder, "USERPROFILE="+e.home, "HOME="+e.home), env...)
	e.must("init", "--key-file", filepath.Join(t.TempDir(), "key"))
	e.launch()
	return e
}

// launch starts the process and waits until it answers. After a crash, it starts the next one with the same folders and the same log.
func (e *engine) launch() {
	e.t.Helper()
	log, err := os.OpenFile(e.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		e.t.Fatal(err)
	}
	defer log.Close()
	process, done := e.command("engine", "run", "--debug"), make(chan struct{})
	process.Stdout, process.Stderr = log, log
	process.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP} // so that it can get a Ctrl+Break of its own
	if err := process.Start(); err != nil {
		e.t.Fatal(err)
	}
	go func() {
		process.Wait()
		close(done)
	}()
	if e.process == nil {
		e.t.Cleanup(e.finish)
	}
	e.process, e.done = process, done
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		if e.Client, err = client.Connect(e.t.Context(), e.dirs); err == nil {
			return
		}
		select {
		case <-done:
			e.t.Fatalf("the engine has ended: %v\n%s", err, readFile(e.t, e.log))
		default:
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("no engine: %v", err)
		}
	}
}

func (e *engine) command(args ...string) *exec.Cmd {
	c := exec.Command(program, args...)
	c.Env = e.env
	return c
}

// ends waits for the end of the process and returns its code.
func (e *engine) ends() int {
	e.t.Helper()
	select {
	case <-e.done:
	case <-time.After(time.Minute):
		e.process.Process.Kill()
		e.t.Error("the engine does not end")
		<-e.done
	}
	return e.process.ProcessState.ExitCode()
}

func (e *engine) kill() {
	e.t.Helper()
	e.process.Process.Kill()
	select {
	case <-e.done:
	case <-time.After(time.Minute): // it waits for itself, see section 13 of docs/design/volumes.md
		e.t.Fatal("an engine that was killed does not end")
	}
}

// presses sends Ctrl+Break to the engine, as Ctrl+C in its window does.
func (e *engine) presses() {
	e.t.Helper()
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(e.process.Process.Pid)); err != nil {
		e.t.Fatal(err)
	}
}

// finish ends the engine and checks what has to be true after every test.
func (e *engine) finish() {
	select {
	case <-e.done:
	default:
		e.run("engine", "stop")
		if code := e.ends(); code != 0 {
			e.t.Errorf("the engine ended with code %d", code)
		}
	}
	log := readFile(e.t, e.log)
	if strings.Contains(log, "has asked its own drive") {
		e.t.Error("the engine has asked its own drive")
	}
	if strings.Contains(log, testssh.Password) {
		e.t.Error("the password is in the log")
	}
	if e.t.Failed() {
		e.t.Logf("the log of the engine:\n%s", log)
	}
}

// run runs a command without a terminal, as a script does.
func (e *engine) run(args ...string) (said string, code int) {
	e.t.Helper()
	return e.typed("", args...)
}

// typed is run for a command that reads something.
func (e *engine) typed(input string, args ...string) (said string, code int) {
	e.t.Helper()
	c := e.command(args...)
	c.Stdin = strings.NewReader(input)
	out, err := c.CombinedOutput()
	if err != nil && c.ProcessState == nil {
		e.t.Fatal(err)
	}
	return string(out), c.ProcessState.ExitCode()
}

// must is run for a command that has to work.
func (e *engine) must(args ...string) string {
	e.t.Helper()
	said, code := e.run(args...)
	if code != 0 {
		e.t.Fatalf("%q ended with code %d: %s", args, code, said)
	}
	return said
}

// fails is run for a command that has to say no, with these words.
func (e *engine) fails(words []string, args ...string) {
	e.t.Helper()
	said, code := e.run(args...)
	if code == 0 {
		e.t.Errorf("%q works: %s", args, said)
	}
	wantTexts(e.t, strings.Join(args, " "), said, words...)
}

func (e *engine) do(method, path string, body, answer any) error {
	data, err := e.Raw(e.t.Context(), method, path, body)
	if err != nil || answer == nil {
		return err
	}
	return json.Unmarshal(data, answer)
}

// add makes a connection to a server. Its key is trusted.
func (e *engine) add(options map[string]string) string {
	e.t.Helper()
	id := e.create(wire.NewConnection{Type: "sftp", Label: "server", Options: options})
	_, err := e.list(id, "")
	about, ok := errors.AsType[*wire.Error](err)
	if !ok || about.Code != wire.CodeTrustRequired {
		e.t.Fatalf("the server says %v", err)
	}
	if err := e.do(http.MethodPost, "/v1/trust/"+about.Details.Challenge.ID, wire.TrustDecision{Decision: wire.DecisionAccept}, nil); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *engine) create(n wire.NewConnection) string {
	e.t.Helper()
	var c wire.Connection
	if err := e.do(http.MethodPost, "/v1/connections", n, &c); err != nil {
		e.t.Fatalf("making a connection of the type %s: %v", n.Type, err)
	}
	return c.ID
}

func (e *engine) list(id, path string) (wire.Listing, error) {
	var l wire.Listing
	err := e.do(http.MethodGet, "/v1/connections/"+id+"/files?path="+url.QueryEscape(path), nil, &l)
	return l, err
}

// names are those of a folder of this computer in the list of the engine, with a slash behind each folder.
func (e *engine) names(path string) (all []string) {
	e.t.Helper()
	l, err := e.list(wire.LocalID, path)
	if err != nil || !l.Complete {
		e.t.Errorf("the list of %s: %v, whole: %t", path, err, l.Complete)
	}
	for _, entry := range l.Entries {
		if entry.Kind == wire.Folder {
			entry.Name += "/"
		}
		all = append(all, entry.Name)
	}
	slices.Sort(all)
	return all
}

func (e *engine) volumes() (all []wire.Volume) {
	e.t.Helper()
	if err := e.do(http.MethodGet, "/v1/volumes", nil, &all); err != nil {
		e.t.Fatal(err)
	}
	return all
}

// mounted shows a connection as a drive and returns the volume.
func (e *engine) mounted(connection string, args ...string) wire.Volume {
	e.t.Helper()
	before := e.volumes()
	e.must(append([]string{"mount", connection}, args...)...)
	for _, v := range e.volumes() {
		if !slices.ContainsFunc(before, func(old wire.Volume) bool { return old.ID == v.ID }) {
			return v
		}
	}
	e.t.Fatal("there is no new volume")
	return wire.Volume{}
}

// until waits until a volume has a state, which has to come by itself.
func (e *engine) until(v wire.Volume, state wire.VolumeState) wire.Volume {
	e.t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(10 * time.Millisecond) {
		if err := e.do(http.MethodGet, "/v1/volumes/"+v.ID, nil, &v); err != nil {
			e.t.Fatal(err)
		}
		if v.State == state {
			return v
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("the volume is never %s: %+v, %+v", state, v, v.Reason)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	return string(data)
}

func wantTexts(t *testing.T, what, got string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(got, text) {
			t.Errorf("%s: %q is missing in\n%s", what, text, got)
		}
	}
}

// tree is everything below a folder by its path from there: the content of each file, and "" for each folder, whose path ends with /.
type tree map[string]string

func readTree(t *testing.T, folder string) tree {
	t.Helper()
	all := tree{}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == folder {
			return err
		}
		name, _ := filepath.Rel(folder, path)
		if name = filepath.ToSlash(name); d.IsDir() {
			all[name+"/"] = ""
			return nil
		}
		text, err := os.ReadFile(path)
		all[name] = string(text)
		return err
	})
	if err != nil {
		t.Errorf("reading %s: %v", folder, err)
	}
	return all
}

func wantTree(t *testing.T, what string, got, want tree) {
	t.Helper()
	var wrong []string
	for name, text := range want {
		if is, isThere := got[name]; !isThere {
			wrong = append(wrong, fmt.Sprintf("%q is missing", name))
		} else if is != text {
			wrong = append(wrong, fmt.Sprintf("%q has %d bytes, and not the %d of the server, or others", name, len(is), len(text)))
		}
	}
	for name := range got {
		if _, isWanted := want[name]; !isWanted {
			wrong = append(wrong, fmt.Sprintf("%q is too much", name))
		}
	}
	if slices.Sort(wrong); len(wrong) > 0 {
		t.Errorf("%s: %d things are wrong, such as %s", what, len(wrong), strings.Join(wrong[:min(8, len(wrong))], "; "))
	}
}

// filled puts files into a server and returns them as a tree.
func filled(server *testssh.Server, files map[string]string) tree {
	all := tree{}
	for name, text := range files {
		parts := strings.Split(name, "/")
		for i := 1; i < len(parts); i++ {
			if folder := strings.Join(parts[:i], "/"); all[folder+"/"] == "" {
				if _, isThere := all[folder+"/"]; !isThere {
					server.Mkdir("/" + folder)
					all[folder+"/"] = ""
				}
			}
		}
		server.WriteFile("/"+name, text)
		all[name] = text
	}
	return all
}

// says runs a program of Windows to its end, and returns what it prints and its code. Nothing may hang there.
func says(t *testing.T, name string, args ...string) (said string, code int) {
	t.Helper()
	c := exec.Command(name, args...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	c.WaitDelay = 5 * time.Second
	begin := time.Now()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		c.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(4 * time.Minute):
		t.Errorf("%s %q does not end", name, args)
		c.Process.Kill()
		<-ended
	}
	t.Logf("%s %q: %d after %v", name, args, c.ProcessState.ExitCode(), time.Since(begin).Round(time.Millisecond))
	return out.String(), c.ProcessState.ExitCode()
}

// mirrored is a copy of a drive that robocopy keeps the same. What the drive does not have is deleted in the copy.
type mirrored struct {
	t      *testing.T
	from   string
	copy   string
	want   tree
	failed int // how many of the runs have ended with an error
}

// again mirrors the drive once more. Whatever has happened to the drive, the copy still has everything. A run that says that all is well has seen
// everything.
func (m *mirrored) again(when string) (code int) {
	m.t.Helper()
	said, code := says(m.t, "robocopy", m.from, m.copy, "/MIR", "/R:0", "/W:0", "/NP", "/NJH", "/NDL", "/NFL")
	if n := len(m.names()); n != len(m.want) {
		m.t.Errorf("%s: the copy has %d things in place of %d after robocopy has ended with %d: %s", when, n, len(m.want), code, said)
	}
	if code >= 8 {
		m.failed++
	}
	return code
}

func (m *mirrored) names() (all []string) {
	filepath.WalkDir(m.copy, func(path string, _ fs.DirEntry, err error) error {
		if err == nil && path != m.copy {
			all = append(all, path)
		}
		return err
	})
	return all
}

// careless is a program that takes everything away that a list does not have, and only prints errors.
const careless = `
import os, sys
source, copy = sys.argv[1:]
errors, seen = [], set()
for folder, _, files in os.walk(source, onerror=lambda e: errors.append(str(e))):
    seen.update(os.path.relpath(os.path.join(folder, f), source) for f in files)
gone = [f for folder, _, files in os.walk(copy) for f in files if os.path.relpath(os.path.join(folder, f), copy) not in seen]
print(len(seen), 'seen,', len(gone), 'would go, errors:', errors[:5])
sys.exit(1 if gone and not errors else 0)
`

// hears runs the careless program. It may miss something only if it has heard of an error.
func (m *mirrored) hears(when string) string {
	m.t.Helper()
	script := filepath.Join(m.t.TempDir(), "careless.py")
	if err := os.WriteFile(script, []byte(careless), 0o600); err != nil {
		m.t.Fatal(err)
	}
	said, code := says(m.t, "python", script, m.from, m.copy)
	if code != 0 {
		m.t.Errorf("%s: a careless program takes files for deleted and hears no error: %s", when, said)
	}
	return said
}

// cable is the network between the engine and a server. It can be cut, and it can be slow.
type cable struct {
	net.Listener
	mu     sync.Mutex
	isCut  bool
	delay  time.Duration // of each answer
	joined map[net.Conn]bool
}

func newCable(t *testing.T, server *testssh.Server) (c *cable, options map[string]string) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c = &cable{Listener: listener, joined: map[net.Conn]bool{}}
	t.Cleanup(func() { listener.Close(); c.cut(true) })
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			go c.join(in, server.Addr())
		}
	}()
	options = server.Options()
	options["host"], options["port"], _ = net.SplitHostPort(listener.Addr().String())
	return c, options
}

func (c *cable) join(in net.Conn, to string) {
	defer in.Close()
	c.mu.Lock()
	isCut := c.isCut
	c.joined[in] = true
	c.mu.Unlock()
	if isCut {
		return
	}
	out, err := net.Dial("tcp4", to)
	if err != nil {
		return
	}
	defer out.Close()
	go func() {
		io.Copy(out, in)
		out.Close()
	}()
	part := make([]byte, 64<<10)
	for {
		n, err := out.Read(part)
		if err != nil {
			return
		}
		c.mu.Lock()
		delay := c.delay
		c.mu.Unlock()
		time.Sleep(delay)
		if _, err := in.Write(part[:n]); err != nil {
			return
		}
	}
}

func (c *cable) cut(isCut bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isCut = isCut; isCut {
		for conn := range c.joined {
			conn.Close()
		}
		clear(c.joined)
	}
}

func (c *cable) slow(delay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.delay = delay
}
