package nfsfront

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for volumes in which programs can write, see docs/design/volumes.md, section 11 for the rules and section 12 for this client.

// errOver is for a call that has come to a pen which has just become whole.
var errOver = errors.New("the last version is whole")

// These are EBUSY and ENOTSUP. NFS has no name for the first one, and for the second one the client says "Input/output error" (tried with ErrNotSupp).
const (
	busy         nfs3.Status = 16
	notSupported nfs3.Status = 45
)

// IsKept implements volume.Writing.IsKept for macOS. What the system and Finder make for themselves stays on this computer, or people at the server would find a
// file beside each of theirs: "._name" has the attributes of a file for which NFS has no place, and .DS_Store how a window looks. No program gets an error for
// them, and they are there until somebody deletes them or removes the volume. A name with which rsync begins ("._a.XXXXXX" for "_a") is one of these too, and
// gets its real one afterwards.
func IsKept(name string) bool {
	return strings.HasPrefix(name, ".~lock.") && strings.HasSuffix(name, "#") || strings.HasPrefix(name, "~$") || strings.HasPrefix(name, "._") || name == ".DS_Store"
}

// isSilly reports whether a name is one that the client gives a file that a program deletes, or replaces, while another one has it open (nfs_sillyrename). The
// server never hears of it.
func isSilly(name string) bool { return strings.HasPrefix(name, ".nfs.") }

// place is where something is, or was.
func (h *handler) place(t *thing) (folder *thing, name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return t.folder, t.name
}

