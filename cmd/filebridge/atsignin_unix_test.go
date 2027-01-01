//go:build unix

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests have a home folder of their own and no way to the systemd of the user. The real ones are in internal/autostart.

// background is a folder for --home in which engines run that no test holds.
type background struct {
	*testing.T
	folder, user string
}

func newBackground(t *testing.T) *background {
	b := &background{t, filepath.Join(t.TempDir(), "with space"), t.TempDir()}
	initStore(t, b.folder)
	t.Cleanup(func() { b.run("engine", "stop") })
	return b
}

func (b *background) start(args ...string) *process {
	b.Helper()
	b.Setenv("FILEBRIDGE_TEST_HOME_OF_USER", b.user)
	return startProcess(b.T, b.folder, args...)
}

func (b *background) run(args ...string) (string, int) {
	b.Helper()
	p := b.start(args...)
	select {
	case <-p.done:
	case <-time.After(60 * time.Second):
		b.Fatalf("%v does not end:\n%s", args, p.out.String())
	}
	return p.out.String(), p.ProcessState.ExitCode()
}

func (b *background) must(want int, args ...string) string {
	b.Helper()
	out, code := b.run(args...)
	if code != want {
		b.Fatalf("%v: code %d, want %d:\n%s", args, code, want, out)
	}
	return out
}

func (b *background) dirs() home.Dirs {
	b.Helper()
	dirs, err := home.Resolve(b.folder)
	if err != nil {
		b.Fatal(err)
	}
	return dirs
}

func (b *background) pid() int {
	b.Helper()
	f, err := b.dirs().ReadRuntime()
	if err != nil {
		b.Fatal(err)
	}
	return f.PID
}

func TestEngineStart(t *testing.T) {
	b := newBackground(t)
	out := b.must(exitOK, "engine", "start")
	pid := strconv.Itoa(b.pid())
	contains(t, "start", out, "The engine runs in the background (process "+pid+"). Stop it with: filebridge engine stop\n", "Open the screens with: filebridge ui\n", "NOTICE: The key of the store is in the file")
	// It has no terminal, and does not hold the folder in which the command was called.
	if group, err := syscall.Getpgid(b.pid()); err != nil || group != b.pid() {
		t.Errorf("its group is %d, %v", group, err)
	}
	if runtime.GOOS == "linux" {
		if in, err := os.Readlink("/proc/" + pid + "/cwd"); err != nil || in != filepath.Join(b.folder, "state") {
			t.Errorf("it is in the folder %s, %v", in, err)
		}
	}
	contains(t, "start again", b.must(exitOK, "engine", "start"), "The engine runs already (process "+pid+")")
	var e wire.Engine
	if err := json.Unmarshal([]byte(b.must(exitOK, "engine", "start", "--json")), &e); err != nil || strconv.Itoa(e.PID) != pid {
		t.Errorf("--json: %v, %+v", err, e)
	}
	b.must(exitOK, "engine", "stop")
	path := filepath.Join(b.folder, "state", "engine.log")
	if runtime.GOOS == "darwin" {
		path = filepath.Join(b.user, "Library", "Logs", "filebridge-*.log")
	}
	logs, _ := filepath.Glob(path)
	if len(logs) != 1 {
		t.Fatalf("there is no log at %s", path)
	}
	log, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	contains(t, "the log", string(log), "engine started", "engine is stopping")
	if left := autostart.ReadAttempts(b.dirs().State); len(left.Begun) != 0 || left.Problem != "" {
		t.Errorf("after a good end, there is %+v", left)
	}
}

