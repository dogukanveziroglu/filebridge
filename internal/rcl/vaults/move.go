package vaults

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// unsent marks an error of a step that has asked the server for no change yet. If the last call for the same thing has, nobody knows what that has
// done, and a folder that is missing now proves nothing.
func unsent(err error, isAgain bool) error {
	switch {
	case err == nil, errors.As(err, new(*queue.Refused)):
		return err
	case !isAgain && wire.CodeOf(err) == wire.CodePathNotFound: // it says all by itself
		return err
	case !isAgain:
		return refused(err)
	}
	return unclear(err)
}

// refused is for a call that has asked for no change.
func refused(err error) error {
	if errors.As(err, new(*queue.Refused)) {
		return err
	}
	return &queue.Refused{Err: err, Unsent: true}
}

// unclear returns an error after which nobody knows what has happened, without the code of an answer.
func unclear(err error) error {
	switch known, is := errors.AsType[*wire.Error](err); {
	case !is:
		return err
	case known.Code == wire.CodePathNotFound, known.Code == wire.CodeNotAFolder, known.Code == wire.CodeChanged:
		open := *known
		open.Code = wire.CodeRemoteError
		return &open
	}
	return err
}

// hasNotMoved reports whether an error of Move says for certain that the thing is where it was.
func hasNotMoved(err error, isAgain bool) bool {
	return errors.Is(err, queue.ErrExists) || errors.Is(err, queue.ErrCannotMove) || errors.Is(err, queue.ErrNotMoved) || errors.As(err, new(*queue.Refused)) ||
		!isAgain && wire.CodeOf(err) == wire.CodePathNotFound
}

// isOver reports whether nothing comes to the new place any more after an error of Move.
func isOver(err error, isAgain bool) bool {
	return hasNotMoved(err, isAgain) || errors.Is(err, queue.ErrNotShown)
}

// kindOfTarget finds out what something is, where nobody has said it.
func (c changing) kindOfTarget(ctx context.Context, t target) (wire.EntryKind, error) {
	kind, err := c.o.kindOf(ctx, t.entry, t.name)
	switch {
	case err != nil:
		return "", c.error(err, t)
	case kind == cryptomator.File:
		return wire.File, nil
	case kind == cryptomator.Link:
		return wire.Link, nil
	}
	return wire.Folder, nil // also a damaged one, which goes as a whole
}

// Move gives something another name, or puts it into another folder or the trash, see queue.Files. There is one request after which it has the new name,
// and before that it has the old one. That is the request for which the queue has its row: what comes before it prepares the new entry, and what comes
// behind it takes the old one away.
func (t *Table) Move(ctx context.Context, m queue.Move) error {
	isAgain := m.Again || m.Ask
	o, err := t.open(ctx, m.Connection)
	if err != nil {
		return unsent(err, isAgain)
	}
	c := o.changing()
	// A previous attempt can have seen different parents, even a moment ago. Moving a folder under its own id loses its last name.
	fresh := Shared
	if isAgain || m.Kind != wire.File && m.Kind != wire.Link {
		fresh = 0
	}
	from, err := o.targetWithin(ctx, m.From, fresh)
	if err != nil {
		return unsent(err, isAgain)
	}
	to, err := o.targetWithin(ctx, m.To, fresh)
	if err != nil {
		return unsent(err, isAgain)
	}
	kind := m.Kind
	if kind != wire.File && kind != wire.Folder && kind != wire.Link {
		if kind, err = c.kindOfTarget(ctx, from); isMissing(err) && isAgain {
			kind, err = c.kindOfTarget(ctx, to)
		}
		if err != nil {
			return unsent(err, isAgain)
		}
	}
	if kind == wire.Folder && !m.Ask && to.in.trash == "" {
		if err := c.isNotInside(ctx, from, to); err != nil {
			if !isAgain || !isMissing(err) {
				return unsent(err, isAgain)
			}
			m.Ask = true // the first call may already have succeeded. Only find out where it went.
		}
	}
	var going error
	if kind == wire.Folder && !m.Ask && from.in.trash != "" { // deleting it for good can have ended in the middle
		isGoing, err := c.undoes(ctx, from.in.trash, from.name.Stored, func() {})
		if err != nil {
			return unsent(err, isAgain)
		} else if isGoing {
			going = &queue.Refused{Err: wire.Errorf(wire.CodeChanged, "“%s” is being deleted for good, and a part of it can be gone, so it cannot be put back. Delete it once more", lastPart(from.path)), Lasting: true}
			if !isAgain {
				return going
			}
			m.Ask = true // the first call can have been before that
		}
	}
	defer func() {
		o.forget(from.key())
		o.forget(to.key())
	}()
	m.Connection = o.base.Connection
	isOne := from.name == to.name || !from.name.IsShort() && !to.name.IsShort() || kind != wire.File && from.name.IsShort() != to.name.IsShort()
	if isOne {
		err = c.rename(ctx, m, kind, from, to)
	} else {
		err = c.exchange(ctx, m, kind, from, to)
	}
	if going != nil && errors.Is(err, queue.ErrNotMoved) {
		return going
	}
	return c.error(err, from, to)
}

