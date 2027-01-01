package nfsfront

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// mostPiece is how much of a file one answer has. The client of macOS asks for mostRead, and for the rest if it gets less than it wants.
	mostPiece = 1 << 20
	// mostLanes is how many reads of one file go to the core at the same time.
	mostLanes = 4
	// ahead is how far behind a read that is on its way, or behind one that waits for that, the next one waits for its turn. The client asks for up to 16 parts
	// before it has the first one.
	ahead = 16 * mostRead
	// gather is how long a read that begins somewhere else waits for one that comes before it in the file: they were sent in order, and each has a goroutine.
	gather = time.Millisecond
	// idleFor is how long a file stays open when nobody reads it any more, and mostFiles how many. That costs no connection. But the reader knows more about its
	// version than many lists, and so a program that reads on after a pause gets nothing of another one.
	idleFor, mostFiles = 10 * time.Minute, 1000
	// hereFor is how long after a read the core goes by that a program still has the file open, see volume.File.Rests. The reader stays for longer all the same: if it
	// was closed, a program that reads on could get the rest of what somebody else has saved meanwhile, as many bytes in the same second.
	hereFor = 2 * time.Second
	// readFor is how long after a read nobody asks whether the file is still the same. The reader looks after that itself.
	readFor = 10 * time.Second
	// mostOwed is how much is kept for those who were told to ask again. Tests change it.
	mostOwed = 64 << 20
)

var errGone = errors.New("the client has not come back for it")

// span is a part of a version of a file.
type span struct {
	handle  nfs3.Handle
	version string
	off     int64
	size    int
}

func (s span) end() int64 { return s.off + int64(s.size) }

// piece is what the client wants of a file. It is fetched to its end, also when the client was told to ask again.
type piece struct {
	span
	since   time.Time
	waiting int       // calls
	left    time.Time // when one of them was last told to ask again
	done    chan struct{}
	isDone  bool
	data    []byte
	err     error
}

// lane is where one read comes after the other.
type lane struct {
	piece *piece // or nil
	end   int64  // of the last one
	used  time.Time
}

// file is a reader for all who read a file. NFS has no open and no close. Reads come out of order, and several at once. If the core got them like that, each
// would be a jump, and every jump costs a request. So those that follow each other wait for each other. The lock of the handler guards everything.
type file struct {
	h        *handler
	handle   nfs3.Handle
	node     volume.Node
	reader   volume.Reader // nil until it is open
	isClosed bool
	rest     func()   // tells the core that nobody reads, or nil if no program can write
	isAtRest bool     // it was told, and nobody has read since
	isHeld   bool     // the reader is also what thing.held has, and goes with that
	line     []*piece // in the order of the file
	lanes    [mostLanes]lane
	used     time.Time
	idle     *time.Timer
	again    *time.Timer // looks at the line once more, or nil
}

type files struct {
	by      map[nfs3.Handle]*file
	pieces  map[span]*piece
	owed    int // bytes
	atMost  int
	closing sync.WaitGroup // whoever closes a reader just now, or lets it rest
}

func newFiles() files {
	return files{by: map[nfs3.Handle]*file{}, pieces: map[span]*piece{}, atMost: mostOwed}
}

// Read implements nfs3.Handler. An error is right wherever something is not certain: if the client hears of an end before the size that it knows, it fills
// the rest with zeros, and no program notices.
func (h *handler) Read(ctx context.Context, handle nfs3.Handle, offset uint64, count uint32) (_ nfs3.Read, err error) {
	ctx, end := h.begins(ctx, question{"READ", handle, fmt.Sprint(offset, " ", count)})
	defer end(&err)
	t, err := h.thing(ctx, handle)
	if err != nil {
		return nfs3.Read{}, err
	}
	for h.writes != nil {
		if r, isHere, err := h.readsHere(ctx, t, int64(offset), int(min(count, mostPiece))); isHere {
			return r, forHandle(err)
		}
		// A program can have saved the file while this was on its way. The client would keep the old content for the new time.
		version := h.nodeOf(t).Version
		r, err := h.reads(ctx, t, handle, offset, count)
		h.refreshes(t)
		if ctx.Err() != nil || h.nodeOf(t).Version == version {
			return r, err
		}
	}
	return h.reads(ctx, t, handle, offset, count)
}

