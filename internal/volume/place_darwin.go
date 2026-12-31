package volume

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// ofTheSystem are the files that Finder writes into a folder that somebody has only looked at. Nobody misses them.
var ofTheSystem = []string{".DS_Store", ".localized"}

// SamePlace reports whether two paths without links lead to one place. Most disks of a Mac do not tell upper from lower case, none tells the
// two forms of a letter with an accent apart, and everything of the user has a second path below /System/Volumes/Data. It asks a disk only if
// two paths differ in nothing but case, and then the folder above the first difference.
func SamePlace(a, b string) bool {
	if a == b {
		return true
	}
	a, b = sameForm(a), sameForm(b)
	return a == b || strings.EqualFold(a, b) && !tellsCase(a, b)
}

func sameForm(path string) string {
	const data = "/System/Volumes/Data"
	path = norm.NFC.String(path)
	if len(path) > len(data) && path[len(data)] == '/' && strings.EqualFold(path[:len(data)], data) { // the disk of the system ignores case
		return path[len(data):]
	}
	return path
}

// tellsCase reports whether the disk has two paths, which differ only in case, as two places. If nobody knows it, they are one: then something
// is refused, and nothing is taken for what it is not.
func tellsCase(a, b string) bool {
	above := string(filepath.Separator)
	others := strings.Split(b, "/")
	for i, name := range strings.Split(a, "/") {
		if i >= len(others) || name != others[i] {
			break
		}
		above = filepath.Join(above, name)
	}
	const caseSensitive = 11 // _PC_CASE_SENSITIVE
	is, err := unix.Pathconf(above, caseSensitive)
	return err == nil && is == 1
}

// sameName is SamePlace for the last names of two paths.
func sameName(a, b string) bool { return strings.EqualFold(norm.NFC.String(a), norm.NFC.String(b)) }

// isWithin reports whether a path is a folder or something in it. Both must be without links.
func isWithin(path, folder string) bool {
	path, folder = sameForm(path), strings.TrimSuffix(sameForm(folder), "/")
	names, first := strings.Split(path, "/"), strings.Count(folder, "/")+1
	return len(names) >= first && (folder == "" || SamePlace(strings.Join(names[:first], "/"), folder))
}

// notAllowed returns an error for a place without links that macOS does not give to a user, or where a volume would do harm.
func notAllowed(place string, isMissing bool) error {
	if isMissing && SamePlace(filepath.Dir(place), "/Volumes") {
		return badPlace("Only macOS itself can make a folder in /Volumes. Choose a place in your home folder, such as ~/filebridge/%s. Finder also shows it beside the disks.", filepath.Base(place))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	for _, synced := range []string{"Library/Mobile Documents", "Library/CloudStorage"} {
		if isWithin(place, filepath.Join(home, synced)) {
			return badPlace("%s is in a folder that macOS keeps the same as one on the internet, and everything at the server could be copied there. Choose another place.", place)
		}
	}
	return nil
}
