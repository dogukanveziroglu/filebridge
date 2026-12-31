package winfspfront

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for volumes in which programs can write, see docs/design/volumes.md, sections 11 and 13.

var (
	errLeaves = errors.New("it was deleted, and a program still has it open")   // STATUS_DELETE_PENDING
	errBusy   = errors.New("it is another file by now, or somebody uses it")    // STATUS_SHARING_VIOLATION
	errExists = wire.Errorf(wire.CodeExists, "something has this name")         // STATUS_OBJECT_NAME_COLLISION
	errNoFile = errors.New("nobody has opened the content of this file")        // STATUS_INVALID_DEVICE_REQUEST
	errEnds   = wire.Errorf(wire.CodeEngineStopping, "the drive is going away") // STATUS_DEVICE_NOT_CONNECTED
)

// largeFile is from which size on the content of a file comes behind the program that has begun to change it, see internal/spool.
const largeFile = 8 << 20

// IsKept implements volume.Writing.IsKept for Windows. Besides the lock files of office programs, these are what the Explorer writes for itself: its small
// pictures, and how a folder looks, which works only with attributes that no server has. People at the server would find them in each of their folders.
func IsKept(name string) bool {
	if strings.HasPrefix(name, ".~lock.") && strings.HasSuffix(name, "#") || strings.HasPrefix(name, "~$") {
		return true
	}
	return strings.EqualFold(name, "Thumbs.db") || strings.EqualFold(name, "ehthumbs.db") || strings.EqualFold(name, "desktop.ini")
}

// opensContent opens a file for a program that reads or writes. One that empties it does so only with Overwrite: until then another program can still have
// locked it.
func (p *programs) opensContent(ctx context.Context, o *opened, q question) error {
	o.how = q.how()
	if q.empties() {
		o.how.Write, o.how.Empty, o.hasMemory = true, true, q.access&readsData != 0
		return nil
	}
	if !o.how.Write {
		if q.access&readsData == 0 {
			return nil
		}
		f, err := p.writes.OpenFor(ctx, o.node, o.how, q.by.Program)
		o.file, o.reader = f, f
		if err != nil {
			o.file, o.reader = nil, nil
		}
		return err
	}
	if p.ends() {
		return errEnds
	}
	// All of the file has to be here before a program changes it, also if it does that in its memory, where nobody would hear an error. If the program closes the
	// file before it has written anything, nobody goes on to fetch it.
	coming, stop := context.WithCancel(p.ctx)
	o.ready, o.stop, o.isAdded, o.hasMemory = make(chan struct{}), stop, true, q.access&readsData != 0
	node := o.node
	p.working.Go(func() {
		defer stop()
		f, err := p.writes.OpenFor(coming, node, o.how, q.by.Program)
		p.mu.Lock()
		if err != nil {
			o.notOpen = err
		} else {
			o.file, o.reader = f, f
		}
		p.mu.Unlock()
		close(o.ready)
	})
	wait := openPatience
	if !o.hasMemory {
		wait = probePatience
	}
	patience := time.NewTimer(wait)
	defer patience.Stop()
	select {
	case <-o.ready:
		p.mu.Lock()
		defer p.mu.Unlock()
		return o.notOpen
	case <-patience.C:
		return nil
	}
}

func (p *programs) ends() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.isEnding
}

