package lens

import (
	"crypto/aes"
	"errors"
	"maps"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/encoder"
	"github.com/rclone/rclone/lib/version"
)

// This file is what crypt does with names and bytes. The format is the one of rclone, see docs/content/crypt.md there. Names go through
// its own code. For the bytes, see content.go.

// Key is what the passwords and the settings of an encrypted folder make.
type Key struct {
	cipher  *crypt.Cipher
	of      string            // the id of the connection, if it is from KeyOf
	options map[string]string // of the connection, from which it was made
	// hidesFolders says that the names of folders are encrypted, and with them those of all files.
	hidesFolders bool
	suffix       string // what a file has at its end if its name can be read
	keepsContent bool   // only the names are encrypted
	content      [32]byte
}

// cryptDefaults are the settings of rclone. It reads them only from the options of its command line.
var cryptDefaults = map[string]string{"filename_encryption": "standard", "directory_name_encryption": "true", "filename_encoding": "base32", "suffix": ".bin"}

// Matters reports whether an option of an encrypted folder is a setting, and no password, that is not the usual one.
func Matters(name, value string) bool {
	usual, isSetting := cryptDefaults[name]
	return isSetting && value != "" && value != usual || name == "no_data_encryption" && value == "true"
}

// Setting returns a setting in the one way in which filebridge saves and compares it. rclone takes some of them in several.
func Setting(name, value string) string {
	switch isSuffix := name == "suffix" && value != ""; {
	case name == "filename_encryption", name == "filename_encoding":
		return strings.ToLower(value)
	case isSuffix && strings.EqualFold(value, "none"):
		return "none"
	case isSuffix && !strings.HasPrefix(value, "."):
		return "." + value
	}
	return value
}

// NewKey makes a key of the options of a connection, with the passwords in the hidden form of rclone. It takes a moment, because that makes
// it hard to guess a password. The error is option_invalid. Whoever calls it tells the redactor about the password before.
func NewKey(options map[string]string) (*Key, error) {
	k, err := newKeyWithoutContent(options)
	if err != nil {
		return nil, err
	}
	password, _ := obscure.Reveal(options["password"]) // the cipher has both already
	password2, _ := obscure.Reveal(options["password2"])
	k.content, err = contentKey(password, password2)
	return k, err
}

// With returns a key of the same passwords with other settings.
func (k *Key) With(settings map[string]string) (*Key, error) {
	options := maps.Clone(settings)
	if options == nil {
		options = map[string]string{}
	}
	options["password"], options["password2"] = k.options["password"], k.options["password2"]
	other, err := newKeyWithoutContent(options)
	if err == nil {
		other.content = k.content
	}
	return other, err
}

func newKeyWithoutContent(options map[string]string) (*Key, error) {
	settings := configmap.Simple{}
	for name, value := range cryptDefaults {
		if settings[name] = value; options[name] != "" { // rclone does not see an empty one either
			settings[name] = options[name]
		}
	}
	// Without the others that rclone has: damaged blocks would come as zeros without an error, or plain names would be in the log.
	settings["password"], settings["password2"] = options["password"], options["password2"]
	if password, err := obscure.Reveal(settings["password"]); err != nil || password == "" { // rclone makes a key of zeros of an empty one
		return nil, wire.Errorf(wire.CodeOptionInvalid, "the password of this encrypted folder is missing or damaged").WithField("password")
	}
	cipher, err := crypt.NewCipher(settings)
	if err != nil {
		return nil, wire.Errorf(wire.CodeOptionInvalid, "%w", err)
	}
	hidesFolders, err := strconv.ParseBool(settings["directory_name_encryption"])
	if err != nil {
		return nil, wire.Errorf(wire.CodeOptionInvalid, "%w", err).WithField("directory_name_encryption")
	}
	k := &Key{cipher: cipher, options: maps.Clone(options)}
	k.keepsContent, _ = strconv.ParseBool(options["no_data_encryption"])
	if cipher.NameEncryptionMode() == crypt.NameEncryptionOff {
		k.suffix = cipher.EncryptFileName("")
	} else {
		k.hidesFolders = hidesFolders
	}
	return k, nil
}

// KeyOf returns the key of an encrypted folder. It is the same one until the connection has other options.
func (t *Table) KeyOf(c store.Connection) (*Key, error) {
	t.mu.Lock()
	known := t.keys[c.ID]
	t.mu.Unlock()
	if known != nil && maps.Equal(known.options, c.Options) {
		return known, nil
	}
	t.learn(c)
	made, err := NewKey(c.Options)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if known := t.keys[c.ID]; known != nil && maps.Equal(known.options, c.Options) { // somebody else was quicker
		return known, nil
	}
	made.of, t.keys[c.ID] = c.ID, made
	return made, nil
}

