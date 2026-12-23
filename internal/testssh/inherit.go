package testssh

import (
	"os"
	"os/exec"
	"runtime"
)

// InheritNothing keeps the connections of this process out of a program that a test starts. It has to come
// before Start.
//
// On macOS, Go accepts a connection first and says a moment later that programs must not inherit it
// (internal/poll/sys_cloexec.go). A program that is started in between has the connection too. If a server
// of the test then closes it, nothing happens, and its client waits for an answer for minutes.
func InheritNothing(c *exec.Cmd) {
	if runtime.GOOS == "darwin" {
		closeOthers(c)
	}
}

// closeOthers makes the program begin with its standard input and output only.
func closeOthers(c *exec.Cmd) {
	c.ExtraFiles = make([]*os.File, 4093) // the number of a nil is closed in the program
}
