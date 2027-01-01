package volume

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file lays over the lists of a server what this computer knows better: what our own steps have done there since, how programs have
// left the files that they have sent, and the changes that the server does not have yet.

const (
	// ownFor is how long a list can be shown after it was asked for. What a step of ours has done before that is in every list.
	ownFor = listLimit + longestList + time.Minute
	// mostShown is how many files that we have sent are in memory. The table has half as many.
	mostShown = 20_000
)

// own is what a step of ours, or a question about one name, has found at a place.
type own struct {
	entry   wire.Entry
	isGone  bool
	isTaken bool      // a step of ours has taken it away, and nobody has seen anything there since
	isWhole bool      // see nodeOf
	at      time.Time // when that was known, or when it was asked for
	modeAt  time.Time // when a program has changed who can use it, which is newer than the rest
}

// forgotten is a folder that has gone from its place, or has come there, and when.
type forgotten struct {
	wire.Location
	when time.Time
}

// sentFile is a file of ours at the server. text is the version that programs have seen while it was not sent yet.
type sentFile struct {
	changes.SentFile
	text  string
	timed time.Time // when a program has given it another time at the server
}

// textOf is the version of a file of ours of which nobody has seen another one.
func textOf(n int64) string { return ours + decimal(n) }

// ours is in front of the versions that programs have written on this computer. Those of a server begin with a size or a word.
const ours = "here "

// half is behind the version of a file whose program was killed.
const half = "-"

// notes writes down what is at a place at the server. The caller holds the lock.
func (w *writes) notes(at wire.Location, is own) {
	folder, name := folderAndName(at)
	old := w.own[folder][name]
	isUnknown := is.entry.Mode == 0 // to the queue
	if is.entry.Kind == old.entry.Kind && is.modeAt.IsZero() && (isUnknown || old.modeAt.After(is.at)) {
		is.entry.Mode, is.modeAt = old.entry.Mode, old.modeAt
	}
	is.isTaken = is.isGone && (is.isTaken || old.isTaken)
	if e := w.places[at]; e != nil && is.entry.Mode == 0 && is.entry.Kind == wire.File {
		is.entry.Mode = uint32(e.mode)
	}
	if now := time.Now(); now.Sub(w.ownSince) > time.Minute {
		w.ownSince = now
		for folder, all := range w.own {
			maps.DeleteFunc(all, func(_ string, is own) bool { return now.Sub(is.at) > ownFor && now.Sub(is.modeAt) > ownFor })
			if len(all) == 0 {
				delete(w.own, folder)
			}
		}
	}
	if w.own[folder] == nil {
		w.own[folder] = map[string]own{}
	}
	is.entry.Name, is.entry.Path = name, at.Path
	w.own[folder][name] = is
}

func folderAndName(at wire.Location) (folder wire.Location, name string) {
	_, name = split(at.Path)
	return folderOf(at), name
}

// opens is told what an open has found out about a file, which is newer than what a step of ours has left there. The caller holds the lock.
func (w *writes) opens(at wire.Location, now own) {
	folder, name := folderAndName(at)
	switch is, isKnown := w.own[folder][name]; {
	case !isKnown || is.at.After(now.at):
	case now.entry.Kind == "" && !now.isGone:
		delete(w.own[folder], name)
	default:
		w.notes(at, now)
	}
}

