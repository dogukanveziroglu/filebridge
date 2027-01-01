package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// This file is for a copy that was broken off and goes on where it was, see docs/design/resume.md. The row in uploads stays until the next try then,
// which has the same id and so the same temporary name. Only copyFile does that: what a program has saved in a volume is sent as a whole.

// Half is what a try has left at the target.
type Half struct {
	// Size is how much of the file is at the target for certain: the target has said that all of it is on its disk, if it can say that.
	Size int64 `json:"size"`
	// Sum is the state of SHA-256 after exactly these bytes, or nil if every part of it is proven by itself.
	Sum []byte `json:"sum,omitempty"`
	// Source is what its server has said about the source when the first try began.
	Source string `json:"source,omitempty"`
	// Parts is the id under which an object store keeps the parts. Discard ends that upload.
	Parts string `json:"parts,omitempty"`
	// Over is Upload.Replaces, and Mode is what the file needs then to get the permissions of a new one.
	Over bool   `json:"over,omitempty"`
	Mode uint32 `json:"mode,omitempty"`
	// Shown is Size as people know it, if they know another one. Only the layer for encrypted folders sets it.
	Shown int64 `json:"shown,omitempty"`
	// Begins are the first bytes of a source that is encrypted, and Head those of a file that the target gets encrypted. The random number in them is new
	// each time that somebody writes a file.
	Begins []byte `json:"begins,omitempty"`
	Head   []byte `json:"head,omitempty"`
	// At is when the queue has written this down, in milliseconds since 1970.
	At int64 `json:"at,omitempty"`
	// Reach is how far the file was ever encrypted with the number in Head, and ReachSum the hash of all of that. If anybody encrypts something else with
	// it now, whoever has both can find out what is in them. Before a try encrypts anything, it says that nobody knows it any more, and how far it was when
	// it has ended.
	Reach    int64  `json:"reach,omitempty"`
	ReachSum []byte `json:"reach_sum,omitempty"`
	// GoesOn says that the next Upload can go on with it. Without it, only Discard needs it. The column goes_on has it.
	GoesOn bool `json:"-"`
}

// BeginsAnew is the error of an Upload that cannot go on with its half. It has sent nothing. Discard comes, and then an upload with another id. Why
// is for people, such as "its source has changed".
type BeginsAnew struct{ Why string }

func (b BeginsAnew) Error() string { return "the copy begins anew, because " + b.Why }

// ErrStops is the cause of every context of the queue that ends with the engine. An upload with a Half waits a moment then until it can say what it has
// left. After a pause it does not have to: whoever pauses wants to see that at once, and the last word comes a moment later.
var ErrStops error = stops{}

type stops struct{}

func (stops) Error() string        { return "the engine stops" }
func (stops) Is(target error) bool { return target == context.Canceled }

// The column goes_on. After givenUp nothing changes it any more.
const (
	goesOn  = 1
	givenUp = 2
)

// goesOnLater is true for an upload whose item goes on with it as soon as it is its turn. Everything else that has no receipt is a rest that somebody
// has to delete.
const goesOnLater = `(` + isHalf + ` AND coalesce((SELECT state FROM items WHERE n = uploads.item), '') = 'queued')`

const isHalf = `uploads.goes_on = 1 AND uploads.receipt IS NULL AND coalesce((SELECT state FROM transfers WHERE n = uploads.transfer), '') IN ('active', 'paused')`

// putBack puts the item of a half back into the queue if its step has ended without a word, because the database could not be written. Nobody is at
// work with it, or the scheduler would not have asked.
func putBack(tx *sql.Tx, upload, notBefore int64) (isBack bool, err error) {
	found, err := tx.Exec(`UPDATE items SET state = 'queued', starts = 0 WHERE state = 'copying'
		AND n = (SELECT item FROM uploads WHERE n = ? AND not_before = ? AND `+isHalf+`)`, upload, notBefore)
	if err != nil {
		return false, err
	}
	n, err := found.RowsAffected()
	return n > 0, err
}

func unpackHalf(text sql.NullString, goes int) (*Half, error) {
	if !text.Valid {
		return nil, nil
	}
	h := &Half{}
	err := damaged(json.Unmarshal([]byte(text.String), h))
	h.GoesOn = goes == goesOn
	return h, err
}

