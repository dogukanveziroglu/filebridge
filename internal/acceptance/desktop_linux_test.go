package acceptance

import (
	"bufio"
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// busConfig is for a bus that starts no service by itself: nothing of the user's desktop can
// come up on it.
const busConfig = `<busconfig>
  <type>session</type>
  <listen>unix:dir=FOLDER</listen>
  <policy context="default"><allow send_destination="*"/><allow receive_sender="*"/><allow own="*"/></policy>
</busconfig>`

// desktop is a private bus on which a real vault can run.
type desktop struct {
	t       *testing.T
	env     []string // for programs on the bus; the last one is the address
	keyring *os.Process
}

func startDesktop(t *testing.T) *desktop {
	t.Helper()
	for _, name := range []string{"dbus-daemon", "gnome-keyring-daemon"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s is not installed", name)
		}
	}
	folder := t.TempDir()
	d := &desktop{t: t, env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + folder, "XDG_RUNTIME_DIR=" + folder}}
	config := filepath.Join(folder, "bus.conf")
	write(t, config, []byte(strings.Replace(busConfig, "FOLDER", folder, 1)))
	bus := exec.Command("dbus-daemon", "--config-file="+config, "--print-address", "--nofork", "--nopidfile")
	bus.Env = d.env
	testssh.EndWithTests(bus)
	out, err := bus.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = bus.Process.Kill()
		_ = bus.Wait()
	})
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the bus has no address: %v", err)
	}
	d.env = append(d.env, "DBUS_SESSION_BUS_ADDRESS="+strings.TrimSpace(address))
	return d
}

// logIn starts a keyring that is unlocked with a password, as at a login.
func (d *desktop) logIn() (logOut func()) { return d.startKeyring("--unlock") }

// logInWithoutPassword starts a locked keyring, as at an automatic login. Nobody is there who
// could be asked for the password.
func (d *desktop) logInWithoutPassword() (logOut func()) { return d.startKeyring() }

func (d *desktop) startKeyring(args ...string) (logOut func()) {
	d.t.Helper()
	keyring := exec.Command("gnome-keyring-daemon", append(args, "--foreground", "--components=secrets")...)
	keyring.Env, keyring.Stdin = d.env, strings.NewReader("password of the test")
	testssh.EndWithTests(keyring) // it ends with its bus too, but not while it stands still
	if err := keyring.Start(); err != nil {
		d.t.Fatal(err)
	}
	d.keyring = keyring.Process
	ended := false
	logOut = func() {
		if !ended {
			_ = keyring.Process.Kill()
			_ = keyring.Wait()
			ended = true
		}
	}
	d.t.Cleanup(logOut)
	return logOut
}

func TestKeyringEndsWithTheTests(t *testing.T) {
	t.Parallel()
	testssh.KillTests(t, func(kill func()) {
		d := startDesktop(t)
		d.logIn()
		if err := d.keyring.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		kill()
	})
}

// A vault that waits for the user, or that hangs, does not hold the engine up.
func TestVaultThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	d := startDesktop(t)
	d.logIn()
	e := prepare(t, d.env[len(d.env)-1])
	signal := func(s syscall.Signal) {
		t.Helper()
		if err := d.keyring.Signal(s); err != nil {
			t.Fatal(err)
		}
	}
	e.launch()
	// The keyring may need a while to come up, so ask until it is there.
	for deadline := time.Now().Add(20 * time.Second); e.do(http.MethodGet, "/v1/connections", nil, nil) != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("got %+v", e.info())
		}
	}
	e.stop(syscall.SIGTERM)

	signal(syscall.SIGSTOP)
	const limit = 3 * time.Second // as long as a request waits for the vault
	for tries := 1; ; tries++ {   // an engine that waits for it does that each time, and a slow computer needs that long only now and then
		begin := time.Now()
		e.launch()
		started := time.Since(begin)
		if out, errOut, code := e.run("", "status"); code != 0 || !strings.Contains(out, "If a window asks for the password") {
			t.Errorf("status with code %d: %s%s", code, out, errOut)
		}
		begin = time.Now()
		if _, err := e.list(wire.LocalID, ""); err != nil {
			t.Errorf("this computer: %v", err)
		}
		listed := time.Since(begin)
		begin = time.Now()
		e.stop(syscall.SIGTERM)
		stopped := time.Since(begin)
		if started < limit && listed < 2*time.Second && stopped < limit {
			break
		} else if tries == 3 {
			t.Errorf("the engine was reachable after %v, listing a folder of this computer took %v, and the stop %v", started, listed, stopped)
			break
		}
	}

	// The answer that comes later counts, without a new request for the store.
	e.launch()
	signal(syscall.SIGCONT)
	for deadline := time.Now().Add(20 * time.Second); e.info().Store != string(store.Ready); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("got %+v", e.info())
		}
	}
	e.add("webdav", "", map[string]string{"url": "https://storage.example.com"})
}

