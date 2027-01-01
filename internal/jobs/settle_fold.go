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

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file decides the folders, from the deepest up, and what follows from one entry for others. It asks nobody, so a choice can do it in its
// transaction.
//
// A folder that both sides have needs no row, and nothing in it matters for the folders around it: they are at both sides, too. So folders.inside is
// only complete for a folder that one of the sides does not have as a folder.

// folderish is for rows that can only be decided together with what is in the folder.
const folderish = `(kind = 'folder' OR grp = 'kind' OR grp IN ('conflict', 'left') AND (coalesce(a ->> '$.Entry.k', '') = 'folder' OR coalesce(b ->> '$.Entry.k', '') = 'folder'))`

// The step and the side of an entry that is no folder by its choice.
const (
	wishedStep = `CASE choice WHEN 'do' THEN CASE WHEN grp IN ('gone', 'only_there') THEN 'delete' WHEN other <> 0 THEN 'move' ELSE 'copy' END
		WHEN 'a' THEN 'copy' WHEN 'b' THEN 'copy' WHEN 'both' THEN 'both' WHEN 'same' THEN 'remember' ELSE 'none' END`
	wishedSide = `CASE WHEN choice = 'do' THEN CASE side WHEN '' THEN 'b' ELSE side END WHEN choice = 'a' THEN 'b' WHEN choice = 'b' THEN 'a'
		WHEN choice IN ('both', 'same') OR choices LIKE '[""%' THEN '' ELSE side END`
)

// acts is for rows that would change something.
const acts = `step IN ('copy', 'move', 'delete', 'both')`

// area is one folder, or it and everything below.
type area struct {
	folder int64  // only this one, or 0
	path   string // the key; "" is everything
}

// where is a condition on the table entries.
func (a area) where(run int64) (string, []any) {
	switch {
	case a.folder != 0:
		return "folder = ?", []any{a.folder}
	case a.path == "":
		return "run = ?", []any{run}
	}
	return "folder IN (SELECT n FROM folders WHERE run = ? AND " + below("path") + ")", append([]any{run}, belowArgs(a.path)...)
}

// rowOf returns the row of a folder in the one above, or nil if both sides have it as at the last run.
func (p *plan) rowOf(tx *sql.Tx, f *folder) (*entry, error) {
	e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE folder = ? AND key = ?", f.above, f.path[strings.LastIndexByte(f.path, '/')+1:]))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &e, err
}

// foldsAll decides all folders. Each level is some transactions, and what follows from it is one.
func (p *plan) foldsAll(ctx context.Context) error {
	everything := []area{{}}
	var deepest sql.NullInt64
	err := p.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := p.follows(tx, everything, false)
		return errors.Join(err, tx.QueryRow("SELECT max(depth) FROM folders WHERE run = ?", p.run.n).Scan(&deepest))
	})
	if err != nil {
		return err
	}
	var halted []area
	for depth := deepest.Int64; depth >= 0; depth-- {
		for after, isLast := int64(0), false; !isLast; {
			err := p.DB.Write(ctx, func(tx *sql.Tx) error {
				folders, err := list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ? AND depth = ? AND n > ? ORDER BY n LIMIT ?", p.run.n, depth, after, atOnce/10)
				for i := 0; i < len(folders) && err == nil; i++ {
					var more []area
					more, err = p.fold(tx, &folders[i])
					halted, after = append(halted, more...), folders[i].n
				}
				isLast = len(folders) == 0
				return err
			})
			if err != nil {
				return err
			}
		}
	}
	var tops []going
	err = p.DB.Write(ctx, func(tx *sql.Tx) error {
		if err := p.again(tx, map[int64]bool{}, halted, false); err != nil {
			return err
		}
		tops, err = p.topsIn(tx, "")
		return err
	})
	for len(tops) > 0 && err == nil {
		some := tops[:min(len(tops), atOnce/25)]
		tops = tops[len(some):]
		err = p.DB.Write(ctx, func(tx *sql.Tx) error { return p.takeAlong(tx, some) })
	}
	return err
}

// mostSettledApart is from how many folders on all of them are settled.
const mostSettledApart = 1000

// isNotSettled is for rows whose step is not yet that of their choice.
const isNotSettled = `state = 'open' AND choices <> '[]' AND (whole < 0 AND choice <> '' OR CASE WHEN ` + folderish + ` THEN choice IN ('leave', 'never') AND step <> 'none' OR choice = 'do' AND step = 'none' OR choice IN ('', 'same', 'read') AND ` + acts +
	` ELSE step <> ` + wishedStep + ` OR side <> ` + wishedSide + ` END)`

