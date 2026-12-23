//go:build !unix

package main

import "os/exec"

// hasBrowser reports whether a browser can appear in front of the user, not at the other
// end of an SSH connection.
func hasBrowser(getenv func(string) string) bool { return getenv("SSH_CONNECTION") == "" }

// openCommand opens a file in the browser.
func openCommand(file string) *exec.Cmd {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", file)
}
