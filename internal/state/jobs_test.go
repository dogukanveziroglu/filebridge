package state

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Two runs of one job at the same time would undo what the other one does. And two jobs with one name could not be told apart on the command
// line, but any number of comparisons can be without one.
func TestOneRunForEachJob(t *testing.T) {
	db := open1(t, t.TempDir())
	add := func(statement string, args ...any) error {
		_, err := db.write.Exec(statement, args...)
		return err
	}
	job := func(id, name string) error {
		return add(`INSERT INTO jobs (id, name, name_key, mode, a_connection, a_path, b_connection, b_path, options, created_at)
			VALUES (?, ?, lower(?), 'mirror', 'local', 'a', 'c_1', 'b', '{}', 0)`, id, name, name)
	}
	run := func(id string, job int, stage string) error {
		return add("INSERT INTO runs (id, job, started_by, stage, job_as, touched_at, started_at) VALUES (?, ?, 'person', ?, '{}', 0, 0)", id, job, stage)
	}
	for _, name := range []string{"", "", "Photos"} {
		if err := job("j_"+name+string(rune('0'+count(t, db, "SELECT count(*) FROM jobs"))), name); err != nil {
			t.Fatal(err)
		}
	}
	if err := job("j_other", "photos"); err == nil {
		t.Error("two jobs have the same name")
	}
	for _, r := range []struct {
		id, stage string
		job       int
		isRefused bool
	}{{"r_1", "ended", 1, false}, {"r_2", "looking", 1, false}, {"r_3", "ready", 1, true}, {"r_4", "ready", 2, false}, {"r_5", "ended", 1, false}} {
		if err := run(r.id, r.job, r.stage); (err != nil) != r.isRefused {
			t.Errorf("run %s of job %d: %v", r.id, r.job, err)
		}
	}
	if err := add("UPDATE runs SET stage = 'working' WHERE id = 'r_1'"); err == nil {
		t.Error("a run that has ended goes on beside another one")
	}
}

// A run goes up from a folder to the sides, without a limit. If a damaged row led in a circle, that would end the engine at each start.
func TestFoldersOfARunLeadUp(t *testing.T) {
	db := open1(t, t.TempDir())
	for _, statement := range []string{
		"INSERT INTO folders (run, above, depth, path, state) VALUES (1, 0, 0, '', 'read')",
		"INSERT INTO folders (run, above, depth, path, state) VALUES (1, 1, 1, 'docs', 'read')",
	} {
		if _, err := db.write.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	const circle = "UPDATE folders SET above = 2 WHERE n = 2"
	if _, err := db.write.Exec(circle); err == nil {
		t.Error("a folder is in itself")
	}
	if err := db.check(); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{"PRAGMA ignore_check_constraints = ON", circle, "PRAGMA ignore_check_constraints = OFF"} { // as a disk can do it
		if _, err := db.write.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.check(); !errors.Is(err, ErrDamaged) {
		t.Errorf("the next engine finds nothing wrong: %v", err)
	}
}

// What was there before belongs to no run. An older program says that it cannot open the database any more, and changes nothing in it.
func TestDatabaseFromBeforeTheJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	with := func(migrations []string) (*DB, error) {
		db := &DB{path: path, write: connect(path, 1, "_txlock=immediate"), read: connect(path, 1)}
		err := db.prepare(migrations)
		t.Cleanup(func() { db.Close() })
		return db, err
	}
	before := slices.Index(migrations, jobTables)
	db, err := with(migrations[:before])
	if err != nil {
		t.Fatal(err)
	}
	addTransfer(t, db, "t_1")
	for _, statement := range []string{
		"INSERT INTO items (transfer, kind, state, source_connection, source_path, target_path) VALUES (1, 'file', 'done', 'a', '', '')",
		`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at) VALUES ('a', 1, 't_1', 1, 'c', 'a', 'b', 'b', 'file', 0)`,
	} {
		if _, err := db.write.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if db, err = with(migrations); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT count(*) FROM items JOIN trash ON trash.item = items.n JOIN transfers ON transfers.n = items.transfer WHERE other IS NULL AND entry = 0 AND result IS NULL AND job || run || now_path = '' AND job_age = 0`); n != 1 {
		t.Errorf("%d rows of an older version belong to no run, want 1", n)
	}
	if _, err := db.write.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	now, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	older, err := with(migrations[:before])
	if !errors.Is(err, ErrNewer) {
		t.Errorf("an older program opens it: %v", err)
	}
	older.Close()
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(now, after) {
		t.Errorf("an older program has changed it, %v", err)
	}
}
