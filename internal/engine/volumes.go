package engine

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file joins the volumes to the rest of the engine. See docs/design/volumes.md, section 6.

var (
	_ api.Volumes  = volumes{}
	_ volume.Files = (*ownFiles)(nil)
)

// openVolumes opens them. unsent is the spool, with what programs have written and the server does not have yet.
func (c *realCore) openVolumes(logger *slog.Logger, mounts string, unsent spool.Spool) (*volume.Service, error) {
	return volume.Open(context.Background(), volume.Config{
		DB:     c.db,
		Files:  c.files,
		Gates:  c.queue,
		Front:  c.front,
		Logger: logger,
		Folder: volumesFolder(),
		Mounts: mounts,
		Left:   c.left,
		Shown:  nameShown,
		Listed: rcl.NameFromDisk,
		Label: func(id string) (string, error) {
			connection, err := c.Get(id)
			return connection.Label, err
		},
		MayUse:  c.files.own.mayShow,
		Shows:   c.shows,
		Locked:  c.locked,
		Paused:  c.queue.WhyAllWaits,
		Writing: &volume.Writing{Spool: unsent, Steps: steps{c.queue.Steps(), c}, MayWrite: c.files.MayWrite, KnowsModes: c.files.KnowsModes, IsKept: isKept},
	})
}

// steps are those of the queue. While one takes a folder away, no connection is built on it, as for a transfer.
type steps struct {
	volume.Steps
	core *realCore
}

// Trash implements volume.Steps.
func (s steps) Trash(ctx context.Context, volume string, what changes.Thing) error {
	defer s.holds(what)()
	return s.Steps.Trash(ctx, volume, what)
}

// Move implements volume.Steps.
func (s steps) Move(ctx context.Context, id string, what changes.Thing, to wire.Location) error {
	// Two parts of a combine can be at two servers, or be written with two keys. For a program these are two disks.
	one, err := s.core.files.Below(ctx, what.At, wire.Folder)
	other, otherErr := s.core.files.Below(ctx, to, wire.Folder)
	if err == nil && otherErr == nil && !isFixed(one) && !isFixed(other) && !one.IsWith(other) {
		return volume.ErrElsewhere
	}
	defer s.holds(what)()
	return s.Steps.Move(ctx, id, what, to)
}

// holds keeps using until leave is called, for at most the 30 seconds of a step. Nothing is ever built on a file, and whoever deletes many
// of them would keep everybody else waiting.
func (s steps) holds(what changes.Thing) (leave func()) {
	if what.Seen == nil || what.Seen.Kind == wire.File {
		return func() {}
	}
	s.core.using.RLock()
	return s.core.using.RUnlock
}

// locked implements volume.Config.Locked.
func (c *realCore) locked() error {
	switch c.files.own.store.State() {
	case store.Ready:
		return nil
	case store.Uninitialised:
		return wire.Errorf(wire.CodeStoreUninitialised, "there is no store with the connections yet")
	case store.Locked:
		return wire.Errorf(wire.CodeStoreLocked, "the store with the connections is locked")
	case store.WrongKey:
		return wire.Errorf(wire.CodeStoreWrongKey, "the key does not fit the store with the connections")
	default:
		return wire.Errorf(wire.CodeStoreDamaged, "the store with the connections cannot be used")
	}
}

// volumesFolder is where a volume is if nobody names another place, or "" if this user has no home folder.
func volumesFolder() string {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, "filebridge")
}

