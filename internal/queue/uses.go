package queue

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Uses returns how many things in the queue name a place in a connection: transfers that have not ended or can be tried again, others of
// which something is left, and what is in the trash. If the connection leads to other files, none of them finds its place.
func (s *Service) Uses(ctx context.Context, connection string) (uses wire.Uses, err error) {
	// Nobody can try one again that was cancelled, or what programs have done in a volume.
	const goesOn = "(state IN ('active', 'paused') OR state = 'finished' AND volume = '' AND failed > 0)"
	// The steps of a move can have other places than the user, see transfer.asked.
	const isNamed = `(target_connection = ?1 OR EXISTS (SELECT 1 FROM json_each(connections) WHERE value = ?1)
		OR other IS NOT NULL AND other ->> '$.connection' = ?1
		OR asked IS NOT NULL AND (asked ->> '$.connection' = ?1 OR EXISTS (SELECT 1 FROM sources, json_each(list) WHERE transfer = transfers.n AND value ->> '$.connection' = ?1)))`
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT
			(SELECT count(*) FROM transfers WHERE `+goesOn+` AND `+isNamed+`),
			(SELECT count(DISTINCT transfer) FROM uploads WHERE (target_connection = ?1 OR source_connection = ?1) AND transfer NOT IN (SELECT n FROM transfers WHERE `+goesOn+`)),
			(SELECT count(*) FROM trash WHERE connection = ?1)`, connection).Scan(&uses.Transfers, &uses.Unfinished, &uses.InTrash)
	})
	return uses, err
}

// Takes implements connection.Queue. If the answer has no transfer to name, it is in_use: a transfer was taken off the list and one of its
// steps has not ended yet, or a program has saved something there that was not sent. With orFills it is exists if a bucket with versions still
// hides something that was deleted there. No list shows that, but everybody can read it who sees old versions, and it can come back.
//
// For a folder on this computer it can wait for a disk like Places.Paths, because a transfer can have another path to it.
func (s *Service) Takes(ctx context.Context, folders []wire.Location, orFills bool) (transfer string, folder wire.Location, err error) {
	q := request{of: s.covering()}
	isLocal := false
	for _, at := range folders {
		q.add(at, wire.Folder, false)
		isLocal = isLocal || slices.ContainsFunc(q.of.of(at, wire.Folder), s.files.IsLocal)
	}
	var all []work
	var refused error // for a folder that nothing takes away
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		all, refused = nil, nil
		if orFills {
			refused = q.refuseChanges(tx)
			for _, at := range folders {
				if refused == nil {
					refused = q.of.refuseHidden(tx, at)
				}
			}
		}
		return q.others(tx, func(w work) error {
			if w.how != toErase {
				all = append(all, w)
			}
			return nil
		})
	})
	if err != nil {
		return "", folder, err
	}
	var paths map[wire.Location][]wire.Location
	if isLocal {
		var places []wire.Location
		for _, w := range all {
			if places = append(places, w.goes()...); orFills {
				places = append(places, w.goals...)
			}
		}
		paths = s.places.Paths(places...)
	}
	find := func(places []wire.Location, isMet func(wire.Location) (wire.Location, bool)) bool {
		return slices.ContainsFunc(places, func(at wire.Location) bool {
			return slices.ContainsFunc(append([]wire.Location{at}, paths[at]...), func(at wire.Location) (found bool) {
				folder, found = isMet(at)
				return found
			})
		})
	}
	goesWith := func(from wire.Location) (wire.Location, bool) {
		for _, place := range q.of.of(from, "") {
			if mine, found := q.touches.within(place); found {
				return mine, true
			}
		}
		return wire.Location{}, false
	}
	meets := func(goal wire.Location) (wire.Location, bool) { return q.meet(&q.touches, goal) }
	for _, w := range all {
		switch {
		case !find(w.goes(), goesWith) && !(orFills && find(w.goals, meets)):
		case w.id == "":
			return "", folder, w.errInTheWay(folder, true)
		default:
			return w.id, folder, nil
		}
	}
	return "", wire.Location{}, refused
}

// refuseHidden returns exists if a bucket with versions only hides something that was deleted in a folder, or with a folder around it.
func (c *covering) refuseHidden(tx *sql.Tx, folder wire.Location) error {
	type entry struct {
		wire.Location
		id string
	}
	all, err := list(tx, func(row scanner) (e entry, err error) { return e, row.Scan(&e.Connection, &e.Path, &e.id) }, "SELECT connection, path, id FROM trash WHERE way = 'versions'")
	if err != nil {
		return err
	}
	name := cmp.Or(folder.Path, c.places.Label(folder.Connection))
	for _, e := range all {
		if c.holds(folder, e.Location, "", true) {
			return wire.Errorf(wire.CodeExists, "The trash in “%s” still has files that everybody there can read. Delete them for good first, or make the folder beside it.", name).WithField("builds_on")
		}
		if !c.holds(e.Location, folder, wire.Folder, true) {
			continue
		}
		isIn, err := c.showsIn(e.Location, folder, func(part int) ([]Object, error) { return objectsOf(tx, e.id, part) })
		if err != nil {
			return err
		}
		if isIn {
			return wire.Errorf(wire.CodeExists, "Files of “%s” were deleted with “%s”, and everybody there can still read them. Delete that for good first, or make the folder beside it.", name, e.Path).WithField("builds_on")
		}
	}
	return nil
}
