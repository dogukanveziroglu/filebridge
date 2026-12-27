package main

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) trashCommand() *cobra.Command {
	var filter func(args []string) (wire.TrashFilter, error)
	c := &cobra.Command{
		Use:   "trash [CONNECTION]",
		Short: "Show what is in the trash, put it back, or delete it for good",
		Long: `Show what is in the trash, the newest first: where it was, and where it is now. "deleted" stands
for what somebody has deleted with filebridge, and "replaced" for the old version of a file whose
name "filebridge cp --replace" or "--update" has given to a new one. With --deleted or --replaced,
show only these. With the ID of a connection, show only what was there. On this computer, that is
"local".

All of it stays here also when its transfer is removed from the list. It takes up space until it is
deleted for good, with "filebridge trash empty" or "filebridge trash delete".`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			which, err := filter(args)
			if err != nil {
				return err
			}
			return a.listTrash(cmd.Context(), which)
		},
	}
	filter = filterFlags(c)
	c.AddCommand(a.trashRestoreCommand(), a.trashEmptyCommand(), a.trashDeleteCommand(), a.trashForgetCommand())
	return c
}

func (a *app) trashRestoreCommand() *cobra.Command {
	var detach bool
	c := &cobra.Command{
		Use:   "restore ID...",
		Short: "Put things back that are in the trash",
		Long: `Put things back to where they were. "filebridge trash" shows their IDs. A folder that is gone is
made again. If something else has the name by now, the thing gets a new one, such as
"name (2).ext". So an old version comes back beside the new one, and replaces nothing.

The exit code is 1 if anything was not put back. It is still in the trash then.`,
		Args: usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.transfer(cmd.Context(), wire.OperationRestore, "/v1/trash/restore", wire.RestoreTrash{IDs: args}, detach)
		},
	}
	detachFlag(c, &detach)
	return c
}

// connectionIn returns the connection that a command names, or nil if it names none. A variable that a
// script has not set must not mean all of them.
func connectionIn(args []string) (*string, error) {
	switch {
	case len(args) == 0:
		return nil, nil
	case args[0] == "":
		return nil, usageError{errors.New("the ID of the connection is empty")}
	}
	return &args[0], nil
}

// filterFlags adds the options that choose between what was deleted and what was replaced. The function that it
// returns reads them and the connection.
func filterFlags(c *cobra.Command) func(args []string) (wire.TrashFilter, error) {
	var deleted, replaced bool
	c.Flags().BoolVar(&deleted, "deleted", false, "only what somebody has deleted")
	c.Flags().BoolVar(&replaced, "replaced", false, "only the old versions of files that a copy has replaced")
	return func(args []string) (which wire.TrashFilter, err error) {
		switch {
		case deleted && replaced:
			return which, usageError{errors.New("only one of --deleted and --replaced is possible; without them, it is about both")}
		case c.Flags().Changed("deleted") && !deleted, c.Flags().Changed("replaced") && !replaced:
			// "--replaced=false" could mean what was deleted. It must not mean both.
			return which, usageError{errors.New("--deleted and --replaced cannot be false; use the other one, or none of them for both")}
		case deleted || replaced:
			which.Replaced = &replaced
		}
		which.Connection, err = connectionIn(args)
		return which, err
	}
}

func (a *app) transfersRestoreCommand() *cobra.Command {
	var detach bool
	c := &cobra.Command{
		Use:   "restore ID",
		Short: "Put back what a transfer has deleted",
		Long: `Put back everything that a transfer has put into the trash and that is still there. That is a
transfer of its own. For single things, see "filebridge trash".

This is not possible for a copy that has replaced files: the new ones would stay. "filebridge trash
--replaced" shows the old versions, which can be put back one by one.

The exit code is 1 if anything was not put back. It is still in the trash then.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.transfer(cmd.Context(), wire.OperationRestore, transferPath(args[0], "/restore"), nil, detach)
		},
	}
	detachFlag(c, &detach)
	return c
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
				size = formatSize(*e.Size)
			}
			say(w, "%s\t%s\t%s\t%s\t%s\t%s%s\n", e.ID, whatHappened(e.Replaced), e.DeletedAt.Local().Format(timeFormat), size, oldPlace(e), placeNow(e), notes(e))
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
func whatHappened(replaced bool) string {
	if replaced {
		return "replaced"
	}
	return "deleted"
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
	return printPlace(wire.Location{Connection: e.Connection, Path: e.Place})
}

// notes says what somebody has to know before he does something with an entry.
func notes(e wire.TrashEntry) string {
	var all []string
	if e.Restoring {
		all = append(all, "on its way back")
	}
	if e.Erasing {
		all = append(all, "being deleted for good")
	} else if e.Incomplete {
		all = append(all, "a part of it can be gone, so it can only be deleted for good")
	}
	if e.Unclear {
		all = append(all, "nobody knows whether all of it is there")
	}
	if e.Holds > 0 {
		all = append(all, count(e.Holds, "more thing of this list is inside of it", "more things of this list are inside of it"))
	}
	if e.Problem != nil {
		all = append(all, "the last try has failed: "+e.Problem.Message)
	}
	if len(all) == 0 {
		return ""
	}
	return " (" + strings.Join(all, "; ") + ")"
}
