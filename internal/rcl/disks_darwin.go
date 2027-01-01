package rcl

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// userDisk is the disk with everything that belongs to the user. The one that is mounted at / has only the system, and shows the folders of the
// other one in its own places, which the table of mounts does not say.
const userDisk = "/System/Volumes/Data"

// disksOf returns the disks of Backend.Disks for a full path of this computer. The id is the UUID of the volume, and for one that has none, such
// as that of a server, the kind of the file system with what is mounted.
func disksOf(folder string) ([]Disk, error) {
	table, err := mountedNow()
	if err != nil {
		return nil, err
	}
	name := withoutLinks(folder, func(at string) bool {
		return slices.ContainsFunc(table, func(m unix.Statfs_t) bool { return placeOf(m) == at })
	}, os.Readlink)
	if name == "" {
		return nil, nil
	}
	name = sameForm(strings.TrimSuffix(name, "/") + "/")
	name = "/" + strings.Trim(name, "/")
	on := -1
	for i, m := range table {
		at := sameForm(placeOf(m))
		if isIn(at, name) && (on < 0 || len(at) >= len(sameForm(placeOf(table[on])))) { // of several at one place, the last counts
			on = i
		}
	}
	if on < 0 {
		return nil, nil
	}
	if placeOf(table[on]) == "/" {
		if i := slices.IndexFunc(table, func(m unix.Statfs_t) bool { return placeOf(m) == userDisk }); i >= 0 {
			on = i
		}
	}
	disks := []Disk{volumeIs(table[on])}
	for i, m := range table {
		at := sameForm(placeOf(m))
		kind := unix.ByteSliceToString(m.Fstypename[:])
		if i == on || at == name || placeOf(m) == userDisk || !isIn(name, at) || kind == "devfs" || kind == "autofs" {
			continue
		}
		// The place as it is written, and not as it is compared.
		parts, depth := strings.Split(strings.Trim(placeOf(m), "/"), "/"), strings.Count(strings.TrimSuffix(at, "/"), "/")-strings.Count(strings.TrimSuffix(name, "/"), "/")
		disk := volumeIs(m)
		disk.Inside = strings.Join(parts[len(parts)-depth:], "/")
		disks = append(disks, disk)
	}
	return disks, nil
}

func placeOf(m unix.Statfs_t) string { return unix.ByteSliceToString(m.Mntonname[:]) }

// volumeIs returns what a volume is known by, without its place.
func volumeIs(m unix.Statfs_t) Disk {
	isLocal := m.Flags&unix.MNT_LOCAL != 0
	if isLocal { // a server that is away would keep us waiting
		if id := uuidOfVolume(placeOf(m)); id != "" {
			return Disk{ID: id}
		}
	}
	kind, from := unix.ByteSliceToString(m.Fstypename[:]), unix.ByteSliceToString(m.Mntfromname[:])
	return Disk{ID: kind + " " + from, Vague: isLocal && !isNameOfDisk(kind, from)}
}

// uuidOfVolume asks for the attribute ATTR_VOL_UUID, which the system keeps in memory. See getattrlist(2).
func uuidOfVolume(place string) string {
	const ofVolume, itsUUID = 0x80000000, 0x00040000
	name, err := unix.BytePtrFromString(place)
	if err != nil {
		return ""
	}
	asked := struct {
		count, _                           uint16
		common, volume, folder, file, fork uint32
	}{count: 5, volume: ofVolume | itsUUID}
	var answer struct {
		size uint32
		uuid [16]byte
	}
	_, _, failed := unix.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&asked)), uintptr(unsafe.Pointer(&answer)), unsafe.Sizeof(answer), 0, 0)
	if failed != 0 || answer.size < uint32(unsafe.Sizeof(answer)) || answer.uuid == [16]byte{} {
		return ""
	}
	u := answer.uuid
	return fmt.Sprintf("%X-%X-%X-%X-%X", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
}
