// Package teststate opens databases for tests. To make all the tables takes longer than everything else in most of them, above all with the race
// detector. So each process does it once, and every test gets a copy.
package teststate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/state"
)

// empty has the files of a database without a row, by their names.
var empty = sync.OnceValues(func() (files map[string][]byte, err error) {
	dir, err := os.MkdirTemp("", "filebridge-tables-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	db, err := state.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	files = map[string][]byte{}
	for _, e := range entries {
		if files[e.Name()], err = os.ReadFile(filepath.Join(dir, e.Name())); err != nil {
			return nil, err
		}
	}
	return files, err
})

// Open is state.Open. A folder that has no database gets the tables of the first one.
func Open(dir string) (*state.DB, error) {
	files, err := empty()
	if err != nil {
		return nil, err
	}
	for name := range files {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			return state.Open(dir)
		}
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			return nil, err
		}
	}
	return state.Open(dir)
}
