package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// compared is what reading two files has shown. why is a sentence about a file that could not be read.
type compared struct {
	entry, folder int64
	answer        compare.Answer
	why           string
}

// read compares the content of the files for which somebody has chosen that, up to four at a time, and then calls decideAgain for each and settles
// their folders again. Nothing changes at the sides. What is written down is not read again after a crash. That happens every second, because a
// plan of a million rows takes that long to be counted.
func (s *Service) read(ctx context.Context, run int64) error {
	var p *plan
	var rows []entry
	for after := int64(0); ; {
		err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
			if p == nil {
				if p, err = s.planOf(tx, run); err != nil {
					return err
				}
			}
			rows, err = list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE run = ? AND state = 'open' AND choice = 'read' AND n > ? ORDER BY n LIMIT ?", run, after, atOnce/10)
			return err
		})
		if err != nil || len(rows) == 0 {
			return err
		}
		after = rows[len(rows)-1].n

		var mu sync.Mutex
		var done []compared
		saved := s.Now()
		save := func(isLast bool) error { // with the lock
			if len(done) == 0 || !isLast && s.Now().Sub(saved) < time.Second {
				return nil
			}
			// What has been read counts also if the run has to end now.
			if err := s.DB.Write(context.WithoutCancel(ctx), func(tx *sql.Tx) error { return s.takesContent(tx, run, done) }); err != nil {
				return err
			}
			done, saved = nil, s.Now()
			s.news(run)
			return nil
		}
		err = inParallel(ctx, len(rows), 4, func(ctx context.Context, i int) error {
			one, err := p.readsBoth(ctx, &rows[i])
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			done = append(done, one)
			return save(false)
		})
		if err = errors.Join(err, save(true)); err != nil {
			return err
		}
	}
}

// takesContent writes down what was read, but not for an entry about which somebody has changed their mind.
func (s *Service) takesContent(tx *sql.Tx, run int64, done []compared) error {
	folders := map[int64]bool{}
	var notes []string
	for _, one := range done {
		var choice compare.Choice
		if err := tx.QueryRow("SELECT choice FROM entries WHERE n = ?", one.entry).Scan(&choice); err != nil {
			return err
		}
		if choice != compare.ChoiceRead {
			continue
		}
		if err := s.decideAgain(tx, run, one.entry, one.answer); err != nil {
			return err
		}
		if folders[one.folder] = true; one.why != "" {
			notes = append(notes, one.why)
		}
	}
	if len(notes) > 0 {
		r, err := scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", run))
		if err != nil {
			return err
		}
		const most = 20 // the entries themselves are in the plan as before
		for _, note := range notes {
			if len(r.notes) < most && !slices.Contains(r.notes, note) {
				r.notes = append(r.notes, note)
			}
		}
		if _, err := tx.Exec("UPDATE runs SET notes = ? WHERE n = ?", packList(r.notes), run); err != nil {
			return err
		}
	}
	if len(folders) == 0 {
		return nil
	}
	p, err := s.planOf(tx, run)
	if err != nil {
		return err
	}
	return p.settlesAgain(tx, slices.Collect(maps.Keys(folders)))
}

// readsBoth reads the two files of an entry at the same time. An error is only the end of the run.
func (p *plan) readsBoth(ctx context.Context, e *entry) (compared, error) {
	one := compared{entry: e.n, folder: e.folder}
	if kindOf(&e.a) != wire.File || kindOf(&e.b) != wire.File {
		return one, nil
	}
	var sums [2]string
	var whys [2]string
	err := inParallel(ctx, 2, 2, func(ctx context.Context, i int) error {
		side := []compare.Side{compare.A, compare.B}[i]
		seen := e.on(side).Entry.Entry()
		err := p.asks(ctx, side, func(ctx context.Context) (err error) {
			sums[i], err = p.Files.SHA256(ctx, p.at(side, seen.Path), seen)
			return err
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			text := err.Error()
			if e, ok := errors.AsType[*wire.Error](err); ok {
				text = e.Message
			}
			whys[i] = fmt.Sprintf("The content of “%s” in “%s” could not be compared: %s", p.inSide(side, seen.Path), p.name(p.job, side), text)
		}
		return nil
	})
	switch {
	case err != nil:
		return one, err
	case whys[0]+whys[1] != "":
		one.why = whys[0]
		if one.why == "" {
			one.why = whys[1]
		}
	case sums[0] == "" || sums[1] == "":
	case sums[0] == sums[1]:
		one.answer = compare.Same
	default:
		one.answer = compare.Differs
	}
	return one, nil
}
