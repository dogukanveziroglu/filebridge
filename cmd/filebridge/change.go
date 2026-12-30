package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands that change a connection, or make a second one that differs from it.

const (
	makePublicHelp = "also with an option that lets everybody on the internet read what is uploaded, such as acl=public-read"
	sameFilesHelp  = "the same files are at the new place, so transfers, the trash and folders of this computer go on there"
)

func (a *app) connectionsChangeCommand() *cobra.Command {
	var options []string
	var flags setupFlags
	var details detailFlags
	var sameFiles bool
	c := &cobra.Command{
		Use:   "change ID",
		Short: "Change a connection: its name, note, groups and folders, the server, the user, a password or any other option",
		Long: `Change what you have chosen for a connection: its name, a note, its groups, the folder that is
shown first, and the folder for downloads. No server is asked for that, and transfers go on. An
empty value takes something away. A group exists as long as a connection is in it. Other users of
this computer can read arguments, so give a note with a secret in it as --note - and write it to
standard input.

Or give it a new password, for example after it was changed at the server. Transfers that wait for
it go on by themselves, also those at servers that are reached through it. As in "filebridge
connections add", the program asks for the value of each --secret. If somebody has taken the
passphrase off an SSH key, give an empty key_file_pass.

Or lead it somewhere else, with another server, user or root. A saved password goes only to the server
for which you have entered it, so enter it again for another one. If an SSH server has only a new
address, filebridge knows it by its key and keeps the password. If transfers, the trash or folders of
this computer belong to the connection, say with --same-files that the same files are there. If other
files are there, make a second connection with "filebridge connections copy".

Every option of "filebridge providers TYPE" can be another one, but for jump. An empty value, as in
-o port=, takes an option away.

Some services want a new sign-in or ask a question then, such as iCloud for a code. It works as in
"filebridge connections sign-in", and nothing is changed before the end.`,
		Example: `  filebridge connections change NAS --label "NAS in the cellar" --group Home --group Backup
  filebridge connections change NAS --start photos/2026 --download-to ~/Pictures
  filebridge connections change c_abcdefghijkl --secret pass
  filebridge connections change NAS -o host=nas2.example --same-files`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			change, err := a.detailsOf(cmd, details, len(flags.secrets) > 0)
			if err != nil {
				return err
			}
			change.SameFiles = sameFiles
			id, err := a.idOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return a.changeConnection(cmd.Context(), id, change, options, flags)
		},
	}
	details.add(c)
	c.Flags().StringArrayVarP(&options, "option", "o", nil, "set an option, as `name=value`; can be repeated")
	c.Flags().BoolVar(&sameFiles, "same-files", false, sameFilesHelp)
	flags.add(c)
	return c
}

// isEmpty reports whether a change names nothing that could be another one.
func isEmpty(change wire.ConnectionChange) bool {
	change.SameFiles, change.MakePublic = false, false
	return reflect.ValueOf(change).IsZero()
}

// changeConnection changes a connection. change has everything but the options, which are still to be read.
func (a *app) changeConnection(ctx context.Context, id string, change wire.ConnectionChange, options []string, flags setupFlags) error {
	a.about = id
	var changed wire.Connection
	if len(options)+len(flags.secrets) == 0 && !isEmpty(change) {
		err := a.show(ctx, http.MethodPatch, connectionPath(id, ""), change, &changed)
		if err == nil && !a.json {
			say(a.out, "Changed %s (%s).\n", changed.ID, changed.Label)
		}
		return err
	}
	c, form, err := a.connection(ctx, id)
	if err != nil {
		return err
	}
	signIn := a.command("connections", "sign-in", id)
	switch given, canSignIn := signInOf(c); {
	case len(options)+len(flags.secrets) == 0 && canSignIn:
		return usageError{fmt.Errorf("nothing to change; use one of the options in the help, or to sign in again: %s", signIn)}
	case len(options)+len(flags.secrets) == 0:
		return usageError{errors.New("nothing to change; use one of the options in the help, such as --label or --secret")}
	case canSignIn && slices.Contains(flags.secrets, given.Option):
		return usageError{fmt.Errorf("nobody can enter the %s, because it comes from the sign-in; use: %s", given.Option, signIn)}
	}
	if err := secretWithoutID(c, options, flags); err != nil {
		return err
	}
	answers, err := parseAnswers(flags.answers)
	if err != nil {
		return err
	}
	whole := change
	whole.Where = c.Where
	if whole.Options, err = a.readOptions(ctx, form, options, &flags); err != nil {
		return err
	}
	err = a.sendChange(ctx, whole.Options, func() error {
		return a.show(ctx, http.MethodPatch, connectionPath(id, ""), whole, &changed)
	})
	if wire.CodeOf(err) == wire.CodeSetupRequired && change.Root != nil && *change.Root != c.Root {
		// One save cannot have both, and transfers would go on in the folder of one place with the server of another.
		return usageError{errors.New("this needs a new sign-in, and the root cannot change with it; leave out --root, and change it after that")}
	}
	if wire.CodeOf(err) == wire.CodeSetupRequired {
		say(a.errOut, "This needs a new sign-in. Nothing is changed before that.\n")
		n := wire.NewDraft{Connection: id, Options: whole.Options, Where: c.Where, SameFiles: change.SameFiles, MakePublic: change.MakePublic}
		changed, err = a.setUp(ctx, n, flags)
		if err == nil && !isEmpty(change) { // a sign-in takes only options
			if err = a.show(context.WithoutCancel(ctx), http.MethodPatch, connectionPath(id, ""), change, &changed); err != nil {
				say(a.errOut, "The new sign-in is saved, and the rest is not. Change that by itself.\n")
				return err
			}
		}
	} else if err == nil {
		a.sayUnused(answers, flags.secrets)
	}
	if err != nil || a.json {
		return err
	}
	say(a.out, "Changed %s (%s). Test it with: %s\n", changed.ID, changed.Label, a.command("connections", "check", changed.ID))
	return nil
}

