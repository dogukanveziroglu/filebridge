package nfsfront

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A handle has 32 bytes: 8 for the folder, and 24 for the file in it. Both come out of a path and a volume.File with a key that only this mount has, so
// nobody can guess one, and the same file has always the same handle.
//
// The client keeps handles for as long as it likes, and each one that is known here costs about 600 bytes. So the ones that nobody has used for the longest
// time are forgotten. When one of them comes back, the list of its folder says which file it is, and no program notices anything. Folders have a table of
// their own, or a search through a million files would drive out the folder in which a shell stands. Only a handle whose folder is forgotten too is stale.
const handleSize, folderSize = 32, 8

// mostThings is how many files and how many folders are known. Tests change it. mostRenewed is how many handles a folder has besides the first one. Each time
// without a list can need one more, see renews.
const mostThings, mostRenewed = 100_000, 32

// thing is what a handle stands for. The lock of the handler guards all but the first three.
type thing struct {
	id     nfs3.Handle // the first handle
	folder *thing      // nil for the folder of the volume
	name   string      // as programs see it

	handle nfs3.Handle // that the client gets now, see renews
	others []nfs3.Handle

	node volume.Node
	spot *list.Element // nil if it is never forgotten

	stamp   uint32 // see handler.stamp
	stamped time.Time
	read    time.Time // when somebody has last got something of the content
	shown   shown     // of a folder

	isUnreadable bool // nobody knows its size, and the last try to find it out has failed
	isOver       bool // the client has heard that this version is over, and was not given its handle again since
}

type things struct {
	by      map[nfs3.Handle]*thing
	folders map[uint64]*thing
	recent  map[wire.EntryKind]*list.List // the one that was used last is in front
	atMost  int

	hasForgotten bool // a folder, because there were too many
	renewed      int  // so many handles have come from renews
}

func newThings() things {
	return things{
		by: map[nfs3.Handle]*thing{}, folders: map[uint64]*thing{}, atMost: mostThings,
		recent: map[wire.EntryKind]*list.List{wire.File: list.New(), wire.Folder: list.New()},
	}
}

func (h *handler) secret(what, text string) []byte {
	mac := hmac.New(sha256.New, h.key)
	mac.Write([]byte(what))
	mac.Write([]byte{0})
	mac.Write([]byte(text))
	return mac.Sum(nil)
}

// numberOfFolder is the first part of the handles of all that is in a folder.
func (h *handler) numberOfFolder(path string) uint64 {
	return binary.BigEndian.Uint64(h.secret("folder", path))
}

// handleOf makes the handle for a file in a folder, whose part is above. again is for a file that has taken its handle from another one, see knows.
func (h *handler) handleOf(above uint64, file string, again int) nfs3.Handle {
	b := binary.BigEndian.AppendUint64(make([]byte, 0, handleSize), above)
	what := "file"
	for range again {
		what += " again"
	}
	return nfs3.Handle(append(b, h.secret(what, file)[:handleSize-folderSize]...))
}

func (h *handler) above(folder *thing) uint64 {
	if folder == nil {
		return 0
	}
	return h.numberOfFolder(folder.node.Path)
}

// nodeOf returns what the core has to know about something.
func (h *handler) nodeOf(t *thing) volume.Node {
	h.mu.Lock()
	defer h.mu.Unlock()
	return t.node
}

// knows returns what stands for something that the core has just shown. The caller holds the lock, but for the first one of a handler.
func (h *handler) knows(folder *thing, name string, n volume.Node) *thing {
	return h.knowsIn(h.above(folder), folder, name, n)
}

func (h *handler) knowsIn(above uint64, folder *thing, name string, n volume.Node) *thing {
	for again := 0; ; again++ {
		handle := h.handleOf(above, n.File, again)
		t := h.by[handle]
		if t != nil && !t.takes(n) { // it stands for the next version of the file by now, see Access, and the old one is back
			continue
		}
		if t == nil {
			t = &thing{id: handle, handle: handle, folder: folder, name: name, node: n}
			h.by[handle] = t
			if n.Kind == wire.Folder {
				h.folders[h.numberOfFolder(n.Path)] = t
				if h.hasForgotten { // perhaps this one, and nobody knows any more with which time the client has what it keeps of it
					h.restamps(t)
				}
			}
			if folder != nil {
				t.spot = h.recent[n.Kind].PushFront(t)
				h.forgetsOld(h.recent[n.Kind])
			}
			return t
		}
		h.uses(t)
		return t
	}
}

// takes notes what the core says about something now, and reports whether it is still the same. The caller holds the lock.
func (t *thing) takes(n volume.Node) bool {
	is := t.node
	switch {
	case n.File == is.File:
		t.node = n // the time of a folder, and whether a file is weak
		return true
	case n.IsUnmeasured() && is.Kind == wire.File && !is.IsUnmeasured():
		// The core has forgotten what it had found out. If the content is another one, the next open says so.
		return isSameTime(n.MTime, is.MTime)
	}
	return false
}

func isSameTime(a, b *time.Time) bool { return a == b || a != nil && b != nil && a.Equal(*b) }

