package rcl

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rclone/rclone/backend/local"
)

// Disk is a disk of this computer with files of a folder on it.
type Disk struct {
	Inside string // where it is mounted, as a path of the connection from the folder, or "" for the one that has the folder itself
	ID     string // see disksOf
	// Vague: the system has nothing that tells this disk from another one of its kind, so the same ID can be another disk.
	Vague bool
}

// isNameOfDisk reports whether the source of a mount says which one it is: the address of a server with a folder, or a path. The name of a device is
// none, because the next disk gets it too, and neither is a word such as "tmpfs" or "s3fs", which a program writes there for each of its mounts.
func isNameOfDisk(kind, from string) bool {
	return slices.Contains(namedKinds, kind) || !strings.HasPrefix(from, "/dev/") && strings.ContainsAny(from, "/:@")
}

// namedKinds are the file systems whose source is always the name of what is mounted, also if it is only one word, such as that of a pool or of a share.
var namedKinds = []string{"9p", "vboxsf", "virtiofs", "zfs"}

// Disks returns the disk that has a folder, also if the folder is not there, and then those that are mounted in it. It is nil for all other
// backends than the local disk, and on a system that does not tell.
//
// Nobody asks the disks, but for the links on the way to the folder. A look at the folder could not tell them apart: under the place of a disk
// that is not mounted there is an empty folder, and the number that the system gives a disk can be that of another one after the next start.
func (b *Backend) Disks(_ context.Context, name string) ([]Disk, error) {
	f, ok := b.Fs.(*local.Fs)
	if !ok {
		return nil, nil
	}
	name, err := ownPath(f, name)
	if err != nil {
		return nil, err
	}
	folder, err := filepath.Abs(pathOnDisk(f, name))
	if err != nil {
		return nil, mapError(err)
	}
	disks, err := disksOf(folder)
	if err != nil {
		return nil, mapError(err)
	}
	_, encoding := onDisk(f)
	for i, disk := range disks {
		disks[i].Inside = encoding.ToStandardPath(disk.Inside)
	}
	return disks, nil
}

// mostLinks is how many links there can be on the way to a folder. Systems give up earlier.
const mostLinks = 255

// withoutLinks returns the path of a folder without the links on the way, and "" if they lead in a circle. What is not there is no link, and
// neither is a place at which a disk is mounted, so nobody asks for that. read is os.Readlink.
func withoutLinks(name string, isMount func(at string) bool, read func(name string) (string, error)) string {
	at, rest, links := "/", strings.Split(name, "/"), 0
	for len(rest) > 0 {
		next := rest[0]
		switch rest = rest[1:]; next {
		case "", ".":
			continue
		case "..":
			at = path.Dir(at)
			continue
		}
		next = path.Join(at, next)
		if !isMount(next) {
			if target, err := read(next); err == nil {
				if links++; links > mostLinks {
					return ""
				}
				if strings.HasPrefix(target, "/") {
					at = "/"
				}
				rest = append(strings.Split(target, "/"), rest...)
				continue
			}
		}
		at = next
	}
	return at
}
