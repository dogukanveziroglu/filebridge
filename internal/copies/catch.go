package copies

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the two ways in which a file comes into the store: beside a stream that a program reads, and out of the spool. In both, a file has its row only when all
// of it is on the disk. So whatever ends the engine before leaves a file without a row, and the next start deletes that.

// Caught is a file that a program has begun to read from its start.
type Caught struct {
	At wire.Location
	// Listed is the line of the list from which it was opened.
	Listed wire.Entry
	// First is the first answer since the engine has started that has shown this version, in a list or at an open. To be of use, it has to say the time as exactly as
	// the one in Whole. If this open is the first one, it is its answer.
	First Sight
	// Now is what the server has said about the file at this open, and From is from before the request for its first byte was sent.
	Now        wire.Entry
	From       time.Time
	Generation int64 // of the connection, before From
}

// Catch is a file that is coming. A nil one is right too, and does nothing: nobody keeps that file. None of its functions waits for the disk: if that is too
// slow, or full, the copy ends, and the program reads on. Somebody has to call Whole or End.
type Catch struct {
	store  *Store
	of     Caught
	size   int64
	isKept bool
	over   chan struct{}
	coming *coming

	mu      sync.Mutex
	got     int64  // from the start, without a gap
	waiting []byte // that is not written yet
	isOver  bool   // nothing more comes
	isWhole bool
	to      time.Time
	last    Sight
	isBegun bool // the goroutine runs
	more    chan struct{}
}

const (
	// firstPart is how much of a file is in memory before anything is written: that is all that a program reads of a file at which it only looks.
	firstPart = 256 << 10
	// mostWaiting is how much of one file can wait for the disk, and mostBuffered how much of all of them.
	mostWaiting, mostBuffered = 8 << 20, 32 << 20
	// largest is which part of the limit one file can have that nobody has asked to keep: a film would push out everything else.
	largest = 4
)

// Catch begins a copy beside a stream, or returns nil if nobody keeps that file: its place is not plain, nobody knows how large it is, or it is too large.
func (s *Store) Catch(c Caught) *Catch {
	size := c.Now.Size
	if size == nil {
		size = c.Listed.Size
	}
	if size == nil || *size < 0 || c.Now.Kind != wire.File || c.Listed.Kind != wire.File || !s.isPlain(c.At) {
		return nil
	}
	if _, name := split(c.At.Path); name == "" || name != c.Listed.Name {
		return nil
	}
	isKept, file := s.keeps(c.At), s.comes(c.At, c.From)
	if file == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isOver || s.broken != nil || !isKept && *size > s.limits.Most/largest {
		delete(s.arriving, file)
		return nil
	}
	is := &Catch{store: s, of: c, size: *size, isKept: isKept, over: make(chan struct{}), more: make(chan struct{}, 1), coming: file}
	s.catches[is] = true
	return is
}

// Add is for bytes that the stream has brought, at their position in the file. They are copied. What is here already is no matter, but after a gap the file can
// never be whole, and the copy ends. If the stream has to begin again with another version, call End.
func (c *Catch) Add(off int64, p []byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isOver {
		return
	}
	skip := c.got - off
	if skip < 0 || off < 0 || off+int64(len(p)) > c.size {
		c.ends()
		return
	}
	if skip >= int64(len(p)) {
		return
	}
	p = p[skip:]
	if len(c.waiting)+len(p) > mostWaiting || !c.store.buffers(int64(len(p))) {
		c.ends()
		return
	}
	c.waiting, c.got = append(c.waiting, p...), c.got+int64(len(p))
	if len(c.waiting) > firstPart {
		c.goesOn()
	}
}

// Whole says that the stream has ended as it should, and what the server has said about the file after that. to is when the last byte had come. The copy is there only some
// time later. If anything is not as it should be, there is none.
func (c *Catch) Whole(to time.Time, last Sight) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isOver {
		return
	}
	if c.got != c.size || !isSameVersion(c.of.Now, last.Entry) || last.Asked.Before(to) {
		c.ends()
		return
	}
	c.isOver, c.isWhole, c.to, c.last = true, true, to, last
	c.goesOn()
}

// End gives the copy up, if Whole was not called before.
func (c *Catch) End() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.isOver {
		c.ends()
	}
}

// Over is closed when nothing more happens with the file.
func (c *Catch) Over() <-chan struct{} {
	if c == nil {
		over := make(chan struct{})
		close(over)
		return over
	}
	return c.over
}

// ends is End for whoever holds the lock.
func (c *Catch) ends() {
	c.isOver = true
	c.store.buffers(-int64(len(c.waiting)))
	c.waiting = nil
	if c.isBegun {
		c.goesOn()
		return
	}
	c.leaves()
}

func (c *Catch) leaves() {
	c.store.mu.Lock()
	delete(c.store.catches, c)
	delete(c.store.arriving, c.coming)
	c.store.mu.Unlock()
	close(c.over)
}

