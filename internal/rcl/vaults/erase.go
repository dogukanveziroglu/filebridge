package vaults

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file deletes for good what is in the trash of a vault. A file, a link and an entry are deleted where they are, in the folder of their operation.
// What is in a folder is somewhere else, because a deletion takes only its entry away. So the places of all folders in it go into the folder of the
// operation first, each with one rename, the deepest ones first: until the last one is there, the way down from the entry can be found again. Then they
// are deleted there by the connection below, with all its rules for links, disks and late answers, and the entry goes last.
//
// Nobody can undo it, so before the first rename, everything that could keep it is asked for. See docs/design/cryptomator.md, "The trash".

// erasing is one call of Erase.
type erasing struct {
	changing
	queue.Erase
	on        queue.Erasing
	in        step              // the folder of the operation
	operation string            // where that is, from the folder of the vault on
	names     map[string]string // of the things as people know them, by the place of their entry

	gone  int64           // in the calls that have ended
	ended map[string]bool // the things that somebody has heard of, by the name that people know

	now    time.Time     // what the clock of the server has said after the first look at everything, see clocks
	behind time.Duration // how far that is behind the one of this computer, or 0

	// What is known for the folders among the things. The places and entries are those from the folder of the vault on.
	leads   []leading       // all entries that lead to a folder, and are where somebody can find them
	going   map[string]bool // the entries and places that go in this call, if nothing keeps them
	deleted map[string]bool // the entries that have gone
	needed  map[string]bool // the ids of the folders to which something leads that stays after all

	mu    sync.Mutex
	times map[string]*time.Time // of the places in DataFolder and the folders in the trash, by their path
}

// leading is an entry that leads to a folder.
type leading struct{ entry, id string }

// Erase implements queue.Files for the trash of a vault.
func (t *Table) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) (err error) {
	x := &erasing{Erase: e, on: on, names: map[string]string{}, ended: map[string]bool{}, going: map[string]bool{}, deleted: map[string]bool{}, needed: map[string]bool{}}
	defer func() {
		if err != nil && !e.Ask && queue.WasInterrupted(ctx, err) {
			for _, thing := range e.Things {
				if !x.ended[thing.Name] {
					on.Ended(thing.Name, false, err)
				}
			}
		}
	}()
	o, err := t.open(ctx, e.Folder.Connection)
	if err != nil {
		return err
	}
	operation, inside, isTrash := splitTrash(e.Folder.Path)
	if !isTrash || operation == "" || len(inside) > 0 {
		return wire.Errorf(wire.CodeChanged, "%q is not the folder in the trash that belongs to these things", e.Folder.Path)
	}
	x.changing, x.operation = o.changing(), operation
	return x.run(ctx)
}

func (x *erasing) run(ctx context.Context) (err error) {
	e, o, operation := x.Erase, x.o, x.operation
	if x.in, _, err = o.begins(ctx, operation); err != nil {
		return err
	}
	things := map[string]queue.Erased{} // by the name of their entry
	all := make([]string, 0, len(e.Things))
	for _, thing := range e.Things {
		name, err := x.in.folder.Name(thing.Name)
		if err != nil {
			return o.explained(err, e.Folder.Path)
		}
		x.names[operation+"/"+name.Stored], things[name.Stored] = thing.Name, thing
		all = append(all, name.Stored)
	}
	return x.entries(ctx, all, things)
}

