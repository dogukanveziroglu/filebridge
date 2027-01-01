package changes

import (
	"database/sql"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for files of a server that are open in a program without a volume, see docs/design/browser.md, section 3. internal/edits has a
// copy of each, looks whether a program has saved it, and puts what it has saved into the spool. From there on it is a change like that of a
// program in a volume, with one difference: if somebody else has changed the file, a person is asked, see Change.Edit.

// PackBase and UnpackBase are for the column base of the table edits.
func PackBase(b *Base) any { return packBase(b) }

// UnpackBase is the opposite.
func UnpackBase(text sql.NullString) (*Base, error) {
	b, err := unpackBase(text)
	return b, damaged(err)
}

// OfEdit returns the change with what an edit has saved and the server does not have. Without version, that is any change of the edit, also one that was
// deleted. With it, only the one that has this version counts, whoever it belongs to by now.
func OfEdit(tx *sql.Tx, edit string, version int64) (c Change, ok bool, err error) {
	where, arg := "edit = ? AND edit <> '' ORDER BY n DESC LIMIT 1", any(edit)
	if version != 0 {
		where, arg = "whole = ?", version
	}
	all, err := find(tx, where, arg)
	if err != nil || len(all) == 0 {
		return Change{}, false, err
	}
	return all[0], true, nil
}

// Edited makes a change of what an edit has saved. v is whole, on the disk, and has the number that Reserve has given. was is the version that the edit
// has saved before, or 0. If that still waits, the new one takes its place, also while the queue sends it, and the change goes on with its own base.
// Otherwise n says what may be replaced. exists: a program in a volume has saved something there that is not at the server yet.
func Edited(tx *sql.Tx, was int64, n New, v Version, now time.Time) (c Change, gone []int64, err error) {
	if was != 0 {
		c, ok, err := OfEdit(tx, "", was)
		switch {
		case err != nil:
			return c, nil, err
		case ok && c.HasPlace() && c.Next == 0 && c.Edit == n.Edit:
			return c.edited(tx, v, now)
		}
	}
	if err := isFree(tx, n.At, n.IgnoreCase, 0); err != nil {
		return c, nil, err
	}
	if err := v.save(tx); err != nil {
		return c, nil, err
	}
	c = Change{Volume: n.Volume, At: n.At, IgnoreCase: n.IgnoreCase, File: n.File, Base: n.Base, Neighbours: n.Neighbours, Mode: n.Mode, Edit: n.Edit, IsForced: n.IsForced}
	c.waits(now)
	c.Whole, c.Due = v.N, now // whoever looks at the copy has waited already
	c, err = insert(tx, c)
	return c, nil, err
}

// edited puts a newer version into a change. If a person has to answer something, that stays so: the answer is about the newest version.
func (c Change) edited(tx *sql.Tx, v Version, now time.Time) (Change, []int64, error) {
	if err := v.save(tx); err != nil {
		return c, nil, err
	}
	if err := forgetItem(tx, c.N); err != nil {
		return c, nil, err
	}
	old, asks := c.Whole, c.AsksPerson()
	if !asks {
		c.waits(now)
		c.Error, c.Due = nil, now
	}
	c.Whole = v.N
	if err := save(tx, c); err != nil {
		return c, nil, err
	}
	gone, err := drop(tx, old)
	return c, gone, err
}

// AsksPerson reports whether the server has another file than the one that an edit may replace, or none.
func (c Change) AsksPerson() bool {
	return c.Edit != "" && c.State == wire.ChangeFailed && c.Error != nil && c.Error.Code == wire.CodeChanged
}

// Renewed takes the change of an edit away and begins another one with the same content or a newer one: a person has seen what is at the server now, or has
// chosen another place. was and v are as for Edited, and n.Base is what may be replaced. exists as there. ErrSending: the queue is just sending the old one.
func Renewed(tx *sql.Tx, was int64, n New, v Version, now time.Time) (c Change, gone []int64, err error) {
	if was != 0 {
		old, ok, err := OfEdit(tx, "", was)
		if err != nil {
			return c, nil, err
		}
		if ok && old.Edit == n.Edit && old.Next == 0 {
			if gone, err = old.forget(tx); err != nil {
				return c, nil, err
			}
		}
	}
	c, _, err = Edited(tx, 0, n, v, now)
	return c, gone, err
}

// Dropped takes the change of an edit away, because its content is safe in another place. ErrSending as for Renewed. No change at all is no error.
func Dropped(tx *sql.Tx, edit string, version int64) (gone []int64, err error) {
	c, ok, err := OfEdit(tx, "", version)
	if err != nil || !ok || version == 0 || c.Edit != edit || c.Next != 0 {
		return nil, err
	}
	return c.forget(tx)
}

func (c Change) forget(tx *sql.Tx) (gone []int64, err error) {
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

// PutAside makes a change that was deleted out of what an edit has saved and nobody wants to send: for some days, people can put it back or save it
// elsewhere. The change that the edit has already goes. v is as for Edited, or nil if that change has the newest content. put is false if there was
// nothing. ErrSending as for Remove.
func PutAside(tx *sql.Tx, was int64, n New, v *Version, now time.Time) (put bool, gone []int64, err error) {
	c, ok, err := Change{}, false, error(nil)
	if was != 0 {
		c, ok, err = OfEdit(tx, "", was)
		ok = ok && c.Edit == n.Edit && c.Next == 0
	}
	if err != nil || !ok && v == nil {
		return false, nil, err
	}
	if ok {
		if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
			return false, nil, orSending(err)
		}
		if err := forgetItem(tx, c.N); err != nil {
			return false, nil, err
		}
	} else {
		c = Change{Volume: n.Volume, At: n.At, IgnoreCase: n.IgnoreCase, File: n.File, Base: n.Base, Neighbours: n.Neighbours, Mode: n.Mode}
	}
	old := int64(0)
	if v != nil {
		if err := v.save(tx); err != nil {
			return false, nil, err
		}
		old, c.Whole = c.Whole, v.N
	}
	if c.Since.IsZero() {
		c.Since = now
	}
	c.State, c.Edit, c.Error, c.LeftAt, c.Fetched, c.Item = wire.ChangeDeleted, "", nil, now, 0, 0
	if ok {
		err = save(tx, c)
	} else {
		_, err = insert(tx, c)
	}
	if err != nil {
		return false, nil, err
	}
	gone, err = drop(tx, old)
	return true, gone, err
}

// Forgotten takes a version away that Reserve has given and that nobody needs.
func Forgotten(tx *sql.Tx, version int64) error {
	_, err := drop(tx, version)
	return err
}

// tellsEdit writes down that the server has a version that an edit has saved, in the transaction in which it is sent: otherwise somebody could read after
// a crash that it is not there. The place is the one that it has now, and is is what the next save may replace.
func tellsEdit(tx *sql.Tx, c Change, version int64, is Base, now time.Time) error {
	return exec(tx, `UPDATE edits SET at_server = ?, sent_at = ?, base = ?, connection = ?, path = ?, theirs = NULL, question = iif(question IN ('changed', 'gone'), '', question)
		WHERE version = ? AND version <> 0`,
		is.SHA256, millis(now), packBase(&is), c.At.Connection, c.At.Path, version)
}

// SentOfEdits returns the changes of edits of which nothing waits any more. They go when the volumes hear of them, and hold the place of the file until
// then. At a start the first steps of the queue can be faster than the volumes.
func SentOfEdits(tx *sql.Tx) (all []int64, err error) {
	return list(tx, func(row scanner) (n int64, err error) { return n, row.Scan(&n) }, "SELECT n FROM changes WHERE edit <> '' AND state = 'open' AND whole = 0 AND next = 0")
}

// Orphaned makes normal changes of those whose edits are unknown, as after a damage of the database: nobody could answer for them.
func Orphaned(tx *sql.Tx) error {
	return exec(tx, "UPDATE changes SET edit = '', state = iif(state = 'failed' AND error ->> '$.code' = 'changed', 'settling', state) WHERE edit <> '' AND edit NOT IN (SELECT id FROM edits WHERE stage <> 'ended')")
}
