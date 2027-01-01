// Package walk goes through all folders below some places, to find something there or to add up how much there is. See docs/design/browser.md,
// section 3, "Search and size". All of it is in memory only, and ends with the engine.
//
// It imports neither rclone nor the queue. What it needs of them are Files and the gates.
package walk

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	mostWalks  = 16
	mostAtWork = 4 // at the same time; the others wait for their turn
	// mostHits is how many hits a walk keeps for its client. Then it waits until some are fetched.
	mostHits, pageSize = 10_000, 500
	// mostRequests is after how many requests to object stores somebody is asked, because the service can charge for them. A page of a list
	// has namesPerPage names at most.
	mostRequests, namesPerPage = 10_000, 1000
	mostProblems               = 100
	// mostTries is how often a folder is asked for at which the connection is lost. It can be the reason for that itself.
	mostTries = 3
	// patience is how long a walk waits for a server that is away, or for a person who has to do something about it.
	patience = 10 * time.Minute
	// knockPause has to pass until a walk whose client is still there asks for a folder although the gate is shut, as somebody does who looks
	// into it again and again. The gate then finds out whether its server is back. By itself it does that only every five minutes in the end.
	knockPause = 5 * time.Second
	// fewerFor is how long there are fewer calls to a server that has refused one because of the others. Then somebody finds out whether it
	// takes more again.
	fewerFor = time.Minute
	// refusedPause has to pass until a folder is asked for again that the server has refused although it works otherwise.
	refusedPause = 5 * time.Second
	// rootPatience is how long the root may take to answer. Something in it can be dead.
	rootPatience = 30 * time.Second
	// forgottenAfter is how long a walk lives without a client that asks for it.
	forgottenAfter = 5 * time.Minute
)

// Files is what a walk needs from the servers. Errors are wire.Errors, or LeftOut around one.
type Files interface {
	// List, Look and Folder are those of queue.Files.
	List(ctx context.Context, at wire.Location) (wire.Listing, error)
	Look(ctx context.Context, at wire.Location) (wire.Entry, error)
	Folder(ctx context.Context, at wire.Location) (string, error)
	// Room is that of volume.Files.
	Room(at wire.Location) volume.Room
	// IsStore reports whether something in a folder can be in an object store, where each list is a request that can cost money.
	IsStore(at wire.Location) bool
	// IsSame reports whether a folder is the one above it, because a link leads back, and whether anybody knows that. Most servers show a link as what it
	// leads to, and some of them do not say what is one.
	IsSame(ctx context.Context, above, below wire.Location) (isSame, isKnown bool, err error)
	// Follow remembers where a connection leads, and returns a function that reports whether it still leads to the same files.
	Follow(connection string) (isSame func() (bool, error), err error)
}

// LeftOut is the error of List for a folder that does not belong to any walk, such as /proc. Only a walk that begins there says so.
type LeftOut struct{ Err error }

func (e LeftOut) Error() string { return e.Err.Error() }
func (e LeftOut) Unwrap() error { return e.Err }

// Service has the walks of an engine.
type Service struct {
	files Files
	gates Gates

	mu       sync.Mutex
	walks    []*walk // the oldest first
	isClosed bool
	// lists is how many calls are on their way, by the connection over which they go. One goes on when nobody waits for it any more, and
	// counts until its end.
	lists  map[string]int
	fewer  map[string]limit // by the same connection
	calls  uint64           // how many there were
	asking sync.WaitGroup
}

// limit is how many calls a server has taken at the same time when it had no connection or no time for one more.
type limit struct {
	lists int
	since time.Time
}

// walk is one walk. The lock of the service guards it.
type walk struct {
	wire.Walk // what a client sees, without the hits; State only counts when the walk has ended
	show      func(*wire.Walk)
	find      *finder
	places    []*place
	running   int    // calls
	last      uint64 // the number of the last one
	unsent    int64  // those to object stores among them that no server has got yet
	hasEnded  bool
	hasTurn   bool // it is one of those that work
	mayCost   bool // somebody has said that it can send more requests
	hits      []wire.Hit
	fetched   int  // how many hits were before these
	isRead    bool // a client has got the last answer

	named named // where it begins; never changes
	// starts are the named places that are still to come. One that is in another one is read by itself only if the walk has not come by
	// there: it goes neither through links on this computer nor into a trash, and only this finds out that a name does not exist.
	starts []start

	ctx       context.Context // ends with the walk
	cancel    context.CancelFunc
	asked     time.Time // when a client has last asked for it
	forget    *time.Timer
	shutSince time.Time // since when only shut gates keep it from going on, or zero
	giveUp    *time.Timer
}