// forgetsBelow drops what is known of everything in a folder that is gone or was not there before, as of a moment. isFolder is false if nobody knows
// whether it is one. The caller holds the lock.
func (w *writes) forgetsBelow(at wire.Location, isFolder bool, when time.Time) {
	isBelow := func(other wire.Location) bool { return other.Connection == at.Connection && isIn(other.Path, at.Path) }
	wasListed := false
	for _, l := range w.lists {
		if isBelow(l.at) && l.key.name == "" {
			w.remove(l)
			wasListed = true
		}
	}
	isAsked := false
	for other := range w.links {
		isAsked = isAsked || isBelow(other)
	}
	if wasListed || isFolder || isAsked {
		w.links = map[wire.Location]linkAnswer{} // and not only without these, because an answer about them can still be on its way
	}
	if wasListed || isFolder {
		w.forgotten = append(slices.DeleteFunc(w.forgotten, func(f forgotten) bool { return time.Since(f.when) > ownFor }), forgotten{at, when})
	}
	maps.DeleteFunc(w.silent, func(other wire.Location, _ *silence) bool { return isBelow(other) }) // that was about another folder
	maps.DeleteFunc(w.own, func(folder wire.Location, _ map[string]own) bool { return isBelow(folder) })
	maps.DeleteFunc(w.sent, func(folder wire.Location, _ map[string]sentFile) bool { return isBelow(folder) })
	w.sendings++
}

// taken returns the names, as programs see them, of what steps of ours have taken out of a folder. What a newer list has is there again: if it
// goes a second time, that was somebody else.
func (v *view) taken(dir Node, began time.Time, isListed func(shown string) bool) map[string]bool {
	c, taken := v.common, map[string]bool{}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writes == nil {
		return taken
	}
	all := c.writes.own[v.place(dir.Path)]
	for name, is := range all {
		shown := v.shown(name)
		if is.isTaken && is.at.Before(began) && isListed(shown) {
			is.isTaken = false
			all[name] = is
		}
		if is.isTaken {
			taken[shown] = true
		}
	}
	return taken
}

// isFrom reports whether a list of a folder, or news of something in it, is from before another one came to its place, or before it has gone.
// The caller holds the lock.
func (w *writes) isFrom(at wire.Location, began time.Time) bool {
	return slices.ContainsFunc(w.forgotten, func(f forgotten) bool {
		return f.Connection == at.Connection && isIn(at.Path, f.Path) && began.Before(f.when)
	})
}

// hasLeft returns changed if the folder above a place has gone since a program has named it: what began there now would wait for a folder that
// never comes back. It is for a transaction, after Steps.Busy. errLeaving: a step for what has the place, or for a folder above it, is over, and
// memory does not know yet how it has ended, see whenKnown.
func (w *writes) hasLeft(at wire.Location, since time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, step := range w.leaving {
		if slices.ContainsFunc(step.places, func(place wire.Location) bool { return place.Connection == at.Connection && isIn(at.Path, place.Path) }) {
			return errLeaving
		}
	}
	if w.isFrom(at, since) {
		return errOtherFile
	}
	return nil
}

