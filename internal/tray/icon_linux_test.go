package tray

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/testdesktop"
)

type bench struct {
	*testdesktop.Desktop
	icon    Icon
	clicks  chan int32
	opens   atomic.Int64
	shown   atomic.Int64
	told    atomic.Int64
	address string
	ended   chan error
	end     chan struct{}
	endBus  func()
}

func newBench(t *testing.T, patience time.Duration) *bench {
	address, endBus := testdesktop.StartBus(t)
	b := &bench{Desktop: testdesktop.New(t, address), clicks: make(chan int32, 9), ended: make(chan error, 1), end: make(chan struct{}), endBus: endBus, address: address}
	icon, err := NewIcon(Options{Patience: patience, Asks: Asks{
		Click: func(id int32) { b.clicks <- id }, Opens: func() { b.opens.Add(1) }, Press: func() { b.clicks <- -1 }, Shown: func() { b.shown.Add(1) }, Told: func() { b.told.Add(1) },
	}})
	if err != nil {
		t.Fatal(err)
	}
	b.icon = icon
	return b
}

func (b *bench) run() { go func() { b.ended <- b.icon.Run(b.end) }() }

func view(mark Mark, lines ...Line) View {
	return View{Mark: mark, Tip: "filebridge: something", Lines: lines}
}

func TestIconOnADesktop(t *testing.T) {
	b := newBench(t, 0)
	b.Begin()
	b.icon.Show(view(MarkWell, Line{ID: 1, Text: "a_b & c"}, Line{ID: 2, IsRule: true}, Line{ID: 3, Text: "More", Under: []Line{{ID: 4, Text: "x", IsOff: true}, {ID: 5, Text: "y", HasCheck: true, IsChecked: true}}}))
	b.run()
	b.Icon()
	if got := b.Text(); got != "a_b & c\n---\nMore\n  x\n  y\n" {
		t.Errorf("the menu is\n%s", got)
	}
	if y, _ := b.Find("y"); !y.IsChecked || y.ID != 5 {
		t.Errorf("y is %+v", y)
	}
	if b.Tip() != "filebridge: something" || b.Property("Status") != "Active" || b.Property("Menu") != menuPath || b.Property("ItemIsMenu") != true {
		t.Errorf("the icon says %q, %v, %v", b.Tip(), b.Property("Status"), b.Property("Menu"))
	}
	pictures, _ := b.Property("IconPixmap").([][]any)
	if len(pictures) != len(pictureSizes) || pictures[0][0] != int32(16) || len(pictures[0][2].([]byte)) != 4*16*16 || pictures[0][2].([]byte)[4*(8*16+8)] != 255 {
		t.Errorf("the picture is %v", pictures)
	}
	b.Click("y")
	if id := <-b.clicks; id != 5 {
		t.Errorf("a click on y was one on %d", id)
	}
	if err := b.ClickOn(77); err == nil {
		t.Error("a line that has never been there can be clicked")
	}

	// A menu that is open hears of every number at once, and one that is closed at most every ten seconds. It reads them when it opens.
	b.Open()
	count := func(n string, mark Mark) {
		b.icon.Show(view(mark, Line{ID: 1, Text: n}, Line{ID: 2, IsRule: true}, Line{ID: 3, Text: "More", Under: []Line{{ID: 5, Text: "y", HasCheck: true}}}))
	}
	count("1 %", MarkWell) // these are other lines
	b.Wait("the new menu", func() bool { return b.Heard("LayoutUpdated") == 1 })
	count("2 %", MarkWell)
	b.Wait("the new number", func() bool { return b.Heard("ItemsPropertiesUpdated") == 1 })
	b.Close()
	count("3 %", MarkAtWork)
	b.Wait("the new picture", func() bool { return b.Heard("NewIcon") == 1 })
	time.Sleep(50 * time.Millisecond)
	if n := b.Heard("ItemsPropertiesUpdated"); n != 1 {
		t.Errorf("a menu that nobody sees was told %d times about a number", n)
	}
	var anew bool
	if err := b.Call("AboutToShow", int32(0)).Store(&anew); err != nil || !anew || !strings.HasPrefix(b.Text(), "3 %\n") {
		t.Errorf("the menu opens with an old number: %v, %v\n%s", anew, err, b.Text())
	}
	if b.opens.Load() < 2 {
		t.Error("nobody hears that the menu opens")
	}
	close(b.end)
	if err := <-b.ended; err != nil {
		t.Error(err)
	}
	b.Wait("the end of the icon", func() bool { return len(b.Icons()) == 0 })
}

