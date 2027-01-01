package vaults

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about what is in a folder of a vault. See docs/design/cryptomator.md, "What a list proves".

// mostWarnings is how many things a list names in its warnings. A person reads no more of them.
const mostWarnings = 5

// found is an entry of a list, once everything is known that the names at the server do not say.
type found struct {
	wire.Entry
	id    string // of a folder
	added string // see cryptomator.Opened
	wrong string // what is wrong with it, for people, or ""
	err   error  // nobody could find out what it is
}

// List returns a folder with the names and sizes that the user knows. It asks one question more for each folder in it, and one or two for each name
// that is too long for the server, because a list does not say what these are.
func (t *Table) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return wire.Listing{}, err
	}
	const mostTurns = 3
	for turn := 1; ; turn++ {
		way, err := o.walk(ctx, at.Path, false)
		if err != nil {
			return wire.Listing{}, err
		}
		last := way[len(way)-1]
		place, err := last.folder.Path()
		if err != nil {
			return wire.Listing{}, o.explained(err, at.Path)
		}
		l, err := t.below.List(ctx, o.at(place))
		if isMissing(err) && ctx.Err() == nil {
			if err = o.missingPlace(ctx, way, err); err == nil && turn < mostTurns {
				continue
			} else if err == nil {
				err = wire.Errorf(wire.CodeRemoteError, "somebody else changes “%s” all the time; try again later", at.Path)
			}
			return wire.Listing{}, err
		}
		if err != nil {
			return wire.Listing{}, o.error(err, places{place: cmpPath(at.Path, o.saved().Label)})
		}
		return o.list(ctx, last, place, l)
	}
}

func cmpPath(path, label string) string {
	if path == "" {
		return label
	}
	return path
}

func (o *opened) list(ctx context.Context, in step, place string, l wire.Listing) (wire.Listing, error) {
	all := make([]found, 0, len(l.Entries))
	if err := o.askTogether(ctx, in, l); err != nil {
		return wire.Listing{}, err
	}
	var asked []func(context.Context) error
	ctx, stop := context.WithCancelCause(ctx) // with the first error that ends the list, nobody asks for the others
	defer stop(nil)
	said, isSaid := queue.NewsOf(ctx), int64(len(l.Entries))
	for _, e := range l.Entries {
		if e.Name == cryptomator.BackupFile && e.Kind == wire.File { // a part of the vault, and nothing of the user
			continue
		}
		all = append(all, found{Entry: e})
		i := len(all) - 1
		ask, err := o.look(in, place, &all[i])
		if err != nil {
			return wire.Listing{}, err
		}
		if ask != nil {
			asked = append(asked, func(ctx context.Context) error {
				err := ask(ctx, &all[i])
				if err != nil { // the server is away, for example, or the vault was locked
					stop(err)
				} else if said != nil {
					said(isSaid) // it shows that the server is alive
				}
				return err
			})
		}
	}
	inParallel(ctx, o.t.below.AtOnce(o.base), asked)
	if ctx.Err() != nil {
		return wire.Listing{}, context.Cause(ctx)
	}
	return o.shown(ctx, in, l, all)
}

// askTogether finds out for all entries that are certainly folders at the server, and about which nothing is known, to which folder they lead. look finds
// it then.
func (o *opened) askTogether(ctx context.Context, in step, l wire.Listing) error {
	const atOnce = 256 // so that the news of what is done come now and then
	var entries []entry
	var times []*time.Time
	said := queue.NewsOf(ctx)
	for i, e := range l.Entries {
		if e.Kind == wire.Folder && !cryptomator.IsShort(e.Name) {
			if !o.childAt(keyOf(in.folder, e.Name)).isStill(e.MTime) {
				if name, err := in.folder.Open(e.Name, nil); err == nil && name.Added == "" {
					entries, times = append(entries, entry{in, cryptomator.Name{Stored: e.Name}}), append(times, e.MTime)
				}
			}
		}
		if len(entries) < atOnce && i < len(l.Entries)-1 || len(entries) < 2 {
			continue
		}
		children, err := o.askQuickly(ctx, entries)
		if err != nil {
			return o.error(err, nil)
		}
		for i, c := range children {
			if c != nil {
				c = new(*c)
				c.mtime = times[i]
				o.remember(keyOf(in.folder, entries[i].name.Stored), c)
			}
		}
		if entries, times = entries[:0], times[:0]; said != nil {
			said(int64(len(l.Entries)))
		}
	}
	return nil
}

