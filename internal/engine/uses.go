package engine

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// usedAgain is how old a time has to be before a new one takes its place. A window lists many folders in a minute.
const usedAgain = time.Minute

// uses knows when somebody has used each connection for the last time. Nothing depends on it, so nobody waits for the disk, and no error
// stops anybody: what could not be saved is lost at the next start.
type uses struct {
	db     *state.DB
	saving sync.WaitGroup

	mu      sync.Mutex
	last    map[string]time.Time // by the ids of the connections
	unsaved map[string]bool      // the ids whose time on the disk is another one
	gone    map[string]bool      // the ids of deleted connections, because the list of a slow server can come after that
	writing bool                 // somebody is saving them
	closed  bool
}

func openUses(ctx context.Context, db *state.DB) (*uses, error) {
	u := &uses{db: db, last: map[string]time.Time{}, unsaved: map[string]bool{}, gone: map[string]bool{}}
	return u, db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.Query("SELECT connection, used_at FROM connection_uses")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var at int64
			if err := rows.Scan(&id, &at); err != nil {
				return err
			}
			u.last[id] = time.UnixMilli(at).UTC()
		}
		return rows.Err()
	})
}

// at returns the time for a connection, or nil if nobody has used it.
func (u *uses) at(id string) *time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	if at, ok := u.last[id]; ok {
		return &at
	}
	return nil
}

// now notes that somebody uses connections.
func (u *uses) now(ids ...string) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, id := range ids {
		if id == wire.LocalID {
			continue
		}
		u.mu.Lock()
		// The clock of the computer can have been set back, and then the last time is in the future.
		if since := now.Sub(u.last[id]); u.gone[id] || since >= 0 && since < usedAgain {
			u.mu.Unlock()
			continue
		}
		u.last[id] = now
		u.save(id)
		u.mu.Unlock()
	}
}

// forget is for a connection that is deleted. No other one gets its id.
func (u *uses) forget(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gone[id] = true
	delete(u.last, id)
	u.save(id)
}

// save brings the time of a connection to the disk in the background. The caller holds mu.
func (u *uses) save(id string) {
	if u.closed {
		return
	}
	u.unsaved[id] = true
	if !u.writing {
		u.writing = true
		u.saving.Go(u.write)
	}
}

// write goes on until everything is saved. Only one does it at a time, or an older time could come last.
func (u *uses) write() {
	for {
		u.mu.Lock()
		times := make(map[string]time.Time, len(u.unsaved))
		for id := range u.unsaved {
			times[id] = u.last[id]
		}
		clear(u.unsaved)
		u.writing = len(times) > 0
		u.mu.Unlock()
		if len(times) == 0 {
			return
		}
		_ = u.db.WriteTogether(func(tx *sql.Tx) (err error) {
			for id, at := range times {
				if at.IsZero() {
					_, err = tx.Exec("DELETE FROM connection_uses WHERE connection = ?", id)
				} else {
					_, err = tx.Exec("INSERT OR REPLACE INTO connection_uses (connection, used_at) VALUES (?, ?)", id, at.UnixMilli())
				}
				if err != nil {
					return err
				}
			}
			return nil
		})
	}
}

// made notes the use of a connection by a new transfer, and passes on what its maker has returned.
func (u *uses) made(t wire.Transfer, err error) (wire.Transfer, error) {
	if err != nil {
		return t, err
	}
	seen := map[string]bool{}
	for _, at := range t.Sources {
		seen[at.Connection] = true
	}
	if t.Target != nil {
		seen[t.Target.Connection] = true
	}
	for id := range seen {
		u.now(id)
	}
	return t, nil
}

// close waits until everything is saved. What comes later, from a request that did not end in time, is not saved any more.
func (u *uses) close() {
	u.mu.Lock()
	u.closed = true
	u.mu.Unlock()
	u.saving.Wait()
}
