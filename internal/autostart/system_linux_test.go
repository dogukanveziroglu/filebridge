package autostart

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// madeUpManager answers on a bus of the test as the interface of systemd describes it: man org.freedesktop.systemd1.
type madeUpManager struct {
	mu          sync.Mutex
	active, sub string
	job         uint32 // the number of the one that the unit has to wait for, or 0
}

const unitPath = dbus.ObjectPath("/org/freedesktop/systemd1/unit/one")

func (m *madeUpManager) be(active, sub string, job uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active, m.sub, m.job = active, sub, job
}

func (m *madeUpManager) GetUnit(name string) (dbus.ObjectPath, *dbus.Error) {
	if name != "one.service" {
		return "", dbus.NewError("org.freedesktop.systemd1.NoSuchUnit", nil)
	}
	return unitPath, nil
}

func (m *madeUpManager) Get(_, name string) (dbus.Variant, *dbus.Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch name {
	case "Environment":
		return dbus.MakeVariant([]string{"HOME=/home/anna"}), nil
	case "ActiveState":
		return dbus.MakeVariant(m.active), nil
	case "SubState":
		return dbus.MakeVariant(m.sub), nil
	case "Job":
		path := dbus.ObjectPath("/")
		if m.job != 0 {
			path = "/org/freedesktop/systemd1/job/7"
		}
		return dbus.MakeVariant(struct {
			Number uint32
			Path   dbus.ObjectPath
		}{m.job, path}), nil
	}
	return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", nil)
}

// startBus starts a bus of the test in place of the one of the user.
func startBus(t *testing.T) *dbus.Conn {
	t.Helper()
	program, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	bus := exec.Command(program, "--session", "--nofork", "--nopidfile", "--print-address=1", "--address=unix:path="+socketOf(t))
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
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", strings.TrimSpace(address))
	conn, err := dbus.Connect(strings.TrimSpace(address))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// socketOf returns a short path, because the one of a socket has room for only 107 bytes.
func socketOf(t *testing.T) string {
	t.Helper()
	folder, err := os.MkdirTemp("", "fb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	return filepath.Join(folder, "bus")
}

// At the sign-in, a unit can have to wait for others. It is inactive then, and "engine start" said that the engine had ended.
func TestUnitThatHasToWait(t *testing.T) {
	bus, manager := startBus(t), &madeUpManager{}
	for _, one := range []struct {
		path dbus.ObjectPath
		name string
	}{{managerPath, managerInterface}, {managerPath, "org.freedesktop.DBus.Properties"}, {unitPath, "org.freedesktop.DBus.Properties"}} {
		if err := bus.Export(manager, one.path, one.name); err != nil {
			t.Fatal(err)
		}
	}
	if reply, err := bus.RequestName(managerName, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("got %v, %v", reply, err)
	}
	m, err := connect()
	if err != nil {
		t.Fatal(err)
	}
	defer m.conn.Close()
	for _, test := range []struct {
		active, sub string
		job         uint32
		hasEnded    bool
	}{
		{"inactive", "dead", 7, false}, {"activating", "start", 7, false}, {"active", "running", 0, false}, {"deactivating", "stop-sigterm", 0, false},
		{"inactive", "dead", 0, true}, {"failed", "failed", 0, true}, {"activating", "auto-restart", 0, true},
	} {
		manager.be(test.active, test.sub, test.job)
		if got := m.hasEnded(t.Context(), "one.service"); got != test.hasEnded {
			t.Errorf("%+v: got %t", test, got)
		}
	}
	if !m.hasEnded(t.Context(), "two.service") {
		t.Error("systemd does not know it, and it has not ended")
	}
}

// A bus that takes the connection and says nothing would hold the page and "engine start" up for ever.
func TestBusThatDoesNotAnswer(t *testing.T) {
	socket := socketOf(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+socket)
	defer func(usual time.Duration) { systemdLimit = usual }(systemdLimit)
	systemdLimit = 100 * time.Millisecond
	answered := make(chan error, 1)
	go func() {
		m, err := connect()
		if err == nil {
			m.conn.Close()
		}
		answered <- err
	}()
	select {
	case err := <-answered:
		if err == nil {
			t.Error("nobody has answered, and there is a systemd")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it still waits")
	}
}
