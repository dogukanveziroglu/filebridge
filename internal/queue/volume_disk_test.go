package queue

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the disk in memory with which TestVolumeModel compares a volume. It says what programs have to find after each step.

// modelDisk has everything that has a name, by its path at the server.
type modelDisk map[string]*modelThing

// modelThing is a file or a folder. Whoever has it open keeps it when it loses its name.
type modelThing struct {
	kind wire.EntryKind
	text string
	time time.Time
	late []time.Time // those that the server can get from programs which have heard nothing of that
	// mode is who may use it, or 0 if nobody has looked yet. A program has said that, or somebody else. also are others that are right too: after a step
	// without an answer, or if a new file about whose permissions nobody has said anything takes the place of another one, because it gets those of
	// that one at the server.
	mode     fs.FileMode
	also     []fs.FileMode
	count    int    // of the changes of its content
	number   string // the Node.File that programs have seen, or "" if none has seen one that has to stay
	isSecret bool   // nobody else may ever read this content
	noSize   bool   // the server does not say it, and until a program has read the file, that is 0. No program can write to it
	isLate   bool   // its program has got no answer for a rename, and then nobody knows its permissions for a while
	isOurs   bool   // a program here has written it, so it keeps its number whatever happens
	names    int    // how often it has got another number, see parts
	lost     string // how it has lost its name: "deleted" or "replaced"
	was      string // its last path
	// puts is what it was to replace, if that has got the name of a conflict before. The queue looks for it there.
	puts *modelThing
	// isMerged says that the server had a file with the same content already, and the time of that one stays.
	isMerged bool
	// writers are the open files of the version that is being written, and whether their programs have closed them since the last write.
	writers map[*modelHandle]bool
	// whole is the last version whose last writer has gone, or nil.
	whole *modelVersion
	since time.Time // when it was closed
	// earlier are the contents of the versions that were whole before.
	earlier []string
}

// secret are the permissions of a file that nobody else may read.
const secret = fs.FileMode(0o600)

type modelVersion struct {
	text   string
	time   time.Time
	isOurs bool // see modelThing
	late   []time.Time
}

// modelHandle is an open file of a program.
type modelHandle struct {
	volume.File
	n      int
	thing  *modelThing
	user   *modelUser
	view   int // through which it was opened
	how    volume.Access
	path   string // where its program knows it; after something else has replaced the file, that is another one
	names  int    // modelThing.names when it was opened
	number string // its Node.File then
	// weakly is what it has read first, if the server had just got that: with the same size and the same time it can be another content a moment
	// later, so nobody can say that it is what a program changes then, and whoever has only read it goes on with it.
	weakly   string
	isWeakly bool
}

func (h *modelHandle) String() string { return fmt.Sprintf("file %d of program %d", h.n, h.user.PID) }

// modelUser is a program. seen has what it has last opened or saved at each path.
type modelUser struct {
	volume.Program
	seen map[string]modelSeen
}

type modelSeen struct {
	*modelThing
	count int
}

func (u *modelUser) sees(path string, t *modelThing) { u.seen[path] = modelSeen{t, t.count} }

// brings notes that a program of this computer has put something at a path. Whatever the others have seen there before, they have seen that too.
func (m *volumeModel) brings(path string, now modelSeen) {
	for _, u := range m.users {
		if _, has := u.seen[path]; has {
			u.seen[path] = now
		}
	}
}

// isOld reports whether a program has last seen something else at a path than what is there. That is of somebody else then, and what it saves is a
// conflict.
func (u *modelUser) isOld(path string, t *modelThing) bool {
	seen, has := u.seen[path]
	return has && t != nil && seen != modelSeen{t, t.count}
}

// knows reports whether a program has last seen just this at a path.
func (u *modelUser) knows(path string, t *modelThing) bool {
	return u.seen[path] == modelSeen{t, t.count}
}

// isBelow reports whether a path is a place or in it.
func isBelow(path, place string) bool { return path == place || strings.HasPrefix(path, place+"/") }

