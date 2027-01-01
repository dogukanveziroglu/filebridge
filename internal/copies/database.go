package copies

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// version is that of the tables. An engine refuses a newer one, and there is no older one yet.
const version = 1

// tables have what is in the store. All of it can be fetched once more but what is aside, so a commit does not wait for the disk: after a failure of the
// power the last ones can be missing, but never one in the middle.
const tables = `
CREATE TABLE store (
	id                TEXT NOT NULL,
	session           INTEGER NOT NULL -- how often it was opened
) STRICT;

-- What a server has said about a folder, or about one name in it. A name without a request of its own is what a step of ours has left there.
CREATE TABLE lists (
	n                 INTEGER PRIMARY KEY, -- a later list can have the same one
	connection        TEXT NOT NULL,
	folder            TEXT NOT NULL,
	name              TEXT NOT NULL, -- empty for the list of the folder
	generation        INTEGER NOT NULL, -- of the connection, when the server was asked
	session           INTEGER NOT NULL, -- this and turn say which one of two requests began later
	turn              INTEGER NOT NULL,
	began             INTEGER NOT NULL, -- the same by the clock on the wall, for people
	print             BLOB NOT NULL, -- of its record
	size              INTEGER NOT NULL,
	kept              INTEGER NOT NULL, -- 1: a person wants to keep it, so it never goes for its room
	used              INTEGER NOT NULL, -- a number that grows, and no time
	hours             INTEGER NOT NULL, -- in how many it was used
	hour              INTEGER NOT NULL, -- when the last one of these began
	age               INTEGER NOT NULL, -- of the connection when it was last used, see facts
	UNIQUE (connection, folder, name)
) STRICT;
CREATE INDEX lists_to_go ON lists (kept, hours > 1, used);
CREATE TABLE records (
	n                 INTEGER PRIMARY KEY, -- of the list
	record            BLOB NOT NULL
) STRICT;

CREATE TABLE copies (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT, -- the name of the file
	connection        TEXT NOT NULL,
	folder            TEXT NOT NULL,
	name              TEXT NOT NULL,
	state             TEXT NOT NULL CHECK (state IN ('whole', 'aside')),
	generation        INTEGER NOT NULL,
	session           INTEGER NOT NULL, -- this and turn are of the last look at the version
	turn              INTEGER NOT NULL,
	said              INTEGER NOT NULL, -- the same by the clock on the wall
	version           BLOB NOT NULL, -- what the server has said about the file
	size              INTEGER NOT NULL,
	sha256            TEXT NOT NULL,
	firm              INTEGER NOT NULL,
	doubt             INTEGER NOT NULL, -- 1: nobody gets it before a list has shown the version once more
	kept              INTEGER NOT NULL,
	used              INTEGER NOT NULL,
	hours             INTEGER NOT NULL,
	hour              INTEGER NOT NULL,
	age               INTEGER NOT NULL -- of the connection when it was last used or went aside
) STRICT;
CREATE INDEX copies_by_place ON copies (connection, folder, name);
CREATE UNIQUE INDEX copies_whole ON copies (connection, folder, name) WHERE state = 'whole';
CREATE INDEX copies_to_go ON copies (kept, state, hours > 1, used);
CREATE TABLE sums (
	n                 INTEGER PRIMARY KEY, -- of the copy
	sums              BLOB NOT NULL -- a CRC-32C of each part of the file
) STRICT;

CREATE TABLE facts (
	connection        TEXT PRIMARY KEY,
	generation        INTEGER NOT NULL, -- of the last step of ours that is in the lists and the copies
	age               INTEGER NOT NULL -- for how long its server was reachable, in nanoseconds
) STRICT, WITHOUT ROWID;
CREATE TABLE pins (
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL,
	PRIMARY KEY (connection, path)
) STRICT, WITHOUT ROWID;
`

const databaseName = "copies.db"