// entries deletes some entries in the folder of the operation, with everything to which they lead.
func (x *erasing) entries(ctx context.Context, all []string, things map[string]queue.Erased) error {
	e, o, operation := x.Erase, x.o, x.operation
	var trees []queue.Erased
	some := make([]queue.Erased, 0, len(all))
	for _, stored := range all {
		thing := things[stored]
		one := queue.Erased{ID: thing.ID, Name: stored, Kind: wire.Folder, CanBeHidden: thing.CanBeHidden}
		isLong := cryptomator.IsShort(stored)
		if thing.Kind == wire.File && !isLong {
			if one.Kind, one.MTime = wire.File, thing.MTime; thing.Size != nil {
				one.Size = new(o.keys.Stored(*thing.Size))
			}
		}
		if !e.Ask && thing.Kind == "" && !isLong { // nobody has written down what it is
			if is, err := o.t.below.Look(ctx, o.at(operation+"/"+stored)); err == nil && is.Kind == wire.File {
				one.Kind = wire.File
			}
		}
		if e.Ask || one.Kind == wire.File {
			some = append(some, one)
			continue
		}
		kind, err := x.check(ctx, thing, operation, one.Name)
		switch {
		case err != nil && (ctx.Err() != nil || isOfServer(err)):
			return err
		case err != nil:
			x.end(thing.Name, false, err)
		case kind == wire.Folder:
			one.Holds = thing.Holds
			trees = append(trees, one)
		default:
			some = append(some, one)
		}
	}
	if len(some) > 0 || len(all) == 0 {
		if err := x.below(ctx, operation, some, func(name string, partly bool, err error) { x.end(x.names[operation+"/"+name], partly, err) }); err != nil {
			return err
		} else if e.Ask {
			return x.untouched(ctx, things)
		}
	}
	if len(trees) == 0 {
		return nil
	}
	return x.folders(ctx, trees)
}

// untouched says of each folder that is still there and of which nothing is gone that it can be put back, although an earlier call has begun with it. That one can
// have been cancelled, and who cancels wants to have it back. Move brings the places back then.
func (x *erasing) untouched(ctx context.Context, things map[string]queue.Erased) error {
	for stored, thing := range things {
		if x.ended[thing.Name] || thing.Kind != "" && thing.Kind != wire.Folder {
			continue
		}
		d := &deletedTree{operation: x.operation, entry: stored, name: thing.Name}
		if isGoing, err := x.hasBegun(ctx, x.operation, stored); err != nil && !isDecided(ctx, err) {
			return x.explain(err)
		} else if err == nil && !isGoing && x.leadsSomewhere(ctx, d) {
			x.on.Ended(thing.Name, false, queue.Whole{Err: errStopped})
		}
	}
	return nil
}

func (x *erasing) end(name string, partly bool, err error) {
	x.ended[name] = true
	x.on.Ended(name, partly, err)
}

// alive says that the server answers.
func (x *erasing) alive() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.on.Gone(x.gone)
}

// below deletes things in the folder of an operation, with the names that they have at the server.
func (x *erasing) below(ctx context.Context, operation string, things []queue.Erased, ended func(name string, partly bool, err error)) error {
	var gone int64
	err := x.to.Erase(ctx, queue.Erase{Folder: x.o.at(operation), Operation: nameOf(operation), Things: things, Ask: x.Ask}, queue.Erasing{
		Gone: func(things int64) {
			gone = things
			x.on.Gone(x.gone + things)
		},
		Ended: func(name string, partly bool, err error) { ended(name, partly, x.explain(err)) },
		Link:  func(string, string) error { return nil }, // no entry of a vault is one, and what others have put there is not one of its things
	})
	x.gone += gone
	return x.explain(err)
}

func (x *erasing) explain(err error) error {
	if err == nil {
		return nil
	}
	if wire.CodeOf(err) == wire.CodeCannotErase { // what it says about the server is no help: people do not find a folder there by its name, and what is in it is elsewhere
		return wire.Errorf(wire.CodeCannotErase, "filebridge cannot delete anything of this vault for good, because its server does not say for certain what it would delete. Put it back, and delete it with the app of Cryptomator%w", hidden{err})
	}
	named := places{}
	for entry, name := range x.names {
		named[entry], named[lastPart(entry)] = name, name
	}
	return x.o.error(err, named)
}

