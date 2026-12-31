package volume

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// answerLimit is how long a program waits for a server. rcl.limits.call and queue.answerLimit are the same.
	answerLimit = 30 * time.Second
	// silentFor is how long nobody is asked again for a file or a folder that was silent, and silentCheck how long after that has begun
	// a gate that is still shut says that it is the server.
	silentFor, silentCheck = 30 * time.Second, 2 * time.Second
)

var (
	errNoAnswer = wire.Errorf(wire.CodeRemoteTimeout, "the server did not answer in time")
	errAsleep   = wire.Errorf(wire.CodeRemoteUnreachable, "the computer goes to sleep")
	errStopping = wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")
	// errNobody ends work that has not begun when its last program has left.
	errNobody = errors.New("nobody waits for it any more")
)

// Common is what all volumes of an engine share: the lines for streams and lists, and the limits for names and for what streams keep.
type Common struct {
	files Files
	gates Gates

	mu    sync.Mutex
	rooms map[string]*room
	// refused is closed while nobody may wait for a server, and refusal says why. programs counts those that wait, also for a step of the
	// queue or for the disk of this computer, and left rings when one of them has gone.
	refused  chan struct{}
	refusal  error
	programs int
	left     chan struct{}
	silent   map[wire.Location]*silence
	outages  map[wayKey]*outage // of all ways on which somebody was asked
	awoke    time.Time          // when the computer has last slept
	// epoch counts how often everything was forgotten. What has begun before that is not remembered.
	epoch int

	// came says when there was last news of a file or a folder. After a minute, which is longer than anybody waits, it becomes cameBefore.
	came, cameBefore map[news]time.Time
	cameSince        time.Time

	// See list.go.
	lists  map[listKey]*folder
	listed map[wire.Location]map[*folder]bool // the same by their places, see folder.at; a place without one is not in it
	recent *list.List                         // of what lists has, without what is on its way; the one that was used last is in front
	names  int
	prints map[printKey]*print
	oldest *list.List // of prints; the last one goes first

	// See read.go. begun has every open file and every open that is on its way, and turns counts the steps in anotherAt.
	streams  map[source]map[*stream]bool
	begun    map[*begun]bool
	turns    int
	stored   int64
	contents map[contentKey]*content
	kept     int64
	wholes   map[wire.Location]*whole

	writes *writes // nil as long as every volume is read-only, see writer.go
}

// NewCommon returns what the volumes over these files share.
func NewCommon(files Files, gates Gates) *Common {
	c := &Common{
		files: files, gates: gates,
		rooms: map[string]*room{}, silent: map[wire.Location]*silence{}, came: map[news]time.Time{}, outages: map[wayKey]*outage{}, refused: make(chan struct{}), left: make(chan struct{}),
		streams: map[source]map[*stream]bool{}, begun: map[*begun]bool{},
	}
	c.clear()
	gates.Watch(c.gatesChanged)
	return c
}

// clear forgets what servers have said, but for the names, see keepNames. The caller holds the lock.
func (c *Common) clear() {
	c.epoch++
	lists := c.lists
	c.lists, c.listed, c.recent, c.names = map[listKey]*folder{}, map[wire.Location]map[*folder]bool{}, list.New(), 0
	for _, l := range lists {
		c.keepNames(l)
	}
	c.prints, c.oldest = map[printKey]*print{}, list.New()
	c.contents, c.kept = map[contentKey]*content{}, 0
	c.wholes = map[wire.Location]*whole{}
	if c.writes != nil {
		c.writes.links = map[wire.Location]linkAnswer{}
	}
}

