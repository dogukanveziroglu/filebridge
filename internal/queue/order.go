package queue

import (
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Copies that replace nothing can be done in any order. Moves and deletes cannot, nor can copies that
// replace files: what one of them takes away, another transfer may still have to read, or somebody may
// have put something new there by the time it begins. So a new transfer is refused if something goes away
// that is the same as, above or below something that a transfer which has not ended reads, writes or takes
// away. It does not matter which of the two takes it away.
//
// An erase takes its things away and works in the folder of their operation. But a copy leaves out every
// trash that it finds, also if it replaces files. So these two are only in the way of each other where
// something that the copy has chosen is itself in a trash, or where the copy puts old files.
//
// A move to another connection takes its sources away from the beginning, like a delete, and is a copy for its target.
// In the database, the items of its copies stand for the originals too.
//
// Two connections can lead to one place. So all of this is about where things are at the servers, see covering, and only the texts have
// the places that the user knows.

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

func (all *places) add(at wire.Location) { all.addAs(at, at) }

// addAs adds a place that people know as another one.
func (all *places) addAs(at, known wire.Location) {
	if all.at == nil {
		all.at, all.around = map[place]wire.Location{}, map[place]wire.Location{}
	}
	p := placeOf(at)
	all.at[p] = known
	for p, ok := p.above(); ok; p, ok = p.above() {
		if _, known := all.around[p]; known {
			return // and so are those above it
		}
		all.around[p] = known
	}
}

// holder returns the one of the places that is the same as another one or above it.
func (all *places) holder(other wire.Location) (wire.Location, bool) {
	p := placeOf(other)
	for ok := true; ok; p, ok = p.above() {
		if at, found := all.at[p]; found {
			return at, true
		}
	}
	return wire.Location{}, false
}

// within returns one of the places that is the same as another one or below it.
func (all *places) within(other wire.Location) (wire.Location, bool) {
	p := placeOf(other)
	if at, found := all.at[p]; found {
		return at, true
	}
	at, found := all.around[p]
	return at, found
}

// meet returns the one of the places that is the same as another one, above it or below it.
func (all *places) meet(other wire.Location) (wire.Location, bool) {
	if at, found := all.around[placeOf(other)]; found {
		return at, true
	}
	return all.holder(other)
}

// request is a transfer that nobody has accepted yet.
type request struct {
	transfer // without its number and its id
	chosen   []wire.Location
	items    []item
	// originals are the second items of a move to another connection, one for each of the others. Here, the others
	// stand for both.
	originals []item
	isSaving  bool // see toSave
	// isBesideTrash says that the request takes nothing away that is in a trash or above one, so no erase is in its way.
	isBesideTrash bool
	awaited       string // the items for which programs wait, as JSON
	of            *covering

	// also belongs to the transaction that writes the transfer down. It comes last, and can be nil.
	also func(tx *sql.Tx) error

	touches, takes places // everything, and what goes away
	inTrash        places // of a copy, everything that is in a trash
}

// toSave is for a program that does something at a place in a volume, such as saving a file, or for the queue that sends it. The other steps
// of its transfer count too, but not what others have saved.
func (s *Service) toSave(t transfer, at wire.Location) request {
	t.n = 0
	return request{transfer: t, isSaving: true, isBesideTrash: !isInTrash(at.Path), awaited: s.awaitedItems(), of: s.covering()}
}

// use notes the places that the request works with.
func (q *request) use() {
	operation := "a new one"
	if q.id != "" { // a delete that is tried again uses the same folder in the trash
		operation = q.operationName()
	}
	for _, it := range q.items {
		q.add(it.source, kindOf(it.kind), it.how != byCopy || q.takesAway())
		leaves := it.source // for the trash beside it
		if it.how != toTrash {
			goal := it.goal(q.transfer)
			replaces := it.how == byCopy && q.canReplace(it) || it.isOver()
			q.add(goal, kindOf(it.kind), replaces || it.how == toErase)
			switch {
			case replaces:
				leaves = goal
			case !q.takesAway():
				continue
			}
		}
		for _, at := range trashOf(leaves, operation) {
			q.add(at, wire.Folder, false)
		}
	}
}

func (q *request) add(at wire.Location, kind wire.EntryKind, goes bool) {
	for _, place := range q.of.of(at, kind) {
		q.touches.addAs(place, at)
		if goes {
			q.takes.addAs(place, at)
		}
		if q.copies() && isInTrash(at.Path) {
			q.inTrash.addAs(place, at)
		}
	}
}

// kindOf is the kind of an item for covering, or "" if that does not tell the form of a name.
func kindOf(stored string) wire.EntryKind {
	switch stored {
	case file:
		return wire.File
	case dir, tree:
		return wire.Folder
	}
	return ""
}

// meet returns the one of the places of the request that is the same as another one at a server, above it or below it.
func (q *request) meet(all *places, other wire.Location) (wire.Location, bool) {
	for _, place := range q.of.of(other, "") {
		if mine, found := all.meet(place); found {
			return mine, true
		}
	}
	return wire.Location{}, false
}

// isWithin reports whether one of the places of the request is at another one at a server, or below it.
func (q *request) isWithin(other wire.Location) bool {
	return slices.ContainsFunc(q.of.of(other, ""), func(place wire.Location) bool {
		_, isIt := q.touches.within(place)
		return isIt
	})
}

// trashOf returns the folders in the trash into which something can go that is deleted or replaced. Which one
// it is turns out later. Nobody else puts anything there, but somebody could move the whole trash away.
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
	if it.how != byCopy {
		at.Connection = it.source.Connection
	}
	return at
}