// place has the folders of one connection that are still to be read and go through the same gates. A connection that joins others has one for
// each of them.
type place struct {
	connection, room, way string // see volume.Room

	at      wire.Location        // the first of its folders, for the question about the gates
	isSame  func() (bool, error) // see Files.Follow
	lists   int                  // how many can be read at the same time over the connection room
	isStore bool
	queue   []*folder
	refused []*folder          // these come after the others, each at its time. The first one is the next one
	full    *wire.ErrorPayload // what the server has said if it had no room for a single call, or nil
	shut    *wire.ErrorPayload // why its gate is shut, or full, or nil
	wasShut time.Time          // when it was last seen like that, or the computer has slept
	knock   *folder            // the one that is asked for although it was, or nil
	knocked time.Time          // when the last one was
}

func (p *place) isLeft() bool { return len(p.queue)+len(p.refused) > 0 }

// next returns the folder that comes next, or nil if there is none, or none whose time has come.
func (p *place) next() *folder {
	switch {
	case len(p.queue) > 0:
		return p.queue[0]
	case len(p.refused) > 0 && !time.Now().Before(p.refused[0].until):
		return p.refused[0]
	}
	return nil
}

// take removes the folder that comes next and returns it. There has to be one.
func (p *place) take() *folder {
	from := &p.queue
	if len(p.queue) == 0 {
		from = &p.refused
	}
	f := (*from)[0]
	(*from)[0] = nil
	*from = (*from)[1:]
	return f
}

// start is a place at which a walk begins.
type start struct {
	*folder
	place *place
}

// named are the places at which a walk begins, by what keyOfPlace returns for them.
type named map[wire.Location][]wire.Location

// keyOfPlace returns the same for all paths that a server may take for the same one, see names.Key.
func keyOfPlace(at wire.Location) wire.Location {
	return wire.Location{Connection: at.Connection, Path: names.Key(at.Path, true)}
}

// Gates are those of the queue.
type Gates interface {
	volume.Gates
	// Renewed returns another number after each change of how somebody signs in on the way to a place. Then one call finds out whether that
	// is right.
	Renewed(at wire.Location) uint64
}

// New returns a service without any walk. That a gate has opened, a walk hears when its client asks for it, which is all the time.
func New(files Files, gates Gates) *Service {
	return &Service{files: files, gates: gates, lists: map[string]int{}, fewer: map[string]limit{}}
}

// Start begins a walk, and asks no server before it returns. If show is not nil, it can change each answer before the client gets it. It must
// not call the service.
func (s *Service) Start(n wire.NewWalk, show func(*wire.Walk)) (wire.Walk, error) {
	if err := check(n); err != nil {
		return wire.Walk{}, err
	}
	w := &walk{Walk: wire.Walk{ID: "w_" + strings.ToLower(rand.Text()[:12]), IsProven: true}, show: show, named: named{}, asked: time.Now()}
	if n.Find != nil {
		w.find = newFinder(*n.Find)
	}
	leads := map[string]func() (bool, error){} // by connection
	for _, at := range n.At {
		key := keyOfPlace(at)
		if slices.Contains(w.named[key], at) {
			continue
		}
		w.named[key] = append(w.named[key], at)
		isSame, isKnown := leads[at.Connection]
		if !isKnown {
			var err error
			if isSame, err = s.files.Follow(at.Connection); err != nil {
				return wire.Walk{}, err
			}
			leads[at.Connection] = isSame
		}
		w.starts = append(w.starts, start{&folder{at: at}, s.placeOf(w, at, isSame)})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.isClosed:
		return wire.Walk{}, wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")
	case len(s.walks) >= mostWalks && !s.makeRoom():
		return wire.Walk{}, wire.Errorf(wire.CodeInUse, "there are %d searches and countings already; stop one of them, or wait until one has ended", mostWalks)
	}
	w.ctx, w.cancel = context.WithCancel(context.Background())
	w.forget = time.AfterFunc(forgottenAfter, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if time.Since(w.asked) >= forgottenAfter {
			s.remove(w)
			s.pass()
		}
	})
	w.giveUp = time.AfterFunc(patience, func() { s.givesUp(w) })
	w.giveUp.Stop()
	s.walks = append(s.walks, w)
	s.pass()
	return w.view(), nil
}

