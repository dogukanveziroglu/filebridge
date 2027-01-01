package volume

import (
	"context"
	"database/sql"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file says how much of the room for files that were not sent yet is used. If it is full, programs get "No space left on device", and before that
// somebody has to hear it: everything can be paused, or a server can be away for days.

// roomEvery is how often somebody looks at the room while something is in it, and roomPause the shortest time between two looks. The disk can get full
// without us too.
const roomEvery, roomPause = time.Minute, 2 * time.Second

// Room returns it.
func (u *Unsent) Room(ctx context.Context) (wire.UnsentRoom, error) {
	with := u.service.cfg.Writing
	if with == nil {
		return wire.UnsentRoom{}, nil
	}
	var used, deleted int64
	var open []int64
	err := u.service.cfg.DB.Read(ctx, func(tx *sql.Tx) error {
		// What was deleted goes by itself when somebody needs its room.
		err := tx.QueryRow(`SELECT coalesce(sum(iif(n IN (SELECT whole FROM changes WHERE state = 'deleted'), 0, size)), 0),
			coalesce(sum(iif(n IN (SELECT whole FROM changes WHERE state = 'deleted'), size, 0)), 0) FROM versions`).Scan(&used, &deleted)
		if err != nil {
			return err
		}
		rows, err := tx.Query("SELECT n FROM versions WHERE size IS NULL") // a program is writing them
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n int64
			if err := rows.Scan(&n); err != nil {
				return err
			}
			open = append(open, n)
		}
		return rows.Err()
	})
	if err != nil {
		return wire.UnsentRoom{}, err
	}
	for _, n := range open {
		if f, err := with.Spool.Open(n); err == nil {
			used += f.Size()
			f.Close()
		}
	}
	is := wire.UnsentRoom{Used: used, Most: used + deleted + with.Spool.Room()}
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case used == 0 || used < is.Most/10*7:
		u.isLow = false
	case used >= is.Most/10*8:
		u.isLow = true
	}
	is.IsLow = u.isLow
	return is, nil
}

// SubscribeRoom calls changed when the room gets low, when another percent of it is used then, and when it is not low any more. The calls end with the
// service.
func (u *Unsent) SubscribeRoom(changed func(wire.UnsentRoom)) {
	go func() {
		running := u.service.running
		var last wire.UnsentRoom
		for running.Err() == nil {
			is, err := u.Room(running)
			percent := func(is wire.UnsentRoom) int64 { return is.Used * 100 / max(1, is.Most) } // as people see it
			if err == nil && (is.IsLow != last.IsLow || is.IsLow && percent(is) != percent(last)) {
				changed(is)
				last = is
			}
			var again <-chan time.Time // if nothing is in it, only a program can change that
			if is.Used > 0 || err != nil {
				again = time.After(roomEvery)
			}
			select {
			case <-running.Done():
				return
			case <-u.fills:
			case <-again:
			}
			select {
			case <-running.Done():
			case <-time.After(roomPause):
			}
		}
	}()
}
