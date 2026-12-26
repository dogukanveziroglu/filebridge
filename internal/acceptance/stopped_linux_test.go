package acceptance

import (
	"errors"

	"golang.org/x/sys/unix"
)

// awaitStopped waits until no thread of a process that has got SIGSTOP runs any more. That can be a moment later.
func awaitStopped(pid int) error {
	for {
		// The system says that once all of them stand still. It leaves the end of the process to whoever has started it.
		if err := unix.Waitid(unix.P_PID, pid, nil, unix.WSTOPPED|unix.WNOWAIT, nil); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
