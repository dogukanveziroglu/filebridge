package vaults

import (
	"context"
	"errors"
	"io"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file brings files into a vault. A file with a name that is not shortened is one at the server too: it has its temporary name beside its place, and
// gets its name with one rename. For a longer name it needs a folder. That is put together in the shop of the upload, and gets the name once the file
// in it was proven. If a file with a long name is replaced, its folder is there already, and both files are in that.

// turned seals what an upload brings. before is what has to be done with the bytes before that, or nil.
func (o *opened) turned(before *queue.Turn) *queue.Turn {
	turn := &queue.Turn{}
	if before != nil {
		*turn = *before
	}
	inner, size := turn.NewSeal, turn.Size
	turn.Head = o.keys.Head()
	if inner != nil { // nobody can find the head of the inner file without opening the outer one
		turn.Head = 0
	}
	turn.Size = func(stored int64) (int64, error) {
		var err error
		if size != nil {
			stored, err = size(stored)
		}
		return o.keys.Stored(stored), err
	}
	turn.NewSeal = func(begin []byte) (func(io.Reader) io.Reader, error) {
		var seal *cryptomator.Seal
		var err error
		switch {
		case begin == nil:
			seal, err = o.keys.NewSeal()
		case inner != nil:
			return nil, queue.ErrExists
		default:
			if seal, err = o.keys.SealLike(begin); errors.Is(err, cryptomator.ErrDamaged) {
				return nil, queue.ErrExists
			}
		}
		if err != nil {
			return nil, o.explained(err, "")
		}
		if inner == nil {
			return seal.Reader, nil
		}
		in, err := inner(nil)
		return func(plain io.Reader) io.Reader { return seal.Reader(in(plain)) }, err
	}
	return turn
}

// Upload copies a file into a vault, see queue.Files.
func (t *Table) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (r queue.Receipt, err error) {
	o, err := t.open(ctx, u.Target.Connection)
	if err != nil {
		return r, refused(err)
	}
	c := o.changing()
	to, err := o.targetOf(ctx, u.Target.Path)
	if err != nil {
		return r, refused(err)
	}
	place, err := c.uploadsTo(ctx, u, to)
	if errors.Is(err, queue.ErrExists) {
		return r, queue.ErrExists
	} else if err != nil {
		return r, c.error(refused(err), to)
	}
	at := u.Target
	u.Target, u.Turn = o.at(place), o.turned(u.Turn)
	r, err = c.to.Upload(ctx, u, func(p queue.Progress) {
		p.Bytes, p.From = o.keys.SoFar(p.Bytes), o.keys.SoFar(p.From)
		if p.Half != nil && p.Half.Size > 0 {
			p.Half = new(*p.Half)
			p.Half.Shown = o.keys.SoFar(p.Half.Size)
		}
		progress(p)
	})
	if err != nil {
		return queue.Receipt{}, c.error(err, to)
	}
	thing := o.fileAt(at, to)
	if r.Shown != nil {
		r.Shown = compare.Save(thing.Entry(r.Shown.Entry()))
	}
	r.Size, err = thing.Plain(r.Size)
	return r, err
}

// uploadsTo returns where the content of an upload goes, and makes the folder for it if its name is long.
func (c changing) uploadsTo(ctx context.Context, u queue.Upload, to target) (string, error) {
	if !to.name.IsShort() {
		return to.entry, nil
	}
	l, err := c.o.t.below.List(ctx, c.o.at(to.entry))
	switch {
	case err == nil:
		if kind, _ := cryptomator.KindOf(namesOf(l)); kind == cryptomator.File && u.Replaces {
			return to.content(), nil
		}
		return "", queue.ErrExists // also for an entry that is not complete: an app can be making it
	case !isMissing(err):
		return "", err
	}
	if err := c.o.isThere(ctx, to.in); err != nil { // a folder that is gone must not look like a free name
		return "", err
	}
	shop, err := c.shop(ctx, u.Item)
	if err != nil {
		return "", err
	}
	entry := shop + "/" + newEntry
	return entry + "/" + cryptomator.ContentFile, c.to.MakeFolder(ctx, c.o.at(entry))
}

// beside is the temporary name of an upload in the folder of something at the server.
func beside(item, at string) string {
	folder, name := split(at)
	return folder + "/" + names.Temporary(item, name)
}

// inShop is where the content of an upload can be in its shop. It gets its name there before the entry does, and then somebody else can have taken that one.
func inShop(item, shop string) []string {
	content := shop + "/" + newEntry + "/" + cryptomator.ContentFile
	return []string{beside(item, content), content}
}

func (c changing) has(ctx context.Context, path string) (bool, error) {
	_, err := c.o.t.below.Look(ctx, c.o.at(path))
	if isMissing(err) {
		return false, nil
	}
	return err == nil, err
}

// brings gives the temporary file of an upload the same name in another folder. Nothing else has that name.
func (c changing) brings(ctx context.Context, item, from, to string) error {
	return c.to.Move(ctx, queue.Move{Item: letters(item, "brings", from, to), Connection: c.o.base.Connection, From: c.o.at(from).Path, To: c.o.at(to).Path, Kind: wire.File})
}

// errGone is for an upload whose temporary file is nowhere.
func errGone(path string) error {
	return wire.Errorf(wire.CodeRemoteError, "%w and before it got its name: nothing of “%s” is there any more", queue.ErrDamaged, path)
}

// Commit gives an upload its name, see queue.Files. It can have got another name since the last call, and that can be long where the first one was not.
func (t *Table) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	o, err := t.open(ctx, u.Target.Connection)
	if err != nil {
		return err
	}
	c := o.changing()
	to, err := o.targetOf(ctx, u.Target.Path)
	if err != nil {
		return err
	}
	r.Size = o.keys.Stored(r.Size)
	defer o.forget(to.key())
	commit := func(at string) error {
		u.Target = o.at(at)
		return c.error(c.to.Commit(ctx, u, r), to)
	}
	if !to.name.IsShort() {
		err := commit(to.entry)
		if !errors.Is(err, queue.ErrDamaged) {
			return err
		}
		shop, shopErr := c.shopOf(ctx, u.Item)
		if shopErr != nil {
			return shopErr
		} else if shop == "" {
			return err
		}
		for _, at := range inShop(u.Item, shop) {
			if is, hasErr := c.has(ctx, at); hasErr != nil {
				return c.error(hasErr, to)
			} else if !is {
				continue
			}
			if err := c.brings(ctx, u.Item, at, beside(u.Item, to.entry)); err != nil {
				return c.error(err, to)
			}
			_ = c.sweep(ctx, shop)
			return commit(to.entry)
		}
		return err
	}
	shop, err := c.shop(ctx, u.Item)
	if err != nil {
		return err
	}
	entry := shop + "/" + newEntry
	isThere, err := c.has(ctx, entry)
	if err != nil {
		return c.error(err, to)
	}
	// Where the file is if its name was not long before. The last call can have made the folder and have ended before the file came into it.
	first := beside(u.Item, to.entry)
	if isFirst, err := c.has(ctx, first); err != nil {
		return c.error(err, to)
	} else if isFirst {
		if err = c.to.MakeFolder(ctx, o.at(entry)); err == nil {
			err = c.brings(ctx, u.Item, first, beside(u.Item, entry+"/"+cryptomator.ContentFile))
		}
		if err != nil {
			return c.error(err, to)
		}
	} else if !isThere {
		return c.hasItsName(ctx, commit, shop, to)
	}
	// Before the long name is written: with another name, it would have to be written once more.
	if isTaken, err := c.has(ctx, to.entry); err != nil {
		return c.error(err, to)
	} else if isTaken {
		return queue.ErrExists
	}
	if err := c.named(ctx, shop, entry, to.name); err != nil {
		return c.error(err, to)
	}
	if err := commit(entry + "/" + cryptomator.ContentFile); err != nil {
		return err
	}
	err = c.to.Move(ctx, c.naming(u.Item, entry, to))
	no := (*queue.Refused)(nil)
	switch {
	case err == nil:
		_ = c.sweep(ctx, shop)
		return nil
	case errors.Is(err, queue.ErrExists):
		return queue.ErrExists
	case wire.CodeOf(err) == wire.CodePathNotFound: // a request of the last call has done it meanwhile, or the folder is gone
		return c.hasItsName(ctx, commit, shop, to)
	case errors.As(err, &no):
		err = no.Err
	}
	return c.error(err, to)
}

