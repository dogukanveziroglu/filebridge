package cryptomator

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"strings"
)

// This file reads and writes ConfigFile (security/architecture, "Vault Configuration"): a JWT (RFC 7519) that both master keys have signed.

const (
	mostConfig = 64 << 10 // the size of ConfigFile, which mostly has 300 bytes
	keyInPlace = "masterkeyfile:" + KeyFile

	mostLongest = 1 << 10 // no server takes a longer name
)

// signatures are those of the description, "alg" in RFC 7518. "none" is not among them, or anybody could sign.
var signatures = map[string]func() hash.Hash{"HS256": sha256.New, "HS384": sha512.New384, "HS512": sha512.New}

type configHead struct {
	Key  string `json:"kid"`
	Type string `json:"typ"`
	Sign string `json:"alg"`
}

type config struct {
	Format  int    `json:"format"`
	Longest int    `json:"shorteningThreshold"`
	ID      string `json:"jti"`
	Cipher  string `json:"cipherCombo"`
}

// token is a ConfigFile that nobody has verified yet.
type token struct {
	head   configHead
	config config
	signed string // the part of the file over which the signature is
	mac    []byte
}

func readConfig(content []byte) (token, error) {
	var t token
	damaged := fmt.Errorf("%s: %w: it is not as Cryptomator writes it", ConfigFile, ErrDamaged)
	// A line break at the end is no reason to refuse it: people copy such files by hand. It is not a part of what was signed.
	text := strings.TrimRight(string(content), "\r\n")
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return t, damaged
	}
	strict := base64.RawURLEncoding.Strict()
	head, err1 := strict.DecodeString(parts[0])
	body, err2 := strict.DecodeString(parts[1])
	mac, err3 := strict.DecodeString(parts[2])
	if errors.Join(err1, err2, err3) != nil || strings.ContainsAny(text, "\r\n") {
		return t, damaged
	}
	if json.Unmarshal(head, &t.head) != nil || json.Unmarshal(body, &t.config) != nil {
		return t, damaged
	}
	t.signed, t.mac = parts[0]+"."+parts[1], mac
	return t, nil
}

// usable says why this package cannot open such a vault, whether what it says is true or not. That is asked before the passphrase, because no
// passphrase helps then.
func (t token) usable() error {
	c := t.config
	switch {
	case strings.HasPrefix(t.head.Key, "hub+"):
		return fmt.Errorf("%w: it is at a Cryptomator Hub", ErrKeyElsewhere)
	case t.head.Key != keyInPlace:
		return fmt.Errorf("%w: it is at %s", ErrKeyElsewhere, printable(t.head.Key))
	case c.Format != 8:
		return fmt.Errorf("%w: %s has format %d, and this program knows 7 and 8", ErrFormat, ConfigFile, c.Format)
	case ways[c.Cipher] == nil:
		return fmt.Errorf("%w: the vault encrypts with %s", ErrFormat, printable(c.Cipher))
	case signatures[t.head.Sign] == nil:
		return fmt.Errorf("%w: %s is signed with %s", ErrFormat, ConfigFile, printable(t.head.Sign))
	case c.Longest < 1 || c.Longest > mostLongest:
		return fmt.Errorf("%w: encrypted names have at most %d characters there", ErrFormat, c.Longest)
	}
	return nil
}

func (t token) info() Info {
	return Info{Format: t.config.Format, Cipher: t.config.Cipher, Longest: t.config.Longest, ID: t.config.ID}
}

func (t token) sign(k *keys) []byte {
	h := hmac.New(signatures[t.head.Sign], k.raw[:])
	h.Write([]byte(t.signed))
	return h.Sum(nil)
}

func (t token) isSignedWith(k *keys) bool { return hmac.Equal(t.sign(k), t.mac) }

func writeConfig(c config, k *keys) ([]byte, error) {
	t := token{head: configHead{Key: keyInPlace, Type: "JWT", Sign: "HS256"}, config: c}
	return t.write(k)
}

func (t token) write(k *keys) ([]byte, error) {
	head, err := json.Marshal(t.head)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(t.config)
	if err != nil {
		return nil, err
	}
	url := base64.RawURLEncoding
	t.signed = url.EncodeToString(head) + "." + url.EncodeToString(body)
	return []byte(t.signed + "." + url.EncodeToString(t.sign(k))), nil
}

// Look says what a folder claims to be, without a passphrase. ErrNoVault: it is none. Any other error says why this package cannot open it, so
// there is no reason to ask for the passphrase.
func Look(ctx context.Context, files Files) (Info, error) {
	info, _, _, _, err := look(ctx, files)
	return info, err
}

