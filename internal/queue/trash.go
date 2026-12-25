package queue

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// trashPage is the number of entries in one page of the trash.
const trashPage = 200

// trashRow is a row of the table trash: one thing that is there, or on its way.
type trashRow struct {
	n          int64
	id         string // the same as that of the Move that has brought it there
	transfer   int64  // which can be gone
	connection string
	path       string // where it was
	place      string // where it is
	kind       string
	size       *int64
	createdAt  time.Time
	upload     int64 // its row in uploads, as long as nobody knows whether it has got there
	restore    int64 // the last transfer that was asked to bring it back
}

const trashColumns = "n, id, transfer, connection, path, place, kind, size, created_at, upload, restore"

func scanTrash(row scanner) (trashRow, error) {
	var e trashRow
	var size sql.NullInt64
	var createdAt int64
	err := row.Scan(&e.n, &e.id, &e.transfer, &e.connection, &e.path, &e.place, &e.kind, &size, &createdAt, &e.upload, &e.restore)
	if size.Valid {
		e.size = &size.Int64
	}
	e.createdAt = time.UnixMilli(createdAt).UTC()
	return e, err
}

func trashByNumber(tx *sql.Tx, n int64) (trashRow, error) {
	return scanTrash(tx.QueryRow("SELECT "+trashColumns+" FROM trash WHERE n = ?", n))
}

// writeTrash writes down that a thing is about to go to the trash. The row is there already if an
// earlier try was given up.
func writeTrash(tx *sql.Tx, t transfer, it item, u upload) error {
	return exec(tx, sqlf(`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, size, created_at, upload)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO UPDATE SET place = excluded.place, place_key = excluded.place_key, upload = excluded.upload`,
		u.Item, t.n, t.id, it.n, u.Source.Connection, u.Source.Path, u.Target.Path, key(u.Target.Path, true), it.kind, packSize(it.size), time.Now().UnixMilli(), u.n))
}

// inTrashOf returns what is in the trash at a path or below it, and perhaps some more.
func inTrashOf(tx *sql.Tx, at wire.Location) ([]trashRow, error) {
	return list(tx, func(row scanner) (e trashRow, err error) { return e, row.Scan(&e.n, &e.path, &e.place) },
		"SELECT n, path, place FROM trash WHERE "+isInside, inside(at)...)
}

const isInside = "connection = ? AND place_key >= ? AND place_key < ?"

// inside returns the arguments for isInside.
func inside(at wire.Location) []any {
	from := key(at.Path, true)
	return []any{at.Connection, from, from + "0"} // which comes after the slash
}

