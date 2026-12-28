package state

import (
	"path/filepath"
	"testing"
)

// The original of a move to another connection has a row of its own, which is in no number of the transfer. A database of
// an older version keeps its counters.
func TestOriginalsAreNotCounted(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	migrate := func(migrations ...string) *DB {
		db := &DB{write: connect(path, 1, "_txlock=immediate"), read: connect(path, 1)}
		t.Cleanup(func() { db.Close() })
		if err := db.prepare(migrations); err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := migrate(migrations[:4]...)
	addItems(t, db, "t_1", 2)
	step := func(want string, statement string, args ...any) {
		t.Helper()
		if _, err := db.write.Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
		var got string
		err := db.write.QueryRow("SELECT format('%d total, %d done, %d skipped, %d failed, %d of %d bytes', total, done, skipped, failed, bytes_done, bytes_total) FROM transfers").Scan(&got)
		if err != nil || got != want {
			t.Errorf("after %s\ngot  %s\nwant %s, %v", statement, got, want, err)
		}
	}
	step("2 total, 1 done, 0 skipped, 0 failed, 1 of 2 bytes", "UPDATE items SET state = 'done' WHERE n = 1")
	db = migrate(migrations...)
	step("2 total, 2 done, 0 skipped, 0 failed, 2 of 2 bytes", "UPDATE items SET state = 'done' WHERE n = 2")
	step("2 total, 2 done, 0 skipped, 0 failed, 2 of 2 bytes",
		`INSERT INTO items (transfer, parent, place, kind, state, how, size, source_connection, source_path, target_path) VALUES (1, 1, -1, 'file', 'waits', 'trash', 1, '', '', '')`)
	for _, state := range []string{"queued", "copying", "failed", "queued", "done"} {
		step("2 total, 2 done, 0 skipped, 0 failed, 2 of 2 bytes", "UPDATE items SET state = ?, size = 100 WHERE place = -1", state)
	}
	step("2 total, 1 done, 0 skipped, 1 failed, 1 of 2 bytes", "UPDATE items SET state = 'failed' WHERE n = 2") // the copy has gone since
	var movedTo, seal any
	if _, err := db.write.Exec(`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at) VALUES ('a', 1, 't_1', 1, 'c', 'a', 'b', 'b', 'file', 0)`); err != nil {
		t.Fatal(err)
	}
	if err := db.write.QueryRow("SELECT moved_to, seal FROM trash").Scan(&movedTo, &seal); err != nil || movedTo != nil || seal != nil {
		t.Errorf("a new entry has %v, %v, %v", movedTo, seal, err)
	}
}
