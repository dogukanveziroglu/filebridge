package volume

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// A list is good for ten times as long as it took, between these two, and as a proof that a name is not there for twice as long.
	shortestList, longestList = 5 * time.Second, 2 * time.Minute
	shortestProof             = time.Second
	// failedFor is how long the error of a folder is remembered.
	failedFor = 2 * time.Second
	// listLimit is how long a list can go on when nobody waits for it any more. rcl.Unhurried ends it before that.
	listLimit = 3 * time.Minute
	// mostNames is how many names all volumes remember, and mostPrints of how many lists they keep a fingerprint.
	mostNames, mostPrints = 200_000, 10_000
)

// listKey is a folder of a volume. With a name it is only that one, in a folder that nobody may list.
type listKey struct {
	view       *view
	path, name string
}

// folder is what a server has said about a folder, or will say.
type folder struct {
	job
	key   listKey
	at    wire.Location
	epoch int

	isInLine bool
	sent     time.Time // zero as long as nobody was asked
	outage   *outage   // nil until then

	*lines        // nil as long as there is no answer
	before *lines // the last ones, for what was found out about the files, and for what has gone since
	// others are names, as programs see them, under which people have put something else since the server was asked for the lines, and when. The lines say
	// nothing about these, and newNames is there for all of which no list has the name yet. The lock of Common guards it.
	others map[string]time.Time
	err    error     // in place of the lines
	until  time.Time // how long that counts

	spot *list.Element // in Common.recent
	size int
}

// newNames is in folder.others. No name is empty.
const newNames = ""

// known returns the last lines of a folder, or nil.
func (l *folder) known() *lines {
	if l.lines != nil {
		return l.lines
	}
	return l.before
}

// lines are the entries of a folder. Only found changes, and the lock of Common guards that.
type lines struct {
	began, ended time.Time
	entries      []wire.Entry     // without the paths, which would be most of it
	shown        []string         // how programs see the names
	by           map[string]int32 // where a name is that programs see
	lost         string           // why something is certainly missing, or ""
	// died are files and folders of which nobody can say whether they are gone, by the name that programs saw: they are links by now which
	// lead nowhere, or whole has them and they are missing in a list that is not complete.
	died map[string]bool
	// whole has the names of the last list in which nothing was missing but such links. If it had those of every list, it would become more
	// with each one, as long as something is missing.
	whole     map[string]int32
	leadsBack bool
	hasOthers bool              // something that is not shown and is not ours
	keys      map[string]string // the names that programs see, by names.Key without case; nil until somebody asks, see spelled
	// found is what an open has found out about a file, by the name that programs see.
	found map[string]finding
}

// spelled returns the names that programs see by names.Key without case. The caller holds the lock of Common.
func (l *lines) spelled() map[string]string {
	if l.keys == nil {
		l.keys = make(map[string]string, len(l.entries))
		for i, e := range l.entries {
			l.keys[names.Key(e.Name, true)] = l.shown[i]
		}
	}
	return l.keys
}

// hasOther reports whether people have put something else under a name since the server was asked, or under any if it is empty. The caller holds the lock.
func (l *folder) hasOther(name string) bool {
	_, isOther := l.others[name]
	return isOther || name == "" && len(l.others) > 0
}

// gets is for the lines that have come. The caller holds the lock.
func (l *folder) gets(is *lines) {
	l.lines = is
	maps.DeleteFunc(l.others, func(_ string, when time.Time) bool { return when.Before(is.began) })
}

// isAfter reports whether the server was asked for these lines after it was asked for others. Both can be nil.
func (l *lines) isAfter(other *lines) bool {
	return l != nil && (other == nil || l.began.After(other.began))
}

// finding is what a server has said about a file alone. It counts as long as the list says the same as before: over FTP many lists have
// only minutes, and a file would be another one after each of them.
type finding struct {
	listed, now wire.Entry
	said        time.Time
	isGone      bool // then it counts only for this list
	isWhole     bool // it was found out by reading the file, see nodeOf
	// isInDoubt says that a newer list has the size from before again. The file can be the old one again, so that list counts. But some
	// lists always say the same, such as that of an FTP server about a link. isFirm says that an open has found out the same once more.
	isInDoubt, isFirm bool
}

// after returns what is left of a finding for a list that has the same line.
func (f finding) after(list *lines) finding {
	isOther := f.listed.Size != nil && f.now.Size != nil && *f.listed.Size != *f.now.Size
	f.isInDoubt = isOther && !f.isFirm && (f.isInDoubt || list.began.After(f.said))
	return f
}

