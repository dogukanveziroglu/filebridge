package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	filenames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/visible"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands for encrypted folders. Whoever loses the password of one loses its files, so a new one is on paper or in a file
// before the command ends.

const (
	encrypted = "crypt" // the type of such a connection
	password  = "password"
	password2 = "password2"
)

// encrypting are the arguments of "filebridge encrypt".
type encrypting struct {
	at                   wire.Location
	label, sheet, backup string
	readable, yes        bool
	noSave               bool // the passphrase of a vault of Cryptomator
	newVault             bool
	secrets              []string
}

func (a *app) encryptCommand() *cobra.Command {
	var e encrypting
	c := &cobra.Command{
		Use:   "encrypt ID:PATH",
		Short: "Make an encrypted folder, or open one with its password",
		Long: `Make an encrypted folder on a server or on this computer. Other programs see only noise in it. The place is
written as for "filebridge cp". The folder is made if it is missing, but not the one above it. A folder that is
there has to be empty.

filebridge makes a password that nobody can guess, and shows it once. Write it down or save it in your password
manager: without it, nobody can read the files again. With --sheet, it goes into a file, a recovery sheet with
which the program rclone can read the folder too. "filebridge connections recovery" shows it again as long as the
connection is there. To choose the password yourself, use --secret password. Whoever has the files can try
passwords as long as they like, so a short or common one will be found.

If the folder has encrypted files already, also of rclone, the command asks for their password and shows what it
opens before it adds the connection. With a wrong one, nothing is written. If there is a second password, add
--secret password2.

If the folder is a vault of Cryptomator, the command asks for its passphrase and adds it as a connection.
"filebridge lock" and "filebridge unlock" close and open it again.

With --new-vault, filebridge makes a Cryptomator vault in an existing empty folder. Choose a passphrase of at
least 12 characters and save it before you type it. With --backup, a new ZIP file gets a copy of the key files.
Keep it separate from the vault. You still need the passphrase. You can make this backup later with
"filebridge connections recovery ID --backup FILE.zip". The vault always encrypts names and has no recovery sheet.

The new connection has an ID of its own. Copy files into it like into any other one: what you copy to the folder
below it would stay as it is.

The server still sees how many files there are, how large they are, and when they change. With --readable-names it
sees their names too, and names can be longer.

Without a terminal and with --json, nobody is asked. Then a new folder needs --sheet or --secret password, and one
with files needs --secret password and --yes. For --new-vault use --secret password. Each secret is a line of
standard input, in the same order. For a Cryptomator vault, --json shows only the connection.`,
		Example: `  filebridge encrypt c_abcdefghijkl:backup/vault
  filebridge encrypt NAS:Photos --new-vault --backup ~/photos.zip
  filebridge encrypt c_abcdefghijkl:backup/vault --label Vault --sheet ~/vault.txt
  filebridge encrypt ~/Documents/private --secret password`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var err error
			if e.at, err = a.parseTarget(cmd.Context(), args[0]); err != nil {
				return err
			}
			if err := checkRecoveryFlags(cmd); err != nil {
				return err
			}
			if e.backup != "" && !e.newVault {
				return usageError{errors.New("--backup goes with --new-vault. For an existing vault use filebridge connections recovery ID --backup FILE.zip")}
			}
			if e.newVault && (e.sheet != "" || e.readable) {
				return usageError{errors.New("a Cryptomator vault encrypts names and has no recovery sheet. Leave out --sheet and --readable-names")}
			}
			if e.newVault && (len(e.secrets) > 1 || slices.Contains(e.secrets, password2)) {
				return usageError{errors.New("a Cryptomator vault takes one passphrase. Use only --secret password")}
			}
			for _, name := range e.secrets {
				if name != password && name != password2 {
					return usageError{fmt.Errorf("--secret can be %s or %s here", password, password2)}
				}
			}
			if slices.Contains(e.secrets, password2) && !slices.Contains(e.secrets, password) {
				return usageError{fmt.Errorf("--secret %s goes only together with --secret %s", password2, password)}
			}
			return a.encrypt(cmd.Context(), e)
		},
	}
	c.Flags().StringVar(&e.label, "label", "", "the `name` shown to people (default: that of the folder)")
	c.Flags().BoolVar(&e.readable, "readable-names", false, "encrypt only what is in the files; the server sees their names")
	c.Flags().StringArrayVar(&e.secrets, "secret", nil, "ask for the `password`, or for password2 of a folder that has a second one; can be repeated")
	c.Flags().StringVar(&e.sheet, "sheet", "", "write the recovery sheet to this new `file`")
	c.Flags().BoolVar(&e.newVault, "new-vault", false, "make a new Cryptomator vault in an existing empty folder")
	backupFlag(c, &e.backup)
	noSaveFlag(c, &e.noSave)
	yesFlag(c, &e.yes)
	return c
}

