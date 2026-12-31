package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/client"
	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// grace is the time that requests have after Ctrl+C.
const grace = 10 * time.Second

func (a *app) cpCommand() *cobra.Command {
	var skip, replace, update, unencrypted bool
	var wait waiting
	var limit string
	c := &cobra.Command{
		Use:   "cp SOURCE... [TARGET]",
		Short: "Copy files and folders between connections and this computer",
		Long: `Copy files and folders into the folder TARGET, which must exist. A place is either
ID:PATH, with a path relative to the root of the connection, or a path on this computer.
"filebridge connections" shows the IDs. The whole name of the connection does it too, as in
NAS:PATH, and so does an address such as sftp://nas.example/PATH, if a connection leads there.
If several could be meant, nothing happens. Write ./ in front of the name of a file on this
computer that contains a colon.

Without a target, one SOURCE of a connection goes into the folder for downloads of that connection.
"filebridge connections change ID --download-to FOLDER" sets it.

If a name exists already at the target, the copy gets a new one, such as "name (2).ext", and
nothing is replaced. Three options change that. With each of them, a folder goes into the one
that has its name, and what only the target has stays there. If the target has a file with the
name of a folder, or on this computer a symbolic link, that folder is skipped with everything in
it, and counts as one thing.

  --skip-existing  leaves out every file whose name exists already.
  --replace        gives every file the place of the file that has its name.
  --update         does that only if the file was changed: its time is later than that of the
                   one at the target, or it has the same time and another size. With the same
                   time and the same size it counts as unchanged. If the one at the target is
                   newer, that one stays, and the file is skipped. So it is if nobody can tell,
                   for example because the server does not keep the times of files.

A file that was changed without a new time or size is not found by --update; --replace copies
every file. Only files are replaced, never a folder or a link. --update needs up to two seconds
more if a file was saved right before: a server can keep only whole seconds, so it makes sure
that the file is not saved again in the same one.

Before a new file gets the name, the old version goes to the trash, a folder beside it with the
name .filebridge-trash or filebridge-trash. If the target cannot do that, the old one stays, and the
new one is not copied. "filebridge trash --replaced" shows the old versions, and "filebridge trash
restore" puts one back, with a new name beside the new version. Such a copy cannot be undone in one
step. Old versions take up space until you delete them for good, for example with "filebridge trash
empty --replaced", and a web server that shows the folder shows them too.

A file counts as copied only after the copy was verified. What is in the trash of a folder is not
copied with it. Symbolic links on this computer are skipped. With a / after the name of a link,
what it leads to is copied, under its own name.

If the server does not answer, the command waits until it does, also for days. In a script, use
--give-up-after 2h: when this time is over, counted from the start of the command, the transfer is
paused, also if it is still copying, and the exit code is 5. Nothing is lost: "filebridge transfers
resume" goes on with it, and "filebridge transfers cancel" gives it up. If a server wants a password, a
code or an answer about its key and nobody is at a terminal, the command ends with 1 at once.

The engine does the work. Ctrl+C pauses the transfer. If the engine is stopped or crashes, the
transfer goes on when it is started again. A file that was only half copied goes on where it was, also
after a lost connection: from this computer to SFTP, SMB and S3, and to this computer from these, from
FTP, WebDAV and most online services. It begins anew if the server cannot do that, if the file has
changed, if it takes less than ten seconds, and after a crash if it goes into an encrypted folder.

The exit code is 0 if everything was copied or, with --update, is unchanged. It is 4 if nothing has
failed, but something was skipped, and 5 if the time of --give-up-after was too short. It is 1 if
something has failed, or if the transfer was paused or cancelled. It is always 1 for folders from FTP
servers and web pages, which do not tell everything that is in them. It is 6 if everything is paused
("filebridge pause"): the command ends at once, and the transfer goes on by itself after the pause.

With --json, the output at the end is that of "filebridge transfers ID --json".`,
		Example: `  filebridge cp ~/Pictures c_abcdefghijkl:backup
  filebridge cp --update ~/Pictures c_abcdefghijkl:backup
  filebridge cp --update --give-up-after 4h ~/Pictures NAS:backup
  filebridge cp c_abcdefghijkl:docs/a.txt c_abcdefghijkl:docs/b.txt .
  filebridge cp c_abcdefghijkl:docs/a.txt`,
		Args: usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			n := wire.NewTransfer{OnConflict: wire.KeepBoth, Unencrypted: unencrypted}
			var places []wire.Location
			chosen := 0
			for rule, isChosen := range map[string]bool{wire.Skip: skip, wire.Replace: replace, wire.Update: update} {
				if isChosen {
					n.OnConflict = rule
					chosen++
				}
			}
			if err := changeSpeed(cmd, "limit", limit, &n.SpeedLimit); err != nil {
				return err
			}
			if chosen > 1 {
				return usageError{errors.New("only one of --skip-existing, --replace and --update is possible")}
			}
			sources, err := a.matching(cmd.Context(), args[:len(args)-1]) // and never the target, which is one place
			if err != nil {
				return err
			}
			args = append(sources, args[len(args)-1])
			for i, arg := range args {
				parse := a.parseSource
				if i > 0 && i == len(args)-1 {
					parse = a.parseTarget
				}
				at, err := parse(cmd.Context(), arg)
				if _, ok := errors.AsType[notUTF8](err); ok {
					err = usageError{fmt.Errorf("%w; copy the folder that it is in", err)}
				}
				if err != nil {
					return err
				}
				places = append(places, at)
			}
			if len(places) == 1 {
				to, err := a.downloadFolder(cmd.Context(), places[0].Connection)
				if err != nil {
					return err
				}
				places = append(places, to)
			}
			last := len(places) - 1
			n.Sources, n.Target = wire.Sources(places[:last]...), &places[last]
			return a.transfer(cmd.Context(), wire.OperationCopy, "/v1/transfers", n, wait)
		},
	}
	c.Flags().BoolVar(&skip, "skip-existing", false, "leave out files whose name exists already at the target")
	c.Flags().BoolVar(&replace, "replace", false, "replace files that exist already at the target; the old versions go to the trash beside them")
	c.Flags().StringVar(&limit, "limit", "", "the limit for this transfer alone, a `speed` such as 500k or 2M; see \"filebridge limit\"")
	c.Flags().BoolVar(&update, "update", false, "like --replace, but only for files that were changed later than those at the target")
	unencryptedFlag(c, &unencrypted)
	waitFlags(c, &wait)
	return c
}

