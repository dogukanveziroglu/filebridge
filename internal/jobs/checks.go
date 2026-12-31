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

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is "What is looked at right before a step" in the design. The queue calls it behind its gates, so it asks the files directly. Around it, the
// queue looks itself at the thing that goes, at the root of the side that changes, and whether a link is on the way.
//
// "The other side" is the one because of which something is done here.

const (
	// aloneUpTo is how many things of one folder are asked for one by one. With more of them, one new list does it for all, if so many of its missing names
	// are missing for whoever asks for them, too.
	aloneUpTo = 10
	// listStays is how long that list counts. One that has taken half of that is too old when it comes, so the names of its folder are asked for one by one.
	listStays = time.Minute
)

// check is one question of the queue.
type check struct {
	*plan
	with  *atWork
	e     entry
	in    folder
	side  compare.Side // that changes
	other compare.Side
	goes  *compare.Saved // what is renamed or goes to the trash
	// had are the paths at which the other side could have what goes from here, in each way to write them.
	had []string
}

// Before implements queue.Checks.
func (s *Service) Before(ctx context.Context, key int64) error {
	c, err := s.newCheck(ctx, key)
	if err != nil {
		return err
	}
	if err = c.isRight(ctx); err != nil && wire.CodeOf(err) != wire.CodeChanged {
		return err
	}
	// Only now, because a disk can have gone while somebody asked for the name, and then nothing is there. If it has, nothing is wrong with this entry.
	return cmp.Or(c.isAtItsPlace(ctx), err)
}

// After implements queue.Checks. It reads a folder that has just got to the trash.
func (s *Service) After(ctx context.Context, key int64, place wire.Location) error {
	c, err := s.newCheck(ctx, key)
	if err != nil {
		return err
	}
	// If the root of the other side has gone with it, that was in this folder, by a way that nobody has seen before.
	root := c.job.side(c.other)
	if _, err := s.Files.Folder(ctx, root); isNoFolder(err) {
		err := wire.Errorf(wire.CodePathNotFound, "%s is not there any more since “%s” went to the trash, so the run was stopped. If it was in that folder, put it back.", c.name(c.job, c.other), c.shown(c.side))
		c.with.mu.Lock()
		c.with.stops = err
		c.with.mu.Unlock()
		pokes(c.with.wake)
		return changed("%s", err.Message)
	} else if err != nil {
		return err
	}
	return c.isAsPlanned(ctx, place.Path, true)
}

func changed(format string, args ...any) *wire.Error {
	return wire.Errorf(wire.CodeChanged, format, args...)
}

// isNoFolder is for the root of a side. If a file has its name, or that of a folder around it, it is as little there as if nothing had it.
func isNoFolder(err error) bool {
	return wire.CodeOf(err) == wire.CodePathNotFound || wire.CodeOf(err) == wire.CodeNotAFolder
}

func (s *Service) newCheck(ctx context.Context, key int64) (*check, error) {
	c := &check{}
	err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		if c.e, err = scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", key)); err != nil {
			return err
		}
		if c.plan, err = s.planOf(tx, c.e.run); err != nil {
			return err
		}
		c.in, err = scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", c.e.folder))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, changed("the comparison is gone, so nothing was done")
	}
	if err != nil {
		return nil, err
	}
	c.with, c.side, c.other = s.working.of(c.run), c.e.to, otherSide(c.e.to)
	slash, err := s.slashOf(ctx, c.with, c.job, c.other)
	if err != nil {
		return nil, err
	}
	return c, s.DB.Read(ctx, func(tx *sql.Tx) error {
		old := c.e
		if c.e.step == compare.StepMove {
			if old, err = scanEntry(tx.QueryRow("SELECT "+entryColumns+" FROM entries WHERE n = ?", c.e.other)); err != nil {
				return err
			}
		}
		c.goes = old.on(c.side).Entry
		c.had, err = c.waysToWrite(tx, &old, c.other, slash)
		return err
	})
}

// shown is the path of the entry at a side, as people know it.
func (c *check) shown(side compare.Side) string {
	if found := cmp.Or(c.e.on(side).Entry, c.e.on(otherSide(side)).Entry); found != nil {
		if c.e.on(side).Entry == nil {
			side = otherSide(side)
		}
		return c.inSide(side, string(found.Path))
	}
	return joined(c.in.path, c.e.key)
}