// placeOf returns the place of a walk to which a folder belongs. isSame is for a new one.
func (s *Service) placeOf(w *walk, at wire.Location, isSame func() (bool, error)) *place {
	room := s.files.Room(at)
	i := slices.IndexFunc(w.places, func(p *place) bool {
		return p.connection == at.Connection && p.room == room.Connection && p.way == room.Way
	})
	if i < 0 {
		i = len(w.places)
		w.places = append(w.places, &place{connection: at.Connection, room: room.Connection, way: room.Way, at: at, isSame: isSame, lists: max(1, room.Lists), isStore: s.files.IsStore(at)})
	}
	return w.places[i]
}

func check(n wire.NewWalk) error {
	refuse := func(field, format string, args ...any) error {
		return wire.Errorf(wire.CodeBadRequest, format, args...).WithField(field)
	}
	switch f := n.Find; {
	case len(n.At) == 0:
		return refuse("at", "name at least one folder")
	case (f != nil) == n.Count:
		return refuse("find", "send either find or count")
	case f == nil:
		return nil
	case f.Kind != "" && f.Kind != wire.File && f.Kind != wire.Folder:
		return refuse("kind", "kind must be file or folder; leave it out for both")
	case f.Kind == wire.Folder && (f.Larger != nil || f.Smaller != nil):
		return refuse("kind", "only files have a size, so no folder would be found")
	}
	return nil
}

// goesOn takes the next places at which a walk begins, if everything before them is read. Those in another one that is still to come wait for
// it, or they would count twice. The caller holds the lock.
func (w *walk) goesOn() {
	if len(w.starts) == 0 || w.running > 0 || slices.ContainsFunc(w.places, (*place).isLeft) {
		return
	}
	isToCome := make(map[wire.Location]bool, len(w.starts))
	for _, one := range w.starts {
		isToCome[one.at] = true
	}
	w.starts = slices.DeleteFunc(w.starts, func(one start) bool {
		for at := one.at; at.Path != ""; {
			if at = above(at); isToCome[at] {
				return false
			}
		}
		one.place.queue = append(one.place.queue, one.folder)
		return true
	})
}

// above returns the folder in which something is.
func above(at wire.Location) wire.Location {
	at.Path = at.Path[:max(strings.LastIndexByte(at.Path, '/'), 0)]
	return at
}

// makeRoom forgets the oldest walk that has nothing left for its client. The caller holds the lock.
func (s *Service) makeRoom() bool {
	i := slices.IndexFunc(s.walks, func(w *walk) bool { return w.isRead })
	if i < 0 {
		return false
	}
	s.remove(s.walks[i])
	return true
}

// Get returns a walk with one page of what it has found. A cursor also gives back everything before it, so nobody can go back, but the same one
// can be used again after a lost answer.
func (s *Service) Get(id, cursor string) (wire.Walk, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.get(id)
	if err != nil {
		return wire.Walk{}, err
	}
	at := 0
	if cursor != "" {
		at, err = strconv.Atoi(cursor)
	}
	if err != nil || at < w.fetched || at > w.fetched+len(w.hits) {
		return wire.Walk{}, wire.Errorf(wire.CodeBadRequest, "unknown cursor").WithField("cursor")
	}
	clear(w.hits[:at-w.fetched]) // the rest of the list still has them in its memory
	w.hits, w.fetched = w.hits[at-w.fetched:], at
	w.asked = time.Now()
	w.forget.Reset(forgottenAfter)
	s.pass() // there can be room for more, and the user can have just opened a gate
	v := w.view()
	w.isRead = w.hasEnded && v.Next == nil
	return v, nil
}

// get returns a walk. The caller holds the lock.
func (s *Service) get(id string) (*walk, error) {
	i := slices.IndexFunc(s.walks, func(w *walk) bool { return w.ID == id })
	if i < 0 {
		return nil, wire.Errorf(wire.CodeNotFound, "this search or counting is over: it was stopped, nobody has asked for it for five minutes, or the engine was started again")
	}
	return s.walks[i], nil
}

