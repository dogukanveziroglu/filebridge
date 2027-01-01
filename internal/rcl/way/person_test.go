package way

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// asked returns the question that is open at a way.
func asked(t *testing.T, w *Way) (q Question) {
	t.Helper()
	waitFor(t, "a question", func() bool {
		talk, _ := w.Talk()
		if talk.Question != nil {
			q = *talk.Question
		}
		return talk.Question != nil
	})
	return q
}

// signsIn begins a sign-in with a person, and returns how it ends.
func signsIn(w *Way) (end <-chan error, leave context.CancelFunc) {
	ctx, leave := context.WithCancel(WithPerson(context.Background()))
	ended := make(chan error, 1)
	go func() { ended <- w.Open(ctx) }()
	return ended, leave
}

func wantKind(t *testing.T, what string, err error, kind Kind) *Error {
	t.Helper()
	var failed *Error
	if !errors.As(err, &failed) || failed.Kind != kind {
		t.Fatalf("%s: got %v, want kind %d", what, err, kind)
	}
	return failed
}

func TestAnswersOfAPerson(t *testing.T) {
	texts := func(q Question) (texts []string) {
		for _, p := range q.Prompts {
			texts = append(texts, p.Text)
		}
		return texts
	}
	var got [][]string // what the server has got in the rounds of a test
	ask := func(ask testssh.Ask, name, text string, questions ...testssh.Question) []string {
		answers, err := ask(name, text, questions...)
		if err == nil {
			got = append(got, answers)
		}
		return answers
	}
	hidden := func(text string) testssh.Question { return testssh.Question{Text: text} }
	const password = testssh.Password
	for name, test := range map[string]struct {
		interview func(testssh.Ask) error
		after     string
		answers   [][]string // of the person, for each question
		questions [][]string // that the person sees
		want      [][]string
	}{
		"password and code in one round": {
			interview: func(a testssh.Ask) error {
				ask(a, "", "", hidden("First Factor: "), hidden("Second Factor: "))
				return nil
			},
			answers: [][]string{{"481516"}}, questions: [][]string{{"Second Factor:"}}, want: [][]string{{password, "481516"}},
		},
		"several rounds with a title and a text": {
			interview: func(a testssh.Ask) error {
				ask(a, "", "", hidden("Password: "))
				ask(a, "Welcome", "The code is in your mail.", testssh.Question{Text: "Code: ", Echo: true}, hidden("PIN: "))
				ask(a, "", "", hidden("Next code: "))
				return nil
			},
			answers: [][]string{{"1", "2"}, {"3"}}, questions: [][]string{{"Code:", "PIN:"}, {"Next code:"}}, want: [][]string{{password}, {"1", "2"}, {"3"}},
		},
		"the password a second time is for the person": {
			interview: func(a testssh.Ask) error {
				ask(a, "", "", hidden("Password: "))
				ask(a, "", "", hidden("Password: "))
				return nil
			},
			answers: [][]string{{"another"}}, questions: [][]string{{"Password:"}}, want: [][]string{{password}, {"another"}},
		},
		"an empty answer": {
			interview: func(a testssh.Ask) error {
				ask(a, "", "", testssh.Question{Text: "Passcode or option (1-2): ", Echo: true})
				return nil
			},
			after: "password", answers: [][]string{{""}}, questions: [][]string{{"Passcode or option (1-2):"}}, want: [][]string{{""}},
		},
	} {
		got = nil
		ws := newWays(t, nil)
		server, over := start(t, "gate", nil, testssh.Config{Interview: test.interview, After: test.after})
		w := get(t, ws, over)
		end, _ := signsIn(w)
		var seen [][]string
		for _, answers := range test.answers {
			q := asked(t, w)
			seen = append(seen, texts(q))
			if name == "several rounds with a title and a text" && len(seen) == 1 && (q.Name != "Welcome" || q.Instruction != "The code is in your mail." || !q.Prompts[0].Echo || q.Prompts[1].Echo) {
				t.Errorf("%s: %+v", name, q)
			}
			if err := w.Answer(q.Step-1, answers); !errors.Is(err, ErrOver) { // a window that still shows another one
				t.Errorf("%s: an answer to another question: %v", name, err)
			}
			if err := w.Answer(q.Step, answers); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if err := w.Answer(q.Step, answers); !errors.Is(err, ErrOver) { // a second window
				t.Errorf("%s: a second answer: %v", name, err)
			}
		}
		if err := <-end; err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !slices.EqualFunc(seen, test.questions, slices.Equal) || !slices.EqualFunc(got, test.want, slices.Equal) {
			t.Errorf("%s: the person has seen %q, want %q; the server has got %q, want %q", name, seen, test.questions, got, test.want)
		}
		if n := server.WrongPasswords(); n > 0 {
			t.Errorf("%s: %d wrong passwords", name, n)
		}
	}
}

