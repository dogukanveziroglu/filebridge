package vaults

import (
	"context"
	"errors"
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
	names     map[string]string // of the things as people know them, by the name of their entry

	gone  int64           // in the calls that have ended
	ended map[string]bool // the things that somebody has heard of, by the name that people know

	// since is when the folder of the operation was made, by the clock of the server: nothing was deleted before that. now is what that clock says, once
	// somebody has had to ask for it.
	since, now *time.Time

	leads []leading       // all entries that lead to a folder; nil as long as nobody needs them
	away  map[string]bool // the entries and places that have gone in this call
	stays map[string]bool // the ids of the folders in a thing to which something else leads too

	asking sync.Mutex // of whoever asks for the time
	mu     sync.Mutex
	times  map[string]*time.Time // of the places in DataFolder, by their path
}

// leading is an entry that leads to a folder.
type leading struct{ entry, id string }

// Erase implements queue.Files for the trash of a vault.
func (t *Table) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) (err error) {
	x := &erasing{Erase: e, on: on, names: map[string]string{}, ended: map[string]bool{}, away: map[string]bool{}}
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
		x.names[name.Stored], things[name.Stored] = thing.Name, thing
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
		kind, err := x.check(ctx, thing, one.Name)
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
		if err := x.below(ctx, some, func(name string, partly bool, err error) { x.end(x.names[name], partly, err) }); err != nil || e.Ask {
			return err
		}
	}
	if len(trees) > 0 {
		// Without things it deletes nothing, and says whether it can at all. Otherwise the places would be taken away from the folders for nothing.
		if err := x.below(ctx, nil, func(string, bool, error) {}); err != nil {
			return err
		}
		l, err := x.operationList(ctx)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(l.Entries, func(e wire.Entry) bool { return e.Name == cryptomator.BackupFile }); i >= 0 {
			x.since = l.Entries[i].MTime
		}
	}
	for _, tree := range trees {
		if err := x.tree(ctx, tree); err != nil {
			return err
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

// below deletes things in the folder of the operation, with the names that they have at the server.
func (x *erasing) below(ctx context.Context, things []queue.Erased, ended func(name string, partly bool, err error)) error {
	var gone int64
	err := x.to.Erase(ctx, queue.Erase{Folder: x.o.at(x.operation), Operation: x.Operation, Things: things, Ask: x.Ask}, queue.Erasing{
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
	for stored, name := range x.names {
		named[x.operation+"/"+stored], named[stored] = name, name
	}
	return x.o.error(err, named)
}

// check finds out whether what has the name of a thing is that one, as far as only its content says it. The kind is that of a file also for a link:
// everything belongs to it that is in its entry. For something that is gone, it is that of a file too, and the connection below says so.
func (x *erasing) check(ctx context.Context, thing queue.Erased, stored string) (wire.EntryKind, error) {
	entry := x.operation + "/" + stored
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

// found is a folder in a thing that is to go.
type foundFolder struct {
	folder cryptomator.Folder
	place  string
	in     []string // the ids of the folders to which its entries lead
	isGone bool     // the last call has taken the place away already
}

var errTrashChanged = errors.New("another trash operation disappeared during the scan")

// Another worker can tidy an empty operation between two lists. Start over before moving anything, including the checks
// for foreign files in the tree. Only a complete new scan can show whether another entry still leads to one of its folders.
func (x *erasing) checkedTree(ctx context.Context, name, stored string) ([]*foundFolder, error) {
	entry := x.operation + "/" + stored
	var id string
	for attempt := range 3 {
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		if attempt > 0 {
			kind, err := x.check(ctx, queue.Erased{Name: name, Kind: wire.Folder}, stored)
			if err != nil {
				return nil, err
			}
			if kind != wire.Folder {
				return nil, errOther(name)
			}
		}
		all, err := x.collect(ctx, name, entry)
		if err != nil {
			return nil, err
		}
		if attempt > 0 && (len(all) == 0 || all[0].folder.ID() != id) {
			return nil, errOther(name)
		}
		if len(all) == 0 {
			return all, nil
		}
		id = all[0].folder.ID()
		if err := x.mayGo(ctx, name, entry, all); err != errTrashChanged {
			return all, err
		}
	}
	return nil, wire.Errorf(wire.CodeRemoteError, "the trash changed while the vault was being checked for other entries. Try again")
}

// tree deletes a folder with everything in it. An error ends the call.
func (x *erasing) tree(ctx context.Context, tree queue.Erased) error {
	name := x.names[tree.Name]
	all, err := x.checkedTree(ctx, name, tree.Name)
	switch {
	case err != nil && (ctx.Err() != nil || isOfServer(err)):
		return err
	case err != nil:
		x.end(name, false, err)
		return nil
	}
	partly := false
	for _, hold := range tree.Holds { // what was deleted in a folder of it before goes too, as at every server
		if err := x.held(ctx, hold); err != nil && (ctx.Err() != nil || queue.WasInterrupted(ctx, err)) {
			x.ended[name] = true // a part of it can be gone
			return err
		} else if err != nil {
			x.end(name, true, err)
			return nil
		}
		partly = true
	}
	tree.Holds = nil
	for _, f := range slices.Backward(all) {
		if f.isGone || x.stays[f.folder.ID()] { // the other ones have something else that leads there
			continue
		}
		err := x.to.Move(ctx, queue.Move{Item: letters(tree.ID, "place", f.folder.ID()), Connection: x.o.base.Connection, From: x.o.at(f.place).Path,
			To: x.o.at(x.operation + "/" + loose + letters(f.folder.ID())).Path, Kind: wire.Folder})
		x.alive()
		switch {
		case err == nil:
			partly, x.away[f.place] = true, true
		case missingForErase(err): // somebody has just deleted it
		case hasNotMoved(err, false) && !isOfServer(err):
			x.end(name, partly, x.explain(err))
			return nil
		default:
			x.ended[name] = x.ended[name] || partly // the next call goes on with it
			return x.explain(err)
		}
	}
	if err := x.loosePlaces(ctx); err != nil {
		if x.ended[name] = true; queue.WasInterrupted(ctx, err) || ctx.Err() != nil {
			return err
		}
		x.end(name, true, err)
		return nil
	}
	err = x.below(ctx, []queue.Erased{tree}, func(_ string, isPart bool, err error) {
		x.away[x.operation+"/"+tree.Name] = err == nil
		x.end(name, err != nil && (partly || isPart), err)
	})
	x.ended[name] = x.ended[name] || partly
	return err
}

// operationList must show the time of the deletion and every place that was moved here, even by an earlier engine.
func (x *erasing) operationList(ctx context.Context) (wire.Listing, error) {
	l, err := x.o.t.below.List(ctx, x.o.at(x.operation))
	if err != nil {
		return wire.Listing{}, x.explain(err)
	}
	if !listedAll(l) {
		return wire.Listing{}, wire.Errorf(wire.CodeRemoteError, "the server does not show everything in the trash of the vault. Try again")
	}
	return l, nil
}

// loosePlaces deletes the places of folders that have been brought into the folder of the operation, also by the last call.
func (x *erasing) loosePlaces(ctx context.Context) error {
	l, err := x.operationList(ctx)
	if err != nil {
		return err
	}
	var some []queue.Erased
	for _, e := range l.Entries {
		if e.Kind == wire.Folder && isLoose(e.Name) {
			some = append(some, queue.Erased{ID: letters(e.Name), Name: e.Name, Kind: wire.Folder})
		}
	}
	if len(some) == 0 {
		return nil
	}
	var why error
	err = x.below(ctx, some, func(_ string, _ bool, err error) {
		if why == nil {
			why = err
		}
	})
	if err != nil {
		return err
	}
	return why
}

// held deletes everything in the folder of another operation for good. The error is the first one.
func (x *erasing) held(ctx context.Context, path string) error {
	operation, inside, isTrash := splitTrash(path)
	if !isTrash || operation == "" || len(inside) > 0 {
		return wire.Errorf(wire.CodeInternal, "%q is no folder in the trash", path)
	}
	var first error
	y := &erasing{changing: x.changing, operation: operation, names: map[string]string{}, ended: map[string]bool{}, gone: x.gone, leads: x.leads, times: x.times, away: x.away}
	y.Erase = queue.Erase{Folder: wire.Location{Connection: x.Folder.Connection, Path: path}, Operation: nameOf(operation)}
	y.on = queue.Erasing{Gone: x.on.Gone, Link: x.on.Link, Ended: func(_ string, _ bool, err error) {
		if first == nil {
			first = err
		}
	}}
	l, err := x.o.t.below.List(ctx, x.o.at(operation))
	if missingForErase(err) {
		return nil
	} else if err != nil {
		return x.explain(err)
	}
	if err := checkEraseList(path, l); err != nil {
		return err
	}
	if slices.ContainsFunc(l.Entries, func(e wire.Entry) bool {
		return cryptomator.IsShort(e.Name) || strings.HasSuffix(e.Name, ".c9r") && e.Name != cryptomator.BackupFile
	}) {
		if y.in, _, err = x.o.begins(ctx, operation); err != nil { // without the BackupFile, which goes last, nothing is there any more
			return err
		}
	}
	// It goes by the names at the server: an entry that is half deleted has no other one any more.
	things, all := map[string]queue.Erased{}, []string(nil)
	for _, e := range l.Entries {
		if e.Name == cryptomator.BackupFile || names.IsTemporary(e.Name) || isLoose(e.Name) {
			continue
		}
		name := path
		if opened, err := y.in.folder.Open(e.Name, nil); err == nil && opened.Added == "" {
			name = opened.Name
		} else if !cryptomator.IsShort(e.Name) {
			return errForeign(path, e.Name)
		}
		thing := queue.Erased{ID: letters(x.operation, operation, e.Name), Name: name}
		if e.Kind == wire.File {
			thing.Kind, thing.MTime = wire.File, e.MTime
			if e.Size != nil {
				if plain, err := x.o.keys.Plain(*e.Size); err == nil {
					thing.Size = &plain
				}
			}
		}
		y.names[e.Name], things[e.Name] = name, thing
		all = append(all, e.Name)
	}
	if err = y.entries(ctx, all, things); err == nil {
		err = first
	}
	if err == nil {
		err = y.loosePlaces(ctx)
	}
	if x.gone, x.leads, x.times = y.gone, y.leads, y.times; err == nil {
		x.o.t.Tidy(ctx, y.Folder)
	}
	return err
}

// loose is how the place of a folder is called once nothing leads to it any more, in the folder of the operation that deletes it. People cannot have such
// a name there: what they know is encrypted.
const loose = "place-"

func isLoose(name string) bool {
	return strings.HasPrefix(name, loose) && len(name) == len(loose)+len(letters())
}

// collect returns the folders in a thing, each one before those in it. What an app shows no name for keeps all of it: that is of somebody else.
func (x *erasing) collect(ctx context.Context, name, entry string) ([]*foundFolder, error) {
	ids, err := x.ids(ctx, []string{entry})
	if err != nil || ids[0] == "" {
		return nil, err
	}
	var all []*foundFolder
	seen := map[string]bool{}
	for next := []string{ids[0]}; len(next) > 0; {
		level := make([]*foundFolder, 0, len(next))
		for _, id := range next {
			if seen[id] {
				continue
			}
			seen[id] = true
			folder, err := x.o.keys.Folder([]byte(id))
			if err != nil {
				return nil, x.o.explained(err, name)
			}
			place, err := folder.Path()
			if err != nil {
				return nil, x.o.explained(err, name)
			}
			level = append(level, &foundFolder{folder: folder, place: place})
		}
		asked := make([]func(context.Context) error, len(level))
		for i, f := range level {
			asked[i] = func(ctx context.Context) error { return x.inside(ctx, name, f) }
		}
		for _, err := range inParallel(ctx, x.o.t.below.AtOnce(x.o.base), asked) {
			if err != nil {
				return nil, err
			}
		}
		all, next = append(all, level...), nil
		for _, f := range level {
			next = append(next, f.in...)
		}
	}
	return all, nil
}

// inside finds out what is in the place of a folder.
func (x *erasing) inside(ctx context.Context, name string, f *foundFolder) error {
	l, err := x.o.t.below.List(ctx, x.o.at(f.place))
	x.alive()
	if f.isGone = missingForErase(err); f.isGone {
		return nil
	} else if err != nil {
		return x.explain(err)
	}
	if err := checkEraseList(name, l); err != nil {
		return err
	}
	var entries []string
	for _, e := range l.Entries {
		if e.Name == cryptomator.BackupFile && e.Kind == wire.File || names.IsTemporary(e.Name) {
			continue
		}
		if !cryptomator.IsShort(e.Name) {
			if opened, err := f.folder.Open(e.Name, nil); errors.Is(err, cryptomator.ErrLocked) {
				return x.o.explained(err, name)
			} else if err != nil || opened.Added != "" {
				return errForeign(name, e.Name)
			}
		}
		if e.Kind == wire.File {
			if isNewer, err := x.isNewer(ctx, e.MTime); err != nil {
				return err
			} else if isNewer {
				return errNewer(name)
			}
		}
		if e.Kind == wire.Folder {
			entries = append(entries, f.place+"/"+e.Name)
		} else if cryptomator.IsShort(e.Name) {
			return errForeign(name, e.Name)
		}
	}
	ids, err := x.ids(ctx, entries)
	if err != nil {
		return err
	}
	// A child entry goes with the whole place. Its id alone cannot tell us whether somebody keeps other files beside it.
	asked := make([]func(context.Context) error, len(entries))
	for i, entry := range entries {
		asked[i] = func(ctx context.Context) error {
			l, err := x.o.t.below.List(ctx, x.o.at(entry))
			x.alive()
			if err != nil {
				return x.explain(err)
			}
			payload, err := entryContents(name, l)
			if err != nil {
				return err
			}
			if (ids[i] != "") != (payload.Name == cryptomator.DirFile) {
				return errOther(name)
			}
			if payload.Name == cryptomator.ContentFile {
				if isNewer, err := x.isNewer(ctx, payload.MTime); err != nil {
					return err
				} else if isNewer {
					return errNewer(name)
				}
			}
			return nil
		}
	}
	for _, err := range inParallel(ctx, x.o.t.below.AtOnce(x.o.base), asked) {
		if err != nil {
			return err
		}
	}
	f.in = slices.DeleteFunc(ids, func(id string) bool { return id == "" })
	return nil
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

// isNewer reports whether something was saved after the deletion.
func (x *erasing) isNewer(ctx context.Context, mtime *time.Time) (bool, error) {
	if x.since == nil || mtime == nil || mtime.Sub(*x.since) <= changed {
		return false, nil
	}
	x.asking.Lock()
	defer x.asking.Unlock()
	// A copy keeps the time of its file, and that can be one of the future. Nothing was saved then, and only the server knows what time it is there.
	if x.now == nil {
		shop, err := x.shop(ctx, letters("the time", x.operation, time.Now().String()))
		if err != nil {
			return false, err
		}
		around, name := split(shop)
		l, err := x.o.t.below.List(ctx, x.o.at(around)) // a look at a folder does not say its time
		_ = x.sweep(ctx, shop)
		if err != nil {
			return false, x.explain(err)
		}
		if i := slices.IndexFunc(l.Entries, func(e wire.Entry) bool { return e.Name == name }); i >= 0 {
			x.now = l.Entries[i].MTime
		}
		if x.now == nil { // then everything counts as newer
			x.now = new(time.Now().AddDate(100, 0, 0))
		}
	}
	return mtime.Sub(*x.now) <= changed, nil
}

// mayGo looks for what keeps the places of some folders: something that was saved after the deletion, and another entry that leads to one of them, in the
// whole vault and its trash. An app that has remembered an old id can have made one. What can be reached from that stays, and only the entry goes.
func (x *erasing) mayGo(ctx context.Context, name, entry string, all []*foundFolder) error {
	if x.leads == nil {
		if err := x.scan(ctx); err != nil {
			return err
		}
	}
	ours := map[string]bool{}
	for _, f := range all {
		ours[f.place] = true
		if isNewer, err := x.isNewer(ctx, x.times[f.place]); err != nil {
			return err
		} else if isNewer {
			return errNewer(name)
		}
	}
	leads := map[string]bool{}
	for _, one := range x.leads {
		place, _ := split(one.entry)
		if one.entry != entry && !ours[place] && !x.away[place] && !x.away[one.entry] {
			leads[one.id] = true
		}
	}
	// All that is below something that stays has to stay too. The folders are in the order in which they were found, but an entry can lead back.
	for hasMore := true; hasMore; {
		hasMore = false
		for _, f := range all {
			if !leads[f.folder.ID()] {
				continue
			}
			for _, id := range f.in {
				hasMore = hasMore || !leads[id]
				leads[id] = true
			}
		}
	}
	x.stays = leads
	return nil
}

// scan reads every DirFile of the vault and its trash.
func (x *erasing) scan(ctx context.Context) error {
	x.times = map[string]*time.Time{}
	lists := func(folders []string, arePlaces bool) (all []string, err error) { // the folders in them
		found := make([][]string, len(folders))
		asked := make([]func(context.Context) error, len(folders))
		for i, folder := range folders {
			asked[i] = func(ctx context.Context) error {
				l, err := x.o.t.below.List(ctx, x.o.at(folder))
				x.alive()
				if isMissing(err) {
					// The list above just named this folder. It may hold the only other entry for a place that would go.
					if folder == "" || folder == cryptomator.DataFolder {
						return x.o.errGone()
					}
					if op, _, ok := splitTrash(folder); ok && op == folder && folder != x.operation && missingForErase(err) {
						return errTrashChanged
					}
					return wire.Errorf(wire.CodeRemoteError, "a folder disappeared while the vault was being checked for other entries. Try again")
				} else if err != nil {
					return x.explain(err)
				}
				if !listedAll(l) {
					return wire.Errorf(wire.CodeRemoteError, "the server does not show everything in the vault, so nobody knows whether something else leads to what would be deleted: %s", x.o.text(l.Lost, nil))
				}
				for _, e := range l.Entries {
					if e.Kind != wire.Folder {
						continue
					}
					at := join(folder, e.Name)
					found[i] = append(found[i], at)
					if arePlaces {
						x.mu.Lock()
						x.times[at] = e.MTime
						x.mu.Unlock()
					}
				}
				return nil
			}
		}
		var changed bool
		for _, err := range inParallel(ctx, x.o.t.below.AtOnce(x.o.base), asked) {
			if err == errTrashChanged {
				changed = true // an incomplete listing or any other error in the same batch must still stop the deletion
			} else if err != nil {
				return nil, err
			}
		}
		if changed {
			return nil, errTrashChanged
		}
		return slices.Concat(found...), ctx.Err()
	}
	top, err := lists([]string{""}, false)
	if err != nil {
		return err
	}
	var data, trash []string
	for _, folder := range top {
		switch {
		case folder == cryptomator.DataFolder:
			data = append(data, folder)
		case folder == names.Trash, folder == names.VisibleTrash:
			operations, err := lists([]string{folder}, false)
			if err != nil {
				return err
			}
			trash = append(trash, operations...)
		case names.IsTrash(folder):
			trash = append(trash, folder)
		}
	}
	if len(data) == 0 { // all that is known by then says that nothing leads anywhere
		return x.o.errGone()
	}
	halves, err := lists(data, false)
	if err != nil {
		return err
	}
	folders, err := lists(halves, true)
	if err != nil {
		return err
	}
	entries, err := lists(append(folders, trash...), false)
	if err != nil {
		return err
	}
	entries = slices.DeleteFunc(entries, func(entry string) bool { // places on their way out of this one
		_, name := split(entry)
		return isLoose(name)
	})
	ids, err := x.ids(ctx, entries)
	if err != nil {
		return err
	}
	x.leads = []leading{}
	for i, id := range ids {
		if id != "" {
			x.leads = append(x.leads, leading{entries[i], id})
		}
	}
	return nil
}
