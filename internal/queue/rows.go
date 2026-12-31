package queue

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The states in the database that are not the same as in the API. See internal/state for
// the way of an item through them.
const (
	stateScan = "scan"
	stateMake = "make"
	// stateWaits is that of the original of a move to another connection, as long as something is left to copy.
	stateWaits = "waits"

	active    = string(wire.TransferActive)
	paused    = string(wire.TransferPaused)
	finished  = string(wire.TransferFinished)
	cancelled = string(wire.TransferCancelled)

	queued     = string(wire.ItemQueued)
	copying    = string(wire.ItemCopying)
	committing = string(wire.ItemCommitting)
	done       = string(wire.ItemDone)
	skipped    = string(wire.ItemSkipped)
	failed     = string(wire.ItemFailed)
	// unchanged is a file that an update has left alone, because the target has it already. Clients see
	// only how many there are.
	unchanged = "unchanged"
)

// What a step does with an item, in the columns how and step. What the user has chosen for a move,
// a delete, a restore or an erase is one item each, from queued over copying to done. Clients see that
// as moving or erasing.
const (
	byCopy  = "copy"
	byMove  = "move" // within its connection, also back from the trash
	toTrash = "trash"
	toErase = "erase" // out of the trash, for good
)

// The kinds of such an item that are not the same as in the API.
const (
	tree    = "tree"    // a folder that is moved as a whole
	unknown = "unknown" // nobody has looked yet
)

func storedKind(kind wire.EntryKind) string {
	switch kind {
	case "":
		return unknown
	case wire.Folder:
		return tree
	}
	return string(kind)
}

// shownKind is the opposite of storedKind.
func shownKind(kind string) *wire.EntryKind {
	switch kind {
	case "", unknown:
		return nil
	case tree:
		return new(wire.Folder)
	}
	return new(wire.EntryKind(kind))
}

// transfer is a row of the table transfers.
type transfer struct {
	n            int64
	id           string
	operation    wire.Operation
	connections  []string       // of the sources, each once
	target       wire.Location  // empty for a delete, a restore and an erase
	name         string         // the new name of the only source, or ""
	targetHas    string         // the name of something that the client has seen in the target folder, or ""
	mount        sql.NullString // of the disk with the target folder; see internal/state
	emptied      int            // see internal/state
	marker       string         // the path of the file by which the target folder is known, or ""; see mark
	onConflict   string
	state        string
	warnings     []string
	moreWarnings int
	outdated     int // files that were skipped although that at the target differs
	createdAt    time.Time
	finishedAt   *time.Time
	files        wire.FileCounts
	bytes        wire.ByteCounts

	timeStep sql.NullInt64 // of an update, in nanoseconds; see internal/state
	volume   string        // whose programs have asked for all of it, or ""; see volumes.go
	origin   string        // as in wire.Transfer

	apart bool // whether a move has to copy, because no rename can bring its things to the target; see takesAway
	// asked is the target as the user has named it, if the steps have another one, because a rename needs both places in one connection.
	asked *wire.Location
	// unencrypted says that its things may go into an encrypted folder as they are, see staysReadable.
	unencrypted bool
	speedLimit  int64      // for each of the two ways, in bytes per second, or 0
	other       *otherSide // of a part, see Part.Other
}

const transferColumns = `n, id, operation, connections, target_connection, target_path, name, target_has, target_mount, emptied, on_conflict, state,
	warnings, more_warnings, outdated, created_at, finished_at, total, done, skipped, failed, bytes_total, bytes_done,
	coalesce((SELECT target_path FROM uploads WHERE transfer = transfers.n AND item = 0 AND receipt IS NOT NULL), ''),
	time_step, replaced, unchanged, volume, origin, apart, asked, unencrypted, speed_limit, other`

// scanner is a sql.Row or sql.Rows.
type scanner interface{ Scan(dest ...any) error }

