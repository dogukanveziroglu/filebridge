package nfsfront

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// macOS is the computer. Its programs are named with their full path: a folder in PATH can be in a volume, and the engine never asks its own mounts.
type macOS struct{}

const (
	mountProgram = "/sbin/mount_nfs"
	usersProgram = "/usr/sbin/lsof"
	// usersLimit is how long that one may look. It asks the mount too, and a server can be silent.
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

func (macOS) users(at string) []wire.Program {
	ctx, cancel := context.WithTimeout(context.Background(), usersLimit)
	defer cancel()
	// "+f" takes the path for that of a file system, "+c0" gives the whole names, and "-Fpc" is made for programs. If a program has something open at another
	// server that does not answer, this does not end either, nor does fuser (tried). Then nobody can say who it is.
	said, _ := run(ctx, usersProgram, "-w", "-n", "-P", "+c0", "-Fpc", "+f", "--", at) // the code is 1 if one thing of all was not found
	return programsIn(said)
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
