package rcl

import (
	"path/filepath"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"

	"golang.org/x/sys/windows"
)

// longName returns the name that something has in the list of its folder, if the last name of its path is only the short one that Windows has
// given to it for old programs. Otherwise it returns "".
func longName(path string) string {
	name := filepath.Base(path)
	if !ourNames.CanBeShort(name) {
		return ""
	}
	from, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	var found windows.Win32finddata
	search, err := windows.FindFirstFile(from, &found)
	if err != nil {
		return "" // gone meanwhile, or a disk that has no list for it
	}
	_ = windows.FindClose(search)
	if long := windows.UTF16ToString(found.FileName[:]); ourNames.IsShortFor(name, long, windows.UTF16ToString(found.AlternateFileName[:])) {
		return long
	}
	return ""
}
