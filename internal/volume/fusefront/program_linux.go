package fusefront

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// booted is when this computer was started. It is found out once: with the clock of each moment, a program would have another start after
// somebody has set the clock, and would be another program.
var booted = sync.OnceValue(func() time.Time {
	var since unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &since); err != nil {
		return time.Time{}
	}
	return time.Now().Round(0).Add(-time.Duration(since.Nano()))
})

// tick is the unit of the times in /proc, on every computer.
const tick = 10 * time.Millisecond

// who returns the program that has made a request. The kernel names one thread of it, or 0 if it is in a container that nobody can look
// into from here.
func who(ctx context.Context) volume.Program {
	caller, ok := fuse.FromContext(ctx)
	if !ok {
		return volume.Program{}
	}
	return programOf(caller.Pid)
}

func programOf(thread uint32) volume.Program {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", thread))
	if thread == 0 || err != nil {
		return volume.Program{}
	}
	_, rest, _ := strings.Cut(string(status), "\nTgid:\t")
	text, _, _ := strings.Cut(rest, "\n")
	pid, _ := strconv.Atoi(text)
	begun, err := strconv.ParseInt(stat(uint32(pid), 22), 10, 64)
	if pid == 0 || err != nil || booted().IsZero() {
		return volume.Program{}
	}
	return volume.Program{PID: pid, Start: booted().Add(time.Duration(begun) * tick)}
}

// isEnded reports whether a thread is just ending because of a signal, and closes its files for that reason. false also if nobody can say.
func isEnded(thread uint32) bool {
	code, _ := strconv.Atoi(stat(thread, 52))
	return isExiting(thread) && code&0x7f != 0
}

// isExiting reports whether a thread is just ending, for whatever reason.
func isExiting(thread uint32) bool {
	const exiting = 0x4 // PF_EXITING
	flags, _ := strconv.ParseUint(stat(thread, 9), 10, 64)
	return flags&exiting != 0
}

// stat returns a field of /proc/<number>/stat, counted from 1 as in its manual, or nothing.
func stat(number uint32, field int) string {
	text, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", number))
	// The second one is the name of the program, in which everything can be.
	end := strings.LastIndexByte(string(text), ')')
	all := strings.Fields(string(text[end+1:]))
	if field-3 >= len(all) {
		return ""
	}
	return all[field-3]
}
