package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A server that wants a one-time code. Without a terminal, a command says what to do. At one, it asks in the words of the server, also after a
// wrong code, and goes on where it was: the copy that has waited is done, and no command after it asks again. The code is nowhere afterwards.
func TestCodeAtTheTerminal(t *testing.T) {
	remote, local, folder := t.TempDir(), t.TempDir(), t.TempDir()
	codes := &testssh.Codes{}
	server := testssh.Start(t, testssh.Config{Dir: remote, Interview: codes.Interview, MaxSessions: 10})
	initStore(t, folder)
	engine, _ := startEngine(t, folder, "--debug")
	id, _ := addServer(t, folder, server)
	tree := writeTree(t, filepath.Join(local, "music"), 10)
	user, program := openTerminal(t)
	typed := func(text string) {
		t.Helper()
		if _, err := user.WriteString(text + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	typed("yes") // the key of the server
	if r := runWith(t, program, "--home", folder, "ls", "--json", id+":"); r.code != exitError {
		t.Fatalf("for a program: %+v", r)
	}
	right := make(chan string, 1)
	go func() {
		waitForNoEcho(t, program)
		typed("000000")
		for echo(t, program) == false { // the next question comes after Enter
		}
		typed("")
		waitForNoEcho(t, program)
		code := codes.New()
		right <- code
		typed(" " + code + " ")
	}()
	r := runWith(t, program, "--home", folder, "cp", filepath.Join(local, "music"), id+":")
	if r.code != exitOK {
		t.Fatalf("cp: %+v\n%s", r, engine.out.String())
	}
	contains(t, "cp", r.errOut, "wants something from you before it lets you in. What you enter goes only there, and is not saved.",
		"  Verification code: ", "has not let you in; the code can be wrong, too old or used already", "Press Enter to try again, or Ctrl+C to stop.")
	wantTree(t, filepath.Join(remote, "music"), tree)
	code := <-right
	if answers, wrong := codes.Seen(); len(answers) != 2 || wrong != 1 || answers[1] != code {
		t.Errorf("the server has got %q, %d of them wrong", answers, wrong)
	}

	f := &fakeEngine{home: folder}
	for _, args := range [][]string{{"ls", id + ":music"}, {"connections", "check", id}, {"size", id + ":music"}} {
		if r := f.run(t, "", args...); r.code != exitOK {
			t.Errorf("%q: %+v", args, r)
		}
	}
	if n := server.SignIns(); n != 1 {
		t.Errorf("%d sign-ins, want 1", n)
	}
	server.DropConnections()
	r = f.run(t, "", "ls", id+":")
	for range 5 { // the first one can still find the connection of before
		if strings.Contains(r.errOut, "sign in to it") {
			break
		}
		r = f.run(t, "", "ls", id+":")
	}
	if r.code != exitError {
		t.Errorf("after the connection was lost: %+v", r)
	}
	contains(t, "after the connection was lost", r.errOut, "wants something at the sign-in that only you have, such as a one-time code; sign in to it",
		"To sign in, use this at a terminal, or open the connection on the page of filebridge: ", "connections sign-in "+id)

	if r := f.run(t, "", "engine", "stop"); r.code != exitOK {
		t.Fatalf("stop: %+v", r)
	}
	engine.waitForExit(t, exitOK)
	if strings.Contains(engine.out.String(), code) {
		t.Errorf("the code is in the log:\n%s", engine.out.String())
	}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		content, err := os.ReadFile(path)
		if bytes.Contains(content, []byte(code)) {
			t.Errorf("the code is in %s", path)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

// The menu of Duo at a terminal: it keeps its lines, an answer can be seen while it is typed, and the command waits for the phone and says what the
// server says. If somebody has answered in another window, the command goes on by itself.
func TestPhoneAtTheTerminal(t *testing.T) {
	folder := t.TempDir()
	var out, errOut output
	menu := "Duo two-factor login for ada\n\nEnter a passcode or select one of the following options:\n\n 1. Duo Push to XXX-XXX-1234\n\nPasscode or option (1-1): "
	var got []string
	server := testssh.Start(t, testssh.Config{After: "password", Interview: func(ask testssh.Ask) error {
		answers, err := ask("", "", testssh.Question{Text: menu, Echo: true})
		if err != nil {
			return err
		}
		got = append(got, answers...)
		if _, err := ask("", "Pushed a login request to your device..."); err != nil {
			return err
		}
		for deadline := time.Now().Add(20 * time.Second); len(got) == 1 && !strings.Contains(errOut.String(), "Pushed a login request"); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				return errors.New("the command does not say what the server says")
			}
		}
		return nil
	}})
	initStore(t, folder)
	_, engine := startEngine(t, folder)
	id, _ := addServer(t, folder, server)
	user, program := openTerminal(t)
	signIn := func(during func()) {
		t.Helper()
		done := make(chan int, 1)
		go func() {
			done <- run(t.Context(), []string{"--home", folder, "connections", "sign-in", id}, program, &out, &errOut)
		}()
		during()
		if code := <-done; code != exitOK {
			t.Fatalf("code %d: %s%s", code, out.String(), errOut.String())
		}
	}
	until := func(text string, times int) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); strings.Count(errOut.String(), text) < times; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%q is missing: %s", text, errOut.String())
			}
		}
	}
	if _, err := user.WriteString("yes\n"); err != nil { // the key of the server
		t.Fatal(err)
	}
	signIn(func() {
		until("Passcode or option (1-1): ", 1)
		if !echo(t, program) {
			t.Error("the answer cannot be seen")
		}
		_, _ = user.WriteString("\n") // by mistake
		until("If the server wants an empty answer, press Enter once more.", 1)
		_, _ = user.WriteString("1\n")
	})
	contains(t, "the question", errOut.String(), "  Duo two-factor login for ada\n  \n  Enter a passcode or select one of the following options:\n  \n   1. Duo Push to XXX-XXX-1234\n  Passcode or option (1-1): ",
		"  Pushed a login request to your device...\n", "until the server or the network ends it, or nobody has used it for 12 hours.")
	contains(t, "the end", out.String(), "Signed in to "+id+" (")

	server.DropConnections()
	signIn(func() {
		until("Passcode or option (1-1): ", 3)
		var now wire.ServerSignIn
		path := "/v1/connections/" + id + "/sign-in"
		answer, err := engine.Raw(t.Context(), http.MethodPost, path, nil)
		if err != nil || json.Unmarshal(answer, &now) != nil {
			t.Fatalf("%s, %v", answer, err)
		}
		if _, err := engine.Raw(t.Context(), http.MethodPost, "/v1/sign-ins/"+now.ID+"/answer", wire.SignInAnswer{Step: now.Step, Answers: []string{"2"}}); err != nil {
			t.Fatal(err)
		}
	})
	if !slices.Equal(got, []string{"1", "2"}) {
		t.Errorf("the server has got %q", got)
	}
}