// resettle comes after a choice for something in a folder, in its transaction: it settles this folder and those around it again, up to the root,
// and with them the numbers and the brakes. The entries themselves have their choice already. A choice for a folder is one for everything that is
// in it now.
//
// All choices of the transaction count at once, wherever they are, because to count a plan of a million rows takes a second. So it can be called
// for each folder of many, and if everything around a folder is settled already, it does nothing. With the folder 0 it settles everything in any
// case.
func (s *Service) resettle(tx *sql.Tx, run, folder int64) error {
	p, err := s.planOf(tx, run)
	if err != nil {
		return err
	}
	if folder == 0 {
		return p.settlesAgain(tx, nil)
	}
	isDone := true
	for n := folder; n != 0 && isDone; {
		err := tx.QueryRow("SELECT above, NOT EXISTS (SELECT 1 FROM entries WHERE folder = folders.n AND "+isNotSettled+") FROM folders WHERE n = ? AND above < n", n).Scan(&n, &isDone)
		if err != nil {
			return err
		}
	}
	if isDone {
		return nil
	}
	starts, err := list(tx, scanOne[int64], "SELECT DISTINCT folder FROM entries WHERE run = ? AND "+isNotSettled, run)
	if err != nil {
		return err
	}
	return p.settlesAgain(tx, starts)
}

// settlesAgain is resettle for some folders, or for all of them without any.
func (p *plan) settlesAgain(tx *sql.Tx, folders []int64) error {
	folds := map[int64]bool{}
	starts := []area{{}}
	if len(folders) > 0 && len(folders) <= mostSettledApart {
		starts = nil
		for _, n := range folders {
			starts = append(starts, area{folder: n})
			folds[n] = true
		}
	} else if err := p.addFolders(tx, area{}, folds); err != nil {
		return err
	}
	areas := slices.Clone(starts)
	for _, start := range starts { // first, because a step that only counts again below is no choice of somebody
		chosen, err := p.passesOn(tx, start)
		if err != nil {
			return err
		}
		for _, a := range chosen {
			p.turned = append(p.turned, a.path)
		}
		areas = append(areas, chosen...)
	}
	for _, chosen := range areas[len(starts):] {
		if err := p.releasesIn(tx, chosen, folds); err != nil {
			return err
		}
	}
	for _, start := range starts {
		released, err := p.releases(tx, start, folds)
		if err != nil {
			return err
		}
		if err := p.wishes(tx, start); err != nil {
			return err
		}
		areas = append(areas, released...)
	}
	if err := p.again(tx, folds, areas, true); err != nil {
		return err
	}
	slices.Sort(p.turned)
	done := map[string]bool{}
	for _, path := range slices.Compact(p.turned) { // each before what is in it
		if done[path] || hasAbove(done, path) {
			continue
		}
		done[path] = true
		tops, err := p.topsIn(tx, path)
		if err != nil {
			return err
		}
		if err := p.takeAlong(tx, tops); err != nil {
			return err
		}
	}
	return p.counts(tx, false)
}

// addFolders adds the numbers of all folders of an area.
func (p *plan) addFolders(tx *sql.Tx, a area, to map[int64]bool) error {
	query, args := "SELECT n FROM folders WHERE run = ?", []any{p.run.n}
	if a.path != "" {
		query, args = query+" AND "+below("path"), append(args, belowArgs(a.path)...)
	}
	all, err := list(tx, scanOne[int64], query, args...)
	for _, n := range all {
		to[n] = true
	}
	return err
}

// releases lets those steps count again which something around them has stopped, or which wait for another file. Whether that is still so is
// decided anew. It returns the folder in which it has done that, if a file of the other side should have the place of one around the start.
func (p *plan) releases(tx *sql.Tx, start area, folds map[int64]bool) (released []area, err error) {
	if start.folder != 0 {
		var top string
		for n := start.folder; n != 0; {
			f, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", n))
			if err != nil {
				return nil, err
			}
			e, err := p.rowOf(tx, &f)
			if err != nil {
				return nil, err
			}
			if e != nil && e.isKind() && e.step != compare.StepCopy {
				top = f.path
			}
			n = f.above
		}
		if top == "" {
			return nil, nil
		}
		start = area{path: top}
		released = []area{start}
	}
	return released, p.releasesIn(tx, start, folds)
}

