package connection

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Setup is the part of rcl.Setup this package uses: the questions of one provider, one after the other. The calls with a
// context, but for Wait, return a wire.Draft with State, Question, SignIn and Note.
type Setup interface {
	Begin(ctx context.Context) (wire.Draft, error)
	Check(answer string) error
	Answer(ctx context.Context, answer string) (wire.Draft, error)
	Again(ctx context.Context) (wire.Draft, error)
	Paste(address string) error
	Wait(ctx context.Context) error
	SignedIn(ctx context.Context) (wire.Draft, error)
	Result() (map[string]string, error)
	Close()
}

const maxDrafts = 8

// draftLimits are the times of a draft. Tests use shorter ones.
type draftLimits struct {
	answer time.Duration // for a person to answer
	life   time.Duration // until a draft without a sign of life is forgotten
	settle time.Duration // how long a request waits for the provider before it answers with "working"
	look   time.Duration // a client that waits for the browser looks more often, also a page in the background
}

var defaultDraftLimits = draftLimits{answer: 15 * time.Minute, life: time.Hour, settle: 2 * time.Second, look: 3 * time.Minute}

// drafts are the connections on their way. They live in memory only.
type drafts struct {
	limits draftLimits
	work   sync.WaitGroup // goroutines of the drafts

	mu     sync.Mutex // guards the rest and every draft; never held while somebody waits
	closed bool
	byID   map[string]*draft
}

// draft is one connection on its way. At any moment it waits for the provider, for a person, or for nothing any more.
type draft struct {
	view  wire.Draft
	setup Setup
	// connection is what will be saved, without its options, or the connection that signs in again.
	connection store.Connection
	again      bool
	change     ready     // of the connection that signs in again
	sameFiles  bool      // see wire.ConnectionChange
	complete   bool      // no more questions; what is left is to save it
	saving     bool      // it is too late to give it up
	looked     time.Time // when a client has looked at it for the last time
	seen       bool      // a client knows view as it is
	// missed is there from the answer of the browser on, and closed when a client looks at the draft again. Before that, nothing
	// is saved.
	missed chan struct{}

	ctx      context.Context // ends with the draft
	cancel   context.CancelFunc
	stopWait context.CancelFunc // ends the wait for the browser; set in the state sign_in
	waited   chan struct{}      // closed when that wait has ended
	changed  chan struct{}      // closed at the next change of view
	patience *time.Timer        // until nobody has answered in time
	until    time.Time          // when that is; not view.ExpiresAt, which moves if somebody sets the clock of the computer
	end      *time.Timer        // until the draft is forgotten
	alive    time.Time          // the last sign of life
}

var errDraftOver = wire.Errorf(wire.CodeNotFound, "this sign-in is over; begin again")

// CreateDraft begins to set up a connection whose provider asks questions, or begins a new sign-in of one that exists.
// A provider without questions is done at once.
func (s *Service) CreateDraft(ctx context.Context, n wire.NewDraft) (wire.Draft, error) {
	c, change, err := s.draftOf(ctx, n)
	if err != nil {
		return wire.Draft{}, err
	}
	var setup Setup
	again := n.Connection != ""
	if again {
		setup, err = s.runtime.SetupAgain(ctx, c, change.set)
	} else {
		setup, err = s.runtime.NewSetup(ctx, c)
	}
	if err != nil {
		return wire.Draft{}, err
	}
	d := &draft{
		view:  wire.Draft{ID: "d_" + strings.ToLower(rand.Text()), Type: c.Type, Label: c.Label},
		setup: setup, connection: c, again: again, change: change, sameFiles: n.SameFiles, changed: make(chan struct{}),
	}
	if again {
		d.view.Connection = &d.connection.ID
	}
	d.ctx, d.cancel = context.WithCancel(context.Background()) // it lives longer than the request
	if err := s.addDraft(d); err != nil {
		d.cancel()
		setup.Close()
		return wire.Draft{}, err
	}
	return s.settled(ctx, d), nil
}

