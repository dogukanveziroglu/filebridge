// Package testdesktop is the side of a desktop that shows icons, for tests.
package testdesktop

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	findWindow    = user32.NewProc("FindWindowW")
	isVisible     = user32.NewProc("IsWindowVisible")
	itemCount     = user32.NewProc("GetMenuItemCount")
	itemRectangle = user32.NewProc("GetMenuItemRect")
	itemState     = user32.NewProc("GetMenuState")
	itemText      = user32.NewProc("GetMenuStringW")
	mouse         = user32.NewProc("mouse_event")
	postMessage   = user32.NewProc("PostMessageW")
	sendMessage   = user32.NewProc("SendMessageW")
	setCursor     = user32.NewProc("SetCursorPos")
	subMenu       = user32.NewProc("GetSubMenu")
	knowsScales   = user32.NewProc("SetProcessDpiAwarenessContext")
	iconRectangle = shell32.NewProc("Shell_NotifyIconGetRect")
)

const (
	byPlace   = 0x400
	menuClass = "#32768"
	getMenu   = 0x01E1 // MN_GETHMENU
	keyDown   = 0x0100
	escape    = 0x1B
)

type rectangle struct{ left, top, right, bottom int32 }

type identifier struct { // NOTIFYICONIDENTIFIER
	size   uint32
	window windows.HWND
	id     uint32
	guid   windows.GUID
}

type explorer struct{ t testing.TB }

// Here returns the desktop of this computer.
func Here(t testing.TB) Side {
	knowsScales.Call(^uintptr(3)) // or the places of the lines are those of another scale
	return explorer{t}
}

func window(class string) uintptr {
	w, _, _ := findWindow.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(class))), 0)
	return w
}

// place is where the Explorer has the icon.
func (explorer) place() (r rectangle, isThere bool) {
	i := identifier{window: windows.HWND(window("filebridge icon")), id: 1}
	if i.window == 0 {
		return r, false
	}
	i.size = uint32(unsafe.Sizeof(i))
	result, _, _ := iconRectangle.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&r)))
	return r, result == 0
}

func (e explorer) HasIcon() bool {
	_, isThere := e.place()
	return isThere
}

// bringOut puts the icon beside the clock. Windows 11 shows each new one only behind the small arrow, until somebody drags it out.
func bringOut() {
	const settings = `Control Panel\NotifyIconSettings`
	all, err := registry.OpenKey(registry.CURRENT_USER, settings, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return // an older one
	}
	defer all.Close()
	names, _ := all.ReadSubKeyNames(-1)
	for _, name := range names {
		key, err := registry.OpenKey(all, name, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			continue
		}
		program, _, _ := key.GetStringValue("ExecutablePath")
		if isOut, _, _ := key.GetIntegerValue("IsPromoted"); isOut == 0 && strings.HasSuffix(strings.ToLower(program), `\filebridge.exe`) {
			_ = key.SetDWordValue("IsPromoted", 1)
			time.Sleep(2 * time.Second)
		}
		key.Close()
	}
}

// open clicks the icon and waits for the menu.
func (e explorer) open() (menu uintptr, err error) {
	bringOut()
	r, isThere := e.place()
	if !isThere {
		return 0, errors.New("there is no icon")
	}
	click((r.left+r.right)/2, (r.top+r.bottom)/2)
	if menu, err = e.waits(3 * time.Second); err == nil {
		return menu, nil
	}
	e.t.Logf("a click at %v opens no menu, so the window of the icon is told of one", r)
	at := uintptr(uint32(r.top)<<16 | uint32(r.left)&0xffff)
	postMessage.Call(window("filebridge icon"), 0x8001, at, 1<<16|0x400)
	return e.waits(10 * time.Second)
}

func click(x, y int32) {
	setCursor.Call(uintptr(x), uintptr(y))
	time.Sleep(100 * time.Millisecond)
	mouse.Call(2, 0, 0, 0, 0)
	mouse.Call(4, 0, 0, 0, 0)
}

