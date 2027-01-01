package home

import "golang.org/x/sys/unix"

// ignoresOwners reports whether everything on the disk of a path belongs to whoever asks, so that every user of the Mac can use it, whatever its
// mode says. That is how macOS begins with an external disk, until somebody switches off "Ignore ownership on this volume". Tests change it.
var ignoresOwners = func(path string) bool {
	var disk unix.Statfs_t
	return unix.Statfs(path, &disk) == nil && disk.Flags&unix.MNT_IGNORE_OWNERSHIP != 0
}
