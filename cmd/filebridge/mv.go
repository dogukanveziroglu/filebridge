package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/address"
	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) mvCommand() *cobra.Command {
	var skip, unencrypted, yes bool
	var wait waiting
	c := &cobra.Command{
		Use:   "mv SOURCE... TARGET",
		Short: "Move files and folders into another folder, also of another connection",
		Long: `Move files and folders into the folder TARGET, which must exist. Places are written as for
"filebridge cp". All sources have to be in one connection.

If the target is in the same connection, the server only gives the things another place, a folder as a
whole, and nothing is copied. If the server cannot do that, for example because the target is on
another disk, everything stays where it is.

An object store such as S3 cannot do that. There the service copies every file itself, and when all copies
are proven, the originals go. It can charge for each request, so from 1,000 files or 10,000 requests
on the command says how many there are, and asks first. If its input is no terminal, or with --json, it
begins without a question. A folder goes there with the last thing in it. To move that back, make the
folder again first, with "filebridge mkdir".

To another connection, everything is copied, and every copy is verified. Then the originals go to the
trash beside them, a folder as a whole. This frees no space before they are deleted for good, and
whoever can read a file on a server can still read it there. At the end, the command says how much
that is, how to delete it for good, and how to put it back.

If filebridge cannot delete for good on a server, it looks at the originals once more, and then says what
to delete there. Do not delete them before that: a program can have written into one since.

An original stays where it is if a part of it was not copied, or if it was changed meanwhile. Nothing is
copied of a folder with symbolic links in it, or if filebridge can see before that you may not delete it.
An SFTP server shows a link as what it leads to, so there the content is copied, and only a link that
leads nowhere stops the folder. From an FTP server only single files can be moved to another connection,
and from an object store such as S3 nothing: use "filebridge cp" there. Permissions, owners and other
attributes are not copied. Only the original has them.

Nothing is ever replaced. If a name exists already at the target, the moved thing gets a new
one, such as "name (2).ext". To give something a new name, use "filebridge rename".

Ctrl+C pauses the transfer, and so does --give-up-after when its time is over: the exit code is 5 then.
It is 0 if everything was moved, and 4 if nothing has failed, but something was skipped. It is 1 if
something has failed, also if everything was copied and an original has stayed, or if the transfer was
paused or cancelled, and 6 if everything is paused ("filebridge pause"): the transfer goes on by itself
after that. With --json, the output at the end is that of "filebridge transfers ID --json".`,
		Example: `  filebridge mv c_abcdefghijkl:docs/a.txt c_abcdefghijkl:docs/b.txt c_abcdefghijkl:archive
  filebridge mv ~/Downloads/photos ~/Pictures
  filebridge mv ~/Videos/2025 c_abcdefghijkl:videos`,
		Args: usage(cobra.MinimumNArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			n := wire.NewTransfer{Operation: wire.OperationMove, OnConflict: wire.KeepBoth, Unencrypted: unencrypted}
			if skip {
				n.OnConflict = wire.Skip
			}
			last := len(args) - 1
			sources, err := a.parseThings(cmd.Context(), args[:last])
			if err != nil {
				return err
			}
			target, err := a.parseTarget(cmd.Context(), args[last])
			if err != nil {
				return err
			}
			n.Sources, n.Target = wire.Sources(sources...), &target
			return a.takeAway(cmd.Context(), n, yes, wait)
		},
	}
	c.Flags().BoolVar(&skip, "skip-existing", false, "leave out what has a name that exists already at the target; it stays where it is")
	unencryptedFlag(c, &unencrypted)
	yesFlag(c, &yes)
	waitFlags(c, &wait)
	return c
}

func (a *app) renameCommand() *cobra.Command {
	var yes bool
	var wait waiting
	c := &cobra.Command{
		Use:   "rename PATH NAME",
		Short: "Give a file or a folder a new name",
		Long: `Give a file or a folder a new name in the folder that it is in. PATH is written as for
"filebridge cp". NAME is only the name, without a folder. If something else has it already,
nothing happens, and the exit code is 1.

An object store such as S3 cannot rename, so there the service copies every file. Before very many
copies the command asks first, as "filebridge mv" does.

` + aboutWaitingInAPause,
		Example: `  filebridge rename c_abcdefghijkl:docs/a.txt b.txt`,
		Args:    usage(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := a.parseThing(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			name, err := parseName(args[0], at.Connection, args[1])
			if err != nil {
				return err
			}
			folder := at
			folder.Path = at.Path[:max(0, strings.LastIndex(at.Path, "/"))]
			n := wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at), Target: &folder, Name: name, OnConflict: wire.Fail}
			return a.takeAway(cmd.Context(), n, yes, wait)
		},
	}
	yesFlag(c, &yes)
	waitFlags(c, &wait)
	return c
}

