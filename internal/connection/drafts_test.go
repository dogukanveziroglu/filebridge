package connection

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeSetup is a provider that a test plays. Each of its calls returns what the test has put into next.
type fakeSetup struct {
	next     chan any // a wire.Draft or an error; the calls wait for it
	browser  chan struct{}
	options  map[string]string
	checkErr error
	waitEnds chan struct{} // if set, a wait for the browser that was given up ends only when it is closed
	deaf     bool          // it answers also after the draft was given up

	mu     sync.Mutex
	calls  []string
	closed int
}

func (s *fakeSetup) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

func (s *fakeSetup) called() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := strings.Join(s.calls, ", ")
	s.calls = nil
	return calls
}

func (s *fakeSetup) come(ctx context.Context, call string) (wire.Draft, error) {
	s.record(call)
	if s.deaf {
		ctx = context.WithoutCancel(ctx)
	}
	select {
	case next := <-s.next:
		if err, isErr := next.(error); isErr {
			return wire.Draft{}, err
		}
		return next.(wire.Draft), nil
	case <-ctx.Done():
		return wire.Draft{}, wire.Errorf(wire.CodeRemoteTimeout, "ended")
	}
}

func (s *fakeSetup) Begin(ctx context.Context) (wire.Draft, error) { return s.come(ctx, "begin") }
func (s *fakeSetup) Check(string) error                            { return s.checkErr }
func (s *fakeSetup) Answer(ctx context.Context, answer string) (wire.Draft, error) {
	return s.come(ctx, "answer "+answer)
}
func (s *fakeSetup) Again(ctx context.Context) (wire.Draft, error) { return s.come(ctx, "again") }
func (s *fakeSetup) Paste(address string) error {
	if s.checkErr == nil {
		s.browser <- struct{}{}
	}
	return s.checkErr
}
func (s *fakeSetup) Wait(ctx context.Context) error {
	select {
	case <-s.browser:
		return nil
	case <-ctx.Done():
		if s.waitEnds != nil {
			<-s.waitEnds
		}
		s.record("wait ended")
		return ctx.Err()
	}
}
func (s *fakeSetup) SignedIn(ctx context.Context) (wire.Draft, error) {
	return s.come(ctx, "signed in")
}
func (s *fakeSetup) Result() (map[string]string, error) { return s.options, nil }
func (s *fakeSetup) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed++
}

var (
	aQuestion = wire.Draft{State: wire.DraftQuestion, Question: &wire.Question{Name: "config_type"}, Note: "a note"}
	aSignIn   = wire.Draft{State: wire.DraftSignIn, SignIn: &wire.SignIn{URL: "https://login.example/x"}}
	theEnd    = wire.Draft{State: wire.DraftDone}
)

