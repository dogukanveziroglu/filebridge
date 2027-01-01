package vaults

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file changes what is in a vault. One step of the queue is several at the server, and the engine can end between any two of them. The order of
// them is in docs/design/cryptomator.md, "Several steps at the server", and these rules are why it is so:
//
//   - After each request, a thing is there under exactly one name, the old or the new one.
//   - What is not complete is never at a place where an app shows it. A new entry is put together in the trash, or in the place of the new folder, to
//     which nothing leads yet, and gets its name with one rename.
//   - Nothing in DataFolder is ever deleted where it is, because an app can be putting something there at this moment. What is of no use any more goes into
//     the trash with one rename, and is deleted there.
//   - Ids are read again right before something is changed, see Shared.
//
// What a server does with a request whose answer was lost, and how long that can take, is a matter of the connection below.

// Shared is how old the answer about a folder may be for a change in it. Copies side by side into one folder would ask the same thousands of times.
const Shared = 2 * time.Second

// Writes is what the steps ask of the connection below. It is queue.Files there, and the places are those at the server. Only the steps of a vault get
// one: for everybody else, its folder is a place at which nothing can be changed.
type Writes interface {
	MakeFolder(ctx context.Context, at wire.Location) error
	NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error)
	Move(ctx context.Context, m queue.Move) error
	CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error
	TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error)
	Tidy(ctx context.Context, at wire.Location)
	Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error
	Mark(ctx context.Context, u queue.Upload) error
	TimeStep(ctx context.Context, marker queue.Upload) (time.Duration, error)
	Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error)
	Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error
	Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error)
	Discard(ctx context.Context, u queue.Upload) error
	SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error)
}

// changing is an open vault in which something is changed.
type changing struct {
	o  *opened
	to Writes
}

func (o *opened) changing() changing { return changing{o, o.t.To(o.c.ID)} }

// changes opens a vault for a change in a folder, and finds that.
func (t *Table) changes(ctx context.Context, folder wire.Location) (c changing, in step, err error) {
	o, err := t.open(ctx, folder.Connection)
	if err != nil {
		return c, in, err
	}
	in, err = o.folderAt(ctx, folder.Path)
	return o.changing(), in, err
}

// folderAt finds a folder in which something is about to change.
func (o *opened) folderAt(ctx context.Context, path string) (step, error) {
	way, err := o.walk(ctx, path, Shared)
	if err != nil {
		return step{}, err
	}
	return way[len(way)-1], nil
}

// from is the opposite of at: it returns a path at the server from the folder of the vault on.
func (o *opened) from(path string) string {
	return strings.TrimPrefix(strings.TrimPrefix(path, o.base.Path), "/")
}

func split(path string) (folder, name string) {
	i := strings.LastIndexByte(path, '/')
	return path[:max(i, 0)], path[i+1:]
}

// target is the name of something in a folder of a vault, and where its entry is.
type target struct {
	in     step
	name   cryptomator.Name
	entry  string // from the folder of the vault on
	path   string // as the user knows it
	folder []step // the way to the folder that it is in
}

// targetOf finds a place. Nothing need be there.
func (o *opened) targetOf(ctx context.Context, path string) (target, error) {
	return o.targetWithin(ctx, path, Shared)
}

func (o *opened) targetWithin(ctx context.Context, path string, fresh time.Duration) (t target, err error) {
	folder, name := split(path)
	if name == "" {
		return t, wire.Errorf(wire.CodeBadRequest, "the path must not contain empty names or end with /").WithField("path")
	}
	if t.folder, err = o.walk(ctx, folder, fresh); err != nil {
		return t, err
	}
	t.in, t.path = t.folder[len(t.folder)-1], path
	if t.name, err = sealed(t.in, name); errors.Is(err, cryptomator.ErrName) {
		return t, wire.Errorf(wire.CodeBadRequest, "a vault cannot have the name “%s”", name).WithField("path")
	} else if err != nil {
		return t, o.explained(err, path)
	}
	t.entry, err = t.in.entry(t.name)
	return t, o.explained(err, path)
}

// key is that of the entry in what is known about the vault.
func (t target) key() string { return t.in.keyOf(t.name.Stored) }

// content is where the bytes of a file with this name are.
func (t target) content() string {
	if t.name.IsShort() {
		return t.entry + "/" + cryptomator.ContentFile
	}
	return t.entry
}

// error gives an error the names that the user knows.
func (c changing) error(err error, all ...target) error {
	named := places{}
	for _, t := range all {
		named[t.entry] = t.path
		if place, err := t.in.place(); err == nil {
			named[place] = cmpPath(t.in.path, c.o.saved().Label)
		}
	}
	return c.o.error(err, named)
}

// small makes a small file, and is content if one is there for which isSame is true.
func (c changing) small(ctx context.Context, path string, content []byte, isSame func([]byte) bool) error {
	_, err := c.to.NewFile(ctx, c.o.at(path), content)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	// It can be there from the last time, or only the answer was lost.
	if is, readErr := c.o.files().Read(ctx, path, cryptomator.MostSmall); readErr == nil && isSame(is) {
		return nil
	} else if errors.Is(err, queue.ErrExists) && readErr == nil {
		return errOccupied
	} else if errors.Is(err, queue.ErrExists) {
		err = cmp.Or(readErr, err)
	}
	return c.o.error(err, nil)
}

