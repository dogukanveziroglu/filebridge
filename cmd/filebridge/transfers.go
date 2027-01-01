package main

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) transfersCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "transfers [ID]",
		Short: "List all transfers, or show one with what was not done",
		Long: `List all transfers, the newest first. With an ID, show one transfer and the files that
were skipped or have failed, with the reasons. Files that "filebridge cp --update" has found
unchanged are only counted. After a move to another connection, an original that has stayed where it
was, or has something new in it, is among those that have failed. The end says how to delete the
originals for good and how to put them back. If more files have got a new name than the warnings have
room for, all of these are named too.

With --json, the answers of the engine follow each other: first the transfer, then pages
with the skipped and the failed files, if there are any.`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return a.listTransfers(cmd.Context())
			}
			_, _, err := a.showTransfer(cmd.Context(), args[0])
			return err
		},
	}
	action := func(name, short, long string) *cobra.Command {
		return &cobra.Command{
			Use:   name + " ID",
			Short: short,
			Long:  long,
			Args:  usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				var t wire.Transfer
				err := a.show(cmd.Context(), http.MethodPost, transferPath(args[0], "/"+name), nil, &t)
				if err != nil || a.json {
					return err
				}
				if t.State != wire.TransferActive {
					a.warn(t.Warnings) // one can say that nobody knows yet where something is
				}
				// What the transfer does now can differ from what was asked, for example
				// if it had already ended.
				say(a.out, "%s: %s\n", t.ID, describeTransfer(t))
				if t.Originals != nil && (t.State == wire.TransferPaused || t.State == wire.TransferCancelled) {
					say(a.out, "%s\n", whereOriginalsAre(t))
				}
				a.sayIfTooLate(t)
				return nil
			},
		}
	}
	c.AddCommand(
		a.transfersRestoreCommand(),
		a.transfersLimitCommand(),
		action("pause", "Pause a transfer", `Pause a transfer. "filebridge transfers resume" goes on with it.

Files that have arrived stay. Those that are being copied, up to four at a time, begin anew
later, however much of them has arrived.`),
		action("resume", "Go on with a paused transfer; one that waits tries again at once", ""),
		action("cancel", "Give a transfer up; what was done stays", `Give a transfer up. What was done stays.

In an object store such as S3, a move is a copy of every file, and then the originals go. If a transfer
is given up while it copies, the copies of the last thing go again, and the originals stay. If all copies
are there already, the originals still go, or everything would stay at both places. A bucket that keeps
versions hides what is deleted, without a copy, so there every deletion that has begun is finished. The
command says so then, and how to put the things back.`),
		action("retry", "Try again what has failed", ""),
		&cobra.Command{
			Use:   "rm ID",
			Short: "Remove a transfer that has ended from the list; what was copied stays",
			Long: `Remove a transfer that has ended from the list. What was copied, moved or deleted stays as it is.

Files from a browser that could not be copied are kept for another try. They are deleted with the transfer.`,
			Args: usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				err := a.show(cmd.Context(), http.MethodDelete, transferPath(args[0], ""), nil, nil)
				if err == nil {
					a.done("Removed from the list.")
				}
				return err
			},
		},
		&cobra.Command{
			Use:   "clear",
			Short: "Remove all transfers from the list that have finished without a problem",
			Long: `Remove all transfers from the list that have finished without a problem. Those that
were cancelled, that have a warning, or in which a file or an original has failed stay until they
are removed with "filebridge transfers rm". Skipped files are no problem. No file is touched, and
what a transfer has put into the trash can still be put back with "filebridge trash".`,
			Args: usage(cobra.NoArgs),
			RunE: func(cmd *cobra.Command, _ []string) error {
				var cleared wire.ClearedTransfers
				err := a.show(cmd.Context(), http.MethodPost, "/v1/transfers/clear", nil, &cleared)
				if err == nil {
					a.done(fmt.Sprintf("Removed from the list: %d", cleared.Removed))
				}
				return err
			},
		})
	return c
}

