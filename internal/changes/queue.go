package changes

import (
	"cmp"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for the steps of the queue.

// Due returns the changes that can be sent, the oldest first, and the time after which there are more. Whether another transfer is in
// the way is not asked here.
//
// The queue asks this before each of its steps, and thousands can wait. So only those are read that are needed.
func Due(tx *sql.Tx, now time.Time) (some []Change, next time.Time, err error) {
	const mostAtOnce = 1000
	late := millis(now.Add(Longest))
	for _, which := range []struct {
		text string
		at   int64
	}{{readyNow, millis(now)}, {readyLate, late}} {
		more, err := find(tx, which.text, which.at, mostAtOnce+1-len(some))
		if err != nil {
			return nil, time.Time{}, err
		}
		some = append(some, more...)
	}
	if len(some) > mostAtOnce {
		some, next = some[:mostAtOnce], now
	} else {
		first, err := find(tx, readySoon, millis(now), late)
		if err != nil {
			return nil, time.Time{}, err
		}
		if len(first) > 0 {
			next = first[0].isDue(now)
		}
	}
	slices.SortFunc(some, func(a, b Change) int { return cmp.Compare(a.N, b.N) })
	return some, next, nil
}

// The questions of Due. What is ready only in more than a minute was saved before the clock was put back, so it is late.
var (
	waiting   = "state = 'settling' AND NOT " + atWork("changes.n")
	readyNow  = waiting + " AND ready <= ? ORDER BY ready LIMIT ?"
	readyLate = waiting + " AND ready > ? ORDER BY ready LIMIT ?"
	readySoon = waiting + " AND ready > ? AND ready <= ? ORDER BY ready LIMIT 1"
)

// isDue returns when a change can be sent. The column ready has the same, but for a clock that was put back.
func (c Change) isDue(now time.Time) time.Time {
	due := c.Since.Add(Longest)
	if (c.Next == 0 || c.Due.IsZero()) && c.Due.Before(due) {
		due = c.Due
	}
	if due.After(now.Add(Longest)) { // the clock can have been put back
		return now
	}
	return due
}

// IsLate reports whether a change has waited for so long that it is sent, although programs still do something with it all the time.
func (c Change) IsLate(now time.Time) bool {
	age := now.Sub(c.Since)
	return age < 0 || age >= Longest // the clock can have been put back
}

// Take says that an item is about to send this version. The caller writes the item in the same transaction. false: something has
// changed since Due, and there must be no item.
func Take(tx *sql.Tx, change, version int64, now time.Time) (bool, error) {
	c, err := Get(tx, change)
	if wire.CodeOf(err) == wire.CodeNotFound {
		return false, nil
	}
	if err != nil || c.Whole != version || c.State != wire.ChangeSettling || c.isDue(now).After(now) {
		return false, err
	}
	if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
		return false, err
	}
	c.State = wire.ChangeQueued
	return true, save(tx, c)
}

// Stopped says that nobody sends the change any more, because a program wants to do something else with it. It waits as if it had just
// become whole, so the queue does not begin again at once. The row in uploads and the item have to be gone.
func Stopped(tx *sql.Tx, change int64, now time.Time) error {
	c, err := Get(tx, change)
	if err != nil || c.State != wire.ChangeQueued {
		return err
	}
	c.waits(now)
	return save(tx, c)
}

// Discarded is for an upload that has ended in another way than with Sent or Failed, such as before the next try, and with Stopped. Its row
// in uploads is gone. If a newer version has taken the place of the one that it has read, nobody needs that any more.
func Discarded(tx *sql.Tx, version int64) (gone []int64, err error) { return drop(tx, version) }

