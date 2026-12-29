package queue

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	firstPause   = 5 * time.Second
	longestPause = 5 * time.Minute
)

// gate is closed: steps that need its connection wait. A connection without a gate is open.
//
// A gate without a reason is that of a connection which nobody has reached since the engine was
// started. One step goes first there too, because the password can have become wrong, and some
// servers lock an account after a few of them.
type gate struct {
	reason *wire.ErrorPayload
	pause  time.Duration
	// next is when one step may try again, to find out whether the connection is back. The
	// zero time means that only the user can change something.
	next   time.Time
	prober *run // the step that tries at the moment
	// emptied is true if a transfer waits because nothing of it is at its target any more.
	emptied bool
}

// server returns the connection that a gate waits for. That can be another one than its own, if a server on the way there is out
// of order.
func (g *gate) server(connection string) string {
	if g.reason != nil && g.reason.Details != nil && g.reason.Details.Connection != "" {
		return g.reason.Details.Connection
	}
	return connection
}

// sameServer returns the other gates that wait for the same server as the one of a connection, and that nobody tries at the
// moment, by their connections. The caller holds the lock.
func (s *Service) sameServer(connection string, g *gate) map[string]*gate {
	same := map[string]*gate{}
	for name, other := range s.gates {
		if other != g && other.prober == nil && other.server(name) == g.server(connection) {
			same[name] = other
		}
	}
	return same
}

// The gates of something else than a connection. No connection has such a name.
const (
	// database closes when the database cannot be written. It opens when a step was written down
	// from beginning to end.
	database = ""
	// connectionStore closes when the store of the connections cannot be opened. It is one gate
	// for all of them, because every question for the key of the store can be a window that asks
	// the user for a password.
	connectionStore = "the store"
)

// withStore adds the gate of the store to the names of connections that need it. The disk of
// this computer does not.
func withStore(connections []string) []string {
	if slices.ContainsFunc(connections, func(c string) bool { return c != wire.LocalID }) {
		return append(slices.Clone(connections), connectionStore)
	}
	return connections
}

// held marks an error that has closed a gate, or that says that a relocation has to wait for room. It is not the fault of
// the item, so it costs no attempt.
type held struct{ error }

func (h held) Unwrap() error { return h.error }

// errInterrupted means that a step was stopped by a pause, a cancellation or the end of the
// engine.
var errInterrupted = errors.New("interrupted")

// waits is true for errors that go away by themselves.
func waits(code wire.Code) bool {
	return code == wire.CodeRemoteUnreachable || code == wire.CodeRemoteTimeout || code == wire.CodeEngineStopping
}

// blocks is true for errors that only the user can remove. Trying again would at best
// change nothing, and at worst lock an account after too many wrong passwords.
func blocks(code wire.Code) bool {
	switch code {
	case wire.CodeTrustRequired, wire.CodeRemoteAuthFailed, wire.CodeStoreSaveFailed:
		return true
	}
	return noStore(code)
}

// noStore is true for errors that mean that the store of the connections is not open.
func noStore(code wire.Code) bool {
	switch code {
	case wire.CodeStoreUninitialised, wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreDamaged:
		return true
	}
	return false
}

func isOutage(err error) bool {
	code := wire.CodeOf(err)
	return err != nil && (waits(code) || blocks(code))
}