// openItems are the chosen things of the other transfers that have not ended, as long as something is to
// do for them. A folder that is copied counts until its transfer ends, because nobody can see here what
// is still to do inside of it. So does everything whose original is still to go. What a move to another connection has
// refused before the copy has no kind, and does not count.
const openItems = `SELECT transfers.id, transfers.created_at, items.how, items.source_connection, items.source_path,
	iif(items.how = 'copy', transfers.target_connection, items.source_connection), items.target_path,
	` + isReplacing + ` OR ` + isRenameOver + `, '', ` + isTaking + `, items.n IN (SELECT item FROM uploads WHERE ` + goesForward + `), transfers.volume <> ''
	FROM transfers CROSS JOIN items INDEXED BY items_by_place ON items.transfer = transfers.n AND items.place = 0
	WHERE transfers.state IN ('active', 'paused') AND transfers.n <> ? AND items.parent = 0
		AND (items.state IN ('scan', 'make', 'queued', 'copying', 'committing') OR items.how = 'copy' AND items.kind = 'folder'
			OR items.state = 'done' AND ` + isTaking + `)`

// openSteps are the deletions and renames for which programs wait, for a request that isSaving. Those that have begun are in openUploads, and
// nobody begins with the others, see nobodyWaits. What programs have saved is not in it: thousands of files can wait to be sent, and
// each new one would read all of them. They are not in the way of each other, because one place has only one change, see internal/changes.
const openSteps = `SELECT transfers.id, transfers.created_at, items.how, items.source_connection, items.source_path, items.source_connection, items.target_path,
	` + isRenameOver + `, '', 0, 0, 1 FROM json_each(?) AS awaited CROSS JOIN items ON items.n = awaited.value CROSS JOIN transfers ON transfers.n = items.transfer
	WHERE items.state = 'queued'`

// goesForward is true for a relocation in an object store that gets to its end whatever anybody does: its originals go, or a
// bucket is hiding them or showing them again.
const goesForward = "(uploads.way <> '' AND uploads.phase = 'remove' AND uploads.objects IS NOT NULL)"

// isTaking is true for the copy of something that goes to another connection.
const isTaking = "(transfers.operation = 'move' AND items.how = 'copy')"

