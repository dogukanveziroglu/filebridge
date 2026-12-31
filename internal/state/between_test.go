package state

import (
	"path/filepath"
	"slices"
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

// A move of an older version that copies says so afterwards, because the ids of its connections do not tell any more. What it still has to
// do is found by the server of its source, which is the connection itself as long as nothing else is said.
func TestMovesApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	db := &DB{write: connect(path, 1, "_txlock=immediate"), read: connect(path, 1)}
	t.Cleanup(func() { db.Close() })
	if err := db.prepare(migrations[:slices.Index(migrations, lensTables)]); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO transfers (id, operation, connections, target_connection, target_path, on_conflict, state, created_at) VALUES (?, ?, ?, 'b', '', 'fail', 'active', 0)`
	for _, args := range [][]any{{"between", "move", `["a","c"]`}, {"within", "move", `["b"]`}, {"copy", "copy", `["a"]`}} {
		if _, err := db.write.Exec(insert, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.write.Exec(`INSERT INTO items (transfer, kind, state, source_connection, source_path, target_path) VALUES (1, 'file', 'queued', 'a', '', '')`); err != nil {
		t.Fatal(err)
	}
	if err := db.prepare(migrations); err != nil {
		t.Fatal(err)
	}
	var apart, server, asked string
	err := db.write.QueryRow(`SELECT (SELECT group_concat(id) FROM transfers WHERE apart = 1), server, (SELECT count(asked) FROM transfers)
		FROM items INDEXED BY items_to_do WHERE transfer = 1 AND state = 'queued' AND source_connection = 'a' AND server = ''`).Scan(&apart, &server, &asked)
	if err != nil || apart != "between" || asked != "0" {
		t.Errorf("apart: %s, asked: %s, %v", apart, asked, err)
	}
}