// Whoever has nobody at hand hears at once that a person is needed. The question stays open for a moment, for somebody who comes right after
// that, and nobody else connects to that server until then.
func TestNobodyIsThere(t *testing.T) {
	codes := &testssh.Codes{}
	news := make(chan bool, 4)
	ws := newWays(t, func(l *Limits) { l.Unclaimed = 200 * time.Millisecond })
	server, over := start(t, "gate", nil, testssh.Config{Interview: codes.Interview})
	over.Wants = func(asks bool) { news <- asks }
	w := get(t, ws, over)
	if failed := wantKind(t, "first", w.Open(t.Context()), Asks); failed.Asked != "Verification code:" || !<-news {
		t.Errorf("the question is %q", failed.Asked)
	}
	first := asked(t, w)
	end, _ := signsIn(w) // somebody has come
	time.Sleep(2 * ws.limits.Unclaimed)
	if q := asked(t, w); q.Step != first.Step {
		t.Errorf("the server was asked again: question %d and then %d", first.Step, q.Step)
	}
	wantKind(t, "beside that", w.Open(t.Context()), Asks)
	if err := w.Answer(first.Step, []string{"000000"}); err != nil {
		t.Fatal(err)
	}
	if failed := wantKind(t, "a wrong code", <-end, NoSignIn); !failed.Refused || !failed.Answered {
		t.Errorf("a wrong code: %+v", failed)
	}
	for range 3 {
		wantKind(t, "after the wrong code", w.Open(t.Context()), Asks)
	}
	if n := server.Connections(); n != 1 {
		t.Errorf("%d connections, want 1", n)
	}
	if answers, _ := codes.Seen(); !slices.Equal(answers, []string{"000000"}) {
		t.Errorf("the server got the codes %q", answers)
	}

	other := get(t, ws, func() Server { over.ID, over.Asks = "other", false; return over }())
	wantKind(t, "nobody comes", other.Open(t.Context()), Asks)
	waitFor(t, "the end of the question", func() bool { talk, _ := other.Talk(); return !talk.IsOpen })
	waitFor(t, "the end of the connection", func() bool { return server.OpenConnections() == 0 })
}

// The end of a question: the person says no, the connection is changed, the computer sleeps, the server gives up, and nobody answers in time. The server gets no
// answer then, and the next person is asked again.
func TestEndsOfAQuestion(t *testing.T) {
	for name, end := range map[string]func(ws *Ways, server *testssh.Server, leave func()){
		"no":     func(_ *Ways, _ *testssh.Server, leave func()) { leave() },
		"change": func(ws *Ways, _ *testssh.Server, _ func()) { ws.Forget("gate") },
		"sleep":  func(ws *Ways, _ *testssh.Server, _ func()) { ws.Awake() },
		"server": func(_ *Ways, server *testssh.Server, _ func()) { server.DropConnections() },
		"late":   func(*Ways, *testssh.Server, func()) {},
	} {
		codes := &testssh.Codes{}
		ws := newWays(t, func(l *Limits) {
			if name == "late" {
				l.Person = 300 * time.Millisecond
			}
		})
		server, over := start(t, "gate", nil, testssh.Config{Interview: codes.Interview})
		w := get(t, ws, over)
		ended, leave := signsIn(w)
		q := asked(t, w)
		end(ws, server, leave)
		err := <-ended
		if err == nil {
			t.Fatalf("%s: signed in", name)
		}
		if why := map[string]string{
			"no": "", "change": "the connection was changed or deleted meanwhile", "sleep": "the computer has slept meanwhile",
			"server": "ended the sign-in before it had an answer", "late": "nobody has answered in time",
		}[name]; !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", name, err)
		}
		waitFor(t, "the end of the question", func() bool { return errors.Is(w.Answer(q.Step, []string{"1"}), ErrOver) })
		waitFor(t, "the end of the connection", func() bool { return server.OpenConnections() == 0 })
		if answers, _ := codes.Seen(); len(answers) > 0 {
			t.Errorf("%s: the server got %q", name, answers)
		}
		leave()
	}
}

