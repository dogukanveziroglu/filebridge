package connection

import (
	"context"
	"errors"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about connections that show a vault of Cryptomator. Unlike the password of an encrypted folder, its passphrase proves itself: nothing
// has to be read but the two key files. See docs/design/cryptomator.md, "The passphrase".

// Vaults is what this package needs from vaults.Table.
type Vaults interface {
	Claims(ctx context.Context, folder wire.Location) (cryptomator.Info, error)
	Try(ctx context.Context, folder wire.Location, passphrase string) (saved store.Vault, info cryptomator.Info, err error)
	Unlock(ctx context.Context, id, passphrase string, remember bool) error
	IsLocked(c store.Connection) bool
	PrepareNew(ctx context.Context, at wire.Location, passphrase string, longest int) (store.Vault, error)
	FinishNew(ctx context.Context, id, passphrase string, remember bool) error
}

// newVault reserves an empty folder and saves the exact key files before the first write. No network call holds the connection lock.
func (s *Service) newVault(ctx context.Context, c store.Connection, remember bool) (wire.Created, error) {
	passphrase := c.Options[passwordOption]
	if isShort(passphrase) {
		return wire.Created{}, wire.Errorf(wire.CodeOptionInvalid, "the passphrase of a new vault needs at least %d characters", shortest).WithField(passwordOption)
	}
	if s.Vaults == nil || s.VaultNameLimit == nil {
		return wire.Created{}, wire.Errorf(wire.CodeCannotWrite, "this engine cannot create a vault")
	}
	on := c.BuildsOn[0]
	at := wire.Location{Connection: on.Connection, Path: on.Path}
	where := s.where(store.Connection{Type: c.Type, BuildsOn: c.BuildsOn})
	if err := s.freeOf(c.BuildsOn, true)(); err != nil {
		return wire.Created{}, err
	}
	limit, err := s.VaultNameLimit(ctx, at)
	if err != nil {
		return wire.Created{}, err
	}
	c.Options = map[string]string{}
	if c.Vault, err = s.Vaults.PrepareNew(ctx, at, passphrase, limit); err != nil {
		return wire.Created{}, err
	}
	if err := s.add(&c, true, where); err != nil {
		return wire.Created{}, err
	}
	if err := s.FinishVault(ctx, c.ID, passphrase, remember); err != nil {
		problem := wire.Errorf(wire.CodeOf(err), "Creation of “%s” (%s) was interrupted. Open this connection to finish creating it. %w", c.Label, c.ID, err)
		problem.Details = &wire.Details{Connection: c.ID}
		return wire.Created{}, problem
	}
	saved, err := s.store.Connection(c.ID)
	if err != nil {
		return wire.Created{}, err
	}
	backup, err := vaultRecovery(saved.Vault)
	if err != nil {
		return wire.Created{}, err
	}
	return wire.Created{Connection: s.withUsers(s.view(saved)), Recovery: &backup}, nil
}

// FinishVault only resumes a connection whose creation plan is in the store. Keep the reservation while the server is working.
func (s *Service) FinishVault(ctx context.Context, id, passphrase string, remember bool) error {
	s.saving.Lock()
	if s.making[id] {
		s.saving.Unlock()
		return wire.Errorf(wire.CodeInUse, "filebridge is already creating this vault")
	}
	if s.making == nil {
		s.making = map[string]bool{}
	}
	s.making[id] = true
	s.saving.Unlock()
	defer func() {
		s.saving.Lock()
		delete(s.making, id)
		s.saving.Unlock()
	}()
	c, err := s.store.Connection(id)
	if err != nil {
		return err
	}
	if c.Type != policy.Vault || len(c.Vault.Pending) == 0 || len(c.BuildsOn) != 1 {
		return wire.Errorf(wire.CodeBadRequest, "there is no unfinished vault for this connection").WithField("finish_new")
	}
	if s.CanWriteVault == nil || !s.CanWriteVault(id) {
		return wire.Errorf(wire.CodeCannotWrite, "this connection cannot create a vault")
	}
	return s.Vaults.FinishNew(ctx, id, passphrase, remember)
}

// createVault saves a connection to a vault that is there, once its passphrase has opened it.
func (s *Service) createVault(ctx context.Context, c store.Connection, remember bool) (wire.Created, error) {
	none, folder := wire.Created{}, wire.Location{Connection: c.BuildsOn[0].Connection, Path: c.BuildsOn[0].Path}
	passphrase := c.Options[passwordOption]
	if passphrase == "" {
		return none, wire.Errorf(wire.CodeOptionInvalid, "Type the passphrase of the vault.").WithField(passwordOption)
	}
	if s.Vaults == nil {
		return none, wire.Errorf(wire.CodeInternal, "nobody here can open a vault")
	}
	saved, _, err := s.Vaults.Try(ctx, folder, passphrase)
	if err != nil {
		return none, err
	}
	c.Vault = saved
	if c.Options = map[string]string{}; remember {
		if c.Options, err = s.runtime.Obscure(c.Type, map[string]string{passwordOption: passphrase}); err != nil {
			return none, err
		}
	}
	if err := s.add(&c, false, ""); err != nil {
		return none, err
	}
	// So it is open now. If the server has gone away in this moment, the first use of it says so.
	if err := s.Vaults.Unlock(ctx, c.ID, passphrase, remember); err != nil && !remember {
		return none, errors.Join(err, s.store.Delete(c.ID)) // or somebody would have to find out why it is locked
	}
	return wire.Created{Connection: s.withUsers(s.view(c))}, nil
}

// lookAtVault says whether a folder is a vault. isOne is false if it is none, or if nobody can tell: then the look for an encrypted folder says why.
func (s *Service) lookAtVault(ctx context.Context, n wire.NewLook) (look wire.Look, isOne bool, err error) {
	if s.Vaults == nil {
		return look, false, nil
	}
	info, err := s.Vaults.Claims(ctx, wire.Location{Connection: n.Connection, Path: n.Path})
	switch code := wire.CodeOf(err); {
	case err == nil:
		return wire.Look{State: wire.LookVault, Format: info.Format}, true, nil
	case errors.Is(err, cryptomator.ErrNoVault), code != wire.CodeNotSupported && !errors.Is(err, cryptomator.ErrDamaged):
		return look, false, nil
	}
	return look, true, err
}

// isInVault reports whether the files of a connection are in a vault, also with others in between.
func (s *Service) isInVault(c store.Connection, depth int) bool {
	return c.Type == policy.Vault || policy.IsLens(c.Type) && depth <= lens.Most && slices.ContainsFunc(c.BuildsOn, func(r wire.Reference) bool {
		base, err := s.onTheWay(r.Connection, nil)
		return err == nil && s.isInVault(base, depth+1)
	})
}
