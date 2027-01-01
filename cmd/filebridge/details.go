package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands for what people choose for a connection beside its options: its name, a note, groups and folders.

// detailFlags are the flags of "connections change" and "connections copy" for that.
type detailFlags struct {
	label, note, start, downloadTo, root string
	groups                               []string
	noGroups, makePublic                 bool
}

func (f *detailFlags) add(c *cobra.Command) {
	c.Flags().StringVar(&f.label, "label", "", "the new `name`")
	c.Flags().StringVar(&f.root, "root", "", "the `path` to start from; no folder above it can be reached")
	c.Flags().BoolVar(&f.makePublic, "make-public", false, makePublicHelp)
	c.Flags().StringVar(&f.note, "note", "", "a `text` for people; - reads it from standard input, and \"\" takes it away")
	c.Flags().StringArrayVar(&f.groups, "group", nil, "put the connection into the group with this `name`; can be repeated, and it leaves all others")
	c.Flags().BoolVar(&f.noGroups, "no-groups", false, "take the connection out of all groups")
	c.Flags().StringVar(&f.start, "start", "", "the folder that is shown first, as a `path` below the root")
	c.Flags().StringVar(&f.downloadTo, "download-to", "", "the `folder` of this computer into which \"filebridge cp\" copies without a target")
}

// detailsOf returns what the flags ask for. Only those that were given count, because an empty value takes something away. fromInput says
// that something else is read from standard input too.
func (a *app) detailsOf(cmd *cobra.Command, f detailFlags, fromInput bool) (change wire.ConnectionChange, err error) {
	given := cmd.Flags().Changed
	switch {
	case given("group") && f.noGroups:
		return change, usageError{errors.New("only one of --group and --no-groups is possible")}
	case f.note == "-" && fromInput:
		return change, usageError{errors.New("a note and a secret cannot both come from standard input; use two commands")}
	}
	change.MakePublic = f.makePublic
	if given("label") {
		change.Label = &f.label
	}
	if given("root") {
		if err := checkUTF8(f.root); err != nil {
			return change, err
		}
		change.Root = &f.root
	}
	if given("group") || f.noGroups {
		change.Groups = new(append([]string{}, f.groups...))
	}
	if given("start") {
		if err := checkUTF8(f.start); err != nil {
			return change, err
		}
		change.Start = new(strings.TrimRight(f.start, "/"))
		if f.start != "" && *change.Start == "" { // only slashes
			change.Start = &f.start // the engine says why that is wrong
		}
	}
	if given("download-to") {
		if change.DownloadTo = new(""); f.downloadTo != "" {
			full, err := absolute(f.downloadTo)
			if err == nil {
				err = checkUTF8(full)
			}
			if err != nil {
				return change, err
			}
			at, err := onComputer(full)
			if err != nil {
				return change, err
			}
			change.DownloadTo = new("/" + at.Path)
		}
	}
	if given("note") {
		if change.Note = &f.note; f.note == "-" {
			// The engine refuses a note that is too long. It does not have to come in whole.
			note, err := wait(cmd.Context(), func() (string, error) {
				text, err := io.ReadAll(io.LimitReader(a.lines, 1<<18))
				return string(text), err
			})
			switch {
			case err != nil:
				return change, err
			case strings.TrimSpace(note) == "": // for example, because the program in front of the pipe has failed
				return change, errors.New(`there is no note on standard input, so nothing was changed; to take the note away, use --note ""`)
			}
			change.Note = &note
		}
		if !utf8.ValidString(*change.Note) {
			return change, usageError{errors.New("the note is not valid UTF-8 text")}
		}
	}
	return change, nil
}

// The orders of the list. The screens have the same.
const (
	byName   = "name"
	byServer = "server"
	byType   = "type"
	byUse    = "used"
)

func (a *app) connectionsListCommand() *cobra.Command {
	var group, order string
	c := &cobra.Command{
		Use:   "list",
		Short: "List all connections, or those of a group",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if order != "" && !slices.Contains([]string{byName, byServer, byType, byUse}, order) {
				return usageError{fmt.Errorf("--sort must be %s, %s, %s or %s", byName, byServer, byType, byUse)}
			}
			return a.listConnections(cmd.Context(), group, order)
		},
	}
	c.Flags().StringVar(&group, "group", "", "only those in the group with this `name`")
	c.Flags().StringVar(&order, "sort", "", "the `order`: name (which is the usual one), server, type, or used for those first that were used last")
	return c
}

