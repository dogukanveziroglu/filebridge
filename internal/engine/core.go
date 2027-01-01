package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/drops"
	"github.com/dogukanveziroglu/filebridge/internal/edits"
	imported "github.com/dogukanveziroglu/filebridge/internal/imports"
	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/links"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/share"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/speed"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/walk"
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
	files   *through
	// versions is what files is made of, for what services have kept of a file. It gets places from through.Below.
	versions *transfer.Files
	volumes  *volume.Service
	links    *links.Service
	front    volume.Front
	walks    *walk.Service
	drops    *drops.Service
	edits    *edits.Service
	glances  *glances
	jobs     *jobs.Service
	sleeper  *sleeper
	uses     *uses
	contacts *contacts
	screens  *lastShown
	trusted  *trusted
	speeds   *speed.Service
	notices  *notices
	started  chan struct{} // closed when all of these are there, see signedIn
	// using makes sure that no connection is deleted or led somewhere else while a new transfer or a volume begins to use it.
	using sync.RWMutex
	// left is what the last engine has left behind, see volume.CleanUp.
	left map[string]volume.Leftover
	// closedRoots has the ids of connections at whose server the last check could not list the root, while something waits for them, see
	// hasRead.
	closedRoots sync.Map
	// warnings are about what programs have saved in volumes, see openSpool.
	warnings []string
}

// imports is a name for the embedded field, because connection.Service has the same one.
type imports = *imported.Service

// startCore starts rclone and then the queue, which goes on with its transfers at once. mounts is the file that says what a
// dead engine has mounted. own returns the places of the engine itself, which no transfer may touch. home is the folder that the user has
// chosen for all of them, or empty.
func startCore(cfg rcl.Config, home, stateDir, mounts string, own func() []string) (core, error) {
	c, err := startWithFront(newFront(cfg.Logger), cfg, home, stateDir, mounts, own)
	if err != nil {
		return nil, err // and no core at all, not even one that is nil
	}
	return c, nil
}

func startWithFront(front volume.Front, cfg rcl.Config, home, stateDir, mounts string, own func() []string) (*realCore, error) {
	c, shown := &realCore{front: front, glances: newGlances(), started: make(chan struct{})}, &shown{}
	cfg.MayOpen, cfg.Spool = shown.mayOpen, spoolFolder(stateDir)
	forRclone := cfg
	forRclone.Logger = slog.New(calmer{cfg.Logger.Handler()})
	var err error
	if c.runtime, err = rcl.Start(forRclone); err != nil {
		return nil, fmt.Errorf("cannot start rclone: %w", err)
	}
	if c.db, err = state.Open(stateDir); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.contacts, c.screens = newContacts(), openShown(stateDir)
	if c.uses, err = openUses(context.Background(), c.db); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	if c.trusted, err = openTrusted(context.Background(), c.db); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.runtime.Remember(c.trusted)
	if c.speeds, err = speed.Open(context.Background(), c.db, c.runtime.Pacer()); err != nil { // before the first step of the queue
		return nil, errors.Join(err, c.Close())
	}
	if c.notices, err = openNotices(context.Background(), c.db); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.runtime.SignedIn = c.signedIn
	c.runtime.Heard = c.contacts.heard
	files := transfer.New(c.runtime)
	c.versions = files
	onDisks := withDrives(files, c.runtime)
	ours := newOwnFiles(onDisks, cfg.Store, c.runtime, func() []string { return append(own(), cfg.Spool) }) // that can be a link to another disk
	ours.shown, ours.incoming, ours.open = shown, incomingFolder(home), openFolder(home)
	c.files = newThrough(ours, onDisks, c.runtime)
	c.files.vaults.table.Learn, c.runtime.Vaults = c.runtime.LearnPassphrase, c.files.vaults
	// Before the first step of the queue: whoever looks at the folder of a dead mount gets an error, or waits for another engine.
	if c.left, err = volume.CleanUp(context.Background(), c.db, mounts, c.front); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	unsent, warnings, err := openSpool(context.Background(), c.db, stateDir)
	if err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.warnings = warnings
	if c.links, err = links.Open(c.db, share.New(c.runtime), c.using.RLocker()); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	if c.queue, err = queue.Open(c.db, c.files, c.files, cfg.Logger); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.Service = connection.New(cfg.Store, runtimeOf{c.runtime}, catalog.Catalog{}, news{c.queue, c})
	c.Service.LastContact = c.contacts.of
	c.Service.MayOpen = func(file string) error {
		if err := shown.mayOpen(file); err != nil { // before any look at it
			return err
		}
		return ours.mayName(file)
	}
	c.Service.LastUsed, c.Service.Alone, c.Service.Names = c.uses.at, c.alone, rcl.Names{}
	c.Service.HasDrives, c.Service.Compared = c.runtime.HasDrives(), c.compared
	c.Service.Vaults = c.files.vaults.table
	c.Service.VaultNameLimit = c.files.vaults.newVaultLimit
	c.Service.CanWriteVault = func(id string) bool {
		return c.files.vaults.canRename(wire.Location{Connection: id})
	}
	c.volumes, err = shown.open(func() (*volume.Service, error) { return c.openVolumes(cfg.Logger, mounts, unsent) })
	if err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.walks = walk.New(walked{c.files, c.Service, &mountTable{}}, c.queue)
	if c.drops, err = c.openDrops(cfg.Logger, ours.incoming, stateDir); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	if c.edits, err = c.openEdits(cfg.Logger, unsent, ours.open, stateDir); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	if err = c.openJobs(cfg.Logger); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.sleeper = c.newSleeper(cfg.Logger)
	c.imports = imported.New(imported.Config{
		Store: cfg.Store, Connections: c.Service, Runtime: c.runtime, Catalog: catalog.Catalog{}, Redactor: cfg.Redactor, MayOpen: shown.mayOpen, MayBuildOn: c.mayBuildOnFolder,
		CheckStart: func(path string) error { return checkFolder("start", path) },
	})
	close(c.started)
	return c, nil
}