// draftTest runs a test in a world where the time jumps when everybody waits.
func draftTest(t *testing.T, test func(t *testing.T, s *Service, f *fake, p *fakeSetup)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s, f := newService()
		p := &fakeSetup{next: make(chan any, 10), browser: make(chan struct{}, 1), options: map[string]string{"token": "new"}}
		f.setup = func(store.Connection, bool) (Setup, error) { return p, nil }
		test(t, s, f, p)
		if err := s.CloseDrafts(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

func newDraft(t *testing.T, s *Service) wire.Draft {
	t.Helper()
	d, err := s.CreateDraft(t.Context(), wire.NewDraft{Label: " Work ", Type: "test", Root: "/srv", Options: map[string]string{"user": "me"}})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func wantState(t *testing.T, d wire.Draft, err error, state wire.DraftState, step int) {
	t.Helper()
	if err != nil || d.State != state || d.Step != step {
		t.Fatalf("got %+v, %v; want %s at step %d", d, err, state, step)
	}
	if (d.Question != nil) != (state == wire.DraftQuestion) || (d.SignIn != nil) != (state == wire.DraftSignIn) || (d.Error != nil) != (state == wire.DraftFailed) {
		t.Fatalf("%+v does not fit its state", d)
	}
}

// look looks at a draft once, and waits until that has had its effect.
func look(t *testing.T, s *Service, id string, state wire.DraftState) {
	t.Helper()
	if d, err := s.Draft(id); err != nil || d.State != state {
		t.Fatalf("got %+v, %v; want %s", d, err, state)
	}
	synctest.Wait()
}

func TestDraft(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		var asked store.Connection
		f.setup = func(c store.Connection, again bool) (Setup, error) {
			if asked = c; again {
				t.Error("a new connection signs in again")
			}
			return p, nil
		}
		p.next <- aQuestion
		d := newDraft(t, s)
		wantState(t, d, nil, wire.DraftQuestion, 1)
		if !strings.HasPrefix(d.ID, "d_") || len(d.ID) < 20 || d.Label != "Work" || d.Type != "test" || d.Connection != nil || d.Note != "a note" ||
			d.ExpiresAt.Sub(time.Now()) != 15*time.Minute {
			t.Errorf("%+v", d)
		}
		if asked.Root != "/srv" || asked.Options["user"] != "me" || asked.Label != "Work" {
			t.Errorf("the provider got %+v", asked)
		}

		p.next <- aSignIn
		d, err := s.AnswerDraft(t.Context(), d.ID, wire.DraftAnswer{Step: 1, Answer: "x"})
		wantState(t, d, err, wire.DraftSignIn, 2)
		if d.Note != "" {
			t.Errorf("the note stays: %q", d.Note)
		}
		wantNothingStored(t, s, f)

		// Nobody waits for the person: neither a lock nor a request.
		time.Sleep(14 * time.Minute)
		if d, err = s.Draft(d.ID); err != nil || d.State != wire.DraftSignIn {
			t.Fatalf("%+v, %v", d, err)
		}
		p.browser <- struct{}{}
		synctest.Wait()
		d, err = s.Draft(d.ID)
		wantState(t, d, err, wire.DraftWorking, 2)
		p.next <- theEnd
		synctest.Wait()
		d, err = s.Draft(d.ID)
		wantState(t, d, err, wire.DraftDone, 2)
		if d.Connection == nil {
			t.Fatal("the draft does not say which connection it has made")
		}
		c, err := f.Store.Connection(*d.Connection)
		if err != nil || c.Label != "Work" || c.Root != "/srv" || c.Type != "test" || !reflect.DeepEqual(c.Options, p.options) || c.CreatedAt.IsZero() {
			t.Errorf("stored %+v, %v", c, err)
		}
		if calls := p.called(); calls != "begin, answer x, signed in" {
			t.Errorf("calls: %s", calls)
		}
		wantCalls(t, f, "validate", "add")
		// Another window can have seen that it is done, and not the one that gives it up.
		// And the answer can get lost, so the next one is the same.
		for range 2 {
			wantCode(t, s.DeleteDraft(d.ID), wire.CodeChanged)
		}
		time.Sleep(time.Hour + time.Second)
		if _, err := s.Draft(d.ID); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("after its end: %v", err)
		}
	})
}

func TestDraftWithoutQuestions(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		p.next <- theEnd
		d := newDraft(t, s)
		wantState(t, d, nil, wire.DraftDone, 0)
		if _, err := f.Store.Connection(*d.Connection); err != nil {
			t.Error(err)
		}
	})
}