func (p *plan) releasesIn(tx *sql.Tx, a area, folds map[int64]bool) error {
	where, args := a.where(p.run.n)
	_, err := tx.Exec("UPDATE entries SET choice = choices ->> '$[0]' WHERE "+where+" AND state = 'open' AND choice = '' AND choices <> '[]' AND choices NOT LIKE '[\"\"%'", args...)
	return errors.Join(err, p.wishes(tx, a), p.addFolders(tx, a, folds))
}

// wishes gives the entries of an area that are no folders the steps of their choices.
func (p *plan) wishes(tx *sql.Tx, a area) error {
	where, args := a.where(p.run.n)
	_, err := tx.Exec("UPDATE entries SET step = "+wishedStep+", side = "+wishedSide+", whole = 0 WHERE "+where+" AND state = 'open' AND choices <> '[]' AND NOT "+folderish+
		" AND (step <> "+wishedStep+" OR side <> "+wishedSide+" OR whole < 0 AND choice <> '')", args...)
	return err
}

// passesOn gives everything in a folder the choice that somebody has just made for the folder itself. Whoever takes the folder back takes back only
// what was left out with it.
func (p *plan) passesOn(tx *sql.Tx, start area) (changed []area, err error) {
	where, args := start.where(p.run.n)
	rows, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE "+where+" AND state = 'open' AND "+folderish+
		" AND (choice IN ('leave', 'never') AND (step <> 'none' OR whole < 0) OR choice = 'do' AND step = 'none') ORDER BY (SELECT depth FROM folders WHERE n = folder)", args...)
	if err != nil {
		return nil, err
	}
	for _, e := range rows {
		var path string
		if err := tx.QueryRow("SELECT path FROM folders WHERE n = ?", e.folder).Scan(&path); err != nil {
			return nil, err
		}
		in := area{path: joined(path, e.key)}
		where, args := in.where(p.run.n)
		if e.choice == compare.ChoiceDo {
			// Not what somebody has left out by itself, or with a folder in this one.
			_, err = tx.Exec("UPDATE entries SET choice = choices ->> '$[0]', whole = 0 WHERE "+where+" AND state = 'open' AND choice IN ('leave', 'never') AND whole > 0 AND NOT EXISTS (SELECT 1 FROM entries w WHERE w.n = entries.whole AND w."+where+")",
				append(args, args...)...)
		} else {
			_, err = tx.Exec("UPDATE entries SET choice = CASE WHEN ? = 'never' AND choices LIKE '%\"never\"%' THEN 'never' ELSE 'leave' END, step = 'none', whole = ? WHERE "+where+
				" AND state = 'open' AND choices LIKE '%\"leave\"%' AND (choice NOT IN ('leave', 'never') OR step <> 'none' OR whole < 0)", append([]any{e.choice, e.n}, args...)...) // or somebody has just left it with the same request
		}
		if err != nil {
			return nil, err
		}
		changed = append(changed, in)
	}
	return changed, nil
}

// again folds some folders with all those around them, and whatever follows from that. A deletion that has waited for another file can count again,
// and let a folder go in which that is, and so on. If two of them wait for each other, that has to end: after some rounds, things can only be
// stopped.
func (p *plan) again(tx *sql.Tx, folds map[int64]bool, areas []area, canRelease bool) error {
	for round := 0; ; round++ {
		canRelease = canRelease && round < 10
		for len(areas) > 0 {
			more, err := p.follows(tx, areas, canRelease)
			if err != nil {
				return err
			}
			areas = nil
			for _, n := range more {
				if folds[n] {
					continue
				}
				if folds[n] = true; canRelease {
					released, err := p.releases(tx, area{folder: n}, folds)
					if err != nil {
						return err
					}
					areas = append(areas, released...)
				}
			}
		}
		if len(folds) == 0 {
			return nil
		}
		var all []folder
		for _, n := range slices.Collect(maps.Keys(folds)) {
			for n != 0 {
				f, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", n))
				if err != nil {
					return err
				}
				all = append(all, f)
				folds[n] = true
				if n = f.above; folds[n] {
					break
				}
			}
		}
		slices.SortFunc(all, func(a, b folder) int { return cmp.Or(cmp.Compare(b.depth, a.depth), cmp.Compare(a.n, b.n)) })
		all = slices.CompactFunc(all, func(a, b folder) bool { return a.n == b.n })
		areas = nil
		for i := range all {
			halted, err := p.fold(tx, &all[i])
			if err != nil {
				return err
			}
			areas = append(areas, halted...)
		}
		if len(areas) == 0 {
			return nil
		}
		folds = map[int64]bool{}
	}
}

