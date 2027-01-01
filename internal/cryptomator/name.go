package cryptomator

import (
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// This file is about names and folders (security/vault, "Directory IDs", "Filename Encryption" and "Name Shortening"). The tree of a vault is
// flat at the server: each folder has a place of its own below DataFolder, which follows from its id, and in the folder around it there is only
// an entry with its name and that id. So a folder can get another name, or go into another folder, and nothing in it changes.

const (
	sealedEnd = ".c9r" // of an encrypted name
	shortEnd  = ".c9s" // of a short one
	mostID    = 1000   // bytes in a DirFile. More are damage for the apps too (desktop/vault-events, "Broken Directory File Event")

	// MostSmall is how much a caller has to read of a DirFile, NameFile, LinkFile or BackupFile at most. More is damage.
	MostSmall = 64 << 10
	// mostName is how long an encrypted name can be. A server can invent one of any length, and each is tried several times.
	mostName = 4 << 10
)

var url = base64.URLEncoding.Strict() // with "=" at the end, as the examples of the description have it

// Folder is a folder of a vault, with its id. It comes from Root, NewFolder or Vault.Folder, never from a path.
type Folder struct {
	quiet
	v  *Vault
	id string
}

// Root is the folder that a person sees first. Its id is empty.
func (v *Vault) Root() Folder { return Folder{v: v} }

// NewFolder is a folder that nobody has made yet, with a random id.
func (v *Vault) NewFolder() Folder { return Folder{v: v, id: newID()} }

// newID makes a UUID (RFC 9562, section 5.4).
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

// Folder returns the folder to which a DirFile leads. Such a file is readable and not signed, so a server can let one lead to any folder of the
// vault, also to one around it: whoever goes through a tree has to notice when an id comes back. It can also invent an id, and then the folder
// has nothing in it that opens.
func (v *Vault) Folder(dirFile []byte) (Folder, error) {
	isID := func(b byte) bool { return b > ' ' && b < 0x7f } // "a random sequence of at most 36 ASCII chars"
	if len(dirFile) == 0 || len(dirFile) > mostID || slices.ContainsFunc(dirFile, func(b byte) bool { return !isID(b) }) {
		return Folder{}, fmt.Errorf("%s: %w: there is no id of a folder in it", DirFile, ErrDamaged)
	}
	return Folder{v: v, id: string(dirFile)}, nil
}

// ID is the content of the DirFile for this folder. At the server everybody can read it.
func (f Folder) ID() string { return f.id }

// Path is where the content of the folder is at the server, from the folder of the vault on.
func (f Folder) Path() (path string, err error) {
	err = f.v.with(func(k *keys) error {
		// "null" in aesSiv(dirId, null, …) means that nothing is sealed with it, and not an empty text: that would be another path.
		sum := sha1.Sum(k.names.seal([]byte(f.id)))
		hash := base32.StdEncoding.EncodeToString(sum[:])
		path = DataFolder + "/" + hash[:2] + "/" + hash[2:]
		return nil
	})
	return path, err
}

// Backup is the content of the BackupFile, which has to be in the place of each folder. If its DirFile gets lost, the names in it can still be
// opened with that. And cryptomator-cli remembers ids: if a folder has got another name meanwhile, and somebody makes a new one with the old name
// there, it takes the old id, and stops only because this file is there already. Without it, two folders have the same content from then on.
//
// The description says that it has the id "of its parent folder". What the apps write is the id of the folder in which the file is, and for the
// root a part without content.
func (f Folder) Backup() ([]byte, error) {
	s, err := f.v.NewSeal()
	if err != nil {
		return nil, err
	}
	stored, err := io.ReadAll(s.Reader(strings.NewReader(f.id)))
	if err != nil || f.id != "" {
		return stored, err
	}
	number := s.number(0, nil)
	return append(stored, s.c.box.Seal(number, number, nil, s.c.place(0))...), nil
}

// FolderOf returns the folder whose Backup this is.
func (v *Vault) FolderOf(backup []byte) (Folder, error) {
	id, err := v.OpenSmall(backup)
	if err != nil {
		return Folder{}, fmt.Errorf("%s: %w", BackupFile, err)
	}
	if len(id) == 0 {
		return v.Root(), nil
	}
	return v.Folder(id)
}

// Name is the name of a thing at the server.
type Name struct {
	Stored string // the entry in the folder
	Long   string // what has to be in its NameFile, or "" if the name was not shortened
}

// IsShort says that the name was too long. Then its entry is a folder also for a file.
func (n Name) IsShort() bool { return n.Long != "" }

// Content is where the bytes of a file with this name are, from its folder on.
func (n Name) Content() string {
	if n.IsShort() {
		return n.Stored + "/" + ContentFile
	}
	return n.Stored
}

// Name encrypts a name. The same name in another folder is another one, and "ü" is the same name in both of its forms in Unicode.
func (f Folder) Name(plain string) (n Name, err error) {
	if err := isName(plain); err != nil {
		return Name{}, err
	}
	err = f.v.with(func(k *keys) error {
		n = f.name(k, norm.NFC.String(plain))
		return nil
	})
	if err == nil && len(n.Stored)+len(n.Long) > mostName {
		return Name{}, fmt.Errorf("%w: it is too long", ErrName)
	}
	return n, err
}

// name seals with the id of the folder, also in the root, where that is an empty text.
func (f Folder) name(k *keys, plain string) Name {
	sealed := url.EncodeToString(k.names.seal([]byte(plain), []byte(f.id))) + sealedEnd
	if len(sealed) <= f.v.info.Longest {
		return Name{Stored: sealed}
	}
	return Name{Stored: short(sealed), Long: sealed}
}

func short(sealed string) string {
	sum := sha1.Sum([]byte(sealed))
	return url.EncodeToString(sum[:]) + shortEnd
}

// isName refuses what would be another place, and what no system can show.
func isName(plain string) error {
	switch {
	case plain == "", plain == ".", plain == "..":
		return fmt.Errorf("%w: a name cannot be %q", ErrName, plain)
	case strings.ContainsAny(plain, "/\x00"):
		return fmt.Errorf("%w: a name cannot have a slash or a NUL", ErrName)
	case !utf8.ValidString(plain):
		return fmt.Errorf("%w: a name has to be valid UTF-8", ErrName)
	}
	return nil
}

// LongestPlain is how many bytes a name can have before its encrypted form is shortened: 146 if Longest is 220.
func (i Info) LongestPlain() int { return max((i.Longest-len(sealedEnd))/4*3-16, 0) }

// Opened is a name that came from a server.
type Opened struct {
	Name string
	// Added is what another program has put around the encrypted name, as " (Created by Alice)" behind it, or "Copy of " in front: mostly a sync
	// program that had two versions of one file (desktop/sync-conflicts). Then Name does not lead to this entry, but to the one without that.
	Added string
}

// IsShort says that Open needs the content of the NameFile in this folder.
func IsShort(stored string) bool { return strings.HasSuffix(stored, shortEnd) }

// Open decrypts the name of an entry in the folder. long is the content of its NameFile if IsShort says so, and otherwise nil. ErrName: this is
// no name of this folder. A thing of another folder does not open here, and neither does one that somebody has put there.
//
// Name always leads back to stored: Folder.Name gives the same entry, unless something was Added. So a name is ErrName too that is in another
// form of Unicode, or that is long and not shortened. The apps do not show these either.
func (f Folder) Open(stored string, long []byte) (o Opened, err error) {
	err = f.v.with(func(k *keys) error {
		o, err = f.open(k, stored, long)
		return err
	})
	return o, err
}

func (f Folder) open(k *keys, stored string, long []byte) (Opened, error) {
	none := func(why string) (Opened, error) { return Opened{}, fmt.Errorf("%w: %s", ErrName, why) }
	if len(stored) > mostName || len(long) > mostName {
		return none("it is too long")
	}
	if IsShort(stored) {
		if len(long) == 0 {
			return Opened{}, fmt.Errorf("%s: %w: it is missing or empty", NameFile, ErrDamaged)
		}
		sealed := string(long)
		want := short(sealed)
		before, behind, is := strings.Cut(strings.TrimSuffix(stored, shortEnd), strings.TrimSuffix(want, shortEnd))
		if !is {
			return Opened{}, fmt.Errorf("%s: %w: it belongs to another name", NameFile, ErrDamaged)
		}
		text, is := strings.CutSuffix(sealed, sealedEnd)
		plain, ok := f.decrypt(k, text)
		if !is || !ok || f.name(k, norm.NFC.String(plain)) != (Name{Stored: want, Long: sealed}) {
			return none("its long name does not open")
		}
		return Opened{plain, before + behind}, nil
	}
	text, is := strings.CutSuffix(stored, sealedEnd)
	if !is {
		return none("it has another ending")
	}
	// The encrypted name is one of the words, and what stands around it was added. It can go on with letters that could belong to it, as in
	// "…-PC", so shorter and shorter beginnings are tried. A wrong one never opens: the chance is one in 2^128.
	for from := 0; from < len(text); {
		if !isURL(rune(text[from])) {
			from++
			continue
		}
		size := strings.IndexFunc(text[from:], func(r rune) bool { return !isURL(r) })
		if size < 0 {
			size = len(text) - from
		}
		// Nothing that is longer than Longest is one of our names, and a server that sends thousands of long ones must not keep the program busy.
		for end := from + min(size, f.v.info.Longest)&^3; end-from >= leastSealed; end -= 4 {
			if plain, ok := f.decrypt(k, text[from:end]); ok && f.name(k, norm.NFC.String(plain)) == (Name{Stored: text[from:end] + sealedEnd}) {
				return Opened{plain, text[:from] + text[end:]}, nil
			}
		}
		from += size
	}
	return none("it does not open")
}

// leastSealed is how many letters a name of one byte has when it is encrypted.
const leastSealed = 24

func isURL(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '='
}

func (f Folder) decrypt(k *keys, text string) (string, bool) {
	sealed, err := url.DecodeString(text)
	if err != nil {
		return "", false
	}
	plain, err := k.names.open(sealed, []byte(f.id))
	return string(plain), err == nil && isName(string(plain)) == nil
}

// Kind is what a thing in a vault is.
type Kind int

const (
	File Kind = iota + 1
	Directory
	Link
)

// KindOf says what a folder at the server stands for whose name is an encrypted or a short one, by the names of what is in it. A file with a
// name that was not shortened is a file there too, and needs no such question. ErrDamaged: it is none of them, or several. That can be a thing
// that another program is making at this moment.
func KindOf(names []string) (Kind, error) {
	var found []Kind
	for kind, name := range map[Kind]string{File: ContentFile, Directory: DirFile, Link: LinkFile} {
		if slices.Contains(names, name) {
			found = append(found, kind)
		}
	}
	if len(found) != 1 {
		return 0, fmt.Errorf("%w: it is no file, no folder and no link of a vault", ErrDamaged)
	}
	return found[0], nil
}

// BackupName is the name under which the apps keep a copy of one of the two key files. It comes from the content.
func BackupName(file string, content []byte) string {
	sum := sha256.Sum256(content)
	return file + "." + strings.ToUpper(hex.EncodeToString(sum[:4])) + ".bkup"
}
