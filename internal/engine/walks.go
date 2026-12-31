package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/walk"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file joins the walks to the rest of the engine. See docs/design/browser.md, section 3, "Search and size".

var _ walk.Files = walked{}

// walked are the files as a walk sees them. It goes into no place of the engine, into no folder that shows a server, and into nothing
// that only shows what the system does.
type walked struct {
	*through
	connections *connection.Service
	table       *mountTable
}

// mountTable is the table of the mounts as it was a moment ago at most. A walk asks for it at each folder, and the system writes it anew each time.
type mountTable struct {
	mu   sync.Mutex
	all  []mount
	read time.Time
}

func (m *mountTable) get() []mount {
	if m == nil {
		return mounts()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.read.IsZero() || time.Since(m.read) >= time.Second {
		m.all, m.read = mounts(), time.Now()
	}
	return m.all
}

// List implements walk.Files.
func (w walked) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	listing, err := w.list(ctx, at, w.listOwn)
	return listing, w.orFile(ctx, at, err) // a walk that adds up can begin at a file
}

func (w walked) listOwn(ctx context.Context, at wire.Location) (wire.Listing, error) {
	asking, cancel := context.WithTimeout(ctx, 10*w.own.patience) // a disk can have to wake up, and a dead mount never answers
	defer cancel()
	err := w.own.onDisk(asking, at.Connection, []string{at.Path}, func(_ context.Context, now *places, names []string) error {
		if here, _ := follow(names[0], func(fs.FileInfo) {}); isOfSystem(w.table.get(), here) {
			return wire.Errorf(wire.CodeBadRequest, "%q only shows what the system does, and has no files, so nobody searches or counts there", names[0])
		}
		if info, err := os.Stat(names[0]); err == nil && !info.IsDir() && !info.Mode().IsRegular() { // who opens a pipe can wait for ever
			return wire.Errorf(wire.CodeNotAFolder, "this is neither a file nor a folder")
		}
		return now.mayUse(names[0])
	})
	switch {
	case err == nil:
		listing, err := w.own.files.List(ctx, at)
		if errors.Is(err, syscall.ENOTDIR) {
			err = wire.Errorf(wire.CodeNotAFolder, "this is a link to a file")
		}
		return listing, err
	case wire.CodeOf(err) == wire.CodeBadRequest:
		return wire.Listing{}, walk.LeftOut{Err: err}
	}
	return wire.Listing{}, err
}

// chargingStores are the types of object stores. Most of these services take money for each request.
var chargingStores = []string{"azureblob", "b2", "google cloud storage", "oracleobjectstorage", "qingstor", "s3", "swift"}

// IsStore implements walk.Files.
func (w walked) IsStore(at wire.Location) bool {
	all, _ := w.behind(at)
	return slices.ContainsFunc(all, func(c store.Connection) bool { return slices.Contains(chargingStores, c.Type) })
}

// IsSame implements walk.Files.
func (w walked) IsSame(ctx context.Context, above, below wire.Location) (isSame, isKnown bool, err error) {
	from, err := w.find(ctx, above)
	if err != nil {
		return false, false, err
	}
	to, err := w.find(ctx, below)
	if err != nil || from.Parts != nil || to.Parts != nil || from.Connection != to.Connection || !strings.HasPrefix(to.Path+"/", strings.TrimPrefix(from.Path+"/", "/")) {
		return false, false, err
	}
	one, err := w.own.runtime.OnDrive(from.Location)
	if err != nil || one.IsList() {
		return false, false, err
	}
	other, err := w.own.runtime.OnDrive(to.Location)
	if err != nil {
		return false, false, err
	}
	var said struct{ isSame, isKnown bool }
	err = w.own.runtime.UseSoon(ctx, other.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		said.isSame, said.isKnown, err = b.IsSameFolder(ctx, one.Path, other.Path)
		return err
	})
	if err != nil {
		return false, false, w.errorAt(ctx, other.Error(err), to) // the function may still be running
	}
	return said.isSame, said.isKnown, nil
}