// draftOf returns the connection of a new draft, checked as in Create, or one that signs in again, with what is new and checked as in
// Update.
func (s *Service) draftOf(ctx context.Context, n wire.NewDraft) (c store.Connection, change ready, err error) {
	if n.Connection == "" {
		if policy.Bases(n.Type) != nil {
			return c, change, wire.Errorf(wire.CodeBadRequest, "a connection of the type %s is built on another one, and nobody signs in there; make it with POST /v1/connections", n.Type).WithField("type")
		}
		c, err = s.checked(wire.NewConnection{Label: n.Label, Type: n.Type, Root: n.Root, Start: n.Start, Options: n.Options, MakePublic: n.MakePublic})
		return c, change, err
	}
	if n.Label != "" || n.Type != "" || n.Root != "" || n.Start != "" {
		return c, change, wire.Errorf(wire.CodeBadRequest, "a connection that signs in again keeps its name, its type and its folder").WithField("connection")
	}
	if s.isLocal(n.Connection) {
		return c, change, wire.Errorf(wire.CodeBadRequest, "the built-in connection has no sign-in").WithField("connection")
	}
	if c, err = s.store.Connection(n.Connection); err != nil {
		return c, change, err
	}
	if policy.Bases(c.Type) != nil {
		return c, change, wire.Errorf(wire.CodeBadRequest, "“%s” is built on another connection, and has no sign-in of its own", c.Label).WithField("connection")
	}
	change, _, err = s.check(ctx, c, wire.ConnectionChange{Options: n.Options, Where: n.Where, MakePublic: n.MakePublic})
	if err == nil { // also if nothing is new
		err = s.checkWay(c)
	}
	if err == nil && change.leads && !n.SameFiles {
		err = s.alone(c.ID, func(volumes []string) error { return s.free(c.ID, change.plan, n.SameFiles, volumes) })
	}
	return c, change, err
}

// addDraft makes room for a draft and asks the provider for its first question.
func (s *Service) addDraft(d *draft) error {
	s.drafts.mu.Lock()
	defer s.drafts.mu.Unlock()
	if s.drafts.closed {
		return wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")
	}
	if len(s.drafts.byID) >= maxDrafts && !s.makeRoom() {
		return wire.Errorf(wire.CodeInUse, "%d connections are being set up already; finish or cancel one of them; the others end by themselves after %d minutes",
			maxDrafts, int(s.drafts.limits.answer.Minutes()))
	}
	s.drafts.byID[d.view.ID] = d
	d.patience = time.AfterFunc(s.drafts.limits.answer, func() { s.giveUp(d) })
	d.end = time.AfterFunc(s.drafts.limits.life, func() { s.forget(d) })
	s.run(d, d.setup.Begin)
	return nil
}

// makeRoom forgets the draft that nobody misses, if there is one: first one that has ended, and that somebody has seen to end,
// then a sign-in whose window is gone. Among several, it is the one at which nobody has looked for the longest time. The caller
// holds the lock.
func (s *Service) makeRoom() bool {
	var found *draft
	most := 0
	for _, d := range s.drafts.byID {
		order := 0
		switch hasEnded := d.view.State == wire.DraftDone || d.view.State == wire.DraftFailed; {
		case hasEnded && d.seen:
			order = 3
		case (d.view.State == wire.DraftSignIn || d.missed != nil) && time.Since(d.looked) > s.drafts.limits.look:
			order = 2
		case hasEnded:
			order = 1
		}
		if order > most || order == most && found != nil && d.looked.Before(found.looked) {
			found, most = d, order
		}
	}
	if found != nil {
		s.drop(found)
	}
	return found != nil
}

// Draft returns a draft as it is now.
func (s *Service) Draft(id string) (wire.Draft, error) {
	s.drafts.mu.Lock()
	defer s.drafts.mu.Unlock()
	d, ok := s.drafts.byID[id]
	if !ok {
		return wire.Draft{}, errDraftOver
	}
	return s.look(d), nil
}

// look returns the draft for a client. The caller holds the lock.
func (s *Service) look(d *draft) wire.Draft {
	s.live(d)
	d.looked, d.seen = d.alive, true
	if d.missed != nil {
		close(d.missed)
		d.missed = nil
	}
	return d.view
}