// reads is Read for a file whose content comes through a reader.
func (h *handler) reads(ctx context.Context, t *thing, handle nfs3.Handle, offset uint64, count uint32) (_ nfs3.Read, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t.node.Kind != wire.File {
		return nfs3.Read{}, nfs3.ErrIsDir
	}
	if t.isUnreadable { // the client was told another size, see attr
		return nfs3.Read{}, nfs3.ErrIO
	}
	size := uint64(max(t.node.Size, 0))
	if offset >= size && h.writes != nil { // another program has made it shorter
		return nfs3.Read{IsEnd: true, Attr: h.attr(t)}, nil
	}
	if offset >= size {
		return nfs3.Read{}, nfs3.ErrStale // the client never asks for what is behind the size that it knows, so it knows another one
	}
	if count == 0 {
		return nfs3.Read{Attr: h.attr(t)}, nil
	}
	want := span{handle, t.node.Version, int64(offset), int(min(uint64(count), mostPiece, size-offset))}
	h.leavesWeak(t) // a piece kept for a retry belongs to the reader that fetched it
	p := h.files.pieces[want]
	if p == nil {
		p = &piece{span: want, since: time.Now(), done: make(chan struct{})}
		h.files.pieces[want] = p
		h.opens(t).adds(p)
	}
	p.waiting++
	h.mu.Unlock()
	select {
	case <-p.done:
	case <-ctx.Done():
	}
	h.mu.Lock()
	p.waiting--
	if !p.isDone {
		p.left = time.Now()
		return nfs3.Read{}, nfs3.ErrJukebox
	}
	data := p.data
	if p.waiting > 0 { // what the server gets is its own
		data = slices.Clone(data)
	} else {
		h.files.forgets(p)
	}
	if p.err != nil {
		return nfs3.Read{}, gone(p.err)
	}
	t.read = time.Now()
	return nfs3.Read{Data: data, IsEnd: uint64(p.end()) >= size, Attr: h.attr(t)}, nil
}

// readsHere reads a file that programs are writing, or that has lost its name. isHere is false if it has no open file for that.
func (h *handler) readsHere(ctx context.Context, t *thing, off int64, size int) (r nfs3.Read, isHere bool, err error) {
	h.mu.Lock()
	file := t.source()
	h.mu.Unlock()
	if file == nil {
		h.refreshes(t)
		return r, false, nil
	}
	data := make([]byte, size)
	n, err := file.ReadAt(ctx, data, off)
	if err != nil && err != io.EOF {
		if ctx.Err() != nil {
			err = nfs3.ErrJukebox
		}
		return r, true, err
	}
	r = nfs3.Read{Data: data[:n], Attr: h.attrOf(t)}
	// Somebody can have cut it or written more in this moment. It is the end only if it is that of the size that the client hears.
	r.IsEnd = uint64(off)+uint64(n) >= r.Attr.Size
	if n == 0 && !r.IsEnd {
		return nfs3.Read{}, true, nfs3.ErrJukebox
	}
	return r, true, nil
}

// forgets is for a piece that somebody has got, or that nobody wants. The caller holds the lock.
func (all *files) forgets(p *piece) {
	if all.pieces[p.span] == p {
		delete(all.pieces, p.span)
		if p.isDone && !p.left.IsZero() {
			all.owed -= len(p.data)
		}
	}
}

// isExpected reports whether somebody was just told to ask again for a part of a weak file. The caller holds the lock.
func (all *files) isExpected(handle nfs3.Handle) bool {
	for _, p := range all.pieces {
		if p.handle == handle && time.Since(p.left) < weakFor {
			return true
		}
	}
	return false
}

