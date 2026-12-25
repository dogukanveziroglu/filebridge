package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// ownFiles keeps the places of the engine out of every transfer: its folders and the key file. Who has
// them can open the store and has all rights at the engine, more than a web session. They would also
// leave the computer when a user copies the whole home folder. And without them the engine would begin
// anew, with an empty store. So nothing that the engine needs to find them can be moved or deleted
// either, and the home folder of the user cannot.
//
// What is not checked here only says whether something exists, or ends what an Upload has begun.
type ownFiles struct {
	files   queue.Files // not embedded, so that a new method does not get past the check unseen
	store   store.Store
	runtime *rcl.Runtime
	places  func() []string
	home    string // the home folder of the user, or empty

	mu    sync.Mutex
	first map[string]fs.FileInfo // what the places were when they were first seen
}

// newOwnFiles also remembers what the places are now. Another program can give one of them another
// name while the engine runs.
func newOwnFiles(files queue.Files, s store.Store, r *rcl.Runtime, places func() []string) *ownFiles {
	o := &ownFiles{files: files, store: s, runtime: r, places: places, first: map[string]fs.FileInfo{}}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		o.home = filepath.Clean(home)
	}
	_, _ = o.look() // whoever needs a place asks again, and gets the error
	return o
}

// List implements queue.Files.
func (o *ownFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if err := o.check(ctx, at); err != nil {
		return wire.Listing{}, err
	}
	return o.files.List(ctx, at)
}

// MakeFolder implements queue.Files.
func (o *ownFiles) MakeFolder(ctx context.Context, at wire.Location) error {
	if err := o.check(ctx, at); err != nil {
		return err
	}
	return o.files.MakeFolder(ctx, at)
}

// Mark implements queue.Files.
func (o *ownFiles) Mark(ctx context.Context, u queue.Upload) error {
	if err := o.check(ctx, u.Target); err != nil {
		return err
	}
	return o.files.Mark(ctx, u)
}

// Upload implements queue.Files.
func (o *ownFiles) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	for _, at := range []wire.Location{u.Source, u.Target} {
		if err := o.check(ctx, at); err != nil {
			return queue.Receipt{}, err
		}
	}
	return o.files.Upload(ctx, u, progress)
}

// Move implements queue.Files. Both places are checked each time and not only when the transfer is
// made: until then, a folder on the way can have become a link that leads to a place of the engine.
func (o *ownFiles) Move(ctx context.Context, m queue.Move) error {
	if m.Ask { // changes nothing
		return o.files.Move(ctx, m)
	}
	err := o.onDisk(ctx, m.Connection, []string{m.From, m.To}, func(now *places, names []string) error {
		if err := now.mayLeave(names[0]); err != nil {
			return err
		}
		return now.mayUse(names[1])
	})
	switch {
	case err == nil:
		return o.files.Move(ctx, m)
	case wire.CodeOf(err) != wire.CodeBadRequest:
		return err
	case m.Again:
		// The last call was allowed, and it can have done its work.
		m.Ask = true
		if last := o.files.Move(ctx, m); !errors.Is(last, queue.ErrNotMoved) {
			return last
		}
	}
	return &queue.Refused{Err: err}
}

// TrashFolder implements queue.Files.
func (o *ownFiles) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	if err := o.check(ctx, folder); err != nil {
		return "", err
	}
	return o.files.TrashFolder(ctx, folder, operation)
}

// Tidy implements queue.Files.
func (o *ownFiles) Tidy(ctx context.Context, at wire.Location) {
	if o.check(ctx, at) == nil {
		o.files.Tidy(ctx, at)
	}
}

// Stat implements queue.Files.
func (o *ownFiles) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return o.files.Stat(ctx, at)
}

// Look implements queue.Files.
func (o *ownFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return o.files.Look(ctx, at)
}

// Folder implements queue.Files.
func (o *ownFiles) Folder(ctx context.Context, at wire.Location) (string, error) {
	return o.files.Folder(ctx, at)
}

// Has implements queue.Files.
func (o *ownFiles) Has(ctx context.Context, at wire.Location) (bool, error) {
	return o.files.Has(ctx, at)
}

// Names implements queue.Files.
func (o *ownFiles) Names(ctx context.Context, connection string) (queue.Names, error) {
	return o.files.Names(ctx, connection)
}

// Commit implements queue.Files.
func (o *ownFiles) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	return o.files.Commit(ctx, u, r)
}

