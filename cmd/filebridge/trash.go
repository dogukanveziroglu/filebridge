package main

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) trashCommand() *cobra.Command {
	var filter func(ctx context.Context, args []string) (wire.TrashFilter, error)
	c := &cobra.Command{
		Use:   "trash [CONNECTION]",
		Short: "Show what is in the trash, put it back, or delete it for good",
		Long: `Show what is in the trash, the newest first: where it was, and where it is now. "deleted" stands
for what somebody has deleted with filebridge, "moved" for the original of something that was moved to
another connection, and "replaced" for the old version of a file whose name "filebridge cp --replace" or
"--update" has given to a new one. With --deleted, show what was deleted or moved, and with --replaced
only old versions. With --transfer, show only what one transfer has put there, also if it was removed
from the list. With the ID or the name of a connection, show only what was there. On this computer, that is "local".

An S3 bucket that keeps versions only hides what is deleted. That is at no other place, so the list says
"kept by the bucket", and until when, if the bucket has a rule for that.

All of it stays here also when its transfer is removed from the list. It takes up space until it is
deleted for good, with "filebridge trash empty" or "filebridge trash delete".`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			which, err := filter(cmd.Context(), args)
			if err != nil {
				return err
			}
			return a.listTrash(cmd.Context(), which)
		},
	}
	filter = a.filterFlags(c)
	c.AddCommand(a.trashRestoreCommand(), a.trashEmptyCommand(), a.trashDeleteCommand(), a.trashForgetCommand())
	return c
}

func (a *app) trashRestoreCommand() *cobra.Command {
	var wait waiting
	var run string
	c := &cobra.Command{
		Use:   "restore (ID... | --run RUN)",
		Short: "Put things back that are in the trash",
		Long: `Put things back to where they were. "filebridge trash" shows their IDs. A folder that is gone is
made again. If something else has the name by now, the thing gets a new one, such as
"name (2).ext". So an old version comes back beside the new one, and replaces nothing. In an S3 bucket
that keeps versions, a folder goes into the one that has its name by now, and only the files in it get
new names where that is needed.

With --run, put back everything that this run of a comparison has deleted, see "filebridge runs". It comes
back in the target, where the run has deleted it, and not in the original, so the next comparison can want to
delete it there again. The command says how to bring it into the original. The old versions of files that the
run has replaced stay in the trash: "filebridge trash --run RUN --replaced" shows them.

The exit code is 1 if anything was not put back. It is still in the trash then.

` + aboutWaitingInAPause,
		Example: `  filebridge trash restore ID
  filebridge trash restore --run r_abcdefghijkl`,
		RunE: func(cmd *cobra.Command, args []string) error {
			switch isRun := cmd.Flags().Changed("run"); {
			case isRun && run == "": // a variable that a script has not set
				return usageError{errors.New("the ID of the run is empty")}
			case isRun == (len(args) > 0):
				return usageError{errors.New("name what shall come back: its IDs, or a run with --run")}
			case isRun:
				return a.restoreRun(cmd.Context(), run, wait)
			}
			return a.transfer(cmd.Context(), wire.OperationRestore, "/v1/trash/restore", wire.RestoreTrash{IDs: args}, wait)
		},
	}
	waitFlags(c, &wait)
	c.Flags().StringVar(&run, "run", "", "everything that the run with this `ID` has deleted, see \"filebridge compare\"")
	return c
}

// mostBack is how many things come back with one transfer.
const mostBack = 1000