// fold decides the folders in one folder and works out what is in it. Everything deeper is folded already. It returns where it has stopped something.
func (p *plan) fold(tx *sql.Tx, f *folder) (halted []area, err error) {
	in := f.looked
	if f.state != folderRead {
		in = compare.Inside{StaysA: true, StaysB: true, HoldsA: true, HoldsB: true, ComesToA: in.ComesToA, ComesToB: in.ComesToB}
	}
	type files struct {
		group  compare.Group
		step   compare.Step
		to     compare.Side
		isAway bool
	}
	all, err := list(tx, func(row scanner) (e files, err error) { return e, row.Scan(&e.group, &e.step, &e.to, &e.isAway) },
		"SELECT DISTINCT grp, step, side, grp = '' AND step = 'none' AND trace IS NOT NULL FROM entries WHERE folder = ? AND NOT "+folderish, f.n)
	if err != nil {
		return nil, err
	}
	for _, e := range all {
		if e.isAway {
			err = p.addAway(tx, f.n, &in)
		} else {
			addFiles(&in, e.group, e.step, e.to)
		}
		if err != nil {
			return nil, err
		}
	}
	rows, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE folder = ? AND "+folderish, f.n)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		e := &rows[i]
		var sub *folder
		if found, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE run = ? AND path = ?", p.run.n, joined(f.path, e.key))); err == nil {
			sub = &found
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		more, err := p.decideFolder(tx, joined(f.path, e.key), e, sub)
		if err != nil {
			return nil, err
		}
		halted = append(halted, more...)
		p.addFolder(&in, e, sub)
	}
	if f.above != 0 && (f.aPath == nil) != (f.bPath == nil) {
		// Without a row, the other side has a file with this name, and somebody has left the two like this. So nothing in the folder can come or go.
		own, err := p.rowOf(tx, f)
		if err != nil {
			return nil, err
		}
		if own == nil {
			more, err := p.stops(tx, area{path: f.path})
			if err != nil {
				return nil, err
			}
			halted = append(halted, more...)
		}
	}
	if in != f.inside {
		f.inside = in
		_, err = tx.Exec("UPDATE folders SET inside = ? WHERE n = ?", packInside(in), f.n)
	}
	return halted, err
}

func stays(in *compare.Inside, side compare.Side) {
	in.StaysA, in.StaysB = in.StaysA || side == compare.A, in.StaysB || side == compare.B
}

func comes(in *compare.Inside, side compare.Side) {
	in.ComesToA, in.ComesToB = in.ComesToA || side == compare.A, in.ComesToB || side == compare.B
}

// addFiles is for all files of a folder with the same decision. Their group says at which side they are.
func addFiles(in *compare.Inside, group compare.Group, step compare.Step, to compare.Side) {
	switch group {
	case compare.GroupNew, compare.GroupReturns, compare.GroupMoved:
		stays(in, otherSide(to))
		if step != compare.StepNone {
			comes(in, to)
		}
		return
	case compare.GroupGone, compare.GroupOnlyThere:
		if step != compare.StepDelete {
			stays(in, cmp.Or(to, compare.B))
		}
		return
	case compare.GroupLeft:
		in.HoldsA, in.HoldsB = true, true
	case "":
		switch step {
		case compare.StepForget:
			return
		case compare.StepNone: // somebody has left it as it is
			in.HoldsA, in.HoldsB = true, true
		}
	}
	in.StaysA, in.StaysB = true, true
	if step == compare.StepBoth {
		in.ComesToA, in.ComesToB = true, true
	}
}

// addAway is for files that get another name. They stay if somebody has left the rename out.
func (p *plan) addAway(tx *sql.Tx, folder int64, in *compare.Inside) error {
	sides, err := list(tx, func(row scanner) (side compare.Side, err error) { return side, row.Scan(&side) },
		`SELECT DISTINCT t.side FROM entries f JOIN entries t ON t.run = f.run AND t.trace = f.trace AND t.other = f.n WHERE f.folder = ? AND f.grp = '' AND f.step = 'none' AND f.trace IS NOT NULL AND t.step <> 'move'`, folder)
	for _, side := range sides {
		stays(in, side)
	}
	return err
}

