package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"maps"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
)

// trusted remembers the servers whose certificate this computer has trusted, see rcl.TrustedServers. It is not the last use of a connection: a
// transfer that has never reached its server counts as one, and says nothing about a certificate.
//
// As with uses, nobody waits for the disk, and what could not be saved is noted again in the next engine.
type trusted struct {
	db     *state.DB
	saving sync.WaitGroup

	mu     sync.Mutex
	keys   map[trustedAt]string
	saved  map[trustedAt]time.Time // when, in this engine
	late   map[trustedAt]bool      // those whose key on the disk is another one
	gone   map[string]bool         // as in uses
	closed bool
}

// trustedAt is a server as one connection leads there.
type trustedAt struct{ connection, server string }

// serverAt hides the address, which is a part of the options of a connection. Those are encrypted on the disk, and the database is not.
func serverAt(connection, address string) trustedAt {
	sum := sha256.Sum256([]byte(address))
	return trustedAt{connection, hex.EncodeToString(sum[:])}
}

func openTrusted(ctx context.Context, db *state.DB) (*trusted, error) {
	t := &trusted{db: db, keys: map[trustedAt]string{}, saved: map[trustedAt]time.Time{}, late: map[trustedAt]bool{}, gone: map[string]bool{}}
	return t, db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.Query("SELECT connection, server, key FROM trusted_servers")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var at trustedAt
			var key string
			if err := rows.Scan(&at.connection, &at.server, &key); err != nil {
				return err
			}
			t.keys[at] = key
		}
		return rows.Err()
	})
}

// KeyAt implements rcl.TrustedServers.
func (t *trusted) KeyAt(connection, address string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.keys[serverAt(connection, address)]
}

// Trusts implements rcl.TrustedServers.
func (t *trusted) Trusts(connection, address, key string) (isNews bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	at := serverAt(connection, address)
	before := t.keys[at]
	if t.gone[connection] || before == key {
		return false
	}
	t.keys[at] = key
	// Many computers with a key each can answer at one address, in turn. Nobody writes to the disk for each answer of theirs.
	if before == "" || time.Since(t.saved[at]) >= usedAgain {
		t.save(at)
	} else {
		t.late[at] = true
	}
	return before == ""
}

// copy is for a connection that was made from another one, and leads to the same servers.
func (t *trusted) copy(to, from string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for at, key := range maps.Clone(t.keys) {
		if at.connection == from {
			at.connection = to
			t.keys[at] = key
			t.save(at)
		}
	}
}

// forget is for a connection that is deleted.
func (t *trusted) forget(connection string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gone[connection] = true
	for at := range t.keys {
		if at.connection == connection {
			delete(t.keys, at)
			t.save(at)
		}
	}
}

// save brings one of them to the disk in the background. The caller holds mu.
func (t *trusted) save(at trustedAt) {
	if t.closed {
		return
	}
	t.saved[at] = time.Now()
	delete(t.late, at)
	t.saving.Go(func() {
		_ = t.db.WriteTogether(func(tx *sql.Tx) error {
			t.mu.Lock()
			key := t.keys[at] // that of now, because an older one can come last
			t.mu.Unlock()
			if key == "" {
				_, err := tx.Exec("DELETE FROM trusted_servers WHERE connection = ? AND server = ?", at.connection, at.server)
				return err
			}
			_, err := tx.Exec("INSERT OR REPLACE INTO trusted_servers (connection, server, key) VALUES (?, ?, ?)", at.connection, at.server, key)
			return err
		})
	})
}

// close waits until everything is saved.
func (t *trusted) close() {
	t.mu.Lock()
	for at := range maps.Clone(t.late) {
		t.save(at)
	}
	t.closed = true
	t.mu.Unlock()
	t.saving.Wait()
}
