// Package nfsfront shows volumes as folders on macOS. The engine is a server for NFS on this computer, and the client of the system mounts it, without a
// driver and without root. See docs/design/volumes.md, section 12.
//
// What is said here about the client of macOS was read in its source (github.com/apple-oss-distributions/NFS, version 343.100.5).
package nfsfront

import (
	"context"
	"crypto/rand"
	"errors"
	"hash/maphash"
	"log/slog"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// patience is how long the client waits for an answer, and after that it is told to ask again, once. It does so after 4 seconds, and then it gets an answer
	// or an error. So a program waits for up to 44 seconds, which is longer than the core lets a server be silent.
	//
	// A second time would be wrong: the client pauses for 8 seconds then, counts the server as one that does not answer, and as long as that call lasts, all that
	// it remembers counts for every program, however old it is (nfs_request_finish, nfs_down, nfs_use_cache). Programs would get old content, and open a
	// folder that has no list. See "timeo" in front.go for how long an answer may take.
	patience = 20 * time.Second
	// owedFor is how long something is kept for somebody who was told to ask again.
	owedFor = 20 * time.Second
	// askedAgain and askedLast are after which time a call can be one that comes again. The client waits for 4 seconds before that.
	askedAgain, askedLast = 2 * time.Second, 10 * time.Second
	// moment is for what would be good to know, and is no reason to let a program wait.
	moment = 300 * time.Millisecond

	mostRead    = 128 << 10 // in one call. A slow line has to bring that before the client gives up
	mostListed  = 64 << 10
	longestName = 1023 // the client cuts what is longer
)

// handler answers the client of the system for one mount.
type handler struct {
	view   volume.View
	writes volume.Writable // the same one, or nil if programs can only read
	notes  volume.Noter    // hears what programs open where they can only read, or nil
	mac    volume.Program  // whoever reads or writes, see volume.Everybody
	volume string
	log    *slog.Logger
	uid    uint32
	gid    uint32
	system uint64 // the number of the file system
	key    []byte // for handles
	seed   maphash.Seed
	list   nfs3.Verifier
	root   *thing

	ctx  context.Context // until Close
	stop context.CancelFunc

	path string // to mount

	mu     sync.Mutex
	works  map[task]*work
	told   map[question][]time.Time // when somebody was told to ask again
	stamps uint32                   // see stamp
	things
	lists lists
	files files

	// For a volume in which programs can write, see pen.go and write.go.
	programs  programs
	pens      map[*pen]bool
	coming    map[nfs3.Handle]int     // the writes that run
	missed    map[nfs3.Handle]*missed // see hasCome
	begun     time.Time               // when a program has last begun with a file
	seen      map[int]bool            // the programs that one of the looks has found with a file here, until they end
	ended     map[int]bool            // during a look at all programs, those that have ended since it began, and whether they were killed. Otherwise nil
	deafens   func()                  // ends what the programs tell
	silly     map[silly]*thing
	warned    map[nfs3.Handle]warning // renames that were refused, by both folders and names
	poked     chan struct{}
	isTending bool
	awake     time.Time                // when this process has gone on last after it had stood still
	watcher   watcher                  // or nil
	isThere   func() bool              // reports whether the system has the mount, or nil
	said      map[nfs3.Handle][]writer // what that has heard last of those who write
	halted    chan struct{}            // closed when those go on who begin something new, or nil, see halts
	refusing  context.Context          // of all calls, see refuses
	refuse    context.CancelFunc
	isClosed  bool // if the mount goes now, the system has unmounted it without force, so every program has closed its files
	// asked counts the looks at names, and askedOther was the last one at the attributes of something ("._name"), see setsAside.
	asked, askedOther uint64

	looking   sync.Mutex // held during a look at the programs, and guards the next one
	lookAgain time.Time
	finishing sync.WaitGroup
	hasLeft   bool // the mount has gone, and all that was open has ended, see abandons
	finishers chan struct{}
}

var (
	_ nfs3.Handler = (*handler)(nil)
	_ nfs3.Knower  = (*handler)(nil)
)

// NewHandler returns what answers the client for a view, and the path to mount. The handler is also an io.Closer, for when the mount has gone.
func NewHandler(v volume.View, m volume.Mount) (nfs3.Handler, string) {
	h := newHandler(v, m)
	return h, h.path
}