// addFolder is for one row with a folder at a side.
func (p *plan) addFolder(in *compare.Inside, e *entry, sub *folder) {
	isUnsure := e.a.State == compare.Unsure || e.b.State == compare.Unsure
	isLeft := e.group == "" && e.step == compare.StepNone && e.line != nil && e.line.Left
	isLoose := !p.hasFolders() && e.isFolder() && kindOf(&e.a)+kindOf(&e.b) != ""
	for _, side := range []compare.Side{compare.A, compare.B} {
		found := e.on(side)
		hasFolder := kindOf(found) == wire.Folder
		inside := compare.Inside{HoldsA: true, HoldsB: true, StaysA: true, StaysB: true}
		if sub != nil {
			inside = sub.inside
		}
		if isUnsure || isLeft || p.isFixed(e) || hasFolder && holds(inside, side) {
			in.HoldsA, in.HoldsB = in.HoldsA || side == compare.A, in.HoldsB || side == compare.B
		}
		switch isHere := isPresent(found) || found.State == compare.Unsure; {
		case isLoose && sub != nil: // it has no line and no step of its own, and ends with what is in it
			if side == compare.A && inside.StaysA || side == compare.B && inside.StaysB || found.State == compare.Unsure {
				stays(in, side)
			}
			if side == compare.A && inside.ComesToA || side == compare.B && inside.ComesToB {
				comes(in, side)
			}
		case isHere && !(e.step == compare.StepDelete && e.to == side):
			stays(in, side)
		}
		if !isLoose && (e.step == compare.StepCopy && e.to == side || e.step == compare.StepBoth) {
			comes(in, side)
		}
	}
}

func holds(in compare.Inside, side compare.Side) bool {
	return side == compare.A && in.HoldsA || side == compare.B && in.HoldsB
}

// isFixed reports whether an entry is left for a reason that no choice changes, see leaves. In one direction, a reason at A is about what is in a
// folder of B, so it can go away.
func (p *plan) isFixed(e *entry) bool {
	has := func(f *compare.Found) bool { return isPresent(f) && f.Why != "" }
	return has(&e.b) || !p.isOneWay() && has(&e.a)
}

// decideFolder decides one row with a folder at a side, after everything that is in it. It returns where it has stopped something.
func (p *plan) decideFolder(tx *sql.Tx, path string, e *entry, sub *folder) (halted []area, err error) {
	was := *e
	in := compare.Inside{StaysA: true, StaysB: true, HoldsA: true, HoldsB: true} // nobody has looked into it
	if sub != nil {
		in = sub.inside
	}
	isLeftOut := (e.choice == compare.ChoiceLeave || e.choice == compare.ChoiceNever) && slices.Contains(e.choices, e.choice)
	switch {
	case p.isFixed(e):
		p.takes(e, compare.Decision{Group: compare.GroupLeft, Step: compare.StepNone})
	case isLeftOut && (e.to == "" || isPresent(e.on(e.to)) || !(e.to == compare.A && in.ComesToA || e.to == compare.B && in.ComesToB)):
		if e.step = compare.StepNone; e.choices[0] == compare.ChoiceNothing { // also if what is in it stays now, or nobody could take it back
			e.to = ""
		}
	default:
		if isLeftOut {
			e.choice = compare.ChoiceDo // somebody wants a file in it, and that needs the folder
		}
		p.takesFolder(e, compare.DecideFolder(p.mode(), e.pair(), in))
		if sub == nil && e.group == "" && kindOf(&e.b) == wire.Folder && e.a.Entry == nil && e.a.State != compare.Unsure && !(e.line != nil && e.line.Left) {
			// Beside a store nobody compares folders, and what is in this one has no rows, because nobody has read it. So its own row has to say it.
			group := compare.GroupOnlyThere
			if e.a.State == compare.Absent {
				group = compare.GroupLeft
			}
			p.takes(e, compare.Decision{Group: group, Step: compare.StepNone})
		}
	}
	isChanged := e.step != was.step
	if e.whole = was.whole; isChanged || e.whole < 0 && (e.choice != "" || e.to == "") {
		e.whole = 0
	}
	if isChanged {
		p.turned = append(p.turned, path)
		if e.trace != "" {
			halted = append(halted, area{folder: e.folder}) // its file can be one that is gone elsewhere
		}
	}
	if isChanged || e.whole != was.whole || e.group != was.group || e.to != was.to || e.choice != was.choice || !slices.Equal(e.choices, was.choices) || e.a.Why != was.a.Why || e.b.Why != was.b.Why {
		if err := saveDecision(tx, e, e.a.Why != was.a.Why || e.b.Why != was.b.Why); err != nil {
			return nil, err
		}
	}
	if sub == nil {
		return halted, nil
	}
	inside := area{path: path}
	where, args := inside.where(p.run.n)
	switch isDone := e.step == compare.StepCopy || e.step == compare.StepDelete; {
	case isDone && e.isKind() && (p.mode() != wire.ModeMirror || !p.hasFolders()) && kindOf(e.on(e.to)) == wire.Folder:
		// Only this choice lets it go, so what is in it has no such step by itself. Neither have folders beside a store, whatever the mode is.
		result, err := tx.Exec("UPDATE entries SET step = 'delete', side = ? WHERE "+where+" AND state = 'open' AND step <> 'delete' AND coalesce("+string(e.to)+" ->> '$.Entry.k', '') <> ''", append([]any{e.to}, args...)...)
		if err != nil {
			return nil, err
		}
		n, err := result.RowsAffected()
		if n > 0 {
			halted, p.turned = append(halted, inside), append(p.turned, path)
		}
		return halted, err
	case !isDone && (e.isKind() || e.to != "" && e.choice != compare.ChoiceLeave && e.choice != compare.ChoiceNever):
		more, err := p.stops(tx, inside)
		return append(halted, more...), err
	}
	return halted, nil
}

