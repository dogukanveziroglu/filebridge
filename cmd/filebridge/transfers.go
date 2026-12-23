package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) transfersCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "transfers [ID]",
		Short: "List all transfers, or show one with the files that were not copied",
		Long: `List all transfers, the newest first. With an ID, show one transfer and the files that
were skipped or have failed, with the reasons.

With --json, the answers of the engine follow each other: first the transfer, then pages
with the skipped and the failed files, if there are any.`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return a.listTransfers(cmd.Context())
			}
			_, err := a.showTransfer(cmd.Context(), args[0])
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
				// What the transfer does now can differ from what was asked, for example
				// if it had already ended.
				say(a.out, "%s: %s\n", t.ID, describeTransfer(t))
				return nil
			},
		}
	}
	c.AddCommand(
		action("pause", "Pause a transfer", `Pause a transfer. "filebridge transfers resume" goes on with it.

Files that have arrived stay. Those that are being copied, up to four at a time, begin anew
later, however much of them has arrived.`),
		action("resume", "Go on with a paused transfer; one that waits tries again at once", ""),
		action("cancel", "Give a transfer up; files that were copied stay", ""),
		action("retry", "Try the failed files again", ""),
		&cobra.Command{
			Use:   "rm ID",
			Short: "Remove a transfer that has ended from the list; files are not touched",
			Args:  usage(cobra.ExactArgs(1)),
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
were cancelled, that have a warning or in which files have failed stay until they are removed
with "filebridge transfers rm". Skipped files are no problem. No file is touched.`,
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

func transferPath(id, rest string) string { return "/v1/transfers/" + url.PathEscape(id) + rest }

func (a *app) listTransfers(ctx context.Context) error {
	var all []wire.Transfer
	if err := a.show(ctx, http.MethodGet, "/v1/transfers", nil, &all); err != nil || a.json {
		return err
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "ID\tSTATE\tCOPIED\tSIZE\tCREATED\tFROM\tTO\n")
	for _, t := range all {
		from := ""
		if len(t.Sources) > 0 {
			from = printPlace(t.Sources[0])
		}
		if more := len(t.Sources) - 1; more > 0 {
			from += fmt.Sprintf(" and %d more", more)
		}
		// "finished" alone would look like a success.
		state := strings.Join(append([]string{string(t.State)}, notCopied(t)...), ", ")
		say(w, "%s\t%s\t%d/%d\t%s\t%s\t%s\t%s\n", t.ID, state, t.Files.Done, t.Files.Total,
			formatSize(t.Bytes.Total), t.CreatedAt.Local().Format(timeFormat), from, printTarget(t))
	}
	return w.Flush()
}

// showTransfer prints a transfer and the files that were not copied.
func (a *app) showTransfer(ctx context.Context, id string) (wire.Transfer, error) {
	var t wire.Transfer
	if err := a.show(ctx, http.MethodGet, transferPath(id, ""), nil, &t); err != nil {
		return t, err
	}
	if t.Files.Skipped > 0 {
		if err := a.printItems(ctx, id, wire.ItemSkipped); err != nil {
			return t, err
		}
	}
	if t.Files.Failed > 0 {
		if err := a.printItems(ctx, id, wire.ItemFailed); err != nil {
			return t, err
		}
	}
	if a.json {
		return t, nil
	}
	a.warn(t.Warnings)
	for _, source := range t.Sources {
		say(a.out, "From:    %s\n", printPlace(source))
	}
	say(a.out, "To:      %s\n", printTarget(t))
	say(a.out, "Created: %s\n", t.CreatedAt.Local().Format(timeFormat))
	if t.FinishedAt != nil {
		say(a.out, "Ended:   %s\n", t.FinishedAt.Local().Format(timeFormat))
	}
	say(a.out, "%s: %s\n", t.ID, describeTransfer(t))
	if t.Reason != nil {
		a.explainTrust(&wire.Error{Code: t.Reason.Code, Message: t.Reason.Message, Details: t.Reason.Details})
	}
	if t.Files.Failed > 0 {
		say(a.out, "Try the failed files again with: %s\n", a.command("transfers", "retry", t.ID))
	}
	return t, nil
}

// printItems prints all files of a transfer that are in one state, with the reasons.
func (a *app) printItems(ctx context.Context, id string, state wire.ItemState) error {
	query := url.Values{"state": {string(state)}}
	for {
		var page wire.TransferItems
		if err := a.show(ctx, http.MethodGet, transferPath(id, "/items?"+query.Encode()), nil, &page); err != nil {
			return err
		}
		if !a.json {
			for _, item := range page.Items {
				reason := "no reason is known"
				if item.Error != nil {
					reason = item.Error.Message
				}
				say(a.out, "%s: %s: %s\n", string(state), printPlace(item.Source), reason)
			}
		}
		if page.Next == nil {
			return nil
		}
		query.Set("cursor", *page.Next)
	}
}

// printTarget is where a transfer puts things, if it is one place.
func printTarget(t wire.Transfer) string {
	if t.Target == nil {
		return "-"
	}
	return printPlace(*t.Target)
}
