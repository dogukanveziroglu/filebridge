package main

import (
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// talk is what somebody at a terminal waits for and then types.
type talk struct{ sees, types string }

// atTerminal runs a command that adds a connection, with somebody at its terminal.
func (f *fakeEngine) atTerminal(t *testing.T, args []string, dialog ...talk) result {
	t.Helper()
	user, program := openTerminal(t)
	j := f.background(t, program, args...)
	seen := 0
	for _, step := range dialog {
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
			shown := j.errOut.String()
			if i := strings.Index(shown[seen:], step.sees); i >= 0 {
				seen += i + len(step.sees)
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%q does not appear after:\n%s\nbut:\n%s", step.sees, shown[:seen], shown[seen:])
			}
		}
		if _, err := user.WriteString(step.types); err != nil {
			t.Fatal(err)
		}
	}
	code := j.wait(t)
	return result{code, j.out.String(), j.errOut.String()}
}

func TestQuestionsAtTheTerminal(t *testing.T) {
	open := question("config_driveid", wire.QuestionChoice, "", "x", "y")
	open.Question.OnlyChoices = false
	optional := question("config_a", wire.QuestionText, "")
	optional.Question.Required = false
	noted := question("config_type", wire.QuestionChoice, "b", "a", "b", "c")
	noted.Note = "Nothing was found."
	for _, test := range []struct {
		name   string
		step   wire.Draft
		dialog []talk
		want   string
	}{
		{"number", noted, []talk{{"\nNothing was found.\n\n", ""}, {"  1  The a\n       More about a\n  2  The b\n", ""}, {"Choose [2]: ", "3\n"}}, "c"},
		{"preset", noted, []talk{{"Choose [2]: ", "\n"}}, "b"},
		{"value", noted, []talk{{"Choose [2]: ", " a \n"}}, "a"},
		{"no such number", noted, []talk{{"Choose [2]: ", "4\n"}, {"Enter a number from 1 to 3.\nChoose [2]: ", "0\n"}, {"from 1 to 3.\nChoose [2]: ", "x\n"}, {"Choose [2]: ", "1\n"}}, "a"},
		{"something else", open, []talk{{"Which drive?\n", ""}, {"Choose, or enter something else: ", "z\n"}}, "z"},
		{"needed", question("config_a", wire.QuestionText, ""), []talk{{"Title of config_a\n  Help for config_a\n", ""}, {"Answer: ", "\n"}, {"An answer is needed.\nAnswer: ", "x y\n"}}, "x y"},
		{"not needed", optional, []talk{{"Answer: ", "\n"}}, ""},
		{"text with a preset", question("config_a", wire.QuestionText, "7"), []talk{{"Answer [7]: ", "\n"}}, "7"},
		{"yes", question("config_a", wire.QuestionYesNo, "false"), []talk{{"Help for config_a\nTitle of config_a (yes/no) [no]: ", "Y\n"}}, "true"},
		{"yes or no by Enter", question("config_a", wire.QuestionYesNo, "false"), []talk{{"[no]: ", "\n"}}, "false"},
		{"neither yes nor no", question("config_a", wire.QuestionYesNo, ""), []talk{{"(yes/no): ", "\n"}, {"Enter yes or no.\n", "maybe\n"}, {"Enter yes or no.\n", "no\n"}}, "false"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := startFake(t)
			f.steps = []wire.Draft{test.step, done}
			r := f.atTerminal(t, addArgs(), test.dialog...)
			f.wantDraft(t, r, exitOK, test.want)
		})
	}

	t.Run("wrong", func(t *testing.T) {
		f := startFake(t)
		f.steps = []wire.Draft{question("config_a", wire.QuestionText, ""), done}
		f.refuse = map[string]error{"x": wire.Errorf(wire.CodeOptionInvalid, "x is wrong"), "y": wire.Errorf(wire.CodeOptionInvalid, "y is wrong")}
		// The one of the command line is only tried once.
		r := f.atTerminal(t, addArgs("--answer", "config_a=x"), talk{"x is wrong\n", ""}, talk{"Answer: ", "y\n"}, talk{"y is wrong\n", ""}, talk{"Answer: ", "z\n"})
		f.wantDraft(t, r, exitOK, "z")
	})
	t.Run("no more input", func(t *testing.T) {
		f := startFake(t)
		f.steps = []wire.Draft{question("config_a", wire.QuestionText, ""), done}
		r := f.atTerminal(t, addArgs(), talk{"Answer: ", "\x04"}) // Ctrl+D
		f.wantDraft(t, r, exitError)
		contains(t, "errors", r.errOut, "Nothing was saved.\nfilebridge: the question was not answered\n")
	})
	// The output is for a program, which cannot answer.
	t.Run("json", func(t *testing.T) {
		f := startFake(t)
		f.steps = []wire.Draft{question("config_a", wire.QuestionText, ""), done}
		f.wantDraft(t, f.atTerminal(t, addArgs("--json")), exitError)
	})
}

