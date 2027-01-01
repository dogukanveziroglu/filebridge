package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/engine"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// slowStart is when a person wants to know that the engine is still on its way.
	slowStart = 5 * time.Second
	// startWait is longer than an engine needs, also with a large database on a slow disk.
	startWait = 3 * time.Minute
	// vaultWait is how long the vault of the user may need to open after his sign-in, before the engine asks for its password.
	vaultWait = 20 * time.Second
)

// thisEngine returns the engine of the folders that this command is for, as the system would start it.
func (a *app) thisEngine() (autostart.Engine, home.Dirs, error) {
	dirs, err := a.dirs()
	if err != nil {
		return autostart.Engine{}, dirs, err
	}
	program, err := autostart.This()
	return autostart.Engine{Program: program, Home: dirs.Root, State: dirs.State}, dirs, err
}

func unattendedOption(c *cobra.Command, value *bool) {
	name := autostart.Unattended[2:]
	c.Flags().BoolVar(value, name, false, "no person has started this")
	_ = c.Flags().MarkHidden(name) // it exists
}

func (a *app) engineStartCommand() *cobra.Command {
	var unattended bool
	c := &cobra.Command{
		Use:   "start",
		Short: "Start the engine in the background",
		Long: `Start the engine in the background, and say when it is ready or why it is not. If it runs
already, nothing happens. It goes on when this terminal is closed. On a desktop, it brings
its icon, see "filebridge tray".

With systemd, it is a service of yours, which ends when you have signed out everywhere.
On a server, "loginctl enable-linger" lets it go on.`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, dirs, err := a.thisEngine()
			if err != nil {
				return err
			}
			if unattended { // from the system, which waits for nothing
				if !a.waitForHome(cmd.Context(), dirs) { // here already, because the log of the engine is in there
					return nil
				}
				_, err := autostart.Spawn(e)
				bringIconLater(e)
				return err
			}
			if err := a.startEngine(cmd.Context(), e, dirs); err != nil {
				return err
			}
			a.bringIcon(cmd.Context(), e, dirs)
			return nil
		},
	}
	unattendedOption(c, &unattended)
	return c
}

func (a *app) startEngine(ctx context.Context, e autostart.Engine, dirs home.Dirs) error {
	before, _, err := client.Find(ctx, dirs)
	if err == nil {
		a.client = before
		return a.sayRunning(ctx, "The engine runs already (process %d). Stop it with: %s\n")
	}
	if !errors.Is(err, home.ErrNoEngine) {
		return err
	}
	if missing := missingFolder(dirs); missing != "" {
		// Without the disk with the folder, a new engine would begin without any connection, and the disk would hide it later.
		if s, err := autostart.Look(ctx, e); err == nil && s.On {
			return fmt.Errorf("the folder %s is not there, although the engine that starts when you sign in had it. If it is on a disk that is not mounted, mount that first. To begin with an empty one, use: %s",
				missing, a.command("engine", "run"))
		}
	}
	if err := dirs.Create(); err != nil {
		return err
	}
	attempts := autostart.ReadAttempts(dirs.State)
	if err := attempts.Forget(); err != nil {
		return err
	}
	begun, err := autostart.Start(ctx, e)
	if err != nil {
		return err
	}
	begin, isSlow := time.Now(), false
	for {
		hasEnded := begun.Ended(ctx)                      // first, or it could have come up and ended in between
		why := autostart.ReadAttempts(dirs.State).Problem // and this second, because an engine that is ready takes it back
		c, _, err := client.Find(ctx, dirs)
		if err == nil {
			a.client = c
			if err := a.sayRunning(ctx, "The engine runs in the background (process %d). Stop it with: %s\n"); err != nil || a.json {
				return err
			}
			say(a.out, "Open the screens with: %s\n", a.command("ui"))
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, home.ErrNoEngine) {
			return err
		}
		// With this problem and no more words, another command has started an engine that is not ready yet, as two clicks on the entry in a menu do.
		// That one is as good.
		if isOther := why == engine.ErrAlreadyRunning.Error(); !isOther && (why != "" || hasEnded) {
			return a.notStarted(why, begun.Log)
		}
		switch waited := time.Since(begin); {
		case waited > startWait:
			return fmt.Errorf("the engine has not answered for %d minutes. It can still come. What it says is here: %s", int(startWait.Minutes()), begun.Log)
		case waited > slowStart && !isSlow:
			isSlow = true
			say(a.errOut, "The engine is not ready yet. It goes on, also if you end this command with Ctrl+C.\n")
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (a *app) notStarted(why, log string) error {
	if why == "" {
		return fmt.Errorf("the engine has ended before it was ready. What it said is here: %s", log)
	}
	return fmt.Errorf("the engine did not start: %s", why)
}

// sayRunning describes the engine that runs. format has places for its process and for the command that stops it.
func (a *app) sayRunning(ctx context.Context, format string) error {
	var e wire.Engine
	if err := a.show(ctx, http.MethodGet, "/v1/engine", nil, &e); err != nil || a.json {
		return err
	}
	say(a.out, format, e.PID, a.command("engine", "stop"))
	for _, w := range e.Warnings {
		say(a.errOut, "NOTICE: %s\n", w)
	}
	return nil
}

// missingFolder returns the first folder with something that an engine cannot make again, if it is not there.
func missingFolder(dirs home.Dirs) string {
	for _, dir := range []string{dirs.Config, dirs.State} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return dir
		}
	}
	return ""
}

// lookForHome is how often an engine without a home folder looks for it.
var lookForHome = 5 * time.Second

// waitForHome returns when the folders of an engine are there, and false if ctx has ended before.
func (a *app) waitForHome(ctx context.Context, dirs home.Dirs) bool {
	for isFirst := true; missingFolder(dirs) != ""; isFirst = false {
		if isFirst {
			say(a.errOut, "The folder %s is not there. The engine waits for it, and does not make a new one: its disk may not be mounted yet.\n", missingFolder(dirs))
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(lookForHome):
		}
	}
	return true
}

// runUnattended is for an engine that the system has started. The system starts it again after an error, so it says everything only once, and ends
// without one if another try would be of no use.
func (a *app) runUnattended(ctx context.Context, e autostart.Engine, dirs home.Dirs, run func(ready func()) error) error {
	if !a.waitForHome(ctx, dirs) {
		return nil
	}
	log := func(err error) {
		if err != nil {
			say(a.errOut, "Cannot write down how the start went: %s\n", err)
		}
	}
	log(autostart.ShortenLog(e))
	attempts := autostart.ReadAttempts(dirs.State)
	mayStart, uncounted := attempts.Begin(time.Now())
	log(uncounted)
	if !mayStart {
		say(a.errOut, "The engine has ended five times within a few minutes, so it is not started again before the next sign-in. To start it: %s\n", a.command("engine", "start"))
		return nil
	}
	err := run(func() { log(attempts.IsReady()) })
	switch {
	case err == nil:
		log(attempts.Forget())
	case errors.Is(err, engine.ErrAlreadyRunning):
		// The attempts are those of the other one now.
		say(a.errOut, "filebridge: %s\n", err)
		if _, _, unreachable := client.Find(ctx, dirs); unreachable != nil {
			log(attempts.Failed(err.Error()))
		}
		return nil
	default:
		log(attempts.Failed(err.Error()))
	}
	if err != nil && uncounted != nil { // on a full disk, for example, launchd would try it without an end
		say(a.errOut, "filebridge: %s\n", err)
		return nil
	}
	return err
}
