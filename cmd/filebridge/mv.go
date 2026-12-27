package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) mvCommand() *cobra.Command {
	var detach, skip bool
	c := &cobra.Command{
		Use:   "mv SOURCE... TARGET",
		Short: "Move files and folders into another folder of the same connection",
		Long: `Move files and folders into the folder TARGET, which must exist. Places are written as for
"filebridge cp". All of them have to be in one connection: the server only gives the things
another place, a folder as a whole, and nothing is copied. If the server cannot do that, for
example because the target is on another disk, everything stays where it is.

Nothing is ever replaced. If a name exists already at the target, the moved thing gets a new
one, such as "name (2).ext". To give something a new name, use "filebridge rename".

Ctrl+C pauses the transfer. The exit code is 0 if everything was moved, and 4 if nothing has
failed, but something was skipped. It is 1 if something has failed, or if the transfer was paused or
cancelled. With --json, the output at the end is that of "filebridge transfers ID --json".`,
		Example: `  filebridge mv c_abcdefghijkl:docs/a.txt c_abcdefghijkl:docs/b.txt c_abcdefghijkl:archive
  filebridge mv ~/Downloads/photos ~/Pictures`,
		Args: usage(cobra.MinimumNArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			n := wire.NewTransfer{Operation: wire.OperationMove, OnConflict: wire.KeepBoth}
			if skip {
				n.OnConflict = wire.Skip
			}
			last := len(args) - 1
			sources, err := parseThings(args[:last])
			if err != nil {
				return err
			}
			target, err := parseTarget(args[last])
			if err != nil {
				return err
			}
			n.Sources, n.Target = wire.Sources(sources...), &target
			return a.transfer(cmd.Context(), n.Operation, "/v1/transfers", n, detach)
		},
	}
	c.Flags().BoolVar(&skip, "skip-existing", false, "leave out what has a name that exists already at the target")
	detachFlag(c, &detach)
	return c
}

func (a *app) renameCommand() *cobra.Command {
	var detach bool
	c := &cobra.Command{
		Use:   "rename PATH NAME",
		Short: "Give a file or a folder a new name",
		Long: `Give a file or a folder a new name in the folder that it is in. PATH is written as for
"filebridge cp". NAME is only the name, without a folder. If something else has it already,
nothing happens, and the exit code is 1.`,
		Example: `  filebridge rename c_abcdefghijkl:docs/a.txt b.txt`,
		Args:    usage(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := parseThing(args[0])
			if err != nil {
				return err
			}
			name, err := parseName(at.Connection, args[1])
			if err != nil {
				return err
			}
			folder := at
			folder.Path = at.Path[:max(0, strings.LastIndex(at.Path, "/"))]
			n := wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at), Target: &folder, Name: name, OnConflict: wire.Fail}
			return a.transfer(cmd.Context(), n.Operation, "/v1/transfers", n, detach)
		},
	}
	detachFlag(c, &detach)
	return c
}

func (a *app) rmCommand() *cobra.Command {
	var detach bool
	c := &cobra.Command{
		Use:   "rm PATH...",
		Short: "Move files and folders to the trash",
		Long: `Move files and folders to the trash, which is a folder beside each thing, .filebridge-trash or
filebridge-trash. If that folder belongs to somebody else, its name goes on with the time. Whoever can
read a file on a server can still read it there. This frees no space before the things are deleted for
good, with "filebridge trash empty" or "filebridge trash delete".

Paths are written as for "filebridge cp". A folder goes there with everything that is in it, and
a symbolic link as a link. At the end, the command says how to put the things back; "filebridge
trash" shows them too, at any time later.

Ctrl+C pauses the transfer. The exit code is 1 if anything was not deleted. With --json, the
output at the end is that of "filebridge transfers ID --json".`,
		Example: `  filebridge rm c_abcdefghijkl:docs/a.txt c_abcdefghijkl:old`,
		Args:    usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			things, err := parseThings(args)
			if err != nil {
				return err
			}
			n := wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(things...)}
			return a.transfer(cmd.Context(), n.Operation, "/v1/transfers", n, detach)
		},
	}
	detachFlag(c, &detach)
	return c
}

func parseThings(args []string) ([]wire.Location, error) {
	things := make([]wire.Location, len(args))
	for i, arg := range args {
		var err error
		if things[i], err = parseThing(arg); err != nil {
			return nil, err
		}
	}
	return things, nil
}