// isOpen reports whether a program can have a file open, and whether somebody has just read it. A weak version has a reader for a shorter time. As long as the
// first read waits for the server, nobody else does for the attributes: lsof asks for those of each file that is open on this Mac.
func (h *handler) isOpen(t *thing) (is, isRead bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f := h.files.by[t.handle]
	is = f != nil
	return is || t.node.IsWeak && time.Since(t.read) < idleFor, is && time.Since(t.read) < readFor
}

// opens returns the open file for a thing. The caller holds the lock.
func (h *handler) opens(t *thing) *file {
	if f := h.files.by[t.handle]; f != nil {
		isSame := f.node.File == t.node.File
		if isSame && (h.writes == nil || f.node.Version == t.node.Version) {
			return f
		}
		if isSame { // a program has saved it since, or was killed while it did
			f.close(errGone)
		} else {
			f.close(nfs3.ErrStale)
		}
	}
	for len(h.files.by) >= mostFiles {
		var oldest *file
		for _, f := range h.files.by {
			if !f.isBusy() && (oldest == nil || f.used.Before(oldest.used)) {
				oldest = f
			}
		}
		if oldest == nil {
			break
		}
		oldest.close(errGone)
	}
	f := &file{h: h, handle: t.handle, node: t.node, used: time.Now()}
	if h.ctx.Err() != nil { // the mount has just gone, and nobody would close it
		f.isClosed = true
		return f
	}
	f.idle = time.AfterFunc(hereFor, f.rests)
	h.files.by[t.handle] = f
	go func() {
		var r volume.Reader
		var rest func()
		var err error
		if h.writes != nil {
			var open volume.File
			if open, err = h.writes.OpenFor(h.ctx, f.node, volume.Access{}, h.mac); err == nil {
				r, rest = open, open.Rests
			}
		} else {
			r, err = h.view.Open(h.ctx, f.node)
			if err == nil && h.notes != nil {
				h.notes.Opened(h.ctx, f.node, r, h.mac)
			}
		}
		h.mu.Lock()
		isLate := f.isClosed
		switch {
		case isLate:
		case err != nil:
			f.close(err)
		default:
			f.reader, f.rest = r, rest
			f.next()
		}
		h.mu.Unlock()
		if isLate && err == nil {
			_ = r.Close() // beside the lock, see close
		}
	}()
	return f
}

func (f *file) isBusy() bool {
	return f.reader == nil || len(f.line) > 0 || slices.ContainsFunc(f.lanes[:], func(l lane) bool { return l.piece != nil })
}

// rests lets the core know that nobody has read a file for a moment, and closes it after a while.
func (f *file) rests() {
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	switch idle := time.Since(f.used); {
	case f.isClosed:
	case f.isBusy():
		f.idle.Reset(hereFor)
	case idle >= idleFor:
		f.close(errGone)
	case idle < hereFor:
		f.idle.Reset(hereFor - idle)
	default:
		f.idle.Reset(idleFor - idle)
		if rest := f.rest; rest != nil && !f.isAtRest {
			f.isAtRest = true
			f.h.files.closing.Go(rest) // that writes to the disk
		}
	}
}

// close ends a file, and everything in the line gets an error. The caller holds the lock.
func (f *file) close(err error) {
	if f.isClosed {
		return
	}
	f.isClosed = true
	f.idle.Stop()
	if f.again != nil {
		f.again.Stop()
	}
	if f.h.files.by[f.handle] == f {
		delete(f.h.files.by, f.handle)
	}
	for _, p := range f.line {
		f.ends(p, nil, err)
	}
	f.line = nil
	if r := f.reader; r != nil && !f.isHeld {
		f.h.files.closing.Go(func() { _ = r.Close() }) // that waits for whoever writes the file just now, and everybody waits for the lock
	}
	if f.node.IsWeak { // the next reader can get another version, and nobody would notice it: what this one has read for somebody who does not come goes along
		for _, p := range f.h.files.pieces {
			if p.handle == f.handle && p.isDone && p.err == nil && p.waiting == 0 {
				f.h.files.forgets(p)
			}
		}
	}
}