func scanTransfer(row scanner) (transfer, error) {
	var t transfer
	var connections, warnings string
	var createdAt int64
	var finishedAt sql.NullInt64
	var asked, other sql.NullString
	err := row.Scan(&t.n, &t.id, &t.operation, &connections, &t.target.Connection, &t.target.Path, &t.name, &t.targetHas, &t.mount, &t.emptied, &t.onConflict, &t.state,
		&warnings, &t.moreWarnings, &t.outdated, &createdAt, &finishedAt,
		&t.files.Total, &t.files.Done, &t.files.Skipped, &t.files.Failed, &t.bytes.Total, &t.bytes.Done, &t.marker,
		&t.timeStep, &t.files.Replaced, &t.files.Unchanged, &t.volume, &t.origin, &t.apart, &asked, &t.unencrypted, &t.speedLimit, &other)
	if err != nil {
		return transfer{}, err
	}
	t.createdAt = time.UnixMilli(createdAt).UTC()
	if finishedAt.Valid {
		at := time.UnixMilli(finishedAt.Int64).UTC()
		t.finishedAt = &at
	}
	if asked.Valid {
		err = json.Unmarshal([]byte(asked.String), &t.asked)
	}
	if other.Valid {
		err = errors.Join(err, json.Unmarshal([]byte(other.String), &t.other))
	}
	return t, damaged(errors.Join(err, json.Unmarshal([]byte(connections), &t.connections), json.Unmarshal([]byte(warnings), &t.warnings)))
}

// copies reports whether the transfer copies, also as the first half of a move to another connection. The others
// give things another place or delete them, and need neither the planner nor a marker.
func (t transfer) copies() bool { return t.operation == wire.OperationCopy || t.takesAway() }

// takesAway reports whether the transfer is a move to another server, or to a place where files are written with another key. It copies
// everything, and then the originals go to the trash beside them, see original.go. The ids of the connections do not say it: two of them
// can lead to one server, and one to several.
func (t transfer) takesAway() bool { return t.operation == wire.OperationMove && t.apart }

func (t transfer) erases() bool { return t.operation == wire.OperationErase }

// isVolume reports whether the transfer is what programs do in a volume. It sends files, gives things another name and deletes some,
// all at the same time, and each of its items is by itself.
func (t transfer) isVolume() bool { return t.operation == wire.OperationVolume }

// askedTarget is the target folder as the user has named it.
func (t transfer) askedTarget() wire.Location {
	if t.asked != nil {
		return *t.asked
	}
	return t.target
}

// sources are what the user has chosen, as he has named it.
func (t transfer) sources(tx *sql.Tx) (all []wire.Location, err error) {
	var text string
	if err := tx.QueryRow("SELECT list FROM sources WHERE transfer = ?", t.n).Scan(&text); err != nil {
		return nil, err
	}
	return all, damaged(json.Unmarshal([]byte(text), &all))
}

// named returns the connections that the user has named, as far as the steps have them: those of the sources and that of the target.
func (t transfer) named() []string {
	switch {
	case t.asked != nil: // the steps have another one than the user, or he has named that too
		return []string{t.asked.Connection}
	case t.target.Connection == "":
		return t.connections
	}
	return appendNew(slices.Clip(t.connections), t.target.Connection)
}

func appendNew(list []string, s string) []string {
	for _, old := range list {
		if old == s {
			return list
		}
	}
	return append(list, s)
}

func transferByNumber(tx *sql.Tx, n int64) (transfer, error) {
	return scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE n = ?", n))
}

// item is a row of the table items.
type item struct {
	n, transfer   int64
	parent, place int64
	kind          string
	source        wire.Location
	targetPath    string
	state         string
	size          *int64
	mtime         *time.Time
	verified      string
	attempts      int
	renames       int
	reason        *wire.ErrorPayload
	inside        int64 // see internal/state
	existed       bool
	problem       *wire.ErrorPayload
	outdated      bool // it was skipped although the file at the target differs; only the transfer counts that
	how           string
	seen          seen
	trash         int64   // the number of what the item brings back from the trash or deletes for good, or 0
	change        int64   // the one that it sends or deletes for a program in a volume, or 0
	server        string  // see Service.serverOf
	entry         int64   // Thing.Key for a part of a run, or 0
	result        *Result // only for a new item of a part, see saveResult
}

// isOriginal reports whether an item stands for the original of something that goes to another connection. Its
// parent is the item of the copy.
func (it item) isOriginal() bool { return it.place < 0 }

