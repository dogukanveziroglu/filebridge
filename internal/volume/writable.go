package volume

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is what programs do in a volume in which they can write. See writer.go for what becomes of it.

// writable is the core of such a volume.
type writable struct {
	*view
	writes *writes
	with   *Writing
	volume string // its id
}

// NewWritable is NewView for a volume that is not read-only. The tests of the fronts use it too.
func NewWritable(c *Common, with *Writing, volume string, at wire.Location, shown func(name string) string, warn func(text string)) Writable {
	writes, patiently := c.writing(with), *with
	patiently.Steps = writes.with.Steps
	c.mu.Lock()
	defer c.mu.Unlock()
	writes.volumes[volume] = at
	return &writable{&view{common: c, at: at, shown: shown, warn: warn}, writes, &patiently, volume}
}

// IsShared implements Writable.
func (w *writable) IsShared() bool {
	c, own := w.writes, w.view.at
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, at := range c.volumes {
		if id != w.volume && at.Connection == own.Connection && (isIn(at.Path, own.Path) || isIn(own.Path, at.Path)) {
			return true
		}
	}
	return false
}

// handle is an open file.
type handle struct {
	volume *writable
	how    Access
	by     Program
	began  time.Time // when the program has asked for it

	failed error // of its writes; the turn of its edit guards it, and the next one
	// isOpening says that the program does not have it yet. If the file has gone by the time in which it is emptied or cut for the program, that
	// returns errFaster, and nothing has happened.
	isOpening bool

	// The lock of Common guards these. Without an edit, the content comes from the server.
	edit     *edit
	at       wire.Location // where its program knows it; a conflict gives the edit another place without a word to the program
	reader   Reader
	from     wire.Location // where the reader looks
	hasMoved bool          // a program has given its file another name since, and that is still there
	isGone   bool          // a program has deleted its file, or has put another one in its place
	named    time.Time     // when a program has given its file this name, or zero. What was replaced there before is another file, see looksInTrash.
	left     time.Time     // when its file has gone from there without another one in its place, or zero. What was replaced there since is another file too.
	node     Node
	timed    *time.Time    // the time that the server has for its file since a program has set that, or nil
	read     *changes.Base // what this one has read last, if it has not written since: the version of the server, or of a program here
	rested   time.Time     // since when nobody reads, or zero, see File.Rests
	isClosed bool
}

// Node implements File.
func (h *handle) Node() Node {
	w := h.volume
	w.writes.mu.Lock()
	defer w.writes.mu.Unlock()
	// As long as it is the server that has it, somebody can change there who can use it.
	e := h.edit
	if e == nil {
		h.node.Mode, h.node.IsHere = w.modeAt(h.at, h.node), false // a front can have got the node from an open file
		return h.node
	}
	if e.isPlaced && !e.isShown() {
		e.mode = w.modeAt(e.row.At, w.nodeOfEdit(e, ""))
	}
	n := w.nodeOfEdit(e, h.node.Path)
	n.IsHere = true
	return n
}

// ReadAt implements Reader.
func (h *handle) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	c := h.volume.writes
	c.mu.Lock()
	e, r := h.edit, h.reader
	h.rested = time.Time{}
	c.mu.Unlock()
	if e == nil {
		n, err := r.ReadAt(ctx, p, off)
		if code := wire.CodeOf(err); err != nil && (code == wire.CodeChanged || code == wire.CodePathNotFound) {
			c.mu.Lock()
			at := h.at
			c.mu.Unlock()
			if waitErr := c.whenOver(ctx, at); waitErr != nil {
				return n, waitErr
			}
			next, openErr := h.looksElsewhere(ctx, r)
			if openErr == nil && next == nil {
				next, openErr = h.looksInTrash(ctx, r)
			}
			if openErr != nil {
				return n, openErr
			} else if next != nil {
				return next.ReadAt(ctx, p, off)
			}
			c.mu.Lock()
			isHere := h.edit != nil || h.reader != r && !h.isClosed
			c.mu.Unlock()
			if isHere { // a program has written to it meanwhile, or another read has found it, and this one goes on with that
				return h.ReadAt(ctx, p, off)
			}
		}
		return n, err
	}
	if off < 0 {
		return 0, wire.Errorf(wire.CodeBadRequest, "a file has nothing before its start")
	}
	e.content.RLock()
	defer e.content.RUnlock()
	if e.f == nil { // and what the server has by now can be another version
		return 0, wire.Errorf(wire.CodeChanged, "the content of %q had to make room for what programs save", h.node.Path)
	}
	n, err := e.f.ReadAt(p, off)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, isWriter := e.writers[h]; !isWriter && e.n != e.row.Fetched {
		h.read = &changes.Base{Version: e.n} // of a program here, and the server can get it before this one writes
	} else if !isWriter && e.base != nil {
		h.read = e.base
	}
	return n, err
}

// looksElsewhere follows a rename. Only (nil, nil) leaves the error at the old name in effect.
func (h *handle) looksElsewhere(ctx context.Context, was Reader) (Reader, error) {
	w := h.volume
	c := w.writes
	c.mu.Lock()
	at := h.at
	c.mu.Unlock()
	if err := c.whenTimed(ctx, at); err != nil {
		return nil, err
	}
	c.mu.Lock()
	at, node, hasMoved := h.at, h.node, h.hasMoved
	c.mu.Unlock()
	path, isInside := w.inside(at)
	if !hasMoved || !isInside {
		return nil, nil
	}
	node.Path = path
	err := c.lockWith(ctx, folderOf(at)) // memory has forgotten what we have sent into a folder that has another name
	dir, name := folderAndName(at)
	if text, _, _ := strings.Cut(node.Version, "."); c.sent[dir][name].text == text { // the table does not know how often programs have written to it
		node.Version = text
	}
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	plain, _, err := w.plain(ctx, at, node)
	if err != nil {
		return nil, err
	}
	r, err := w.view.open(ctx, plain, false) // which looks whether it is the same one
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if h.isClosed || h.edit != nil || h.reader != was {
		go r.Close()
		if h.reader != was && h.edit == nil && !h.isClosed { // another read was faster
			return h.reader, nil
		}
		return nil, nil
	}
	h.reader, h.from, h.hasMoved = r, at, h.at != at
	go was.Close()
	return r, nil
}

// changes lets the program change the content.
func (h *handle) changes(ctx context.Context, empties bool, do func(f spool.File) error) error {
	c := h.volume.writes
	c.mu.Lock()
	e := h.edit
	c.mu.Unlock()
	if !h.how.Write || e == nil {
		return wire.Errorf(wire.CodeBadRequest, "%q is not open for writing", h.node.Path)
	}
	if err := e.take(ctx); err != nil {
		return err
	}
	defer e.free()
	return e.write(ctx, h, empties, do)
}

// Write implements File.
func (h *handle) Write(ctx context.Context, p []byte, off int64) (n int, at int64, err error) {
	if at = off; off < 0 && off != AtEnd {
		return 0, at, wire.Errorf(wire.CodeBadRequest, "a file has nothing before its start")
	}
	err = h.changes(ctx, false, func(f spool.File) (err error) {
		if off == AtEnd {
			at, err = f.Append(p)
		} else {
			_, err = f.WriteAt(p, off)
		}
		return err
	})
	if err != nil {
		return 0, at, err
	}
	return len(p), at, nil
}

// Truncate implements File.
func (h *handle) Truncate(ctx context.Context, size int64) error {
	if size < 0 {
		return wire.Errorf(wire.CodeBadRequest, "no file has less than nothing")
	}
	return h.changes(ctx, size == 0, func(f spool.File) error { return f.Truncate(size) })
}

// SetTime implements File.
func (h *handle) SetTime(ctx context.Context, at time.Time) error {
	c := h.volume.writes
	c.mu.Lock()
	e, n := h.edit, int64(0)
	if e != nil {
		n = e.row.N
	}
	c.mu.Unlock()
	if e == nil {
		return errors.ErrUnsupported
	}
	defer c.with.Steps.Hold(n)() // on a slow disk with many programs, the wait can be longer than that of the queue
	if err := e.take(ctx); err != nil {
		return err
	}
	defer e.free()
	c.mu.Lock()
	_, isWriter := e.writers[h]
	failed := cmp.Or(h.failed, e.failed)
	c.mu.Unlock()
	switch {
	case !isWriter:
		return errors.ErrUnsupported
	case failed != nil:
		return failed
	}
	return e.setTime(at)
}

// setTime gives what is being written another time. The caller has the turn.
func (e *edit) setTime(at time.Time) error {
	if err := e.f.SetTime(at); err != nil {
		return err
	}
	e.writes.mu.Lock()
	defer e.writes.mu.Unlock()
	e.at = new(e.f.Time())
	return nil
}

// Made implements File. As in Create, the bits go to the server with the file.
func (h *handle) Made(mode fs.FileMode) error {
	c := h.volume.writes
	c.mu.Lock()
	e, n := h.edit, int64(0)
	if e != nil {
		n = e.row.N
	}
	c.mu.Unlock()
	if e == nil {
		return nil
	}
	defer c.with.Steps.Hold(n)() // as in SetTime
	err := c.step(func(tx *sql.Tx) (_, _ []int64, err error) {
		return []int64{n}, nil, changes.SetMode(tx, n, changes.NewMode(mode, changes.ModeMade))
	}, func() { e.mode = mode.Perm() })
	if wire.CodeOf(err) == wire.CodeNotFound && err != nil { // it was deleted meanwhile
		return nil
	}
	return err
}

// Flush implements File.
func (h *handle) Flush() error { return h.closes(true) }

// Sync implements File.
func (h *handle) Sync() error { return h.closes(false) }

