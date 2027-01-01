package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file signs in to SSH servers that want something from a person, such as a one-time code. The questions are those of the server, and
// the answers go to the engine and to that server. They are never an argument, because other users of this computer can read those.

// wantsPerson returns the id of the connection to sign in to if an error says that its server wants a person, or "".
func wantsPerson(err error) string {
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeCodeRequired && e.Details != nil {
		return e.Details.SignIn
	}
	return ""
}

func signInPath(now wire.ServerSignIn, rest string) string {
	return "/v1/sign-ins/" + url.PathEscape(now.ID) + rest
}

// answerServer signs in to the server of a connection, with the user at the terminal.
func (a *app) answerServer(ctx context.Context, id string) error {
	for {
		err := a.answerOnce(ctx, id)
		if err == nil {
			a.signedInAt = time.Now()
			return nil
		}
		if wire.CodeOf(err) != wire.CodeRemoteAuthFailed || ctx.Err() != nil {
			return err
		}
		say(a.errOut, "%s\nPress Enter to try again, or Ctrl+C to stop. ", sentenceOf(err))
		if _, stop := a.readLine(ctx); stop != nil {
			say(a.errOut, "\n")
			return err
		}
	}
}

// sentenceOf is the text of an error of the engine as a sentence of its own.
func sentenceOf(err error) string {
	text := err.Error()
	if e, ok := errors.AsType[*wire.Error](err); ok {
		text = e.Message
	}
	return strings.TrimRight(text, ". ") + "."
}

