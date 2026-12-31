package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands for single runs of a job: their plans, what somebody says about them, and their reports. See docs/design/sync.md, section 9.

func (a *app) runsCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "runs NAME",
		Short: "Show what each run of a job has done, look at its plan, and answer it",
		Long: `Show what each run of a job has done, the newest first. NAME is that of the job, or the ID of a
comparison that nobody has saved. "filebridge jobs" shows both.

A run is one look at the two folders, one plan, and the work. The commands below take the ID of a run.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error { return a.listRuns(cmd.Context(), args[0]) },
	}
	c.AddCommand(a.runsShowCommand(), a.runsChooseCommand(), a.runsStartCommand())
	for _, one := range []struct{ name, short, long string }{
		{"pause", "Pause a run; what is done stays done", `Pause a run. What is done stays done, and what is being copied begins anew later. "filebridge runs resume" goes
on with the same plan, and looks at each file once more before it changes anything.`},
		{"resume", "Go on with a paused run", ""},
	} {
		c.AddCommand(&cobra.Command{
			Use:   one.name + " RUN",
			Short: one.short,
			Long:  one.long,
			Args:  usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				var r wire.Run
				if err := a.show(cmd.Context(), http.MethodPost, runPath(args[0], "/"+one.name), nil, &r); err != nil || a.json {
					return err
				}
				return a.sayRun(cmd.Context(), r)
			},
		})
	}
	c.AddCommand(a.runsCancelCommand())
	return c
}

// sayRun is the answer to a command that has changed the state of a run.
func (a *app) sayRun(ctx context.Context, r wire.Run) error {
	say(a.out, "%s: %s\n", r.ID, describeRun(r, time.Now()))
	if !hasPlan(r) {
		return nil
	}
	var j wire.Job
	if _, err := a.call(ctx, http.MethodGet, jobPath(r.Job, ""), nil, &j); err != nil {
		return err
	}
	return a.sayWhatIsMissing(ctx, a.out, j, r)
}

func (a *app) runsCancelCommand() *cobra.Command {
	var givesUp, yes bool
	c := &cobra.Command{
		Use:   "cancel RUN",
		Short: "End a run; what is done stays done",
		Long: `End a run, also one whose plan waits for an answer. What is done stays done. What it has replaced or deleted is
in the trash, see "filebridge trash --run RUN".

If a server has not answered what it was asked for last, the run waits for that before it ends, for as long as it
takes. If you know that the server never comes back, end the run without waiting: --give-up. The command says what can
still happen there, and asks. Without a terminal or with --json, add --yes. Everything of which nobody knows whether it
has happened counts as failed then, and "filebridge runs show RUN" says where to look.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if yes && !givesUp {
				return usageError{errors.New("--yes is only for --give-up")}
			}
			if givesUp {
				if err := a.canAsk("runs cancel --give-up", "ends a run without waiting", yes); err != nil {
					return err
				}
			}
			var r wire.Run
			var body any
			if givesUp { // which is only for a run that was cancelled
				if _, err := a.call(cmd.Context(), http.MethodGet, runPath(args[0], ""), nil, &r); err != nil {
					return err
				}
				if r.Unanswered == nil {
					r = wire.Run{}
					if _, err := a.call(cmd.Context(), http.MethodPost, runPath(args[0], "/cancel"), nil, &r); err != nil {
						return err
					}
				}
				if r.Unanswered != nil && !yes {
					if err := a.asksToGiveUp(cmd.Context(), r); err != nil {
						return err
					}
				}
				r, body = wire.Run{}, wire.CancelRun{GiveUp: true}
			}
			if err := a.show(cmd.Context(), http.MethodPost, runPath(args[0], "/cancel"), body, &r); err != nil || a.json {
				return err
			}
			if err := a.sayRun(cmd.Context(), r); err != nil {
				return err
			}
			switch {
			case r.Unanswered != nil:
				say(a.errOut, "It ends when that has answered. If it never comes back, end the run without waiting: %s\n", a.command("runs", "cancel", r.ID, "--give-up"))
			case givesUp && r.Steps.Failed > 0:
				say(a.errOut, "See what has failed, and where to look for it: %s\n", a.command("runs", "show", r.ID))
			}
			return nil
		},
	}
	giveUpFlag(c, &givesUp)
	yesFlag(c, &yes)
	return c
}

