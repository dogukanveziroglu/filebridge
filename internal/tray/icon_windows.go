package tray

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// This file shows the icon with Shell_NotifyIcon. That wants a window, which nobody sees: the Explorer tells it what happens to the icon.

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	allowMessage     = user32.NewProc("ChangeWindowMessageFilterEx")
	appendMenu       = user32.NewProc("AppendMenuW")
	createIcon       = user32.NewProc("CreateIconFromResourceEx")
	createPopupMenu  = user32.NewProc("CreatePopupMenu")
	createWindow     = user32.NewProc("CreateWindowExW")
	defaultProcedure = user32.NewProc("DefWindowProcW")
	destroyIcon      = user32.NewProc("DestroyIcon")
	destroyMenu      = user32.NewProc("DestroyMenu")
	destroyWindow    = user32.NewProc("DestroyWindow")
	dispatchMessage  = user32.NewProc("DispatchMessageW")
	endMenu          = user32.NewProc("EndMenu")
	findWindow       = user32.NewProc("FindWindowW")
	getMessage       = user32.NewProc("GetMessageW")
	metricsForScale  = user32.NewProc("GetSystemMetricsForDpi")
	postMessage      = user32.NewProc("PostMessageW")
	postQuitMessage  = user32.NewProc("PostQuitMessage")
	registerClass    = user32.NewProc("RegisterClassExW")
	unregisterClass  = user32.NewProc("UnregisterClassW")
	registerMessage  = user32.NewProc("RegisterWindowMessageW")
	scaleOfWindow    = user32.NewProc("GetDpiForWindow")
	setForeground    = user32.NewProc("SetForegroundWindow")
	setTimer         = user32.NewProc("SetTimer")
	killTimer        = user32.NewProc("KillTimer")
	trackMenu        = user32.NewProc("TrackPopupMenuEx")
	knowsScales      = user32.NewProc("SetProcessDpiAwarenessContext")
	notifyIcon       = shell32.NewProc("Shell_NotifyIconW")
	placeOfIcon      = shell32.NewProc("Shell_NotifyIconGetRect")
)

const (
	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmSettingChange   = 0x001A
	wmContextMenu     = 0x007B
	wmDisplayChange   = 0x007E
	wmTimer           = 0x0113
	wmDPIChanged      = 0x02E0
	wmUser            = 0x0400
	ninSelect         = wmUser     // a click, or the space bar
	ninKeySelect      = wmUser + 1 // the enter key
	ninBalloonShow    = wmUser + 2
	ninBalloonHide    = wmUser + 3
	ninBalloonClick   = wmUser + 5 // NIN_BALLOONUSERCLICK: a click on a notification
	wmIcon            = 0x8000 + 1 // what the Explorer tells about the icon
	wmNews            = 0x8000 + 2 // Show was called
	wmNotice          = 0x8000 + 3 // and Tell

	nimAdd, nimModify, nimDelete, nimSetFocus, nimSetVersion = 0, 1, 2, 3, 4
	nifMessage, nifIcon, nifTip, nifShowTip                  = 0x01, 0x02, 0x04, 0x80
	nifInfo, niifNoSound, niifRespectQuietTime               = 0x10, 0x10, 0x80
	iconVersion                                              = 4

	mfGrayed, mfChecked, mfPopup, mfSeparator = 0x001, 0x008, 0x010, 0x800
	tpmRightButton, tpmReturns, tpmQuiet      = 0x002, 0x100, 0x080
	tpmAbove, tpmVertical                     = 0x020, 0x040 // the bottom of the menu is at the place, and what it must not hide is above or below it

	smallIconWidth = 49 // SM_CXSMICON
	usualScale     = 96
	eachScreen     = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2, which is -4

	// freshWait is how long a click waits for the names of new servers, before the menu opens with those that are known.
	freshWait = 120 * time.Millisecond
)

