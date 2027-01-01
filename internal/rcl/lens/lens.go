// Package lens knows where a thing is that somebody sees through a connection which is built on another one, and how its name and its
// bytes are written there. It asks no server: a lens only answers that question, and all work is done with the connection below. See
// docs/design/lenses.md.
package lens

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"golang.org/x/text/unicode/norm"
)

// Most is how many lenses can be one behind the other.
const Most = 10

// LocalLabel is the name of the built-in connection.
const LocalLabel = "This computer"

// Table answers for all connections of a store. It is safe for concurrent use.
type Table struct {
	store store.Store
	learn func(store.Connection)

	// RootOf returns the root of a connection, which the user has typed as it is at the server, as rclone writes it in a path. Without it,
	// that is the same.
	RootOf func(c store.Connection) (string, error)
	// ReadPath returns a path in a connection as rclone writes it where it opens that connection itself: below a union, a chunker or a
	// compress. PlaceOfRead is the opposite. Without them, that is the same.
	ReadPath    func(c store.Connection, path string) string
	PlaceOfRead func(c store.Connection, path string) wire.Location

	// WithoutLinks returns a place on this computer as it is in the built-in connection, without the links on the way to it. Without it, that is
	// the same. It is asked for every folder here on which something is built, each time that a place here is in question, and for many of them
	// at the same time.
	WithoutLinks func(at wire.Location) wire.Location

	// OnDisk returns the full path of one in the built-in connection, on a computer that has a list of drives and no root folder, see
	// rcl.Runtime.OnDrive. It is for what rclone opens by itself. Everywhere else it is nil. The error is bad_request if the path is on no
	// drive, or is the list of them.
	OnDisk func(path string) (full string, err error)

	mu   sync.Mutex
	keys map[string]*Key // of encrypted folders, by the id of the connection
}

// New returns the table for a store. learn tells the redactor about the secrets of a connection, and is called before a key is made of them.
func New(s store.Store, learn func(store.Connection)) *Table {
	return &Table{store: s, learn: learn, keys: make(map[string]*Key)}
}

// IsLens reports whether nothing opens a connection, because its files are somewhere else. One of the same type without BuildsOn is none:
// rclone reads its own option there, as for what is below a union.
func IsLens(c store.Connection) bool { return policy.IsLens(c.Type) && len(c.BuildsOn) > 0 }

// connection returns one from the store. The built-in ones are in no store, and their files are where they say.
func (t *Table) connection(id string) (store.Connection, error) {
	if id == wire.LocalID || id == wire.SpoolID || strings.HasPrefix(id, wire.LocalID+"/") { // the last one is a drive, see rcl.Runtime.OnDrive
		return store.Connection{ID: id, Label: LocalLabel, Type: "local"}, nil
	}
	return t.store.Connection(id)
}

// Below follows a place through all lenses to the connection whose server has it. It does not matter whether something is there. ctx is for
// lenses that have to ask a server on the way; the four that there are never do. kind says which form of the name is meant: a file or a
// folder. For everything else, use Forms.
//
// For a connection that is no lens, the place is the one that was asked for, also if nothing can have that path. The errors are not_found
// if a connection is gone, path_not_found for a name in a combine that is none of its parts, bad_request for a path that CheckPath
// refuses, and those of the store.
func (t *Table) Below(ctx context.Context, at wire.Location, kind wire.EntryKind) (Place, error) {
	way, err := t.follow(ctx, at, kind)
	return way.end, err
}

// Forms returns the places that something of a kind which nobody knows, or a link, can have: one, or that of a file and that of a folder.
func (t *Table) Forms(ctx context.Context, at wire.Location) ([]Place, error) {
	file, err := t.Below(ctx, at, wire.File)
	if err != nil && !errors.Is(err, errNoForm) {
		return nil, err
	}
	folder, folderErr := t.Below(ctx, at, wire.Folder)
	switch {
	case folderErr != nil:
		return nil, folderErr
	case err != nil:
		return []Place{folder}, nil
	case folder.Location == file.Location:
		return []Place{file}, nil
	}
	return []Place{file, folder}, nil
}

