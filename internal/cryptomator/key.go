package cryptomator

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"

	"golang.org/x/crypto/scrypt"
	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/units"
)

// This file reads and writes KeyFile (security/architecture, "Masterkey File"): the two master keys, wrapped with a key that scrypt makes of
// the passphrase.

const (
	// Whoever can write at the server says how much memory scrypt takes. The apps take 32 MiB, and the engine has to live on with every vault.
	mostMemory = 256 << 20
	mostBlock  = 1 << 10  // scrypt also takes 384 bytes for each of its block size, whatever the cost. With this many, that is nothing
	mostKey    = 64 << 10 // the size of KeyFile, which mostly has 400 bytes
	mostSalt   = 1 << 10

	usualCost  = 32768 // that of the example in the description
	usualBlock = 8
	usualSalt  = 16

	// In format 8 the version says nothing any more, and the apps write 999.
	noVersion = 999
)

// keyFile is the JSON of the file.
type keyFile struct {
	Version    int    `json:"version"`
	Salt       []byte `json:"scryptSalt"`
	Cost       int    `json:"scryptCostParam"`
	Block      int    `json:"scryptBlockSize"`
	Content    []byte `json:"primaryMasterKey"`
	MAC        []byte `json:"hmacMasterKey"`
	VersionMAC []byte `json:"versionMac"`
}

func readKeyFile(content []byte) (keyFile, error) {
	var k keyFile
	damaged := func(what string) (keyFile, error) {
		return keyFile{}, fmt.Errorf("%s: %w: %s", KeyFile, ErrDamaged, what)
	}
	if err := json.Unmarshal(content, &k); err != nil {
		return damaged("it is not as Cryptomator writes it")
	}
	switch {
	case k.Block < 1 || k.Cost < 2 || k.Cost&(k.Cost-1) != 0:
		return damaged("its numbers for scrypt cannot be right")
	case k.Block > mostBlock || isMoreThan(mostMemory, 128, k.Cost, k.Block):
		// This is no damage, but nobody can tell the two apart.
		return damaged(fmt.Sprintf("scrypt would need more than %s of memory", units.Size(mostMemory)))
	case len(k.Salt) == 0 || len(k.Salt) > mostSalt:
		return damaged("its salt is missing or too long")
	case len(k.Content) != keySize+wrapped || len(k.MAC) != keySize+wrapped:
		return damaged("its keys have another length")
	}
	return k, nil
}

// isMoreThan multiplies without an overflow.
func isMoreThan(most int, factors ...int) bool {
	product := uint64(1)
	for _, f := range factors {
		high, low := bits.Mul64(product, uint64(f))
		if high != 0 || low > uint64(most) {
			return true
		}
		product = low
	}
	return false
}

// wrappingKey makes the key that wraps the others. The description says "non-parallel", which is p = 1.
func wrappingKey(passphrase string, salt []byte, cost, block int) ([]byte, error) {
	typed := []byte(passphrase)
	defer clear(typed)
	return scrypt.Key(typed, salt, cost, block, 1, keySize)
}

// open returns the two keys. ErrPassphrase if neither of them opens.
//
// Since format 6 the passphrase is in the form NFC (misc/vault-format-history), so "ü" is one passphrase on every keyboard. cryptomator-cli takes
// it as it was typed, so a vault that was made with it can have the other form.
func (k keyFile) open(passphrase string) (*keys, error) {
	usual := norm.NFC.String(passphrase)
	opened, err := k.openWith(usual)
	if usual != passphrase && errors.Is(err, ErrPassphrase) {
		return k.openWith(passphrase)
	}
	return opened, err
}

func (k keyFile) openWith(passphrase string) (*keys, error) {
	with, err := wrappingKey(passphrase, k.Salt, k.Cost, k.Block)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %v", KeyFile, ErrDamaged, err)
	}
	defer clear(with)
	content, err := unwrap(with, k.Content)
	defer clear(content)
	mac, macErr := unwrap(with, k.MAC)
	defer clear(mac)
	switch {
	case err != nil && macErr != nil:
		return nil, ErrPassphrase
	case err != nil || macErr != nil:
		return nil, fmt.Errorf("%s: %w: the passphrase opens only one of its two keys", KeyFile, ErrDamaged)
	}
	return newKeys(content, mac)
}