// naming is the rename that gives a file with a long name that one.
func (c changing) naming(item, entry string, to target) queue.Move {
	return queue.Move{Item: letters(item, "name"), Connection: c.o.base.Connection, From: c.o.at(entry).Path, To: c.o.at(to.entry).Path, Kind: wire.Folder}
}

// hasItsName is for an upload of which nothing is where it was put together: it has its name, or it is gone.
func (c changing) hasItsName(ctx context.Context, commit func(at string) error, shop string, to target) error {
	isThere, err := c.has(ctx, to.content())
	if err != nil {
		return c.error(err, to)
	}
	_ = c.sweep(ctx, shop)
	if !isThere {
		if isTaken, err := c.has(ctx, to.entry); err == nil && isTaken {
			return queue.ErrExists
		}
		return errGone(to.path)
	}
	return commit(to.content()) // which compares it
}

// shopOf returns the shop of an item if there is one, and otherwise "". Without an answer nobody knows that, and nobody else would find the shop later.
func (c changing) shopOf(ctx context.Context, item string) (string, error) {
	for _, trash := range []string{names.Trash + "/", names.VisibleTrash + "/", names.Trash + "-", names.VisibleTrash + "-"} {
		shop := trash + steps + "/" + item
		if is, err := c.has(ctx, shop); err != nil {
			return "", c.o.error(err, nil)
		} else if is {
			return shop, nil
		}
	}
	return "", nil
}