func (a *app) encrypt(ctx context.Context, e encrypting) error {
	a.about = e.at.Connection
	canAsk, isTyped := a.atTerminal() && !a.json, len(e.secrets) > 0
	if !canAsk && !isTyped && e.sheet == "" {
		if e.newVault {
			return usageError{errors.New("without a terminal or with --json, add --secret password and give the new passphrase on standard input")}
		}
		return usageError{errors.New("nobody would see the password of a new folder; without a terminal or with --json, add --sheet FILE or --secret password")}
	}
	label, err := a.labelFor(ctx, e)
	if err != nil {
		return err
	}
	file, err := newSheet(e.sheet)
	if err != nil {
		return err
	}
	defer file.giveUp()
	if err := a.isOutside(ctx, file, "", e.at); err != nil {
		return err
	}
	look, err := a.lookAt(ctx, e.at, "", "", nil)
	if e.newVault {
		if err != nil {
			return err
		}
		if look.State != wire.LookEmpty || look.Entries != 0 || look.Ours || look.Inside != "" {
			return usageError{errors.New("--new-vault needs an existing empty folder. To open an existing vault, leave out --new-vault")}
		}
		return a.addVault(ctx, e, label, canAsk)
	}
	// An FTP server never says that something is missing. If the name is taken all the same, the engine makes nothing.
	if isUnclear := wire.CodeOf(err) == wire.CodeRemoteError; isUnclear || err == nil && look.State == wire.LookMissing {
		// The one above it has to be there: a mistake in the path must not make folders.
		_, failed := a.call(ctx, http.MethodPost, connectionPath(e.at.Connection, "/folders"), wire.NewFolder{Path: e.at.Path}, nil)
		switch {
		case !isUnclear:
			err = failed
		case failed == nil: // the server can have had it before, or not show it now
			look, err = a.lookAt(ctx, e.at, "", "", nil)
		}
		if err == nil && (look.State == wire.LookMissing || look.State == wire.LookEmpty) {
			a.sayHere("Made the folder %s.\n", printPlace(e.at))
		}
	}
	if err != nil {
		return err
	}
	if look.State == wire.LookVault {
		return a.addVault(ctx, e, label, canAsk)
	}
	if e.noSave {
		return usageError{errors.New("--no-save is only for a vault of Cryptomator, and this folder is none")}
	}
	n := wire.NewConnection{Label: label, Type: encrypted, Options: map[string]string{}, BuildsOn: []wire.Reference{{Connection: e.at.Connection, Path: e.at.Path}}}
	isNew := look.State != wire.LookEncrypted && look.State != wire.LookUnknown
	switch {
	case isNew && !isTyped:
		n.MakePassword = true
	case isNew && (look.State == wire.LookPlain || look.Ours): // it can be none, and the engine says why; nobody has to type for that
		n.Options[password] = "-" // which is too short, if the folder is empty by now
	case isNew:
		if n.Options, err = a.typeNewPassword(ctx, e.secrets); err != nil {
			return err
		}
	case e.readable && look.State == wire.LookEncrypted:
		return errNamesStay
	default:
		if n.Options, err = a.openWithPassword(ctx, e, look.State, canAsk); err != nil {
			return err
		}
	}
	if isNew && e.readable {
		n.Options["filename_encryption"] = "off"
	}
	return a.addEncrypted(ctx, n, file, canAsk)
}