// isVersionOf says whether the version was written with these keys. That counts in format 7, where nothing else says which format a vault has. In
// format 8 the version means nothing, and cryptomator-cli opens a vault whatever its MAC is, so that is no reason to refuse it here.
func (k keyFile) isVersionOf(keys *keys) bool {
	return hmac.Equal(k.VersionMAC, versionMAC(keys.mac(), k.Version))
}

// versionMAC is the HMAC over the version as four bytes, the highest first. The description does not say with which key. It is the MAC key.
func versionMAC(mac []byte, version int) []byte {
	h := hmac.New(sha256.New, mac)
	h.Write(binary.BigEndian.AppendUint32(nil, uint32(version)))
	return h.Sum(nil)
}

// write returns the content of a new KeyFile. was is the one that it replaces, or nil: what this package does not know in it stays, and trying
// passphrases never becomes easier than it was.
func (k *keys) write(passphrase string, version int, was []byte) ([]byte, error) {
	cost, block := usualCost, usualBlock
	if was != nil {
		old, err := readKeyFile(was)
		if err != nil {
			return nil, err
		}
		if old.Cost*old.Block > cost*block { // no overflow, see readKeyFile
			cost, block = old.Cost, old.Block
		}
	}
	return k.writeWith(passphrase, version, was, cost, block)
}

func (k *keys) writeWith(passphrase string, version int, was []byte, cost, block int) ([]byte, error) {
	file := keyFile{Version: version, Salt: random(usualSalt), Cost: cost, Block: block, VersionMAC: versionMAC(k.mac(), version)}
	with, err := wrappingKey(norm.NFC.String(passphrase), file.Salt, file.Cost, file.Block)
	if err != nil {
		return nil, err
	}
	defer clear(with)
	if file.Content, err = wrap(with, k.content()); err != nil {
		return nil, err
	}
	if file.MAC, err = wrap(with, k.mac()); err != nil {
		return nil, err
	}
	known, err := json.Marshal(file)
	if err != nil || was == nil {
		return known, err
	}
	all := map[string]json.RawMessage{}
	if err := json.Unmarshal(was, &all); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(known, &all); err != nil {
		return nil, err
	}
	return json.Marshal(all)
}

// random never fails: Go ends the program if the system has no random numbers.
func random(size int) []byte {
	b := make([]byte, size)
	_, _ = rand.Read(b)
	return b
}

// ChangePassphrase gives a vault another passphrase. Only KeyFile changes: the keys in it stay the same, and so do all other files. So whoever
// has an old copy of that file still opens the vault with the old passphrase. The old file is kept under the name that BackupName gives. After an
// error, the old passphrase is the one that opens, unless the server cannot be asked any more.
func ChangePassphrase(ctx context.Context, files Files, was, is string) error {
	if is == "" {
		return errors.New("the new passphrase is empty")
	}
	v, content, version, err := open(ctx, files, was)
	if err != nil {
		return err
	}
	defer v.Lock()
	next, err := v.keys.write(is, version, content)
	if err != nil {
		return err
	}
	// Nothing goes in the place of the old one before the new one was opened once.
	again, err := readKeyFile(next)
	if err != nil {
		return err
	}
	k, err := again.open(is)
	if err != nil {
		return err
	}
	defer k.clear()
	if !hmac.Equal(k.raw[:], v.keys.raw[:]) {
		return fmt.Errorf("%s: the new one has other keys", KeyFile)
	}
	if err := backUp(ctx, files, content); err != nil {
		return err
	}
	if err := files.Replace(ctx, KeyFile, content, next); err != nil && !isThere(ctx, files, KeyFile, next) {
		return fmt.Errorf("%s: %w", KeyFile, err)
	}
	return nil
}

// isThere is for a change that has ended with an error. That is no proof that the server has not made it: its answer can be lost.
func isThere(ctx context.Context, files Files, path string, content []byte) bool {
	there, err := files.Read(ctx, path, MostSmall)
	return err == nil && bytes.Equal(there, content)
}

// backUp keeps a KeyFile. The name comes from the content, so one that is there already is the same.
func backUp(ctx context.Context, files Files, content []byte) error {
	name := BackupName(KeyFile, content)
	if err := files.Create(ctx, name, content); err != nil && !isThere(ctx, files, name, content) {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
