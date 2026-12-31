package volume

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// mostSkipped is how much a stream reads over to get to the position that somebody wants. A jump is not cheaper.
	mostSkipped = 1 << 20
	// leastStored is what a stream costs that has nothing in store.
	leastStored = 4 << 10
	// A stream gives its place away if somebody waits and nobody has used it for idleFor, or it has had the place for turn.
	idleFor, turn = 200 * time.Millisecond, 5 * time.Second
	// leaveLimit is how long a stream that has to give its connection back can take for that until its place counts as free.
	leaveLimit = time.Second
	// What a stream has in store is kept for storedFor, and of all streams without a place at most mostStoredInAll.
	storedFor, mostStoredInAll = time.Minute, 32 << 20
	// lostPause comes before the second try after a stream has failed, as in queue.twice.
	lostPause = 100 * time.Millisecond
	// heardPause is how often a gate is told that something has come.
	heardPause = time.Second
	// Of a file whose size nobody knows, the content is read at the first open, up to mostWhole. It is kept for wholeFor at most, and of all
	// of them at most mostWholes.
	mostWhole, wholeFor, mostWholes = 64 << 20, time.Minute, 128 << 20
	// wholeLimit is how long that can go on when nobody waits for it any more.
	wholeLimit = 10 * time.Minute
)

// source is one version of one file.
type source struct {
	at      wire.Location
	version string
	epoch   int
	// owner is the only one that may read what was read of a weak version, because nothing of that may be kept.
	owner *reader
}

// stream reads a source from a position on. It belongs to nobody, so everybody who wants the next bytes can take it. The lock of Common
// guards everything but the reading.
type stream struct {
	Stream
	source
	begun
	now      wire.Entry // what the server has said about the file
	size     int64
	from     int64
	pos      int64  // of the next byte that somebody gets, in front of unread
	unread   []byte // that a program has not taken because it was ended
	isBusy   bool
	used     time.Time
	place    *place
	resting  chan struct{} // closed when it was told to give its connection back
	isTold   bool
	isEnded  bool
	isGone   bool  // it has given its place back
	stored   int64 // as counted in Common.stored
	forgetIn *time.Timer
}

// rest makes a stream give its connection back. The caller holds the lock.
func (s *stream) rest() {
	if !s.isTold {
		s.isTold = true
		close(s.resting)
		s.Rest()
	}
}

// press tells streams to leave their places to those who wait, and returns when it is worth to look again. The caller holds the lock.
func (r *room) press(now time.Time) (pause time.Duration) {
	pause = answerLimit
	wanted := r.wanted()
	if wanted == 0 {
		return pause
	}
	r.sendsAway()
	idle := []*stream{}
	leaving := 0
	for s := range r.streams.streams {
		switch wait := idleFor - now.Sub(s.used); {
		case s.place.isLeft:
		case s.isBusy:
			pause = min(pause, idleFor) // nobody says when that ends
		case s.isTold:
			leaving++
		case wait > 0:
			pause = min(pause, wait)
		default:
			idle = append(idle, s)
		}
	}
	slices.SortFunc(idle, func(a, b *stream) int { return a.used.Compare(b.used) })
	for _, s := range idle[:min(len(idle), max(0, wanted-leaving))] {
		s.rest()
	}
	return pause
}

// begun says when somebody has begun to read at a place, and with which file: turn is 0 for the one that is there now. The lock of Common guards it.
type begun struct {
	place wire.Location
	when  time.Time
	turn  int
}

// anotherAt is for a step of ours that has brought something to a place, or has taken something away. A version says only the size and the time of
// a file, and the next one there can have the same. So whoever has begun to read there before when goes on with the file of before, and only with
// that: no new reader gets one of its streams, and none of these opens what is there now. The caller holds the lock.
func (c *Common) anotherAt(at wire.Location, when time.Time) {
	isThere := func(other wire.Location) bool { return other.Connection == at.Connection && isIn(other.Path, at.Path) }
	c.turns++ // those of one step belong together
	leaves := func(b *begun) {
		if b.turn == 0 && isThere(b.place) && b.when.Before(when) {
			b.turn = c.turns
		}
	}
	for b := range c.begun {
		leaves(b)
	}
	for _, all := range c.streams {
		for s := range all {
			leaves(&s.begun)
		}
	}
	for key, is := range c.contents {
		if isThere(key.at) && is.came.Before(when) {
			c.kept -= int64(len(is.data))
			delete(c.contents, key)
		}
	}
	maps.DeleteFunc(c.wholes, func(other wire.Location, w *whole) bool { return isThere(other) && w.sent.Before(when) })
}