// look finds out what an entry is, as far as its name and what is known already say it. For the rest, it returns a function. That has an error only
// if there is no reason to go on with the list.
func (o *opened) look(in step, place string, f *found) (ask func(context.Context, *found) error, err error) {
	stored := f.Name
	key := keyOf(in.folder, stored)
	was := o.childAt(key)
	isSame := was.isStill(f.MTime)
	long := ""
	if cryptomator.IsShort(stored) {
		if f.Kind != wire.Folder {
			f.Kind, f.wrong = wire.Foreign, "it is a file, and only a folder can have such a name"
			return nil, nil
		}
		if was != nil {
			long = was.long // it never changes: the short name is made of it
		}
		if long == "" || !isSame || was.kind == cryptomator.File { // what is in a file can change, and then the time of its folder stays
			return func(ctx context.Context, f *found) error { return o.askLong(ctx, in, place, f, long) }, nil
		}
	}
	if err := o.named(in, f, long); err != nil || f.Kind == wire.Foreign || f.Kind == wire.File {
		return nil, err
	}
	if f.Kind != wire.Folder { // a link or something special on this computer
		f.Kind = wire.Foreign
		return nil, nil
	}
	if isSame {
		f.is(was)
		return nil, nil
	}
	return func(ctx context.Context, f *found) error { return o.askFolder(ctx, in, f, stored) }, nil
}

// isStill reports whether an entry of a list, which has this time there, is the one that is known. What an entry is never changes, and only its time says
// whether somebody has put another one there. Where one of the two has none, an answer is good for a while.
func (c *child) isStill(mtime *time.Time) bool {
	switch {
	case c == nil:
		return false
	case mtime != nil && c.mtime != nil:
		return mtime.Equal(*c.mtime)
	}
	return time.Since(c.at) < Fresh
}

// is takes over what is known about an entry.
func (f *found) is(c *child) {
	switch c.kind {
	case cryptomator.Directory:
		f.Kind, f.id = wire.Folder, c.id
	case cryptomator.Link:
		f.Kind, f.Size = wire.Link, nil
	}
}

// named gives an entry the name that the user knows. What does not open is foreign.
func (o *opened) named(in step, f *found, long string) error {
	stored := f.Name
	name, err := in.folder.Open(stored, []byte(long))
	switch {
	case errors.Is(err, cryptomator.ErrLocked):
		return errLocked(o.saved())
	case errors.Is(err, cryptomator.ErrDamaged):
		f.Kind, f.wrong = wire.Foreign, "its long name is missing or damaged"
		return nil
	case err != nil:
		f.Kind = wire.Foreign
		return nil
	}
	if f.Name = name.Name; name.Added != "" {
		f.added = name.Added
		return nil
	}
	if f.Kind == wire.File {
		f.sized(o.keys)
	}
	return nil
}

// sized gives a file the size of its content. nil: no file has the size that is there, so it is damaged, or somebody is just writing it.
func (f *found) sized(keys *cryptomator.Vault) {
	if f.Size == nil {
		return
	}
	plain, err := keys.Plain(*f.Size)
	if f.Size = &plain; err != nil {
		f.Size = nil
	}
}

// askFolder finds out what an entry is that is a folder at the server and has no short name.
func (o *opened) askFolder(ctx context.Context, in step, f *found, stored string) error {
	path, mtime := join(in.path, f.Name), f.MTime
	name := cryptomator.Name{Stored: stored}
	if f.added != "" {
		return nil
	}
	c, err := o.ask(ctx, in, name, path, time.Now())
	switch {
	case err == nil:
		c = new(*c)
		c.mtime = mtime
		o.remember(keyOf(in.folder, stored), c)
		f.is(c)
		return nil
	case ctx.Err() != nil || isOfServer(err):
		return err
	}
	switch other, isOther := errors.AsType[noFolder](err); {
	case isOther && other.kind == cryptomator.Link:
		c := &child{kind: cryptomator.Link, mtime: mtime, at: time.Now()}
		o.remember(keyOf(in.folder, stored), c)
		f.is(c)
	case isOther:
		f.Kind, f.wrong = wire.Foreign, "its folder is missing on the server"
	case isMissing(err): // it was there a moment ago
		f.Name = ""
	default:
		f.err = err
	}
	return nil
}

