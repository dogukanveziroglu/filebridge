package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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
	var filter func(ctx context.Context, args []string) (wire.TrashFilter, error)
	c := &cobra.Command{
		Use:   "empty [CONNECTION]",
		Short: "Delete everything in the trash for good",
		Long: `Delete everything that is in the trash for good, or only a part of it: that of one connection, what
somebody has deleted or moved to another connection (--deleted), the old versions of files that a copy
has replaced (--replaced), what one transfer has put there (--transfer), or what has been there for some
time (--older-than). A folder goes with everything in it, also with old versions of files.

Nobody can bring that back. The command says how much it is and asks first. With --yes, it only says
it, on standard error.

What another transfer works with stays, and so does everything of which nobody knows whether all of
it has got into the trash. The original of a move stays if something in it may have been written after it
was copied. "filebridge trash" says that, and "filebridge trash delete" deletes it all the same.

This works on this computer, over SFTP and SMB and in S3, and in part over FTP and WebDAV. If a bucket
keeps versions, the earlier ones of a deleted file go with it. What filebridge cannot delete safely
stays, with the reason. It has looked at the originals of moves once more by then, and says what to
delete on the server itself, and how to take that off the list afterwards.

Ctrl+C ends the work. What the server is doing then may still be finished, and what is not gone by then
stays in the trash. The exit code is 1 if something could not be deleted.
It is 4 if nothing has failed, but something stays, because another transfer works with it or because
somebody has to look at it, whether or not others were deleted. Otherwise it is 0, also if there was
nothing to delete. With --json, the output at the end is that of "filebridge transfers ID --json", or of
"filebridge trash --json" if there was nothing to delete.`,
		Example: `  filebridge trash empty c_abcdefghijkl
  filebridge trash empty --deleted
  filebridge trash empty NAS --replaced --older-than 30d --yes`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			which, err := filter(cmd.Context(), args)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("older-than") {
				length, words, err := parseAge("older-than", age)
				if err != nil {
					return err
				}
				which.Before, age = new(time.Now().Add(-length).UTC()), words
			}
			return a.emptyTrash(cmd.Context(), which, age, yes, detach)
		},
	}
	filter = a.filterFlags(c)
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

If something in the original of a move may have been written after it was copied, the first try deletes
nothing of it and says so. Look at it, and run the command again if you do not need that. If a program
goes on writing into it, the second try says that, and the third one deletes it all the same. The
question names such things first.

What filebridge cannot delete safely stays, with the reason. It has looked at the originals of moves once
more by then, and says what to delete on the server itself, and how to take that off the list afterwards.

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
	yesFlag(c, yes)
	detachFlag(c, detach)
}

func (a *app) trashForgetCommand() *cobra.Command {
	var missing bool
	c := &cobra.Command{
		Use:   "forget ID... | --missing [CONNECTION]",
		Short: "Take things off the list of the trash that filebridge cannot find or delete",
		Long: `Take things off the list of the trash. No file is touched: what is still there stays, and filebridge
can neither put it back nor delete it any more. So the command says what it was, and where it is.

If it is inside of something else that is in the trash, it goes for good with that. So the command names
that too, and "filebridge trash empty" leaves it if there can be something new in what was taken off.

This is only for things that filebridge has tried to put back or to delete for good and could not, and
for the originals of a move that somebody has to look at. What is new in one of these can be nowhere
else. "filebridge trash" shows the reason. With --missing, it takes everything off the list that was not
at its place, for example because you have deleted it with another program. If only its disk is away,
connect that instead.`,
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
				connection, err := a.connectionIn(cmd.Context(), args)
				if err != nil {
					return err
				}
				which = wire.ForgetTrash{Missing: true, Connection: connection}
			}
			var forgotten wire.ForgottenTrash
			if err := a.show(cmd.Context(), http.MethodPost, "/v1/trash/forget", which, &forgotten); err != nil || a.json {
				return err
			}
			for _, e := range forgotten.Entries { // no list has them any more
				where := "in the trash at " + placeNow(e)
				if e.Way == wire.WayVersions {
					where = placeNow(e)
				}
				say(a.out, "%s, %s\n", oldPlace(e), where)
			}
			a.done(fmt.Sprintf("Taken off the list: %d", forgotten.Removed))
			return a.sayWhatHolds(cmd.Context(), forgotten.Entries)
		},
	}
	c.Flags().BoolVar(&missing, "missing", false, "everything that was not at its place in the trash")
	return c
}

