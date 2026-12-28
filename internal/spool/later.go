package spool

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
)

// A program waits for a copy in its first write, and the kernel holds the file meanwhile. Whoever deletes the file then holds the whole
// folder, and no signal ends any of them. So of a large file Copy only says how it looks, and its content comes behind the program. Whoever
// needs a part before that gets it first. Only a Sync waits for all of it.

const (
	// atOnce is how much is copied while the program waits, and onePiece how much at one go when it does not.
	atOnce   = 8 << 20
	onePiece = 1 << 20
	// lateMark is behind the number of a file in the name of an empty one, as long as something of its content is missing. After the end of
	// the engine nobody else would know that. No Sync says yes before the mark has gone for good, so the next start deletes both.
	lateMark = ".late"
)

// ErrCut ends a copy whose source was made shorter before all of it was copied. The source is as whole as before, and can be copied again.
var ErrCut = errors.New("the copy was given up")

// span is a part of a file, from its first byte to the one behind it.
type span struct{ from, to int64 }

// late is a copy that is on its way.
type late struct {
	from, to *handle // both stay open until the end
	// turn has one place, for whoever copies the next piece.
	turn    chan struct{}
	missing []span // in their order; the lock whole of the copy guards it, and isOver
	isOver  bool   // nothing more comes
}

// follows gives a new file the size and the time of another one, into which the caller has entered. The content comes later. The new file
// closes the other one then.
func (h *handle) follows(from *handle) error {
	defer h.whole.Unlock() // see folder.make
	size, at := from.Size(), from.Time()
	l := &late{from: from, turn: make(chan struct{}, 1)}
	if !from.misses(0, size) && h.file.Clone(from.file) == nil {
		h.spool.shares(h.content, from.content, size)
	} else {
		if err := h.spool.takes(h.content, 0, size); err != nil {
			return err
		}
		if err := h.file.Truncate(size); err != nil {
			return orFull(err, size)
		}
		l.missing = []span{{0, size}}
	}
	err := h.file.SetTime(at)
	if err == nil {
		h.size, h.at, err = h.file.Stat()
	}
	if err != nil {
		return err
	}
	h.spool.mu.Lock()
	h.spool.owed += length(l.missing)
	h.open++
	l.to = &handle{content: h.content, file: h.file}
	from.copies = append(from.copies, l)
	h.spool.mu.Unlock()
	h.late, h.isAll = l, make(chan struct{})
	go l.copies()
	return nil
}

// mark makes the mark for a file, and unmark takes it away.
func (s *folder) mark(n int64) error {
	f, err := s.disk.Open(s.path(n)+lateMark, true)
	if err != nil {
		return orFull(err, 1)
	}
	return f.Close()
}

func (s *folder) unmark(n int64) error {
	if err := s.disk.Remove(s.path(n) + lateMark); !isMissing(err) {
		return err
	}
	return nil
}

// copies gets all that is missing, unless nobody needs it any more.
func (l *late) copies() {
	s := l.to.spool
	for off := int64(0); off < math.MaxInt64; {
		s.mu.Lock()
		isUnneeded := l.to.isGone && l.to.open == 1
		s.mu.Unlock()
		if isUnneeded {
			_ = s.breaks(ErrMissing, l.to.content)
		}
		next, isAny := l.to.nextMissing(off, math.MaxInt64)
		if !isAny || l.needs(next.from, next.to) != nil {
			break
		}
		off = next.to
	}
	// What the disk has lost of the other one has to show here, and not to look like a whole copy.
	err := l.from.Sync()
	if err != nil {
		err = s.breaks(fmt.Errorf("%w: %w", ErrMissing, err), l.to.content)
	}
	l.to.whole.Lock()
	isAll := err == nil && len(l.missing) == 0
	if isAll {
		if err = l.to.file.SetTime(l.to.at); err == nil { // each piece has given it another one
			_, l.to.at, err = l.to.file.Stat()
		}
	}
	if err != nil {
		_ = s.breaks(orFull(err, 1), l.to.content)
	}
	if l.isOver = true; isAll {
		l.to.late = nil
	}
	s.mu.Lock()
	s.owed -= length(l.missing)
	l.from.copies = slices.DeleteFunc(l.from.copies, func(other *late) bool { return other == l })
	s.mu.Unlock()
	l.to.whole.Unlock()
	if isAll {
		l.lasts()
	}
	_ = l.from.Close()
	_ = l.to.Close()
	close(l.to.isAll)
}

// lasts takes the mark away when all of the file is on the disk, for good: a mark that came back after a failure of the power would take a
// file with it that somebody has saved.
func (l *late) lasts() {
	s, c := l.to.spool, l.to.content
	if l.to.sync() != nil {
		return
	}
	s.naming.Lock() // or a Sync of others could lose that the mark has gone, and nobody would hear of it
	err := s.unmark(c.n)
	s.mu.Lock()
	c.isNamed = false
	s.mu.Unlock()
	s.naming.Unlock()
	if err != nil {
		_ = s.breaks(err, c)
		return
	}
	_ = s.names(c) // or it is broken
}