// askLong finds out what an entry with a short name is, and how it is called. long is that name if it is known.
func (o *opened) askLong(ctx context.Context, in step, place string, f *found, long string) error {
	stored, mtime := f.Name, f.MTime
	entry := place + "/" + stored
	l, err := o.t.below.List(ctx, o.at(entry))
	if err == nil && long == "" {
		var content []byte
		if content, err = o.files().Read(ctx, entry+"/"+cryptomator.NameFile, cryptomator.MostSmall); isMissing(err) && ctx.Err() == nil {
			err = nil // and named says what that means
		}
		long = string(content)
	}
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case err != nil && isMissing(err):
		f.Name = ""
		return nil
	case err != nil && isOfServer(err):
		return o.error(err, places{entry: stored})
	case err != nil:
		f.err = o.error(err, places{entry: stored})
		return nil
	}
	kind, kindErr := cryptomator.KindOf(namesOf(l))
	f.Kind = wire.Folder
	if kind == cryptomator.File {
		i := slices.IndexFunc(l.Entries, func(e wire.Entry) bool { return e.Name == cryptomator.ContentFile })
		f.Kind, f.Size, f.MTime = wire.File, l.Entries[i].Size, l.Entries[i].MTime
	}
	if err := o.named(in, f, long); err != nil || f.Kind == wire.Foreign || f.added != "" {
		return err
	}
	switch {
	case kindErr != nil:
		f.Kind, f.wrong = wire.Foreign, "what belongs to this name is missing on the server"
	case kind == cryptomator.Directory:
		c, err := o.ask(ctx, in, cryptomator.Name{Stored: stored, Long: long}, join(in.path, f.Name), time.Now())
		if err != nil && (ctx.Err() != nil || isOfServer(err)) {
			return err
		} else if err != nil {
			f.err = err
			return nil
		}
		c = new(*c)
		c.mtime, c.long = mtime, long
		o.remember(keyOf(in.folder, stored), c)
		f.is(c)
	default:
		c := &child{kind: kind, long: long, mtime: mtime, at: time.Now()}
		o.remember(keyOf(in.folder, stored), c)
		f.is(c)
	}
	return nil
}

// shown makes the list of all that was found.
func (o *opened) shown(ctx context.Context, in step, l wire.Listing, all []found) (wire.Listing, error) {
	shown := wire.Listing{Entries: make([]wire.Entry, 0, len(all)), Complete: l.Complete, Warnings: []string{}, Unseen: l.Unseen, NoLoops: true}
	if l.Lost != "" {
		shown.Lost = o.text(l.Lost, nil)
	}
	for _, warning := range l.Warnings {
		shown.Warnings = append(shown.Warnings, o.text(warning, nil))
	}
	var lost, broken, others []string
	ours, useless, byID := map[string]bool{}, 0, map[string]string{}
	for _, f := range all {
		if f.Name != "" && f.err == nil && f.wrong == "" && f.added == "" && f.Kind != wire.Foreign {
			ours[f.Name] = true
		}
	}
	for _, f := range all {
		e := f.Entry
		switch {
		case f.Name == "":
			continue
		case f.err != nil:
			lost = append(lost, fmt.Sprintf("“%s”: %s", f.Name, textOf(f.err)))
			continue
		case f.wrong != "":
			broken = append(broken, fmt.Sprintf("“%s” is damaged: %s", o.text(f.Name, nil), f.wrong))
			e.Kind, e.Why = wire.Foreign, "is damaged: "+f.wrong
		case f.added != "":
			others = append(others, fmt.Sprintf("There is another version of “%s”. A program that synchronises files has added “%s” to its name on the server", f.Name, f.added))
			if !ours[f.Name] {
				lost = append(lost, fmt.Sprintf("“%s” is only there with “%s” at its name on the server, which another program has added", f.Name, f.added))
			}
			e.Kind, e.Why = wire.Foreign, fmt.Sprintf("is another version of a file, to whose name on the server another program has added “%s”", f.added)
		case f.Kind == wire.Foreign:
		case lens.CheckPath(f.Name) != nil:
			useless++
			continue
		case f.Kind == wire.Folder:
			if first := byID[f.id]; first != "" {
				shown.Warnings = append(shown.Warnings, fmt.Sprintf("“%s” and “%s” are the same folder. What somebody deletes in one is gone in the other", first, f.Name))
			}
			byID[f.id] = f.Name
		}
		e.Hash = "" // it is that of what is stored
		if e.Kind == wire.Folder || e.Kind == wire.Link {
			e.Size = nil
		}
		shown.Entries = append(shown.Entries, lens.WithPath(e, join(in.path, e.Name)))
	}
	for _, name := range l.Dead { // links that lead nowhere, and special files: the server knows of them, and this list does not show them
		if ours, err := in.folder.Open(name, nil); err == nil || cryptomator.IsShort(name) {
			lost = append(lost, fmt.Sprintf("“%s” cannot be read: on the server it is a link that leads nowhere, or neither a file nor a folder", cmp.Or(ours.Name, name)))
		} else {
			shown.Dead = append(shown.Dead, name)
		}
	}
	if useless > 0 {
		lost = append(lost, amount(useless, "name", "names")+" in the vault cannot be used in a path")
		shown.Unseen = true
	}
	if err := ctx.Err(); err != nil {
		return wire.Listing{}, context.Cause(ctx)
	}
	shown.Warnings = append(shown.Warnings, atMost(others)...)
	for _, some := range [][]string{lost, broken} {
		if len(some) == 0 {
			continue
		}
		shown.Complete, shown.Dead = false, nil
		if shown.Warnings = append(shown.Warnings, atMost(some)...); shown.Lost == "" {
			shown.Lost = some[0]
		}
	}
	// If nothing opens and all of it looks as if it could, another vault can be in the place of this one.
	if len(ours) == 0 && slices.ContainsFunc(shown.Entries, func(e wire.Entry) bool { return strings.HasSuffix(e.Name, ".c9r") }) {
		if err := o.keys.Is(ctx, o.files()); errors.Is(err, cryptomator.ErrOtherKey) {
			return wire.Listing{}, o.errOther()
		}
	}
	slices.SortStableFunc(shown.Entries, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) })
	return shown, nil
}