// isNotInside refuses to put a folder into itself. Every other server does that, but here the places of all folders are side by side, so it would take
// the rename, and then nothing leads to the folder any more. The paths do not always say it: two entries can lead to one folder, and somebody can have
// given one another name meanwhile.
func (c changing) isNotInside(ctx context.Context, from, to target) error {
	is, err := c.o.ask(ctx, from.in, from.name, from.path, time.Now())
	if err != nil {
		if errors.As(err, new(noFolder)) { // a damaged one can go, and nothing is in it
			return nil
		}
		return err
	}
	for _, s := range to.folder {
		if s.folder.ID() == is.id {
			return &queue.Refused{Err: wire.Errorf(wire.CodeBadRequest, "“%s” cannot be moved into itself", from.path), Lasting: true}
		}
	}
	return nil
}

// rename is Move where the entry itself gets the new name. For a folder and a link it is a folder with either form of its name, and only the file with
// the long one comes before that or goes after it. Until then there is one file more in an entry, which disturbs nobody.
func (c changing) rename(ctx context.Context, m queue.Move, kind wire.EntryKind, from, to target) error {
	isAgain, item := m.Again || m.Ask, m.Item
	isLonger, isShorter := to.name.IsShort() && !from.name.IsShort(), from.name.IsShort() && !to.name.IsShort()
	if isLonger && !m.Ask {
		_, err := c.o.t.below.Look(ctx, c.o.at(from.entry))
		if err == nil {
			var shop string
			if shop, err = c.shop(ctx, item); err == nil {
				err = c.named(ctx, shop, from.entry, to.name)
			}
		} else if isMissing(err) { // it is there already, or Move says what that means
			err = nil
		}
		if err != nil {
			return unsent(err, isAgain)
		}
	}
	m.From, m.To, m.Kind = c.o.at(from.entry).Path, c.o.at(to.entry).Path, kind
	if kind != wire.File || from.name.IsShort() {
		m.Kind = wire.Folder
	}
	err := c.to.Move(ctx, m)
	if err == nil && (isLonger || isShorter) { // otherwise every kind of entry is one with the new name too
		err = c.isAlone(ctx, m, to, payloadOf(kind))
	}
	if err == nil && kind == wire.Folder {
		err = c.isOutside(ctx, m, from, to)
	}
	switch {
	case err == nil && isShorter: // nobody can have put anything into that, and it disturbs nobody
		_ = c.away(ctx, item, to.entry+"/"+cryptomator.NameFile, wire.File)
	case isLonger && (err == nil || isOver(err, isAgain)):
		_ = c.sweepOf(ctx, item) // only the long name was made there
	}
	return err
}

// payloadOf is the file in an entry that says what it is.
func payloadOf(kind wire.EntryKind) string {
	return map[wire.EntryKind]string{wire.File: cryptomator.ContentFile, wire.Folder: cryptomator.DirFile, wire.Link: cryptomator.LinkFile}[kind]
}

// isOutside looks after the rename of a folder into another one whether the way there still leads to that, and not through the folder itself. Somebody can have
// put the new folder around it into it at the same moment, and then neither of them can be reached any more. Whoever was the second one of two sees it here, and
// takes its own rename back.
func (c changing) isOutside(ctx context.Context, m queue.Move, from, to target) error {
	if from.in.trash != "" || to.in.trash != "" || from.in.folder.ID() == to.in.folder.ID() {
		return nil
	}
	above, _ := split(to.path)
	way, err := c.o.walk(ctx, above, 0)
	if err != nil && !isMissing(err) && wire.CodeOf(err) != wire.CodeNotAFolder {
		return unclear(err)
	}
	why := wire.Errorf(wire.CodeChanged, "the folder into which “%s” was about to go has just got another place, so it stays where it was. Look at both, and try again", from.path)
	if err == nil && way[len(way)-1].folder.ID() == to.in.folder.ID() {
		is, err := c.o.ask(ctx, to.in, to.name, to.path, time.Now())
		if errors.As(err, new(noFolder)) { // a damaged one, in which nothing is
			return nil
		} else if err != nil {
			return unclear(err)
		}
		if !slices.ContainsFunc(way, func(s step) bool { return s.folder.ID() == is.id }) {
			return nil
		}
		why = wire.Errorf(wire.CodeBadRequest, "“%s” cannot be moved into itself", from.path)
	}
	return c.goesBack(ctx, m, to, &queue.Refused{Err: why, Lasting: true})
}

