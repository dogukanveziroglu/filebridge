package rcl

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// placed is a mount with the kind of its file system, what is mounted, such as a device or the address of a server, and with which options.
type placed struct {
	mount
	kind, from, options string
}

// mountTable is /proc/self/mountinfo.
type mountTable []placed

func parseMountTable(text string) (table mountTable) {
	plain := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.Lines(text) {
		_, rest, _ := strings.Cut(strings.TrimSpace(line), " - ")
		if words := strings.Split(rest, " "); len(words) > 1 {
			for _, m := range parseMountInfo(line) {
				table = append(table, placed{m, words[0], plain.Replace(words[1]), plain.Replace(strings.Join(words[2:], " "))})
			}
		}
	}
	return table
}

// at returns what is mounted at a place on a disk. If something is mounted over it, that counts: the system says of such a mount that the one
// below it is its parent.
func (t mountTable) at(on placed, place string) (is placed, ok bool) {
	for {
		i := slices.IndexFunc(t, func(m placed) bool {
			return m.at == place && m.id != on.id && (m.parent == on.id || !ok && t.isFirst(m))
		})
		if i < 0 {
			return on, ok
		}
		on, ok = t[i], true
	}
}

// isFirst reports whether this process does not see on what a disk is mounted. So it is with the first one.
func (t mountTable) isFirst(m placed) bool {
	return m.parent == m.id || !slices.ContainsFunc(t, func(other placed) bool { return other.id == m.parent })
}

// on returns the mount with a path that has no links. It goes there from above, because a disk that is mounted later at a folder above it hides
// another one, and the table still has both.
func (t mountTable) on(name string) (on placed, ok bool) {
	for place := range eachFolder(name) {
		if m, isOne := t.at(on, place); isOne {
			on, ok = m, true
		}
	}
	return on, ok
}

// eachFolder calls yield for / and then for each folder on the way to a path, and for that itself.
func eachFolder(name string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		place := "/"
		if !yield(place) {
			return
		}
		for part := range strings.SplitSeq(strings.Trim(name, "/"), "/") {
			if part == "" {
				continue
			}
			if place = path.Join(place, part); !yield(place) {
				return
			}
		}
	}
}

// below returns what is mounted in a folder of a disk, where somebody can see it, with what is mounted in that.
func (t mountTable) below(on placed, name string) (all []placed) {
	for _, m := range t {
		if m.parent != on.id || m.at == name || !isIn(name, m.at) {
			continue
		}
		if slices.ContainsFunc(t, func(other placed) bool { return other.parent == on.id && other.at != m.at && isIn(other.at, m.at) }) {
			continue // the other one was mounted later, or this would be a part of it
		}
		top, _ := t.at(on, m.at)
		if slices.Contains(shownBySystem, top.kind) || strings.HasPrefix(top.from, ofVolumes) {
			continue
		}
		all = append(append(all, top), t.below(top, top.at)...)
	}
	return all
}

// ofVolumes is in front of the source of each volume, see internal/volume/fusefront. What is in one is at a server, so it is no disk, and no
// comparison reads it. Without that, a volume that comes or goes below a folder would look like another disk in it.
const ofVolumes = "filebridge:"

// shownBySystem are the file systems without files of anybody.
var shownBySystem = []string{
	"binfmt_misc", "bpf", "cgroup", "cgroup2", "configfs", "debugfs", "devpts", "devtmpfs", "efivarfs", "fusectl", "hugetlbfs", "mqueue",
	"nfsd", "nsfs", "proc", "pstore", "rpc_pipefs", "securityfs", "selinuxfs", "sysfs", "tracefs",
}

// waits reports whether a disk is mounted there only when somebody needs it. After a while, the system takes it away again.
func (m placed) waits() bool { return m.kind == "autofs" }

// comesWithin is how long somebody waits for such a disk.
const comesWithin = 5 * time.Second

// disksOf returns the disks of Backend.Disks for a full path of this computer. The id is the UUID of the file system. One of a server has none, so there
// it is the kind with what is mounted, such as "cifs //server/share", and for others what nameOf finds. If only a folder of the disk is mounted, as
// with mount --bind or a subvolume, that comes behind it: without the mount, one can see an empty folder of the same disk.
func disksOf(folder string) ([]Disk, error) {
	asked := map[string]bool{}
	for {
		text, err := mountsNow()
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		table := parseMountTable(text)
		name := withoutLinks(folder, func(at string) bool {
			return slices.ContainsFunc(table, func(m placed) bool { return m.at == at })
		}, os.Readlink)
		on, ok := table.on(name)
		if name == "" || !ok {
			return nil, nil
		}
		// Such a disk is brought back by whoever goes into its place. Without that, a job would take each night for another disk.
		var missing []string
		if on.waits() && !asked[name] {
			missing = append(missing, name)
		}
		below := table.below(on, name)
		for _, m := range below {
			if m.waits() && !asked[m.at] {
				missing = append(missing, m.at)
			}
		}
		if len(missing) == 0 {
			known := foldersOfDevices
			disks := []Disk{known.disk(on)}
			for _, m := range below {
				disk := known.disk(m)
				disk.Inside = strings.TrimPrefix(m.at[len(strings.TrimSuffix(name, "/")):], "/")
				disks = append(disks, disk)
			}
			return disks, nil
		}
		for _, place := range missing {
			asked[place] = true
		}
		bring(missing)
	}
}

