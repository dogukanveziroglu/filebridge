package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the comparison of two folders: it begins one, shows the plan, asks, and follows the work. See docs/design/sync.md, section 9.

// aboutCompared is what somebody has to know before any comparison, and stands in the help of each command that begins one.
const aboutCompared = `The engine reads both folders, changes nothing, and says what is different and what would happen. At a
terminal it asks before it does anything. Without one, and with --json, it only looks.

What is replaced or deleted goes to the trash beside its old place, a folder with the name
.filebridge-trash or filebridge-trash. "filebridge trash --run RUN" shows it, and "filebridge trash
restore" puts it back.

If a plan looks like an accident, for example because the original is empty or because very many files
would be deleted, nothing is asked. The command says STOP, and how to go on with "filebridge runs start".
That is for one plan, once: no option says in advance that everything may go.

With --yes, a run begins without a person: it asks nothing, and does what nobody has to decide. It
replaces and deletes only what is still as it was after the last run of the same two folders, so the
first one only copies what is new. What looks like an accident waits, and the rest is done; if that is
about everything, the run is stopped.

A plan of the two folders that waits gives way to a run with --yes. But if somebody has decided
something in it, --yes does nothing for a day after the last look at it, and says how to begin or to end
that plan. After that, of the decisions only those stay that leave something out for good.

Ctrl+C ends the comparison as long as it reads, and pauses the work. "filebridge runs resume" goes on
with that. If the engine is stopped or crashes, a run goes on when it is started again.

If a server does not answer, the command waits until it does, also for days. In a script, use
--give-up-after: when the time is over, it does the same as Ctrl+C and ends with 5. The next command
with --yes goes on with a run that was paused like that, and compares the two folders again after it.

The exit code is 0 if nothing is left to do. It is 4 if nothing has failed, but there are differences
that nobody has decided, files that need somebody, or no file at all in the original. It is 1 if something has failed, or if the run was
stopped, paused or cancelled, 5 if the time of --give-up-after was over, and 6 if everything is paused
("filebridge pause"). With --yes, the run goes on by itself after that, and otherwise it is ended.

With --json, the output at the end is that of "filebridge runs show RUN --json", without the entries.`

// comparing is how a command compares.
type comparing struct {
	onlyLook, yes bool
	wait          waiting
}

func (c *comparing) flags(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&c.onlyLook, "only-look", false, "say what is different, and ask nothing")
	cmd.Flags().BoolVar(&c.yes, "yes", false, "do not ask: do what nobody has to decide, and leave the rest")
	giveUpAfterFlag(cmd, &c.wait, runIsPaused)
}

// runIsPaused says in the help what becomes of a run when the time is over.
const runIsPaused = "a comparison ends then, and work that has begun is paused"

func (c *comparing) check() error {
	if c.onlyLook && c.yes {
		return usageError{errors.New("only one of --only-look and --yes is possible")}
	}
	return nil
}

func (a *app) compareCommand() *cobra.Command {
	var how comparing
	var does ways
	c := &cobra.Command{
		Use:   "compare ORIGINAL TARGET",
		Short: "Compare two folders, and bring what is new and changed to the second one",
		Long: `Compare two folders, and bring what is new and changed in ORIGINAL to TARGET. Nothing is deleted
there without --delete-extra. A place is written as for "filebridge cp": ID:PATH, NAME:PATH, an address,
or a path on this computer.

The two folders themselves are compared. That is not so for "filebridge cp", which puts a folder into the
target. So after

  filebridge cp ~/Pictures NAS:backup

the folder with the copy is backup/Pictures, and this is the comparison:

  filebridge compare ~/Pictures NAS:backup/Pictures

With NAS:backup, every photo would be new.

The next comparison of the same two folders remembers what both had after this one. It is forgotten seven
days after its last run. To keep it, give it a name: "filebridge jobs" shows its ID, and "filebridge jobs
change ID --name NAME" makes it a job, which "filebridge run NAME" runs again.

` + aboutCompared,
		Example: `  filebridge compare ~/Pictures NAS:backup/Pictures
  filebridge compare --delete-extra --leave-out '*.tmp' ~/Documents NAS:Documents
  filebridge compare --only-look NAS:Documents ~/Documents`,
		Args: usage(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := how.check(); err != nil {
				return err
			}
			n := wire.NewJob{Mode: wire.ModeCopy, LeaveOut: does.leaveOut}
			mode, err := does.mode()
			if err != nil {
				return err
			}
			n.Mode = cmp.Or(mode, n.Mode)
			return a.inTime(cmd.Context(), how.wait, func(ctx context.Context) (err error) {
				if n.A, n.B, err = a.sidesIn(ctx, args); err != nil {
					return err
				}
				var j wire.Job
				path := "/v1/jobs"
				if how.yes { // it can be the comparison of somebody who has decided something in its plan
					path += "?unseen=true"
				}
				if err := a.makesAfterThePaused(ctx, how, path, n, &j); err != nil {
					return a.besideAPlan(ctx, err)
				}
				return a.compare(ctx, j, how)
			})
		},
	}
	does.modeFlags(c)
	c.Flags().StringArrayVar(&does.leaveOut, "leave-out", nil, "leave out what matches this `pattern`, such as '*.tmp', cache/ or /docs/drafts; can be repeated")
	how.flags(c)
	return c
}

func (a *app) runCommand() *cobra.Command {
	var how comparing
	c := &cobra.Command{
		Use:   "run NAME",
		Short: "Compare the two folders of a job, and bring over what is new and changed",
		Long: `Compare the two folders of a job, and do what the job says. "filebridge jobs" shows the names.

` + aboutCompared,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := how.check(); err != nil {
				return err
			}
			return a.inTime(cmd.Context(), how.wait, func(ctx context.Context) error {
				j, err := a.job(ctx, args[0])
				if err != nil {
					return err
				}
				return a.compare(ctx, j, how)
			})
		},
	}
	how.flags(c)
	return c
}