func (h *handle) closes(isClose bool) error {
	c := h.volume.writes
	c.mu.Lock()
	e := h.edit
	c.mu.Unlock()
	if e == nil {
		return nil
	}
	return c.waitsForDisk(func() error { return e.closes(h, isClose) })
}

// Rests implements File.
func (h *handle) Rests() {
	c := h.volume.writes
	c.mu.Lock()
	e := h.edit
	if !h.how.Write {
		h.rested = time.Now()
	}
	c.mu.Unlock()
	if e != nil {
		c.whenFree(e, e.ends)
	}
}

// Close implements Reader.
func (h *handle) Close() error {
	h.ends(nil)
	return nil
}

// Abandon implements File.
func (h *handle) Abandon(isLeft func() bool) {
	if isLeft == nil {
		isLeft = func() bool { return true }
	}
	h.ends(isLeft)
}

// fails is for an open file that no program gets. Another one can be busy with it for a while, and nobody waits for that.
func (h *handle) fails() { go h.ends(nil) }

func (h *handle) ends(isLeft func() bool) {
	c := h.volume.writes
	c.mu.Lock()
	if h.isClosed {
		c.mu.Unlock()
		return
	}
	h.isClosed = true
	e := h.edit
	if e == nil {
		if delete(c.readers[h.node.File], h); len(c.readers[h.node.File]) == 0 {
			delete(c.readers, h.node.File)
		}
	}
	c.mu.Unlock()
	if e == nil {
		if h.reader != nil {
			h.reader.Close()
		}
		return
	}
	e.takeSynced(h, true)
	defer e.free()
	e.leaves(h, isLeft != nil && isLeft())
}

// joins gives a program the content of an edit. false: it is not there any more.
func (w *writable) joins(ctx context.Context, e *edit, h *handle) (bool, error) {
	c := w.writes
	isStill := func() (bool, error) { return e.isPlaced && c.edits[e.row.N] == e, e.failed }
	c.stepping.Lock()
	c.mu.Lock()
	isThere, failed := isStill()
	f := e.fetch
	if isThere && failed == nil {
		h.edit, e.handles[h] = e, true
	}
	c.mu.Unlock()
	c.stepping.Unlock()
	if isThere && failed != nil { // half a file of a program that was killed, and whoever has the turn just puts it aside, see breaks
		if err := e.take(ctx); err != nil {
			return true, err
		}
		e.free()
		c.mu.Lock()
		isThere, failed = isStill()
		c.mu.Unlock()
	}
	if !isThere {
		return false, nil
	} else if failed != nil { // nobody could write that down
		return true, failed
	}
	err := error(nil)
	if f != nil {
		err = w.awaits(ctx, f)
	}
	if err == nil {
		err = e.opens(ctx)
	}
	if err == nil && h.how.Empty {
		err = h.Truncate(ctx, 0)
	} else if err == nil && h.how.Size != nil {
		err = h.Truncate(ctx, *h.how.Size)
	}
	if h.isTooLate(err) {
		return false, nil
	}
	if err != nil {
		h.fails()
		return true, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch is := (pair{base: changes.Base{Version: e.current()}}); {
	case h.how.Write:
	case e.isShown():
		c.pairs.sees(h.by, h.at, is)
	case e.base != nil:
		c.pairs.sees(h.by, h.at, pair{base: *e.base, seen: entryOf(*e.base)})
	case !e.isPlaced: // the version has lost its place since, as after an error of the disk, and what is there now is another file
		c.pairs.sees(h.by, h.at, is)
	}
	return true, nil
}

// isTooLate reports whether a program has waited for a file in vain: it was deleted, something else has its name, or it was half a file of a program
// that was killed. This one has nothing of it yet, so it looks again, and gets what is there by now. The open file is as before then. err is what
// it has heard.
func (h *handle) isTooLate(err error) bool {
	c := h.volume.writes
	c.mu.Lock()
	defer c.mu.Unlock()
	e := h.edit
	isHalf := e != nil && e.failed != nil && (h.how.Write || errors.Is(e.failed, errLeft)) // after an error of the disk, there is something to read
	if e == nil || !errors.Is(err, errFaster) && (err != nil || !isHalf) {
		return false
	}
	delete(e.handles, h)
	h.edit = nil
	go c.whenFree(e, e.ends)
	return true
}

// entryOf is what a server says about a version.
func entryOf(b changes.Base) wire.Entry {
	e := wire.Entry{Kind: wire.File, MTime: b.MTime}
	if b.Size != changes.NoSize {
		e.Size = &b.Size
	}
	return e
}

// OpenFor implements Writable.
func (w *writable) OpenFor(ctx context.Context, file Node, how Access, by Program) (File, error) {
	if file.Kind != wire.File {
		return nil, wire.Errorf(wire.CodeBadRequest, "%q is a folder", file.Path)
	}
	if how.Size != nil {
		var cancel context.CancelFunc
		ctx, cancel = hurry(ctx)
		defer cancel()
		if *how.Size == 0 {
			how.Size, how.Empty = nil, true
		}
	}
	if err := w.writes.ready(ctx); err != nil {
		return nil, err
	}
	if err := w.writes.whenOver(ctx, w.place(file.Path)); err != nil {
		return nil, err
	}
	h := &handle{volume: w, how: how, by: by, began: time.Now(), node: file, at: w.place(file.Path), isOpening: true}
	var err error
	if how.Write {
		err = w.opensToWrite(ctx, h, file)
	} else {
		err = w.opensToRead(ctx, h, file)
	}
	if err != nil {
		return nil, err
	}
	h.isOpening = false
	return h, nil
}

// opensToRead opens a file whose content is on this computer, or at the server.
func (w *writable) opensToRead(ctx context.Context, h *handle, file Node) error {
	c, at := w.writes, w.place(file.Path)
	hasContent := func(e *edit) bool {
		return e != nil && e.file == file.File && (e.isShown() || e.isVersion(file.Version))
	}
	for range mostRounds {
		if err := c.whenTimed(ctx, at); err != nil {
			return err
		}
		c.mu.Lock()
		e := c.places[at]
		isHere := hasContent(e)
		isOther := e != nil && e.isShown() && e.file != file.File
		c.mu.Unlock()
		if isOther {
			return errOtherFile
		}
		if isHere {
			if ok, err := w.joins(ctx, e, h); ok || err != nil {
				return err
			}
			continue
		}
		plain, is, err := w.plain(ctx, at, file)
		if err != nil {
			return err
		}
		if w.isStale(ctx, at, file) {
			return errOtherFile
		}
		r, err := w.view.open(ctx, plain, false)
		if err != nil {
			return err
		}
		c.mu.Lock()
		if hasContent(c.places[at]) { // a program has written meanwhile, and nobody would tell this one
			c.mu.Unlock()
			go r.Close()
			continue
		}
		defer c.mu.Unlock()
		if h.reader, h.from = r, at; c.readers[file.File] == nil {
			c.readers[file.File] = map[*handle]bool{}
		}
		c.readers[file.File][h] = true
		w.hasOpened(h.by, at, plain, is, r)
		return nil
	}
	return errTooBusy
}

// isStale reports whether a program has named a file that is not at its place any more, and what is there has the same size and the same time. For a moment, the
// system can still believe in the name, and it would keep what is there now as the content of the other one.
func (w *writable) isStale(ctx context.Context, at wire.Location, file Node) bool {
	c := w.writes
	_ = c.lockWith(ctx, folderOf(at))
	defer c.mu.Unlock()
	is, isThere := w.listedAt(at)
	now := w.nodeAt(folderOf(at), "", is)
	return isThere && now.Version == file.Version && now.File != file.File
}

// hasOpened notes which version of a file at the server a program has opened. The caller holds the lock.
func (w *writable) hasOpened(by Program, at wire.Location, file Node, is known, r Reader) {
	if line, isThere := w.listedAt(at); isThere && nodeOf(file.Path, line.Entry, line.said, false).Version == file.Version {
		is = line // it knows whether its time is only that of a list
	}
	if r, ok := r.(*reader); ok && r.known != nil {
		is.Entry = *r.known // which says more
	}
	is.Name = at.Path[strings.LastIndexByte(at.Path, '/')+1:]
	w.writes.pairs.sees(by, at, pair{base: w.writes.baseOf(folderOf(at), is), seen: is.Entry})
}

// Opened implements Noter. What programs open in a volume in which they can only read counts for what they save at the same place, as soon as
// they may do that.
func (v *view) Opened(ctx context.Context, file Node, r Reader, by Program) {
	c := v.common
	c.mu.Lock()
	w := c.writes
	c.mu.Unlock()
	if w == nil {
		return
	}
	at := v.place(file.Path)
	err := w.ready(ctx) // or what the last engine has written down would come after it
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		w.pairs.unseen[at] = time.Now()
		return
	}
	is := known{Entry: wire.Entry{Kind: wire.File, Size: &file.Size, MTime: file.MTime}, said: time.Now()}
	(&writable{view: v, writes: w}).hasOpened(by, at, file, is, r)
}

// plain returns a file as the server shows it. Of what we have sent ourselves, programs see another time and version.
func (w *writable) plain(ctx context.Context, at wire.Location, file Node) (Node, known, error) {
	c := w.writes
	is := known{Entry: wire.Entry{Kind: wire.File, Path: at.Path, Size: &file.Size, MTime: file.MTime}, said: time.Now()}
	folder, name := folderAndName(at)
	err := c.lockWith(ctx, folder)
	defer c.mu.Unlock()
	f, isOurs := c.sent[folder][name]
	if !strings.HasPrefix(file.Version, ours) {
		// It can have only its time from a program, see takesTimes. If the server shows the one before again, it is a file of somebody else.
		now, isThere := w.listedAt(at)
		if isTimed := isOurs && f.text == file.Version && (!isThere || f.isIt(now.Entry)); !isTimed {
			return file, is, nil
		}
	}
	if err != nil {
		return Node{}, is, err
	}
	if !isOurs || f.text != file.Version {
		return Node{}, is, errOtherFile
	}
	is.Entry = entryOf(f.Base)
	n := nodeOf(file.Path, is.Entry, is.said, false)
	return n, is, nil
}