// node returns an entry as programs see it, or false if it has gone since. found is that of the lines.
func (l *lines) node(dir string, i int32, found map[string]finding) (Node, bool) {
	e := l.entries[i]
	path := join(dir, e.Name)
	if f, isFound := found[l.shown[i]]; isFound && !f.isInDoubt {
		f.now.Mode = cmp.Or(f.now.Mode, e.Mode) // which only lists have
		return nodeOf(path, f.now, f.said, f.isWhole), !f.isGone
	}
	return nodeOf(path, e, l.began, false), true
}

// isGood reports whether the lines are new enough to answer a question about a name, or about all of them if it is empty.
func (l *lines) isGood(name string, now time.Time) bool {
	took, age := l.ended.Sub(l.began), now.Sub(l.ended)
	if name != "" && !l.leadsBack {
		if _, isThere := l.by[name]; !isThere || l.found[name].isGone {
			return age <= min(max(2*took, shortestProof), longestList)
		}
	}
	if name == "" {
		for _, f := range l.found {
			if f.isGone { // a program that mirrors the folder needs a list for that: the file can be back, or its disk can be missing
				return false
			}
		}
	}
	return age < min(max(10*took, shortestList), longestList)
}

// Look implements View.
func (v *view) Look(ctx context.Context, folder Node, name string) (Node, error) {
	if !isUsable(name) || isHidden(folder.Path, name, wire.File) {
		return Node{}, missing(name)
	}
	l, err := v.linesFor(ctx, folder, name)
	if err != nil {
		return Node{}, err
	}
	v.common.mu.Lock()
	defer v.common.mu.Unlock()
	if i, isListed := l.by[name]; isListed {
		if n, isThere := l.node(folder.Path, i, l.found); isThere {
			return v.numbered(n), nil
		}
	}
	if l.died[name] {
		return Node{}, l.isUnsure(name)
	}
	return Node{}, missing(name)
}

// isUnsure is the error for a name that has died: a program that has just seen it in a list would delete its copy after "no such file".
func (l *lines) isUnsure(name string) error {
	return wire.Errorf(wire.CodeRemoteError, "nobody can say whether %q is gone: %s", name, l.lost)
}

// linesFor returns the lines that say whether a folder has a name.
func (v *view) linesFor(ctx context.Context, folder Node, name string) (*lines, error) {
	l, err := v.linesOf(ctx, folder, "", name)
	if err == nil || wire.CodeOf(err) != wire.CodeRemoteDenied {
		return l, err
	}
	if v.shown(name) != name { // only a list could say how the server writes it
		return nil, missing(name)
	}
	return v.linesOf(ctx, folder, name, name)
}

// anew is linesOf for what the server has from this moment on.
func (v *view) anew(ctx context.Context, dir Node, only, wanted string) (*lines, error) {
	c, since := v.common, time.Now()
	for {
		l, err := v.linesOf(ctx, dir, only, wanted)
		if err != nil || !l.began.Before(since) {
			return l, err
		}
		c.mu.Lock()
		if old := c.lists[listKey{v, dir.Path, only}]; old != nil && old.known() == l {
			is := *l
			is.began, is.ended = time.Time{}, time.Time{}
			if old.before = &is; old.isDone {
				c.remove(old)
				old = &folder{job: newJob(), key: old.key, at: old.at, epoch: c.epoch, before: &is, err: errForgotten}
				old.ends()
				c.keep(old)
			}
		}
		c.mu.Unlock()
	}
}

// List implements View.
func (v *view) List(ctx context.Context, folder Node) ([]Named, error) {
	l, err := v.linesOf(ctx, folder, "", "")
	if err != nil {
		return nil, err
	}
	v.common.mu.Lock()
	defer v.common.mu.Unlock()
	all := make([]Named, 0, len(l.entries))
	for i := range l.entries {
		if n, isThere := l.node(folder.Path, int32(i), l.found); isThere {
			all = append(all, Named{l.shown[i], v.numbered(n)})
		}
	}
	return all, l.isLost()
}

// numbered is for a volume in which programs can only read: they see it too if a step has put another file with the same size and time in the place of
// this one. The caller holds the lock.
func (v *view) numbered(n Node) Node {
	if w := v.common.writes; w != nil && n.Kind == wire.File {
		n.File = w.numberOf(v.place(n.Path), n.Version)
	}
	return n
}

