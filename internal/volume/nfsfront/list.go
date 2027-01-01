package nfsfront

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// listFor is how long a list is kept that nobody uses any more, and freshFor how old one can be for whoever begins. For so long after a yes, see enteredFor,
	// a folder has something for programs that open it while its server is silent.
	listFor, freshFor = enteredFor, time.Second
	// knownFor is how old a list can be if it says more than names, see ReadDir.
	knownFor = time.Minute
	// mostNames is how many names of lists are kept, and mostLists of how many folders. The last list stays, whatever its size, and so do those with which
	// somebody goes on (within busyFor), and those of folders that a program can just have opened (within atWorkFor: the client asks for the attributes once a
	// second), up to mostBusy names: a program does not hear that the rest of a list cannot be had.
	mostNames, mostLists, mostBusy = 50_000, 500, 1_000_000
	busyFor, atWorkFor             = 10 * time.Second, 2500 * time.Millisecond
	// checkedAtMost is how long a folder that nobody lists goes without a look whether its list is still the same.
	checkedAtMost = time.Minute

	// enteredFor is how long after a yes to the question whether a folder may be opened a program can open it without that question. The client goes by the yes for
	// a minute (nfs_access_cache_timeout), and then it can wait for the attributes, see patience.
	enteredFor = time.Minute + 2*patience + 10*time.Second
	// openedFor is how long after the last attributes of a folder a program can have opened it, and not begun with its list. The client goes by them until the
	// next full second. It is a little more, because of the way between the two.
	openedFor = 1250 * time.Millisecond
	// walksFor is how long after the last question about something in a folder a program can still be going through it. The system looks for one name after the
	// other then, but a busy Mac can stand still in between.
	walksFor = time.Minute
	// listPart is how much a program gets of a folder at once, at least, and perName what a name needs of it besides its letters (getattrlistbulk with the buffer
	// of fts, which has twice as much). For each further part the system asks once more whether the program may read the folder.
	listPart, perName = 16 << 10, 200
	// silentFor is how long the last list counts while a server says nothing. The core gives up after 30 seconds, and then it is an error.
	silentFor = 40 * time.Second
)

// entry is a line of a list with the place where the list goes on after it.
type entry struct {
	volume.Named
	cookie uint64
}

// listing is a folder in the order of the cookies.
//
// A cookie comes out of the name alone, and not out of its place in the list. So a client can go on with a list that has changed meanwhile, or that was
// forgotten: it gets every name that was there all the time, and each of them once. ErrBadCookie is no way out: for that the client of macOS says that the
// folder has ended, without an error, and a program that mirrors it would delete the rest of its copy.
type listing struct {
	entries  []entry
	isLost   bool // something is certainly missing. Nobody gets a part of it, see whole
	isLarge  bool // a program gets it in several parts, see listPart
	print    uint64
	at       time.Time
	took     time.Duration // to put it in order
	used     time.Time
	isBegun  bool        // a program has a part of it, and not the end
	forget   *time.Timer // holds the whole list, so it ends with that
	ofSystem map[string]bool
	news     map[string]*volume.Node // what programs have made and taken away since, see changes

	byFile func() map[uint64]int32 // where the file of a handle is, see finds. Made once, if somebody asks
}

type lists struct {
	by      map[nfs3.Handle]*listing // whole ones only
	names   int
	entered map[nfs3.Handle]entrance // of folders that a program was told it may open. It outlives what is known of the folder
	tidied  int                      // with how many of these the old ones go next. A look at all of them for each folder would cost more than its list
}

// entrance is when a program was last told that it may open a folder, and when one has last asked for something in it. used is when the client has last come with
// this very handle.
type entrance struct{ yes, walked, used time.Time }

// changes notes what a program has put at a name, or with nil that nothing is there any more. The caller holds the lock.
func (l *listing) changes(name string, now *volume.Node) {
	if l.news == nil {
		l.news = map[string]*volume.Node{}
	}
	l.news[name] = now
}

// withNews returns a list with what programs have done since. Whoever is in the middle of the old one goes on at the same place, because that comes out of the
// name. The caller holds the lock.
func (h *handler) withNews(folder *thing, l *listing) *listing {
	if len(l.news) == 0 {
		return l
	}
	all := make([]volume.Named, 0, len(l.entries)+len(l.news))
	for _, e := range l.entries {
		if _, isNew := l.news[e.Name]; !isNew {
			all = append(all, e.Named)
		}
	}
	for name, now := range l.news {
		if now != nil {
			all = append(all, volume.Named{Name: name, Node: *now})
		}
	}
	now := h.sorted(all)
	now.isLost, now.at = l.isLost, l.at
	if h.lists.by[folder.id] == l {
		h.keeps(folder.id, now)
	}
	return now
}