// labelFor returns the name of the new connection. One that the engine would refuse is a mistake before a folder is made for it, which would
// stay at the server alone.
func (a *app) labelFor(ctx context.Context, e encrypting) (string, error) {
	label := cmp.Or(e.label, nameOf(e.at))
	if label == "" {
		label = a.labelOf(ctx, e.at.Connection) + ", encrypted"
	}
	clean, err := connection.CleanLabel(label)
	if refused, ok := errors.AsType[*wire.Error](err); ok {
		if e.label == "" {
			return "", usageError{fmt.Errorf("the connection would be called %q, but %s; choose another name with --label", label, refused.Message)}
		}
		return "", usageError{fmt.Errorf("--label: %s", refused.Message)}
	}
	return clean, err
}

var errNamesStay = usageError{errors.New("there are encrypted files in this folder already, and their names stay as they are; leave out --readable-names")}

// sayHere tells people at a terminal how it goes.
func (a *app) sayHere(format string, args ...any) {
	if !a.json {
		say(a.errOut, format, args...)
	}
}

// lookAt asks the engine what is in a folder, and whether passwords open it.
func (a *app) lookAt(ctx context.Context, at wire.Location, first, second string, settings map[string]string) (look wire.Look, err error) {
	n := wire.NewLook{Connection: at.Connection, Path: at.Path, Password: first, Password2: second, Options: settings}
	err = a.withTrust(ctx, func() error {
		_, err := a.call(ctx, http.MethodPost, "/v1/encryption/look", n, &look)
		return err
	})
	return look, err
}

// typeNewPassword reads the passwords for a new folder. At a terminal nobody sees what they type, so they type it twice.
func (a *app) typeNewPassword(ctx context.Context, names []string) (map[string]string, error) {
	typed := map[string]string{}
	for _, name := range names {
		value, err := a.askSecret(ctx, name)
		if err != nil {
			return nil, err
		}
		if err := a.typeAgain(ctx, name, value, "nothing was encrypted"); err != nil {
			return nil, err
		}
		typed[name] = value
	}
	return typed, nil
}

// typeAgain lets somebody at a terminal type a password once more, because nobody sees it there. no says what comes of two different ones.
func (a *app) typeAgain(ctx context.Context, name, value, no string) error {
	if !a.atTerminal() {
		return nil
	}
	again, err := a.readSecret(ctx, name+" once more")
	if err == nil && again != value {
		return errors.New("these are two different passwords, so " + no)
	}
	return err
}

// openWithPassword asks for the password of a folder with files in it until one fits, and shows what it opens. It returns the options of the
// connection.
func (a *app) openWithPassword(ctx context.Context, e encrypting, state wire.LookState, canAsk bool) (map[string]string, error) {
	what := "there are encrypted files in this folder already"
	if state == wire.LookUnknown {
		what = "nothing that filebridge could read in this folder is encrypted, but it has not seen everything. A new encrypted folder has to be empty, so for your own files make one beside it, and move them there. If somebody has encrypted this one"
	}
	if !canAsk && (len(e.secrets) == 0 || !e.yes) {
		return nil, usageError{errors.New(what + "; without a terminal or with --json, add --secret password and --yes")}
	}
	if state == wire.LookUnknown {
		a.sayHere("Nothing that filebridge could read in this folder is encrypted, but it has not seen everything.\n" +
			"To encrypt your own files, give up with Ctrl+C, make a new encrypted folder beside it, and move them there.\n" +
			"If somebody has encrypted this folder already, its password opens it.\n")
	} else {
		a.sayHere("There are encrypted files in this folder already. Their password opens it.\n")
	}
	for {
		typed, names := map[string]string{}, e.secrets
		if len(names) == 0 {
			names = []string{password}
		}
		for _, name := range names {
			var err error
			if typed[name], err = a.askSecret(ctx, name); err != nil {
				return nil, err
			}
		}
		look, err := a.lookAt(ctx, e.at, typed[password], typed[password2], nil)
		if err != nil {
			return nil, err
		}
		if look.State == wire.LookWrong && canAsk && typed[password2] == "" {
			say(a.errOut, "This is not its password, or there is a second one. Nothing was changed.\n")
			if typed[password2], err = a.readSecret(ctx, password2+" (Enter if there is none)"); err != nil {
				return nil, err
			}
			if typed[password2] == "" {
				continue
			}
			if look, err = a.lookAt(ctx, e.at, typed[password], typed[password2], nil); err != nil {
				return nil, err
			}
		}
		switch {
		case look.State == wire.LookWrong && canAsk:
			say(a.errOut, "This opens nothing there. Nothing was changed. Try again, or give up with Ctrl+C.\n")
			continue
		case !slices.Contains([]wire.LookState{wire.LookFits, wire.LookUnknown, wire.LookEmpty}, look.State), look.Inside != "", look.State == wire.LookEmpty && look.Ours:
			return typed, nil // the engine refuses it, and says why
		case e.readable && look.State == wire.LookFits:
			return nil, errNamesStay
		case e.readable && look.State == wire.LookUnknown:
			return nil, usageError{errors.New("filebridge has not seen everything in this folder, so it can have encrypted files, whose names stay as they are; for readable names, make a new folder beside it")}
		}
		a.sayWhatOpens(look)
		if look.State != wire.LookFits { // nothing has said that it is right
			for _, name := range slices.Sorted(maps.Keys(typed)) {
				if err := a.typeAgain(ctx, name, typed[name], "nothing was added"); err != nil {
					return nil, err
				}
			}
		}
		if err := a.askSettings(ctx, look, e.yes, canAsk); err != nil {
			return nil, err
		}
		if !e.yes {
			say(a.errOut, "Add this folder to the connections? [y/N] ")
			if err := a.agrees(ctx, "nothing was added"); err != nil {
				return nil, err
			}
		}
		if maps.Copy(typed, look.Options); e.readable { // and new, as the look has said
			typed["filename_encryption"] = "off"
		}
		return typed, nil
	}
}

