package main

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeDrafts has one draft, which goes through the steps that a test wants. Without steps, the provider asks nothing, and
// the connection is saved at once.
type fakeDrafts struct {
	create func(context.Context, wire.NewConnection) (wire.Connection, error)

	mu      sync.Mutex
	steps   []wire.Draft // a step that is working is over when somebody has looked at it
	at      int
	begun   *wire.NewDraft
	given   []string         // the answers and addresses that were taken, and "retry"
	refuse  map[string]error // for answers and addresses, once
	hurry   bool             // the next answer comes too late, because the step is over
	deleted bool
	saved   bool  // the draft is done
	noEnd   error // the answer when a client gives the draft up, if set
	looks   int
}

func question(name string, kind wire.QuestionKind, preset string, choices ...string) wire.Draft {
	q := &wire.Question{Name: name, Kind: kind, Title: "Title of " + name, Help: "Help for " + name, Default: preset, Required: true}
	for _, c := range choices {
		q.Choices = append(q.Choices, wire.Choice{Value: c, Help: "The " + c + "\nMore about " + c})
	}
	q.OnlyChoices = kind == wire.QuestionChoice
	return wire.Draft{State: wire.DraftQuestion, Question: q}
}

func secretQuestion(name string) wire.Draft {
	d := question(name, wire.QuestionText, "")
	d.Question.Secret = true
	return d
}

const (
	signInPage = "https://login.example/authorize?state=" + signInState + "&x=1"
	// signInState must not be where other users can see it.
	signInState = "0123456789abcdef"
	signInEnd   = "http://localhost:53682/"
	lastAddress = signInEnd + "?code=abc&state=" + signInState
)

func signInStep() wire.Draft {
	return wire.Draft{State: wire.DraftSignIn, SignIn: &wire.SignIn{URL: signInPage, Host: "login.example", ReturnsTo: signInEnd}}
}

func failedStep(code wire.Code, message string) wire.Draft {
	return wire.Draft{State: wire.DraftFailed, Error: &wire.ErrorPayload{Code: code, Message: message}}
}

var (
	working = wire.Draft{State: wire.DraftWorking}
	done    = wire.Draft{State: wire.DraftDone}
)

// now returns the draft. The caller has locked f.
func (f *fakeDrafts) now() (wire.Draft, error) {
	if f.begun == nil || f.deleted {
		return wire.Draft{}, wire.Errorf(wire.CodeNotFound, "the draft is gone")
	}
	d := f.steps[f.at]
	if f.saved {
		d = done
	}
	d.ID, d.Step, d.Type, d.Label = "d_1", f.at+1, f.begun.Type, f.begun.Label
	d.ExpiresAt = time.Now().Add(15 * time.Minute)
	if d.State == wire.DraftDone {
		id := f.begun.Connection
		if id == "" {
			id = "c_new"
		}
		d.Connection = &id
	}
	return d, nil
}

func (f *fakeDrafts) CreateDraft(ctx context.Context, n wire.NewDraft) (wire.Draft, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begun = &n
	if f.steps == nil {
		if _, err := f.create(ctx, wire.NewConnection{Label: n.Label, Type: n.Type, Root: n.Root, Start: n.Start, Options: n.Options}); err != nil {
			f.begun = nil
			return wire.Draft{}, err
		}
		f.steps = []wire.Draft{done}
		defer func() { f.steps = nil }()
	}
	return f.now()
}

func (f *fakeDrafts) Draft(string) (wire.Draft, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looks++
	d, err := f.now()
	if d.State == wire.DraftWorking {
		f.at++
	}
	return d, err
}

// goOn ends the step, as a browser does when it comes back.
func (f *fakeDrafts) goOn() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at++
}

// take ends a step of this kind with what a client has sent.
func (f *fakeDrafts) take(state wire.DraftState, step int, what string) (wire.Draft, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hurry {
		f.hurry = false
		f.at++
	}
	if d, err := f.now(); err != nil || d.State != state || d.Step != step {
		return d, wire.Errorf(wire.CodeChanged, "the step is over")
	}
	if err := f.refuse[what]; err != nil {
		delete(f.refuse, what)
		return wire.Draft{}, err
	}
	f.given = append(f.given, what)
	f.at++
	return f.now()
}

func (f *fakeDrafts) AnswerDraft(_ context.Context, _ string, a wire.DraftAnswer) (wire.Draft, error) {
	return f.take(wire.DraftQuestion, a.Step, a.Answer)
}

func (f *fakeDrafts) PasteAddress(_ context.Context, _ string, a wire.DraftAddress) (wire.Draft, error) {
	if !strings.HasPrefix(a.Address, signInEnd+"?") {
		return wire.Draft{}, wire.Errorf(wire.CodeBadRequest, "this is not the address of this sign-in").WithField("address")
	}
	return f.take(wire.DraftSignIn, a.Step, a.Address)
}

func (f *fakeDrafts) RetryDraft(_ context.Context, _ string, a wire.DraftStep) (wire.Draft, error) {
	return f.take(wire.DraftFailed, a.Step, "retry")
}

func (f *fakeDrafts) DeleteDraft(string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, err := f.now()
	if d.State == wire.DraftDone {
		return wire.Errorf(wire.CodeChanged, "it is saved already")
	}
	f.deleted = true
	return cmp.Or(f.noEnd, err)
}

// answers returns what the draft has got so far, and whether it was given up.
func (f *fakeDrafts) answers() (given []string, deleted bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.given), f.deleted
}

// options are those of a saved connection, by pairs of a name and a value.
func options(pairs ...string) map[string]wire.OptionValue {
	all := map[string]wire.OptionValue{}
	for pair := range slices.Chunk(pairs, 2) {
		all[pair[0]] = wire.OptionValue{Value: pair[1]}
	}
	return all
}
