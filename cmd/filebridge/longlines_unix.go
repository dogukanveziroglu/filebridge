//go:build linux || darwin

package main

import "golang.org/x/sys/unix"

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