// isLost returns the error of a folder of which something is certainly missing.
func (l *lines) isLost() error {
	if l.lost == "" {
		return nil
	}
	return wire.Errorf(wire.CodeRemoteError, "something in this folder is missing in its list: %s", l.lost)
}

// linesOf returns the lines of a folder, or if only is not empty, those for this one name in it. wanted is the name that somebody looks
// for, or empty.
func (v *view) linesOf(ctx context.Context, dir Node, only, wanted string) (*lines, error) {
	if dir.Kind != wire.Folder {
		return nil, wire.Errorf(wire.CodeNotAFolder, "%q is a file", dir.Path)
	}
	c, key := v.common, listKey{v, dir.Path, only}
	c.mu.Lock()
	l, now := c.lists[key], time.Now()
	if l != nil && !l.isDone && l.before != nil && l.before.isGood(wanted, now) && !l.hasOther(wanted) {
		// Somebody has asked for a name that is not in it, which is no reason to wait for everybody else.
		is := l.before
		c.mu.Unlock()
		return is.result()
	}
	all := c.lists[listKey{v, dir.Path, ""}] // nil, l, or what it had before nobody might list it
	if l != nil && l.isDone {
		if l.err != nil && now.Before(l.until) || l.err == nil && l.isGood(wanted, now) && !l.hasOther(wanted) && (all == nil || !all.known().isAfter(l.lines)) {
			c.recent.MoveToFront(l.spot)
			c.mu.Unlock()
			return l.result()
		}
	}
	if err := c.isSilent(v.place(join(dir.Path, only)), false); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if c.refusal != nil {
		defer c.mu.Unlock()
		return nil, c.refusal
	}
	if l == nil || l.isDone || l.isInLine && l.isAlone || c.isLost(l.outage, l.sent) {
		next := &folder{job: newJob(), key: key, at: v.place(join(dir.Path, only)), epoch: c.epoch, isInLine: true}
		if l != nil {
			next.before, next.others = l.known(), l.others
			c.remove(l)
		}
		l = next
		c.puts(l)
		go v.fetch(l, dir)
	}
	refused := c.join(&l.job)
	c.mu.Unlock()
	if err := c.wait(ctx, &l.job, refused); err != nil {
		return nil, err
	}
	return l.result()
}

func (l *folder) result() (*lines, error) {
	if l.err != nil {
		return nil, l.err
	}
	return l.lines.result()
}

func (l *lines) result() (*lines, error) {
	if l.leadsBack {
		return nil, ErrLeadsBack
	}
	return l, nil
}

// fetch gets the lines of a folder.
func (v *view) fetch(l *folder, dir Node) {
	c := v.common
	r, o := c.roomOf(l.at)
	p, err := c.enter(&r.lists, l.at, &l.job)
	if err == nil {
		c.mu.Lock()
		l.isInLine, l.outage = false, o
		c.mu.Unlock()
		c.holds(&l.job, p)
		err = c.asks(context.Background(), l.at, p, func(ctx context.Context) error { return v.ask(ctx, l, dir) })
	}
	isShut := err != nil && c.gates.Shut(l.at) != nil // then the error is about the server, and the gate knows how long
	c.mu.Lock()
	defer c.mu.Unlock()
	p.ends()
	if l.isDone { // see arrives
		return
	}
	l.err = err
	isKnown := c.lists[l.key] == l
	c.remove(l)
	switch {
	case l.sent.IsZero():
	case isSilence(err):
		c.goesSilent(l.at, o, err, l.sent, forAnswer)
	case !isShut:
		l.until = time.Now().Add(failedFor)
	}
	if isKnown && (l.before != nil || !l.until.IsZero()) {
		c.keep(l)
	}
	l.ends()
}

// ask is the call to the server. It can be made a second time, and end after its programs have got an error.
func (v *view) ask(ctx context.Context, l *folder, dir Node) error {
	c := v.common
	began := c.sends(l.at, l.outage)
	c.mu.Lock()
	l.sent = began
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, listLimit)
	defer cancel()
	listing, err := v.listing(ctx, l)
	if err == nil && c.writes != nil {
		folder := l.at
		if l.key.name != "" {
			folder = folderOf(l.at)
		}
		err = c.writes.loads(ctx, folder)
	}
	var is *lines
	if err == nil {
		c.mu.Lock()
		before := l.known()
		for _, name := range []string{l.key.name, ""} { // a later call can have been faster, and a list can have had the name
			if other := c.lists[listKey{v, l.key.path, name}]; other != nil && other.known().isAfter(before) {
				before = other.known()
			}
		}
		c.mu.Unlock()
		is = v.read(l, dir, listing, before, began)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if isAnswer(err) {
		c.comes(news{l.at, false})
	}
	if err == nil {
		c.arrives(l, is)
	}
	return err
}

