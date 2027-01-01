// Package vault keeps the key of the sealed store: in the operating system's vault, or in a
// file that the user has named. See docs/design/engine.md, section 5, "Secrets at rest".
//
// System returns the vault of this system, and File is the source for key files. System gets the config
// folder of the engine, because Windows only encrypts the key, and keeping it is up to us.
package vault

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
)

// A Source keeps 32-byte keys under names. Its errors are ErrNotFound, ErrLocked, ErrLost,
// ErrUnavailable, the error of ctx or something else that the user has to see.
type Source interface {
	// Kind names the source in the key slots of the store: "file", "keychain",
	// "secret-service" or "windows".
	Kind() string
	// Get may ask the user to unlock the vault, so it can take as long as ctx allows.
	Get(ctx context.Context, name string) ([]byte, error)
	// Put stores a new key. It never replaces one that exists under the name. When ctx ends
	// while the vault is busy, the key may still be stored.
	Put(ctx context.Context, name string, key []byte) error
	Delete(ctx context.Context, name string) error
}

var (
	// ErrNotFound means that the vault is open and has no key with that name.
	ErrNotFound = errors.New("the vault has no such key")
	// ErrLocked means that the vault is there but closed, or that the user has refused.
	ErrLocked = errors.New("the vault is locked")
	// ErrLost means that the key is there, and that the system opens it for this user no more.
	ErrLost = errors.New("the system does not open the key any more")
	// ErrUnavailable means that this system has no vault, as on most servers, or that it does
	// not answer.
	ErrUnavailable = errors.New("this system has no vault")
)

const (
	keySize = 32
	// application and label tell the user whose key it is, in the program that shows the
	// content of the vault.
	application = "filebridge"
	label       = "filebridge: key of the saved connections"
)

// encode returns a key as it is stored everywhere: as text, because some vaults change
// binary data, and because a person can then copy the key from one place to another.
func encode(key []byte) ([]byte, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("a key has %d bytes, not %d", keySize, len(key))
	}
	return hex.AppendEncode(nil, key), nil
}

// decode accepts the spaces and line ends that copying adds. Its error does not repeat any of
// the text.
func decode(text []byte) ([]byte, error) {
	key, err := hex.DecodeString(string(bytes.TrimSpace(text)))
	if err != nil || len(key) != keySize {
		return nil, fmt.Errorf("this is not a key of filebridge, which has %d hexadecimal digits", 2*keySize)
	}
	return key, nil
}

func errExists(name string) error {
	return fmt.Errorf("there is a key with the name %q already, and it was not replaced", name)
}
