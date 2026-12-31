package rcl

import (
	"errors"
	"path/filepath"
	"strings"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"

	"golang.org/x/sys/windows"
)

// disksOf returns the disks of Backend.Disks for a full path of this computer. The id is the GUID of the volume, which Windows gives a disk when
// it sees it for the first time. A folder of another computer has none, so there it is that folder.
func disksOf(folder string) ([]Disk, error) {
	name := ourNames.Usual(folder)
	for above, rest := name, ""; ; { // a junction leads to the disk of its target
		if real, err := ourNames.RealPath(above); err == nil {
			name = filepath.Join(real, rest)
			break
		}
		next := filepath.Dir(above)
		if next == above {
			break // the drive has no disk
		}
		above, rest = next, filepath.Join(filepath.Base(above), rest)
	}
	volumes, err := volumesNow()
	if err != nil {
		return nil, err
	}
	name = asCompared(name)
	here, place := "", ""
	var below []Disk
	for _, v := range volumes {
		at := asCompared(v.at)
		switch {
		case strings.HasPrefix(name, at) && len(at) > len(place):
			here, place = v.id, at
		case strings.HasPrefix(at, name) && at != name:
			parts := strings.Split(strings.TrimSuffix(v.at, `\`), `\`) // as they are written, and not as they are compared
			below = append(below, Disk{Inside: strings.Join(parts[strings.Count(name, `\`):], "/"), ID: v.id})
		}
	}
	if drive := filepath.VolumeName(name); here == "" {
		here = sharedAs(drive)
	}
	return append([]Disk{{ID: here, Vague: place == "" && isDevice(here)}}, below...), nil
}

// asCompared returns a folder with a slash at its end, in the form in which two of them can be compared.
func asCompared(name string) string { return strings.ToUpper(strings.TrimSuffix(name, `\`)) + `\` }

// volume is a place at which a disk is mounted: a drive, or a folder of another disk.
type volume struct{ at, id string }

// volumesNow asks the part of Windows that knows all mounts. It does not ask the disks.
func volumesNow() (all []volume, err error) {
	name := make([]uint16, windows.MAX_PATH)
	search, err := windows.FindFirstVolume(&name[0], uint32(len(name)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.FindVolumeClose(search) }()
	for {
		places, id := make([]uint16, windows.MAX_PATH), strings.TrimSuffix(strings.TrimPrefix(windows.UTF16ToString(name), `\\?\`), `\`)
		for {
			var size uint32
			err := windows.GetVolumePathNamesForVolumeName(&name[0], &places[0], uint32(len(places)), &size)
			if errors.Is(err, windows.ERROR_MORE_DATA) && int(size) > len(places) {
				places = make([]uint16, size)
				continue
			} else if err != nil {
				places = nil // it has just gone
			}
			break
		}
		for len(places) > 0 && places[0] != 0 { // one after the other, each with a zero at its end
			at := windows.UTF16ToString(places)
			all = append(all, volume{at: at, id: id})
			places = places[len(windows.StringToUTF16(at)):]
		}
		if err := windows.FindNextVolume(search, &name[0], uint32(len(name))); errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return all, nil
		} else if err != nil {
			return nil, err
		}
	}
}

// sharedAs returns what a drive without a disk of this computer is: the folder of another one, or nothing.
func sharedAs(drive string) string {
	if strings.HasPrefix(drive, `\\`) { // as RealPath writes the folder, whatever letter it has
		return "network " + strings.ToLower(drive)
	}
	target := make([]uint16, windows.MAX_PATH*2)
	if name, err := windows.UTF16PtrFromString(drive); err == nil {
		if _, err = windows.QueryDosDevice(name, &target[0], uint32(len(target))); err != nil {
			return "nothing at " + drive
		}
	}
	return folderIn(windows.UTF16ToString(target))
}

// isDevice reports whether sharedAs has found the name of a device, such as \Device\RamDisk0, which the next disk can have too. A drive that stands for a folder
// has the path of that behind \??\.
func isDevice(is string) bool { return strings.HasPrefix(is, `\Device\`) }

// folderIn returns the folder of another computer in what Windows has behind a drive, such as
// \Device\LanmanRedirector\;Z:000000000001a2b3\server\share. The number is that of the session, and another one tomorrow. Everything else stays as
// it is.
func folderIn(target string) string {
	if _, session, isNetwork := strings.Cut(target, `\;`); isNetwork {
		if _, folder, ok := strings.Cut(session, `\`); ok {
			return `network \\` + strings.ToLower(folder)
		}
	}
	return target
}
