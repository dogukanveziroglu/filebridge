package engine

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// testLogind is a login manager on a bus of the test.
type testLogind struct {
	asked chan []string
	ends  chan [2]*os.File // both ends of a pipe; from the first can be read as soon as a delay is over
}

func (l *testLogind) Inhibit(what, who, why, mode string) (dbus.UnixFD, *dbus.Error) {
	read, write, err := os.Pipe()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	l.asked <- []string{what, who, why, mode}
	l.ends <- [2]*os.File{read, write}
	return dbus.UnixFD(write.Fd()), nil
}

func startBus(t *testing.T) *dbus.Conn {
	t.Helper()
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	folder, err := os.MkdirTemp("", "fb") // short, because the path of a socket has room for only 107 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	bus := exec.Command("dbus-daemon", "--session", "--nofork", "--nopidfile", "--print-address=1", "--address=unix:path="+filepath.Join(folder, "bus"))
	bus.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	out, err := bus.StdoutPipe()
	if err == nil {
		err = bus.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bus.Process.Kill(); _ = bus.Wait() })
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the bus does not start: %v", err)
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", strings.TrimSpace(address))
	conn, err := dbus.Connect(strings.TrimSpace(address))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// nameOf returns under which name the engine is on the bus.
func nameOf(login loginManager) string { return login.(*logind).bus.Names()[0] }

func TestLogind(t *testing.T) {
	system := startBus(t)
	if _, err := connectLogin(t.Context()); err != nil {
		t.Fatal(err) // without a login manager only the delay fails
	}
	logind := &testLogind{asked: make(chan []string, 2), ends: make(chan [2]*os.File, 2)}
	if err := system.Export(logind, logindPath, logindCall); err != nil {
		t.Fatal(err)
	}
	if reply, err := system.RequestName(logindName, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("got %v, %v", reply, err)
	}
	login, err := connectLogin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer login.Close()
	delay, err := login.Delay()
	if err != nil {
		t.Fatal(err)
	}
	if got := <-logind.asked; got[0] != "sleep" || got[1] != "filebridge" || got[3] != "delay" {
		t.Errorf("asked for %q", got)
	}

	// Another program must not be able to say it, neither to everybody nor to the engine alone.
	stranger, err := dbus.Connect(os.Getenv("DBUS_SYSTEM_BUS_ADDRESS"))
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	if err := stranger.Emit(logindPath, logindCall+".PrepareForSleep", false); err != nil {
		t.Fatal(err)
	}
	stranger.Send(&dbus.Message{Type: dbus.TypeSignal, Headers: map[dbus.HeaderField]dbus.Variant{
		dbus.FieldDestination: dbus.MakeVariant(nameOf(login)),
		dbus.FieldPath:        dbus.MakeVariant(dbus.ObjectPath(logindPath)),
		dbus.FieldInterface:   dbus.MakeVariant(logindCall),
		dbus.FieldMember:      dbus.MakeVariant("PrepareForSleep"),
		dbus.FieldSignature:   dbus.MakeVariant(dbus.SignatureOf(false)),
	}, Body: []any{false}}, nil)
	if err := stranger.BusObject().Call("org.freedesktop.DBus.GetId", 0).Err; err != nil { // the bus has seen the signal by then
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		if err := system.Emit(logindPath, logindCall+".PrepareForSleep", want); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-login.Sleeps():
			if got != want {
				t.Errorf("got %v, want %v", got, want)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the signal has not come")
		}
	}

	pipe := <-logind.ends
	end := pipe[0]
	defer end.Close()
	if err := pipe[1].Close(); err != nil { // the engine has one of its own by now
		t.Fatal(err)
	}
	over := make(chan error, 1)
	go func() { _, err := end.Read(make([]byte, 1)); over <- err }()
	select {
	case <-over:
		t.Error("the delay is over too early")
	case <-time.After(2 * time.Second):
	}
	if err := delay.Close(); err != nil {
		t.Error(err)
	}
	select {
	case <-over:
	case <-time.After(30 * time.Second):
		t.Error("the computer could not go to sleep")
	}
	if err := login.Close(); err != nil {
		t.Error(err)
	}
	select {
	case _, ok := <-login.Sleeps():
		if ok {
			t.Error("a signal after the end")
		}
	case <-time.After(30 * time.Second):
		t.Error("nobody hears that the bus is gone")
	}
}

// In a container there is no bus.
func TestNoLogind(t *testing.T) {
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "nobody"))
	if login, err := connectLogin(t.Context()); err == nil {
		login.Close()
		t.Error("connected to nothing")
	}
}
