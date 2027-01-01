package desktop

import (
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// isDangerous is for Windows, which knows it itself.
func isDangerous(string) bool { return false }

// Booted names the last start of this computer. "": nobody knows.
func Booted() string {
	id, _ := unix.Sysctl("kern.bootsessionuuid")
	return id
}

func openUsual(on Session, file string) error { return run(on, "“"+filepath.Base(file)+"”", file) }

// openText opens a file in the program for texts, which is TextEdit if the user has chosen no other one.
func openText(on Session, file string) error { return run(on, "the text editor", "-t", file) }

func showFolder(on Session, file string) error { return run(on, "the folder", "-R", file) }

// run asks the system to open something. Its programs are children of launchd and not of this one.
func run(on Session, what string, args ...string) error {
	c := exec.Command("/usr/bin/open", args...)
	c.Env = environment(on)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return start(c, what)
}