// tryAgain is how often an icon, or what is new about it, is offered to an Explorer that is busy. Tests have a shorter time.
var tryAgain = 2 * time.Second

// tellExplorer is Shell_NotifyIcon. Tests have an Explorer of their own.
var tellExplorer = func(what uintptr, d *iconData) bool {
	r, _, _ := notifyIcon.Call(what, uintptr(unsafe.Pointer(d)))
	return r != 0
}

// iconData is NOTIFYICONDATAW.
type iconData struct {
	size             uint32
	window           windows.HWND
	id, flags        uint32
	message          uint32
	icon             windows.Handle
	tip              [128]uint16
	state, stateMask uint32
	info             [256]uint16
	version          uint32
	infoTitle        [64]uint16
	infoFlags        uint32
	guid             windows.GUID
	balloon          windows.Handle
}

// identifier is NOTIFYICONIDENTIFIER.
type identifier struct {
	size   uint32
	window windows.HWND
	id     uint32
	guid   windows.GUID
}

// around is TPMPARAMS: what a menu must not hide.
type around struct {
	size                     uint32
	left, top, right, bottom int32
}

// windowClass is WNDCLASSEXW.
type windowClass struct {
	size, style                        uint32
	procedure                          uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background windows.Handle
	menu, name                         *uint16
	smallIcon                          windows.Handle
}

// windowName is that of the class of the window too.
const windowName = "filebridge icon"

const iconID = 1

type windowIcon struct {
	Options
	news chan struct{} // for a click that waits for a new view

	mu     sync.Mutex
	view   View
	notice *Notice // that the Explorer has not got yet
	tries  int     // how often it was too busy for it
	window windows.HWND

	// The rest belongs to the thread of the window.
	isThere bool
	picture picture // what the Explorer shows
	icon    windows.Handle
	tip     string
	isUp    bool // the menu
	isOver  bool
	isTired bool // no taskbar has come
}

// The timers of the window.
const (
	timerOffer = 1 + iota
	timerPatience
	timerNotice
)

type picture struct {
	mark    Mark
	size    int
	isLight bool // the taskbar
}

var noPlace = &NoPlaceError{Text: "No desktop with a taskbar is here, so nobody could see the icon."}

// NewIcon makes the icon of this system.
func NewIcon(o Options) (Icon, error) {
	return &windowIcon{Options: o, news: make(chan struct{}, 1)}, nil
}

// CanShow returns a NoPlaceError if nobody could see the icon here.
func CanShow(context.Context) error {
	if taskbar() == 0 {
		return noPlace
	}
	return nil
}

func taskbar() windows.HWND {
	w, _, _ := findWindow.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("Shell_TrayWnd"))), 0)
	return windows.HWND(w)
}

// Show implements Icon.
func (w *windowIcon) Show(v View) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.view = v
	select {
	case w.news <- struct{}{}:
	default:
	}
	if w.window != 0 {
		postMessage.Call(uintptr(w.window), wmNews, 0, 0)
	}
}

// Tell implements Icon.
func (w *windowIcon) Tell(n Notice) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.notice, w.tries = &n, 0
	if w.window != 0 {
		postMessage.Call(uintptr(w.window), wmNotice, 0, 0)
	}
}

// shows gives a notification to the Explorer. If that is not there, the notification waits for it, and if it is too busy, it is asked some more times.
func (w *windowIcon) shows() {
	w.mu.Lock()
	n := w.notice
	w.mu.Unlock()
	if n == nil || !w.isThere {
		return
	}
	d := iconData{flags: nifInfo, infoFlags: noticeFlags}
	fill(d.infoTitle[:], n.Title)
	fill(d.info[:], n.Text)
	isTaken := w.tell(nimModify, d)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tries++; w.notice != n { // another one has come, and its message too
		return
	}
	if isTaken || w.tries >= mostTries {
		w.notice = nil
		return
	}
	setTimer.Call(uintptr(w.window), timerNotice, uintptr(tryAgain.Milliseconds()), 0)
}

