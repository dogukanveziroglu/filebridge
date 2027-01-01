package vault

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// This file is the vault of Windows, but for the two calls of the system, so its tests run everywhere. See docs/design/engine.md, section 5, for
// why it is not the Credential Manager.

// protected keeps each key in a file of its own, encrypted by Windows for this user. The files are in the config folder of the engine, beside
// the store: whoever takes the folder to another place or brings it back from a backup has both or none of the two.
type protected struct {
	folder string
	system protection
}

// protection encrypts a few bytes in a way that only the system can undo, and only for the user who runs this program.
type protection interface {
	protect(text []byte) ([]byte, error)
	// unprotect returns errDamaged if the bytes are not what protect has made. Every other error means that the system has no key for them.
	unprotect(sealed []byte) ([]byte, error)
}

var errDamaged = errors.New("it is damaged")

// Kind implements Source.
func (protected) Kind() string { return "windows" }

// Path returns the full path of the file with a key, for texts to the user.
func (p protected) Path(name string) string {
	return filepath.Join(p.folder, "connections."+name+".key")
}

// path is Path for a name that can come from a damaged store. It must not lead to another folder, or to a stream of another file.
func (p protected) path(name string) (string, error) {
	if name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return "", ErrNotFound // no key was ever stored with it
	}
	return p.Path(name), nil
}

// Get implements Source. The system never asks the user anything for that.
func (p protected) Get(ctx context.Context, name string) ([]byte, error) {
	text, err := inTurn(ctx, func() ([]byte, error) { return p.read(name) })
	if err != nil {
		return nil, err
	}
	key, err := decode(text)
	if err != nil {
		return nil, fmt.Errorf("the file %s cannot be used: %w", p.Path(name), err)
	}
	return key, nil
}

func (p protected) read(name string) ([]byte, error) {
	path, err := p.path(name)
	if err != nil {
		return nil, err
	}
	sealed, err := readStart(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the file with the key: %w", err)
	}
	text, err := p.system.unprotect(sealed)
	switch {
	case err == nil:
		return text, nil
	case errors.Is(err, errDamaged):
		return nil, fmt.Errorf("the file %s cannot be used: %w", path, err)
	}
	// It has the same words for a sign-in without a password, which has no keys at all, and for a key that is gone.
	if _, none := p.system.protect([]byte("?")); none != nil {
		return nil, fmt.Errorf("%w: %v", ErrLocked, err)
	}
	return nil, fmt.Errorf("%w: %v", ErrLost, err)
}

// Put implements Source.
func (p protected) Put(ctx context.Context, name string, key []byte) error {
	text, err := encode(key)
	if err != nil {
		return err
	}
	_, err = inTurn(ctx, func() ([]byte, error) { return nil, p.add(name, text) })
	return err
}

func (p protected) add(name string, text []byte) error {
	path, err := p.path(name)
	if err != nil {
		return fmt.Errorf("%q cannot be the name of a key", name)
	}
	if _, err := os.Lstat(path); err == nil {
		return errExists(name)
	}
	sealed, err := p.system.protect(text)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrLocked, err)
	}
	// If the process ends in the middle, the rest is a file that no store knows: a store is only made after its key was read again.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return errExists(name)
	}
	if err != nil {
		return fmt.Errorf("cannot create the file with the key: %w", err)
	}
	_, err = f.Write(sealed)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = syncFolder(p.folder)
	}
	if err != nil {
		return fmt.Errorf("cannot create the file with the key: %w", errors.Join(err, os.Remove(path)))
	}
	return nil
}

// Delete implements Source.
func (p protected) Delete(ctx context.Context, name string) error {
	_, err := inTurn(ctx, func() ([]byte, error) {
		path, err := p.path(name)
		if err != nil {
			return nil, err
		}
		if err = os.Remove(path); errors.Is(err, fs.ErrNotExist) {
			err = ErrNotFound
		}
		return nil, err
	})
	return err
}

// readStart reads a file of which only the beginning counts if it is far too large.
func readStart(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 64<<10))
}
