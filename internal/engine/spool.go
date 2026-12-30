package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file opens the spool, before the queue and the volumes. See docs/design/volumes.md, section 11.

// spoolFolder is where the spool is. rcl.Config.Spool has to be the same.
func spoolFolder(stateDir string) string { return filepath.Join(stateDir, "spool") }

// isInSpool reports whether a place is a file of the spool. The queue may send it, and nothing else in the folders of the engine.
func isInSpool(at wire.Location) bool {
	return at.Connection == wire.SpoolID && spool.Number(at.Path) != 0
}

// openSpool finds out what the last engine has left. That has to be over before the queue and the volumes are opened. The warnings say
// where files are that belong to no list any more.
func openSpool(ctx context.Context, db database, stateDir string) (_ spool.Spool, warnings []string, err error) {
	folder := spoolFolder(stateDir)
	failed := func(err error) (spool.Spool, []string, error) {
		return nil, nil, fmt.Errorf("cannot open the folder %s with the files that were not sent yet: %w", folder, err)
	}
	cfg := spool.Config{Folder: folder, Most: spool.Most, Leave: spool.Leave}
	var known []changes.Change
	err = db.Read(ctx, func(tx *sql.Tx) (err error) {
		if cfg.Database, err = changes.Database(tx); err == nil {
			known, err = changes.All(tx)
		}
		return err
	})
	if err != nil {
		return failed(err)
	}
	isThere := spool.IsThere(cfg)
	if err := ownFolder(folder, isThere); err != nil {
		return failed(err)
	}
	s, first, err := spool.Open(cfg)
	if err != nil {
		return failed(err)
	}
	second, err := settle(ctx, db, s, isThere)
	if err != nil {
		return failed(err)
	}
	var left []changes.Change
	err = db.Read(ctx, func(tx *sql.Tx) (err error) {
		left, err = changes.All(tx)
		return err
	})
	if err != nil {
		return failed(err)
	}
	// At the second start without the disk, the folder in its place is the spool of this database too, but it has nothing.
	isEmpty := len(left) > 0 && !slices.ContainsFunc(left, func(c changes.Change) bool { return !c.IsLost() })
	if !isThere && len(known) > 0 || isEmpty {
		warnings = append(warnings, fmt.Sprintf("The folder %s does not have the files that programs have saved in mounted folders and that were not sent yet. If it is on another disk, connect that one and start filebridge again. Until then these files cannot be sent. What programs save meanwhile is in the folder that has the place of the disk, and the disk would cover it. So wait until that was sent before you connect the disk.", folder))
	}
	if !home.IsClosed(folder) {
		warnings = append(warnings, fmt.Sprintf("The folder %s is on a disk that keeps no permissions. So other users of this computer can perhaps read there what programs save in mounted folders, until it is sent.", folder))
	}
	aside, _ := spool.Aside(folder) // without an answer, at least what has gone there just now
	for _, folder := range []string{first, second} {
		if folder != "" && !slices.Contains(aside, folder) {
			aside = append(aside, folder)
		}
	}
	for _, folder := range aside {
		warnings = append(warnings, fmt.Sprintf("Programs have saved files in mounted folders, and the list with their names and places is damaged, or an older one has taken its place. So nobody knows whether they were sent. They are in %s, with numbers for names. Look at them and keep what you need. This warning ends with the next start of filebridge after you have deleted that folder.", folder))
	}
	return s, warnings, nil
}

// ownFolder makes sure that nobody else can exchange what programs have saved, because it is sent in the name of this user. The folder can
// be a link to one that was made for everybody. isThere is that of the spool.
func ownFolder(folder string, isThere bool) error {
	switch _, err := os.Stat(folder); {
	case err == nil:
	case !errors.Is(err, fs.ErrNotExist):
		return err
	default:
		if _, err := os.Lstat(folder); err == nil {
			return errors.New("it is a link to a folder that is not there. If that is on another disk, connect it and start filebridge again")
		}
		return nil // it is made later
	}
	if !isThere && !home.IsClosed(folder) { // to close a folder that others use for something else would be a surprise for them
		entries, err := os.ReadDir(folder)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			// It can be the spool of another database, for example after a damage of the first one. Then its files go aside.
			if !spool.IsName(entry.Name()) {
				return fmt.Errorf("it is open to other users of this computer, and has other files in it, such as %q. Make a folder of its own for it", entry.Name())
			}
		}
	}
	if err := home.Close(folder); err != nil {
		return fmt.Errorf("%w. It has to belong only to you, or others could exchange the files. If it is on another disk, connect that one first", err)
	}
	return nil
}

// database is what is needed of state.DB.
type database interface {
	Read(ctx context.Context, f func(*sql.Tx) error) error
	Write(ctx context.Context, f func(*sql.Tx) error) error
}

// settle brings the rows and the files together after the end of an engine. isThere is that of the spool. aside is that of Spool.Tidy.
func settle(ctx context.Context, db database, s spool.Spool, isThere bool) (aside string, err error) {
	isOpen := map[int64]bool{}   // what was being written
	isCutOff := map[int64]bool{} // what was that at an earlier start, when the disk with it can have been missing
	look := func(n int64) (size int64, at time.Time, ok bool) {
		f, err := s.Open(n)
		if err != nil { // after any other error the file is there, and whoever wants to send it finds out more
			// If the disk is missing, nobody can tell whether a file was made for what a program was writing.
			return -1, time.Time{}, !errors.Is(err, fs.ErrNotExist) || isOpen[n] && !isThere
		}
		defer f.Close()
		if isOpen[n] || isCutOff[n] { // or it would be in the list, and a failure of the power could still take it away
			_ = f.Sync()
		}
		return f.Size(), f.Time(), true
	}
	var rows []int64
	var last int64
	var versions []changes.Version
	err = db.Write(ctx, func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		if err != nil {
			return err
		}
		for _, c := range all {
			isOpen[c.Next] = true
			isCutOff[c.Whole] = c.State == wire.ChangeInterrupted || c.State == wire.ChangeIncomplete
		}
		if rows, last, err = changes.Recover(tx, look, time.Now()); err != nil {
			return err
		}
		for _, n := range rows {
			v, err := changes.VersionOf(tx, n)
			if err != nil {
				return err
			}
			versions = append(versions, v)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if aside, err = s.Tidy(rows, last); err != nil {
		return aside, err
	}
	for _, v := range versions {
		setTime(s, v)
	}
	return aside, nil
}

// setTime gives a whole version the time that a program has set. That is written down first, so the engine or the power can have gone
// before the file had it. After an error the time is only not the right one.
func setTime(s spool.Spool, v changes.Version) {
	if v.Size < 0 {
		return
	}
	f, err := s.Open(v.N)
	if err != nil {
		return
	}
	defer f.Close()
	if !f.Time().Equal(v.MTime) && f.SetTime(v.MTime) == nil {
		_ = f.Sync()
	}
}
