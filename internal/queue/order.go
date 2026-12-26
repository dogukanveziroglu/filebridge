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
//
// An erase takes its things away and works in the folder of their operation. But a copy leaves out every
// trash that it finds. So these two are only in the way of each other where something that the copy has
// chosen is itself in a trash.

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
	inTrash        places // of a copy, everything that is in a trash
}

// use notes the places that the request works with.
func (q *request) use() {
	operation := "a new one"
	if q.id != "" { // a delete that is tried again uses the same folder in the trash
		operation = q.operationName()
	}
	for _, it := range q.items {
		q.add(it.source, it.how != byCopy)
		if it.how != toTrash {
			q.add(it.goal(q.transfer), it.how == toErase)
			continue
		}
		for _, at := range trashOf(it.source, operation) {
			q.add(at, false)
		}
	}
}

func (q *request) add(at wire.Location, goes bool) {
	q.touches.add(at)
	if goes {
		q.takes.add(at)
	}
	if q.copies() && isInTrash(at.Path) {
		q.inTrash.add(at)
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

// goal is where an item goes, but not for one that is deleted. For one that is deleted for good, it is the
// folder of the operation.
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

// openTrash is what the transfers that have not ended have put into the trash. They still use the folders
// there.
const openTrash = `SELECT transfers.id, 0, 'trash', '', '', trash.connection, trash.place
	FROM transfers CROSS JOIN trash INDEXED BY trash_by_transfer ON trash.transfer = transfers.n
	WHERE transfers.state IN ('active', 'paused') AND transfers.n <> ?`

// work is what another transfer does with one thing.
type work struct {
	id     string // of the transfer, or "" if it was removed
	how    string
	source wire.Location   // its connection is empty if there is none
	goals  []wire.Location // where it goes, or can go
}

// others calls fn for everything that the other transfers do, as far as it can be in the way of the
// request, until the first error.
func (q *request) others(tx *sql.Tx, fn func(work) error) error {
	onlyTaking := ""
	if q.copies() {
		// Two copies are never in the way of each other, and there can be large ones.
		onlyTaking = " AND %s <> 'copy'"
	}
	queries := []string{
		openItems + strings.ReplaceAll(onlyTaking, "%s", "transfers.operation"),
		openUploads + strings.ReplaceAll(onlyTaking, "%s", "step"),
	}
	if q.erases() {
		queries = append(queries, openTrash)
	}
	for _, query := range queries {
		rows, err := tx.Query(query, q.n)
		if err != nil {
			return err
		}
		if err := eachWork(rows, fn); err != nil {
			return err
		}
	}
	return nil
}

// refuse returns in_use if another transfer is in the way of the request.
func (q *request) refuse(tx *sql.Tx) error {
	if err := q.others(tx, q.compare); err != nil {
		return err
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

func eachWork(rows *sql.Rows, fn func(work) error) error {
	defer rows.Close()
	for rows.Next() {
		var w work
		var createdAt int64
		var target wire.Location
		if err := rows.Scan(&w.id, &createdAt, &w.how, &w.source.Connection, &w.source.Path, &target.Connection, &target.Path); err != nil {
			return err
		}
		w.goals = []wire.Location{target}
		if w.how == toTrash && createdAt != 0 { // then the target is only a name; an upload has the real place
			w.goals = trashOf(w.source, transfer{id: w.id, createdAt: time.UnixMilli(createdAt)}.operationName())
		}
		if err := fn(w); err != nil {
			return err
		}
	}
	return rows.Err()
}

// places are those at which something else must not go away.
func (w work) places() []wire.Location {
	if w.source.Connection == "" {
		return w.goals
	}
	return append([]wire.Location{w.source}, w.goals...)
}

// goes are those of its places from which something goes away.
func (w work) goes() []wire.Location {
	switch w.how {
	case byCopy:
		return nil
	case toErase:
		return w.places()
	}
	return w.places()[:len(w.places())-len(w.goals)]
}

// isBesideErase reports whether a place of a copy is of no interest for an erase.
func (w work) isBesideErase(at wire.Location) bool { return w.how == byCopy && !isInTrash(at.Path) }

func (q *request) compare(w work) error {
	touches := &q.touches
	if q.copies() && w.how == toErase {
		touches = &q.inTrash
	}
	for _, at := range w.places() {
		if mine, found := q.takes.meet(at); found && !(q.erases() && w.isBesideErase(at)) {
			return errInTheWay(w.id, mine, true)
		}
	}
	for _, at := range w.goes() {
		if mine, found := touches.meet(at); found {
			return errInTheWay(w.id, mine, false)
		}
	}
	return nil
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

// partialID returns the id of the upload or the move whose temporary name a path has, if it has one. The name of a folder that is
// needed only for a moment has one more word behind the id.
func partialID(path string) (id string, ok bool) {
	_, name := split(path)
	name, isPartial := strings.CutSuffix(strings.TrimPrefix(name, "."), ".partial")
	name, isOurs := strings.CutPrefix(name, "fb-")
	id, _, _ = strings.Cut(name, ".")
	return id, isPartial && isOurs
}
