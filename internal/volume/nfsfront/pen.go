package nfsfront

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// NFS 3 has no close. So when is a file whole that a program has written? The client sends all of it when the program closes the file. But it does the same for
// fsync, and by itself after five seconds, and it sends nothing if the program has opened the file and is still thinking, as in "make > log" (tried). So the
// front asks the system who has the file open for writing (see programs). Nobody: it is whole. A time without a write would be no answer. A download that stands
// still would be half a file, and that would take the place of a good one.

const (
	// firstLook is how long after its first write somebody looks who writes a file, and then after each pause of a program that is known.
	firstLook = 50 * time.Millisecond
	// quietFor is how long nothing may have been written before a look that finds nobody counts. While a program opens a file and empties it, the system does
	// not show it as open yet, and a mapping that ends sends the rest after the close.
	quietFor = 300 * time.Millisecond
	// emptyFor is the same for a file that somebody has emptied, and into which nobody has written since. Mostly the rest is on its way: the client sends it when
	// the program closes the file, and for the system nobody has it open any more by then. Until it comes, an empty file would take the place of a good one.
	emptyFor = 10 * time.Second
	// missedFor is how long the client may have sent nothing of a file of which it has given up a write, before that is over. After missedMost, quietFor is enough:
	// otherwise it never ends for a file into which somebody writes every second, such as a log, and each time that is an error.
	missedFor, missedMost = 2 * time.Second, 5 * time.Second
	// writesOn is the pause between two looks at a program that has a file open.
	writesOn = 500 * time.Millisecond
	// tendsEvery is the longest pause of whoever looks after the open files, so that it notices when this process has stood still, see awake.
	tendsEvery = 100 * time.Millisecond
	// looksPause is the pause between two looks at all programs, at least, and looksShare how much longer than one of them it is, but not longer than looksMost: a look
	// that takes seconds only waits for another server, and when that answers again, the next one knows everybody.
	looksPause, looksShare, looksMost = 250 * time.Millisecond, 10, 5 * time.Second
	// looksLimit is how long such a look may take, and unsureFor how long nobody may have written if it has not found out about everybody: a program can have a
	// file open at another server that does not answer, and whoever asks about it waits as well.
	looksLimit, unsureFor = 3 * time.Second, time.Minute
	// hiddenFor is how long before the first call for a file a program can have been started that has it open and that nobody can look into, see hidden.
	hiddenFor = 10 * time.Second
	// sureIn is how long a program waits before it empties a file that somebody has just written, if nobody can say who has that open.
	sureIn = 10 * time.Second
	// endsFor is how long somebody waits to hear how a program has ended that is not there any more.
	endsFor = 5 * time.Second
	// opensFor is how long a file stays open for a program that was told to ask again.
	opensFor = time.Minute
	// queueFor is how long a write waits while the queue is at work with its file, and movesFor while the file is not where it was: another program can be giving it
	// a new name just now, and the client sends what it has at any time. On Linux the one that writes has opened the file before that.
	queueFor, movesFor = 5 * time.Second, 5 * time.Second
	// safeIn is how long a write waits for the disk of this computer, see saves.
	safeIn = 10 * time.Second
	// mostFinish is how many files become whole at the same time.
	mostFinish = 16
	// mostSeen is how many of the programs are known that write in this volume. The system tells of the end of each.
	mostSeen = 1000
)

// writer is a program that has a file open for writing. fd is isMapped if it has closed the file, and still has it mapped into its memory: the client gets what
// it writes there when it ends that, or later.
type writer struct {
	pid, fd int
}

const isMapped = -1

// programs is what the front has to know about the programs of this user. The system tells it. Tests have their own.
type programs interface {
	// writers returns who has files open for writing, by the numbers of the files, see fileID. isUnsure says that nobody could look into every program in time.
	writers(numbers map[uint64]bool, limit time.Duration) (by map[uint64][]writer, isUnsure bool)
	// writes reports whether a program still has the same file open. It is much faster than a look at all.
	writes(w writer, number uint64) bool
	// maps reports whether a program can write to a file through its memory. That is not worth a look at every program, so a quick one that nobody has seen
	// with the file open is not found.
	maps(pid int, number uint64) bool
	// hidden is when the last program was started into which nobody can look, although it can have a file open here, or zero: "sudo tar cf - / >backup" is one of
	// root, and has got the file from a shell of this user.
	hidden() time.Time
	// isThere is false for a program that has ended, or is just ending.
	isThere(pid int) bool
	// isEnding reports whether such a program has not ended yet: it closes its files, and the client sends what is left of them. Only after that it is told how it ends.
	isEnding(pid int) bool
	// meets makes sure that hears tells of every program that runs at this moment, and isMet reports whether it still has to tell of one.
	meets()
	isMet(pid int) bool
	// hears tells how programs end that somebody has met, soon after their files are closed.
	hears(told func(pid int, isKilled bool)) (forget func())
}