// way is how one gets from a place to the server that has it.
type way struct {
	steps []step // the first one is the place itself
	end   Place
}

// step is a place in one of the connections on the way.
type step struct {
	at       wire.Location
	part     string // for a combine, the name of the part that is the next step
	isSealed bool   // the next step is written with a key
}

func (t *Table) follow(ctx context.Context, at wire.Location, kind wire.EntryKind) (way, error) {
	w := way{end: Place{Location: at, Asked: at}}
	p := &w.end
	for {
		c, err := t.connection(p.Connection)
		if err != nil {
			return way{}, err
		}
		w.steps = append(w.steps, step{at: p.Location})
		here := &w.steps[len(w.steps)-1]
		if !IsLens(c) {
			if c.Type == "local" && p.IsSealed() {
				if root, err := t.rootOf(c); err == nil {
					p.disk = strings.TrimSuffix(root, "/") + "/"
				}
			}
			return w, nil
		}
		if len(w.steps) > Most {
			return way{}, wire.Errorf(wire.CodeOptionInvalid, "“%s” is built on more than %d other connections, one behind the other", c.Label, Most)
		}
		if len(w.steps) == 1 { // the names in it are turned from here on, and .. would lead out of the folder of a reference
			if err := CheckPath(at.Path); err != nil {
				return way{}, err
			}
		}
		to := c.BuildsOn[0]
		switch c.Type {
		case "combine":
			if p.Path == "" {
				p.Location, p.Base, p.Parts = wire.Location{}, "", c.BuildsOn
				return w, nil
			}
			name, rest, isDeeper := strings.Cut(p.Path, "/")
			i := slices.IndexFunc(c.BuildsOn, func(r wire.Reference) bool { return r.Name == name })
			if i < 0 {
				return way{}, wire.Errorf(wire.CodePathNotFound, "%q does not exist", name).WithField("path")
			}
			if isDeeper && rest == "" {
				return way{}, wire.Errorf(wire.CodeBadRequest, "the path must not contain empty names or end with /").WithField("path")
			}
			to, here.part = c.BuildsOn[i], name
			_, below, _ := strings.Cut(p.Base, "/") // as long as nobody has named a folder in it, the part is what this is built on
			p.Path, p.Base = rest, below
			_, p.plainBase, _ = strings.Cut(p.plainBase, "/")
			p.IsPart = p.IsPart || rest == "" && at.Path != ""
		case "crypt":
			k, err := t.KeyOf(c)
			if err != nil {
				return way{}, err
			}
			if err := k.check(p.Path, kind); err != nil {
				return way{}, err
			}
			p.Path, p.Base = k.written(p.Path, kind), k.written(p.Base, wire.Folder)
			p.keys, here.isSealed = append(p.keys, k), true
		}
		if p.Path == "" { // the folder of a reference, as in covers
			kind = wire.Folder
		}
		p.Location, p.Base = wire.Location{Connection: to.Connection, Path: below(to.Path, p.Path)}, below(to.Path, p.Base)
		p.plainBase = below(to.Path, p.plainBase)
	}
}

// below returns a path that begins in a folder. Unlike path.Join it changes nothing in the two: an object store can have a//b.
func below(folder, path string) string {
	switch {
	case folder == "":
		return path
	case path == "":
		return folder
	}
	return folder + "/" + path
}

// isOpen reports whether the store can be read without a question for its key. That question can be a window that asks the user for a
// password, and take seconds, so whoever promises to ask nobody looks here first.
func (t *Table) isOpen() bool { return t.store.State() == store.Ready }

// Depends implements queue.Places.
func (t *Table) Depends(at wire.Location) []string {
	if !t.isOpen() {
		return []string{at.Connection}
	}
	ids, err := t.Passes(context.Background(), at)
	if err != nil {
		return []string{at.Connection}
	}
	return ids
}

