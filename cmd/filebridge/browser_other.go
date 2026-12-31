//go:build !unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// hasBrowser reports whether a browser can appear in front of the user, not at the other
// end of an SSH connection.
func hasBrowser(getenv func(string) string) bool { return getenv("SSH_CONNECTION") == "" }

// openCommand opens a file in the browser.
func openCommand(file string) *exec.Cmd {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", file)
}

// folderCommandTells is false, because the Explorer says 1 whatever has happened.
const folderCommandTells = false

// folderCommand opens a drive in the Explorer.
func folderCommand(place string) *exec.Cmd {
	return exec.Command(filepath.Join(os.Getenv("SystemRoot"), "explorer.exe"), place+`\`)
}

// trayHere is where an icon is on this computer.
const trayHere = "tray"

var getConsoleProcessList = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList")

// ownsWindow reports whether the window of this program closes with it, as after a start from the menu: then nobody can read there why it has ended.
func ownsWindow() bool {
	var ids [2]uint32
	n, _, _ := getConsoleProcessList.Call(uintptr(unsafe.Pointer(&ids[0])), uintptr(len(ids)))
	return n == 1 // only this one is in the window, and no shell
}