// content is the file of the core that a program has open. It waits if that is still on its way.
func (p *programs) content(ctx context.Context, o *opened) (volume.File, error) {
	if o.ready != nil {
		select {
		case <-o.ready:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if o.file == nil && o.notOpen == nil {
		return nil, errNoFile
	}
	return o.file, o.notOpen
}

// overwrites empties a file that a program has opened for that, or puts a new one there if it has gone meanwhile. That is also so if the program wants the file to
// go when it is closed, see marks: the old one has gone already, and the new one goes at its close.
func (p *programs) overwrites(o *opened) error {
	ctx, cancel := p.within()
	defer cancel()
	if p.ends() {
		return errEnds
	}
	p.mu.Lock()
	node, path, isGone := o.node, o.path, o.isGone
	p.mu.Unlock()
	how := o.how
	how.Mode = node.Mode // or a private file that somebody has just taken away would come back open to everybody
	for try := 0; ; try++ {
		f, err := p.writes.OpenFor(ctx, node, o.how, o.by.Program)
		if err == nil {
			p.mu.Lock()
			o.file, o.reader = f, f
			o.node.File = f.Node().File
			p.mu.Unlock()
			p.isEmptied(o)
			return nil
		}
		if code := wire.CodeOf(err); code != wire.CodeChanged && code != wire.CodePathNotFound || try == 2 {
			return err
		}
		p.tree.forgets(folderOf(node.Path))
		is, _, findErr := p.tree.find(ctx, path)
		if findErr != nil {
			return findErr
		}
		if is.isThere && isGone { // somebody else has put it there since
			return errBusy
		}
		if node = is.node; is.isThere {
			continue
		}
		f, err = p.writes.Create(ctx, is.folder, is.name, how, o.by.Program)
		if err == nil {
			p.tree.has(is.folder.Path, is.name, is.name)
			p.makes(f.Node())
			p.mu.Lock()
			o.file, o.reader, o.node = f, f, f.Node()
			if isGone {
				p.comesBack(o)
			}
			p.mu.Unlock()
			p.isEmptied(o)
			return nil
		} else if wire.CodeOf(err) != wire.CodeChanged {
			return err
		}
	}
}

// comesBack is for a new file at the name that this program has just taken away from the old one. The caller holds the lock.
func (p *programs) comesBack(o *opened) {
	delete(p.leaving, o.took)
	o.isGone, o.isNew, o.took = false, true, ""
	o.key = folded(o.path)
	p.files[o.key] = append(p.files[o.key], o)
}

// isEmptied notes that a program has emptied a file, which counts as a write of it.
func (p *programs) isEmptied(o *opened) {
	p.mu.Lock()
	defer p.mu.Unlock()
	o.isWritten, o.isAdded, o.isClosed = true, false, false
	o.writings++
	o.empties++
	for _, other := range p.files[o.key] {
		if other != o {
			other.empties++
		}
	}
}

// creates makes a new file or a new folder.
func (p *programs) creates(q question) (o *opened, isBelow bool, err error) {
	if p.ends() {
		return nil, false, errEnds
	}
	ctx, cancel := p.within()
	defer cancel()
	if err := p.whenLeft(ctx, q.at); err != nil {
		return nil, false, err
	}
	for try := 0; ; try++ {
		is, isBelow, err := p.tree.find(ctx, q.at)
		if err != nil {
			return nil, isBelow, err
		}
		if is.isThere {
			return p.hasCome(q)
		}
		if q.options&isForAFolder != 0 {
			n, err := p.writes.MakeFolder(ctx, is.folder, is.name, 0, q.by.Program)
			if err != nil {
				return nil, false, p.forName(is.folder, is.name, err)
			}
			p.tree.has(is.folder.Path, is.name, is.name)
			return &opened{node: n, path: is.real, by: q.by, isNew: true}, false, nil
		}
		how := q.how()
		how.IsNew, how.Mode = q.becomes() == makesNew, p.rightsFor(is)
		f, err := p.writes.Create(ctx, is.folder, is.name, how, q.by.Program)
		if err == nil {
			p.tree.has(is.folder.Path, is.name, is.name)
			// Who makes a file to write it has begun with that: if he is killed before his first write, nobody has said that the file is to be empty.
			begins := how.Write
			how.Write, how.Empty = true, true // as the core has it, also for a program that only wants to have made the file
			p.makes(f.Node())
			return &opened{node: f.Node(), path: is.real, by: q.by, how: how, file: f, reader: f, isNew: true, isWritten: begins, hasMemory: q.access&readsData != 0}, false, nil
		}
		if wire.CodeOf(err) != wire.CodeChanged || try == 2 {
			return nil, false, p.forName(is.folder, is.name, err)
		}
		p.tree.forgets(is.folder.Path)
	}
}

// hasCome is for a file that is there by now, although it was not when the driver has asked for it. It believes that the file is new.
func (p *programs) hasCome(q question) (o *opened, isBelow bool, err error) {
	if q.becomes() == makesNew || q.options&isForAFolder != 0 {
		return nil, false, errExists
	}
	if o, isBelow, err = p.opens(q); err != nil || !q.empties() {
		return o, isBelow, err
	}
	if o.node.Kind == wire.Folder {
		return nil, false, errExists
	}
	return o, false, p.overwrites(o)
}

// rights are who can use a file at the server.
type rights struct {
	mode fs.FileMode
	at   time.Time
}

// keepsRightsFor is how long the rights of a file wait for the next one with its name. Windows does the same with some other things that a program cannot take
// along, and calls it tunneling.
const keepsRightsFor = 15 * time.Second

// madeFor is how long a program can write a new file until it gives it the name of another one.
const madeFor = time.Hour

// rightsFor returns the rights that a new file gets with a name, or 0 if nobody knows any. No program of Windows sees who can use a file at the server, so
// none can give them to the file that it puts in the place of another one, as editors do it elsewhere. Without this, a letter that only its owner can read
// there would be open to all others after it was saved here.
func (p *programs) rightsFor(is place) fs.FileMode {
	if is.isThere {
		return is.node.Mode
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if had := p.had[folded(is.real)]; time.Since(had.at) < keepsRightsFor {
		return had.mode
	}
	return 0
}

// isMade reports whether a program has made a file here a short time ago. Then nobody has said who may use it.
func (p *programs) isMade(n volume.Node) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Since(p.made[n.File]) < madeFor
}

// makes notes a new file.
func (p *programs) makes(n volume.Node) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.made[n.File] = time.Now(); len(p.made)%1000 == 0 {
		maps.DeleteFunc(p.made, func(_ string, at time.Time) bool { return time.Since(at) >= madeFor })
	}
}

// loses notes the rights of a file that a program takes away from its name.
func (p *programs) loses(path string, n volume.Node) {
	if n.Kind != wire.File || n.Mode == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.had, func(_ string, had rights) bool { return time.Since(had.at) >= keepsRightsFor })
	p.had[folded(path)] = rights{n.Mode, time.Now()}
}