func atMost(texts []string) []string {
	if len(texts) <= mostWarnings {
		return texts
	}
	return append(texts[:mostWarnings:mostWarnings], fmt.Sprintf("and %d more like that", len(texts)-mostWarnings))
}

func textOf(err error) string {
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return e.Message
	}
	return err.Error()
}

// Thing is something in a vault, and where it is at the connection below.
type Thing struct {
	wire.Location               // of its content; for a folder, all that is in it. For a link and what is damaged, its entry
	Shown         wire.Location // what the user knows
	o             *opened
	entry         string // from the folder of the vault on
}

// File returns where the content of a file is with this path. It asks for the folders on the way, and not for the file.
func (t *Table) File(ctx context.Context, at wire.Location) (Thing, error) {
	o, in, name, err := t.find(ctx, at, false)
	if err != nil {
		return Thing{}, err
	}
	return o.thing(at, in, name)
}

func (o *opened) thing(at wire.Location, in step, name cryptomator.Name) (Thing, error) {
	entry, err := in.entry(name)
	if err != nil {
		return Thing{}, o.explained(err, at.Path)
	}
	place := entry
	if name.IsShort() {
		place += "/" + cryptomator.ContentFile
	}
	return Thing{Location: o.at(place), Shown: at, o: o, entry: entry}, nil
}

// find returns the folder in which something is, and its name there.
func (t *Table) find(ctx context.Context, at wire.Location, isAnew bool) (*opened, step, cryptomator.Name, error) {
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return nil, step{}, cryptomator.Name{}, err
	}
	above, name := "", at.Path
	if i := strings.LastIndexByte(at.Path, '/'); i >= 0 {
		above, name = at.Path[:i], at.Path[i+1:]
	}
	if name == "" {
		return nil, step{}, cryptomator.Name{}, wire.Errorf(wire.CodeBadRequest, "the path must not contain empty names or end with /").WithField("path")
	}
	way, err := o.walk(ctx, above, isAnew)
	if err != nil {
		return nil, step{}, cryptomator.Name{}, err
	}
	in := way[len(way)-1]
	stored, err := o.nameIn(in, name)
	return o, in, stored, err
}

// Folder returns where the content of a folder is.
func (t *Table) Folder(ctx context.Context, at wire.Location) (Thing, error) {
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return Thing{}, err
	}
	way, err := o.walk(ctx, at.Path, false)
	if err != nil {
		return Thing{}, err
	}
	place, err := way[len(way)-1].folder.Path()
	return Thing{Location: o.at(place), Shown: at, o: o, entry: place}, o.explained(err, at.Path)
}

