package autostart

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// newPerson is the user of the tests, who is signed in at the screen of the CI. Nobody can sign him out without an end of the tests. So a sign-in is
// here what it is for launchd: it reads the folder with the agents of the user.
func newPerson(t *testing.T, isOdd bool) *person {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "fb-sign-in-test") // and not a temporary folder, of which filebridge would warn
	t.Cleanup(func() { os.RemoveAll(root) })
	p := &person{T: t, state: filepath.Join(home, "Library", "Application Support", "filebridge"), restarts: 10 * time.Second}
	if isOdd {
		folder := filepath.Join(root, `it's "50%" $HOME \ & <ü> 日本 --`)
		p.home, p.state, root = filepath.Join(folder, "ho me %h $x"), filepath.Join(folder, "ho me %h $x", "state"), folder
	} else if _, err := os.Stat(p.state); err == nil {
		t.Fatalf("%s is there, so this is the Mac of somebody", p.state)
	} else {
		t.Cleanup(func() { os.RemoveAll(p.state) })
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	p.program = build(t, root)
	p.command = func(line ...string) *exec.Cmd { return exec.Command(line[0], line[1:]...) }
	session := fmt.Sprintf("gui/%d", os.Getuid())
	agents := filepath.Join(home, "Library", "LaunchAgents")
	launchctl := func(args ...string) {
		out, err := exec.Command("launchctl", args...).CombinedOutput()
		t.Logf("launchctl %v: %v: %s", args, err, out)
	}
	engine := func() Engine { return Engine{Program: p.program, Home: p.home} }
	p.signOut = func() {
		launchctl("bootout", session+"/"+engine().label())
		for end := time.Now().Add(20 * time.Second); p.engine() != 0 && time.Now().Before(end); {
			time.Sleep(200 * time.Millisecond)
		}
	}
	p.signIn = func() {
		time.Sleep(time.Second)
		launchctl("bootstrap", session, agents)
		launchctl("print", session+"/"+engine().label())
	}
	t.Cleanup(p.signOut)
	return p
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
	if err := os.Rename(file, file+".kept"); err != nil {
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
	to := p.program + " moved"
	if err := os.Rename(p.program, to); err != nil {
		p.Fatal(err)
	}
	return to
}

func kill(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}
