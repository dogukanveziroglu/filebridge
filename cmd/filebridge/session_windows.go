package main

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmEndSession      = 0x0016 // the session ends, if its first value is not 0
	wmQueryEndSession = 0x0011
)

// windowClass is WNDCLASSEXW.
type windowClass struct {
	size, style                        uint32
	procedure                          uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background windows.Handle
	menu, name                         *uint16
	smallIcon                          windows.Handle
}

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	registerClass    = user32.NewProc("RegisterClassExW")
	createWindow     = user32.NewProc("CreateWindowExW")
	defaultProcedure = user32.NewProc("DefWindowProcW")
	getMessage       = user32.NewProc("GetMessageW")
	dispatchMessage  = user32.NewProc("DispatchMessageW")
)

// endWithSession calls stop when the user signs out or turns the computer off, and holds Windows up until ended is closed. Windows asks only
// programs with a window, and ends all others at once, as in a crash. So this one gets a window that is never shown. It has about 5 seconds: after
// that, Windows ends it all the same.
func endWithSession(stop func(), ended <-chan struct{}) error {
	result := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // a window belongs to its thread, which ends with this function
		answer := func(window, message, first, second uintptr) uintptr {
			switch message {
			case wmQueryEndSession:
				return 1 // it may end
			case wmEndSession:
				if first != 0 {
					stop()
					<-ended
				}
				return 0
			}
			r, _, _ := defaultProcedure.Call(window, message, first, second)
			return r
		}
		name := windows.StringToUTF16Ptr("filebridge engine")
		class := windowClass{procedure: syscall.NewCallback(answer), name: name}
		class.size = uint32(unsafe.Sizeof(class))
		if r, _, err := registerClass.Call(uintptr(unsafe.Pointer(&class))); r == 0 {
			result <- fmt.Errorf("RegisterClassEx: %w", err)
			return
		}
		// Not one that is only for messages, because Windows does not ask those.
		if r, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, 0, 0); r == 0 {
			result <- fmt.Errorf("CreateWindowEx: %w", err)
			return
		}
		result <- nil
		var message [12]uintptr // MSG is smaller
		for {
			if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&message[0])), 0, 0, 0); int32(r) <= 0 {
				return
			}
			dispatchMessage.Call(uintptr(unsafe.Pointer(&message[0])))
		}
	}()
	return <-result
}