// sidesIn reads the two folders of a command.
func (a *app) sidesIn(ctx context.Context, args []string) (original, target wire.Location, err error) {
	if original, err = a.parseTarget(ctx, args[0]); err == nil {
		target, err = a.parseTarget(ctx, args[1])
	}
	return original, target, err
}

func jobPath(id, rest string) string { return "/v1/jobs/" + url.PathEscape(id) + rest }
func runPath(id, rest string) string { return "/v1/runs/" + url.PathEscape(id) + rest }

// makes sends a request that makes something, as begin does it for a transfer: with a Ctrl+C in between, somebody would not know whether it is there.
func (a *app) makes(ctx context.Context, route string, body, answer any) error {
	return a.withTrust(ctx, func() error {
		if _, err := a.call(ctx, http.MethodGet, "/v1/engine", nil, nil); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		longer, cancel := outlive(ctx)
		defer cancel()
		_, err := a.call(longer, http.MethodPost, route, body, answer)
		return err
	})
}

// makesAfterThePaused is makes for a comparison. If a run of the same two folders is in the way that a command with --yes has begun, and that was paused in the
// middle of its work, the next one with --yes goes on with it first: otherwise one night in which the server was away would block all nights after it. What
// a person has begun stays as it is, and the error says so.
func (a *app) makesAfterThePaused(ctx context.Context, how comparing, route string, body, answer any) error {
	err := a.makes(ctx, route, body, answer)
	e, ok := errors.AsType[*wire.Error](err)
	if !how.yes || !ok || e.Code != wire.CodeInUse || e.Details == nil || e.Details.Run == "" {
		return err
	}
	var r wire.Run
	_, callErr := a.call(ctx, http.MethodGet, runPath(e.Details.Run, ""), nil, &r)
	if callErr == nil && r.By == wire.ByScript && r.Reason != nil && r.Reason.Code == wire.CodePaused {
		if err := a.allIsPaused(ctx, "the run "+r.ID+" of these two folders"); err != nil { // that of the night before, and it does the same as this one would
			return err
		}
	}
	if callErr != nil || !isPaused(r) || r.By != wire.ByScript {
		return err
	}
	var j wire.Job
	if _, err := a.call(ctx, http.MethodGet, jobPath(r.Job, ""), nil, &j); err != nil {
		return err
	}
	say(a.errOut, "The run %s was paused before its end. It goes on first, and then the two folders are compared again.\n", r.ID)
	if err := a.makes(ctx, runPath(r.ID, "/resume"), nil, &r); err != nil {
		return err
	}
	if r, err = a.goWith(ctx, j, r.ID, hasEndedRun, how.wait); err != nil {
		return err
	}
	if !a.json {
		say(a.out, "%s: %s\n", r.ID, describeRun(r, time.Now()))
	}
	return a.makes(ctx, route, body, answer)
}

// compare begins a run of a job and goes with it as far as this command may.
func (a *app) compare(ctx context.Context, j wire.Job, how comparing) error {
	var r wire.Run
	if err := a.makesAfterThePaused(ctx, how, jobPath(j.ID, "/compare"), wire.NewRun{Unseen: how.yes}, &r); err != nil {
		return a.besideAPlan(ctx, err)
	}
	if how.yes {
		r, err := a.goWith(ctx, j, r.ID, hasEndedRun, how.wait)
		if err != nil {
			return err
		}
		return a.reportRun(ctx, j, r, false)
	}
	r, err := a.goWith(ctx, j, r.ID, func(r wire.Run) bool { return r.State == wire.RunReady || hasEndedRun(r) }, how.wait)
	switch {
	case err != nil:
		return err
	case hasEndedRun(r):
		return a.reportRun(ctx, j, r, false)
	case a.json:
		if err := a.show(ctx, http.MethodGet, runPath(r.ID, ""), nil, nil); err != nil {
			return err
		}
		return endedError{"there are differences, and nothing was changed", exitSkipped}
	}
	s := a.sidesOf(ctx, j)
	if err := a.printPlan(ctx, r, s); err != nil {
		return err
	}
	will := tallyOf(r)
	if !how.onlyLook && a.atTerminal() && len(r.Brakes) == 0 && will.steps() > 0 {
		say(a.errOut, "\n%s? [y/N] ", will.text(s))
		switch err := a.agrees(ctx, ""); {
		case errors.Is(err, context.DeadlineExceeded):
			say(a.errOut, "\n")
			a.sayHowToGoOn(r, will, s)
			return endedError{"gave up after " + how.wait.words + "; nobody has answered, and nothing was changed", exitGaveUp}
		case ctx.Err() != nil:
			return err
		case err == nil:
			return a.startRun(ctx, j, r, wire.StartRun{Seen: r.Seen}, how.wait)
		}
	}
	a.sayHowToGoOn(r, will, s)
	return endedError{"nothing was changed", exitSkipped}
}

// besideAPlan names the plan that a run without a person does not replace, because somebody has decided something in it. Every other error stays as it is.
func (a *app) besideAPlan(ctx context.Context, err error) error {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeNeedsAnswer || e.Details == nil || e.Details.Run == "" {
		return err
	}
	var r wire.Run
	if err := a.show(ctx, http.MethodGet, runPath(e.Details.Run, ""), nil, &r); err != nil {
		return err
	}
	if !a.json {
		begin := "start"
		if r.State == wire.RunPaused { // while files of the plan were read
			begin = "resume"
		}
		say(a.out, "Look at the plan with: %s\nGo on with it: %s\nEnd it with: %s\n", a.command("runs", "show", r.ID), a.command("runs", begin, r.ID), a.command("runs", "cancel", r.ID))
	}
	return endedError{fmt.Sprintf("nothing was done, because somebody has decided something in the plan %s and has not begun it yet", r.ID), exitSkipped}
}

// startRun begins the work of a plan and goes with it to its end.
func (a *app) startRun(ctx context.Context, j wire.Job, r wire.Run, answer wire.StartRun, wait waiting) error {
	if err := a.makes(ctx, runPath(r.ID, "/start"), answer, &r); err != nil {
		return err
	}
	r, err := a.goWith(ctx, j, r.ID, hasEndedRun, wait)
	if err != nil {
		return err
	}
	return a.reportRun(ctx, j, r, true)
}