// Whoever starts an engine learns why it does not come, and so does whoever looks later.
func TestEngineThatCannotStart(t *testing.T) {
	b := newBackground(t)
	data := filepath.Join(b.folder, "state", "state.db")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	out := b.must(exitError, "engine", "start")
	contains(t, "start", out, "filebridge: the engine did not start: cannot open "+data)
	contains(t, "status", b.must(exitError, "status"), "no engine is running", "The last start in the background has failed: cannot open "+data, "engine start\n")
	if err := os.Remove(data); err != nil {
		t.Fatal(err)
	}
	b.must(exitOK, "engine", "start")
	b.must(exitOK, "engine", "stop")
	contains(t, "status", b.must(exitError, "status"), "no engine is running", "!has failed")
}

// launchd starts an engine again whenever it ends with an error, so it has to end this by itself. An engine that runs already is no error for it.
func TestUnattendedEngine(t *testing.T) {
	b := newBackground(t)
	log := filepath.Join(b.folder, "state", "engine.log")
	if err := os.WriteFile(log, make([]byte, 1<<20+1), 0o600); err != nil { // of all the engines before
		t.Fatal(err)
	}
	first := b.start("engine", "run", "--unattended")
	first.connect(t, b.folder)
	if info, err := os.Stat(log); runtime.GOOS != "darwin" && (err != nil || info.Size() != 0) { // where it is in another folder
		t.Errorf("the log grows without an end: %v", err)
	}
	contains(t, "a second one", b.must(exitOK, "engine", "run", "--unattended"), "another engine is already running", "!not started again")
	if why := autostart.ReadAttempts(b.dirs().State).Problem; why != "" {
		t.Errorf("the first one runs, and this is written down as a problem: %s", why)
	}
	for i := range 4 { // it has worked, and is killed all the same
		first.Process.Kill()
		<-first.done
		first = b.start("engine", "run", "--unattended")
		if i < 3 {
			first.connect(t, b.folder)
		}
	}
	first.waitForExit(t, exitOK)
	contains(t, "the last one", first.out.String(), "has ended five times within a few minutes", "engine start")
	contains(t, "status", b.must(exitError, "status"), "The last start in the background has failed: it has ended five times")
	next := b.start("engine", "run", "--unattended") // the next sign-in
	next.connect(t, b.folder)
	next.Process.Signal(syscall.SIGTERM)
	next.waitForExit(t, exitOK)
}

