package queue

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// trashPage is the number of entries in one page of the trash.
const trashPage = 200

// trashRow is a row of the table trash: one thing that is there, or on its way.
type trashRow struct {
	n          int64
	id         string // the same as that of the Move that has brought it there
	transfer   int64  // which can be gone
	transferID string
	run        string // the id of the run whose part has put it there, or ""; internal/jobs writes it
	connection string
	path       string // where it was
	place      string // where it is
	kind       string
	size       *int64     // of a file; for the original of a move to another connection, of all files in it
	mtime      *time.Time // of a file
	createdAt  time.Time  // when it has got there, and before that, when the first of it can have got there
	upload     int64      // its row in uploads, as long as nobody knows whether it has got there
	restore    int64      // the last transfer that was asked to bring it back or to delete it for good, perhaps with a folder around it
	erased     int64      // if a part of it can be gone for good, the number of the entry that was to be deleted then
	problem    *wire.ErrorPayload
	news       *wire.ErrorPayload // what the last erase that has found something else at the place has said, whatever problem says since
	newsAt     time.Time          // when that was, but later than everything that was there; the zero time in 1970 without news
	newsAfter  int64              // the highest number of a transfer then
	behind     string             // the last symbolic link on the way to it that the server has shown as a folder, or empty
	replaced   bool               // it is the old version of a file whose name a copy has got
	// movedTo is where the copy went of the original of a move to another connection, and seal what is known about that,
	// see internal/state.
	movedTo *wire.Location
	seal    sql.NullString
	refused int // how often an erase has left it because something was written into it
	// forgotten is the old path of something in it that was taken off the list although only that may have something, and
	// more is how many others there are. It is empty if there is none.
	forgotten string
	more      int
	isHidden  bool // see canBeHidden
	// Only for something in an object store, see relocate.go: how it was deleted, when the rules of the bucket can delete it
	// for good, see internal/state, how many objects it has, and the versions before that go with it.
	way     wire.Way
	until   sql.NullInt64
	objects *int64
	earlier wire.Versions
}

const trashColumns = "n, id, transfer, transfer_id, connection, path, place, kind, size, mtime, created_at, upload, restore, erased, problem, news, news_at, news_after, behind, replaced, moved_to, seal, refused, forgotten, more, coalesce(" + canBeHidden + ", 0), way, until, objects, earlier, earlier_bytes, run"

func scanTrash(row scanner) (trashRow, error) {
	var e trashRow
	var size sql.NullInt64
	var mtime, problem, news, movedTo sql.NullString
	var createdAt, newsAt int64
	err := row.Scan(&e.n, &e.id, &e.transfer, &e.transferID, &e.connection, &e.path, &e.place, &e.kind, &size, &mtime, &createdAt, &e.upload, &e.restore,
		&e.erased, &problem, &news, &newsAt, &e.newsAfter, &e.behind, &e.replaced, &movedTo, &e.seal, &e.refused, &e.forgotten, &e.more, &e.isHidden,
		&e.way, &e.until, &e.objects, &e.earlier.Count, &e.earlier.Bytes, &e.run)
	if err != nil {
		return trashRow{}, err
	}
	if size.Valid {
		e.size = &size.Int64
	}
	e.createdAt, e.newsAt = time.UnixMilli(createdAt).UTC(), time.UnixMilli(newsAt).UTC()
	var errs [4]error
	e.mtime, errs[0] = unpackTime(mtime)
	e.problem, errs[1] = unpackReason(problem)
	e.news, errs[2] = unpackReason(news)
	if movedTo.Valid {
		errs[3] = json.Unmarshal([]byte(movedTo.String), &e.movedTo)
	}
	return e, damaged(errors.Join(errs[:]...))
}

// fileSize is its size, if it is a file.
func (e trashRow) fileSize() *int64 {
	if e.kind != file {
		return nil
	}
	return e.size
}

// isCounted reports whether its size is that of all files in it: the originals of a move were counted, and so is everything
// in an object store.
func (e trashRow) isCounted() bool { return e.movedTo != nil || e.way != "" }

// shownSize is that of all files in it, if anybody knows it. After an erase has begun, nobody has counted what is left.
func (e trashRow) shownSize() *int64 {
	switch {
	case e.isCounted() && e.erased == 0:
		return e.size
	case e.way == wire.WayVersions: // a part of a file too can be gone, see mark
		return nil
	}
	return e.fileSize()
}

// canComeBack is the condition for entries that can be put back. After an erase has begun, what is left of a thing need not
// be where it was. But what a bucket only hides comes back object by object, each as it was.
const canComeBack = "(erased = 0 OR way = 'versions')"

func (e trashRow) canComeBack() bool { return e.erased == 0 || e.way == wire.WayVersions }

// at is its place in the trash.
func (e trashRow) at() wire.Location { return wire.Location{Connection: e.connection, Path: e.place} }

// goesWith reports whether it is inside of something at a place, in this spelling, and goes along with that. Behind a link,
// it is somewhere else.
func (e trashRow) goesWith(place string) bool {
	return strings.HasPrefix(e.place, place+"/") && (e.behind == "" || !isIn(e.behind, place))
}

// was is its old place.
func (e trashRow) was() wire.Location { return wire.Location{Connection: e.connection, Path: e.path} }

// known is the place that the user knows. What a bucket only hides is not at its place in the trash.
func (e trashRow) known() wire.Location {
	if e.way == wire.WayVersions {
		return e.was()
	}
	return e.at()
}

func trashByNumber(tx *sql.Tx, n int64) (trashRow, error) {
	return scanTrash(tx.QueryRow("SELECT "+trashColumns+" FROM trash WHERE n = ?", n))
}

