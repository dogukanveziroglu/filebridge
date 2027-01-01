package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file and those that begin with settle_ make a plan of the rows that a look has written. What a row says then:
//
//   - grp, side and choices are what the rules say about the entry, whatever somebody has chosen. side is the one that would change.
//   - choice is what counts now. It is "" and not one of choices if something else does not let the step happen: what is around the entry stays,
//     its content could get lost, or rule 6 leaves it in a run without a person.
//   - step is what the run does. If it is none and side is not "", the entry is one that will not be done.
//   - whole is the row of the highest folder that takes a deletion along. The work skips such a row. Behind the choice leave it is the row of the
//     folder with which somebody has left this one out. It is stopped for a step that something else does not let happen, see choice.
//   - In the group left, Why of one of the two sides has the reason, also if the state there is another one than Unsure.

// stopped is in whole, so that a choice for such a row is noticed, and so that nobody counts it as one more question: the other row is one.
const stopped = -1

// atOnce is how many rows are one transaction. The queue waits as long as one takes.
const atOnce = 5000

// settle makes a plan of what the look has found: the clocks, single questions, the folders from the deepest up, renames, links, the numbers and
// the brakes. Every part of it works on the rows and can begin again.
func (s *Service) settle(ctx context.Context, run int64) error {
	var p *plan
	err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		p, err = s.planOf(tx, run)
		return err
	})
	if err != nil {
		return err
	}
	for _, part := range []func(ctx context.Context) error{p.asksNames, p.decides, p.findsExposed, p.keepsUnclearNames, p.findsPairs, p.findsLinks, p.findsRenames, p.findsBuiltOn, p.foldsAll, p.ends} {
		if err := part(ctx); err != nil {
			return err
		}
	}
	s.news(run)
	return nil
}

// plan is what the parts of settling need of a run. Its rows are only in the database.
type plan struct {
	*Service
	run     run
	job     job
	refuses [2]func(name, why string) bool // whether a side cannot have a name, which the look has left alone with a reason; only settle asks for that
	pairs   [][2]int64                     // the rows of an old and of a new name with the same trace
	behind  map[behindLink]string          // folders that are links or behind one, with the reason
	turned  []string                       // the paths of folders that go or stay other than before, for whole
}

type behindLink struct {
	folder int64
	side   compare.Side
}

func (s *Service) planOf(tx *sql.Tx, run int64) (p *plan, err error) {
	p = &plan{Service: s, behind: map[behindLink]string{}}
	if p.run, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", run)); err != nil {
		return nil, err
	}
	p.job, err = scanJob(tx.QueryRow("SELECT "+jobColumns+" FROM jobs WHERE n = ?", p.run.job))
	return p, err
}

func (p *plan) mode() wire.Mode { return p.run.jobAs.Mode }
func (p *plan) isOneWay() bool  { return p.mode() == wire.ModeCopy || p.mode() == wire.ModeMirror }
func (p *plan) facts(side compare.Side) queue.Facts {
	facts := p.run.numbers.FactsA
	if side == compare.B {
		facts = p.run.numbers.FactsB
	}
	if facts == nil {
		return queue.Facts{}
	}
	return *facts
}

// hasFolders is false if one of the sides is a store, see compare.Rules.
func (p *plan) hasFolders() bool { return p.facts(compare.A).Folders && p.facts(compare.B).Folders }

// changing returns the sides at which this mode can change something.
func (p *plan) changing() []compare.Side {
	if p.isOneWay() {
		return []compare.Side{compare.B}
	}
	return []compare.Side{compare.A, compare.B}
}

func (p *plan) at(side compare.Side, path string) wire.Location {
	return wire.Location{Connection: p.job.side(side).Connection, Path: path}
}

func (p *plan) asks(ctx context.Context, side compare.Side, call func(ctx context.Context) error) error {
	return p.reach(ctx, p.run.n, p.job.side(side), call)
}