// Forget forgets all lists of all volumes, because the user has changed a connection, or if it gets none, any of them. Files that are open are
// read to their end. What our own steps have done stays: programs still get a list that is on its way, and it can be older than that. What is
// silent at another connection stays so, and so does a call to it that is on its way: otherwise each change would let the programs wait there
// once more. "" stands for all whose gate is shut.
//
// The first one is that which was changed, and it counts for every place on whose way it is. The others only need it. They count where the
// place is at their own server: a joined connection among them has other parts, and nothing has happened to those.
func (c *Common) Forget(changed ...string) {
	c.mu.Lock()
	outages := maps.Clone(c.outages)
	c.mu.Unlock()
	isAnswer := slices.Contains(changed, "") // the user has only said that a server is the right one
	maps.DeleteFunc(outages, func(way wayKey, o *outage) bool {
		if len(changed) == 0 || way.passes(changed[0]) || slices.ContainsFunc(changed[1:], way.endsAt) || isAnswer && c.gates.Shut(o.at) != nil {
			return false
		}
		return way.way != "" || c.files.Room(o.at).Connection == way.connection // or nobody knows what is on the way
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clear()
	for _, o := range outages {
		c.restarts(o)
		if !isAnswer {
			o.changed = time.Now()
		}
	}
}

// restarts forgets what was silent behind some gates, and says that a call from before says nothing. The caller holds the lock.
func (c *Common) restarts(o *outage) {
	o.back = time.Now()
	maps.DeleteFunc(c.silent, func(_ wire.Location, is *silence) bool { return is.outage == o })
}

// Sleep is Service.Sleep.
func (c *Common) Sleep(isAsleep bool) {
	if isAsleep {
		c.refuse(errAsleep)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusal != errAsleep {
		return
	}
	c.refusal, c.refused, c.awoke = nil, make(chan struct{}), time.Now()
	clear(c.silent)
	c.clear() // the clock that says how old a list is has stood still, and a night can have gone by
	if c.writes != nil {
		clear(c.writes.own)
	}
}

// Close ends all reading. Every call that needs a server is an error from then on.
func (c *Common) Close() {
	c.refuse(errStopping)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, all := range c.streams {
		for s := range all {
			c.drop(s)
		}
	}
}

// refuse returns when nobody waits any more.
func (c *Common) refuse(reason error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusal == nil {
		close(c.refused)
	}
	if c.refusal != errStopping {
		c.refusal = reason
	}
	for _, all := range c.streams {
		for s := range all {
			s.rest()
		}
	}
	for c.programs > 0 {
		left := c.left
		c.mu.Unlock()
		<-left
		c.mu.Lock()
	}
}

// wayKey is a connection and Room.Way: a connection that joins others has one for each of them, and one for its root, which is never away.
type wayKey struct{ connection, way string }

// passes reports whether a connection is on the way.
func (k wayKey) passes(connection string) bool {
	return k.connection == connection || k.way != "" && slices.Contains(strings.Split(k.way, "\n"), connection)
}

// endsAt reports whether a connection has the server at the end of the way.
func (k wayKey) endsAt(connection string) bool {
	return cmp.Or(k.way[strings.LastIndex(k.way, "\n")+1:], k.connection) == connection
}

// outage is what the gates on a way have said. What happens to one part of a joined connection says nothing about the others.
type outage struct {
	at    wire.Location // a place behind them
	since time.Time     // when they were shut, or zero if they are open
	back  time.Time     // when they have last opened after they were shut for longer than for a question about the root, or the connection has changed
	// changed is when the user has last changed a connection on the way, which can lead to another server since.
	changed time.Time
}

// gatesChanged forgets the errors of folders at the servers that can be asked again. What is silent at a healthy server stays so, or every
// program would wait for it again.
func (c *Common) gatesChanged() {
	c.mu.Lock()
	outages := slices.Collect(maps.Values(c.outages))
	c.mu.Unlock()
	for _, o := range outages {
		isShut := c.gates.Shut(o.at) != nil
		c.mu.Lock()
		switch {
		case isShut && o.since.IsZero():
			o.since = time.Now()
		case !isShut:
			c.works(o)
			for _, l := range c.lists {
				if l.isDone && l.outage == o {
					l.until = time.Time{} // but not what was known before
				}
			}
		}
		c.mu.Unlock()
	}
}

// works ends an outage. An answer of the server says so before the gate does: who hears of that answer and asks for something else must not
// wait for a call from before the outage. The caller holds the lock.
func (c *Common) works(o *outage) {
	if !o.since.IsZero() && time.Since(o.since) >= silentCheck {
		c.restarts(o)
	}
	o.since = time.Time{}
}

// sends says that a call goes out, and when. Its gate can have opened a moment before the news of that is here, and then the call is not one
// from before the outage.
func (c *Common) sends(at wire.Location, o *outage) time.Time {
	asked := time.Now()
	isOpen := c.gates.Shut(at) == nil
	c.mu.Lock()
	defer c.mu.Unlock()
	if isOpen && o.since.Before(asked) {
		c.works(o)
	}
	return time.Now()
}

// isLost reports whether a call was sent before its server came back or its connection has changed, or before the computer has slept. Its connection can be dead without
// saying so. So nobody else waits for it, and that it has no answer says nothing. The caller holds the lock.
func (c *Common) isLost(o *outage, sent time.Time) bool {
	return !sent.IsZero() && (sent.Before(c.awoke) || sent.Before(o.back))
}

// job is work for one or more programs. It goes on when all of them have left, for the next one who asks.
type job struct {
	done    chan struct{}
	isDone  bool
	waiting int           // programs
	nobody  chan struct{} // closed when the last one has left before the end
	isAlone bool          // nobody is closed
	// place counts only as long as somebody waits for the call that has it, unless it keeps a connection from everybody.
	place *place
}

func newJob() job { return job{done: make(chan struct{}), nobody: make(chan struct{})} }

// ends says that a job is done. The caller holds the lock.
func (j *job) ends() {
	j.isDone = true
	close(j.done)
}

// join lets a program wait for a job, with leave. The caller holds the lock.
func (c *Common) join(j *job) (refused <-chan struct{}) {
	j.waiting++
	c.programs++
	return c.refused
}

// wait returns when a job is done, or before that with an error, if the program is ended or nobody may wait any more.
func (c *Common) wait(ctx context.Context, j *job, refused <-chan struct{}) (err error) {
	select {
	case <-j.done:
	case <-ctx.Done():
		err = context.Cause(ctx)
	case <-refused:
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !j.isDone && err == nil {
		err = c.refusal
		if err == nil { // the computer is awake again
			err = errAsleep
		}
	} else if j.isDone {
		err = nil
	}
	j.waiting--
	c.hasGone()
	if j.waiting == 0 && !j.isDone && !j.isAlone {
		j.isAlone = true
		close(j.nobody)
		j.place.leave()
	}
	return err
}

// hasGone says that a program does not wait any more. The caller holds the lock.
func (c *Common) hasGone() {
	c.programs--
	close(c.left)
	c.left = make(chan struct{})
}

// holds says that a call for a job has a place. Without a program, it does not count.
func (c *Common) holds(j *job, p *place) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if j.place = p; j.isAlone {
		p.leave()
	}
}

// silence is a file or a folder that has not answered. If it isForSteps, a deletion, a rename or a new folder has had no answer there: that
// says nothing about lists and files, and others can go on to read them.
type silence struct {
	err        error
	isForSteps bool
	outage     *outage // of the gates on the way there
}

// asking is what a call was for. Whoever gets the one can wait for the other in vain.
type asking int

const (
	forAnswer  asking = iota // a list, a look or an open
	forContent               // something of the content of a file: that others can open it says nothing about that
	forStep                  // a deletion, a rename or a new folder: that says nothing about lists and files, and others go on to read them
)

// news is an answer about a file or a folder, or something of the content of a file.
type news struct {
	at        wire.Location
	isContent bool
}

// comes says that there is news of a file or a folder. The caller holds the lock.
func (c *Common) comes(is news) {
	now := time.Now()
	if now.Sub(c.cameSince) > 2*answerLimit {
		c.cameBefore, c.came, c.cameSince = c.came, map[news]time.Time{}, now
	}
	c.came[is] = now
	if old := c.silent[is.at]; old != nil && !old.isForSteps {
		delete(c.silent, is.at)
	}
}

// hasCome reports whether there was news after a moment. The caller holds the lock.
func (c *Common) hasCome(is news, sent time.Time) bool {
	return c.came[is].After(sent) || c.cameBefore[is].After(sent)
}

// goesSilent remembers that nobody has got an answer about a place since a call was sent. The caller holds the lock.
func (c *Common) goesSilent(at wire.Location, o *outage, err error, sent time.Time, what asking) {
	switch old := c.silent[at]; {
	case c.isLost(o, sent), c.writes != nil && c.writes.isFrom(at, sent),
		what != forStep && c.hasCome(news{at, true}, sent), what == forAnswer && c.hasCome(news{at, false}, sent),
		what == forStep && old != nil && !old.isForSteps: // which holds for the steps too
		return
	}
	is := &silence{err, what == forStep, o}
	c.silent[at] = is
	forget := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.silent[at] == is {
			delete(c.silent, at)
		}
	}
	time.AfterFunc(silentCheck, func() {
		if c.gates.Shut(at) == nil {
			time.AfterFunc(silentFor-silentCheck, forget)
			return
		}
		forget() // it is the server
	})
}

// isSilent returns the error of a place, or of a folder above it, that was silent a moment ago. If only a step had no answer, that counts for
// the steps in just this folder, because only that one is locked while they wait. The caller holds the lock.
func (c *Common) isSilent(at wire.Location, isForStep bool) error {
	if len(c.silent) == 0 {
		return nil
	}
	for isHere := true; ; isHere = false {
		if is := c.silent[at]; is != nil && (!is.isForSteps || isForStep && isHere) {
			return is.err
		}
		if at.Path == "" {
			return nil
		}
		at.Path, _ = split(at.Path)
	}
}

// waits is true for the errors that say nothing but that a server was silent or its connection lost.
func waits(err error) bool {
	code := wire.CodeOf(err)
	return err != nil && (code == wire.CodeRemoteTimeout || code == wire.CodeRemoteUnreachable)
}

// isSilence reports whether an error can be about the file or folder that somebody has asked for. That a server takes no more connections
// says nothing about it.
func isSilence(err error) bool { return waits(err) && !errors.As(err, new(wire.AboutServer)) }

// room has the lines of one connection. All volumes that get files over it share them.
type room struct {
	streams, lists line
	isLimited      bool // see Room
	together       int
	heard          time.Time // when the gate was last told that something has come
	guests         map[*Guest]bool
}

// roomOf returns the room for a place, and what the gates on the way there have said.
func (c *Common) roomOf(at wire.Location) (*room, *outage) {
	allows := c.files.Room(at)
	c.mu.Lock()
	defer c.mu.Unlock()
	way := wayKey{at.Connection, allows.Way}
	o := c.outages[way]
	if o == nil {
		o = &outage{at: at}
		c.outages[way] = o
	}
	r := c.rooms[allows.Connection]
	if r == nil {
		r = &room{}
		r.streams.room, r.lists.room = r, r
		c.rooms[allows.Connection] = r
	}
	r.streams.most, r.lists.most = max(1, allows.Streams), max(1, allows.Lists)
	r.isLimited, r.together = allows.IsLimited, allows.Together
	r.next(false)
	return r, o
}

// line gives out the places for one kind of calls over one connection, in the order in which they are asked for. The lock of Common
// guards it.
type line struct {
	room       *room
	most, used int
	waiting    []*ticket
	last       time.Time        // when somebody has got the place of a call that had an answer
	streams    map[*stream]bool // those that have a place
	// quiet is how many places count only for a folder, see quietFor. wasOther says that the last one who got a place wanted something else.
	quiet    map[wire.Location]int
	wasOther bool
}

type ticket struct {
	folder wire.Location
	since  time.Time
	place  *place
	ready  chan struct{}
}

// quietFor is how long a call can be silent until its place counts only for the folder in which it looks for something: then the next one in
// the line gets a place. Those who want something in the same folder get only every second one while others wait. Otherwise a crowd in a
// dead folder would hold up everybody at a healthy server.
const quietFor = 5 * time.Second

// place is for one call, or for a stream.
type place struct {
	line      *line
	folder    wire.Location
	since     time.Time
	isLeft    bool
	isQuiet   bool
	hasAnswer bool // the last call had one
	holds     int  // calls that are on their way, and one for whoever has the place
	counts    counts
}

// counts says for whom there is less room because of a place.
type counts int

const (
	forNobody counts = iota
	forFolder
	forAll
)

func (l *line) hasRoom() bool {
	return l.used < l.most && (!l.room.isLimited || l.room.streams.used+l.room.lists.used < l.room.together)
}

// free returns a place if there is one, or nil. Then nobody waits, see next.
func (l *line) free(folder wire.Location) *place {
	if !l.hasRoom() {
		return nil
	}
	return l.give(folder)
}

func (l *line) give(folder wire.Location) *place {
	l.used++
	return &place{line: l, folder: folder, since: time.Now(), holds: 1, counts: forAll}
}

// first returns whose turn it is, or nil.
func (l *line) first() *ticket {
	if len(l.waiting) == 0 || !l.hasRoom() {
		return nil
	}
	i := slices.IndexFunc(l.waiting, func(t *ticket) bool { return (l.quiet[t.folder] == 0) != l.wasOther })
	return l.waiting[max(i, 0)]
}

// next gives free places to those who wait. isAnswer says that they come from a call that had an answer.
func (r *room) next(isAnswer bool) {
	for {
		var l *line
		var t *ticket
		for _, one := range []*line{&r.streams, &r.lists} {
			if first := one.first(); first != nil && (t == nil || first.since.Before(t.since)) {
				l, t = one, first
			}
		}
		if t == nil {
			return
		}
		l.waiting = slices.DeleteFunc(l.waiting, func(other *ticket) bool { return other == t })
		l.wasOther = l.quiet[t.folder] == 0
		t.place = l.give(t.folder)
		close(t.ready)
		if isAnswer {
			l.last = t.place.since
			if r.isLimited { // both lines wait for the same connections
				r.streams.last, r.lists.last = l.last, l.last
			}
		}
	}
}

// wanted is how many of those who wait could have the place of a stream.
func (r *room) wanted() int {
	if r.isLimited {
		return len(r.streams.waiting) + len(r.lists.waiting)
	}
	return len(r.streams.waiting)
}

// settle looks for whom a place counts, after something about it has changed.
func (p *place) settle() {
	is := forAll
	switch {
	case p.line.room.isLimited && p.holds > 0:
	case p.isLeft:
		is = forNobody
	case p.isQuiet:
		is = forFolder
	}
	if is == p.counts {
		return
	}
	p.line.add(p, -1)
	p.counts = is
	p.line.add(p, 1)
	p.line.room.next(p.hasAnswer && !p.isQuiet)
}

func (l *line) add(p *place, n int) {
	switch p.counts {
	case forAll:
		l.used += n
	case forFolder:
		if l.quiet == nil {
			l.quiet = map[wire.Location]int{}
		}
		if l.quiet[p.folder] += n; l.quiet[p.folder] == 0 {
			delete(l.quiet, p.folder)
		}
	}
}

// leave says that nobody waits any more for what has this place. The caller holds the lock.
func (p *place) leave() {
	if p != nil {
		p.isLeft = true
		p.settle()
	}
}

// ends is for whoever has got the place, and once. The caller holds the lock.
func (p *place) ends() {
	if p != nil {
		p.holds--
		p.leave()
	}
}

// waiting is a call, or a read of a stream, that waits for the server.
type waiting struct {
	common *Common
	place  *place
	timer  *time.Timer
	since  time.Time
	isCall bool
	isOver bool
}

// waitsFor says that somebody waits for the server from now on. A stream has its connection for longer than for one read.
func (c *Common) waitsFor(p *place, isCall bool) *waiting {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := &waiting{common: c, place: p, since: time.Now(), isCall: isCall}
	w.timer = time.AfterFunc(quietFor, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !w.isOver && time.Since(w.since) >= quietFor {
			p.isQuiet = true
			p.settle()
		}
	})
	if isCall {
		p.holds++
		p.settle()
	}
	return w
}

// hears says that something of a file has come, and more is to come. It returns since when nothing more has.
func (w *waiting) hears(at wire.Location) time.Time {
	w.common.mu.Lock()
	defer w.common.mu.Unlock()
	w.common.comes(news{at, true})
	w.since = time.Now()
	w.timer.Reset(quietFor)
	if w.place.hasAnswer = true; w.place.isQuiet {
		w.place.isQuiet = false
		w.place.settle()
	}
	return w.since
}

// ends says that nobody waits any more, or that the call has ended.
func (w *waiting) ends(hasAnswer bool) {
	w.common.mu.Lock()
	defer w.common.mu.Unlock()
	w.isOver = true
	w.timer.Stop()
	p := w.place
	p.hasAnswer, p.isQuiet = hasAnswer, false
	if w.isCall {
		p.holds--
	}
	p.settle()
}

// isAnswer reports whether a server has said something, if this is the error of a call.
func isAnswer(err error) bool { return !waits(err) }

// enter waits for a place, as long as others get those of calls that had an answer. The error is errNobody if the last program of the job
// leaves before.
func (c *Common) enter(l *line, at wire.Location, j *job) (*place, error) {
	begun, folder := time.Now(), folderOf(at)
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := l.free(folder); p != nil {
		return p, nil
	}
	t := &ticket{folder: folder, since: begun, ready: make(chan struct{})}
	l.waiting = append(l.waiting, t)
	for t.place == nil {
		now := time.Now()
		left := answerLimit
		if last := l.last; last.After(begun) {
			left -= now.Sub(last)
		} else {
			left -= now.Sub(begun)
		}
		if left <= 0 || j.isAlone {
			l.waiting = slices.DeleteFunc(l.waiting, func(other *ticket) bool { return other == t })
			if j.isAlone {
				return nil, errNobody
			}
			return nil, errNoAnswer
		}
		pause, isLimited := min(left, l.room.press(now)), l.room.isLimited
		if isLimited {
			pause = min(pause, lookAgain)
		}
		timer := time.NewTimer(pause)
		c.mu.Unlock()
		select {
		case <-t.ready:
		case <-j.nobody:
		case <-timer.C:
			if isLimited {
				c.roomOf(at)
			}
		}
		timer.Stop()
		c.mu.Lock()
	}
	return t.place, nil
}

// asks makes a call that has a place. The gate makes it once more if its connection was lost, but if nobody has waited for it any more, its
// place is that of somebody else by then, and it stays lost.
func (c *Common) asks(ctx context.Context, at wire.Location, p *place, call func(ctx context.Context) error) error {
	var err error = errNoAnswer
	return c.gates.Ask(ctx, at, func(ctx context.Context) error {
		c.mu.Lock()
		isFree := p.holds == 0
		c.mu.Unlock()
		if !isFree {
			w := c.waitsFor(p, true)
			err = call(ctx)
			w.ends(isAnswer(err))
		}
		return err
	})
}

// lookAgain is how often somebody who waits asks for the room, if that can change without a call of a volume.
const lookAgain = time.Second

// folderOf returns the folder in which something is.
func folderOf(at wire.Location) wire.Location {
	at.Path, _ = split(at.Path)
	return at
}

// split returns the folder and the name of a path.
func split(path string) (dir, name string) {
	i := strings.LastIndexByte(path, '/')
	return path[:max(i, 0)], path[i+1:]
}

func join(dir, name string) string {
	if dir == "" || name == "" {
		return dir + name
	}
	return dir + "/" + name
}