// goesBack takes the rename of a move back, and returns why if nothing has happened then.
func (c changing) goesBack(ctx context.Context, m queue.Move, to target, why error) error {
	err := c.to.Move(ctx, queue.Move{Item: letters(m.Item, "back"), Connection: m.Connection, From: m.To, To: m.From, Kind: m.Kind})
	if err != nil && hasNotMoved(err, false) { // the old name is taken too, for example, and what has it is not what somebody wanted to move
		return errOtherEntry(to.path)
	} else if err != nil {
		return unclear(err)
	}
	return why
}

// exchange is Move where what makes the entry goes out of one and into another one, because one of them has a short name and is a file, or both have one.
// For a moment there is an entry with only a long name, which the apps show and cannot open. Every other way would have the thing under two names
// for a moment, or under none.
//
// That entry goes as soon as it is certain that nothing comes into it, or that nothing is in it any more. So it does after a call that only asks: the queue
// forgets the move then, and nobody else knows what was made for it.
func (c changing) exchange(ctx context.Context, m queue.Move, kind wire.EntryKind, from, to target) error {
	isAgain, item := m.Again || m.Ask, m.Item
	what := payloadOf(kind)
	at, goal := from.entry, to.entry
	if from.name.IsShort() {
		at += "/" + what
	}
	if to.name.IsShort() {
		goal += "/" + what
		if err := c.prepare(ctx, &m, to, what); err != nil {
			return err
		}
	}
	m.From, m.To, m.Kind = c.o.at(at).Path, c.o.at(goal).Path, wire.File
	err := c.to.Move(ctx, m)
	if err == nil && to.name.IsShort() {
		err = c.isAlone(ctx, m, to, what)
	}
	if err == nil && kind == wire.Folder {
		err = c.isOutside(ctx, m, from, to)
	}
	switch {
	case err == nil && from.name.IsShort():
		return settled(err, c.away(ctx, item, from.entry, wire.Folder))
	case err == nil:
		return settled(err, c.sweepOf(ctx, item))
	case to.name.IsShort() && isOver(err, isAgain):
		if c.isEmpty(ctx, to.entry) { // the queue has the row for it, so it is ours
			return settled(err, c.away(ctx, item, to.entry, wire.Folder))
		}
		return settled(err, c.sweepOf(ctx, item))
	}
	return err
}

// isAlone looks at the entry with the new name after the rename. An app can have made something else with the same long name while only the name was there, which
// it takes for none. In one entry nobody finds either of the two. So ours goes back to where it was, and the name is that of the other one.
//
// And it can have put something of another kind in the place of the thing right before the rename. No app opens that in the form of an entry that it has now. So
// it goes back too, and nothing has happened.
func (c changing) isAlone(ctx context.Context, m queue.Move, to target, what string) error {
	isWhole := m.To == c.o.at(to.entry).Path // the whole entry was renamed, and not what is in it
	changed := &queue.Refused{Err: wire.Errorf(wire.CodeChanged, "another program has just put something else in the place of what was about to get the name “%s”. Look at it, and try again", to.path)}
	l, err := c.o.t.below.List(ctx, c.o.at(to.entry))
	if isWhole && err != nil && wire.CodeOf(err) == wire.CodeNotAFolder {
		m.Kind = wire.File
		return c.goesBack(ctx, m, to, changed)
	} else if err != nil {
		return unclear(err)
	}
	for _, e := range l.Entries {
		switch {
		case !isPayload(e.Name):
		case isWhole && e.Name != what:
			return c.goesBack(ctx, m, to, changed)
		case e.Name != what:
			return c.goesBack(ctx, m, to, queue.ErrExists)
		case e.Kind != wire.File && !isWhole:
			m.Kind = e.Kind
			return c.goesBack(ctx, m, to, changed)
		}
	}
	return nil
}

// isPayload reports whether a file in an entry says what that is.
func isPayload(name string) bool {
	return name == cryptomator.ContentFile || name == cryptomator.DirFile || name == cryptomator.LinkFile
}

