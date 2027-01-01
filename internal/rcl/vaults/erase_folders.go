package vaults

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file deletes folders in the trash for good. Nobody can undo that, and an app that still has such a folder open goes on working in it and hears of no
// error. So nothing of a folder goes before all of it is out of everybody's reach and proven to be what was there when somebody said yes. Everything else is
// no reason to delete: what has changed, what is missing, and what nobody knows any more. Then all of it goes back, and it stays in the trash.
//
// A folder has one of these states at the server, and one request leads from each to the next one. So whatever engine goes on knows what it may do:
//
//   - Only its entry is in the folder of the operation, and the places of all folders in it are in DataFolder.
//   - A folder "places-…" is beside the entry, with the file "seen" in it. That says what was in each place when everything that could keep it was asked
//     for. Only then do the places come there, one after the other. Nothing was deleted yet, and all of them can go back.
//   - The same folder is called "going-…". All places were in it and had what "seen" says, and nothing else in the vault leads to one of them. From then on
//     a part can be gone, so nothing goes back any more. The entry goes after that, and a second, empty folder with such a name says it until then.
//
// To take it back, the folder gets a name of that form that nobody else knows, before the first place goes back. So either it has that one or "going-…", also if
// another engine is at work or a rename arrives late: nobody brings another place into it, and nobody says any more that deleting has begun.
const (
	gatheredPlaces = "places-"
	goingPlaces    = "going-"
	seenFile       = "seen"
	seenHead       = "filebridge 1" // the first line of seenFile. Whoever does not know it knows nothing of what was seen.
	olderPlace     = "place-"       // so an earlier version has begun the names of places in the folder of the operation itself
)

// isGathering reports whether something in the folder of an operation is one of these two. People cannot have such a name there: what they know is encrypted.
func isGathering(name string) bool {
	rest, isPlaces := strings.CutPrefix(name, gatheredPlaces)
	rest, isGoing := strings.CutPrefix(rest, goingPlaces)
	return isPlaces != isGoing && len(rest) == len(letters())
}

// gatheredFor is where the places of the folders in a thing are brought together.
func gatheredFor(operation, entry string) string {
	return operation + "/" + gatheredPlaces + letters(entry)
}

// A place is called there as at its old place, without the slash, so that nobody needs anything else to bring it back.
func gatheredName(place string) string {
	return strings.ReplaceAll(strings.TrimPrefix(place, cryptomator.DataFolder+"/"), "/", "")
}

// placeSize is how long such a name is.
const placeSize = 32

// strays returns those folders with places in that of an operation that belong to none of its entries: an engine has ended while it brought the places back.
func strays(operation string, names []string) (all []string) {
	isKnown := map[string]bool{}
	for _, name := range names {
		isKnown[gatheredFor(operation, name)] = true
	}
	for _, name := range names {
		if at := operation + "/" + name; isGathering(name) && strings.HasPrefix(name, gatheredPlaces) && !isKnown[at] {
			all = append(all, at)
		}
	}
	return all
}

func placeOfGathered(name string) (place string, is bool) {
	if len(name) != placeSize || strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return "", false
	}
	return cryptomator.DataFolder + "/" + name[:2] + "/" + name[2:], true
}

// lot is a folder in the trash that goes as a whole.
type lot struct {
	thing queue.Erased
	name  string         // as people know it
	trees []*deletedTree // its own one comes first, and then those that were deleted in one of its folders before
	holds []string       // the folders of the operations of these
	// isGoing says that an earlier call has begun to delete it, and isTouched that this one has sent something that changes it.
	isGoing, isTouched, hasEnded bool
	isOlder                      bool // whether an earlier version has begun with something beside it, and nobody can bring that back
}

// deletedTree is an entry in the folder of an operation that leads to a folder, and everything below that.
type deletedTree struct {
	operation, entry string
	name             string // for errors
	since            *time.Time
	isGathered       bool              // whether its gatheredFor is there
	here             map[string]bool   // the places in that
	was              map[string]string // what an earlier call has seen in each of them
	root             string            // the id of its folder
	all              []*foundFolder
	stays            map[string]bool   // the ids of the folders to which something else leads too
	seen             map[string]string // the sum of what is in each place that goes, by its gatheredName
	isUnwritten      bool              // whether the server has no room for that, so only this call knows it
}