func (v *view) listing(ctx context.Context, l *folder) (wire.Listing, error) {
	if l.key.name == "" {
		return v.common.files.List(ctx, l.at)
	}
	e, err := v.common.files.Look(ctx, l.at)
	switch {
	case err == nil:
		e.Name = l.key.name
		return wire.Listing{Entries: []wire.Entry{e}}, nil
	case errors.Is(err, syscall.ENAMETOOLONG): // it is not there and never can be, so a program that saves a file with it has to hear that
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return wire.Listing{}, nil
	case errors.As(err, new(wire.Unseen)) && len(l.key.name) <= LongestName:
		// Nobody will ever know more, and without this no program could make anything new on an FTP server. If something is there all the
		// same, the queue finds out before it takes the place of that. A name that is too long is not shown either.
		return wire.Listing{}, nil
	}
	return wire.Listing{}, err
}

// arrives gives the lines to those who wait, and remembers them. After a list that has come too late for its programs, others can wait
// for the next one: they take this one too. The caller holds the lock.
func (c *Common) arrives(l *folder, is *lines) {
	c.works(l.outage)
	now := c.lists[l.key]
	if c.writes != nil && c.writes.isFrom(l.at, is.began) { // whoever has asked gets it, and nobody else
		if !l.isDone {
			l.lines = is
			l.ends()
			c.remove(l)
		}
		return
	}
	switch {
	case !l.isDone:
	case c.epoch != l.epoch, now != nil && now.isDone && now.err == nil && now != l:
		return
	case now != nil && now.known().isAfter(is): // or what somebody was just shown would be gone
		return
	case now != nil && !now.isDone:
		l = now
	default:
		if now != nil {
			c.remove(now)
		}
		l = &folder{job: newJob(), key: l.key, at: l.at, epoch: l.epoch, outage: l.outage, before: l.known(), others: l.others}
		now = l
	}
	if l.before != nil {
		for name, f := range l.before.found {
			if i, isListed := is.by[name]; isListed && !f.isGone && isSameLine(is.entries[i], f.listed) {
				is.finds(name, f.after(is))
			}
		}
		l.before = nil
	}
	l.gets(is)
	l.ends()
	if now == l && c.epoch == l.epoch {
		c.keep(l)
	}
}

func isSameLine(a, b wire.Entry) bool {
	return a.Name == b.Name && a.Kind == b.Kind && (a.Size == nil) == (b.Size == nil) && (a.Size == nil || *a.Size == *b.Size) &&
		isSameTime(a.MTime, b.MTime) && isSameTime(a.Listed, b.Listed)
}

func isSameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func (l *lines) finds(name string, f finding) {
	if l.found == nil {
		l.found = map[string]finding{}
	}
	l.found[name] = f
}

// confirms notes that an open has found the same as one before it, or the version would stay weak for as long as the list says the same. The
// caller holds the lock.
func (v *view) confirms(path string, now wire.Entry, said time.Time) {
	dir, name := split(path)
	shown := v.shown(name)
	for _, only := range []string{"", name} {
		if l := v.common.lists[listKey{v, dir, only}]; l != nil && l.known() != nil {
			if f, isFound := l.known().found[shown]; isFound && isSameLine(f.now, now) && said.After(f.said) {
				f.said, f.now.Mode = said, now.Mode
				l.known().finds(shown, f)
			}
		}
	}
}