// pen is the open file through which goes all that programs of this Mac write to one file. The lock of the handler guards what comes after turn.
type pen struct {
	h    *handler
	t    *thing
	file volume.File
	// turn has room for one. The attributes before and after a write belong together, or the client takes its own write for that of somebody else.
	turn chan struct{}

	isWritten bool
	count     int       // of the calls that have changed it
	running   int       // of those that run
	begun     time.Time // when it was made
	last      time.Time // when one of them has ended
	told      time.Time // when the client has last heard that something is written
	looked    time.Time // when a look at all programs has begun that says who writers are
	keep      time.Time // until then it stays, whoever has the file open, unless the call for which it was opened comes
	next      time.Time // when somebody looks after it
	writers   []writer  // at the last look
	leaving   time.Time // since when one of them is not there any more, and nobody knows how it has ended
	end       int64     // of what was written
	isEmptied bool      // and nothing was written since
	isAdded   bool      // all was written at the end of what was there, so without the rest it is still what it was, and more
	leftAt    int       // count, when nobody waited any more for the call that has changed it last, or -1
	isNew     bool      // a program has made the file, so there is none before it
	doubted   time.Time // when one of them was killed or has ended in a way that nobody knows, or zero
	isGoingOn bool      // since then, somebody was seen who has it open
	failed    error
	isMissed  bool      // the client has given up a write that the core does not know as failed, see misses
	isShort   bool      // a write was refused, whoever knows it, so this version is never whole
	known     nfs3.Attr // what the guard says of the file if the engine crashes
	isOver    bool
	done      chan struct{} // closed when its version is written down as whole, or as half
	safe      int           // so many of the calls are on the disk
	syncing   chan struct{} // closed when the sync ends that is running, or nil
}

// newPen puts an open file under a thing. If there is one already, the other one is closed. The caller holds the lock.
func (h *handler) newPen(t *thing, file volume.File, isWritten bool) *pen {
	if t.pen != nil {
		go file.Close()
		return t.pen
	}
	now := time.Now()
	p := &pen{h: h, t: t, file: file, turn: make(chan struct{}, 1), done: make(chan struct{}), isWritten: isWritten, begun: now, last: now, next: now.Add(firstLook), leftAt: -1}
	if h.hasLeft { // meanwhile, and nobody is there any more who would end it
		p.isOver, p.leftAt = true, 0
		go p.closes()
		return p
	}
	is := file.Node()
	p.end, p.isAdded = is.Size, !isWritten && is.Size > 0
	t.pen, t.lastPen, t.isUnreadable = p, p, false
	h.pens[p] = true
	if is := h.missed[t.id]; is != nil {
		p.failed, p.isMissed, p.isShort = is.err, true, true
	}
	if isWritten { // a program has made it or emptied it, and what comes with a write can be the last thing of one that is ending
		h.begun = now
	}
	h.pins(t)
	h.pokes()
	if h.watcher != nil {
		p.known = *h.attr(t)
		p.known.Size = uint64(max(is.Size, 0))
		h.watcher.opens(t.id, p.known)
	}
	return p
}

// hasNoPen notes that nobody writes a file any more. The caller holds the lock.
func (h *handler) hasNoPen(t *thing) {
	t.pen = nil
	h.unpins(t)
	if h.watcher != nil {
		h.watcher.closes(t.id)
	}
}

