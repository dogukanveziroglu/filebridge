package edits

import (
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume/nfsfront"
)

// changedAt is when the system has last noted something about a file. A program can set the other time back, and never this one.
func changedAt(info fs.FileInfo) time.Time {
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(s.Ctimespec.Unix())
	}
	return time.Time{}
}

// isWritten reports whether some program has a file open for writing. It asks about the file itself: a program can still write to it after a rename. isUnsure:
// a program does not answer, so nobody can say what it has open.
func isWritten(file string) (is, isUnsure bool) {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return false, false
	}
	stat := info.Sys().(*syscall.Stat_t)
	return nfsfront.HasWriter(uint32(stat.Dev), stat.Ino)
}