// sayWhatOpens says what a look with a password has found.
func (a *app) sayWhatOpens(look wire.Look) {
	switch opened := look.Entries - look.Foreign; {
	case look.State == wire.LookEmpty:
		a.sayHere("There is no file in this folder, so this becomes the password of a new encrypted one.\n")
		return // everything there is an empty folder, and that needs no word
	case look.State == wire.LookUnknown:
		a.sayHere("Nothing that could be read there so far shows whether this password is right. filebridge looks further before it writes anything.\n")
	case len(look.Names) == 0:
		a.sayHere("It fits.\n")
	default:
		a.sayHere("It fits: %s, such as “%s”.\n", count(opened, "name opens", "names open"), look.Names[0].Shown)
	}
	if look.Foreign > 0 {
		a.sayHere("%s with it, such as “%s”. They stay as they are.\n", count(look.Foreign, "thing there is not encrypted", "things there are not encrypted"), look.First)
	}
}

// askSettings asks for what the folder does not tell about how its names are written. look.Options has what is likely, and gets the answers.
func (a *app) askSettings(ctx context.Context, look wire.Look, yes, canAsk bool) error {
	for _, name := range look.Unsure {
		likely, question, no := look.Options[name], "", ""
		switch name {
		case "filename_encryption":
			likely, question, no = cmp.Or(likely, "standard"), "The folder does not say whether the names of files are encrypted. Are they?", "off"
		case "directory_name_encryption":
			likely, question, no = cmp.Or(likely, "true"), "The folder does not say whether the names of folders are encrypted. Are they?", "false"
		case "suffix":
			question, no = fmt.Sprintf("Names there end with “%s”. Has the encryption added that?", likely), "none"
		}
		if question == "" || name == "directory_name_encryption" && look.Options["filename_encryption"] == "off" { // then they never are
			continue
		}
		if !yes && !canAsk {
			return usageError{errors.New("the folder does not say everything about its names; use a terminal, or add --yes to take what is likely")}
		}
		answer := "true"
		if !yes {
			s := setup{app: a}
			var err error
			if answer, err = s.askYesNo(ctx, question, "true"); err != nil {
				return err
			}
		}
		if look.Options[name] = likely; answer == "false" {
			look.Options[name] = no
		}
	}
	return nil
}

