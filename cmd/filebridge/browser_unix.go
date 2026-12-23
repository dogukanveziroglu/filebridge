//go:build unix

package main

import (
	"os/exec"
	"runtime"
	"syscall"
)

// hasBrowser reports whether a browser can appear in front of the user. Over SSH, it would
// open on the wrong computer, and on Linux without a desktop, xdg-open may start a browser
// inside the terminal.
func hasBrowser(getenv func(string) string) bool {
	if getenv("SSH_CONNECTION") != "" {
		return false
	}
	return runtime.GOOS == "darwin" || getenv("DISPLAY") != "" || getenv("WAYLAND_DISPLAY") != ""
}

// openCommand opens a file in the browser. A session of its own protects the browser from
// Ctrl+C in this terminal.
func openCommand(file string) *exec.Cmd {
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	c := exec.Command(program, file)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return c
}