// isSame reports whether two keys from KeyOf are those of one connection with the same options. Between two calls, somebody can have called
// Forget for a change that has nothing to do with the password.
func (k *Key) isSame(other *Key) bool {
	return k.of == other.of && maps.Equal(k.options, other.options)
}

// Forget takes away the key of a connection that has another password or is gone.
func (t *Table) Forget(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.keys, id)
}

// isOwn reports whether a name in a folder is the same at every server, encrypted or not: that of a trash, of the folder of an operation in
// one, and of an unfinished copy. So the trash of an encrypted folder is the one of the connection below, and whoever uses that knows it.
//
// A trash with an operation in its own name has the deleted things directly in it, and what a user has called a folder never stays plain.
func isOwn(above, name string, kind wire.EntryKind) bool {
	isIn := func(trash string) bool { return names.Key(above, true) == names.Key(trash, true) }
	return names.IsTemporary(name) || kind == wire.Folder && (names.IsTrash(name) || isIn(names.Trash) || isIn(names.VisibleTrash))
}

// longestName is how long a name can be, whatever the server takes: rclone's cipher panics after 2,048 bytes, and there is at least one more
// to fill them up.
const longestName = 2047

// check returns an error if a path cannot be written in the folder below, or would come back as another one. With the end of an older
// version in front of its ending, rclone takes the name of a file apart and puts it together in another way. An obfuscated name can get such
// an end although the plain one has none. And a file that is called “．” has a sign in front, so that nobody takes it for the folder itself.
// With readable names and an ending, it is no such name any more, and the server shows the sign as a part of it.
func (k *Key) check(path string, kind wire.EntryKind) error {
	parts := strings.Split(path, "/")
	above := ""
	for i, name := range parts {
		if len(name) > longestName {
			return wire.Errorf(wire.CodeBadRequest, "“%s…” is too long for an encrypted folder", strings.ToValidUTF8(name[:50], "")).WithField("path")
		}
		if stored := k.cipher.EncryptDirName(name); (i < len(parts)-1 || kind == wire.Folder) && !isOwn(above, name, wire.Folder) &&
			k.cipher.NameEncryptionMode() == crypt.NameEncryptionObfuscated && encoder.Standard.Encode(encoder.Standard.Decode(stored)) != stored {
			return wire.Errorf(wire.CodeBadRequest, "no folder in this encrypted folder can have the name %q, because neither filebridge nor rclone would find it again", name).WithField("path")
		}
		if i == len(parts)-1 && kind != wire.Folder {
			stored := k.name(above, name, kind)
			if back, _ := k.opened(above, stored, kind); back != name || encoder.Standard.Encode(encoder.Standard.Decode(stored)) != stored {
				return wire.Errorf(wire.CodeBadRequest, "no file in an encrypted folder can have the name %q, because rclone would show it with another one%w", name, silent{errNoForm}).WithField("path")
			}
		}
		above = name
	}
	return nil
}

// errNoForm means that only a folder can have a name.
var errNoForm = errors.New("no file can have this name")

// written returns how a path is written in the folder below. kind is that of its last name: a file or a folder. An empty name stays one,
// so the path has as many names as before. Whoever calls it has asked check.
func (k *Key) written(path string, kind wire.EntryKind) string {
	if path == "" {
		return ""
	}
	parts := strings.Split(path, "/")
	above := ""
	for i, name := range parts {
		is := wire.Folder
		if i == len(parts)-1 {
			is = kind
		}
		parts[i], above = k.name(above, name, is), name
	}
	return strings.Join(parts, "/")
}

// openedPath is the opposite of written. It is not ok if one of the names is none of ours.
func (k *Key) openedPath(path string, kind wire.EntryKind) (plain string, ok bool) {
	parts := strings.Split(path, "/")
	above := ""
	for i, name := range parts {
		as := wire.Folder
		if i == len(parts)-1 {
			as = kind
		}
		shown, is := k.opened(above, name, as)
		if is != isOpen {
			return "", false
		}
		parts[i], above = shown, name
	}
	return strings.Join(parts, "/"), true
}

// WrittenFolder returns how the path of a folder is written.
func (k *Key) WrittenFolder(path string) string { return k.written(path, wire.Folder) }

// name returns how one name is written. above is the one of its folder, or "".
func (k *Key) name(above, name string, kind wire.EntryKind) string {
	switch {
	case name == "" || isOwn(above, name, kind):
		return name
	case kind == wire.Folder:
		return k.cipher.EncryptDirName(name)
	}
	return k.cipher.EncryptFileName(name)
}

// opening says what has become of a name at the server.
type opening int

const (
	isForeign opening = iota // none of our names is written like that
	isUseless                // it opens, but nobody can use it in a path
	isOpen
)

