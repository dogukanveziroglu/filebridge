package rcl

import (
	"slices"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// mountIn is MountIn for a path without links.
func mountIn(name string) (string, error) {
	mounts, err := mountPoints()
	if err != nil {
		return "", err
	}
	name = sameForm(name)
	i := slices.IndexFunc(mounts, func(mount string) bool { return isIn(name, sameForm(mount)) })
	if i < 0 {
		return "", nil
	}
	return mounts[i], nil
}

// mountPoints returns every folder on which something is mounted.
func mountPoints() ([]string, error) {
	table, err := mountedNow()
	if err != nil {
		return nil, err
	}
	mounts := make([]string, 0, len(table))
	for _, mount := range table {
		mounts = append(mounts, unix.ByteSliceToString(mount.Mntonname[:]))
	}
	return mounts, nil
}

// mountedNow returns the table of the mounts as the system has it in memory.
func mountedNow() ([]unix.Statfs_t, error) {
	for {
		n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		table := make([]unix.Statfs_t, n+8) // for those that are mounted meanwhile
		if n, err = unix.Getfsstat(table, unix.MNT_NOWAIT); err != nil {
			return nil, err
		}
		if n < len(table) {
			return table[:n], nil
		} // there can be more
	}
}

// sameForm returns a path in the form in which two of them can be compared. Most disks of a Mac
// ignore case and the form of a character, and the system disk has a second path for everything that
// belongs to the user.
func sameForm(path string) string {
	path = strings.ToLower(norm.NFC.String(path))
	if below, ok := strings.CutPrefix(path, "/system/volumes/data/"); ok {
		return "/" + below
	}
	return path
}
