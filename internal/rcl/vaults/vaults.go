// Package vaults presents a Cryptomator vault as a connection. Below can only read. Changes go through the separate Writes interface for one
// vault, including the steps that finish a new vault after an interruption. See docs/design/cryptomator.md.
package vaults

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// Type is that of a connection which shows a vault, and Passphrase its only option.
const (
	Type       = "cryptomator"
	Passphrase = "password"
)

// Below is how the connection is read in whose folder a vault is. Nothing in it changes anything at a server.
type Below interface {
	IsLink(ctx context.Context, at wire.Location) (bool, error)
	List(ctx context.Context, at wire.Location) (wire.Listing, error)
	Look(ctx context.Context, at wire.Location) (wire.Entry, error)
	// Whole reads a small file. It fails if there are more bytes than most.
	Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error)
	// Small reads files of a few bytes in one connection that nobody changes once they are there, with as few ways to the server as possible. What it
	// could not read is nil. The error is errors.ErrUnsupported if Whole is as good.
	Small(ctx context.Context, connection string, paths []string, most int64) ([][]byte, error)
	// AtOnce says how many of these calls can be on their way at the same time.
	AtOnce(at wire.Location) int
}

// Table has the vaults of all connections of a store. It is safe for concurrent use.
type Table struct {
	// Learn tells the redactor about a passphrase before anybody uses it.
	Learn func(passphrase string)
	// To returns how the steps of one vault change something at the connection below. Without it, nothing can be changed.
	To func(vault string) Writes

	store store.Store
	below Below
	now   func() time.Time // the clock of this computer

	mu  sync.Mutex
	all map[string]*vault // by the id of the connection
	// erases has the only place for whoever deletes folders in the trash of a vault for good, by where that is: two connections can show the same one. Each of
	// them searches the whole vault, finds folders gone that another one has just taken away, and leaves what the other one is about to leave.
	erases map[wire.Location]chan struct{}
}

// New returns the table for a store.
func New(s store.Store, below Below) *Table {
	return &Table{Learn: func(string) {}, store: s, below: below, now: time.Now, all: map[string]*vault{}, erases: map[wire.Location]chan struct{}{}}
}

// Is reports whether a connection shows a vault.
func Is(c store.Connection) bool { return c.Type == Type && len(c.BuildsOn) == 1 }

// vault is that of one connection, open or not.
type vault struct {
	turn chan struct{} // whoever opens it has the only place in it, because that takes a question to the server and 100 ms

	refused refusal // of whoever is in turn

	mu  sync.Mutex
	now *opened // nil: nobody has opened it, or somebody has locked it
}

// refusal is why the saved passphrase did not open the vault. Each try takes long, and a program can ask for a thousand files.
type refusal struct {
	of  [32]byte // the checksum of the saved passphrase
	at  time.Time
	err error
}

// Fresh is how long an answer about a folder is good. Somebody else can give it another name at any moment.
const Fresh = 10 * time.Second

func (t *Table) vaultOf(id string) *vault {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.all[id]
	if v == nil {
		v = &vault{turn: make(chan struct{}, 1)}
		t.all[id] = v
	}
	return v
}

func (t *Table) erasesIn(base wire.Location) chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	turn := t.erases[base]
	if turn == nil {
		turn = make(chan struct{}, 1)
		t.erases[base] = turn
	}
	return turn
}

func (v *vault) opened() *opened {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.now
}

// errLocked names the connection, because the vault can be another one than that of which somebody wants something: the one around it.
func errLocked(c store.Connection) error {
	err := wire.Errorf(wire.CodeLocked, "“%s” is locked. Unlock it with its passphrase, and everything that waits for it goes on.", c.Label)
	err.Details = &wire.Details{Connection: c.ID}
	return err
}

// hidden is an error for code, and not for people.
type hidden struct{ error }

func (hidden) Error() string   { return "" }
func (h hidden) Unwrap() error { return h.error }

