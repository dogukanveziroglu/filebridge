package engine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// onDrives are the connections for the queue on a computer whose files are on several drives, which is one with Windows. For the backends
// each drive is a connection of its own, see rcl.Runtime.OnDrive. So this translates the places on the way there, and the paths in the
// answers on the way back.
type onDrives struct {
	files   disks // not embedded, so that a new method does not get past the translation unseen
	runtime *rcl.Runtime
}

// disks is all that this package needs from the backends.
type disks interface {
	servers
	objects
	content
}

// withDrives returns the files as they are if this computer has one root folder.
func withDrives(files disks, r *rcl.Runtime) disks {
	if !r.HasDrives() {
		return files
	}
	return onDrives{files, r}
}

// isDrive reports whether a place is a whole drive of this computer.
func isDrive(r *rcl.Runtime, at wire.Location) bool {
	place, err := r.OnDrive(at)
	return err == nil && place.IsDrive()
}

// errBesideDrives is about the list of the drives.
func errBesideDrives() error {
	return wire.Errorf(wire.CodeBadRequest, "only drives can be there; choose a folder on one of them").WithField("path")
}

// on returns the place of something on a drive, which can be the drive itself.
func (o onDrives) on(at wire.Location) (rcl.Place, error) {
	place, err := o.runtime.OnDrive(at)
	if err == nil && place.IsList() {
		err = errBesideDrives()
	}
	return place, err
}

// thing is on for something that can be made, moved or deleted.
func (o onDrives) thing(at wire.Location) (rcl.Place, error) {
	place, err := o.on(at)
	if err == nil && place.IsDrive() {
		err = wire.Errorf(wire.CodeBadRequest, "%q is a drive, which cannot be moved, renamed or deleted", at.Path).WithField("path")
	}
	return place, err
}

// Stat implements queue.Files.
func (o onDrives) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil {
		return wire.Entry{}, err
	}
	if place.IsList() {
		return wire.Entry{Kind: wire.Folder}, nil
	}
	return entryOn(place)(o.files.Stat(ctx, place.Location))
}

// entryOn returns what makes the answer about a thing at a place one for the caller.
func entryOn(place rcl.Place) func(wire.Entry, error) (wire.Entry, error) {
	return func(entry wire.Entry, err error) (wire.Entry, error) {
		if err != nil {
			return wire.Entry{}, err
		}
		return place.Entry(entry), nil
	}
}

// List implements queue.Files.
func (o onDrives) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil {
		return wire.Listing{}, err
	}
	listing, err := o.files.List(ctx, place.Location)
	if err != nil || place.IsList() {
		return listing, err
	}
	for i, entry := range listing.Entries {
		listing.Entries[i] = place.Entry(entry)
	}
	return listing, nil
}

// Folder implements queue.Files.
func (o onDrives) Folder(ctx context.Context, at wire.Location) (mount string, err error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return "", err
	}
	return o.files.Folder(ctx, place.Location)
}

// HasFolder implements queue.Files.
func (o onDrives) HasFolder(ctx context.Context, at wire.Location) (bool, error) {
	place, err := o.on(at)
	if err != nil {
		return false, err
	}
	return o.files.HasFolder(ctx, place.Location)
}

// Has implements queue.Files.
func (o onDrives) Has(ctx context.Context, at wire.Location) (bool, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return err == nil, err
	}
	return o.files.Has(ctx, place.Location)
}

// MakeFolder implements queue.Files.
func (o onDrives) MakeFolder(ctx context.Context, at wire.Location) error {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return err
	}
	return o.files.MakeFolder(ctx, place.Location)
}

// NewFile implements queue.Files.
func (o onDrives) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	place, err := o.thing(at)
	if err != nil {
		return wire.Entry{}, err
	}
	return entryOn(place)(o.files.NewFile(ctx, place.Location, content))
}

// upload returns an upload as the backends know it, and where its target is.
func (o onDrives) upload(u queue.Upload) (queue.Upload, rcl.Place, error) {
	source, err := o.runtime.OnDrive(u.Source) // a marker has none
	if err != nil {
		return u, source, err
	}
	target, err := o.thing(u.Target)
	u.Source, u.Target = source.Location, target.Location
	return u, target, err
}

// Mark implements queue.Files.
func (o onDrives) Mark(ctx context.Context, u queue.Upload) error {
	u, _, err := o.upload(u)
	if err != nil {
		return err
	}
	return o.files.Mark(ctx, u)
}