// finds puts what a server has said about one file into the place of its line in the list. If that is nothing, or a link that leads nowhere
// any more, the list has to be read anew. seen is the version that somebody was shown before, and said when the server was asked. If a
// connection on the way has changed since, that was another server, or another folder of it.
func (v *view) finds(path, seen string, now wire.Entry, said time.Time, isGone bool) {
	c := v.common
	_, way := c.roomOf(v.place(path))
	c.mu.Lock()
	defer c.mu.Unlock()
	if said.Before(way.changed) {
		return
	}
	if c.writes != nil {
		c.writes.opens(v.place(path), own{entry: now, isGone: isGone, isWhole: hasNoSize(seen), at: said})
	}
	dir, name := split(path)
	for _, only := range []string{"", name} {
		l := c.lists[listKey{v, dir, only}]
		if l == nil {
			continue
		}
		if now.Kind != wire.File && now.Kind != wire.Folder && !isGone {
			c.remove(l)
			c.keepNames(l)
			continue
		}
		is := l.known()
		if is == nil {
			continue
		}
		shown := v.shown(name)
		i, isListed := is.by[shown]
		if !isListed || is.entries[i].Name != name {
			continue
		}
		before, isFound := is.found[shown]
		if is.began.After(said) || isFound && before.said.After(said) {
			// The answer has come late, and something newer is known. If that is still what somebody was shown, such as in a list that has only
			// minutes, the answer says more.
			if n, _ := is.node(dir, i, is.found); isGone || n.Version != seen {
				continue
			}
		}
		is.finds(shown, finding{listed: is.entries[i], now: now, said: said, isGone: isGone, isWhole: hasNoSize(seen),
			isFirm: isFound && (before.isInDoubt || before.isFirm) && isSameLine(before.now, now)})
	}
}

// keep remembers a folder, and forgets those that nobody has used for the longest time if these are too many names. The one that was used
// last stays, or each look at a name in a larger folder would fetch all of it. So do those above and below it: the way to a name goes
// through all of them, and they would drive each other out. The caller holds the lock.
func (c *Common) keep(l *folder) {
	l.size = 1
	if is := l.known(); is != nil {
		l.size += max(len(is.entries), len(is.whole))
	}
	c.puts(l)
	c.names += l.size
	l.spot = c.recent.PushFront(l)
	for spot := c.recent.Back(); c.names > mostNames && spot != nil; {
		old := spot.Value.(*folder)
		spot = spot.Prev()
		if old.key.view != l.key.view || !isIn(old.key.path, l.key.path) && !isIn(l.key.path, old.key.path) {
			c.remove(old)
		}
	}
}

// keepNames remembers of a folder only which names it had, to notice what goes, see read. No question is answered with that. The caller
// holds the lock.
func (c *Common) keepNames(l *folder) {
	if is := l.known(); is != nil {
		names := &lines{began: is.began, entries: is.entries, shown: is.shown, by: is.by, lost: is.lost, died: is.died, whole: is.whole}
		l = &folder{job: newJob(), key: l.key, at: l.at, epoch: c.epoch, before: names, err: errForgotten}
		l.ends()
		c.keep(l)
	}
}

// errForgotten is in the place of what was forgotten. Nobody gets it.
var errForgotten = errors.New("the list was forgotten")

// isIn reports whether a path is that of a folder or of something below it.
func isIn(path, folder string) bool {
	rest, isBelow := strings.CutPrefix(path, folder)
	return isBelow && (folder == "" || rest == "" || rest[0] == '/')
}

// puts gives a folder the place of its key in lists, where nothing is. The caller holds the lock.
func (c *Common) puts(l *folder) {
	c.lists[l.key] = l
	if c.listed[l.at] == nil {
		c.listed[l.at] = map[*folder]bool{}
	}
	c.listed[l.at][l] = true
}

// remove forgets a folder. The caller holds the lock.
func (c *Common) remove(l *folder) {
	if c.lists[l.key] == l {
		delete(c.lists, l.key)
		if delete(c.listed[l.at], l); len(c.listed[l.at]) == 0 {
			delete(c.listed, l.at)
		}
	}
	if l.spot != nil {
		c.recent.Remove(l.spot)
		c.names -= l.size
		l.spot = nil
	}
}

