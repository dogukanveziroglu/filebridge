// Package testdesktop is the side of a desktop that shows icons in its tray, for tests. It has a bus of its own, so it never says anything to the
// desktop of whoever runs the tests.
package testdesktop

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	watcher = "org.kde.StatusNotifierWatcher"
	itemI   = "org.kde.StatusNotifierItem"
	menuI   = "com.canonical.dbusmenu"
	limit   = 15 * time.Second
)

type side struct{ *Desktop }

// Here returns the desktop of this computer.
func Here(t testing.TB) Side {
	address, _ := StartBus(t)
	d := New(t, address)
	d.Begin()
	return side{d}
}

func (s side) HasIcon() bool { return len(s.Icons()) > 0 }

func (s side) Text() string {
	s.Open()
	defer s.Close()
	return s.Desktop.Text()
}

func (s side) Click(words ...string) error {
	lines := s.Open()
	defer s.Close()
	for n, word := range words {
		i := slices.IndexFunc(lines, func(l Line) bool { return l.Label == word })
		if i < 0 || lines[i].IsOff {
			return fmt.Errorf("nobody can click %q", words)
		}
		if n == len(words)-1 {
			return s.ClickOn(lines[i].ID)
		}
		lines = lines[i].Under
	}
	return nil
}

func (side) Picture(string) {}

// StartBus starts a bus for this test and leads this process to it. It returns its address, and what ends it, as the end of a session does.
func StartBus(t testing.TB) (address string, end func()) {
	t.Helper()
	program, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(config, fmt.Appendf(nil, `<busconfig>
  <type>session</type>
  <listen>unix:path=%s</listen>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>`, dbus.EscapeBusAddressValue(filepath.Join(dir, "bus"))), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "--config-file="+config, "--nofork", "--print-address")
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // or it stays if the tests run out of time
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	end = sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	t.Cleanup(end)
	address, err = bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the bus has not started: %v", err)
	}
	address = strings.TrimSpace(address)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
	return address, end
}

// Line is a line of a menu as a desktop reads it.
type Line struct {
	ID        int32
	Label     string // as it is shown: without the signs for keys
	IsRule    bool
	IsOff     bool
	IsChecked bool
	Under     []Line
}

// Desktop is a watcher and a host in one.
type Desktop struct {
	t       testing.TB
	conn    *dbus.Conn
	signals chan *dbus.Signal

	mu    sync.Mutex
	items []string // the names under which icons have come
	heard map[string]int
}

// New connects a desktop to the bus. It has no tray before Begin.
func New(t testing.TB, address string) *Desktop {
	t.Helper()
	conn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	d := &Desktop{t: t, conn: conn, signals: make(chan *dbus.Signal, 256), heard: map[string]int{}}
	d.must(conn.Export(d, "/StatusNotifierWatcher", watcher))
	for _, i := range []string{itemI, menuI} {
		d.must(conn.AddMatchSignal(dbus.WithMatchInterface(i)))
	}
	conn.Signal(d.signals)
	go func() {
		for s := range d.signals {
			d.mu.Lock()
			d.heard[s.Name[strings.LastIndex(s.Name, ".")+1:]]++
			d.mu.Unlock()
		}
	}()
	return d
}

func (d *Desktop) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

// RegisterStatusNotifierItem is what an icon calls.
func (d *Desktop) RegisterStatusNotifierItem(name string, sender dbus.Sender) *dbus.Error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.items = append(d.items, name)
	return nil
}

// Begin opens the tray, and End takes it away, as a panel that ends. The icons in it are forgotten.
func (d *Desktop) Begin() {
	d.t.Helper()
	if reply, err := d.conn.RequestName(watcher, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		d.t.Fatalf("there is another desktop: %v, %v", reply, err)
	}
}

// End takes the tray away.
func (d *Desktop) End() {
	d.t.Helper()
	_, err := d.conn.ReleaseName(watcher)
	d.must(err)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.items = nil
}

// Heard is how often a signal has come, such as "NewIcon".
func (d *Desktop) Heard(signal string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.heard[signal]
}

// Icons returns the names of all icons that are there.
func (d *Desktop) Icons() []string {
	d.mu.Lock()
	all := append([]string(nil), d.items...)
	d.mu.Unlock()
	var there []string
	for _, name := range all {
		var is bool
		if d.conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, name).Store(&is) == nil && is {
			there = append(there, name)
		}
	}
	return there
}

