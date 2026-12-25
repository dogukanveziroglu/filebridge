//go:build !linux

package testssh

import "os/exec"

// EndWithTests does nothing here, see the one for Linux.
func EndWithTests(*exec.Cmd) {}
