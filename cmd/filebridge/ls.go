package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) lsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ls ID[:PATH]",
		Short: "List one folder of a connection or of this computer",
		Long: `List one folder of a connection: size, time of the last change and name. The path
is relative to the root of the connection. The name of the connection does it too, and so does
an address, as for "filebridge cp". A folder of this computer begins with /, ./ or ~/. A size or time that the server does not tell
is shown as "-". On this computer, "link" stands for a symbolic link and "special" for a pipe,
a socket or a device, in the place of the size. In an encrypted folder, "not encrypted" and a "!" before
the name stand for something that does not open with its password. No command can do anything with that.

The exit code is 1 if the list may be incomplete. That is always so for FTP servers and
web pages, which do not tell everything.`,
		Example: `  filebridge ls ~/Pictures
  filebridge ls NAS:photos
  filebridge ls sftp://nas.example/srv/photos`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := a.parseListed(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.about = at.Connection
			return a.withTrust(cmd.Context(), func() error { return a.list(cmd.Context(), at.Connection, at.Path) })
		},
	}
}

func (a *app) list(ctx context.Context, id, path string) error {
	query := url.Values{"path": {path}}
	complete := true
	var warnings []string
	for {
		var l wire.Listing
		if err := a.show(ctx, http.MethodGet, connectionPath(id, "/files?"+query.Encode()), nil, &l); err != nil {
			return err
		}
		if !a.json {
			if err := a.printEntries(l.Entries); err != nil {
				return err
			}
		}
		complete = complete && l.Complete
		warnings = append(warnings, l.Warnings...)
		if l.Next == nil {
			break
		}
		query.Set("cursor", *l.Next)
	}
	if !complete {
		// The entries that were read have been printed.
		a.warn(warnings)
		return errors.New("the folder could not be read completely")
	}
	return nil
}

func (a *app) printEntries(entries []wire.Entry) error {
	w := bufio.NewWriter(a.out)
	for _, e := range entries {
		size, mtime, name := "-", "-", escape(e.Name)
		switch {
		case e.Kind == wire.Folder:
			name += "/"
			if e.Volume != "" { // a drive of this computer
				name += "  shows “" + escape(e.Volume) + "”"
			}
		case e.Kind == wire.Foreign:
			if size, name = "not encrypted", "! "+name; e.Why != "" { // the warnings say more
				size = "not readable"
			}
		case e.Kind != wire.File:
			size = escape(string(e.Kind))
		case e.Size != nil:
			size = strconv.FormatInt(*e.Size, 10)
		}
		if e.MTime != nil {
			mtime = e.MTime.Local().Format(timeFormat)
		}
		fmt.Fprintf(w, "%14s  %-19s  %s\n", size, mtime, name)
	}
	return w.Flush()
}

func (a *app) warn(warnings []string) {
	for _, w := range warnings {
		say(a.errOut, "Warning: %s\n", w)
	}
}
