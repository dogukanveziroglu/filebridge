package spool

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	idName = "database" // the file with the name of the database
	// olderName is the same in a file that is there as long as files are moved aside, because the database is older than they are.
	olderName = idName + ".older"
	unsigned  = ".new"      // behind both, until all of the name of the database is in the file
	old       = "old-"      // and the time: a folder in the spool with files that were moved aside
	often     = time.Second // how often the disk is asked for its room
	// slowest is how long a disk can take to say that a deleted file has made room, such as btrfs, which does that every 30 seconds.
	slowest = 40 * time.Second
	// unknown is the room of a disk that has never said it. Nothing is written then, and nobody deletes anything for it, because so much can
	// never go.
	unknown = math.MinInt64 / 2
)

// folder is a Spool on a disk.
//
// The order of locks is content.changing, late.turn, content.syncing, content.whole or folder.naming, and mu last. Those of a copy
// come before those of the file that it is made of, but for changing. No content is read, written or synced under mu.
type folder struct {
	Config
	disk          disk
	atOnce, piece int64 // see later.go

	// naming is held while names are made to last, because the system says only once that this has failed.
	naming sync.Mutex

	mu    sync.Mutex
	files map[int64]*content // all that have their name
	used  int64              // the room that all of them count for, also those without a name that somebody has open
	free  int64              // of the disk, less what was written since it was asked
	owed  int64              // what is still missing in copies, or was never written: the disk does not know that this room is taken
	asked time.Time
	gone  []given // how much of free comes from what was deleted, as long as the disk can still be late with it
	stays []int64 // what could not be deleted, see Delete

	losses int   // how often the disk has lost names
	lost   error // what it said the last time

	// These are for Tidy.
	halves  []int64 // the files with a mark: the last engine has ended before all of them was copied
	highest int64   // of all numbers that were there
	isOlder bool    // the last engine has begun to move files aside, and perhaps not all of them
}

// given is room that was deleted.
type given struct {
	room int64
	at   time.Time
}

func open(cfg Config, d disk) (s *folder, aside string, err error) {
	if real, err := filepath.EvalSymlinks(cfg.Folder); err == nil { // so that the folder above it is the one that has its name
		cfg.Folder = real
	}
	s = &folder{Config: cfg, disk: d, atOnce: atOnce, piece: onePiece, files: map[int64]*content{}, free: unknown}
	files, err := d.Files(cfg.Folder)
	if err != nil && !isMissing(err) {
		return nil, "", err
	}
	isOurs := false
	if err == nil {
		if isOurs, err = s.isOurs(files); err != nil {
			return nil, "", err
		}
	}
	if cfg.IsMade && !isOurs {
		return nil, "", ErrNotThere
	}
	_, s.isOlder = files[olderName]
	for name := range files {
		marked, isMark := strings.CutSuffix(name, lateMark)
		if n := Number(marked); isMark && n != 0 {
			s.halves = append(s.halves, n)
			delete(files, marked)
			s.highest = max(s.highest, n)
		}
		s.highest = max(s.highest, Number(name))
	}
	if !isOurs {
		var foreign []int64
		for name := range files {
			if n := Number(name); n != 0 {
				foreign = append(foreign, n)
			}
		}
		if aside, err = s.moves(foreign); err != nil {
			return nil, aside, err
		}
		files = nil
	}
	if !cfg.IsMade {
		if err := d.MakeFolder(cfg.Folder); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, aside, err
		}
	}
	if !isOurs {
		if err := s.signs(idName); err != nil {
			return nil, aside, err
		}
	}
	// Each time, because the last engine can have ended right before this. Then the names of all that is there are on the disk.
	above := d.Sync(filepath.Dir(cfg.Folder))
	if errors.Is(above, fs.ErrPermission) { // somebody else has made the folder for us, before any start
		above = nil
	}
	if err := errors.Join(above, d.Sync(cfg.Folder)); err != nil {
		if !isOurs { // the disk says this only once, so the next start has to make both anew
			_ = errors.Join(d.Remove(filepath.Join(cfg.Folder, idName)), d.Remove(cfg.Folder))
		}
		return nil, aside, err
	}
	for name, is := range files {
		if n := Number(name); n != 0 {
			s.files[n] = &content{spool: s, n: n, size: is.size, at: is.at, room: is.size, isNamed: true, isOld: true, isFound: true, changing: make(chan struct{}, 1)}
			s.used += is.size
		}
	}
	return s, aside, nil
}

