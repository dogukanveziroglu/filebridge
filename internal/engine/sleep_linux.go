package engine

import (
	"context"
	"io"
	"os"

	"github.com/godbus/dbus/v5"
)

// logind is the login manager of systemd, which other systems without systemd have too:
// https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.login1.html
type logind struct {
	bus    *dbus.Conn
	sleeps chan bool
}

const (
	logindName = "org.freedesktop.login1"
	logindPath = "/org/freedesktop/login1"
	logindCall = "org.freedesktop.login1.Manager"
)

func connectLogin(ctx context.Context) (loginManager, error) {
	bus, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	err = bus.AddMatchSignalContext(ctx, dbus.WithMatchSender(logindName), dbus.WithMatchObjectPath(logindPath),
		dbus.WithMatchInterface(logindCall), dbus.WithMatchMember("PrepareForSleep"))
	if err != nil {
		bus.Close()
		return nil, err
	}
	signals := make(chan *dbus.Signal, 16) // closed with the connection
	bus.Signal(signals)
	l := &logind{bus: bus, sleeps: make(chan bool)}
	go func() {
		defer close(l.sleeps)
		for signal := range signals {
			if signal.Name != logindCall+".PrepareForSleep" || len(signal.Body) != 1 || !isFromLogin(bus, signal) {
				continue
			}
			if isAsleep, ok := signal.Body[0].(bool); ok {
				select {
				case l.sleeps <- isAsleep:
				case <-bus.Context().Done():
				}
			}
		}
	}()
	return l, nil
}

// isFromLogin reports whether the login manager has sent a signal. The rule with the sender is only for signals to everybody: each program
// of each user can send one to the engine alone, and it would lose all its connections.
func isFromLogin(bus *dbus.Conn, signal *dbus.Signal) bool {
	var owner string
	err := bus.BusObject().CallWithContext(bus.Context(), "org.freedesktop.DBus.GetNameOwner", 0, logindName).Store(&owner)
	return err == nil && signal.Sender == owner
}

func (l *logind) Sleeps() <-chan bool { return l.sleeps }

func (l *logind) Close() error { return l.bus.Close() }

func (l *logind) Delay() (io.Closer, error) {
	var file dbus.UnixFD
	err := l.bus.Object(logindName, logindPath).CallWithContext(l.bus.Context(), logindCall+".Inhibit", 0,
		"sleep", "filebridge", "Programs must not wait for a server", "delay").Store(&file)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(file), "delay"), nil
}
