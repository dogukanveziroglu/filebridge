package edits

import (
	"io/fs"
	"syscall"
	"time"
)

// changedAt is when the system has last noted something about a file. A program can set the other time back, and never this one.
func changedAt(info fs.FileInfo) time.Time {
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(s.Ctimespec.Unix())
	}
	return time.Time{}
}

// isWritten is false, because macOS does not say whether a program has a file open for writing. What the copy looks like has to do.
func isWritten(string) bool { return false }