// An engine that cannot even write down its starts, such as on a full disk, asks for no other try: launchd would go on without an end.
func TestUnattendedEngineThatCannotCount(t *testing.T) {
	b := newBackground(t)
	for _, name := range []string{"state.db", "starts.json.tmp"} {
		if err := os.MkdirAll(filepath.Join(b.folder, "state", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	contains(t, "it", b.must(exitOK, "engine", "run", "--unattended"), "Cannot write down how the start went", "filebridge: cannot open ")
}

// The disk with the home folder comes after the sign-in. Without it, a new engine would begin with nothing, and the disk would hide that one later.
func TestHomeThatComesLater(t *testing.T) {
	b := newBackground(t)
	contains(t, "on", b.must(exitOK, "engine", "at-sign-in", "on"), "The engine starts when you sign in.\n", "This is written in: "+b.user, "engine start\n")
	away := b.folder + " away"
	if err := os.Rename(b.folder, away); err != nil {
		t.Fatal(err)
	}
	engine := b.start("engine", "run", "--unattended")
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(engine.out.String(), "is not there. The engine waits for it"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("it says %q", engine.out.String())
		}
	}
	missing := filepath.Join(b.folder, "config")
	contains(t, "status", b.must(exitOK, "engine", "at-sign-in"), "NOTICE: The folder "+missing+" is not there. At the sign-in, the engine waits for it.")
	contains(t, "start", b.must(exitError, "engine", "start"), "the folder "+missing+" is not there, although", "engine run\n")
	contains(t, "on again", b.must(exitOK, "engine", "at-sign-in", "on"), "NOTICE: The folder "+missing+" is not there.") // such as after the program was moved
	if _, err := os.Stat(b.folder); !os.IsNotExist(err) {
		t.Errorf("somebody has made it: %v", err)
	}
	if err := os.Rename(away, b.folder); err != nil {
		t.Fatal(err)
	}
	engine.connect(t, b.folder)
	b.must(exitOK, "engine", "stop")
	engine.waitForExit(t, exitOK)
	contains(t, "off", b.must(exitOK, "engine", "at-sign-in", "off"), "The engine does not start when you sign in.\n")
}

// A desktop without systemd and Windows start "engine start" at the sign-in, and that has to wait for the disk too.
func TestHomeThatComesLaterWithoutSystemd(t *testing.T) {
	b := newBackground(t)
	away := b.folder + " away"
	if err := os.Rename(b.folder, away); err != nil {
		t.Fatal(err)
	}
	starter := b.start("engine", "start", "--unattended")
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(starter.out.String(), "is not there. The engine waits for it"); time.Sleep(10 * time.Millisecond) {
		select {
		case <-starter.done:
			t.Fatalf("it has ended and says %q", starter.out.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("it says %q", starter.out.String())
		}
	}
	if _, err := os.Stat(b.folder); !os.IsNotExist(err) {
		t.Errorf("somebody has made it: %v", err)
	}
	if err := os.Rename(away, b.folder); err != nil {
		t.Fatal(err)
	}
	starter.waitForExit(t, exitOK)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		out, code := b.run("status")
		if code == exitOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no engine: %s", out)
		}
	}
}

// The page does the same as the command, for the engine to which it belongs.
func TestAtSignInOverTheAPI(t *testing.T) {
	b := newBackground(t)
	engine := b.start("engine", "run")
	c := engine.connect(t, b.folder)
	ask := func(method string, body any) (s wire.AtSignIn) {
		t.Helper()
		data, err := c.Raw(t.Context(), method, "/v1/at-sign-in", body)
		if err == nil {
			err = json.Unmarshal(data, &s)
		}
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := ask(http.MethodGet, nil); s.On || s.File != "" || s.Notes == nil {
		t.Errorf("before: %+v", s)
	}
	s := ask(http.MethodPut, map[string]bool{"on": true})
	if !s.On || !strings.HasPrefix(s.File, b.user) || s.Problem != "" || s.Program != "" {
		t.Errorf("on: %+v", s)
	}
	var said wire.AtSignIn
	if err := json.Unmarshal([]byte(b.must(exitOK, "engine", "at-sign-in", "--json")), &said); err != nil || !said.On || said.File != s.File || said.Program != "" {
		t.Errorf("the command says %+v, %v", said, err)
	}
	text, err := os.ReadFile(s.File)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.File, append(text, "# mine\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Raw(t.Context(), http.MethodPut, "/v1/at-sign-in", map[string]bool{"on": false}); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), "somebody has changed "+s.File) {
		t.Errorf("a changed file: %v", err)
	}
	contains(t, "the command", b.must(exitError, "engine", "at-sign-in", "off"), "somebody has changed "+s.File)
	if now, err := os.ReadFile(s.File); err != nil || len(now) != len(text)+len("# mine\n") {
		t.Errorf("%v, it has %d bytes", err, len(now))
	}
	if err := os.Remove(s.File); err != nil {
		t.Fatal(err)
	}
	if s := ask(http.MethodPut, map[string]bool{"on": false}); s.On {
		t.Errorf("off: %+v", s)
	}
	for _, body := range []any{map[string]any{}, map[string]any{"on": nil}, map[string]any{"on": "yes"}} {
		if _, err := c.Raw(t.Context(), http.MethodPut, "/v1/at-sign-in", body); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%v: %v", body, err)
		}
	}
	engine.Process.Signal(syscall.SIGTERM)
	engine.waitForExit(t, exitOK)
	if runtime.GOOS == "darwin" {
		return
	}
	all, _ := filepath.Glob(filepath.Join(b.user, ".config", "systemd", "user", "*", "*"))
	if len(all) != 0 {
		t.Errorf("there is still %q", all)
	}
}
