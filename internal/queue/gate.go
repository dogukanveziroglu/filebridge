package queue

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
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
	name   string // that of the connection, or one of the others below
	reason *wire.ErrorPayload
	// named is the reason with the connection in its details, for whoever has named another one that leads there.
	named *wire.ErrorPayload
	since time.Time // when somebody has last met the reason
	pause time.Duration
	// next is when one step may try again, to find out whether the connection is back. The
	// zero time means that only the user can change something.
	next   time.Time
	prober *run      // the step that tries at the moment
	tried  time.Time // when the last one has begun with that
	// An upload that began before the sign-in changed can still occupy the last connection.
	oldProgress time.Time
	// emptied is true if a transfer waits because nothing of it is at its target any more.
	emptied bool
	isRoom  bool // see roomAt
	// rest is how long Keep leaves the gate alone after a try that has neither opened nor closed it. A step that needs it does not wait for
	// that, and a program only for tryPause.
	rest time.Duration
}

// comesDue lets the next one try at once.
func (g *gate) comesDue() { g.pause, g.rest, g.next = 0, 0, time.Now() }

// longer returns the pause that comes after another one.
func longer(pause time.Duration) time.Duration { return min(max(2*pause, firstPause), longestPause) }

// server returns the connection that a gate waits for. That can be another one than its own, if a server on the way there is out
// of order.
func (g *gate) server(connection string) string {
	if g.reason != nil && g.reason.Details != nil && g.reason.Details.Connection != "" {
		return g.reason.Details.Connection
	}
	return connection
}

// forOthers is the reason for a connection that leads through the server for which the gate of another one waits. An error of that server itself
// does not name it.
func (g *gate) forOthers(connection string) *wire.ErrorPayload {
	reason, details := *g.reason, wire.Details{}
	if g.reason.Details != nil {
		details = *g.reason.Details
	}
	if details.Connection == "" || details.Connection == connection {
		reason.Message = "a server on the way there says: " + reason.Message
	}
	details.Connection = g.server(connection)
	reason.Details = &details
	return &reason
}

// isRefused reports whether the server has refused the sign-in a moment ago, and nobody tries it again.
func (g *gate) isRefused() bool {
	return g.prober == nil && g.reason != nil && g.reason.Code == wire.CodeRemoteAuthFailed && g.next.IsZero() && time.Since(g.since) < justNow
}

// closes gives a gate its reason, or takes it away.
func (g *gate) closes(reason *wire.ErrorPayload) {
	g.reason, g.named, g.since, g.rest = reason, reason, time.Now(), 0
	if reason == nil || !g.isOfConnection() || reason.Details != nil && reason.Details.Connection != "" {
		return
	}
	named, details := *reason, wire.Details{}
	if reason.Details != nil {
		details = *reason.Details
	}
	details.Connection = g.name
	named.Details, g.named = &details, &named
}

// reasonFor returns why somebody who has named some connections waits at a gate.
func (g *gate) reasonFor(named []string) *wire.ErrorPayload {
	if g.named == nil || slices.Contains(named, g.name) {
		return g.reason
	}
	return g.named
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
	// roomAt and a connection are the gate of a server that has no connection or no time for one more step while others are at work there.
	// Only steps go through it: programs go on over the connections that they have. What somebody gets over one of those does not open it,
	// but the end of a step does, see leaves.
	roomAt = "room at "
)

// isOfConnection is false for the gates of the database, of the store and of a transfer.
func (g *gate) isOfConnection() bool {
	return g.name != database && g.name != connectionStore && !strings.HasPrefix(g.name, "t_")
}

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
	case wire.CodeTrustRequired, wire.CodeCodeRequired, wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeStoreSaveFailed,
		wire.CodeLocked, wire.CodeWrongVault:
		return true
	}
	return noStore(code)
}

