package jobs

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// keptFor is how long a plan waits for a person, and how long a comparison without a name stays after its last run.
	keptFor = 7 * 24 * time.Hour
	// cleanedAtOnce is how many rows go in one transaction.
	cleanedAtOnce = 10_000
	// mostReported is how many rows of the runs before the last one a job keeps.
	mostReported = 100_000
	// Of each job, the newest keptRuns stay, and every run stays for keptRunsFor. See forgetsRuns for the others that do. Up to forgottenAtOnce go in one
	// transaction.
	keptRuns, keptRunsFor, forgottenAtOnce = 500, 30 * 24 * time.Hour, 200
)

// clean takes away what nobody needs any more: comparisons without a name 7 days after their last run, plans that waited too long, runs of which
// nobody asks any more, and the rows of old ones, up to 10,000 in each transaction. What has no job or no run any more goes too, so it is enough to delete these rows to remove a job.
func (s *Service) clean(ctx context.Context) error {
	return errors.Join(s.endsPlans(ctx), s.forgetsComparisons(ctx), s.forgetsRuns(ctx), s.cleansRuns(ctx), s.cleansMemory(ctx))
}

// endsPlans ends the plans that nobody has looked at for a week. Nothing works at such a run, so its stage can change here.
func (s *Service) endsPlans(ctx context.Context) error {
	now := s.Now()
	var ended []int64
	err := s.DB.Write(ctx, func(tx *sql.Tx) (err error) {
		ended, err = list(tx, scanOne[int64], "UPDATE runs SET stage = ?, result = ?, reason = NULL, waits_since = NULL, paused = 0, ended_at = ? WHERE stage = ? AND touched_at < ? RETURNING n",
			stageEnded, wire.ResultCancelled, now.UnixMilli(), stageReady, now.Add(-keptFor).UnixMilli())
		return err
	})
	for _, run := range ended {
		s.news(run)
	}
	return err
}

func (s *Service) forgetsComparisons(ctx context.Context) error {
	return s.DB.Write(ctx, func(tx *sql.Tx) error {
		old, err := list(tx, scanOne[int64], `SELECT n FROM jobs WHERE name = '' AND created_at < ?1 AND NOT EXISTS (SELECT 1 FROM runs WHERE job = jobs.n AND (stage <> 'ended' OR coalesce(ended_at, started_at) >= ?1))`,
			s.Now().Add(-keptFor).UnixMilli())
		for _, n := range old {
			_, err1 := tx.Exec("DELETE FROM runs WHERE job = ?", n)
			_, err2 := tx.Exec("DELETE FROM jobs WHERE n = ?", n)
			err = errors.Join(err, err1, err2)
		}
		return err
	})
}

// forgetsRuns takes away old runs: a job that a timer begins every five minutes has a hundred thousand of them in a year. Beside the newest ones and those of the
// last days stay
//   - each one of which something is still in a trash, because "Put back what it has deleted" goes by the run,
//   - the last complete one and the last one that nobody has cancelled, because the job says what became of them,
//   - the last one that has given a file another name, or was refused that, because the next plan goes by it, see findsPairs.
//
// A held brake and the memory are rows of their own, and need no run. The rows of a run that goes here go with cleansRuns, which finds no run for them.
func (s *Service) forgetsRuns(ctx context.Context) error {
	var many []int64
	err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		many, err = list(tx, scanOne[int64], "SELECT job FROM runs WHERE job IN (SELECT n FROM jobs) GROUP BY job HAVING count(*) > ?", keptRuns)
		return err
	})
	for _, job := range many {
		if err != nil {
			return err
		}
		var needed []int64
		err = s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
			needed, err = list(tx, scanOne[int64], `SELECT n FROM (
				SELECT max(n) AS n FROM runs WHERE job = ?1 AND stage = 'ended' AND result IN ('done', 'needs_you')
				UNION SELECT max(n) FROM runs WHERE job = ?1 AND stage = 'ended' AND result <> 'cancelled'
				UNION SELECT max(run) FROM entries WHERE run IN (SELECT n FROM runs WHERE job = ?1) AND grp = 'moved' AND step = 'move' AND state IN ('done', 'failed')
			) WHERE n IS NOT NULL`, job)
			return err
		})
		var id string
		last := int64(0)
		for isDone := false; !isDone && err == nil; {
			err = s.DB.Write(ctx, func(tx *sql.Tx) error {
				gone, err := list(tx, scanOne[int64], `DELETE FROM runs WHERE n IN (SELECT n FROM runs WHERE job = ?1 AND n > ?6 AND stage = 'ended'
						AND n < (SELECT n FROM runs WHERE job = ?1 ORDER BY n DESC LIMIT 1 OFFSET ?2) AND coalesce(ended_at, started_at) < ?3
						AND NOT EXISTS (SELECT 1 FROM trash WHERE run = runs.id AND run <> '') AND n NOT IN (SELECT value FROM json_each(?4)) ORDER BY n LIMIT ?5) RETURNING n`,
					job, keptRuns-1, s.Now().Add(-keptRunsFor).UnixMilli(), packList(needed), forgottenAtOnce, last)
				if isDone = len(gone) < forgottenAtOnce; err != nil || len(gone) == 0 {
					return err
				}
				last = slices.Max(gone)
				return tx.QueryRow("UPDATE jobs SET runs_gone = runs_gone + ? WHERE n = ? RETURNING id", len(gone), job).Scan(&id)
			})
		}
		s.newsOfJob(id)
	}
	return err
}

