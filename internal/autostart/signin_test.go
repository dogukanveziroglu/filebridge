//go:build linux || darwin || windows

package autostart

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests ask the real system. They switch the start of filebridge on and off for the user who runs them, or for one that they make, so they
// run only where nobody minds: on the computers of the CI.
const signInVariable = "FILEBRIDGE_TEST_SIGN_IN"

// person is a user of this computer with the program. Each system has its own signIn and signOut, see newPerson.
type person struct {
	*testing.T
	program  string
	home     string // for --home, or ""
	state    string // the state folder
	command  func(line ...string) *exec.Cmd
	signIn   func()
	signOut  func() // ends what the session has, as far as the system does that
	asRoot   func(line ...string) string
	restarts time.Duration // after that time, the system starts an engine again that has crashed; 0 if it does not
}

// build returns the path of the program, in a folder that every user can read.
func build(t *testing.T, folder string) string {
	t.Helper()
	if os.Getenv(signInVariable) == "" {
		t.Skip("this changes what starts when you sign in to this computer. If nobody minds, set " + signInVariable + "=1")
	}
	program := filepath.Join(folder, "filebridge")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	c := exec.Command("go", "build", "-o", program, "../../cmd/filebridge")
	c.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return program
}

// run runs a command of filebridge, and returns what it says and its exit code.
func (p *person) run(args ...string) (string, int) {
	p.Helper()
	out, code := p.quietly(args...)
	p.Logf("%s\n%s", strings.Join(args, " "), out)
	return out, code
}

func (p *person) quietly(args ...string) (string, int) {
	p.Helper()
	line := []string{p.program}
	if p.home != "" {
		line = append(line, "--home", p.home)
	}
	c := p.command(append(line, args...)...)
	out, err := c.CombinedOutput()
	if _, hasEnded := errors.AsType[*exec.ExitError](err); err != nil && !hasEnded {
		p.Fatalf("%v: %v", args, err)
	}
	return string(out), c.ProcessState.ExitCode()
}

func (p *person) must(want int, args ...string) string {
	p.Helper()
	out, code := p.run(args...)
	if code != want {
		p.Fatalf("%v: code %d, want %d:\n%s", args, code, want, out)
	}
	return out
}

// engine returns the process of the engine, or 0.
func (p *person) engine() int {
	out, code := p.quietly("status")
	if code != 0 {
		return 0
	}
	_, after, _ := strings.Cut(out, "process ")
	pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(after, "\n", 2)[0]))
	if err != nil {
		p.Fatalf("status says %q", out)
	}
	return pid
}

func (p *person) comes(when string, within time.Duration) int {
	p.Helper()
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		if pid := p.engine(); pid != 0 {
			return pid
		}
	}
	out, _ := p.quietly("engine", "at-sign-in")
	p.Fatalf("%s: no engine runs:\n%s\n%s", when, out, p.attempts()+p.journal())
	return 0
}

// staysAway fails if an engine comes within that time.
func (p *person) staysAway(when string, within time.Duration) {
	p.Helper()
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(time.Second) {
		if pid := p.engine(); pid != 0 {
			p.Fatalf("%s: an engine runs, process %d", when, pid)
		}
	}
}

// Rows M136 and L17 of docs/coverage.md.
func TestRealSignIn(t *testing.T) {
	p := newPerson(t, false)
	if runtime.GOOS != "windows" { // where the vault asks nobody, and is a part of what has to work
		p.must(0, "init", "--key-file", filepath.Join(filepath.Dir(p.state), "sign-in-test.key"))
	}
	has(t, "before", p.must(0, "engine", "at-sign-in"), "does not start when you sign in")
	for range 2 {
		has(t, "on", p.must(0, "engine", "at-sign-in", "on"), "The engine starts when you sign in.")
	}
	p.staysAway("switched on", 2*time.Second)
	p.signOut()
	p.signIn()
	first := p.comes("after the sign-in", 30*time.Second)
	has(t, "start", p.must(0, "engine", "start"), "runs already (process "+strconv.Itoa(first))

	p.must(0, "engine", "stop")
	p.staysAway("stopped by hand", 15*time.Second) // launchd waits for ten
	p.signOut()
	p.signIn()
	second := p.comes("after the next sign-in", 30*time.Second)
	kill(t, second)
	if p.restarts > 0 {
		p.comes("killed", 30*time.Second)
	} else {
		p.staysAway("killed", 5*time.Second)
		p.must(0, "engine", "start")
	}
	p.signOut()

	t.Run("an engine that cannot start", func(t *testing.T) {
		q := *p
		q.T = t
		data := filepath.Join(p.state, "state.db")
		q.breakIt(data)
		q.signIn()
		var said string
		for end := time.Now().Add(100 * time.Second); time.Now().Before(end) && !strings.Contains(said, "in the background has failed"); time.Sleep(time.Second) {
			said = q.must(0, "engine", "at-sign-in")
		}
		has(t, "status", said, "NOTICE: The last start in the background has failed: ", "state.db")
		if q.restarts > 0 {
			time.Sleep((maxAttempts + 2) * q.restarts)
			before := q.attempts() // each start is written down there
			time.Sleep(2 * q.restarts)
			if now := q.attempts(); now != before {
				t.Errorf("it goes on:\n%s\n%s", before, now)
			}
		}
		out := q.must(1, "engine", "start")
		has(t, "start", out, "the engine did not start: ", "state.db")
		q.signOut()
		q.repairIt(data)
	})

	p.must(0, "engine", "start")
	p.must(0, "engine", "stop")
	for range 2 {
		has(t, "off", p.must(0, "engine", "at-sign-in", "off"), "The engine does not start when you sign in.")
	}
	p.signOut()
	p.signIn()
	p.staysAway("switched off", 5*time.Second)
	has(t, "start without the entry", p.must(0, "engine", "start"), "runs in the background")
	p.must(0, "engine", "stop")
}

// The path of the program and that of the home folder have everything that has a meaning for a shell, systemd, launchd or Windows.
func TestRealSignInWithOddPaths(t *testing.T) {
	p := newPerson(t, true)
	p.must(0, "init", "--key-file", filepath.Join(filepath.Dir(p.home), "sign-in-test.key"))
	p.must(0, "engine", "start")
	p.must(0, "engine", "stop")
	has(t, "on", p.must(0, "engine", "at-sign-in", "on"), "The engine starts when you sign in.", "!another program", "!not there")
	p.signOut()
	p.signIn()
	p.comes("after the sign-in", 30*time.Second)
	p.must(0, "engine", "stop")
	p.must(0, "engine", "start")
	p.must(0, "engine", "stop")

	// Somebody moves the program away. That is no reason for windows, or for an end of other things.
	old := p.program
	p.program = p.moved()
	p.signOut()
	p.signIn()
	p.staysAway("moved", 3*time.Second)
	has(t, "moved", p.must(0, "engine", "at-sign-in"), "NOTICE: The program that it starts is not there any more: "+old)
	has(t, "on again", p.must(0, "engine", "at-sign-in", "on"), "Before, that was another program: "+old, "!not there")
	p.signOut()
	p.signIn()
	p.comes("switched on again", 30*time.Second)
	p.must(0, "engine", "stop")
	p.must(0, "engine", "at-sign-in", "off")

	// An engine fails. Somebody corrects that, and does not wait until the system tries it once more.
	data := filepath.Join(p.state, "state.db")
	p.breakIt(data)
	has(t, "start", p.must(1, "engine", "start"), "the engine did not start: ", "state.db")
	p.repairIt(data)
	has(t, "start again", p.must(0, "engine", "start"), "runs in the background")
	p.must(0, "engine", "stop")
}