func unencryptedFlag(c *cobra.Command, unencrypted *bool) {
	c.Flags().BoolVar(unencrypted, "unencrypted", false, "also put files as they are into the folder of an encrypted connection, where others can read them then")
}

// downloadFolder returns the folder into which things of a connection go if nobody names a target.
func (a *app) downloadFolder(ctx context.Context, id string) (wire.Location, error) {
	if id == wire.LocalID {
		return wire.Location{}, usageError{errors.New("a target is missing: the folder into which it goes")}
	}
	a.about = id
	var c wire.Connection
	if _, err := a.call(ctx, http.MethodGet, connectionPath(id, ""), nil, &c); err != nil {
		return wire.Location{}, err
	}
	if c.DownloadTo == "" {
		return wire.Location{}, usageError{fmt.Errorf("a target is missing, and this connection has no folder for downloads; name one, or set that with: %s",
			a.command("connections", "change", id, "--download-to", "FOLDER"))}
	}
	to := wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(c.DownloadTo, "/")}
	say(a.errOut, "It goes into the folder for downloads of this connection: %s\n", printPlace(to))
	return to, nil
}

func checkUTF8(path string) error {
	if utf8.ValidString(path) {
		return nil
	}
	return usageError{notUTF8{path}}
}

type notUTF8 struct{ path string }

func (e notUTF8) Error() string {
	return shown(e.path) + " is not valid UTF-8 and cannot be named here"
}

