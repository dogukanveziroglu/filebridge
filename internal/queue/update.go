package queue

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// An update replaces a file only if the one at the source was changed later. That needs a target that
// keeps the times of files, and in every other case the file at the target stays as it is.

// verdict says what an update does with a file that exists on both sides.
type verdict int

const (
	isChanged   verdict = iota // it replaces the one at the target
	isUnchanged                // the target has it already
	isOlder                    // the target has a newer one
	isUnknown                  // nobody can tell
)

// judge compares the file at the source with the one at the target. step is how exactly the target keeps
// the time of a file, or 0 if it does not. A size that is not known, such as that of an online document,
// says nothing against two times that are the same, except in an encrypted folder, see isDamaged.
func judge(source, target wire.Entry, step time.Duration, longest int) verdict {
	switch {
	case step <= 0 || source.MTime == nil || target.MTime == nil:
		return isUnknown
	case canBeCopy(*source.MTime, *target.MTime, step):
		if isOtherSize(source.Size, target.Size, longest) {
			return isChanged
		}
		return isUnchanged
	case hasSameSize(source, target) && !isWhole(*target.MTime, time.Second) && isShownFor(*source.MTime, *target.MTime):
		// Most servers keep only whole seconds, for example. This file was once copied there, and now it would come
		// back. If the target has a whole second too, the two can as well be two versions.
		return isUnchanged
	case source.MTime.After(*target.MTime):
		if !isKept(*source.MTime) && !keptAs(*source.MTime).After(*target.MTime) {
			return isUnknown // its copy would never be later than this, and it would be copied again every time
		}
		return isChanged
	}
	return isOlder
}

// isOtherSize reports whether a file at the target certainly has another size than the one that is copied there, whose size can be unknown
// too. longest is that of Names.
func isOtherSize(source, target *int64, longest int) bool {
	if source == nil || target == nil {
		return isDamaged(target, longest)
	}
	return *source != *target
}

// isDamaged reports whether a file with this size at the target is certainly damaged. If longest, which is that of Names, says something, the
// folder is encrypted. There a size is only unknown if no encrypted file can have it.
func isDamaged(size *int64, longest int) bool { return size == nil && longest > 0 }

const whyDamaged = "but is damaged: no encrypted file has its size"

func hasSameSize(a, b wire.Entry) bool { return a.Size != nil && b.Size != nil && *a.Size == *b.Size }

// isShownFor reports whether a server with less exact times shows this one for the copy of a file that has the other one.
// It leaves out the rest of a step. For a time before 1970 that can be the next step and not the last one, as with Samba,
// because nanoseconds are counted from there. The seconds of SFTP begin again, see canBeCopy.
func isShownFor(shown, own time.Time) bool {
	step := stepOf(shown)
	for _, own := range []time.Time{own, keptAs(own)} {
		turns := (own.Unix() - shown.Unix() + 1<<31) >> 32
		at, last := time.Unix(shown.Unix()+turns<<32, int64(shown.Nanosecond())), own.Truncate(step)
		if at.Equal(last) || own.Unix() < 0 && at.Equal(last.Add(step)) {
			return true
		}
	}
	return false
}

// canBeCopy reports whether two times can be those of a file and of its copy, in either direction. Three things change
// a time that is far away:
//
//   - On this computer and over SMB, it is sent as nanoseconds with 64 bits. See keptAs.
//   - The seconds of SFTP have 32 bits and begin again after 2106: a time before 1970 is shown as one before 2106, for
//     example.
//   - Some disks, such as ext4 and older ones with XFS, know no time before 1901 or after 2038. They keep the last one
//     that they know.
func canBeCopy(a, b time.Time, step time.Duration) bool {
	isCut := func(file, copied time.Time) bool {
		end := copied.Unix()
		return end == math.MinInt32 && file.Unix() < end || end == math.MaxInt32 && file.Unix() > end
	}
	for _, a := range []time.Time{a, keptAs(a)} {
		for _, b := range []time.Time{b, keptAs(b)} {
			turns := (b.Unix() - a.Unix() + 1<<31) >> 32 // the nearest number of them
			if isSameStep(time.Unix(a.Unix()+turns<<32, int64(a.Nanosecond())), b, step) || isCut(a, b) || isCut(b, a) {
				return true
			}
		}
	}
	return false
}

// keptAs returns the time that most copies of a file with this one get. After the year 2262, it is one after 1677.
func keptAs(t time.Time) time.Time { return time.Unix(0, t.UnixNano()) }

func isKept(t time.Time) bool { return keptAs(t).Equal(t) }

// steps are how exactly the disks and servers that are known keep the times of files, besides those that do it in
// nanoseconds. Each is a whole number of those before it.
var steps = []time.Duration{100 * time.Nanosecond, time.Microsecond, time.Millisecond, 10 * time.Millisecond, time.Second, longestStep}

const longestStep = 2 * time.Second

