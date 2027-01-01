// Package cryptomator knows the format of the vaults of Cryptomator, versions 7 and 8, and nothing else of filebridge. It asks no server: it
// gets bytes, and Files for the few small files of a vault.
//
// It is written from the public description of the format, and from the RFCs that this names. No code of Cryptomator was read for it:
//
//   - https://docs.cryptomator.org/security/architecture/ has the two key files,
//   - https://docs.cryptomator.org/security/vault/ has names, folders and contents with SIV_GCM,
//   - https://github.com/cryptomator/docs/blob/1.6/source/security/architecture.rst has contents with SIV_CTRMAC, which the newer pages leave out,
//   - https://docs.cryptomator.org/misc/vault-format-history/ has what is different in format 7.
//
// What these pages leave open was tried with cryptomator-cli, and the comments say so. How a vault becomes a connection is in
// docs/design/cryptomator.md.
//
// The words here: a head is what the description calls a file header, a part is a chunk, and stored is what the server has.
package cryptomator

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
)

// The names that a vault has at the server. All of them are readable there.
const (
	ConfigFile  = "vault.cryptomator"     // says which format it is. Format 7 has none
	KeyFile     = "masterkey.cryptomator" // has the two master keys, encrypted with the passphrase
	DataFolder  = "d"                     // has everything else
	DirFile     = "dir.c9r"               // in the folder with the name of a folder: the id of that folder, readable
	LinkFile    = "symlink.c9r"           // in the folder with the name of a link: where it leads
	ContentFile = "contents.c9r"          // in the folder with the short name of a file: its content
	NameFile    = "name.c9s"              // in each folder with a short name: the long one
	BackupFile  = "dirid.c9r"             // in the place of a folder: the id of the same folder once more, encrypted
)

// The reasons why a vault cannot be used, or something in it. Errors of this package have one of them in their chain, and never a secret.
var (
	// ErrNoVault: neither of the two key files is there.
	ErrNoVault = errors.New("there is no vault of Cryptomator here")
	// ErrPassphrase: nobody can tell a wrong passphrase from a key file that was changed.
	ErrPassphrase = errors.New("this is not the passphrase of the vault, or its file " + KeyFile + " was changed")
	// ErrOtherKey: the passphrase is right, but this key has not signed the vault.
	ErrOtherKey = errors.New("the key in " + KeyFile + " belongs to another vault, or " + ConfigFile + " was changed")
	// ErrFormat: the vault is older or newer than what this package knows.
	ErrFormat = errors.New("this format is not supported")
	// ErrKeyElsewhere: the key is at a Cryptomator Hub, or in another place than the vault.
	ErrKeyElsewhere = errors.New("the key of the vault is not in its folder")
	// ErrDamaged: something is not as Cryptomator writes it, was changed, or is at another place than the one for which it was written.
	ErrDamaged = errors.New("damaged, or changed on the server")
	// ErrSize: the content is shorter or longer than what was said before. Another program can be writing it.
	ErrSize = errors.New("has another size than before")
	// ErrName: a vault cannot have this name, or what the server has there is no name of this folder of the vault.
	ErrName = errors.New("no name in this folder of the vault")
	// ErrLocked: the vault was locked, and its keys are gone.
	ErrLocked = errors.New("the vault is locked")
)

// Files is how the small files of a vault are read and written. A path begins in the folder of the vault and has slashes. Errors are those of
// the server, but fs.ErrNotExist and fs.ErrExist have to be in the chain where they apply.
type Files interface {
	// Read returns a whole file. It gives up with an error if there are more bytes than most.
	Read(ctx context.Context, path string, most int64) ([]byte, error)
	// Create makes a new file, and never replaces one.
	Create(ctx context.Context, path string, content []byte) error
	// Replace puts new content in the place of a file, in one step, and only if the file still has the content was.
	Replace(ctx context.Context, path string, was, content []byte) error
	// MakeFolder makes a folder and those above it. It is no error if it is there.
	MakeFolder(ctx context.Context, path string) error
}

