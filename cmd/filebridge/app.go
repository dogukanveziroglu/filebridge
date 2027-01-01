package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/engine"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The exit codes. See docs/design/engine.md, section 2.
const (
	exitOK             = 0
	exitError          = 1 // something has failed, or was stopped or cancelled
	exitUsage          = 2
	exitAlreadyRunning = 3
	exitSkipped        = 4 // cp, mv and trash empty have come to their end, and nothing has failed, but something was left out
	exitGaveUp         = 5 // the time of --give-up-after was over before the end
	exitPaused         = 6 // everything is paused, and the work goes on by itself after that
)

// app is one run of the program.
type app struct {
	in      *os.File
	lines   *bufio.Reader // reads in; there is one, because it can hold several answers
	pending chan line     // gets the next line of in, if a read is going on; see nextLine
	raw     atomic.Int64  // odd as long as in is a terminal that does not collect lines; see longLines
	out     io.Writer
	errOut  io.Writer

	home   string // --home
	json   bool   // --json
	began  time.Time
	client *client.Client

	removing  bool // the command removes a connection
	settingUp bool // the command makes a connection or signs in again, so nobody has to be told how to do that
	// connections are all of them as they were when a name or an address was looked up, or nil. See saved.
	connections []wire.Connection
	about       string    // the id of the connection that an error is about, or "" if it can be one of several
	signedInAt  time.Time // when the user has last answered a server, see answerServer
}

// usageError is a mistake on the command line.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// endedError means that a transfer has come to its end, but not all of it was done. If Ctrl+C comes in the same
// moment, it has not interrupted anything.
type endedError struct {
	text string
	code int // the exit code
}

func (e endedError) Error() string { return e.text }

// staysError is why the engine has begun nothing, if that is no failure: everything that is left has to stay for now.
type staysError struct{ error }

func (e staysError) Unwrap() error { return e.error }

// run runs the program and returns its exit code.
func run(ctx context.Context, args []string, in *os.File, out, errOut io.Writer) int {
	a := &app{in: in, lines: bufio.NewReader(in), out: out, errOut: errOut, began: time.Now()}
	root := a.rootCommand()
	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(errOut)
	return a.report(ctx, root.ExecuteContext(ctx))
}

func (a *app) rootCommand() *cobra.Command {
	root := a.group(&cobra.Command{
		Use:     "filebridge",
		Short:   "A client for remote storage",
		Version: engine.Version,
		// With so many commands, nobody can see where to begin.
		Example: "  filebridge engine start                 this comes first: it does the work, in the background\n" +
			"  filebridge ui                           opens the screens in your browser, where you can do everything\n" +
			"  filebridge connections add sftp://ada@nas.example.com --label NAS --secret pass\n" +
			"  filebridge ls NAS:                      what is there; the first time, it asks about the key of the server\n" +
			"  filebridge cp ~/Pictures NAS:backup     into a folder that is there; \"filebridge mkdir NAS:backup\" makes it",
		// Errors are printed by report, which escapes them.
		SilenceErrors:     true,
		SilenceUsage:      true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	},
		a.initCommand(), a.engineCommand(), a.statusCommand(), a.uiCommand(), a.trayCommand(), a.notifyCommand(), a.providersCommand(),
		a.connectionsCommand(), a.encryptCommand(), a.unlockCommand(), a.lockCommand(), a.importCommand(), a.exportCommand(), a.lsCommand(), a.findCommand(), a.sizeCommand(), a.infoCommand(), a.catCommand(), a.editCommand(), a.openFileCommand(), a.editsCommand(), a.trustCommand(),
		a.cpCommand(), a.mvCommand(), a.renameCommand(), a.rmCommand(), a.mkdirCommand(), a.touchCommand(),
		a.compareCommand(), a.runCommand(), a.jobsCommand(), a.runsCommand(),
		a.trashCommand(), a.transfersCommand(), a.shareCommand(), a.linksCommand(), a.versionsCommand(), a.limitCommand(), a.pauseCommand(), a.resumeCommand(),
		a.mountCommand(), a.mountsCommand(), a.unmountCommand(), a.unsentCommand(),
		a.versionCommand(), a.licencesCommand(), a.completionCommand(), a.manualCommand())
	root.PersistentFlags().StringVar(&a.home, "home", "", "keep all files of the engine below this `folder` (default $FILEBRIDGE_HOME, or the standard folders of the system)")
	root.PersistentFlags().BoolVar(&a.json, "json", false, "print the engine's answer as JSON")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		if strings.HasPrefix(err.Error(), "unknown shorthand") {
			err = fmt.Errorf("%w. If this is a name, write -- and a space in front of it", err)
		}
		return usageError{err}
	})
	return root
}

