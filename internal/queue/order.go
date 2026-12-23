package queue

import (
	"database/sql"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Copies that replace nothing can be done in any order. Moves and deletes cannot: what one of them takes
// away, another transfer may still have to read, or somebody may have put something new there by the
// time it begins. So a new transfer is refused if something goes away that is the same as, above or
// below something that a transfer which has not ended reads, writes or takes away. It does not matter
// which of the two takes it away.

// place is a path as it is compared here: without case, because nobody has asked the server for its
// rules yet. That can refuse too much, but never too little.
type place struct{ connection, path string }

func placeOf(at wire.Location) place { return place{at.Connection, key(at.Path, true)} }

// above is the folder that a place is in. The root of a connection is in none.
func (p place) above() (place, bool) {
	if p.path == "" {
		return p, false
	}
	p.path, _ = split(p.path)
	return p, true
}

// places are some places of one transfer, with the paths as people write them. Even thousands of them
// are compared with thousands of others in a moment.
type places struct {
	at     map[place]wire.Location
	around map[place]wire.Location // every folder above one of them, with that one
}

func (all *places) add(at wire.Location) {
	if all.at == nil {
		all.at, all.around = map[place]wire.Location{}, map[place]wire.Location{}
	}
	p := placeOf(at)
	all.at[p] = at
	for p, ok := p.above(); ok; p, ok = p.above() {
		if _, known := all.around[p]; known {
			return // and so are those above it
		}
		all.around[p] = at
	}
}

// meet returns the one of the places that is the same as another one, above it or below it.
func (all *places) meet(other wire.Location) (wire.Location, bool) {
	p := placeOf(other)
	if at, found := all.around[p]; found {
		return at, true
	}
	for ok := true; ok; p, ok = p.above() {
		if at, found := all.at[p]; found {
			return at, true
		}
	}
	return wire.Location{}, false
}

// request is a transfer that nobody has accepted yet.
type request struct {
	transfer // without its number and its id
	chosen   []wire.Location
	items    []item

	touches, takes places // everything, and what goes away
}

// use notes the places that the request works with.
func (q *request) use() {
	for _, it := range q.items {
		goes := it.how != byCopy
		q.touches.add(it.source)
		if goes {
			q.takes.add(it.source)
		}
		if it.how != toTrash {
			q.touches.add(it.goal(q.transfer))
			continue
		}
		for _, at := range trashOf(it.source, "a new one") {
			q.touches.add(at)
		}
	}
}

// trashOf returns the folders in the trash into which something can go that is deleted. Which one it is
// turns out later. Nobody else puts anything there, but somebody could move the whole trash away.
func trashOf(source wire.Location, operation string) (folders []wire.Location) {
	for _, name := range []string{TrashName, VisibleTrashName} {
		trash := join(above(source).Path, name)
		for _, path := range []string{join(trash, operation), trash + "-" + operation} {
			folders = append(folders, wire.Location{Connection: source.Connection, Path: path})
		}
	}
	return folders
}

// goal is where an item goes, but not for one that is deleted.
func (it item) goal(t transfer) wire.Location {
	at := wire.Location{Connection: t.target.Connection, Path: it.targetPath}
	if !t.copies() {
		at.Connection = it.source.Connection
	}
	return at
}

// openItems are the chosen things of the other transfers that have not ended, as long as something is to
// do for them. A folder that is copied counts until its transfer ends, because nobody can see here what
// is still to do inside of it.
const openItems = `SELECT transfers.id, transfers.created_at, items.how, items.source_connection, items.source_path,
	iif(items.how = 'copy', transfers.target_connection, items.source_connection), items.target_path
	FROM transfers CROSS JOIN items INDEXED BY items_by_place ON items.transfer = transfers.n AND items.place = 0
	WHERE transfers.state IN ('active', 'paused') AND transfers.n <> ? AND items.parent = 0
		AND (items.state IN ('scan', 'make', 'queued', 'copying', 'committing') OR items.how = 'copy' AND items.kind = 'folder')`

// openUploads are all uploads and moves that have begun. Their transfers can have been cancelled or
// removed. A marker is only a place at its target.
const openUploads = `SELECT coalesce((SELECT id FROM transfers WHERE n = uploads.transfer), ''), 0, step, source_connection, source_path, target_connection, target_path
	FROM uploads WHERE transfer <> ?`

// refuse returns in_use if another transfer is in the way of the request.
func (q *request) refuse(tx *sql.Tx) error {
	onlyTaking := ""
	if len(q.takes.at) == 0 {
		// Two copies are never in the way of each other, and there can be large ones.
		onlyTaking = " AND %s <> 'copy'"
	}
	for _, query := range []string{
		openItems + strings.ReplaceAll(onlyTaking, "%s", "transfers.operation"),
		openUploads + strings.ReplaceAll(onlyTaking, "%s", "step"),
	} {
		rows, err := tx.Query(query, q.n)
		if err != nil {
			return err
		}
		if err := q.compare(rows); err != nil {
			return err
		}
	}
	for _, at := range q.takes.at {
		// It is not at the name of its upload, so the paths do not tell.
		id, isPartial := partialID(at.Path)
		if !isPartial {
			continue
		}
		others, err := list(tx, func(row scanner) (id string, err error) { return id, row.Scan(&id) },
			"SELECT coalesce((SELECT id FROM transfers WHERE n = uploads.transfer), '') FROM uploads WHERE id = ? AND transfer <> ?", id, q.n)
		if err != nil {
			return err
		}
		if len(others) > 0 {
			return errInTheWay(others[0], at, true)
		}
	}
	return nil
}

func (q *request) compare(rows *sql.Rows) error {
	defer rows.Close()
	for rows.Next() {
		var id, how string
		var createdAt int64
		var source, target wire.Location
		if err := rows.Scan(&id, &createdAt, &how, &source.Connection, &source.Path, &target.Connection, &target.Path); err != nil {
			return err
		}
		if source.Connection != "" {
			if at, found := q.takes.meet(source); found {
				return errInTheWay(id, at, true)
			}
			if how != byCopy {
				if at, found := q.touches.meet(source); found {
					return errInTheWay(id, at, false)
				}
			}
		}
		targets := []wire.Location{target}
		if how == toTrash && createdAt != 0 { // then the target is only a name; an upload has the real place
			targets = trashOf(source, transfer{id: id, createdAt: time.UnixMilli(createdAt)}.operationName())
		}
		for _, target := range targets {
			if at, found := q.takes.meet(target); found {
				return errInTheWay(id, at, true)
			}
		}
	}
	return rows.Err()
}

func errInTheWay(transfer string, at wire.Location, takes bool) error {
	if takes {
		return inUse(transfer, "%q cannot be taken away now, because another transfer still works with it; wait until that has ended, or cancel it", shown(at))
	}
	return inUse(transfer, "%q is in the way of another transfer that is moving or deleting something; wait until that has ended, or cancel it", shown(at))
}

// inUse is an error that names the transfer that is in the way, if it is still in the list.
func inUse(transfer, format string, args ...any) error {
	err := wire.Errorf(wire.CodeInUse, format, args...)
	if transfer != "" {
		err.Details = &wire.Details{Transfer: transfer}
	}
	return err
}

// partialID returns the id of the upload or the move whose temporary name a path has, if it has one.
func partialID(path string) (id string, ok bool) {
	_, name := split(path)
	name, isPartial := strings.CutSuffix(strings.TrimPrefix(name, "."), ".partial")
	id, isOurs := strings.CutPrefix(name, "fb-")
	return id, isPartial && isOurs
}
