//go:build !windows

package engine

import (
	"errors"
	"os"
	"syscall"
)

// isGone reports whether a process has certainly ended.
func isGone(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer process.Release()
	return errors.Is(process.Signal(syscall.Signal(0)), os.ErrProcessDone)
}