// restoreRun puts back what a run has deleted, as the button of its report does.
func (a *app) restoreRun(ctx context.Context, id string, wait waiting) error {
	all, err := a.allEntries(ctx, wire.TrashFilter{Run: &id})
	if err != nil {
		return err
	}
	var back []string
	var old, onWay, going int64
	for _, e := range all {
		switch {
		case e.Replaced:
			old++
		case e.Restoring:
			onWay++
		case e.Erasing || e.Incomplete && e.Way != wire.WayVersions: // see notes
			going++
		default:
			back = append(back, e.ID)
		}
	}
	var r wire.Run
	_, callErr := a.call(ctx, http.MethodGet, runPath(id, ""), nil, &r)
	if len(back) == 0 {
		if len(all) == 0 && callErr != nil { // there is no such run. If only its job was removed, the trash still knows it
			return callErr
		}
		switch {
		case onWay > 0:
			a.done("What this run has deleted is on its way back already.")
		case going == 0:
			a.done("Nothing that this run has deleted is in the trash any more.")
		}
	}
	for some := range slices.Chunk(back, mostBack) {
		one := a.transfer(ctx, wire.OperationRestore, "/v1/trash/restore", wire.RestoreTrash{IDs: some}, wait)
		err = errors.Join(err, one)
		if e, ok := errors.AsType[endedError](one); ctx.Err() != nil || ok && e.code == exitGaveUp {
			return err
		}
	}
	if going > 0 {
		err = errors.Join(err, endedError{countLarge(going, "thing", "things") + " cannot be put back, because a deletion for good has begun. See: " + a.command("trash", "--run", id), exitError})
	}
	if a.json {
		return err
	}
	longer, cancel := outlive(ctx)
	defer cancel()
	var j wire.Job
	if _, jobErr := a.call(longer, http.MethodGet, jobPath(r.Job, ""), nil, &j); len(back) > 0 && callErr == nil && jobErr == nil {
		s, place := a.sidesOf(longer, j), a.placesOf(longer)
		say(a.out, "What this run has deleted comes back in %s, and not in %s, so the next comparison can want to delete it again. Bring it to %s too with: %s\n",
			s.b, s.a, s.a, a.command("compare", "--", quote(place(j.B)), quote(place(j.A))))
	}
	if old > 0 {
		say(a.out, "The old versions of %s that it has replaced are still in the trash. See: %s\n", countLarge(old, "file", "files"), a.command("trash", "--run", id, "--replaced"))
	}
	return err
}

// connectionIn returns the id of the connection that a command names, or nil if it names none. A variable that a
// script has not set must not mean all of them. People write "NAS:" too, as for a place in it.
func (a *app) connectionIn(ctx context.Context, args []string) (*string, error) {
	switch {
	case len(args) == 0:
		return nil, nil
	case args[0] == "":
		return nil, usageError{errors.New("the ID of the connection is empty")}
	}
	id, err := a.idOf(ctx, strings.TrimSuffix(args[0], ":"))
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// filterFlags adds the options that choose between what was deleted, what was replaced, and what one transfer has put
// into the trash. The function that it returns reads them and the connection.
func (a *app) filterFlags(c *cobra.Command) func(ctx context.Context, args []string) (wire.TrashFilter, error) {
	var deleted, replaced bool
	var transfer, run string
	c.Flags().BoolVar(&deleted, "deleted", false, "only what somebody has deleted, or moved to another connection")
	c.Flags().BoolVar(&replaced, "replaced", false, "only the old versions of files that a copy has replaced")
	c.Flags().StringVar(&transfer, "transfer", "", "only what the transfer with this `ID` has put there")
	c.Flags().StringVar(&run, "run", "", "only what the run with this `ID` has put there, see \"filebridge compare\"")
	return func(ctx context.Context, args []string) (which wire.TrashFilter, err error) {
		if c.Flags().Changed("transfer") {
			if transfer == "" { // a variable that a script has not set
				return which, usageError{errors.New("the ID of the transfer is empty")}
			}
			which.Transfer = &transfer
		}
		if c.Flags().Changed("run") {
			if run == "" {
				return which, usageError{errors.New("the ID of the run is empty")}
			}
			which.Run = &run
		}
		switch {
		case deleted && replaced:
			return which, usageError{errors.New("only one of --deleted and --replaced is possible; without them, it is about both")}
		case c.Flags().Changed("deleted") && !deleted, c.Flags().Changed("replaced") && !replaced:
			// "--replaced=false" could mean what was deleted. It must not mean both.
			return which, usageError{errors.New("--deleted and --replaced cannot be false; use the other one, or none of them for both")}
		case deleted || replaced:
			which.Replaced = &replaced
		}
		which.Connection, err = a.connectionIn(ctx, args)
		return which, err
	}
}

func (a *app) transfersRestoreCommand() *cobra.Command {
	var wait waiting
	c := &cobra.Command{
		Use:   "restore ID",
		Short: "Put back what a transfer has deleted or moved to another connection",
		Long: `Put back everything that a transfer has put into the trash and that is still there. That is a
transfer of its own. For single things, see "filebridge trash".

After a move to another connection, these are the originals. The copies stay where they are.

This is not possible for a copy that has replaced files: the new ones would stay. "filebridge trash
--replaced" shows the old versions, which can be put back one by one.

The exit code is 1 if anything was not put back. It is still in the trash then.

` + aboutWaitingInAPause,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			t, answer, err := a.begin(ctx, wire.OperationRestore, transferPath(args[0], "/restore"), nil, wait)
			if err != nil {
				return err
			}
			err = a.finish(ctx, wire.OperationRestore, t, answer, wait)
			if !wait.detach && !a.json {
				a.sayWhereCopiesAre(ctx, args[0])
			}
			return err
		},
	}
	waitFlags(c, &wait)
	return c
}