// forName is for the error about a new name. Servers say in many ways that it is too long for their disk, and some programs know what to do about that.
func (p *programs) forName(folder volume.Node, name string, err error) error {
	code := wire.CodeOf(err)
	if err != nil && (code == wire.CodeRemoteError || code == wire.CodeRemoteDenied || code == wire.CodeInternal) && len(name) > p.writes.Longest(folder) {
		return syscall.ENAMETOOLONG
	}
	return err
}

// saves waits for the disk of this computer, but not for ever. Then the work goes on without the program.
func (p *programs) saves(do func() error) error {
	saved := make(chan error, 1)
	p.working.Go(func() { saved <- do() })
	patience := time.NewTimer(waits)
	defer patience.Stop()
	select {
	case err := <-saved:
		return err
	case <-patience.C:
		return context.DeadlineExceeded
	}
}

// write takes what a program writes. off is volume.AtEnd for one that can only add something. isFromMemory says that the program has changed its memory of
// the file: Windows sends that through whichever open file it likes, also through one with which nobody can write.
func (p *programs) write(o *opened, data []byte, off int64, isFromMemory bool) (n int, err error) {
	ctx, cancel := p.within()
	defer cancel()
	if isFromMemory {
		w := p.writer(o)
		if w == nil {
			return p.writesLate(ctx, o, data, off)
		}
		o = w
	}
	f, err := p.changes(ctx, o)
	if err != nil {
		return 0, err
	}
	size := f.Node().Size
	if isFromMemory { // the last page has zeros behind the end of the file
		if off >= size {
			return 0, nil
		}
		data = data[:min(int64(len(data)), size-off)]
	}
	isLate := p.isWriting(o, off == volume.AtEnd || off >= size, isFromMemory)
	n, _, err = f.Write(ctx, data, off)
	if err == nil && isLate && !isFromMemory {
		// The rest of the content comes behind the program, and an error of it is one of this write: nobody hears one when he closes the file.
		if err = p.saves(f.Sync); errors.Is(err, context.DeadlineExceeded) {
			err = nil
		}
	}
	return n, p.fails(o, err)
}