func TestRetryAtTheTerminal(t *testing.T) {
	for typed, want := range map[string]int{"\n": exitOK, "yes\n": exitOK, "no\n": exitError} {
		f := startFake(t)
		f.steps = []wire.Draft{failedStep(wire.CodeRemoteAuthFailed, "The user said no."), done}
		r := f.atTerminal(t, addArgs(), talk{"\nThe user said no.\nTry again? (yes/no) [yes]: ", typed})
		if want == exitOK {
			f.wantDraft(t, r, want, "retry")
		} else {
			f.wantDraft(t, r, want)
			contains(t, "errors", r.errOut, "filebridge: The user said no. (remote_auth_failed)")
		}
	}
}

// The same client ID would be refused again. The text about it names the command for another one.
func TestRetryWithTheSameClientID(t *testing.T) {
	refused := failedStep(wire.CodeRemoteAuthFailed, "The service does not accept the client ID.")
	refused.Error.Details = &wire.Details{Field: "client_id"}
	for typed, want := range map[string]int{"\n": exitError, "yes\n": exitOK} {
		f := startFake(t)
		f.steps = []wire.Draft{refused, done}
		r := f.atTerminal(t, addArgs(), talk{"\nThe service does not accept the client ID.\nTry again with the same client ID? (yes/no) [no]: ", typed})
		if want == exitOK {
			f.wantDraft(t, r, want, "retry")
		} else {
			f.wantDraft(t, r, want)
		}
	}
}

func TestPasteAtTheTerminal(t *testing.T) {
	const paste = "Paste that address here: "
	next := question("config_a", wire.QuestionText, "preset")

	// The user can correct what was pasted, and an empty line is nothing.
	f := startFake(t)
	f.steps = []wire.Draft{signInStep(), working, next, done}
	r := f.atTerminal(t, addArgs(), talk{paste, "\n"}, talk{paste, signInPage + "\n"},
		talk{"this is not the address of this sign-in\n" + paste, lastAddress + "\n"}, talk{"Signed in.\n", ""}, talk{"Answer [preset]: ", "x\n"})
	f.wantDraft(t, r, exitOK, lastAddress, "x")

	// The browser comes back by itself. The read that has waited for the address must not take the next answer away, and
	// an address that comes too late must not be one.
	f = startFake(t)
	f.steps = []wire.Draft{signInStep(), next, next, done}
	fakeBrowser(t, "")
	go func() {
		time.Sleep(2 * lookAgain)
		f.goOn()
	}()
	r = f.atTerminal(t, addArgs(), talk{paste + "\nSigned in.\n", ""}, talk{"Answer [preset]: ", lastAddress + "\n"}, talk{"not needed any more. Your answer: ", strings.TrimPrefix(lastAddress, "http://") + "\n"},
		talk{"not needed any more. Your answer: ", "x\n"}, talk{"Answer [preset]: ", "y\n"})
	f.wantDraft(t, r, exitOK, "x", "y")
	f.noPages(t)

	// Ctrl+D
	f = startFake(t)
	f.steps = []wire.Draft{signInStep(), done}
	r = f.atTerminal(t, addArgs(), talk{paste, "\x04"})
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "cannot read from the terminal")
	f = startFake(t)
	f.steps = []wire.Draft{signInStep(), secretQuestion("config_2fa"), done}
	fakeBrowser(t, "")
	go func() {
		time.Sleep(2 * lookAgain)
		f.goOn()
	}()
	r = f.atTerminal(t, addArgs(), talk{"Press Enter to go on.\n", "\x04"})
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "the question was not answered", "!EOF")
}

