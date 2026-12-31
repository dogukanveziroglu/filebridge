package queue

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A server can be gone for good, such as a NAS that somebody has replaced. What it was asked for last has no answer then, and nobody but a person can know that
// none will ever come. This file is for a person who has said so, about the parts of a run that was cancelled. Nothing is given up by itself, however long it
// takes.
//
// Each thing that the server can have done has failed then, and says so with both of its places. Nobody tries it again, and nobody takes for ours what the
// server does or has done with it later. Only what has the mark of this program in its name, an unfinished copy, is still deleted if the server comes back.

// errGivenUp is why nobody knows it.
var errGivenUp = wire.Errorf(wire.CodeRemoteError, "the run was ended without waiting for an answer of the server")

// These are conditions for the uploads of a transfer that say what a server can still do because of them, or has done already. An unfinished copy is none of
// these, and neither is a complete one whose old version still has its name. What moves in a store is copied first, and then its originals go.
const (
	stillReplaces = "n IN (SELECT upload FROM trash WHERE upload <> 0 AND replaced = 1)"
	stillGoes     = "(way = '' OR phase = '" + string(PhaseRemove) + "')"
	stillRenames  = "step = '" + byMove + "' AND " + stillGoes
	stillDeletes  = "step = '" + toTrash + "' AND " + stillGoes + " AND NOT " + stillReplaces
	stillCopies   = "(step = '" + byCopy + "' AND receipt IS NOT NULL AND NOT " + stillReplaces + " AND item NOT IN (SELECT n FROM items WHERE seen ->> '$.kind' <> '')" +
		" OR objects IS NOT NULL AND NOT " + stillGoes + ")"
)

// Unanswered says what a server can still do for a run although that was cancelled, or has done without an answer. It is nil without a part. Its servers are
// the ids of the connections.
func (s *Service) Unanswered(tx *sql.Tx, run string) (*wire.Unanswered, error) {
	const parts = "SELECT n FROM transfers WHERE origin = ?1 AND origin <> ''"
	origin := wire.RunOrigin + run
	if isThere, err := has(tx, parts, origin); err != nil || !isThere {
		return nil, err
	}
	is := wire.Unanswered{}
	err := tx.QueryRow("SELECT coalesce(sum("+stillRenames+"), 0), coalesce(sum("+stillDeletes+"), 0), coalesce(sum("+stillReplaces+"), 0), coalesce(sum("+stillCopies+"), 0)"+
		" FROM uploads WHERE transfer IN ("+parts+")", origin).Scan(&is.Renames, &is.Deletions, &is.Replacements, &is.Copies)
	if err != nil {
		return nil, err
	}
	servers, err := list(tx, func(row scanner) (id string, err error) { return id, row.Scan(&id) },
		"SELECT DISTINCT target_connection FROM uploads WHERE transfer IN ("+parts+") ORDER BY 1", origin)
	is.Servers = append([]string{}, servers...)
	return &is, err
}

// GiveUp ends what a cancelled part still waits for, so that TakePart takes it, in the same transaction. A person has said that nobody shall wait for the
// server any more. The results say of which things nobody knows what has become of them.
func (s *Service) GiveUp(tx *sql.Tx, id string) error {
	t, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
	switch {
	case errors.Is(err, sql.ErrNoRows) || err == nil && !t.isPart():
		return errUnknown(id)
	case err != nil:
		return err
	case t.state == finished:
		return nil // it waits for nothing
	case t.state != cancelled:
		return inUse(id, "this part of the run has not ended")
	}
	// The results say all of this, so the run needs no warnings beside them.
	var warned string
	var more int64
	if err := tx.QueryRow("SELECT warnings, more_warnings FROM transfers WHERE n = ?", t.n).Scan(&warned, &more); err != nil {
		return err
	}
	open, err := list(tx, scanUpload, "SELECT "+uploadColumns+" FROM uploads WHERE transfer = ? ORDER BY n", t.n)
	for i := 0; i < len(open) && err == nil; i++ {
		err = s.givesUp(tx, t, open[i])
	}
	if err != nil {
		return err
	}
	// What is left are files with our own mark in their names. They go when they can, like those of a transfer that was removed.
	err = exec(tx, sqlf("UPDATE uploads SET transfer = 0 WHERE transfer = ?", t.n),
		sqlf("UPDATE transfers SET warnings = ?, more_warnings = ? WHERE n = ?", warned, more, t.n))
	if err != nil {
		return err
	}
	// A step can be on its way, and find out in a minute what nobody wants to know any more. No other one can begin: its upload is gone.
	s.mu.Lock()
	defer s.mu.Unlock()
	for r := range s.runs {
		if r.transfer == t.n {
			r.isGivenUp.Store(true)
		}
	}
	return nil
}

// givesUp is GiveUp for one upload.
func (s *Service) givesUp(tx *sql.Tx, t transfer, u upload) error {
	if u.item == 0 || u.step == byCopy && u.receipt == nil {
		return nil
	}
	it, err := itemByNumber(tx, u.item)
	if err != nil {
		return err
	}
	replaces, err := s.replacements(tx, "n = ?", u.n)
	if err != nil {
		return err
	}
	s.log.Warn("a step was given up without an answer of the server", "transfer", t.id, "step", u.step, "from", u.Source.Path, "to", u.Target.Path)
	switch {
	case len(replaces) > 0:
		err = s.doubtful(tx, t, u, replaces[0].old, errGivenUp, copyNeeded)
	case u.step == byCopy && it.overOld(): // the old file has its name, so nothing has happened, see dropReplace
		err = exec(tx, takeBack(u), sqlf("UPDATE items SET state = 'queued', error = NULL, starts = 0 WHERE n = ?", u.item))
	case u.step == byCopy:
		err = s.leaveCopy(tx, u)
	case u.way != "" && u.objects == nil:
		err = isUndone(tx, u)
	case u.way != "" && u.phase != PhaseRemove: // nothing has gone, but it is not as if nobody had begun it either
		err = cmp.Or(s.isNotUndone(tx, u, errGivenUp), exec(tx, sqlf("UPDATE items SET state = 'failed', error = ? WHERE n = ?",
			packReason(s.payload(wire.Errorf(wire.CodeRemoteError, "%s", u.stays(errGivenUp)))), u.item)))
	case u.way != "":
		err = s.isHalfWay(tx, it, u, errGivenUp)
	default:
		err = s.leaveMove(tx, it, u, errGivenUp, true)
	}
	s.volumes.between.ends(u.n, time.Now())
	return err
}

// leaveCopy writes down that nobody knows whether a complete copy has got its name.
func (s *Service) leaveCopy(tx *sql.Tx, u upload) error {
	rest, where := takeBack(u), fmt.Sprintf("whether the copy of %q has got its name; look for it at %q", shown(u.Source), shown(u.Target))
	if u.receipt.Committed { // it was written under that name, so nothing of it is ours to delete
		rest, where = sqlf("DELETE FROM uploads WHERE n = ?", u.n), fmt.Sprintf("whether the copy of %q is complete; look at %q", shown(u.Source), shown(u.Target))
	}
	return exec(tx, rest, sqlf("UPDATE items SET state = 'failed', error = ?, starts = 0 WHERE n = ?",
		packReason(s.payload(wire.Errorf(wire.CodeRemoteError, "nobody knows %s: %s", where, message(errGivenUp)))), u.item))
}