// isOfFolder is true for errors that this computer finds out by itself about an encrypted folder or a vault. No server has said them.
func isOfFolder(code wire.Code) bool {
	return code == wire.CodeWrongPassword || code == wire.CodeLocked || code == wire.CodeWrongVault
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

// ask makes a call for a step and learns from its result which connections work. places are those to which the call goes.
func (s *Service) ask(ctx context.Context, r *run, call func() error, places ...wire.Location) error {
	n := s.needsOf(places...)
	// An item needs several calls. Without this, each of those that are under way would send a
	// wrong password with its next one.
	// Reserve the first try and record the sign-in it belongs to under the same lock. Otherwise a change in between
	// can give another step the first try, and the old reply would count for the new password too.
	s.mu.Lock()
	if err := s.waitForTurn(ctx, r, n); err != nil {
		s.mu.Unlock()
		if err == errInterrupted {
			return err
		}
		return held{err}
	}
	began, isShared := s.rechecks, s.isShared(r, n.servers)
	r.began = began
	s.mu.Unlock()
	err := call()
	switch {
	case err != nil && ctx.Err() != nil:
		return errInterrupted
	case !isOutage(err):
		s.mu.Lock()
		defer s.mu.Unlock()
		s.worksSince(began, withStore(n.connections)...)
		return err
	case noStore(wire.CodeOf(err)):
		s.shut(r, connectionStore, err, began)
		return held{err}
	}
	// The error of an upload often does not say which of the two servers it is about. And if a
	// step gets no answer again, or loses the connection again, the reason can be a single file or
	// folder, such as a dead mount on a healthy server or a file that is too large for it. If the
	// connections answer otherwise, this costs an attempt: the transfer would never end. But if the server had no connection or
	// no time for the step, the others who are at work there can be why, and it waits until it is alone.
	silent := waits(wire.CodeOf(err)) && r.silent
	if errors.As(err, new(wire.AboutServer)) {
		s.mu.Lock()
		isShared = isShared || s.isShared(r, n.servers)
		s.mu.Unlock()
		silent = silent && !isShared
	}
	at := n.servers[0]
	if known := (*ConnectionError)(nil); !silent && errors.As(err, &known) {
		at = known.Connection
	} else if len(n.servers) > 1 || silent {
		s.mu.Lock()
		isOld := slices.ContainsFunc(n.connections, func(c string) bool { return s.isOutdated(began, c) })
		s.mu.Unlock()
		if isOld {
			return held{err} // and whoever comes next finds out what is so now
		}
		// That can take long, and the user wants to know meanwhile.
		unknown := &gate{}
		unknown.closes(s.payload(err))
		s.stopFor(r, unknown)
		culprit, problem := s.culprit(ctx, r, n.servers, silent)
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
	if isShared && errors.As(err, new(wire.AboutServer)) { // it can be another error by now
		at = roomAt + at
	}
	s.shut(r, at, err, began)
	return held{err}
}

// isShared reports whether somebody else is at work at one of these servers: another step, or a program that has just had something through a
// volume. This computer has room for all of them. The caller holds the lock.
func (s *Service) isShared(r *run, servers []string) bool {
	return slices.ContainsFunc(servers, func(c string) bool {
		if c == wire.LocalID || c == wire.SpoolID {
			return false
		}
		for other := range s.runs {
			if other != r && slices.Contains(other.servers, c) {
				return true
			}
		}
		return time.Since(s.visited[c]) < quietLimit
	})
}

func (s *Service) stopFor(r *run, g *gate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.stopped = g
	s.nudge()
}

// culprit looks at the roots of some servers to find the one that is out of order, and returns
// its connection with its error. One that answers is healthy. If only one is left then, it has to be that one,
// without an error of its own, because it can take a minute until rclone gives a server up. all says
// that they can be healthy all together, and then the result is empty.
func (s *Service) culprit(ctx context.Context, r *run, servers []string, all bool) (string, error) {
	asking, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	began := s.rechecks
	s.mu.Unlock()
	type answer struct {
		connection string
		err        error
	}
	answers := make(chan answer, len(servers))
	for _, c := range servers {
		go func() {
			err := s.refused(asking, r, wire.Location{Connection: c})
			if err == nil {
				_, err = s.files.List(asking, wire.Location{Connection: c})
			}
			answers <- answer{c, err}
		}()
	}
	left := slices.Clone(servers)
	for len(left) > 1 || all && len(left) > 0 {
		a := <-answers
		switch {
		case ctx.Err() != nil:
			return "", errInterrupted
		case isOutage(a.err):
			return a.connection, a.err
		}
		s.mu.Lock()
		s.worksSince(began, a.connection)
		s.mu.Unlock()
		left = slices.DeleteFunc(left, func(c string) bool { return c == a.connection })
	}
	if len(left) == 0 {
		return "", nil
	}
	return left[0], nil
}

// refused checks one extra request without changing the start of the main call.
func (s *Service) refused(ctx context.Context, r *run, at wire.Location) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waitForTurn(ctx, r, s.needsOf(at))
}

// waitForTurn returns an error if another step has just found out that only the user can open one of these connections. To ask once more could be
// one wrong password too many. And if the user has changed a connection while the step was at work, its next call can be the first one with
// the new password. Then it tries that for all others, or waits for the one that is just doing so. If that one got no answer, the gate is shut
// for a while, and as in closed nobody tries it before that is over. The caller holds the lock, which is released while waiting.
func (s *Service) waitForTurn(ctx context.Context, r *run, n needs) error {
	for {
		if ctx.Err() != nil {
			return errInterrupted
		}
		turned, wait, now := s.turned.next, time.Duration(0), time.Now()
		for _, c := range n.connections {
			g := s.gates[c]
			if g == nil || g.prober == r {
				continue
			}
			if g.reason != nil && (blocks(g.reason.Code) || !s.answered[c] && g.prober == nil && now.Before(g.next)) {
				r.stopped = g
				return g.reasonFor(r.named).AsError()
			}
			if g.prober != nil && !s.answered[c] {
				wait = max(wait, quietLimit-now.Sub(g.prober.moved)) // as in closed
			}
		}
		if wait <= 0 {
			s.goesFirst(r, n)
			return nil
		}
		s.mu.Unlock()
		select {
		case <-turned:
		case <-time.After(wait):
		case <-ctx.Done():
		}
		s.mu.Lock()
	}
}

// goesFirst makes a step that is at work already the one that tries the connections where nobody has signed in yet as the user wants it now.
// As in start, the others wait for it, also if the one before it was silent for too long. Whoever wants something of an encrypted folder goes
// through the gate of its server too, so a new one is only made there. The caller holds the lock.
func (s *Service) goesFirst(r *run, n needs) {
	now := time.Now()
	for _, c := range n.connections {
		g := s.gates[c]
		if s.answered[c] || g == nil && !slices.Contains(n.servers, c) {
			continue
		}
		if g == nil {
			g = &gate{name: c, next: now}
			s.gates[c] = g
		}
		if g.prober != r {
			g.prober, g.tried, r.moved = r, now, now
		}
	}
}

// open says that something works.
func (s *Service) open(connections ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.works(connections...)
}

// works is open for a caller that holds the lock.
func (s *Service) works(connections ...string) {
	for _, c := range connections {
		s.answered[c], s.heard[c] = true, time.Now()
		// While only the user can open a gate, a step that began before still can succeed.
		if g := s.gates[c]; g != nil && !g.next.IsZero() {
			delete(s.gates, c)
			for _, other := range s.sameServer(c, g) {
				other.comesDue()
			}
			s.changes.ring()
			s.turned.ring()
			s.nudge()
		}
	}
}

// worksSince is works for a call that began when rechecks had this value. If the user has changed a connection since then, or mounted
// something of it, the call has signed in before that. It must not open the gate for all others, who would send the password of now at the
// same time: some servers lock an account after a few wrong ones.
func (s *Service) worksSince(began uint64, connections ...string) {
	for _, c := range connections {
		if began >= s.renewed[c] {
			s.works(c)
		}
	}
}

// isOutdated reports whether the user has changed how a connection signs in since rechecks had this value. After a mount, that is still the
// same. The caller holds the lock.
func (s *Service) isOutdated(began uint64, connection string) bool {
	return began < min(s.renewed[connection], s.rechecked[connection])
}

// advances is for the first thing that a step has done at its connections. A large file or folder is no reason to let the others wait until
// it is done. If the step has signed in before the user has changed a connection or mounted something of it, somebody else has to try that
// one. The caller holds the lock.
func (s *Service) advances(r *run, alive []string) {
	s.worksSince(r.began, r.gatesAt(alive)[1:]...)
	for _, c := range alive {
		if s.tries(r, c) && r.began < s.renewed[c] {
			s.freed(s.gates[c])
		}
	}
}

// tries reports whether a step is the one that tries the gate of a connection. The caller holds the lock.
func (s *Service) tries(r *run, connection string) bool {
	g := s.gates[connection]
	return g != nil && g.prober == r
}

// freed lets somebody else try a gate. The caller holds the lock.
func (s *Service) freed(g *gate) {
	g.prober = nil
	s.turned.ring()
	s.nudge()
}

// showsLife notes that some connections of a step have done something for it. The caller holds the lock.
func (s *Service) showsLife(r *run, connections ...string) {
	r.moved = time.Now()
	for _, c := range connections {
		if !s.isOutdated(r.began, c) {
			s.heard[c] = r.moved
		} else if g := s.gates[c]; g != nil {
			g.oldProgress = r.moved
		}
	}
}

// shut closes the gate of a connection, or keeps it closed for longer. The last argument is
// the value of rechecks when the call began: if the user has done something since, the error
// may be out of date.
func (s *Service) shut(r *run, connection string, err error, began uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shuts(r, connection, err, began)
}

// shuts is shut for a caller that holds the lock. It reports whether the error was any news.
func (s *Service) shuts(r *run, connection string, err error, began uint64) bool {
	code := wire.CodeOf(err)
	if noStore(code) && began < s.renewed[connectionStore] {
		return false // it was opened since, and stays open
	}
	g := s.gates[connection]
	if s.isOutdated(began, connection) || began < s.renewed[connection] && g != nil && g.prober != nil && g.prober != r {
		return false // whoever comes next tries the sign-in of now, or somebody is just doing that
	}
	if g == nil {
		name, isRoom := strings.CutPrefix(connection, roomAt)
		g = &gate{name: name, isRoom: isRoom}
		s.gates[connection] = g
	}
	r.stopped = g
	last := s.rechecked[connection]
	last = max(last, s.settled[code])
	// Whoever checks the connection goes past the gate. If the server refuses the sign-in once more, the next one has to know that it has
	// been asked just now. And it can be another server on the way than before.
	isOnceMore := g.reason != nil && g.reason.Code == code && code == wire.CodeRemoteAuthFailed && last <= began
	if g.reason != nil && g.prober != r && (g.next.IsZero() || !blocks(code)) && !isOnceMore {
		return false // the step began before the gate was closed, so this is no news
	}
	g.prober = nil
	g.closes(s.payload(err))
	if blocks(code) && last <= began {
		g.pause, g.next = 0, time.Time{}
		// A question about a server key ends after a while, and then nobody could answer it.
		// Asking for a new one sends no password.
		if d := g.reason.Details; d != nil && d.Challenge != nil {
			g.next = d.Challenge.ExpiresAt
		}
		// Each of the others would send the server on the way the same wrong password.
		if code == wire.CodeRemoteAuthFailed {
			reason := g.forOthers(connection)
			for name, other := range s.sameServer(connection, g) {
				if s.rechecked[name] <= began { // or the user has done something for that one since
					other.closes(reason)
					other.pause, other.next = 0, time.Time{}
				}
			}
		}
	} else if !r.isAsked || g.pause == 0 { // a transfer must not sleep for longer because somebody looks into a folder
		g.pause = longer(g.pause)
		g.next = time.Now().Add(g.pause)
	}
	s.changes.ring()
	s.turned.ring()
	s.nudge()
	return true
}

// closed returns a gate that keeps a step from starting, or nil. One with a reason comes first.
func (s *Service) closed(r *run, now time.Time) (found *gate) {
	if g := s.allWaits(r); g != nil {
		return g
	}
	for _, name := range r.gates() {
		switch g := s.gates[name]; {
		case g == nil:
		case g.reason != nil && (g.next.IsZero() || now.Before(g.next) || g.prober != nil && now.Sub(g.tried) < s.patience(g)):
			return g
		// The step that goes first may hang at its other connection.
		case g.reason == nil && g.prober != nil && now.Sub(g.prober.moved) < quietLimit:
			found = g
		}
	}
	return found
}

// patience is how old the try of somebody else gets before a step makes one of its own. One for a volume can hang for 30 seconds at a
// connection from before the outage, or because of a dead folder in the root. But a second one can be one wrong password too many. So if
// nobody has signed in yet as the user wants it now, the server has some time to refuse the first one.
func (s *Service) patience(g *gate) time.Duration {
	switch {
	case g.isRoom:
		return quietLimit // a server that has no room for the first one says so sooner, and that one can be at work for hours
	case g.prober.kind != visiting || !waits(g.reason.Code):
		return 1 << 62 // for ever
	case !s.answered[g.prober.servers[0]]:
		return quietLimit // as hinders
	}
	return tryLimit
}

// probes makes a step the one that tries the closed gates on its way, and those of servers where nobody has signed in yet. The caller holds
// the lock.
func (s *Service) probes(r *run, now time.Time) (hasReason bool) {
	for _, c := range r.servers {
		if s.gates[c] == nil && !s.answered[c] {
			s.gates[c] = &gate{name: c, next: now}
		}
	}
	for _, name := range r.gates() {
		if g := s.gates[name]; g != nil {
			g.prober, g.tried = r, now
			hasReason = hasReason || g.reason != nil
		}
	}
	return hasReason
}

// leaves is for a step that does not try any gate any more. The caller holds the lock.
func (s *Service) leaves(r *run) {
	hadNoRoom := r.stopped != nil && r.stopped.isRoom // perhaps at its other connection, because nobody knows which of the two it was
	for name, g := range s.gates {
		if g.prober == r {
			g.prober = nil
			if name == database || g.isRoom && !hadNoRoom {
				// Only now, because a small change can succeed where a large one fails, and a small call over a connection that is there already.
				delete(s.gates, name)
			}
			s.turned.ring()
		}
	}
	for _, c := range r.connections {
		// It gives its connection to the next one.
		if g := s.gates[roomAt+c]; g != nil && !hadNoRoom && r.kind != visiting {
			g.next = time.Now()
		}
	}
	s.nudge()
}

// signsIn returns for how long to wait for somebody who is just finding out whether the sign-in to a server works. An encrypted folder there
// has a gate of its own, and whoever tries that one at the same time would send the same wrong password. The caller holds the lock.
func (s *Service) signsIn(server string, now time.Time) time.Duration {
	if g := s.gates[server]; g != nil && g.reason == nil && g.prober != nil {
		return quietLimit - now.Sub(g.prober.moved) // as in closed
	}
	return 0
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

// JustRefused comes before Past. With a new password, whatever has waited for it asks by itself, and so does a volume after its mount. If that
// is on its way, this waits for it, and if the server has refused the sign-in a moment ago, it returns the error: whoever asks right behind
// it would send the same wrong password once more, and some servers lock an account after a few. before are the connections on the way to this
// one, which signs in there too, and behind those that lead through it: whoever asks for their files signs in here, and hears the answer.
func (s *Service) JustRefused(ctx context.Context, connection string, before, behind []string) error {
	for {
		s.mu.Lock()
		turned, wait := s.turned.next, time.Duration(0)
		own := s.needsOf(wire.Location{Connection: connection}).connections
		for _, name := range slices.Concat(own, before, behind) {
			g := s.gates[name]
			if g == nil || g.reason != nil && isOfFolder(g.reason.Code) { // which no server has said
				continue
			}
			server, isOwn := g.server(name), slices.Contains(own, name)
			if g.isRefused() && (isOwn || slices.Contains(own, server) || slices.Contains(before, server)) {
				defer s.mu.Unlock()
				switch {
				case server == connection:
					reason := *g.reason
					if reason.Details != nil { // for whoever asks that server itself, it is about no other one
						details := *reason.Details
						details.Connection, reason.Details = "", &details
					}
					return reason.AsError()
				case isOwn:
					return g.reasonFor([]string{connection}).AsError()
				}
				return g.forOthers(name).AsError()
			}
			if g.prober != nil && (g.reason == nil || blocks(g.reason.Code)) {
				wait = max(wait, quietLimit-time.Since(g.prober.moved)) // as in closed
			}
		}
		s.mu.Unlock()
		if wait <= 0 {
			return nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-turned:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil
		}
		timer.Stop()
	}
}

// Past is for a call to the root of a connection that no gate holds up, because the user has asked for it. The result takes its error, so
// that all others who wait for this server know what the user has just heard.
func (s *Service) Past(connection string) (failed func(err error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := &visit{run: s.visitTo(wire.Location{Connection: connection}), since: time.Now(), rechecks: s.rechecks}
	return func(err error) {
		if isOutage(err) { // every other one says nothing about the server
			s.learn(v, err)
		}
	}
}

// StoreOpened lets the steps go on that wait for the store of the connections.
func (s *Service) StoreOpened() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recheck(connectionStore)
	s.renewed[connectionStore] = s.rechecks // a step may be about to say that the store is locked, see shuts
	delete(s.gates, connectionStore)
	s.changes.ring()
	s.turned.ring()
}

// Recheck tries again all connections that wait for an answer about a server key, because the user
// has given one. Nobody knows for which of them: a connection can lead through several servers. A
// connection that waits for another reason stays closed, because to try it could be one wrong
// password too many.
func (s *Service) Recheck() { s.recheckAll(wire.CodeTrustRequired) }

// SignedIn is Recheck for those that wait for a person at the sign-in to a server, because one has just signed in to one of them. The others
// ask no server and wait again.
func (s *Service) SignedIn() { s.recheckAll(wire.CodeCodeRequired) }

func (s *Service) recheckAll(code wire.Code) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var waiting []string
	for c, g := range s.gates {
		if g.reason != nil && g.reason.Code == code {
			waiting = append(waiting, c)
			// The question has its answer. A new transfer would look as if it waited for one, and the command would tell the user to
			// give it once more. If there is another question, the next step finds it.
			g.closes(nil)
		}
	}
	s.recheck(waiting...)
	s.settled[code] = s.rechecks // a step may be about to ask the question that was just answered
	kept := s.keptConnections()
	for _, c := range waiting {
		// What goes on from before has not signed in with the new key, see worksSince and Heard.
		delete(s.answered, c)
		s.renewed[c] = s.rechecks
		if slices.Contains(kept, c) {
			s.try(c, false) // for a volume, there may be no step that finds the next question
		}
	}
	s.changes.ring()
	s.turned.ring()
}

// Changed tries a connection again at once, because the user has changed how it signs in. As after the start, one step goes first: the new
// password can be wrong too. If it is built on others, these are tried as well. behind are those that need it. They count only by themselves:
// a joined connection among them has other parts too, and the server of one of those can have refused the password that it still has.
func (s *Service) Changed(connection string, behind ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	connections := append([]string{connection}, behind...)
	isChanged := func(connection string) bool { return slices.Contains(connections, connection) }
	maps.DeleteFunc(s.names, func(way string, _ Names) bool { // it can compare them in another way, or be another server
		return slices.ContainsFunc(strings.Split(way, wayEnd), isChanged)
	})
	changed := s.needsOf(wire.Location{Connection: connection}).connections
	for _, c := range connections {
		for _, c := range append([]string{c}, s.waitingFor(c)...) {
			changed = appendNew(changed, c)
		}
	}
	for c, g := range s.gates {
		// An encrypted folder there can be the right one for its password now.
		if g.reason != nil && isOfFolder(g.reason.Code) && slices.ContainsFunc(s.places.Depends(wire.Location{Connection: c}), isChanged) {
			changed = appendNew(changed, c)
		}
	}
	s.recheck(changed...)
	for _, c := range changed { // the gate of the server below too: only that knows whether somebody has signed in there since
		delete(s.answered, c)
		s.renewed[c] = s.rechecks
		if g := s.gates[c]; g != nil && g.prober != nil {
			s.freed(g) // what it hears is about the sign-in from before, and an upload can go on for hours
		}
	}
	// A volume wants to know whether that is right. Its question is on its way when this returns, so whoever checks the connection right behind
	// that finds it, see JustRefused. One from before the change has another answer, and nobody has to wait for it. One question is enough for
	// each server, and that for an encrypted folder says more.
	asked := map[string]bool{}
	for _, c := range slices.Backward(s.keptConnections()) {
		server := s.needsOf(wire.Location{Connection: c}).servers[0]
		isShut := s.gates[c] != nil && s.gates[c].reason != nil
		if !slices.Contains(changed, c) || asked[server] || c != server && !isShut {
			continue
		}
		asked[server] = true
		s.try(c, false)
	}
}

// Works tries a connection again at once, because somebody has seen that it works, for example in a check. It still signs in as before, so what
// is on its way there goes on, and its answers count. One step goes first all the same: that server can have lost its user since.
func (s *Service) Works(connection string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recheck(append(slices.Clip(s.needsOf(wire.Location{Connection: connection}).connections), s.waitingFor(connection)...)...)
	s.changes.ring()
	s.turned.ring()
}

// waitingFor returns the unions that wait for the password of an encrypted folder below them, if a connection is that folder or is built on it.
// Only the reason of the gate names the folder, because no step goes through it to the union. The caller holds the lock.
func (s *Service) waitingFor(connection string) (unions []string) {
	works := s.needsOf(wire.Location{Connection: connection}).connections
	for c, g := range s.gates {
		if g.reason != nil && g.reason.Code == wire.CodeWrongPassword && !slices.Contains(works, c) && slices.Contains(works, g.server(c)) {
			unions = append(unions, c)
		}
	}
	return unions
}

// IsAwaited reports whether something waits for a connection at a gate that is not on the way there, so that Shut does not say it.
func (s *Service) IsAwaited(connection string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.waitingFor(connection)) > 0
}

// recheck opens the gates of some connections for one try, because the user has done something about
// them. The caller holds the lock.
func (s *Service) recheck(connections ...string) {
	s.rechecks++
	for _, c := range connections {
		s.rechecked[c] = s.rechecks
		for _, name := range [...]string{c, roomAt + c} {
			if g := s.gates[name]; g != nil {
				g.comesDue()
			}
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
