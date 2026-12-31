package usersession

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestBus(t *testing.T) {
	base = t.TempDir()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	is := func(when, wantFolder, wantBus string) {
		t.Helper()
		bus, err := Bus()
		if folder := Folder(); folder != wantFolder || bus != wantBus || (err == nil) != (wantBus != "") {
			t.Errorf("%s: the folder is %q and the bus %q, %v", when, folder, bus, err)
		}
	}
	dir := filepath.Join(base, strconv.Itoa(os.Geteuid()))
	is("nobody has signed in", "", "")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	is("without a bus", dir, "")
	bus := filepath.Join(dir, "bus")
	if err := os.WriteFile(bus, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	is("a file with its name", dir, "")
	if err := os.Remove(bus); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", bus)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	is("a session", dir, "unix:path="+bus)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "autolaunch:")
	is("one that would be started", dir, "unix:path="+bus)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "disabled:") // what somebody has chosen counts, also if nothing is there
	is("another one", dir, "disabled:")

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	is("others can change what is in the folder", "", "")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if real := filepath.Join(base, "real"); os.Rename(dir, real) != nil || os.Symlink(real, dir) != nil {
		t.Fatal("no link")
	}
	is("a link in its place", "", "")
}