// goesOn lets the goroutine look again. The caller holds the lock.
func (c *Catch) goesOn() {
	if !c.isBegun {
		if c.isBegun = c.store.behind(c.writes); !c.isBegun { // the store is closed
			c.isOver, c.isWhole = true, false
			c.store.buffers(-int64(len(c.waiting)))
			c.waiting = nil
			c.leaves()
		}
		return
	}
	select {
	case c.more <- struct{}{}:
	default:
	}
}

// buffers counts what is in memory, and reports whether that is allowed.
func (s *Store) buffers(more int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if more > 0 && s.buffered+more > mostBuffered {
		return false
	}
	s.buffered += more
	return true
}

// writes brings the file to the disk, while it comes.
func (c *Catch) writes() {
	s := c.store
	s.storing <- struct{}{}
	defer func() { <-s.storing }()
	defer c.leaves()
	w := &writer{store: s, isKept: c.isKept}
	err := error(nil)
	for {
		c.mu.Lock()
		p, isOver, isWhole := c.waiting, c.isOver, c.isWhole
		c.waiting = nil
		c.mu.Unlock()
		if isOver && !isWhole {
			w.drops()
			return
		}
		if err == nil && (len(p) > 0 || isWhole) {
			err = w.write(p)
		}
		s.buffers(-int64(len(p)))
		if err != nil {
			c.mu.Lock()
			c.isOver, c.isWhole = true, false
			s.buffers(-int64(len(c.waiting)))
			c.waiting = nil
			c.mu.Unlock()
			w.drops()
			s.log("a file that somebody reads could not be kept on this computer", err)
			return
		}
		if isWhole {
			break
		}
		<-c.more
	}
	a := arrival{of: c.coming, listed: c.of.Listed, now: later(c.of.Now, c.last.Entry), generation: c.of.Generation, said: c.last.Asked}
	a.isFirm = IsFirm(c.of.First, Read{c.of.From, c.to}, c.last)
	if err := w.publishes(a); err != nil && !errors.Is(err, ErrNotKept) {
		s.log("a file that somebody has read could not be kept on this computer", err)
	}
	s.rests()
}

// later returns what is known of a version from two sights of it.
func later(before, last wire.Entry) wire.Entry {
	is := last
	is.Name, is.Path, is.PathB64 = before.Name, before.Path, before.PathB64
	if is.MTime == nil {
		is.MTime = before.MTime
	}
	if is.Listed == nil {
		is.Listed = before.Listed
	}
	if is.Stamp == "" {
		is.Stamp = before.Stamp
	}
	if is.Hash == "" {
		is.Hash = before.Hash
	}
	if is.Mode == 0 {
		is.Mode = before.Mode
	}
	return is
}

// writer writes a new file of the store. One goroutine uses it.
type writer struct {
	store  *Store
	isKept bool
	n      int64
	file   spool.File // nil before the first write
	summer summer
}

// write adds bytes at the end. It makes room for them, and gives up if nothing more can go.
func (w *writer) write(p []byte) error {
	s := w.store
	if w.file == nil {
		if !s.isStill() {
			return ErrNotThere
		}
		n := s.next()
		err := s.withRoom(func() (err error) {
			w.file, err = s.files.Make(n)
			return err
		})
		if err != nil {
			return err
		}
		w.n = n
	}
	if err := w.reserves(int64(len(p))); err != nil {
		return err
	}
	if len(p) == 0 {
		return nil
	}
	err := s.withRoom(func() error {
		_, err := w.file.Append(p)
		return err
	})
	if err == nil {
		_, _ = w.summer.Write(p)
	}
	return err
}

// reserves counts what is coming, and makes room in the limit for it.
func (w *writer) reserves(more int64) error {
	if w.isKept {
		return nil
	}
	s := w.store
	s.mu.Lock()
	s.coming += more
	over := s.over()
	s.mu.Unlock()
	w.summer.reserved += more
	if over > 0 && s.evicts(over, false) < over {
		s.mu.Lock()
		over = s.over()
		s.mu.Unlock()
		if over > 0 {
			return errNoRoom
		}
	}
	return nil
}

var errNoRoom = errors.New("there is no room for it")

// withRoom does something on the disk, and makes room there as long as that helps.
func (s *Store) withRoom(do func() error) error {
	for isRefused := false; ; {
		err := do()
		var full *spool.FullError
		if !errors.As(err, &full) || full.OfDisk && isRefused {
			return err
		}
		isRefused = full.OfDisk
		if !s.canFree(full.Missing) || s.evicts(full.Missing, true) == 0 {
			return err
		}
	}
}

// publishes makes a copy of the file, when all of it is on the disk.
func (w *writer) publishes(a arrival) error {
	err := w.file.Sync()
	if err == nil && w.file.Size() != w.summer.size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		a.n, a.size, a.sha256, a.sums = w.n, w.summer.size, w.summer.sha256(), w.summer.all()
		if kind, sum := "sha256:", a.now.Hash; len(sum) > len(kind) && sum[:len(kind)] == kind && sum[len(kind):] != a.sha256 {
			err = ErrNotKept // the server itself says that this is another content
		} else {
			err = w.store.publishes(a)
		}
	}
	if err != nil {
		w.drops()
		return err
	}
	w.ends()
	return nil
}