// pen returns the open file for a thing, and opens it for a program that writes. The whole content is fetched for that, as on Linux. That can take longer than
// a call may, and goes on when the client was told to ask again.
func (h *handler) pen(ctx context.Context, t *thing, how volume.Access) (*pen, error) {
	h.mu.Lock()
	p, last := t.pen, t.lastPen
	if how.Size != nil && *how.Size == 0 { // whoever empties the file has nothing to do with what was lost
		h.pardons(t.id)
		if p != nil && p.failed != nil {
			h.drops(p)
			p = nil
		}
	}
	isGone := t.isGone
	h.mu.Unlock()
	if p != nil {
		return p, nil
	}
	if isGone {
		return nil, nfs3.ErrStale
	}
	if last != nil { // or the core would take this for the same version, which is just becoming whole
		select {
		case <-last.done:
		case <-ctx.Done():
			return nil, nfs3.ErrJukebox
		}
	}
	what := task{what: opening, handle: t.id, name: "to write"}
	if how.Size != nil {
		what.name = fmt.Sprint("to cut ", *how.Size)
	}
	began := time.Now()
	h.programs.meets() // the one that writes waits for the answer
	return patiently(ctx, h, what, func(ctx context.Context) (*pen, error) {
		h.refreshes(t)
		file, err := h.writes.OpenFor(ctx, h.nodeOf(t), how, h.mac)
		for err != nil && ctx.Err() == nil && !h.isTaken() {
			code, took := wire.CodeOf(err), time.Since(began)
			if isElsewhere := code == wire.CodeChanged || code == wire.CodePathNotFound; isElsewhere && took < movesFor {
				time.Sleep(50 * time.Millisecond)
				h.follows(ctx, t)
			} else if code != wire.CodeInUse || took >= queueFor {
				break
			}
			time.Sleep(20 * time.Millisecond)
			h.refreshes(t)
			file, err = h.writes.OpenFor(ctx, h.nodeOf(t), how, h.mac)
		}
		if err != nil {
			return nil, err
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for how.Size != nil && t.pen != nil { // somebody else has opened it meanwhile
			// The core has begun a version with the cut. If its only file was closed now, that would be whole: an empty one in place of the good one.
			p := t.pen
			h.mu.Unlock()
			_, err := p.changes(ctx, func() error { return p.file.Truncate(ctx, *how.Size) })
			h.mu.Lock()
			if err == errOver {
				continue
			}
			p.leftAt, p.keep = p.count, time.Now().Add(askedLast) // see below
			if err != nil {
				go file.Abandon(nil)
			} else {
				go file.Close()
			}
			return p, nil
		}
		p := h.newPen(t, file, how.Size != nil)
		if h.hasLeft {
			return nil, nfs3.ErrIO
		}
		if time.Since(began) > patience { // somebody comes back for it
			p.keep = time.Now().Add(opensFor)
		}
		if how.Size != nil { // it stays until the call goes on. If none does, because the program was ended or has heard an error, this is no version of the file
			p.leftAt, p.keep = p.count, time.Now().Add(askedLast)
		}
		return p, nil
	})
}

// endsBefore makes what was written until now a version of its own, if nobody has the file open any more. It is for a program that is about to empty the file or to
// cut it: that opens the file at the moment, so the system does not show it there yet. A moment before, another one can have been told that all of it is saved,
// and if this one is killed, that must still be there. On Linux the core sees it by the closes.
func (h *handler) endsBefore(ctx context.Context, t *thing) error {
	h.mu.Lock()
	p := t.pen
	h.mu.Unlock()
	if p == nil {
		return nil
	}
	select {
	case p.turn <- struct{}{}:
	case <-ctx.Done():
		return nfs3.ErrJukebox
	}
	defer func() { <-p.turn }()
	began := time.Now()
	for end := began.Add(time.Second); ; time.Sleep(10 * time.Millisecond) {
		h.mu.Lock()
		number, writers := h.numberOf(t.node.File), p.writers
		isDone := p.isOver || !p.isWritten || p.failed != nil
		h.mu.Unlock()
		if isDone {
			return nil
		}
		by, isUnsure := h.programs.writers(map[uint64]bool{number: true}, looksLimit)
		if len(by[number]) > 0 {
			return nil // it can be this one, which has it open and begins anew
		}
		if isUnsure { // a mount of an engine that is dead does not answer for nine seconds, and then it has gone
			if ctx.Err() != nil { // the mount goes, and the client hears an error
				return nfs3.ErrJukebox
			}
			if time.Since(began) < sureIn {
				time.Sleep(looksPause)
				continue
			}
			return nil
		}
		// One that is just ending has perhaps been killed, and the system says that in a moment.
		if !slices.ContainsFunc(writers, func(w writer) bool { return !h.programs.isThere(w.pid) }) || time.Now().After(end) {
			break
		}
	}
	if h.isTaken() { // so nobody knows whether that was all, and it stays in the list as it is
		return nfs3.ErrIO
	}
	h.mu.Lock()
	isOver := p.isOver
	if !isOver {
		h.ends(p)
	}
	h.mu.Unlock()
	if !isOver {
		p.closes()
	}
	return nil
}

// writeCall is the name of a write in a question.
const writeCall = "WRITE"

// missed is a file of which the client has given up a write. It counts until the client has nothing more to send of it and no program has the file open: whoever
// writes then has nothing to do with it.
type missed struct {
	err   error
	began time.Time
	last  time.Time // when a write has last ended
	next  time.Time // when somebody looks whether it is over
}

// comes notes that a write for a file runs.
func (h *handler) comes(handle nfs3.Handle) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.coming[handle]++
}

