// Package changes has the tables with what programs have written in volumes and what is not at the server yet, and every step that a
// row of them can make. The core of the volumes and the queue both change these rows. So the rules are here once, and nobody else
// writes into the tables changes, versions, sent, seen and unseen. See docs/design/volumes.md, section 11.
//
// Every function works in the transaction of its caller, who has to undo that after an error. not_found means that the change was sent or
// is gone since the caller has read it: then the place has to be looked at anew. The numbers called gone are files of the spool that have no row any more. The caller deletes them after the
// transaction; if the engine ends before that, the next start does it.
package changes

import (
	"cmp"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// Settle is how long a version is whole before it is sent, because most programs save in several steps.
	Settle = 2 * time.Second
	// Longest is how long a file can be saved again and again before it is sent all the same.
	Longest = time.Minute
	// mostSent is how many files are remembered that the server has from us.
	mostSent = 10_000
)

var (
	// ErrSending means that a step of the queue sends a version of the change. Steps.Stop ends that, and then the caller tries again.
	ErrSending = errors.New("the queue is just sending it")
	// ErrSeen means that the server has a file at the place of the change, so a change of the tables alone is not enough.
	ErrSeen = errors.New("the server has this file")
)

// Change is a row of the table changes.
type Change struct {
	N          int64
	ID, Volume string           // the volume is the one through which it was begun
	At         wire.Location    // its place, or where it was
	IgnoreCase bool             // of the server, also if nobody knows
	State      wire.ChangeState // never ChangeSending
	File       string           // see volume.Node
	Base       *Base            // nil: nothing was there
	// Fetched is the version that the server has, for a program that has the file open and has not written. Whole is the last one that
	// is whole and not sent, and Next the one that is being written. 0 is none.
	Fetched, Whole, Next int64
	Since, Due           time.Time // see Began; when Whole can be sent, and zero is at once, also while the next one is being written
	Neighbours           []string  // up to three other names that its folder at the server had; see WasTaken
	IsForced             bool      // the user says that the folder is the right one
	IsUntold             bool      // it has got the name of a conflict, and nobody has heard of that, because no version is there yet
	Item                 int64     // the deletion that has taken it away
	Error                *wire.ErrorPayload
	CreatedAt            time.Time
	LeftAt               time.Time
	Mode                 *Mode // who may use the file at the server; nil: whoever can use every new file there, or the one before it
	// Edit is the id of the edit that has saved it, or "". Such a change never gets the name of a conflict: it fails with changed, and a person
	// is asked. As soon as a program writes to it in a volume, it is a change like all others.
	Edit string
}

// HasPlace reports whether programs find the change at its place. What was not whole and what was deleted has left it.
func (c Change) HasPlace() bool {
	return c.State != wire.ChangeIncomplete && c.State != wire.ChangeInterrupted && c.State != wire.ChangeDeleted
}

// Began is when programs have begun with what no server has: when the first version came that was not sent, or as long as there is none,
// when the one began that is being written.
func (c Change) Began() time.Time { return cmp.Or(c.Since, c.CreatedAt) }

// Newest is the version with the newest content that no server has, or 0.
func (c Change) Newest() int64 { return max(c.Whole, c.Next) }

// Base is the only version of a file that a change may replace. If it is one of ours, what counts is what SentAs says of it, as long as
// that is known.
type Base struct {
	Size    int64 // or NoSize
	MTime   *time.Time
	SHA256  string // "" if nobody has read it
	IsWeak  bool   // MTime was so new then that a later version can have the same one, see volume.Node; of ours only after a new time, see Timed.IsNew
	Version int64  // of ours, or 0
	// IsOthers says that somebody else has written it. It has a Version only because a program here has given it another time, see HasTime.
	IsOthers bool
	Unknown  bool // nobody can say which version the program has seen, so everything at the server is another one
	// WasTaken says that we have taken it away ourselves, see TookAway. That it is not there any more says nothing about its folder then.
	WasTaken bool
	// Mode is who can use it at the server, if somebody has looked after it was sent. It is only for what programs see, or 0.
	Mode fs.FileMode
}