// After a restart, the vault waits for the password of the user. A copy that needs a connection
// waits as well, without a lost attempt, and goes on as soon as the vault is open. One that
// needs none does not wait.
func TestCopyWaitsForTheVault(t *testing.T) {
	t.Parallel()
	d := startDesktop(t)
	d.logIn()
	e := prepare(t, d.env[len(d.env)-1])
	e.launch()
	for deadline := time.Now().Add(20 * time.Second); e.do(http.MethodGet, "/v1/connections", nil, nil) != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("got %+v", e.info())
		}
	}
	source, _ := folder(t, 40)
	want := readTree(t, source)
	server, h := hookedServer(t)
	h.set(func() { h.write = slowly })
	id := e.copy("", wire.Location{Connection: e.addTrusted(server)}, wire.Location{Connection: e.add("local", source, nil)})
	e.halfWay(id, 5)
	e.stop(syscall.SIGTERM)
	logins := server.LoginAttempts()

	if err := d.keyring.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	e.launch()
	e.await(id, "waiting for the vault", func(tr wire.Transfer) bool {
		return tr.State == wire.TransferWaiting && tr.Reason.Code == wire.CodeStoreLocked
	})
	target := t.TempDir()
	local := func(path string) wire.Location {
		return wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(path, "/")}
	}
	e.complete(e.copy("", local(target), local(filepath.Join(source, "files"))))
	wantTree(t, target, want)
	if n := server.LoginAttempts() - logins; n != 0 {
		t.Errorf("%d login attempts without a password", n)
	}

	h.set(func() { h.write = nil })
	if err := d.keyring.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	e.complete(id)
	e.noAttempts(id)
}

// unlock opens the keyring that runs, as when the user types his password in for another program.
func (d *desktop) unlock() {
	d.t.Helper()
	conn, err := dbus.Connect(strings.TrimPrefix(d.env[len(d.env)-1], "DBUS_SESSION_BUS_ADDRESS="))
	if err != nil {
		d.t.Fatal(err)
	}
	defer conn.Close()
	type secret struct {
		Session           dbus.ObjectPath
		Parameters, Value []byte
		ContentType       string
	}
	service := conn.Object("org.freedesktop.secrets", "/org/freedesktop/secrets")
	var none dbus.Variant
	with := secret{Parameters: []byte{}, Value: []byte("password of the test"), ContentType: "text/plain"}
	if err := service.Call("org.freedesktop.Secret.Service.OpenSession", 0, "plain", dbus.MakeVariant("")).Store(&none, &with.Session); err != nil {
		d.t.Fatal(err)
	}
	const unlock = "org.gnome.keyring.InternalUnsupportedGuiltRiddenInterface.UnlockWithMasterPassword"
	if err := service.Call(unlock, 0, dbus.ObjectPath("/org/freedesktop/secrets/collection/login"), with).Err; err != nil {
		d.t.Fatal(err)
	}
}

