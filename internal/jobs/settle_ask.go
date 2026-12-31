package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the parts of settling that look for other names of a file, and for places at which nothing may be changed. They ask servers, so
// nothing of it can happen in a transaction, and a choice changes nothing in it.

// canGo is for entries with something at a side that could be deleted, replaced or renamed there, also if that happens only when somebody chooses it. In
// ModeCopy nobody can say anything about what is in a folder that has the place of a file, but it goes with that. No other folder that only B has is read
// then.
const canGo = `state = 'open' AND grp IN ('changed', 'older', 'other_changed', 'unclear', 'conflict', 'kind', 'gone', 'only_there')
	AND (choices <> '[]' OR grp IN ('gone', 'only_there') AND EXISTS (SELECT 1 FROM folders WHERE n = entries.folder AND a_path IS NULL))`

// changesSide is for entries with which something could happen at a side, or if somebody chooses that.
const changesSide = `state = 'open' AND grp NOT IN ('', 'left') AND side IN (?, '')`

// findsExposed leaves alone what is in an encrypted folder without leading through it. The side itself is no such folder, see mayStillBe, but one can be
// anywhere in it. What came there would not be encrypted, so everybody could read it who can read that folder, and each of these steps is refused. And the
// names in it say nothing: all of its files look as if only this side had them, and a mirror would delete one after the other, although the folder itself
// stays. It comes before the renames, so a file that has moved into such a folder keeps its old name, too.
func (p *plan) findsExposed(ctx context.Context) error {
	for _, side := range p.changing() {
		holds := func(folder string) (is bool, err error) {
			err = p.asks(ctx, side, func(context.Context) error {
				all, err := p.Files.Holds(p.at(side, folder), time.Time{})
				is = len(all) > 0
				return err
			})
			return is, err
		}
		var on []string
		err := p.asks(ctx, side, func(context.Context) (err error) { // unlike the others, this one says so if the store is locked, and then the run waits
			on, err = p.Files.BuiltOn(p.job.side(side))
			return err
		})
		if err != nil {
			return err
		}
		if len(on) == 0 {
			continue
		}
		if is, err := holds(p.job.side(side).Path); err != nil {
			return err
		} else if !is {
			continue
		}
		type place struct {
			n    int64
			path string
		}
		var folders []place
		err = p.DB.Read(ctx, func(tx *sql.Tx) error {
			all, err := list(tx, scanOne[int64], "SELECT DISTINCT folder FROM entries WHERE run = ? AND "+changesSide, p.run.n, side)
			for i := 0; i < len(all) && err == nil; i++ {
				one := place{n: all[i]}
				one.path, err = p.wouldBe(tx, one.n, side)
				folders = append(folders, one)
			}
			return err
		})
		if err != nil {
			return err
		}
		for _, folder := range folders {
			if err := p.leavesExposed(ctx, side, folder.n, folder.path, holds); err != nil {
				return err
			}
		}
	}
	return nil
}