// Mark writes a small file under the temporary name of an upload, see queue.Files. Everybody may read what is in it, and the apps do not show it.
func (t *Table) Mark(ctx context.Context, u queue.Upload) error {
	return t.beside(ctx, u.Target, func(c changing, to target) error {
		u.Target = c.o.at(to.entry)
		return c.to.Mark(ctx, u)
	})
}

// beside calls something for a place beside that of a file.
func (t *Table) beside(ctx context.Context, at wire.Location, do func(c changing, to target) error) error {
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return err
	}
	to, err := o.targetOf(ctx, at.Path)
	if err != nil {
		return err
	}
	c := o.changing()
	return c.error(do(c, to), to)
}

// Stepped is TimeStep of queue.Files.
func (t *Table) Stepped(ctx context.Context, marker queue.Upload) (marked queue.Upload, err error) {
	err = t.beside(ctx, marker.Target, func(c changing, to target) error {
		marker.Target = c.o.at(to.entry)
		return nil
	})
	return marker, err
}

// Discard deletes what an upload has left that has not got its name, see queue.Files.
func (t *Table) Discard(ctx context.Context, u queue.Upload) error {
	o, err := t.open(ctx, u.Target.Connection)
	if err != nil {
		return err
	}
	c := o.changing()
	to, err := o.targetOf(ctx, u.Target.Path)
	isGone := isMissing(err)
	if err != nil && !isGone {
		return err
	}
	discard := func(at string) error {
		u.Target = o.at(at)
		return c.to.Discard(ctx, u)
	}
	_, name := split(u.Target.Path)
	if len(name) > o.keys.Info().LongestPlain() {
		shop, err := c.shopOf(ctx, u.Item)
		if err != nil {
			return err
		} else if shop != "" {
			entry := shop + "/" + newEntry
			if is, err := c.has(ctx, entry+"/"+cryptomator.ContentFile); err != nil {
				return o.error(err, nil)
			} else if is && !isGone { // a rename that has got no answer can still give it its name
				m := c.naming(u.Item, entry, to)
				m.Again, m.Ask = true, true
				if err := c.to.Move(ctx, m); err != nil && !errors.Is(err, queue.ErrNotMoved) && !errors.Is(err, queue.ErrPartly) {
					return c.error(err, to)
				}
			}
			if err := discard(entry + "/" + cryptomator.ContentFile); err != nil {
				return o.error(err, nil)
			}
			if err := c.sweep(ctx, shop); err != nil {
				return err
			}
		}
		if !isGone {
			if is, err := c.has(ctx, to.entry); err != nil { // also if an app has made something else of it: the copy can be there all the same
				return c.error(err, to)
			} else if is {
				if err := discard(to.content()); err != nil {
					return c.error(err, to)
				}
			}
		}
	}
	if isGone { // as on every server: what was in it has gone with it
		return nil
	}
	return c.error(discard(to.entry), to)
}

