// Package testvault reads and writes encrypted folders with rclone's own cipher, for tests. Nothing in it comes from internal/rcl/lens, so a
// test that looks at a folder with it does not believe what the engine says about names and contents.
package testvault

import (
	"bytes"
	"io"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/encoder"
)

// Key is that of an encrypted folder.
type Key struct{ cipher *crypt.Cipher }

// rclone makes what it needs for that with the first password, and two tests can be the first at the same time.
var _ = obscure.MustObscure("")

// Hidden returns a password in the form in which rclone saves it.
func Hidden(password string) string { return obscure.MustObscure(password) }

// New returns the key for passwords as somebody types them. settings are the options of rclone that are not the usual ones.
func New(password, second string, settings map[string]string) (*Key, error) {
	options := configmap.Simple{"password": Hidden(password), "filename_encryption": "standard", "directory_name_encryption": "true", "filename_encoding": "base32", "suffix": ".bin"}
	if second != "" {
		options["password2"] = Hidden(second)
	}
	for name, value := range settings {
		options[name] = value
	}
	cipher, err := crypt.NewCipher(options)
	return &Key{cipher}, err
}

// Name returns the name that something with a name on a disk has at the server. Between the two, rclone writes some characters in another way,
// such as a line break.
func (k *Key) Name(plain string, isFolder bool) string {
	write := k.cipher.EncryptFileName
	if isFolder {
		write = k.cipher.EncryptDirName
	}
	return encoder.Standard.Decode(write(encoder.Standard.Encode(plain)))
}

// Shown returns the name on a disk for one at the server.
func (k *Key) Shown(stored string, isFolder bool) (string, error) {
	open := k.cipher.DecryptFileName
	if isFolder {
		open = k.cipher.DecryptDirName
	}
	plain, err := open(encoder.Standard.Encode(stored))
	return encoder.Standard.Decode(plain), err
}

// Size returns how large the content is of a file that has this size at the server.
func (k *Key) Size(stored int64) (int64, error) { return k.cipher.DecryptedSize(stored) }

// Seal returns the bytes that rclone would store for a content.
func (k *Key) Seal(plain []byte) ([]byte, error) {
	sealed, err := k.cipher.EncryptData(bytes.NewReader(plain))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(sealed)
}

// Open returns the content of a file.
func (k *Key) Open(stored io.ReadCloser) (io.ReadCloser, error) { return k.cipher.DecryptData(stored) }
