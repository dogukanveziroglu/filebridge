package volume

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for a program that gives a file another time which the server has already, as cp -p, rsync -t, tar and touch do. That is no change of
// its content. So nobody gets a conflict because of it, the file keeps its number and its version, and whoever has it open goes on.

// timing is such a step on its way. The server can have the new time a while before anybody here knows that, and then the file would look as if
// somebody else had changed it.
type timing struct {
	was  wire.Entry // what the server has shown before
	to   time.Time
	done chan struct{}
}

// whenTimed waits until no program gives a file at a place another time. After a step whose answer was lost, it asks the server first.
func (w *writes) whenTimed(ctx context.Context, at wire.Location) error {
	for hasAsked := false; ; {
		w.mu.Lock()
		is := w.timing[at]
		late := w.lateAt(at)
		var done chan struct{}
		if is != nil {
			done = is.done
		} else if late != nil && !hasAsked {
			hasAsked, done = true, w.asksFor(at, late)
		}
		w.mu.Unlock()
		if done == nil {
			return nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// times begins such a step. false: another one is on its way there. The caller holds the lock.
func (w *writes) times(at wire.Location, was wire.Entry, to time.Time) (done func(), ok bool) {
	if w.timing[at] != nil {
		return nil, false
	}
	is := &timing{was, to, make(chan struct{})}
	w.timing[at] = is
	delete(w.late, at)
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.timing, at)
		close(is.done)
	}, true
}

// asBefore lets a list that has the new time already show the file as it was, as long as the step is on its way. The caller holds the lock.
func (w *writes) asBefore(at wire.Location, e *wire.Entry) {
	is, late := w.timing[at], w.lateAt(at)
	if is == nil && late != nil {
		is = &late.timing
	}
	if is == nil || e.Kind != wire.File || !hasSameSize(*e, is.was) {
		return
	}
	isNew := func(t *time.Time) bool { return t != nil && changes.IsKeptAs(is.to, *t) }
	if isNew(e.MTime) || e.MTime == nil && (isNew(e.Listed) || e.Listed != nil && changes.IsListedAs(*e.Listed, is.to)) {
		if e.MTime, e.Listed = is.was.MTime, is.was.Listed; is.done == nil {
			w.asksFor(at, late)
		}
	}
}

func hasSameSize(a, b wire.Entry) bool {
	return a.Size == nil && b.Size == nil || a.Size != nil && b.Size != nil && *a.Size == *b.Size
}

// lateFor is how long such a step can still happen after its answer was lost. The queue waits for as long, see queue.Files.Move.
const lateFor = 5 * time.Minute

// lateTime is such a step whose answer was lost. If the server has the new time later, it is from a program here, and not from somebody else.
type lateTime struct {
	timing
	file  string // Node.File
	until time.Time
	asked chan struct{} // is closed when somebody has found out what has become of it; nil if nobody is at it
}

// lateAt returns such a step at a place, or nil. The caller holds the lock.
func (w *writes) lateAt(at wire.Location) *lateTime {
	is := w.late[at]
	if is != nil && time.Now().After(is.until) {
		delete(w.late, at)
		return nil
	}
	return is
}

// comesLate notes such a step. The caller does not hold the lock.
func (w *writes) comesLate(at wire.Location, was wire.Entry, file string, to time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	maps.DeleteFunc(w.late, func(_ wire.Location, is *lateTime) bool { return time.Now().After(is.until) })
	is := &lateTime{timing: timing{was: was, to: to}, file: file, until: time.Now().Add(lateFor)}
	w.late[at] = is
	w.asksFor(at, is)
}

// staysLate notes the step of before again, which can be nil, because the one after it has done nothing. The caller does not hold the lock.
func (w *writes) staysLate(at wire.Location, is *lateTime) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if is != nil && w.late[at] == nil {
		w.late[at] = is
	}
}

// latesGo lets such steps go along with what a program has given another name: some servers do them with the open file. The caller holds the lock.
func (w *writes) latesGo(from, to wire.Location) {
	w.latesEnd(to, time.Now())
	for at, is := range maps.Clone(w.late) {
		if at.Connection == from.Connection && isIn(at.Path, from.Path) {
			delete(w.late, at)
			w.late[wire.Location{Connection: to.Connection, Path: to.Path + at.Path[len(from.Path):]}] = is
		}
	}
}

