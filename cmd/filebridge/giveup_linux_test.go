package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// waitsForever is a run that was cancelled while its server was asked for something.
func waitsForever() *wire.Run {
	r := planned()
	r.State, r.Seen = wire.RunWorking, ""
	r.Reason, r.WaitsSince = &wire.ErrorPayload{Code: wire.CodeInUse, Message: "a rename is still on its way"}, ptr(time.Now())
	r.Unanswered = &wire.Unanswered{Servers: []string{"NAS"}, Renames: 3, Deletions: 2}
	return &r
}

// Only a person can know that a server never comes back. The command says what can still happen there and gives nothing up without a yes, and a script has to
// say it in so many words.
func TestRunsCancelGiveUp(t *testing.T) {
	const question = "“NAS” has not answered since today "
	const happens = ". It may still rename 3 files or folders and delete 2. filebridge will not notice.\nEnd the run without waiting? [y/N] "
	cancels, givesUp := []string{"cancel r_1"}, []string{"cancel r_1", "give up r_1"}
	for name, test := range map[string]struct {
		typed   string
		args    []string
		calls   []string
		code    int
		isAsked bool
	}{
		"yes":            {"y\n", []string{"r_1", "--give-up"}, givesUp, exitOK, true},
		"no":             {"n\n", []string{"r_1", "--give-up"}, cancels, exitError, true},
		"enter":          {"\n", []string{"r_1", "--give-up"}, cancels, exitError, true},
		"without asking": {"", []string{"r_1", "--give-up", "--yes"}, givesUp, exitOK, false},
		"json":           {"y\n", []string{"r_1", "--give-up", "--json"}, nil, exitUsage, false},
		"only a yes":     {"y\n", []string{"r_1", "--yes"}, nil, exitUsage, false},
	} {
		atWork := waitsForever()
		atWork.Unanswered = nil
		c := newComparison(t, *atWork)
		c.waits = waitsForever()
		r := c.atTheTerminal(t, test.typed, append([]string{"runs", "cancel"}, test.args...)...)
		if calls := c.called(); r.code != test.code || !slices.Equal(calls, test.calls) || strings.Contains(r.errOut, question) != test.isAsked || strings.Contains(r.errOut, happens) != test.isAsked {
			t.Errorf("%s: %q, %d\n%s%s", name, calls, r.code, r.out, r.errOut)
		}
		if test.code == exitOK {
			contains(t, name, r.out+r.errOut, "r_1: cancelled, 3 of 1,256 steps done, 5 failed\n", "See what has failed, and where to look for it: "+c.home+" runs show r_1\n")
		}
	}

	// Without the option, the command says how it ends. Who says it later does not wait once more.
	c := newComparison(t, *waitsForever())
	c.waits = waitsForever()
	r := c.run(t, "", "runs", "cancel", "r_1")
	contains(t, "a run that waits", r.out+r.errOut, "r_1: waiting: a rename is still on its way\n", "If it never comes back, end the run without waiting: "+c.home+" runs cancel r_1 --give-up\n")
	if r := c.run(t, "", "runs", "cancel", "r_1", "--give-up"); r.code != exitUsage || !strings.Contains(r.errOut, "add --yes") {
		t.Errorf("without a terminal: %+v", r)
	}
	c.run(t, "", "runs", "cancel", "r_1", "--give-up", "--yes")
	if calls := c.called(); !slices.Equal(calls, givesUp) {
		t.Errorf("the engine has got %q", calls)
	}
}

func TestJobsRemoveGiveUp(t *testing.T) {
	for typed, isGone := range map[string]bool{"y\n": true, "n\n": false} {
		c := newComparison(t)
		c.all[0].LastRun = waitsForever()
		r := c.atTheTerminal(t, typed, "jobs", "rm", "Pictures", "--give-up")
		want := []string{"give up r_1", "remove j_1"}
		if !isGone {
			want = nil
		}
		if calls := c.called(); !slices.Equal(calls, want) || (r.code == exitOK) != isGone || !strings.Contains(r.errOut, "End the run without waiting? [y/N] ") {
			t.Errorf("%q: %q, %+v", typed, calls, r)
		}
	}
	c := newComparison(t) // nothing waits, so there is nothing to ask
	if r, calls := c.run(t, "", "jobs", "rm", "Pictures", "--give-up", "--yes"), c.called(); r.code != exitOK || !slices.Equal(calls, []string{"remove j_1"}) {
		t.Errorf("%q, %+v", calls, r)
	}
}

func TestWhatCanStillHappen(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.Local)
	since := now.Add(-time.Hour)
	for want, r := range map[string]wire.Run{
		"“NAS” has not answered since today 11:00. It may still rename 1 file or folder. filebridge will not notice.":                                      {WaitsSince: &since, Unanswered: &wire.Unanswered{Servers: []string{"NAS"}, Renames: 1}},
		"“NAS” and “Cloud” have not answered. They may still delete 1,200 files or folders, replace 1 file and make 2 copies. filebridge will not notice.": {Unanswered: &wire.Unanswered{Servers: []string{"NAS", "Cloud"}, Deletions: 1200, Replacements: 1, Copies: 2}},
		"The server has not answered. No file there can change any more, but an unfinished copy can stay.":                                                 {Unanswered: &wire.Unanswered{}},
	} {
		if got := whatCanStillHappen(r, now); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