// isRefused returns why nobody can write at a place, or nil.
func (w *writable) isRefused(at wire.Location) error {
	c := w.writes
	c.mu.Lock()
	isEnding := c.isEnding
	c.mu.Unlock()
	if isEnding {
		return errStopping
	}
	return w.with.MayWrite(at)
}

// opensToWrite opens a file that exists.
func (w *writable) opensToWrite(ctx context.Context, h *handle, file Node) error {
	c, at := w.writes, w.place(file.Path)
	if err := w.isRefused(at); err != nil {
		return err
	}
	for range mostRounds {
		if err := c.whenTimed(ctx, at); err != nil {
			return err
		}
		c.mu.Lock()
		e := c.places[at]
		isOther := e != nil && e.isShown() && e.file != file.File
		isJoined := e != nil && (e.isShown() || e.fetch != nil)
		c.mu.Unlock()
		if isOther {
			return errOtherFile
		}
		if isJoined {
			if ok, err := w.joins(ctx, e, h); ok || err != nil {
				return err
			}
			continue
		}
		is, isThere, err := w.looks(ctx, file.Path)
		if err != nil {
			return err
		}
		c.stepping.Lock()                   // whoever begins with the file holds it until everybody can see that
		err = c.lockWith(ctx, folderOf(at)) // or a file that we have sent would look like another one
		var n Node
		if isThere {
			n = w.nodeAt(folderOf(at), pathAbove(file.Path), is)
		}
		e = c.places[at]
		isSame := e != nil && isThere && n.File == e.file && e.isVersion(n.Version)
		isBegun := e != nil && (e.isShown() || e.fetch != nil)
		c.mu.Unlock()
		c.stepping.Unlock()
		switch {
		case err != nil:
			return err
		case isBegun: // by another program meanwhile
			continue
		case e != nil && isSame:
			if ok, err := w.joins(ctx, e, h); ok || err != nil {
				return err
			}
			continue
		case e != nil: // it has nothing to send, and the server has another file by now, or its fetch has just failed
			if err := c.losesPlace(ctx, e); err != nil {
				return err
			}
			continue
		case !isThere:
			return missing(file.Path)
		case n.File != file.File, n.Version != file.Version:
			return errOtherFile
		case is.Size == nil && !w.common.files.Room(folderOf(at)).isEncrypted():
			return wire.Errorf(wire.CodeCannotWrite, "nobody knows the size of %q, so no program can change it here", file.Path)
		case is.Size == nil && !h.how.Empty:
			return wire.Errorf(wire.CodeRemoteError, "%q is damaged: no encrypted file has its size, so a program can only write all of it anew", file.Path)
		}
		if err := w.mayReplace(ctx, file.Path); err != nil {
			return err
		}
		ok, err := w.begins(ctx, h, n, is, true)
		if ok || err != nil {
			return err
		}
	}
	return errTooBusy
}

func pathAbove(path string) string {
	above, _ := split(path)
	return above
}

// losesPlace takes the row of an edit away of which nothing is left to send. Whoever has it open goes on with its content.
func (w *writes) losesPlace(ctx context.Context, e *edit) error {
	w.mu.Lock()
	n, at := e.row.N, e.row.At
	w.mu.Unlock()
	return w.whenKnown(ctx, func() error {
		return w.step(func(tx *sql.Tx) (_, gone []int64, err error) {
			// While a program gives it another name, the server has nothing here, and the file goes along with everybody who has it open.
			if err := w.with.Steps.Busy(tx, at, true); err != nil {
				return nil, nil, err
			}
			if c, err := changes.Get(tx, n); err == nil && c.At != at {
				return nil, nil, cmp.Or(w.hasLeft(at, time.Now()), error(errOtherFile)) // whoever looks again before memory knows that would find it here
			}
			gone, err = changes.Left(tx, n)
			return []int64{n}, gone, err
		}, func() { e.isReplaced = true })
	})
}

// begins writes down that a program wants to write a file, before it has it. is is what the server has there, or has nothing if not isThere.
// false: another program was faster.
func (w *writable) begins(ctx context.Context, h *handle, n Node, is known, isThere bool) (bool, error) {
	c, at := w.writes, w.place(n.Path)
	ignoreCase, err := w.with.Steps.IgnoresCase(ctx, at)
	if err != nil {
		return false, err
	}
	_, name := split(n.Path)
	how := changes.New{Volume: w.volume, At: at, IgnoreCase: ignoreCase, File: n.File, IsKept: w.with.IsKept(name),
		Fetch: !h.how.Empty, Empty: h.how.Empty}
	c.mu.Lock()
	var server *changes.Base
	if isThere {
		server = new(c.baseOf(folderOf(at), is))
	}
	if how.Base = server; h.how.Empty {
		how.Base = c.baseFor(h.by, at, server)
	}
	c.mu.Unlock()
	switch {
	case !w.with.KnowsModes(at): // what the program says does not go along, so nobody sees it either
		n.Mode = 0
	case isThere:
		how.Mode = changes.NewMode(n.Mode, changes.ModeBase)
	default:
		how.Mode = changes.NewMode(n.Mode, changes.ModeMade)
	}
	if how.IsKept {
		server = nil
	}
	var row changes.Change
	err = c.whenKnown(ctx, func() error {
		c.stepping.Lock()
		c.mu.Lock()
		hasChanged := c.hasChanged(at, is, isThere)
		c.mu.Unlock()
		if hasChanged {
			c.stepping.Unlock()
			return errFaster
		}
		err := c.steps(func(tx *sql.Tx) (_, _ []int64, err error) {
			how.Neighbours = w.neighbours(at) // only here, see renames
			if err = cmp.Or(w.with.Steps.Busy(tx, at, true), c.hasLeft(at, h.began)); err == nil {
				row, err = changes.Begin(tx, how)
			}
			return []int64{row.N}, nil, err
		}, nil)
		if err != nil {
			c.stepping.Unlock()
		}
		return err
	})
	if errors.Is(err, errFaster) {
		return false, nil
	}
	if err != nil {
		c.mu.Lock()
		isBegun := c.places[at] != nil
		c.mu.Unlock()
		if wire.CodeOf(err) == wire.CodeExists && isBegun {
			return false, nil
		}
		return false, err
	}
	c.mu.Lock()
	e := c.edits[row.N]
	e.size, e.at, e.text, e.isWeak, e.base, e.mode = n.Size, n.MTime, n.Version, n.IsWeak, server, n.Mode
	h.edit, e.handles[h] = e, true
	f := &fetch{job: newJob()}
	if e.fetch = f; how.Fetch {
		c.contents[row.Fetched] = e // from the beginning, because another file can take its place before all of it is there
	}
	c.mu.Unlock()
	c.stepping.Unlock()
	if how.Fetch {
		go w.fetches(e, f, h, row, n)
		err = w.awaits(ctx, f)
	} else {
		err = h.changes(ctx, true, func(f spool.File) error { return f.Truncate(0) })
		c.mu.Lock()
		if e.fetch = nil; err != nil {
			f.err = errFaster // whoever waits for the file can have more luck
		}
		f.ends()
		c.mu.Unlock()
	}
	if h.isTooLate(err) {
		return false, nil
	}
	if err != nil {
		h.fails()
		return true, err
	}
	if !isThere { // An empty new file is whole as it is. Whoever has only made it must not hold back what others save there.
		c.mu.Lock()
		defer c.mu.Unlock()
		if _, isWriter := e.writers[h]; isWriter {
			e.writers[h] = true
		}
	}
	return true, nil
}

// fetch is the content of a file on its way from the server, or an empty one that is just being made. Until its end, there is a row and no file.
type fetch struct {
	job
	err error
}

func (w *writable) awaits(ctx context.Context, f *fetch) error {
	c := w.writes
	c.mu.Lock()
	refused := c.join(&f.job)
	c.mu.Unlock()
	if err := c.wait(ctx, &f.job, refused); err != nil {
		return err
	}
	return f.err
}

// fetchPart is how much of a file is fetched at once.
const fetchPart = 1 << 20

// fetches gets the content of a file for the first program that wants to write it, as long as one waits for it. h is its open file.
func (w *writable) fetches(e *edit, f *fetch, h *handle, row changes.Change, n Node) {
	c := w.writes
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-f.nobody:
			cancel()
		case <-ctx.Done():
		}
	}()
	number, size := row.Fetched, n.Size
	if h.how.Size != nil {
		size = min(size, *h.how.Size)
	}
	to, hash, err := w.fetched(ctx, e, number, n, size)
	if err == nil {
		err = w.isStill(ctx, e, n)
	}
	e.turn <- struct{}{} // only here, because nobody may wait for a server to get it
	defer e.free()
	c.mu.Lock()
	isLeft := len(e.handles) == 0 && !e.isPlaced // otherwise the last one who leaves tidies up
	if err == nil && h.how.Size != nil && h.isClosed {
		err = errOtherFile // whoever wants to cut the file has given up, and the others who wait want all of it
	}
	c.mu.Unlock()
	if to != nil {
		if e.puts(to, number); err != nil || isLeft {
			e.puts(nil, 0)
			c.deletes([]int64{number})
		}
	}
	c.mu.Lock()
	if to == nil && c.contents[number] == e {
		delete(c.contents, number)
	}
	if err == nil && size == n.Size {
		if e.base != nil && e.base.Version != 0 && e.base.SHA256 != "" && e.base.SHA256 != hash {
			e.base = &changes.Base{Size: e.base.Size, MTime: e.base.MTime, IsWeak: true} // somebody has saved right after us, with the same size
		} else if e.base != nil {
			e.base = new(*e.base)
		}
		if e.base != nil {
			e.base.SHA256 = hash
		}
	}
	c.mu.Unlock()
	if err == nil && h.how.Size != nil && !isLeft { // before anybody else can have the file, because perhaps not all of it is there
		err = e.write(ctx, h, false, func(f spool.File) error { return f.Truncate(*h.how.Size) })
		c.mu.Lock()
		isUntouched := err != nil && e.isPlaced && e.row.Next == 0
		c.mu.Unlock()
		if isUntouched {
			e.puts(nil, 0)
			c.deletes([]int64{number})
		}
	}
	if err == nil && !isLeft {
		c.attaches(e) // before anybody writes
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e.fetch, f.err = nil, err
	f.ends()
}

