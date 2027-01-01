package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands for the comparisons that somebody keeps under a name. See docs/design/sync.md, section 9.

func (a *app) jobsCommand() *cobra.Command {
	list := func(cmd *cobra.Command, _ []string) error { return a.listJobs(cmd.Context()) }
	c := &cobra.Command{
		Use:   "jobs",
		Short: "Keep comparisons of two folders under a name: list, add, change and remove them",
		Long: `List the comparisons of two folders that somebody has given a name, which are the jobs, with their folders,
how the last run has ended, and what needs you. "filebridge run NAME" compares the folders of a job.

A comparison that nobody has saved is in the list too, with its ID in the place of a name. It goes seven
days after its last run. Give it a name to keep it: filebridge jobs change ID --name NAME`,
		Args: usage(cobra.NoArgs),
		RunE: list,
	}
	c.AddCommand(&cobra.Command{Use: "list", Short: "List them all", Args: usage(cobra.NoArgs), RunE: list},
		a.jobsAddCommand(), a.jobsChangeCommand(), a.jobsRemoveCommand(),
		&cobra.Command{
			Use:   "show NAME",
			Short: "Show what a job does, and how its last run has ended",
			Args:  usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.showJob(cmd.Context(), args[0])
			},
		})
	for _, one := range []struct{ name, short, said string }{
		{"pause", "Let a job not run by itself for now", "It does not run by itself until: "},
		{"resume", "Let a paused job run by itself again", "It runs by itself again, as it says. See: "},
	} {
		c.AddCommand(&cobra.Command{
			Use:   one.name + " NAME",
			Short: one.short,
			Long:  one.short + ". \"filebridge run\" works in both cases.",
			Args:  usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				j, err := a.job(cmd.Context(), args[0])
				if err == nil {
					err = a.show(cmd.Context(), http.MethodPost, jobPath(j.ID, "/"+one.name), nil, nil)
				}
				if err == nil {
					next := map[string]string{"pause": "resume", "resume": "show"}[one.name]
					a.done(one.said + a.command("jobs", next, named(cmp.Or(j.Name, j.ID))))
				}
				return err
			},
		})
	}
	return c
}