// uses notes that somebody has asked for something. The caller holds the lock.
func (h *handler) uses(t *thing) {
	if t.spot != nil {
		h.recent[t.node.Kind].MoveToFront(t.spot)
	}
}

func (h *handler) forgetsOld(all *list.List) {
	for all.Len() > h.atMost {
		t := all.Remove(all.Back()).(*thing)
		t.spot = nil
		delete(h.by, t.id)
		for _, other := range t.others {
			delete(h.by, other)
		}
		if t.node.Kind == wire.Folder {
			h.hasForgotten = true
			if number := h.numberOfFolder(t.node.Path); h.folders[number] == t {
				delete(h.folders, number)
			}
		}
	}
}

// renews gives a folder another handle. The client takes it for another folder then, about which it knows nothing. What it has of the old one still works, also
// for a shell that has stood there for hours and asks for nothing. Nobody hears when that ends, so an old one goes only when there are too many of them: the
// oldest with which no program can be at work, as far as anybody knows. In a busy folder that can be none, because the client does not always say with which
// handle it asks (walksIn). Then the one goes with which it has not come for the longest time. The first one always stays. The caller holds the lock.
func (h *handler) renews(t *thing) {
	above := binary.BigEndian.Uint64([]byte(t.id))
	h.renewed++ // and not one for each folder: if it was forgotten since the last time, the client would get that handle again
	t.handle = h.handleOf(above, fmt.Sprint(h.renewed, " after ", t.node.File), 0)
	for len(t.others) >= mostRenewed {
		i := slices.IndexFunc(t.others, func(old nfs3.Handle) bool { return !h.isIn(old) })
		if i < 0 {
			used := func(handle nfs3.Handle) time.Time { return h.lists.entered[handle].used }
			i = slices.Index(t.others, slices.MinFunc(t.others, func(a, b nfs3.Handle) int { return used(a).Compare(used(b)) }))
		}
		delete(h.by, t.others[i])
		delete(h.lists.entered, t.others[i])
		t.others = slices.Delete(t.others, i, i+1)
	}
	t.others = append(t.others, t.handle)
	h.by[t.handle] = t
}

// becomes lets the handle of a file that seemed to be empty stand for what the file is now. It is never forgotten after that, because no list says any more
// what this handle means. The caller holds the lock.
func (h *handler) becomes(t *thing, now volume.Node) *thing {
	t.isUnreadable = false
	if now.File == t.node.File {
		return t
	}
	if is := h.by[t.id]; is != nil { // it can have been forgotten meanwhile, and found again
		t = is
	}
	h.by[t.id], t.isUnreadable = t, false
	if t.node.Size == 0 {
		t.node = now
	}
	if t.spot != nil {
		h.recent[t.node.Kind].Remove(t.spot)
		t.spot = nil
	}
	return t
}

// thing returns what a handle stands for.
func (h *handler) thing(ctx context.Context, handle nfs3.Handle) (*thing, error) {
	h.mu.Lock()
	if h.ctx.Err() != nil {
		h.mu.Unlock()
		return nil, notConnected
	}
	t := h.by[handle]
	var folder *thing
	if t != nil {
		h.uses(t)
	} else if len(handle) == handleSize {
		folder = h.folders[binary.BigEndian.Uint64([]byte(handle))]
	}
	h.mu.Unlock()
	switch {
	case t != nil:
		return t, nil
	case folder == nil:
		return nil, nfs3.ErrStale
	}
	// Whoever asks for one of them asks for the next ones too, and there can be 200,000 in a folder. A handle means one version of a file, so an older list
	// is good enough, as long as it has that.
	if l := h.kept(folder, listFor); l != nil {
		if t = h.finds(folder, l, handle); t != nil {
			return t, nil
		}
	}
	l := h.kept(folder, freshFor)
	if l == nil {
		var err error
		if l, err = h.listed(ctx, folder); err != nil {
			return nil, gone(err)
		}
	}
	if t = h.finds(folder, l, handle); t != nil {
		return t, nil
	}
	if l.isLost {
		return nil, nfs3.ErrIO
	}
	return nil, nfs3.ErrStale
}

// finds returns what a handle stands for if it is that of something in a list, or nil.
func (h *handler) finds(folder *thing, l *listing, handle nfs3.Handle) *thing {
	i, isThere := l.byFile()[fileOf(handle)]
	if !isThere {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	e, above := l.entries[i], h.above(folder)
	if h.handleOf(above, e.File, 0) != handle {
		return nil
	}
	return h.knowsIn(above, folder, e.Name, e.Node)
}

// fileOf returns some of the bytes of a handle that stand for the file.
func fileOf(handle nfs3.Handle) uint64 {
	return binary.BigEndian.Uint64([]byte(handle[folderSize:]))
}

// folder is thing for a handle that has to be one of a folder.
func (h *handler) folder(ctx context.Context, handle nfs3.Handle) (*thing, error) {
	t, err := h.thing(ctx, handle)
	if err == nil && h.nodeOf(t).Kind != wire.Folder {
		return nil, nfs3.ErrNotDir
	}
	return t, err
}
