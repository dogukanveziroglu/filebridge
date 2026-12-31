//go:build linux || darwin

package main

import (
	"errors"

	"golang.org/x/sys/unix"
)

// takeLongLines turns off that a terminal collects a line before the program gets it, because it drops what is beyond 1,024
// characters on macOS and beyond 4,095 on Linux. Nobody but the program shows what is typed then.
func takeLongLines(fd int) (restore func(), err error) {
	before, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return nil, err
	}
	long := *before
	long.Lflag &^= unix.ICANON | unix.ECHO
	long.Cc[unix.VMIN], long.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, setTermios, &long); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, setTermios, before) }, nil
}

// hideTyping turns off that the terminal shows what somebody types, and forgets what was typed before.
func hideTyping(fd int) (restore func(), err error) {
	before, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return nil, err
	}
	hidden := *before
	hidden.Lflag &^= unix.ECHO
	hidden.Lflag |= unix.ICANON | unix.ISIG
	hidden.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(fd, setAndForget, &hidden); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, setTermios, before) }, nil
}

// waitForInput waits until something was typed. A read that has begun while the terminal collects no lines goes on like that when it
// collects them again, and does not hear of Ctrl+D. So none begins before. macOS does not wait here, and the read does.
func waitForInput(fd int) {
	for {
		_, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, -1)
		if !errors.Is(err, unix.EINTR) {
			return
		}
	}
}