// fetched copies a file from the server into the spool, or as much of its beginning as somebody needs. Also after an error, it returns the
// file if there is one.
func (w *writable) fetched(ctx context.Context, e *edit, number int64, n Node, size int64) (to spool.File, hash string, err error) {
	c := w.writes
	err = c.withRoom(func() (err error) {
		to, err = w.with.Spool.Make(number)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	// All of its room at once: if the file does not fit, that is an error before anything of it is fetched.
	if err = c.withRoom(func() error { return to.Truncate(size) }); err != nil {
		return to, "", err
	}
	var r Reader
	var at wire.Location
	was := ""
	sum := sha256.New()
	part := make([]byte, min(fetchPart, size))
	for off := int64(0); err == nil && (r == nil || off < size); {
		if r == nil {
			was = w.versionAt(ctx, e, n)
			r, at, err = w.opensPlace(ctx, e, n)
		} else {
			var m int
			m, err = r.ReadAt(ctx, part[:min(int64(len(part)), size-off)], off)
			if err == io.EOF && off+int64(m) == n.Size {
				err = nil
			}
			if err == nil {
				sum.Write(part[:m])
				err = c.withRoom(func() error {
					_, err := to.WriteAt(part[:m], off)
					return err
				})
				off += int64(m)
			}
		}
		if code := wire.CodeOf(err); err != nil && (code == wire.CodeChanged || code == wire.CodePathNotFound) && (c.placeOf(e) != at || w.versionAt(ctx, e, n) != was) {
			if r != nil {
				r.Close()
			}
			r, err = nil, nil // a program has given it another name or another time meanwhile, and there it goes on
		}
	}
	if r != nil {
		r.Close()
	}
	if err == nil && n.MTime != nil {
		err = to.SetTime(*n.MTime)
	}
	return to, hex.EncodeToString(sum.Sum(nil)), err
}

// placeOf is where a file has to be looked for that is being fetched. A program can give it another name meanwhile.
func (w *writes) placeOf(e *edit) wire.Location {
	w.mu.Lock()
	defer w.mu.Unlock()
	return e.row.At
}

// versionAt is the version that the server shows for the file with which an edit has begun. It is another one when a program has given it another time.
func (w *writable) versionAt(ctx context.Context, e *edit, n Node) string {
	at := w.writes.placeOf(e)
	_ = w.writes.whenTimed(ctx, at)
	plain, _, _ := w.plain(ctx, at, n)
	return plain.Version
}

// opensPlace opens the version of a file that an edit has begun with, and returns where that was.
func (w *writable) opensPlace(ctx context.Context, e *edit, n Node) (Reader, wire.Location, error) {
	at := w.writes.placeOf(e)
	path, isInside := w.inside(at)
	if !isInside {
		return nil, at, errOtherFile // nobody can ask through this volume any more
	}
	n.Path = path
	plain, _, err := w.plain(ctx, at, n)
	if err != nil {
		return nil, at, err
	}
	// What a program changes goes to the server. So it is what the server has now, and never what a stream from before has in store: somebody else can
	// have put another file there since, with the same size and time.
	r, err := w.view.open(ctx, plain, true)
	if err != nil {
		return nil, at, err
	}
	return r, at, nil
}

// isStill returns changed if the server has another file by now than the one that was fetched. Somebody can write into it meanwhile, and then
// the start of what has come is the old version, and the rest the new one.
func (w *writable) isStill(ctx context.Context, e *edit, n Node) error {
	c := w.writes
	for range mostRounds {
		at := c.placeOf(e)
		path, isInside := w.inside(at)
		if !isInside {
			return errOtherFile // nobody can ask through this volume any more
		}
		is, isThere, err := w.looks(ctx, path)
		if err != nil {
			return err
		}
		err = c.lockWith(ctx, folderOf(at)) // as in opensToWrite
		hasMoved := e.row.At != at
		now := w.nodeAt(folderOf(at), pathAbove(path), is)
		c.mu.Unlock()
		switch {
		case hasMoved:
			continue
		case err != nil:
			return err
		case !isThere || now.Version != n.Version:
			return errOtherFile
		}
		return nil
	}
	return errTooBusy
}

// isName returns ErrName for a name that programs would not see here.
func isName(folder, name string) error {
	if !isUsable(name) || isHidden(folder, name, wire.File) || isHidden(folder, name, wire.Folder) {
		return ErrName
	}
	return nil
}

// isFreeName returns exists if a folder has a name in another spelling, and the server takes both for one.
func (w *writable) isFreeName(ctx context.Context, folder Node, name, except string) error {
	l, err := w.linesFor(ctx, folder, name)
	if err != nil {
		return err
	}
	other := w.spelled(folder, l, name, except)
	if other == "" {
		return nil
	}
	ignoreCase, err := w.with.Steps.IgnoresCase(ctx, w.place(join(folder.Path, name)))
	if err != nil {
		return err
	}
	if ignoreCase || names.Key(other, false) == names.Key(name, false) {
		return wire.Errorf(wire.CodeExists, "the folder has %q already, which can be the same name for the server", other)
	}
	return nil
}

// Create implements Writable.
func (w *writable) Create(ctx context.Context, folder Node, name string, how Access, by Program) (File, error) {
	ctx, cancel := hurry(ctx)
	defer cancel()
	c, began := w.writes, time.Now()
	if err := isName(folder.Path, name); err != nil {
		return nil, err
	}
	if err := c.ready(ctx); err != nil {
		return nil, err
	}
	written, err := w.nameOf(ctx, folder, name)
	if err != nil {
		return nil, err
	}
	path := join(folder.Path, written)
	at := w.place(path)
	if err := w.isRefused(at); err != nil {
		return nil, err
	}
	for range mostRounds {
		n, err := w.Look(ctx, folder, name)
		isThere := err == nil
		if err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
			return nil, err
		}
		var is known
		if !isThere && !w.with.IsKept(name) { // whatever the server has with a name that stays here, this is another file
			if err := w.isFreeName(ctx, folder, written, ""); err != nil {
				return nil, err
			}
			if is, isThere, err = w.looks(ctx, path); err != nil {
				return nil, err
			}
			if isThere {
				c.mu.Lock()
				n = w.nodeAt(folderOf(at), folder.Path, is)
				c.mu.Unlock()
			} else if is.isHidden {
				if err := w.mayReplace(ctx, path); err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
					return nil, err
				}
			}
		}
		if isThere {
			if how.IsNew || n.Kind != wire.File {
				return nil, wire.Errorf(wire.CodeExists, "%q exists", path)
			}
			return nil, errOtherFile // to fetch it can take minutes, and the kernel locks the folder; it looks again, and opens it without that
		}
		c.mu.Lock()
		e := c.places[at]
		c.mu.Unlock()
		if e != nil { // a file that somebody else has deleted while a program has it open here
			if err := c.losesPlace(ctx, e); err != nil {
				return nil, err
			}
			continue
		}
		how := how
		how.Empty, how.Write = true, true // also for a program that only wants to read or to lock it, as flock
		h := &handle{volume: w, how: how, by: by, began: began, at: at, isOpening: true}
		h.node = Node{Path: path, File: ownFile(fileOf(path, wire.File, "")), Kind: wire.File, MTime: new(time.Now()), Version: ours, Mode: how.Mode}
		if ok, err := w.begins(ctx, h, h.node, is, false); err != nil {
			return nil, err
		} else if ok {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.hasMade(by, at, wire.File)
			h.isOpening = false
			return h, nil
		}
	}
	return nil, errTooBusy
}

// MakeFolder implements Writable.
func (w *writable) MakeFolder(ctx context.Context, folder Node, name string, mode fs.FileMode, by Program) (Node, error) {
	ctx, cancel := hurry(ctx)
	defer cancel()
	c, began := w.writes, time.Now()
	if err := isName(folder.Path, name); err != nil {
		return Node{}, err
	}
	if err := c.ready(ctx); err != nil {
		return Node{}, err
	}
	written, err := w.nameOf(ctx, folder, name)
	if err != nil {
		return Node{}, err
	}
	path := join(folder.Path, written)
	at := w.place(path)
	if err := w.isRefused(at); err != nil {
		return Node{}, err
	}
	_, err = w.Look(ctx, folder, name)
	if err == nil {
		return Node{}, wire.Errorf(wire.CodeExists, "%q exists", path)
	}
	if wire.CodeOf(err) != wire.CodePathNotFound {
		return Node{}, err
	}
	if err := w.isFreeName(ctx, folder, written, ""); err != nil {
		return Node{}, err
	}
	is, isThere, err := w.looks(ctx, path)
	if err != nil {
		return Node{}, err
	}
	if isThere {
		return Node{}, wire.Errorf(wire.CodeExists, "%q exists", path)
	}
	// From here on nobody begins anything with this name, and what has got it since the look counts.
	what, step := c.leaves(thing{Thing: changes.Thing{At: at}})
	defer step.done()
	err = c.whenKnown(ctx, func() error {
		c.stepping.Lock()
		defer c.stepping.Unlock()
		if err := c.hasLeft(at, began); err != nil {
			return err
		}
		c.mu.Lock()
		e := c.places[at]
		isTaken := e != nil && e.isShown() || c.hasChanged(at, is, false)
		c.mu.Unlock()
		if isTaken {
			return wire.Errorf(wire.CodeExists, "%q exists", path)
		}
		what.Leaves()
		return nil
	})
	if err != nil {
		return Node{}, err
	}
	if err := w.with.Steps.MakeFolder(ctx, at); err != nil {
		return Node{}, err
	}
	var refused error
	if made := changes.NewMode(mode, changes.ModeMade); made.Shuts() {
		var now fs.FileMode
		if now, refused = w.with.Steps.SetMode(ctx, at, wire.Folder, *made); errors.Is(refused, errors.ErrUnsupported) {
			refused = nil
		}
		is.Mode = uint32(now)
	}
	is.Entry = wire.Entry{Name: is.Name, Path: at.Path, Kind: wire.Folder, MTime: new(time.Now()), Mode: is.Mode}
	is.said = time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgetsBelow(at, true, time.Now())
	c.notes(at, own{entry: is.Entry, at: is.said})
	c.hasMade(by, at, wire.Folder)
	return w.nodeAt(folderOf(at), folder.Path, is), refused
}