// sayWhereCopiesAre reminds of the copies after the originals of a move are back. For another transfer it says nothing,
// and also if the move is not in the list any more.
func (a *app) sayWhereCopiesAre(ctx context.Context, id string) {
	longer, cancel := outlive(ctx)
	defer cancel()
	var moved wire.Transfer
	if _, err := a.call(longer, http.MethodGet, transferPath(id, ""), nil, &moved); err == nil && moved.Originals != nil && moved.Target != nil {
		say(a.out, "The copies stay at %s\n", printTarget(moved))
	}
}

// trashPath is the route for one page of the trash. The first one has an empty cursor.
func trashPath(which wire.TrashFilter, cursor string) string {
	query := url.Values{}
	if which.Connection != nil {
		query.Set("connection", *which.Connection)
	}
	if which.Before != nil {
		query.Set("before", which.Before.Format(time.RFC3339Nano))
	}
	if which.Replaced != nil {
		query.Set("replaced", strconv.FormatBool(*which.Replaced))
	}
	if which.Transfer != nil {
		query.Set("transfer", *which.Transfer)
	}
	if which.Run != nil {
		query.Set("run", *which.Run)
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	return "/v1/trash?" + query.Encode()
}

// entries goes through the list of the trash.
func (a *app) entries(ctx context.Context, which wire.TrashFilter) iter.Seq2[wire.TrashEntry, error] {
	return func(yield func(wire.TrashEntry, error) bool) {
		for cursor := ""; ; {
			var page wire.Trash
			if _, err := a.call(ctx, http.MethodGet, trashPath(which, cursor), nil, &page); err != nil {
				yield(wire.TrashEntry{}, err)
				return
			}
			for _, e := range page.Entries {
				if !yield(e, nil) {
					return
				}
			}
			if page.Next == nil {
				return
			}
			cursor = *page.Next
		}
	}
}

func (a *app) allEntries(ctx context.Context, which wire.TrashFilter) (all []wire.TrashEntry, err error) {
	for e, err := range a.entries(ctx, which) {
		if err != nil {
			return nil, err
		}
		all = append(all, e)
	}
	return all, nil
}

func (a *app) listTrash(ctx context.Context, which wire.TrashFilter) error {
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "ID\tWHAT\tSINCE\tSIZE\tWAS\tIS NOW\n")
	isEmpty := true
	for cursor := ""; ; {
		var page wire.Trash
		if err := a.show(ctx, http.MethodGet, trashPath(which, cursor), nil, &page); err != nil {
			return err
		}
		for _, e := range page.Entries {
			isEmpty = false
			size := "-"
			if e.Size != nil {
				size = units.Size(*e.Size)
			}
			say(w, "%s\t%s\t%s\t%s\t%s\t%s%s\n", e.ID, whatHappened(e), e.DeletedAt.Local().Format(timeFormat), size, oldPlace(e), placeNow(e), notes(e))
		}
		if page.Next == nil {
			break
		}
		cursor = *page.Next
	}
	if a.json {
		return nil
	}
	if isEmpty {
		a.done(nothingInTrash(which, ""))
		return nil
	}
	return w.Flush()
}

