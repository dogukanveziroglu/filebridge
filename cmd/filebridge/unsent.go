package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/address"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands for the files that programs have written in the folders of "filebridge mount", and that no server has yet.

func (a *app) unsentCommand() *cobra.Command {
	list := func(cmd *cobra.Command, _ []string) error { return a.listUnsent(cmd.Context()) }
	c := &cobra.Command{
		Use:   "unsent",
		Short: "List the files that programs have saved in a mounted folder and that are not at the server yet",
		Long: `List the files that programs have saved in a folder of "filebridge mount" and that are not at the server
yet, the oldest first. They are safe on this computer, and most of them are sent within seconds.

If the server does not answer, a file waits and is sent as soon as the server is back. These need you:
  not sent    the server has refused it, and the list says why. Try again, or choose another place.
  incomplete  not all of it could be written on this computer, for example because the disk was full.
  cut off     the program or filebridge has ended before the file was closed, so a part can be missing.
Save a copy of such a file and look at it before you try it again: it takes the place of the one at the
server, and the old version goes to the trash there.

What was deleted before it was sent is only on this computer. "retry" puts it back. After seven days it is
deleted for good, or earlier if the room is needed. Lock files of office programs are only on this computer
too, and are never sent.`,
		Args: usage(cobra.NoArgs),
		RunE: list,
	}
	c.AddCommand(&cobra.Command{Use: "list", Short: "List them all", Args: usage(cobra.NoArgs), RunE: list},
		a.unsentRetryCommand(),
		&cobra.Command{
			Use:   "send ID",
			Short: "Send a file now that a program has not closed yet",
			Long: `Send a file now. A program that never closes its file, such as a database, would keep it from being sent.
The server gets a copy of what is written at this moment, and the program goes on.`,
			Args: usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.stepOfUnsent(cmd.Context(), args[0], "/send", nil)
			},
		},
		&cobra.Command{
			Use:   "save ID FOLDER",
			Short: "Save a copy of a file in a folder of this computer",
			Long: `Save a copy of a file in a folder of this computer. If the name exists there, the copy gets a new one, such
as "name (2).ext". The file itself stays in the list.`,
			Args: usage(cobra.ExactArgs(2)),
			RunE: func(cmd *cobra.Command, args []string) error {
				folder, err := a.parseTarget(cmd.Context(), args[1])
				if err != nil {
					return err
				}
				var saved wire.Entry
				if err = a.show(cmd.Context(), http.MethodPost, unsentPath(args[0], "/save"), folder, &saved); err == nil {
					a.done("Saved as " + printPlace(wire.Location{Connection: folder.Connection, Path: saved.Path}))
				}
				return err
			},
		},
		a.unsentGiveUpCommand())
	return c
}

func unsentPath(id, rest string) string { return "/v1/changes/" + url.PathEscape(id) + rest }

func (a *app) unsentRetryCommand() *cobra.Command {
	var force bool
	c := &cobra.Command{
		Use:   "retry ID [PATH]",
		Short: "Send a file again that was refused, cut off or deleted",
		Long: `Send a file again. PATH is another place for it on the same connection, with its new name.

If its folder at the server is not there, or has none of the files in it that were there before, the
file waits: perhaps a disk is not connected there, and it would end up in an empty folder. If the folder
is the right one, say so with --force.`,
		Args: usage(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			how := wire.RetryChange{Force: force}
			if len(args) == 2 {
				var err error
				if how.Path, err = a.placeOfUnsent(cmd.Context(), args[0], args[1]); err != nil {
					return err
				}
			}
			return a.stepOfUnsent(cmd.Context(), args[0], "/retry", how)
		},
	}
	c.Flags().BoolVar(&force, "force", false, "its folder at the server is the right one, although nothing in it is known")
	return c
}

// placeOfUnsent reads another place for a file. Everywhere else people write it with the connection in front, and that would be a strange
// folder here.
func (a *app) placeOfUnsent(ctx context.Context, id, arg string) (string, error) {
	if strings.Index(arg, ":") > 0 {
		at, err := a.parseConnection(ctx, arg)
		if wire.CodeOf(err) == wire.CodeNotFound && !address.HasScheme(arg) {
			return arg, nil // the name of a file with a colon
		} else if err != nil {
			return "", err
		}
		var c wire.Change
		if _, err := a.call(ctx, http.MethodGet, unsentPath(id, ""), nil, &c); err != nil {
			return "", err
		}
		if at.Connection != c.Connection {
			return "", usageError{fmt.Errorf("the file can only go to a place of its own connection, written as %s:PATH; for another connection, save a copy and copy that", c.Connection)}
		}
		arg = at.Path
	}
	if arg == "" { // to the engine, that is the place at which the file was refused
		return "", usageError{errors.New("the path is empty; leave it out for the place that the file had")}
	}
	return arg, checkUTF8(arg)
}

