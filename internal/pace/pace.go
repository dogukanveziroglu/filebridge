// Package pace holds the limits for the speed of what goes over a network. It knows neither rclone nor the queue: whoever reads or sends
// content asks a Flow for each piece, and gets it when the line has room for it. See docs/design/engine.md, "A limit for the speed".
//
// The limiter of rclone (fs/accounting) is not used. Everybody waits in one line there, so a small file comes after all that four copies
// have asked for before; nobody can leave that line before it is their turn, so a pause has to wait too; it lets four megabytes through at
// once, which are half a minute with a slow limit; and its limit for one file counts each file for itself, and not a whole transfer.
package pace

import (
	"context"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Way is a direction, as this computer sees it.
type Way int

// The ways. A copy from one server to another goes both of them.
const (
	Up Way = iota
	Down
)

const (
	// leastPiece and mostPiece are how much passes at once. A piece is what comes in a thirtieth of a second, so that ten connections with
	// one limit all hear something several times in a second. With less than leastPiece, more would go for the packets than for what is in them.
	leastPiece, mostPiece = 1 << 10, 32 << 10
	// burst is how long a line saves up what nobody has used. A small file is through at once then, and a computer that was busy for a
	// moment catches up. What a stop of several seconds has left unused is gone: nobody wants all of that at once afterwards.
	burst = 250 * time.Millisecond
	// leastWait keeps a fast limit from a timer for each piece.
	leastWait = 2 * time.Millisecond
	// awaited is how many times as much somebody gets who waits for it as all copies together, as long as both want something.
	awaited = 4
)

// Pacer has one limit for each way. One of them is for everything, and a transfer can have another one for itself.
type Pacer struct{ lines [2]line }

// New returns a Pacer without limits.
func New() *Pacer {
	p := &Pacer{}
	for i := range p.lines {
		p.lines[i].init()
	}
	return p
}

// Set changes the limits, in bytes per second. 0 is none. Whoever waits at this moment goes on with the new one.
func (p *Pacer) Set(up, down int64) {
	p.lines[Up].set(up)
	p.lines[Down].set(down)
}

// Rate returns the limit for one way, or 0.
func (p *Pacer) Rate(way Way) int64 { return p.lines[way].rate.Load() }

// Passed returns how many bytes have gone one way as long as there was a limit for it.
func (p *Pacer) Passed(way Way) int64 {
	l := &p.lines[way]
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.passed
}

// Who says for whom something is read or sent.
type Who struct {
	// Own has the limits of a transfer, which hold together with those for everything, or is nil.
	Own *Pacer
	// IsAwaited says that somebody waits for it: a program in a volume, or a person at a page. They go before the copies.
	IsAwaited bool
}

type (
	whoKey  struct{}
	flowKey struct{}
)

// With returns a context for calls that read or send for who.
func With(ctx context.Context, who Who) context.Context { return context.WithValue(ctx, whoKey{}, who) }

// WhoIn returns what With has put into a context.
func WhoIn(ctx context.Context) (who Who, isKnown bool) {
	who, isKnown = ctx.Value(whoKey{}).(Who)
	return who, isKnown
}

// Flow returns a flow for the content of one call. All its connections share what one flow gets.
func (p *Pacer) Flow(who Who) *Flow {
	f := &Flow{pacers: []*Pacer{p}, class: copies}
	if who.Own != nil {
		f.pacers = []*Pacer{who.Own, p} // or a transfer would take room on the line for everything, and then wait at its own
	}
	if who.IsAwaited {
		f.class = waited
	}
	return f
}

// WithFlow puts the flow of a call into its context.
func WithFlow(ctx context.Context, f *Flow) context.Context {
	return context.WithValue(ctx, flowKey{}, f)
}

// In returns the flow of a call. It is nil if there is none, and a nil flow has no limits.
func In(ctx context.Context) *Flow {
	f, _ := ctx.Value(flowKey{}).(*Flow)
	return f
}

// Flow is one stream of content among others. Flows of one class have equal shares, however many connections and files they have.
type Flow struct {
	pacers []*Pacer
	class  int
	// ends is for each pacer and way what the flow has had by now, on the scale of its class. The lock of the line guards it.
	ends [2][2]float64
	// hurriesFrom is when it stops to wait, or nil. See Hurry.
	hurriesFrom atomic.Pointer[time.Time]
	waited      atomic.Int64
}

// Piece returns how much a flow should read or send at once, so that others come in between. It is a very large number without a limit.
func (f *Flow) Piece(way Way) int { return f.least(way, pieceOf) }

// Request is Piece for whoever sends one request after the other and waits for each answer. While that is on its way, the line saves up as much as
// this. With a Piece in each, a server far away would never bring what a high limit allows. Take still lets others come in between.
func (f *Flow) Request(way Way) int {
	return f.least(way, func(rate int64) int { return int(saved(rate)) })
}

func (f *Flow) least(way Way, of func(rate int64) int) int {
	most := math.MaxInt
	if f != nil {
		for _, p := range f.pacers {
			if rate := p.Rate(way); rate > 0 {
				most = min(most, of(rate))
			}
		}
	}
	return most
}

func pieceOf(rate int64) int { return int(min(max(rate/32, leastPiece), mostPiece)) }

// Likely returns how many bytes a second a flow can hope for, with those that want something at this moment.
func (f *Flow) Likely(way Way) int64 {
	likely := int64(math.MaxInt64)
	if f != nil {
		for _, p := range f.pacers {
			if p.Rate(way) > 0 {
				likely = min(likely, p.lines[way].likely(f.class))
			}
		}
	}
	return likely
}

// Hurry says that a call is an error if it has to wait for longer than limit in all, until the returned function is called. What it reads
// after that still counts, and others get less for it. So a limit can make an open slower, but it is never the reason why one fails.
func (f *Flow) Hurry(limit time.Duration) (calm func()) {
	if f == nil {
		return func() {}
	}
	f.hurriesFrom.Store(new(time.Now().Add(limit)))
	return func() { f.hurriesFrom.Store(nil) }
}

// Waited returns how long the flow has waited for its turns since it began. Nobody may take that time for the silence of a server.
func (f *Flow) Waited() time.Duration {
	if f == nil {
		return 0
	}
	return time.Duration(f.waited.Load())
}

// Take returns when n bytes may go, or with the reason of ctx as soon as that ends. pauses, which can be nil, is called before the flow waits,
// and what it returns afterwards.
func (f *Flow) Take(ctx context.Context, way Way, n int, pauses func() (done func())) error {
	if f == nil {
		return nil
	}
	for level, p := range f.pacers {
		l := &p.lines[way]
		for left := n; left > 0 && l.rate.Load() > 0; {
			part := min(left, pieceOf(l.rate.Load()))
			if err := l.take(ctx, f, &f.ends[level][way], part, pauses); err != nil {
				return err
			}
			left -= part
		}
	}
	return nil
}

// GiveBack returns what Take has got for bytes that were not there in the end.
func (f *Flow) GiveBack(way Way, n int) {
	if f == nil {
		return
	}
	for level, p := range f.pacers {
		l := &p.lines[way]
		if l.rate.Load() == 0 {
			continue
		}
		l.mu.Lock()
		l.room += float64(n)
		l.passed -= int64(n)
		f.ends[level][way] -= float64(n)
		l.serve()
		l.mu.Unlock()
	}
}

// The classes. Between them, what somebody waits for goes first, but the copies go on: a film of three hours must not stop them.
const (
	waited = iota
	copies
	classes
)

// line is a limit for one way, and those who wait for it. Each piece has a place on a scale of bytes: where its flow has got to, or where
// everybody is by now if the flow comes only now. The one with the lowest place is next (start-time fair queueing). So whoever comes new is
// next, whoever has had much waits, and a flow that was away has no claim to what it did not use. It is the same between the classes. Each newcomer
// moves everybody on a little, so that no number of them can hold up those that are there.
type line struct {
	rate atomic.Int64 // bytes per second, or 0

	mu    sync.Mutex
	room  float64 // bytes that may go now; less than 0 after a piece that was larger
	since time.Time
	all   [classes]class
	place float64 // where the classes are
	turns uint64
	timer *time.Timer
	// passed is what Passed returns.
	passed int64
}

type class struct {
	place, end float64 // where its flows are, and what the class has had on the scale of the line
	waiting    []*ticket
}

type ticket struct {
	flow  *Flow
	end   *float64
	n     int
	turn  uint64 // the order in which they came
	ready chan struct{}
	isOut bool
}

func (l *line) init() {
	l.timer = time.AfterFunc(time.Hour, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.serve()
	})
	l.timer.Stop()
}