// Covers implements queue.Places.
func (t *Table) Covers(at wire.Location, kind wire.EntryKind) []wire.Location {
	if t.isOpen() {
		if all := t.covers(at, kind, 0, false); len(all) > 0 {
			return all
		}
	}
	return []wire.Location{at}
}

// inVault is the name behind which Covers writes the plain paths in a vault of Cryptomator. It is that of a file there.
const inVault = cryptomator.ConfigFile

// covers is Covers. isRead says that rclone has written the path, because it opens the connection itself.
func (t *Table) covers(at wire.Location, kind wire.EntryKind, depth int, isRead bool) (all []wire.Location) {
	c, err := t.connection(at.Connection)
	if err != nil || depth > Most {
		return nil
	}
	if len(c.BuildsOn) == 0 && isRead && t.PlaceOfRead != nil {
		at = t.PlaceOfRead(c, at.Path)
	}
	isRead = isRead || policy.IsReadOnly(c.Type)
	add := func(r wire.Reference, path string, kind wire.EntryKind) {
		if path == "" {
			kind = wire.Folder
		}
		folder := r.Path
		if isRead {
			folder = t.readPath(r)
		}
		for _, one := range t.covers(wire.Location{Connection: r.Connection, Path: below(folder, path)}, kind, depth+1, isRead) {
			if !slices.Contains(all, one) {
				all = append(all, one)
			}
		}
	}
	switch {
	case len(c.BuildsOn) == 0:
		return []wire.Location{at}
	case c.Type == "combine":
		name, rest, _ := strings.Cut(at.Path, "/")
		for _, r := range c.BuildsOn {
			if at.Path == "" || r.Name == name {
				add(r, rest, kind)
			}
		}
	case c.Type == "crypt":
		k, err := t.KeyOf(c)
		if err != nil {
			return nil
		}
		forms := []wire.EntryKind{kind}
		if kind != wire.File && kind != wire.Folder {
			forms = []wire.EntryKind{wire.File, wire.Folder}
		}
		for _, form := range forms {
			if k.check(at.Path, form) == nil {
				add(c.BuildsOn[0], k.written(at.Path, form), form)
			}
		}
	case c.Type == policy.Vault: // only the server knows where it is; nothing can be below a file, so this is no real place, and it is in the folder of the vault
		add(c.BuildsOn[0], below(inVault, names.Unmarked(norm.NFC.String(at.Path))), kind)
	case (c.Type == "chunker" || c.Type == "compress") && kind != wire.Folder: // the parts of a file have other names beside it
		add(c.BuildsOn[0], above(at.Path), wire.Folder)
	default: // alias and hasher, and union, which can have it in each of its folders
		for _, r := range c.BuildsOn {
			add(r, at.Path, kind)
		}
	}
	return all
}

// SeenAt implements queue.Places.
func (t *Table) SeenAt(at wire.Location, kind wire.EntryKind) []wire.Location {
	all := []wire.Location{at}
	if !t.isOpen() {
		return all
	}
	connections, err := t.store.Connections()
	if err != nil {
		return all
	}
	last := t.Covers(at, kind)
	for _, one := range last {
		if t.IsHere(one) {
			last = append(last, t.named(one))
		}
	}
	for range Most + 1 { // from the servers on, one lens after the other
		var next []wire.Location
		for _, one := range last {
			if !slices.Contains(all, one) {
				all = append(all, one)
			}
			for _, c := range connections {
				for _, path := range t.seenIn(c, one, kind) {
					if in := (wire.Location{Connection: c.ID, Path: path}); !slices.Contains(next, in) {
						next = append(next, in)
					}
				}
			}
		}
		last = next
	}
	return all
}

