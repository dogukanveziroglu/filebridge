package winfspfront

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is what programs have open in a volume, and write.go what they change there. Both follow what the driver asks, see
// docs/design/volumes.md, section 13, and need nothing of Windows itself, so their rules are tried on every system.

// The rights with which a program opens something, and what it wants of it, as Windows has them.
const (
	readsData   = 0x1 // or the list of a folder
	writesData  = 0x2
	appendsData = 0x4
	deletes     = 0x10000 // or gives it another name

	sharesReads, sharesWrites, sharesDeletions = 1, 2, 4

	isForAFolder = 0x1
	goesAtClose  = 0x1000 // the file is deleted when its last handle is closed
)

// What becomes of a file that is there already. The driver has it in the upper eight bits of the options.
const (
	supersedes = iota
	opensOld
	makesNew
	opensOrMakes
	overwrites
	overwritesOrMakes
)

const (
	// stands is after how long the driver gives up a call for which there was no thread. Less than a minute is not possible.
	stands = time.Minute
	// leavesFor is how long an open waits for the end of an older version of the file, see makesRoom.
	leavesFor = time.Second
)

// waits is how long one call has. Tests change it.
var waits = 45 * time.Second

// openPatience is how long an open waits for the content of a file that its program wants to change. After that it comes behind the program, and what needs
// it waits. Whoever renames something waits for all opens on the drive, and everybody who opens something waits behind him. Tests change it.
var openPatience = 10 * time.Second

// probePatience is the same for a program that can only write to the file, so it cannot change it in its memory, and hears every error with a write. copy opens
// each file like that before it replaces it, and writes nothing.
const probePatience = 300 * time.Millisecond

// question is an open, as the driver asks it.
type question struct {
	at              string // such as \docs\a.txt
	access, options uint32
	shares          uint32 // what others may do with the file meanwhile
	by              *program
}

func (q question) becomes() uint32 { return q.options >> 24 }

func (q question) empties() bool {
	is := q.becomes()
	return is == supersedes || is == overwrites || is == overwritesOrMakes
}

func (q question) how() volume.Access {
	const both = writesData | appendsData
	return volume.Access{Write: q.access&both != 0, Append: q.access&both == appendsData}
}

// program is who has opened something.
type program struct {
	volume.Program
	pid   uint32     // also if nobody can say more of it
	is    func() end // how it is at this moment; nil if nobody can say that
	gives func()     // what the front has of it
}

// end is how a program is, or has ended.
type end int

const (
	lives     end = iota
	isDone        // it has said that it is done, and the system closes for it what it has open
	isKilled      // the same, but it has not said that
	hasGone       // it had ended before, so it was somebody else who has closed something of it
	wasKilled     // the same, and it was killed
)

func (e end) String() string {
	return [...]string{"lives", "is done", "is killed", "had ended", "was killed before"}[e]
}

func (p *program) end() end {
	if p == nil || p.is == nil {
		return lives
	}
	return p.is()
}

// opened is a file or a folder that a program has open.
type opened struct {
	by             *program
	how            volume.Access
	access, shares uint32
	size           int64 // of the file, when it was opened

	// The lock of programs guards all of these.
	node   volume.Node   // of a file whose content nobody wants, or that is still on its way; its File never changes
	path   string        // as the folders have it, such as \docs\a.txt
	key    string        // the folded path of a file, for programs.files; empty if it has lost its name
	reader volume.Reader // of a file whose content somebody wants
	names  *names        // of a folder, as they were at the open

	// The rest is only for a volume in which programs can write.
	file       volume.File   // the same as reader
	ready      chan struct{} // closed when the content is there, or notOpen says why not; nil if nobody has to wait
	notOpen    error
	stop       func() // ends the wait for the content
	failed     error  // of a change, and then all later ones have it too
	isNew      bool   // this program has made it with this open
	isGiven    bool   // the program has got it: if anything is in the way, the driver takes it back without a word, but for the Close
	isGone     bool   // it was deleted, or something else has its name
	goes       bool   // it is deleted when the program closes it
	took       string // the folded path at which it has deleted something, which nobody can use before it has closed that
	at         *time.Time
	isAfter    bool // something was written since the program has set that time
	isWritten  bool
	isAdded    bool // all that was written was added at the end of what was there
	isMissed   bool // the core has never heard of a write that has failed
	isLater    bool // something of the memory of the program was written after it has closed the file
	isClosed   bool // the program has closed it, and written nothing since
	isCleaned  bool // the same, and Windows has heard that all of it is on the disk: until then, it lets nobody have the file who is in the way of this one
	isLeft     bool // the program was killed before
	isEnded    bool // the same, and perhaps it has not written anything: what it has changed in its memory can still come
	hasWaited  bool // for the rest of the content, see write
	isReleased bool // Windows has let go of it
	isComing   bool // the same, but what the program has changed in its memory can still come, through an open file of somebody else
	hasMemory  bool // the program can change its memory of the file: that needs the right to read it too
	writings   int
	empties    int // how often anybody has emptied the file since the open
	heirs      map[*opened]int
	emptied    int
}