// isRight reports whether everything is still so that the step may be done.
func (c *check) isRight(ctx context.Context) error {
	if err := c.isExposed(); err != nil {
		return err
	}
	if c.e.step == compare.StepMove {
		if err := c.hasNewName(ctx); err != nil {
			return err
		}
		return c.isGone(ctx)
	}
	asks := c.isGone
	if c.e.step != compare.StepDelete {
		asks = c.isInPlace
	}
	if kindOf(c.e.on(c.side)) != wire.Folder {
		return asks(ctx)
	}
	// To read all of a folder can take an hour. So the other side is asked before that, or it was in vain, and once more after it.
	at := c.at(c.side, string(c.e.on(c.side).Entry.Path))
	if err := asks(ctx); err != nil {
		return err
	}
	if err := c.isFree(ctx, at); err != nil {
		return err
	}
	if err := c.isAsPlanned(ctx, at.Path, false); err != nil {
		return err
	}
	return asks(ctx)
}

// isExposed reports whether an encrypted folder has been set up around the entry since the plan. The names in it say nothing, so what looks as if only this
// side had it can be anything, see findsExposed.
func (c *check) isExposed() error {
	if c.goes == nil {
		return nil // the queue says what is wrong
	}
	folder, _ := lastOfPath(string(c.goes.Path))
	err := c.Files.Exposes(c.at(c.side, folder), wire.Folder, time.Time{})
	if wire.CodeOf(err) == wire.CodeBadRequest {
		return changed("“%s” is in an encrypted folder since the comparison, so nothing was done with it: %s", c.inSide(c.side, string(c.goes.Path)), textOf(err))
	}
	return err
}

// isAtItsPlace returns path_not_found if the root of a side is not there or on another disk: then the part waits. If the disk below it is another one that
// has the entry or that is in it, only this entry is not as in the plan.
func (c *check) isAtItsPlace(ctx context.Context) error {
	root := c.job.side(c.other)
	if _, err := c.Files.Folder(ctx, root); isNoFolder(err) {
		return wire.Errorf(wire.CodePathNotFound, "%s is not there: %s", c.name(c.job, c.other), textOf(err))
	} else if err != nil {
		return err
	}
	for _, side := range lookSides {
		now, err := c.identityOf(ctx, c.job.side(side))
		if err != nil {
			return err
		}
		was := c.run.isAt(side)
		for _, place := range was.others(now) {
			key, path := keyOfPath(c.run.key(), place), joined(c.in.path, c.e.key)
			switch {
			case was.User != now.User:
				return changed("the user name for %s has changed since the comparison, so nothing was done with “%s”", c.name(c.job, side), c.shown(c.side))
			case place == "":
				return wire.Errorf(wire.CodePathNotFound, "%s is on another disk than at the comparison", c.name(c.job, side))
			case isAtOrBelow(path, []string{key}), isAtOrBelow(key, []string{path}):
				return changed("a disk in %s was connected or taken away since the comparison, at “%s”, so nothing was done with “%s”", c.name(c.job, side), place, c.shown(c.side))
			}
		}
	}
	return nil
}

// waysToWrite returns the paths at which a side could have an entry that it lacks: as it has once written it, as the other side does, and in both forms of
// Unicode, all of the path and only the last name. Most servers take these forms for two names, and people for one.
func (p *plan) waysToWrite(tx *sql.Tx, e *entry, side compare.Side, slash string) (all []string, err error) {
	own, others, err := p.waysToFolder(tx, e.folder, side, slash)
	if err != nil {
		return nil, err
	}
	name, otherName := "", ""
	if theirs := e.on(otherSide(side)).Entry; theirs != nil {
		otherName = names.WriteSlash(lastName(theirs), slash)
	}
	if name = nameIn(e.line, side); e.on(side).Entry != nil {
		name = lastName(e.on(side).Entry)
	}
	name, otherName = cmp.Or(name, otherName), cmp.Or(otherName, name)
	if name == "" {
		return nil, damaged(fmt.Errorf("nobody knows the name of %q", e.key))
	}
	root := p.job.side(side).Path
	for _, path := range []string{joined(own, name), joined(own, otherName), joined(others, otherName)} {
		inside := fromRoot(root, path)
		folder, last := lastOfPath(inside) // the folder can have one form, and what somebody makes in it the other one
		for _, inside := range []string{inside, norm.NFC.String(inside), norm.NFD.String(inside), joined(folder, norm.NFC.String(last)), joined(folder, norm.NFD.String(last))} {
			if path := belowRoot(root, inside); !slices.Contains(all, path) {
				all = append(all, path)
			}
		}
	}
	return all, nil
}