// At a sign-in, the engine can be there before the keyring, or before it is open. Nobody asks the engine for anything here, and it opens its store
// all the same as soon as that needs no question. So the transfers and the folders that wait for it go on.
func TestEngineStartsBeforeTheKeyring(t *testing.T) {
	t.Parallel()
	d := startDesktop(t)
	logOut := d.logIn()
	e := prepare(t, d.env[len(d.env)-1])
	becomes := func(when string, want store.State) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); e.info().Store != string(want); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: want %s, got %+v", when, want, e.info())
			}
		}
	}
	e.launch()
	becomes("the first engine", store.Ready)
	e.stop(syscall.SIGTERM)
	logOut()

	e.options = []string{"--unattended"}
	e.launch()
	becomes("without a keyring", store.Locked)
	logOut = d.logInWithoutPassword()
	time.Sleep(1500 * time.Millisecond) // the password comes a moment later, and whoever asks before that puts a question on the screen
	if info := e.info(); len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "has not given out the key") {
		t.Errorf("the keyring was asked too early: %+v", info)
	}
	d.unlock()
	becomes("after the sign-in", store.Ready)
	e.stop(syscall.SIGTERM)
	logOut()

	// The user signs in without a password. The keyring refuses the first question here, because nobody is there who could answer it.
	e.options = nil
	d.logInWithoutPassword()
	e.launch()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if info := e.info(); len(info.Warnings) == 1 && strings.Contains(info.Warnings[0], "is locked") {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("with a locked keyring: %+v", info)
		}
		_ = e.do(http.MethodGet, "/v1/connections", nil, nil) // the keyring may not have been there yet
	}
	d.unlock()
	becomes("unlocked for another program", store.Ready)
}

// The user of a desktop never has to do anything for the store.
func TestFirstStartOnADesktop(t *testing.T) {
	t.Parallel()
	d := startDesktop(t)
	e := prepare(t, d.env[len(d.env)-1])
	e.launch()
	if info := e.info(); info.Store != string(store.Uninitialised) {
		t.Fatalf("without a vault: %+v", info)
	}

	// The vault comes up after the engine, as it can happen at a login.
	logOut := d.logIn()
	works := func(when string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			err := e.do(http.MethodGet, "/v1/connections", nil, nil)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %v", when, err)
			}
		}
		if info := e.info(); info.Store != string(store.Ready) || len(info.Warnings) != 0 {
			t.Errorf("%s: %+v", when, info)
		}
	}
	works("after the login")
	e.add("webdav", "", map[string]string{"url": "https://storage.example.com"})
	e.stop(syscall.SIGTERM)
	e.launch()
	works("after a restart")

	e.stop(syscall.SIGTERM)
	logOut()
	file := read(t, e.sealed())
	refused := func(when, text string) {
		t.Helper()
		if info := e.info(); info.Store != string(store.Locked) || len(info.Warnings) != 1 {
			t.Errorf("%s: %+v", when, info)
		}
		for route, err := range e.needStore() {
			if wire.CodeOf(err) != wire.CodeStoreLocked || !strings.Contains(err.Error(), text) {
				t.Errorf("%s: %s: %v", when, route, err)
			}
		}
		if _, err := e.list(wire.LocalID, ""); err != nil {
			t.Errorf("%s: this computer: %v", when, err)
		}
	}
	e.launch()
	refused("without the vault", "does not answer")
	logOut = d.logInWithoutPassword()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		err := e.do(http.MethodGet, "/v1/connections", nil, nil)
		if err != nil && strings.Contains(err.Error(), "is locked") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("with a locked vault: %v", err)
		}
	}
	refused("with a locked vault", "Unlock it")
	if !bytes.Equal(file, read(t, e.sealed())) {
		t.Error("the file has changed")
	}
	logOut()
	d.logIn()
	works("after the next login")
	if n := len(e.connections()); n != 2 {
		t.Errorf("%d connections, want 2", n)
	}
}