// isComing reports whether the client is just writing to a file, or was told to ask again. The caller holds the lock.
func (h *handler) isComing(handle nfs3.Handle) bool {
	if h.coming[handle] > 0 {
		return true
	}
	for q, told := range h.told {
		if q.call == writeCall && q.handle == handle && slices.ContainsFunc(told, func(at time.Time) bool { return time.Since(at) < askedLast }) {
			return true
		}
	}
	return false
}

// hasCome is for the end of a write. After an error the client does not send it again: such as that nobody has answered for too long. The file lacks it, or has
// zeros in its place (tried), so this version can never be whole. And what the client still sends of the file may not begin another one: that would be the good
// version with a part of the changes. Perhaps nobody has the content yet that the program wants to change, or this version was put away a moment ago.
func (h *handler) hasCome(handle nfs3.Handle, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.coming[handle]--; h.coming[handle] == 0 {
		delete(h.coming, handle)
	}
	now := time.Now()
	if is := h.missed[handle]; is != nil {
		is.last = now
	}
	if p := h.penOf(handle); p != nil { // it has waited for the disk
		p.last = now
	}
	if err != nil && err != nfs3.ErrJukebox {
		h.misses(handle, err)
	}
}

// misses notes that what the client has sent of a file is not all of it. The caller holds the lock.
func (h *handler) misses(handle nfs3.Handle, err error) {
	if p := h.penOf(handle); p != nil {
		if p.failed == nil {
			p.failed, p.isMissed = err, true
		}
		p.isShort = true
	}
	if h.missed[handle] == nil {
		now := time.Now()
		h.missed[handle] = &missed{err, now, now, now.Add(missedFor)}
		h.pokes()
	}
}

// pardons ends what missed says about a file. The caller holds the lock.
func (h *handler) pardons(handle nfs3.Handle) {
	delete(h.missed, handle)
	if p := h.penOf(handle); p != nil && p.isMissed && !p.isWritten { // its content has come too late for the program, and nobody has changed anything in it
		p.failed, p.isMissed, p.isShort = nil, false, false
	}
}

// numberOfHandle is the number that a file has for programs, or 0 if nobody knows the handle any more. The caller holds the lock.
func (h *handler) numberOfHandle(handle nfs3.Handle) uint64 {
	if t := h.by[handle]; t != nil {
		return h.numberOf(t.node.File)
	}
	return 0
}

// penOf returns the open file behind a handle, or nil. The caller holds the lock.
func (h *handler) penOf(handle nfs3.Handle) *pen {
	if t := h.by[handle]; t != nil {
		return t.pen
	}
	return nil
}

// drops takes a pen away from its thing. The caller holds the lock.
func (h *handler) drops(p *pen) {
	if p.isOver {
		return
	}
	p.isOver = true
	delete(h.pens, p)
	if p.t.pen == p {
		h.hasNoPen(p.t)
	}
	go func() {
		defer close(p.done)
		if p.isShort {
			p.file.Abandon(nil)
			return
		}
		_ = p.file.Close()
	}()
}

// changes lets a call change what is in a file, one after the other. After an error, every later one has the same, until nobody has the file open any more: the
// client sends parts of a file side by side, and one that is missing must not be missed.
func (p *pen) changes(ctx context.Context, do func() error) (change nfs3.Change, err error) {
	h := p.h
	select {
	case p.turn <- struct{}{}:
	case <-ctx.Done():
		return change, nfs3.ErrJukebox
	}
	defer func() { <-p.turn }()
	h.mu.Lock()
	if p.isOver { // it became whole a moment ago, and the next one opens it again
		h.mu.Unlock()
		return change, errOver
	}
	failed := p.failed
	p.running++
	h.mu.Unlock()
	change.Before = h.attrOf(p.t)
	switch {
	case failed != nil:
	case h.isTaken():
		failed = nfs3.ErrIO
	default:
		err = do()
	}
	isLate := err != nil && ctx.Err() != nil
	h.mu.Lock()
	now := time.Now()
	p.running--
	switch p.last = now; {
	case failed != nil:
		err = failed
	case err == nil:
		p.count++
		p.isWritten, p.keep = true, time.Time{} // whoever was to come back is here
		h.outdates(ctx, p.t.id, theTime)
	case errors.Is(err, errors.ErrUnsupported): // nothing has happened, see setsTime
	case !isLate:
		p.failed = err
	}
	soon := now.Add(quietFor)
	if len(p.writers) > 0 { // to see whether they close it, before one of them ends
		soon = now.Add(firstLook)
	}
	if p.next.After(soon) {
		p.next = soon
	}
	h.pokes()
	h.mu.Unlock()
	if isLate {
		err = nfs3.ErrJukebox
	}
	change.After = h.attrOf(p.t)
	return change, err
}

