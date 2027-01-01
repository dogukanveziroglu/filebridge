package queue

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is what the volumes need of the gates, see volume.Gates and docs/design/volumes.md, section 4. A call for a program goes
// through the same gates as a step. But a program does not wait for a server to come back, so nobody would try a gate for it that is shut:
// a try is a question about the root of the connection, which costs less than a list and does not depend on what a program wants.

const (
	// answerLimit is how long a program waits for a server. rcl.limits.call is the same.
	answerLimit = 30 * time.Second
	// tryPause has to pass between the beginnings of two tries for programs. Nobody wants to look at an error for as long as the pauses
	// of the queue can be.
	tryPause = 5 * time.Second
	// tryLimit is how old a try can be before a program that waits for it gets the reason of the gate, and a step makes a try of its own.
	tryLimit = time.Second
	// justNow is how old the news that a server has refused the sign-in can be to count for whoever asks it past the gate.
	justNow = 2 * time.Second
	// lostPause comes before the second try after a connection was lost. The core of the volumes has the same.
	lostPause = 100 * time.Millisecond
)

var errNoAnswer = wire.Errorf(wire.CodeRemoteTimeout, "the server did not answer in time")

// bell wakes everybody who waits for the next change. The lock of the service guards it.
type bell struct{ next chan struct{} }

func newBell() bell { return bell{make(chan struct{})} }

func (b *bell) ring() {
	close(b.next)
	b.next = make(chan struct{})
}

// visit is a call for a volume that is on its way.
type visit struct {
	*run
	since    time.Time // when it began
	rechecks uint64    // the value at that time, see shut
	isTry    bool
	isOver   bool // its error has counted already, or that it had no answer in time
}

// visitTo returns a step for a call about a place.
func (s *Service) visitTo(at wire.Location) *run {
	r := &run{kind: visiting, named: []string{at.Connection}}
	r.leadTo(s.needsOf(at))
	return r
}

// Ask implements volume.Gates.
func (s *Service) Ask(ctx context.Context, at wire.Location, call func(ctx context.Context) error) error {
	end := time.Now().Add(answerLimit)
	limit := time.NewTimer(answerLimit)
	defer limit.Stop()
	v := &visit{run: s.visitTo(at)}
	done := make(chan error, 1)
	for isSent, isAllowed := false, false; ; {
		s.mu.Lock()
		if s.ctx.Err() != nil {
			s.mu.Unlock()
			return errClosed
		}
		reason, wait, isTry := s.hinders(v.run)
		isAllowed = reason == nil && wait <= 0
		if !isSent && (isAllowed || isTry) {
			isSent = true
			v.since, v.rechecks = time.Now(), s.rechecks
			isLate := time.AfterFunc(time.Until(end), func() { s.learn(v, errNoAnswer) })
			s.working.Go(func() {
				err := s.twice(v.servers[0], func() error { return call(s.ctx) })
				isLate.Stop()
				s.learn(v, err) // also if nobody waits for it any more
				done <- err
			})
		}
		turned := s.turned.next
		s.mu.Unlock()
		if !isAllowed && wait <= 0 {
			return reason.AsError()
		}
		if isAllowed { // from here on, only its own answer counts, also if somebody else shuts the gate
			turned, wait = nil, 2*answerLimit
		}
		timer := time.NewTimer(wait)
		select {
		case err := <-done:
			timer.Stop()
			return err
		case <-limit.C:
			if isSent {
				s.learn(v, errNoAnswer) // before the program hears it, or the next one would still find the gate open
			}
			timer.Stop()
			return errNoAnswer
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-turned:
		case <-timer.C:
		}
		timer.Stop()
	}
}

var errClosed = wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")

// inBackground does something in the background, for which Close waits. It reports whether it has begun.
func (s *Service) inBackground(do func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return false
	}
	s.working.Go(do)
	return true
}

// twice makes a call once more if its connection was lost. Servers close those that nobody has used for a while, and often only the next
// request finds out. All connections of a backend can be lost at the same moment, and it needs a little time to notice that. If the user has
// changed how the connection to the server signs in since the first call, there is no second one: many calls can be lost together, and each
// would send the new password.
func (s *Service) twice(server string, call func() error) error {
	at := wire.Location{Connection: server}
	before := s.Renewed(at)
	err := call()
	if err == nil || wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		return err
	}
	timer := time.NewTimer(lostPause)
	defer timer.Stop()
	select {
	case <-timer.C:
		if s.Renewed(at) == before {
			return call()
		}
	case <-s.ctx.Done():
	}
	return err
}

// Busy returns how many steps of transfers are on their way at a server, for somebody who lets them go first.
func (s *Service) Busy(server string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for r := range s.runs {
		if slices.Contains(r.servers, server) {
			n++
		}
	}
	return n
}

// Renewed returns another number after each change of how somebody signs in on the way to a place.
func (s *Service) Renewed(at wire.Location) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastChange(s.needsOf(at).connections)
}

