package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) versionsCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "versions ID:PATH",
		Short: "List the old versions of a file, or save one of them to this computer",
		Long: `List the old versions of a file, the newest first, but the one of now before all others. The list has what the
service has kept, so far in S3 and at a Nextcloud, and what filebridge itself has replaced, which is in the trash.

A file that is gone from S3 is found by its path, if the bucket still has versions of it. A Nextcloud has such a file
in a trash of its own, together with its versions. After a rename, the versions from before stand under the old name in
S3, and under the new one at a Nextcloud. What filebridge itself has deleted is not in the list: see "filebridge trash".
To put a version from there back beside the new file, use "filebridge trash restore" with its VERSION.`,
		Example: `  filebridge versions c_abcdefghijkl:docs/report.txt
  filebridge versions save c_abcdefghijkl:docs/report.txt VERSION`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := a.parsePlace(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return a.listVersions(cmd.Context(), at)
		},
	}
	c.AddCommand(a.versionsSaveCommand())
	return c
}

func (a *app) versionsSaveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "save ID:PATH VERSION [FILE]",
		Short: "Save an old version of a file to this computer",
		Long: `Save an old version of a file to this computer. "filebridge versions" shows what to write for VERSION.

FILE is the new file, or a folder for it. Without FILE, the version goes into the folder for downloads of the connection,
or else into that of this computer. In a folder it gets the name of the file with the time of the version, such as
"report (2026-12-01 10.30.15).txt". It replaces nothing: if something has the name already, the new file gets a number.
The command prints where the file is.`,
		Example: `  filebridge versions save c_abcdefghijkl:docs/report.txt VERSION
  filebridge versions save c_abcdefghijkl:docs/report.txt VERSION old.txt`,
		Args: usage(cobra.RangeArgs(2, 3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := a.parsePlace(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			v := wire.SaveVersion{Path: at.Path, Version: args[1]}
			if len(args) == 3 {
				if v.Folder, v.Name, err = newFileAt(args[2]); err != nil {
					return err
				}
			}
			return a.saveVersion(cmd.Context(), at.Connection, v)
		},
	}
}

// newFileAt splits a path on this computer into a folder and a name, which is empty if the path is that of a folder. Both are written as
// the engine does it.
func newFileAt(arg string) (folder, name string, err error) {
	if arg == "" { // a variable that a script has not set
		return "", "", usageError{errors.New("the path of the new file is empty")}
	}
	full, err := absolute(arg)
	if err == nil {
		err = checkUTF8(full)
	}
	if err != nil {
		return "", "", err
	}
	if info, err := os.Stat(full); (err != nil || !info.IsDir()) && !os.IsPathSeparator(arg[len(arg)-1]) {
		full, name = filepath.Dir(full), filepath.Base(full)
	}
	at, err := onComputer(full)
	return "/" + at.Path, toEngine(name), err
}

func (a *app) listVersions(ctx context.Context, at wire.Location) error {
	a.about = at.Connection
	var found wire.FileVersions
	route := connectionPath(at.Connection, "/versions?"+url.Values{"path": {at.Path}}.Encode())
	err := a.withTrust(ctx, func() error { return a.show(ctx, http.MethodGet, route, nil, &found) })
	if err != nil || a.json {
		return err
	}
	if len(found.Versions) > 0 {
		w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
		say(w, "VERSION\tTIME\tSIZE\tWHAT\n")
		for _, v := range found.Versions {
			at, size := "-", "-"
			if v.Time != nil {
				at = v.Time.Local().Format(timeFormat)
			}
			if v.Size != nil {
				size = units.Size(*v.Size)
			}
			say(w, "%s\t%s\t%s\t%s\n", v.ID, at, size, whatVersion(v))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	for _, note := range versionNotes(found) {
		say(a.errOut, "%s\n", note)
	}
	return nil
}

// whatVersion and versionNotes are the same on the screens: see ui/src/lib/versions.cases.json.
func whatVersion(v wire.FileVersion) string {
	switch {
	case v.Deleted:
		return "Deleted"
	case v.Current:
		return "Current"
	case v.Trash != "":
		return "Replaced by filebridge"
	}
	return "Old version"
}

// versionNotes says what a list of versions does not show.
func versionNotes(found wire.FileVersions) (notes []string) {
	isOld := func(v wire.FileVersion) bool { return !v.Current && v.Trash == "" }
	hasOld := slices.ContainsFunc(found.Versions, isOld)
	if len(found.Versions) == 0 && found.Refused == nil {
		notes = append(notes, "There is no old version of this file.")
	}
	switch {
	case found.Refused != nil && len(found.Versions) == 0: // it can be that the service has some
		notes = append(notes, "filebridge itself has replaced nothing here, and it does not know what the service has: "+found.Refused.Message+".")
	case found.Refused != nil:
		notes = append(notes, "This list has only what filebridge itself has replaced: "+found.Refused.Message+".")
	case found.Kept == wire.VersionsNotKept && hasOld:
		notes = append(notes, "The service does not keep old versions of this file any more, so what somebody replaces from now on is gone.")
	case found.Kept == wire.VersionsNotKept:
		notes = append(notes, "The service keeps no old versions of this file.")
	case found.Kept == "":
		notes = append(notes, "The service does not say whether it keeps old versions of this file.")
	case !hasOld && found.Complete: // otherwise there can be some that are older than all of ours
		notes = append(notes, "The service keeps old versions of this file, and there is none now.")
	}
	if found.Days != nil && *found.Days > 0 && (hasOld || found.Kept == wire.VersionsKept) {
		notes = append(notes, "The service can delete an old version after "+count(int64(*found.Days), "day.", "days."))
	}
	if !found.Complete {
		notes = append(notes, "There are older ones, which are not in this list.")
	}
	return notes
}

func (a *app) saveVersion(ctx context.Context, connection string, v wire.SaveVersion) error {
	a.about = connection
	var saved wire.SavedVersion
	err := a.withTrust(ctx, func() error {
		return a.show(ctx, http.MethodPost, connectionPath(connection, "/versions/save"), v, &saved)
	})
	if err != nil || a.json {
		return err
	}
	a.done(printPlace(wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(saved.File, "/")}))
	return nil
}
