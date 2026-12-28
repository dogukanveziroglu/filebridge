package engine

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is what the engine asks an object store itself. See docs/design/objects.md.

// objects is what only an object store has, see transfer.Files. For everything else, all that has an error returns
// errors.ErrUnsupported, without a request. Tests replace it.
type objects interface {
	Size(ctx context.Context, at wire.Location, kind wire.EntryKind, operation wire.Operation) (wire.Size, error)
	NewFolder(ctx context.Context, at wire.Location) error
	CanBeFolder(ctx context.Context, at wire.Location) error
	Conditions(connection, path string) *bool
	HasFolder(ctx context.Context, at wire.Location) (bool, error)
}

// listsBuckets reports whether the root of a connection to an object store is the list of all buckets.
func listsBuckets(c wire.Connection) bool { return strings.Trim(c.Root, "/") == "" }

// Files implements api.Backend. An object store has an empty list for every name, so a folder that has gone with the last
// thing in it would look like one that is there. The queue does not list folders here: a copy can go to a new name.
func (c *realCore) Files(ctx context.Context, id, path string) (wire.Listing, error) {
	listing, err := c.Service.Files(ctx, id, path)
	if err != nil || len(listing.Entries) > 0 || path == "" {
		return listing, err
	}
	if known, err := c.Get(id); err != nil || !known.Counts {
		return listing, err
	}
	switch isThere, err := c.objects.HasFolder(ctx, wire.Location{Connection: id, Path: path}); {
	case errors.Is(err, errors.ErrUnsupported):
	case err != nil:
		return wire.Listing{}, err
	case !isThere:
		return wire.Listing{}, queue.NoFolder(path)
	}
	return listing, nil
}

// Size implements api.Backend.
func (c *realCore) Size(ctx context.Context, id, path string, kind wire.EntryKind, operation wire.Operation) (wire.Size, error) {
	known, err := c.Get(id)
	if err != nil {
		return wire.Size{}, err
	}
	if err := checkPath("path", path); err != nil {
		return wire.Size{}, err
	}
	at := wire.Location{Connection: id, Path: path}
	size, err := wire.Size{}, errors.ErrUnsupported
	if known.Counts {
		size, err = c.objects.Size(ctx, at, kind, operation)
	}
	if errors.Is(err, errors.ErrUnsupported) { // the server renames, or filebridge can do nothing there
		size = wire.Size{Way: wire.WayFolder, Complete: true}
		if err = c.files.CanMove(ctx, at, kind); kind == "" && isImpossible(err) {
			err = c.files.CanMove(ctx, at, wire.Folder) // some servers can do that for one of the two kinds
		}
	}
	switch {
	case err == nil:
		return size, nil
	case isImpossible(err), size.Way == "" && errors.As(err, new(*queue.Refused)):
		size.Way = wire.WayNone
	case !errors.As(err, new(*queue.Refused)):
		return wire.Size{}, err
	}
	size.Refused = refusal(err)
	return size, nil
}

// isImpossible reports whether an error says that a server, or a connection to it, can never move or delete something.
func isImpossible(err error) bool {
	return errors.Is(err, queue.ErrCannotMove) || wire.CodeOf(err) == wire.CodeCannotMove
}

// refusal is why something cannot be moved or deleted, as a part of an answer.
func refusal(err error) *wire.ErrorPayload {
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return &wire.ErrorPayload{Code: e.Code, Message: e.Message, Details: e.Details}
	}
	return &wire.ErrorPayload{Code: wire.CodeCannotMove, Message: err.Error()}
}

// anyName is for questions about whatever can be in the root of a connection. Nothing has to have this name.
const anyName = "filebridge-check"

// moreLimit is how long a check waits for more than the news that the connection works.
const moreLimit = 15 * time.Second

// Check also says how things are deleted there, as far as somebody knows. It changes nothing at the server, and a
// connection that works does not fail because of that. To a server that only leads to others it signs in, because that has
// no folder that could be listed.
func (c *realCore) Check(ctx context.Context, id string) (wire.Check, error) {
	known, getErr := c.Get(id)
	if getErr == nil && connection.HasFiles(known.Label, known.Type) != nil {
		err := c.runtime.UseSoon(ctx, id, func(context.Context, *rcl.Backend) error { return nil })
		return wire.Check{Complete: err == nil}, err
	}
	check, err := c.Service.Check(ctx, id)
	if err != nil || getErr != nil {
		return check, err
	}
	ctx, cancel := context.WithTimeout(ctx, moreLimit)
	defer cancel()
	at := wire.Location{Connection: id, Path: anyName}
	switch store, err := c.files.Store(ctx, at); {
	case errors.Is(err, errors.ErrUnsupported):
		file, folder := c.files.CanMove(ctx, at, wire.File), c.files.CanMove(ctx, at, wire.Folder)
		isPossible := func(err error) bool { // SMB servers have only the second word for something that is not there
			return err == nil || wire.CodeOf(err) == wire.CodePathNotFound || errors.Is(err, fs.ErrNotExist)
		}
		switch { // and if a server can do that for one of the two kinds only, there is no one answer
		case isImpossible(file) && isImpossible(folder):
			check.Trash = wire.WayNone
		case isPossible(file) && isPossible(folder):
			check.Trash = wire.WayFolder
		}
	case isImpossible(err):
		// An option of the connection is in the way, and the user can do something about it.
		check.Trash = wire.WayNone
		check.Warnings = append(check.Warnings, refusal(err).Message)
	case err == nil && !listsBuckets(known): // where each bucket can have another way
		check.Trash, check.Conditions = store.Way, c.objects.Conditions(id, anyName)
		if store.Way == wire.WayVersions || store.Days != nil && *store.Days > 0 {
			check.Days = store.Days
		}
		if store.Way == wire.WayCopy && store.Days == nil { // which is not the same as no rule
			check.Warnings = append(check.Warnings, "The rules of the bucket may delete what is in the trash, and nobody could read them (s3:GetLifecycleConfiguration).")
		}
	}
	return check, nil
}
