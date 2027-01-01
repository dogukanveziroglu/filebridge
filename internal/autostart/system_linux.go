package autostart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/dogukanveziroglu/filebridge/internal/usersession"
)

// systemdLimit is the time that systemd has for all that one call here asks of it, and the bus of the user to let us in. Tests change it.
var systemdLimit = 20 * time.Second

func (c *computer) system() {
	_, err := os.Stat("/run/systemd/system") // as sd_booted(3) finds it out
	var used *userManager
	c.linux(err == nil, sync.OnceValues(func() (systemd, error) {
		m, err := connect()
		if err != nil {
			return nil, err
		}
		used = m
		return m, nil
	}), isLingering)
	c.close = func() {
		if used != nil {
			used.conn.Close()
		}
	}
}

func isLingering() bool {
	u, err := user.Current()
	return err == nil && exists(filepath.Join("/var/lib/systemd/linger", u.Username))
}

const (
	managerName      = "org.freedesktop.systemd1"
	managerPath      = "/org/freedesktop/systemd1"
	managerInterface = "org.freedesktop.systemd1.Manager"
	unitInterface    = "org.freedesktop.systemd1.Unit"
	serviceInterface = "org.freedesktop.systemd1.Service"
	getProperty      = "org.freedesktop.DBus.Properties.Get"
)

type userManager struct{ conn *dbus.Conn }

// connect fails if no systemd serves this user, as after "su" or in a container.
func connect() (*userManager, error) {
	// The end of this one closes the connection, which is the only way to end a sign-in at a bus that does not answer.
	open, end := context.WithCancel(context.Background())
	isLate := time.AfterFunc(systemdLimit, end)
	defer isLate.Stop()
	var conn *dbus.Conn
	address, err := usersession.Bus()
	if err == nil {
		conn, err = dbus.Dial(address, dbus.WithContext(open))
	}
	if err != nil {
		end()
		return nil, err
	}
	if err = conn.Auth(nil); err == nil {
		err = conn.Hello()
	}
	m := &userManager{conn}
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), systemdLimit)
		defer cancel()
		_, err = m.environment(ctx)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return m, nil
}

func (m *userManager) call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(ctx, systemdLimit)
	defer cancel()
	return m.conn.Object(managerName, path).CallWithContext(ctx, method, 0, args...)
}

func (m *userManager) environment(ctx context.Context) (map[string]string, error) {
	var value dbus.Variant
	if err := m.call(ctx, managerPath, getProperty, managerInterface, "Environment").Store(&value); err != nil {
		return nil, err
	}
	all := map[string]string{}
	lines, _ := value.Value().([]string)
	for _, line := range lines {
		name, value, _ := strings.Cut(line, "=")
		all[name] = value
	}
	return all, nil
}

func (m *userManager) reload(ctx context.Context) error {
	return m.call(ctx, managerPath, managerInterface+".Reload").Err
}

func (m *userManager) start(ctx context.Context, unit string) error {
	_ = m.call(ctx, managerPath, managerInterface+".ResetFailedUnit", unit).Err // it counts from the beginning if a person starts it
	return asSystemdSays(m.call(ctx, managerPath, managerInterface+".StartUnit", unit, "replace").Err)
}

// property is one of a unit that is made without a file.
type property struct {
	Name  string
	Value dbus.Variant
}

// command is one line of ExecStart.
type command struct {
	Path        string
	Arguments   []string
	MayNotStart bool
}

