package connection

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the rules for connections that are built on folders of others. A reference never changes. See docs/design/lenses.md,
// "References".

// checkBases makes sure that a connection is built on as many folders as its type needs, and that each of them can be one. The others are
// as for checkWay. What only a server can say, and whether a folder belongs to the engine, is not checked here.
func (s *Service) checkBases(c store.Connection, together ...store.Connection) error {
	refused := func(format string, args ...any) error {
		return wire.Errorf(wire.CodeOptionInvalid, format, args...).WithField("builds_on")
	}
	need := policy.Bases(c.Type)
	switch n := len(c.BuildsOn); {
	case need == nil && n > 0:
		return refused("a connection of the type %s has files of its own, and is built on no other one", c.Type)
	case need == nil:
		return nil
	case n == 0:
		return refused("choose the folder of another connection on which this one is built")
	case n < need.Least:
		return refused("a connection of the type %s is built on %d folders or more, and here is only one", c.Type, need.Least)
	case need.Most > 0 && n > need.Most:
		return refused("a connection of the type %s is built on one folder, and these are %d", c.Type, n)
	}
	seen := map[string]bool{}
	for _, r := range c.BuildsOn {
		if need.Named {
			if err := checkPart(r.Name); err != nil {
				return err
			}
			key := names.Key(r.Name, true)
			if seen[key] {
				return refused("two of the folders have the name %q", r.Name)
			}
			seen[key] = true
		} else if r.Name != "" {
			return refused("only the folders of a combine have names of their own")
		}
		if err := lens.CheckPath(r.Path); err != nil {
			return refused("%q: %w", r.Path, err)
		}
		if r.Path != "" && slices.Contains(strings.Split(r.Path, "/"), "") {
			return refused("the path %q must not contain empty names, or begin or end with /", r.Path)
		}
		if slices.ContainsFunc(strings.Split(r.Path, "/"), names.IsTrash) {
			return refused("%q is in a trash, and what is there can be deleted at any time", r.Path)
		}
		base, err := s.onTheWay(r.Connection, together)
		switch {
		case wire.CodeOf(err) == wire.CodeNotFound:
			return refused("no connection has the id %q, so nothing can be built on it", r.Connection)
		case err != nil:
			return err
		case HasFiles(base.Label, base.Type) != nil:
			return refused("Nothing can be built on “%s”, because it has no files.", base.Label)
		}
		if err := s.checkOnVault(c, r, together); err != nil {
			return err
		}
		if c.Type != encrypted {
			continue
		}
		switch top, err := s.topOf(r, together); {
		case err != nil:
			return err
		case top == "part":
			return refused("Choose one of the folders that “%s” shows side by side, because beside them is no place for files.", base.Label)
		case top != "":
			return refused("Choose a %[1]s or a folder in it: at the top, the names of the %[1]ss would be encrypted.", top)
		}
	}
	if s.roomBelow(c, together, mostFolders, 0) < 0 {
		return refused("more than %d folders of others would be in this connection, if each one counts as often as it can be reached", mostFolders)
	}
	if s.deep(c, together, 0) > lens.Most {
		return refused("more than %d connections would be built on each other, or they lead to each other in a circle", lens.Most)
	}
	return nil
}

// checkOnVault refuses what cannot be built on a folder in a vault of Cryptomator, also if other connections are in between.
func (s *Service) checkOnVault(c store.Connection, r wire.Reference, together []store.Connection) error {
	for range lens.Most + 1 {
		base, err := s.onTheWay(r.Connection, together)
		if err != nil {
			return nil // whoever asks for this one says it
		}
		if !policy.CanBeBelow(base.Type, c.Type) {
			return wire.Errorf(wire.CodeOptionInvalid, "This cannot be built on “%s”, because that is a vault of Cryptomator, and only filebridge itself can read in it.", base.Label).WithField("builds_on")
		}
		if !policy.IsLens(base.Type) || len(base.BuildsOn) == 0 {
			return nil
		}
		next := base.BuildsOn[0]
		if base.Type == "combine" {
			name, _, _ := strings.Cut(r.Path, "/")
			i := slices.IndexFunc(base.BuildsOn, func(r wire.Reference) bool { return r.Name == name })
			if i < 0 {
				i = slices.IndexFunc(base.BuildsOn, func(r wire.Reference) bool { return s.isVault(r.Connection, together) })
			}
			if i >= 0 {
				next = base.BuildsOn[i]
			}
		}
		r = next
	}
	return nil // deep says that there are too many
}

func (s *Service) isVault(id string, together []store.Connection) bool {
	c, err := s.onTheWay(id, together)
	return err == nil && c.Type == policy.Vault
}

// mostFolders is how many folders can be in a connection, through all on which it is built. Whoever wants to know where all of it is goes
// through each of them, and ten connections with fifty folders each, one built on the other, have more than anybody can count.
const mostFolders = 1000

// roomBelow returns how many of so many folders are left when those of a connection are counted, and less than 0 if there are more. It ends
// also in a circle, which deep finds.
func (s *Service) roomBelow(c store.Connection, together []store.Connection, room, above int) int {
	if above > lens.Most {
		return room
	}
	for _, r := range c.BuildsOn {
		if room--; room < 0 {
			break
		}
		if base, err := s.onTheWay(r.Connection, together); err == nil {
			room = s.roomBelow(base, together, room, above+1)
		}
	}
	return room
}