// look also returns the content of KeyFile, what is in it, and what ConfigFile says, which is nil in format 7.
func look(ctx context.Context, files Files) (Info, []byte, keyFile, *token, error) {
	none := func(err error) (Info, []byte, keyFile, *token, error) { return Info{}, nil, keyFile{}, nil, err }
	var said *token
	text, err := files.Read(ctx, ConfigFile, mostConfig)
	switch {
	case err == nil:
		t, err := readConfig(text)
		if err != nil {
			return none(err)
		}
		if err := t.usable(); err != nil {
			return none(err)
		}
		said = &t
	case !errors.Is(err, fs.ErrNotExist):
		return none(fmt.Errorf("%s: %w", ConfigFile, err))
	}
	content, err := files.Read(ctx, KeyFile, mostKey)
	switch {
	case errors.Is(err, fs.ErrNotExist) && said == nil:
		return none(ErrNoVault)
	case errors.Is(err, fs.ErrNotExist):
		return none(fmt.Errorf("%w: %s is missing", ErrKeyElsewhere, KeyFile))
	case err != nil:
		return none(fmt.Errorf("%s: %w", KeyFile, err))
	}
	key, err := readKeyFile(content)
	if err != nil {
		return none(err)
	}
	if said != nil {
		return said.info(), content, key, said, nil
	}
	switch v := key.Version; {
	case v == 7:
		return Info{Format: 7, Cipher: SIVCTRMAC, Longest: usualLongest}, content, key, nil, nil
	case v > 0 && v < 7:
		return none(fmt.Errorf("%w: the vault has format %d. Open it once with the app of Cryptomator, which brings it to format 8", ErrFormat, v))
	}
	// Format 8 or later without ConfigFile. Nobody may guess what was in it: the signature is there so that no server can choose that.
	return none(fmt.Errorf("%w: %s is missing", ErrDamaged, ConfigFile))
}

// Open opens a vault with its passphrase, and changes nothing.
func Open(ctx context.Context, files Files, passphrase string) (*Vault, error) {
	v, _, _, err := open(ctx, files, passphrase)
	return v, err
}

// open also returns the content of KeyFile and its version.
func open(ctx context.Context, files Files, passphrase string) (*Vault, []byte, int, error) {
	info, content, key, said, err := look(ctx, files)
	if err != nil {
		return nil, nil, 0, err
	}
	if err := ctx.Err(); err != nil { // scrypt takes a while, and nothing stops it
		return nil, nil, 0, err
	}
	k, err := key.open(passphrase)
	if err != nil {
		return nil, nil, 0, err
	}
	if said != nil && !said.isSignedWith(k) {
		k.clear()
		return nil, nil, 0, ErrOtherKey
	}
	if said == nil && !key.isVersionOf(k) {
		k.clear()
		return nil, nil, 0, fmt.Errorf("%s: %w: its version was not written with this key", KeyFile, ErrDamaged)
	}
	v, err := newVault(info, k)
	return v, content, key.Version, err
}

// Is reports whether what is in the folder now is this vault: its keys have signed ConfigFile, or in format 7 the version in KeyFile. ErrOtherKey:
// it is another one. A new passphrase changes nothing about that. The other errors are those of Look.
func (v *Vault) Is(ctx context.Context, files Files) error {
	_, _, key, said, err := look(ctx, files)
	if err != nil {
		return err
	}
	return v.with(func(k *keys) error {
		if said != nil && !said.isSignedWith(k) || said == nil && !key.isVersionOf(k) {
			return ErrOtherKey
		}
		return nil
	})
}

// KeyFiles are the two files that open a vault together with the passphrase. Config is nil in format 7. Whoever has a copy of them opens a copy of
// the vault, also with the passphrase of that day.
type KeyFiles struct{ Config, Key []byte }

// Look checks the format of saved copies without the passphrase. Only OpenWith can verify their signatures.
func (f KeyFiles) Look() (Info, error) {
	if len(f.Config) > mostConfig || len(f.Key) > mostKey {
		return Info{}, ErrDamaged
	}
	return Look(context.Background(), copies(f))
}

// ReadKeyFiles returns the two files as they are now, once they say that this package can open the vault.
func ReadKeyFiles(ctx context.Context, files Files) (KeyFiles, Info, error) {
	kept := &keeper{Files: files}
	info, key, _, _, err := look(ctx, kept)
	return KeyFiles{Config: kept.config, Key: key}, info, err
}

type keeper struct {
	Files
	config []byte
}

func (k *keeper) Read(ctx context.Context, path string, most int64) ([]byte, error) {
	content, err := k.Files.Read(ctx, path, most)
	if err == nil && path == ConfigFile {
		k.config = content
	}
	return content, err
}

// OpenWith opens a vault with copies of its two files, without asking for anything else.
func OpenWith(ctx context.Context, files KeyFiles, passphrase string) (*Vault, error) {
	return Open(ctx, copies(files), passphrase)
}

// copies are Files that nobody can change.
type copies KeyFiles

var errCopies = errors.New("these are only copies of the two files of a vault")

func (c copies) Read(_ context.Context, path string, _ int64) ([]byte, error) {
	switch {
	case path == ConfigFile && len(c.Config) > 0:
		return c.Config, nil
	case path == KeyFile && len(c.Key) > 0:
		return c.Key, nil
	}
	return nil, fs.ErrNotExist
}

func (copies) Create(context.Context, string, []byte) error          { return errCopies }
func (copies) Replace(context.Context, string, []byte, []byte) error { return errCopies }
func (copies) MakeFolder(context.Context, string) error              { return errCopies }