// Replace is Commit for a name that a file has, which goes into the trash, see queue.Files. All three places are those of contents: each file is one at
// the server, and only its name can need a folder around it.
func (t *Table) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (kept queue.Kept, err error) {
	o, err := t.open(ctx, u.Target.Connection)
	if err != nil {
		return kept, err
	}
	c := o.changing()
	fails := func(err error) (queue.Kept, error) {
		if u.Renames && !u.Again && !old.Ask {
			return queue.Kept{}, unsent(err, false)
		}
		return queue.Kept{}, unclear(err)
	}
	to, err := o.targetOf(ctx, u.Target.Path)
	if err != nil {
		return fails(err)
	}
	place, err := o.targetOf(ctx, old.Place)
	if err != nil {
		if place.in.trash == "" && wire.CodeOf(err) == wire.CodePathNotFound && !old.Ask && !u.Again {
			return queue.Kept{}, err // the folder of the place is missing, and nothing was touched by this call
		}
		return fails(err)
	}
	shown := wire.Location{Connection: u.Target.Connection, Path: old.Place}
	all := []target{to, place}
	var from target
	if u.Renames {
		if from, err = o.targetOf(ctx, u.Source.Path); err != nil {
			return fails(err)
		}
		source := o.fileAt(u.Source, from)
		u.Seen, u.Source = source.Seen(u.Seen), source.Location
		all = append(all, from)
	}
	if place.name.IsShort() && !old.Ask {
		if err := c.holder(ctx, u.Item, place); err != nil {
			return fails(c.error(err, all...))
		}
	}
	shop := ""
	if to.name.IsShort() && !u.Renames {
		if shop, err = c.intoEntry(ctx, u.Item, to); err != nil {
			return fails(c.error(err, all...))
		}
	}
	defer func() {
		for _, one := range all {
			o.forget(one.key())
		}
	}()
	r.Size = o.keys.Stored(r.Size)
	if old.Seen != nil {
		old.Seen = new(o.fileAt(u.Target, to).Seen(*old.Seen))
	}
	u.Target, old.Place, old.InEntry = o.at(to.content()), o.at(place.content()).Path, place.name.IsShort()
	isTaken := false
	if to.name.IsShort() {
		hasOther, hasContent, err := c.hasOther(ctx, to)
		if err != nil {
			return fails(c.error(err, all...))
		}
		isTaken = hasOther && !hasContent // with both, the last call has ended before it could see that
	}
	if isTaken { // while only the name was there, an app has made a folder or a link with it
		if kept.Old, err = c.lookIn(ctx, place); err == nil && kept.Old != nil {
			err = queue.ErrExists
		} else if err == nil {
			err = wire.Errorf(wire.CodeChanged, "something else has the name “%s” by now", to.path)
		}
	} else if kept, err = c.to.Replace(ctx, u, r, old); err == nil && to.name.IsShort() {
		err = c.givesWay(ctx, u, to)
	}
	if kept.Old != nil {
		kept.Old = new(o.fileAt(shown, place).Entry(*kept.Old))
	}
	if kept.Warning != "" {
		kept.Warning = o.text(kept.Warning, places{to.entry: to.path, place.entry: to.path})
	}
	if err == nil && shop != "" {
		_ = c.sweep(ctx, shop)
	}
	var late error
	if err == nil && u.Renames && from.name.IsShort() {
		late = c.away(ctx, letters(u.Item, "old name"), from.entry, wire.Folder)
	} else if item := letters(u.Item, "no file"); errors.Is(err, queue.ErrDamaged) && to.name.IsShort() {
		if c.isEmpty(ctx, to.entry) { // the old file is in the trash, and nothing comes in its place
			late = c.away(ctx, item, to.entry, wire.Folder)
		} else { // the last call can have done that, and have ended then
			late = c.sweepOf(ctx, item)
		}
	}
	if late = settled(nil, late); late != nil {
		return queue.Kept{}, c.error(late, all...)
	}
	return kept, c.error(err, all...)
}

