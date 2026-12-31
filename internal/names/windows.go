package names

import (
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"
)

// This file is about paths on Windows. Nothing in it asks the system, so its tests run everywhere.

// HasDrives says that this computer has no root folder, but a list of drives. A path of the built-in connection begins with one then, such
// as "C:/Users".
const HasDrives = runtime.GOOS == "windows"

// OnThisComputer returns a path of the built-in connection as people write it.
func OnThisComputer(path string) string { return onComputer(path, HasDrives) }

func onComputer(path string, hasDrives bool) string {
	if !hasDrives || path == "" {
		return "/" + path
	}
	if _, rest, isOnDrive := CutDrive(path); isOnDrive && rest == "" && !strings.HasSuffix(path, "/") {
		return path + "/" // or a command would take it for the folder in which that drive was left
	}
	return path
}

// CutDrive takes a path of the built-in connection apart: the drive, always as a capital letter with a colon, and what is on it. ok is
// false if the path does not begin with a drive.
func CutDrive(path string) (drive, rest string, ok bool) {
	first, rest, _ := strings.Cut(path, "/")
	if len(first) != 2 || first[1] != ':' {
		return "", "", false
	}
	letter := first[0] &^ 0x20 // c and C are one
	if letter < 'A' || letter > 'Z' {
		return "", "", false
	}
	return string(letter) + ":", rest, true
}

// InBuiltIn returns the path that a folder of this computer has in the built-in connection. ok is false if nothing says where it begins,
// or if it is on no drive. With drives, there can be a slash in front of one, as in wire.Connection.DownloadTo.
func InBuiltIn(folder string, hasDrives bool) (path string, ok bool) {
	if !hasDrives {
		return strings.CutPrefix(folder, "/")
	}
	drive, rest, ok := CutDrive(strings.TrimPrefix(strings.ReplaceAll(Usual(strings.ReplaceAll(folder, "/", `\`)), `\`, "/"), "/"))
	if !ok {
		return "", false
	}
	return strings.TrimSuffix(drive+"/"+rest, "/"), true
}

// longForm is what comes in front of a full path in an error of Windows, see Usual, and fullPath one or more of these paths. In quotes, each \ can be
// there twice. No name on a disk has one of the characters at which a path ends.
var (
	longForm = regexp.MustCompile(`\\{2,4}\?\\{1,2}([A-Za-z]:\\)`)
	fullPath = regexp.MustCompile(`\b[A-Za-z]:\\(?: [A-Za-z]:\\|[^:"“”<>|?*\n])*`)
)

// PathsIn returns a text of the system with the paths on a drive as the built-in connection has them.
func PathsIn(text string) string {
	return fullPath.ReplaceAllStringFunc(longForm.ReplaceAllString(text, "$1"), func(path string) string {
		return strings.ReplaceAll(strings.ReplaceAll(path, `\\`, "/"), `\`, "/")
	})
}

// Usual returns a full path of Windows without the \\?\ in front, with which the system takes long paths, and leaves all others alone.
func Usual(path string) string {
	was := path
	path = withOneMark(path)
	if rest, found := cutPrefixFold(path, `\\?\UNC\`); found {
		return `\\` + rest
	}
	if rest, found := strings.CutPrefix(path, `\\?\`); found && len(rest) > 1 && rest[1] == ':' { // and not that of a disk without a letter
		return rest
	}
	return was
}

// withOneMark writes the other mark of Windows for such a path as the usual one: \??\ means the same as \\?\, and works in the same places.
func withOneMark(path string) string {
	if rest, found := strings.CutPrefix(path, `\??\`); found {
		return `\\?\` + rest
	}
	return path
}

func cutPrefixFold(text, prefix string) (rest string, found bool) {
	if len(text) < len(prefix) || !strings.EqualFold(text[:len(prefix)], prefix) {
		return text, false
	}
	return text[len(prefix):], true
}

// IsNetworkPath reports whether a full path of Windows leads to a shared folder or to a device, and not to a drive. It can have slashes
// of both kinds.
func IsNetworkPath(path string) bool {
	return strings.HasPrefix(Usual(withOneMark(strings.ReplaceAll(path, "/", `\`))), `\\`)
}

// IsDevice reports whether Windows takes a name for a device, also with an ending and in every folder: what somebody writes to NUL.txt
// is gone, and CON waits for the keyboard. Newer versions do that for fewer names, but other programs still cannot open or delete them.
func IsDevice(name string) bool {
	if i := strings.IndexAny(name, ".:"); i >= 0 {
		name = name[:i]
	}
	name = strings.ToUpper(strings.TrimRight(name, " "))
	switch name {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	number, found := strings.CutPrefix(name, "COM")
	if !found {
		number, found = strings.CutPrefix(name, "LPT")
	}
	return found && utf8.RuneCountInString(number) == 1 && strings.Contains("123456789¹²³", number)
}