func TestDraftRefusals(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		p.next <- aQuestion
		d := newDraft(t, s)
		answer := func(id string, step int) error {
			_, err := s.AnswerDraft(t.Context(), id, wire.DraftAnswer{Step: step, Answer: "x"})
			return err
		}
		wantCode(t, answer("d_other", 1), wire.CodeNotFound)
		wantCode(t, answer(d.ID, 0), wire.CodeChanged)
		wantCode(t, answer(d.ID, 2), wire.CodeChanged)
		_, err := s.PasteAddress(t.Context(), d.ID, wire.DraftAddress{Step: 1, Address: "x"})
		wantCode(t, err, wire.CodeChanged) // there is a question, and no sign-in
		p.checkErr = wire.Errorf(wire.CodeOptionInvalid, "wrong")
		wantCode(t, answer(d.ID, 1), wire.CodeOptionInvalid)
		p.checkErr = nil
		now, err := s.Draft(d.ID)
		wantState(t, now, err, wire.DraftQuestion, 1) // a wrong answer changes nothing

		// While the provider is asked, there is nothing to answer. A request does not wait for it.
		start := time.Now()
		now, err = s.AnswerDraft(t.Context(), d.ID, wire.DraftAnswer{Step: 1, Answer: "x"})
		wantState(t, now, err, wire.DraftWorking, 1)
		if waited := time.Since(start); waited > 5*time.Second {
			t.Errorf("the request has waited %v", waited)
		}
		wantCode(t, answer(d.ID, 1), wire.CodeChanged)
		_, err = s.RetryDraft(t.Context(), d.ID, wire.DraftStep{Step: 1})
		wantCode(t, err, wire.CodeChanged)

		p.next <- aSignIn
		synctest.Wait()
		p.checkErr = wire.Errorf(wire.CodeBadRequest, "wrong")
		_, err = s.PasteAddress(t.Context(), d.ID, wire.DraftAddress{Step: 2, Address: "x"})
		wantCode(t, err, wire.CodeBadRequest)
		now, err = s.Draft(d.ID)
		wantState(t, now, err, wire.DraftSignIn, 2) // it goes on waiting
		p.checkErr = nil
		p.next <- aQuestion
		now, err = s.PasteAddress(t.Context(), d.ID, wire.DraftAddress{Step: 2, Address: "x"})
		wantState(t, now, err, wire.DraftQuestion, 3)
		wantNothingStored(t, s, f)

		for name, n := range map[string]wire.NewDraft{
			"no label":              {Type: "test"},
			"another value as well": {Connection: "c_1", Label: "x"},
			"this computer":         {Connection: "local"},
		} {
			if _, err := s.CreateDraft(t.Context(), n); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("%s: %v", name, err)
			}
		}
		_, err = s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_unknown"})
		wantCode(t, err, wire.CodeNotFound)
		f.storeErr = wire.Errorf(wire.CodeStoreLocked, "x") // before a code is used up for nothing
		_, err = s.CreateDraft(t.Context(), wire.NewDraft{Label: "x", Type: "test"})
		wantCode(t, err, wire.CodeStoreLocked)
		f.storeErr, f.validateErr = nil, wire.Errorf(wire.CodeOptionDenied, "x")
		_, err = s.CreateDraft(t.Context(), wire.NewDraft{Label: "x", Type: "test"})
		wantCode(t, err, wire.CodeOptionDenied)
	})
}

func TestDraftFails(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		p.next <- aQuestion
		d := newDraft(t, s)
		p.next <- wire.Errorf(wire.CodeRemoteUnreachable, "no way there").WithField("x")
		d, err := s.AnswerDraft(t.Context(), d.ID, wire.DraftAnswer{Step: 1, Answer: "x"})
		wantState(t, d, err, wire.DraftFailed, 1)
		if want := (&wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "no way there", Retryable: true, Details: &wire.Details{Field: "x"}}); !reflect.DeepEqual(d.Error, want) {
			t.Errorf("%+v", d.Error)
		}
		p.next <- aSignIn
		d, err = s.RetryDraft(t.Context(), d.ID, wire.DraftStep{Step: 1})
		wantState(t, d, err, wire.DraftSignIn, 2)
		p.called()

		// A new address: nobody waits for the old one any more.
		p.next <- aSignIn
		d, err = s.RetryDraft(t.Context(), d.ID, wire.DraftStep{Step: 2})
		wantState(t, d, err, wire.DraftSignIn, 3)
		synctest.Wait()
		if calls := p.called(); !strings.Contains(calls, "wait ended") {
			t.Errorf("calls: %s", calls)
		}

		// Nobody comes.
		time.Sleep(16 * time.Minute)
		synctest.Wait()
		d, err = s.Draft(d.ID)
		wantState(t, d, err, wire.DraftFailed, 3)
		if d.Error.Code != wire.CodeRemoteTimeout || !strings.Contains(d.Error.Message, "15 minutes") {
			t.Errorf("%+v", d.Error)
		}
		if calls := p.called(); calls != "wait ended" {
			t.Errorf("calls: %s", calls)
		}
		p.next <- aQuestion
		d, err = s.RetryDraft(t.Context(), d.ID, wire.DraftStep{Step: 3})
		wantState(t, d, err, wire.DraftQuestion, 4)

		time.Sleep(76 * time.Minute)
		synctest.Wait()
		_, err = s.Draft(d.ID)
		wantCode(t, err, wire.CodeNotFound)
		if p.closed != 1 {
			t.Errorf("closed %d times", p.closed)
		}
		wantNothingStored(t, s, f)
	})
}

