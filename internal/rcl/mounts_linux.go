package rcl

import (
	"os"
	"path"
	"strings"
)

// mount is a line of /proc/self/mountinfo.
type mount struct {
	id, parent string
	device     string // tells the disks apart
	root       string // the folder of the disk that is mounted
	at         string // where
}

// onDisk returns the path that something below the place of m has on the disk itself.
func (m mount) onDisk(name string) string {
	return path.Join(m.root, strings.TrimPrefix(name, m.at))
}

// mountIn is MountIn for a path without links.
func mountIn(name string) (string, error) {
	table, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", err
	}
	return findMount(parseMountInfo(string(table)), name), nil
}

// findMount returns a place in a folder, or the folder itself, where something is mounted. The paths of
// the places alone do not show it: if the disk with the folder is mounted at two places, a mount in the
// folder can have the path of the other one. So they are also compared as they are on the disk.
func findMount(mounts []mount, name string) string {
	byID := make(map[string]mount, len(mounts))
	var disk mount // the one with the folder above
	for _, m := range mounts {
		byID[m.id] = m
		if isIn(m.at, path.Dir(name)) && len(m.at) >= len(disk.at) { // of several at one place, the last counts
			disk = m
		}
	}
	for _, m := range mounts {
		below, ok := byID[m.parent]
		if isIn(name, m.at) || ok && below.device == disk.device && isIn(disk.onDisk(name), below.onDisk(m.at)) {
			return m.at
		}
	}
	return ""
}

// parseMountInfo reads the first five words of each line. The system writes the characters that would
// end a word or a line as three octal digits.
func parseMountInfo(table string) []mount {
	plain := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var mounts []mount
	for line := range strings.Lines(table) {
		if words := strings.Split(line, " "); len(words) > 4 {
			mounts = append(mounts, mount{id: words[0], parent: words[1], device: words[2], root: plain.Replace(words[3]), at: plain.Replace(words[4])})
		}
	}
	return mounts
}