// drops takes the file away.
func (w *writer) drops() {
	if w.file != nil {
		_ = w.store.files.Delete(w.n) // or the next start does it
	}
	w.ends()
}

func (w *writer) ends() {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	w.store.mu.Lock()
	w.store.coming -= w.summer.reserved
	w.store.mu.Unlock()
	w.summer.reserved = 0
}

// summer works out the checksums of a file from its bytes in order.
type summer struct {
	size     int64
	reserved int64
	part     uint32 // of what has come of the last part
	sums     []byte
	sha      hash.Hash
}

func (s *summer) Write(p []byte) (int, error) {
	n := len(p)
	if s.sha == nil {
		s.sha = sha256.New()
	}
	_, _ = s.sha.Write(p)
	for len(p) > 0 {
		some := p[:min(int64(len(p)), part-s.size%part)]
		s.part = crc32.Update(s.part, castagnoli, some)
		s.size += int64(len(some))
		if p = p[len(some):]; s.size%part == 0 {
			s.sums, s.part = binary.BigEndian.AppendUint32(s.sums, s.part), 0
		}
	}
	return n, nil
}

func (s *summer) all() []byte {
	all := s.sums
	if s.size%part != 0 {
		all = binary.BigEndian.AppendUint32(all, s.part)
	}
	return append([]byte{}, all...)
}

func (s *summer) sha256() string {
	if s.sha == nil {
		s.sha = sha256.New()
	}
	return hex.EncodeToString(s.sha.Sum(nil))
}

// Sent is a version of the spool that the server has now.
type Sent struct {
	At wire.Location
	// Now is what the server has shown of the file after it was sent, and Asked is right before it was asked for that.
	Now    wire.Entry
	Asked  time.Time
	SHA256 string // of the version, as it was when a program has closed it. Without it, nothing is taken
	// Generation is the one that the connection has since this file was sent.
	Generation int64
}

// Take copies a version out of the spool. The caller holds it open until Take has returned: then the version can go. It reads all of it once more, and the store has nothing
// of it if it is not the content that was sent. After ErrNotKept, it is of no use to ask once more, and after every other error it can be. None of them says
// anything about what was sent. The copy is not firm: somebody else can have replaced the file within the same second, and what we have sent proves nothing
// about that. It is for a time without the server, until somebody has read the file there.
func (s *Store) Take(ctx context.Context, from spool.File, sent Sent) error {
	isKept, size := s.keeps(sent.At), from.Size()
	s.mu.Lock()
	err := s.broken
	if s.isOver {
		err = errClosed
	}
	isTooLarge := !isKept && size > s.limits.Most/largest
	s.mu.Unlock()
	if err != nil {
		return err
	}
	_, name := split(sent.At.Path)
	if isTooLarge || name == "" || !s.isPlain(sent.At) || sent.Now.Kind != wire.File || sent.Now.Name != name || sent.Now.Size == nil || *sent.Now.Size != size || sent.SHA256 == "" {
		return ErrNotKept
	}
	file := s.comes(sent.At, sent.Asked)
	if file == nil {
		return ErrNotKept
	}
	defer func() {
		s.mu.Lock()
		delete(s.arriving, file)
		s.mu.Unlock()
	}()
	select {
	case s.storing <- struct{}{}:
		defer func() { <-s.storing }()
	case <-ctx.Done():
		return ctx.Err()
	}
	done := make(chan error, 1)
	isBegun := s.behind(func() { done <- s.takes(ctx, from, sent, file, isKept) })
	if !isBegun {
		return errClosed
	}
	err = <-done
	s.rests()
	return err
}

func (s *Store) takes(ctx context.Context, from spool.File, sent Sent, file *coming, isKept bool) error {
	if !s.isStill() {
		return ErrNotThere
	}
	w := &writer{store: s, isKept: isKept, n: s.next()}
	if err := w.reserves(from.Size()); err != nil {
		w.ends()
		return err
	}
	err := s.withRoom(func() (err error) {
		w.file, err = s.files.Bring(ctx, w.n, from)
		return err
	})
	if err != nil {
		w.ends()
		return err
	}
	p := make([]byte, 1<<20)
	for off := int64(0); off < w.file.Size() && err == nil; {
		var n int
		n, err = w.file.ReadAt(p, off)
		_, _ = w.summer.Write(p[:n])
		if off += int64(n); err == io.EOF {
			err = nil
		}
		if n == 0 && err == nil {
			break
		}
		if err == nil {
			err = ctx.Err()
		}
	}
	if err == nil && w.summer.sha256() != sent.SHA256 {
		err = ErrNotKept
		s.log("a file that was sent is not what it was, and is not kept on this computer", errRecord)
	}
	if err != nil {
		w.drops()
		return err
	}
	return w.publishes(arrival{of: file, listed: sent.Now, now: sent.Now, generation: sent.Generation, said: sent.Asked})
}