// noticeFlags are those of each notification: without a sound, and not in the first hour of somebody who is new to this Windows. heardNotice hears what the
// Explorer does with one. Both are for a test at a real desktop.
var (
	noticeFlags uint32 = niifNoSound | niifRespectQuietTime
	heardNotice        = func(what uintptr) {}
)

// mostTries is how often a notification is offered to an Explorer that is busy.
const mostTries = 5

// fill writes as much of a text as there is room for, and no half of a character. The last place is the end of the text.
func fill(room []uint16, text string) {
	letters := []rune(strings.ReplaceAll(text, "\x00", ""))
	for used := len(utf16.Encode(letters)); used >= len(room); used = len(utf16.Encode(letters)) {
		letters = append(letters[:max(0, len(letters)-2)], '…')
	}
	copy(room, utf16.Encode(letters))
}

func (w *windowIcon) now() View {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.view
}

// Run implements Icon.
func (w *windowIcon) Run(end <-chan struct{}) error {
	runtime.LockOSThread() // a window belongs to its thread
	defer runtime.UnlockOSThread()
	if knowsScales.Find() == nil { // a Windows of before 2017 does not have it, and Call would end the program there
		knowsScales.Call(eachScreen) // or Windows would draw everything small and make it larger
	}
	created, _, _ := registerMessage.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("TaskbarCreated"))))
	name := windows.StringToUTF16Ptr(windowName)
	class := windowClass{name: name, procedure: syscall.NewCallback(func(window, message, first, second uintptr) uintptr {
		return w.answer(window, message, first, second, created)
	})}
	class.size = uint32(unsafe.Sizeof(class))
	if r, _, err := registerClass.Call(uintptr(unsafe.Pointer(&class))); r == 0 {
		return fmt.Errorf("RegisterClassEx: %w", err)
	}
	// The class belongs to the process and its callback to this icon. The next icon needs its own callback.
	defer func() { unregisterClass.Call(uintptr(unsafe.Pointer(name)), 0) }()
	// Not one that is only for messages: those do not hear of a new taskbar.
	window, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, 0, 0)
	if window == 0 {
		return fmt.Errorf("CreateWindowEx: %w", err)
	}
	const allow = 1
	allowMessage.Call(window, created, allow, 0) // of an Explorer with fewer rights, if this program was started by an administrator
	w.mu.Lock()
	w.window = windows.HWND(window)
	w.mu.Unlock()
	if w.offer(); !w.isThere && w.Patience == 0 && taskbar() == 0 {
		destroyWindow.Call(window)
		return noPlace
	}
	if w.Patience > 0 && !w.isThere {
		setTimer.Call(window, timerPatience, uintptr(w.Patience.Milliseconds()), 0)
	}
	go func() {
		<-end
		postMessage.Call(window, wmClose, 0, 0)
	}()
	var message [12]uintptr // MSG is smaller
	for {
		if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&message[0])), 0, 0, 0); int32(r) <= 0 {
			break
		}
		dispatchMessage.Call(uintptr(unsafe.Pointer(&message[0])))
	}
	if w.isTired {
		return noPlace
	}
	return nil
}

