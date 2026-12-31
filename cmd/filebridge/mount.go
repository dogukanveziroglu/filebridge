package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) mountCommand() *cobra.Command {
	var name string
	var atStart, write bool
	c := &cobra.Command{
		Use:   "mount ID[:PATH] [FOLDER]",
		Short: "Show a connection as a folder of this computer",
		Long: `Show a connection, or a folder of it, as a folder of this computer. Every program can then open and
search the files as if they were here. With --write, they can also save, rename and delete them.

FOLDER must be empty. If it does not exist, it is made. On a Mac it must not exist yet, because filebridge has
to make it itself. Without FOLDER, it is ~/filebridge/NAME, and NAME is that of the folder at the server or of
the connection.

Nothing is downloaded before a program reads it. So a program that goes through your whole home folder,
such as a backup, also reads everything at the server. Leave the folder out there by its name:
  rsync -a --exclude=/filebridge ~/ BACKUP/
  tar --exclude=./filebridge -C ~ -cf BACKUP.tar .
"rsync -x" and "tar --one-file-system" are not enough. A backup that runs as root cannot even look at the
folder while it is mounted, and one of your own cannot look into it while it is not. Both report an error then.

If the server does not answer, programs get an error after about 30 seconds, and the folder works again
as soon as the server does.

What a program saves is safe on this computer as soon as the program has closed the file, and it is sent a
moment later. If the server is away, it waits: "filebridge unsent" lists what is not there yet. The files for
an encrypted connection wait there without encryption. The version before it goes to the trash of the
connection, and so does what programs delete. If somebody else has changed the file meanwhile, both are kept,
and yours gets another name. A program that is killed while it saves leaves its file in that list, and not at
the server. At most 10 GiB can wait, and 1 GiB of the disk of this computer stays free: after that, programs
hear that no space is left on the device. Where filebridge cannot keep the old version of a file, such as in
object stores, programs can only read. --write=false ends that programs can save. On a Mac, programs can only
read so far, and --write is refused.

Programs see a symbolic link at the server as what it leads to, but they cannot delete what is behind a link to
a folder. WebDAV and a few other servers do not say what is a link. Look for links there before you let a
program delete a large folder.

While nothing is mounted, your programs cannot look into a folder that filebridge has made, so one that mirrors
it does not delete its copies. A folder that was there before is only empty then. Before a program mirrors
such a one, let it check: mountpoint -q FOLDER
A Mac shows the folder below the server again when the engine was killed. So filebridge takes no folder there
that was there before. To check all the same: mount | grep -qF " on FOLDER (" with the full path

With --at-start, the folder is there whenever the engine starts. --at-start=false ends that. With both, the
command also mounts it now.

The command asks the server once whether it lets you in and has the folder. If it does not let you in, the
exit code is 1, but the folder is there all the same. If it does not have the folder, nothing is made.`,
		Example: `  filebridge mount c_abcdefghijkl:
  filebridge mount c_abcdefghijkl:documents --write
  filebridge mount c_abcdefghijkl:photos/2026 ~/pictures-of-the-nas --at-start`,
		Args: usage(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := a.parseConnection(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			n := wire.NewVolume{Connection: at.Connection, Path: strings.TrimRight(at.Path, "/"), Name: name, ReadOnly: !write, AtStart: atStart}
			if len(args) == 2 {
				if n.Place, err = placeHere(args[1]); err != nil {
					return err
				}
			}
			return a.mount(cmd.Context(), n, cmd.Flags().Changed("write"), cmd.Flags().Changed("at-start"))
		},
	}
	c.Flags().StringVar(&name, "name", "", "the `name` of the folder in lists, and in ~/filebridge if you give no other place")
	c.Flags().BoolVar(&write, "write", false, "let programs also save, rename and delete files there")
	c.Flags().BoolVar(&atStart, "at-start", false, "mount it whenever the engine starts")
	return c
}

func (a *app) mountsCommand() *cobra.Command {
	list := func(cmd *cobra.Command, _ []string) error { return a.listVolumes(cmd.Context()) }
	c := &cobra.Command{
		Use:   "mounts",
		Short: "List the folders of this computer that show a connection, and remove one from the list",
		Args:  usage(cobra.NoArgs),
		RunE:  list,
	}
	c.AddCommand(
		&cobra.Command{Use: "list", Short: "List them all", Args: usage(cobra.NoArgs), RunE: list},
		&cobra.Command{
			Use:   "rm NAME",
			Short: "Remove a folder from the list; the files at the server are not touched",
			Long: `Remove a folder from the list, after "filebridge unmount". The files at the server and the connection
are not touched. If the engine has made the folder on this computer, it is deleted. It is empty.`,
			Args: usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				ctx := cmd.Context()
				v, err := a.volume(ctx, args[0])
				if err != nil {
					return err
				}
				if v.State == wire.VolumeOff {
					if err = a.sayKept(ctx, v, "folder"); err != nil {
						return err
					}
				}
				err = a.show(ctx, http.MethodDelete, volumePath(v.ID, ""), nil, nil)
				if err == nil {
					a.done("Removed.")
				}
				return a.unmountFirst(err, v)
			},
		})
	return c
}