func newHandler(v volume.View, m volume.Mount) *handler {
	h := &handler{
		view: v, volume: m.Volume, log: slog.Default(), uid: uint32(os.Getuid()), gid: uint32(os.Getgid()), key: make([]byte, 32), seed: maphash.MakeSeed(),
		path: exportPath(rand.Text(), m.Name), works: map[task]*work{}, told: map[question][]time.Time{},
		things: newThings(), lists: newLists(), files: newFiles(),
		programs: thesePrograms(), pens: map[*pen]bool{}, coming: map[nfs3.Handle]int{}, missed: map[nfs3.Handle]*missed{}, seen: map[int]bool{}, silly: map[silly]*thing{}, warned: map[nfs3.Handle]warning{},
		poked: make(chan struct{}, 1), finishers: make(chan struct{}, mostFinish),
	}
	h.mac = volume.Everybody(booted())
	h.notes, _ = v.(volume.Noter)
	if h.writes, _ = v.(volume.Writable); h.writes != nil {
		h.deafens = h.programs.hears(h.hasEnded)
	}
	rand.Read(h.key)
	rand.Read(h.list[:])
	h.system = h.numberOf("the file system")
	h.ctx, h.stop = context.WithCancel(context.Background())
	h.refusing, h.refuse = context.WithCancel(h.ctx)
	h.root = h.knows(nil, "", v.Root())
	return h
}

// logsTo says where it goes what somebody can want to know later. It is for before the first call.
func (h *handler) logsTo(log *slog.Logger) { h.log = log }

// Close gives everything back. Whoever still asks gets an error.
func (h *handler) Close() error {
	h.stop()
	h.mu.Lock()
	for _, f := range h.files.by {
		f.close(notConnected)
	}
	for _, l := range h.lists.by {
		l.forget.Stop()
	}
	h.lists = newLists()
	for _, t := range h.silly {
		if t.held != nil {
			go t.held.Close()
			t.held = nil
		}
	}
	h.mu.Unlock()
	h.abandons()
	h.files.closing.Wait()
	return nil
}

// longestShown is how many bytes a name in a path can have for the client.
const longestShown = 255

// exportPath is what mount_nfs asks for. Finder shows the last part of it as the name of the disk, so that is the name of the volume behind the random word.
// mount_nfs takes some signs for the end of a server or of a path, so others stand there.
func exportPath(word, name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/:,;\<>[]%@"`, r) || !unicode.IsGraphic(r) && !unicode.Is(unicode.Join_Control, r) { // the last ones hold an emoji together
			return '-'
		}
		return r
	}, name))
	for len(name) > longestShown {
		_, last := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-last]
	}
	if strings.Trim(name, ".") == "" {
		return "/" + word
	}
	return "/" + word + "/" + name
}

// Shown is a name in the form that the core has for this front (volume.Config.Shown). Programs of macOS ask for a letter with an accent in either form of
// Unicode, whatever a list has shown: those that use Cocoa take the two apart. Terminals and scripts write them as one.
func Shown(name string) string { return norm.NFC.String(name) }

// isOurs reports whether somebody is the user of this engine. The system says it honestly for all who come through the mount, also for root, which reads
// nothing here on Linux either.
func (h *handler) isOurs(by *nfs3.Caller) bool { return by != nil && by.UID == h.uid }

// Mount implements nfs3.Handler. The kernel asks for this as root, whoever has called mount_nfs (tried). The path is no secret: only this user and root can
// come to the server, see socket.go.
func (h *handler) Mount(_ context.Context, by *nfs3.Caller, path string) (nfs3.Handle, error) {
	isSystem := by != nil && by.UID == 0
	if norm.NFC.String(path) != norm.NFC.String(h.path) || !isSystem && !h.isOurs(by) || h.ctx.Err() != nil {
		return "", nfs3.ErrAcces
	}
	return h.root.handle, nil
}

// Unmounted implements nfs3.Handler. The client says that before it has unmounted anything, so only the table of mounts counts.
func (h *handler) Unmounted(string) {}

// question is a call as the client repeats it.
type question struct {
	call   string
	handle nfs3.Handle
	rest   string
}