// Somebody says no before the server has asked anything. A server that is known to ask gets no password after that, and rings no phone.
func TestNoBeforeTheQuestion(t *testing.T) {
	var got atomic.Int32
	begun, isOver := make(chan bool, 1), make(chan bool)
	ws := newWays(t, nil)
	server, over := start(t, "gate", nil, testssh.Config{Interview: func(ask testssh.Ask) error {
		begun <- true
		<-isOver
		_, err := ask("", "", testssh.Question{Text: "Password: "})
		if err == nil {
			got.Add(1)
		}
		return err
	}})
	goOn := sync.OnceFunc(func() { close(isOver) })
	t.Cleanup(goOn) // or the server would not end
	over.Asks = true
	w := get(t, ws, over)
	end, leave := signsIn(w)
	<-begun
	leave()
	if err := <-end; err == nil {
		t.Fatal("signed in")
	}
	waitFor(t, "the end of the sign-in", func() bool { talk, _ := w.Talk(); return !talk.IsOpen })
	goOn()
	waitFor(t, "the end of the connection", func() bool { return server.OpenConnections() == 0 })
	if n := got.Load(); n > 0 {
		t.Errorf("the server has got %d passwords after the no", n)
	}
}

// A server that is known to ask, and that takes a password alone too, has refused a code. It does not get the password by the other method then:
// with PAM, that is one more wrong sign-in, and some accounts are locked after three.
func TestNothingAfterAWrongCode(t *testing.T) {
	codes := &testssh.Codes{}
	ws := newWays(t, nil)
	server, over := start(t, "gate", nil, testssh.Config{Interview: codes.Interview, OffersPassword: true})
	over.Asks = true
	w := get(t, ws, over)
	end, _ := signsIn(w)
	if err := w.Answer(asked(t, w).Step, []string{"000000"}); err != nil {
		t.Fatal(err)
	}
	if failed := wantKind(t, "a wrong code", <-end, NoSignIn); !failed.Refused || !failed.Answered {
		t.Errorf("a wrong code: %+v", failed)
	}
	if answers, _ := codes.Seen(); len(answers) != 1 || server.WrongPasswords() != 0 {
		t.Errorf("the server has got %d codes and %d passwords alone, want 1 and none", len(answers), server.WrongPasswords())
	}
}

// With two people at one sign-in, one of them can leave, and the other one goes on.
func TestOneOfTwoLeaves(t *testing.T) {
	codes := &testssh.Codes{}
	ws := newWays(t, nil)
	server, over := start(t, "gate", nil, testssh.Config{Interview: codes.Interview})
	w := get(t, ws, over)
	_, leave := signsIn(w)
	q := asked(t, w)
	end, _ := signsIn(w)
	waitFor(t, "the second person", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.attempt.persons == 2
	})
	leave()
	if err := w.Answer(q.Step, []string{codes.New()}); err != nil {
		t.Fatal(err)
	}
	if err := <-end; err != nil {
		t.Fatal(err)
	}
	if n := server.SignIns(); n != 1 || server.Connections() != 1 {
		t.Errorf("%d sign-ins over %d connections, want 1", n, server.Connections())
	}
}

// A server can wait for a yes on a phone after an answer, for longer than a server has for everything else. That is no error, and neither is a
// phone that rings without a question.
func TestSlowPhone(t *testing.T) {
	for _, how := range []struct {
		isAutomatic bool
		text        string
		asks        bool // known from before
	}{
		{false, "Pushed a login request to your device...", false},
		{false, "", false},
		{true, "Autopushing login request to phone...", false},
		{true, "Bitte im Handy bestätigen", true},
	} {
		for limit := 500 * time.Millisecond; !slowPhone(t, how.isAutomatic, how.text, how.asks, limit); limit *= 2 {
			if limit > 5*time.Second { // a slow computer can need the first ones for the rest of the sign-in
				t.Fatalf("%q: the server gets no more time for the phone", how.text)
			}
		}
	}
}

func slowPhone(t *testing.T, isAutomatic bool, text string, asks bool, limit time.Duration) (ok bool) {
	t.Run("", func(t *testing.T) {
		var said atomic.Bool
		ws := newWays(t, func(l *Limits) { l.SignIn = limit })
		_, over := start(t, "gate", nil, testssh.Config{After: "password", Interview: func(ask testssh.Ask) error {
			if !isAutomatic {
				if _, err := ask("", "", testssh.Question{Text: "Passcode or option (1-1): ", Echo: true}); err != nil {
					return err
				}
			}
			if text != "" {
				if _, err := ask("", text); err != nil {
					return err
				}
			}
			said.Store(true)
			time.Sleep(limit + limit/2)
			return nil
		}})
		over.Asks = asks
		w := get(t, ws, over)
		end, _ := signsIn(w)
		hasBegun := false
		isOver := func() bool {
			talk, _ := w.Talk()
			hasBegun = hasBegun || talk.IsOpen
			return hasBegun && !talk.IsOpen
		}
		waitFor(t, "a question or the phone", func() bool { talk, _ := w.Talk(); return isOver() || talk.Question != nil || talk.Notes != "" })
		if !isAutomatic && !isOver() {
			_ = w.Answer(asked(t, w).Step, []string{"1"})
		}
		waitFor(t, "the words of the server", func() bool {
			talk, _ := w.Talk()
			return isOver() || talk.Notes == text
		})
		if !isOver() {
			wantKind(t, "nobody else waits for the phone", w.Open(t.Context()), Asks)
		}
		if err := <-end; err != nil {
			t.Logf("%q: %v", text, err)
			return
		}
		if c := w.signedIn(); c == nil || !c.isAsked || !said.Load() {
			t.Errorf("%q: the connection counts as one without a person", text)
		}
		ok = true
	})
	return ok
}

