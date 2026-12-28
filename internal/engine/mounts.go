package engine

import (
	"os"
	"path"
	"slices"
	"strings"
)

// This file reads the table of mounts. It tells the disks from what only looks like one, and finds the other paths of
// a folder whose disk is mounted at several places (mount --bind). Containers are the usual case: one volume is the
// folder of the engine, and another one the folder with those of all programs, in which that of the engine is once more.

// mount is one place at which a disk is mounted.
type mount struct {
	disk string // tells the disks apart
	root string // the folder of the disk that is there
	at   string
	kind string // of the file system, such as ext4
}

// mounts returns all of them, and nothing on other systems than Linux, which cannot do this.
func mounts() (all []mount) {
	// The system writes the characters that would end a word or a line as three octal digits.
	plain := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	table, _ := os.ReadFile("/proc/self/mountinfo")
	for line := range strings.Lines(string(table)) {
		if words := strings.Split(line, " "); len(words) > 4 {
			_, rest, _ := strings.Cut(line, " - ")
			kind, _, _ := strings.Cut(rest, " ")
			all = append(all, mount{disk: words[2], root: plain.Replace(words[3]), at: plain.Replace(words[4]), kind: kind})
		}
	}
	return all
}

// on returns the mount that something is on, which must be a path without links.
func on(all []mount, name string) (on mount) {
	for _, m := range all {
		// The order says nothing about which one is above the other, but of several at one place the last one counts.
		if isIn(name, m.at) && len(m.at) >= len(on.at) {
			on = m
		}
	}
	return on
}

func isIn(name, folder string) bool {
	return strings.HasPrefix(name+"/", strings.TrimSuffix(folder, "/")+"/")
}

// ofSystem are the file systems that have no files of anybody, but show what the system knows. Some have links that lead back, or files
// that never end.
var ofSystem = []string{
	"binfmt_misc", "bpf", "cgroup", "cgroup2", "configfs", "debugfs", "devpts", "devtmpfs", "efivarfs", "fusectl", "hugetlbfs", "mqueue",
	"nfsd", "nsfs", "proc", "pstore", "rpc_pipefs", "securityfs", "selinuxfs", "sysfs", "tracefs",
}

// isOfSystem reports whether a path without links is on such a file system.
func isOfSystem(all []mount, name string) bool { return slices.Contains(ofSystem, on(all, name).kind) }

// otherPaths returns at which paths something can be found besides its own, which must be without links.
func otherPaths(all []mount, name string) (others []string) {
	on := on(all, name)
	here, err := os.Lstat(name)
	if err != nil {
		return nil
	}
	onDisk := path.Join(on.root, strings.TrimPrefix(name, on.at))
	for _, m := range all {
		other := path.Join(m.at, strings.TrimPrefix(onDisk, m.root))
		if m.disk != on.disk || !isIn(onDisk, m.root) || other == name {
			continue
		}
		if there, err := os.Lstat(other); err == nil && os.SameFile(here, there) { // or something is mounted over it
			others = append(others, other)
		}
	}
	return others
}
