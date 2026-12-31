package vault

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// TestGnomeKeyring runs each of the tests below on a bus of its own. The process gets a new home
// folder and nothing from our environment, so that it cannot find the user's bus, keyring or
// screen.
func TestGnomeKeyring(t *testing.T) {
	for _, program := range []string{"dbus-run-session", "gnome-keyring-daemon"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("%s is not installed", program)
		}
	}
	for _, inside := range []string{"TestInsideGnomeKeyring", "TestInsideQuestionWithoutAnswer"} {
		t.Run(inside, func(t *testing.T) { runOnPrivateBus(t, inside) })
	}
}

func runOnPrivateBus(t *testing.T, test string) {
	// Not t.TempDir, which has the name of the test in it: the path of a socket has room for only 107
	// bytes, and the keyring has one below this folder.
	home, err := os.MkdirTemp("", "fb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	env := []string{insideBus + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home, "LC_ALL=C.UTF-8"}
	for _, name := range []string{"XDG_RUNTIME_DIR", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		dir := filepath.Join(home, strings.ToLower(name))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		env = append(env, name+"="+dir)
	}
	cmd := exec.CommandContext(t.Context(), "dbus-run-session", "--",
		os.Args[0], "-test.run=^"+test+"$", "-test.v", "-test.timeout=50s")
	cmd.Env = env
	cmd.Dir = home
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+test+" ") {
		t.Errorf("%v\n%s", err, out)
	} else {
		t.Logf("%s", out)
	}
}

func TestInsideGnomeKeyring(t *testing.T) {
	if os.Getenv(insideBus) == "" {
		t.Skip("TestGnomeKeyring runs it on a private bus")
	}
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()

	stop := startKeyring(t, bus, "--unlock")
	source := System("")
	if source.Kind() != "secret-service" {
		t.Errorf("the kind is %q", source.Kind())
	}
	c, err := connect(newContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.session.key) != 16 {
		t.Error("the session is not encrypted")
	}
	c.end()
	testSource(t, source, "key", "ключ")

	// The key is there after the next login.
	if err := source.Put(newContext(t), "lasting", newKey(9)); err != nil {
		t.Fatal(err)
	}
	stop()
	stop = startKeyring(t, bus, "--unlock")
	defer stop()
	wantKey(t, source, "lasting", newKey(9))

	// Here is nobody who could be asked for the password, as in a login over SSH.
	var collection, prompt dbus.ObjectPath
	service := bus.Object(serviceName, servicePath)
	if err := service.Call(serviceInterface+".ReadAlias", 0, "default").Store(&collection); err != nil {
		t.Fatal(err)
	}
	var locked []dbus.ObjectPath
	if err := service.Call(serviceInterface+".Lock", 0, []dbus.ObjectPath{collection}).Store(&locked, &prompt); err != nil || len(locked) != 1 {
		t.Fatalf("cannot lock %s: %v, %v", collection, locked, err)
	}
	start := time.Now()
	for _, name := range []string{"lasting", "missing"} {
		wantError(t, source, name, ErrLocked)
	}
	if err := source.Put(newContext(t), "new", newKey(1)); !errors.Is(err, ErrLocked) {
		t.Errorf("Put into a locked keyring: %v, want ErrLocked", err)
	}
	t.Logf("a refusal took %v", time.Since(start)/3)
}

// Whoever gives up while a question of the keyring is on the screen must not end the keyring:
// every program of the user would lose it.
func TestInsideQuestionWithoutAnswer(t *testing.T) {
	if os.Getenv(insideBus) == "" {
		t.Skip("TestGnomeKeyring runs it on a private bus")
	}
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	screen := screen{shown: make(chan struct{}, 1)}
	if err := bus.Export(screen, "/org/gnome/keyring/Prompter", "org.gnome.keyring.internal.Prompter"); err != nil {
		t.Fatal(err)
	}
	if reply, err := bus.RequestName("org.gnome.keyring.SystemPrompter", dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("cannot take the name of the prompter: %v, %v", reply, err)
	}
	owner := func() (name string) {
		if err := bus.BusObject().Call("org.freedesktop.DBus.GetNameOwner", 0, serviceName).Store(&name); err != nil {
			t.Errorf("the keyring has ended: %v", err)
		}
		return name
	}
	// giveUp ends use as soon as the question is there.
	giveUp := func(use func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithCancel(newContext(t))
		defer cancel()
		go func() {
			select {
			case <-screen.shown:
				cancel()
			case <-ctx.Done():
			}
		}()
		if err := use(ctx); err != context.Canceled {
			t.Errorf("%v, want the end of the context", err)
		}
	}
	get := func(ctx context.Context) error {
		_, err := System("").Get(ctx, "key")
		return err
	}

	// The question for the password of the first collection is taken back.
	stop := startKeyring(t, bus)
	keyring := owner()
	giveUp(func(ctx context.Context) error { return System("").Put(ctx, "key", newKey(1)) })
	wantError(t, System(""), "key", ErrNotFound)
	if now := owner(); now != keyring {
		t.Errorf("the keyring was %s and is %q now", keyring, now)
	}
	stop()

	// The one for unlocking stays, and the next one waits behind it.
	stop = startKeyring(t, bus, "--unlock")
	if err := System("").Put(newContext(t), "key", newKey(1)); err != nil {
		t.Fatal(err)
	}
	stop()
	stop = startKeyring(t, bus)
	defer stop()
	keyring = owner()
	giveUp(get)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := get(ctx); err != context.DeadlineExceeded {
		t.Errorf("the next question: %v, want the end of the time", err)
	}
	if now := owner(); now != keyring {
		t.Errorf("the keyring was %s and is %q now", keyring, now)
	}
}

// screen is the part of the desktop that shows the questions of GNOME Keyring. Its user never
// answers.
type screen struct{ shown chan struct{} }

func (s screen) BeginPrompting(dbus.ObjectPath) *dbus.Error {
	s.shown <- struct{}{}
	return nil
}

func (screen) StopPrompting(dbus.ObjectPath) *dbus.Error { return nil }

// startKeyring starts a daemon. With "--unlock", its keyring is unlocked with a password, as at a
// login.
func startKeyring(t *testing.T, bus *dbus.Conn, args ...string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, "gnome-keyring-daemon", append(args, "--foreground", "--components=secrets")...)
	cmd.Stdin = strings.NewReader("password of the test")
	cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop = func() {
		cancel()
		_ = cmd.Wait() // it was killed
		waitForService(t, bus, false)
	}
	waitForService(t, bus, true)
	return stop
}

func waitForService(t *testing.T, bus *dbus.Conn, want bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var there bool
		if err := bus.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, serviceName).Store(&there); err != nil {
			t.Fatal(err)
		}
		if there == want {
			return
		}
	}
	t.Fatalf("the Secret Service on the bus: want %v", want)
}