func hasEndedRun(r wire.Run) bool { return r.State == wire.RunEnded }

// isPaused also counts a run that still waits for the answer of a server before it stands still. It goes on in the same way.
func isPaused(r wire.Run) bool { return r.State == wire.RunPaused || r.Pausing }

// graceOfRuns is grace for a run. If a server is silent, the engine only answers after ten seconds that the run pauses, and a command that has gone by then
// would say that it could not be stopped.
const graceOfRuns = grace + 5*time.Second

// goWith waits until a run has come somewhere, and shows how far it is. If that does not happen, the error says why, and what became of the run. ctx ends
// with a Ctrl+C or when the time of wait is over, and both do the same with the run.
func (a *app) goWith(ctx context.Context, j wire.Job, id string, until func(wire.Run) bool, wait waiting) (wire.Run, error) {
	f := runFollower{app: a, progress: a.newProgress(), until: until, job: j}
	err := a.withTrust(ctx, func() error { return f.follow(ctx, id) })
	switch {
	case err == nil:
		return f.last, nil
	case isAllPaused(err) && f.last.By == wire.ByPerson && f.last.State == wire.RunLooking: // nobody would see its plan
		if _, err := a.call(ctx, http.MethodPost, runPath(id, "/cancel"), nil, &f.last); err != nil {
			return f.last, err
		}
		say(a.errOut, "The comparison was ended, and nothing was changed. Go on with everything: %s\n", a.command("resume"))
		return f.last, endedError{strings.Replace(err.Error(), "waits", "was not made", 1), exitPaused}
	case isAllPaused(err):
		say(a.errOut, "The run %s goes on by itself after that, or now with: %s\nGive it up with: %s\n", id, a.command("resume"), a.command("runs", "cancel", id))
		return f.last, err
	case ctx.Err() == nil:
		say(a.errOut, "The run %s goes on by itself as soon as it can. See how it goes with: %s\nGive it up with: %s\n",
			id, a.command("runs", "show", id), a.command("runs", "cancel", id))
		return f.last, err
	}
	// While it reads, nothing is lost. What it has done of its work is worth something, and nobody wants to begin with that again. The last answer is from
	// before the Ctrl+C, and the run can have begun its work since.
	longer, cancel := outliveBy(ctx, graceOfRuns)
	defer cancel()
	r := f.last
	_, callErr := a.call(longer, http.MethodGet, runPath(id, ""), nil, &r)
	step := "/pause"
	if r.State == wire.RunLooking || r.State == wire.RunReady {
		step = "/cancel"
	}
	if callErr == nil && !hasEndedRun(r) {
		_, callErr = a.call(longer, http.MethodPost, runPath(id, step), nil, &r)
	}
	switch hasBegun := r.Steps.Done+r.Steps.Failed > 0; {
	case callErr != nil:
		say(a.errOut, "The run %s could not be stopped and may go on: %s\nSee how it goes with: %s\n", id, callErr, a.command("runs", "show", id))
		return f.last, callErr
	case hasEndedRun(r) && r.Result != wire.ResultCancelled: // in the same moment
		return r, nil
	case hasEndedRun(r) && !hasBegun:
		say(a.errOut, "The comparison was ended, and nothing was changed.\n")
	case hasEndedRun(r):
		say(a.errOut, "The run was cancelled. What is done stays done. See: %s\n", a.command("runs", "show", id))
	case step == "/cancel":
		say(a.errOut, "The run stops as soon as a server has answered. See how it goes with: %s\n", a.command("runs", "show", id))
	default:
		is := "The run is paused."
		if r.State != wire.RunPaused {
			is = "The run pauses as soon as a server has answered."
		}
		say(a.errOut, "%s Go on with: %s\nGive it up with: %s\nWhat is done so far stays done.\n", is, a.command("runs", "resume", id), a.command("runs", "cancel", id))
		if r.By == wire.ByScript {
			say(a.errOut, "The next command with --yes for these two folders goes on with it by itself.\n")
		}
	}
	if missingErr := a.sayWhatIsMissing(longer, a.errOut, j, r); missingErr != nil {
		return r, missingErr
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if a.json {
			if err := a.show(longer, http.MethodGet, runPath(id, ""), nil, nil); err != nil {
				return r, err
			}
		}
		return r, wait.gaveUpRun(f.last)
	}
	return r, err
}

// runFollower is follower for a run.
type runFollower struct {
	*app
	progress *progress
	until    func(wire.Run) bool
	job      wire.Job
	asked    string
	last     wire.Run
}

// asksSomebody are the errors that no time heals. Everything else that a run waits for can end by itself, such as another run in the same folder.
var asksSomebody = []wire.Code{wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeTrustRequired, wire.CodeCodeRequired, wire.CodeSetupRequired, wire.CodePathNotFound,
	wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreUninitialised, wire.CodeStoreDamaged}