// Look finds one thing. look is the question for something at the connection below: path_not_found from it has to be certain, as for the caller.
func (t *Table) Look(ctx context.Context, at wire.Location, look func(context.Context, wire.Location) (wire.Entry, error)) (Thing, wire.Entry, error) {
	if at.Path == "" {
		thing, err := t.Folder(ctx, at)
		if err == nil {
			// Its entry is nowhere, so its place says whether the vault is there.
			_, err = look(ctx, thing.Location)
			err = thing.missing(ctx, err)
		}
		return thing, wire.Entry{Kind: wire.Folder}, err
	}
	o, in, name, err := t.find(ctx, at, false)
	if err != nil {
		return Thing{}, wire.Entry{}, err
	}
	thing, err := o.thing(at, in, name)
	if err != nil {
		return thing, wire.Entry{}, err
	}
	thing, e, err := o.lookAt(ctx, at, in, name, thing, look)
	if err == nil || !isMissing(err) || ctx.Err() != nil {
		return thing, e, err
	}
	// The folder around it can have got another name since somebody has asked for it. Only an answer of now says that nothing is there.
	again, inAgain, nameAgain, err2 := t.find(ctx, at, true)
	if err2 != nil {
		return thing, wire.Entry{}, err2
	}
	if inAgain.folder.ID() == in.folder.ID() {
		if err3 := again.isThere(ctx, inAgain); err3 != nil {
			return thing, wire.Entry{}, err3
		}
		return thing, wire.Entry{}, err
	}
	if thing, err = again.thing(at, inAgain, nameAgain); err != nil {
		return thing, wire.Entry{}, err
	}
	return again.lookAt(ctx, at, inAgain, nameAgain, thing, look)
}

// isThere returns an error if the place of a folder is missing. Then nothing in it is found, and that says nothing about the vault.
func (o *opened) isThere(ctx context.Context, s step) error {
	place, err := s.folder.Path()
	if err != nil {
		return o.explained(err, s.path)
	}
	if _, err = o.t.below.Look(ctx, o.at(place)); err == nil || !isMissing(err) {
		return nil // or the next question has the same error
	}
	if lens.IsUnseen(err) {
		return nil // an FTP server says no more about anything
	}
	way, err := o.walk(ctx, s.path, false)
	if err == nil {
		err = o.missingPlace(ctx, way, err)
	}
	return err
}

func (o *opened) lookAt(ctx context.Context, at wire.Location, in step, name cryptomator.Name, thing Thing, look func(context.Context, wire.Location) (wire.Entry, error)) (Thing, wire.Entry, error) {
	path := at.Path
	entryAt := o.at(thing.entry)
	shown := func(e wire.Entry, kind wire.EntryKind) wire.Entry {
		e.Kind, e.Name, e.Hash = kind, lastOf(path), ""
		if kind == wire.File {
			f := found{Entry: e}
			f.sized(o.keys)
			e = f.Entry
		} else {
			e.Size, e.Stamp = nil, ""
		}
		return lens.WithPath(e, path)
	}
	isFound := func(err error) error {
		switch {
		case err == nil:
			return nil
		case isMissing(err):
			return o.notFound(err, path)
		}
		return o.error(err, places{thing.entry: path})
	}
	var e wire.Entry
	var err error
	// What to say if its folder has the content of a file, and a moment ago nobody could look at that.
	var said error = wire.Errorf(wire.CodeChanged, "“%s” is just being changed on the server", path)
	if name.IsShort() {
		// Its content comes first, because most things are files. Where that is not, the list of its folder tells everything.
		if e, err = look(ctx, thing.Location); err == nil && e.Kind == wire.File {
			return thing, shown(e, wire.File), nil
		} else if err != nil && !isMissing(err) {
			if !isAboutThing(err) {
				return thing, wire.Entry{}, isFound(err)
			}
			said = isFound(err)
		}
	}
	if e, err = look(ctx, entryAt); err != nil {
		return thing, wire.Entry{}, isFound(err)
	}
	if !name.IsShort() && e.Kind == wire.File {
		return thing, shown(e, wire.File), nil
	}
	if e.Kind != wire.Folder {
		return thing, wire.Entry{}, o.errDamaged("“%s” is damaged: it is no file and no folder on the server", path)
	}
	c, err := o.ask(ctx, in, name, path, time.Now())
	switch {
	case err == nil:
		folder, err := o.keys.Folder([]byte(c.id))
		if err != nil {
			return thing, wire.Entry{}, o.explained(err, path)
		}
		place, err := folder.Path()
		thing.Location = o.at(place)
		return thing, shown(e, wire.Folder), o.explained(err, path)
	case wire.CodeOf(err) != wire.CodeNotAFolder:
		return thing, wire.Entry{}, err
	}
	if other, is := errors.AsType[noFolder](err); is && other.kind == cryptomator.File {
		return thing, wire.Entry{}, said
	}
	thing.Location = entryAt
	return thing, shown(e, wire.Link), nil
}

