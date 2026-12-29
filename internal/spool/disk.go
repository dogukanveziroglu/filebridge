package spool

import (
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"runtime"
	"syscall"
	"time"
)

// disk is what a spool needs from the system. The tests have one that fails and forgets.
type disk interface {
	// Files returns every file in a folder. What is no file, or belongs to another user, is not in it.
	Files(folder string) (map[string]found, error)
	MakeFolder(path string) error
	Rename(from, to string) error
	Remove(path string) error
	// Open opens a file to read and write. A new one must not exist.
	Open(path string, isNew bool) (diskFile, error)
	// Sync makes the names in a folder last through a power failure.
	Sync(folder string) error
	Free(folder string) (int64, error) // in bytes, and at most mostFree
}

// mostFree is the room of a disk that has no limit, or tells none. What goes from it is added to that, and the sum still has to be a number.
const mostFree = math.MaxInt64 / 2

type found struct {
	size int64
	at   time.Time
}

type diskFile interface {
	io.ReaderAt
	io.WriterAt
	Truncate(size int64) error
	Stat() (size int64, at time.Time, err error)
	// Room is what the file takes of the disk. That is less than its size if it has holes, and as much if it shares some with another one.
	Room() (int64, error)
	// Own is the part of Room that it shares with no other file. Not every disk knows that.
	Own() (int64, error)
	SetTime(at time.Time) error
	// Clone gives this file the content of another one, whose room it shares. Any error only means that the content has to be copied.
	Clone(from diskFile) error
	Sync() error
	Close() error
}

// system is the disk of this computer.
type system struct{}

func (system) Files(folder string) (map[string]found, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	files := map[string]found{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if isMissing(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !isOwn(info) { // whoever has put it there wants it to be sent in the name of this user
			continue
		}
		files[entry.Name()] = found{info.Size(), info.ModTime()}
	}
	return files, nil
}

func (system) MakeFolder(path string) error      { return os.Mkdir(path, 0o700) }
func (system) Rename(from, to string) error      { return os.Rename(from, to) }
func (system) Remove(path string) error          { return os.Remove(path) }
func (system) Free(folder string) (int64, error) { return free(folder) }

func (system) Open(path string, isNew bool) (diskFile, error) {
	flags := os.O_RDWR
	if isNew {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	return file{f}, nil
}

func (system) Sync(folder string) error {
	if runtime.GOOS == "windows" {
		return nil // Windows has no such call
	}
	dir, err := os.Open(folder)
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

type file struct{ *os.File }

func (f file) Stat() (size int64, at time.Time, err error) {
	info, err := f.File.Stat()
	if err != nil {
		return 0, time.Time{}, err
	}
	return info.Size(), info.ModTime(), nil
}

func (f file) Room() (int64, error) { return room(f.File) }
func (f file) Own() (int64, error)  { return own(f.File) }

func (f file) SetTime(at time.Time) error { return setTime(f.File, at) }

func (f file) Clone(from diskFile) error {
	other, ok := from.(file)
	if !ok {
		return errors.ErrUnsupported
	}
	return clone(f.File, other.File)
}

// orFull returns ErrFull if an error says that there is no room, or that the user may not have more of it. need is what the call wants.
func orFull(err error, need int64) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return &FullError{Missing: max(need, 1), OfDisk: true}
	}
	return err
}

func isMissing(err error) bool { return errors.Is(err, fs.ErrNotExist) }