// Sent says that a version has its name at the server. is has the size and the time that the server has shown for it under its temporary
// name, and the hash of its proof. The caller has taken the row in uploads away before, in the same transaction. The change goes on if a
// newer version waits, or if a program can have it open: the core knows that, and calls Left.
func Sent(tx *sql.Tx, change, version int64, is Base, now time.Time) (gone []int64, err error) {
	c, err := Get(tx, change)
	if err != nil {
		return nil, err
	}
	v, err := VersionOf(tx, version)
	if err != nil {
		return nil, err
	}
	is.Version = version
	key := names.Key(c.At.Path, c.IgnoreCase)
	for _, statement := range []struct {
		text string
		args []any
	}{
		{"UPDATE versions SET sent = 1 WHERE n = ?", []any{version}},
		{"DELETE FROM sent WHERE connection = ? AND path_key = ? OR version = ?", []any{c.At.Connection, key, version}},
		{"INSERT INTO sent (connection, path, path_key, version, file, size, mtime, shown, sha256) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			[]any{c.At.Connection, c.At.Path, key, version, c.File, is.Size, packTime(is.MTime), packTime(&v.MTime), is.SHA256}},
		{"DELETE FROM sent WHERE n <= (SELECT max(n) FROM sent) - ?", []any{mostSent}},
	} {
		if err := exec(tx, statement.text, statement.args...); err != nil {
			return nil, err
		}
	}
	if err := tellsEdit(tx, c, version, is, now); err != nil {
		return nil, err
	}
	old := c.Fetched
	c.Base, c.IsUntold = &is, false
	if c.Mode != nil { // the file at the server has it by now, and somebody can change it there
		c.Mode = NewMode(c.Mode.Bits, ModeBase)
	}
	if c.Whole == version {
		c.Whole, c.State, c.Since, c.Due, c.Error, c.IsForced = 0, wire.ChangeOpen, now, time.Time{}, nil, false
		if c.Fetched = 0; c.Next == 0 {
			c.Fetched = version // what a program that has it open sees
		}
	} else if c.Since = now; c.Whole != 0 {
		next, err := VersionOf(tx, c.Whole)
		if err != nil {
			return nil, err
		}
		if next.ClosedAt != nil && next.ClosedAt.Before(now) {
			c.Since = *next.ClosedAt // it can have waited for a long time behind a large one
		}
	}
	if err := save(tx, c); err != nil {
		return nil, err
	}
	return drop(tx, old, version)
}

// Failed says that the server has refused a version for good. If a newer one waits, that is tried by itself. As for Sent, the row in
// uploads is gone.
func Failed(tx *sql.Tx, change, version int64, why *wire.ErrorPayload) (gone []int64, err error) {
	c, err := Get(tx, change)
	if err != nil {
		return nil, err
	}
	if c.Whole == version {
		c.State, c.Error = wire.ChangeFailed, why
		if err := save(tx, c); err != nil {
			return nil, err
		}
	}
	return drop(tx, version)
}

// Diverted gives a change another place in the middle of its sending, because somebody else has changed the file. base is what may be
// replaced there: nothing, or a version of ours. exists: another change has that name, so the caller tries the next one.
func Diverted(tx *sql.Tx, change int64, to wire.Location, base *Base) error {
	c, err := Get(tx, change)
	if err != nil {
		return err
	}
	if err := isFree(tx, to, c.IgnoreCase, c.N); err != nil {
		return err
	}
	c.At, c.Base = to, base
	c.IsUntold = c.IsUntold || base == nil
	return save(tx, c)
}

// Moved follows a rename at the server with everything that is at a place or below it. What has a version above last was written after the
// rename had begun. Its program has got an error for that, so it stays, and nothing is at its place at the server. But in a folder all of it goes
// along: nobody can begin with a file there meanwhile, and at its old place it would wait for a folder that has gone. ErrSending: a step works with
// one of them, and would send it to the old place.
func Moved(tx *sql.Tx, from, to wire.Location, ignoreCase bool, last int64, now time.Time) error {
	all, err := Below(tx, from, ignoreCase)
	if err != nil {
		return err
	}
	was, _ := split(from.Path)
	stays := map[string]bool{} // the files that are still at the old place, see volume.Node
	for _, c := range all {
		if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
			return orSending(err)
		}
		at := wire.Location{Connection: to.Connection, Path: rebase(c.At.Path, from.Path, to.Path)}
		isFreeThere := isFree(tx, at, ignoreCase, c.N)
		if isFreeThere != nil && wire.CodeOf(isFreeThere) != wire.CodeExists {
			return isFreeThere
		}
		if c.Newest() > last && at == to || isFreeThere != nil { // below it, its folder has gone, so whoever has written since had the file open
			c.Base = nil
			stays[c.File] = true
		} else {
			if folder, _ := split(to.Path); at == to && folder != was {
				c.Neighbours = nil // it has others beside it there
			}
			c.At, c.IgnoreCase = at, ignoreCase
		}
		if c.State == wire.ChangeQueued { // its item has the old place
			if err := forgetItem(tx, c.N); err != nil {
				return err
			}
			c.waits(now)
		}
		if err := save(tx, c); err != nil {
			return err
		}
	}
	files, err := list(tx, scanSent, "SELECT "+sentColumns+" FROM sent WHERE "+inside+" ORDER BY n", insideOf(from, ignoreCase)...)
	if err != nil {
		return err
	}
	for _, f := range files {
		path := rebase(f.At.Path, from.Path, to.Path)
		key := names.Key(path, ignoreCase)
		if err := exec(tx, "DELETE FROM sent WHERE connection = ? AND path_key = ? AND version <> ?", to.Connection, key, f.Base.Version); err != nil {
			return err
		}
		if stays[f.File] { // programs go on with the change under the old name, so what the server has under the new one is another file for them
			f.File = path + "\x00" + rand.Text()
		}
		if err := exec(tx, "UPDATE sent SET path = ?, path_key = ?, file = ? WHERE version = ?", path, key, f.File, f.Base.Version); err != nil {
			return err
		}
	}
	return TookAway(tx, from)
}

