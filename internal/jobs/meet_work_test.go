package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// meetWork stands in the place of work.go and checks.go as long as those are empty, so that everything else can be tried together. It is slow, and
// waits by asking again and again. It follows sections 4 and 8 of the design for one direction. When the real work is there, this file goes, and
// meetWorld.opens takes a service as Open makes it.
type meetWork struct {
	*Service
	size  int                      // things in one part
	hears func(part wire.Transfer) // that waits for something
}

// meetSteps are the steps of a plan in their order. What is below a file that makes room for a folder has to wait for that.
var meetSteps = []struct {
	operation wire.Operation
	where     string
	isRoom    bool
}{
	{wire.OperationCopy, "step = 'copy' AND kind = 'folder' AND grp <> 'kind' AND NOT meetWaits", false},
	{wire.OperationMove, "step = 'move'", false},
	{wire.OperationDelete, "step = 'copy' AND (grp = 'kind' OR meetStore) AND b ->> '$.Entry.k' IS NOT NULL AND result IS NULL", true},
	{wire.OperationCopy, "step = 'copy' AND (kind = 'folder' AND grp <> 'kind' OR grp = 'kind' AND result IS NOT NULL AND a ->> '$.Entry.k' = 'folder')", false},
	{wire.OperationCopy, "step = 'copy' AND kind = 'file' AND (grp <> 'kind' AND NOT (meetStore AND b ->> '$.Entry.k' IS NOT NULL) OR result IS NOT NULL)", false},
	{wire.OperationDelete, "step = 'delete' AND whole = 0", false},
}

