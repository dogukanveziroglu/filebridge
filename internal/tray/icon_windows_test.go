package tray

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fakeExplorer has room for one icon, and can be busy. Nothing of it can be seen.
type fakeExplorer struct {
	mu     sync.Mutex
	has    bool
	isBusy bool
	tip    string // that it shows
	// notices are the balloons that it has got.
	notices []string
}

func newFakeExplorer(t *testing.T) *fakeExplorer {
	if taskbar() == 0 {
		t.Skip("without a taskbar, the icon waits for one")
	}
	e := &fakeExplorer{}
	old, oldAgain := tellExplorer, tryAgain
	t.Cleanup(func() { tellExplorer, tryAgain = old, oldAgain })
	tryAgain = 50 * time.Millisecond
	tellExplorer = func(what uintptr, d *iconData) bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.isBusy || what == nimAdd && e.has || what != nimAdd && !e.has {
			return false
		}
		switch what {
		case nimAdd, nimModify:
			if e.has = true; d.flags&nifTip != 0 {
				e.tip = windows.UTF16ToString(d.tip[:])
			}
			if d.flags&nifInfo != 0 {
				e.notices = append(e.notices, windows.UTF16ToString(d.infoTitle[:])+": "+windows.UTF16ToString(d.info[:]))
			}
		case nimDelete:
			e.has = false
		}
		return true
	}
	return e
}

func (e *fakeExplorer) busy(is bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.isBusy = is
}

func (e *fakeExplorer) shows(t *testing.T, tip string) {
	t.Helper()
	for begin := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		e.mu.Lock()
		now := e.tip
		e.mu.Unlock()
		if now == tip {
			return
		}
		if time.Since(begin) > 10*time.Second {
			t.Fatalf("the Explorer shows %q and not %q", now, tip)
		}
	}
}

func says(mark Mark, tip string) View {
	return View{Mark: mark, Tip: tip, Lines: []Line{{ID: 1, Text: "a & b"}, {ID: 2, IsRule: true}, {ID: 3, Text: "More", Under: []Line{{ID: 4, Text: "x", IsOff: true}}}}}
}

// What an Explorer has not taken because it was busy is told once more. Otherwise the icon would say that all is well until something else happens. And
// everything that Windows has lent is given back: it has 10,000 handles for a program, and an icon can be there for months.
func TestExplorerThatIsBusy(t *testing.T) {
	e := newFakeExplorer(t)
	icon, err := NewIcon(Options{Patience: time.Second, Asks: Asks{Shown: func() {}}})
	if err != nil {
		t.Fatal(err)
	}
	icon.Show(says(MarkWell, "well"))
	end, ended := make(chan struct{}), make(chan error, 1)
	go func() { ended <- icon.Run(end) }()
	e.shows(t, "well")
	e.busy(true)
	icon.Show(says(MarkNeedsYou, "needs you"))
	time.Sleep(1500 * time.Millisecond) // longer than an icon waits for its first taskbar
	e.busy(false)
	e.shows(t, "needs you")

	// Every program can send messages to the window. None of these says that the icon shall go.
	window := uintptr(icon.(*windowIcon).window)
	created, _, _ := registerMessage.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("TaskbarCreated"))))
	for _, m := range [][3]uintptr{{created}, {wmTimer, timerPatience}, {wmTimer, 77}, {wmEndSession}, {wmIcon, ^uintptr(0), 5}, {0xffff, 1, 1}} {
		if ok, _, err := postMessage.Call(window, m[0], m[1], m[2]); ok == 0 {
			t.Errorf("the message %#x was not taken: %v", m[0], err)
		}
	}

	resources := user32.NewProc("GetGuiResources")
	count := func() (all uintptr) {
		for _, kind := range []uintptr{0, 1} { // GR_GDIOBJECTS and GR_USEROBJECTS
			n, _, _ := resources.Call(uintptr(windows.CurrentProcess()), kind)
			all += n
		}
		return all
	}
	var before uintptr
	for n := range 400 {
		if n == 20 {
			before = count()
		}
		tip := fmt.Sprint(n)
		icon.Show(says(Mark(n%5), tip))
		e.shows(t, tip)
		var ids []int32
		destroyMenu.Call(newMenu(says(MarkWell, "").Lines, &ids))
	}
	after := count()
	if t.Logf("%d handles after 20 pictures, and %d after 400", before, after); before == 0 || after > before+20 {
		t.Error("some of them are not given back")
	}
	close(end)
	if err := <-ended; err != nil || e.has {
		t.Errorf("the icon is still there: %v, %v", e.has, err)
	}
}

// A notification comes to the Explorer as it is, cut where the room ends, also if that was busy. A click on it comes to us.
func TestNoticeOnWindows(t *testing.T) {
	// Each window has a callback for its own icon, also when the process has shown one before.
	t.Run("first", testNoticeOnWindows)
	t.Run("again", testNoticeOnWindows)
}

func testNoticeOnWindows(t *testing.T) {
	e := newFakeExplorer(t)
	told := make(chan struct{}, 1)
	icon, err := NewIcon(Options{Patience: time.Second, Asks: Asks{Shown: func() {}, Told: func() { told <- struct{}{} }}})
	if err != nil {
		t.Fatal(err)
	}
	icon.Show(says(MarkWell, "well"))
	icon.Tell(Notice{"filebridge", "before the icon is there"})
	end, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		if err := icon.Run(end); err != nil {
			t.Error(err)
		}
	}()
	defer func() {
		close(end)
		<-ended
	}()
	waits := func(want string) {
		t.Helper()
		for begin := time.Now(); ; {
			e.mu.Lock()
			all := slices.Clone(e.notices)
			e.mu.Unlock()
			if len(all) > 0 && all[len(all)-1] == want {
				return
			}
			if time.Since(begin) > 10*time.Second {
				t.Fatalf("the Explorer has got %q and not %q", all, want)
			}
			select {
			case <-ended:
				t.Fatalf("the icon has ended before the Explorer got %q", want)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	waits("filebridge: before the icon is there")
	e.busy(true)
	icon.Tell(Notice{"filebridge", "a & b"})
	time.Sleep(80 * time.Millisecond)
	e.busy(false)
	waits("filebridge: a & b")
	icon.Tell(Notice{strings.Repeat("t", 70), strings.Repeat("😀", 200)})
	waits(strings.Repeat("t", 62) + "…: " + strings.Repeat("😀", 127) + "…")
	e.shows(t, "well")

	w := icon.(*windowIcon)
	w.mu.Lock()
	window := w.window
	w.mu.Unlock()
	postMessage.Call(uintptr(window), wmIcon, 0, ninBalloonClick)
	select {
	case <-told:
	case <-time.After(10 * time.Second):
		t.Error("a click on the notification does not come")
	}
}
