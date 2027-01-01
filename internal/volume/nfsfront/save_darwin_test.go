package nfsfront

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// thinks starts a program that writes "whole" into a file and closes it when it is told to. closes returns what that has said.
func thinks(t *testing.T, path string) (closes func() string) {
	t.Helper()
	c := exec.Command("python3", "-c", `
import os, sys
f = os.open(sys.argv[1], os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
os.write(f, b"whole"); print("written", flush=True); sys.stdin.readline()
try: os.close(f); print("closed")
except OSError as e: print(e.strerror)`, path)
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c.Stderr = t.Output()
	testssh.EndWithTests(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	said := bufio.NewReader(out)
	if line, err := said.ReadString('\n'); line != "written\n" {
		t.Fatalf("the program says %q: %v", line, err)
	}
	return func() string {
		io.WriteString(in, "\n")
		line, _ := said.ReadString('\n')
		_ = c.Wait()
		return strings.TrimSpace(line)
	}
}

// The folder is unmounted with force while a program saves. macOS throws away what the client has not sent yet, and says that the close went well: the second half
// writes down whether that is still so. So the front gives the program time to close its file.
func TestMacSaveWhileAnUnmountComes(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	root := t.TempDir()
	to := overSFTP(t, testssh.Config{Dir: root})
	view := to.writes(t, "")
	at := macPlace(t, "NAS")
	atServer := func(name string) string {
		left := to.sent(t)
		text, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Logf("%s: %v, and in the list are %d", name, err, len(left))
		}
		return string(text)
	}

	m := mountOnMac(t, f, view, at)
	closes := thinks(t, filepath.Join(at, "by the front"))
	ended := make(chan error, 1)
	began := time.Now()
	go func() { ended <- m.Unmount(true) }()
	time.Sleep(500 * time.Millisecond)
	if said := closes(); said != "closed" {
		t.Errorf("the program says %q", said)
	}
	if err := <-ended; err != nil {
		t.Error(err)
	}
	t.Logf("the unmount took %v", time.Since(began))
	wantClosedSoon(t, "the end", m.Ended())
	if got := atServer("by the front"); got != "whole" {
		t.Errorf("the server has %q", got)
	}

	m = mountOnMac(t, f, view, at)
	closes = thinks(t, filepath.Join(at, "by others"))
	if err := unix.Unmount(at, unix.MNT_FORCE); err != nil {
		t.Fatal(err)
	}
	said := closes()
	wantClosedSoon(t, "the end", m.Ended())
	t.Logf("if others unmount it with force, the program says %q, and the server has %q", said, atServer("by others"))
}

// A program has a file open at a server that does not answer, somebody asks the system about that file, and the program starts another one in its place. The system says
// nothing at all about it then until the server answers. Programs save here all the same, and when the server is back, what they have saved goes soon. Before, an
// open waited for that server, and once two files stayed here for three minutes.
func TestMacSaveWhileAProgramHasNoAnswer(t *testing.T) { // alone, because others want to know who has their files open
	silentAt, silent, falls, answers := silentServer(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("the good one"), 0o600); err != nil {
		t.Fatal(err)
	}
	to := overSFTP(t, testssh.Config{Dir: root})
	at := macPlace(t, "NAS")
	m := mountOnMac(t, macFront(t), to.writes(t, ""), at)
	waits, tells := waitsIn(t, `exec 3<"$1/docs/a"; read x; exec sleep 1000`, silentAt)
	time.Sleep(time.Second)
	falls()
	go filesOfAll()
	time.Sleep(time.Second)
	tells()
	time.Sleep(time.Second)

	began := time.Now()
	says(t, at, `echo new >"$M/file"`)
	if took := time.Since(began); took > 8*time.Second {
		t.Errorf("a program has needed %v to save", took)
	}
	p := thesePrograms()
	for what, ask := range map[string]func(){
		"meets": p.meets, "hidden": func() { p.hidden() }, "whether it is there": func() { p.isThere(waits.Process.Pid) },
		"whether it writes": func() { p.writes(writer{waits.Process.Pid, 3}, 1) }, "its memory": func() { p.maps(waits.Process.Pid, 1) },
		"whether it has it open": func() { thisComputer().hasOpen(writer{waits.Process.Pid, 3}) },
	} {
		asked := time.Now()
		ask()
		if took := time.Since(asked); took > answersIn+2*time.Second {
			t.Errorf("%s has needed %v", what, took)
		}
	}
	time.Sleep(time.Until(began.Add(15 * time.Second)))
	answers()
	back := time.Now()
	if left := to.sent(t); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	if took := time.Since(back); took > looksMost+10*time.Second {
		t.Errorf("the server is back, and the file has waited for %v more", took)
	}
	if text, err := os.ReadFile(filepath.Join(root, "file")); err != nil || string(text) != "new\n" {
		t.Errorf("the server has %q: %v", text, err)
	}
	if err := errors.Join(m.Unmount(true), silent.Unmount(true)); err != nil {
		t.Error(err)
	}
}

