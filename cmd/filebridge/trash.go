package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) trashCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "trash [CONNECTION]",
		Short: "Show what is in the trash, or put it back",
		Long: `Show what was deleted with filebridge and can be put back, the newest first: where it was and
where it is now. With the ID of a connection, show only what was deleted there. On this
computer, that is "local".

What was deleted stays here also when its transfer is removed from the list.`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			connection := ""
			if len(args) > 0 {
				if connection = args[0]; connection == "" {
					return usageError{errors.New("the ID of the connection is empty")}
				}
			}
			return a.listTrash(cmd.Context(), connection)
		},
	}
	var detach bool
	restore := &cobra.Command{
		Use:   "restore ID...",
		Short: "Put things back that are in the trash",
		Long: `Put things back to where they were. "filebridge trash" shows their IDs. A folder that is gone is
made again. If something else has the name by now, the thing gets a new one, such as
"name (2).ext".

The exit code is 1 if anything was not put back. It is still in the trash then.`,
		Args: usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.transfer(cmd.Context(), wire.OperationRestore, "/v1/trash/restore", wire.RestoreTrash{IDs: args}, detach)
		},
	}
	detachFlag(restore, &detach)
	c.AddCommand(restore)
	return c
}

func (a *app) transfersRestoreCommand() *cobra.Command {
	var detach bool
	c := &cobra.Command{
		Use:   "restore ID",
		Short: "Put back what a transfer has deleted",
		Long: `Put back everything that a transfer has put into the trash and that is still there. That is a
transfer of its own. For single things, see "filebridge trash".

The exit code is 1 if anything was not put back. It is still in the trash then.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.transfer(cmd.Context(), wire.OperationRestore, transferPath(args[0], "/restore"), nil, detach)
		},
	}
	detachFlag(c, &detach)
	return c
}

func (a *app) listTrash(ctx context.Context, connection string) error {
	query := url.Values{}
	if connection != "" {
		query.Set("connection", connection)
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "ID\tDELETED\tSIZE\tWAS\tIS NOW\n")
	isEmpty := true
	for {
		var page wire.Trash
		if err := a.show(ctx, http.MethodGet, "/v1/trash?"+query.Encode(), nil, &page); err != nil {
			return err
		}
		for _, e := range page.Entries {
			isEmpty = false
			size, end := "-", ""
			if e.Size != nil {
				size = formatSize(*e.Size)
			}
			if e.Kind != nil && *e.Kind == wire.Folder {
				end = "/"
			}
			place := printPlace(wire.Location{Connection: e.Connection, Path: e.Place})
			if e.Restoring {
				place += " (on its way back)"
			}
			say(w, "%s\t%s\t%s\t%s%s\t%s\n", e.ID, e.DeletedAt.Local().Format(timeFormat), size,
				printPlace(wire.Location{Connection: e.Connection, Path: e.Path}), end, place)
		}
		if page.Next == nil {
			break
		}
		query.Set("cursor", *page.Next)
	}
	if a.json {
		return nil
	}
	if isEmpty {
		a.done("Nothing is in the trash.")
		return nil
	}
	return w.Flush()
}
