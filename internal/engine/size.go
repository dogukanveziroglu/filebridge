package engine

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"math"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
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
	MayWrite(at wire.Location) error
	KnowsModes(at wire.Location) bool
}

// listsBuckets reports whether the root of a connection to an object store is the list of all buckets.
func listsBuckets(c wire.Connection) bool { return strings.Trim(c.Root, "/") == "" }

// listShown lists a folder of a connection for people. An object store has an empty list for every name, so a folder that has
// gone with the last thing in it would look like one that is there. The queue does not list folders here: a copy can go to a
// new name.
func (c *realCore) listShown(ctx context.Context, id, path string) (listing wire.Listing, err error) {
	defer func() {
		if err == nil {
			c.uses.now(id)
		}
	}()
	at := wire.Location{Connection: id, Path: path}
	listing, err = c.Service.Files(ctx, id, path)
	c.hasRead(at, err)
	if err != nil || len(listing.Entries) > 0 || path == "" {
		return listing, c.files.orFile(ctx, at, err)
	}
	if known, p, err := c.serverOf(ctx, at); err != nil || !known.Counts || p.IsPart { // that is there without a question, like a root
		return listing, err
	}
	switch isThere, err := c.files.HasFolder(ctx, at); {
	case errors.Is(err, errors.ErrUnsupported):
	case err != nil:
		return wire.Listing{}, err
	case !isThere:
		return wire.Listing{}, queue.NoFolder(path)
	}
	return listing, nil
}