// A question can end while somebody is typing, here because another window has answered it. The next one gets a whole answer of its own, not the
// letters from before and not nothing, and nobody sees it.
func TestQuestionEndsWhileTyping(t *testing.T) {
	folder := t.TempDir()
	var out, errOut output
	var got []string
	server := testssh.Start(t, testssh.Config{Interview: func(ask testssh.Ask) error {
		for _, text := range []string{"First code: ", "Second code: "} {
			answers, err := ask("", "", testssh.Question{Text: text})
			if err != nil {
				return err
			}
			got = append(got, answers...)
		}
		return nil
	}})
	initStore(t, folder)
	_, engine := startEngine(t, folder)
	id, _ := addServer(t, folder, server)
	user, program := openTerminal(t)
	typed := func(text string) {
		t.Helper()
		if _, err := user.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	typed("yes\n") // the key of the server
	done := make(chan int, 1)
	go func() {
		done <- run(t.Context(), []string{"--home", folder, "connections", "sign-in", id}, program, &out, &errOut)
	}()
	until := func(text string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !strings.Contains(errOut.String(), text); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%q is missing: %s", text, errOut.String())
			}
		}
		waitForNoEcho(t, program)
	}
	until("First code: ")
	typed("33")
	time.Sleep(50 * time.Millisecond)
	var now wire.ServerSignIn
	answer, err := engine.Raw(t.Context(), http.MethodPost, "/v1/connections/"+id+"/sign-in", nil)
	if err != nil || json.Unmarshal(answer, &now) != nil {
		t.Fatalf("%s, %v", answer, err)
	}
	if _, err := engine.Raw(t.Context(), http.MethodPost, "/v1/sign-ins/"+now.ID+"/answer", wire.SignInAnswer{Step: now.Step, Answers: []string{"111"}}); err != nil {
		t.Fatal(err)
	}
	until("Second code: ")
	typed("222\n")
	select {
	case code := <-done:
		if code != exitOK || !slices.Equal(got, []string{"111", "222"}) {
			t.Errorf("code %d, the server has got %q: %s%s", code, got, out.String(), errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the answer is lost, and the next one can be seen: %v", echo(t, program))
	}
}

// slowSignIn is an engine that needs a moment for the first answer about a sign-in, as when the server is slow.
type slowSignIn struct {
	api.SignIns
	begun, goOn chan struct{}
	ended       chan string
}

func (s slowSignIn) SignIn(_ context.Context, connection string) (wire.ServerSignIn, error) {
	close(s.begun)
	<-s.goOn
	return wire.ServerSignIn{ID: "s_1", Connection: connection, State: wire.SignInAsks, Questions: []wire.SignInQuestion{{Text: "Code:"}}}, nil
}

func (s slowSignIn) EndSignIn(id string) error {
	s.ended <- id
	return nil
}

// Ctrl+C can come before the engine has said which sign-in it has begun. It must not go on then: the server would get the password, and could ring
// a phone, although nobody wants to sign in any more.
func TestInterruptedSignIn(t *testing.T) {
	f := startFake(t)
	slow := slowSignIn{begun: make(chan struct{}), goOn: make(chan struct{}), ended: make(chan string, 1)}
	f.SignIns = slow
	_, program := openTerminal(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var out, errOut output
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"--home", f.home, "connections", "sign-in", "c_1"}, program, &out, &errOut)
	}()
	<-slow.begun
	stop()
	time.Sleep(50 * time.Millisecond) // for a program that does not wait
	close(slow.goOn)
	if code := <-done; code != exitError {
		t.Errorf("exit code %d", code)
	}
	select {
	case id := <-slow.ended:
		if id != "s_1" {
			t.Errorf("the engine has ended %q", id)
		}
	default:
		t.Error("the sign-in goes on")
	}
	contains(t, "after Ctrl+C", errOut.String(), "!Code")
}
