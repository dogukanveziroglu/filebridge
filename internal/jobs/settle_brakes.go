package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file counts a plan and finds its brakes. All of it is worked out anew from the rows after each choice.

const (
	// deletes and replaces are for rows that take a file away, or put another one in its place.
	deletes  = `(step = 'delete' OR step = 'copy' AND grp = 'kind')`
	replaces = `(step = 'copy' AND grp IN ('changed', 'older', 'other_changed', 'unclear', 'conflict'))`
)

// needsRoom is for what is copied into a folder that takes the place of a file. As long as the file stays, there is no folder. Its arguments are the run
// and the side that changes.
var needsRoom = `(step = 'copy' AND folder IN (SELECT f.n FROM (SELECT k.run, CASE kf.path WHEN '' THEN '' ELSE kf.path || '/' END || k.key AS path
	FROM entries k JOIN folders kf ON kf.n = k.folder WHERE k.run = ? AND k.grp = 'kind' AND k.step = 'copy' AND k.side = ? AND k.kind <> 'file') room
	JOIN folders f ON f.run = room.run AND f.path >= room.path AND f.path < room.path || '0' AND (f.path = room.path OR f.path > room.path || '/')))`

// ends writes the numbers and the brakes of a new plan, and what is to be said about the whole run.
func (p *plan) ends(ctx context.Context) error {
	var room [2]*int64
	for i, side := range []compare.Side{compare.A, compare.B} {
		var space wire.Space
		err := p.asks(ctx, side, func(ctx context.Context) (err error) {
			space, err = p.Files.Space(ctx, p.job.side(side))
			return err
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil { // otherwise nobody says how much there is
			room[i] = space.Free
		}
	}
	return p.DB.Write(ctx, func(tx *sql.Tx) error {
		p.run.numbers.RoomA, p.run.numbers.RoomB = room[0], room[1]
		notes, err := p.notesOf(tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE runs SET notes = ? WHERE n = ?", packList(notes), p.run.n); err != nil {
			return err
		}
		return p.counts(tx, true)
	})
}

// counts writes runs.numbers and runs.brakes. Only a new plan also adds its brakes to those that are held: what somebody chooses in a plan that is
// never begun must not take one away.
func (p *plan) counts(tx *sql.Tx, isNew bool) error {
	n := &p.run.numbers
	sides, err := p.countsGroups(tx)
	if err != nil {
		return err
	}
	for i, side := range []compare.Side{compare.A, compare.B} {
		if other := sides[1-i]; other.Deleted+other.Replaced == 0 {
			continue // what has become of the files at this side only matters if the other one would lose something because of it
		}
		if err := p.countsFiles(tx, side, &sides[i]); err != nil {
			return err
		}
	}
	sides[0].Now, sides[0].Room = n.Look.FilesA, n.RoomA
	sides[1].Now, sides[1].Room = n.Look.FilesB, n.RoomB

	var brakes []wire.Brake
	for _, side := range []compare.Side{compare.A, compare.B} {
		for _, place := range p.elsewhere(side) {
			b := wire.Brake{Kind: wire.BrakeOtherSide, Side: string(side), Folder: place}
			if b.Files, err = p.countsBehind(tx, b); err != nil {
				return err
			}
			brakes = append(brakes, b)
		}
		unsure, err := p.unsure(tx, side)
		if err != nil {
			return err
		}
		brakes = append(brakes, unsure...)
	}
	var isHidden *bool // see hidesSomething
	var held, unseen []wire.Brake
	for _, b := range p.job.held {
		if b.Kind == wire.BrakeNoRoom || b.Kind == wire.BrakeOtherSide || !isNew && !b.Held {
			continue
		}
		asHeld := b
		asHeld.Held = true // so an empty side is about what would go because of it, and not about new files
		files, err := p.countsBehind(tx, asHeld)
		if err != nil {
			return err
		}
		if files == 0 { // nothing is left of what it has held back, or nobody knows it
			if isHidden == nil && isNew {
				is, err := p.hidesSomething(tx)
				if err != nil {
					return err
				}
				isHidden = &is
			}
			if isHidden != nil && *isHidden {
				unseen = append(unseen, b)
			}
			continue
		}
		here, other := sides[0], sides[1]
		if b.Side == string(compare.B) {
			here, other = other, here
		}
		switch b.Kind { // what would happen now
		case wire.BrakeEmpty:
			b.Files = other.Deleted
		case wire.BrakeManyDeleted:
			b.Files, b.Of = here.Deleted, here.Now
		case wire.BrakeManyReplaced:
			b.Files, b.Of = here.Replaced, here.Now // 0 if only deletions wait because of it: nobody may say of those that they would be replaced
		}
		held = append(held, b)
	}
	found := compare.Brakes(sides[0], sides[1], p.run.jobAs.MayDelete, held)
	if isNew {
		now := []wire.Brake{}
		for _, b := range found {
			if b.Kind != wire.BrakeNoRoom {
				b.Held = slices.ContainsFunc(held, func(old wire.Brake) bool { return isSameBrake(old, b) }) // it is from an earlier run
				now = append(now, b)
			}
		}
		for _, b := range unseen {
			if !slices.ContainsFunc(now, func(found wire.Brake) bool { return isSameBrake(found, b) }) {
				now = append(now, b)
			}
		}
		if _, err := tx.Exec("UPDATE jobs SET held = ? WHERE n = ?", packList(now), p.job.n); err != nil {
			return err
		}
	}
	var answers []answered
	for _, b := range append(brakes, found...) {
		one := answered{Brake: b}
		if i := slices.IndexFunc(p.run.brakes, func(old answered) bool { return old.Brake == b }); i >= 0 {
			one.Answer = p.run.brakes[i].Answer // an answer is for exactly this plan
		}
		answers = append(answers, one)
	}
	p.run.brakes = answers
	if err := p.countsHeld(tx); err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE runs SET numbers = ?, brakes = ? WHERE n = ?", pack(*n), packList(answers), p.run.n)
	return err
}

// fewKnown is how many files of a disk have to be known before anybody asks because of them. In a folder with one or two files, all of them change each day.
const fewKnown = 3

// unsure returns a brake for each disk of a side that has the same ID as at the last run, but one that another disk can have too, and with not a single
// file as it was then. It only matters if something would be deleted or replaced because of that. Accepting it means that it is the same disk: the memory is right then.
func (p *plan) unsure(tx *sql.Tx, side compare.Side) (brakes []wire.Brake, err error) {
	is := p.run.aIs
	if side == compare.B {
		is = p.run.bIs
	}
	if is == nil {
		return nil, nil
	}
	elsewhere := p.elsewhere(side)
	for _, disk := range is.Disks {
		if !disk.Vague || slices.Contains(elsewhere, "") || slices.Contains(elsewhere, disk.Inside) {
			continue
		}
		b := wire.Brake{Kind: wire.BrakeOtherSide, Side: string(side), Folder: disk.Inside}
		known, same, err := p.knownAt(tx, side, disk.Inside)
		if err != nil {
			return nil, err
		}
		// What is on a disk that is mounted in it says nothing about this one.
		var inner []string
		for _, other := range is.Disks {
			if other.Inside != disk.Inside && isAtOrBelow(other.Inside, []string{disk.Inside}) {
				inner = append(inner, other.Inside)
			}
		}
		slices.SortFunc(inner, func(a, b string) int { return cmp.Compare(len(a), len(b)) })
		for i, place := range inner {
			if isAtOrBelow(place, inner[:i]) {
				continue
			}
			its, itsSame, err := p.knownAt(tx, side, place)
			if err != nil {
				return nil, err
			}
			known, same = known-its, same-itsSame
		}
		if known < fewKnown || same > 0 {
			continue
		}
		where, args := holdsBack(p.run.n, b)
		loses, err := isThere(tx, "SELECT 1 FROM entries WHERE run = ? AND state = 'open' AND ("+deletes+" OR "+replaces+") AND ("+where+")", append([]any{p.run.n}, args...)...)
		if err != nil {
			return nil, err
		}
		if loses {
			b.Of = known
			if b.Files, err = p.countsBehind(tx, b); err != nil {
				return nil, err
			}
			brakes = append(brakes, b)
		}
	}
	return brakes, nil
}

// knownAt counts the files that a side had at the last run at a place and below it, and how many of them are there now as they were. What a rule leaves out now
// is neither.
func (p *plan) knownAt(tx *sql.Tx, side compare.Side, place string) (known, same int64, err error) {
	leavesOut, err := compare.Patterns(p.run.jobAs.LeaveOut, p.run.jobAs.WithSystemFiles)
	if err != nil {
		return 0, 0, err
	}
	col := string(side)
	for _, key := range placeKeys(place) {
		args := belowArgs(key)
		// In a folder that was read, each file with a line that is not as it was has a row.
		var changed, out int64
		err := tx.QueryRow(`SELECT coalesce(sum(a IS NOT NULL OR b IS NOT NULL), 0), coalesce(sum(a IS NULL AND b IS NULL), 0) FROM entries
			WHERE folder IN (SELECT n FROM folders WHERE run = ? AND `+below("path")+`) AND line ->> '$.k' = 'file' AND line ->> '$.l' IS NULL
			AND NOT (coalesce(`+col+` ->> '$.State', 0) = 1 AND `+col+` ->> '$.Entry.k' = 'file')`, append([]any{p.run.n}, args...)...).Scan(&changed, &out)
		if err != nil {
			return 0, 0, err
		}
		err = eachRow(p.ctx, tx, func(row scanner) error {
			var path string
			var files int64
			var isRead bool
			err := row.Scan(&path, &files, &isRead)
			switch {
			case isRead:
				known, same = known+files, same+files
			case leavesOut(path, true) == compare.In:
				known += files
			}
			return err
		}, "SELECT folder, files, EXISTS (SELECT 1 FROM folders WHERE run = ? AND path = folder AND state = 'read') FROM memory WHERE job = ? AND files > 0 AND "+below("folder"), append([]any{p.run.n, p.job.n}, args...)...)
		if err != nil {
			return 0, 0, err
		}
		known, same = known-out, same-out-changed
	}
	return known, same, nil
}

// hidesSomething reports whether something that a brake has held back can still be there although this plan does not show it.
func (p *plan) hidesSomething(tx *sql.Tx) (is bool, err error) {
	asks := func(query string, args ...any) {
		if err == nil && !is {
			is, err = isThere(tx, query, args...)
		}
	}
	// It is in a folder that had files at the last run and could not be read.
	asks(`SELECT 1 FROM folders f CROSS JOIN memory m ON m.job = ? AND m.folder >= f.path AND m.folder < f.path || '0' AND (m.folder = f.path OR m.folder > f.path || '/')
		WHERE f.run = ? AND f.why <> ''`, p.job.n, p.run.n)
	// The list of the root lacks something: that can be any folder that nobody has read.
	asks(`SELECT 1 FROM folders f CROSS JOIN memory m ON m.job = ? AND m.files > 0 WHERE f.run = ? AND f.path = '' AND f.why <> ''
		AND NOT EXISTS (SELECT 1 FROM folders WHERE run = f.run AND path = m.folder AND state = 'read')`, p.job.n, p.run.n)
	// Nobody can say it of a file: it is only absent in its list, a server has not said whether it is behind a link, or it waits for another file.
	asks(`SELECT 1 FROM entries WHERE run = ? AND grp = 'left' AND line ->> '$.k' = 'file' AND line ->> '$.l' IS NULL`, p.run.n)
	asks(`SELECT 1 FROM entries WHERE run = ? AND grp IN ('gone', 'only_there') AND whole < 0`, p.run.n)
	// Its disk is away, so no line counts there.
	for _, place := range slices.Concat(p.elsewhere(compare.A), p.elsewhere(compare.B)) {
		for _, key := range placeKeys(place) {
			asks("SELECT 1 FROM memory WHERE job = ? AND files > 0 AND "+below("folder"), append([]any{p.job.n}, belowArgs(key)...)...)
		}
	}
	return is, err
}

// countsBehind counts the files with which a brake holds something back.
func (p *plan) countsBehind(tx *sql.Tx, b wire.Brake) (files int64, err error) {
	where, args := holdsBack(p.run.n, b)
	return files, tx.QueryRow("SELECT count(*) FROM entries WHERE run = ? AND state = 'open' AND (kind <> 'folder' OR grp = 'kind') AND ("+where+")", append([]any{p.run.n}, args...)...).Scan(&files)
}

func isSameBrake(a, b wire.Brake) bool {
	return a.Kind == b.Kind && a.Side == b.Side && a.Folder == b.Folder
}

// holdsBack is a condition on the table entries for what waits for the answer to a brake, see the table in "The brakes".
func holdsBack(run int64, b wire.Brake) (where string, args []any) {
	return holdsBackIn(run, b, []string{b.Folder})
}

// holdBack is holdsBack for all of some brakes. The work asks it, too. There can be one for each of thousands of folders, and SQLite takes neither so long a
// statement nor so many arguments, so those that differ only in their folder are one condition. Without a brake it holds nothing.
func holdBack(run int64, brakes []wire.Brake) (where string, args []any) {
	type kind struct {
		kind, side      string
		isHeld, isWhole bool
	}
	some := map[kind][]wire.Brake{}
	var kinds []kind // in their order
	for _, b := range brakes {
		k := kind{b.Kind, b.Side, b.Held, b.Folder == ""}
		if some[k] == nil {
			kinds = append(kinds, k)
		}
		some[k] = append(some[k], b)
	}
	conditions := []string{"0"}
	for _, k := range kinds {
		var places []string
		for _, b := range some[k] {
			places = append(places, b.Folder)
		}
		condition, more := holdsBackIn(run, some[k][0], places)
		conditions, args = append(conditions, "("+condition+")"), append(args, more...)
	}
	return "(" + strings.Join(conditions, " OR ") + ")", args
}

func holdsBackIn(run int64, b wire.Brake, places []string) (where string, args []any) {
	here, other := b.Side, string(otherSide(compare.Side(b.Side)))
	switch b.Kind {
	case wire.BrakeManyDeleted:
		return "side = ? AND (" + deletes + " OR " + needsRoom + ")", []any{here, run, here}
	case wire.BrakeManyReplaced:
		return "side = ? AND (" + deletes + " OR " + replaces + " OR " + needsRoom + ")", []any{here, run, here}
	case wire.BrakeWentBack:
		return "side = ? AND (" + deletes + " OR " + replaces + " OR " + needsRoom + ")", []any{other, run, other}
	case wire.BrakeEmpty:
		if b.Held {
			return "side = ? AND (" + deletes + " OR " + needsRoom + ")", []any{other, run, other}
		}
	case wire.BrakeEmptiedFolder:
		where, args = inPlaces(run, places)
		return "side = ? AND (" + deletes + " OR " + needsRoom + ") AND " + where, append([]any{other, run, other}, args...)
	case wire.BrakeOtherSide:
		if b.Folder != "" {
			where, args = inPlaces(run, places)
			return acts + " AND " + where, args
		}
	}
	return acts, nil // the whole run
}

// inPlaces is a condition for everything in some places, the places themselves, and each folder around them: if one of those went, the place would go with
// it. The brakes of a run are saved as JSON, and that changes a name that is not UTF-8. Then everything beside it waits, too.
// With CROSS, SQLite begins with the places, and not with all folders of the run.
func inPlaces(run int64, places []string) (where string, args []any) {
	var in []string
	var around [][2]string // each with the folder that it is in, and its name
	for _, place := range places {
		if i := strings.IndexRune(place, utf8.RuneError); i >= 0 {
			if place, _ = lastOfPath(place[:i]); place == "" {
				return "1", nil
			}
		}
		for _, key := range placeKeys(place) {
			in = append(in, key)
			for path := key; path != ""; {
				folder, name := lastOfPath(path)
				around = append(around, [2]string{folder, name})
				path = folder
			}
		}
	}
	return `(folder IN (SELECT f.n FROM json_each(?) place CROSS JOIN folders f ON f.run = ? AND f.path >= place.value AND f.path < place.value || '0'
			AND (f.path = place.value OR f.path > place.value || '/'))
		OR (folder, key) IN (SELECT f.n, place.value ->> 1 FROM json_each(?) place CROSS JOIN folders f ON f.run = ? AND f.path = place.value ->> 0))`, []any{pack(in), run, pack(around), run}
}

// countsGroups counts what the plan shows, and what it would delete, replace and copy at each side.
func (p *plan) countsGroups(tx *sql.Tx) (sides [2]compare.Numbers, err error) {
	n := &p.run.numbers
	n.Groups, n.Bytes, n.Steps.Total = nil, wire.ByteCounts{Done: n.Bytes.Done}, 0
	if err := tx.QueryRow("SELECT count(*) FROM folders WHERE run = ? AND why <> ''", p.run.n).Scan(&n.Look.Unread); err != nil {
		return sides, err
	}
	type part struct {
		group                        compare.Group
		to                           compare.Side
		step                         compare.Step
		files, folders, bytes, steps int64
	}
	// Files are what people count, so a folder does not, but for one that is a question by itself or into which nobody has looked.
	parts, err := list(tx, func(row scanner) (one part, err error) {
		return one, row.Scan(&one.group, &one.to, &one.step, &one.files, &one.folders, &one.bytes, &one.steps)
	}, `SELECT grp, side, step, sum(kind <> 'folder' OR grp IN ('left', 'kind')), sum(CASE
			WHEN kind = 'folder' AND choices = '[]' AND grp IN ('gone', 'only_there') THEN NOT EXISTS (SELECT 1 FROM folders above JOIN folders f ON f.run = above.run AND f.path = CASE above.path WHEN '' THEN '' ELSE above.path || '/' END || key WHERE above.n = folder)
			ELSE 0 END), sum(CASE kind WHEN 'folder' THEN 0 ELSE size END), sum(whole = 0)
		FROM entries WHERE run = ? AND grp <> '' GROUP BY grp, side, step`, p.run.n)
	if err != nil {
		return sides, err
	}
	at := func(side compare.Side) *compare.Numbers {
		if side == compare.A {
			return &sides[0]
		}
		return &sides[1]
	}
	for _, one := range parts {
		i := slices.IndexFunc(n.Groups, func(g wire.GroupCount) bool { return g.Group == string(one.group) && g.To == string(one.to) })
		if i < 0 {
			i, n.Groups = len(n.Groups), append(n.Groups, wire.GroupCount{Group: string(one.group), To: string(one.to)})
		}
		g := &n.Groups[i]
		one.files += one.folders
		g.Files, g.Folders, g.Bytes = g.Files+one.files, g.Folders+one.folders, g.Bytes+one.bytes
		switch one.step {
		case compare.StepNone:
			if one.to != "" {
				g.Undone += one.files
			}
			continue
		case compare.StepRemember, compare.StepForget:
			continue
		case compare.StepDelete:
			at(one.to).Deleted += one.files
		case compare.StepCopy:
			n.Bytes.Total += one.bytes
			at(one.to).Needs += one.bytes
			if one.group != compare.GroupNew && one.group != compare.GroupReturns && one.group != compare.GroupKind {
				at(one.to).Replaced += one.files
			}
		case compare.StepBoth:
			n.Bytes.Total += one.bytes
			sides[0].Needs, sides[1].Needs = sides[0].Needs+one.bytes, sides[1].Needs+one.bytes
		}
		n.Steps.Total += one.steps
	}
	slices.SortFunc(n.Groups, func(a, b wire.GroupCount) int {
		return cmp.Or(cmp.Compare(slices.Index(groups, compare.Group(a.Group)), slices.Index(groups, compare.Group(b.Group))), cmp.Compare(a.To, b.To))
	})
	// A file that was only saved in the last seconds is no proof in a list, and one with an unclear time is read, so these have rows.
	if n.Listed == nil {
		n.Listed = new(n.Look.Equal)
	}
	var settled int64
	err = tx.QueryRow(`SELECT count(*) FROM entries WHERE run = ? AND kind = 'file' AND grp = '' AND a ->> '$.Entry.k' = 'file' AND b ->> '$.Entry.k' = 'file'
		AND line ->> '$.l' IS NULL`, p.run.n).Scan(&settled)
	if err != nil {
		return sides, err
	}
	n.Look.Equal = *n.Listed + settled
	// A file that makes room for a folder goes, too. What is in a folder that makes room has rows of its own.
	for _, side := range p.changing() {
		var files int64
		err := tx.QueryRow("SELECT count(*) FROM entries WHERE run = ? AND grp = 'kind' AND step = 'copy' AND side = ? AND "+string(side)+" ->> '$.Entry.k' <> 'folder'", p.run.n, side).Scan(&files)
		if err != nil {
			return sides, err
		}
		at(side).Deleted += files
	}
	return sides, p.countsEarlier(tx, &sides)
}

// countsEarlier counts what runs without a person have deleted in the last 24 hours.
func (p *plan) countsEarlier(tx *sql.Tx, sides *[2]compare.Numbers) error {
	since := p.Now().Add(-24 * time.Hour).UnixMilli()
	return eachRow(p.ctx, tx, func(row scanner) error {
		var side compare.Side
		var files int64
		if err := row.Scan(&side, &files); err != nil {
			return err
		}
		if side == compare.A {
			sides[0].Earlier = files
		} else {
			sides[1].Earlier = files
		}
		return nil
	}, `SELECT side, count(*) FROM entries e WHERE run IN (SELECT n FROM runs WHERE job = ? AND n < ? AND started_by NOT IN ('person', 'undo') AND coalesce(ended_at, started_at) > ?)
		AND step = 'delete' AND kind <> 'folder' AND (state = 'done' OR EXISTS (SELECT 1 FROM entries w WHERE w.n = e.whole AND w.state = 'done')) GROUP BY side`, p.job.n, p.run.n, since)
}

// countsFiles finds out what has become of the files that a side had at the last run.
func (p *plan) countsFiles(tx *sql.Tx, side compare.Side, n *compare.Numbers) error {
	shift := time.Duration(0)
	if c := p.run.clocks[""]; c != nil {
		clock := &c.A
		if side == compare.B {
			clock = &c.B
		}
		shift = clock.Times(true).Shift
	}
	col := string(side)
	// A row of this group says enough about the other side by itself, and it is the one of which there are many when a million files are gone.
	const justGone = `grp = 'gone' AND kind = 'file'`
	// Only what has a line that counts. A file that has got another name is still there.
	const known = `line IS NOT NULL AND line ->> '$.k' = 'file' AND line ->> '$.l' IS NULL`
	const isAway = `grp = '' AND step = 'none' AND trace IS NOT NULL`
	isHere := `coalesce(` + col + ` ->> '$.State', 0) IN (1, 2) AND ` + col + ` ->> '$.Entry.k' = 'file'` // Known and Changed

	// Files that are not there any more, by the folder in which they were, and those of which only the memory still knows, because a rule leaves
	// them out now.
	missing, out := map[string]int64{}, map[string]int64{}
	err := tx.QueryRow(`SELECT coalesce(sum(isChanged), 0), coalesce(sum(isChanged AND CAST(now AS INTEGER) - ? < CAST(old AS INTEGER)), 0) FROM (
			SELECT `+col+` ->> '$.State' = 2 AS isChanged, `+col+` ->> '$.Entry.t' AS now, line ->> '$.`+col+`.t' AS old FROM entries WHERE run = ? AND NOT (`+justGone+`) AND `+known+` AND `+isHere+`)`, int64(shift/time.Second), p.run.n).Scan(&n.Changed, &n.Older)
	if err != nil {
		return err
	}
	err = eachRow(p.ctx, tx, func(row scanner) error {
		var path string
		var files int64
		var isOut bool
		err := row.Scan(&path, &isOut, &files)
		if isOut {
			out[path] += files
		} else {
			missing[path] += files
		}
		return err
	}, "SELECT (SELECT path FROM folders WHERE n = folder), a IS NULL AND b IS NULL, count(*) FROM entries WHERE run = ? AND CASE WHEN "+justGone+" THEN side <> ? ELSE "+known+" AND NOT ("+isHere+") AND NOT ("+isAway+") END GROUP BY folder, a IS NULL AND b IS NULL", p.run.n, side)
	if err != nil {
		return err
	}
	leavesOut, err := compare.Patterns(p.run.jobAs.LeaveOut, p.run.jobAs.WithSystemFiles)
	if err != nil {
		return err
	}
	// Folders that nobody has read are gone at both sides, or not read because nothing in them can change.
	unread := map[string]int64{}
	err = eachRow(p.ctx, tx, func(row scanner) error {
		var path string
		var files int64
		err := row.Scan(&path, &files)
		if leavesOut(path, true) == compare.In {
			unread[path] = files
		} else {
			out[path] += files
		}
		return err
	}, "SELECT folder, files FROM memory WHERE job = ? AND files > 0 AND NOT EXISTS (SELECT 1 FROM folders WHERE run = ? AND path = folder AND state = 'read')", p.job.n, p.run.n)
	if err != nil {
		return err
	}
	if err := tx.QueryRow("SELECT coalesce(sum(files), 0) FROM memory WHERE job = ? AND EXISTS (SELECT 1 FROM folders WHERE run = ? AND path = folder AND state = 'read')", p.job.n, p.run.n).Scan(&n.Before); err != nil {
		return err
	}
	for path, files := range out {
		if _, isUnread := unread[path]; !isUnread && leavesOut(path, true) == compare.In {
			n.Before -= files
		}
	}
	for _, place := range p.elsewhere(side) { // no line counts there
		for _, key := range placeKeys(place) {
			var files int64
			query, args := "SELECT coalesce(sum(files), 0) FROM memory WHERE job = ? AND EXISTS (SELECT 1 FROM folders WHERE run = ? AND path = folder AND state = 'read')", []any{p.job.n, p.run.n}
			if key != "" {
				query, args = query+" AND "+below("folder"), append(args, belowArgs(key)...)
			}
			err := tx.QueryRow(query, args...).Scan(&files)
			if err != nil {
				return err
			}
			n.Before = max(0, n.Before-files)
			for path := range unread {
				if isAtOrBelow(path, []string{key}) {
					delete(unread, path)
				}
			}
		}
	}
	n.Still = n.Before
	for _, files := range missing {
		n.Still -= files
	}
	n.Still = max(0, n.Still)
	for path, files := range unread {
		n.Before += files
		missing[path] += files
	}
	if n.Still > 0 && n.Before > n.Still {
		return p.findsEmptied(tx, side, n, withAbove(missing), withAbove(out))
	}
	return nil
}

// withAbove counts the files of each folder also in all of those around it.
func withAbove(files map[string]int64) map[string]int64 {
	all := map[string]int64{}
	for path, n := range files {
		for path != "" {
			all[path] += n
			path = path[:max(0, strings.LastIndexByte(path, '/'))]
		}
	}
	return all
}

// findsEmptied finds the highest folders which are still there and have none of the files of the last run, if the other side would lose some of
// these.
func (p *plan) findsEmptied(tx *sql.Tx, side compare.Side, n *compare.Numbers, missing, out map[string]int64) error {
	paths := make([]string, 0, len(missing))
	for path, files := range missing {
		if files > 0 {
			paths = append(paths, path)
		}
	}
	slices.SortFunc(paths, func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.Count(a, "/"), strings.Count(b, "/")), cmp.Compare(a, b))
	})
	isTop := map[string]bool{}
	for _, path := range paths {
		if hasAbove(isTop, path) {
			continue
		}
		var had int64
		var at sql.NullString
		if err := tx.QueryRow("SELECT coalesce(sum(files), 0) FROM memory WHERE job = ? AND "+below("folder"), append([]any{p.job.n}, belowArgs(path)...)...).Scan(&had); err != nil {
			return err
		}
		if had -= out[path]; had != missing[path] {
			continue
		}
		err := tx.QueryRow("SELECT "+string(side)+"_path FROM folders WHERE run = ? AND path = ?", p.run.n, path).Scan(&at)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if !at.Valid {
			continue
		}
		var loses bool
		err = tx.QueryRow("SELECT EXISTS (SELECT 1 FROM entries WHERE folder IN (SELECT n FROM folders WHERE run = ? AND "+below("path")+") AND state = 'open' AND side = ? AND "+deletes+")", append(append([]any{p.run.n}, belowArgs(path)...), otherSide(side))...).Scan(&loses)
		if err != nil {
			return err
		}
		if loses {
			if n.Emptied == nil {
				n.Emptied = map[string]int64{}
			}
			isTop[path], n.Emptied[string([]rune(p.inSide(side, at.String)))] = true, had // as it comes back from the database, see inPlaces
		}
	}
	return nil
}