// leavesExposed is findsExposed for one folder.
func (p *plan) leavesExposed(ctx context.Context, side compare.Side, folder int64, path string, holds func(folder string) (bool, error)) error {
	why := func(path string, kind wire.EntryKind) (string, error) {
		err := p.Files.Exposes(p.at(side, path), kind, time.Time{})
		if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeBadRequest {
			return e.Message, nil
		}
		return "", err
	}
	all, err := why(path, wire.Folder)
	if err != nil {
		return err
	}
	if all == "" { // an encrypted folder can also be only a name so far, and a file of the other side has it
		if is, err := holds(path); err != nil || !is {
			return err
		}
	}
	var rows []entry
	err = p.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		rows, err = list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE folder = ? AND "+changesSide, folder, side)
		return err
	})
	if err != nil {
		return err
	}
	reasons := map[int]string{}
	for i := range rows {
		reason := all
		if from := rows[i].on(otherSide(side)).Entry; reason == "" && from != nil && from.Kind == wire.File {
			if reason, err = why(joined(path, lastName(from)), wire.File); err != nil {
				return err
			}
		}
		if reason != "" {
			reasons[i] = reason
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	return p.DB.Write(ctx, func(tx *sql.Tx) error {
		for i, reason := range reasons {
			has := side // only a side that has something can say why
			if rows[i].on(side).Entry == nil {
				has = otherSide(side)
			}
			if err := p.leaves(tx, &rows[i], has, reason); err != nil {
				return err
			}
		}
		return nil
	})
}

// keepsUnclearNames is about names of one side that are one name for the other. One of them can be the new name of a file that is gone, and the row
// of all of them has only one trace. The file under its old name is perhaps the last copy at the other side, so it stays.
func (p *plan) keepsUnclearNames(ctx context.Context) error {
	return p.DB.Write(ctx, func(tx *sql.Tx) error {
		rows, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE run = ? AND grp = 'left' AND (a ->> '$.Others' IS NOT NULL OR b ->> '$.Others' IS NOT NULL)", p.run.n)
		if err != nil {
			return err
		}
		for i := range rows {
			for _, to := range p.changing() {
				side := otherSide(to)
				found := rows[i].on(side)
				if len(found.Others) == 0 {
					continue
				}
				for _, one := range append(found.Others, *cmp.Or(found.Entry, &compare.Saved{})) {
					trace := compare.Trace(compare.Print{Size: one.Size, Time: one.Time, Stamp: one.Stamp})
					if trace == "" || one.Kind != wire.File {
						continue
					}
					gone, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE run = ? AND trace = ? AND grp IN ('gone', 'only_there') AND side = ? AND kind = 'file'", p.run.n, []byte(trace), to)
					for j := 0; j < len(gone) && err == nil; j++ {
						err = p.leaves(tx, &gone[j], to, fmt.Sprintf("it can be the last copy of “%s”, which cannot be copied to this side", p.inSide(side, string(one.Path))))
					}
					if err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// findsPairs finds the traces of exactly one file that is gone and one that is new. Whether that is a new name comes later: the links on the way to
// both have to be known before. If the server has said at the last rename that it cannot do it, there are none: each run would plan the same again, and
// the file would never get to its new name.
func (p *plan) findsPairs(ctx context.Context) error {
	return p.DB.Read(ctx, func(tx *sql.Tx) error {
		var isRefused bool
		err := tx.QueryRow(`SELECT coalesce(result ->> '$.error.code', '') = ? FROM entries WHERE run IN (SELECT n FROM runs WHERE job = ? AND n < ?)
			AND step = 'move' AND state IN ('done', 'failed') ORDER BY run DESC, state LIMIT 1`, wire.CodeCannotMove, p.job.n, p.run.n).Scan(&isRefused)
		if isRefused || err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		pairs, err := list(tx, func(row scanner) (pair [2]int64, err error) { return pair, row.Scan(&pair[0], &pair[1]) },
			"SELECT min(n), max(n) FROM entries WHERE run = ? AND trace IS NOT NULL GROUP BY trace HAVING count(*) = 2", p.run.n)
		if err != nil {
			return err
		}
		groups, err := tx.Prepare("SELECT grp FROM entries WHERE n = ?")
		if err != nil {
			return err
		}
		defer groups.Close()
		for _, pair := range pairs {
			var one, other compare.Group
			if err := errors.Join(groups.QueryRow(pair[0]).Scan(&one), groups.QueryRow(pair[1]).Scan(&other)); err != nil {
				return err
			}
			isNew := func(g compare.Group) bool { return g == compare.GroupNew || g == compare.GroupReturns }
			switch {
			case one == compare.GroupGone && isNew(other):
				p.pairs = append(p.pairs, pair)
			case other == compare.GroupGone && isNew(one):
				p.pairs = append(p.pairs, [2]int64{pair[1], pair[0]})
			}
		}
		return nil
	})
}

// onTheWay is a folder behind which something could change.
type onTheWay struct {
	n, above int64
	depth    int
	path     string // as the side writes it, in its connection
	child    string // the name of something in it, see queue.Files.IsLink
}

// findsLinks asks for each folder on the way to something that could go whether it is a link, from the top down. What is behind one is left alone,
// because with it the folder would change to which the link leads.
func (p *plan) findsLinks(ctx context.Context) error {
	for _, side := range p.changing() {
		levels, err := p.waysOf(ctx, side)
		if err != nil {
			return err
		}
		for _, level := range levels {
			whys := make([]string, len(level))
			err := inParallel(ctx, len(level), 4, func(ctx context.Context, i int) (err error) {
				if whys[i] = p.behind[behindLink{level[i].above, side}]; whys[i] == "" {
					whys[i], err = p.whyBehind(ctx, side, level[i])
				}
				return err
			})
			if err != nil {
				return err
			}
			for i, why := range whys {
				if why != "" {
					p.behind[behindLink{level[i].n, side}] = why
				}
			}
		}
	}
	for at, why := range p.behind {
		err := p.DB.Write(ctx, func(tx *sql.Tx) error {
			rows, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE folder = ? AND "+canGo+" AND side IN (?, '') AND "+string(at.side)+" IS NOT NULL", at.folder, at.side)
			for i := 0; i < len(rows) && err == nil; i++ {
				err = p.leaves(tx, &rows[i], at.side, why)
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// leaves takes the step of an entry for good, whatever somebody chooses.
func (p *plan) leaves(tx *sql.Tx, e *entry, side compare.Side, why string) error {
	e.on(side).Why = why
	p.takes(e, compare.Decision{Group: compare.GroupLeft, Step: compare.StepNone})
	return saveDecision(tx, e, true)
}

// untold begins the reason of what is left because a server has not answered. It is no quality of the entry, so it is something for a person, see
// waitsForSomebody.
const untold = "nobody can tell whether"

func (p *plan) whyBehind(ctx context.Context, side compare.Side, f onTheWay) (string, error) {
	isLink := false
	err := p.asks(ctx, side, func(ctx context.Context) (err error) {
		isLink, err = p.Files.IsLink(ctx, p.at(side, f.path), f.child)
		return err
	})
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return "", nil // it has changed since the look, and the step finds that out
	case err != nil:
		return fmt.Sprintf(untold+" “%s” is a link, and nothing is changed behind one", p.inSide(side, f.path)), nil
	case isLink:
		return fmt.Sprintf("it is behind the link “%s”, and nothing is changed behind one", p.inSide(side, f.path)), nil
	}
	return "", nil
}

// waysOf returns the folders of a side on the way to what could go there, and to the old and the new places of renames, by their depth. The sides themselves
// are not among them: somebody has chosen those.
func (p *plan) waysOf(ctx context.Context, side compare.Side) (levels [][]onTheWay, err error) {
	column := string(side)
	err = p.DB.Read(ctx, func(tx *sql.Tx) error {
		folders, err := list(tx, scanOne[int64], "SELECT DISTINCT folder FROM entries WHERE run = ? AND "+canGo+" AND side IN (?, '') AND "+column+" IS NOT NULL", p.run.n, side)
		if err != nil {
			return err
		}
		read, err := tx.Prepare("SELECT above, depth, " + column + "_path FROM folders WHERE n = ?")
		if err != nil {
			return err
		}
		defer read.Close()
		inside, err := tx.Prepare("SELECT " + column + " FROM entries WHERE folder = ? AND " + column + " ->> '$.Entry.k' IS NOT NULL LIMIT 1") // a name that is gone tells nothing
		if err != nil {
			return err
		}
		defer inside.Close()
		for _, pair := range p.pairs {
			for _, n := range pair {
				var folder int64
				if err := tx.QueryRow("SELECT folder FROM entries WHERE n = ?", n).Scan(&folder); err != nil {
					return err
				}
				folders = append(folders, folder)
			}
		}
		seen := map[int64]bool{}
		for _, n := range folders {
			child := ""
			for n != 0 && !seen[n] {
				seen[n] = true
				f := onTheWay{n: n, child: child}
				var path sql.NullString
				if err := read.QueryRow(n).Scan(&f.above, &f.depth, &path); err != nil {
					return err
				}
				if n = f.above; !path.Valid || f.above == 0 {
					continue // nobody has made it yet
				}
				if f.path, child = path.String, path.String[strings.LastIndexByte(path.String, '/')+1:]; f.child == "" {
					var found sql.NullString
					err := inside.QueryRow(f.n).Scan(&found)
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return err
					}
					var is compare.Found
					if err := damaged(unpackNull(found, &is)); err != nil {
						return err
					}
					if is.Entry != nil {
						f.child = lastName(is.Entry)
					}
				}
				for len(levels) <= f.depth {
					levels = append(levels, nil)
				}
				levels[f.depth] = append(levels[f.depth], f)
			}
		}
		return nil
	})
	return levels, err
}

// findsRenames makes one rename of a file that is gone and one that is new, if they are the same one. See "Files that got another name" in the
// design.
func (p *plan) findsRenames(ctx context.Context) error {
	type rename struct {
		from, to entry
		time     *instant // if only that and the size say it
	}
	times, err := p.timesOfPairs(ctx)
	if err != nil {
		return err
	}
	below := map[int64]bool{} // folders in one that is perhaps in the way of a file
	for len(p.pairs) > 0 {
		pairs := p.pairs[:min(len(p.pairs), atOnce/5)]
		p.pairs = p.pairs[len(pairs):]
		var found []rename
		err := p.DB.Read(ctx, func(tx *sql.Tx) error {
			for _, pair := range pairs {
				from, err1 := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", pair[0]))
				to, err2 := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", pair[1]))
				if err := errors.Join(err1, err2); err != nil {
					return err
				}
				side := otherSide(to.to) // at which it has another name
				line, had := from.knownPrint(side)
				switch {
				case from.group != compare.GroupGone || to.group != compare.GroupNew && to.group != compare.GroupReturns || to.step != compare.StepCopy:
					continue
				case !had || from.on(side).State != compare.Gone || from.on(to.to).State != compare.Known || to.hasLine() || to.on(side).State != compare.New || kindOf(to.on(side)) != wire.File:
					continue
				}
				isBehind, err := p.isBehindLink(tx, to.to, from.folder, to.folder)
				if err != nil {
					return err
				}
				if isBehind {
					continue // a copy can go there, but no rename
				}
				one := rename{from: from, to: to}
				if line.Stamp == "" {
					if len(p.elsewhere(side)) > 0 {
						continue // nobody knows the times of all its files
					}
					one.time = instantOf(line.Time)
				}
				if can, err := p.canMove(tx, &from, &to, below); err != nil {
					return err
				} else if can {
					found = append(found, one)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, side := range p.changing() {
			side = otherSide(side)
			err := p.DB.Write(ctx, func(tx *sql.Tx) error {
				for _, one := range found {
					if otherSide(one.to.to) != side {
						continue
					}
					line, _ := one.from.knownPrint(side)
					then := string(one.from.line.NameA)
					if side == compare.B {
						then = string(cmp.Or(string(one.from.line.NameB), then))
					}
					others := int64(0)
					if one.time != nil { // the old name is in the memory, and the new one in a row
						others = max(0, times[side][*one.time]-2)
					}
					if !compare.Renamed(line, then, lastName(one.to.on(side).Entry), others) {
						continue
					}
					to := one.to.to
					p.takes(&one.from, compare.Decision{Step: compare.StepNone})
					p.takes(&one.to, compare.Decision{Group: compare.GroupMoved, Step: compare.StepMove, To: to, Choices: []compare.Choice{compare.ChoiceDo, compare.ChoiceLeave, compare.ChoiceNever}})
					one.to.other = one.from.n
					if err := errors.Join(saveDecision(tx, &one.from, false), saveDecision(tx, &one.to, false)); err != nil {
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
	return nil
}

// isBehindLink reports whether one of some folders is a link at a side, or behind one, also if nobody has made it there yet.
func (p *plan) isBehindLink(tx *sql.Tx, side compare.Side, folders ...int64) (bool, error) {
	for _, n := range folders {
		for n != 0 && len(p.behind) > 0 {
			if p.behind[behindLink{n, side}] != "" {
				return true, nil
			}
			if err := tx.QueryRow(aboveOf, n).Scan(&n); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

// canMove reports whether one rename can bring a file to its new name, and whether nothing around it is another thing at each side.
func (p *plan) canMove(tx *sql.Tx, from, to *entry, below map[int64]bool) (bool, error) {
	for _, folder := range []int64{from.folder, to.folder} {
		is, err := p.isBelowKind(tx, folder, below)
		if err != nil || is {
			return false, err
		}
	}
	folder, err := p.wouldBe(tx, to.folder, to.to)
	if err != nil {
		return false, err
	}
	old := string(from.on(to.to).Entry.Path)
	_, _, can := p.Files.Meet(p.at(to.to, old), p.at(to.to, folder))
	return can && p.diskAt(to.to, old) == p.diskAt(to.to, folder), nil
}

// diskAt returns the place in a side at which the disk is mounted that has a path, or "" for that of the side itself.
func (p *plan) diskAt(side compare.Side, path string) (inside string) {
	is := p.run.aIs
	if side == compare.B {
		is = p.run.bIs
	}
	if is == nil {
		return ""
	}
	path = p.inSide(side, path)
	for _, d := range is.Disks {
		if len(d.Inside) > len(inside) && (path == d.Inside || strings.HasPrefix(path, d.Inside+"/")) {
			inside = d.Inside
		}
	}
	return inside
}

// isBelowKind reports whether a folder is, at one side, in the place of a file of the other one.
func (p *plan) isBelowKind(tx *sql.Tx, folder int64, known map[int64]bool) (is bool, err error) {
	if folder == 0 {
		return false, nil
	}
	if is, isKnown := known[folder]; isKnown {
		return is, nil
	}
	f, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", folder))
	if err != nil {
		return false, err
	}
	e, err := p.rowOf(tx, &f)
	if err != nil {
		return false, err
	}
	if is = e != nil && e.isKind(); !is {
		is, err = p.isBelowKind(tx, f.above, known)
	}
	known[folder] = is
	return is, err
}

// wouldBe returns the path of a folder at a side, or the one that it gets there.
func (p *plan) wouldBe(tx *sql.Tx, folder int64, side compare.Side) (string, error) {
	f, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", folder))
	if err != nil {
		return "", err
	}
	if path := f.at(side); path != nil {
		return *path, nil
	}
	if f.above == 0 || f.at(otherSide(side)) == nil {
		return p.job.side(side).Path, nil
	}
	above, err := p.wouldBe(tx, f.above, side)
	path := *f.at(otherSide(side))
	return strings.TrimPrefix(above+"/"+path[strings.LastIndexByte(path, '/')+1:], "/"), err
}

// instant is a time as the key of a map.
type instant struct {
	seconds     int64
	nanoseconds int
}

func instantOf(t *compare.Moment) *instant {
	if t == nil {
		return nil
	}
	return &instant{t.Unix(), t.Nanosecond()}
}

// timesOfPairs counts how many files of a side have each of the times by which one of p.pairs could be one file, now or in the memory. It reads all of
// both, so it does that once for all pairs: a folder with a million files can have another name.
func (p *plan) timesOfPairs(ctx context.Context) (times map[compare.Side]map[instant]int64, err error) {
	times = map[compare.Side]map[instant]int64{compare.A: {}, compare.B: {}}
	err = p.DB.Read(ctx, func(tx *sql.Tx) error {
		read, err := tx.Prepare("SELECT one.line, other.side FROM entries one, entries other WHERE one.n = ? AND other.n = ?")
		if err != nil {
			return err
		}
		defer read.Close()
		for _, pair := range p.pairs {
			var line sql.NullString
			var to compare.Side
			if err := read.QueryRow(pair[0], pair[1]).Scan(&line, &to); err != nil {
				return err
			}
			var e entry
			if err := damaged(unpackNull(line, &e.line)); err != nil {
				return err
			}
			if print, had := e.knownPrint(otherSide(to)); had && print.Stamp == "" && print.Time != nil {
				times[otherSide(to)][*instantOf(print.Time)] = 0
			}
		}
		return nil
	})
	for side, some := range times {
		if err == nil {
			err = p.countsTimes(ctx, side, some)
		}
	}
	return times, err
}

// countsTimes counts how many files of a side have each of some times, now or in the memory.
func (p *plan) countsTimes(ctx context.Context, side compare.Side, times map[instant]int64) error {
	if len(times) == 0 {
		return nil
	}
	counts := func(t *compare.Moment) {
		if t == nil {
			return
		}
		if n, isAsked := times[*instantOf(t)]; isAsked {
			times[*instantOf(t)] = n + 1
		}
	}
	return p.DB.Read(ctx, func(tx *sql.Tx) error {
		err := eachRow(ctx, tx, func(row scanner) error {
			var packed []byte
			if err := row.Scan(&packed); err != nil {
				return err
			}
			lines, err := unpackLines(packed)
			for _, line := range lines {
				if print := line.A; side == compare.A && !line.OnlyB {
					counts(print.Time)
				}
				if print := line.B; side == compare.B && !line.OnlyA {
					counts(print.Time)
				}
			}
			return err
		}, "SELECT lines FROM memory WHERE job = ?", p.job.n)
		if err != nil {
			return err
		}
		return eachRow(ctx, tx, func(row scanner) error {
			var text sql.NullString
			if err := row.Scan(&text); err != nil {
				return err
			}
			var found compare.Found
			if err := damaged(unpackNull(text, &found)); err != nil {
				return err
			}
			if found.Entry != nil && found.Entry.Kind != wire.Folder {
				counts(found.Entry.Time)
			}
			for _, other := range found.Others {
				counts(other.Time)
			}
			return nil
		}, "SELECT "+string(side)+" FROM entries WHERE run = ? AND "+string(side)+" IS NOT NULL", p.run.n)
	})
}

// going is a folder of a side that could go as a whole.
type going struct {
	n    int64
	path string // the key
	at   string // in the connection of the side
}

// findsBuiltOn finds the folders in which a connection has its own folder, or in which another disk is mounted. They stay, and what is in them goes
// one by one. The store of the connections is asked for all of them at once, and only if it names one, again for some of them.
func (p *plan) findsBuiltOn(ctx context.Context) error {
	for _, side := range p.changing() {
		var tops []going
		err := p.DB.Read(ctx, func(tx *sql.Tx) (err error) {
			isTop := map[string]bool{}
			for depth := 0; err == nil; depth++ {
				var deeper bool
				if err = tx.QueryRow("SELECT EXISTS (SELECT 1 FROM folders WHERE run = ? AND depth >= ?)", p.run.n, depth).Scan(&deeper); err != nil || !deeper {
					break
				}
				var all []going
				all, err = p.goingFrom(tx, side, "f.run = ? AND f.depth = ?", p.run.n, depth)
				for _, one := range all {
					if !hasAbove(isTop, one.path) {
						isTop[one.path] = true
						tops = append(tops, one)
					}
				}
			}
			return err
		})
		if err != nil {
			return err
		}
		if err := p.asksBuiltOn(ctx, side, tops); err != nil {
			return err
		}
	}
	return nil
}

// hasAbove reports whether a folder around a path is one of some.
func hasAbove(some map[string]bool, path string) bool {
	for i := len(path) - 1; i > 0; i-- {
		if path[i] == '/' && some[path[:i]] {
			return true
		}
	}
	return false
}

func (p *plan) goingFrom(tx *sql.Tx, side compare.Side, where string, args ...any) ([]going, error) {
	column := "e." + string(side)
	return list(tx, func(row scanner) (one going, err error) {
		var folder, key string
		var text sql.NullString
		if err = row.Scan(&one.n, &folder, &key, &text); err != nil {
			return one, err
		}
		var found compare.Found
		if err = damaged(unpackNull(text, &found)); err == nil && found.Entry != nil {
			one.path, one.at = joined(folder, key), string(found.Entry.Path)
		}
		return one, err
	}, "SELECT e.n, f.path, e.key, "+column+" FROM folders f JOIN entries e ON e.folder = f.n WHERE "+where+" AND e.grp IN ('gone', 'only_there', 'kind') AND e.choices <> '[]' AND e.side IN ('"+string(side)+"', '') AND "+column+" ->> '$.Entry.k' = 'folder'", args...)
}

func (p *plan) asksBuiltOn(ctx context.Context, side compare.Side, all []going) error {
	if len(all) == 0 {
		return nil
	}
	is := p.run.aIs
	if side == compare.B {
		is = p.run.bIs
	}
	hasDisk := func(one going) bool {
		if is == nil {
			return false
		}
		return slices.ContainsFunc(is.Disks, func(d queue.Disk) bool {
			at := strings.TrimPrefix(p.job.side(side).Path+"/"+d.Inside, "/")
			return d.Inside != "" && (at == one.at || strings.HasPrefix(at, one.at+"/"))
		})
	}
	why := "another disk is mounted at it or in it"
	if !slices.ContainsFunc(all, hasDisk) {
		places := make([]wire.Location, len(all))
		for i, one := range all {
			places[i] = p.at(side, one.at)
		}
		var on []string
		err := p.asks(ctx, side, func(context.Context) (err error) { // a locked store is one more reason to wait
			on, err = p.Files.BuiltOn(places...)
			return err
		})
		if err != nil || len(on) == 0 {
			return err
		}
		why = fmt.Sprintf("the connection “%s” is built on it or on something in it", p.Files.Label(on[0]))
	}
	if half := len(all) / 2; half > 0 {
		return errors.Join(p.asksBuiltOn(ctx, side, all[:half]), p.asksBuiltOn(ctx, side, all[half:]))
	}
	var below []going
	err := p.DB.Write(ctx, func(tx *sql.Tx) error {
		e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", all[0].n))
		if err != nil {
			return err
		}
		if err = p.leaves(tx, &e, side, why); err == nil {
			below, err = p.goingFrom(tx, side, "f.run = ? AND f.path = ?", p.run.n, all[0].path)
		}
		return err
	})
	if err != nil {
		return err
	}
	return p.asksBuiltOn(ctx, side, below)
}
