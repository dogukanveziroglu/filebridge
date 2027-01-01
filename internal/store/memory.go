package store

import (
	"cmp"
	"maps"
	"slices"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Memory is a Store that is always ready and loses everything when the process ends. By
// itself it is for tests only; Sealed keeps its content in one.
type Memory struct {
	mu          sync.RWMutex
	connections map[string]Connection
	keys        map[string]TrustedKey
}

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{
		connections: make(map[string]Connection),
		keys:        make(map[string]TrustedKey),
	}
}

// State implements Store.
func (m *Memory) State() State { return Ready }

// Connections implements Store.
func (m *Memory) Connections() ([]Connection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := make([]Connection, 0, len(m.connections))
	for _, c := range m.connections {
		list = append(list, copyConnection(c))
	}
	slices.SortFunc(list, func(a, b Connection) int {
		return cmp.Or(cmp.Compare(a.Label, b.Label), cmp.Compare(a.ID, b.ID))
	})
	return list, nil
}

// Connection implements Store.
func (m *Memory) Connection(id string) (Connection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.connections[id]
	if !ok {
		return Connection{}, notFound(id)
	}
	return copyConnection(c), nil
}

// Add implements Store.
func (m *Memory) Add(c Connection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.connections[c.ID]; ok {
		return wire.Errorf(wire.CodeInternal, "connection %q exists already", c.ID)
	}
	m.connections[c.ID] = copyConnection(c)
	return nil
}

// AddAll implements Store.
func (m *Memory) AddAll(connections []Connection, keys []TrustedKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	added := make(map[string]Connection, len(connections))
	for _, c := range connections {
		_, exists := m.connections[c.ID]
		if _, twice := added[c.ID]; exists || twice {
			return wire.Errorf(wire.CodeInternal, "connection %q exists already", c.ID)
		}
		added[c.ID] = copyConnection(c)
	}
	maps.Copy(m.connections, added)
	m.trustNew(keys)
	return nil
}

// trustNew adds the keys of addresses that have none. The caller holds mu.
func (m *Memory) trustNew(keys []TrustedKey) {
	for _, key := range keys {
		if _, trusted := m.keys[key.Address]; !trusted {
			m.keys[key.Address] = key
		}
	}
}

// Delete implements Store.
func (m *Memory) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.connections[id]; !ok {
		return notFound(id)
	}
	delete(m.connections, id)
	return nil
}

// Edit implements Store.
func (m *Memory) Edit(id string, keys []TrustedKey, change func(*Connection) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, ok := m.connections[id]
	if !ok {
		return notFound(id)
	}
	c := copyConnection(old)
	if err := change(&c); err != nil {
		return err
	}
	c.ID, c.BuildsOn, c.Settled = id, old.BuildsOn, old.Settled
	if c.Settled && !maps.Equal(c.Options, old.Options) {
		return errSettled(old)
	}
	m.connections[id] = copyConnection(c)
	m.trustNew(keys)
	return nil
}

func errSettled(c Connection) error {
	return wire.Errorf(wire.CodeOptionDenied, "The password of “%s” stays, because files were written or opened with it, or filebridge has made it. If the folder looks empty, its disk may not be there. For files with another password, add the folder once more.", c.Label)
}

// Settle implements Store.
func (m *Memory) Settle(c Connection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now, ok := m.connections[c.ID]
	switch {
	case !ok:
		return notFound(c.ID)
	case !maps.Equal(now.Options, c.Options):
		return wire.Errorf(wire.CodeChanged, "“%s” has another password by now", now.Label)
	}
	now.Settled = true
	m.connections[c.ID] = now
	return nil
}

// KeepVault implements Store.
func (m *Memory) KeepVault(id string, change func(*Vault)) error {
	return m.Edit(id, nil, func(c *Connection) error {
		change(&c.Vault)
		return nil
	})
}

// SetOption implements Store.
func (m *Memory) SetOption(id, name, value string) error {
	return m.Edit(id, nil, func(c *Connection) error {
		c.Options[name] = value
		return nil
	})
}

// DeleteOption implements Store.
func (m *Memory) DeleteOption(id, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.connections[id]
	if !ok {
		return notFound(id)
	}
	if _, isSet := c.Options[name]; isSet && c.Settled {
		return errSettled(c)
	}
	delete(c.Options, name)
	return nil
}

// TrustedKey implements Store.
func (m *Memory) TrustedKey(address string) (key TrustedKey, found bool, err error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	key, found = m.keys[address]
	return key, found, nil
}

// Trust implements Store.
func (m *Memory) Trust(key TrustedKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[key.Address] = key
	return nil
}

// Close implements Store. There is nothing to release.
func (m *Memory) Close() error { return nil }

func newContent(p payload) *Memory {
	m := NewMemory()
	for _, c := range p.Connections {
		m.connections[c.ID] = copyConnection(c)
	}
	for _, k := range p.TrustedKeys {
		m.keys[k.Address] = k
	}
	return m
}

func (m *Memory) payload() payload {
	connections, _ := m.Connections()
	m.mu.RLock()
	defer m.mu.RUnlock()
	return payload{Connections: connections, TrustedKeys: slices.Collect(maps.Values(m.keys))}
}

// version returns the oldest version of the file that says everything about the content.
func (m *Memory) version() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	version := withoutJumps
	for _, c := range m.connections {
		switch {
		case len(c.Vault.Pending) != 0 || c.Vault.Confirmed != 0:
			return withPendingVault
		case !c.Vault.isEmpty():
			version = max(version, withVaults)
		case len(c.Certificates) > 0:
			version = max(version, withCertificates)
		case len(c.BuildsOn) > 0 || c.Settled:
			version = max(version, withLenses)
		case !c.Details.isEmpty():
			version = max(version, withDetails)
		case c.Jump() != "":
			version = max(version, withJumps)
		}
	}
	return version
}

func (v Vault) isEmpty() bool {
	return v.Mark == "" && len(v.Config)+len(v.Key)+len(v.Pending) == 0 && v.Confirmed == 0 && !v.Locked && len(v.Unmounted) == 0
}

func (m *Memory) clone() *Memory { return newContent(m.payload()) }

// copyConnection returns c with its own details, its own references and its own option map, which is never nil.
func copyConnection(c Connection) Connection {
	options := make(map[string]string, len(c.Options))
	maps.Copy(options, c.Options)
	c.Options, c.Details = options, copyDetails(c.Details)
	if c.BuildsOn = slices.Clone(c.BuildsOn); len(c.BuildsOn) == 0 {
		c.BuildsOn = nil // as in copyDetails
	}
	if c.Certificates = slices.Clone(c.Certificates); len(c.Certificates) == 0 {
		c.Certificates = nil
	}
	c.Vault = copyVault(c.Vault)
	return c
}

func copyVault(v Vault) Vault {
	if v.Config = slices.Clone(v.Config); len(v.Config) == 0 {
		v.Config = nil
	}
	if v.Key = slices.Clone(v.Key); len(v.Key) == 0 {
		v.Key = nil
	}
	if v.Pending = slices.Clone(v.Pending); len(v.Pending) == 0 {
		v.Pending = nil
	}
	if v.Unmounted = slices.Clone(v.Unmounted); len(v.Unmounted) == 0 {
		v.Unmounted = nil
	}
	return v
}

func notFound(id string) error {
	return wire.Errorf(wire.CodeNotFound, "no connection has the id %q", id)
}
