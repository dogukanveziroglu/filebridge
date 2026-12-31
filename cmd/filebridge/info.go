package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) infoCommand() *cobra.Command {
	withHash := false
	c := &cobra.Command{
		Use:   "info PATH",
		Short: "Show everything that is known about a file or a folder",
		Long: `Show everything that is known about a file or a folder: its place, size and times, whose it is, and what else the
server says about it. No file is read for that, and nothing is changed. What the server does not say is named at the end.

With --hash the whole file is read, and its SHA-256 is shown. Copies and programs in mounted folders go first: if they
need the connection meanwhile, it begins once more, or ends with an error.

For the size of a folder with everything in it, use "filebridge size".`,
		Example: `  filebridge info NAS:photos/beach.jpg
  filebridge info --hash c_abcdefghijkl:docs/report.txt`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := a.parsePlace(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.about = at.Connection
			return a.withTrust(cmd.Context(), func() error { return a.showInfo(cmd.Context(), at, withHash) })
		},
	}
	c.Flags().BoolVar(&withHash, "hash", false, "read the whole file, and show its SHA-256")
	return c
}

func (a *app) showInfo(ctx context.Context, at wire.Location, withHash bool) error {
	var i wire.Info
	query := url.Values{"path": {at.Path}}
	if _, err := a.call(ctx, http.MethodGet, connectionPath(at.Connection, "/info?"+query.Encode()), nil, &i); err != nil {
		return err
	}
	if withHash {
		// Of the file that this has just described, and of no other one.
		if i.Size != nil {
			query.Set("size", strconv.FormatInt(*i.Size, 10))
			if i.MTime != nil {
				query.Set("mtime", i.MTime.Format(time.RFC3339Nano))
			}
		}
		var sum wire.Checksum
		if _, err := a.call(ctx, http.MethodGet, connectionPath(at.Connection, "/checksum?"+query.Encode()), nil, &sum); err != nil {
			return err
		}
		i.Hashes[sha256Name] = sum.SHA256
	}
	if a.json {
		data, err := json.Marshal(i)
		if err == nil {
			_, err = fmt.Fprintf(a.out, "%s\n", data)
		}
		return err
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	for _, line := range infoLines(i) {
		say(w, "%s:\t%s\n", line[0], line[1])
	}
	return w.Flush()
}

const sha256Name = "SHA-256"

// infoLines are the same on the screens: see ui/src/screens/files/lookWords.ts.
func infoLines(i wire.Info) (lines [][2]string) {
	add := func(name, value string) {
		if value != "" {
			lines = append(lines, [2]string{name, value})
		}
	}
	at := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.Local().Format(timeFormat)
	}
	kinds := map[wire.EntryKind]string{wire.File: "File", wire.Folder: "Folder", wire.Link: "Link", wire.Special: "Pipe, socket or device"}
	add("Name", i.Name)
	add("Place", i.Shown)
	add("Kind", kinds[i.Kind])
	add("Type", i.Type)
	if i.Size != nil && *i.Size >= 1000 {
		add("Size", fmt.Sprintf("%s (%s bytes)", units.Size(*i.Size), grouped(*i.Size)))
	} else if i.Size != nil {
		add("Size", units.Size(*i.Size))
	}
	add("Changed", at(i.MTime))
	add("Created", at(i.Created))
	add("Last read", at(i.Read))
	add("Leads to", i.LeadsTo)
	add("Permissions", i.Mode)
	add("Owner", i.Owner)
	add("Group", i.Group)
	if i.Encrypted {
		add("Encrypted", "yes, the server has it only in an encrypted form")
	}
	for _, name := range slices.Sorted(maps.Keys(i.Hashes)) {
		add(name, i.Hashes[name])
	}
	// Whoever has written the file can choose these names, such as "sha-256". So nobody may take them for ours, and they stand in the second column,
	// where a long one does not push all others away.
	for _, name := range slices.Sorted(maps.Keys(i.More)) {
		add("Service says", name+": "+i.More[name])
	}
	var missing []string // so that nobody takes it for a mistake of the server or of the user
	for _, one := range []struct {
		name      string
		isMissing bool
	}{
		{"size", i.Kind == wire.File && i.Size == nil}, {"changed", i.MTime == nil}, {"created", i.Created == nil}, {"permissions", i.Mode == ""}, {"owner", i.Owner == ""},
	} {
		if one.isMissing {
			missing = append(missing, one.name)
		}
	}
	add("Not known", strings.Join(missing, ", "))
	return lines
}