// check finds out whether what has the name of a thing is that one, as far as only its content says it. The kind is that of a file also for a link:
// everything belongs to it that is in its entry. For something that is gone, it is that of a file too, and the connection below says so.
func (x *erasing) check(ctx context.Context, thing queue.Erased, operation, stored string) (wire.EntryKind, error) {
	entry := operation + "/" + stored
	l, err := x.o.t.below.List(ctx, x.o.at(entry))
	x.alive()
	switch {
	case lens.IsUnseen(err): // FTP can omit an entry which the lower layer would still find and erase.
		return "", errIncomplete(thing.Name)
	case isMissing(err):
		return wire.File, nil
	case wire.CodeOf(err) == wire.CodeNotAFolder && err != nil:
		return "", errOther(thing.Name)
	case err != nil:
		return "", x.explain(err)
	}
	payload, err := entryContents(thing.Name, l)
	if err != nil {
		return "", err
	}
	is := map[string]wire.EntryKind{cryptomator.ContentFile: wire.File, cryptomator.DirFile: wire.Folder, cryptomator.LinkFile: wire.Link}[payload.Name]
	if is != "" && thing.Kind != "" && is != thing.Kind {
		return "", errOther(thing.Name)
	}
	if is == wire.File && (thing.Size != nil && payload.Size != nil && *payload.Size != x.o.keys.Stored(*thing.Size) ||
		thing.MTime != nil && payload.MTime != nil && thing.MTime.Sub(*payload.MTime).Abs() >= time.Second) {
		return "", errOther(thing.Name)
	}
	if is == wire.Folder {
		return wire.Folder, nil
	}
	return wire.File, nil
}

// entryContents checks an entry before its whole folder is removed. A previous call may have removed the content already.
func entryContents(name string, l wire.Listing) (wire.Entry, error) {
	if err := checkEraseList(name, l); err != nil {
		return wire.Entry{}, err
	}
	var payload wire.Entry
	for _, e := range l.Entries {
		if e.Kind != wire.File {
			return wire.Entry{}, errForeign(name, e.Name)
		}
		switch e.Name {
		case cryptomator.ContentFile, cryptomator.DirFile, cryptomator.LinkFile:
			if payload.Name != "" {
				return wire.Entry{}, errForeign(name, e.Name)
			}
			payload = e
		case cryptomator.NameFile:
		default:
			if !names.IsTemporary(e.Name) {
				return wire.Entry{}, errForeign(name, e.Name)
			}
		}
	}
	return payload, nil
}

func errOther(name string) error {
	return wire.Errorf(wire.CodeChanged, "something else is at the place of %q in the trash; put it back and delete it again, or take it off the list", name)
}

func errIncomplete(name string) error {
	return wire.Errorf(wire.CodeCannotErase, "filebridge cannot delete “%s” for good without a complete list from the server. Another entry in the vault may still need the same files. You can put it back from the trash.", name)
}

func checkEraseList(name string, l wire.Listing) error {
	if len(l.Dead) > 0 {
		return errForeign(name, "something that nobody can look at")
	}
	if !listedAll(l) {
		return errIncomplete(name)
	}
	return nil
}

// A server that does not show a name has not necessarily confirmed its absence.
func missingForErase(err error) bool { return isMissing(err) && !lens.IsUnseen(err) }

func errForeign(name, what string) error {
	return wire.Errorf(wire.CodeCannotErase, "“%s” has something in it on the server that does not belong to the vault (%s), and filebridge deletes that not for good. Look at it with another program, or put the folder back", name, what)
}

// errVaultChanged means that a folder has gone between two lists: somebody has tidied an empty operation, or has deleted something. So that look at all of them
// was none, and the next one has to show whether another entry still leads to one of the folders.
type errVaultChanged struct{ error }

func (e errVaultChanged) Unwrap() error { return e.error }

// collect finds all folders in a tree, each one before those in it, and what is in them. What an app shows no name for keeps all of it: that is of somebody
// else. What is known to stay is left out.
func (x *erasing) collect(ctx context.Context, d *deletedTree) error {
	d.all = nil
	ids, err := x.ids(ctx, []string{d.operation + "/" + d.entry})
	if err != nil || ids[0] == "" {
		return cmp.Or(err, errOther(d.name))
	}
	d.root = ids[0]
	seen := map[string]bool{}
	for next := []string{d.root}; len(next) > 0; {
		level := make([]*foundFolder, 0, len(next))
		for _, id := range next {
			if seen[id] || d.stays[id] {
				continue
			}
			seen[id] = true
			folder, err := x.o.keys.Folder([]byte(id))
			if err != nil {
				return x.o.explained(err, d.name)
			}
			place, err := folder.Path()
			if err != nil {
				return x.o.explained(err, d.name)
			}
			level = append(level, &foundFolder{folder: folder, place: place})
		}
		asked := make([]func(context.Context) error, len(level))
		for i, f := range level {
			asked[i] = func(ctx context.Context) error { return x.inside(ctx, d, f) }
		}
		d.all = append(d.all, level...)
		for _, err := range inParallel(ctx, x.o.t.below.AtOnce(x.o.base), asked) {
			if err != nil {
				return err
			}
		}
		next = nil
		for _, f := range level {
			next = append(next, f.in...)
		}
	}
	return nil
}

