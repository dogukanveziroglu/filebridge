package rcl

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/overview"
	"github.com/rclone/rclone/fs"
)

// Vaults are the connections that show a vault of Cryptomator. Nothing opens one here: internal/engine reads them, through the connection below.
type Vaults interface {
	List(ctx context.Context, at wire.Location) (wire.Listing, error)
	Stat(ctx context.Context, at wire.Location) (wire.Entry, error)
}

// installVault adds the provider to those of rclone, so that forms, the store and the redactor know its passphrase as every other one. It has to
// come before the guard.
func installVault() {
	fs.Register(&fs.RegInfo{
		Name:        policy.Vault,
		Description: "Vault of Cryptomator",
		NewFs:       newNoFiles, // see remote
		Overview:    new(overview.BackendConfig),
		Options: fs.Options{{
			Name:       "password",
			IsPassword: true,
			Default:    "",
			Help:       "Passphrase of the vault.\n\nWithout it, somebody has to type it after each start of filebridge.",
		}},
	})
}

// isVault reports whether a connection shows a vault.
func (r *Runtime) isVault(id string) bool {
	if r.Vaults == nil || id == wire.LocalID || r.isSpool(id) {
		return false
	}
	c, err := r.store.Connection(id)
	return err == nil && c.Type == policy.Vault
}

// LearnPassphrase tells the redactor about the passphrase of a vault.
func (r *Runtime) LearnPassphrase(passphrase string) { r.redactor.Add(passphrase) }
