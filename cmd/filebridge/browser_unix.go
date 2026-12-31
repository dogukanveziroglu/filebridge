//go:build unix

package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	return withSession(exec.Command(program, file))
}

func withSession(c *exec.Cmd) *exec.Cmd {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return c
}

// folderCommandTells is whether the command below says with its exit code that nothing was opened.
const folderCommandTells = true

// folderCommand opens a folder in the file manager.
func folderCommand(place string) *exec.Cmd {
	if runtime.GOOS != "darwin" {
		return withSession(exec.Command("xdg-open", place))
	}
	if strings.EqualFold(filepath.Ext(place), ".app") || isPackage(place) { // macOS would start what is in it, and that comes from a server
		return withSession(exec.Command("open", "-R", place)) // shows it in the folder around it
	}
	return withSession(exec.Command("open", place))
}

// trayHere is where an icon is on this computer.
var trayHere = map[bool]string{true: "menu bar", false: "tray"}[runtime.GOOS == "darwin"]

// ownsWindow is for Windows, where a program can have a terminal that nobody else uses.
func ownsWindow() bool { return false }
