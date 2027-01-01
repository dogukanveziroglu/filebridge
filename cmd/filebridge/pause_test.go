package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakePauses keeps what it gets.
type fakePauses struct {
	mu    sync.Mutex
	is    wire.Pause
	asked []wire.NewPause
}

func (f *fakePauses) Paused() wire.Pause {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.is
}

func (f *fakePauses) PauseAll(_ context.Context, n wire.NewPause) (wire.Pause, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, n)
	if n.Until == "25:00" {
		return wire.Pause{}, wire.Errorf(wire.CodeBadRequest, "%q is no time of the day; write it like 08:00", n.Until).WithField("until")
	}
	f.is = wire.Pause{Paused: true, Since: new(time.Now())}
	if n.Seconds > 0 || n.Until != "" {
		f.is.Until = new(time.Date(2034, 12, 31, 8, 0, 0, 0, time.Local))
	}
	return f.is, nil
}

func (f *fakePauses) ResumeAll(context.Context) (wire.Pause, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.is = wire.Pause{}
	return f.is, nil
}

func (f *fakePauses) SubscribePause(func(wire.Pause)) {}

func TestPauseCommand(t *testing.T) {
	f := startFake(t)
	for _, step := range []struct {
		args []string
		code int
		out  string // all of it
		err  string // a part
	}{
		{args: []string{"pause"}, out: "Everything is paused. Go on with: filebridge resume\n"},
		{args: []string{"pause", "--for", "90m"}, out: "Everything is paused until 2034-12-31 08:00:00. Go on with: filebridge resume\n"},
		{args: []string{"pause", "--until", "08:00"}, out: "Everything is paused until 2034-12-31 08:00:00. Go on with: filebridge resume\n"},
		{args: []string{"pause", "--until", "25:00"}, code: exitError, err: "is no time of the day"},
		{args: []string{"pause", "--for", "0s"}, code: exitUsage, err: "--for needs a time"},
		{args: []string{"pause", "--until", ""}, code: exitUsage, err: "--until needs a time of the day"},
		{args: []string{"pause", "--for", "1h", "--until", "08:00"}, code: exitUsage, err: "do not go together"},
		{args: []string{"resume"}, out: "Everything goes on.\n"},
		{args: []string{"resume"}, out: "Everything goes on.\n"},
	} {
		got := f.run(t, "", step.args...)
		if got.out = strings.ReplaceAll(got.out, " --home "+f.home, ""); got.code != step.code || got.out != step.out {
			t.Errorf("%v: code %d\n%s%s", step.args, got.code, got.out, got.errOut)
		}
		contains(t, "the error", got.errOut, step.err)
	}
	if want := []wire.NewPause{{}, {Seconds: 5400}, {Until: "08:00"}, {Until: "25:00"}}; !slices.Equal(f.allPauses.asked, want) {
		t.Errorf("the engine has heard %+v", f.allPauses.asked)
	}
	f.run(t, "", "pause")
	if got := f.run(t, "", "status"); !strings.Contains(got.out, "Paused:  everything; go on with: ") {
		t.Errorf("the status: %s", got.out)
	}
}

// allPaused is why everything waits.
var allPaused = &wire.ErrorPayload{Code: wire.CodePaused, Message: "everything is paused", Retryable: true}

