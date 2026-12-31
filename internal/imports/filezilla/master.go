package filezilla

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

// The master password. FileZilla makes a private key of it, and each password is locked with the public half, so that saving one needs no
// question. The makers describe the parts on their page about the master password: PBKDF2 with SHA-256, X25519 with a new key for each
// password, and AES-256 with a key and a nonce out of SHA-256. In which order the parts go into that was found by trying, with a password
// that their library had locked, see TestMasterPassword.

const (
	part   = 32 // bytes of a key and of a salt
	rounds = 100_000
	// maxLocks is how many different master passwords are tried. Each try takes long on purpose.
	maxLocks = 4
)

// masterKey opens the passwords that are locked with one public key.
type masterKey struct {
	lock    string // the public key and its salt, as it stands in the file
	private *ecdh.PrivateKey
	public  []byte
	salt    []byte
}

// openAny returns the key of the first lock that a master password opens, or nil. A file has several if the password was changed while
// something was not saved.
func openAny(locks []string, master string) *masterKey {
	if master == "" {
		return nil
	}
	for _, lock := range locks[:min(len(locks), maxLocks)] {
		both, err := bytesOf(lock)
		if err != nil || len(both) != 2*part {
			continue
		}
		k := &masterKey{lock: lock, public: both[:part], salt: both[part:]}
		derived, err := pbkdf2.Key(sha256.New, master, k.salt, rounds, part)
		if err != nil {
			continue
		}
		if k.private, err = ecdh.X25519().NewPrivateKey(derived); err != nil {
			continue
		}
		if string(k.private.PublicKey().Bytes()) == string(k.public) {
			return k
		}
	}
	return nil
}

// bytesOf reads base64. FileZilla leaves the signs = at the end out for the public key, and writes them for a password.
func bytesOf(text string) ([]byte, error) {
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(text), "="))
}

// open returns a password: a public key that was made for it alone, a salt, and then the locked text with its seal.
func (k *masterKey) open(lock, text string) (string, bool) {
	all, err := bytesOf(text)
	if err != nil || lock != k.lock || len(all) < 2*part {
		return "", false
	}
	once, salt, locked := all[:part], all[part:2*part], all[2*part:]
	other, err := ecdh.X25519().NewPublicKey(once)
	if err != nil {
		return "", false
	}
	shared, err := k.private.ECDH(other)
	if err != nil {
		return "", false
	}
	derive := func(use byte) []byte {
		h := sha256.New()
		for _, one := range [][]byte{salt, {use}, shared, once, k.public, k.salt} {
			h.Write(one)
		}
		return h.Sum(nil)
	}
	block, err := aes.NewCipher(derive(0))
	if err != nil {
		return "", false
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", false
	}
	plain, err := gcm.Open(nil, derive(2)[:gcm.NonceSize()], locked, nil)
	// A short password has zeros behind it, which hide its length.
	return strings.TrimRight(string(plain), "\x00"), err == nil
}