// AnswerDraft answers its question.
func (s *Service) AnswerDraft(ctx context.Context, id string, a wire.DraftAnswer) (wire.Draft, error) {
	return s.act(ctx, id, a.Step, []wire.DraftState{wire.DraftQuestion}, func(d *draft) error {
		if err := d.setup.Check(a.Answer); err != nil {
			return err
		}
		s.run(d, func(ctx context.Context) (wire.Draft, error) { return d.setup.Answer(ctx, a.Answer) })
		return nil
	})
}

// PasteAddress takes the address at which a browser on another computer has ended.
func (s *Service) PasteAddress(ctx context.Context, id string, a wire.DraftAddress) (wire.Draft, error) {
	return s.act(ctx, id, a.Step, []wire.DraftState{wire.DraftSignIn}, func(d *draft) error {
		if err := d.setup.Paste(a.Address); err != nil {
			return err
		}
		// The one who waits for the browser goes on.
		s.change(d, wire.Draft{State: wire.DraftWorking})
		return nil
	})
}

// RetryDraft asks the last question again, or makes a new address for the sign-in.
func (s *Service) RetryDraft(ctx context.Context, id string, a wire.DraftStep) (wire.Draft, error) {
	states := []wire.DraftState{wire.DraftQuestion, wire.DraftSignIn, wire.DraftFailed}
	return s.act(ctx, id, a.Step, states, func(d *draft) error {
		if d.stopWait != nil {
			d.stopWait() // the old address does not work any more
		}
		if d.complete {
			s.run(d, func(context.Context) (wire.Draft, error) { return wire.Draft{State: wire.DraftDone}, nil })
		} else {
			waited := d.waited
			s.run(d, func(ctx context.Context) (wire.Draft, error) {
				if waited != nil {
					<-waited // it closes the sign-in that is there, which must not be the new one
				}
				return d.setup.Again(ctx)
			})
		}
		return nil
	})
}

// act does something with a draft that is in one of the states and at the step that the client knows.
func (s *Service) act(ctx context.Context, id string, step int, states []wire.DraftState, do func(*draft) error) (wire.Draft, error) {
	d, err := func() (*draft, error) {
		s.drafts.mu.Lock()
		defer s.drafts.mu.Unlock()
		d, ok := s.drafts.byID[id]
		if !ok {
			return nil, errDraftOver
		}
		if d.view.Step != step || !slices.Contains(states, d.view.State) {
			return nil, wire.Errorf(wire.CodeChanged, "this step is over, for example because it was answered in another window")
		}
		return d, do(d)
	}()
	if err != nil {
		return wire.Draft{}, err
	}
	return s.settled(ctx, d), nil
}

// DeleteDraft gives a draft up. Nothing of it was saved, or the error says so.
func (s *Service) DeleteDraft(id string) error {
	s.drafts.mu.Lock()
	defer s.drafts.mu.Unlock()
	d, ok := s.drafts.byID[id]
	for ok && d.saving {
		changed := d.changed
		s.drafts.mu.Unlock()
		<-changed
		s.drafts.mu.Lock()
		d, ok = s.drafts.byID[id]
	}
	if !ok {
		return errDraftOver
	}
	if d.view.State == wire.DraftDone { // the one who gives it up need not be the one who has seen that
		// It stays until somebody needs the place. If this answer gets lost, the next one must not say that there is nothing.
		d.seen = true
		return wire.Errorf(wire.CodeChanged, "it was too late to give this up: it is saved already")
	}
	s.drop(d)
	return nil
}

// CloseDrafts gives all drafts up, before the engine stops. It returns when none of them can change the store any more.
func (s *Service) CloseDrafts(ctx context.Context) error {
	s.drafts.mu.Lock()
	s.drafts.closed = true
	for _, d := range s.drafts.byID {
		s.drop(d)
	}
	s.drafts.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.drafts.work.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return errors.New("a sign-in did not end in time")
	}
}

// drop ends a draft and forgets it. The caller holds the lock.
func (s *Service) drop(d *draft) {
	delete(s.drafts.byID, d.view.ID)
	d.patience.Stop()
	d.end.Stop()
	d.cancel()
	d.setup.Close()
}