// A server can greet everybody with a text. That is no reason to want a person from then on, also if one was there.
func TestGreetingIsNoQuestion(t *testing.T) {
	ws := newWays(t, nil)
	_, over := start(t, "gate", nil, testssh.Config{After: "password", Interview: func(ask testssh.Ask) error {
		_, err := ask("", "Welcome to the lab. This system is monitored, and only for approved users.")
		return err
	}})
	over.Wants = func(asks bool) { t.Errorf("the server asks: %v", asks) }
	w := get(t, ws, over)
	end, _ := signsIn(w)
	if err := <-end; err != nil {
		t.Fatal(err)
	}
	if c := w.signedIn(); c == nil || c.isAsked {
		t.Error("the connection counts as one with a person")
	}
}

// Many servers say that a password is wrong by asking for it again. That is a refusal, and no question for a person: the password can be entered
// in the connection.
func TestPasswordAskedAgain(t *testing.T) {
	ws := newWays(t, nil)
	rounds := 0
	_, over := start(t, "gate", nil, testssh.Config{Interview: func(ask testssh.Ask) error {
		for {
			if _, err := ask("", "", testssh.Question{Text: "Password: "}); err != nil {
				return err
			}
			rounds++
		}
	}})
	over.Wants = func(asks bool) { t.Errorf("the server asks: %v", asks) }
	if failed := wantKind(t, "a wrong password", get(t, ws, over).Open(t.Context()), NoSignIn); !failed.Refused || rounds != 1 {
		t.Errorf("%+v, after %d passwords", failed, rounds)
	}
}

// What a server says when it refuses a sign-in can repeat the answer. The log has no reason then.
func TestAnswerStaysOutOfTheLog(t *testing.T) {
	var log []string
	ws := New(DefaultLimits, func(string) {}, func(text string) { log = append(log, text) })
	codes := &testssh.Codes{}
	_, over := start(t, "gate", nil, testssh.Config{Interview: codes.Interview})
	over.SignIn = func(try func(map[string]string) error) error {
		return fmt.Errorf("the code 990099 is wrong: %w", try(nil))
	}
	w := get(t, ws, over)
	end, _ := signsIn(w)
	if err := w.Answer(asked(t, w).Step, []string{"990099"}); err != nil {
		t.Fatal(err)
	}
	if err := <-end; err == nil || !strings.Contains(err.Error(), "990099") {
		t.Fatalf("the person hears %v", err)
	}
	closeAll(t, ws)
	if text := strings.Join(log, "\n"); !strings.Contains(text, "does not open") || strings.Contains(text, "990099") {
		t.Errorf("the log: %s", text)
	}
}

// signsInWith signs in with a new code.
func signsInWith(t *testing.T, w *Way, codes *testssh.Codes) {
	t.Helper()
	end, _ := signsIn(w)
	if err := w.Answer(asked(t, w).Step, []string{codes.New()}); err != nil {
		t.Fatal(err)
	}
	if err := <-end; err != nil {
		t.Fatal(err)
	}
}

// A short silence ends a connection, but not one for which somebody has given a code.
func TestCodeOutlivesASilence(t *testing.T) {
	codes := &testssh.Codes{}
	ws := newWays(t, func(l *Limits) { l.Alive = 100 * time.Millisecond })
	server, over := start(t, "gate", nil, testssh.Config{Interview: codes.Interview})
	w := get(t, ws, over)
	signsInWith(t, w, codes)
	server.Freeze()
	wantKind(t, "somebody who looks meanwhile", w.Check(t.Context()), Unreachable)
	time.Sleep(4 * ws.limits.Alive)
	server.Unfreeze()
	if err := w.Open(t.Context()); err != nil {
		t.Errorf("somebody would have to sign in again: %v", err)
	}
}