// stops takes the steps of everything in an area. It returns the area if there were some.
func (p *plan) stops(tx *sql.Tx, a area) ([]area, error) {
	where, args := a.where(p.run.n)
	result, err := tx.Exec("UPDATE entries SET step = 'none', choice = '', whole = CASE choices WHEN '[]' THEN 0 ELSE -1 END, side = CASE choices WHEN '[]' THEN '' ELSE side END WHERE "+where+" AND state = 'open' AND "+acts, args...)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	return []area{a}, nil
}

// takesFolder is takes, but the choice that a person has made before counts as long as there is still that one.
func (p *plan) takesFolder(e *entry, d compare.Decision) {
	chosen := e.choice
	d = p.possible(d)
	for _, found := range []*compare.Found{&e.a, &e.b} {
		if found.State == compare.Absent {
			found.Why = ""
		}
	}
	if e.isKind() && e.a.State != compare.Unsure {
		if e.a.Why = ""; d.Group == compare.GroupLeft {
			e.a.Why = fmt.Sprintf("something in the folder “%s” of %s stays, so the folder cannot make room for the file", lastName(cmp.Or(folderOf(&e.b), folderOf(&e.a))), p.name(p.job, compare.B))
		}
	}
	p.takes(e, d)
	if p.run.isUnseen() || chosen == e.choice || !slices.Contains(d.Choices, chosen) {
		return
	}
	switch e.choice = chosen; chosen {
	case compare.ChoiceDo:
		e.step, e.to = compare.StepCopy, cmp.Or(d.To, compare.B)
		if d.Group == compare.GroupGone || d.Group == compare.GroupOnlyThere {
			e.step = compare.StepDelete
		}
	case compare.ChoiceA, compare.ChoiceB:
		e.step, e.to = compare.StepCopy, otherSide(compare.Side(chosen))
	default:
		e.step = compare.StepNone
	}
}

func folderOf(f *compare.Found) *compare.Saved {
	if kindOf(f) != wire.Folder {
		return nil
	}
	return f.Entry
}

// twin is a row with the trace of another one.
type twin struct {
	n, folder   int64
	key         string
	group       compare.Group
	step        compare.Step
	to          compare.Side
	hasChoices  bool
	choice      compare.Choice
	hasLine     bool
	isChanged   bool // the side from which it would come has another file than at the last run
	isFolderish bool
}