// hasOther reports whether an entry has something in it that makes it a folder or a link, and whether it has the content of a file.
func (c changing) hasOther(ctx context.Context, to target) (is, hasContent bool, err error) {
	l, err := c.o.t.below.List(ctx, c.o.at(to.entry))
	if isMissing(err) || err != nil && wire.CodeOf(err) == wire.CodeNotAFolder {
		return false, false, nil // and Replace says what that means
	}
	for _, e := range l.Entries {
		is, hasContent = is || isPayload(e.Name) && e.Name != cryptomator.ContentFile, hasContent || e.Name == cryptomator.ContentFile
	}
	return is, hasContent, err
}

// lookIn returns the file at a place in the trash, or nil.
func (c changing) lookIn(ctx context.Context, place target) (*wire.Entry, error) {
	e, err := c.o.t.below.Look(ctx, c.o.at(place.content()))
	if isMissing(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &e, nil
}

// givesWay looks at the entry once more after the new file has come into it, as isAlone does it for a move. If an app has made something else with the same name in
// the moment between the two renames, ours goes back to where the next call finds it, and the name is that of the other one.
func (c changing) givesWay(ctx context.Context, u queue.Upload, to target) error {
	if isTaken, _, err := c.hasOther(ctx, to); err != nil || !isTaken {
		return unclear(err)
	}
	m := queue.Move{Item: letters(u.Item, "back"), Connection: c.o.base.Connection, From: u.Target.Path, To: u.Source.Path, Kind: wire.File}
	if !u.Renames {
		shop, err := c.shop(ctx, u.Item)
		if err == nil {
			err = c.to.MakeFolder(ctx, c.o.at(shop+"/"+newEntry))
		}
		if err != nil {
			return unclear(err)
		}
		m.To = c.o.at(inShop(u.Item, shop)[0]).Path
	}
	if err := c.to.Move(ctx, m); err != nil && hasNotMoved(err, false) {
		return errOtherEntry(to.path)
	} else if err != nil {
		return unclear(err)
	}
	return queue.ErrExists
}

// holder makes the folder in the trash for a file with a long name. If that of the operation is missing, it makes nothing: then the old file has to stay.
func (c changing) holder(ctx context.Context, item string, place target) error {
	if is, err := c.has(ctx, place.in.trash); err != nil || !is {
		return err
	}
	if is, err := c.has(ctx, place.content()); err != nil || is {
		return err
	}
	if err := c.to.MakeFolder(ctx, c.o.at(place.entry)); err != nil {
		return err
	}
	shop, err := c.shop(ctx, letters(item, "holder"))
	if err == nil {
		err = c.named(ctx, shop, place.entry, place.name)
	}
	if err == nil {
		_ = c.sweep(ctx, shop)
	}
	return err
}

// intoEntry brings a temporary file out of the shop into the folder of the file that it replaces. That was not there when the upload began.
func (c changing) intoEntry(ctx context.Context, item string, to target) (shop string, err error) {
	goal := beside(item, to.content())
	if is, err := c.has(ctx, goal); err != nil || is {
		return "", err
	}
	if shop, err = c.shopOf(ctx, item); err != nil || shop == "" {
		return "", err
	}
	for _, temp := range inShop(item, shop) {
		if is, err := c.has(ctx, temp); err != nil {
			return shop, err
		} else if is {
			return shop, c.brings(ctx, item, temp, goal)
		}
	}
	return shop, nil
}