func newLists() lists {
	return lists{by: map[nfs3.Handle]*listing{}, entered: map[nfs3.Handle]entrance{}, tidied: mostLists}
}

// shown is what the client was told about the list of a folder.
type shown struct {
	isKnown  bool
	isUnsure bool // the last look at the list has had no answer
	print    uint64
	checked  time.Time
	pause    time.Duration   // until the next look is due, at least
	listed   time.Time       // when somebody has last begun to list it
	ofSystem map[string]bool // the names in it that isOfSystem means, or nil

	said   time.Time // when the client has last got attributes with which a program can open it
	silent time.Time // since when the server says nothing about its list, or zero
	failed time.Time // since when the list is an error, or zero
	tried  time.Time // when somebody has last waited for that in vain
	isLost bool      // something is missing in the last one
}

func (h *handler) cookie(name string) uint64 {
	// Never one that fits into 32 bits, which the client takes for a part of a larger one, and never a negative position.
	return maphash.String(h.seed, name)>>3 | 1<<61
}

func (h *handler) sorted(all []volume.Named) *listing {
	began := time.Now()
	l := &listing{entries: make([]entry, 0, len(all))}
	for _, n := range all {
		if len(n.Name) > longestName {
			l.isLost = true
			continue
		}
		l.entries = append(l.entries, entry{n, h.cookie(n.Name)})
	}
	slices.SortFunc(l.entries, func(a, b entry) int { return cmp.Or(cmp.Compare(a.cookie, b.cookie), strings.Compare(a.Name, b.Name)) })
	var sum maphash.Hash
	sum.SetSeed(h.seed)
	size := 0
	for i := range l.entries {
		e := &l.entries[i]
		size += perName + len(e.Name)
		if i > 0 && e.cookie <= l.entries[i-1].cookie {
			e.cookie = l.entries[i-1].cookie + 1
		}
		if isOfSystem(e.Name) {
			if l.ofSystem == nil {
				l.ofSystem = map[string]bool{}
			}
			l.ofSystem[e.Name] = true
		}
		sum.WriteString(e.Name)
		sum.WriteByte(0)
		sum.WriteString(e.File)
		sum.WriteByte(0)
	}
	l.isLarge = size > listPart
	l.print, l.took = sum.Sum64(), time.Since(began)
	l.byFile = sync.OnceValue(func() map[uint64]int32 {
		by := make(map[uint64]int32, len(l.entries))
		for i, e := range l.entries {
			by[fileOf(h.handleOf(0, e.File, 0))] = int32(i)
		}
		return by
	})
	return l
}

// listed asks the core for the list of a folder. It is an error if there is nothing of it.
func (h *handler) listed(ctx context.Context, folder *thing) (*listing, error) {
	return patiently(ctx, h, task{what: readingList, handle: folder.id}, func(ctx context.Context) (*listing, error) {
		began := time.Now()
		all, err := h.view.List(ctx, h.nodeOf(folder))
		if err != nil && len(all) == 0 {
			return nil, err
		}
		l := h.sorted(all)
		l.isLost, l.at = l.isLost || err != nil, began
		h.mu.Lock()
		defer h.mu.Unlock()
		if !l.isLost { // whoever is in the middle of the last one goes on with that
			h.keeps(folder.id, l)
			folder.shown.silent, folder.shown.failed = time.Time{}, time.Time{}
		}
		h.compares(folder, l)
		return l, nil
	})
}

// keeps remembers a list for a while. The caller holds the lock.
func (h *handler) keeps(handle nfs3.Handle, l *listing) {
	if h.ctx.Err() != nil { // the core can finish a list after Close
		return
	}
	k := &h.lists
	forget := func(handle nfs3.Handle) {
		if old := k.by[handle]; old != nil {
			k.names -= len(old.entries)
			delete(k.by, handle)
			old.forget.Stop()
		}
	}
	forget(handle)
	now := time.Now()
	l.used = now
	l.forget = time.AfterFunc(listFor, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if k.by[handle] != l {
			return
		}
		if left := listFor - time.Since(l.used); left > 0 {
			l.forget.Reset(left)
			return
		}
		forget(handle)
	})
	k.by[handle] = l
	for k.names += len(l.entries); k.names > mostNames || len(k.by) > mostLists; {
		var oldest nfs3.Handle
		for other, that := range k.by {
			unused := now.Sub(that.used)
			isNeeded := that == l || k.names <= mostBusy && (unused < atWorkFor || that.isBegun && unused < busyFor)
			if !isNeeded && (oldest == "" || that.used.Before(k.by[oldest].used)) {
				oldest = other
			}
		}
		if oldest == "" {
			break
		}
		forget(oldest)
	}
}