// Discard implements queue.Files.
func (o *ownFiles) Discard(ctx context.Context, u queue.Upload) error {
	return o.files.Discard(ctx, u)
}

// check returns bad_request for a path that leads to a place of the engine. Then the queue skips
// what is there, with this text as the reason.
func (o *ownFiles) check(ctx context.Context, at wire.Location) error {
	return o.onDisk(ctx, at.Connection, []string{at.Path}, func(now *places, names []string) error {
		return now.mayUse(names[0])
	})
}

// refused returns why a transfer can certainly not take one of these paths away or, with into, not use
// it as its target. If nobody can say so yet, it returns nil, because every step asks again. The field
// is that of the request with the paths.
func (o *ownFiles) refused(ctx context.Context, field, connection string, paths []string, into bool) error {
	may := (*places).mayLeave
	if into {
		may = (*places).mayUse
	}
	var reason error
	err := o.onDisk(ctx, connection, paths, func(now *places, names []string) error {
		for _, name := range names {
			if e, ok := errors.AsType[*wire.Error](may(now, name)); ok {
				reason = e.WithField(field)
				break
			}
		}
		return nil
	})
	if err != nil { // the function can still be running, so reason cannot be read
		return nil
	}
	return reason
}

// onDisk calls fn with the full names of paths of a connection and with the places as they are now. It
// does nothing for a connection that does not lead to the local disk.
func (o *ownFiles) onDisk(ctx context.Context, connection string, paths []string, fn func(now *places, names []string) error) error {
	if connection != wire.LocalID {
		// Not with an open backend: to use one without asking its server would look like an answer.
		c, err := o.store.Connection(connection)
		if err != nil {
			return err
		}
		if c.Type != "local" {
			return nil
		}
	}
	return o.runtime.Use(ctx, []string{connection}, func(_ context.Context, b []*rcl.Backend) error {
		names := make([]string, len(paths))
		for i, path := range paths {
			var err error
			if names[i], err = b[0].OnDisk(path); err != nil {
				return err
			}
		}
		now, err := o.look()
		if err != nil {
			return err
		}
		return fn(now, names)
	})
}

// places is what the disk has at one moment.
type places struct {
	own []place
	// needed is everything on the ways to the places and to the home folder, with both.
	needed []step
}

// place is a folder or a file that belongs to the engine.
type place struct {
	path string
	// now is what is there, and first what was there when the engine has seen it for the first time. A
	// place at which there has never been anything does not count.
	now, first fs.FileInfo
	// gone is where the place was, without links, if there is nothing now.
	gone string
}

// step is a folder, a file or a link on the way to something that has to be found again.
type step struct {
	info fs.FileInfo // not embedded: os.SameFile takes no other type for it, and says nothing
	to   string      // for the user
}

func placeAt(path string) (place, error) {
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return place{}, err
	}
	return place{path: path, now: info}, nil // info is nil after an error
}

// is does not go by name: the same folder can have several.
func (p place) is(here fs.FileInfo) bool {
	if p.now != nil && os.SameFile(here, p.now) {
		return true
	}
	// A file system gives the number of a deleted file to the next one.
	return p.first != nil && os.SameFile(here, p.first) &&
		(here.IsDir() || here.Size() == p.first.Size() && here.ModTime().Equal(p.first.ModTime()))
}

// look finds the places. It also remembers those that it sees for the first time, such as a key file
// that appears later.
func (o *ownFiles) look() (*places, error) {
	now := &places{}
	need := func(path, to string) (real string) {
		here, rest := follow(path, func(info fs.FileInfo) { now.needed = append(now.needed, step{info, to}) })
		return filepath.Join(here, rest)
	}
	if o.home != "" {
		need(o.home, "your home folder") // first, because most people know it better than the places
	}
	for _, path := range o.places() {
		if path == "" {
			continue
		}
		p, err := placeAt(path)
		if err != nil {
			return nil, err
		}
		o.mu.Lock()
		if o.first[path] == nil && p.now != nil {
			o.first[path] = p.now
		}
		p.first = o.first[path]
		o.mu.Unlock()
		real := need(path, fmt.Sprintf("%q, which belongs to the engine of filebridge itself", path))
		if p.now == nil && p.first != nil {
			p.gone = real
		}
		now.own = append(now.own, p)
	}
	return now, nil
}

