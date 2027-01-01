// Package names knows which names belong to filebridge itself, and when a folder can only be a link that leads back. The queue,
// the volumes and what is in front of a server have to agree on both. It imports nothing of ours but wire.
package names

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// The names of the folders in which deleted things are, beside their old places.
const (
	Trash = ".filebridge-trash"
	// VisibleTrash is for servers that refuse a dot in front, or do not show such names.
	VisibleTrash = "filebridge-trash"
)

// MarkSize is how many letters a folder in the trash can have behind the name of its operation. A vault of Cryptomator has one trash for all its folders,
// and there one operation needs a folder for each of those from which it takes something.
const MarkSize = 16

var marked = regexp.MustCompile(`(trash[/-][0-9]{4}-[0-9]{2}-[0-9]{2}_[0-9]{6}_[a-z0-9]{12})[a-z2-7]{16}(/|$)`)

// Unmarked returns a path with the names of operations as the queue has given them, for comparing.
func Unmarked(path string) string { return marked.ReplaceAllString(path, "$1$2") }

// IsTrash reports whether a folder has the name of a trash. If nobody but its owner can write
// into a Trash, the others have folders of their own: Trash, a hyphen and the operation.
func IsTrash(name string) bool {
	name = Key(name, true)
	for _, trash := range []string{Trash, VisibleTrash} {
		if trash = Key(trash, true); name == trash || strings.HasPrefix(name, trash+"-") {
			return true
		}
	}
	return false
}

var temporary = regexp.MustCompile(`^\.?fb-[a-z0-9]{26}(\.new)?\.partial$`)

// IsTemporary reports whether a name is exactly that of an unfinished copy: "fb-", an id of 26 characters, ".partial", and perhaps a dot
// in front. With ".new" before the end, it is the folder in which that begins on some servers, see rcl.Backend.PutNew. What users may
// not choose as a name is more than that, see engine/request.go.
func IsTemporary(name string) bool { return temporary.MatchString(name) }

// IsJunk reports whether a system puts a file with this name into every folder that somebody opens there.
func IsJunk(name string) bool {
	return name == ".DS_Store" || strings.EqualFold(name, "Thumbs.db") || strings.EqualFold(name, "desktop.ini") || strings.HasPrefix(name, "._")
}

// Temporary returns the temporary name of an upload. final is the last name of its place at the server, and not the one that the user sees:
// some FTP servers hide names with a dot, so the temporary name has one if that one has.
func Temporary(item, final string) string {
	name := "fb-" + item + ".partial"
	if strings.HasPrefix(final, ".") {
		name = "." + name
	}
	return name
}

// Key returns the same text for all names that a server may take for the same one. Some
// servers and macOS write "é" as two characters.
func Key(name string, ignoreCase bool) string {
	name = norm.NFC.String(name)
	if ignoreCase {
		name = strings.Map(foldCase, name)
	}
	return name
}

// foldCase returns the smallest of the characters that differ only in case.
func foldCase(r rune) rune {
	smallest := r
	for other := unicode.SimpleFold(r); other != r; other = unicode.SimpleFold(other) {
		smallest = min(smallest, other)
	}
	return smallest
}

// WriteSlash returns a name of rclone with every ／ written as slash, unless that is empty: as it is, or with a quote sign in front. One
// backend writes it in the first way, and the next one in the second.
func WriteSlash(name, slash string) string {
	if slash == "" || !strings.Contains(name, "／") {
		return name
	}
	return strings.NewReplacer("‛‛", "‛‛", "‛／", slash, "／", slash).Replace(name)
}