// absolute makes a path of this computer absolute. As everywhere, a slash at the end of a link
// means what the link leads to.
func absolute(path string) (string, error) {
	// The shell does this only for a ~ without quotes.
	if path == "~" || strings.HasPrefix(path, "~") && os.IsPathSeparator(path[1]) {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = user + path[1:]
	}
	if !filepath.IsAbs(path) && isRooted(path) {
		// Only the folder in which it begins, and not Abs for all of it: that would take away a slash or a dot at the end, which means something below.
		drive := filepath.VolumeName(path)
		begin := drive
		if drive == "" {
			begin = `\`
		}
		full, err := filepath.Abs(begin)
		if err != nil {
			return "", err
		}
		path = full + "/" + path[len(drive):]
	}
	if !filepath.IsAbs(path) {
		current, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = current + "/" + path // not Join, which would remove ".."
	}
	path = filepath.ToSlash(path)
	follow := strings.HasSuffix(path, "/") || strings.HasSuffix(path, "/.")
	// ".." after a symbolic link leads to the folder above the target of the link. Clean
	// would only take the link out of the path, and the copy would go somewhere else.
	names := strings.Split(path, "/")
	for i, name := range slices.Backward(names) {
		if name == ".." && !ourNames.HasDrives { // Windows only takes it out, as Clean does
			real, err := filepath.EvalSymlinks(strings.Join(names[:i+1], "/"))
			if err != nil {
				return "", err
			}
			path = filepath.Join(real, filepath.Join(names[i+1:]...))
			break
		}
	}
	path = filepath.Clean(path)
	if info, err := os.Lstat(path); follow && err == nil && ourNames.IsLink(path, info.Mode()) {
		return ourNames.RealPath(path)
	}
	return path, nil
}

// isRooted reports whether a path that is not absolute begins somewhere else than in the current folder. On Windows, C:name is in the folder
// in which the drive was left, and \name is on the current drive.
func isRooted(path string) bool {
	return filepath.VolumeName(path) != "" || path != "" && os.IsPathSeparator(path[0])
}

// printPlace is the opposite of parsePlace.
func printPlace(at wire.Location) string {
	if at.Connection == wire.LocalID {
		return ourNames.OnThisComputer(toDisk(at.Path))
	}
	return at.Connection + ":" + at.Path
}

// transfer sends a request that makes a transfer, and follows that to its end.
func (a *app) transfer(ctx context.Context, operation wire.Operation, route string, body any, wait waiting) error {
	t, answer, err := a.begin(ctx, operation, route, body, wait)
	if err != nil {
		return err
	}
	return a.finish(ctx, operation, t, answer, wait)
}

// begin sends a request that makes a transfer. It also returns the answer as it came.
func (a *app) begin(ctx context.Context, operation wire.Operation, route string, body any, wait waiting) (t wire.Transfer, answer []byte, err error) {
	whole := ctx
	ctx, end := a.within(ctx, wait)
	defer end()
	err = a.withTrust(ctx, func() (err error) {
		// An engine that does not answer yet gets the request later, and by then the user can have pressed
		// Ctrl+C. So it has to answer first. That also leaves an open connection for the request.
		if _, err := a.call(ctx, http.MethodGet, "/v1/engine", nil, nil); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// If a Ctrl+C ended this request, nobody would know whether the engine has begun.
		longer, cancel := outlive(ctx)
		defer cancel()
		answer, err = a.call(longer, http.MethodPost, route, body, &t)
		if _, isAnswer := errors.AsType[*wire.Error](err); err != nil && !isAnswer && ctx.Err() != nil {
			say(a.errOut, "The engine has not answered. See if there is a new transfer with: %s\n", a.command("transfers"))
		}
		return err
	})
	if _, isAnswer := errors.AsType[*wire.Error](err); err != nil && !isAnswer && isOver(whole, ctx) {
		return t, nil, endedError{"gave up after " + wait.words + ", because the engine has not answered", exitGaveUp}
	}
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeInUse && e.Details != nil && e.Details.Transfer != "" {
		// The one from the night before can wait for the end of a pause, and this one would only say that somebody is in its way.
		var other wire.Transfer
		_, callErr := a.call(ctx, http.MethodGet, transferPath(e.Details.Transfer, ""), nil, &other)
		if callErr == nil && other.State == wire.TransferWaiting && other.Reason != nil && other.Reason.Code == wire.CodePaused {
			n, isOfFiles := body.(wire.NewTransfer)
			n.Operation = operation
			paused := a.allIsPaused(ctx, "the transfer "+other.ID+", which does the same as this one,")
			switch {
			case isAllPaused(paused) && isOfFiles && doesTheSame(n, other):
				return t, nil, paused
			case isAllPaused(paused): // what this one was to do does not come by itself after the pause, so it must not look like that
				say(a.errOut, "The transfer %s waits, because everything is paused, and it is in the way of this one. Go on with: %s\n", other.ID, a.command("resume"))
			}
		}
	}
	if errors.Is(err, client.ErrTooLarge) {
		if n, ok := body.(wire.NewTransfer); ok && operation == wire.OperationCopy && n.OnConflict != wire.Replace && n.OnConflict != wire.Update {
			return t, nil, usageError{errors.New("these are too many files for one command; name the folder that they are in instead")}
		}
		// The folder can have more in it than what was named, and that would be taken away too.
		return t, nil, usageError{errors.New("these are too many files for one command; use several commands")}
	}
	return t, answer, err
}

// doesTheSame reports whether a transfer that is there already has been asked for with the same words as a new one.
func doesTheSame(n wire.NewTransfer, t wire.Transfer) bool {
	if n.Target == nil != (t.Target == nil) || n.Target != nil && *n.Target != *t.Target || t.Origin != "" {
		return false
	}
	return n.Operation == t.Operation && n.Name == t.Name && n.OnConflict == t.OnConflict && slices.EqualFunc(n.Sources, t.Sources, func(a wire.Source, b wire.Location) bool { return a.Location == b })
}

// finish follows a transfer that has begun to its end, and says how that was.
func (a *app) finish(ctx context.Context, operation wire.Operation, t wire.Transfer, answer []byte, wait waiting) error {
	if wait.detach && (ctx.Err() == nil || operation != wire.OperationErase) { // an erase ends with Ctrl+C all the same
		if a.json {
			_, err := fmt.Fprintf(a.out, "%s\n", answer)
			return err
		}
		say(a.out, "The transfer %s has started. See how it goes with: %s\n", t.ID, a.command("transfers", t.ID))
		return nil
	}

	whole := ctx
	ctx, end := a.within(ctx, wait)
	defer end()
	f := follower{app: a, progress: a.newProgress(), last: t}
	err := a.withTrust(ctx, func() error { return f.follow(ctx, t.ID) })
	hasGivenUp := err != nil && isOver(whole, ctx)
	var paused error // for everything, and not by this command
	switch {
	case isAllPaused(err):
		say(a.errOut, "It goes on by itself after that, or now with: %s\n", a.command("resume"))
		a.sayHowToGiveUp(f.last)
		paused, err = err, nil
	case (whole.Err() != nil || hasGivenUp) && operation == wire.OperationErase:
		err = a.cancel(ctx, t.ID)
	case whole.Err() != nil || hasGivenUp:
		err = a.pause(ctx, t.ID)
	case err != nil:
		say(a.errOut, "The transfer %s stays in the queue. See how it goes with: %s\n", t.ID, a.command("transfers", t.ID))
		a.sayHowToGiveUp(f.last)
	}
	if err != nil {
		return err
	}
	longer, cancel := outlive(ctx)
	defer cancel()
	show := a.showTransfer
	if operation != wire.OperationCopy {
		show = a.showOutcome
	}
	t, notDone, err := show(longer, t.ID)
	if err != nil {
		return err
	}
	if paused != nil && t.State != wire.TransferFinished {
		return paused
	}
	if hasGivenUp && t.State != wire.TransferFinished { // it can have come to its end in that moment
		return wait.gaveUp(f.last)
	}
	text := "not everything was " + wordsFor(t).done
	if t.Name != "" {
		text = "it was not renamed"
	}
	switch going, _ := goingOn(t); {
	case going > 0: // another client has cancelled it
		text = "it was too late to cancel all of it, so filebridge finishes what it has begun"
	case len(notDone) > 0 && !slices.ContainsFunc(notDone, func(item wire.TransferItem) bool { return !isAllThere(item) }):
		text = "not everything was removed from its old place"
	}
	done, failed, total := t.Files.Done, t.Files.Failed, t.Files.Total
	mayLeaveOut := (operation == wire.OperationCopy || operation == wire.OperationMove) && t.Name == ""
	if o := t.Originals; o != nil {
		// All files can have arrived, and an original has stayed all the same.
		done, failed, total = o.Done, failed+o.Failed, o.Total
		mayLeaveOut = t.OnConflict == wire.Skip
	}
	switch {
	case t.State == wire.TransferCancelled && t.Originals != nil && done == total: // the server was at the last ones
		return errors.New("the transfer was cancelled, but everything had gone by then")
	case t.State != wire.TransferFinished:
		return errors.New(text)
	case done == total:
		return nil
	case mayLeaveOut && failed == 0 && done+t.Files.Skipped == total:
		// A link in a folder that is copied every night must not look like a full disk, or soon nobody looks
		// any more.
		return endedError{"nothing has failed, but " + count(t.Files.Skipped, "thing was", "things were") + " skipped", exitSkipped}
	}
	return endedError{text, exitError}
}

// pause pauses a transfer after Ctrl+C. It can have ended in the same moment.
func (a *app) pause(ctx context.Context, id string) error {
	longer, cancel := outlive(ctx)
	defer cancel()
	var t wire.Transfer
	if _, err := a.call(longer, http.MethodPost, transferPath(id, "/pause"), nil, &t); err != nil {
		say(a.errOut, "The transfer %s could not be paused and may go on: %s\nSee how it goes with: %s\n",
			id, err, a.command("transfers", id))
		return err
	}
	if t.State == wire.TransferPaused {
		say(a.errOut, "The transfer is paused. Go on with: %s\n", a.command("transfers", "resume", id))
		a.sayHowToGiveUp(t)
		say(a.errOut, "%s\n", a.whatIsPaused(longer, t))
	}
	return nil
}

// sayHowToGiveUp names the command for that, or says that it is too late.
func (a *app) sayHowToGiveUp(t wire.Transfer) {
	if isBeingFinished(t) {
		say(a.errOut, "%s\n", tooLate)
		a.sayHowToUndo(a.errOut, t)
		return
	}
	say(a.errOut, "Give it up with: %s\n", a.command("transfers", "cancel", t.ID))
	if going, _ := goingOn(t); going > 0 {
		say(a.errOut, "It is too late for %s, which filebridge finishes all the same.\n", count(going, "entry", "entries"))
	}
}

// cancel is pause for a transfer that deletes for good. If that were only paused, nobody could put back
// what it has not deleted yet, and somebody could go on with it by mistake later.
func (a *app) cancel(ctx context.Context, id string) error {
	longer, cancel := outlive(ctx)
	defer cancel()
	var t wire.Transfer
	if _, err := a.call(longer, http.MethodPost, transferPath(id, "/cancel"), nil, &t); err != nil {
		say(a.errOut, "The transfer %s could not be stopped and may go on: %s\nTry it again with: %s\n",
			id, err, a.command("transfers", "cancel", id))
		return err
	}
	if t.State == wire.TransferCancelled {
		say(a.errOut, "Stopped. %s\n", wordsFor(t).paused)
	}
	return nil
}

// outlive returns a context that ends some time after ctx.
func outlive(ctx context.Context) (context.Context, context.CancelFunc) { return outliveBy(ctx, grace) }

func outliveBy(ctx context.Context, rest time.Duration) (context.Context, context.CancelFunc) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(rest, cancel) })
	return longer, func() { stop(); cancel() }
}

// follower waits for the end of a transfer. It asks again and again, because the events of
// the engine are only hints.
type follower struct {
	*app
	progress *progress
	asked    string        // the last challenge that follow has returned
	last     wire.Transfer // as it was then
}

// follow returns when the transfer has ended. It returns an error when the transfer waits
// for something that only the user can do. After that is done, follow can be called again.
func (f *follower) follow(ctx context.Context, id string) error {
	defer f.progress.end()
	for pause := 50 * time.Millisecond; ; pause = min(2*pause, time.Second) {
		var t wire.Transfer
		if _, err := f.call(ctx, http.MethodGet, transferPath(id, ""), nil, &t); err != nil {
			return err
		}
		f.last = t
		f.progress.show(t, time.Now())
		if t.State == wire.TransferFinished || t.State == wire.TransferCancelled {
			return nil
		}
		if t.State == wire.TransferWaiting && t.Reason != nil && t.Reason.Code == wire.CodePaused {
			if err := f.allIsPaused(ctx, "the transfer"); err != nil {
				return err
			}
		}
		if t.State == wire.TransferWaiting && t.Reason != nil && !t.Reason.Retryable {
			f.about = onlyServer(t)
			reason := &wire.Error{Code: t.Reason.Code, Message: t.Reason.Message, Details: t.Reason.Details}
			// The queue needs a moment to notice that a challenge was answered, or that somebody has signed in.
			switch c := challenge(reason); {
			case c != nil && c.ID == f.asked, wantsPerson(reason) != "" && time.Since(f.signedInAt) < 5*time.Second:
			case c != nil:
				f.asked = c.ID
				return reason
			default:
				return reason
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}
