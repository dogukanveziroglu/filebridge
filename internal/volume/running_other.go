//go:build !windows

package volume

import (
	"errors"
	"os"
	"syscall"
)

// isRunning reports whether a program can still run. Where the system does not say it, each of them can.
func isRunning(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	defer process.Release()
	return !errors.Is(process.Signal(syscall.Signal(0)), os.ErrProcessDone)
}
