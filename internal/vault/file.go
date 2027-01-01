package vault

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// File keeps every key in a file of its own, unencrypted. The name of a key is the full path
// of its file.
type File struct{}

// Kind implements Source.
func (File) Kind() string { return "file" }

// Get implements Source. It refuses a file that is not private to the user.
func (File) Get(_ context.Context, path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, errNotFull(path)
	}
	// Look before opening: opening a pipe would wait for somebody to write into it.
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s does not exist", ErrNotFound, path)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the key file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the key file %s is not an ordinary file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the key file: %w", err)
	}
	defer f.Close()
	if err := checkPrivate(f, path); err != nil {
		return nil, err
	}
	// If the user has named a huge file by mistake, its beginning is enough to see that.
	text, err := io.ReadAll(io.LimitReader(f, 1024))
	if err != nil {
		return nil, fmt.Errorf("cannot read the key file: %w", err)
	}
	key, err := decode(text)
	if err != nil {
		return nil, fmt.Errorf("the key file %s cannot be used: %w", path, err)
	}
	return key, nil
}

// Put implements Source. The file appears with its whole content or not at all. Its folder
// has to exist.
func (File) Put(_ context.Context, path string, key []byte) error {
	if !filepath.IsAbs(path) {
		return errNotFull(path)
	}
	text, err := encode(key)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".filebridge-key-*") // with mode 0600
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot create the key file %s: there is no folder %s", path, dir)
	}
	if err != nil {
		return fmt.Errorf("cannot create the key file %s: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	if err := errors.Join(write(tmp, path, append(text, '\n')), tmp.Close()); err != nil {
		return err
	}
	// Unlike a rename, a link never replaces what is there.
	err = os.Link(tmp.Name(), path)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s exists already, and it was not replaced", path)
	}
	if err != nil {
		return fmt.Errorf("cannot create the key file %s: %w", path, err)
	}
	// The temporary name goes first: the sync can take long, and if the process ended during it,
	// a second name of the key would stay that nobody knows about.
	if err := errors.Join(os.Remove(tmp.Name()), syncFolder(dir)); err != nil {
		os.Remove(path) // the caller hears that there is no key
		return fmt.Errorf("cannot create the key file %s: %w", path, err)
	}
	return nil
}

// Delete implements Source. It deletes nothing but a key.
func (f File) Delete(ctx context.Context, path string) error {
	if _, err := f.Get(ctx, path); err != nil {
		return err
	}
	return os.Remove(path)
}

func errNotFull(path string) error {
	return fmt.Errorf("the key file %q needs its full path", path)
}

// write fills the temporary file of the key file at path.
func write(tmp *os.File, path string, text []byte) error {
	// Before the key is in it: some file systems ignore the mode and show every file to
	// everybody.
	if err := checkPrivate(tmp, path); err != nil {
		return fmt.Errorf("the folder %s does not keep a key safe: %w", filepath.Dir(path), err)
	}
	_, err := tmp.Write(text)
	if err == nil {
		err = tmp.Sync()
	}
	if err != nil {
		return fmt.Errorf("cannot create the key file %s: %w", path, err)
	}
	return nil
}

// syncFolder makes a new file last through a power cut. Tests change it.
var syncFolder = func(path string) error {
	if runtime.GOOS == "windows" {
		return nil // Windows has no such call
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	err = dir.Sync()
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) {
		return nil // some network file systems have no such call
	}
	return err
}
