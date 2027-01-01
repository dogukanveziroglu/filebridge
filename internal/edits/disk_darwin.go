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

// isWritten asks about the file itself. A program can still write to it after a rename.
func isWritten(file string) bool {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	stat := info.Sys().(*syscall.Stat_t)
	return nfsfront.HasWriter(uint32(stat.Dev), stat.Ino)
}