// mountsNow reads the table of mounts. That takes several calls, and if something is mounted or unmounted between them, a line of another disk can
// be missing. So two tables have to be the same.
func mountsNow() (string, error) {
	last := ""
	for range 10 {
		text, err := os.ReadFile("/proc/self/mountinfo")
		if err != nil || string(text) == last {
			return last, err
		}
		last = string(text)
	}
	return last, nil // somebody mounts all the time, and it is still the best that there is
}

// bring goes into some places at the same time. If a server is away, its place says nothing for a long time.
func bring(places []string) {
	came := make(chan struct{}, len(places))
	for _, place := range places {
		go func() {
			_, _ = os.Stat(place + "/.") // see deviceOf
			came <- struct{}{}
		}()
	}
	late := time.After(comesWithin)
	for range places {
		select {
		case <-came:
		case <-late:
			return
		}
	}
}

// deviceFolders are where the system says what it knows about disks. None of them is on one.
type deviceFolders struct {
	byUUID, blocks, btrfs string
	numberAt              func(place string) string // see numberOfDisk
}

var foldersOfDevices = deviceFolders{"/dev/disk/by-uuid", "/sys/dev/block", "/sys/fs/btrfs", numberOfDisk}

// disk returns what a mount is known by, without its place.
func (d deviceFolders) disk(m placed) (is Disk) {
	if is.ID = d.uuidOf(m); is.ID == "" {
		is.ID, is.Vague = d.nameOf(m)
	}
	if m.root != "/" {
		is.ID += " " + m.root
	}
	return is
}

// nameOf is for a disk without a UUID, or on a computer that does not tell it, as in a container. isVague: that can be the name of another disk, too.
func (d deviceFolders) nameOf(m placed) (name string, isVague bool) {
	if file, err := os.ReadFile(filepath.Join(d.blocks, m.device, "loop", "backing_file")); err == nil {
		return m.kind + " " + strings.TrimSuffix(string(file), "\n"), false // the image of a disk, whose device has another number each time
	}
	switch m.kind {
	case "tmpfs", "ext2", "ext3", "ext4", "btrfs":
		if number := d.numberAt(m.at); number != "" {
			return m.kind + " " + number, false
		}
	case "overlay": // each of them has the source "overlay"
		for _, option := range []string{"upperdir=", "lowerdir="} {
			if _, folder, ok := strings.Cut(","+m.options, ","+option); ok {
				folder, _, _ = strings.Cut(folder, ",")
				return m.kind + " " + folder, false
			}
		}
	}
	return m.kind + " " + m.from, !isNameOfDisk(m.kind, m.from)
}

// numberOfDisk returns the number that a file system gives itself (f_fsid), or "". It is only one for those of which nameOf asks for it: these make it
// from their UUID, and one in memory gets a new one with each mount, as it gets new files. Most others say the number of their device there, which the next disk
// gets too. All of these are in this computer, so nobody waits for an answer.
func numberOfDisk(place string) string {
	var is unix.Statfs_t
	if err := unix.Statfs(place, &is); err != nil || is.Fsid.Val == [2]int32{} {
		return ""
	}
	return fmt.Sprintf("%08x%08x", uint32(is.Fsid.Val[0]), uint32(is.Fsid.Val[1]))
}

func (d deviceFolders) uuidOf(m placed) string {
	nameOf := func(link string) string {
		target, err := os.Readlink(link)
		if err != nil {
			return ""
		}
		return path.Base(target)
	}
	device := nameOf(filepath.Join(d.blocks, m.device))
	if device == "" { // btrfs has a number of its own for each subvolume
		if !strings.HasPrefix(m.from, "/dev/") {
			return ""
		}
		if device = nameOf(m.from); device == "" {
			device = path.Base(m.from)
		}
	}
	if m.kind == "btrfs" { // of several disks together, only one has a name in the folder below
		if found, _ := filepath.Glob(filepath.Join(d.btrfs, "*", "devices", device)); len(found) > 0 {
			return path.Base(path.Dir(path.Dir(found[0])))
		}
	}
	ids, _ := os.ReadDir(d.byUUID)
	for _, id := range ids {
		if nameOf(filepath.Join(d.byUUID, id.Name())) == device {
			return id.Name()
		}
	}
	return ""
}