// saves waits until the disk of this computer has all that was written until now. It is false if that takes longer than limit, or than ctx.
//
// Each write waits for it. The client would also be content with a promise, and send COMMIT later. But it forgets the error of a COMMIT, and calls the fsync and
// the close a success (tried on macOS 26.7: nfs_buf_write_finish says that the buffer has nothing to write any more, so it is not sent again either). Only the
// error of a write reaches a program. The writes that come at the same time share one sync.
func (p *pen) saves(ctx context.Context, limit time.Duration) (isSafe bool, err error) {
	h := p.h
	timer := time.NewTimer(limit)
	defer timer.Stop()
	h.mu.Lock()
	defer h.mu.Unlock()
	for wanted := p.count; ; {
		switch {
		case p.failed != nil:
			return false, p.failed
		case p.safe >= wanted:
			return true, nil
		case p.syncing == nil:
			done, count := make(chan struct{}), p.count
			p.syncing = done
			go func() {
				err := p.file.Sync()
				h.mu.Lock()
				defer h.mu.Unlock()
				if p.safe = count; err != nil && p.failed == nil {
					p.failed = err
				}
				p.syncing = nil
				close(done)
			}()
		}
		done := p.syncing
		h.mu.Unlock()
		select {
		case <-done:
		case <-timer.C:
			h.mu.Lock()
			return false, nil
		case <-ctx.Done():
			h.mu.Lock()
			return false, nil
		}
		h.mu.Lock()
	}
}

// pokes wakes whoever looks after the pens. The caller holds the lock.
func (h *handler) pokes() {
	if len(h.pens)+len(h.missed) == 0 {
		return
	}
	if !h.isTending {
		h.isTending = true
		go h.tends()
	}
	select {
	case h.poked <- struct{}{}:
	default:
	}
}

// tends looks after the pens, as long as there are any.
func (h *handler) tends() {
	for wakes := (time.Time{}); ; { // the end of the last pause
		h.mu.Lock()
		if len(h.pens)+len(h.missed) == 0 || h.ctx.Err() != nil {
			h.isTending = false
			h.mu.Unlock()
			return
		}
		// This process has done nothing for a while, because somebody has stopped it or the computer was too busy. What the client has sent meanwhile still waits, and
		// has to come first. On a computer that is always busy, that counts only now and then.
		if now := time.Now(); !wakes.IsZero() && now.Sub(wakes) >= quietFor && now.Sub(h.awake) > 10*quietFor {
			h.awake = now
		}
		wakes = time.Time{}
		var first time.Time
		for p := range h.pens {
			if first.IsZero() || p.next.Before(first) {
				first = p.next
			}
		}
		for _, is := range h.missed {
			if first.IsZero() || is.next.Before(first) {
				first = is.next
			}
		}
		h.mu.Unlock()
		if left := time.Until(first); left > 0 {
			pause := min(left, tendsEvery)
			wakes = time.Now().Add(pause)
			timer := time.NewTimer(pause)
			select {
			case <-timer.C:
			case <-h.poked:
			case <-h.ctx.Done():
			}
			timer.Stop()
			continue
		}
		h.looksAfter(false)
	}
}