// filesOfAll asks about each file that a program of this user has open.
func filesOfAll() {
	for _, pid := range ofThisUser() {
		go func() {
			files, _ := filesOf(pid)
			for _, fd := range files {
				about(pid, fd, make([]byte, fileSize))
			}
		}()
	}
}

// The disk of this Mac is full. The client tells an error once: to the first of a "full sync", an fsync and a close. vim asks for a full sync, and if that fails,
// for an fsync, so it says that all is well. Whatever programs say, the good version stays at the server, and the list has the new one with the reason. The first
// part writes down what programs hear.
func TestMacErrorIsToldOnce(t *testing.T) {
	f := macFront(t)
	root := t.TempDir()
	for _, name := range []string{"by python", "by vim"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("the good one\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	to := overSFTP(t, testssh.Config{Dir: root})
	view := to.writes(t, "")
	var isFull atomic.Bool // or only what is written now has no room
	refuses(t, func(what, content string) error {
		if what == "write" && strings.Contains(content, "too much") || what == "room" && isFull.Load() {
			return volume.ErrFull
		}
		return nil
	})
	at := macPlace(t, "NAS")
	m := mountOnMac(t, f, view, at)
	says(t, at, `python3 -c '
import fcntl, os, sys
f = os.open(sys.argv[1], os.O_WRONLY)
os.write(f, b"too much")
for what, do in {"a full sync": lambda: fcntl.fcntl(f, 51), "an fsync": lambda: os.fsync(f), "a close": lambda: os.close(f)}.items():
    try: do(); print(what, "is fine")
    except OSError as e: print(what, "says", e.strerror)' "$M/by python"`)
	says(t, at, `cd "$M" && vim -u NONE -N -n -es -c '1s/$/ too much/' -c wq "by vim" </dev/null; echo "vim ends with $?"`)
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "by tar"), []byte("too much"), 0o600); err != nil {
		t.Fatal(err)
	}
	says(t, at, `tar -C "$1" -cf - "by tar" | tar -C "$M" -xf -; echo "tar ends with $?"; cp "$1/by tar" "$M/by cp"; echo "cp ends with $?"`, source)
	// mv from another disk only says that it could not set the time, and deletes its original. So on a full disk nobody can begin with a new file.
	moves := `echo "too much" >"$1/by mv"; mv "$1/by mv" "$M/by mv"; echo "mv ends with $?"; ls "$1"`
	says(t, at, moves, source)
	isFull.Store(true)
	says(t, at, moves, source)
	if _, err := os.Stat(filepath.Join(source, "by mv")); err != nil {
		t.Errorf("mv has deleted the original: %v", err)
	}
	left := to.sent(t)
	for _, c := range left {
		t.Logf("in the list is %s, %s: %v", c.At.Path, c.State, c.Error)
	}
	if len(left) != 5 {
		t.Errorf("in the list are %+v", left)
	}
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
	for name, text := range filesIn(t, root) {
		if text != "the good one\n" {
			t.Errorf("the server has %q in %s", text, name)
		}
	}
}

