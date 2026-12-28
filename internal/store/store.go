// Package store keeps connections and trusted server keys. See
// docs/design/engine.md, section 5, "Secrets at rest".
package store

import "time"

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
	ID        string            `json:"id"`
	Label     string            `json:"label"`
	Type      string            `json:"type"`
	Root      string            `json:"root"`
	Options   map[string]string `json:"options"`
	CreatedAt time.Time         `json:"created_at"`
}

// Jump returns the id of the connection through which the server of this one is reached, or "".
func (c Connection) Jump() string { return c.Options["jump"] }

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
	// Delete also removes the secrets of the connection from any backup copy. Like all
	// that follow, it returns not_found for an unknown id.
	Delete(id string) error
	// SetOptions gives options new values that come from the user.
	SetOptions(id string, options map[string]string) error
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
