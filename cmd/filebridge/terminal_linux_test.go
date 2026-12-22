package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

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
