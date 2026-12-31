package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// atTheTerminal runs a command for somebody who types an answer.
func (c *comparison) atTheTerminal(t *testing.T, typed string, args ...string) result {
	t.Helper()
	user, program := openTerminal(t)
	if _, err := user.WriteString(typed); err != nil {
		t.Fatal(err)
	}
	return runWith(t, program, append([]string{"--home", c.fakeEngine.home}, args...)...)
}

// Only a yes to the plan that is on the screen begins the work. After a STOP nobody is asked, because a yes comes too easily there.
func TestQuestionAboutAPlan(t *testing.T) {
	const question = "\nCopy 12 files to backup (NAS), replace 40 there and delete 1,204 there? [y/N] "
	begun := []string{"compare j_1 false", `start r_1 {"seen":"r_1.7"}`}
	for name, test := range map[string]struct {
		typed   string
		args    []string
		change  func(r *wire.Run)
		calls   []string
		code    int
		isAsked bool
	}{
		"yes":       {"y\n", nil, nil, begun, exitOK, true},
		"no":        {"n\n", nil, nil, begun[:1], exitSkipped, true},
		"enter":     {"\n", nil, nil, begun[:1], exitSkipped, true},
		"only look": {"y\n", []string{"--only-look"}, nil, begun[:1], exitSkipped, false},
		"json":      {"y\n", []string{"--json"}, nil, begun[:1], exitSkipped, false},
		"a stop": {"y\n", nil, func(r *wire.Run) {
			r.Brakes = []wire.Brake{{Kind: wire.BrakeManyDeleted, Side: "b", Files: 1204, Of: 13603}}
		}, begun[:1], exitSkipped, false},
		"nothing to do without an answer": {"y\n", nil, func(r *wire.Run) {
			r.Steps, r.Groups = wire.StepCounts{}, []wire.GroupCount{{Group: "unclear", Files: 7}}
		}, begun[:1], exitSkipped, false},
	} {
		plan := planned()
		if test.change != nil {
			test.change(&plan)
		}
		c := newComparison(t, plan)
		c.after = []wire.Run{plan}
		c.fail = map[string]error{}
		c.starts = func() { c.steps = []wire.Run{ended(wire.ResultDone, 1256, 0)} }
		r := c.atTheTerminal(t, test.typed, append([]string{"run", "Pictures"}, test.args...)...)
		if calls := c.called(); r.code != test.code || !slices.Equal(calls, test.calls) || strings.Contains(r.errOut, question) != test.isAsked {
			t.Errorf("%s: the engine has got %q, %+v", name, calls, r)
		}
		if name == "yes" && (strings.Count(r.out, "12,359 files are the same") != 1 || !strings.HasSuffix(r.out, "r_1: done, 1,256 of 1,256 steps done\n")) {
			t.Errorf("the output is %q", r.out)
		}
		if strings.HasPrefix(name, "nothing") {
			contains(t, name, r.out, "7 files have the same size at both sides", "See what nobody can tell: ", "runs show r_1 --group unclear\n", "runs choose --help\n", "!runs start")
		}
	}
}

// Ctrl+C ends a look, which has changed nothing, and pauses the work. Either way the command says what became of the run.
func TestCtrlCDuringARun(t *testing.T) {
	working := planned()
	working.State = wire.RunWorking
	begun, choose := []string{"run", "--yes", "Pictures"}, []string{"runs", "choose", "r_1", "--group", "unclear", "--read"}
	for name, test := range map[string]struct {
		args  []string
		step  wire.Run
		calls []string
		texts []string
	}{
		"to read files": {choose, looking(), []string{`choose r_1 {"group":"unclear","choice":"read"}`}, []string{"The engine goes on with reading the files.", "runs show r_1\n"}},
		"a look":        {begun, looking(), []string{"compare j_1 true", "cancel r_1"}, []string{"The comparison was ended, and nothing was changed.\n", "!runs resume"}},
		"work": {begun, working, []string{"compare j_1 true", "pause r_1"}, []string{"The run is paused. Go on with: ", "runs resume r_1\n", "runs cancel r_1\n", "What is done so far stays done.\n",
			"missing in backup (NAS): b.txt: the old one is in the trash, and the new one was not copied. Put it back with: ", "trash restore e_8\n"}},
	} {
		c := newComparison(t, test.step)
		c.groups, c.entries = test.step.Groups, []wire.RunEntry{{ID: "e_2", Path: "b.txt", Group: "changed", Step: "copy", State: "open", To: "b", Trash: "e_8"}}
		ctx, cancel := context.WithCancel(t.Context())
		asked := 0
		c.asks = func() { // as soon as somebody asks how far it is
			if asked++; asked > 1 || test.args[0] == "run" {
				cancel()
			}
		}
		var out, errOut bytes.Buffer
		code := run(ctx, append([]string{"--home", c.fakeEngine.home}, test.args...), noInput(t), &out, &errOut)
		if calls := c.called(); code != exitError || !slices.Equal(calls, test.calls) {
			t.Errorf("%s: %d, the engine has got %q; %s", name, code, calls, &errOut)
		}
		contains(t, name, errOut.String(), append(test.texts, "filebridge: interrupted\n")...)
	}
}