// writeTrash writes down that a thing is about to go to the trash. The row is there already if an
// earlier try was given up.
func writeTrash(tx *sql.Tx, t transfer, it item, u upload) error {
	since := time.Now().UnixMilli()
	if last := it.seen.Rest; last != nil && last.Since != 0 { // the last try has put a part of it there
		since = last.Since
	}
	var mtime any
	if it.kind == file && u.way == "" { // that of a folder changes with everything that is done in it, and a copy can have another one
		mtime = packTime(it.mtime)
	}
	var movedTo, seal any
	if it.isOriginal() {
		var goal string
		if err := tx.QueryRow("SELECT target_path FROM items WHERE n = ?", it.parent).Scan(&goal); err != nil {
			return err
		}
		movedTo, seal = packJSON(wire.Location{Connection: t.target.Connection, Path: goal}), noSeal
	}
	return exec(tx, sqlf(`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, size, mtime, created_at, upload, moved_to, seal, way)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO UPDATE SET place = excluded.place, place_key = excluded.place_key, upload = excluded.upload, moved_to = excluded.moved_to, seal = excluded.seal,
			created_at = iif(excluded.way = '', created_at, excluded.created_at)`,
		u.Item, t.n, t.id, it.n, u.Source.Connection, u.Source.Path, u.Target.Path, key(u.Target.Path, true), it.kind, packSize(it.size), mtime, since, u.n, movedTo, seal, u.way))
}

// arrived writes down that a thing has got into the trash, or that it was given up to find out, see doubt. In an object store
// that can take days, and the days of a rule count for each object from its own arrival. So they begin with the time that the
// entry has had so far: it was written before the first object went.
func arrived(tx *sql.Tx, u upload) error {
	first, err := begunAt(tx, u)
	if err != nil {
		return err
	}
	return exec(tx,
		sqlf("UPDATE trash SET upload = 0, created_at = ?, until = ? WHERE id = ? AND upload = ?", time.Now().UnixMilli(), u.until(time.UnixMilli(first)), u.Item, u.n),
		onlyOne(u.Target, "id", u.Item))
}

// begunAt returns the time that the entry of a thing has as long as it is on its way to the trash. It is 0 without an entry:
// the user can have taken the whole trash off the list, with its connection.
func begunAt(tx *sql.Tx, u upload) (at int64, err error) {
	err = tx.QueryRow("SELECT coalesce((SELECT created_at FROM trash WHERE id = ? AND upload = ?), 0)", u.Item, u.n).Scan(&at)
	return at, err
}

// onlyOne removes all entries with a place but the one that has just got there. A rename replaces nothing,
// so the others are wrong, and whoever deletes one of them for good would delete this one. That is not
// known before the rename: if there is something, the new thing gets another name. What a bucket keeps is not at its
// place, and no rename says anything about it.
func onlyOne(at wire.Location, column string, value any) statement {
	return sqlf("DELETE FROM trash WHERE connection = ? AND place_key = ? AND place = ? AND way <> 'versions' AND "+column+" <> ?", at.Connection, key(at.Path, true), at.Path, value)
}

// tellTrash is the change of the entry that an item brings back: it has the reason if that has failed. If
// the entry has got another place meanwhile, the reason is not about that. See also lastingProblem.
func (it item) tellTrash() []statement {
	if it.trash == 0 {
		return nil
	}
	return []statement{sqlf("UPDATE trash SET "+newProblem("(SELECT error FROM items WHERE n = ?1 AND state IN ('failed', 'skipped'))")+" WHERE n = ?2 AND place = ?3", it.n, it.trash, it.source.Path)}
}

// inTrashOf returns what is in the trash at a path or below it, and perhaps some more. What a bucket keeps is not there,
// and stays where it is when a folder around it gets another place.
func inTrashOf(tx *sql.Tx, at wire.Location) ([]trashRow, error) {
	return list(tx, scanPlace, "SELECT "+placeColumns+" FROM trash WHERE way <> 'versions' AND "+isInside, inside(at)...)
}

const placeColumns = "n, path, place, behind"