// inside finds out what is in the place of a folder, wherever that is by now.
func (x *erasing) inside(ctx context.Context, d *deletedTree, f *foundFolder) error {
	at := f.place
	if name := gatheredName(f.place); d.here[name] {
		at = d.gathered() + "/" + name
	}
	l, err := x.o.t.below.List(ctx, x.o.at(at))
	if x.alive(); missingForErase(err) {
		return nil
	} else if err != nil {
		return x.explain(err)
	}
	if err := checkEraseList(d.name, l); err != nil {
		return err
	}
	f.isThere, f.newest = true, nil
	// What has come after the deletion is decided later, when somebody has asked the server for the time, see mayGo.
	saved := func(e wire.Entry) error {
		if d.since == nil || e.MTime == nil { // nobody knows it then
			return errNoTimes(d.name)
		} else if f.newest == nil || e.MTime.After(*f.newest) {
			f.newest = e.MTime
		}
		return nil
	}
	all := make([]wire.Entry, 0, len(l.Entries))
	var entries []string
	for _, e := range slices.SortedFunc(slices.Values(l.Entries), func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) }) {
		if e.Name == cryptomator.BackupFile && e.Kind == wire.File || names.IsTemporary(e.Name) {
			continue
		}
		if !cryptomator.IsShort(e.Name) {
			if opened, err := f.folder.Open(e.Name, nil); errors.Is(err, cryptomator.ErrLocked) {
				return x.o.explained(err, d.name)
			} else if err != nil || opened.Added != "" {
				return errForeign(d.name, e.Name)
			}
		}
		if all = append(all, e); e.Kind == wire.Folder {
			entries = append(entries, at+"/"+e.Name)
		} else if cryptomator.IsShort(e.Name) {
			return errForeign(d.name, e.Name)
		}
		if e.Kind == wire.File || e.Kind == wire.Folder { // an old file that comes into an entry with one rename leaves its time only there
			if err := saved(e); err != nil {
				return err
			}
		}
	}
	ids, err := x.ids(ctx, entries)
	if err != nil {
		return err
	}
	// A child entry goes with the whole place. Its id alone cannot tell us whether somebody keeps other files beside it.
	asked, payloads := make([]func(context.Context) error, len(entries)), make([]wire.Entry, len(entries))
	for i, entry := range entries {
		asked[i] = func(ctx context.Context) error {
			l, err := x.o.t.below.List(ctx, x.o.at(entry))
			if x.alive(); err != nil {
				return x.explain(err)
			}
			if payloads[i], err = entryContents(d.name, l); err != nil {
				return err
			}
			if (ids[i] != "") != (payloads[i].Name == cryptomator.DirFile) {
				return errOther(d.name)
			}
			return nil
		}
	}
	for _, err := range inParallel(ctx, x.o.t.below.AtOnce(x.o.base), asked) {
		if err != nil {
			return err
		}
	}
	for _, e := range payloads {
		if e.Name == cryptomator.ContentFile {
			if err := saved(e); err != nil {
				return err
			}
		}
	}
	f.in = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == "" })
	sum := sha256.New()
	for _, e := range all {
		describe(sum, e)
		if e.Kind == wire.Folder {
			describe(sum, payloads[0])
			fmt.Fprintf(sum, "%q\n", ids[0])
			payloads, ids = payloads[1:], ids[1:]
		}
	}
	f.sum = hex.EncodeToString(sum.Sum(nil)[:sumSize])
	return nil
}

// sumSize is how many bytes of a sum are kept.
const sumSize = 16

// describe writes everything that a list says about the content of a file.
func describe(to io.Writer, e wire.Entry) {
	size, at := int64(-1), "-"
	if e.Size != nil {
		size = *e.Size
	}
	if e.MTime != nil {
		at = e.MTime.UTC().Format(time.RFC3339Nano)
	}
	fmt.Fprintf(to, "%q %s %d %s\n", e.Name, e.Kind, size, at)
}

