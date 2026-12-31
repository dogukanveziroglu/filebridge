package jobs

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Of the runs before the last one, only what they have changed or could not change stays. An open run is left alone.
func TestCleanRuns(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("changed", "folder/gone", "folder/more", "waits", "same/deep/x") // nothing differs in the last one, and an open plan has its folders all the same
	b.remember()
	b.edit("a", "changed")
	b.a.drop("folder")
	b.a.drop("waits")
	b.put("a:new/file", "a:fails/x")
	names := func(run int64) (all []string) {
		b.write(func(tx *sql.Tx) (err error) {
			all, err = list(tx, func(row scanner) (s string, err error) { return s, row.Scan(&s) }, `SELECT CASE path WHEN '' THEN '' ELSE path || '/' END || key FROM entries JOIN folders ON folders.n = folder WHERE entries.run = ? ORDER BY 1`, run)
			return err
		})
		return all
	}
	folders := func(run int64) (n int) {
		b.write(func(tx *sql.Tx) error { return tx.QueryRow("SELECT count(*) FROM folders WHERE run = ?", run).Scan(&n) })
		return n
	}
	var runs []int64
	for range 3 {
		b.begins(wire.ByPerson)
		b.settles()
		runs = append(runs, b.run.n)
		b.write(func(tx *sql.Tx) error {
			_, err1 := tx.Exec("UPDATE entries SET state = 'done' WHERE run = ? AND step <> 'none' AND whole = 0 AND key NOT IN ('WAITS')", b.run.n)
			_, err2 := tx.Exec("UPDATE entries SET state = 'failed' WHERE run = ? AND key = 'X'", b.run.n)
			return errors.Join(err1, err2)
		})
	}
	all, before := names(runs[2]), folders(runs[2])
	if err := b.clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	settleWant(t, "the open run", names(runs[2]), all)
	settleWant(t, "its folders", folders(runs[2]), before)
	settleWant(t, "the last one that has ended", names(runs[1]), all)
	settleWant(t, "the one before", names(runs[0]), []string{"CHANGED", "FAILS/X", "FOLDER", "FOLDER/GONE", "FOLDER/MORE"})
	settleWant(t, "its folders", folders(runs[0]), 3)
	for range 2 { // and nothing more later
		if err := b.clean(t.Context()); err != nil || len(names(runs[0])) != 5 {
			t.Errorf("%q are left: %v", names(runs[0]), err)
		}
	}
	b.write(func(tx *sql.Tx) error { // whoever removes a job needs only these two
		_, err1 := tx.Exec("DELETE FROM runs")
		_, err2 := tx.Exec("DELETE FROM jobs")
		return errors.Join(err1, err2)
	})
	if err := b.clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"entries", "folders", "memory"} {
		var n int
		b.write(func(tx *sql.Tx) error { return tx.QueryRow("SELECT count(*) FROM " + table).Scan(&n) })
		settleWant(t, table+" of a job that is gone", n, 0)
	}
}

