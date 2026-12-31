package nfsfront

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// macOS is the computer. Its programs are named with their full path: a folder in PATH can be in a volume, and the engine never asks its own mounts.
type macOS struct{}

const (
	mountProgram = "/sbin/mount_nfs"
	// usersLimit is how long somebody may look who uses a mount. The system asks each file that is open, and its server can be silent.
	usersLimit = 5 * time.Second
)

func thisComputer() computer { return macOS{} }

func (macOS) problem() error {
	if _, err := os.Stat(mountProgram); err != nil {
		return &wire.Error{Code: wire.CodeMountUnavailable, Message: "This Mac cannot show servers as folders, because " + mountProgram + " is missing. It is a part of macOS.",
			Details: &wire.Details{Missing: []string{mountProgram}}}
	}
	return nil
}

func (macOS) mount(ctx context.Context, from, at, options string) (said string, err error) {
	return run(ctx, mountProgram, "-o", options, from, at)
}

func (macOS) unmount(at string, force bool) error {
	how := 0
	if force {
		how = unix.MNT_FORCE
	}
	return unix.Unmount(at, how) // no program, which would first write everything to all disks and say a text for the error
}

func (macOS) isAlive(pid int) bool { return unix.Kill(pid, 0) == nil }

func (macOS) isMine(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func (m macOS) users(at string) []wire.Program {
	all, err := m.table()
	if err != nil {
		return nil
	}
	for i := len(all) - 1; i >= 0; i-- { // the one on top
		if volume.SamePlace(all[i].at, at) {
			return usersOf(all[i].number, usersLimit)
		}
	}
	return nil
}

func (m macOS) isWritten(at string) bool {
	all, err := m.table()
	if err != nil {
		return false
	}
	for i := len(all) - 1; i >= 0; i-- {
		if volume.SamePlace(all[i].at, at) {
			return isWrittenAt(all[i].number)
		}
	}
	return false
}

// opens are the questions of hasOpen.
var opens looks

// hasOpen implements computer. As long as there is no answer, the program still has it.
func (macOS) hasOpen(w writer) bool {
	is, ok := answerAbout(&opens, w.pid, func() bool {
		files, err := filesOf(w.pid)
		return err == nil && (w.fd == isMapped || slices.Contains(files, w.fd))
	})
	return is || !ok
}

// run runs a program of the system to its end, or to that of ctx, and returns what it writes.
func run(ctx context.Context, program string, args ...string) (said string, err error) {
	c := exec.CommandContext(ctx, program, args...)
	c.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	c.Dir = "/" // that of the engine can be in a volume
	c.WaitDelay = time.Second
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	return strings.TrimSpace(out.String()), err
}
