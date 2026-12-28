package state

import (
	"fmt"
	"path/filepath"
	"testing"
)

// What is known of each object goes with the row that it belongs to. With versions that is the entry in the trash, because
// the way back needs it. What an older version has written has no way.
func TestObjectsGoWithTheirOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	migrate := func(migrations ...string) *DB {
		db := &DB{write: connect(path, 1, "_txlock=immediate"), read: connect(path, 1)}
		t.Cleanup(func() { db.Close() })
		if err := db.prepare(migrations); err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := migrate(migrations[:5]...)
	run := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.write.Exec(statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const (
		upload = `INSERT INTO uploads (id, transfer, item, source_connection, source_path, target_connection, target_path, target_key%s) VALUES (?1, 1, 1, 'c', ?1, 'c', ?1, ?1%s)`
		entry  = `INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at%s) VALUES (?1, 1, 't_1', 1, 'c', ?1, ?1, ?1, 'file', 0%s)`
	)
	insert := func(table, id, way string) {
		t.Helper()
		if way == "" {
			run(fmt.Sprintf(table, "", ""), id)
		} else {
			run(fmt.Sprintf(table, ", way", ", '"+way+"'"), id)
		}
	}
	insert(upload, "old", "")
	insert(entry, "old", "")
	db = migrate(migrations...)
	if n := count(t, db, `SELECT count(*) FROM uploads JOIN trash USING (id) WHERE uploads.way || uploads.phase || uploads.kind || trash.way = ''
		AND uploads.objects IS NULL AND trash.objects IS NULL AND until IS NULL AND earlier + earlier_bytes = 0`); n != 1 {
		t.Errorf("%d rows of an older version have no way, want 1", n)
	}

	insert(upload, "renamed", "copy")
	for _, way := range []string{"copy", "versions"} { // a deletion has both rows, with the same id
		insert(upload, way, way)
		insert(entry, way, way)
	}
	for _, owner := range []string{"renamed", "copy", "versions"} {
		run("INSERT INTO objects (owner, part, list) VALUES (?1, 0, x'00'), (?1, 1, x'00')", owner)
	}
	left := func(want int, statement string) {
		t.Helper()
		run(statement)
		if n := count(t, db, "SELECT count(*) FROM objects"); n != want {
			t.Errorf("after %s: %d parts are left, want %d", statement, n, want)
		}
	}
	left(4, "DELETE FROM uploads WHERE id = 'renamed'")
	left(4, "DELETE FROM trash WHERE id = 'copy'")
	left(2, "DELETE FROM uploads WHERE id = 'copy'")
	left(2, "DELETE FROM uploads WHERE id = 'versions'")
	left(0, "DELETE FROM trash WHERE id = 'versions'")
}
