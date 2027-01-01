package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/engine"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	filenames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands for vaults of Cryptomator.

const passphrase = "passphrase" // what people are asked for; the option is called password

func noSaveFlag(c *cobra.Command, noSave *bool) {
	c.Flags().BoolVar(noSave, "no-save", false, "do not save the passphrase of a vault of Cryptomator: type it after each start of filebridge")
}

func backupFlag(c *cobra.Command, backup *string) {
	c.Flags().StringVar(backup, "backup", "", "back up the key files of a Cryptomator vault in this new ZIP `file`")
}

// addVault opens a vault unless somebody has explicitly asked for a new one.
func (a *app) addVault(ctx context.Context, e encrypting, label string, canAsk bool) error {
	switch {
	case e.readable:
		return usageError{errors.New("this folder is a vault of Cryptomator, and the names in it stay encrypted; leave out --readable-names")}
	case e.sheet != "":
		return usageError{errors.New("this folder is a vault of Cryptomator, and filebridge has no recovery sheet for one; leave out --sheet")}
	case len(e.secrets) > 1:
		return usageError{errors.New("this folder is a vault of Cryptomator, which has only one passphrase; leave out --secret " + password2)}
	}
	backup, err := a.newVaultBackup(ctx, e.backup, "", e.at)
	if err != nil {
		return err
	}
	defer backup.giveUp()
	if e.newVault {
		a.sayHere("Save a passphrase of at least 12 characters in your password manager before you enter it. Without it, even the key backup cannot open the vault.\n")
	} else {
		a.sayHere("This folder is a vault of Cryptomator. Its passphrase opens it.\n")
	}
	n := wire.NewConnection{Label: label, Type: policy.Vault, NewVault: e.newVault, Remember: new(!e.noSave), BuildsOn: []wire.Reference{{Connection: e.at.Connection, Path: e.at.Path}}}
	for {
		typed, err := a.askSecret(ctx, passphrase)
		if err != nil {
			return err
		}
		if e.newVault {
			if utf8.RuneCountInString(typed) < 12 {
				return usageError{errors.New("the passphrase for a new vault needs at least 12 characters")}
			}
			if err := a.typeAgain(ctx, passphrase, typed, "no vault was made"); err != nil {
				return err
			}
		}
		n.Options = map[string]string{password: typed}
		var made wire.Created
		_, err = a.call(ctx, http.MethodPost, "/v1/connections", n, &made)
		if !e.newVault && wire.CodeOf(err) == wire.CodeWrongPassword && canAsk {
			say(a.errOut, "This is not its passphrase. Nothing was changed. Try again, or give up with Ctrl+C.\n")
			continue
		}
		if err != nil {
			if e.newVault {
				a.interruptedVault(ctx, err)
			}
			return err
		}
		again := a.command("connections", "recovery", made.ID, "--backup", "FILE.zip")
		if backup != nil {
			if err := backup.saveVault(made.Recovery); err != nil {
				say(a.errOut, "The vault was created, but the key backup failed. Try again with: %s\n", again)
				return err
			}
		}
		if a.json {
			return a.encode(made.Connection) // the answer can also hold the protected key files
		}
		say(a.out, "Added %s (%s). See what is in it with: %s\n", made.ID, made.Label, a.command("ls", made.ID+":"))
		if backup != nil {
			a.sayBackup(backup)
		} else if e.newVault {
			say(a.out, "Back up the key files with: %s\n", again)
		}
		if e.noSave {
			say(a.out, "Its passphrase is not saved. After the next start of filebridge, unlock it with: %s\n", a.command("unlock", "--no-save", made.ID))
		}
		return nil
	}
}

// interruptedVault points to the saved connection. Never suggest a second creation in a folder that
// the first request could have written to. Other errors can name a server on the way to that folder.
func (a *app) interruptedVault(ctx context.Context, err error) {
	if !errors.As(err, new(*wire.Error)) {
		say(a.errOut, "Check for a pending vault with: %s\n", a.command("connections"))
		return
	}
	id := onTheWay(err)
	if id == "" {
		return
	}
	var c wire.Connection
	if _, err := a.call(ctx, http.MethodGet, connectionPath(id, ""), nil, &c); err == nil && c.Vault != nil && c.Vault.Pending {
		say(a.errOut, "To finish creating the vault, use: %s\n", a.command(howToUnlock(c)...))
	}
}

