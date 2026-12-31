package volume

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for a rename over a file if the server has both, as when a program writes a new file, needs longer for that than the queue waits, and
// then gives it the name of the old one. The queue puts the old one into the trash and then gives the new one the name, see internal/queue/over.go.
// Between the two, the server has nothing at that name. So until everybody knows how it has ended, programs find both files as they were before.

// replaced finds out what a rename replaces: the file that the program has last opened or saved at the new place, or if it has seen none, what is there.
// isThere is false if that has gone. changed: somebody else has put another one there.
func (w *writable) replaced(ctx context.Context, folder Node, name, path string, by Program) (is thing, isThere bool, err error) {
	for round := range 2 { // a version of ours can have got the name right after the first look, and the queue tells of that a moment later
		if round > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if _, _, err = w.looks(ctx, path); err == nil {
			is, err = w.thingAt(ctx, folder, name, by, false)
		}
		if err == nil || wire.CodeOf(err) != wire.CodeChanged {
			break
		}
	}
	if err == nil && is.node.Kind != wire.File {
		err = wire.Errorf(wire.CodeExists, "%q exists", path)
	}
	if err == nil && is.Seen != nil {
		if err = w.mayReplace(ctx, path); is.Change != 0 && err != nil && wire.CodeOf(err) == wire.CodePathNotFound {
			err = nil // the queue is just giving its next version the name, and the rename waits for that
		}
	}
	if err == nil && is.isFromList {
		c := w.writes
		c.mu.Lock()
		if c.baseFor(by, is.At, new(c.baseOf(folderOf(is.At), known{Entry: *is.Seen, said: time.Now()}))).Unknown {
			err = errOtherFile
		}
		c.mu.Unlock()
	}
	if err != nil && wire.CodeOf(err) == wire.CodePathNotFound {
		return is, false, nil
	}
	return is, err == nil, err
}

// between returns what a name in a folder counts as while such a rename is not over. was is nil if nobody knows it, see Steps.Between. The caller holds
// the lock.
func (w *writes) between(folder wire.Location, name string) (was *wire.Entry, is bool) {
	if len(w.leaving) > 0 {
		at := wire.Location{Connection: folder.Connection, Path: join(folder.Path, name)}
		for _, step := range w.leaving {
			if was := step.over[at]; was != nil {
				return was, true
			}
		}
	}
	step, is := w.with.Steps.Between(folder)[name]
	if is && !step.Ended.IsZero() && !w.own[folder][name].at.Before(step.Ended) { // memory has heard of the end before
		return nil, false
	}
	return step.Was, is
}

// namesBetween returns the names in a folder for which between knows something. The caller holds the lock.
func (w *writes) namesBetween(folder wire.Location) (names []string) {
	for _, step := range w.leaving {
		for at := range step.over {
			if in, name := folderAndName(at); in == folder {
				names = append(names, name)
			}
		}
	}
	return slices.AppendSeq(names, maps.Keys(w.with.Steps.Between(folder)))
}

// looksLike reports whether two answers can be about one version of a file. A list can say less.
func looksLike(a, b wire.Entry) bool {
	if a.Kind != b.Kind || a.Size == nil || b.Size == nil {
		return a.Kind == b.Kind && a.Size == b.Size
	}
	return *a.Size == *b.Size && (a.MTime == nil || b.MTime == nil || a.MTime.Equal(*b.MTime))
}

// whenOver waits until such a rename at a place is over: until then nobody can say where the server has the file.
func (w *writes) whenOver(ctx context.Context, at wire.Location) error {
	folder, name := folderAndName(at)
	isBetween := func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		_, is := w.between(folder, name)
		return is
	}
	if !isBetween() {
		return nil
	}
	ctx, cancel := hurry(ctx)
	defer cancel()
	for isBetween() {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	return nil
}

// passesBetween waits for a moment if such a rename is seen here through another connection, because then nobody knows what was there. A folder without a
// name means everything in it.
func (w *writes) passesBetween(ctx context.Context, folder wire.Location, name string) {
	for range 100 {
		isUnknown := false
		for own, is := range w.with.Steps.Between(folder) {
			isUnknown = isUnknown || is.Was == nil && (name == "" || name == own)
		}
		if !isUnknown {
			return
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			return
		}
	}
}

// waitsAMoment is for whoever tries again, because the queue tells of a step right after its transaction. Only the disk of this computer can make that long.
func (w *writes) waitsAMoment(ctx context.Context) error {
	select {
	case <-time.After(10 * time.Millisecond):
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// isReplacing says that another file is about to get the place of an edit, or not any more. See edit.isReplaced.
func (w *writes) isReplacing(at wire.Location, is bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e := w.places[at]; e != nil {
		e.isReplaced = is
	}
}

// isReplaced says that another file has got a place, with the version of ours that it is, or 0. Whoever has the old one open goes on with it. The caller
// holds the lock.
func (w *writes) isReplaced(at wire.Location, by int64) {
	folder, name := folderAndName(at)
	if e := w.places[at]; e != nil {
		e.isReplaced = true // it is not deleted: whoever writes to it gets a file of another name
	}
	if now, isOurs := w.sent[folder][name]; isOurs && now.Base.Version != by { // the queue can have told already
		delete(w.sent[folder], name)
	}
	w.goesAway(at, time.Time{})
}

// hasStayed is for a place of such a rename that has come to nothing, as far as anybody knows. The caller holds the lock.
func (w *writes) hasStayed(at wire.Location, when time.Time) {
	folder, name := folderAndName(at)
	if !w.own[folder][name].at.After(when) {
		delete(w.own[folder], name)
	}
	w.outdates(at, when, false)
}

// isSince returns when its file has got the name that it has. The caller holds the lock.
func (h *handle) isSince() time.Time {
	if h.named.After(h.began) {
		return h.named
	}
	return h.began
}

// looksInTrash is looksElsewhere for a file that was replaced since the program has opened it. It is in the trash of the server.
func (h *handle) looksInTrash(ctx context.Context, was Reader) (Reader, error) {
	w := h.volume
	c := w.writes
	c.mu.Lock()
	at, since, until := h.at, h.isSince(), h.left
	r, isReader := was.(*reader)
	var seen wire.Entry
	if isReader {
		seen = r.seen()
		seen.MTime = cmp.Or(h.timed, seen.MTime)
	}
	c.mu.Unlock()
	if !isReader {
		return nil, nil
	}
	place, err := w.with.Steps.Kept(ctx, at, since, until)
	path, isInside := w.inside(place)
	if err != nil || place.Path == "" || !isInside {
		return nil, nil // the old error says more
	}
	next, err := w.view.open(ctx, nodeOf(path, seen, time.Now(), false), true) // which looks whether it is the same one
	if err != nil {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if h.isClosed || h.edit != nil || h.reader != was {
		go next.Close()
		return nil, nil
	}
	h.reader, h.from, h.at, h.hasMoved, h.isGone = next, place, place, false, true
	go was.Close()
	return next, nil
}