// changes is content for a program that changes it. After an error, each later change has the same one: otherwise what comes behind the missing part would make
// a mix of the file.
func (p *programs) changes(ctx context.Context, o *opened) (volume.File, error) {
	f, err := p.content(ctx, o)
	if err != nil {
		return nil, p.fails(o, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return f, o.failed
}

// fails notes the error of a change, and returns it.
func (p *programs) fails(o *opened, err error) error {
	if err == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if o.failed == nil {
		o.failed = err
		o.isMissed = errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	}
	return err
}

// isWriting notes a write, and returns whether its program has to wait once for the rest of the content.
func (p *programs) isWriting(o *opened, isAdded, isFromMemory bool) (isLate bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	o.writings++
	o.isWritten = true
	o.isAdded = o.isAdded && isAdded
	o.isAfter = o.at != nil
	if o.isLater = o.isLater || isFromMemory && o.isClosed; !isFromMemory {
		o.isClosed = false
	}
	isLate = !o.hasWaited && !o.isNew && !o.how.Empty && o.size >= largeFile
	o.hasWaited = true
	return isLate
}

// writer returns an open file with which somebody can write to the same file, or nil.
func (p *programs) writer(o *opened) *opened {
	p.mu.Lock()
	defer p.mu.Unlock()
	if o.how.Write && o.wantsContent() {
		return o
	}
	var is *opened
	for _, other := range p.open {
		if other.how.Write && other.wantsContent() && other.node.File == o.node.File && (is == nil || other.isClosed) {
			is = other // rather one whose program has closed it: that is what Windows sends late, and the program can have been killed
		}
	}
	return is
}

// writesLate is for what a program has changed in its memory of a file, if nobody has that open any more who could write to it.
func (p *programs) writesLate(ctx context.Context, o *opened, data []byte, off int64) (int, error) {
	f, err := p.writes.OpenFor(ctx, p.now(o), volume.Access{Write: true}, o.by.Program)
	if err != nil {
		p.log.Error("a program has changed its memory of a file, and nobody can save that", "volume", p.volume, "path", o.path, "error", err)
		return 0, err
	}
	defer f.Close()
	size := f.Node().Size
	if off >= size {
		return 0, nil
	}
	n, _, err := f.Write(ctx, data[:min(int64(len(data)), size-off)], off)
	return n, errors.Join(err, f.Flush())
}

// setSize makes a file longer or shorter. isRoom says that the program only wants to have so much room for it, which can also cut it.
func (p *programs) setSize(o *opened, size int64, isRoom bool) error {
	ctx, cancel := p.within()
	defer cancel()
	f, err := p.changes(ctx, o)
	if err != nil {
		return err
	}
	switch now := f.Node().Size; {
	case size-now > p.writes.Room(): // before the program has copied most of it, and before half a file is in the list: those that copy delete what they have begun
		return volume.ErrFull
	case size == now, isRoom && size > now:
		return nil
	}
	p.isWriting(o, false, false)
	if err := p.fails(o, f.Truncate(ctx, size)); err != nil {
		return err
	}
	if size == 0 {
		p.isEmptied(o)
	}
	return nil
}

// setTime gives a file another time. Through an open file with which the program has written, that belongs to what it saves. Those of folders are accepted and
// stay as they are, as on Linux.
func (p *programs) setTime(o *opened, at time.Time) error {
	if o.node.Kind == wire.Folder {
		return nil
	}
	ctx, cancel := p.within()
	defer cancel()
	now := p.now(o)
	p.mu.Lock()
	var own []volume.File
	if o.at, o.isAfter = &at, false; o.file != nil && o.how.Write {
		own = append(own, o.file)
	}
	for _, other := range p.files[o.key] {
		if other != o && other.by.Program == o.by.Program && other.file != nil && other.how.Write && !other.isClosed {
			own = append(own, other.file)
		}
	}
	isGone, path := o.isGone, o.path
	p.mu.Unlock()
	if now.MTime != nil && ticks(*now.MTime) == ticks(at) {
		return nil
	}
	for _, f := range own {
		if err := f.SetTime(ctx, at); !errors.Is(err, errors.ErrUnsupported) {
			return err
		}
	}
	if isGone { // something else can have the name by now, and nobody finds this one any more
		return nil
	}
	n, _, _, err := p.look(ctx, path)
	if err != nil {
		return err
	}
	if n.File != now.File {
		return errBusy
	}
	return isBusy(p.writes.SetTime(ctx, n, at, o.by.Program))
}

// isBusy is for steps with a file that somebody else has changed since: on Windows, programs know the error for that as one of a file that another one uses.
func isBusy(err error) error {
	if err != nil && wire.CodeOf(err) == wire.CodeChanged {
		return errBusy
	}
	return err
}

// flush returns when the disk of this computer has everything that anybody has written to a file.
func (p *programs) flush(o *opened) error {
	if o.node.Kind == wire.Folder {
		return nil
	}
	ctx, cancel := p.within()
	defer cancel()
	f, err := p.content(ctx, o)
	if errors.Is(err, errNoFile) {
		return nil
	} else if err != nil {
		return err
	}
	p.mu.Lock()
	failed := o.failed
	p.mu.Unlock()
	if failed != nil { // the core has perhaps never heard of what is missing
		return failed
	}
	return p.saves(f.Sync)
}

// flushes is flush for everything that programs have written on the drive.
func (p *programs) flushes() error {
	var all []volume.File
	p.mu.Lock()
	for _, o := range p.open {
		if o.file != nil && o.isWritten {
			all = append(all, o.file)
		}
	}
	p.mu.Unlock()
	return p.saves(func() (err error) {
		for _, f := range all {
			err = errors.Join(err, f.Sync())
		}
		return err
	})
}

// deletes is the last moment in which a program can hear that something was not deleted, so it happens here, and not when the program closes the file.
//
// A program can also take it back until it closes the file. Those that do that have just made the file, and want to have it gone if they crash. So such a file
// goes only at its close: it is on this computer alone, and no server can say no.
func (p *programs) deletes(o *opened, isIt bool) error {
	p.mu.Lock()
	isGone, isNew := o.isGone, o.isNew && o.node.Kind == wire.File
	if isNew && !isGone {
		o.goes = isIt
	}
	p.mu.Unlock()
	switch {
	case isGone && isIt:
		return nil
	case isGone:
		return errLeaves
	case isNew || !isIt:
		return nil
	}
	return p.removes(o)
}

func (p *programs) removes(o *opened) error {
	if p.ends() && !o.isNew { // a new one that is to go would be sent, and it is only on this computer
		return errEnds
	}
	ctx, cancel := p.within()
	defer cancel()
	p.mu.Lock()
	path := o.path
	p.mu.Unlock()
	is, isBelow, err := p.tree.find(ctx, path)
	switch {
	case err != nil:
		return err
	case !is.isThere:
		return wire.Errorf(wire.CodePathNotFound, "%s is not there, %t", path, isBelow)
	case is.node.Kind != o.node.Kind:
		return errBusy
	case is.node.Kind == wire.Folder:
		err = p.writes.RemoveFolder(ctx, is.folder, is.name, o.by.Program)
	default:
		err = p.writes.Remove(ctx, is.folder, is.name, o.by.Program)
	}
	p.tree.has(is.folder.Path, path[strings.LastIndexByte(path, '\\')+1:], "") // also after an error, because it can have happened
	if err != nil {
		return isBusy(err)
	}
	p.loses(path, is.node)
	if is.node.Kind == wire.Folder {
		p.tree.forgetsAll()
	}
	key := folded(path)
	p.mu.Lock()
	defer p.mu.Unlock()
	if gone, isLeaving := p.leaving[key]; !isLeaving || gone != nil {
		p.leaving[key] = nil
	}
	o.isGone, o.took = true, key
	for _, other := range slices.Clone(p.files[key]) {
		p.losesKey(other)
		other.isGone = true
	}
	return nil
}

// marks is for an open that wants the file to go when the program closes it, whatever happens until then, as del does it. Nobody would hear an error at that moment.
// So a file of the server goes now, and the program goes on with one that has no name. If another program does not allow that, the driver says so next.
func (p *programs) marks(o *opened) error {
	p.mu.Lock()
	o.goes = true
	isRefused := slices.ContainsFunc(p.files[o.key], func(other *opened) bool { return other != o && !other.isCleaned && o.refuses(other) })
	p.mu.Unlock()
	if o.isNew || o.node.Kind == wire.Folder || isRefused {
		return nil
	}
	return p.removes(o)
}

// isFree says that Windows can give the name of something that was deleted to something new.
func (p *programs) isFree(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if gone, isLeaving := p.leaving[key]; isLeaving {
		if gone != nil {
			close(gone)
		}
		delete(p.leaving, key)
	}
}

// freeAfter is how long Windows needs at most to give a name free after the answer to a close. It does not say when it is done, but mostly it lets go of the
// file right after that.
const freeAfter = 100 * time.Millisecond

// renames gives something another name. from and to are paths as the program has them.
func (p *programs) renames(o *opened, from, to string, isOver bool) error {
	if p.ends() {
		return errEnds
	}
	ctx, cancel := p.within()
	defer cancel()
	if err := p.whenLeft(ctx, to); err != nil {
		return err
	}
	was, _, err := p.tree.find(ctx, from)
	if err != nil {
		return err
	}
	if !was.isThere {
		return wire.Errorf(wire.CodePathNotFound, "%s is not there", from)
	}
	is, isBelow, err := p.tree.find(ctx, to)
	if isBelow && wire.CodeOf(err) == wire.CodePathNotFound {
		return errNoFolder
	} else if err != nil {
		return err
	}
	last := func(path string) string { return path[strings.LastIndexByte(path, '\\')+1:] }
	name, real := last(to), is.real
	switch isSame := is.isThere && is.node.Path == was.node.Path; {
	case isSame: // only its spelling is another one
		real = strings.TrimSuffix(real, last(real)) + name
	case is.isThere && !isOver:
		return errExists
	case is.isThere:
		name = is.name // the one that it has at the server, in its own spelling
	}
	if mode := p.rightsFor(is); was.node.Kind == wire.File && mode != 0 && mode != was.node.Mode && p.isMade(was.node) {
		if err := p.writes.SetMode(ctx, was.node, mode, o.by.Program); err != nil {
			return isBusy(err)
		}
	}
	err = p.writes.Rename(ctx, was.folder, was.name, is.folder, name, !isOver, o.by.Program)
	p.tree.has(was.folder.Path, last(from), "") // both also after an error, because it can have happened
	p.tree.has(is.folder.Path, last(to), name)
	if err != nil {
		return isBusy(p.forName(is.folder, name, err))
	}
	written, isKnown := p.writes.Written(is.folder, name)
	if !isKnown {
		written = name
	}
	if was.node.Kind == wire.Folder {
		p.tree.forgetsAll()
	}
	p.loses(from, was.node)
	at := written
	if is.folder.Path != "" {
		at = is.folder.Path + "/" + written
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.follows(from, real, was.node.Path, at)
	return nil
}

// errNoFolder is path_not_found for a folder on the way, which programs hear as another error.
var errNoFolder = errors.New("the folder is not there")

// cleanUp is for the last handle of an open file: the program has closed it, or has ended, and then the system has. Nobody hears an error of it. Windows has
// sent before what programs have changed in their memory, if nobody else has the file open. What they change after that comes until closes.
func (p *programs) cleanUp(o *opened, isDeleted bool) {
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		o.isCleaned = true
	}()
	p.mu.Lock()
	o.isGiven = true
	goes, isGone, path := o.goes || isDeleted, o.isGone, o.path
	p.mu.Unlock()
	if goes && !isGone {
		if err := p.removes(o); err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
			p.log.Error("a program has left a file or a folder that was to go when it is closed, and it stays", "volume", p.volume, "path", path, "error", err)
		} else {
			isGone = true
		}
	}
	if isDeleted {
		key := folded(path)
		p.mu.Lock()
		if gone, isLeaving := p.leaving[key]; isLeaving && gone == nil {
			p.leaving[key] = make(chan struct{})
			time.AfterFunc(freeAfter, func() { p.isFree(key) })
		}
		p.mu.Unlock()
	}
	if o.isLeftBy(p) {
		return
	}
	p.mu.Lock()
	o.isClosed = true
	f, isWritten := o.file, o.isWritten && o.how.Write
	at := o.at
	if !o.isAfter {
		at = nil
	}
	p.mu.Unlock()
	if o.how.Write && o.hasMemory {
		p.waitsForRelease(o)
	}
	if f == nil || !isWritten && !o.isNew || isGone {
		return
	}
	err := p.saves(func() error {
		if at != nil { // as on every disk, what a program writes after it has set the time does not change that
			if err := f.SetTime(p.ctx, *at); err != nil && !errors.Is(err, errors.ErrUnsupported) {
				p.log.Debug("a file does not have the time that a program has set", "volume", p.volume, "path", path, "error", err)
			}
		}
		return f.Flush()
	})
	if err != nil {
		p.log.Error("the disk of this computer could not keep what a program has saved", "volume", p.volume, "path", path, "error", err)
	}
}

// isLeftBy notes how it is with a file whose program has ended. If that was killed while it wrote, it has not said that all of it is there, and half a file must
// not take the place of a good one. What was only added at the end leaves the good one in it.
//
// The system closes the files of a program before it says that it has ended. So one that has ended before cannot have closed this: it has given it to
// another one, and nobody knows of that.
func (o *opened) isLeftBy(p *programs) bool {
	p.mu.Lock()
	isAtWork := o.how.Write && o.isWritten && !o.isAdded
	hasMemory := o.how.Write && o.hasMemory
	p.mu.Unlock()
	if !isAtWork && !hasMemory || o.by.end() != isKilled {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	o.isEnded = true
	if isAtWork {
		p.leaves(o)
	}
	return isAtWork
}

// leaves writes down who else is at work on the file when a program is killed: each other writer, with the number of its writes, or -1 if it
// has not closed the file since the last one. The caller holds the lock.
func (p *programs) leaves(o *opened) {
	o.isLeft, o.isClosed = true, true // before the look at the others, or two that are killed at once would each take the other for one that goes on
	o.heirs, o.emptied = map[*opened]int{}, o.empties
	for _, other := range p.files[o.key] {
		if other == o || !other.isWritten {
			continue
		} else if !other.isClosed {
			o.heirs[other] = -1
		} else {
			o.heirs[other] = other.writings
		}
	}
}

// isHalf reports whether nobody has gone on with what a killed program has left, or has begun anew.
func (p *programs) isHalf(o *opened) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, other := range p.files[o.key] {
		if other != o && other.isWritten && !other.isClosed {
			return false // that one goes on, and says when it is whole
		}
	}
	for heir, writings := range o.heirs {
		if heir.writings != writings {
			return false
		}
	}
	return o.empties == o.emptied
}

// lookAgain is when Windows is asked for what a program has changed in its memory of a file that it has closed. By itself, Windows sends that only some minutes
// after the program has given the memory back, and nobody is told if it cannot be saved by then. As long as the program has it, nothing comes.
var lookAgain = []time.Duration{100 * time.Millisecond, 400 * time.Millisecond, time.Second}

func (p *programs) waitsForRelease(o *opened) {
	var looks func(i int)
	looks = func(i int) {
		time.AfterFunc(lookAgain[min(i, len(lookAgain)-1)], func() {
			p.mu.Lock()
			isOver, path := o.isReleased || p.ctx.Err() != nil || p.isEnding, o.path
			p.mu.Unlock()
			if !isOver {
				p.forgets(path, false)
				looks(i + 1)
			}
		})
	}
	looks(0)
}

// closes is for the end of an open file: nobody has it open or in his memory any more. What programs have written is whole then.
func (p *programs) closes(file uintptr) {
	p.mu.Lock()
	o := p.open[file]
	if o == nil {
		p.mu.Unlock()
		return
	}
	o.isReleased = true
	isOurs := o.how.Write && o.wantsContent()
	if !isOurs {
		delete(p.open, file)
		p.losesKey(o)
	}
	isRefused, r, took := o.isNew && !o.isGiven && !o.isGone, o.reader, o.took
	o.isComing = isOurs && o.hasMemory && len(p.files[o.key]) > 1
	isComing := o.isComing
	isMissed := o.isMissed && !o.isWritten
	if o.stop != nil && !o.isWritten && !isMissed {
		o.stop()
	}
	p.mu.Unlock()
	if took != "" {
		p.isFree(took)
	}
	if !isOurs {
		if r != nil {
			r.Close()
		}
		if isRefused {
			p.takesBack(o)
		}
		o.by.leaves()
		return
	}
	p.working.Go(func() {
		defer o.by.leaves()
		if isRefused {
			p.takesBack(o)
		}
		if isMissed {
			p.drop(file)
			p.waitsForNextTry(o)
		}
		if isComing {
			p.waitsForMemory(o)
		}
		p.finishes(o, false)
		p.drop(file)
	})
}

// comesWithin is how long Windows needs at most until it sends the next part of what a program has changed in its memory of a file, once it was asked for that. It
// does not say when it is done.
const comesWithin = 500 * time.Millisecond

// waitsForMemory is for what a program has changed in its memory of a file that somebody else has open too. It can come through that open file, and then Windows
// lets go of this one before it has sent anything. Without a wait, the version would be whole before, also if the program was killed in the middle of it.
func (p *programs) waitsForMemory(o *opened) {
	const most = 60 // times; a rename that waits for the server takes a second of it each time, and the others are for a program that never ends to change it
	for times := 1; ; times++ {
		p.mu.Lock()
		was, path := o.writings, o.path // it can have got another one meanwhile
		p.mu.Unlock()
		isTold := p.forgets(path, false)
		select {
		case <-time.After(comesWithin):
		case <-p.ctx.Done():
			return
		}
		p.mu.Lock()
		if isTold && o.writings == was || times == most {
			o.isComing = false
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
	}
}

// nextTry is how long the content of a file stays here for which a program did not want to wait any longer.
const nextTry = 2 * time.Minute

// waitsForNextTry goes on to fetch a file, although its program has given up its write and closed it. If it tries that once more, all of the file is here.
func (p *programs) waitsForNextTry(o *opened) {
	select {
	case <-o.ready:
	case <-p.ctx.Done():
		return
	}
	select {
	case <-time.After(nextTry):
	case <-p.ctx.Done():
	}
}

// takesBack is for something new that the driver could not give to its program.
func (p *programs) takesBack(o *opened) {
	if err := p.removes(o); err != nil {
		p.log.Warn("something new stays, although its program has heard an error", "volume", p.volume, "path", o.path, "error", err)
		return
	}
	p.isFree(folded(o.path))
}

func (p *program) leaves() {
	if p != nil && p.gives != nil {
		p.gives()
	}
}

// finishes ends an open file of a writer. isCut says that the drive goes away.
func (p *programs) finishes(o *opened, isCut bool) {
	if o.ready != nil {
		<-o.ready
	}
	is := o.by.end()
	p.mu.Lock()
	f := o.file
	isLeft := o.isLeft
	if o.isLater && !isLeft && (o.isEnded || is == isKilled || is == wasKilled) { // while it has changed its memory of the file
		p.leaves(o)
		isLeft = true
	}
	isOpen := o.isWritten && !isLeft && (isCut && (!o.isClosed || o.hasMemory && !o.isReleased) || o.isComing)
	isMissed := o.isMissed && o.isWritten
	p.mu.Unlock()
	switch {
	case f == nil:
	case isOpen || isMissed: // nobody knows whether its program was done, or something of it is missing
		f.Abandon(nil)
	case isLeft:
		f.Abandon(func() bool { return p.isHalf(o) })
	default:
		f.Close()
	}
}

// lets gives those who write a moment to end that, before the drive goes away. Nobody begins anything new then. Meanwhile Windows is asked for what programs have
// changed in their memory of a file. If it has not let go of a file after that, nobody knows whether all of it has come.
func (p *programs) lets(patience time.Duration) {
	const pause = 100 * time.Millisecond
	p.mu.Lock()
	p.isEnding = true
	p.mu.Unlock()
	end := time.Now().Add(patience)
	for asked := (time.Time{}); ; time.Sleep(10 * time.Millisecond) {
		// kept are the files that programs can have changed in their memory.
		isWriting, kept := false, []string(nil)
		p.mu.Lock()
		for _, o := range p.open {
			hasIt := o.how.Write && o.hasMemory && !o.isReleased
			isWriting = isWriting || o.isWritten && !o.isClosed || hasIt && o.isClosed || o.isComing
			if hasIt {
				kept = append(kept, o.path)
			}
		}
		p.mu.Unlock()
		if len(kept) > 0 && time.Since(asked) >= pause {
			if !isWriting && !asked.IsZero() {
				return
			}
			for i, path := range kept {
				if i == 0 || time.Now().Before(end) { // each one can take a second, see givesBack
					p.forgets(path, false)
				}
			}
			asked = time.Now()
		}
		if !isWriting && len(kept) == 0 || !time.Now().Before(end) {
			return
		}
	}
}

// goesAway is for when the drive has gone. What programs had not closed is not whole, and neither is what they still had in their memory.
func (p *programs) goesAway() {
	p.cancel()
	p.mu.Lock()
	all := p.open
	p.open = map[uintptr]*opened{}
	p.isEnding = true
	p.mu.Unlock()
	for _, o := range all {
		switch {
		case o.isReleased: // it is just at its end
		case o.how.Write && o.wantsContent():
			p.finishes(o, true)
			o.by.leaves()
		default:
			if o.reader != nil {
				o.reader.Close()
			}
			o.by.leaves()
		}
	}
	p.working.Wait()
}