// A terminal of Linux drops what is beyond 4,095 characters of a line, and one of macOS keeps only 1,024.
func TestPasteALongAddress(t *testing.T) {
	long := lastAddress + "&session_state=" + strings.Repeat("0123456789", 1000)
	f := startFake(t)
	f.steps = []wire.Draft{signInStep(), question("config_a", wire.QuestionText, ""), done}
	user, program := openTerminal(t)
	j := f.background(t, program, addArgs()...)
	j.find(t, "(Paste that address here: )")
	waitForNoEcho(t, program)
	go func() { _, _ = io.Copy(io.Discard, user) }()                 // or the terminal is full and stops
	typeIn(t, user, "\x7fx\x7f"+long[:9]+"ü?\x7f\x7f"+long[9:]+"\n") // with corrections
	j.find(t, "(Answer: )")
	if !echo(t, program) {
		t.Error("the terminal does not show what is typed any more")
	}
	typeIn(t, user, "x\n")
	code := j.wait(t)
	f.wantDraft(t, result{code, j.out.String(), j.errOut.String()}, exitOK, long, "x")
	contains(t, "errors", j.errOut.String(), "Paste that address here: x\b \b"+long[:9]+"ü?\b \b\b \b"+long[9:]+"\nSigned in.\n")
}

// Somebody has begun to type at the prompt for the address, and the browser comes back by itself. That is no part of the next answer, which
// nobody could correct there any more. If it was only Enter that was missing, that does not agree to what the next question suggests.
func TestHalfAnAddressIsNoAnswer(t *testing.T) {
	for _, goesOn := range []string{"x\n", "\nx\n"} {
		f := startFake(t)
		f.steps = []wire.Draft{signInStep(), question("config_a", wire.QuestionText, "preset"), done}
		fakeBrowser(t, "")
		user, program := openTerminal(t)
		j := f.background(t, program, addArgs()...)
		j.find(t, "(Paste that address here: )")
		waitForNoEcho(t, program)
		typeIn(t, user, "half an address")
		j.find(t, "(half an address)")
		f.goOn()
		j.find(t, `(Answer \[preset\]: )`)
		typeIn(t, user, goesOn)
		code := j.wait(t)
		f.wantDraft(t, result{code, j.out.String(), j.errOut.String()}, exitOK, "x")
	}
}

// A page that shows an error does not send the browser back, so nobody here hears of it.
func TestHintAboutTheClientID(t *testing.T) {
	before := sayRefused
	sayRefused = 10 * time.Millisecond
	t.Cleanup(func() { sayRefused = before })
	f := startFake(t)
	f.steps = []wire.Draft{signInStep(), done}
	r := f.atTerminal(t, addArgs(), talk{"Does the page of login.example show an error?", ""}, talk{"-o client_id=ID --secret client_secret\nPaste that address here: ", lastAddress + "\n"})
	f.wantDraft(t, r, exitOK, lastAddress)

	f = startFake(t)
	f.typ, f.steps = "onedrive", []wire.Draft{signInStep(), done}
	r = f.atTerminal(t, []string{"connections", "sign-in", "c_1"}, talk{"begin again\nwith one of your own", ""}, talk{"here: ", lastAddress + "\n"})
	f.wantDraft(t, r, exitOK, lastAddress)

	// Whoever has made one looks for the mistake there.
	for _, test := range []struct {
		name  string
		typ   string
		args  []string // more than those that add a connection; nil: it is there and signs in again
		steps []wire.Draft
		types string
		sees  string
	}{
		{"for Google", "drive", []string{"-o", "client_id=ID"}, nil, "", "one for a desktop app, and the app has to be published."},
		{"for another service", "onedrive", []string{"-o", "client_id=ID"}, nil, "", "may send the browser to " + signInEnd},
		{"as an answer", "drive", []string{}, []wire.Draft{question("client_id", wire.QuestionText, "")}, "ID\n", "one for a desktop app"},
		{"saved", "onedrive", nil, nil, "", "may send the browser to " + signInEnd},
	} {
		f := startFake(t)
		f.typ, f.types, f.options = test.typ, []string{test.typ}, options("client_id", "ID")
		f.steps = append(test.steps, signInStep(), done)
		args := []string{"connections", "sign-in", "c_1"}
		if test.args != nil {
			args = append([]string{"connections", "add", test.typ, "--label", "Work"}, test.args...)
		}
		var dialog []talk
		if test.types != "" {
			dialog = append(dialog, talk{"Answer: ", test.types})
		}
		r := f.atTerminal(t, args, append(dialog, talk{"Then something is wrong with your client ID", ""}, talk{test.sees, ""}, talk{"here: ", lastAddress + "\n"})...)
		contains(t, test.name, r.errOut, "!one of your own")
	}
}