// sayWhatHolds names what is still in the list and has one of these inside of it. Whoever deletes that for good deletes this
// too, and no list says so any more.
func (a *app) sayWhatHolds(ctx context.Context, forgotten []wire.TrashEntry) error {
	around := placesAround(slices.DeleteFunc(slices.Clone(forgotten), func(e wire.TrashEntry) bool {
		return e.Problem != nil && e.Problem.Code == wire.CodePathNotFound // nobody has found it there
	}))
	var holders []wire.TrashEntry
	if len(around) > 0 {
		for e, err := range a.entries(ctx, wire.TrashFilter{}) {
			if err != nil {
				return err
			}
			if canBeFolder(e) && around[placeOf(e)] {
				holders = append(holders, e)
			}
		}
	}
	if len(holders) > 0 {
		say(a.out, "Something of that is inside of this, which is still in the list. If you delete this for good, it goes too:\n")
		a.sayThings(holders, a.command("trash"), notes)
		if !slices.ContainsFunc(holders, func(e wire.TrashEntry) bool { return !e.Unproven }) {
			say(a.out, "\"filebridge trash empty\" leaves it. Only \"filebridge trash delete\" with its ID deletes it.\n")
		}
	}
	return nil
}

// parseAge reads the length of time in a flag, such as 30d. A month has no fixed length, and nobody knows what a
// number alone means.
func parseAge(flag, text string) (length time.Duration, words string, err error) {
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
		return 0, "", usageError{fmt.Errorf("--%s needs a whole number with h, d or w, such as 12h or 7d, and not %q", flag, text)}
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
	if err := a.canAsk("trash empty", "deletes", yes); err != nil {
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
				return fmt.Errorf("the engine has counted more than what was %s, so nothing was deleted", whatMatches(which.Replaced))
			}
		}
		// The numbers do not say that for a transfer. An entry has no ID if that transfer is off the list.
		if which.Transfer != nil && slices.ContainsFunc(first.Entries, func(e wire.TrashEntry) bool { return e.Transfer != "" && e.Transfer != *which.Transfer }) {
			return fmt.Errorf("the engine has counted more than what %s has put there, so nothing was deleted", *which.Transfer)
		}
		switch {
		case totals.Things == 0 && totals.Left == 0 && a.json:
			_, err := fmt.Fprintf(a.out, "%s\n", answer)
			return err
		case totals.Things == 0 && totals.Left == 0:
			a.done(nothingInTrash(which, age))
			return nil
		case totals.Things == 0:
			// The engine deletes nothing then, but it says what is in the way. If that had the exit code 0, nobody
			// would notice that a transfer has hung for weeks and keeps everything.
			say(a.errOut, "%s\n", whatStays(totals))
		default:
			if err := a.warnOfMoves(ctx, func(t wire.Transfer) bool { return canMatch(which, t) }); err != nil {
				return err
			}
			things := first.Entries
			if first.Next != nil { // what has to be said can be about the oldest one
				if things, err = a.allEntries(ctx, which); err != nil {
					return err
				}
			}
			// Also with --yes: a variable that a script has not set can have made it more.
			a.sayWhatGoes(totals, scopeOf(which, age), nil, 0)
			if totals.Left > 0 {
				if things, err = a.withoutWhatStays(ctx, things); err != nil {
					return err
				}
			}
			a.sayWhatCanStay(things)
			a.sayWhereNothingGoes(ctx, things)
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
			if err := a.finish(ctx, wire.OperationErase, t, answer, detach); err != nil || detach || totals.Left == 0 {
				return err
			}
			return endedError{"nothing has failed, but " + count(totals.Left, "thing stays", "things stay") + " in the trash", exitSkipped}
		}
		if code := wire.CodeOf(err); totals.Things == 0 && (code == wire.CodeInUse || code == wire.CodeBadRequest) {
			return staysError{err}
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

// warnOfMoves shows the warnings of the moves to another connection whose originals are about to be deleted for good. One
// can say that there is something in an original that has no copy.
func (a *app) warnOfMoves(ctx context.Context, isAbout func(wire.Transfer) bool) error {
	var all []wire.Transfer
	if _, err := a.call(ctx, http.MethodGet, "/v1/transfers", nil, &all); err != nil {
		return err
	}
	for _, t := range all {
		if t.Originals != nil && isAbout(t) {
			for _, warning := range t.Warnings {
				say(a.errOut, "Warning of the move %s: %s\n", t.ID, warning)
			}
		}
	}
	return nil
}

// canMatch reports whether a filter can let through originals of a move.
func canMatch(which wire.TrashFilter, t wire.Transfer) bool {
	switch {
	case which.Transfer != nil:
		return *which.Transfer == t.ID
	case t.InTrash == 0, which.Replaced != nil && *which.Replaced, which.Before != nil && !t.CreatedAt.Before(*which.Before):
		return false
	}
	return which.Connection == nil || slices.ContainsFunc(t.Sources, func(at wire.Location) bool { return at.Connection == *which.Connection })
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
	when := ""
	switch {
	case age != "":
		when = "was " + whatMatches(which.Replaced) + " more than " + age + " ago"
	case which.Replaced != nil && !*which.Replaced:
		when = "was " + whatMatches(which.Replaced)
	}
	switch {
	case which.Transfer != nil && when != "":
		scope += ", only what " + *which.Transfer + " has put there and " + when
	case which.Transfer != nil:
		scope += ", only what " + *which.Transfer + " has put there"
	case when != "":
		scope += ", only what " + when
	}
	return scope
}

func nothingInTrash(which wire.TrashFilter, age string) string {
	nothing := "Nothing" + of(which.Connection)
	if which.Transfer != nil {
		nothing += " that " + *which.Transfer + " has put there"
	}
	switch {
	case which.Replaced != nil && age != "":
		return nothing + " in the trash was " + whatMatches(which.Replaced) + " more than " + age + " ago."
	case which.Replaced != nil && which.Transfer != nil:
		return nothing + " and that was " + whatMatches(which.Replaced) + " is in the trash."
	case which.Replaced != nil:
		return nothing + " that was " + whatMatches(which.Replaced) + " is in the trash."
	case age != "":
		return nothing + " in the trash is older than " + age + "."
	}
	return nothing + " is in the trash."
}

// canAsk returns an error if nobody can answer the question of a command before what it does.
func (a *app) canAsk(command, does string, yes bool) error {
	if yes || !a.json && term.IsTerminal(int(a.in.Fd())) {
		return nil
	}
	return usageError{fmt.Errorf("%q asks before it %s; without a terminal or with --json, add --yes", command, does)}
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
	if n := totals.Earlier.Count; n > 0 {
		size += fmt.Sprintf(" With them go %s, %s.", countLarge(n, "earlier version", "earlier versions"), formatSize(totals.Earlier.Bytes))
	}
	if deleted := totals.Things - totals.Replaced; deleted > 0 && totals.Replaced > 0 {
		scope += fmt.Sprintf(": %s and %s", count(deleted, "that was deleted or moved", "that were deleted or moved"), oldVersions(totals.Replaced))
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

// sayWhatCanStay is about things that an object store has copied to the trash. Only the copy goes for good then.
func (a *app) sayWhatCanStay(things []wire.TrashEntry) {
	if slices.ContainsFunc(things, func(e wire.TrashEntry) bool { return e.Way == wire.WayCopy }) {
		say(a.errOut, "If the bucket keeps versions, or has kept some before, older ones can stay in it under the old names.\n")
	}
}

// sayWhereNothingGoes says on which connections filebridge will delete none of these things, or only some, as far as that is
// known before. It tries that all the same: in the original of a move, it can find something that is nowhere else.
func (a *app) sayWhereNothingGoes(ctx context.Context, things []wire.TrashEntry) {
	types, hasOriginals, where := map[string]string{}, map[string]bool{}, []string(nil)
	for _, e := range things {
		typ, isKnown := types[e.Connection]
		if !isKnown {
			typ = a.typeOf(ctx, e.Connection)
			types[e.Connection] = typ
		}
		if canErase(typ, canBeFolder(e)) != never {
			continue
		}
		if !slices.Contains(where, e.Connection) {
			where = append(where, e.Connection)
		}
		hasOriginals[e.Connection] = hasOriginals[e.Connection] || e.MovedTo != nil
	}
	for _, connection := range where {
		what, how := "anything", "It only says what to delete on the server itself."
		if canErase(types[connection], false) != never {
			what = "folders"
		}
		if hasOriginals[connection] { // nothing else has a copy to compare it with
			how = looksOnly
		}
		say(a.errOut, "On %s, filebridge cannot delete %s for good. %s\n", connection, what, how)
	}
}

// withoutWhatStays leaves out what an erase of everything does not touch, because another transfer works with it, or because
// somebody has to look at it or at something inside of it.
func (a *app) withoutWhatStays(ctx context.Context, things []wire.TrashEntry) ([]wire.TrashEntry, error) {
	stays := func(e wire.TrashEntry) bool { return e.Unproven || e.Unclear || e.Restoring || e.Erasing }
	inside, _, err := a.findOthersInside(ctx, things) // these can belong to another transfer
	if err != nil {
		return nil, err
	}
	around := placesAround(slices.DeleteFunc(slices.Concat(things, inside), func(e wire.TrashEntry) bool { return !stays(e) }))
	return slices.DeleteFunc(slices.Clone(things), func(e wire.TrashEntry) bool { return stays(e) || canBeFolder(e) && around[placeOf(e)] }), nil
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
	return count(totals.Left, "thing stays in the trash: another transfer works with it, nobody knows whether all of it is there, or something in it may have been written after it was copied to another connection.",
		"things stay in the trash: another transfer works with them, nobody knows whether all of them is there, or something in them may have been written after they were copied to another connection.")
}

// mostNames is how many things a text names. The question before something is deleted for good names more if more of them
// have something new in them.
const mostNames = 10

// deleteFromTrash deletes these entries for good.
func (a *app) deleteFromTrash(ctx context.Context, ids []string, yes, detach bool) error {
	if err := a.canAsk("trash delete", "deletes", yes); err != nil {
		return err
	}
	what := wire.EraseTrash{IDs: ids}
	if !yes {
		if err := a.askAbout(ctx, &what); err != nil {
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

// askAbout asks whether the chosen entries shall go for good, and notes what the user has seen of each and of what goes along: how
// many others are inside of it, and what was found to be new there. A question can be open for hours, and the engine takes the choice
// of an entry as the answer of somebody who has looked at it. So the list is read once more after the answer, and if it says something
// else by then, that is a new question.
func (a *app) askAbout(ctx context.Context, what *wire.EraseTrash) error {
	for seen := []string(nil); ; {
		chosen, err := a.findInTrash(ctx, what.IDs)
		if err != nil {
			return err
		}
		inside, from, err := a.findOthersInside(ctx, chosen)
		if err != nil {
			return err
		}
		marks := map[string]string{} // what is new in them
		for _, e := range slices.Concat(chosen, inside) {
			if e.Mark != "" {
				marks[e.ID] = e.Mark
			}
		}
		things, more := namesOf(chosen, inside)
		if slices.Equal(things, seen) && maps.Equal(marks, what.Marks) { // the same words can be about another version
			return nil
		}
		if seen != nil {
			say(a.errOut, "The list of the trash says something else by now, so nothing was deleted yet.\n")
		}
		what.Holds, what.Marks, seen = map[string]int64{}, marks, things
		for _, e := range chosen {
			what.Holds[e.ID] = e.Holds
		}
		if err := a.warnOfMoves(ctx, func(t wire.Transfer) bool { return from[t.ID] }); err != nil {
			return err
		}
		a.sayWhatGoes(totalsOf(chosen), " for good", things, more)
		a.sayWhatCanStay(chosen)
		a.sayWhereNothingGoes(ctx, chosen)
		if err := a.askToErase(ctx); err != nil {
			return err
		}
	}
}

// namesOf describes what goes for good. What has something new in it comes first, with the reason, and is never left out:
// it can be the only version, and nobody would look for it among many others. The same is true for what is inside of the
// chosen things, but that takes no place from what was chosen, or nobody would notice a wrong ID. more is how many of these
// are not named.
func namesOf(chosen, inside []wire.TrashEntry) (names []string, more int) {
	name := func(e wire.TrashEntry, where string) {
		// The same place can have been deleted several times.
		names = append(names, oldPlace(e)+", "+where+whatHappened(e)+" "+e.DeletedAt.Local().Format(timeFormat)+notes(e))
	}
	for _, e := range chosen {
		if hasToBeRead(e) {
			name(e, "")
		}
	}
	for _, e := range inside {
		name(e, "inside of another one, ")
	}
	for _, e := range chosen {
		switch {
		case hasToBeRead(e):
		case len(names) < mostNames+len(inside):
			name(e, "")
		default:
			more++
		}
	}
	return names, more
}

// findOthersInside returns the entries with something new in them that go along with these, because they are inside of them. from
// has the transfers that have put the chosen ones into the trash, or anything inside of them.
func (a *app) findOthersInside(ctx context.Context, chosen []wire.TrashEntry) (found []wire.TrashEntry, from map[string]bool, err error) {
	from = map[string]bool{}
	isChosen := map[string]bool{} // by ID
	for _, e := range chosen {
		from[e.Transfer], isChosen[e.ID] = true, true
	}
	if !slices.ContainsFunc(chosen, func(e wire.TrashEntry) bool { return e.Holds > 0 }) {
		return nil, from, nil
	}
	isInside := insideOf(chosen)
	for e, err := range a.entries(ctx, wire.TrashFilter{}) {
		if err != nil {
			return nil, nil, err
		}
		if !isInside(e) || isChosen[e.ID] {
			continue
		}
		if from[e.Transfer] = true; hasToBeRead(e) {
			found = append(found, e)
		}
	}
	return found, from, nil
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
		// What a bucket keeps is at no place of its own. Several things can have been deleted there under one name, and a new
		// one can have it, so nobody is told to delete that by hand. The reason says when the bucket lets it go.
		if e.Way == wire.WayVersions && (code == wire.CodeCannotErase || e.Problem == nil || e.Problem.Code != code) {
			continue
		}
		things[code] = append(things[code], e)
		if code == wire.CodePathNotFound && !slices.Contains(connections, e.Connection) {
			connections = append(connections, e.Connection)
		}
	}
	switch missing := things[wire.CodePathNotFound]; {
	case len(missing) == 0:
	case len(missing) <= mostNames:
		say(a.out, "If you have deleted the missing things yourself, take them off the list with: %s\n", a.commandFor(missing, "trash", "forget"))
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
	say(a.out, "To free the space, delete exactly that on the server itself or with another program; what is beside it in the trash can still be put back.\n")
	if holds := totalsOf(stuck).Holds; holds > 0 {
		say(a.out, "%s\n", count(holds, "more thing of the list is inside of that and goes too.", "more things of the list are inside of that and go too."))
	}
	inside, _, err := a.findOthersInside(ctx, stuck)
	if err != nil {
		return err
	}
	// The things themselves too: an erase in another window can have found something new in one since this one has looked at it.
	news := slices.Concat(slices.DeleteFunc(slices.Clone(stuck), func(e wire.TrashEntry) bool { return !hasToBeRead(e) }), inside)
	if len(news) > 0 {
		say(a.out, "Something of that can be nowhere else. Look at it before:\n")
		a.sayThings(news, a.command("trash"), notes)
	}
	say(a.out, "Then take it off the list with: %s\n", a.commandFor(stuck, "trash", "forget"))
	if len(stuck) > mostNames {
		say(a.out, "The IDs are in: %s\n", a.command("trash"))
	}
	return nil
}

// commandFor is command for some things in the trash. If they are too many, the user has to put the IDs in.
func (a *app) commandFor(things []wire.TrashEntry, words ...string) string {
	if len(things) > mostNames {
		return a.command(append(words, "ID...")...)
	}
	for _, e := range things {
		words = append(words, e.ID)
	}
	return a.command(words...)
}

func placeOf(e wire.TrashEntry) wire.Location {
	return wire.Location{Connection: e.Connection, Path: e.Place}
}

// placesAround returns all places that one of these is inside of.
func placesAround(things []wire.TrashEntry) map[wire.Location]bool {
	around := map[wire.Location]bool{}
	for _, e := range things {
		for i, c := range e.Place {
			if c == '/' {
				around[wire.Location{Connection: e.Connection, Path: e.Place[:i]}] = true
			}
		}
	}
	return around
}

// insideOf returns a function that reports whether an entry is inside of one of these. A link holds nothing, whatever it
// leads to, and so does what a bucket keeps as versions.
func insideOf(chosen []wire.TrashEntry) func(wire.TrashEntry) bool {
	places := map[wire.Location]bool{}
	for _, e := range chosen {
		if canBeFolder(e) && e.Way != wire.WayVersions {
			places[placeOf(e)] = true
		}
	}
	return func(e wire.TrashEntry) bool { return isInOneOf(places, placeOf(e)) }
}

// isInOneOf reports whether a place is inside of one of these.
func isInOneOf(places map[wire.Location]bool, at wire.Location) bool {
	for i, c := range at.Path {
		if c == '/' && places[wire.Location{Connection: at.Connection, Path: at.Path[:i]}] {
			return true
		}
	}
	return false
}

// canBeFolder is also true if nobody knows what it is.
func canBeFolder(e wire.TrashEntry) bool { return e.Kind == nil || *e.Kind == wire.Folder }

// totalsOf adds up entries as the engine does it for the whole trash.
func totalsOf(chosen []wire.TrashEntry) (totals wire.TrashTotals) {
	isInside := insideOf(chosen)
	for _, e := range chosen {
		totals.Things++
		totals.Earlier.Count += e.Earlier.Count
		totals.Earlier.Bytes += e.Earlier.Bytes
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
