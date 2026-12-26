//go:build !linux && !windows

package acceptance

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// awaitStopped waits until a process that has got SIGSTOP stands still. That can be a moment later.
func awaitStopped(pid int) error {
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		state, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			return err
		}
		if strings.HasPrefix(strings.TrimSpace(string(state)), "T") {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the process %d is still %q", pid, state)
		}
	}
}
