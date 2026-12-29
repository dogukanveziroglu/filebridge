package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/connection"
	imported "github.com/dogukanveziroglu/filebridge/internal/imports"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// realCore joins the packages behind the API.
type realCore struct {
	catalog.Catalog
	*connection.Service
	imports
	runtime *rcl.Runtime
	db      *state.DB
	queue   *queue.Service
	files   *ownFiles
	// using makes sure that no connection is deleted while a new transfer begins to use it.
	using sync.RWMutex
}

// imports is a name for the embedded field, because connection.Service has the same one.
type imports = *imported.Service

// startCore starts rclone and then the queue, which goes on with its transfers at once. own returns
// the places of the engine itself, which no transfer may touch.
func startCore(cfg rcl.Config, stateDir string, own func() []string) (core, error) {
	c := &realCore{}
	forRclone := cfg
	forRclone.Logger = slog.New(calmer{cfg.Logger.Handler()})
	var err error
	if c.runtime, err = rcl.Start(forRclone); err != nil {
		return nil, fmt.Errorf("cannot start rclone: %w", err)
	}
	if c.db, err = state.Open(stateDir); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.files = newOwnFiles(transfer.New(c.runtime), cfg.Store, c.runtime, own)
	if c.queue, err = queue.Open(c.db, c.files, cfg.Logger); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.Service = connection.New(cfg.Store, runtimeOf{c.runtime}, catalog.Catalog{}, c.queue)
	c.imports = imported.New(imported.Config{
		Store: cfg.Store, Connections: c.Service, Runtime: c.runtime, Catalog: catalog.Catalog{}, Redactor: cfg.Redactor,
	})
	return c, nil
}

// runtimeOf is rclone as the connections see it.
type runtimeOf struct{ *rcl.Runtime }

func (r runtimeOf) NewSetup(ctx context.Context, c store.Connection) (connection.Setup, error) {
	setup, err := r.Runtime.NewSetup(ctx, c)
	if err != nil {
		return nil, err
	}
	return setup, nil
}

func (r runtimeOf) SetupAgain(ctx context.Context, c store.Connection, typed map[string]string) (connection.Setup, error) {
	setup, err := r.Runtime.SetupAgain(ctx, c, typed)
	if err != nil {
		return nil, err
	}
	return setup, nil
}

// withoutSecrets returns the options that clients may see, which are those that hold no
// secret.
func withoutSecrets(c store.Connection) map[string]string {
	one := store.NewMemory()
	if err := one.Add(c); err != nil {
		return nil
	}
	view, err := connection.New(one, nil, catalog.Catalog{}, nil).Get(c.ID)
	if err != nil {
		return nil
	}
	options := make(map[string]string, len(view.Options))
	for name, option := range view.Options {
		if option.Value != "" {
			options[name] = option.Value
		}
	}
	return options
}

// Check signs in to a server that only leads to others, because it has no folder that could be listed.
func (c *realCore) Check(ctx context.Context, id string) (wire.Check, error) {
	if known, err := c.Get(id); err == nil && connection.HasFiles(known.Label, known.Type) != nil {
		err := c.runtime.UseSoon(ctx, id, func(context.Context, *rcl.Backend) error { return nil })
		return wire.Check{Complete: err == nil}, err
	}
	return c.Service.Check(ctx, id)
}

// Delete refuses while a transfer uses the connection.
func (c *realCore) Delete(id string, force bool) error {
	c.using.Lock()
	defer c.using.Unlock()
	return c.Service.Delete(id, force)
}

// Trust also lets transfers go on that wait for the answer.
func (c *realCore) Trust(ctx context.Context, challengeID, decision string) error {
	err := c.Service.Trust(ctx, challengeID, decision)
	if err == nil {
		c.queue.Recheck()
	}
	return err
}

// TakeOver also lets transfers go on that wait for the answer about a server key, which can have come
// with the import.
func (c *realCore) TakeOver(ctx context.Context, id string, choice wire.ImportChoice) (wire.Imported, error) {
	done, err := c.imports.TakeOver(ctx, id, choice)
	if err == nil {
		c.queue.Recheck()
	}
	return done, err
}

func (c *realCore) Transfers() api.Transfers { return &transfers{c.queue, c, c.queue} }

func (c *realCore) StoreOpened() { c.queue.StoreOpened() }

// transfers is the queue for the API. The queue itself does not know the connections.
type transfers struct {
	*queue.Service
	core   *realCore
	behind behind
}

// behind are the calls of the queue that need a check first. Tests replace them.
type behind interface {
	Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error)
	Restore(ctx context.Context, id string) (wire.Transfer, error)
	RestoreTrash(ctx context.Context, ids []string) (wire.Transfer, error)
	Trash(ctx context.Context, which wire.TrashFilter, cursor string) (wire.Trash, error)
	EraseTrash(ctx context.Context, e wire.EraseTrash) (wire.Transfer, error)
	ForgetEntries(ctx context.Context, f wire.ForgetTrash) (wire.ForgottenTrash, error)
}