// Whoever opens a new address does not want the old one any more, also while the new one is being made.
func TestOldAnswerDuringRetry(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, _ *fake, p *fakeSetup) {
		p.next <- aSignIn
		d := newDraft(t, s)
		if _, err := s.RetryDraft(t.Context(), d.ID, wire.DraftStep{Step: 1}); err != nil {
			t.Fatal(err)
		}
		p.browser <- struct{}{}
		synctest.Wait()
		if calls := p.called(); strings.Contains(calls, "signed in") {
			t.Errorf("calls: %s", calls)
		}
	})
}

// The end of the old wait closes the sign-in that is there, and that must not be the new one.
func TestNewAddressWaitsForTheOldOne(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, _ *fake, p *fakeSetup) {
		p.waitEnds = make(chan struct{})
		end := sync.OnceFunc(func() { close(p.waitEnds) })
		defer end()
		p.next <- aSignIn
		d := newDraft(t, s)
		p.called()
		p.next <- aSignIn
		d, err := s.RetryDraft(t.Context(), d.ID, wire.DraftStep{Step: 1})
		wantState(t, d, err, wire.DraftWorking, 1)
		synctest.Wait()
		if calls := p.called(); calls != "" {
			t.Errorf("calls before the old wait has ended: %s", calls)
		}
		end()
		synctest.Wait()
		d, err = s.Draft(d.ID)
		wantState(t, d, err, wire.DraftSignIn, 2)
		if calls := p.called(); calls != "wait ended, again" {
			t.Errorf("calls: %s", calls)
		}
	})
}

// A person who is still there keeps the draft, however long it takes.
func TestDraftLivesWithItsAnswers(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, _ *fake, p *fakeSetup) {
		p.next <- aQuestion
		d := newDraft(t, s)
		for step := range 6 {
			time.Sleep(14 * time.Minute)
			p.next <- aQuestion
			now, err := s.AnswerDraft(t.Context(), d.ID, wire.DraftAnswer{Step: step + 1, Answer: "x"})
			wantState(t, now, err, wire.DraftQuestion, step+2)
		}
	})
}

// A page can stay open at a sign-in that has failed. As long as somebody looks at it now and then, it can be tried again.
func TestDraftLivesWithItsLooks(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		f.addErr = wire.Errorf(wire.CodeRemoteError, "x")
		p.next <- theEnd
		view := newDraft(t, s)
		wantState(t, view, nil, wire.DraftFailed, 0)
		d := s.drafts.byID[view.ID]
		for range 3 {
			time.Sleep(59 * time.Minute)
			look(t, s, view.ID, wire.DraftFailed)
		}
		s.forget(d) // the time was over in the moment in which somebody looked
		look(t, s, view.ID, wire.DraftFailed)
		time.Sleep(61 * time.Minute)
		_, err := s.Draft(view.ID)
		wantCode(t, err, wire.CodeNotFound)
	})
}

// Somebody can set the clock of the computer back while a draft waits. Only the monotonic part of a time does not care about
// that. In the world of synctest no time has one, so this test runs in the real one.
func TestLimitOfADraftWithoutTheClock(t *testing.T) {
	s, f := newService()
	p := &fakeSetup{next: make(chan any, 1), browser: make(chan struct{}, 1)}
	f.setup = func(store.Connection, bool) (Setup, error) { return p, nil }
	p.next <- aSignIn
	view := newDraft(t, s)
	s.drafts.mu.Lock()
	until := s.drafts.byID[view.ID].until
	s.drafts.mu.Unlock()
	if until == until.Round(0) { // which takes the monotonic part away
		t.Error("the limit depends on the clock of the computer")
	}
	if err := s.CloseDrafts(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestDraftIsNotSaved(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		f.addErr = wire.Errorf(wire.CodeStoreSaveFailed, "disk full")
		p.next <- theEnd
		d := newDraft(t, s)
		wantState(t, d, nil, wire.DraftFailed, 0)
		if d.Error.Code != wire.CodeStoreSaveFailed || d.Connection != nil {
			t.Errorf("%+v", d)
		}
		// The code and the sign-in are used up, so only the saving is tried again.
		f.addErr = nil
		p.called()
		d, err := s.RetryDraft(t.Context(), d.ID, wire.DraftStep{})
		wantState(t, d, err, wire.DraftDone, 0)
		if calls := p.called(); calls != "" {
			t.Errorf("the provider was asked again: %s", calls)
		}

		f.addErr = errors.New("a text for nobody")
		p.next <- theEnd
		if d := newDraft(t, s); d.Error == nil || d.Error.Code != wire.CodeInternal || strings.Contains(d.Error.Message, "nobody") {
			t.Errorf("%+v", d.Error)
		}
	})
}

