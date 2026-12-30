package changes

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for what people do with a change, and for the start of the engine.

// Retry lets the queue send what has failed, was not whole or was deleted, at the place where it was or at another one. isForced says
// that the folder at the server is the right one. exists: another change has the place. ErrSending: the queue is at it already.
func Retry(tx *sql.Tx, change int64, to *wire.Location, ignoreCase, isForced bool, now time.Time) error {
	c, err := Get(tx, change)
	if err != nil {
		return err
	}
	if c.Whole == 0 || c.State == wire.ChangeKept {
		return wire.Errorf(wire.CodeBadRequest, "nothing of %q waits to be sent", c.At.Path)
	}
	if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
		return orSending(err)
	}
	if to != nil && *to != c.At {
		c.At, c.IgnoreCase, c.Base, c.Neighbours = *to, ignoreCase, nil, nil
	}
	if err := isFree(tx, c.At, c.IgnoreCase, c.N); err != nil {
		return err
	}
	if err := forgetItem(tx, c.N); err != nil {
		return err
	}
	c.waits(now)
	c.Due, c.IsForced, c.Error, c.Item, c.LeftAt = now, isForced, nil, 0, time.Time{}
	return save(tx, c)
}

// Hurry lets the queue send a change without waiting for a moment, or for the next version that is being written.
func Hurry(tx *sql.Tx, change int64) error {
	return exec(tx, "UPDATE changes SET due = 0 WHERE n = ? AND state = 'settling'", change)
}

// Copied makes a whole version of a file that Reserve has given a number, and that has a copy of what is being written, for a program that
// never closes. The writers go on. exists: another version waits by now, and the copy is not needed.
func Copied(tx *sql.Tx, change int64, v Version, now time.Time) error {
	c, err := Get(tx, change)
	switch {
	case err != nil:
		return err
	case !c.HasPlace(), c.State == wire.ChangeKept:
		return errGone
	case c.Whole != 0:
		return wire.Errorf(wire.CodeExists, "a version of %q waits already", c.At.Path)
	}
	if err := v.save(tx); err != nil {
		return err
	}
	since := c.Began()
	c.waits(now)
	c.Whole, c.Error = v.N, nil
	c.Since, c.Due = since, time.Time{}
	return save(tx, c)
}

// GiveUp forgets a change. changed: it has another version than the user has seen. in_use: a program is writing to it. ErrSending: the
// queue is just sending it.
func GiveUp(tx *sql.Tx, change, version int64) (gone []int64, err error) {
	c, err := Get(tx, change)
	switch {
	case err != nil:
		return nil, err
	case c.Next != 0:
		return nil, wire.Errorf(wire.CodeInUse, "a program is writing to %q; close the file first", c.At.Path)
	case c.Whole != version || version == 0:
		return nil, wire.Errorf(wire.CodeChanged, "%q was saved again since you have looked", c.At.Path)
	}
	if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
		return nil, orSending(err)
	}
	if err := forgetItem(tx, c.N); err != nil {
		return nil, err
	}
	if err := exec(tx, "DELETE FROM changes WHERE n = ?", c.N); err != nil {
		return nil, err
	}
	return drop(tx, c.Whole, c.Fetched)
}

// Step is what the queue does with a change.
type Step struct {
	Transfer   string // the id of the transfer with its item, or ""
	IsAtWork   bool
	IsComplete bool               // the server has all of the copy, which only waits for its name
	Reason     *wire.ErrorPayload // why the last try has failed, or what it waits for
}

const stepOf = `SELECT transfers.id, items.error, items.how = 'copy' AND EXISTS (SELECT 1 FROM uploads WHERE item = items.n AND receipt IS NOT NULL)
	FROM items JOIN transfers ON transfers.n = items.transfer
	WHERE items.change = ? AND (items.how = 'copy' AND items.state <> 'done' OR items.n = ?) ORDER BY items.n DESC LIMIT 1`

// StepOf returns what the queue does with a change, or has done with it, if that was a deletion.
func StepOf(tx *sql.Tx, c Change) (s Step, err error) {
	if s.IsAtWork, err = isAtWork(tx, c.N); err != nil {
		return s, err
	}
	var reason sql.NullString
	err = tx.QueryRow(stepOf, c.N, c.Item).Scan(&s.Transfer, &reason, &s.IsComplete)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err == nil && reason.Valid {
		s.Reason = new(wire.ErrorPayload)
		err = damaged(json.Unmarshal([]byte(reason.String), s.Reason))
	}
	return s, err
}

// LostText is how the error of a change ends whose content is not in the spool. What waited to be sent waits again as soon as Recover finds it.
const LostText = "is not on this computer any more: something has deleted it in the folder of filebridge, or the disk with that folder is not connected. If the folder spool is on another disk, connect that one and start filebridge again. What was saved while that disk was missing is in the folder that the disk covers"

// IsLost reports whether Recover has not found the content of a change.
func (c Change) IsLost() bool { return c.Error != nil && strings.HasSuffix(c.Error.Message, LostText) }

func (c Change) lostReason() *wire.ErrorPayload {
	return &wire.ErrorPayload{Code: wire.CodeInternal, Message: fmt.Sprintf("the content of %q %s", c.At.Path, LostText)}
}