// Follow gives a change another place whose file at the server is gone, so nothing changes there. In its own folder, somebody has to say that this is
// the right one, see New.Neighbours. But in another folder that file has never been, so the change is a new file there: to has the place and what is
// beside it. exists: another change has the place. ErrSending: the queue is at it. not_found: it was deleted or cut off meanwhile, and stays where it was.
func Follow(tx *sql.Tx, change int64, to New, now time.Time) error {
	c, err := Get(tx, change)
	switch {
	case err != nil:
		return err
	case !c.HasPlace():
		return errGone
	}
	if isBusy, err := isAtWork(tx, c.N); err != nil || isBusy {
		return orSending(err)
	}
	if err := isFree(tx, to.At, to.IgnoreCase, c.N); err != nil {
		return err
	}
	from := c.At
	was, _ := split(from.Path)
	if folder, _ := split(to.At.Path); folder != was {
		c.Base, c.Neighbours = nil, to.Neighbours
	}
	c.At, c.IgnoreCase = to.At, to.IgnoreCase
	if c.State == wire.ChangeQueued { // its item has the old place
		if err := forgetItem(tx, c.N); err != nil {
			return err
		}
		c.waits(now)
	}
	if err := save(tx, c); err != nil {
		return err
	}
	return TookAway(tx, from)
}

// Removed follows a deletion at the server, as Moved does for a rename. item is the deletion.
func Removed(tx *sql.Tx, at wire.Location, ignoreCase bool, last, item int64, now time.Time) (gone []int64, err error) {
	all, err := Below(tx, at, ignoreCase)
	if err != nil {
		return nil, err
	}
	for _, c := range all {
		if c.Newest() > last {
			c.Base = nil
			if err := save(tx, c); err != nil {
				return nil, err
			}
			continue
		}
		more, _, err := Remove(tx, c.N, item, now)
		if err != nil {
			return nil, err
		}
		gone = append(gone, more...)
	}
	if err := exec(tx, "DELETE FROM sent WHERE "+inside, insideOf(at, ignoreCase)...); err != nil {
		return nil, err
	}
	return gone, TookAway(tx, at)
}

