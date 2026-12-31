//go:build !unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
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
