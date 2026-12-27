package state

import (
	"path/filepath"
	"testing"
)

// Unchanged files are in no other number, and replaced ones count when they are done. A database of an older
// version keeps its counters, and they go on from there.
func TestCountersOfReplacedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	migrate := func(migrations ...string) *DB {
		db := &DB{write: connect(path, 1, "_txlock=immediate"), read: connect(path, 1)}
		t.Cleanup(func() { db.Close() })
		if err := db.prepare(migrations); err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := migrate(queueTables, trashTables)
	addItems(t, db, "t_1", 2)
	step := func(want string, statement string, args ...any) {
		t.Helper()
		if _, err := db.write.Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
		var got string
		err := db.write.QueryRow("SELECT format('%d total, %d done, %d replaced, %d unchanged, %d of %d bytes', total, done, replaced, unchanged, bytes_done, bytes_total) FROM transfers").Scan(&got)
		if err != nil || got != want {
			t.Errorf("after %s\ngot  %s\nwant %s, %v", statement, got, want, err)
		}
	}
	db = migrate(migrations...)
	const done = "UPDATE items SET state = 'done' WHERE n = ?"
	step("2 total, 1 done, 0 replaced, 0 unchanged, 1 of 2 bytes", done, 1)
	insert := `INSERT INTO items (transfer, kind, state, size, source_connection, source_path, target_path) VALUES (1, 'file', ?, 10, '', '', '')`
	step("2 total, 1 done, 0 replaced, 1 unchanged, 1 of 2 bytes", insert, "unchanged")
	step("3 total, 1 done, 0 replaced, 1 unchanged, 1 of 12 bytes", insert, "queued")
	step("2 total, 1 done, 0 replaced, 2 unchanged, 1 of 2 bytes", "UPDATE items SET state = 'unchanged' WHERE n = 4")
	step("2 total, 1 done, 0 replaced, 2 unchanged, 1 of 2 bytes", "UPDATE items SET replaced = 1 WHERE n = 2")
	step("2 total, 2 done, 1 replaced, 2 unchanged, 2 of 2 bytes", done, 2)
	step("2 total, 2 done, 2 replaced, 2 unchanged, 2 of 2 bytes", "UPDATE items SET replaced = 1 WHERE n = 1")
	step("2 total, 2 done, 2 replaced, 2 unchanged, 2 of 2 bytes", "DELETE FROM items WHERE state = 'unchanged'")
}