// wantsContent says that whoever maps the file would see it.
func (o *opened) wantsContent() bool { return o.ready != nil || o.how.Empty || o.reader != nil }

// programs is what programs have open in one volume.
type programs struct {
	volume string
	tree   *tree
	writes volume.Writable // nil if programs can only read there
	log    *slog.Logger
	ctx    context.Context // ends with the volume, and all calls that wait with it
	cancel func()
	// givesBack makes Windows write what programs have changed in their memory of a file, as far as they have given that back, and forget what no program uses
	// any more. It waits for all calls about that file, so none of them may use it. isNew says that the file has another content now. It returns whether Windows
	// does that: not while somebody waits to give anything on the drive another name.
	givesBack func(path string, isNew bool) bool

	mu    sync.Mutex
	open  map[uintptr]*opened // by the context that WinFsp has for it
	last  uintptr
	files map[string][]*opened // the files among them, by the folded path
	// leaving are the folded paths of what was deleted, as long as Windows does not give the name to anything new. The channel is closed when it does; it is nil
	// as long as the program that has deleted it has it open.
	leaving map[string]chan struct{}
	// had are the rights of files that programs have just taken away from a name, by the folded path, see rightsFor.
	had map[string]rights
	// made are the files that programs have made here, by their File, and when.
	made     map[string]time.Time
	isEnding bool // nobody can begin anything new
	telling  sync.Mutex
	working  sync.WaitGroup // the last steps of files that programs have closed
}

// refuses reports whether the driver does not let two programs have a file open together. It says that only after the front has opened it.
func (o *opened) refuses(other *opened) bool {
	isIn := func(one, shares uint32) bool {
		return one&readsData != 0 && shares&sharesReads == 0 || one&(writesData|appendsData) != 0 && shares&sharesWrites == 0 || one&deletes != 0 && shares&sharesDeletions == 0
	}
	const content = readsData | writesData | appendsData | deletes // whoever only looks at the size or the time is in nobody's way
	return o.access&content != 0 && other.access&content != 0 && (isIn(o.access, other.shares) || isIn(other.access, o.shares))
}

func newPrograms(id string, v volume.View, logger *slog.Logger, givesBack func(path string, isNew bool) bool) *programs {
	p := &programs{volume: id, tree: newTree(v), log: logger, givesBack: givesBack, open: map[uintptr]*opened{}, files: map[string][]*opened{}, leaving: map[string]chan struct{}{}, had: map[string]rights{}, made: map[string]time.Time{}}
	p.writes, _ = v.(volume.Writable)
	p.ctx, p.cancel = context.WithCancel(context.Background())
	return p
}

// within is for one call of a program, which nobody can end while it waits: the driver cannot take back what it has given to the front. The core gives
// up after 30 seconds by itself, but a call in a line can wait for longer.
func (p *programs) within() (context.Context, context.CancelFunc) {
	return context.WithTimeout(p.ctx, waits)
}

// look is tree.look, but for what was just deleted.
func (p *programs) look(ctx context.Context, at string) (n volume.Node, real string, isBelow bool, err error) {
	if err := p.whenLeft(ctx, at); err != nil {
		return n, "", false, err
	}
	n, real, isBelow, err = p.tree.look(ctx, at)
	if err == nil && p.writes != nil && n.Kind == wire.File {
		n = p.writes.Now(n)
	}
	return n, real, isBelow, err
}