func lastPart(path string) string {
	_, name := split(path)
	return name
}

func errNewer(name string) error {
	return wire.Errorf(wire.CodeChanged, "something in “%s” was saved there after the folder was deleted, by an app of Cryptomator that had it open. Put the folder back and look at it, or delete it once more", name)
}

// ids returns to which folder each of these entries leads, and "" for what is no folder.
func (x *erasing) ids(ctx context.Context, entries []string) ([]string, error) {
	const atOnce = 256
	ids := make([]string, len(entries))
	for begin := 0; begin < len(entries); begin += atOnce {
		some := entries[begin:min(begin+atOnce, len(entries))]
		paths := make([]string, len(some))
		for i, entry := range some {
			paths[i] = x.o.at(entry + "/" + cryptomator.DirFile).Path
		}
		contents, err := x.o.t.below.Small(ctx, x.o.base.Connection, paths, mostQuick)
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		} else if err != nil && isOfServer(err) {
			return nil, x.explain(err)
		}
		asked := make([]func(context.Context) error, 0, len(some))
		for i, entry := range some {
			if err == nil && contents[i] != nil {
				ids[begin+i] = string(contents[i])
				continue
			}
			asked = append(asked, func(ctx context.Context) error {
				id, err := x.o.files().Read(ctx, entry+"/"+cryptomator.DirFile, cryptomator.MostSmall)
				if err != nil && !missingForErase(err) {
					return x.explain(err)
				}
				ids[begin+i] = string(id)
				return nil
			})
		}
		for _, err := range inParallel(ctx, x.o.t.below.AtOnce(x.o.base), asked) {
			if err != nil {
				return nil, err
			}
		}
		x.alive()
	}
	return ids, nil
}

// clocks asks the server what time it is there. That comes after the first look at everything and before anything is decided with a time. So whatever has a later
// one then was not saved at it: a copy keeps the time of its file, and that can be one of the future.
func (x *erasing) clocks(ctx context.Context) error {
	name := gatheredPlaces + strings.ToLower(rand.Text()) // if the engine ends here, it is one that nobody needs, see strays
	if err := x.to.MakeFolder(ctx, x.o.at(x.operation+"/"+name)); err != nil {
		return errNoRoom(x.explain(err))
	}
	l, err := x.o.t.below.List(ctx, x.o.at(x.operation)) // a look at a folder does not say its time
	here := x.o.t.now()
	_ = x.erase(ctx, x.operation, []queue.Erased{{ID: letters(name), Name: name, Kind: wire.Folder}})
	if x.alive(); err != nil {
		return x.explain(err)
	}
	switch i := slices.IndexFunc(l.Entries, func(e wire.Entry) bool { return e.Name == name }); {
	case i < 0:
		return wire.Errorf(wire.CodeRemoteError, "the server does not show everything in the trash of the vault. Try again")
	case l.Entries[i].MTime == nil:
		return wire.Errorf(wire.CodeCannotErase, "the server does not say what time it is there, so nobody knows whether another program has saved something since the deletion. You can put everything back from the trash")
	default:
		x.now = *l.Entries[i].MTime
	}
	if behind := here.Sub(x.now); behind > sameClock {
		x.behind = behind
	}
	return nil
}

// isNewer reports whether something was saved after the deletion. That has its time from the BackupFile, and on some servers this is the one of the computer that
// has made it. If the clock of the server is behind ours, what was saved there right after the deletion would look older.
func (x *erasing) isNewer(d *deletedTree, mtime *time.Time) (bool, error) {
	if d.since == nil || mtime == nil { // nobody knows it then
		return false, errNoTimes(d.name)
	}
	since := d.since.Add(-x.behind)
	if since.Sub(x.now) > sameClock {
		return false, wire.Errorf(wire.CodeCannotErase, "by the clock of the server, “%s” is deleted only in the future. Somebody has set a clock back since, so nobody knows whether another program has saved something there since the deletion. Put it back from the trash, and delete it once more", d.name)
	}
	return mtime.After(since) && mtime.Sub(x.now) <= sameClock, nil
}

