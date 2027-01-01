package engine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// onDrives are the connections for the queue on a computer whose files are on several drives, which is one with Windows. For the backends
// each drive is a connection of its own, see rcl.Runtime.OnDrive. So this translates the places on the way there, and the paths in the
// answers on the way back.
//
// It is behind ownFiles and through: a place has gone through all connections that are built on others when it comes here.
type onDrives struct {
	files   disks // not embedded, so that a new method does not get past the translation unseen
	runtime *rcl.Runtime
}

// disks is all that this package needs from the backends.
type disks interface {
	servers
	objects
	content
	infos
	small
}

// small reads many small files with as few ways to a server as possible, see rcl.Backend.SmallFiles.
type small interface {
	Small(ctx context.Context, connection string, paths []string, most int64) ([][]byte, error)
}

// withDrives returns the files as they are if this computer has one root folder.
func withDrives(files disks, r *rcl.Runtime) disks {
	if !r.HasDrives() {
		return files
	}
	return onDrives{files, r}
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
			return wire.Entry{}, place.Error(err)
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
	return place.Listing(listing), place.Error(err)
}

// Folder implements queue.Files.
func (o onDrives) Folder(ctx context.Context, at wire.Location) (mount string, err error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return "", err
	}
	mount, err = o.files.Folder(ctx, place.Location)
	return mount, place.Error(err)
}

// HasFolder implements queue.Files.
func (o onDrives) HasFolder(ctx context.Context, at wire.Location) (bool, error) {
	place, err := o.on(at)
	if err != nil {
		return false, err
	}
	isThere, err := o.files.HasFolder(ctx, place.Location)
	return isThere, place.Error(err)
}

// Has implements queue.Files.
func (o onDrives) Has(ctx context.Context, at wire.Location) (bool, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return err == nil, err
	}
	isThere, err := o.files.Has(ctx, place.Location)
	return isThere, place.Error(err)
}

// MakeFolder implements queue.Files.
func (o onDrives) MakeFolder(ctx context.Context, at wire.Location) error {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return err
	}
	return place.Error(o.files.MakeFolder(ctx, place.Location))
}

// NewFile implements queue.Files.
func (o onDrives) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	place, err := o.thing(at)
	if err != nil {
		return wire.Entry{}, err
	}
	return entryOn(place)(o.files.NewFile(ctx, place.Location, content))
}

// upload returns an upload as the backends know it, and where its source and its target are.
func (o onDrives) upload(u queue.Upload) (turned queue.Upload, from, to rcl.Place, err error) {
	if from, err = o.runtime.OnDrive(u.Source); err != nil { // a marker has none
		return u, from, to, err
	}
	to, err = o.thing(u.Target)
	u.Source, u.Target = from.Location, to.Location
	return u, from, to, err
}

// Mark implements queue.Files.
func (o onDrives) Mark(ctx context.Context, u queue.Upload) error {
	u, _, to, err := o.upload(u)
	if err != nil {
		return err
	}
	return to.Error(o.files.Mark(ctx, u))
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
	rules, err := o.files.Names(ctx, place.Location)
	return rules, place.Error(err)
}

// IsLocal implements queue.Files.
func (o onDrives) IsLocal(at wire.Location) bool { return o.files.IsLocal(at) }

// Upload implements queue.Files.
func (o onDrives) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	on, from, to, err := o.upload(u)
	if err != nil {
		return queue.Receipt{}, err
	}
	receipt, err := o.files.Upload(ctx, on, progress)
	if about, ok := errors.AsType[*queue.ConnectionError](err); ok && about.Connection != "" {
		at := u.Target.Connection
		if about.Connection == on.Source.Connection {
			at, from, to = u.Source.Connection, to, from
		}
		err = &queue.ConnectionError{Connection: at, Err: about.Err}
	}
	if err == nil && receipt.Shown != nil {
		receipt.Shown = compare.Save(to.Entry(receipt.Shown.Entry()))
	}
	return receipt, to.Error(err, from)
}

// Commit implements queue.Files.
func (o onDrives) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	u, from, to, err := o.upload(u)
	if err != nil {
		return err
	}
	return to.Error(o.files.Commit(ctx, u, r), from)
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
	u, from, target, err := o.upload(u)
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
	kept.Warning = target.Text(kept.Warning, place)
	return kept, target.Error(err, place, from)
}

// TimeStep implements queue.Files.
func (o onDrives) TimeStep(ctx context.Context, marker queue.Upload) (time.Duration, error) {
	marker, _, to, err := o.upload(marker)
	if err != nil {
		return 0, err
	}
	step, err := o.files.TimeStep(ctx, marker)
	return step, to.Error(err)
}

// Discard implements queue.Files.
func (o onDrives) Discard(ctx context.Context, u queue.Upload) error {
	u, from, to, err := o.upload(u)
	if err != nil {
		return err
	}
	return to.Error(o.files.Discard(ctx, u), from)
}

// SHA256 implements queue.Files.
func (o onDrives) SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	place, err := o.on(at)
	if err != nil {
		return "", err
	}
	sum, err := o.files.SHA256(ctx, place.Location, seen)
	return sum, place.Error(err)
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