// lastChange is Renewed for some connections. The caller holds the lock.
func (s *Service) lastChange(connections []string) (last uint64) {
	for _, c := range connections {
		last = max(last, s.renewed[c])
	}
	return last
}

// shutFor returns the gate that is shut for some connections, with its reason, or nil. That of the store comes first, because without the
// store nobody can ask a server, and then those of the servers: without its server, nobody can say anything about an encrypted folder. The
// caller holds the lock.
func (s *Service) shutFor(connections []string) *gate {
	for _, name := range slices.Backward(withStore(connections)) {
		if g := s.gates[name]; g != nil && g.reason != nil {
			return g
		}
	}
	return nil
}

// hinders says why a call for a program cannot begin, and how long it is worth to wait for a change; without a reason, somebody else
// goes first. It begins a try if it is time for one. isTry says that the call itself is the next one, because the last one hangs: the
// server can be back all the same, or a list of the root hangs because of one dead folder in it. The caller holds the lock.
func (s *Service) hinders(r *run) (reason *wire.ErrorPayload, wait time.Duration, isTry bool) {
	now := time.Now()
	g := s.shutFor(r.connections)
	server := r.servers[0]
	if g == nil {
		switch g = s.gates[server]; {
		case g == nil && s.answered[server]:
			return nil, 0, false
		case g == nil || g.prober == nil && (g.rest == 0 || now.Sub(g.tried) >= tryPause):
			s.try(server, true)
			g = s.gates[server]
		case g.prober == nil: // the last try has found out nothing, see rest
			return nil, tryPause - now.Sub(g.tried), false
		}
		return nil, quietLimit - now.Sub(g.prober.moved), false // as in closed
	}
	reason = g.reasonFor(r.named)
	if blocks(reason.Code) && (g.next.IsZero() || now.Before(g.next)) {
		return reason, 0, false
	}
	switch age := now.Sub(g.tried); {
	case g.prober == nil && s.signsIn(server, now) > 0:
		return reason, tryLimit - now.Sub(s.gates[server].tried), false
	case g.prober == nil && (age >= tryPause || g.pause == 0 && g.rest == 0 && !now.Before(g.next)): // or the user has just done something about it
		if g.name == connectionStore {
			s.try(server, true)
		} else {
			s.try(g.name, true)
		}
	case g.prober == nil:
		return reason, 0, false
	case age >= quietLimit && waits(reason.Code): // and not after a wrong password
		g.tried, isTry = now, true
	}
	return reason, tryLimit - now.Sub(g.tried), isTry
}

// try finds out whether a connection works, by a question about its root. isAsked says that a program has caused it, see shuts. The
// caller holds the lock.
func (s *Service) try(connection string, isAsked bool) {
	root := wire.Location{Connection: connection}
	r := s.visitTo(root)
	r.isAsked, r.moved = isAsked, time.Now()
	isAboutPassword := false
	if g := s.gates[connection]; g != nil && g.reason != nil {
		isAboutPassword = g.reason.Code == wire.CodeWrongPassword
	}
	s.probes(r, r.moved)
	if s.ctx.Err() != nil {
		return
	}
	v := &visit{run: r, since: r.moved, rechecks: s.rechecks, isTry: true}
	s.working.Go(func() {
		ctx, cancel := context.WithTimeout(s.ctx, answerLimit)
		defer cancel()
		s.learn(v, s.twice(r.servers[0], func() error {
			_, err := s.files.Folder(ctx, root)
			if err == nil && isAboutPassword { // only the names in the folder say something about it
				s.letIn(v, connection)
				_, err = s.files.List(ctx, root)
			}
			return err
		}))
	})
}

// letIn says that the server has let somebody in who still looks whether the password of an encrypted folder there is right. That can take long,
// and nobody has to wait at the server for it.
func (s *Service) letIn(v *visit, folder string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if server := v.servers[0]; server != folder { // the gate of a union is about the password itself
		s.worksSince(v.rechecks, server)
	}
}

// learn draws the conclusions from the end of a call for a program, or from an answer that has not come in time.
func (s *Service) learn(v *visit, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v.isTry {
		defer s.endsTry(v)
	}
	connection, code := v.servers[0], wire.CodeOf(err)
	if known := (*ConnectionError)(nil); errors.As(err, &known) {
		connection = known.Connection
	}
	switch {
	case s.ctx.Err() != nil:
		return
	case !isOutage(err):
		if !v.isTry {
			s.visited[v.servers[0]] = time.Now()
		}
		s.worksSince(v.rechecks, withStore(v.connections)...)
		return
	case v.isOver || code == wire.CodeEngineStopping:
		return
	}
	v.isOver = true
	g := s.gates[connection]
	switch {
	case noStore(code):
		s.shuts(v.run, connectionStore, err, v.rechecks)
	case blocks(code):
		s.shuts(v.run, connection, err, v.rechecks)
	case v.isTry && code == wire.CodeRemoteUnreachable && g != nil && g.oldProgress.After(v.since) && errors.As(err, new(wire.AboutServer)):
		// An old transfer can still occupy the server. Retry at the usual interval without accepting that transfer as
		// proof of the new sign-in or ignoring a timeout at the new connection.
	case s.heard[connection].After(v.since):
		// The server works, so it is this file or folder that is silent. Or the line is full, and then it would be wrong to stop a
		// large upload because a list waits behind it.
	case s.shuts(v.run, connection, err, v.rechecks) && !v.isTry:
		s.try(connection, true) // one dead mount at a healthy server stops the transfers only until this has its answer
	}
}

