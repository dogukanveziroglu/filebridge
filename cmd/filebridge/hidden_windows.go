package main

import (
	"io/fs"
	"syscall"
)

// isHidden reports whether the programs of the system leave something out unless somebody names it.
func isHidden(info fs.FileInfo) bool {
	about, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && about.FileAttributes&(syscall.FILE_ATTRIBUTE_HIDDEN|syscall.FILE_ATTRIBUTE_SYSTEM) != 0
}