// thing is what a program wants to delete or to rename.
type thing struct {
	changes.Thing
	node Node
	edit *edit // whose place it is, or nil
	// isFromList says that the program has seen nothing of it, so only the list counts.
	isFromList bool
}

// thingAt finds out what a program means with a name: the file that it has last opened or saved there. changed: the server has another one.
// If it insists, it means what is there.
func (w *writable) thingAt(ctx context.Context, folder Node, name string, by Program, insists bool) (thing, error) {
	c := w.writes
	n, err := w.Look(ctx, folder, name)
	if err != nil {
		return thing{}, err
	}
	is := thing{Thing: changes.Thing{At: w.place(n.Path)}, node: n}
	dir, own := folderAndName(is.At)
	c.mu.Lock()
	if e := c.places[is.At]; e != nil && e.isOnlyHere() { // and nobody has to wait for a server that has never seen it
		defer c.mu.Unlock()
		is.edit, is.Change = e, e.row.N
		return is, nil
	}
	c.mu.Unlock()
	l, listErr := w.linesFor(ctx, folder, name)
	c.mu.Lock()
	defer c.mu.Unlock()
	is.edit = c.places[is.At]
	hasChange := is.edit != nil && is.edit.isShown()
	if e := is.edit; hasChange {
		if is.Change = e.row.N; e.isOnlyHere() {
			return is, nil
		}
		is.Sent = e.row.Base.Version
		if b := *e.row.Base; !b.Unknown && !insists {
			if f, isOurs := c.sent[dir][own]; isOurs && f.Base.Version == b.Version {
				b = f.Base
			}
			is.Seen = new(entryOf(b))
			if at, isThere := c.at(dir, l, name, own); isThere && at.Kind == wire.File { // and not that of the change, which is for what is not there yet
				is.Seen.Mode = at.Mode
			}
			return is, nil
		}
	}
	if listErr != nil {
		return is, listErr
	}
	at, isThere := c.at(dir, l, name, own)
	switch {
	case !isThere && hasChange:
		return is, nil // only the change is left
	case !isThere:
		return is, missing(name)
	case hasChange && !insists: // its base is unknown, so nobody can say that the program has ever seen this file
		return is, errOtherFile
	}
	is.Seen, is.isFromList = &at.Entry, true
	if n.Kind == wire.Folder {
		is.Seen = &wire.Entry{Name: own, Path: is.At.Path, Kind: wire.Folder} // its time changes with everything in it
		return is, nil
	}
	if p := c.pairs.of(by, is.At); p != nil && !insists {
		if is.isFromList = p.isIt(c.baseOf(dir, at)); !is.isFromList {
			if p.base.Version != 0 || p.base.Unknown {
				return is, errOtherFile
			}
			is.Seen = new(p.seen) // the list can be out of date
		}
	}
	return is, nil
}

// goes makes a step with something that a program has named. If only the list has said what is there, and that is out of date, it looks and
// tries once more.
func (w *writable) goes(ctx context.Context, folder Node, name string, by Program, insists bool, do func(is thing) error) (thing, error) {
	var last thing
	for round := 0; ; round++ {
		is, err := w.thingAt(ctx, folder, name, by, insists)
		if wire.CodeOf(err) == wire.CodePathNotFound && err != nil && round > 0 && round < mostRounds {
			// A new version can have got its name after the last look has found nothing, and the queue tells of that later.
			time.Sleep(10 * time.Millisecond) // or an answer from the same moment as before would do
			if _, isThere, lookErr := w.looks(ctx, last.node.Path); lookErr != nil {
				return is, lookErr
			} else if isThere {
				continue
			}
		}
		if err != nil {
			return is, err
		}
		last = is
		err = do(is)
		if code := wire.CodeOf(err); err != nil && (code == wire.CodeChanged || code == wire.CodePathNotFound) {
			if round < mostRounds && w.writes.isSent(ctx, is) {
				continue
			}
			_, isThere, lookErr := w.looks(ctx, is.node.Path)
			if lookErr != nil && code == wire.CodePathNotFound {
				return is, lookErr // nobody can say that it is not there
			}
			if lookErr == nil && isThere && code == wire.CodePathNotFound && round < mostRounds {
				continue // it was gone for a moment, as between the two renames with which the queue gives a new version its name
			}
			// The queue can also be at the next version of the change each time.
			if lookErr == nil && (round == 0 && is.isFromList || round < mostRounds && !isThere && is.Change != 0) {
				if !isThere && is.Change != 0 { // the server has nothing any more, so it is only about the change
					is.Seen = nil
					if err = do(is); err == nil || wire.CodeOf(err) != wire.CodeChanged || !w.writes.isSent(ctx, is) {
						return is, err
					}
				}
				continue
			}
		}
		return is, err
	}
}

// isSent reports whether the queue has sent the change of a thing since somebody has looked at that. Then the program means what the server
// has from us by now, and not the version before.
func (w *writes) isSent(ctx context.Context, is thing) bool {
	if is.Change == 0 || w.reads(ctx, is.Change) != nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.edits[is.Change]
	return e == nil || e.row.Base != nil && e.row.Base.Version != is.Sent
}