// A program is killed while it waits: once because its file is just being emptied, and once in a rename. The client lets go of the call, and the front does the step all
// the same, a moment later: when it still believes that the client waits, or when that was told to ask again. The file must not be empty then, nor full of zeros,
// because the client gives it the old size again. And the same rename means the next file.
func TestMacProgramIsKilledWhileItWaits(t *testing.T) {
	t.Parallel()
	for name, wait := range map[string]time.Duration{"soon": time.Second, "late": patience} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := macFront(t)
			root := t.TempDir()
			for name, text := range map[string]string{"file": "the good one\n", "letter": "old\n", "new": "first\n"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			to := overSFTP(t, testssh.Config{Dir: root})
			goesOn := map[string]chan struct{}{"cut": make(chan struct{}), "rename": make(chan struct{})}
			waits := func(what string) {
				if goesOn[what] != nil {
					<-goesOn[what]
				}
			}
			view := &gated{Writable: to.writes(t, ""), after: waits, before: func(what string) error {
				if what == "rename" {
					waits(what)
				}
				return nil
			}}
			at := macPlace(t, "NAS")
			m := mountOnMac(t, f, view, at)
			atServer := func(name string) string {
				text, _ := os.ReadFile(filepath.Join(root, name))
				return string(text)
			}
			killed := func(name string, args ...string) {
				t.Helper()
				c := exec.Command(name, args...)
				testssh.EndWithTests(c)
				if err := c.Start(); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Second)
				began := time.Now()
				_ = c.Process.Kill()
				err := c.Wait()
				t.Logf("%s has ended %v after the kill: %v", name, time.Since(began), err)
			}

			killed("python3", "-c", "import os, sys; os.open(sys.argv[1], os.O_WRONLY | os.O_TRUNC)", filepath.Join(at, "file"))
			killed("mv", filepath.Join(at, "new"), filepath.Join(at, "letter"))
			time.Sleep(wait)
			close(goesOn["cut"])
			close(goesOn["rename"])
			if got := says(t, at, `cd "$M"; while [ -e new ]; do sleep 1; done; cat letter; echo second >new && mv new letter; echo "code $?"`); got != "first\ncode 0\n" {
				t.Errorf("the next rename says %q", got)
			}
			left := to.sent(t)
			if got := atServer("letter"); got != "second\n" {
				t.Errorf("the server has %q, and in the list are %+v", got, left)
			}
			if got := atServer("file"); got != "the good one\n" {
				t.Errorf("nobody has written into the file, and the server has %q", got)
			}
			if got := says(t, at, `cd "$M"; cat file; echo new >file; cat file`); got != "the good one\nnew\n" {
				t.Errorf("after that, a program sees %q", got)
			}
			if err := m.Unmount(true); err != nil {
				t.Error(err)
			}
			if to.sent(t); atServer("file") != "new\n" {
				t.Errorf("at the end, the server has %q", filesIn(t, root))
			}
		})
	}
}

// A program is killed while it has a file open. The kernel does not know its files any more before it closes them, and tells how it has ended after that. The front goes
// by both: a program that is there and has nothing open has closed its files itself.
func TestMacKilledProgramHasGoneBeforeItsFiles(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("the good one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	to := overSFTP(t, testssh.Config{Dir: root})
	came, goesOn := make(chan struct{}), make(chan struct{})
	view := &gated{Writable: to.writes(t, ""), before: func(what string) error {
		if what == "write" { // for the first part that the client sends, which it does when the kernel closes the file
			close(came)
			<-goesOn
		}
		return nil
	}}
	at := macPlace(t, "NAS")
	m := mountOnMac(t, f, view, at)
	c := exec.Command("python3", "-c", "import os, sys, time; f = os.open(sys.argv[1], os.O_RDWR); os.write(f, b'THE'); print('written', flush=True); time.sleep(1000)", filepath.Join(at, "file"))
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	testssh.EndWithTests(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "written\n" {
		t.Fatalf("the program says %q: %v", line, err)
	}
	all := thesePrograms()
	pid := c.Process.Pid
	all.meets()
	told := make(chan bool, 1)
	defer all.hears(func(who int, isKilled bool) {
		if who == pid {
			told <- isKilled
		}
	})()
	if !all.isThere(pid) {
		t.Error("the program is not there from the start")
	}
	if !all.isThere(1) { // launchd, which is one of root: a program can become one, and has not ended by that
		t.Error("a program of root is not there")
	}
	_ = c.Process.Kill()
	select {
	case <-came:
	case <-time.After(4 * time.Second): // or the client sends it by itself
		t.Fatal("the kernel does not close the file")
	}
	if all.isThere(pid) {
		t.Error("the kernel closes the files of a program that is still there")
	}
	select {
	case <-told:
		t.Error("the end is told before the file is closed")
	case <-time.After(time.Second):
	}
	close(goesOn)
	select {
	case isKilled := <-told:
		if !isKilled {
			t.Error("the program has ended well")
		}
	case <-time.After(20 * time.Second):
		t.Error("nobody tells of the end")
	}
	_ = c.Wait()
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
	left := to.sent(t) // nobody has seen it with the file, because the client had not sent anything of that
	t.Logf("the server has %q, and in the list are %d", filesIn(t, root), len(left))
}

// askers counts who has asked for what, such as "WRITE by 0".
type askers struct {
	mu sync.Mutex
	by map[string]int
}

func (a *askers) all() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.by)
}