// answerOnce is one sign-in. Whatever ends it before, the server hears nothing more.
func (a *app) answerOnce(ctx context.Context, id string) (err error) {
	var now wire.ServerSignIn
	starting, begun := outlive(ctx) // or a sign-in could go on of which nobody knows the id to end it
	err = a.askEngine(starting, http.MethodPost, connectionPath(id, "/sign-in"), nil, &now)
	if begun(); err != nil {
		return err
	}
	defer func() {
		if now.State == wire.SignInWorking || now.State == wire.SignInAsks {
			longer, cancel := outlive(ctx)
			defer cancel()
			_, _ = a.call(longer, http.MethodDelete, signInPath(now, ""), nil, nil)
		}
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	server, said, isWaiting := "", "", false
	for {
		if at := now.Server; at != nil && at.Address != server && (now.State == wire.SignInAsks || now.Said != "") {
			server = at.Address
			say(a.errOut, "\n“%s” (%s) wants something from you before it lets you in. What you enter goes only there, and is not saved.\n", at.Label, at.Address)
		}
		if now.Said != "" && now.Said != said {
			said = now.Said
			sayLines(a.errOut, "  ", said)
		}
		switch now.State {
		case wire.SignInDone:
			return nil
		case wire.SignInFailed:
			if now.Error == nil {
				return errors.New("the sign-in has failed")
			}
			return now.Error.AsError()
		case wire.SignInAsks:
			answers, next, err := a.readAnswers(ctx, now)
			if err != nil {
				return err
			}
			if answers == nil { // it is over
				now, isWaiting = next, false
				continue
			}
			err = a.askEngine(ctx, http.MethodPost, signInPath(now, "/answer"), wire.SignInAnswer{Step: now.Step, Answers: answers}, &now)
			if wire.CodeOf(err) == wire.CodeChanged {
				err = a.askEngine(ctx, http.MethodGet, signInPath(now, ""), nil, &now)
			}
			if err != nil {
				return err
			}
			isWaiting = false
		case wire.SignInWorking: // the engine has waited for news already
			if !isWaiting {
				isWaiting = true
				say(a.errOut, "Waiting for the server. If your phone asks whether that is you, answer there.\n")
			}
			if err := a.askEngine(ctx, http.MethodGet, signInPath(now, ""), nil, &now); err != nil {
				return err
			}
		default:
			return fmt.Errorf("this program does not know what to do in the state %q; use the program that belongs to the engine", now.State)
		}
	}
}

// askEngine is call for a request that is over soon. It does not change into on an error.
func (a *app) askEngine(ctx context.Context, method, path string, body any, into *wire.ServerSignIn) error {
	var now wire.ServerSignIn
	_, err := a.call(ctx, method, path, body, &now)
	if err == nil {
		*into = now
	}
	return err
}

// readAnswers asks the questions of a server. If the question ends meanwhile, because the server has not waited or because somebody has
// answered it in another window, there are no answers, and next is how far the sign-in is.
func (a *app) readAnswers(ctx context.Context, now wire.ServerSignIn) (answers []string, next wire.ServerSignIn, err error) {
	reading, stop := context.WithCancel(ctx)
	defer stop()
	over := make(chan wire.ServerSignIn, 1)
	go func() {
		for {
			select {
			case <-reading.Done():
				return
			case <-time.After(time.Second):
			}
			var is wire.ServerSignIn
			if a.askEngine(reading, http.MethodGet, signInPath(now, ""), nil, &is) == nil && (is.State != wire.SignInAsks || is.Step != now.Step) {
				over <- is
				stop()
				return
			}
		}
	}()
	for _, text := range []string{now.Title, now.Text} {
		sayLines(a.errOut, "  ", text)
	}
	answers = make([]string, len(now.Questions))
	if err = a.readEach(reading, now.Questions, answers); err == nil && !slices.ContainsFunc(answers, func(answer string) bool { return answer != "" }) {
		// It means a yes on the phone at some servers, and is a wrong code at all others.
		say(a.errOut, "Nothing is entered yet. If the server wants an empty answer, press Enter once more.\n")
		err = a.readEach(reading, now.Questions, answers)
	}
	if err != nil {
		select {
		case is := <-over:
			say(a.errOut, "\n")
			if restore, err := hideTyping(int(a.in.Fd())); err == nil { // what was typed for this question is no part of an answer to the next one
				restore()
			}
			return nil, is, nil
		default:
		}
		return nil, next, err
	}
	return answers, next, nil
}

func (a *app) readEach(ctx context.Context, questions []wire.SignInQuestion, answers []string) (err error) {
	for i, q := range questions {
		// All but the last line of a menu, such as that of Duo, is above the cursor.
		text := strings.TrimSpace(q.Text)
		if at := strings.LastIndex(text, "\n"); at >= 0 {
			sayLines(a.errOut, "  ", text[:at])
			text = text[at+1:]
		}
		text = "  " + cmp.Or(strings.TrimRight(text, ": \t"), "Answer")
		if q.Echo {
			say(a.errOut, "%s: ", text)
			answers[i], err = a.readLine(ctx)
		} else {
			answers[i], err = a.readUnseen(ctx, text)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// readUnseen is readHidden for a question that can end while somebody answers it, and the command goes on with the next one. A read cannot be
// interrupted. So all questions share one, see nextLine: otherwise that of the first question would get the answer to the second one, and turn
// on again that the terminal shows what is typed.
func (a *app) readUnseen(ctx context.Context, question string) (string, error) {
	restore, err := hideTyping(int(a.in.Fd()))
	if err != nil {
		return a.readHidden(ctx, question)
	}
	defer restore()
	say(a.errOut, "%s: ", question)
	text, err := a.readLine(ctx)
	say(a.errOut, "\n")
	return text, err
}

// sayHowToAnswer is for whoever is not at a terminal.
func (a *app) sayHowToAnswer(id string) {
	say(a.errOut, "To sign in, use this at a terminal, or open the connection on the page of filebridge: %s\n", a.command("connections", "sign-in", id))
}

// signInToServer is "connections sign-in" for an SSH server.
func (a *app) signInToServer(ctx context.Context, c wire.Connection) error {
	if a.json || !a.atTerminal() {
		return errors.New("only a person can answer what the server asks, so this needs a terminal; it is also possible on the page of filebridge")
	}
	if err := a.withTrust(ctx, func() error { return a.answerServer(ctx, c.ID) }); err != nil { // the server can be a new one
		return err
	}
	say(a.out, "Signed in to %s (%s). What waits for it goes on by itself.\n", c.ID, c.Label)
	if _, err := a.call(ctx, http.MethodGet, connectionPath(c.ID, ""), nil, &c); err == nil && c.AsksPerson {
		say(a.errOut, "Everything goes over this one sign-in, until the server or the network ends it, or nobody has used it for 12 hours.\n")
	}
	return nil
}
