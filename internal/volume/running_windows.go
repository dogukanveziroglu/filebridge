package volume

import (
	"errors"

	"golang.org/x/sys/windows"
)

// isRunning reports whether a program can still run. Without the right to look at it, it can.
func isRunning(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return !errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	r, _ := windows.WaitForSingleObject(h, 0) // somebody can still have a handle to one that has ended
	return r != windows.WAIT_OBJECT_0
}