// database has one connection that writes, and some that read what was committed last.
type database struct {
	write, read *sql.DB

	mu    sync.Mutex
	ready map[*sql.DB]map[string]*sql.Stmt
	// before is called before each change, and its error is that of the change. Tests end the engine there.
	before func() error
}

// transaction is one of database.
type transaction struct {
	*sql.Tx
	statements func(query string) (*sql.Stmt, error)
}

func openDatabase(path string) *database {
	d := &database{
		// A checkpoint waits for the disk, so the store makes it when nobody waits, see rests. What is deleted is overwritten, which costs nothing that can be
		// measured: otherwise the names of an encrypted folder could stay in the file, see Erase.
		write: connect(path, 1, "_txlock=immediate", "_pragma=synchronous(NORMAL)", "_pragma=wal_autocheckpoint(0)", "_pragma=secure_delete(1)"),
		read:  connect(path, 4, "_pragma=query_only(1)"),
	}
	d.ready = map[*sql.DB]map[string]*sql.Stmt{d.write: {}, d.read: {}}
	return d
}

// connect makes no file: if the disk with the store is missing, an empty folder is in its place.
func connect(path string, connections int, options ...string) *sql.DB {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		path = "/" + path // file:///C:/...
	}
	options = append([]string{"mode=rw", "_pragma=busy_timeout(5000)", "_pragma=journal_mode(WAL)", "_pragma=temp_store(MEMORY)"}, options...)
	name := url.URL{Scheme: "file", Path: path, OmitHost: true, RawQuery: strings.Join(options, "&")}
	connector, err := sqlite.NewConnector(name.String())
	if err != nil {
		panic(err) // the options are not right
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(connections)
	db.SetMaxIdleConns(connections)
	return db
}

func (d *database) close() error { return errors.Join(d.read.Close(), d.write.Close()) }

// statement keeps each statement, because to read one takes longer than to run it.
func (d *database) statement(db *sql.DB, query string) (*sql.Stmt, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.ready[db][query]; s != nil {
		return s, nil
	}
	s, err := db.Prepare(query)
	if err == nil {
		d.ready[db][query] = s
	}
	return s, err
}

// change runs do in a transaction. After an error nothing has changed.
func (d *database) change(do func(tx *transaction) error) error {
	if d.before != nil {
		if err := d.before(); err != nil {
			return err
		}
	}
	return d.transact(d.write, do)
}

// look runs do in a transaction that sees the same state from beginning to end.
func (d *database) look(do func(tx *transaction) error) error { return d.transact(d.read, do) }

func (d *database) transact(db *sql.DB, do func(tx *transaction) error) error {
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // does nothing after Commit
	prepared := map[string]*sql.Stmt{}
	err = do(&transaction{tx, func(query string) (*sql.Stmt, error) {
		if s := prepared[query]; s != nil {
			return s, nil
		}
		s, err := d.statementIn(tx, db, query)
		if err == nil {
			prepared[query] = s
		}
		return s, err
	}})
	if err != nil {
		return err
	}
	return tx.Commit()
}

// statementIn is statement for a transaction. The one connection that writes is the one of the transaction, so nobody can prepare anything beside it.
func (d *database) statementIn(tx *sql.Tx, db *sql.DB, query string) (*sql.Stmt, error) {
	d.mu.Lock()
	s := d.ready[db][query]
	d.mu.Unlock()
	if s != nil {
		return tx.Stmt(s), nil
	}
	return tx.Prepare(query)
}

// learns prepares what every call needs, before the first one.
func (d *database) learns(writes, reads []string) error {
	for _, query := range writes {
		if _, err := d.statement(d.write, query); err != nil {
			return err
		}
	}
	for _, query := range reads {
		if _, err := d.statement(d.read, query); err != nil {
			return err
		}
	}
	return nil
}

