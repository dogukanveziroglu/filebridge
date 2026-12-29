package queue

import (
	"context"
	"errors"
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

// Ask implements volume.Gates.
func (s *Service) Ask(ctx context.Context, at wire.Location, call func(ctx context.Context) error) error {
	end := time.Now().Add(answerLimit)
	limit := time.NewTimer(answerLimit)
	defer limit.Stop()
	v := &visit{run: &run{kind: visiting, connections: []string{at.Connection}}}
	done := make(chan error, 1)
	for isSent, isAllowed := false, false; ; {
		s.mu.Lock()
		if s.ctx.Err() != nil {
			s.mu.Unlock()
			return errClosed
		}
		reason, wait, isTry := s.hinders(at.Connection)
		isAllowed = reason == nil && wait <= 0
		if !isSent && (isAllowed || isTry) {
			isSent = true
			v.since, v.rechecks = time.Now(), s.rechecks
			isLate := time.AfterFunc(time.Until(end), func() { s.learn(v, errNoAnswer) })
			s.working.Go(func() {
				err := s.twice(at.Connection, func() error { return call(s.ctx) })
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
// changed how the connection signs in since the first call, there is no second one: many calls can be lost together, and each would send the
// new password.
func (s *Service) twice(connection string, call func() error) error {
	before := s.Renewed(connection)
	err := call()
	if err == nil || wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		return err
	}
	timer := time.NewTimer(lostPause)
	defer timer.Stop()
	select {
	case <-timer.C:
		if s.Renewed(connection) == before {
			return call()
		}
	case <-s.ctx.Done():
	}
	return err
}

// Renewed returns another number after each change of how a connection signs in.
func (s *Service) Renewed(connection string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.renewed[connection]
}

// shutFor returns the gate that is shut for a connection, with its reason, or nil. That of the store comes first, because without the
// store nobody can ask the server. The caller holds the lock.
func (s *Service) shutFor(connection string) *gate {
	for _, name := range [...]string{connectionStore, connection} {
		if g := s.gates[name]; g != nil && g.reason != nil && (name != connectionStore || connection != wire.LocalID) {
			return g
		}
	}
	return nil
}

// hinders says why a call for a program cannot begin, and how long it is worth to wait for a change; without a reason, somebody else
// goes first. It begins a try if it is time for one. isTry says that the call itself is the next one, because the last one hangs: the
// server can be back all the same, or a list of the root hangs because of one dead folder in it. The caller holds the lock.
func (s *Service) hinders(connection string) (reason *wire.ErrorPayload, wait time.Duration, isTry bool) {
	now := time.Now()
	g := s.shutFor(connection)
	if g == nil {
		if g = s.gates[connection]; g == nil {
			if s.answered[connection] {
				return nil, 0, false
			}
			g = &gate{next: now}
			s.gates[connection] = g
		}
		if g.prober == nil {
			if pause := tryPause - now.Sub(g.tried); g.rest > 0 && pause > 0 { // the last try has found out nothing, see rest
				return nil, pause, false
			}
			s.try(connection, true)
		}
		return nil, quietLimit - now.Sub(g.prober.moved), false // as in closed
	}
	if blocks(g.reason.Code) && (g.next.IsZero() || now.Before(g.next)) {
		return g.reason, 0, false
	}
	switch age := now.Sub(g.tried); {
	case g.prober == nil && (age >= tryPause || g.pause == 0 && g.rest == 0 && !now.Before(g.next)): // or the user has just done something about it
		s.try(connection, true)
	case g.prober == nil:
		return g.reason, 0, false
	case age >= quietLimit && waits(g.reason.Code): // and not after a wrong password
		g.tried, isTry = now, true
	}
	return g.reason, tryLimit - now.Sub(g.tried), isTry
}

// try finds out whether a connection works, by a question about its root. isAsked says that a program has caused it, see shuts. The
// caller holds the lock.
func (s *Service) try(connection string, isAsked bool) {
	r := &run{kind: visiting, connections: []string{connection}, isAsked: isAsked, moved: time.Now()}
	s.probes(r, r.moved)
	if s.ctx.Err() != nil {
		return
	}
	v := &visit{run: r, since: r.moved, rechecks: s.rechecks, isTry: true}
	s.working.Go(func() {
		ctx, cancel := context.WithTimeout(s.ctx, answerLimit)
		defer cancel()
		s.learn(v, s.twice(connection, func() error {
			_, err := s.files.Folder(ctx, wire.Location{Connection: connection})
			return err
		}))
	})
}

// learn draws the conclusions from the end of a call for a program, or from an answer that has not come in time.
func (s *Service) learn(v *visit, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v.isTry {
		defer s.endsTry(v)
	}
	connection, code := v.connections[0], wire.CodeOf(err)
	switch {
	case s.ctx.Err() != nil:
		return
	case !isOutage(err):
		if !v.isTry {
			s.visited[connection] = time.Now()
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

// endsTry is for a try that is over. If it has found out nothing about a gate, the next one for a volume comes after a pause: an upload can
// have the last connection of the server, for example. The caller holds the lock.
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
		s.visited[at.Connection] = time.Now()
		// The stream can have a connection from before the user has changed the password, or from before the server has got another key.
		// So it proves nothing about them, and nothing about the store.
		if g := s.gates[at.Connection]; s.answered[at.Connection] && (g == nil || g.reason == nil || waits(g.reason.Code)) {
			s.works(at.Connection)
		}
		return
	}
	if !isOutage(err) {
		return
	}
	s.mu.Lock()
	rechecks := s.rechecks
	s.mu.Unlock()
	s.learn(&visit{run: &run{kind: visiting, connections: []string{at.Connection}}, since: time.Now().Add(-answerLimit), rechecks: rechecks}, err)
}

// Keep implements volume.Gates. One question goes first, as after the start: the password can have changed since the last one.
func (s *Service) Keep(at wire.Location) (done func()) {
	add := func(n int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.kept[at.Connection] += n; s.kept[at.Connection] == 0 {
			delete(s.kept, at.Connection)
		}
		if n > 0 { // as in Changed
			delete(s.answered, at.Connection)
			s.rechecks++
			s.renewed[at.Connection] = s.rechecks
		}
		s.nudge()
	}
	add(1)
	return sync.OnceFunc(func() { add(-1) })
}

// keep tries the gates of the volumes when it is time, because there may be no step that does it.
func (p *pass) keep() {
	for connection := range p.kept {
		g := p.shutFor(connection)
		if g != nil && g.next.IsZero() && g.reason.Code == wire.CodeStoreSaveFailed {
			// Resume opens it for a transfer, and a volume has nothing like that. To try this again sends nobody a wrong password.
			g.next = g.tried.Add(longestPause)
		}
		switch {
		case g == nil || g.prober != nil || g.next.IsZero():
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
	if g := s.shutFor(at.Connection); g != nil {
		return g.reason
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