// Remove implements Writable.
func (w *writable) Remove(ctx context.Context, folder Node, name string, by Program) error {
	ctx, cancel := hurry(ctx)
	defer cancel()
	c := w.writes
	if err := c.ready(ctx); err != nil {
		return err
	}
	written, err := w.nameOf(ctx, folder, name)
	if err != nil {
		return err
	}
	at := w.place(join(folder.Path, written))
	if err := w.isRefused(at); err != nil {
		return err
	}
	c.mu.Lock()
	insists := c.pairs.insists(by, at)
	c.mu.Unlock()
	step := &leaving{}
	defer func() { step.done() }()
	is, err := w.goes(ctx, folder, name, by, insists, func(is thing) error {
		if is.node.Kind != wire.File {
			return wire.Errorf(wire.CodeBadRequest, "%q is a folder", is.node.Path)
		}
		if err := w.mayTake(ctx, is.node.Path, "", is.Seen != nil, by); err != nil {
			return err
		}
		step.done() // of the last try
		var what changes.Thing
		what, step = c.leaves(is)
		c.deletesOne(is.edit, 1)
		err := w.with.Steps.Trash(ctx, w.volume, what)
		if err != nil {
			c.deletesOne(is.edit, -1)
			return err
		}
		step.inTurn(ctx)
		return nil
	})
	c.mu.Lock()
	if key := c.madeBy(by, at); err == nil {
		delete(c.made, key)
		delete(c.pairs.warned, key) // the next file with this name is another one
	} else if wire.CodeOf(err) == wire.CodeChanged {
		delete(c.made, key) // that was another file
		c.pairs.warns(by, at)
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.isDeleted(is, step)
	return nil
}

// isDeleted puts a deletion into memory. Whoever has the file open goes on without a name.
func (w *writes) isDeleted(is thing, step *leaving) {
	w.hasGone(is, nil, nil)
	w.mu.Lock()
	defer w.mu.Unlock()
	if e := is.edit; e != nil {
		e.isNameless = e.isNameless || !e.isPlaced
		e.going--
	}
	w.goesAway(is.At, time.Now())
	if is.node.Kind == wire.Folder {
		w.removes(is.At, step.id)
	} else {
		w.vacates(is.At, time.Now())
	}
}

// deletesOne says that one more program deletes the file of an edit, which can be nil, or with -1 that one could not.
func (w *writes) deletesOne(e *edit, more int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e != nil {
		e.going += more
	}
}

// hasGone puts the result of a step for a program into memory. The queue tells of it too, but perhaps later. That holds also if the program
// has seen only a change there, because that can have been sent before the step. But for a name that stays on this computer, it says nothing
// about the server. first is called with the lock of Common in the same moment, and can be nil.
func (w *writes) hasGone(is thing, came map[wire.Location]wire.Entry, first func()) {
	news := changes.News{Came: came, When: time.Now()}
	if _, name := split(is.At.Path); is.Seen != nil || !w.with.IsKept(name) {
		news.Gone = []wire.Location{is.At}
	}
	w.mu.Lock()
	for _, e := range w.edits {
		_, isOver := came[e.row.At]
		if isOver || e.row.At.Connection == is.At.Connection && isIn(e.row.At.Path, is.At.Path) {
			news.Changes = append(news.Changes, e.row.N)
		}
	}
	w.mu.Unlock()
	if is.node.Kind == wire.Folder {
		w.mu.Lock()
		w.forgetsBelow(is.At, true, time.Now())
		w.mu.Unlock()
	}
	_ = w.follows(&news, first) // for the program it has happened all the same
}

// RemoveFolder implements Writable.
func (w *writable) RemoveFolder(ctx context.Context, folder Node, name string, by Program) error {
	ctx, cancel := hurry(ctx)
	defer cancel()
	c := w.writes
	if err := c.ready(ctx); err != nil {
		return err
	}
	n, err := w.Look(ctx, folder, name)
	if err != nil {
		return err
	}
	at := w.place(n.Path)
	if err := w.isRefused(at); err != nil {
		return err
	}
	c.mu.Lock()
	_, isOwn := c.made[c.madeBy(by, at)] // and it goes only if nothing is in it, whoever has put that there
	c.mu.Unlock()
	if !isOwn {
		if err := w.mayTake(ctx, n.Path, "", true, by); err != nil {
			return err
		}
	}
	l, err := w.anew(ctx, n, "", "")
	if err != nil {
		return err
	}
	c.mu.Lock()
	hasBelow := c.hasBelow(at)
	c.mu.Unlock()
	switch {
	case l.isLost() != nil:
		return l.isLost()
	case hasBelow, l.hasOthers, len(w.over(n, l)) > 0:
		return ErrNotEmpty
	}
	is := thing{Thing: changes.Thing{At: at, Seen: &wire.Entry{Name: n.Path[strings.LastIndexByte(n.Path, '/')+1:], Path: at.Path, Kind: wire.Folder}}, node: n}
	what, step := c.leaves(is)
	defer step.done()
	if err := w.with.Steps.Trash(ctx, w.volume, what); err != nil {
		return err
	}
	step.inTurn(ctx)
	c.mu.Lock()
	c.unmakes(at)
	c.mu.Unlock()
	c.isDeleted(is, step)
	return nil
}

// Rename implements Writable.
func (w *writable) Rename(ctx context.Context, folder Node, name string, to Node, newName string, isNew bool, by Program) error {
	ctx, cancel := hurry(ctx)
	defer cancel()
	c, began := w.writes, time.Now()
	if err := isName(to.Path, newName); err != nil {
		return err
	}
	if err := c.ready(ctx); err != nil {
		return err
	}
	written, err := w.nameOf(ctx, to, newName)
	if err != nil {
		return err
	}
	path := join(to.Path, written)
	target := w.place(path)
	if err := w.isRefused(target); err != nil {
		return err
	}
	// As in SetTime, and from one round to the next: over a slow server the queue would begin again before this has its turn.
	free, was := func() {}, ""
	defer func() { free() }()
	isOutOfDate := false
	for range mostRounds {
		n, err := w.Look(ctx, folder, name)
		if wire.CodeOf(err) == wire.CodePathNotFound && err != nil && was != "" {
			// It was there a moment ago. It can have got its name at the server since the last list, and the queue tells of that later.
			if _, isThere, lookErr := w.looks(ctx, was); lookErr != nil {
				err = lookErr
			} else if isThere {
				n, err = w.Look(ctx, folder, name)
			}
		}
		if err != nil {
			return err
		}
		was = n.Path
		if n.Path == path {
			return nil
		}
		at := w.place(n.Path)
		if err := w.isRefused(at); err != nil { // to take something away is a change too
			return err
		}
		isKept := w.with.IsKept(newName) && n.Kind == wire.File
		if isKept && !w.with.IsKept(name) {
			return ErrElsewhere
		}
		old, err := w.Look(ctx, to, newName)
		isTaken := err == nil
		if err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
			return err
		}
		if isTaken && (isNew || old.Kind != wire.File || n.Kind != wire.File) {
			return wire.Errorf(wire.CodeExists, "%q exists", path)
		}
		if !isTaken {
			except := ""
			if above, own := split(n.Path); above == to.Path {
				except = own
			}
			if err := w.isFreeName(ctx, to, written, except); err != nil {
				return err
			}
		}
		c.mu.Lock()
		e := c.places[at]
		isOnlyHere, number := e != nil && e.isShown() && e.row.Base == nil, int64(0)
		if isOnlyHere {
			number = e.row.N
		}
		replaced := int64(0)
		if other := c.places[target]; other != nil && other.isShown() {
			replaced = other.row.N
		}
		c.mu.Unlock()
		if !isOnlyHere {
			if isTaken {
				return w.moves(ctx, folder, name, at, target, by, began, func() (thing, bool, error) { return w.replaced(ctx, to, newName, path, by) })
			}
			if err = w.vacates(ctx, path); err == nil {
				err = w.moves(ctx, folder, name, at, target, by, began, nil)
			}
			if err == nil || isNew || isOutOfDate || wire.CodeOf(err) != wire.CodeExists {
				return err
			}
			isOutOfDate = true // somebody has put a file there that the list did not have
			if _, isThere, lookErr := w.looks(ctx, path); lookErr != nil || !isThere {
				return err
			}
			continue
		}
		last := free
		free = w.holds(number, replaced)
		last()
		again := false
		if err = w.mayTake(ctx, n.Path, path, false, by); err == nil {
			again, err = w.renames(ctx, e, at, target, isKept, isNew, by, began)
		}
		if err != nil || !again {
			return err
		}
	}
	return errTooBusy
}

// holds is Steps.Hold for several changes. 0 is none.
func (w *writable) holds(some ...int64) (free func()) {
	var all []func()
	for _, change := range some {
		if change != 0 {
			all = append(all, w.with.Steps.Hold(change))
		}
	}
	return func() {
		for _, free := range all {
			free()
		}
	}
}

