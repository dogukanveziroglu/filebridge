package copies

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file makes the folder of a store, once, and opens it. In it are the files of a spool, the database, a lock, and a mark for programs that make backups.

const (
	lockName = "copies.lock"
	// tagName is the file by which tar, restic and borg leave a folder out if they are told to, see bford.info/cachedir.
	tagName = "CACHEDIR.TAG"
	tagText = "Signature: 8a477f597d28d172789f06886806bc55\n# The files in this folder are copies of files at servers, made by filebridge.\n"
	// damagedMark is behind the name of the database in that of an empty file, if it has turned out to be damaged while the store was open.
	damagedMark = ".is-damaged"
	// damagedName is behind it in that of a database that was set aside, before the time.
	damagedName = ".damaged-"
	// roomForAll is for the spool, because the store counts for itself: what a person keeps has no limit.
	roomForAll = math.MaxInt64 / 2
	// mostAtOnce is how many files are written at the same time. Together, the disk needs hardly longer for them than for one.
	mostAtOnce = 8
)

// Make makes the folder of a store, and returns its random name. Whoever calls it writes both down, and gives them to Open from then on: a store that is not
// there is never made anew by itself. The folder above it has to be there. If the folder is a store already, such as one of an engine that has lost its
// list, it stays as it is, and isNew is false.
func Make(folder string) (id string, isNew bool, err error) {
	failed := func(err error) (string, bool, error) {
		return "", false, fmt.Errorf("cannot keep files in %s: %w", folder, err)
	}
	if err := os.Mkdir(folder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return failed(err)
	}
	if folder, err = filepath.EvalSymlinks(folder); err != nil {
		return failed(err)
	}
	if id, err = spool.DatabaseOf(folder); err != nil {
		return failed(err)
	}
	if id != "" {
		return id, false, nil
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return failed(err)
	}
	// An engine can have ended while it made the store. The name comes last, so nothing was in it yet.
	leftovers := []string{lockName, tagName, databaseName, databaseName + "-wal", databaseName + "-shm", databaseName + "-journal", "database.new"}
	for _, entry := range entries {
		if !slices.Contains(leftovers, entry.Name()) && !names.IsJunk(entry.Name()) { // such as what the Finder leaves in every folder
			return failed(fmt.Errorf("%w, such as %q", ErrTaken, entry.Name()))
		}
	}
	if err := closes(folder); err != nil {
		return failed(err)
	}
	lock, err := locks(folder)
	if err != nil {
		return failed(err)
	}
	defer lock.Unlock()
	for _, name := range leftovers[2:] {
		if err := os.Remove(filepath.Join(folder, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return failed(err)
		}
	}
	random := make([]byte, 16)
	_, _ = rand.Read(random) // which never fails
	id = hex.EncodeToString(random)
	if err := os.WriteFile(filepath.Join(folder, tagName), []byte(tagText), 0o600); err != nil {
		return failed(err)
	}
	leaveOutOfBackups(folder)
	if err := create(folder, id); err != nil {
		return failed(err)
	}
	if _, _, err := spool.Open(spool.Config{Folder: folder, Database: id, Most: roomForAll}); err != nil { // which writes the name
		return failed(err)
	}
	return id, true, nil
}

// closes makes sure that nobody else can look into a folder.
func closes(folder string) error {
	if err := home.Close(folder); err != nil {
		return fmt.Errorf("%w: %w", ErrOpen, err)
	}
	if !home.IsClosed(folder) {
		return fmt.Errorf("%w, because its disk keeps no permissions", ErrOpen)
	}
	return nil
}

func locks(folder string) (*flock.Flock, error) {
	lock := flock.New(filepath.Join(folder, lockName), flock.SetPermissions(0o600))
	isLocked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("cannot lock it: %w", err)
	}
	if !isLocked {
		return nil, ErrInUse
	}
	return lock, nil
}

// Folder returns where the store is, without links. Whoever wires it keeps everybody else away from there, before anything can be in it.
func (s *Store) Folder() string { return s.cfg.Folder }

func (s *Store) database() string { return filepath.Join(s.cfg.Folder, databaseName) }

// isStill reports whether the folder is the one that was opened. Otherwise a file could be made below the place of a disk that was pulled out.
func (s *Store) isStill() bool {
	is, err := os.Stat(s.cfg.Folder)
	return err == nil && os.SameFile(is, s.is)
}