func (m *userManager) startOnce(ctx context.Context, unit string, e Engine, environment []string) error {
	_ = m.call(ctx, managerPath, managerInterface+".ResetFailedUnit", unit).Err
	const second = uint64(time.Second / time.Microsecond)
	line := e.line("engine", "run")
	for i, word := range line {
		line[i] = strings.ReplaceAll(word, "$", "$$") // systemd puts the values of variables in here too
	}
	properties := []property{ // the same as in unitText
		{"Description", dbus.MakeVariant("filebridge, which shows and copies files of your servers")},
		{"StartLimitIntervalUSec", dbus.MakeVariant(300 * second)},
		{"StartLimitBurst", dbus.MakeVariant(uint32(5))},
		{"Type", dbus.MakeVariant("exec")},
		{"Environment", dbus.MakeVariant(environment)},
		{"ExecStart", dbus.MakeVariant([]command{{e.Program, line, false}})},
		{"Restart", dbus.MakeVariant("on-failure")},
		{"RestartUSec", dbus.MakeVariant(5 * second)},
		{"RestartPreventExitStatus", dbus.MakeVariant(struct{ Codes, Signals []int32 }{[]int32{3}, []int32{}})},
		{"KillMode", dbus.MakeVariant("mixed")},
		{"TimeoutStopUSec", dbus.MakeVariant(90 * second)},
		{"CollectMode", dbus.MakeVariant("inactive-or-failed")},
	}
	others := []struct {
		Name       string
		Properties []property
	}{}
	start := func() error {
		return m.call(ctx, managerPath, managerInterface+".StartTransientUnit", unit, "fail", properties, others).Err
	}
	err := start()
	if !isThere(err) {
		return asSystemdSays(err)
	}
	active, sub, stateErr := m.state(ctx, unit)
	if stateErr != nil || sub != "auto-restart" {
		if active == "active" || active == "activating" { // somebody else has just started it
			return nil
		}
		return asSystemdSays(err)
	}
	// The last one has failed, and systemd is about to try it once more. The user has perhaps corrected something since, and does not wait for that.
	_ = m.call(ctx, managerPath, managerInterface+".StopUnit", unit, "replace").Err
	for end := time.Now().Add(forgetLimit); isThere(err) && time.Now().Before(end) && ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
		err = start()
	}
	return asSystemdSays(err)
}

// forgetLimit is how long systemd may need to forget a unit that has ended.
const forgetLimit = 5 * time.Second

// isThere reports whether systemd has not made a unit because there is one with this name.
func isThere(err error) bool {
	e, isAnswer := errors.AsType[dbus.Error](err)
	return isAnswer && e.Name == "org.freedesktop.systemd1.UnitExists"
}

func asSystemdSays(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("systemd did not start the engine: %w", err)
}

// state returns the two states of a unit, such as "active" and "running". The error is one of systemd itself if it does not know the unit.
func (m *userManager) state(ctx context.Context, unit string) (active, sub string, err error) {
	var path dbus.ObjectPath
	if err := m.call(ctx, managerPath, managerInterface+".GetUnit", unit).Store(&path); err != nil {
		return "", "", err
	}
	var values [2]dbus.Variant
	for i, name := range []string{"ActiveState", "SubState"} {
		if err := m.call(ctx, path, getProperty, unitInterface, name).Store(&values[i]); err != nil {
			return "", "", err
		}
	}
	active, _ = values[0].Value().(string)
	sub, _ = values[1].Value().(string)
	return active, sub, nil
}

// isAwaited reports whether systemd still has something to do with a unit. Its start can have to wait, such as for what else begins at the sign-in,
// and until then the unit is as inactive as one that has ended.
func (m *userManager) isAwaited(ctx context.Context, unit string) bool {
	var path dbus.ObjectPath
	var value dbus.Variant
	if m.call(ctx, managerPath, managerInterface+".GetUnit", unit).Store(&path) != nil || m.call(ctx, path, getProperty, unitInterface, "Job").Store(&value) != nil {
		return false
	}
	job, _ := value.Value().([]any)
	if len(job) == 0 {
		return false
	}
	number, isNumber := job[0].(uint32)
	return isNumber && number != 0
}

func (m *userManager) hasEnded(ctx context.Context, unit string) bool {
	if m.isAwaited(ctx, unit) { // asked first, or it could begin between the two questions
		return false
	}
	active, sub, err := m.state(ctx, unit)
	if err != nil {
		_, isAnswer := errors.AsType[dbus.Error](err)
		return isAnswer // it knows the unit no more
	}
	return active == "failed" || active == "inactive" || sub == "auto-restart"
}
