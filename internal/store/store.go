// Package store keeps connections and trusted server keys. See
// docs/design/engine.md, section 5, "Secrets at rest".
package store

import (
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// State says whether the store can be used. The values appear in GET /v1/engine.
type State string

// The store states.
const (
	Uninitialised State = "uninitialised"
	Ready         State = "ready"
	Locked        State = "locked"
	WrongKey      State = "wrong_key"
	Damaged       State = "damaged"
)

// Connection is a stored connection. Password options are in rclone's obscured
// form, exactly as rclone expects to read them.
type Connection struct {
	Details
	ID        string            `json:"id"`
	Label     string            `json:"label"`
	Type      string            `json:"type"`
	Root      string            `json:"root"`
	Options   map[string]string `json:"options"`
	CreatedAt time.Time         `json:"created_at"`
	// BuildsOn are the folders of other connections on which this one is built. Such a connection has no root of its own. They never change,
	// so a place in it means the same place for ever.
	BuildsOn []wire.Reference `json:"builds_on,omitzero"`
	// Settled says that something was written or opened with the password of an encrypted folder, or that the engine has made it. Then the
	// options never change again, see Store.Settle.
	Settled bool `json:"settled,omitzero"`
	// Vault is what is known about the vault of Cryptomator that a connection shows.
	Vault Vault `json:"vault,omitzero"`
	// Certificates are those that this computer does not trust and the user has accepted, for this connection alone and each at one address.
	Certificates []Certificate `json:"certificates,omitzero"`
}

// Vault is what is kept of a vault of Cryptomator. Whoever has the passphrase of the day opens the vault with the two files, also if the server is
// away or has lost them.
type Vault struct {
	// Mark is the same for two vaults with the same keys, and says nothing about the keys.
	Mark string `json:"mark,omitzero"`
	// Config and Key are the last vault.cryptomator and masterkey.cryptomator that have opened it. Config is empty in format 7.
	Config []byte `json:"config,omitzero"`
	Key    []byte `json:"key,omitzero"`
	// Pending is the encrypted root directory id until the last file of a new vault is confirmed.
	Pending []byte `json:"pending,omitzero"`
	// Confirmed counts the steps read back at the server. A retry must never rebuild the same vault on a disk that has gone away.
	Confirmed int `json:"confirmed,omitzero"`
	// Locked says that somebody has locked it, so it stays locked although its passphrase is in the options.
	Locked bool `json:"locked,omitzero"`
	// Unmounted are the volumes that were unmounted for that. They come back when somebody unlocks it, also in the next engine.
	Unmounted []string `json:"unmounted,omitzero"`
}

// Certificate is what a server with TLS has shown, and the user has accepted.
type Certificate struct {
	// Address is host:port as in TrustedKey.
	Address string `json:"address"`
	// Content is the certificate itself, in the form in which the server sends it.
	Content    []byte    `json:"content"`
	AcceptedAt time.Time `json:"accepted_at"`
}

// Jump returns the id of the connection through which the server of this one is reached, or "".
func (c Connection) Jump() string { return c.Options["jump"] }

// AsksOption says in the options that the SSH server of a connection wants something from a person at each sign-in, such as a one-time code. The
// engine finds that out and sets it. No form has it.
const AsksOption = "asks"

// Needs returns the ids of the connections without which this one leads nowhere, each once: that of Jump, and those on which it is built.
func (c Connection) Needs() []string {
	var ids []string
	if c.Jump() != "" {
		ids = append(ids, c.Jump())
	}
	for _, r := range c.BuildsOn {
		if !slices.Contains(ids, r.Connection) {
			ids = append(ids, r.Connection)
		}
	}
	return ids
}

// TrustedKey is an approved SSH server key.
type TrustedKey struct {
	// Address is host:port in lower case, with an IPv6 host in brackets. For a server
	// behind a proxy or another server, " via " and host:port of that one follow.
	Address string `json:"address"`
	// Type and Key are the second and third field of a known_hosts line.
	Type       string    `json:"type"`
	Key        string    `json:"key"`
	ApprovedAt time.Time `json:"approved_at"`
}

// Store is safe for concurrent use. Values passed in and out are copies. Every
// method except State and Close returns a store_* wire.Error when the state is not
// Ready. A change exists only after the method returned nil: a failed save returns
// store_save_failed and leaves the store as it was. If the disk does not even allow the way
// back, the message says that the change may be there after a restart.
type Store interface {
	State() State
	// Connections are sorted by label, then id.
	Connections() ([]Connection, error)
	// Connection returns a not_found wire.Error for an unknown id.
	Connection(id string) (Connection, error)
	// Add refuses an id that exists.
	Add(Connection) error
	// AddAll adds connections and trusted keys in one save: all of them are there afterwards, or
	// none. A key that is trusted for the same address already stays as it is.
	AddAll([]Connection, []TrustedKey) error
	// Delete also removes the secrets and the note of the connection from any backup copy, but not the password of one that is Settled:
	// perhaps nobody else has it. Like all that follow, it returns not_found for an unknown id.
	Delete(id string) error
	// Edit changes a connection as change says, and trusts the keys, all in one save. A key that is trusted for the same
	// address already stays as it is, and so do the id, BuildsOn and Settled. Another option for a connection that is Settled is
	// option_denied, and so it is for SetOption and DeleteOption. If change takes a secret or the text of a note away, the backup copy has
	// the connection as Delete leaves it. An error of change is returned, and nothing is saved. change must not use the store.
	Edit(id string, keys []TrustedKey, change func(*Connection) error) error
	// Settle notes for ever that the password of an encrypted folder stays. c is the connection as it was when somebody has tried its
	// password. If the store has other options by now, the error is changed, and nothing is noted.
	Settle(c Connection) error
	// KeepVault changes what is kept of the vault of a connection. It leaves the backup copy alone, so that locking a vault every evening does not
	// push out the useful version.
	KeepVault(id string, change func(*Vault)) error
	// SetOption is for values that rclone changes by itself, such as refreshed
	// tokens. It never creates a connection.
	SetOption(id, name, value string) error
	// DeleteOption returns nil when the option is not set.
	DeleteOption(id, name string) error
	TrustedKey(address string) (key TrustedKey, found bool, err error)
	// Trust adds a key or replaces the key of the same address.
	Trust(TrustedKey) error
	Close() error
}