func (a *app) unmountCommand() *cobra.Command {
	var force bool
	c := &cobra.Command{
		Use:   "unmount NAME|FOLDER",
		Short: "Take away a folder that shows a connection; it stays in the list",
		Long: `Take away a folder that shows a connection. The files at the server are not touched. The folder stays in
the list, and "filebridge mount" with the same connection brings it back.

If programs use the folder, they are named, nothing happens, and the exit code is 1. A terminal counts too,
as long as it is in the folder. With --force, it is unmounted at once, and a program keeps the files that it
has open until it closes them. On a Mac, it gets errors for them.

Until the next mount, your programs cannot look into a folder that filebridge has made, and one that was there
before is empty.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			v, err := a.volume(ctx, args[0])
			if err != nil {
				return err
			}
			a.leave()
			err = a.show(ctx, http.MethodPost, volumePath(v.ID, "/unmount"), wire.Unmount{Force: force}, nil)
			if err == nil {
				a.done("Unmounted.")
				if here := a.onlyHere(ctx, &v); here != "" && !a.json {
					say(a.errOut, "NOTICE: %s\nWhat waits is sent as long as the engine runs.\n", here)
				}
			}
			if e, ok := errors.AsType[*wire.Error](err); ok && !force {
				return a.hinted(err, orForce(e.Details))
			}
			return err
		},
	}
	c.Flags().BoolVar(&force, "force", false, "also while programs use the folder")
	return c
}

// leave goes out of the folder in which the command was started. That can be the one that it shall unmount, and then the command would
// be in its own way.
func (a *app) leave() {
	if dirs, err := a.dirs(); err == nil {
		a.home = dirs.Root // a path that is not a full one would mean another folder from here on
	}
	_ = os.Chdir("/") // or the engine names the command among the programs
}

// orForce is what can be done about the programs that are in the way of an unmount. The engine has named them.
func orForce(details *wire.Details) string {
	switch {
	case details == nil || len(details.Programs) == 0:
		return "If that does not help, use --force"
	case len(details.Programs) == 1:
		if closesFiles {
			return "Close it, or use --force: then the folder is unmounted at once, and the program gets errors for the files that it has open." + terminalToo
		}
		return "Close it, or use --force: then the folder is unmounted at once, and the program keeps the files that it has open." + terminalToo
	case closesFiles:
		return "Close them, or use --force: then the folder is unmounted at once, and the programs get errors for the files that they have open." + terminalToo
	}
	return "Close them, or use --force: then the folder is unmounted at once, and the programs keep the files that they have open." + terminalToo
}

// closesFiles is VolumeSupport.ClosesFiles of the engine, which runs on this computer. Tests change it.
var closesFiles = runtime.GOOS == "darwin"

const terminalToo = " A terminal counts too, as long as it is in this folder"

// hinted adds to an error with the code in_use what has to be done before.
func (a *app) hinted(err error, hint string) error {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeInUse {
		return err
	}
	said := *e
	said.Message = strings.TrimSuffix(e.Message, ".") + ". " + hint
	return &said
}

// unmountFirst adds the command to an error that says that a volume has to be unmounted.
func (a *app) unmountFirst(err error, v wire.Volume) error {
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Details != nil && len(e.Details.Changes) > 0 {
		return err // it is off already, and something for it was not sent
	}
	return a.hinted(err, "Use: "+a.command("unmount", named(v.Name)))
}

// named is the name of a volume in a command. One can begin with a hyphen, which the engine puts in the place of a dot, and would be
// taken for an option.
func named(name string) string {
	if strings.HasPrefix(name, "-") {
		return "-- " + quote(name)
	}
	return quote(name)
}

func volumePath(id, rest string) string { return "/v1/volumes/" + url.PathEscape(id) + rest }

// placeHere reads the path of a folder on this computer as the engine keeps it: absolute, and without links as far as it exists.
func placeHere(arg string) (string, error) {
	if arg == "" { // an unset variable of a script must not become the current folder
		return "", usageError{errors.New("a path is empty; write . for the current folder")}
	}
	full, err := absolute(arg)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(full); err == nil {
		full = real
	} else if above, err := filepath.EvalSymlinks(filepath.Dir(full)); err == nil {
		full = filepath.Join(above, filepath.Base(full))
	}
	return full, checkUTF8(full)
}

// mount makes a volume, or takes the one that shows the same already, and mounts it. saysWrite and saysAtStart are whether somebody has said
// if programs can save there, and if it shall be there at each start.
func (a *app) mount(ctx context.Context, n wire.NewVolume, saysWrite, saysAtStart bool) error {
	a.about = n.Connection
	var all []wire.Volume
	if _, err := a.call(ctx, http.MethodGet, "/v1/volumes", nil, &all); err != nil {
		return err
	}
	var v wire.Volume
	known := slices.IndexFunc(all, func(v wire.Volume) bool { return isSame(v, n) })
	if known >= 0 {
		v = all[known]
		var change wire.VolumeChange
		if n.Name != "" && n.Name != v.Name {
			change.Name = &n.Name
		}
		if saysWrite && n.ReadOnly != v.ReadOnly {
			change.ReadOnly = &n.ReadOnly
		}
		if saysAtStart && n.AtStart != v.AtStart {
			change.AtStart = &n.AtStart
		}
		if change != (wire.VolumeChange{}) {
			if _, err := a.call(ctx, http.MethodPatch, volumePath(v.ID, ""), change, nil); err != nil {
				return a.unmountFirst(err, v)
			}
		}
	} else if _, err := a.call(ctx, http.MethodPost, "/v1/volumes", n, &v); err != nil {
		return err
	}
	answer, err := a.call(ctx, http.MethodPost, volumePath(v.ID, "/mount"), nil, &v)
	isMounted, isNoFolder := err == nil, false
	var warnings []string
	if isMounted {
		// The folder is there also if the server does not answer or refuses the user. That would come up only in another program, which
		// cannot say what is wrong.
		warnings, err = a.tryVolume(ctx, v)
		isNoFolder = wire.CodeOf(err) == wire.CodePathNotFound || wire.CodeOf(err) == wire.CodeNotAFolder
	}
	if known < 0 && (!isMounted || isNoFolder) {
		a.takeBack(ctx, v) // or it would be in the way of the same command without the mistake
		return err
	}
	if !isMounted {
		return err
	}
	if a.json {
		say(a.out, "%s\n", answer)
	}
	a.warn(warnings)
	if err != nil && a.json {
		return err
	}
	if err != nil {
		what := fmt.Sprintf("“%s” is mounted in %s all the same", v.Name, v.Place)
		if ctx.Err() == nil {
			a.report(ctx, err)
			what += ", and works as soon as that is solved"
		}
		if isNoFolder {
			what += fmt.Sprintf(". If the path is wrong, use: %s && %s", a.command("unmount", named(v.Name)), a.command("mounts", "rm", named(v.Name)))
		}
		return endedError{what, exitError}
	}
	if !a.json {
		can := "only read"
		if !v.ReadOnly {
			can = "read and save"
		}
		say(a.out, "“%s” is in %s. Programs can %s there.\n", v.Name, v.Place, can)
		a.warn(v.Warnings) // such as that there is no room for what they save
	}
	return nil
}

// tryVolume asks the server whether it lets the user in and has the folder of a volume, and returns what its lists do not say.
func (a *app) tryVolume(ctx context.Context, v wire.Volume) (warnings []string, err error) {
	err = a.withTrust(ctx, func() error {
		// The check also tells the engine whether programs can read there. If the server has just refused a password, the engine does not send
		// it once more. But a reason from before can be over.
		var check wire.Check
		_, err := a.call(ctx, http.MethodPost, connectionPath(v.Connection, "/check"), nil, &check)
		warnings = check.Warnings
		// Many servers let nobody list /home, but everybody their own folder in it. After all other errors, the folder would have the same one,
		// and a second wrong password can lock an account.
		isOnlyTheRoot := slices.Contains([]wire.Code{wire.CodeRemoteDenied, wire.CodePathNotFound, wire.CodeRemoteError}, wire.CodeOf(err))
		if v.Path == "" || err != nil && !isOnlyTheRoot {
			return err
		}
		var folder wire.Listing
		_, err = a.call(ctx, http.MethodGet, connectionPath(v.Connection, "/files?"+url.Values{"path": {v.Path}}.Encode()), nil, &folder)
		warnings = folder.Warnings
		return err
	})
	return warnings, err
}

// takeBack removes a volume that this command has made and that cannot be used, also after Ctrl+C. No program can have found anything there.
func (a *app) takeBack(ctx context.Context, v wire.Volume) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := a.call(ctx, http.MethodPost, volumePath(v.ID, "/unmount"), wire.Unmount{Force: true}, nil)
	if err == nil {
		_, err = a.call(ctx, http.MethodDelete, volumePath(v.ID, ""), nil, nil)
	}
	if err != nil {
		say(a.errOut, "“%s” is still in the list, because it could not be removed: %s\nSee: %s\n", v.Name, err, a.command("mounts"))
	}
}

// isSame reports whether a volume is what somebody wants to have. What they have not said does not matter.
func isSame(v wire.Volume, n wire.NewVolume) bool {
	if v.Connection != n.Connection || v.Path != n.Path {
		return false
	}
	if n.Place != "" {
		return v.Place == n.Place
	}
	return n.Name == "" || strings.EqualFold(v.Name, n.Name)
}

// volume finds the one that somebody means with its name, its folder or its id.
func (a *app) volume(ctx context.Context, arg string) (wire.Volume, error) {
	if arg == "" {
		return wire.Volume{}, usageError{errors.New("the name is empty")}
	}
	var all []wire.Volume
	if _, err := a.call(ctx, http.MethodGet, "/v1/volumes", nil, &all); err != nil {
		return wire.Volume{}, err
	}
	place, _ := placeHere(arg)
	// A name can also be that of a folder in the current one, and people see the names.
	for _, is := range []func(wire.Volume) bool{
		func(v wire.Volume) bool { return v.Name == arg },
		func(v wire.Volume) bool { return strings.EqualFold(v.Name, arg) },
		func(v wire.Volume) bool { return v.ID == arg },
		func(v wire.Volume) bool { return v.Place == place },
	} {
		if i := slices.IndexFunc(all, is); i >= 0 {
			return all[i], nil
		}
	}
	return wire.Volume{}, wire.Errorf(wire.CodeNotFound, "nothing is called %q and nothing is mounted there. See: %s", arg, a.command("mounts"))
}

func (a *app) listVolumes(ctx context.Context) error {
	var all []wire.Volume
	if err := a.show(ctx, http.MethodGet, "/v1/volumes", nil, &all); err != nil || a.json {
		return err
	}
	if len(all) == 0 {
		say(a.out, "No connection is shown as a folder of this computer. See: %s\n", a.command("mount", "--help"))
		return nil
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "NAME\tFROM\tFOLDER\tSTATE\n")
	for _, v := range all {
		say(w, "%s\t%s:%s\t%s\t%s\n", v.Name, v.Connection, v.Path, v.Place, stateOf(v))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, v := range all {
		for _, warning := range v.Warnings {
			say(a.errOut, "Warning about “%s”: %s\n", v.Name, warning)
		}
	}
	helped := map[string]bool{}
	for _, v := range all {
		if v.State == wire.VolumeWaiting {
			a.helpWith(ctx, helped, v.Connection, v.Reason)
		}
	}
	return nil
}

// helpWith says what somebody can do about a server that lets nobody in or does not answer, but only once for each server.
func (a *app) helpWith(ctx context.Context, helped map[string]bool, connection string, reason *wire.ErrorPayload) {
	if reason == nil {
		return
	}
	why := &wire.Error{Code: reason.Code, Message: reason.Message, Details: reason.Details}
	if server := cmp.Or(onTheWay(why), connection); !helped[server] {
		helped[server] = true
		a.about = connection
		a.explain(ctx, why)
	}
}

func stateOf(v wire.Volume) string {
	state := string(v.State)
	if !v.ReadOnly {
		state += ", programs can save"
	}
	if v.AtStart {
		state += ", at each start"
	}
	if v.Reason == nil {
		return state
	}
	if v.State != wire.VolumeWaiting { // only then it is about the server: a disk of this computer that does not answer has the same code
		return state + ": " + cmp.Or(v.Reason.Message, string(v.Reason.Code))
	}
	return state + ": " + shortReason(v.Reason)
}

// shortReason is a reason that is about the server and has room in a table.
func shortReason(reason *wire.ErrorPayload) string {
	switch reason.Code {
	case wire.CodeRemoteTimeout, wire.CodeRemoteUnreachable:
		return "the server does not answer"
	case wire.CodeRemoteAuthFailed:
		return "the server refused the sign-in"
	}
	return cmp.Or(reason.Message, string(reason.Code))
}

// sayShownAs names the folders that show a connection which cannot be removed for that.
func (a *app) sayShownAs(ctx context.Context, ids []string) {
	var all []wire.Volume
	_, _ = a.call(ctx, http.MethodGet, "/v1/volumes", nil, &all) // the ids have to do then
	say(a.errOut, "This computer shows it as a folder. Unmount that first:\n")
	for _, id := range ids {
		name := id
		for _, v := range all {
			if v.ID == id {
				name = v.Name
			}
		}
		say(a.errOut, "  %s\n", a.command("unmount", named(name)))
	}
}