// live notes a sign of life of a draft. The caller holds the lock.
func (s *Service) live(d *draft) {
	d.alive = time.Now()
	d.end.Reset(s.drafts.limits.life)
}

func (s *Service) forget(d *draft) {
	s.drafts.mu.Lock()
	defer s.drafts.mu.Unlock()
	if s.drafts.byID[d.view.ID] == d && time.Since(d.alive) >= s.drafts.limits.life { // else somebody was faster
		s.drop(d)
	}
}

// giveUp lets a draft fail for which nobody has done anything for a while. The browser finds nobody then.
func (s *Service) giveUp(d *draft) {
	s.drafts.mu.Lock()
	defer s.drafts.mu.Unlock()
	if s.drafts.byID[d.view.ID] != d || time.Now().Before(d.until) {
		return // somebody was faster
	}
	if state := d.view.State; state == wire.DraftQuestion || state == wire.DraftSignIn {
		s.fail(d, wire.Errorf(wire.CodeRemoteTimeout, "nobody has answered for %d minutes", int(s.drafts.limits.answer.Minutes())))
	}
}

// run asks the provider in the background. The caller holds the lock.
func (s *Service) run(d *draft, ask func(ctx context.Context) (wire.Draft, error)) {
	s.change(d, wire.Draft{State: wire.DraftWorking})
	s.drafts.work.Go(func() {
		next, err := ask(d.ctx)
		if err == nil && next.State == wire.DraftDone {
			err = s.save(d)
		}
		s.drafts.mu.Lock()
		defer s.drafts.mu.Unlock()
		d.saving = false // not before the draft shows the result, or DeleteDraft could come in between
		switch {
		case d.ctx.Err() != nil: // nobody wants to know any more, but for those who wait already
			d.wake()
		case err != nil:
			s.fail(d, err)
		default:
			if next.State == wire.DraftQuestion || next.State == wire.DraftSignIn {
				next.Step = d.view.Step + 1
			}
			s.change(d, next)
			if next.State == wire.DraftSignIn {
				s.waitForBrowser(d)
			}
		}
	})
}

// waitForBrowser goes on when the browser has brought the answer. No lock is held and no request waits meanwhile, because a
// person can take minutes. The caller holds the lock.
func (s *Service) waitForBrowser(d *draft) {
	ctx, cancel := context.WithCancel(d.ctx)
	waited := make(chan struct{})
	d.stopWait, d.waited = cancel, waited
	s.drafts.work.Go(func() {
		err := d.setup.Wait(ctx)
		close(waited)
		s.drafts.mu.Lock()
		defer s.drafts.mu.Unlock()
		if err == nil && ctx.Err() == nil {
			d.missed = make(chan struct{})
			s.run(d, d.setup.SignedIn)
		}
	})
}

// save puts the connection into the store. If the draft was given up before, it does nothing.
func (s *Service) save(d *draft) error {
	options, err := d.setup.Result()
	if err != nil {
		return err
	}
	if err := s.comesBack(d); err != nil {
		return err
	}
	s.drafts.mu.Lock()
	if err := d.ctx.Err(); err != nil {
		s.drafts.mu.Unlock()
		return err
	}
	d.saving = true
	s.drafts.mu.Unlock()

	// Without the lock: the store can wait for the vault of the system.
	c := d.connection
	if d.again {
		if err = s.replaceSignIn(d, options); err == nil {
			s.signsInAnew(c.ID)
		}
	} else {
		c.ID, c.Options = newID(), options
		err = s.add(&c, false, "")
	}

	s.drafts.mu.Lock()
	defer s.drafts.mu.Unlock()
	if err == nil {
		d.view.Connection = &c.ID
	}
	return err
}