// addEncrypted saves the connection, and makes sure that somebody has a new password before the command ends.
func (a *app) addEncrypted(ctx context.Context, n wire.NewConnection, file *sheetFile, canAsk bool) error {
	var made wire.Created
	longer, cancel := outlive(ctx) // Ctrl+C must not take the only answer with the password away
	defer cancel()
	data, err := a.call(longer, http.MethodPost, "/v1/connections", n, &made)
	if err == nil && made.Recovery == nil {
		err = errors.New("the engine has not sent the password") // which no engine does that knows this route
	}
	if err != nil {
		if !errors.As(err, new(*wire.Error)) && !errors.Is(err, home.ErrNoEngine) { // only the answer is missing
			say(a.errOut, "The engine has not answered. See if it has added the folder with: %s\nIts password is shown by: %s\n",
				a.command("connections"), a.command("connections", "recovery", "ID"))
		}
		return err
	}
	again := a.command("connections", "recovery", made.ID)
	if err := file.save(made.Recovery.Sheet); err != nil {
		say(a.errOut, "The folder was added, but its recovery sheet could not be written. Show it with: %s\n", again)
		return err
	}
	a.sayWhoReads(file)
	if a.json {
		_, err := fmt.Fprintf(a.out, "%s\n", data)
		return err
	}
	say(a.out, "Added %s (%s). Copy files into it with: %s\n", made.ID, made.Label, a.command("cp", "FILE...", made.ID+":"))
	if file != nil {
		say(a.out, "Its recovery sheet is in %s. Whoever has it can read the files. Print it or put it in a safe place, and not only on this computer.\n", file.Name())
	}
	if !n.MakePassword || !canAsk {
		return nil
	}
	return a.showNewPassword(ctx, made.Recovery.Password, again)
}

// showNewPassword shows a password that filebridge has made, and asks for its end, so that nobody only presses Enter. again is the command
// that shows it once more.
func (a *app) showNewPassword(ctx context.Context, made, again string) error {
	say(a.errOut, "\nThis is the only key to this folder:\n\n    %s\n\n", made)
	say(a.errOut, "Write it down or save it in your password manager now. Without it, nobody can read the files again,\nalso not filebridge on another computer.\n\n")
	last := made[strings.LastIndex(made, "-")+1:]
	for {
		say(a.errOut, "Once you have it, type its last group: ")
		reply, err := a.readLine(ctx)
		if err != nil {
			say(a.errOut, "\nThe folder is there all the same. Show its password again with: %s\n", again)
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if strings.EqualFold(strings.TrimSpace(reply), last) {
			say(a.errOut, "As long as filebridge has this connection, this shows the password again: %s\n", again)
			return nil
		}
		say(a.errOut, "That is not its last group.\n")
	}
}

func (a *app) connectionsRecoveryCommand() *cobra.Command {
	var sheet, backup string
	c := &cobra.Command{
		Use:   "recovery ID",
		Short: "Show a recovery sheet or back up the key files of a Cryptomator vault",
		Long: `Show the recovery sheet of an encrypted folder: its password, and what the program rclone needs to read the files
without filebridge. Whoever has this and the files can read them. With --sheet, it goes into a new file, which only
you can read.

For a Cryptomator vault, use --backup to save its key files in a new ZIP file. Keep that file separate from the
vault. The ZIP contains no data files or passphrase. Anyone with the key files and the matching passphrase can
read a copy of the vault.`,
		Example: `  filebridge connections recovery Vault --sheet ~/vault.txt
  filebridge connections recovery Photos --backup ~/photos.zip`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkRecoveryFlags(cmd); err != nil {
				return err
			}
			id, err := a.idOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			var c wire.Connection
			if _, err := a.call(cmd.Context(), http.MethodGet, connectionPath(id, ""), nil, &c); err != nil {
				return err
			}
			if c.Vault != nil || c.Type == policy.Vault || backup != "" {
				return a.recoverVault(cmd.Context(), c, backup)
			}
			file, err := newSheet(sheet)
			if err != nil {
				return err
			}
			defer file.giveUp()
			if len(c.BuildsOn) == 1 {
				if err := a.isOutside(cmd.Context(), file, id, wire.Location{Connection: c.BuildsOn[0].Connection, Path: c.BuildsOn[0].Path}); err != nil {
					return err
				}
			}
			var r wire.Recovery
			data, err := a.call(cmd.Context(), http.MethodPost, connectionPath(id, "/recovery"), nil, &r)
			if err == nil && len(r.VaultBackup) != 0 {
				return usageError{errors.New("for a Cryptomator vault use --backup FILE.zip")}
			}
			if err == nil && r.Sheet == "" && file != nil {
				err = errors.New("rclone cannot write down the name of this folder, so there is no sheet; leave out --sheet to see the password")
			}
			if err != nil {
				return err
			}
			switch {
			case file != nil:
				if err := file.save(r.Sheet); err != nil {
					return err
				}
				a.done("The recovery sheet is in " + file.Name() + ". Whoever has it can read the files.")
				a.sayWhoReads(file)
			case a.json:
				_, err = fmt.Fprintf(a.out, "%s\n", data)
			case r.Sheet == "":
				say(a.out, "Password:         %s\n", r.Password)
				if r.Password2 != "" {
					say(a.out, "Second password:  %s\n", r.Password2)
				}
				say(a.errOut, "There is no recovery sheet, because rclone cannot write down the name of this folder.\n")
			default:
				err = a.showSheet(r.Sheet)
			}
			return err
		},
	}
	c.Flags().StringVar(&sheet, "sheet", "", "write it to this new `file` in place of the screen")
	backupFlag(c, &backup)
	return c
}