func (d *deletedTree) gathered() string { return gatheredFor(d.operation, d.entry) }
func (d *deletedTree) going() string    { return goingFor(d.operation, d.entry) }

func goingFor(operation, entry string) string {
	return operation + "/" + goingPlaces + letters(entry)
}

// endingFor is there while only the entry is left of a thing.
func endingFor(operation, entry string) string {
	return operation + "/" + goingPlaces + letters(entry, "the entry")
}

// hasBegun reports whether a part of a thing in the trash can be gone.
func (c changing) hasBegun(ctx context.Context, operation, entry string) (is bool, err error) {
	for _, at := range []string{goingFor(operation, entry), endingFor(operation, entry)} {
		if !is && err == nil {
			is, err = c.has(ctx, at)
		}
	}
	return is, c.o.error(err, nil)
}

func (h operationHas) hasBegun(operation, entry string) bool {
	_, isGoing := h.entries[lastPart(goingFor(operation, entry))]
	_, isEnding := h.entries[lastPart(endingFor(operation, entry))]
	return isGoing || isEnding
}

// foundFolder is a folder in a thing that is to go.
type foundFolder struct {
	folder  cryptomator.Folder
	place   string
	in      []string // the ids of the folders to which its entries lead
	isThere bool
	newest  *time.Time // of what is in it, or nil
	sum     string     // of everything in it: names, sizes, times and the ids of folders
}

// operationHas is what the folder of an operation has in it, if its list is complete.
type operationHas struct {
	entries map[string]wire.Entry
	since   *time.Time // when it was made, by the clock of the server: nothing was deleted before that
}

// errNoOperation means that there is no such folder any more.
var errNoOperation = errors.New("the folder of the operation is gone")

func (x *erasing) lookInto(ctx context.Context, operation, name string) (is operationHas, err error) {
	l, err := x.o.t.below.List(ctx, x.o.at(operation))
	if x.alive(); missingForErase(err) {
		return is, errNoOperation
	} else if err != nil {
		return is, x.explain(err)
	}
	if err := checkEraseList(name, l); err != nil {
		return is, err
	}
	is.entries = map[string]wire.Entry{}
	for _, e := range l.Entries {
		if is.entries[e.Name] = e; e.Name == cryptomator.BackupFile {
			is.since = e.MTime
		}
	}
	return is, nil
}

// folders deletes folders with everything in them. What can go is only decided when the places of all of them are out of reach, so the whole vault is searched
// once before that and once after it, and not for each folder.
func (x *erasing) folders(ctx context.Context, things []queue.Erased) error {
	leave, err := x.alone(ctx)
	if err != nil {
		return err
	}
	defer leave()
	// Without things it deletes nothing, and says whether it can at all. Otherwise the places would be taken away from the folders for nothing.
	if err := x.below(ctx, x.operation, nil, func(string, bool, error) {}); err != nil {
		return err
	}
	has, err := x.lookInto(ctx, x.operation, "")
	if err == errNoOperation || wire.CodeOf(err) == wire.CodeCannotErase {
		return wire.Errorf(wire.CodeRemoteError, "the server does not show everything in the trash of the vault. Try again")
	} else if err != nil {
		return err
	}
	lots := make([]*lot, 0, len(things))
	for _, thing := range things {
		lots = append(lots, &lot{thing: thing, name: x.names[x.operation+"/"+thing.Name], holds: thing.Holds})
	}
	each := func(do func(*lot) error) error {
		for _, one := range lots {
			if one.hasEnded {
				continue
			}
			err := do(one)
			if err != nil && !isDecided(ctx, err) {
				x.isTouched(lots)
				return err
			} else if err != nil {
				if err := x.keep(ctx, one, err); err != nil {
					x.isTouched(lots)
					return err
				}
			}
		}
		return nil
	}
	isLeft := func() bool {
		return slices.ContainsFunc(lots, func(one *lot) bool { return !one.hasEnded && !one.isGoing })
	}
	if err := each(func(one *lot) error { return x.finds(ctx, one, has) }); err != nil {
		return err
	}
	x.going = map[string]bool{}
	for _, do := range []func(*lot) error{
		func(one *lot) error { return x.gathers(ctx, one) },
		func(one *lot) error { return x.proves(ctx, one) },
	} {
		var scanErr error
		if isLeft() {
			if scanErr = x.scan(ctx); scanErr == nil && x.now.IsZero() {
				scanErr = x.clocks(ctx)
			}
		}
		if err := each(func(one *lot) error {
			switch {
			case one.isGoing:
				return nil
			case scanErr != nil:
				return scanErr
			}
			return do(one)
		}); err != nil {
			return err
		}
	}
	for _, one := range lots {
		if one.hasEnded {
			continue
		}
		if err := x.deletes(ctx, one); err != nil {
			x.isTouched(lots)
			return err
		}
	}
	return nil
}