// errOccupied means that a small file has another content.
var errOccupied = errors.New("another file is there")

func is(content []byte) func([]byte) bool {
	return func(there []byte) bool { return string(there) == string(content) }
}

// named writes the long name into an entry with a short one. If there is another one, from a name that the entry had before or from a copy that gets
// another name now, that goes away first.
func (c changing) named(ctx context.Context, item, entry string, n cryptomator.Name) error {
	err := c.small(ctx, entry+"/"+cryptomator.NameFile, []byte(n.Long), is([]byte(n.Long)))
	if !errors.Is(err, errOccupied) {
		return err
	}
	if err := c.away(ctx, item, entry+"/"+cryptomator.NameFile, wire.File, nil); err != nil {
		return err
	}
	return c.small(ctx, entry+"/"+cryptomator.NameFile, []byte(n.Long), is([]byte(n.Long)))
}

// steps is the name of the operation in the trash in which everybody puts together what is not complete. Each step has a folder of its own there.
const steps = "steps"

// shop makes the folder in the trash in which a step puts together a new entry, and into which goes what it leaves. The names are those of a trash, so
// everything there can be deleted for good in the way of one. An item is unique for ever, and so is its shop.
func (c changing) shop(ctx context.Context, item string) (string, error) {
	path, err := c.to.TrashFolder(ctx, c.o.base, steps)
	if err == nil {
		path += "/" + item
		err = c.to.MakeFolder(ctx, wire.Location{Connection: c.o.base.Connection, Path: path})
	}
	if err != nil {
		return "", c.o.error(err, places{"": c.o.saved().Label})
	}
	return c.o.from(path), nil
}

// newEntry is the name of an entry that is not complete, in a shop or in the place of a new folder.
const newEntry = "new"

// away deletes something of ours. isOurs looks at what is in a folder, once it is at a place at which nobody else puts anything: if it is false, the
// thing goes back.
func (c changing) away(ctx context.Context, item, at string, kind wire.EntryKind, isOurs func(names []string) bool) error {
	// The last call can have done it, and have ended before it was deleted. An FTP server does not say that of a rename.
	if isThere, err := c.has(ctx, at); err != nil {
		return c.o.error(err, nil)
	} else if !isThere {
		if shop := c.shopOf(ctx, item); shop != "" {
			return c.sweep(ctx, shop)
		}
		return nil
	}
	shop, err := c.shop(ctx, item)
	if err != nil {
		return err
	}
	name := "rest-" + letters(at)
	m := queue.Move{Item: letters(item, "away", at), Connection: c.o.base.Connection, From: c.o.at(at).Path, To: c.o.at(shop + "/" + name).Path, Kind: kind}
	if err = c.to.Move(ctx, m); err != nil {
		return c.o.error(err, nil)
	}
	if isOurs != nil {
		l, err := c.o.t.below.List(ctx, c.o.at(shop+"/"+name))
		if err != nil {
			return c.o.error(err, nil)
		}
		if !listedAll(l) || !isOurs(namesOf(l)) {
			m.Item, m.From, m.To = letters(item, "back", at), m.To, m.From
			return cmp.Or(c.o.error(c.to.Move(ctx, m), nil), errStopped)
		}
	}
	return c.sweep(ctx, shop)
}

// sweep deletes a shop with everything in it. It is no error if there is none.
func (c changing) sweep(ctx context.Context, shop string) error {
	operation, item := split(shop)
	return c.o.error(c.erase(ctx, operation, []queue.Erased{{ID: item, Name: item, Kind: wire.Folder}}), nil)
}

// onlyName is for an entry from which the thing itself has gone.
func onlyName(names []string) bool { return len(names) == 1 && names[0] == cryptomator.NameFile }

// A page, a hidden entry or a broken link can hide something the next operation would change.
func listedAll(l wire.Listing) bool {
	return l.Complete && l.Next == nil && l.Lost == "" && !l.Unseen && len(l.Dead) == 0
}

// isEmpty reports whether an entry has only its long name.
func (c changing) isEmpty(ctx context.Context, entry string) bool {
	l, err := c.o.t.below.List(ctx, c.o.at(entry))
	return err == nil && listedAll(l) && onlyName(namesOf(l)) && l.Entries[0].Kind == wire.File
}

// MakeFolder makes a folder of a vault and those above it, see queue.Files. The place of each comes first and then its entry: if that ends in between,
// there is a place to which nothing leads, and no entry that leads nowhere, which an app neither shows nor deletes.
func (t *Table) MakeFolder(ctx context.Context, at wire.Location) error {
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return err
	}
	_, err = o.walk(ctx, at.Path, Shared)
	if err == nil || !isMissing(err) || at.Path == "" || ctx.Err() != nil {
		return err
	}
	above, name := split(at.Path)
	if above != "" {
		if err := t.MakeFolder(ctx, wire.Location{Connection: at.Connection, Path: above}); err != nil {
			return err
		}
	}
	if name == "" {
		return wire.Errorf(wire.CodeBadRequest, "the path must not contain empty names or end with /").WithField("path")
	}
	to, err := o.targetOf(ctx, at.Path)
	if err != nil {
		return err
	}
	return o.changing().folder(ctx, to)
}