func (a *app) rmCommand() *cobra.Command {
	var yes bool
	var wait waiting
	c := &cobra.Command{
		Use:   "rm PATH...",
		Short: "Move files and folders to the trash",
		Long: `Move files and folders to the trash, which is a folder beside each thing, .filebridge-trash or
filebridge-trash. If that folder belongs to somebody else, its name goes on with the time. Whoever can
read a file on a server can still read it there. This frees no space before the things are deleted for
good, with "filebridge trash empty" or "filebridge trash delete".

An S3 bucket that keeps versions only hides the things, for as long as its rules say. In any other bucket,
the service copies every file to the trash, and then the original goes. It can charge for each request, so
from 1,000 files or 10,000 requests on the command says how many there are, and asks first. If its input
is no terminal, or with --json, it begins without a question.

Paths are written as for "filebridge cp". A folder goes there with everything that is in it, and
a symbolic link as a link. At the end, the command says how to put the things back; "filebridge
trash" shows them too, at any time later.

Ctrl+C pauses the transfer. The exit code is 1 if anything was not deleted. With --json, the
output at the end is that of "filebridge transfers ID --json".

` + aboutWaitingInAPause,
		Example: `  filebridge rm c_abcdefghijkl:docs/a.txt c_abcdefghijkl:old`,
		Args:    usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			things, err := a.parseThings(cmd.Context(), args)
			if err != nil {
				return err
			}
			n := wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(things...)}
			return a.takeAway(cmd.Context(), n, yes, wait)
		},
	}
	yesFlag(c, &yes)
	waitFlags(c, &wait)
	return c
}

func (a *app) parseThings(ctx context.Context, args []string) ([]wire.Location, error) {
	args, err := a.matching(ctx, args)
	if err != nil {
		return nil, err
	}
	things := make([]wire.Location, len(args))
	for i, arg := range args {
		var err error
		if things[i], err = a.parseThing(ctx, arg); err != nil {
			return nil, err
		}
	}
	return things, nil
}

// parseThing is parsePlace for something that is to be moved or deleted. The shell adds a slash when it
// completes a name, and with that the name of a link would mean what the link leads to. So would "."
// and ".." mean a folder that nobody has named.
func (a *app) parseThing(ctx context.Context, arg string) (wire.Location, error) {
	path, id := filepath.ToSlash(arg), ""
	drive := filepath.VolumeName(path)
	if connection, rest, found := cutConnection(arg); found {
		path, id, drive = rest, connection+":", ""
	}
	if address.HasScheme(arg) { // where %2e is a dot, and %2f a slash
		path = address.Decoded(path)
	}
	if isUnnamed(path, drive) {
		return wire.Location{}, usageError{fmt.Errorf("%s does not name what it means; write the name of the folder", shown(arg))}
	}
	bare := strings.TrimRight(path, "/")
	isRoot := bare == filepath.VolumeName(bare) // on Windows, C: without the slash would be the current folder of the drive
	if bare == path || isRoot || address.HasScheme(arg) && strings.LastIndex(bare, "/") < len("//") {
		return a.parsePlace(ctx, arg)
	}
	if id != "" { // only the server knows whether it is a link
		without := id + bare
		if address.HasScheme(arg) {
			without = "it without the slash"
		}
		return wire.Location{}, usageError{fmt.Errorf("%s ends with a slash, which can mean what a link leads to; write %s", shown(arg), without)}
	}
	link, err := absolute(bare)
	if err != nil {
		return wire.Location{}, err
	}
	if info, err := os.Lstat(link); err == nil && ourNames.IsLink(link, info.Mode()) {
		real, err := ourNames.RealPath(link)
		if err != nil {
			real = "the full path of that"
		}
		return wire.Location{}, usageError{fmt.Errorf("%q is a link with a slash; write %s for the link itself, or %s for what it leads to", arg, bare, real)}
	}
	return a.parsePlace(ctx, bare)
}

// isUnnamed reports whether a path means a folder that nobody has named. drive is what is in front of it on Windows, or "": there, C: alone
// is the folder in which that drive was left, as "." is, and C:.. is the one above.
func isUnnamed(path, drive string) bool {
	rest := strings.TrimPrefix(path, drive)
	if rest == "" {
		return len(drive) == 2 // and not a whole shared folder
	}
	rest = strings.TrimRight(rest, "/")
	name := rest[strings.LastIndex(rest, "/")+1:]
	return name == "." || name == ".."
}