// namesakes returns the paths in the table trash that only look like the path of something that was
// moved. A server can have "é" in two forms side by side, or names that differ only in case, and
// then the two are not the same. The one that was moved has gone, so what is still there is another one.
func (s *Service) namesakes(r *run, u upload, it item, ignoreCase bool) (map[string]bool, error) {
	if holdsNothing(it.kind) && (it.trash != 0 || !isInTrash(u.Source.Path)) {
		return nil, nil // see moveTrash
	}
	source, others := u.Source.Path, map[string]bool{}
	err := s.read(r, func(tx *sql.Tx) error {
		rows, err := inTrashOf(tx, u.Source)
		for _, e := range rows {
			for _, path := range []string{e.path, e.place} {
				if head := headOf(path, source); head != source && within(path, source, ignoreCase) {
					others[head] = true
				}
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	for path := range others {
		isThere, err := s.has(s.ctx, r, wire.Location{Connection: u.Source.Connection, Path: path})
		if saysNothing(err) {
			return nil, err
		}
		others[path] = isThere || err != nil
	}
	return others, nil
}

// holdsNothing reports whether nothing can be inside of a thing. A link can lead to a folder, and then
// the trash of that folder has the path of the link.
func holdsNothing(kind string) bool { return kind == file || kind == string(wire.Special) }

// headOf returns as much of a path as another one has names.
func headOf(path, other string) string {
	names := strings.Split(path, "/")
	return strings.Join(names[:min(len(names), strings.Count(other, "/")+1)], "/")
}

// moveTrash changes the table after something has got a new place. What is in a trash inside of it has
// moved along, except for what is in one of the others. What has left the trash has no row any more, and
// the transfers that have put that there are returned, because they have news.
func moveTrash(tx *sql.Tx, u upload, it item, ignoreCase bool, others map[string]bool) (from []string, err error) {
	var rows []trashRow
	if it.trash != 0 { // whose row can have an older place, if something above it was moved meanwhile
		own, err := trashByNumber(tx, it.trash)
		if err == nil {
			rows = append(rows, own)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if !holdsNothing(it.kind) || it.trash == 0 && isInTrash(u.Source.Path) {
		inside, err := inTrashOf(tx, u.Source)
		if err != nil {
			return nil, err
		}
		rows = append(rows, slices.DeleteFunc(inside, func(e trashRow) bool { return e.n == it.trash })...)
	}
	for path, isThere := range others {
		if !isThere { // it can have been moved a moment ago, and then its own step changes its rows
			if others[path], err = has(tx, "SELECT 1 FROM uploads WHERE source_connection = ? AND source_path = ? AND step <> 'copy'", u.Source.Connection, path); err != nil {
				return nil, err
			}
		}
	}
	goesAlong := func(path string) bool {
		return within(path, u.Source.Path, ignoreCase) && !others[headOf(path, u.Source.Path)]
	}
	for _, e := range rows {
		place, path := u.Target.Path, e.path
		if e.n != it.trash {
			if !goesAlong(e.place) {
				continue
			}
			place = rebase(e.place, u.Source.Path, u.Target.Path)
		}
		if !isInTrash(place) {
			var id string
			err := tx.QueryRow("SELECT coalesce((SELECT id FROM transfers WHERE n = trash.transfer), '') FROM trash WHERE n = ?", e.n).Scan(&id)
			if err == nil {
				err = exec(tx, sqlf("DELETE FROM trash WHERE n = ?", e.n))
			}
			if err != nil {
				return nil, err
			}
			from = appendNew(from, id)
			continue
		}
		// It goes back into its folder also if that has another name now. But if the folder goes to the
		// trash or comes from there, the old path is still the right one.
		if u.step == byMove && goesAlong(path) {
			path = rebase(path, u.Source.Path, u.Target.Path)
		}
		if err := exec(tx, sqlf("UPDATE trash SET place = ?, place_key = ?, path = ? WHERE n = ?", place, key(place, true), path, e.n)); err != nil {
			return nil, err
		}
	}
	return from, nil
}

// rebase returns the path of something inside of a folder after that has gone from one path to another.
// The folder can be written in another way in the first path.
func rebase(path, from, to string) string {
	names := strings.Split(path, "/")
	return strings.TrimSuffix(to+"/"+strings.Join(names[strings.Count(from, "/")+1:], "/"), "/")
}

// isInTrash reports whether a path is a trash or something in one.
func isInTrash(path string) bool {
	for name := range strings.SplitSeq(path, "/") {
		if IsTrash(name) {
			return true
		}
	}
	return false
}

// operation matches the name of a folder in which one transfer collects what it deletes, see
// operationName.
var operation = regexp.MustCompile(`^\d{4}-\d\d-\d\d_\d{6}_[a-z0-9]+$`)

// isOperation reports whether a folder is one that TrashFolder makes, and not something of the user in
// the trash.
func isOperation(path string) bool {
	dir, name := split(path)
	if _, trash := split(dir); IsTrash(trash) {
		return operation.MatchString(name)
	}
	_, id, _ := strings.Cut(name, "trash-")
	return IsTrash(name) && operation.MatchString(id)
}

// operationName is the name of the folder in which a transfer collects what it deletes in one place. It
// says when that was, also to people and after the database is lost.
func (t transfer) operationName() string {
	return t.createdAt.UTC().Format("2006-01-02_150405") + "_" + strings.TrimPrefix(t.id, "t_")
}

// madeFolder is a folder that a transfer has made for the things that it moves. If it deletes
// thousands of files of one folder, one request for their place in the trash is enough.
type madeFolder struct {
	turn chan struct{} // has room for the one step that asks the server for the folder
	path string        // empty as long as nobody has made it; guarded by the lock of the service
}

// folderFor returns the folder that a transfer has made for the things of another one, and calls ask
// if there is none yet.
func (s *Service) folderFor(ctx context.Context, transfer int64, things wire.Location, ask func() (string, error)) (string, error) {
	s.mu.Lock()
	m := s.memory[transfer]
	if m == nil {
		m = &memory{} // the transfer has just ended
	}
	if m.made == nil {
		m.made = map[wire.Location]*madeFolder{}
	}
	f := m.made[things]
	if f == nil {
		f = &madeFolder{turn: make(chan struct{}, 1)}
		m.made[things] = f
	}
	s.mu.Unlock()
	select {
	case f.turn <- struct{}{}:
		defer func() { <-f.turn }()
	case <-ctx.Done():
		return "", errInterrupted
	}
	s.mu.Lock()
	path := f.path
	s.mu.Unlock()
	if path != "" {
		return path, nil
	}
	path, err := ask()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f.path = path
	return path, nil
}

// forgetFolder makes the next step ask the server again for the folder in which a move has ended.
func (s *Service) forgetFolder(t transfer, it item, u upload) {
	things := above(u.Target)
	if u.step == toTrash {
		things = above(u.Source)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.memory[t.n]; m != nil && m.made[things] != nil {
		m.made[things].path = ""
	}
}

// trashFolder returns the folder in the trash for what a transfer deletes in one folder.
func (s *Service) trashFolder(ctx context.Context, r *run, t transfer, folder wire.Location) (string, error) {
	path, err := s.folderFor(ctx, t.n, folder, func() (path string, err error) {
		// Not even a pause interrupts it, because then nobody would know the folder and remove it again.
		err = s.ask(s.ctx, r, func() (err error) {
			path, err = s.files.TrashFolder(s.ctx, folder, t.operationName())
			return err
		}, folder.Connection)
		s.alive(r)
		return path, err
	})
	if err != nil {
		if errors.Is(err, ErrCannotMove) || errors.Is(err, errors.ErrUnsupported) {
			return "", wire.Errorf(wire.CodeCannotMove, "this connection cannot have a trash, so nothing can be deleted there")
		}
		return "", soon(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r.folder = wire.Location{Connection: folder.Connection, Path: path} // see tidy
	return path, nil
}

// folderAgain makes the folder for something that comes back from the trash, if it is gone.
func (s *Service) folderAgain(ctx context.Context, r *run, t transfer, folder wire.Location) error {
	if folder.Path == "" {
		return nil
	}
	_, err := s.folderFor(ctx, t.n, folder, func() (string, error) {
		err := s.ask(ctx, r, func() error { return s.files.MakeFolder(ctx, folder) }, folder.Connection)
		s.alive(r)
		return folder.Path, err
	})
	return soon(err)
}

// soon makes an item fail at once if a server has refused a folder for it. Nothing is transferred
// here, so the user looks at the screen and waits for the answer.
func soon(err error) error {
	if wire.CodeOf(err) == wire.CodeRemoteDenied {
		return lasting{err}
	}
	return err
}

// tidy removes the folder of an operation if the last thing in it has gone. Something that the
// database does not know can still be in it, and then it stays.
func (s *Service) tidy(r *run, thing wire.Location) {
	folder := above(thing)
	if !isOperation(folder.Path) {
		return
	}
	// The transfer may just use the folder for the next thing.
	s.mu.Lock()
	var made *madeFolder
	if m := s.memory[r.transfer]; m != nil {
		for things, f := range m.made {
			if things.Connection == folder.Connection && f.path == folder.Path {
				made = f
			}
		}
	}
	s.mu.Unlock()
	if made != nil {
		select {
		case made.turn <- struct{}{}:
			defer func() { <-made.turn }()
		case <-s.ctx.Done():
			return
		}
	}
	isUsed := false
	err := s.read(r, func(tx *sql.Tx) (err error) {
		isUsed, err = has(tx, "SELECT 1 FROM trash WHERE "+isInside, inside(folder)...)
		return err
	})
	s.mu.Lock()
	for other := range s.runs {
		isUsed = isUsed || other != r && other.folder == folder
	}
	if made != nil && !isUsed {
		made.path = ""
	}
	s.mu.Unlock()
	if err == nil && !isUsed {
		s.files.Tidy(s.ctx, folder)
	}
}

// Restore makes a transfer that brings back what another one has put into the trash, except for what is
// on its way back already.
func (s *Service) Restore(ctx context.Context, id string) (wire.Transfer, error) {
	return s.restore(ctx, func(tx *sql.Tx) ([]trashRow, error) {
		t, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errUnknown(id)
		}
		if err != nil {
			return nil, err
		}
		rows, err := list(tx, scanTrash, "SELECT "+trashColumns+" FROM trash WHERE transfer = ? AND upload = 0 ORDER BY item, n", t.n)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, wire.Errorf(wire.CodeBadRequest, "nothing of this transfer is in the trash")
		}
		restoring, err := restoring(tx, rows)
		if err != nil {
			return nil, err
		}
		other := restoring[rows[0].restore]
		rows = slices.DeleteFunc(rows, func(e trashRow) bool { return restoring[e.restore] != "" })
		if len(rows) == 0 {
			return nil, inUse(other, "everything that this transfer has put into the trash is on its way back already")
		}
		return rows, nil
	})
}

// RestoreTrash makes a transfer that brings back these entries of the trash.
func (s *Service) RestoreTrash(ctx context.Context, ids []string) (wire.Transfer, error) {
	if len(ids) == 0 {
		return wire.Transfer{}, wire.Errorf(wire.CodeBadRequest, "nothing was chosen").WithField("ids")
	}
	return s.restore(ctx, func(tx *sql.Tx) ([]trashRow, error) {
		rows, seen := make([]trashRow, 0, len(ids)), map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			e, err := scanTrash(tx.QueryRow("SELECT "+trashColumns+" FROM trash WHERE id = ?", id))
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wire.Errorf(wire.CodeNotFound, "nothing in the trash has the id %q; it may be back already", id)
			}
			if err != nil {
				return nil, err
			}
			rows = append(rows, e)
		}
		restoring, err := restoring(tx, rows)
		if err != nil {
			return nil, err
		}
		for _, e := range rows {
			at := shown(wire.Location{Connection: e.connection, Path: e.path})
			if other := restoring[e.restore]; other != "" {
				return nil, inUse(other, "%q is on its way back already", at)
			}
			if e.upload != 0 {
				var other string
				if err := tx.QueryRow("SELECT coalesce((SELECT id FROM transfers WHERE n = ?), '')", e.transfer).Scan(&other); err != nil {
					return nil, err
				}
				return nil, inUse(other, "%q is still on its way to the trash", at)
			}
		}
		return rows, nil
	})
}

// restoring returns the ids of the transfers that are on their way to bring some of these back, by their
// numbers.
func restoring(tx *sql.Tx, rows []trashRow) (map[int64]string, error) {
	ids := map[int64]string{0: ""}
	for _, e := range rows {
		if _, known := ids[e.restore]; known {
			continue
		}
		var id string
		err := tx.QueryRow("SELECT coalesce((SELECT id FROM transfers WHERE n = ? AND state IN ('active', 'paused')), '')", e.restore).Scan(&id)
		if err != nil {
			return nil, err
		}
		ids[e.restore] = id
	}
	return ids, nil
}

// restore makes a transfer that brings back what choose returns.
func (s *Service) restore(ctx context.Context, choose func(tx *sql.Tx) ([]trashRow, error)) (wire.Transfer, error) {
	return s.add(ctx, func(tx *sql.Tx) (request, error) {
		rows, err := choose(tx)
		if err != nil {
			return request{}, err
		}
		q := request{operation: wire.OperationRestore, onConflict: wire.KeepBoth}
		for _, e := range rows {
			q.chosen = append(q.chosen, wire.Location{Connection: e.connection, Path: e.path})
			q.items = append(q.items, item{
				how: byMove, state: queued, kind: e.kind, size: e.size, trash: e.n,
				source: wire.Location{Connection: e.connection, Path: e.place}, targetPath: e.path,
			})
		}
		return q, nil
	})
}

// nextFromTrash finds the place of what an item brings back, which can have changed since the transfer
// was made. The error is errWaits if the thing is inside of another one that the same transfer brings
// back. That goes first, so that nobody has to make its folder.
func (s *Service) nextFromTrash(r *run, t transfer, it *item) (e trashRow, err error) {
	outer, err := s.outerItem(r, t, it.n)
	if err != nil {
		return e, err
	}
	waits := false
	err = s.read(r, func(tx *sql.Tx) (err error) {
		if waits, err = has(tx, "SELECT 1 FROM items WHERE n = ? AND state IN ('queued', 'copying')", outer); err != nil || waits {
			return err
		}
		e, err = trashByNumber(tx, it.trash)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	switch {
	case err != nil:
		return e, err
	case waits:
		return e, s.wait(r, *it)
	case e.n == 0:
		return e, wire.Errorf(wire.CodePathNotFound, "%q is not in the trash any more", shown(wire.Location{Connection: it.source.Connection, Path: it.targetPath}))
	}
	it.source.Path = e.place
	return e, nil
}

// outerItem returns the item of the same transfer that brings back the folder in which the thing of
// another item is, or 0.
func (s *Service) outerItem(r *run, t transfer, item int64) (int64, error) {
	s.mu.Lock()
	m := s.memory[t.n]
	known := m != nil && m.outer != nil
	if known {
		defer s.mu.Unlock()
		return m.outer[item], nil
	}
	s.mu.Unlock()

	outer := map[int64]int64{}
	err := s.read(r, func(tx *sql.Tx) error {
		type thing struct {
			item  int64
			place wire.Location
		}
		all, err := list(tx, func(row scanner) (one thing, err error) {
			return one, row.Scan(&one.item, &one.place.Connection, &one.place.Path)
		}, `SELECT items.n, trash.connection, trash.place FROM items INDEXED BY items_by_state CROSS JOIN trash
			WHERE items.transfer = ? AND items.state IN ('queued', 'copying') AND trash.n = items.trash`, t.n)
		if err != nil {
			return err
		}
		places := map[wire.Location]int64{}
		for _, one := range all {
			places[one.place] = one.item
		}
		for _, one := range all {
			for at := above(one.place); at.Path != "" && outer[one.item] == 0; at = above(at) {
				outer[one.item] = places[at]
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.memory[t.n]; m != nil && m.outer == nil {
		m.outer = outer
	}
	return outer[item], nil
}

// Trash returns one page of what is in the trash of a connection, or of all of them if it is empty.
func (s *Service) Trash(ctx context.Context, connection, cursor string) (wire.Trash, error) {
	page := wire.Trash{Entries: []wire.TrashEntry{}}
	before := int64(math.MaxInt64)
	if cursor != "" {
		var err error
		if before, err = strconv.ParseInt(cursor, 10, 64); err != nil {
			return page, wire.Errorf(wire.CodeBadRequest, "this cursor is not from an earlier page").WithField("cursor")
		}
	}
	query, args := "SELECT "+trashColumns+" FROM trash WHERE upload = 0 AND n < ?", []any{before}
	if connection != "" {
		query, args = query+" AND connection = ?", append(args, connection)
	}
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := list(tx, scanTrash, query+" ORDER BY n DESC LIMIT ?", append(args, trashPage+1)...)
		if err != nil {
			return err
		}
		if len(rows) > trashPage {
			rows = rows[:trashPage]
			page.Next = new(strconv.FormatInt(rows[trashPage-1].n, 10))
		}
		restoring, err := restoring(tx, rows)
		if err != nil {
			return err
		}
		ids := map[int64]string{}
		for _, e := range rows {
			id, known := ids[e.transfer]
			if !known {
				if err := tx.QueryRow("SELECT coalesce((SELECT id FROM transfers WHERE n = ?), '')", e.transfer).Scan(&id); err != nil {
					return err
				}
				ids[e.transfer] = id
			}
			one := wire.TrashEntry{
				ID: e.id, Connection: e.connection, Path: e.path, Place: e.place, Kind: shownKind(e.kind),
				DeletedAt: e.createdAt, Transfer: id, Restoring: restoring[e.restore] != "",
			}
			if e.kind == file {
				one.Size = e.size
			}
			page.Entries = append(page.Entries, one)
		}
		return nil
	})
	return page, err
}

// InTrash returns how many things are in the trash of a connection.
func (s *Service) InTrash(ctx context.Context, connection string) (n int, err error) {
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT count(*) FROM trash WHERE connection = ?", connection).Scan(&n)
	})
	return n, err
}

// ForgetTrash removes what is in the trash of a connection from the list, and touches no file.
func (s *Service) ForgetTrash(ctx context.Context, connection string) error {
	var from []string
	err := s.db.Write(ctx, func(tx *sql.Tx) (err error) {
		from, err = list(tx, func(row scanner) (id string, err error) { return id, row.Scan(&id) },
			"SELECT DISTINCT transfers.id FROM trash JOIN transfers ON transfers.n = trash.transfer WHERE connection = ?", connection)
		if err != nil {
			return err
		}
		return exec(tx, sqlf("DELETE FROM trash WHERE connection = ?", connection))
	})
	for _, id := range from {
		s.changed(id)
	}
	return err
}