func TestSlowProvider(t *testing.T) {
	before := sayWaiting
	sayWaiting = 10 * time.Millisecond
	t.Cleanup(func() { sayWaiting = before })
	f, r := runDraft(t, slices.Concat(slices.Repeat([]wire.Draft{working}, 3), []wire.Draft{done}), "", addArgs()...)
	f.wantDraft(t, r, exitOK)
	if n := strings.Count(r.errOut, "Waiting for the service"); n != 1 {
		t.Errorf("said %d times: %s", n, r.errOut)
	}
}

// Nobody who looks at the screen sees the answer, also if a read from the sign-in before is still going on.
func TestSecretAnswerAtTheTerminal(t *testing.T) {
	for name, steps := range map[string][]wire.Draft{
		"at once":               {secretQuestion("config_2fa"), done},
		"after a sign-in":       {signInStep(), secretQuestion("config_2fa"), done},
		"after half an address": {signInStep(), secretQuestion("config_2fa"), done},
	} {
		t.Run(name, func(t *testing.T) {
			f := startFake(t)
			f.steps = steps
			user, program := openTerminal(t)
			j := f.background(t, program, addArgs()...)
			if len(steps) == 3 {
				j.find(t, "(Paste that address here: )")
				if name == "after half an address" {
					waitForNoEcho(t, program)
					typeIn(t, user, "half an address")
					j.find(t, "(half an address)")
				}
				f.goOn()
				j.find(t, "(Press Enter to go on)")
				typeIn(t, user, "\n")
			}
			j.find(t, "(Answer: )")
			waitForNoEcho(t, program)
			typeIn(t, user, "\n") // by mistake, which must not end everything
			j.find(t, "(An answer is needed.\nAnswer: )")
			waitForNoEcho(t, program)
			typeIn(t, user, "hunter2\n")
			code := j.wait(t)
			f.wantDraft(t, result{code, j.out.String(), j.errOut.String()}, exitOK, "hunter2")
			contains(t, "output", j.out.String()+j.errOut.String(), "!hunter2")
			if !echo(t, program) {
				t.Error("the echo stays off")
			}
			typeIn(t, user, "visible\n")
			screen := make([]byte, 1000)
			n, err := user.Read(screen)
			if got := string(screen[:n]); err != nil || strings.Contains(got, "hunter2") {
				t.Errorf("on the screen: %q, %v", got, err)
			}
		})
	}
}

func typeIn(t *testing.T, user *os.File, text string) {
	t.Helper()
	if _, err := user.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestOwnServerAtTheTerminal(t *testing.T) {
	step := signInStep()
	step.SignIn.OwnServers = []string{"evil.example"}
	const question = "To go on, type \"yes\": "
	f := startFake(t)
	f.steps = []wire.Draft{step, step, done}
	// Once is enough for one server.
	r := f.atTerminal(t, addArgs(), talk{question, "yes\n"}, talk{"here: ", lastAddress + "\n"}, talk{"here: ", lastAddress + "\n"})
	f.wantDraft(t, r, exitOK, lastAddress, lastAddress)

	f = startFake(t)
	f.steps = []wire.Draft{step, done}
	r = f.atTerminal(t, addArgs(), talk{question, "\n"})
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "is not trusted", "!"+signInState)
}
