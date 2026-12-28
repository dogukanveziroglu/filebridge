package rcl

import (
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/lib/encoder"
)

// This file is about how names are written. The rules are in docs/design/engine.md, section 7.
//
// In a path, rclone writes a symbol for what cannot be there, such as ␊ for a line break and ／
// for a slash in a name, and a quote sign (‛) before a character that is really such a symbol.
// The option "encoding" says how a backend writes names on its side. It does much the same with
// names that the server would refuse. But a server can also have names that rclone would never
// write, and then two of them can become one path: with the usual encoding, a‛b and a‛‛b are both
// a‛‛b, which leads to the second one. Only the encoding Raw changes nothing on the other side.

// localEncoding is what the connections to the local disk use. On Windows many characters are
// forbidden, or have a meaning: "a:b" is a hidden part of the file "a".
var localEncoding = func() encoder.MultiEncoder {
	if runtime.GOOS == "windows" {
		return encoder.OS
	}
	return encoder.EncodeRaw
}()

// ownEncoding returns the encoding that the engine uses for a provider in place of the one that
// rclone uses by default. A user who has chosen another one knows more about the server.
func ownEncoding(provider string, chosen encoder.MultiEncoder) encoder.MultiEncoder {
	switch {
	case provider == "local" && chosen == encoder.OS:
		return localEncoding
	case provider == "sftp" && chosen == encoder.Base:
		// The protocol knows only two characters that no name can have, as any Unix: NUL and /.
		return encoder.EncodeRaw
	}
	return chosen
}

// exactPath writes a path as listings with the encoding Raw do. In such a name, ／ can only be
// the character itself: what stands for a slash or for NUL has to become something else, and
// rclone would take the slash for a separator, so that the path leads to another folder.
func exactPath(path string) string {
	names := strings.Split(path, "/")
	for i, name := range names {
		names[i] = encoder.Standard.Encode(noSeparators.Replace(encoder.Standard.Decode(name)))
	}
	return strings.Join(names, "/")
}

var noSeparators = strings.NewReplacer("/", "／", "\x00", "␀")

// validPath writes the bytes of a path that are not UTF-8 as rclone does on a Mac, whose disks
// refuse them: a quote sign and two digits. No file there has such a name yet, so only the target
// of a copy can.
func validPath(path string) string {
	if utf8.ValidString(path) {
		return path
	}
	names := strings.Split(path, "/")
	for i, name := range names {
		if !utf8.ValidString(name) {
			names[i] = encoder.Standard.Encode(encoder.EncodeInvalidUtf8.Encode(encoder.Standard.Decode(name)))
		}
	}
	return strings.Join(names, "/")
}

// rootPath turns the root of a connection, which the user has typed as it is on the server, into
// a path of rclone.
func rootPath(root string) string {
	names := strings.Split(root, "/")
	for i, name := range names {
		if name != "." && name != ".." {
			names[i] = encoder.Standard.Encode(name)
		}
	}
	return strings.Join(names, "/")
}

// ownPath returns a path that passed CheckPath as the listings of the backend write it, or an
// error if the backend cannot have it.
func ownPath(f fs.Fs, path string) (string, error) {
	if hasEmptySegment(path) && !f.Features().DoubleSlash {
		return "", wire.Errorf(wire.CodeBadRequest, "the path must not contain empty names or end with /").WithField("path")
	}
	var encoding encoder.MultiEncoder
	switch f := f.(type) {
	case *local.Fs:
		_, encoding = onDisk(f)
		if runtime.GOOS == "darwin" {
			path = validPath(path)
		}
	case *sftp.Fs:
		encoding = encodingOf(reflect.ValueOf(f))
	case *webdav.Fs:
		if encoding = encodingOf(reflect.ValueOf(f)); encoding == encoder.EncodeZero {
			return path, nil // see slashIn
		}
	default:
		return path, nil
	}
	if encoding.Has(encoder.EncodeSlash) {
		return path, nil
	}
	return exactPath(path), nil
}