// Touched is for a place where a step of people has put something else, or from which it has taken something: what is there now is no file of ours, even if
// it looks like the one that we have sent. The names count without case, because nobody asks the server for that: at worst, a file counts as any other.
// What a program has begun to change there gets a base that is in doubt, but for isBack, see News. touched are these changes.
func Touched(tx *sql.Tx, at wire.Location, isBack bool) (touched []int64, err error) {
	for _, ignoreCase := range []bool{false, true} {
		if err := exec(tx, "DELETE FROM sent WHERE "+inside, insideOf(at, ignoreCase)...); err != nil {
			return nil, err
		}
		if isBack {
			continue
		}
		all, err := find(tx, placed+" AND ignore_case = ? AND "+inside, append([]any{ignoreCase}, insideOf(at, ignoreCase)...)...) // each by its own rule
		if err != nil {
			return nil, err
		}
		for _, c := range all {
			if c.Base = c.Base.InDoubt(); c.Base != nil && names.Key(c.At.Path, ignoreCase) == names.Key(at.Path, ignoreCase) {
				c.Base.WasTaken = false // something is there again, or TookAway comes after this
			}
			if err := save(tx, c); err != nil {
				return nil, err
			}
			touched = append(touched, c.N)
		}
	}
	if isBack {
		return nil, nil
	}
	// What programs have seen in the last engine is read when one of them asks for something, and that can be after this. Of ours, the number says enough.
	const doubt = `json_set(base, iif(base ->> '$.sha256' IS NULL, '$.unknown', '$.weak'), json('true'))`
	return touched, exec(tx, "UPDATE seen SET base = "+doubt+" WHERE connection = ? AND (? = '' OR path = ? COLLATE NOCASE OR "+
		"substr(path, 1, length(?) + 1) = ? || '/' COLLATE NOCASE) AND base ->> '$.version' IS NULL", at.Connection, at.Path, at.Path, at.Path, at.Path)
}

// rebase returns a path below one folder as it is below another one.
func rebase(path, from, to string) string {
	names := strings.Split(path, "/")[strings.Count(from, "/")+1:]
	return strings.TrimSuffix(to+"/"+strings.Join(names, "/"), "/")
}

// WasTaken is in front of a name in Change.Neighbours that we have taken away ourselves. No name has it in it.
const WasTaken = "/"

// TookAway is for such a name. That it is not there any more says nothing about the folder. But if it is there again, that is the right one. The same is so
// for the base of a change, if a program has the file open.
func TookAway(tx *sql.Tx, at wire.Location) error { return marks(tx, at, true) }

// CameBack is for a name to which one of our steps has brought something. Its folder is the right one, so from now on it counts again if that is not there
// any more: a disk can be missing.
func CameBack(tx *sql.Tx, at wire.Location) error { return marks(tx, at, false) }

func marks(tx *sql.Tx, at wire.Location, wasTaken bool) error {
	for _, ignoreCase := range []bool{false, true} { // each by its own rule
		all, err := find(tx, placed+" AND ignore_case = ? AND connection = ? AND path_key = ? AND base IS NOT NULL", ignoreCase, at.Connection, names.Key(at.Path, ignoreCase))
		if err != nil {
			return err
		}
		for _, c := range all {
			c.Base.WasTaken = wasTaken
			if err := save(tx, c); err != nil {
				return err
			}
		}
	}
	folder, name := split(at.Path)
	is := WasTaken + name
	if wasTaken {
		name, is = is, name
	}
	all, err := find(tx, "connection = ? AND instr(neighbours, ?) > 0", at.Connection, packJSON(is)) // thousands can wait, and few of them know the name
	if err != nil {
		return err
	}
	for _, c := range all {
		if own, _ := split(c.At.Path); own != folder || !slices.Contains(c.Neighbours, is) {
			continue
		}
		c.Neighbours[slices.Index(c.Neighbours, is)] = name
		if err := save(tx, c); err != nil {
			return err
		}
	}
	return nil
}

func split(path string) (folder, name string) {
	i := strings.LastIndexByte(path, '/')
	return path[:max(i, 0)], path[i+1:]
}

const sentColumns = "connection, path, version, file, size, mtime, shown, sha256"

func scanSent(row scanner) (f SentFile, err error) {
	var mtime, shown sql.NullString
	if err := row.Scan(&f.At.Connection, &f.At.Path, &f.Base.Version, &f.File, &f.Base.Size, &mtime, &shown, &f.Base.SHA256); err != nil {
		return SentFile{}, err
	}
	f.Base.IsOthers = f.Base.SHA256 == "" // see HasTime; what we have sent has one
	at, err := unpackTime(shown)
	if err == nil {
		f.Base.MTime, err = unpackTime(mtime)
	}
	if at != nil {
		f.Shown = *at
	}
	return f, damaged(err)
}