// take returns a stream for a reader that is at a position, or up to 1 MiB before it, or nil. The caller holds the lock.
func (c *Common) take(r *reader, off int64) (best *stream) {
	for s := range c.streams[r.from] {
		if !s.isBusy && s.turn == r.begun.turn && s.pos <= off && off <= s.pos+mostSkipped && (best == nil || s.pos > best.pos) && r.fits(s.now) {
			best = s
		}
	}
	if best != nil {
		best.isBusy = true
		r.knows(best.now)
	}
	return best
}

// back lets the next one have a stream. The caller holds the lock.
func (c *Common) back(s *stream) {
	s.isBusy, s.used = false, time.Now()
	switch {
	case s.isEnded:
		return
	case s.pos == s.size, s.owner != nil && s.owner.isClosed:
		c.drop(s)
		return
	case s.place.isLeft, time.Since(s.place.since) >= turn && s.place.line.room.wanted() > 0:
		s.rest()
	}
	s.forgetIn.Reset(storedFor)
	c.counts(s)
}

// counts notes what a stream without a place can have in store, and drops the oldest ones if that is too much for all together. One that
// somebody reads counts afterwards. The caller holds the lock.
func (c *Common) counts(s *stream) {
	if s.isBusy && !s.isEnded {
		return
	}
	c.stored -= s.stored
	s.stored = 0
	if s.isEnded || !s.place.isLeft {
		return
	}
	s.stored = MostStored
	if read := s.pos - s.from; read < FirstPart {
		s.stored = FirstPart - read
	}
	s.stored = min(s.stored, s.size-s.pos) + int64(len(s.unread)) + leastStored
	for c.stored += s.stored; c.stored > mostStoredInAll; {
		var oldest *stream
		for _, all := range c.streams {
			for other := range all {
				if !other.isBusy && other.stored > 0 && (oldest == nil || other.used.Before(oldest.used)) {
					oldest = other
				}
			}
		}
		if oldest == nil {
			return
		}
		c.drop(oldest)
	}
}

// drop ends a stream. The caller holds the lock.
func (c *Common) drop(s *stream) {
	if s.isEnded {
		return
	}
	s.isEnded = true
	c.counts(s)
	s.rest()
	s.Close()
	s.forgetIn.Stop()
	select {
	case <-s.Rests(): // at once, so that the next open finds the place
		s.gone()
	default:
	}
	delete(c.streams[s.source], s)
	if len(c.streams[s.source]) == 0 {
		delete(c.streams, s.source)
	}
}