// endsTry is for a try that is over. If it has found out nothing about a gate, the next one for a volume comes after a pause. An upload can
// have the last connection of the server, for example, and then nobody learns whether the password of an encrypted folder there is right. The
// caller holds the lock.
func (s *Service) endsTry(v *visit) {
	for name, g := range s.gates {
		isNews := max(s.rechecked[name], s.renewed[name]) > v.rechecks // the user has done something since
		if g.prober == v.run && !isNews && (g.rest == 0 || !v.isAsked) {
			g.rest = longer(g.rest)
		}
	}
	s.leaves(v.run)
}

// Heard implements volume.Gates.
func (s *Service) Heard(at wire.Location, err error) {
	if err == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		server := s.needsOf(at).servers[0]
		s.visited[server] = time.Now()
		// The stream can have a connection from before the user has changed the password, or from before the server has got another key.
		// So it proves nothing about them, and nothing about the store.
		if g := s.gates[server]; s.answered[server] && (g == nil || g.reason == nil || waits(g.reason.Code)) {
			s.works(server)
		}
		return
	}
	if !isOutage(err) {
		return
	}
	s.mu.Lock()
	rechecks := s.rechecks
	s.mu.Unlock()
	s.learn(&visit{run: s.visitTo(at), since: time.Now().Add(-answerLimit), rechecks: rechecks}, err)
}

// Keep implements volume.Gates. One question goes first, as after the start: the password can have changed since the last one.
func (s *Service) Keep(at wire.Location) (done func()) {
	add := func(n int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.kept[at] += n; s.kept[at] == 0 {
			delete(s.kept, at)
		}
		if n > 0 { // as in Changed
			s.rechecks++
			for _, c := range s.serversIn(at) {
				delete(s.answered, c)
				s.renewed[c] = s.rechecks
			}
		}
		s.nudge()
	}
	add(1)
	return sync.OnceFunc(func() { add(-1) })
}

// keptConnections returns those whose gates the queue tries for the volumes, each one behind all that it needs. They are worked out each time:
// a volume can have come back with the engine before anybody could open the store, which says where its connection leads. The caller holds the lock.
func (s *Service) keptConnections() (all []string) {
	for at := range s.kept {
		for _, c := range s.serversIn(at) {
			all = appendNew(all, c)
		}
		for _, c := range slices.Backward(s.needsOf(at).connections) { // an encrypted folder has a gate too
			all = appendNew(all, c)
		}
	}
	return all
}

// keep tries the gates of the volumes when it is time, because there may be no step that does it.
func (p *pass) keep() {
	if len(p.gates) == 0 {
		return
	}
	for _, connection := range p.keptConnections() {
		n := p.needsOf(wire.Location{Connection: connection})
		g, wait := p.shutFor(n.connections), p.signsIn(n.servers[0], p.now)
		if g != nil && g.next.IsZero() && g.reason.Code == wire.CodeStoreSaveFailed {
			// Resume opens it for a transfer, and a volume has nothing like that. To try this again sends nobody a wrong password.
			g.next = g.tried.Add(longestPause)
		}
		switch {
		case g == nil || g.prober != nil || g.next.IsZero():
		case wait > 0:
			p.wait = min(p.wait, wait)
		case p.now.Before(g.next):
			p.wait = min(p.wait, g.next.Sub(p.now))
		case p.now.Before(g.tried.Add(g.rest)):
			p.wait = min(p.wait, g.tried.Add(g.rest).Sub(p.now))
		default:
			p.try(connection, false)
		}
	}
}

// Shut implements volume.Gates.
func (s *Service) Shut(at wire.Location) *wire.ErrorPayload {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.visitTo(at)
	if g := s.shutFor(r.connections); g != nil {
		return g.reasonFor(r.named)
	}
	return nil
}

// Watch implements volume.Gates.
func (s *Service) Watch(changed func()) {
	s.mu.Lock()
	next := s.changes.next
	s.mu.Unlock()
	s.inBackground(func() {
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-next:
			}
			s.mu.Lock()
			next = s.changes.next // first, so that nothing is missed that comes during the call
			s.mu.Unlock()
			changed()
		}
	})
}

// Awake tries at once all gates that open by themselves, because the computer has slept. A try from before that has asked over a
// connection that is dead by now.
func (s *Service) Awake() {
	s.looksAtClock()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.gates {
		if g.reason != nil && !g.next.IsZero() && !blocks(g.reason.Code) {
			g.prober = nil
			g.comesDue()
		}
	}
	s.nudge()
}
