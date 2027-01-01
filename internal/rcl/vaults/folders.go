package vaults

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file finds out where a folder of a vault is. See docs/design/cryptomator.md, "Where a folder is".

// opened is a vault whose keys are there.
type opened struct {
	t    *Table
	c    store.Connection
	base wire.Location // the folder of the vault
	keys *cryptomator.Vault

	mu    sync.Mutex
	known map[string]*child  // what the entries of folders are, by keyOf
	homes map[string]string  // the entry through which a folder was found, by the id of the folder
	asks  map[string]*asking // the questions that are on their way
	size  int                // about how many bytes known and homes take
	// trashes has the id of the folder from which the things come that are in the folder of an operation in our trash, by the path of that.
	trashes map[string]string
}

// child is an entry in a folder.
type child struct {
	kind  cryptomator.Kind
	id    string     // of a folder
	long  string     // the content of its NameFile, if its name is short
	mtime *time.Time // of the entry in a list, when it was asked
	at    time.Time
}

// mostKnown is how many bytes are remembered in all, which is enough for 100,000 folders. Then it begins anew: whoever has made a vault for that must not
// fill the memory.
const mostKnown = 32 << 20

func sizeOf(key string, c *child) int { return 200 + 2*len(key) + 2*len(c.id) + len(c.long) }

// keyOf names an entry without its plain name.
func (s step) keyOf(stored string) string {
	return keyFrom(cmp.Or(inTrash(s.trash), s.folder.ID()), stored)
}

func keyFrom(id, stored string) string { return id + "\n" + stored }

// inTrash stands for the id of a folder in the key of something in our trash. What was deleted in a folder and what has its name there now have the
// same name at the server too, and must never be taken for each other. No id can have a NUL.
func inTrash(operation string) string {
	if operation == "" {
		return ""
	}
	return "\x00" + operation
}

// step is a folder on the way to a place.
type step struct {
	folder cryptomator.Folder
	key    string // of the entry that leads to it; "" for the root
	path   string // as the user knows it
	// trash is set for the folder of an operation in our trash, and then where that is. What is in it has the names of folder, from which it comes.
	trash string
}

// place is where the entries of the folder are at the server, from the folder of the vault on.
func (s step) place() (string, error) {
	if s.trash != "" {
		return s.trash, nil
	}
	return s.folder.Path()
}

// entry is where the entry with a name is at the server, from the folder of the vault on.
func (s step) entry(name cryptomator.Name) (string, error) {
	place, err := s.place()
	return place + "/" + name.Stored, err
}

func (o *opened) at(path string) wire.Location {
	return wire.Location{Connection: o.base.Connection, Path: join(o.base.Path, path)}
}

// nameIn returns how a name is written in a folder.
func (o *opened) nameIn(in step, name string) (cryptomator.Name, error) {
	stored, err := sealed(in, name)
	if errors.Is(err, cryptomator.ErrName) {
		return stored, wire.Errorf(wire.CodePathNotFound, "%q does not exist: a vault cannot have such a name", join(in.path, name))
	}
	return stored, o.explained(err, in.path)
}

// sealed is the name of an entry. That of a copy that is not complete stays readable, so that everybody knows it again, and so does that of the small file
// by which a transfer finds its folder.
func sealed(in step, name string) (cryptomator.Name, error) {
	if names.IsTemporary(name) {
		return cryptomator.Name{Stored: name}, nil
	}
	return in.folder.Name(name)
}