// Panels crash, and are started anew by their users.
func TestDesktopComesAndGoes(t *testing.T) {
	b := newBench(t, time.Minute)
	b.icon.Show(view(MarkWell, Line{ID: 1, Text: "one"}))
	b.run()
	time.Sleep(100 * time.Millisecond)
	for n := range 3 {
		b.Begin()
		b.Icon()
		b.End()
		b.icon.Show(view(MarkWell, Line{ID: int32(n + 2), Text: "another"}))
	}
	b.Begin()
	b.Icon()
	if got := b.Text(); got != "another\n" {
		t.Errorf("the menu is\n%s", got)
	}
	b.endBus() // the session ends
	if err := <-b.ended; err != nil {
		t.Error(err)
	}
}

// The bus of a user, and with it the icon, can outlive his desktop. The next one has an icon of its own.
func TestAnotherSignIn(t *testing.T) {
	b := newBench(t, time.Minute)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("DISPLAY", "")
	socket := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "wayland-0")
	begin := func(at time.Time) {
		t.Helper()
		if err := errors.Join(os.WriteFile(socket, nil, 0o600), os.Chtimes(socket, at, at)); err != nil {
			t.Fatal(err)
		}
		b.Begin()
	}
	signIn := time.Now().Add(-time.Hour)
	begin(signIn)
	b.run()
	b.Icon()
	b.End()
	begin(signIn) // only the panel
	b.Icon()
	b.End()
	begin(signIn.Add(time.Minute))
	isOver := func(b *bench) {
		t.Helper()
		select {
		case err := <-b.ended:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the icon of the last session is still there")
		}
	}
	isOver(b)

	// Without a next session, the icon does not wait for one that will never come, or that comes too late for the next icon.
	old := screenEvery
	screenEvery = 50 * time.Millisecond
	defer func() { screenEvery = old }()
	b = newBench(t, time.Minute)
	b.Begin()
	b.run()
	b.Icon()
	b.End() // the panel crashes
	select {
	case <-b.ended:
		t.Fatal("the icon goes with the panel")
	case <-time.After(5 * screenEvery):
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	isOver(b)
}