// A server is silent, so the engine needs ten seconds to say that the run pauses. That is no failure.
func TestCtrlCWithASilentServer(t *testing.T) {
	if testing.Short() {
		t.Skip("it waits for as long as the engine does")
	}
	working := planned()
	working.State = wire.RunWorking
	c := newComparison(t, working)
	c.pauses = 10500 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	c.asks = cancel
	var out, errOut bytes.Buffer
	if code := run(ctx, []string{"--home", c.fakeEngine.home, "run", "Pictures", "--yes"}, noInput(t), &out, &errOut); code != exitError {
		t.Errorf("the exit code is %d", code)
	}
	contains(t, "errors", errOut.String(), "The run is paused. Go on with: ", "filebridge: interrupted\n", "!could not be stopped")
}

// A new server is asked about in the middle of a run, as in the middle of a copy, and the run goes on after the answer.
func TestServerKeyDuringARun(t *testing.T) {
	waits := looking()
	ask := &wire.Challenge{ID: "ch_1", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey}
	waits.Reason = &wire.ErrorPayload{Code: wire.CodeTrustRequired, Message: "the server is not known yet", Details: &wire.Details{Challenge: ask}}
	c := newComparison(t, waits, waits, waits, planned()) // the run needs a moment to notice the answer
	c.challenge = ask
	r := c.atTheTerminal(t, "yes\nn\n", "run", "Pictures")
	if calls := c.called(); r.code != exitSkipped || c.decision != wire.DecisionAccept || !slices.Equal(calls, []string{"compare j_1 false"}) {
		t.Errorf("the answer was %q, the engine has got %q, %+v", c.decision, calls, r)
	}
	contains(t, "at the terminal", r.out+r.errOut, newKey, "To trust this key from now on", planText)

	c = newComparison(t, waits)
	c.challenge = ask
	r = c.run(t, "", "run", "Pictures")
	if r.code != exitError || c.decision != "" {
		t.Errorf("without a terminal: %q, %+v", c.decision, r)
	}
	contains(t, "without a terminal", r.errOut, "trust ch_1\n", "The run r_1 goes on by itself as soon as it can.")
}

// A server wants a one-time code while two folders are compared. At a terminal the command asks for it, goes on with the same run, shows the plan and asks
// once more before the work. One code is enough for all of that.
func TestCodeDuringARun(t *testing.T) {
	remote, local, folder := t.TempDir(), t.TempDir(), t.TempDir()
	codes := &testssh.Codes{}
	server := testssh.Start(t, testssh.Config{Dir: remote, Interview: codes.Interview, MaxSessions: 10})
	if err := os.Mkdir(filepath.Join(remote, "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	initStore(t, folder)
	engine, _ := startEngine(t, folder)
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
	go func() {
		waitForNoEcho(t, program)
		typed(codes.New())
		for !echo(t, program) {
			time.Sleep(time.Millisecond)
		}
		typed("y")
	}()
	r := runWith(t, program, "--home", folder, "compare", filepath.Join(local, "music"), id+":backup")
	if r.code != exitOK {
		t.Fatalf("compare: %+v\n%s", r, engine.out.String())
	}
	contains(t, "compare", r.errOut, "wants something from you before it lets you in.", "  Verification code: ", "Copy 10 files to backup (", "? [y/N] ", "!goes on by itself")
	wantTree(t, filepath.Join(remote, "backup"), tree)
	if answers, wrong := codes.Seen(); len(answers) != 1 || wrong != 0 {
		t.Errorf("the server has got %q, %d of them wrong", answers, wrong)
	}
	if r := (&fakeEngine{home: folder}).run(t, "", "engine", "stop"); r.code != exitOK {
		t.Fatalf("stop: %+v", r)
	}
	engine.waitForExit(t, exitOK)
}