// askedBy is a handler that notes that.
type askedBy struct {
	*handler
	askers *askers
}

func (h *askedBy) May(by *nfs3.Caller, procedure string) bool {
	may := h.handler.May(by, procedure)
	name := procedure + " by nobody"
	if by != nil {
		name = fmt.Sprintf("%s by %d", procedure, int32(by.UID))
	}
	if !may {
		name += " (refused)"
	}
	h.askers.mu.Lock()
	defer h.askers.mu.Unlock()
	h.askers.by[name]++
	return may
}

// Somebody else on this Mac, also root, changes nothing. And of many programs that want to make a file that must be new, one has it.
func TestMacWhoChangesWhat(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	asked := &askers{by: map[string]int{}}
	f.Serve = func(l net.Listener, h nfs3.Handler, log *slog.Logger) Server {
		return usual.Serve(l, &askedBy{h.(*handler), asked}, log)
	}
	root := t.TempDir()
	if err := errors.Join(os.WriteFile(filepath.Join(root, "a"), []byte("a\n"), 0o666), os.Mkdir(filepath.Join(root, "empty"), 0o777)); err != nil {
		t.Fatal(err)
	}
	to := overSFTP(t, testssh.Config{Dir: root})
	at := macPlace(t, "NAS")
	m := mountOnMac(t, f, to.writes(t, ""), at)
	got := says(t, at, `cd "$M" && ls && python3 -c '
import os
for i in range(8):
    if os.fork() == 0:
        for k in range(20):
            try: os.close(os.open("lock%d" % k, os.O_CREAT | os.O_EXCL | os.O_WRONLY)); os.write(1, b"has %d\n" % k)
            except FileExistsError: pass
        os._exit(0)
for i in range(8): os.wait()' && rm lock*`)
	if n := strings.Count(got, "has "); n != 20 {
		t.Errorf("20 files have %d programs that have made them: %s", n, got)
	}
	want := map[string]string{"a": "a\n", "empty/": ""}
	t.Run("root", func(t *testing.T) {
		if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
			t.Skipf("nobody can be root here without a password: %s", out)
		}
		for _, line := range []string{
			`echo b >>a`, `echo b >a`, `echo b >b`, `rm -f a`, `rm -rf empty`, `mv a b`, `mv -f a empty/a`, `mkdir b`, `rmdir empty`, `chmod 600 a`, `touch -t 200001010000 a`, `touch b`, `ln a b`, `ln -s a b`,
			`cat a`, `ls`, `ls empty`, `cp a /dev/null`,
		} {
			// This user has just had the file and the folder, so the client knows both.
			if got := says(t, at, `cd "$M"; cat a >/dev/null; ls . empty >/dev/null; sudo -n sh -c "$1"; echo "code $?"`, line); strings.Contains(got, "code 0\n") {
				t.Errorf("root can say %s: %s", line, got)
			}
			if got := filesIn(t, root); !maps.Equal(got, want) {
				t.Fatalf("after %s, the server has %q", line, got)
			}
		}
	})
	// What this user has opened himself is for the program to which he gives it, and what that writes arrives.
	t.Run("a file for a program of somebody else", func(t *testing.T) {
		if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
			t.Skipf("nobody can be root here without a password: %s", out)
		}
		// Before anything else, a shell of somebody else says that it does not know where it is.
		got := says(t, at, `cd "$M"; sudo -n sh -c "echo root" >r && sudo -n -u nobody sh -c "echo nobody" >n && sudo -n cat <a && cat r n`)
		if !strings.HasSuffix(got, "a\nroot\nnobody\n") {
			t.Errorf("programs of others with the files of this user: %q", got)
		}
		want["r"], want["n"] = "root\n", "nobody\n"
		// As long as a program of somebody else runs that has come from this user, it can have the file open, and nobody sees that. So it can take a minute.
		written := time.Now()
		for !maps.Equal(filesIn(t, root), want) {
			if time.Since(written) > 90*time.Second {
				t.Fatalf("the server has %q", filesIn(t, root))
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Logf("both were at the server after %v, and this user is %d: %v", time.Since(written), os.Getuid(), asked.all())
	})
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
	if left, got := to.sent(t), filesIn(t, root); len(left) > 0 || !maps.Equal(got, want) {
		t.Errorf("the server has %q, and in the list are %+v", got, left)
	}
}