// mayGo looks for what keeps the places of a thing where they are: something that was saved after the deletion, and another entry that leads to one of them,
// in the whole vault and its trash. An app that has remembered an old id can have made one. What can be reached from that stays, and only the entry goes.
func (x *erasing) mayGo(ctx context.Context, one *lot) error {
	ours := map[string]bool{}
	for _, d := range one.trees {
		ours[d.operation+"/"+d.entry] = true
		for _, f := range d.all {
			if !f.isThere || d.here[gatheredName(f.place)] { // and then the sum says it
				continue
			}
			ours[f.place] = true
			at, isThere := x.times[f.place]
			if !isThere {
				return errChanged(d.name)
			}
			for _, at := range []*time.Time{at, cmp.Or(f.newest, at)} {
				if isNewer, err := x.isNewer(d, at); err != nil {
					return err
				} else if isNewer {
					return errNewer(d.name)
				}
			}
		}
	}
	leads := maps.Clone(x.needed)
	for _, other := range x.leads {
		if place, _ := split(other.entry); !ours[other.entry] && !ours[place] && !x.going[place] && !x.going[other.entry] {
			leads[other.id] = true
		}
	}
	// All that is below something that stays has to stay too. The folders are in the order in which they were found, but an entry can lead back.
	for hasMore := true; hasMore; {
		hasMore = false
		for _, d := range one.trees {
			for _, f := range d.all {
				if !leads[f.folder.ID()] {
					continue
				}
				for _, id := range f.in {
					hasMore = hasMore || !leads[id]
					leads[id] = true
				}
			}
		}
	}
	for _, d := range one.trees {
		d.stays = maps.Clone(leads)
	}
	return nil
}

// mostRounds is how often a search looks for what has changed while it was at work.
const mostRounds = 6

// scan finds all entries of the vault and its trash that lead to a folder. What is brought together for a thing that goes is out of its sight.
//
// It cannot read all folders in one moment. An entry can go from one that was not read yet into one that was, and then it is in no list. So all of them are looked
// at once more afterwards, and those with a new time are read again, until nothing is new. If somebody saves files there all the time, this has no end. Then it is
// enough that the last round has found no other entries than the ones before.
func (x *erasing) scan(ctx context.Context) error {
	read, found := map[string]*time.Time{}, map[string][]leading{} // by folder: the time that it had right before somebody has read it, and its entries
	isQuiet := false
	for range mostRounds {
		all, err := x.everyFolder(ctx)
		if errors.As(err, new(errVaultChanged)) {
			isQuiet = false
			continue
		} else if err != nil {
			return err
		}
		x.times, x.leads = all, []leading{}
		var news []string
		for _, folder := range slices.Sorted(maps.Keys(all)) {
			if at, isRead := read[folder]; !isRead || !isSameTime(at, all[folder]) {
				news = append(news, folder)
			}
			x.leads = append(x.leads, found[folder]...)
		}
		if len(news) == 0 {
			return nil
		}
		for _, folder := range news {
			read[folder] = all[folder]
		}
		if isQuiet, err = x.leadsIn(ctx, news, read, found); err != nil {
			return err
		}
	}
	if isQuiet { // and the list of the round before is complete
		return nil
	}
	return wire.Errorf(wire.CodeRemoteError, "folders have disappeared or got other names all the time while the vault was being checked for other entries. Try again")
}

func isSameTime(a, b *time.Time) bool { return a == b || a != nil && b != nil && a.Equal(*b) }

