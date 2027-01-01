package vaults

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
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

// newSmall makes a small file, each time under the same temporary name, so that the next try finds what this one has left. Two encryptions of an empty
// file or of an id are never alike. So if an earlier upload is complete, exactly its bytes get the name, after a look at what they open to, and the
// connection below compares them once more right before the rename.
//
// Whatever else has the temporary name is half of such a file, or belongs to somebody else. It stays as it is, and this try gets a name of its own.
func (c changing) newSmall(ctx context.Context, path string, content []byte, isSame func([]byte) bool) (wire.Entry, error) {
	item := letters("vault file", c.o.c.ID, path)
	folder, name := split(path)
	temp := join(folder, names.Temporary(item, name))
	left, isThere, err := c.left(ctx, temp)
	switch {
	case err != nil:
		return wire.Entry{}, err
	case isThere && left != nil && isSame(left):
		content = left
	case isThere:
		return c.to.NewFile(ctx, c.o.at(path), content)
	}
	return c.to.NewFile(queue.WithNewFileItem(ctx, item), c.o.at(path), content)
}

// left reads what an earlier try has left under a temporary name. content is nil if nobody can use it: it is a link, a folder or too large, or does
// not open in the encrypted folder around the vault.
func (c changing) left(ctx context.Context, temp string) (content []byte, isThere bool, err error) {
	at := c.o.at(temp)
	isNone := func(err error) bool { return err == nil || !isOfServer(err) && ctx.Err() == nil }
	e, err := c.o.t.below.Look(ctx, at)
	switch {
	case isMissing(err):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case e.Kind != wire.File && e.Kind != wire.Foreign: // the folder around the vault knows no name of an unfinished copy
		return nil, true, nil
	}
	if isLink, err := c.o.t.below.IsLink(ctx, at); err != nil || isLink {
		return nil, isNone(err), err
	}
	content, err = c.o.files().Read(ctx, temp, cryptomator.MostSmall)
	switch {
	case isMissing(err): // another call has just given it its name
		return nil, false, nil
	case err != nil && isNone(err):
		return nil, true, nil
	}
	return content, true, err
}

