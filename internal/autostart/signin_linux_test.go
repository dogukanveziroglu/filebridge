package autostart

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newPerson makes a new user of this computer, who signs in over SSH.
func newPerson(t *testing.T, isOdd bool) *person {
	built := build(t, t.TempDir())
	root := func(line ...string) string {
		t.Helper()
		out, err := exec.Command("sudo", append([]string{"-n"}, line...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", line, err, out)
		}
		return string(out)
	}
	name := "fb" + strconv.Itoa(os.Getpid())
	if isOdd {
		name += "odd"
	}
	root("sed", "-i", "/^XDG_/d", "/etc/environment") // the CI has the folders of its own user there, for everybody
	root("useradd", "--create-home", "--shell", "/bin/bash", name)
	home := "/home/" + name
	t.Cleanup(func() {
		exec.Command("sudo", "-n", "loginctl", "terminate-user", name).Run()
		for end := time.Now().Add(30 * time.Second); exec.Command("loginctl", "show-user", name).Run() == nil && time.Now().Before(end); {
			time.Sleep(200 * time.Millisecond) // the next user gets the same number
		}
		exec.Command("sudo", "-n", "userdel", "--remove", "--force", name).Run()
	})
	p := &person{T: t, program: "/usr/local/bin/" + name, state: home + "/.local/state/filebridge", restarts: 5 * time.Second}
	if isOdd {
		folder := home + `/it's "50%" $HOME \ & <ü> 日本`
		root("mkdir", folder)
		p.program, p.home, p.state = folder+"/file bridge", folder+"/ho me %h $x ${HOME} $$", folder+"/ho me %h $x ${HOME} $$/state"
	}
	root("install", "-m", "755", built, p.program)
	root("chown", "-R", name, home)

	key := filepath.Join(t.TempDir(), "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	root("install", "-d", "-m", "700", "-o", name, home+"/.ssh")
	root("install", "-m", "600", "-o", name, key+".pub", home+"/.ssh/authorized_keys")
	root("systemctl", "start", "ssh")
	ssh := func(line string) *exec.Cmd {
		return exec.Command("ssh", "-i", key, "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", name+"@127.0.0.1", line)
	}
	p.command = func(line ...string) *exec.Cmd { return ssh(shellLine(line)) }
	var session *exec.Cmd // as long as it runs, somebody is signed in. Every command is a short session of its own
	p.signIn = func() {
		session = ssh("cat") // it ends when nobody can write to it any more
		_, err := session.StdinPipe()
		if err == nil {
			err = session.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
	}
	p.signOut = func() {
		if session != nil {
			session.Process.Kill()
			session.Wait()
			session = nil
		}
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if !strings.Contains(root("loginctl", "list-users", "--no-legend"), name) {
				if left, err := exec.Command("pgrep", "-a", "-u", name).Output(); err == nil {
					t.Errorf("after the sign-out, there is still %s", left)
				}
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s is still signed in", name)
			}
		}
	}
	p.asRoot = func(line ...string) string { return root(line...) }
	p.signIn()
	return p
}

func (p *person) attempts() string {
	out, _ := exec.Command("sudo", "-n", "cat", filepath.Join(p.state, attemptsName)).Output()
	return string(out)
}

func (p *person) journal() string {
	out, _ := exec.Command("sudo", "-n", "journalctl", "--no-pager", "-n", "20", "-o", "cat", "_COMM=systemd", "+", "_COMM="+filepath.Base(p.program)).Output()
	return string(out)
}

func (p *person) breakIt(file string) { p.asRoot("mv", file, file+".kept"); p.asRoot("mkdir", file) }

func (p *person) repairIt(file string) { p.asRoot("rmdir", file); p.asRoot("mv", file+".kept", file) }

func (p *person) moved() string {
	to := p.program + " moved"
	p.asRoot("mv", p.program, to)
	return to
}

func kill(t *testing.T, pid int) {
	t.Helper()
	if out, err := exec.Command("sudo", "-n", "kill", "-9", fmt.Sprint(pid)).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