// SentIn returns what we have sent into a folder, by name.
func SentIn(tx *sql.Tx, folder wire.Location, ignoreCase bool) (map[string]SentFile, error) {
	files, err := list(tx, scanSent, "SELECT "+sentColumns+" FROM sent WHERE "+inside, insideOf(folder, ignoreCase)...)
	if err != nil {
		return nil, err
	}
	all := map[string]SentFile{}
	for _, f := range files {
		if above, name := split(f.At.Path); above == folder.Path {
			all[name] = f
		}
	}
	return all, nil
}

// SentAs returns where the server has a version of ours, and how. ErrSending: it is not there yet, but somewhere on its way.
func SentAs(tx *sql.Tx, version int64) (f SentFile, ok bool, err error) {
	f, err = scanSent(tx.QueryRow("SELECT "+sentColumns+" FROM sent WHERE version = ?", version))
	if err == nil {
		return f, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SentFile{}, false, err
	}
	isWaiting, err := has(tx, "SELECT 1 FROM changes WHERE whole = ? AND "+willBeSent, version)
	if err == nil && isWaiting {
		err = ErrSending
	}
	return SentFile{}, false, err
}

// IsCircle reports whether a change that waits for the version before it, see SentAs, is itself what that waits for in the end, so none of them would ever be
// sent. That can be the change itself, or several whose files have swapped their names before the server had them.
func IsCircle(tx *sql.Tx, change Change) (bool, error) {
	was := map[int64]bool{}
	for c := change; c.Base != nil && c.Base.Version != 0 && !was[c.N]; {
		was[c.N] = true
		before, err := find(tx, "whole = ? AND "+willBeSent, c.Base.Version)
		if err != nil || len(before) == 0 {
			return false, err
		}
		if c = before[0]; c.N == change.N {
			return true, nil
		}
	}
	return false, nil // or there is one behind it, and that ends without this change
}

// willBeSent is true for the changes with a version that the queue will send.
const willBeSent = "state IN ('settling', 'queued')"

// conflictNote is what ConflictName adds.
var conflictNote = regexp.MustCompile(` \(conflict \d{4}-\d\d-\d\d \d\d\.\d\d( \d+)?\)$`)

// cutName returns a name without its extension and without what ConflictName has added, and the extension.
func cutName(name string) (stem, ext string) {
	if note := conflictNote.FindString(name); note == name { // the dot in the time begins no extension
		return name, ""
	} else {
		name = strings.TrimSuffix(name, note)
	}
	stem = name
	// As in the queue: what follows the last dot of a hidden file or of "Dr. Smith" is no extension.
	if e := path.Ext(name); e != name && !strings.Contains(e, " ") && len(e) < 32 {
		stem, ext = strings.TrimSuffix(name, e), e
	}
	if note := conflictNote.FindString(stem); len(note) < len(stem) {
		stem = strings.TrimSuffix(stem, note)
	}
	return stem, ext
}

// NameBefore returns the name of which ConflictName has made this one, as far as there was room for it.
func NameBefore(name string) string {
	stem, ext := cutName(name)
	return stem + ext
}

// ConflictName is the name of a file whose own name has the version of somebody else. The first one has the number 1. The file of a conflict
// gets another time or number, and no second note.
func ConflictName(name string, at time.Time, number int) string {
	return ConflictNameUpTo(longestName, name, at, number)
}

const longestName = 255 // bytes, on most disks and servers

// ConflictNameUpTo is ConflictName for a place where a name can have only so many bytes, as in an encrypted folder.
func ConflictNameUpTo(longest int, name string, at time.Time, number int) string {
	note := " (conflict " + at.Format("2006-01-02 15.04")
	if number > 1 {
		note += fmt.Sprintf(" %d", number)
	}
	return withNote(longest, name, note+")")
}

// IsConflict reports whether ConflictNameUpTo has made a name of another one. That can be the name of a conflict too.
func IsConflict(longest int, name, of string) bool {
	stem, ext := cutName(name)
	note := strings.TrimSuffix(strings.TrimPrefix(name, stem), ext)
	return note != "" && withNote(longest, of, note) == name
}

func withNote(longest int, name, note string) string {
	stem, ext := cutName(name)
	for len(stem)+len(note)+len(ext) > longest && stem != "" {
		letters := []rune(stem)
		stem = string(letters[:len(letters)-1])
	}
	return stem + note + ext
}