// sendChange sends a change. If it leads to another server, the engine wants the saved secrets again, and somebody at a terminal can enter
// them at once.
func (a *app) sendChange(ctx context.Context, options map[string]string, send func() error) error {
	err := send()
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeSecretsRequired || e.Details == nil || a.json || !a.atTerminal() {
		return err
	}
	say(a.errOut, "%s\n", e.Message)
	if err := a.askSecrets(ctx, options, e.Details.Fields); err != nil {
		return err
	}
	return send()
}

// sayWhatHelps names the options of the command that answer the question of the engine.
func (a *app) sayWhatHelps(d *wire.Details) {
	if len(d.Fields) > 0 {
		say(a.errOut, "Add: --secret %s\n", strings.Join(d.Fields, " --secret "))
	}
	if d.MakePublic {
		say(a.errOut, "If that is what you want, add: --make-public\n")
	}
	if d.SameFiles {
		say(a.errOut, "If the same files are there, add: --same-files\n")
		if a.about != "" {
			say(a.errOut, "If not, leave this connection as it is, and give the new values to a second one: %s\n",
				a.command("connections", "copy", a.about, "--label", "NAME"))
		}
	}
}

func (a *app) connectionsCopyCommand() *cobra.Command {
	var options []string
	var flags setupFlags
	var details detailFlags
	c := &cobra.Command{
		Use:   "copy ID --label NAME",
		Short: "Make a second connection like one that is there",
		Long: `Make a second connection like one that is there, with the same sign-in and the same settings. The
passwords go along inside of the engine. Transfers, the trash and folders of this computer belong
to the first one only.

With --root, the second one begins at another folder. That is a way to come to a folder above the
one where the first one begins. The folder that is shown first does not go along then, because it is
one below the root of the first one.

Everything that "filebridge connections change" can change can be another one here too, with the same
rules: for another server, enter the password again.

Box and Jottacloud let only one connection use a sign-in, so sign in to the second one there.`,
		Example: `  filebridge connections copy NAS --label "NAS, music" --root /srv/music
  filebridge connections copy NAS --label "NAS 2" -o host=nas2.example --secret pass`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if details.label == "" {
				return usageError{errors.New("--label is missing")}
			}
			change, err := a.detailsOf(cmd, details, len(flags.secrets) > 0)
			if err != nil {
				return err
			}
			id, err := a.idOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return a.copyConnection(cmd.Context(), id, wire.NewCopy{Label: details.label, ConnectionChange: change}, options, flags)
		},
	}
	details.add(c)
	c.Flags().StringArrayVarP(&options, "option", "o", nil, "set an option, as `name=value`; can be repeated")
	c.Flags().StringArrayVar(&flags.secrets, "secret", nil, "ask for the value of the option `name`; can be repeated")
	return c
}

func (a *app) copyConnection(ctx context.Context, id string, n wire.NewCopy, options []string, flags setupFlags) error {
	if len(options)+len(flags.secrets) > 0 {
		c, form, err := a.connection(ctx, id)
		if err != nil {
			return err
		}
		n.Where = c.Where
		if n.Options, err = a.readOptions(ctx, form, options, &flags); err != nil {
			return err
		}
	}
	var made wire.ConnectionCopy
	err := a.sendChange(ctx, n.Options, func() error {
		return a.show(ctx, http.MethodPost, connectionPath(id, "/copies"), n, &made)
	})
	if wire.CodeOf(err) == wire.CodeSetupRequired {
		return fmt.Errorf("another sign-in is needed for that, so add a new connection. See: %s", a.command("connections", "add", "--help"))
	}
	if err != nil || a.json {
		return err
	}
	for _, note := range made.Notes {
		say(a.out, "%s\n", note.Message)
	}
	what := []string{"Test it", "check"}
	if slices.ContainsFunc(made.Notes, func(n wire.ImportNote) bool { return n.Code == signInLater }) {
		what = []string{"Sign in", "sign-in"}
	}
	say(a.out, "Added %s (%s). %s with: %s\n", made.Connection.ID, made.Connection.Label, what[0], a.command("connections", what[1], made.Connection.ID))
	return nil
}
