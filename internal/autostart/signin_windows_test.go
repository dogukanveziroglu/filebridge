package autostart

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// newPerson is the user of the tests, who is signed in at the screen of the CI. A sign-in is here what it is for the key Run: the desktop starts
// the line that is in it.
func newPerson(t *testing.T, isOdd bool) *person {
	user, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(user, "fbt") // the line in the registry has room for 260 characters
	t.Cleanup(func() { os.RemoveAll(root) })
	p := &person{T: t, state: filepath.Join(os.Getenv("LOCALAPPDATA"), "filebridge")}
	folder := root
	if isOdd {
		folder = filepath.Join(root, `it's 50% %x $HOME & ü 日本`)
		p.home = filepath.Join(folder, "ho me %h $x")
		p.state = filepath.Join(p.home, "state")
	} else if _, err := os.Stat(p.state); err == nil {
		t.Fatalf("%s is there, so this is the computer of somebody", p.state)
	} else {
		t.Cleanup(func() { os.RemoveAll(p.state) })
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	p.program = build(t, folder)
	p.command = func(line ...string) *exec.Cmd { return exec.Command(line[0], line[1:]...) }
	p.signOut = func() {
		if pid := p.engine(); pid != 0 {
			kill(t, pid) // Windows ends the programs of a session without asking those that have no window
		}
	}
	p.signIn = func() {
		if line := runLine(t, Engine{Home: p.home}); line != "" {
			open(t, line)
		}
	}
	return p
}

// runLine returns what Windows starts for an engine, or "".
func runLine(t *testing.T, e Engine) string {
	t.Helper()
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	line, _, err := key.GetStringValue(e.name())
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		t.Fatal(err)
	}
	return line
}

// open starts a line as the desktop does. The program has no terminal and no input from this one.
func open(t *testing.T, line string) {
	t.Helper()
	words, err := windows.DecomposeCommandLine(line)
	if err != nil {
		t.Fatal(err)
	}
	err = windows.ShellExecute(0, nil, windows.StringToUTF16Ptr(words[0]), windows.StringToUTF16Ptr(windows.ComposeCommandLine(words[1:])), nil, windows.SW_SHOWNORMAL)
	if err != nil && exists(words[0]) {
		t.Fatalf("%s: %v", line, err)
	}
}

func (p *person) attempts() string {
	data, _ := os.ReadFile(filepath.Join(p.state, attemptsName))
	return string(data)
}

func (p *person) journal() string {
	log, _ := os.ReadFile(this().log(Engine{Home: p.home, State: p.state}))
	return string(log)
}

func (p *person) breakIt(file string) {
	err := os.Rename(file, file+".kept")
	for end := time.Now().Add(30 * time.Second); errors.Is(err, windows.ERROR_SHARING_VIOLATION) && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		err = os.Rename(file, file+".kept") // the engine that has just ended, or whoever looks for viruses, can have it for a moment
	}
	if err != nil {
		p.Fatal(err)
	}
	if err := os.Mkdir(file, 0o700); err != nil {
		p.Fatal(err)
	}
}

func (p *person) repairIt(file string) {
	if err := os.Remove(file); err != nil {
		p.Fatal(err)
	}
	if err := os.Rename(file+".kept", file); err != nil {
		p.Fatal(err)
	}
}

func (p *person) moved() string {
	to := filepath.Join(filepath.Dir(p.program), "moved.exe")
	if err := os.Rename(p.program, to); err != nil {
		p.Fatal(err)
	}
	return to
}

func kill(t *testing.T, pid int) {
	t.Helper()
	process, err := os.FindProcess(pid)
	if err == nil {
		err = process.Kill()
	}
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
}

// What Windows would read as a variable is refused, and nothing is written.
func TestVariableInAPath(t *testing.T) {
	t.Setenv("FB_TEST_VARIABLE", "x")
	e := Engine{Program: filepath.Join(t.TempDir(), "%FB_TEST_VARIABLE%", "filebridge.exe"), Home: `C:\fb-test-of-a-variable`}
	if err := errors.Join(os.Mkdir(filepath.Dir(e.Program), 0o755), os.WriteFile(e.Program, nil, 0o755)); err != nil {
		t.Fatal(err)
	}
	if err := On(t.Context(), e); err == nil || !strings.Contains(err.Error(), "has the name of a variable") {
		t.Errorf("got %v", err)
	}
	if s, err := Look(t.Context(), e); err != nil || s.On {
		t.Errorf("got %+v, %v", s, err)
	}
}

// Whoever has set a proxy for his whole session is not told to do that.
func TestVariablesOfTheSession(t *testing.T) {
	c := this()
	defer c.close()
	t.Setenv("FB_TEST_VARIABLE", "only of this terminal")
	for name, want := range map[string]bool{"ComSpec": true, "COMSPEC": true, "FB_TEST_VARIABLE": false} { // every Windows has the first one for all users
		if got := c.sessionHas(t.Context(), name); got != want {
			t.Errorf("%s: got %t", name, got)
		}
	}
}

// The line in the registry opens no window, and without conhost there would be one.
func TestRealSignInOpensNoWindow(t *testing.T) {
	p := newPerson(t, true)
	p.must(0, "init", "--key-file", filepath.Join(filepath.Dir(p.home), "sign-in-test.key"))
	p.must(0, "engine", "at-sign-in", "on")
	line := runLine(t, Engine{Home: p.home})
	t.Logf("%d characters: %s", len([]rune(line)), line)
	during := func(line string) (most int) {
		before := consoles()
		open(t, line)
		for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			most = max(most, consoles()-before)
		}
		return most
	}
	if n := during(line); n != 0 {
		t.Errorf("%d windows", n)
	}
	p.comes("with the line of the registry", 10*time.Second)
	p.must(0, "engine", "stop")
	if during(windows.ComposeCommandLine([]string{p.program, "--home", p.home, "engine", "run", Unattended})) == 0 {
		t.Error("there is no window without conhost either, so this test proves nothing")
	}
	p.run("engine", "stop")
	p.must(0, "engine", "at-sign-in", "off")
}

var (
	user32       = windows.NewLazySystemDLL("user32.dll")
	enumWindows  = user32.NewProc("EnumWindows")
	getClassName = user32.NewProc("GetClassNameW")
	isVisible    = user32.NewProc("IsWindowVisible")
)

var terminals int // that countTerminals has seen

var countTerminals = syscall.NewCallback(func(window, _ uintptr) uintptr { // Go has room for some thousand of them, and never frees one
	var name [256]uint16
	getClassName.Call(window, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	visible, _, _ := isVisible.Call(window)
	if class := windows.UTF16ToString(name[:]); visible != 0 && (class == "ConsoleWindowClass" || class == "CASCADIA_HOSTING_WINDOW_CLASS") {
		terminals++
	}
	return 1
})

// consoles returns how many windows of terminals are on the screen.
func consoles() int {
	terminals = 0
	enumWindows.Call(countTerminals, 0)
	return terminals
}