// opened is the opposite of name. A name is ours only if it is written in exactly this way: rclone also opens others, such as one in capital
// letters, but the path to it would lead nowhere.
func (k *Key) opened(above, name string, kind wire.EntryKind) (plain string, is opening) {
	if plain, is = k.openedAs(above, name, kind); is == isForeign {
		// ␀ is a letter of base32768, and obfuscating makes a ／ of other signs. A list writes both with a quote sign in front, unless the
		// server has no such names itself, and the path to them leads there without it.
		if bare := unquoted.Replace(name); bare != name {
			if other, isIt := k.openedAs(above, bare, kind); isIt == isOpen {
				return other, isIt
			}
		}
	}
	return plain, is
}

var unquoted = strings.NewReplacer("‛␀", "␀", "‛／", "／")

func (k *Key) openedAs(above, name string, kind wire.EntryKind) (plain string, is opening) {
	if isOwn(above, name, kind) {
		if names.IsTemporary(name) {
			return name, isForeign
		}
		return name, isOpen
	}
	open := k.cipher.DecryptFileName
	if kind == wire.Folder {
		open = k.cipher.DecryptDirName
	}
	plain, err := open(name)
	switch {
	case err != nil:
		return name, isForeign
	case strings.ContainsAny(plain, "/\x00") || CheckPath(plain) != nil:
		return name, isUseless
	case plain == "" || k.name(above, plain, kind) != name:
		return name, isForeign
	}
	return plain, isOpen
}

// Opens returns the name that the user knows for one in an encrypted folder. It is not ok if none of ours is written like that. above is the
// name of its folder, or "".
func (k *Key) Opens(above, name string, kind wire.EntryKind) (plain string, ok bool) {
	return Place{keys: []*Key{k}}.Opens(above, name, kind)
}

// Proves reports whether a name that has opened says that the password is right. With a wrong one, one name in 254 opens, but hardly any to
// readable text. Names that everybody can read, or nearly, say nothing.
func (k *Key) Proves(plain string) bool {
	return k.HidesNames() && !names.IsTrash(plain) && utf8.ValidString(plain) && !strings.ContainsFunc(plain, unicode.IsControl)
}

// HidesNames reports whether the names of files are encrypted, and not only changed so that nobody reads them by mistake.
func (k *Key) HidesNames() bool {
	return k.cipher.NameEncryptionMode() == crypt.NameEncryptionStandard
}

// KeepsNames reports whether everybody can read the names of files at the server, and there is at most an ending behind them.
func (k *Key) KeepsNames() bool { return k.cipher.NameEncryptionMode() == crypt.NameEncryptionOff }

// KeepsContent reports whether only the names are encrypted.
func (k *Key) KeepsContent() bool { return k.keepsContent }

// LooksWritten reports whether a name looks like an encrypted one, whatever the password is: it has the letters and the length of one of the
// encodings. A long name of small letters and digits, such as a hash, is often one in base64 too, so there it needs both cases. Its last letter
// has bits that rclone leaves at zero, so a name of somebody else, such as Conference-Photos-2026, looks like one only if it ends with A, Q, g
// or w.
func LooksWritten(name string) bool {
	isWith := func(is func(rune) bool) bool { return strings.ContainsFunc(name, is) }
	_, name = version.Remove(name)
	for encoding, isLike := range map[string]bool{
		"base32":    !isWith(unicode.IsUpper),
		"base64":    isWith(unicode.IsLower) && isWith(unicode.IsUpper),
		"base32768": len(name) > 0 && !isWith(func(r rune) bool { return r < utf8.RuneSelf }),
	} {
		if !isLike {
			continue
		}
		if enc, err := crypt.NewNameEncoding(encoding); err == nil {
			if raw, err := enc.DecodeString(name); err == nil && len(raw) > 0 && len(raw)%aes.BlockSize == 0 && enc.EncodeToString(raw) == name {
				return true
			}
		}
	}
	return false
}

// longest returns how many bytes a name can have if there is room for a number of bytes where it is written.
func (k *Key) longest(room int) int {
	switch k.cipher.NameEncryptionMode() {
	case crypt.NameEncryptionOff:
		return max(room-len(k.suffix), 0)
	case crypt.NameEncryptionObfuscated: // a number and a dot
		return max(room-len("255."), 0)
	}
	for longest := aes.BlockSize - 1; ; longest += aes.BlockSize { // the longest that has this many blocks
		needs := utf8.RuneCountInString(k.cipher.EncryptFileName(strings.Repeat("a", longest)))
		if k.options["filename_encoding"] == "base32768" { // a few of its letters have only two bytes
			needs *= 3
		}
		if needs > room {
			return max(longest-aes.BlockSize, 1)
		}
	}
}