// IsOurs reports whether a program here has written it.
func (b Base) IsOurs() bool { return b.Version != 0 && !b.IsOthers }

// InDoubt is the base after a step of people at its place: what is there now can have the same size and the same time. If somebody has read the content,
// that decides, and otherwise everything at the server is another version. b can be nil.
func (b *Base) InDoubt() *Base {
	if b == nil {
		return nil
	}
	is := *b
	if is.SHA256 != "" {
		is.IsWeak = true
	} else {
		is.Unknown = true
	}
	return &is
}

func (b *Base) isInDoubt() bool { return b != nil && (b.IsWeak || b.Unknown) }

// NoSize is the size of a Base if the server has not said any.
const NoSize = -1

// Version is a file in the spool.
type Version struct {
	N        int64
	Size     int64 // -1 as long as nobody has closed it
	MTime    time.Time
	SHA256   string
	ClosedAt *time.Time // nil if something was written since a program has last closed it
}

// SentFile is a file of ours as the server has shown it. So is one of somebody else to which a program has given another time, see HasTime: it has a
// number and no hash.
type SentFile struct {
	At    wire.Location
	Base  Base      // with its Version
	File  string    // see volume.Node
	Shown time.Time // the time that the program has given it
}

// New says how a change begins, or where it goes.
type New struct {
	Volume     string
	At         wire.Location
	IgnoreCase bool
	File       string // not for Rename: it stays the same file for programs
	Base       *Base
	Neighbours []string
	Mode       *Mode
	IsKept     bool // its name stays on this computer
	IsUntold   bool // see Change
	// Edit is that of Change, and IsForced too. Only for Edited and PutAside.
	Edit     string
	IsForced bool
	// Fetch gives Change.Fetched a number, and Empty begins the first version at once. Only for Begin.
	Fetch, Empty bool
}

// Beginning says how a version begins.
type Beginning struct {
	Empty bool
	// Closed is what the version has that is being written, if all its writers have closed it since they have last written: it is whole
	// then, and another one begins.
	Closed *Version
	// Rebase is the base for the program that writes first. It does not count if a version waits already, or if the server has got one of the
	// change since the caller has looked: the program goes on with that. Sent is as in Thing.
	Rebase *Base
	Sent   int64
	// Known is the base of the change as the core knows it. If a step of people has put that in doubt since, Rebase is in doubt too.
	Known *Base
}

// Begun is a version that begins. From is the one whose content it needs before the first write: 0 for none, and the same number if it
// goes on in the fetched file.
type Begun struct {
	Version, From int64
	Gone          []int64
}

// Database returns the random name that this database has for the spool.
func Database(tx *sql.Tx) (id string, err error) {
	return id, tx.QueryRow("SELECT id FROM spool").Scan(&id)
}

// placed is true for the changes that have their place. SQLite uses the index only for exactly this text.
const placed = "state IN ('open', 'settling', 'queued', 'failed', 'kept')"

const columns = `n, id, volume, connection, path, ignore_case, state, file, base, fetched, whole, next, since, due, neighbours, forced, untold,
	item, error, created_at, left_at, mode, edit`

type scanner interface{ Scan(dest ...any) error }

func scan(row scanner) (c Change, err error) {
	var base, reason, mode sql.NullString
	var neighbours string
	var since, due, created int64
	var left sql.NullInt64
	err = row.Scan(&c.N, &c.ID, &c.Volume, &c.At.Connection, &c.At.Path, &c.IgnoreCase, &c.State, &c.File, &base, &c.Fetched, &c.Whole, &c.Next,
		&since, &due, &neighbours, &c.IsForced, &c.IsUntold, &c.Item, &reason, &created, &left, &mode, &c.Edit)
	if err != nil {
		return Change{}, err
	}
	c.Since, c.Due, c.CreatedAt, c.LeftAt = moment(since), moment(due), moment(created), moment(left.Int64)
	if c.Base, err = unpackBase(base); err == nil {
		err = json.Unmarshal([]byte(neighbours), &c.Neighbours)
	}
	if err == nil && reason.Valid {
		c.Error = new(wire.ErrorPayload)
		err = json.Unmarshal([]byte(reason.String), c.Error)
	}
	if err == nil && mode.Valid {
		c.Mode = new(Mode)
		err = json.Unmarshal([]byte(mode.String), c.Mode)
	}
	return c, damaged(err)
}