func (f *runFollower) follow(ctx context.Context, id string) error {
	defer f.progress.end()
	for pause := 50 * time.Millisecond; ; pause = min(2*pause, time.Second) {
		var r wire.Run
		if _, err := f.call(ctx, http.MethodGet, runPath(id, ""), nil, &r); err != nil {
			return err
		}
		f.last = r
		state := string(r.State)
		if r.Reason != nil {
			state += " " + string(r.Reason.Code)
		}
		f.progress.write(f.describe(ctx, r), state, time.Now())
		if f.until(r) {
			return nil
		}
		if r.Reason != nil && r.Reason.Code == wire.CodePaused {
			if err := f.allIsPaused(ctx, "the comparison"); err != nil {
				return err
			}
		}
		if r.Reason != nil && slices.Contains(asksSomebody, r.Reason.Code) {
			f.about = f.job.A.Connection
			if f.about == wire.LocalID {
				f.about = f.job.B.Connection
			} else if f.job.B.Connection != wire.LocalID && f.job.B.Connection != f.about {
				f.about = ""
			}
			reason := &wire.Error{Code: r.Reason.Code, Message: r.Reason.Message, Details: r.Reason.Details}
			// The run needs a moment to notice that somebody has answered or signed in, see follower.
			switch c := challenge(reason); {
			case c != nil && c.ID == f.asked, wantsPerson(reason) != "" && time.Since(f.signedInAt) < 5*time.Second:
			case c != nil:
				f.asked = c.ID
				return reason
			default:
				return reason
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// describe says in one line how far a run is. While it works, the transfer that is at work now says more than the number of steps: one file can take hours.
func (f *runFollower) describe(ctx context.Context, r wire.Run) string {
	text := describeRun(r, time.Now())
	if r.State != wire.RunWorking || r.Reason != nil {
		return text
	}
	var parts []wire.Transfer
	if _, err := f.call(ctx, http.MethodGet, "/v1/transfers?"+url.Values{"run": {r.ID}}.Encode(), nil, &parts); err != nil {
		return text // the run says the rest
	}
	for _, part := range parts {
		if part.State == wire.TransferActive || part.State == wire.TransferWaiting {
			return text + "; now: " + describeTransfer(part)
		}
	}
	return text
}

// describeRun says in one line what a run does, or how it has ended.
func describeRun(r wire.Run, now time.Time) string {
	if r.Reason != nil && r.State != wire.RunEnded {
		return "waiting: " + r.Reason.Message
	}
	steps := fmt.Sprintf("%s of %s done", grouped(r.Steps.Done), countLarge(r.Steps.Total, "step", "steps"))
	if r.Steps.Failed > 0 {
		steps += fmt.Sprintf(", %s failed", grouped(r.Steps.Failed))
	}
	switch {
	case r.State == wire.RunLooking:
		return describeLook(r.Look, now)
	case r.State == wire.RunReady:
		return "the plan waits for an answer"
	case r.State != wire.RunEnded && !hasPlan(r):
		return string(r.State) + " while the two folders were read"
	case r.State != wire.RunEnded:
		return string(r.State) + ", " + steps
	}
	text := map[wire.RunResult]string{wire.ResultDone: "done", wire.ResultNeedsYou: "done, but something needs you", wire.ResultStopped: "stopped", wire.ResultCancelled: "cancelled"}[r.Result]
	if r.Steps.Total > 0 {
		text += ", " + steps
	}
	if r.Reason != nil {
		text += ": " + r.Reason.Message
	}
	return text
}

// slowFolder is from when on the line names the folder that keeps a look waiting.
const slowFolder = 10 * time.Second

func describeLook(l wire.LookProgress, now time.Time) string {
	text := "Comparing: " + countLarge(l.Folders, "folder", "folders") + " read"
	if more := l.FoldersKnown - l.Folders; more > 0 {
		text += ", at least " + grouped(more) + " to go"
	}
	text += ". " + countLarge(l.FilesA+l.FilesB, "file", "files") + " so far."
	if l.Now == "" || l.NowSince == nil {
		return text
	}
	if since := now.Sub(*l.NowSince); since >= slowFolder {
		text += fmt.Sprintf(" Reading “%s” for %d seconds, %s so far.", l.Now, int(since.Seconds()), countLarge(l.NowNames, "name", "names"))
	}
	return text
}

// sides are the names of the two folders of a job in sentences. The words "A" and "B" are only for the engine.
type sides struct {
	a, b string
	job  wire.Job
}

func (a *app) sidesOf(ctx context.Context, j wire.Job) sides {
	all, _ := a.saved(ctx) // the ids have to do then
	nameA, nameB := jobs.Named(func(id string) string {
		if i := slices.IndexFunc(all, func(c wire.Connection) bool { return c.ID == id }); i >= 0 {
			return all[i].Label
		}
		return id
	}, j.A, j.B)
	return sides{nameA, nameB, j}
}

// at returns the name of a side, and that of the other one. In one direction, the target changes, so it is also the side of what stays as it is.
func (s sides) at(side string) (it, other string) {
	if side == "a" {
		return s.a, s.b
	}
	return s.b, s.a
}

// path is that of an entry as people know it.
func (s sides) path(e wire.RunEntry) string {
	at := s.job.A
	if e.A == nil {
		at = s.job.B
	}
	if at.Connection == wire.LocalID {
		return toDisk(e.Path)
	}
	return e.Path
}

// printPlan says what a look has found, and what would be done.
func (a *app) printPlan(ctx context.Context, r wire.Run, s sides) error {
	if !hasPlan(r) {
		// With the numbers so far, files would seem to be missing, and without a group, the two folders would seem to be the same.
		say(a.out, "The two folders were not compared to the end, so nobody knows yet what is different.\n")
		return a.printBrakes(ctx, r, s)
	}
	now := time.Now()
	say(a.out, "%s: %s. %s: %s%s.\n", s.a, filesOf(r.Look.FilesA, r.Look.NewestA, now), s.b, filesOf(r.Look.FilesB, r.Look.NewestB, now), notCounted(r))
	if r.Look.Equal > 0 {
		say(a.out, "%s the same.\n", countLarge(r.Look.Equal, "file is", "files are"))
	}
	for _, g := range r.Groups {
		if g.Group == "left" {
			if err := a.printLeft(ctx, r, g, s); err != nil {
				return err
			}
			continue
		}
		if g.Files == 0 && r.Steps.Total == 0 { // nobody counts folders without a file, but if nothing is to be done, they stay too
			g.To = ""
		}
		say(a.out, "%s\n", groupText(g, s))
	}
	switch {
	case len(r.Groups) > 0:
	case r.Result == wire.ResultNeedsYou: // the list of a folder lacks something, and no row can say what. A note does, below
		say(a.out, "There is no difference in what could be read, but not everything could.\n")
	case r.Look.Equal < max(r.Look.FilesA, r.Look.FilesB): // nobody shows again what somebody has once left
		say(a.out, "There is no new difference. What you have left as it is before is not shown again.\n")
	default:
		say(a.out, "There is no difference.\n")
	}
	for _, note := range r.Notes {
		say(a.out, "%s\n", note)
	}
	return a.printBrakes(ctx, r, s)
}

// hasPlan is false as long as the two folders are read, and for a run that has ended or was paused before the end of that.
func hasPlan(r wire.Run) bool {
	return len(r.Groups) > 0 || r.State == wire.RunReady || r.State == wire.RunWorking || r.Result == wire.ResultDone || r.Result == wire.ResultNeedsYou
}

// notCounted says that the target has more files than those that were counted: in the mode copy, nobody reads a folder that only the target has.
func notCounted(r wire.Run) string {
	var folders int64
	for _, g := range r.Groups {
		folders += g.Folders
	}
	if folders == 0 {
		return ""
	}
	return ", not counting what is in " + countLarge(folders, "folder", "folders") + " that only it has"
}

// filesOf says what a side has. The newest file shows people that they have swapped the two.
func filesOf(files int64, newest *time.Time, now time.Time) string {
	if files == 0 {
		return "no files"
	}
	text := countLarge(files, "file", "files")
	if newest == nil {
		return text
	}
	if files == 1 {
		return text + ", from " + dayOf(*newest, now)
	}
	return text + ", the newest from " + dayOf(*newest, now)
}

// dayOf writes a time so that people see at once how long ago it is.
func dayOf(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	switch {
	case day(at) == day(now):
		return "today " + at.Format("15:04")
	case day(at) == day(now.AddDate(0, 0, -1)):
		return "yesterday " + at.Format("15:04")
	case at.Year() == now.Year():
		return at.Format("2 January")
	}
	return at.Format("2 January 2006")
}

// groupText is what a plan does with one group of entries. The texts are those of the design.
func groupText(g wire.GroupCount, s sides) string {
	it, other := s.at(g.To)
	isOne := g.Files == 1
	n := func(one, many string) string { return countLarge(g.Files, one, many) }
	word := func(one, many string) string {
		if isOne {
			return one
		}
		return many
	}
	them, stay := word("it", "them"), word("it stays", "they stay")
	what, does, isCopied := "", "", false
	switch g.Group {
	case "new":
		what, does, isCopied = n("new file", "new files"), "copy "+them+" to "+it, true
	case "changed":
		what, does, isCopied = n("changed file", "changed files"), "replace "+them+" in "+it, true
	case "moved":
		what, does = n("file has", "files have")+" another name or place", "rename "+them+" in "+it
	case "returns":
		what, does, isCopied = n("file is", "files are")+" missing in "+it+", where "+word("it was", "they were")+" deleted", word("it comes", "they come")+" back", true
	case "kind":
		what, does, isCopied = n("name is", "names are")+" a file at one side and a folder at the other", "what "+it+" has goes to its trash, and that of "+other+" is copied there", true
	case "older":
		what, does, isCopied = n("file is", "files are")+" newer in "+it, "replace "+them+" with the older "+word("one", "ones"), true
	case "other_changed":
		what, does, isCopied = n("file was", "files were")+" changed in "+it, "replace "+them+" with "+word("that", "those")+" of "+other, true
	case "gone":
		what, does = filesAndFolders(g)+" "+word("was", "were")+" deleted in "+other, "delete "+them+" in "+it
		if g.Folders > 0 { // nobody has read these, so one of them can just have another name in the original
			what = filesAndFolders(g) + " " + word("is", "are") + " gone from " + other
		}
	case "only_there":
		what, does = filesAndFolders(g)+" that "+word("is", "are")+" only in "+it, "delete "+them+" there"
	case "conflict":
		return n("file is", "files are") + " different at the two sides, and no rule says which one is right"
	case "unclear":
		what = n("file has", "files have") + " the same size at both sides, and nobody can tell whether " + word("it is", "they are") + " the same"
		if g.To == "" || g.Undone >= g.Files {
			return what
		}
		does, isCopied = "replace "+them+" in "+it, true // somebody has said so
	default:
		return n("file", "files") + ": " + g.Group // of a newer engine
	}
	if g.Files == 0 { // the group has only folders, and they are not counted
		what, does, isCopied = "New folders", "make them in "+it, false
		if g.Group == "gone" || g.Group == "only_there" {
			what, does = "Folders without files are only in "+it, "delete them there"
		}
	}
	switch {
	case g.To == "" || g.Undone > 0 && g.Undone >= g.Files:
		if g.To != "" && (g.Group == "new" || g.Group == "returns") {
			stay = word("it is", "they are") + " not copied"
		}
		return what + ": " + stay
	case isCopied && g.Bytes > 0:
		does += ", " + units.Size(g.Bytes)
	}
	if g.Undone > 0 {
		does += fmt.Sprintf(" (but not %s of them)", grouped(g.Undone))
	}
	return what + ": " + does
}

// filesAndFolders counts the files of a group, and the folders in it that nobody has read.
func filesAndFolders(g wire.GroupCount) string {
	folders := countLarge(g.Folders, "folder", "folders")
	switch g.Folders {
	case 0:
		return countLarge(g.Files, "file", "files")
	case g.Files:
		return folders
	}
	return countLarge(g.Files-g.Folders, "file", "files") + " and " + folders
}

// mostLeft is how many things that cannot be compared or copied a plan names.
const mostLeft = 5

// printLeft names what nothing can happen with, each with its reason.
func (a *app) printLeft(ctx context.Context, r wire.Run, g wire.GroupCount, s sides) error {
	var page wire.RunEntries
	if _, err := a.call(ctx, http.MethodGet, entriesPath(r.ID, url.Values{"group": {"left"}}), nil, &page); err != nil {
		return err
	}
	all := page.Entries
	things := max(g.Files, int64(len(all)))
	say(a.out, "%s cannot be compared or copied:\n", countLarge(things, "thing", "things"))
	for i, e := range all {
		if i == mostLeft {
			say(a.out, "  … and more: %s\n", a.command("runs", "show", r.ID, "--group", "left"))
			break
		}
		say(a.out, "  %s: %s\n", s.path(e), reasonOf(e))
	}
	return nil
}

func reasonOf(e wire.RunEntry) string {
	if e.Error == nil {
		return "no reason is known"
	}
	return cmp.Or(e.Error.Message, string(e.Error.Code))
}

func entriesPath(run string, filter url.Values) string {
	return runPath(run, "/entries?"+filter.Encode())
}

// isForAll reports whether nothing of a plan can be done as long as nobody has accepted a brake. The others hold back only a part.
func isForAll(b wire.Brake) bool {
	return b.Kind == wire.BrakeEmpty && !b.Held || b.Kind == wire.BrakeNoRoom || b.Kind == wire.BrakeOtherSide && b.Folder == ""
}

// printBrakes says what looks like an accident, and what would go on because of it.
func (a *app) printBrakes(ctx context.Context, r wire.Run, s sides) error {
	for _, b := range r.Brakes {
		text := brakeText(b, s)
		if loser := b.Side; b.Kind == wire.BrakeManyDeleted || b.Kind == wire.BrakeEmpty {
			if b.Kind == wire.BrakeEmpty {
				loser = map[string]string{"a": "b", "b": "a"}[b.Side]
			}
			names, err := a.firstDeleted(ctx, r, loser, s)
			if err != nil {
				return err
			}
			if names != "" {
				text += " The first ones: " + names
			}
		}
		if b.Held {
			text += " Nobody has accepted that since."
		}
		say(a.out, "\nSTOP: %s\n", text)
	}
	return nil
}

// firstDeleted names some of the files that would go at a side.
func (a *app) firstDeleted(ctx context.Context, r wire.Run, side string, s sides) (string, error) {
	const most = 3
	var names []string
	isMore := false
	for _, group := range []string{"gone", "only_there"} {
		var page wire.RunEntries
		if _, err := a.call(ctx, http.MethodGet, entriesPath(r.ID, url.Values{"group": {group}, "to": {side}}), nil, &page); err != nil {
			return "", err
		}
		isMore = isMore || page.Next != nil
		for _, e := range page.Entries {
			if len(names) == most {
				isMore = true
				break
			}
			name := s.path(e)
			if e.Kind == wire.Folder {
				name += "/"
			}
			names = append(names, name)
		}
	}
	if isMore {
		names = append(names, "…")
	}
	return strings.Join(names, ", "), nil
}

// brakeText is the sentence of a brake, see "Texts" in the design. What is only held from an earlier run is not so any more.
func brakeText(b wire.Brake, s sides) string {
	it, other := s.at(b.Side)
	files := func(n int64) string { return countLarge(n, "file", "files") }
	switch b.Kind {
	case wire.BrakeEmpty:
		why, ask := it+" is empty.", " Is the disk there?"
		if b.Held {
			why, ask = it+" was empty at an earlier run.", ""
		} else if b.Of > 0 {
			why = fmt.Sprintf("None of the %s of the last run is in %s.", files(b.Of), it)
		}
		return fmt.Sprintf("%s If you go on, %s in %s go to its trash.%s", why, files(b.Files), other, ask)
	case wire.BrakeManyDeleted:
		share := ""
		if b.Of > 0 {
			share = fmt.Sprintf(" are %.0f %% of %s", float64(b.Files)*100/float64(b.Of), it)
		}
		switch {
		case share == "":
			share = " in " + it + " are many"
		case b.Files > 1000:
			share += ", and more than 1,000"
		}
		return fmt.Sprintf("%s%s. They would go to the trash of %s.", files(b.Files), share, it)
	case wire.BrakeManyReplaced:
		if b.Files == 0 { // it is only held from an earlier run, and what it holds back are deletions
			return fmt.Sprintf("At an earlier run, very many files in %s would have been replaced. None would be now. If you go on, what waits because of that goes to the trash of %s.", it, it)
		}
		return fmt.Sprintf("%s of %s in %s would be replaced. If you have not changed so many, look at some of them in %s first: a program can have damaged them.", grouped(b.Files), files(b.Of), it, other)
	case wire.BrakeWentBack:
		if b.Held {
			return fmt.Sprintf("At an earlier run, %s showed older versions of %s. If you go on, what waits because of that is replaced or deleted in %s.", it, files(b.Files), other)
		}
		return fmt.Sprintf("%s shows older versions of %s than at the last run. Was it restored from a backup? If you go on, they replace those in %s.", it, files(b.Files), other)
	case wire.BrakeEmptiedFolder:
		if b.Held {
			return fmt.Sprintf("At an earlier run, “%s” in %s had lost all of its %s. If you go on, what waits because of that goes to the trash of %s.", b.Folder, it, files(b.Files), other)
		}
		return fmt.Sprintf("“%s” in %s had %s at the last run, and none of them is there now. Is a disk missing?", b.Folder, it, files(b.Files))
	case wire.BrakeNoRoom:
		return fmt.Sprintf("%s are to be copied, and %s has %s left.", units.Size(b.Files), it, units.Size(b.Of))
	case wire.BrakeOtherSide:
		at := s.job.B
		if b.Side == "a" {
			at = s.job.A
		}
		switch {
		case b.Of > 0:
			place := it
			if b.Folder != "" {
				place = fmt.Sprintf("“%s” in %s", b.Folder, it)
			}
			return fmt.Sprintf("This can be another disk than at the last run: none of the %s that %s had then is as it was, and nothing tells this disk from others. If it is not the right one, connect that one and compare again. If it is, accept it.", files(b.Of), place)
		case b.Folder != "":
			return fmt.Sprintf("“%s” in %s is on another disk than at the last run. If that disk is not connected, connect it and compare again. If this is the right one now, accept it.", b.Folder, it)
		case at.Connection != wire.LocalID:
			return fmt.Sprintf("filebridge signs in at %s with another user name than at the last run, and that one can have other files. If this is the right one now, accept it.", it)
		}
		return fmt.Sprintf("%s is on another disk than at the last run. If that disk is not connected, connect it and compare again. If this is the right one now, accept it.", it)
	}
	return fmt.Sprintf("this plan needs an answer to “%s”", b.Kind) // of a newer engine
}

// sayHowToGoOn names the commands for a plan that waits. The one that does all of it says what that is: people take the last line.
func (a *app) sayHowToGoOn(r wire.Run, will tally, s sides) {
	var kinds []string
	canHold := len(r.Brakes) > 0
	for _, b := range r.Brakes {
		if !slices.Contains(kinds, b.Kind) {
			kinds = append(kinds, b.Kind)
		}
		canHold = canHold && !isForAll(b)
	}
	start := func(option string) string {
		args := []string{"runs", "start", r.ID}
		for _, kind := range kinds {
			args = append(args, option, kind)
		}
		return a.command(args...)
	}
	if len(kinds) > 0 {
		say(a.out, "\n")
	}
	if canHold {
		say(a.out, "Leave these files alone for now, and do only the rest with: %s\n", start("--hold"))
	}
	switch {
	case will.steps() > 0:
		say(a.out, "%s with: %s\n", will.text(s), start("--accept"))
	case len(kinds) > 0:
		say(a.out, "Go on with: %s\n", start("--accept"))
	}
	for _, g := range r.Groups {
		if (g.Group == "unclear" || g.Group == "conflict") && g.To == "" {
			say(a.out, "See what nobody can tell: %s\nSay what happens with it: %s\n", a.command("runs", "show", r.ID, "--group", g.Group), a.command("runs", "choose", "--help"))
			break
		}
	}
}

// tally counts what a plan does, as the question before it says it.
type tally struct {
	copied, replaced map[string]int64 // by the side that gets them
	renamed, deleted map[string]int64
	kinds            map[string]int64 // a file takes the place of a folder, or the other way round
	all              int64            // steps, also for folders
}

func tallyOf(r wire.Run) tally {
	t := tally{map[string]int64{}, map[string]int64{}, map[string]int64{}, map[string]int64{}, map[string]int64{}, r.Steps.Total}
	for _, g := range r.Groups {
		n := g.Files - g.Undone
		if g.To == "" || n <= 0 {
			continue
		}
		switch g.Group {
		case "new", "returns":
			t.copied[g.To] += n
		case "changed", "older", "other_changed", "unclear":
			t.replaced[g.To] += n
		case "kind":
			t.kinds[g.To] += n
		case "moved":
			t.renamed[g.To] += n
		case "gone", "only_there":
			t.deleted[g.To] += n
		}
	}
	return t
}

func (t tally) steps() int64 { return t.all }

// text names each side that something is deleted, replaced or renamed in, with the number.
func (t tally) text(s sides) string {
	var parts []string
	for _, side := range []string{"b", "a"} {
		it, _ := s.at(side)
		where := " in " + it
		if n := t.copied[side]; n > 0 {
			parts, where = append(parts, "copy "+countLarge(n, "file", "files")+" to "+it), " there"
		}
		if n := t.kinds[side]; n > 0 { // a whole folder can go for one file
			parts, where = append(parts, "replace "+countLarge(n, "thing", "things")+where+" by a file or folder of the same name"), " there"
		}
		for _, one := range []struct {
			does string
			n    int64
		}{{"replace", t.replaced[side]}, {"rename", t.renamed[side]}, {"delete", t.deleted[side]}} {
			if one.n == 0 {
				continue
			}
			what := grouped(one.n)
			if where != " there" {
				what = countLarge(one.n, "file", "files")
			}
			parts, where = append(parts, one.does+" "+what+where), " there"
		}
	}
	if len(parts) == 0 { // only folders
		parts = []string{"do " + countLarge(t.all, "step", "steps") + " in " + s.b}
	}
	text := parts[0]
	if last := len(parts) - 1; last > 0 {
		text = strings.Join(parts[:last], ", ") + " and " + parts[last]
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// reportRun says how a run has ended. wasShown says that the user has seen the plan already.
func (a *app) reportRun(ctx context.Context, j wire.Job, r wire.Run, wasShown bool) error {
	longer, cancel := outlive(ctx)
	defer cancel()
	if a.json {
		if err := a.show(longer, http.MethodGet, runPath(r.ID, ""), nil, nil); err != nil {
			return err
		}
	} else if err := a.printReport(longer, j, r, wasShown); err != nil {
		return err
	}
	return a.endOf(longer, j, r)
}

func (a *app) printReport(ctx context.Context, j wire.Job, r wire.Run, wasShown bool) error {
	s := a.sidesOf(ctx, j)
	if !wasShown && (r.Look.Folders > 0 || len(r.Groups) > 0) {
		if r.Steps.Done+r.Steps.Failed > 0 {
			say(a.out, "This was the plan:\n")
		}
		if err := a.printPlan(ctx, r, s); err != nil {
			return err
		}
	}
	if r.Steps.Failed > 0 {
		err := a.eachEntry(ctx, r.ID, url.Values{"state": {"failed"}}, func(e wire.RunEntry) bool {
			say(a.out, "failed: %s: %s\n", s.path(e), reasonOf(e))
			if e.Trash != "" { // its place was made free, and then nothing came there
				say(a.out, "  What was there is in the trash. Put it back with: %s\n", a.command("trash", "restore", e.Trash))
			}
			return true
		})
		if err != nil {
			return err
		}
	}
	say(a.out, "%s: %s\n", r.ID, describeRun(r, time.Now()))
	if err := a.sayWhatIsMissing(ctx, a.out, j, r); err != nil {
		return err
	}
	if r.Steps.Done+r.Steps.Failed == 0 {
		return nil
	}
	var bin wire.Trash
	if _, err := a.call(ctx, http.MethodGet, trashPath(wire.TrashFilter{Run: &r.ID}, ""), nil, &bin); err != nil {
		return err
	}
	if len(bin.Entries) > 0 {
		say(a.out, "What it has replaced or deleted is in the trash. See: %s\n", a.command("trash", "--run", r.ID))
	}
	if slices.ContainsFunc(bin.Entries, func(e wire.TrashEntry) bool { return !e.Replaced }) {
		say(a.out, "Put back what it has deleted with: %s\n", a.command("trash", "restore", "--run", r.ID))
	}
	return nil
}

// sayWhatIsMissing names what the target does not have at the moment, because a run was paused or has ended between the two halves of a step: where nothing
// can be replaced, the old version goes to the trash first. What has failed like that is among the failed ones. It only looks among the first ones that were
// left, as the page does.
func (a *app) sayWhatIsMissing(ctx context.Context, to io.Writer, j wire.Job, r wire.Run) error {
	state := map[bool]string{true: "open", false: "left"}[r.State == wire.RunPaused]
	if r.State != wire.RunPaused && r.Result != wire.ResultCancelled && r.Result != wire.ResultStopped || !hasPlan(r) {
		return nil
	}
	s, seen := a.sidesOf(ctx, j), 0
	return a.eachEntry(ctx, r.ID, url.Values{"state": {state}}, func(e wire.RunEntry) bool {
		if e.Trash != "" && e.Step == "copy" {
			it, _ := s.at(e.To)
			say(to, "missing in %s: %s: the old one is in the trash, and the new one was not copied. Put it back with: %s\n", it, s.path(e), a.command("trash", "restore", e.Trash))
		}
		seen++
		return seen < 2000
	})
}

// endOf is the exit code of a command for the end of a run.
func (a *app) endOf(ctx context.Context, j wire.Job, r wire.Run) error {
	switch {
	case r.Result == wire.ResultStopped && r.Reason == nil && len(r.Brakes) > 0:
		return endedError{whyStopped(r.Brakes) + ", so nothing was done. Look at it, and decide, with: " + a.againWith(ctx, j), exitError}
	case r.Result == wire.ResultStopped && r.Reason != nil && r.Reason.Code == wire.CodePathNotFound && j.LastComplete == nil && strings.HasPrefix(r.Reason.Message, a.sidesOf(ctx, j).b+": "):
		// After the first run, its disk is missing, and a new folder would be the wrong answer.
		return endedError{"the run was stopped. If this folder shall be new, make it first with: " + a.command("mkdir", quote(a.placesOf(ctx)(j.B))), exitError}
	case r.Result == wire.ResultStopped:
		return endedError{"the run was stopped", exitError}
	case r.Result == wire.ResultCancelled:
		return endedError{"the run was cancelled", exitError}
	case r.Steps.Failed > 0:
		return endedError{"not everything was done: " + countLarge(r.Steps.Failed, "step has", "steps have") + " failed", exitError}
	case isEmptyOriginal(r):
		return endedError{a.sidesOf(ctx, j).a + " is empty, so there was nothing to copy. Is its disk there?", exitSkipped}
	case r.Result != wire.ResultNeedsYou:
		return nil
	}
	// The run does not say how many there are, and the job says it of its last one.
	what := "something needs"
	var now wire.Job
	if _, err := a.call(ctx, http.MethodGet, jobPath(j.ID, ""), nil, &now); err == nil && now.NeedsYou > 0 && now.LastRun != nil && now.LastRun.ID == r.ID {
		what = needing(now.NeedsYou)
	}
	return endedError{"nothing has failed, but " + what + " you. See: " + a.command("runs", "show", r.ID), exitSkipped}
}

// needing counts what needs somebody. A folder with all that is in it is one of them, so this is no number of files.
func needing(n int64) string {
	return countLarge(n, "file or folder needs", "files or folders need")
}

// whyStopped says what holds up a whole run. A disk that is full is no accident in the plan.
func whyStopped(brakes []wire.Brake) string {
	if i := slices.IndexFunc(brakes, func(b wire.Brake) bool { return b.Kind == wire.BrakeEmpty && !b.Held }); i >= 0 {
		if brakes[i].Of > 0 { // it can have new ones
			return "the original has lost all of its files"
		}
		return "the original is empty"
	}
	if slices.ContainsFunc(brakes, func(b wire.Brake) bool { return b.Kind != wire.BrakeNoRoom }) {
		return "the plan looks like an accident"
	}
	return "there is not enough room for the copies"
}

// isEmptyOriginal reports whether a run that has come to its end has copied nothing because there is no file at all in the original, while the target has some.
// Where nothing is deleted, no brake says that. A folder that nobody could read is no proof: the files can be in there.
func isEmptyOriginal(r wire.Run) bool {
	return r.Look.FilesA == 0 && r.Look.Unread == 0 && (r.Look.FilesB > 0 || slices.ContainsFunc(r.Groups, func(g wire.GroupCount) bool { return g.Files > 0 })) && (r.Steps.Done == 0 || r.Mode == wire.ModeCopy)
}

// againWith is the command that compares the two folders of a job once more and asks.
func (a *app) againWith(ctx context.Context, j wire.Job) string {
	if j.Name != "" {
		return a.command("run", named(j.Name))
	}
	args := []string{"compare"}
	if j.Mode == wire.ModeMirror {
		args = append(args, "--delete-extra")
	}
	for _, line := range j.LeaveOut {
		args = append(args, "--leave-out", quote(line))
	}
	place := a.placesOf(ctx)
	return a.command(append(args, "--", quote(place(j.A)), quote(place(j.B)))...)
}

// eachEntry goes through the entries of a run that match, folder by folder, as long as do is true.
func (a *app) eachEntry(ctx context.Context, run string, filter url.Values, do func(wire.RunEntry) (goesOn bool)) error {
	for {
		var page wire.RunEntries
		if _, err := a.call(ctx, http.MethodGet, entriesPath(run, filter), nil, &page); err != nil {
			return err
		}
		for _, e := range page.Entries {
			if !do(e) {
				return nil
			}
		}
		if page.Next == nil {
			return nil
		}
		filter.Set("cursor", *page.Next)
	}
}
