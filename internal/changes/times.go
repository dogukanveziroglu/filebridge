package changes

import (
	"database/sql"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about the time that a program gives a file which the server has already. The content stays, so it is still the same file for
// everybody who has seen it, and what a program saves replaces it. Whoever else changes it gives it another time than this one.

// Timed is such a file.
type Timed struct {
	At wire.Location
	// File is Node.File at the place at which the program has done it. It is empty at a place where another connection shows the file: through an
	// encrypted folder it has another size, and there only the times count.
	File string
	// Was is how the file was known: as the program has seen it, which can be only the time of a list, and as the server has shown it right before.
	Was   []wire.Entry
	Now   wire.Entry // how the server shows it since then
	Shown time.Time  // what the program has set, which can be more exact
	// Version is its number among those that the server has from us, also if somebody else has written it. It is 0 without a File.
	Version  int64
	IsOthers bool // see Base
	IsDone   bool // the tables knew of it already
	// IsNew says that the new time was about now, as after touch. Then somebody else can save the file in the same second, see Base.IsWeak.
	IsNew bool
}

// looksLike reports whether a base has the size and the time of one of Was, or of Now.
func (t Timed) looksLike(e wire.Entry, b *Base) bool {
	if b == nil || b.Unknown || b.MTime == nil {
		return false
	}
	isTime := func(at *time.Time) bool { return at != nil && at.Equal(*b.MTime) }
	hasSize := t.File == "" || e.Size == nil && b.Size == NoSize || e.Size != nil && *e.Size == b.Size
	return hasSize && (isTime(e.MTime) || isTime(e.Listed) && (b.IsWeak || e.MTime == nil && !t.hasExact()))
}

// hasExact reports whether the exact time of before is known. Then that of a list says nothing about a base with an exact one: somebody else can have saved
// another file in the same minute. A base with the time of a list is always weak.
func (t Timed) hasExact() bool {
	before := t.Was[len(t.Was)-1].MTime
	return before != nil && (t.Now.MTime == nil || !before.Equal(*t.Now.MTime)) // the same one is that of now, after a lost answer
}

// Is reports whether a base is this file, as it was before, or as it is now if it has the number already.
func (t Timed) Is(b *Base) bool {
	switch {
	case !t.looksLike(t.Now, b):
		return slices.ContainsFunc(t.Was, func(e wire.Entry) bool { return t.looksLike(e, b) })
	case b.Version != 0 && b.Version == t.Version:
		return true
	}
	// An older version can have had this time too, and touch -r or rsync --size-only have given it back. So only what the program has seen counts, and not
	// what the server has shown right before: after a lost answer that is the new time already.
	seen := t.Was[0]
	return t.looksLike(seen, b) || seen.MTime == nil && seen.Listed != nil && IsListedAs(*seen.Listed, *b.MTime)
}

// Base is what a base is from now on, or b itself if nothing is different. An older version that looks like the file now is in doubt: whoever has seen
// only that one has not seen what is there.
func (t Timed) Base(b *Base) *Base {
	if !t.Is(b) {
		if t.looksLike(t.Now, b) && (t.Version == 0 || b.Version < t.Version) {
			return b.InDoubt()
		}
		return b
	}
	is := *b
	if is.MTime = t.Now.MTime; t.Version != 0 {
		is.Version, is.IsOthers = t.Version, t.IsOthers
	}
	// What was weak stays so: it can be in doubt, see InDoubt. Without a hash, nobody could tell the two apart anyway.
	is.IsWeak = is.IsWeak || t.IsNew && is.SHA256 != ""
	return &is
}

// IsListedAs reports whether a list can show a time like this. Some have only the minute or the day.
func IsListedAs(listed, mtime time.Time) bool {
	return listed.Equal(mtime) || listed.Equal(mtime.Truncate(time.Minute)) || listed.Equal(mtime.Truncate(24*time.Hour))
}

// HasTime follows a step that has given a file another time. t gets its Version, and touched are the changes that have begun with the file.
//
// What somebody else has written becomes one of ours by that, with a number of its own and no file of the spool: programs see the time that they have
// set, and the file keeps its Node.File.
func HasTime(tx *sql.Tx, t *Timed, ignoreCase bool) (touched []int64, err error) {
	key, other := names.Key(t.At.Path, ignoreCase), names.Key(t.At.Path, !ignoreCase) // the user can have changed the rule since a row was written
	rows, err := list(tx, scanSent, "SELECT "+sentColumns+" FROM sent WHERE connection = ? AND path_key IN (?, ?) AND path = ? ORDER BY version DESC", t.At.Connection, key, other, t.At.Path)
	if err != nil {
		return nil, err
	}
	t.Version, t.IsDone = 0, false
	for _, f := range rows {
		// The tables can know of it already, and the volume has asked before it has heard that.
		isDone := t.File != "" && f.File == t.File && f.Shown.Equal(t.Shown) && t.looksLike(t.Now, &f.Base)
		if !isDone && !t.Is(&f.Base) {
			continue // somebody else has changed it since we have sent it
		}
		t.IsDone = t.IsDone || isDone
		if err := exec(tx, "UPDATE sent SET mtime = ?, shown = ? WHERE version = ?", packTime(t.Now.MTime), packTime(&t.Shown), f.Base.Version); err != nil {
			return nil, err
		}
		if t.File != "" && t.Version == 0 { // of two rows, one is an older version from before the user has changed the rule
			t.Version, t.IsOthers = f.Base.Version, f.Base.IsOthers
		}
	}
	if t.File != "" && t.Version == 0 && t.Now.Size != nil {
		if t.Version, err = Reserve(tx); err != nil {
			return nil, err
		}
		t.IsOthers = true
		for _, statement := range []struct {
			text string
			args []any
		}{
			{"DELETE FROM versions WHERE n = ?", []any{t.Version}}, // the number is never given out again
			{"DELETE FROM sent WHERE connection = ? AND path_key = ?", []any{t.At.Connection, key}},
			{"INSERT INTO sent (connection, path, path_key, version, file, size, mtime, shown, sha256) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '')",
				[]any{t.At.Connection, t.At.Path, key, t.Version, t.File, *t.Now.Size, packTime(t.Now.MTime), packTime(&t.Shown)}},
			{"DELETE FROM sent WHERE n <= (SELECT max(n) FROM sent) - ?", []any{mostSent}},
		} {
			if err := exec(tx, statement.text, statement.args...); err != nil {
				return nil, err
			}
		}
	}
	c, isThere, err := At(tx, t.At)
	if err != nil || !isThere {
		return nil, err
	}
	base := t.Base(c.Base)
	if base == c.Base {
		return nil, nil
	}
	c.Base = base
	return []int64{c.N}, save(tx, c)
}