// placeOfOriginals is the place of such items. Nothing is copied there.
const placeOfOriginals = -1

// seen is what a client has shown of something that the user chose. It is all empty if nobody has. In a
// copy, it is the file at the target that is to be replaced.
type seen struct {
	Kind  wire.EntryKind `json:"kind,omitempty"`
	Size  *int64         `json:"size,omitempty"`
	MTime string         `json:"mtime,omitempty"` // as in packTime
	// Tried is the id of a Move that was given up although nobody knows how it has ended. Left says that
	// the last one was given up because there was something at both places. Last is the highest number in the
	// table trash then, or -1 if that was empty.
	Tried string `json:"tried,omitempty"`
	Left  bool   `json:"left,omitempty"`
	Last  int64  `json:"last,omitempty"`
	// Taken is the name that something is not to get because it is taken. The user reads that when the thing has
	// another one.
	Taken string `json:"taken,omitempty"`
	// Trashed says that the original of a move has failed after it had got to the trash.
	Trashed bool `json:"trashed,omitempty"`
	// Rest is only set together with Tried, for a relocation that has failed after its originals could go.
	Rest *rest `json:"rest,omitempty"`
	// Hidden is where something is that comes back from the trash or goes for good, if a bucket only hides it. Nothing is at
	// the place that the item has then.
	Hidden string `json:"hidden,omitempty"`
	// Sent is how many times the new name of something in an object store was taken after a copy was sent there.
	Sent int `json:"sent,omitempty"`
	// Over is the file whose name a program gives to this one, see over.go. It has no kind if the server has nothing there, and only a change goes.
	Over *seen `json:"over,omitempty"`
	// Mode is who may use the two files of such a rename, as programs have to find them until its end.
	Mode uint32 `json:"mode,omitempty"`
	// Stamp is that of the plan of a run, see compare.Print.
	Stamp string `json:"stamp,omitempty"`
}

// inTrashAt is what the item of something in the trash knows about it.
func inTrashAt(e trashRow) (known seen) {
	if e.way == wire.WayVersions {
		known.Hidden = e.path
	}
	return known
}

const itemColumns = `n, transfer, parent, place, kind, source_connection, source_path, target_path,
	state, size, mtime, verified, attempts, renames, error, inside, existed, problem, how, seen, trash, change, server, entry`

func scanItem(row scanner) (item, error) {
	var it item
	var size sql.NullInt64
	var mtime, reason, problem, shown sql.NullString
	err := row.Scan(&it.n, &it.transfer, &it.parent, &it.place, &it.kind, &it.source.Connection, &it.source.Path, &it.targetPath,
		&it.state, &size, &mtime, &it.verified, &it.attempts, &it.renames, &reason, &it.inside, &it.existed, &problem, &it.how, &shown, &it.trash, &it.change, &it.server, &it.entry)
	if err != nil {
		return item{}, err
	}
	if size.Valid {
		it.size = &size.Int64
	}
	var errs [4]error
	it.mtime, errs[0] = unpackTime(mtime)
	it.reason, errs[1] = unpackReason(reason)
	it.problem, errs[2] = unpackReason(problem)
	if shown.Valid {
		errs[3] = json.Unmarshal([]byte(shown.String), &it.seen)
	}
	return it, damaged(errors.Join(errs[:]...))
}

// insertItem adds an item with its values and returns its number.
const insertItem = `INSERT INTO items (transfer, parent, place, kind, source_connection, source_path, target_path, state, size, mtime, error, inside, existed,
	verified, how, seen, trash, change, server, entry, result) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING n`

func (it item) values() []any {
	return []any{it.transfer, it.parent, it.place, it.kind, it.source.Connection, it.source.Path, it.targetPath,
		it.state, packSize(it.size), packTime(it.mtime), packReason(it.reason), it.inside, it.existed,
		it.verified, cmp.Or(it.how, byCopy), packSeen(it.seen), it.trash, it.change, it.server, it.entry, packResult(it.result)}
}

func packSeen(s seen) any {
	if s == (seen{}) {
		return nil
	}
	return packJSON(s)
}