// whenKnown does something with such a transaction. After errLeaving, it waits for a moment and tries again. Only the disk of this computer can
// make that long.
func (w *writes) whenKnown(ctx context.Context, do func() error) error {
	for {
		err := do()
		if !errors.Is(err, errLeaving) {
			return err
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// leaving is a step that takes something away from its place, and brings it to another one if there is a second place.
type leaving struct {
	writes *writes
	places []wire.Location
	id     string                        // of a folder, see idOf: when the step is over, another one can have the place
	over   map[wire.Location]*wire.Entry // only for a rename over a file: what was at both places, see over.go
}

// leaves is for such a step. Whoever calls it says done when memory knows how the step has ended. Until then, nothing may begin at the places or below
// them: a version that was to replace the file would wait for one that has gone, and one at the new place would be a conflict with nobody.
func (w *writes) leaves(is thing, to ...wire.Location) (what changes.Thing, step *leaving) {
	w.mu.Lock()
	what, step = is.Thing, &leaving{w, append([]wire.Location{is.At}, to...), w.idOf(is.At), nil}
	w.mu.Unlock()
	hasBegun := false
	what.Leaves = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !hasBegun && step.writes != nil {
			hasBegun = true
			w.leaving = append(w.leaving, step)
		}
	}
	return what, step
}

// done can be called more than once, also before the step has begun.
func (l *leaving) done() {
	w := l.writes
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	l.writes = nil
	w.leaving = slices.DeleteFunc(w.leaving, func(other *leaving) bool { return other == l })
}

// inTurn waits until memory knows how the steps have ended that were at the same places before this one. The queue does one after the other there, but
// the programs that wait for them can hear of it in any order: a file that this one has just brought would be gone from its folder if the end of the
// deletion before it came last. ctx is that of the program. If its time is over, nobody waits any more.
func (l *leaving) inTurn(ctx context.Context) {
	w := l.writes
	_ = w.whenKnown(ctx, func() error {
		w.mu.Lock()
		defer w.mu.Unlock()
		own := slices.Index(w.leaving, l)
		if slices.ContainsFunc(w.leaving[:max(own, 0)], func(before *leaving) bool { return slices.ContainsFunc(before.places, l.isAt) }) {
			return errLeaving
		}
		return nil
	})
}

func (l *leaving) isAt(at wire.Location) bool { return slices.Contains(l.places, at) }

// loads finds out what we have sent into a folder, before its first list is shown. Then hasSent keeps that up to date.
func (w *writes) loads(ctx context.Context, folder wire.Location) error {
	w.mu.Lock()
	isKnown, sendings := w.sent[folder] != nil, w.sendings
	w.mu.Unlock()
	if isKnown {
		return nil
	}
	all := map[string]sentFile{}
	err := w.with.DB.Read(ctx, func(tx *sql.Tx) error {
		for _, ignoreCase := range []bool{false, true} { // the rows were written with the one or the other
			files, err := changes.SentIn(tx, folder, ignoreCase)
			if err != nil {
				return err
			}
			for name, f := range files {
				all[name] = sentFile{SentFile: f, text: textOf(f.Base.Version)}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	isOld := w.sendings != sendings
	if w.sent[folder] == nil && !isOld {
		w.sent[folder] = all
	}
	w.mu.Unlock()
	if isOld { // something was sent meanwhile, or has another place
		return w.loads(ctx, folder)
	}
	return nil
}

// lockWith takes the lock when memory knows what we have sent into a folder, also after an error. The news of a step can have made it forget that
// since the list came, and then the files would have other numbers and times for a moment.
func (w *writes) lockWith(ctx context.Context, folder wire.Location) error {
	for {
		err := w.loads(ctx, folder)
		w.mu.Lock()
		if err != nil || w.sent[folder] != nil {
			return err
		}
		w.mu.Unlock()
	}
}

// hasSent notes a file that the server has from us by now. The caller holds the lock.
func (w *writes) hasSent(f sentFile) {
	w.sendings++
	folder, name := folderAndName(f.At)
	if all := w.sent[folder]; all == nil {
		return // loads finds it in the table
	} else if old, isKnown := all[name]; isKnown && old.Base.Version == f.Base.Version && f.text == textOf(f.Base.Version) {
		return // told twice
	}
	w.sent[folder][name] = f
	count := 0
	for _, all := range w.sent {
		count += len(all)
	}
	if count > mostShown {
		clear(w.sent)
	}
}

// isIt reports whether a server shows exactly the file that we have sent.
func (f sentFile) isIt(e wire.Entry) bool {
	was := f.Base.MTime
	switch {
	case e.Kind != wire.File || e.Size == nil || *e.Size != f.Base.Size:
		return false
	case e.MTime != nil || e.Listed == nil:
		return isSameTime(e.MTime, was)
	}
	return was != nil && changes.IsListedAs(*e.Listed, *was)
}

// known is what is known of a name at the server.
type known struct {
	wire.Entry
	said    time.Time
	isWhole bool // see nodeOf
	// isHidden says that something can have the name that programs do not see, such as a link that leads nowhere. Only looks knows that.
	isHidden bool
}

// at returns the newest that is known of a name in a folder at the server: from the list, which can be nil, from an open, or from a step
// of ours. The name is that of the server. The caller holds the lock.
func (w *writes) at(folder wire.Location, l *lines, shown, name string) (is known, isThere bool) {
	i, isListed := int32(0), false
	if l != nil {
		if i, isListed = l.by[shown]; isListed && l.entries[i].Name == name {
			is, isThere = known{Entry: l.entries[i], said: l.began}, true
			if f, isFound := l.found[shown]; isFound && !f.isInDoubt {
				is, isThere = known{Entry: f.now, said: f.said, isWhole: is.Size == nil}, !f.isGone
			}
		} else {
			is.said, isListed = l.began, false
		}
	}
	o, isKnown := w.own[folder][name]
	if isKnown && !o.at.Before(is.said) {
		is, isThere = known{Entry: o.entry, said: o.at, isWhole: o.isWhole}, !o.isGone
	}
	if is.Mode == 0 && isListed && l.entries[i].Kind == is.Kind { // which only lists have
		is.Mode = l.entries[i].Mode
	}
	if o.modeAt.After(is.said) && o.entry.Kind == is.Kind {
		is.Mode = o.entry.Mode
	}
	if was, _ := w.between(folder, name); was != nil && !(isThere && looksLike(is.Entry, *was)) {
		mode := cmp.Or(was.Mode, is.Mode)
		is.Entry, is.isWhole, isThere = *was, false, true
		if is.Mode = mode; isKnown && is.said.Equal(o.at) { // that was the new file, and whoever begins with the old one has to hear of it, see hasChanged
			is.said = o.at.Add(-1)
		}
	}
	is.Name, is.Path = name, join(folder.Path, name)
	w.asBefore(wire.Location{Connection: folder.Connection, Path: is.Path}, &is.Entry)
	return is, isThere
}

// nodeAt turns that into what programs see, if there is no change at the place. The caller holds the lock.
func (w *writable) nodeAt(folder wire.Location, dir string, is known) Node {
	c := w.writes
	n := nodeOf(join(dir, is.Name), is.Entry, is.said, is.isWhole)
	// Each volume that shows a place has to give the same answer, and no two connections.
	at := wire.Location{Connection: folder.Connection, Path: is.Path}
	if n.Kind == wire.Folder {
		n.File = fileOf(c.idOf(at), n.Kind, n.Version)
		return n
	}
	if f, isOurs := c.sent[folder][is.Name]; isOurs && f.isIt(is.Entry) {
		n.File, n.MTime, n.Version = f.File, new(f.Shown), f.text
		return n
	}
	if e := c.places[at]; e != nil && e.isAsSent(is.Entry) { // the table has only the last ones, and a program can have one of those before open
		n.File, n.MTime, n.Version = e.file, e.at, e.text
		return n
	}
	n.File = c.numberOf(at, n.Version)
	return n
}

// nodeOfEdit is what programs see of a change. If another volume has moved it out of this one, it keeps the path that it had here. The
// caller holds the lock.
func (w *writable) nodeOfEdit(e *edit, was string) Node {
	path, isInside := w.inside(e.row.At)
	if !isInside {
		path = was
	}
	return Node{Path: path, File: e.file, Kind: wire.File, Size: e.size, MTime: e.at, Version: e.text, IsWeak: e.isWeak, Mode: e.mode}
}

// inside returns the path that a place has in this volume. It can be that another volume has moved something out of its folder.
func (w *writable) inside(at wire.Location) (path string, ok bool) {
	if at.Connection != w.view.at.Connection || !isIn(at.Path, w.view.at.Path) {
		return at.Path, false
	}
	return strings.TrimPrefix(strings.TrimPrefix(at.Path, w.view.at.Path), "/"), true
}

// Look implements View.
func (w *writable) Look(ctx context.Context, folder Node, name string) (Node, error) {
	if !isUsable(name) || isHidden(folder.Path, name, wire.File) {
		return Node{}, missing(name)
	}
	c, dir := w.writes, w.place(folder.Path)
	if err := c.ready(ctx); err != nil {
		return Node{}, err
	}
	c.passesBetween(ctx, dir, name)
	c.mu.Lock()
	own, _ := w.nameIn(dir, nil, name)
	at := w.place(join(folder.Path, own))
	if c.timing[at] != nil || c.lateAt(at) != nil { // or whoever does something with it next would name a file that the server does not have any more
		c.mu.Unlock()
		if err := c.whenTimed(ctx, at); err != nil {
			return Node{}, err
		}
		c.mu.Lock()
	}
	if e := c.places[at]; e != nil && e.isShown() {
		defer c.mu.Unlock()
		return w.nodeOfEdit(e, ""), nil
	}
	// A step of ours has just been there, so the list has not to be read once more for this name. But if only a question has found nothing
	// there, the list can know more, see isUnsure. As long as the program of a rename over a file does not know its end, everybody finds what was there.
	_, isBetween := c.between(dir, own)
	if is, isKnown := c.own[dir][own]; !isBetween && isKnown && is.isGone == is.isTaken && time.Since(is.at) <= shortestProof && c.sent[dir] != nil {
		defer c.mu.Unlock()
		if is.isGone || isHidden(folder.Path, name, is.entry.Kind) {
			return Node{}, missing(name)
		}
		return w.nodeAt(dir, folder.Path, known{Entry: is.entry, said: is.at, isWhole: is.isWhole}), nil
	}
	c.mu.Unlock()
	l, err := w.linesFor(ctx, folder, name)
	err = cmp.Or(err, c.lockWith(ctx, dir))
	for round := 1; err == nil && round < mostRounds && c.isFrom(dir, l.began); round++ { // as in List
		c.mu.Unlock()
		l, err = w.linesFor(ctx, folder, name)
		err = cmp.Or(err, c.lockWith(ctx, dir))
	}
	defer c.mu.Unlock()
	if err != nil {
		// The way to what is only on this computer has to be there, also while the server is not.
		if code := wire.CodeOf(err); code != wire.CodePathNotFound && code != wire.CodeNotAFolder && c.hasBelow(at) {
			return w.nodeAt(dir, folder.Path, known{Entry: wire.Entry{Name: own, Path: at.Path, Kind: wire.Folder}}), nil
		}
		return Node{}, err
	}
	own, _ = w.nameIn(dir, l, name)
	if e := c.places[w.place(join(folder.Path, own))]; e != nil && e.isShown() { // only the list says how the server writes the name
		return w.nodeOfEdit(e, ""), nil
	}
	is, isThere := c.at(dir, l, name, own)
	switch {
	case !isThere && l.died[name]: // as in View.Look
		return Node{}, l.isUnsure(name)
	case !isThere || isHidden(folder.Path, name, is.Kind):
		if _, isBetween := c.between(dir, own); isBetween {
			return Node{}, errTooBusy
		}
		return Node{}, missing(name)
	}
	return w.nodeAt(dir, folder.Path, is), nil
}

// nameIn returns how the server writes a name that programs see. A ／ can be written in two ways, and what is there says in which. If nothing
// is, isKnown is false, and the name has a quote sign. The caller holds the lock.
func (w *writable) nameIn(folder wire.Location, l *lines, shown string) (name string, isKnown bool) {
	if l != nil {
		if i, isListed := l.by[shown]; isListed {
			return l.entries[i].Name, true
		}
	}
	c, quoted := w.writes, w.listed(shown)
	plain := names.WriteSlash(quoted, "／")
	if plain == quoted {
		return quoted, true
	}
	for _, name := range []string{quoted, plain} {
		if _, isOwn := c.own[folder][name]; isOwn || c.folders[folder][name] || c.hasBelow(wire.Location{Connection: folder.Connection, Path: join(folder.Path, name)}) {
			return name, true
		}
	}
	return quoted, false
}

// Written implements Writable.
func (w *writable) Written(folder Node, name string) (string, bool) {
	w.writes.mu.Lock()
	defer w.writes.mu.Unlock()
	return w.nameIn(w.place(folder.Path), nil, name)
}

// Here implements Writable.
func (w *writable) Here(folder Node, name string) (Node, bool) {
	w.writes.mu.Lock()
	defer w.writes.mu.Unlock()
	dir := w.place(folder.Path)
	own, _ := w.nameIn(dir, nil, name)
	if e := w.writes.places[w.place(join(folder.Path, own))]; e != nil && e.isShown() {
		return w.nodeOfEdit(e, ""), true
	}
	return Node{}, false
}

// nameOf is nameIn for something that a program does with a name. A new one is written as the server does it.
func (w *writable) nameOf(ctx context.Context, folder Node, shown string) (string, error) {
	c, dir := w.writes, w.place(folder.Path)
	c.mu.Lock()
	name, isKnown := w.nameIn(dir, nil, shown)
	c.mu.Unlock()
	if isKnown {
		return name, nil
	}
	l, err := w.linesFor(ctx, folder, shown)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	name, isKnown = w.nameIn(dir, l, shown)
	c.mu.Unlock()
	if isKnown {
		return name, nil
	}
	slash, err := w.with.Steps.Slash(ctx, dir)
	return names.WriteSlash(name, slash), err
}

func (w *writable) listed(name string) string {
	if w.with.Listed == nil {
		return name
	}
	return w.with.Listed(name)
}

// hasBelow reports whether something that programs see only here is below a place. The caller holds the lock.
func (w *writes) hasBelow(at wire.Location) bool {
	for _, e := range w.edits {
		if e.isShown() && e.row.At != at && e.row.At.Connection == at.Connection && isIn(e.row.At.Path, at.Path) {
			return true
		}
	}
	return false
}

// List implements View.
func (w *writable) List(ctx context.Context, folder Node) ([]Named, error) {
	c := w.writes
	if err := c.ready(ctx); err != nil {
		return nil, err
	}
	c.passesBetween(ctx, w.place(folder.Path), "")
	for round := 1; ; round++ {
		l, err := w.linesOf(ctx, folder, "", "")
		if err != nil {
			return nil, err
		}
		err = c.lockWith(ctx, w.place(folder.Path))
		if err == nil && round < mostRounds && c.isFrom(w.place(folder.Path), l.began) { // meanwhile it has got another name, and what programs have saved in it is there
			c.mu.Unlock()
			continue
		}
		defer c.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return w.overlaid(folder, l), l.isLost()
	}
}

// over returns what programs see in a folder.
func (w *writable) over(folder Node, l *lines) []Named {
	w.writes.mu.Lock()
	defer w.writes.mu.Unlock()
	return w.overlaid(folder, l)
}

// overlaid is over for whoever holds the lock.
func (w *writable) overlaid(folder Node, l *lines) []Named {
	c, at := w.writes, w.place(folder.Path)
	all := make([]Named, 0, len(l.entries))
	add := func(shown, name string) {
		if e := c.places[wire.Location{Connection: at.Connection, Path: join(at.Path, name)}]; e != nil && e.isShown() {
			all = append(all, Named{shown, w.nodeOfEdit(e, "")})
		} else if is, isThere := c.at(at, l, shown, name); isThere && !isHidden(folder.Path, name, is.Kind) {
			all = append(all, Named{shown, w.nodeAt(at, folder.Path, is)})
		}
	}
	for i, e := range l.entries {
		add(l.shown[i], e.Name)
	}
	more := map[string]bool{}
	for name := range c.own[at] {
		more[name] = true
	}
	for name := range c.folders[at] {
		more[name] = true
	}
	for _, name := range c.namesBetween(at) {
		more[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(more)) {
		if shown := w.shown(name); isUsable(shown) {
			if _, isListed := l.by[shown]; !isListed {
				add(shown, name)
			}
		}
	}
	return all
}

// Now implements Writable.
func (w *writable) Now(file Node) Node {
	c, at := w.writes, w.place(file.Path)
	_ = c.lockWith(context.Background(), folderOf(at)) // memory has forgotten what we have sent into a folder that has another name
	defer c.mu.Unlock()
	if e := c.files[file.File]; e != nil && e.isShown() {
		return w.nodeOfEdit(e, file.Path)
	}
	if f, isOurs := c.sent[folderOf(at)][at.Path[strings.LastIndexByte(at.Path, '/')+1:]]; isOurs && f.File == file.File {
		file.Size, file.MTime, file.Version = f.Base.Size, new(f.Shown), f.text
		if is, isThere := w.listedAt(at); file.IsWeak && isThere { // a file with a new time can be one whose versions differ
			if now := w.nodeAt(folderOf(at), "", is); now.File == file.File {
				file.IsWeak = now.IsWeak
			}
		}
	}
	// Half a file is nowhere any more. As long as its version is the last that somebody has seen, he must hear how long it is, or he would take
	// what he has read for all of it, and never ask for the rest and get the error.
	text, _, _ := strings.Cut(strings.TrimPrefix(file.Version, ours), ".")
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		if e := c.contents[n]; e != nil && e.failed != nil {
			file.Size, file.MTime, file.Version = e.size, e.at, e.text
		}
	}
	file.Mode = w.modeAt(at, file)
	return file
}

// stillAt returns what is known of a place at the server, and whether that is still the same file or folder. The caller holds the lock.
func (w *writable) stillAt(at wire.Location, was Node) (is known, isThere, isIt bool) {
	is, isThere = w.listedAt(at)
	now := w.nodeAt(folderOf(at), "", is)
	// After a step of people, only the File of a file is another one.
	return is, isThere, isThere && now.Kind == was.Kind && (now.File == was.File || now.Kind == wire.File && now.Version == was.Version)
}

// modeAt is who can use a file or a folder at the server by now. The caller holds the lock.
func (w *writable) modeAt(at wire.Location, was Node) fs.FileMode {
	if is, _, isIt := w.stillAt(at, was); isIt && is.Mode != 0 {
		return fs.FileMode(is.Mode)
	}
	return was.Mode
}

// Room implements Writable.
func (w *writable) Room() int64 {
	room := w.with.Spool.Room()
	w.writes.mu.Lock()
	defer w.writes.mu.Unlock()
	for _, e := range w.writes.spare() {
		room += e.size
	}
	return room
}

// Longest implements Writable.
func (w *writable) Longest(folder Node) int {
	return w.common.files.Room(w.place(folder.Path)).longest()
}

// Open implements View, for a program that nobody can name.
func (w *writable) Open(ctx context.Context, file Node) (Reader, error) {
	return w.OpenFor(ctx, file, Access{}, Program{})
}

// looks asks the server what it has at a place, and remembers that.
func (w *writable) looks(ctx context.Context, path string) (is known, isThere bool, err error) {
	c, at := w.writes, w.place(path)
	dir, name := split(path)
	l, err := w.anew(ctx, Node{Path: dir, Kind: wire.Folder}, name, w.shown(name))
	if err != nil {
		return known{}, false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, isBetween := c.between(folderOf(at), name); isBetween { // and what is there for this moment is no news
		is, isThere = c.at(folderOf(at), l, w.shown(name), name)
		return is, isThere, nil
	}
	i, isThere := l.by[w.shown(name)]
	if is.isHidden = !isThere && l.hasOthers; isThere {
		is.Entry = l.entries[i]
	}
	if !c.own[folderOf(at)][name].at.After(l.began) { // or a step of ours has been there while the answer was on its way
		c.notes(at, own{entry: is.Entry, isGone: !isThere, at: l.began})
	}
	now := c.own[folderOf(at)][name]
	is.Entry, is.said = now.entry, now.at
	return is, !now.isGone, nil
}

// spelled returns a name in a folder that is the same one for the server and not for programs, or "".
func (w *writable) spelled(folder Node, l *lines, name string, except string) string {
	key := names.Key(name, true)
	c, at := w.writes, w.place(folder.Path)
	c.mu.Lock()
	defer c.mu.Unlock()
	is := func(other string) bool { return other != name && other != except && names.Key(other, true) == key }
	for other := range c.folders[at] {
		if is(other) {
			return other
		}
	}
	for other := range c.own[at] {
		if _, isStill := c.at(at, l, w.shown(other), other); isStill && is(other) {
			return other
		}
	}
	if l != nil {
		if shown, isThere := l.spelled()[key]; isThere {
			other := l.entries[l.by[shown]].Name
			if _, isStill := c.at(at, l, shown, other); isStill && is(other) {
				return other
			}
		}
	}
	return ""
}

// listedAt returns what is known of a place without asking anybody. The caller holds the lock.
func (w *writable) listedAt(at wire.Location) (is known, isThere bool) {
	c := w.writes
	folder, name := folderAndName(at)
	path, _ := w.inside(folder)
	var l *lines
	if list := c.lists[listKey{w.view, path, ""}]; list != nil {
		l = list.known()
	}
	return c.at(folder, l, w.shown(name), name)
}

// isTaken reports whether the server has something at a place, as far as any volume knows that shows it: another one can have moved a file to where the one
// through which a program has it open shows nothing. The caller holds the lock.
func (w *writes) isTaken(at wire.Location) bool {
	folder, name := folderAndName(at)
	for l := range w.listed[folder] {
		if l.key.name != "" {
			continue
		}
		if _, isThere := w.at(folder, l.known(), l.key.view.shown(name), name); isThere {
			return true
		}
	}
	_, isThere := w.at(folder, nil, name, name)
	return isThere
}

// neighbours returns some names that a folder at the server has beside one: if none of them is there later, it is another folder. It is for a
// transaction: a step that takes one of them away takes it off again too, see changes.Moved, or it has begun already.
func (w *writable) neighbours(at wire.Location) (some []string) {
	const most = 3
	c := w.writes
	folder, own := folderAndName(at)
	path, _ := w.inside(at)
	dir, _ := split(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	is := c.lists[listKey{w.view, dir, ""}]
	if is == nil || is.known() == nil {
		return nil
	}
	l := is.known()
	var perhaps []string // if one of these is there, it is the same folder, and if not, that says nothing
	for i, e := range l.entries {
		place := wire.Location{Connection: at.Connection, Path: join(folder.Path, e.Name)}
		isLeaving := slices.ContainsFunc(c.leaving, func(step *leaving) bool { return step.isAt(place) }) // perhaps it has gone already
		if _, isThere := c.at(folder, l, l.shown[i], e.Name); !isThere || isLeaving || e.Name == own {
			continue
		} else if _, isOther := is.others[l.shown[i]]; isOther { // people have taken it away since, or have put something there
			if len(perhaps) < most {
				perhaps = append(perhaps, changes.WasTaken+e.Name)
			}
		} else if some = append(some, e.Name); len(some) == most {
			return some
		}
	}
	return append(some, perhaps[:min(len(perhaps), most-len(some))]...)
}

// hasChanged reports whether a step of ours has brought something else to a place since the server was asked what it has there, or has taken it
// away. What a program saves would have the wrong base then, and be a conflict with nobody, or wait for a file that has gone. The caller holds
// the lock.
func (w *writes) hasChanged(at wire.Location, was known, wasThere bool) bool {
	folder, name := folderAndName(at)
	now, isKnown := w.own[folder][name]
	if !isKnown || !now.at.After(was.said) {
		return false
	}
	if now.isGone || !wasThere {
		return now.isGone == wasThere
	}
	return !(&pair{base: w.baseOf(folder, was), seen: was.Entry}).isIt(w.baseOf(folder, known{Entry: now.entry, said: now.at}))
}

// baseOf is what a program has seen of a file, if it was shown this.
func (w *writes) baseOf(folder wire.Location, is known) changes.Base {
	if f, isOurs := w.sent[folder][is.Name]; isOurs && f.isIt(is.Entry) {
		return f.Base
	}
	return BaseOf(is.Entry, is.said)
}

// BaseOf is what somebody has seen of a file if the server has shown it like this at a moment.
func BaseOf(e wire.Entry, said time.Time) changes.Base {
	b := changes.Base{Size: changes.NoSize, MTime: cmp.Or(e.MTime, e.Listed), IsWeak: e.MTime == nil || nodeOf("", e, said, false).IsWeak}
	if e.Size != nil {
		b.Size = *e.Size
	}
	return b
}
