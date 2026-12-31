//go:build unix

package autostart

import (
	"os/exec"
	"syscall"
)

// startAlone starts a program that hears nothing of what is typed into this terminal, nor of its end.
func startAlone(command *exec.Cmd) error {
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return command.Start()
}
