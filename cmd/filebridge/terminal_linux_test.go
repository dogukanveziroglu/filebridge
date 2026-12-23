package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// openTerminal returns both ends of a new pseudo terminal: what the user types and
// sees, and what the program gets as standard input.
func openTerminal(t *testing.T) (user, program *os.File) {
	t.Helper()
	user, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo terminals here: %v", err)
	}
	t.Cleanup(func() { user.Close() })
	var number, locked int32
	ioctl(t, user, syscall.TIOCGPTN, unsafe.Pointer(&number))
	ioctl(t, user, syscall.TIOCSPTLCK, unsafe.Pointer(&locked))
	program, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { program.Close() })
	return user, program
}

func ioctl(t *testing.T, f *os.File, request uintptr, arg unsafe.Pointer) {
	t.Helper()
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(arg)); errno != 0 {
		t.Fatal(errno)
	}
}

func echo(t *testing.T, terminal *os.File) bool {
	t.Helper()
	var state syscall.Termios
	ioctl(t, terminal, syscall.TCGETS, unsafe.Pointer(&state))
	return state.Lflag&syscall.ECHO != 0
}

func waitForNoEcho(t *testing.T, terminal *os.File) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); echo(t, terminal); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the echo is still on")
		}
	}
}

func TestSecretFromTerminal(t *testing.T) {
	f := startFake(t)
	user, program := openTerminal(t)
	done := make(chan result, 1)
	go func() {
		done <- runWith(t, program, "--home", f.home, "connections", "add", "sftp", "--label", "NAS",
			"-o", "host=a", "--secret", "pass")
	}()
	waitForNoEcho(t, program)
	if _, err := user.WriteString("hunter2 \n"); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.code != exitOK || f.created.Options["pass"] != "hunter2 " {
		t.Errorf("got %+v, sent %+v", r, f.created)
	}
	contains(t, "output", r.out+r.errOut, "pass: ", "!hunter2")
	if !echo(t, program) {
		t.Error("the echo stays off")
	}
	// The user sees only what is typed from now on.
	if _, err := user.WriteString("visible\n"); err != nil {
		t.Fatal(err)
	}
	screen := make([]byte, 100)
	n, err := user.Read(screen)
	if got := string(screen[:n]); err != nil || strings.Contains(got, "hunter2") {
		t.Errorf("on the screen: %q, %v", got, err)
	}
}

func TestInterruptedSecretRestoresTheTerminal(t *testing.T) {
	f := startFake(t)
	_, program := openTerminal(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan int, 1)
	go func() {
		var out bytes.Buffer
		done <- run(ctx, []string{"--home", f.home, "connections", "add", "sftp", "--label", "NAS", "--secret", "pass"}, program, &out, &out)
	}()
	waitForNoEcho(t, program)
	cancel() // what Ctrl+C does
	if code := <-done; code != exitError {
		t.Errorf("exit code %d", code)
	}
	if !echo(t, program) {
		t.Error("the echo stays off")
	}
	if f.created != nil {
		t.Error("the connection was added")
	}
}

func TestTrustAtTheTerminal(t *testing.T) {
	size := int64(1)
	for _, test := range []struct {
		name, old, typed string
		decision         string // empty: refused
	}{
		{"new key", "", "yes\n", wire.DecisionAccept},
		{"new key, refused", "", "no\n", ""},
		{"new key, only Enter", "", "\n", ""},
		{"changed key", oldKey, "replace\n", wire.DecisionReplace},
		{"changed key, yes is not enough", oldKey, "yes\n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := startFake(t)
			f.listing.Entries = []wire.Entry{{Name: "file", Kind: wire.File, Size: &size}}
			f.challenge = &wire.Challenge{ID: "ch", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey, OldFingerprint: test.old}
			user, program := openTerminal(t)
			if _, err := user.WriteString(test.typed); err != nil {
				t.Fatal(err)
			}
			r := runWith(t, program, "--home", f.home, "ls", "c_1")
			contains(t, "question", r.errOut, "nas.example:22", newKey, test.old)
			if f.decision != test.decision {
				t.Errorf("decision %q, want %q", f.decision, test.decision)
			}
			if listed := strings.Contains(r.out, "file"); listed != (test.decision != "") || (r.code == exitOK) != listed {
				t.Errorf("got %+v", r)
			}
		})
	}
}