func lastOf(path string) string { return path[strings.LastIndexByte(path, '/')+1:] }

// missing says more about an error that means that something is not there, if the reason is the vault.
func (th Thing) missing(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if !isMissing(err) || ctx.Err() != nil {
		return th.Error(err)
	}
	way, walkErr := th.o.walk(ctx, th.Shown.Path, false)
	if walkErr != nil {
		return walkErr
	}
	if known := th.o.missingPlace(ctx, way, err); known != nil {
		return known
	}
	return th.Error(err)
}

// Missing is Error for the answer to a question about a folder: if its place is not there, it says why.
func (th Thing) Missing(ctx context.Context, err error) error { return th.missing(ctx, err) }

// Error returns an error about the thing with the names that the user knows.
func (th Thing) Error(err error) error {
	if err == nil {
		return nil
	}
	if !errors.As(err, new(*wire.Error)) {
		if err = th.o.explained(err, th.Shown.Path); !errors.As(err, new(*wire.Error)) {
			return err
		}
	}
	return th.o.error(err, places{th.entry: th.Shown.Path})
}

// Stored returns the size at the server of a file with so many bytes.
func (th Thing) Stored(plain int64) int64 { return th.o.keys.Stored(plain) }

// Plain is the opposite. The error is remote_error for a size that no file of a vault has.
func (th Thing) Plain(stored int64) (int64, error) {
	plain, err := th.o.keys.Plain(stored)
	return plain, th.o.explained(err, th.Shown.Path)
}

// Head is how many of the first bytes of a file Content needs.
func (th Thing) Head() int64 { return th.o.keys.Head() }

// Seen returns what somebody has seen of the file as the server shows it.
func (th Thing) Seen(e wire.Entry) wire.Entry {
	e.Path, e.Name, e.Hash = th.Path, lastOf(th.Path), ""
	if e.Size != nil {
		e.Size = new(th.Stored(*e.Size))
	}
	return e
}

// Entry is the opposite of Seen, for an answer about the file.
func (th Thing) Entry(e wire.Entry) wire.Entry {
	if e.Kind == "" { // beside an error
		return e
	}
	f := found{Entry: e}
	if e.Kind == wire.File {
		f.sized(th.o.keys)
	}
	f.Name, f.Hash = lastOf(th.Shown.Path), ""
	return lens.WithPath(f.Entry, th.Shown.Path)
}

// Content opens the head of the file, of which begin has the first bytes. stored is its size at the server.
func (th Thing) Content(begin []byte, stored int64) (*cryptomator.Content, error) {
	c, err := th.o.keys.Content(begin, stored)
	return c, th.o.explained(err, th.Shown.Path)
}

// Explained turns an error of a reader from Content into one for people. Every other one stays as it is.
func (th Thing) Explained(err error) error { return th.o.explained(err, th.Shown.Path) }

// placeOfFolder is the place of a folder in a text, with what comes before it on a disk and what is in it.
var placeOfFolder = regexp.MustCompile(`(?:[^"“”\n]*?/)?d/[A-Z2-7]{2}/[A-Z2-7]{30}(?:/[A-Za-z0-9_=-]+\.c9[rs])?(?:/(?:dir|symlink|contents|dirid)\.c9r|/name\.c9s)?`)

// text returns a text with the names that the user knows in place of those at the server.
func (o *opened) text(text string, named places) string {
	keys := make([]string, 0, len(named))
	for place := range named {
		keys = append(keys, place)
	}
	slices.SortFunc(keys, func(a, b string) int { return len(b) - len(a) })
	for _, place := range keys {
		for _, inside := range []string{"/" + cryptomator.DirFile, "/" + cryptomator.ContentFile, "/" + cryptomator.LinkFile, "/" + cryptomator.NameFile, ""} {
			for _, base := range []string{join(o.base.Path, place), place} {
				text = strings.ReplaceAll(text, base+inside, named[place])
				if quoted := inQuotes(base + inside); quoted != base+inside {
					text = strings.ReplaceAll(text, quoted, inQuotes(named[place]))
				}
			}
		}
	}
	return placeOfFolder.ReplaceAllString(text, "a folder of the vault")
}

func inQuotes(path string) string {
	quoted := strconv.Quote(path)
	return quoted[1 : len(quoted)-1]
}