// countsAsHeld is for the start of a plan: somebody has just said which brakes shall hold.
func (s *Service) countsAsHeld(tx *sql.Tx, run int64) error {
	p, err := s.planOf(tx, run)
	if err != nil {
		return err
	}
	if err := p.countsHeld(tx); err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE runs SET numbers = ? WHERE n = ?", pack(p.run.numbers), run)
	return err
}

// countsHeld counts the steps as undone that a brake holds back: those to which somebody has said so, and all of them in a run without a person.
func (p *plan) countsHeld(tx *sql.Tx) error {
	var held []wire.Brake
	for _, b := range p.run.brakes {
		if b.Answer == answerHold || b.Answer != answerAccept && p.run.isUnseen() {
			held = append(held, b.Brake)
		}
	}
	if len(held) == 0 {
		return nil
	}
	where, args := holdBack(p.run.n, held)
	return eachRow(p.ctx, tx, func(row scanner) error {
		var group, to string
		var files int64
		err := row.Scan(&group, &to, &files)
		for i := range p.run.numbers.Groups {
			if g := &p.run.numbers.Groups[i]; g.Group == group && g.To == to {
				g.Undone += files
			}
		}
		return err
	}, "SELECT grp, side, sum(kind <> 'folder' OR grp = 'kind') FROM entries WHERE run = ? AND state = 'open' AND "+acts+" AND "+where+" GROUP BY grp, side", append([]any{p.run.n}, args...)...)
}