// looksAfter finds out who has the files open for which it is time, and makes those whole that nobody has. With isLast that is all of them, whatever the time.
func (h *handler) looksAfter(isLast bool) {
	h.looking.Lock()
	defer h.looking.Unlock()
	type due struct {
		*pen
		writers []writer
		number  uint64
	}
	now := time.Now()
	var known []due
	h.mu.Lock()
	for p := range h.pens {
		if isLast || !p.next.After(now) {
			known = append(known, due{p, p.writers, h.numberOf(p.t.node.File)})
		}
	}
	isWanted := isLast
	for _, is := range h.missed {
		isWanted = isWanted || !is.next.After(now)
	}
	h.mu.Unlock()
	for i := range known {
		p := &known[i]
		var still []writer // and one that is just ending, because it can have been killed
		for _, w := range p.writers {
			switch {
			case h.programs.writes(w, p.number), !h.programs.isThere(w.pid):
				still = append(still, w)
			case h.programs.maps(w.pid, p.number):
				still = append(still, writer{w.pid, isMapped})
			}
		}
		isWritten := slices.ContainsFunc(still, func(w writer) bool { return h.programs.isThere(w.pid) })
		h.mu.Lock()
		p.pen.writers = slices.DeleteFunc(slices.Clone(p.pen.writers), func(w writer) bool { // some can have ended meanwhile
			return !slices.ContainsFunc(still, func(is writer) bool { return is.pid == w.pid })
		})
		p.writers = still
		if isWritten && !isLast {
			p.next = time.Now().Add(writesOn)
		}
		h.mu.Unlock()
		isWanted = isWanted || !isWritten
	}
	if !isWanted {
		return
	}
	if wait := time.Until(h.lookAgain); wait > 0 && !isLast {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, p := range known {
			if !p.next.After(now) {
				p.next = h.lookAgain
			}
		}
		for _, is := range h.missed {
			is.next = later(is.next, h.lookAgain)
		}
		return
	}
	h.mu.Lock()
	pens, numbers := map[*pen]uint64{}, map[uint64]bool{}
	for p := range h.pens {
		number := h.numberOf(p.t.node.File)
		pens[p], numbers[number] = number, true
	}
	for handle := range h.missed {
		numbers[h.numberOfHandle(handle)] = true
	}
	h.mu.Unlock()
	h.programs.meets() // or nobody would hear how one of them ends that this look finds
	h.mu.Lock()
	h.ended = map[int]bool{}
	h.mu.Unlock()
	began := time.Now()
	found, isUnsure := h.programs.writers(numbers, looksLimit)
	isUnknown := func(w writer) bool { return !h.programs.isMet(w.pid) }
	for _, all := range found {
		if slices.ContainsFunc(all, isUnknown) { // it was started only after that, as by a shell. Of one that has ended by now, nobody hears any more
			h.programs.meets()
			break
		}
	}
	for _, p := range known {
		if len(found[p.number]) > 0 {
			continue
		}
		for _, w := range p.writers {
			if mapped := (writer{w.pid, isMapped}); !slices.Contains(found[p.number], mapped) && h.programs.maps(w.pid, p.number) {
				found[p.number] = append(found[p.number], mapped)
			}
		}
	}
	h.lookAgain = time.Now().Add(min(max(looksPause, looksShare*time.Since(began)), looksMost))

	hidden := h.programs.hidden()
	h.mu.Lock()
	isThere := h.isThere
	seen := slices.Collect(maps.Keys(h.seen))
	h.mu.Unlock()
	// Those that write here and have ended, or are just ending. The system can tell late how, if the computer has just stood still.
	ending := slices.DeleteFunc(seen, h.programs.isThere)
	// If the system has taken the mount away by force, nobody has a file open there any more, and what the client had not sent is lost. See abandons.
	isGone := isThere != nil && !isThere()
	var done []*pen
	isLost := false // the news of the end of one that has written here
	h.mu.Lock()
	isOneEnding := slices.ContainsFunc(ending, func(pid int) bool { return h.seen[pid] }) // and it has not told that meanwhile
	came := now
	now = time.Now()
	for p, number := range pens {
		if p.isOver {
			continue
		}
		was := p.writers
		// Nobody has seen who has written this last. If it was that one, this look says nothing, see hasEnded.
		isPerhaps := isOneEnding && len(was) == 0 && len(found[number]) == 0 && p.looked.Before(p.last)
		p.writers = nil
		for _, w := range found[number] {
			isKilled, hasEnded := h.ended[w.pid]
			switch {
			case isKilled:
				h.doubts(p)
			case !hasEnded && (!isUnknown(w) || h.programs.isThere(w.pid)): // or it was told already that it has ended well, or nobody will ever tell it
				p.writers = append(p.writers, w)
			}
			if len(h.seen) > mostSeen {
				clear(h.seen)
			}
			if h.programs.isMet(w.pid) { // of another one nobody would hear, and everybody would wait for that
				h.seen[w.pid] = true
			}
		}
		if !isPerhaps {
			p.looked = began
		}
		p.isGoingOn = p.isGoingOn || len(p.writers) > 0 && began.After(p.doubted)
		// One that is not there any more has closed the file, or it is just ending, and the system says in a moment how.
		hasGone := func(w writer) bool { return !slices.Contains(p.writers, w) && !h.programs.isThere(w.pid) }
		isEnding := isPerhaps || slices.ContainsFunc(was, hasGone)
		isClosing := isPerhaps && slices.ContainsFunc(ending, h.programs.isEnding) || slices.ContainsFunc(was, func(w writer) bool { return hasGone(w) && h.programs.isEnding(w.pid) })
		switch {
		case !isEnding:
			p.leaving = time.Time{}
		case p.leaving.IsZero(), isClosing: // that can take long, if the disk or this computer has much to do
			p.leaving = now
		}
		if isEnding && (isLast || now.Sub(p.leaving) >= endsFor) { // so nobody has heard that it has ended well
			h.doubts(p)
			isEnding, isLost = false, true
		}
		switch quiet := came.Sub(p.last); {
		case isGone:
			p.next = now.Add(time.Second)
		case isEnding:
			p.writers = was
			p.next = now.Add(firstLook)
		case len(p.writers) > 0:
			p.next = now.Add(writesOn)
		case p.running > 0 || quiet < quietFor || h.isComing(p.t.id), came.Sub(h.awake) < quietFor: // if the mount goes now, it is half a file, see abandons
			p.next = later(later(p.last, h.awake).Add(quietFor), h.lookAgain)
		case p.isEmptied && quiet < emptyFor:
			p.next = later(p.last.Add(emptyFor), h.lookAgain)
		case (isUnsure || hidden.After(p.begun.Add(-hiddenFor))) && quiet < unsureFor, p.keep.After(now) && !isLast:
			p.next = now.Add(time.Second)
		default:
			done = append(done, p)
			h.ends(p)
		}
	}
	h.ended = nil
	if isLost {
		for _, pid := range ending { // they have nothing to do with what others write after this
			delete(h.seen, pid)
		}
	}
	for handle, is := range h.missed {
		rests := missedFor
		if came.Sub(is.began) >= missedMost {
			rests = quietFor
		}
		switch quiet := came.Sub(is.last); {
		case h.isComing(handle), quiet < rests, came.Sub(h.awake) < quietFor:
			is.next = later(later(is.last, h.awake).Add(rests), h.lookAgain)
		case len(found[h.numberOfHandle(handle)]) > 0, isUnsure && quiet < unsureFor:
			is.next = later(now.Add(writesOn), h.lookAgain)
		default:
			h.pardons(handle)
		}
	}
	h.mu.Unlock()
	h.saysWriters()
	for _, p := range done {
		p.finish()
	}
}