// newVaultBackup checks the destination before the first write. A file in a volume of the vault would need
// the very keys that it backs up. The engine also has folders that it can empty at the next start.
func (a *app) newVaultBackup(ctx context.Context, name, id string, at wire.Location) (*sheetFile, error) {
	if name == "" {
		return nil, nil
	}
	path, err := absolute(name)
	if err != nil {
		return nil, err
	}
	dirs, err := a.engineDirs(ctx)
	if err != nil {
		return nil, err
	}
	if err := engine.CheckOutside(dirs, path); err != nil {
		return nil, usageError{err}
	}
	parent, err := filenames.RealPath(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	path = filepath.Join(parent, filepath.Base(path))
	if err := a.recoveryOutside(ctx, path, "key backup", id, at); err != nil {
		return nil, err
	}
	file, err := newRecoveryFile(path, "key backup")
	if err != nil {
		return nil, err
	}
	if !home.IsClosed(path) {
		file.giveUp()
		return nil, errors.New("cannot keep the key backup private here. Choose another place for it")
	}
	return file, nil
}

func (file *sheetFile) saveVault(r *wire.Recovery) error {
	if r == nil || len(r.VaultBackup) == 0 {
		return errors.New("the engine has not sent a key backup")
	}
	if !file.stillHere() || !home.IsClosed(file.Name()) {
		return errors.New("the file for the key backup or its permissions changed while filebridge was waiting")
	}
	return file.save(string(r.VaultBackup))
}

func (a *app) sayBackup(file *sheetFile) {
	a.done("The key files are in " + file.Name() + ". Keep this backup separate from the vault. You still need the passphrase.")
}

func (a *app) recoverVault(ctx context.Context, c wire.Connection, name string) error {
	if c.Vault == nil && c.Type != policy.Vault {
		return usageError{errors.New("--backup is only for a Cryptomator vault")}
	}
	if name == "" {
		return usageError{errors.New("for a Cryptomator vault use --backup FILE.zip")}
	}
	if c.Vault != nil && c.Vault.Pending {
		return usageError{fmt.Errorf("finish creating the vault before backing up the keys. Use: %s", a.command(howToUnlock(c)...))}
	}
	if len(c.BuildsOn) != 1 {
		return errors.New("cannot tell where the vault is")
	}
	base := c.BuildsOn[0]
	file, err := a.newVaultBackup(ctx, name, c.ID, wire.Location{Connection: base.Connection, Path: base.Path})
	if err != nil {
		return err
	}
	defer file.giveUp()
	var r wire.Recovery
	if _, err := a.call(ctx, http.MethodPost, connectionPath(c.ID, "/recovery"), nil, &r); err != nil {
		return err
	}
	if err := file.saveVault(&r); err != nil {
		return err
	}
	a.sayBackup(file)
	return nil
}

func (a *app) unlockCommand() *cobra.Command {
	var noSave, finishNew bool
	c := &cobra.Command{
		Use:   "unlock ID",
		Short: "Unlock a vault of Cryptomator with its passphrase",
		Long: `Unlock a vault of Cryptomator that is a connection already. Everything that has waited for it goes on. The
passphrase is asked for, or is a line of standard input. It is saved, unless you say --no-save. "filebridge
encrypt ID:PATH" opens a vault for the first time.

If making a vault was interrupted, "filebridge connections" shows it as pending. Use --finish-new with the
original passphrase to let filebridge write the missing files and finish making that vault.`,
		Example: `  filebridge unlock Photos
  filebridge unlock Photos --finish-new`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, c, err := a.vaultOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if c.Vault.Pending && !finishNew {
				return usageError{fmt.Errorf("this vault is unfinished. To finish making it, use: %s", a.command(howToUnlock(c)...))}
			}
			if !c.Vault.Pending && finishNew {
				return usageError{errors.New("only a pending vault needs --finish-new. Leave it out to unlock this one")}
			}
			for {
				typed, err := a.askSecret(cmd.Context(), passphrase)
				if err != nil {
					return err
				}
				err = a.show(cmd.Context(), http.MethodPost, connectionPath(id, "/unlock"), wire.Unlock{Password: typed, Remember: !noSave, FinishNew: finishNew}, nil)
				if wire.CodeOf(err) == wire.CodeWrongPassword && a.atTerminal() && !a.json {
					say(a.errOut, "This is not its passphrase. Try again, or give up with Ctrl+C.\n")
					continue
				}
				if err == nil {
					a.done(fmt.Sprintf("“%s” is unlocked.", c.Label))
					if finishNew {
						a.done("Back up the key files with: " + a.command("connections", "recovery", id, "--backup", "FILE.zip"))
					}
				}
				return err
			}
		},
	}
	noSaveFlag(c, &noSave)
	c.Flags().BoolVar(&finishNew, "finish-new", false, "finish creating a pending vault with its original passphrase")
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
	args := []string{"unlock"}
	if c.Vault.Pending {
		args = append(args, "--finish-new")
	}
	if !c.Vault.Remembered {
		args = append(args, "--no-save")
	}
	return append(args, c.ID)
}