// sayIfTooLate says of a paused or cancelled transfer that filebridge finishes something all the same.
func (a *app) sayIfTooLate(t wire.Transfer) {
	going, open := goingOn(t)
	switch {
	case going == 0 || t.State != wire.TransferPaused && t.State != wire.TransferCancelled:
		return
	case t.State == wire.TransferPaused && going < open:
		return // the rest can be given up
	case t.State == wire.TransferPaused:
		say(a.out, "%s\n", tooLate)
	case going < open:
		say(a.out, "It was too late to give all of it up: filebridge finishes %s. The others stay where they are.\n", count(going, "entry", "entries"))
	default:
		say(a.out, "It was too late to give it up, so filebridge finishes it.\n")
	}
	a.sayHowToUndo(a.out, t)
}

func transferPath(id, rest string) string { return "/v1/transfers/" + url.PathEscape(id) + rest }

func (a *app) listTransfers(ctx context.Context) error {
	var all []wire.Transfer
	if err := a.show(ctx, http.MethodGet, "/v1/transfers", nil, &all); err != nil || a.json {
		return err
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "ID\tWHAT\tSTATE\tDONE\tSIZE\tCREATED\tFROM\tTO\n")
	for _, t := range all {
		from := ""
		if len(t.Sources) > 0 {
			from = printPlace(t.Sources[0])
		}
		if more := sourcesOf(t) - 1; more > 0 {
			from += fmt.Sprintf(" and %d more", more)
		}
		if isDropped(t) {
			from = aBrowser
		}
		// "finished" alone would look like a success.
		state := strings.Join(append([]string{string(t.State)}, otherNumbers(t)...), ", ")
		what, size := cmp.Or(string(t.Operation), string(wire.OperationCopy)), units.Size(t.Bytes.Total)
		if !copiesFiles(t) {
			size = "-"
		}
		if t.Name != "" {
			what = "rename"
		}
		if t.Volume != nil {
			what = "programs"
		}
		say(w, "%s\t%s\t%s\t%d/%d\t%s\t%s\t%s\t%s\n", t.ID, what, state, t.Files.Done, t.Files.Total,
			size, t.CreatedAt.Local().Format(timeFormat), from, printTarget(t))
	}
	return w.Flush()
}

// aBrowser stands for the sources of a drop. They are in a folder of the engine, under names that nobody has chosen.
const aBrowser = "a browser"

func isDropped(t wire.Transfer) bool { return strings.HasPrefix(t.Origin, wire.DropOrigin) }

// sourcesOf is how many things the user has chosen. A transfer that empties the trash names only some of them.
func sourcesOf(t wire.Transfer) int64 {
	if t.Operation == wire.OperationErase {
		return t.Files.Total
	}
	return int64(len(t.Sources))
}

// showProblems prints what was not done, and gets the transfer for that. With --json it prints both.
func (a *app) showProblems(ctx context.Context, id string) (t wire.Transfer, failed []wire.TransferItem, err error) {
	if err := a.show(ctx, http.MethodGet, transferPath(id, ""), nil, &t); err != nil {
		return t, nil, err
	}
	if t.Files.Skipped > 0 {
		if _, err := a.printItems(ctx, t, wire.ItemSkipped); err != nil {
			return t, nil, err
		}
	}
	if t.Files.Failed > 0 || t.Originals != nil && t.Originals.Failed > 0 {
		if failed, err = a.printItems(ctx, t, wire.ItemFailed); err != nil {
			return t, nil, err
		}
	}
	return t, failed, nil
}

// sayHalves names the files of a copy that go on where they were. Only the few that were on their way have come so far, and they are among the first.
func (a *app) sayHalves(ctx context.Context, t wire.Transfer) error {
	if hasEnded(t) || !copiesFiles(t) || t.Bytes.Done == 0 {
		return nil
	}
	for _, state := range []wire.ItemState{wire.ItemCopying, wire.ItemQueued} {
		var page wire.TransferItems
		if _, err := a.call(ctx, http.MethodGet, transferPath(t.ID, "/items?"+url.Values{"state": {string(state)}}.Encode()), nil, &page); err != nil {
			return err
		}
		for _, item := range page.Items {
			if item.ResumedAt == nil {
				continue
			}
			goes := "goes on"
			if state == wire.ItemCopying {
				goes = "went on"
			}
			say(a.out, "%s %s at %s\n", printSource(t, item.Source), goes, units.Size(*item.ResumedAt))
		}
	}
	return nil
}