// begin opens the file of a reader at a position. Ask has a limit of its own, and until is only for what is left of that after a stream that
// has failed.
func (c *Common) begin(j *job, r *reader, o *outage, off int64, p *place, until time.Time) (*stream, error) {
	from, at := r.from, r.from.at
	is := &begun{place: at, when: time.Now()}
	c.mu.Lock()
	seen, known := r.seen(), r.known
	err := c.isSilent(at, false)
	if known != nil && c.silent[at] == nil {
		err = nil // a film does not end because the list of its folder takes too long
	}
	if r.begun.turn != 0 {
		err = errOtherFile // see anotherAt
	}
	if err != nil {
		p.ends()
	} else {
		c.begun[is] = true
	}
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	c.holds(j, p)
	var (
		opened     Stream
		now        wire.Entry
		sent, said time.Time
		over       bool
	)
	ctx := context.Background()
	if !until.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, until)
		defer cancel()
	}
	err = c.asks(ctx, at, p, func(ctx context.Context) error {
		began := c.sends(at, o)
		c.mu.Lock()
		sent = began
		c.mu.Unlock()
		s, is, err := c.files.Open(ctx, at, seen, off)
		c.mu.Lock()
		defer c.mu.Unlock()
		if isAnswer(err) {
			c.comes(news{at, false}) // also for those who have asked before
		}
		if over { // nobody takes it any more
			if s != nil && err == nil {
				c.discards(p, s)
			}
			return err
		}
		if opened != nil {
			opened.Close()
		}
		opened, now, said = nil, is, began
		if err == nil {
			opened = s
		}
		return err
	})
	if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		err = errNoAnswer
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.begun, is)
	over = true
	if err != nil {
		if opened != nil {
			c.discards(p, opened)
		}
		p.ends()
		if !sent.IsZero() && isSilence(err) {
			c.goesSilent(at, o, err, sent, forAnswer)
		}
		return nil, &unopened{err, now, said}
	}
	c.works(o)
	if is.turn != 0 { // nobody knows which of the two files this is
		c.discards(p, opened)
		p.ends()
		return nil, errOtherFile
	}
	if r.known != known && !r.fits(now) { // two reads have asked at the same time, and the other one has got another version first
		c.discards(p, opened)
		p.ends()
		return nil, &unopened{errOther, now, said}
	}
	r.knows(now)
	r.view.confirms(r.file.Path, now, said)
	s := &stream{Stream: opened, source: from, begun: *is, now: *r.known, size: *seen.Size, from: off, pos: off, isBusy: true, used: time.Now(), place: p, resting: make(chan struct{})}
	s.forgetIn = time.AfterFunc(storedFor, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !s.isBusy {
			c.drop(s)
		}
	})
	if c.streams[from] == nil {
		c.streams[from] = map[*stream]bool{}
	}
	c.streams[from][s] = true
	if p.line.streams == nil {
		p.line.streams = map[*stream]bool{}
	}
	p.line.streams[s] = true
	isLimited := p.line.room.isLimited
	go func() {
		select {
		case <-s.Rests():
		case <-s.resting:
			timer := time.NewTimer(leaveLimit)
			defer timer.Stop()
			late := timer.C
			if isLimited { // then its connection is one that nobody else has
				late = nil
			}
			select {
			case <-s.Rests():
			case <-late:
			}
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		s.gone()
		c.counts(s)
	}()
	return s, nil
}

// discards ends a stream that nobody gets. If the number of connections is limited, its place is free when it has given back its own. The
// caller holds the lock.
func (c *Common) discards(p *place, s Stream) {
	p.holds++
	s.Close()
	go func() {
		<-s.Rests()
		c.mu.Lock()
		defer c.mu.Unlock()
		p.holds--
		p.settle()
	}()
}

// gone gives the place of a stream to the next one. The caller holds the lock.
func (s *stream) gone() {
	if !s.isGone {
		s.isGone = true
		delete(s.place.line.streams, s)
		s.place.ends()
	}
}

// errOther ends a stream of another version than the one that another read of the same open file has got meanwhile.
var errOther = errors.New("the file has changed between two reads")

// unopened is the error of an open with what the server has said about the file.
type unopened struct {
	error
	now  wire.Entry
	said time.Time
}

func (u *unopened) Unwrap() error { return u.error }

// reader is an open file.
type reader struct {
	view *view
	file Node
	from source
	data []byte // of a file whose size was not known, in place of streams

	mu     sync.Mutex
	failed error // the file at the server is another one by now

	// The lock of Common guards these. known is what the server has said about the file at its first open. Lists of some servers have no times,
	// or only minutes, and then only this shows that the file has become another one between two streams.
	known    *wire.Entry
	begun    begun
	isClosed bool
}

// seen is what the next stream has to find. The caller holds the lock of Common.
func (r *reader) seen() wire.Entry {
	if r.known != nil {
		return *r.known
	}
	_, name := split(r.file.Path)
	return wire.Entry{Name: name, Path: r.from.at.Path, Kind: wire.File, Size: &r.file.Size, MTime: r.file.MTime}
}