// cleansRuns goes through all runs that still have rows. The last one that has ended keeps them all: they are its report. Of those before it, only
// what they have changed or could not change stays.
func (s *Service) cleansRuns(ctx context.Context) error {
	// The old name of what was renamed has a row of its own, and the report shows it.
	const isReported = `(state = 'failed' OR (step IN ('delete', 'move', 'both') OR step = 'copy' AND grp NOT IN ('new', 'returns')) AND (state = 'done' OR EXISTS (SELECT 1 FROM entries w WHERE w.n = entries.whole AND w.state = 'done'))
		OR step = 'none' AND trace IS NOT NULL AND EXISTS (SELECT 1 FROM entries m WHERE m.run = entries.run AND m.trace = entries.trace AND m.other = entries.n AND m.state IN ('done', 'failed')))`
	// A report needs the folders with rows, those around them, or nobody finds these rows by such a folder, and those that count the files of a system
	// which went along with them.
	const isNeeded = `(WITH RECURSIVE needed(n) AS (SELECT n FROM folders WHERE run = ?1 AND (EXISTS (SELECT 1 FROM entries WHERE folder = folders.n)
			OR along_a + along_b > 0 AND EXISTS (SELECT 1 FROM folders f JOIN entries e ON e.folder = f.n AND e.key = substr(folders.path, CASE f.path WHEN '' THEN 1 ELSE length(f.path) + 2 END) WHERE f.n = folders.above))
		UNION SELECT above FROM folders JOIN needed USING (n) WHERE above <> 0) SELECT n FROM needed)`
	kept := map[int64]int64{} // by job
	for _, table := range []string{"entries", "folders"} {
		for before := int64(1) << 62; ; { // the newest first, because the oldest rows go if there are too many
			var n sql.NullInt64
			var job int64
			var stage string
			isThere, isLast := true, false
			err := s.DB.Read(ctx, func(tx *sql.Tx) error {
				if err := tx.QueryRow("SELECT max(run) FROM "+table+" WHERE run < ?", before).Scan(&n); err != nil || !n.Valid {
					return err
				}
				err := tx.QueryRow("SELECT job, stage, NOT EXISTS (SELECT 1 FROM runs newer WHERE newer.job = runs.job AND newer.n > runs.n AND newer.stage = 'ended') FROM runs WHERE n = ?", n.Int64).Scan(&job, &stage, &isLast)
				if errors.Is(err, sql.ErrNoRows) {
					isThere, err = false, nil
				}
				return err
			})
			if err != nil {
				return err
			}
			if !n.Valid {
				break
			}
			before = n.Int64
			if isThere && stage != stageEnded {
				continue
			}
			goes := "run = ?1"
			switch {
			case isThere && table == "folders":
				goes += " AND n NOT IN " + isNeeded
			case isThere && isLast:
				continue
			case isThere:
				var stays int64
				err := s.DB.Read(ctx, func(tx *sql.Tx) error {
					return tx.QueryRow("SELECT count(*) FROM entries WHERE run = ? AND "+isReported, before).Scan(&stays)
				})
				if err != nil {
					return err
				}
				if kept[job]+stays <= mostReported {
					kept[job] += stays
					// What a folder has taken along is only known by the row of that folder, which stays as well.
					goes += " AND NOT " + isReported
				}
			}
			if err := s.deletes(ctx, "DELETE FROM "+table+" WHERE n IN (SELECT n FROM "+table+" WHERE "+goes+" LIMIT ?2)", before); err != nil {
				return err
			}
		}
	}
	return nil
}

// cleansMemory takes the memory of jobs away that are gone.
func (s *Service) cleansMemory(ctx context.Context) error {
	for after := int64(-1); ; {
		var job sql.NullInt64
		var isThere bool
		err := s.DB.Read(ctx, func(tx *sql.Tx) error {
			err := tx.QueryRow("SELECT min(job) FROM memory WHERE job > ?", after).Scan(&job)
			if err != nil || !job.Valid {
				return err
			}
			return tx.QueryRow("SELECT EXISTS (SELECT 1 FROM jobs WHERE n = ?)", job.Int64).Scan(&isThere)
		})
		if err != nil || !job.Valid {
			return err
		}
		if after = job.Int64; isThere {
			continue
		}
		if err := s.deletes(ctx, "DELETE FROM memory WHERE job = ?1 AND folder IN (SELECT folder FROM memory WHERE job = ?1 LIMIT ?2)", after); err != nil {
			return err
		}
	}
}

// deletes runs a statement until it finds nothing any more.
func (s *Service) deletes(ctx context.Context, statement string, of int64) error {
	for {
		var n int64
		err := s.DB.Write(ctx, func(tx *sql.Tx) error {
			result, err := tx.Exec(statement, of, cleanedAtOnce)
			if err == nil {
				n, err = result.RowsAffected()
			}
			return err
		})
		if err != nil || n < cleanedAtOnce {
			return err
		}
	}
}