func (l *line) set(rate int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if old := l.rate.Load(); old == rate {
		return
	} else if old == 0 {
		l.room, l.since = 0, now // what went without a limit is over
	}
	l.fill(now)
	l.rate.Store(rate)
	// What was borrowed or saved with the old limit can be minutes with the new one.
	l.room = min(max(l.room, -float64(pieceOf(rate))), saved(rate))
	l.serve()
}

func saved(rate int64) float64 {
	return max(float64(rate)*burst.Seconds(), float64(pieceOf(rate)))
}

// fill adds what has come since the last time. The caller holds the lock.
func (l *line) fill(now time.Time) {
	rate := l.rate.Load()
	if passed := now.Sub(l.since); passed > 0 {
		l.room = min(l.room+float64(rate)*passed.Seconds(), saved(rate))
	}
	l.since = now
}

// serve lets pass whoever can, and looks again when there is room for the next one. The caller holds the lock.
func (l *line) serve() {
	l.fill(time.Now())
	for {
		t := l.next()
		if t == nil {
			l.timer.Stop()
			return
		}
		rate := l.rate.Load()
		if rate > 0 && l.room <= 0 {
			l.timer.Reset(max(time.Duration((1-l.room)/float64(rate)*float64(time.Second)), leastWait))
			return
		}
		l.leaves(t)
		l.counts(t.flow.class, t.end, t.n)
		close(t.ready)
	}
}

