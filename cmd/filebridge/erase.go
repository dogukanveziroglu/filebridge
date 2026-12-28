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
	var filter func(args []string) (wire.TrashFilter, error)
	c := &cobra.Command{
		Use:   "empty [CONNECTION]",
		Short: "Delete everything in the trash for good",
		Long: `Delete everything that is in the trash for good, or only a part of it: that of one connection, what
somebody has deleted (--deleted), the old versions of files that a copy has replaced (--replaced), or
what has been there for some time (--older-than). A deleted folder goes with everything in it, also
with old versions of files.

Nobody can bring that back. The command says how much it is and asks first. With --yes, it only says
it, on standard error.

What another transfer works with stays, and so does everything of which nobody knows whether all of
it has got into the trash. This works on this computer and over SFTP and SMB, and in part over FTP and
WebDAV. What filebridge cannot delete safely stays, with the reason.

Ctrl+C ends the work. What the server is doing then may still be finished, and what is not gone by then
stays in the trash. The exit code is 1 if something could not be deleted, or if another transfer still
works with everything. It is 0 if there was nothing to delete. With --json, the output at the end is that of
"filebridge transfers ID --json", or of "filebridge trash --json" if there was nothing to delete.`,
		Example: `  filebridge trash empty c_abcdefghijkl
  filebridge trash empty --deleted
  filebridge trash empty --replaced --older-than 30d --yes`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			which, err := filter(args)
			if err != nil {
				return err
			}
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
	filter = filterFlags(c)
	c.Flags().StringVar(&age, "older-than", "", "only what has been in the trash for longer than this `time`: a whole number with h, d or w, such as 30d")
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

Ctrl+C ends the work. What the server is doing then may still be finished, and what is not gone by then
stays in the trash. The exit code is 1 if something could not be deleted.`,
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
			which := wire.ForgetTrash{IDs: args}
			if missing {
				connection, err := connectionIn(args)
				if err != nil {
					return err
				}
				which = wire.ForgetTrash{Missing: true, Connection: connection}
			}
			var forgotten wire.ForgottenTrash
			if err := a.show(cmd.Context(), http.MethodPost, "/v1/trash/forget", which, &forgotten); err != nil || a.json {
				return err
			}
			if missing { // nobody has named them, and no list has them any more
				for _, e := range forgotten.Entries {
					say(a.out, "%s, in the trash at %s\n", oldPlace(e), placeNow(e))
				}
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
		if which.Replaced != nil {
			// By these numbers, it would delete what the user has just left out.
			matching := int64(0)
			if *which.Replaced {
				matching = totals.Things
			}
			if totals.Replaced != matching {
				return fmt.Errorf("the engine has counted more than what was %s, so nothing was deleted", whatHappened(*which.Replaced))
			}
		}
		switch {
		case totals.Things == 0 && totals.Left == 0 && a.json:
			_, err := fmt.Fprintf(a.out, "%s\n", answer)
			return err
		case totals.Things == 0 && totals.Left == 0:
			a.done(nothingInTrash(which, age))
			return nil
		case totals.Things == 0:
			// The engine deletes nothing then, but it says what is in the way. If that were no failure, nobody
			// would notice that a transfer has hung for weeks and keeps everything.
			say(a.errOut, "%s\n", whatStays(totals))
		default:
			// Also with --yes: a variable that a script has not set can have made it more.
			a.sayWhatGoes(totals, scopeOf(which, age), nil, 0)
			if !yes {
				if err := a.askToErase(ctx); err != nil {
					return err
				}
			}
		}
		all := wire.EraseTrash{All: &wire.AllTrash{TrashFilter: which, Seen: totals.Seen}}
		t, answer, err := a.begin(ctx, wire.OperationErase, "/v1/trash/erase", all)
		if err == nil {
			a.sayWhatIsCounted(totals.Things, t)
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

// scopeOf completes "This deletes 3 things", for everything that matches.
func scopeOf(which wire.TrashFilter, age string) string {
	scope := cmp.Or(of(which.Connection), " of all connections") + " for good"
	what := "deleted or replaced"
	if which.Replaced != nil {
		what = whatHappened(*which.Replaced)
	}
	switch {
	case age != "":
		scope += ", only what was " + what + " more than " + age + " ago"
	case which.Replaced != nil && !*which.Replaced:
		scope += ", only what was " + what
	}
	return scope
}

func nothingInTrash(which wire.TrashFilter, age string) string {
	nothing := "Nothing" + of(which.Connection)
	switch {
	case which.Replaced != nil && age != "":
		return nothing + " in the trash was " + whatHappened(*which.Replaced) + " more than " + age + " ago."
	case which.Replaced != nil:
		return nothing + " that was " + whatHappened(*which.Replaced) + " is in the trash."
	case age != "":
		return nothing + " in the trash is older than " + age + "."
	}
	return nothing + " is in the trash."
}

// canAsk returns an error if nobody can answer the question of a command that deletes for good.
func (a *app) canAsk(command string, yes bool) error {
	if yes || !a.json && term.IsTerminal(int(a.in.Fd())) {
		return nil
	}
	return usageError{fmt.Errorf("%q asks before it deletes; without a terminal or with --json, add --yes", command)}
}

// sayWhatGoes says what will be deleted. scope completes "This deletes 3 things". The things are named if they
// were chosen one by one, and more is how many others there are.
func (a *app) sayWhatGoes(totals wire.TrashTotals, scope string, things []string, more int) {
	size := "Nobody has counted how much that is."
	switch {
	case totals.Unsized == 0:
		size = "The files have " + formatSize(totals.Bytes) + "."
	case totals.Unsized < totals.Things:
		size = fmt.Sprintf("The files have %s; nobody has counted what is in %s, such as folders.",
			formatSize(totals.Bytes), count(totals.Unsized, "more thing", "more things"))
	}
	if deleted := totals.Things - totals.Replaced; deleted > 0 && totals.Replaced > 0 {
		scope += fmt.Sprintf(": %s and %s", count(deleted, "that was deleted", "that were deleted"), oldVersions(totals.Replaced))
	}
	what := count(totals.Things, "thing", "things")
	if totals.Replaced == totals.Things {
		what = oldVersions(totals.Things)
	}
	say(a.errOut, "This deletes %s%s. %s\n", what, scope, size)
	for _, thing := range things {
		say(a.errOut, "  %s\n", thing)
	}
	if more > 0 {
		say(a.errOut, "  and %d more\n", more)
	}
	if totals.Holds > 0 {
		say(a.errOut, "%s Old versions of files go with their folder as well.\n",
			count(totals.Holds, "more thing of the list is inside of that and goes too.", "more things of the list are inside of that and go too."))
	}
	if totals.Left > 0 {
		say(a.errOut, "%s\n", whatStays(totals))
	}
}

// sayWhatIsCounted explains why a transfer has fewer entries than things were announced.
func (a *app) sayWhatIsCounted(things int64, t wire.Transfer) {
	if t.Files.Total < things {
		say(a.errOut, "The transfer counts %s for that: what is inside of a deleted folder goes with it, and something can have left the trash meanwhile.\n", count(t.Files.Total, "entry", "entries"))
	}
}

func oldVersions(n int64) string { return count(n, "old version of a file", "old versions of files") }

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
	what := wire.EraseTrash{IDs: ids}
	if !yes {
		chosen, err := a.findInTrash(ctx, ids)
		if err != nil {
			return err
		}
		inside, err := a.findOthersInside(ctx, chosen)
		if err != nil {
			return err
		}
		what.Holds, what.Problems = map[string]int64{}, map[string]string{}
		for _, e := range chosen {
			what.Holds[e.ID] = e.Holds
		}
		for _, e := range slices.Concat(chosen, inside) {
			if hasToBeSeen(e) { // the other problems would only make the request too large
				what.Problems[e.ID] = e.Problem.Message
			}
		}
		things, more := namesOf(chosen, inside)
		a.sayWhatGoes(totalsOf(chosen), " for good", things, more)
		if err := a.askToErase(ctx); err != nil {
			return err
		}
	}
	t, answer, err := a.begin(ctx, wire.OperationErase, "/v1/trash/erase", what)
	if err != nil {
		return err
	}
	things := slices.Compact(slices.Sorted(slices.Values(ids)))
	a.sayWhatIsCounted(int64(len(things)), t)
	return a.finish(ctx, wire.OperationErase, t, answer, detach)
}

// hasToBeSeen reports whether an erase has found something else at the place of an entry, which nobody has chosen yet.
func hasToBeSeen(e wire.TrashEntry) bool {
	return e.Problem != nil && e.Problem.Code == wire.CodeChanged
}

// namesOf describes what goes for good. What has something new in it comes first, with the reason, and is never left out,
// also if it is inside of a chosen thing: nobody would look for it among many others. That takes no place from what was chosen,
// or nobody would notice a wrong ID. more is how many are not named.
func namesOf(chosen, inside []wire.TrashEntry) (names []string, more int) {
	name := func(e wire.TrashEntry, where string) {
		// The same place can have been deleted several times.
		names = append(names, oldPlace(e)+", "+where+whatHappened(e.Replaced)+" "+e.DeletedAt.Local().Format(timeFormat)+notes(e))
	}
	for _, e := range chosen {
		if hasToBeSeen(e) {
			name(e, "")
		}
	}
	for _, e := range inside {
		name(e, "inside of another one, ")
	}
	for _, e := range chosen {
		switch {
		case hasToBeSeen(e):
		case len(names) < mostNames+len(inside):
			name(e, "")
		default:
			more++
		}
	}
	return names, more
}

// findOthersInside returns the entries with something new in them that go along with these, because they are inside of them.
func (a *app) findOthersInside(ctx context.Context, chosen []wire.TrashEntry) (found []wire.TrashEntry, err error) {
	if !slices.ContainsFunc(chosen, func(e wire.TrashEntry) bool { return e.Holds > 0 }) {
		return nil, nil
	}
	isInside := insideOf(chosen)
	for e, err := range a.entries(ctx, wire.TrashFilter{}) {
		if err != nil {
			return nil, err
		}
		if hasToBeSeen(e) && isInside(e) && !slices.ContainsFunc(chosen, func(c wire.TrashEntry) bool { return c.ID == e.ID }) {
			found = append(found, e)
		}
	}
	return found, nil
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
// missing, and those that it cannot delete on this server. If the user can change that, another try is the way, see sayWhatNext.
func (a *app) sayHowToForget(ctx context.Context, id string, failed []wire.TransferItem) error {
	why := map[wire.Location]wire.Code{} // by the place in the trash
	for _, item := range failed {
		if e := item.Error; e != nil && !e.Retryable && (e.Code == wire.CodePathNotFound || e.Code == wire.CodeCannotErase) {
			why[item.Source] = e.Code
		}
	}
	if len(why) == 0 {
		return nil
	}
	things, connections := map[wire.Code][]wire.TrashEntry{}, []string(nil) // the connections are those of the missing things
	for e, err := range a.entries(ctx, wire.TrashFilter{}) {
		if err != nil {
			return err
		}
		code, found := why[wire.Location{Connection: e.Connection, Path: e.Place}]
		if !found {
			continue
		}
		things[code] = append(things[code], e)
		if code == wire.CodePathNotFound && !slices.Contains(connections, e.Connection) {
			connections = append(connections, e.Connection)
		}
	}
	forget := func(things []wire.TrashEntry) string {
		if len(things) > mostNames {
			return a.command("trash", "forget", "ID...")
		}
		words := []string{"trash", "forget"}
		for _, e := range things {
			words = append(words, e.ID)
		}
		return a.command(words...)
	}
	switch missing := things[wire.CodePathNotFound]; {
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
	stuck := things[wire.CodeCannotErase]
	if len(stuck) == 0 {
		return nil
	}
	say(a.out, "filebridge cannot delete %s for good there yet", count(int64(len(stuck)), "thing", "things"))
	if len(stuck) > mostNames {
		say(a.out, ". The lines above say where they are, and so does: %s\n", a.command("transfers", id))
	} else {
		say(a.out, ":\n")
		for _, e := range stuck {
			say(a.out, "  %s\n", placeNow(e))
		}
	}
	// The same folders have what the user has not chosen, perhaps because he wants to keep it.
	say(a.out, "To free the space, delete exactly that with another program; what is beside it in the trash can still be put back. Then take it off the list with: %s\n", forget(stuck))
	return nil
}

// insideOf returns a function that reports whether an entry is inside of one of these. A link holds nothing, whatever it
// leads to.
func insideOf(chosen []wire.TrashEntry) func(wire.TrashEntry) bool {
	places := map[wire.Location]bool{}
	for _, e := range chosen {
		if e.Kind == nil || *e.Kind == wire.Folder {
			places[wire.Location{Connection: e.Connection, Path: e.Place}] = true
		}
	}
	return func(e wire.TrashEntry) bool {
		for i, c := range e.Place {
			if c == '/' && places[wire.Location{Connection: e.Connection, Path: e.Place[:i]}] {
				return true
			}
		}
		return false
	}
}

// totalsOf adds up entries as the engine does it for the whole trash.
func totalsOf(chosen []wire.TrashEntry) (totals wire.TrashTotals) {
	isInside := insideOf(chosen)
	for _, e := range chosen {
		totals.Things++
		if e.Replaced {
			totals.Replaced++
		}
		if e.Size != nil {
			totals.Bytes += *e.Size
		} else {
			totals.Unsized++
		}
		if isInside(e) { // the one around it counts it, and what is inside of it
			totals.Holds--
		} else {
			totals.Holds += e.Holds
		}
	}
	return totals
}