// waysToFolder is waysToWrite for a folder: once with the names that this side has given it, and once with those of the other side.
func (p *plan) waysToFolder(tx *sql.Tx, n int64, side compare.Side, slash string) (own, others string, err error) {
	f, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", n))
	if err != nil {
		return "", "", err
	}
	if path := f.at(side); path != nil {
		return *path, *path, nil
	}
	if f.above == 0 || f.at(otherSide(side)) == nil {
		return "", "", damaged(fmt.Errorf("no side has the folder %q", f.path))
	}
	if own, others, err = p.waysToFolder(tx, f.above, side, slash); err != nil {
		return "", "", err
	}
	row, err := p.rowOf(tx, &f)
	if err != nil {
		return "", "", err
	}
	_, name := lastOfPath(*f.at(otherSide(side)))
	name = names.WriteSlash(name, slash)
	then := name
	if row != nil {
		then = cmp.Or(nameIn(row.line, side), name)
	}
	return joined(own, then), joined(others, name), nil
}

// nameIn is the name that a side had for a line, or "".
func nameIn(line *compare.Line, side compare.Side) string {
	switch {
	case line == nil:
		return ""
	case side == compare.B:
		return string(cmp.Or(string(line.NameB), string(line.NameA)))
	}
	return string(line.NameA)
}

// isMissing asks a side for one name in each way to write it. Only its answer that there is nothing is one: a list can hide something.
func (c *check) isMissing(ctx context.Context, paths []string) error {
	for _, path := range paths {
		switch _, err := c.Files.Detail(ctx, c.at(c.other, path)); {
		case isNoFolder(err): // or a folder on the way to it is a file by now
		case errors.Is(err, errors.ErrUnsupported):
			return changed("%s cannot say for certain whether “%s” is gone, so nothing was done", c.name(c.job, c.other), c.inSide(c.other, path))
		case err != nil:
			return err
		default:
			return changed("“%s” is in %s again, so nothing was done", c.inSide(c.other, path), c.name(c.job, c.other))
		}
	}
	return nil
}

// newList is a folder of the other side in which more things are gone than anybody wants to ask for.
type newList struct {
	turn  chan struct{}  // has room for the one that asks
	at    time.Time      // when it was made; zero if there is none
	there map[int64]bool // the entries of the plan that it has
	alone bool           // it cannot help, so each name is asked for
	lies  error          // it lacks a name that is there, so nobody believes it for the rest of the run
}

// isGone reports whether the other side still lacks what is to go from here.
func (c *check) isGone(ctx context.Context) error {
	if c.e.step != compare.StepDelete || c.in.at(c.other) == nil || !c.facts(c.other).Proves {
		return c.isMissing(ctx, c.had)
	}
	c.with.mu.Lock()
	l := c.with.lists[c.in.n]
	if l == nil {
		l = &newList{turn: make(chan struct{}, 1)}
		c.with.lists[c.in.n] = l
	}
	c.with.mu.Unlock()
	select {
	case l.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	var err error
	if !l.alone && l.lies == nil && (l.at.IsZero() || time.Since(l.at) >= listStays) {
		err = c.listsAgain(ctx, l)
	}
	alone, lies, isThere := l.alone, l.lies, l.there[c.e.n]
	<-l.turn
	switch {
	case err != nil:
		return err
	case alone:
		return c.isMissing(ctx, c.had)
	case lies != nil:
		return lies
	case isThere:
		return changed("“%s” is in %s again, so nothing was done", c.shown(c.side), c.name(c.job, c.other))
	}
	return nil
}

// listsAgain makes the list of a folder once more, and asks for some of the names that it lacks, spread over all of them.
func (c *check) listsAgain(ctx context.Context, l *newList) error {
	const which = " FROM entries WHERE folder = ? AND step = 'delete' AND whole = 0 AND state IN ('open', 'given')"
	var isMany bool
	err := c.DB.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT count(*) > ? FROM (SELECT 1"+which+" LIMIT ?)", aloneUpTo, c.in.n, aloneUpTo+1).Scan(&isMany)
	})
	if err != nil {
		return err
	}
	if !isMany {
		l.alone = true
		return nil
	}
	began := time.Now()
	at := c.at(c.other, *c.in.at(c.other))
	list, err := c.lists(ctx, at)
	switch {
	case isNoFolder(err), err == nil && (!list.Complete || list.Lost != "" || list.Next != nil):
		l.alone = true
		return nil
	case err != nil:
		return err
	}
	key, has := c.run.key(), map[string]bool{}
	for _, e := range list.Entries {
		has[key(e.Name)] = true
	}
	there, missing := map[int64]bool{}, []int64{}
	err = c.DB.Read(ctx, func(tx *sql.Tx) error {
		return each(tx, func(e entry) error {
			if has[e.key] || has[key(cmp.Or(nameIn(e.line, c.other), e.key))] {
				there[e.n] = true
			} else {
				missing = append(missing, e.n)
			}
			return nil
		}, "SELECT "+entryColumns+which+" ORDER BY key", c.in.n)
	})
	if err != nil {
		return err
	}
	for i := range min(len(missing), aloneUpTo) {
		one, err := c.newCheck(ctx, missing[i*len(missing)/min(len(missing), aloneUpTo)])
		if err != nil {
			return err
		}
		switch err := one.isMissing(ctx, one.had); {
		case wire.CodeOf(err) == wire.CodeChanged:
			l.lies = changed("the list of “%s” in %s lacks a name that is there, so nothing was done with what it does not show: %s", cmp.Or(c.in.pathOf(c.job), "/"), c.name(c.job, c.other), textOf(err))
			return nil
		case err != nil:
			return err
		}
	}
	// Without its disk, the folder was empty all that time. If the disk is back when the next one looks at the root, that would believe this list.
	if err := c.isAtItsPlace(ctx); err != nil {
		return err
	}
	if l.at, l.there = began, there; time.Since(began) >= listStays/2 {
		l.alone = true
	}
	return nil
}