// fits reports whether what a server has said about a file can be the version that a reader has begun with. The caller holds the lock of
// Common.
func (r *reader) fits(now wire.Entry) bool {
	return r.known == nil || r.known.MTime == nil || now.MTime == nil || now.MTime.Equal(*r.known.MTime)
}

// knows notes what a server has said about the version that a reader has begun with. The caller holds the lock of Common.
func (r *reader) knows(now wire.Entry) {
	if r.known == nil || r.known.MTime == nil {
		if r.known = &now; now.MTime == nil {
			r.known.MTime = r.file.MTime
		}
	}
}

// Open implements View.
func (v *view) Open(ctx context.Context, file Node) (Reader, error) {
	c := v.common
	c.mu.Lock()
	isStale := v.numbered(file).File != file.File // see writable.isStale
	c.mu.Unlock()
	if isStale {
		return nil, errOtherFile
	}
	return v.open(ctx, file, false)
}

// open is Open. With isAlone, everything comes from the server from now on, and not from a stream that somebody has begun before.
func (v *view) open(ctx context.Context, file Node, isAlone bool) (opened Reader, err error) {
	if file.Kind != wire.File {
		return nil, wire.Errorf(wire.CodeBadRequest, "%q is a folder", file.Path)
	}
	c, at := v.common, v.place(file.Path)
	if hasNoSize(file.Version) {
		return v.openWhole(ctx, file)
	}
	allows, o := c.roomOf(at)
	streams := &allows.streams
	c.mu.Lock()
	r := &reader{view: v, file: file, from: source{at: at, version: file.Version, epoch: c.epoch}, begun: begun{place: at, when: time.Now()}}
	if file.IsWeak || isAlone {
		r.from.owner = r
	}
	c.begun[&r.begun] = true
	defer func() {
		if err != nil {
			c.mu.Lock()
			delete(c.begun, &r.begun)
			c.mu.Unlock()
		}
	}()
	err = c.isSilent(at, false)
	// The one before may just have been ended, or have only looked. But a list without times does not show that the file has changed since.
	isRead := false
	for s := range c.streams[r.from] {
		isRead = isRead || !s.isBusy && s.turn == 0 && s.pos == 0 && time.Since(s.used) < shortestList
	}
	if err == nil && !isRead {
		err = c.refusal
	}
	var p *place
	if err == nil && !isRead {
		p = streams.free(folderOf(at))
	}
	if p == nil {
		c.mu.Unlock()
		if reason := c.gates.Shut(at); err == nil && !isRead && reason != nil {
			err = reason.AsError()
		}
		if err != nil {
			return nil, err
		}
		if isRead || file.Size > 0 {
			return r, nil // the first read asks
		}
		c.mu.Lock() // nobody reads an empty file, so it is now or never that somebody hears that it is not empty any more
	}
	j := newJob()
	refused := c.join(&j)
	c.mu.Unlock()
	var failed error
	go func() {
		var s *stream
		var err error
		if p == nil {
			p, err = c.enter(streams, at, &j)
		}
		if err == nil {
			s, err = c.begin(&j, r, o, 0, p, time.Time{})
		}
		if err != nil {
			err = r.learns(err)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		failed = err
		if s != nil {
			c.back(s)
		}
		j.ends()
	}()
	if err := c.wait(ctx, &j, refused); err != nil {
		_ = r.Close() // what comes now is for others, and nothing of a weak version is
		return nil, err
	}
	if failed != nil {
		return nil, failed
	}
	return r, nil
}

// learns puts what the server has said about the file at an open into its list, and returns the error for the program.
func (r *reader) learns(err error) error {
	u := (*unopened)(nil)
	if !errors.As(err, &u) {
		return err
	}
	switch wire.CodeOf(u.error) {
	case wire.CodeChanged:
		r.view.finds(r.file.Path, r.file.Version, u.now, u.said, false)
	case wire.CodePathNotFound:
		r.view.finds(r.file.Path, r.file.Version, u.now, u.said, true)
	default:
		return u.error
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = u.error
	return u.error
}

// Close implements Reader.
func (r *reader) Close() error {
	c := r.view.common
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.begun, &r.begun)
	if r.isClosed = true; r.from.owner != nil {
		for s := range maps.Clone(c.streams[r.from]) {
			if !s.isBusy {
				c.drop(s)
			}
		}
	}
	return nil
}

// ReadAt implements Reader. As with every io.ReaderAt, the end of the file is io.EOF, also together with the last bytes.
func (r *reader) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, wire.Errorf(wire.CodeBadRequest, "a file has nothing before its start")
	}
	r.mu.Lock()
	err := r.failed
	r.mu.Unlock()
	switch {
	case err != nil:
		return 0, err
	case off >= r.file.Size:
		return 0, io.EOF
	case r.data != nil:
		n := copy(p, r.data[off:])
		return n, endOf(n < len(p))
	case len(p) == 0:
		return 0, nil
	}
	c := r.view.common
	c.mu.Lock()
	g := &pull{job: newJob(), reader: r, want: make([]byte, min(int64(len(p)), r.file.Size-off)), off: off}
	g.stream = c.take(r, off)
	if g.stream == nil && c.refusal != nil {
		defer c.mu.Unlock()
		return 0, c.refusal
	}
	refused := c.join(&g.job)
	if g.refusal = c.refusal; g.refusal != nil { // what the stream has in store needs no server
		g.stream.rest()
		refused = nil
	}
	c.mu.Unlock()
	go g.run()
	if err := c.wait(ctx, &g.job, refused); err != nil {
		return 0, err
	}
	if g.err != nil {
		return 0, g.err
	}
	n := copy(p, g.want)
	return n, endOf(n < len(p))
}