// whatHappened says why something is in the trash.
func whatHappened(e wire.TrashEntry) string {
	switch {
	case e.Replaced:
		return "replaced"
	case e.MovedTo != nil:
		return "moved"
	}
	return "deleted"
}

// whatMatches says the same for everything that a filter lets through, in which nil stands for all.
func whatMatches(replaced *bool) string {
	switch {
	case replaced == nil:
		return "deleted, moved or replaced"
	case *replaced:
		return "replaced"
	}
	return "deleted or moved"
}

// oldPlace says where something in the trash was.
func oldPlace(e wire.TrashEntry) string {
	place := printPlace(wire.Location{Connection: e.Connection, Path: e.Path})
	if e.Kind != nil && *e.Kind == wire.Folder {
		place += "/"
	}
	return place
}

// placeNow says where it is now.
func placeNow(e wire.TrashEntry) string {
	switch {
	case e.Way != wire.WayVersions:
	case e.Problem != nil && e.Problem.Code == wire.CodePathNotFound: // somebody has brought it back or deleted it for good
		return "not there any more"
	case e.UntilUnknown:
		return "kept by the bucket; its rules may delete it, and nobody could read them (s3:GetLifecycleConfiguration)"
	case e.Until != nil:
		return "kept by the bucket until " + e.Until.Local().Format("2 January 2006")
	default:
		return "kept by the bucket"
	}
	return printPlace(wire.Location{Connection: e.Connection, Path: e.Place})
}

// hasToBeSeen reports whether there can be something at the place of an entry that nobody has seen yet, such as something new
// in the original of a move. For these the engine knows it. Of everything else, an erase has found it.
func hasToBeSeen(e wire.TrashEntry) bool {
	return e.Unproven || e.MovedTo == nil && e.Mark != ""
}

// hasToBeRead reports whether the user has to read of an entry before it goes for good, also if it is inside of what was chosen.
// The engine wants to hear of everything that is something else than before.
func hasToBeRead(e wire.TrashEntry) bool {
	return e.Unproven || e.Mark != ""
}

// notes says what somebody has to know before he does something with an entry.
func notes(e wire.TrashEntry) string {
	var all []string
	if e.Restoring {
		all = append(all, "on its way back")
	}
	switch {
	case e.Erasing:
		all = append(all, "being deleted for good")
	case e.Incomplete && e.Way == wire.WayVersions: // which comes back file by file, each as it was
		all = append(all, "a part of it can be gone; what is left can still be put back")
	case e.Incomplete:
		all = append(all, "a part of it can be gone, so it can only be deleted for good")
	}
	if e.Unclear {
		all = append(all, "nobody knows whether all of it is there")
	}
	switch { // of what a bucket hides, placeNow says it
	case e.Way == wire.WayVersions:
	case e.UntilUnknown:
		all = append(all, "the rules of the bucket may delete it, and nobody could read them (s3:GetLifecycleConfiguration)")
	case e.Until != nil:
		all = append(all, "the rules of the bucket can delete it after "+e.Until.Local().Format("2 January 2006"))
	}
	if e.Holds > 0 {
		all = append(all, count(e.Holds, "more thing of this list is inside of it", "more things of this list are inside of it"))
	}
	// Such an original may be the only one that has what is new in it. That it has a copy would say the opposite.
	if e.MovedTo != nil && !e.Unproven {
		all = append(all, "its copy went to "+printPlace(*e.MovedTo))
	}
	if e.Unproven && e.Problem != nil {
		all = append(all, e.Problem.Message)
	} else if e.Problem != nil {
		all = append(all, "the last try has failed: "+e.Problem.Message)
	}
	if len(all) == 0 {
		return ""
	}
	return " (" + strings.Join(all, "; ") + ")"
}