// isWatched implements writing.
func (h *handler) isWatched(by watcher) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watcher = by
}

// isTaken reports whether the guard answers in place of this engine, because that has stood still. The programs have heard an error by then for all that they had asked
// for, so nothing of it may happen any more: whoever has heard that his file could not be emptied goes by that the one from before is still there. So this is asked
// right before each change, and before a file counts as whole.
func (h *handler) isTaken() bool {
	h.mu.Lock()
	by := h.watcher
	h.mu.Unlock()
	return by != nil && by.isTaken()
}

// isMounted implements writing.
func (h *handler) isMounted(isThere func() bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.isThere = isThere
}

// saysWriters tells who has files open, if that has changed. The caller holds looking.
func (h *handler) saysWriters() {
	h.mu.Lock()
	all := map[nfs3.Handle][]writer{}
	for p := range h.pens {
		if len(p.writers) > 0 {
			all[p.t.id] = slices.SortedFunc(slices.Values(p.writers), func(a, b writer) int { return cmp.Or(a.pid-b.pid, a.fd-b.fd) })
		}
	}
	watcher := h.watcher
	h.mu.Unlock()
	if watcher != nil && !maps.EqualFunc(all, h.said, slices.Equal) {
		h.said = all
		watcher.writes(all)
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// hasEnded hears how a program has ended. If it was killed while it wrote, its version is half of what it wanted to write. The system closes its files before it
// tells of that.
//
// Many programs are so quick that nobody has seen them with a file. If one that writes in this volume was killed, and nobody has looked since the last write to a
// file, it was perhaps that one. A file that was made just now has no version before it, and for that it does not count if somebody has begun with another one
// since: "cp -r" has just begun with the next file. All other programs do not count, because macOS itself ends its helpers with a signal all the time (tried), and
// then whole files would wait for somebody to say that they are.
func (h *handler) hasEnded(pid int, isKilled bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	isKnown := h.seen[pid]
	delete(h.seen, pid)
	if h.ended != nil {
		h.ended[pid] = isKilled
	}
	for p := range h.pens {
		isWriter := slices.ContainsFunc(p.writers, func(w writer) bool { return w.pid == pid })
		if isKilled && (isWriter || isKnown && len(p.writers) == 0 && p.looked.Before(p.last) && !(p.isNew && p.told.Before(h.begun))) {
			h.doubts(p)
		}
		if isWriter {
			p.writers = slices.DeleteFunc(slices.Clone(p.writers), func(w writer) bool { return w.pid == pid })
			p.next = now
			h.pokes()
		}
	}
}

// doubts notes that a file is perhaps half of what a program wanted to write. What comes after that does not make it whole, unless somebody else goes on with it: the
// system can also bring the rest of what the first one has written. The caller holds the lock.
func (h *handler) doubts(p *pen) {
	p.leftAt, p.doubted, p.isGoingOn = p.count, time.Now(), false
}

// ends takes a pen away whose file nobody has open. The caller holds the lock.
func (h *handler) ends(p *pen) {
	p.isOver = true
	delete(h.pens, p)
	if p.t.pen == p {
		h.hasNoPen(p.t)
	}
}

// finish says that a version is whole, or that it is half of what a program wanted to write. Nobody waits for that. If somebody opens the file meanwhile, that
// is the next version.
func (p *pen) finish() {
	h := p.h
	h.finishing.Add(1)
	go func() {
		defer h.finishing.Done()
		h.finishers <- struct{}{}
		defer func() { <-h.finishers }()
		p.closes()
	}()
}

// closes is finish for whoever waits for it.
func (p *pen) closes() {
	defer close(p.done)
	h := p.h
	h.mu.Lock()
	isLeft := p.leftAt == p.count || !p.doubted.IsZero() && !p.isGoingOn
	isHalf := p.isShort || isLeft && p.isWritten && !p.isAdded
	h.mu.Unlock()
	if isHalf {
		p.file.Abandon(nil)
		return
	}
	if err := p.file.Flush(); err != nil { // the version is in the list then, with the reason
		h.mu.Lock()
		p.t.lost = err
		h.mu.Unlock()
	}
	_ = p.file.Close()
}

// halts implements writing. It lasts until goesOn.
func (h *handler) halts() bool {
	if h.writes == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.halted == nil {
		h.halted = make(chan struct{})
	}
	return true
}

// refuses implements writing.
func (h *handler) refuses() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refuse()
}

func (h *handler) isRefusing() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refusing.Err() != nil
}