// compares gives a folder a new time if its list is another one than the client was told. The caller holds the lock.
func (h *handler) compares(folder *thing, l *listing) {
	s := &folder.shown
	if s.isKnown && (s.isUnsure || s.print != l.print) {
		h.restamps(folder)
	}
	s.isKnown, s.isUnsure, s.print, s.checked, s.ofSystem, s.isLost = true, false, l.print, time.Now(), l.ofSystem, l.isLost
	s.pause = max(freshFor, 40*l.took) // a huge folder may not keep a processor busy with that
}

// checks looks whether a folder is still as the client was told, before that hears the time of the folder. The client keeps names, and pages of lists that
// nobody has read to their end, for as long as this time is the same, and many servers have no such time or never change it.
//
// Finder asks for the time of each folder in its windows every 5 seconds. So a window shows what is new, but a folder that nobody has listed for a while is
// looked at less often.
func (h *handler) checks(ctx context.Context, folder *thing) {
	h.mu.Lock()
	s, now := &folder.shown, time.Now()
	isDue := s.isKnown && now.Sub(s.checked) >= max(min(now.Sub(s.listed)/10, checkedAtMost), s.pause)
	h.mu.Unlock()
	if !isDue {
		return
	}
	ctx, cancel := context.WithTimeoutCause(ctx, moment, errMoment)
	defer cancel()
	if _, err := h.listed(ctx, folder); err != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		s.checked = time.Now()
		h.unsure(folder)
	}
}

// kept returns the list of a folder if there is one, or nil.
func (h *handler) kept(folder *thing, isAtMost time.Duration) *listing {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.lists.by[folder.id]
	if l == nil || time.Since(l.at) >= isAtMost {
		return nil
	}
	l.used = time.Now()
	return h.withNews(folder, l)
}