// The report of an earlier run can still be opened when its other rows have gone: each file under its old name, the rows of a folder that has only other folders,
// and how many files of a system went with one.
func TestCleanKeepsWhatAReportShows(t *testing.T) {
	b := settleNew(t, settleMirror)
	b.put("from/x", "deep/er/gone", "goes/with/x", "stays/x", "stays/sub/y")
	b.remember()
	b.rename("a", "from/x", "to")
	b.a.drop("deep/er/gone")
	b.a.drop("goes")
	b.edit("a", "stays/x")
	b.begins(wire.ByPerson)
	b.settles()
	first := b.run
	b.write(func(tx *sql.Tx) error {
		_, err1 := tx.Exec("UPDATE entries SET state = 'done' WHERE run = ? AND step <> 'none'", first.n)
		// The rows of everything in this folder are those of the folder itself: a system has made the rest.
		_, err2 := tx.Exec("DELETE FROM entries WHERE run = ? AND key = 'X' AND folder = (SELECT n FROM folders WHERE run = ? AND path = 'GOES/WITH')", first.n, first.n)
		_, err3 := tx.Exec("UPDATE folders SET along_b = 3 WHERE run = ? AND path IN ('GOES/WITH', 'STAYS/SUB')", first.n)
		return errors.Join(err1, err2, err3)
	})
	read := func(f Filter) (all []string) {
		t.Helper()
		page, err := b.Entries(t.Context(), first.id, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			all = append(all, strings.TrimSpace(fmt.Sprintf("%s %s %d %s", e.Path, e.Step, e.Along, e.From)))
		}
		return all
	}
	want, inDeep := []string{"goes delete 3", "to move 0 from/x", "deep/er/gone delete 0", "goes/with delete 0", "stays/x copy 0"}, []string{"deep/er/gone delete 0"}
	for _, when := range []string{"as the last run that has ended", "with one after it", "later"} {
		b.begins(wire.ByPerson)
		b.settles()
		for range 2 {
			settleWant(t, when, read(Filter{}), want)
			settleWant(t, when+", in a folder", read(Filter{Folder: "deep"}), inDeep)
			if err := b.clean(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	var folders int
	b.write(func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT count(*) FROM folders WHERE run = ? AND path IN ('STAYS/SUB', 'FROM', 'GOES/WITH', 'DEEP', '')", first.n).Scan(&folders)
	})
	settleWant(t, "the folders", folders, 4)
}

// A timer can begin a job every few minutes, for years. Of the old runs only those stay that somebody or a later plan still asks for, and the list says that
// there were more. A job with few runs has all of them, however old they are.
func TestCleanForgetsRuns(t *testing.T) {
	db := openDB(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := newService(Config{DB: db, Files: newFakeFiles("a", "b"), Now: func() time.Time { return now }})
	defer s.stop()
	ago := func(days int) int64 { return now.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli() }
	var often, rare job
	names := map[string]int64{}
	runs := func(tx *sql.Tx, j job, count int, days int, stage, result, name string) error {
		for i := range count {
			r, err := insertRun(tx, j, wire.ByScript, now)
			if err == nil {
				_, err = tx.Exec("UPDATE runs SET stage = ?, result = ?, started_at = ?, ended_at = iif(? = 'ended', ?, NULL) WHERE n = ?", stage, result, ago(days), stage, ago(days), r.n)
			}
			if err != nil {
				return err
			}
			if i == 0 && name != "" {
				names[name] = r.n
			}
		}
		return nil
	}
	write(t, db, func(tx *sql.Tx) error {
		often, rare = job{name: "Often", asked: settleMirror, createdAt: now}, job{name: "Rare", asked: settleMirror, createdAt: now}
		err := errors.Join(insertJob(tx, &often), insertJob(tx, &rare),
			runs(tx, rare, keptRuns, 90, stageEnded, "done", ""),
			runs(tx, often, 2*forgottenAtOnce+50, 90, stageEnded, "done", "old"),
			runs(tx, often, 1, 90, stageEnded, "done", "with something in the trash"),
			runs(tx, often, 1, 90, stageEnded, "done", "that has given a file another name"),
			runs(tx, often, 1, 90, stageEnded, "done", "the last complete one"),
			runs(tx, often, 1, 90, stageEnded, "stopped", "stopped"),
			runs(tx, often, 1, 90, stageEnded, "cancelled", "cancelled long ago"),
			runs(tx, often, 1, 29, stageEnded, "cancelled", "of this month"),
			runs(tx, often, keptRuns-1, 40, stageEnded, "cancelled", "the oldest of the newest"),
			runs(tx, often, 1, 35, stageWorking, "", "at work"))
		if err != nil {
			return err
		}
		_, err1 := tx.Exec("INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at, run) VALUES ('a', 1, 't_1', 1, 'b', 'a', 'b', 'b', 'file', 0, (SELECT id FROM runs WHERE n = ?))",
			names["with something in the trash"])
		var err2 error
		for _, name := range []string{"old", "that has given a file another name"} {
			f, err := insertFolder(tx, folder{run: names[name], state: folderRead})
			e := entry{run: names[name], folder: f, key: "x", kind: wire.File, group: compare.GroupMoved, step: compare.StepMove, state: entryFailed}
			_, err3 := tx.Exec(strings.TrimSuffix(insertEntry, " RETURNING n"), e.values()...)
			err2 = errors.Join(err2, err, err3)
		}
		return errors.Join(err1, err2)
	})
	if page, err := s.Runs(t.Context(), often.id, ""); err != nil || page.OlderGone {
		t.Errorf("before, the list says %v, %v", page.OlderGone, err)
	}
	for range 2 { // and nothing more later
		if err := s.clean(t.Context()); err != nil {
			t.Fatal(err)
		}
		var left []string
		var count, gone, entries int
		write(t, db, func(tx *sql.Tx) error {
			for name, n := range names {
				if is, err := isThere(tx, "SELECT 1 FROM runs WHERE n = ?", n); err != nil {
					return err
				} else if is {
					left = append(left, name)
				}
			}
			return tx.QueryRow("SELECT (SELECT count(*) FROM runs WHERE job = ?1), (SELECT runs_gone FROM jobs WHERE n = ?1), (SELECT count(*) FROM entries)", often.n).Scan(&count, &gone, &entries)
		})
		slices.Sort(left)
		settleWant(t, "what stays", left, []string{"at work", "of this month", "stopped", "that has given a file another name", "the last complete one", "the oldest of the newest", "with something in the trash"})
		settleWant(t, "how many", []int{count, gone, entries}, []int{keptRuns + 5, 2*forgottenAtOnce + 51, 1})
	}
	for id, want := range map[string]bool{often.id: true, rare.id: false, "": true} {
		if page, err := s.Runs(t.Context(), id, ""); err != nil || page.OlderGone != want {
			t.Errorf("the list of %q says %v, %v", id, page.OlderGone, err)
		}
	}
	if j, err := s.Job(t.Context(), often.id); err != nil || j.LastComplete == nil || j.Needs != needsStopped {
		t.Errorf("the job is %+v, %v", j, err)
	}
}

// A plan waits for a week, and a comparison without a name goes a week after its last run. A job with a name stays.
func TestCleanAfterAWeek(t *testing.T) {
	db := openDB(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := newService(Config{DB: db, Now: func() time.Time { return now }})
	defer s.stop()
	ago := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	jobs := map[string]int64{}
	add := func(what, name, stage string, days int) {
		write(t, db, func(tx *sql.Tx) error {
			j := job{name: name, asked: settleMirror, createdAt: ago(30)}
			if err := insertJob(tx, &j); err != nil {
				return err
			}
			jobs[what] = j.n
			if err := writeLines(tx, j.n, "", map[string]compare.Line{"x": {Kind: wire.File, NameA: []byte("x")}}); err != nil || stage == "" {
				return err
			}
			r, err := insertRun(tx, j, wire.ByPerson, ago(days))
			if err != nil {
				return err
			}
			_, err = tx.Exec("UPDATE runs SET stage = ?, ended_at = CASE ? WHEN 'ended' THEN touched_at END WHERE n = ?", stage, stage, r.n)
			return err
		})
	}
	add("old", "", stageEnded, 8)
	add("never begun", "", "", 0)
	add("young", "", stageEnded, 6)
	add("at work", "", stageWorking, 20)
	add("a plan that waits", "", stageReady, 6)
	add("a plan that has waited", "", stageReady, 8)
	add("named", "Photos", stageReady, 8)
	left := func() (all []string) {
		write(t, db, func(tx *sql.Tx) error {
			for what, n := range jobs {
				var stage sql.NullString
				var lines int
				err := tx.QueryRow("SELECT (SELECT stage FROM runs WHERE job = jobs.n), (SELECT count(*) FROM memory WHERE job = jobs.n) FROM jobs WHERE n = ?", n).Scan(&stage, &lines)
				if err == nil {
					all = append(all, what+": "+stage.String)
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if err == nil && lines != 1 {
					t.Errorf("%s has %d rows in the memory", what, lines)
				}
			}
			return nil
		})
		slices.Sort(all)
		return all
	}
	if err := s.clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	settleWant(t, "what is left", left(), []string{"a plan that has waited: ended", "a plan that waits: ready", "at work: working", "named: ended", "young: ended"})
	now = now.Add(8 * 24 * time.Hour)
	if err := s.clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	settleWant(t, "a week later", left(), []string{"a plan that waits: ended", "at work: working", "named: ended"})
	var n int
	write(t, db, func(tx *sql.Tx) error { return tx.QueryRow("SELECT count(*) FROM memory").Scan(&n) })
	settleWant(t, "the memory", n, 3)
}

// More rows than one transaction takes.
func TestCleanManyRows(t *testing.T) {
	b := settleNew(t, settleMirror)
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO entries (run, folder, key, kind, grp, step, side, choices, choice, state)
			WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM i WHERE n < 25000) SELECT 99, 1, n, 'file', '', 'none', '', '[]', '', 'open' FROM i`)
		return err
	})
	if err := b.clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	var n int
	write(t, b.DB, func(tx *sql.Tx) error { return tx.QueryRow("SELECT count(*) FROM entries").Scan(&n) })
	settleWant(t, "the rows of no run", n, 0)
}