// next returns whose turn it is, or nil. The caller holds the lock.
func (l *line) next() (best *ticket) {
	first := math.Inf(1)
	for i := range l.all {
		c := &l.all[i]
		if place := max(l.place, c.end); len(c.waiting) > 0 && place < first {
			first = place
			best = slices.MinFunc(c.waiting, func(a, b *ticket) int {
				if a, b := max(c.place, *a.end), max(c.place, *b.end); a != b {
					if a < b {
						return -1
					}
					return 1
				}
				return int(int64(a.turn - b.turn))
			})
		}
	}
	return best
}

func (l *line) leaves(t *ticket) {
	t.isOut = true
	c := &l.all[t.flow.class]
	c.waiting = slices.DeleteFunc(c.waiting, func(other *ticket) bool { return other == t })
}

// counts notes that n bytes go. The caller holds the lock.
func (l *line) counts(of int, end *float64, n int) {
	c, share := &l.all[of], 1.0
	if of == waited {
		share = awaited
	}
	l.place = max(l.place, c.end)
	c.end = l.place + float64(n)/share
	isNew := *end == 0 || *end < c.place
	c.place = max(c.place, *end)
	*end = c.place + float64(n)
	if isNew {
		// Everybody moves on by the part that each of them has of this piece. Otherwise a copy of a thousand small files, each of which is new, would
		// keep a large one waiting until its end.
		flows := map[*float64]bool{end: true}
		for _, t := range c.waiting {
			flows[t.end] = true
		}
		c.place += float64(n) / float64(len(flows))
	}
	l.room -= float64(n)
	l.passed += int64(n)
}

func (l *line) take(ctx context.Context, f *Flow, end *float64, n int, pauses func() (done func())) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	hurries := f.hurriesFrom.Load()
	l.mu.Lock()
	l.fill(time.Now())
	isAlone := l.next() == nil
	if l.rate.Load() == 0 || isAlone && l.room > 0 || hurries != nil && !time.Now().Before(*hurries) {
		l.passes(f, end, n)
		l.mu.Unlock()
		return nil
	}
	l.turns++
	t := &ticket{flow: f, end: end, n: n, turn: l.turns, ready: make(chan struct{})}
	c := &l.all[f.class]
	c.waiting = append(c.waiting, t)
	l.serve()
	l.mu.Unlock()
	select {
	case <-t.ready:
		return nil
	default:
	}
	if pauses != nil {
		defer pauses()()
	}
	begun := time.Now()
	defer func() { f.waited.Add(int64(time.Since(begun))) }()
	var late <-chan time.Time
	if hurries != nil {
		timer := time.NewTimer(time.Until(*hurries))
		defer timer.Stop()
		late = timer.C
	}
	var err error
	select {
	case <-t.ready:
		return nil
	case <-late:
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.isOut {
		return err // it may go at the same moment
	}
	l.leaves(t)
	if err == nil {
		l.passes(f, end, n)
	}
	l.serve()
	return err
}

// passes counts bytes that do not wait. What the line lends for them is what it brings in a second, or everybody else could wait for minutes
// afterwards. The caller holds the lock.
func (l *line) passes(f *Flow, end *float64, n int) {
	rate := l.rate.Load()
	if rate == 0 {
		return
	}
	lent := min(l.room, -float64(rate))
	l.counts(f.class, end, n)
	l.room = max(l.room, lent)
}

func (l *line) likely(of int) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	rate := l.rate.Load()
	flows := map[*Flow]bool{}
	for _, t := range l.all[of].waiting {
		flows[t.flow] = true
	}
	share := int64(len(flows) + 1)
	switch {
	case of == waited && len(l.all[copies].waiting) > 0:
		return rate * awaited / (awaited + 1) / share
	case of == copies && len(l.all[waited].waiting) > 0:
		return rate / (awaited + 1) / share
	}
	return rate / share
}