// Info is what a vault says about itself. Before it was opened, this is only a claim: whoever can write there can have written it.
type Info struct {
	Format  int    // 7 or 8
	Cipher  string // SIVGCM or SIVCTRMAC
	Longest int    // how many characters an encrypted name has at most before it gets a short one, mostly 220
	ID      string // of the vault, or "" in format 7
}

// The two ways to encrypt contents, as ConfigFile names them. The apps write SIVGCM. SIVCTRMAC is the only one in the documentation of version 1.6
// and before, and so that of format 7.
const (
	SIVGCM    = "SIV_GCM"
	SIVCTRMAC = "SIV_CTRMAC"
)

// usualLongest is the only one of format 7, and that of new vaults (security/vault, "Name Shortening").
const usualLongest = 220

// Vault is one whose passphrase was right. Several can use it at the same time.
type Vault struct {
	quiet
	info Info
	way  *way

	mu   sync.RWMutex
	keys *keys // nil once it is locked
}

// keys are the two master keys and what is made of them.
type keys struct {
	raw   [2 * keySize]byte // for contents, and then the one for names and signatures, in the order in which they sign ConfigFile
	names *siv
}

// keySize is that of each master key, and of the key of a file.
const keySize = 32

func (k *keys) content() []byte { return k.raw[:keySize] }
func (k *keys) mac() []byte     { return k.raw[keySize:] }

func newKeys(content, mac []byte) (*keys, error) {
	k := &keys{}
	copy(k.content(), content)
	copy(k.mac(), mac)
	var err error
	// The description calls it aesSiv(name, folder, encryptionMasterKey, macMasterKey). In the RFC the key of the MAC is the first one.
	k.names, err = newSIV(k.mac(), k.content())
	return k, err
}

func (k *keys) clear() {
	clear(k.raw[:])
	k.names = nil
}

func newVault(info Info, k *keys) (*Vault, error) {
	w := ways[info.Cipher]
	if w == nil {
		return nil, fmt.Errorf("%w: the vault encrypts with %s", ErrFormat, printable(info.Cipher))
	}
	return &Vault{info: info, way: w, keys: k}, nil
}

// Info returns what is certain now, because the key of the vault has signed it. Format 7 has no signature, and nothing to choose.
func (v *Vault) Info() Info { return v.info }

// Mark is the same text for two vaults with the same keys, and another one otherwise. It says nothing about the keys. With it, somebody who has
// saved a connection notices that another vault is in its place. Info.ID is not enough: format 7 has none, and the apps write a new one when
// they make a lost ConfigFile again (desktop/vault-recovery).
func (v *Vault) Mark() (mark string, err error) {
	err = v.with(func(k *keys) error {
		h := hmac.New(sha256.New, k.raw[:])
		h.Write([]byte("filebridge: which vault this is"))
		mark = hex.EncodeToString(h.Sum(nil)[:16])
		return nil
	})
	return mark, err
}

// Lock forgets the keys. From then on everything answers ErrLocked, also what was begun before. The master keys are overwritten. What Go has
// made of them for its ciphers cannot be, and neither can the passphrase, which is a string. They stay in memory until something else needs it.
func (v *Vault) Lock() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.keys != nil {
		v.keys.clear()
		v.keys = nil
	}
}

// with calls use with the keys, and they stay until it returns. A Folder that came with an error has no vault, and nothing opens there either.
func (v *Vault) with(use func(*keys) error) error {
	if v == nil {
		return ErrLocked
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.keys == nil {
		return ErrLocked
	}
	return use(v.keys)
}

// quiet is in everything that has a key, or leads to one. So none of it can get into a log, whatever the verb.
type quiet struct{}

func (quiet) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "(a part of a vault)") }

// printable is for a text that the server has given, in an error.
func printable(s string) string {
	const most = 40
	if len(s) > most {
		return fmt.Sprintf("%.*q…", most, s)
	}
	return fmt.Sprintf("%q", s)
}