// A command in a script does not wait for the end of a pause that nobody knows of. Its work stays, and it says so with a code of its own.
func TestCommandsDuringAPause(t *testing.T) {
	waits := transferIn(wire.TransferWaiting, 3)
	waits.Reason = allPaused
	erasing := taking(wire.OperationErase, wire.TransferWaiting, 1)
	erasing.Reason = allPaused
	for name, test := range map[string]struct {
		args  []string
		begin wire.Transfer
	}{
		"a copy":             {[]string{"cp", "c_1:docs", "/srv/copy"}, waits},
		"what goes for good": {[]string{"trash", "delete", "e_1", "--yes"}, erasing},
	} {
		t.Run(name, func(t *testing.T) {
			f := startFake(t)
			f.allPauses.is = wire.Pause{Paused: true, Until: new(time.Date(2034, 12, 31, 8, 0, 0, 0, time.Local))}
			f.queue.set(test.begin)
			r := f.run(t, "", append(test.args, "--give-up-after", "1h")...)
			if r.code != exitPaused || f.queue.called("pause t_1") || f.queue.called("cancel t_1") {
				t.Errorf("got %+v after the calls %q", r, f.queue.calls)
			}
			contains(t, name, r.errOut, "everything is paused until 2034-12-31 08:00:00, so the transfer waits\n", "It goes on by itself after that, or now with: ", " resume\n", "transfers cancel t_1\n")
		})
	}
	// The next night finds the transfer of the last one, which still waits. If another one is in the way, what this one was to do does not come by itself.
	waits.Operation, waits.Sources, waits.OnConflict = wire.OperationCopy, waits.Sources[:1], wire.Update
	inTheWay := wire.Errorf(wire.CodeInUse, "docs is in the way of another transfer")
	inTheWay.Details = &wire.Details{Transfer: "t_1"}
	for name, test := range map[string]struct {
		args []string
		code int
		text string
	}{
		"the next night":   {[]string{"cp", "--update", "c_1:docs", "/srv/copy"}, exitPaused, "so the transfer t_1, which does the same as this one, waits\n"},
		"another rule":     {[]string{"cp", "--replace", "c_1:docs", "/srv/copy"}, exitError, "The transfer t_1 waits, because everything is paused, and it is in the way of this one. Go on with: "},
		"more files":       {[]string{"cp", "--update", "c_1:docs", "c_1:a.txt", "/srv/copy"}, exitError, "docs is in the way of another transfer"},
		"another folder":   {[]string{"cp", "--update", "c_1:docs", "/srv/other"}, exitError, "docs is in the way of another transfer"},
		"what goes away":   {[]string{"rm", "c_1:docs"}, exitError, "docs is in the way of another transfer"},
		"to another place": {[]string{"mv", "c_1:docs", "/srv/copy"}, exitError, "docs is in the way of another transfer"},
	} {
		f := startFake(t)
		f.allPauses.is = wire.Pause{Paused: true}
		f.queue.set(waits)
		f.queue.fail = map[string]error{"create": inTheWay}
		if r := f.run(t, "", test.args...); r.code != test.code || !strings.Contains(r.errOut, test.text) {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// The pause has just ended, and the transfer does not say so yet.
	f := startFake(t)
	f.queue.set(waits, waits, transferIn(wire.TransferFinished, 10))
	if r := f.run(t, "", "cp", "c_1:docs", "/srv/copy"); r.code != exitOK {
		t.Errorf("right after the end: %+v", r)
	}
}

func TestRunsDuringAPause(t *testing.T) {
	waits := func(r wire.Run, by wire.RunBy) wire.Run {
		r.By, r.Reason = by, allPaused
		return r
	}
	working := planned()
	working.State, working.Steps.Done = wire.RunWorking, 3
	night := []string{"run", "Pictures", "--yes"}
	for name, test := range map[string]struct {
		args  []string
		step  wire.Run
		calls []string
		texts []string
	}{
		"a script, before the look": {night, waits(looking(), wire.ByScript), []string{"compare j_1 true"}, []string{"The run r_1 goes on by itself after that", "so the comparison waits\n"}},
		"a script, during the work": {night, waits(working, wire.ByScript), []string{"compare j_1 true"}, []string{"The run r_1 goes on by itself after that"}},
		"a person, before the look": {[]string{"run", "Pictures"}, waits(looking(), wire.ByPerson), []string{"compare j_1 false", "cancel r_1"}, []string{"The comparison was ended, and nothing was changed.", "so the comparison was not made\n", "!goes on by itself"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newComparison(t, test.step)
			c.allPauses.is = wire.Pause{Paused: true}
			r := c.run(t, "", test.args...)
			if r.code != exitPaused || !slices.Equal(c.called(), test.calls) {
				t.Errorf("got %d, the engine has got %q", r.code, c.called())
			}
			contains(t, name, r.errOut, test.texts...)
		})
	}

	// The next night finds the run of the last one, which still waits. It does the same, so there is no second one.
	c := newComparison(t, waits(looking(), wire.ByScript))
	c.allPauses.is = wire.Pause{Paused: true}
	inTheWay := wire.Errorf(wire.CodeInUse, "“Pictures” is being compared already")
	inTheWay.Details = &wire.Details{Run: "r_1"}
	c.fail = map[string]error{"compare": inTheWay}
	if r := c.run(t, "", night...); r.code != exitPaused || !strings.Contains(r.errOut, "so the run r_1 of these two folders waits\n") {
		t.Errorf("the next night: %+v", r)
	}
}