// Open opens a store that Make has made. The warnings are for people. After ErrNotThere nothing was made or changed, and nothing is kept until the store
// can be opened.
func Open(cfg Config) (_ *Store, warnings []string, err error) {
	s := &Store{
		cfg: cfg, limits: cfg.Limits.orUsual(), freeing: make(chan struct{}, 1), storing: make(chan struct{}, mostAtOnce), uses: map[useKey]use{}, holds: map[int64]int{}, going: map[int64]bool{},
		steps: map[string][]Step{}, unsure: map[listKey]time.Time{}, inDoubt: map[string]bool{}, catches: map[*Catch]bool{}, arriving: map[*coming]bool{}, pins: pinsOf(cfg.Kept),
	}
	if s.cfg.patience == 0 {
		s.cfg.patience = patience
	}
	if s.cfg.files == nil {
		s.cfg.files = spool.Open
	}
	if s.cfg.leave == 0 {
		s.cfg.leave = Leave
	}
	defer func() {
		if err != nil {
			if s.db != nil {
				_ = s.db.close()
			}
			if s.lock != nil {
				_ = s.lock.Unlock()
			}
			if !errors.Is(err, ErrNotThere) && !errors.Is(err, ErrInUse) {
				err = fmt.Errorf("cannot use %s with the files that stay on this computer: %w", cfg.Folder, err)
			}
		}
	}()
	of := spool.Config{Folder: cfg.Folder, Database: cfg.ID, Most: roomForAll, Leave: s.cfg.leave, IsMade: true}
	if real, err := filepath.EvalSymlinks(cfg.Folder); err == nil {
		of.Folder, s.cfg.Folder = real, real
	}
	if cfg.ID == "" || !spool.IsThere(of) {
		return nil, nil, ErrNotThere
	}
	if err := closes(of.Folder); err != nil {
		return nil, nil, err
	}
	if s.lock, err = locks(of.Folder); err != nil {
		return nil, nil, err
	}
	if s.is, err = os.Stat(of.Folder); err != nil {
		return nil, nil, err
	}
	damage, err := s.opensDatabase()
	if err != nil {
		return nil, nil, err
	}
	if s.files, _, err = s.cfg.files(of); errors.Is(err, spool.ErrNotThere) {
		return nil, nil, ErrNotThere
	} else if err != nil {
		return nil, nil, err
	}
	if damage == nil {
		if err = s.begins(); isDamage(err) { // which the check has missed
			damage = err
			if err := s.db.close(); err != nil {
				return nil, nil, err
			}
			s.db = nil
		} else if err != nil {
			return nil, nil, err
		}
	}
	if damage != nil {
		s.log("the store of files that stay on this computer is set aside", damage)
		if err := s.setsAside(); err != nil {
			return nil, nil, err
		}
		if err := s.begins(); err != nil {
			return nil, nil, err
		}
	}
	s.isBeside = cfg.Spool != "" && isOneDisk(of.Folder, cfg.Spool)
	return s, s.warnings(), nil
}

// opensDatabase returns as damage why the database cannot be used, although it can be read.
func (s *Store) opensDatabase() (damage, err error) {
	path := s.database()
	if _, err := os.Stat(path + damagedMark); err == nil {
		return errors.New("it was found to be damaged"), nil
	}
	// SQLite would take an empty file for a new database, and throw away the log of one that is missing.
	switch info, err := os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return errors.New("the database is missing"), nil
	case err != nil:
		return nil, err
	case info.Size() == 0:
		return errors.New("the database is empty"), nil
	}
	s.db = openDatabase(path)
	err = s.db.check(s.cfg.ID)
	if isDamage(err) || errors.Is(err, errForeign) {
		closeErr := s.db.close()
		s.db = nil
		return err, closeErr
	}
	return nil, err
}