// isRenameOver is true for a rename over a file, see over.go.
const isRenameOver = "(items.how = 'move' AND coalesce(items.seen ->> '$.over.kind', '') <> '')"

// isReplacing is true for an item that can replace a file, see canReplace.
const isReplacing = "(transfers.operation = 'copy' AND (transfers.on_conflict IN ('replace', 'update') OR transfers.on_conflict = '" + exactly + "' AND items.seen IS NOT NULL))"

// openUploads are all uploads and moves that have begun. Their transfers can have been cancelled or
// removed. A marker is only a place at its target. An upload that replaces a file has the place of that in
// the trash, as long as it is on its way there.
const openUploads = `SELECT coalesce((SELECT id FROM transfers WHERE n = uploads.transfer), ''), 0, step, source_connection, source_path, target_connection, target_path,
	coalesce(trash.replaced, 0), coalesce(trash.place, ''), 0, ` + goesForward + `, uploads.transfer IN (SELECT n FROM transfers WHERE volume <> '')
	FROM uploads LEFT JOIN trash ON trash.upload = uploads.n AND trash.upload <> 0 AND trash.replaced = 1 WHERE uploads.transfer <> ?`

// openTrash is what the transfers that have not ended have put into the trash. They still use the folders
// there.
const openTrash = `SELECT transfers.id, 0, 'trash', '', '', trash.connection, trash.place, 0, '', 0, 0, transfers.volume <> ''
	FROM transfers CROSS JOIN trash INDEXED BY trash_by_transfer ON trash.transfer = transfers.n
	WHERE transfers.state IN ('active', 'paused') AND transfers.n <> ?`

// work is what another transfer does with one thing.
type work struct {
	id       string // of the transfer, or "" if it was removed
	how      string
	source   wire.Location   // its connection is empty if there is none
	goals    []wire.Location // where it goes, or can go
	replaces bool            // whether something can go away from the first of them
	takes    bool            // whether it is a copy after which the source goes away
	goesOn   bool            // see goesForward
	isAsked  bool            // whether a program in a volume wants it
}

// others calls fn for everything that the other transfers do, as far as it can be in the way of the
// request, until the first error.
func (q *request) others(tx *sql.Tx, fn func(work) error) error {
	queries := []statement{sqlf(openItems, q.n), sqlf(openUploads, q.n)}
	if q.copies() && len(q.takes.at) == 0 {
		// Two copies that replace nothing are never in the way of each other, and there can be large ones.
		queries[0].query += " AND (transfers.operation <> 'copy' OR " + isReplacing + ")"
		queries[1].query += " AND (step <> 'copy' OR trash.replaced = 1)"
	}
	if q.isSaving {
		queries[0].query += " AND transfers.volume = ''"
		queries = append(queries, sqlf(openSteps, q.awaited))
	}
	if q.isBesideTrash { // which can have thousands of things
		queries[0].query += " AND transfers.operation <> 'erase'"
	}
	if q.erases() {
		queries = append(queries, sqlf(openTrash, q.n))
	}
	if q.isPart() { // within one step of a run, each path is in one part only, and the next step begins after the last one
		queries[0].query, queries[0].args = queries[0].query+" AND transfers.origin <> ?", append(queries[0].args, q.origin)
		queries[1].query += " AND uploads.transfer NOT IN (SELECT n FROM transfers WHERE origin = ? AND origin <> '')"
		queries[1].args = append(queries[1].args, q.origin)
	}
	for _, one := range queries {
		rows, err := tx.Query(one.query, one.args...)
		if err != nil {
			return err
		}
		if err := eachWork(rows, fn); err != nil {
			return err
		}
	}
	return nil
}

// refuse returns in_use if another transfer is in the way of the request, or what a program has saved in a volume.
func (q *request) refuse(tx *sql.Tx) error {
	if err := q.refuseChanges(tx); err != nil {
		return err
	}
	return q.refuseOthers(tx)
}

