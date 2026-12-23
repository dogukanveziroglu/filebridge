package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/vault"
)

// Init creates a store whose key is in a file, which is made if it is missing. The store
// remembers the place, so path has to be the full one. It needs the locks of the engine and
// fails with ErrAlreadyRunning while one runs.
func Init(ctx context.Context, dirs home.Dirs, keyFiles vault.Source, path string) error {
	if err := dirs.Create(); err != nil {
		return fmt.Errorf("cannot prepare the engine's folders: %w", err)
	}
	unlock, err := lock(dirs)
	if err != nil {
		return err
	}
	defer unlock()
	if err := checkOutside(dirs, path); err != nil {
		return err
	}
	return store.Create(ctx, dirs.Config, keyFiles, path)
}

// checkOutside refuses a key file in a folder of the engine: whoever gets a copy of the
// folder would have the key as well.
func checkOutside(dirs home.Dirs, path string) error {
	place, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) { // the file is still to be made
		place, err = filepath.EvalSymlinks(filepath.Dir(path))
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("there is no folder %s for the key file", filepath.Dir(path))
		}
		place = filepath.Join(place, filepath.Base(path))
	}
	if err != nil {
		return fmt.Errorf("cannot use this place for the key file: %w", err)
	}
	for dir := filepath.Dir(place); ; dir = filepath.Dir(dir) {
		above, err := os.Stat(dir)
		if err != nil {
			return err
		}
		for _, own := range []string{dirs.Config, dirs.State, dirs.Cache, dirs.Runtime, dirs.Root} {
			if own == "" {
				continue // no --home
			}
			// Not by name: the same folder can have several.
			if info, err := os.Stat(own); err != nil {
				return err
			} else if os.SameFile(above, info) {
				return fmt.Errorf("the key file must not be in %s, which belongs to the engine: a copy of this folder would then hold the key too", own)
			}
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}