// answer is what Windows calls for each message to the window.
func (w *windowIcon) answer(window, message, first, second, taskbarCreated uintptr) uintptr {
	switch message {
	case wmNews, wmDPIChanged, wmDisplayChange, wmSettingChange: // the scale or the colour of the taskbar can be another one
		w.update()
		return 0
	case wmNotice:
		w.shows()
		return 0
	case taskbarCreated: // the Explorer has crashed, or has come only now
		w.isThere, w.picture, w.tip = false, picture{}, ""
		w.offer()
		return 0
	case wmTimer:
		killTimer.Call(window, first)
		if first == timerNotice {
			w.shows()
			return 0
		}
		if first == timerPatience && !w.isThere { // as on a Windows without the Explorer
			w.isTired, w.isOver = true, true
			destroyWindow.Call(window)
			return 0
		}
		w.offer()
		return 0
	case wmIcon:
		switch second & 0xffff {
		case ninBalloonShow, ninBalloonHide:
			heardNotice(second & 0xffff)
		case ninBalloonClick:
			w.Asks.Told()
		case ninSelect, ninKeySelect, wmContextMenu:
			w.open(int32(int16(first&0xffff)), int32(int16(first>>16&0xffff)))
		}
		return 0
	case wmQueryEndSession:
		return 1 // it may end
	case wmClose, wmEndSession:
		if message == wmEndSession && first == 0 {
			return 0
		}
		if w.isOver = true; w.isUp {
			endMenu.Call() // and open goes on
			return 0
		}
		destroyWindow.Call(window)
		return 0
	case wmDestroy:
		w.tell(nimDelete, iconData{})
		w.mu.Lock()
		w.window = 0
		w.mu.Unlock()
		if w.icon != 0 {
			destroyIcon.Call(uintptr(w.icon))
		}
		postQuitMessage.Call(0)
		return 0
	}
	r, _, _ := defaultProcedure.Call(window, message, first, second)
	return r
}

func (w *windowIcon) tell(what uintptr, d iconData) bool {
	d.size, d.id = uint32(unsafe.Sizeof(d)), iconID
	if d.window = w.window; d.window == 0 {
		return false
	}
	return tellExplorer(what, &d)
}

// data has the picture and the tip of now.
func (w *windowIcon) data() (iconData, picture, string) {
	v := w.now()
	p := picture{v.Mark, iconSize(), isLight()}
	if p != w.picture || w.icon == 0 {
		if icon := p.icon(); icon != 0 {
			if w.icon != 0 {
				destroyIcon.Call(uintptr(w.icon)) // the Explorer has a copy
			}
			w.icon = icon
		}
	}
	d := iconData{flags: nifMessage | nifIcon | nifTip | nifShowTip, message: wmIcon, icon: w.icon}
	tip, err := windows.UTF16FromString(v.Tip)
	if err == nil {
		copy(d.tip[:len(d.tip)-1], tip)
	}
	return d, p, v.Tip
}

// offer gives the icon to the Explorer. If that is not there, it says so when it comes, and if it is only busy, it is asked again.
func (w *windowIcon) offer() {
	if w.isThere || w.isOver {
		return
	}
	d, p, tip := w.data()
	// An Explorer that was too slow for an answer can have taken it all the same.
	if !w.tell(nimAdd, d) && !w.tell(nimModify, d) {
		w.picture = p
		if taskbar() != 0 {
			setTimer.Call(uintptr(w.window), timerOffer, uintptr(tryAgain.Milliseconds()), 0)
		}
		return
	}
	w.isThere, w.picture, w.tip = true, p, tip
	killTimer.Call(uintptr(w.window), timerPatience) // whoever has come once is waited for without an end
	w.tell(nimSetVersion, iconData{version: iconVersion})
	w.Asks.Shown()
	w.shows()
}

func (w *windowIcon) update() {
	if !w.isThere {
		return
	}
	d, p, tip := w.data()
	if p == w.picture && tip == w.tip {
		return
	}
	w.picture, w.tip = p, tip
	if !w.tell(nimModify, d) { // the Explorer was too busy, and would go on saying what was so before
		w.isThere = false
		w.offer()
	}
}

// iconSize is how many points an icon in the taskbar has on each side, at the scale of the screen with the taskbar.
func iconSize() int {
	scale := uintptr(usualScale)
	if scaleOfWindow.Find() == nil {
		if s, _, _ := scaleOfWindow.Call(uintptr(taskbar())); s != 0 {
			scale = s
		}
	}
	if metricsForScale.Find() == nil {
		if size, _, _ := metricsForScale.Call(smallIconWidth, scale); size >= 16 && size <= 256 {
			return int(size)
		}
	}
	return 16
}