func (a *app) jobsRemoveCommand() *cobra.Command {
	var givesUp, yes bool
	c := &cobra.Command{
		Use:   "rm NAME",
		Short: "Remove a job; the files at both sides stay",
		Long: `Remove a job, with what it remembers and the reports of its runs. The files at both sides stay as they are,
and so does what its runs have put into the trash. If a run is at work, or was paused in the middle of its work, end that
first with "filebridge runs cancel ID".

A run that was cancelled can still wait for a server. If you know that this never comes back, do not wait for it:
--give-up. The command says what can still happen there, and asks. Without a terminal or with --json, add --yes.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if yes && !givesUp {
				return usageError{errors.New("--yes is only for --give-up")}
			}
			if givesUp {
				if err := a.canAsk("jobs rm --give-up", "ends a run without waiting", yes); err != nil {
					return err
				}
			}
			j, err := a.job(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			path := jobPath(j.ID, "")
			if givesUp {
				path += "?give_up=true"
				if j.LastRun != nil && j.LastRun.Unanswered != nil && !yes {
					if err := a.asksToGiveUp(cmd.Context(), *j.LastRun); err != nil {
						return err
					}
				}
			}
			if err := a.show(cmd.Context(), http.MethodDelete, path, nil, nil); err != nil {
				return err
			}
			a.done("Removed. The files at both sides stay as they are.")
			return nil
		},
	}
	giveUpFlag(c, &givesUp)
	yesFlag(c, &yes)
	return c
}

// ways are the options that say what a job does.
type ways struct {
	deleteExtra, merge, both, copies bool
	leaveOut, takeIn                 []string
	withSystemFiles, keepBoth        bool
	mayDelete                        int64
	at, on                           []string
	every                            int
	onChange, byHand                 bool
	keepDays, keepVersions           int
	keepAll                          bool
}

// notYet stands behind an option that the engine refuses so far, and says why.
const notYet = " (not possible yet)"

func (w *ways) modeFlags(c *cobra.Command) {
	c.Flags().BoolVar(&w.deleteExtra, "delete-extra", false, "make the target like the original: also delete there what only the target has")
	c.Flags().BoolVar(&w.merge, "merge", false, "bring what is new and changed in each folder to the other one, and delete nothing"+notYet)
	c.Flags().BoolVar(&w.both, "both", false, "bring all changes of each folder to the other one, also deletions"+notYet)
}

func (w *ways) flags(c *cobra.Command) {
	w.modeFlags(c)
	c.Flags().StringArrayVar(&w.leaveOut, "leave-out", nil, "leave out what matches this `pattern`, such as '*.tmp', cache/ or /docs/drafts; can be repeated")
	c.Flags().BoolVar(&w.withSystemFiles, "with-system-files", false, "compare also the files that computers make by themselves, such as .DS_Store and Thumbs.db")
	c.Flags().Int64Var(&w.mayDelete, "may-delete", 0, "stop only if a run would delete more than `N` files, in place of the usual limits; 0 for the usual ones")
	c.Flags().BoolVar(&w.keepBoth, "keep-both", false, "keep both versions of a file that was changed at both sides"+notYet)
	c.Flags().StringArrayVar(&w.at, "at", nil, "run each day at this `time`, such as 03:00; can be repeated"+notYet)
	c.Flags().StringSliceVar(&w.on, "on", nil, "with --at, only on these `days`, such as mon,fri"+notYet)
	c.Flags().IntVar(&w.every, "every", 0, "run so many `minutes` after the end of the last run"+notYet)
	c.Flags().BoolVar(&w.onChange, "on-change", false, "run soon after a change in a folder of this computer"+notYet)
	c.Flags().IntVar(&w.keepDays, "keep-days", 0, "delete old versions for good after so many `days`"+notYet)
	c.Flags().IntVar(&w.keepVersions, "keep-versions", 0, "but keep the last `N` versions of each file for longer"+notYet)
}

// mode returns the one that was chosen, or "" if none was.
func (w *ways) mode() (mode wire.Mode, err error) {
	for _, one := range []struct {
		is   bool
		mode wire.Mode
	}{{w.deleteExtra, wire.ModeMirror}, {w.merge, wire.ModeMerge}, {w.both, wire.ModeBoth}, {w.copies, wire.ModeCopy}} {
		if !one.is {
			continue
		}
		if mode != "" {
			return "", usageError{errors.New("only one of --delete-extra, --merge, --both and --copy is possible")}
		}
		mode = one.mode
	}
	return mode, nil
}

// change says what the options that somebody has written change in a job. What nobody has named stays as it is.
func (w *ways) change(c *cobra.Command, j wire.NewJob) (change wire.JobChange, err error) {
	has := c.Flags().Changed
	mode, err := w.mode()
	if err != nil {
		return change, err
	}
	if mode != "" {
		change.Mode = wire.Set(mode)
	}
	if has("leave-out") || has("take-in") {
		lines := slices.Clone(j.LeaveOut)
		for _, line := range w.takeIn {
			i := slices.Index(lines, line)
			if i < 0 {
				return change, usageError{fmt.Errorf("the job does not leave out %q; it leaves out: %s", line, cmp.Or(strings.Join(j.LeaveOut, ", "), "nothing"))}
			}
			lines = slices.Delete(lines, i, i+1)
		}
		for _, line := range w.leaveOut {
			if !slices.Contains(lines, line) {
				lines = append(lines, line)
			}
		}
		change.LeaveOut = wire.Set(lines)
	}
	if has("with-system-files") {
		change.WithSystemFiles = wire.Set(w.withSystemFiles)
	}
	if has("keep-both") {
		change.KeepBoth = wire.Set(w.keepBoth)
	}
	if has("may-delete") {
		change.MayDelete = wire.Set[*int64](nil)
		if w.mayDelete != 0 { // the engine says what is wrong with a negative one
			change.MayDelete = wire.Set(&w.mayDelete)
		}
	}
	runsByItself := has("at") || has("on") || has("every") || has("on-change")
	switch {
	case w.byHand && runsByItself:
		return change, usageError{errors.New("--by-hand says that the job never runs by itself, so it cannot stand beside --at, --on, --every or --on-change")}
	case w.byHand:
		change.Schedule = wire.Set[*wire.Schedule](nil)
	case runsByItself:
		s := wire.Schedule{}
		if j.Schedule != nil {
			s = *j.Schedule
		}
		if has("every") {
			s.Every, s.At, s.Days = w.every, nil, nil
		}
		if has("at") {
			s.At = w.at
			if !has("every") { // or the engine says that both are not possible
				s.Every = 0
			}
		}
		if has("on") {
			s.Days = w.on
		}
		if has("on-change") {
			s.Changes = w.onChange
		}
		change.Schedule = wire.Set(&s)
	}
	keeps := has("keep-days") || has("keep-versions")
	switch {
	case w.keepAll && keeps:
		return change, usageError{errors.New("--keep-all says that no old version goes by itself, so it cannot stand beside --keep-days or --keep-versions")}
	case w.keepAll:
		change.Keep = wire.Set[*wire.Keep](nil)
	case keeps:
		k := wire.Keep{Days: 30, Versions: 3}
		if j.Keep != nil {
			k = *j.Keep
		}
		if has("keep-days") {
			k.Days = w.keepDays
		}
		if has("keep-versions") {
			k.Versions = w.keepVersions
		}
		change.Keep = wire.Set(&k)
	}
	return change, nil
}

func (a *app) jobsAddCommand() *cobra.Command {
	var does ways
	c := &cobra.Command{
		Use:   "add NAME ORIGINAL TARGET",
		Short: "Keep the comparison of two folders under a name",
		Long: `Keep the comparison of two folders under a name. The folders are written and compared as for "filebridge
compare", see there. Nothing is read, copied or deleted yet: "filebridge run NAME" does that. To keep a
comparison that you have made already, with what it remembers, use "filebridge jobs change ID --name NAME".

Each pattern of --leave-out is one of these: '*.tmp' for every file and folder with such a name, cache/
for only folders with this name, /docs/drafts for only this one, from the two folders on, and
photos/**/raw for raw at any depth below any photos. What is left out is never copied and never deleted.`,
		Example: `  filebridge jobs add Pictures ~/Pictures NAS:backup/Pictures
  filebridge jobs add Documents ~/Documents NAS:Documents --delete-extra --leave-out '*.tmp'`,
		Args: usage(cobra.ExactArgs(3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			n := wire.NewJob{Name: args[0], Mode: wire.ModeCopy}
			if n.Name == "" { // it would be a comparison that nobody has saved
				return usageError{errors.New("the name is empty")}
			}
			change, err := does.change(cmd, n)
			if err != nil {
				return err
			}
			if n.A, n.B, err = a.sidesIn(ctx, args[1:]); err != nil {
				return err
			}
			n.Mode, n.LeaveOut = cmp.Or(change.Mode.Value, n.Mode), change.LeaveOut.Value
			n.WithSystemFiles, n.KeepBoth, n.MayDelete, n.Schedule, n.Keep = change.WithSystemFiles.Value, change.KeepBoth.Value, change.MayDelete.Value, change.Schedule.Value, change.Keep.Value

			// What a job can rely on, only the servers know. A job can also be made while one of them is away.
			var check wire.JobCheck
			err = a.withTrust(ctx, func() error {
				_, err := a.call(ctx, http.MethodPost, "/v1/jobs/check", n, &check)
				return err
			})
			switch code := wire.CodeOf(err); {
			case err == nil:
			case ctx.Err() == nil && slices.Contains([]wire.Code{wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeRemoteError}, code):
				say(a.errOut, "Warning: nobody could ask what the two sides can do: %s\n", err)
			default:
				return err
			}
			var j wire.Job
			if err := a.makes(ctx, "/v1/jobs", n, &j); err != nil {
				return err
			}
			a.warn(check.Warnings)
			if a.json {
				return a.show(ctx, http.MethodGet, jobPath(j.ID, ""), nil, nil)
			}
			say(a.out, "The job “%s” is there. %s\nCompare the two folders now with: %s\n", j.Name, whatItDoes(j.Mode, a.sidesOf(ctx, j)), a.command("run", named(j.Name)))
			return nil
		},
	}
	does.flags(c)
	return c
}

func (a *app) jobsChangeCommand() *cobra.Command {
	var does ways
	var name string
	c := &cobra.Command{
		Use:   "change NAME",
		Short: "Change what a job does; only what you name changes",
		Long: `Change what a job does. Only what an option names changes, and everything else stays as it is. A job keeps
its two folders: for others, add another job.

--leave-out adds a pattern, and --take-in takes one away. What was left out until then is compared as if it
were new. --copy, --by-hand and --keep-all take back --delete-extra, the times and --keep-days.

A plan that waits for an answer stays what it was.`,
		Example: `  filebridge jobs change Pictures --leave-out '*.tmp' --take-in cache/
  filebridge jobs change Pictures --name "Pictures of 2026" --copy`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			j, err := a.job(ctx, args[0])
			if err != nil {
				return err
			}
			change, err := does.change(cmd, j.NewJob)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("name") {
				change.Name = wire.Set(name)
			}
			if cmd.Flags().NFlag() == 0 || !isAnything(change) {
				return usageError{errors.New("there is nothing to change; name at least one option")}
			}
			var now wire.Job
			if err := a.show(ctx, http.MethodPatch, jobPath(j.ID, ""), change, &now); err != nil || a.json {
				return err
			}
			say(a.out, "Changed.\n")
			return a.printJob(ctx, now)
		},
	}
	does.flags(c)
	c.Flags().StringVar(&name, "name", "", "give the job another `name`")
	c.Flags().BoolVar(&does.copies, "copy", false, "delete nothing at the target any more")
	c.Flags().StringArrayVar(&does.takeIn, "take-in", nil, "do not leave out this `pattern` any more; can be repeated")
	c.Flags().BoolVar(&does.byHand, "by-hand", false, "do not run by itself any more")
	c.Flags().BoolVar(&does.keepAll, "keep-all", false, "let no old version go by itself any more")
	return c
}

// isAnything is false for "--copy=false", which names an option and says nothing.
func isAnything(c wire.JobChange) bool {
	return c.Name.IsSet || c.Mode.IsSet || c.LeaveOut.IsSet || c.WithSystemFiles.IsSet || c.KeepBoth.IsSet || c.MayDelete.IsSet || c.Schedule.IsSet || c.Keep.IsSet
}

// job finds the one that somebody means with its name or its id.
func (a *app) job(ctx context.Context, arg string) (wire.Job, error) {
	if arg == "" {
		return wire.Job{}, usageError{errors.New("the name of the job is empty")}
	}
	var all []wire.Job
	if _, err := a.call(ctx, http.MethodGet, "/v1/jobs", nil, &all); err != nil {
		return wire.Job{}, err
	}
	for _, is := range []func(wire.Job) bool{
		func(j wire.Job) bool { return j.Name == arg },
		func(j wire.Job) bool { return ourNames.Key(j.Name, true) == ourNames.Key(arg, true) },
		func(j wire.Job) bool { return j.ID == arg },
	} {
		if i := slices.IndexFunc(all, is); i >= 0 {
			return all[i], nil
		}
	}
	return wire.Job{}, wire.Errorf(wire.CodeNotFound, "there is no job with the name %q. See: %s", arg, a.command("jobs"))
}

func (a *app) listJobs(ctx context.Context) error {
	var all []wire.Job
	if err := a.show(ctx, http.MethodGet, "/v1/jobs", nil, &all); err != nil || a.json {
		return err
	}
	if len(all) == 0 {
		say(a.out, "There are no jobs. To compare two folders, see: %s\n", a.command("compare", "--help"))
		return nil
	}
	now, place := time.Now(), a.placesOf(ctx)
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "NAME\tORIGINAL\tTARGET\tNEXT RUN\tLAST RUN\tNEEDS YOU\n")
	for _, j := range all {
		say(w, "%s\t%s\t%s\t%s\t%s\t%s\n", cmp.Or(j.Name, j.ID), place(j.A), place(j.B), nextRun(j), lastRun(j), cmp.Or(whatItNeeds(j, now), "-"))
	}
	return w.Flush()
}

// nextRun says when a job runs by itself.
func nextRun(j wire.Job) string {
	switch {
	case j.Schedule == nil:
		return "by hand"
	case j.Paused:
		return "paused"
	case j.NextRun != nil:
		return j.NextRun.Local().Format(timeFormat)
	}
	return "-"
}

func lastRun(j wire.Job) string {
	r := j.LastRun
	switch {
	case r == nil:
		return "never"
	case r.State == wire.RunEnded && r.EndedAt != nil:
		return resultText(r.Result) + ", " + r.EndedAt.Local().Format(timeFormat)
	case r.State == wire.RunReady:
		return "waits for an answer"
	}
	return string(r.State)
}

// resultText is the end of a run in a table.
func resultText(result wire.RunResult) string {
	if result == wire.ResultNeedsYou {
		return "needs you"
	}
	return cmp.Or(string(result), "ended")
}

// whatItNeeds says why a job needs somebody, or "". The texts are those of the design.
func whatItNeeds(j wire.Job, now time.Time) string {
	r := j.LastRun
	reason := ""
	if r != nil && r.Reason != nil {
		reason = r.Reason.Message
	}
	switch j.Needs {
	case "":
		if r != nil && r.State == wire.RunReady {
			return "an answer to its plan: runs show " + r.ID
		}
		return ""
	case "waits":
		text := "waits"
		if r != nil && r.WaitsSince != nil {
			text += " since " + dayOf(*r.WaitsSince, now)
		}
		return strings.TrimSuffix(text+": "+reason, ": ")
	case "stopped":
		if reason == "" && r != nil && len(r.Brakes) > 0 {
			reason = whyStopped(r.Brakes)
		}
		return strings.TrimSuffix("stopped: "+reason, ": ")
	case "not_seen":
		return "does not run by itself until you have looked at it once"
	case "late":
		if j.LastComplete == nil {
			return "no run has ever come to its end"
		}
		return fmt.Sprintf("the last complete run was %s ago", count(int64(now.Sub(*j.LastComplete)/(24*time.Hour)), "day", "days"))
	case "empty":
		return "the original is empty, so nothing was copied"
	case "entries":
		return needing(j.NeedsYou) + " you"
	}
	return j.Needs // of a newer engine
}

// whatItDoes is the sentence for a mode.
func whatItDoes(mode wire.Mode, s sides) string {
	switch mode {
	case wire.ModeCopy:
		return s.b + " gets what is new and changed. Nothing is deleted there."
	case wire.ModeMirror:
		return s.b + " becomes like " + s.a + ". What is only in " + s.b + " goes to the trash there."
	case wire.ModeMerge:
		return "Each gets what is new and changed in the other. Nothing is deleted."
	case wire.ModeBoth:
		return "Each gets all changes of the other, also deletions."
	}
	return string(mode)
}

func (a *app) showJob(ctx context.Context, name string) error {
	j, err := a.job(ctx, name)
	if err != nil {
		return err
	}
	if a.json {
		return a.show(ctx, http.MethodGet, jobPath(j.ID, ""), nil, nil)
	}
	return a.printJob(ctx, j)
}

func (a *app) printJob(ctx context.Context, j wire.Job) error {
	line := func(name, text string) { say(a.out, "%-12s%s\n", name+":", text) }
	line("Name", cmp.Or(j.Name, "none, so it goes seven days after its last run"))
	line("ID", j.ID)
	place := a.placesOf(ctx)
	line("Original", place(j.A))
	line("Target", place(j.B))
	line("Does", whatItDoes(j.Mode, a.sidesOf(ctx, j)))
	for i, pattern := range j.LeaveOut {
		name, found := "", ""
		if i == 0 {
			name = "Leaves out"
		}
		if j.LastRun != nil {
			for _, l := range j.LastRun.Look.LeftOut {
				if l.Pattern == pattern {
					found = fmt.Sprintf(" (%s in the last run)", countLarge(l.Names, "name", "names"))
				}
			}
		}
		if name == "" {
			say(a.out, "%-12s%s%s\n", "", pattern, found)
			continue
		}
		line(name, pattern+found)
	}
	if j.WithSystemFiles {
		line("Also", "files that computers make by themselves, such as .DS_Store")
	}
	if j.KeepBoth {
		line("Conflicts", "both versions are kept")
	}
	if j.MayDelete != nil {
		line("Stops", "if more than "+countLarge(*j.MayDelete, "file", "files")+" would be deleted")
	}
	if s := j.Schedule; s != nil {
		var when []string
		if len(s.At) > 0 {
			when = append(when, "at "+strings.Join(s.At, ", ")+cmp.Or(map[bool]string{true: " on " + strings.Join(s.Days, ", ")}[len(s.Days) > 0], " each day"))
		}
		if s.Every > 0 {
			when = append(when, fmt.Sprintf("%s after the last run", count(int64(s.Every), "minute", "minutes")))
		}
		if s.Changes {
			when = append(when, "soon after a change on this computer")
		}
		line("Runs", strings.Join(when, ", and "))
		line("Next run", nextRun(j))
	}
	if k := j.Keep; k != nil {
		line("Keeps", fmt.Sprintf("old versions for %s, and the last %d of each file for longer", count(int64(k.Days), "day", "days"), k.Versions))
	}
	line("Last run", lastRun(j))
	if j.LastRun != nil {
		say(a.out, "%-12sSee: %s\n", "", a.command("runs", "show", j.LastRun.ID))
	}
	if needs := whatItNeeds(j, time.Now()); needs != "" {
		line("Needs you", needs)
	}
	return nil
}

// sayWhichJobs names the jobs that keep a connection from being removed.
func (a *app) sayWhichJobs(ctx context.Context, ids []string) {
	var all []wire.Job
	_, _ = a.call(ctx, http.MethodGet, "/v1/jobs", nil, &all) // the ids have to do then
	say(a.errOut, "If you do not need the job any more, remove it first:\n")
	for _, id := range ids {
		name := id
		for _, j := range all {
			if j.ID == id && j.Name != "" {
				name = j.Name
			}
		}
		say(a.errOut, "  %s\n", a.command("jobs", "rm", named(name)))
	}
}