// whole returns the list of a folder for whoever begins with it. If something of it is certainly missing, that is an error.
func (h *handler) whole(ctx context.Context, folder *thing) (*listing, error) {
	h.mu.Lock()
	fresh := max(freshFor, folder.shown.pause)
	h.mu.Unlock()
	if l := h.kept(folder, fresh); l != nil {
		return l, nil
	}
	l, err := h.listed(ctx, folder)
	if err == nil && l.isLost {
		err = nfs3.ErrIO
	}
	if err == nil {
		return l, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	folder.shown.isLost = l != nil
	h.isWithout(folder, err)
	return nil, gone(err)
}

// isWithout notes that nobody can say what is in a folder. The client may not go on with what it has. The caller holds the lock.
func (h *handler) isWithout(folder *thing, err error) {
	s, now := &folder.shown, time.Now()
	s.tried = now
	if since := &s.failed; errors.Is(err, nfs3.ErrJukebox) {
		if s.silent.IsZero() {
			s.silent = now
		}
	} else if since.IsZero() {
		*since = now
	}
	h.unsure(folder)
}

// unsure gives a folder a new time once if nobody can say what is in it, so that the client does not go on with what it has. The caller holds the lock.
func (h *handler) unsure(folder *thing) {
	if s := &folder.shown; s.isKnown && !s.isUnsure {
		s.isUnsure = true
		h.restamps(folder)
	}
}

// Many programs of macOS do not look at an error in the middle of a list, nor at one with which it begins: find, cp, rsync, and all others that go through
// folders with fts(3). For them the folder is empty, or it ends there (read, and tried: rsync --delete emptied a mirror). They do look at the error when they
// open a folder. So the error has to come there, and once a program can have opened the folder, it gets the whole list that was there at that moment, whatever
// has happened to the server since. That holds for each name too: the system looks for all of them, and leaves out those for which that is an error, without a
// word (readdirattr in xnu, tried). It leaves out all of them if it hears an error for the folder itself, about which it asks before each name (nfs_vnop_lookup).
//
// Before a program opens a folder, the client asks with ACCESS and with GETATTR (nfs_vnop_open). It goes by a yes to the first one for a minute, and by
// attributes until the next full second. But it also asks for attributes when a program begins with the list, and for each name of it. Nobody can tell this from
// an open, and there is no moment in which no program can be in between: if they come all the time, somebody always is. So GETATTR says no error as long as
// the client goes by a yes or a program can be going through the folder, and the last list counts for all of them. Only ACCESS lets nobody else in: without
// the right to read, every open is an error, and whoever is in goes on. (There was a time limit once, and find saw an empty folder when it was over.) If a
// program goes to a folder by its name, that has another handle as soon as it has no list: for that the client has no yes, so it asks, and hears the reason.

// isEntered reports whether the client can let a program open a folder without a question whether it may. The caller holds the lock.
func (h *handler) isEntered(handle nfs3.Handle) bool {
	is, isThere := h.lists.entered[handle]
	return isThere && time.Since(is.yes) < enteredFor
}

// isWalked reports whether a program can be going through a folder. The caller holds the lock.
func (h *handler) isWalked(handle nfs3.Handle) bool {
	is, isThere := h.lists.entered[handle]
	return isThere && time.Since(is.walked) < walksFor
}

// isIn reports whether a program can have a folder open, or open it without a question. The caller holds the lock.
func (h *handler) isIn(handle nfs3.Handle) bool { return h.isEntered(handle) || h.isWalked(handle) }

// walks notes that somebody has asked for something in a folder. Whoever was not let in with this handle, or longer ago than the client goes by that, does not go
// through it. The caller holds the lock.
func (h *handler) walks(handle nfs3.Handle) { h.walksWith(handle, true) }

// walksWith is walks, and isUsed says that the client has come with this handle.
func (h *handler) walksWith(handle nfs3.Handle, isUsed bool) {
	if !h.isIn(handle) {
		return
	}
	is := h.lists.entered[handle]
	if is.walked = time.Now(); isUsed {
		is.used = is.walked
	}
	h.lists.entered[handle] = is
}

// walksIn is walks for a question that does not say with which handle of a folder a program goes through it: GETATTR of a name that the client knows already. While
// a program copies a large file, the client asks for nothing else for minutes, and then for the next name with a handle that can be an old one. Without the
// last list, that name would be an error, and the program would leave it out. The caller holds the lock.
func (h *handler) walksIn(folder *thing) {
	h.walksWith(folder.id, false)
	for _, other := range folder.others {
		h.walksWith(other, false)
	}
}

// enters notes a yes to the question whether a program may open a folder. The caller holds the lock.
func (h *handler) enters(handle nfs3.Handle) {
	if h.ctx.Err() != nil {
		return
	}
	k, now := &h.lists, time.Now()
	if len(k.entered) >= k.tidied {
		maps.DeleteFunc(k.entered, func(_ nfs3.Handle, is entrance) bool {
			return now.Sub(is.yes) >= enteredFor && now.Sub(is.walked) >= walksFor
		})
		k.tidied = max(mostLists, 2*len(k.entered))
	}
	is := k.entered[handle]
	is.yes, is.used = now, now
	k.entered[handle] = is
}

// last returns the last list of a folder that was whole, if a program can have the folder open, or nil. The caller holds the lock.
func (h *handler) last(folder *thing, handle nfs3.Handle) *listing {
	if !h.isIn(handle) {
		return nil
	}
	l := h.lists.by[folder.id]
	if l == nil {
		return nil
	}
	return h.withNews(folder, l)
}

// has is an error if a folder has no whole list.
func (h *handler) has(ctx context.Context, folder *thing) error {
	if h.isBelow(folder) {
		if err := h.isSame(ctx, folder); err != nil {
			return err
		}
	}
	_, err := h.whole(ctx, folder)
	return err
}

// offers is an error if there is no whole list of a folder for a program that can have it open with a handle. isOld says that it is the last one, because nobody
// can say more. Then nobody waits long: many ask for the attributes who only want to know what is mounted on this computer. lsof waited for a silent server like
// that, and nobody could say which program uses the folder of another one (tried).
func (h *handler) offers(ctx context.Context, folder *thing, handle nfs3.Handle) (isOld bool, err error) {
	h.mu.Lock()
	l := h.last(folder, handle)
	h.mu.Unlock()
	if l != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, moment, errMoment)
		defer cancel()
	}
	err = h.has(ctx, folder)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		h.isWithout(folder, err)
		if l == nil {
			return false, err
		}
		if is := h.lists.by[folder.id]; is != nil {
			is.used = time.Now()
		} else {
			h.keeps(folder.id, l)
		}
	}
	folder.shown.said = time.Now()
	return err != nil, nil
}