// vacates makes room for a rename: programs can still have files open at the new place or below it that are gone at the server, and with their
// rows there, a change would stay under its old name.
func (w *writable) vacates(ctx context.Context, path string) error {
	c, to := w.writes, w.place(path)
	c.mu.Lock()
	var idle []*edit
	for _, e := range c.edits {
		if !e.isShown() && e.row.At.Connection == to.Connection && isIn(e.row.At.Path, to.Path) {
			idle = append(idle, e)
		}
	}
	c.mu.Unlock()
	if len(idle) == 0 {
		return nil
	}
	if _, isThere, err := w.looks(ctx, path); err != nil {
		return err
	} else if isThere { // and the list was out of date
		return wire.Errorf(wire.CodeExists, "%q exists", path)
	}
	for _, e := range idle {
		if err := c.losesPlace(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

// renames gives a change another place that the server has never seen. at is where the program has found it.
func (w *writable) renames(ctx context.Context, e *edit, at, to wire.Location, isKept, isNew bool, by Program, began time.Time) (again bool, err error) {
	c := w.writes
	path, _ := w.inside(to)
	if err := c.whenOver(ctx, to); err != nil { // or the file that is just leaving would be what this one replaces
		return false, err
	}
	c.mu.Lock()
	n := e.row.N
	other := c.places[to]
	hasOther := other != nil && other.isShown()
	c.mu.Unlock()
	how := changes.New{Volume: w.volume, At: to, IsKept: isKept}
	hasChanged := func() bool { return false }
	stays := func() (file, version string) { return c.staysAt(to) }
	if !hasOther && !isKept {
		is, isThere, err := w.looks(ctx, path)
		if err != nil {
			return false, err
		}
		hasChanged = func() bool { return c.hasChanged(to, is, isThere) }
		if isThere && (isNew || is.Kind != wire.File) {
			return false, wire.Errorf(wire.CodeExists, "%q exists", path)
		}
		if isThere || is.isHidden {
			if err := w.mayReplace(ctx, path); err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
				return false, err
			} else if err != nil && isThere {
				return true, nil // another program has just taken it away
			}
		}
		if isThere {
			c.mu.Lock()
			how.Base = c.baseFor(by, to, new(c.baseOf(folderOf(to), is)))
			c.mu.Unlock()
			how.Mode = changes.NewMode(fs.FileMode(is.Mode), changes.ModeBase)
			stays = func() (file, version string) {
				n := w.nodeAt(folderOf(to), "", is)
				return n.File, n.Version
			}
		}
	}
	if how.IgnoreCase, err = w.with.Steps.IgnoresCase(ctx, to); err != nil {
		return false, err
	}
	// From here on nobody begins anything at the new place, or that would be gone without a word.
	c.stepping.Lock()
	c.mu.Lock()
	var replaced, idle int64 // idle is one of which nothing is left to send, although programs have it open
	if other = c.places[to]; other != nil && other != e {
		if replaced = other.row.N; !other.isShown() {
			replaced, idle = 0, replaced
		}
	}
	isOther := (replaced != 0) != hasOther || replaced == 0 && hasChanged()
	c.mu.Unlock()
	if isOther || replaced != 0 && isNew {
		c.stepping.Unlock()
		return true, nil
	}
	var faster int64
	err = c.steps(func(tx *sql.Tx) (touched, gone []int64, err error) {
		for _, place := range []wire.Location{at, to} {
			if err := w.with.Steps.Busy(tx, place, true); err != nil {
				return nil, nil, err
			}
		}
		if err := c.hasLeft(to, began); err != nil {
			return nil, nil, err
		}
		// Only here: if a step takes one of them away before this is written down, nobody takes it off again, and the file waits for it for ever.
		how.Neighbours = w.neighbours(to)
		// Somebody can have given one of them another place since: a second program, or people in the list of what was not sent.
		if faster, err = hasOtherPlace(tx, n, at, to, replaced, idle); err != nil || faster != 0 {
			return nil, nil, cmp.Or(err, errFaster)
		}
		if touched = []int64{n}; replaced != 0 {
			touched = append(touched, replaced)
		}
		var left []int64
		if idle != 0 { // together with the rename: without that, programs go on with their file
			touched = append(touched, idle)
			if left, err = changes.Left(tx, idle); err != nil {
				return nil, nil, err
			}
		}
		gone, err = changes.Rename(tx, n, how, time.Now())
		return touched, append(gone, left...), err
	}, func() {
		if replaced != 0 || idle != 0 {
			other.isReplaced = true // it is not deleted: whoever writes to it gets a file of another name
		}
	})
	c.stepping.Unlock()
	switch {
	case errors.Is(err, changes.ErrSending):
		for _, change := range []int64{n, replaced} {
			if change != 0 {
				if err := w.with.Steps.Stop(ctx, change); err != nil {
					return false, err
				}
			}
		}
		return true, c.reads(ctx, n)
	case errors.Is(err, errLeaving):
		return true, c.whenKnown(ctx, func() error { return c.hasLeft(to, began) })
	case errors.Is(err, errFaster):
		return true, c.reads(ctx, faster)
	case errors.Is(err, changes.ErrSeen), err != nil && wire.CodeOf(err) == wire.CodeNotFound:
		return true, c.reads(ctx, n) // it was sent meanwhile
	case err != nil:
		return false, err
	}
	c.mu.Lock()
	file, version := stays()
	c.goesAway(to, time.Time{})
	c.goAlong(at, to)
	c.carries(at, to, file, version) // not of the change, which has its own, but of what is still there at the server and comes back if nothing is sent
	c.hasMade(by, to, wire.File)
	delete(c.made, c.madeBy(by, at))
	c.pairs.forgets(by, at)
	c.pairs.sees(by, to, pair{base: changes.Base{Version: e.current()}})
	c.mu.Unlock()
	w.with.Steps.Wake()
	return false, nil
}

// hasOtherPlace returns the change that is not where a rename expects it: the one that gets another name is not at its place any more, or the new place
// has another one than replaced and idle, or not even that. 0: all of them are.
func hasOtherPlace(tx *sql.Tx, change int64, at, to wire.Location, replaced, idle int64) (int64, error) {
	if c, err := changes.Get(tx, change); err == nil && c.At != at {
		return change, nil
	}
	c, isThere, err := changes.At(tx, to)
	switch {
	case err != nil || isThere && (c.N == change || c.N == cmp.Or(replaced, idle)):
		return 0, err
	case isThere:
		return c.N, nil
	}
	return replaced, nil // somebody has given it up, so what is at the server counts
}

// goAlong gives open files another place because a program has renamed them, or a folder above them. The caller holds the lock.
func (w *writes) goAlong(from, to wire.Location) {
	for _, e := range w.contents { // also those that have lost their place, but not their folder
		if at := &e.row.At; !e.isPlaced && at.Connection == from.Connection && at.Path != from.Path && isIn(at.Path, from.Path) {
			at.Path = to.Path + at.Path[len(from.Path):]
		}
	}
	w.latesGo(from, to)
	now := time.Now()
	for h := range w.openAt(from) {
		if h.at == from && h.isGone && h.edit == nil { // another file has had its name since, and that is what gets another one
			h.left = cmp.Or(h.left, now)
			continue
		}
		h.at = wire.Location{Connection: to.Connection, Path: to.Path + h.at.Path[len(from.Path):]}
		if h.hasMoved = !h.isGone; h.hasMoved {
			h.named = now
		}
	}
}

// goesAway says that whoever has something at a place open, or something in it, does not find it there any more, whatever comes there next. left is zero
// if another file has taken its place, or is about to. The caller holds the lock.
func (w *writes) goesAway(at wire.Location, left time.Time) {
	for h := range w.openAt(at) {
		if h.left.IsZero() {
			h.left = left
		}
		h.isGone, h.hasMoved = true, false
		w.takes(h.node.File, false)
	}
}

// openAt returns the open files of a place, or below it. The caller holds the lock.
func (w *writes) openAt(at wire.Location) map[*handle]bool {
	all := map[*handle]bool{}
	adds := func(handles map[*handle]bool) {
		for h := range handles {
			if h.at.Connection == at.Connection && isIn(h.at.Path, at.Path) {
				all[h] = true
			}
		}
	}
	for _, handles := range w.readers {
		adds(handles)
	}
	for _, e := range w.edits {
		adds(e.handles)
	}
	for _, e := range w.contents {
		adds(e.handles)
	}
	return all
}

// moves gives something at the server another name. over is nil, or says what has the name now, see over.go.
func (w *writable) moves(ctx context.Context, folder Node, name string, from, to wire.Location, by Program, began time.Time, over func() (thing, bool, error)) error {
	c := w.writes
	c.mu.Lock()
	p := c.pairs.of(by, from)
	isUnknown := p != nil && p.base.Unknown // then it means what is there: nothing goes away with another name
	c.mu.Unlock()
	path, _ := w.inside(to)
	var f sentFile
	isOurs := false
	step, free := &leaving{}, func() {}
	defer func() { step.done(); free() }()
	var old *thing
	try := func(is thing) error {
		step.done() // of the last try, or this one would wait for it at the new place
		if err := w.mayTake(ctx, is.node.Path, path, is.Seen != nil, by); err != nil {
			return err
		}
		isOurs, old = false, nil
		if is.Seen == nil && over != nil { // somebody else has taken it away, or the queue is just giving its next version the name
			if err := w.with.Steps.Stop(ctx, is.Change); err != nil {
				return err
			} else if c.isSent(ctx, is) {
				return errOtherFile
			}
			return wire.Errorf(wire.CodeExists, "%q exists", path)
		} else if is.Seen == nil {
			return w.follow(ctx, is, to, began)
		}
		if over != nil {
			one, isThere, err := over()
			if err != nil {
				return err
			} else if isThere {
				old = &one
			} else if err := w.vacates(ctx, path); err != nil && wire.CodeOf(err) == wire.CodeExists {
				return errFaster // another program is just giving that one another name
			} else if err != nil {
				return err
			}
		}
		if is.Change != 0 || old != nil && old.Change != 0 {
			// A version that is just getting its name would go along, and nobody would say so. The next one has to wait until memory knows of the
			// rename, or that would look newer.
			last := free // of the last try: with a moment between the two, the queue would begin with the next version, as in Rename
			all := []thing{is}
			if old != nil {
				all = append(all, *old)
			}
			free = w.holds(all[0].Change, all[len(all)-1].Change)
			last()
			for _, one := range all {
				if one.Change == 0 {
					continue
				}
				if err := w.with.Steps.Stop(ctx, one.Change); err != nil {
					return err
				}
				if c.isSent(ctx, one) {
					return errOtherFile
				}
			}
		}
		c.mu.Lock() // the queue can tell of the step before this returns, and then nothing is known of the old place any more
		dir, own := folderAndName(is.At)
		f, isOurs = c.sent[dir][own]
		c.mu.Unlock()
		var what changes.Thing
		what, step = c.leaves(is, to)
		if old != nil {
			what.Over = &old.Thing
			if old.Seen != nil {
				step.over = map[wire.Location]*wire.Entry{is.At: is.Seen, to: old.Seen}
			}
			c.isReplacing(to, true)
		}
		if err := w.with.Steps.Move(ctx, w.volume, what, to); err != nil {
			if old != nil {
				step.done()              // from here on, what the server has counts again, or what the queue says of it
				c.isReplacing(to, false) // if it happens all the same, the queue says so, see readsRows
			}
			return err
		}
		step.inTurn(ctx)
		return nil
	}
	is, err := w.goes(ctx, folder, name, by, isUnknown, func(is thing) error {
		for round := 1; ; round++ {
			if round > 1 { // or an answer from the same moment as before would do
				if err := c.waitsAMoment(ctx); err != nil {
					return err
				}
			}
			err := try(is)
			if errors.Is(err, errFaster) && round < mostRounds {
				continue
			} else if errors.Is(err, errFaster) {
				return errTooBusy
			}
			code := wire.CodeOf(err)
			if err == nil || old == nil || code != wire.CodeChanged && code != wire.CodeExists {
				return err
			}
			// If the program has seen nothing of the old file, it means what is there. And if it has seen one of ours, a later version can have been sent.
			isOutOfDate := round == 1 && (old.isFromList && code == wire.CodeChanged || old.Seen == nil)
			if round == mostRounds || !isOutOfDate && !c.isSent(ctx, *old) {
				return err
			}
		}
	})
	if err != nil {
		if over != nil {
			step.done()
			c.mu.Lock()
			c.hasStayed(from, time.Now())
			c.hasStayed(to, time.Now())
			c.mu.Unlock()
		}
		return err
	}
	var came map[wire.Location]wire.Entry
	if is.Seen != nil {
		now := *is.Seen
		if now.Kind == wire.Folder && now.MTime == nil {
			now.MTime = is.node.MTime
		}
		if is.Change == 0 {
			now.Mode = cmp.Or(now.Mode, uint32(is.node.Mode))
		}
		came = map[wire.Location]wire.Entry{to: now}
	}
	c.hasGone(is, came, func() { // all at once, or for a moment the old name would have another number
		if old != nil {
			c.isReplaced(to, f.Base.Version)
		}
		c.goAlong(is.At, to)
		if is.node.Kind == wire.Folder {
			c.carries(is.At, to, step.id, "")
			c.pairs.follows(is.At, to)
			c.unmakes(is.At)
		} else {
			c.carries(is.At, to, is.node.File, is.node.Version)
			// Some programs keep the old file under another name while they save, and delete it afterwards. If nobody knows whether this one has
			// seen what is in it, the deletion must say so.
			isSent := isOurs && is.Seen != nil && f.isIt(*is.Seen)
			isOwn := is.Seen == nil || isSent && f.Base.IsOurs()
			if c.pairs.of(by, is.At) == nil && !isOwn && c.pairs.canHaveLost(by, is.At, is.Seen.MTime) {
				c.pairs.sees(by, is.At, pair{base: changes.Base{Unknown: true}})
			}
			c.hasMade(by, to, wire.File)
			delete(c.made, c.madeBy(by, is.At))
			if is.Seen != nil { // or it is a change, and the queue tells when that is at the server
				now := pair{base: c.baseOf(folderOf(is.At), known{Entry: *is.Seen, said: began}), seen: *is.Seen}
				if now.base.IsWeak = now.base.IsWeak || is.node.IsWeak; isSent {
					now.base = f.Base
				}
				c.pairs.takes(is.At, now)
				c.pairs.brings(to, now)
			}
			c.pairs.goes(by, is.At, to)
		}
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	dir, own := folderAndName(to)
	if now, isKnown := c.own[dir][own]; isKnown && hasNoSize(is.node.Version) {
		now.isWhole = true
		c.own[dir][own] = now
	}
	if isOurs && is.node.Kind == wire.File && c.sent[dir] != nil {
		f.At = to
		c.sent[dir][own] = f
	}
	return nil
}

// follow gives a change another place whose file at the server is gone. began is when the program has named that place.
func (w *writable) follow(ctx context.Context, is thing, to wire.Location, began time.Time) error {
	ignoreCase, err := w.with.Steps.IgnoresCase(ctx, to) // which can be at another server than the first place
	if err != nil {
		return err
	}
	for range mostRounds {
		if err := w.with.Steps.Stop(ctx, is.Change); err != nil {
			return err
		}
		// On a slow disk, the queue can have begun again before this has its turn.
		if err := w.writes.whenKnown(ctx, func() error { return w.followed(is, to, ignoreCase, began) }); !errors.Is(err, changes.ErrSending) {
			return err
		}
	}
	return errTooBusy
}

// followed is the step of follow in the tables. changes.ErrSending: the queue is at it.
func (w *writable) followed(is thing, to wire.Location, ignoreCase bool, began time.Time) error {
	return w.writes.step(func(tx *sql.Tx) (_, _ []int64, err error) {
		if err := cmp.Or(w.with.Steps.Busy(tx, is.At, true), w.with.Steps.Busy(tx, to, true), w.writes.hasLeft(to, began)); err != nil {
			return nil, nil, err
		}
		c, err := changes.Get(tx, is.Change)
		if wire.CodeOf(err) == wire.CodeNotFound && err != nil || err == nil && (c.IsSentSince(is.Sent) || c.At != is.At || !c.HasPlace()) {
			return nil, nil, errOtherFile // the server has it by now, and that has to go along, or its folder has another name, or it is gone
		}
		if err != nil {
			return nil, nil, err
		}
		how := changes.New{At: to, IgnoreCase: ignoreCase, Neighbours: w.neighbours(to)} // only here, see renames
		return []int64{is.Change}, nil, changes.Follow(tx, is.Change, how, time.Now())
	}, nil)
}

// SetTime implements Writable.
func (w *writable) SetTime(ctx context.Context, file Node, at time.Time, by Program) error {
	ctx, cancel := hurry(ctx)
	defer cancel()
	c := w.writes
	if err := c.ready(ctx); err != nil {
		return err
	}
	for range mostRounds {
		c.stepping.Lock() // as in opensToWrite
		c.mu.Lock()
		e := c.places[w.place(file.Path)]
		isHere := e != nil && e.file == file.File && e.isShown()
		var n int64
		var f *fetch
		if isHere {
			n, f = e.row.N, e.fetch
		}
		c.mu.Unlock()
		c.stepping.Unlock()
		if !isHere {
			if err := w.setTimeThere(ctx, w.place(file.Path), file, at, by); !errors.Is(err, errFaster) {
				return err
			}
			continue
		}
		if f != nil { // it is just being made
			if err := w.awaits(ctx, f); err != nil && !errors.Is(err, errFaster) {
				return err
			}
			continue
		}
		free := w.with.Steps.Hold(n) // as above
		err := w.setTime(ctx, e, at)
		free()
		if errors.Is(err, errFaster) {
			continue
		}
		if !errors.Is(err, changes.ErrSending) {
			return err
		}
		if err = w.with.Steps.Stop(ctx, n); err == nil {
			err = c.reads(ctx, n)
		}
		if err != nil {
			return err
		}
	}
	return errTooBusy
}

// setTime is SetTime for the file that belongs to a change. changes.ErrSending: the queue is at it. errFaster: it has lost its place.
func (w *writable) setTime(ctx context.Context, e *edit, at time.Time) error {
	c := w.writes
	if err := e.take(ctx); err != nil {
		return err
	}
	defer e.free()
	c.mu.Lock()
	row, isShown, isWritten := e.row, e.isShown(), e.row.Next != 0 && e.n == e.row.Next
	c.mu.Unlock()
	switch {
	case !isShown: // it was half a file of a program that was killed, and the good one has the place again
		return errFaster
	case isWritten:
		return e.setTime(at)
	}
	err := c.step(func(tx *sql.Tx) (_, _ []int64, err error) {
		return []int64{row.N}, nil, changes.SetTime(tx, row.N, at)
	}, nil)
	if err != nil && wire.CodeOf(err) == wire.CodeNotFound { // the server has it
		return cmp.Or(c.reads(ctx, row.N), errFaster)
	}
	if err != nil {
		return err
	}
	f, err := w.with.Spool.Open(row.Whole)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := cmp.Or(f.SetTime(at), f.Sync()); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.at = &at; e.whole.n == row.Whole {
		e.whole.at = at
	}
	return nil
}

// SetMode implements Writable.
func (w *writable) SetMode(ctx context.Context, what Node, bits fs.FileMode, by Program) error {
	ctx, cancel := hurry(ctx)
	defer cancel()
	c, at, mode := w.writes, w.place(what.Path), *changes.NewMode(bits, changes.ModeSet)
	if err := c.ready(ctx); err != nil {
		return err
	}
	if !w.with.KnowsModes(at) {
		return nil
	}
	if what.Path == "" { // it can be the home folder at the server, and with some permissions nobody can log in any more
		c.setsLost(what.File, mode)
		return nil
	}
	for range mostRounds {
		c.mu.Lock()
		e := c.places[at]
		isHere := what.Kind == wire.File && e != nil && e.isShown()
		isOther := isHere && e.file != what.File
		var n int64
		if isHere {
			n = e.row.N
		}
		isKept := isHere && e.row.State == wire.ChangeKept
		c.mu.Unlock()
		switch {
		case isOther:
			c.setsLost(what.File, mode)
			return nil
		case !isHere:
			return w.setModeThere(ctx, at, what, mode, by)
		}
		free := w.with.Steps.Hold(n) // as in SetTime
		err := c.step(func(tx *sql.Tx) (_, _ []int64, err error) { return []int64{n}, nil, changes.SetMode(tx, n, &mode) }, nil)
		free()
		switch {
		case errors.Is(err, changes.ErrSending) && !isKept:
			if err := w.with.Steps.Stop(ctx, n); err != nil {
				return err
			}
		case err == nil || wire.CodeOf(err) != wire.CodeNotFound:
			return err
		}
		if err := c.reads(ctx, n); err != nil { // it was sent meanwhile
			return err
		}
	}
	return errTooBusy
}

// setsLost is SetMode for a file that has lost its name. It goes nowhere, unless a program writes on and it gets the name of a conflict.
func (w *writes) setsLost(file string, mode changes.Mode) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.contents {
		if e.file == file && !e.isPlaced {
			e.mode, e.row.Mode = mode.Bits, &mode
		}
	}
}

// setModeThere is SetMode for what the server has.
func (w *writable) setModeThere(ctx context.Context, at wire.Location, what Node, mode changes.Mode, by Program) error {
	c := w.writes
	if err := w.isRefused(at); err != nil {
		return err
	}
	if err := c.whenOver(ctx, at); err != nil {
		return err
	}
	err := c.lockWith(ctx, folderOf(at)) // or a file of ours that was sent a moment ago would look like another one
	_, isThere, isIt := w.stillAt(at, what)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if isThere && !isIt {
		return errOtherFile
	}
	if err := w.mayChange(ctx, what.Path, by); err != nil {
		return err
	}
	now, err := w.with.Steps.SetMode(ctx, at, what.Kind, mode)
	if errors.Is(err, errors.ErrUnsupported) {
		return nil
	} else if err != nil {
		return err
	}
	c.mu.Lock()
	e := c.places[at]
	is, isThere := w.listedAt(at)
	if _, isBetween := c.between(folderAndName(at)); isBetween { // since then, and what is known is the file that is just leaving
		isThere = false
		c.outdates(at, time.Now(), false)
	}
	if isThere = isThere && is.Kind == what.Kind; isThere {
		is.Mode = uint32(now)
		c.notes(at, own{entry: is.Entry, isWhole: is.isWhole, at: is.said, modeAt: time.Now()}) // the rest of it is as old as before
	}
	n := int64(0)
	if e != nil && what.Kind == wire.File {
		// Somebody else can have saved the file since a program has opened it. What that one has must not be open to more people because of this.
		if e.base != nil && e.mode != 0 && !(isThere && (&pair{base: *e.base, seen: entryOf(*e.base)}).isIt(c.baseOf(folderOf(at), is))) {
			now &= e.mode
		}
		n, e.mode = e.row.N, now
	}
	c.mu.Unlock()
	if n == 0 {
		return nil
	}
	// A program has the file open, and what it writes next must not be open to more people either.
	err = c.step(func(tx *sql.Tx) (_, _ []int64, err error) {
		return []int64{n}, nil, changes.SetMode(tx, n, changes.NewMode(now, changes.ModeBase))
	}, nil)
	if err != nil && wire.CodeOf(err) != wire.CodeNotFound && !errors.Is(err, changes.ErrSending) {
		return err
	}
	return nil
}