// latesEnd forgets those from before a moment at a place whose file is another one since, or below it. The caller holds the lock.
func (w *writes) latesEnd(at wire.Location, when time.Time) {
	maps.DeleteFunc(w.late, func(other wire.Location, is *lateTime) bool {
		return other.Connection == at.Connection && isIn(other.Path, at.Path) && !is.until.Add(-lateFor).After(when)
	})
}

// asksFor finds out whether the server has done a late step, and closes what it returns when that is known. The caller holds the lock.
func (w *writes) asksFor(at wire.Location, is *lateTime) (done chan struct{}) {
	if is.asked != nil {
		return is.asked
	}
	done = make(chan struct{})
	is.asked = done
	go func() {
		ctx, cancel := hurry(context.Background())
		defer cancel()
		news, err := w.with.Steps.HasTime(ctx, at, is.was, is.file, is.to)
		if err == nil && len(news.Timed) > 0 {
			err = w.follows(&news, nil)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		is.asked = nil
		close(done)
		if err == nil && len(news.Timed) > 0 && w.late[at] == is {
			delete(w.late, at)
		}
	}()
	return done
}

// setTimeThere is SetTime for what the server has. errFaster: a program has begun to change it, or another one gives it a time too.
func (w *writable) setTimeThere(ctx context.Context, at wire.Location, file Node, to time.Time, by Program) error {
	c := w.writes
	if err := w.isRefused(at); err != nil {
		return err
	}
	// Before anything else, because a server that cannot do it would be asked something for each file of a large copy.
	if err := w.with.Steps.SetsTimes(ctx, at); err != nil {
		return err
	}
	if err := w.mayChange(ctx, file.Path, by); err != nil {
		return err
	}
	if err := c.whenOver(ctx, at); err != nil {
		return err
	}
	if err := c.whenTimed(ctx, at); err != nil {
		return err
	}
	c.mu.Lock()
	n := int64(0)
	if e := c.places[at]; e != nil {
		n = e.row.N
	}
	c.mu.Unlock()
	defer w.holds(n)() // what a program saves meanwhile would find another time than it has seen
	err := c.lockWith(ctx, folderOf(at))
	is, isThere, isIt := w.stillAt(at, file)
	c.mu.Unlock()
	if err == nil && !isThere { // nobody has a list of its folder any more
		if _, isThere, err = w.looks(ctx, file.Path); err == nil && !isThere {
			return missing(file.Path)
		}
		if err == nil {
			err = c.lockWith(ctx, folderOf(at))
			is, _, isIt = w.stillAt(at, file)
			c.mu.Unlock()
		}
	}
	switch {
	case err != nil:
		return err
	case is.Kind == wire.File && (is.Size == nil || is.isWhole): // the server does not say it, and nobody could tell later that it is still the same file
		return errors.ErrUnsupported
	case !isIt:
		return errOtherFile
	}
	c.mu.Lock()
	now := w.nodeAt(folderOf(at), "", is)
	e := c.places[at]
	isBegun := e != nil && (e.row.N != n || e.isShown())
	var done func()
	ok, late := false, c.lateAt(at)
	if !isBegun {
		done, ok = c.times(at, is.Entry, to)
	}
	c.mu.Unlock()
	if !ok {
		return errFaster
	}
	news, err := w.with.Steps.SetTime(ctx, at, is.Entry, now.File, to)
	if err == nil {
		err = c.follows(&news, nil)
	}
	done()
	switch code := wire.CodeOf(err); {
	case err == nil:
	case errors.Is(err, errors.ErrUnsupported), code == wire.CodeInUse, code == wire.CodeRemoteDenied:
		// The server has said no, or was not asked. If this counted as a lost answer, what somebody else saves now would look like the file with this time.
		c.staysLate(at, late)
	case code == wire.CodeChanged, code == wire.CodePathNotFound:
		if late != nil { // it can be the step of before, about which nobody could ask a moment ago
			c.comesLate(at, late.was, late.file, late.to)
			_ = c.whenTimed(ctx, at)
		}
		_, _, _ = w.looks(ctx, file.Path) // so that whoever tries once more finds what is there now
	default: // the server can have it, also if it was only the disk of this computer that has refused to write that down
		c.comesLate(at, is.Entry, now.File, to)
	}
	return err
}

var errOtherTime = errors.New("the file has got another time a moment ago") // no program gets it, see begin

// hasOtherTime reports whether the base of a change has got another time and memory does not know that yet: with the old one, what a program saves now
// would be a conflict with nobody. It can be the same time once more, but the number that the file has since then looks as if the server had it from us.
func hasOtherTime(tx *sql.Tx, change int64, known *changes.Base) bool {
	c, err := changes.Get(tx, change)
	if err != nil || known == nil || c.Base == nil || known.MTime == nil || c.Base.MTime == nil { // Next says it if the change is not there any more
		return false
	}
	isIt := known.Size == c.Base.Size && known.SHA256 == c.Base.SHA256 && (known.Version == 0 || known.Version == c.Base.Version)
	return isIt && (known.Version != c.Base.Version || !known.MTime.Equal(*c.Base.MTime))
}

// takesTimes puts into memory what such steps have done. The queue tells of each one, and so does the program that has waited for it. The one that comes
// later finds nothing to do, also if there was another step in between. The caller holds the lock.
func (w *writes) takesTimes(news *changes.News) {
	for _, t := range news.Timed {
		if t.File == "" { // without a number, whoever has got this time already would look like somebody who has seen an older version
			if !w.timedAt[t.At].Before(news.When) {
				continue
			}
			if len(w.timedAt) >= mostPairs {
				clear(w.timedAt)
			}
			w.timedAt[t.At] = news.When
		}
		w.anotherAt(t.At, news.When) // whoever reads one that somebody else had replaced before could take this one for it
		folder, name := folderAndName(t.At)
		w.sendings++
		if t.File != "" { // if the time of before comes back, somebody else has put another file there, perhaps with another content
			w.rewrites(t.File)
		}
		isOld := false // what is told late can be from before another step, and the time of before can be the one of now again
		if all := w.sent[folder]; all != nil {
			f, isKnown := all[name]
			isOld = isKnown && news.When.Before(f.timed)
			switch {
			case isOld:
			case isKnown && t.Is(&f.Base) && (t.Version == 0 || t.Version == f.Base.Version):
				f.Base.MTime, f.Base.IsWeak, f.Shown, f.timed = t.Now.MTime, f.Base.IsWeak || t.IsNew && f.Base.SHA256 != "", t.Shown, news.When
				all[name] = f
			case t.Version != 0 && (!isKnown || f.Base.Version < t.Version): // it was not ours before, and it keeps the version that programs know
				base := changes.Base{Size: *t.Now.Size, MTime: t.Now.MTime, Version: t.Version, IsOthers: t.IsOthers}
				all[name] = sentFile{changes.SentFile{At: t.At, Base: base, File: t.File, Shown: t.Shown}, nodeOf("", t.Was[0], news.When, false).Version, news.When}
			}
		}
		if o := w.own[folder][name]; t.File == "" {
			w.outdates(t.At, news.When, false)
			if t.Is(&changes.Base{Size: changes.NoSize, MTime: o.entry.MTime}) {
				delete(w.own[folder], name)
			}
		} else if !o.at.After(news.When) {
			w.notes(t.At, own{entry: wire.Entry{Kind: wire.File, Size: t.Now.Size, MTime: t.Now.MTime, Mode: t.Now.Mode}, at: news.When})
		}
		w.pairs.hasTime(t)
		if e := w.places[t.At]; e != nil {
			if t.Is(e.base) && !e.isShown() && !isOld {
				e.at = new(t.Shown)
			}
			e.base, e.row.Base = t.Base(e.base), t.Base(e.row.Base) // and not only from the table, or it would look as if we had just sent it
		}
		for h := range w.openAt(t.At) {
			if h.at != t.At {
				continue
			}
			isRead := t.Is(h.read)
			h.read = t.Base(h.read)
			switch {
			case isRead || h.edit != nil || h.isGone || t.File == "" || !h.isSince().Before(news.When):
			case h.node.File != t.File: // somebody else had put another one in its place before
				h.isGone, h.hasMoved, h.left = true, false, news.When
			case !isOld:
				h.hasMoved = true // the next stream has to ask for the new time, see looksElsewhere
				h.node.MTime, h.timed = new(t.Shown), t.Now.MTime
			}
		}
	}
}

// hasTime is for a file that has got another time from a program: whoever has seen it before has seen it. Also if it is away at the moment, see takes.
func (p *pairs) hasTime(t changes.Timed) {
	for _, spot := range p.known[t.At] {
		is := spot.Value.(*pair)
		if now := t.Base(&is.base); now != &is.base {
			is.base, is.seen = *now, entryOf(*now)
		}
	}
	for spot := p.recent.Front(); spot != nil; spot = spot.Next() {
		if is := spot.Value.(*pair).missed; is != nil && t.Version != 0 && t.Is(&is.base) {
			is.base = *t.Base(&is.base)
		}
	}
}