// group makes a command that only holds others.
func (a *app) group(c *cobra.Command, commands ...*cobra.Command) *cobra.Command {
	c.Args = usage(cobra.NoArgs)
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		fmt.Fprintln(a.errOut, cmd.UsageString())
		return usageError{errors.New("a command is missing")}
	}
	c.AddCommand(commands...)
	return c
}

// usage marks the errors of an argument check as usage errors. The library only counts, as in "accepts 1 arg(s), received 0", which says
// neither what is missing nor where it goes.
func usage(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		err := check(cmd, args)
		if err == nil {
			return nil
		}
		if text := err.Error(); strings.HasPrefix(text, "accepts ") || strings.HasPrefix(text, "requires ") {
			what := "something is missing"
			if len(args) > 0 && check(cmd, args[:len(args)-1]) == nil {
				what = shown(args[len(args)-1]) + " is one too many"
			} else if len(args) > 0 {
				what = "this does not fit"
			}
			err = fmt.Errorf("%s; the command is written like this: %s", what, strings.TrimSuffix(cmd.UseLine(), " [flags]"))
		}
		return usageError{err}
	}
}

func (a *app) dirs() (home.Dirs, error) {
	if a.home != "" {
		return home.Resolve(a.home)
	}
	return home.Resolve(os.Getenv("FILEBRIDGE_HOME"))
}

// engineDirs connects to the engine and returns its folders. They differ from those of dirs if only one of the two was started in a session.
func (a *app) engineDirs(ctx context.Context) (home.Dirs, error) {
	dirs, err := a.dirs()
	if err != nil {
		return dirs, err
	}
	c, dirs, err := client.Find(ctx, dirs)
	if err == nil {
		a.client = c
	}
	return dirs, err
}

// call sends a request to the engine and decodes the answer, if one is wanted. It
// returns the answer as it came, or with --json in a form that a terminal can show.
func (a *app) call(ctx context.Context, method, path string, body, answer any) ([]byte, error) {
	if a.client == nil {
		if _, err := a.engineDirs(ctx); err != nil {
			return nil, err
		}
	}
	data, err := a.client.Raw(ctx, method, path, body)
	if a.json { // most commands print it as it is
		data = plainJSON(data)
	}
	if err != nil || answer == nil {
		return data, err
	}
	if err := json.Unmarshal(data, answer); err != nil {
		return nil, fmt.Errorf("cannot read the engine's answer: %w", err)
	}
	return data, nil
}

// show is call for commands whose whole result is the answer. With --json it prints
// the answer and the caller prints nothing.
func (a *app) show(ctx context.Context, method, path string, body, answer any) error {
	data, err := a.call(ctx, method, path, body, answer)
	if err == nil && a.json && len(data) > 0 {
		_, err = fmt.Fprintf(a.out, "%s\n", data)
	}
	return err
}

func connectionPath(id, rest string) string {
	return "/v1/connections/" + url.PathEscape(id) + rest
}

// endsWithCommand finds texts with a command at their end. Whoever copies it takes everything up to the end of the line, so nothing may
// stand behind it.
var endsWithCommand = regexp.MustCompile(`(?i)\b(with|use|see): \S.*$`)

