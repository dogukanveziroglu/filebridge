package rcl

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/way"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// signInWait is how long a request about a sign-in waits for news of the server.
	signInWait = 2 * time.Second
	// signInKept is how long the end of one is known, for a window that was not looking.
	signInKept = 5 * time.Minute
	// longestAnswer is that of one answer, in bytes. OpenSSH takes 1,024 for a password.
	longestAnswer = 1024
)

// signIns are those with a person, by their ids. There is one for a connection at a time, however many windows look at it.
type signIns struct {
	mu  sync.Mutex
	all map[string]*signIn
}

// signIn is a sign-in to an SSH server at which somebody is there who can answer, and before that to those on the way there.
type signIn struct {
	id   string
	of   store.Connection
	at   *opening // has the ways, the one that is being opened last
	stop context.CancelFunc
	done chan struct{} // closed when the rest is set
	err  error
	end  time.Time
}

// SignIn begins a sign-in, or returns the one that is on its way. The caller has a person who has just asked for it.
func (r *Runtime) SignIn(ctx context.Context, id string) (wire.ServerSignIn, error) {
	c, err := r.store.Connection(id)
	if err != nil {
		return wire.ServerSignIn{}, err
	}
	if c.Type != "sftp" && c.Type != onlyAWay {
		return wire.ServerSignIn{}, wire.Errorf(wire.CodeNotSupported, "only SSH servers ask questions at the sign-in, and %q is none", c.Label)
	}
	r.signIns.mu.Lock()
	var s *signIn
	for key, other := range r.signIns.all {
		if !other.isOver() {
			if other.of.ID == id {
				s = other
			}
		} else if time.Since(other.end) > signInKept {
			delete(r.signIns.all, key)
		}
	}
	if s == nil {
		s = &signIn{id: "s_" + strings.ToLower(rand.Text()), of: c, at: &opening{id: id}, done: make(chan struct{})}
		var running context.Context
		running, s.stop = context.WithCancel(way.WithPerson(r.running))
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			r.signIns.mu.Unlock()
			s.stop()
			return wire.ServerSignIn{}, errStopping
		}
		r.work.Go(func() { r.runSignIn(running, s) })
		r.mu.Unlock()
		if r.signIns.all == nil {
			r.signIns.all = map[string]*signIn{}
		}
		r.signIns.all[s.id] = s
	}
	r.signIns.mu.Unlock()
	return r.news(ctx, s, 0), nil
}

func (r *Runtime) runSignIn(ctx context.Context, s *signIn) {
	defer s.stop()
	err := runJob(ctx, "", func(ctx context.Context) error {
		_, _, err := r.signInOver(ctx, s.at, s.of.ID)
		return err
	})
	// The way stays open for a while after this, and the backend that comes next takes it.
	defer s.at.releaseWays()
	switch {
	case err != nil && ctx.Err() != nil && r.running.Err() == nil: // another window still shows it, and the server is not to blame
		err = wire.Errorf(wire.CodeChanged, "this sign-in was ended in another window")
	case err != nil:
		err = r.Clean(notAbout(asTarget(err, s.of.ID), s.of.ID))
	}
	s.err, s.end = err, time.Now()
	close(s.done)
}

// signedIn tells everybody that a person has signed in to a server.
func (r *Runtime) signedIn(id string) {
	if r.SignedIn != nil {
		r.SignedIn(id)
	}
}

func (s *signIn) isOver() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (r *Runtime) signInOf(id string) (*signIn, error) {
	r.signIns.mu.Lock()
	defer r.signIns.mu.Unlock()
	s := r.signIns.all[id]
	if s == nil {
		return nil, wire.Errorf(wire.CodeNotFound, "this sign-in is over")
	}
	return s, nil
}

// SignInNow returns how far a sign-in is.
func (r *Runtime) SignInNow(ctx context.Context, id string) (wire.ServerSignIn, error) {
	s, err := r.signInOf(id)
	if err != nil {
		return wire.ServerSignIn{}, err
	}
	return r.news(ctx, s, 0), nil
}

