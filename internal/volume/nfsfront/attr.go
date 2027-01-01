package nfsfront

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// folderOwner is nobody, and has all folders. git starts programs that the settings of a repository name, and whoever may write at the server can put one
// there. So it refuses a repository of somebody else, and goes by the owner of its folder. This is the number of macOS.
const folderOwner = 1<<32 - 2

const (
	// weakFor is how long the client keeps the content of a file after the last read, if nobody can tell its versions apart. A list of the core is not newer.
	// It is a while, because the client also throws away what it has read ahead.
	weakFor = 5 * time.Second
	// weakAtMost is the same while somebody goes on reading.
	weakAtMost = time.Minute
)

func (h *handler) attrOf(t *thing) *nfs3.Attr {
	h.refreshes(t)
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.attr(t)
	if p := t.pen; p != nil && h.watcher != nil && (!a.MTime.Equal(p.known.MTime) || a.Size != p.known.Size) { // before the client hears it
		p.known = *a
		h.watcher.opens(t.id, *a)
	}
	return a
}

// attr describes something for the client. If programs can only read, the mode has the right to write, although every change is refused: programs that copy a
// folder give their copy the same rights, and nobody could change or delete that. Nobody else can read then, and no file can be started. The caller holds the
// lock.
func (h *handler) attr(t *thing) *nfs3.Attr {
	n, at := t.node, time.Unix(0, 0) // with the current time, every program would believe that the file has changed
	if n.MTime != nil && n.MTime.Unix() >= 0 && n.MTime.Unix() <= math.MaxUint32 {
		at = *n.MTime
	}
	size := uint64(max(n.Size, 0))
	a := &nfs3.Attr{
		Type: nfs3.Regular, Mode: 0o600, Links: 1, UID: h.uid, GID: h.gid, Size: size, Used: (size + 511) &^ 511,
		FileSystem: h.system, FileID: h.fileID(t), ATime: at, MTime: at, CTime: at,
	}
	switch {
	case n.Kind == wire.Folder && h.writes != nil: // as on Linux, they see who can use something at the server
		a.Type, a.Mode, a.UID = nfs3.Directory, 0o770|uint32(cmp.Or(n.Mode, 0o005)&0o007), folderOwner
	case n.Kind == wire.Folder:
		a.Type, a.Mode, a.UID = nfs3.Directory, 0o750, folderOwner
	case h.writes != nil:
		a.Mode = uint32(cmp.Or(n.Mode, 0o644))
	}
	if t.isUnreadable { // with 0, a program would read nothing, and hear of no error
		a.Size = 1
	}
	if stamp := h.stamp(t); stamp != 0 {
		a.MTime = time.Unix(at.Unix(), int64(stamp))
	} else if h.writes != nil && n.Kind == wire.File {
		a.MTime = at.Add(h.later(t, n, at))
	}
	return a
}

// later is what comes on top of the time of a file that programs write. The client keeps the content as long as that is the same. The clock of a disk can be too
// slow for that, and a program can set it: then the next version is a nanosecond later. The caller holds the lock.
func (h *handler) later(t *thing, n volume.Node, at time.Time) time.Duration {
	switch is := &t.told; {
	case is.version == "", is.size != n.Size, !is.at.Equal(at):
		is.later = 0
	case is.version != n.Version:
		is.later++
	}
	t.told = shownFile{n.Size, at, n.Version, t.told.later}
	return t.told.later
}

// stamp returns what stands in place of the parts of a second in the time of a change, or 0. That time is all that the client goes by: if it is another one,
// the client forgets the content of a file, or the names in a folder. NFS 3 has no other way to say so.
//
// A file whose versions nobody can tell apart gets a new one when nobody has read it for a while, so nothing of it is kept for long, and nothing at all once
// it is not weak any more. While somebody reads it, it stays the same, or the client would read everything twice. The reader goes with it, see leavesWeak:
// as long as that is there, what the client gets can be from the time in which nobody could tell. For a folder see checks.
//
// What programs have saved keeps its time, also when the server has it by then. Editors look at the time before they save again, and say that somebody else has
// changed the file. The caller holds the lock.
func (h *handler) stamp(t *thing) uint32 {
	if t.node.Kind == wire.Folder {
		return t.stamp
	}
	if hasOld := h.leavesWeak(t); !hasOld && !t.node.IsWeak || t.node.IsOurs() {
		return 0
	}
	if now := time.Now(); t.stamp == 0 || now.Sub(t.stamped) >= weakFor && (now.Sub(t.read) >= weakFor || now.Sub(t.stamped) >= weakAtMost) {
		h.restamps(t)
	}
	return t.stamp
}

// leavesWeak closes the reader of a weak version if nobody has read for a while, and reports whether there is one that stays. The core keeps what such a
// reader has in store, because on Linux each program has its own. Here the next one would get it, and the rest of the file from the server: a mix of two
// versions, although nobody has changed the file since it was opened. The caller holds the lock.
func (h *handler) leavesWeak(t *thing) (stays bool) {
	f := h.files.by[t.handle]
	if f == nil || !f.node.IsWeak {
		return false
	}
	if f.isBusy() || time.Since(t.read) < weakFor || h.files.isExpected(t.handle) {
		return true
	}
	f.close(errGone)
	return false
}

// attrOfOld describes a file for which only an old list speaks. Its time is another one each time, so that the client asks for the content, and hears the error:
// what it has of the file can be another version by now.
func (h *handler) attrOfOld(t *thing) *nfs3.Attr {
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.attr(t)
	if t.node.IsUnmeasured() { // see isUnreadable
		a.Size = 1
	}
	h.stamps = h.stamps%999_999_999 + 1
	a.MTime = time.Unix(a.MTime.Unix(), int64(h.stamps))
	return a
}

func (h *handler) restamps(t *thing) {
	h.stamps = h.stamps%999_999_999 + 1
	t.stamp, t.stamped = h.stamps, time.Now()
}

// fileID is the number of a file for programs. A server cannot choose it, because it does not know the id of the volume.
func (h *handler) fileID(t *thing) uint64 {
	if t.folder == nil {
		return 1
	}
	return h.numberOf(t.node.File)
}

func (h *handler) numberOf(file string) uint64 {
	sum := sha256.Sum256([]byte(h.volume + "\x00" + file))
	return binary.LittleEndian.Uint64(sum[:])>>1 | 2 // neither 0, which is no file for the client, nor 1
}