func giveUpFlag(c *cobra.Command, givesUp *bool) {
	c.Flags().BoolVar(givesUp, "give-up", false, "do not wait for a server that never comes back")
}

// asksToGiveUp says what a server can still do for a run that was cancelled, and asks whether that shall end without its answer.
func (a *app) asksToGiveUp(ctx context.Context, r wire.Run) error {
	say(a.errOut, "%s\nEnd the run without waiting? [y/N] ", whatCanStillHappen(r, time.Now()))
	return a.agrees(ctx, "the run still waits")
}

// whatCanStillHappen is the question before a run is given up. The page says the same.
func whatCanStillHappen(r wire.Run, now time.Time) string {
	u := r.Unanswered
	servers := make([]string, 0, len(u.Servers))
	for _, name := range u.Servers {
		servers = append(servers, "“"+name+"”")
	}
	who, it := cmp.Or(strings.Join(servers, " and "), "The server"), "It"
	has := " has"
	if len(servers) > 1 {
		has, it = " have", "They"
	}
	text := who + has + " not answered"
	if r.WaitsSince != nil {
		text += " since " + dayOf(*r.WaitsSince, now)
	}
	var does []string
	says := func(verb string, n int64, one, many string) {
		switch {
		case n == 0:
		case len(does) > 0 && one == "file or folder":
			does = append(does, verb+" "+grouped(n))
		default:
			does = append(does, verb+" "+countLarge(n, one, many))
		}
	}
	says("rename", u.Renames, "file or folder", "files or folders")
	says("delete", u.Deletions, "file or folder", "files or folders")
	says("replace", u.Replacements, "file", "files")
	says("make", u.Copies, "copy", "copies")
	switch last := len(does) - 1; {
	case last < 0:
		return text + ". No file there can change any more, but an unfinished copy can stay."
	case last > 0:
		does = []string{strings.Join(does[:last], ", ") + " and " + does[last]}
	}
	return fmt.Sprintf("%s. %s may still %s. filebridge will not notice.", text, it, does[0])
}

func (a *app) listRuns(ctx context.Context, name string) error {
	j, err := a.job(ctx, name)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "RUN\tBEGAN\tBY\tSTATE\tDONE\tFAILED\tTO COPY\n")
	query, isEmpty, olderGone := url.Values{"job": {j.ID}}, true, false
	for {
		var page wire.Runs
		if err := a.show(ctx, http.MethodGet, "/v1/runs?"+query.Encode(), nil, &page); err != nil {
			return err
		}
		for _, r := range page.Runs {
			isEmpty = false
			state := string(r.State)
			if hasEndedRun(r) {
				state = resultText(r.Result)
			}
			say(w, "%s\t%s\t%s\t%s\t%d/%d\t%d\t%s\n", r.ID, r.StartedAt.Local().Format(timeFormat), begunBy(r.By), state, r.Steps.Done, r.Steps.Total, r.Steps.Failed, units.Size(r.Bytes.Total))
		}
		if olderGone = page.OlderGone; page.Next == nil {
			break
		}
		query.Set("cursor", *page.Next)
	}
	switch {
	case a.json:
		return nil
	case isEmpty:
		say(a.out, "“%s” has had no run yet. Begin one with: %s\n", cmp.Or(j.Name, j.ID), a.command("run", named(cmp.Or(j.Name, j.ID))))
		return nil
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if olderGone {
		say(a.out, "Older runs are not kept, but for those with something in the trash.\n")
	}
	return nil
}