// GoOn answers the question of a walk. Without one, it does nothing: the answer can have come twice.
func (s *Service) GoOn(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.get(id)
	if err != nil {
		return err
	}
	if w.asks() {
		w.mayCost = true
		s.pass()
	}
	return nil
}

// Stop ends a walk and forgets it. It is no error if there is none.
func (s *Service) Stop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, err := s.get(id); err == nil {
		s.remove(w)
		s.pass()
	}
}

// Forget ends all walks that go to one of some places, and forgets what they have found: nobody may read there any more.
func (s *Service) Forget(goes func(at wire.Location) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range slices.Clone(s.walks) {
		for _, all := range w.named {
			if slices.ContainsFunc(all, goes) {
				s.remove(w)
				break
			}
		}
	}
	s.pass()
}

// Close ends all walks. It does not wait for the servers.
func (s *Service) Close() {
	s.mu.Lock()
	s.isClosed = true
	for len(s.walks) > 0 {
		s.remove(s.walks[0])
	}
	s.mu.Unlock()
	s.asking.Wait()
}

// remove forgets a walk. The caller holds the lock.
func (s *Service) remove(w *walk) {
	w.ends(wire.WalkStopped, nil)
	w.forget.Stop()
	s.walks = slices.DeleteFunc(s.walks, func(other *walk) bool { return other == w })
}

// ends is for the end of a walk, whose hits stay for the client. The caller holds the lock.
func (w *walk) ends(state wire.WalkState, reason *wire.ErrorPayload) {
	if w.hasEnded {
		return
	}
	w.hasEnded, w.State, w.Reason = true, state, reason
	w.cancel()
	w.giveUp.Stop()
	w.starts = nil
	for _, p := range w.places {
		p.queue, p.refused = nil, nil
	}
}

// givesUp ends a walk that has waited for too long, with what it has.
func (s *Service) givesUp(w *walk) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pass()
	if w.hasEnded || w.shutSince.IsZero() || time.Since(w.shutSince) < patience {
		return
	}
	reason := w.reason()
	for _, p := range w.places {
		if p.knock != nil {
			w.misses(p.knock.at, *p.shut)
		}
		for _, f := range slices.Concat(p.queue, p.refused) {
			w.misses(f.at, *p.shut)
		}
	}
	for _, one := range w.starts {
		w.misses(one.at, *reason)
	}
	w.ends(wire.WalkStopped, reason)
	s.pass()
}

// pass begins as many calls as there can be. Whoever changes anything calls it, and holds the lock.
func (s *Service) pass() {
	var working []*walk
	for _, w := range s.walks {
		w.hasTurn = false
		if w.hasEnded {
			continue
		}
		w.goesOn()
		isLeft := w.running > 0
		for _, p := range w.places {
			if p.shut = nil; p.isLeft() || p.knock != nil {
				isLeft = true
				if p.shut = cmp.Or(s.gates.Shut(p.at), p.full); p.shut != nil {
					p.wasShut = time.Now()
				}
			}
			if next := p.next(); next != nil && p.shut != nil && p.knock == nil && !w.isFull() && !w.isExpensive(p) && time.Since(p.knocked) >= knockPause && s.hasRoom(p) {
				p.knock, p.knocked = next, time.Now()
				s.begin(w, p)
			}
		}
		if !isLeft {
			w.ends(wire.WalkDone, nil)
			continue
		}
		if w.hasTurn = len(working) < mostAtWork && (w.atWork() > 0 || slices.ContainsFunc(w.places, w.canRead)); w.hasTurn {
			working = append(working, w)
		}
		switch isShut := w.reason() != nil; {
		case !isShut:
			w.shutSince = time.Time{}
			w.giveUp.Stop()
		case w.shutSince.IsZero():
			w.shutSince = time.Now()
			w.giveUp.Reset(patience)
		}
	}
	// The one with the fewest calls comes first, and of two the one that has waited longer, or the oldest would keep a small server for itself.
	for {
		var next *walk
		var from *place
		for _, w := range working {
			i := slices.IndexFunc(w.places, func(p *place) bool { return w.canRead(p) && p.next() != nil && s.hasRoom(p) })
			if i >= 0 && (next == nil || cmp.Or(cmp.Compare(w.running, next.running), cmp.Compare(w.last, next.last)) < 0) {
				next, from = w, w.places[i]
			}
		}
		if next == nil {
			return
		}
		s.begin(next, from)
	}
}

