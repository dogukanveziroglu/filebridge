package edits

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
)

// This file looks at the copy of an edit and takes what a program has saved into the spool. It never writes into the copy.

// print is how a file looks from outside. It is another one after each write, and after each file that gets its name.
type print struct {
	info    fs.FileInfo
	changed time.Time // when something about it was last changed, also its time; zero where the system does not say that
}

func (p print) is(other print) bool {
	if p.info == nil || other.info == nil {
		return p.info == nil && other.info == nil
	}
	return os.SameFile(p.info, other.info) && p.info.Size() == other.info.Size() && p.info.ModTime().Equal(other.info.ModTime()) && p.changed.Equal(other.changed)
}

func printOf(info fs.FileInfo) print { return print{info, changedAt(info)} }

// errNoFile is for something else in the place of the copy, such as a folder or a link.
var errNoFile = errors.New("this is no file")

// look returns the print of the copy. The error is fs.ErrNotExist if nothing is there, and errNoFile for everything but a file.
func look(file string) (print, error) {
	info, err := os.Lstat(file)
	if err != nil {
		return print{}, err
	}
	if !info.Mode().IsRegular() {
		return print{}, errNoFile
	}
	return printOf(info), nil
}

func isGone(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoFile) }

// errChanging means that a program writes to the copy right now, so nobody can say what belongs together.
var errChanging = errors.New("a program is writing to this file")

// emptySum is the SHA-256 of a file without content.
var emptySum = hex.EncodeToString(sha256.New().Sum(nil))

func sumOf(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// reads reads all of the copy, and is errChanging if it was not the same file from the beginning to the end. write can be nil.
func reads(ctx context.Context, file string, was print, write func(p []byte) error) (sum string, err error) {
	f, err := openToRead(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	isSame := func() error {
		info, err := f.Stat()
		if err == nil && !printOf(info).is(was) {
			err = errChanging
		}
		return err
	}
	if err := isSame(); err != nil {
		return "", err
	}
	h, part, size := sha256.New(), make([]byte, 1<<20), int64(0)
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		n, err := io.ReadFull(f, part)
		h.Write(part[:n])
		size += int64(n)
		if write != nil && n > 0 {
			if err := write(part[:n]); err != nil {
				return "", err
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if err := isSame(); err != nil {
		return "", err
	}
	if size != was.info.Size() {
		return "", errChanging
	}
	if now, err := look(file); err != nil || !now.is(was) { // another file can have got the name
		if err == nil || isGone(err) {
			err = errChanging
		}
		return "", err
	}
	return sumOf(h), nil
}

// snapshot is a copy of what a program has saved, in the spool and on the disk. Whoever does not use it calls drop.
type snapshot struct {
	changes.Version
	print print
}

// takes makes a snapshot of the copy. errChanging: nothing was taken, and somebody tries again. ErrFull: the spool has no room.
func (s *Service) takes(ctx context.Context, file string, was print) (snap *snapshot, err error) {
	return s.fills(ctx, func(into spool.File) (sum string, at time.Time, err error) {
		sum, err = reads(ctx, file, was, func(p []byte) error { _, err := into.Append(p); return err })
		return sum, was.info.ModTime(), err
	}, was)
}

// repeats makes another version out of one in the spool, if the copy is not there any more.
func (s *Service) repeats(ctx context.Context, of changes.Version) (snap *snapshot, err error) {
	old, err := s.Spool.Open(of.N)
	if err != nil {
		return nil, err
	}
	defer old.Close()
	return s.fills(ctx, func(into spool.File) (string, time.Time, error) {
		h, part := sha256.New(), make([]byte, 1<<20)
		for at := int64(0); at < old.Size(); {
			n, err := old.ReadAt(part[:min(int64(len(part)), old.Size()-at)], at)
			if n == 0 && err != nil {
				return "", time.Time{}, err
			}
			h.Write(part[:n])
			if _, err := into.Append(part[:n]); err != nil {
				return "", time.Time{}, err
			}
			at += int64(n)
			if ctx.Err() != nil {
				return "", time.Time{}, ctx.Err()
			}
		}
		return sumOf(h), old.Time(), nil
	}, print{})
}

func (s *Service) fills(ctx context.Context, how func(into spool.File) (sum string, at time.Time, err error), was print) (snap *snapshot, err error) {
	var n int64
	if err = s.DB.WriteTogether(func(tx *sql.Tx) (err error) { n, err = changes.Reserve(tx); return err }); err != nil {
		return nil, err
	}
	snap = &snapshot{Version: changes.Version{N: n}, print: was}
	f, err := s.Spool.Make(n)
	if err != nil {
		s.drop(snap)
		return nil, err
	}
	var at time.Time
	snap.SHA256, at, err = how(f)
	if err == nil {
		err = f.SetTime(at)
	}
	if err == nil {
		err = f.Sync()
	}
	snap.Size, snap.MTime = f.Size(), f.Time()
	if err = errors.Join(err, f.Close()); err != nil {
		s.drop(snap)
		return nil, err
	}
	snap.ClosedAt = new(time.Now())
	return snap, nil
}

// drop takes a snapshot away that nobody needs. After a crash, the next start does it.
func (s *Service) drop(snap *snapshot) {
	if snap == nil {
		return
	}
	_ = s.DB.WriteTogether(func(tx *sql.Tx) error { return changes.Forgotten(tx, snap.N) })
	_ = s.Spool.Delete(snap.N)
}

// theCopy returns the only file in the folder of an edit, as the queue has named it there.
func theCopy(folder string) (name string, err error) {
	all, err := os.ReadDir(folder)
	if err != nil {
		return "", err
	}
	for _, entry := range all {
		switch {
		case !entry.Type().IsRegular(), name != "" && entry.Name() == "._"+name: // where macOS puts a mark on a disk that has no room for it
		case name == "", name == "._"+entry.Name():
			name = entry.Name()
		default:
			return "", errors.New("there is more than one file in the folder of this copy")
		}
	}
	if name == "" {
		return "", fs.ErrNotExist
	}
	return name, nil
}

// others are the names in the folder of an edit beside its copy.
func others(folder, name string) (all []string) {
	entries, _ := os.ReadDir(folder)
	for _, entry := range entries {
		if entry.Name() != name {
			all = append(all, filepath.Join(folder, entry.Name()))
		}
	}
	return all
}