// seenIn returns the paths of a place in a connection that is built on the one of the place: two if its name can be a file or a folder, and none if
// nobody can see it there. For something around the folder on which the connection is built, it is all of that.
func (t *Table) seenIn(c store.Connection, at wire.Location, kind wire.EntryKind) (paths []string) {
	on := c.BuildsOn
	if c.Type == "local" && at.Connection == wire.LocalID { // it begins in some folder of this computer
		on = []wire.Reference{{Connection: wire.LocalID, Path: t.named(wire.Location{Connection: c.ID}).Path}}
	}
	for _, r := range on {
		if r.Connection != at.Connection {
			continue
		}
		here, folder := at, wire.Location{Connection: r.Connection, Path: r.Path}
		if policy.IsReadOnly(c.Type) {
			here.Path, folder.Path = t.readPath(wire.Reference{Connection: at.Connection, Path: at.Path}), t.readPath(r)
		}
		rest := ""
		if isIn(here, folder) {
			rest = after(here.Path, deep(folder.Path))
		} else if !isIn(folder, here) {
			continue
		}
		switch {
		case rest == "":
			paths = append(paths, r.Name)
		case c.Type == "crypt":
			k, err := t.KeyOf(c)
			if err != nil {
				continue
			}
			forms := []wire.EntryKind{kind}
			if kind != wire.File && kind != wire.Folder {
				forms = []wire.EntryKind{wire.File, wire.Folder}
			}
			for _, form := range forms {
				if plain, isOurs := k.openedPath(rest, form); isOurs {
					paths = append(paths, plain)
				}
			}
		case c.Type == policy.Vault:
			if plain, isOurs := strings.CutPrefix(rest, inVault+"/"); isOurs {
				paths = append(paths, plain)
			}
		case (c.Type == "chunker" || c.Type == "compress") && kind != wire.Folder: // a file has other names there, and nobody can write to it here
		default:
			paths = append(paths, below(r.Name, rest))
		}
	}
	return paths
}

// Meet implements queue.Places.
func (t *Table) Meet(thing, folder wire.Location) (one, other wire.Location, ok bool) {
	if !t.isOpen() {
		return thing, folder, thing.Connection == folder.Connection && thing.Path != ""
	}
	ctx := context.Background()
	from, err := t.follow(ctx, thing, wire.Folder)
	to, toErr := t.follow(ctx, folder, wire.Folder)
	if err != nil || toErr != nil {
		return thing, folder, thing.Connection == folder.Connection && thing.Path != ""
	}
	if thing.Path == "" || from.end.IsPart || from.end.Parts != nil || to.end.Parts != nil {
		return thing, folder, false
	}
	i, j := len(from.steps), len(to.steps) // where both ways are the same from then on; two parts of one combine are two ways
	for i > 0 && j > 0 && from.steps[i-1].at.Connection == to.steps[j-1].at.Connection && from.steps[i-1].part == to.steps[j-1].part {
		i, j = i-1, j-1
	}
	isSealed := func(s step) bool { return s.isSealed }
	if i == len(from.steps) || slices.ContainsFunc(from.steps[:i], isSealed) || slices.ContainsFunc(to.steps[:j], isSealed) {
		return thing, folder, false
	}
	return from.steps[i].at, to.steps[j].at, true
}

// Real returns the other paths of some folders that are on this computer, see paths.
func (t *Table) Real(folders ...wire.Location) (real []wire.Location) {
	var all []wire.Location
	for _, at := range folders {
		all = append(all, t.Covers(at, wire.Folder)...)
	}
	paths := t.paths(all)
	for _, at := range all {
		real = append(real, paths[at]...)
	}
	return real
}

// Paths implements queue.Places.
func (t *Table) Paths(things ...wire.Location) map[wire.Location][]wire.Location {
	var folders []wire.Location
	covers := make([][]wire.Location, len(things))
	for i, at := range things {
		covers[i] = t.Covers(at, "")
		for _, at := range covers[i] {
			folders = append(folders, wire.Location{Connection: at.Connection, Path: above(at.Path)})
		}
	}
	around, all := t.paths(folders), map[wire.Location][]wire.Location{}
	for i, thing := range things {
		for _, at := range covers[i] {
			for _, folder := range around[wire.Location{Connection: at.Connection, Path: above(at.Path)}] {
				all[thing] = append(all[thing], wire.Location{Connection: folder.Connection, Path: below(folder.Path, lastOf(at.Path))})
			}
		}
	}
	return all
}