func TestDraftOfAConnectionThatExists(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		old := map[string]string{"host": "example.org", "token": "old"}
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "Work", Type: "test", Options: old}); err != nil {
			t.Fatal(err)
		}
		f.setup = func(c store.Connection, again bool) (Setup, error) {
			if !again || !reflect.DeepEqual(c.Options, old) {
				t.Errorf("the provider got %+v, %v", c, again)
			}
			return p, nil
		}
		p.next <- aSignIn
		d, err := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1"})
		wantState(t, d, err, wire.DraftSignIn, 1)
		if d.Connection == nil || *d.Connection != "c_1" || d.Label != "Work" || d.Type != "test" {
			t.Errorf("%+v", d)
		}
		p.browser <- struct{}{}
		p.next <- theEnd
		synctest.Wait()
		look(t, s, d.ID, wire.DraftWorking)
		d, err = s.Draft(d.ID)
		wantState(t, d, err, wire.DraftDone, 1)
		c, _ := f.Store.Connection("c_1")
		if want := map[string]string{"host": "example.org", "token": "new"}; !reflect.DeepEqual(c.Options, want) || *d.Connection != "c_1" {
			t.Errorf("stored %q", c.Options)
		}
		wantCalls(t, f, "replace c_1", "changed c_1") // the transfers that wait go on

		// Somebody has entered something new, such as a password.
		for name, code := range map[string]wire.Code{"pass": wire.CodeBadRequest, "jump": wire.CodeOptionDenied, "none": wire.CodeOptionInvalid} {
			_, err := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: map[string]string{name: "x"}})
			wantCode(t, err, code)
		}
		f.setup = func(store.Connection, bool) (Setup, error) { return p, nil }
		p.next <- theEnd
		_, err = s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: map[string]string{"pass": "typed"}, Where: whereIs(s, "c_1")})
		if err != nil || !reflect.DeepEqual(f.typed, map[string]string{"pass": "typed"}) {
			t.Errorf("the provider got %q, %v", f.typed, err)
		}

		// It was deleted while the user was in the browser.
		f.calls, f.replaceErr = nil, wire.Errorf(wire.CodeNotFound, "gone")
		p.next <- theEnd
		d, err = s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1"})
		wantState(t, d, err, wire.DraftFailed, 0)
		wantCalls(t, f, "replace c_1")
	})
}

// Two windows sign in to one connection, and the one that began first ends last. Its token works only with what it has used
// itself, which must not get lost because it had not changed when it began.
func TestTwoWindowsSignIn(t *testing.T) {
	type options = map[string]string
	for name, test := range map[string]struct {
		typ                        string
		saved, first, second, want options
	}{
		"with another client id": {"dropbox",
			options{"client_id": "old", "client_secret": "old secret", "token": "0", "password": "of the trash"},
			options{"token": "first"}, options{"client_id": "new", "client_secret": "new secret", "token": "second"},
			options{"client_id": "old", "client_secret": "old secret", "token": "first", "password": "of the trash"}},
		"with the first client id": {"dropbox",
			options{"token": "0"},
			options{"token": "first"}, options{"client_id": "new", "client_secret": "new secret", "token": "second"},
			options{"token": "first"}},
		"with another client id in both": {"dropbox",
			options{"client_id": "old", "client_secret": "old secret", "token": "0"},
			options{"client_id": "mine", "client_secret": "", "token": "first"}, options{"client_id": "new", "client_secret": "new secret", "token": "second"},
			options{"client_id": "mine", "token": "first"}},
		"with an account in another region": {"pcloud",
			options{"hostname": "api.pcloud.com", "token": "0"},
			options{"token": "first"}, options{"hostname": "eapi.pcloud.com", "token": "second"},
			options{"hostname": "api.pcloud.com", "token": "first"}},
		"with another password": {"test",
			options{"host": "example.org", "user": "me", "pass": "my password", "token": "0"},
			options{"token": "first"}, options{"pass": "new password", "token": "second"},
			options{"host": "example.org", "user": "me", "pass": "my password", "token": "first"}},
	} {
		t.Run(name, func(t *testing.T) {
			draftTest(t, func(t *testing.T, s *Service, f *fake, first *fakeSetup) {
				if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: test.typ, Options: test.saved}); err != nil {
					t.Fatal(err)
				}
				second := &fakeSetup{next: make(chan any, 10), browser: make(chan struct{}, 1), options: test.second}
				first.options = test.first
				begin := func(p *fakeSetup) string {
					t.Helper()
					f.setup = func(store.Connection, bool) (Setup, error) { return p, nil }
					p.next <- aSignIn
					d, err := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1"})
					wantState(t, d, err, wire.DraftSignIn, 1)
					return d.ID
				}
				one, two := begin(first), begin(second)
				for _, end := range []struct {
					p  *fakeSetup
					id string
				}{{second, two}, {first, one}} {
					end.p.next <- theEnd
					d, err := s.PasteAddress(t.Context(), end.id, wire.DraftAddress{Step: 1, Address: "x"})
					wantState(t, d, err, wire.DraftDone, 1)
				}
				if c, _ := f.Store.Connection("c_1"); !reflect.DeepEqual(c.Options, test.want) {
					t.Errorf("stored %q, want %q", c.Options, test.want)
				}
			})
		})
	}
}

