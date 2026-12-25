package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands that delete for good what is in the trash, or take it off the list.

func (a *app) trashEmptyCommand() *cobra.Command {
	var age string
	var yes, detach bool
	c := &cobra.Command{
		Use:   "empty [CONNECTION]",
		Short: "Delete everything in the trash for good",
		Long: `Delete everything that is in the trash for good, or only what was deleted at one connection or
before some time. Nobody can bring it back. The command says how much that is and asks first. With
--yes, it only says it, on standard error.

What another transfer works with stays, and so does everything of which nobody knows whether all of
it has got into the trash. This works on this computer and over SFTP and SMB, and in part over FTP and
WebDAV. What filebridge cannot delete safely stays, with the reason.

Ctrl+C ends the work, and what is not deleted yet stays in the trash. The exit code is 1 if something
could not be deleted, or if another transfer still works with everything. It is 0 if there was nothing
to delete. With --json, the output at the end is that of "filebridge transfers ID --json", or of
"filebridge trash --json" if there was nothing to delete.`,
		Example: `  filebridge trash empty c_abcdefghijkl
  filebridge trash empty --older-than 30d --yes`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			connection, err := connectionIn(args)
			if err != nil {
				return err
			}
			which := wire.TrashFilter{Connection: connection}
			if cmd.Flags().Changed("older-than") {
				length, words, err := parseAge(age)
				if err != nil {
					return err
				}
				which.Before, age = new(time.Now().Add(-length).UTC()), words
			}
			return a.emptyTrash(cmd.Context(), which, age, yes, detach)
		},
	}
	c.Flags().StringVar(&age, "older-than", "", "only what was deleted longer ago than this `time`: a whole number with h, d or w, such as 30d")
	eraseFlags(c, &yes, &detach)
	return c
}

func (a *app) trashDeleteCommand() *cobra.Command {
	var yes, detach bool
	c := &cobra.Command{
		Use:   "delete ID...",
		Short: "Delete single things in the trash for good",
		Long: `Delete things for good that are in the trash. "filebridge trash" shows their IDs. Nobody can bring
them back. A folder goes with everything in it, also with what was deleted in it earlier and has an ID
of its own. The command shows what goes and asks first.

Ctrl+C ends the work, and what is not deleted yet stays in the trash. The exit code is 1 if something
could not be deleted.`,
		Args: usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.deleteFromTrash(cmd.Context(), args, yes, detach)
		},
	}
	eraseFlags(c, &yes, &detach)
	return c
}

func eraseFlags(c *cobra.Command, yes, detach *bool) {
	c.Flags().BoolVar(yes, "yes", false, "do not ask")
	detachFlag(c, detach)
}

