//go:build unix

package engine

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"syscall"
)

// noDump keeps the memory of the engine out of files, because all secrets are in it. If core_pattern names a program for
// crash reports, Linux gives it the memory in spite of a limit of 0, but not with a limit of 1 (fs/coredump.c). No dump is
// that small.
var noDump = func() (limit syscall.Rlimit) {
	if runtime.GOOS == "linux" {
		limit.Cur, limit.Max = 1, 1
	}
	return limit
}()

func disableCoreDumps() error {
	err := syscall.Setrlimit(syscall.RLIMIT_CORE, &noDump)
	if !errors.Is(err, syscall.EPERM) {
		return err
	}
	// The administrator allows 0 bytes at most, and only root can raise that.
	pattern, _ := os.ReadFile("/proc/sys/kernel/core_pattern")
	return checkZeroLimit(string(pattern))
}

// checkZeroLimit says whether a limit of 0 leaves a way open. No file is written with it.
func checkZeroLimit(pattern string) error {
	if strings.HasPrefix(pattern, "|") {
		return errors.New("this system has a limit of 0 for core dumps, and Linux gives them to the program for crash reports all the same; with a hard limit of 1 it does not")
	}
	return nil
}