// listConnections shows all connections, or those in one group. Without an order, they come by name.
func (a *app) listConnections(ctx context.Context, group, order string) error {
	var all []wire.Connection
	if a.json && group == "" && order == "" {
		return a.show(ctx, http.MethodGet, "/v1/connections", nil, nil)
	}
	if _, err := a.call(ctx, http.MethodGet, "/v1/connections", nil, &all); err != nil {
		return err
	}
	labels := map[string]string{}
	for _, c := range all {
		labels[c.ID] = c.Label
	}
	if group != "" {
		all = slices.DeleteFunc(all, func(c wire.Connection) bool {
			return !slices.ContainsFunc(c.Groups, func(name string) bool { return connection.SameGroup(name, group) })
		})
	}
	sortConnections(all, order)
	if a.json {
		return a.encode(all)
	}
	if len(all) == 0 {
		say(a.errOut, "No connection is in the group “%s”.\n", group)
		return nil
	}

	depth := map[string]int{}
	if order == "" || order == byName {
		all, depth = belowTheirs(all)
	}
	columns := []struct {
		title string
		shown bool
		of    func(c wire.Connection) string
	}{
		{"ID", true, func(c wire.Connection) string { return strings.Repeat("  ", depth[c.ID]) + c.ID }},
		{"TYPE", true, func(c wire.Connection) string { return c.Type }},
		{"SERVER", order == byServer, serverOf},
		{"ROOT", true, rootOf},
		{"THROUGH", slices.ContainsFunc(all, func(c wire.Connection) bool { return c.Options[jumpOption].Value != "" }), func(c wire.Connection) string {
			way := c.Options[jumpOption].Value
			return cmp.Or(labels[way], way, "-")
		}},
		{"USED", order == byUse, func(c wire.Connection) string {
			if c.UsedAt == nil {
				return "-"
			}
			return c.UsedAt.Local().Format(timeFormat)
		}},
		{"GROUPS", slices.ContainsFunc(all, func(c wire.Connection) bool { return len(c.Groups) > 0 }), func(c wire.Connection) string {
			return cmp.Or(strings.Join(c.Groups, ", "), "-")
		}},
		{"CERTIFICATE", slices.ContainsFunc(all, func(c wire.Connection) bool { return len(c.Certificates) > 0 }), func(c wire.Connection) string {
			if len(c.Certificates) == 0 {
				return "-"
			}
			return "accepted by you"
		}},
		{"VAULT", slices.ContainsFunc(all, func(c wire.Connection) bool { return c.Vault != nil }), func(c wire.Connection) string {
			switch {
			case c.Vault == nil:
				return "-"
			case c.Vault.Pending:
				return "pending"
			case c.Vault.Locked:
				return "locked"
			}
			return "open"
		}},
		{"LABEL", true, func(c wire.Connection) string { return c.Label }}, // the last one, because it can be long
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	row := func(cell func(column int) string) {
		var cells []string
		for i, column := range columns {
			if column.shown {
				cells = append(cells, escape(cell(i)))
			}
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	row(func(i int) string { return columns[i].title })
	for _, c := range all {
		row(func(i int) string { return columns[i].of(c) })
	}
	return w.Flush()
}

// rootOf returns where a connection begins, or the places on which it is built.
func rootOf(c wire.Connection) string {
	if len(c.BuildsOn) == 0 {
		return c.Root
	}
	places := make([]string, len(c.BuildsOn))
	for i, r := range c.BuildsOn {
		places[i] = printPlace(wire.Location{Connection: r.Connection, Path: r.Path})
		if r.Name != "" {
			places[i] = r.Name + "=" + places[i]
		}
	}
	return strings.Join(places, ", ")
}

// belowTheirs puts each connection that is built on others below the first of those, and returns how many are above it in this way. In a damaged
// store, one can lead back to itself. The list has it all the same.
func belowTheirs(all []wire.Connection) (ordered []wire.Connection, depth map[string]int) {
	isThere, on := map[string]bool{}, map[string][]wire.Connection{}
	for _, c := range all {
		isThere[c.ID] = true
	}
	var add func(c wire.Connection, above int)
	add = func(c wire.Connection, above int) {
		if _, isKnown := depth[c.ID]; isKnown {
			return
		}
		ordered, depth[c.ID] = append(ordered, c), above
		for _, next := range on[c.ID] {
			add(next, above+1)
		}
	}
	var others []wire.Connection
	for _, c := range all {
		if len(c.BuildsOn) > 0 && isThere[c.BuildsOn[0].Connection] {
			on[c.BuildsOn[0].Connection] = append(on[c.BuildsOn[0].Connection], c)
		} else {
			others = append(others, c)
		}
	}
	depth = map[string]int{}
	for _, c := range append(others, all...) {
		add(c, 0)
	}
	return ordered, depth
}

// sortConnections puts this computer first, and then the others in an order for people. Those that an order says nothing about come last.
func sortConnections(all []wire.Connection, order string) {
	words := collate.New(language.Und, collate.IgnoreCase, collate.Numeric)
	last := func(x, y string) int { // the empty one
		if (x == "") != (y == "") {
			return len(y) - len(x)
		}
		return words.CompareString(x, y)
	}
	isBuiltIn := func(c wire.Connection) int {
		if c.BuiltIn {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(all, func(x, y wire.Connection) int {
		first := cmp.Compare(isBuiltIn(x), isBuiltIn(y))
		switch order {
		case byServer:
			first = cmp.Or(first, last(serverOf(x), serverOf(y)))
		case byType:
			first = cmp.Or(first, cmp.Compare(x.Type, y.Type))
		case byUse:
			switch {
			case x.UsedAt != nil && y.UsedAt != nil:
				first = cmp.Or(first, y.UsedAt.Compare(*x.UsedAt))
			case x.UsedAt != nil:
				first = cmp.Or(first, -1)
			case y.UsedAt != nil:
				first = cmp.Or(first, 1)
			}
		}
		return cmp.Or(first, words.CompareString(x.Label, y.Label), cmp.Compare(x.ID, y.ID))
	})
}

// serverOf returns the server of a connection as people know it, or "" for a service that has only one.
func serverOf(c wire.Connection) string {
	if host := c.Options["host"].Value; host != "" {
		if port := c.Options["port"].Value; port != "" {
			return net.JoinHostPort(strings.Trim(host, "[]"), port) // an address of IPv6 can have them already
		}
		return host
	}
	for _, name := range []string{"url", "endpoint"} {
		address := c.Options[name].Value
		if u, err := url.Parse(address); err == nil && u.Host != "" {
			return u.Host
		} else if address != "" {
			return address // an endpoint can be only a name
		}
	}
	return ""
}