// parseName reads the new name for something in a connection. place is how somebody has written that.
func parseName(place, connection, name string) (string, error) {
	written, _, isWritten := cutConnection(place)
	isWritten = isWritten && !address.HasScheme(place)
	switch {
	case name == "":
		return "", usageError{errors.New("the new name is empty")}
	case name == "." || name == "..":
		return "", usageError{fmt.Errorf("%q cannot be a name", name)}
	case address.HasScheme(name): // perhaps with a password in it
		return "", usageError{errors.New("the new name is an address; write only the new name")}
	case strings.ContainsAny(name, `/\`): // a server on Windows takes both for a slash
		return "", usageError{fmt.Errorf("the new name %q has a slash or a backslash in it; to put something into another folder, use: filebridge mv", name)}
	case strings.HasPrefix(name, connection+":"), isWritten && strings.HasPrefix(name, written+":"):
		return "", usageError{fmt.Errorf("%q is a place; write only the new name", name)}
	}
	if err := checkUTF8(name); err != nil {
		return "", usageError{fmt.Errorf("%q is not valid UTF-8 and cannot be given as a name here", name)}
	}
	if connection == wire.LocalID {
		name = toEngine(name)
	}
	return name, nil
}

// showOutcome prints what a transfer that is no copy has done at its end. It also returns what has failed.
func (a *app) showOutcome(ctx context.Context, id string) (t wire.Transfer, failed []wire.TransferItem, err error) {
	t, failed, err = a.showProblems(ctx, id)
	if err != nil || a.json {
		return t, failed, err
	}
	a.warn(t.Warnings)
	a.sayNotes(t)
	if err := a.sayNewNames(ctx, t); err != nil {
		return t, failed, err
	}
	if t.State != wire.TransferFinished {
		say(a.out, "%s: %s\n", t.ID, describeTransfer(t))
	}
	switch {
	case t.Originals != nil:
		if t.Originals.Done > 0 {
			say(a.out, "Moved to %s: %d\n", printTarget(t), t.Originals.Done)
		}
	case t.Files.Done == 0:
	case t.Operation == wire.OperationMove && t.Name != "":
		say(a.out, "Renamed to \"%s\"\n", newName(t))
	case t.Operation == wire.OperationMove:
		say(a.out, "Moved to %s: %d\n", printTarget(t), t.Files.Done)
	case t.Operation == wire.OperationDelete:
		say(a.out, "Moved to the trash: %d\n", t.Files.Done)
		if err := a.printTrashed(ctx, id); err != nil {
			return t, failed, err
		}
	case t.Operation == wire.OperationRestore:
		say(a.out, "Put back: %d\n", t.Files.Done)
	case t.Operation == wire.OperationErase:
		say(a.out, "Deleted for good: %d\n", t.Files.Done)
	}
	if t.State == wire.TransferCancelled { // by another client; whoever has paused it here has read that already
		a.sayIfTooLate(t)
	}
	if err := a.sayWhatNext(ctx, t, failed); err != nil {
		return t, failed, err
	}
	if t.Operation == wire.OperationErase {
		if err := a.sayHowToForget(ctx, id, failed); err != nil {
			return t, failed, err
		}
	}
	isNoFolder := func(item wire.TransferItem) bool {
		return isAboutTarget(item, wire.CodePathNotFound, wire.CodeNotAFolder)
	}
	if t.Operation == wire.OperationMove && t.Originals == nil && t.Name == "" && len(t.Sources) == 1 && slices.ContainsFunc(failed, isNoFolder) {
		say(a.errOut, "The target of mv is a folder that exists. To give something a new name, use: %s\n", a.command("rename", "PATH", "NAME"))
	}
	return t, failed, nil
}

// isAboutTarget reports whether something has failed with one of these codes because of the target folder.
func isAboutTarget(item wire.TransferItem, codes ...wire.Code) bool {
	e := item.Error
	return e != nil && slices.Contains(codes, e.Code) && e.Details != nil && e.Details.Field == "target"
}

// mostTrashFolders is how many folders printTrashed names. There is one for each folder in which
// something was deleted.
const mostTrashFolders = 5

// printTrashed says where the things are that a transfer has deleted.
func (a *app) printTrashed(ctx context.Context, id string) error {
	var page wire.TransferItems
	query := url.Values{"state": {string(wire.ItemDone)}}
	if _, err := a.call(ctx, http.MethodGet, transferPath(id, "/items?"+query.Encode()), nil, &page); err != nil {
		return err
	}
	var places []wire.Location
	isHidden := false
	for _, item := range page.Items {
		if item.Trashed == nil {
			continue
		}
		if *item.Trashed == item.Source { // a bucket that keeps versions gives it no other place
			isHidden = true
			continue
		}
		at := *item.Trashed
		if len(page.Items) > 1 {
			at.Path = at.Path[:max(0, strings.LastIndex(at.Path, "/"))]
		}
		if !slices.Contains(places, at) {
			places = append(places, at)
		}
	}
	if isHidden {
		say(a.out, "The bucket keeps what was deleted, and only hides it. See: %s\n", a.command("trash"))
	}
	a.sayPlaces(places, a.command("trash"))
	switch {
	case len(places) > mostTrashFolders: // which is said already
	case page.Next != nil:
		say(a.out, "There can be more in other folders. See: %s\n", a.command("trash"))
	}
	return nil
}

// sayPlaces names places in the trash. see is the command that shows all of them.
func (a *app) sayPlaces(places []wire.Location, see string) {
	for _, at := range places[:min(len(places), mostTrashFolders)] {
		say(a.out, "In the trash: %s\n", printPlace(at))
	}
	if len(places) > mostTrashFolders {
		say(a.out, "There is more in other folders. See: %s\n", see)
	}
}

// sayThings names things in the trash, each with what there is to say about it. see is the command that shows all of them.
func (a *app) sayThings(things []wire.TrashEntry, see string, about func(wire.TrashEntry) string) {
	for _, e := range things[:min(len(things), mostNames)] {
		say(a.out, "  %s%s\n", placeNow(e), about(e))
	}
	if more := len(things) - mostNames; more > 0 {
		say(a.out, "  and %d more, see: %s\n", more, see)
	}
}

// originals are those of a move to another connection that are in the trash.
type originals struct {
	entries []wire.TrashEntry
	folders []wire.Location // of the operation, which nothing but this move has made
	// These can have something in them that was not copied, or be at another place, so somebody has to look at them. An
	// erase of everything leaves them.
	unproven []wire.TrashEntry
	// Others of the trash that are inside of them and have something new in them. An erase of everything leaves what is
	// around these too.
	inside    []wire.TrashEntry
	stuck     int   // how many of them filebridge has tried to delete for good, and cannot on this server
	holds     int64 // how many other things of the trash are inside of them, which nobody has copied
	hasFolder bool
}

// findOriginals asks for that. The list of files does not have the originals that went as they were copied.
func (a *app) findOriginals(ctx context.Context, t wire.Transfer) (found originals, err error) {
	for e, err := range a.entries(ctx, wire.TrashFilter{Transfer: &t.ID}) {
		if err != nil {
			return found, err
		}
		found.entries = append(found.entries, e)
		at := wire.Location{Connection: e.Connection, Path: e.Place[:max(0, strings.LastIndex(e.Place, "/"))]}
		if !e.Unclear && !slices.Contains(found.folders, at) {
			found.folders = append(found.folders, at)
		}
		found.holds += e.Holds
		found.hasFolder = found.hasFolder || canBeFolder(e)
		if e.Unclear || hasToBeSeen(e) {
			found.unproven = append(found.unproven, e)
		}
		if e.Problem != nil && e.Problem.Code == wire.CodeCannotErase {
			found.stuck++
		}
	}
	found.inside, _, err = a.findOthersInside(ctx, found.entries)
	return found, err
}

// sayWhereOriginalsAre says where the originals of a move to another connection are, how much space they take, and how to
// delete them for good. It returns whether it has said anything.
func (a *app) sayWhereOriginalsAre(ctx context.Context, t wire.Transfer, found originals) bool {
	if len(found.entries) == 0 {
		return false
	}
	see := a.command("trash", "--transfer", t.ID)
	a.sayPlaces(found.folders, see)
	if t.Target != nil && len(found.folders) > 0 && a.isEncrypted(ctx, *t.Target, 0) && !a.isEncrypted(ctx, found.folders[0], 0) {
		say(a.out, "The originals are not encrypted, and can still be read in the trash.\n")
	}
	if o := t.Originals; o.Unclear > 0 {
		say(a.out, "%s\n", originalsInTrash(max(0, t.InTrash-o.Unclear), o.Unclear, o.Total))
	}
	size, empty := units.Size(t.Originals.Bytes), a.command("trash", "empty", "--transfer", t.ID)
	switch {
	case len(found.unproven) > 0:
		// The advice would be to delete what somebody has to look at first.
		if len(found.folders) > 0 {
			say(a.out, "The originals there take up %s. ", size)
		}
		say(a.out, "Look at them before you delete them for good. The reasons are in: %s\n", see)
		return true
	case t.Originals.Failed > 0: // the reasons say what comes first
		say(a.out, "The originals there take up %s.\n", size)
		return true
	case len(found.inside) > 0: // by their IDs they go, after a question that names these once more
		say(a.out, "The originals still take up %s. Something inside of them can be nowhere else. Look at it before you delete them for good:\n", size)
		a.sayThings(found.inside, a.command("trash"), notes)
		say(a.out, "If you do not need that, delete them for good with: %s\n", a.commandFor(found.entries, "trash", "delete"))
		if len(found.entries) > mostNames {
			say(a.out, "The IDs are in: %s\n", see)
		}
		return true
	case found.stuck == len(found.entries):
		a.sayHowToDeleteByHand(size, see, found)
		return true
	}
	// Nobody is told to delete by hand before filebridge has looked: a program can have written into an original since.
	switch canErase(a.typeOf(ctx, found.folders[0].Connection), found.hasFolder) {
	case erases:
		say(a.out, "The originals still take up %s. Delete them for good with: %s\n", size, empty)
	case mayErase:
		say(a.out, "The originals still take up %s. Delete them for good with: %s\n", size, empty)
		say(a.out, "If filebridge cannot do that on this server, it looks at them once more, and then says what to delete there.\n")
	default:
		say(a.out, "The originals still take up %s. To free that space, begin with: %s\n", size, empty)
		say(a.out, "filebridge cannot delete them for good there. %s\n", looksOnly)
	}
	return true
}

// looksOnly is what an erase does where filebridge can delete nothing.
const looksOnly = "It looks at them once more, and then says what to delete on the server itself."

// sayHowToDeleteByHand is for originals that filebridge has looked at and cannot delete. It never names the folder that they
// are in: that can also have one that somebody has taken off the list, because he wants to keep what is new in it.
func (a *app) sayHowToDeleteByHand(size, see string, found originals) {
	how := "on the server itself"
	if found.folders[0].Connection == wire.LocalID {
		how = "with another program"
	}
	say(a.out, "The originals still take up %s. filebridge cannot delete them for good there. Delete exactly this %s, and nothing beside it:\n", size, how)
	a.sayThings(found.entries, see, func(wire.TrashEntry) string { return "" })
	if found.holds > 0 { // no question comes after this that could say it
		say(a.out, "That also deletes %s.\n", count(found.holds, "thing that was in the trash before and was not copied", "things that were in the trash before and were not copied"))
	}
	say(a.out, "Once that is done, take them off the list with: %s\n", a.commandFor(found.entries, "trash", "forget"))
	if len(found.entries) > mostNames {
		say(a.out, "The IDs are in: %s\n", see)
	}
}

// erasing says whether filebridge can delete something for good.
type erasing int

const (
	never erasing = iota
	mayErase
	erases
)

// canErase goes by the type of a connection, like the function of that name in the web screens. Only a try tells
// more about a server. hasFolder says whether a folder is among the things.
func canErase(typ string, hasFolder bool) erasing {
	switch {
	case typ == "local", typ == "sftp", typ == "smb", typ == "s3":
		return erases
	case typ == "", typ == "ftp", typ == "webdav" && !hasFolder:
		return mayErase
	}
	return never
}

// isEncrypted reports whether a place is in an encrypted folder. Only a text needs it, so no answer of the engine is a no, and so is a connection
// that leads back to itself in a damaged store. depth is how many connections are above this one.
func (a *app) isEncrypted(ctx context.Context, at wire.Location, depth int) bool {
	if at.Connection == wire.LocalID || depth > lens.Most {
		return false
	}
	c := a.connectionOf(ctx, at.Connection)
	name, rest, _ := strings.Cut(at.Path, "/")
	return c.Type == encrypted || slices.ContainsFunc(c.BuildsOn, func(r wire.Reference) bool {
		switch r.Name {
		case "":
			rest = at.Path
		case name:
		default:
			return false
		}
		return a.isEncrypted(ctx, wire.Location{Connection: r.Connection, Path: strings.Trim(r.Path+"/"+rest, "/")}, depth+1)
	})
}

// typeOf returns the type of the server that has the files of a connection, or nothing if there are several, or if the engine does not say
// it. Only an advice needs it, so that is no failure.
func (a *app) typeOf(ctx context.Context, connection string) string {
	if connection == wire.LocalID {
		return "local"
	}
	c := a.connectionOf(ctx, connection)
	switch {
	case len(c.Servers) > 1:
		return ""
	case len(c.Servers) == 1 && c.Servers[0] != connection: // it is built on that one
		return a.typeOf(ctx, c.Servers[0])
	}
	return c.Type
}