// stepOf returns the longest of the steps in which the disk or the server of a file can keep times if it shows this one,
// or 0 if it is none of them.
func stepOf(t time.Time) (longest time.Duration) {
	for _, step := range steps {
		if isWhole(t, step) {
			longest = step
		}
	}
	return longest
}

// isSameStep reports whether two times can be the same one, of which one side has kept only whole steps. It
// does not matter in which direction that was rounded.
func isSameStep(a, b time.Time, step time.Duration) bool {
	return a.Equal(b) || a.Sub(b).Abs() < step && (isWhole(a, step) || isWhole(b, step))
}

// isWhole reports whether a time is a whole number of steps, for steps that are a part of a second or some
// seconds.
func isWhole(t time.Time, step time.Duration) bool {
	if step < time.Second {
		return t.Nanosecond()%int(step) == 0
	}
	return t.Nanosecond() == 0 && t.Unix()%int64(step/time.Second) == 0
}

// reason says why the file at the target stays as it is, although it is or can be another one. A damaged one stays too if it is newer: another
// program can be writing it at this moment.
func (v verdict) reason(source, target wire.Entry, name string, longest int) string {
	damage := ""
	if isDamaged(target.Size, longest) {
		damage = ", " + whyDamaged
	}
	if v == isOlder {
		format := "2006-01-02 15:04:05"
		if target.MTime.Unix() == source.MTime.Unix() {
			format += ".999999999"
		}
		return fmt.Sprintf("%q at the target is newer (%s there, %s here, in UTC)%s", name, target.MTime.UTC().Format(format), source.MTime.UTC().Format(format), damage)
	}
	text := fmt.Sprintf("%q exists already at the target%s, and nobody can tell which of the two is newer", name, damage)
	if source.MTime != nil && !isKept(*source.MTime) {
		text += fmt.Sprintf(": a copy cannot keep the time of the file here (%s, in UTC)", source.MTime.UTC().Format("2006-01-02 15:04:05"))
	}
	return text
}

// outlast makes sure that every later change of a file that an update has just read is seen by the next one. A program
// can save it again in the same second, with the same size. If the target keeps only whole seconds, or the source shows
// no more, that would count as unchanged for ever. So if the file is as new as that, somebody looks at it once more as
// soon as its second is over. began is when the upload has begun. If the file has to be copied again, the error is
// savedAgain. That never makes an item fail: it costs no attempt, there is an end to it, and the last attempt counts as
// it is.
func (s *Service) outlast(r *run, t transfer, it item, u upload, began time.Time) error {
	if t.onConflict != wire.Update || it.mtime == nil || began.Sub(*it.mtime).Abs() >= longestStep || it.attempts >= len(retryPauses) || s.copiedAgain(t, it, 0) >= mostCopies {
		return nil
	}
	step, err := s.stepIn(s.ctx, r, t, it, above(u.Target))
	if err != nil || step == 0 {
		return err
	}
	own := stepOf(*it.mtime)
	next := it.mtime.Add(max(step, own)) // from then on, each change has a time that is certainly later
	if !began.Before(next) {
		return nil
	}
	select {
	case <-time.After(time.Until(next)):
	case <-s.ctx.Done():
		return errInterrupted
	}
	var found wire.Entry
	err = s.ask(s.ctx, r, func() (err error) {
		found, err = s.files.Stat(s.ctx, it.source)
		return err
	}, it.source)
	switch {
	case s.ctx.Err() != nil:
		return errInterrupted
	case err != nil || found.Kind != wire.File || found.MTime == nil:
		return nil // the copy is right all the same
	}
	copied := entry(u.Target.Path, it.size, new(it.mtime.Truncate(step)))
	isSame := found.MTime.Equal(*it.mtime) && (found.Size == nil || it.size == nil || *found.Size == *it.size)
	if isSame && !began.Before(it.mtime.Add(own)) || !isSame && judge(found, copied, step, 0) != isUnchanged {
		return nil
	}
	s.copiedAgain(t, it, 1)
	return savedAgain{wire.Errorf(wire.CodeRemoteError, "%q can have been saved again right after it was read, and by the size and the time nobody could tell that later, so it is copied once more", shown(it.source))}
}

// mostCopies is how often a file is copied once more because of outlast.
const mostCopies = 2

// copiedAgain adds something to the number of times that an item was copied once more, and returns it. It begins again with
// the engine, which can cost two more copies and nothing else.
func (s *Service) copiedAgain(t transfer, it item, more int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.memory[t.n]
	if m == nil {
		return mostCopies // the transfer has just ended
	}
	if m.again == nil {
		m.again = map[int64]int{}
	}
	if more != 0 { // the others need no room
		m.again[it.n] += more
	}
	return m.again[it.n]
}

// savedAgain marks an error after which the next attempt begins at once. A program may go on saving the file, and
// after a pause, it would not be the one any more that was seen.
type savedAgain struct{ error }

func (e savedAgain) Unwrap() error { return e.error }