// showTransfer prints a transfer and what was not done. It also returns what has failed.
func (a *app) showTransfer(ctx context.Context, id string) (t wire.Transfer, failed []wire.TransferItem, err error) {
	t, failed, err = a.showProblems(ctx, id)
	if err != nil || a.json {
		return t, failed, err
	}
	a.warn(warningsOf(t))
	a.sayNotes(t)
	if err := a.sayNewNames(ctx, t); err != nil {
		return t, failed, err
	}
	if err := a.sayHalves(ctx, t); err != nil {
		return t, failed, err
	}
	if isDropped(t) {
		say(a.out, "From:    %s\n", aBrowser)
	} else {
		for _, source := range t.Sources {
			say(a.out, "From:    %s\n", printPlace(source))
		}
	}
	if more := sourcesOf(t) - int64(len(t.Sources)); more > 0 {
		say(a.out, "         and %d more\n", more)
	}
	if t.Volume != nil {
		say(a.out, "In:      %s\n", printTarget(t))
	} else {
		say(a.out, "To:      %s\n", printTarget(t))
	}
	say(a.out, "Created: %s\n", t.CreatedAt.Local().Format(timeFormat))
	if t.FinishedAt != nil {
		say(a.out, "Ended:   %s\n", t.FinishedAt.Local().Format(timeFormat))
	}
	say(a.out, "%s: %s\n", t.ID, describeTransfer(t))
	if t.Reason != nil {
		a.about = onlyServer(t)
		a.explain(ctx, &wire.Error{Code: t.Reason.Code, Message: t.Reason.Message, Details: t.Reason.Details})
		if t.Volume != nil {
			say(a.out, "It waits: %s. What was not sent, and what you can do: %s\n", t.Reason.Message, a.command("unsent"))
		}
	}
	a.sayIfTooLate(t)
	return t, failed, a.sayWhatNext(ctx, t, failed)
}

// onlyServer returns the id of the only connection of a transfer besides this computer, or "" if there are two.
func onlyServer(t wire.Transfer) (id string) {
	if sourcesOf(t) > int64(len(t.Sources)) {
		return "" // nobody knows the others here
	}
	places := t.Sources
	if t.Target != nil {
		places = append(slices.Clone(places), *t.Target)
	}
	for _, at := range places {
		if at.Connection == wire.LocalID || at.Connection == id {
			continue
		}
		if id != "" {
			return ""
		}
		id = at.Connection
	}
	return id
}

