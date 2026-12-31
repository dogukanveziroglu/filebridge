package drops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Write takes a piece of a file. One that has come before is written once more at the same place, because the page can have lost the answer.
func (s *Service) Write(ctx context.Context, id string, p wire.DropPiece, content []byte) error {
	d, err := s.use(ctx, id)
	if err != nil {
		return err
	}
	defer d.mu.Unlock()
	f, isKnown := d.files[p.N]
	switch {
	case p.N < 1 || p.N > d.Files:
		return refuse("n", "the number of a file must be from 1 to %d, as many as were announced", d.Files)
	case p.From < 0 || p.Size < p.From || p.Size-p.From < int64(len(content)):
		return refuse("size", "this piece is not in a file of %d bytes", p.Size)
	case p.MTime.IsZero(): // for the disk that would be the time of now
		return refuse("mtime", "the time of the file is missing")
	case !isKnown && p.From > 0:
		return wire.Errorf(wire.CodeChanged, "The beginning of %q is missing.", p.Path)
	case isKnown && (f.Path != p.Path || f.Size != p.Size || !f.MTime.Equal(p.MTime)):
		return wire.Errorf(wire.CodeChanged, "File number %d is another one, or it was changed while it was handed over.", p.N)
	case isKnown && p.From > f.have:
		return wire.Errorf(wire.CodeChanged, "Something is missing in %q: %d bytes are here, and this piece begins at %d.", p.Path, f.have, p.From)
	}
	root, err := os.OpenRoot(d.folder)
	if err != nil {
		return s.explain(err, "")
	}
	defer root.Close()
	how := os.O_WRONLY
	if !isKnown {
		if err := d.isFree(s.Check, p.Path); err != nil {
			return err
		}
		if above := folderOf(p.Path); above != "" {
			if err := d.makeFolder(root, above); err != nil {
				return s.explain(err, p.Path)
			}
		}
		how |= os.O_CREATE | os.O_EXCL // the disk can also take a name for one that is there
	}
	to, err := root.OpenFile(p.Path, how, 0o600)
	if err != nil {
		return s.explain(err, p.Path)
	}
	if !isKnown {
		f = &file{DropPiece: p}
		d.files[p.N], d.taken[names.Key(p.Path, true)] = f, f
	}
	had := f.have
	f.have, f.isWhole = min(had, p.From), false // until all of this has worked
	_, err = to.WriteAt(content, p.From)
	if err = errors.Join(err, to.Close()); err != nil {
		return s.explain(err, p.Path)
	}
	has := max(had, p.From+int64(len(content)))
	if has == p.Size { // also after a late piece from the middle
		// The time decides whether the file replaces an older one. And after a failure of the power, half a file would look like a whole one.
		if err := errors.Join(setTime(root, p.Path, p.MTime), flush(root, p.Path)); err != nil {
			return s.explain(err, p.Path)
		}
	}
	f.have, f.isWhole = has, has == p.Size
	s.mu.Lock()
	s.rest[id] = max(0, s.rest[id]-max(0, has-f.counted)) // what is written once more after an error has its room already
	s.mu.Unlock()
	f.counted = max(f.counted, has)
	return nil
}

// MakeFolder makes a folder without files, and those above it. It is no error if it is there.
func (s *Service) MakeFolder(ctx context.Context, id, path string) error {
	d, err := s.use(ctx, id)
	if err != nil {
		return err
	}
	defer d.mu.Unlock()
	if d.inside[path] {
		return nil
	}
	if err := d.isFree(s.Check, path); err != nil && !d.isFolder(path) {
		return err
	}
	root, err := os.OpenRoot(d.folder)
	if err != nil {
		return s.explain(err, "")
	}
	defer root.Close()
	if err := d.makeFolder(root, path); err != nil {
		return s.explain(err, path)
	}
	return nil
}

// isFolder reports whether a folder has this name, perhaps in another case.
func (d *drop) isFolder(path string) bool {
	f, isTaken := d.taken[names.Key(path, true)]
	return isTaken && f == nil
}

// isFree refuses a path that nothing can have, or that something in the drop has already.
func (d *drop) isFree(check func(string) error, path string) error {
	if err := check(path); err != nil {
		return wire.AboutField(err, "path")
	}
	if _, isTaken := d.taken[names.Key(path, true)]; isTaken {
		return errTaken(path)
	}
	for above := folderOf(path); above != ""; above = folderOf(above) {
		if f, isTaken := d.taken[names.Key(above, true)]; isTaken && f != nil {
			return errTaken(above)
		}
	}
	return nil
}