func itemByNumber(tx *sql.Tx, n int64) (item, error) {
	return scanItem(tx.QueryRow("SELECT "+itemColumns+" FROM items WHERE n = ?", n))
}

// contents is the place of what is in a folder.
func (it item) contents() int64 {
	switch {
	case it.source.Path == "":
		return 0 // the root of a connection has no name, so its content goes right into the target
	case it.inside != 0:
		return it.inside
	}
	return it.n
}

// upload is a row of the table uploads.
//
// It can also be a move that has begun, see step. Then Item is that of the Move, and Seen is what Look
// has said about the thing. For an erase, Source and Target are the folder in which it deletes, and item is
// one of those that it is about.
type upload struct {
	n, transfer, item int64 // the item is 0 for a marker
	Upload
	step    string
	receipt *Receipt
	tries   int
	// Only for something in an object store, see relocate.go. The phase is empty for everything else. kind is as in items, and
	// objects is nil until they were counted.
	way     wire.Way
	phase   Phase
	kind    string
	objects *int64
	rules   Store // for a deletion, see rulesOf; not in the database
	// last is the highest number in the table trash when the move was given up, or 0 if that has never happened. If it has,
	// what is at the old place now need not have gone along, see namesakes. doubt is the number of the doubt about it.
	last, doubt int64
	names       Names // of the source, as soon as lookBack has asked for them
	// version is the file in the spool that the upload sends. For a rename and a deletion in a volume, it is the last one that there
	// was when it began. Otherwise it is 0.
	version int64
}

const uploadColumns = `n, transfer, item, id, source_connection, source_path, size, mtime,
	target_connection, target_path, receipt, tries, step, way, phase, kind, objects, version, half, goes_on`

func scanUpload(row scanner) (upload, error) {
	var u upload
	var size sql.NullInt64
	var mtime, receipt, half sql.NullString
	var goes int
	err := row.Scan(&u.n, &u.transfer, &u.item, &u.Item, &u.Source.Connection, &u.Source.Path, &size, &mtime,
		&u.Target.Connection, &u.Target.Path, &receipt, &u.tries, &u.step, &u.way, &u.phase, &u.kind, &u.objects, &u.version, &half, &goes)
	if err != nil {
		return upload{}, err
	}
	seenAt, err := unpackTime(mtime)
	if err != nil {
		return upload{}, damaged(err)
	}
	var bytes *int64
	if size.Valid {
		bytes = &size.Int64
	}
	u.Seen = entry(u.Source.Path, bytes, seenAt)
	if receipt.Valid {
		u.receipt = new(Receipt)
		err = damaged(json.Unmarshal([]byte(receipt.String), u.receipt))
	}
	if err == nil {
		u.Half, err = unpackHalf(half, goes)
	}
	return u, err
}

// from is the place of an upload that people know. What a program has saved is in the spool, under a number.
func (u upload) from() wire.Location {
	if u.Source.Connection == wire.SpoolID {
		return u.Target
	}
	return u.Source
}

// damaged marks an error about a value that the queue cannot have written.
func damaged(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", state.ErrDamaged, err)
}

// packTime keeps every year and every nanosecond, which time.Time.UnixNano does not.
func packTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return fmt.Sprintf("%d %d", t.Unix(), t.Nanosecond())
}

func unpackTime(text sql.NullString) (*time.Time, error) {
	if !text.Valid {
		return nil, nil
	}
	seconds, nanoseconds, _ := strings.Cut(text.String, " ")
	s, err1 := strconv.ParseInt(seconds, 10, 64)
	ns, err2 := strconv.ParseInt(nanoseconds, 10, 64)
	t := time.Unix(s, ns).UTC()
	return &t, errors.Join(err1, err2)
}

func packSize(size *int64) any {
	if size == nil {
		return nil
	}
	return *size
}

// packMoment is for the column not_before, in which 0 means now.
func packMoment(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func packReason(r *wire.ErrorPayload) any {
	if r == nil {
		return nil
	}
	return packJSON(r)
}

func unpackReason(text sql.NullString) (*wire.ErrorPayload, error) {
	if !text.Valid {
		return nil, nil
	}
	r := new(wire.ErrorPayload)
	return r, json.Unmarshal([]byte(text.String), r)
}

// packJSON is for types that can always be encoded.
func packJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func scanNumber(row scanner) (n int64, err error) {
	err = row.Scan(&n)
	return n, err
}

// list runs a query and reads all its rows.
func list[T any](tx *sql.Tx, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []T
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, row)
	}
	return all, rows.Err()
}