// sayWhatNext names the commands for what has failed and for what is in the trash.
func (a *app) sayWhatNext(ctx context.Context, t wire.Transfer, failed []wire.TransferItem) error {
	isOriginal := func(item wire.TransferItem) bool { return t.Originals != nil && item.Target == nil }
	// The server has damaged a copy, and another try would leave that there as a file that exists already, see Service.Retry.
	isDamaged := func(item wire.TransferItem) bool {
		return item.Error != nil && item.Error.Code == wire.CodeChanged && copiesFiles(t) && !isOriginal(item) && (t.OnConflict == wire.Skip || t.OnConflict == wire.Update)
	}
	canHelp := func(item wire.TransferItem) bool {
		if item.Error == nil || item.Error.Retryable { // such as a link in a folder, which somebody can take out
			return true
		}
		switch item.Error.Code {
		case wire.CodeCannotErase, wire.CodeCannotMove: // some things a server will never do
			return false
		case wire.CodeChanged: // and some somebody has to look at first
			// The copy of an original that was changed does not get better by another try.
			return t.Operation != wire.OperationErase && !isOriginal(item) && !isDamaged(item)
		case wire.CodeNotCopied: // an original that waits for its files
			return !slices.ContainsFunc(failed, isDamaged)
		}
		return true
	}
	// Nothing goes on after a cancellation, and what programs have wanted in a volume, they have to ask for again.
	canRetry := t.State != wire.TransferCancelled && t.Volume == nil && slices.ContainsFunc(failed, canHelp)
	areNamed := false // whether the line before is about the originals
	var found originals
	if t.Originals != nil && t.InTrash > 0 && hasEnded(t) {
		var err error
		if found, err = a.findOriginals(ctx, t); err != nil {
			return err
		}
		// After a cancellation, one can still be on its way into the folder that somebody would delete by this advice.
		areNamed = t.State == wire.TransferFinished && a.sayWhereOriginalsAre(ctx, t, found)
	}
	isMissing := func(item wire.TransferItem) bool { return isAboutTarget(item, wire.CodePathNotFound) }
	if (t.Operation == wire.OperationMove && t.Name == "" || isCopy(t)) && t.Target != nil && slices.ContainsFunc(failed, isMissing) {
		// In an object store, a folder goes with the last thing in it, so it can be the one that something has just left.
		makeIt := []string{"mkdir", quote(printPlace(*t.Target))}
		if !a.connectionOf(ctx, t.Target.Connection).Counts {
			// What is moved below a disk that is not mounted is hidden as soon as somebody mounts it.
			say(a.out, "If the folder is on a disk that is not mounted, mount that first.\n")
			makeIt = slices.Insert(makeIt, 1, "-p") // those above it can be missing too
		}
		say(a.out, "To make the folder, use: %s\n", a.command(makeIt...))
	}
	if canRetry {
		say(a.out, "Try the failed %s again with: %s\n", things(t), a.command("transfers", "retry", t.ID))
	}
	if isCopy(t) {
		// The new files would stay if the old versions were put back, so there is no command for all of them.
		// What has become of them since, only the trash knows.
		if t.Files.Replaced > 0 && t.Target != nil {
			// There can be more than one of a file, if another program has saved it meanwhile.
			say(a.out, "The old versions of %s went to the trash. See what is there with: %s\n",
				count(t.Files.Replaced, "file", "files"), a.command("trash", t.Target.Connection, "--replaced"))
		}
		return nil
	}
	if t.InTrash == 0 {
		return nil
	}
	// The engine puts nothing back before it is done with what nobody can give up any more.
	if going, _ := goingOn(t); going > 0 && (hasEnded(t) || isBeingFinished(t)) {
		if t.State != wire.TransferPaused && t.State != wire.TransferCancelled { // or sayIfTooLate has said it
			a.sayHowToUndo(a.out, t)
		}
		return nil
	}
	what, again := "it", "it"
	if t.Originals != nil {
		what, again = "the originals", "them"
		if areNamed && !canRetry {
			what = again
		}
	}
	if t.Volume != nil {
		what = "what programs have deleted there"
	}
	back := a.command("transfers", "restore", t.ID)
	if !hasEnded(t) && t.Volume == nil { // nobody can cancel what programs do, and a file of theirs can wait for days
		say(a.out, "To put %s back, first end the transfer with: %s\n", what, a.command("transfers", "cancel", t.ID))
		say(a.out, "Then put %s back with: %s\n", again, back)
		return nil
	}
	if n := len(found.unproven); n > 0 && n < len(found.entries) {
		// The reasons say to put one of them back. The others went as they were copied, and can stay where they are.
		say(a.out, "To put back only what somebody has to look at, use: %s\n", a.commandFor(found.unproven, "trash", "restore"))
		if n > mostNames {
			say(a.out, "The IDs are in: %s\n", a.command("trash", "--transfer", t.ID))
		}
		what = "all originals"
	}
	say(a.out, "Put %s back with: %s\n", what, back)
	return nil
}

func things(t wire.Transfer) string {
	if copiesFiles(t) {
		return "files"
	}
	return "entries"
}