// hasRoom reports whether there can be one more call over the connection of a place. The caller holds the lock.
func (s *Service) hasRoom(p *place) bool {
	most := p.lists
	if fewer := s.fewer[p.room]; time.Since(fewer.since) < fewerFor {
		most = min(most, fewer.lists)
	} else {
		delete(s.fewer, p.room)
	}
	return s.lists[p.room] < most
}

// atWork is how many calls a walk has on their way that do not only knock at a gate that is still shut.
func (w *walk) atWork() (n int) {
	n = w.running
	for _, p := range w.places {
		if p.knock != nil && p.shut != nil {
			n--
		}
	}
	return n
}

// canRead reports whether a walk could go on with the folders of a place if it had its turn, there was room, and their time had come.
func (w *walk) canRead(p *place) bool {
	return p.isLeft() && p.shut == nil && !w.isFull() && !w.isExpensive(p)
}

func (w *walk) isFull() bool { return len(w.hits) >= mostHits }

func (w *walk) isExpensive(p *place) bool {
	return p.isStore && p.isLeft() && w.Requests+w.unsent >= mostRequests && !w.mayCost
}

func (w *walk) asks() bool { return !w.hasEnded && slices.ContainsFunc(w.places, w.isExpensive) }

// reason returns why a walk waits for a server, or nil if something else is left to do.
func (w *walk) reason() (reason *wire.ErrorPayload) {
	if w.atWork() > 0 || w.isFull() || w.asks() {
		return nil
	}
	for _, p := range w.places {
		if p.isLeft() || p.knock != nil {
			if p.shut == nil {
				return nil
			}
			reason = cmp.Or(reason, p.shut)
		}
	}
	return reason
}

// view returns a walk as a client sees it. The caller holds the lock.
func (w *walk) view() wire.Walk {
	v := w.Walk
	v.Problems = slices.Clone(w.Problems)
	v.Hits = slices.Clone(w.hits[:min(len(w.hits), pageSize)])
	v.Next = w.next(len(v.Hits))
	switch reason := w.reason(); {
	case w.hasEnded:
	case w.asks():
		v.State = wire.WalkAsks
	case reason != nil:
		v.State, v.Reason = wire.WalkWaiting, reason
	case w.hasTurn || w.isFull():
		v.State = wire.WalkWorking
	default:
		v.State = wire.WalkWaiting
		v.Reason = &wire.ErrorPayload{Code: wire.CodeInUse, Message: "This waits until another search or counting has ended. " + strconv.Itoa(mostAtWork) + " of them work at the same time."}
	}
	if w.show != nil {
		w.show(&v)
	}
	return v
}

// next returns the cursor behind the next hits, or nil if nothing comes after them.
func (w *walk) next(hits int) *string {
	if w.find == nil || w.hasEnded && hits == len(w.hits) {
		return nil
	}
	return new(strconv.Itoa(w.fetched + hits))
}

// call is one folder that is asked for.
type call struct {
	walk   *walk
	place  *place
	folder *folder
	began  time.Time
	others int // calls over the same connection then

	wasSent    bool // the server was asked
	isBlind    bool // the gate was shut then, because it lets one call through if its own question gets no answer
	isBusy     bool // it is asked right now
	isReturned bool // the gate does not wait for it any more
	isOver     bool
	isFull     bool // the server has refused a question about its root too, so it is not about the folder
	isMoved    bool // the connection leads to other files than at the beginning of the walk
	found      *found
	err        error
}

// errNobody ends a call that nobody needs any more. With this code, the gate learns nothing about the server.
var errNobody = wire.Errorf(wire.CodeEngineStopping, "nobody waits for this folder any more")

// errMoved ends a walk, because what comes does not belong to what it has.
var errMoved = wire.Errorf(wire.CodeChanged, "This connection was changed meanwhile and can lead to other files. Begin again.")