// whenLeft returns errLeaves for a path at which something was deleted that its program still has open. As soon as it has closed it, Windows needs a moment
// until it gives the name to something else, and whoever wants to make that waits.
func (p *programs) whenLeft(ctx context.Context, at string) error {
	p.mu.Lock()
	if len(p.leaving) == 0 {
		p.mu.Unlock()
		return nil
	}
	gone, isLeaving := p.leaving[folded(at)]
	p.mu.Unlock()
	switch {
	case !isLeaving:
		return nil
	case gone == nil:
		return errLeaves
	}
	select {
	case <-gone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// opens is for files and folders that are there.
//
// The list of a folder is taken here, and an error of it is one of the open, also if only something in it is missing. What comes later goes to
// programs that have begun with a list, and many of them do not look at the end of it.
func (p *programs) opens(q question) (o *opened, isBelow bool, err error) {
	ctx, cancel := p.within()
	defer cancel()
	for try := 0; ; try++ {
		n, real, isBelow, err := p.look(ctx, q.at)
		if err != nil {
			return nil, isBelow, err
		}
		o = &opened{node: n, path: real, by: q.by, size: n.Size}
		if n.Kind == wire.Folder {
			if q.access&readsData != 0 { // which is the right to list a folder too
				if p.writes != nil {
					p.writes.Lists(n, q.by.Program)
				}
				o.names = p.tree.now(ctx, n)
				return o, false, o.names.err
			}
			return o, false, nil
		}
		if p.writes == nil {
			err = p.opensToRead(ctx, o, q)
		} else {
			err = p.opensContent(ctx, o, q)
		}
		if err == nil {
			return o, false, nil
		}
		// The file has changed since the list, or it is one of which nobody knew the size. Whoever looks again gets the new one.
		if wire.CodeOf(err) != wire.CodeChanged || try == 2 {
			return nil, false, err
		}
		p.tree.forgets(folderOf(n.Path))
	}
}

func (p *programs) opensToRead(ctx context.Context, o *opened, q question) (err error) {
	if q.access&readsData == 0 {
		return nil
	}
	if o.reader, err = p.tree.view.Open(ctx, o.node); err != nil {
		return err
	}
	if v, isNoter := p.tree.view.(volume.Noter); isNoter {
		v.Opened(ctx, o.node, o.reader, q.by.Program)
	}
	return nil
}

// makesRoom is for an open that wants to have the content, and returns whether it can. For Windows, all that have one path open have one file, and it gives
// them the same memory if they map it. As long as somebody has an older version there, a program that maps the new one would find the old content, and no error.
//
// So Windows is asked to give back what no program uses any more. It keeps that long after the program has closed the file. If somebody still has the old
// version then, the new one cannot be opened, as if that program had locked it: nobody can see from here whether it is in his memory.
func (p *programs) makesRoom(o *opened) bool {
	isHeld := func() (byOther, isWeak bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, other := range p.files[o.key] {
			if other == o || !other.wantsContent() || other.isReleased {
				continue
			}
			byOther = byOther || other.node.File != o.node.File
			isWeak = isWeak || o.node.IsWeak // then nobody can say whether they are the same
		}
		return byOther, isWeak
	}
	byOther, isWeak := isHeld()
	if !byOther && !isWeak {
		return true
	}
	p.forgets(o.path, true)
	for end := time.Now().Add(leavesFor); byOther; byOther, _ = isHeld() {
		if time.Now().After(end) || p.ctx.Err() != nil {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// forgets is givesBack, for one after the other.
func (p *programs) forgets(path string, isNew bool) bool {
	p.telling.Lock()
	defer p.telling.Unlock()
	return p.givesBack == nil || p.ctx.Err() == nil && p.givesBack(path, isNew)
}

// keep is for an open that has worked. at is the path that the program has named. The driver takes no other one from the front but in the spelling of its letters, and
// knows the file by that from then on.
func (p *programs) keep(o *opened, at string) uintptr {
	p.mu.Lock()
	defer p.mu.Unlock()
	if folded(o.path) != folded(at) {
		o.path = at
	}
	if o.node.Kind == wire.File {
		o.key = folded(o.path)
		for _, other := range p.files[o.key] { // whoever only asks for the size and the time gets those of the new version
			if !other.wantsContent() {
				other.node = o.node
			}
		}
		p.files[o.key] = append(p.files[o.key], o)
	}
	p.last++
	p.open[p.last] = o
	return p.last
}

// node is what is open, as it is at this moment.
func (p *programs) node(file uintptr) (n volume.Node, isThere bool) {
	o := p.get(file)
	if o == nil {
		return volume.Node{}, false
	}
	return p.now(o), true
}

func (p *programs) now(o *opened) volume.Node {
	p.mu.Lock()
	n, f, isGone := o.node, o.file, o.isGone
	p.mu.Unlock()
	switch {
	case f != nil:
		return f.Node()
	case p.writes != nil && n.Kind == wire.File && !isGone:
		return p.writes.Now(n)
	}
	return n
}

// read returns less than was asked for only at the end of the file, and io.EOF behind it.
func (p *programs) read(o *opened, to []byte, off int64) (n int, err error) {
	ctx, cancel := p.within()
	defer cancel()
	var r volume.Reader
	size := func() int64 { return o.node.Size }
	if p.writes != nil {
		f, err := p.content(ctx, o) // and not o.reader, which can still be on its way
		if err != nil {
			return 0, err
		}
		r, size = f, func() int64 { return f.Node().Size }
	} else if r = o.reader; r == nil {
		return 0, errNoFile
	}
	is := size()
	if off >= is {
		return 0, io.EOF
	}
	want := int(min(int64(len(to)), is-off))
	n, err = r.ReadAt(ctx, to[:want], off)
	switch {
	case n == want:
		return n, nil
	case err != nil && err != io.EOF:
		return n, err
	case off+int64(n) < size(): // a program would take it for the end of the file
		return n, wire.Errorf(wire.CodeRemoteError, "%s ends too early", o.node.Path)
	case n == 0:
		return 0, io.EOF
	}
	return n, nil // somebody has made it shorter meanwhile
}

func (p *programs) get(file uintptr) *opened {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.open[file]
}

// drop forgets an open file. What else happens with it is for the caller.
func (p *programs) drop(file uintptr) *opened {
	p.mu.Lock()
	defer p.mu.Unlock()
	o := p.open[file]
	delete(p.open, file)
	if o != nil {
		p.losesKey(o)
	}
	return o
}

// losesKey takes a file out of those with its path. The caller holds the lock.
func (p *programs) losesKey(o *opened) {
	if o.key == "" {
		return
	}
	if left := slices.DeleteFunc(p.files[o.key], func(other *opened) bool { return other == o }); len(left) > 0 {
		p.files[o.key] = left
	} else {
		delete(p.files, o.key)
	}
	o.key = ""
}

// follows gives what is open another path, because it or a folder above it has got another name. at is the new path at the server of what had the old one
// there. What was open at the new path has lost its name. The caller holds the lock.
func (p *programs) follows(from, to string, was, at string) {
	old, now := folded(from), folded(to)
	for _, o := range slices.Clone(p.files[now]) {
		if old != now {
			p.losesKey(o)
			o.isGone = true
		}
	}
	for _, o := range p.open {
		rest, isIt := under(o.path, old)
		if !isIt || o.isGone {
			continue
		}
		o.path = to + rest
		if below, isIn := strings.CutPrefix(o.node.Path, was); isIn {
			o.node.Path = at + below
		}
		if o.key != "" {
			p.losesKey(o)
			o.key = folded(o.path)
			p.files[o.key] = append(p.files[o.key], o)
		}
	}
}

// under returns what of a path is behind another one, which is folded, if it is at that or below it.
func under(path, above string) (rest string, isIt bool) {
	parts := strings.Count(above, `\`)
	end := len(path)
	for i := range path {
		if path[i] != '\\' {
			continue
		}
		if parts == 0 {
			end = i
			break
		}
		parts--
	}
	return path[end:], folded(path[:end]) == above
}