// follows finds what a change in some areas means for other folders: a file whose rename is left out stays under its old name, and a file is not
// deleted as long as a new or changed one with the same trace does not get to this side. It can be the same file, and this its last copy. It returns the
// folders in which something is another way now.
func (p *plan) follows(tx *sql.Tx, areas []area, canRelease bool) (folds []int64, err error) {
	isDone := map[string]bool{} // one trace can be in each of many folders
	for _, a := range areas {
		where, args := a.where(p.run.n)
		query := "SELECT trace FROM entries WHERE run = ? AND trace IS NOT NULL GROUP BY trace HAVING count(*) > 1"
		if a != (area{}) {
			froms, err := list(tx, scanOne[int64], "SELECT DISTINCT folder FROM entries WHERE n IN (SELECT other FROM entries WHERE "+where+" AND other <> 0)", args...)
			if err != nil {
				return nil, err
			}
			folds = append(folds, froms...)
			// Each trace once, before anybody looks for a second row of it: thousands of files can have one.
			query = "SELECT trace FROM (SELECT DISTINCT trace FROM entries WHERE " + where + " AND trace IS NOT NULL) t WHERE (SELECT count(*) FROM (SELECT 1 FROM entries WHERE run = ? AND trace = t.trace LIMIT 2)) > 1"
			args = append(args, p.run.n)
		}
		traces, err := list(tx, func(row scanner) (trace []byte, err error) { return trace, row.Scan(&trace) }, query, args...)
		if err != nil {
			return nil, err
		}
		for _, trace := range traces {
			if isDone[string(trace)] {
				continue
			}
			isDone[string(trace)] = true
			more, err := p.waitsFor(tx, trace, canRelease)
			if err != nil {
				return nil, err
			}
			folds = append(folds, more...)
		}
	}
	return folds, nil
}

// lastCopy begins the reason of a file that waits for another one.
const lastCopy = "it can be the last copy of "

// waitsFor decides which files with one trace can be deleted.
func (p *plan) waitsFor(tx *sql.Tx, trace []byte, canRelease bool) (folds []int64, err error) {
	all, err := list(tx, func(row scanner) (t twin, err error) {
		return t, row.Scan(&t.n, &t.folder, &t.key, &t.group, &t.step, &t.to, &t.hasChoices, &t.choice, &t.hasLine, &t.isChanged, &t.isFolderish)
	}, "SELECT n, folder, key, grp, step, side, choices <> '[]', choice, line IS NOT NULL AND line ->> '$.k' = 'file' AND coalesce(line ->> '$.l', 0) = 0, coalesce(CASE side WHEN 'a' THEN b ELSE a END ->> '$.State', 0) = ?, "+folderish+" FROM entries WHERE run = ? AND trace = ?",
		compare.Changed, p.run.n, trace)
	if err != nil {
		return nil, err
	}
	isGone := func(t twin) bool { return t.group == compare.GroupGone || t.group == compare.GroupOnlyThere }
	isNew := func(t twin) bool { return t.group != "" && !isGone(t) && (!t.hasLine || t.isChanged) }
	// The new one can be the same at both sides by now, because somebody has had the two read. Then nothing is missing, and the old one can go.
	waited := func(t twin) bool {
		return canRelease && isGone(t) && t.step == compare.StepNone && t.choice == compare.ChoiceNothing
	}
	if !slices.ContainsFunc(all, isGone) || !slices.ContainsFunc(all, isNew) && !slices.ContainsFunc(all, waited) {
		return nil, nil
	}
	paths := map[int64]string{}
	path := func(t twin) (string, error) {
		folder, ok := paths[t.folder]
		if !ok {
			if err := tx.QueryRow("SELECT path FROM folders WHERE n = ?", t.folder).Scan(&folder); err != nil {
				return "", err
			}
			paths[t.folder] = folder
		}
		return joined(folder, t.key), nil
	}
	type missing struct {
		*twin
		path string
		why  string // the same missing file can hold back thousands of deletions
	}
	lacks := map[compare.Side][]missing{} // what does not get to a side
	for _, side := range p.changing() {
		for i := range all {
			if o := &all[i]; isNew(*o) && (o.step != compare.StepCopy && o.step != compare.StepMove || o.to != side) {
				name, err := path(*o)
				if err != nil {
					return nil, err
				}
				lacks[side] = append(lacks[side], missing{twin: o, path: name})
			}
		}
	}
	for _, t := range all {
		if !isGone(t) || !t.hasLine || !t.hasChoices || t.isFolderish {
			continue // or it is a folder by now, and not the file any more
		}
		var in *missing
		if len(lacks[t.to]) > 0 {
			at, err := path(t)
			if err != nil {
				return nil, err
			}
			// One that takes the place of a folder around this file does not count, or each would wait for the other.
			if i := slices.IndexFunc(lacks[t.to], func(m missing) bool { return !strings.HasPrefix(at, m.path+"/") }); i >= 0 {
				in = &lacks[t.to][i]
			}
		}
		if in == nil && !(canRelease && t.choice == compare.ChoiceNothing) || in != nil && t.step != compare.StepDelete {
			continue
		}
		e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", t.n))
		if err != nil {
			return nil, err
		}
		found := e.on(t.to)
		if in != nil && in.group == compare.GroupLeft && !in.isFolderish {
			if in.why == "" {
				in.why = fmt.Sprintf(lastCopy+"“%s”, which cannot be copied to this side", p.shownPath(tx, in.twin))
			}
			err = p.leaves(tx, &e, t.to, in.why)
		} else {
			switch {
			case in == nil && !strings.HasPrefix(found.Why, lastCopy):
				continue // it stays for another reason
			case in == nil:
				found.Why, e.choice, e.step, e.whole = "", e.choices[0], compare.StepDelete, 0
			default:
				if in.why == "" {
					in.why = fmt.Sprintf(lastCopy+"“%s”, which is not copied to this side", p.shownPath(tx, in.twin))
				}
				found.Why, e.choice, e.step, e.whole = in.why, "", compare.StepNone, stopped
			}
			// Waiting and letting go change neither the group nor the trace. Leave their indexes alone.
			_, err = tx.Exec("UPDATE entries SET step = ?, choice = ?, whole = ?, a = ?, b = ? WHERE n = ?", e.step, e.choice, e.whole, packFound(e.a), packFound(e.b), e.n)
		}
		if err != nil {
			return nil, err
		}
		folds = append(folds, t.folder)
	}
	return folds, nil
}