// read turns the listing of a folder into what programs see of it. before are its last lines, or nil.
func (v *view) read(of *folder, dir Node, listing wire.Listing, before *lines, began time.Time) *lines {
	l := &lines{began: began, ended: time.Now(), lost: listing.Lost}
	dead := slices.Clone(listing.Dead)
	entries := slices.DeleteFunc(slices.Clone(listing.Entries), func(e wire.Entry) bool {
		if e.Kind != wire.File && e.Kind != wire.Folder && e.Kind != wire.Foreign { // whose name is that of the server, and none of ours
			dead = append(dead, e.Name)
		}
		isNotShown := isHidden(dir.Path, e.Name, e.Kind)
		l.hasOthers = l.hasOthers || isNotShown && !names.IsTemporary(e.Name) && !(e.Kind == wire.Folder && names.IsTrash(e.Name))
		return isNotShown
	})
	l.hasOthers = l.hasOthers || len(dead) > 0
	if of.key.name == "" {
		l.leadsBack = !listing.NoLoops && v.leadsBack(dir, entries, of.epoch, listing.FollowsLinks)
	}
	loses := func(format, name string) {
		if l.lost == "" {
			l.lost = fmt.Sprintf(format, name)
		}
	}
	l.by = make(map[string]int32, len(entries))
	twice := map[string]bool{}
	for _, e := range entries {
		shown := v.shown(e.Name)
		if _, isTaken := l.by[shown]; isTaken {
			twice[shown] = true
			loses("two of its names look like %q on this computer", shown)
		}
		l.by[shown] = 0
	}
	clear(l.by)
	for _, e := range entries {
		shown := v.shown(e.Name)
		switch {
		case twice[shown]:
			continue
		case !isUsable(shown):
			loses("this computer cannot use the name %.100q", shown)
			continue
		}
		l.by[shown] = int32(len(l.entries))
		l.entries = append(l.entries, wire.Entry{Name: e.Name, Kind: e.Kind, Size: e.Size, MTime: e.MTime, Listed: e.Listed, Mode: e.Mode})
		l.shown = append(l.shown, shown)
	}
	taken := v.taken(dir, began, func(shown string) bool { // which is gone, whatever is missing in the list
		_, isThere := l.by[shown]
		return isThere || twice[shown]
	})
	dies := func(shown string) {
		if _, isThere := l.by[shown]; !isThere && !taken[shown] {
			if l.died == nil {
				l.died = map[string]bool{}
			}
			l.died[shown] = true
		}
	}
	if l.lost == "" {
		l.whole = l.by
	} else if before != nil {
		l.whole = before.whole
		for shown := range before.died {
			dies(shown)
		}
		for shown := range l.whole {
			dies(shown)
		}
	}
	// Behind such a link can have been a disk that is missing at the server, and a program that mirrors the folder would delete all that it
	// has from there. A link that has never led anywhere has no copy.
	for _, name := range dead {
		shown := v.shown(name)
		if _, isThere := l.by[shown]; isThere || before == nil {
			continue
		}
		if _, wasThere := before.by[shown]; wasThere || before.died[shown] {
			dies(shown)
			loses("%q was a file or a folder, and is a link by now that leads nowhere. If that is right, delete the link", shown)
		}
	}
	where := cmp.Or(dir.Path, "/")
	switch n := len(listing.Dead); {
	case l.lost != "":
		v.warn("The list of “" + where + "” is not complete, so programs get an error when they read it: " + l.lost)
	case n > 0:
		v.warn(fmt.Sprintf("Links and special files that nobody can open are not shown. In “%s” there are %d, such as “%s”.", where, n, listing.Dead[0]))
	}
	return l
}

// printKey is a folder of a volume.
type printKey struct {
	view *view
	path string
}

// print is the fingerprint of the list of a folder.
type print struct {
	key   printKey
	print names.Print
	mtime *time.Time // of the folder, as the list above has it
	spot  *list.Element
}

// leadsBack reports whether a folder has the content of one above it, and remembers its own. A list from before everything was forgotten
// can be that of another server, so it is compared with nothing, and nothing is remembered of it.
func (v *view) leadsBack(dir Node, entries []wire.Entry, epoch int, followsLinks bool) bool {
	own := &print{key: printKey{v, dir.Path}, print: names.PrintOf(entries), mtime: dir.MTime}
	c := v.common
	var way []names.Step
	c.mu.Lock()
	if c.epoch != epoch {
		c.mu.Unlock()
		return false
	}
	if old := c.prints[own.key]; old != nil {
		c.oldest.Remove(old.spot)
	}
	c.prints[own.key], own.spot = own, c.oldest.PushFront(own)
	if c.oldest.Len() > mostPrints {
		delete(c.prints, c.oldest.Remove(c.oldest.Back()).(*print).key)
	}
	for path, mtime := dir.Path, dir.MTime; path != ""; {
		above, name := split(path)
		known := c.prints[printKey{v, above}]
		if known == nil {
			known = &print{}
		}
		way = append(way, names.Step{Below: wire.Entry{Name: name, MTime: mtime}, Print: func() names.Print { return known.print }})
		path, mtime = above, known.mtime
	}
	c.mu.Unlock()
	return names.LeadsBack(entries, followsLinks, slices.Values(way)) > 0
}