// mayUse refuses a path that leads to a place of the engine or to something in it. It follows links. A
// folder above a place is fine: the home folder is one, and people list it and put things there.
func (p *places) mayUse(name string) error {
	if err := meansWhatItSays(name); err != nil {
		return err
	}
	here, rest := follow(name, func(fs.FileInfo) {})
	own, err := placeAbove(here, p.own)
	if err != nil {
		return err
	}
	// What gets the name of a place that is gone would be the place of the next engine.
	real := filepath.Join(here, rest)
	for _, place := range p.own {
		if place.gone != "" && (isWithin(real, place.gone) || rest != "" && isWithin(place.gone, real)) {
			own = place.path
		}
	}
	if own != "" {
		return wire.Errorf(wire.CodeBadRequest, "%q belongs to the engine of filebridge itself; nothing is copied or moved from there or to there", own)
	}
	return nil
}

// meansWhatItSays refuses a path at which the system finds something else than follow does, or something
// that nobody can go up from. What the places of the engine are called says nothing there. On Linux,
// /proc/<pid>/root leads into the world of another program, in which every folder can have another path.
// macOS knows paths that are no folders, such as /.vol/<disk>/<number>.
func meansWhatItSays(name string) error {
	// What does not exist yet will be in the folder above it.
	found, err := os.Stat(name)
	for above := filepath.Dir(name); err != nil && above != name; above = filepath.Dir(name) {
		name = above
		found, err = os.Stat(name)
	}
	if err != nil {
		return err
	}
	if here, rest := follow(name, func(fs.FileInfo) {}); rest == "" && !strings.HasPrefix(here, "/.vol/") {
		if info, err := os.Stat(here); err == nil && os.SameFile(info, found) {
			return nil
		}
	}
	return wire.Errorf(wire.CodeBadRequest, "%q leads to another place than it says; nothing is copied or moved from there or to there", name)
}

// mayLeave refuses what mayUse refuses, and everything that is needed to find a place of the engine or
// the home folder. A link that is not needed can go, because it is moved as a link.
func (p *places) mayLeave(name string) error {
	if err := p.mayUse(name); err != nil {
		return err
	}
	info, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, step := range p.needed {
		if os.SameFile(info, step.info) {
			return wire.Errorf(wire.CodeBadRequest, "%q cannot be moved or deleted: it is, or leads to, %s", name, step.to)
		}
	}
	return nil
}

// follow goes to a path, through every link on the way, and shows pass everything that it meets: the
// folders and the links, and at the end what has the path. here is how far it gets, without links, and
// rest is what is missing there.
func follow(path string, pass func(fs.FileInfo)) (here, rest string) {
	const mostLinks = 255 // as in the standard library
	begin := func(path string) (root string, names []string) {
		volume := filepath.VolumeName(path)
		return volume + string(filepath.Separator), strings.Split(filepath.ToSlash(path[len(volume):]), "/")
	}
	here, names := begin(path)
	for links := 0; len(names) > 0; names = names[1:] {
		switch names[0] {
		case "", ".":
			continue
		case "..":
			here = filepath.Dir(here)
			continue
		}
		next := filepath.Join(here, names[0])
		info, err := os.Lstat(next)
		if err != nil {
			break
		}
		pass(info)
		if info.Mode()&fs.ModeSymlink == 0 {
			here = next
			continue
		}
		target, err := os.Readlink(next)
		if links++; err != nil || links > mostLinks {
			break
		}
		root, way := begin(target)
		if filepath.IsAbs(target) {
			here = root
		}
		names = append(append([]string{""}, way...), names[1:]...) // the loop takes the first one away
	}
	return here, filepath.Join(names...)
}

// isWithin reports whether a path is a folder or something in it. Both must be without links. It is
// about folders that are gone, so nobody can say whether their disk ignores case.
func isWithin(path, folder string) bool {
	const separator = string(filepath.Separator)
	path, folder = strings.TrimSuffix(path, separator)+separator, strings.TrimSuffix(folder, separator)+separator
	return len(path) >= len(folder) && strings.EqualFold(path[:len(folder)], folder)
}

// placeAbove returns the first of the places that is the file or folder path or a folder above it, or
// "". The path must exist and not contain links.
func placeAbove(path string, places []place) (string, error) {
	for {
		here, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if i := slices.IndexFunc(places, func(p place) bool { return p.is(here) }); i >= 0 {
			return places[i].path, nil
		}
		if path == filepath.Dir(path) {
			return "", nil
		}
		path = filepath.Dir(path)
	}
}