// Recover is for the start of the engine, before the queue and the volumes. What was being written is interrupted, because it can be only
// a part, and what nobody has written to goes. look says what the spool has under a number, with the size -1 if it cannot tell, as for
// what was being written if the whole spool is missing: nobody knows then whether its file was made. What was
// being written has to be on the disk then: until now, only what was closed is safe from a failure of the power. rows are all files that
// are needed, and last is the highest number that was ever given out, both for Spool.Tidy.
//
// What the spool does not have can be there again at the next start, if its disk was missing. So nothing of it is forgotten, and what
// waited to be sent waits again then.
func Recover(tx *sql.Tx, look func(n int64) (size int64, at time.Time, ok bool), now time.Time) (rows []int64, last int64, err error) {
	all, err := All(tx)
	if err != nil {
		return nil, 0, err
	}
	for _, c := range all {
		if c.Next != 0 {
			v, err := VersionOf(tx, c.Next)
			if err != nil {
				return nil, 0, err
			}
			var why *wire.ErrorPayload
			size, at, ok := look(c.Next)
			switch {
			case ok && size < 0:
			case ok:
				v.Size, v.MTime = size, at
				err = v.save(tx)
			case v.ClosedAt == nil: // the engine has ended before it could make the file
				_, err = NotBegun(tx, c.N, c.Next)
			default:
				why = c.lostReason()
			}
			if err == nil {
				_, _, err = Broken(tx, c.N, wire.ChangeInterrupted, why, now)
			}
			if err != nil {
				return nil, 0, err
			}
		}
		if c.Whole != 0 {
			size, at, ok := look(c.Whole)
			v, err := VersionOf(tx, c.Whole)
			switch {
			case err != nil:
			case !ok:
				err = exec(tx, "UPDATE changes SET state = iif(?, 'failed', state), error = ? WHERE n = ?", c.HasPlace() && c.State != wire.ChangeKept, packReason(c.lostReason()), c.N)
			case c.IsLost():
				err = exec(tx, "UPDATE changes SET state = iif(state = 'failed', 'settling', state), due = 0, error = NULL WHERE n = ?", c.N)
			}
			// What was never whole has as much as is on the disk: after a failure of the power that can be less than a program has written.
			if err == nil && ok && size >= 0 && (v.Size < 0 || v.ClosedAt == nil && v.Size != size) {
				v.Size, v.MTime = size, at
				err = v.save(tx)
			}
			if err != nil {
				return nil, 0, err
			}
		}
		if _, err := Left(tx, c.N); err != nil {
			return nil, 0, err
		}
	}
	// The engine can have ended between the end of an upload and what a program wanted with the file then.
	err = exec(tx, `UPDATE changes SET state = 'settling', due = 0 WHERE state = 'queued' AND NOT EXISTS (SELECT 1 FROM items
		WHERE change = changes.n AND how = 'copy' AND items.state IN ('queued', 'copying', 'committing'))`)
	if err != nil {
		return nil, 0, err
	}
	err = exec(tx, `DELETE FROM versions WHERE n NOT IN (SELECT fetched FROM changes UNION ALL SELECT whole FROM changes UNION ALL SELECT next FROM changes
		UNION ALL SELECT version FROM uploads WHERE step = 'copy')`)
	if err != nil {
		return nil, 0, err
	}
	if last, err = Last(tx); err == nil {
		rows, err = list(tx, func(row scanner) (n int64, err error) { return n, row.Scan(&n) }, "SELECT n FROM versions ORDER BY n")
	}
	return rows, last, err
}

// Expired forgets what was deleted before a time.
func Expired(tx *sql.Tx, before time.Time) (gone []int64, err error) {
	all, err := find(tx, "state = 'deleted' AND left_at < ?", millis(before))
	if err != nil {
		return nil, err
	}
	return forget(tx, all)
}

// Oldest forgets what was deleted first, until the spool has as many bytes more as are missing. frees says how many a file of the spool
// gives back, see Spool.Frees. If all of it together is not enough, nothing goes, because that would help nobody, and gone is empty.
func Oldest(tx *sql.Tx, missing int64, frees func(n int64) int64) (gone []int64, err error) {
	all, err := find(tx, "state = 'deleted' ORDER BY left_at, n")
	if err != nil {
		return nil, err
	}
	var some []Change
	for _, c := range all {
		if missing <= 0 {
			break
		}
		if room := frees(c.Whole); room > 0 {
			some, missing = append(some, c), missing-room
		}
	}
	if missing > 0 {
		return nil, nil
	}
	return forget(tx, some)
}

// HasDeleted reports whether there is something that Oldest can forget to make room. frees is as there.
func HasDeleted(tx *sql.Tx, frees func(n int64) int64) (bool, error) {
	all, err := find(tx, "state = 'deleted'")
	return slices.ContainsFunc(all, func(c Change) bool { return frees(c.Whole) > 0 }), err
}

func forget(tx *sql.Tx, all []Change) (gone []int64, err error) {
	for _, c := range all {
		if err := exec(tx, "DELETE FROM changes WHERE n = ?", c.N); err != nil {
			return nil, err
		}
		more, err := drop(tx, c.Whole)
		if err != nil {
			return nil, err
		}
		gone = append(gone, more...)
	}
	return gone, nil
}