// refreshes asks the core how a file looks at this moment. That asks no server.
func (h *handler) refreshes(t *thing) {
	if h.writes == nil {
		return
	}
	h.mu.Lock()
	n, file := t.node, t.source()
	h.mu.Unlock()
	if n.Kind != wire.File {
		if n.Path != "" {
			mode := h.writes.Now(n).Mode
			h.mu.Lock()
			defer h.mu.Unlock()
			t.node.Mode = mode
		}
		return
	}
	is := n
	if file != nil {
		is = file.Node()
	}
	if is.File != n.File || file == nil { // or it is half a file by now, and the one from before has the name again
		is = h.writes.Now(n)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t.node.File == is.File {
		is.Path = t.node.Path
		t.node = is
	}
}

// source is an open file that has the content of a thing, whatever its name is by now, or nil. The caller holds the lock.
func (t *thing) source() volume.File {
	if t.pen != nil && t.pen.failed == nil {
		return t.pen.file
	}
	return t.held
}

// mayChange is an error if programs can only read, or if somebody else asks, such as root. The server has asked May before, so this is for whoever has only the
// handler.
func (h *handler) mayChange(by *nfs3.Caller) error {
	switch {
	case h.writes == nil:
		return nfs3.ErrROFS
	case !h.isOurs(by):
		return nfs3.ErrAcces
	}
	return nil
}

// changesFile is for a call that changes the content of a file.
func (h *handler) changesFile(ctx context.Context, t *thing, how volume.Access, do func(p *pen) error) (nfs3.Change, *pen, error) {
	for {
		p, err := h.pen(ctx, t, how)
		if err != nil {
			return nfs3.Change{}, nil, err
		}
		change, err := p.changes(ctx, func() error { return do(p) })
		if err != errOver {
			return change, p, err
		}
	}
}

// Write implements nfs3.Handler. It is safe when the answer comes, see saves, but for a large file whose content is still being copied for this version: then the
// client hears that it is not, and asks with Commit.
func (h *handler) Write(ctx context.Context, handle nfs3.Handle, offset uint64, data []byte, stable nfs3.Stable) (w nfs3.Write, err error) {
	if h.writes == nil {
		return nfs3.Write{}, nfs3.ErrROFS
	}
	ctx, end := h.begins(ctx, question{writeCall, handle, fmt.Sprint(offset, " ", len(data))})
	h.comes(handle)
	defer func() {
		end(&err)
		h.hasCome(handle, err)
	}()
	t, err := h.fileOf(ctx, handle)
	if err != nil {
		return w, err
	}
	change, p, err := h.changesFile(ctx, t, volume.Access{Write: true}, func(p *pen) error {
		if len(data) == 0 {
			return nil
		}
		if _, _, err := p.file.Write(ctx, data, int64(offset)); err != nil {
			return err
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		p.isAdded = p.isAdded && int64(offset) >= p.end
		p.end, p.isEmptied = max(p.end, int64(offset)+int64(len(data))), false
		return nil
	})
	if err != nil {
		if h.isRefusing() { // the unmount has asked the client for this, and it tells the error nobody else (read: nfs_sync_callout)
			_, name := h.place(t)
			h.log.Warn("what a program has written is lost, because the folder was unmounted with force and its server says nothing", "volume", h.volume, "name", name)
		}
		return nfs3.Write{Change: change}, forHandle(err)
	}
	isSafe, err := p.saves(ctx, safeIn)
	h.mu.Lock()
	p.told = time.Now()
	h.mu.Unlock()
	w = nfs3.Write{Count: uint32(len(data)), Committed: nfs3.FileSync, Verifier: h.list, Change: change}
	if !isSafe {
		w.Committed = nfs3.Unstable
		if err == nil && stable != nfs3.Unstable {
			err = nfs3.ErrJukebox
		}
	}
	return w, forHandle(err)
}

// fileOf is thing for a handle that has to be one of a file.
func (h *handler) fileOf(ctx context.Context, handle nfs3.Handle) (*thing, error) {
	t, err := h.thing(ctx, handle)
	if err == nil && h.nodeOf(t).Kind != wire.File {
		return nil, nfs3.ErrIsDir
	}
	return t, err
}

// Commit implements nfs3.Handler. The client sends it before a close or an fsync says yes, if a write was not safe.
//
// It tells nobody about an error here, and calls all of it a success. So the answer is a yes with another verifier: then it sends everything once more that was not
// safe, and a program hears of the errors of those writes. If the disk only needs longer than the client waits, they are none, and it waits on.
func (h *handler) Commit(ctx context.Context, handle nfs3.Handle, _ uint64, _ uint32) (is nfs3.Verifier, change nfs3.Change, err error) {
	if h.writes == nil {
		return nfs3.Verifier{}, change, nfs3.ErrROFS
	}
	ctx, end := h.begins(ctx, question{"COMMIT", handle, ""})
	defer func() {
		end(&err)
		if err == nil || err == nfs3.ErrJukebox {
			return
		}
		if err != hostDown {
			h.mu.Lock()
			h.misses(handle, err) // also if its version is over
			h.mu.Unlock()
		}
		is, err = h.list, nil
		is[0] ^= 1
	}()
	t, err := h.fileOf(ctx, handle)
	if err != nil {
		return nfs3.Verifier{}, change, err
	}
	h.mu.Lock()
	p, last := t.pen, t.lastPen
	h.mu.Unlock()
	if p == nil && last != nil { // it is just becoming whole, and that needs the disk too
		select {
		case <-last.done:
		case <-ctx.Done():
			return h.list, change, nfs3.ErrJukebox
		}
	}
	h.mu.Lock()
	err, t.lost = t.lost, nil // also if somebody has begun with the next version meanwhile
	h.mu.Unlock()
	if err == nil && p != nil {
		var isSafe bool
		if isSafe, err = p.saves(ctx, patience); err == nil && !isSafe {
			err = nfs3.ErrJukebox
		}
	}
	change.After = h.attrOf(t)
	return h.list, change, forHandle(err)
}

// SetAttr implements nfs3.Handler. As on Linux, owners and the time of a folder are accepted and stay as they are.
func (h *handler) SetAttr(ctx context.Context, by *nfs3.Caller, handle nfs3.Handle, to nfs3.SetAttr, guard *time.Time) (change nfs3.Change, err error) {
	if err := h.mayChange(by); err != nil {
		return change, err
	}
	ctx, end := h.begins(ctx, question{"SETATTR", handle, fmt.Sprintf("%v %v %v", number(to.Size), number(to.Mode), to.MTime)})
	defer end(&err)
	t, err := h.thing(ctx, handle)
	if err != nil {
		return change, err
	}
	n := h.nodeOf(t)
	change.Before = h.attrOf(t)
	if guard != nil && !guard.Equal(change.Before.CTime) {
		return change, nfs3.ErrNotSync
	}
	if to.Size != nil {
		if n.Kind != wire.File {
			return change, nfs3.ErrIsDir
		}
		now := h.cutsAgain(t, int64(*to.Size))
		if now == nil {
			return change, nfs3.ErrIO
		}
		defer func() { h.hasCut(t, now, err) }()
		if err = h.cuts(ctx, t, int64(*to.Size), now); err != nil {
			return change, forHandle(err)
		}
	}
	if to.Mode != nil {
		if err = h.setsMode(ctx, t, os.FileMode(*to.Mode).Perm()); err != nil {
			return change, forStep(err)
		}
	}
	if to.MTime != nil && n.Kind == wire.File {
		at := *to.MTime
		if at.IsZero() {
			at = time.Now()
		}
		if err = h.setsTime(ctx, t, at); err != nil {
			return change, forStep(err)
		}
	}
	if n.Kind == wire.File {
		change.After = h.attrOf(t)
	}
	return change, nil
}

func number[T any](n *T) any {
	if n == nil {
		return "-"
	}
	return *n
}

// cut is a call that gives a file another size.
type cut struct {
	size   int64
	isDone bool      // the file has it
	isLeft bool      // nobody waits for the answer
	ended  time.Time // with an error, or with the advice to ask again
}

// cutsAgain begins such a call. It is nil if that comes from the client and from no program: after an error, or if its program was ended while it waited, the client
// gives the file the size again that it knows (nfs_vnop_setattr, and tried). By then the file can be empty here, and that would be a file full of zeros. Or it is the
// one of somebody else by now. The client sends no other size as long as such a call runs. So if one runs, nobody waits for that any more.
func (h *handler) cutsAgain(t *thing, size int64) *cut {
	h.mu.Lock()
	defer h.mu.Unlock()
	last := t.cut
	if last != nil {
		isRunning := last.ended.IsZero()
		last.isLeft = last.isLeft || isRunning
		if last.size != size && (isRunning || time.Since(last.ended) < askedLast) {
			if !isRunning {
				t.cut = nil
			}
			return nil
		}
	}
	t.cut = &cut{size: size}
	return t.cut
}

// hasCut is for the end of such a call. If its program does not hear that it has worked, what is there now is no version of the file.
func (h *handler) hasCut(t *thing, is *cut, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if is.ended = time.Now(); (err == nil || is.isLeft) && t.cut == is { // the client has nothing to put back, or has tried it already
		t.cut = nil
	}
	if p := t.pen; p != nil && is.isDone && (err != nil || is.isLeft) {
		p.leftAt = p.count
	}
}

// cuts gives a file another size.
func (h *handler) cuts(ctx context.Context, t *thing, size int64, is *cut) error {
	h.mu.Lock()
	isOpen := t.pen != nil
	isSmaller := isOpen && size < t.pen.end
	h.mu.Unlock()
	if !isOpen {
		if err := h.waits(ctx); err != nil {
			return err
		}
	}
	if isSmaller {
		if err := h.endsBefore(ctx, t); err != nil {
			return err
		}
	}
	for isAgain := false; ; isAgain = true {
		_, _, err := h.changesFile(ctx, t, volume.Access{Write: true, Size: &size}, func(p *pen) error {
			if err := p.file.Truncate(ctx, size); err != nil {
				return err
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			p.isAdded = p.isAdded && size >= p.end
			if p.end, p.isEmptied, is.isDone = size, size == 0, true; p.isEmptied { // nothing is left of what somebody has not ended
				p.doubted = time.Time{}
			}
			return nil
		})
		if size > 0 || isAgain || err == nil || wire.CodeOf(err) != wire.CodeChanged {
			return err
		}
		// Somebody else has saved the file since the client has looked at it, a second ago at most. On Linux the kernel looks once more and opens what is there. The
		// one of macOS tells the program, and that has asked for an empty file, so nobody mixes anything. What it saves is a conflict if a program here has read the
		// version before.
		if err := h.takesOver(ctx, t); err != nil {
			return err
		}
	}
}

// takesOver lets the handle of a file stand for what has its name by now.
func (h *handler) takesOver(ctx context.Context, t *thing) error {
	folder, name := h.place(t)
	n, err := h.look(ctx, folder, name)
	if err != nil {
		return err
	}
	if n.Kind != wire.File {
		return nfs3.ErrStale
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t.node.File != n.File {
		if f := h.files.by[t.handle]; f != nil {
			f.close(nfs3.ErrStale)
		}
		delete(h.moved, t.node.File)
		h.moved[n.File] = t // and not the handle that a list would give it
	}
	t.node = n
	return nil
}

// setsMode changes who can use something. The client makes a file that must be new without its permissions, and says them right after that.
func (h *handler) setsMode(ctx context.Context, t *thing, bits fs.FileMode) error {
	h.mu.Lock()
	n, isGone, p := t.node, t.isGone, t.pen
	isMade := t.isNew && p != nil
	t.isNew = false
	h.mu.Unlock()
	if isMade {
		return p.file.Made(cmp.Or(bits, 0o600))
	}
	if p != nil && n.Mode == bits { // cp of macOS says it six times for each file
		return nil
	}
	if n.Kind == wire.Folder && bits&0o070 == 0o070 {
		// As on Linux: programs see a group that can do everything, so whoever says the same can mean only the others.
		bits = bits&^0o070 | (h.writes.Now(n).Mode|bits<<3)&0o070
	}
	if isGone { // something else can have the name
		n.Path = ""
	}
	return h.sets(ctx, t, theMode, fmt.Sprint(bits), func(ctx context.Context) error { return h.writes.SetMode(ctx, n, bits, h.mac) })
}

func (h *handler) setsTime(ctx context.Context, t *thing, at time.Time) error {
	h.refreshes(t)
	h.mu.Lock()
	n, isGone, p := t.node, t.isGone, t.pen
	missed := h.missed[t.id]
	h.mu.Unlock()
	if missed != nil && p == nil { // the client forgets the error of what it has just sent
		return missed.err
	}
	if n.MTime != nil && n.MTime.Equal(at) {
		return nil
	}
	if p != nil {
		_, err := p.changes(ctx, func() error { return p.file.SetTime(ctx, at) })
		if err == nil {
			return nil
		}
		if err != errOver && !errors.Is(err, errors.ErrUnsupported) {
			return err
		}
	}
	if isGone {
		return nil
	}
	return h.sets(ctx, t, theTime, fmt.Sprint(at.UnixNano()), func(ctx context.Context) error { return h.writes.SetTime(ctx, n, at, h.mac) })
}

// These are what sets can set.
const theMode, theTime = "mode", "time"

// sets is step for something that a file has besides its content.
func (h *handler) sets(ctx context.Context, t *thing, what, to string, do func(ctx context.Context) error) error {
	return h.step(ctx, task{changing, t.id, what + " " + to, what}, func(ctx context.Context) error {
		h.mu.Lock()
		h.outdates(ctx, t.id, what)
		h.mu.Unlock()
		return do(ctx)
	})
}

// step asks the core for something that changes what is at the server. It goes on when the client was told to ask again, and then that gets what has come of it.
func (h *handler) step(ctx context.Context, what task, do func(ctx context.Context) error) error {
	_, err := patiently(ctx, h, what, func(ctx context.Context) (bool, error) { return true, do(ctx) })
	return err
}

// forHandle is the error of a call for a file that a program has open. "Not there" would be a success for the client in some places.
func forHandle(err error) error {
	if err == nil {
		return nil
	}
	return gone(err)
}

// forStep is the error of a step with a name. The client takes ErrNoEnt for the answer to a call that has come twice, and then the program hears that all went
// well (nfs_vnop_rename, nfs_vnop_remove). After ErrStale it would look for the name again and insist, and what somebody else has saved would be gone.
func forStep(err error) error {
	if err == nil {
		return nil
	}
	if s := statusOf(err); s != nfs3.ErrStale && s != nfs3.ErrNoEnt {
		return s
	}
	return busy
}

// forName is the error about a new name. Servers say in many ways that it is too long, and some programs know what to do about that.
func (h *handler) forName(folder volume.Node, name string, err error) error {
	if (err == nfs3.ErrIO || err == nfs3.ErrAcces) && len(name) > h.writes.Longest(folder) {
		return nfs3.ErrNameTooLong
	}
	return err
}

// hasChanged notes what a step has put at a name in a folder, or that nothing is there any more. Whoever lists the folder next gets that, also if the server is
// away by then. The client hears nothing of the folder in the answer: it asks, see attrBeside.
func (h *handler) hasChanged(ctx context.Context, folder *thing, name string, now *volume.Node) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.restamps(folder)
	h.outdates(ctx, folder.id, name)
	if l := h.lists.by[folder.id]; l != nil {
		l.changes(name, now)
	}
	if !isOfSystem(name) {
		return
	}
	if folder.shown.ofSystem == nil {
		folder.shown.ofSystem = map[string]bool{}
	}
	folder.shown.ofSystem[name] = now != nil
}

// Create implements nfs3.Handler.
func (h *handler) Create(ctx context.Context, by *nfs3.Caller, dir nfs3.Handle, name string, how nfs3.Create) (_ nfs3.Made, err error) {
	if err := h.mayChange(by); err != nil {
		return nfs3.Made{}, err
	}
	ctx, end := h.begins(ctx, question{"CREATE", dir, name})
	defer end(&err)
	folder, err := h.folder(ctx, dir)
	if err != nil {
		return nfs3.Made{}, err
	}
	if isSilly(name) {
		return nfs3.Made{}, nfs3.ErrAcces
	}
	if err := h.waits(ctx); err != nil {
		return nfs3.Made{}, err
	}
	name = Shown(name)
	access := volume.Access{Write: true, IsNew: how.IsGuarded || how.Verifier != nil, Mode: 0o600}
	if how.Attr.Mode != nil {
		access.Mode = cmp.Or(os.FileMode(*how.Attr.Mode).Perm(), 0o600) // 0 would say that nobody knows it
	}
	// The client tells of a disk that is full only after the program has written, and the mv of macOS overlooks that, and deletes its original.
	if err := h.writes.MakesRoom(); err != nil {
		return nfs3.Made{}, forHandle(err)
	}
	h.programs.meets() // see pen
	what := "create " + name
	if how.Verifier != nil { // only one of two programs can have made it, and the other one must hear that it is there
		what = fmt.Sprintf("create %s\x00%x", name, *how.Verifier)
	}
	t, err := patiently(ctx, h, task{changing, folder.id, what, name}, func(ctx context.Context) (*thing, error) {
		n := h.nodeOf(folder)
		file, err := h.writes.Create(ctx, n, name, access, h.mac)
		if err != nil {
			return nil, err
		}
		now := file.Node()
		h.mu.Lock()
		t := h.knows(folder, name, now)
		t.isNew, t.made, t.lost = how.Verifier != nil, how.Verifier, nil
		h.newPen(t, file, true).isNew = true
		h.mu.Unlock()
		h.hasChanged(ctx, folder, name, &now)
		return t, nil
	})
	code := wire.CodeOf(err)
	isThere := err != nil && (code == wire.CodeChanged || code == wire.CodeExists)
	switch {
	case err == nil && how.Attr.MTime != nil && !how.Attr.MTime.IsZero():
		_ = h.setsTime(ctx, t, *how.Attr.MTime)
	case !isThere:
	case how.Verifier != nil: // the same call can have come before, over a connection that has ended
		is, _, findErr := h.find(ctx, folder, dir, name)
		h.mu.Lock()
		isSame := findErr == nil && is.made != nil && *is.made == *how.Verifier
		h.mu.Unlock()
		if !isSame {
			return nfs3.Made{}, nfs3.ErrExist
		}
		t, err = is, nil
	case access.IsNew:
		return nfs3.Made{}, nfs3.ErrExist
	default: // somebody has made it since the client has looked. The program wanted to open whatever is there
		if t, _, err = h.find(ctx, folder, dir, name); err == nil && h.nodeOf(t).Kind != wire.File {
			err = nfs3.ErrExist
		}
		if err == nil && how.Attr.Size != nil {
			err = h.cuts(ctx, t, int64(*how.Attr.Size), &cut{})
		}
	}
	if err != nil {
		return nfs3.Made{}, h.forName(h.nodeOf(folder), name, gone(err))
	}
	return nfs3.Made{Handle: t.id, Attr: h.attrOf(t)}, nil
}

// MkDir implements nfs3.Handler.
func (h *handler) MkDir(ctx context.Context, by *nfs3.Caller, dir nfs3.Handle, name string, attr nfs3.SetAttr) (_ nfs3.Made, err error) {
	if err := h.mayChange(by); err != nil {
		return nfs3.Made{}, err
	}
	ctx, end := h.begins(ctx, question{"MKDIR", dir, name})
	defer end(&err)
	folder, err := h.folder(ctx, dir)
	if err != nil {
		return nfs3.Made{}, err
	}
	if err := h.waits(ctx); err != nil {
		return nfs3.Made{}, err
	}
	name = Shown(name)
	mode := os.FileMode(0o700)
	if attr.Mode != nil {
		mode = cmp.Or(os.FileMode(*attr.Mode).Perm(), mode)
	}
	t, err := patiently(ctx, h, task{changing, folder.id, "make " + name, name}, func(ctx context.Context) (*thing, error) {
		n, err := h.writes.MakeFolder(ctx, h.nodeOf(folder), name, mode, h.mac)
		if err != nil {
			h.unlists(folder)
			return nil, err
		}
		h.mu.Lock()
		t := h.knows(folder, name, n)
		h.mu.Unlock()
		h.hasChanged(ctx, folder, name, &n)
		return t, nil
	})
	if err != nil {
		return nfs3.Made{}, h.forName(h.nodeOf(folder), name, forStep(err))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return nfs3.Made{Handle: t.handle, Attr: h.attr(t)}, nil
}

// unlists makes the next one who lists a folder ask the core. A step that has failed can have happened all the same.
func (h *handler) unlists(folder *thing) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.restamps(folder)
	if l := h.lists.by[folder.id]; l != nil {
		l.at = time.Time{}
	}
}

// SymLink implements nfs3.Handler. As on Linux, there are no links.
func (h *handler) SymLink(context.Context, *nfs3.Caller, nfs3.Handle, string, string, nfs3.SetAttr) (nfs3.Made, error) {
	if h.writes == nil {
		return nfs3.Made{}, nfs3.ErrROFS
	}
	return nfs3.Made{}, notSupported
}

// Link implements nfs3.Handler, as SymLink.
func (h *handler) Link(context.Context, nfs3.Handle, nfs3.Handle, string) (*nfs3.Attr, nfs3.Change, error) {
	if h.writes == nil {
		return nil, nfs3.Change{}, nfs3.ErrROFS
	}
	return nil, nfs3.Change{}, notSupported
}

// Remove implements nfs3.Handler.
func (h *handler) Remove(ctx context.Context, dir nfs3.Handle, name string) (_ nfs3.Change, err error) {
	if h.writes == nil {
		return nfs3.Change{}, nfs3.ErrROFS
	}
	ctx, end := h.begins(ctx, question{"REMOVE", dir, name})
	defer end(&err)
	folder, err := h.folder(ctx, dir)
	if err != nil {
		return nfs3.Change{}, err
	}
	name = Shown(name)
	if isSilly(name) { // the last program has closed it
		by := silly{folder.id, name}
		h.mu.Lock()
		defer h.mu.Unlock()
		if t := h.silly[by]; t != nil && t.aside != (spot{}) { // the client would have sent the rename before this, so it was a deletion
			go func() {
				h.leavesAside(t, by)
				h.mu.Lock()
				defer h.mu.Unlock()
				h.hasClosed(by)
			}()
			return nfs3.Change{}, nil
		}
		h.hasClosed(by)
		return nfs3.Change{}, nil
	}
	if err := h.waits(ctx); err != nil {
		return nfs3.Change{}, err
	}
	return nfs3.Change{}, h.removes(ctx, folder, name)
}

// hasClosed is for a file with a name of the client that no program has open any more. The caller holds the lock.
func (h *handler) hasClosed(by silly) {
	t := h.silly[by]
	if t == nil {
		return
	}
	delete(h.silly, by)
	if t.silly = (silly{}); t.isGone {
		h.loses(t)
	} else { // the rename for which it was put aside has failed
		h.letsGo(t)
	}
}

// removes deletes a file. Nobody knows which program does that, and so whether it has seen what somebody else has saved there since. It means what is there,
// as rm does it on Linux, and the trash has that.
func (h *handler) removes(ctx context.Context, folder *thing, name string) error {
	h.mu.Lock()
	t := h.named(folder, name)
	h.mu.Unlock()
	err := h.step(ctx, task{changing, folder.id, "remove " + name, name}, func(ctx context.Context) error {
		n := h.nodeOf(folder)
		err := h.writes.Remove(ctx, n, name, h.mac)
		if err != nil && wire.CodeOf(err) == wire.CodeChanged && !h.isTaken() {
			err = h.writes.Remove(ctx, n, name, h.mac)
		}
		if err == nil {
			h.hasChanged(ctx, folder, name, nil)
			h.isNameless(t)
		} else {
			h.unlists(folder)
		}
		return err
	})
	if err != nil && wire.CodeOf(err) == wire.CodePathNotFound {
		return nfs3.ErrNoEnt
	}
	return forStep(err)
}

// isNameless notes that a file has lost its name. If the client has given it one of its own, programs go on with it, and otherwise nobody has it open.
func (h *handler) isNameless(t *thing) {
	if t == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t.isGone = true; t.silly == (silly{}) {
		h.loses(t)
	}
}

// loses forgets a file that nobody can come to any more. The caller holds the lock.
func (h *handler) loses(t *thing) {
	if t.pen != nil {
		h.drops(t.pen)
	}
	h.letsGo(t)
	if f := h.files.by[t.handle]; f != nil {
		f.close(nfs3.ErrStale)
	}
	h.forgetsThing(t)
}

// letsGo closes what holds has opened. The caller holds the lock.
func (h *handler) letsGo(t *thing) {
	if t.held == nil {
		return
	}
	if f := h.files.by[t.handle]; f != nil && f.isHeld {
		f.isHeld = false
	} else {
		go t.held.Close()
	}
	t.held = nil
	h.unpins(t)
}

// holdsReader is holds for a file with a reader that has its content on this computer. Nobody else gets that any more, if all was sent and the name is free. The
// caller holds the lock.
func (h *handler) holdsReader(t *thing) bool {
	f := h.files.by[t.handle]
	if f == nil || t.held != nil || h.hasLeft || f.node.File != t.node.File || f.node.Version != t.node.Version {
		return false
	}
	file, ok := f.reader.(volume.File)
	if !ok || !file.Node().IsHere {
		return false
	}
	t.held, f.isHeld = file, true
	h.pins(t)
	return true
}

// RmDir implements nfs3.Handler.
func (h *handler) RmDir(ctx context.Context, dir nfs3.Handle, name string) (_ nfs3.Change, err error) {
	if h.writes == nil {
		return nfs3.Change{}, nfs3.ErrROFS
	}
	ctx, end := h.begins(ctx, question{"RMDIR", dir, name})
	defer end(&err)
	folder, err := h.folder(ctx, dir)
	if err != nil {
		return nfs3.Change{}, err
	}
	if err := h.waits(ctx); err != nil {
		return nfs3.Change{}, err
	}
	name = Shown(name)
	err = h.step(ctx, task{changing, folder.id, "remove the folder " + name, name}, func(ctx context.Context) error {
		err := h.writes.RemoveFolder(ctx, h.nodeOf(folder), name, h.mac)
		if err != nil {
			h.unlists(folder)
			return err
		}
		h.hasChanged(ctx, folder, name, nil)
		h.mu.Lock()
		defer h.mu.Unlock()
		if t := h.named(folder, name); t != nil {
			h.forgetsThing(t)
		}
		return nil
	})
	if err != nil && wire.CodeOf(err) == wire.CodePathNotFound {
		return nfs3.Change{}, nfs3.ErrNoEnt
	}
	return nfs3.Change{}, forStep(err)
}

// silly is a name that the client has made up for a file that is open.
type silly struct {
	folder nfs3.Handle
	name   string
}

// Rename implements nfs3.Handler.
//
// If a program deletes a file that another one has open, or gives its name to another file, the client first gives it a name like ".nfs.0000002a.0c31", and
// deletes that when nobody has the file open any more. For the server, the first one is a deletion, and the second one a rename over a file, in one step: a
// crash between the two would leave the name with nothing.
func (h *handler) Rename(ctx context.Context, from nfs3.Handle, name string, to nfs3.Handle, newName string) (_, _ nfs3.Change, err error) {
	var none nfs3.Change
	if h.writes == nil {
		return none, none, nfs3.ErrROFS
	}
	ctx, end := h.begins(ctx, question{"RENAME", from, name + "\x00" + string(to) + "\x00" + newName})
	defer end(&err)
	source, err := h.folder(ctx, from)
	if err != nil {
		return none, none, err
	}
	target, err := h.folder(ctx, to)
	if err != nil {
		return none, none, err
	}
	name, newName = Shown(name), Shown(newName)
	h.mu.Lock()
	if over := h.named(target, newName); over != nil {
		over.aside = spot{} // this is the rename for which it was put aside, however long it takes. If it fails, that has never happened either
	}
	h.mu.Unlock()
	if err := h.waits(ctx); err != nil {
		return none, none, err
	}
	switch {
	case isSilly(name):
		return none, none, busy
	case isSilly(newName) && source == target:
		return none, none, h.setsAside(ctx, source, from, name, newName)
	case isSilly(newName):
		return none, none, nfs3.ErrAcces
	}
	return none, none, h.renames(ctx, source, from, name, target, to, newName)
}

// setsAside is for a file that is open and gets a name from the client.
func (h *handler) setsAside(ctx context.Context, folder *thing, dir nfs3.Handle, name, own string) error {
	t, _, err := h.find(ctx, folder, dir, name)
	if err != nil {
		return forStep(err)
	}
	// Which one is it? Before a deletion, the client looks for the file itself (nfs_lookitup in nfs_vnop_remove), and before a rename for the attributes of the
	// source, "._name" (tried). If somebody else has looked for one of these at the same moment, this can be wrong. A rename that is taken for a deletion works
	// all the same, only in two steps. If a deletion was taken for a rename, nothing comes after it, and then it is one.
	h.mu.Lock()
	isDeleted := t.asked > h.askedOther
	if !isDeleted {
		defer h.mu.Unlock()
		by := silly{folder.id, own}
		t.silly, t.aside = by, spot{folder, name}
		h.silly[by] = t
		time.AfterFunc(asideFor, func() { h.leavesAside(t, by) })
		return nil
	}
	h.mu.Unlock()
	if err := h.holds(ctx, t); err != nil {
		return forStep(err)
	}
	h.mu.Lock()
	was := t.silly
	t.silly = silly{folder.id, own}
	h.silly[t.silly] = t
	h.mu.Unlock()
	if err := h.removes(ctx, folder, name); err != nil && err != nfs3.ErrNoEnt {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.silly, t.silly)
		t.silly = was
		h.letsGo(t)
		return err
	}
	return nil
}

// leavesAside is for a file that was put aside with a name of the client, for a rename that has not come.
func (h *handler) leavesAside(t *thing, by silly) {
	h.mu.Lock()
	at := t.aside
	isStill := at.folder != nil && t.silly == by && !t.isGone && at == spot{t.folder, t.name} && h.ctx.Err() == nil
	if t.silly == by {
		t.aside = spot{}
	}
	h.mu.Unlock()
	if !isStill {
		return
	}
	err := h.holds(h.ctx, t)
	if err == nil {
		err = h.removes(h.ctx, at.folder, at.name)
	}
	if err != nil && h.ctx.Err() == nil { // the client believes that it is gone, and sees it again with the next look
		h.log.Warn("a file that a program has deleted is still there", "volume", h.volume, "error", err)
	}
}

// holds keeps the content of a file for those who have it open, before it loses its name.
func (h *handler) holds(ctx context.Context, t *thing) error {
	h.mu.Lock()
	isHeld, number := t.held != nil || t.pen != nil && t.pen.failed == nil, h.numberOf(t.node.File)
	n := t.node
	h.mu.Unlock()
	if !isHeld {
		// Who has opened it to write and has not begun gets it for that. Nobody could do it later.
		if by, _ := h.programs.writers(map[uint64]bool{number: true}, looksLimit); len(by[number]) > 0 {
			_, err := h.pen(ctx, t, volume.Access{Write: true})
			if err != nil {
				return err
			}
		}
	}
	h.mu.Lock()
	isHeld = h.holdsReader(t)
	h.mu.Unlock()
	if isHeld {
		return nil
	}
	_, err := patiently(ctx, h, task{what: opening, handle: t.id, name: "to hold"}, func(ctx context.Context) (bool, error) {
		file, err := h.writes.OpenFor(ctx, n, volume.Access{}, h.mac)
		if err != nil {
			return false, err
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if t.held != nil || h.hasLeft {
			go file.Close()
			return true, nil
		}
		t.held = file
		h.pins(t)
		return true, nil
	})
	return err
}

func (h *handler) renames(ctx context.Context, source *thing, from nfs3.Handle, name string, target *thing, to nfs3.Handle, newName string) error {
	t, _, err := h.find(ctx, source, from, name)
	if err != nil {
		return forStep(err)
	}
	h.mu.Lock()
	over := h.named(target, newName)
	isAside := over != nil && over != t && over.silly != (silly{})
	h.mu.Unlock()
	if isAside {
		if err := h.holds(ctx, over); err != nil {
			return forStep(err)
		}
	}
	key := name + "\x00" + newName
	err = h.step(ctx, task{changing, source.id, "rename " + key + "\x00" + string(target.id), name}, func(ctx context.Context) error {
		// The front does not know which program this is, nor what that has seen of the file that it replaces. If a program of this Mac has read the version before,
		// it can be the one that saves now, as an editor does it. So it hears that once, as on Linux, and whoever insists means what is there.
		by, pair := h.mac, source.id+nfs3.Handle(key)+target.id
		h.mu.Lock()
		last := h.warned[pair]
		h.mu.Unlock()
		// But somebody else can have saved once more since, and of that nobody has heard.
		if time.Since(last.at) < warnedFor && last.about != "" && last.about == h.versionAt(ctx, source, name, target, newName) {
			by = volume.Program{}
		}
		err := h.writes.Rename(ctx, h.nodeOf(source), name, h.nodeOf(target), newName, false, by)
		if err != nil && wire.CodeOf(err) == wire.CodeChanged && source != target && over == nil && !h.isTaken() {
			// Somebody else has changed the file since a program here has read it. An editor that keeps the old version does it in the same folder. So this one only
			// puts the file somewhere else, and means what is there.
			err = h.writes.Rename(ctx, h.nodeOf(source), name, h.nodeOf(target), newName, true, volume.Program{})
		}
		if err != nil {
			if wire.CodeOf(err) == wire.CodeChanged {
				about := h.versionAt(ctx, source, name, target, newName)
				h.mu.Lock()
				if len(h.warned) >= mostWarned {
					clear(h.warned)
				}
				h.warned[pair] = warning{time.Now(), about}
				h.mu.Unlock()
			}
			h.unlists(source)
			h.unlists(target)
			return err
		}
		if over != nil && over != t {
			h.isNameless(over)
		}
		h.moves(ctx, t, source, name, target, newName)
		return nil
	})
	if err != nil && wire.CodeOf(err) == wire.CodeExists && h.nodeOf(t).Kind == wire.Folder { // that is what a disk says
		return nfs3.ErrNotEmpty
	}
	return h.forName(h.nodeOf(target), newName, forStep(err))
}

// warning is a rename that was refused, because somebody else has changed what is about to be replaced.
type warning struct {
	at    time.Time
	about string // see versionAt
}

// versionAt says which version a rename replaces, or, if there is none, which one gets another name. It is empty if nobody can say it.
func (h *handler) versionAt(ctx context.Context, source *thing, name string, target *thing, newName string) string {
	is, err := h.writes.Look(ctx, h.nodeOf(target), newName)
	if err != nil && wire.CodeOf(err) == wire.CodePathNotFound {
		is, err = h.writes.Look(ctx, h.nodeOf(source), name)
	}
	if err != nil {
		return ""
	}
	return is.File + "\x00" + is.Version
}

// moves gives something its new name. Whoever has its handle goes on with it.
func (h *handler) moves(ctx context.Context, t *thing, source *thing, name string, target *thing, newName string) {
	folder := h.nodeOf(target)
	written, ok := h.writes.Written(folder, newName) // or nothing in a folder would be found in an encrypted one, where each way to write a name is another name
	if !ok {
		written = newName
	}
	path := written
	if folder.Path != "" {
		path = folder.Path + "/" + written
	}
	h.mu.Lock()
	old := t.node.Path
	h.puts(t, target, newName)
	t.isGone, t.node.Path = false, path
	if source != target {
		h.moved[t.node.File] = t // its handle says another folder
	}
	if t.node.Kind == wire.Folder {
		h.carries(old, path)
	}
	now := t.node
	h.mu.Unlock()
	h.hasChanged(ctx, source, name, nil)
	h.hasChanged(ctx, target, newName, &now)
}

// carries gives everything below a folder its new path. The caller holds the lock.
func (h *handler) carries(from, to string) {
	seen := map[*thing]bool{}
	for _, t := range h.by {
		for ; t != nil && !seen[t]; t = t.folder { // also a folder that is known only by what is in it
			seen[t] = true
			if rest, isBelow := strings.CutPrefix(t.node.Path, from+"/"); isBelow {
				t.node.Path = to + "/" + rest
			}
		}
	}
	for id, l := range h.lists.by {
		if len(l.entries) > 0 && strings.HasPrefix(l.entries[0].Path, from+"/") {
			h.lists.names -= len(l.entries)
			delete(h.lists.by, id)
			l.forget.Stop()
		}
	}
}

const (
	// warnedFor is how long somebody insists who does the same rename once more, and mostWarned how many of these are known.
	warnedFor, mostWarned = 10 * time.Minute, 1000
	// asideFor is how long a file waits for the rename for which the client has put it aside. That comes at once.
	asideFor = 3 * time.Second
)

// named returns what has a name in a folder, if the client has a handle for it, or nil. The caller holds the lock.
func (h *handler) named(folder *thing, name string) *thing {
	if t := h.names[spot{folder, name}]; t != nil && !t.isGone && t.folder == folder && t.name == name {
		return t
	}
	return nil
}