// ask makes a call for a step and learns from its result which connections work.
func (s *Service) ask(ctx context.Context, r *run, call func() error, connections ...string) error {
	connections = slices.Compact(connections) // a copy within one connection
	// An item needs several calls. Without this, each of those that are under way would send a
	// wrong password with its next one.
	for _, c := range connections {
		if err := s.refused(r, c); err != nil {
			s.mu.Lock()
			r.stopped = s.gates[c]
			s.mu.Unlock()
			return held{err}
		}
	}
	s.mu.Lock()
	began, isShared := s.rechecks, s.isShared(r, connections)
	s.mu.Unlock()
	err := call()
	switch {
	case err != nil && ctx.Err() != nil:
		return errInterrupted
	case !isOutage(err):
		s.open(withStore(connections)...)
		return err
	case noStore(wire.CodeOf(err)):
		s.shut(r, connectionStore, err, began)
		return held{err}
	}
	// The error of an upload often does not say which of the two connections it is about. And if a
	// step gets no answer again, or loses the connection again, the reason can be a single file or
	// folder, such as a dead mount on a healthy server or a file that is too large for it. If the
	// connections answer otherwise, this costs an attempt: the transfer would never end. But if the server had no connection or
	// no time for the step, the other steps there can be why, and it waits until it is alone.
	silent := waits(wire.CodeOf(err)) && r.silent
	if silent && errors.As(err, new(wire.AboutServer)) {
		s.mu.Lock()
		silent = !isShared && !s.isShared(r, connections)
		s.mu.Unlock()
	}
	at := connections[0]
	if known := (*ConnectionError)(nil); !silent && errors.As(err, &known) {
		at = known.Connection
	} else if len(connections) > 1 || silent {
		// That can take long, and the user wants to know meanwhile.
		s.stopFor(r, &gate{reason: s.payload(err)})
		culprit, problem := s.culprit(ctx, r, connections, silent)
		switch {
		case unsettled(problem):
			return problem
		case problem != nil:
			err = problem
		case culprit == "":
			s.stopFor(r, nil)
			return err
		}
		at = culprit
	}
	s.shut(r, at, err, began)
	return held{err}
}

// isShared reports whether another step is at work at one of these connections. The caller holds the lock.
func (s *Service) isShared(r *run, connections []string) bool {
	for other := range s.runs {
		if other != r && slices.ContainsFunc(connections, func(c string) bool { return c != wire.LocalID && slices.Contains(other.connections, c) }) {
			return true
		}
	}
	return false
}

func (s *Service) stopFor(r *run, g *gate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.stopped = g
	s.nudge()
}

// culprit looks at the roots of some connections to find the one that is out of order, and returns
// it with its error. One that answers is healthy. If only one is left then, it has to be that one,
// without an error of its own, because it can take a minute until rclone gives a server up. all says
// that they can be healthy all together, and then the result is empty.
func (s *Service) culprit(ctx context.Context, r *run, connections []string, all bool) (string, error) {
	asking, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		connection string
		err        error
	}
	answers := make(chan answer, len(connections))
	for _, c := range connections {
		go func() {
			err := s.refused(r, c)
			if err == nil {
				_, err = s.files.List(asking, wire.Location{Connection: c})
			}
			answers <- answer{c, err}
		}()
	}
	left := slices.Clone(connections)
	for len(left) > 1 || all && len(left) > 0 {
		a := <-answers
		switch {
		case ctx.Err() != nil:
			return "", errInterrupted
		case isOutage(a.err):
			return a.connection, a.err
		}
		s.open(a.connection)
		left = slices.DeleteFunc(left, func(c string) bool { return c == a.connection })
	}
	if len(left) == 0 {
		return "", nil
	}
	return left[0], nil
}

// refused returns an error if another step has just found out that only the user can open a
// connection. To ask once more could be one wrong password too many.
func (s *Service) refused(r *run, connection string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.gates[connection]
	if g == nil || g.reason == nil || g.prober == r || !blocks(g.reason.Code) {
		return nil
	}
	return &wire.Error{Code: g.reason.Code, Message: g.reason.Message, Details: g.reason.Details}
}

// open says that connections work.
func (s *Service) open(connections ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.works(connections...)
}

// works is open for a caller that holds the lock.
func (s *Service) works(connections ...string) {
	for _, c := range connections {
		s.answered[c] = true
		// While only the user can open a gate, a step that began before still can succeed.
		if g := s.gates[c]; g != nil && !g.next.IsZero() {
			delete(s.gates, c)
			for _, other := range s.sameServer(c, g) {
				other.pause, other.next = 0, time.Now()
			}
			s.nudge()
		}
	}
}