// begins is for a call of the client, which has an answer in time. end has to run with the error of the call. If that would say for the second time to ask
// again, it says that the server does not answer, see patience.
func (h *handler) begins(ctx context.Context, q question) (limited context.Context, end func(err *error)) {
	began := time.Now()
	limited, cancel := context.WithTimeout(ctx, patience)
	h.mu.Lock()
	refusing := h.refusing
	h.mu.Unlock()
	stop := context.AfterFunc(refusing, cancel)
	return limited, func(err *error) {
		if !stop() && *err == nfs3.ErrJukebox {
			*err = nfs3.ErrIO
		}
		cancel()
		h.mu.Lock()
		defer h.mu.Unlock()
		i := slices.IndexFunc(h.told[q], func(at time.Time) bool { return began.Sub(at) > askedAgain && began.Sub(at) < askedLast })
		isAgain := *err == nfs3.ErrJukebox
		if isAgain { // this is why a program stands still, and nobody else says so
			h.log.Debug("a program waits for an answer about a folder", "volume", h.volume, "call", q.call, "for", time.Since(began).Round(time.Millisecond), "again", i >= 0)
		}
		switch {
		case isAgain && i >= 0: // or it is somebody else, but nobody has got an answer to this for as long
			*err = hostDown
		case isAgain:
			h.told[q] = append(h.told[q], time.Now())
			time.AfterFunc(askedLast+patience, func() {
				h.mu.Lock()
				defer h.mu.Unlock()
				if left := slices.DeleteFunc(h.told[q], func(at time.Time) bool { return time.Since(at) >= askedLast+patience }); len(left) > 0 {
					h.told[q] = left
				} else {
					delete(h.told, q)
				}
			})
		case i >= 0:
			h.told[q] = slices.Delete(h.told[q], i, i+1)
		}
	}
}

const (
	lookingUp, readingList, measuring = "look", "list", "measure"
	opening, syncing, changing        = "open", "sync", "change"
)

// task says what is being asked.
type task struct {
	what   string
	handle nfs3.Handle
	name   string
	at     string // for a step, the name in the folder with which it begins, or what of a file it sets. See outdates
}

// work is a question to the core that can take longer than the client waits.
type work struct {
	done   chan struct{}
	result any
	err    error
	isOver bool // the lock of the handler guards this one and the next one
	isOwed bool // somebody was told to ask again
}

// errMoment is the end of a moment. Nobody asks again after that.
var errMoment = errors.New("it was not there at once")

