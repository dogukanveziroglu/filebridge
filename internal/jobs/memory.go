package jobs

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// mostNoted is how many rows are enough for one transaction of remember. A folder is never in two.
const mostNoted = 10_000

// remember writes the lines of what a run has found and done, and marks its rows as noted, in the transaction that has the lines of their folder. After a
// run that has ended in the middle, it does that for what is done. What a line says is always what both sides have shown, and never a guess: if a
// result does not say how a copy looks at its target, there is no line, and the next look compares the two.
func (s *Service) remember(ctx context.Context, run int64) error {
	return endOf(ctx, s.remembers(ctx, run))
}

func (s *Service) remembers(ctx context.Context, run int64) error {
	n := noting{Service: s, isLeft: map[int64]bool{}, moved: map[int64]bool{}}
	hasBegun := false
	err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		if n.run, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", run)); err != nil {
			return err
		}
		if n.job, err = scanJob(tx.QueryRow("SELECT "+jobColumns+" FROM jobs WHERE n = ?", n.run.job)); err != nil {
			return err
		}
		if err = tx.QueryRow("SELECT EXISTS (SELECT 1 FROM folders WHERE run = ?)", run).Scan(&hasBegun); err != nil {
			return err
		}
		old, err := list(tx, func(row scanner) (n int64, err error) { return n, row.Scan(&n) }, "SELECT other FROM entries WHERE run = ? AND step = 'move' AND state = 'done'", run)
		for _, row := range old {
			n.moved[row] = true
		}
		return err
	})
	if err != nil || !hasBegun {
		return err
	}
	if err := n.accepts(ctx); err != nil {
		return err
	}
	n.other = n.job.otherSides(n.run)
	for last := int64(0); ; {
		folders, err := n.someFolders(ctx, last)
		if err != nil {
			return err
		}
		if len(folders) == 0 {
			break
		}
		if err := s.DB.Write(ctx, func(tx *sql.Tx) error {
			for rows := 0; len(folders) > 0 && rows < mostNoted; folders = folders[1:] {
				noted, err := n.folder(tx, folders[0])
				if err != nil {
					return err
				}
				rows, last = rows+noted, folders[0].n
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return n.tidies(ctx)
}

// noting is one call of remember.
type noting struct {
	*Service
	run   run
	job   job
	other []string // the keys of the places that other_side holds: their lines stay as they are, because their disk can come back
	// isLeft says of a folder whether somebody has left all of it like this, by its number.
	isLeft map[int64]bool
	moved  map[int64]bool // the rows of the old names of what was renamed
}

// someFolders returns the next ones with rows that are not noted yet. What a part still has cannot be noted. A folder comes before those in it.
func (n *noting) someFolders(ctx context.Context, last int64) (folders []folder, err error) {
	err = n.DB.Read(ctx, func(tx *sql.Tx) error {
		folders, err = list(tx, scanFolder, "SELECT "+folderColumns+` FROM folders WHERE run = ? AND n > ?
			AND EXISTS (SELECT 1 FROM entries WHERE folder = folders.n AND noted = 0 AND state <> 'given') ORDER BY n LIMIT ?`, n.run.n, last, mostFolders)
		return err
	})
	return folders, err
}

// accepts is for somebody who has said that another disk is the right one now: the job gets to know it, and the lines of the old one go. If the start of
// the run has done that already, there is nothing left to do.
func (n *noting) accepts(ctx context.Context) error {
	places := n.job.otherSides(n.run)
	isAccepted := slices.ContainsFunc(n.run.brakes, func(b answered) bool { return b.Kind == wire.BrakeOtherSide && b.Answer == "accept" })
	if len(places) == 0 || !isAccepted {
		return nil
	}
	return n.DB.Write(ctx, func(tx *sql.Tx) error {
		for _, place := range places {
			if err := forgetBelow(tx, n.job.n, place, nil); err != nil {
				return err
			}
		}
		n.job.aIs, n.job.bIs = nil, nil
		if _, err := tx.Exec("UPDATE jobs SET a_is = NULL, b_is = NULL WHERE n = ?", n.job.n); err != nil {
			return err
		}
		return n.job.knows(tx, n.run)
	})
}

// knows writes down by what the job knows its sides again, as the run has found them. It comes with the first line.
func (j *job) knows(tx *sql.Tx, r run) error {
	if j.aIs != nil && j.bIs != nil {
		return nil
	}
	_, err := tx.Exec("UPDATE jobs SET a_is = ?, b_is = ? WHERE n = ?", packNull(r.aIs), packNull(r.bIs), j.n)
	if err == nil {
		j.aIs, j.bIs = r.aIs, r.bIs
	}
	return err
}

// folder writes the lines of one folder again, and returns how many rows it has noted.
func (n *noting) folder(tx *sql.Tx, f folder) (noted int, err error) {
	if n.isLeft[f.n], err = n.isLeftFolder(tx, f); err != nil {
		return 0, err
	}
	lines, err := readLines(tx, n.job.n, f.path, n.run.key())
	if err != nil {
		return 0, err
	}
	if lines == nil {
		lines = map[string]compare.Line{}
	}
	hasChanged, hasNew := false, false
	var gone []string // the paths below which nothing is known any more
	err = each(tx, func(e entry) error {
		noted++
		path := joined(f.path, e.key)
		if isAtOrBelow(path, n.other) {
			return nil
		}
		line, does, err := n.says(tx, f, e)
		if err != nil || does == lineStays {
			return err
		}
		old, isKnown := lines[e.key]
		if does == lineIsNew {
			if !isKnown || pack(old) != pack(line) {
				lines[e.key], hasChanged = line, true
			}
			hasNew = true
			if line.Kind == wire.File && line.KindB == "" && (e.isOrWasFolder() || old.Kind == wire.Folder || old.KindB == wire.Folder) {
				gone = append(gone, path)
			}
			return nil
		}
		if isKnown {
			delete(lines, e.key)
			hasChanged = true
		}
		if does == linesGo {
			gone = append(gone, path)
		}
		return nil
	}, "SELECT "+entryColumns+" FROM entries WHERE folder = ? AND noted = 0 AND state <> 'given'", f.n)
	if err == nil && hasChanged {
		err = writeLines(tx, n.job.n, f.path, lines)
	}
	if err == nil && hasNew {
		err = n.job.knows(tx, n.run)
	}
	for _, path := range gone {
		if err == nil {
			err = forgetBelow(tx, n.job.n, path, n.other)
		}
	}
	if err == nil {
		_, err = tx.Exec("UPDATE entries SET noted = 1 WHERE folder = ? AND noted = 0 AND state <> 'given'", f.n)
	}
	return noted, err
}

// isOrWasFolder is also true if only the line is about one.
func (e entry) isOrWasFolder() bool {
	return e.hasFolder() || e.line != nil && (e.line.Kind == wire.Folder || e.line.KindB == wire.Folder)
}

// lineFate is what becomes of a line.
type lineFate int

const (
	lineStays lineFate = iota
	lineIsNew
	lineGoes // only this one
	linesGo  // with everything below
)

// says returns what the memory gets of an entry.
func (n *noting) says(tx *sql.Tx, f folder, e entry) (line compare.Line, does lineFate, err error) {
	isDone, isThere := e.state == entryDone, func(f compare.Found) bool { return f.Entry != nil && f.State != compare.Unsure }
	isAtBoth := isThere(e.a) && isThere(e.b)
	switch {
	case n.moved[e.n]:
		return line, lineGoes, nil // another row has its new name
	case e.step == compare.StepForget:
		if e.a.Entry != nil || e.b.Entry != nil {
			return line, lineGoes, nil // it was about something else with this name, and those below can be new
		}
		return line, linesGo, nil
	case e.step == compare.StepRemember, e.choice == compare.ChoiceSame && n.run.result != wire.ResultCancelled:
		if !isAtBoth || (e.a.Entry.Kind == wire.Folder) != (e.b.Entry.Kind == wire.Folder) || !n.hasLine(e.a.Entry.Kind) {
			return line, lineStays, nil
		}
		return e.lineOf(), lineIsNew, nil
	case isDone && e.step == compare.StepDelete:
		return line, linesGo, nil
	case isDone && e.step == compare.StepMove:
		return n.moves(tx, e)
	case isDone && e.result != nil:
		return n.copies(e)
	case isDone:
		return line, lineStays, nil
	case e.choice == compare.ChoiceLeave && (isAtBoth || isDeletion(e)), n.isLeft[f.n] && isDeletion(e):
		if !isThere(e.a) && !isThere(e.b) || e.a.State == compare.Unsure || e.b.State == compare.Unsure {
			return line, lineStays, nil
		}
		return leftLine(e), lineIsNew, nil
	}
	return line, lineStays, nil // nothing was done, or it has failed, and the next look finds what that has left
}

// isDeletion reports whether a plan would delete the entry. Whoever leaves something else out, such as a new file, does that only for this run.
func isDeletion(e entry) bool {
	return e.group == compare.GroupGone || e.group == compare.GroupOnlyThere
}

// hasLine is false for the folders of a job whose sides are not both able to have empty ones.
func (n *noting) hasLine(kind wire.EntryKind) bool {
	a, b := n.run.numbers.FactsA, n.run.numbers.FactsB
	return kind != wire.Folder || a != nil && b != nil && a.Folders && b.Folders
}

// isLeftFolder reports whether somebody has left a folder with all that is in it, or one around it.
func (n *noting) isLeftFolder(tx *sql.Tx, f folder) (bool, error) {
	if is, isKnown := n.isLeft[f.n]; isKnown || f.above == 0 {
		return is, nil
	}
	_, key := lastOfPath(f.path)
	all, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE folder = ? AND key = ?", f.above, key)
	if err != nil {
		return false, err
	}
	is := slices.ContainsFunc(all, func(e entry) bool {
		isInTheWay := e.a.Entry != nil && e.b.Entry != nil && e.a.Entry.Kind != e.b.Entry.Kind
		return e.choice == compare.ChoiceLeave && e.state != entryDone && (isDeletion(e) || isInTheWay)
	})
	if !is {
		above, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", f.above))
		if err != nil {
			return false, err
		}
		if is, err = n.isLeftFolder(tx, above); err != nil {
			return false, err
		}
	}
	n.isLeft[f.n] = is
	return is, nil
}

// leftLine says what both sides have of something that somebody wants like this.
func leftLine(e entry) compare.Line {
	line := compare.Line{Left: true, OnlyA: e.b.Entry == nil, OnlyB: e.a.Entry == nil}
	if a := e.a.Entry; a != nil {
		line.Kind, line.A = a.Kind, printOfFile(a)
		line.NameA = []byte(lastName(a))
	}
	if b := e.b.Entry; b != nil {
		line.B = printOfFile(b)
		if line.Kind == "" {
			line.Kind = b.Kind
		} else if b.Kind != line.Kind {
			line.KindB = b.Kind
		}
		if name := lastName(b); name != string(line.NameA) {
			line.NameB = []byte(name)
		}
	}
	return line
}

// printOfFile is empty for a folder: only that it is there counts.
func printOfFile(e *compare.Saved) compare.Print {
	if e.Kind != wire.File {
		return compare.Print{}
	}
	return printOf(e)
}

// goesTo returns the side that an entry was copied to.
func (e entry) goesTo() compare.Side {
	switch {
	case e.to != "":
		return e.to
	case e.choice == compare.ChoiceB:
		return compare.A
	}
	return compare.B
}

// copies makes the line of a copy from its result. Both prints are from a receipt, so a list can show the same times less exactly.
func (n *noting) copies(e entry) (line compare.Line, does lineFate, err error) {
	from, source, target := e.a.Entry, e.result.Source, e.result.Target
	to := e.goesTo()
	if to == compare.A {
		from = e.b.Entry
	}
	switch {
	case e.step == compare.StepBoth || from == nil:
		return line, lineGoes, nil
	case from.Kind == wire.Folder && !n.hasLine(wire.Folder):
		return line, lineGoes, nil
	case from.Kind == wire.Folder:
		if source == nil {
			source = from
		}
		if target == nil {
			target = source // only the names count, and it was made with this one
		}
		line.Kind = wire.Folder
	case source == nil || target == nil || source.Size == nil || target.Size == nil:
		return line, lineGoes, nil // the old line is about a file that is not there any more
	default:
		line.Kind = wire.File
		line.A, line.B = printOf(source), printOf(target)
		line.A.Rough, line.B.Rough = true, true
	}
	if to == compare.A {
		source, target, line.A, line.B = target, source, line.B, line.A
	}
	nameLine(&line, string(source.Path), string(target.Path))
	return line, lineIsNew, nil
}

// nameLine writes the last names of two paths into a line, as each side has them.
func nameLine(line *compare.Line, a, b string) {
	_, nameA := lastOfPath(a)
	_, nameB := lastOfPath(b)
	if line.NameA, line.NameB = []byte(nameA), nil; nameB != nameA {
		line.NameB = []byte(nameB)
	}
}

// moves makes the line of a file that has got the name of the other side. The rename can have changed its stamp, so it has none, and the next look writes
// the line again with the one that the list shows.
func (n *noting) moves(tx *sql.Tx, e entry) (line compare.Line, does lineFate, err error) {
	old, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", e.other))
	if err != nil {
		return line, lineStays, err
	}
	from, to := e.a.Entry, old.b.Entry
	if e.goesTo() == compare.A {
		from, to = e.b.Entry, old.a.Entry
	}
	if from == nil || to == nil {
		return line, lineGoes, nil
	}
	line.Kind, line.A, line.B = wire.File, printOf(from), printOf(to)
	line.B.Stamp = ""
	if e.goesTo() == compare.A {
		line.A, line.B = line.B, line.A
	}
	nameLine(&line, string(from.Path), string(from.Path))
	return line, lineIsNew, nil
}

// forgetBelow takes away all lines in a folder and below it. What is at or below one of the other places stays.
func forgetBelow(tx *sql.Tx, job int64, place string, but []string) error {
	query, args := "DELETE FROM memory WHERE job = ?", []any{job}
	if place != "" {
		query, args = query+" AND "+below("folder"), append(args, belowArgs(place)...)
	}
	for _, other := range but {
		query, args = query+" AND NOT "+below("folder"), append(args, belowArgs(other)...)
	}
	_, err := tx.Exec(query, args...)
	return err
}

// tidies takes away what the memory has in folders that are at neither side any more, gone or only absent, also if they have no line of their own. Nobody
// would read these lines until such a folder comes back from a backup. Then its files would count as known at one side and as gone at the other one, and
// would be deleted.
func (n *noting) tidies(ctx context.Context) error {
	const unseen = "SELECT folder FROM memory WHERE job = ? AND NOT EXISTS (SELECT 1 FROM folders WHERE run = ? AND path = memory.folder)"
	var paths []string
	err := n.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		paths, err = list(tx, scanOne[string], unseen, n.job.n, n.run.n)
		return err
	})
	if err != nil || len(paths) == 0 {
		return err
	}
	return n.DB.Write(ctx, func(tx *sql.Tx) error {
		seen, isDone := map[string]*folder{}, map[string]bool{}
		for _, path := range paths {
			if isAtOrBelow(path, n.other) {
				continue
			}
			// The highest folder around it that no look has read is in one that was read.
			above, name := lastOfPath(path)
			for {
				f, err := n.seen(tx, seen, above)
				if err != nil {
					return err
				}
				top := joined(above, name)
				if f == nil && above != "" {
					above, name = lastOfPath(above)
					continue
				}
				if f == nil || isDone[top] {
					break
				}
				isDone[top] = true
				isGone, err := isNowhere(tx, f, name)
				if err == nil && isGone {
					err = forgetBelow(tx, n.job.n, top, n.other)
				}
				if err != nil {
					return err
				}
				break
			}
		}
		return nil
	})
}

// seen returns the row of a folder by its path, or nil.
func (n *noting) seen(tx *sql.Tx, known map[string]*folder, path string) (*folder, error) {
	if f, isKnown := known[path]; isKnown {
		return f, nil
	}
	all, err := list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ? AND path = ?", n.run.n, path)
	if err != nil {
		return nil, err
	}
	known[path] = nil
	if len(all) > 0 {
		known[path] = &all[0]
	}
	return known[path], nil
}

// isNowhere reports whether neither side has a folder with a name in f. Its list has to say so: an incomplete one has a reason in why.
func isNowhere(tx *sql.Tx, f *folder, name string) (bool, error) {
	if f.state != folderRead || f.why != "" {
		return false, nil
	}
	all, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE folder = ? AND key = ?", f.n, name)
	return !slices.ContainsFunc(all, func(e entry) bool {
		return slices.ContainsFunc([]compare.Found{e.a, e.b}, func(f compare.Found) bool {
			return f.Entry != nil && f.Entry.Kind != wire.File || f.Entry == nil && f.State == compare.Unsure
		})
	}), err
}

// forgetLeft takes the lines away that somebody has "left like this", for some paths relative to the sides, or for all of them without any. A path is also
// for everything in it, because whoever has left a folder has left that, too. Case does not matter: to ask about one more file costs only a question.
func (s *Service) forgetLeft(tx *sql.Tx, job int64, paths []string) error {
	key := compare.Key(true)
	all, wanted := len(paths) == 0, map[string]bool{}
	for _, path := range paths {
		path = keyOfPath(key, strings.Trim(path, "/"))
		all = all || path == ""
		wanted[path] = true
	}
	isWanted := func(path string) bool { // or a folder around it is
		for ; !all && path != "" && !wanted[path]; path, _ = lastOfPath(path) {
		}
		return all || path != ""
	}
	isAbove := map[string]bool{} // the folders in which one of them is
	for path := range wanted {
		above, _ := lastOfPath(path)
		isAbove[above] = true
	}
	folders, err := list(tx, scanOne[string], "SELECT folder FROM memory WHERE job = ?", job)
	if err != nil {
		return err
	}
	for _, folder := range folders {
		path := keyOfPath(key, folder)
		if !isWanted(path) && !isAbove[path] {
			continue
		}
		lines, err := readLines(tx, job, folder, func(name string) string { return name })
		if err != nil {
			return err
		}
		before := len(lines)
		for name, line := range lines {
			if line.Left && (isWanted(joined(path, key(name))) || len(line.NameB) > 0 && isWanted(joined(path, key(string(line.NameB))))) {
				delete(lines, name)
			}
		}
		if len(lines) == before {
			continue
		}
		if err := writeLines(tx, job, folder, lines); err != nil {
			return err
		}
	}
	return nil
}