func find(tx *sql.Tx, which string, args ...any) (all []Change, err error) {
	return list(tx, scan, "SELECT "+columns+" FROM changes WHERE "+which, args...)
}

func list[T any](tx *sql.Tx, scan func(scanner) (T, error), query string, args ...any) (all []T, err error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		one, err := scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, one)
	}
	return all, rows.Err()
}

// Get returns a change, or not_found.
func Get(tx *sql.Tx, change int64) (Change, error) {
	c, err := scan(tx.QueryRow("SELECT "+columns+" FROM changes WHERE n = ?", change))
	if errors.Is(err, sql.ErrNoRows) {
		return Change{}, errGone
	}
	return c, err
}

var errGone = wire.Errorf(wire.CodeNotFound, "this file is not in the list any more: it was sent, given up, or deleted by a program")

// ByID is Get for the id that clients know.
func ByID(tx *sql.Tx, id string) (Change, error) {
	c, err := scan(tx.QueryRow("SELECT "+columns+" FROM changes WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Change{}, errGone
	}
	return c, err
}

// All returns every change, the oldest first, also those that no program has written to.
func All(tx *sql.Tx) ([]Change, error) { return find(tx, "1 ORDER BY n") }

// Numbers returns the File of every change, and of every file that is remembered because the server has it from us.
func Numbers(tx *sql.Tx) ([]string, error) {
	return list(tx, func(row scanner) (file string, err error) { return file, row.Scan(&file) }, "SELECT file FROM sent UNION SELECT file FROM changes")
}

// At returns the change that has exactly this place.
func At(tx *sql.Tx, at wire.Location) (c Change, ok bool, err error) {
	all, err := find(tx, placed+" AND connection = ? AND path = ?", at.Connection, at.Path)
	if err != nil || len(all) == 0 {
		return Change{}, false, err
	}
	return all[0], true, nil
}

// inside is the condition for what is at a place or below it.
const inside = "connection = ? AND (path_key = ? OR path_key >= ? AND path_key < ?)"

func insideOf(at wire.Location, ignoreCase bool) []any {
	key := names.Key(at.Path, ignoreCase)
	if key == "" {
		return []any{at.Connection, "", "", "\U0010FFFF"}
	}
	return []any{at.Connection, key, key + "/", key + "0"} // 0 comes right after /
}

// Below returns the changes that have their place at a path or below it.
func Below(tx *sql.Tx, at wire.Location, ignoreCase bool) (all []Change, err error) {
	place := names.Key(at.Path, ignoreCase)
	for _, rule := range []bool{ignoreCase, !ignoreCase} { // the user can have changed that since a row was written
		some, err := find(tx, placed+" AND "+inside, insideOf(at, rule)...)
		if err != nil {
			return nil, err
		}
		for _, c := range some {
			if key := names.Key(c.At.Path, ignoreCase); place == "" || key == place || strings.HasPrefix(key, place+"/") {
				all = append(all, c)
			}
		}
	}
	slices.SortFunc(all, func(a, b Change) int { return cmp.Compare(a.N, b.N) })
	return slices.CompactFunc(all, func(a, b Change) bool { return a.N == b.N }), nil
}

// Unsent returns the changes that nobody else may work around, for in_use: those that have their place, and something in it that was not
// sent. Names that stay on this computer do not count, and neither does what was saved through the connection but, unless that is empty.
func Unsent(tx *sql.Tx, but string) ([]Change, error) {
	return find(tx, placed+" AND connection <> ? AND state <> 'kept' AND (whole <> 0 OR next <> 0) ORDER BY n", but)
}

// Begin writes down that a program wants to write at a place. The error is exists if a change has it already, also in another spelling.
// Whoever finds one with At joins that instead.
func Begin(tx *sql.Tx, n New) (Change, error) {
	if err := isFree(tx, n.At, n.IgnoreCase, 0); err != nil {
		return Change{}, err
	}
	c := Change{Volume: n.Volume, At: n.At, IgnoreCase: n.IgnoreCase, State: wire.ChangeOpen, File: n.File, Base: n.Base, Neighbours: n.Neighbours, Mode: n.Mode, IsUntold: n.IsUntold}
	if n.IsKept {
		c.State, c.Base = wire.ChangeKept, nil // it has nothing to do with a file of that name at the server
	}
	var err error
	if n.Fetch {
		if c.Fetched, err = Reserve(tx); err != nil {
			return Change{}, err
		}
	}
	if n.Empty {
		if c.Next, err = Reserve(tx); err != nil {
			return Change{}, err
		}
	}
	return insert(tx, c)
}

// taken is the condition for the changes that are in the way of another one, except for one of them. The user can have changed the rule about
// upper and lower case since a row was written. Then the same path has another key.
const taken = placed + " AND connection = ? AND path_key IN (?, ?) AND (path_key = ? OR path = ?) AND n <> ?"

func takenAt(at wire.Location, ignoreCase bool, except int64) []any {
	key := names.Key(at.Path, ignoreCase)
	return []any{at.Connection, key, names.Key(at.Path, !ignoreCase), key, at.Path, except}
}

func isFree(tx *sql.Tx, at wire.Location, ignoreCase bool, except int64) error {
	isTaken, err := has(tx, "SELECT 1 FROM changes WHERE "+taken, takenAt(at, ignoreCase, except)...)
	if err == nil && isTaken {
		return wire.Errorf(wire.CodeExists, "a program has written %q already, or the same name in another spelling, and that was not sent yet", at.Path)
	}
	return err
}

func insert(tx *sql.Tx, c Change) (Change, error) {
	c.ID = "w_" + strings.ToLower(rand.Text()[:12])
	c.CreatedAt = time.Now().UTC().Truncate(time.Millisecond)
	err := tx.QueryRow(`INSERT INTO changes (id, volume, connection, path, path_key, ignore_case, state, file, base, fetched, whole, next, since, due,
		neighbours, forced, untold, item, error, created_at, left_at, mode, edit) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING n`,
		c.ID, c.Volume, c.At.Connection, c.At.Path, names.Key(c.At.Path, c.IgnoreCase), c.IgnoreCase, c.State, c.File, packBase(c.Base), c.Fetched, c.Whole,
		c.Next, millis(c.Since), millis(c.Due), packNames(c.Neighbours), c.IsForced, c.IsUntold, c.Item, packReason(c.Error), millis(c.CreatedAt), millisOrNull(c.LeftAt), packMode(c.Mode), c.Edit).Scan(&c.N)
	return c, err
}

// save writes everything of a change that can be another one.
func save(tx *sql.Tx, c Change) error {
	return exec(tx, `UPDATE changes SET connection = ?, path = ?, path_key = ?, ignore_case = ?, state = ?, base = ?, fetched = ?, whole = ?, next = ?, since = ?, due = ?,
		neighbours = ?, forced = ?, untold = ?, item = ?, error = ?, left_at = ?, mode = ?, edit = ? WHERE n = ?`,
		c.At.Connection, c.At.Path, names.Key(c.At.Path, c.IgnoreCase), c.IgnoreCase, c.State, packBase(c.Base), c.Fetched, c.Whole, c.Next, millis(c.Since), millis(c.Due),
		packNames(c.Neighbours), c.IsForced, c.IsUntold, c.Item, packReason(c.Error), millisOrNull(c.LeftAt), packMode(c.Mode), c.Edit, c.N)
}

// Reserve gives out the number of a file in the spool. Nothing names it yet, so it is rubbish after a crash.
func Reserve(tx *sql.Tx) (n int64, err error) {
	return n, tx.QueryRow("INSERT INTO versions DEFAULT VALUES RETURNING n").Scan(&n)
}

// Last is the highest number that was given out.
func Last(tx *sql.Tx) (n int64, err error) {
	return n, tx.QueryRow("SELECT coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'versions'), 0)").Scan(&n)
}

const namesVersion = "SELECT 1 FROM changes WHERE fetched = ?1 OR whole = ?1 OR next = ?1 UNION ALL SELECT 1 FROM uploads WHERE version = ?1 AND step = 'copy'"

// drop takes the rows of versions away that nothing names any more, and returns their numbers.
func drop(tx *sql.Tx, numbers ...int64) (gone []int64, err error) {
	for _, n := range numbers {
		if n == 0 || slices.Contains(gone, n) {
			continue
		}
		isNamed, err := has(tx, namesVersion, n)
		if err != nil {
			return nil, err
		}
		if isNamed {
			continue
		}
		if err := exec(tx, "DELETE FROM versions WHERE n = ?", n); err != nil {
			return nil, err
		}
		gone = append(gone, n)
	}
	return gone, nil
}

// VersionOf returns what is known of a file in the spool.
func VersionOf(tx *sql.Tx, n int64) (v Version, err error) {
	var size, closed sql.NullInt64
	var mtime sql.NullString
	err = tx.QueryRow("SELECT n, size, mtime, sha256, closed_at FROM versions WHERE n = ?", n).Scan(&v.N, &size, &mtime, &v.SHA256, &closed)
	if errors.Is(err, sql.ErrNoRows) {
		return Version{}, errGone
	}
	if err != nil {
		return Version{}, err
	}
	v.Size = -1
	if size.Valid {
		v.Size = size.Int64
	}
	if closed.Valid {
		v.ClosedAt = new(moment(closed.Int64))
	}
	at, err := unpackTime(mtime)
	if at != nil {
		v.MTime = *at
	}
	return v, damaged(err)
}

func (v Version) save(tx *sql.Tx) error {
	var closed any
	if v.ClosedAt != nil {
		closed = millis(*v.ClosedAt)
	}
	return exec(tx, "UPDATE versions SET size = ?, mtime = ?, sha256 = ?, closed_at = ? WHERE n = ?", v.Size, packTime(&v.MTime), v.SHA256, closed, v.N)
}

// isAtWork reports whether a step of the queue sends a version of a change, also one from before a crash that nobody has settled yet.
func isAtWork(tx *sql.Tx, change int64) (bool, error) {
	return has(tx, "SELECT 1 WHERE "+atWork("?1"), change)
}

func atWork(change string) string {
	return `(EXISTS (SELECT 1 FROM items WHERE items.change = ` + change + ` AND how = 'copy' AND state IN ('copying', 'committing'))
		OR EXISTS (SELECT 1 FROM items JOIN uploads ON uploads.item = items.n WHERE items.change = ` + change + ` AND how = 'copy'))`
}

// forgetItem takes the item away that would send a change and has not begun.
func forgetItem(tx *sql.Tx, change int64) error {
	return exec(tx, "DELETE FROM items WHERE change = ? AND how = 'copy' AND state = 'queued' AND n NOT IN (SELECT item FROM uploads)", change)
}

// Next begins a new version. That is before its first byte, so after a crash nobody takes a part of it for the whole. If one is being
// written already, it is that one, unless Closed is set.
func Next(tx *sql.Tx, change int64, how Beginning, now time.Time) (b Begun, err error) {
	c, err := Get(tx, change)
	if err != nil {
		return b, err
	}
	if !c.HasPlace() {
		return b, errGone
	}
	if c.Next != 0 && how.Closed == nil {
		return Begun{Version: c.Next, From: c.Next}, nil
	}
	if c.Next != 0 {
		if b.Gone, err = c.isWhole(tx, *how.Closed, now); err != nil {
			return b, err
		}
	}
	if how.Rebase != nil && c.Whole == 0 && !c.IsSentSince(how.Sent) {
		isTouched, wasTaken := c.Base.isInDoubt() && !how.Known.isInDoubt(), c.Base != nil && c.Base.WasTaken
		is := *how.Rebase
		if c.Base = &is; isTouched {
			c.Base = c.Base.InDoubt()
		}
		c.Base.WasTaken = wasTaken
	}
	unneeded := int64(0)
	switch {
	case how.Empty:
		unneeded, c.Fetched = c.Fetched, 0
	case c.Whole != 0:
		b.From = c.Whole
	case c.Fetched != 0:
		b.From = c.Fetched
		isSent, err := has(tx, "SELECT 1 FROM versions WHERE n = ? AND sent = 1", c.Fetched)
		if err != nil {
			return b, err
		}
		if !isSent { // nobody else has ever needed it
			b.Version, c.Fetched = c.Fetched, 0
		}
	}
	if b.Version == 0 {
		if b.Version, err = Reserve(tx); err != nil {
			return b, err
		}
	}
	c.Next, c.Edit = b.Version, ""
	if c.Whole == 0 {
		c.Since = now // the row can be there for days, as long as a program has the file open
	}
	if err := save(tx, c); err != nil {
		return b, err
	}
	gone, err := drop(tx, unneeded)
	b.Gone = append(b.Gone, gone...)
	return b, err
}

// NotBegun takes back what Next has begun, because its file could not be made. Nobody has written to it. If another version is being
// written by now, it changes nothing.
func NotBegun(tx *sql.Tx, change, version int64) (gone []int64, err error) {
	c, err := Get(tx, change)
	if err != nil || c.Next == 0 || c.Next != version {
		return nil, err
	}
	c.Next = 0
	if err := save(tx, c); err != nil {
		return nil, err
	}
	return drop(tx, version)
}

// Closed says that a program has closed what is being written, and that all of it until then is on the disk. not_found: this version is
// not being written any more, because another program has made it whole, so it is safe already.
func Closed(tx *sql.Tx, change int64, v Version) error {
	return one(tx, "SELECT 1 FROM changes WHERE n = ? AND next = ?", []any{change, v.N}, func() error { return v.save(tx) })
}

// Written says, before the next byte, that something is written after a close.
func Written(tx *sql.Tx, change int64) error {
	return exec(tx, "UPDATE versions SET closed_at = NULL WHERE n = (SELECT next FROM changes WHERE n = ?)", change)
}

// Whole says that the last writer has gone, and that all it has written is on the disk. If nothing is being written, it changes nothing,
// so it can be called twice.
func Whole(tx *sql.Tx, change int64, v Version, now time.Time) (gone []int64, err error) {
	c, err := Get(tx, change)
	if err != nil || c.Next == 0 {
		return nil, err
	}
	return c.isWhole(tx, v, now)
}

func (c *Change) isWhole(tx *sql.Tx, v Version, now time.Time) (gone []int64, err error) {
	if v.N != c.Next {
		return nil, fmt.Errorf("version %d is being written, and not %d", c.Next, v.N)
	}
	if err := v.save(tx); err != nil {
		return nil, err
	}
	if err := forgetItem(tx, c.N); err != nil {
		return nil, err
	}
	old, fetched := c.Whole, c.Fetched
	c.waits(now)
	c.Whole, c.Next, c.Fetched, c.Error = c.Next, 0, 0, nil
	if err := save(tx, *c); err != nil {
		return nil, err
	}
	return drop(tx, old, fetched)
}

// waits is for a version that can be sent in a moment. It has to be called before the change gets that version.
func (c *Change) waits(now time.Time) {
	if c.State == wire.ChangeKept {
		return
	}
	if c.Whole == 0 || c.Since.IsZero() {
		c.Since = now
	}
	c.State, c.Due = wire.ChangeSettling, now.Add(Settle)
}

// Broken makes a change of its own out of the version that is being written. For a name that stays on this computer, it is just gone.
// Without another version, the change itself goes: whoever opens the file anew sees what the server has.
func Broken(tx *sql.Tx, change int64, as wire.ChangeState, why *wire.ErrorPayload, now time.Time) (left Change, gone []int64, err error) {
	c, err := Get(tx, change)
	if err != nil || c.Next == 0 {
		return Change{}, nil, err
	}
	broken := c.Next
	left = Change{Volume: c.Volume, At: c.At, IgnoreCase: c.IgnoreCase, State: as, File: c.File, Base: c.Base, Whole: broken, Neighbours: c.Neighbours,
		Since: c.Began(), LeftAt: now, Error: why, Mode: c.Mode}
	if c.Whole != 0 { // whoever sends it later replaces the one before it, which has everything until its last close
		left.Base = &Base{Version: c.Whole}
		if before, err := VersionOf(tx, c.Whole); err == nil && before.ClosedAt != nil {
			left.Since = *before.ClosedAt
		}
	}
	c.Next = 0
	if c.Whole == 0 {
		err = exec(tx, "DELETE FROM changes WHERE n = ?", c.N)
	} else {
		err = save(tx, c)
	}
	if err != nil {
		return Change{}, nil, err
	}
	if c.State == wire.ChangeKept {
		left = Change{}
	} else if left, err = insert(tx, left); err != nil {
		return Change{}, nil, err
	}
	if c.Whole != 0 {
		gone, err = drop(tx, broken)
	} else {
		gone, err = drop(tx, broken, c.Fetched)
	}
	return left, gone, err
}

// Ended writes down what there is of a version that will never be whole, after Broken. People decide by the size whether they delete it for
// good, and the queue compares it with the file before it sends.
func Ended(tx *sql.Tx, version, size int64, at time.Time) error {
	return exec(tx, "UPDATE versions SET size = ?, mtime = ? WHERE n = ?", size, packTime(&at), version)
}

// Left says that no program has the file open any more, or that those who have must not hold its place, because the server has another
// file there by now. If nothing of it waits, the change goes. If something waits, only what was fetched does.
func Left(tx *sql.Tx, change int64) (gone []int64, err error) {
	c, err := Get(tx, change)
	if wire.CodeOf(err) == wire.CodeNotFound {
		return nil, nil
	}
	if err != nil || c.Next != 0 || !c.HasPlace() {
		return nil, err
	}
	fetched := c.Fetched
	if c.Fetched = 0; c.Whole == 0 {
		err = exec(tx, "DELETE FROM changes WHERE n = ?", c.N)
	} else {
		err = save(tx, c)
	}
	if err != nil {
		return nil, err
	}
	return drop(tx, fetched)
}

// Rename gives a change another place that the server has never seen, also while it is being written. If another change has the new
// place, its base goes over, and it is deleted or gone. Otherwise the base is that of to. If that is a version of the change itself, a program has seen
// only this file there before, and what the server has by now is of somebody else. What waits goes on with the time of the one before:
// some programs save every second in this way, and that would never be sent. ErrSeen: the server has the file by now.
// ErrSending: a step works with one of the two.
func Rename(tx *sql.Tx, change int64, to New, now time.Time) (gone []int64, err error) {
	c, err := Get(tx, change)
	switch {
	case err != nil:
		return nil, err
	case !c.HasPlace():
		return nil, errGone
	case c.Base != nil:
		return nil, ErrSeen
	}
	if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
		return nil, orSending(err)
	}
	others, err := find(tx, taken, takenAt(to.At, to.IgnoreCase, c.N)...)
	if err != nil {
		return nil, err
	}
	base, mode, since := to.Base, to.Mode, c.Since
	for _, other := range others { // more than one only if one of them has another spelling
		if other.At.Path != to.At.Path {
			return nil, isFree(tx, to.At, to.IgnoreCase, c.N)
		}
		if other.State != wire.ChangeKept {
			base, mode = other.Base, other.Mode
		}
		isShort := false
		if other.State == wire.ChangeSettling || other.State == wire.ChangeQueued {
			v, err := VersionOf(tx, other.Whole)
			if err != nil {
				return nil, err
			}
			// Its change can have waited for longer, with other versions.
			isShort = v.ClosedAt != nil && isIn(now.Sub(*v.ClosedAt), Settle)
			if other.Since.Before(since) {
				since = other.Since
			}
		}
		more, _, err := other.remove(tx, 0, now, isShort)
		if err != nil {
			return nil, err
		}
		gone = append(gone, more...)
	}
	if err := forgetItem(tx, c.N); err != nil {
		return nil, err
	}
	if base != nil && base.Version != 0 && slices.Contains([]int64{c.Fetched, c.Whole, c.Next}, base.Version) { // or it would wait for itself for ever
		base = &Base{Size: NoSize, Unknown: true, WasTaken: base.WasTaken}
	}
	if c.State = wire.ChangeOpen; to.IsKept {
		c.State = wire.ChangeKept
	}
	if c.Whole != 0 {
		c.waits(now)
		c.Since = since
	}
	c.Mode = c.Mode.elsewhere()
	switch { // a program can have shut out more people than the file at the new place does, or fewer
	case c.Mode == nil:
		c.Mode = mode
	case c.Mode.From == ModeMade && mode != nil:
		c.Mode = madeWith(c.Mode.Of(mode.Bits, false))
	}
	c.At, c.IgnoreCase, c.Base, c.Neighbours, c.Error, c.IsForced = to.At, to.IgnoreCase, base, to.Neighbours, nil, false
	return gone, save(tx, c)
}