// Awake says that the computer has slept. The connections of all calls that are on their way are dead then, so it says nothing about a folder
// if it has no answer.
func (s *Service) Awake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.walks {
		for _, p := range w.places {
			p.wasShut = time.Now()
		}
	}
}

// begin asks for the next folder of a place. The caller holds the lock.
func (s *Service) begin(w *walk, p *place) {
	c := &call{walk: w, place: p, folder: p.take(), began: time.Now(), others: s.lists[p.room]}
	s.calls++
	w.last = s.calls
	w.running++
	s.lists[p.room]++
	if p.isStore {
		w.unsent++
	}
	s.asking.Go(func() {
		err := s.gates.Ask(w.ctx, c.folder.at, func(ctx context.Context) error { return s.read(ctx, c) })
		s.mu.Lock()
		defer s.mu.Unlock()
		if c.isReturned = true; c.isBusy { // the server is slow, and has more time than the gate waits
			if s.gates.Shut(c.folder.at) != nil { // it can be open again before anybody else looks
				p.wasShut = time.Now()
			}
			return
		}
		if !c.wasSent {
			c.err = err
		}
		s.ends(c)
	})
}

// read is the call to the server. The gate can make it a second time, and need not wait for its end.
func (s *Service) read(ctx context.Context, c *call) error {
	s.mu.Lock()
	if c.isOver || c.walk.hasEnded {
		s.mu.Unlock()
		return errNobody
	}
	if c.place.isStore {
		if c.walk.Requests++; !c.wasSent {
			c.walk.unsent--
		}
	}
	c.wasSent, c.isBusy, c.isBlind = true, true, s.gates.Shut(c.folder.at) != nil
	isFull := c.place.full != nil
	s.mu.Unlock()
	renewed := s.gates.Renewed(c.folder.at)
	var found *found
	var err error
	if isFull {
		err = s.asksRoot(ctx, c)
	}
	if err == nil {
		if found, err = c.walk.find.read(ctx, s.files, c.folder, c.place.isStore, c.walk.named); errors.As(err, new(wire.AboutServer)) {
			if s.gates.Renewed(c.folder.at) != renewed {
				err = errNobody // the root would get the new password past the gate, and so would that of each other call
			} else if noRoot := s.asksRoot(ctx, c); noRoot != nil {
				err = noRoot
			}
		}
	}
	isSame, unknown := c.place.isSame() // only now, because it can change during the call
	if err == nil {
		err = unknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c.isBusy, c.found, c.err, c.isMoved = false, found, err, unknown == nil && !isSame
	if c.isReturned {
		s.ends(c)
	}
	return err
}

// asksRoot finds out whether a server that has refused a folder has no room for anything. Without that, nobody would know whether it is
// about a single folder, such as one that shows another server which is away. Without an error, the server works.
func (s *Service) asksRoot(ctx context.Context, c *call) error {
	root, room := c.folder.at, s.files.Room(c.folder.at).Connection
	for at := root; at.Path != ""; { // the root of a connection that joins others asks none of them
		if at = above(at); s.files.Room(at).Connection != room {
			break
		}
		root = at
	}
	if room != root.Connection { // whose root is only a folder at the server, and that can be the one that has refused
		root = wire.Location{Connection: room}
	}
	ctx, cancel := context.WithTimeout(ctx, rootPatience)
	defer cancel()
	_, err := s.files.Folder(ctx, root)
	isRefused := errors.As(err, new(wire.AboutServer))
	if err == nil {
		s.gates.Heard(root, nil) // or the gate would shut because of the folder, and hold up the others too
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isRefused {
		c.isFull = true // and stays so if the gate makes the call again
	} else {
		c.place.full = nil
	}
	if isRefused || wire.CodeOf(err) == wire.CodeRemoteAuthFailed { // which nobody sends twice
		return err
	}
	return nil
}

// ends takes what a call has brought. The caller holds the lock.
func (s *Service) ends(c *call) {
	w, p := c.walk, c.place
	c.isOver = true
	w.running--
	if s.lists[p.room]--; s.lists[p.room] == 0 {
		delete(s.lists, p.room)
	}
	if p.knock == c.folder {
		p.knock = nil
	}
	defer s.pass()
	if !c.wasSent && p.isStore {
		w.unsent--
	}
	isRefused := c.wasSent && errors.As(c.err, new(wire.AboutServer))
	if c.wasSent && !isRefused {
		p.full = nil
	}
	switch {
	case w.hasEnded:
	case c.isMoved:
		w.ends(wire.WalkStopped, new(payload(errMoved)))
	case isRefused:
		s.refuses(c)
	case !c.wasSent, c.err != nil && s.triesAgain(c):
		p.queue = slices.Insert(p.queue, 0, c.folder)
	case c.err == nil:
		w.takes(p, c.found)
		for _, f := range c.found.folders {
			in := p
			if p.way == "" { // the parts of a combine can be at several servers. All else is where its folder is, and there can be very many.
				in = s.placeOf(w, f.at, p.isSame)
			}
			in.queue = append(in.queue, f)
		}
	case errors.As(c.err, new(LeftOut)) && c.folder.above != nil:
	default:
		w.misses(c.folder.at, payload(c.err))
	}
}

// refuses decides what becomes of a folder for which the server had no connection or no time. If it has none for its root either, that says
// nothing about the folder, and does not count as a try. The caller holds the lock.
func (s *Service) refuses(c *call) {
	w, p, f := c.walk, c.place, c.folder
	p.full = nil
	switch others := max(c.others, s.lists[p.room]); {
	case !c.isFull:
		f.tries++
	case others > 0:
		s.fewer[p.room] = limit{others, time.Now()}
	default: // something else can have all the connections, such as a copy
		p.full = new(payload(c.err))
	}
	switch {
	case f.tries >= mostTries:
		w.misses(f.at, payload(c.err))
	case c.isFull:
		p.queue = slices.Insert(p.queue, 0, f)
	default: // it must not hold up the others
		f.until = time.Now().Add(refusedPause)
		p.refused = append(p.refused, f)
	}
}

// triesAgain reports whether a folder is asked for once more after an error, because that was about its server and not about the folder.
func (s *Service) triesAgain(c *call) bool {
	f, code, isShut := c.folder, wire.CodeOf(c.err), s.gates.Shut(c.folder.at) != nil
	if isShut && c.isBlind && code.Retryable() {
		return true // nobody has thought that it would work
	}
	switch code {
	case wire.CodeRemoteUnreachable, wire.CodeEngineStopping:
		f.tries++
		return f.tries < mostTries
	case wire.CodeRemoteTimeout: // it has had enough time, unless nothing of its server answers
		// A connection that an outage has killed can stay silent for longer than the outage. A folder that is dead itself can look like
		// that, so it gets only one more chance.
		f.tries++
		return isShut && f.tries < mostTries || f.tries == 1 && c.place.wasShut.After(c.began)
	case wire.CodeTrustRequired, wire.CodeCodeRequired, wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeStoreUninitialised,
		wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreDamaged, wire.CodeStoreSaveFailed: // the user has to do something
		return isShut
	}
	return false
}

// takes adds what was found in a folder. The caller holds the lock.
func (w *walk) takes(p *place, is *found) {
	if p.isStore {
		w.Requests += int64(is.names / namesPerPage)
	}
	w.Folders += is.counts.Folders
	w.Files += is.counts.Files
	w.Bytes += is.counts.Bytes
	w.Unsized += is.counts.Unsized
	w.Unknown += is.counts.Unknown
	w.IsProven = w.IsProven && !is.isUnproven
	if is.lost != nil {
		w.misses(is.folder.at, *is.lost)
	}
	w.hits = append(w.hits, is.hits...)
	if len(is.starts) > 0 {
		w.starts = slices.DeleteFunc(w.starts, func(one start) bool { return is.starts[one.at] })
	}
}

// misses notes that a folder was not read, or not wholly. The caller holds the lock.
func (w *walk) misses(at wire.Location, reason wire.ErrorPayload) {
	if w.Unread++; len(w.Problems) < mostProblems {
		w.Problems = append(w.Problems, wire.Problem{Location: at, Error: reason})
	}
}

// payload is an error as clients see it.
func payload(err error) wire.ErrorPayload {
	p := wire.ErrorPayload{Code: wire.CodeOf(err), Message: "an unexpected error"}
	p.Retryable = p.Code.Retryable()
	if e, ok := errors.AsType[*wire.Error](err); ok {
		p.Message, p.Details = e.Message, e.Details
	}
	return p
}