// mostAtOnce is how many questions about links there are at the same time. Each one keeps a thread until the disk has answered.
const mostAtOnce = 100

// paths returns the other paths in the built-in connection for those of some places at the servers that are on this computer: the one without
// links, and for a place in another connection also the one with them. All are asked at the same time, so nobody waits longer for many folders
// of a disk that does not answer than for one.
func (t *Table) paths(places []wire.Location) map[wire.Location][]wire.Location {
	var here []wire.Location
	paths := map[wire.Location][]wire.Location{}
	for _, at := range places {
		if _, isKnown := paths[at]; isKnown {
			continue
		}
		paths[at] = nil
		if t.IsHere(at) {
			here = append(here, at)
		}
	}
	real := slices.Clone(here)
	if t.WithoutLinks != nil {
		var asking sync.WaitGroup
		turn := make(chan struct{}, mostAtOnce)
		for i, at := range here {
			turn <- struct{}{}
			asking.Go(func() {
				real[i] = t.WithoutLinks(at)
				<-turn
			})
		}
		asking.Wait()
	}
	for i, at := range here {
		named := t.named(at)
		if named != at {
			paths[at] = append(paths[at], named)
		}
		if real[i] != at && real[i] != named {
			paths[at] = append(paths[at], real[i])
		}
	}
	return paths
}

// named returns a place on this computer as it is in the built-in connection, with the links on the way to it.
func (t *Table) named(at wire.Location) wire.Location {
	c, err := t.connection(at.Connection)
	if err != nil || at.Connection == wire.LocalID {
		return at
	}
	root, err := t.rootOf(c)
	if err != nil {
		return at
	}
	return wire.Location{Connection: wire.LocalID, Path: below(strings.TrimSuffix(strings.TrimPrefix(root, "/"), "/"), at.Path)}
}

func (t *Table) rootOf(c store.Connection) (string, error) {
	if t.RootOf == nil {
		return c.Root, nil
	}
	return t.RootOf(c)
}

// IsHere reports whether a place is on a disk of this computer. Not only the built-in connection leads there.
func (t *Table) IsHere(at wire.Location) bool {
	if at.Connection == wire.LocalID || !t.isOpen() {
		return at.Connection == wire.LocalID
	}
	c, err := t.store.Connection(at.Connection)
	return err == nil && c.Type == "local"
}