// refuseOthers is refuse for a step of a volume, which knows what programs have saved there.
func (q *request) refuseOthers(tx *sql.Tx) error {
	if err := q.others(tx, q.compare); err != nil {
		return err
	}
	if !q.isPart() { // which would wait for ever because of one folder, see checkedBefore
		if err := q.refuseHeld(tx); err != nil {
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
			return work{id: others[0]}.errInTheWay(at, true)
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
		var place string
		if err := rows.Scan(&w.id, &createdAt, &w.how, &w.source.Connection, &w.source.Path, &target.Connection, &target.Path, &w.replaces, &place, &w.takes, &w.goesOn, &w.isAsked); err != nil {
			return err
		}
		w.goals = []wire.Location{target}
		operation := transfer{id: w.id, createdAt: time.UnixMilli(createdAt)}.operationName()
		switch {
		case w.how == toTrash && createdAt != 0: // then the target is only a name; an upload has the real place
			w.goals = trashOf(w.source, operation)
		case w.takes:
			w.goals = append(w.goals, trashOf(w.source, operation)...)
		case w.replaces && createdAt != 0:
			w.goals = append(w.goals, trashOf(target, operation)...)
		case w.replaces:
			w.goals = append(w.goals, wire.Location{Connection: target.Connection, Path: place})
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
	switch {
	case w.takes:
		return []wire.Location{w.source}
	case w.how == byCopy && w.replaces:
		return w.goals[:1]
	case w.how == byCopy:
		return nil
	case w.how == toErase:
		return w.places()
	case w.how == byMove && w.replaces:
		return w.places()[:2]
	}
	return w.places()[:len(w.places())-len(w.goals)]
}

// isBesideErase reports whether a place of a copy is of no interest for an erase.
func (w work) isBesideErase(at wire.Location) bool {
	return w.how == byCopy && !isInTrash(at.Path) && !(w.takes && at == w.source)
}

func (q *request) compare(w work) error {
	touches, takes := &q.touches, &q.takes
	if q.copies() && !q.takesAway() && w.how == toErase { // a copy takes nothing out of a trash
		touches, takes = &q.inTrash, &places{}
	}
	for _, at := range w.places() {
		if mine, found := q.meet(takes, at); found && !(q.erases() && w.isBesideErase(at)) {
			return w.errInTheWay(q.asShown(mine), true)
		}
	}
	if q.replaces() && q.id != "" && w.how == toErase {
		// Tried again, it puts more into the folders in the trash that it has used before.
		for _, at := range w.goals {
			if isCalled(operationIn(at.Path), q.operationName()) {
				return w.errInTheWay(at, false)
			}
		}
	}
	for _, at := range w.goes() {
		if mine, found := q.meet(touches, at); found && !(q.erases() && w.isBesideErase(at)) {
			return w.errInTheWay(q.asShown(mine), false)
		}
	}
	return nil
}

// asShown returns the place of something as the user knows it. If a bucket only hides it, nothing is at its place in the
// trash.
func (q *request) asShown(at wire.Location) wire.Location {
	for _, it := range q.items {
		if it.seen.Hidden != "" && it.source.Connection == at.Connection && isIn(it.source.Path, at.Path) {
			at.Path = it.seen.Hidden
			break
		}
	}
	return at
}

func (w work) errInTheWay(at wire.Location, takes bool) error {
	why, help := "is in the way of another transfer that is moving, replacing or deleting something", "or cancel it. If it was cancelled already, its warnings say what is left to do"
	if takes {
		why = "cannot be taken away or replaced now, because another transfer still works with it"
	}
	if w.goesOn {
		help = "or resume it if it is paused"
	}
	if w.isAsked { // nobody can cancel that
		return inUse(w.id, "%q is just being changed by a program in a mounted folder; try again when that is at the server", shown(at))
	}
	return inUse(w.id, "%q %s; wait until that has ended, %s", shown(at), why, help)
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
