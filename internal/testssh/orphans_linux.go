package testssh

import (
	"os/exec"
	"syscall"
)

// EndWithTests lets the system end a program that a test starts as soon as the tests are gone. It has to come
// before Start, and after anything else that changes c.SysProcAttr.
//
// When tests reach their time limit, panic or are killed, nothing of what they wanted to clean up is cleaned
// up. An engine or a server would then go on for ever. Only Linux can prevent that.
func EndWithTests(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.Pdeathsig = syscall.SIGKILL
}
