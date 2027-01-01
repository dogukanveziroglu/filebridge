package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands for vaults of Cryptomator. filebridge only reads in them.

const passphrase = "passphrase" // what people are asked for; the option is called password

func noSaveFlag(c *cobra.Command, noSave *bool) {
	c.Flags().BoolVar(noSave, "no-save", false, "do not save the passphrase of a vault of Cryptomator: type it after each start of filebridge")
}

// openVault adds a connection to a vault that is there. A wrong passphrase opens nothing and changes nothing, so at a terminal people can try again.
func (a *app) openVault(ctx context.Context, e encrypting, label string, canAsk bool) error {
	switch {
	case e.readable:
		return usageError{errors.New("this folder is a vault of Cryptomator, and the names in it stay encrypted; leave out --readable-names")}
	case e.sheet != "":
		return usageError{errors.New("this folder is a vault of Cryptomator, and filebridge has no recovery sheet for one; leave out --sheet")}
	case len(e.secrets) > 1:
		return usageError{errors.New("this folder is a vault of Cryptomator, which has only one passphrase; leave out --secret " + password2)}
	}
	a.sayHere("This folder is a vault of Cryptomator. Its passphrase opens it, and filebridge only reads there.\n")
	n := wire.NewConnection{Label: label, Type: policy.Vault, Remember: new(!e.noSave), BuildsOn: []wire.Reference{{Connection: e.at.Connection, Path: e.at.Path}}}
	for {
		typed, err := a.askSecret(ctx, passphrase)
		if err != nil {
			return err
		}
		n.Options = map[string]string{password: typed}
		var made wire.Created
		data, err := a.call(ctx, http.MethodPost, "/v1/connections", n, &made)
		if wire.CodeOf(err) == wire.CodeWrongPassword && canAsk {
			say(a.errOut, "This is not its passphrase. Nothing was changed. Try again, or give up with Ctrl+C.\n")
			continue
		}
		if err != nil {
			return err
		}
		if a.json {
			_, err := fmt.Fprintf(a.out, "%s\n", data)
			return err
		}
		say(a.out, "Added %s (%s). See what is in it with: %s\n", made.ID, made.Label, a.command("ls", made.ID+":"))
		if e.noSave {
			say(a.out, "Its passphrase is not saved. After the next start of filebridge, unlock it with: %s\n", a.command("unlock", "--no-save", made.ID))
		}
		return nil
	}
}

func (a *app) unlockCommand() *cobra.Command {
	var noSave bool
	c := &cobra.Command{
		Use:   "unlock ID",
		Short: "Unlock a vault of Cryptomator with its passphrase",
		Long: `Unlock a vault of Cryptomator that is a connection already. Everything that has waited for it goes on. The
passphrase is asked for, or is a line of standard input. It is saved, unless you say --no-save. "filebridge
encrypt ID:PATH" opens a vault for the first time.`,
		Example: `  filebridge unlock Photos`,
		Args:    usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, c, err := a.vaultOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			for {
				typed, err := a.askSecret(cmd.Context(), passphrase)
				if err != nil {
					return err
				}
				err = a.show(cmd.Context(), http.MethodPost, connectionPath(id, "/unlock"), wire.Unlock{Password: typed, Remember: !noSave}, nil)
				if wire.CodeOf(err) == wire.CodeWrongPassword && a.atTerminal() && !a.json {
					say(a.errOut, "This is not its passphrase. Try again, or give up with Ctrl+C.\n")
					continue
				}
				if err == nil {
					a.done(fmt.Sprintf("“%s” is unlocked.", c.Label))
				}
				return err
			}
		},
	}
	noSaveFlag(c, &noSave)
	return c
}

func (a *app) lockCommand() *cobra.Command {
	var anyway bool
	c := &cobra.Command{
		Use:   "lock ID",
		Short: "Lock a vault of Cryptomator",
		Long: `Lock a vault of Cryptomator. filebridge forgets its keys, and nobody can read in it until you unlock it, also after
a restart and if its passphrase is saved. A folder of this computer that shows it is unmounted first.
With --anyway, programs lose access to that folder and transfers wait until you unlock the vault.
Copies opened with edit or open stay readable on this computer. Finish with them first, even with --anyway.
List them with filebridge edits and close each with filebridge edits stop ID. If the copy of a closed one could not be
deleted yet, the vault is only locked with --anyway.`,
		Example: `  filebridge lock Photos`,
		Args:    usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, c, err := a.vaultOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			err = a.show(cmd.Context(), http.MethodPost, connectionPath(id, "/lock"), wire.Lock{Anyway: anyway}, nil)
			if err == nil {
				a.done(fmt.Sprintf("“%s” is locked. Unlock it with: %s", c.Label, a.command(howToUnlock(c)...)))
			} else if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeInUse && !anyway && (e.Details == nil || e.Details.Field != "anyway") {
				say(a.errOut, "To lock it all the same, use: %s\n", a.command("lock", "--anyway", id))
			}
			return err
		},
	}
	c.Flags().BoolVar(&anyway, "anyway", false, "also during transfers or while programs use a mounted folder")
	return c
}

// vaultOf returns the connection that somebody has named, if it is a vault.
func (a *app) vaultOf(ctx context.Context, name string) (id string, c wire.Connection, err error) {
	if id, err = a.idOf(ctx, name); err != nil {
		return id, c, err
	}
	a.about = id
	if _, err = a.call(ctx, http.MethodGet, connectionPath(id, ""), nil, &c); err == nil && c.Vault == nil {
		err = usageError{fmt.Errorf("“%s” is no vault of Cryptomator, so it cannot be locked or unlocked", c.Label)}
	}
	return id, c, err
}

// sayHowToUnlock is for an error that says that a vault is locked, or that its saved passphrase is wrong.
func (a *app) sayHowToUnlock(ctx context.Context, id string) (isVault bool) {
	var c wire.Connection
	if id == "" {
		return false
	}
	if _, err := a.call(ctx, http.MethodGet, connectionPath(id, ""), nil, &c); err != nil || c.Vault == nil {
		return false
	}
	say(a.errOut, "To unlock \"%s\", use: %s\n", c.Label, a.command(howToUnlock(c)...))
	return true
}

// howToUnlock are the arguments with which the passphrase stays where it is: saved or not, as somebody has wanted it.
func howToUnlock(c wire.Connection) []string {
	if c.Vault.Remembered {
		return []string{"unlock", c.ID}
	}
	return []string{"unlock", "--no-save", c.ID}
}
