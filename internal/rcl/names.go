package rcl

import (
	"math"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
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

// encodingsOf returns the encoding of a connection that the engine opens, and that of the same one where rclone opens it below another one.
// value is its option "encoding". For all but the disk and SFTP, there is no difference, and both are 0.
//
// Nobody looks after the paths below another one, as setNames and ownPath do it for the first one. So the disk always gets the two that
// keepInside gives to servers: without them, a ／ in a path would be a slash, and lead to a place of the engine that nobody has recognised.
func encodingsOf(provider, value string) (own, below encoder.MultiEncoder, err error) {
	var chosen, always encoder.MultiEncoder
	switch provider {
	case "local":
		chosen, always = encoder.OS, encoder.EncodeSlash|encoder.EncodeDot
	case "sftp":
		chosen = encoder.Base
	default:
		return 0, 0, nil
	}
	if value != "" {
		if err := chosen.Set(value); err != nil {
			return 0, 0, wire.Errorf(wire.CodeOptionInvalid, "%w", err).WithField("encoding")
		}
	}
	return ownEncoding(provider, chosen), chosen | always, nil
}

// folderOf returns the folder on this computer that rclone opens for a root with an encoding.
func folderOf(path string, encoding encoder.MultiEncoder) string {
	drive := filepath.VolumeName(path)
	names := strings.Split(filepath.ToSlash(path[len(drive):]), "/")
	for i, name := range names {
		if name != "." && name != ".." { // see cleanRootPath in backend/local/local.go
			names[i] = encoding.FromStandardName(name)
		}
	}
	return drive + strings.Join(names, "/")
}

// readPath returns a path in a connection as rclone reads it where it opens that connection below another one. The engine writes a ／ in a
// name on a disk as ‛／, and rclone mostly as ／, because of the other encoding.
func readPath(c store.Connection, path string) string {
	own, below, _ := encodingsOf(c.Type, c.Options["encoding"]) // the backend says what is wrong with it
	return turnNames(path, own, below)
}

// placeOfRead returns where rclone finds a path that it reads like that, so it is the opposite of readPath. If the user has chosen the
// encoding of a disk, there can be names that the engine cannot write in this connection, but in the built-in one.
func placeOfRead(c store.Connection, path string) wire.Location {
	own, below, _ := encodingsOf(c.Type, c.Options["encoding"])
	at := wire.Location{Connection: c.ID, Path: turnNames(path, below, own)}
	if c.Type == "local" && own != localEncoding && turnNames(at.Path, own, below) != path {
		if root, err := rootBelow(c); err == nil {
			at = wire.Location{Connection: wire.LocalID, Path: strings.TrimLeft(PathFromDisk(folderOf(root+"/"+path, below)), "/")}
		}
	}
	return at
}

func turnNames(path string, from, to encoder.MultiEncoder) string {
	if from == to {
		return path
	}
	if !from.Has(encoder.EncodeSlash) {
		path = exactPath(path)
	}
	return to.ToStandardPath(from.FromStandardPath(path))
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
		most := longestName(f)
		if slices.ContainsFunc(strings.Split(path, "/"), func(name string) bool { return len(name) > most }) {
			return "", wire.Errorf(wire.CodeBadRequest, "a name in the path is too long for the encrypted folder on which this connection is built").WithField("path")
		}
		return path, nil
	}
	if encoding.Has(encoder.EncodeSlash) {
		return path, nil
	}
	return exactPath(path), nil
}

// longestName returns how many bytes a name can have for the encrypted folders that rclone opens below a backend. With a longer one its
// cipher ends the program, because a union asks its parts in goroutines of its own. A lens refuses such names by itself.
func longestName(f fs.Fs) int {
	most := math.MaxInt
	if below := f.Features().UnWrap; below != nil {
		most = longestName(below())
	}
	for _, part := range partsOf(f) {
		most = min(most, longestName(part))
	}
	if _, isCrypt := f.(*crypt.Fs); isCrypt {
		// The cipher takes 2,047 bytes, of which a chunker or a compress needs some. And what it makes of a name is longer: less than twice as
		// long and a block, also with the setting obfuscate.
		most = max(min(2000, most/2-16), 0)
	}
	return most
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

// DiskPath returns the path in the connection "local" for the file of this computer that rclone opens with a value of its option encoding.
func (*Runtime) DiskPath(path, encoding string) string {
	mask := encoder.MultiEncoder(encoder.OS)
	if encoding == "" || mask.Set(encoding) != nil || mask == encoder.OS {
		return path
	}
	drive := filepath.VolumeName(path)
	return PathFromDisk(drive + mask.FromStandardPath(path[len(drive):]))
}

// NameToDisk is PathToDisk for one name. A path of Windows can begin with a drive, and a name cannot: "a:b" is the name of a file at a server,
// and no b on a drive with the letter a.
func NameToDisk(name string) string {
	if localEncoding == encoder.EncodeRaw {
		return PathToDisk(name)
	}
	return localEncoding.FromStandardName(name)
}

// NameFromDisk is the opposite of NameToDisk.
func NameFromDisk(name string) string { return localEncoding.ToStandardName(name) }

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
