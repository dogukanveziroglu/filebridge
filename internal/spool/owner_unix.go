//go:build unix

package spool

import (
	"os"
	"syscall"
)

// euid says who the engine is. In a test it is somebody else than who has made the files.
var euid = os.Geteuid

func isOwn(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || stat.Uid == uint32(euid())
}