func endOf(isEnd bool) error {
	if isEnd {
		return io.EOF
	}
	return nil
}

// pull gets some bytes of a file. It goes on when its program is ended, because the kernel often asks for the same again.
type pull struct {
	job
	*reader
	stream *stream // that has the position, or nil
	want   []byte
	off    int64
	err    error
	// refusal is what it ends with after what the stream has in store, or nil.
	refusal error
}

func (g *pull) run() {
	c := g.view.common
	n, err := g.fill()
	c.mu.Lock()
	defer c.mu.Unlock()
	g.err = err
	if s := g.stream; s != nil {
		if g.isAlone && n > 0 { // nobody has got them
			s.unread = append(slices.Clone(g.want[len(g.want)-n:]), s.unread...)
			s.pos -= int64(n)
		}
		c.back(s)
	}
	g.ends()
}

// fill reads what is wanted, from one stream after the other. The last one stays in g.stream, and n is what has come from it.
func (g *pull) fill() (n int, err error) {
	c, at := g.view.common, g.from.at
	r, o := c.roomOf(at)
	quiet := time.Now() // since when nothing has come
	var until time.Time // the end of the second try
	isNew, done := false, 0
	for {
		if g.stream == nil {
			inLine := time.Now()
			p, err := c.enter(&r.streams, at, &g.job)
			if err != nil {
				return 0, err
			}
			quiet = quiet.Add(time.Since(inLine))
			if !until.IsZero() {
				until = quiet.Add(answerLimit)
			}
			if g.stream, err = c.begin(&g.job, g.reader, o, g.off+int64(done), p, until); errors.Is(err, errOther) {
				continue // it asks for the version of the other one
			} else if err != nil {
				return 0, g.learns(err)
			}
			isNew, quiet = true, time.Now() // the server has answered, perhaps after almost all of the time
		} else {
			c.holds(&g.job, g.stream.place)
		}
		n, hasCome, err := g.read(r, g.want[done:], g.off+int64(done), &quiet)
		if done += n; err == nil {
			return n, nil
		}
		c.mu.Lock()
		c.drop(g.stream)
		g.stream = nil
		isAlone, refusal := g.isAlone, cmp.Or(g.refusal, c.refusal)
		c.mu.Unlock()
		switch rests := errors.Is(err, ErrRests); {
		case isAlone:
			return 0, errNobody
		case refusal != nil:
			return 0, refusal
		case rests && (hasCome || !isNew):
		case !rests && wire.CodeOf(err) == wire.CodeRemoteTimeout, !until.IsZero():
			if rests {
				err = wire.Errorf(wire.CodeRemoteError, "the server sends nothing of the file")
			}
			if isSilence(err) {
				c.mu.Lock()
				c.goesSilent(at, o, err, quiet, forContent)
				c.mu.Unlock()
			}
			c.gates.Heard(at, err)
			return 0, err
		default:
			// Once more: a stream that ends too early can also mean that its connection was lost, or that its server was started again.
			until = quiet.Add(answerLimit)
			select {
			case <-time.After(lostPause):
			case <-g.nobody:
			}
		}
	}
}

