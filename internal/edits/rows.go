package edits

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file reads and writes the table edits. What the queue and the volumes do with a save changes rows too, so every step reads its row anew.

// The stages of an edit.
const (
	fetching = "fetching"
	opened   = "open"
	ended    = "ended"
)

type row struct {
	n           int64
	id          string
	at          wire.Location
	stage       string
	isReadOnly  bool
	name        string // of the copy; "" until it is here
	file        string
	base        *changes.Base
	looked      *wire.Entry // what the server has said before the copy was fetched
	ignoreCase  bool
	mode        *changes.Mode
	isEncrypted bool
	atServer    string // SHA-256 of what the server has given, or has got
	taken       string // the same of the last save that was taken
	version     int64  // its number in the spool, or 0 if the copy was never saved
	question    wire.EditQuestion
	theirs      *wire.Entry
	reason      *wire.ErrorPayload
	opened      string
	createdAt   time.Time
	savedAt     time.Time
	sentAt      time.Time
	usedAt      time.Time
	endedAt     time.Time
}

const columns = `n, id, connection, path, stage, read_only, name, file, base, looked, ignore_case, mode, encrypted, at_server, taken, version,
	question, theirs, reason, opened, created_at, saved_at, sent_at, used_at, ended_at`

type scanner interface{ Scan(dest ...any) error }

func scan(from scanner) (r row, err error) {
	var base, looked, mode, theirs, reason sql.NullString
	var created, used int64
	var saved, sent, end sql.NullInt64
	err = from.Scan(&r.n, &r.id, &r.at.Connection, &r.at.Path, &r.stage, &r.isReadOnly, &r.name, &r.file, &base, &looked, &r.ignoreCase, &mode, &r.isEncrypted,
		&r.atServer, &r.taken, &r.version, &r.question, &theirs, &reason, &r.opened, &created, &saved, &sent, &used, &end)
	if err != nil {
		return row{}, err
	}
	r.createdAt, r.savedAt, r.sentAt, r.usedAt, r.endedAt = moment(created), moment(saved.Int64), moment(sent.Int64), moment(used), moment(end.Int64)
	if r.base, err = changes.UnpackBase(base); err != nil {
		return row{}, err
	}
	err = errors.Join(unpack(looked, &r.looked), unpack(mode, &r.mode),
		unpack(theirs, &r.theirs), unpack(reason, &r.reason))
	return r, err
}

func unpack(text sql.NullString, into any) error {
	if !text.Valid {
		return nil
	}
	if err := json.Unmarshal([]byte(text.String), into); err != nil {
		return fmt.Errorf("%w: %w", state.ErrDamaged, err)
	}
	return nil
}

// pack is for types that can always be encoded.
func pack[T any](v *T) any {
	if v == nil {
		return nil
	}
	data, _ := json.Marshal(v)
	return string(data)
}

func moment(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func millis(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

var errOver = wire.Errorf(wire.CodeNotFound, "this file is not open any more")

// get returns an edit, or not_found.
func get(tx *sql.Tx, id string) (row, error) {
	r, err := scan(tx.QueryRow("SELECT "+columns+" FROM edits WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return row{}, errOver
	}
	return r, err
}

func find(tx *sql.Tx, which string, args ...any) (all []row, err error) {
	rows, err := tx.Query("SELECT "+columns+" FROM edits WHERE "+which, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		one, err := scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, one)
	}
	return all, rows.Err()
}

func insert(tx *sql.Tx, r row) error {
	_, err := tx.Exec(`INSERT INTO edits (id, connection, path, stage, read_only, file, encrypted, created_at, used_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.id, r.at.Connection, r.at.Path, r.stage, r.isReadOnly, r.file, r.isEncrypted, millis(r.createdAt), millis(r.usedAt))
	return err
}

// save writes everything of an edit that can be another one.
func save(tx *sql.Tx, r row) error {
	_, err := tx.Exec(`UPDATE edits SET connection = ?, path = ?, stage = ?, read_only = ?, name = ?, file = ?, base = ?, looked = ?, ignore_case = ?, mode = ?,
		at_server = ?, taken = ?, version = ?, question = ?, theirs = ?, reason = ?, opened = ?, saved_at = ?, sent_at = ?, used_at = ?, ended_at = ? WHERE n = ?`,
		r.at.Connection, r.at.Path, r.stage, r.isReadOnly, r.name, r.file, changes.PackBase(r.base), pack(r.looked), r.ignoreCase, pack(r.mode),
		r.atServer, r.taken, r.version, r.question, pack(r.theirs), pack(r.reason), r.opened, millis(r.savedAt), millis(r.sentAt), millis(r.usedAt), millis(r.endedAt), r.n)
	return err
}

// now is an edit as the tables have it, all of it at one moment.
type now struct {
	row
	change *changes.Change // with the last save, if the server does not have it
	step   changes.Step    // what the queue does with that
	isCut  bool            // its connection is deleted, so nothing of it can be sent or fetched any more
}

func (r row) asOf(tx *sql.Tx) (n now, err error) {
	n.row = r
	if r.version == 0 {
		return n, nil
	}
	c, ok, err := changes.OfEdit(tx, r.id, r.version)
	if err != nil || !ok {
		return n, err
	}
	n.change = &c
	n.step, err = changes.StepOf(tx, c)
	return n, err
}

// isOurs reports whether the last save waits for the server, and belongs to this edit.
func (n now) isOurs() bool { return n.change != nil && n.change.HasPlace() && n.change.Edit == n.id }

// isOvertaken reports whether the last save is neither at the server nor on its way: a program in a mounted folder has saved something at its place, or
// has taken it away. The copy has it.
func (n now) isOvertaken() bool {
	return n.version != 0 && n.taken != n.atServer && (n.change == nil || !n.change.HasPlace() || n.change.Edit != n.id && n.change.Whole != n.version)
}