// BuiltOn implements queue.Places.
func (t *Table) BuiltOn(places ...wire.Location) ([]string, error) {
	if t.store.State() == store.Uninitialised {
		return nil, nil
	}
	all, err := t.store.Connections()
	if err != nil {
		return nil, err
	}
	var taken []wire.Location
	for _, at := range places {
		taken = append(taken, t.Covers(at, "")...)
	}
	asksDisk := slices.ContainsFunc(taken, t.IsHere)
	if asksDisk {
		for _, paths := range t.Paths(places...) {
			taken = append(taken, paths...)
		}
	}
	var ids []string
	folders := t.foldersOf(all, asksDisk)
	for i, c := range all {
		if slices.ContainsFunc(folders[i], func(folder wire.Location) bool {
			return slices.ContainsFunc(taken, func(at wire.Location) bool { return isIn(folder, at) })
		}) {
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
}

// Label implements queue.Places.
func (t *Table) Label(connection string) string {
	if connection != wire.LocalID && !t.isOpen() {
		return connection
	}
	if c, err := t.connection(connection); err == nil && c.Label != "" {
		return c.Label
	}
	return connection
}

// foldersOf returns for each of some connections the folders at the servers on which it is built, and with asksDisk also their other paths on this
// computer: a folder in another lens cannot be saved without the links to it, and somebody can move one to another disk and leave a link in its
// place. That is only for a question about a place on this computer. All others must not wait for a disk here that does not answer.
func (t *Table) foldersOf(all []store.Connection, asksDisk bool) [][]wire.Location {
	folders := make([][]wire.Location, len(all))
	for i, c := range all {
		for _, r := range c.BuildsOn {
			folders[i] = append(folders[i], t.Covers(wire.Location{Connection: r.Connection, Path: r.Path}, wire.Folder)...)
		}
	}
	if asksDisk {
		paths := t.paths(slices.Concat(folders...))
		for i, some := range folders {
			for _, at := range some {
				folders[i] = append(folders[i], paths[at]...)
			}
		}
	}
	return folders
}

// isIn reports whether a place can be a folder or something in it. For names that differ only in case it says yes, because nobody has
// asked the server.
func isIn(at, folder wire.Location) bool {
	path, above := names.Key(at.Path, true), names.Key(folder.Path, true)
	return at.Connection == folder.Connection && (above == "" || path == above || strings.HasPrefix(path, above+"/"))
}

// Past returns the encrypted folder in which a place is without leading through it, or "". What goes there is not encrypted with its
// password. Another connection to exactly the same folder with a key of its own counts as the same one: both belong to whoever has made
// them. If the store cannot be read, nobody knows, and that is the error. Of the encrypted folders, only those count that were made after
// since, or in the same moment, because a clock can stand still for some milliseconds. All count if that is the zero time.
//
// A link on this computer can lead into an encrypted folder too. Whoever comes to it through that folder has gone through it all the same.
func (t *Table) Past(at wire.Location, kind wire.EntryKind, since time.Time) (connection string, err error) {
	return t.past(at, kind, since, isEncrypted)
}

// PastVault is Past only for the vaults of Cryptomator. Nothing at all can be changed there, whatever the user says about it. inside are vaults in whose
// folders the place may be.
func (t *Table) PastVault(at wire.Location, inside ...string) (connection string, err error) {
	return t.past(at, "", time.Time{}, func(c store.Connection) bool { return c.Type == policy.Vault }, inside...)
}

func isEncrypted(c store.Connection) bool { return c.Type == "crypt" || c.Type == policy.Vault }

func (t *Table) past(at wire.Location, kind wire.EntryKind, since time.Time, counts func(store.Connection) bool, inside ...string) (connection string, err error) {
	if t.store.State() == store.Uninitialised {
		return "", nil
	}
	all, err := t.store.Connections()
	if err != nil {
		return "", err
	}
	all = slices.DeleteFunc(all, func(c store.Connection) bool { return !counts(c) })
	if len(all) == 0 { // and no disk is asked for its links
		return "", nil
	}
	places, passes := t.Covers(at, kind), append(t.Depends(at), inside...)
	asksDisk := slices.ContainsFunc(places, t.IsHere)
	if asksDisk {
		for _, paths := range t.paths(places) {
			places = append(places, paths...)
		}
	}
	folders := t.foldersOf(all, asksDisk)
	var through []wire.Location // the encrypted folders on the way
	for i, c := range all {
		if slices.Contains(passes, c.ID) {
			through = append(through, folders[i]...)
		}
	}
	for i, c := range all {
		if !since.IsZero() && c.CreatedAt.Before(since) {
			continue
		}
		for _, folder := range folders[i] {
			if !slices.Contains(through, folder) && slices.ContainsFunc(places, func(at wire.Location) bool { return isIn(at, folder) }) {
				return c.ID, nil
			}
		}
	}
	return "", nil
}

// Holds returns the encrypted folders that are in a folder, or exactly there, like Past. Nobody can use one before the store can be read.
func (t *Table) Holds(folder wire.Location, since time.Time) (connections []string, err error) {
	if !t.isOpen() {
		return nil, nil
	}
	all, err := t.store.Connections()
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(c store.Connection) bool {
		return !isEncrypted(c) || !since.IsZero() && c.CreatedAt.Before(since)
	})
	if len(all) == 0 { // and no disk is asked for its links
		return nil, nil
	}
	around := t.Covers(folder, wire.Folder)
	asksDisk := slices.ContainsFunc(around, t.IsHere)
	if asksDisk {
		around = append(around, t.Paths(folder)[folder]...)
	}
	folders := t.foldersOf(all, asksDisk)
	for i, c := range all {
		if slices.ContainsFunc(folders[i], func(folder wire.Location) bool {
			return slices.ContainsFunc(around, func(at wire.Location) bool { return isIn(folder, at) })
		}) {
			connections = append(connections, c.ID)
		}
	}
	return connections, nil
}

// readPath returns the path of a reference as rclone writes it, see ReadPath. The names in an encrypted folder are the same for both.
func (t *Table) readPath(r wire.Reference) string {
	if t.ReadPath == nil || r.Path == "" {
		return r.Path
	}
	at, err := t.Below(context.Background(), wire.Location{Connection: r.Connection, Path: r.Path}, wire.Folder)
	if err != nil || at.IsSealed() || at.Parts != nil {
		return r.Path
	}
	c, err := t.connection(at.Connection)
	if err != nil {
		return r.Path
	}
	return t.ReadPath(c, r.Path)
}

// Written returns the references of a connection as rclone reads them in one of its options. It is for union, chunker and compress, and for
// everything below them, because rclone opens these itself. The root of each connection is in the path: rclone knows it only as an option of
// ours, and would leave it out.
func (t *Table) Written(c store.Connection) (option, value string, err error) {
	var all fs.SpaceSepList
	for _, r := range c.BuildsOn {
		base, err := t.connection(r.Connection)
		if err != nil {
			return "", "", err
		}
		root, err := t.rootOf(base)
		if err != nil {
			return "", "", err
		}
		if root != "" && !strings.HasSuffix(root, "/") && r.Path != "" {
			root += "/"
		}
		remote := root + t.readPath(r)
		if r.Connection != wire.LocalID {
			remote = r.Connection + ":" + remote
		} else if t.OnDisk != nil {
			if remote, err = t.OnDisk(t.readPath(r)); err != nil {
				return "", "", err
			}
		}
		switch c.Type {
		case "union":
			remote += ":ro" // rclone takes away only one of these, so a folder with such a name is still found
		case "combine":
			if strings.Contains(r.Name, "=") {
				return "", "", wire.Errorf(wire.CodeOptionInvalid, "rclone cannot open a combine with a folder that is called %q, because of the =", r.Name)
			}
			remote = r.Name + "=" + remote
		}
		all = append(all, remote)
	}
	switch {
	case len(all) == 0:
		return "", "", wire.Errorf(wire.CodeInternal, "%q is built on no other connection", c.Label)
	case c.Type == "union" || c.Type == "combine":
		return "upstreams", all.String(), nil
	}
	return "remote", all[0], nil
}

// Passes returns the same as Depends, but with an error if the connections cannot be read. So it is for whoever has to know that he has
// missed none, and it may take as long as the store needs to open.
func (t *Table) Passes(ctx context.Context, at wire.Location) ([]string, error) {
	return t.passes(ctx, at, 0)
}

func (t *Table) passes(ctx context.Context, at wire.Location, depth int) ([]string, error) {
	if depth > Most { // vaults that are in each other, as only a damaged store can have them
		return nil, wire.Errorf(wire.CodeOptionInvalid, "more than %d vaults are in each other", Most)
	}
	w, err := t.follow(ctx, at, wire.Folder)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(w.steps))
	for i, s := range w.steps {
		ids[i] = s.at.Connection
	}
	if c, err := t.connection(w.end.Connection); err == nil && w.end.Parts == nil && c.Type == policy.Vault && len(c.BuildsOn) > 0 {
		more, err := t.passes(ctx, wire.Location{Connection: c.BuildsOn[0].Connection, Path: c.BuildsOn[0].Path}, depth+1)
		if err != nil {
			return nil, err
		}
		ids = append(ids, more...)
	}
	return ids, nil
}
