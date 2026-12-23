//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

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
	p.Env = append(os.Environ(), "FILEBRIDGE_TEST_MAIN=1", "FILEBRIDGE_HOME="+folder, "HOME="+t.TempDir(),
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent/bus") // keeps the vault of the user out
	p.Stdout, p.Stderr = &p.out, &p.out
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
	contains(t, "status", status.out.String(), "no engine is running", "filebridge engine run")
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
	command := "filebridge --home '" + folder + "' init --key-file PATH"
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
	args := []string{"connections", "add", "sftp", "--label", "NAS", "--json", "--secret", "pass"}
	for name, value := range server.Options() {
		if name != "pass" {
			args = append(args, "-o", name+"="+value)
		}
	}
	var added wire.Connection
	if r := command(testssh.Password+"\n", args...); r.code != exitOK || json.Unmarshal([]byte(r.out), &added) != nil {
		t.Fatalf("add: %+v", r)
	}

	r := command("", "ls", added.ID+":", "--json")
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
	r = command("", "ls", added.ID)
	if r.code != exitOK || !strings.HasSuffix(r.out, "  hello.txt\n") {
		t.Errorf("ls: %+v", r)
	}
	command("", "connections")
	command("", "engine", "stop")
	engine.waitForExit(t, exitOK)
	contains(t, "output and log", all.String()+engine.out.String(), "level=DEBUG", "!"+testssh.Password)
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