func (explorer) waits(limit time.Duration) (menu uintptr, err error) {
	for begin := time.Now(); time.Since(begin) < limit; time.Sleep(20 * time.Millisecond) {
		w := window(menuClass)
		if is, _, _ := isVisible.Call(w); w != 0 && is != 0 {
			if menu, _, _ = sendMessage.Call(w, getMenu, 0, 0); menu != 0 {
				time.Sleep(200 * time.Millisecond) // it can still be fading in
				return menu, nil
			}
		}
	}
	return 0, errors.New("the menu does not open")
}

func (explorer) close() {
	for range 5 { // one for each menu below another one
		w := window(menuClass)
		if is, _, _ := isVisible.Call(w); w == 0 || is == 0 {
			return
		}
		postMessage.Call(w, keyDown, escape, 0)
		time.Sleep(100 * time.Millisecond)
	}
}

type line struct {
	text  string
	isOff bool
	under uintptr
}

func lines(menu uintptr) (all []line) {
	count, _, _ := itemCount.Call(menu)
	for i := range count {
		var text [300]uint16
		itemText.Call(menu, i, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)), byPlace)
		state, _, _ := itemState.Call(menu, i, byPlace)
		under, _, _ := subMenu.Call(menu, i)
		l := line{text: strings.ReplaceAll(windows.UTF16ToString(text[:]), "&&", "&"), isOff: state&3 != 0, under: under}
		if under == 0 && state&0x800 != 0 {
			l.text = "---"
		}
		all = append(all, l)
	}
	return all
}

func (e explorer) Text() string {
	menu, err := e.open()
	if err != nil {
		return "the menu cannot be read: " + err.Error()
	}
	defer e.close()
	var b strings.Builder
	var write func(menu uintptr, before string)
	write = func(menu uintptr, before string) {
		for _, l := range lines(menu) {
			b.WriteString(before + l.text + "\n")
			if l.under != 0 {
				write(l.under, before+"  ")
			}
		}
	}
	write(menu, "")
	return b.String()
}

// Click uses the mouse, as a person does.
func (e explorer) Click(words ...string) error {
	menu, err := e.open()
	if err != nil {
		return err
	}
	defer e.close()
	for _, word := range words {
		found := false
		for i, l := range lines(menu) {
			if l.text != word || l.isOff {
				continue
			}
			var r rectangle
			if ok, _, err := itemRectangle.Call(0, menu, uintptr(i), uintptr(unsafe.Pointer(&r))); ok == 0 {
				return fmt.Errorf("where is %q: %w", word, err)
			}
			click((r.left+r.right)/2, (r.top+r.bottom)/2)
			time.Sleep(700 * time.Millisecond) // a menu below this one opens
			menu, found = l.under, true
			break
		}
		if !found {
			return fmt.Errorf("nobody can click %q", word)
		}
	}
	return nil
}

func (e explorer) Picture(file string) {
	if _, err := e.open(); err != nil {
		e.t.Logf("a picture without a menu: %v", err)
	}
	defer e.close()
	time.Sleep(time.Second)
	Screenshot(e.t, file)
}

// Screenshot captures the desktop as it is. A click to open the menu can dismiss a notification.
func Screenshot(t testing.TB, file string) {
	code := `Add-Type -AssemblyName System.Drawing, System.Windows.Forms; $s = [System.Windows.Forms.SystemInformation]::VirtualScreen; ` +
		`$b = New-Object System.Drawing.Bitmap $s.Width, $s.Height; $g = [System.Drawing.Graphics]::FromImage($b); ` +
		`$g.CopyFromScreen($s.Left, $s.Top, 0, 0, $b.Size); $b.Save('` + file + `')`
	if out, err := exec.Command("powershell", "-NoProfile", "-Command", code).CombinedOutput(); err != nil {
		t.Logf("no picture: %v: %s", err, out)
	}
}