// isLight reports whether the taskbar has a light colour. Without a word about it, as before Windows 10 1903, it is dark.
func isLight() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	light, _, err := key.GetIntegerValue("SystemUsesLightTheme")
	return err == nil && light != 0
}

// icon draws the picture. It is black on a light taskbar, and white on a dark one.
func (p picture) icon() windows.Handle {
	ink := Draw(p.mark, p.size)
	drawn := image.NewNRGBA(image.Rect(0, 0, p.size, p.size))
	shade := byte(255)
	if p.isLight {
		shade = 0
	}
	for i, alpha := range ink {
		copy(drawn.Pix[4*i:], []byte{shade, shade, shade, alpha})
	}
	var data bytes.Buffer
	if err := png.Encode(&data, drawn); err != nil {
		return 0
	}
	const isIcon, version = 1, 0x00030000
	icon, _, _ := createIcon.Call(uintptr(unsafe.Pointer(&data.Bytes()[0])), uintptr(data.Len()), isIcon, version, uintptr(p.size), uintptr(p.size), 0)
	return windows.Handle(icon)
}

// open shows the menu at a place on the screen, and waits until it is closed. What is new meanwhile is in the next one.
func (w *windowIcon) open(x, y int32) {
	if w.isUp || w.isOver {
		return
	}
	w.isUp = true
	select {
	case <-w.news:
	default:
	}
	w.Asks.Opens()
	select {
	case <-w.news:
	case <-time.After(freshWait):
	}
	var ids []int32
	menu := newMenu(w.now().Lines, &ids)
	setForeground.Call(uintptr(w.window)) // or the menu would stay when somebody clicks elsewhere
	icon, keeps := identifier{window: w.window, id: iconID}, around{}
	icon.size, keeps.size = uint32(unsafe.Sizeof(icon)), uint32(unsafe.Sizeof(keeps))
	var keepsAt uintptr
	if failed, _, _ := placeOfIcon.Call(uintptr(unsafe.Pointer(&icon)), uintptr(unsafe.Pointer(&keeps.left))); failed == 0 && keeps.bottom > keeps.top {
		keepsAt = uintptr(unsafe.Pointer(&keeps))
	}
	chosen, _, _ := trackMenu.Call(menu, tpmRightButton|tpmReturns|tpmQuiet|tpmAbove|tpmVertical, uintptr(x), uintptr(y), uintptr(w.window), keepsAt)
	runtime.KeepAlive(&keeps)
	postMessage.Call(uintptr(w.window), 0, 0, 0) // for the same reason: https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-trackpopupmenuex
	destroyMenu.Call(menu)                       // with all menus in it
	w.isUp = false
	if w.isOver {
		destroyWindow.Call(uintptr(w.window))
		return
	}
	if chosen >= 1 && int(chosen) <= len(ids) {
		w.Asks.Click(ids[chosen-1])
	} else {
		w.tell(nimSetFocus, iconData{}) // for whoever uses only the keys
	}
}

// newMenu makes a menu of Windows. Its lines have their place in ids as numbers, because Windows has only 16 bits for them.
func newMenu(lines []Line, ids *[]int32) uintptr {
	menu, _, _ := createPopupMenu.Call()
	for _, l := range lines {
		var flags, id uintptr
		switch {
		case l.IsRule:
			appendMenu.Call(menu, mfSeparator, 0, 0)
			continue
		case l.Under != nil:
			flags, id = mfPopup, newMenu(l.Under, ids)
		default:
			*ids = append(*ids, l.ID)
			id = uintptr(len(*ids))
		}
		if l.IsOff {
			flags |= mfGrayed
		}
		if l.IsChecked {
			flags |= mfChecked
		}
		text, err := windows.UTF16PtrFromString(strings.ReplaceAll(l.Text, "&", "&&")) // one alone marks the letter behind it as a key
		if err == nil {
			appendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(text)))
		}
	}
	return menu
}