// showSheet prints a sheet. In a file, each sign has to stay as it is, or rclone does not find the folder. On a screen, some could do harm.
func (a *app) showSheet(sheet string) error {
	if f, ok := a.out.(*os.File); !ok || !term.IsTerminal(int(f.Fd())) {
		_, err := io.WriteString(a.out, sheet)
		return err
	}
	sayLines(a.out, "", sheet)
	if strings.ContainsFunc(sheet, func(r rune) bool { return r != '\n' && visible.IsHidden(0, r) }) {
		say(a.errOut, "Some signs in it cannot be shown as they are. For a sheet with which rclone finds the folder, add: --sheet FILE\n")
	}
	return nil
}

// sheetFile holds a recovery sheet or a backup of the key files. It is made before there is a password,
// so that a mistake in its name comes in time. nil means that nobody has asked for one.
type sheetFile struct {
	*os.File
	isSaved bool
}

// checkRecoveryFlags refuses an empty name, as from a variable that is not set.
func checkRecoveryFlags(c *cobra.Command) error {
	for _, flag := range []string{"sheet", "backup"} {
		if name := c.Flags().Lookup(flag); name.Changed && name.Value.String() == "" {
			return usageError{fmt.Errorf("the name of the file for --%s is empty", flag)}
		}
	}
	if c.Flags().Changed("sheet") && c.Flags().Changed("backup") {
		return usageError{errors.New("choose --sheet for an encrypted folder or --backup for a Cryptomator vault")}
	}
	if c.Flags().Lookup("backup").Value.String() == "-" {
		return usageError{errors.New("--backup needs the name of a new ZIP file")}
	}
	return nil
}

func newSheet(name string) (*sheetFile, error) {
	if name == "" {
		return nil, nil
	}
	path, err := absolute(name)
	if err != nil {
		return nil, err
	}
	return newRecoveryFile(path, "recovery sheet")
}

func newRecoveryFile(path, what string) (*sheetFile, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil, usageError{fmt.Errorf("%q exists already, and a %s replaces nothing; choose another name", path, what)}
	}
	if err != nil {
		return nil, fmt.Errorf("cannot make the file for the %s: %w", what, err)
	}
	return &sheetFile{File: file}, nil
}

func (f *sheetFile) save(sheet string) error {
	if f == nil {
		return nil
	}
	_, err := f.WriteString(sheet)
	if err = errors.Join(err, f.Sync()); err != nil {
		return err
	}
	f.isSaved = true
	return f.Close()
}

// sayWhoReads warns about a sheet that others can read. A stick is a good place for one, and keeps no permissions.
func (a *app) sayWhoReads(file *sheetFile) {
	if file == nil || runtime.GOOS == "windows" { // where a mode says nothing
		return
	}
	if info, err := os.Stat(file.Name()); err == nil && info.Mode().Perm()&0o044 != 0 {
		say(a.errOut, "NOTICE: The disk with the recovery sheet keeps no permissions, so other users of this computer can read it as long as that disk is connected.\n")
	}
}

// stillHere checks that the name still belongs to our file. Somebody can have moved it while the command
// was waiting for a passphrase or the engine.
func (f *sheetFile) stillHere() bool {
	made, err := f.Stat()
	if err != nil {
		return false
	}
	now, err := os.Lstat(f.Name())
	return err == nil && os.SameFile(made, now)
}

// giveUp deletes a file into which nothing was saved.
func (f *sheetFile) giveUp() {
	if f != nil && !f.isSaved {
		ours := f.stillHere()
		_ = f.Close()
		if ours {
			_ = os.Remove(f.Name())
		}
	}
}