// serverOf returns the connection whose server has a place, and the place there. For the root of a combine it is that connection itself.
func (c *realCore) serverOf(ctx context.Context, at wire.Location) (server wire.Connection, p lens.Place, err error) {
	if p, err = c.files.Below(ctx, at, wire.Folder); err != nil {
		return server, p, err
	}
	server, err = c.Get(cmp.Or(p.Connection, at.Connection))
	return server, p, err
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
	if err := c.notInVolume(ctx, id, path); err != nil {
		return wire.Size{}, err
	}
	at := wire.Location{Connection: id, Path: path}
	if known, _, err = c.serverOf(ctx, at); err != nil {
		return wire.Size{}, wire.AboutField(err, "path")
	}
	size, err := wire.Size{}, errors.ErrUnsupported
	if known.Counts {
		size, err = c.files.Size(ctx, at, kind, operation)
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

// hasRead lets go on what waits for a connection, after a check could not list the root, but then somebody could read a folder. Many
// servers let nobody list their root, and the page and the command look at a folder then. The error for the root alone is no proof that
// the server has let the user in: a locked account can have the same one. And without a check before, a list proves nothing about the
// password, because it can go over a connection from before that was changed at the server. All of that is about the server that has the
// folder, also if the check and the list go through two connections that are built on the one to it.
func (c *realCore) hasRead(at wire.Location, err error) {
	if err != nil && wire.CodeOf(err) != wire.CodePathNotFound && wire.CodeOf(err) != wire.CodeNotAFolder { // these two come from a list too
		return
	}
	server := c.files.serverAt(at)
	if _, isWaiting := c.closedRoots.LoadAndDelete(server); isWaiting && c.queue.Shut(wire.Location{Connection: server}) != nil {
		c.queue.Works(server)
	}
}

// anyName is for questions about whatever can be in the root of a connection. Nothing has to have this name.
const anyName = "filebridge-check"

// moreLimit is how long a check waits for more than the news that the connection works.
const moreLimit = 15 * time.Second

// beside returns the connections that sign in to the same servers as a look at the root of this one: those on the way there, and those behind.
// For an encrypted folder, that is the way to the server below it, with all others that lead there. And rclone opens all parts of a union.
func (c *realCore) beside(known wire.Connection, root wire.Location) (before, behind []string, err error) {
	servers := []string{c.files.serverAt(root)}
	if policy.IsReadOnly(known.Type) && len(known.BuildsOn) > 0 {
		for _, at := range c.files.Covers(root, wire.Folder) {
			servers = append(servers, at.Connection)
			before = append(before, at.Connection)
		}
	}
	for _, server := range servers {
		way, err := c.Before(server)
		if err != nil {
			return nil, nil, err
		}
		others, err := c.Dependents(server)
		if err != nil {
			return nil, nil, err
		}
		before, behind = append(before, way...), append(behind, others...)
	}
	return before, behind, nil
}

// Check also says how things are deleted there, as far as somebody knows. It changes nothing at the server, and a
// connection that works does not fail because of that. To a server that only leads to others it signs in, because that has
// no folder that could be listed.
func (c *realCore) Check(ctx context.Context, id string) (wire.Check, error) {
	known, err := c.Get(id)
	if err != nil {
		return wire.Check{}, err // each more look into a locked store could be one more window that asks for a password
	}
	hasFiles := connection.HasFiles(known.Label, known.Type) == nil
	if hasFiles {
		if err := c.notInVolume(ctx, id, ""); err != nil {
			return wire.Check{}, err
		}
	}
	root := wire.Location{Connection: id}
	before, behind, err := c.beside(known, root)
	if err != nil {
		return wire.Check{}, err
	}
	// After a mount or a new password, the engine and the page ask at almost the same time.
	if err := c.queue.JustRefused(ctx, id, before, behind); err != nil {
		return wire.Check{}, err
	}
	if !hasFiles {
		err := c.runtime.UseSoon(ctx, id, func(context.Context, *rcl.Backend) error { return nil })
		return wire.Check{Complete: err == nil}, err
	}
	renewed, failed := c.queue.Renewed(root), c.queue.Past(id)
	check, err := c.Service.Check(ctx, id)
	at := wire.Location{Connection: id, Path: anyName}
	if p, err := c.files.Below(ctx, root, wire.Folder); err == nil {
		at.Path = c.runtime.Somewhere(p.Location) + anyName
	}
	if c.queue.Renewed(root) != renewed {
		return check, err // it can be about the password from before, and each more question would send the new one
	}
	isShut, below := c.queue.Shut(at) != nil, c.files.serverAt(at)
	c.closedRoots.Delete(below)
	switch code := wire.CodeOf(err); {
	case err == nil, code == wire.CodePathNotFound: // the second one is an answer to somebody who has signed in, as in hasRead
		if isShut || c.queue.IsAwaited(id) {
			c.queue.Works(id) // or what waits for this connection would go on waiting beside the news that it works
		}
	case code == wire.CodeRemoteDenied, code == wire.CodeRemoteError:
		if isShut {
			c.closedRoots.Store(below, true)
		}
	case ctx.Err() == nil, code == wire.CodeRemoteAuthFailed: // and not if the user did not wait for the answer
		failed(c.files.blame(at, err)) // or what uses this connection would look as if it worked
	}
	if err != nil {
		return check, err
	}
	server, p, err := c.serverOf(ctx, at)
	if err != nil { // a combine, where each part can have another way
		return check, nil
	}
	ctx, cancel := context.WithTimeout(ctx, moreLimit)
	defer cancel()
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
	case err == nil && (!listsBuckets(server) || p.Base != ""): // where each bucket can have another way
		check.Trash, check.Conditions = store.Way, c.files.Conditions(id, anyName)
		days := store.Days
		if !store.Date.IsZero() {
			if left := max(1, int(math.Ceil(time.Until(store.Date).Hours()/24))); days == nil || *days == 0 || left < *days {
				days = &left
			}
		}
		if store.Way == wire.WayVersions || days != nil && *days > 0 {
			check.Days = days
		}
		if store.Way == wire.WayCopy && store.Days == nil { // which is not the same as no rule
			check.Warnings = append(check.Warnings, "The rules of the bucket may delete what is in the trash, and nobody could read them (s3:GetLifecycleConfiguration).")
		}
	}
	return check, nil
}