// Detail implements queue.Files.
func (o onDrives) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil {
		return wire.Entry{}, err
	}
	if place.IsList() {
		return wire.Entry{Kind: wire.Folder}, nil
	}
	return entryOn(place)(o.files.Detail(ctx, place.Location))
}

// Facts implements queue.Files. The drives together are no folder that somebody can compare: each has rules of its own, and nothing can be made
// beside them.
func (o onDrives) Facts(ctx context.Context, at wire.Location) (queue.Facts, error) {
	place, err := o.on(at)
	if err != nil {
		return queue.Facts{}, err
	}
	facts, err := o.files.Facts(ctx, place.Location)
	return facts, place.Error(err)
}

// Disks implements queue.Files, like Facts.
func (o onDrives) Disks(ctx context.Context, at wire.Location) ([]queue.Disk, error) {
	place, err := o.on(at)
	if err != nil {
		return nil, err
	}
	disks, err := o.files.Disks(ctx, place.Location)
	return disks, place.Error(err)
}

// IsLink implements queue.Files.
func (o onDrives) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return false, err
	}
	isLink, err := o.files.IsLink(ctx, place.Location, child)
	return isLink, place.Error(err)
}

// SetMode implements queue.Files.
func (o onDrives) SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (fs.FileMode, error) {
	place, err := o.thing(at)
	if err != nil {
		return 0, err
	}
	now, err := o.files.SetMode(ctx, place.Location, mode)
	return now, place.Error(err)
}

// SetsTimes implements queue.Files.
func (o onDrives) SetsTimes(ctx context.Context, at wire.Location) error {
	place, err := o.thing(at)
	if err != nil {
		return err
	}
	return place.Error(o.files.SetsTimes(ctx, place.Location))
}

// SetTime implements queue.Files.
func (o onDrives) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	place, err := o.thing(at)
	if err != nil {
		return wire.Entry{}, wire.Entry{}, err
	}
	before, now, err = o.files.SetTime(ctx, place.Location, seen, to)
	if err != nil {
		return wire.Entry{}, wire.Entry{}, place.Error(err)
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
	return from.Error(o.files.Move(ctx, m), to)
}

// CanMove implements queue.Files.
func (o onDrives) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	place, err := o.thing(at)
	if err != nil {
		return &queue.Refused{Err: err, Lasting: true}
	}
	return place.Error(o.files.CanMove(ctx, place.Location, kind))
}

// TrashFolder implements queue.Files.
func (o onDrives) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	place, err := o.on(folder)
	if err != nil {
		return "", err
	}
	path, err := o.files.TrashFolder(ctx, place.Location, operation)
	if err != nil {
		return "", place.Error(err)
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
	turned := on
	turned.Ended = func(name string, partly bool, err error) { on.Ended(name, partly, place.Error(err)) }
	return place.Error(o.files.Erase(ctx, e, turned))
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
	keeps, err := o.files.Store(ctx, place.Location)
	return keeps, place.Error(err)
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
	return stream, place.Entry(now), place.Error(err)
}

// Whole implements volume.Files.
func (o onDrives) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	place, err := o.on(at)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	content, now, err := o.files.Whole(ctx, place.Location, most)
	return content, place.Entry(now), place.Error(err)
}

// Space implements volume.Files. The list of the drives has no room of its own.
func (o onDrives) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return wire.Space{}, err
	}
	space, err := o.files.Space(ctx, place.Location)
	return space, place.Error(err)
}

// Room implements volume.Files. All drives share that of the built-in connection.
func (o onDrives) Room(at wire.Location) volume.Room { return o.files.Room(at) }

// Read implements content.
func (o onDrives) Read(ctx context.Context, at wire.Location, seen wire.Entry, read func(content io.Reader) error) error {
	place, err := o.on(at)
	if err != nil {
		return err
	}
	return place.Error(o.files.Read(ctx, place.Location, seen, read))
}

// Info implements infos.
func (o onDrives) Info(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error) {
	place, err := o.runtime.OnDrive(at)
	if err != nil || place.IsList() {
		return wire.Info{Entry: wire.Entry{Kind: wire.Folder}}, err
	}
	if place.IsDrive() { // its disk has no name for it, so it is only looked at
		entry, err := o.Look(ctx, at)
		return wire.Info{Entry: entry}, err
	}
	info, err := o.files.Info(ctx, place.Location, kind)
	info.Entry = place.Entry(info.Entry)
	return info, place.Error(err)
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
	size, err := o.files.Size(ctx, place.Location, kind, operation)
	return size, place.Error(err)
}

// NewFolder implements objects.
func (o onDrives) NewFolder(ctx context.Context, at wire.Location) error {
	place, err := o.thing(at)
	if err != nil {
		return err
	}
	return place.Error(o.files.NewFolder(ctx, place.Location))
}

// CanBeFolder implements objects.
func (o onDrives) CanBeFolder(ctx context.Context, at wire.Location) error {
	place, err := o.on(at)
	if err != nil {
		return err
	}
	return place.Error(o.files.CanBeFolder(ctx, place.Location))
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

// Small implements small. A drive has no far server behind it.
func (o onDrives) Small(ctx context.Context, connection string, paths []string, most int64) ([][]byte, error) {
	if connection == wire.LocalID {
		return nil, errors.ErrUnsupported
	}
	return o.files.Small(ctx, connection, paths, most)
}
