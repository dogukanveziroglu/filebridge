package changes

import (
	"database/sql"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about what programs have seen of files. The core of the volumes has that in memory, and here it is only for the next engine.

// Seen is what a program has last opened or saved at a place. Base is nil if something of the program was forgotten, and nobody knows of
// which files.
type Seen struct {
	PID      int
	Start    time.Time
	At       wire.Location
	Base     *Base
	IsListed bool // its time is only that of a list
}

// SaveSeen replaces what the tables have, the one that was used last at the end.
func SaveSeen(tx *sql.Tx, all []Seen) error {
	if err := exec(tx, "DELETE FROM seen"); err != nil {
		return err
	}
	insert, err := tx.Prepare("INSERT INTO seen (pid, started, connection, path, base, listed) VALUES (?, ?, ?, ?, ?, ?)")
	if err != nil {
		return err
	}
	defer insert.Close()
	for _, s := range all {
		if _, err := insert.Exec(s.PID, s.Start.UnixNano(), s.At.Connection, s.At.Path, packBase(s.Base), s.IsListed); err != nil {
			return err
		}
	}
	return nil
}

// SaveUnseen says that until a moment, programs have opened files in some folders, and nobody knows which.
func SaveUnseen(tx *sql.Tx, until time.Time, folders ...wire.Location) error {
	for _, at := range folders {
		if err := exec(tx, "INSERT OR REPLACE INTO unseen (connection, path, until) VALUES (?, ?, ?)", at.Connection, at.Path, millis(until)); err != nil {
			return err
		}
	}
	return nil
}

// ReadSeen returns what SaveSeen and SaveUnseen have written.
func ReadSeen(tx *sql.Tx) (all []Seen, unseen map[wire.Location]time.Time, err error) {
	all, err = list(tx, func(row scanner) (s Seen, err error) {
		var started int64
		var base sql.NullString
		if err := row.Scan(&s.PID, &started, &s.At.Connection, &s.At.Path, &base, &s.IsListed); err != nil {
			return Seen{}, err
		}
		s.Start = time.Unix(0, started)
		s.Base, err = unpackBase(base)
		return s, damaged(err)
	}, "SELECT pid, started, connection, path, base, listed FROM seen ORDER BY n")
	if err != nil {
		return nil, nil, err
	}
	unseen = map[wire.Location]time.Time{}
	_, err = list(tx, func(row scanner) (at wire.Location, err error) {
		var until int64
		err = row.Scan(&at.Connection, &at.Path, &until)
		unseen[at] = moment(until)
		return at, err
	}, "SELECT connection, path, until FROM unseen")
	return all, unseen, err
}
