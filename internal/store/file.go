package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// read returns the content of a file. Something else that has its name, such as a link to a
// disk that is not mounted, is an error and not a missing file: a save would replace it.
func read(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not an ordinary file", path)
	}
	return os.ReadFile(path)
}

// put writes a new file for path. When it is complete, place moves it there or refuses to.
// If the process or the computer stops at any moment, the old or the new file is there, and
// at most a temporary one next to it. After an error the old one is there, except if only the
// sync of the folder has failed.
func put(path string, data []byte, place func(tmp, path string) error) error {
	// Only the engine that holds the lock writes here, so one fixed name is enough, and a
	// file left behind by a crash is replaced instead of piling up.
	tmp := path + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	err := writeNew(tmp, data)
	if err == nil {
		err = place(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return syncFolder(filepath.Dir(path))
}

// placeNew moves tmp to path. Unlike a rename, a link never replaces what is there. Some file
// systems have no links, so the caller has to look at path directly before.
func placeNew(tmp, path string) error {
	err := os.Link(tmp, path)
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	if err != nil {
		return os.Rename(tmp, path)
	}
	os.Remove(tmp) // now a second name of the file; if it stays, the next save removes it
	return nil
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = syncFile(f)
	}
	return errors.Join(err, f.Close())
}

// syncFile makes the content of a file last through a power cut. Tests replace it.
var syncFile = (*os.File).Sync

// syncFolder makes a rename last through a power cut. Tests replace it.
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
		return nil // some network file systems have no such call either
	}
	return err
}