// Speeds returns the limits for the speed.
func (c *realCore) Speeds() api.Speeds { return c.speeds }

// Pauses is the pause for everything.
func (c *realCore) Pauses() api.Pauses { return c.queue }

// Notices are the settings of the notifications.
func (c *realCore) Notices() api.Notices { return c.notices }

// LastShown keeps what the screens have shown last.
func (c *realCore) LastShown() api.Shown { return c.screens }

// Contacts says which servers answer.
func (c *realCore) Contacts() api.Contacts { return c.contacts }

// news is the queue as the connections see it. The volumes have to hear of the same.
type news struct {
	*queue.Service
	core *realCore
}

// Changed implements connection.Queue.
func (n news) Changed(connection string, behind ...string) {
	for _, c := range append([]string{connection}, behind...) {
		n.core.closedRoots.Delete(c) // a list that began before the change proves nothing about the new password
		n.core.contacts.forget(c)
	}
	n.core.files.vaults.table.Changed()
	n.Service.Changed(connection, behind...)
	n.core.volumes.Changed(connection, behind...)
}

// Uses implements connection.Queue. What programs have saved or have open, the links and the files that a page is still handing over are not in the queue.
func (n news) Uses(ctx context.Context, connection string) (wire.Uses, error) {
	uses, err := n.Service.Uses(ctx, connection)
	if err != nil {
		return uses, err
	}
	uses.Transfers += n.core.drops.For(connection)
	if uses.Links, err = n.core.links.Count(ctx, connection); err != nil {
		return uses, err
	}
	if n.core.edits != nil {
		if uses.Edits, err = n.core.edits.Count(ctx, connection); err != nil {
			return uses, err
		}
	}
	uses.Unsent, err = n.core.volumes.Unsent().Count(ctx, connection)
	return uses, err // without the jobs, whose ids count too, see connection.Service.Compared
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

// Create refuses a folder that no connection can have, as Update does. And it builds none on a folder of the engine, or in one that shows a volume.
func (c *realCore) Create(ctx context.Context, n wire.NewConnection) (wire.Created, error) {
	if err := checkFolder("start", n.Start); err != nil {
		return wire.Created{}, err
	}
	n.BuildsOn = slices.Clone(n.BuildsOn)
	for i, r := range n.BuildsOn {
		var err error
		if n.BuildsOn[i], err = c.mayBuildOnFolder(ctx, r); err != nil {
			return wire.Created{}, err
		}
	}
	created, err := c.Service.Create(ctx, n)
	if err == nil && n.NewVault && c.queue != nil {
		c.queue.Works(created.ID) // an earlier check may have seen the pending connection while the last file was being written
	}
	return created, err
}

// Look is like Create for an encrypted folder.
func (c *realCore) Look(ctx context.Context, n wire.NewLook) (wire.Look, error) {
	if err := c.mayBuildOn(ctx, "path", n.Connection, n.Path); err != nil {
		return wire.Look{}, err
	}
	return c.Service.Look(ctx, n)
}

// mayBuildOnFolder is the same question for a folder of a new connection, also in an import. It returns a folder that was chosen in the built-in
// connection without the links on the way to it, so it stays the same one when somebody lets such a link lead somewhere else.
func (c *realCore) mayBuildOnFolder(ctx context.Context, at wire.Reference) (wire.Reference, error) {
	if err := c.mayBuildOn(ctx, "builds_on", at.Connection, at.Path); err != nil {
		return at, err
	}
	if at.Connection == wire.LocalID {
		at.Path = c.files.WithoutLinks(wire.Location{Connection: at.Connection, Path: at.Path}).Path
	}
	return at, nil
}

// mayBuildOn is that question. All other errors are for whoever asks next. field is that of the request.
func (c *realCore) mayBuildOn(ctx context.Context, field, connection, path string) error {
	if err, ok := errors.AsType[*wire.Error](c.files.check(ctx, wire.Location{Connection: connection, Path: path})); ok && err.Code == wire.CodeBadRequest {
		return wire.Errorf(wire.CodeOptionInvalid, "nothing can be built on %q: %s", path, err.Message).WithField(field)
	}
	return nil
}

// CreateDraft refuses the same folder.
func (c *realCore) CreateDraft(ctx context.Context, n wire.NewDraft) (wire.Draft, error) {
	if err := checkFolder("start", n.Start); err != nil {
		return wire.Draft{}, err
	}
	return c.Service.CreateDraft(ctx, n)
}

// Update refuses folders that no connection can have. The rules for them are those of rclone.
func (c *realCore) Update(ctx context.Context, id string, change wire.ConnectionChange) (wire.Connection, error) {
	if err := checkFolders(change); err != nil {
		return wire.Connection{}, err
	}
	return c.Service.Update(ctx, id, change)
}

// Copy is like Update.
func (c *realCore) Copy(ctx context.Context, id string, n wire.NewCopy) (wire.ConnectionCopy, error) {
	if err := checkFolders(n.ConnectionChange); err != nil {
		return wire.ConnectionCopy{}, err
	}
	made, err := c.Service.Copy(ctx, id, n)
	if err == nil {
		c.trusted.copy(made.Connection.ID, id)
	}
	return made, err
}

func checkFolders(change wire.ConnectionChange) error {
	if change.Start != nil {
		if err := checkFolder("start", *change.Start); err != nil {
			return err
		}
	}
	if change.DownloadTo != nil {
		return checkPath("download_to", strings.TrimPrefix(*change.DownloadTo, "/"))
	}
	return nil
}

// Trust also lets transfers go on that wait for the answer.
func (c *realCore) Trust(ctx context.Context, challengeID, decision string) error {
	err := c.Service.Trust(ctx, challengeID, decision)
	if err == nil {
		c.queue.Recheck()
		c.volumes.Changed("")
	}
	return err
}

// SignIn implements api.SignIns, also for a connection that is built on the one to the server.
func (c *realCore) SignIn(ctx context.Context, connection string) (wire.ServerSignIn, error) {
	return c.runtime.SignIn(ctx, c.files.serverAt(wire.Location{Connection: connection}))
}

func (c *realCore) SignInNow(ctx context.Context, id string) (wire.ServerSignIn, error) {
	return c.runtime.SignInNow(ctx, id)
}

func (c *realCore) AnswerSignIn(ctx context.Context, id string, a wire.SignInAnswer) (wire.ServerSignIn, error) {
	return c.runtime.AnswerSignIn(ctx, id, a)
}

func (c *realCore) EndSignIn(id string) error { return c.runtime.EndSignIn(id) }

// signedIn lets go on what has waited for a person at the sign-in to an SSH server. The queue begins before the rest of the engine is there, and
// a phone can ring by itself then.
func (c *realCore) signedIn(string) {
	select {
	case <-c.started:
	default:
		return
	}
	c.queue.SignedIn()
	c.volumes.Changed("")
}

// TakeOver also lets transfers go on that wait for the answer about a server key, which can have come
// with the import.
func (c *realCore) TakeOver(ctx context.Context, id string, choice wire.ImportChoice) (wire.Imported, error) {
	done, err := c.imports.TakeOver(ctx, id, choice)
	if err == nil {
		c.queue.Recheck()
		c.volumes.Changed("")
	}
	return done, err
}

func (c *realCore) Transfers() api.Transfers { return &transfers{c.queue, c, c.queue} }

func (c *realCore) StoreOpened() {
	c.queue.StoreOpened()
	c.volumes.StoreOpened()
}

// transfers is the queue for the API. The queue itself does not know the connections.
type transfers struct {
	*queue.Service
	core   *realCore
	behind behind
}

// behind are the calls of the queue that need a check first. Tests replace them.
type behind interface {
	Get(ctx context.Context, id string) (wire.Transfer, error)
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
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	if err := t.core.mayCreate(ctx, &n); err != nil {
		return wire.Transfer{}, err
	}
	made, err := t.core.uses.made(t.behind.Create(ctx, n))
	return made, t.ofRun(ctx, err)
}

// mayCreate has the checks of Create. The caller holds the lock using.
func (c *realCore) mayCreate(ctx context.Context, n *wire.NewTransfer) error {
	for _, source := range n.Sources {
		if err := checkPath("sources", source.Path); err != nil {
			return err
		}
	}
	if n.Target != nil {
		if err := checkPath("target", n.Target.Path); err != nil {
			return err
		}
	}
	if err := checkNames(*n); err != nil {
		return err
	}
	asking, cancel := context.WithTimeout(ctx, c.files.own.patience)
	defer cancel()
	if err := c.turn(asking, n); err != nil {
		return err
	}
	known := map[string]bool{}
	know := func(field, id string) error {
		if known[id] {
			return nil
		}
		connection, err := c.Get(id)
		if err == nil {
			err = checkFiles(field, connection)
		}
		known[id] = err == nil
		return err
	}
	for _, source := range n.Sources {
		if err := know("sources", source.Connection); err != nil {
			return err
		}
		if err := c.checkDrive(asking, "sources", source.Location, true); err != nil {
			return err
		}
	}
	if n.Target != nil {
		if err := know("target", n.Target.Connection); err != nil {
			return err
		}
		if err := c.checkDrive(asking, "target", *n.Target, false); err != nil {
			return err
		}
	}
	if err := c.mayGoTo(asking, *n); err != nil {
		return err
	}
	switch {
	case n.Operation == wire.OperationMove || n.Operation == wire.OperationDelete:
		return c.mayMove(asking, *n)
	case n.OnConflict == wire.Replace || n.OnConflict == wire.Update:
		return c.mayReplace(asking, *n)
	}
	return nil
}

// Retry implements api.Transfers. What has failed begins anew, so it is like a new transfer: no connection is built on a folder meanwhile that
// it takes away.
func (t *transfers) Retry(ctx context.Context, id string) (wire.Transfer, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	if err := t.isNoPart(ctx, id); err != nil {
		return wire.Transfer{}, err
	}
	again, err := t.Service.Retry(ctx, id)
	return again, t.ofRun(ctx, err)
}

// Restore implements api.Transfers. No connection is deleted while the new transfer begins to use it.
func (t *transfers) Restore(ctx context.Context, id string) (wire.Transfer, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	if err := t.isNoPart(ctx, id); err != nil {
		return wire.Transfer{}, err
	}
	made, err := t.core.uses.made(t.behind.Restore(ctx, id))
	return made, t.ofRun(ctx, err)
}

// RestoreTrash implements api.Transfers, like Restore.
func (t *transfers) RestoreTrash(ctx context.Context, ids []string) (wire.Transfer, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	made, err := t.core.uses.made(t.behind.RestoreTrash(ctx, ids))
	return made, t.ofRun(ctx, err)
}

// Trash refuses connections that do not exist: an empty list would say that nothing was deleted there.
// The list itself can also be read while the store is locked.
func (t *transfers) Trash(ctx context.Context, which wire.TrashFilter, cursor string) (wire.Trash, error) {
	t.core.using.RLock() // or the list could be empty because the connection is just being deleted
	defer t.core.using.RUnlock()
	if err := t.core.exists(which.Connection); err != nil {
		return wire.Trash{}, err
	}
	return t.behind.Trash(ctx, which, cursor)
}

// EraseTrash implements api.Transfers, with the checks of Restore and Trash.
func (t *transfers) EraseTrash(ctx context.Context, e wire.EraseTrash) (wire.Transfer, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	if e.All != nil {
		if err := t.core.exists(e.All.Connection); err != nil {
			return wire.Transfer{}, err
		}
	}
	made, err := t.core.uses.made(t.behind.EraseTrash(ctx, e))
	return made, t.ofRun(ctx, err)
}

// ForgetEntries implements api.Transfers, like EraseTrash.
func (t *transfers) ForgetEntries(ctx context.Context, f wire.ForgetTrash) (wire.ForgottenTrash, error) {
	t.core.using.RLock()
	defer t.core.using.RUnlock()
	if err := t.core.exists(f.Connection); err != nil {
		return wire.ForgottenTrash{}, err
	}
	return t.behind.ForgetEntries(ctx, f)
}

// exists returns not_found if there is certainly no such connection. Nil stands for all of them.
func (c *realCore) exists(connection *string) error {
	if connection == nil {
		return nil
	}
	if _, err := c.Get(*connection); wire.CodeOf(err) == wire.CodeNotFound {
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
// does one of which nobody knows where it is. A part of a run is not in the list, and the run still has to take its results.
func isWithoutProblem(t wire.Transfer) bool {
	return !strings.HasPrefix(t.Origin, wire.RunOrigin) && t.State == wire.TransferFinished && t.Files.Failed == 0 && len(t.Warnings) == 0 && (t.Originals == nil || t.Originals.Failed == 0 && t.Originals.Unclear == 0)
}

func (c *realCore) Warnings() []string {
	return slices.Concat(c.runtime.Warnings(), c.db.Warnings(), c.warnings, c.volumes.Warnings())
}

// Close stops the sign-ins, the walks, the drops, the edits, the runs, the volumes and the transfers first, so that they end in good order, and closes the
// database last. It also works if the start has failed half-way.
func (c *realCore) Close() error {
	within := func(limit time.Duration, end func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		return end(ctx)
	}
	limited := func(end func(context.Context) error) error { return within(stopLimit, end) }
	var errs []error
	if c.Service != nil {
		errs = append(errs, limited(c.CloseDrafts))
	}
	if c.speeds != nil {
		c.speeds.Close()
	}
	if c.sleeper != nil {
		c.sleeper.close()
	}
	if c.walks != nil {
		c.walks.Close()
	}
	if c.drops != nil {
		errs = append(errs, limited(c.drops.Close))
	}
	if c.edits != nil {
		errs = append(errs, limited(c.edits.Close))
	}
	if c.jobs != nil {
		errs = append(errs, limited(c.jobs.Close))
	}
	if c.volumes != nil {
		errs = append(errs, within(stopLimit+5*time.Second, c.volumes.Close)) // programs have 5 seconds to close what they write
	}
	if c.queue != nil {
		errs = append(errs, limited(c.queue.Close))
	}
	errs = append(errs, limited(c.runtime.Close))
	if c.uses != nil {
		c.uses.close()
	}
	if c.trusted != nil {
		c.trusted.close()
	}
	if c.db != nil {
		errs = append(errs, c.db.Close())
	}
	if c.files != nil {
		c.files.vaults.table.Close()
		c.files.own.close()
	}
	return errors.Join(errs...)
}