// goesOn implements writing.
func (h *handler) goesOn() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.halted != nil {
		close(h.halted)
		h.halted = nil
	}
	if h.refusing.Err() != nil {
		h.refusing, h.refuse = context.WithCancel(h.ctx)
	}
}

// waits is for a call with which a program begins something new.
func (h *handler) waits(ctx context.Context) error {
	h.mu.Lock()
	halted := h.halted
	h.mu.Unlock()
	if halted == nil {
		return nil
	}
	select {
	case <-halted:
		return nil
	case <-ctx.Done():
		return nfs3.ErrJukebox
	}
}

// settles is for right before an unmount with force. Whatever nobody has open is whole, and afterwards nobody can say it any more.
func (h *handler) settles() {
	if h.writes == nil {
		return
	}
	for end := time.Now().Add(quietFor); h.isWritten() && time.Now().Before(end); { // what comes with a close
		time.Sleep(firstLook)
	}
	h.looksAfter(true)
}

// closes implements writing. Somebody else can see that the mount has gone before the one who has unmounted it hears that it worked. So this comes first.
func (h *handler) closes(is bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.isClosed = is
}

// isWritten implements writing.
func (h *handler) isWritten() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for p := range h.pens {
		if p.running > 0 || time.Since(p.last) < quietFor {
			return true
		}
	}
	return false
}

// abandons ends all pens when the mount has gone. If a program had the file open, nobody knows whether it was done.
func (h *handler) abandons() {
	h.mu.Lock()
	all, isClosed := h.pens, h.isClosed
	h.pens, h.hasLeft = map[*pen]bool{}, true
	for p := range all {
		p.isOver, p.t.pen = true, nil
		if !isClosed && p.isWritten {
			p.leftAt, p.isAdded = p.count, false
		}
	}
	h.mu.Unlock()
	if h.deafens != nil {
		h.deafens()
	}
	for p := range all {
		p.finish()
	}
	h.finishing.Wait()
}