// PathFromDisk returns the path that the engine uses for a file of this computer, in the
// connection "local". Both paths have slashes, and none at the start.
func PathFromDisk(path string) string {
	drive := filepath.VolumeName(path) // its colon is no part of a name
	return drive + localEncoding.ToStandardPath(path[len(drive):])
}

// PathToDisk is the opposite of PathFromDisk.
func PathToDisk(path string) string {
	if localEncoding == encoder.EncodeRaw {
		path = exactPath(path)
	}
	drive := filepath.VolumeName(path)
	return drive + localEncoding.FromStandardPath(path[len(drive):])
}

// Names turns the paths of people and other programs, who write names as they are on the server, into those of the engine, and back.
type Names struct{}

// FromServer returns the path of the engine.
func (Names) FromServer(typ, path string) string {
	switch typ {
	case "local":
		return PathFromDisk(path)
	case "webdav":
		return path // see slashIn
	}
	return rootPath(path)
}

// ToServer is the opposite of FromServer.
func (Names) ToServer(typ, path string) string {
	switch typ {
	case "local":
		return PathToDisk(path)
	case "webdav":
		return path
	}
	names := strings.Split(path, "/")
	for i, name := range names {
		names[i] = encoder.Standard.Decode(name)
	}
	return strings.Join(names, "/")
}

// Slash returns how the names of this connection write the character ／, or "" if nobody knows
// or if a name can also have a real slash. See queue.Names.
func (b *Backend) Slash() string {
	b.opening.mu.Lock()
	defer b.opening.mu.Unlock()
	return b.opening.slash
}

// slashIn is Slash for a provider with an encoding.
func slashIn(provider string, encoding encoder.MultiEncoder) string {
	switch {
	case encoding.Has(encoder.EncodeSlash):
		return "／" // as if it stood for a slash
	case provider == "webdav" && encoding == encoder.EncodeZero:
		return "／" // usually this backend does not touch names at all, not even with a quote sign
	case provider == "local" || provider == "sftp" || provider == "webdav":
		return realSlash
	}
	return ""
}

// realSlash is how rclone writes the character ／ itself.
const realSlash = "‛／"

// withoutTwins takes out all entries that share their path with another one, because the path
// leads to only one of them, and returns their names, one for each. That
// happens if two names become one path, and with services such as Google Drive, where a folder
// can have several files of the same name.
//
// A file and a folder with the same path stay. Object stores can have both, and what is asked
// about the one is never answered for the other.
func withoutTwins(f fs.Fs, entries []wire.Entry) (rest []wire.Entry, twins []string) {
	type key struct {
		path     string
		isFolder bool
	}
	seen := make(map[key]int, len(entries))
	for _, e := range entries {
		seen[key{e.Path, e.Kind == wire.Folder}]++
	}
	if len(seen) == len(entries) {
		return entries, nil
	}
	isObjectStore := !f.Features().CanHaveEmptyDirectories
	rest = slices.DeleteFunc(entries, func(e wire.Entry) bool {
		k := key{e.Path, e.Kind == wire.Folder}
		if seen[k] == 1 {
			return false
		}
		if k.isFolder && isObjectStore && isPlain(e.Name) {
			// The folder and the object that some programs store to mark it, for example in Azure
			// (backend/azureblob/azureblob.go:1338). The last one stays.
			seen[k]--
			return true
		}
		twins = append(twins, e.Name)
		return true
	})
	return rest, twins
}

// isPlain reports whether no encoding of rclone changes a name, so that no other name can look
// like it.
func isPlain(name string) bool {
	const all = ^encoder.MultiEncoder(encoder.EncodeRaw)
	return all.Encode(name) == name && all.Decode(name) == name
}

// HasSlash reports whether a name has a character in it that some server or system takes for a slash.
// rclone writes one in a name as ／.
func HasSlash(name string) bool { return strings.ContainsAny(encoder.Standard.Decode(name), `/\`) }

// encodingOf reads the option "encoding" of a backend. See httpClient.
func encodingOf(backend reflect.Value) encoder.MultiEncoder {
	return encoder.MultiEncoder(backend.Elem().FieldByName("opt").FieldByName("Enc").Uint())
}