// printItems prints all files of a transfer that are in one state, with the reasons.
func (a *app) printItems(ctx context.Context, t wire.Transfer, state wire.ItemState) (all []wire.TransferItem, err error) {
	query := url.Values{"state": {string(state)}}
	for {
		var page wire.TransferItems
		if err := a.show(ctx, http.MethodGet, transferPath(t.ID, "/items?"+query.Encode()), nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if !a.json {
			for _, item := range page.Items {
				reason := "no reason is known"
				if item.Error != nil {
					reason = item.Error.Message
				}
				say(a.out, "%s: %s: %s\n", string(state), printSource(t, item.Source), reason)
			}
		}
		if page.Next == nil {
			return all, nil
		}
		query.Set("cursor", *page.Next)
	}
}

// moreWarnings is how the warning begins that says how many others there are. A warning has no code.
const moreWarnings = "Warnings that are not shown here: "

// moreNames is the same for the notes.
const moreNames = "New names that are not shown here: "

// sayNotes prints what the user has chosen himself, and what is no warning because of that.
func (a *app) sayNotes(t wire.Transfer) {
	for _, note := range t.Notes {
		say(a.errOut, "Note: %s\n", note)
	}
}

// sayNewNames names everything that has got another name, if the warnings had no room for all of it.
func (a *app) sayNewNames(ctx context.Context, t wire.Transfer) error {
	hasMore := func(text string) bool {
		return strings.HasPrefix(text, moreWarnings) || strings.HasPrefix(text, moreNames)
	}
	if !slices.ContainsFunc(slices.Concat(t.Warnings, t.Notes), hasMore) {
		return nil
	}
	query, n := url.Values{"chosen": {"true"}}, 0
	for {
		var page wire.TransferItems
		if _, err := a.call(ctx, http.MethodGet, transferPath(t.ID, "/items?"+query.Encode()), nil, &page); err != nil {
			return err
		}
		for _, item := range page.Items {
			was := item.Source
			if t.Operation == wire.OperationRestore && n < len(t.Sources) {
				was = t.Sources[n] // the source is the place in the trash, where it can have another name
			}
			n++
			// A folder that was read only in part has failed, and all from an FTP server are read like that. It is there all the same.
			isThere := item.State == wire.ItemDone || isCopy(t) && item.State == wire.ItemFailed && item.Kind != nil && *item.Kind == wire.Folder
			if !isThere || item.Target == nil || nameOf(was) == nameOf(*item.Target) || nameOf(was) == "" { // a whole connection has none
				continue
			}
			say(a.out, "new name: %s: it is at %s\n", printSource(t, was), printPlace(*item.Target))
		}
		if page.Next == nil {
			return nil
		}
		query.Set("cursor", *page.Next)
	}
}

func nameOf(at wire.Location) string { return at.Path[strings.LastIndex(at.Path, "/")+1:] }

// printSource is where something was before. Of what a page has handed over, only the path in there says anything to people.
func printSource(t wire.Transfer, at wire.Location) string {
	if id, isDrop := strings.CutPrefix(t.Origin, wire.DropOrigin); isDrop {
		if _, path, isIn := strings.Cut(at.Path, "/"+id+"/"); isIn {
			return toDisk(path)
		}
	}
	return printPlace(at)
}

// printTarget is where a transfer puts things.
func printTarget(t wire.Transfer) string {
	switch {
	case t.Volume != nil && t.Volume.ID == wire.EditsID:
		return "files that are open in programs"
	case t.Volume != nil && t.Volume.Name == "": // somebody has put a file back after the folder was removed
		return "a folder that is not in the list any more"
	case t.Volume != nil:
		return fmt.Sprintf("the folder “%s”", t.Volume.Name)
	case t.Target != nil && t.Name != "":
		return printPlace(wire.Location{Connection: t.Target.Connection, Path: strings.TrimPrefix(t.Target.Path+"/"+t.Name, "/")})
	case t.Target != nil:
		return printPlace(*t.Target)
	case t.Operation == wire.OperationDelete:
		return "the trash"
	case t.Operation == wire.OperationErase:
		return "-"
	}
	return "where they were"
}

// newName is the name that a transfer gives to its only source.
func newName(t wire.Transfer) string {
	if t.Target != nil && t.Target.Connection == wire.LocalID {
		return toDisk(t.Name)
	}
	return t.Name
}