// AnswerSignIn sends answers to the server that has asked the question with this step, and returns how far the sign-in is then. Nobody keeps
// them, and no error repeats them.
func (r *Runtime) AnswerSignIn(ctx context.Context, id string, a wire.SignInAnswer) (wire.ServerSignIn, error) {
	s, err := r.signInOf(id)
	if err != nil {
		return wire.ServerSignIn{}, err
	}
	for _, answer := range a.Answers {
		if len(answer) > longestAnswer || strings.ContainsAny(answer, "\r\n\x00") || !utf8.ValidString(answer) {
			return wire.ServerSignIn{}, wire.Errorf(wire.CodeBadRequest, "an answer is one line with up to %d bytes", longestAnswer).WithField("answers")
		}
	}
	over := s.now()
	if over == nil || over.Answer(a.Step, asTyped(a.Answers)) != nil {
		return wire.ServerSignIn{}, wire.Errorf(wire.CodeChanged, "this question is over: it was answered in another window, or the server has not waited any longer")
	}
	return r.news(ctx, s, a.Step), nil
}

// asTyped returns answers without the spaces that come along when somebody copies a code. In everything else they can belong to it.
func asTyped(answers []string) []string {
	answers = slices.Clone(answers)
	for i, answer := range answers {
		if code := strings.TrimSpace(answer); code != "" && strings.Trim(code, "0123456789") == "" {
			answers[i] = code
		}
	}
	return answers
}

// EndSignIn is for a person who does not want to answer. The server gets nothing more.
func (r *Runtime) EndSignIn(id string) error {
	s, err := r.signInOf(id)
	if err != nil {
		return err
	}
	s.stop()
	return nil
}

// now returns the way to the server that the sign-in is at.
func (s *signIn) now() *way.Way {
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	if len(s.at.ways) == 0 {
		return nil
	}
	return s.at.ways[len(s.at.ways)-1]
}

// news waits a moment for something that a person has to know: a question with another step than the one that was just answered, or the end.
func (r *Runtime) news(ctx context.Context, s *signIn, answered int64) wire.ServerSignIn {
	late := time.NewTimer(signInWait)
	defer late.Stop()
	soon := time.NewTicker(100 * time.Millisecond) // nobody says when the next server on the way has its turn
	defer soon.Stop()
	for {
		view, turned := r.viewOf(s)
		if view.State != wire.SignInWorking && (view.State != wire.SignInAsks || view.Step != answered) {
			return view
		}
		select {
		case <-turned:
		case <-soon.C:
		case <-s.done:
		case <-late.C:
			return view
		case <-ctx.Done():
			return view
		}
	}
}

func (r *Runtime) viewOf(s *signIn) (view wire.ServerSignIn, turned <-chan struct{}) {
	view = wire.ServerSignIn{ID: s.id, Connection: s.of.ID, State: wire.SignInWorking, Questions: []wire.SignInQuestion{}}
	clean := func(text string) string { return wire.Shorten(r.redactor.String(text)) } // in this order, see Shorten
	over := s.now()
	if over != nil {
		view.Server = &wire.Hop{Connection: over.ID, Label: over.Label(), Address: over.Address}
	}
	if s.isOver() {
		view.State = wire.SignInDone
		if s.err != nil {
			view.State = wire.SignInFailed
			var known *wire.Error
			if errors.As(s.err, &known) {
				view.Error = &wire.ErrorPayload{Code: known.Code, Message: known.Message, Retryable: known.Code.Retryable(), Details: known.Details}
			}
		}
		return view, nil
	}
	if over == nil {
		return view, nil
	}
	talk, turned := over.Talk()
	view.Said = clean(talk.Notes)
	if q := talk.Question; q != nil {
		view.State, view.Step, view.Title, view.Text = wire.SignInAsks, q.Step, clean(q.Name), clean(q.Instruction)
		until := q.Until.UTC().Truncate(time.Second)
		view.ExpiresAt = &until
		for _, p := range q.Prompts {
			view.Questions = append(view.Questions, wire.SignInQuestion{Text: clean(p.Text), Echo: p.Echo})
		}
	}
	return view, turned
}
