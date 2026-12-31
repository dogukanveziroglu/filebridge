package way

import (
	"context"
	"slices"
	"time"
)

// This file is about a sign-in at which the server wants something that only a person has. The sign-in waits for the answer, and the program
// goes on: whoever has started it looks at Talk, and whoever has no person at hand has heard at once that one is needed.

// Talk is what a server has said at a sign-in that is on its way.
type Talk struct {
	IsOpen   bool      // the sign-in has not ended
	Question *Question // the one that waits for an answer, or nil
	Notes    string    // what the server has said last without a question
}

// Talk returns that, and a channel that is closed when it can be another one.
func (w *Way) Talk() (Talk, <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := Talk{IsOpen: w.attempt != nil}
	if a := w.attempt; a != nil {
		t.Notes = a.notes
		if a.question != nil {
			q := *a.question
			q.Prompts = slices.Clone(q.Prompts)
			t.Question = &q
		}
	}
	return t, w.turned
}

// turn tells those who look at Talk. The caller holds Way.mu.
func (w *Way) turn() {
	close(w.turned)
	w.turned = make(chan struct{})
}

// Answer answers the question with the number step, and no other one. The answers go to the server and nowhere else.
func (w *Way) Answer(step int64, answers []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	a := w.attempt
	if a == nil || a.question == nil || a.question.Step != step || len(answers) != len(a.question.Prompts) {
		return ErrOver
	}
	a.question = nil
	a.answers <- answers // it has room for one, and there is a new one for each question
	w.turn()
	return nil
}

// endQuestion ends a sign-in that waits for a person, or that one has begun.
func (w *Way) endQuestion(cause error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if a := w.attempt; a != nil && (a.hasWanted || a.persons > 0) {
		a.stop(cause)
	}
}

// leaves is for a person who does not wait for the sign-in any more. The last one takes the question along: nobody would see it.
func (w *Way) leaves(a *attempt) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if a.persons--; a.persons > 0 {
		return
	}
	if a.hasWanted || w.isAsking { // or the server would still get the password, and could ring a phone, although nobody wants that any more
		a.stop(errNo) // without an effect if it has ended
	} else if a.isClaimed {
		a.isClaimed, a.claimed = false, make(chan struct{})
	}
}

// needsPerson is the error for whoever has nobody at hand. The caller holds Way.mu.
func (w *Way) needsPerson() error {
	return &Error{Server: w.Server, Kind: Asks, About: w.ID, Asked: w.asked, Err: ErrAsks}
}

// wants notes that the server wants something of a person.
func (w *Way) wants(a *attempt, asked string) {
	w.mu.Lock()
	isNews := !w.isAsking
	w.isAsking, w.asked = true, asked
	if !a.hasWanted {
		a.hasWanted = true
		close(a.wanted)
	}
	w.turn()
	w.mu.Unlock()
	if isNews && w.Wants != nil {
		w.Wants(true)
	}
}

// asksNobody notes that a sign-in has come to its end without a person, so the next one can do that too.
func (w *Way) asksNobody() {
	w.mu.Lock()
	isNews := w.isAsking
	w.isAsking, w.asked = false, ""
	w.mu.Unlock()
	if isNews && w.Wants != nil {
		w.Wants(false)
	}
}

// conversation is how the login of an attempt reaches people. over ends when the server has gone.
func (w *Way) conversation(t *trial, a *attempt, over context.Context) conversation {
	w.mu.Lock()
	defer w.mu.Unlock()
	return conversation{
		// With a person there, what the server says counts, and not what it has done before.
		isKnown:   w.isAsking || a.persons > 0,
		hasAsked:  w.isAsking,
		hasPerson: func() bool { w.mu.Lock(); defer w.mu.Unlock(); return a.persons > 0 },
		ask:       func(q Question, asked string) ([]string, error) { return w.ask(t, a, over, q, asked) },
		say: func(text string) {
			w.mu.Lock()
			defer w.mu.Unlock()
			a.notes = text
			w.turn()
			if a.persons > 0 { // the server can wait for them elsewhere, also if nobody here understands its words
				t.givesTime(w.ways.limits.Person)
			}
		},
		// Somebody has to do something elsewhere, and the server waits for that.
		waits: func() {
			w.wants(a, "")
			t.givesTime(w.ways.limits.Person)
		},
		givesTime: func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if a.persons > 0 {
				t.givesTime(w.ways.limits.Person)
			}
		},
	}
}

// ask waits for the answer of a person, and stops the clock of the server meanwhile. After it, the server gets more time than usual.
func (w *Way) ask(t *trial, a *attempt, over context.Context, q Question, asked string) ([]string, error) {
	limits := w.ways.limits
	t.server.Stop()
	defer t.givesTime(limits.Person)
	answers := make(chan []string, 1)
	q.Step, q.Until = w.ways.steps.Add(1), time.Now().Add(limits.Person)
	w.mu.Lock()
	a.question, a.answers = &q, answers
	claimed := a.claimed
	w.mu.Unlock()
	w.wants(a, asked)
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if a.question == &q {
			a.question = nil
			w.turn()
		}
	}()
	late, unclaimed := time.NewTimer(limits.Person), time.NewTimer(limits.Unclaimed)
	defer late.Stop()
	defer unclaimed.Stop()
	nobody := unclaimed.C
	for {
		select {
		case got := <-answers:
			return got, nil
		case <-claimed:
			nobody, claimed = nil, nil
		case <-nobody:
			return nil, ErrAsks
		case <-late.C:
			return nil, errLate
		case <-t.ctx.Done():
			return nil, context.Cause(t.ctx)
		case <-over.Done():
			return nil, errLeft
		}
	}
}
