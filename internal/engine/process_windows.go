package engine

import (
	"errors"

	"golang.org/x/sys/windows"
)

// isGone reports whether a process has certainly ended. Windows keeps one as long as somebody has it open, and knows nothing of all others.
func isGone(pid int) bool {
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer func() { _ = windows.CloseHandle(process) }()
	state, err := windows.WaitForSingleObject(process, 0)
	return err == nil && state == windows.WAIT_OBJECT_0
}