// prepare makes the entry for a long name, without what makes it one. The error says what it means for the move.
func (c changing) prepare(ctx context.Context, m *queue.Move, to target, what string) error {
	if m.Again || m.Ask { // the last call can have ended with something in the shop that an app had saved here
		shop, err := c.shopOf(ctx, m.Item)
		if err != nil {
			return unclear(err)
		}
		if shop != "" {
			wasHere, err := c.has(ctx, shop+"/"+restOf(to.entry))
			if err == nil {
				err = c.clears(ctx, shop)
			}
			if wasHere && errors.Is(err, errStopped) {
				return queue.ErrExists
			} else if err = settled(nil, err); err != nil {
				return err
			}
		}
	}
	there, err := c.o.t.below.Look(ctx, c.o.at(to.entry))
	switch {
	case err == nil && !m.Again && !m.Ask:
		return queue.ErrExists
	case err == nil:
		if there.Kind != wire.Folder {
			return errOtherEntry(to.path)
		}
		done, err := c.prepared(ctx, to, what)
		m.Ask = m.Ask || done
		return unclear(err)
	case !isMissing(err):
		return unsent(err, m.Again || m.Ask)
	case m.Ask:
		return nil
	}
	shop, err := c.shop(ctx, m.Item)
	if err != nil {
		return unsent(err, m.Again)
	}
	entry := shop + "/" + newEntry
	if err = c.to.MakeFolder(ctx, c.o.at(entry)); err == nil {
		err = c.named(ctx, shop, entry, to.name)
	}
	if err != nil {
		return unsent(err, m.Again)
	}
	err = c.to.Move(ctx, queue.Move{Item: letters(m.Item, "entry"), Connection: c.o.base.Connection, From: c.o.at(entry).Path, To: c.o.at(to.entry).Path, Kind: wire.Folder})
	switch {
	case err == nil:
		return nil
	case m.Again:
		return unclear(err)
	case hasNotMoved(err, false):
		return settled(err, c.clears(ctx, shop))
	}
	return err
}

// An existing entry can belong to another program. Only a matching name on its own is ready for the rename.
// With the expected payload as well, ask about the previous rename without sending another one. If something else has come there beside that, isAlone goes on.
func (c changing) prepared(ctx context.Context, to target, what string) (done bool, err error) {
	l, err := c.o.t.below.List(ctx, c.o.at(to.entry))
	if err != nil {
		return false, err
	}
	if !listedAll(l) {
		return false, wire.Errorf(wire.CodeRemoteError, "the server does not show everything at %q in the vault. Try again", to.path)
	}
	named, other := false, false
	for _, e := range l.Entries {
		switch {
		case e.Kind != wire.File:
			return false, errOtherEntry(to.path)
		case e.Name == cryptomator.NameFile:
			named = true
		case e.Name == what:
			done = true
		case isPayload(e.Name):
			other = true
		default:
			return false, errOtherEntry(to.path)
		}
	}
	if !named || other && !done {
		return false, errOtherEntry(to.path)
	}
	long, err := c.o.files().Read(ctx, to.entry+"/"+cryptomator.NameFile, cryptomator.MostSmall)
	if err != nil {
		return false, err
	}
	if string(long) != to.name.Long {
		return false, errOtherEntry(to.path)
	}
	return done, nil
}

func errOtherEntry(path string) error {
	return wire.Errorf(wire.CodeRemoteError, "the entry for %q in the vault has changed. Check both places before trying again", path)
}

// CanMove returns the error with which Move certainly could not take a thing to the trash, see queue.Files.
func (t *Table) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return err
	}
	c := o.changing()
	from, err := o.targetOf(ctx, at.Path)
	if err != nil {
		return err
	}
	if kind != wire.File || from.name.IsShort() {
		kind = wire.Folder
	}
	return c.error(c.to.CanMove(ctx, o.at(from.entry), kind), from)
}

// SetTime gives a file another time, see queue.Files.
func (t *Table) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return before, now, err
	}
	file, err := o.targetOf(ctx, at.Path)
	if err != nil {
		return before, now, err
	}
	thing := o.fileAt(at, file)
	before, now, err = o.changing().to.SetTime(ctx, thing.Location, thing.Seen(seen), to)
	return thing.Entry(before), thing.Entry(now), thing.Error(err)
}

func (o *opened) fileAt(at wire.Location, t target) Thing {
	return Thing{Location: o.at(t.content()), Shown: at, o: o, entry: t.entry}
}