// asksForTimes reports whether an update does not know yet how the target keeps the times of files. It has
// to know that before it reads the first folder.
func (t transfer) asksForTimes() bool { return t.onConflict == wire.Update && !t.timeStep.Valid }

const noUpdate = "An update is not possible at this target, because it does not keep the times of files, or because nobody can find that out. " +
	"The files that exist there stay as they are. To copy them all the same, choose to replace them."

// findTimeStep finds out how the target keeps the times of files, by the marker that the transfer has
// just put there.
func (s *Service) findTimeStep(ctx context.Context, r *run, t transfer) error {
	var u upload
	err := s.read(r, func(tx *sql.Tx) (err error) {
		if t, err = transferByNumber(tx, t.n); err == nil {
			u, err = scanUpload(tx.QueryRow("SELECT "+uploadColumns+" FROM uploads WHERE transfer = ? AND item = 0 AND receipt IS NOT NULL", t.n))
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil // the target takes no marker, or the transfer was removed
		}
		return err
	})
	switch {
	case err != nil:
		return err
	case t.state != active:
		return errStale
	}
	var step time.Duration
	if u.n != 0 {
		err = s.ask(ctx, r, func() (err error) {
			step, err = s.files.TimeStep(ctx, u.Upload)
			return err
		}, u.Target)
	}
	if err != nil && !noAnswer(err) {
		err = cmp.Or(s.sameDisk(ctx, r, t), err)
	}
	if err != nil {
		if noAnswer(err) {
			return err
		}
		if u.tries < len(retryPauses) { // it can be bad luck
			err = s.waitForTarget(r, t, aboutTarget(err))
			return cmp.Or(s.write(r, func(tx *sql.Tx) error {
				return exec(tx, sqlf("UPDATE uploads SET tries = tries + 1 WHERE n = ?", u.n))
			}), err)
		}
		s.log.Warn("nobody knows how the target keeps the times of files", "transfer", t.id, "error", err)
	}
	return s.write(r, func(tx *sql.Tx) error {
		if step <= 0 {
			if err := warn(tx, t.n, mostWarnings, noUpdate); err != nil {
				return err
			}
		}
		return exec(tx, sqlf("UPDATE transfers SET time_step = ? WHERE n = ?", max(step, 0), t.n))
	})
}

// stepIn is step for the files in one folder of the target, for the sake of an item. Another disk can be
// mounted there, and only this computer says so. If that keeps the times less exactly, every file on it
// would look older than its source, night after night.
func (s *Service) stepIn(ctx context.Context, r *run, t transfer, it item, folder wire.Location) (time.Duration, error) {
	if t.step() == 0 || t.mount.String == "" || folder == t.target {
		return t.step(), nil
	}
	mount, err := s.folder(ctx, r, folder)
	switch {
	case wire.CodeOf(err) == wire.CodePathNotFound || err == nil && (mount == "" || mount == t.mount.String):
		return t.step(), nil
	case err != nil:
		return 0, err
	}
	s.mu.Lock()
	m := s.memory[t.n]
	if m == nil {
		m = &memory{} // the transfer has just ended
	}
	step, known := m.steps[mount]
	s.mu.Unlock()
	if known {
		return step, nil
	}
	// Whoever settles the uploads deletes the marker, as soon as the item does nothing more.
	id := strings.ToLower(rand.Text())
	u := Upload{Item: id, Source: it.source, Target: wire.Location{Connection: folder.Connection, Path: join(folder.Path, "fb-"+id+".partial")}}
	err = s.write(r, func(tx *sql.Tx) error {
		return exec(tx, sqlf(`INSERT INTO uploads (id, transfer, item, source_connection, source_path, target_connection, target_path, target_key) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, t.n, it.n, u.Source.Connection, u.Source.Path, u.Target.Connection, u.Target.Path, u.Target.Path))
	})
	if err != nil {
		return 0, err
	}
	err = s.ask(ctx, r, func() (err error) {
		if err = s.files.Mark(ctx, u); err == nil {
			step, err = s.files.TimeStep(ctx, u)
		}
		return err
	}, folder)
	if noAnswer(err) || wire.CodeOf(err) == wire.CodeRemoteError && it.attempts < len(retryPauses) { // it can be bad luck
		return 0, err
	}
	if err != nil {
		step = 0
		s.log.Warn("nobody knows how a disk in the target folder keeps the times of files", "transfer", t.id, "disk", mount, "error", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.steps == nil {
		m.steps = map[string]time.Duration{}
	}
	m.steps[mount] = max(step, 0)
	return m.steps[mount], nil
}

// outdatedText is the warning with the number of files that were left out although the one at the target
// differs, or can differ.
func outdatedText(t transfer) string {
	if t.onConflict == wire.Update {
		return fmt.Sprintf("Files that are newer at the target, or of which nobody can tell: %d. They were not copied; the list of files names them.", t.outdated)
	}
	return fmt.Sprintf("Files that exist already at the target, but with another size or an older time: %d. They were not copied; the list of files names them.", t.outdated)
}