// Wait waits until what is true, and fails with what is there otherwise.
func (d *Desktop) Wait(what string, is func() bool) {
	d.t.Helper()
	for begin := time.Now(); !is(); time.Sleep(10 * time.Millisecond) {
		if time.Since(begin) > limit {
			d.t.Fatalf("%s has not come. Icons: %q\n%s", what, d.Icons(), d.Text())
		}
	}
}

// Icon waits for the only icon and returns its name.
func (d *Desktop) Icon() string {
	d.t.Helper()
	var all []string
	d.Wait("the icon", func() bool { all = d.Icons(); return len(all) == 1 })
	return all[0]
}

// Property returns one of the icon, or nil.
func (d *Desktop) Property(name string) any {
	all := d.Icons()
	if len(all) == 0 {
		return nil
	}
	v, err := d.conn.Object(all[0], "/StatusNotifierItem").GetProperty(itemI + "." + name)
	if err != nil {
		return nil
	}
	return v.Value()
}

// Tip is what stands beside the icon.
func (d *Desktop) Tip() string {
	v, _ := d.Property("ToolTip").([]any)
	if len(v) != 4 {
		return ""
	}
	return fmt.Sprint(v[2], ": ", v[3])
}

// Call calls a method of the menu.
func (d *Desktop) Call(method string, args ...any) *dbus.Call {
	all := d.Icons()
	if len(all) == 0 {
		return &dbus.Call{Err: fmt.Errorf("there is no icon")}
	}
	return d.conn.Object(all[0], "/MenuBar").Call(menuI+"."+method, 0, args...)
}

// Open does what a desktop does when somebody opens the menu, and returns the lines that he sees.
func (d *Desktop) Open() []Line {
	_ = d.Call("AboutToShow", int32(0))
	_ = d.Call("Event", int32(0), "opened", dbus.MakeVariant(""), uint32(0))
	return d.Menu()
}

// Close closes the menu.
func (d *Desktop) Close() { _ = d.Call("Event", int32(0), "closed", dbus.MakeVariant(""), uint32(0)) }

// Menu reads the menu as it is.
func (d *Desktop) Menu() []Line {
	var revision uint32
	var all struct {
		ID         int32
		Properties map[string]dbus.Variant
		Children   []dbus.Variant
	}
	if err := d.Call("GetLayout", int32(0), int32(-1), []string{}).Store(&revision, &all); err != nil {
		return nil
	}
	return d.lines(all.Children)
}

func (d *Desktop) lines(children []dbus.Variant) (all []Line) {
	for _, c := range children {
		parts, _ := c.Value().([]any)
		if len(parts) != 3 {
			d.t.Errorf("a line is no line: %v", c)
			continue
		}
		p := parts[1].(map[string]dbus.Variant)
		l := Line{ID: parts[0].(int32), Under: d.lines(parts[2].([]dbus.Variant))}
		label, _ := p["label"].Value().(string)
		l.Label = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(label, "__", "\x00"), "_", ""), "\x00", "_")
		l.IsRule = p["type"].Value() == "separator"
		l.IsOff = p["enabled"].Value() == false
		l.IsChecked = p["toggle-state"].Value() == int32(1)
		if (len(l.Under) > 0) != (p["children-display"].Value() == "submenu") {
			d.t.Errorf("%q has %d lines under it, and says %v", l.Label, len(l.Under), p["children-display"])
		}
		all = append(all, l)
	}
	return all
}

// Text is the menu as it is, one line below the other.
func (d *Desktop) Text() string {
	var b strings.Builder
	var write func(lines []Line, before string)
	write = func(lines []Line, before string) {
		for _, l := range lines {
			if l.IsRule {
				l.Label = "---"
			}
			fmt.Fprintf(&b, "%s%s\n", before, l.Label)
			write(l.Under, before+"  ")
		}
	}
	write(d.Menu(), "")
	return b.String()
}

// Find returns the line with a text, wherever it is in the menu.
func (d *Desktop) Find(label string) (found Line, isThere bool) {
	var look func(lines []Line)
	look = func(lines []Line) {
		for _, l := range lines {
			if l.Label == label && !isThere {
				found, isThere = l, true
			}
			look(l.Under)
		}
	}
	look(d.Menu())
	return found, isThere
}

// Click waits for a line with this text and clicks it.
func (d *Desktop) Click(label string) {
	d.t.Helper()
	var l Line
	d.Wait("the line "+label, func() (is bool) { l, is = d.Find(label); return is && !l.IsOff })
	d.must(d.ClickOn(l.ID))
}

// ClickOn clicks the line with a number.
func (d *Desktop) ClickOn(id int32) error {
	return d.Call("Event", id, "clicked", dbus.MakeVariant(int32(0)), uint32(0)).Err
}