// checkPart refuses what cannot be the name of a folder in a combine.
func checkPart(name string) error {
	why := ""
	switch {
	case name == "":
		why = "each folder needs a name"
	case strings.ContainsAny(name, `/\／`), lens.CheckPath(name) != nil, strings.ContainsFunc(name, unicode.IsControl):
		why = "this cannot be the name of a folder"
	case names.IsTrash(name), names.IsTemporary(name):
		why = "filebridge needs this name for itself"
	default:
		return nil
	}
	return wire.Errorf(wire.CodeOptionInvalid, "%q: %s", name, why).WithField("builds_on")
}

// deep returns how many connections are built on each other, from this one on. It ends also if they lead to each other in a circle.
func (s *Service) deep(c store.Connection, together []store.Connection, above int) (most int) {
	if policy.Bases(c.Type) == nil || above > lens.Most {
		return above
	}
	for _, r := range c.BuildsOn {
		if base, err := s.onTheWay(r.Connection, together); err == nil {
			most = max(most, s.deep(base, together, above+1))
		}
	}
	return most
}

// serversOf returns the connections that have the files in a folder of one, each once: itself, or those below. For a part of a combine, it is
// only that of the part.
func (s *Service) serversOf(c store.Connection, folder string, depth int) (all []store.Connection) {
	if !policy.IsLens(c.Type) && c.Type != policy.Vault || len(c.BuildsOn) == 0 || depth > lens.Most {
		return []store.Connection{c}
	}
	part, isPart := "", c.Type == "combine" && folder != ""
	if isPart {
		part, folder, _ = strings.Cut(folder, "/")
	}
	for _, r := range c.BuildsOn {
		base, err := s.onTheWay(r.Connection, nil)
		if err != nil || isPart && r.Name != part {
			continue
		}
		if c.Type == policy.Vault {
			folder = "" // only the server knows where that is
		}
		for _, server := range s.serversOf(base, strings.Trim(r.Path+"/"+folder, "/"), depth+1) {
			if !slices.ContainsFunc(all, func(c store.Connection) bool { return c.ID == server.ID }) {
				all = append(all, server)
			}
		}
	}
	return all
}

// Below returns where some folders of new connections are, as folders of saved ones. together are the new ones. Whoever knows only the store
// finds no folder that is in one of these. All of a new connection is left out, because it is where its own folders are. It goes no further
// than to the first saved one: an import asks for each entry, and the key of an encrypted folder takes a moment each time.
func (s *Service) Below(folders []wire.Reference, together []store.Connection) (all []wire.Reference) {
	saved, table := s.runtime.Lenses(), lens.New(withNew{s.store, together}, func(store.Connection) {})
	table.RootOf, table.ReadPath, table.PlaceOfRead = saved.RootOf, saved.ReadPath, saved.PlaceOfRead
	isNew := func(id string) bool {
		return slices.ContainsFunc(together, func(c store.Connection) bool { return c.ID == id })
	}
	for _, r := range folders {
		if !isNew(r.Connection) {
			all = append(all, r)
		} else if r.Path != "" {
			for _, at := range table.Covers(wire.Location{Connection: r.Connection, Path: r.Path}, wire.Folder) {
				if !isNew(at.Connection) { // or it is at a new server, where nothing of ours is yet
					all = append(all, wire.Reference{Connection: at.Connection, Path: at.Path})
				}
			}
		}
	}
	return all
}

// withNew is a store that has some new connections already, for whoever asks for one of them by its id. The saved ones are built on nothing
// there.
type withNew struct {
	store.Store
	all []store.Connection
}

func (w withNew) Connection(id string) (store.Connection, error) {
	if i := slices.IndexFunc(w.all, func(c store.Connection) bool { return c.ID == id }); i >= 0 {
		return w.all[i], nil
	}
	c, err := w.Store.Connection(id)
	c.BuildsOn = nil
	return c, err
}

// saveOn saves connections while no transfer can begin to take a folder away on which one of them is built, and none that has not ended does
// so. fills says that nothing may write there either, because the folder has to stay empty.
//
// Nearly everything waits until they are saved. So each question to a disk is asked once before, and whoever asks it again meanwhile does not
// wait for a disk that has not answered.
func (s *Service) saveOn(folders []wire.Reference, fills bool, save func() error) error {
	if len(folders) == 0 {
		return save()
	}
	areFree := s.freeOf(folders, fills)
	if err := areFree(); err != nil {
		return err
	}
	return s.alone(folders[0].Connection, func([]string) error {
		if err := areFree(); err != nil {
			return err
		}
		return save()
	})
}

// freeOf returns a function that says whether a transfer is in the way of a connection on some folders, see saveOn. Only freeOf itself asks
// where the links on this computer lead.
func (s *Service) freeOf(folders []wire.Reference, fills bool) func() error {
	what := "takes “%s” away"
	if fills {
		what = "takes “%s” away, or still writes there"
	}
	places := make([]wire.Location, len(folders))
	for i, r := range folders {
		places[i] = wire.Location{Connection: r.Connection, Path: r.Path}
	}
	places = append(places, s.runtime.Lenses().Real(places...)...) // a transfer can have the path without links
	return func() error {
		transfer, at, err := s.queue.Takes(context.Background(), places, fills)
		if err != nil || transfer == "" {
			return err
		}
		inUse := wire.Errorf(wire.CodeInUse, "a transfer "+what+"; wait for its end or cancel it", s.nameOf(wire.Reference{Connection: at.Connection, Path: at.Path}))
		inUse.Details = &wire.Details{Transfer: transfer}
		return inUse
	}
}