// read takes bytes from the stream until b is full.
func (g *pull) read(r *room, b []byte, off int64, quiet *time.Time) (n int, hasCome bool, err error) {
	c, s := g.view.common, g.stream
	w := c.waitsFor(s.place, false)
	defer func() { w.ends(hasCome || isAnswer(err)) }()
	ends := time.AfterFunc(time.Until(quiet.Add(answerLimit)), func() { s.Close() })
	defer ends.Stop()
	var over []byte
	for n < len(b) {
		part := b[n:]
		if skip := off - s.pos; skip > 0 {
			if over == nil {
				over = make([]byte, min(skip, 64<<10))
			}
			part = over[:min(skip, int64(len(over)))]
		}
		begun := time.Now()
		m := copy(part, s.unread)
		if s.unread = s.unread[m:]; m == 0 {
			m, err = s.Read(part)
		}
		now := time.Now()
		if s.pos >= off {
			n += m
		}
		s.pos += int64(m)
		if m > 0 {
			hasCome, *quiet = true, w.hears(g.from.at)
			ends.Reset(answerLimit)
			// What a stream has had in store says nothing about the server. For the rest somebody has to wait.
			if now.Sub(begun) >= time.Millisecond {
				c.hears(r, g.from.at)
			}
		}
		if err != nil && n < len(b) {
			if errors.Is(err, io.EOF) {
				err = wire.Errorf(wire.CodeRemoteError, "the file has ended %d bytes too early", s.size-s.pos)
			}
			if !now.Before(quiet.Add(answerLimit)) {
				err = errNoAnswer
			}
			return n, hasCome, err
		}
	}
	return n, hasCome, nil
}

// hears tells the gate that something has come, but not for every part.
func (c *Common) hears(r *room, at wire.Location) {
	c.mu.Lock()
	isNews := time.Since(r.heard) >= heardPause
	if isNews {
		r.heard = time.Now()
	}
	c.mu.Unlock()
	if isNews {
		c.gates.Heard(at, nil)
	}
}

// contentKey is one version of a file whose size was found out by reading it.
type contentKey struct {
	at      wire.Location
	version string
}

// content is all of such a file, or ErrTooLarge.
type content struct {
	data []byte
	err  error
	came time.Time
}

// whole is a call for such a file.
type whole struct {
	job
	content
	at       wire.Location
	epoch    int
	version  string
	now      wire.Entry
	isInLine bool
	sent     time.Time // zero as long as nobody was asked
	outage   *outage   // nil until then
	calls    int       // that are on their way; one can go on for longer than programs wait
}

// openWhole opens a file whose size is not in its list. Programs would take it for an empty one. So the first open reads all of it and
// says changed, and whoever looks again sees the size.
func (v *view) openWhole(ctx context.Context, file Node) (Reader, error) {
	c, at := v.common, v.place(file.Path)
	c.mu.Lock()
	opened := func(is *content) (Reader, error) {
		if is.err != nil {
			return nil, is.err
		}
		return &reader{view: v, file: file, data: is.data}, nil
	}
	if is := c.contents[contentKey{at, file.Version}]; is != nil {
		defer c.mu.Unlock()
		return opened(is)
	}
	w := c.wholes[at]
	if w != nil && c.isLost(w.outage, w.sent) {
		w = nil
	}
	err := c.isSilent(at, false)
	switch {
	case err != nil:
	case c.refusal != nil:
		err = c.refusal
	case w != nil && w.isDone: // but its call has not ended
		err = w.err
	}
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if w == nil || w.isInLine && w.isAlone {
		w = &whole{job: newJob(), at: at, epoch: c.epoch, isInLine: true}
		c.wholes[at] = w
		go v.fetchWhole(w, file)
	}
	refused := c.join(&w.job)
	c.mu.Unlock()
	if err := c.wait(ctx, &w.job, refused); err != nil {
		return nil, err
	}
	switch { // the call has ended, so nobody changes sent
	case w.err != nil && wire.CodeOf(w.err) == wire.CodePathNotFound:
		v.finds(file.Path, file.Version, wire.Entry{}, w.sent, true)
	case w.err == nil && w.version != file.Version:
		v.finds(file.Path, file.Version, w.now, w.sent, false) // if another volume has asked, this one has not heard of it
		return nil, wire.Errorf(wire.CodeChanged, "the size of %q is known by now", file.Path)
	}
	return opened(&w.content)
}