// shownPath is the path of a row as people know it, relative to its side.
func (p *plan) shownPath(tx *sql.Tx, t *twin) string {
	e, err := scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", t.n))
	if err != nil {
		return t.key
	}
	for _, side := range []compare.Side{compare.A, compare.B} {
		if found := e.on(side); found.Entry != nil {
			return p.inSide(side, string(found.Entry.Path))
		}
	}
	return t.key
}

func (p *plan) inSide(side compare.Side, path string) string {
	if root := p.job.side(side).Path; root != "" {
		return strings.TrimPrefix(strings.TrimPrefix(path, root), "/")
	}
	return path
}

// topsIn returns the highest folders that go in a folder, or the one that takes it along itself. For everything else in it, whole is 0 then.
func (p *plan) topsIn(tx *sql.Tx, path string) (tops []going, err error) {
	const goes = `(e.step = 'delete' AND e.kind = 'folder' OR e.step = 'copy' AND e.grp IN ('kind', 'conflict') AND CASE e.side WHEN 'a' THEN e.a ELSE e.b END ->> '$.Entry.k' = 'folder')`
	inside := area{path: path}
	if path != "" {
		folder, key := "", path
		if i := strings.LastIndexByte(path, '/'); i >= 0 {
			folder, key = path[:i], path[i+1:]
		}
		var n int64
		err := tx.QueryRow("SELECT CASE WHEN "+goes+" THEN CASE e.whole WHEN 0 THEN e.n ELSE e.whole END ELSE 0 END FROM folders f JOIN entries e ON e.folder = f.n WHERE f.run = ? AND f.path = ? AND e.key = ?", p.run.n, folder, key).Scan(&n)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if n != 0 {
			return []going{{n: n, path: path}}, nil
		}
	}
	if err := p.setWhole(tx, inside, 0); err != nil {
		return nil, err
	}
	where, args := inside.where(p.run.n)
	all, err := list(tx, func(row scanner) (one going, err error) {
		err = row.Scan(&one.n, &one.at, &one.path)
		one.path = joined(one.at, one.path)
		return one, err
	}, "SELECT e.n, f.path, e.key FROM entries e JOIN folders f ON f.n = e.folder WHERE e."+where+" AND e.state = 'open' AND "+goes+" ORDER BY f.depth", args...)
	isTop := map[string]bool{}
	for _, one := range all {
		if !hasAbove(isTop, one.path) {
			isTop[one.path] = true
			tops = append(tops, one)
		}
	}
	return tops, err
}

// takeAlong writes whole for everything below some folders.
func (p *plan) takeAlong(tx *sql.Tx, tops []going) error {
	for _, one := range tops {
		if err := p.setWhole(tx, area{path: one.path}, one.n); err != nil {
			return err
		}
	}
	return nil
}

func (p *plan) setWhole(tx *sql.Tx, in area, whole int64) error {
	where, args := in.where(p.run.n)
	_, err := tx.Exec("UPDATE entries SET whole = ? WHERE "+where+" AND state = 'open' AND step = 'delete' AND whole <> ?", append(append([]any{whole}, args...), whole)...)
	return err
}