// patiently asks the core. The work goes on when the client was told to ask again, and whoever asks the same gets what comes of it. An error is kept for that
// too, and so is the size of a file: otherwise everybody would begin anew, and no program would ever hear it. So is what a step has done: the same one would
// find nothing any more. The core itself remembers lists for longer than the client waits.
// But that counts only until something else has happened there, see outdates.
func patiently[T any](ctx context.Context, h *handler, what task, ask func(ctx context.Context) (T, error)) (result T, err error) {
	h.mu.Lock()
	w := h.works[what]
	if w == nil {
		w = &work{done: make(chan struct{})}
		h.works[what] = w
		go func() {
			var result T
			err := error(nfs3.ErrIO)
			if what.what != changing && what.what != opening || !h.isTaken() {
				result, err = ask(context.WithValue(h.ctx, thisWork{}, w))
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			w.result, w.err, w.isOver = result, err, true
			close(w.done)
			if w.isOwed && (err != nil || what.what == measuring || what.what == changing) {
				time.AfterFunc(owedFor, func() {
					h.mu.Lock()
					defer h.mu.Unlock()
					h.forgets(what, w)
				})
			} else {
				h.forgets(what, w)
			}
		}()
	}
	h.mu.Unlock()
	select {
	case <-w.done:
	case <-ctx.Done():
		h.mu.Lock()
		w.isOwed = w.isOwed || context.Cause(ctx) != errMoment
		h.mu.Unlock()
		return result, nfs3.ErrJukebox
	}
	h.mu.Lock()
	h.forgets(what, w)
	h.mu.Unlock()
	return w.result.(T), w.err
}

// thisWork is the key for the work to which a context belongs.
type thisWork struct{}

// outdates forgets what steps with a name have done, because something else has happened there since. If a program is ended while it waits, or the client gives up,
// nobody comes for the answer, and the next one who asks for the same means what is there by now: an editor that saved once more heard that its rename had worked,
// and nothing had happened. That is also so for a step that the server has done, and whose answer is just on its way. The caller holds the lock, and ctx is that of
// the step that does something now.
func (h *handler) outdates(ctx context.Context, handle nfs3.Handle, at string) {
	mine, _ := ctx.Value(thisWork{}).(*work)
	for what, w := range h.works {
		if w != mine && what.what == changing && what.handle == handle && what.at == at {
			delete(h.works, what)
		}
	}
}

// forgets ends a work whose result somebody has got. The caller holds the lock.
func (h *handler) forgets(what task, w *work) {
	if h.works[what] == w {
		delete(h.works, what)
	}
}

// look asks the core for a name in a folder.
func (h *handler) look(ctx context.Context, folder *thing, name string) (volume.Node, error) {
	return patiently(ctx, h, task{what: lookingUp, handle: folder.id, name: name}, func(ctx context.Context) (volume.Node, error) {
		return h.view.Look(ctx, h.nodeOf(folder), name)
	})
}

// measure opens a file that seems to be empty, and returns it as it is then. The client reads no more than the size that it was told, so it would never ask
// for the content, and a program would make an empty copy without an error. A document of which nobody knows the size is read for that. An empty file can
// have got a content since the list.
func (h *handler) measure(ctx context.Context, folder *thing, name string, n volume.Node) (volume.Node, error) {
	return patiently(ctx, h, task{what: measuring, handle: folder.id, name: name + "\x00" + n.File}, func(ctx context.Context) (volume.Node, error) {
		for try := 0; ; try++ {
			r, err := h.view.Open(ctx, n)
			if err == nil {
				_ = r.Close()
				return n, nil
			}
			if wire.CodeOf(err) != wire.CodeChanged || try == 3 {
				return n, err
			}
			if n, err = h.view.Look(ctx, h.nodeOf(folder), name); err != nil || n.Kind != wire.File || n.Size > 0 {
				return n, err
			}
		}
	})
}

// Lookup implements nfs3.Handler.
func (h *handler) Lookup(ctx context.Context, dir nfs3.Handle, name string) (_ nfs3.Lookup, err error) {
	ctx, end := h.begins(ctx, question{"LOOKUP", dir, name})
	defer end(&err)
	folder, err := h.folder(ctx, dir)
	if err != nil {
		return nfs3.Lookup{}, err
	}
	is := folder
	switch name {
	case ".":
	case "..":
		if above, _ := h.place(folder); above != nil {
			is = above
		}
	default:
		var isOld bool
		is, isOld, err = h.find(ctx, folder, dir, name)
		h.hasAsked(name, is, err)
		if err != nil {
			return nfs3.Lookup{}, statusOf(err)
		}
		h.mu.Lock()
		is.isOver = false // the client gets its handle again: the version can be back
		h.mu.Unlock()
		if h.writes != nil && h.isSource(is) {
			return nfs3.Lookup{Handle: is.id, Attr: h.attrOf(is)}, nil
		}
		if isOld && h.nodeOf(is).Kind == wire.File {
			return nfs3.Lookup{Handle: is.id, Attr: h.attrOfOld(is)}, nil
		}
	}
	// There is nothing about the folder itself, see attrBeside.
	if h.nodeOf(is).Kind == wire.Folder {
		handle, attr := h.goesTo(ctx, is)
		return nfs3.Lookup{Handle: handle, Attr: attr}, nil
	}
	return nfs3.Lookup{Handle: is.id, Attr: h.attrOf(is)}, nil
}

// find looks for a name in a folder. isOld says that it comes from the last list, because nobody can say more: a program that has the folder open would not
// hear of an error, see offers.
func (h *handler) find(ctx context.Context, folder *thing, dir nfs3.Handle, name string) (is *thing, isOld bool, err error) {
	name = Shown(name)
	if h.writes != nil && isSilly(name) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if is = h.silly[silly{folder.id, name}]; is == nil {
			return nil, false, nfs3.ErrNoEnt
		}
		return is, false, nil
	}
	if isOfSystem(name) {
		if h.writes != nil {
			if n, isHere := h.writes.Here(h.nodeOf(folder), name); isHere {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.knows(folder, name, n), false, nil
			}
		}
		h.mu.Lock()
		isListed, isSaid := folder.shown.ofSystem[name]
		if l := h.lists.by[folder.id]; l != nil && !isSaid { // the last whole one, with which a program can be at work, while a later one has a gap where the name was
			isListed = l.ofSystem[name]
		}
		h.mu.Unlock()
		if !isListed {
			return nil, false, nfs3.ErrNoEnt
		}
	}
	// Only LOOKUP names the folder handle. isOnlyListed borrows one to
	// consult the last list, which does not mean the client used it.
	h.mu.Lock()
	h.walks(dir)
	h.mu.Unlock()
	n, err := h.lookOrOld(ctx, folder, dir, name)
	if isOld = err == errOld; isOld {
		if h.writes != nil && n.Kind == wire.File { // what a program has saved since is known. With the size from before, whoever reads it would get a part of it
			path := n.Path
			n = h.writes.Now(n)
			n.Path = path
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.knows(folder, name, n), true, nil
	}
	isUnreadable := false
	if err == nil && n.IsUnmeasured() {
		// The client can have given the handle of another version a new one, and then it does not ask again whether somebody may read, see Access.
		// If that is an error, or takes long, the name is there all the same: a program that goes through the folder would not hear of an error, and would not see
		// the file.
		is, unknown := h.measure(ctx, folder, name, n)
		if isUnreadable = unknown != nil && wire.CodeOf(unknown) != wire.CodePathNotFound; !isUnreadable {
			n, err = is, unknown
		}
	}
	if err != nil {
		return nil, false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	is = h.knows(folder, name, n)
	is.isUnreadable = isUnreadable && is.node.IsUnmeasured()
	return is, false, nil
}

// hasAsked notes in which order the client looks for names.
func (h *handler) hasAsked(name string, is *thing, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked++
	if strings.HasPrefix(name, "._") {
		h.askedOther = h.asked
	} else if err == nil {
		is.asked = h.asked
	}
}

// errOld says that something is from the last list of its folder.
var errOld = errors.New("nobody can say more than the last list")

// lookOrOld is look. If that is an error, and a program can have the folder open, it is errOld with what the last list has.
func (h *handler) lookOrOld(ctx context.Context, folder *thing, dir nfs3.Handle, name string) (volume.Node, error) {
	h.mu.Lock()
	var old *entry
	if l := h.last(folder, dir); l != nil {
		old = h.lineOf(l, name)
	}
	// Whoever goes through a large folder does not wait for each name.
	isTried := (!folder.shown.silent.IsZero() || !folder.shown.failed.IsZero()) && time.Since(folder.shown.tried) < freshFor
	h.mu.Unlock()
	if old == nil {
		return h.look(ctx, folder, name)
	}
	if isTried {
		return old.Node, errOld
	}
	limited, cancel := context.WithTimeoutCause(ctx, moment, errMoment)
	defer cancel()
	n, err := h.look(limited, folder, name)
	if err == nil {
		return n, nil
	}
	if wire.CodeOf(err) == wire.CodePathNotFound {
		now, isGone := h.whole(limited, folder)
		h.mu.Lock()
		isLost := folder.shown.isLost
		h.mu.Unlock()
		switch {
		case isGone != nil && !isLost: // the whole folder
		case isGone != nil, h.lineOf(now, name) == nil:
			return n, err
		default: // the list is from a moment ago, and the folder can have gone since. "ls" would leave out this name, and say nothing (tried)
			return old.Node, errOld
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.isWithout(folder, err)
	return old.Node, errOld
}

// GetAttr implements nfs3.Handler. ErrStale makes the client look for the name again, and a program that is just opening the file notices nothing. Only one
// that has it open gets the error, so nobody reads on in another version. For a folder see openable.
func (h *handler) GetAttr(ctx context.Context, handle nfs3.Handle) (_ *nfs3.Attr, err error) {
	ctx, end := h.begins(ctx, question{"GETATTR", handle, ""})
	defer end(&err)
	t, err := h.thing(ctx, handle)
	if err != nil {
		return nil, err
	}
	if h.nodeOf(t).Kind == wire.Folder {
		return h.openable(ctx, t, handle)
	}
	h.mu.Lock()
	h.walksIn(t.folder)
	h.mu.Unlock()
	if h.writes != nil && h.isSource(t) {
		return h.attrOf(t), nil
	}
	isOpen, isRead := h.isOpen(t)
	if isRead {
		return h.attrOf(t), nil
	}
	limited := ctx
	if isOpen {
		var cancel context.CancelFunc
		limited, cancel = context.WithTimeoutCause(ctx, moment, errMoment)
		defer cancel()
	}
	err = h.isSame(limited, t)
	if err == nil || err != nfs3.ErrStale && isOpen { // a film must not end because the list of its folder takes too long, and what is read is checked by itself
		return h.attrOf(t), nil
	}
	if h.isOnlyListed(limited, t) && !h.isOver(t) {
		h.refreshes(t)
		return h.attrOfOld(t), nil
	}
	return nil, err
}

// isOnlyListed reports whether nobody can say more about something than the last list of its folder, and a program can be going through that. The client asks for the
// attributes of each name that it knows already, without a look for it, and the program would not see a name for which that is an error, see lookOrOld.
func (h *handler) isOnlyListed(ctx context.Context, t *thing) bool {
	h.mu.Lock()
	folder, name, dir, isListed := t.folder, t.name, nfs3.Handle(""), false
	for _, dir = range append([]nfs3.Handle{folder.id}, folder.others...) {
		if l := h.last(folder, dir); l != nil {
			is := h.lineOf(l, name)
			isListed = is != nil && is.File == t.node.File
			if isListed && t.node.Kind == wire.Folder {
				h.walksIn(t.folder)
			}
			break
		}
	}
	h.mu.Unlock()
	if !isListed {
		return false
	}
	_, err := h.lookOrOld(ctx, folder, dir, name)
	return err == errOld
}

// isSame looks for a name again, and is ErrStale if it is something else by now.
func (h *handler) isSame(ctx context.Context, t *thing) error {
	folder, name := h.place(t)
	n, err := h.look(ctx, folder, name)
	if err != nil {
		if gone(err) == nfs3.ErrStale && h.follows(ctx, t) {
			return nil
		}
		return gone(err)
	}
	h.mu.Lock()
	isSame := t.takes(n)
	h.mu.Unlock()
	if !isSame && !h.follows(ctx, t) {
		h.mu.Lock()
		t.isOver = true
		h.mu.Unlock()
		return nfs3.ErrStale
	}
	return nil
}

// isOver reports whether the client has heard that a version of a file is over. Then it gives the file another handle, and goes by that no program can open it with
// the old one meanwhile (read: nfs_refresh_fh). If the last list spoke for that one after all, a program could, and would read on in the next version.
func (h *handler) isOver(t *thing) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return t.isOver
}

// follows looks for a file in its folder under another name: a program can have given it that through another volume, where this front hears nothing of it.
func (h *handler) follows(ctx context.Context, t *thing) bool {
	folder, _ := h.place(t)
	if h.writes == nil || folder == nil || h.nodeOf(t).Kind != wire.File {
		return false
	}
	l, err := h.listed(ctx, folder)
	if err != nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(l.entries, func(e entry) bool { return e.File == t.node.File })
	if i < 0 {
		return false
	}
	h.puts(t, folder, l.entries[i].Name)
	t.node = l.entries[i].Node
	return true
}

// Access implements nfs3.Handler. The client asks before the first open of a file, and then again after a minute. It wants all rights at once.
//
// For a folder see mayEnter. For a file, the answer has no attributes, because the client would take them for new ones and not ask whether the file is still the
// same. But if the size was found out for this call, they are what the client needs. Nobody can have read anything of the file before, so the handle can go over
// to what the file is now.
func (h *handler) Access(ctx context.Context, by *nfs3.Caller, handle nfs3.Handle, wants nfs3.Access) (_ nfs3.Access, _ *nfs3.Attr, err error) {
	ctx, end := h.begins(ctx, question{"ACCESS", handle, ""})
	defer end(&err)
	t, err := h.thing(ctx, handle)
	if err != nil {
		return 0, nil, err
	}
	n := h.nodeOf(t)
	if !h.isOurs(by) {
		// Before Finder copies or deletes a folder, filecoordinationd looks at its path, and that runs as root. It needs the way there, and nothing of what is in
		// a folder or a file. So nothing is asked of the server for that, besides the names on the way.
		if isSystem := by != nil && by.UID == 0; isSystem && n.Kind == wire.Folder {
			return wants & nfs3.AccessLookup, nil, nil
		}
		return 0, nil, nil
	}
	if n.Kind == wire.Folder {
		may, attr, err := h.mayEnter(ctx, t, handle)
		return wants & may, attr, err
	}
	may := wants & nfs3.AccessRead
	if h.writes != nil { // who may write there is for the server to say, and it does that when somebody opens the file for it
		may = wants & (nfs3.AccessRead | nfs3.AccessModify | nfs3.AccessExtend)
	}
	if wants&nfs3.AccessRead == 0 || n.Size > 0 || h.writes != nil && h.isSource(t) {
		return may, nil, nil
	}
	folder, name := h.place(t)
	now, err := h.measure(ctx, folder, name, n)
	if err == nil && now.Kind != wire.File {
		err = nfs3.ErrStale
	}
	if err != nil && (h.writes == nil || gone(err) == nfs3.ErrStale || gone(err) == nfs3.ErrJukebox) {
		return 0, nil, gone(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil { // nobody can read it, but a program can write all of it anew. Each read is an error, see isUnreadable
		t.isUnreadable = true
		return may, h.attr(t), nil
	}
	return may, h.attr(h.becomes(t, now)), nil
}

// ReadLink implements nfs3.Handler. There are no links: the core shows them as what they lead to.
func (h *handler) ReadLink(ctx context.Context, handle nfs3.Handle) (_ string, _ *nfs3.Attr, err error) {
	ctx, end := h.begins(ctx, question{"READLINK", handle, ""})
	defer end(&err)
	if _, err := h.thing(ctx, handle); err != nil {
		return "", nil, err
	}
	return "", nil, nfs3.ErrInval
}

// FSStat implements nfs3.Handler. For what the server does not say, there is much room.
func (h *handler) FSStat(ctx context.Context, handle nfs3.Handle) (_ nfs3.FSStat, err error) {
	ctx, end := h.begins(ctx, question{"FSSTAT", handle, ""})
	defer end(&err)
	if _, err := h.thing(ctx, handle); err != nil {
		return nfs3.FSStat{}, err
	}
	space := h.view.Space(ctx)
	total := int64(1 << 50)
	if space.Total != nil {
		total = max(*space.Total, 0)
	}
	free := total
	if space.Free != nil {
		free = max(*space.Free, 0)
	}
	if space.Total == nil {
		total = max(total, free)
	}
	free = min(free, total)
	available := free
	if h.writes != nil { // programs that ask before they copy believe it
		available = min(free, max(h.writes.Room(), 0))
	}
	return nfs3.FSStat{TotalBytes: uint64(total), FreeBytes: uint64(free), AvailableBytes: uint64(available)}, nil
}

// FSInfo implements nfs3.Handler.
func (h *handler) FSInfo(ctx context.Context, handle nfs3.Handle) (_ nfs3.FSInfo, err error) {
	ctx, end := h.begins(ctx, question{"FSINFO", handle, ""})
	defer end(&err)
	if _, err := h.thing(ctx, handle); err != nil {
		return nfs3.FSInfo{}, err
	}
	return nfs3.FSInfo{
		MostRead: mostRead, BestRead: mostRead, MostWrite: mostRead, BestWrite: mostRead, BestList: mostListed, MostSize: math.MaxInt64, TimeStep: time.Nanosecond,
		CanSetTime: h.writes != nil,
	}, nil
}

// PathConf implements nfs3.Handler.
func (h *handler) PathConf(ctx context.Context, handle nfs3.Handle) (_ nfs3.PathConf, err error) {
	ctx, end := h.begins(ctx, question{"PATHCONF", handle, ""})
	defer end(&err)
	if _, err := h.thing(ctx, handle); err != nil {
		return nfs3.PathConf{}, err
	}
	return nfs3.PathConf{MostLinks: 1, LongestName: longestName, KeepsCase: true, RefusesLongName: true}, nil
}

// isSource reports whether a file has an open file of its own here, with what programs write to it, or because it has lost its name. Then nobody has to look for
// it by that.
func (h *handler) isSource(t *thing) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return t.source() != nil || t.isGone
}

// gone is the error for a handle: what is not there any more has no name for whoever has only that.
func gone(err error) error {
	if s := statusOf(err); !errors.Is(s, nfs3.ErrNoEnt) {
		return s
	}
	return nfs3.ErrStale
}