// isOnlySilent reports whether the server has said nothing about a folder for a while, and no error. Then the last list also counts for those who open it now.
// The caller holds the lock.
func (h *handler) isOnlySilent(folder *thing) bool {
	s := &folder.shown
	return s.failed.IsZero() && !s.silent.IsZero() && time.Since(s.silent) < silentFor
}

// mayEnter is the answer to ACCESS. If a folder can be entered, but has no list that is whole, its files can still be opened by those who know a name, and
// whoever wants the list hears at the open that he may not read it. The attributes are for a client that got some a moment before: what it has of the folder can
// be from another list than the one that is there now.
func (h *handler) mayEnter(ctx context.Context, folder *thing, handle nfs3.Handle) (nfs3.Access, *nfs3.Attr, error) {
	may := nfs3.AccessLookup
	if h.writes != nil {
		may |= nfs3.AccessModify | nfs3.AccessExtend | nfs3.AccessDelete
	}
	isOld, err := h.offers(ctx, folder, handle)
	h.mu.Lock()
	l, isWalked := h.last(folder, handle), h.isWalked(handle)
	isShut := isOld && !h.isOnlySilent(folder) && !(isWalked && l != nil && l.isLarge) // whoever is in the middle of a large one needs the right to read again
	h.mu.Unlock()
	switch {
	case isShut && isWalked: // with an error, the system would leave out the names for whoever goes through it
		return may, nil, nil
	case isShut:
		err = h.has(ctx, folder)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case err == nfs3.ErrIO && folder.shown.isLost, err == nfs3.ErrAcces:
		return may, nil, nil
	case err != nil:
		return 0, nil, err
	}
	if h.by[handle] != folder { // a new lookup can retire the old handle while offers waits
		return 0, nil, nfs3.ErrStale
	}
	h.enters(handle)
	return may | nfs3.AccessRead, h.attr(folder), nil
}

// isBelow is false for the folder of the volume.
func (h *handler) isBelow(folder *thing) bool { return folder != h.root }

// openable returns the attributes of a folder. It is an error if they would let a program open the folder, and it has no whole list.
func (h *handler) openable(ctx context.Context, folder *thing, handle nfs3.Handle) (*nfs3.Attr, error) {
	h.mu.Lock()
	isIn := h.isIn(handle)
	if isIn {
		is := h.lists.entered[handle]
		is.used = time.Now()
		h.lists.entered[handle] = is
	}
	h.mu.Unlock()
	if isIn {
		if _, err := h.offers(ctx, folder, handle); err != nil {
			return nil, err
		}
		return h.attrOf(folder), nil
	}
	if h.isBelow(folder) {
		// Without a yes, the client asks with ACCESS before anybody can open it, and that is the error.
		if err := h.isSame(ctx, folder); err != nil && !h.isOnlyListed(ctx, folder) {
			return nil, err
		}
	}
	h.checks(ctx, folder)
	return h.attrOf(folder), nil
}