// Such a connection stays without a user, and through the sleep of the computer, and those on the way there with it.
func TestCodeLasts(t *testing.T) {
	codes := &testssh.Codes{}
	ws := newWays(t, func(l *Limits) { l.Unused = 50 * time.Millisecond })
	gate, overGate := start(t, "gate", nil, testssh.Config{})
	before := get(t, ws, overGate)
	server, over := start(t, "inner", before, testssh.Config{Interview: codes.Interview})
	w := get(t, ws, over)
	signsInWith(t, w, codes)
	w.Release()
	before.Release()
	time.Sleep(4 * ws.limits.Unused)
	ws.Awake()
	time.Sleep(200 * time.Millisecond)
	again := get(t, ws, after(get(t, ws, overGate), over))
	if err := again.Open(t.Context()); err != nil {
		t.Fatalf("somebody would have to sign in again: %v", err)
	}
	if server.SignIns() != 1 || gate.SignIns() != 1 {
		t.Errorf("%d sign-ins at the server and %d at the one before it, want 1 each", server.SignIns(), gate.SignIns())
	}

	gate.DropConnections() // now it is lost, and only a person can help
	waitFor(t, "the loss", func() bool { return again.signedIn() == nil })
	wantKind(t, "after the loss", again.Open(t.Context()), Asks)
	if n := server.Connections(); n != 1 {
		t.Errorf("%d connections, want 1", n)
	}
}

// The server on the way to one that wants a code is silent for a moment. It wants nothing itself, but with it the other connection would be lost, and
// somebody would have to come back for another code.
func TestCodeOutlivesASilenceOnTheWay(t *testing.T) {
	codes := &testssh.Codes{}
	ws := newWays(t, func(l *Limits) { l.Alive = 100 * time.Millisecond })
	gate, overGate := start(t, "gate", nil, testssh.Config{})
	before := get(t, ws, overGate)
	server, over := start(t, "inner", before, testssh.Config{Interview: codes.Interview})
	w := get(t, ws, over)
	signsInWith(t, w, codes)
	gate.Freeze()
	wantKind(t, "somebody who looks at the one on the way", before.Check(t.Context()), Unreachable)
	time.Sleep(4 * ws.limits.Alive)
	gate.Unfreeze()
	if err := w.Open(t.Context()); err != nil {
		t.Errorf("somebody would have to sign in again: %v", err)
	}
	if server.SignIns() != 1 || gate.SignIns() != 1 {
		t.Errorf("%d sign-ins at the server and %d at the one before it, want 1 each", server.SignIns(), gate.SignIns())
	}
}

// A server that rings a phone by itself can say nothing at all until somebody has said yes there: right after the key or the password, or after it
// has asked for the password. With somebody there, it gets the time that a person needs, and not the time of a server.
func TestSilentPhone(t *testing.T) {
	for name, asksPassword := range map[string]bool{"after the password": false, "after the question for it": true} {
		const limit = time.Second
		ws := newWays(t, func(l *Limits) { l.SignIn = limit })
		config := testssh.Config{After: "password", Interview: func(ask testssh.Ask) error {
			if asksPassword {
				if answers, err := ask("", "", testssh.Question{Text: "Password: "}); err != nil || answers[0] != testssh.Password {
					return errors.New("no password")
				}
			}
			time.Sleep(limit + limit/2)
			_, err := ask("", "Pushed a login request to your device...\nSuccess. Logging you in...")
			return err
		}}
		if asksPassword {
			config.After = ""
		}
		_, over := start(t, "gate", nil, config)
		over.Asks = true
		w := get(t, ws, over)
		end, _ := signsIn(w)
		if err := <-end; err != nil {
			t.Errorf("%s: %v", name, err)
		} else if c := w.signedIn(); c == nil || !c.isAsked {
			t.Errorf("%s: the connection counts as one without a person", name)
		}
	}
}

// After a sleep of the computer, a server on the way to one with a code gets as much time as that one, and not more: others go over it too, and would
// hang meanwhile.
func TestSleepOfAServerOnTheWay(t *testing.T) {
	codes := &testssh.Codes{}
	ws := newWays(t, func(l *Limits) { l.Alive, l.AfterSleep = time.Hour, 300*time.Millisecond })
	gate, overGate := start(t, "gate", nil, testssh.Config{})
	before := get(t, ws, overGate)
	_, over := start(t, "inner", before, testssh.Config{Interview: codes.Interview})
	w := get(t, ws, over)
	signsInWith(t, w, codes)
	gate.Freeze()
	ws.Awake()
	waitFor(t, "the loss of both", func() bool { return w.signedIn() == nil && before.signedIn() == nil })
}
