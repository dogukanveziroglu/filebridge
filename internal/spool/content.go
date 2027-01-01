package spool

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// content is a file of the spool. All who have opened it share this.
type content struct {
	spool *folder
	n     int64
	isAll chan struct{} // of a copy: closed when nothing of it is missing any more, or when that can never be
	// canHaveMark says that it is a large copy, see later.go.
	canHaveMark bool

	// changing has one place, for whoever changes the content. Copy takes it too, so that it gets one moment. That can take long, but
	// readers do not wait for it.
	changing chan struct{}
	// syncing lets one Sync in after the other, because the system tells only one of them that something is lost.
	syncing sync.Mutex
	// whole is held for each single read and write, so that none sees half of another one. It guards size and at.
	whole sync.RWMutex
	size  int64
	at    time.Time // as the disk has it, which can be less exact than what somebody has set
	late  *late     // as long as some of the content is missing

	// The spool's mu guards the rest.
	file   diskFile // nil if nobody needs it
	open   int      // by how many
	isGone bool     // it has no name any more
	// isWritten says that something was written since the last Sync. The file stays open until then, also if nobody uses it: the system
	// tells what it has lost only to those who have the file open.
	isWritten bool
	isNamed   bool  // its name is on the disk
	isOld     bool  // an engine before has written it, and perhaps not all of its content is on the disk
	isFound   bool  // an engine before has made it, and only the disk knows with which other files it shares its room
	broken    error // what has gone wrong for good
	// room is what the file counts for in the spool, and shared what it does not count for, because it has these bytes together with
	// another file, like. The two are its size.
	room, shared int64
	like         *content
	likes        int     // how many others are like this one
	copies       []*late // that need this one
	empty        []span  // where nobody has written anything yet, because the file was only made longer, in their order
}

// handle is a content that somebody has opened.
type handle struct {
	*content
	file     diskFile // that of the content, which that forgets after the last Close
	isClosed atomic.Bool
}