func (m *meetWork) work(ctx context.Context, run int64) error {
	if err := m.takesAll(ctx, run, false); err != nil {
		return err
	}
	for _, step := range meetSteps {
		for {
			var id string
			var err error
			for {
				if id, err = m.gives(ctx, run, step.operation, step.where, step.isRoom); wire.CodeOf(err) != wire.CodeInUse {
					break
				}
				m.waits(run, m.payloadOf(err))
				if err := meetPause(ctx); err != nil {
					return err
				}
			}
			m.waits(run, nil)
			if err != nil {
				return err
			}
			if id == "" {
				break
			}
			if err := m.takesAll(ctx, run, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func meetPause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Millisecond):
		return nil
	}
}

func (m *meetWork) takeBack(ctx context.Context, run int64) error { return m.takesAll(ctx, run, true) }

// takesAll waits for the end of all parts and takes their results.
func (m *meetWork) takesAll(ctx context.Context, run int64, isCancelled bool) error {
	p, err := m.plan(ctx, run)
	if err != nil {
		return err
	}
	for {
		parts, err := m.Queue.Parts(ctx, p.run.id)
		if err != nil || len(parts) == 0 {
			return err
		}
		for _, part := range parts {
			if isCancelled {
				if part, err = m.Queue.Cancel(ctx, part.ID); err != nil && wire.CodeOf(err) != wire.CodeNotFound {
					return err
				}
			}
			if part.Reason != nil && m.hears != nil {
				m.hears(part)
			}
			if part.State != wire.TransferFinished && part.State != wire.TransferCancelled {
				continue
			}
			err := m.DB.Write(ctx, func(tx *sql.Tx) error { return m.takes(tx, run, part.ID) })
			if m.Queue.Told(part.ID); err != nil && wire.CodeOf(err) != wire.CodeInUse {
				return err
			}
			m.news(run)
		}
		if err := meetPause(ctx); err != nil {
			return err
		}
	}
}

func (m *meetWork) plan(ctx context.Context, run int64) (p *plan, err error) {
	err = m.DB.Read(ctx, func(tx *sql.Tx) (err error) { p, err = m.planOf(tx, run); return err })
	return p, err
}

func (m *meetWork) takes(tx *sql.Tx, run int64, id string) error {
	results, err := m.Queue.TakePart(tx, id)
	if err != nil {
		return err
	}
	var done, failed int
	for _, r := range results {
		e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", r.Key))
		if err != nil {
			return err
		}
		state := entryDone
		switch isRoom := e.step == compare.StepCopy && e.result == nil && r.Source == nil && r.Trash != "" && e.b.Entry != nil; {
		case r.State == wire.ItemCancelled && r.Trash == "": // it can have made room and not have come any further
			if _, err := tx.Exec("UPDATE entries SET state = 'open', transfer = '' WHERE n = ?", r.Key); err != nil {
				return err
			}
			continue
		case r.State == wire.ItemFailed:
			state = entryFailed
			failed++
		case isRoom:
			state = entryOpen
		default:
			done++
		}
		if e.result != nil {
			r.Trash = cmp.Or(r.Trash, e.result.Trash)
		}
		if _, err := tx.Exec("UPDATE entries SET state = ?, result = ?, transfer = '' WHERE n = ?", state, pack(r), r.Key); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE trash SET run = (SELECT id FROM runs WHERE n = ?1), job = (SELECT id FROM jobs WHERE n = (SELECT job FROM runs WHERE n = ?1)) WHERE id = ?2", run, r.Trash); err != nil {
			return err
		}
		if state != entryFailed {
			if _, err := tx.Exec("UPDATE entries SET state = 'done' WHERE run = ? AND whole = ? AND step = 'delete' AND state = 'open'", run, r.Key); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec("UPDATE runs SET numbers = json_set(numbers, '$.steps.done', numbers ->> '$.steps.done' + ?, '$.steps.failed', numbers ->> '$.steps.failed' + ?) WHERE n = ?", done, failed, run)
	return err
}

// gives makes one part of what a step has left, and returns "" if there is nothing.
func (m *meetWork) gives(ctx context.Context, run int64, operation wire.Operation, where string, isRoom bool) (id string, err error) {
	p, err := m.plan(ctx, run)
	if err != nil {
		return "", err
	}
	mount, err := m.Files.Folder(ctx, p.job.b)
	if err != nil {
		return "", err
	}
	where = strings.ReplaceAll(where, "meetWaits", "EXISTS (SELECT 1 FROM entries k JOIN folders kf ON kf.n = k.folder JOIN folders mine ON mine.n = entries.folder WHERE k.run = entries.run AND k.grp = 'kind' AND k.step = 'copy' AND k.state <> 'done' AND mine.path || '/' LIKE CASE kf.path WHEN '' THEN '' ELSE kf.path || '/' END || k.key || '/%')")
	isStore := !p.facts(compare.B).Folders // nothing can be replaced there with a rename
	where = strings.ReplaceAll(where, "meetStore", map[bool]string{true: "TRUE", false: "FALSE"}[isStore])
	var held []wire.Brake
	for _, b := range p.run.brakes {
		if b.Answer != answerAccept {
			held = append(held, b.Brake)
		}
	}
	waits, more := holdBack(run, held)
	where += " AND NOT " + waits
	args := append([]any{run}, more...)
	err = m.DB.Write(ctx, func(tx *sql.Tx) error {
		id = ""
		rows, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE run = ? AND state = 'open' AND "+where+" ORDER BY (SELECT depth FROM folders WHERE n = folder), n", args...)
		if err != nil {
			return err
		}
		part := queue.Part{Run: p.run.id, Operation: operation, Target: p.job.b, Other: p.job.a, Mount: mount}
		for i := range rows {
			if operation == wire.OperationDelete && !isRoom {
				if waits, err := meetWaitsFor(tx, &rows[i]); err != nil || waits {
					if err != nil {
						return err
					}
					continue
				}
			}
			if len(part.Things) == m.size {
				break
			}
			thing, err := m.thing(tx, p, operation, &rows[i], isRoom)
			if err != nil {
				return err
			}
			part.Things = append(part.Things, thing)
		}
		if len(part.Things) == 0 {
			return nil
		}
		if id, err = m.Queue.AddPart(tx, part); err != nil {
			return err
		}
		for _, thing := range part.Things {
			if _, err := tx.Exec("UPDATE entries SET state = 'given', transfer = ? WHERE n = ?", id, thing.Key); err != nil {
				return err
			}
		}
		return nil
	})
	if id != "" {
		m.Queue.Told(id)
	}
	return id, err
}

// meetWaitsFor reports whether a new file with the same trace has not come to this side: then the old one is perhaps its last copy.
func meetWaitsFor(tx *sql.Tx, e *entry) (bool, error) {
	if e.trace == "" || e.kind != wire.File {
		return false, nil
	}
	return isThere(tx, "SELECT 1 FROM entries WHERE run = ? AND trace = ? AND n <> ? AND step IN ('copy', 'move') AND state <> 'done'", e.run, []byte(e.trace), e.n)
}

func (m *meetWork) thing(tx *sql.Tx, p *plan, operation wire.Operation, e *entry, isRoom bool) (queue.Thing, error) {
	thing := queue.Thing{Key: e.n}
	at := func(side compare.Side, s *compare.Saved) wire.Location { return p.at(side, string(s.Path)) }
	if operation == wire.OperationDelete {
		thing.Kind, thing.Source, thing.Seen = e.b.Entry.Kind, at(compare.B, e.b.Entry), e.b.Entry.Entry()
		return thing, nil
	}
	folder, err := p.wouldBe(tx, e.folder, compare.B)
	if err != nil {
		return thing, err
	}
	thing.Path = joined(folder, lastName(e.a.Entry))
	if operation == wire.OperationMove {
		old, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", e.other))
		if err != nil {
			return thing, err
		}
		thing.Kind, thing.Source, thing.Seen = wire.File, at(compare.B, old.b.Entry), old.b.Entry.Entry()
		return thing, nil
	}
	thing.Kind, thing.Source, thing.Seen = e.a.Entry.Kind, at(compare.A, e.a.Entry), e.a.Entry.Entry()
	if e.b.Entry != nil && e.group != compare.GroupKind && e.result != nil {
		thing.Path = string(e.b.Entry.Path) // its old version is in the trash
	} else if e.b.Entry != nil && e.group != compare.GroupKind {
		thing.Path, thing.Old = string(e.b.Entry.Path), new(e.b.Entry.Entry())
	}
	return thing, nil
}

func meetChanged(format string, args ...any) error {
	return wire.Errorf(wire.CodeChanged, format, args...)
}

// Before implements queue.Checks.
func (m *meetWork) Before(ctx context.Context, key int64) error {
	p, e, err := m.row(ctx, key)
	if err != nil {
		return err
	}
	for _, side := range lookSides {
		at := p.job.side(side)
		if _, err := m.Files.Folder(ctx, at); err != nil {
			return err
		}
		now, err := m.identityOf(ctx, at)
		if err != nil {
			return err
		}
		if was := map[compare.Side]*identity{compare.A: p.run.aIs, compare.B: p.run.bIs}[side]; len(was.others(now)) > 0 {
			return wire.Errorf(wire.CodePathNotFound, "%q is on another disk", at.Path)
		}
	}
	missing := func(path string) error {
		// Somebody can have made it again in the other form of Unicode, and for most servers that is another name.
		for _, path := range slices.Compact([]string{path, norm.NFC.String(path), norm.NFD.String(path)}) {
			switch _, err := m.Files.Detail(ctx, p.at(compare.A, path)); {
			case wire.CodeOf(err) == wire.CodePathNotFound:
				continue
			case errors.Is(err, errors.ErrUnsupported):
				return meetChanged("nobody can say whether %q is there", path)
			case err != nil:
				return err
			}
			return meetChanged("%q is there again", path)
		}
		return nil
	}
	if e.step == compare.StepMove {
		old, err := m.sourceOf(ctx, p, e.other)
		if err != nil {
			return err
		}
		if err := missing(old); err != nil {
			return err
		}
		now, err := m.Files.Detail(ctx, p.at(compare.A, string(e.a.Entry.Path)))
		if err == nil && !meetIsSeen(e.a.Entry, now) {
			err = meetChanged("%q was changed", now.Path)
		} else if wire.CodeOf(err) == wire.CodePathNotFound {
			err = meetChanged("%q is not there any more", string(e.a.Entry.Path))
		}
		return err
	}
	if e.step != compare.StepCopy {
		path, err := m.sourceOf(ctx, p, e.n)
		if err != nil {
			return err
		}
		if err := missing(path); err != nil {
			return err
		}
	}
	if kindOf(&e.b) != wire.Folder {
		return nil
	}
	on, err := m.Files.BuiltOn(p.at(compare.B, string(e.b.Entry.Path)))
	if err != nil || len(on) > 0 {
		return cmp.Or(err, error(wire.Errorf(wire.CodeInUse, "a connection is built on %q", e.b.Entry.Path)))
	}
	return m.isAsPlanned(ctx, p, e, string(e.b.Entry.Path))
}

// meetIsSeen reports whether a file is as the plan has it.
func meetIsSeen(seen *compare.Saved, now wire.Entry) bool {
	return now.Kind == seen.Kind && compare.Again(printOf(seen), printOf(compare.Save(now)), 0) == compare.Same
}

// sourceOf returns where A has or had an entry.
func (m *meetWork) sourceOf(ctx context.Context, p *plan, n int64) (path string, err error) {
	err = m.DB.Read(ctx, func(tx *sql.Tx) error {
		e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", n))
		if err != nil {
			return err
		}
		folder, err := p.wouldBe(tx, e.folder, compare.A)
		name := ""
		if e.b.Entry != nil {
			name = lastName(e.b.Entry)
		}
		if e.line != nil && len(e.line.NameA) > 0 {
			name = string(e.line.NameA)
		}
		path = joined(folder, name)
		return err
	})
	return path, err
}

func (m *meetWork) row(ctx context.Context, key int64) (p *plan, e entry, err error) {
	err = m.DB.Read(ctx, func(tx *sql.Tx) error {
		if e, err = scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", key)); err == nil {
			p, err = m.planOf(tx, e.run)
		}
		return err
	})
	return p, e, err
}

// isAsPlanned reads all of a folder that goes, at its place or in the trash, and compares it with the plan.
func (m *meetWork) isAsPlanned(ctx context.Context, p *plan, e entry, place string) error {
	leavesOut, err := compare.Patterns(p.run.jobAs.LeaveOut, p.run.jobAs.WithSystemFiles)
	if err != nil {
		return err
	}
	root, planned := string(e.b.Entry.Path), map[string]*compare.Saved{}
	err = m.DB.Read(ctx, func(tx *sql.Tx) error {
		return each(tx, func(e entry) error {
			if e.b.Entry != nil {
				planned[string(e.b.Entry.Path)] = e.b.Entry
			}
			return nil
		}, "SELECT "+entryColumns+" FROM entries WHERE run = ? AND whole = ? AND step = 'delete'", e.run, e.n)
	})
	if err != nil {
		return err
	}
	for folders := []string{place}; len(folders) > 0; folders = folders[1:] {
		l, err := m.Files.List(ctx, p.at(compare.B, folders[0]))
		if code := wire.CodeOf(err); code == wire.CodePathNotFound || code == wire.CodeNotAFolder { // the part would wait for a root that is there
			return meetChanged("%q is not there any more", folders[0])
		}
		if err != nil {
			return err
		}
		if l.Lost != "" || len(l.Dead) > 0 {
			return meetChanged("not all of %q can be seen", folders[0])
		}
		for _, now := range l.Entries {
			was := root + strings.TrimPrefix(now.Path, place)
			switch seen := planned[was]; {
			case seen != nil && now.Kind == wire.Folder && seen.Kind == wire.Folder:
				folders = append(folders, now.Path)
			case seen != nil && meetIsSeen(seen, now):
			case leavesOut(p.inSide(compare.B, was), now.Kind == wire.Folder) != compare.GoesAlong:
				return meetChanged("%q is not in the plan, or is another one now", now.Path)
			}
		}
	}
	return nil
}

// After implements queue.Checks.
func (m *meetWork) After(ctx context.Context, key int64, place wire.Location) error {
	p, e, err := m.row(ctx, key)
	if err != nil {
		return err
	}
	if _, err := m.Files.Folder(ctx, p.job.a); err != nil {
		return meetChanged("the other side is gone since: %s", err)
	}
	return m.isAsPlanned(ctx, p, e, place.Path)
}

// meetQueue gives the queue the checks of the test.
type meetQueue struct {
	*queue.Service
	checks *meetWork
}

func (q *meetQueue) Use(c queue.Checks) {
	if c != nil {
		c = q.checks
	}
	q.Service.Use(c)
}

// meetIsTrash reports whether a path leads through a trash of ours.
func meetIsTrash(path string) bool {
	return slices.ContainsFunc(strings.Split(path, "/"), names.IsTrash)
}