// isOutside refuses a sheet that would be in the encrypted folder at a place. There, everybody at the server could read it. And in a volume
// that leads into the encrypted folder, only who has the password already could. id is that of the connection, if there is one.
func (a *app) isOutside(ctx context.Context, file *sheetFile, id string, at wire.Location) error {
	if file == nil {
		return nil
	}
	return a.recoveryOutside(ctx, realPath(file.Name()), "recovery sheet", id, at)
}

func (a *app) recoveryOutside(ctx context.Context, name, what, id string, at wire.Location) error {
	all, err := a.saved(ctx)
	if err != nil {
		return err
	}
	sheets, folders := []wire.Location{here(name)}, stepsOf(all, at, false, 0)
	if id != "" {
		folders = append(folders, wire.Location{Connection: id})
	}
	var volumes []wire.Volume
	if _, err := a.call(ctx, http.MethodGet, "/v1/volumes", nil, &volumes); err != nil {
		return err
	}
	for _, v := range volumes {
		if inside, err := filepath.Rel(realPath(v.Place), name); err == nil && filepath.IsLocal(inside) {
			sheets = append(sheets, stepsOf(all, below(v.Connection, v.Path, toEngine(filepath.ToSlash(inside))), true, 0)...)
		}
	}
	key := func(path string) string { return filenames.Key(path+"/", true) } // a disk can take names for the same that differ only in case
	for _, folder := range folders {
		if slices.ContainsFunc(sheets, func(sheet wire.Location) bool {
			return sheet.Connection == folder.Connection && (folder.Path == "" || strings.HasPrefix(key(sheet.Path), key(folder.Path)))
		}) {
			return usageError{fmt.Errorf("this would lock the %s up in the folder that it opens; choose another place for it", what)}
		}
	}
	return nil
}

// stepsOf returns a place, and where that is in the connections below, down to servers and to this computer. An encrypted folder writes the
// names in it in another way, so the way of what is in one ends there, or with isPast goes on with the whole folder below. So does the way of a file
// that is stored under another name.
func stepsOf(all []wire.Connection, at wire.Location, isPast bool, depth int) []wire.Location {
	if at.Connection == wire.LocalID {
		return []wire.Location{here(realPath(printPlace(at)))}
	}
	steps := []wire.Location{at}
	i := slices.IndexFunc(all, func(c wire.Connection) bool { return c.ID == at.Connection })
	if i < 0 || depth > lens.Most || (all[i].Type == encrypted || all[i].Type == policy.Vault) && !isPast {
		return steps
	}
	if all[i].Type == "local" {
		root := filepath.FromSlash(all[i].Root)
		if root != "" && root == filepath.VolumeName(root) {
			root += string(filepath.Separator) // for the engine, D: is the whole drive
		}
		if home, err := os.UserHomeDir(); err == nil && !filepath.IsAbs(root) {
			root = filepath.Join(home, root)
		}
		return append(steps, here(realPath(filepath.Join(root, filepath.FromSlash(toDisk(at.Path))))))
	}
	for _, base := range all[i].BuildsOn { // a union has a thing in any of them
		path := at.Path
		switch all[i].Type {
		case encrypted, policy.Vault:
			path = ""
		case "combine":
			name, rest, _ := strings.Cut(path, "/")
			if path != "" && name != base.Name {
				continue
			}
			path = rest
		case "compress", "chunker": // its files have other names there
			if isPast {
				path = path[:max(strings.LastIndex(path, "/"), 0)]
			}
		}
		steps = append(steps, stepsOf(all, below(base.Connection, base.Path, path), isPast, depth+1)...)
	}
	return steps
}

func below(connection, folder, path string) wire.Location {
	return wire.Location{Connection: connection, Path: strings.Trim(folder+"/"+path, "/")}
}

// here returns the place of a path of this computer.
func here(path string) wire.Location {
	return wire.Location{Connection: wire.LocalID, Path: toEngine(strings.Trim(filepath.ToSlash(filenames.Usual(path)), "/"))}
}

// realPath returns a path of this computer without the links on the way, if it leads somewhere.
func realPath(path string) string {
	if resolved, err := filenames.RealPath(path); err == nil {
		return resolved
	}
	return path
}