// rest reports whether something of an earlier try can be at the target.
func (h *Half) rest() bool { return h != nil && (h.Size > 0 || h.Parts != "") }

// saysMore reports whether the call before this one has said how far a file was encrypted after this one had begun. A pause does not wait for that word.
func (h *Half) saysMore(than *Half) bool {
	return h != nil && h.GoesOn && h.Reach > 0 && than != nil && than.Reach == 0
}

// halfOf returns the upload with which an item can go on, or nil. If that one is about another file or another place by now, it is given up, and the item
// has to wait until it is deleted.
func (s *Service) halfOf(tx *sql.Tx, t transfer, it item) (half *upload, isOther bool, err error) {
	u, err := scanUpload(tx.QueryRow("SELECT "+uploadColumns+" FROM uploads WHERE item = ? AND step = 'copy' AND receipt IS NULL AND goes_on = 1", it.n))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case u.Source != it.source || u.Target != it.goal(t):
		return &u, true, giveUp(tx, u, "it goes to another place now")
	}
	u.Seen = entry(it.source.Path, it.size, it.mtime)
	return &u, false, exec(tx, sqlf("UPDATE uploads SET size = ?, mtime = ?, tries = 0, not_before = 0, starts = 0 WHERE n = ?", packSize(it.size), packTime(it.mtime), u.n))
}

// giveUp makes a half one that nobody goes on with, and says why. Somebody deletes it then. It is no error if somebody has done that already.
func giveUp(tx *sql.Tx, u upload, why string) error {
	found, err := tx.Exec("UPDATE uploads SET goes_on = ? WHERE n = ? AND goes_on = ? AND receipt IS NULL", givenUp, u.n, goesOn)
	if err != nil {
		return err
	}
	if n, err := found.RowsAffected(); err != nil || n == 0 || !u.Half.rest() || u.Half.Size == 0 {
		return err
	}
	t, err := transferByNumber(tx, u.transfer)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	said := 0
	for _, text := range t.warnings {
		if newBegins.MatchString(text) {
			said++
		}
	}
	if said >= mostNewNames { // the rest of the room is for what only the user can do something about
		return nil
	}
	return warn(tx, u.transfer, mostWarnings, newBegin(u, why))
}

// newBegin says that a copy which had come some way begins anew. It is a note, see takeNotes.
func newBegin(u upload, why string) string {
	_, name := split(u.from().Path)
	return fmt.Sprintf("%q begins anew, because %s.", name, why)
}

var newBegins = regexp.MustCompile(`^"(?:[^"\\]|\\.)*" begins anew, because [^"]*\.$`)

// halfWaits is how long whoever wants the name of a half waits for it if a server that it needs is away. If the line breaks for a minute, a file of 50 GB
// does not begin anew because of another one.
const halfWaits = 10 * time.Minute

// makeWay lets something else have the name for which a half waits, if its transfer or everything is paused, or if it has waited for a server for a while. Nobody knows how
// long that lasts, and a half is no file yet. If its transfer goes on, whoever comes later waits, as for every copy. first is what onItsWayTo has found.
func (s *Service) makeWay(tx *sql.Tx, first upload) error {
	u, err := scanUpload(tx.QueryRow("SELECT "+uploadColumns+" FROM uploads WHERE n = ? AND "+isHalf, first.n))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	isPaused, err := has(tx, "SELECT 1 FROM transfers WHERE n = ? AND state = 'paused'", u.transfer)
	if err != nil {
		return err
	} else if isPaused || s.Paused().Paused {
		return giveUp(tx, u, "something else needed its name while it was paused")
	}
	if time.Since(time.UnixMilli(u.Half.At)).Abs() < halfWaits {
		return nil
	}
	isIdle, err := has(tx, "SELECT 1 FROM uploads WHERE n = ? AND "+goesOnLater, u.n)
	if err != nil || !isIdle {
		return err
	}
	r := &run{}
	if err := tx.QueryRow("SELECT id FROM transfers WHERE n = ?", u.transfer).Scan(&r.id); err != nil {
		return err
	}
	if r.leadTo(s.needsOf(u.Source, u.Target)); !s.isHeldUp(r) {
		return nil
	}
	return giveUp(tx, u, "something else needed its name while it had to wait")
}