// stepOfUnsent asks for something and says what has become of the file.
func (a *app) stepOfUnsent(ctx context.Context, id, rest string, body any) error {
	var c wire.Change
	err := a.show(ctx, http.MethodPost, unsentPath(id, rest), body, &c)
	if err != nil || a.json {
		return err
	}
	say(a.out, "%s: %s\n", printPlace(unsentPlace(c)), stateOfUnsent(c))
	a.helpWith(ctx, map[string]bool{}, c.Connection, waitsFor(c))
	return nil
}

func (a *app) unsentGiveUpCommand() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "give-up ID",
		Short: "Delete a file for good that was not sent",
		Long: `Delete a file for good that was not sent. The server keeps what it has. The command says what the file is, and
asks first. If a program saves it again before you have answered, nothing is deleted.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if err := a.canAsk("unsent give-up", "deletes", yes); err != nil {
				return err
			}
			var c wire.Change
			if _, err := a.call(ctx, http.MethodGet, unsentPath(args[0], ""), nil, &c); err != nil {
				return err
			}
			if !yes {
				say(a.errOut, "This deletes what programs have saved in %s, and no server has it: %s, since %s.\n",
					printPlace(unsentPlace(c)), units.Size(c.Size), c.Since.Local().Format(timeFormat))
				if err := a.askToErase(ctx); err != nil {
					return err
				}
			}
			err := a.show(ctx, http.MethodDelete, unsentPath(c.ID, fmt.Sprintf("?version=%d", c.Version)), nil, nil)
			if err == nil {
				a.done("Deleted.")
			}
			return err
		},
	}
	yesFlag(c, &yes)
	return c
}

func (a *app) listUnsent(ctx context.Context) error {
	var all []wire.Change
	if err := a.show(ctx, http.MethodGet, "/v1/changes", nil, &all); err != nil || a.json {
		return err
	}
	// A save can also be only in the copy of a file that is open in a program: one that found no room here, or that was made in a copy to read.
	var open wire.Edits
	if _, err := a.call(ctx, http.MethodGet, "/v1/edits", nil, &open); err != nil {
		return err
	}
	isOnlyInCopy := func(e wire.Edit) bool {
		return e.IsUnsent() && !slices.ContainsFunc(all, func(c wire.Change) bool { return c.Edit == e.ID })
	}
	for _, e := range open.Edits {
		if isOnlyInCopy(e) {
			say(a.out, "%s is open in a program, and its last save is not at the server. See: %s\n", printPlace(wire.Location{Connection: e.Connection, Path: e.Path}), a.command("edits"))
		}
	}
	if len(all) == 0 {
		if !slices.ContainsFunc(open.Edits, isOnlyInCopy) {
			say(a.out, "The servers have everything that programs have saved.\n")
		}
		return nil
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "ID\tSIZE\tSINCE\tFILE\tSTATE\n")
	for _, c := range all {
		say(w, "%s\t%s\t%s\t%s\t%s\n", c.ID, units.Size(c.Size), c.Since.Local().Format(timeFormat), printPlace(unsentPlace(c)), stateOfUnsent(c))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	helped := map[string]bool{}
	for _, c := range all {
		a.helpWith(ctx, helped, c.Connection, waitsFor(c))
	}
	if slices.ContainsFunc(all, func(c wire.Change) bool { return needsPeople(c) }) {
		say(a.out, "What you can do with a file: %s\n", a.command("unsent", "--help"))
	}
	return nil
}

func unsentPlace(c wire.Change) wire.Location {
	return wire.Location{Connection: c.Connection, Path: c.Path}
}

// waitsFor returns why a file that goes on by itself is not at the server yet, or nil.
func waitsFor(c wire.Change) *wire.ErrorPayload {
	if needsPeople(c) {
		return nil
	}
	return c.Reason
}

// onlyHere says how many files that programs have saved are only on this computer, or "" if there are none: of all folders, or of one.
// Nobody may turn a computer off for a holiday without that.
func (a *app) onlyHere(ctx context.Context, in *wire.Volume) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second) // it is only an addition, and must not hold up the stop of an engine
	defer cancel()
	var all []wire.Change
	if _, err := a.call(ctx, http.MethodGet, "/v1/changes", nil, &all); err != nil {
		return "Nobody can say at the moment whether files that programs have saved are only on this computer. See: " + a.command("unsent")
	}
	files, needs := 0, 0
	for _, c := range all {
		if !c.State.IsUnsent() || in != nil && !shows(*in, c) {
			continue
		}
		if files++; needsPeople(c) {
			needs++
		}
	}
	if files == 0 {
		return ""
	}
	text := fmt.Sprintf("%s that programs have saved %s only on this computer", count(int64(files), "file", "files"), are(int64(files)))
	if needs > 0 {
		text += fmt.Sprintf(", and %d of them %s you", needs, map[bool]string{true: "needs", false: "need"}[needs == 1])
	}
	return text + ". See: " + a.command("unsent")
}

// needsPeople reports whether nothing becomes of a file before somebody has said what.
func needsPeople(c wire.Change) bool {
	if c.Reason != nil && c.Reason.Code == wire.CodePathNotFound {
		return true
	}
	return slices.Contains([]wire.ChangeState{wire.ChangeFailed, wire.ChangeIncomplete, wire.ChangeInterrupted, wire.ChangeDeleted}, c.State)
}

func stateOfUnsent(c wire.Change) string {
	text := map[wire.ChangeState]string{
		wire.ChangeOpen:        "a program is writing it",
		wire.ChangeSettling:    "waits to be sent",
		wire.ChangeQueued:      "waits to be sent",
		wire.ChangeSending:     "is being sent",
		wire.ChangeFailed:      "not sent",
		wire.ChangeIncomplete:  "incomplete",
		wire.ChangeInterrupted: "cut off",
		wire.ChangeDeleted:     "was deleted before it was sent",
		wire.ChangeKept:        "stays on this computer, because of its name",
	}[c.State]
	text = cmp.Or(text, string(c.State))
	switch {
	case c.State == wire.ChangeInterrupted && c.ClosedAt != nil:
		text += ", but a program has closed it at " + c.ClosedAt.Local().Format(timeFormat) + ", and nothing was written after that"
	case c.State == wire.ChangeInterrupted:
		text += " while a program was writing it"
	case c.IsWritten && c.State != wire.ChangeOpen && c.State != wire.ChangeKept:
		text += ", and a program goes on writing"
	}
	if c.Reason != nil {
		text += ": " + shortReason(c.Reason)
	}
	if c.Edit != "" {
		text += ". The file is open in a program, see: filebridge edits"
	}
	return text
}

// describeVolumeWork says in one line what programs have done in a mounted folder within an hour.
func describeVolumeWork(t wire.Transfer) string {
	parts := []string{string(t.State)}
	for _, number := range []struct {
		n    int64
		what string
	}{{t.Volume.Sent, "sent"}, {t.Volume.Deleted, "deleted"}, {t.Volume.Moved, "renamed or moved"}, {t.Files.Failed, "failed"}} {
		if number.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", number.n, number.what))
		}
	}
	text := strings.Join(parts, ", ")
	if n := t.Volume.Conflicts; n > 0 {
		text += fmt.Sprintf(". Sent under a new name, because somebody else can have changed the file at the server: %d", n)
	}
	return text
}

// shows reports whether a file belongs into a folder.
func shows(v wire.Volume, c wire.Change) bool {
	return v.Connection == c.Connection && (v.Path == "" || strings.HasPrefix(c.Path+"/", v.Path+"/"))
}

// sayKept names the files that go with a volume, because no server gets them and no other volume shows them. A volume without an id stands for
// its connection, which goes with all of them. An empty lock file says nothing to anybody, and what a program still writes to stays. The
// engine can still refuse the removal. After an error, nobody may ask for it: nothing brings the files back.
func (a *app) sayKept(ctx context.Context, v wire.Volume, with string) error {
	var all []wire.Change
	var volumes []wire.Volume
	var names []string
	_, err := a.call(ctx, http.MethodGet, "/v1/changes", nil, &all)
	if err == nil && v.ID != "" {
		_, err = a.call(ctx, http.MethodGet, "/v1/volumes", nil, &volumes)
	}
	if e, ok := errors.AsType[*wire.Error](err); ok {
		stopped := *e
		stopped.Message = fmt.Sprintf("nothing was removed, because nobody can say at the moment which files only this computer has, and they are deleted with the %s: %s", with, e.Message)
		return &stopped
	} else if err != nil {
		return err
	}
	for _, c := range all {
		if c.State == wire.ChangeKept && c.Size > 0 && !c.IsWritten && shows(v, c) && !slices.ContainsFunc(volumes, func(other wire.Volume) bool { return other.ID != v.ID && shows(other, c) }) {
			names = append(names, c.Path)
		}
	}
	if len(names) > 0 {
		text := strings.Join(names[:min(len(names), mostNames)], ", ")
		if more := len(names) - mostNames; more > 0 { // a Mac can have one beside each file of a folder
			text += fmt.Sprintf(" and %d more", more)
		}
		say(a.errOut, "Only this computer has these files, because of their names, and they are deleted as soon as the %s is removed: %s\n", with, text)
	}
	return nil
}

// sayUnsent names the files that are in the way of something.
func (a *app) sayUnsent(ctx context.Context, ids []string) {
	var all []wire.Change
	_, _ = a.call(ctx, http.MethodGet, "/v1/changes", nil, &all) // the ids have to do then
	names := map[string]string{}
	for _, c := range all {
		names[c.ID] = "  " + printPlace(unsentPlace(c))
	}
	for _, id := range ids[:min(len(ids), mostNames)] {
		say(a.errOut, "  %s%s\n", id, names[id])
	}
	if more := len(ids) - mostNames; more > 0 {
		say(a.errOut, "  and %d more\n", more)
	}
	say(a.errOut, "See: %s\n", a.command("unsent"))
}