// Create refuses paths that no server can have, connections that do not exist or have no files, and what must not be
// moved, replaced or deleted. It asks no server, and does not wait long for a disk, so the lock is short. With a
// locked store or a silent disk it can take a few seconds.
func (t *transfers) Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error) {
	for _, source := range n.Sources {
		if err := checkPath("sources", source.Path); err != nil {
			return wire.Transfer{}, err
		}
	}
	if n.Target != nil {
		if err := checkPath("target", n.Target.Path); err != nil {
			return wire.Transfer{}, err
		}
	}
	if err := checkNames(n); err != nil {
		return wire.Transfer{}, err
	}
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	connections := map[string]wire.Connection{}
	know := func(field, id string) (err error) {
		if _, known := connections[id]; !known {
			if connections[id], err = t.core.Get(id); err == nil {
				err = checkFiles(field, connections[id])
			}
		}
		return err
	}
	for _, source := range n.Sources {
		if err := know("sources", source.Connection); err != nil {
			return wire.Transfer{}, err
		}
	}
	if n.Target != nil {
		if err := know("target", n.Target.Connection); err != nil {
			return wire.Transfer{}, err
		}
	}
	var err error
	asking, cancel := context.WithTimeout(ctx, t.core.files.patience)
	defer cancel()
	switch {
	case n.Operation == wire.OperationMove || n.Operation == wire.OperationDelete:
		err = t.core.mayMove(asking, n, connections)
	case n.OnConflict == wire.Replace || n.OnConflict == wire.Update:
		err = t.core.mayReplace(asking, n)
	}
	if err != nil {
		return wire.Transfer{}, err
	}
	return t.behind.Create(ctx, n)
}

// Restore implements api.Transfers. No connection is deleted while the new transfer begins to use it.
func (t *transfers) Restore(ctx context.Context, id string) (wire.Transfer, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	return t.behind.Restore(ctx, id)
}

// RestoreTrash implements api.Transfers, like Restore.
func (t *transfers) RestoreTrash(ctx context.Context, ids []string) (wire.Transfer, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	return t.behind.RestoreTrash(ctx, ids)
}

// Trash refuses connections that do not exist: an empty list would say that nothing was deleted there.
// The list itself can also be read while the store is locked.
func (t *transfers) Trash(ctx context.Context, which wire.TrashFilter, cursor string) (wire.Trash, error) {
	t.core.using.RLock() // or the list could be empty because the connection is just being deleted
	defer t.core.using.RUnlock()
	if err := t.exists(which.Connection); err != nil {
		return wire.Trash{}, err
	}
	return t.behind.Trash(ctx, which, cursor)
}

// EraseTrash implements api.Transfers, with the checks of Restore and Trash.
func (t *transfers) EraseTrash(ctx context.Context, e wire.EraseTrash) (wire.Transfer, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	if e.All != nil {
		if err := t.exists(e.All.Connection); err != nil {
			return wire.Transfer{}, err
		}
	}
	return t.behind.EraseTrash(ctx, e)
}

// ForgetEntries implements api.Transfers, like EraseTrash.
func (t *transfers) ForgetEntries(ctx context.Context, f wire.ForgetTrash) (wire.ForgottenTrash, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	if err := t.exists(f.Connection); err != nil {
		return wire.ForgottenTrash{}, err
	}
	return t.behind.ForgetEntries(ctx, f)
}

// exists returns not_found if there is certainly no such connection. Nil stands for all of them.
func (t *transfers) exists(connection *string) error {
	if connection == nil {
		return nil
	}
	if _, err := t.core.Get(*connection); wire.CodeOf(err) == wire.CodeNotFound {
		return err
	}
	return nil
}

// Clear keeps what somebody may still have to look at.
func (t *transfers) Clear(ctx context.Context) (removed int, err error) {
	all, err := t.List(ctx)
	if err != nil {
		return 0, err
	}
	for _, one := range all {
		if !isWithoutProblem(one) {
			continue
		}
		switch err := t.Remove(ctx, one.ID); {
		case err == nil:
			removed++
		case wire.CodeOf(err) != wire.CodeNotFound: // somebody else may have been faster
			return removed, err
		}
	}
	return removed, nil
}

// isWithoutProblem is false for transfers with failures or warnings, and for those that have not ended or were
// cancelled. An original that has not gone as it was copied is no failed file, so it counts by itself, and so
// does one of which nobody knows where it is.
func isWithoutProblem(t wire.Transfer) bool {
	return t.State == wire.TransferFinished && t.Files.Failed == 0 && len(t.Warnings) == 0 && (t.Originals == nil || t.Originals.Failed == 0 && t.Originals.Unclear == 0)
}

func (c *realCore) Warnings() []string {
	return slices.Concat(c.runtime.Warnings(), c.db.Warnings())
}

// Close stops the sign-ins and the transfers first, so that they end in good order, and closes the database
// last. It also works if the start has failed half-way.
func (c *realCore) Close() error {
	limited := func(end func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(context.Background(), stopLimit)
		defer cancel()
		return end(ctx)
	}
	var errs []error
	if c.Service != nil {
		errs = append(errs, limited(c.CloseDrafts))
	}
	if c.queue != nil {
		errs = append(errs, limited(c.queue.Close))
	}
	errs = append(errs, limited(c.runtime.Close))
	if c.db != nil {
		errs = append(errs, c.db.Close())
	}
	return errors.Join(errs...)
}