// small makes a small file, and is content if one is there for which isSame is true.
func (c changing) small(ctx context.Context, path string, content []byte, isSame func([]byte) bool) error {
	_, err := c.newSmall(ctx, path, content, isSame)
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

// named writes the long name into an entry. If there is another one, from a name that the entry had before or from a copy that gets another name now, that
// goes into the shop first.
func (c changing) named(ctx context.Context, shop, entry string, n cryptomator.Name) error {
	bring := func() error {
		return c.bring(ctx, shop, letters(n.Long), entry+"/"+cryptomator.NameFile, []byte(n.Long), is([]byte(n.Long)))
	}
	err := bring()
	if !errors.Is(err, errOccupied) {
		return err
	}
	item := strings.ToLower(rand.Text())
	err = c.to.Move(ctx, queue.Move{Item: item, Connection: c.o.base.Connection, From: c.o.at(entry + "/" + cryptomator.NameFile).Path,
		To: c.o.at(shop + "/rest-" + item).Path, Kind: wire.File})
	if err != nil && !isMissing(err) {
		return c.o.error(err, nil)
	}
	return bring()
}

// bring makes a small file in a shop and brings it into an entry with one rename. In the entry itself, half of it or a file whose name nobody knows any
// more could stay after a crash. Then the entry would never count as one with only a name again, and nobody would take it away. key is for the name in
// the shop: another one for each content that is not the same.
func (c changing) bring(ctx context.Context, shop, key, to string, content []byte, isSame func([]byte) bool) error {
	made := shop + "/made-" + key
	if err := c.small(ctx, made, content, isSame); err != nil {
		return err
	}
	err := c.to.Move(ctx, queue.Move{Item: letters(made, to), Connection: c.o.base.Connection, From: c.o.at(made).Path, To: c.o.at(to).Path, Kind: wire.File})
	if err == nil || ctx.Err() != nil {
		return c.o.error(err, nil)
	}
	// It can be there from the last time, or only the answer was lost.
	there, readErr := c.o.files().Read(ctx, to, cryptomator.MostSmall)
	switch {
	case readErr == nil && isSame(there):
		return nil
	case readErr == nil && errors.Is(err, queue.ErrExists):
		return errOccupied
	case errors.Is(err, queue.ErrExists):
		err = cmp.Or(readErr, err)
	}
	return c.o.error(err, nil)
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

// away deletes something of ours that an app can find, and so can have put something into: an entry from which the thing itself has gone, or the place of a folder
// to which nothing leads. It goes into the shop of an item with one rename, and only there, where nobody else puts anything, is it certain what is in it.
// If anything is not ours, it goes back.
//
// The error is errStopped if nothing was taken away, or if it is back. After every other one, something of an app can be in the shop, where nobody finds it. So
// whoever has a row for the step has to come back.
func (c changing) away(ctx context.Context, item, at string, kind wire.EntryKind) error {
	// The last call can have done it, and have ended before it was deleted. An FTP server does not say that of a rename.
	if isThere, err := c.has(ctx, at); err != nil {
		return c.o.error(err, nil)
	} else if !isThere {
		return c.sweepOf(ctx, item)
	}
	name := rest + letters(at)
	if kind == wire.Folder {
		name = restOf(at)
	}
	for isAgain := false; ; isAgain = true {
		shop, err := c.shop(ctx, item)
		if err != nil && ctx.Err() == nil && !isOfServer(err) { // then it stays where it is
			return errStopped
		} else if err != nil {
			return err
		}
		err = c.to.Move(ctx, queue.Move{Item: letters(item, "away", at), Connection: c.o.base.Connection, From: c.o.at(at).Path, To: c.o.at(shop + "/" + name).Path, Kind: kind})
		if errors.Is(err, queue.ErrExists) && !isAgain { // one from an earlier try, which was made once more since
			if err := c.clears(ctx, shop); err != nil {
				return err
			}
			continue
		} else if err != nil && hasNotMoved(err, false) {
			return errStopped
		} else if err != nil {
			return c.o.error(err, nil)
		}
		return c.clears(ctx, shop)
	}
}

// A folder that goes away is called in the shop by where it was, so that whoever finds it there can bring it back.
const rest = "rest-"

func restOf(at string) string { return rest + gatheredName(at) }

func placeOfRest(name string) (at string, is bool) {
	name, is = strings.CutPrefix(name, rest)
	if !is || len(name) < placeSize {
		return "", false
	}
	at, is = placeOfGathered(name[:placeSize])
	if entry := name[placeSize:]; entry != "" {
		at, is = at+"/"+entry, is && isEntry(entry)
	}
	return at, is
}

// clears deletes a shop into which something went away. What is in that and not ours goes back first, and the error is errStopped then. This also holds for what
// an earlier engine has left there: an app can have put something into it right before. That something of ours could not be deleted is no error.
func (c changing) clears(ctx context.Context, shop string) error {
	l, err := c.o.t.below.List(ctx, c.o.at(shop))
	if missingForErase(err) {
		return nil
	} else if err != nil {
		return c.o.error(err, nil)
	}
	var stopped error
	unsure := isUnsure(l) // and what it shows can still go back
	for _, e := range l.Entries {
		at, is := placeOfRest(e.Name)
		if !is || e.Kind != wire.Folder {
			continue
		}
		inside, err := c.o.t.below.List(ctx, c.o.at(shop+"/"+e.Name))
		if err != nil {
			return c.o.error(err, nil)
		}
		isOurs := onlyName
		if !isEntry(lastPart(at)) {
			isOurs = onlyOurPlace
		}
		unsure = cmp.Or(unsure, isUnsure(inside))
		if all := namesOf(inside); len(all) == 0 || isOurs(all) { // an engine that has ended can have begun with it
			continue
		}
		stopped = errStopped
		err = c.to.Move(ctx, queue.Move{Item: strings.ToLower(rand.Text()), Connection: c.o.base.Connection, From: c.o.at(shop + "/" + e.Name).Path, To: c.o.at(at).Path, Kind: wire.Folder})
		if errors.Is(err, queue.ErrExists) {
			return wire.Errorf(wire.CodeRemoteError, "another program has saved something twice with a name that was just left, and the first one cannot go back there. It is in %q on the server", c.o.at(shop).Path)
		} else if err != nil {
			return c.o.error(err, nil)
		}
	}
	if unsure == nil {
		_ = c.sweep(ctx, shop)
	}
	// Once something is back, the next call would find it at the old name and take it for the thing that was moved. Only one entry goes into a shop at a time, so
	// there is nothing else that could go back.
	return cmp.Or(stopped, unsure)
}

// isUnsure returns an error if something can be in a folder of ours that its list does not show. Over FTP no list is certain, also if nothing is missing in it. The
// next one would say the same, so the folder stays, and the step is over.
func isUnsure(l wire.Listing) error {
	switch isNothingMissing := l.Next == nil && l.Lost == "" && !l.Unseen && len(l.Dead) == 0; {
	case listedAll(l):
		return nil
	case isNothingMissing:
		return errStopped
	}
	return wire.Errorf(wire.CodeRemoteError, "the server does not show everything in the trash of the vault. Try again")
}

// settled is the answer of a step that has come to its end but for what it leaves. late is the error of what tidies that up. If nobody knows whether something of
// an app is in it, the step is not over: the queue has the only row that leads there, so it has to ask once more.
func settled(err, late error) error {
	switch {
	case late == nil, errors.Is(late, errStopped):
		return err
	case hasNotMoved(late, false): // which is not said of the step
		return wire.Errorf(wire.CodeRemoteError, "what was left in the vault could not be tidied up yet: %s", late.Error())
	}
	return unclear(late)
}

// sweep deletes a shop with everything in it, where nothing can be of anybody else. It is no error if there is none.
func (c changing) sweep(ctx context.Context, shop string) error {
	operation, item := split(shop)
	return c.o.error(c.erase(ctx, operation, []queue.Erased{{ID: item, Name: item, Kind: wire.Folder}}), nil)
}

// sweepOf clears the shop of an item, if it has one.
func (c changing) sweepOf(ctx context.Context, item string) error {
	shop, err := c.shopOf(ctx, item)
	if err != nil || shop == "" {
		return err
	}
	return c.clears(ctx, shop)
}

// onlyName is for an entry from which the thing itself has gone.
func onlyName(names []string) bool { return len(names) == 1 && names[0] == cryptomator.NameFile }

// onlyOurPlace is for the place of a folder to which nothing leads, with the entry that it was about to get, or as a program makes one that is missing.
func onlyOurPlace(names []string) bool {
	return !slices.ContainsFunc(names, func(name string) bool { return name != cryptomator.BackupFile && name != newEntry })
}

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
	_ = c.away(ctx, item, place, wire.Folder)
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
	same := func(written []byte) bool {
		if len(written) != len(sealed) {
			return false // the backup of a root directory also opens to zero bytes, but is not an empty file
		}
		plain, err := o.keys.OpenSmall(written)
		return err == nil && string(plain) == string(content)
	}
	if !to.name.IsShort() {
		made, err := c.newSmall(ctx, to.content(), sealed, same)
		if err != nil {
			if isTaken, askErr := c.has(ctx, to.entry); askErr == nil && isTaken {
				err = queue.ErrExists
			}
			return wire.Entry{}, c.error(err, to)
		}
		return thing.Entry(made), nil
	}
	// The queue has no row for it. So the next try for the same name finds what this one has left.
	item := letters("new file", c.o.c.ID, to.key())
	for try := 1; ; try++ {
		shop, err := c.shop(ctx, item)
		if err != nil {
			return wire.Entry{}, err
		}
		made, err := c.longFile(ctx, item, shop, to, sealed, same)
		if err == nil {
			_ = c.sweep(ctx, shop)
			return thing.Entry(made), nil
		}
		if isTaken, askErr := c.has(ctx, to.entry); askErr == nil && isTaken {
			err = queue.ErrExists
		} else if (isMissing(err) || errors.Is(err, queue.ErrDamaged)) && try < 3 { // another call for the same name has just taken the shop away
			continue
		}
		if errors.Is(err, queue.ErrExists) || errors.As(err, new(*queue.Refused)) {
			_ = c.sweep(ctx, shop)
		}
		return wire.Entry{}, c.error(err, to)
	}
}

func (c changing) longFile(ctx context.Context, item, shop string, to target, sealed []byte, same func([]byte) bool) (made wire.Entry, err error) {
	entry := shop + "/" + newEntry
	if err := c.to.MakeFolder(ctx, c.o.at(entry)); err != nil {
		return made, err
	}
	if err := c.named(ctx, shop, entry, to.name); err != nil {
		return made, err
	}
	content := entry + "/" + cryptomator.ContentFile
	err = c.bring(ctx, shop, "content", content, sealed, same)
	if errors.Is(err, errOccupied) {
		err = wire.Errorf(wire.CodeChanged, "the file that was prepared for “%s” in the vault has other content", to.path)
	}
	if err == nil {
		made, err = c.o.t.below.Look(ctx, c.o.at(content))
	}
	if err != nil {
		return made, err
	}
	err = c.to.Move(ctx, queue.Move{Item: item, Connection: c.o.base.Connection, From: c.o.at(entry).Path, To: c.o.at(to.entry).Path, Kind: wire.Folder})
	c.o.forget(to.key())
	return made, err
}
