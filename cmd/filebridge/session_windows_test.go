package main

import (
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows tells every window that the session ends, and waits for the answer.
func TestEndOfTheSessionOnWindows(t *testing.T) {
	stopped, ended := make(chan struct{}), make(chan struct{})
	if err := endWithSession(func() { close(stopped) }, ended); err != nil {
		t.Fatal(err)
	}
	name := windows.StringToUTF16Ptr("filebridge engine")
	window, _, err := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(name)), 0)
	if window == 0 {
		t.Fatal(err)
	}
	if r, _, _ := user32.NewProc("IsWindowVisible").Call(window); r != 0 {
		t.Error("everybody can see the window")
	}
	send := user32.NewProc("SendMessageW")
	if r, _, _ := send.Call(window, wmQueryEndSession, 0, 0); r != 1 {
		t.Errorf("the engine does not let the session end: %d", r)
	}
	send.Call(window, wmEndSession, 0, 0) // another program has said no
	select {
	case <-stopped:
		t.Error("it stops although the session goes on")
	default:
	}
	answered := make(chan struct{})
	go func() {
		send.Call(window, wmEndSession, 1, 0)
		close(answered)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the engine does not hear of it")
	}
	select {
	case <-answered:
		t.Error("Windows does not wait for the end of the engine")
	case <-time.After(200 * time.Millisecond):
	}
	close(ended)
	select {
	case <-answered:
	case <-time.After(10 * time.Second):
		t.Error("Windows waits although the engine has ended")
	}
}