// report prints an error and returns the exit code.
func (a *app) report(ctx context.Context, err error) int {
	if err == nil {
		return exitOK
	}
	if e, ok := errors.AsType[endedError](err); ok { // also after Ctrl+C
		say(a.errOut, "filebridge: %s\n", e)
		return e.code
	}
	if ctx.Err() != nil {
		say(a.errOut, "filebridge: interrupted\n")
		return exitError
	}
	if e, ok := errors.AsType[staysError](err); ok {
		a.report(ctx, e.error)
		return exitSkipped
	}
	if e, ok := errors.AsType[usageError](err); ok {
		say(a.errOut, "filebridge: %s\nSee: filebridge help\n", e)
		return exitUsage
	}
	if errors.Is(err, engine.ErrAlreadyRunning) {
		say(a.errOut, "filebridge: %s\n", err)
		return exitAlreadyRunning
	}
	if errors.Is(err, home.ErrNoEngine) {
		say(a.errOut, "filebridge: %s\n", err)
		// It is easy to forget the variable in a second terminal, and then the advice would start an
		// engine in the standard folders.
		if dirs, err := a.dirs(); err == nil {
			say(a.errOut, "This is about the folder %s. For an engine with another one, use --home or FILEBRIDGE_HOME.\n", cmp.Or(dirs.Root, dirs.Config))
			if why := autostart.ReadAttempts(dirs.State).Problem; why != "" {
				say(a.errOut, "The last start in the background has failed: %s\n", why)
			}
		}
		say(a.errOut, "Start it with: %s\n", a.command("engine", "start"))
		return exitError
	}
	e, ok := errors.AsType[*wire.Error](err)
	if !ok {
		say(a.errOut, "filebridge: %s\n", err)
		return exitError
	}
	if a.json {
		_ = a.encode(wire.ErrorBody{Error: wire.ErrorPayload{
			Code: e.Code, Message: e.Message, Retryable: e.Code.Retryable(), Details: e.Details,
		}})
	}
	a.explain(ctx, err)
	if endsWithCommand.MatchString(e.Message) {
		say(a.errOut, "filebridge: %s: %s\n", string(e.Code), e.Message)
	} else {
		say(a.errOut, "filebridge: %s (%s)\n", e.Message, string(e.Code))
	}
	// The other fields with a name of their own are not something a user has typed.
	isOption := (e.Code == wire.CodeOptionInvalid || e.Code == wire.CodeOptionDenied) && !slices.Contains([]string{"builds_on", "path"}, fieldOf(e))
	if isOption && e.Details != nil && !strings.Contains(e.Message, e.Details.Field) {
		say(a.errOut, "This is about the option: %s\n", e.Details.Field)
	}
	if e.Details != nil && e.Details.Entry != "" && !strings.Contains(e.Message, e.Details.Entry) {
		say(a.errOut, "This is about the entry: %s\n", e.Details.Entry)
	}
	if e.Details != nil && e.Details.Line > 0 && !strings.Contains(e.Message, fmt.Sprint("line ", e.Details.Line)) {
		say(a.errOut, "This is about line %d of the file.\n", e.Details.Line)
	}
	if e.Details != nil && e.Details.Transfer != "" {
		which := "The transfer" // it can be the one that the user has named
		if strings.Contains(e.Message, "another transfer") {
			which = "The other transfer"
		}
		say(a.errOut, "%s: %s\n", which, a.command("transfers", e.Details.Transfer))
		// One that was cancelled can still wait for the end of something, and nobody can give it up once more. The same is
		// true of one that is being finished: it ends by itself, or after a pause.
		var other wire.Transfer
		_, err := a.call(ctx, http.MethodGet, transferPath(e.Details.Transfer, ""), nil, &other)
		switch {
		case err == nil && other.Volume != nil: // what programs do, nobody can give up
		case err != nil || !hasEnded(other) && !isBeingFinished(other):
			say(a.errOut, "Give it up with: %s\n", a.command("transfers", "cancel", e.Details.Transfer))
		case other.State == wire.TransferPaused:
			say(a.errOut, "%s\n", tooLate)
		}
	}
	if e.Details != nil {
		a.sayWhatHelps(e.Details)
	}
	if e.Details != nil && e.Details.SameFiles {
		return exitError // nothing has to go first
	}
	if e.Details != nil && len(e.Details.Connections) > 0 {
		a.sayWhichConnections(ctx, e.Details.Connections)
	}
	if e.Details != nil && len(e.Details.Volumes) > 0 {
		a.sayShownAs(ctx, e.Details.Volumes)
	}
	if e.Details != nil && len(e.Details.Changes) > 0 {
		a.sayUnsent(ctx, e.Details.Changes)
	}
	if e.Details != nil && len(e.Details.Jobs) > 0 {
		a.sayWhichJobs(ctx, e.Details.Jobs)
	}
	if e.Details != nil && e.Details.Run != "" {
		say(a.errOut, "The run: %s\n", a.command("runs", "show", e.Details.Run))
		var r wire.Run
		if _, err := a.call(ctx, http.MethodGet, runPath(e.Details.Run, ""), nil, &r); err == nil {
			if r.Reason != nil { // such as a password that has not been the right one for three nights
				say(a.errOut, "It is %s\n", describeRun(r, time.Now()))
			}
			if isPaused(r) {
				say(a.errOut, "Go on with it: %s\n", a.command("runs", "resume", r.ID))
			}
		}
		say(a.errOut, "End it with: %s\n", a.command("runs", "cancel", e.Details.Run))
	}
	return exitError
}

func (a *app) statusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the running engine",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			var e wire.Engine
			if err := a.show(cmd.Context(), http.MethodGet, "/v1/engine", nil, &e); err != nil || a.json {
				return err
			}
			say(a.out, "Engine:  %s with rclone %s, process %d\n", e.EngineVersion, e.RcloneVersion, e.PID)
			say(a.out, "Started: %s\n", e.StartedAt.Local().Format(timeFormat))
			say(a.out, "Store:   %s\n", e.Store)
			if here := a.onlyHere(cmd.Context(), nil); here != "" {
				say(a.out, "Unsent:  %s\n", here)
			}
			var pause wire.Pause
			if _, err := a.call(cmd.Context(), http.MethodGet, "/v1/pause", nil, &pause); err == nil && pause.Paused {
				say(a.out, "Paused:  everything%s; go on with: %s\n", untilWhen(pause), a.command("resume"))
			}
			for _, w := range e.Warnings {
				say(a.out, "Warning: %s\n", w)
			}
			return nil
		},
	}
}