// leadsIn reads some folders. What has to be read again loses its time in read. isQuiet means that the entries there are the same as the last time.
func (x *erasing) leadsIn(ctx context.Context, folders []string, read map[string]*time.Time, found map[string][]leading) (isQuiet bool, err error) {
	lists, err := x.foldersIn(ctx, folders, nil)
	if err != nil {
		return false, err
	}
	var entries []string
	for i, folder := range folders {
		if lists[i] == nil {
			delete(read, folder)
		}
		entries = append(entries, slices.DeleteFunc(lists[i], func(entry string) bool { return isGathering(lastPart(entry)) })...)
	}
	ids, err := x.ids(ctx, entries)
	if err != nil {
		return false, err
	}
	now := map[string][]leading{}
	others := map[string][]string{} // the entries without an id
	for i, id := range ids {
		if folder, _ := split(entries[i]); id == "" {
			others[folder] = append(others[folder], entries[i])
		} else {
			now[folder] = append(now[folder], leading{entries[i], id})
		}
	}
	// Such an entry is a file with a long name or a link, or it has got another name between its list and the question, and is under that one in no list.
	around := slices.Sorted(maps.Keys(others))
	if lists, err = x.foldersIn(ctx, around, nil); err != nil {
		return false, err
	}
	isQuiet = true
	isThere := map[string]bool{}
	for _, entry := range slices.Concat(lists...) {
		isThere[entry] = true
	}
	for _, folder := range around {
		if slices.ContainsFunc(others[folder], func(entry string) bool { return !isThere[entry] }) {
			isQuiet = false
			delete(read, folder)
		}
	}
	for _, folder := range folders {
		_, isRead := read[folder]
		isQuiet = isQuiet && isRead && slices.Equal(found[folder], now[folder])
		found[folder] = now[folder]
	}
	return isQuiet, nil
}

// everyFolder returns those in which an entry can be, with their times: the places of all folders, and the folders of all operations in the trash.
func (x *erasing) everyFolder(ctx context.Context) (map[string]*time.Time, error) {
	all := map[string]*time.Time{}
	lists := func(folders []string, times map[string]*time.Time) ([]string, error) {
		found, err := x.foldersIn(ctx, folders, times)
		if err != nil {
			return nil, err
		}
		for i, folder := range folders {
			if found[i] != nil {
				continue
			} else if folder == "" || folder == cryptomator.DataFolder { // all that is known by then says that nothing leads anywhere
				return nil, x.o.errGone()
			}
			return nil, errVaultChanged{wire.Errorf(wire.CodeRemoteError, "%q has gone", folder)}
		}
		return slices.Concat(found...), nil
	}
	times := map[string]*time.Time{}
	top, err := lists([]string{""}, times)
	if err != nil {
		return nil, err
	}
	hasData := false
	for _, folder := range top {
		switch {
		case folder == cryptomator.DataFolder:
			hasData = true
		case folder == names.Trash, folder == names.VisibleTrash:
			if _, err := lists([]string{folder}, all); err != nil {
				return nil, err
			}
		case names.IsTrash(folder):
			all[folder] = times[folder]
		}
	}
	if !hasData {
		return nil, x.o.errGone()
	}
	halves, err := lists([]string{cryptomator.DataFolder}, nil)
	if err == nil {
		_, err = lists(halves, all)
	}
	return all, err
}

// foldersIn lists some folders, and returns the ones in each of them, or nil for one that is gone. Every other incomplete answer is an error: what is missing in it
// may be the only other entry for a place that would go.
func (x *erasing) foldersIn(ctx context.Context, folders []string, times map[string]*time.Time) ([][]string, error) {
	found := make([][]string, len(folders))
	asked := make([]func(context.Context) error, len(folders))
	for i, folder := range folders {
		asked[i] = func(ctx context.Context) error {
			var l wire.Listing
			var err error
			for range 3 { // a file can have gone before the list was at its end
				l, err = x.o.t.below.List(ctx, x.o.at(folder))
				if x.alive(); wire.CodeOf(err) != wire.CodeRemoteError || lens.IsUnseen(err) {
					break
				}
			}
			switch {
			case missingForErase(err):
				return nil
			case isMissing(err):
				return wire.Errorf(wire.CodeRemoteError, "a folder disappeared while the vault was being checked for other entries. Try again")
			case err != nil:
				return x.explain(err)
			case !listedAll(l):
				return wire.Errorf(wire.CodeRemoteError, "the server does not show everything in the vault, so nobody knows whether something else leads to what would be deleted: %s", x.o.text(l.Lost, nil))
			}
			found[i] = []string{}
			for _, e := range l.Entries {
				if e.Kind != wire.Folder {
					continue
				}
				at := join(folder, e.Name)
				if found[i] = append(found[i], at); times != nil {
					x.mu.Lock()
					times[at] = e.MTime
					x.mu.Unlock()
				}
			}
			return nil
		}
	}
	for _, err := range inParallel(ctx, x.o.t.below.AtOnce(x.o.base), asked) {
		if err != nil {
			return nil, err
		}
	}
	return found, ctx.Err()
}