func begunBy(by wire.RunBy) string {
	switch by {
	case wire.ByPerson:
		return "you"
	case wire.BySchedule:
		return "its time"
	case wire.ByChange:
		return "a change"
	case wire.ByScript:
		return "a command with --yes"
	}
	return string(by)
}

// groups are the names of the groups in a plan, for the help.
const groups = "new, changed, moved, returns, kind, older, other_changed, gone, only_there, conflict, unclear and left"

func (a *app) runsShowCommand() *cobra.Command {
	var group string
	c := &cobra.Command{
		Use:   "show RUN",
		Short: "Show the plan or the report of a run, with each file at both sides",
		Long: `Show the plan or the report of a run: what is different, what happens with it or has happened, and each file
with its time and its size at both sides. Files that are the same are only counted.

With --group, show only one group. The groups are ` + groups + `.

With --json, the answers of the engine follow each other: first the run, then pages with the entries.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("group") && group == "" { // a variable that a script has not set
				return usageError{errors.New("the name of the group is empty")}
			}
			return a.showRun(cmd.Context(), args[0], group)
		},
	}
	c.Flags().StringVar(&group, "group", "", "only the entries of this `group`")
	return c
}

func (a *app) showRun(ctx context.Context, id, group string) error {
	var r wire.Run
	if err := a.show(ctx, http.MethodGet, runPath(id, ""), nil, &r); err != nil {
		return err
	}
	filter := url.Values{}
	if group != "" {
		filter.Set("group", group)
	}
	if a.json {
		for {
			var page wire.RunEntries
			if err := a.show(ctx, http.MethodGet, entriesPath(id, filter), nil, &page); err != nil || page.Next == nil {
				return err
			}
			filter.Set("cursor", *page.Next)
		}
	}
	var j wire.Job
	if _, err := a.call(ctx, http.MethodGet, jobPath(r.Job, ""), nil, &j); err != nil {
		return err
	}
	s, now := a.sidesOf(ctx, j), time.Now()
	if group == "" {
		place := a.placesOf(ctx)
		say(a.out, "Original: %s\nTarget:   %s\nBegan:    %s\n", place(j.A), place(j.B), r.StartedAt.Local().Format(timeFormat))
		if r.EndedAt != nil {
			say(a.out, "Ended:    %s\n", r.EndedAt.Local().Format(timeFormat))
		}
		say(a.out, "%s: %s\n\n", r.ID, describeRun(r, now))
		if err := a.printPlan(ctx, r, s); err != nil {
			return err
		}
		say(a.out, "\n")
	}
	isEmpty := true
	for {
		var page wire.RunEntries
		if _, err := a.call(ctx, http.MethodGet, entriesPath(id, filter), nil, &page); err != nil {
			return err
		}
		w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0) // for each page, or a large plan would stay in memory
		if isEmpty && len(page.Entries) > 0 {
			isEmpty = false
			say(w, "GROUP\tSTATE\tPATH\t%s\t%s\tWHAT HAPPENS\n", strings.ToUpper(s.a), strings.ToUpper(s.b))
		}
		for _, e := range page.Entries {
			name := s.path(e)
			if e.Kind == wire.Folder {
				name += "/"
			}
			say(w, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Group, e.State, name, printSide(e.A), printSide(e.B), whatHappens(e))
		}
		if err := w.Flush(); err != nil {
			return err
		}
		if page.Next == nil {
			break
		}
		filter.Set("cursor", *page.Next)
	}
	if isEmpty && group != "" {
		say(a.out, "Nothing is in the group %s.\n", group)
	}
	if r.State == wire.RunReady && group == "" {
		a.sayHowToGoOn(r, tallyOf(r), s)
	}
	return nil
}

// printSide is what one side has of an entry.
func printSide(e *wire.EntrySide) string {
	switch {
	case e == nil:
		return "-"
	case e.Kind == wire.Folder:
		return "a folder"
	}
	size, at := "no size", "no time"
	if e.Size != nil {
		size = units.Size(*e.Size)
	}
	if e.MTime != nil {
		at = e.MTime.Local().Format(timeFormat)
	}
	return at + ", " + size
}

// whatHappens is the step of an entry, or why there is none.
func whatHappens(e wire.RunEntry) string {
	if e.Error != nil && e.State != "done" {
		return reasonOf(e)
	}
	if e.State == "left" && e.Step != "" && e.Step != "none" { // the run has ended before that, or a brake has held it back
		if e.Trash != "" && e.Step == "copy" {
			return "not done, and the old one is in the trash"
		}
		return "not done"
	}
	switch e.Choice {
	case "leave":
		return "nothing, as you have said"
	case "never":
		return "nothing, and it is left out from now on"
	case "same":
		return "nothing, because you have said that they are the same"
	}
	text := map[string]string{"copy": "copy", "delete": "delete", "move": "rename", "both": "keep both"}[e.Step]
	switch {
	case text == "":
		text = "nothing"
	case e.Step == "copy" && e.A != nil && e.B != nil:
		text = "replace"
	case e.Step == "move":
		text += ", it was " + e.From
	case e.Step == "delete" && e.Files > 0:
		text += ", with " + countLarge(e.Files+e.Along, "file", "files") + " in it"
	}
	return text
}

func (a *app) runsChooseCommand() *cobra.Command {
	var group, use string
	is := map[string]*bool{}
	c := &cobra.Command{
		Use:   "choose RUN (--group GROUP | PATH...) (--do | --leave | --never | --read | --same | --both | --use WHICH)",
		Short: "Say what happens with some files of a plan that waits",
		Long: `Say what happens with some files of a plan that waits for an answer. Choose them with their paths, as
"filebridge runs show" has them, or a whole group. A path of a folder is about everything in it.

  --do     do what the plan would do with it, or copy the original over a file that nobody can compare.
  --leave  leave it as it is. If something would be deleted or replaced, that holds until one of the two
           files changes. "filebridge jobs show" names the job.
  --never  leave it out from now on. That adds a pattern to the job, see "filebridge jobs change".
  --read   read both files, up to four at a time, and compare their content.
  --same   the two files are the same, although nobody can tell.
  --both, --use first, --use second and --use newer are for a file that was changed at both sides` + notYet + `.

Nothing is done yet: "filebridge runs start RUN" begins the work. Only with that is written down what shall
stay as it is, so it is needed also if nothing else is left to do.`,
		Example: `  filebridge runs choose r_abcdefghijkl --group only_there --leave
  filebridge runs choose r_abcdefghijkl photos/2019 notes.txt --do
  filebridge runs choose r_abcdefghijkl --group unclear --read`,
		Args: usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var choice string
			for _, one := range slices.Sorted(func(yield func(string) bool) {
				for name, isChosen := range is {
					if *isChosen && !yield(name) {
						return
					}
				}
			}) {
				if choice != "" {
					return usageError{errors.New("only one choice is possible at a time")}
				}
				choice = one
			}
			if cmd.Flags().Changed("use") {
				word, isKnown := map[string]string{"first": "a", "second": "b", "newer": "newer"}[use]
				switch {
				case !isKnown:
					return usageError{fmt.Errorf("--use must be first, second or newer, and not %q", use)}
				case choice != "":
					return usageError{errors.New("only one choice is possible at a time")}
				}
				choice = word
			}
			hasGroup, paths := cmd.Flags().Changed("group"), args[1:]
			switch {
			case choice == "":
				return usageError{errors.New("say what happens: --do, --leave, --never, --read, --same, --both or --use")}
			case hasGroup == (len(paths) > 0):
				return usageError{errors.New("name either --group or at least one path")}
			case hasGroup && group == "", slices.Contains(paths, ""):
				return usageError{errors.New("the name of the group or a path is empty")}
			}
			return a.choose(cmd.Context(), args[0], group, paths, choice)
		},
	}
	for _, one := range [][2]string{{"do", "do it"}, {"leave", "leave it as it is"}, {"never", "leave it out from now on"}, {"read", "read both files and compare their content"},
		{"same", "the two files are the same"}, {"both", "keep both versions" + notYet}} {
		is[one[0]] = c.Flags().Bool(one[0], false, one[1])
	}
	c.Flags().StringVar(&group, "group", "", "all entries of this `group`: "+groups)
	c.Flags().StringVar(&use, "use", "", "take the version of the `first` or second folder, or the newer one"+notYet)
	return c
}

// mostAtOnce is how many entries one request names.
const mostAtOnce = 10_000

// choose sends a choice for a group, or for paths. The engine knows an entry by its id, and people by its path.
func (a *app) choose(ctx context.Context, id, group string, paths []string, choice string) error {
	var r wire.Run
	if _, err := a.call(ctx, http.MethodGet, runPath(id, ""), nil, &r); err != nil {
		return err
	}
	var j wire.Job
	if _, err := a.call(ctx, http.MethodGet, jobPath(r.Job, ""), nil, &j); err != nil {
		return err
	}
	requests := []wire.Choose{{Group: group, Choice: choice}}
	if group == "" {
		ids, err := a.entriesAt(ctx, id, j, paths, choice)
		if err != nil {
			return err
		}
		requests = nil
		for some := range slices.Chunk(ids, mostAtOnce) {
			requests = append(requests, wire.Choose{IDs: some, Choice: choice})
		}
	}
	for _, one := range requests {
		if _, err := a.call(ctx, http.MethodPost, runPath(id, "/choose"), one, &r); err != nil {
			return err
		}
	}
	if choice == "read" { // the plan is another one afterwards, so there is no use in showing it before
		f := runFollower{app: a, progress: a.newProgress(), job: j, until: func(r wire.Run) bool { return r.State == wire.RunReady || hasEndedRun(r) }}
		if err := a.withTrust(ctx, func() error { return f.follow(ctx, id) }); err != nil {
			// Not as for a look: the end of the run would take away all that somebody has said about this plan.
			say(a.errOut, "The engine goes on with reading the files. See how it goes with: %s\n", a.command("runs", "show", id))
			return err
		}
		r = f.last
	}
	if a.json {
		return a.show(ctx, http.MethodGet, runPath(id, ""), nil, nil)
	}
	s := a.sidesOf(ctx, j)
	if err := a.printPlan(ctx, r, s); err != nil {
		return err
	}
	will := tallyOf(r)
	a.sayHowToGoOn(r, will, s)
	if len(r.Brakes) == 0 && will.steps() == 0 { // without that, the next run would ask again, or delete what shall stay
		say(a.out, "Nothing would be changed. Keep what you have said with: %s\n", a.command("runs", "start", id))
	}
	return nil
}

// entriesAt returns the ids of the entries at some paths. A folder that has no entry stands for everything in it that can be answered like that.
func (a *app) entriesAt(ctx context.Context, run string, j wire.Job, paths []string, choice string) (ids []string, err error) {
	s := a.sidesOf(ctx, j)
	for _, typed := range paths {
		written := strings.Trim(path.Clean("/"+typed), "/")
		want, folder := norm.NFC.String(written), path.Dir("/" + written)[1:]
		above := norm.NFC.String(folder)
		is := func(e wire.RunEntry, like func(name string) bool) bool {
			return like(norm.NFC.String(e.Path)) || like(norm.NFC.String(s.path(e)))
		}
		var found []string
		isKnown := false
		// What is in the folder itself comes before everything that is deeper in it.
		err := a.eachIn(ctx, run, folder, func(e wire.RunEntry) bool {
			if is(e, func(name string) bool { return name == want }) {
				found, isKnown = append(found, e.ID), true
			}
			return !isKnown && is(e, func(name string) bool { return strings.TrimSuffix(path.Dir("/" + name)[1:], "/") == above })
		})
		if err == nil && !isKnown && want != "" {
			err = a.eachIn(ctx, run, written, func(e wire.RunEntry) bool {
				if isKnown = true; slices.Contains(e.Choices, choice) {
					found = append(found, e.ID)
				}
				return true
			})
		}
		switch {
		case err != nil:
			return nil, err
		case !isKnown:
			return nil, wire.Errorf(wire.CodeNotFound, "nothing in this plan has the path %q. See: %s", typed, a.command("runs", "show", run))
		case len(found) == 0:
			return nil, wire.Errorf(wire.CodeBadRequest, "nothing in %q can be answered with %q", typed, choice)
		}
		ids = append(ids, found...)
	}
	return ids, nil
}

// eachIn is eachEntry for a folder, whose name can be written as the engine has it, as it is on a disk, or with the other form of a letter with an accent:
// the engine knows a folder only as one of the two sides writes it.
func (a *app) eachIn(ctx context.Context, run, folder string, do func(wire.RunEntry) bool) error {
	var forms []string
	for _, form := range []string{folder, toEngine(folder), norm.NFC.String(folder), norm.NFD.String(folder)} {
		if !slices.Contains(forms, form) {
			forms = append(forms, form)
		}
	}
	for _, form := range forms {
		filter, isEmpty := url.Values{}, true
		if form != "" {
			filter.Set("folder", form)
		}
		err := a.eachEntry(ctx, run, filter, func(e wire.RunEntry) bool {
			isEmpty = false
			return do(e)
		})
		if err != nil || !isEmpty {
			return err
		}
	}
	return nil
}

func (a *app) runsStartCommand() *cobra.Command {
	var accept, hold []string
	var wait waiting
	c := &cobra.Command{
		Use:   "start RUN",
		Short: "Begin the work of a plan that waits for an answer",
		Long: `Begin the work of a plan that waits for an answer, and go with it to its end. Look at the plan before that, with
"filebridge runs show RUN".

If something in the plan looks like an accident, it needs an answer for each reason that the plan names
after STOP. --accept lets everything of that happen. --hold leaves what would be deleted or replaced
because of it, and does the rest; it stays so in later runs until somebody accepts it. The answer is for
this plan only.

The exit codes are those of "filebridge compare".`,
		Example: `  filebridge runs start r_abcdefghijkl
  filebridge runs start r_abcdefghijkl --accept many_deleted`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.inTime(cmd.Context(), wait, func(ctx context.Context) error {
				var r wire.Run
				if _, err := a.call(ctx, http.MethodGet, runPath(args[0], ""), nil, &r); err != nil {
					return err
				}
				var j wire.Job
				if _, err := a.call(ctx, http.MethodGet, jobPath(r.Job, ""), nil, &j); err != nil {
					return err
				}
				if r.State != wire.RunReady {
					return wire.Errorf(wire.CodeChanged, "this run has no plan that waits: %s", describeRun(r, time.Now()))
				}
				err := a.startRun(ctx, j, r, wire.StartRun{Seen: r.Seen, Accept: accept, Hold: hold}, wait)
				if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeNeedsAnswer {
					if e.Details != nil && len(e.Details.Brakes) > 0 && !a.json {
						open, s := r, a.sidesOf(ctx, j)
						open.Brakes = e.Details.Brakes
						if err := a.printBrakes(ctx, open, s); err != nil {
							return err
						}
						a.sayHowToGoOn(r, tallyOf(r), s)
					}
					return staysError{err}
				}
				return err
			})
		},
	}
	c.Flags().StringArrayVar(&accept, "accept", nil, "let everything happen that this `reason` has stopped, such as many_deleted; can be repeated")
	c.Flags().StringArrayVar(&hold, "hold", nil, "do the rest, and leave what this `reason` has stopped; can be repeated")
	giveUpAfterFlag(c, &wait, "the work is paused then")
	return c
}