// Somebody closes the window, or cancels while nobody hears it, and the page of the service is still open. A click there counts
// only if they come back.
func TestSignInThatNobodyWantsAnyMore(t *testing.T) {
	begin := func(t *testing.T, s *Service, p *fakeSetup) (id string) {
		t.Helper()
		p.next <- aSignIn
		id = newDraft(t, s).ID
		time.Sleep(time.Second)
		look(t, s, id, wire.DraftSignIn)
		p.next <- theEnd
		p.browser <- struct{}{}
		synctest.Wait()
		if calls := p.called(); calls != "begin, signed in" {
			t.Errorf("calls: %s", calls) // at once, because a code works only for a minute or so
		}
		return id
	}
	wantSaved := func(t *testing.T, f *fake) {
		t.Helper()
		if all, _ := f.Store.Connections(); len(all) != 1 || all[0].Options["token"] != "new" {
			t.Errorf("stored %+v", all)
		}
	}

	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		id := begin(t, s, p)
		time.Sleep(10 * time.Minute)
		wantNothingStored(t, s, f)
		if err := s.DeleteDraft(id); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		wantNothingStored(t, s, f)
	})

	// They come back a bit later, as a page in the background does.
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		id := begin(t, s, p)
		time.Sleep(10 * time.Minute)
		look(t, s, id, wire.DraftWorking)
		wantSaved(t, f)
		look(t, s, id, wire.DraftDone)
	})

	// They come back when the time is over. The service does not have to be asked again.
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		id := begin(t, s, p)
		time.Sleep(16 * time.Minute)
		d, err := s.Draft(id)
		wantState(t, d, err, wire.DraftFailed, 1)
		if d.Error.Code != wire.CodeRemoteTimeout || !strings.Contains(d.Error.Message, "for 15 minutes") {
			t.Errorf("%+v", d.Error)
		}
		wantNothingStored(t, s, f)
		p.called()
		d, err = s.RetryDraft(t.Context(), id, wire.DraftStep{Step: 1})
		wantState(t, d, err, wire.DraftDone, 1)
		wantSaved(t, f)
		if calls := p.called(); calls != "" {
			t.Errorf("calls: %s", calls)
		}
	})

	// They never come back, and somebody else needs the place.
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		id := begin(t, s, p)
		for range maxDrafts - 1 {
			p.next <- aQuestion
			newDraft(t, s)
		}
		_, err := s.CreateDraft(t.Context(), wire.NewDraft{Label: "x", Type: "test"})
		wantCode(t, err, wire.CodeInUse)
		time.Sleep(4 * time.Minute)
		p.next <- aQuestion
		newDraft(t, s)
		_, err = s.Draft(id)
		wantCode(t, err, wire.CodeNotFound)
		wantNothingStored(t, s, f)
	})
}