func (c changing) folder(ctx context.Context, to target) error {
	if err := c.o.isThere(ctx, to.in); err != nil { // without its disk, the folders above the new one would be made anew
		return err
	}
	folder := c.o.keys.NewFolder()
	place, err := folder.Path()
	if err != nil {
		return c.o.explained(err, to.path)
	}
	backup, err := folder.Backup()
	if err != nil {
		return c.o.explained(err, to.path)
	}
	item := letters("new folder", folder.ID())
	entry := place + "/" + newEntry // in the place of the new folder: in that of the old one, it could come back after somebody has deleted it
	if err := c.to.MakeFolder(ctx, c.o.at(place)); err != nil {
		return c.error(err, to)
	}
	if err := c.small(ctx, place+"/"+cryptomator.BackupFile, backup, is(backup)); err != nil {
		return c.error(err, to)
	}
	if err := c.to.MakeFolder(ctx, c.o.at(entry)); err != nil {
		return c.error(err, to)
	}
	if err := c.small(ctx, entry+"/"+cryptomator.DirFile, []byte(folder.ID()), is([]byte(folder.ID()))); err != nil {
		return c.error(err, to)
	}
	if to.name.IsShort() {
		if err := c.small(ctx, entry+"/"+cryptomator.NameFile, []byte(to.name.Long), is([]byte(to.name.Long))); err != nil {
			return c.error(err, to)
		}
	}
	asked := time.Now()
	err = c.to.Move(ctx, queue.Move{Item: item, Connection: c.o.base.Connection, From: c.o.at(entry).Path, To: c.o.at(to.entry).Path, Kind: wire.Folder})
	c.o.forget(to.key())
	if err == nil {
		c.o.isFolder(to.key(), folder.ID(), to.name.Long, asked)
		return nil
	}
	if !errors.Is(err, queue.ErrExists) {
		return c.error(err, to)
	}
	// Somebody else has just made something with this name. If that is a folder, all is well, and only ours has to go.
	_, askErr := c.o.ask(ctx, to.in, to.name, to.path, time.Now())
	_ = c.away(ctx, item, place, wire.Folder, func(all []string) bool {
		for _, name := range all {
			if name != cryptomator.BackupFile && name != newEntry {
				return false
			}
		}
		return true
	})
	return askErr
}

// NewFile makes a file, and replaces nothing. content is as the server gets it, with its head.
func (t *Table) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return wire.Entry{}, err
	}
	to, err := o.targetOf(ctx, at.Path)
	if err != nil {
		return wire.Entry{}, err
	}
	sealed, err := o.keys.SealSmall(content)
	if err != nil {
		return wire.Entry{}, o.explained(err, at.Path)
	}
	c := o.changing()
	thing := Thing{Location: o.at(to.content()), Shown: at, o: o, entry: to.entry}
	if !to.name.IsShort() {
		made, err := c.to.NewFile(ctx, thing.Location, sealed)
		if err != nil {
			return wire.Entry{}, c.error(err, to)
		}
		return thing.Entry(made), nil
	}
	// The queue has no row for it. So the next try for the same name finds what this one has left.
	item := letters("new file", to.key())
	shop, err := c.shop(ctx, item)
	if err != nil {
		return wire.Entry{}, err
	}
	made, err := c.longFile(ctx, item, shop, to, sealed)
	if err != nil {
		if errors.Is(err, queue.ErrExists) || errors.As(err, new(*queue.Refused)) {
			_ = c.sweep(ctx, shop)
		}
		return wire.Entry{}, c.error(err, to)
	}
	_ = c.sweep(ctx, shop)
	return thing.Entry(made), nil
}

func (c changing) longFile(ctx context.Context, item, shop string, to target, sealed []byte) (made wire.Entry, err error) {
	entry := shop + "/" + newEntry
	if err := c.to.MakeFolder(ctx, c.o.at(entry)); err != nil {
		return made, err
	}
	if err := c.small(ctx, entry+"/"+cryptomator.NameFile, []byte(to.name.Long), is([]byte(to.name.Long))); err != nil {
		return made, err
	}
	content := c.o.at(entry + "/" + cryptomator.ContentFile)
	if made, err = c.to.NewFile(ctx, content, sealed); errors.Is(err, queue.ErrExists) {
		made, err = c.o.t.below.Look(ctx, content) // from the last try, and it has nothing in it either
	}
	if err != nil {
		return made, err
	}
	err = c.to.Move(ctx, queue.Move{Item: item, Connection: c.o.base.Connection, From: c.o.at(entry).Path, To: c.o.at(to.entry).Path, Kind: wire.Folder})
	c.o.forget(to.key())
	return made, err
}