// lists makes one list, when it is its turn at the server. As long as names come, it has no limit.
func (c *check) lists(ctx context.Context, at wire.Location) (wire.Listing, error) {
	server, most := c.Files.Lists(at)
	done, err := c.looking.turn(ctx, server, most)
	if err != nil {
		return wire.Listing{}, err
	}
	defer done()
	return c.Files.List(queue.WithNews(ctx, func(int64) {}), at)
}

// asksFor returns what a side has at a path. Where nobody can ask for one name, a list has to do: here it proves that something is there.
func (c *check) asksFor(ctx context.Context, path string) (wire.Entry, error) {
	found, err := c.Files.Detail(ctx, c.at(c.other, path))
	if errors.Is(err, errors.ErrUnsupported) {
		found, err = c.Files.Look(ctx, c.at(c.other, path))
	}
	return found, err
}

// isAbsent reports whether the answer of asksFor is that nothing is there, as far as a side can say that: an FTP server never says more of a name than that
// it is in no list. Because of that nothing is deleted, but it is enough to leave a step alone, and to let one go on whose own file is there.
func isAbsent(err error) bool { return isNoFolder(err) || errors.As(err, new(wire.Unseen)) }

// hasNewName reports whether the other side has the file of the plan under its new name.
func (c *check) hasNewName(ctx context.Context) error {
	seen := c.e.on(c.other).Entry
	found, err := c.asksFor(ctx, string(seen.Path))
	if err == nil && !isStill(seen, found) { // the answer about one file can have another time than a list
		found, err = c.Files.Look(ctx, c.at(c.other, string(seen.Path)))
	}
	switch {
	case isAbsent(err):
		return changed("“%s” is not in %s any more, so nothing was renamed", c.shown(c.other), c.name(c.job, c.other))
	case err == nil && !isStill(seen, found):
		return changed("“%s” was changed in %s since the comparison, so nothing was renamed", c.shown(c.other), c.name(c.job, c.other))
	}
	return err
}

// isStill reports whether a file is the one of the plan.
func isStill(seen *compare.Saved, now wire.Entry) bool {
	return now.Kind == seen.Kind && compare.Again(printOf(seen), printOf(compare.Save(now)), 0) == compare.Same
}

// isInPlace is for something that has to make its place free: the other side still has what shall come here, and nothing of the other kind under the name
// that this side has given it. If A tells d and D apart, its list can lack the folder D and show a new file d.
func (c *check) isInPlace(ctx context.Context) error {
	ours := c.e.on(c.other).Entry
	for i, path := range append([]string{string(ours.Path)}, c.had...) {
		if i > 0 && path == string(ours.Path) {
			continue
		}
		found, err := c.asksFor(ctx, path)
		switch {
		case isAbsent(err) && i == 0:
			return changed("“%s” is not in %s any more, so nothing made room for it", c.shown(c.other), c.name(c.job, c.other))
		case isAbsent(err):
		case err != nil:
			return err
		case found.Kind != ours.Kind:
			return changed("“%s” is something else in %s since the comparison, so nothing made room for it", c.inSide(c.other, path), c.name(c.job, c.other))
		}
	}
	return nil
}