func TestTooManyDrafts(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, _ *fake, p *fakeSetup) {
		var ids []string
		for range maxDrafts {
			p.next <- aQuestion
			ids = append(ids, newDraft(t, s).ID)
		}
		_, err := s.CreateDraft(t.Context(), wire.NewDraft{Label: "x", Type: "test"})
		if e := wantCode(t, err, wire.CodeInUse); !strings.Contains(e.Message, "after 15 minutes") {
			t.Errorf("the text does not say what helps if the windows are gone: %s", e.Message)
		}
		if p.closed != 1 {
			t.Error("the setup of the refused draft stays open")
		}
		// One that has failed makes room, because somebody may just have closed the window.
		p.next <- wire.Errorf(wire.CodeRemoteError, "x")
		if _, err := s.AnswerDraft(t.Context(), ids[3], wire.DraftAnswer{Step: 1, Answer: "x"}); err != nil {
			t.Fatal(err)
		}
		p.next <- aQuestion
		newDraft(t, s)
		_, err = s.Draft(ids[3])
		wantCode(t, err, wire.CodeNotFound)
		if _, err := s.Draft(ids[0]); err != nil {
			t.Error(err)
		}
	})
}

// Whoever has closed the window cannot give the draft up any more. The others look at theirs all the time.
func TestForgottenSignInsMakeRoom(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, _ *fake, p *fakeSetup) {
		var ids []string
		for i := range maxDrafts {
			next := aSignIn
			if i == 0 {
				next = aQuestion // a person can think about it for longer, and nobody looks meanwhile
			}
			p.next <- next
			ids = append(ids, newDraft(t, s).ID)
			time.Sleep(time.Second)
		}
		more := func() error {
			t.Helper()
			p.next <- aQuestion
			_, err := s.CreateDraft(t.Context(), wire.NewDraft{Label: "x", Type: "test"})
			if err != nil {
				<-p.next
			}
			return err
		}
		// Nobody looks at 1, 2 and 3 any more, and at 2 for the longest time.
		look := func(all ...int) {
			t.Helper()
			for _, i := range all {
				if _, err := s.Draft(ids[i]); err != nil {
					t.Errorf("draft %d: %v", i, err)
				}
				time.Sleep(time.Second)
			}
		}
		look(3, 1)
		for range 2 {
			time.Sleep(time.Minute) // a page in the background looks that often
			look(4, 5, 6, 7)
		}
		wantCode(t, more(), wire.CodeInUse)
		time.Sleep(time.Minute)
		look(4, 5, 6, 7)
		for _, gone := range []int{2, 3, 1} {
			if err := more(); err != nil {
				t.Fatal(err)
			}
			_, err := s.Draft(ids[gone])
			wantCode(t, err, wire.CodeNotFound)
		}
		wantCode(t, more(), wire.CodeInUse)
		look(0, 4, 5, 6, 7)
	})
}

// The client of a draft that has just ended still has to hear what has become of it.
func TestSeenDraftsMakeRoomFirst(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, _ *fake, p *fakeSetup) {
		p.next <- aSignIn
		done := newDraft(t, s).ID
		p.next <- theEnd
		p.browser <- struct{}{}
		synctest.Wait()
		look(t, s, done, wire.DraftWorking) // it is done after that, and nobody has looked since
		time.Sleep(time.Second)
		p.next <- wire.Errorf(wire.CodeRemoteError, "x")
		failed := newDraft(t, s).ID
		for range maxDrafts - 2 {
			p.next <- aQuestion
			newDraft(t, s)
		}
		for _, gone := range []string{failed, done} {
			p.next <- aQuestion
			newDraft(t, s)
			if _, there := s.drafts.byID[gone]; there {
				t.Errorf("%s is still there; the one that is done is %s", gone, done)
			}
			if _, there := s.drafts.byID[done]; there != (gone == failed) {
				t.Error("the draft that nobody has seen to be done was forgotten first")
			}
		}
	})
}

// The time of a draft can be over in the moment in which somebody answers or gives it up.
func TestGiveUpTooLate(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, _ *fake, p *fakeSetup) {
		p.next <- aQuestion
		id := newDraft(t, s).ID
		d := s.drafts.byID[id]
		s.giveUp(d)
		now, err := s.Draft(id)
		wantState(t, now, err, wire.DraftQuestion, 1)
		if err := s.DeleteDraft(id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(16 * time.Minute)
		s.giveUp(d)
		if d.view.State != wire.DraftQuestion {
			t.Errorf("a draft that is gone goes on: %+v", d.view)
		}
	})
}