// IsThere reports whether a folder is the spool of a database. If it is not, although the database knows of files in it, its disk can be
// missing: then an empty folder is in its place.
func IsThere(cfg Config) bool {
	s := &folder{Config: cfg, disk: system{}}
	files, err := s.disk.Files(cfg.Folder)
	if err != nil {
		return false
	}
	isOurs, err := s.isOurs(files)
	return err == nil && isOurs
}

// DatabaseOf returns the name of the database whose files are in a folder, or "" if it is no spool.
func DatabaseOf(folder string) (string, error) {
	id, err := os.ReadFile(filepath.Join(folder, idName))
	if isMissing(err) {
		return "", nil
	}
	return string(id), err
}

// Number returns the number of a file by its name in the folder of the spool. It is 0 for everything else that can be there.
func Number(name string) int64 {
	n, err := strconv.ParseInt(name, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != name {
		return 0
	}
	return n
}

// IsName reports whether a spool gives such a name to something in its folder, whatever the database is.
func IsName(name string) bool {
	switch strings.TrimSuffix(name, unsigned) {
	case idName, olderName:
		return true
	}
	return IsAside(name) || Number(strings.TrimSuffix(name, lateMark)) != 0
}

func (s *folder) path(n int64) string { return filepath.Join(s.Folder, strconv.FormatInt(n, 10)) }

// isOurs reports whether the files belong to the database.
func (s *folder) isOurs(files map[string]found) (bool, error) {
	if files[idName].size != int64(len(s.Database)) {
		return false, nil
	}
	f, err := s.disk.Open(filepath.Join(s.Folder, idName), false)
	if err != nil {
		return false, err
	}
	defer f.Close()
	id := make([]byte, len(s.Database))
	if n, err := f.ReadAt(id, 0); n < len(id) {
		return false, err
	}
	return string(id) == s.Database, nil
}

// signs writes the name of the database into a file with this name.
func (s *folder) signs(name string) error {
	path := filepath.Join(s.Folder, name)
	if err := s.disk.Remove(path + unsigned); err != nil && !isMissing(err) {
		return err
	}
	f, err := s.disk.Open(path+unsigned, true)
	if err != nil {
		return err
	}
	_, err = f.WriteAt([]byte(s.Database), 0)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return s.disk.Rename(path+unsigned, path)
}

// moves puts files into a new folder in the spool, where they are in nobody's way. Beside the spool, there can be another disk, or a place in
// which only an administrator can make something.
func (s *folder) moves(files []int64) (aside string, err error) {
	if len(files) == 0 {
		return "", nil
	}
	aside = filepath.Join(s.Folder, old+time.Now().Format("20060102-150405"))
	for err = s.disk.MakeFolder(aside); errors.Is(err, fs.ErrExist); err = s.disk.MakeFolder(aside) {
		aside += "x" // the second one within a second
	}
	if err == nil {
		err = s.disk.Sync(s.Folder) // or a file could lose its place before the new one is there
	}
	if err != nil {
		return "", err
	}
	there := func(n int64) string { return filepath.Join(aside, strconv.FormatInt(n, 10)) }
	for _, n := range files {
		if err = s.disk.Rename(s.path(n), there(n)); err != nil && !isMissing(err) {
			break
		}
		err = nil
		s.forget(n)
	}
	err = errors.Join(err, s.disk.Sync(aside), s.disk.Sync(s.Folder)) // or a number could be taken after a failure of the power
	if err != nil {
		// The disk says only once that it has lost new names. So the next start has to move all of them anew, or it would believe that they are safe.
		for _, n := range files {
			_ = s.disk.Rename(there(n), s.path(n))
		}
	}
	return aside, err
}

// IsAside reports whether a name in the spool is that of a folder with files that were moved aside.
func IsAside(name string) bool { return strings.HasPrefix(name, old) }

// Aside returns the folders in a spool with files that were moved aside, and that nobody has deleted yet.
func Aside(folder string) ([]string, error) {
	if real, err := filepath.EvalSymlinks(folder); err == nil {
		folder = real
	}
	entries, err := os.ReadDir(folder)
	var all []string
	for _, entry := range entries {
		path := filepath.Join(folder, entry.Name())
		if !IsAside(entry.Name()) {
			continue
		}
		if files, err := os.ReadDir(path); err == nil && len(files) == 0 { // the engine has ended before it could move anything
			continue
		}
		all = append(all, path)
	}
	return all, err
}

// Tidy implements Spool.
func (s *folder) Tidy(rows []int64, last int64) (aside string, err error) {
	s.mu.Lock()
	all := slices.Sorted(maps.Keys(s.files))
	s.mu.Unlock()
	isOlder := s.isOlder || s.highest > last
	needed := map[int64]bool{}
	for _, n := range rows {
		needed[n] = n <= last
	}
	var foreign []int64
	for _, n := range all {
		switch {
		case needed[n]:
		case !isOlder:
			_ = s.Delete(n) // if it stays, it only takes room, until it can go or the next start
		default:
			foreign = append(foreign, n)
		}
	}
	if len(foreign) > 0 {
		// The highest number can be the first one that is gone after a failure of the power. Then the next start still has to know that nothing
		// may be deleted. If the last start has failed, the disk can have lost this without a word, so it is written each time. It is on the
		// disk before the first file moves.
		if err := s.signs(olderName); err != nil {
			return "", err
		}
	}
	if aside, err = s.moves(foreign); err != nil {
		return aside, err
	}
	for _, n := range s.halves {
		if err := s.disk.Remove(s.path(n)); err == nil || isMissing(err) {
			_ = s.unmark(n)
		}
	}
	if isOlder && s.disk.Sync(s.Folder) == nil { // or one of the halves could come back alone, with the highest number
		_ = s.disk.Remove(filepath.Join(s.Folder, olderName)) // if it stays, the next start moves something aside that it could delete
	}
	return aside, nil
}

// Make implements Spool.
func (s *folder) Make(n int64) (File, error) {
	h, err := s.make(n, false, false)
	if err != nil {
		return nil, err
	}
	h.whole.Unlock()
	return h, nil
}

// make is Make for a file that others can open by its number, but whose lock whole the caller has: they wait until it has its content. A Sync
// waits for isAll instead, because it waits for no write. So a copy has that from the beginning, and the caller closes it.
func (s *folder) make(n int64, isCopy, isLarge bool) (*handle, error) {
	if n <= 0 {
		return nil, fmt.Errorf("no file of the spool can have the number %d", n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files[n] != nil {
		return nil, fmt.Errorf("file %d: %w", n, fs.ErrExist)
	}
	f, err := s.disk.Open(s.path(n), true)
	if err != nil {
		return nil, orFull(err, 1)
	}
	c := &content{spool: s, n: n, changing: make(chan struct{}, 1), file: f, open: 1, isWritten: true, canHaveMark: isLarge}
	if isCopy {
		c.isAll = make(chan struct{})
	}
	if _, c.at, err = f.Stat(); err != nil {
		return nil, errors.Join(err, f.Close(), s.disk.Remove(s.path(n)))
	}
	c.whole.Lock() // nobody else has it yet, so this does not wait
	s.files[n] = c
	return &handle{content: c, file: f}, nil
}

// Open implements Spool.
func (s *folder) Open(n int64) (File, error) {
	h, err := s.open(n)
	if err != nil {
		return nil, err
	}
	return h, nil
}

func (s *folder) open(n int64) (*handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.files[n]
	if c == nil {
		return nil, fmt.Errorf("file %d: %w", n, fs.ErrNotExist)
	}
	if c.file == nil {
		f, err := s.disk.Open(s.path(n), false)
		if err != nil {
			return nil, err
		}
		c.file = f
	}
	c.open++
	return &handle{content: c, file: c.file}, nil
}

// Copy implements Spool.
func (s *folder) Copy(ctx context.Context, n, from int64) (File, error) {
	other, err := s.open(from)
	if err != nil {
		return nil, err
	}
	isLate := false
	defer func() {
		if !isLate {
			other.Close()
		}
	}()
	leave, err := other.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	isLarge := other.Size() > s.atOnce
	// What the disk has lost of it has to show here, and not to look like a whole copy.
	if isLarge {
		err = s.brokenOf(other.content)
	} else {
		err = other.Sync()
	}
	if err != nil {
		return nil, err
	}
	losses, _ := s.lostNames()
	if isLarge {
		if err := s.mark(n); err != nil {
			return nil, err
		}
	}
	h, err := s.make(n, true, isLarge)
	if err != nil {
		if isLarge {
			_ = s.unmark(n)
		}
		return nil, err
	}
	if isLarge {
		// If the disk has lost names meanwhile, that of the mark can be one of them. After a failure of the power, half a file would look whole.
		if now, lost := s.lostNames(); now != losses {
			h.whole.Unlock()
			err = lost
		} else {
			err = h.follows(other)
		}
	} else {
		err = h.fill(ctx, other)
	}
	if err != nil {
		_ = s.breaks(err, h.content)
	}
	if err != nil || !isLarge { // or late.copies says it
		close(h.isAll)
	}
	if err != nil {
		if s.Delete(n) == nil && isLarge { // if that fails too, the next start does it
			_ = s.unmark(n)
		}
		_ = h.Close()
		return nil, err
	}
	isLate = isLarge
	return h, nil
}

// Bring implements Spool.
func (s *folder) Bring(ctx context.Context, n int64, from File) (File, error) {
	// What the disk has lost of it has to show here, and not to look like a whole copy. So has the rest of one that is still being copied.
	if err := from.Sync(); err != nil {
		return nil, err
	}
	h, err := s.make(n, false, false)
	if err != nil {
		return nil, err
	}
	if err := h.brings(ctx, from); err != nil {
		_ = s.breaks(err, h.content)
		_ = s.Delete(n) // or the next start does it
		_ = h.Close()
		return nil, err
	}
	return h, nil
}

// lostNames returns how often the disk has lost names, and what it said the last time.
func (s *folder) lostNames() (times int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.losses, s.lost
}

// mostTries is how many of the files that have stayed are tried again with each one that goes.
const mostTries = 10

// Delete implements Spool. On Windows, a scanner or a backup that has a file open can keep it from going, although nobody needs it any more. It would count until the
// next start, and after some time no program could save anything. So it is tried again.
func (s *folder) Delete(n int64) error {
	s.mu.Lock()
	again := slices.Clone(s.stays[:min(len(s.stays), mostTries)])
	s.stays = slices.Delete(s.stays, 0, len(again))
	s.mu.Unlock()
	for _, other := range again {
		if other != n {
			_ = s.deletes(other)
		}
	}
	return s.deletes(n)
}

func (s *folder) deletes(n int64) error {
	if h, err := s.open(n); err == nil { // or nobody could tell any more how much room it had
		defer h.Close()
	}
	if err := s.disk.Remove(s.path(n)); err != nil && !isMissing(err) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.stays = append(s.stays, n)
		return err
	}
	if s.forget(n) {
		_ = s.unmark(n) // or the next start does it
	}
	return nil
}

// forget is for a file that has lost its name.
func (s *folder) forget(n int64) (canHaveMark bool) {
	s.mu.Lock()
	c := s.files[n]
	if c == nil {
		s.mu.Unlock()
		return false
	}
	delete(s.files, n)
	c.isGone = true
	unused := c.unused()
	s.mu.Unlock()
	if unused != nil {
		_ = unused.Close()
	}
	return c.canHaveMark
}

// Frees implements Spool.
func (s *folder) Frees(n int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.files[n]
	if c == nil || c.open > 0 {
		return 0
	}
	room := c.room
	if f, err := s.disk.Open(s.path(n), false); err == nil {
		if onDisk, err := f.Room(); err == nil {
			room = min(room, onDisk+length(c.empty))
		}
		_ = f.Close()
	}
	for _, other := range s.files {
		if other.like == c {
			room -= other.shared // from then on, that one counts for these bytes
		}
	}
	return max(room, 0)
}

// Freed implements Spool.
func (s *folder) Freed(room int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if room > 0 && s.free != unknown {
		s.free = min(s.free+room, mostFree)
		s.gone = append(s.gone, given{room, time.Now()})
	}
}

// Room implements Spool.
func (s *folder) Room() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return max(s.left(), 0)
}

// left is Room, or less than 0. The caller holds mu.
func (s *folder) left() int64 {
	if s.asked.IsZero() || time.Since(s.asked) >= often {
		s.gone = slices.DeleteFunc(s.gone, func(g given) bool { return time.Since(g.at) > slowest })
		gone := int64(0)
		for _, g := range s.gone {
			gone += g.room
		}
		if free, err := s.disk.Free(s.Folder); err == nil { // or what was known counts
			free -= s.owed
			// If it has less than was known, others can have taken it, or it has not seen yet what has gone.
			s.free = max(free, min(s.free, free+gone))
		}
		s.asked = time.Now()
	}
	return min(s.Most-s.used, s.free-s.Leave)
}