// alone waits until no other call deletes folders in the trash of this vault.
func (x *erasing) alone(ctx context.Context) (leave func(), err error) {
	turn := x.o.t.erasesIn(x.o.base)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case turn <- struct{}{}:
			return func() { <-turn }, nil
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-tick.C:
			x.alive() // the other one talks to the same server
		}
	}
}

// isDecided reports whether an error says that a thing has to stay, and not that somebody has to ask again.
func isDecided(ctx context.Context, err error) bool {
	return ctx.Err() == nil && !isOfServer(err) && !queue.WasInterrupted(ctx, err) && !errors.As(err, new(unended))
}

// unended is an error of a rename after which nobody knows yet how it has ended. Whoever took something back now could do that before it has got there.
type unended struct{ error }

func (u unended) Unwrap() error { return u.error }

// moved returns the error of a rename for somebody who needs to know whether it can still happen.
func (x *erasing) moved(err error) error {
	if x.alive(); err == nil || hasNotMoved(err, false) {
		return x.explain(err)
	}
	return unended{x.explain(err)}
}

// isTouched notes the things with which the next call goes on, so that nobody says that this one has not touched them.
func (x *erasing) isTouched(lots []*lot) {
	for _, one := range lots {
		x.ended[one.name] = x.ended[one.name] || one.isTouched || one.isGoing
	}
}

// keep ends a thing of which nothing was deleted. What was brought out of reach goes back. If it turns out that deleting has begun after all, by a rename that came
// late or by another engine, everything was proven then, and the thing is not ended but isGoing.
func (x *erasing) keep(ctx context.Context, one *lot, why error) error {
	for i, d := range one.trees {
		for _, f := range d.all {
			delete(x.going, f.place)
			for _, id := range append(f.in, f.folder.ID()) {
				x.needed[id] = true // what leads there from this thing was out of sight when somebody has looked for it
			}
		}
		delete(x.going, d.operation+"/"+d.entry)
		if !d.isGathered {
			continue
		}
		isGoing, err := x.undoes(ctx, d.operation, d.entry, x.alive)
		if err != nil && !isDecided(ctx, err) {
			return err
		} else if err != nil { // it says more than the first one, and putting the folder back tries it again
			why = err
		} else if isGoing && i == 0 {
			one.isGoing = true
			return nil
		}
	}
	// What was seen before does not count. If the engine has ended between the places and the entry, that is all there is, and another one can have begun meanwhile.
	if len(one.trees) > 0 && !one.isOlder && x.leadsSomewhere(ctx, one.trees[0]) {
		why = queue.Whole{Err: why}
	}
	one.hasEnded = true
	x.end(one.name, false, why)
	return nil
}

// leadsSomewhere reports whether the entry of a thing leads to a folder that the server shows now, at its place or where it was brought before deleting began.
func (x *erasing) leadsSomewhere(ctx context.Context, d *deletedTree) bool {
	ids, err := x.ids(ctx, []string{d.operation + "/" + d.entry})
	if err != nil || ids[0] == "" {
		return false
	}
	folder, err := x.o.keys.Folder([]byte(ids[0]))
	if err != nil {
		return false
	}
	place, err := folder.Path()
	if err != nil {
		return false
	}
	if is, err := x.has(ctx, place); err != nil || is {
		return is && err == nil
	}
	l, err := x.o.t.below.List(ctx, x.o.at(d.operation))
	return err == nil && slices.ContainsFunc(l.Entries, func(e wire.Entry) bool {
		if !isGathering(e.Name) || !strings.HasPrefix(e.Name, gatheredPlaces) {
			return false
		}
		is, err := x.has(ctx, d.operation+"/"+e.Name+"/"+gatheredName(place))
		return is && err == nil
	})
}