func TestDeleteDraft(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		p.next <- aSignIn
		d := newDraft(t, s)
		p.called()
		if err := s.DeleteDraft(d.ID); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if calls := p.called(); calls != "wait ended" || p.closed != 1 {
			t.Errorf("calls: %s, closed %d times", calls, p.closed)
		}
		wantCode(t, s.DeleteDraft(d.ID), wire.CodeNotFound)

		// While the provider is asked.
		p.next <- aQuestion
		d = newDraft(t, s)
		if _, err := s.AnswerDraft(t.Context(), d.ID, wire.DraftAnswer{Step: 1, Answer: "x"}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteDraft(d.ID); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		wantNothingStored(t, s, f)
	})

	// The provider has given what was asked for, and nobody wants it any more.
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		p.deaf = true
		p.next <- aQuestion
		d := newDraft(t, s)
		if _, err := s.AnswerDraft(t.Context(), d.ID, wire.DraftAnswer{Step: 1, Answer: "x"}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteDraft(d.ID); err != nil {
			t.Fatal(err)
		}
		p.next <- theEnd
		synctest.Wait()
		wantNothingStored(t, s, f)
	})

	// Too late: the connection is being saved.
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		saving, goOn := make(chan struct{}), make(chan struct{})
		s.store = &slowAdd{Store: f, saving: saving, goOn: goOn}
		p.next <- theEnd
		d := newDraft(t, s)
		wantState(t, d, nil, wire.DraftWorking, 0)
		<-saving
		deleted := make(chan error, 1)
		go func() { deleted <- s.DeleteDraft(d.ID) }()
		synctest.Wait()
		select {
		case err := <-deleted:
			t.Fatalf("the answer comes before anybody can know it: %v", err)
		default:
		}
		close(goOn)
		wantCode(t, <-deleted, wire.CodeChanged)
		if all, _ := f.Store.Connections(); len(all) != 1 {
			t.Errorf("stored %v", all)
		}
	})
}

// Between the moment in which the connection is saved and the one in which the draft shows it, nobody may hear that nothing was
// saved. A mutex goes from one to the next in the order in which they came, once somebody has waited for more than a millisecond
// and has come too late once.
func TestDeleteDraftAtTheLastMoment(t *testing.T) {
	s, f := newService()
	s.drafts.limits.settle = 0
	saving, goOn := make(chan struct{}), make(chan struct{})
	s.store = &slowAdd{Store: f, saving: saving, goOn: goOn}
	p := &fakeSetup{next: make(chan any, 1), options: map[string]string{"token": "new"}}
	f.setup = func(store.Connection, bool) (Setup, error) { return p, nil }
	p.next <- theEnd
	d := newDraft(t, s)
	<-saving
	s.drafts.mu.Lock()
	close(goOn)
	time.Sleep(20 * time.Millisecond) // the one who saves waits for the lock
	deleted := make(chan error, 1)
	go func() { deleted <- s.DeleteDraft(d.ID) }()
	time.Sleep(20 * time.Millisecond) // and this one behind it
	s.drafts.mu.Unlock()
	s.drafts.mu.Lock()
	time.Sleep(20 * time.Millisecond)
	s.drafts.mu.Unlock()
	wantCode(t, <-deleted, wire.CodeChanged)
}

// slowAdd is a store that waits for the vault of the system.
type slowAdd struct {
	store.Store
	saving, goOn chan struct{}
}

func (s *slowAdd) Add(c store.Connection) error {
	close(s.saving)
	<-s.goOn
	return s.Store.Add(c)
}

func TestCloseDrafts(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		p.next <- aSignIn
		d := newDraft(t, s)
		if err := s.CloseDrafts(t.Context()); err != nil {
			t.Fatal(err)
		}
		if p.closed != 1 || p.called() != "begin, wait ended" {
			t.Error("the sign-in goes on")
		}
		_, err := s.Draft(d.ID)
		wantCode(t, err, wire.CodeNotFound)
		_, err = s.CreateDraft(t.Context(), wire.NewDraft{Label: "x", Type: "test"})
		wantCode(t, err, wire.CodeEngineStopping)
		wantNothingStored(t, s, f)
	})
}