func (v *view) fetchWhole(w *whole, file Node) {
	c := v.common
	r, o := c.roomOf(w.at)
	p, err := c.enter(&r.streams, w.at, &w.job)
	if err == nil {
		c.mu.Lock()
		w.isInLine, w.outage = false, o
		c.mu.Unlock()
		c.holds(&w.job, p)
		err = c.asks(context.Background(), w.at, p, func(ctx context.Context) error { return v.askWhole(ctx, w, file) })
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p.ends()
	if w.isDone {
		return
	}
	w.err = err
	if c.wholes[w.at] == w && w.calls == 0 {
		delete(c.wholes, w.at)
	}
	if !w.sent.IsZero() && isSilence(err) {
		c.goesSilent(w.at, o, err, w.sent, forAnswer)
	}
	w.ends()
}

// askWhole is the call to the server. As for a list, its result counts also if it comes late.
func (v *view) askWhole(ctx context.Context, w *whole, file Node) error {
	c := v.common
	began := c.sends(w.at, w.outage)
	c.mu.Lock()
	w.sent = began
	w.calls++
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, wholeLimit)
	defer cancel()
	data, now, err := c.files.Whole(ctx, w.at, mostWhole)
	size := int64(len(data))
	now.Kind, now.Size = wire.File, &size
	n := nodeOf(file.Path, now, began, true)
	is, version, keptFor := content{data: data, came: time.Now()}, n.Version, wholeFor
	switch {
	case err == nil:
		v.finds(file.Path, file.Version, now, began, false)
		if n.IsWeak { // no open would hear of a change, so it is only for those that the first one has sent away, as with a list
			keptFor = min(max(10*is.came.Sub(began), shortestList), wholeFor)
		}
	case errors.Is(err, ErrTooLarge):
		is, version = content{err: ErrTooLarge, came: time.Now()}, file.Version
		v.warn("Nobody knows the size of “" + file.Path + "”, and it is too large to find out. filebridge cp can copy it.")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	w.calls--
	if isAnswer(err) {
		c.comes(news{w.at, false})
	}
	if err == nil || is.err != nil {
		c.works(w.outage)
		if c.epoch == w.epoch {
			c.keepContent(contentKey{w.at, version}, &is, keptFor)
		}
		if !w.isDone {
			w.content, w.version, w.now = is, version, now
			w.ends()
		}
	}
	if w.isDone && w.calls == 0 && c.wholes[w.at] == w {
		delete(c.wholes, w.at)
	}
	return err
}

// keepContent remembers a content for a while. The caller holds the lock.
func (c *Common) keepContent(key contentKey, is *content, keptFor time.Duration) {
	forget := func(key contentKey) {
		c.kept -= int64(len(c.contents[key].data))
		delete(c.contents, key)
	}
	if c.contents[key] != nil {
		forget(key)
	}
	c.contents[key] = is
	for c.kept += int64(len(is.data)); c.kept > mostWholes; {
		oldest := key
		for other, that := range c.contents {
			if that.came.Before(c.contents[oldest].came) {
				oldest = other
			}
		}
		forget(oldest)
	}
	time.AfterFunc(keptFor, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.contents[key] == is {
			forget(key)
		}
	})
}