func orSending(err error) error {
	if err != nil {
		return err
	}
	return ErrSending
}

// Remove deletes a change. item is the deletion to which it belongs, or 0. isKept says that it can come back; what was whole only for a
// moment, what stays on this computer and what was never whole is gone. If the server has the file too, that has to go to the trash
// first, and then Removed does this. ErrSending: a step works with it, and nothing has changed.
func Remove(tx *sql.Tx, change, item int64, now time.Time) (gone []int64, isKept bool, err error) {
	c, err := Get(tx, change)
	if err != nil {
		return nil, false, err
	}
	return c.remove(tx, item, now, c.State == wire.ChangeSettling && isIn(now.Sub(c.Since), Settle))
}

// isIn reports whether something is not older than a limit. If the clock was put back, nobody knows.
func isIn(age, limit time.Duration) bool { return age >= 0 && age < limit }

// remove is Remove. isShort says that it was whole only for a moment.
func (c Change) remove(tx *sql.Tx, item int64, now time.Time, isShort bool) (gone []int64, isKept bool, err error) {
	if !c.HasPlace() {
		return nil, false, errGone
	}
	if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
		return nil, false, orSending(err)
	}
	if err := forgetItem(tx, c.N); err != nil {
		return nil, false, err
	}
	fetched, whole, next := c.Fetched, c.Whole, c.Next
	if whole == 0 || c.State == wire.ChangeKept || isShort {
		if err := exec(tx, "DELETE FROM changes WHERE n = ?", c.N); err != nil {
			return nil, false, err
		}
		gone, err = drop(tx, fetched, whole, next)
		return gone, false, err
	}
	c.State, c.Fetched, c.Next, c.Item, c.Error, c.LeftAt = wire.ChangeDeleted, 0, 0, item, nil, now
	if err := save(tx, c); err != nil {
		return nil, false, err
	}
	gone, err = drop(tx, fetched, next)
	return gone, true, err
}

