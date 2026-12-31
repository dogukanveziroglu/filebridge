package state

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func open1(t *testing.T, dir string) *DB {
	t.Helper()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func addTransfer(t *testing.T, db *DB, id string) {
	t.Helper()
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO transfers (id, connections, target_connection, target_path, on_conflict, state, created_at)
			VALUES (?, '[]', 'c', '', 'skip', 'active', 0)`, id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func transfers(t *testing.T, db *DB) string {
	t.Helper()
	var ids sql.NullString
	err := db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT group_concat(id, ' ') FROM transfers").Scan(&ids)
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids.String
}

func pragma(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var value string
	if err := db.QueryRow("PRAGMA " + name).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestOpen(t *testing.T) {
	// Characters that mean something in the address of a database.
	name := "a?b#c%20d e"
	if runtime.GOOS == "windows" { // where no name can have a ?
		name = "a&b#c%20d e"
	}
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := open1(t, dir)
	addTransfer(t, db, "t_1")
	for _, pool := range []*sql.DB{db.read, db.write} {
		if mode := pragma(t, pool, "journal_mode"); mode != "wal" {
			t.Errorf("the journal mode is %s", mode)
		}
		if place := pragma(t, pool, "temp_store"); place != "2" {
			t.Errorf("temp_store is %s, want 2, which is MEMORY", place)
		}
	}
	if level := pragma(t, db.write, "synchronous"); level != "2" {
		t.Errorf("synchronous is %s, want 2, which is FULL", level)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Errorf("got %v, want the database, its log and its index", entries)
	}
	for _, entry := range entries {
		if info, err := entry.Info(); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s has the mode %v, %v", entry.Name(), info.Mode(), err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open1(t, dir)
	if got := transfers(t, db); got != "t_1" || len(db.Warnings()) != 0 {
		t.Errorf("after opening it again: %q, warnings %q", got, db.Warnings())
	}
}

func TestFailedWriteChangesNothing(t *testing.T) {
	db := open1(t, t.TempDir())
	failure := errors.New("no")
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("PRAGMA user_version = 999"); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) || pragma(t, db.write, "user_version") != strconv.Itoa(len(migrations)) {
		t.Errorf("got %v and the version %s", err, pragma(t, db.write, "user_version"))
	}
	err = db.Read(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM transfers")
		return err
	})
	if err == nil {
		t.Error("Read allows a change")
	}
}

func TestReadDoesNotWaitForWrite(t *testing.T) {
	db := open1(t, t.TempDir())
	addTransfer(t, db, "t_1")
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM transfers"); err != nil {
			return err
		}
		if got := transfers(t, db); got != "t_1" {
			t.Errorf("a reader sees %q in the middle of a write", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	migrate := func(migrations ...string) (*DB, error) {
		db := &DB{write: connect(path, 1, "_txlock=immediate"), read: connect(path, 1)}
		t.Cleanup(func() { db.Close() })
		return db, db.prepare(migrations)
	}
	one, two := "CREATE TABLE a (x); INSERT INTO a VALUES (1);", "ALTER TABLE a ADD COLUMN y; INSERT INTO a VALUES (2, 3);"
	if _, err := migrate(one); err != nil {
		t.Fatal(err)
	}
	// The second one fails in the middle. Then it has not happened at all.
	db, err := migrate(one, two+"CREATE TABLE a (again);")
	if err == nil || !strings.Contains(err.Error(), "migration 2") {
		t.Errorf("got %v", err)
	}
	if version := pragma(t, db.write, "user_version"); version != "1" {
		t.Errorf("the version is %s after a failed migration", version)
	}
	for range 2 {
		if db, err = migrate(one, two); err != nil {
			t.Fatal(err)
		}
	}
	var rows int
	if err := db.write.QueryRow("SELECT count(*) FROM a").Scan(&rows); err != nil || rows != 2 {
		t.Errorf("%d rows, want 2: each migration once; %v", rows, err)
	}
}

// Before there were doubts, only the items knew of a move that was given up without knowing its end. After the
// update, nothing that depends on one may count as certain.
func TestDoubtsOfAnOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	db := &DB{write: connect(path, 1, "_txlock=immediate"), read: connect(path, 1)}
	t.Cleanup(func() { db.Close() })
	if err := db.prepare(migrations[:2]); err != nil {
		t.Fatal(err)
	}
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO trash (n, id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at) VALUES
				(1, 'deleted',  1, 't_1', 1, 'c', 'd',   't/d',     'T/D',     'tree', 0),
				(2, 'other',    1, 't_1', 2, 'c', 'e',   't/e',     'T/E',     'tree', 0),
				(3, 'restored', 1, 't_1', 3, 'c', 'f/x', 'new/t/x', 'NEW/T/X', 'file', 0);
			INSERT INTO items (n, transfer, kind, source_connection, source_path, target_path, state, how, trash, seen) VALUES
				(1, 1, 'tree', 'c', 'd',     'd',     'failed',   'trash', 0, '{"tried":"deleted"}'),
				(2, 1, 'tree', 'c', 'e',     'e',     'done',     'trash', 0, NULL),
				(3, 1, 'file', 'c', 'f/x',   'x',     'done',     'trash', 0, NULL),
				(4, 2, 'file', 'c', 'f/t/x', 'f/x (2)', 'failed', 'move',  3, '{"kind":"file","tried":"b","left":true}'),
				(5, 3, 'tree', 'c', 'g',     'h/g',   'failed',   'move',  0, '{"tried":"c"}'),
				(6, 3, 'tree', 'c', 'i',     'h/i',   'failed',   'move',  0, '{"kind":"folder"}'),
				(7, 4, 'tree', 'c', 'j',     'j',     'failed',   'trash', 0, '{"tried":"came back"}'),
				(8, 5, 'tree', 'k', 'l',     'm/l',   'failed',   'move',  0, '{"tried":"d"}'),
				(9, 6, 'file', 'c', 'n',     'n',     'queued',   'copy',  0, NULL)`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.prepare(migrations); err != nil {
		t.Fatal(err)
	}
	var got string
	err = db.write.QueryRow("SELECT group_concat(format('%s %d %s %s:%s>%s %d %d', id, item, step, connection, source, target, ignore_case, last), char(10) ORDER BY item) FROM doubts").Scan(&got)
	want := "deleted 1 trash c:d>t/d 1 3\nb 4 move c:new/t/x>f/x (2) 1 3\nc 5 move c:g>h/g 1 3"
	if err != nil || got != want { // there is no trash at k
		t.Errorf("got\n%s\nwant\n%s\n%v", got, want, err)
	}
}

// The time of a file proves that it is still the one that was deleted. Before the update, only its item had that.
func TestTimesOfAnOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	db := &DB{write: connect(path, 1, "_txlock=immediate"), read: connect(path, 1)}
	t.Cleanup(func() { db.Close() })
	if err := db.prepare(migrations[:2]); err != nil {
		t.Fatal(err)
	}
	_, err := db.write.Exec(`
		INSERT INTO trash (n, id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at) VALUES
			(1, 'file',    1, 't_1', 1, 'c', 'a', 't/a', 'T/A', 'file', 0),
			(2, 'folder',  1, 't_1', 2, 'c', 'b', 't/b', 'T/B', 'tree', 0),
			(3, 'no time', 1, 't_1', 3, 'c', 'c', 't/c', 'T/C', 'file', 0),
			(4, 'removed', 9, 't_9', 9, 'c', 'd', 't/d', 'T/D', 'file', 0),
			(5, 'first',   1, 't_1', 4, 'c', 'e', 't/e', 'T/E', 'file', 0),
			(6, 'again',   1, 't_1', 4, 'c', 'e', 'u/e', 'U/E', 'file', 0);
		INSERT INTO items (n, transfer, kind, source_connection, source_path, target_path, state, how, mtime) VALUES
			(1, 1, 'file', 'c', 'a', 'a', 'done', 'trash', '2026-12-24T10:00:00Z'),
			(2, 1, 'tree', 'c', 'b', 'b', 'done', 'trash', '2026-12-24T11:00:00Z'),
			(3, 1, 'file', 'c', 'c', 'c', 'done', 'trash', NULL),
			(4, 1, 'file', 'c', 'e', 'e', 'done', 'trash', '2026-12-24T12:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.prepare(migrations); err != nil {
		t.Fatal(err)
	}
	var got string
	err = db.write.QueryRow("SELECT group_concat(format('%s %s', id, coalesce(mtime, '-')), ', ' ORDER BY n) FROM trash").Scan(&got)
	if want := "file 2026-12-24T10:00:00Z, folder -, no time -, removed -, first -, again 2026-12-24T12:00:00Z"; err != nil || got != want {
		t.Errorf("got %s, want %s, %v", got, want, err)
	}
}

func TestNewerVersion(t *testing.T) {
	dir := t.TempDir()
	db := open1(t, dir)
	addTransfer(t, db, "t_1")
	if _, err := db.write.Exec("PRAGMA user_version = 1000"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	path := filepath.Join(dir, fileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrNewer) || !strings.Contains(err.Error(), path) {
		t.Errorf("got %v, want ErrNewer with the path", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the file was changed, %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("got %v, want only the database", entries)
	}
}

func TestDamagedFile(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, path string){
		"no database": func(t *testing.T, path string) {
			write(t, path, bytes.Repeat([]byte("not a database "), 1000))
		},
		"a page in the middle": func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for i := 4096; i < 5*4096; i++ {
				data[i] = 0xa5
			}
			write(t, path, data)
		},
		"the end is missing": func(t *testing.T, path string) {
			if err := os.Truncate(path, 3*4096); err != nil {
				t.Fatal(err)
			}
		},
		"empty with a log": func(t *testing.T, path string) {
			write(t, path, nil)
			write(t, path+"-wal", []byte("something"))
		},
		"only a log": func(t *testing.T, path string) {
			if err := os.Rename(path, path+"-wal"); err != nil {
				t.Fatal(err)
			}
		},
		"a state that does not exist": func(t *testing.T, path string) {
			replace(t, path, "skipactive", "skipactiue")
		},
		"found by an earlier run": func(t *testing.T, path string) { write(t, path+mark, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, fileName)
			db := open1(t, dir)
			addTransfer(t, db, "t_1")
			db.Close()
			damage(t, path)
			want := contents(t, path)

			db = open1(t, dir)
			if got := transfers(t, db); got != "" {
				t.Errorf("the new database has %q", got)
			}
			addTransfer(t, db, "t_2")
			warnings := db.Warnings()
			if len(warnings) != 1 || !strings.Contains(warnings[0], path+damaged) || !strings.Contains(warnings[0], "limits for the speed, they are gone") || !strings.Contains(warnings[0], "ends with the next start") {
				t.Fatalf("the warnings are %q", warnings)
			}
			_, rest, _ := strings.Cut(warnings[0], path+damaged)
			kept := path + damaged + rest[:strings.IndexAny(rest, "; ")]
			if got := contents(t, kept); got != want {
				t.Errorf("the damaged files were not kept as they were in %s", kept)
			}
			db.Close()

			// The warning is not lost with the next start, and nothing else happens in it.
			db = open1(t, dir)
			if got := transfers(t, db); got != "t_2" || len(db.Warnings()) != 1 || db.Warnings()[0] != warnings[0] {
				t.Errorf("the next start has %q and the warnings %q", got, db.Warnings())
			}
		})
	}
}

// contents returns a database file and its log.
func contents(t *testing.T, path string) string {
	t.Helper()
	var all []string
	for _, name := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(name)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		all = append(all, string(data))
	}
	return strings.Join(all, "|")
}

// replace changes bytes in a file. The old ones have to be there exactly once.
func replace(t *testing.T, path, old, changed string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(data, []byte(old)); n != 1 || len(old) != len(changed) {
		t.Fatalf("%q is in the file %d times", old, n)
	}
	write(t, path, bytes.Replace(data, []byte(old), []byte(changed), 1))
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTwiceDamagedInOneSecond(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, fileName)
	for range 2 {
		write(t, path, bytes.Repeat([]byte("x"), 5000))
		db, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
	if n := len(open1(t, dir).Warnings()); n != 2 {
		t.Errorf("%d warnings, want one for each damaged file", n)
	}
}

// An error that says nothing about the content must not cost the user the list.
func TestUnreadableIsNotDamaged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, fileName)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(dir); err == nil {
		db.Close()
		t.Error("a folder was opened as a database")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != fileName {
		t.Errorf("got %v, want no change", entries)
	}
}

// The first start can be interrupted at any point.
func TestInterruptedFirstStart(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, fileName), nil)
	if db := open1(t, dir); len(db.Warnings()) != 0 {
		t.Errorf("an empty file gives %q", db.Warnings())
	}

	// A database that has a log but no table yet.
	dir = t.TempDir()
	path := filepath.Join(dir, fileName)
	raw := connect(path, 1)
	if _, err := raw.Exec("PRAGMA application_id = 1"); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) == 0 {
			t.Errorf("%q is empty while a connection is open", fileName+suffix)
		}
		write(t, filepath.Join(other, fileName+suffix), data)
	}
	raw.Close()
	if db := open1(t, other); len(db.Warnings()) != 0 {
		t.Errorf("a first start that was cut short gives %q", db.Warnings())
	}
}

// The counters of a transfer come from triggers, so they have to follow every change.
func TestCounters(t *testing.T) {
	db := open1(t, t.TempDir())
	addTransfer(t, db, "t_1")
	step := func(want string, statement string, args ...any) {
		t.Helper()
		err := db.Write(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec(statement, args...)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		var got string
		err = db.write.QueryRow("SELECT format('%d total, %d done, %d skipped, %d failed, %d of %d bytes', total, done, skipped, failed, bytes_done, bytes_total) FROM transfers").Scan(&got)
		if err != nil || got != want {
			t.Errorf("after %s\ngot  %s\nwant %s, %v", statement, got, want, err)
		}
	}
	insert := `INSERT INTO items (transfer, kind, state, size, source_connection, source_path, target_path) VALUES (1, ?, ?, ?, '', '', '')`
	step("0 total, 0 done, 0 skipped, 0 failed, 0 of 0 bytes", insert, "", "scan", nil)
	step("0 total, 0 done, 0 skipped, 0 failed, 0 of 0 bytes", insert, "folder", "scan", nil)
	step("1 total, 0 done, 0 skipped, 0 failed, 0 of 10 bytes", insert, "file", "queued", 10)
	step("2 total, 0 done, 0 skipped, 0 failed, 0 of 10 bytes", insert, "file", "queued", nil)
	step("3 total, 0 done, 1 skipped, 0 failed, 0 of 10 bytes", insert, "file", "skipped", 5)
	step("4 total, 0 done, 2 skipped, 0 failed, 0 of 10 bytes", insert, "link", "skipped", 5)
	step("4 total, 0 done, 2 skipped, 0 failed, 0 of 10 bytes", "UPDATE items SET state = 'copying' WHERE n = 3")
	step("4 total, 1 done, 2 skipped, 0 failed, 12 of 12 bytes", "UPDATE items SET state = 'done', size = 12 WHERE n = 3")
	step("4 total, 2 done, 2 skipped, 0 failed, 19 of 19 bytes", "UPDATE items SET state = 'done', size = 7 WHERE n = 4")
	step("5 total, 2 done, 2 skipped, 1 failed, 19 of 19 bytes", "UPDATE items SET state = 'failed' WHERE n = 1")
	step("4 total, 2 done, 2 skipped, 0 failed, 19 of 19 bytes", "UPDATE items SET state = 'scan' WHERE n = 1")
	step("5 total, 2 done, 2 skipped, 0 failed, 19 of 22 bytes", "UPDATE items SET state = 'queued', kind = 'file', size = 3 WHERE n = 1")
	step("5 total, 2 done, 2 skipped, 0 failed, 19 of 22 bytes", "UPDATE items SET state = 'done' WHERE n = 2")
}

// count returns the number that a query finds.
func count(t *testing.T, db *DB, query string) (n int) {
	t.Helper()
	if err := db.read.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// addItems adds a transfer with n files.
func addItems(t *testing.T, db *DB, id string, n int) {
	t.Helper()
	addTransfer(t, db, id)
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		for i := range n {
			_, err := tx.Exec(`INSERT INTO items (transfer, kind, state, size, source_connection, source_path, target_path)
				SELECT n, 'file', 'queued', 1, 'local', ?, ? FROM transfers WHERE id = ?`, fmt.Sprint("from/", i), fmt.Sprint("to/", i), id)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An index that does not fit its table would send the queue in circles.
func TestDamagedIndex(t *testing.T) {
	for _, index := range []string{"items_by_transfer", "items_by_state", "items_by_place", "items_to_do", "items_done"} {
		dir := t.TempDir()
		db := open1(t, dir)
		addItems(t, db, "t_1", 50)
		if _, err := db.write.Exec("UPDATE items SET state = 'done' WHERE n = 50"); err != nil { // or items_done is empty
			t.Fatal(err)
		}
		page := count(t, db, "SELECT rootpage FROM sqlite_schema WHERE name = '"+index+"'")
		db.Close()
		path := filepath.Join(dir, fileName)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data[page*4096-3] ^= 1 // in the first entry, which is at the end of the page
		write(t, path, data)
		db = open1(t, dir)
		if got := transfers(t, db); got != "" || len(db.Warnings()) != 1 {
			t.Errorf("%s: the list has %q, the warnings are %q", index, got, db.Warnings())
		}
	}
}

// With one wrong byte anywhere, the engine starts with a list that works: the old one if that
// was possible, otherwise a new one.
func TestOneDamagedByte(t *testing.T) {
	dir := t.TempDir()
	db := open1(t, dir)
	addItems(t, db, "t_1", 100)
	addItems(t, db, "t_2", 100)
	db.Close()
	good, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	kept := 0
	for seed := range uint64(100) {
		random := rand.New(rand.NewPCG(seed, 0))
		data := bytes.Clone(good)
		data[4096+random.IntN(len(data)-4096)] ^= byte(1 + random.IntN(255))
		dir := t.TempDir()
		write(t, filepath.Join(dir, fileName), data)
		db, err := Open(dir)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if len(db.Warnings()) == 0 {
			kept++
			err := db.Write(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.Exec("UPDATE items SET state = 'done'")
				return err
			})
			done := count(t, db, "SELECT count(*) FROM items WHERE state = 'done' AND transfer IN (1, 2)")
			if err != nil || done != 200 {
				t.Errorf("seed %d: the damaged list was kept, but %d files can be done: %v", seed, done, err)
			}
		}
		db.Close()
	}
	if kept < 10 {
		t.Errorf("the list was kept only %d times", kept)
	}
}

// SQLite does not look at the text of a trigger, and with a wrong one no change would ever succeed. What
// somebody else has added does no harm.
func TestDamagedTrigger(t *testing.T) {
	for _, damaged := range []bool{false, true} {
		dir := t.TempDir()
		db := open1(t, dir)
		addItems(t, db, "t_1", 1)
		err := db.Write(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec("CREATE INDEX one_more ON items (size)")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		db.Close()
		path := filepath.Join(dir, fileName)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if damaged {
			// The text of a trigger that a later migration has replaced can still be in the file.
			for at := 0; ; {
				i := bytes.Index(data[at:], []byte("CREATE TRIGGER items_changed"))
				if i < 0 {
					break
				}
				at += i
				at += bytes.Index(data[at:], []byte("UPDATE transfers")) + 12
				data[at] ^= 1
			}
			write(t, path, data)
		}
		db = open1(t, dir)
		if got := len(db.Warnings()) == 1; got != damaged {
			t.Errorf("damaged %v: the warnings are %q", damaged, db.Warnings())
		}
		db.Close()
	}
}

// The check at the start can miss something. Then the next start must not end up in the same
// place again.
func TestDamageFoundLater(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, fileName)
	db := open1(t, dir)
	addItems(t, db, "t_1", 500)
	db.Close()
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	db = open1(t, dir)
	write(t, path, append(bytes.Clone(good[:4096]), bytes.Repeat([]byte{0xa5}, len(good)-4096)...))
	err = db.Read(t.Context(), func(tx *sql.Tx) error {
		var n int
		return tx.QueryRow("SELECT count(*) FROM items NOT INDEXED WHERE size = 1").Scan(&n)
	})
	if !isDamage(err) || !strings.Contains(err.Error(), "next start") {
		t.Errorf("got %v", err)
	}
	db.Close()
	write(t, path, good) // as if the check found nothing
	for range 2 {
		db = open1(t, dir)
		if got := transfers(t, db); got != "" || len(db.Warnings()) != 1 {
			t.Errorf("the list has %q, the warnings are %q", got, db.Warnings())
		}
		db.Close()
	}

	// The mark is about a file that somebody has taken away.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	write(t, path+mark, nil)
	db = open1(t, dir)
	addTransfer(t, db, "t_2")
	db.Close()
	if db = open1(t, dir); transfers(t, db) != "t_2" || len(db.Warnings()) != 1 {
		t.Errorf("the list has %q, the warnings are %q", transfers(t, db), db.Warnings())
	}
	db.Close()

	// The queue finds something that SQLite cannot know.
	db = open1(t, dir)
	db.WriteTogether(func(*sql.Tx) error { return ErrDamaged })
	db.Close()
	if db = open1(t, dir); len(db.Warnings()) != 2 {
		t.Errorf("the warnings are %q", db.Warnings())
	}
}

// Small changes that wait at the same time share a transaction. Each of them still succeeds
// or fails by itself.
func TestWriteTogether(t *testing.T) {
	db := open1(t, t.TempDir())
	failure := errors.New("no")
	transactions := map[*sql.Tx]bool{}
	results := make(chan error)
	const n = 20
	err := db.Write(t.Context(), func(*sql.Tx) error {
		for i := range n {
			go func() {
				err := db.WriteTogether(func(tx *sql.Tx) error {
					transactions[tx] = true
					_, err := tx.Exec(`INSERT INTO transfers (id, connections, target_connection, target_path, on_conflict, state, created_at)
						VALUES (?, '[]', 'c', '', 'skip', 'active', 0)`, fmt.Sprint(i))
					if i%2 == 1 {
						err = failure
					}
					return err
				})
				if i%2 == 1 && errors.Is(err, failure) {
					err = nil
				} else if i%2 == 1 {
					err = fmt.Errorf("the change %d returns %w", i, err)
				}
				results <- err
			}()
		}
		for waiting := 0; waiting < n; time.Sleep(time.Millisecond) {
			db.mu.Lock()
			waiting = len(db.waiting)
			db.mu.Unlock()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for range n {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if len(transactions) != 1 {
		t.Errorf("%d transactions", len(transactions))
	}
	if all, odd := count(t, db, "SELECT count(*) FROM transfers"), count(t, db, "SELECT count(*) FROM transfers WHERE id % 2"); all != n/2 || odd != 0 {
		t.Errorf("%d changes are there, %d of them had failed", all, odd)
	}
}

// If the disk is full, SQLite may undo the whole transaction. Then none of its changes may be
// reported as written.
func TestWriteTogetherOnFullDisk(t *testing.T) {
	db := open1(t, t.TempDir())
	addTransfer(t, db, "t_1")
	limit := count(t, db, "PRAGMA page_count") + 10
	if _, err := db.write.Exec(fmt.Sprintf("PRAGMA max_page_count = %d", limit)); err != nil {
		t.Fatal(err)
	}
	insert := func(path string) func(*sql.Tx) error {
		return func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO items (transfer, kind, state, source_connection, source_path, target_path) VALUES (1, 'file', 'queued', '', ?, '')`, path)
			return err
		}
	}
	changes := []*change{
		{f: insert("one"), done: make(chan struct{})},
		{f: insert(strings.Repeat("x", 1<<20)), done: make(chan struct{})},
		{f: insert("three"), done: make(chan struct{})},
	}
	db.waiting = changes
	db.writeWaiting()
	if changes[1].err == nil {
		t.Error("there is room for the large one")
	}
	written := 0
	for _, c := range changes {
		<-c.done
		if c.err == nil {
			written++
		}
	}
	if n := count(t, db, "SELECT count(*) FROM items"); n != written {
		t.Errorf("%d changes are there, and %d are reported as written", n, written)
	}
	if err := db.WriteTogether(insert("four")); err != nil {
		t.Errorf("afterwards: %v", err)
	}
}

// Whoever cannot write something down wants to say why.
func TestIsFull(t *testing.T) {
	db := open1(t, t.TempDir())
	addTransfer(t, db, "first")
	if err := db.Write(t.Context(), func(tx *sql.Tx) error { _, err := tx.Exec("PRAGMA max_page_count = 1"); return err }); err != nil {
		t.Fatal(err)
	}
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO sources (transfer, list) VALUES (1, ?)", strings.Repeat("x", 1<<20))
		return err
	})
	if !IsFull(err) || !IsFull(fmt.Errorf("wrapped: %w", err)) {
		t.Errorf("a full disk: %v", err)
	}
	for _, err := range []error{nil, errors.New("something else"), ErrDamaged} {
		if IsFull(err) {
			t.Errorf("%v is not about a full disk", err)
		}
	}
	addTransfer(t, db, "second") // which needs no more room
}
