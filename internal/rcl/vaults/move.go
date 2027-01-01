package vaults

import (
	"context"
	"errors"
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
	// Only a request from the queue to ask leaves the unfinished work alone. A retry can still have to tidy up a successful rename.
	finish := !m.Ask
	if kind == wire.Folder && !m.Ask && to.in.trash == "" {
		if err := c.isNotInside(ctx, from, to); err != nil {
			if !isAgain || !isMissing(err) {
				return unsent(err, isAgain)
			}
			m.Ask = true // the first call may already have succeeded. Only find out where it went.
		}
	}
	defer func() {
		o.forget(from.key())
		o.forget(to.key())
	}()
	m.Connection = o.base.Connection
	isOne := from.name == to.name || !from.name.IsShort() && !to.name.IsShort() || kind != wire.File && from.name.IsShort() != to.name.IsShort()
	if isOne {
		return c.error(c.rename(ctx, m, kind, from, to, finish), from, to)
	}
	return c.error(c.exchange(ctx, m, kind, from, to, finish), from, to)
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
func (c changing) rename(ctx context.Context, m queue.Move, kind wire.EntryKind, from, to target, finish bool) error {
	isAgain, item := m.Again || m.Ask, m.Item
	isLonger, isShorter := to.name.IsShort() && !from.name.IsShort(), from.name.IsShort() && !to.name.IsShort()
	if isLonger && !m.Ask {
		_, err := c.o.t.below.Look(ctx, c.o.at(from.entry))
		if err == nil {
			err = c.named(ctx, item, from.entry, to.name)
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
	if err == nil && isShorter && finish {
		_ = c.away(ctx, item, to.entry+"/"+cryptomator.NameFile, wire.File, nil)
	}
	return err
}

// exchange is Move where what makes the entry goes out of one and into another one, because one of them has a short name and is a file, or both have one.
// For a moment there is an entry with only a long name, which the apps show and cannot open. Every other way would have the thing under two names
// for a moment, or under none.
func (c changing) exchange(ctx context.Context, m queue.Move, kind wire.EntryKind, from, to target, finish bool) error {
	isAgain, item := m.Again || m.Ask, m.Item
	what := map[wire.EntryKind]string{wire.File: cryptomator.ContentFile, wire.Folder: cryptomator.DirFile, wire.Link: cryptomator.LinkFile}[kind]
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
	if !finish {
		return err
	}
	switch {
	case err == nil && from.name.IsShort():
		_ = c.away(ctx, item, from.entry, wire.Folder, onlyName)
	case err == nil:
		if shop := c.shopOf(ctx, item); shop != "" {
			_ = c.sweep(ctx, shop)
		}
	case to.name.IsShort() && hasNotMoved(err, isAgain) && c.isEmpty(ctx, to.entry): // the queue has the row for it, so it is ours
		_ = c.away(ctx, item, to.entry, wire.Folder, onlyName)
	}
	return err
}

// prepare makes the entry for a long name, without what makes it one. The error says what it means for the move.
func (c changing) prepare(ctx context.Context, m *queue.Move, to target, what string) error {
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
		err = c.named(ctx, m.Item, entry, to.name)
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
		_ = c.sweep(ctx, shop)
		return err
	}
	return err
}

// An existing entry can belong to another program. Only a matching name on its own is ready for the rename.
// With the expected payload as well, ask about the previous rename without sending another one.
func (c changing) prepared(ctx context.Context, to target, what string) (done bool, err error) {
	l, err := c.o.t.below.List(ctx, c.o.at(to.entry))
	if err != nil {
		return false, err
	}
	if !listedAll(l) {
		return false, wire.Errorf(wire.CodeRemoteError, "the server does not show everything at %q in the vault. Try again", to.path)
	}
	named := false
	for _, e := range l.Entries {
		switch {
		case e.Kind != wire.File:
			return false, errOtherEntry(to.path)
		case e.Name == cryptomator.NameFile && !named:
			named = true
		case e.Name == what && !done:
			done = true
		default:
			return false, errOtherEntry(to.path)
		}
	}
	if !named {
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