// comesBack waits until a client has looked at a draft after the browser has brought the answer. The page of the service stays
// open if somebody closes the window of filebridge or cancels while the engine cannot be reached, and a click there must not
// count then. A page in the background looks once a minute, and at once when somebody comes back to it.
func (s *Service) comesBack(d *draft) error {
	s.drafts.mu.Lock()
	d.complete = true // whoever comes later saves it with another try
	missed := d.missed
	s.drafts.mu.Unlock()
	if missed == nil {
		return nil
	}
	limit := time.NewTimer(s.drafts.limits.answer)
	defer limit.Stop()
	select {
	case <-missed:
		return nil
	case <-d.ctx.Done():
		return d.ctx.Err()
	case <-limit.C:
		return wire.Errorf(wire.CodeRemoteTimeout, "the service has let you in, but nobody has come back here for %d minutes, so nothing is saved yet; try again to save it",
			int(s.drafts.limits.answer.Minutes()))
	}
}

// replaceSignIn gives the connection of a draft its new sign-in. result is what has changed since the beginning. The sign-in belongs to the
// server and the user of then. A token works only with the client id, or the password, with which it was made, and another window can have
// saved other ones meanwhile. So the sign-in that ends last counts as a whole.
func (s *Service) replaceSignIn(d *draft, result map[string]string) error {
	c := d.connection
	return s.alone(c.ID, func(volumes []string) error {
		s.saving.Lock()
		defer s.saving.Unlock()
		now, err := s.store.Connection(c.ID)
		if err == nil && s.where(now) != s.where(c) {
			err = errLeadsElsewhere
		}
		if err == nil {
			err = s.stillFits(now, d.change)
		}
		if err == nil {
			err = s.free(c.ID, d.change.plan, d.sameFiles, volumes)
		}
		if err != nil {
			return err
		}
		whole := maps.Clone(result)
		signIn, _ := policy.SignInOf(c.Type)
		for name, class := range s.classes(c.Type) {
			// Some services name the server for a token with it, and rclone saves that.
			belongs := name == "client_id" || name == "client_secret" || policy.NamesServer(class, c.Type, name)
			if !signIn.Browser && class == policy.Secret {
				belongs = policy.WrittenBack(c.Type, name) == policy.ByUser
			}
			if _, isNew := result[name]; belongs && !isNew && now.Options[name] != c.Options[name] {
				whole[name] = c.Options[name]
			}
		}
		return s.runtime.Edit(c.ID, nil, func(c *store.Connection) error {
			d.change.endSession(c.Type, c.Options)
			put(c.Options, whole)
			return nil
		})
	})
}

// fail lets a draft wait for another try. The caller holds the lock.
func (s *Service) fail(d *draft, err error) {
	s.change(d, wire.Draft{State: wire.DraftFailed, Error: payload(err)})
}

// change shows clients something new. The caller holds the lock.
func (s *Service) change(d *draft, next wire.Draft) {
	if d.stopWait != nil && next.State != wire.DraftWorking {
		d.stopWait()
	}
	v := &d.view
	v.State, v.Question, v.SignIn, v.Note, v.Error = next.State, next.Question, next.SignIn, next.Note, next.Error
	v.Step = max(v.Step, next.Step)
	d.seen = false
	d.until = time.Now().Add(s.drafts.limits.answer)
	v.ExpiresAt = d.until.UTC()
	d.patience.Reset(s.drafts.limits.answer)
	s.live(d)
	d.wake()
}

func (d *draft) wake() {
	close(d.changed)
	d.changed = make(chan struct{})
}

// settled returns a draft once the provider has answered. If that takes long, the client has to look again.
func (s *Service) settled(ctx context.Context, d *draft) wire.Draft {
	limit := time.NewTimer(s.drafts.limits.settle)
	defer limit.Stop()
	for {
		s.drafts.mu.Lock()
		view, changed := s.look(d), d.changed
		s.drafts.mu.Unlock()
		if view.State != wire.DraftWorking {
			return view
		}
		select {
		case <-changed:
		case <-limit.C:
			return view
		case <-d.ctx.Done():
			return view
		case <-ctx.Done():
			return view
		}
	}
}

// payload is an error as a client sees it. The API filters the secrets.
func payload(err error) *wire.ErrorPayload {
	var known *wire.Error
	if !errors.As(err, &known) {
		return &wire.ErrorPayload{Code: wire.CodeInternal, Message: "something went wrong inside of filebridge"}
	}
	return &wire.ErrorPayload{Code: known.Code, Message: known.Message, Retryable: known.Code.Retryable(), Details: known.Details}
}