// walk returns the folders on the way to one, from the root on, and that one at the end. As far as somebody has been there before, all of them are
// asked at the same time, so that costs one round trip and not one for each. Answers that are older than fresh count as none.
func (o *opened) walk(ctx context.Context, path string, fresh time.Duration) ([]step, error) {
	first, names, err := o.begins(ctx, path)
	if err != nil {
		return nil, err
	}
	since := time.Now().Add(-fresh) // on a slow line, an answer can get older than that while the next ones come
	isGood := func(c *child) bool { return !c.at.Before(since) }
	const mostTurns = 3 // for each folder. Somebody can give one another name between two of them, and nobody does that for ever
	for turn := 0; turn <= mostTurns*(len(names)+1); turn++ {
		way := []step{first}
		var asked []func(context.Context) error
		var entries []entry
		var quick []*child
		for _, name := range names {
			in := way[len(way)-1]
			if name == "" {
				return nil, wire.Errorf(wire.CodeBadRequest, "the path must not contain empty names or end with /").WithField("path")
			}
			stored, err := o.nameIn(in, name)
			if err != nil {
				return nil, err
			}
			key, next := in.keyOf(stored.Stored), join(in.path, name)
			was := o.childAt(key)
			if was == nil || was.kind != cryptomator.Directory || !isGood(was) {
				i := len(entries)
				entries = append(entries, entry{in, stored})
				asked = append(asked, func(ctx context.Context) error {
					if quick != nil && quick[i] != nil {
						return nil
					}
					_, err := o.ask(ctx, in, stored, next, since)
					return err
				})
			}
			if was == nil || was.kind != cryptomator.Directory {
				break
			}
			folder, err := o.keys.Folder([]byte(was.id))
			if err != nil {
				return nil, o.explained(err, next)
			}
			way = append(way, step{folder: folder, key: key, path: next})
		}
		if len(asked) == 0 {
			return way, o.isStraight(ctx, way)
		}
		// The first one with an error decides. If one before it is another folder by now, nothing behind it counts, and the next turn asks there.
		before := o.idsOf(way)
		if len(entries) > 1 {
			var err error
			if quick, err = o.askQuickly(ctx, entries); err != nil {
				return nil, o.error(err, nil)
			}
		}
		errs := inParallel(ctx, o.t.below.AtOnce(o.base), asked)
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if after := o.idsOf(way); after != before {
			continue
		}
		for _, err := range errs {
			if err != nil {
				return nil, err
			}
		}
	}
	return nil, wire.Errorf(wire.CodeRemoteError, "somebody else gives folders on the way to “%s” other names all the time; try again later", path)
}

// idsOf says to which folders the entries on a way lead now. An entry that is gone counts as no change: its question has an error then.
func (o *opened) idsOf(way []step) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var all strings.Builder
	for _, s := range way[1:] {
		if c := o.known[s.key]; c != nil {
			all.WriteString(c.id)
		} else {
			all.WriteString(s.folder.ID())
		}
		all.WriteByte('\n')
	}
	return all.String()
}

func (o *opened) childAt(key string) *child {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.known[key]
}

func (o *opened) remember(key string, c *child) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if was := o.known[key]; was != nil {
		o.size -= sizeOf(key, was)
	}
	if o.size += sizeOf(key, c); o.size > mostKnown {
		clear(o.known)
		clear(o.homes)
		o.size = sizeOf(key, c)
	}
	if o.known[key] = c; c.kind == cryptomator.Directory && o.homes[c.id] == "" {
		o.homes[c.id] = key
	}
}

// forget takes an entry away that is not there any more, or that is something else.
func (o *opened) forget(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c := o.known[key]; c != nil {
		o.size -= sizeOf(key, c)
		if o.homes[c.id] == key {
			delete(o.homes, c.id)
		}
	}
	delete(o.known, key)
}

// asking is a question that is on its way. Whoever wants to know the same waits for it.
type asking struct {
	done  chan struct{}
	child *child
	err   error
}

