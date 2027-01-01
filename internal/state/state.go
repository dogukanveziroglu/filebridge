package state

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	fileName = "state.db"
	damaged  = ".damaged-" // and the time, behind the name of a file that was moved aside
	// mark is behind the name of an empty file. It is there if the database turned out to be
	// damaged after its check at the start.
	mark = ".is-damaged"
)

// ErrNewer means that the database belongs to a newer version of the program.
var ErrNewer = errors.New("a newer version of filebridge has written it; install that version again")

// ErrDamaged means that SQLite can open the file, but that its content is not right. Whoever
// finds something in a table that cannot be there returns it from Read or Write.
var ErrDamaged = errors.New("the file is damaged")

// DB is the open database.
type DB struct {
	path     string
	write    *sql.DB // one connection, so that writers wait for each other in Go
	read     *sql.DB // sees the last finished write, and never waits for a writer
	warnings []string

	mu      sync.Mutex
	waiting []*change // for the next transaction of WriteTogether
}

// change is one call of WriteTogether.
type change struct {
	f    func(*sql.Tx) error
	err  error
	done chan struct{}
}

// Open opens the database in dir, or creates it. A damaged file is moved aside, never
// deleted, and an empty database takes its place; Warnings tells the user.
func Open(dir string) (*DB, error) {
	path := filepath.Join(dir, fileName)
	db, err := open(path)
	if isDamage(err) {
		if err := moveAside(path); err != nil {
			return nil, fmt.Errorf("%s is damaged and cannot be moved aside: %w", path, err)
		}
		db, err = open(path)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %w", path, err)
	}
	if db.warnings, err = keptWarnings(dir); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func open(path string) (*DB, error) {
	// SQLite would throw away the log of a database that is missing or empty.
	if size(path) <= 0 && size(path+"-wal") > 0 {
		return nil, ErrDamaged
	}
	if size(path) < 0 {
		_ = os.Remove(path + mark) // it was about a file that is gone
	}
	// SQLite gives its other files the mode of this one.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	// With synchronous=FULL a finished write survives a power failure. The queue relies on
	// it: a file at a target whose record is lost would be copied again under a second name.
	db := &DB{
		path:  path,
		write: connect(path, 1, "_txlock=immediate", "_pragma=synchronous(FULL)"),
		read:  connect(path, 4, "_pragma=query_only(1)"),
	}
	if err := db.prepare(migrations); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func connect(path string, connections int, options ...string) *sql.DB {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		path = "/" + path // file:///C:/...
	}
	// Otherwise SQLite writes parts of the tables into the folder of the system for temporary files. It deletes them
	// at once, but not if the engine is killed in that moment.
	options = append([]string{"_pragma=busy_timeout(5000)", "_pragma=journal_mode(WAL)", "_pragma=temp_store(MEMORY)"}, options...)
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

// prepare checks the file and brings it up to date.
func (db *DB) prepare(migrations []string) error {
	var version int
	if err := db.write.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return ErrNewer
	}
	if err := db.check(); err != nil {
		return err
	}
	for i, migration := range migrations[version:] {
		number := version + i + 1
		err := db.Write(context.Background(), func(tx *sql.Tx) error {
			if _, err := tx.Exec(migration); err != nil {
				return err
			}
			_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", number))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", number, err)
		}
	}
	return db.checkSchema(migrations)
}

// checkSchema compares the text of all tables, indexes and triggers with that of a new database. The
// check of SQLite does not read it, and with one wrong letter in a trigger no change would succeed.
func (db *DB) checkSchema(migrations []string) error {
	want, err := partsOf(strings.Join(migrations, "\n"))
	if err != nil {
		return err
	}
	got, err := texts(db.write, allParts)
	if err != nil {
		return err
	}
	for _, part := range want {
		if !slices.Contains(got, part) {
			return fmt.Errorf("%w: its tables are not those of this program", ErrDamaged)
		}
	}
	return nil
}

const allParts = "SELECT coalesce(sql, name) FROM sqlite_schema"

// made has the parts of new databases, by the statements that make them. An engine needs them once, and tests open thousands of databases.
var made sync.Map

func partsOf(statements string) ([]string, error) {
	if parts, isKnown := made.Load(statements); isKnown {
		return parts.([]string), nil
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // every connection has a memory of its own
	if _, err := db.Exec(statements); err != nil {
		return nil, err
	}
	parts, err := texts(db, allParts)
	if err == nil {
		made.Store(statements, parts)
	}
	return parts, err
}

func texts(db *sql.DB, query string) (all []string, err error) {
	rows, err := db.Query(query)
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

// check looks at every page and compares the indexes with their tables. If they differ, it could
// be the index alone, but nobody can say so: the table can be the wrong one.
func (db *DB) check() error {
	if size(db.path+mark) >= 0 {
		return ErrDamaged
	}
	var result string
	if err := db.write.QueryRow("PRAGMA integrity_check(1)").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("%w: %s", ErrDamaged, result)
	}
	return nil
}

// Write runs f in a transaction. When it returns nil, the changes are on the disk. When it
// returns an error, nothing has changed.
func (db *DB) Write(ctx context.Context, f func(*sql.Tx) error) error {
	return db.note(transact(ctx, db.write, f))
}

// WriteTogether is Write for small changes. Those that wait at the same time share one
// transaction, because nearly all of its time goes into the flush of the disk. Each of them
// still returns only when its changes are on the disk, and an error of one undoes only that
// one. f can run in another goroutine.
func (db *DB) WriteTogether(f func(*sql.Tx) error) error {
	c := &change{f: f, done: make(chan struct{})}
	db.mu.Lock()
	db.waiting = append(db.waiting, c)
	isFirst := len(db.waiting) == 1
	db.mu.Unlock()
	if isFirst {
		db.writeWaiting()
	}
	<-c.done
	return c.err
}

func (db *DB) writeWaiting() {
	var together []*change
	take := func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		together, db.waiting = append(together, db.waiting...), nil
	}
	err := transact(context.Background(), db.write, func(tx *sql.Tx) error {
		take() // only now, because others came while this one waited for its turn
		for _, c := range together {
			if _, err := tx.Exec("SAVEPOINT one"); err != nil {
				return err
			}
			if c.err = c.f(tx); c.err != nil {
				// After some errors, such as a full disk, SQLite has undone everything.
				if _, err := tx.Exec("ROLLBACK TO one"); err != nil {
					return c.err
				}
			}
			if _, err := tx.Exec("RELEASE one"); err != nil {
				return err
			}
		}
		return nil
	})
	if together == nil {
		take() // the transaction did not even begin
	}
	for _, c := range together {
		c.err = db.note(cmp.Or(c.err, err))
		close(c.done)
	}
}

// Read runs f in a transaction that sees the same state from beginning to end.
func (db *DB) Read(ctx context.Context, f func(*sql.Tx) error) error {
	return db.note(transact(ctx, db.read, f))
}

// note returns the error of a transaction. If the file is damaged, the next start has to
// begin a new one: the check can miss it, and then nothing would ever work again.
func (db *DB) note(err error) error {
	if !isDamage(err) {
		return err
	}
	f, markErr := os.OpenFile(db.path+mark, os.O_CREATE|os.O_WRONLY, 0o600)
	if markErr == nil {
		markErr = f.Close()
	}
	return errors.Join(fmt.Errorf("%w; the next start of the engine begins a new list", err), markErr)
}

func transact(ctx context.Context, db *sql.DB, f func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // does nothing after Commit
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Warnings are for the user.
func (db *DB) Warnings() []string { return slices.Clone(db.warnings) }

// Close closes the database.
func (db *DB) Close() error { return errors.Join(db.read.Close(), db.write.Close()) }

func isDamage(err error) bool {
	var e *sqlite.Error
	if errors.As(err, &e) {
		code := e.Code() & 0xff // without the details of the extended code
		return code == sqlite3.SQLITE_CORRUPT || code == sqlite3.SQLITE_NOTADB
	}
	return errors.Is(err, ErrDamaged)
}

// IsFull reports whether something could not be written because the disk is full.
func IsFull(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_FULL
}

// moveAside renames the database and the files that belong to it, and takes the mark away. If
// it is interrupted after the first one, open sees a log without a database or the mark, and
// it is called again.
func moveAside(path string) error {
	target := path + damaged + time.Now().Format("20060102-150405")
	for size(target) >= 0 || size(target+"-wal") >= 0 {
		target += "x" // the second one within a second
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(path+suffix, target+suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Remove(path + mark); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// keptWarnings warns about every file that was moved aside, also by an earlier start: after
// a crash the engine is started again so quickly that nobody would see the first warning.
func keptWarnings(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var kept []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), fileName+damaged) {
			continue
		}
		name := strings.TrimSuffix(strings.TrimSuffix(entry.Name(), "-wal"), "-shm")
		if !slices.Contains(kept, name) {
			kept = append(kept, name)
		}
	}
	for i, name := range kept {
		kept[i] = fmt.Sprintf("The list of transfers and of the trash was damaged, and a new one was started. Transfers that had not finished are lost, and unfinished copies can be left at their targets; their names contain fb- and end with .partial. What was deleted before can only be put back by hand: it is still in folders called .filebridge-trash or filebridge-trash, beside its old place. If you have shared files with links, these still work until their end, and are not in the list any more. If you have set limits for the speed, they are gone, so set them again. The damaged list is in %s; this warning ends with the next start of filebridge after you have deleted that file.", filepath.Join(dir, name))
	}
	return kept, nil
}

// size returns -1 if there is no such file.
func size(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return info.Size()
}