func isThere(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// setsAside puts a damaged database and all files into a place where they are in nobody's way, and begins anew. The files go first: if the engine ends in the middle,
// the next start finds the damage once more, and no new database in which these files have no row.
func (s *Store) setsAside() error {
	if _, err := s.files.Tidy(nil, 0); err != nil {
		return err
	}
	path := s.database()
	target := path + damagedName + time.Now().Format("20060102-150405")
	for isThere(target) || isThere(target+"-wal") {
		target += "x" // the second one within a second
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(path+suffix, target+suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := create(s.cfg.Folder, s.cfg.ID); err != nil {
		return err
	}
	if err := os.Remove(path + damagedMark); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.db = openDatabase(path)
	return nil
}

// warnings tell of everything that was set aside, until somebody has deleted it.
func (s *Store) warnings() (all []string) {
	folders, _ := spool.Aside(s.cfg.Folder)
	entries, _ := os.ReadDir(s.cfg.Folder)
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, databaseName+damagedName) && !strings.HasSuffix(name, "-wal") && !strings.HasSuffix(name, "-shm") {
			folders = append(folders, filepath.Join(s.cfg.Folder, name))
		}
	}
	for _, path := range folders {
		all = append(all, fmt.Sprintf("The list of the files that stay on this computer was damaged, and a new one was started. What is at the servers comes back when somebody opens it. The old files have numbers for names. They and the damaged list are in %s. Look there if you miss a file that the server does not have any more, and delete it otherwise. This warning ends with the next start of filebridge after that.", path))
	}
	return all
}

// begins brings the tables and the files together after the end of an engine.
func (s *Store) begins() error {
	entries, err := os.ReadDir(s.cfg.Folder)
	if err != nil {
		return err
	}
	files := map[int64]bool{}
	for _, entry := range entries {
		if n := spool.Number(entry.Name()); n != 0 {
			files[n] = true
			s.last = max(s.last, n)
		}
	}
	var rows, lost []int64
	err = s.db.change(func(tx *transaction) error {
		err := tx.each("SELECT n FROM copies", nil, func(scan func(...any) error) error {
			var n int64
			err := scan(&n)
			if s.last = max(s.last, n); !files[n] {
				lost = append(lost, n) // the power can have failed after the file had gone, and before its row had
			} else {
				rows = append(rows, n)
			}
			return err
		})
		if err != nil {
			return err
		}
		for _, n := range lost {
			if err := tx.forgets(n); err != nil {
				return err
			}
		}
		// A number that was given once is never given again: a failure of the power could bring back the row of the first file.
		var highest int64
		if _, err := tx.first("SELECT coalesce(max(seq), 0) FROM sqlite_sequence WHERE name = 'copies'", nil, &highest); err != nil {
			return err
		}
		s.last = max(s.last, highest)
		if _, err := tx.exec("UPDATE store SET session = session + 1"); err != nil {
			return err
		}
		if _, err := tx.first("SELECT session, max((SELECT coalesce(max(used), 0) FROM lists), (SELECT coalesce(max(used), 0) FROM copies)) FROM store", nil, &s.session, &s.used); err != nil {
			return err
		}
		err = tx.each("SELECT DISTINCT connection FROM copies WHERE doubt", nil, func(scan func(...any) error) error {
			var connection string
			err := scan(&connection)
			s.inDoubt[connection] = true
			return err
		})
		if err != nil {
			return err
		}
		s.sum, err = s.pinsChange(tx, s.pins)
		return err
	})
	if err != nil {
		return err
	}
	// What has no row was not whole yet, or its row has gone first. And after a failure of the power the last rows can be missing, which is no
	// reason to keep files that nobody can name any more: so no number is too high for these rows.
	if _, err := s.files.Tidy(rows, math.MaxInt64); err != nil {
		return err
	}
	s.opened = time.Now()
	return s.db.learns(usualWrites, usualReads)
}

// Close ends the store. Copies that are open can be read to their end. It waits for the disk, but not for one that stands still.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.isOver {
		s.mu.Unlock()
		return nil
	}
	s.isOver = true
	catches := s.catches
	s.catches = map[*Catch]bool{}
	s.mu.Unlock()
	for c := range catches {
		c.End()
	}
	_, err := does(s, func() (struct{}, error) { return struct{}{}, s.writesUses() })
	s.mu.Lock()
	s.isClosed = true
	s.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		s.working.Wait()
		close(ended)
	}()
	timer := time.NewTimer(s.cfg.patience)
	defer timer.Stop()
	select {
	case <-ended:
	case <-timer.C:
		return ErrSlow // the lock stays until the end of the engine, because something can still be written
	}
	return errors.Join(err, s.db.close(), s.lock.Unlock())
}

func pinsOf(all []wire.Location) map[string]map[string]bool {
	pins := map[string]map[string]bool{}
	for _, at := range all {
		if pins[at.Connection] == nil {
			pins[at.Connection] = map[string]bool{}
		}
		pins[at.Connection][at.Path] = true
	}
	return pins
}