// isFree reports whether nothing else is in the way of a folder that goes: a connection that is built on it, or a disk in it.
func (c *check) isFree(ctx context.Context, at wire.Location) error {
	on, err := c.Files.BuiltOn(at)
	if err != nil {
		return err
	}
	if len(on) > 0 {
		var labels []string
		for _, id := range on {
			labels = append(labels, c.Files.Label(id))
		}
		err := wire.Errorf(wire.CodeInUse, "“%s” stays, because it has the folder of a connection: %s", c.shown(c.side), strings.Join(labels, ", "))
		err.Details = &wire.Details{Connections: on}
		return err
	}
	if err := c.Files.CanMove(ctx, at, wire.Folder); wire.CodeOf(err) == wire.CodeInUse || ctx.Err() != nil {
		return err // all others say what the rename will say, or nothing
	}
	return nil
}

// inside is a folder in one that goes, by its key and by where it is now.
type inside struct{ key, was, place string }

// isAsPlanned reads all of a folder that goes, at its place or in the trash: everything in it has to be in the plan as it is, or go along by its name.
func (c *check) isAsPlanned(ctx context.Context, place string, isInTrash bool) error {
	leavesOut, err := compare.Patterns(c.run.jobAs.LeaveOut, c.run.jobAs.WithSystemFiles)
	if err != nil {
		return err
	}
	_, most := c.Files.Lists(c.at(c.side, place))
	level := []inside{{joined(c.in.path, c.e.key), string(c.e.on(c.side).Entry.Path), place}}
	for len(level) > 0 {
		deeper := make([][]inside, len(level))
		err := inParallel(ctx, len(level), max(1, most), func(ctx context.Context, i int) (err error) {
			deeper[i], err = c.isFolderAsPlanned(ctx, level[i], leavesOut, isInTrash)
			return err
		})
		if err != nil {
			return err
		}
		level = slices.Concat(deeper...)
	}
	return nil
}

// isFolderAsPlanned looks at one folder, and returns those in it.
func (c *check) isFolderAsPlanned(ctx context.Context, f inside, leavesOut func(path string, isFolder bool) compare.Out, isInTrash bool) (deeper []inside, err error) {
	planned := map[string]entry{}
	err = c.DB.Read(ctx, func(tx *sql.Tx) error {
		return each(tx, func(e entry) error {
			if found := e.on(c.side).Entry; found != nil {
				planned[lastName(found)] = e
			}
			return nil
		}, "SELECT "+entryColumns+" FROM entries WHERE folder = (SELECT n FROM folders WHERE run = ? AND path = ?) AND step = 'delete' AND side = ?", c.run.n, f.key, c.side)
	})
	if err != nil {
		return nil, err
	}
	shown := c.inSide(c.side, f.was)
	list, err := c.lists(ctx, c.at(c.side, f.place))
	switch {
	case isNoFolder(err): // the part would wait for a root that is there
		return nil, changed("“%s” cannot be found any more since the comparison", shown)
	case err != nil:
		return nil, err
	case list.Lost != "" || list.Next != nil:
		return nil, changed("not all of “%s” can be seen: %s", shown, list.Lost)
	case len(list.Dead) > 0:
		return nil, changed("“%s” has something new, or something else than in the plan: %s", shown, list.Dead[0])
	}
	for _, now := range list.Entries {
		was := joined(f.was, now.Name)
		e, isPlanned := planned[now.Name]
		switch {
		case isPlanned && now.Kind == wire.Folder && kindOf(e.on(c.side)) == wire.Folder:
			deeper = append(deeper, inside{joined(f.key, e.key), was, now.Path})
		case isPlanned && c.isAs(e.on(c.side).Entry, now, isInTrash):
		case !isPlanned && leavesOut(c.inSide(c.side, was), now.Kind == wire.Folder) == compare.GoesAlong:
		case !isPlanned:
			return nil, changed("“%s” is not in the plan, so the folder that it is in needs a new comparison", c.inSide(c.side, was))
		default:
			return nil, changed("“%s” was changed since the comparison", c.inSide(c.side, was))
		}
	}
	return deeper, nil
}

// isAs is isStill, but where a server shows times of its own, a rename can be a copy for it, and then everything in the trash has another one, and perhaps
// another stamp.
func (c *check) isAs(seen *compare.Saved, now wire.Entry, isInTrash bool) bool {
	if isInTrash && !c.facts(c.side).KeepsTimes && now.Kind == wire.File && seen.Kind == wire.File && seen.Size != nil && now.Size != nil {
		return *seen.Size == *now.Size
	}
	return isStill(seen, now)
}
