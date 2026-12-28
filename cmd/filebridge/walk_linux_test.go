package main

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestFindAsksAboutRequests(t *testing.T) {
	asks, done := wire.Walk{State: wire.WalkAsks, Requests: 10_000, IsProven: true}, wire.Walk{State: wire.WalkDone, IsProven: true, Hits: found("docs/a")}
	for typed, agrees := range map[string]bool{"y\n": true, " Yes\n": true, "\n": false, "n\n": false, "\x04": false} {
		f := startFake(t)
		f.walks.answers = []wire.Walk{asks, done}
		r := f.at(t, typed, "find", "c_1:docs")
		contains(t, "the question", r.errOut, "This has sent 10,000 requests, and the service may charge for them. Go on? [y/N] ")
		if agrees != (r.out == "c_1:docs/a\n") || agrees != (r.code == exitOK) || agrees != (f.walks.allowed == 1) || len(f.walks.stopped) != 1 ||
			!agrees && !strings.HasSuffix(r.errOut, "filebridge: stopped after 10,000 requests, so there can be more\n") {
			t.Errorf("%q: got %+v, and %d answers", typed, r, f.walks.allowed)
		}
	}
}

func TestTrustInTheMiddleOfASearch(t *testing.T) {
	f := startFake(t)
	f.challenge = &wire.Challenge{ID: "ch", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey}
	waits := wire.Walk{State: wire.WalkWaiting, Reason: &wire.ErrorPayload{Code: wire.CodeTrustRequired, Message: "the key is new", Details: &wire.Details{Challenge: f.challenge}}}
	f.walks.answers = []wire.Walk{waits, {State: wire.WalkDone, IsProven: true, Hits: found("docs/a")}}
	r := f.at(t, "yes\n", "find", "c_1:docs")
	if contains(t, "question", r.errOut, "nas.example:22", newKey); r.out != "c_1:docs/a\n" || r.code != exitOK || f.decision != wire.DecisionAccept || len(f.walks.stopped) != 1 {
		t.Errorf("got %+v, and the decision %q", r, f.decision)
	}
	f.walks.answers = []wire.Walk{waits}
	if r := f.run(t, "", "find", "c_1:docs"); r.code != exitError || !strings.Contains(r.errOut, "trust ch") {
		t.Errorf("without a terminal: %+v", r)
	}
}

// "Counting ..." is for somebody who sees nothing for a while. It must not stand in a question, behind which the user types.
func TestCountingIsNotInAQuestion(t *testing.T) {
	countPause = 0
	t.Cleanup(func() { countPause = time.Second })
	challenge := &wire.Challenge{ID: "ch", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey}
	waits := wire.Walk{State: wire.WalkWaiting, Reason: &wire.ErrorPayload{Code: wire.CodeTrustRequired, Message: "the key is new", Details: &wire.Details{Challenge: challenge}}}
	asks, works, done := wire.Walk{State: wire.WalkAsks, Requests: 10_000}, wire.Walk{State: wire.WalkWorking}, wire.Walk{State: wire.WalkDone, IsProven: true}
	for name, test := range map[string]struct {
		answers []wire.Walk
		typed   string
		says    int
	}{
		"a key":           {[]wire.Walk{waits, done}, "yes\n", 0},
		"the cost":        {[]wire.Walk{asks, done}, "y\n", 0},
		"it only works":   {[]wire.Walk{works, works, works, done}, "", 1},
		"first it asks":   {[]wire.Walk{waits, works, asks, works, done}, "yes\ny\n", 1},
		"it is there now": {[]wire.Walk{done}, "", 0},
	} {
		f := startFake(t)
		f.challenge, f.walks.answers = challenge, test.answers
		user, program := openTerminal(t)
		if _, err := user.WriteString(test.typed); err != nil {
			t.Fatal(err)
		}
		screen := make(chan string)
		go func() {
			text, _ := io.ReadAll(user) // the end of a terminal is an error
			screen <- string(text)
		}()
		code := run(t.Context(), []string{"--home", f.home, "size", "c_1:docs"}, program, program, program)
		program.Close()
		if text := <-screen; code != exitOK || strings.Count(text, "Counting ...") != test.says || !strings.Contains(text, "0 B in 0 files") {
			t.Errorf("%s: code %d with %q", name, code, text)
		}
	}
}