// asksNames finds out which names a side cannot have. The look has left those alone already, so without an answer its reasons say it. Without the choice to never
// copy such a file, a run would end as if nothing was left to decide.
func (p *plan) asksNames(ctx context.Context) error {
	for i, side := range []compare.Side{compare.A, compare.B} {
		var rules queue.Names
		err := p.asks(ctx, side, func(ctx context.Context) (err error) {
			rules, err = p.Files.Names(ctx, p.job.side(side))
			return err
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p.refuses[i] = func(name, why string) bool {
			if err != nil {
				return strings.HasPrefix(why, refusedName)
			}
			return len(name) > cmp.Or(rules.Longest, 255) || rules.ShortNames && names.IsDevice(name)
		}
	}
	return nil
}

// The entries of a side.

func isPresent(f *compare.Found) bool {
	return f.State == compare.Known || f.State == compare.Changed || f.State == compare.New
}

// isKind reports whether one side has a file and the other one a folder.
func (e *entry) isKind() bool {
	a, b := kindOf(&e.a), kindOf(&e.b)
	return a != "" && b != "" && (a == wire.Folder) != (b == wire.Folder)
}

// isFolder is for an entry that no side has as a file.
func (e *entry) isFolder() bool {
	a, b := kindOf(&e.a), kindOf(&e.b)
	return cmp.Or(a, b, e.kind) == wire.Folder && cmp.Or(b, a, e.kind) == wire.Folder
}

// knownPrint returns what the memory has of a side, and false if that is no file which was the same at both.
func (e *entry) knownPrint(side compare.Side) (compare.Print, bool) {
	switch {
	case e.line == nil || e.line.Left || e.line.Kind != wire.File:
		return compare.Print{}, false
	case side == compare.B:
		return e.line.B, true
	}
	return e.line.A, true
}

// hasLine is about a line of a file. It is false for one that somebody has "left like this": when an entry gets a group in spite of it, the line does
// not count any more. And a file in the place of a folder is as new as any other.
func (e *entry) hasLine() bool { return e.line != nil && !e.line.Left && e.line.Kind == wire.File }

// decides takes the rows of the look, one after the other, and writes down what the rules say about each. A row that has a step already is from
// before a crash. Folders get a first answer, as if there was nothing in them: the parts that ask servers need to know which ones can go.
func (p *plan) decides(ctx context.Context) error {
	most := atOnce
	if p.facts(compare.A).OneByOne || p.facts(compare.B).OneByOne {
		most /= 10 // each can cost a request, and what is asked is not asked again after a crash
	}
	for after := int64(0); ; {
		var rows []entry
		paths := map[int64]string{}
		err := p.DB.Read(ctx, func(tx *sql.Tx) (err error) {
			rows, err = list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE run = ? AND step = '' AND side = '' AND state = 'open' AND n > ? ORDER BY n LIMIT ?", p.run.n, after, most)
			for i := 0; i < len(rows) && err == nil && len(p.run.clocks) > 1; i++ {
				if _, isKnown := paths[rows[i].folder]; !isKnown {
					var path string
					err = tx.QueryRow("SELECT path FROM folders WHERE n = ?", rows[i].folder).Scan(&path)
					paths[rows[i].folder] = path
				}
			}
			return err
		})
		if err != nil || len(rows) == 0 {
			return err
		}
		after = rows[len(rows)-1].n
		var unclear []int
		isNew := make([]bool, len(rows)) // what the sides have is another one than the look has written
		for i := range rows {
			e, c := &rows[i], p.clocksAt(paths[rows[i].folder])
			isNew[i] = p.unshifts(e, c)
			if p.decide(e, c, isNew[i]); e.group == compare.GroupUnclear && (p.facts(compare.A).OneByOne || p.facts(compare.B).OneByOne) {
				unclear = append(unclear, i)
			}
			isNew[i] = isNew[i] || e.a.Why+e.b.Why != ""
		}
		err = inParallel(ctx, len(unclear), 4, func(ctx context.Context, i int) error {
			e := &rows[unclear[i]]
			return p.asksOne(ctx, e, p.clocksAt(paths[e.folder]))
		})
		if err != nil {
			return err
		}
		err = p.DB.Write(ctx, func(tx *sql.Tx) error {
			for i := range rows {
				if err := saveDecision(tx, &rows[i], isNew[i]); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
}

// saveDecision writes the columns that belong to settling. withSides also writes what the sides have, because of a shifted clock or a reason.
func saveDecision(tx *sql.Tx, e *entry, withSides bool) error {
	var trace any
	if e.trace != "" {
		trace = []byte(e.trace)
	}
	_, err := tx.Exec("UPDATE entries SET grp = ?, step = ?, side = ?, other = ?, whole = ?, choices = ?, choice = ?, trace = ? WHERE n = ?", e.group, e.step, e.to, e.other, e.whole, packList(e.choices), e.choice, trace, e.n)
	if err == nil && withSides {
		_, err = tx.Exec("UPDATE entries SET a = ?, b = ? WHERE n = ?", packFound(e.a), packFound(e.b), e.n)
	}
	return err
}

// inParallel calls do for each number below n, some at the same time, until one returns an error.
func inParallel(ctx context.Context, n, atATime int, do func(ctx context.Context, i int) error) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var wait sync.WaitGroup
	next := make(chan int)
	for range min(n, atATime) {
		wait.Go(func() {
			for i := range next {
				if err := do(ctx, i); err != nil {
					stop(err)
				}
			}
		})
	}
	for i := 0; i < n && ctx.Err() == nil; i++ {
		select {
		case next <- i:
		case <-ctx.Done():
		}
	}
	close(next)
	wait.Wait()
	return context.Cause(ctx)
}

// clocksAt returns the clocks of the disk on which a folder is.
func (p *plan) clocksAt(folder string) *clocks {
	best, found := "", p.run.clocks[""]
	for path, c := range p.run.clocks {
		if len(path) > len(best) && (folder == path || strings.HasPrefix(folder, path+"/")) {
			best, found = path, c
		}
	}
	if found == nil {
		return &clocks{}
	}
	return found
}

// times returns how the two sides show the times of one file.
func (p *plan) times(c *clocks) compare.Times {
	return c.Between.Times(p.facts(compare.A).KeepsTimes && p.facts(compare.B).KeepsTimes)
}

// unshifts compares the files that have changed at a side once more, without the shift of its clock since the last run. When the look has compared
// them, nobody knew it.
func (p *plan) unshifts(e *entry, c *clocks) (isKnown bool) {
	for side, clock := range map[compare.Side]*compare.Clock{compare.A: &c.A, compare.B: &c.B} {
		found := e.on(side)
		then, had := e.knownPrint(side)
		if shift := clock.Times(true).Shift; shift != 0 && had && found.State == compare.Changed && kindOf(found) == wire.File && compare.Again(then, printOf(found.Entry), shift) == compare.Same {
			found.State, isKnown = compare.Known, true
		}
	}
	return isKnown
}

// decide is about one row. isShifted: its line has times that are out of date.
func (p *plan) decide(e *entry, c *clocks, isShifted bool) {
	e.trace = p.traceOf(e)
	if e.isFolder() {
		p.takes(e, compare.DecideFolder(p.mode(), e.pair(), compare.Inside{}))
		return
	}
	answer, times := compare.Unclear, p.times(c)
	if kindOf(&e.a) == wire.File && kindOf(&e.b) == wire.File {
		answer = compare.Between(printOf(e.a.Entry), printOf(e.b.Entry), e.a.Entry.Hash, e.b.Entry.Hash, times)
	}
	d := compare.Decide(p.mode(), p.run.jobAs.KeepBoth, e.pair(), answer, times)
	if isShifted && d.Group == "" && d.Step == compare.StepNone && e.a.State == compare.Known && e.b.State == compare.Known {
		d.Step = compare.StepRemember
	}
	if d.Group == compare.GroupLeft && len(d.Choices) == 0 && p.isRefused(e) {
		d.Choices = []compare.Choice{compare.ChoiceNothing, compare.ChoiceNever}
	}
	p.takes(e, d)
}

// takes gives a row what the rules say about it, with the choice that counts if nobody says anything.
func (p *plan) takes(e *entry, d compare.Decision) {
	d = p.possible(d)
	e.group, e.step, e.to, e.choices, e.choice, e.whole = d.Group, d.Step, d.To, d.Choices, "", 0
	if len(d.Choices) > 0 {
		e.choice = d.Choices[0]
	}
	if d.Asks && p.run.isUnseen() {
		e.choice, e.step = "", compare.StepNone
	}
	if d.Group == compare.GroupLeft && e.a.State == compare.Absent {
		e.a.Why = fmt.Sprintf("it is not in the list of %s, and such a list does not prove that something is gone", p.name(p.job, compare.A))
	} else if d.Group == compare.GroupLeft && e.b.State == compare.Absent {
		e.b.Why = fmt.Sprintf("it is not in the list of %s, and such a list does not prove that something is gone", p.name(p.job, compare.B))
	}
}

// possible takes the step out of a decision that the target can never do: some stores and services cannot put an old version into a trash. Each of these
// steps would fail in every run, and the check of the job has said already that nothing is replaced or deleted there. A file that cannot be replaced is
// still a question, because the target does not have what the original has.
func (p *plan) possible(d compare.Decision) compare.Decision {
	facts := p.run.numbers.FactsB
	if facts == nil || !p.isOneWay() {
		return d
	}
	can := true
	switch d.Group {
	case compare.GroupGone, compare.GroupOnlyThere:
		if !facts.Deletes {
			return compare.Decision{Group: d.Group, Step: compare.StepNone} // as in ModeCopy
		}
	case compare.GroupKind: // what is in the way has to go
		can = facts.Deletes
	case compare.GroupChanged, compare.GroupOlder, compare.GroupOtherChanged, compare.GroupUnclear:
		can = facts.Replaces
	}
	if can {
		return d
	}
	d.Step, d.To = compare.StepNone, ""
	d.Choices = slices.DeleteFunc(slices.Clone(d.Choices), func(c compare.Choice) bool { return c == compare.ChoiceDo })
	if !slices.Contains(d.Choices, compare.ChoiceNothing) {
		d.Choices = slices.Insert(d.Choices, 0, compare.ChoiceNothing)
	}
	return d
}

// isRefused reports whether an entry is left because of its name.
func (p *plan) isRefused(e *entry) bool {
	for i, side := range []compare.Side{compare.A, compare.B} {
		if at := e.on(otherSide(side)); at.State == compare.Unsure && at.Entry != nil && p.refuses[i] != nil && p.refuses[i](lastName(at.Entry), at.Why) {
			return true
		}
	}
	return false
}

// traceOf returns compare.Trace for what is gone, for what is new or changed, also in the place of something else, and for what is left because of its
// name: each can be the new name of a file that is gone. Many programs save under another name first, and then rename that over the old file.
func (p *plan) traceOf(e *entry) string {
	sides := []compare.Side{compare.A}
	if !p.isOneWay() {
		sides = append(sides, compare.B)
	}
	for _, side := range sides {
		found := e.on(side)
		if line, had := e.knownPrint(side); found.State == compare.Gone && had {
			return compare.Trace(line)
		}
		if kindOf(found) == wire.File && (found.State == compare.Changed || !e.hasLine() && (found.State == compare.New || found.State == compare.Known || found.State == compare.Unsure)) {
			return compare.Trace(printOf(found.Entry))
		}
	}
	return ""
}

// asksOne asks the servers about two files that lists cannot tell apart, where one request says more than a list: the time that a copy has kept, or
// a hash. An answer about another file, or none at all, leaves it unclear.
func (p *plan) asksOne(ctx context.Context, e *entry, c *clocks) error {
	pair, keeps := e.pair(), [2]bool{}
	exact := compare.Clock{} // of these two times alone: the lists of such a server can be rougher than its answer
	for i, side := range []compare.Side{compare.A, compare.B} {
		found, facts := e.on(side), p.facts(side)
		keeps[i] = facts.KeepsTimes
		if facts.OneByOne {
			var now wire.Entry
			err := p.asks(ctx, side, func(ctx context.Context) (err error) {
				now, err = p.Files.Detail(ctx, p.at(side, string(found.Entry.Path)))
				return err
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if seen := found.Entry; err != nil || now.Kind != wire.File || now.Size == nil || seen.Size == nil || *now.Size != *seen.Size || now.Stamp != "" && seen.Stamp != "" && now.Stamp != seen.Stamp {
				return nil
			}
			said := *found.Entry
			said.Hash = cmp.Or(now.Hash, said.Hash)
			if now.MTime != nil {
				said.Time, keeps[i] = &compare.Moment{Time: *now.MTime}, true
			}
			if side == compare.A {
				pair.A.Entry = &said
			} else {
				pair.B.Entry = &said
			}
		}
	}
	for side, found := range map[compare.Side]*compare.Found{compare.A: &pair.A, compare.B: &pair.B} {
		if found.Entry.Time != nil {
			exact.Seen(side, found.Entry.Time.Time)
		}
	}
	between := func(t compare.Times) compare.Answer {
		return compare.Between(printOf(pair.A.Entry), printOf(pair.B.Entry), pair.A.Entry.Hash, pair.B.Entry.Hash, t)
	}
	times := exact.Times(keeps[0] && keeps[1])
	rough := times
	rough.Step = max(times.Step, p.times(c).Step)
	answer := between(times)
	if answer != between(rough) {
		return nil // the disk of the other side can be that rough
	}
	if answer != compare.Unclear {
		p.takes(e, compare.Decide(p.mode(), p.run.jobAs.KeepBoth, pair, answer, times))
	}
	return nil
}

// decideAgain is for an entry of which somebody has found out by reading whether its two files are the same. It decides with that answer, and the
// caller settles the folder again. If they are, the line is written at once, as by a look, because the run perhaps never begins, and the entry is
// done. If nobody can say it, the entry is as before the question.
func (s *Service) decideAgain(tx *sql.Tx, run, entry int64, answer compare.Answer) error {
	p, err := s.planOf(tx, run)
	if err != nil {
		return err
	}
	e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE run = ? AND n = ?", run, entry))
	if err != nil {
		return err
	}
	f, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", e.folder))
	if err != nil {
		return err
	}
	if answer == compare.Unclear {
		e.choice = e.choices[0] // it has at least the one to read it
		return saveDecision(tx, &e, false)
	}
	if answer == compare.Differs {
		d := compare.Decide(p.mode(), p.run.jobAs.KeepBoth, e.pair(), answer, p.times(p.clocksAt(f.path)))
		d.Choices = slices.DeleteFunc(d.Choices, func(c compare.Choice) bool { return c == compare.ChoiceRead })
		p.takes(&e, d)
		return saveDecision(tx, &e, false)
	}
	p.takes(&e, compare.Decision{Step: compare.StepRemember})
	if err := saveDecision(tx, &e, false); err != nil {
		return err
	}
	if err := p.writesLine(tx, &f, &e); err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE entries SET state = ?, noted = 1 WHERE n = ?", entryDone, e.n)
	return err
}

// writesLine writes the line of an entry of which both sides have the same file. Below a place on another disk than the job knows, no line is
// written.
func (p *plan) writesLine(tx *sql.Tx, f *folder, e *entry) error {
	for _, side := range []compare.Side{compare.A, compare.B} {
		for _, place := range p.elsewhere(side) {
			if isAtOrBelow(joined(f.path, e.key), placeKeys(place)) {
				return nil
			}
		}
	}
	// By the names themselves: which of them count as one is only known to the look, and here only the line of this entry changes.
	lines, err := readLines(tx, p.job.n, f.path, func(name string) string { return name })
	if err != nil {
		return err
	}
	if lines == nil {
		lines = map[string]compare.Line{}
	}
	if e.line != nil {
		delete(lines, nameOf(*e.line))
	}
	line := compare.Line{Kind: wire.File, NameA: []byte(lastName(e.a.Entry)), A: printOf(e.a.Entry), B: printOf(e.b.Entry)}
	if name := lastName(e.b.Entry); name != string(line.NameA) {
		line.NameB = []byte(name)
	}
	lines[string(line.NameA)] = line
	if err := writeLines(tx, p.job.n, f.path, lines); err != nil {
		return err
	}
	// With its first line, the job gets to know its disks and its users.
	_, err = tx.Exec("UPDATE jobs SET a_is = coalesce(a_is, (SELECT a_is FROM runs WHERE n = ?1)), b_is = coalesce(b_is, (SELECT b_is FROM runs WHERE n = ?1)) WHERE n = ?2", p.run.n, p.job.n)
	return err
}

// elsewhere returns the places at which a side is not the one that the job knows, see identity.others.
func (p *plan) elsewhere(side compare.Side) []string {
	if side == compare.B {
		return p.job.bIs.others(p.run.bIs)
	}
	return p.job.aIs.others(p.run.aIs)
}

// notes are the sentences about the whole run.
func (p *plan) notesOf(tx *sql.Tx) (notes []string, err error) {
	nameA, nameB := p.named(p.job.a, p.job.b)
	for _, path := range slices.Sorted(maps.Keys(p.run.clocks)) {
		c := p.run.clocks[path]
		if shift := p.times(c).Shift; shift != 0 && p.times(c).Kept {
			notes = append(notes, fmt.Sprintf("Nearly all files in %s have a time that is %s than in “%s”. That is a clock, and does not count as a change.", placeIn(nameB, path), inWords(shift), nameA))
		}
		for i, clock := range []*compare.Clock{&c.A, &c.B} {
			if shift := clock.Times(true).Shift; shift != 0 {
				notes = append(notes, fmt.Sprintf("Nearly all files in %s have a time that is %s than at the last run. That is a clock, and does not count as a change.", placeIn([]string{nameA, nameB}[i], path), inWords(shift)))
			}
		}
	}
	note, err := p.swapped(tx)
	if err != nil {
		return nil, err
	}
	if note != "" {
		notes = append(notes, note)
	}
	more, err := p.incomplete(tx)
	return append(notes, more...), err
}

// incomplete names the folders whose list certainly lacks something. Nobody knows what, so no row says it.
func (p *plan) incomplete(tx *sql.Tx) (notes []string, err error) {
	const most = 5
	folders, err := list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ? AND state = 'read' AND why <> '' ORDER BY path LIMIT ?", p.run.n, most+1)
	for i, f := range folders {
		if i == most {
			notes = append(notes, "The lists of more folders are not complete.")
			break
		}
		notes = append(notes, fmt.Sprintf("“%s”: %s", cmp.Or(f.pathOf(p.job), "/"), f.why))
	}
	return notes, err
}

func placeIn(side, path string) string {
	if path == "" {
		return "“" + side + "”"
	}
	return "“" + path + "” in “" + side + "”"
}

func inWords(shift time.Duration) string {
	word := "later"
	if shift < 0 {
		word = "earlier"
	}
	hours, minutes := int(shift.Abs().Hours()), int(shift.Abs().Minutes())%60
	switch {
	case minutes == 0 && hours == 1:
		return "one hour " + word
	case minutes == 0:
		return fmt.Sprintf("%d hours %s", hours, word)
	case hours == 0:
		return fmt.Sprintf("%d minutes %s", minutes, word)
	}
	return fmt.Sprintf("%d hours and %d minutes %s", hours, minutes, word)
}

// swapped says that one side has a folder with the name of the other side, if the two have nothing else in common: somebody has perhaps meant that
// one.
func (p *plan) swapped(tx *sql.Tx) (note string, err error) {
	var both, files int64
	root, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE run = ? AND above = 0 AND path = ''", p.run.n))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	err = tx.QueryRow("SELECT (SELECT count(*) FROM folders WHERE run = ?1 AND depth = ?2 AND above = ?3 AND a_path IS NOT NULL AND b_path IS NOT NULL), (SELECT count(*) FROM entries WHERE folder = ?3 AND a ->> '$.Entry.k' IS NOT NULL AND b ->> '$.Entry.k' IS NOT NULL)",
		p.run.n, root.depth+1, root.n).Scan(&both, &files)
	if err != nil || both+files > 0 {
		return "", err
	}
	// A file that is the same at both has no row.
	if err = tx.QueryRow("SELECT count(*) FROM entries WHERE folder = ? AND kind <> 'folder' AND a ->> '$.Entry.k' IS NOT NULL", root.n).Scan(&files); err != nil || files < root.filesA {
		return "", err
	}
	nameA, nameB := p.named(p.job.a, p.job.b)
	for _, one := range []struct {
		side          compare.Side
		here, inOther string
	}{{compare.A, nameA, p.job.b.Path}, {compare.B, nameB, p.job.a.Path}} {
		name := one.inOther[strings.LastIndexByte(one.inOther, '/')+1:]
		if name == "" {
			continue
		}
		for _, key := range placeKeys(name) {
			// In the mode copy, nobody reads a folder that only the target has, so it has only a row among the entries.
			var isThere bool
			err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM folders WHERE run = ?1 AND path = ?2 AND "+string(one.side)+"_path IS NOT NULL) OR EXISTS (SELECT 1 FROM entries WHERE folder = ?3 AND key = ?2 AND kind = 'folder' AND "+string(one.side)+" ->> '$.Entry.k' IS NOT NULL)",
				p.run.n, key, root.n).Scan(&isThere)
			if err != nil {
				return "", err
			}
			if isThere {
				return fmt.Sprintf("“%s” has a folder “%s”. Did you mean that one?", one.here, name), nil
			}
		}
	}
	return "", nil
}