// shows implements volume.Config.Shows.
func (c *realCore) shows(at wire.Location) (onDisk []string, err error) {
	if err := checkFolder("path", at.Path); err != nil {
		return nil, err
	}
	if at.Connection != wire.LocalID && c.files.own.store.State() != store.Ready {
		return nil, nil // to ask once more could be one more question for the user. Whoever looks into the folder hears of it.
	}
	connection, err := c.Get(at.Connection)
	if err != nil {
		return nil, err
	}
	if connection.Type == "local" {
		return nil, wire.Errorf(wire.CodeBadRequest, "These files are on this computer already.").WithField("connection")
	}
	for _, place := range c.files.Covers(at, wire.Folder) {
		if !c.files.own.IsLocal(place) {
			continue
		}
		err := c.files.own.named(context.Background(), place.Connection, []string{place.Path}, func(_ context.Context, names []string) error {
			onDisk = append(onDisk, names[0])
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return onDisk, checkFiles("connection", connection)
}

// volumes are those of the engine for the API.
type volumes struct {
	*volume.Service
	core *realCore
}

// Volumes returns the volumes for the API.
func (c *realCore) Volumes() api.Volumes { return volumes{c.volumes, c} }

// Create implements api.Volumes. No connection is deleted while a volume begins to use it.
func (v volumes) Create(ctx context.Context, n wire.NewVolume) (wire.Volume, error) {
	v.core.using.RLock()
	defer v.core.using.RUnlock()
	if _, err := v.core.Get(n.Connection); err != nil {
		return wire.Volume{}, err
	}
	return v.Service.Create(ctx, n)
}

// Mount implements api.Volumes, like Create.
func (v volumes) Mount(ctx context.Context, id string) (wire.Volume, error) {
	v.core.using.RLock()
	defer v.core.using.RUnlock()
	one, err := v.Service.Mount(ctx, id)
	if err == nil {
		v.core.uses.now(one.Connection)
	}
	return one, err
}

// VolumeSupport says whether this computer can show volumes, and where they would be.
func (c *realCore) VolumeSupport() wire.VolumeSupport {
	support := wire.VolumeSupport{Folder: volumesFolder()}
	if c.volumes != nil {
		if support.Drives = c.volumes.FreeDrives(); support.Drives != nil {
			support.Folder = ""
		}
	}
	if err := c.front.Problem(); err != nil {
		support.Problem = refusal(err)
	}
	if limited, ok := c.front.(volume.Limited); ok {
		support.ClosesFiles, support.MakesFolders = limited.ClosesFiles(), limited.MakesFolders()
		if err := limited.MayWrite(); err != nil {
			support.OnlyRead = refusal(err).Message
		}
	}
	return support
}

// shown are the volumes of this engine. Nobody here may ask the system about something in one that is mounted: the engine would wait for
// itself, and if it ended in that moment, nothing could end it. Before they are opened, there are none.
type shown struct {
	mu      sync.RWMutex // held while they are opened, because the first ones are mounted at once
	volumes *volume.Service
}

func (s *shown) open(how func() (*volume.Service, error)) (all *volume.Service, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.volumes, err = how()
	return s.volumes, err
}

func (s *shown) all() *volume.Service {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.volumes
}

// behind is volume.Service.Behind.
func (s *shown) behind() func(path string) (v wire.Volume, at wire.Location, ok bool) {
	if all := s.all(); all != nil {
		return all.Behind()
	}
	return nil
}

// mayEnter returns a function for questions of one moment. It refuses a path of this computer that leads into a volume, with inVolume.
func (s *shown) mayEnter() func(path string) error {
	behind := s.behind()
	return func(path string) error {
		if behind == nil {
			return nil
		}
		if v, _, ok := behind(path); ok {
			return errInVolume(v)
		}
		return nil
	}
}

// holds is volume.Service.Holds.
func (s *shown) holds(folder string) (v wire.Volume, ok bool) {
	if all := s.all(); all != nil {
		return all.Holds(folder)
	}
	return wire.Volume{}, false
}

// has returns inVolume if one of these full names is in a volume.
func (s *shown) has(names []string) error {
	mayEnter := s.mayEnter()
	for _, name := range names {
		if err := mayEnter(name); err != nil {
			return err
		}
	}
	return nil
}

// mayOpen refuses a path of this computer that a connection would open, see rcl.Config.
func (s *shown) mayOpen(path string) error {
	behind := s.behind()
	if behind == nil {
		return nil
	}
	if names.HasDrives { // each of them has a folder of its own from which a path such as S:docs goes on
		if full, err := filepath.Abs(path); err == nil {
			path = full
		}
	} else if !filepath.IsAbs(path) { // rclone takes it from the folder of the engine
		if here, err := os.Getwd(); err == nil {
			path = here + string(filepath.Separator) + path // as it stands: after a link, ".." leads somewhere else than it seems
		}
	}
	if v, _, ok := behind(path); ok {
		return wire.Errorf(wire.CodeBadRequest, "%s is in the %s that shows “%s”. A connection cannot use something there, because filebridge would wait for itself. Choose something on this computer.", path, thingAt(v), v.Name)
	}
	return nil
}

// inVolume is the error of ownFiles for a path in a volume. Unlike the places of the engine, not even a look is allowed there.
type inVolume struct{ err *wire.Error }

func (e inVolume) Error() string { return e.err.Error() }
func (e inVolume) Unwrap() error { return e.err }

// thingAt is what a volume is for the user.
func thingAt(v wire.Volume) string {
	if _, _, isDrive := names.CutDrive(v.Place); isDrive {
		return "drive"
	}
	return "folder"
}

func isInVolume(err error) bool {
	_, ok := errors.AsType[inVolume](err)
	return ok
}

func errInVolume(v wire.Volume) error {
	if v.State == wire.VolumeOff {
		return inVolume{wire.Errorf(wire.CodeBadRequest, "This is the folder of “%s”, which is not mounted. Mount it, or use its connection.", v.Name)}
	}
	return inVolume{wire.Errorf(wire.CodeBadRequest, "“%s” is a server that filebridge shows here. Copy it from its connection.", v.Name)}
}

// turned is a path of this computer that is in a volume.
type turned struct {
	volume wire.Volume
	at     wire.Location // at the server
	isAll  bool          // the folder of the volume itself
}

// findShown looks which of some paths of a connection are in a volume. The others are not in the result, and neither is anything if the
// connection does not lead to a disk of this computer. A path in one that is off is an error, inVolume.
func (o *ownFiles) findShown(ctx context.Context, connection string, paths ...string) (map[string]turned, error) {
	behind := o.shown.behind()
	if behind == nil {
		return nil, nil
	}
	if below, isRead := o.readBelow(connection, paths...); isRead { // rclone would ask the system about it
		for _, at := range below {
			found, err := o.findShown(ctx, at.Connection, at.Path)
			if err != nil {
				return nil, err
			}
			for _, one := range found {
				return nil, errInVolume(one.volume)
			}
		}
		return nil, nil
	}
	type result struct {
		all map[string]turned
		error
	}
	found := make(chan result, 1)
	err := o.named(ctx, connection, paths, func(_ context.Context, names []string) error {
		all := map[string]turned{}
		for i, name := range names {
			v, at, ok := behind(name)
			if !ok {
				continue
			}
			if v.State == wire.VolumeOff {
				found <- result{nil, errInVolume(v)}
				return nil
			}
			at.Path = asListed(at.Path, len(v.Path), paths[i])
			all[paths[i]] = turned{v, at, at.Path == v.Path}
		}
		found <- result{all, nil}
		return nil
	})
	select {
	case r := <-found:
		return r.all, r.error
	default:
		return nil, err
	}
}

// asListed returns a path of a server with the names of another path that leads to the same place, as far as both have the same names there.
// On a disk, the character ／ and a slash in a name look alike, and a client has the name from the list of the server. The first names of
// the path, up to a length, stay as they are.
func asListed(path string, first int, other string) string {
	names, others := strings.Split(path, "/"), strings.Split(other, "/")
	for at := len(path); at > first && len(names) > 0 && len(others) > 0; names, others = names[:len(names)-1], others[:len(others)-1] {
		name, listed := names[len(names)-1], others[len(others)-1]
		if nameShown(name) != nameShown(listed) {
			break
		}
		at -= len(name) + len("/")
		start := max(at+len("/"), 0)
		path = path[:start] + listed + path[start+len(name):]
	}
	return path
}

// outside returns an error if one of some paths of a connection is in a volume, or in the spool.
func (o *ownFiles) outside(ctx context.Context, connection string, paths ...string) error {
	if connection == wire.SpoolID { // only Upload lets it through
		_, err := o.store.Connection(connection)
		return err
	}
	found, err := o.findShown(ctx, connection, paths...)
	for _, one := range found {
		return errInVolume(one.volume)
	}
	return err
}

// isIncoming reports whether a place is in the folder for files that a page hands over, also if a link leads there. What is in it goes when
// it has been copied.
func (o *ownFiles) isIncoming(place string) bool { return leadsInto(place, o.incoming) }

// leadsInto reports whether a place is a folder or in it, also if links lead there. Nothing is in a folder without a name.
func leadsInto(place, folder string) bool {
	if folder == "" {
		return false
	}
	folder, more := follow(folder, func(fs.FileInfo) {})
	here, rest := follow(place, func(fs.FileInfo) {})
	return isWithin(filepath.Join(here, rest), filepath.Join(folder, more))
}

// mayKeep refuses a target that isIncoming. Without an answer of the disk it says nothing.
func (o *ownFiles) mayKeep(ctx context.Context, target wire.Location) error {
	if ctx.Err() != nil { // as in refused
		return nil
	}
	var refused error
	err := o.onDisk(ctx, target.Connection, []string{target.Path}, func(_ context.Context, _ *places, names []string) error {
		if o.isIncoming(names[0]) {
			refused = wire.Errorf(wire.CodeBadRequest, "%q is the folder for files that a page hands over, or in it, and what is there is deleted afterwards; choose another folder", target.Path).WithField("target")
		}
		return nil
	})
	if err != nil { // the function can still be running, so refused cannot be read
		return nil
	}
	return refused
}

// mayShow refuses a place of the engine as that of a volume.
func (o *ownFiles) mayShow(_ context.Context, place string) error {
	if drive, _, isDrive := names.CutDrive(place); isDrive {
		for _, own := range o.places() { // such as a key file on a stick that is not there now
			at, _ := o.runtime.FromDisk(own)
			if on, _, _ := names.CutDrive(at.Path); on == drive {
				return wire.Errorf(wire.CodeBadRequest, "filebridge itself needs %s, because %s is there. Choose another letter.", drive, own)
			}
		}
		return nil
	}
	now, err := o.look()
	if err == nil {
		err = now.mayUse(place)
	}
	if o.isIncoming(place) {
		err = wire.Errorf(wire.CodeBadRequest, "in the folder for files that a page hands over")
	}
	if leadsInto(place, o.open) {
		err = wire.Errorf(wire.CodeBadRequest, "in the folder for files that are open in a program")
	}
	for _, own := range o.places() { // one that is not there for now, such as a key file on a disk, would be looked for in the volume
		if here, rest := follow(own, func(fs.FileInfo) {}); own != "" && isWithin(filepath.Join(here, rest), place) {
			err = wire.Errorf(wire.CodeBadRequest, "above a place of the engine")
		}
	}
	if wire.CodeOf(err) == wire.CodeBadRequest {
		return wire.Errorf(wire.CodeBadRequest, "The engine of filebridge keeps its own files in or below %s, or this leads to another place than it says. Choose another folder.", place)
	}
	return err
}

// turn gives a transfer the places at the server for what it copies out of a volume, so nothing goes through the kernel, and the copy has
// the proof and the speed of one from the connection. It refuses everything else in a volume. Without an answer of a disk, it leaves the
// request as it is: ownFiles asks again before each step.
func (c *realCore) turn(ctx context.Context, n *wire.NewTransfer) error {
	useConnection := func(field string, v wire.Volume) error {
		connection := v.Name
		if known, err := c.Get(v.Connection); err == nil {
			connection = known.Label
		}
		return wire.Errorf(wire.CodeBadRequest, "This %s shows “%s”. To change something there with filebridge, choose the connection “%s” instead.", thingAt(v), v.Name, connection).WithField(field)
	}
	find := func(field, connection string, paths ...string) (map[string]turned, error) {
		found, err := c.files.findShown(ctx, connection, paths...)
		if off, ok := errors.AsType[inVolume](err); ok {
			return nil, off.err.WithField(field)
		}
		// One more look into a locked store could be one more window that asks for a password.
		if locked := c.locked(); locked != nil && wire.CodeOf(err) == wire.CodeOf(locked) {
			return nil, err
		}
		return found, nil
	}
	if n.Target != nil {
		found, err := find("target", n.Target.Connection, n.Target.Path)
		if err != nil {
			return err
		}
		if one, ok := found[n.Target.Path]; ok {
			return useConnection("target", one.volume)
		}
	}
	paths := map[string][]string{} // by connection
	for _, source := range n.Sources {
		paths[source.Connection] = append(paths[source.Connection], source.Path)
	}
	sources := append([]wire.Source(nil), n.Sources...) // those of the caller stay as they are
	for connection, all := range paths {
		found, err := find("sources", connection, all...)
		if err != nil {
			return err
		}
		for i := range sources {
			one, ok := found[sources[i].Path]
			switch {
			case !ok || n.Sources[i].Connection != connection:
			case n.Operation == wire.OperationMove || n.Operation == wire.OperationDelete:
				return useConnection("sources", one.volume)
			case one.isAll:
				return wire.Errorf(wire.CodeBadRequest, "This is all of “%s”. Choose what you need in it.", one.volume.Name).WithField("sources")
			default:
				if sources[i].Location, err = c.exact(ctx, one); err != nil {
					return wire.AboutField(err, "sources")
				}
			}
		}
	}
	n.Sources = sources
	return nil
}

// findSoon is ownFiles.findShown for a call for which somebody waits. A disk that does not answer has as much time as a server.
func (c *realCore) findSoon(ctx context.Context, id, path string) (map[string]turned, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.files.findShown(ctx, id, path)
}

// exact returns the place at the server of what programs find at a path in a volume. On Windows that can have another name there, and only the
// list of the server says so.
func (c *realCore) exact(ctx context.Context, one turned) (wire.Location, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.volumes.Find(ctx, one.volume, one.at)
}

// withVolumes names the volume at each drive in the list of the drives of this computer that leads to one. Nothing asks the drives for that.
func (c *realCore) withVolumes(drives wire.Listing) wire.Listing {
	if behind := c.files.own.shown.behind(); behind != nil {
		for i, drive := range drives.Entries {
			if v, _, ok := behind(drive.Name + `\`); ok {
				drives.Entries[i].Volume = v.Name
			}
		}
	}
	return drives
}

// Files implements api.Backend. The list of a folder in a volume comes from the server, with the paths of this computer.
func (c *realCore) Files(ctx context.Context, id, path string) (wire.Listing, error) {
	if id == wire.LocalID && path == "" && c.runtime.HasDrives() {
		drives, err := c.listShown(ctx, id, path)
		return c.withVolumes(drives), err
	}
	if checkPath("path", path) != nil { // which says the same to everybody
		return c.listShown(ctx, id, path)
	}
	found, err := c.findSoon(ctx, id, path)
	if err != nil {
		return wire.Listing{}, err
	}
	one, ok := found[path]
	if !ok {
		return c.listShown(ctx, id, path)
	}
	at, err := c.exact(ctx, one)
	if err != nil {
		return wire.Listing{}, wire.AboutField(err, "path")
	}
	listing, err := c.listShown(ctx, at.Connection, at.Path)
	others := asPrograms(listing.Entries)
	for i, entry := range listing.Entries {
		name := entry.Path[strings.LastIndex(entry.Path, "/")+1:]
		if other, ok := others[entry.Name]; ok {
			name, entry.Name = other, other
		}
		listing.Entries[i] = rcl.WithPath(entry, strings.TrimPrefix(path+"/"+name, "/"))
	}
	return listing, err
}

// notInVolume refuses a path at which somebody wants to change something. The error is about the field path.
func (c *realCore) notInVolume(ctx context.Context, id, path string) error {
	found, err := c.findSoon(ctx, id, path)
	if one, ok := found[path]; ok {
		return wire.Errorf(wire.CodeBadRequest, "This %s shows “%s”. To change something there with filebridge, choose its connection instead.", thingAt(one.volume), one.volume.Name).WithField("path")
	}
	return err
}

// lockUsing takes using alone. To wait in its line would keep every new transfer waiting too, until the last mount is done. That can take
// long.
func (c *realCore) lockUsing() {
	for !c.using.TryLock() {
		time.Sleep(10 * time.Millisecond)
	}
}

// alone implements connection.Service.Alone.
func (c *realCore) alone(id string, save func(volumes []string) error) error {
	c.lockUsing()
	defer c.using.Unlock()
	all, err := c.volumes.Of(id)
	if err != nil {
		return err
	}
	ids := make([]string, len(all))
	for i, v := range all {
		ids[i] = v.ID
	}
	return save(ids)
}

// Delete refuses while a transfer uses the connection. Also with force, it refuses while a volume of it is not off, because programs can have
// files open there, while one of its files is open in a program, while something that they have written was not sent yet, while a page hands files over for it, and while a job has a side there.
func (c *realCore) Delete(id string, force bool) error {
	c.lockUsing()
	defer c.using.Unlock()
	if c.volumes == nil {
		return c.Service.Delete(id, force)
	}
	all, err := c.volumes.Of(id)
	if err != nil {
		return err
	}
	var on []string
	name := ""
	for _, v := range all {
		if v.State != wire.VolumeOff {
			on, name = append(on, v.ID), v.Name
		}
	}
	if len(on) > 0 {
		inUse := wire.Errorf(wire.CodeInUse, "this connection is shown as the %s “%s”; unmount it first", thingAt(all[0]), name)
		inUse.Details = &wire.Details{Volumes: on}
		return inUse
	}
	label := id
	if known, err := c.Get(id); err == nil {
		label = known.Label
	}
	if c.edits != nil { // before what was not sent: whoever ends an edit decides about its save too
		if err := c.edits.ConnectionMayGo(context.Background(), label, id); err != nil {
			return err
		}
	}
	if err := c.volumes.Unsent().ConnectionMayGo(context.Background(), label, id); err != nil {
		return err
	}
	if err := c.notCompared(context.Background(), id); err != nil {
		return err
	}
	if n := c.drops.For(id); n > 0 {
		inUse := wire.Errorf(wire.CodeInUse, "a page is still handing files over that go to this connection; wait for the end of that, or cancel it there. If the page was closed, filebridge forgets them after ten minutes")
		inUse.Details = &wire.Details{Uses: &wire.Uses{Transfers: n}}
		return inUse
	}
	if err := c.Service.Delete(id, force); err != nil {
		return err
	}
	c.files.vaults.table.Forget(id)
	c.uses.forget(id)
	c.contacts.forget(id)
	c.trusted.forget(id)
	// Nobody can delete it a second time, so what fails must not keep the rest.
	var errs []error
	if err := c.volumes.Forget(context.Background(), id); err != nil {
		errs = append(errs, wire.Errorf(wire.CodeInternal, "the connection is deleted, but its folders on this computer are still in the list"), err)
	}
	if err := c.links.Forget(id); err != nil {
		errs = append(errs, wire.Errorf(wire.CodeInternal, "the connection is deleted, but its links are still in the list"), err)
	}
	return errors.Join(errs...)
}
