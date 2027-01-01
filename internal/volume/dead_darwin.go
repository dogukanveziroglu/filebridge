package volume

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// macOS has no folder with the processes, but tells the same about them. The id of the start stays the same when somebody sets the clock.

func bootOfSystem() string {
	id, _ := unix.Sysctl("kern.bootsessionuuid")
	return id
}

func process(pid int) *unix.ExternProc {
	found, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(found.Proc.P_pid) != pid {
		return nil
	}
	return &found.Proc
}

func startInSystem(pid int) string {
	p := process(pid)
	if p == nil {
		return ""
	}
	return fmt.Sprintf("%d.%06d", p.P_starttime.Sec, p.P_starttime.Usec)
}

// isEndingInSystem reports whether a process is on its way out. One that waits for a mount of its own stays like that until the system gives
// the mount up.
func isEndingInSystem(pid int) bool {
	const exiting = 0x2000 // P_WEXIT
	p := process(pid)
	return p != nil && p.P_flag&exiting != 0
}