// Names implements queue.Files. The list of the drives has the rules of all of them.
func (o onDrives) Names(ctx context.Context, at wire.Location) (queue.Names, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil {
		return queue.Names{}, err
	}
	if place.IsList() {
		place.Connection = o.runtime.Anywhere(at.Connection)
	}
	return o.files.Names(ctx, place.Location)
}

// IsLocal implements queue.Files.
func (o onDrives) IsLocal(at wire.Location) bool { return o.files.IsLocal(at) }

// Upload implements queue.Files.
func (o onDrives) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	on, _, err := o.upload(u)
	if err != nil {
		return queue.Receipt{}, err
	}
	receipt, err := o.files.Upload(ctx, on, progress)
	if about, ok := errors.AsType[*queue.ConnectionError](err); ok && about.Connection != "" {
		at := u.Target.Connection
		if about.Connection == on.Source.Connection {
			at = u.Source.Connection
		}
		err = &queue.ConnectionError{Connection: at, Err: about.Err}
	}
	return receipt, err
}

// Commit implements queue.Files.
func (o onDrives) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	u, _, err := o.upload(u)
	if err != nil {
		return err
	}
	return o.files.Commit(ctx, u, r)
}

// otherDrive is the error for two places on two drives, between which nothing can be renamed.
type otherDrive struct{}

func (otherDrive) Error() string { return "the two places are on different disks" }
func (otherDrive) Unwrap() error { return queue.ErrCannotMove }

func errOtherDrive() error { return wire.Errorf(wire.CodeCannotMove, "%w", otherDrive{}) }

// Replace implements queue.Files.
func (o onDrives) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	place, err := o.thing(wire.Location{Connection: u.Target.Connection, Path: old.Place})
	if err != nil {
		return queue.Kept{}, err
	}
	u, target, err := o.upload(u)
	if err != nil {
		return queue.Kept{}, err
	}
	if place.Connection != target.Connection || u.Renames && u.Source.Connection != target.Connection {
		return queue.Kept{}, errOtherDrive()
	}
	old.Place = place.Path
	kept, err := o.files.Replace(ctx, u, r, old)
	if kept.Old != nil {
		entry := place.Entry(*kept.Old)
		kept.Old = &entry
	}
	return kept, err
}

// TimeStep implements queue.Files.
func (o onDrives) TimeStep(ctx context.Context, marker queue.Upload) (time.Duration, error) {
	marker, _, err := o.upload(marker)
	if err != nil {
		return 0, err
	}
	return o.files.TimeStep(ctx, marker)
}

// Discard implements queue.Files.
func (o onDrives) Discard(ctx context.Context, u queue.Upload) error {
	u, _, err := o.upload(u)
	if err != nil {
		return err
	}
	return o.files.Discard(ctx, u)
}

// SHA256 implements queue.Files.
func (o onDrives) SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	place, err := o.on(at)
	if err != nil {
		return "", err
	}
	return o.files.SHA256(ctx, place.Location, seen)
}

// Look implements queue.Files.
func (o onDrives) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil {
		return wire.Entry{}, err
	}
	if place.IsList() {
		return wire.Entry{Kind: wire.Folder}, nil
	}
	return entryOn(place)(o.files.Look(ctx, place.Location))
}

// IsLink implements queue.Files.
func (o onDrives) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return false, err
	}
	return o.files.IsLink(ctx, place.Location, child)
}

// SetMode implements queue.Files.
func (o onDrives) SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (fs.FileMode, error) {
	place, err := o.thing(at)
	if err != nil {
		return 0, err
	}
	return o.files.SetMode(ctx, place.Location, mode)
}

// SetsTimes implements queue.Files.
func (o onDrives) SetsTimes(ctx context.Context, at wire.Location) error {
	place, err := o.thing(at)
	if err != nil {
		return err
	}
	return o.files.SetsTimes(ctx, place.Location)
}

// SetTime implements queue.Files.
func (o onDrives) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	place, err := o.thing(at)
	if err != nil {
		return wire.Entry{}, wire.Entry{}, err
	}
	if before, now, err = o.files.SetTime(ctx, place.Location, seen, to); err != nil {
		return wire.Entry{}, wire.Entry{}, err
	}
	return place.Entry(before), place.Entry(now), nil
}

