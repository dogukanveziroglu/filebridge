package testdesktop

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	notifier     = "org.freedesktop.Notifications"
	notifierPath = dbus.ObjectPath("/org/freedesktop/Notifications")
)

// Notifier shows notifications, as the server of a desktop, to nobody. It can what a test says.
type Notifier struct {
	t    testing.TB
	conn *dbus.Conn
	can  []string

	mu    sync.Mutex
	last  uint32
	shown map[uint32]Told // by their number, in place of those before
	all   []Told
	stall chan struct{} // as long as it is open, nothing is answered
}

// Told is a notification as it has come.
type Told struct {
	App, Title, Text string
	Actions          []string
	Over             uint32 // the one whose place it has taken, or 0
	HasPicture       bool
}

// NewNotifier connects a server to the bus. Begin makes it that of the desktop.
func NewNotifier(t testing.TB, address string, can ...string) *Notifier {
	t.Helper()
	conn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	n := &Notifier{t: t, conn: conn, can: can, shown: map[uint32]Told{}}
	if err := conn.Export(notices{n}, notifierPath, notifier); err != nil {
		t.Fatal(err)
	}
	return n
}

// Begin takes the name that programs look for, and End gives it back.
func (n *Notifier) Begin() {
	n.t.Helper()
	if reply, err := n.conn.RequestName(notifier, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		n.t.Fatalf("there is another server: %v, %v", reply, err)
	}
}

// End see Begin.
func (n *Notifier) End() {
	n.t.Helper()
	if _, err := n.conn.ReleaseName(notifier); err != nil {
		n.t.Fatal(err)
	}
}

// Stall lets the server answer nothing until the returned function is called.
func (n *Notifier) Stall() (goOn func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	stall := make(chan struct{})
	n.stall = stall
	return sync.OnceFunc(func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.stall = nil
		close(stall)
	})
}

func (n *Notifier) waits() {
	n.mu.Lock()
	stall := n.stall
	n.mu.Unlock()
	if stall != nil {
		<-stall
	}
}

// All returns what has come so far.
func (n *Notifier) All() []Told {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.all)
}

// Shown is how many of them can be seen now.
func (n *Notifier) Shown() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.shown)
}

// Wait waits until so many have come, and returns the last one.
func (n *Notifier) Wait(many int) Told {
	n.t.Helper()
	for begin := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if all := n.All(); len(all) >= many {
			return all[len(all)-1]
		} else if time.Since(begin) > limit {
			n.t.Fatalf("only %d notifications have come, and not %d: %+v", len(all), many, all)
		}
	}
}

// Click is a click on the last one, and Close takes it away. Both tell its program so.
func (n *Notifier) Click() { n.says("ActionInvoked", "default") }

// Close see Click.
func (n *Notifier) Close() {
	n.says("NotificationClosed", uint32(2))
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.shown, n.last)
}

func (n *Notifier) says(signal string, what any) {
	n.t.Helper()
	n.mu.Lock()
	id := n.last
	n.mu.Unlock()
	if err := n.conn.Emit(notifierPath, notifier+"."+signal, id, what); err != nil {
		n.t.Fatal(err)
	}
}

// Number is that of the last notification.
func (n *Notifier) Number() uint32 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.last
}

// notices are what programs call.
type notices struct{ n *Notifier }

func (c notices) GetCapabilities() ([]string, *dbus.Error) { c.n.waits(); return c.n.can, nil }

func (c notices) Notify(app string, over uint32, _, title, text string, actions []string, hints map[string]dbus.Variant, _ int32) (uint32, *dbus.Error) {
	c.n.waits()
	c.n.mu.Lock()
	defer c.n.mu.Unlock()
	if _, isThere := c.n.shown[over]; !isThere {
		c.n.last++
		c.n.shown[c.n.last] = Told{}
		over = 0
	}
	picture, _ := hints["image-data"].Value().([]any) // width, height, bytes in a row, alpha, bits, channels, and the bytes
	told := Told{App: app, Title: title, Text: text, Actions: actions, Over: over}
	if len(picture) == 7 {
		height, _ := picture[1].(int32)
		row, _ := picture[2].(int32)
		bytes, _ := picture[6].([]byte)
		told.HasPicture = len(bytes) > 0 && len(bytes) == int(row*height)
	}
	c.n.shown[c.n.last] = told
	c.n.all = append(c.n.all, told)
	return c.n.last, nil
}