// A code is valid for a few seconds only, so at a terminal it waits for the user.
func TestUIAtTheTerminal(t *testing.T) {
	const question = "(press Enter here to get one)"
	start := func(t *testing.T) (f *fakeEngine, browser string, user *os.File, j *job) {
		f, browser = startFake(t), fakeBrowser(t, "")
		user, program := openTerminal(t)
		return f, browser, user, f.background(t, program, "ui")
	}
	press := func(t *testing.T, user *os.File, key string) {
		t.Helper()
		if _, err := user.WriteString(key); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("the browser does not appear", func(t *testing.T) {
		f, browser, user, j := start(t)
		waitForFile(t, filepath.Join(browser, "page"))
		contains(t, "output", j.errOut.String(), "If they do not appear, press Enter here.\n")
		press(t, user, "\n")
		j.find(t, question)
		f.noPages(t)
		time.Sleep(50 * time.Millisecond)
		contains(t, "output", j.errOut.String(), "!Code")
		press(t, user, "\n")
		signIn(t, f.address(t), j.find(t, codePattern))
		if code := j.wait(t); code != exitOK {
			t.Errorf("code %d, %s", code, j.errOut.String())
		}
	})
	t.Run("no more input", func(t *testing.T) {
		f, browser, user, j := start(t)
		waitForFile(t, filepath.Join(browser, "page"))
		press(t, user, "\x04") // Ctrl+D
		if code := j.wait(t); code != exitError {
			t.Errorf("code %d", code)
		}
		contains(t, "output", j.errOut.String(), "cannot read from the terminal")
		f.noPages(t)
	})
}

// The key of a server changes while a transfer runs.
func TestTrustInTheMiddleOfACopy(t *testing.T) {
	for typed, want := range map[string]int{"replace\n": exitOK, "no\n": exitError} {
		f := startFake(t)
		f.challenge = &wire.Challenge{ID: "ch", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey, OldFingerprint: oldKey}
		waiting := waitingFor(wire.CodeTrustRequired, f.challenge)
		f.queue.set(transferIn(wire.TransferActive, 1), waiting)
		f.queue.asked = func() {
			if f.challenge == nil {
				f.queue.asked = nil
				// The queue needs a moment to notice the answer.
				f.queue.set(waiting, waiting, transferIn(wire.TransferActive, 5), transferIn(wire.TransferFinished, 10))
			}
		}
		user, program := openTerminal(t)
		if _, err := user.WriteString(typed); err != nil {
			t.Fatal(err)
		}
		r := runWith(t, program, "--home", f.home, "cp", "c_1:docs", "/srv/copy")
		if r.code != want {
			t.Errorf("%q: exit code %d, want %d; %s", typed, r.code, want, r.errOut)
		}
		if n := strings.Count(r.errOut, "To trust this key"); n != 1 {
			t.Errorf("%q: asked %d times: %s", typed, n, r.errOut)
		}
		if want == exitOK {
			contains(t, "summary", r.out, "10 of 10 files copied")
		} else {
			contains(t, "errors", r.errOut, "not trusted", "t_1 stays in the queue")
		}
	}
}

// At a terminal the progress stays in one line, which ends before anything else is shown.
func TestProgressAtTheTerminal(t *testing.T) {
	f := startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 1), transferIn(wire.TransferActive, 9), transferIn(wire.TransferFinished, 10))
	user, program := openTerminal(t)
	if code := run(t.Context(), []string{"--home", f.home, "cp", "c_1:docs", "/srv/copy"}, program, program, program); code != exitOK {
		t.Errorf("exit code %d", code)
	}
	screen := ""
	for part := make([]byte, 4096); !strings.Contains(screen, "t_1: finished"); {
		n, err := user.Read(part)
		if err != nil {
			t.Fatal(err)
		}
		screen += string(part[:n])
	}
	// The terminal turns \n into \r\n.
	lines := strings.Split(screen, "\r\n")
	if updates := strings.Count(lines[0], "\r"); updates != 3 {
		t.Errorf("%d updates in the first line, want 3: %q", updates, lines[0])
	}
	if len(lines) < 2 || lines[1] != "From:    c_1:docs" {
		t.Errorf("the summary does not begin on a line of its own: %q", lines)
	}
}

// The same with rclone and a server that nobody knows yet: one answer is enough, and the
// transfer that has waited for it goes on by itself.
func TestTrustInTheMiddleOfARealCopy(t *testing.T) {
	remote, local, folder := t.TempDir(), t.TempDir(), t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: remote})
	initStore(t, folder)
	startEngine(t, folder)
	id, _ := addServer(t, folder, server)
	tree := writeTree(t, filepath.Join(local, "music"), 10)
	user, program := openTerminal(t)
	if _, err := user.WriteString("yes\n"); err != nil {
		t.Fatal(err)
	}
	r := runWith(t, program, "--home", folder, "cp", filepath.Join(local, "music"), id+":")
	if r.code != exitOK || strings.Count(r.errOut, "To trust this key") != 1 {
		t.Errorf("got %+v", r)
	}
	wantTree(t, filepath.Join(remote, "music"), tree)
}