// Move implements queue.Files.
func (o onDrives) Move(ctx context.Context, m queue.Move) error {
	from, err := o.thing(wire.Location{Connection: m.Connection, Path: m.From})
	if err != nil {
		return &queue.Refused{Err: err, Lasting: true}
	}
	to, err := o.thing(wire.Location{Connection: m.Connection, Path: m.To})
	if err != nil {
		return &queue.Refused{Err: err, Lasting: true}
	}
	if from.Connection != to.Connection { // so no call for it has ever sent anything
		return errOtherDrive()
	}
	m.Connection, m.From, m.To = from.Connection, from.Path, to.Path
	return o.files.Move(ctx, m)
}

// CanMove implements queue.Files.
func (o onDrives) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	place, err := o.thing(at)
	if err != nil {
		return &queue.Refused{Err: err, Lasting: true}
	}
	return o.files.CanMove(ctx, place.Location, kind)
}

// TrashFolder implements queue.Files.
func (o onDrives) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	place, err := o.on(folder)
	if err != nil {
		return "", err
	}
	path, err := o.files.TrashFolder(ctx, place.Location, operation)
	if err != nil {
		return "", err
	}
	return place.Back(path), nil
}

// Tidy implements queue.Files.
func (o onDrives) Tidy(ctx context.Context, at wire.Location) {
	if place, err := o.thing(at); err == nil {
		o.files.Tidy(ctx, place.Location)
	}
}

// Erase implements queue.Files.
func (o onDrives) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error {
	place, err := o.thing(e.Folder)
	if err != nil {
		return err
	}
	e.Folder = place.Location
	return o.files.Erase(ctx, e, on)
}

// Store implements queue.Files. No disk is an object store, and those have no drives.
func (o onDrives) Store(ctx context.Context, at wire.Location) (queue.Store, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil {
		return queue.Store{}, err
	}
	if place.IsList() {
		return queue.Store{}, errors.ErrUnsupported
	}
	return o.files.Store(ctx, place.Location)
}

// Relocate implements queue.Files. See Store.
func (o onDrives) Relocate(ctx context.Context, r queue.Relocation, on queue.Relocating) error {
	return o.files.Relocate(ctx, r, on)
}

// Open implements volume.Files.
func (o onDrives) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	place, err := o.on(at)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	stream, now, err := o.files.Open(ctx, place.Location, seen, from)
	return stream, place.Entry(now), err
}

// Whole implements volume.Files.
func (o onDrives) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	place, err := o.on(at)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	content, now, err := o.files.Whole(ctx, place.Location, most)
	return content, place.Entry(now), err
}

// Space implements volume.Files. The list of the drives has no room of its own.
func (o onDrives) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return wire.Space{}, err
	}
	return o.files.Space(ctx, place.Location)
}

// Room implements volume.Files. All drives share that of the built-in connection.
func (o onDrives) Room(at wire.Location) volume.Room { return o.files.Room(at) }

// Read implements content.
func (o onDrives) Read(ctx context.Context, at wire.Location, seen wire.Entry, read func(content io.Reader) error) error {
	place, err := o.on(at)
	if err != nil {
		return err
	}
	return o.files.Read(ctx, place.Location, seen, read)
}

// Size implements objects. No disk is an object store, see Store.
func (o onDrives) Size(ctx context.Context, at wire.Location, kind wire.EntryKind, operation wire.Operation) (wire.Size, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil {
		return wire.Size{}, err
	}
	if place.IsList() {
		return wire.Size{}, errors.ErrUnsupported
	}
	return o.files.Size(ctx, place.Location, kind, operation)
}

// NewFolder implements objects.
func (o onDrives) NewFolder(ctx context.Context, at wire.Location) error {
	place, err := o.thing(at)
	if err != nil {
		return err
	}
	return o.files.NewFolder(ctx, place.Location)
}

// CanBeFolder implements objects.
func (o onDrives) CanBeFolder(ctx context.Context, at wire.Location) error {
	place, err := o.on(at)
	if err != nil {
		return err
	}
	return o.files.CanBeFolder(ctx, place.Location)
}

// Conditions implements objects. Nobody asks a disk for any.
func (o onDrives) Conditions(connection, path string) *bool {
	return o.files.Conditions(connection, path)
}

// MayWrite implements objects. The answer is the same for all drives, and the backends know the built-in connection by its own id for it.
func (o onDrives) MayWrite(at wire.Location) error {
	if _, err := o.on(at); err != nil {
		return err
	}
	return o.files.MayWrite(at)
}

// KnowsModes implements objects, like MayWrite.
func (o onDrives) KnowsModes(at wire.Location) bool {
	_, err := o.on(at)
	return err == nil && o.files.KnowsModes(at)
}