// renamed is a disk on which something has another path.
func (d modelDisk) renamed(from, to string) modelDisk {
	now := maps.Clone(d)
	for path := range d {
		if isBelow(path, to) {
			delete(now, path)
		}
	}
	for path, t := range d {
		if isBelow(path, from) {
			delete(now, path)
			now[to+strings.TrimPrefix(path, from)] = t
		}
	}
	return now
}

// without is a disk without something and everything in it.
func (d modelDisk) without(path string) modelDisk {
	now := maps.Clone(d)
	maps.DeleteFunc(now, func(other string, _ *modelThing) bool { return isBelow(other, path) })
	return now
}

// with is a disk with something new.
func (d modelDisk) with(path string, t *modelThing) modelDisk {
	now := maps.Clone(d)
	now[path] = t
	return now
}

// hasTime reports whether programs may see this time.
func (t *modelThing) hasTime(at *time.Time) bool {
	return t.time.IsZero() || at != nil && (at.Equal(t.time) || slices.ContainsFunc(t.late, at.Equal))
}

// in returns the paths of what is in a folder.
func (d modelDisk) in(folder string) (paths []string) {
	for path := range d {
		if dir, _ := split(path); dir == folder {
			paths = append(paths, path)
		}
	}
	return slices.Sorted(slices.Values(paths))
}

// some returns the paths of all things of a kind, in order.
func (d modelDisk) some(kind wire.EntryKind) (paths []string) {
	for path, t := range d {
		if t.kind == kind {
			paths = append(paths, path)
		}
	}
	return slices.Sorted(slices.Values(paths))
}

func (t *modelThing) String() string {
	if t == nil {
		return "nothing"
	}
	if t.kind == wire.Folder {
		return "a folder"
	}
	return fmt.Sprintf("%q of %s", t.text, t.time.Format("15:04:05.000000000"))
}

// writes changes the content through an open file.
func (t *modelThing) writes(h *modelHandle, text string) {
	_, isWriter := t.writers[h]
	isDone := !isWriter && len(t.writers) > 0
	for _, hasClosed := range t.writers {
		isDone = isDone && hasClosed
	}
	if isDone { // each of the others has closed it, so what they have written is whole
		t.isWhole()
	}
	isOpen := slices.ContainsFunc(t.also, func(mode fs.FileMode) bool { return mode != secret })
	t.isSecret = t.mode == secret && !isOpen && len(text) > len(t.text) // what is left after a cut can be the same as another content
	t.text, t.time, t.late, t.isOurs, t.noSize = text, time.Now(), nil, true, false
	t.count++
	t.writers[h] = false
}

func (t *modelThing) isWhole() {
	if t.whole != nil {
		t.earlier = append(t.earlier, t.whole.text)
	}
	t.whole, t.since = &modelVersion{t.text, t.time, t.isOurs, t.late}, time.Now()
	clear(t.writers)
}

// isItsOwn is for a file that something else has replaced, and to which a program has written since: it is a new file, and only those who have not closed
// it since their last write can still hold it back.
func (t *modelThing) isItsOwn() {
	t.lost, t.whole = "", nil
	maps.DeleteFunc(t.writers, func(_ *modelHandle, hasClosed bool) bool { return hasClosed })
}

// leaves says that an open file is closed for good.
func (t *modelThing) leaves(h *modelHandle) {
	if _, isWriter := t.writers[h]; !isWriter {
		return
	}
	if delete(t.writers, h); len(t.writers) == 0 {
		t.isWhole()
	}
}

// hasMode reports whether programs may see some permissions. 0 says that nobody has said anything about them, and then programs are shown those of
// every new file.
func (t *modelThing) hasMode(is fs.FileMode) bool {
	if is == 0 && t.isLate {
		return true
	}
	is = cmp.Or(is, newMode)
	return t.mode == 0 || is == t.mode || slices.Contains(t.also, is) || slices.Contains(t.also, 0)
}

// hasSize reports whether programs may see a size.
func (t *modelThing) hasSize(is int64) bool { return is == plainSize(t.text) || t.noSize && is == 0 }

// replaces says that it takes the place of another file.
func (t *modelThing) replaces(other *modelThing) {
	t.also = slices.Concat(t.also, other.also, []fs.FileMode{other.mode})
}

// loses is for what has no name any more.
func (t *modelThing) loses(how, path string) { t.lost, t.was = how, path }