func (f *file) adds(p *piece) {
	if f.isClosed {
		f.ends(p, nil, notConnected)
		return
	}
	i, _ := slices.BinarySearchFunc(f.line, p, func(a, b *piece) int { return cmp.Compare(a.off, b.off) })
	f.line = slices.Insert(f.line, i, p)
	f.next()
}

// next begins with what is in the line, as far as there is a lane. The caller holds the lock.
func (f *file) next() {
	if f.reader == nil || f.isClosed {
		return
	}
	f.line = slices.DeleteFunc(f.line, func(p *piece) bool {
		isLeft := p.waiting == 0 && !p.left.IsZero() && time.Since(p.left) > owedFor // its program has ended, or given up
		if isLeft {
			f.ends(p, nil, errGone)
		}
		return isLeft
	})
	for {
		i, l, pause := f.choose()
		if pause > 0 {
			f.again = time.AfterFunc(pause, func() {
				f.h.mu.Lock()
				defer f.h.mu.Unlock()
				f.next()
			})
		}
		if l == nil {
			return
		}
		p := f.line[i]
		f.line = slices.Delete(f.line, i, i+1)
		l.piece = p
		go f.read(p, l)
	}
}

type part struct{ from, to int64 }

// choose returns which piece in the line comes next and in which lane, or nil. If it is worth to look again after a pause, that is more than 0.
func (f *file) choose() (i int, l *lane, pause time.Duration) {
	now := time.Now()
	var free *lane
	var taken []part // what the lanes at work go on with
	for n := range f.lanes {
		l := &f.lanes[n]
		if l.piece != nil {
			taken = append(taken, part{l.piece.end(), l.piece.end() + ahead})
			continue
		}
		if i := slices.IndexFunc(f.line, func(p *piece) bool { return p.off == l.end }); i >= 0 {
			return i, l, 0
		}
		if free == nil || l.used.Before(free.used) {
			free = l
		}
	}
	if free == nil {
		return 0, nil, 0
	}
	for i, p := range f.line {
		if n := slices.IndexFunc(taken, func(t part) bool { return t.from <= p.off && p.off <= t.to }); n >= 0 {
			taken[n].to = max(taken[n].to, p.end()+ahead)
			continue
		}
		if wait := gather - now.Sub(p.since); wait > 0 {
			return 0, nil, wait
		}
		return i, free, 0
	}
	return 0, nil, 0
}

func (f *file) read(p *piece, l *lane) {
	data := make([]byte, p.size)
	n, err := f.reader.ReadAt(f.h.ctx, data, p.off)
	if n == len(data) {
		err = nil
	} else if err == nil || err == io.EOF {
		err = fmt.Errorf("the file has ended at %d, and its size is %d", p.off+int64(n), f.node.Size)
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	if f.used = time.Now(); f.isAtRest && !f.isClosed {
		f.isAtRest = false
		f.idle.Reset(hereFor)
	}
	l.piece, l.end, l.used = nil, p.end(), f.used
	f.ends(p, data, err)
	if errors.Is(gone(err), nfs3.ErrStale) {
		f.close(err)
	}
	f.next()
}

// ends says that a piece is there, or an error. It is kept for whoever was told to ask again. The caller holds the lock.
func (f *file) ends(p *piece, data []byte, err error) {
	if err != nil {
		data = nil
	}
	all := &f.h.files
	p.isDone, p.data, p.err = true, data, err
	close(p.done)
	if p.left.IsZero() && p.waiting > 0 {
		return
	}
	if !p.left.IsZero() {
		all.owed += len(data)
	}
	if p.waiting == 0 && (p.left.IsZero() || err == errGone || all.owed > all.atMost) {
		all.forgets(p)
		return
	}
	time.AfterFunc(owedFor, func() {
		f.h.mu.Lock()
		defer f.h.mu.Unlock()
		if p.waiting == 0 {
			all.forgets(p)
		}
	})
}