// Follow implements walk.Files. The rules are those of a change of a connection, see docs/design/connections.md.
func (w walked) Follow(connection string) (isSame func() (bool, error), err error) {
	at := wire.Location{Connection: connection}
	before, err := w.behind(at)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	return func() (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		now, err := w.behind(at)
		if err != nil || !slices.EqualFunc(before, now, w.connections.IsSamePlace) {
			return false, err
		}
		before = now // it can have what rclone has found out meanwhile
		return true, nil
	}, nil
}

// behind returns the connection of a place and all others that it needs: those that it shows, as an encrypted folder or a union does, and
// the servers on the way. One that nobody can read is missing, and it is only an error for the first.
func (w walked) behind(at wire.Location) (all []store.Connection, err error) {
	const most = 100 // two that lead to each other cannot be opened, but have no end here
	places := []wire.Location{at}
	for i := 0; i < min(len(places), most); i++ {
		c, more, unknown := w.own.runtime.BuiltOn(places[i], i > 0)
		if unknown == nil {
			all = append(all, c)
		} else if i == 0 {
			err = unknown
		}
		if places = append(places, more...); c.Jump() != "" {
			places = append(places, wire.Location{Connection: c.Jump()})
		}
	}
	return all, err
}

// walks are those of the engine for the API.
type walks struct {
	*walk.Service
	core *realCore
}

// Walks returns the walks for the API.
func (c *realCore) Walks() api.Walks { return walks{c.walks, c} }

// Start implements api.Walks. It refuses what a new transfer refuses too, and asks no server. A place in a folder that shows a server
// becomes the one at the server, and the client gets the paths of this computer for it, as from realCore.Files. What nobody can do in such a
// folder is then refused for what was found there too.
func (w walks) Start(ctx context.Context, n wire.NewWalk) (wire.Walk, error) {
	paths := map[string][]string{} // by connection
	for _, at := range n.At {
		if err := checkPath("at", at.Path); err != nil {
			return wire.Walk{}, err
		}
		paths[at.Connection] = append(paths[at.Connection], at.Path)
	}
	ctx, cancel := context.WithTimeout(ctx, w.core.files.own.patience)
	defer cancel()
	n.At = slices.Clone(n.At)
	asked := map[wire.Location]wire.Location{} // what the client has sent, by the place at the server
	for connection, all := range paths {
		known, err := w.core.Get(connection)
		if err == nil {
			err = checkFiles("at", known)
		}
		if err != nil {
			return wire.Walk{}, err
		}
		found, err := w.core.files.findShown(ctx, connection, all...)
		if off, ok := errors.AsType[inVolume](err); ok {
			return wire.Walk{}, off.err.WithField("at")
		}
		// A disk that does not answer now is asked again before each list.
		for i, at := range n.At {
			if one, ok := found[at.Path]; ok && at.Connection == connection {
				if one.at, err = w.core.exact(ctx, one); err != nil {
					return wire.Walk{}, wire.AboutField(err, "at")
				}
				n.At[i], asked[one.at] = one.at, at
			}
		}
	}
	return w.Service.Start(n, func(w *wire.Walk) {
		for i, hit := range w.Hits {
			if at, ok := asAsked(asked, wire.Location{Connection: hit.Connection, Path: hit.Path}); ok {
				w.Hits[i] = wire.Hit{Entry: rcl.WithPath(hit.Entry, at.Path), Connection: at.Connection}
			}
		}
		for i, p := range w.Problems {
			if at, ok := asAsked(asked, p.Location); ok {
				w.Problems[i].Location = at
			}
		}
	})
}

// asAsked returns the path of a client for something at a server that is in one of the places for which it has asked by another path.
func asAsked(asked map[wire.Location]wire.Location, at wire.Location) (wire.Location, bool) {
	for end := len(at.Path); ; end = max(strings.LastIndexByte(at.Path[:end], '/'), 0) {
		if place, ok := asked[wire.Location{Connection: at.Connection, Path: at.Path[:end]}]; ok {
			below := strings.Trim(place.Path+"/"+strings.TrimPrefix(at.Path[end:], "/"), "/")
			return wire.Location{Connection: place.Connection, Path: below}, true
		}
		if end == 0 {
			return at, false
		}
	}
}