// ask reads the DirFile of an entry, with one question if all is well. path is what the user calls it. An answer to a question since then is as good:
// somebody else can have got it since the caller has looked for one.
func (o *opened) ask(ctx context.Context, in step, name cryptomator.Name, path string, since time.Time) (*child, error) {
	key := in.keyOf(name.Stored)
	for {
		o.mu.Lock()
		if c := o.known[key]; c != nil && c.kind == cryptomator.Directory && !c.at.Before(since) {
			o.mu.Unlock()
			return c, nil
		}
		now := o.asks[key]
		isFirst := now == nil
		if isFirst {
			now = &asking{done: make(chan struct{})}
			o.asks[key] = now
		}
		o.mu.Unlock()
		if isFirst {
			now.child, now.err = o.askOnce(ctx, in, name, path)
			o.mu.Lock()
			delete(o.asks, key)
			o.mu.Unlock()
			close(now.done)
			return now.child, now.err
		}
		select {
		case <-now.done:
			if now.err == nil || ctx.Err() == nil && !isCancelled(now.err) {
				return now.child, now.err
			}
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
	}
}

func isCancelled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (o *opened) askOnce(ctx context.Context, in step, name cryptomator.Name, path string) (*child, error) {
	entry, err := in.entry(name)
	if err != nil {
		return nil, o.explained(err, path)
	}
	key := in.keyOf(name.Stored)
	asked := time.Now()
	read := func() (*child, error) {
		id, err := o.files().Read(ctx, entry+"/"+cryptomator.DirFile, cryptomator.MostSmall)
		if err != nil {
			return nil, err
		}
		folder, err := o.keys.Folder(id)
		if err != nil {
			o.forget(key)
			return nil, hasNoID{o.explained(err, path)}
		}
		return o.isFolder(key, folder.ID(), name.Long, asked), nil
	}
	is, err := read()
	if err == nil {
		return is, nil
	} else if none, is := errors.AsType[hasNoID](err); is {
		return nil, none.error
	}
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if isOfServer(err) || !isMissing(err) && !isAboutThing(err) {
		return nil, o.error(err, places{entry: path})
	}
	o.forget(key)
	// It is no folder. A server says that in many ways, and only the entry itself tells why.
	kind, lookErr := o.kindOf(ctx, entry, name)
	if lookErr == nil && kind == cryptomator.Directory { // somebody has made the folder or brought it here between the two questions
		if is, err := read(); err == nil {
			return is, nil
		}
	}
	switch {
	case lookErr != nil && isMissing(lookErr):
		return nil, o.notFound(lookErr, path)
	case lookErr != nil:
		return nil, o.error(lookErr, places{entry: path})
	case kind == cryptomator.File:
		return nil, noFolder{wire.Errorf(wire.CodeNotAFolder, "%q is a file", path), kind}
	case kind == cryptomator.Link:
		return nil, noFolder{wire.Errorf(wire.CodeNotAFolder, "%q is a link in the vault, and filebridge does not follow it", path), kind}
	}
	return nil, noFolder{o.errDamaged("“%s” is damaged: its folder is missing on the server", path), 0}
}

// hasNoID is for a DirFile that leads nowhere.
type hasNoID struct{ error }

// isFolder notes to which folder an entry leads.
func (o *opened) isFolder(key, id, long string, asked time.Time) *child {
	c := &child{kind: cryptomator.Directory, id: id, long: long, at: asked}
	if was := o.childAt(key); was != nil && was.id != c.id {
		o.forget(key)
	} else if was != nil {
		c.mtime = was.mtime
	}
	o.remember(key, c)
	return c
}

// entry is one about which somebody wants to know something.
type entry struct {
	in   step
	name cryptomator.Name
}

// askQuickly reads the DirFiles of some entries together, if the server is far away. What it returns nil for has to be asked alone: that can be a link,
// or damaged. The error is one of the connection.
func (o *opened) askQuickly(ctx context.Context, entries []entry) ([]*child, error) {
	all, paths := make([]*child, len(entries)), make([]string, len(entries))
	for i, e := range entries {
		entry, err := e.in.entry(e.name)
		if err != nil {
			return nil, o.explained(err, e.in.path)
		}
		paths[i] = o.at(entry + "/" + cryptomator.DirFile).Path
	}
	asked := time.Now()
	contents, err := o.t.below.Small(ctx, o.base.Connection, paths, mostQuick)
	switch {
	case ctx.Err() != nil:
		return nil, context.Cause(ctx)
	case err != nil && isOfServer(err):
		return nil, err
	case err != nil: // whoever asks for each alone hears what is wrong
		return all, nil
	}
	for i, content := range contents {
		if folder, err := o.keys.Folder(content); err == nil {
			all[i] = o.isFolder(entries[i].in.keyOf(entries[i].name.Stored), folder.ID(), entries[i].name.Long, asked)
		}
	}
	return all, nil
}

// mostQuick is how long an id can be that is read together with others. They have 36 bytes.
const mostQuick = 1000

// noFolder is the error for an entry that is there and leads to no folder.
type noFolder struct {
	error
	kind cryptomator.Kind // 0: it is damaged
}

func (n noFolder) Unwrap() error { return n.error }

// isAboutThing reports whether an error is about one file, and not about its server. The question for something in a file ends with one of these.
func isAboutThing(err error) bool {
	switch wire.CodeOf(err) {
	case wire.CodeNotAFolder, wire.CodeRemoteError, wire.CodeChanged, wire.CodeInternal, wire.CodeBadRequest:
		return true
	}
	return false
}

// kindOf says what an entry is, by the names of what is in it. The kind is 0 for something damaged.
func (o *opened) kindOf(ctx context.Context, entry string, name cryptomator.Name) (cryptomator.Kind, error) {
	if !name.IsShort() {
		e, err := o.t.below.Look(ctx, o.at(entry))
		if err != nil || e.Kind == wire.File {
			return cryptomator.File, err
		}
	}
	l, err := o.t.below.List(ctx, o.at(entry))
	if err != nil {
		return 0, err
	}
	kind, _ := cryptomator.KindOf(namesOf(l))
	return kind, nil
}

func namesOf(l wire.Listing) []string {
	all := make([]string, len(l.Entries))
	for i, e := range l.Entries {
		all[i] = e.Name
	}
	return all
}

// notFound says that something does not exist, by the name that the user knows. An FTP server only does not show it.
func (o *opened) notFound(err error, path string) error {
	if wire.CodeOf(err) != wire.CodePathNotFound {
		return wire.Errorf(wire.CodeOf(err), "the server does not show %q%w", path, hidden{err})
	}
	return wire.Errorf(wire.CodePathNotFound, "%q does not exist%w", path, hidden{err})
}

func (o *opened) errDamaged(format string, path string) error {
	return wire.Errorf(wire.CodeRemoteError, format+"%w", path, hidden{lens.ErrDamaged})
}

// isStraight refuses a way that somebody has built to keep this program going for ever: one on which a folder comes back, and one with two folders
// that are also somewhere else. An entry is not signed, so whoever can write at the server can let it lead to any folder of the vault. With ten
// folders of ten entries each, all of which lead to the next one, there would be 10,000,000,000 paths. One folder with two names can come from an app
// that has remembered an old id, so that is allowed.
func (o *opened) isStraight(ctx context.Context, way []step) error {
	seen := map[string]bool{}
	for _, s := range way {
		if seen[s.folder.ID()] {
			return wire.Errorf(wire.CodeRemoteError, "“%s” leads back to a folder around it. Only something damaged on the server can do that, so filebridge does not go there", s.path)
		}
		seen[s.folder.ID()] = true
	}
	doubles := 0
	for i, s := range way[1:] {
		isElsewhere, err := o.isElsewhere(ctx, s, way[i].folder)
		if err != nil {
			return err
		}
		if isElsewhere {
			doubles++
		}
	}
	if doubles > 1 {
		return wire.Errorf(wire.CodeRemoteError, "“%s” is also at another place in this vault, and so is a folder around it. Only something damaged on the server can do that, so filebridge does not go there", way[len(way)-1].path)
	}
	return nil
}

// isElsewhere reports whether another entry leads to a folder too, and was found first. Somebody can have given it another name since then, so if
// that is long ago, it is asked once more.
func (o *opened) isElsewhere(ctx context.Context, s step, in cryptomator.Folder) (bool, error) {
	o.mu.Lock()
	home := o.homes[s.folder.ID()]
	was := o.known[home]
	o.mu.Unlock()
	if home == s.key || home == "" {
		return false, nil
	}
	if was == nil || time.Since(was.at) >= Fresh {
		id, stored, _ := strings.Cut(home, "\n")
		from := step{folder: o.keys.Root()}
		if operation, isTrash := strings.CutPrefix(id, inTrash("-")[:1]); isTrash {
			from.trash = operation
		} else if id != "" {
			var err error
			if from.folder, err = o.keys.Folder([]byte(id)); err != nil {
				return false, o.explained(err, s.path)
			}
		}
		place, err := from.place()
		if err != nil {
			return false, o.explained(err, s.path)
		}
		asked := time.Now()
		now, err := o.files().Read(ctx, place+"/"+stored+"/"+cryptomator.DirFile, cryptomator.MostSmall)
		switch {
		case err != nil && (ctx.Err() != nil || isOfServer(err)):
			return false, o.error(err, places{place + "/" + stored: s.path})
		case err == nil && string(now) == s.folder.ID():
			o.mu.Lock()
			if c := o.known[home]; c != nil {
				c = new(*c)
				c.at = asked
				o.known[home] = c
			}
			o.mu.Unlock()
			return true, nil
		}
		o.forget(home)
		o.mu.Lock()
		o.homes[s.folder.ID()] = s.key
		o.mu.Unlock()
		return false, nil
	}
	return was.id == s.folder.ID(), nil
}

// missingPlace says why the place of a folder is not there, although an entry leads to it. nil: the way is another one by now, and the caller asks
// there.
func (o *opened) missingPlace(ctx context.Context, way []step, said error) error {
	last := way[len(way)-1]
	if last.trash != "" { // no entry leads there
		return o.notFound(said, last.path)
	}
	switch err := o.keys.Is(ctx, o.files()); {
	case errors.Is(err, cryptomator.ErrOtherKey):
		return o.errOther()
	case errors.Is(err, cryptomator.ErrNoVault):
		return o.errGone()
	case err != nil && ctx.Err() != nil:
		return context.Cause(ctx)
	case err != nil:
		return o.about(explain(err, o.saved().Label))
	}
	now, err := o.walk(ctx, last.path, 0)
	if err != nil {
		return err
	}
	if now[len(now)-1].folder.ID() != last.folder.ID() {
		return nil
	}
	if last.path == "" {
		return wire.Errorf(wire.CodeRemoteError, "The vault of “%s” is damaged: its first folder is missing on the server%w", o.saved().Label, hidden{errors.Join(lens.ErrDamaged, said)})
	}
	return o.errDamaged("“%s” is damaged: what was in this folder is missing on the server", last.path)
}

// explained turns an error of the package cryptomator into one for people.
func (o *opened) explained(err error, path string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, cryptomator.ErrLocked):
		return errLocked(o.saved())
	case errors.Is(err, cryptomator.ErrDamaged), errors.Is(err, cryptomator.ErrSize):
		return wire.Errorf(wire.CodeRemoteError, "“%s” is damaged, or was changed on the server: %s%w", path, err.Error(), hidden{errors.Join(lens.ErrDamaged, err)})
	}
	return err
}

// places are the names that the user knows for some at the server, from the folder of the vault on.
type places map[string]string

// error returns an error of the connection below with the names that the user knows, and says which connection it is about.
func (o *opened) error(err error, named places) error {
	if err == nil {
		return nil
	}
	err = lens.WithText(err, func(text string) string { return o.text(text, named) })
	return o.about(err)
}

// inParallel makes some calls, not more than so many at the same time, and returns their errors in the same order.
func inParallel(ctx context.Context, most int, calls []func(context.Context) error) []error {
	errs := make([]error, len(calls))
	if len(calls) == 1 {
		errs[0] = calls[0](ctx)
		return errs
	}
	var working sync.WaitGroup
	next := make(chan int)
	for range min(max(most, 1), len(calls)) {
		working.Go(func() {
			for i := range next {
				if errs[i] = context.Cause(ctx); errs[i] == nil {
					errs[i] = calls[i](ctx)
				}
			}
		})
	}
	for i := range calls {
		next <- i
	}
	close(next)
	working.Wait()
	return errs
}

func amount(count int, one, many string) string {
	if count == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", count, many)
}