// parseThing is parsePlace for something that is to be moved or deleted. The shell adds a slash when it
// completes a name, and with that the name of a link would mean what the link leads to. So would "."
// and ".." mean a folder that nobody has named.
func parseThing(arg string) (wire.Location, error) {
	path, id := filepath.ToSlash(arg), ""
	if connection, rest, found := cutConnection(arg); found {
		path, id = rest, connection+":"
	}
	bare := strings.TrimRight(path, "/")
	switch bare[strings.LastIndex(bare, "/")+1:] {
	case ".", "..":
		return wire.Location{}, usageError{fmt.Errorf("%q does not name what it means; write the name of the folder", arg)}
	}
	if bare == path || bare == "" {
		return parsePlace(arg)
	}
	if id != "" { // only the server knows whether it is a link
		return wire.Location{}, usageError{fmt.Errorf("%q ends with a slash, which can mean what a link leads to; write %s", arg, id+bare)}
	}
	link, err := absolute(bare)
	if err != nil {
		return wire.Location{}, err
	}
	if info, err := os.Lstat(link); err == nil && info.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(link)
		if err != nil {
			real = "the full path of that"
		}
		return wire.Location{}, usageError{fmt.Errorf("%q is a link with a slash; write %s for the link itself, or %s for what it leads to", arg, bare, real)}
	}
	return parsePlace(bare)
}

// parseName reads the new name for something in a connection.
func parseName(connection, name string) (string, error) {
	switch {
	case name == "":
		return "", usageError{errors.New("the new name is empty")}
	case name == "." || name == "..":
		return "", usageError{fmt.Errorf("%q cannot be a name", name)}
	case strings.ContainsAny(name, `/\`): // a server on Windows takes both for a slash
		return "", usageError{fmt.Errorf("the new name %q has a slash or a backslash in it; to put something into another folder, use: filebridge mv", name)}
	case strings.HasPrefix(name, connection+":"):
		return "", usageError{fmt.Errorf("%q is a place; write only the new name", name)}
	}
	if err := checkUTF8(name); err != nil {
		return "", usageError{fmt.Errorf("%q is not valid UTF-8 and cannot be given as a name here", name)}
	}
	if connection == wire.LocalID {
		name = toEngine(name)
	}
	return name, nil
}

// showOutcome prints what a transfer that is no copy has done at its end.
func (a *app) showOutcome(ctx context.Context, id string) (wire.Transfer, error) {
	t, failed, err := a.showProblems(ctx, id)
	if err != nil || a.json {
		return t, err
	}
	a.warn(t.Warnings)
	if err := a.sayNewNames(ctx, t); err != nil {
		return t, err
	}
	if t.State != wire.TransferFinished {
		say(a.out, "%s: %s\n", t.ID, describeTransfer(t))
	}
	switch {
	case t.Files.Done == 0:
	case t.Operation == wire.OperationMove && t.Name != "":
		say(a.out, "Renamed to \"%s\"\n", newName(t))
	case t.Operation == wire.OperationMove:
		say(a.out, "Moved to %s: %d\n", printTarget(t), t.Files.Done)
	case t.Operation == wire.OperationDelete:
		say(a.out, "Moved to the trash: %d\n", t.Files.Done)
		if err := a.printTrashed(ctx, id); err != nil {
			return t, err
		}
	case t.Operation == wire.OperationRestore:
		say(a.out, "Put back: %d\n", t.Files.Done)
	case t.Operation == wire.OperationErase:
		say(a.out, "Deleted for good: %d\n", t.Files.Done)
	}
	a.sayWhatNext(t, failed)
	if t.Operation == wire.OperationErase {
		if err := a.sayHowToForget(ctx, id, failed); err != nil {
			return t, err
		}
	}
	noFolder := func(item wire.TransferItem) bool {
		e := item.Error
		return e != nil && (e.Code == wire.CodePathNotFound || e.Code == wire.CodeNotAFolder) && e.Details != nil && e.Details.Field == "target"
	}
	if t.Operation == wire.OperationMove && t.Name == "" && len(t.Sources) == 1 && slices.ContainsFunc(failed, noFolder) {
		say(a.errOut, "The target of mv is a folder that exists. To give something a new name, use: %s\n", a.command("rename", "PATH", "NAME"))
	}
	return t, nil
}

// mostTrashFolders is how many folders printTrashed names. There is one for each folder in which
// something was deleted.
const mostTrashFolders = 5

// printTrashed says where the things are that a transfer has deleted.
func (a *app) printTrashed(ctx context.Context, id string) error {
	var page wire.TransferItems
	query := url.Values{"state": {string(wire.ItemDone)}}
	if _, err := a.call(ctx, http.MethodGet, transferPath(id, "/items?"+query.Encode()), nil, &page); err != nil {
		return err
	}
	var places []wire.Location
	for _, item := range page.Items {
		if item.Trashed == nil {
			continue
		}
		at := *item.Trashed
		if len(page.Items) > 1 {
			at.Path = at.Path[:max(0, strings.LastIndex(at.Path, "/"))]
		}
		if !slices.Contains(places, at) {
			places = append(places, at)
		}
	}
	for _, at := range places[:min(len(places), mostTrashFolders)] {
		say(a.out, "In the trash: %s\n", printPlace(at))
	}
	switch {
	case len(places) > mostTrashFolders:
		say(a.out, "There is more in other folders. See: %s\n", a.command("trash"))
	case page.Next != nil:
		say(a.out, "There can be more in other folders. See: %s\n", a.command("trash"))
	}
	return nil
}