func scanPlace(row scanner) (e trashRow, err error) {
	return e, row.Scan(&e.n, &e.path, &e.place, &e.behind)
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
//
// If the move was given up before somebody has found out how it has ended, another folder can have had the old place
// meanwhile, with an old trash in it. So the folders of operations are among these paths too, unless they are at the
// new place and only there: one operation can have a folder in both.
func (s *Service) namesakes(r *run, u upload, it item, ignoreCase bool) (map[string]bool, error) {
	if holdsNothing(it.kind) && (it.trash != 0 || !isInTrash(u.Source.Path)) {
		return nil, nil // see moveTrash
	}
	source, others, operations := u.Source.Path, map[string]bool{}, map[string]bool{}
	wasGivenUp := u.last != 0 && u.last != allEntries // a part has been asked for by itself
	err := s.read(r, func(tx *sql.Tx) error {
		rows, err := inTrashOf(tx, u.Source)
		for _, e := range rows {
			for _, path := range []string{e.path, e.place} {
				if head := headOf(path, source); head != source && within(path, source, ignoreCase) {
					others[head] = true
				}
			}
			if wasGivenUp && e.n != it.trash && within(e.place, source, ignoreCase) {
				operations[operationOn(e.place, strings.Count(source, "/"))] = true
			}
		}
		if err != nil || !wasGivenUp {
			return err
		}
		all, err := findDoubts(tx)
		for _, path := range all.partsIn(u.Source, ignoreCase) {
			operations[path] = true
		}
		delete(operations, "")
		return err
	})
	if err != nil {
		return nil, err
	}
	if u.way != "" { // a name in an object store is exactly what it is
		for path := range others {
			others[path] = true
		}
		return others, nil
	}
	for path := range others {
		isThere, err := s.has(s.ctx, r, wire.Location{Connection: u.Source.Connection, Path: path})
		if saysNothing(err) {
			return nil, err
		}
		others[path] = isThere || err != nil
	}
	isUsed := false // whether something is at the old place
	if len(operations) > 0 {
		if isUsed, err = s.has(s.ctx, r, u.Source); saysNothing(err) {
			return nil, err
		}
		isUsed = isUsed || err != nil
	}
	for path := range operations {
		isThere, err := s.has(s.ctx, r, wire.Location{Connection: u.Source.Connection, Path: rebase(path, u.Source.Path, u.Target.Path)})
		if isThere && isUsed {
			var isLeft bool
			isLeft, err = s.has(s.ctx, r, wire.Location{Connection: u.Source.Connection, Path: path})
			isThere = !isLeft && err == nil
		}
		if saysNothing(err) {
			return nil, err
		}
		others[path] = !isThere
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
// the transfers that have put that there are returned, because they have news. changed is for dropDoubts.
func moveTrash(tx *sql.Tx, u upload, it item, ignoreCase bool, others map[string]bool, changed *places) (from []string, err error) {
	var rows []trashRow
	if it.trash != 0 { // whose row can have an older place, if something above it was moved meanwhile
		own, err := trashByNumber(tx, it.trash)
		if err == nil {
			rows = append(rows, own)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	isAlone := holdsNothing(it.kind)
	if !isAlone || it.trash == 0 && isInTrash(u.Source.Path) {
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
	isWithin := goesAlong(u, ignoreCase, others)
	goesAlong := func(path string) bool {
		return isWithin(path) && !(isAlone && strings.Count(path, "/") > strings.Count(u.Source.Path, "/"))
	}
	if err := followDoubts(tx, u, goesAlong, changed); err != nil {
		return nil, err
	}
	var oldPath, newPath string // of the folder of what has moved along
	if u.step == byMove && len(rows) > 0 {
		if oldPath, newPath, err = pathsOf(tx, u); err != nil {
			return nil, err
		}
	}
	for _, e := range rows {
		// In an object store, everything inside gets its new place before the originals go, see seal, and the thing itself at
		// the end. What is inside of the old place by then was deleted later, and stays there.
		if isItself := e.n == it.trash || e.place == u.Source.Path; u.phase == PhaseCopy && isItself || u.phase == PhaseRemove && !isItself {
			continue
		}
		place, path := u.Target.Path, e.path
		if e.n != it.trash {
			if !goesAlong(e.place) || u.step == toTrash && e.place == u.Source.Path {
				continue // what was deleted later has an entry of its own, see isApart
			}
			place = rebase(e.place, u.Source.Path, u.Target.Path)
		}
		// What has come back can be in the trash again by the time that somebody finds out. Then it is there as
		// a part of a folder, or it has got a newer entry, which can be gone for good since.
		if folder, _ := split(place); !isOperation(folder) || u.step == byMove && place == u.Target.Path {
			id, err := takeOff(tx, e)
			if err != nil {
				return nil, err
			}
			from = appendNew(from, id)
			continue
		}
		// It goes back into its folder also if that has another name now. But if the folder goes to the
		// trash or comes from there, the old path is still the right one.
		if oldPath != "" && within(path, oldPath, ignoreCase) && !others[headOf(path, oldPath)] {
			path = rebase(path, oldPath, newPath)
		}
		behind := e.behind
		if isIn(behind, u.Source.Path) { // the link has moved along
			behind = rebase(behind, u.Source.Path, u.Target.Path)
		}
		if !strings.HasPrefix(place, behind+"/") {
			behind = ""
		}
		if err := exec(tx,
			// What was wrong was about its last place. Whoever takes everything off the list that is missing must
			// not take this.
			sqlf("UPDATE trash SET place = ?, place_key = ?, path = ?, problem = "+lastingProblem+", behind = ? WHERE n = ?", place, key(place, true), path, behind, e.n),
			onlyOne(wire.Location{Connection: u.Target.Connection, Path: place}, "n", e.n)); err != nil {
			return nil, err
		}
	}
	return from, nil
}

// goesAlong returns a function that reports whether a path gets another one with a move.
func goesAlong(u upload, ignoreCase bool, others map[string]bool) func(path string) bool {
	source := key(u.Source.Path, ignoreCase)
	return func(path string) bool {
		switch {
		case !isIn(key(path, ignoreCase), source):
			return false
		case len(others) == 0:
			return true
		}
		return !others[headOf(path, u.Source.Path)] && !others[operationOn(path, strings.Count(u.Source.Path, "/"))]
	}
}

// pathsOf returns both places of a move as the paths that they had before they or anything around them was deleted. If
// only a folder of an operation was found, as a part of what was moved, they are those of the folder with that trash.
// But for something that comes back from the trash, the first one is its place there.
func pathsOf(tx *sql.Tx, u upload) (from, to string, err error) {
	from, to = u.Source.Path, u.Target.Path
	isPart := isOperation(from) && isOperation(to)
	if isPart {
		from, to = trashOwner(from), trashOwner(to)
	}
	if from, err = pathOf(tx, wire.Location{Connection: u.Source.Connection, Path: from}, isPart); err == nil {
		to, err = pathOf(tx, wire.Location{Connection: u.Target.Connection, Path: to}, true)
	}
	return from, to, err
}

// pathOf returns the path that something had before the folder around it was deleted, or with itself, before it was
// deleted itself. By the time that somebody finds out about a move, both its places can be in the trash.
func pathOf(tx *sql.Tx, at wire.Location, itself bool) (path string, err error) {
	around := at
	if !itself {
		around = above(at)
	}
	for ; isInTrash(around.Path); around = above(around) {
		rows, err := list(tx, scanPlace, "SELECT "+placeColumns+" FROM trash WHERE connection = ? AND place_key = ? AND place = ?", around.Connection, key(around.Path, true), around.Path)
		if err != nil {
			return "", err
		}
		if len(rows) > 0 {
			at.Path = rebase(at.Path, around.Path, rows[0].path)
			around = at
		}
	}
	return at.Path, nil
}

// takeOff removes an entry and returns the transfer that has put the thing there, or "" if that is gone.
func takeOff(tx *sql.Tx, e trashRow) (transfer string, err error) {
	err = tx.QueryRow("SELECT coalesce((SELECT id FROM transfers WHERE n = trash.transfer), '') FROM trash WHERE n = ?", e.n).Scan(&transfer)
	if err == nil {
		err = exec(tx, sqlf("DELETE FROM trash WHERE n = ?", e.n))
	}
	return transfer, err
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

// trashOwner returns the folder to whose trash a folder of an operation belongs.
func trashOwner(operation string) string {
	folder, _ := split(operation)
	if owner, name := split(folder); IsTrash(name) {
		return owner
	}
	return folder
}

// operationOn returns the first folder of an operation on the way to a place, or "" if there is none. The first names
// of the path do not count, as many as skip says.
func operationOn(place string, skip int) string {
	for i, c := range place + "/" {
		if c != '/' {
			continue
		}
		if skip--; skip < 0 && isOperation(place[:i]) {
			return place[:i]
		}
	}
	return ""
}

// isMadeByUs reports whether a folder has exactly the name of a trash. IsTrash is also true for every other name that
// begins like that.
func isMadeByUs(name string) bool {
	folded := key(name, true)
	return folded == key(TrashName, true) || folded == key(VisibleTrashName, true) || IsTrash(name) && operation.MatchString(operationIn(strings.ToLower(name)))
}

// operationName is the name of the folder in which a transfer collects what it deletes in one place. It
// says when that was, also to people and after the database is lost.
func (t transfer) operationName() string {
	return t.createdAt.UTC().Format("2006-01-02_150405") + "_" + strings.TrimPrefix(t.id, "t_")
}

// madeFolder is a folder that a transfer has made for the things that it moves, or has seen in an object store. If it
// deletes or moves thousands of files of one folder, one request for their new place is enough.
type madeFolder struct {
	turn chan struct{} // has room for the one step that asks the server for the folder
	path string        // empty as long as nobody has made it; guarded by the lock of the service
}

// folderFor returns the folder that a transfer has made or seen for the things of another one, and calls ask if there is none yet. uses hears
// of it before the next one has its turn, and must not take the lock.
func (s *Service) folderFor(ctx context.Context, transfer int64, things wire.Location, uses func(path string), ask func() (string, error)) (string, error) {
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
	if path != "" {
		uses(path)
	}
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
	uses(path)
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
	uses := func(path string) { r.folder = wire.Location{Connection: folder.Connection, Path: path} } // see tidyFolder
	path, err := s.folderFor(ctx, t.n, folder, uses, func() (path string, err error) {
		// Not even a pause interrupts it, because then nobody would know the folder and remove it again.
		err = s.ask(s.ctx, r, func() (err error) {
			path, err = s.files.TrashFolder(s.ctx, folder, t.operationName())
			return err
		}, folder)
		s.mu.Lock()
		if err == nil { // before the next step has its turn, see tidyFolder
			r.folder = wire.Location{Connection: folder.Connection, Path: path}
		}
		s.mu.Unlock()
		s.alive(r)
		return path, err
	})
	if err != nil {
		if errors.Is(err, ErrCannotMove) || errors.Is(err, errors.ErrUnsupported) {
			if t.takesAway() {
				return "", wire.Errorf(wire.CodeCannotMove, "this connection cannot have a trash, so nothing can be taken away from it; copy it, and delete the original with another program")
			}
			return "", wire.Errorf(wire.CodeCannotMove, "this connection cannot have a trash, so nothing can be deleted there")
		}
		return "", soon(err)
	}
	return path, nil
}

// folderAgain makes the folder for something that comes back from the trash, if it is gone.
func (s *Service) folderAgain(ctx context.Context, r *run, t transfer, folder wire.Location) error {
	if folder.Path == "" {
		return nil
	}
	_, err := s.folderFor(ctx, t.n, folder, func(string) {}, func() (string, error) {
		err := s.ask(ctx, r, func() error { return s.files.MakeFolder(ctx, folder) }, folder)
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
func (s *Service) tidy(r *run, thing wire.Location) { s.tidyFolder(r, above(thing)) }

func (s *Service) tidyFolder(r *run, folder wire.Location) {
	if !isOperation(folder.Path) {
		return
	}
	s.mu.Lock()
	if r.folder == folder { // or of two steps that end at the same moment, each would leave it to the other one
		r.folder = wire.Location{}
	}
	if r.emptied == folder { // this is the look for it, and another step can use the folder anew after that
		r.emptied = wire.Location{}
	}
	// The transfer may just use the folder for the next thing.
	var made *madeFolder
	if m := s.memory[r.transfer]; m != nil {
		for things, f := range m.made {
			switch {
			case things.Connection != folder.Connection:
			case f.path == folder.Path:
				made = f
			case f.path == "" && slices.Contains(trashOf(wire.Location{Connection: things.Connection, Path: join(things.Path, "something")}, operationIn(folder.Path)), folder):
				if made = f; len(f.turn) > 0 { // a step is just making it for its own thing, and has no answer yet; it removes the folder itself if nothing comes to it
					s.mu.Unlock()
					return
				}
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
	at := s.atServer(folder)
	s.mu.Lock()
	for other := range s.runs {
		if other != r && !isUsed && other.folder != (wire.Location{}) && s.atServer(other.folder) == at { // also through another connection
			other.emptied, isUsed = other.folder, true // it can have done its work already, and then it looks again at its end
		}
	}
	if made != nil && !isUsed {
		made.path = ""
	}
	if m := s.memory[r.transfer]; m != nil && !isUsed {
		for things, f := range m.made { // the steps through another connection remember it too
			if things.Connection != folder.Connection && isOperation(f.path) && s.atServer(wire.Location{Connection: things.Connection, Path: f.path}) == at {
				f.path = ""
			}
		}
	}
	s.mu.Unlock()
	if err == nil && !isUsed {
		s.files.Tidy(s.ctx, folder)
	}
}

// Restore makes a transfer that brings back what another one has put into the trash, except for what is
// on its way already or not complete any more.
//
// What programs have deleted in a volume before the server had it, or a newer version of it, waits to be sent again. If the server gets an
// older version back at the same place, that comes first, because the sending waits for this transfer, and then replaces it.
func (s *Service) Restore(ctx context.Context, id string) (wire.Transfer, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return wire.Transfer{}, err
	}
	which, sendAgain := "", func(*sql.Tx) error { return nil }
	var news changes.News
	if t.Volume != nil {
		which = " AND replaced = 0"
		sendAgain = func(tx *sql.Tx) (err error) {
			news, err = retryDeleted(tx, id)
			return err
		}
	}
	isOnlyHere := false
	found, err := s.restore(ctx, func(tx *sql.Tx) ([]trashRow, error) {
		t, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errUnknown(id)
		}
		if err != nil {
			return nil, err
		}
		if t.copies() && !t.takesAway() {
			return nil, wire.Errorf(wire.CodeBadRequest, "a copy cannot be undone as a whole; the old versions of files that it has replaced are in the trash, and can be put back from there one by one")
		}
		if err := refuseTooEarly(tx, []trashRow{{transfer: t.n}}); err != nil {
			return nil, err
		}
		rows, err := list(tx, scanTrash, "SELECT "+trashColumns+" FROM trash WHERE transfer = ? AND upload = 0 AND "+canComeBack+which+" ORDER BY item, n", t.n)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 && t.isVolume() {
			return nil, errOnlyHere
		}
		if len(rows) == 0 {
			return nil, wire.Errorf(wire.CodeBadRequest, "nothing of this transfer is in the trash that can be put back")
		}
		askers, err := findAskers(tx, rows)
		if err != nil {
			return nil, err
		}
		first := askers.refuse(rows[0])
		rows = slices.DeleteFunc(rows, func(e trashRow) bool { return askers.refuse(e) != nil })
		if len(rows) == 0 {
			return nil, first
		}
		return rows, nil
	}, sendAgain)
	if errors.Is(err, errOnlyHere) { // so there is nothing to do at the server
		isOnlyHere = true
		if err = s.db.Write(ctx, sendAgain); err == nil && len(news.Changes) == 0 {
			err = wire.Errorf(wire.CodeBadRequest, "nothing of this transfer can be put back")
		}
	}
	if err != nil {
		return wire.Transfer{}, err
	}
	if len(news.Changes) > 0 {
		s.changed(id)
		s.report(news)
		s.nudgeSoon()
	}
	if isOnlyHere { // the same transfer, of which less can be put back now
		return s.Get(ctx, id)
	}
	return found, nil
}

// errOnlyHere means that nothing of a deletion is in the trash of the server.
var errOnlyHere = errors.New("the server has nothing of it")

// RestoreTrash makes a transfer that brings back these entries of the trash.
func (s *Service) RestoreTrash(ctx context.Context, ids []string) (wire.Transfer, error) {
	return s.restore(ctx, func(tx *sql.Tx) ([]trashRow, error) {
		rows, err := entries(tx, ids)
		if err != nil {
			return nil, err
		}
		for _, e := range rows {
			if !e.canComeBack() {
				return nil, errErased(e)
			}
		}
		return rows, refuseTooEarly(tx, rows)
	}, nil)
}

// refuseTooEarly returns in_use as long as a deletion that has put one of these into the trash still brings something there
// that nobody can stop any more. What came back then would be only a part, and look like everything.
func refuseTooEarly(tx *sql.Tx, rows []trashRow) error {
	seen := map[int64]bool{}
	for _, e := range rows {
		if seen[e.transfer] {
			continue
		}
		seen[e.transfer] = true
		var id string
		var on wire.Location
		err := tx.QueryRow("SELECT coalesce((SELECT id FROM transfers WHERE n = uploads.transfer), ''), source_connection, source_path FROM uploads WHERE transfer = ? AND step = 'trash' AND "+goesForward+" ORDER BY n LIMIT 1",
			e.transfer).Scan(&id, &on.Connection, &on.Path)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		return inUse(id, "nothing of this deletion can be put back yet, because %q is still on its way to the trash; wait until that has ended, or resume it if it is paused", shown(on))
	}
	return nil
}

func errErased(e trashRow) error {
	return wire.Errorf(wire.CodeChanged, "a part of %q can be gone, because deleting it for good has begun; it cannot be put back any more", shown(e.was()))
}

// askers are the transfers that are on their way to bring back something in the trash or to delete it for
// good, by their numbers, and those that have put something there of which nobody knows yet whether it
// has arrived.
type askers map[int64]transfer

func findAskers(tx *sql.Tx, rows []trashRow) (askers, error) {
	all := askers{0: {}}
	for _, e := range rows {
		for _, n := range []int64{e.restore, e.transfer} {
			if _, known := all[n]; known || n == e.transfer && e.upload == 0 {
				continue
			}
			t, err := transferByNumber(tx, n)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if n == e.restore && t.state != active && t.state != paused {
				t = transfer{}
			}
			all[n] = t
		}
	}
	return all, nil
}

// refuse returns in_use if one of them is on its way with an entry, or if that has not even got into the
// trash.
func (all askers) refuse(e trashRow) error {
	t := all[e.restore]
	switch {
	case t.erases():
		return inUse(t.id, "%q is being deleted for good", shown(e.was()))
	case t.id != "":
		return inUse(t.id, "%q is on its way back already", shown(e.was()))
	case e.upload != 0:
		return inUse(all[e.transfer].id, "%q is still on its way to the trash", shown(e.was()))
	}
	return nil
}

// restore makes a transfer that brings back what choose returns. also belongs to the same transaction, unless it is nil.
func (s *Service) restore(ctx context.Context, choose func(tx *sql.Tx) ([]trashRow, error), also func(tx *sql.Tx) error) (wire.Transfer, error) {
	return orNoRoom(s.add(ctx, func(tx *sql.Tx) (request, error) {
		rows, err := choose(tx)
		if err != nil {
			return request{}, err
		}
		q := request{operation: wire.OperationRestore, onConflict: wire.KeepBoth, also: also}
		for _, e := range rows {
			q.chosen = append(q.chosen, wire.Location{Connection: e.connection, Path: e.path})
			q.items = append(q.items, item{
				how: byMove, state: queued, kind: e.kind, size: e.fileSize(), trash: e.n,
				source: wire.Location{Connection: e.connection, Path: e.place}, targetPath: e.path, seen: inTrashAt(e),
			})
		}
		return q, nil
	}))
}

// nextFromTrash finds the place of what an item brings back, which can have changed since the transfer
// was made. The error is errWaits if the thing is inside of another one that the same transfer brings
// back. That goes first, so that nobody has to make its folder.
func (s *Service) nextFromTrash(r *run, t transfer, it *item) (e trashRow, err error) {
	outer, err := s.outerItems(r, t)
	if err != nil {
		return e, err
	}
	var first int64
	var halfBack *item
	err = s.read(r, func(tx *sql.Tx) (err error) {
		if first, halfBack, err = stillAround(tx, outer, it.n); err != nil || first != 0 {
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
	case first != 0:
		return e, s.wait(r, *it, first, nil)
	case e.n == 0:
		return e, wire.Errorf(wire.CodePathNotFound, "%q is not in the trash any more", shown(wire.Location{Connection: it.source.Connection, Path: it.targetPath}))
	}
	it.source.Path = e.place
	switch {
	case !e.canComeBack(): // since the last try
		return e, errErased(e)
	case halfBack != nil:
		return e, lasting{wire.Errorf(wire.CodeInUse, "%q stays in the trash until all of the folder %q around it is back; try again, and both come back one after the other", shown(it.goal(t)), shown(halfBack.goal(t)))}
	}
	return e, nil
}

// stillAround looks at the folders around the thing of an item that the same transfer brings back. first is the outermost one
// that is still to come, or 0, because all others wait for that as well. If there is none, halfBack is one that has failed
// after its originals could go: the next try finds what is inside of them by its copy, so that has to stay beside it. If
// somebody has begun to delete the folder for good, there is no next try.
func stillAround(tx *sql.Tx, outer map[int64]int64, n int64) (first int64, halfBack *item, err error) {
	for range outer {
		if n = outer[n]; n == 0 {
			break
		}
		it, err := itemByNumber(tx, n)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, nil, err
		}
		if err != nil || it.state == done { // and everything inside has gone with it
			break
		}
		switch {
		case it.state == queued || it.state == copying:
			first = n
		case halfBack == nil && it.seen.Rest != nil && it.seen.Rest.Way == wire.WayCopy:
			switch e, err := trashByNumber(tx, it.trash); {
			case err != nil && !errors.Is(err, sql.ErrNoRows):
				return 0, nil, err
			case err == nil && e.canComeBack():
				halfBack = &it
			}
		}
	}
	return first, halfBack, nil
}

// outerItems returns by its number, for each item of a transfer, the one that brings back the nearest folder around its thing.
func (s *Service) outerItems(r *run, t transfer) (map[int64]int64, error) {
	s.mu.Lock()
	m := s.memory[t.n]
	known := m != nil && m.outer != nil
	if known {
		defer s.mu.Unlock()
		return m.outer, nil
	}
	s.mu.Unlock()

	outer := map[int64]int64{}
	err := s.read(r, func(tx *sql.Tx) error {
		type thing struct {
			item        int64
			place, goal wire.Location
		}
		// Once the originals of a folder can go in an object store, what is inside of it has its new place already, see seal. That
		// stays so if the folder has failed then, also for the next try.
		all, err := list(tx, func(row scanner) (one thing, err error) {
			err = row.Scan(&one.item, &one.place.Connection, &one.place.Path, &one.goal.Path)
			one.goal.Connection = one.place.Connection
			return one, err
		}, `SELECT items.n, trash.connection, trash.place, coalesce((SELECT target_path FROM uploads WHERE item = items.n AND way = 'copy' AND phase = 'remove'),
				iif(seen ->> '$.rest.way' = 'copy', seen ->> '$.rest.to', NULL), '')
			FROM items INDEXED BY items_by_state CROSS JOIN trash
			WHERE items.transfer = ? AND items.state IN ('queued', 'copying', 'failed') AND (items.state <> 'failed' OR seen ->> '$.rest.way' = 'copy') AND trash.n = items.trash`, t.n)
		if err != nil {
			return err
		}
		places := map[wire.Location]int64{}
		for _, one := range all {
			places[one.place], places[one.goal] = one.item, one.item
		}
		for _, one := range all {
			for at := above(one.place); at.Path != "" && outer[one.item] == 0; at = above(at) {
				outer[one.item] = places[at]
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.memory[t.n]; m != nil && m.outer == nil {
		m.outer = outer
	}
	return outer, nil
}

// Trash returns one page of what is in the trash and matches.
func (s *Service) Trash(ctx context.Context, which wire.TrashFilter, cursor string) (wire.Trash, error) {
	page := wire.Trash{Entries: []wire.TrashEntry{}}
	before := int64(math.MaxInt64)
	if cursor != "" {
		var err error
		if before, err = strconv.ParseInt(cursor, 10, 64); err != nil {
			return page, wire.Errorf(wire.CodeBadRequest, "this cursor is not from an earlier page").WithField("cursor")
		}
	}
	query, args := "SELECT "+trashColumns+" FROM trash WHERE upload = 0 AND n < ?", []any{before}
	if which.Connection != nil {
		query, args = query+" AND connection = ?", append(args, *which.Connection)
	}
	if which.Before != nil {
		query, args = query+" AND created_at < ?", append(args, which.Before.UnixMilli())
	}
	if which.Replaced != nil {
		query, args = query+" AND replaced = ?", append(args, *which.Replaced)
	}
	if which.Transfer != nil {
		query, args = query+" AND transfer_id = ?", append(args, *which.Transfer)
	}
	if which.Run != nil {
		query, args = query+" AND run = ?", append(args, *which.Run)
	}
	if err := checkFilter(which); err != nil {
		return page, err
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
		if cursor == "" {
			all, err := s.selectTrash(tx, which, nil)
			if err != nil {
				return err
			}
			page.Totals = &all.totals
		}
		askers, err := findAskers(tx, rows)
		if err != nil {
			return err
		}
		doubts, err := findDoubts(tx)
		if err != nil {
			return err
		}
		held, err := holds(tx, rows)
		if err != nil {
			return err
		}
		for _, e := range rows {
			one := e.show(doubts.about(e) != nil)
			one.Holds = held[e.at()]
			if t := askers[e.restore]; t.id != "" {
				one.Erasing = t.erases()
				one.Restoring = !one.Erasing
			}
			if err := tx.QueryRow("SELECT coalesce((SELECT id FROM transfers WHERE n = ?), '')", e.transfer).Scan(&one.Transfer); err != nil {
				return err
			}
			page.Entries = append(page.Entries, one)
		}
		return nil
	})
	return page, err
}

// show returns an entry as clients see it, without what only other tables know.
func (e trashRow) show(isUnclear bool) wire.TrashEntry {
	one := wire.TrashEntry{
		ID: e.id, Connection: e.connection, Path: e.path, Place: e.known().Path, Way: cmp.Or(e.way, wire.WayFolder), Kind: shownKind(e.kind), DeletedAt: e.createdAt,
		Incomplete: e.erased != 0, Unclear: isUnclear, Unproven: e.isUnproven(), Problem: e.shownProblem(isUnclear), Mark: e.shownMark(isUnclear),
		Replaced: e.replaced, MovedTo: e.movedTo, Size: e.shownSize(),
	}
	if e.erased == 0 { // see shownSize
		one.Objects, one.Earlier = e.objects, e.earlier
	}
	if one.UntilUnknown = e.until.Valid && e.until.Int64 == 0; e.until.Int64 != 0 {
		one.Until = new(time.UnixMilli(e.until.Int64).UTC())
	}
	return one
}

// shownProblem is the problem that the list shows. What is not proven always has one, unless nobody knows whether it is
// here at all: then there is nothing to look at yet.
func (e trashRow) shownProblem(isUnclear bool) *wire.ErrorPayload {
	last := e.lastProblem()
	switch isUnproven := e.isUnproven() && !isUnclear; {
	case isUnproven && e.forgotten != "":
		problem, reason := wire.ErrorPayload{Code: wire.CodeChanged}, ""
		switch {
		case last != nil && slices.Contains([]wire.Code{wire.CodeChanged, wire.CodePathNotFound, wire.CodeCannotErase}, last.Code): // as in newProblem
			problem, reason = *last, last.Message+". And "
		case e.news != nil:
			reason = e.news.Message + ". And "
		}
		name := shown(wire.Location{Connection: e.connection, Path: e.forgotten})
		what := fmt.Sprintf("%q is", name)
		if e.more > 0 {
			what = fmt.Sprintf("%q and %d more are", name, e.more)
		}
		problem.Message = fmt.Sprintf("%s%s inside of it, and may have something that is nowhere else. This list does not have that any more, so look for it before you delete %q for good", reason, what, shown(e.was()))
		return &problem
	case isUnproven && last == nil: // somebody else has found out where it is, and nobody has compared it
		return &wire.ErrorPayload{Code: wire.CodeChanged, Message: fmt.Sprintf("nobody has compared %q with its copy since it is in the trash; look at both before you delete it for good", shown(e.was()))}
	}
	return last
}

// lastProblem says why the last try has failed. News stay in it: somebody can have wanted to put the thing back since, or have brought
// it here again with the folder around it, and has not read of them by that.
func (e trashRow) lastProblem() *wire.ErrorPayload {
	switch {
	case e.news == nil || e.problem != nil && e.problem.Message == e.news.Message:
		return e.problem
	case e.problem == nil:
		return e.news
	}
	both := *e.problem
	both.Message += "; and an erase before that has left it alone: " + e.news.Message
	return &both
}

// toRead returns what somebody has to read before he deletes the thing for good, or nil. Why a later try has failed is not in it. Without
// news, it is not about what the server has there, and goes with the next try, or nobody has compared an original yet.
func (e trashRow) toRead(isUnclear bool) *wire.ErrorPayload {
	if e.news != nil {
		e.problem, e.news = e.news, nil
	}
	if reason := e.shownProblem(isUnclear); reason != nil && reason.Code == wire.CodeChanged {
		return reason
	}
	return nil
}

// shownMark returns the mark of an entry, see wire.TrashEntry. The message alone does not tell two versions of a file apart, and what
// the list has of them can be the same too, if the server did not say more. So the time counts as well.
func (e trashRow) shownMark(isUnclear bool) string {
	reason := e.toRead(isUnclear)
	if reason == nil {
		return ""
	}
	sum := sha256.Sum256([]byte(packJSON([]any{e.kind, packSize(e.size), packTime(e.mtime), e.seal.String, reason, e.newsAt.UnixMilli()})))
	return base64.RawURLEncoding.EncodeToString(sum[:9]) // a request has room for thousands of these
}

// keepAround writes down in everything around an entry that the entry leaves the list, if something in it can be nowhere
// else. As long as it was in the list, an erase of everything has left all of them, see unproven.
func (e trashRow) keepAround(tx *sql.Tx) error {
	if !e.isUnproven() {
		return nil
	}
	for around := above(e.at()); around.Path != "" && e.goesWith(around.Path); around = above(around) {
		if err := exec(tx, sqlf("UPDATE trash SET more = more + (forgotten <> ''), forgotten = iif(forgotten = '', ?, forgotten) WHERE connection = ? AND place_key = ? AND place = ?",
			e.path, around.Connection, key(around.Path, true), around.Path)); err != nil {
			return err
		}
	}
	return nil
}

// checkFilter refuses an empty id. Whoever sends one means a transfer or a run and not everything.
func checkFilter(which wire.TrashFilter) error {
	if which.Transfer != nil && *which.Transfer == "" {
		return wire.Errorf(wire.CodeBadRequest, "the id of the transfer is empty").WithField("transfer")
	}
	if which.Run != nil && *which.Run == "" {
		return wire.Errorf(wire.CodeBadRequest, "the id of the run is empty").WithField("run")
	}
	return nil
}

// holds returns how many other entries go along with each of these.
func holds(tx *sql.Tx, rows []trashRow) (inside map[wire.Location]int64, err error) {
	inside = map[wire.Location]int64{}
	for _, e := range rows {
		if canHold(e.kind) {
			inside[e.at()] = 0
		}
	}
	type group struct {
		folder wire.Location
		behind string
	}
	groups := map[group]int64{}  // how many are side by side
	if len(inside) > trashPage { // to ask for each of them would take longer than to go through the trash once
		_, err = list(tx, func(row scanner) (e trashRow, err error) {
			err = row.Scan(&e.connection, &e.place, &e.behind)
			groups[group{above(e.at()), e.behind}]++
			return e, err
		}, "SELECT connection, place, behind FROM trash")
		if err != nil {
			return nil, err
		}
	} else {
		for folder := range inside {
			// Folders that were deleted one after the other can be inside of each other. Then the outer one is enough.
			isInner := false
			for at := above(folder); at.Path != "" && !isInner; at = above(at) {
				_, isInner = inside[at]
			}
			if isInner {
				continue
			}
			parts, err := inTrashOf(tx, folder)
			if err != nil {
				return nil, err
			}
			for _, e := range parts {
				if e.connection = folder.Connection; strings.HasPrefix(e.place, folder.Path+"/") {
					groups[group{above(e.at()), e.behind}]++
				}
			}
		}
	}
	for g, n := range groups {
		one := trashRow{place: g.folder.Path + "/x", behind: g.behind}
		for at := g.folder; at.Path != "" && one.goesWith(at.Path); at = above(at) {
			if _, isAsked := inside[at]; isAsked {
				inside[at] += n
			}
		}
	}
	return inside, nil
}

// InTrash returns how many things are in the trash of a connection.
func (s *Service) InTrash(ctx context.Context, connection string) (n int, err error) {
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT count(*) FROM trash WHERE connection = ?", connection).Scan(&n)
	})
	return n, err
}

// ForgetTrash removes what is in the trash of a connection from the list, and touches no file. If one of
// the files is still on its way there, its transfer says where it can be.
func (s *Service) ForgetTrash(ctx context.Context, connection string) error {
	var from []string
	err := s.db.Write(ctx, func(tx *sql.Tx) (err error) {
		from, err = list(tx, func(row scanner) (id string, err error) { return id, row.Scan(&id) },
			"SELECT DISTINCT transfers.id FROM trash JOIN transfers ON transfers.n = trash.transfer WHERE connection = ?", connection)
		if err != nil {
			return err
		}
		open, err := s.replacements(tx, "target_connection = ?", connection)
		if err != nil {
			return err
		}
		for _, one := range open {
			t, err := transferByNumber(tx, one.transfer)
			if err != nil {
				return err
			}
			if err := s.doubtful(tx, t, one.upload, one.old, wire.Errorf(wire.CodeNotFound, "the connection was deleted"), copyNeeded); err != nil {
				return err
			}
		}
		return exec(tx, sqlf("DELETE FROM trash WHERE connection = ?", connection), sqlf("DELETE FROM doubts WHERE connection = ?", connection))
	})
	for _, id := range from {
		s.changed(id)
	}
	return err
}