// An engine that was started outside of the session, such as over SSH, has its runtime file at another place. If it crashes, the icon stays all the same.
func TestCrashOfAnEngineElsewhere(t *testing.T) {
	b, _ := newCoreBench(t)
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	outside, err := home.Resolve("")
	if err == nil {
		err = outside.Create()
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	inside, errInside := home.Resolve("")
	if err := errors.Join(err, errInside); err != nil || inside.Runtime == outside.Runtime {
		t.Fatalf("%s and %s: %v", inside.Runtime, outside.Runtime, err)
	}
	b.Dirs = inside
	e := newEngine(t, outside)
	b.begin()
	b.shows("filebridge: nothing is on its way")
	e.CloseClientConnections()
	e.Close()
	b.shows("filebridge: not running")
	select {
	case <-b.ended:
		t.Error("the icon goes, as if somebody had ended the engine")
	case <-time.After(3 * staysFor):
	}
}

func TestNoTray(t *testing.T) {
	b := newBench(t, 0)
	var none *NoPlaceError
	if err := CanShow(t.Context()); !errors.As(err, &none) || !strings.Contains(err.Error(), "GNOME") {
		t.Errorf("a desktop without a tray: %v", err)
	}
	b.run()
	if err := <-b.ended; !errors.As(err, &none) || b.shown.Load() != 0 {
		t.Errorf("the icon says %v", err)
	}
	b.Begin()
	if err := CanShow(t.Context()); err != nil {
		t.Error(err)
	}
	b.endBus()
	if err := CanShow(t.Context()); !errors.As(err, &none) {
		t.Errorf("without a bus: %v", err)
	}

	// One that takes the call and never says anything.
	silent, err := net.Listen("unix", filepath.Join(t.TempDir(), "bus"))
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	old := busCall
	busCall = 100 * time.Millisecond
	defer func() { busCall = old }()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+silent.Addr().String())
	said := make(chan error, 1)
	go func() { said <- CanShow(context.Background()) }()
	select {
	case err := <-said:
		if !errors.As(err, &none) || none.HasDesktop {
			t.Errorf("a bus that never answers: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("a bus that never answers holds up whoever asks it")
	}
	busCall = old
	patient := newBench(t, 50*time.Millisecond)
	patient.run()
	if err := <-patient.ended; !errors.As(err, &none) {
		t.Errorf("after its time: %v", err)
	}
}

// Every program of the user can call the icon. It gets an error or nothing for what makes no sense, and the icon goes on.
func TestStrangeCalls(t *testing.T) {
	b := newBench(t, 0)
	b.Begin()
	b.icon.Show(view(MarkWell, Line{ID: 1, Text: "one"}, Line{ID: 2, Text: "off", IsOff: true}))
	b.run()
	b.Icon()
	nothing := dbus.MakeVariant("")
	for _, c := range []struct {
		method string
		args   []any
		isGood bool
	}{
		{"GetLayout", []any{int32(99), int32(-1), []string{}}, false},
		{"GetLayout", []any{int32(0), int32(-5), []string{"label"}}, true},
		{"GetLayout", []any{int32(0), int32(0), []string{}}, true},
		{"GetLayout", []any{"0"}, false},
		{"GetProperty", []any{int32(1), "label"}, true},
		{"GetProperty", []any{int32(1), "nothing"}, false},
		{"GetGroupProperties", []any{[]int32{1, 1, 99}, []string{}}, true},
		{"GetGroupProperties", []any{[]int32{}, []string{}}, true},
		{"Event", []any{int32(-1), "clicked", nothing, uint32(0)}, false},
		{"Event", []any{int32(1), "danced", nothing, uint32(0)}, true},
		{"EventGroup", []any{[]menuEvent{{1, "clicked", nothing, 0}, {99, "clicked", nothing, 0}}}, true},
		{"EventGroup", []any{[]menuEvent{{98, "clicked", nothing, 0}, {99, "clicked", nothing, 0}}}, false},
		{"AboutToShowGroup", []any{[]int32{0, 99}}, true},
		{"AboutToShow", []any{int32(99)}, true},
		{"Nothing", nil, false},
	} {
		if err := b.Call(c.method, c.args...).Err; (err == nil) != c.isGood {
			t.Errorf("%s%v: %v", c.method, c.args, err)
		}
	}
	if len(b.clicks) != 1 || <-b.clicks != 1 {
		t.Error("something else was clicked")
	}
	if b.Text() != "one\noff\n" {
		t.Error("the menu is gone")
	}
}

// Whoever reads the menu between a change and the news about it gets the new lines, with the number of the news.
func TestReadsBeforeTheNews(t *testing.T) {
	b := newBench(t, time.Minute)
	i := b.icon.(*item)
	i.Show(view(MarkWell, Line{ID: 1}))
	i.told, i.toldRev = i.view, i.revision
	i.Show(view(MarkWell, Line{ID: 2}))
	revision, all, err := menuMethods{i}.GetLayout(0, -1, nil)
	if err != nil || revision != i.toldRev+1 || len(all.Children) != 1 || !slices.Equal(all.Children[0].Value().(layout).Children, []dbus.Variant{}) {
		t.Errorf("got %d, %v, %v", revision, all, err)
	}

	// Before the news go out, the lines are the ones of before. A panel that has read the others has to hear of it, with a number that is newer.
	i.Show(view(MarkWell, Line{ID: 1}))
	conn, failed := connect(t.Context())
	if failed != nil {
		t.Fatal(failed)
	}
	defer conn.Close()
	b.Begin()
	i.tell(conn)
	b.Wait("the news", func() bool { return b.Heard("LayoutUpdated") == 1 })
	if again, _, _ := (menuMethods{i}).GetLayout(0, -1, nil); again <= revision {
		t.Errorf("other lines have the number %d, after %d", again, revision)
	}
	if anew, _ := (menuMethods{i}).AboutToShow(0); anew {
		t.Error("lines that were told have to be read once more")
	}
}