// enter waits until nobody else changes the content.
func (c *content) enter(ctx context.Context) (leave func(), err error) {
	select {
	case c.changing <- struct{}{}:
		return func() { <-c.changing }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ReadAt implements File.
func (h *handle) ReadAt(p []byte, off int64) (int, error) {
	if h.isClosed.Load() {
		return 0, fs.ErrClosed
	}
	h.whole.RLock()
	defer h.whole.RUnlock()
	for l := h.late; l != nil && len(within(l.missing, off, off+int64(len(p)))) > 0; {
		h.whole.RUnlock()
		err := l.needs(off, off+int64(len(p)))
		h.whole.RLock()
		if err != nil {
			return 0, err
		}
	}
	return h.file.ReadAt(p, off)
}

// WriteAt implements File.
func (h *handle) WriteAt(p []byte, off int64) (int, error) {
	leave, _ := h.enter(context.Background())
	defer leave()
	if err := h.write(p, off); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Append implements File.
func (h *handle) Append(p []byte) (off int64, err error) {
	leave, _ := h.enter(context.Background())
	defer leave()
	off = h.Size()
	return off, h.write(p, off)
}

func (h *handle) write(p []byte, off int64) error {
	length := int64(len(p))
	switch {
	case off < 0:
		return syscall.EINVAL
	case length == 0:
		return nil
	case off > math.MaxInt64-length:
		return &FullError{Missing: math.MaxInt64}
	}
	size := h.Size()
	h.lets(off, off+length)
	return h.change(max(min(size, off+length)-off, 0), max(size, off+length), func() error {
		_, err := h.file.WriteAt(p, off)
		if err == nil {
			h.has(off, off+length)
			h.fills(off, off+length)
		}
		return err
	})
}

// Truncate implements File.
func (h *handle) Truncate(size int64) error {
	if size < 0 {
		return syscall.EINVAL
	}
	leave, _ := h.enter(context.Background())
	defer leave()
	h.lets(size, math.MaxInt64)
	return h.change(0, size, func() error {
		err := h.file.Truncate(size)
		if err == nil {
			h.has(size, math.MaxInt64)
			h.fills(size, math.MaxInt64)
		}
		return err
	})
}

// SetTime implements File.
func (h *handle) SetTime(at time.Time) (err error) {
	leave, _ := h.enter(context.Background())
	defer leave()
	var refused error // only this call has failed then, and the content is as whole as before
	err = h.change(0, h.Size(), func() error {
		refused = h.file.SetTime(at)
		return nil
	})
	return cmp.Or(err, refused)
}

// change calls do, which writes over a number of bytes and leaves the file with a size. The caller has entered. After ErrFull the file is
// as long as before, so that whoever has made room can do the same once more. After every other error it is broken: no Sync succeeds.
func (h *handle) change(over, size int64, do func() error) error {
	if h.isClosed.Load() {
		return fs.ErrClosed
	}
	isCut, was := size < h.Size(), rooms{}
	if isCut {
		was = h.spool.roomsOf(h.content)
	}
	if err := h.spool.takes(h.content, over, size); err != nil {
		return err
	}
	h.whole.Lock()
	defer h.whole.Unlock()
	err := h.spool.refused(do(), max(size-h.size, over))
	broken := err
	if errors.Is(err, ErrFull) && (size <= h.size || h.file.Truncate(h.size) == nil) {
		broken = nil
	}
	is, at, statErr := h.file.Stat()
	if statErr == nil {
		if h.size = is; err == nil || h.late == nil { // what is copied behind the program changes the time on the disk too
			h.at = at
		}
	} else if broken == nil {
		err, broken = statErr, statErr
	}
	h.spool.took(h.content, h.size, broken)
	if isCut && err == nil {
		h.spool.cuts(h.content, was)
	}
	return err
}

// fill gives a new file the content of another one, into which the caller has entered.
func (h *handle) fill(ctx context.Context, from *handle) error {
	defer h.whole.Unlock() // see folder.make
	size, at := from.Size(), from.Time()
	if h.file.Clone(from.file) == nil {
		h.spool.shares(h.content, from.content, size)
	} else if err := h.takesFrom(ctx, from.file, size); err != nil {
		return err
	}
	return h.ages(at)
}

// brings is fill for a file of another spool. Each of the two counts for all that it has, also if their disk needs the room only once: the other spool
// does not tell when its file goes, and from then on the room is that of this one.
func (h *handle) brings(ctx context.Context, from File) error {
	defer h.whole.Unlock() // see folder.make
	size, at := from.Size(), from.Time()
	isCloned := false
	if other, isReal := from.(*handle); isReal {
		leave, err := other.enter(ctx)
		if err != nil {
			return err
		}
		defer leave()
		if isCloned = h.file.Clone(other.file) == nil; isCloned {
			if err := h.spool.takes(h.content, 0, size); err != nil {
				return err
			}
			h.spool.mu.Lock()
			h.isFound = true // only the disk knows how much of it is for this file alone
			h.spool.mu.Unlock()
		}
	}
	if !isCloned {
		if err := h.takesFrom(ctx, from, size); err != nil {
			return err
		}
	}
	return h.ages(at)
}

// takesFrom writes the first bytes of a file into a new one.
func (h *handle) takesFrom(ctx context.Context, from io.ReaderAt, size int64) error {
	if err := h.spool.takes(h.content, 0, size); err != nil {
		return err
	}
	piece := make([]byte, min(size, 1<<20))
	for done := int64(0); done < size; done += int64(len(piece)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		piece = piece[:min(size-done, int64(len(piece)))]
		if n, err := from.ReadAt(piece, done); n < len(piece) {
			return cmp.Or(err, io.ErrUnexpectedEOF)
		}
		if _, err := h.file.WriteAt(piece, done); err != nil {
			return h.spool.refused(err, size)
		}
	}
	return nil
}

// ages gives a new file its time.
func (h *handle) ages(at time.Time) error {
	err := h.file.SetTime(at)
	if err == nil {
		h.size, h.at, err = h.file.Stat()
	}
	return err
}

// Size implements File.
func (h *handle) Size() int64 {
	h.whole.RLock()
	defer h.whole.RUnlock()
	return h.size
}

// Time implements File.
func (h *handle) Time() time.Time {
	h.whole.RLock()
	defer h.whole.RUnlock()
	return h.at
}

// Sync implements File.
func (h *handle) Sync() error {
	if h.isAll != nil {
		<-h.isAll
	}
	return h.sync()
}

// sync is Sync for what is there.
func (h *handle) sync() error {
	h.syncing.Lock()
	defer h.syncing.Unlock()
	if h.isClosed.Load() {
		return fs.ErrClosed
	}
	if isDone, err := h.spool.begins(h.content); isDone {
		return err
	}
	err := h.file.Sync()
	if err == nil {
		h.whole.Lock()
		_, h.at, err = h.file.Stat() // the server of a network disk can give it another one at this moment
		h.whole.Unlock()
	}
	if err != nil {
		return h.spool.breaks(orFull(err, h.Size()), h.content)
	}
	return h.spool.names(h.content)
}

// Close implements File.
func (h *handle) Close() error {
	if h.isClosed.Swap(true) {
		return nil
	}
	h.spool.mu.Lock()
	h.open--
	unused := h.unused()
	h.spool.mu.Unlock()
	if unused == nil {
		return nil
	}
	return unused.Close()
}

// unused returns the file if nobody needs it any more, so that the caller closes it. The caller holds the spool's mu.
func (c *content) unused() (f diskFile) {
	if c.open > 0 || c.isWritten && !c.isGone && c.broken == nil {
		return nil
	}
	if c.isGone {
		c.spool.lends(c, math.MaxInt64)
		c.spool.used -= c.room
		c.spool.owed -= length(c.empty)
		c.spool.frees(c.rooms(), rooms{})
		c.room, c.empty = 0, nil
		c.leaves()
	}
	f, c.file = c.file, nil
	return f
}

// rooms is what a file takes.
type rooms struct {
	counted int64 // in the spool, as content.room
	empty   int64 // of that, what nobody has written yet
	onDisk  int64 // or -1, if nobody knows how much of it is only for this file
}

// rooms needs the file to be open. The caller holds the spool's mu.
func (c *content) rooms() rooms {
	r := rooms{c.room, length(c.empty), -1}
	if c.file == nil {
		return r
	}
	onDisk, err := c.file.Room()
	if c.isFound {
		onDisk, err = c.file.Own()
	}
	if err == nil {
		r.onDisk = onDisk
	}
	return r
}

func (s *folder) roomsOf(c *content) rooms {
	s.mu.Lock()
	defer s.mu.Unlock()
	return c.rooms()
}

// cuts is for a file that has become shorter, and says what it had before.
func (s *folder) cuts(c *content, was rooms) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frees(was, c.rooms())
}

// mostEmpty is how many parts without content are remembered of a file. With more of them, as in the image of a disk, each write would need
// long, so they are joined.
const mostEmpty = 1000

// fills is for a write to a part, or for a new size, which begins one that has no end. What has no content then will still need its room, but
// the disk does not know that: such as a file that is being fetched. The caller holds whole, and the size is the one before.
func (c *content) fills(from, to int64) {
	c.spool.mu.Lock()
	defer c.spool.mu.Unlock()
	was := length(c.empty)
	if was > 0 {
		c.empty = without(c.empty, from, to)
	}
	if from > c.size {
		c.empty = append(c.empty, span{c.size, from})
	}
	if len(c.empty) > mostEmpty {
		c.empty = joined(c.empty)
	}
	c.spool.owed += length(c.empty) - was
}

// joined makes one part out of each two. What was written between them counts as if it was still missing, so there is rather too little room than too
// much: the disk would give what is missing to somebody else.
func joined(parts []span) (fewer []span) {
	for i := 0; i < len(parts); i += 2 {
		fewer = append(fewer, span{parts[i].from, parts[min(i+1, len(parts)-1)].to})
	}
	return fewer
}

// takes counts the room for a change before that comes.
func (s *folder) takes(c *content, over, size int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.broken != nil {
		return c.broken
	}
	changes := over + max(c.room+c.shared-size, 0)
	more := size - c.room - c.shared + min(c.shared, over)
	if c.likes > 0 { // see lends
		for _, other := range s.files {
			if other.like == c {
				more += min(other.shared, changes)
			}
		}
	}
	if left := s.left(); more > 0 && more > left {
		lacks := func(left int64) int64 {
			missing := more - left
			if left < 0 && missing < 0 { // the disk has less than it should keep, and more was close to the largest number
				return math.MaxInt64
			}
			return max(missing, 0)
		}
		return &FullError{Missing: lacks(left), Disk: lacks(s.free - s.Leave)}
	}
	c.isWritten = true
	s.lends(c, changes)
	s.counts(c, size, min(c.shared-min(c.shared, over), size))
	return nil
}

// frees counts what a file has given back that has gone, or become shorter. There is more room at once, but some disks say so only much later.
// Whoever believed them would let one more file go, and another one. The caller holds mu.
func (s *folder) frees(was, is rooms) {
	less := was.counted - is.counted
	if less <= 0 {
		return
	}
	onDisk := int64(0)
	if was.onDisk >= 0 && is.onDisk >= 0 {
		onDisk = min(max(was.onDisk-is.onDisk, 0), less)
	}
	known := min(onDisk+max(was.empty-is.empty, 0), less)
	s.free += known
	if known < less { // such as a file with holes that nobody remembers: then only the disk can tell
		s.asked = time.Time{}
	}
	if last := len(s.gone) - 1; last >= 0 && time.Since(s.gone[last].at) < often {
		s.gone[last].room += onDisk
	} else if onDisk > 0 {
		s.gone = append(s.gone, given{onDisk, time.Now()})
	}
}

// refused is orFull for whoever writes. If the disk has less room than the spool has believed, it is asked again.
func (s *folder) refused(err error, need int64) error {
	if err = orFull(err, need); errors.Is(err, ErrFull) {
		s.mu.Lock()
		s.free, s.gone, s.asked = 0, nil, time.Time{}
		s.mu.Unlock()
	}
	return err
}

// took says what a change has left.
func (s *folder) took(c *content, size int64, broken error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.isWritten = true // once more, because a Sync can have come and gone since takes
	s.counts(c, size, min(c.shared, size))
	if c.broken == nil {
		c.broken = broken
	}
}

// shares says that a new file has all of its content together with another one.
func (s *folder) shares(c, with *content, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.like = with
	with.likes++
	s.counts(c, size, size)
}

// lends lets those that are like a file count for as many bytes more as change in it. What it had together with them is only theirs then.
func (s *folder) lends(c *content, changed int64) {
	if c.likes == 0 {
		return
	}
	for _, other := range s.files {
		if other.like == c {
			s.counts(other, other.room+other.shared, other.shared-min(other.shared, changed))
		}
	}
}

// counts sets what a file counts for. The caller holds mu.
func (s *folder) counts(c *content, size, shared int64) {
	more := size - shared - c.room
	if c.room, c.shared = size-shared, shared; shared == 0 {
		c.leaves()
	}
	s.used += more
	s.free -= max(more, 0)
}

// leaves is for a file that has nothing together with another one any more. Otherwise a file that is copied again and again would keep all in memory
// that were there before it, and each write would look for copies that are gone.
func (c *content) leaves() {
	if c.like != nil {
		c.like.likes--
		c.like = nil
	}
}

// begins is the first step of a Sync. isDone says that there is nothing to do, or that something is broken.
func (s *folder) begins(c *content) (isDone bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.broken != nil || c.isGone || c.isNamed && !c.isWritten && !c.isOld {
		return true, c.broken
	}
	c.isWritten, c.isOld = false, false // before the call, because somebody can write meanwhile
	return false, nil
}

// breaks says that some files are broken for good, and returns the error.
func (s *folder) breaks(err error, files ...*content) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range files {
		if c.broken == nil {
			c.broken = err
		}
	}
	return err
}

// names makes the name of a file last, and those of all others that have none yet: the system says only once that it has lost some.
func (s *folder) names(c *content) error {
	s.naming.Lock()
	defer s.naming.Unlock()
	nameless := func() []*content {
		return slices.DeleteFunc(slices.Collect(maps.Values(s.files)), func(c *content) bool { return c.isNamed })
	}
	s.mu.Lock()
	isDone, err := c.isNamed || c.isGone || c.broken != nil, c.broken
	others := nameless()
	s.mu.Unlock()
	if isDone {
		return err
	}
	if err := s.disk.Sync(s.Folder); err != nil {
		err = orFull(err, 1)
		s.mu.Lock()
		others = append(others, nameless()...) // also those that were made meanwhile
		s.losses, s.lost = s.losses+1, err
		s.mu.Unlock()
		return s.breaks(err, others...)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range others {
		c.isNamed = true
	}
	return nil
}