// keepHalf writes down how far an upload is. The call can have been given up meanwhile: what it says is true all the same, because the next one with
// this id waits for its end. But after somebody has given up the half, nothing may bring it back. An empty one gives it up: the target has something
// else than the source.
//
// If the half has grown, the attempts are counted anew: a line that breaks every hour does not end a large copy. But they count from the number of times
// that the file has begun anew. Otherwise a source that changes all the time and a disk that is full would keep a copy going for ever. That is here and not
// only at the end of a try, because the engine can end before that.
//
// If it cannot be written, the call ends: it must not do what the last word forbids, see Half.Reach.
func (s *Service) keepHalf(r *run, u upload, h Half) {
	h.At = time.Now().UnixMilli()
	set, args := "half = ?", []any{packJSON(h)}
	switch {
	case h.GoesOn:
		set += ", goes_on = 1"
	case !h.rest():
		set, args = "goes_on = 2", nil
	}
	begun := s.beginsAnew(u, 0)
	err := s.db.WriteTogether(r.unlessGivenUp(func(tx *sql.Tx) error {
		if h.GoesOn && h.Size > u.Half.Size {
			if err := exec(tx, sqlf("UPDATE items SET attempts = min(attempts, ?) WHERE n = ?", begun, u.item)); err != nil {
				return err
			}
		}
		return expectOne(tx.Exec("UPDATE uploads SET "+set+" WHERE n = ? AND id = ? AND receipt IS NULL AND goes_on < 2", append(args, u.n, u.Item)...))
	}))
	if err == nil {
		return
	}
	r.cancel()
	if !errors.Is(err, errStale) && s.ctx.Err() == nil {
		s.log.Warn("cannot write down how far a copy is", "upload", u.Item, "error", err)
	}
}

// beginsAnew returns how often the copy of an item has begun anew, with so many times more. It is forgotten when the engine ends.
func (s *Service) beginsAnew(u upload, more int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.memory[u.transfer]
	if m == nil {
		return more
	}
	if m.anew == nil {
		m.anew = map[int64]int{}
	}
	if more > 0 {
		m.anew[u.item] += more
	}
	return m.anew[u.item]
}

// unsent deletes the row of an upload that has sent nothing in this try. If an earlier one has left something, the row stays: it is the only word of
// that.
func (u upload) unsent() []statement {
	if u.Half.rest() {
		return nil
	}
	return []statement{sqlf("DELETE FROM uploads WHERE n = ?", u.n)}
}

// takeHalf is giveUp without a word: somebody deletes what is there, and then the item begins again.
func (u upload) takeHalf() statement {
	return sqlf("UPDATE uploads SET goes_on = 2 WHERE n = ? AND receipt IS NULL", u.n)
}

// leftBehind returns what an upload has at the target now, for a try that has failed. hasGrown says that this try has brought something, see keepHalf.
func (s *Service) leftBehind(r *run, u upload) (now *Half, hasGrown bool, err error) {
	err = s.read(r, func(tx *sql.Tx) error {
		var text sql.NullString
		var goes int
		err := tx.QueryRow("SELECT half, goes_on FROM uploads WHERE n = ?", u.n).Scan(&text, &goes)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			now, err = unpackHalf(text, goes)
		}
		return err
	})
	before := int64(0)
	if u.Half != nil {
		before = u.Half.Size
	}
	return now, now != nil && now.GoesOn && now.Size > before, err
}

// halves returns how much each item of a transfer has at the target that nobody has to send again. It counts for how far the transfer is, also while
// the item waits, and until the next try has said its first word. Otherwise a bar would go back at each pause.
func halves(tx *sql.Tx, transfer int64) (map[int64]int64, error) {
	all := map[int64]int64{}
	_, err := list(tx, func(row scanner) (n int64, err error) {
		var size int64
		err = row.Scan(&n, &size)
		all[n] = size
		return n, err
	}, "SELECT item, coalesce(half ->> '$.shown', half ->> '$.size', 0) FROM uploads WHERE transfer = ? AND item <> 0 AND "+isHalf, transfer)
	return all, err
}

// cannotGoOn is what outcome makes of BeginsAnew: the next try begins at once, and no attempt is lost.
func cannotGoOn(err error) bool { return errors.As(err, new(BeginsAnew)) }