// needs gets what is missing of a part.
func (l *late) needs(from, to int64) error {
	c := l.to.content
	for {
		if _, isAny := c.nextMissing(from, to); !isAny {
			return nil
		}
		l.turn <- struct{}{}
		next, isAny := c.nextMissing(from, to)
		err := error(nil)
		if isAny {
			err = l.gets(next)
		}
		<-l.turn
		if err != nil {
			return err
		}
	}
}

// gets copies one piece. The caller has the turn.
func (l *late) gets(is span) error {
	c := l.to.content
	if err := c.spool.brokenOf(c); err != nil {
		return err
	}
	p := make([]byte, is.to-is.from)
	n, err := l.from.ReadAt(p, is.from)
	c.whole.Lock()
	defer c.whole.Unlock()
	// A program can have written there meanwhile. Then nothing of that part is needed any more, and the other file can even end before it.
	if len(within(l.missing, is.from+int64(n), is.to)) > 0 {
		if err == nil || err == io.EOF {
			err = ErrCut
		}
		return c.spool.breaks(fmt.Errorf("%w: %w", ErrMissing, err), c)
	}
	for _, part := range within(l.missing, is.from, is.to) {
		if _, err := l.to.file.WriteAt(p[part.from-is.from:part.to-is.from], part.from); err != nil {
			return c.spool.breaks(fmt.Errorf("%w: %w", ErrMissing, orFull(err, part.to-part.from)), c)
		}
	}
	c.has(is.from, is.to)
	return nil
}

func (s *folder) brokenOf(c *content) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return c.broken
}

// nextMissing returns the first piece of which something is missing in a part. That can be more than the part: otherwise a program that reads
// a few bytes here and there would leave thousands of small ones.
func (c *content) nextMissing(from, to int64) (next span, isAny bool) {
	c.whole.RLock()
	defer c.whole.RUnlock()
	if c.late == nil {
		return span{}, false
	}
	all := c.late.missing
	if i := firstAfter(all, from); i < len(all) && all[i].from < to {
		first := max(all[i].from, from)
		begin := first - first%c.spool.piece
		return span{max(all[i].from, begin), min(all[i].to, begin+c.spool.piece)}, true
	}
	return span{}, false
}

func (c *content) misses(from, to int64) bool {
	_, isAny := c.nextMissing(from, to)
	return isAny
}

// has says that nothing of a part is missing any more: it was copied, a program has written it, or the end of the file is before it. The
// caller holds whole.
func (c *content) has(from, to int64) {
	if c.late == nil || c.late.isOver {
		return
	}
	came := length(within(c.late.missing, from, to))
	c.late.missing = without(c.late.missing, from, to)
	c.spool.mu.Lock()
	defer c.spool.mu.Unlock()
	c.spool.owed -= came
}

// lets is called before a part of the file changes, by whoever has entered: its copies get what they need of that part. If that is
// much, because the file becomes shorter, they are broken, and the program does not wait.
func (c *content) lets(from, to int64) {
	c.spool.mu.Lock()
	all := slices.Clone(c.copies)
	c.spool.mu.Unlock()
	for _, l := range all {
		l.to.whole.RLock()
		much := length(within(l.missing, from, to))
		l.to.whole.RUnlock()
		if much > c.spool.atOnce {
			_ = c.spool.breaks(fmt.Errorf("%w: %w", ErrMissing, ErrCut), l.to.content)
		} else {
			_ = l.needs(from, to) // or the copy is broken
		}
	}
}

// firstAfter returns which one of some spans is the first that ends behind a position. A program that writes here and there leaves tens of
// thousands of them, so nobody goes through all.
func firstAfter(all []span, off int64) int {
	i, _ := slices.BinarySearchFunc(all, off, func(is span, off int64) int {
		if is.to <= off {
			return -1
		}
		return 1
	})
	return i
}

// within returns what some spans have of a part.
func within(all []span, from, to int64) (some []span) {
	for _, is := range all[firstAfter(all, from):] {
		if is.from, is.to = max(is.from, from), min(is.to, to); is.from >= is.to {
			break
		}
		some = append(some, is)
	}
	return some
}

func length(all []span) (sum int64) {
	for _, is := range all {
		sum += is.to - is.from
	}
	return sum
}

// without takes a part out of some spans, and returns what is left. The caller does not use the old ones any more.
func without(all []span, from, to int64) []span {
	i := firstAfter(all, from)
	end := i
	for end < len(all) && all[end].from < to {
		end++
	}
	met := all[i:end]
	return slices.Replace(all, i, end, append(within(met, 0, from), within(met, to, math.MaxInt64)...)...)
}