// IsSentSince reports whether the server has got a version of a change since somebody has looked, and version was the one that it had from us
// then, or 0.
func (c Change) IsSentSince(version int64) bool {
	return c.Base != nil && c.Base.Version != 0 && c.Base.Version != version
}

// SetMode says who may use the file at the server. ErrSending: it is too late. not_found also means that the server has all of it by now, so
// what a program has set has to go there.
func SetMode(tx *sql.Tx, change int64, mode *Mode) error {
	c, err := Get(tx, change)
	if err != nil {
		return err
	}
	if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
		return orSending(err)
	}
	if c.Newest() == 0 && c.State != wire.ChangeKept && mode != nil && mode.From == ModeSet {
		return errGone
	}
	c.Mode = mode
	return save(tx, c)
}

// SetTime gives the whole version of a change another time. The caller gives it to the file afterwards. ErrSending: it is too late, and so it
// is with not_found, because then the server has it.
func SetTime(tx *sql.Tx, change int64, at time.Time) error {
	c, err := Get(tx, change)
	if err != nil {
		return err
	}
	if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
		return orSending(err)
	}
	if c.Whole == 0 {
		return errGone
	}
	return exec(tx, "UPDATE versions SET mtime = ? WHERE n = ?", packTime(&at), c.Whole)
}
