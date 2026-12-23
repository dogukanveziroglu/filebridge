package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// ownFiles keeps the places of the engine out of every copy: its folders and the key file. Who has
// them can open the store and has all rights at the engine, more than a web session. They would also
// leave the computer when a user copies the whole home folder.
//
// What is not checked here only says whether something exists, or ends what an Upload has begun.
type ownFiles struct {
	files   queue.Files // not embedded, so that a new method does not get past the check unseen
	store   store.Store
	runtime *rcl.Runtime
	places  func() []string
}

// List implements queue.Files.
func (o ownFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if err := o.check(ctx, at); err != nil {
		return wire.Listing{}, err
	}
	return o.files.List(ctx, at)
}

// MakeFolder implements queue.Files.
func (o ownFiles) MakeFolder(ctx context.Context, at wire.Location) error {
	if err := o.check(ctx, at); err != nil {
		return err
	}
	return o.files.MakeFolder(ctx, at)
}

// Mark implements queue.Files.
func (o ownFiles) Mark(ctx context.Context, u queue.Upload) error {
	if err := o.check(ctx, u.Target); err != nil {
		return err
	}
	return o.files.Mark(ctx, u)
}

// Upload implements queue.Files.
func (o ownFiles) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	for _, at := range []wire.Location{u.Source, u.Target} {
		if err := o.check(ctx, at); err != nil {
			return queue.Receipt{}, err
		}
	}
	return o.files.Upload(ctx, u, progress)
}

// Stat implements queue.Files.
func (o ownFiles) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return o.files.Stat(ctx, at)
}

// Folder implements queue.Files.
func (o ownFiles) Folder(ctx context.Context, at wire.Location) (string, error) {
	return o.files.Folder(ctx, at)
}

// Has implements queue.Files.
func (o ownFiles) Has(ctx context.Context, at wire.Location) (bool, error) {
	return o.files.Has(ctx, at)
}

// Names implements queue.Files.
func (o ownFiles) Names(ctx context.Context, connection string) (queue.Names, error) {
	return o.files.Names(ctx, connection)
}

// Commit implements queue.Files.
func (o ownFiles) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	return o.files.Commit(ctx, u, r)
}

// Discard implements queue.Files.
func (o ownFiles) Discard(ctx context.Context, u queue.Upload) error {
	return o.files.Discard(ctx, u)
}

// Look implements queue.Files.
func (o ownFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return o.files.Look(ctx, at)
}

// Move implements queue.Files.
func (o ownFiles) Move(ctx context.Context, m queue.Move) error {
	return queue.ErrCannotMove
}

// TrashFolder implements queue.Files.
func (o ownFiles) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	return "", errors.ErrUnsupported
}

// Tidy implements queue.Files.
func (o ownFiles) Tidy(ctx context.Context, at wire.Location) {}

// check returns bad_request for a path that leads to a place of the engine. Then the queue skips
// what is there, with this text as the reason.
func (o ownFiles) check(ctx context.Context, at wire.Location) error {
	if at.Connection != wire.LocalID {
		// Not with an open backend: to use one without asking its server would look like an answer.
		c, err := o.store.Connection(at.Connection)
		if err != nil {
			return err
		}
		if c.Type != "local" {
			return nil
		}
	}
	return o.runtime.Use(ctx, []string{at.Connection}, func(_ context.Context, b []*rcl.Backend) error {
		name, err := b[0].OnDisk(at.Path)
		if err != nil {
			return err
		}
		// What does not exist yet will be in the folder above it.
		real, err := filepath.EvalSymlinks(name)
		for err != nil && name != filepath.Dir(name) {
			name = filepath.Dir(name)
			real, err = filepath.EvalSymlinks(name)
		}
		if err != nil {
			return err
		}
		place, err := placeAbove(real, o.places())
		if err != nil {
			return err
		}
		if place != "" {
			return wire.Errorf(wire.CodeBadRequest, "%q belongs to the engine of filebridge itself; nothing is copied from there or to there", place)
		}
		return nil
	})
}

// placeAbove returns the first of the places that is the file or folder path or a folder above it, or
// "". The path must not contain links. Places that are empty or do not exist do not count.
func placeAbove(path string, places []string) (string, error) {
	infos := make([]fs.FileInfo, len(places))
	for i, place := range places {
		info, err := os.Stat(place)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		infos[i] = info
	}
	for {
		here, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		// Not by name: the same folder can have several.
		if i := slices.IndexFunc(infos, func(info fs.FileInfo) bool { return info != nil && os.SameFile(here, info) }); i >= 0 {
			return places[i], nil
		}
		if path == filepath.Dir(path) {
			return "", nil
		}
		path = filepath.Dir(path)
	}
}
