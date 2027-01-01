package edits

import (
	"io/fs"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// changedAt is when the system has last noted something about a file. A program can set the other time back, and never this one.
func changedAt(info fs.FileInfo) time.Time {
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(s.Ctim.Unix())
	}
	return time.Time{}
}

// isWritten reports whether some program has a file open for writing. Linux gives a lease for reading only if none has. It is false if nobody can tell, as
// on some disks. Nobody asks the programs, so none of them can keep the answer back, and isUnsure is for a Mac.
func isWritten(file string) (is, isUnsure bool) {
	f, err := os.Open(file)
	if err != nil {
		return false, false
	}
	defer f.Close()
	if _, err = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_RDLCK); err == nil {
		_, _ = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK) // at once, because whoever wants to write waits for that
	}
	return err == unix.EAGAIN, false
}