// shut closes the gate of a connection, or keeps it closed for longer. The last argument is
// the value of rechecks when the call began: if the user has done something since, the error
// may be out of date.
func (s *Service) shut(r *run, connection string, err error, began uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code := wire.CodeOf(err)
	g := s.gates[connection]
	if g == nil {
		g = &gate{}
		s.gates[connection] = g
	}
	r.stopped = g
	if g.reason != nil && g.prober != r && (g.next.IsZero() || !blocks(code)) {
		return // the step began before the gate was closed, so this is no news
	}
	g.prober = nil
	g.reason = s.payload(err)
	last := s.rechecked[connection]
	if code == wire.CodeTrustRequired {
		last = max(last, s.trusted)
	}
	if blocks(code) && last <= began {
		g.pause, g.next = 0, time.Time{}
		// A question about a server key ends after a while, and then nobody could answer it.
		// Asking for a new one sends no password.
		if d := g.reason.Details; d != nil && d.Challenge != nil {
			g.next = d.Challenge.ExpiresAt
		}
		// Each of the others would send the server on the way the same wrong password. An error of that server itself does not
		// name it, but the others have to: they wait for another server than their own.
		if code == wire.CodeRemoteAuthFailed {
			reason, details := *g.reason, wire.Details{}
			if g.reason.Details != nil {
				details = *g.reason.Details
			}
			if details.Connection == "" {
				reason.Message = "a server on the way there says: " + reason.Message
			}
			details.Connection = g.server(connection)
			reason.Details = &details
			for name, other := range s.sameServer(connection, g) {
				if s.rechecked[name] <= began { // or the user has done something for that one since
					other.reason, other.pause, other.next = &reason, 0, time.Time{}
				}
			}
		}
	} else {
		g.pause = min(max(2*g.pause, firstPause), longestPause)
		g.next = time.Now().Add(g.pause)
	}
	s.nudge()
}

// closed returns a gate that keeps a step from starting, or nil. One with a reason comes first.
func (s *Service) closed(r *run, now time.Time) (found *gate) {
	for _, name := range r.gates() {
		switch g := s.gates[name]; {
		case g == nil:
		case g.reason != nil && (g.prober != nil || g.next.IsZero() || now.Before(g.next)):
			return g
		// The step that goes first may hang at its other connection.
		case g.reason == nil && g.prober != nil && now.Sub(g.prober.moved) < quietLimit:
			found = g
		}
	}
	return found
}

// probed returns the closed gate that a step tries. The caller holds the lock.
func (s *Service) probed(r *run) *gate {
	for _, name := range r.gates() {
		if g := s.gates[name]; g != nil && g.prober == r && g.reason != nil {
			return g
		}
	}
	return nil
}

// StoreOpened lets the steps go on that wait for the store of the connections.
func (s *Service) StoreOpened() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recheck(connectionStore) // a step may be about to say that the store is locked
	delete(s.gates, connectionStore)
}

// Recheck tries again all connections that wait for an answer about a server key, because the user
// has given one. Nobody knows for which of them: a connection can lead through several servers. A
// connection that waits for another reason stays closed, because to try it could be one wrong
// password too many.
func (s *Service) Recheck() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var waiting []string
	for c, g := range s.gates {
		if g.reason != nil && g.reason.Code == wire.CodeTrustRequired {
			waiting = append(waiting, c)
		}
	}
	s.recheck(waiting...)
	s.trusted = s.rechecks // a step may be about to ask the question that was just answered
}

// Changed tries a connection again at once, because the user has changed how it signs in. As after
// the start, one step goes first: the new password can be wrong too.
func (s *Service) Changed(connection string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.answered, connection)
	s.recheck(connection)
}

// recheck opens the gates of some connections for one try, because the user has done something about
// them. The caller holds the lock.
func (s *Service) recheck(connections ...string) {
	s.rechecks++
	for _, c := range connections {
		s.rechecked[c] = s.rechecks
		if g := s.gates[c]; g != nil {
			g.pause, g.next = 0, time.Now()
		}
	}
	s.nudge()
}

// payload is an error as clients see it.
func (s *Service) payload(err error) *wire.ErrorPayload {
	p := &wire.ErrorPayload{Code: wire.CodeOf(err), Message: message(err)}
	p.Retryable = p.Code.Retryable() || errors.As(err, new(AfterAChange))
	var e *wire.Error
	if errors.As(err, &e) {
		p.Details = e.Details
	} else {
		s.log.Error("unexpected error in a transfer", "error", err)
	}
	return p
}

// message is the text of an error for people.
func message(err error) string {
	var e *wire.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return "an unexpected error; the log of the engine has the details"
}