func errTaken(path string) error {
	return wire.Errorf(wire.CodeExists, "Something else in this drop has the name %q already.", path).WithField("path")
}

func folderOf(path string) string { return path[:max(0, strings.LastIndexByte(path, '/'))] }

// makeFolder also makes the folders above.
func (d *drop) makeFolder(root *os.Root, path string) error {
	if d.inside[path] {
		return nil
	}
	if err := root.MkdirAll(path, 0o700); err != nil {
		return err
	}
	for ; path != ""; path = folderOf(path) {
		d.inside[path], d.taken[names.Key(path, true)] = true, nil
	}
	return nil
}

// The first and the last time that Go can give to a file.
var firstTime, lastTime = time.Unix(0, math.MinInt64), time.Unix(0, math.MaxInt64)

// setTime gives a file its time, or the nearest that is possible. Go would make 2184 of the year 1600 without a word, and Windows says 1601 for
// a file that has no time. An update would then replace a newer file with this one.
func setTime(root *os.Root, path string, at time.Time) error {
	if at.Before(firstTime) {
		at = firstTime
	} else if at.After(lastTime) {
		at = lastTime
	}
	return root.Chtimes(path, at, at)
}

// flush returns when a file, or the names in a folder, survive a failure of the power.
func flush(root *os.Root, path string) error {
	how := os.O_RDONLY
	if runtime.GOOS == "windows" { // it wants the right to write, and has no such call for folders
		if info, err := root.Stat(path); err != nil || info.IsDir() {
			return err
		}
		how = os.O_WRONLY
	}
	f, err := root.OpenFile(path, how, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) {
		err = nil // some file systems, mostly those in a network, have no such call
	}
	return errors.Join(err, f.Close())
}

func flushFolder(folder string) error {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer root.Close()
	return flush(root, ".")
}

// explain says for people why something could not be kept. path is in the drop, or empty.
func (s *Service) explain(err error, path string) error {
	about := func(code wire.Code, format string, args ...any) error {
		e := wire.Errorf(code, format, args...)
		if path != "" {
			e = e.WithField("path")
		}
		return e
	}
	switch {
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT), isWindows(err, windowsHandleDiskFull, windowsDiskFull):
		return about(wire.CodeNoRoom, "The disk of this computer with %s is full. filebridge keeps the files there until they are copied. Make room, and try it again.", s.Folder)
	case path != "" && (errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.ENOTDIR)): // for the disk, but not for names.Key
		return errTaken(path)
	case path != "" && (errors.Is(err, syscall.ENAMETOOLONG) || isWindows(err, windowsNameTooLong)):
		return about(wire.CodeBadRequest, "The name is too long for the disk of this computer, where filebridge keeps the files until they are copied. Give it a shorter one.")
	case path != "" && (errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EILSEQ) || isWindows(err, windowsInvalidName)):
		return about(wire.CodeBadRequest, "The disk of this computer cannot keep a file with the name %q.", path)
	case path == "" && errors.Is(err, syscall.ENOTDIR), path == "" && errors.Is(err, fs.ErrExist):
		return about(wire.CodeCannotWrite, "There can be no folder %s, because a file is in its way. filebridge keeps the files there until they are copied. Give that file another name.", s.Folder)
	case errors.Is(err, fs.ErrPermission):
		return about(wire.CodeCannotWrite, "filebridge may not write in %s, where it keeps the files until they are copied. Allow it, or copy the files from a pane.", s.Folder)
	}
	return about(wire.CodeCannotWrite, "The files cannot be kept on this computer until they are copied: %w", err)
}

// The numbers of Windows for some errors. Go has the names from above there too, but the system never returns their numbers.
const (
	windowsHandleDiskFull = 39
	windowsDiskFull       = 112
	windowsInvalidName    = 123
	windowsNameTooLong    = 206
)

func isWindows(err error, numbers ...syscall.Errno) bool {
	number, ok := errors.AsType[syscall.Errno](err)
	return ok && runtime.GOOS == "windows" && slices.Contains(numbers, number)
}

// inWords writes a size for people.
func inWords(bytes int64) string {
	size, unit := float64(bytes)/(1<<20), "MiB"
	if size >= 1024 {
		size, unit = size/1024, "GiB"
	}
	return fmt.Sprintf("%.1f %s", size, unit)
}