// exec runs statements one after the other, until the first error.
func exec(tx *sql.Tx, statements ...statement) error {
	for _, s := range statements {
		if _, err := tx.Exec(s.query, s.args...); err != nil {
			return err
		}
	}
	return nil
}

type statement struct {
	query string
	args  []any
}

func sqlf(query string, args ...any) statement { return statement{query, args} }

// errStale means that a step is no longer needed: the transfer was paused, cancelled or
// removed after the scheduler had looked at it.
var errStale = errors.New("nothing to do")

// write changes the database for a step. It is not cut short when the step is interrupted:
// what has happened must be written down.
func (s *Service) write(r *run, f func(*sql.Tx) error) error {
	return s.written(r, s.db.WriteTogether(r.unlessGivenUp(f)))
}

// unlessGivenUp is asked in the transaction: GiveUp says it in its own, so what comes after that finds it.
func (r *run) unlessGivenUp(f func(*sql.Tx) error) func(*sql.Tx) error {
	return func(tx *sql.Tx) error {
		if r.isGivenUp.Load() {
			return errStale
		}
		return f(tx)
	}
}

// writeUntil is write for a large change that can be made again later.
func (s *Service) writeUntil(ctx context.Context, r *run, f func(*sql.Tx) error) error {
	err := s.db.Write(ctx, r.unlessGivenUp(f))
	if err != nil && ctx.Err() != nil {
		return errInterrupted
	}
	return s.written(r, err)
}

func (s *Service) written(r *run, err error) error {
	if err == nil || errors.Is(err, errStale) {
		return err
	}
	return s.failedDatabase(r, wire.Errorf(wire.CodeInternal, "the list of transfers cannot be saved: %w", err))
}

// failedDatabase closes the gate of the database. It is not the fault of the item that was
// written.
func (s *Service) failedDatabase(r *run, err error) error {
	if s.ctx.Err() == nil {
		s.log.Error("the database of the transfers does not work", "error", err)
	}
	s.shut(r, database, err, 0)
	return held{err}
}

// read reads the database for a step.
func (s *Service) read(r *run, f func(*sql.Tx) error) error {
	err := s.db.Read(s.ctx, f)
	if err == nil {
		return nil
	}
	if s.ctx.Err() != nil {
		return errInterrupted
	}
	return s.failedDatabase(r, unreadable(err))
}

func unreadable(err error) error {
	return wire.Errorf(wire.CodeInternal, "the list of transfers cannot be read: %w", err)
}

// begin takes the item of a run, if its transfer still wants it. The scheduler may have seen it just
// before the last try has failed, and then there is a pause now.
func (r *run) begin(tx *sql.Tx, state string) (item, error) {
	it, err := scanItem(tx.QueryRow("UPDATE items SET starts = starts + 1 WHERE n = ? AND state = ? AND not_before = ? AND "+transferIsActive+" RETURNING "+itemColumns, r.item, state, r.notBefore))
	if errors.Is(err, sql.ErrNoRows) {
		return item{}, errStale
	}
	r.silent = r.silent || it.reason != nil && waits(it.reason.Code)
	return it, err
}

// begun returns the error of begin. The scheduler may have looked at the database a moment too
// early, but not again and again for the same item. Then an index has it in another state than
// the table, and the two would run in circles.
func (s *Service) begun(r *run, err error) error {
	s.mu.Lock()
	if errors.Is(err, errStale) {
		s.stale[r.item]++
	} else {
		delete(s.stale, r.item)
	}
	times := s.stale[r.item]
	s.mu.Unlock()
	if times <= 2 {
		return err
	}
	return s.failedDatabase(r, wire.Errorf(wire.CodeInternal, "the list of transfers is damaged; the next start of the engine begins a new list"))
}

const transferIsActive = "(SELECT state FROM transfers WHERE n = items.transfer) = 'active'"