func (tx *transaction) exec(query string, args ...any) (rows int64, err error) {
	s, err := tx.statements(query)
	if err != nil {
		return 0, err
	}
	result, err := s.Exec(args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// first reads the first row into the targets, and reports whether there is one.
func (tx *transaction) first(query string, args []any, targets ...any) (isThere bool, err error) {
	s, err := tx.statements(query)
	if err != nil {
		return false, err
	}
	err = s.QueryRow(args...).Scan(targets...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// each calls next for every row.
func (tx *transaction) each(query string, args []any, next func(scan func(targets ...any) error) error) error {
	s, err := tx.statements(query)
	if err != nil {
		return err
	}
	rows, err := s.Query(args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := next(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

// errDamaged means that the database can be opened, but that what is in it is not right.
var errDamaged = errors.New("the database is damaged")

// errForeign means that it is that of another store.
var errForeign = errors.New("the database belongs to another folder")

// ErrNewer means that a newer version of the program has written the store.
var ErrNewer = errors.New("a newer version of filebridge has written it")

// create makes the database of a new store.
func create(folder, id string) error {
	path := filepath.Join(folder, databaseName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600) // SQLite gives its other files the mode of this one
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	d := openDatabase(path)
	return errors.Join(d.change(func(tx *transaction) error {
		if _, err := tx.Exec(tables); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO store VALUES (?, 0)", id); err != nil {
			return err
		}
		_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version))
		return err
	}), d.close())
}

// check looks whether this is the database of a store, and whether all of its pages are in order.
func (d *database) check(id string) error {
	return d.transact(d.write, func(tx *transaction) error {
		var is int
		if _, err := tx.first("PRAGMA user_version", nil, &is); err != nil {
			return err
		}
		if is > version {
			return ErrNewer
		}
		var result string
		if _, err := tx.first("PRAGMA quick_check(1)", nil, &result); err != nil {
			return err
		}
		if result != "ok" || is != version {
			return fmt.Errorf("%w: %s", errDamaged, result)
		}
		want, err := partsOf(tables)
		if err != nil {
			return err
		}
		got, err := parts(tx.Tx)
		if err != nil {
			return err
		}
		if !slices.Equal(got, want) { // the check of SQLite does not read their text
			return errDamaged
		}
		var of string
		if isThere, err := tx.first("SELECT id FROM store", nil, &of); err != nil || !isThere {
			return errors.Join(errDamaged, err)
		}
		if of != id {
			return errForeign
		}
		return nil
	})
}

var made struct {
	sync.Once
	parts []string
	err   error
}

// partsOf returns the texts of the tables of a new store.
func partsOf(tables string) ([]string, error) {
	made.Do(func() {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			made.err = err
			return
		}
		defer db.Close()
		db.SetMaxOpenConns(1) // every connection has a memory of its own
		tx, err := db.Begin()
		if err != nil {
			made.err = err
			return
		}
		defer tx.Rollback()
		if _, made.err = tx.Exec(tables); made.err == nil {
			made.parts, made.err = parts(tx)
		}
	})
	return made.parts, made.err
}

func parts(tx *sql.Tx) (all []string, err error) {
	rows, err := tx.Query("SELECT coalesce(sql, name) FROM sqlite_schema ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		all = append(all, text)
	}
	return all, rows.Err()
}

func codeOf(err error) int {
	if e := (*sqlite.Error)(nil); errors.As(err, &e) {
		return e.Code() & 0xff // without the details of the extended code
	}
	return 0
}

func isDamage(err error) bool {
	code := codeOf(err)
	return code == sqlite3.SQLITE_CORRUPT || code == sqlite3.SQLITE_NOTADB || errors.Is(err, errDamaged)
}

// isFull reports whether something could not be written because the disk has no room.
func isFull(err error) bool {
	return codeOf(err) == sqlite3.SQLITE_FULL || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// wall is a time by the clock on the wall, as the tables have it.
func wall(at time.Time) int64 { return at.UnixNano() }

func fromWall(at int64) time.Time { return time.Unix(0, at) }