// goesTo returns what the client gets for a folder to which a program goes by its name.
func (h *handler) goesTo(ctx context.Context, folder *thing) (nfs3.Handle, *nfs3.Attr) {
	h.mu.Lock()
	handle := folder.handle
	isIn := h.isIn(handle)
	h.mu.Unlock()
	var isOld bool
	var err error
	if isIn && h.isBelow(folder) {
		ctx, cancel := context.WithTimeoutCause(ctx, moment, errMoment)
		defer cancel()
		isOld, err = h.offers(ctx, folder, handle)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// A slow lookup can outlive the folder in the cache. Do not renew an
	// evicted entry or return its obsolete attributes. Only the original id
	// can be reconstructed from a listing if there is no current handle.
	if current := h.by[folder.id]; current != folder {
		if current != nil {
			return current.handle, nil
		}
		return folder.id, nil
	}
	if (err != nil || isOld && !h.isOnlySilent(folder)) && folder.handle == handle {
		h.renews(folder)
	}
	if !h.isBelow(folder) {
		return folder.handle, h.attrBeside(folder)
	}
	return folder.handle, h.attr(folder)
}

// attrBeside is attr for an answer to another question. A client that has got a yes to ACCESS for a folder could open it with these attributes, without a
// question about its list. So they are missing then, and the client asks for them. The caller holds the lock.
func (h *handler) attrBeside(t *thing) *nfs3.Attr {
	if h.isIn(t.handle) {
		return nil
	}
	return h.attr(t)
}

// lineOf returns something in a list, or nil.
func (h *handler) lineOf(l *listing, name string) *entry {
	first, _ := slices.BinarySearchFunc(l.entries, h.cookie(name), func(e entry, cookie uint64) int { return cmp.Compare(e.cookie, cookie) })
	for i := first; i < len(l.entries) && i < first+100; i++ { // two names with the same cookie are beside each other
		if l.entries[i].Name == name {
			return &l.entries[i]
		}
	}
	return nil
}

// ReadDir implements nfs3.Handler. A program that lists a folder goes on with the list that was there when it has begun, as long as the memory reaches.
func (h *handler) ReadDir(ctx context.Context, dir nfs3.Handle, cookie uint64, _ nfs3.Verifier, isPlus bool, most int) (_ nfs3.List, err error) {
	ctx, end := h.begins(ctx, question{"READDIR", dir, fmt.Sprint(cookie, " ", isPlus)})
	defer end(&err)
	folder, err := h.folder(ctx, dir)
	if err != nil {
		return nfs3.List{}, err
	}
	h.mu.Lock()
	h.walks(dir)
	isAsked := cookie != 0 || time.Since(folder.shown.said) <= 2*openedFor
	h.mu.Unlock()
	if !isAsked {
		if _, err = h.offers(ctx, folder, dir); err != nil {
			return nfs3.List{}, err
		}
	}
	l := h.kept(folder, math.MaxInt64)
	if l == nil {
		if l, err = h.whole(ctx, folder); err != nil {
			return nfs3.List{}, err
		}
	}
	if h.writes != nil && cookie == 0 {
		h.writes.Lists(h.nodeOf(folder), h.mac)
	}
	first, _ := slices.BinarySearchFunc(l.entries, cookie, func(e entry, after uint64) int {
		if e.cookie <= after {
			return -1
		}
		return 1
	})
	rest := l.entries[first:]
	some := rest[:min(len(rest), most)]
	if h.writes != nil && isPlus {
		// The list can be older than what a program has written since, and with an old size the client would cut the file.
		some = slices.Clone(some)
		for i := range some {
			if e := &some[i]; e.Kind == wire.File {
				now := h.writes.Now(e.Node)
				now.Path = e.Path
				e.Node = now
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	is := nfs3.List{Parent: h.fileID(folder), Verifier: h.list, IsEnd: len(rest) <= most}
	l.isBegun = !is.IsEnd
	if cookie == 0 {
		folder.shown.listed, folder.shown.said = time.Now(), time.Now()
		is.Directory = h.attr(folder)
	}
	if folder.folder != nil {
		is.Parent = h.fileID(folder.folder)
	}
	// The client goes by the attributes in a list without a question whether a file is still the same. So an old list has only names.
	isNew := folder.shown.silent.IsZero() && folder.shown.failed.IsZero() && time.Since(l.at) < knownFor
	above := h.above(folder)
	for _, e := range some {
		one := nfs3.Entry{FileID: h.numberOf(e.File), Name: e.Name, Cookie: e.cookie}
		if isPlus && isNew {
			t := h.knowsIn(above, folder, e.Name, e.Node)
			one.Attr, one.Handle = h.attrBeside(t), t.handle
			one.FileID = h.fileID(t)
		}
		is.Entries = append(is.Entries, one)
	}
	return is, nil
}

// ofSystem are names for which macOS and its programs look in every folder, again and again. That one is not there needs a new list each time.
var ofSystem = []string{
	".DS_Store", ".Spotlight-V100", ".Trashes", ".fseventsd", ".TemporaryItems", ".apdisk", ".hidden", ".DocumentRevisions-V100", ".VolumeIcon.icns",
	".localized", "Icon\r",
}

// isOfSystem reports whether nobody asks the server for a name. It is there if the last list of the folder had it, and there is no such list for a program
// that has not looked at the folder.
func isOfSystem(name string) bool {
	return strings.HasPrefix(name, "._") || strings.HasPrefix(name, ".metadata_never_index") || slices.Contains(ofSystem, name)
}