// finds looks at everything that is in a thing. Nothing has changed at the server when it returns, but for what an earlier call was about to bring back.
func (x *erasing) finds(ctx context.Context, one *lot, has operationHas) error {
	own := &deletedTree{operation: x.operation, entry: one.thing.Name, name: one.name, since: has.since}
	one.trees = []*deletedTree{own}
	if one.isGoing = has.hasBegun(own.operation, own.entry); one.isGoing {
		return nil
	}
	_, own.isGathered = has.entries[lastPart(own.gathered())]
	for name := range has.entries {
		if strings.HasPrefix(name, olderPlace) {
			one.isOlder = true
			return wire.Errorf(wire.CodeChanged, "an earlier version of filebridge has begun to delete “%s” for good and was interrupted, and nobody knows any more what was in it. Nothing was deleted now. What it has taken out of the vault is in %q on the server", one.name, x.o.at(x.operation).Path)
		}
	}
	for _, stray := range strays(x.operation, slices.Collect(maps.Keys(has.entries))) {
		if err := x.restores(ctx, stray, x.alive); err != nil {
			return err
		}
	}
	for _, path := range one.holds {
		operation, inside, isTrash := splitTrash(path)
		if !isTrash || operation == "" || len(inside) > 0 {
			return wire.Errorf(wire.CodeInternal, "%q is no folder in the trash", path)
		}
		trees, err := x.treesOf(ctx, operation, path)
		if err != nil {
			return err
		}
		one.trees = append(one.trees, trees...)
	}
	for _, d := range one.trees {
		if err := x.readGathered(ctx, d); err != nil {
			return err
		}
		if err := x.collect(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

// treesOf returns the folders in the folder of another operation, and checks everything else there.
func (x *erasing) treesOf(ctx context.Context, operation, path string) (trees []*deletedTree, err error) {
	has, err := x.lookInto(ctx, operation, path)
	if err == errNoOperation {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var in step
	if slices.ContainsFunc(slices.Collect(maps.Keys(has.entries)), isEntry) { // without the BackupFile, which goes last, nothing is there any more
		if in, _, err = x.o.begins(ctx, operation); err != nil {
			return nil, err
		}
	}
	isKnown := map[string]bool{} // what can go together with a folder
	for _, e := range slices.SortedFunc(maps.Values(has.entries), func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) }) {
		if e.Name == cryptomator.BackupFile || names.IsTemporary(e.Name) || isGathering(e.Name) && e.Kind == wire.Folder {
			continue
		}
		name := path
		if opened, err := in.folder.Open(e.Name, nil); err == nil && opened.Added == "" {
			name = opened.Name
		} else if !cryptomator.IsShort(e.Name) || e.Kind != wire.Folder {
			return nil, errForeign(path, e.Name)
		}
		if x.names[operation+"/"+e.Name] = name; e.Kind != wire.Folder {
			continue
		}
		kind, err := x.check(ctx, queue.Erased{Name: name}, operation, e.Name)
		if err != nil {
			return nil, err
		} else if kind != wire.Folder {
			continue
		}
		d := &deletedTree{operation: operation, entry: e.Name, name: name, since: has.since}
		isKnown[lastPart(d.going())], isKnown[lastPart(d.gathered())], isKnown[lastPart(endingFor(operation, e.Name))] = true, true, true
		if has.hasBegun(operation, e.Name) { // somebody has begun to delete that one by itself
			continue
		}
		_, d.isGathered = has.entries[lastPart(d.gathered())]
		trees = append(trees, d)
	}
	for _, stray := range strays(operation, slices.Collect(maps.Keys(has.entries))) {
		if err := x.restores(ctx, stray, x.alive); err != nil {
			return nil, err
		} else if is, err := x.has(ctx, stray); err == nil && !is {
			delete(has.entries, lastPart(stray))
		}
	}
	for name := range has.entries {
		if isGathering(name) && !isKnown[name] && !x.hasNoPlaces(ctx, operation+"/"+name) {
			return nil, errForeign(path, name)
		}
	}
	return trees, nil
}

// isEntry reports whether something can only be opened with the id of the folder from which it comes.
func isEntry(name string) bool {
	return cryptomator.IsShort(name) || strings.HasSuffix(name, ".c9r") && name != cryptomator.BackupFile
}

// readGathered finds out what was brought out of reach already, and what an earlier call has seen before that.
func (x *erasing) readGathered(ctx context.Context, d *deletedTree) error {
	d.here = map[string]bool{}
	if !d.isGathered {
		return nil
	}
	l, err := x.o.t.below.List(ctx, x.o.at(d.gathered()))
	if x.alive(); missingForErase(err) {
		return errChanged(d.name)
	} else if err != nil {
		return x.explain(err)
	}
	if err := checkEraseList(d.name, l); err != nil {
		return err
	}
	hasSeen := false
	for _, e := range l.Entries {
		_, isPlace := placeOfGathered(e.Name)
		switch {
		case names.IsTemporary(e.Name): // half of seenFile
		case e.Name == seenFile && e.Kind == wire.File:
			hasSeen = true
		case isPlace && e.Kind == wire.Folder:
			d.here[e.Name] = true
		default:
			return errForeign(d.name, e.Name)
		}
	}
	if hasSeen {
		content, err := x.o.files().Read(ctx, d.gathered()+"/"+seenFile, mostSeen)
		if err != nil {
			return x.explain(err)
		}
		if d.was, err = parseSeen(content); err != nil {
			return errForgotten(d.name)
		}
	} else if len(d.here) > 0 && !d.isUnwritten {
		return errForgotten(d.name)
	}
	return nil
}

const mostSeen = 64 << 20 // a million folders

func packSeen(seen map[string]string) []byte {
	var all bytes.Buffer
	all.WriteString(seenHead + "\n")
	for _, name := range slices.Sorted(maps.Keys(seen)) {
		all.WriteString(name + " " + seen[name] + "\n")
	}
	fmt.Fprintf(&all, "%d\n", len(seen)) // so that nobody takes a part of it for all
	return all.Bytes()
}

func parseSeen(content []byte) (map[string]string, error) {
	lines := strings.Split(string(content), "\n")
	if len(lines) < 3 || lines[0] != seenHead || lines[len(lines)-1] != "" || lines[len(lines)-2] != fmt.Sprint(len(lines)-3) {
		return nil, errors.New("nobody knows this form")
	}
	seen := map[string]string{}
	for _, line := range lines[1 : len(lines)-2] {
		name, sum, _ := strings.Cut(line, " ")
		if _, is := placeOfGathered(name); !is || len(sum) != 2*sumSize || seen[name] != "" {
			return nil, errors.New("nobody knows this form")
		}
		seen[name] = sum
	}
	return seen, nil
}

// gathers writes down what is in the places of a thing, and brings them together in the folder of the operation, where no app finds them. Something that was
// saved after the deletion keeps all of them, and something else that leads to one of them keeps that, with what is below it.
func (x *erasing) gathers(ctx context.Context, one *lot) error {
	if err := x.mayGo(ctx, one); err != nil {
		return err
	}
	known := map[string]bool{}
	for _, d := range one.trees {
		d.seen = map[string]string{}
		for _, f := range d.all {
			if known[f.place] {
				d.stays[f.folder.ID()] = true // another one in this thing takes it along
			} else if f.isThere && !d.stays[f.folder.ID()] {
				known[f.place], d.seen[gatheredName(f.place)] = true, f.sum
			}
		}
		if d.was != nil && !maps.Equal(d.was, d.seen) {
			return errChanged(d.name)
		}
		for name := range d.here {
			if d.seen[name] == "" {
				return errChanged(d.name)
			}
		}
	}
	for _, d := range one.trees {
		x.going[d.operation+"/"+d.entry] = true
		if len(d.seen) == 0 && !d.isGathered {
			continue
		}
		one.isTouched = true
		if !d.isGathered {
			if err := x.to.MakeFolder(ctx, x.o.at(d.gathered())); err != nil {
				return errNoRoom(x.explain(err))
			}
			d.isGathered = true
		}
		if d.was == nil {
			_, err := x.to.NewFile(ctx, x.o.at(d.gathered()+"/"+seenFile), packSeen(d.seen))
			if err != nil && (!isDecided(ctx, err) || errors.Is(err, queue.ErrExists)) {
				return x.explain(err)
			}
			// On a full disk nobody could make room otherwise. This call knows by itself what it has seen. If it ends before the proof, the next one
			// does not, and brings everything back.
			d.isUnwritten = err != nil
		}
		for _, f := range slices.Backward(d.all) { // the deepest ones first, so an app that still looks at an outer one finds less and less, and no damage
			name := gatheredName(f.place)
			if d.seen[name] == "" || d.here[name] {
				continue
			}
			err := x.to.Move(ctx, queue.Move{Item: letters(one.thing.ID, "place", d.entry, f.folder.ID()), Connection: x.o.base.Connection, From: x.o.at(f.place).Path,
				To: x.o.at(d.gathered() + "/" + name).Path, Kind: wire.Folder})
			if missingForErase(err) { // somebody has just deleted it
				return errChanged(d.name)
			} else if err = x.moved(err); err != nil {
				return err
			}
			x.going[f.place], d.here[name] = true, true
		}
	}
	return nil
}

// proves returns an error if a thing that is out of reach by now is not exactly what was seen before, or if something else in the vault leads to a part of it.
func (x *erasing) proves(ctx context.Context, one *lot) error {
	ours := map[string]bool{}
	for _, d := range one.trees {
		ours[d.operation+"/"+d.entry] = true
	}
	leads := maps.Clone(x.needed)
	for _, other := range x.leads {
		if !ours[other.entry] && !x.deleted[other.entry] {
			leads[other.id] = true
		}
	}
	for _, d := range one.trees {
		if err := x.readGathered(ctx, d); err != nil {
			return err
		}
		if d.isGathered && !d.isUnwritten && !maps.Equal(d.was, d.seen) || len(d.here) != len(d.seen) {
			return errChanged(d.name)
		}
		before := d.root
		if err := x.collect(ctx, d); err != nil {
			return err
		} else if d.root != before {
			return errChanged(d.name)
		}
		now := map[string]string{}
		for _, f := range d.all {
			if id := f.folder.ID(); d.stays[id] || !f.isThere {
				continue
			} else if now[gatheredName(f.place)] = f.sum; leads[id] {
				return errUsed(d.name)
			}
		}
		if !maps.Equal(now, d.seen) {
			return errChanged(d.name)
		}
	}
	return nil
}

// deletes takes a thing away that was proven, also by an earlier call.
func (x *erasing) deletes(ctx context.Context, one *lot) error {
	own, operation := one.trees[0], x.operation
	if !one.isGoing && slices.ContainsFunc(one.trees, func(d *deletedTree) bool {
		return slices.ContainsFunc(d.all, func(f *foundFolder) bool { return x.needed[f.folder.ID()] })
	}) { // since somebody has looked, another one has turned out to stay
		if err := x.keep(ctx, one, errUsed(own.name)); err != nil || one.hasEnded {
			return err
		}
	}
	hasPlaces := one.isGoing || own.isGathered
	if !one.isGoing && (own.isGathered || len(one.holds) > 0) {
		// From here on a part of it can be gone, and whoever goes on has to know that.
		one.isTouched = true
		var err error
		if own.isGathered {
			err = x.to.Move(ctx, queue.Move{Item: letters(one.thing.ID, "going", own.entry), Connection: x.o.base.Connection, From: x.o.at(own.gathered()).Path,
				To: x.o.at(own.going()).Path, Kind: wire.Folder})
		} else {
			err = x.to.MakeFolder(ctx, x.o.at(own.going()))
		}
		if err = x.moved(err); err != nil && isDecided(ctx, err) {
			if err := x.keep(ctx, one, err); err != nil || one.hasEnded {
				return err
			}
		} else if err != nil {
			return err
		}
		one.isGoing, hasPlaces = true, true
	}
	partly := one.isGoing
	fails := func(err error) error {
		if x.ended[one.name] = true; !isDecided(ctx, err) {
			return err
		}
		one.hasEnded = true
		x.end(one.name, true, err)
		return nil
	}
	for _, path := range one.holds {
		if err := x.empties(ctx, path); err != nil {
			return fails(err)
		}
	}
	ending := endingFor(operation, own.entry)
	if hasPlaces {
		if err := x.to.MakeFolder(ctx, x.o.at(ending)); err != nil && !isDecided(ctx, err) {
			return fails(x.explain(err))
		} // without room for it, only the words are wrong after an interruption: the next call says then that nothing is gone
		var why error
		err := x.below(ctx, operation, []queue.Erased{{ID: letters(own.going()), Name: lastPart(own.going()), Kind: wire.Folder}}, func(_ string, _ bool, err error) { why = err })
		if err = cmp.Or(err, why); err != nil {
			return fails(err)
		}
	}
	thing := one.thing
	thing.Holds = nil
	var why error
	err := x.below(ctx, operation, []queue.Erased{thing}, func(_ string, isPart bool, err error) {
		one.hasEnded, partly, why = true, partly || isPart, err
	})
	x.ended[one.name] = x.ended[one.name] || partly
	if err == nil && one.hasEnded && why == nil {
		if x.deleted[operation+"/"+own.entry] = true; hasPlaces {
			if err = x.erase(ctx, operation, []queue.Erased{{ID: letters(ending), Name: lastPart(ending), Kind: wire.Folder}}); isDecided(ctx, err) {
				err, why = nil, err
			}
		}
	}
	if one.hasEnded = one.hasEnded && err == nil; one.hasEnded {
		x.end(one.name, why != nil && partly, why)
	}
	return err
}

// empties deletes everything in the folder of another operation that goes along with a thing, and then that folder. All of it was proven.
func (x *erasing) empties(ctx context.Context, path string) error {
	operation, _, _ := splitTrash(path)
	has, err := x.lookInto(ctx, operation, path)
	if err == errNoOperation {
		return nil
	} else if err != nil {
		return err
	}
	var places, entries []queue.Erased
	for _, name := range slices.Sorted(maps.Keys(has.entries)) {
		switch e := has.entries[name]; {
		case name == cryptomator.BackupFile, names.IsTemporary(name):
		case isGathering(name) && e.Kind == wire.Folder:
			places = append(places, erased(e))
		case isEntry(name):
			entries = append(entries, erased(e))
		default:
			return errForeign(path, name)
		}
	}
	for _, some := range [][]queue.Erased{places, entries} {
		if len(some) == 0 {
			continue
		}
		var why error
		if err := x.below(ctx, operation, some, func(name string, _ bool, err error) {
			x.deleted[operation+"/"+name] = err == nil
			why = cmp.Or(why, err)
		}); err != nil || why != nil {
			return cmp.Or(err, why)
		}
	}
	x.o.t.Tidy(ctx, wire.Location{Connection: x.Folder.Connection, Path: path})
	return nil
}

// hasNoPlaces reports whether nothing is in such a folder that anybody could need.
func (c changing) hasNoPlaces(ctx context.Context, gathered string) bool {
	l, err := c.o.t.below.List(ctx, c.o.at(gathered))
	return err == nil && listedAll(l) && !slices.ContainsFunc(l.Entries, func(e wire.Entry) bool {
		return !names.IsTemporary(e.Name) && (e.Kind != wire.File || e.Name != seenFile)
	})
}

// undoes takes back what an erase has begun with a thing in the trash, if that has deleted nothing yet. See above for the name that the folder gets first. isGoing
// means that a part of the thing can be gone.
func (c changing) undoes(ctx context.Context, operation, entry string, alive func()) (isGoing bool, err error) {
	gathered := gatheredFor(operation, entry)
	isThere, err := c.has(ctx, gathered)
	if alive(); err != nil {
		return false, c.o.error(err, nil)
	}
	if isThere {
		mine, err := c.takes(ctx, gathered)
		if alive(); err == nil {
			err = c.restores(ctx, mine, alive)
		} else if missingForErase(err) { // somebody else was quicker
			err = nil
		}
		if err != nil {
			return false, err
		}
	}
	if isGoing, err = c.hasBegun(ctx, operation, entry); err != nil || isGoing {
		return isGoing, err
	}
	l, err := c.o.t.below.List(ctx, c.o.at(operation))
	if err != nil && !isMissing(err) {
		return false, c.o.error(err, nil)
	}
	for _, stray := range strays(operation, namesOf(l)) { // an earlier call can have given it that name, and have heard nothing any more
		if err := c.restores(ctx, stray, alive); err != nil {
			return false, err
		}
	}
	return false, nil
}

// takes gives such a folder a name that nobody else knows.
func (c changing) takes(ctx context.Context, gathered string) (mine string, err error) {
	operation, _ := split(gathered)
	mine = operation + "/" + gatheredPlaces + strings.ToLower(rand.Text())
	err = c.to.Move(ctx, queue.Move{Item: strings.ToLower(rand.Text()), Connection: c.o.base.Connection, From: c.o.at(gathered).Path, To: c.o.at(mine).Path, Kind: wire.Folder})
	if err != nil && !hasNotMoved(err, false) {
		return "", unended{c.o.error(err, nil)}
	}
	return mine, c.o.error(err, nil)
}

// restores brings back the places in a folder whose name nobody else knows, and deletes that.
func (c changing) restores(ctx context.Context, mine string, alive func()) error {
	if err := c.placesBack(ctx, mine, alive); err != nil || !c.hasNoPlaces(ctx, mine) { // or something of somebody else is in it
		return err
	}
	operation, name := split(mine)
	_ = c.erase(ctx, operation, []queue.Erased{{ID: letters(mine), Name: name, Kind: wire.Folder}})
	return nil
}

// placesBack gives the places that were brought together for a thing in the trash their names again. Nobody has deleted anything in them yet.
func (c changing) placesBack(ctx context.Context, gathered string, alive func()) error {
	l, err := c.o.t.below.List(ctx, c.o.at(gathered))
	if alive(); missingForErase(err) {
		return nil
	} else if err != nil {
		return c.o.error(err, nil)
	} else if !listedAll(l) {
		return wire.Errorf(wire.CodeRemoteError, "the server does not show everything in the trash of the vault. Try again")
	}
	var all []string
	for _, e := range l.Entries {
		if _, is := placeOfGathered(e.Name); is {
			all = append(all, e.Name)
		}
	}
	// A list can be older than what it is about. seenFile says what else can be there, and the server is asked about each of these by its name.
	content, err := c.o.files().Read(ctx, gathered+"/"+seenFile, mostSeen)
	if err != nil && !isDecided(ctx, err) {
		return c.o.error(err, nil)
	}
	seen, _ := parseSeen(content) // and without one, the list is all that anybody knows
	for _, name := range slices.Sorted(maps.Keys(seen)) {
		if slices.Contains(all, name) {
			continue
		}
		if is, err := c.has(ctx, gathered+"/"+name); err != nil {
			return c.o.error(err, nil)
		} else if is {
			all = append(all, name)
		}
	}
	for _, name := range all {
		if err := c.placeBack(ctx, gathered, name); err != nil { // the next try goes on with the others
			return err
		}
		alive()
	}
	return nil
}

// placeBack does that for one of them.
func (c changing) placeBack(ctx context.Context, gathered, name string) error {
	place, _ := placeOfGathered(name)
	back := func() error {
		return c.to.Move(ctx, queue.Move{Item: strings.ToLower(rand.Text()), Connection: c.o.base.Connection, From: c.o.at(gathered + "/" + name).Path,
			To: c.o.at(place).Path, Kind: wire.Folder})
	}
	err := back()
	if missingForErase(err) { // what tidies up empty folders can have taken away the one around it
		half, _ := split(place)
		if is, hasErr := c.has(ctx, gathered+"/"+name); hasErr != nil {
			return c.o.error(hasErr, nil)
		} else if !is {
			return nil
		}
		if err = c.to.MakeFolder(ctx, c.o.at(half)); err == nil {
			err = back()
		}
	}
	if errors.Is(err, queue.ErrExists) {
		// A program that checks a vault makes a place anew that is missing. With nothing but the id in it, that one can go.
		if err = c.away(ctx, strings.ToLower(rand.Text()), place, wire.Folder); err == nil {
			err = back()
		} else if isDecided(ctx, err) {
			err = wire.Errorf(wire.CodeChanged, "another program has made a folder of this vault anew that filebridge has in the trash, and has put something into it. Nothing was deleted, and both are still on the server")
		}
	}
	return c.o.error(err, nil)
}

// errNoRoom is for what an erase has to make at the server before it can delete anything.
func errNoRoom(err error) error {
	if err == nil || isOfServer(err) {
		return err
	}
	return wire.Errorf(wire.CodeOf(err), "filebridge has to make a small folder on the server before it can delete a folder of a vault safely, and could not. If its disk is full, delete a file for good first: %w", err)
}

func errChanged(name string) error {
	return wire.Errorf(wire.CodeChanged, "something in “%s” has changed on the server while it was about to be deleted for good, so nothing was deleted. Another program still has it open. Look at it, and try again", name)
}

func errUsed(name string) error {
	return wire.Errorf(wire.CodeChanged, "something else in the vault leads to a folder in “%s” by now, so nothing was deleted. Another program can have moved it. Look at both, and try again", name)
}

func errForgotten(name string) error {
	return wire.Errorf(wire.CodeChanged, "deleting “%s” for good was interrupted, and nobody knows any more what was in it then, so nothing was deleted. Look at it, and try again", name)
}

func errNoTimes(name string) error {
	return wire.Errorf(wire.CodeCannotErase, "the server does not say when something in “%s” was saved, so nobody knows whether another program has saved something there since the deletion. You can put it back from the trash", name)
}