// IsLocked reports whether somebody has to type the passphrase before anything in a vault can be read. It asks no server.
func (t *Table) IsLocked(c store.Connection) bool {
	return Is(c) && (len(c.Vault.Pending) != 0 || t.vaultOf(c.ID).opened() == nil && (c.Vault.Locked || c.Options[Passphrase] == ""))
}

// open returns the vault of a connection. With a passphrase in the store, it opens it if nobody has done that since the start of the engine.
func (t *Table) open(ctx context.Context, id string) (*opened, error) {
	c, err := t.store.Connection(id)
	if err != nil {
		return nil, err
	}
	v := t.vaultOf(id)
	if now := v.opened(); now != nil {
		return now, nil
	}
	if t.IsLocked(c) {
		return nil, errLocked(c)
	}
	leave, err := v.takes(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	if now := v.opened(); now != nil { // somebody else was quicker
		return now, nil
	}
	if c, err = t.store.Connection(id); err != nil {
		return nil, err
	}
	if t.IsLocked(c) {
		return nil, errLocked(c)
	}
	sum := sha256.Sum256([]byte(c.Options[Passphrase]))
	if v.refused.err != nil && v.refused.of == sum && time.Since(v.refused.at) < Fresh {
		return nil, v.refused.err
	}
	passphrase, err := obscure.Reveal(c.Options[Passphrase])
	if err != nil {
		return nil, wire.Errorf(wire.CodeOptionInvalid, "the passphrase that is saved for “%s” is damaged. Unlock it once more", c.Label)
	}
	now, err := t.unlock(ctx, c, passphrase)
	if err != nil {
		if wire.CodeOf(err) == wire.CodeWrongPassword || wire.CodeOf(err) == wire.CodeWrongVault {
			v.refused = refusal{of: sum, at: time.Now(), err: err}
		}
		return nil, err
	}
	v.refused = refusal{}
	v.set(now)
	return now, nil
}

// takes waits until nobody else opens or locks the vault.
func (v *vault) takes(ctx context.Context) (leave func(), err error) {
	select {
	case v.turn <- struct{}{}:
		return func() { <-v.turn }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// set takes the keys of before away from everybody who still reads with them.
func (v *vault) set(now *opened) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.now != nil && v.now != now {
		v.now.keys.Lock()
	}
	v.now = now
}

// stays reports whether the vault is open already, in the same folder. Then whoever reads in it goes on.
func (v *vault) stays(now *opened) bool {
	is := v.opened()
	return is != nil && is.base == now.base
}

// saved is the connection as it is now: somebody can have given it another label since the vault was opened.
func (o *opened) saved() store.Connection {
	if c, err := o.t.store.Connection(o.c.ID); err == nil {
		return c
	}
	return o.c
}

// Claims says what a folder claims to be, without a passphrase: ErrNoVault, or why filebridge cannot open it. at is the folder.
func (t *Table) Claims(ctx context.Context, at wire.Location) (cryptomator.Info, error) {
	info, err := cryptomator.Look(ctx, t.filesIn(at))
	return info, explain(err, at.Path)
}

// Try opens the vault in a folder for a connection that is not saved yet, and returns what has to be saved with it. Its keys are gone then.
func (t *Table) Try(ctx context.Context, at wire.Location, passphrase string) (saved store.Vault, info cryptomator.Info, err error) {
	t.Learn(passphrase)
	files, _, err := cryptomator.ReadKeyFiles(ctx, t.filesIn(at))
	var v *cryptomator.Vault
	if err == nil {
		v, err = cryptomator.OpenWith(ctx, files, passphrase)
	}
	if err != nil {
		return saved, info, explain(err, at.Path)
	}
	defer v.Lock()
	mark, err := v.Mark()
	return store.Vault{Mark: mark, Config: files.Config, Key: files.Key}, v.Info(), err
}

// Unlock opens the vault of a connection with a passphrase that somebody has typed. remember says whether the store keeps it from now on.
func (t *Table) Unlock(ctx context.Context, id, passphrase string, remember bool) error {
	return t.openWith(ctx, id, passphrase, remember, false)
}

// FinishNew is the only way to publish an unfinished vault. A normal unlock never creates files.
func (t *Table) FinishNew(ctx context.Context, id, passphrase string, remember bool) error {
	return t.openWith(ctx, id, passphrase, remember, true)
}

func (t *Table) openWith(ctx context.Context, id, passphrase string, remember, finish bool) error {
	c, err := t.store.Connection(id)
	if err != nil {
		return err
	}
	if !Is(c) {
		return wire.Errorf(wire.CodeBadRequest, "“%s” is no vault, so nothing can be unlocked there", c.Label)
	}
	t.Learn(passphrase)
	v := t.vaultOf(id)
	leave, err := v.takes(ctx)
	if err != nil {
		return err
	}
	defer leave()
	if c, err = t.store.Connection(id); err != nil {
		return err
	}
	var now *opened
	switch {
	case finish && len(c.Vault.Pending) == 0:
		return wire.Errorf(wire.CodeBadRequest, "this vault is already complete").WithField("finish_new")
	case finish:
		now, err = t.finishNew(ctx, c, passphrase)
	case len(c.Vault.Pending) != 0:
		return wire.Errorf(wire.CodeLocked, "creation of this vault was interrupted. Choose to finish creating it first").WithField("finish_new")
	default:
		now, err = t.unlock(ctx, c, passphrase)
	}
	if err != nil {
		if wire.CodeOf(err) == wire.CodeWrongPassword {
			err = wire.AboutField(err, Passphrase)
		}
		return err
	}
	saved := ""
	if remember {
		if saved, err = obscure.Obscure(passphrase); err != nil {
			now.keys.Lock()
			return err
		}
	}
	switch was, _ := obscure.Reveal(c.Options[Passphrase]); {
	case finish || was != passphrase && remember || !remember && c.Options[Passphrase] != "":
		expected := c.Vault.Mark
		err = t.store.Edit(id, nil, func(c *store.Connection) error {
			if finish && (len(c.Vault.Pending) == 0 || c.Vault.Mark != expected) {
				return errCreationChanged()
			}
			c.Vault.Locked, c.Vault.Pending, c.Vault.Confirmed = false, nil, 0
			if c.Options == nil {
				c.Options = map[string]string{}
			}
			if delete(c.Options, Passphrase); remember {
				c.Options[Passphrase] = saved
			}
			return nil
		})
	case c.Vault.Locked: // every morning, and the backup copy of the store stays as it is
		err = t.store.KeepVault(id, func(kept *store.Vault) { kept.Locked = false })
	}
	if err != nil {
		now.keys.Lock()
		return err
	}
	if v.refused = (refusal{}); v.stays(now) {
		now.keys.Lock()
	} else {
		v.set(now)
	}
	return nil
}

func (t *Table) forConnection(c store.Connection) *opened {
	base := wire.Location{Connection: c.BuildsOn[0].Connection, Path: c.BuildsOn[0].Path}
	return &opened{t: t, c: c, base: base, known: map[string]*child{}, homes: map[string]string{}, asks: map[string]*asking{}, trashes: map[string]string{}}
}

// unlock opens a vault with a passphrase, and keeps copies of its two files if they are new. If the server does not answer, the copies are enough:
// then the vault is open, and only what is in it waits.
func (t *Table) unlock(ctx context.Context, c store.Connection, passphrase string) (*opened, error) {
	o := t.forConnection(c)
	saved := cryptomator.KeyFiles{Config: c.Vault.Config, Key: c.Vault.Key}
	files, _, err := cryptomator.ReadKeyFiles(ctx, o.files())
	isAway := err != nil && ctx.Err() == nil && isOutage(err) && len(saved.Key) > 0
	if isAway {
		files, err = saved, nil
	}
	if err == nil {
		o.keys, err = cryptomator.OpenWith(ctx, files, passphrase)
	}
	switch {
	case errors.Is(err, cryptomator.ErrPassphrase):
		return nil, wire.Errorf(wire.CodeWrongPassword, "This is not the passphrase of “%s”.%s Nothing was changed.", c.Label, isChanged(c, files, passphrase))
	case errors.Is(err, cryptomator.ErrNoVault):
		return nil, o.errGone()
	case err != nil:
		return nil, o.about(explain(err, c.Label))
	}
	mark, err := o.keys.Mark()
	if err == nil && c.Vault.Mark != "" && mark != c.Vault.Mark {
		err = o.errOther()
	}
	if err == nil && !isAway && (!slices.Equal(files.Key, saved.Key) || !slices.Equal(files.Config, saved.Config) || c.Vault.Mark == "") {
		err = t.store.KeepVault(c.ID, func(kept *store.Vault) { kept.Mark, kept.Config, kept.Key = mark, files.Config, files.Key })
	}
	if err != nil {
		o.keys.Lock()
		return nil, err
	}
	return o, nil
}

// isChanged says so if the passphrase opens the copy from before, because then somebody has given the vault another one.
func isChanged(c store.Connection, now cryptomator.KeyFiles, passphrase string) string {
	if len(c.Vault.Key) == 0 || slices.Equal(c.Vault.Key, now.Key) {
		return ""
	}
	v, err := cryptomator.OpenWith(context.Background(), cryptomator.KeyFiles{Config: c.Vault.Config, Key: c.Vault.Key}, passphrase)
	if err != nil {
		return ""
	}
	v.Lock()
	return " It was until somebody has changed it, with an app or on another computer."
}

// Lock forgets the keys of a vault and everything that was read in it. It stays locked until somebody unlocks it, also in the next engine and
// if its passphrase is in the store. unmounted are the volumes that were taken away for that.
func (t *Table) Lock(ctx context.Context, id string, unmounted ...string) error {
	c, err := t.store.Connection(id)
	if err != nil {
		return err
	}
	if !Is(c) {
		return wire.Errorf(wire.CodeBadRequest, "“%s” is no vault, so it cannot be locked", c.Label)
	}
	v := t.vaultOf(id)
	leave, err := v.takes(ctx)
	if err != nil {
		return err
	}
	defer leave()
	if c, err = t.store.Connection(id); err != nil {
		return err
	}
	if !c.Vault.Locked || len(unmounted) > 0 {
		if err := t.store.KeepVault(id, func(kept *store.Vault) {
			kept.Locked, kept.Unmounted = true, append(kept.Unmounted, unmounted...)
		}); err != nil {
			return err
		}
	}
	v.set(nil)
	return nil
}

// Changed is for a connection that leads somewhere else now, or signs in in another way. What was read in vaults before that says nothing any more.
func (t *Table) Changed() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, v := range t.all {
		if o := v.opened(); o != nil {
			o.mu.Lock()
			clear(o.known)
			clear(o.homes)
			clear(o.trashes)
			o.size = 0
			o.mu.Unlock()
		}
	}
}

// Forget is for a connection that is gone.
func (t *Table) Forget(id string) {
	t.mu.Lock()
	v := t.all[id]
	delete(t.all, id)
	t.mu.Unlock()
	if v != nil {
		v.set(nil)
	}
}

// Close locks all vaults at the end of the engine, and writes nothing down.
func (t *Table) Close() {
	t.mu.Lock()
	all := t.all
	t.all = map[string]*vault{}
	t.mu.Unlock()
	for _, v := range all {
		v.set(nil)
	}
}

func isOutage(err error) bool {
	switch wire.CodeOf(err) {
	case wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout:
		return true
	}
	return false
}

// isOfServer reports whether an error is about the connection below and not about one thing there. To ask for the next one changes nothing then, and after
// some wrong passwords a server can lock an account.
func isOfServer(err error) bool {
	switch wire.CodeOf(err) {
	case wire.CodeRemoteAuthFailed, wire.CodeTrustRequired, wire.CodeCodeRequired, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault,
		wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreUninitialised, wire.CodeStoreDamaged, wire.CodeEngineStopping:
		return true
	}
	return isOutage(err)
}

func isMissing(err error) bool {
	return err != nil && (wire.CodeOf(err) == wire.CodePathNotFound || errors.Is(err, fs.ErrNotExist) || lens.IsUnseen(err))
}

// explain turns an error about the two files of a vault into one for people. folder is what they call it.
func explain(err error, folder string) error {
	if err == nil || errors.As(err, new(*wire.Error)) {
		return err
	}
	switch {
	case errors.Is(err, cryptomator.ErrNoVault):
		return wire.Errorf(wire.CodePathNotFound, "There is no vault of Cryptomator in “%s”: it has neither %s nor %s.%w", folder, cryptomator.ConfigFile, cryptomator.KeyFile, hidden{err})
	case errors.Is(err, cryptomator.ErrPassphrase):
		return wire.Errorf(wire.CodeWrongPassword, "This is not the passphrase of the vault in “%s”. Nothing was changed.%w", folder, hidden{err}).WithField(Passphrase)
	case errors.Is(err, cryptomator.ErrKeyElsewhere) && strings.Contains(err.Error(), "Hub"):
		return wire.Errorf(wire.CodeNotSupported, "The key of this vault is at a Cryptomator Hub, and filebridge cannot ask one yet. Open it with the app of Cryptomator.%w", hidden{err})
	case errors.Is(err, cryptomator.ErrFormat), errors.Is(err, cryptomator.ErrKeyElsewhere):
		return wire.Errorf(wire.CodeNotSupported, "filebridge cannot open the vault in “%s”: %s%w", folder, err.Error(), hidden{err})
	case errors.Is(err, cryptomator.ErrOtherKey), errors.Is(err, cryptomator.ErrDamaged):
		return wire.Errorf(wire.CodeRemoteError, "filebridge cannot open the vault in “%s”: %s%w", folder, err.Error(), hidden{err})
	}
	return err
}

// errOther is for another vault in the place of the one for which the connection was made.
func (o *opened) errOther() error {
	return wire.Errorf(wire.CodeWrongVault, "What is in the folder of “%s” now is another vault than the one for which it was made, so nothing is read there. If that is right, remove this connection and open the vault anew.", o.saved().Label)
}

func (o *opened) errGone() error {
	return wire.Errorf(wire.CodeWrongVault, "The vault of “%s” is not in its folder any more. Perhaps its disk is not there, or somebody has moved it. Put it back, and unlock it once more.", o.saved().Label)
}

// about says which connection an error of the one below is about.
func (o *opened) about(err error) error {
	return lens.Place{Location: wire.Location{Connection: o.base.Connection}, Asked: wire.Location{Connection: o.c.ID}}.Error(err)
}

// files are the small files of the vault.
func (o *opened) files() cryptomator.Files { return o.t.filesIn(o.base) }

func (t *Table) filesIn(at wire.Location) cryptomator.Files { return smallFiles{t.below, at} }

// smallFiles only reads.
type smallFiles struct {
	below Below
	base  wire.Location
}

var errReadsOnly = errors.New("filebridge only reads in vaults")

// Read asks in the quick way first, and only if that has no answer in the one that says why.
func (s smallFiles) Read(ctx context.Context, path string, most int64) ([]byte, error) {
	at := wire.Location{Connection: s.base.Connection, Path: join(s.base.Path, path)}
	quick, err := s.below.Small(ctx, at.Connection, []string{at.Path}, most)
	switch {
	case ctx.Err() != nil:
		return nil, context.Cause(ctx)
	case err == nil && quick[0] != nil:
		return quick[0], nil
	case err != nil && isOfServer(err):
		return nil, err
	}
	content, _, err := s.below.Whole(ctx, at, most)
	if isMissing(err) {
		return nil, missing{err}
	}
	return content, err
}

func (smallFiles) Create(context.Context, string, []byte) error          { return errReadsOnly }
func (smallFiles) Replace(context.Context, string, []byte, []byte) error { return errReadsOnly }
func (smallFiles) MakeFolder(context.Context, string) error              { return errReadsOnly }

// missing is also fs.ErrNotExist, as the package cryptomator wants it.
type missing struct{ error }

func (m missing) Unwrap() []error { return []error{m.error, fs.ErrNotExist} }

func join(folder, path string) string {
	switch {
	case folder == "":
		return path
	case path == "":
		return folder
	}
	return folder + "/" + path
}