func (a *app) trashForgetCommand() *cobra.Command {
	var missing bool
	c := &cobra.Command{
		Use:   "forget ID... | --missing [CONNECTION]",
		Short: "Take things off the list of the trash that filebridge cannot find or delete",
		Long: `Take things off the list of the trash. No file is touched: what is still there stays, and filebridge
can neither put it back nor delete it any more.

This is only for things that filebridge has tried to put back or to delete for good and could not.
"filebridge trash" shows the reason. With --missing, it takes everything off the list that was not at
its place, for example because you have deleted it with another program, and says what that was. If
only its disk is away, connect that instead.`,
		Example: `  filebridge trash forget --missing c_abcdefghijkl`,
		Args: usage(func(cmd *cobra.Command, args []string) error {
			if missing {
				return cobra.MaximumNArgs(1)(cmd, args)
			}
			return cobra.MinimumNArgs(1)(cmd, args)
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			which, missed := wire.ForgetTrash{IDs: args}, []wire.TrashEntry(nil)
			if missing {
				connection, err := connectionIn(args)
				if err != nil {
					return err
				}
				which = wire.ForgetTrash{Missing: true, Connection: connection}
				// Afterwards, nothing says any more where these things were.
				for e, err := range a.entries(cmd.Context(), wire.TrashFilter{Connection: connection}) {
					if err != nil {
						return err
					}
					if e.Problem != nil && e.Problem.Code == wire.CodePathNotFound {
						missed = append(missed, e)
					}
				}
			}
			var forgotten wire.ForgottenTrash
			if err := a.show(cmd.Context(), http.MethodPost, "/v1/trash/forget", which, &forgotten); err != nil || a.json {
				return err
			}
			// What another transfer works with, or what can also be somewhere else, has stayed.
			if len(missed) > 0 {
				stays := map[string]bool{}
				for e, err := range a.entries(cmd.Context(), wire.TrashFilter{Connection: which.Connection}) {
					if err != nil {
						return err
					}
					stays[e.ID] = true
				}
				missed = slices.DeleteFunc(missed, func(e wire.TrashEntry) bool { return stays[e.ID] })
			}
			for _, e := range missed {
				say(a.out, "%s, in the trash at %s\n", oldPlace(e), placeNow(e))
			}
			a.done(fmt.Sprintf("Taken off the list: %d", forgotten.Removed))
			return nil
		},
	}
	c.Flags().BoolVar(&missing, "missing", false, "everything that was not at its place in the trash")
	return c
}

// parseAge reads a length of time such as 30d. A month has no fixed length, and nobody knows what a number
// alone means.
func parseAge(text string) (length time.Duration, words string, err error) {
	number, unit, name := strings.TrimRight(text, "hdw"), time.Duration(0), ""
	switch text[len(number):] {
	case "h":
		unit, name = time.Hour, "hour"
	case "d":
		unit, name = 24*time.Hour, "day"
	case "w":
		unit, name = 7*24*time.Hour, "week"
	}
	n, err := strconv.ParseUint(number, 10, 63)
	if err != nil || n == 0 || unit == 0 || n > uint64(math.MaxInt64/unit) {
		return 0, "", usageError{fmt.Errorf("--older-than needs a whole number with h, d or w, such as 30d, and not %q", text)}
	}
	return time.Duration(n) * unit, count(int64(n), name, name+"s"), nil
}

func count(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// emptyTrash deletes everything for good that matches. If the filter has a time, age says for the user how long
// ago that is.
func (a *app) emptyTrash(ctx context.Context, which wire.TrashFilter, age string, yes, detach bool) error {
	if err := a.canAsk("trash empty", yes); err != nil {
		return err
	}
	for try := 1; ; try++ {
		var first wire.Trash
		answer, err := a.call(ctx, http.MethodGet, trashPath(which, ""), nil, &first)
		if err != nil {
			return err
		}
		if first.Totals == nil {
			return errors.New("the engine does not say how much is in the trash")
		}
		totals := *first.Totals
		switch {
		case totals.Things == 0 && totals.Left == 0 && a.json:
			_, err := fmt.Fprintf(a.out, "%s\n", answer)
			return err
		case totals.Things == 0 && totals.Left == 0:
			a.done(nothingInTrash(which.Connection, age))
			return nil
		case totals.Things == 0:
			// The engine deletes nothing then, but it says what is in the way. If that were no failure, nobody
			// would notice that a transfer has hung for weeks and keeps everything.
			say(a.errOut, "%s\n", whatStays(totals))
		default:
			// Also with --yes: a variable that a script has not set can have made it more.
			scope := cmp.Or(of(which.Connection), " of all connections") + " for good"
			if age != "" {
				scope += ", only what was deleted more than " + age + " ago"
			}
			a.sayWhatGoes(totals, scope, nil)
			if !yes {
				if err := a.askToErase(ctx); err != nil {
					return err
				}
			}
		}
		all := wire.EraseTrash{All: &wire.AllTrash{TrashFilter: which, Seen: totals.Seen}}
		t, answer, err := a.begin(ctx, wire.OperationErase, "/v1/trash/erase", all)
		if err == nil {
			return a.finish(ctx, wire.OperationErase, t, answer, detach)
		}
		// Something has come into the trash since the look at it. Nobody has agreed to delete that, unless
		// everything shall go without a question.
		if wire.CodeOf(err) != wire.CodeChanged || try >= 3 && (yes || totals.Things == 0) {
			return err
		}
		if !yes {
			say(a.errOut, "More has come into the trash meanwhile.\n")
		}
	}
}

// of says to which connection something in the trash belongs, or nothing if that can be any.
func of(connection *string) string {
	switch {
	case connection == nil:
		return ""
	case *connection == wire.LocalID:
		return " of this computer"
	}
	return " of " + *connection
}

func nothingInTrash(connection *string, age string) string {
	if age == "" {
		return "Nothing" + of(connection) + " is in the trash."
	}
	return "Nothing" + of(connection) + " in the trash is older than " + age + "."
}

// canAsk returns an error if nobody can answer the question of a command that deletes for good.
func (a *app) canAsk(command string, yes bool) error {
	if yes || !a.json && term.IsTerminal(int(a.in.Fd())) {
		return nil
	}
	return usageError{fmt.Errorf("%q asks before it deletes; without a terminal or with --json, add --yes", command)}
}

// sayWhatGoes says what will be deleted. scope completes "This deletes 3 things". The things are named if they
// were chosen one by one.
func (a *app) sayWhatGoes(totals wire.TrashTotals, scope string, things []string) {
	size := "Nobody has counted how much that is."
	switch {
	case totals.Unsized == 0:
		size = "The files have " + formatSize(totals.Bytes) + "."
	case totals.Unsized < totals.Things:
		size = fmt.Sprintf("The files have %s; nobody has counted what is in %s, such as folders.",
			formatSize(totals.Bytes), count(totals.Unsized, "more thing", "more things"))
	}
	say(a.errOut, "This deletes %s%s. %s\n", count(totals.Things, "thing", "things"), scope, size)
	for _, thing := range things[:min(len(things), mostNames)] {
		say(a.errOut, "  %s\n", thing)
	}
	if more := len(things) - mostNames; more > 0 {
		say(a.errOut, "  and %d more\n", more)
	}
	if totals.Holds > 0 {
		say(a.errOut, "%s\n", count(totals.Holds, "more thing of the list is inside of that and goes too.", "more things of the list are inside of that and go too."))
	}
	if totals.Left > 0 {
		say(a.errOut, "%s\n", whatStays(totals))
	}
}

// askToErase returns nil if the user agrees to what sayWhatGoes has said.
func (a *app) askToErase(ctx context.Context) error {
	say(a.errOut, "Nobody can bring that back. To go on, type %q: ", "delete")
	reply, err := a.readLine(ctx)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSpace(reply) != "delete" {
		return errors.New("nothing was deleted")
	}
	return nil
}

func whatStays(totals wire.TrashTotals) string {
	return count(totals.Left, "thing stays in the trash: another transfer works with it, or nobody knows whether all of it is there.",
		"things stay in the trash: another transfer works with them, or nobody knows whether all of them is there.")
}

// mostNames is how many things a text names.
const mostNames = 10

// deleteFromTrash deletes these entries for good.
func (a *app) deleteFromTrash(ctx context.Context, ids []string, yes, detach bool) error {
	if err := a.canAsk("trash delete", yes); err != nil {
		return err
	}
	if !yes {
		chosen, err := a.findInTrash(ctx, ids)
		if err != nil {
			return err
		}
		things := make([]string, len(chosen))
		for i, e := range chosen {
			// The same place can have been deleted several times.
			things[i] = oldPlace(e) + ", deleted " + e.DeletedAt.Local().Format(timeFormat) + notes(e)
		}
		a.sayWhatGoes(totalsOf(chosen), " for good", things)
		if err := a.askToErase(ctx); err != nil {
			return err
		}
	}
	return a.transfer(ctx, wire.OperationErase, "/v1/trash/erase", wire.EraseTrash{IDs: ids}, detach)
}

// findInTrash returns these entries, each once.
func (a *app) findInTrash(ctx context.Context, ids []string) (found []wire.TrashEntry, err error) {
	missing := map[string]bool{}
	for _, id := range ids {
		missing[id] = true
	}
	for e, err := range a.entries(ctx, wire.TrashFilter{}) {
		if err != nil {
			return nil, err
		}
		if missing[e.ID] {
			found = append(found, e)
			delete(missing, e.ID)
		}
		if len(missing) == 0 {
			return found, nil
		}
	}
	i := slices.IndexFunc(ids, func(id string) bool { return missing[id] })
	return nil, fmt.Errorf("nothing in the trash has the ID %q; it may have been put back or deleted already", ids[i])
}

// sayHowToForget names the commands for what an erase could not delete, and will not be able to: things that are
// missing, and those of a server on which the engine deletes nothing for good.
func (a *app) sayHowToForget(ctx context.Context, failed []wire.TransferItem) error {
	why := map[wire.Location]wire.Code{} // by the place in the trash
	for _, item := range failed {
		if e := item.Error; e != nil && (e.Code == wire.CodePathNotFound || e.Code == wire.CodeCannotErase) {
			why[item.Source] = e.Code
		}
	}
	if len(why) == 0 {
		return nil
	}
	ids, connections := map[wire.Code][]string{}, []string(nil) // the connections are those of the missing things
	for e, err := range a.entries(ctx, wire.TrashFilter{}) {
		if err != nil {
			return err
		}
		code, found := why[wire.Location{Connection: e.Connection, Path: e.Place}]
		if !found {
			continue
		}
		ids[code] = append(ids[code], e.ID)
		if code == wire.CodePathNotFound && !slices.Contains(connections, e.Connection) {
			connections = append(connections, e.Connection)
		}
	}
	forget := func(ids []string) string {
		if len(ids) > mostNames {
			ids = []string{"ID..."}
		}
		return a.command(append([]string{"trash", "forget"}, ids...)...)
	}
	switch missing := ids[wire.CodePathNotFound]; {
	case len(missing) == 0:
	case len(missing) <= mostNames:
		say(a.out, "If you have deleted the missing things yourself, take them off the list with: %s\n", forget(missing))
	default:
		say(a.out, "If you have deleted the missing things yourself, take them off the list with:\n")
		for _, connection := range connections {
			say(a.out, "  %s\n", a.command("trash", "forget", "--missing", connection))
		}
		say(a.out, "That also takes off what was missing at another time, such as the things on a disk that was away. See them first with: %s\n", a.command("trash"))
	}
	if stuck := ids[wire.CodeCannotErase]; len(stuck) > 0 {
		say(a.out, "filebridge cannot delete anything for good there yet. To free the space, delete the folders of the trash with another program. Then take the things off the list with: %s\n", forget(stuck))
	}
	return nil
}

// totalsOf adds up entries as the engine does it for the whole trash. A link holds nothing, whatever it leads to.
func totalsOf(chosen []wire.TrashEntry) (totals wire.TrashTotals) {
	places := map[wire.Location]bool{}
	for _, e := range chosen {
		if e.Kind == nil || *e.Kind == wire.Folder {
			places[wire.Location{Connection: e.Connection, Path: e.Place}] = true
		}
	}
	for _, e := range chosen {
		totals.Things++
		if e.Size != nil {
			totals.Bytes += *e.Size
		} else {
			totals.Unsized++
		}
		isInside := false
		for i, c := range e.Place {
			isInside = isInside || c == '/' && places[wire.Location{Connection: e.Connection, Path: e.Place[:i]}]
		}
		if isInside { // the one around it counts it, and what is inside of it
			totals.Holds--
		} else {
			totals.Holds += e.Holds
		}
	}
	return totals
}
